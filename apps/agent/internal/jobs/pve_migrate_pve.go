// Migración directa Proxmox → Proxmox sin pasar por el storage de backup:
//   - MIGRATE_PVE_SEND: lee los discos del PVE origen vía qemu-nbd (RO) y los
//     envía en streaming comprimido (zstd + zero-skip + SHA-256) al relay en
//     memoria de bdr-control (PUT /api/v1/agent/migrate-streams/{id}/push).
//   - MIGRATE_PVE_RECV: descarga el flujo desde el relay (GET .../pull), crea
//     la VM destino con qm create/set, escribe los discos vía qemu-nbd (RW)
//     haciendo Seek en bloques de ceros y verifica el SHA-256 de cada disco.
package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/migratestream"
)

type pveDiskTargetFile struct {
	f *os.File
}

func (t *pveDiskTargetFile) WriteAt(p []byte, off int64) (int, error) {
	return t.f.WriteAt(p, off)
}

func (t *pveDiskTargetFile) SeekZero(off, length int64) error {
	_, err := t.f.Seek(off+length, io.SeekStart)
	return err
}

// MigratePVESend ejecuta el extremo emisor de una migración PVE → PVE.
func (r *VMRunner) MigratePVESend(ctx context.Context, stream MigrateStreamClient,
	payload contracts.MigratePVESendJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	if stream == nil {
		return nil, &CodeError{Code: "E_INTERNAL", Message: "missing migrate stream client"}
	}
	if payload.SessionID == "" {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "missing migration session_id"}
	}

	prep, err := r.preparePVEDisks(ctx, payload.VMID, payload.Name, payload.ConsistencyMode, false, progress)
	if err != nil {
		return nil, err
	}
	defer prep.cleanup()

	openSrc := func(ctx context.Context, d vmDisk) (io.ReadCloser, int64, func(), error) {
		dev, cleanup, err := nbdConnect(ctx, d.Path, d.Fmt, true)
		if err != nil {
			return nil, 0, nil, &CodeError{Code: "E_VM_NBD", Message: fmt.Sprintf("%s: %v", d.Volid, err)}
		}
		sz := d.Virtual
		if sz <= 0 {
			sz = d.SizeG << 30
		}
		if got := waitNBDSize(ctx, dev, sz); got > 0 {
			sz = got
		}
		if sz <= 0 {
			cleanup()
			return nil, 0, nil, &CodeError{Code: "E_VM_NBD", Message: fmt.Sprintf("could not determine size of %s (%s)", d.Volid, dev)}
		}
		f, err := os.Open(dev)
		if err != nil {
			cleanup()
			return nil, 0, nil, &CodeError{Code: "E_IMAGE_OPEN", Message: fmt.Sprintf("%s: %v", dev, err)}
		}
		return f, sz, cleanup, nil
	}

	return r.migratePVESendWithOpener(ctx, stream, payload, prep, openSrc, progress)
}

func (r *VMRunner) migratePVESendWithOpener(
	ctx context.Context,
	stream MigrateStreamClient,
	payload contracts.MigratePVESendJobPayload,
	prep *preparedPVEDisks,
	openSrc func(ctx context.Context, d vmDisk) (io.ReadCloser, int64, func(), error),
	progress func(percent int, msg string, bytesDone int64),
) (json.RawMessage, error) {

	start := time.Now()
	if len(prep.Disks) == 0 {
		return nil, &CodeError{Code: "E_VM_DISKS", Message: "the VM has no disks to migrate"}
	}

	// Resolver tamaños virtuales reales y abrir lectores.
	type openedDisk struct {
		disk  vmDisk
		size  int64
		src   io.ReadCloser
		close func()
	}
	opened := make([]openedDisk, 0, len(prep.Disks))
	defer func() {
		for _, od := range opened {
			if od.src != nil {
				_ = od.src.Close()
			}
			if od.close != nil {
				od.close()
			}
		}
	}()

	hdrDisks := make([]migratestream.DiskHeader, 0, len(prep.Disks))
	var totalBytes int64
	for i, d := range prep.Disks {
		src, sz, cl, err := openSrc(ctx, d)
		if err != nil {
			return nil, err
		}
		opened = append(opened, openedDisk{disk: d, size: sz, src: src, close: cl})
		hdrDisks = append(hdrDisks, migratestream.DiskHeader{
			Index:        i,
			Key:          d.Key,
			VirtualBytes: sz,
		})
		totalBytes += sz
	}

	vmName := prep.Name
	if vmName == "" {
		vmName = fmt.Sprintf("vm%d", payload.VMID)
	}
	hdr := migratestream.Header{
		VMName: vmName,
		Config: prep.Config,
		Disks:  hdrDisks,
	}

	pr, pw := io.Pipe()
	pushErrCh := make(chan error, 1)
	go func() {
		perr := stream.PushMigrateStream(ctx, payload.SessionID, pr)
		if perr != nil {
			_ = pr.CloseWithError(perr)
		} else {
			_ = pr.Close()
		}
		pushErrCh <- perr
	}()

	sw, err := migratestream.NewWriter(pw, hdr)
	if err != nil {
		_ = pw.CloseWithError(err)
		<-pushErrCh
		return nil, &CodeError{Code: "E_STREAM", Message: err.Error()}
	}

	var (
		bytesDone  int64
		wireTotal  int64
		diskRes    = make([]contracts.ImageDiskResult, 0, len(opened))
		lastNotify time.Time
	)
	for i, od := range opened {
		if err := ctx.Err(); err != nil {
			_ = pw.CloseWithError(err)
			<-pushErrCh
			return nil, &CodeError{Code: "E_CANCELED", Message: "migration canceled"}
		}
		pctBase := (i * 95) / len(opened)
		progress(pctBase, fmt.Sprintf("streaming disk %s (%s) to destination Proxmox", od.disk.Key, humanBytes(od.size)), bytesDone)

		sha, wireNow, werr := sw.WriteDisk(ctx, i, od.src, od.size, func(rawDone, wireCur int64) {
			now := time.Now()
			if lastNotify.IsZero() || now.Sub(lastNotify) >= 2*time.Second {
				lastNotify = now
				pct := pctBase
				if totalBytes > 0 {
					pct = int(((bytesDone + rawDone) * 95) / totalBytes)
				}
				progress(pct, fmt.Sprintf("sending %s: %s / %s", od.disk.Key, humanBytes(rawDone), humanBytes(od.size)), bytesDone+rawDone)
			}
		})
		_ = od.src.Close()
		opened[i].src = nil
		od.close()
		opened[i].close = nil

		if werr != nil {
			_ = pw.CloseWithError(werr)
			<-pushErrCh
			return nil, &CodeError{Code: "E_STREAM", Message: fmt.Sprintf("disk %s: %v", od.disk.Key, werr)}
		}
		wireTotal = wireNow
		bytesDone += od.size
		diskRes = append(diskRes, contracts.ImageDiskResult{
			Index:      i,
			Device:     od.disk.Volid,
			TotalBytes: od.size,
			SHA256:     sha,
		})
	}

	if cerr := sw.Close(); cerr != nil {
		_ = pw.CloseWithError(cerr)
		<-pushErrCh
		return nil, &CodeError{Code: "E_STREAM", Message: cerr.Error()}
	}
	_ = pw.Close()

	if perr := <-pushErrCh; perr != nil {
		return nil, &CodeError{Code: "E_STREAM", Message: "relay push failed: " + perr.Error()}
	}

	progress(100, fmt.Sprintf("source stream completed (%s)", vmName), bytesDone)
	out := contracts.MigratePVESendJobResult{
		SessionID:     payload.SessionID,
		Consistency:   prep.Consistency,
		Disks:         diskRes,
		BytesSentRaw:  bytesDone,
		BytesSentWire: wireTotal,
		DurationSec:   time.Since(start).Seconds(),
	}
	raw, _ := json.Marshal(out)
	return raw, nil
}

type pveRecvVMProvisioner interface {
	AllocateAndCreate(ctx context.Context, hdr migratestream.Header, payload contracts.MigratePVERecvJobPayload) (vmid int, name string, cleanupOnFail func(reason string), finalize func() error, openDisk func(d migratestream.DiskHeader) (migratestream.DiskTarget, func() error, error), err error)
}

type realPVERecvProvisioner struct {
	r *VMRunner
}

func (p realPVERecvProvisioner) AllocateAndCreate(ctx context.Context, hdr migratestream.Header, payload contracts.MigratePVERecvJobPayload) (
	vmid int, name string, cleanupOnFail func(string), finalize func() error,
	openDisk func(d migratestream.DiskHeader) (migratestream.DiskTarget, func() error, error), err error) {

	targetVMID, err := resolveTargetVMID(payload.TargetVMID, payload.VMIDPolicy)
	if err != nil {
		code := "E_VM_CREATE"
		if strings.Contains(err.Error(), "already exists") {
			code = "E_VMID_CONFLICT"
		}
		return 0, "", nil, nil, nil, &CodeError{Code: code, Message: err.Error()}
	}

	var required int64
	for _, d := range hdr.Disks {
		required += d.VirtualBytes
	}
	if required > 0 {
		if free, ferr := storageFreeBytes(payload.TargetStorage); ferr == nil && free >= 0 && free < required {
			return 0, "", nil, nil, nil, &CodeError{Code: "E_VM_CREATE",
				Message: fmt.Sprintf("insufficient space in storage %s: free %s, required %s",
					payload.TargetStorage, humanBytes(free), humanBytes(required))}
		}
	}

	finalName := strings.TrimSpace(payload.TargetName)
	if finalName == "" {
		finalName = hdr.VMName
	}

	args, diskArgs := buildNewVMCreatePlanWithOptions(targetVMID, finalName, hdr.Config, payload.TargetStorage, payload.StorageMap, payload.BridgeMap, payload.NetLinkDown)
	p.r.Log.Info("qm create (migrate)", "args", strings.Join(args, " "))
	if _, err := runProbe(120, "qm", args...); err != nil {
		return 0, "", nil, nil, nil, &CodeError{Code: "E_VM_CREATE", Message: err.Error()}
	}

	locked := false
	destroy := func(reason string) {
		if locked {
			_, _ = runProbe(30, "qm", "unlock", strconv.Itoa(targetVMID))
			locked = false
		}
		if _, derr := runProbe(60, "qm", "destroy", strconv.Itoa(targetVMID), "--purge"); derr != nil {
			p.r.Log.Warn("could not destroy partial migrated VM", "vmid", targetVMID, "error", derr.Error())
		} else {
			p.r.Log.Info("destroyed partial migrated VM", "vmid", targetVMID, "reason", reason)
		}
	}

	for _, da := range diskArgs {
		if _, err := runProbe(120, "qm", "set", strconv.Itoa(targetVMID), da); err != nil {
			destroy("failed attaching " + da)
			return 0, "", nil, nil, nil, &CodeError{Code: "E_VM_CREATE", Message: fmt.Sprintf("%s: %v", da, err)}
		}
	}

	cfgOut, cerr := runProbe(60, "qm", "config", strconv.Itoa(targetVMID))
	if cerr != nil {
		destroy("could not read created VM config")
		return 0, "", nil, nil, nil, &CodeError{Code: "E_VM_CREATE", Message: cerr.Error()}
	}
	newDisks, derr := disksFromConfig(ctx, parseQMConfig(cfgOut))
	if derr != nil {
		destroy("could not resolve created VM disks")
		return 0, "", nil, nil, nil, &CodeError{Code: "E_VM_DISKS", Message: derr.Error()}
	}
	if _, lerr := runProbe(30, "qm", "set", strconv.Itoa(targetVMID), "--lock", "migrate"); lerr == nil {
		locked = true
	}
	byKey := make(map[string]vmDisk, len(newDisks))
	for _, nd := range newDisks {
		byKey[nd.Key] = nd
	}

	openFn := func(d migratestream.DiskHeader) (migratestream.DiskTarget, func() error, error) {
		nd, ok := byKey[d.Key]
		if !ok {
			return nil, nil, &CodeError{Code: "E_VM_DISKS", Message: fmt.Sprintf("created VM missing disk key %s", d.Key)}
		}
		dev, cleanupNBD, nerr := nbdConnect(ctx, nd.Path, nd.Fmt, false)
		if nerr != nil {
			return nil, nil, &CodeError{Code: "E_VM_NBD", Message: fmt.Sprintf("%s: %v", nd.Volid, nerr)}
		}
		_ = waitNBDSize(ctx, dev, d.VirtualBytes)
		f, ferr := os.OpenFile(dev, os.O_RDWR, 0)
		if ferr != nil {
			cleanupNBD()
			return nil, nil, &CodeError{Code: "E_IMAGE_OPEN", Message: fmt.Sprintf("%s: %v", dev, ferr)}
		}
		return &pveDiskTargetFile{f: f}, func() error {
			err := f.Close()
			if hdr.P2V && err == nil {
				devSz := nd.Virtual
				if devSz <= 0 {
					devSz = d.VirtualBytes
				}
				finalizeP2VDiskBoot(ctx, dev, devSz, pkgimg.Disk{
					Index:      d.Index,
					DevicePath: dev,
					Table:      d.Table,
					TotalBytes: d.VirtualBytes,
				}, pkgimg.Manifest{
					RestoreHints: pkgimg.RestoreHints{ExpectedFirmware: "uefi"},
				}, p.r.Log)
			}
			cleanupNBD()
			return err
		}, nil
	}

	finFn := func() error {
		if locked {
			_, _ = runProbe(30, "qm", "unlock", strconv.Itoa(targetVMID))
			locked = false
		}
		if bootCfg := strings.TrimSpace(hdr.Config["boot"]); bootCfg != "" {
			_, _ = runProbe(30, "qm", "set", strconv.Itoa(targetVMID), "--boot="+bootCfg)
		}
		if payload.StartAfter {
			if _, serr := runProbe(120, "qm", "start", strconv.Itoa(targetVMID)); serr != nil {
				return &CodeError{Code: "E_VM_START", Message: fmt.Sprintf("VM %d created, but failed to start: %v", targetVMID, serr)}
			}
		}
		return nil
	}

	return targetVMID, finalName, destroy, finFn, openFn, nil
}

// MigratePVERecv ejecuta el extremo receptor de una migración PVE → PVE.
func (r *VMRunner) MigratePVERecv(ctx context.Context, stream MigrateStreamClient,
	payload contracts.MigratePVERecvJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	if stream == nil {
		return nil, &CodeError{Code: "E_INTERNAL", Message: "missing migrate stream client"}
	}
	if payload.SessionID == "" {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "missing migration session_id"}
	}
	if strings.TrimSpace(payload.TargetStorage) == "" {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "target_storage is required"}
	}
	return r.migratePVERecvWithProvisioner(ctx, stream, payload, realPVERecvProvisioner{r: r}, progress)
}

func (r *VMRunner) migratePVERecvWithProvisioner(
	ctx context.Context,
	stream MigrateStreamClient,
	payload contracts.MigratePVERecvJobPayload,
	prov pveRecvVMProvisioner,
	progress func(percent int, msg string, bytesDone int64),
) (json.RawMessage, error) {

	start := time.Now()
	waitMsg := "connected to relay; waiting for source job"
	if payload.SourceJobID != "" {
		shortSrc := payload.SourceJobID
		if len(shortSrc) > 8 {
			shortSrc = shortSrc[:8]
		}
		waitMsg = fmt.Sprintf("waiting for source job %s to stream", shortSrc)
	}
	progress(1, waitMsg, 0)

	// Keepalive de progreso cada 30 s mientras el origen prepara snapshot/shutdown
	// y abre el stream, evitando que expire el lease de 10 min.
	waitCtx, stopWait := context.WithCancel(ctx)
	defer stopWait()
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-waitCtx.Done():
				return
			case <-t.C:
				progress(1, waitMsg, 0)
			}
		}
	}()

	rc, err := stream.PullMigrateStream(ctx, payload.SessionID)
	if err != nil {
		stopWait()
		return nil, &CodeError{Code: "E_STREAM", Message: "relay pull failed: " + err.Error()}
	}
	defer rc.Close()

	rd, err := migratestream.NewReader(rc)
	stopWait()
	if err != nil {
		return nil, &CodeError{Code: "E_STREAM", Message: "invalid migration stream header: " + err.Error()}
	}
	defer rd.Close()

	var totalBytes int64
	for _, d := range rd.Hdr.Disks {
		totalBytes += d.VirtualBytes
	}

	vmid, finalName, destroy, finalize, openDisk, err := prov.AllocateAndCreate(ctx, rd.Hdr, payload)
	if err != nil {
		return nil, err
	}

	initMsg := fmt.Sprintf("receiving disks into VM %d (%s)", vmid, finalName)
	progress(5, initMsg, 0)
	var (
		progMu     sync.Mutex
		lastNotify = time.Now()
		lastPct    = 5
		lastMsg    = initMsg
		lastDone   int64
	)
	recvKeepCtx, stopRecvKeep := context.WithCancel(ctx)
	defer stopRecvKeep()
	go func() {
		t := time.NewTicker(60 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-recvKeepCtx.Done():
				return
			case <-t.C:
				progMu.Lock()
				idle := time.Since(lastNotify) >= 60*time.Second
				pct, msg, done := lastPct, lastMsg, lastDone
				if idle {
					lastNotify = time.Now()
				}
				progMu.Unlock()
				if idle {
					progress(pct, msg, done)
				}
			}
		}
	}()

	diskResults, rerr := rd.ReceiveAll(ctx, openDisk, func(diskIdx int, diskDone, totalDone int64) {
		now := time.Now()
		progMu.Lock()
		if now.Sub(lastNotify) >= 2*time.Second {
			lastNotify = now
			pct := 10
			if totalBytes > 0 {
				pct = 5 + int((totalDone*90)/totalBytes)
			}
			msg := fmt.Sprintf("receiving disk %d: %s / %s", diskIdx, humanBytes(totalDone), humanBytes(totalBytes))
			lastPct = pct
			lastMsg = msg
			lastDone = totalDone
			progMu.Unlock()
			progress(pct, msg, totalDone)
			return
		}
		progMu.Unlock()
	})
	stopRecvKeep()
	if rerr != nil {
		destroy(rerr.Error())
		code := "E_STREAM"
		if strings.Contains(rerr.Error(), "E_INTEGRITY") {
			code = "E_INTEGRITY"
		} else if ctx.Err() != nil {
			code = "E_CANCELED"
		}
		return nil, &CodeError{Code: code, Message: rerr.Error()}
	}

	if ferr := finalize(); ferr != nil {
		return nil, ferr
	}

	resDisks := make([]contracts.ImageDiskResult, 0, len(diskResults))
	for _, dr := range diskResults {
		resDisks = append(resDisks, contracts.ImageDiskResult{
			Index:      dr.Index,
			Device:     dr.Key,
			TotalBytes: dr.VirtualBytes,
			SHA256:     dr.SHA256,
		})
	}
	progress(100, fmt.Sprintf("VM %d (%s) migrated successfully", vmid, finalName), totalBytes)
	out := contracts.MigratePVERecvJobResult{
		SessionID:     payload.SessionID,
		TargetVMID:    vmid,
		TargetName:    finalName,
		TargetStorage: payload.TargetStorage,
		Disks:         resDisks,
		DurationSec:   time.Since(start).Seconds(),
	}
	raw, _ := json.Marshal(out)
	return raw, nil
}

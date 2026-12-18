// Migración P2V directa desde equipo físico (Windows VSS / Linux block device)
// hacia Proxmox (MIGRATE_PHYSICAL_PVE_SEND) o VMware (MIGRATE_PHYSICAL_VMWARE)
// sin pasar por el storage de backup.
package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/jobs/vmware"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/migratestream"
	"github.com/juansoler/bdr/packages/version"
)

// MigrateToPVESend captura los discos físicos del equipo en caliente (VSS en
// Windows, block device en Linux) y los envía en streaming al relay de
// bdr-control hacia MIGRATE_PVE_RECV.
func (r *ImageRunner) MigrateToPVESend(ctx context.Context, stream MigrateStreamClient,
	payload contracts.MigratePhysicalToPVESendJobPayload,
	progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	if stream == nil {
		return nil, &CodeError{Code: "E_INTERNAL", Message: "missing migrate stream client"}
	}
	if payload.SessionID == "" {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "missing migration session_id"}
	}
	if strings.TrimSpace(payload.TargetStorage) == "" {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "target_storage is required"}
	}

	CleanupOrphanVSSShadows(r.DataDir, r.Log)
	disks, err := r.enumerateDisks()
	if err != nil {
		return nil, &CodeError{Code: "E_IMAGE_ENUM", Message: err.Error()}
	}
	if len(disks) == 0 {
		return nil, &CodeError{Code: "E_IMAGE_ENUM", Message: "no fixed disks to migrate"}
	}
	disks, err = filterImageDisks(disks, payload.Disks)
	if err != nil {
		return nil, err
	}

	hostMeta, secMeta := hostIdentityAndSecurity(ctx, disks)
	manifest := pkgimg.Manifest{
		SchemaVersion: 1,
		AgentID:       r.AgentID,
		Host:          hostMeta,
		Kind:          "image",
		ImageMode:     pkgimg.ModeRawDisk,
		Consistency:   "crash_consistent",
		Security:      secMeta,
		Disks:         disks,
		Tooling:       pkgimg.Tooling{AgentVersion: version.Version},
		RestoreHints:  pkgimg.RestoreHints{ExpectedFirmware: secMeta.BootMode, SystemDisk: disks[0].Index},
	}

	openSrc := func(ctx context.Context, d pkgimg.Disk) (io.Reader, func() error, error) {
		h, err := openDiskCaptureSource(ctx, r.DataDir, &d, nil, r.Log, func(msg string) {
			progress(0, msg, 0)
		})
		if err != nil {
			return nil, nil, err
		}
		return io.NewSectionReader(h.Reader, 0, d.TotalBytes), h.Close, nil
	}

	return r.migratePhysicalToPVESendWithOpener(ctx, stream, manifest, payload, openSrc, progress)
}

func (r *ImageRunner) migratePhysicalToPVESendWithOpener(
	ctx context.Context,
	stream MigrateStreamClient,
	manifest pkgimg.Manifest,
	payload contracts.MigratePhysicalToPVESendJobPayload,
	openSrc func(ctx context.Context, d pkgimg.Disk) (io.Reader, func() error, error),
	progress func(percent int, msg string, bytesDone int64),
) (json.RawMessage, error) {

	start := time.Now()
	if len(manifest.Disks) == 0 {
		return nil, &CodeError{Code: "E_IMAGE_ENUM", Message: "no disks to migrate"}
	}

	synthPayload := contracts.RestoreVMJobPayload{
		TargetName:  payload.TargetName,
		DiskBus:     payload.DiskBus,
		NetBridge:   payload.NetBridge,
		NetModel:    payload.NetModel,
		NetLinkDown: payload.NetLinkDown,
		Firmware:    payload.Firmware,
		TPM:         payload.TPM,
		SecureBoot:  payload.SecureBoot,
		Cores:       payload.Cores,
		MemoryMiB:   payload.MemoryMiB,
	}
	vmMeta, diskKeyMap, err := synthesizeP2VConfig(manifest, synthPayload, payload.TargetStorage)
	if err != nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: err.Error()}
	}

	hdrDisks := make([]migratestream.DiskHeader, 0, len(manifest.Disks))
	var totalBytes int64
	for _, d := range manifest.Disks {
		key := diskKeyMap[d.Index]
		if key == "" {
			key = fmt.Sprintf("sata%d", d.Index)
		}
		hdrDisks = append(hdrDisks, migratestream.DiskHeader{
			Index:        d.Index,
			Key:          key,
			VirtualBytes: d.TotalBytes,
			Table:        d.Table,
		})
		totalBytes += d.TotalBytes
	}

	hdr := migratestream.Header{
		VMName: vmMeta.Name,
		Config: vmMeta.Config,
		Disks:  hdrDisks,
		P2V:    true,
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
		diskRes    = make([]contracts.ImageDiskResult, 0, len(manifest.Disks))
		lastNotify time.Time
	)
	for pos, d := range manifest.Disks {
		if err := ctx.Err(); err != nil {
			_ = pw.CloseWithError(err)
			<-pushErrCh
			return nil, &CodeError{Code: "E_CANCELED", Message: "migration canceled"}
		}
		pctBase := (pos * 95) / len(manifest.Disks)
		progress(pctBase, fmt.Sprintf("capturing and streaming physical disk %d (%s) to Proxmox", d.Index, humanBytes(d.TotalBytes)), bytesDone)

		rdr, closeSrc, oerr := openSrc(ctx, d)
		if oerr != nil {
			_ = pw.CloseWithError(oerr)
			<-pushErrCh
			return nil, oerr
		}

		sha, wireNow, werr := sw.WriteDisk(ctx, d.Index, rdr, d.TotalBytes, func(rawDone, wireCur int64) {
			now := time.Now()
			if lastNotify.IsZero() || now.Sub(lastNotify) >= 2*time.Second {
				lastNotify = now
				pct := pctBase
				if totalBytes > 0 {
					pct = int(((bytesDone + rawDone) * 95) / totalBytes)
				}
				progress(pct, fmt.Sprintf("streaming disk %d: %s / %s", d.Index, humanBytes(rawDone), humanBytes(d.TotalBytes)), bytesDone+rawDone)
			}
		})
		if closeSrc != nil {
			_ = closeSrc()
		}
		if werr != nil {
			_ = pw.CloseWithError(werr)
			<-pushErrCh
			return nil, &CodeError{Code: "E_STREAM", Message: fmt.Sprintf("disk %d: %v", d.Index, werr)}
		}
		wireTotal = wireNow
		bytesDone += d.TotalBytes
		diskRes = append(diskRes, contracts.ImageDiskResult{
			Index:      d.Index,
			Device:     diskKeyMap[d.Index],
			Table:      d.Table,
			TotalBytes: d.TotalBytes,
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

	progress(100, fmt.Sprintf("P2V stream to Proxmox completed (%s)", vmMeta.Name), bytesDone)
	out := contracts.MigratePVESendJobResult{
		SessionID:     payload.SessionID,
		Consistency:   "p2v_live",
		Disks:         diskRes,
		BytesSentRaw:  bytesDone,
		BytesSentWire: wireTotal,
		DurationSec:   time.Since(start).Seconds(),
	}
	raw, _ := json.Marshal(out)
	return raw, nil
}

type physicalToVMwareDeps struct {
	openDisk  func(ctx context.Context, d pkgimg.Disk) (io.Reader, func() error, error)
	newTarget func(creds *contracts.VMwareCredentials) (vmwareMigrateTarget, error)
}

// MigrateToVMware captura los discos físicos del equipo en caliente y los sube
// en streaming directo al datastore HTTP de ESXi/vCenter, creando la VM.
func (r *ImageRunner) MigrateToVMware(ctx context.Context, vmTarget *contracts.VMwareCredentials,
	payload contracts.MigratePhysicalToVMwareJobPayload,
	progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	if vmTarget == nil {
		return nil, &CodeError{Code: "E_VMWARE_CREDENTIALS", Message: "missing target VMware credentials"}
	}
	if strings.TrimSpace(payload.TargetDatastore) == "" {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "target_datastore is required"}
	}

	CleanupOrphanVSSShadows(r.DataDir, r.Log)
	disks, err := r.enumerateDisks()
	if err != nil {
		return nil, &CodeError{Code: "E_IMAGE_ENUM", Message: err.Error()}
	}
	if len(disks) == 0 {
		return nil, &CodeError{Code: "E_IMAGE_ENUM", Message: "no fixed disks to migrate"}
	}
	disks, err = filterImageDisks(disks, payload.Disks)
	if err != nil {
		return nil, err
	}

	hostMeta, secMeta := hostIdentityAndSecurity(ctx, disks)
	manifest := &pkgimg.Manifest{
		SchemaVersion: 1,
		AgentID:       r.AgentID,
		Host:          hostMeta,
		Kind:          "image",
		ImageMode:     pkgimg.ModeRawDisk,
		Consistency:   "crash_consistent",
		Security:      secMeta,
		Disks:         disks,
		Tooling:       pkgimg.Tooling{AgentVersion: version.Version},
		RestoreHints:  pkgimg.RestoreHints{ExpectedFirmware: secMeta.BootMode, SystemDisk: disks[0].Index},
	}

	deps := physicalToVMwareDeps{
		openDisk: func(ctx context.Context, d pkgimg.Disk) (io.Reader, func() error, error) {
			h, err := openDiskCaptureSource(ctx, r.DataDir, &d, nil, r.Log, func(msg string) {
				progress(0, msg, 0)
			})
			if err != nil {
				return nil, nil, err
			}
			return io.NewSectionReader(h.Reader, 0, d.TotalBytes), h.Close, nil
		},
		newTarget: func(creds *contracts.VMwareCredentials) (vmwareMigrateTarget, error) {
			c, err := vmware.NewClient(vmwareConfigFrom(creds))
			if err != nil {
				return nil, toCodeError(err)
			}
			return realVMwareMigrateTarget{c: c}, nil
		},
	}

	return r.migratePhysicalToVMwareWithDeps(ctx, vmTarget, manifest, payload, deps, progress)
}

func (r *ImageRunner) migratePhysicalToVMwareWithDeps(
	ctx context.Context,
	vmTarget *contracts.VMwareCredentials,
	manifest *pkgimg.Manifest,
	payload contracts.MigratePhysicalToVMwareJobPayload,
	deps physicalToVMwareDeps,
	progress func(percent int, msg string, bytesDone int64),
) (json.RawMessage, error) {

	start := time.Now()
	if manifest == nil || len(manifest.Disks) == 0 {
		return nil, &CodeError{Code: "E_IMAGE_ENUM", Message: "no disks to migrate"}
	}

	synthPayload := contracts.RestoreVMwareJobPayload{
		TargetInstanceID:  payload.TargetInstanceID,
		TargetDatastore:   payload.TargetDatastore,
		TargetName:        payload.TargetName,
		DiskController:    payload.DiskController,
		Network:           payload.Network,
		ConnectNICsOnBoot: payload.ConnectNICs,
		Firmware:          payload.Firmware,
		Cores:             payload.Cores,
		MemoryMiB:         payload.MemoryMiB,
	}
	vmMeta, err := synthesizeCrossToVMware(manifest, synthPayload)
	if err != nil {
		return nil, err
	}
	manifest.VMware = vmMeta

	finalName := vmMeta.Name
	dir := vmware.DatastoreDirName(finalName)

	t, err := deps.newTarget(vmTarget)
	if err != nil {
		return nil, err
	}
	defer func() {
		if cerr := t.Close(context.WithoutCancel(ctx)); cerr != nil {
			r.Log.Warn("could not close target VMware session", "error", cerr.Error())
		}
	}()

	if cerr := t.CleanupRestoredVM(ctx, payload.TargetDatastore, dir, finalName); cerr != nil {
		r.Log.Warn("could not clean previous VM with same name (continuing)", "vm", finalName, "error", cerr.Error())
	}

	cleanupOnFail := func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		if derr := t.DeleteRestoreDir(cctx, payload.TargetDatastore, dir); derr != nil {
			r.Log.Warn("could not delete partial datastore dir after P2V failure", "dir", dir, "error", derr.Error())
		}
	}

	var totalBytes int64
	for _, d := range manifest.Disks {
		totalBytes += d.TotalBytes
	}

	var (
		bytesDone int64
		diskRes   = make([]contracts.ImageDiskResult, 0, len(manifest.Disks))
	)
	for pos, d := range manifest.Disks {
		if err := ctx.Err(); err != nil {
			cleanupOnFail()
			return nil, &CodeError{Code: "E_CANCELED", Message: "migration canceled"}
		}
		rdr, closeSrc, oerr := deps.openDisk(ctx, d)
		if oerr != nil {
			cleanupOnFail()
			return nil, oerr
		}

		pctBase := (pos * 85) / len(manifest.Disks)
		progress(pctBase, fmt.Sprintf("streaming physical disk %d (%s) to VMware datastore %s", d.Index, humanBytes(d.TotalBytes), payload.TargetDatastore), bytesDone)

		h := sha256.New()
		var diskRead int64
		var lastNotify time.Time
		limited := io.LimitReader(rdr, d.TotalBytes)
		wrapped := &migrateCountingReader{
			r: io.TeeReader(limited, h),
			onRead: func(n int) {
				diskRead += int64(n)
				now := time.Now()
				if lastNotify.IsZero() || now.Sub(lastNotify) >= 2*time.Second {
					lastNotify = now
					pct := pctBase
					if totalBytes > 0 {
						pct = int(((bytesDone + diskRead) * 85) / totalBytes)
					}
					progress(pct, fmt.Sprintf("streaming disk %d: %s / %s", d.Index, humanBytes(diskRead), humanBytes(d.TotalBytes)), bytesDone+diskRead)
				}
			},
		}

		uerr := t.UploadFlatDiskForRestore(ctx, payload.TargetDatastore, dir, vmware.DatastoreDiskName(pos), d.TotalBytes, wrapped)
		if closeSrc != nil {
			_ = closeSrc()
		}
		if uerr != nil {
			cleanupOnFail()
			return nil, toCodeError(uerr)
		}
		if diskRead != d.TotalBytes {
			cleanupOnFail()
			return nil, &CodeError{Code: "E_IMAGE_OPEN",
				Message: fmt.Sprintf("short read on physical disk %d: read %d of %d bytes", d.Index, diskRead, d.TotalBytes)}
		}
		bytesDone += d.TotalBytes
		diskRes = append(diskRes, contracts.ImageDiskResult{
			Index:      d.Index,
			Device:     d.DevicePath,
			Table:      d.Table,
			TotalBytes: d.TotalBytes,
			SHA256:     hex.EncodeToString(h.Sum(nil)),
		})
	}

	progress(90, fmt.Sprintf("creating VM %q on VMware", finalName), bytesDone)
	moref, cerr := t.CreateVMFromManifest(ctx, manifest, finalName, payload.TargetDatastore, dir, payload.ConnectNICs)
	if cerr != nil {
		cleanupOnFail()
		return nil, toCodeError(cerr)
	}

	if payload.PowerOn {
		progress(96, fmt.Sprintf("powering on VM %q on VMware", finalName), bytesDone)
		if perr := t.PowerOn(ctx, moref); perr != nil {
			return nil, toCodeError(perr)
		}
	}

	progress(100, fmt.Sprintf("P2V migration to VMware completed (%s)", finalName), bytesDone)
	out := contracts.MigratePVEToVMwareJobResult{
		TargetName:      finalName,
		TargetMoRef:     moref,
		TargetDatastore: payload.TargetDatastore,
		Consistency:     "p2v_live",
		Disks:           diskRes,
		DurationSec:     time.Since(start).Seconds(),
	}
	raw, _ := json.Marshal(out)
	return raw, nil
}

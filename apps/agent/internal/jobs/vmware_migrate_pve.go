// Migración directa VMware (ESXi / vCenter) → Proxmox sin pasar por el
// storage de backup:
//   - MIGRATE_VMWARE_PVE_SEND: conecta a ESXi/vCenter, aplica consistencia
//     (shutdown sin rearrancar origen, cold, snapshot o quiesce), sintetiza la
//     configuración Proxmox con synthesizeVMwareToPVE, abre el lease NFC y
//     transmite los discos en streaming (zstd + zero-skip + SHA-256) al relay
//     de bdr-control hacia el job MIGRATE_PVE_RECV en el nodo Proxmox destino.
package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/jobs/vmware"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/migratestream"
)

// MigrateToPVESend ejecuta el extremo emisor de una migración VMware → Proxmox.
func (r *VMwareRunner) MigrateToPVESend(ctx context.Context, vmCreds *contracts.VMwareCredentials,
	stream MigrateStreamClient, payload contracts.MigrateVMwareToPVESendJobPayload,
	progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	if vmCreds == nil {
		return nil, &CodeError{Code: "E_VMWARE_CREDENTIALS", Message: "missing source VMware credentials"}
	}
	if stream == nil {
		return nil, &CodeError{Code: "E_INTERNAL", Message: "missing migrate stream client"}
	}
	if payload.SessionID == "" {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "missing migration session_id"}
	}
	if strings.TrimSpace(payload.TargetStorage) == "" {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "target_storage is required"}
	}

	c, err := vmware.NewClient(vmwareConfigFrom(vmCreds))
	if err != nil {
		return nil, toCodeError(err)
	}
	defer func() {
		if cerr := c.Close(context.WithoutCancel(ctx)); cerr != nil {
			r.Log.Warn("could not close source VMware session", "error", cerr.Error())
		}
	}()

	progress(2, fmt.Sprintf("connecting to VMware %s", vmware.SanitizeURL(vmCreds.URL)), 0)
	vm, err := c.GetVM(ctx, payload.VMMoRef)
	if err != nil {
		return nil, toCodeError(err)
	}
	srcType := c.Type()
	if payload.VMInstanceUUID != "" && vm.InstanceUUID != payload.VMInstanceUUID {
		return nil, &CodeError{Code: "E_VMWARE_VM_NOT_FOUND",
			Message: fmt.Sprintf("VM %s instance_uuid mismatch (%q != %q)", payload.VMMoRef, vm.InstanceUUID, payload.VMInstanceUUID)}
	}

	mode := strings.ToLower(strings.TrimSpace(payload.ConsistencyMode))
	if mode == "" {
		mode = "shutdown"
	}
	switch mode {
	case "cold", "shutdown", "snapshot", "quiesce":
	default:
		return nil, &CodeError{Code: "E_VALIDATION", Message: fmt.Sprintf("invalid consistency_mode %q", mode)}
	}

	manifest, err := vmware.ManifestFromVM(*vm, vmware.VMwareManifestSource{
		Type:       srcType,
		Endpoint:   vmCreds.URL,
		InstanceID: payload.InstanceID,
		ESXiHost:   vm.HostName,
	}, time.Now().UTC())
	if err != nil {
		return nil, toCodeError(err)
	}
	if _, _, err := synthesizeVMwareToPVE(*manifest, vmwareMigrateSynthPayload(payload), payload.TargetStorage); err != nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: err.Error()}
	}

	orphansDeleted, orphansPending := c.CleanOrphanBDRCustomSnapshots(ctx, payload.VMMoRef, "")
	for _, o := range orphansDeleted {
		r.Log.Warn("orphan BDR snapshot removed", "vm", vm.Name, "snapshot", o)
	}
	for _, o := range orphansPending {
		r.Log.Warn("orphan BDR snapshot could not be removed", "vm", vm.Name, "snapshot", o)
	}

	var consistency string
	var snap *vmware.SnapshotHandle
	switch mode {
	case "cold":
		if vm.PowerState != "poweredOff" {
			return nil, &CodeError{Code: "E_VMWARE_UNSUPPORTED",
				Message: fmt.Sprintf("consistency_mode=cold requires VM %s to be poweredOff (currently %s)", vm.Name, vm.PowerState)}
		}
		consistency = "cold_stopped"
	case "shutdown":
		if vm.PowerState == "poweredOff" {
			consistency = "cold_stopped"
		} else {
			progress(5, fmt.Sprintf("shutting down %s cleanly for migration", vm.Name), 0)
			if err := c.ShutdownGuest(ctx, payload.VMMoRef, 180*time.Second); err != nil {
				if payload.OnShutdownFail == "poweroff" {
					r.Log.Warn("clean shutdown failed; forcing poweroff", "vm", vm.Name, "error", err.Error())
					if perr := c.PowerOff(ctx, payload.VMMoRef); perr != nil {
						return nil, toCodeError(perr)
					}
					consistency = "crash_consistent"
				} else {
					return nil, &CodeError{Code: "E_VMWARE_QUIESCE",
						Message: fmt.Sprintf("clean shutdown of %s failed (VMware Tools missing?): %v", vm.Name, err)}
				}
			} else {
				consistency = "cold_shutdown"
			}
		}
	case "snapshot", "quiesce":
		if vm.PowerState == "poweredOff" {
			mode = "cold"
			consistency = "cold_stopped"
		}
	}

	cleanupSnap := func(h *vmware.SnapshotHandle) {
		if h == nil {
			return
		}
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		if rerr := c.DeleteSnapshot(sctx, h); rerr != nil {
			r.Log.Warn("could not remove temporary migration snapshot", "vm", vm.Name, "snapshot", h.Name, "error", rerr.Error())
		}
	}
	if mode == "snapshot" || mode == "quiesce" {
		quiesce := mode == "quiesce"
		snapName := fmt.Sprintf("%s%d", vmware.BDRCustomSnapshotPrefix, time.Now().UnixMilli())
		progress(8, fmt.Sprintf("creating temporary snapshot on %s (quiesce=%v)", vm.Name, quiesce), 0)
		h, serr := c.CreateSnapshot(ctx, payload.VMMoRef, snapName, "Temporary BDR snapshot for direct Proxmox migration", quiesce)
		if serr != nil && quiesce {
			r.Log.Warn("quiesce failed; retrying snapshot without quiesce", "vm", vm.Name, "error", serr.Error())
			h, serr = c.CreateSnapshot(ctx, payload.VMMoRef, snapName, "Temporary BDR snapshot for direct Proxmox migration", false)
			quiesce = false
		}
		if serr != nil {
			return nil, toCodeError(serr)
		}
		snap = h
		defer cleanupSnap(snap)
		if quiesce {
			consistency = "filesystem_consistent"
		} else {
			consistency = "crash_consistent"
		}
	}

	manifest.AgentID = r.AgentID
	manifest.Consistency = consistency
	manifest.CapturedAt = time.Now().UTC().Format(time.RFC3339)

	var export *vmware.NFCExport
	if snap != nil {
		progress(12, "opening NFC snapshot export lease", 0)
		export, err = c.ExportVMSnapshot(ctx, payload.VMMoRef, &snap.MoRef)
		if err != nil && (vmware.CodeOf(err) == vmware.CodeUnsupported || strings.Contains(err.Error(), "not supported")) {
			progress(12, "ExportSnapshot unsupported (ESXi standalone); falling back to ExportVM", 0)
			export, err = c.ExportVM(ctx, payload.VMMoRef)
		}
	} else {
		progress(12, "opening NFC export lease", 0)
		export, err = c.ExportVM(ctx, payload.VMMoRef)
	}
	if err != nil {
		return nil, toCodeError(err)
	}

	openDisk := func(diskIndex int, deviceKey int32) (io.Reader, int64, error) {
		var meta *contracts.VMwareDiskMeta
		for i := range vm.Disks {
			if vm.Disks[i].DeviceKey == deviceKey {
				meta = &vm.Disks[i]
				break
			}
		}
		if meta == nil {
			return nil, 0, vmware.Errorf(vmware.CodeNFC, "disk %d not found in inventory", deviceKey)
		}
		dev := export.DeviceForDisk(*meta, vm.Disks)
		if dev == nil {
			return nil, 0, vmware.Errorf(vmware.CodeNFC, "NFC lease missing device %d (disk %d)", deviceKey, diskIndex)
		}
		return export.Open(ctx, dev)
	}

	var res json.RawMessage
	var sendErr error
	func() {
		defer func() {
			if sendErr != nil {
				export.Fail(context.WithoutCancel(ctx), "migration failed")
			} else {
				export.CloseOK(context.WithoutCancel(ctx))
			}
		}()
		res, sendErr = r.migrateVMwareToPVESendWithOpener(ctx, stream, manifest, payload, consistency, openDisk, progress)
	}()
	return res, sendErr
}

func (r *VMwareRunner) migrateVMwareToPVESendWithOpener(
	ctx context.Context,
	stream MigrateStreamClient,
	manifest *pkgimg.Manifest,
	payload contracts.MigrateVMwareToPVESendJobPayload,
	consistency string,
	openDisk diskStreamOpener,
	progress func(percent int, msg string, bytesDone int64),
) (json.RawMessage, error) {

	start := time.Now()
	if manifest == nil || manifest.VMware == nil || len(manifest.Disks) == 0 {
		return nil, &CodeError{Code: "E_VMWARE_UNSUPPORTED", Message: "VM has no exportable disks"}
	}

	vmMeta, diskKeyMap, err := synthesizeVMwareToPVE(*manifest, vmwareMigrateSynthPayload(payload), payload.TargetStorage)
	if err != nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: err.Error()}
	}

	hdrDisks := make([]migratestream.DiskHeader, 0, len(manifest.Disks))
	var totalBytes int64
	for _, d := range manifest.Disks {
		key := diskKeyMap[d.Index]
		if key == "" {
			key = fmt.Sprintf("scsi%d", d.Index)
		}
		hdrDisks = append(hdrDisks, migratestream.DiskHeader{
			Index:        d.Index,
			Key:          key,
			VirtualBytes: d.TotalBytes,
		})
		totalBytes += d.TotalBytes
	}

	hdr := migratestream.Header{
		VMName: vmMeta.Name,
		Config: vmMeta.Config,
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
		diskRes    = make([]contracts.ImageDiskResult, 0, len(manifest.Disks))
		lastNotify time.Time
	)
	for pos, d := range manifest.Disks {
		if err := ctx.Err(); err != nil {
			_ = pw.CloseWithError(err)
			<-pushErrCh
			return nil, &CodeError{Code: "E_CANCELED", Message: "migration canceled"}
		}
		devKey, label := deviceKeyForDiskIndex(manifest.VMware, d.Index)
		rdr, nfcCap, oerr := openDisk(d.Index, devKey)
		if oerr != nil {
			_ = pw.CloseWithError(oerr)
			<-pushErrCh
			return nil, toCodeError(oerr)
		}
		sz := d.TotalBytes
		if sz <= 0 {
			sz = nfcCap
		}
		pctBase := 15 + (pos*80)/len(manifest.Disks)
		progress(pctBase, fmt.Sprintf("streaming VMware disk %d (%s, %s) to Proxmox", d.Index, label, humanBytes(sz)), bytesDone)

		sha, wireNow, werr := sw.WriteDisk(ctx, d.Index, rdr, sz, func(rawDone, wireCur int64) {
			now := time.Now()
			if lastNotify.IsZero() || now.Sub(lastNotify) >= 2*time.Second {
				lastNotify = now
				pct := pctBase
				if totalBytes > 0 {
					pct = 15 + int(((bytesDone+rawDone)*80)/totalBytes)
				}
				progress(pct, fmt.Sprintf("streaming disk %d: %s / %s", d.Index, humanBytes(rawDone), humanBytes(sz)), bytesDone+rawDone)
			}
		})
		if closer, ok := rdr.(io.Closer); ok {
			_ = closer.Close()
		}
		if werr != nil {
			_ = pw.CloseWithError(werr)
			<-pushErrCh
			return nil, &CodeError{Code: "E_STREAM", Message: fmt.Sprintf("disk %d: %v", d.Index, werr)}
		}
		wireTotal = wireNow
		bytesDone += sz
		diskRes = append(diskRes, contracts.ImageDiskResult{
			Index:      d.Index,
			Device:     diskKeyMap[d.Index],
			TotalBytes: sz,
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

	progress(100, fmt.Sprintf("VMware → Proxmox stream completed (%s)", vmMeta.Name), bytesDone)
	out := contracts.MigrateVMwareToPVESendJobResult{
		SessionID:     payload.SessionID,
		Consistency:   consistency,
		Disks:         diskRes,
		BytesSentRaw:  bytesDone,
		BytesSentWire: wireTotal,
		DurationSec:   time.Since(start).Seconds(),
	}
	raw, _ := json.Marshal(out)
	return raw, nil
}

func vmwareMigrateSynthPayload(payload contracts.MigrateVMwareToPVESendJobPayload) contracts.RestoreVMJobPayload {
	return contracts.RestoreVMJobPayload{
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
}

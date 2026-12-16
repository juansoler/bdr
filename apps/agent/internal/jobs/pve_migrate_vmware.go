// Migración directa Proxmox → VMware (ESXi / vCenter) sin pasar por el
// storage de backup (S3/Kopia): lee los discos de la VM Proxmox vía qemu-nbd
// (read-only) y los sube en streaming directo al datastore HTTP del destino,
// sintetizando la topología VMware con synthesizeCrossToVMware y creando la VM
// con CreateVMFromManifest.
//
// La VM origen nunca se elimina automáticamente; en modo shutdown permanece
// apagada tras completar la copia para evitar conflictos de red/IP en destino.
package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"runtime"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/jobs/vmware"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
)

type vmwareMigrateTarget interface {
	CleanupRestoredVM(ctx context.Context, dsMoref, dir, vmName string) error
	UploadFlatDiskForRestore(ctx context.Context, dsMoref, dir, diskName string, capacity int64, src io.Reader) error
	CreateVMFromManifest(ctx context.Context, manifest *pkgimg.Manifest, finalName, dsMoref, dir string, connectNICs bool) (moref string, err error)
	DeleteRestoreDir(ctx context.Context, dsMoref, dir string) error
	PowerOn(ctx context.Context, moref string) error
	Close(ctx context.Context) error
}

type realVMwareMigrateTarget struct {
	c *vmware.Client
}

func (a realVMwareMigrateTarget) CleanupRestoredVM(ctx context.Context, dsMoref, dir, vmName string) error {
	return a.c.CleanupRestoredVM(ctx, dsMoref, dir, vmName)
}
func (a realVMwareMigrateTarget) UploadFlatDiskForRestore(ctx context.Context, dsMoref, dir, diskName string, capacity int64, src io.Reader) error {
	return a.c.UploadFlatDiskForRestore(ctx, dsMoref, dir, diskName, capacity, src)
}
func (a realVMwareMigrateTarget) CreateVMFromManifest(ctx context.Context, manifest *pkgimg.Manifest, finalName, dsMoref, dir string, connectNICs bool) (string, error) {
	vm, err := a.c.CreateVMFromManifest(ctx, manifest, finalName, dsMoref, dir, connectNICs)
	if err != nil {
		return "", err
	}
	return vm.Reference().Value, nil
}
func (a realVMwareMigrateTarget) DeleteRestoreDir(ctx context.Context, dsMoref, dir string) error {
	return a.c.DeleteRestoreDir(ctx, dsMoref, dir)
}
func (a realVMwareMigrateTarget) PowerOn(ctx context.Context, moref string) error {
	return a.c.PowerOn(ctx, moref)
}
func (a realVMwareMigrateTarget) Close(ctx context.Context) error {
	return a.c.Close(ctx)
}

type pveMigrateVMwareDeps struct {
	openDisk  func(ctx context.Context, d vmDisk) (io.ReadCloser, int64, func(), error)
	newTarget func(creds *contracts.VMwareCredentials) (vmwareMigrateTarget, error)
}

// MigratePVEToVMware ejecuta una migración directa desde Proxmox hacia VMware.
func (r *VMRunner) MigratePVEToVMware(ctx context.Context, vmTarget *contracts.VMwareCredentials,
	payload contracts.MigratePVEToVMwareJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	if vmTarget == nil {
		return nil, &CodeError{Code: "E_VMWARE_CREDENTIALS", Message: "missing target VMware credentials"}
	}
	if payload.TargetDatastore == "" {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "target_datastore is required"}
	}

	prep, err := r.preparePVEDisks(ctx, payload.VMID, payload.Name, payload.ConsistencyMode, false, progress)
	if err != nil {
		return nil, err
	}
	defer prep.cleanup()

	deps := pveMigrateVMwareDeps{
		openDisk: func(ctx context.Context, d vmDisk) (io.ReadCloser, int64, func(), error) {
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
		},
		newTarget: func(creds *contracts.VMwareCredentials) (vmwareMigrateTarget, error) {
			c, err := vmware.NewClient(vmwareConfigFrom(creds))
			if err != nil {
				return nil, toCodeError(err)
			}
			return realVMwareMigrateTarget{c: c}, nil
		},
	}

	return r.migratePVEToVMwareWithDeps(ctx, vmTarget, payload, prep, deps, progress)
}

func (r *VMRunner) migratePVEToVMwareWithDeps(
	ctx context.Context,
	vmTarget *contracts.VMwareCredentials,
	payload contracts.MigratePVEToVMwareJobPayload,
	prep *preparedPVEDisks,
	deps pveMigrateVMwareDeps,
	progress func(percent int, msg string, bytesDone int64),
) (json.RawMessage, error) {

	start := time.Now()
	if len(prep.Disks) == 0 {
		return nil, &CodeError{Code: "E_VM_DISKS", Message: "the VM has no disks to migrate"}
	}

	// Calcular tamaños virtuales conocidos antes de sintetizar la topología.
	manifestDisks := make([]pkgimg.Disk, 0, len(prep.Disks))
	var totalBytes int64
	for i, d := range prep.Disks {
		sz := d.Virtual
		if sz <= 0 {
			sz = d.SizeG << 30
		}
		if sz <= 0 {
			sz = d.Total
		}
		manifestDisks = append(manifestDisks, pkgimg.Disk{
			Index:      i,
			DevicePath: d.Volid,
			Table:      d.Volid,
			TotalBytes: sz,
		})
		totalBytes += sz
	}

	vmName := prep.Name
	if vmName == "" {
		vmName = fmt.Sprintf("vm%d", payload.VMID)
	}
	manifest := &pkgimg.Manifest{
		SchemaVersion: 1,
		Kind:          "vm",
		Host: pkgimg.Host{
			Hostname:  vmName,
			OSFamily:  guestOSFamily(prep.Config["ostype"]),
			OSVersion: prep.Config["ostype"],
			Arch:      runtime.GOARCH,
		},
		VM: &pkgimg.VM{
			VMID:   payload.VMID,
			Name:   vmName,
			Node:   payload.Node,
			Config: prep.Config,
		},
		Disks: manifestDisks,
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
			r.Log.Warn("could not delete partial datastore dir after migration failure", "dir", dir, "error", derr.Error())
		}
	}

	var (
		bytesDone int64
		diskRes   = make([]contracts.ImageDiskResult, 0, len(prep.Disks))
	)
	for i, d := range prep.Disks {
		if err := ctx.Err(); err != nil {
			cleanupOnFail()
			return nil, &CodeError{Code: "E_CANCELED", Message: "migration canceled"}
		}

		src, diskSize, closeDisk, oerr := deps.openDisk(ctx, d)
		if oerr != nil {
			cleanupOnFail()
			return nil, oerr
		}
		if diskSize > 0 && i < len(manifest.VMware.Disks) {
			manifest.VMware.Disks[i].CapacityBytes = diskSize
		}

		pctBase := (i * 85) / len(prep.Disks)
		progress(pctBase, fmt.Sprintf("streaming disk %d (%s) directly to VMware datastore %s", i, humanBytes(diskSize), payload.TargetDatastore), bytesDone)

		h := sha256.New()
		var diskRead int64
		var lastNotify time.Time
		limited := io.LimitReader(src, diskSize)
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
					progress(pct, fmt.Sprintf("streaming disk %d: %s / %s", i, humanBytes(diskRead), humanBytes(diskSize)), bytesDone+diskRead)
				}
			},
		}

		uerr := t.UploadFlatDiskForRestore(ctx, payload.TargetDatastore, dir, vmware.DatastoreDiskName(i), diskSize, wrapped)
		_ = src.Close()
		closeDisk()
		if uerr != nil {
			cleanupOnFail()
			return nil, toCodeError(uerr)
		}
		if diskRead != diskSize {
			cleanupOnFail()
			return nil, &CodeError{Code: "E_VM_NBD",
				Message: fmt.Sprintf("short read on disk %d (%s): read %d of %d bytes", i, d.Volid, diskRead, diskSize)}
		}
		bytesDone += diskSize
		diskRes = append(diskRes, contracts.ImageDiskResult{
			Index:      i,
			Device:     d.Volid,
			TotalBytes: diskSize,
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

	progress(100, fmt.Sprintf("migration to VMware completed (%s)", finalName), bytesDone)
	out := contracts.MigratePVEToVMwareJobResult{
		TargetName:      finalName,
		TargetMoRef:     moref,
		TargetDatastore: payload.TargetDatastore,
		Consistency:     prep.Consistency,
		Disks:           diskRes,
		DurationSec:     time.Since(start).Seconds(),
	}
	raw, _ := json.Marshal(out)
	return raw, nil
}

type migrateCountingReader struct {
	r      io.Reader
	onRead func(int)
}

func (m *migrateCountingReader) Read(p []byte) (int, error) {
	n, err := m.r.Read(p)
	if n > 0 && m.onRead != nil {
		m.onRead(n)
	}
	return n, err
}

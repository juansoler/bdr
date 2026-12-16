package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"testing"

	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/logging"
)

type fakeVMwareMigrateTarget struct {
	uploaded     map[string][]byte
	createdName  string
	createdDir   string
	createdDisks int
	deletedDirs  []string
	poweredOn    string
	failOnUpload int // 1-based disk number to fail
}

func (f *fakeVMwareMigrateTarget) CleanupRestoredVM(ctx context.Context, dsMoref, dir, vmName string) error {
	return nil
}

func (f *fakeVMwareMigrateTarget) UploadFlatDiskForRestore(ctx context.Context, dsMoref, dir, diskName string, capacity int64, src io.Reader) error {
	if f.uploaded == nil {
		f.uploaded = map[string][]byte{}
	}
	if f.failOnUpload > 0 && len(f.uploaded)+1 == f.failOnUpload {
		return errors.New("simulated upload error")
	}
	b, err := io.ReadAll(src)
	if err != nil {
		return err
	}
	if int64(len(b)) != capacity {
		return errors.New("capacity mismatch")
	}
	f.uploaded[diskName] = b
	return nil
}

func (f *fakeVMwareMigrateTarget) CreateVMFromManifest(ctx context.Context, manifest *pkgimg.Manifest, finalName, dsMoref, dir string, connectNICs bool) (string, error) {
	f.createdName = finalName
	f.createdDir = dir
	f.createdDisks = len(manifest.VMware.Disks)
	return "vm-999", nil
}

func (f *fakeVMwareMigrateTarget) DeleteRestoreDir(ctx context.Context, dsMoref, dir string) error {
	f.deletedDirs = append(f.deletedDirs, dir)
	return nil
}

func (f *fakeVMwareMigrateTarget) PowerOn(ctx context.Context, moref string) error {
	f.poweredOn = moref
	return nil
}

func (f *fakeVMwareMigrateTarget) Close(ctx context.Context) error { return nil }

func TestMigratePVEToVMwareSuccessAndCleanup(t *testing.T) {
	r := NewVMRunner(t.TempDir(), logging.NewWithWriter(io.Discard, "error"))
	disk0 := bytes.Repeat([]byte("PVE-DISK-0-"), 1024)
	disk1 := bytes.Repeat([]byte("PVE-DISK-1-"), 512)

	prep := &preparedPVEDisks{
		Name: "web-pve",
		Config: map[string]string{
			"name":   "web-pve",
			"cores":  "4",
			"memory": "4096",
			"ostype": "l26",
			"net0":   "virtio=AA:BB:CC:DD:EE:FF,bridge=vmbr0",
		},
		Disks: []vmDisk{
			{Key: "scsi0", Volid: "local-lvm:vm-100-disk-0", Virtual: int64(len(disk0))},
			{Key: "scsi1", Volid: "local-lvm:vm-100-disk-1", Virtual: int64(len(disk1))},
		},
		Consistency: "cold_shutdown",
		cleanup:     func() {},
	}

	fakeTarget := &fakeVMwareMigrateTarget{}
	deps := pveMigrateVMwareDeps{
		openDisk: func(ctx context.Context, d vmDisk) (io.ReadCloser, int64, func(), error) {
			if d.Key == "scsi0" {
				return io.NopCloser(bytes.NewReader(disk0)), int64(len(disk0)), func() {}, nil
			}
			return io.NopCloser(bytes.NewReader(disk1)), int64(len(disk1)), func() {}, nil
		},
		newTarget: func(creds *contracts.VMwareCredentials) (vmwareMigrateTarget, error) {
			return fakeTarget, nil
		},
	}

	payload := contracts.MigratePVEToVMwareJobPayload{
		InstanceID:       "pve-1",
		VMID:             100,
		TargetInstanceID: "vmw-1",
		TargetDatastore:  "datastore1",
		TargetName:       "web-migrated",
		DiskController:   "lsilogicsas",
		PowerOn:          true,
	}
	raw, err := r.migratePVEToVMwareWithDeps(context.Background(), &contracts.VMwareCredentials{InstanceID: "vmw-1"}, payload, prep, deps, func(int, string, int64) {})
	if err != nil {
		t.Fatalf("migratePVEToVMwareWithDeps: %v", err)
	}
	var res contracts.MigratePVEToVMwareJobResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if res.TargetName != "web-migrated" || res.TargetMoRef != "vm-999" || len(res.Disks) != 2 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if fakeTarget.poweredOn != "vm-999" {
		t.Fatalf("expected PowerOn vm-999, got %q", fakeTarget.poweredOn)
	}
	sum0 := sha256.Sum256(disk0)
	if res.Disks[0].SHA256 != hex.EncodeToString(sum0[:]) {
		t.Fatalf("sha256 mismatch on disk 0")
	}

	// Verificar limpieza del datastore si falla el segundo disco.
	failTarget := &fakeVMwareMigrateTarget{failOnUpload: 2}
	deps.newTarget = func(creds *contracts.VMwareCredentials) (vmwareMigrateTarget, error) {
		return failTarget, nil
	}
	_, err = r.migratePVEToVMwareWithDeps(context.Background(), &contracts.VMwareCredentials{InstanceID: "vmw-1"}, payload, prep, deps, func(int, string, int64) {})
	if err == nil {
		t.Fatal("expected error when second disk upload fails")
	}
	if len(failTarget.deletedDirs) != 1 {
		t.Fatalf("expected DeleteRestoreDir cleanup on failure, got %v", failTarget.deletedDirs)
	}
}

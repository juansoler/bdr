package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"sync"
	"testing"

	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/logging"
)

func TestMigratePhysicalToPVEEndToEnd(t *testing.T) {
	imgRunner := NewImageRunner(t.TempDir(), logging.NewWithWriter(io.Discard, "error"), "", "")
	pveRunner := NewVMRunner(t.TempDir(), logging.NewWithWriter(io.Discard, "error"))

	// 2 MiB: 1 MiB de datos + 1 MiB de ceros (NTFS bitmap / espacio libre).
	d0 := make([]byte, 2*1024*1024)
	for i := 0; i < 1024*1024; i++ {
		d0[i] = byte((i*19 + 7) % 251)
	}

	manifest := pkgimg.Manifest{
		SchemaVersion: 1,
		Kind:          "image",
		Host:          pkgimg.Host{Hostname: "win-srv-01", OSFamily: "windows"},
		Security:      pkgimg.Security{BootMode: "uefi"},
		Disks: []pkgimg.Disk{
			{Index: 0, DevicePath: `\\.\PhysicalDrive0`, Table: "gpt", TotalBytes: int64(len(d0))},
		},
		RestoreHints: pkgimg.RestoreHints{ExpectedFirmware: "uefi", SystemDisk: 0},
	}

	stream := newPipeStreamClient()
	prov := &fakeRecvProvisioner{}

	var (
		wg      sync.WaitGroup
		sendRaw json.RawMessage
		sendErr error
		recvRaw json.RawMessage
		recvErr error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		sendRaw, sendErr = imgRunner.migratePhysicalToPVESendWithOpener(
			context.Background(),
			stream,
			manifest,
			contracts.MigratePhysicalToPVESendJobPayload{
				AgentID:       "ag-phys",
				SessionID:     "sess-p2v-pve",
				TargetStorage: "local-lvm",
				TargetName:    "win-srv-pve",
			},
			func(ctx context.Context, d pkgimg.Disk) (io.Reader, func() error, error) {
				return bytes.NewReader(d0), func() error { return nil }, nil
			},
			func(int, string, int64) {},
		)
	}()
	go func() {
		defer wg.Done()
		recvRaw, recvErr = pveRunner.migratePVERecvWithProvisioner(
			context.Background(),
			stream,
			contracts.MigratePVERecvJobPayload{
				InstanceID:    "pve-1",
				TargetStorage: "local-lvm",
				TargetName:    "win-srv-pve",
				SessionID:     "sess-p2v-pve",
			},
			prov,
			func(int, string, int64) {},
		)
	}()
	wg.Wait()

	if sendErr != nil {
		t.Fatalf("MigrateToPVESend: %v", sendErr)
	}
	if recvErr != nil {
		t.Fatalf("MigratePVERecv: %v", recvErr)
	}

	var sRes contracts.MigratePVESendJobResult
	var rRes contracts.MigratePVERecvJobResult
	_ = json.Unmarshal(sendRaw, &sRes)
	_ = json.Unmarshal(recvRaw, &rRes)

	if sRes.BytesSentWire >= sRes.BytesSentRaw {
		t.Fatalf("expected wire bytes (%d) < raw bytes (%d)", sRes.BytesSentWire, sRes.BytesSentRaw)
	}
	gotTarget := prov.targets["sata0"]
	if gotTarget == nil || gotTarget.seeks != 1 {
		t.Fatalf("expected sata0 with 1 zero-seek, got %+v", gotTarget)
	}
	if !bytes.Equal(gotTarget.buf, d0) {
		t.Fatalf("migrated disk bytes mismatch")
	}
	sum := sha256.Sum256(d0)
	if rRes.Disks[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("SHA256 mismatch")
	}
}

func TestMigratePhysicalToVMwareSuccessAndCleanup(t *testing.T) {
	imgRunner := NewImageRunner(t.TempDir(), logging.NewWithWriter(io.Discard, "error"), "", "")
	d0 := bytes.Repeat([]byte("PHYS-WIN-"), 1024)

	manifest := &pkgimg.Manifest{
		SchemaVersion: 1,
		Kind:          "image",
		Host:          pkgimg.Host{Hostname: "win-srv-02", OSFamily: "windows"},
		Security:      pkgimg.Security{BootMode: "uefi"},
		Disks: []pkgimg.Disk{
			{Index: 0, DevicePath: `\\.\PhysicalDrive0`, Table: "gpt", TotalBytes: int64(len(d0))},
		},
		RestoreHints: pkgimg.RestoreHints{ExpectedFirmware: "uefi", SystemDisk: 0},
	}

	fakeTarget := &fakeVMwareMigrateTarget{}
	deps := physicalToVMwareDeps{
		openDisk: func(ctx context.Context, d pkgimg.Disk) (io.Reader, func() error, error) {
			return bytes.NewReader(d0), func() error { return nil }, nil
		},
		newTarget: func(creds *contracts.VMwareCredentials) (vmwareMigrateTarget, error) {
			return fakeTarget, nil
		},
	}

	payload := contracts.MigratePhysicalToVMwareJobPayload{
		AgentID:          "ag-phys",
		TargetInstanceID: "vmw-1",
		TargetDatastore:  "datastore1",
		TargetName:       "win-srv-vmw",
		DiskController:   "lsilogicsas",
		PowerOn:          true,
	}
	raw, err := imgRunner.migratePhysicalToVMwareWithDeps(context.Background(), &contracts.VMwareCredentials{InstanceID: "vmw-1"}, manifest, payload, deps, func(int, string, int64) {})
	if err != nil {
		t.Fatalf("migratePhysicalToVMwareWithDeps: %v", err)
	}
	var res contracts.MigratePVEToVMwareJobResult
	_ = json.Unmarshal(raw, &res)
	if res.TargetName != "win-srv-vmw" || res.TargetMoRef != "vm-999" || fakeTarget.poweredOn != "vm-999" {
		t.Fatalf("unexpected result: %+v poweredOn=%q", res, fakeTarget.poweredOn)
	}
	sum := sha256.Sum256(d0)
	if res.Disks[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("SHA256 mismatch")
	}

	// Verificar limpieza ante fallo de subida.
	failTarget := &fakeVMwareMigrateTarget{failOnUpload: 1}
	deps.newTarget = func(creds *contracts.VMwareCredentials) (vmwareMigrateTarget, error) {
		return failTarget, nil
	}
	_, err = imgRunner.migratePhysicalToVMwareWithDeps(context.Background(), &contracts.VMwareCredentials{InstanceID: "vmw-1"}, manifest, payload, deps, func(int, string, int64) {})
	if err == nil || len(failTarget.deletedDirs) != 1 {
		t.Fatalf("expected error + DeleteRestoreDir cleanup, err=%v deleted=%v", err, failTarget.deletedDirs)
	}
}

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

func TestMigrateVMwareToPVESendRecvEndToEnd(t *testing.T) {
	vmwRunner := NewVMwareRunner(t.TempDir(), logging.NewWithWriter(io.Discard, "error"))
	pveRunner := NewVMRunner(t.TempDir(), logging.NewWithWriter(io.Discard, "error"))

	// 2 MiB: 1 MiB de datos + 1 MiB de ceros.
	d0 := make([]byte, 2*1024*1024)
	for i := 0; i < 1024*1024; i++ {
		d0[i] = byte((i*17 + 9) % 251)
	}

	manifest := &pkgimg.Manifest{
		SchemaVersion: pkgimg.SchemaVersionV2,
		Provider:      pkgimg.ProviderVMware,
		Kind:          "vm",
		Host:          pkgimg.Host{Hostname: "win-esxi", OSFamily: "windows"},
		Disks: []pkgimg.Disk{
			{Index: 0, DevicePath: "[ds1] win-esxi/win-esxi.vmdk", TotalBytes: int64(len(d0))},
		},
		VMware: &pkgimg.VMwareVMInfo{
			Name:     "win-esxi",
			Firmware: "efi",
			Hardware: pkgimg.VMwareHardware{NumCPU: 4, MemoryMB: 8192},
			Disks: []pkgimg.VMwareDisk{
				{DeviceKey: 2000, Label: "Hard disk 1", CapacityBytes: int64(len(d0)), Supported: true},
			},
			Networks: []pkgimg.VMwareNIC{
				{DeviceKey: 4000, Label: "Network adapter 1", NetworkName: "VM Network"},
			},
		},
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
		sendRaw, sendErr = vmwRunner.migrateVMwareToPVESendWithOpener(
			context.Background(),
			stream,
			manifest,
			contracts.MigrateVMwareToPVESendJobPayload{
				InstanceID:    "vmw-1",
				VMMoRef:       "vm-42",
				TargetStorage: "local-lvm",
				TargetName:    "win-migrated",
				DiskBus:       "sata",
				SessionID:     "sess-vmw-pve",
			},
			"cold_shutdown",
			func(diskIndex int, deviceKey int32) (io.Reader, int64, error) {
				return bytes.NewReader(d0), int64(len(d0)), nil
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
				TargetName:    "win-migrated",
				SessionID:     "sess-vmw-pve",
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

	var sRes contracts.MigrateVMwareToPVESendJobResult
	var rRes contracts.MigratePVERecvJobResult
	_ = json.Unmarshal(sendRaw, &sRes)
	_ = json.Unmarshal(recvRaw, &rRes)

	if sRes.BytesSentWire >= sRes.BytesSentRaw {
		t.Fatalf("expected wire bytes (%d) < raw bytes (%d)", sRes.BytesSentWire, sRes.BytesSentRaw)
	}
	if rRes.TargetName != "win-migrated" || !prov.finalized || prov.destroyed {
		t.Fatalf("unexpected recv state: res=%+v finalized=%v destroyed=%v", rRes, prov.finalized, prov.destroyed)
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

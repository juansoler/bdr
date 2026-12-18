package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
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

func TestSynthesizeVMwareToPVE15DisksBusLimits(t *testing.T) {
	disks := make([]pkgimg.Disk, 15)
	vmwDisks := make([]pkgimg.VMwareDisk, 15)
	for i := 0; i < 15; i++ {
		disks[i] = pkgimg.Disk{
			Index:      i,
			DevicePath: fmt.Sprintf("[datastore] vcenter/vcenter_%d.vmdk", i),
			TotalBytes: 10 * 1024 * 1024 * 1024,
		}
		vmwDisks[i] = pkgimg.VMwareDisk{
			DeviceKey:     int32(2000 + i),
			Label:         fmt.Sprintf("Hard disk %d", i+1),
			CapacityBytes: 10 * 1024 * 1024 * 1024,
			Supported:     true,
		}
	}
	manifest := pkgimg.Manifest{
		SchemaVersion: pkgimg.SchemaVersionV2,
		Provider:      pkgimg.ProviderVMware,
		Kind:          "vm",
		Host:          pkgimg.Host{Hostname: "vcenter", OSFamily: "linux"},
		Disks:         disks,
		VMware: &pkgimg.VMwareVMInfo{
			Name:     "vcenter",
			Firmware: "bios",
			Hardware: pkgimg.VMwareHardware{NumCPU: 2, MemoryMB: 8192},
			Disks:    vmwDisks,
		},
	}

	if _, _, err := synthesizeVMwareToPVE(manifest, contracts.RestoreVMJobPayload{DiskBus: "sata"}, "DATA1"); err == nil || !strings.Contains(err.Error(), "at most 6 disks") {
		t.Fatalf("expected SATA 6-disk limit error, got %v", err)
	}

	vmMeta, keyMap, err := synthesizeVMwareToPVE(manifest, contracts.RestoreVMJobPayload{DiskBus: "scsi"}, "DATA1")
	if err != nil {
		t.Fatalf("synthesizeVMwareToPVE scsi 15 disks: %v", err)
	}
	for i := 0; i < 15; i++ {
		want := fmt.Sprintf("scsi%d", i)
		if keyMap[i] != want {
			t.Fatalf("disk %d: keyMap=%q, want %q", i, keyMap[i], want)
		}
		if _, ok := vmMeta.Config[want]; !ok {
			t.Fatalf("missing %s in synthesized config", want)
		}
	}
}

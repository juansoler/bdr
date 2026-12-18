package vmware

import (
	"fmt"
	"testing"

	"github.com/vmware/govmomi/vim25/types"

	"github.com/juansoler/bdr/packages/contracts"
)

func TestDeviceForDiskESXi15DisksNaturalOrder(t *testing.T) {
	// Simula la VM vcenter (MoRef 20) en ESXi standalone: 15 discos con
	// device_key 2000..2006 y 2008..2015 (salta unit 7 del controlador SCSI)
	// y DeviceUrl en orden lexicográfico (:1, :10..:15, :2..:9) más una
	// entrada no-disco (Disk=false).
	units := []int{0, 1, 2, 3, 4, 5, 6, 8, 9, 10, 11, 12, 13, 14, 15}
	allDisks := make([]contracts.VMwareDiskMeta, 0, len(units))
	for _, u := range units {
		allDisks = append(allDisks, contracts.VMwareDiskMeta{
			DeviceKey: int32(2000 + u),
			Label:     fmt.Sprintf("Hard disk %d", len(allDisks)+1),
			Supported: true,
		})
	}

	isDisk := true
	isNotDisk := false
	devices := []types.HttpNfcLeaseDeviceUrl{
		{Key: "/20/nvram", Url: "https://*/ha-nfc/nvram", Disk: &isNotDisk},
		{Key: "/20/VirtualLsiLogicController0:10", Url: "https://*/ha-nfc/disk10.vmdk", Disk: &isDisk},
		{Key: "/20/VirtualLsiLogicController0:11", Url: "https://*/ha-nfc/disk11.vmdk", Disk: &isDisk},
		{Key: "/20/VirtualLsiLogicController0:12", Url: "https://*/ha-nfc/disk12.vmdk", Disk: &isDisk},
		{Key: "/20/VirtualLsiLogicController0:13", Url: "https://*/ha-nfc/disk13.vmdk", Disk: &isDisk},
		{Key: "/20/VirtualLsiLogicController0:14", Url: "https://*/ha-nfc/disk14.vmdk", Disk: &isDisk},
		{Key: "/20/VirtualLsiLogicController0:15", Url: "https://*/ha-nfc/disk15.vmdk", Disk: &isDisk},
		{Key: "/20/VirtualLsiLogicController0:0", Url: "https://*/ha-nfc/disk0.vmdk", Disk: &isDisk},
		{Key: "/20/VirtualLsiLogicController0:1", Url: "https://*/ha-nfc/disk1.vmdk", Disk: &isDisk},
		{Key: "/20/VirtualLsiLogicController0:2", Url: "https://*/ha-nfc/disk2.vmdk", Disk: &isDisk},
		{Key: "/20/VirtualLsiLogicController0:3", Url: "https://*/ha-nfc/disk3.vmdk", Disk: &isDisk},
		{Key: "/20/VirtualLsiLogicController0:4", Url: "https://*/ha-nfc/disk4.vmdk", Disk: &isDisk},
		{Key: "/20/VirtualLsiLogicController0:5", Url: "https://*/ha-nfc/disk5.vmdk", Disk: &isDisk},
		{Key: "/20/VirtualLsiLogicController0:6", Url: "https://*/ha-nfc/disk6.vmdk", Disk: &isDisk},
		{Key: "/20/VirtualLsiLogicController0:8", Url: "https://*/ha-nfc/disk8.vmdk", Disk: &isDisk},
		{Key: "/20/VirtualLsiLogicController0:9", Url: "https://*/ha-nfc/disk9.vmdk", Disk: &isDisk},
	}

	exp := &NFCExport{Devices: devices}
	for _, d := range allDisks {
		u := int(d.DeviceKey - 2000)
		got := exp.DeviceForDisk(d, allDisks)
		if got == nil {
			t.Fatalf("disk %d: got nil device", d.DeviceKey)
		}
		wantKey := fmt.Sprintf("/20/VirtualLsiLogicController0:%d", u)
		if got.Key != wantKey {
			t.Fatalf("disk %d: got key %q, want %q", d.DeviceKey, got.Key, wantKey)
		}
	}
}

func TestDeviceForDiskVCenterNumericKey(t *testing.T) {
	isDisk := true
	exp := &NFCExport{
		Devices: []types.HttpNfcLeaseDeviceUrl{
			{Key: "2001", Url: "https://esxi/nfc/2001", Disk: &isDisk},
			{Key: "2000", Url: "https://esxi/nfc/2000", Disk: &isDisk},
		},
	}
	allDisks := []contracts.VMwareDiskMeta{
		{DeviceKey: 2000, Supported: true},
		{DeviceKey: 2001, Supported: true},
	}
	got := exp.DeviceForDisk(allDisks[0], allDisks)
	if got == nil || got.Key != "2000" {
		t.Fatalf("expected direct numeric key 2000, got %+v", got)
	}
}

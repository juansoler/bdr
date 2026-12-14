package vmware

import (
	"context"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25/types"
)

func TestNewRestoredDiskDevice(t *testing.T) {
	old := DiskBacking{
		Key:           2000,
		ControllerKey: 1000,
		UnitNumber:    1,
		FileName:      "[datastore1] bdr-poc/bdr-poc.vmdk",
		DatastoreName: "datastore1",
		Dir:           "bdr-poc",
		BaseName:      "bdr-poc.vmdk",
		CapacityBytes: 16 << 30,
		Label:         "Hard disk 1",
	}
	disk, err := NewRestoredDiskDevice(old, "bdr-restore-abc-disk0", 16<<30)
	if err != nil {
		t.Fatalf("NewRestoredDiskDevice: %v", err)
	}
	if disk.ControllerKey != old.ControllerKey {
		t.Fatalf("controllerKey %d ≠ %d", disk.ControllerKey, old.ControllerKey)
	}
	if disk.UnitNumber == nil || *disk.UnitNumber != old.UnitNumber {
		t.Fatalf("unitNumber %v ≠ %d", disk.UnitNumber, old.UnitNumber)
	}
	if disk.CapacityInKB != old.CapacityBytes/1024 {
		t.Fatalf("capacity %d ≠ %d", disk.CapacityInKB, old.CapacityBytes/1024)
	}
	backing, ok := disk.Backing.(*types.VirtualDiskFlatVer2BackingInfo)
	if !ok {
		t.Fatalf("backing inesperado: %T", disk.Backing)
	}
	want := "[datastore1] bdr-poc/bdr-restore-abc-disk0.vmdk"
	if backing.FileName != want {
		t.Fatalf("fileName %q ≠ %q", backing.FileName, want)
	}
	if backing.DiskMode != "persistent" {
		t.Fatalf("diskMode %q", backing.DiskMode)
	}
	if disk.Key != 0 {
		t.Fatalf("la key la asigna el swap; NewRestoredDiskDevice dejó %d", disk.Key)
	}
}

func TestNewRestoredDiskDeviceExtension(t *testing.T) {
	old := DiskBacking{
		ControllerKey: 1000,
		DatastoreName: "ds",
		Dir:           "vm",
		BaseName:      "vm.vmdk",
		CapacityBytes: 1024,
	}
	disk, err := NewRestoredDiskDevice(old, "nuevo.vmdk", 1024)
	if err != nil {
		t.Fatal(err)
	}
	backing := disk.Backing.(*types.VirtualDiskFlatVer2BackingInfo)
	if backing.FileName != "[ds] vm/nuevo.vmdk" {
		t.Fatalf("fileName %q", backing.FileName)
	}
}

func TestNewRestoredDiskDeviceRejectsRawDisks(t *testing.T) {
	_, err := NewRestoredDiskDevice(DiskBacking{Label: "RDM"}, "x", 1024)
	if err == nil {
		t.Fatal("se esperaba error para un disco sin VMDK estándar")
	}
}

// Con el dispositivo original capturado se conserva el dispositivo completo
// (key, controladora/unidad, label, modo) y solo cambia el fichero.
func TestNewRestoredDiskDevicePreservesOriginalDevice(t *testing.T) {
	unit := int32(3)
	orig := &types.VirtualDisk{
		VirtualDevice: types.VirtualDevice{
			Key:           2032,
			ControllerKey: 1000,
			UnitNumber:    &unit,
			Backing: &types.VirtualDiskFlatVer2BackingInfo{
				VirtualDeviceFileBackingInfo: types.VirtualDeviceFileBackingInfo{
					FileName: "[ds] vm/vm.vmdk",
				},
				DiskMode: "independent_persistent",
			},
			DeviceInfo: &types.Description{Label: "Disco de datos", Summary: "vm.vmdk"},
		},
		CapacityInKB: 8 << 20,
	}
	old := DiskBacking{
		Key: 2032, ControllerKey: 1000, UnitNumber: 3,
		FileName: "[ds] vm/vm.vmdk", DatastoreName: "ds", Dir: "vm", BaseName: "vm.vmdk",
		CapacityBytes: 8 << 30, Label: "Disco de datos", Device: orig,
	}
	disk, err := NewRestoredDiskDevice(old, "bdr-restore-x-disk0", 8<<30)
	if err != nil {
		t.Fatal(err)
	}
	if disk == orig {
		t.Fatal("se debía clonar el dispositivo, no reutilizar el puntero")
	}
	if disk.Key != 2032 || disk.ControllerKey != 1000 || *disk.UnitNumber != 3 {
		t.Fatalf("se perdió la identidad del dispositivo: key=%d ctl=%d unit=%v",
			disk.Key, disk.ControllerKey, disk.UnitNumber)
	}
	backing := disk.Backing.(*types.VirtualDiskFlatVer2BackingInfo)
	if backing.FileName != "[ds] vm/bdr-restore-x-disk0.vmdk" {
		t.Fatalf("fileName %q", backing.FileName)
	}
	if backing.DiskMode != "independent_persistent" {
		t.Fatalf("diskMode alterado: %q", backing.DiskMode)
	}
	if orig.Backing.(*types.VirtualDiskFlatVer2BackingInfo).FileName != "[ds] vm/vm.vmdk" {
		t.Fatal("se mutó el backing del dispositivo original")
	}
}

// TestSwapAndRollbackSim ejercita VMLayout, SwapVMDisks y RollbackVMDisks
// contra el simulador govmomi: el swap debe dejar los discos apuntando a los
// ficheros restaurados y el rollback devolver los originales.
func TestSwapAndRollbackSim(t *testing.T) {
	u, caPEM := startSim(t, simulator.VPX())
	user, pass := simLogin()
	c, err := NewClient(configFor(u, user, pass, true, caPEM))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	defer func() { _ = c.Close(context.Background()) }()

	inv, err := c.Collect(ctx)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	var vmID string
	for _, vm := range inv.VMs {
		if len(vm.Disks) > 0 {
			vmID = vm.MoRefID
			break
		}
	}
	if vmID == "" {
		t.Fatal("el simulador no tiene VMs con discos")
	}
	if err := c.PowerOff(ctx, vmID); err != nil {
		t.Fatalf("PowerOff: %v", err)
	}
	layout, err := c.VMLayout(ctx, vmID)
	if err != nil {
		t.Fatalf("VMLayout: %v", err)
	}
	if len(layout.Disks) == 0 {
		t.Fatal("la VM del simulador no tiene discos")
	}

	var (
		oldDisks []DiskBacking
		newDisks []*types.VirtualDisk
		newPaths []string
	)
	for i, d := range layout.Disks {
		nd, derr := NewRestoredDiskDevice(d, "bdr-restore-test-disk"+string(rune('0'+i)), d.CapacityBytes)
		if derr != nil {
			t.Fatalf("NewRestoredDiskDevice(%d): %v", i, derr)
		}
		bk := nd.Backing.(*types.VirtualDiskFlatVer2BackingInfo)
		// vcsim valida que el fichero de backing exista: se sube un VMDK
		// mínimo al directorio del disco original.
		dsObj, ferr := c.finderFor(ctx).Datastore(ctx, d.DatastoreName)
		if ferr != nil {
			t.Fatalf("Datastore %q: %v", d.DatastoreName, ferr)
		}
		name := "bdr-restore-test-disk" + string(rune('0'+i)) + ".vmdk"
		if uerr := dsObj.Upload(ctx, strings.NewReader("vmdk"), path.Join(d.Dir, name), nil); uerr != nil {
			t.Fatalf("subir %q: %v", name, uerr)
		}
		oldDisks = append(oldDisks, d)
		newDisks = append(newDisks, nd)
		newPaths = append(newPaths, bk.FileName)
	}
	if err := c.SwapVMDisks(ctx, vmID, oldDisks, newDisks); err != nil {
		t.Fatalf("SwapVMDisks: %v", err)
	}
	after, err := c.VMLayout(ctx, vmID)
	if err != nil {
		t.Fatalf("VMLayout tras swap: %v", err)
	}
	if len(after.Disks) != len(oldDisks) {
		t.Fatalf("discos tras swap %d ≠ %d", len(after.Disks), len(oldDisks))
	}
	for i := range after.Disks {
		if !strings.Contains(after.Disks[i].FileName, "bdr-restore-test-disk") {
			t.Fatalf("disco %d no apunta al fichero restaurado: %q", i, after.Disks[i].FileName)
		}
	}

	if err := c.RollbackVMDisks(ctx, vmID, oldDisks, newPaths); err != nil {
		t.Fatalf("RollbackVMDisks: %v", err)
	}
	final, err := c.VMLayout(ctx, vmID)
	if err != nil {
		t.Fatalf("VMLayout tras rollback: %v", err)
	}
	for i := range final.Disks {
		if strings.Contains(final.Disks[i].FileName, "bdr-restore-test-disk") {
			t.Fatalf("disco %d no volvió al original: %q", i, final.Disks[i].FileName)
		}
		if !strings.EqualFold(final.Disks[i].FileName, oldDisks[i].FileName) {
			t.Fatalf("disco %d: %q ≠ %q", i, final.Disks[i].FileName, oldDisks[i].FileName)
		}
	}
}

// El rollback es un no-op si los discos originales siguen attached.
func TestRollbackNoOpWhenOriginalsAttached(t *testing.T) {
	u, caPEM := startSim(t, simulator.VPX())
	user, pass := simLogin()
	c, err := NewClient(configFor(u, user, pass, true, caPEM))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	defer func() { _ = c.Close(context.Background()) }()

	inv, err := c.Collect(ctx)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	var vmID string
	for _, vm := range inv.VMs {
		if len(vm.Disks) > 0 {
			vmID = vm.MoRefID
			break
		}
	}
	if vmID == "" {
		t.Fatal("el simulador no tiene VMs con discos")
	}
	layout, err := c.VMLayout(ctx, vmID)
	if err != nil {
		t.Fatalf("VMLayout: %v", err)
	}
	if err := c.RollbackVMDisks(ctx, vmID, layout.Disks, []string{"[ds] no/existe.vmdk"}); err != nil {
		t.Fatalf("RollbackVMDisks no-op: %v", err)
	}
}

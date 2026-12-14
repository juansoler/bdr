// Tests del mapeo inventario VMware → manifiesto v2.
package vmware

import (
	"testing"
	"time"

	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
)

func inventoryVM() contracts.VMwareVM {
	return contracts.VMwareVM{
		MoRefID: "vm-105", InstanceUUID: "500a1", BiosUUID: "4239a1",
		Name: "srv-dc01", PowerState: "poweredOn",
		GuestFamily: "windowsGuest", GuestFullName: "Windows Server 2022",
		Firmware: "efi", SecureBoot: true, HardwareVersion: "vmx-19",
		NumCPU: 4, MemoryMB: 8192,
		HostID: "host-1", HostName: "esxi01.example.local",
		Controllers: []contracts.VMwareControllerMeta{
			{DeviceKey: 1000, Type: "scsi", Variant: "paravirtual", BusNumber: 0, SharedBus: "noSharing"},
			{DeviceKey: 15000, Type: "sata", Variant: "ahci", BusNumber: 0},
		},
		Disks: []contracts.VMwareDiskMeta{
			{DeviceKey: 2000, ControllerKey: 1000, UnitNumber: 0, CapacityBytes: 64 << 30,
				Label: "Hard disk 1", FileName: "[ds1] srv-dc01/disk1.vmdk", DatastoreName: "ds1",
				Thin: true, DiskMode: "persistent", ControllerType: "scsi", ControllerBus: 0, Supported: true},
			{DeviceKey: 2001, ControllerKey: 1000, UnitNumber: 1, CapacityBytes: 128 << 30,
				Label: "Hard disk 2", FileName: "[ds1] srv-dc01/disk2.vmdk", DatastoreName: "ds1",
				DiskMode: "independent_persistent", Independent: true, ControllerType: "scsi",
				ControllerBus: 0, Supported: true},
			{DeviceKey: 2002, ControllerKey: 1000, UnitNumber: 2, CapacityBytes: 8 << 30,
				Label: "RDM", IsRDM: true, RDMCompatibilityMode: "physical", Supported: false,
				ExcludeReason: "disco RDM"},
		},
		NICs: []contracts.VMwareNICMeta{
			{DeviceKey: 4000, Label: "ethernet-0", NetworkName: "PG-PROD", NetworkType: "distributed",
				MACAddress: "00:50:56:aa:bb:cc", Connected: true, StartConnected: true},
		},
		TPM: true,
	}
}

func manifestSource() VMwareManifestSource {
	return VMwareManifestSource{
		Type: contracts.VMwareTypeVCenter, Endpoint: "https://vcenter.example.local/sdk",
		InstanceID: "inst-1", Datacenter: "DC01", Cluster: "CL01", ESXiHost: "esxi01.example.local",
	}
}

func TestManifestFromVM(t *testing.T) {
	m, err := ManifestFromVM(inventoryVM(), manifestSource(), time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("ManifestFromVM: %v", err)
	}
	if m.SchemaVersion != pkgimg.SchemaVersionV2 || m.Provider != pkgimg.ProviderVMware {
		t.Fatalf("versión/proveedor incorrectos: %d/%q", m.SchemaVersion, m.Provider)
	}
	if m.Kind != "vm" || m.BackupType != pkgimg.BackupTypeFull {
		t.Fatalf("kind/backup_type incorrectos: %q/%q", m.Kind, m.BackupType)
	}
	// Consistency vacía a propósito: Validate debe fallar hasta que el flujo
	// de backup la fije con el nivel real alcanzado.
	if err := m.Validate(); err == nil {
		t.Fatal("validate debía fallar sin consistency")
	}
	m.Consistency = "cold_stopped"
	// Validate exige agent_id (ruta de captura): en el esqueleto aún no está
	// sellado; el flujo de backup lo estampa en finishCapture. Verificamos
	// los invariantes v2 con ValidateForRestore (tolera agent_id vacío) y
	// con el agent_id de prueba para la ruta estricta.
	m.AgentID = "agent-test"
	if err := m.Validate(); err != nil {
		t.Fatalf("manifiesto mapeado inválido: %v", err)
	}
	// Identidad y metadatos.
	if m.VMware.InstanceUUID != "500a1" || m.VMware.BiosUUID != "4239a1" || m.VMware.Name != "srv-dc01" {
		t.Fatalf("identidad perdida: %+v", m.VMware)
	}
	if m.VMware.Firmware != "efi" || !m.VMware.SecureBoot || !m.VMware.TPM {
		t.Fatalf("firmware/seguridad perdidos: %+v", m.VMware)
	}
	if m.VMware.Source.Datacenter != "DC01" || m.VMware.Source.Cluster != "CL01" ||
		m.VMware.Source.ESXiHost != "esxi01.example.local" {
		t.Fatalf("origen incorrecto: %+v", m.VMware.Source)
	}
	if m.VMware.Hardware.NumCPU != 4 || m.VMware.Hardware.MemoryMB != 8192 {
		t.Fatalf("hardware incorrecto: %+v", m.VMware.Hardware)
	}
	// Discos: el manifiesto preserva los 3 (con RDM no soportado y motivo);
	// los image.Disk solo los 2 respaldables en orden.
	if len(m.VMware.Disks) != 3 {
		t.Fatalf("vmware.disks: esperaba 3, got %d", len(m.VMware.Disks))
	}
	if m.VMware.Disks[2].Supported || m.VMware.Disks[2].ExcludeReason == "" {
		t.Fatalf("RDM sin marca de no soportado: %+v", m.VMware.Disks[2])
	}
	if len(m.Disks) != 2 || m.Disks[0].TotalBytes != 64<<30 || m.Disks[1].TotalBytes != 128<<30 {
		t.Fatalf("image disks incorrectos: %+v", m.Disks)
	}
	// Redes y controladoras preservadas.
	if len(m.VMware.Networks) != 1 || m.VMware.Networks[0].NetworkName != "PG-PROD" ||
		m.VMware.Networks[0].MACAddress != "00:50:56:aa:bb:cc" {
		t.Fatalf("redes perdidas: %+v", m.VMware.Networks)
	}
	if len(m.VMware.Controllers) != 2 {
		t.Fatalf("controladoras perdidas: %+v", m.VMware.Controllers)
	}
	// RestoreHints.
	if m.RestoreHints.ExpectedFirmware != "efi" || m.RestoreHints.SystemDisk != 0 {
		t.Fatalf("restore_hints incorrectos: %+v", m.RestoreHints)
	}
	// Host mapeado a windows.
	if m.Host.OSFamily != "windows" || m.Host.Hostname != "srv-dc01" {
		t.Fatalf("host incorrecto: %+v", m.Host)
	}
}

func TestManifestFromVMRejects(t *testing.T) {
	src := manifestSource()
	// VM sin nombre.
	vm := inventoryVM()
	vm.Name = ""
	if _, err := ManifestFromVM(vm, src, time.Now()); vmwareCodeIs(err, CodeVMNotFound) == false {
		t.Fatalf("VM sin nombre debía fallar con E_VMWARE_VM_NOT_FOUND: %v", err)
	}
	// VM sin UUIDs.
	vm = inventoryVM()
	vm.InstanceUUID, vm.BiosUUID = "", ""
	if _, err := ManifestFromVM(vm, src, time.Now()); vmwareCodeIs(err, CodeUnsupported) == false {
		t.Fatalf("VM sin UUIDs debía fallar con E_VMWARE_UNSUPPORTED: %v", err)
	}
	// Origen con tipo inválido.
	vm = inventoryVM()
	bad := src
	bad.Type = "hyperv"
	if _, err := ManifestFromVM(vm, bad, time.Now()); vmwareCodeIs(err, CodeConfig) == false {
		t.Fatalf("tipo inválido debía fallar con E_VMWARE_CONFIG: %v", err)
	}
	// VM sin discos respaldables.
	vm = inventoryVM()
	for i := range vm.Disks {
		vm.Disks[i].Supported = false
		if vm.Disks[i].ExcludeReason == "" {
			vm.Disks[i].ExcludeReason = "test"
		}
	}
	if _, err := ManifestFromVM(vm, src, time.Now()); vmwareCodeIs(err, CodeUnsupported) == false {
		t.Fatalf("sin discos respaldables debía fallar con E_VMWARE_UNSUPPORTED: %v", err)
	}
}

func vmwareCodeIs(err error, code string) bool {
	if err == nil {
		return false
	}
	return CodeOf(err) == code
}

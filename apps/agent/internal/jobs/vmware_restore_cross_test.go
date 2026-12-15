// Tests de la síntesis cross-hipervisor (fase C1): VMware→Proxmox y
// Proxmox/imagen física→VMware. El contenido de los discos es raw en los
// tres proveedores; lo que se sintetiza es la topología de la VM.
package jobs

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
)

// v2VMwareManifestForCross genera un manifiesto v2 VMware sintético con
// discos de los tamaños indicados.
func v2VMwareManifestForCross(size int64, firmware string, tpm bool) *pkgimg.Manifest {
	return &pkgimg.Manifest{
		SchemaVersion: pkgimg.SchemaVersionV2,
		ManifestID:    "vmw-cross-1",
		RunID:         "inst-1",
		AgentID:       "ag-1",
		Kind:          "vm",
		ImageMode:     pkgimg.ModeRawDisk,
		Consistency:   "cold_stopped",
		Provider:      pkgimg.ProviderVMware,
		BackupType:    pkgimg.BackupTypeFull,
		Host:          pkgimg.Host{Hostname: "srv-x", OSFamily: "windowsGuest", OSVersion: "Windows Server 2022", Arch: "amd64"},
		RestoreHints:  pkgimg.RestoreHints{SystemDisk: 0, ExpectedFirmware: firmware},
		Disks: []pkgimg.Disk{
			{Index: 0, Table: "gpt", TotalBytes: size},
			{Index: 1, Table: "gpt", TotalBytes: size},
		},
		VMware: &pkgimg.VMwareVMInfo{
			Name:       "srv-x",
			Firmware:   firmware,
			TPM:        tpm,
			SecureBoot: true,
			Hardware:   pkgimg.VMwareHardware{NumCPU: 6, MemoryMB: 8192},
			Networks:   []pkgimg.VMwareNIC{{DeviceKey: 4000, NetworkName: "VM Network"}},
			Disks: []pkgimg.VMwareDisk{
				{DeviceKey: 2000, Supported: true, CapacityBytes: size},
				{DeviceKey: 2001, Supported: true, CapacityBytes: size},
			},
		},
	}
}

func TestSynthesizeVMwareToPVE(t *testing.T) {
	m := v2VMwareManifestForCross(3<<30, "efi", true)
	payload := contracts.RestoreVMJobPayload{
		TargetName:  "srv-x-restored",
		DiskBus:     "sata",
		NetBridge:   "vmbr1",
		NetModel:    "e1000",
		NetLinkDown: nil, // cross: desconectadas por defecto
	}
	vm, keys, err := synthesizeVMwareToPVE(*m, payload, "local-lvm")
	if err != nil {
		t.Fatalf("synthesizeVMwareToPVE: %v", err)
	}
	if vm.Name != "srv-x-restored" {
		t.Fatalf("nombre: %q", vm.Name)
	}
	if vm.Config["bios"] != "ovmf" {
		t.Fatalf("firmware: %v", vm.Config["bios"])
	}
	if !strings.Contains(vm.Config["efidisk0"], "pre-enrolled-keys=1") {
		t.Fatalf("efidisk0 sin Secure Boot del origen: %v", vm.Config["efidisk0"])
	}
	if !strings.Contains(vm.Config["tpmstate0"], "v2.0") {
		t.Fatalf("vTPM del origen no replicado: %v", vm.Config["tpmstate0"])
	}
	if vm.Config["cores"] != "6" || vm.Config["memory"] != "8192" {
		t.Fatalf("hardware no heredado del origen: cores=%v memory=%v", vm.Config["cores"], vm.Config["memory"])
	}
	if !strings.Contains(vm.Config["net0"], "link_down=1") || !strings.Contains(vm.Config["net0"], "vmbr1") {
		t.Fatalf("NIC no desconectada por defecto: %v", vm.Config["net0"])
	}
	if vm.Config["sata0"] == "" || vm.Config["sata1"] == "" || vm.Config["sata2"] != "" {
		t.Fatalf("claves de disco: %v", keys)
	}
	if keys[0] != "sata0" || keys[1] != "sata1" {
		t.Fatalf("mapa de discos: %+v", keys)
	}
	if vm.Config["boot"] != "order=sata0" {
		t.Fatalf("orden de arranque: %v", vm.Config["boot"])
	}

	// Linux → firmware del manifiesto y bus por defecto scsi/virtio.
	mLinux := v2VMwareManifestForCross(2<<30, "bios", false)
	mLinux.Host.OSFamily = "linuxGuest"
	mLinux.VMware.TPM = false
	vm2, _, err2 := synthesizeVMwareToPVE(*mLinux, contracts.RestoreVMJobPayload{}, "local-lvm")
	if err2 != nil {
		t.Fatalf("síntesis linux: %v", err2)
	}
	if vm2.Config["bios"] != "seabios" {
		t.Fatalf("firmware linux: %v", vm2.Config["bios"])
	}
	if !strings.Contains(vm2.Config["scsi0"], "iothread=1") {
		t.Fatalf("bus scsi por defecto para Linux: %v", vm2.Config["scsi0"])
	}
	if vm2.Config["cores"] != "6" {
		t.Fatalf("cores del origen: %v", vm2.Config["cores"])
	}

	// Override del operador: bus virtio y arranque conectado.
	vm3, _, err3 := synthesizeVMwareToPVE(*mLinux, contracts.RestoreVMJobPayload{
		DiskBus: "virtio", NetModel: "virtio", NetLinkDown: boolRef(false), Cores: 2,
	}, "local-lvm")
	if err3 != nil {
		t.Fatalf("síntesis virtio: %v", err3)
	}
	if vm3.Config["virtio0"] == "" {
		t.Fatalf("bus virtio no aplicado: %v", vm3.Config)
	}
	if strings.Contains(vm3.Config["net0"], "link_down") {
		t.Fatalf("NIC debería quedar conectada: %v", vm3.Config["net0"])
	}
	if vm3.Config["cores"] != "2" {
		t.Fatalf("override de cores: %v", vm3.Config["cores"])
	}

	// Validaciones: bus inválido, storage vacío, SATA con demasiados discos.
	if _, _, err := synthesizeVMwareToPVE(*m, contracts.RestoreVMJobPayload{DiskBus: "ide"}, "local-lvm"); err == nil {
		t.Fatal("bus ide debe rechazarse")
	}
	if _, _, err := synthesizeVMwareToPVE(*m, contracts.RestoreVMJobPayload{}, ""); err == nil {
		t.Fatal("storage vacío debe rechazarse")
	}
}

func TestSynthesizeCrossToVMware(t *testing.T) { // Imagen física (v1): firmware EFI + Secure Boot por hints.
	imageManifest := &pkgimg.Manifest{
		SchemaVersion: pkgimg.SchemaVersion,
		ManifestID:    "img-cross-1",
		RunID:         "run-1",
		AgentID:       "ag-1",
		Kind:          "image",
		ImageMode:     pkgimg.ModeRawDisk,
		Consistency:   "crash_consistent",
		Host:          pkgimg.Host{Hostname: "srv-fisico", OSFamily: "windows", Arch: "amd64"},
		Security:      pkgimg.Security{BootMode: "uefi", SecureBoot: true},
		RestoreHints:  pkgimg.RestoreHints{SystemDisk: 0, ExpectedFirmware: "uefi"},
		Disks: []pkgimg.Disk{
			{Index: 0, Table: "gpt", TotalBytes: 120 << 30},
			{Index: 1, Table: "gpt", TotalBytes: 2 << 30},
		},
	}
	vmMeta, err := synthesizeCrossToVMware(imageManifest, contracts.RestoreVMwareJobPayload{
		TargetName:      "srv-fisico-vmw",
		TargetDatastore: "datastore",
		DiskController:  "pvscsi",
		Network:         "LAB Network",
		Cores:           8,
		MemoryMiB:       16384,
	})
	if err != nil {
		t.Fatalf("synthesizeCrossToVMware: %v", err)
	}
	if vmMeta.Name != "srv-fisico-vmw" || vmMeta.Hardware.NumCPU != 8 || vmMeta.Hardware.MemoryMB != 16384 {
		t.Fatalf("hardware/nombre: %+v", vmMeta)
	}
	if len(vmMeta.Disks) != 2 || vmMeta.Disks[0].CapacityBytes != 120<<30 {
		t.Fatalf("discos sintetizados: %+v", vmMeta.Disks)
	}
	if len(vmMeta.Controllers) != 1 || vmMeta.Controllers[0].Variant != "paravirtual" {
		t.Fatalf("controladora pvscsi: %+v", vmMeta.Controllers)
	}
	if vmMeta.Disks[0].ControllerKey != vmMeta.Controllers[0].DeviceKey {
		t.Fatalf("los discos no cuelgan de la controladora sintética")
	}
	if len(vmMeta.Networks) != 1 || vmMeta.Networks[0].NetworkName != "LAB Network" {
		t.Fatalf("NICs: %+v", vmMeta.Networks)
	}
	if vmMeta.Firmware != "efi" {
		t.Fatalf("firmware: %q", vmMeta.Firmware)
	}

	// VM Proxmox (v1): hardware desde qm config, NICs por netN.
	pveManifest := &pkgimg.Manifest{
		SchemaVersion: pkgimg.SchemaVersion,
		ManifestID:    "pve-cross-1",
		RunID:         "run-2",
		AgentID:       "ag-2",
		Kind:          "vm",
		ImageMode:     pkgimg.ModeRawDisk,
		Consistency:   "crash_consistent",
		Host:          pkgimg.Host{Hostname: "srv-pve", OSFamily: "linux", Arch: "amd64"},
		RestoreHints:  pkgimg.RestoreHints{SystemDisk: 0},
		Disks:         []pkgimg.Disk{{Index: 0, Table: "gpt", TotalBytes: 64 << 30}},
		VM: &pkgimg.VM{
			VMID: 101, Name: "srv-pve",
			Config: map[string]string{
				"cores": "4", "memory": "8192",
				"net0": "virtio=DE:AD:BE:EF:00:01,bridge=vmbr0",
				"net1": "virtio=DE:AD:BE:EF:00:02,bridge=vmbr1",
			},
		},
	}
	vmMeta2, err2 := synthesizeCrossToVMware(pveManifest, contracts.RestoreVMwareJobPayload{
		TargetDatastore: "datastore",
	})
	if err2 != nil {
		t.Fatalf("síntesis desde PVE: %v", err2)
	}
	if vmMeta2.Hardware.NumCPU != 4 || vmMeta2.Hardware.MemoryMB != 8192 {
		t.Fatalf("hardware desde qm config: %+v", vmMeta2.Hardware)
	}
	if len(vmMeta2.Networks) != 2 {
		t.Fatalf("NICs desde netN: %+v", vmMeta2.Networks)
	}
	if vmMeta2.Controllers[0].Variant != "" {
		t.Fatalf("controladora por defecto debe ser LSI Logic SAS: %+v", vmMeta2.Controllers)
	}
	if vmMeta2.Name != "srv-pve" {
		t.Fatalf("nombre desde el bloque VM: %q", vmMeta2.Name)
	}

	// Validaciones: datastore obligatorio, controladora inválida, vTPM sin EFI.
	if _, err := synthesizeCrossToVMware(pveManifest, contracts.RestoreVMwareJobPayload{}); err == nil {
		t.Fatal("datastore vacío debe rechazarse")
	}
	if _, err := synthesizeCrossToVMware(pveManifest, contracts.RestoreVMwareJobPayload{
		TargetDatastore: "ds", DiskController: "ide",
	}); err == nil {
		t.Fatal("controladora inválida debe rechazarse")
	}
	efiNoTPM := v2VMwareManifestForCross(1<<30, "bios", false) // solo para hints
	imgBIOS := &pkgimg.Manifest{
		SchemaVersion: pkgimg.SchemaVersion,
		ManifestID:    "img-bios", RunID: "r", AgentID: "a",
		Kind: "image", ImageMode: pkgimg.ModeRawDisk, Consistency: "crash_consistent",
		Host:         pkgimg.Host{Hostname: "bios-host", OSFamily: "linux"},
		RestoreHints: pkgimg.RestoreHints{SystemDisk: 0, ExpectedFirmware: "bios"},
		Disks:        []pkgimg.Disk{{Index: 0, TotalBytes: 1 << 30}},
	}
	_ = efiNoTPM
	if _, err := synthesizeCrossToVMware(imgBIOS, contracts.RestoreVMwareJobPayload{
		TargetDatastore: "ds", TPM: boolRef(true),
	}); err == nil {
		t.Fatal("vTPM con firmware BIOS debe rechazarse")
	}
	// SATA sintetizada.
	vmMeta3, err3 := synthesizeCrossToVMware(imgBIOS, contracts.RestoreVMwareJobPayload{
		TargetDatastore: "ds", DiskController: "sata",
	})
	if err3 != nil {
		t.Fatalf("síntesis sata: %v", err3)
	}
	if vmMeta3.Controllers[0].Type != "sata" || vmMeta3.Disks[0].ControllerType != "sata" {
		t.Fatalf("controladora sata: %+v", vmMeta3.Controllers)
	}
}

// El override de firmware del operador manda sobre los hints del manifiesto:
// sin él, una VM de Proxmox (sin hints) caería a BIOS y el vTPM sería
// imposible. Con EFI + vTPM la síntesis incluye el flag TPM.
func TestSynthesizeCrossToVMwareFirmwareOverride(t *testing.T) {
	// VM Proxmox sin hints de firmware: por defecto BIOS, con override → EFI.
	pveManifest := &pkgimg.Manifest{
		SchemaVersion: pkgimg.SchemaVersion, ManifestID: "pve-fw", RunID: "r", AgentID: "a",
		Kind: "vm", ImageMode: pkgimg.ModeRawDisk, Consistency: "crash_consistent",
		Host:  pkgimg.Host{Hostname: "srv-fw", OSFamily: "linux"},
		Disks: []pkgimg.Disk{{Index: 0, TotalBytes: 1 << 30}},
		VM:    &pkgimg.VM{VMID: 101, Name: "srv-fw", Config: map[string]string{"cores": "2"}},
	}
	bios, err := synthesizeCrossToVMware(pveManifest, contracts.RestoreVMwareJobPayload{TargetDatastore: "ds"})
	if err != nil {
		t.Fatal(err)
	}
	if bios.Firmware != "bios" {
		t.Fatalf("default sin hints: %q", bios.Firmware)
	}
	efi, err := synthesizeCrossToVMware(pveManifest, contracts.RestoreVMwareJobPayload{
		TargetDatastore: "ds", Firmware: "efi",
	})
	if err != nil {
		t.Fatal(err)
	}
	if efi.Firmware != "efi" {
		t.Fatalf("override EFI: %q", efi.Firmware)
	}
	if _, err = synthesizeCrossToVMware(pveManifest, contracts.RestoreVMwareJobPayload{
		TargetDatastore: "ds", Firmware: "efi", TPM: boolRef(true),
	}); err != nil {
		t.Fatalf("vTPM con EFI override debe pasar: %v", err)
	}
	if _, err = synthesizeCrossToVMware(pveManifest, contracts.RestoreVMwareJobPayload{
		TargetDatastore: "ds", Firmware: "bios", TPM: boolRef(true),
	}); err == nil {
		t.Fatal("vTPM con BIOS override debe rechazarse")
	}
	// "uefi" como sinónimo de efi en el override.
	uefi, err := synthesizeCrossToVMware(pveManifest, contracts.RestoreVMwareJobPayload{
		TargetDatastore: "ds", Firmware: "uefi",
	})
	if err != nil || uefi.Firmware != "efi" {
		t.Fatalf("override uefi: %q, %v", uefi.Firmware, err)
	}
}

// REGRESIÓN (job c708de43): la vía cross mutaba el manifiesto (síntesis del
// bloque vmware) ANTES de verificar el sello, así que manifest_sha256 nunca
// cuadraba. La puerta real (RestoreVM) debe verificar el manifiesto
// INTACTO primero; este test documenta el contrato: el manifiesto sellado
// pasa VerifyStructure antes de la síntesis y deja de pasarla después.
func TestCrossManifestSealOrder(t *testing.T) {
	pveManifest := &pkgimg.Manifest{
		SchemaVersion: pkgimg.SchemaVersion, ManifestID: "pve-seal", RunID: "r", AgentID: "a",
		Kind: "vm", ImageMode: pkgimg.ModeRawDisk, Consistency: "crash_consistent",
		CapturedAt: time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC).Format(time.RFC3339),
		Host:       pkgimg.Host{Hostname: "srv-seal", OSFamily: "linux"},
		Disks:      []pkgimg.Disk{{Index: 0, Table: "gpt", TotalBytes: 1 << 30}},
		Streams: []pkgimg.Stream{
			{Disk: 0, Name: "disk0-seg0000", Offset: 0, Bytes: 1 << 30, State: pkgimg.SegmentCompleted, Zero: true},
		},
		VM: &pkgimg.VM{VMID: 101, Name: "srv-seal", Config: map[string]string{"cores": "2"}},
	}
	sealed, err := pveManifest.Seal()
	if err != nil {
		t.Fatal(err)
	}
	m, err := pkgimg.UnManifestForRestore(sealed)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.VerifyStructure(); err != nil {
		t.Fatalf("el manifiesto sellado intacto debe verificar: %v", err)
	}
	vmMeta, serr := synthesizeCrossToVMware(m, contracts.RestoreVMwareJobPayload{TargetDatastore: "ds"})
	if serr != nil {
		t.Fatal(serr)
	}
	m.VMware = vmMeta // exactamente lo que hace la puerta tras verificar
	if err := m.VerifyStructure(); err == nil {
		t.Fatal("tras mutar el manifiesto el sello DEBE fallar: por eso la verificación va antes de la síntesis")
	}
}

func boolRef(v bool) *bool { return &v }

// REGRESIÓN: el progreso del lector de blobs inundaba el log de eventos del
// job (un evento por MiB en un restore de cientos de GB). notify() debe
// acotar el ritmo (2 s / 64 MiB) sin perder bytes ni verificación.
func TestDiskBlobReaderThrottlesProgress(t *testing.T) {
	ctx := context.Background()
	dest := newMemDest("vm/throttle/")

	const streams = 4
	const chunk = 256 << 10
	var streamsOut []pkgimg.Stream
	for i := 0; i < streams; i++ {
		data := bytes.Repeat([]byte{byte(i + 1)}, chunk)
		key := dest.Prefix() + fmt.Sprintf("throttle-%d", i)
		if _, _, err := dest.putSegment(ctx, key, data, time.Now()); err != nil {
			t.Fatal(err)
		}
		streamsOut = append(streamsOut, pkgimg.Stream{
			Disk: 0, Name: fmt.Sprintf("disk0-seg%04d", i), Offset: int64(i * chunk),
			Bytes: chunk, SHA256: sha256Hex(data), State: pkgimg.SegmentCompleted, Blob: key,
		})
	}
	manifest := &pkgimg.Manifest{
		ManifestID: "throttle-1", Kind: "vm",
		Disks:   []pkgimg.Disk{{Index: 0, TotalBytes: streams * chunk}},
		Streams: streamsOut,
	}

	calls := 0
	rdr, err := newDiskBlobReader(ctx, dest, manifest, 0, func(read int64) { calls++ })
	if err != nil {
		t.Fatal(err)
	}
	var read int64
	buf := make([]byte, 16<<10)
	for {
		n, rerr := rdr.Read(buf)
		read += int64(n)
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			t.Fatalf("read: %v", rerr)
		}
	}
	if read != streams*chunk {
		t.Fatalf("bytes leídos %d ≠ %d", read, streams*chunk)
	}
	if calls != 1 {
		t.Fatalf("notify inunda el log: %d llamadas para %d MiB (quería 1)", calls, streams*chunk>>20)
	}
}

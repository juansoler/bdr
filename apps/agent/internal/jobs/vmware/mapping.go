// Mapeo inventario VMware → manifiesto v2 (packages/image). Función pura
// sin conexión: la usa el backup (fase 4) para construir el esqueleto del
// manifiesto y el restore (fases 6-7) para reconstruir la configuración.
package vmware

import (
	"fmt"
	"strings"
	"time"

	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
)

// VMwareManifestSource identifica el origen de la captura (sin credenciales).
type VMwareManifestSource struct {
	Type       string // esxi | vcenter
	Endpoint   string // https://host/sdk
	InstanceID string
	Datacenter string
	Cluster    string
	ESXiHost   string
}

// ManifestFromVM construye el esqueleto del manifiesto v2 de una VM a partir
// del inventario. El llamante debe completar antes de sellar:
//   - Consistency (con el nivel REAL alcanzado, nunca presumido),
//   - Repository, Streams y Security restantes durante la captura,
//   - Tooling.AgentID/ManifestSHA256 (finishCapture).
func ManifestFromVM(vm contracts.VMwareVM, src VMwareManifestSource, now time.Time) (*pkgimg.Manifest, error) {
	if vm.Name == "" {
		return nil, Errorf(CodeVMNotFound, "la VM no tiene nombre en el inventario")
	}
	if vm.InstanceUUID == "" && vm.BiosUUID == "" {
		return nil, Errorf(CodeUnsupported, "la VM %s no expone instance_uuid ni bios_uuid", vm.Name)
	}
	if src.Type != contracts.VMwareTypeESXi && src.Type != contracts.VMwareTypeVCenter {
		return nil, Errorf(CodeConfig, "tipo de instancia inválido para el manifiesto: %q", src.Type)
	}
	if len(vm.Disks) == 0 {
		return nil, Errorf(CodeUnsupported, "la VM %s no tiene discos capturables", vm.Name)
	}
	capturable := 0
	for _, d := range vm.Disks {
		if d.Supported {
			capturable++
		}
	}
	if capturable == 0 {
		return nil, Errorf(CodeUnsupported, "la VM %s no tiene ningún disco respaldable (%s)", vm.Name, unsupportedSummary(vm))
	}

	firmware := strings.ToLower(vm.Firmware)
	if firmware != "efi" {
		firmware = "bios" // vSphere reporta "bios" o "efi"; vacío se trata como bios
	}

	m := &pkgimg.Manifest{
		SchemaVersion: pkgimg.SchemaVersionV2,
		ManifestID:    fmt.Sprintf("vmw-%s-%s-%d", src.InstanceID, vm.MoRefID, now.UnixMilli()),
		RunID:         src.InstanceID,
		Kind:          "vm",
		ImageMode:     pkgimg.ModeRawDisk,
		// Consistency: la fija el flujo de backup según el nivel real
		// alcanzado (crash_consistent/quiesced/cold_stopped...). Se deja
		// vacía a propósito para que Validate falle si el llamante la olvida.
		CapturedAt:               now.UTC().Format(time.RFC3339),
		UnallocatedBytesCaptured: true,
		Provider:                 pkgimg.ProviderVMware,
		BackupType:               pkgimg.BackupTypeFull,
	}
	m.Host = pkgimg.Host{
		Hostname:  vm.Name,
		OSFamily:  guestFamilyFromVMware(vm.GuestFamily),
		OSVersion: vm.GuestFullName,
		Arch:      "amd64", // vSphere x86 en el alcance de la fase actual
	}
	m.RestoreHints = pkgimg.RestoreHints{
		SystemDisk:       firstSupportedDiskIndex(vm),
		ExpectedFirmware: firmware,
		NeedsVirtio:      false,
	}

	meta := &pkgimg.VMwareVMInfo{
		InstanceUUID:    vm.InstanceUUID,
		BiosUUID:        vm.BiosUUID,
		Name:            vm.Name,
		GuestFamily:     vm.GuestFamily,
		GuestFullName:   vm.GuestFullName,
		Firmware:        firmware,
		SecureBoot:      vm.SecureBoot,
		HardwareVersion: vm.HardwareVersion,
		Template:        vm.Template,
		TPM:             vm.TPM,
		Encrypted:       vm.Encrypted,
		Source: pkgimg.VMwareSource{
			Type:       src.Type,
			Host:       src.Endpoint,
			InstanceID: src.InstanceID,
			Datacenter: src.Datacenter,
			Cluster:    src.Cluster,
			ESXiHost:   firstNonEmpty(vm.HostName, src.ESXiHost),
		},
		Hardware: pkgimg.VMwareHardware{
			NumCPU:          vm.NumCPU,
			MemoryMB:        vm.MemoryMB,
			HardwareVersion: vm.HardwareVersion,
		},
	}
	for _, c := range vm.Controllers {
		meta.Controllers = append(meta.Controllers, pkgimg.VMwareController{
			DeviceKey: c.DeviceKey, Type: c.Type, Variant: c.Variant,
			BusNumber: c.BusNumber, SharedBus: c.SharedBus,
		})
	}
	for _, n := range vm.NICs {
		meta.Networks = append(meta.Networks, pkgimg.VMwareNIC{
			DeviceKey: n.DeviceKey, Label: n.Label,
			NetworkName: n.NetworkName, NetworkType: n.NetworkType,
			MACAddress: n.MACAddress, Connected: n.Connected, StartConnected: n.StartConnected,
		})
	}
	for _, d := range vm.Disks {
		meta.Disks = append(meta.Disks, pkgimg.VMwareDisk{
			DeviceKey: d.DeviceKey, ControllerKey: d.ControllerKey,
			UnitNumber: d.UnitNumber, CapacityBytes: d.CapacityBytes,
			Label: d.Label, FileName: d.FileName, DatastoreName: d.DatastoreName,
			UUID: d.UUID, Thin: d.Thin, EagerlyScrub: d.EagerlyScrub,
			DiskMode: d.DiskMode, ControllerType: d.ControllerType,
			ControllerBus: d.ControllerBus, IsRDM: d.IsRDM,
			RDMCompatibilityMode: d.RDMCompatibilityMode,
			Independent:          d.Independent,
			Supported:            d.Supported, ExcludeReason: d.ExcludeReason,
		})
	}
	m.VMware = meta

	// Discos de imagen: solo los respaldables, en el orden del inventario.
	idx := 0
	for _, d := range vm.Disks {
		if !d.Supported {
			continue
		}
		m.Disks = append(m.Disks, pkgimg.Disk{
			Index:      idx,
			Table:      "none", // sin análisis de particiones: captura disco completo
			SectorSize: 512,
			TotalBytes: d.CapacityBytes,
		})
		idx++
	}
	return m, nil
}

func firstSupportedDiskIndex(vm contracts.VMwareVM) int {
	for i, d := range vm.Disks {
		if d.Supported {
			return i
		}
	}
	return 0
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// guestFamilyFromVMware mapea la familia de huésped vSphere al vocabulario
// del manifiesto (windows | linux | other).
func guestFamilyFromVMware(family string) string {
	switch family {
	case "windowsGuest":
		return "windows"
	case "linuxGuest":
		return "linux"
	default:
		return "other"
	}
}

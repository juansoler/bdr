// Restauración cross-hipervisor hacia VMware (fase C1): a partir de un
// manifiesto v1 (VM Proxmox o imagen física/VSS) se SINTETIZA el bloque
// vmware (disks/controllers/networks/hardware) que la vía de restore-new
// (datastore HTTP + CreateVM_Task) necesita. El contenido de los discos es
// raw en los tres proveedores, así que la subida y verificación son las
// mismas; solo cambia la topología y se pregunta al operador.
package jobs

import (
	"fmt"
	"sort"
	"strings"

	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
)

// Controladoras admitidas en la síntesis hacia VMware y su descripción para
// el asistente (el panel las ofrece como opciones con su advertencia).
const (
	crossCtlLSI   = "lsilogicsas" // LSI Logic SAS: arranca sin drivers extra
	crossCtlPVSCI = "pvscsi"      // Paravirtual: rendimiento, puede exigir drivers
	crossCtlSATA  = "sata"        // AHCI: universal pero lento
)

// crossControllerOptions devuelve las opciones válidas de controladora para
// el asistente, con la recomendación según el SO invitado del manifiesto.
func crossControllerOptions() []string {
	return []string{crossCtlLSI, crossCtlPVSCI, crossCtlSATA}
}

// synthesizeCrossToVMware compone el bloque vmware de un manifiesto v1
// (kind "vm" de Proxmox o "image" física) para la vía restore-new de VMware:
//   - Controller: elección del operador (payload.DiskController); los discos
//     van en UNA controladora sintética con unit numbers secuenciales.
//   - NICs: tantas como redes declare el origen (mínimo 1), en la red pedida
//     (por defecto "VM Network"), MAC nuevas y desconectadas — la VM original
//     puede seguir viva.
//   - Hardware: override del operador, si no el del origen (qm config para
//     VMs Proxmox; inventario en imágenes físicas), si no 4 vCPU / 4096 MiB.
//
// El manifiesto devuelto conserva streams/disks/seal: solo se sustituye el
// bloque de topología que consume CreateVMFromManifest.
func synthesizeCrossToVMware(manifest *pkgimg.Manifest, payload contracts.RestoreVMwareJobPayload) (*pkgimg.VMwareVMInfo, error) {
	if manifest == nil || len(manifest.Disks) == 0 {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "el manifiesto origen no tiene discos"}
	}

	controller := strings.ToLower(strings.TrimSpace(payload.DiskController))
	if controller == "" {
		controller = crossCtlLSI
	}
	validCtl := false
	for _, c := range crossControllerOptions() {
		if controller == c {
			validCtl = true
			break
		}
	}
	if !validCtl {
		return nil, &CodeError{Code: "E_VALIDATION",
			Message: fmt.Sprintf("disk_controller inválido: %q (lsilogicsas | pvscsi | sata)", payload.DiskController)}
	}
	if strings.TrimSpace(payload.TargetDatastore) == "" {
		return nil, &CodeError{Code: "E_VALIDATION",
			Message: "target_datastore es obligatorio para restaurar en VMware (elige el datastore destino)"}
	}

	// Controladora sintética: las controladoras reales del origen (virtio,
	// IDE…) no existen en VMware; se mapean a la elegida.
	ctlType, ctlVariant := "scsi", ""
	switch controller {
	case crossCtlPVSCI:
		ctlVariant = "paravirtual"
	case crossCtlSATA:
		ctlType = "sata"
	}
	const syntheticControllerKey = int32(1000)

	// Tamaño: override del operador, si no qm config del origen (VMs
	// Proxmox), si no defecto.
	cores := payload.Cores
	memoryMB := int64(payload.MemoryMiB)
	if manifest.VM != nil {
		if cores <= 0 {
			cores = pveConfigInt(manifest.VM.Config, "cores")
		}
		if memoryMB <= 0 {
			memoryMB = int64(pveConfigInt(manifest.VM.Config, "memory"))
		}
	}
	if cores <= 0 {
		cores = 4
	}
	if memoryMB <= 0 {
		memoryMB = 4096
	}

	// Nombre: el pedido, si no el de la VM/imagen.
	name := strings.TrimSpace(payload.TargetName)
	if name == "" {
		if manifest.VM != nil {
			name = manifest.VM.Name
		}
		if name == "" {
			name = manifest.Host.Hostname
		}
		if name == "" {
			name = "restored-vm"
		}
	}

	// Discos: uno por disco del manifiesto (los v1 no excluyen discos; todo
	// el contenido capturado se restaura), unidad secuencial en la
	// controladora elegida.
	vmDisks := make([]pkgimg.VMwareDisk, 0, len(manifest.Disks))
	sorted := append([]pkgimg.Disk(nil), manifest.Disks...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Index < sorted[j].Index })
	for pos, d := range sorted {
		vmDisks = append(vmDisks, pkgimg.VMwareDisk{
			DeviceKey:      int32(2000 + pos),
			ControllerKey:  syntheticControllerKey,
			UnitNumber:     int32(pos),
			CapacityBytes:  d.TotalBytes,
			Label:          fmt.Sprintf("Hard disk %d", pos+1),
			ControllerType: ctlType,
			Supported:      true,
		})
	}

	// NICs: una por red declarada en el origen (mínimo 1). El número viene
	// de las claves netN de qm config (VMs Proxmox) o del bloque de redes
	// preservado; la red destino es la pedida ("VM Network" si vacío).
	network := strings.TrimSpace(payload.Network)
	if network == "" {
		network = "VM Network"
	}
	nicCount := crossNICCount(manifest)
	nics := make([]pkgimg.VMwareNIC, 0, nicCount)
	for i := 0; i < nicCount; i++ {
		nics = append(nics, pkgimg.VMwareNIC{
			DeviceKey:   int32(4000 + i),
			Label:       fmt.Sprintf("NIC %d", i+1),
			NetworkName: network,
		})
	}

	// Firmware: el pedido por el operador (asistente cross) manda; si no, el
	// declarado en el manifiesto (hints/Security); si no, BIOS.
	firmware := strings.ToLower(strings.TrimSpace(payload.Firmware))
	switch firmware {
	case "efi", "uefi":
		firmware = "efi"
	case "bios":
		firmware = "bios"
	default:
		firmware = strings.ToLower(strings.TrimSpace(manifest.RestoreHints.ExpectedFirmware))
		if firmware == "" && manifest.Security.BootMode != "" {
			firmware = strings.ToLower(manifest.Security.BootMode)
		}
		switch firmware {
		case "efi", "uefi":
			firmware = "efi"
		default:
			firmware = "bios"
		}
	}

	tpm := false
	if payload.TPM != nil {
		tpm = *payload.TPM
	}
	if tpm && firmware != "efi" {
		return nil, &CodeError{Code: "E_VALIDATION",
			Message: "el vTPM exige firmware EFI: elige UEFI en el asistente o desmarca el vTPM"}
	}

	return &pkgimg.VMwareVMInfo{
		Name:         name,
		Firmware:     firmware,
		Hardware:     pkgimg.VMwareHardware{NumCPU: cores, MemoryMB: memoryMB},
		Controllers:  []pkgimg.VMwareController{{DeviceKey: syntheticControllerKey, Type: ctlType, Variant: ctlVariant, BusNumber: 0}},
		Networks:     nics,
		Disks:        vmDisks,
		TPM:          tpm,
		InstanceUUID: "", // no aplica: es una VM nueva en otro hipervisor
		BiosUUID:     "",
	}, nil
}

// crossNICCount cuenta las NICs del origen: claves netN de qm config para
// VMs Proxmox; el resto de manifiestos lleva al menos una.
func crossNICCount(manifest *pkgimg.Manifest) int {
	if manifest.VM != nil {
		maxNIC := 0
		for k := range manifest.VM.Config {
			var n int
			if _, err := fmt.Sscanf(k, "net%d", &n); err == nil && n >= 0 && n+1 > maxNIC {
				maxNIC = n + 1
			}
		}
		if maxNIC > 0 {
			return maxNIC
		}
	}
	return 1
}

// pveConfigInt lee un entero de qm config ("memory": "4096", "cores": "4").
func pveConfigInt(cfg map[string]string, key string) int {
	if cfg == nil {
		return 0
	}
	var v int
	raw := strings.TrimSpace(cfg[key])
	if i := strings.IndexAny(raw, " "); i > 0 {
		raw = raw[:i]
	}
	if _, err := fmt.Sscanf(raw, "%d", &v); err != nil {
		return 0
	}
	return v
}

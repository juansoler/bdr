// Reconfiguración de la VM restaurada (fase 6): aplica la topología REAL
// del manifiesto — controladoras originales, discos reattachados a su
// controladora y unidad, CPU/RAM, firmware y NICs — vía ReconfigVM_Task.
// El import crea la VM contenedora con una config mínima; este reconfig
// es quien la convierte en la VM del manifiesto.
package vmware

import (
	"fmt"

	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/vmware/govmomi/vim25/types"
)

// ReconfigSpecFromManifest construye el VirtualMachineConfigSpec con la
// topología real del manifiesto. Las MACs se generan nuevas y las NICs se
// desconectan salvo petición explícita (evita conflictos de IP/MAC con la
// VM original si sigue viva).
func ReconfigSpecFromManifest(manifest *pkgimg.Manifest, finalName string, connectNICs bool) types.VirtualMachineConfigSpec {
	vmMeta := manifest.VMware
	spec := types.VirtualMachineConfigSpec{
		Name:     finalName,
		NumCPUs:  int32(vmMeta.Hardware.NumCPU),
		MemoryMB: vmMeta.Hardware.MemoryMB,
	}
	firmware := manifest.RestoreHints.ExpectedFirmware
	if firmware == "" {
		firmware = vmMeta.Firmware
	}
	switch firmware {
	case "efi":
		spec.Firmware = string(types.GuestOsDescriptorFirmwareTypeEfi)
	case "bios":
		spec.Firmware = string(types.GuestOsDescriptorFirmwareTypeBios)
	}

	var change []types.BaseVirtualDeviceConfigSpec

	// Controladoras del manifiesto (add) con sus buses originales.
	controllerKeyByOriginal := map[int32]int32{}
	newKey := int32(20000)
	for _, ctl := range vmMeta.Controllers {
		var dev types.BaseVirtualDevice
		label := fmt.Sprintf("%s controller %d", ctl.Type, ctl.BusNumber)
		switch ctl.Type {
		case "scsi":
			sc := &types.VirtualLsiLogicSASController{}
			sc.Key = newKey
			sc.BusNumber = ctl.BusNumber
			sc.SharedBus = types.VirtualSCSISharingNoSharing // explícito: vacío no parsea en hostd
			if ctl.SharedBus != "" {
				sc.SharedBus = types.VirtualSCSISharing(ctl.SharedBus)
			}
			sc.DeviceInfo = &types.Description{Label: label, Summary: ctl.Variant}
			dev = sc
		case "sata":
			sa := &types.VirtualAHCIController{}
			sa.Key = newKey
			sa.BusNumber = ctl.BusNumber
			sa.DeviceInfo = &types.Description{Label: label}
			dev = sa
		case "nvme":
			nv := &types.VirtualNVMEController{}
			nv.Key = newKey
			nv.BusNumber = ctl.BusNumber
			nv.DeviceInfo = &types.Description{Label: label}
			dev = nv
		case "ide":
			idc := &types.VirtualIDEController{}
			idc.Key = newKey
			idc.BusNumber = ctl.BusNumber
			idc.DeviceInfo = &types.Description{Label: label}
			dev = idc
		default:
			continue
		}
		controllerKeyByOriginal[ctl.DeviceKey] = newKey
		change = append(change, &types.VirtualDeviceConfigSpec{
			Operation: types.VirtualDeviceConfigSpecOperationAdd,
			Device:    dev,
		})
		newKey += 10
	}

	// Discos: edit del VirtualDisk del import para reattacharlo a la
	// controladora y unidad del manifiesto (matching por orden: el i-ésimo
	// disco respaldado ↔ el i-ésimo VirtualDisk del import, keys 2000+i).
	diskIdx := 0
	for _, d := range vmMeta.Disks {
		if !d.Supported {
			continue
		}
		ctlKey, ok := controllerKeyByOriginal[d.ControllerKey]
		if !ok {
			// La controladora original no vino en el manifiesto (esquina):
			// el disco queda en la controladora SCSI del import.
			diskIdx++
			continue
		}
		disk := &types.VirtualDisk{}
		disk.Key = int32(2000 + diskIdx) // keys que asigna el import spec
		disk.ControllerKey = ctlKey
		unit := d.UnitNumber
		if d.ControllerType == "scsi" && unit == 7 {
			unit = 0 // la unidad 7 SCSI está reservada por la controladora
		}
		disk.UnitNumber = &unit
		disk.CapacityInKB = d.CapacityBytes / 1024
		change = append(change, &types.VirtualDeviceConfigSpec{
			Operation: types.VirtualDeviceConfigSpecOperationEdit,
			Device:    disk,
		})
		diskIdx++
	}

	// NICs del manifiesto: nuevas MAC, desconectadas salvo petición
	// explícita (connectNICs).
	for _, n := range vmMeta.Networks {
		nicBacking := &types.VirtualEthernetCardNetworkBackingInfo{}
		nicBacking.DeviceName = n.NetworkName
		nic := &types.VirtualE1000{}
		nic.Key = 4000
		nic.DeviceInfo = &types.Description{Label: "NIC 1", Summary: n.NetworkName}
		nic.Backing = nicBacking
		nic.Connectable = &types.VirtualDeviceConnectInfo{
			StartConnected: connectNICs, Connected: connectNICs,
		}
		change = append(change, &types.VirtualDeviceConfigSpec{
			Operation: types.VirtualDeviceConfigSpecOperationAdd,
			Device:    nic,
		})
	}

	spec.DeviceChange = change
	return spec
}

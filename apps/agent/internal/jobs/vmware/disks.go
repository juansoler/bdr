// Parseo de dispositivos virtuales: discos y controladoras desde el árbol
// config.hardware.device de una VM. Reutilizado por el inventario (fase 2) y
// por el backup/restore (fases 4-8) para identificar y preservar el orden.
package vmware

import (
	"strings"

	"github.com/juansoler/bdr/packages/contracts"
	"github.com/vmware/govmomi/vim25/types"
)

// controllerVariant devuelve la variante de una controladora SCSI/SATA/NVMe.
func controllerVariant(dev types.BaseVirtualDevice) string {
	switch dev.(type) {
	case *types.ParaVirtualSCSIController:
		return "paravirtual"
	case *types.VirtualLsiLogicController:
		return "lsilogic"
	case *types.VirtualLsiLogicSASController:
		return "lsilogicsas"
	case *types.VirtualBusLogicController:
		return "buslogic"
	case *types.VirtualNVMEController:
		return "nvme"
	case *types.VirtualAHCIController:
		return "ahci"
	case *types.VirtualIDEController:
		return "ide"
	}
	return ""
}

// controllerType clasifica el tipo de bus de una controladora.
func controllerType(dev types.BaseVirtualDevice) string {
	switch dev.(type) {
	case types.BaseVirtualSCSIController:
		return "scsi"
	case *types.VirtualAHCIController:
		return "sata"
	case *types.VirtualNVMEController:
		return "nvme"
	case *types.VirtualIDEController:
		return "ide"
	}
	return ""
}

// isController indica si el dispositivo es una controladora de discos.
func isController(dev types.BaseVirtualDevice) bool {
	return controllerType(dev) != ""
}

// parseDisksAndControllers recorre el árbol de dispositivos y devuelve
// controladoras y discos con su backing resuelto (datastore, thin, modo,
// RDM, independent). dsNames: mapa MoRef→nombre de datastore para etiquetas.
func parseDisksAndControllers(devices []types.BaseVirtualDevice, dsNames map[string]string) (
	controllers []contracts.VMwareControllerMeta, disks []contracts.VMwareDiskMeta) {

	// Primera pasada: controladoras (para resolver tipo/bus del disco).
	for _, dev := range devices {
		if !isController(dev) {
			continue
		}
		cm := contracts.VMwareControllerMeta{
			DeviceKey: dev.GetVirtualDevice().Key,
			Type:      controllerType(dev),
			Variant:   controllerVariant(dev),
		}
		if c, ok := dev.(types.BaseVirtualController); ok {
			cm.BusNumber = c.GetVirtualController().BusNumber
		}
		if scsi, ok := dev.(types.BaseVirtualSCSIController); ok {
			sc := scsi.GetVirtualSCSIController()
			cm.SharedBus = string(sc.SharedBus)
			cm.BusNumber = sc.BusNumber
		}
		controllers = append(controllers, cm)
	}
	byKey := map[int32]contracts.VMwareControllerMeta{}
	for _, c := range controllers {
		byKey[c.DeviceKey] = c
	}

	// Segunda pasada: discos.
	for _, dev := range devices {
		disk, ok := dev.(*types.VirtualDisk)
		if !ok {
			continue
		}
		dm := contracts.VMwareDiskMeta{
			DeviceKey:     disk.Key,
			ControllerKey: disk.ControllerKey,
			CapacityBytes: disk.CapacityInBytes,
			Label:         disk.DeviceInfo.GetDescription().Label,
		}
		if disk.UnitNumber != nil {
			dm.UnitNumber = *disk.UnitNumber
		}
		if cm, ok := byKey[disk.ControllerKey]; ok {
			dm.ControllerType = cm.Type
			dm.ControllerBus = cm.BusNumber
		}
		var skip string
		switch b := disk.Backing.(type) {
		case *types.VirtualDiskFlatVer2BackingInfo:
			dm.FileName = b.FileName
			dm.UUID = b.Uuid
			dm.Thin = b.ThinProvisioned != nil && *b.ThinProvisioned
			dm.EagerlyScrub = b.EagerlyScrub != nil && *b.EagerlyScrub
			dm.DiskMode = b.DiskMode
			dm.DatastoreID = backingDatastoreID(disk.Backing)
			dm.DatastoreName = dsNames[dm.DatastoreID]
			dm.Independent = strings.Contains(dm.DiskMode, "independent")
		case *types.VirtualDiskSparseVer2BackingInfo:
			dm.FileName = b.FileName
			dm.DatastoreID = backingDatastoreID(disk.Backing)
			dm.DatastoreName = dsNames[dm.DatastoreID]
			dm.DiskMode = b.DiskMode
			dm.Independent = strings.Contains(dm.DiskMode, "independent")
			// Sparse solo aparece en snapshots: el disco base es flat.
		case *types.VirtualDiskRawDiskMappingVer1BackingInfo:
			// RDM: mapeo directo de LUN físico. NO es un VMDK normal:
			// se marca no soportado para backup (política §8.4/§15).
			// CompatibilityMode: physical | virtual.
			dm.IsRDM = true
			dm.RDMCompatibilityMode = b.CompatibilityMode
			dm.UUID = b.Uuid
			dm.FileName = b.DeviceName
			dm.DiskMode = b.DiskMode
			dm.DatastoreID = backingDatastoreID(disk.Backing)
			dm.DatastoreName = dsNames[dm.DatastoreID]
			dm.Independent = strings.Contains(dm.DiskMode, "independent")
			skip = "disco RDM (mapeo directo a LUN físico): no respaldable con seguridad por NFC"
		case *types.VirtualDiskRawDiskVer2BackingInfo:
			dm.IsRDM = true
			dm.UUID = b.Uuid
			dm.FileName = b.DeviceName
			skip = "disco raw físico directo: no respaldable con seguridad por NFC"
		default:
			skip = "backing de disco no reconocido para captura por NFC"
		}
		if skip != "" {
			dm.Supported = false
			dm.ExcludeReason = skip
		} else {
			dm.Supported = true
		}
		disks = append(disks, dm)
	}
	return controllers, disks
}

// backingDatastoreID extrae el MoRef del datastore del backing (datastore
// array del dispositivo).
func backingDatastoreID(backing types.BaseVirtualDeviceBackingInfo) string {
	if b, ok := backing.(types.BaseVirtualDeviceFileBackingInfo); ok {
		if ds := b.GetVirtualDeviceFileBackingInfo().Datastore; ds != nil {
			return ds.Value
		}
	}
	return ""
}

// parseNICs extrae los adaptadores de red con backing resuelto.
func parseNICs(devices []types.BaseVirtualDevice, netNames map[string]string) []contracts.VMwareNICMeta {
	var nics []contracts.VMwareNICMeta
	for _, dev := range devices {
		card, ok := dev.(types.BaseVirtualEthernetCard)
		if !ok {
			continue
		}
		d := card.GetVirtualEthernetCard()
		nm := contracts.VMwareNICMeta{
			DeviceKey:      d.Key,
			Label:          d.DeviceInfo.GetDescription().Label,
			MACAddress:     d.MacAddress,
			Connected:      d.Connectable != nil && d.Connectable.Connected,
			StartConnected: d.Connectable != nil && d.Connectable.StartConnected,
		}
		switch b := d.Backing.(type) {
		case *types.VirtualEthernetCardNetworkBackingInfo:
			nm.NetworkType = "standard"
			if b.Network != nil {
				nm.NetworkID = b.Network.Value
				nm.NetworkName = netNames[nm.NetworkID]
			}
		case *types.VirtualEthernetCardDistributedVirtualPortBackingInfo:
			nm.NetworkType = "distributed"
			// El dvpg se resuelve por portgroupKey+switchUuid desde la lista
			// de portgroups distribuidos.
			nm.NetworkName = dvpgName(netNames, b.Port.PortgroupKey, b.Port.SwitchUuid)
		default:
			nm.NetworkType = "opaque"
		}
		nics = append(nics, nm)
	}
	return nics
}

// dvpgName resuelve el nombre del dvpg a partir de portgroupKey+switchUuid.
func dvpgName(netNames map[string]string, pgKey, switchUUID string) string {
	if pgKey == "" {
		return ""
	}
	return netNames[pgKey+"\x00"+switchUUID]
}

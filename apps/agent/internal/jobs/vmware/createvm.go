// Creación de la VM restaurada (fase 6): ConfigSpec completo desde el
// manifiesto v2 — controladoras originales con sus buses, discos con
// backing flat pre-cargado en el datastore, CPU/RAM, firmware y NICs con
// MAC nuevas (desconectadas salvo petición explícita). Un solo
// CreateVM_Task produce la VM restaurada con su topología real.
package vmware

import (
	"context"
	"fmt"
	"strings"

	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/vim25/types"
)

// CreateVMFromManifest crea la VM restaurada desde el manifiesto v2:
//   - ds: datastore destino (el backing de los discos apunta a
//     dsPath(dir/diskN.vmdk) — el descriptor y flat deben estar subidos).
//   - dir: directorio del datastore donde están los discos.
//   - connectNICs: NICs conectadas al arrancar (false por defecto).
func (c *Client) CreateVMFromManifest(ctx context.Context, manifest *pkgimg.Manifest,
	finalName, dsMoref, dir string, connectNICs bool) (*object.VirtualMachine, error) {

	vmMeta := manifest.VMware
	if vmMeta == nil || len(vmMeta.Disks) == 0 {
		return nil, Errorf(CodeCreate, "el manifiesto no tiene discos")
	}
	ds, err := c.datastoreByMoRef(ctx, dsMoref)
	if err != nil {
		return nil, err
	}
	dsPath := ds.Path(dir)

	var change []types.BaseVirtualDeviceConfigSpec
	newKey := int32(20000)
	controllerKeyByOriginal := map[int32]int32{}

	// Controladoras del manifiesto con sus buses originales.
	for _, ctl := range vmMeta.Controllers {
		var dev types.BaseVirtualDevice
		label := fmt.Sprintf("%s controller %d", strings.ToUpper(ctl.Type), ctl.BusNumber)
		switch ctl.Type {
		case "scsi":
			sc := &types.VirtualLsiLogicSASController{}
			sc.Key = newKey
			sc.BusNumber = ctl.BusNumber
			sc.SharedBus = types.VirtualSCSISharingNoSharing // vacío no parsea en hostd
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

	// Discos: backing al descriptor pre-subido (disk{N}.vmdk por ORDEN de
	// disco respaldado — el mismo nombre que usa restoreNew al subir), en su
	// controladora/unidad del manifiesto.
	thin := true
	diskIdx := 0
	for _, d := range vmMeta.Disks {
		if !d.Supported {
			continue
		}
		backing := &types.VirtualDiskFlatVer2BackingInfo{}
		backing.FileName = fmt.Sprintf("%s/disk%d.vmdk", dsPath, diskIdx)
		backing.DiskMode = "persistent"
		backing.ThinProvisioned = &thin
		disk := &types.VirtualDisk{}
		disk.Key = int32(2000 + diskIdx)
		unit := d.UnitNumber
		if d.ControllerType == "scsi" && unit == 7 {
			unit = 0 // la unidad 7 SCSI está reservada por la controladora
		}
		disk.UnitNumber = &unit
		disk.DeviceInfo = &types.Description{Label: d.Label, Summary: d.FileName}
		disk.Backing = backing
		disk.CapacityInKB = d.CapacityBytes / 1024
		change = append(change, &types.VirtualDeviceConfigSpec{
			Operation: types.VirtualDeviceConfigSpecOperationAdd,
			Device:    disk,
		})
		// La topología correcta se aplica en el mismo spec ajustando el
		// controllerKey del disco a la controladora añadida (por orden).
		if ctlKey, ok := controllerKeyByOriginal[d.ControllerKey]; ok {
			disk.ControllerKey = ctlKey
		}
		diskIdx++
	}

	// NICs del manifiesto: MAC nuevas, desconectadas salvo petición.
	for i, n := range vmMeta.Networks {
		nicBacking := &types.VirtualEthernetCardNetworkBackingInfo{}
		nicBacking.DeviceName = n.NetworkName
		nic := &types.VirtualE1000{}
		nic.Key = int32(4000 + i)
		nic.DeviceInfo = &types.Description{Label: fmt.Sprintf("NIC %d", i+1), Summary: n.NetworkName}
		nic.Backing = nicBacking
		nic.Connectable = &types.VirtualDeviceConnectInfo{
			StartConnected: connectNICs, Connected: connectNICs,
		}
		change = append(change, &types.VirtualDeviceConfigSpec{
			Operation: types.VirtualDeviceConfigSpecOperationAdd,
			Device:    nic,
		})
	}

	spec := types.VirtualMachineConfigSpec{
		Name:     finalName,
		GuestId:  "otherGuest64",
		NumCPUs:  int32(vmMeta.Hardware.NumCPU),
		MemoryMB: vmMeta.Hardware.MemoryMB,
		Files: &types.VirtualMachineFileInfo{
			VmPathName: fmt.Sprintf("%s/%s.vmx", dsPath, finalName),
		},
		DeviceChange: change,
	}
	switch manifest.RestoreHints.ExpectedFirmware {
	case "efi":
		spec.Firmware = string(types.GuestOsDescriptorFirmwareTypeEfi)
	case "bios":
		spec.Firmware = string(types.GuestOsDescriptorFirmwareTypeBios)
	}

	pool, err := c.defaultPool(ctx)
	if err != nil {
		return nil, err
	}
	folders, err := c.defaultFolders(ctx)
	if err != nil {
		return nil, err
	}
	task, err := folders.VmFolder.CreateVM(ctx, spec, pool, nil)
	if err != nil {
		return nil, Classify(err, c.URL)
	}
	if err := task.Wait(ctx); err != nil {
		return nil, Classify(err, c.URL)
	}
	// Localizar la VM creada por nombre.
	return c.findVMByName(ctx, finalName)
}

// datastoreByMoRef resuelve el datastore por MoRef ("Datastore:id") o nombre.
func (c *Client) datastoreByMoRef(ctx context.Context, dsMoref string) (*object.Datastore, error) {
	if strings.Contains(dsMoref, ":") {
		return object.NewDatastore(c.vim(), parseMoRef(dsMoref)), nil
	}
	finder := c.finderFor(ctx)
	ds, err := finder.Datastore(ctx, dsMoref)
	if err != nil {
		return nil, Errorf(CodeDatastore, "el datastore destino %q no existe en %s: %v",
			dsMoref, SanitizeURL(c.URL), err)
	}
	return ds, nil
}

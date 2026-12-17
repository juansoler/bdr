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
	"github.com/vmware/govmomi/crypto"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/pbm"
	pbmtypes "github.com/vmware/govmomi/pbm/types"
	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/vim25/mo"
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
	// Firmware del restore: el bloque vmware manda (en cross lo fija la
	// elección del asistente); si no, los hints del manifiesto. El vTPM solo
	// aplica con EFI, así que se decide ANTES de componer los dispositivos.
	firmwareMode := ""
	fwSrc := manifest.RestoreHints.ExpectedFirmware
	if vmMeta.Firmware != "" {
		fwSrc = vmMeta.Firmware
	}
	switch fwSrc {
	case "efi", "uefi":
		firmwareMode = string(types.GuestOsDescriptorFirmwareTypeEfi)
	case "bios":
		firmwareMode = string(types.GuestOsDescriptorFirmwareTypeBios)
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
			// Variant decide el modelo: paravirtual (pvscsi, más
			// rendimiento, puede exigir drivers en el invitado) o LSI Logic
			// SAS (seguro por defecto).
			if strings.EqualFold(ctl.Variant, "paravirtual") {
				pv := &types.ParaVirtualSCSIController{}
				pv.Key = newKey
				pv.BusNumber = ctl.BusNumber
				pv.SharedBus = types.VirtualSCSISharingNoSharing
				pv.DeviceInfo = &types.Description{Label: "PARAVIRTUAL controller " + fmt.Sprint(ctl.BusNumber), Summary: ctl.Variant}
				dev = pv
			} else {
				sc := &types.VirtualLsiLogicSASController{}
				sc.Key = newKey
				sc.BusNumber = ctl.BusNumber
				sc.SharedBus = types.VirtualSCSISharingNoSharing // vacío no parsea en hostd
				if ctl.SharedBus != "" {
					sc.SharedBus = types.VirtualSCSISharing(ctl.SharedBus)
				}
				sc.DeviceInfo = &types.Description{Label: label, Summary: ctl.Variant}
				dev = sc
			}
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

	// vTPM: ya NO se añade en el CreateVM — el flujo correcto es crear la
	// VM, CIFRARLA (CryptoSpecEncrypt con una clave del key provider del
	// host) y después reconfigurar añadiendo el dispositivo vTPM. La
	// secuencia vive en restoreNew (vmware_restore.go); aquí solo se
	// registra la intención.
	if vmMeta.TPM && firmwareMode == string(types.GuestOsDescriptorFirmwareTypeEfi) {
		_ = vmMeta.TPM // la secuencia post-create la hace restoreNew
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
	if firmwareMode != "" {
		spec.Firmware = firmwareMode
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

// DefaultKeyProviderID devuelve el id del key provider marcado como
// PREDOMINANTE en el vCenter. Es el PRE-VUELO del vTPM: sin proveedor
// predeterminado el ReconfigVM de cifrado falla — y sin este chequeo el
// fallo llegaría tras haber subido los discos (horas de transferencia).
//
// La generación de claves (GenerateKey) NO aplica a Native Key Providers
// ("Cannot generate keys with native key provider"): el cifrado de la VM
// usa el CryptoSpecEncrypt con KeyId VACÍO + ProviderId (el proveedor
// predeterminado) y vCenter deriva la clave en el momento del cifrado —
// el mismo flujo que la UI de vCenter al añadir vTPM a una VM.
func (c *Client) DefaultKeyProviderID(ctx context.Context) (string, error) {
	if err := c.Connect(ctx); err != nil {
		return "", err
	}
	if c.Type() == "esxi" {
		return "", Errorf(CodeCreate,
			"el destino es un host ESXi gestionado por un vCenter: el cifrado y el vTPM son servicios del vCenter. Restaura a través de una instancia apuntada al vCenter (la VM se creará en uno de sus hosts) o desmarca el vTPM en el asistente")
	}
	km := crypto.NewManagerKmip(c.vim())
	id, err := km.GetDefaultKmsClusterID(ctx, nil, true)
	if err != nil {
		return "", Errorf(CodeCreate,
			"no se pudo consultar el key provider predeterminado del vCenter (Datastores → Key Management): %v", err)
	}
	if strings.TrimSpace(id) == "" {
		return "", Errorf(CodeCreate,
			"el vCenter no tiene un key provider marcado como PREDOMINANTE: en Datastores → Key Management marca tu proveedor (p. ej. el Native Key Provider) como predeterminado (Set as default), o desmarca el vTPM en el asistente")
	}
	return id, nil
}

// EncryptionProfileID resuelve mediante SPBM (PBM) el ProfileId de una
// política de almacenamiento con cifrado (p. ej. la integrada "VM Encryption
// Policy"). Se usa con VirtualMachineDefinedProfileSpec cuando vCenter exige
// una política explícita en EncryptVM.
func (c *Client) EncryptionProfileID(ctx context.Context) (string, error) {
	if err := c.Connect(ctx); err != nil {
		return "", err
	}
	pc, err := pbm.NewClient(ctx, c.vim())
	if err != nil {
		return "", Errorf(CodeCreate, "no se pudo conectar al servicio SPBM (PBM) de vCenter: %v", err)
	}
	if id, err := pc.ProfileIDByName(ctx, "VM Encryption Policy"); err == nil && strings.TrimSpace(id) != "" {
		if ok, serr := pc.SupportsEncryption(ctx, id); serr == nil && ok {
			return id, nil
		}
	}
	ids, err := pc.QueryProfile(
		ctx,
		pbmtypes.PbmProfileResourceType{ResourceType: string(pbmtypes.PbmProfileResourceTypeEnumSTORAGE)},
		string(pbmtypes.PbmProfileCategoryEnumREQUIREMENT),
	)
	if err != nil {
		return "", Errorf(CodeCreate, "no se pudieron consultar las políticas de almacenamiento en SPBM: %v", err)
	}
	for _, id := range ids {
		if strings.TrimSpace(id.UniqueId) == "" {
			continue
		}
		if ok, serr := pc.SupportsEncryption(ctx, id.UniqueId); serr == nil && ok {
			return id.UniqueId, nil
		}
	}
	return "", Errorf(CodeCreate, "no se encontró ninguna política de cifrado (VM Encryption Policy) en SPBM")
}

// EncryptVM reconfigura la VM con CryptoSpecEncrypt y una política SPBM de
// cifrado (VirtualMachineDefinedProfileSpec). VirtualMachineDefaultProfileSpec
// selecciona la política por defecto del datastore (no cifrada), por lo que
// pasarla junto a CryptoSpecEncrypt sin dispositivo de seguridad provoca
// "A specified parameter was not correct: spec.vmProfile".
func (c *Client) EncryptVM(ctx context.Context, vm *object.VirtualMachine) error {
	if err := c.Connect(ctx); err != nil {
		return err
	}
	providerID, err := c.DefaultKeyProviderID(ctx)
	if err != nil {
		return err
	}
	profileID, err := c.EncryptionProfileID(ctx)
	if err != nil {
		return err
	}
	spec := types.VirtualMachineConfigSpec{
		Crypto: &types.CryptoSpecEncrypt{
			CryptoKeyId: types.CryptoKeyId{
				KeyId:      "",
				ProviderId: &types.KeyProviderId{Id: providerID},
			},
		},
		VmProfile: []types.BaseVirtualMachineProfileSpec{
			&types.VirtualMachineDefinedProfileSpec{
				ProfileId: profileID,
			},
		},
	}
	task, err := vm.Reconfigure(ctx, spec)
	if err != nil {
		return Classify(err, c.URL)
	}
	if err := task.Wait(ctx); err != nil {
		return Classify(err, c.URL)
	}
	return nil
}

func newTPMDeviceConfigSpec() *types.VirtualDeviceConfigSpec {
	tpm := &types.VirtualTPM{}
	tpm.Key = -1
	tpm.DeviceInfo = &types.Description{
		Label:   "Trusted Platform Module",
		Summary: "vTPM 2.0 (sin estado migrado del origen)",
	}
	return &types.VirtualDeviceConfigSpec{
		Operation: types.VirtualDeviceConfigSpecOperationAdd,
		Device:    tpm,
	}
}

// AddTPMDevice reconfigura la VM para añadir el dispositivo vTPM 2.0.
// En vCenter 7.0 U2+/8/9 con un key provider predeterminado, añadir el
// dispositivo directamente cifra automáticamente el VM Home (.nvram/.vmx)
// sin requerir política SPBM ni licencia Enterprise Plus.
func (c *Client) AddTPMDevice(ctx context.Context, vm *object.VirtualMachine) error {
	if err := c.Connect(ctx); err != nil {
		return err
	}
	spec := types.VirtualMachineConfigSpec{
		DeviceChange: []types.BaseVirtualDeviceConfigSpec{
			newTPMDeviceConfigSpec(),
		},
	}
	task, err := vm.Reconfigure(ctx, spec)
	if err != nil {
		return Classify(err, c.URL)
	}
	if err := task.Wait(ctx); err != nil {
		return Classify(err, c.URL)
	}
	return nil
}

// AttachTPM añade el vTPM 2.0 a la VM recién creada siguiendo una estrategia
// en tres etapas para cubrir tanto vSphere Standard/NKP moderno como vCenters
// que exigen cifrado explícito o política SPBM:
//  1. AddTPMDevice directo (auto-cifra VM Home en vCenter 7.0 U2+/8/9).
//  2. ReconfigVM combinado con CryptoSpecEncrypt + VirtualTPM (sin vmProfile).
//  3. EncryptVM con VirtualMachineDefinedProfileSpec (SPBM) + AddTPMDevice.
func (c *Client) AttachTPM(ctx context.Context, vm *object.VirtualMachine) error {
	providerID, err := c.DefaultKeyProviderID(ctx)
	if err != nil {
		return err
	}
	return attachTPMWith(
		ctx,
		func(cctx context.Context) error {
			return c.AddTPMDevice(cctx, vm)
		},
		func(cctx context.Context) error {
			spec := types.VirtualMachineConfigSpec{
				Crypto: &types.CryptoSpecEncrypt{
					CryptoKeyId: types.CryptoKeyId{
						KeyId:      "",
						ProviderId: &types.KeyProviderId{Id: providerID},
					},
				},
				DeviceChange: []types.BaseVirtualDeviceConfigSpec{
					newTPMDeviceConfigSpec(),
				},
			}
			task, rerr := vm.Reconfigure(cctx, spec)
			if rerr != nil {
				return Classify(rerr, c.URL)
			}
			if werr := task.Wait(cctx); werr != nil {
				return Classify(werr, c.URL)
			}
			return nil
		},
		func(cctx context.Context) error {
			if eerr := c.EncryptVM(cctx, vm); eerr != nil {
				return eerr
			}
			return c.AddTPMDevice(cctx, vm)
		},
	)
}

func attachTPMWith(ctx context.Context, addOnly, addWithCrypto, encryptThenAdd func(context.Context) error) error {
	err1 := addOnly(ctx)
	if err1 == nil {
		return nil
	}
	if ctx.Err() != nil {
		return err1
	}

	err2 := addWithCrypto(ctx)
	if err2 == nil {
		return nil
	}
	if ctx.Err() != nil {
		return err2
	}

	err3 := encryptThenAdd(ctx)
	if err3 == nil {
		return nil
	}
	return Errorf(CodeCreate,
		"no se pudo añadir el vTPM 2.0 (1. directo: %v; 2. crypto+vTPM: %v; 3. SPBM+vTPM: %v)",
		err1, err2, err3)
}

// datastoreByMoRef resuelve el datastore por MoRef ("Datastore:id"), por// VALOR desnudo del MoRef ("6b200a04-…" en ESXi 9, "datastore-15" en
// vCenter) o por nombre de inventario.
//
// Importante: cuando se resuelve por referencia, el objeto de govmomi no
// lleva InventoryPath y `ds.Path()` compone "[] ruta" (Common.Name() vacío)
// — hostd rechaza esa ruta al crear la VM. Así que tras validar la
// existencia por PropertyCollector se devuelve el objeto resuelto por el
// FINDER (con InventoryPath correcto).
func (c *Client) datastoreByMoRef(ctx context.Context, dsMoref string) (*object.Datastore, error) {
	if strings.Contains(dsMoref, ":") {
		return object.NewDatastore(c.vim(), parseMoRef(dsMoref)), nil
	}
	ref := types.ManagedObjectReference{Type: "Datastore", Value: dsMoref}
	var dss []mo.Datastore
	if err := (&propertyCollector{pc: property.DefaultCollector(c.vim())}).retrieve(
		ctx, []types.ManagedObjectReference{ref}, []string{"name"}, &dss,
	); err == nil && len(dss) == 1 && dss[0].Name != "" {
		if ds, ferr := c.finderFor(ctx).Datastore(ctx, dss[0].Name); ferr == nil {
			return ds, nil
		}
	}
	finder := c.finderFor(ctx)
	ds, err := finder.Datastore(ctx, dsMoref)
	if err != nil {
		return nil, Errorf(CodeDatastore, "el datastore destino %q no existe en %s: %v",
			dsMoref, SanitizeURL(c.URL), err)
	}
	return ds, nil
}

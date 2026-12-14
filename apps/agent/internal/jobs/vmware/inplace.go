// Restore in_place (fase 7): sustitución de los discos de una VM existente
// por los discos restaurados. Los VMDK restaurados se suben al datastore en
// el mismo directorio de la VM (nombres bdr-restore-*), se cambian los
// backings en UNA ReconfigVM_Task (detach de los viejos conservando sus
// ficheros + attach de los nuevos con la misma controladora/unidad) y solo
// tras el éxito (y verificación opcional) se borran los ficheros antiguos.
// La ReconfigVM_Task es atómica: si falla, la VM conserva sus discos.
package vmware

import (
	"context"
	"path"
	"strings"

	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
)

// DiskBacking describe un disco virtual actual de una VM y la ubicación de
// su fichero descriptor en el datastore.
type DiskBacking struct {
	Key           int32
	ControllerKey int32
	UnitNumber    int32
	// FileName es la ruta completa del descriptor ("[ds] dir/disk.vmdk").
	FileName string
	// DatastoreName / Dir / BaseName descomponen FileName.
	DatastoreName string
	Dir           string
	BaseName      string
	CapacityBytes int64
	Label         string
	// Device es el dispositivo completo leído de la config (se usa como
	// cuerpo del DeviceChange de tipo remove: hostd valida los campos).
	Device *types.VirtualDisk
}

// VMLayout es la disposición actual de una VM: directorio del datastore y
// discos en el orden de config.hardware.device (el orden del inventario y
// de los manifiestos).
type VMLayout struct {
	Dir     string
	VMXPath string
	Disks   []DiskBacking
}

// VMLayout recupera el directorio de la VM y sus discos actuales con sus
// backings (para el restore in_place).
func (c *Client) VMLayout(ctx context.Context, moref string) (*VMLayout, error) {
	if err := c.Connect(ctx); err != nil {
		return nil, err
	}
	pc := &propertyCollector{pc: property.DefaultCollector(c.vim())}
	ref := parseMoRef(moref)
	ref.Type = "VirtualMachine"
	var vms []mo.VirtualMachine
	if err := pc.retrieve(ctx, []types.ManagedObjectReference{ref},
		[]string{"name", "config", "snapshot"}, &vms); err != nil {
		return nil, Classify(err, c.URL)
	}
	if len(vms) != 1 || vms[0].Config == nil {
		return nil, Errorf(CodeVMNotFound, "la VM %s no existe en %s", moref, SanitizeURL(c.URL))
	}
	cfg := vms[0].Config
	out := &VMLayout{}
	out.VMXPath = cfg.Files.VmPathName
	var vmPath object.DatastorePath
	if vmPath.FromString(out.VMXPath) {
		d := path.Dir(vmPath.Path)
		if d == "." || d == "/" {
			d = ""
		}
		out.Dir = d
	}
	for _, dev := range cfg.Hardware.Device {
		disk, ok := dev.(*types.VirtualDisk)
		if !ok {
			continue
		}
		b := DiskBacking{
			Key:           disk.Key,
			ControllerKey: disk.ControllerKey,
			CapacityBytes: disk.CapacityInBytes,
			Device:        disk,
		}
		if disk.UnitNumber != nil {
			b.UnitNumber = *disk.UnitNumber
		}
		if disk.DeviceInfo != nil {
			b.Label = disk.DeviceInfo.GetDescription().Label
		}
		var fn string
		switch bk := disk.Backing.(type) {
		case *types.VirtualDiskFlatVer2BackingInfo:
			fn = bk.FileName
		case *types.VirtualDiskSparseVer2BackingInfo:
			fn = bk.FileName
		}
		b.FileName = fn
		var dp object.DatastorePath
		if fn != "" && dp.FromString(fn) {
			b.DatastoreName = dp.Datastore
			d := path.Dir(dp.Path)
			if d == "." || d == "/" {
				d = ""
			}
			b.Dir = d
			b.BaseName = path.Base(dp.Path)
		}
		out.Disks = append(out.Disks, b)
	}
	return out, nil
}

// VMHasSnapshots indica si la VM tiene alguna instantánea. El restore
// in_place se niega con snapshots presentes: los VMDK actuales forman una
// cadena referenciada y sustituirlos la corrompería.
func (c *Client) VMHasSnapshots(ctx context.Context, moref string) (bool, error) {
	if err := c.Connect(ctx); err != nil {
		return false, err
	}
	pc := &propertyCollector{pc: property.DefaultCollector(c.vim())}
	ref := parseMoRef(moref)
	ref.Type = "VirtualMachine"
	var vms []mo.VirtualMachine
	if err := pc.retrieve(ctx, []types.ManagedObjectReference{ref},
		[]string{"snapshot"}, &vms); err != nil {
		return false, Classify(err, c.URL)
	}
	if len(vms) != 1 {
		return false, Errorf(CodeVMNotFound, "la VM %s no existe en %s", moref, SanitizeURL(c.URL))
	}
	return vms[0].Snapshot != nil && len(vms[0].Snapshot.RootSnapshotList) > 0, nil
}

// NewRestoredDiskDevice construye el VirtualDisk que sustituye al disco old
// apuntando al fichero restaurado (mismo datastore/directorio que old, misma
// controladora y unidad).
func NewRestoredDiskDevice(old DiskBacking, newBaseName string, capacityBytes int64) (*types.VirtualDisk, error) {
	if old.DatastoreName == "" || old.BaseName == "" {
		return nil, Errorf(CodeCreate,
			"el disco %q no tiene fichero VMDK estándar en el datastore (no se puede sustituir in_place)", old.Label)
	}
	if !strings.HasSuffix(newBaseName, ".vmdk") {
		newBaseName += ".vmdk"
	}
	p := &object.DatastorePath{
		Datastore: old.DatastoreName,
		Path:      path.Join(old.Dir, newBaseName),
	}
	// Si el disco actual es flat (lo normal en VMFS/NFS), se conserva el
	// dispositivo completo (label, modos, shares, controladora/unidad) y
	// solo se cambia el fichero de backing.
	if old.Device != nil {
		if bk, ok := old.Device.Backing.(*types.VirtualDiskFlatVer2BackingInfo); ok {
			disk := *old.Device
			nb := *bk
			nb.FileName = p.String()
			disk.Backing = &nb
			disk.CapacityInKB = capacityBytes / 1024
			return &disk, nil
		}
	}
	thin := false
	unit := old.UnitNumber
	label := old.Label
	if label == "" {
		label = "Hard disk"
	}
	disk := &types.VirtualDisk{
		VirtualDevice: types.VirtualDevice{
			ControllerKey: old.ControllerKey,
			UnitNumber:    &unit,
			Backing: &types.VirtualDiskFlatVer2BackingInfo{
				VirtualDeviceFileBackingInfo: types.VirtualDeviceFileBackingInfo{
					FileName: p.String(),
				},
				DiskMode:        "persistent",
				ThinProvisioned: &thin,
			},
			DeviceInfo: &types.Description{Label: label, Summary: newBaseName},
		},
		CapacityInKB: capacityBytes / 1024,
	}
	return disk, nil
}

// SwapVMDisks sustituye los discos old por los newDisks en una única
// ReconfigVM_Task. Los ficheros de old NO se borran (FileOperation vacío):
// se conservan hasta que el restore confirme el éxito.
func (c *Client) SwapVMDisks(ctx context.Context, moref string, old []DiskBacking, newDisks []*types.VirtualDisk) error {
	if len(old) == 0 || len(newDisks) == 0 {
		return Errorf(CodeCreate, "swap de discos sin discos que sustituir")
	}
	// Claves nuevas únicas (el servidor rechaza claves duplicadas): se parte
	// de la clave máxima de TODA la config, no solo de los discos, porque la
	// controladora y las NICs también ocupan claves.
	maxKey, err := c.maxDeviceKey(ctx, moref)
	if err != nil {
		return err
	}
	for _, o := range old {
		if o.Key > maxKey {
			maxKey = o.Key
		}
	}
	nextKey := maxKey + 10

	spec := types.VirtualMachineConfigSpec{}
	for _, o := range old {
		dev := o.Device
		if dev == nil {
			dev = &types.VirtualDisk{VirtualDevice: types.VirtualDevice{
				Key:           o.Key,
				ControllerKey: o.ControllerKey,
			}}
		}
		spec.DeviceChange = append(spec.DeviceChange, &types.VirtualDeviceConfigSpec{
			Operation: types.VirtualDeviceConfigSpecOperationRemove,
			Device:    dev,
		})
	}
	for i, nd := range newDisks {
		if nd.Key == 0 {
			nd.Key = nextKey + int32(i)
		}
		spec.DeviceChange = append(spec.DeviceChange, &types.VirtualDeviceConfigSpec{
			Operation: types.VirtualDeviceConfigSpecOperationAdd,
			Device:    nd,
		})
	}
	v := object.NewVirtualMachine(c.vim(), parseMoRef(moref))
	task, err := v.Reconfigure(ctx, spec)
	if err != nil {
		return Classify(err, c.URL)
	}
	if err := task.Wait(ctx); err != nil {
		return Classify(err, c.URL)
	}
	return nil
}

// maxDeviceKey devuelve la clave máxima de todos los dispositivos virtuales
// de la VM (controladoras, discos, NICs, CD-ROM…).
func (c *Client) maxDeviceKey(ctx context.Context, moref string) (int32, error) {
	pc := &propertyCollector{pc: property.DefaultCollector(c.vim())}
	ref := parseMoRef(moref)
	ref.Type = "VirtualMachine"
	var vms []mo.VirtualMachine
	if err := pc.retrieve(ctx, []types.ManagedObjectReference{ref}, []string{"config"}, &vms); err != nil {
		return 0, Classify(err, c.URL)
	}
	if len(vms) != 1 || vms[0].Config == nil {
		return 0, Errorf(CodeVMNotFound, "la VM %s no existe en %s", moref, SanitizeURL(c.URL))
	}
	var max int32
	for _, dev := range vms[0].Config.Hardware.Device {
		if k := dev.GetVirtualDevice().Key; k > max {
			max = k
		}
	}
	return max, nil
}

// RollbackVMDisks deja la VM con sus discos originales (old) tras un swap
// fallido o una verificación fallida. Los ficheros de old NO se tocan. Solo
// se retiran los discos restaurados (restoredFiles, rutas de fichero); los
// dispositivos que no formaban parte del swap (RDM, discos no soportados) se
// dejan intactos. Si los originales ya están attached es un no-op.
func (c *Client) RollbackVMDisks(ctx context.Context, moref string, old []DiskBacking, restoredFiles []string) error {
	cur, err := c.VMLayout(ctx, moref)
	if err != nil {
		return err
	}
	attached := map[string]bool{}
	for _, d := range cur.Disks {
		if d.FileName != "" {
			attached[strings.ToLower(d.FileName)] = true
		}
	}
	allOldPresent := true
	for _, o := range old {
		if !attached[strings.ToLower(o.FileName)] {
			allOldPresent = false
			break
		}
	}
	toRemove := map[string]bool{}
	for _, f := range restoredFiles {
		toRemove[strings.ToLower(f)] = true
	}
	var cuts []DiskBacking
	for _, d := range cur.Disks {
		if toRemove[strings.ToLower(d.FileName)] {
			cuts = append(cuts, d)
		}
	}
	if allOldPresent && len(cuts) == 0 {
		return nil // la VM conserva sus discos originales
	}

	baseKey, err := c.maxDeviceKey(ctx, moref)
	if err != nil {
		return err
	}
	spec := types.VirtualMachineConfigSpec{}
	for _, d := range cuts {
		dev := d.Device
		if dev == nil {
			dev = &types.VirtualDisk{VirtualDevice: types.VirtualDevice{
				Key:           d.Key,
				ControllerKey: d.ControllerKey,
			}}
		}
		spec.DeviceChange = append(spec.DeviceChange, &types.VirtualDeviceConfigSpec{
			Operation: types.VirtualDeviceConfigSpecOperationRemove,
			Device:    dev,
		})
	}
	next := baseKey + 10
	for _, o := range old {
		if o.FileName == "" || attached[strings.ToLower(o.FileName)] {
			continue // ya attached: no duplicar el dispositivo
		}
		next++
		unit := o.UnitNumber
		disk := &types.VirtualDisk{
			VirtualDevice: types.VirtualDevice{
				Key:           next,
				ControllerKey: o.ControllerKey,
				UnitNumber:    &unit,
				Backing: &types.VirtualDiskFlatVer2BackingInfo{
					VirtualDeviceFileBackingInfo: types.VirtualDeviceFileBackingInfo{
						FileName: o.FileName,
					},
					DiskMode: "persistent",
				},
				DeviceInfo: &types.Description{Label: o.Label, Summary: o.BaseName},
			},
			CapacityInKB: o.CapacityBytes / 1024,
		}
		spec.DeviceChange = append(spec.DeviceChange, &types.VirtualDeviceConfigSpec{
			Operation: types.VirtualDeviceConfigSpecOperationAdd,
			Device:    disk,
		})
	}
	v := object.NewVirtualMachine(c.vim(), parseMoRef(moref))
	task, err := v.Reconfigure(ctx, spec)
	if err != nil {
		return Classify(err, c.URL)
	}
	return task.Wait(ctx)
}

// DeleteOldDiskFiles borra del datastore los descriptores y flat de los
// discos antiguos (ya desasociados de la VM). Solo se llama tras el swap
// exitoso. Best-effort: devuelve el primer error real (ignora ficheros que
// ya no existen).
func (c *Client) DeleteOldDiskFiles(ctx context.Context, old []DiskBacking) error {
	if err := c.Connect(ctx); err != nil {
		return err
	}
	dc, err := c.finderFor(ctx).DatacenterOrDefault(ctx, "*")
	if err != nil {
		return err
	}
	var firstErr error
	for _, d := range old {
		if d.DatastoreName == "" || d.BaseName == "" {
			continue
		}
		ds, derr := c.datastoreByMoRef(ctx, d.DatastoreName)
		if derr != nil {
			if firstErr == nil {
				firstErr = derr
			}
			continue
		}
		fm := ds.NewFileManager(dc, false)
		names := []string{d.BaseName}
		if strings.HasSuffix(d.BaseName, ".vmdk") {
			flat := strings.TrimSuffix(d.BaseName, ".vmdk") + "-flat.vmdk"
			if flat != d.BaseName {
				names = append(names, flat)
			}
		}
		for _, n := range names {
			p := n
			if d.Dir != "" {
				p = path.Join(d.Dir, n)
			}
			// Descriptor y flat: un fallo por fichero ausente no es error.
			if e := fm.Delete(ctx, ds.Path(p)); e != nil {
				msg := strings.ToLower(e.Error())
				if strings.Contains(msg, "not found") || strings.Contains(msg, "no such") {
					continue
				}
				if firstErr == nil {
					firstErr = Wrap(e, CodeDatastore, "borrar %s", p)
				}
			}
		}
	}
	return firstErr
}

// DeleteRestoredVMDKs borra ficheros VMDK nuevos subidos para el restore
// (descriptor + flat) en el datastore indicado. Limpieza en caso de fallo.
func (c *Client) DeleteRestoredVMDKs(ctx context.Context, dsMoref, dir, baseName string) error {
	if err := c.Connect(ctx); err != nil {
		return err
	}
	ds, err := c.datastoreByMoRef(ctx, dsMoref)
	if err != nil {
		return err
	}
	dc, err := c.finderFor(ctx).DatacenterOrDefault(ctx, "*")
	if err != nil {
		return err
	}
	fm := ds.NewFileManager(dc, false)
	if !strings.HasSuffix(baseName, ".vmdk") {
		baseName += ".vmdk"
	}
	p := baseName
	if dir != "" {
		p = path.Join(dir, baseName)
	}
	_ = fm.Delete(ctx, ds.Path(p))
	flat := strings.TrimSuffix(p, ".vmdk") + "-flat.vmdk"
	return fm.Delete(ctx, ds.Path(flat))
}

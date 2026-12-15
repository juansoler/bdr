// Subida de discos al datastore vía HTTP API (fase 6): descriptor VMDK
// (vmfs) + flat con la imagen raw en streaming. Funciona en ESXi standalone
// y vCenter; sin OvfManager (degradado en standalone) y sin ficheros
// temporales locales — el flat se sube directamente desde el lector de
// blobs del destino con Content-Length exacto (capacidad del disco).
//
// Helpers del datacenter: finder, pool, folders, VM por nombre y MoRef.
package vmware

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/vim25/types"
)

// vmfsDiskDescriptor genera el descriptor VMDK de un disco vmfs que apunta
// a su flat en el mismo directorio.
//
// Formato EXACTO que DiskLib acepta: el token de tipo de extent va SIN
// comillas (`RW <n> VMFS "<flat>"`) y el DDB lleva virtualHWVersion. Con el
// tipo entrecomillado (`"vmfs"`) DiskLib_Check devuelve "The file specified
// is not a virtual disk (15)" y la VM registra discos de 0 MB que no
// enumeran (regresión detectada en el primer cross real).
func vmfsDiskDescriptor(diskName string, capacity int64) string {
	sectors := capacity / 512
	cylinders := sectors / (16 * 63)
	if cylinders < 1 {
		cylinders = 1
	}
	if cylinders > 16383 {
		cylinders = 16383 // tope del BIOS LSI Logic
	}
	return fmt.Sprintf(`# Disk DescriptorFile
version=1
encoding="UTF-8"
CID=fffffffe
parentCID=ffffffff
createType="vmfs"

# Extent description
RW %d VMFS "%s-flat.vmdk"

# The Disk Data Base
#DDB

ddb.virtualHWVersion = "14"
ddb.geometry.cylinders = "%d"
ddb.geometry.heads = "16"
ddb.geometry.sectors = "63"
ddb.adapterType = "lsilogic"
`, sectors, diskName, cylinders)
}

// UploadFlatDiskForRestore sube el disco (descriptor+flat) al datastore del
// destino para el restore, resolviendo el datastore por MoRef o nombre.
// El flat se sube en streaming con Content-Length exacto (capacity): el
// lector src DEBE producir exactamente capacity bytes.
//
// El Timeout global del cliente HTTP de govmomi aplica al INTERCAMBIO
// COMPLETO (incluido el cuerpo): con el default de 5 min, cualquier disco
// mayor de unos cientos de MB moriría con "Client.Timeout exceeded while
// awaiting headers" (el hostd responde las cabeceras al terminar de recibir
// el fichero). Durante la subida se desactiva y se restaura al salir — el
// flujo del restore es secuencial, no hay llamadas concurrentes sobre este
// cliente, y la cancelación real viaja en el ctx.
func (c *Client) UploadFlatDiskForRestore(ctx context.Context, dsMoref, dir, diskName string, capacity int64, src io.Reader) error {
	if err := c.Connect(ctx); err != nil {
		return err
	}
	ds, err := c.datastoreByMoRef(ctx, dsMoref)
	if err != nil {
		return err
	}
	prevTimeout := c.vim().Client.Timeout
	c.vim().Client.Timeout = 0
	defer func() { c.vim().Client.Timeout = prevTimeout }()

	descriptor := vmfsDiskDescriptor(diskName, capacity)
	if err := ds.Upload(ctx, strings.NewReader(descriptor), dir+"/"+diskName+".vmdk", nil); err != nil {
		return Wrap(err, CodeDatastore, "subir descriptor %s/%s.vmdk", dir, diskName)
	}
	if err := ds.Upload(ctx, src, dir+"/"+diskName+"-flat.vmdk", nil); err != nil {
		return Wrap(err, CodeDatastore, "subir flat %s/%s-flat.vmdk (%d bytes): %v (revisa la conectividad del agente con el host: la velocidad de subida marca el RTO)", dir, diskName, capacity, err)
	}
	return nil
}

// CleanupRestoredVM destruye una VM registrada con ese nombre (si existe) y
// borra su directorio del datastore (limpieza de restore anterior).
func (c *Client) CleanupRestoredVM(ctx context.Context, dsMoref, dir, vmName string) error {
	// VM registrada.
	if inv, err := c.Collect(ctx); err == nil {
		for i := range inv.VMs {
			if inv.VMs[i].Name == vmName {
				if derr := c.DestroyVM(ctx, inv.VMs[i].MoRefID); derr != nil {
					return derr
				}
				break
			}
		}
	}
	// Directorio del datastore (puede no existir).
	if derr := c.DeleteRestoreDir(ctx, dsMoref, dir); derr != nil {
		return derr
	}
	return nil
}

// DeleteRestoreDir borra el directorio del datastore usado por un restore
// fallido (limpieza garantizada de la VM parcial).
func (c *Client) DeleteRestoreDir(ctx context.Context, dsMoref, dir string) error {
	ds, err := c.datastoreByMoRef(ctx, dsMoref)
	if err != nil {
		return err
	}
	dc, err := c.finderFor(ctx).DatacenterOrDefault(ctx, "*")
	if err != nil {
		return err
	}
	return c.DeleteDatastoreDir(ctx, ds, dc, dir)
}

// DatastoreDirName normaliza el nombre de la VM como directorio del
// datastore (los nombres de VM de vSphere no admiten barra).
func DatastoreDirName(name string) string {
	r := strings.NewReplacer("/", "-", "\\", "-", ":", "-")
	name = r.Replace(name)
	if name == "" {
		return "vm-restaurada"
	}
	return name
}

// DatastoreDiskName devuelve el nombre base del disco i (disk0, disk1…).
func DatastoreDiskName(i int) string {
	return fmt.Sprintf("disk%d", i)
}

// finderFor devuelve un finder enraizado en el client conectado.
func (c *Client) finderFor(ctx context.Context) *find.Finder {
	f := find.NewFinder(c.vim(), true)
	if dc, err := f.DatacenterOrDefault(ctx, "*"); err == nil {
		f.SetDatacenter(dc)
	}
	return f
}

// defaultPool devuelve el resource pool por defecto del host conectado.
func (c *Client) defaultPool(ctx context.Context) (*object.ResourcePool, error) {
	pools, err := c.finderFor(ctx).ResourcePoolList(ctx, "*")
	if err != nil || len(pools) == 0 {
		return nil, Errorf(CodeCreate, "sin resource pool en %s: %v", SanitizeURL(c.URL), err)
	}
	return pools[0], nil
}

// defaultFolders devuelve las carpetas del datacenter por defecto.
func (c *Client) defaultFolders(ctx context.Context) (*object.DatacenterFolders, error) {
	dc, err := c.finderFor(ctx).DatacenterOrDefault(ctx, "*")
	if err != nil {
		return nil, Classify(err, c.URL)
	}
	return dc.Folders(ctx)
}

// findVMByName busca una VM por nombre en el inventario.
func (c *Client) findVMByName(ctx context.Context, name string) (*object.VirtualMachine, error) {
	inv, err := c.Collect(ctx)
	if err != nil {
		return nil, err
	}
	for i := range inv.VMs {
		if inv.VMs[i].Name == name {
			return object.NewVirtualMachine(c.vim(), parseMoRef(inv.VMs[i].MoRefID)), nil
		}
	}
	return nil, Errorf(CodeCreate, "la VM %q no aparece en el inventario", name)
}

func parseMoRef(moref string) types.ManagedObjectReference {
	// Los moref que BDR genera viienen como "Tipo:Valor" o solo Valor con
	// tipo inferido; el formato del panel es "VirtualMachine:vm-105".
	for _, t := range []string{"VirtualMachine", "Datastore", "ResourcePool", "Folder", "HostSystem", "Datacenter"} {
		if len(moref) > len(t)+1 && moref[:len(t)+1] == t+":" {
			return types.ManagedObjectReference{Type: t, Value: moref[len(t)+1:]}
		}
	}
	return types.ManagedObjectReference{Type: "VirtualMachine", Value: moref}
}

// DestroyVM elimina la VM y sus discos (limpieza de restore fallido o VM parcial).
func (c *Client) DestroyVM(ctx context.Context, moref string) error {
	vm := object.NewVirtualMachine(c.vim(), parseMoRef(moref))
	task, err := vm.Destroy(ctx)
	if err != nil {
		return Classify(err, c.URL)
	}
	return task.Wait(ctx)
}

// DeleteDatastoreDir borra un directorio del datastore.
func (c *Client) DeleteDatastoreDir(ctx context.Context, ds *object.Datastore, dc *object.Datacenter, dir string) error {
	fm := ds.NewFileManager(dc, false)
	return fm.Delete(ctx, ds.Path(dir))
}

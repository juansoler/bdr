// Changed Block Tracking (CBT) de vSphere (fase 8):
//   - Habilitar el tracking en la VM (config.changeTrackingEnabled) solo si el
//     operador lo pide o va a usarse incremental. NUNCA se habilita a la
//     brava: el stun de un reconfig en caliente es una decisión del operador
//     (el backup full sigue siendo válido sin CBT).
//   - Consultar las áreas modificadas de cada disco con el ChangeId guardado
//     en el manifiesto padre (QueryChangedDiskAreas). El ChangeId se obtiene
//     del snapshot BDR recién creado: representa EXACTAMENTE el estado
//     capturado y es la base del siguiente incremental.
//   - Alinear los rangos a fronteras de segmento del motor de imagen para no
//     fragmentar objetos pequeños y poder heredar streams del padre.
//
// Un ChangeId inválido (reset por consolidación, power cycle, recreación de
// disco…) NO se adivina: el llamante degrada a backup completo y lo declara
// en el resultado (nunca se sella un incremental con datos incompletos).
package vmware

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"
)

// ChangedExtent es un rango [Offset, Offset+Length) modificado desde el
// ChangeId de referencia.
type ChangedExtent struct {
	Offset int64
	Length int64
}

// ChangeTrackingEnabled consulta el flag config.changeTrackingEnabled de la
// VM (nil = no expuesto por el host).
func (c *Client) ChangeTrackingEnabled(ctx context.Context, moref string) (*bool, error) {
	if err := c.Connect(ctx); err != nil {
		return nil, err
	}
	var vms []mo.VirtualMachine
	pc := &propertyCollector{pc: property.DefaultCollector(c.vim())}
	if err := pc.retrieve(ctx, []types.ManagedObjectReference{
		{Type: "VirtualMachine", Value: moref},
	}, []string{"config"}, &vms); err != nil {
		return nil, Classify(err, c.URL)
	}
	if len(vms) != 1 || vms[0].Config == nil {
		return nil, Errorf(CodeVMNotFound, "la VM %s no existe en %s", moref, SanitizeURL(c.URL))
	}
	return vms[0].Config.ChangeTrackingEnabled, nil
}

// EnsureCBT habilita el Change Block Tracking si no lo está. Es IDEMPOTENTE.
// El reconfig sobre una VM encendida puede provocar un stun breve (igual que
// un snapshot); si el host lo rechaza, se devuelve un error E_VMWARE_CBT y el
// llamante decide (el backup completo no depende de CBT).
func (c *Client) EnsureCBT(ctx context.Context, moref string) error {
	enabled, err := c.ChangeTrackingEnabled(ctx, moref)
	if err != nil {
		return err
	}
	if enabled != nil && *enabled {
		return nil
	}
	vm := object.NewVirtualMachine(c.vim(), types.ManagedObjectReference{
		Type: "VirtualMachine", Value: moref,
	})
	task, err := vm.Reconfigure(ctx, types.VirtualMachineConfigSpec{
		ChangeTrackingEnabled: types.NewBool(true),
	})
	if err != nil {
		return c.cbtError(err, "habilitar CBT")
	}
	if err := task.Wait(ctx); err != nil {
		return c.cbtError(err, "habilitar CBT")
	}
	return nil
}

// cbtError convierte un fallo de CBT: los fallos de vSphere son E_VMWARE_CBT
// (degradables a full); los de red/TLS se clasifican como conexión (no se
// degradan: reintentar el job tiene sentido).
func (c *Client) cbtError(err error, what string) error {
	if err == nil {
		return nil
	}
	if CodeOf(err) != "" {
		return err
	}
	if isTLSOrNetwork(err.Error()) {
		return Classify(err, c.URL)
	}
	if soap.IsVimFault(err) || soap.IsSoapFault(err) {
		detail := err.Error()
		if sf := soap.ToSoapFault(err); sf != nil && sf.String != "" {
			detail = sf.String
		}
		return Wrap(err, CodeCBT, "%s: %s", what, detail)
	}
	return Wrap(err, CodeCBT, "%s", what)
}

// QueryChangedAreas consulta las áreas modificadas de un disco desde el
// ChangeId de referencia. snapshot: snapshot actual de la VM (obligatorio en
// VMs encendidas; nil solo es válido con la VM apagada). Itera por tramos
// hasta cubrir el disco completo.
func (c *Client) QueryChangedAreas(ctx context.Context, moref string,
	snapshot *types.ManagedObjectReference, deviceKey int32, changeID string,
	diskBytes int64) ([]ChangedExtent, error) {

	if strings.TrimSpace(changeID) == "" {
		return nil, Errorf(CodeCBT, "el disco %d no tiene change_id de referencia en el manifiesto padre", deviceKey)
	}
	ref := types.ManagedObjectReference{Type: "VirtualMachine", Value: moref}
	var out []ChangedExtent
	var offset int64
	for {
		res, err := methods.QueryChangedDiskAreas(ctx, c.vim(), &types.QueryChangedDiskAreas{
			This:        ref,
			Snapshot:    snapshot,
			DeviceKey:   deviceKey,
			StartOffset: offset,
			ChangeId:    changeID,
		})
		if err != nil {
			return nil, c.cbtError(err, "consultar áreas modificadas (CBT)")
		}
		if res == nil {
			return nil, Errorf(CodeCBT, "respuesta CBT vacía para el disco %d", deviceKey)
		}
		info := res.Returnval
		for _, a := range info.ChangedArea {
			if a.Length <= 0 {
				continue
			}
			out = append(out, ChangedExtent{Offset: a.Start, Length: a.Length})
		}
		if info.Length <= 0 {
			break
		}
		next := info.StartOffset + info.Length
		if next <= offset {
			break // sin progreso: no debe colgarse
		}
		offset = next
		if diskBytes > 0 && offset >= diskBytes {
			break
		}
	}
	return out, nil
}

// DiskChangeIDs lee el ChangeId de cada disco (por deviceKey). Con snapshot
// no nil se lee de la config CONGELADA del snapshot (punto exacto de la
// captura); con nil, de la config actual de la VM (solo seguro con la VM
// apagada o sin cambios en vuelo). Los discos sin ChangeId (CBT no efectivo
// en ese disco) se omiten.
func (c *Client) DiskChangeIDs(ctx context.Context, moref string,
	snapshot *types.ManagedObjectReference) (map[int32]string, error) {

	if err := c.Connect(ctx); err != nil {
		return nil, err
	}
	var devices []types.BaseVirtualDevice
	pc := &propertyCollector{pc: property.DefaultCollector(c.vim())}
	if snapshot != nil {
		var snaps []mo.VirtualMachineSnapshot
		if err := pc.retrieve(ctx, []types.ManagedObjectReference{*snapshot},
			[]string{"config"}, &snaps); err != nil {
			return nil, c.cbtError(err, "leer el change_id del snapshot")
		}
		if len(snaps) != 1 {
			return nil, Errorf(CodeSnapshot, "el snapshot %s no existe en %s", snapshot.Value, SanitizeURL(c.URL))
		}
		devices = snaps[0].Config.Hardware.Device
	} else {
		var vms []mo.VirtualMachine
		if err := pc.retrieve(ctx, []types.ManagedObjectReference{
			{Type: "VirtualMachine", Value: moref},
		}, []string{"config"}, &vms); err != nil {
			return nil, c.cbtError(err, "leer el change_id de los discos")
		}
		if len(vms) != 1 || vms[0].Config == nil {
			return nil, Errorf(CodeVMNotFound, "la VM %s no existe en %s", moref, SanitizeURL(c.URL))
		}
		devices = vms[0].Config.Hardware.Device
	}

	out := map[int32]string{}
	for _, dev := range devices {
		disk, ok := dev.(*types.VirtualDisk)
		if !ok {
			continue
		}
		switch b := disk.Backing.(type) {
		case *types.VirtualDiskFlatVer2BackingInfo:
			if b.ChangeId != "" {
				out[disk.Key] = b.ChangeId
			}
		case *types.VirtualDiskSparseVer2BackingInfo:
			if b.ChangeId != "" {
				out[disk.Key] = b.ChangeId
			}
		case *types.VirtualDiskRawDiskMappingVer1BackingInfo:
			if b.ChangeId != "" {
				out[disk.Key] = b.ChangeId
			}
		}
	}
	return out, nil
}

// DiskChangeIDsForBackup lee los ChangeIds que servirán de base al siguiente
// incremental. Con snapshot se lee su config congelada (punto exacto de la
// captura). Sin snapshot y con la VM APAGADA (sin cambios posibles), si la
// config no expone ChangeIds se crea un snapshot temporal solo para leerlos y
// se elimina: el punto de referencia sigue siendo el estado capturado.
func (c *Client) DiskChangeIDsForBackup(ctx context.Context, moref string,
	snapshot *SnapshotHandle, poweredOff bool) (map[int32]string, error) {

	ids, err := c.DiskChangeIDs(ctx, moref, snapshot.Ref())
	if err != nil {
		return nil, err
	}
	if len(ids) > 0 || snapshot != nil || !poweredOff {
		return ids, nil
	}
	name := fmt.Sprintf("%s%d", BDRCustomSnapshotPrefix, time.Now().UnixMilli())
	temp, err := c.CreateSnapshot(ctx, moref, name,
		"Snapshot temporal de BDR para obtener los ChangeIds de CBT", false)
	if err != nil {
		return nil, err
	}
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	if derr := c.DeleteSnapshot(dctx, temp); derr != nil {
		return nil, Wrap(derr, CodeCBT, "no se pudo eliminar el snapshot temporal de CBT %s", name)
	}
	return c.DiskChangeIDs(ctx, moref, temp.Ref())
}

// AlignChangedSegments alinea los rangos modificados a fronteras de segmento
// del motor de imagen y los fusiona (rangos solapados o contiguos). Así el
// incremental sustituye segmentos enteros del padre: coste de objetos
// acotado y cobertura verificable. segment <= 0 desactiva la alineación.
func AlignChangedSegments(extents []ChangedExtent, diskBytes, segment int64) []ChangedExtent {
	type interval struct{ start, end int64 }
	var ivs []interval
	for _, e := range extents {
		if e.Length <= 0 {
			continue
		}
		start, end := e.Offset, e.Offset+e.Length
		if segment > 0 {
			start = (start / segment) * segment
			end = ((end + segment - 1) / segment) * segment
		}
		if start < 0 {
			start = 0
		}
		if diskBytes > 0 && end > diskBytes {
			end = diskBytes
		}
		if start >= end {
			continue
		}
		if diskBytes > 0 && start >= diskBytes {
			continue
		}
		ivs = append(ivs, interval{start, end})
	}
	if len(ivs) == 0 {
		return nil
	}
	sort.Slice(ivs, func(i, j int) bool { return ivs[i].start < ivs[j].start })
	out := []ChangedExtent{{Offset: ivs[0].start, Length: ivs[0].end - ivs[0].start}}
	for _, iv := range ivs[1:] {
		last := &out[len(out)-1]
		if iv.start <= last.Offset+last.Length {
			if end := iv.end; end > last.Offset+last.Length {
				last.Length = end - last.Offset
			}
			continue
		}
		out = append(out, ChangedExtent{Offset: iv.start, Length: iv.end - iv.start})
	}
	return out
}

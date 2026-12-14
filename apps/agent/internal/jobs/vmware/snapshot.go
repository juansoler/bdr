// Ciclo de vida de snapshots temporales de BDR para backup de VMs
// encendidas (fase 5):
//   - Nombres reconocibles: bdr-vmware-snap-<ts> — los snapshots con ese
//     prefijo SON de BDR y pueden limpiarse; los demás NUNCA se tocan.
//   - Eliminación garantizada (defer) con consolidación, registrando los
//     fallos para que el panel ofrezca limpieza.
//   - Detector de huérfanos: snapshots BDR de intentos anteriores caídos
//     (más antiguos que un margen de seguridad) se eliminan al empezar un
//     nuevo backup de la misma VM.
//   - Consistencia: crash_consistent (snapshot) o filesystem_consistent
//     (quiesce vía VMware Tools/VSS). NUNCA se declara una consistencia
//     que no se haya conseguido.
package vmware

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"
)

// BDRCustomSnapshotPrefix identifica los snapshots creados por BDR.
const BDRCustomSnapshotPrefix = "bdr-vmware-snap-"

// orphanGracePeriod: un snapshot BDR más reciente que este margen podría
// pertenecer a un job en curso sobre la misma VM y NO se considera huérfano.
const orphanGracePeriod = 10 * time.Minute

// SnapshotHandle representa un snapshot temporal BDR con su limpieza
// garantizada. Delete debe llamarse SIEMPRE (defer); si falla, queda
// registrado en Orphaned para que el resultado del job lo reporte.
type SnapshotHandle struct {
	VMMoRef  types.ManagedObjectReference // VM dueña del snapshot
	MoRef    types.ManagedObjectReference // MoRef del snapshot
	Name     string
	Orphaned []string // snapshots BDR que no se pudieron eliminar (limpieza fallida)
	deleted  bool
}

// Ref devuelve el MoRef del snapshot para la API (nil si el handle es nil):
// QueryChangedDiskAreas lo exige en VMs encendidas.
func (h *SnapshotHandle) Ref() *types.ManagedObjectReference {
	if h == nil {
		return nil
	}
	ref := h.MoRef
	return &ref
}

// CreateSnapshot crea el snapshot temporal BDR (memory=false: sin estado
// de RAM; quiesce según el modo de consistencia pedido) y devuelve el
// handle con su MoRef para ExportSnapshot.
func (c *Client) CreateSnapshot(ctx context.Context, vmMoref, name, description string, quiesce bool) (*SnapshotHandle, error) {
	vm := object.NewVirtualMachine(c.vim(), types.ManagedObjectReference{
		Type: "VirtualMachine", Value: vmMoref,
	})
	task, err := vm.CreateSnapshot(ctx, name, description, false, quiesce)
	if err != nil {
		return nil, Classify(err, c.URL)
	}
	info, err := task.WaitForResult(ctx)
	if err != nil {
		return nil, Classify(err, c.URL)
	}
	ref, ok := info.Result.(types.ManagedObjectReference)
	if !ok {
		return nil, Errorf(CodeSnapshot, "CreateSnapshot no devolvió la referencia del snapshot")
	}
	return &SnapshotHandle{
		VMMoRef: types.ManagedObjectReference{Type: "VirtualMachine", Value: vmMoref},
		MoRef:   ref,
		Name:    name,
	}, nil
}

// Delete elimina el snapshot por MoRef (RemoveSnapshot_Task sobre el propio
// snapshot: el nombre puede resolver múltiples snapshots si quedaron
// duplicados de intentos anteriores). Idempotente: la segunda llamada no
// hace nada; si ya no existe se considera eliminado.
func (c *Client) DeleteSnapshot(ctx context.Context, h *SnapshotHandle) error {
	if h == nil || h.deleted {
		return nil
	}
	h.deleted = true
	req := types.RemoveSnapshot_Task{
		This:           h.MoRef,
		RemoveChildren: false,
		Consolidate:    types.NewBool(true),
	}
	res, err := methods.RemoveSnapshot_Task(ctx, c.vim(), &req)
	if err != nil {
		// Ya eliminado (intento anterior o limpieza manual): no es error.
		if soap.IsVimFault(err) {
			if _, missing := soap.ToVimFault(err).(*types.ManagedObjectNotFound); missing {
				return nil
			}
		}
		h.Orphaned = append(h.Orphaned, h.Name)
		return Classify(err, c.URL)
	}
	task := object.NewTask(c.vim(), res.Returnval)
	if err := task.Wait(ctx); err != nil {
		h.Orphaned = append(h.Orphaned, h.Name)
		return Classify(err, c.URL)
	}
	return nil
}

// SnapshotTreeInfo describe los snapshots existentes de una VM (nombre,
// MoRef y fecha de creación), aplanando el árbol.
type SnapshotTreeInfo struct {
	MoRef     types.ManagedObjectReference
	Name      string
	CreatedAt time.Time
}

// ListSnapshots recupera el árbol de snapshots de la VM (solo lectura).
func (c *Client) ListSnapshots(ctx context.Context, vmMoref string) ([]SnapshotTreeInfo, error) {
	var vms []mo.VirtualMachine
	pc := &propertyCollector{pc: property.DefaultCollector(c.vim())}
	if err := pc.retrieve(ctx, []types.ManagedObjectReference{
		{Type: "VirtualMachine", Value: vmMoref},
	}, []string{"snapshot"}, &vms); err != nil {
		return nil, Classify(err, c.URL)
	}
	if len(vms) != 1 || vms[0].Snapshot == nil {
		return nil, nil
	}
	var out []SnapshotTreeInfo
	var walk func(nodes []types.VirtualMachineSnapshotTree)
	walk = func(nodes []types.VirtualMachineSnapshotTree) {
		for i := range nodes {
			n := nodes[i]
			out = append(out, SnapshotTreeInfo{
				MoRef:     n.Snapshot,
				Name:      n.Name,
				CreatedAt: n.CreateTime,
			})
			walk(n.ChildSnapshotList)
		}
	}
	walk(vms[0].Snapshot.RootSnapshotList)
	return out, nil
}

// CleanOrphanBDRCustomSnapshots elimina los snapshots BDR huérfanos de la
// VM (intentos anteriores caídos): prefijo BDR + CreateTime anterior al
// margen de gracia. Los snapshots AJENOS nunca se tocan. Devuelve los
// nombres eliminados y los que quedaron pendientes (fallo de limpieza).
func (c *Client) CleanOrphanBDRCustomSnapshots(ctx context.Context, vmMoref string, keep string) (deleted, pending []string) {
	snaps, err := c.ListSnapshots(ctx, vmMoref)
	if err != nil {
		return nil, nil
	}
	now := time.Now()
	for _, s := range snaps {
		if !strings.HasPrefix(s.Name, BDRCustomSnapshotPrefix) {
			continue // snapshot ajeno: nunca se toca
		}
		if s.Name == keep {
			continue // el del job actual
		}
		if now.Sub(s.CreatedAt) < orphanGracePeriod {
			continue // posiblemente un job en curso: no se toca
		}
		h := &SnapshotHandle{MoRef: s.MoRef, Name: s.Name}
		if derr := c.DeleteSnapshot(ctx, h); derr != nil {
			pending = append(pending, s.Name)
		} else {
			deleted = append(deleted, s.Name)
		}
	}
	return deleted, pending
}

// ConsistencyForMode devuelve el nivel de consistencia REAL del manifiesto
// para el modo pedido y el resultado del quiescing.
func ConsistencyForMode(mode string, quiesced bool) string {
	switch mode {
	case "shutdown":
		return "cold_shutdown"
	case "quiesce":
		if quiesced {
			return "filesystem_consistent"
		}
		return "crash_consistent"
	default: // snapshot
		return "crash_consistent"
	}
}

// describeSnapshotResume compone el aviso de snapshots huérfanos para el
// resultado del job.
func describeSnapshotResume(h *SnapshotHandle) string {
	if h == nil || len(h.Orphaned) == 0 {
		return ""
	}
	return fmt.Sprintf("snapshots BDR no eliminados (limpiar en el panel): %s",
		strings.Join(h.Orphaned, ", "))
}

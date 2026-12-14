// Tests de fase 5 contra el ESXi/vCenter REAL (opt-in con BDR_VMWARE_LAB_*):
// ciclo de vida de snapshots BDR (crear, listar, borrar, huérfanos) y su
// integración con el backup de una VM encendida.
package vmware

import (
	"context"
	"testing"
	"time"

	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/vim25/types"
)

// TestLabSnapshotLifecycle: crear → listar → borrar el snapshot BDR; un
// snapshot AJENO creado en el test sobrevive a la limpieza de huérfanos.
func TestLabSnapshotLifecycle(t *testing.T) {
	c := newLabClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	vm := labSelectVM(t, c, ctx, false /*cualquier estado*/)
	snapName := BDRCustomSnapshotPrefix + "lifecycle"

	// Snapshot ajeno primero: no debe ser tocado jamás.
	foreignName := "bdr-foreign-snapshot-do-not-touch"
	foreignTask, err := object.NewVirtualMachine(c.vim(), vmMoRef(vm.MoRefID)).
		CreateSnapshot(ctx, foreignName, "ajeno (debe sobrevivir al test)", false, false)
	if err != nil {
		t.Fatalf("snapshot ajeno: %v", err)
	}
	if err := foreignTask.Wait(ctx); err != nil {
		t.Fatalf("snapshot ajeno task: %v", err)
	}
	t.Logf("snapshot ajeno creado: %s", foreignName)

	// Snapshot BDR.
	snap, err := c.CreateSnapshot(ctx, vm.MoRefID, snapName, "test de ciclo de vida BDR", false)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}
	snaps, err := c.ListSnapshots(ctx, vm.MoRefID)
	if err != nil {
		t.Fatalf("ListSnapshots: %v", err)
	}
	var found, foreignFound bool
	for _, s := range snaps {
		if s.Name == snapName {
			found = true
		}
		if s.Name == foreignName {
			foreignFound = true
		}
	}
	if !found {
		t.Fatalf("el snapshot BDR %s no está en el árbol: %+v", snapName, snaps)
	}
	if !foreignFound {
		t.Fatalf("el snapshot ajeno desapareció: %+v", snaps)
	}

	// Borrado + idempotencia.
	if err := c.DeleteSnapshot(ctx, snap); err != nil {
		t.Fatalf("DeleteSnapshot: %v", err)
	}
	if err := c.DeleteSnapshot(ctx, snap); err != nil {
		t.Fatalf("DeleteSnapshot duplicado: %v", err)
	}

	// Limpieza de huérfanos: el snapshot ajeno sobrevive.
	deleted, pending := c.CleanOrphanBDRCustomSnapshots(ctx, vm.MoRefID, "")
	for _, d := range deleted {
		if d == foreignName {
			t.Fatalf("la limpieza borró el snapshot ajeno %s", d)
		}
		t.Logf("huérfano eliminado: %s", d)
	}
	for _, p := range pending {
		t.Logf("huérfano pendiente (limpiar a mano): %s", p)
	}

	// Limpieza del snapshot ajeno al terminar el test.
	if ref, ferr := object.NewVirtualMachine(c.vim(), vmMoRef(vm.MoRefID)).FindSnapshot(ctx, foreignName); ferr == nil && ref != nil {
		consolidate := true
		task, terr := object.NewVirtualMachine(c.vim(), vmMoRef(vm.MoRefID)).RemoveSnapshot(ctx, foreignName, false, &consolidate)
		if terr != nil {
			t.Logf("limpiar snapshot ajeno: %v", terr)
		} else if werr := task.Wait(ctx); werr != nil {
			t.Logf("limpiar snapshot ajeno task: %v", werr)
		} else {
			t.Log("snapshot ajeno eliminado")
		}
	}
}

func vmMoRef(moref string) types.ManagedObjectReference {
	return types.ManagedObjectReference{Type: "VirtualMachine", Value: moref}
}

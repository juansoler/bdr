// Tests de fase 8 contra el simulador govmomi: habilitación idempotente de
// Change Block Tracking y clasificación de los fallos de CBT (un host que no
// implementa QueryChangedDiskAreas debe degradar a full, no romper el job).
package vmware

import (
	"context"
	"testing"
	"time"

	"github.com/vmware/govmomi/simulator"
)

// simVMWithDisks conecta con el simulador y devuelve el cliente y el moref de
// una VM con discos.
func simVMWithDisks(t *testing.T) (*Client, string) {
	t.Helper()
	u, caPEM := startSim(t, simulator.ESX())
	user, pass := simLogin()
	c, err := NewClient(configFor(u, user, pass, true, caPEM))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(func() {
		cancel()
		_ = c.Close(context.Background())
	})
	inv, err := c.Collect(ctx)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	for _, vm := range inv.VMs {
		if len(vm.Disks) > 0 {
			return c, vm.MoRefID
		}
	}
	t.Fatal("el simulador no tiene VMs con discos")
	return nil, ""
}

func TestEnsureCBTSim(t *testing.T) {
	c, moref := simVMWithDisks(t)
	ctx := context.Background()

	enabled, err := c.ChangeTrackingEnabled(ctx, moref)
	if err != nil {
		t.Fatalf("ChangeTrackingEnabled: %v", err)
	}
	if enabled != nil && *enabled {
		t.Fatal("el simulador ya trae CBT habilitado; el test perdería sentido")
	}
	if err := c.EnsureCBT(ctx, moref); err != nil {
		t.Fatalf("EnsureCBT: %v", err)
	}
	enabled, err = c.ChangeTrackingEnabled(ctx, moref)
	if err != nil {
		t.Fatalf("ChangeTrackingEnabled tras EnsureCBT: %v", err)
	}
	if enabled == nil || !*enabled {
		t.Fatalf("CBT no quedó habilitado: %v", enabled)
	}
	// Idempotente: repetir no debe reconfigurar ni fallar.
	if err := c.EnsureCBT(ctx, moref); err != nil {
		t.Fatalf("EnsureCBT repetido: %v", err)
	}
}

func TestEnsureCBTVMinexistente(t *testing.T) {
	c, _ := simVMWithDisks(t)
	err := c.EnsureCBT(context.Background(), "9999")
	if err == nil {
		t.Fatal("se esperaba error con una VM inexistente")
	}
	if CodeOf(err) != CodeVMNotFound {
		t.Fatalf("código %q; quería %q (%v)", CodeOf(err), CodeVMNotFound, err)
	}
}

// Un host que no soporta QueryChangedDiskAreas (vcsim incluido) debe devolver
// un error E_VMWARE_CBT: el llamante degrada a backup completo y lo declara.
// Un fallo clasificado como conexión abortaría el job (y no es el caso).
func TestQueryChangedAreasClasificacion(t *testing.T) {
	c, moref := simVMWithDisks(t)
	ctx := context.Background()
	inv, err := c.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var disk int32
	for _, vm := range inv.VMs {
		if vm.MoRefID == moref && len(vm.Disks) > 0 {
			disk = vm.Disks[0].DeviceKey
		}
	}
	_, err = c.QueryChangedAreas(ctx, moref, nil, disk, "52 abc/1", 1<<20)
	if err == nil {
		t.Skip("vcsim implementa QueryChangedDiskAreas: no aplica la clasificación")
	}
	if code := CodeOf(err); code != CodeCBT {
		t.Fatalf("código %q; quería %q (degradable a full): %v", code, CodeCBT, err)
	}
}

// Sin change_id de referencia no se consulta al host: error explícito.
func TestQueryChangedAreasSinChangeID(t *testing.T) {
	c, moref := simVMWithDisks(t)
	if _, err := c.QueryChangedAreas(context.Background(), moref, nil, 2000, "", 1<<20); CodeOf(err) != CodeCBT {
		t.Fatalf("código %q; quería %q (%v)", CodeOf(err), CodeCBT, err)
	}
}

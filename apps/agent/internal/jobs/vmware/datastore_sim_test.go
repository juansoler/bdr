// Resolución del datastore destino (fase cross): el asistente envía el valor
// del MoRef tal y como lo serializa el inventario; en ESXi 9 ese valor es un
// UUID sin prefijo "Datastore:". Debe resolver tanto por MoRef (completo o
// valor desnudo) como por nombre.
package vmware

import (
	"context"
	"strings"
	"testing"
)

func TestDatastoreByMoRefAndName(t *testing.T) {
	c, _ := simVMWithDisks(t)
	ctx := context.Background()

	inv, err := c.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Datastores) == 0 {
		t.Skip("el simulador no expone datastores en el inventario")
	}
	ds := inv.Datastores[0]

	// 1. Valor desnudo del MoRef (el caso del asistente cross en ESXi 9).
	// El objeto devuelto DEBE llevar InventoryPath: CreateVMFromManifest
	// compone la ruta vmx con ds.Path() y un objeto por ref sin InventoryPath
	// produce "[] ruta" que hostd rechaza (regresión job cross real).
	got, err := c.datastoreByMoRef(ctx, ds.MoRefID)
	if err != nil {
		t.Fatalf("valor desnudo del MoRef %q: %v", ds.MoRefID, err)
	}
	if !strings.HasPrefix(got.Path("vm/105-vmw.vmx"), "["+ds.Name+"] ") {
		t.Fatalf("Path() del objeto resuelto por MoRef no lleva el nombre del datastore: %q", got.Path("vm/105-vmw.vmx"))
	}
	if got.Path("vm/105-vmw.vmx") != "["+ds.Name+"] vm/105-vmw.vmx" {
		t.Fatalf("ruta vmx mal compuesta: %q", got.Path("vm/105-vmw.vmx"))
	}

	// 2. MoRef completo con tipo ("Datastore:valor").
	full, err := c.datastoreByMoRef(ctx, "Datastore:"+ds.MoRefID)
	if err != nil {
		t.Fatalf("MoRef completo: %v", err)
	}
	if fn, _ := full.ObjectName(ctx); fn != ds.Name {
		t.Fatalf("datastore por MoRef completo: %q ≠ %q", fn, ds.Name)
	}

	// 3. Nombre de inventario (fallback: el input manual del panel).
	got2, err := c.datastoreByMoRef(ctx, ds.Name)
	if err != nil {
		t.Fatalf("por nombre: %v", err)
	}
	if n2, _ := got2.ObjectName(ctx); n2 != ds.Name {
		t.Fatalf("datastore por nombre: %q ≠ %q", n2, ds.Name)
	}

	// 4. Inexistente → error clasificado.
	if _, err := c.datastoreByMoRef(ctx, "no-existe-1234"); CodeOf(err) != CodeDatastore {
		t.Fatalf("código %q; quería %q (%v)", CodeOf(err), CodeDatastore, err)
	}
}

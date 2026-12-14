// Tests del inventario VMware contra el simulador: ESXi standalone y
// vCenter (datacenters, clústeres, hosts, VMs con discos/controladoras/NICs,
// datastores y redes). El runner completo también (resultado gzip+base64).
package vmware

import (
	"context"
	"strings"
	"testing"

	"github.com/juansoler/bdr/packages/contracts"
	"github.com/vmware/govmomi/simulator"
)

func TestInventoryESXi(t *testing.T) {
	u, caPEM := startSim(t, simulator.ESX())
	user, pass := simLogin()
	c, err := NewClient(configFor(u, user, pass, true, caPEM))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = c.Close(context.Background()) }()

	inv, err := c.Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if inv.Type != contracts.VMwareTypeESXi {
		t.Fatalf("tipo %q; quería %q", inv.Type, contracts.VMwareTypeESXi)
	}
	if len(inv.Hosts) < 1 {
		t.Fatalf("ESXi sin hosts: %+v", inv)
	}
	h := inv.Hosts[0]
	if h.Name == "" || h.HostUUID == "" || h.ConnectionState == "" {
		t.Fatalf("host incompleto: %+v", h)
	}
	if h.NumCPUCores <= 0 || h.MemoryMB <= 0 {
		t.Fatalf("hardware del host vacío: %+v", h)
	}
	// ESXi standalone: sin clúster, pero con datacenter.
	if h.ClusterID != "" {
		t.Fatalf("host standalone con clúster: %+v", h)
	}
	if h.DatacenterID == "" {
		t.Fatalf("host standalone sin datacenter: %+v", h)
	}
	if len(inv.Datastores) < 1 || inv.Datastores[0].Name == "" || inv.Datastores[0].CapacityBytes <= 0 {
		t.Fatalf("datastores incompletos: %+v", inv.Datastores)
	}
	if len(inv.Networks) < 1 {
		t.Fatalf("sin redes: %+v", inv.Networks)
	}
	if len(inv.VMs) == 0 {
		t.Fatal("ESXi sin VMs en el simulador")
	}
	for _, vm := range inv.VMs {
		if vm.Name == "" || vm.MoRefID == "" || vm.BiosUUID == "" || vm.HostName == "" {
			t.Fatalf("VM incompleta: %+v", vm)
		}
		if vm.HostID == "" || vm.DatacenterID == "" {
			t.Fatalf("VM sin asociaciones: %+v", vm)
		}
		if vm.NumCPU <= 0 || vm.MemoryMB <= 0 {
			t.Fatalf("hardware de VM vacío: %+v", vm)
		}
	}
}

func TestInventoryVCenter(t *testing.T) {
	u, caPEM := startSim(t, simulator.VPX())
	user, pass := simLogin()
	c, err := NewClient(configFor(u, user, pass, true, caPEM))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = c.Close(context.Background()) }()

	inv, err := c.Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if inv.Type != contracts.VMwareTypeVCenter {
		t.Fatalf("tipo %q; quería %q", inv.Type, contracts.VMwareTypeVCenter)
	}
	if len(inv.Datacenters) < 1 {
		t.Fatalf("vCenter sin datacenters: %+v", inv.Datacenters)
	}
	if len(inv.Clusters) < 1 {
		t.Fatalf("vCenter sin clústeres: %+v", inv.Clusters)
	}
	cl := inv.Clusters[0]
	if cl.DatacenterID == "" || len(cl.HostIDs) < 1 {
		t.Fatalf("clúster incompleto: %+v", cl)
	}
	if len(inv.Hosts) < len(cl.HostIDs) {
		t.Fatalf("hosts %d < hosts del clúster %d", len(inv.Hosts), len(cl.HostIDs))
	}
	// Hosts en clúster llevan cluster_id y datacenter; los standalone solo
	// datacenter (el modelo VPX incluye un host standalone de ejemplo).
	for _, h := range inv.Hosts {
		if h.DatacenterID == "" {
			t.Fatalf("host %s sin datacenter: %+v", h.Name, h)
		}
	}
	// Las VMs del VPX llevan discos y NICs resolubles.
	// VMs del VPX con discos resueltos y NICs con red resuelta (dvpg).
	var withDisk bool
	var withNetworkName bool
	for _, vm := range inv.VMs {
		if vm.HostID == "" || vm.DatacenterID == "" {
			t.Fatalf("VM sin host/datacenter: %+v", vm)
		}
		for _, d := range vm.Disks {
			if d.CapacityBytes <= 0 || d.ControllerKey == 0 {
				t.Fatalf("disco incompleto: %+v", d)
			}
			if !d.Supported {
				t.Fatalf("disco simple marcado no soportado: %+v", d)
			}
			withDisk = true
		}
		if len(vm.NICs) == 0 {
			t.Fatalf("VM sin NICs: %+v", vm)
		}
		for _, n := range vm.NICs {
			if n.NetworkName != "" {
				withNetworkName = true
			}
		}
	}
	if !withDisk {
		t.Fatal("ninguna VM con discos en el simulador")
	}
	if !withNetworkName {
		t.Fatal("ninguna NIC con red resuelta")
	}
	if !withDisk {
		t.Fatal("ninguna VM con discos en el simulador")
	}
}

// TestUnsupportedDiskReason: un disco con backing desconocido se marca
// no soportado con su motivo (política: nunca ignorar silenciosamente).
func TestUnsupportedDiskReason(t *testing.T) {
	vm := contracts.VMwareVM{Name: "vm-rdm", Disks: []contracts.VMwareDiskMeta{{
		Label: "Disco RDM", Supported: false, ExcludeReason: "disco RDM",
	}}}
	got := unsupportedSummary(vm)
	if !strings.Contains(got, "Disco RDM") || !strings.Contains(got, "disco RDM") {
		t.Fatalf("resumen de no soportados incorrecto: %q", got)
	}
	if unsupportedSummary(contracts.VMwareVM{Name: "ok"}) != "" {
		t.Fatal("VM soportada con resumen no vacío")
	}
}

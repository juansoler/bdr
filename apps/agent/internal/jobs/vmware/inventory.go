// Orquestador del inventario VMware (PropertyCollector): datacenters,
// clústeres, hosts, VMs, datastores y redes de ESXi standalone y vCenter.
package vmware

import (
	"context"
	"sort"
	"time"

	"github.com/juansoler/bdr/packages/contracts"
	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/view"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
)

// propertyCollector envuelve el PropertyCollector por defecto.
type propertyCollector struct {
	pc *property.Collector
}

// retrieve recupera las propiedades pedidas de una lista de MoRefs. Con
// refs vacío devuelve nil (el PropertyCollector rechazaría la lista vacía).
func (p *propertyCollector) retrieve(ctx context.Context, refs []types.ManagedObjectReference,
	props []string, dst any) error {

	if len(refs) == 0 {
		return nil
	}
	return p.pc.Retrieve(ctx, refs, props, dst)
}

// collectRefs obtiene los MoRefs de todos los objetos de los tipos pedidos
// desde la raíz del inventario (o de una carpeta concreta).
func collectRefs(ctx context.Context, gc *govmomi.Client, kinds []string) ([]types.ManagedObjectReference, error) {
	v, err := view.NewManager(gc.Client).CreateContainerView(ctx,
		gc.Client.ServiceContent.RootFolder, kinds, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = v.Destroy(ctx) }()
	return v.Find(ctx, kinds, nil)
}

// Collect inventario completo de la instancia conectada.
func (c *Client) Collect(ctx context.Context) (*contracts.VMwareInventory, error) {
	if err := c.Connect(ctx); err != nil {
		return nil, err
	}
	pc := &propertyCollector{pc: property.DefaultCollector(c.vim())}
	vimc := c.vim()

	inv := &contracts.VMwareInventory{
		CollectedAt: time.Now().UTC(),
	}
	about := vimc.ServiceContent.About
	inv.ProductName = about.Name
	inv.Version = about.Version + " build " + about.Build
	if c.gc.IsVC() {
		inv.Type = contracts.VMwareTypeVCenter
	} else {
		inv.Type = contracts.VMwareTypeESXi
	}

	// --- Datastores y redes primero: sus nombres etiquetan discos/NICs. ---
	dsRefs, err := collectRefs(ctx, c.gc, []string{"Datastore"})
	if err != nil {
		return nil, Wrap(err, CodeInventory, "no se pudo recorrer el inventario (datastores)")
	}
	var dss []mo.Datastore
	if err := pc.retrieve(ctx, dsRefs, []string{"name", "summary", "host"}, &dss); err != nil {
		return nil, Wrap(err, CodeInventory, "no se pudieron recuperar los datastores")
	}
	dsNames := map[string]string{}
	for i := range dss {
		ds := &dss[i]
		dsNames[ds.Self.Value] = ds.Name
		d := contracts.VMwareDatastore{
			MoRefID:       ds.Self.Value,
			Name:          ds.Name,
			Type:          ds.Summary.Type,
			CapacityBytes: ds.Summary.Capacity,
			FreeBytes:     ds.Summary.FreeSpace,
			Accessible:    ds.Summary.Accessible,
		}
		for _, h := range ds.Host {
			d.HostIDs = append(d.HostIDs, h.Key.Value)
		}
		inv.Datastores = append(inv.Datastores, d)
	}

	netRefs, err := collectRefs(ctx, c.gc, []string{"Network", "DistributedVirtualPortgroup"})
	if err != nil {
		return nil, Wrap(err, CodeInventory, "no se pudo recorrer el inventario (redes)")
	}
	var nets []mo.Network
	if err := pc.retrieve(ctx, netRefs, []string{"name"}, &nets); err != nil {
		return nil, Wrap(err, CodeInventory, "no se pudieron recuperar las redes estándar")
	}
	netNames := map[string]string{}
	for i := range nets {
		n := &nets[i]
		netNames[n.Self.Value] = n.Name
		t := "standard"
		if n.Self.Type == "OpaqueNetwork" {
			t = "opaque"
		}
		inv.Networks = append(inv.Networks, contracts.VMwareNetwork{
			MoRefID: n.Self.Value, Name: n.Name, Type: t,
		})
	}
	// Portgroups distribuidos: nombre + switch asociado; indexa también
	// portgroupKey+switchUuid → nombre para NICs con backing DVPort. El UUID
	// del switch es el que usa el backing de la NIC (no el MoRef), y se
	// sigue desde el MoRef del dvpg (el tipo varía entre vCenter real
	// "VmwareDistributedVirtualSwitch" y el simulador "dvs").
	var dvpgRefs []types.ManagedObjectReference
	for _, ref := range netRefs {
		if ref.Type == "DistributedVirtualPortgroup" {
			dvpgRefs = append(dvpgRefs, ref)
		}
	}
	var dvpgs []mo.DistributedVirtualPortgroup
	if len(dvpgRefs) > 0 {
		if err := pc.retrieve(ctx, dvpgRefs, []string{"name", "config"}, &dvpgs); err != nil {
			return nil, Wrap(err, CodeInventory, "no se pudieron recuperar los portgroups distribuidos")
		}
	}
	switchUUID := map[string]string{}
	var dvsRefs []types.ManagedObjectReference
	seenDVS := map[string]bool{}
	for i := range dvpgs {
		if sw := dvpgs[i].Config.DistributedVirtualSwitch; sw != nil && !seenDVS[sw.Value] {
			seenDVS[sw.Value] = true
			dvsRefs = append(dvsRefs, *sw)
		}
	}
	if len(dvsRefs) > 0 {
		var dvss []mo.DistributedVirtualSwitch
		// El UUID del switch es propiedad de primer nivel ("uuid").
		if err := pc.retrieve(ctx, dvsRefs, []string{"uuid"}, &dvss); err != nil {
			return nil, Wrap(err, CodeInventory, "no se pudieron recuperar los dvswitches")
		}
		for i := range dvss {
			switchUUID[dvss[i].Self.Value] = dvss[i].Uuid
		}
	}
	for i := range dvpgs {
		pg := &dvpgs[i]
		n := contracts.VMwareNetwork{
			MoRefID: pg.Self.Value, Name: pg.Name, Type: "distributed",
		}
		if sw := pg.Config.DistributedVirtualSwitch; sw != nil {
			n.SwitchID = sw.Value
		}
		netNames[pg.Self.Value] = pg.Name
		if n.SwitchID != "" {
			if uuid := switchUUID[n.SwitchID]; uuid != "" {
				netNames[pg.Config.Key+"\x00"+uuid] = pg.Name
			}
		}
		inv.Networks = append(inv.Networks, n)
	}
	sort.Slice(inv.Networks, func(i, j int) bool {
		if inv.Networks[i].Type != inv.Networks[j].Type {
			return inv.Networks[i].Type < inv.Networks[j].Type
		}
		return inv.Networks[i].Name < inv.Networks[j].Name
	})

	// --- Datacenters (vCenter) o implícito en ESXi standalone. ---
	dcRefs, err := collectRefs(ctx, c.gc, []string{"Datacenter"})
	if err != nil {
		return nil, Wrap(err, CodeInventory, "no se pudo recorrer el inventario (datacenters)")
	}
	var dcs []mo.Datacenter
	if err := pc.retrieve(ctx, dcRefs, []string{"name"}, &dcs); err != nil {
		return nil, Wrap(err, CodeInventory, "no se pudieron recuperar los datacenters")
	}
	dcNames := map[string]string{}
	for i := range dcs {
		dc := &dcs[i]
		dcNames[dc.Self.Value] = dc.Name
		inv.Datacenters = append(inv.Datacenters, contracts.VMwareDatacenter{
			MoRefID: dc.Self.Value, Name: dc.Name,
		})
	}

	// --- Clústeres: hosts y HA/DRS (configuraciónEx). ---
	clusterRefs, err := collectRefs(ctx, c.gc, []string{"ClusterComputeResource"})
	if err != nil {
		return nil, Wrap(err, CodeInventory, "no se pudo recorrer el inventario (clústeres)")
	}
	var clusters []mo.ClusterComputeResource
	if err := pc.retrieve(ctx, clusterRefs, []string{"name", "host", "parent", "configurationEx"}, &clusters); err != nil {
		return nil, Wrap(err, CodeInventory, "no se pudieron recuperar los clústeres")
	}
	clusterOfHost := map[string]string{}
	hostDC := map[string]string{}
	for i := range clusters {
		cl := &clusters[i]
		cm := contracts.VMwareCluster{
			MoRefID: cl.Self.Value,
			Name:    cl.Name,
		}
		if cl.Parent != nil {
			cm.DatacenterID = cl.Parent.Value
			// Hereda el datacenter para sus hosts.
			for _, h := range cl.Host {
				clusterOfHost[h.Value] = cl.Self.Value
				hostDC[h.Value] = cl.Parent.Value
			}
		}
		for _, h := range cl.Host {
			cm.HostIDs = append(cm.HostIDs, h.Value)
		}
		if cfgEx, ok := cl.ConfigurationEx.(*types.ClusterConfigInfoEx); ok {
			cm.HAEnabled = cfgEx.DasConfig.Enabled != nil && *cfgEx.DasConfig.Enabled
			cm.DRSEnabled = cfgEx.DrsConfig.Enabled != nil && *cfgEx.DrsConfig.Enabled
		}
		inv.Clusters = append(inv.Clusters, cm)
	}

	// --- Hosts: standalone (ComputeResource padre no clúster) y de clúster. ---
	hostRefs, err := collectRefs(ctx, c.gc, []string{"HostSystem"})
	if err != nil {
		return nil, Wrap(err, CodeInventory, "no se pudo recorrer el inventario (hosts)")
	}
	var hosts []mo.HostSystem
	// Top-level: evita InvalidProperty en subárboles opcionales.
	if err := pc.retrieve(ctx, hostRefs,
		[]string{"name", "parent", "runtime", "hardware", "config"},
		&hosts); err != nil {
		return nil, Wrap(err, CodeInventory, "no se pudieron recuperar los hosts")
	}
	hostNames := map[string]string{}
	for i := range hosts {
		h := &hosts[i]
		hostNames[h.Self.Value] = h.Name
		hm := contracts.VMwareHost{
			MoRefID:         h.Self.Value,
			Name:            h.Name,
			ConnectionState: string(h.Runtime.ConnectionState),
			PowerState:      string(h.Runtime.PowerState),
			InMaintenance:   h.Runtime.InMaintenanceMode,
			NumCPUCores:     int(h.Hardware.CpuInfo.NumCpuCores),
			CPUMhz:          int64(h.Hardware.CpuInfo.Hz),
			MemoryMB:        h.Hardware.MemorySize >> 20,
			Vendor:          h.Hardware.SystemInfo.Vendor,
			Model:           h.Hardware.SystemInfo.Model,
			HostUUID:        h.Hardware.SystemInfo.Uuid,
		}
		if h.Config.Product.Version != "" {
			hm.Version = h.Config.Product.Version
			hm.Build = h.Config.Product.Build
		}
		if h.Parent != nil && h.Parent.Type == "ClusterComputeResource" {
			hm.ClusterID = h.Parent.Value
		}
		inv.Hosts = append(inv.Hosts, hm)
	}

	// --- Datacenter de cada host (antes de las VMs): hosts en clúster heredan
	// del clúster; hosts standalone derivan del ComputeResource padre ( cuyo
	// padre es el Datacenter). ---
	crRefs, err := collectRefs(ctx, c.gc, []string{"ComputeResource"})
	if err != nil {
		return nil, Wrap(err, CodeInventory, "no se pudo recorrer el inventario (compute resources)")
	}
	var crs []mo.ComputeResource
	if err := pc.retrieve(ctx, crRefs, []string{"parent"}, &crs); err != nil {
		return nil, Wrap(err, CodeInventory, "no se pudieron recuperar los compute resources")
	}
	dcOfCR := map[string]string{}
	for i := range crs {
		if crs[i].Parent != nil {
			dcOfCR[crs[i].Self.Value] = crs[i].Parent.Value
		}
	}
	for i := range hosts {
		h := &hosts[i]
		if h.Parent == nil {
			continue
		}
		switch h.Parent.Type {
		case "ClusterComputeResource":
			if dc := hostDC[h.Self.Value]; dc != "" {
				hostDC[h.Self.Value] = dc
			}
		case "ComputeResource":
			hostDC[h.Self.Value] = dcOfCR[h.Parent.Value]
		}
	}
	// El datacenter del host también alimenta su ficha.
	for i := range inv.Hosts {
		if inv.Hosts[i].DatacenterID == "" {
			if dc := hostDC[inv.Hosts[i].MoRefID]; dc != "" {
				inv.Hosts[i].DatacenterID = dc
			}
		}
	}

	// --- VMs. ---
	vmRefs, err := collectRefs(ctx, c.gc, []string{"VirtualMachine"})
	if err != nil {
		return nil, Wrap(err, CodeInventory, "no se pudo recorrer el inventario (VMs)")
	}
	vms, err := collectVMs(ctx, pc, vmRefs, hostNames, clusterOfHost, hostDC, dsNames, netNames)
	if err != nil {
		return nil, err
	}
	inv.VMs = vms

	sort.Slice(inv.Datacenters, func(i, j int) bool { return inv.Datacenters[i].Name < inv.Datacenters[j].Name })
	sort.Slice(inv.Clusters, func(i, j int) bool { return inv.Clusters[i].Name < inv.Clusters[j].Name })
	sort.Slice(inv.Hosts, func(i, j int) bool { return inv.Hosts[i].Name < inv.Hosts[j].Name })
	sort.Slice(inv.VMs, func(i, j int) bool { return inv.VMs[i].Name < inv.VMs[j].Name })
	sort.Slice(inv.Datastores, func(i, j int) bool { return inv.Datastores[i].Name < inv.Datastores[j].Name })
	return inv, nil
}

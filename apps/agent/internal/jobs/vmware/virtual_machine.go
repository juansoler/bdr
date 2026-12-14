// Colector de máquinas virtuales vía PropertyCollector: identidad estable
// (MoRef + UUID), hardware, firmware, CBT, discos, controladoras, NICs y
// snapshots existentes (informativos: BDR nunca altera cadenas ajenas).
package vmware

import (
	"context"
	"fmt"
	"strings"

	"github.com/juansoler/bdr/packages/contracts"
	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
)

// collectVMs recupera las VMs de los refs dados y las convierte a la vista
// del inventario. hostName: MoRef→nombre de host; clusterOf: host→cluster;
// dcOf: host→datacenter; dsNames: MoRef datastore→nombre;
// netNames: MoRef/pgkey+switchuuid→nombre de red.
func collectVMs(ctx context.Context, pc *propertyCollector, refs []types.ManagedObjectReference,
	hostName, clusterOf, dcOf map[string]string, dsNames, netNames map[string]string) ([]contracts.VMwareVM, error) {

	if len(refs) == 0 {
		return nil, nil
	}
	var objs []mo.VirtualMachine
	// Propiedades de primer nivel: las rutas profundas (config.x.y) fallan
	// con InvalidProperty en objetos donde el subárbol es opcional.
	props := []string{"name", "config", "runtime", "guest", "snapshot"}
	if err := pc.retrieve(ctx, refs, props, &objs); err != nil {
		return nil, Wrap(err, CodeInventory, "no se pudo recuperar la lista de VMs")
	}
	out := make([]contracts.VMwareVM, 0, len(objs))
	for i := range objs {
		vm := &objs[i]
		m := contracts.VMwareVM{
			MoRefID: vm.Self.Value,
			Name:    vm.Self.Value,
		}
		if vm.Config != nil {
			m.InstanceUUID = vm.Config.InstanceUuid
			m.BiosUUID = vm.Config.Uuid
			m.Name = vm.Config.Name
			m.NumCPU = int(vm.Config.Hardware.NumCPU)
			m.MemoryMB = int64(vm.Config.Hardware.MemoryMB)
			m.Firmware = string(vm.Config.Firmware)
			m.HardwareVersion = vm.Config.Version
			m.Template = vm.Config.Template
			if vm.Config.BootOptions != nil && vm.Config.BootOptions.EfiSecureBootEnabled != nil {
				m.SecureBoot = *vm.Config.BootOptions.EfiSecureBootEnabled
			}
			if vm.Config.ChangeTrackingEnabled != nil {
				v := *vm.Config.ChangeTrackingEnabled
				m.CBTEnabled = &v
			}
			// Cifrado: la VM tiene material criptográfico asignado (config.keyId).
			if vm.Config.KeyId != nil && vm.Config.KeyId.KeyId != "" {
				m.Encrypted = true
			}
			m.Controllers, m.Disks = parseDisksAndControllers(vm.Config.Hardware.Device, dsNames)
			m.NICs = parseNICs(vm.Config.Hardware.Device, netNames)
			// vTPM: dispositivo VirtualTPM presente (recuperación limitada).
			for _, dev := range vm.Config.Hardware.Device {
				if _, ok := dev.(*types.VirtualTPM); ok {
					m.TPM = true
					break
				}
			}
		}
		if vm.Runtime.Host != nil {
			m.HostID = vm.Runtime.Host.Value
			m.HostName = hostName[vm.Runtime.Host.Value]
			m.ClusterID = clusterOf[vm.Runtime.Host.Value]
			m.DatacenterID = dcOf[vm.Runtime.Host.Value]
		}
		m.PowerState = string(vm.Runtime.PowerState)
		if vm.Guest != nil {
			m.GuestFullName = vm.Guest.GuestFullName
			m.GuestState = vm.Guest.GuestState
			m.ToolsStatus = string(vm.Guest.ToolsStatus)
			m.ToolsRunning = vm.Guest.ToolsRunningStatus
			m.ToolsVersion = vm.Guest.ToolsVersionStatus2
			switch vm.Guest.GuestFamily {
			case string(types.VirtualMachineGuestOsFamilyWindowsGuest):
				m.GuestFamily = "windowsGuest"
			case string(types.VirtualMachineGuestOsFamilyLinuxGuest):
				m.GuestFamily = "linuxGuest"
			default:
				m.GuestFamily = "otherGuest"
			}
		}
		m.Snapshots = parseSnapshotTree(vm.Snapshot)
		out = append(out, m)
	}
	return out, nil
}

// parseSnapshotTree aplana el árbol de snapshots existentes de la VM.
func parseSnapshotTree(info *types.VirtualMachineSnapshotInfo) []contracts.VMwareSnapshotInfo {
	if info == nil {
		return nil
	}
	var out []contracts.VMwareSnapshotInfo
	var walk func(nodes []types.VirtualMachineSnapshotTree)
	walk = func(nodes []types.VirtualMachineSnapshotTree) {
		for i := range nodes {
			n := nodes[i]
			out = append(out, contracts.VMwareSnapshotInfo{
				MoRefID:    n.Snapshot.Value,
				Name:       n.Name,
				CreatedAt:  n.CreateTime,
				ChildCount: len(n.ChildSnapshotList),
			})
			walk(n.ChildSnapshotList)
		}
	}
	walk(info.RootSnapshotList)
	return out
}

// GetVM recupera la ficha completa de UNA VM (para backup/restore) con el
// mismo vocabulario que el inventario: identidad, power state, hardware,
// discos (con datastores resueltos), controladoras y NICs.
func (c *Client) GetVM(ctx context.Context, moref string) (*contracts.VMwareVM, error) {
	if err := c.Connect(ctx); err != nil {
		return nil, err
	}
	pc := &propertyCollector{pc: property.DefaultCollector(c.vim())}
	ref := types.ManagedObjectReference{Type: "VirtualMachine", Value: moref}
	var vms []mo.VirtualMachine
	if err := pc.retrieve(ctx, []types.ManagedObjectReference{ref},
		[]string{"name", "config", "runtime", "guest", "snapshot"}, &vms); err != nil {
		return nil, Classify(err, c.URL)
	}
	if len(vms) != 1 {
		return nil, Errorf(CodeVMNotFound, "la VM %s no existe en %s", moref, SanitizeURL(c.URL))
	}
	vm := &vms[0]

	// Nombres de datastores referenciados por los discos.
	dsNames := map[string]string{}
	if vm.Config != nil {
		var dsRefs []types.ManagedObjectReference
		for _, dev := range vm.Config.Hardware.Device {
			disk, ok := dev.(*types.VirtualDisk)
			if !ok {
				continue
			}
			if ds := backingDatastoreID(disk.Backing); ds != "" {
				dsRefs = append(dsRefs, types.ManagedObjectReference{
					Type: "Datastore", Value: ds,
				})
			}
		}
		var dss []mo.Datastore
		if err := pc.retrieve(ctx, dsRefs, []string{"name"}, &dss); err == nil {
			for i := range dss {
				dsNames[dss[i].Self.Value] = dss[i].Name
			}
		}
	}
	// Nombre del host de la VM.
	hostNames := map[string]string{}
	hostDC := map[string]string{}
	if vm.Runtime.Host != nil {
		var hosts []mo.HostSystem
		if err := pc.retrieve(ctx, []types.ManagedObjectReference{*vm.Runtime.Host},
			[]string{"name", "parent"}, &hosts); err == nil && len(hosts) == 1 {
			hostNames[hosts[0].Self.Value] = hosts[0].Name
			if hosts[0].Parent != nil && hosts[0].Parent.Type == "ClusterComputeResource" {
				// Datacenter vía el clúster padre.
				var cls []mo.ClusterComputeResource
				if err := pc.retrieve(ctx, []types.ManagedObjectReference{*hosts[0].Parent},
					[]string{"parent"}, &cls); err == nil && len(cls) == 1 && cls[0].Parent != nil {
					hostDC[hosts[0].Self.Value] = cls[0].Parent.Value
				}
			} else if hosts[0].Parent != nil {
				// Standalone: CR padre → Datacenter.
				var crs []mo.ComputeResource
				if err := pc.retrieve(ctx, []types.ManagedObjectReference{*hosts[0].Parent},
					[]string{"parent"}, &crs); err == nil && len(crs) == 1 && crs[0].Parent != nil {
					hostDC[hosts[0].Self.Value] = crs[0].Parent.Value
				}
			}
		}
	}
	out, err := collectVMs(ctx, pc, []types.ManagedObjectReference{ref},
		hostNames, map[string]string{}, hostDC, dsNames, map[string]string{})
	if err != nil {
		return nil, err
	}
	if len(out) != 1 {
		return nil, Errorf(CodeVMNotFound, "la VM %s no se pudo reconstruir", moref)
	}
	return &out[0], nil
}

// unsupportedSummary resume los discos no respaldables de una VM.
func unsupportedSummary(vm contracts.VMwareVM) string {
	var bad []string
	for _, d := range vm.Disks {
		if !d.Supported {
			bad = append(bad, fmt.Sprintf("%s (%s)", d.Label, d.ExcludeReason))
		}
	}
	if len(bad) == 0 {
		return ""
	}
	return "discos no respaldables: " + strings.Join(bad, "; ")
}

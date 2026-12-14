// Colector de máquinas virtuales vía PropertyCollector: identidad estable
// (MoRef + UUID), hardware, firmware, CBT, discos, controladoras, NICs y
// snapshots existentes (informativos: BDR nunca altera cadenas ajenas).
package vmware

import (
	"context"
	"fmt"
	"strings"

	"github.com/juansoler/bdr/packages/contracts"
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

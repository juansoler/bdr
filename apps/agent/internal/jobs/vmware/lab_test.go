// Tests de laboratorio contra ESXi/vCenter REAL (Fase 0/PoC, opt-in).
//
// NO se ejecutan en CI: se activan solo con las variables de entorno
//   BDR_VMWARE_LAB_URL   p. ej. https://192.168.1.136/sdk
//   BDR_VMWARE_LAB_USER  p. ej. root
//   BDR_VMWARE_LAB_PASS  contraseña del laboratorio
//   BDR_VMWARE_LAB_INSECURE=1  → desactiva la verificación TLS (si no, se
//                                fija la huella del certificado del host)
//   BDR_VMWARE_LAB_VM    moref o nombre de la VM a usar (opcional)
//   BDR_VMWARE_LAB_CREATE_VM=1 → permite crear la VM de prueba bdr-poc
//
// Las credenciales NUNCA van en el repositorio. Inventario y export son de
// SOLO LECTURA; la creación de VM es opt-in y queda APAGADA.
package vmware

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/juansoler/bdr/packages/contracts"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/license"
	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"
)

// labEnv lee el entorno del laboratorio; skip si falta.
func labEnv(t *testing.T) Config {
	t.Helper()
	url := strings.TrimSpace(os.Getenv("BDR_VMWARE_LAB_URL"))
	user := strings.TrimSpace(os.Getenv("BDR_VMWARE_LAB_USER"))
	pass := os.Getenv("BDR_VMWARE_LAB_PASS")
	if url == "" || user == "" || pass == "" {
		t.Skip("laboratorio no configurado (BDR_VMWARE_LAB_URL/USER/PASS)")
	}
	if !strings.Contains(url, "/sdk") {
		url = strings.TrimRight(url, "/") + "/sdk"
	}
	cfg := Config{
		URL: url, Username: user, Password: pass,
		Timeout: 5 * time.Minute,
	}
	if os.Getenv("BDR_VMWARE_LAB_INSECURE") == "1" {
		cfg.VerifyTLS = false
		return cfg
	}
	cfg.VerifyTLS = true
	cfg.Thumbprint = labThumbprint(t, url)
	return cfg
}

// labThumbprint extrae el certificado del endpoint y devuelve su huella
// SHA-1 (formato govmomi) para el pinning TLS: los ESXi standalone emiten
// el certificado al FQDN sin IP SANs, así que por IP solo cabe verificar
// por huella (o desactivar la verificación, que evitamos).
func labThumbprint(t *testing.T, url string) string {
	t.Helper()
	cert := labCert(t, url)
	return soap.ThumbprintSHA1(cert)
}

func labCert(t *testing.T, url string) *x509.Certificate {
	t.Helper()
	host := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSuffix(url, "/"), "https://"), "http://")
	if i := strings.Index(host, "/"); i >= 0 {
		host = host[:i]
	}
	if !strings.Contains(host, ":") {
		host += ":443"
	}
	conn, err := tls.Dial("tcp", host, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("TLS dial para extraer el certificado de %s: %v", host, err)
	}
	chain := conn.ConnectionState().PeerCertificates
	conn.Close()
	if len(chain) == 0 {
		t.Fatal("sin certificados en el handshake del laboratorio")
	}
	return chain[0]
}

func newLabClient(t *testing.T) *Client {
	t.Helper()
	cfg := labEnv(t)
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

// TestLabConnection: conexión, TLS y ficha del producto.
func TestLabConnection(t *testing.T) {
	c := newLabClient(t)
	cfg := labEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	info, err := c.TestConnection(ctx)
	if err != nil {
		t.Fatalf("TestConnection: %v", err)
	}
	t.Logf("TIPO=%s NOMBRE=%q VERSION=%s API=%s UUID=%s TLS-verify=%v pin=%v",
		info.Type, info.Name, info.Version, info.APIVersion, info.InstanceUUID,
		cfg.VerifyTLS, cfg.Thumbprint != "")
	if info.Type != contracts.VMwareTypeESXi && info.Type != contracts.VMwareTypeVCenter {
		t.Fatalf("tipo inesperado: %s", info.Type)
	}
	if info.Type == contracts.VMwareTypeESXi {
		labLogLicense(t, c, ctx)
	}
	// Reloj del host: un reloj adelantado expira la evaluación y bloquea
	// las escrituras por API (NotAuthenticated con privilegeId).
	if st, err := methods.GetCurrentTime(ctx, c.vim()); err == nil {
		t.Logf("RELOJ HOST: %s | local: %s | delta: %v", st.Format(time.RFC3339),
			time.Now().Format(time.RFC3339), st.Sub(time.Now()).Round(time.Second))
	}
}

// labLogLicense lee el estado de la licencia (solo lectura): el ESXi
// gratuito restringe la API y explica fallos de escritura con
// NotAuthenticated + privilegeId.
func labLogLicense(t *testing.T, c *Client, ctx context.Context) {
	t.Helper()
	m := license.NewManager(c.vim())
	infos, err := m.List(ctx)
	if err != nil {
		t.Logf("licencia: no accesible (%v)", err)
		return
	}
	for _, li := range infos {
		t.Logf("licencia %q edition=%s total=%d usada=%d", li.Name, li.EditionKey, li.Total, li.Used)
	}
}

// TestLabInventory: inventario completo con identificadores estables.
func TestLabInventory(t *testing.T) {
	c := newLabClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	inv, err := c.Collect(ctx)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	t.Logf("INVENTARIO %s %s: %d dcs, %d clusters, %d hosts, %d vms, %d datastores, %d redes",
		inv.Type, inv.Version, len(inv.Datacenters), len(inv.Clusters), len(inv.Hosts),
		len(inv.VMs), len(inv.Datastores), len(inv.Networks))
	for i := range inv.Datastores {
		d := &inv.Datastores[i]
		t.Logf("  datastore %s type=%s libre=%d/%d accesible=%v", d.Name, d.Type, d.FreeBytes, d.CapacityBytes, d.Accessible)
	}
	for i := range inv.VMs {
		vm := &inv.VMs[i]
		cbt := ""
		if vm.CBTEnabled != nil {
			cbt = fmt.Sprint(*vm.CBTEnabled)
		} else {
			cbt = "desconocido"
		}
		t.Logf("  VM %s moref=%s uuid=%s power=%s fw=%s hw=%s cpu=%d ram=%dMB ctk=%s discos=%d snaps=%d",
			vm.Name, vm.MoRefID, shortUUID(vm.InstanceUUID), vm.PowerState, vm.Firmware,
			vm.HardwareVersion, vm.NumCPU, vm.MemoryMB, cbt, len(vm.Disks), len(vm.Snapshots))
		for _, d := range vm.Disks {
			t.Logf("    disco key=%d unit=%d cap=%d file=%s thin=%v mode=%s rdm=%v soportado=%v %s",
				d.DeviceKey, d.UnitNumber, d.CapacityBytes, d.FileName, d.Thin, d.DiskMode, d.IsRDM,
				d.Supported, d.ExcludeReason)
		}
	}
	for i := range inv.Networks {
		t.Logf("  red %s (%s)", inv.Networks[i].Name, inv.Networks[i].Type)
	}
}

func shortUUID(s string) string {
	if len(s) > 13 {
		return s[:13] + "…"
	}
	return s
}

// TestLabExportProbe LA PREGUNTA CLAVE DE LA FASE 0: ¿qué sirve el NFC al
// exportar el disco de una VM apagada, raw o streamOptimized? Solo lectura:
// abre el lease, sondea el formato, drena el stream y cierra.
func TestLabExportProbe(t *testing.T) {
	c := newLabClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	vm := labSelectVM(t, c, ctx, true /*poweredOff*/)
	if len(vm.Disks) == 0 {
		t.Skipf("la VM %s no tiene discos", vm.Name)
	}

	e, err := c.ExportVM(ctx, vm.MoRefID)
	if err != nil {
		t.Fatalf("ExportVM (¿licencia restringida?): %v", err)
	}
	t.Logf("lease NFC ready: %d device urls", len(e.Devices))
	for i := range e.Devices {
		t.Logf("  device key=%q target=%q thumb=%q",
			e.Devices[i].Key, e.Devices[i].TargetId, e.Devices[i].SslThumbprint)
	}

	for _, d := range vm.Disks {
		if !d.Supported {
			t.Logf("  disco %d no respaldado: %s", d.DeviceKey, d.ExcludeReason)
			continue
		}
		dev := e.DeviceForDisk(d, vm.Disks)
		if dev == nil {
			t.Errorf("el lease no incluye el disco %d (%s): %d urls", d.DeviceKey, d.Label, len(e.Devices))
			continue
		}
		r, streamSize, err := e.Open(ctx, dev)
		if err != nil {
			t.Errorf("abrir disco %d: %v", d.DeviceKey, err)
			continue
		}
		// Sondea los primeros bytes para clasificar el formato REAL que
		// sirve ESXi (la respuesta define la ruta del backup).
		head := make([]byte, 512)
		n, _ := ioReadFull(r, head)
		formato := "raw"
		if n >= 4 {
			if magic := uint32(head[0]) | uint32(head[1])<<8 | uint32(head[2])<<16 | uint32(head[3])<<24; magic == streamOptimizedMagic {
				formato = "streamOptimized"
			}
		}
		t.Logf("DISCO %d (%s): formato=%s streamSize=%d virtual=%d primerBytes=%x",
			d.DeviceKey, d.Label, formato, streamSize, d.CapacityBytes, head[:minInt(n, 16)])
		// Drena el resto (valida que el stream es legible de principio a fin).
		total, derr := io.Copy(io.Discard, r)
		if derr != nil {
			t.Errorf("drenar disco %d: %v", d.DeviceKey, derr)
			continue
		}
		t.Logf("DISCO %d: descargado completo (%d bytes + cabecera)", d.DeviceKey, total)
	}
	e.CloseOK(ctx)
}

// labSelectVM elige la VM del laboratorio (BDR_VMWARE_LAB_VM por moref o
// nombre; si no, la primera apagada con discos). poweredOff=true exige VM
// apagada para export; false acepta cualquiera para inventario.
func labSelectVM(t *testing.T, c *Client, ctx context.Context, poweredOff bool) *contracts.VMwareVM {
	t.Helper()
	inv, err := c.Collect(ctx)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if want := strings.TrimSpace(os.Getenv("BDR_VMWARE_LAB_VM")); want != "" {
		for i := range inv.VMs {
			if inv.VMs[i].MoRefID == want || inv.VMs[i].Name == want {
				return &inv.VMs[i]
			}
		}
		t.Fatalf("la VM %q no está en el inventario (%d VMs)", want, len(inv.VMs))
	}
	for i := range inv.VMs {
		vm := &inv.VMs[i]
		if poweredOff && vm.PowerState != "poweredOff" {
			continue
		}
		if len(vm.Disks) == 0 {
			continue
		}
		return vm
	}
	if poweredOff {
		t.Skip("no hay ninguna VM APAGADA con discos en el laboratorio: apaga una VM o fija BDR_VMWARE_LAB_VM")
	}
	t.Skip("no hay VMs con discos en el laboratorio")
	return nil
}

// TestLabCreatePOCVM crea (o reutiliza) la VM de prueba del laboratorio:
// bdr-poc, 1 vCPU, 512 MB, disco thin de 2 GB en el primer datastore, sin
// SO instalado. Queda APAGADA (los exports NFC y los backups de fase 4 la
// requieren así). Opt-in explícito: BDR_VMWARE_LAB_CREATE_VM=1.
func TestLabCreatePOCVM(t *testing.T) {
	if os.Getenv("BDR_VMWARE_LAB_CREATE_VM") != "1" {
		t.Skip("creación de VM opt-in (BDR_VMWARE_LAB_CREATE_VM=1)")
	}
	c := newLabClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	vmName := "bdr-poc"
	if os.Getenv("BDR_VMWARE_LAB_FRESH") == "1" {
		vmName = fmt.Sprintf("bdr-poc-%d", time.Now().UnixMilli())
	}

	// Reutilizar si ya existe.
	if inv, err := c.Collect(ctx); err == nil {
		for i := range inv.VMs {
			if inv.VMs[i].Name == vmName {
				t.Logf("VM %s ya existe (moref=%s): reutilizada", vmName, inv.VMs[i].MoRefID)
				return
			}
		}
	}

	finder := find.NewFinder(c.vim(), true)
	dc, err := finder.DatacenterOrDefault(ctx, "*")
	if err != nil {
		t.Fatalf("datacenter: %v", err)
	}
	finder.SetDatacenter(dc)
	folders, err := dc.Folders(ctx)
	if err != nil {
		t.Fatalf("folders: %v", err)
	}
	pool, err := finder.ResourcePoolOrDefault(ctx, "*")
	if err != nil {
		t.Fatalf("resource pool: %v", err)
	}

	inv, err := c.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Datastores) == 0 {
		t.Fatal("sin datastores: crea uno en el ESXi antes del PoC")
	}
	dsName := inv.Datastores[0].Name

	trueVal := true
	scsiCtrl := &types.ParaVirtualSCSIController{}
	scsiCtrl.Key = 1000
	scsiCtrl.BusNumber = 0
	scsiCtrl.SharedBus = types.VirtualSCSISharingNoSharing
	scsiCtrl.DeviceInfo = &types.Description{Label: "SCSI controller 0", Summary: "ParaVirtual"}

	diskBacking := &types.VirtualDiskFlatVer2BackingInfo{}
	diskBacking.FileName = fmt.Sprintf("[%s] %s/disk1.vmdk", dsName, vmName)
	diskBacking.DiskMode = "persistent"
	diskBacking.ThinProvisioned = &trueVal
	disk := &types.VirtualDisk{}
	disk.Key = 2000
	disk.ControllerKey = 1000
	disk.UnitNumber = ptrInt32(0)
	disk.DeviceInfo = &types.Description{Label: "Hard disk 1", Summary: "2 GB"}
	disk.Backing = diskBacking
	disk.CapacityInKB = 2 * 1024 * 1024

	nicBacking := &types.VirtualEthernetCardNetworkBackingInfo{}
	nicBacking.DeviceName = "VM Network"
	nic := &types.VirtualE1000{}
	nic.Key = 4000
	nic.DeviceInfo = &types.Description{Label: "NIC 1", Summary: "VM Network"}
	nic.Backing = nicBacking
	nic.Connectable = &types.VirtualDeviceConnectInfo{StartConnected: true, Connected: true}

	spec := types.VirtualMachineConfigSpec{
		Name:     vmName,
		GuestId:  "otherGuest64",
		NumCPUs:  1,
		MemoryMB: 512,
		Files: &types.VirtualMachineFileInfo{
			VmPathName: fmt.Sprintf("[%s] %s/%s.vmx", dsName, vmName, vmName),
		},
		DeviceChange: []types.BaseVirtualDeviceConfigSpec{
			&types.VirtualDeviceConfigSpec{Operation: types.VirtualDeviceConfigSpecOperationAdd, Device: scsiCtrl},
			&types.VirtualDeviceConfigSpec{
				Operation:     types.VirtualDeviceConfigSpecOperationAdd,
				FileOperation: types.VirtualDeviceConfigSpecFileOperationCreate,
				Device:        disk,
			},
			&types.VirtualDeviceConfigSpec{Operation: types.VirtualDeviceConfigSpecOperationAdd, Device: nic},
		},
	}

	task, err := folders.VmFolder.CreateVM(ctx, spec, pool, nil)
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}
	if err := task.Wait(ctx); err != nil {
		t.Fatalf("CreateVM task: %v", err)
	}
	t.Logf("VM %s creada (thin 2 GB en %s) y APAGADA", vmName, dsName)
}

func ptrInt32(v int32) *int32 { return &v }

func ioReadFull(r interface{ Read([]byte) (int, error) }, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := r.Read(buf[total:])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

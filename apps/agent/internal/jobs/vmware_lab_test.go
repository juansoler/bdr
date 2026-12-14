// Test E2E de laboratorio del backup VMware completo (BACKUP_VMWARE, fase 4)
// contra un ESXi/vCenter REAL. Opt-in: BDR_VMWARE_LAB_* (ver lab_test.go del
// paquete vmware). El destino es un directorio filesystem local
// (BDR_VMWARE_LAB_BACKUP_DIR, por defecto temporal).
//
// Verifica de punta a punta contra el hipervisor real: GetVM → manifest v2 →
// lease NFC → descarga streaming → motor común de segmentación (ceros,
// SHA-256) → destino → manifiesto sellado y blobs verificados.
package jobs

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/jobs/vmware"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	pkglogging "github.com/juansoler/bdr/packages/logging"
)

// labCreds lee el entorno del laboratorio (mismo contrato que vmware).
func labCreds(t *testing.T) *contracts.VMwareCredentials {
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
	return &contracts.VMwareCredentials{
		InstanceID: "lab",
		URL:        url,
		Username:   user,
		Password:   pass,
		VerifyTLS:  os.Getenv("BDR_VMWARE_LAB_INSECURE") != "1",
		ExpiresAt:  time.Now().Add(time.Hour),
	}
}

// labThumbprint extrae la huella SHA-1 del certificado del host (los ESXi
// standalone no llevan IP SANs: la verificación TLS por IP necesita pinning).
func labThumbprint(t *testing.T, url string) string {
	t.Helper()
	host := strings.TrimPrefix(strings.TrimSuffix(strings.TrimPrefix(url, "https://"), "/sdk"), "http://")
	if !strings.Contains(host, ":") {
		host += ":443"
	}
	conn, err := tls.Dial("tcp", host, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("TLS dial: %v", err)
	}
	chain := conn.ConnectionState().PeerCertificates
	conn.Close()
	if len(chain) == 0 {
		t.Fatal("sin certificados en el handshake")
	}
	return soapThumbprintSHA1(chain[0])
}

// TestLabVMwareBackupFull: backup completo de una VM APAGADA del
// laboratorio con el runner real y destino filesystem.
func TestLabVMwareBackupFull(t *testing.T) {
	creds := labCreds(t)
	if creds.VerifyTLS {
		creds.Thumbprint = labThumbprint(t, creds.URL)
	}

	backupDir := os.Getenv("BDR_VMWARE_LAB_BACKUP_DIR")
	if backupDir == "" {
		backupDir = filepath.Join(os.TempDir(), "bdr-lab-backup")
	}
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	repoCreds := &contracts.RepositoryCredentials{
		Kind: contracts.RepoKindFilesystem,
		Path: backupDir,
	}

	// VM objetivo: la primera APAGADA con discos (seleccionable con
	// BDR_VMWARE_LAB_VM por moref o nombre). El inventario se lee con el
	// propio cliente para resolver y elegir.
	vmRef := strings.TrimSpace(os.Getenv("BDR_VMWARE_LAB_VM"))
	c, err := vmware.NewClient(vmware.Config{
		URL: creds.URL, Username: creds.Username, Password: creds.Password,
		VerifyTLS: creds.VerifyTLS, Thumbprint: creds.Thumbprint,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctxSel, cancelSel := context.WithTimeout(context.Background(), 5*time.Minute)
	inv, ierr := c.Collect(ctxSel)
	cancelSel()
	if ierr != nil {
		t.Fatalf("Collect: %v", ierr)
	}
	if vmRef == "" {
		for i := range inv.VMs {
			if inv.VMs[i].PowerState == "poweredOff" && len(inv.VMs[i].Disks) > 0 {
				vmRef = inv.VMs[i].MoRefID
				break
			}
		}
		if vmRef == "" {
			t.Skip("sin VM apagada con discos en el laboratorio")
		}
	} else {
		// Resolver por nombre (el moref va directo).
		for i := range inv.VMs {
			if inv.VMs[i].Name == vmRef {
				vmRef = inv.VMs[i].MoRefID
				break
			}
		}
	}

	run := NewVMwareRunner("", pkglogging.NewWithWriter(io.Discard, "error"))
	run.AgentID = "lab-agent"
	progress := func(percent int, msg string, bytesDone int64) {
		t.Logf("[%3d%%] %s (%s)", percent, msg, humanBytes(bytesDone))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
	defer cancel()
	out, err := run.BackupVM(ctx, repoCreds, creds, contracts.BackupVMwareJobPayload{
		InstanceID: "lab",
		VMMoRef:    vmRef,
	}, progress)
	if err != nil {
		t.Fatalf("BackupVM: %v", err)
	}

	var result contracts.VMwareBackupJobResult
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("resultado: %v", err)
	}
	t.Logf("BACKUP OK: manifest=%s bytes=%s subidos=%s consistencia=%s",
		result.ManifestKey, humanBytes(result.BytesTotal), humanBytes(result.BytesUploaded), result.Consistency)

	// El manifiesto debe existir en el destino y llevar sello.
	manifestPath := filepath.Join(backupDir, filepath.FromSlash(result.ManifestKey))
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("leer manifiesto %s: %v", manifestPath, err)
	}
	var manifest struct {
		Tooling struct {
			ManifestSHA256 string `json:"manifest_sha256"`
		} `json:"tooling"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("manifiesto inválido: %v", err)
	}
	if manifest.Tooling.ManifestSHA256 == "" {
		t.Fatal("manifiesto sin sello")
	}
	t.Logf("manifiesto sellado OK (%d bytes, sha=%s…)", len(raw), manifest.Tooling.ManifestSHA256[:16])

	// Verifica los segmentos: cada blob del destino debe cuadrar con su
	// SHA-256 según el manifiesto v2 completo.
	if err := verifyManifestBlobs(t, backupDir, raw); err != nil {
		t.Fatalf("verificación de blobs: %v", err)
	}
}

// TestLabVMwareRestoreNew: restore new contra el ESXi real — genera los
// VMDK temporales desde los blobs del backup anterior (TestLabVMwareBackupFull),
// importa por NFC vía ImportVApp y reconfigura con el manifiesto. La VM
// restaurada queda APAGADA (sin arranque: no tiene SO instalado; se valida
// su existencia y configuración).
func TestLabVMwareRestoreNew(t *testing.T) {
	creds := labCreds(t)
	if creds.VerifyTLS {
		creds.Thumbprint = labThumbprint(t, creds.URL)
	}

	backupDir := os.Getenv("BDR_VMWARE_LAB_BACKUP_DIR")
	if backupDir == "" {
		backupDir = filepath.Join(os.TempDir(), "bdr-lab-backup")
	}
	repoCreds := &contracts.RepositoryCredentials{
		Kind: contracts.RepoKindFilesystem,
		Path: backupDir,
	}

	// Localiza el manifiesto del backup anterior (el más reciente de la VM
	// de prueba) o usa BDR_VMWARE_LAB_MANIFEST_KEY.
	vmName := strings.TrimSpace(os.Getenv("BDR_VMWARE_LAB_VM"))
	if vmName == "" {
		vmName = "bdr-poc"
	}
	manifestKey := strings.TrimSpace(os.Getenv("BDR_VMWARE_LAB_MANIFEST_KEY"))
	if manifestKey == "" {
		pattern := filepath.Join(backupDir, "backup", vmName, "*", "vm", "manifest-*.json")
		matches, _ := filepath.Glob(pattern)
		if len(matches) == 0 {
			t.Skipf("sin manifiesto previo en %s (ejecuta TestLabVMwareBackupFull antes)", pattern)
		}
		var newest string
		var newestMod time.Time
		for _, m := range matches {
			fi, err := os.Stat(m)
			if err == nil && fi.ModTime().After(newestMod) {
				newest, newestMod = m, fi.ModTime()
			}
		}
		manifestKey = filepath.ToSlash(strings.TrimPrefix(newest, backupDir+string(os.PathSeparator)))
	}
	t.Logf("manifiesto a restaurar: %s", manifestKey)

	run := NewVMwareRunner("", pkglogging.NewWithWriter(io.Discard, "error"))
	run.AgentID = "lab-agent"
	progress := func(percent int, msg string, bytesDone int64) {
		t.Logf("[%3d%%] %s (%s)", percent, msg, humanBytes(bytesDone))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	out, err := run.RestoreVM(ctx, repoCreds, creds, nil, contracts.RestoreVMwareJobPayload{
		InstanceID:      "lab",
		ManifestKey:     manifestKey,
		StorageTargetID: "lab-fs",
		Mode:            "new",
		TargetName:      vmName + "-restored",
	}, progress)
	if err != nil {
		t.Fatalf("RestoreVM: %v", err)
	}

	var result contracts.RestoreVMwareJobResult
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("resultado: %v", err)
	}
	if result.VMMoRef == "" {
		t.Fatal("sin vm_moref en el resultado")
	}
	t.Logf("RESTORE OK: vm=%s (%s) mode=%s bytes=%s duración=%s",
		result.Name, result.VMMoRef, result.Mode, humanBytes(result.BytesTotal), time.Duration(result.DurationMS)*time.Millisecond)

	// La VM restaurada existe, está apagada y con la config del manifiesto.
	c, err := vmware.NewClient(vmware.Config{
		URL: creds.URL, Username: creds.Username, Password: creds.Password,
		VerifyTLS: creds.VerifyTLS, Thumbprint: creds.Thumbprint,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel2()
	vm, err := c.GetVM(ctx2, result.VMMoRef)
	if err != nil {
		t.Fatalf("GetVM de la VM restaurada: %v", err)
	}
	if vm.Name != result.Name {
		t.Fatalf("nombre restaurado %q ≠ %q", vm.Name, result.Name)
	}
	if vm.PowerState != "poweredOff" {
		t.Fatalf("la VM restaurada debía estar apagada: %s", vm.PowerState)
	}
	if vm.NumCPU == 0 || vm.MemoryMB == 0 {
		t.Fatalf("hardware sin aplicar: %+v", vm)
	}
	if len(vm.Disks) == 0 {
		t.Fatal("la VM restaurada no tiene discos")
	}
	t.Logf("VM restaurada verificada: cpu=%d ram=%dMB fw=%s discos=%d",
		vm.NumCPU, vm.MemoryMB, vm.Firmware, len(vm.Disks))
}

// labManifestKey descubre el manifiesto más reciente del backup de vmName (o
// usa BDR_VMWARE_LAB_MANIFEST_KEY).
func labManifestKey(t *testing.T, backupDir, vmName string) string {
	t.Helper()
	if k := strings.TrimSpace(os.Getenv("BDR_VMWARE_LAB_MANIFEST_KEY")); k != "" {
		return k
	}
	pattern := filepath.Join(backupDir, "backup", vmName, "*", "vm", "manifest-*.json")
	matches, _ := filepath.Glob(pattern)
	if len(matches) == 0 {
		t.Skipf("sin manifiesto previo en %s (ejecuta TestLabVMwareBackupFull antes)", pattern)
	}
	var newest string
	var newestMod time.Time
	for _, m := range matches {
		fi, err := os.Stat(m)
		if err == nil && fi.ModTime().After(newestMod) {
			newest, newestMod = m, fi.ModTime()
		}
	}
	return filepath.ToSlash(strings.TrimPrefix(newest, backupDir+string(os.PathSeparator)))
}

// TestLabVMwareRestoreInPlace: restore in_place (fase 7) contra el ESXi real.
// DESTRUCTIVO: sustituye los discos de la VM destino. Opt-in doble:
// BDR_VMWARE_LAB_INPLACE=1 y BDR_VMWARE_LAB_INPLACE_TARGET (moref o nombre de
// la VM que se sobrescribe). Usa el manifiesto más reciente del backup de
// BDR_VMWARE_LAB_VM (o BDR_VMWARE_LAB_MANIFEST_KEY).
func TestLabVMwareRestoreInPlace(t *testing.T) {
	if os.Getenv("BDR_VMWARE_LAB_INPLACE") != "1" {
		t.Skip("restore in_place destructivo: activa BDR_VMWARE_LAB_INPLACE=1")
	}
	creds := labCreds(t)
	if creds.VerifyTLS {
		creds.Thumbprint = labThumbprint(t, creds.URL)
	}
	targetRef := strings.TrimSpace(os.Getenv("BDR_VMWARE_LAB_INPLACE_TARGET"))
	if targetRef == "" {
		t.Skip("fija BDR_VMWARE_LAB_INPLACE_TARGET (moref o nombre de la VM a sobrescribir)")
	}
	backupDir := os.Getenv("BDR_VMWARE_LAB_BACKUP_DIR")
	if backupDir == "" {
		backupDir = filepath.Join(os.TempDir(), "bdr-lab-backup")
	}
	repoCreds := &contracts.RepositoryCredentials{
		Kind: contracts.RepoKindFilesystem,
		Path: backupDir,
	}
	vmName := strings.TrimSpace(os.Getenv("BDR_VMWARE_LAB_VM"))
	if vmName == "" {
		vmName = "bdr-poc"
	}
	manifestKey := labManifestKey(t, backupDir, vmName)
	t.Logf("manifiesto a restaurar: %s", manifestKey)

	raw, err := os.ReadFile(filepath.Join(backupDir, filepath.FromSlash(manifestKey)))
	if err != nil {
		t.Fatalf("leer manifiesto: %v", err)
	}
	manifest, err := pkgimg.UnManifestForRestore(raw)
	if err != nil {
		t.Fatalf("manifiesto inválido: %v", err)
	}
	supported := 0
	for _, d := range manifest.VMware.Disks {
		if d.Supported {
			supported++
		}
	}

	// Resolver el destino por nombre si no es un moref.
	c, err := vmware.NewClient(vmware.Config{
		URL: creds.URL, Username: creds.Username, Password: creds.Password,
		VerifyTLS: creds.VerifyTLS, Thumbprint: creds.Thumbprint,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctxSel, cancelSel := context.WithTimeout(context.Background(), 5*time.Minute)
	inv, ierr := c.Collect(ctxSel)
	cancelSel()
	if ierr != nil {
		t.Fatalf("Collect: %v", ierr)
	}
	targetVMID := targetRef
	for i := range inv.VMs {
		if inv.VMs[i].Name == targetRef {
			targetVMID = inv.VMs[i].MoRefID
			break
		}
	}
	t.Logf("VM destino: %s (%s, discos=%d)", targetRef, targetVMID, supported)

	run := NewVMwareRunner("", pkglogging.NewWithWriter(io.Discard, "error"))
	run.AgentID = "lab-agent"
	progress := func(percent int, msg string, bytesDone int64) {
		t.Logf("[%3d%%] %s (%s)", percent, msg, humanBytes(bytesDone))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	startAfter := false
	out, err := run.RestoreVM(ctx, repoCreds, creds, nil, contracts.RestoreVMwareJobPayload{
		InstanceID:         "lab",
		ManifestKey:        manifestKey,
		StorageTargetID:    "lab-fs",
		Mode:               "in_place",
		TargetVMID:         targetVMID,
		ConfirmDestructive: true,
		VerifyAfterRestore: true,
		StartAfterRestore:  &startAfter,
	}, progress)
	if err != nil {
		t.Fatalf("RestoreVM in_place: %v", err)
	}
	var result contracts.RestoreVMwareJobResult
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("resultado: %v", err)
	}
	if result.Mode != "in_place" {
		t.Fatalf("mode %q", result.Mode)
	}
	if !result.Verified {
		t.Fatal("el restore in_place debía quedar verificado")
	}
	t.Logf("RESTORE IN_PLACE OK: vm=%s (%s) bytes=%s duración=%s",
		result.Name, result.VMMoRef, humanBytes(result.BytesTotal), time.Duration(result.DurationMS)*time.Millisecond)

	// La VM destino conserva su identidad y ahora tiene los discos restaurados.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel2()
	vm, err := c.GetVM(ctx2, targetVMID)
	if err != nil {
		t.Fatalf("GetVM del destino: %v", err)
	}
	if vm.PowerState != "poweredOff" {
		t.Fatalf("la VM restaurada debía quedar apagada: %s", vm.PowerState)
	}
	if len(vm.Disks) != supported {
		t.Fatalf("discos del destino %d ≠ respaldados %d", len(vm.Disks), supported)
	}
	var wantCap int64
	for _, d := range manifest.VMware.Disks {
		if d.Supported {
			wantCap += d.CapacityBytes
		}
	}
	var gotCap int64
	for _, d := range vm.Disks {
		gotCap += d.CapacityBytes
	}
	if gotCap != wantCap {
		t.Fatalf("capacidad restaurada %d ≠ manifiesto %d", gotCap, wantCap)
	}
	t.Logf("VM destino verificada: discos=%d capacidad=%s", len(vm.Disks), humanBytes(gotCap))
}

// TestLabVMwareBackupShutdown: backup de una VM ENCENDIDA con
// consistency_mode=shutdown (apagado limpio → captura cold → arranque). Es
// el flujo de VM en producción compatible con ESXi standalone (el export
// NFC de VMs encendidas solo es viable con vCenter).
func TestLabVMwareBackupShutdown(t *testing.T) {
	creds := labCreds(t)
	if creds.VerifyTLS {
		creds.Thumbprint = labThumbprint(t, creds.URL)
	}

	backupDir := os.Getenv("BDR_VMWARE_LAB_BACKUP_DIR")
	if backupDir == "" {
		backupDir = filepath.Join(os.TempDir(), "bdr-lab-backup")
	}
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	repoCreds := &contracts.RepositoryCredentials{
		Kind: contracts.RepoKindFilesystem,
		Path: backupDir,
	}

	vmRef := strings.TrimSpace(os.Getenv("BDR_VMWARE_LAB_VM"))
	if vmRef == "" {
		t.Skip("fija BDR_VMWARE_LAB_VM (moref o nombre) para el backup shutdown")
	}
	c, err := vmware.NewClient(vmware.Config{
		URL: creds.URL, Username: creds.Username, Password: creds.Password,
		VerifyTLS: creds.VerifyTLS, Thumbprint: creds.Thumbprint,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctxSel, cancelSel := context.WithTimeout(context.Background(), 5*time.Minute)
	inv, ierr := c.Collect(ctxSel)
	cancelSel()
	if ierr != nil {
		t.Fatalf("Collect: %v", ierr)
	}
	for i := range inv.VMs {
		if inv.VMs[i].Name == vmRef || inv.VMs[i].MoRefID == vmRef {
			vmRef = inv.VMs[i].MoRefID
			break
		}
	}

	// La VM debe estar encendida: arráncala si no lo está.
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	vm, err := c.GetVM(ctx, vmRef)
	if err != nil {
		t.Fatalf("GetVM: %v", err)
	}
	if vm.PowerState != "poweredOn" {
		t.Logf("arrancando %s para el backup shutdown", vm.Name)
		if err := c.PowerOn(ctx, vmRef); err != nil {
			t.Fatalf("PowerOn: %v", err)
		}
		for i := 0; i < 30; i++ {
			vm2, gerr := c.GetVM(ctx, vmRef)
			if gerr == nil && vm2.PowerState == "poweredOn" {
				break
			}
			time.Sleep(2 * time.Second)
		}
	}

	run := NewVMwareRunner("", pkglogging.NewWithWriter(io.Discard, "error"))
	run.AgentID = "lab-agent"
	progress := func(percent int, msg string, bytesDone int64) {
		t.Logf("[%3d%%] %s (%s)", percent, msg, humanBytes(bytesDone))
	}
	out, err := run.BackupVM(ctx, repoCreds, creds, contracts.BackupVMwareJobPayload{
		InstanceID:      "lab",
		VMMoRef:         vmRef,
		ConsistencyMode: "shutdown",
		OnShutdownFail:  "poweroff", // la VM de prueba no tiene SO: sin Tools
	}, progress)
	if err != nil {
		t.Fatalf("BackupVM: %v", err)
	}

	var result contracts.VMwareBackupJobResult
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("resultado: %v", err)
	}
	if result.Consistency != "cold_shutdown" && result.Consistency != "crash_consistent" {
		t.Fatalf("consistencia %q; quería cold_shutdown o crash_consistent", result.Consistency)
	}
	t.Logf("BACKUP SHUTDOWN OK: manifest=%s bytes=%s consistencia=%s",
		result.ManifestKey, humanBytes(result.BytesTotal), result.Consistency)

	// La VM debe estar ENCENDIDA de nuevo (StartAfterRestore por defecto).
	vm2, gerr := c.GetVM(ctx, vmRef)
	if gerr != nil {
		t.Fatalf("GetVM tras backup: %v", gerr)
	}
	if vm2.PowerState != "poweredOn" {
		t.Fatalf("la VM quedó %s; debía arrancar tras el backup shutdown", vm2.PowerState)
	}
	t.Log("VM arrancada tras el backup shutdown")
}

// verifyManifestBlobs parsea el manifiesto v2 y verifica el SHA-256 de cada
// blob presente en el destino filesystem.
func verifyManifestBlobs(t *testing.T, root string, manifestRaw []byte) error {
	t.Helper()
	var m struct {
		Disks []struct {
			Index      int    `json:"index"`
			TotalBytes int64  `json:"total_bytes"`
			SHA256     string `json:"sha256,omitempty"`
		} `json:"disks"`
		Streams []struct {
			Disk   int    `json:"disk"`
			Name   string `json:"name"`
			Offset int64  `json:"offset"`
			Bytes  int64  `json:"bytes"`
			SHA256 string `json:"sha256"`
			Blob   string `json:"blob,omitempty"`
			Zero   bool   `json:"zero,omitempty"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(manifestRaw, &m); err != nil {
		return err
	}
	if len(m.Disks) == 0 {
		return fmt.Errorf("manifiesto sin discos")
	}
	verified := 0
	byDisk := map[int]int64{}
	for _, s := range m.Streams {
		byDisk[s.Disk] += s.Bytes
		if s.Zero {
			continue
		}
		if s.Blob == "" {
			return fmt.Errorf("stream %s sin blob", s.Name)
		}
		f, err := os.Open(filepath.Join(root, filepath.FromSlash(s.Blob)))
		if err != nil {
			return fmt.Errorf("blob %s: %w", s.Blob, err)
		}
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			f.Close()
			return err
		}
		f.Close()
		got := hex.EncodeToString(h.Sum(nil))
		if !strings.EqualFold(got, s.SHA256) {
			return fmt.Errorf("blob %s: sha %s ≠ %s", s.Blob, got, s.SHA256)
		}
		verified++
	}
	for i, d := range m.Disks {
		if byDisk[i] != d.TotalBytes {
			return fmt.Errorf("disco %d: cobertura %d ≠ %d", i, byDisk[i], d.TotalBytes)
		}
	}
	t.Logf("blobs verificados: %d", verified)
	return nil
}

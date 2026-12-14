// Tests del flujo de backup VMware (fase 4): captura de discos con el motor
// común de imagen sobre flujos streamOptimized sintéticos (writer oficial de
// govmomi) y raw, destino S3 falso, manifiesto v2 sellado y verificado.
package jobs

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/jobs/vmware"
	"github.com/juansoler/bdr/packages/contracts"
	pkglogging "github.com/juansoler/bdr/packages/logging"
	"github.com/vmware/govmomi/vmdk"
)

func newDiscardLogger(t *testing.T) *pkglogging.Logger {
	t.Helper()
	return pkglogging.NewWithWriter(io.Discard, "error")
}

// syntheticVMDisk genera un disco streamOptimized en disco temporal y
// devuelve un opener que lo sirve.
func syntheticVMDisk(t *testing.T, raw []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "disk.vmdk")
	w, err := vmdk.NewStreamOptimizedWriter(path, int64(len(raw)))
	if err != nil {
		t.Fatalf("writer: %v", err)
	}
	if err := w.Write(bytes.NewReader(raw)); err != nil {
		_ = w.Abort()
		t.Fatalf("write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return path
}

func newFakeS3VMTestDest(t *testing.T) (uploadDest, *httptest.Server) {
	t.Helper()
	fs := &fakeS3{}
	srv := httptest.NewServer(fs)
	t.Cleanup(srv.Close)
	creds := &contracts.RepositoryCredentials{
		Kind: contracts.RepoKindS3, Endpoint: strings.TrimPrefix(srv.URL, "http://"),
		Bucket: "backupbdr", Region: "hel1", AccessKey: "ak", SecretKey: "sk", NoTLS: true,
	}
	dest, err := newUploadDestWithResume(context.Background(), creds, "vm", "srv-dc01", "2026-12-14", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	return dest, srv
}

func TestVMwareBackupCaptureDisks(t *testing.T) {
	const grainSize = 128 * 512 // 64 KiB
	// Disco A (3 grains): datos + ceros + datos → runs dispersos subidos.
	diskA := make([]byte, 3*grainSize)
	if _, err := rand.Read(diskA[0:grainSize]); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < grainSize; i++ {
		diskA[2*grainSize+i] = byte(i % 251)
	}
	// Disco B (raw): contenido determinista pequeño.
	diskB := bytes.Repeat([]byte("BDRVMWARE"), 100)

	fixtureA := syntheticVMDisk(t, diskA)
	fA, err := os.Open(fixtureA)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fA.Close() }()

	vm := contracts.VMwareVM{
		MoRefID: "vm-421", InstanceUUID: "500a-test", BiosUUID: "4239-test",
		Name: "srv-dc01", GuestFamily: "windowsGuest", GuestFullName: "Windows Server 2022",
		Firmware: "efi", SecureBoot: true, HardwareVersion: "vmx-19",
		NumCPU: 4, MemoryMB: 8192, HostName: "esxi01.lab.local",
		Controllers: []contracts.VMwareControllerMeta{
			{DeviceKey: 1000, Type: "scsi", Variant: "paravirtual", BusNumber: 0},
		},
		Disks: []contracts.VMwareDiskMeta{
			{DeviceKey: 2000, ControllerKey: 1000, UnitNumber: 0, CapacityBytes: int64(len(diskA)),
				Label: "Hard disk 1", DatastoreName: "ds1", Thin: true, DiskMode: "persistent",
				ControllerType: "scsi", ControllerBus: 0, Supported: true},
			{DeviceKey: 2001, ControllerKey: 1000, UnitNumber: 1, CapacityBytes: int64(len(diskB)),
				Label: "Hard disk 2", DatastoreName: "ds1", DiskMode: "persistent",
				ControllerType: "scsi", ControllerBus: 0, Supported: true},
		},
	}
	manifest, err := vmware.ManifestFromVM(vm, vmware.VMwareManifestSource{
		Type: "vcenter", Endpoint: "https://vcenter.lab.local/sdk", InstanceID: "inst-1",
		Datacenter: "DC01", Cluster: "CL01", ESXiHost: "esxi01.lab.local",
	}, time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("ManifestFromVM: %v", err)
	}
	manifest.AgentID = "ag-vmw-test"
	manifest.Consistency = "cold_stopped"

	dest, _ := newFakeS3VMTestDest(t)
	run := NewVMwareRunner("", newDiscardLogger(t))
	run.AgentID = "ag-vmw-test"

	// Opener de prueba: disco 0 → fixture streamOptimized; disco 1 → raw.
	open := func(diskIndex int, deviceKey int32) (io.Reader, int64, error) {
		switch deviceKey {
		case 2000:
			// Reinicia el fixture por si acaso.
			f, err := os.Open(fixtureA)
			if err != nil {
				return nil, 0, err
			}
			t.Cleanup(func() { _ = f.Close() })
			// El NFC sirve el VMDK streamOptimized: mismo decodificador que
			// la ruta de producción (export.Open usa OpenDiskStream).
			r, _, _, derr := vmware.OpenDiskStream(f)
			if derr != nil {
				return nil, 0, derr
			}
			return r, 0, nil
		case 2001:
			return bytes.NewReader(diskB), int64(len(diskB)), nil
		}
		return nil, 0, vmware.Errorf(vmware.CodeNFC, "device %d no está en el lease", deviceKey)
	}

	progressCalls := 0
	result, err := run.captureVMDisks(context.Background(), dest, manifest, manifest.VMware, open,
		func(percent int, msg string, bytesDone int64) { progressCalls++ })
	if err != nil {
		t.Fatalf("captureVMDisks: %v", err)
	}
	if progressCalls == 0 {
		t.Fatal("sin progreso")
	}
	if result.BytesTotal != int64(len(diskA)+len(diskB)) {
		t.Fatalf("bytes_total %d ≠ %d", result.BytesTotal, len(diskA)+len(diskB))
	}
	if len(result.Disks) != 2 {
		t.Fatalf("discos en resultado: %d", len(result.Disks))
	}
	if result.Disks[0].Segments == 0 || result.Disks[0].SHA256 == "" {
		t.Fatalf("disco 0 sin streams/hash: %+v", result.Disks[0])
	}
	// SHA-256 lineal del disco A según el motor común = sha256(diskA).
	if result.Disks[0].SHA256 != sha256Hex(diskA) {
		t.Fatalf("SHA-256 del disco 0 incoherente con el contenido")
	}
	if result.Disks[1].SHA256 != sha256Hex(diskB) {
		t.Fatalf("SHA-256 del disco 1 incoherente con el contenido")
	}

	// Sella y verifica el manifiesto v2 completo.
	out, err := finishCapture(context.Background(), dest, manifest, "vm",
		func(percent int, msg string, bytesDone int64) {}, result.BytesTotal)
	if err != nil {
		t.Fatalf("finishCapture: %v", err)
	}
	if err := manifest.Validate(); err != nil {
		t.Fatalf("manifiesto v2 inválido tras captura: %v", err)
	}
	if err := manifest.VerifyStructure(); err != nil {
		t.Fatalf("estructura del manifiesto inválida: %v", err)
	}
	if out.manifestKey == "" || manifest.Tooling.ManifestSHA256 == "" {
		t.Fatalf("sellado incompleto: key=%q sha=%q", out.manifestKey, manifest.Tooling.ManifestSHA256)
	}
	// La cobertura de streams debe cuadrar con el tamaño real leído.
	for i, d := range manifest.Disks {
		var covered int64
		for _, s := range manifest.Streams {
			if s.Disk == i {
				covered += s.Bytes
			}
		}
		if covered != d.TotalBytes {
			t.Fatalf("disco %d: cobertura %d ≠ %d", i, covered, d.TotalBytes)
		}
	}
}

// TestVMwareBackupManifestFromCapture valida el JSON del manifiesto
// generado (provider vmware, vmware.disks preservados con RDM).
func TestVMwareBackupManifestFromCapture(t *testing.T) {
	vm := contracts.VMwareVM{
		MoRefID: "vm-9", InstanceUUID: "iu", BiosUUID: "bu", Name: "mixed",
		Disks: []contracts.VMwareDiskMeta{
			{DeviceKey: 2000, CapacityBytes: 1 << 20, Supported: true, Label: "ok"},
			{DeviceKey: 2001, CapacityBytes: 2 << 20, IsRDM: true, Supported: false,
				ExcludeReason: "disco RDM", Label: "rdm"},
		},
	}
	m, err := vmware.ManifestFromVM(vm, vmware.VMwareManifestSource{Type: "esxi"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	m.Consistency = "cold_stopped"
	m.AgentID = "ag"
	raw, err := m.Seal()
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["provider"] != "vmware" || doc["backup_type"] != "full" {
		t.Fatalf("cabecera v2 incorrecta: %v/%v", doc["provider"], doc["backup_type"])
	}
	vmwareBlock, _ := doc["vmware"].(map[string]any)
	if vmwareBlock == nil || len(vmwareBlock["disks"].([]any)) != 2 {
		t.Fatalf("vmware.disks incompleto (debe preservar también el RDM): %v", vmwareBlock)
	}
}

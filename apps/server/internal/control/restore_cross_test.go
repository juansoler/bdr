// Tests del endpoint unificado de restauración cross-hipervisor (fase C2):
// POST /api/v1/admin/restore/cross. Despacho por proveedor, advertencias y
// rechazos (LXC, mismo proveedor, campos obligatorios).
package control_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
)

// seedCrossTarget crea un destino filesystem con un manifiesto sellado en la
// clave indicada y devuelve el id del destino.
func seedCrossTarget(t *testing.T, st *store.Memory, id string, m *pkgimg.Manifest, manifestKey string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(manifestKey)), 0o755); err != nil {
		t.Fatal(err)
	}
	sealed, err := m.Seal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, manifestKey), sealed, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.Update(t.Context(), func(s *store.State) error {
		s.Storage[id] = &store.StorageTarget{
			ID: id, Name: id, Kind: "filesystem", Path: dir,
			Enabled: true, CreatedAt: time.Now().UTC(),
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func seedPVEInstance(t *testing.T, st *store.Memory, id string) {
	t.Helper()
	if err := st.Update(t.Context(), func(s *store.State) error {
		s.PVE[id] = &store.PVEInstance{
			ID: id, Name: id, URL: "https://pve.lab:8006",
			TokenUser: "bdr@pam", CreatedAt: time.Now().UTC(),
			AgentID: "ag-pve-node",
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func seedAgentSimple(t *testing.T, st *store.Memory, id, apiKey string, caps []string) {
	t.Helper()
	seedAgentKey(t, st, id, apiKey, caps)
}

func seedCrossRestorePoint(t *testing.T, st *store.Memory, id, kind, targetID, key string, vmwareMeta *store.VMwareBackupMeta) {
	t.Helper()
	if err := st.Update(t.Context(), func(s *store.State) error {
		s.RestorePoints[id] = &store.RestorePoint{
			ID: id, AgentID: "ag-src", Kind: kind, TargetID: targetID,
			SnapshotID: key, CreatedAt: time.Now().UTC(),
			VMware: vmwareMeta,
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func postCross(t *testing.T, ts *httptest.Server, body map[string]any) (int, []byte) {
	t.Helper()
	return doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/restore/cross", adminToken, body)
}

func TestRestoreCrossImageToVMware(t *testing.T) {
	ts, st := newVMwareTestAPI(t)
	seedAgentSimple(t, st, "ag-vmw-cross", "vmw-cross-key", []string{contracts.CapabilityVMware})
	if err := st.Update(t.Context(), func(s *store.State) error {
		s.VMware["inst-vmw-dest"] = &store.VMwareInstance{
			ID: "inst-vmw-dest", Name: "esxi-dest", AgentID: "ag-vmw-cross", CreatedAt: time.Now().UTC(),
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	manifestKey := "backup/srv-fisico/2026-12-15/image/manifest-x.json"
	imageManifest := &pkgimg.Manifest{
		SchemaVersion: pkgimg.SchemaVersion, ManifestID: "img-cross-9", RunID: "run-9",
		AgentID: "ag-src", Kind: "image", ImageMode: pkgimg.ModeRawDisk,
		Consistency:  "crash_consistent",
		CapturedAt:   time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC).Format(time.RFC3339),
		Host:         pkgimg.Host{Hostname: "srv-fisico", OSFamily: "windows", Arch: "amd64"},
		Security:     pkgimg.Security{BootMode: "uefi", SecureBoot: true},
		RestoreHints: pkgimg.RestoreHints{SystemDisk: 0, ExpectedFirmware: "uefi"},
		Disks:        []pkgimg.Disk{{Index: 0, Table: "gpt", TotalBytes: 120 << 30}},
	}
	targetID := seedCrossTarget(t, st, "tgt-cross", imageManifest, manifestKey)
	seedCrossRestorePoint(t, st, "rp-img", "image", targetID, manifestKey, nil)

	status, body := postCross(t, ts, map[string]any{
		"restore_point_id":   "rp-img",
		"target_type":        "vmware",
		"target_instance_id": "inst-vmw-dest",
		"target_name":        "srv-fisico-vmw",
		"target_datastore":   "datastore",
		"disk_controller":    "pvscsi",
		"firmware":           "efi",
		"network":            "LAB Net",
		"cores":              4,
		"memory_mib":         8192,
	})
	if status != http.StatusAccepted {
		t.Fatalf("cross image→vmware: %d %s", status, body)
	}
	var resp contracts.BackupResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("respuesta: %v", body)
	}
	if len(resp.Warnings) == 0 {
		t.Fatalf("sin advertencias de compatibilidad: %s", body)
	}
	var payload contracts.RestoreVMwareJobPayload
	readJobPayload(t, st, resp.JobID, &payload)
	if payload.Mode != "new" || payload.TargetDatastore != "datastore" ||
		payload.DiskController != "pvscsi" || payload.Network != "LAB Net" ||
		payload.Firmware != "efi" {
		t.Fatalf("payload cross vmware: %+v", payload)
	}

	// Rechazo: vTPM con firmware BIOS.
	status, body = postCross(t, ts, map[string]any{
		"restore_point_id": "rp-img", "target_type": "vmware",
		"target_instance_id": "inst-vmw-dest", "target_datastore": "datastore",
		"disk_controller": "sata", "firmware": "bios", "tpm": true,
	})
	if status != http.StatusBadRequest {
		t.Fatalf("vTPM con BIOS debe rechazarse: %d %s", status, body)
	}

	// Rechazo: firmware inválido.
	status, _ = postCross(t, ts, map[string]any{
		"restore_point_id": "rp-img", "target_type": "vmware",
		"target_instance_id": "inst-vmw-dest", "target_datastore": "datastore",
		"disk_controller": "sata", "firmware": "itanic",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("firmware inválido debe rechazarse: %d", status)
	}
	if payload.InstanceID != "inst-vmw-dest" {
		t.Fatalf("InstanceID debe ser la instancia destino: %+v", payload)
	}

	// Rechazos: sin datastore y sin controladora.
	status, _ = postCross(t, ts, map[string]any{
		"restore_point_id": "rp-img", "target_type": "vmware",
		"target_instance_id": "inst-vmw-dest",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("cross sin datastore: %d", status)
	}
	status, _ = postCross(t, ts, map[string]any{
		"restore_point_id": "rp-img", "target_type": "vmware",
		"target_instance_id": "inst-vmw-dest", "target_datastore": "datastore",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("cross sin controladora: %d", status)
	}
}

func TestRestoreCrossVMwareToPVE(t *testing.T) {
	ts, st := newVMwareTestAPI(t)
	seedAgentSimple(t, st, "ag-pve-node", "pve-cross-key", []string{})
	seedPVEInstance(t, st, "inst-pve")

	manifestKey := "vm/srv-x/2026-12-15/manifest-v2.json"
	size := int64(4 << 30)
	v2Manifest := &pkgimg.Manifest{
		SchemaVersion: pkgimg.SchemaVersionV2, ManifestID: "vmw-cross-9", RunID: "inst-vmw-src",
		AgentID: "ag-src", Kind: "vm", ImageMode: pkgimg.ModeRawDisk,
		Consistency: "cold_stopped", Provider: pkgimg.ProviderVMware,
		BackupType:   pkgimg.BackupTypeFull,
		CapturedAt:   time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC).Format(time.RFC3339),
		Host:         pkgimg.Host{Hostname: "srv-x", OSFamily: "windowsGuest", Arch: "amd64"},
		RestoreHints: pkgimg.RestoreHints{SystemDisk: 0, ExpectedFirmware: "efi"},
		Disks: []pkgimg.Disk{
			{Index: 0, Table: "gpt", TotalBytes: size},
		},
		VMware: &pkgimg.VMwareVMInfo{
			Name: "srv-x", Firmware: "efi", SecureBoot: true, TPM: true,
			InstanceUUID: "iu-cross-9", BiosUUID: "bu-cross-9",
			Hardware: pkgimg.VMwareHardware{NumCPU: 4, MemoryMB: 8192},
			Networks: []pkgimg.VMwareNIC{{DeviceKey: 4000}},
			Disks:    []pkgimg.VMwareDisk{{DeviceKey: 2000, Supported: true, CapacityBytes: size}},
		},
	}
	targetID := seedCrossTarget(t, st, "tgt-cross-pve", v2Manifest, manifestKey)
	seedCrossRestorePoint(t, st, "rp-vmw", "vmware", targetID, manifestKey, &store.VMwareBackupMeta{
		InstanceID: "inst-vmw-src", VMMoRef: "vm-9", ManifestID: "vmw-cross-9", BackupType: "full",
	})

	status, body := postCross(t, ts, map[string]any{
		"restore_point_id":   "rp-vmw",
		"target_type":        "pve",
		"target_instance_id": "inst-pve",
		"target_name":        "srv-x-pve",
		"target_storage":     "local-lvm",
		"disk_bus":           "scsi",
		"net_bridge":         "vmbr0",
		"net_model":          "virtio",
		"tpm":                true,
	})
	if status != http.StatusAccepted {
		t.Fatalf("cross vmware→pve: %d %s", status, body)
	}
	var resp contracts.BackupResponse
	_ = json.Unmarshal(body, &resp)
	var payload contracts.RestoreVMJobPayload
	readJobPayload(t, st, resp.JobID, &payload)
	if payload.Mode != "new" || payload.TargetStorage != "local-lvm" ||
		payload.DiskBus != "scsi" || payload.TPM == nil || !*payload.TPM {
		t.Fatalf("payload cross pve: %+v", payload)
	}
	// Windows+virtio en el destino y vTPM: advertencias esperadas.
	found := map[string]bool{}
	for _, w := range resp.Warnings {
		found[w] = true
	}
	if len(resp.Warnings) == 0 {
		t.Fatal("sin advertencias para Windows+virtio+vTPM")
	}
	_ = found

	// Rechazo: mismo proveedor (vmware→vmware).
	status, body = postCross(t, ts, map[string]any{
		"restore_point_id":   "rp-vmw",
		"target_type":        "vmware",
		"target_instance_id": "inst-pve",
		"target_datastore":   "datastore",
		"disk_controller":    "sata",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("cross vmware→vmware debe rechazarse: %d %s", status, body)
	}

	// Rechazo: storage y bus ausentes para PVE.
	status, _ = postCross(t, ts, map[string]any{
		"restore_point_id": "rp-vmw", "target_type": "pve",
		"target_instance_id": "inst-pve",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("cross pve sin storage/bus: %d", status)
	}
}

func TestRestoreCrossRechazaLXCYProxmoxMismoProveedor(t *testing.T) {
	ts, st := newVMwareTestAPI(t)
	seedAgentSimple(t, st, "ag-pve-node2", "pve-cross-key-2", []string{})
	seedPVEInstance(t, st, "inst-pve2")

	// Punto LXC: rechazo explícito.
	lxcKey := "lxc/srv-ct/2026-12-15/manifest-ct.json"
	lxcManifest := &pkgimg.Manifest{
		SchemaVersion: pkgimg.SchemaVersion, ManifestID: "lxc-1", RunID: "r", AgentID: "a",
		Kind: "lxc", ImageMode: pkgimg.ModeRawDisk, Consistency: "crash_consistent",
		CapturedAt: time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC).Format(time.RFC3339),
		Host:       pkgimg.Host{Hostname: "ct", OSFamily: "linux"},
		Disks:      []pkgimg.Disk{{Index: 0, TotalBytes: 1 << 30}},
		LXC:        &pkgimg.LXC{VMID: 200, Name: "ct"},
	}
	targetID := seedCrossTarget(t, st, "tgt-lxc", lxcManifest, lxcKey)
	seedCrossRestorePoint(t, st, "rp-lxc", "lxc", targetID, lxcKey, nil)
	status, body := postCross(t, ts, map[string]any{
		"restore_point_id": "rp-lxc", "target_type": "pve",
		"target_instance_id": "inst-pve2", "target_storage": "local-lvm", "disk_bus": "sata",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("LXC debe rechazarse en cross: %d %s", status, body)
	}

	// Punto Proxmox→Proxmox: rechazo (usa el asistente propio, que soporta
	// in_place y new con la config real).
	pveKey := "vm/srv-pve/2026-12-15/manifest-v1.json"
	pveManifest := &pkgimg.Manifest{
		SchemaVersion: pkgimg.SchemaVersion, ManifestID: "pve-1", RunID: "r", AgentID: "a",
		Kind: "vm", ImageMode: pkgimg.ModeRawDisk, Consistency: "crash_consistent",
		CapturedAt: time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC).Format(time.RFC3339),
		Host:       pkgimg.Host{Hostname: "srv-pve", OSFamily: "linux"},
		Disks:      []pkgimg.Disk{{Index: 0, TotalBytes: 1 << 30}},
		VM:         &pkgimg.VM{VMID: 101, Name: "srv-pve", Config: map[string]string{"cores": "2"}},
	}
	tgt2 := seedCrossTarget(t, st, "tgt-pve", pveManifest, pveKey)
	seedCrossRestorePoint(t, st, "rp-pve", "vm", tgt2, pveKey, nil)
	status, _ = postCross(t, ts, map[string]any{
		"restore_point_id": "rp-pve", "target_type": "pve",
		"target_instance_id": "inst-pve2", "target_storage": "local-lvm", "disk_bus": "sata",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("pve→pve debe rechazarse en cross: %d", status)
	}
}

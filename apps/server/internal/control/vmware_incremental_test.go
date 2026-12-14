// Tests de fase 8 en el plano de control: creación del job incremental
// (localización del padre en el MISMO destino, gating de capacidad CBT y
// transporte de la cadena) y protección de borrado de puntos referenciados
// por descendientes.
package control_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
)

func TestVMwareBackupIncrementalChain(t *testing.T) {
	ts, st := newVMwareTestAPI(t)

	const (
		agentID = "ag-cbt"
		apiKey  = "cbt-agent-key"
	)
	seedAgentKey(t, st, agentID, apiKey, []string{contracts.CapabilityVMware, contracts.CapabilityVMwareCBT})
	inst := createVMwareInstance(t, ts, "esxi-cbt", "http://127.0.0.1:8992/sdk", agentID)

	seedStorageTarget(t, st, "tgt-cbt")
	const moref = "vm-42"
	backupURL := ts.URL + "/api/v1/admin/vmware/instances/" + inst.ID + "/vms/" + moref + "/backup"

	// Sin punto previo: el incremental se rechaza con mensaje claro.
	status, body := doJSON(t, http.MethodPost, backupURL, adminToken, map[string]any{
		"storage_target_id": "tgt-cbt", "backup_type": "incremental",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("incremental sin padre: %d %s", status, body)
	}

	// Backup completo (base de la cadena).
	status, body = doJSON(t, http.MethodPost, backupURL, adminToken, map[string]any{
		"storage_target_id": "tgt-cbt", "backup_type": "full",
	})
	if status != http.StatusAccepted {
		t.Fatalf("backup full: %d %s", status, body)
	}
	var fullResp contracts.BackupResponse
	_ = json.Unmarshal(body, &fullResp)
	var fullPayload contracts.BackupVMwareJobPayload
	readJobPayload(t, st, fullResp.JobID, &fullPayload)
	if fullPayload.BackupType != "full" || fullPayload.EnableCBT != true {
		t.Fatalf("payload del full: %+v", fullPayload)
	}
	if fullPayload.ParentManifestKey != "" || fullPayload.BaseManifestKey != "" {
		t.Fatalf("un full no debe llevar cadena: %+v", fullPayload)
	}

	seedVMwarePoint(t, st, "rp-full", agentID, inst.ID, moref, "tgt-cbt",
		"vm/srv-cbt/2026-12-14/manifest-full.json", "vmw-full-1", "full", time.Now().UTC().Add(-2*time.Hour))
	finishJob(t, st, fullResp.JobID)

	// Incremental tras el full: transporta la cadena (padre = base = rp-full).
	status, body = doJSON(t, http.MethodPost, backupURL, adminToken, map[string]any{
		"storage_target_id": "tgt-cbt", "backup_type": "incremental",
	})
	if status != http.StatusAccepted {
		t.Fatalf("incremental con padre: %d %s", status, body)
	}
	var incResp contracts.BackupResponse
	_ = json.Unmarshal(body, &incResp)
	var incPayload contracts.BackupVMwareJobPayload
	readJobPayload(t, st, incResp.JobID, &incPayload)
	if incPayload.BackupType != "incremental" || !incPayload.EnableCBT {
		t.Fatalf("payload incremental: %+v", incPayload)
	}
	if incPayload.ParentManifestID != "vmw-full-1" ||
		incPayload.ParentManifestKey != "vm/srv-cbt/2026-12-14/manifest-full.json" {
		t.Fatalf("padre incorrecto: %+v", incPayload)
	}
	if incPayload.BaseManifestID != "vmw-full-1" || incPayload.BaseManifestKey != incPayload.ParentManifestKey {
		t.Fatalf("base incorrecta: %+v", incPayload)
	}

	// Segundo incremental: el padre es el incremental anterior y la base
	// sigue siendo el full.
	seedVMwarePoint(t, st, "rp-inc", agentID, inst.ID, moref, "tgt-cbt",
		"vm/srv-cbt/2026-12-14/manifest-inc1.json", "vmw-inc-1", "incremental",
		time.Now().UTC().Add(-1*time.Hour))
	if err := st.Update(t.Context(), func(s *store.State) error {
		rp := s.RestorePoints["rp-inc"]
		if rp == nil || rp.VMware == nil {
			t.Fatal("el punto incremental no se registró")
		}
		rp.VMware.ParentManifestID = "vmw-full-1"
		rp.VMware.ParentManifestKey = "vm/srv-cbt/2026-12-14/manifest-full.json"
		rp.VMware.BaseManifestID = "vmw-full-1"
		rp.VMware.BaseManifestKey = "vm/srv-cbt/2026-12-14/manifest-full.json"
		rp.VMware.Sequence = 1
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	finishJob(t, st, incResp.JobID)

	status, body = doJSON(t, http.MethodPost, backupURL, adminToken, map[string]any{
		"storage_target_id": "tgt-cbt", "backup_type": "incremental",
	})
	if status != http.StatusAccepted {
		t.Fatalf("incremental sobre incremental: %d %s", status, body)
	}
	var inc2Resp contracts.BackupResponse
	_ = json.Unmarshal(body, &inc2Resp)
	var inc2Payload contracts.BackupVMwareJobPayload
	readJobPayload(t, st, inc2Resp.JobID, &inc2Payload)
	if inc2Payload.ParentManifestID != "vmw-inc-1" {
		t.Fatalf("el padre debería ser el último incremental: %+v", inc2Payload)
	}
	if inc2Payload.BaseManifestID != "vmw-full-1" {
		t.Fatalf("la base debería seguir siendo el full: %+v", inc2Payload)
	}

	// backup_type inválido → 400.
	status, _ = doJSON(t, http.MethodPost, backupURL, adminToken, map[string]any{
		"storage_target_id": "tgt-cbt", "backup_type": "diferencial",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("backup_type inválido: %d", status)
	}

	// Protección de cadena: borrar el full (base/padre de rp-inc) se rechaza.
	status, body = doJSON(t, http.MethodDelete, ts.URL+"/api/v1/admin/restore-points/rp-full", adminToken, nil)
	if status != http.StatusBadRequest {
		t.Fatalf("borrar la base con dependientes: %d %s", status, body)
	}
	var problem struct{ Code string }
	_ = json.Unmarshal(body, &problem)
	if problem.Code != "E_VALIDATION" {
		t.Fatalf("código de problema: %s (%s)", problem.Code, body)
	}

	// El incremental sin descendientes se borra sin obstáculo de cadena
	// (el destino no existe ya en disco: el borrado fallará por otra razón,
	// pero NO por protección de cadena).
	status, body = doJSON(t, http.MethodDelete, ts.URL+"/api/v1/admin/restore-points/rp-inc", adminToken, nil)
	var p2 struct{ Code string }
	_ = json.Unmarshal(body, &p2)
	if p2.Code == "E_VALIDATION" {
		t.Fatalf("borrar un incremental sin descendientes no debe chocar con la cadena: %d %s", status, body)
	}
}

// finishJob marca un job como terminado (éxito) para desbloquear la VM.
func finishJob(t *testing.T, st *store.Memory, jobID string) {
	t.Helper()
	if err := st.Update(t.Context(), func(s *store.State) error {
		if j := s.Jobs[jobID]; j != nil {
			now := time.Now().UTC()
			j.State = store.JobSucceeded
			j.FinishedAt = &now
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// seedStorageTarget registra un destino filesystem (no se contacta con nada
// externo en estas pruebas).
func seedStorageTarget(t *testing.T, st *store.Memory, id string) {
	t.Helper()
	if err := st.Update(t.Context(), func(s *store.State) error {
		s.Storage[id] = &store.StorageTarget{
			ID: id, Name: id, Kind: "filesystem",
			Path:    t.TempDir(),
			Enabled: true, CreatedAt: time.Now().UTC(),
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// seedVMwarePoint registra un punto de restauración VMware.
func seedVMwarePoint(t *testing.T, st *store.Memory, id, agentID, instanceID, moref, targetID,
	manifestKey, manifestID, backupType string, at time.Time) {
	t.Helper()
	if err := st.Update(t.Context(), func(s *store.State) error {
		s.RestorePoints[id] = &store.RestorePoint{
			ID: id, AgentID: agentID, Kind: "vmware", TargetID: targetID,
			SnapshotID: manifestKey, CreatedAt: at, EndTime: at,
			VMware: &store.VMwareBackupMeta{
				InstanceID: instanceID, VMMoRef: moref,
				ManifestID: manifestID, BackupType: backupType,
			},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// readJobPayload lee el payload JSON de un job del store.
func readJobPayload[T any](t *testing.T, st *store.Memory, jobID string, out *T) {
	t.Helper()
	_ = st.View(t.Context(), func(s *store.State) error {
		j := s.Jobs[jobID]
		if j == nil {
			t.Fatalf("job %s no registrado", jobID)
		}
		if err := json.Unmarshal(j.Payload, out); err != nil {
			t.Fatalf("payload de %s ilegible: %v", jobID, err)
		}
		return nil
	})
}

// TestVMwareIncrementalSinCBT: un agente sin la capacidad CBT no puede pedir
// incrementales (el full sigue permitido).
func TestVMwareIncrementalSinCBT(t *testing.T) {
	ts, st := newVMwareTestAPI(t)

	const agentID = "ag-nocbt"
	seedAgentKey(t, st, agentID, "nocbt-key", []string{contracts.CapabilityVMware})
	inst := createVMwareInstance(t, ts, "esxi-nocbt", "http://127.0.0.1:8993/sdk", agentID)
	seedStorageTarget(t, st, "tgt-nocbt")

	backupURL := ts.URL + "/api/v1/admin/vmware/instances/" + inst.ID + "/vms/vm-9/backup"
	status, body := doJSON(t, http.MethodPost, backupURL, adminToken, map[string]any{
		"storage_target_id": "tgt-nocbt", "backup_type": "incremental",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("incremental sin capacidad CBT: %d %s", status, body)
	}

	// El full sigue siendo posible con la capacidad VMware.
	status, body = doJSON(t, http.MethodPost, backupURL, adminToken, map[string]any{
		"storage_target_id": "tgt-nocbt", "backup_type": "full",
	})
	if status != http.StatusAccepted {
		t.Fatalf("full sin capacidad CBT: %d %s", status, body)
	}
}

// Planes programados VMware (fase 9): CRUD, "run now" y resolución de la
// cadena incremental desde el plan.
package control_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
)

func vmwarePlanBody() map[string]any {
	return map[string]any{
		"instance_id":       "", // se rellena en el test
		"vm_moref":          "vm-77",
		"vm_name":           "srv-sql01",
		"backup_type":       "full",
		"consistency_mode":  "snapshot",
		"schedule":          "0 2 * * *",
		"storage_target_id": "tgt-plans",
		"rpo_hours":         12,
	}
}

func TestVMwarePlansCRUD(t *testing.T) {
	ts, st := newVMwareTestAPI(t)
	seedAgentKey(t, st, "ag-plans", "plans-key", []string{contracts.CapabilityVMware, contracts.CapabilityVMwareCBT})
	inst := createVMwareInstance(t, ts, "esxi-plans", "http://127.0.0.1:8994/sdk", "ag-plans")
	seedStorageTarget(t, st, "tgt-plans")

	body := vmwarePlanBody()
	body["instance_id"] = inst.ID

	// Creación con cron válido → 201 y NextRunAt calculado.
	status, bodyRes := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/plans", adminToken, body)
	if status != http.StatusCreated {
		t.Fatalf("crear plan: %d %s", status, bodyRes)
	}
	var plan contracts.VMwarePlanView
	if err := json.Unmarshal(bodyRes, &plan); err != nil {
		t.Fatalf("plan no interpretable: %v", bodyRes)
	}
	if plan.ID == "" || plan.NextRunAt == nil || plan.InstanceName != "esxi-plans" {
		t.Fatalf("plan incompleto: %+v", plan)
	}

	// Cron inválido → 400.
	bad := vmwarePlanBody()
	bad["instance_id"] = inst.ID
	bad["schedule"] = "no-es-cron"
	status, _ = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/plans", adminToken, bad)
	if status != http.StatusBadRequest {
		t.Fatalf("cron inválido: %d", status)
	}

	// backup_type inválido → 400.
	bad = vmwarePlanBody()
	bad["instance_id"] = inst.ID
	bad["backup_type"] = "diferencial"
	status, _ = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/plans", adminToken, bad)
	if status != http.StatusBadRequest {
		t.Fatalf("backup_type inválido: %d", status)
	}

	// Listado.
	status, bodyRes = doJSON(t, http.MethodGet, ts.URL+"/api/v1/admin/vmware/plans", adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("listar planes: %d %s", status, bodyRes)
	}
	var list contracts.VMwarePlanList
	_ = json.Unmarshal(bodyRes, &list)
	if len(list.Items) != 1 {
		t.Fatalf("planes listados: %d", len(list.Items))
	}

	// Run now: job BACKUP_VMWARE con el moref del plan.
	status, bodyRes = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/plans/"+plan.ID, adminToken, nil)
	if status != http.StatusAccepted {
		t.Fatalf("run now: %d %s", status, bodyRes)
	}
	var run contracts.BackupResponse
	_ = json.Unmarshal(bodyRes, &run)
	var payload contracts.BackupVMwareJobPayload
	readJobPayload(t, st, run.JobID, &payload)
	if payload.VMMoRef != "vm-77" || payload.BackupType != "full" {
		t.Fatalf("payload del job programado: %+v", payload)
	}
	// El job lleva el plan que lo lanzó (trazabilidad).
	var jobPlanID string
	_ = st.View(t.Context(), func(s *store.State) error {
		if j := s.Jobs[run.JobID]; j != nil {
			jobPlanID = j.PlanID
		}
		return nil
	})
	if jobPlanID != plan.ID {
		t.Fatalf("job sin plan_id (%q)", jobPlanID)
	}

	// Actualización: pasa a incremental → exige capacidad CBT (la tiene).
	update := vmwarePlanBody()
	update["instance_id"] = inst.ID
	update["backup_type"] = "incremental"
	status, bodyRes = doJSON(t, http.MethodPut, ts.URL+"/api/v1/admin/vmware/plans/"+plan.ID, adminToken, update)
	if status != http.StatusOK {
		t.Fatalf("actualizar plan: %d %s", status, bodyRes)
	}
	_ = json.Unmarshal(bodyRes, &plan)
	if plan.BackupType != "incremental" {
		t.Fatalf("plan no actualizado: %+v", plan)
	}

	// Run now incremental sin padre: el punto previo no existe → 400 clara.
	status, bodyRes = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/plans/"+plan.ID, adminToken, nil)
	if status != http.StatusBadRequest {
		t.Fatalf("run now incremental sin padre: %d %s", status, bodyRes)
	}

	// Eliminación.
	status, _ = doJSON(t, http.MethodDelete, ts.URL+"/api/v1/admin/vmware/plans/"+plan.ID, adminToken, nil)
	if status != http.StatusNoContent {
		t.Fatalf("eliminar plan: %d", status)
	}
	status, bodyRes = doJSON(t, http.MethodGet, ts.URL+"/api/v1/admin/vmware/plans", adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("listar tras borrar: %d", status)
	}
	_ = json.Unmarshal(bodyRes, &list)
	if len(list.Items) != 0 {
		t.Fatalf("el plan no se eliminó: %d restantes", len(list.Items))
	}
}

func TestVMwarePlanIncrementalEncadena(t *testing.T) {
	ts, st := newVMwareTestAPI(t)
	seedAgentKey(t, st, "ag-chain", "chain-key", []string{contracts.CapabilityVMware, contracts.CapabilityVMwareCBT})
	inst := createVMwareInstance(t, ts, "esxi-chain", "http://127.0.0.1:8995/sdk", "ag-chain")
	seedStorageTarget(t, st, "tgt-chain")

	body := vmwarePlanBody()
	body["instance_id"] = inst.ID
	body["storage_target_id"] = "tgt-chain"
	body["backup_type"] = "incremental"
	status, bodyRes := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/plans", adminToken, body)
	if status != http.StatusCreated {
		t.Fatalf("crear plan incremental: %d %s", status, bodyRes)
	}
	var plan contracts.VMwarePlanView
	_ = json.Unmarshal(bodyRes, &plan)

	// Punto previo (full) de la misma VM en el mismo destino.
	seedVMwarePoint(t, st, "rp-base", "ag-chain", inst.ID, "vm-77", "tgt-chain",
		"vm/srv01/base.json", "vmw-base-1", "full", time.Now().UTC().Add(-time.Hour))

	status, bodyRes = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/plans/"+plan.ID, adminToken, nil)
	if status != http.StatusAccepted {
		t.Fatalf("run now incremental con padre: %d %s", status, bodyRes)
	}
	var run contracts.BackupResponse
	_ = json.Unmarshal(bodyRes, &run)
	var payload contracts.BackupVMwareJobPayload
	readJobPayload(t, st, run.JobID, &payload)
	if payload.ParentManifestID != "vmw-base-1" || payload.BaseManifestID != "vmw-base-1" {
		t.Fatalf("cadena del incremental programado: %+v", payload)
	}
	if payload.ParentManifestKey != "vm/srv01/base.json" {
		t.Fatalf("parent_manifest_key: %+v", payload)
	}

	// El plan apunta a un punto incremental hijo: la base debe conservarse.
	seedVMwarePoint(t, st, "rp-inc", "ag-chain", inst.ID, "vm-77", "tgt-chain",
		"vm/srv01/inc1.json", "vmw-inc-1", "incremental", time.Now().UTC())
	if err := st.Update(t.Context(), func(s *store.State) error {
		rp := s.RestorePoints["rp-inc"]
		rp.VMware.ParentManifestID = "vmw-base-1"
		rp.VMware.ParentManifestKey = "vm/srv01/base.json"
		rp.VMware.BaseManifestID = "vmw-base-1"
		rp.VMware.BaseManifestKey = "vm/srv01/base.json"
		rp.VMware.Sequence = 1
		// El último job terminó: el plan puede lanzar el siguiente.
		if j := s.Jobs[run.JobID]; j != nil {
			j.State = store.JobSucceeded
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	status, bodyRes = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/plans/"+plan.ID, adminToken, nil)
	if status != http.StatusAccepted {
		t.Fatalf("segundo incremental: %d %s", status, bodyRes)
	}
	_ = json.Unmarshal(bodyRes, &run)
	readJobPayload(t, st, run.JobID, &payload)
	if payload.ParentManifestID != "vmw-inc-1" || payload.BaseManifestID != "vmw-base-1" {
		t.Fatalf("el segundo incremental debe colgar del hijo y conservar la base: %+v", payload)
	}
}

// TestVMwarePlanRPOAlerta: un plan VMware con RPO vencido y sin punto válido
// abre alerta; al registrar un punto fresco se auto-resuelve. Necesita el
// servidor interno (evaluateRPOAlerts no está exportado): package control.

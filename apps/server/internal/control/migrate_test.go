package control_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/juansoler/bdr/apps/server/internal/control"
	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
	"github.com/juansoler/bdr/packages/logging"
)

func TestMigratePVEToVMwareEnqueueAndCredentials(t *testing.T) {
	pve := fakePVE(t)
	st := store.NewMemory()
	api := control.New(st, adminToken, logging.NewWithWriter(io.Discard, "error"), "test")
	api.Box = testBox(t)
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(ts.Close)

	// Sembrar agente PVE (inicialmente sin capacidad de migración).
	const (
		agentID = "ag-pve-1"
		apiKey  = "pve-agent-key-1"
	)
	seedAgentKey(t, st, agentID, apiKey, nil)

	// Crear instancia Proxmox vinculada al agente.
	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances", adminToken,
		contracts.PVEInstanceRequest{Name: "pve-1", URL: pve.URL, TokenUser: "root@pam", TokenID: "bdr", TokenSecret: "pve-secret"})
	if status != http.StatusCreated {
		t.Fatalf("create pve: %d %s", status, body)
	}
	var pveInst contracts.PVEVMList
	_ = json.Unmarshal(body, &pveInst)

	status, body = doJSON(t, http.MethodPut, ts.URL+"/api/v1/admin/proxmox/instances/"+pveInst.InstanceID, adminToken,
		map[string]any{"agent_id": agentID})
	if status != http.StatusOK {
		t.Fatalf("link agent: %d %s", status, body)
	}

	// Crear instancia VMware destino.
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/instances", adminToken,
		contracts.VMwareInstanceRequest{
			Name: "esxi-dst", URL: "https://127.0.0.1:443/sdk",
			Username: "root", Password: "esxi-password", VerifyTLS: false,
		})
	if status != http.StatusCreated {
		t.Fatalf("create vmware: %d %s", status, body)
	}
	var vmwareInst contracts.VMwareInstanceView
	_ = json.Unmarshal(body, &vmwareInst)

	req := contracts.PVEMigrateRequest{
		TargetKind:       "vmware",
		TargetInstanceID: vmwareInst.ID,
		TargetDatastore:  "datastore1",
		ConsistencyMode:  "shutdown",
		DiskController:   "lsilogicsas",
	}

	// Sin capacidad anunciada → 409 E_AGENT_CAPABILITY.
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances/"+pveInst.InstanceID+"/vms/100/migrate", adminToken, req)
	if status != http.StatusConflict {
		t.Fatalf("expected 409 without capability, got %d %s", status, body)
	}

	// Anunciar capacidad en heartbeat.
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/agent/heartbeat", apiKey, contracts.HeartbeatRequest{
		AgentVersion: "0.26.0",
		Capabilities: []string{contracts.CapabilityMigratePVEVMware},
	})
	if status != http.StatusOK {
		t.Fatalf("heartbeat: %d %s", status, body)
	}

	// Ahora sí encola → 202.
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances/"+pveInst.InstanceID+"/vms/100/migrate", adminToken, req)
	if status != http.StatusAccepted {
		t.Fatalf("migrate enqueue: %d %s", status, body)
	}
	var migResp contracts.PVEMigrateResponse
	_ = json.Unmarshal(body, &migResp)
	if migResp.JobID == "" || migResp.TargetKind != "vmware" {
		t.Fatalf("unexpected migrate response: %+v", migResp)
	}

	// El agente toma el job (lease).
	leased := leaseJobAsAgent(t, ts, apiKey)
	if leased == nil || leased.ID != migResp.JobID || leased.Type != contracts.JobTypeMigratePVEToVMware {
		t.Fatalf("unexpected leased job: %+v", leased)
	}

	// role=source debe ser rechazado (403).
	status, _ = doJSON(t, http.MethodGet, ts.URL+"/api/v1/agent/jobs/"+leased.ID+"/vmware-credentials?role=source", apiKey, nil)
	if status != http.StatusForbidden {
		t.Fatalf("expected 403 for role=source, got %d", status)
	}

	// role=target debe entregar las credenciales de esxi-dst.
	status, body = doJSON(t, http.MethodGet, ts.URL+"/api/v1/agent/jobs/"+leased.ID+"/vmware-credentials?role=target", apiKey, nil)
	if status != http.StatusOK {
		t.Fatalf("expected 200 for role=target, got %d %s", status, body)
	}
	var creds contracts.VMwareCredentials
	_ = json.Unmarshal(body, &creds)
	if creds.InstanceID != vmwareInst.ID || creds.Password != "esxi-password" {
		t.Fatalf("unexpected creds: %+v", creds)
	}
}

func TestMigratePVERelayEndToEnd(t *testing.T) {
	pve := fakePVE(t)
	st := store.NewMemory()
	api := control.New(st, adminToken, logging.NewWithWriter(io.Discard, "error"), "test")
	api.Box = testBox(t)
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(ts.Close)

	const (
		srcAgentID = "ag-pve-src"
		srcKey     = "pve-src-key"
		dstAgentID = "ag-pve-dst"
		dstKey     = "pve-dst-key"
	)
	seedAgentKey(t, st, srcAgentID, srcKey, []string{contracts.CapabilityMigratePVEPVE})
	seedAgentKey(t, st, dstAgentID, dstKey, []string{contracts.CapabilityMigratePVEPVE})

	createPVE := func(name, agID string) string {
		status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances", adminToken,
			contracts.PVEInstanceRequest{Name: name, URL: pve.URL, TokenUser: "root@pam", TokenID: "bdr", TokenSecret: "sec"})
		if status != http.StatusCreated {
			t.Fatalf("create pve: %d %s", status, body)
		}
		var inst contracts.PVEVMList
		_ = json.Unmarshal(body, &inst)
		status, _ = doJSON(t, http.MethodPut, ts.URL+"/api/v1/admin/proxmox/instances/"+inst.InstanceID, adminToken,
			map[string]any{"agent_id": agID})
		if status != http.StatusOK {
			t.Fatalf("link agent: %d", status)
		}
		return inst.InstanceID
	}

	srcPVE := createPVE("pve-src", srcAgentID)
	dstPVE := createPVE("pve-dst", dstAgentID)

	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances/"+srcPVE+"/vms/100/migrate", adminToken,
		contracts.PVEMigrateRequest{
			TargetKind:       "proxmox",
			TargetInstanceID: dstPVE,
			TargetStorage:    "local-lvm",
			ConsistencyMode:  "snapshot",
		})
	if status != http.StatusAccepted {
		t.Fatalf("migrate pve->pve: %d %s", status, body)
	}
	var resp contracts.PVEMigrateResponse
	_ = json.Unmarshal(body, &resp)
	if resp.SessionID == "" || resp.SendJobID == "" || resp.RecvJobID == "" {
		t.Fatalf("unexpected pve->pve response: %+v", resp)
	}

	// Agente incorrecto en push → 403.
	reqWrong, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/agent/migrate-streams/"+resp.SessionID+"/push", bytes.NewReader([]byte("x")))
	reqWrong.Header.Set("Authorization", "Bearer "+dstKey)
	wresp, err := http.DefaultClient.Do(reqWrong)
	if err != nil {
		t.Fatalf("wrong push: %v", err)
	}
	wresp.Body.Close()
	if wresp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for wrong sender, got %d", wresp.StatusCode)
	}

	// Transferencia concurrente push <-> pull de 2 MiB.
	payload := bytes.Repeat([]byte("BDR-RELAY-CHUNK-"), 128*1024)
	var (
		wg       sync.WaitGroup
		pushErr  error
		pushCode int
		gotBytes []byte
		pullErr  error
		pullCode int
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/v1/agent/migrate-streams/"+resp.SessionID+"/push", bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+srcKey)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			pushErr = err
			return
		}
		defer r.Body.Close()
		pushCode = r.StatusCode
	}()
	go func() {
		defer wg.Done()
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/agent/migrate-streams/"+resp.SessionID+"/pull", nil)
		req.Header.Set("Authorization", "Bearer "+dstKey)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			pullErr = err
			return
		}
		defer r.Body.Close()
		pullCode = r.StatusCode
		gotBytes, pullErr = io.ReadAll(r.Body)
	}()
	wg.Wait()

	if pushErr != nil || pushCode != http.StatusOK {
		t.Fatalf("push failed: code=%d err=%v", pushCode, pushErr)
	}
	if pullErr != nil || pullCode != http.StatusOK {
		t.Fatalf("pull failed: code=%d err=%v", pullCode, pullErr)
	}
	if !bytes.Equal(gotBytes, payload) {
		t.Fatalf("relay payload mismatch: got %d bytes, want %d", len(gotBytes), len(payload))
	}

	// Verificar cancelación coordinada de jobs pareja.
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances/"+srcPVE+"/vms/100/migrate", adminToken,
		contracts.PVEMigrateRequest{
			TargetKind:       "proxmox",
			TargetInstanceID: dstPVE,
			TargetStorage:    "local-lvm",
		})
	if status != http.StatusAccepted {
		t.Fatalf("second migrate: %d %s", status, body)
	}
	var resp2 contracts.PVEMigrateResponse
	_ = json.Unmarshal(body, &resp2)

	// Cancelar sendJob → debe cancelar también recvJob (que está pending).
	status, _ = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/jobs/"+resp2.SendJobID+"/cancel", adminToken, nil)
	if status != http.StatusAccepted {
		t.Fatalf("cancel sendJob: %d", status)
	}
	status, body = doJSON(t, http.MethodGet, ts.URL+"/api/v1/admin/jobs/"+resp2.RecvJobID, adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("get recvJob: %d", status)
	}
	var recvJob contracts.JobView
	_ = json.Unmarshal(body, &recvJob)
	if recvJob.State != contracts.JobCanceled {
		t.Fatalf("expected peer recvJob to be canceled, got %s", recvJob.State)
	}
}

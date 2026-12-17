package control_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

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

func TestMigrateVMwareToPVEEnqueueAndCredentials(t *testing.T) {
	pve := fakePVE(t)
	st := store.NewMemory()
	api := control.New(st, adminToken, logging.NewWithWriter(io.Discard, "error"), "test")
	api.Box = testBox(t)
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(ts.Close)

	const (
		vmwAgentID = "ag-vmw-src"
		vmwKey     = "vmw-src-key"
		pveAgentID = "ag-pve-dst2"
		pveKey     = "pve-dst2-key"
	)
	seedAgentKey(t, st, vmwAgentID, vmwKey, []string{contracts.CapabilityVMware, contracts.CapabilityMigrateVMwarePVE})
	seedAgentKey(t, st, pveAgentID, pveKey, []string{contracts.CapabilityMigratePVEPVE})

	// Crear instancia VMware origen vinculada a vmwAgentID.
	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/instances", adminToken,
		contracts.VMwareInstanceRequest{
			Name: "esxi-src", URL: "https://127.0.0.1:443/sdk",
			Username: "root", Password: "esxi-src-password", VerifyTLS: false,
			AgentID: vmwAgentID,
		})
	if status != http.StatusCreated {
		t.Fatalf("create vmware: %d %s", status, body)
	}
	var vmwInst contracts.VMwareInstanceView
	_ = json.Unmarshal(body, &vmwInst)

	// Crear instancia PVE destino vinculada a pveAgentID.
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances", adminToken,
		contracts.PVEInstanceRequest{Name: "pve-dst2", URL: pve.URL, TokenUser: "root@pam", TokenID: "bdr", TokenSecret: "sec"})
	if status != http.StatusCreated {
		t.Fatalf("create pve: %d %s", status, body)
	}
	var pveInst contracts.PVEVMList
	_ = json.Unmarshal(body, &pveInst)
	status, _ = doJSON(t, http.MethodPut, ts.URL+"/api/v1/admin/proxmox/instances/"+pveInst.InstanceID, adminToken,
		map[string]any{"agent_id": pveAgentID})
	if status != http.StatusOK {
		t.Fatalf("link pve agent: %d", status)
	}

	// Disparar migración VMware → Proxmox.
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/instances/"+vmwInst.ID+"/vms/vm-42/migrate", adminToken,
		contracts.VMwareMigrateToPVERequest{
			TargetInstanceID: pveInst.InstanceID,
			TargetStorage:    "local-lvm",
			ConsistencyMode:  "shutdown",
			DiskBus:          "sata",
		})
	if status != http.StatusAccepted {
		t.Fatalf("vmware->pve migrate: %d %s", status, body)
	}
	var migResp contracts.PVEMigrateResponse
	_ = json.Unmarshal(body, &migResp)
	if migResp.SessionID == "" || migResp.SendJobID == "" || migResp.RecvJobID == "" {
		t.Fatalf("unexpected migrate response: %+v", migResp)
	}

	// El worker VMware alquila el job y pide credenciales role=source (target debe fallar con 403).
	leased := leaseJobAsAgent(t, ts, vmwKey)
	if leased == nil || leased.ID != migResp.SendJobID || leased.Type != contracts.JobTypeMigrateVMwareToPVESend {
		t.Fatalf("unexpected leased job: %+v", leased)
	}
	status, _ = doJSON(t, http.MethodGet, ts.URL+"/api/v1/agent/jobs/"+leased.ID+"/vmware-credentials?role=target", vmwKey, nil)
	if status != http.StatusForbidden {
		t.Fatalf("expected 403 for role=target, got %d", status)
	}
	status, body = doJSON(t, http.MethodGet, ts.URL+"/api/v1/agent/jobs/"+leased.ID+"/vmware-credentials?role=source", vmwKey, nil)
	if status != http.StatusOK {
		t.Fatalf("expected 200 for role=source, got %d %s", status, body)
	}
	var creds contracts.VMwareCredentials
	_ = json.Unmarshal(body, &creds)
	if creds.InstanceID != vmwInst.ID || creds.Password != "esxi-src-password" {
		t.Fatalf("unexpected source creds: %+v", creds)
	}
}

func TestMigratePhysicalToPVEAndVMware(t *testing.T) {
	pve := fakePVE(t)
	st := store.NewMemory()
	api := control.New(st, adminToken, logging.NewWithWriter(io.Discard, "error"), "test")
	api.Box = testBox(t)
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(ts.Close)

	const (
		physAgentID = "ag-phys-1"
		physKey     = "phys-key-1"
		pveAgentID  = "ag-pve-dst3"
		pveKey      = "pve-dst3-key"
	)
	seedAgentKey(t, st, physAgentID, physKey, []string{
		contracts.CapabilityMigratePhysicalPVE,
		contracts.CapabilityMigratePhysicalVMware,
	})
	seedAgentKey(t, st, pveAgentID, pveKey, []string{contracts.CapabilityMigratePVEPVE})

	// Crear instancia Proxmox destino y VMware destino.
	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances", adminToken,
		contracts.PVEInstanceRequest{Name: "pve-dst3", URL: pve.URL, TokenUser: "root@pam", TokenID: "bdr", TokenSecret: "sec"})
	if status != http.StatusCreated {
		t.Fatalf("create pve: %d %s", status, body)
	}
	var pveInst contracts.PVEVMList
	_ = json.Unmarshal(body, &pveInst)
	status, _ = doJSON(t, http.MethodPut, ts.URL+"/api/v1/admin/proxmox/instances/"+pveInst.InstanceID, adminToken,
		map[string]any{"agent_id": pveAgentID})
	if status != http.StatusOK {
		t.Fatalf("link pve agent: %d", status)
	}

	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/instances", adminToken,
		contracts.VMwareInstanceRequest{
			Name: "esxi-dst3", URL: "https://127.0.0.1:443/sdk",
			Username: "root", Password: "esxi-p2v-password", VerifyTLS: false,
		})
	if status != http.StatusCreated {
		t.Fatalf("create vmware: %d %s", status, body)
	}
	var vmwInst contracts.VMwareInstanceView
	_ = json.Unmarshal(body, &vmwInst)

	// 1) Físico → Proxmox.
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/agents/"+physAgentID+"/migrate", adminToken,
		contracts.AgentMigrateRequest{
			TargetKind:       "proxmox",
			TargetInstanceID: pveInst.InstanceID,
			TargetStorage:    "local-lvm",
			TargetName:       "phys-pve",
		})
	if status != http.StatusAccepted {
		t.Fatalf("physical->pve migrate: %d %s", status, body)
	}
	var pveResp contracts.PVEMigrateResponse
	_ = json.Unmarshal(body, &pveResp)
	if pveResp.SessionID == "" || pveResp.SendJobID == "" || pveResp.RecvJobID == "" {
		t.Fatalf("unexpected physical->pve response: %+v", pveResp)
	}

	// 2) Físico → VMware.
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/agents/"+physAgentID+"/migrate", adminToken,
		contracts.AgentMigrateRequest{
			TargetKind:       "vmware",
			TargetInstanceID: vmwInst.ID,
			TargetDatastore:  "datastore1",
			DiskController:   "lsilogicsas",
			TargetName:       "phys-vmw",
		})
	if status != http.StatusAccepted {
		t.Fatalf("physical->vmware migrate: %d %s", status, body)
	}
	var vmwResp contracts.PVEMigrateResponse
	_ = json.Unmarshal(body, &vmwResp)
	if vmwResp.JobID == "" || vmwResp.TargetKind != "vmware" {
		t.Fatalf("unexpected physical->vmware response: %+v", vmwResp)
	}

	// Alquilar ambos jobs en physAgentID y verificar credenciales role=target para el de VMware.
	j1 := leaseJobAsAgent(t, ts, physKey)
	j2 := leaseJobAsAgent(t, ts, physKey)
	if j1 == nil || j2 == nil {
		t.Fatalf("expected 2 leased jobs, got %v, %v", j1, j2)
	}
	vmwJobID := vmwResp.JobID
	status, _ = doJSON(t, http.MethodGet, ts.URL+"/api/v1/agent/jobs/"+vmwJobID+"/vmware-credentials?role=source", physKey, nil)
	if status != http.StatusForbidden {
		t.Fatalf("expected 403 for role=source, got %d", status)
	}
	status, body = doJSON(t, http.MethodGet, ts.URL+"/api/v1/agent/jobs/"+vmwJobID+"/vmware-credentials?role=target", physKey, nil)
	if status != http.StatusOK {
		t.Fatalf("expected 200 for role=target, got %d %s", status, body)
	}
	var creds contracts.VMwareCredentials
	_ = json.Unmarshal(body, &creds)
	if creds.InstanceID != vmwInst.ID || creds.Password != "esxi-p2v-password" {
		t.Fatalf("unexpected target creds: %+v", creds)
	}
}

func TestMigrateFailFastOfflineAndBusy(t *testing.T) {
	pve := fakePVE(t)
	st := store.NewMemory()
	api := control.New(st, adminToken, logging.NewWithWriter(io.Discard, "error"), "test")
	api.Box = testBox(t)
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(ts.Close)

	const (
		srcID = "ag-off"
		dstID = "ag-busy"
	)
	seedAgentKey(t, st, srcID, "off-key", []string{contracts.CapabilityMigratePVEPVE})
	seedAgentKey(t, st, dstID, "busy-key", []string{contracts.CapabilityMigratePVEPVE})

	// Poner srcID offline (LastSeenAt hace 1 hora).
	old := time.Now().UTC().Add(-time.Hour)
	_ = st.Update(t.Context(), func(s *store.State) error {
		s.Agents[srcID].LastSeenAt = &old
		return nil
	})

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
	srcPVE := createPVE("pve-off", srcID)
	dstPVE := createPVE("pve-busy", dstID)

	// Origen offline → 409 E_AGENT_OFFLINE.
	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances/"+srcPVE+"/vms/100/migrate", adminToken,
		contracts.PVEMigrateRequest{TargetKind: "proxmox", TargetInstanceID: dstPVE, TargetStorage: "local-lvm"})
	if status != http.StatusConflict || !bytes.Contains(body, []byte("E_AGENT_OFFLINE")) {
		t.Fatalf("expected 409 E_AGENT_OFFLINE, got %d %s", status, body)
	}

	// Volver online a srcID, pero poner un job running en dstID → 409 E_AGENT_BUSY.
	now := time.Now().UTC()
	_ = st.Update(t.Context(), func(s *store.State) error {
		s.Agents[srcID].LastSeenAt = &now
		s.Jobs["busy-job"] = &store.Job{
			ID: "busy-job", Type: contracts.JobTypeBackupVM, State: store.JobRunning,
			AgentID: dstID, CreatedAt: now, UpdatedAt: now,
		}
		return nil
	})
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances/"+srcPVE+"/vms/100/migrate", adminToken,
		contracts.PVEMigrateRequest{TargetKind: "proxmox", TargetInstanceID: dstPVE, TargetStorage: "local-lvm"})
	if status != http.StatusConflict || !bytes.Contains(body, []byte("E_AGENT_BUSY")) {
		t.Fatalf("expected 409 E_AGENT_BUSY, got %d %s", status, body)
	}
}

func TestMigrateSameAgentEnqueuesSingleLocalJob(t *testing.T) {
	pve := fakePVE(t)
	st := store.NewMemory()
	api := control.New(st, adminToken, logging.NewWithWriter(io.Discard, "error"), "test")
	api.Box = testBox(t)
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(ts.Close)

	const agID = "ag-shared"
	const agKey = "shared-key"
	seedAgentKey(t, st, agID, agKey, []string{
		contracts.CapabilityVMware,
		contracts.CapabilityMigrateVMwarePVE,
		contracts.CapabilityMigratePVEPVE,
		contracts.CapabilityMigrateLocal,
	})

	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/instances", adminToken,
		contracts.VMwareInstanceRequest{
			Name: "esxi-shared", URL: "https://127.0.0.1:443/sdk",
			Username: "root", Password: "sec", VerifyTLS: false, AgentID: agID,
		})
	if status != http.StatusCreated {
		t.Fatalf("create vmware: %d %s", status, body)
	}
	var vmwInst contracts.VMwareInstanceView
	_ = json.Unmarshal(body, &vmwInst)

	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances", adminToken,
		contracts.PVEInstanceRequest{Name: "pve-shared", URL: pve.URL, TokenUser: "root@pam", TokenID: "bdr", TokenSecret: "sec"})
	if status != http.StatusCreated {
		t.Fatalf("create pve: %d %s", status, body)
	}
	var pveInst contracts.PVEVMList
	_ = json.Unmarshal(body, &pveInst)
	status, _ = doJSON(t, http.MethodPut, ts.URL+"/api/v1/admin/proxmox/instances/"+pveInst.InstanceID, adminToken,
		map[string]any{"agent_id": agID})
	if status != http.StatusOK {
		t.Fatalf("link pve: %d", status)
	}

	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/vmware/instances/"+vmwInst.ID+"/vms/vm-10/migrate", adminToken,
		contracts.VMwareMigrateToPVERequest{
			TargetInstanceID: pveInst.InstanceID,
			TargetStorage:    "local-lvm",
			TargetName:       "local-vm",
		})
	if status != http.StatusAccepted {
		t.Fatalf("same-agent migrate: %d %s", status, body)
	}
	var resp contracts.PVEMigrateResponse
	_ = json.Unmarshal(body, &resp)
	if resp.JobID == "" || resp.RecvJobID != "" || resp.SessionID != "" {
		t.Fatalf("expected single local job without relay, got %+v", resp)
	}

	leased := leaseJobAsAgent(t, ts, agKey)
	if leased == nil || leased.ID != resp.JobID {
		t.Fatalf("expected leased job %s, got %+v", resp.JobID, leased)
	}
	var payload contracts.MigrateVMwareToPVESendJobPayload
	_ = json.Unmarshal(leased.Payload, &payload)
	if payload.LocalRecv == nil || payload.LocalRecv.TargetStorage != "local-lvm" {
		t.Fatalf("expected LocalRecv payload, got %+v", payload.LocalRecv)
	}
}

func TestMigrateRelayPullTimeoutWhenSenderMissing(t *testing.T) {
	pve := fakePVE(t)
	st := store.NewMemory()
	api := control.New(st, adminToken, logging.NewWithWriter(io.Discard, "error"), "test")
	api.Box = testBox(t)
	api.MigrateRelay = control.NewMigrateRelay()
	api.MigrateRelay.HandshakeTimeout = 100 * time.Millisecond
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(ts.Close)

	seedAgentKey(t, st, "ag-s", "s-key", []string{contracts.CapabilityMigratePVEPVE})
	seedAgentKey(t, st, "ag-r", "r-key", []string{contracts.CapabilityMigratePVEPVE})

	createPVE := func(name, agID string) string {
		_, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances", adminToken,
			contracts.PVEInstanceRequest{Name: name, URL: pve.URL, TokenUser: "root@pam", TokenID: "bdr", TokenSecret: "sec"})
		var inst contracts.PVEVMList
		_ = json.Unmarshal(body, &inst)
		_, _ = doJSON(t, http.MethodPut, ts.URL+"/api/v1/admin/proxmox/instances/"+inst.InstanceID, adminToken,
			map[string]any{"agent_id": agID})
		return inst.InstanceID
	}
	srcPVE := createPVE("pve-s", "ag-s")
	dstPVE := createPVE("pve-r", "ag-r")

	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances/"+srcPVE+"/vms/100/migrate", adminToken,
		contracts.PVEMigrateRequest{TargetKind: "proxmox", TargetInstanceID: dstPVE, TargetStorage: "local-lvm"})
	if status != http.StatusAccepted {
		t.Fatalf("enqueue: %d %s", status, body)
	}
	var resp contracts.PVEMigrateResponse
	_ = json.Unmarshal(body, &resp)

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/agent/migrate-streams/"+resp.SessionID+"/pull", nil)
	req.Header.Set("Authorization", "Bearer r-key")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	r.Body.Close()
	if r.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("expected 504 on missing sender, got %d", r.StatusCode)
	}
}

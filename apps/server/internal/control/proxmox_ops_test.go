package control_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/juansoler/bdr/apps/server/internal/control"
	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
	"github.com/juansoler/bdr/packages/logging"
)

func fakeRichPVE(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api2/json/nodes":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"node": "pve1"}},
			})
		case "/api2/json/cluster/resources":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"vmid": 100, "name": "db01", "node": "pve1", "status": "running", "type": "qemu"},
					{"vmid": 101, "name": "web01", "node": "pve1", "status": "running", "type": "lxc"},
				},
			})
		case "/api2/json/nodes/pve1/qemu/100/config":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"scsi0": "DATA1:vm-100-disk-0,size=32G",
					"net0":  "virtio=AA:BB:CC:DD:EE:01,bridge=vmbr1",
				},
			})
		case "/api2/json/nodes/pve1/lxc/101/config":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"rootfs": "local-zfs:subvol-101-disk-0,size=8G",
					"net0":   "name=eth0,bridge=vmbr0",
				},
			})
		case "/api2/json/nodes/pve1/network":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"iface": "vmbr0", "cidr": "10.0.0.10/24", "bridge_ports": "eno1", "active": 1},
					{"iface": "vmbr1", "cidr": "", "bridge_ports": "eno2", "active": 1},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
}

func leaseAndComplete(t *testing.T, tsURL, agentKey, wantType, state string, result any) contracts.JobView {
	t.Helper()
	status, body := doJSON(t, http.MethodPost, tsURL+"/api/v1/agent/jobs/lease", agentKey, map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("lease (%s): expected 200, got %d %s", wantType, status, body)
	}
	var lr contracts.JobLeaseResponse
	_ = json.Unmarshal(body, &lr)
	if lr.Job == nil || lr.Job.Type != wantType {
		t.Fatalf("leased job = %+v, want type %s", lr.Job, wantType)
	}
	rawRes, _ := json.Marshal(result)
	cStatus, cBody := doJSON(t, http.MethodPost, tsURL+"/api/v1/agent/jobs/"+lr.Job.ID+"/complete", agentKey,
		contracts.JobCompleteRequest{State: state, Result: rawRes, ErrorMessage: func() string {
			if state == store.JobFailed {
				return "simulated failure"
			}
			return ""
		}()})
	if cStatus != http.StatusNoContent {
		t.Fatalf("complete (%s): %d %s", lr.Job.ID, cStatus, cBody)
	}
	return *lr.Job
}

func TestProxmoxOpsBackupAndRestoreBundleFlow(t *testing.T) {
	pveSrc := fakeRichPVE(t)
	defer pveSrc.Close()
	pveDst := fakeRichPVE(t)
	defer pveDst.Close()

	st := store.NewMemory()
	api := control.New(st, adminToken, logging.NewWithWriter(io.Discard, "error"), "test")
	api.Box = testBox(t)
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(ts.Close)

	caps := []string{
		contracts.CapabilityPVEHostConfig,
		contracts.CapabilityMigratePVEPVE,
		contracts.CapabilityMigrateLXCPVE,
	}
	seedAgentKey(t, st, "ag-src", "key-src", caps)
	seedAgentKey(t, st, "ag-dst", "key-dst", caps)
	_, _ = doJSON(t, http.MethodPost, ts.URL+"/api/v1/agent/heartbeat", "key-src", contracts.HeartbeatRequest{AgentVersion: "0.29.1", Capabilities: caps})
	_, _ = doJSON(t, http.MethodPost, ts.URL+"/api/v1/agent/heartbeat", "key-dst", contracts.HeartbeatRequest{AgentVersion: "0.29.1", Capabilities: caps})

	// Storage target
	_ = st.Update(context.Background(), func(s *store.State) error {
		s.Storage["st-1"] = &store.StorageTarget{
			ID: "st-1", Name: "fs-target", Kind: contracts.RepoKindFilesystem, Path: t.TempDir(), Enabled: true,
			RepoReady: true, RepoPasswordEnc: api.Box.MustSeal("repo-pass"),
		}
		return nil
	})

	// Crear instancias origen y destino
	_, b1 := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances", adminToken,
		contracts.PVEInstanceRequest{Name: "pve-src", URL: pveSrc.URL, TokenUser: "root@pam", TokenID: "bdr", TokenSecret: "sec1"})
	var instSrc contracts.PVEVMList
	_ = json.Unmarshal(b1, &instSrc)
	_, _ = doJSON(t, http.MethodPut, ts.URL+"/api/v1/admin/proxmox/instances/"+instSrc.InstanceID, adminToken, map[string]any{"agent_id": "ag-src"})

	_, b2 := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances", adminToken,
		contracts.PVEInstanceRequest{Name: "pve-dst", URL: pveDst.URL, TokenUser: "root@pam", TokenID: "bdr", TokenSecret: "sec2"})
	var instDst contracts.PVEVMList
	_ = json.Unmarshal(b2, &instDst)
	_, _ = doJSON(t, http.MethodPut, ts.URL+"/api/v1/admin/proxmox/instances/"+instDst.InstanceID, adminToken, map[string]any{"agent_id": "ag-dst"})

	// 1. Verificar endpoint /network
	status, body := doJSON(t, http.MethodGet, ts.URL+"/api/v1/admin/proxmox/instances/"+instSrc.InstanceID+"/network", adminToken, nil)
	if status != http.StatusOK || !strings.Contains(string(body), "vmbr1") {
		t.Fatalf("GET /network = %d %s", status, body)
	}

	// 2. Lanzar backup-bundle (host_config + VM 100 + LXC 101)
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances/"+instSrc.InstanceID+"/backup-bundle", adminToken,
		contracts.PVEBackupBundleRequest{
			StorageTargetID:   "st-1",
			IncludeHostConfig: true,
			IncludeSecrets:    true,
			VMIDs:             []int{100, 101},
			ConsistencyMode:   "snapshot",
		})
	if status != http.StatusAccepted {
		t.Fatalf("backup-bundle = %d %s", status, body)
	}
	var op contracts.PVEOperationView
	_ = json.Unmarshal(body, &op)
	if op.TotalSteps != 3 || op.BundleID == "" {
		t.Fatalf("unexpected operation: %+v", op)
	}

	// Paso 1: BACKUP_PVE_HOST (debe ser el único job pendiente; y el agente sin plan asignado debe poder pedir credenciales)
	credStatus, credBody := doJSON(t, http.MethodGet, ts.URL+"/api/v1/agent/repository-credentials?target=st-1", "key-src", nil)
	if credStatus != http.StatusOK {
		t.Fatalf("GET repository-credentials for BACKUP_PVE_HOST = %d %s", credStatus, credBody)
	}
	hostJob := leaseAndComplete(t, ts.URL, "key-src", contracts.JobTypeBackupPVEHost, store.JobSucceeded, contracts.PVEHostBackupResult{
		ManifestID: "m-host", ManifestKey: "backup/pve1/pve-host/manifest-host.json",
		Node: "pve1", PVEVersion: "8.3.0", Bridges: []string{"vmbr0", "vmbr1"}, FilesCount: 10, BytesTotal: 4096,
	})
	var hp contracts.BackupPVEHostJobPayload
	if err := json.Unmarshal(hostJob.Payload, &hp); err != nil || !hp.IncludeSecrets {
		t.Fatalf("leased BACKUP_PVE_HOST payload corrupted: err=%v payload=%s", err, string(hostJob.Payload))
	}
	jStatus, jBody := doJSON(t, http.MethodGet, ts.URL+"/api/v1/admin/jobs/"+hostJob.ID, adminToken, nil)
	if jStatus != http.StatusOK || !strings.Contains(string(jBody), `"include_secrets":true`) {
		t.Fatalf("admin job view corrupted include_secrets: %d %s", jStatus, jBody)
	}
	// Paso 2: BACKUP_VM (100)
	leaseAndComplete(t, ts.URL, "key-src", contracts.JobTypeBackupVM, store.JobSucceeded, map[string]any{
		"manifest_id": "m-100", "manifest_key": "backup/pve1/db01/manifest-100.json", "vmid": 100, "bytes_total": 1024,
	})
	// Paso 3: BACKUP_LXC (101)
	leaseAndComplete(t, ts.URL, "key-src", contracts.JobTypeBackupLXC, store.JobSucceeded, map[string]any{
		"manifest_id": "m-101", "manifest_key": "backup/pve1/web01/manifest-101.json", "vmid": 101, "bytes_total": 512,
	})

	// Verificar bundle completo
	status, body = doJSON(t, http.MethodGet, ts.URL+"/api/v1/admin/proxmox/bundles/"+op.BundleID, adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("get bundle = %d %s", status, body)
	}
	var bView contracts.PVEBundleView
	_ = json.Unmarshal(body, &bView)
	if bView.Status != "complete" || bView.HostRestorePointID == "" || len(bView.Guests) != 2 {
		t.Fatalf("unexpected bundle state: %+v", bView)
	}

	// 3. Restaurar bundle hacia pve-dst (host_config + solo VM 100) con remapeo
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/bundles/"+op.BundleID+"/restore", adminToken,
		contracts.PVERestoreBundleRequest{
			TargetInstanceID:  instDst.InstanceID,
			RestoreHostConfig: true,
			HostLayers:        contracts.DefaultPVEHostRestoreLayers(),
			VMIDs:             []int{100},
			TargetStorage:     "local-lvm",
			StorageMap:        map[string]string{"DATA1": "fast-nvme"},
			BridgeMap:         map[string]string{"vmbr1": "vmbr0"},
			VMIDPolicy:        "preserve_or_auto",
			StartAfter:        false,
			NetLinkDown:       true,
		})
	if status != http.StatusAccepted {
		t.Fatalf("restore bundle = %d %s", status, body)
	}
	var restOp contracts.PVEOperationView
	_ = json.Unmarshal(body, &restOp)
	if restOp.TotalSteps != 2 {
		t.Fatalf("expected 2 steps (host_config + qemu 100), got %d", restOp.TotalSteps)
	}

	credStatus, credBody = doJSON(t, http.MethodGet, ts.URL+"/api/v1/agent/repository-credentials?target=st-1", "key-dst", nil)
	if credStatus != http.StatusOK {
		t.Fatalf("GET repository-credentials for RESTORE_PVE_HOST = %d %s", credStatus, credBody)
	}
	leaseAndComplete(t, ts.URL, "key-dst", contracts.JobTypeRestorePVEHost, store.JobSucceeded, contracts.PVEHostRestoreResult{Node: "pve2"})
	vmJob := leaseAndComplete(t, ts.URL, "key-dst", contracts.JobTypeRestoreVM, store.JobSucceeded, map[string]any{"vmid": 100})
	var vmPayload contracts.RestoreVMJobPayload
	_ = json.Unmarshal(vmJob.Payload, &vmPayload)
	if vmPayload.StorageMap["DATA1"] != "fast-nvme" || vmPayload.BridgeMap["vmbr1"] != "vmbr0" || vmPayload.StartAfterRestore == nil || *vmPayload.StartAfterRestore {
		t.Fatalf("unexpected restore VM payload: %+v", vmPayload)
	}
}

func TestProxmoxOpsMigrateRetryAndCancel(t *testing.T) {
	pveSrc := fakeRichPVE(t)
	defer pveSrc.Close()
	pveDst := fakeRichPVE(t)
	defer pveDst.Close()

	st := store.NewMemory()
	api := control.New(st, adminToken, logging.NewWithWriter(io.Discard, "error"), "test")
	api.Box = testBox(t)
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(ts.Close)

	caps := []string{
		contracts.CapabilityPVEHostConfig,
		contracts.CapabilityMigratePVEPVE,
		contracts.CapabilityMigrateLXCPVE,
	}
	seedAgentKey(t, st, "ag-src", "key-src", caps)
	seedAgentKey(t, st, "ag-dst", "key-dst", caps)
	_, _ = doJSON(t, http.MethodPost, ts.URL+"/api/v1/agent/heartbeat", "key-src", contracts.HeartbeatRequest{AgentVersion: "0.29.1", Capabilities: caps})
	_, _ = doJSON(t, http.MethodPost, ts.URL+"/api/v1/agent/heartbeat", "key-dst", contracts.HeartbeatRequest{AgentVersion: "0.29.1", Capabilities: caps})

	_, b1 := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances", adminToken,
		contracts.PVEInstanceRequest{Name: "pve-src", URL: pveSrc.URL, TokenUser: "root@pam", TokenID: "bdr", TokenSecret: "sec1"})
	var instSrc contracts.PVEVMList
	_ = json.Unmarshal(b1, &instSrc)
	_, _ = doJSON(t, http.MethodPut, ts.URL+"/api/v1/admin/proxmox/instances/"+instSrc.InstanceID, adminToken, map[string]any{"agent_id": "ag-src"})

	_, b2 := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances", adminToken,
		contracts.PVEInstanceRequest{Name: "pve-dst", URL: pveDst.URL, TokenUser: "root@pam", TokenID: "bdr", TokenSecret: "sec2"})
	var instDst contracts.PVEVMList
	_ = json.Unmarshal(b2, &instDst)
	_, _ = doJSON(t, http.MethodPut, ts.URL+"/api/v1/admin/proxmox/instances/"+instDst.InstanceID, adminToken, map[string]any{"agent_id": "ag-dst"})

	// Lanzar migración directa PVE -> PVE (host_config + qemu 100 + lxc 101)
	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances/"+instSrc.InstanceID+"/migrate", adminToken,
		contracts.PVEMigrateHostRequest{
			TargetInstanceID:  instDst.InstanceID,
			IncludeHostConfig: true,
			HostLayers:        contracts.DefaultPVEHostRestoreLayers(),
			AllGuests:         true,
			TargetStorage:     "local-lvm",
		})
	if status != http.StatusAccepted {
		t.Fatalf("migrate = %d %s", status, body)
	}
	var op contracts.PVEOperationView
	_ = json.Unmarshal(body, &op)
	if op.TotalSteps != 3 || op.Steps[0].SessionID == "" || op.Steps[1].SessionID != "" {
		t.Fatalf("expected only first step to have relay session_id upfront, got %+v", op.Steps)
	}

	// Paso 1: host_config send + recv
	leaseAndComplete(t, ts.URL, "key-src", contracts.JobTypeMigratePVEHostSend, store.JobSucceeded, contracts.PVEHostBackupResult{Node: "pve1"})
	leaseAndComplete(t, ts.URL, "key-dst", contracts.JobTypeMigratePVEHostRecv, store.JobSucceeded, contracts.PVEHostRestoreResult{Node: "pve2"})

	// Paso 2: qemu 100 falla en recv -> ContinueOnError avanza al paso 3 (lxc 101)
	leaseAndComplete(t, ts.URL, "key-src", contracts.JobTypeMigratePVESend, store.JobSucceeded, map[string]any{})
	leaseAndComplete(t, ts.URL, "key-dst", contracts.JobTypeMigratePVERecv, store.JobFailed, map[string]any{})

	// Paso 3: lxc 101 éxito -> operación queda "partial"
	leaseAndComplete(t, ts.URL, "key-src", contracts.JobTypeMigrateLXCSend, store.JobSucceeded, contracts.MigrateLXCSendJobResult{})
	leaseAndComplete(t, ts.URL, "key-dst", contracts.JobTypeMigrateLXCRecv, store.JobSucceeded, contracts.MigrateLXCRecvJobResult{TargetVMID: 101})

	status, body = doJSON(t, http.MethodGet, ts.URL+"/api/v1/admin/proxmox/operations/"+op.ID, adminToken, nil)
	_ = json.Unmarshal(body, &op)
	if op.State != "partial" {
		t.Fatalf("expected partial state, got %s", op.State)
	}

	// Reintentar fallidos -> solo re-encola qemu 100
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/operations/"+op.ID+"/retry-failed", adminToken, nil)
	if status != http.StatusAccepted {
		t.Fatalf("retry-failed = %d %s", status, body)
	}
	leaseAndComplete(t, ts.URL, "key-src", contracts.JobTypeMigratePVESend, store.JobSucceeded, map[string]any{})
	leaseAndComplete(t, ts.URL, "key-dst", contracts.JobTypeMigratePVERecv, store.JobSucceeded, contracts.MigratePVERecvJobResult{TargetVMID: 100})

	status, body = doJSON(t, http.MethodGet, ts.URL+"/api/v1/admin/proxmox/operations/"+op.ID, adminToken, nil)
	_ = json.Unmarshal(body, &op)
	if op.State != store.JobSucceeded {
		t.Fatalf("expected succeeded after retry, got %s (%s)", op.State, body)
	}
}

package control

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
)

func doAdminReq(t *testing.T, h http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Authorization", "Bearer admin-secret")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func seedProxmoxHostTestState(t *testing.T, srv *Server, now time.Time) {
	t.Helper()
	err := srv.Store.Update(context.Background(), func(st *store.State) error {
		st.Agents["agent-pve1"] = &store.Agent{
			ID: "agent-pve1", Hostname: "pve-node1", EnrolledAt: now.Add(-time.Hour), LastSeenAt: &now,
		}
		st.Storage["tg-s3"] = &store.StorageTarget{
			ID: "tg-s3", Name: "S3 Lab", Kind: "s3", Enabled: true, RetentionDays: 14,
		}
		st.PVE["pve1"] = &store.PVEInstance{
			ID: "pve1", Name: "PVE Lab", URL: "https://10.0.0.10:8006", AgentID: "agent-pve1",
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed state: %v", err)
	}
}

func TestProxmoxHostBackupRestoreAndRedaction(t *testing.T) {
	srv, now := newTestControlServer(t)
	seedProxmoxHostTestState(t, srv, now)
	h := srv.Handler()

	// 1. Trigger host backup via ProxSave endpoint
	rr := doAdminReq(t, h, http.MethodPost, "/api/v1/admin/proxmox/instances/pve1/host/backup", contracts.PVEHostBackupRequest{
		StorageTargetID: "tg-s3",
		IncludeSecrets:  true,
		CustomPaths:     []string{"/root/scripts"},
		ExcludePatterns: []string{"*.tmp"},
		AgePublicKey:    "age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p",
		LocalCopyPath:   "/var/backups/proxsave",
	})
	if rr.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rr.Code, rr.Body.String())
	}
	var bResp contracts.BackupResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &bResp); err != nil {
		t.Fatalf("decode BackupResponse: %v", err)
	}

	// Verify job payload and simulate completion recording restore point
	_ = srv.Store.Update(context.Background(), func(st *store.State) error {
		j := st.Jobs[bResp.JobID]
		if j == nil || j.Type != contracts.JobTypeBackupPVEHost {
			t.Fatalf("unexpected job: %+v", j)
		}
		var pl contracts.BackupPVEHostJobPayload
		if err := json.Unmarshal(j.Payload, &pl); err != nil {
			t.Fatal(err)
		}
		if pl.AgePublicKey == "" || len(pl.CustomPaths) != 1 || pl.LocalCopyPath != "/var/backups/proxsave" {
			t.Fatalf("unexpected BackupPVEHostJobPayload: %+v", pl)
		}
		resBytes, _ := json.Marshal(contracts.PVEHostBackupResult{
			ManifestID:    "pve-host-pve1-1",
			ManifestKey:   "pve-host/pve1/manifest.json",
			ArchiveSHA256: "deadbeef",
			Node:          "pve1",
			Engine:        "proxsave",
			Encrypted:     true,
			FilesCount:    42,
			BytesTotal:    102400,
		})
		j.State = store.JobSucceeded
		j.Result = resBytes
		srv.recordPVEHostRestorePoint(st, j, now)
		return nil
	})

	// 2. List host restore points
	rr = doAdminReq(t, h, http.MethodGet, "/api/v1/admin/proxmox/instances/pve1/host/restore-points", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var rpList contracts.VMRestorePointList
	if err := json.Unmarshal(rr.Body.Bytes(), &rpList); err != nil {
		t.Fatal(err)
	}
	if len(rpList.Items) != 1 || rpList.Items[0].Kind != "pve_host" {
		t.Fatalf("expected 1 pve_host restore point, got %+v", rpList.Items)
	}
	rpID := rpList.Items[0].ID

	// 3. Trigger SAFE host restore with age_secret_key and verify redaction vs agent view
	secretKey := "AGE-SECRET-KEY-1QQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQ"
	rr = doAdminReq(t, h, http.MethodPost, "/api/v1/admin/proxmox/host/restore", contracts.PVEHostRestoreRequest{
		TargetInstanceID: "pve1",
		RestorePointID:   rpID,
		Layers:           contracts.DefaultPVEHostRestoreLayers(),
		AgeSecretKey:     secretKey,
		DryRun:           true,
	})
	if rr.Code != http.StatusAccepted {
		t.Fatalf("expected 202 on restore, got %d: %s", rr.Code, rr.Body.String())
	}
	var rResp contracts.BackupResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &rResp); err != nil {
		t.Fatal(err)
	}

	_ = srv.Store.View(context.Background(), func(st *store.State) error {
		j := st.Jobs[rResp.JobID]
		if j == nil {
			t.Fatal("restore job missing")
		}
		adminV := jobView(j)
		if strings.Contains(string(adminV.Payload), secretKey) {
			t.Fatalf("admin jobView leaked age_secret_key: %s", string(adminV.Payload))
		}
		agentV := jobViewForAgent(j)
		if !strings.Contains(string(agentV.Payload), secretKey) {
			t.Fatalf("agent jobViewForAgent must preserve age_secret_key: %s", string(agentV.Payload))
		}
		return nil
	})
}

func TestProxmoxHostPlansCRUDAndScheduler(t *testing.T) {
	srv, now := newTestControlServer(t)
	seedProxmoxHostTestState(t, srv, now)
	h := srv.Handler()

	// Create plan
	rr := doAdminReq(t, h, http.MethodPost, "/api/v1/admin/proxmox/host-plans", contracts.PVEHostPlanRequest{
		Name:            "Backup Host Diario",
		InstanceID:      "pve1",
		StorageTargetID: "tg-s3",
		ScheduleCron:    "0 2 * * *",
		RetentionDays:   30,
		IncludeSecrets:  true,
		CustomPaths:     []string{"/opt/custom"},
		Enabled:         true,
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201 creating plan, got %d: %s", rr.Code, rr.Body.String())
	}
	var created contracts.PVEHostPlanView
	if err := json.Unmarshal(rr.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	// List plans
	rr = doAdminReq(t, h, http.MethodGet, "/api/v1/admin/proxmox/host-plans", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 listing plans, got %d", rr.Code)
	}
	var list contracts.PVEHostPlanList
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil || len(list.Items) != 1 {
		t.Fatalf("expected 1 plan, got %+v (err=%v)", list, err)
	}

	// Update plan
	rr = doAdminReq(t, h, http.MethodPut, "/api/v1/admin/proxmox/host-plans/"+created.ID, contracts.PVEHostPlanRequest{
		Name:            "Backup Host Cada 6h",
		InstanceID:      "pve1",
		StorageTargetID: "tg-s3",
		ScheduleCron:    "0 */6 * * *",
		RetentionDays:   14,
		Enabled:         true,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 updating plan, got %d: %s", rr.Code, rr.Body.String())
	}

	// Run Now
	rr = doAdminReq(t, h, http.MethodPost, "/api/v1/admin/proxmox/host-plans/"+created.ID+"/run", nil)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("expected 202 running plan, got %d: %s", rr.Code, rr.Body.String())
	}

	// Force NextRunAt into the past and run scheduler tick
	_ = srv.Store.Update(context.Background(), func(st *store.State) error {
		st.PVEHostPlans[created.ID].NextRunAt = now.Add(-time.Minute)
		return nil
	})
	srv.runSchedulerTick(context.Background())

	_ = srv.Store.View(context.Background(), func(st *store.State) error {
		p := st.PVEHostPlans[created.ID]
		if !p.NextRunAt.After(now) {
			t.Fatalf("expected NextRunAt to advance after now (%v), got %v", now, p.NextRunAt)
		}
		if p.LastJobID == "" || p.LastJobState != store.JobPending {
			t.Fatalf("expected LastJobID/LastJobState updated, got id=%q state=%q", p.LastJobID, p.LastJobState)
		}
		j := st.Jobs[p.LastJobID]
		if j == nil || j.Trigger != "schedule" || j.Type != contracts.JobTypeBackupPVEHost {
			t.Fatalf("expected scheduled BACKUP_PVE_HOST job, got %+v", j)
		}
		return nil
	})

	// Delete plan
	rr = doAdminReq(t, h, http.MethodDelete, "/api/v1/admin/proxmox/host-plans/"+created.ID, nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("expected 204 deleting plan, got %d", rr.Code)
	}
}

package control_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/control"
	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
	"github.com/juansoler/bdr/packages/logging"
)

func TestProxmoxP2VRestoreFromImagePoint(t *testing.T) {
	st := store.NewMemory()
	api := control.New(st, adminToken, logging.NewWithWriter(io.Discard, "error"), "test")
	api.Box = testBox(t)
	ts := httptest.NewServer(api.Handler())
	t.Cleanup(ts.Close)

	now := time.Now().UTC()
	invBytes, _ := json.Marshal(contracts.Inventory{
		CollectedAt: now,
		Hostname:    "win11-pc",
		OSFamily:    "windows",
		CPUCores:    16, // se acota por defecto a 8 si no se especifica
		RAMMB:       8192,
	})
	_ = st.Update(context.Background(), func(s *store.State) error {
		s.Agents["ag-pve"] = &store.Agent{
			ID: "ag-pve", Hostname: "pve-node", OSFamily: "linux", EnrolledAt: now, LastSeenAt: &now,
		}
		s.Agents["ag-win"] = &store.Agent{
			ID: "ag-win", Hostname: "win11-pc", OSFamily: "windows", EnrolledAt: now, LastSeenAt: &now,
			Inventory: invBytes,
		}
		s.Storage["tg-1"] = &store.StorageTarget{
			ID: "tg-1", Name: "minio", Kind: "s3", Endpoint: "127.0.0.1:9000", Bucket: "bdr", Enabled: true,
		}
		s.RestorePoints["rp-img-1"] = &store.RestorePoint{
			ID: "rp-img-1", AgentID: "ag-win", Kind: "image", TargetID: "tg-1",
			SnapshotID: "backup/win11-pc/2026-12-01/image/manifest-1.json",
			SizeBytes:  50 << 30, CreatedAt: now, StartTime: now, EndTime: now,
		}
		return nil
	})

	pve := fakePVE(t)
	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/instances", adminToken,
		contracts.PVEInstanceRequest{Name: "pve-lab", URL: pve.URL, TokenUser: "root@pam", TokenID: "bdr", TokenSecret: "s3cret"})
	if status != http.StatusCreated {
		t.Fatalf("crear instancia: %d %s", status, body)
	}
	var created contracts.PVEVMList
	_ = json.Unmarshal(body, &created)

	// Vincular agente del nodo PVE.
	status, body = doJSON(t, http.MethodPut, ts.URL+"/api/v1/admin/proxmox/instances/"+created.InstanceID, adminToken,
		contracts.PVEInstanceRequest{AgentID: "ag-pve"})
	if status != http.StatusOK {
		t.Fatalf("vincular agente: %d %s", status, body)
	}

	// GET /instances debe devolver agent_id para que el panel habilite el botón P2V.
	status, body = doJSON(t, http.MethodGet, ts.URL+"/api/v1/admin/proxmox/instances", adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("listar instancias: %d %s", status, body)
	}
	var list struct {
		Items []contracts.PVEVMList `json:"items"`
	}
	_ = json.Unmarshal(body, &list)
	if len(list.Items) != 1 || list.Items[0].AgentID != "ag-pve" {
		t.Fatalf("agent_id ausente en listado de instancias: %+v", list.Items)
	}

	// in_place sobre kind=image debe rechazarse con 400.
	status, _ = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/restore", adminToken,
		contracts.RestoreVMRequest{
			RestorePointID:   "rp-img-1",
			TargetInstanceID: created.InstanceID,
			Mode:             "in_place",
			TargetVMID:       105,
		})
	if status != http.StatusBadRequest {
		t.Fatalf("esperaba 400 para in_place sobre kind=image, got %d", status)
	}

	// mode=new sobre kind=image crea job RESTORE_VM en ag-pve con defaults del inventario.
	linkDown := true
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/proxmox/restore", adminToken,
		contracts.RestoreVMRequest{
			RestorePointID:   "rp-img-1",
			TargetInstanceID: created.InstanceID,
			Mode:             "new",
			TargetStorage:    "local-zfs",
			TargetName:       "win11-p2v",
			DiskBus:          "sata",
			NetLinkDown:      &linkDown,
		})
	if status != http.StatusAccepted {
		t.Fatalf("P2V restore: %d %s", status, body)
	}
	var resp contracts.BackupResponse
	_ = json.Unmarshal(body, &resp)

	status, body = doJSON(t, http.MethodGet, ts.URL+"/api/v1/admin/jobs/"+resp.JobID, adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("get job: %d %s", status, body)
	}
	var job contracts.JobView
	_ = json.Unmarshal(body, &job)
	if job.Type != contracts.JobTypeRestoreVM || job.AgentID != "ag-pve" {
		t.Fatalf("job inesperado: type=%q agent=%q", job.Type, job.AgentID)
	}
	var payload contracts.RestoreVMJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		t.Fatalf("payload: %v", err)
	}
	if payload.Mode != "new" || payload.TargetStorage != "local-zfs" || payload.DiskBus != "sata" {
		t.Fatalf("payload P2V inesperado: %+v", payload)
	}
	if payload.Cores != 8 || payload.MemoryMiB != 8192 {
		t.Fatalf("defaults de inventario inesperados: cores=%d mem=%d", payload.Cores, payload.MemoryMiB)
	}
	if payload.NetLinkDown == nil || !*payload.NetLinkDown {
		t.Fatalf("NetLinkDown debía propagarse como true: %v", payload.NetLinkDown)
	}
}

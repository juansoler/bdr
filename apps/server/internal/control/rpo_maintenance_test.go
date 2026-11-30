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

	"github.com/juansoler/bdr/apps/server/internal/secrets"
	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
)

func newTestControlServer(t *testing.T) (*Server, time.Time) {
	t.Helper()
	st := store.NewMemory()
	t.Cleanup(func() { _ = st.Close() })
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	srv := New(st, "admin-secret", nil, "0.17.0")
	srv.Now = func() time.Time { return now }
	box, err := secrets.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	srv.Box = box
	return srv, now
}

func TestRPOBreachAndAutoResolve(t *testing.T) {
	srv, baseNow := newTestControlServer(t)
	now := baseNow
	srv.Now = func() time.Time { return now }

	enrolled := now.Add(-10 * time.Hour)
	_ = srv.Store.Update(context.Background(), func(st *store.State) error {
		st.Agents["a1"] = &store.Agent{
			ID: "a1", Hostname: "srv-db", EnrolledAt: enrolled, LastSeenAt: &now,
		}
		st.Plans["p1"] = &store.Plan{
			ID: "p1", Name: "Diario 4h", Kind: "file", Enabled: true, RPOHours: 4, CreatedAt: enrolled,
		}
		st.Assignments["as1"] = &store.Assignment{
			ID: "as1", PlanID: "p1", TargetType: contracts.TargetAgent, TargetID: "a1", Enabled: true,
		}
		return nil
	})

	// Sin restore points tras 10h (> 4h de RPO): debe levantar rpo_breached y no estar protegido.
	srv.evaluateRPOAlerts(context.Background(), now)

	var prot bool
	var breached int
	var openAlert bool
	_ = srv.Store.View(context.Background(), func(st *store.State) error {
		p, br := srv.agentRPOStatus(st, st.Agents["a1"], now)
		prot = p
		breached = len(br)
		al := st.AlertByKey("rpo-breached:p1:a1")
		openAlert = al != nil && al.State == contracts.AlertOpen
		return nil
	})
	if prot || breached != 1 || !openAlert {
		t.Fatalf("esperaba incumplimiento RPO: prot=%v breached=%d openAlert=%v", prot, breached, openAlert)
	}

	// Entra un snapshot válido reciente: pasa a protegido y auto-resuelve la alerta.
	rpTime := now.Add(-30 * time.Minute)
	_ = srv.Store.Update(context.Background(), func(st *store.State) error {
		st.RestorePoints["rp1"] = &store.RestorePoint{
			ID: "rp1", AgentID: "a1", PlanID: "p1", Kind: "file",
			CreatedAt: rpTime, EndTime: rpTime, ErrorCount: 0,
		}
		return nil
	})
	srv.evaluateRPOAlerts(context.Background(), now)

	var resolved bool
	_ = srv.Store.View(context.Background(), func(st *store.State) error {
		p, br := srv.agentRPOStatus(st, st.Agents["a1"], now)
		prot = p
		breached = len(br)
		al := st.AlertByKey("rpo-breached:p1:a1")
		resolved = al == nil || al.State == contracts.AlertResolved
		return nil
	})
	if !prot || breached != 0 || !resolved {
		t.Fatalf("esperaba recuperación RPO: prot=%v breached=%d resolved=%v", prot, breached, resolved)
	}
}

func TestMaintenanceEndpointAndGroupInheritance(t *testing.T) {
	srv, now := newTestControlServer(t)
	_ = srv.Store.Update(context.Background(), func(st *store.State) error {
		st.Agents["a1"] = &store.Agent{ID: "a1", Hostname: "node-01", EnrolledAt: now}
		st.Groups["g1"] = &store.Group{ID: "g1", Name: "Proxmox Cluster", MemberIDs: []string{"a1"}, CreatedAt: now}
		return nil
	})

	h := srv.Handler()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/groups/g1/maintenance",
		strings.NewReader(`{"duration_minutes":120,"reason":"Parcheo kernel"}`))
	req.Header.Set("Authorization", "Bearer admin-secret")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// El agente miembro hereda el modo mantenimiento del grupo.
	var view contracts.AgentView
	_ = srv.Store.View(context.Background(), func(st *store.State) error {
		view = srv.agentView(st, st.Agents["a1"], now)
		return nil
	})
	if !view.InMaintenance || !strings.Contains(view.MaintenanceReason, "Parcheo kernel") {
		t.Fatalf("herencia de mantenimiento falló: %+v", view)
	}
}

func TestBuildWebhookPayloadFormats(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	settings := store.Settings{
		EnvironmentName: "Prod",
		WebhookURL:      "https://api.telegram.org/bot123/sendMessage?chat_id=-100999",
	}
	alert := contracts.AlertView{
		ID: "al1", Key: "k1", Severity: contracts.SeverityCritical,
		Title: "Backup fallido", Detail: "disco lleno", AgentID: "srv-01",
	}

	for _, f := range []string{"generic", "slack", "discord", "telegram", "teams", "ntfy"} {
		if !validWebhookFormat(f) {
			t.Fatalf("formato %s debería ser válido", f)
		}
		body, ct, hdr := buildWebhookPayload(f, settings, alert, now)
		if len(body) == 0 {
			t.Fatalf("formato %s devolvió body vacío", f)
		}
		if f == "ntfy" {
			if !strings.HasPrefix(ct, "text/plain") || hdr["Priority"] != "urgent" {
				t.Fatalf("ntfy mal formado: ct=%s hdr=%v", ct, hdr)
			}
			continue
		}
		var parsed map[string]any
		if err := json.Unmarshal(body, &parsed); err != nil {
			t.Fatalf("formato %s no es JSON válido: %v (%s)", f, err, string(body))
		}
		if f == "telegram" && parsed["chat_id"] != "-100999" {
			t.Fatalf("telegram no extrajo chat_id de la URL: %v", parsed)
		}
	}
}

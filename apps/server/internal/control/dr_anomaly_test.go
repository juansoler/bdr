package control

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/pki"
	"github.com/juansoler/bdr/apps/server/internal/store"
)

func TestBackupAnomalyDetectionAndPinProtection(t *testing.T) {
	srv, now := newTestControlServer(t)
	_ = srv.Store.Update(context.Background(), func(st *store.State) error {
		st.Agents["a1"] = &store.Agent{ID: "a1", Hostname: "srv-files", EnrolledAt: now.Add(-10 * 24 * time.Hour)}
		for i := 0; i < 5; i++ {
			id := fmt.Sprintf("rp%d", i)
			ts := now.Add(-time.Duration(5-i) * 24 * time.Hour)
			st.RestorePoints[id] = &store.RestorePoint{
				ID: id, AgentID: "a1", PlanID: "p1", Kind: "file",
				CreatedAt: ts, EndTime: ts, Files: 1000, SizeBytes: 10 << 20, ErrorCount: 0,
			}
		}
		return nil
	})

	// Nuevo snapshot con caída brusca (>40%) de archivos: de 1000 a 300.
	var notif *notifPayload
	_ = srv.Store.Update(context.Background(), func(st *store.State) error {
		rp := &store.RestorePoint{
			ID: "rp_bad", AgentID: "a1", PlanID: "p1", Kind: "file",
			CreatedAt: now, EndTime: now, Files: 300, SizeBytes: 10 << 20, ErrorCount: 0,
		}
		st.RestorePoints[rp.ID] = rp
		notif = srv.evaluateBackupAnomaly(st, rp, now)
		return nil
	})
	if notif == nil || notif.Kind != "backup_anomaly" {
		t.Fatalf("esperaba alerta backup_anomaly, obtuve: %+v", notif)
	}

	// Verificar que los 5 snapshots sanos previos quedaron protegidos con PinProtected.
	_ = srv.Store.View(context.Background(), func(st *store.State) error {
		for i := 0; i < 5; i++ {
			id := fmt.Sprintf("rp%d", i)
			if !st.RestorePoints[id].PinProtected {
				t.Errorf("%s debería tener PinProtected=true", id)
			}
		}
		if st.AlertByKey("backup-anomaly:p1:a1") == nil {
			t.Error("no se registró la alerta backup_anomaly en el store")
		}
		return nil
	})
}

func TestDRExportAndRestorePreservesCAAndState(t *testing.T) {
	src, _ := newTestControlServer(t)
	ca, err := pki.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src.CA = ca
	src.CertFingerprint = ca.Fingerprint()
	_ = src.Store.Update(context.Background(), func(st *store.State) error {
		st.Agents["a-dr"] = &store.Agent{ID: "a-dr", Hostname: "prod-01"}
		return nil
	})

	// 1. Exportar bundle cifrado.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/system/dr-export",
		strings.NewReader(`{"passphrase":"super-secret-dr-passphrase"}`))
	req.Header.Set("Authorization", "Bearer admin-secret")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	src.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dr-export status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var bundle DRBundle
	if err := json.Unmarshal(rec.Body.Bytes(), &bundle); err != nil {
		t.Fatal(err)
	}

	// 2. Restaurar en un servidor destino limpio.
	dst, _ := newTestControlServer(t)
	dstDir := t.TempDir()
	dstCA, _ := pki.LoadOrCreate(dstDir)
	dst.CA = dstCA

	body, _ := json.Marshal(map[string]any{
		"passphrase": "super-secret-dr-passphrase",
		"bundle":     bundle,
	})
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/admin/system/dr-restore", bytes.NewReader(body))
	req2.Header.Set("Authorization", "Bearer admin-secret")
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	dst.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("dr-restore status = %d, body = %s", rec2.Code, rec2.Body.String())
	}

	if dst.CertFingerprint != src.CertFingerprint {
		t.Fatalf("CA fingerprint no restaurado: got %s want %s", dst.CertFingerprint, src.CertFingerprint)
	}
	var hasAgent bool
	_ = dst.Store.View(context.Background(), func(st *store.State) error {
		hasAgent = st.Agents["a-dr"] != nil && st.Agents["a-dr"].Hostname == "prod-01"
		return nil
	})
	if !hasAgent {
		t.Fatal("el estado restaurado no contiene el agente a-dr")
	}
}

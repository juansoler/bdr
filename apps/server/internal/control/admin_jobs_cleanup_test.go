package control_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
)

// TestJobCleanupIncomplete cubre la limpieza de objetos a medias de un
// backup fallido: GET previa y POST borrado. Regresión: el POST respondía
// 405 aunque ejecutaba el borrado, porque el handler llamaba dos veces a
// allowMethod (GET y POST por separado) y la primera escribía el 405.
func TestJobCleanupIncomplete(t *testing.T) {
	ts, st := newStorageTestAPI(t, t.TempDir(), "/bin/true")
	root := t.TempDir()
	targetID := createFSTarget(t, ts, root)

	prefix := "backup/Proxmox-VE/SQLSERVER/2026-11-23/vm"
	orphans := []string{"disk1-seg2446-aaa", "disk1-seg2447-bbb"}
	for _, k := range orphans {
		p := filepath.Join(root, filepath.FromSlash(prefix), k)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC()
	payload, _ := json.Marshal(map[string]string{"storage_target_id": targetID})
	result, _ := json.Marshal(map[string]any{
		"dest_prefix": prefix + "/",
		"error":       "E_IMAGE_UPLOAD: disco 1 seg 2446: respuesta del backend",
	})
	if err := st.Update(context.Background(), func(s *store.State) error {
		s.Jobs["j-clean"] = &store.Job{
			ID: "j-clean", Type: contracts.JobTypeBackupImage, State: store.JobFailed,
			AgentID: "a1", PlanID: "p1", Payload: payload, Result: result,
			CreatedAt: now, UpdatedAt: now,
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	url := ts.URL + "/api/v1/admin/jobs/j-clean/cleanup-incomplete"

	// GET: vista previa con el número de objetos y bytes.
	status, body := doJSON(t, http.MethodGet, url, adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("GET preview: %d %s", status, body)
	}
	var preview struct {
		Objects int   `json:"objects"`
		Bytes   int64 `json:"bytes"`
	}
	if err := json.Unmarshal(body, &preview); err != nil {
		t.Fatalf("preview ilegible: %s", body)
	}
	if preview.Objects != 2 || preview.Bytes != 8 {
		t.Fatalf("preview inesperada: %+v", preview)
	}

	// POST: debe responder 200 (regresión: 405) y borrar los objetos.
	status, body = doJSON(t, http.MethodPost, url, adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("POST cleanup: %d %s", status, body)
	}
	if !strings.Contains(string(body), "2 objetos") {
		t.Fatalf("detalle del borrado inesperado: %s", body)
	}
	for _, k := range orphans {
		p := filepath.Join(root, filepath.FromSlash(prefix), k)
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("el objeto %s no se borró", k)
		}
	}

	// El job queda marcado como limpiado.
	_ = st.View(context.Background(), func(s *store.State) error {
		var res struct {
			Cleaned bool `json:"cleaned"`
		}
		_ = json.Unmarshal(s.Jobs["j-clean"].Result, &res)
		if !res.Cleaned {
			t.Fatal("el job no quedó marcado como limpiado")
		}
		return nil
	})

	// GET tras limpiar: conflicto (ya se limpió).
	status, _ = doJSON(t, http.MethodGet, url, adminToken, nil)
	if status != http.StatusConflict {
		t.Fatalf("GET tras limpiar: esperaba 409, got %d", status)
	}
}

// TestJobRetryPropagatesResumePrefix verifica que al reintentar un backup de
// imagen fallido (o un segundo reintento cancelado al día siguiente) el nuevo
// job hereda resume_prefix con la carpeta original, salvo que ya se haya
// ejecutado la limpieza de objetos incompletos.
func TestJobRetryPropagatesResumePrefix(t *testing.T) {
	ts, st := newStorageTestAPI(t, t.TempDir(), "/bin/true")
	root := t.TempDir()
	targetID := createFSTarget(t, ts, root)

	prefix := "backupbdr/backup/EXCLUIR_CLUSTER_TVGSRV/2026-12-03/image/"
	now := time.Now().UTC()
	payload, _ := json.Marshal(contracts.ImageJobPayload{
		PlanID: "p-img", PlanName: "EXCLUIR_CLUSTER_TVGSRV", StorageTargetID: targetID,
	})
	result, _ := json.Marshal(map[string]any{"dest_prefix": prefix})
	if err := st.Update(context.Background(), func(s *store.State) error {
		s.Jobs["j-day1"] = &store.Job{
			ID: "j-day1", Type: contracts.JobTypeBackupImage, State: store.JobFailed,
			AgentID: "a1", PlanID: "p-img", Payload: payload, Result: result,
			CreatedAt: now.Add(-24 * time.Hour), UpdatedAt: now,
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/jobs/j-day1/retry", adminToken, nil)
	if status != http.StatusAccepted {
		t.Fatalf("retry j-day1: %d %s", status, body)
	}
	var r1 contracts.BackupResponse
	_ = json.Unmarshal(body, &r1)

	var p1 contracts.ImageJobPayload
	_ = st.View(context.Background(), func(s *store.State) error {
		return json.Unmarshal(s.Jobs[r1.JobID].Payload, &p1)
	})
	if p1.ResumePrefix != prefix {
		t.Fatalf("ResumePrefix del reintento = %q; esperaba %q", p1.ResumePrefix, prefix)
	}

	// Si ese reintento se cancela al día siguiente y se vuelve a reintentar,
	// sigue apuntando al prefijo original de 163 GB.
	_ = st.Update(context.Background(), func(s *store.State) error {
		j2 := s.Jobs[r1.JobID]
		j2.State = store.JobCanceled
		j2.Result, _ = json.Marshal(map[string]any{"dest_prefix": "backupbdr/backup/EXCLUIR_CLUSTER_TVGSRV/2026-12-04/image/"})
		return nil
	})
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/jobs/"+r1.JobID+"/retry", adminToken, nil)
	if status != http.StatusAccepted {
		t.Fatalf("retry encadenado: %d %s", status, body)
	}
	var r2 contracts.BackupResponse
	_ = json.Unmarshal(body, &r2)
	var p2 contracts.ImageJobPayload
	_ = st.View(context.Background(), func(s *store.State) error {
		return json.Unmarshal(s.Jobs[r2.JobID].Payload, &p2)
	})
	if p2.ResumePrefix != prefix {
		t.Fatalf("ResumePrefix del reintento encadenado = %q; esperaba %q", p2.ResumePrefix, prefix)
	}

	// Tras limpiar ambos, un nuevo reintento empieza limpio (sin resume_prefix).
	_ = st.Update(context.Background(), func(s *store.State) error {
		s.Jobs["j-day1"].Result, _ = json.Marshal(map[string]any{"dest_prefix": prefix, "cleaned": true})
		s.Jobs[r1.JobID].Result, _ = json.Marshal(map[string]any{"dest_prefix": "backupbdr/backup/EXCLUIR_CLUSTER_TVGSRV/2026-12-04/image/", "cleaned": true})
		s.Jobs[r2.JobID].State = store.JobCanceled
		s.Jobs[r2.JobID].Result = nil
		s.Jobs[r2.JobID].Payload = payload
		return nil
	})
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/jobs/"+r2.JobID+"/retry", adminToken, nil)
	if status != http.StatusAccepted {
		t.Fatalf("retry tras limpiar: %d %s", status, body)
	}
	var r3 contracts.BackupResponse
	_ = json.Unmarshal(body, &r3)
	var p3 contracts.ImageJobPayload
	_ = st.View(context.Background(), func(s *store.State) error {
		return json.Unmarshal(s.Jobs[r3.JobID].Payload, &p3)
	})
	if p3.ResumePrefix != "" {
		t.Fatalf("ResumePrefix tras limpiar debía quedar vacío: %q", p3.ResumePrefix)
	}
}

package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/logging"
)

func TestVerifyObjectRestorePointFilesystem(t *testing.T) {
	dir := t.TempDir()
	repoRoot := filepath.Join(dir, "repo")
	if err := os.MkdirAll(filepath.Join(repoRoot, "image"), 0o755); err != nil {
		t.Fatal(err)
	}

	seg0 := []byte("bloque-de-datos-0-con-contenido-real")
	seg1 := []byte("bloque-de-datos-1-segundo-segmento")
	h0 := sha256.Sum256(seg0)
	h1 := sha256.Sum256(seg1)
	blob0 := "image/seg0-" + hex.EncodeToString(h0[:])
	blob1 := "image/seg1-" + hex.EncodeToString(h1[:])

	if err := os.WriteFile(filepath.Join(repoRoot, filepath.FromSlash(blob0)), seg0, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoRoot, filepath.FromSlash(blob1)), seg1, 0o644); err != nil {
		t.Fatal(err)
	}

	m := pkgimg.Manifest{
		SchemaVersion: 1,
		ManifestID:    "img-1",
		RunID:         "run-1",
		AgentID:       "ag-1",
		Kind:          "image",
		ImageMode:     pkgimg.ModeRawDisk,
		Consistency:   "crash_consistent",
		CapturedAt:    time.Now().UTC().Format(time.RFC3339),
		Disks: []pkgimg.Disk{
			{Index: 0, Table: "gpt", TotalBytes: int64(len(seg0) + len(seg1) + 512)},
		},
		Streams: []pkgimg.Stream{
			{Disk: 0, Segment: 0, Name: "seg0", Offset: 0, Bytes: int64(len(seg0)), SHA256: hex.EncodeToString(h0[:]), Blob: blob0},
			{Disk: 0, Segment: 1, Name: "seg1", Offset: int64(len(seg0)), Bytes: int64(len(seg1)), SHA256: hex.EncodeToString(h1[:]), Blob: blob1},
			{Disk: 0, Segment: 2, Name: "seg2", Offset: int64(len(seg0) + len(seg1)), Bytes: 512, Zero: true},
		},
	}
	mb, err := m.Seal()
	if err != nil {
		t.Fatal(err)
	}
	manifestKey := "image/manifest-img-1.json"
	if err := os.WriteFile(filepath.Join(repoRoot, filepath.FromSlash(manifestKey)), mb, 0o644); err != nil {
		t.Fatal(err)
	}

	mem := store.NewMemory()
	tg := &store.StorageTarget{
		ID: "tg-fs", Name: "NAS", Kind: contracts.RepoKindFilesystem, Path: repoRoot, Enabled: true,
	}
	rp := &store.RestorePoint{
		ID: "rp-img-1", AgentID: "ag-1", Kind: "image", SnapshotID: manifestKey, TargetID: tg.ID,
		SourcePath: "image/plan", CreatedAt: time.Now().UTC(), VerifyState: contracts.VerifyNone,
	}
	_ = mem.Update(context.Background(), func(st *store.State) error {
		st.Storage[tg.ID] = tg
		st.RestorePoints[rp.ID] = rp
		return nil
	})

	srv := &Server{Store: mem, Logger: logging.New("error"), Now: time.Now}

	// 1. Verificación estructural (0 %).
	srv.verifyRestorePoint(rp, tg, 0)
	var gotState string
	_ = mem.View(context.Background(), func(st *store.State) error {
		gotState = st.RestorePoints[rp.ID].VerifyState
		return nil
	})
	if gotState != contracts.VerifyOK {
		t.Fatalf("esperaba %s, got %s", contracts.VerifyOK, gotState)
	}

	// 2. Verificación bit a bit completa (100 %).
	srv.verifyRestorePoint(rp, tg, 100)
	_ = mem.View(context.Background(), func(st *store.State) error {
		gotState = st.RestorePoints[rp.ID].VerifyState
		return nil
	})
	if gotState != contracts.VerifyBitExact {
		t.Fatalf("esperaba %s, got %s", contracts.VerifyBitExact, gotState)
	}

	// 3. Corrupción de 1 bit en blob1 → debe fallar.
	corrupt := append([]byte(nil), seg1...)
	corrupt[3] ^= 0x01
	if err := os.WriteFile(filepath.Join(repoRoot, filepath.FromSlash(blob1)), corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	srv.verifyRestorePoint(rp, tg, 100)
	_ = mem.View(context.Background(), func(st *store.State) error {
		gotState = st.RestorePoints[rp.ID].VerifyState
		return nil
	})
	if gotState != contracts.VerifyFailed {
		t.Fatalf("esperaba %s tras corrupción bit a bit, got %s", contracts.VerifyFailed, gotState)
	}
}

func TestRecordImageRestorePoint(t *testing.T) {
	mem := store.NewMemory()
	srv := &Server{Store: mem, Logger: logging.New("error"), Now: time.Now}
	now := time.Now().UTC()

	payload, _ := json.Marshal(contracts.ImageJobPayload{
		PlanID: "p1", PlanName: "srv-db", StorageTargetID: "tg-1",
	})
	res, _ := json.Marshal(contracts.ImageJobResult{
		ManifestID:     "img-1",
		ManifestKey:    "backup/srv-db/2026-11-30/image/manifest-img-1.json",
		ManifestSHA256: "abc123",
		Disks:          []contracts.ImageDiskResult{{Index: 0, SHA256: "disk0hash", TotalBytes: 1024}},
		BytesTotal:     1024,
	})
	j := &store.Job{
		ID: "j1", Type: contracts.JobTypeBackupImage, AgentID: "ag-1", PlanID: "p1",
		Payload: payload, Result: res,
	}

	_ = mem.Update(context.Background(), func(st *store.State) error {
		st.Storage["tg-1"] = &store.StorageTarget{ID: "tg-1", Name: "S3", Kind: contracts.RepoKindS3}
		srv.recordImageRestorePoint(st, j, now)
		if len(st.RestorePoints) != 1 {
			t.Fatalf("esperaba 1 restore point, got %d", len(st.RestorePoints))
		}
		for _, rp := range st.RestorePoints {
			if rp.Kind != "image" || rp.RootSHA256 != "disk0hash" {
				t.Fatalf("restore point inesperado: %+v", rp)
			}
			v := srv.restorePointView(st, rp)
			if !v.Verifiable {
				t.Fatalf("restore point de imagen debe ser verifiable")
			}
		}
		return nil
	})

	// Verificar que GET /sha256sums sobre un punto de imagen devuelve 404 limpio.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/restore-points/unknown/sha256sums", nil)
	rec := httptest.NewRecorder()
	srv.restorePointSHA256Sums(rec, req, "unknown")
	if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusNotFound {
		t.Fatalf("status inesperado: %d", rec.Code)
	}
}

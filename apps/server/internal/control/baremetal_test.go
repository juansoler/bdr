package control_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/control"
	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/logging"
)

func TestBareMetalTokenAndRescueSessionFlow(t *testing.T) {
	storageDir := t.TempDir()
	downloadsDir := t.TempDir()

	st := store.NewMemory()
	srv := control.New(st, adminToken, logging.NewWithWriter(io.Discard, "error"), "0.18.0")
	srv.Box = testBox(t)
	srv.DownloadsDir = downloadsDir

	// Crear un manifiesto real sellado en un destino filesystem local.
	m := pkgimg.Manifest{
		SchemaVersion: pkgimg.SchemaVersion,
		ManifestID:    "mf-1",
		RunID:         "run-1",
		AgentID:       "ag-1",
		Host:          pkgimg.Host{Hostname: "srv-erp", OSFamily: "windows", OSVersion: "Server 2022", Arch: "amd64"},
		Kind:          "image",
		ImageMode:     pkgimg.ModeVSSVolumes,
		Consistency:   "crash_consistent",
		CapturedAt:    time.Now().UTC().Format(time.RFC3339),
		Security:      pkgimg.Security{BootMode: "uefi"},
		Disks: []pkgimg.Disk{
			{Index: 0, Table: "gpt", SectorSize: 512, TotalBytes: 4096},
		},
		Streams: []pkgimg.Stream{
			{Disk: 0, Segment: 0, Name: "disk0-seg0000", Offset: 0, Bytes: 4096, Zero: true, State: pkgimg.SegmentCompleted},
		},
	}
	manifestBytes, err := m.Seal()
	if err != nil {
		t.Fatalf("seal manifest: %v", err)
	}
	manifestRel := "backup/srv-erp/2026-12-01/image/manifest-mf-1.json"
	fullManifestPath := filepath.Join(storageDir, filepath.FromSlash(manifestRel))
	if err := os.MkdirAll(filepath.Dir(fullManifestPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(fullManifestPath, manifestBytes, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	now := time.Now().UTC()
	if err := st.Update(context.Background(), func(s *store.State) error {
		s.Storage["tg-fs"] = &store.StorageTarget{
			ID:        "tg-fs",
			Name:      "NAS Local",
			Kind:      contracts.RepoKindFilesystem,
			Path:      storageDir,
			Enabled:   true,
			CreatedAt: now,
		}
		s.RestorePoints["rp-img"] = &store.RestorePoint{
			ID:         "rp-img",
			AgentID:    "ag-1",
			Kind:       "image",
			SnapshotID: manifestRel,
			TargetID:   "tg-fs",
			SourceHost: "srv-erp",
			SourcePath: "image://srv-erp",
			SizeBytes:  4096,
			CreatedAt:  now,
		}
		s.RestorePoints["rp-file"] = &store.RestorePoint{
			ID:         "rp-file",
			AgentID:    "ag-1",
			Kind:       "file",
			SnapshotID: "snap-1",
			SourcePath: "/etc",
			CreatedAt:  now,
		}
		return nil
	}); err != nil {
		t.Fatalf("seed store: %v", err)
	}

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// 1. Punto de archivo rechazado para bare-metal.
	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/restores/bare-metal/tokens", adminToken,
		contracts.BareMetalTokenRequest{RestorePointID: "rp-file"})
	if status != http.StatusBadRequest {
		t.Fatalf("esperaba 400 para punto file, got %d: %s", status, body)
	}

	// 2. Generar código de rescate para el punto de imagen.
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/restores/bare-metal/tokens", adminToken,
		contracts.BareMetalTokenRequest{RestorePointID: "rp-img", TTLMinutes: 60})
	if status != http.StatusCreated {
		t.Fatalf("crear código bare-metal: %d %s", status, body)
	}
	var tokResp contracts.BareMetalTokenResponse
	if err := json.Unmarshal(body, &tokResp); err != nil {
		t.Fatalf("json token: %v", err)
	}
	if !strings.HasPrefix(tokResp.Code, "BDR-") || len(tokResp.Code) != 18 {
		t.Fatalf("formato inesperado de código: %q", tokResp.Code)
	}
	if tokResp.SourceHost != "srv-erp" {
		t.Fatalf("source_host inesperado: %q", tokResp.SourceHost)
	}

	// 3. Canjear el código desde la ISO (probando minúsculas y sin guiones).
	lowerNoDashes := strings.ToLower(strings.ReplaceAll(tokResp.Code, "-", " "))
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/rescue/session", "",
		contracts.RescueSessionRequest{Code: lowerNoDashes, Hostname: "bdr-rescue-live"})
	if status != http.StatusOK {
		t.Fatalf("canjear sesión rescue: %d %s", status, body)
	}
	var sessResp contracts.RescueSessionResponse
	if err := json.Unmarshal(body, &sessResp); err != nil {
		t.Fatalf("json session: %v", err)
	}
	if sessResp.SessionToken == "" || sessResp.ManifestKey != manifestRel {
		t.Fatalf("sesión incompleta: %+v", sessResp)
	}
	if sessResp.Credentials.Kind != contracts.RepoKindFilesystem || sessResp.Credentials.Path != storageDir {
		t.Fatalf("credenciales inesperadas: %+v", sessResp.Credentials)
	}
	parsedManifest, err := pkgimg.UnManifest(sessResp.ManifestRaw)
	if err != nil || parsedManifest.Host.Hostname != "srv-erp" {
		t.Fatalf("manifiesto devuelto inválido: %v", err)
	}

	// 4. Un segundo canje del mismo código debe fallar con 409 (un solo uso).
	status, body = doJSON(t, http.MethodPost, ts.URL+"/api/v1/rescue/session", "",
		contracts.RescueSessionRequest{Code: tokResp.Code})
	if status != http.StatusConflict {
		t.Fatalf("esperaba 409 al reutilizar código, got %d: %s", status, body)
	}

	// 5. Reportar finalización y verificar rastro en auditoría.
	compBody, _ := json.Marshal(contracts.RescueCompleteRequest{
		Status:       "succeeded",
		TargetDisks:  []string{"/dev/nvme0n1"},
		DurationSecs: 42,
	})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/rescue/complete", bytes.NewReader(compBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+sessResp.SessionToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("complete request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("esperaba 204 en complete, got %d", resp.StatusCode)
	}

	status, body = doJSON(t, http.MethodGet, ts.URL+"/api/v1/admin/audit?action=baremetal.restored", adminToken, nil)
	if status != http.StatusOK || !strings.Contains(string(body), "baremetal.restored") {
		t.Fatalf("evento de auditoría baremetal.restored no encontrado: %d %s", status, body)
	}
}

// rescueFixture levanta un servidor con un destino filesystem local que
// contiene el manifiesto dado (sellado tal cual lo haría el agente) y un punto
// de recuperación de imagen que lo señala desde el agente "ag-1". Devuelve el
// servidor de prueba y la ruta del manifiesto en disco.
func rescueFixture(t *testing.T, m pkgimg.Manifest) (*httptest.Server, string) {
	t.Helper()
	storageDir := t.TempDir()
	manifestBytes, err := m.Seal()
	if err != nil {
		t.Fatalf("seal manifest: %v", err)
	}
	manifestRel := "backup/srv-erp/2026-11-30/image/manifest-" + m.ManifestID + ".json"
	if m.ManifestID == "" {
		manifestRel = "backup/srv-erp/2026-11-30/image/manifest-legacy.json"
	}
	fullManifestPath := filepath.Join(storageDir, filepath.FromSlash(manifestRel))
	if err := os.MkdirAll(filepath.Dir(fullManifestPath), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(fullManifestPath, manifestBytes, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	st := store.NewMemory()
	srv := control.New(st, adminToken, logging.NewWithWriter(io.Discard, "error"), "0.18.2")
	srv.Box = testBox(t)
	now := time.Now().UTC()
	if err := st.Update(context.Background(), func(s *store.State) error {
		s.Storage["tg-fs"] = &store.StorageTarget{
			ID: "tg-fs", Name: "NAS Local", Kind: contracts.RepoKindFilesystem,
			Path: storageDir, Enabled: true, CreatedAt: now,
		}
		s.RestorePoints["rp-img"] = &store.RestorePoint{
			ID: "rp-img", AgentID: "ag-1", Kind: "image",
			SnapshotID: manifestRel, TargetID: "tg-fs",
			SourceHost: "srv-erp", SizeBytes: 4096, CreatedAt: now,
		}
		return nil
	}); err != nil {
		t.Fatalf("seed store: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, fullManifestPath
}

func rescueCodeFor(t *testing.T, ts *httptest.Server) string {
	t.Helper()
	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/admin/restores/bare-metal/tokens", adminToken,
		contracts.BareMetalTokenRequest{RestorePointID: "rp-img", TTLMinutes: 60})
	if status != http.StatusCreated {
		t.Fatalf("crear código bare-metal: %d %s", status, body)
	}
	var tokResp contracts.BareMetalTokenResponse
	if err := json.Unmarshal(body, &tokResp); err != nil {
		t.Fatalf("json token: %v", err)
	}
	return tokResp.Code
}

// legacyAgentManifest es el manifiesto tal y como lo sellaba el agente hasta
// 0.18.1: con manifest_id y run_id pero SIN agent_id ni host.
func legacyAgentManifest(manifestID string) pkgimg.Manifest {
	return pkgimg.Manifest{
		SchemaVersion: pkgimg.SchemaVersion,
		ManifestID:    manifestID,
		RunID:         "plan-1",
		Kind:          "image",
		ImageMode:     pkgimg.ModeRawDisk,
		Consistency:   "crash_consistent",
		CapturedAt:    time.Now().UTC().Format(time.RFC3339),
		Disks:         []pkgimg.Disk{{Index: 0, Table: "gpt", SectorSize: 512, TotalBytes: 4096}},
		Streams: []pkgimg.Stream{
			{Disk: 0, Segment: 0, Name: "disk0-seg0000", Offset: 0, Bytes: 4096, Zero: true, State: pkgimg.SegmentCompleted},
		},
	}
}

// TestRescueSessionLegacyManifestWithoutAgentID reproduce el fallo real de la
// ISO 0.18.0–0.18.1: toda imagen capturada llegaba sin agent_id y la ISO la
// rechazaba con "manifest_id, run_id y agent_id son obligatorios". El servidor
// debe entregarla completa sin tocar el objeto almacenado.
func TestRescueSessionLegacyManifestWithoutAgentID(t *testing.T) {
	ts, manifestPath := rescueFixture(t, legacyAgentManifest("img-plan-1-1"))

	code := rescueCodeFor(t, ts)
	status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/rescue/session", "",
		contracts.RescueSessionRequest{Code: code, Hostname: "bdr-rescue-live"})
	if status != http.StatusOK {
		t.Fatalf("canjear sesión rescue: %d %s", status, body)
	}
	var sessResp contracts.RescueSessionResponse
	if err := json.Unmarshal(body, &sessResp); err != nil {
		t.Fatalf("json session: %v", err)
	}

	// Lo que hace la ISO: parser estricto (UnManifest) y VerifyStructure.
	parsed, err := pkgimg.UnManifest(sessResp.ManifestRaw)
	if err != nil {
		t.Fatalf("la ISO rechazaría el manifiesto entregado: %v", err)
	}
	if parsed.AgentID != "ag-1" {
		t.Fatalf("agent_id no se rellenó desde el punto de recuperación: %q", parsed.AgentID)
	}
	if err := parsed.VerifyStructure(); err != nil {
		t.Fatalf("sello inconsistente tras rellenar agent_id: %v", err)
	}

	// El objeto del destino queda intacto: solo cambia la copia entregada.
	stored, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("leer manifiesto almacenado: %v", err)
	}
	if legacy, err := pkgimg.UnManifestForRestore(stored); err != nil || legacy.AgentID != "" {
		t.Fatalf("el objeto almacenado no debía modificarse: %+v %v", legacy, err)
	}
}

// TestRescueSessionInvalidManifestDoesNotBurnCode comprueba que un manifiesto
// irrecuperable (sin manifest_id) falla con 502 SIN consumir el código de un
// solo uso: antes la ISO descubría el fallo después del canje y cada intento
// quemaba un código.
func TestRescueSessionInvalidManifestDoesNotBurnCode(t *testing.T) {
	broken := legacyAgentManifest("")
	broken.RunID = ""
	ts, _ := rescueFixture(t, broken)

	code := rescueCodeFor(t, ts)
	for attempt := 1; attempt <= 2; attempt++ {
		status, body := doJSON(t, http.MethodPost, ts.URL+"/api/v1/rescue/session", "",
			contracts.RescueSessionRequest{Code: code, Hostname: "bdr-rescue-live"})
		if status != http.StatusBadGateway {
			t.Fatalf("intento %d: esperaba 502 por manifiesto inválido, got %d: %s", attempt, status, body)
		}
		if !strings.Contains(string(body), "E_MANIFEST") || strings.Contains(string(body), "E_TOKEN_USED") {
			t.Fatalf("intento %d: problema inesperado: %s", attempt, body)
		}
	}
}

func TestRescueISODownloadAndFallback(t *testing.T) {
	downloadsDir := t.TempDir()
	srv := control.New(store.NewMemory(), adminToken, logging.NewWithWriter(io.Discard, "error"), "0.18.0")
	srv.Box = testBox(t)
	srv.DownloadsDir = downloadsDir
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	noFollow := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. Sin ISO en DownloadsDir: info indica github_release y download redirige 302.
	status, body := doJSON(t, http.MethodGet, ts.URL+"/api/v1/admin/rescue-iso/info", adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("info ISO: %d %s", status, body)
	}
	var info contracts.RescueISOInfo
	if err := json.Unmarshal(body, &info); err != nil {
		t.Fatalf("json info: %v", err)
	}
	if info.Source != "github_release" || info.Filename != "bdr-rescue-amd64.iso" {
		t.Fatalf("info inesperada sin fichero local: %+v", info)
	}

	resp, err := noFollow.Get(ts.URL + "/api/v1/download/rescue-iso")
	if err != nil {
		t.Fatalf("get fallback: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("esperaba 302 fallback, got %d", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	if loc != "https://github.com/juansoler/bdr/releases/download/v0.18.0/bdr-rescue-amd64.iso" {
		t.Fatalf("location inesperada: %q", loc)
	}

	// 2. Con ISO depositada en DownloadsDir: sirve local con SHA-256 y soporte Range.
	fakeISO := []byte("ISO9660-BDR-RESCUE-TEST-PAYLOAD-0123456789ABCDEF")
	sum := sha256.Sum256(fakeISO)
	wantSHA := hex.EncodeToString(sum[:])
	if err := os.WriteFile(filepath.Join(downloadsDir, "bdr-rescue-amd64.iso"), fakeISO, 0o644); err != nil {
		t.Fatalf("write fake iso: %v", err)
	}

	status, body = doJSON(t, http.MethodGet, ts.URL+"/api/v1/admin/rescue-iso/info", adminToken, nil)
	if status != http.StatusOK {
		t.Fatalf("info ISO local: %d %s", status, body)
	}
	if err := json.Unmarshal(body, &info); err != nil {
		t.Fatalf("json info local: %v", err)
	}
	if info.Source != "local" || info.SHA256 != wantSHA || info.SizeBytes != int64(len(fakeISO)) {
		t.Fatalf("metadatos locales incorrectos: %+v (want sha %s)", info, wantSHA)
	}

	// Petición Range parcial para verificar reanudación de descargas grandes.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/download/rescue-iso/amd64", nil)
	req.Header.Set("Range", "bytes=0-17")
	resp, err = noFollow.Do(req)
	if err != nil {
		t.Fatalf("get range: %v", err)
	}
	part, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || string(part) != string(fakeISO[:18]) {
		t.Fatalf("respuesta Range inesperada: status=%d body=%q", resp.StatusCode, string(part))
	}
}

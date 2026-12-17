package control_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/auth"
	"github.com/juansoler/bdr/apps/server/internal/control"
	"github.com/juansoler/bdr/apps/server/internal/secrets"
	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
	"github.com/juansoler/bdr/packages/logging"
)

func newAPITestServer(t *testing.T) (*httptest.Server, *control.Server) {
	t.Helper()
	st := store.NewMemory()
	s := control.New(st, "test-bootstrap-token", logging.New("error"), "0.28.0-test")
	box, err := secrets.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	s.Box = box
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return ts, s
}

func doReq(t *testing.T, method, url, bearer string, cookie *http.Cookie, csrf string, body any) (int, []byte, []*http.Cookie) {
	t.Helper()
	var rbody *strings.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rbody = strings.NewReader(string(b))
	} else {
		rbody = strings.NewReader("")
	}
	req, err := http.NewRequest(method, url, rbody)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var buf [1 << 20]byte
	n, _ := resp.Body.Read(buf[:])
	return resp.StatusCode, buf[:n], resp.Cookies()
}

func TestViewerReadEndpoints(t *testing.T) {
	ts, _ := newAPITestServer(t)

	// Crear token viewer.
	st, body, _ := doReq(t, http.MethodPost, ts.URL+"/api/v1/admin/api-tokens", "test-bootstrap-token", nil, "",
		contracts.APITokenRequest{Name: "ci-viewer", Role: contracts.RoleViewer})
	if st != http.StatusCreated {
		t.Fatalf("create viewer token: %d %s", st, body)
	}
	var tok contracts.APITokenCreated
	if err := json.Unmarshal(body, &tok); err != nil {
		t.Fatal(err)
	}

	readPaths := []string{
		"/api/v1/admin/backup-plans",
		"/api/v1/admin/groups",
		"/api/v1/admin/vmware/instances",
		"/api/v1/admin/vmware/plans",
		"/api/v1/admin/agents",
		"/api/v1/admin/jobs",
		"/api/v1/admin/restore-points",
		"/api/v1/admin/alerts",
		"/api/v1/admin/storage/targets",
	}
	for _, p := range readPaths {
		code, b, _ := doReq(t, http.MethodGet, ts.URL+p, tok.Token, nil, "", nil)
		if code != http.StatusOK {
			t.Fatalf("GET %s con viewer: esperaba 200, got %d (%s)", p, code, b)
		}
	}

	// Mutaciones deben devolver 403 Forbidden.
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/api/v1/admin/backup-plans", map[string]any{"name": "x", "paths": []string{"/etc"}}},
		{http.MethodPost, "/api/v1/admin/groups", map[string]any{"name": "g"}},
		{http.MethodPost, "/api/v1/admin/vmware/instances", map[string]any{"name": "v"}},
	} {
		code, b, _ := doReq(t, tc.method, ts.URL+tc.path, tok.Token, nil, "", tc.body)
		if code != http.StatusForbidden {
			t.Fatalf("%s %s con viewer: esperaba 403, got %d (%s)", tc.method, tc.path, code, b)
		}
	}
}

func TestSelfServiceAPITokens(t *testing.T) {
	ts, s := newAPITestServer(t)

	// Bootstrap admin + crear usuario operator.
	st, body, _ := doReq(t, http.MethodPost, ts.URL+"/api/v1/auth/bootstrap", "test-bootstrap-token", nil, "",
		map[string]string{"email": "admin@bdr.test", "password": "SuperSecretPassword123!"})
	if st != http.StatusCreated {
		t.Fatalf("bootstrap: %d %s", st, body)
	}
	st, body, _ = doReq(t, http.MethodPost, ts.URL+"/api/v1/admin/users", "test-bootstrap-token", nil, "",
		contracts.UserRequest{Email: "op@bdr.test", Password: "OperatorPassword123!", Role: contracts.RoleOperator})
	if st != http.StatusCreated {
		t.Fatalf("create operator: %d %s", st, body)
	}
	var opUser contracts.UserView
	_ = json.Unmarshal(body, &opUser)

	// Login como operator.
	st, body, cookies := doReq(t, http.MethodPost, ts.URL+"/api/v1/auth/login", "", nil, "",
		contracts.LoginRequest{Email: "op@bdr.test", Password: "OperatorPassword123!"})
	if st != http.StatusOK || len(cookies) == 0 {
		t.Fatalf("login op: %d %s", st, body)
	}
	var me contracts.MeResponse
	_ = json.Unmarshal(body, &me)
	sessCookie := cookies[0]

	// Activar TOTP para verificar que sin MFA no se pueden crear tokens.
	st, body, _ = doReq(t, http.MethodPost, ts.URL+"/api/v1/auth/totp/setup", "", sessCookie, me.CSRFToken, nil)
	if st != http.StatusOK {
		t.Fatalf("totp setup: %d %s", st, body)
	}
	var totpSetup contracts.TOTPSetupResponse
	_ = json.Unmarshal(body, &totpSetup)
	code, err := auth.TOTPCode(totpSetup.Secret, auth.TOTPStep(time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	st, body, _ = doReq(t, http.MethodPost, ts.URL+"/api/v1/auth/totp/enable", "", sessCookie, me.CSRFToken,
		contracts.MFARequest{Code: code})
	if st != http.StatusOK {
		t.Fatalf("totp enable: %d %s", st, body)
	}

	// Nuevo login: con TOTP pendiente, POST /auth/tokens debe fallar con 403.
	st, body, cookies = doReq(t, http.MethodPost, ts.URL+"/api/v1/auth/login", "", nil, "",
		contracts.LoginRequest{Email: "op@bdr.test", Password: "OperatorPassword123!"})
	if st != http.StatusOK {
		t.Fatalf("login2: %d %s", st, body)
	}
	_ = json.Unmarshal(body, &me)
	sessCookie = cookies[0]
	st, _, _ = doReq(t, http.MethodPost, ts.URL+"/api/v1/auth/tokens", "", sessCookie, me.CSRFToken,
		contracts.SelfAPITokenRequest{Name: "cli-before-mfa"})
	if st != http.StatusForbidden {
		t.Fatalf("POST /auth/tokens sin MFA: esperaba 403, got %d", st)
	}

	// Completar MFA (paso +1 por protección anti-replay dentro de la ventana skew).
	code2, _ := auth.TOTPCode(totpSetup.Secret, auth.TOTPStep(time.Now())+1)
	st, body, _ = doReq(t, http.MethodPost, ts.URL+"/api/v1/auth/mfa", "", sessCookie, me.CSRFToken,
		contracts.MFARequest{Code: code2})
	if st != http.StatusOK {
		t.Fatalf("mfa: %d %s", st, body)
	}

	// Crear token personal: debe heredar rol operator.
	st, body, _ = doReq(t, http.MethodPost, ts.URL+"/api/v1/auth/tokens", "", sessCookie, me.CSRFToken,
		contracts.SelfAPITokenRequest{Name: "bdrctl-laptop"})
	if st != http.StatusCreated {
		t.Fatalf("POST /auth/tokens: %d %s", st, body)
	}
	var selfTok contracts.APITokenCreated
	_ = json.Unmarshal(body, &selfTok)
	if selfTok.Role != contracts.RoleOperator || selfTok.OwnerUserID != opUser.ID || !strings.HasPrefix(selfTok.Token, "bdt_") {
		t.Fatalf("token personal inesperado: %+v", selfTok)
	}

	// Usar token personal: puede leer planes, no puede listar /admin/users (admin).
	st, _, _ = doReq(t, http.MethodGet, ts.URL+"/api/v1/admin/backup-plans", selfTok.Token, nil, "", nil)
	if st != http.StatusOK {
		t.Fatalf("GET plans con token operator: %d", st)
	}
	st, _, _ = doReq(t, http.MethodGet, ts.URL+"/api/v1/admin/users", selfTok.Token, nil, "", nil)
	if st != http.StatusForbidden {
		t.Fatalf("GET users con token operator: esperaba 403, got %d", st)
	}

	// Listar tokens propios con el propio token.
	st, body, _ = doReq(t, http.MethodGet, ts.URL+"/api/v1/auth/tokens", selfTok.Token, nil, "", nil)
	if st != http.StatusOK {
		t.Fatalf("GET /auth/tokens: %d %s", st, body)
	}
	var tokList contracts.APITokenList
	_ = json.Unmarshal(body, &tokList)
	if len(tokList.Items) != 1 || tokList.Items[0].ID != selfTok.ID {
		t.Fatalf("lista tokens propios inesperada: %+v", tokList)
	}

	// Revocar token actual usando DELETE /api/v1/auth/tokens/current.
	st, _, _ = doReq(t, http.MethodDelete, ts.URL+"/api/v1/auth/tokens/current", selfTok.Token, nil, "", nil)
	if st != http.StatusNoContent {
		t.Fatalf("DELETE /auth/tokens/current: esperaba 204, got %d", st)
	}
	st, _, _ = doReq(t, http.MethodGet, ts.URL+"/api/v1/auth/me", selfTok.Token, nil, "", nil)
	if st != http.StatusUnauthorized {
		t.Fatalf("token revocado aún válido: %d", st)
	}

	// Crear segundo token y deshabilitar usuario → revocación en cascada.
	st, body, _ = doReq(t, http.MethodPost, ts.URL+"/api/v1/auth/tokens", "", sessCookie, me.CSRFToken,
		contracts.SelfAPITokenRequest{Name: "bdrctl-2"})
	if st != http.StatusCreated {
		t.Fatalf("POST /auth/tokens 2: %d %s", st, body)
	}
	var tok2 contracts.APITokenCreated
	_ = json.Unmarshal(body, &tok2)

	disabled := true
	st, _, _ = doReq(t, http.MethodPatch, ts.URL+"/api/v1/admin/users/"+opUser.ID, "test-bootstrap-token", nil, "",
		contracts.UserRequest{Disabled: &disabled})
	if st != http.StatusOK {
		t.Fatalf("disable user: %d", st)
	}
	st, _, _ = doReq(t, http.MethodGet, ts.URL+"/api/v1/auth/me", tok2.Token, nil, "", nil)
	if st != http.StatusUnauthorized {
		t.Fatalf("token de usuario deshabilitado debería dar 401, got %d", st)
	}
	_ = s
}

func TestOpenAPIEndpoints(t *testing.T) {
	ts, _ := newAPITestServer(t)

	// /api/v1/openapi.json
	resp, err := http.Get(ts.URL + "/api/v1/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("openapi.json status: %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("openapi.json content-type: %s", ct)
	}
	var spec map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&spec); err != nil {
		t.Fatalf("decode openapi.json: %v", err)
	}
	if spec["openapi"] != "3.1.0" {
		t.Fatalf("openapi version: %v", spec["openapi"])
	}
	info, _ := spec["info"].(map[string]any)
	if info["version"] != "0.28.0-test" {
		t.Fatalf("info.version: %v", info["version"])
	}
	paths, _ := spec["paths"].(map[string]any)
	if _, ok := paths["/api/v1/auth/tokens"]; !ok {
		t.Fatalf("falta /api/v1/auth/tokens en openapi.json")
	}

	// /api/v1/openapi.yaml
	respY, err := http.Get(ts.URL + "/api/v1/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer respY.Body.Close()
	if respY.StatusCode != http.StatusOK {
		t.Fatalf("openapi.yaml status: %d", respY.StatusCode)
	}

	// /api/docs
	respD, err := http.Get(ts.URL + "/api/docs")
	if err != nil {
		t.Fatal(err)
	}
	defer respD.Body.Close()
	if respD.StatusCode != http.StatusOK {
		t.Fatalf("api/docs status: %d", respD.StatusCode)
	}
	if ct := respD.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("api/docs content-type: %s", ct)
	}
}

package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/juansoler/bdr/internal/cli"
	"github.com/juansoler/bdr/packages/bdrclient"
	"github.com/juansoler/bdr/packages/contracts"
)

func TestExitCodeFor(t *testing.T) {
	if got := cli.ExitCodeFor(nil); got != cli.ExitOK {
		t.Fatalf("nil: %d", got)
	}
	if got := cli.ExitCodeFor(errors.New("boom")); got != cli.ExitGeneral {
		t.Fatalf("generic: %d", got)
	}
	if got := cli.ExitCodeFor(&cli.CodedError{Code: cli.ExitUsage, Err: errors.New("bad")}); got != cli.ExitUsage {
		t.Fatalf("usage: %d", got)
	}
	if got := cli.ExitCodeFor(&bdrclient.APIError{Status: http.StatusUnauthorized}); got != cli.ExitAuth {
		t.Fatalf("401: %d", got)
	}
	if got := cli.ExitCodeFor(&bdrclient.APIError{Status: http.StatusForbidden}); got != cli.ExitAuth {
		t.Fatalf("403: %d", got)
	}
	if got := cli.ExitCodeFor(&bdrclient.APIError{Status: http.StatusNotFound}); got != cli.ExitNotFound {
		t.Fatalf("404: %d", got)
	}
}

func TestConfigSaveLoadAndPrecedence(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "bdr", "config.json")

	cfg := &cli.FileConfig{
		CurrentProfile: "prod",
		Profiles: map[string]cli.Profile{
			"prod": {URL: "https://prod.example", Token: "tok-prod", Email: "op@bdr.test", Role: "operator"},
			"lab":  {URL: "https://lab.example", Token: "tok-lab", Email: "adm@bdr.test", Role: "admin"},
		},
	}
	if err := cli.SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	loaded, err := cli.LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if loaded.CurrentProfile != "prod" || loaded.Profiles["lab"].URL != "https://lab.example" {
		t.Fatalf("loaded mismatch: %+v", loaded)
	}

	// Verificar precedencia env > perfil y flag > env usando `whoami`.
	var gotAuth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(contracts.MeResponse{
			User:    contracts.UserView{ID: "u1", Email: "op@bdr.test", Role: "operator"},
			Session: contracts.SessionInfo{AuthMethod: "api_token", MFAPassed: true},
		})
	}))
	defer ts.Close()

	t.Setenv("BDR_URL", ts.URL)
	t.Setenv("BDR_TOKEN", "env-token")

	var out, errOut bytes.Buffer
	err = cli.Run(context.Background(), []string{"--config", cfgPath, "whoami", "-o", "json"}, strings.NewReader(""), &out, &errOut)
	if err != nil {
		t.Fatalf("whoami env: %v (%s)", err, errOut.String())
	}
	if gotAuth != "Bearer env-token" {
		t.Fatalf("esperaba env-token, got %q", gotAuth)
	}

	out.Reset()
	err = cli.Run(context.Background(), []string{"--config", cfgPath, "--token", "flag-token", "whoami"}, strings.NewReader(""), &out, &errOut)
	if err != nil {
		t.Fatalf("whoami flag: %v", err)
	}
	if gotAuth != "Bearer flag-token" {
		t.Fatalf("esperaba flag-token, got %q", gotAuth)
	}
}

func TestCLIEndToEndMockServer(t *testing.T) {
	var revokedID string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(contracts.Health{Status: "ok", Version: "0.28.0-mock"})
	})
	mux.HandleFunc("GET /api/v1/admin/system/health", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(contracts.SystemHealth{
			Status:     "ok",
			Version:    "0.28.0-mock",
			Components: map[string]string{"store": "ok", "audit": "ok"},
		})
	})
	mux.HandleFunc("GET /api/v1/auth/me", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(contracts.MeResponse{
			User:        contracts.UserView{ID: "u1", Email: "op@bdr.test", Role: contracts.RoleOperator},
			Session:     contracts.SessionInfo{AuthMethod: "api_token", MFAPassed: true},
			Permissions: []string{"read", "operate"},
		})
	})
	mux.HandleFunc("POST /api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "bdr_session", Value: "s1", Path: "/"})
		_ = json.NewEncoder(w).Encode(contracts.MeResponse{
			User:      contracts.UserView{ID: "u1", Email: "op@bdr.test", Role: contracts.RoleOperator, TOTPEnabled: true},
			Session:   contracts.SessionInfo{AuthMethod: "session", MFAPassed: false},
			CSRFToken: "csrf-xyz",
		})
	})
	mux.HandleFunc("POST /api/v1/auth/mfa", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(contracts.MeResponse{
			User:      contracts.UserView{ID: "u1", Email: "op@bdr.test", Role: contracts.RoleOperator, TOTPEnabled: true},
			Session:   contracts.SessionInfo{AuthMethod: "session", MFAPassed: true},
			CSRFToken: "csrf-xyz",
		})
	})
	mux.HandleFunc("POST /api/v1/auth/tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(contracts.APITokenCreated{
			APITokenView: contracts.APITokenView{ID: "tok-self-1", Name: "cli", Prefix: "bdt_mock00", Role: contracts.RoleOperator},
			Token:        "bdt_mock00_secret_value",
		})
	})
	mux.HandleFunc("POST /api/v1/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("DELETE /api/v1/auth/tokens/{id}", func(w http.ResponseWriter, r *http.Request) {
		revokedID = r.PathValue("id")
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/v1/admin/agents", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(contracts.AgentList{
			Items: []contracts.AgentView{
				{ID: "ag-11111111-aaaa", Hostname: "srv-web01", OSFamily: "linux", Arch: "amd64", AgentVersion: "0.28.0", Status: "online"},
				{ID: "ag-22222222-bbbb", Hostname: "srv-db01", OSFamily: "windows", Arch: "amd64", AgentVersion: "0.28.0", Status: "offline"},
			},
		})
	})
	mux.HandleFunc("GET /api/v1/admin/agents/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if id != "ag-11111111-aaaa" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(contracts.AgentDetail{
			Agent: contracts.AgentView{ID: id, Hostname: "srv-web01", OSFamily: "linux", Arch: "amd64", Status: "online"},
		})
	})
	mux.HandleFunc("GET /api/v1/admin/jobs/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		id := r.PathValue("id")
		fmt.Fprint(w, "event: progress\ndata: {\"seq\":1,\"kind\":\"progress\",\"message\":\"working\",\"percent\":50}\n\n")
		if id == "job-ok" {
			fmt.Fprint(w, "event: done\ndata: {\"job_id\":\"job-ok\",\"state\":\"succeeded\"}\n\n")
		} else {
			fmt.Fprint(w, "event: done\ndata: {\"job_id\":\"job-fail\",\"state\":\"failed\"}\n\n")
		}
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	run := func(stdin string, args ...string) (string, error) {
		var out, errOut bytes.Buffer
		full := append([]string{"--config", cfgPath}, args...)
		err := cli.Run(context.Background(), full, strings.NewReader(stdin), &out, &errOut)
		return out.String(), err
	}

	// 1. Login por token + context + whoami.
	if out, err := run("", "login", "--url", ts.URL, "--token", "bdt_direct_token"); err != nil || !strings.Contains(out, "operator") {
		t.Fatalf("login --token: out=%q err=%v", out, err)
	}
	if out, err := run("", "context", "list"); err != nil || !strings.Contains(out, "default") {
		t.Fatalf("context list: out=%q err=%v", out, err)
	}
	if out, err := run("", "whoami", "-o", "json"); err != nil || !strings.Contains(out, `"op@bdr.test"`) {
		t.Fatalf("whoami: out=%q err=%v", out, err)
	}

	// 2. Login interactivo con email/password + TOTP por stdin, y luego logout --revoke.
	if out, err := run("123456\n", "--profile", "interactive", "login", "--url", ts.URL, "--email", "op@bdr.test", "--password", "pw"); err != nil || !strings.Contains(out, "bdt_mock00") {
		t.Fatalf("interactive login: out=%q err=%v", out, err)
	}
	if _, err := run("", "--profile", "interactive", "logout", "--revoke"); err != nil {
		t.Fatalf("logout --revoke: %v", err)
	}
	if revokedID != "tok-self-1" {
		t.Fatalf("esperaba revocar tok-self-1, got %q", revokedID)
	}
	if _, err := run("", "context", "use", "default"); err != nil {
		t.Fatalf("context use default: %v", err)
	}

	// 3. agents list en table, json, yaml y quiet.
	if out, err := run("", "agents", "list"); err != nil || !strings.Contains(out, "srv-web01") {
		t.Fatalf("agents list table: out=%q err=%v", out, err)
	}
	if out, err := run("", "agents", "list", "-o", "json"); err != nil || !strings.Contains(out, `"srv-db01"`) {
		t.Fatalf("agents list json: out=%q err=%v", out, err)
	}
	if out, err := run("", "agents", "list", "-o", "yaml"); err != nil || !strings.Contains(out, "hostname: srv-web01") {
		t.Fatalf("agents list yaml: out=%q err=%v", out, err)
	}
	if out, err := run("", "agents", "list", "-q"); err != nil || !strings.Contains(out, "ag-11111111-aaaa") {
		t.Fatalf("agents list quiet: out=%q err=%v", out, err)
	}

	// 4. Resolución por hostname.
	if out, err := run("", "agents", "get", "srv-web01", "-o", "json"); err != nil || !strings.Contains(out, "ag-11111111-aaaa") {
		t.Fatalf("agents get hostname: out=%q err=%v", out, err)
	}

	// 5. jobs watch (succeeded -> nil, failed -> error).
	if out, err := run("", "jobs", "watch", "job-ok"); err != nil || !strings.Contains(out, "succeeded") {
		t.Fatalf("jobs watch ok: out=%q err=%v", out, err)
	}
	if _, err := run("", "jobs", "watch", "job-fail"); err == nil {
		t.Fatal("jobs watch failed debería retornar error")
	}

	// 6. bdrctl api genérico.
	if out, err := run("", "api", "GET", "/api/v1/admin/system/health"); err != nil || !strings.Contains(out, `"store": "ok"`) {
		t.Fatalf("api GET: out=%q err=%v", out, err)
	}

	// 7. completion.
	for _, sh := range []string{"bash", "zsh", "fish", "powershell"} {
		if out, err := run("", "completion", sh); err != nil || len(out) == 0 {
			t.Fatalf("completion %s: err=%v", sh, err)
		}
	}
}

package bdrclient_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/juansoler/bdr/packages/bdrclient"
	"github.com/juansoler/bdr/packages/contracts"
)

func TestClientLoginAndErrors(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "bdr_session", Value: "sess-1", Path: "/"})
		_ = json.NewEncoder(w).Encode(contracts.MeResponse{
			User:      contracts.UserView{ID: "u1", Email: "op@bdr.test", Role: contracts.RoleOperator, TOTPEnabled: true},
			Session:   contracts.SessionInfo{AuthMethod: "session", MFAPassed: false},
			CSRFToken: "csrf-1",
		})
	})
	mux.HandleFunc("POST /api/v1/auth/mfa", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-CSRF-Token") != "csrf-1" {
			http.Error(w, "missing csrf", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(contracts.MeResponse{
			User:      contracts.UserView{ID: "u1", Email: "op@bdr.test", Role: contracts.RoleOperator, TOTPEnabled: true},
			Session:   contracts.SessionInfo{AuthMethod: "session", MFAPassed: true},
			CSRFToken: "csrf-1",
		})
	})
	mux.HandleFunc("POST /api/v1/auth/tokens", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-CSRF-Token") != "csrf-1" {
			http.Error(w, "missing csrf", http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(contracts.APITokenCreated{
			APITokenView: contracts.APITokenView{ID: "tok-1", Name: "cli", Role: contracts.RoleOperator},
			Token:        "bdt_mock_secret_123456",
		})
	})
	mux.HandleFunc("POST /api/v1/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/v1/admin/agents/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(contracts.Problem{
			Status: http.StatusNotFound,
			Code:   "E_AGENT_NOT_FOUND",
			Detail: "Agente no encontrado",
		})
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	ctx := context.Background()
	cli, err := bdrclient.New(bdrclient.Config{BaseURL: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	created, me, err := cli.LoginAndMintToken(ctx, "op@bdr.test", "pw", func() (string, string, error) {
		return "123456", "", nil
	}, "cli", 3600)
	if err != nil {
		t.Fatalf("LoginAndMintToken: %v", err)
	}
	if created.Token != "bdt_mock_secret_123456" || me.User.Role != contracts.RoleOperator {
		t.Fatalf("unexpected created=%+v me=%+v", created, me)
	}

	_, err = cli.WithToken(created.Token).GetAgent(ctx, "missing")
	if err == nil {
		t.Fatal("esperaba error 404")
	}
	ae, ok := err.(*bdrclient.APIError)
	if !ok || !ae.IsNotFound() || ae.Code != "E_AGENT_NOT_FOUND" {
		t.Fatalf("APIError inesperado: %+v", err)
	}
}

func TestClientWatchSSEAndTerminal(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/admin/jobs/job-1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		fmt.Fprint(w, ": keepalive\n\n")
		fmt.Fprint(w, "event: progress\ndata: {\"seq\":1,\"kind\":\"progress\",\"message\":\"50%\",\"progress\":50}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		fmt.Fprint(w, "event: done\ndata: {\"job_id\":\"job-1\",\"state\":\"succeeded\"}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	})
	mux.HandleFunc("POST /api/v1/admin/agents/ag-1/terminal/sessions", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(contracts.TerminalSessionView{
			SessionID:    "sess-term-1",
			AgentID:      "ag-1",
			State:        contracts.TerminalSessionActive,
			StreamTicket: "ticket-xyz",
		})
	})
	mux.HandleFunc("GET /api/v1/admin/terminal/sessions/sess-term-1/stream", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ticket") != "ticket-xyz" {
			http.Error(w, "bad ticket", http.StatusUnauthorized)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		_ = c.Write(r.Context(), websocket.MessageBinary, []byte("hello from pty"))
		c.Close(websocket.StatusNormalClosure, "bye")
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cli, err := bdrclient.New(bdrclient.Config{BaseURL: ts.URL, Token: "bdt_tok"})
	if err != nil {
		t.Fatal(err)
	}
	var events []contracts.JobEvent
	state, err := cli.WatchJobEvents(ctx, "job-1", 0, func(ev contracts.JobEvent) {
		events = append(events, ev)
	})
	if err != nil || state != "succeeded" || len(events) != 1 {
		t.Fatalf("WatchJobEvents: state=%q events=%d err=%v", state, len(events), err)
	}

	sess, conn, err := cli.DialTerminal(ctx, "ag-1", contracts.CreateTerminalSessionRequest{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatalf("DialTerminal: %v", err)
	}
	defer conn.CloseNow()
	if sess.SessionID != "sess-term-1" {
		t.Fatalf("unexpected session: %+v", sess)
	}
	typ, data, err := conn.Read(ctx)
	if err != nil || typ != websocket.MessageBinary || !strings.Contains(string(data), "hello from pty") {
		t.Fatalf("ws read: typ=%v data=%q err=%v", typ, data, err)
	}
}

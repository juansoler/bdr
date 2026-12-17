package control_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/control"
	"github.com/juansoler/bdr/apps/server/internal/secrets"
	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/bdrclient"
	"github.com/juansoler/bdr/packages/contracts"
	"github.com/juansoler/bdr/packages/logging"
	"net/http/httptest"
)

func TestBDRClientEndToEndWithControlServer(t *testing.T) {
	st := store.NewMemory()
	s := control.New(st, "bootstrap-secret", logging.New("error"), "0.28.0-e2e")
	box, err := secrets.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	s.Box = box
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	adminCli, err := bdrclient.New(bdrclient.Config{BaseURL: ts.URL, Token: "bootstrap-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if err := adminCli.Do(ctx, http.MethodPost, "/api/v1/auth/bootstrap", nil,
		map[string]string{"email": "admin@bdr.test", "password": "SuperSecretPassword123!"}, nil); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if err := adminCli.Do(ctx, http.MethodPost, "/api/v1/admin/users", nil,
		contracts.UserRequest{Email: "op@bdr.test", Password: "OperatorPassword123!", Role: contracts.RoleOperator}, nil); err != nil {
		t.Fatalf("create user: %v", err)
	}

	anonCli, err := bdrclient.New(bdrclient.Config{BaseURL: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	created, me, err := anonCli.LoginAndMintToken(ctx, "op@bdr.test", "OperatorPassword123!", nil, "e2e-cli", 3600)
	if err != nil {
		t.Fatalf("LoginAndMintToken: %v", err)
	}
	if !strings.HasPrefix(created.Token, "bdt_") || me.User.Role != contracts.RoleOperator {
		t.Fatalf("unexpected minted token: %+v", created)
	}

	opCli := anonCli.WithToken(created.Token)
	gName := "prod-linux"
	grp, err := opCli.CreateGroup(ctx, contracts.GroupRequest{Name: &gName})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	pName := "daily-etc"
	plan, err := opCli.CreatePlan(ctx, contracts.PlanRequest{
		Name:  &pName,
		Kind:  "file",
		Paths: []string{"/etc"},
	})
	if err != nil {
		t.Fatalf("CreatePlan: %v", err)
	}
	if _, err := opCli.CreatePlanAssignment(ctx, plan.ID, contracts.AssignmentRequest{
		TargetType: contracts.TargetGroup,
		TargetID:   grp.ID,
	}); err != nil {
		t.Fatalf("CreatePlanAssignment: %v", err)
	}

	// SSE WatchJobEvents contra Store real.
	now := time.Now().UTC()
	if err := st.Update(ctx, func(st2 *store.State) error {
		st2.Jobs["job-e2e"] = &store.Job{
			ID: "job-e2e", Type: "BACKUP_FILE", State: store.JobRunning,
			AgentID: "ag-1", CreatedAt: now, UpdatedAt: now,
		}
		st2.JobEvents["job-e2e"] = []contracts.JobEvent{
			{Seq: 1, At: now, Kind: "progress", Message: "copiando", Percent: 40},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		_ = st.Update(context.Background(), func(st2 *store.State) error {
			t2 := time.Now().UTC()
			st2.JobEvents["job-e2e"] = append(st2.JobEvents["job-e2e"],
				contracts.JobEvent{Seq: 2, At: t2, Kind: "completed", Message: "listo", Percent: 100})
			st2.Jobs["job-e2e"].State = store.JobSucceeded
			st2.Jobs["job-e2e"].FinishedAt = &t2
			return nil
		})
	}()

	var got []contracts.JobEvent
	finalState, err := opCli.WatchJobEvents(ctx, "job-e2e", 0, func(ev contracts.JobEvent) {
		got = append(got, ev)
	})
	if err != nil || finalState != store.JobSucceeded || len(got) != 2 {
		t.Fatalf("WatchJobEvents: state=%q got=%d err=%v", finalState, len(got), err)
	}
}

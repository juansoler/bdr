package store

import (
	"fmt"
	"testing"
	"time"
)

func TestPruneJobs(t *testing.T) {
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	st := NewState(now)
	add := func(id, agent, plan, state string, age time.Duration) {
		fin := now.Add(-age)
		st.Jobs[id] = &Job{ID: id, AgentID: agent, PlanID: plan, Type: "backup",
			State: state, CreatedAt: fin, UpdatedAt: fin, FinishedAt: &fin}
	}
	add("old1", "a", "p", JobSucceeded, 200*24*time.Hour)
	add("old2", "a", "p", JobFailed, 150*24*time.Hour)
	add("recent", "a", "p", JobSucceeded, time.Hour)
	add("running", "a", "p", JobRunning, 300*24*time.Hour)
	add("lone", "b", "q", JobFailed, 400*24*time.Hour) // último de su plan: se conserva

	n := st.PruneJobs(now, 90*24*time.Hour, 0)
	if n != 2 {
		t.Fatalf("eliminados = %d, quiero 2", n)
	}
	for _, id := range []string{"recent", "running", "lone"} {
		if st.Jobs[id] == nil {
			t.Errorf("%s no debía purgarse", id)
		}
	}
}

func TestPruneJobsMaxPerAgent(t *testing.T) {
	now := time.Now().UTC()
	st := NewState(now)
	for i := 0; i < 10; i++ {
		fin := now.Add(-time.Duration(i) * time.Minute)
		id := fmt.Sprintf("j%d", i)
		st.Jobs[id] = &Job{ID: id, AgentID: "a", PlanID: "p", Type: "backup",
			State: JobSucceeded, FinishedAt: &fin}
	}
	if n := st.PruneJobs(now, 0, 3); n != 7 {
		t.Fatalf("eliminados = %d, quiero 7", n)
	}
	for _, id := range []string{"j0", "j1", "j2"} {
		if st.Jobs[id] == nil {
			t.Errorf("%s (reciente) no debía purgarse", id)
		}
	}
}

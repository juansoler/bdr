package control

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/store"
)

func TestClientIPIPv6StripsPort(t *testing.T) {
	s := &Server{}
	tests := []struct {
		name       string
		remoteAddr string
		trustProxy bool
		xff        string
		want       string
	}{
		{name: "ipv4", remoteAddr: "203.0.113.10:54321", want: "203.0.113.10"},
		{name: "ipv6", remoteAddr: "[2001:db8::1]:54321", want: "2001:db8::1"},
		{name: "bare ipv6", remoteAddr: "2001:db8::1", want: "2001:db8::1"},
		{name: "xff trusted", remoteAddr: "127.0.0.1:8080", trustProxy: true, xff: "198.51.100.7, 10.0.0.1", want: "198.51.100.7"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s.TrustProxy = tc.trustProxy
			r, _ := http.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
			r.RemoteAddr = tc.remoteAddr
			if tc.xff != "" {
				r.Header.Set("X-Forwarded-For", tc.xff)
			}
			if got := s.clientIP(r); got != tc.want {
				t.Fatalf("clientIP(%q) = %q, want %q", tc.remoteAddr, got, tc.want)
			}
		})
	}
}

func TestSchedulerRequeuesExpiredLeaseWithRemainingAttempts(t *testing.T) {
	s, now := newTestControlServer(t)
	ctx := context.Background()
	expired := now.Add(-1 * time.Minute)

	if err := s.Store.Update(ctx, func(st *store.State) error {
		st.Jobs["retry-me"] = &store.Job{
			ID:          "retry-me",
			State:       store.JobRunning,
			Attempts:    1,
			MaxAttempts: 3,
			LeaseUntil:  &expired,
			CreatedAt:   now.Add(-10 * time.Minute),
			UpdatedAt:   now.Add(-2 * time.Minute),
		}
		st.Jobs["expire-me"] = &store.Job{
			ID:          "expire-me",
			State:       store.JobRunning,
			Attempts:    3,
			MaxAttempts: 3,
			LeaseUntil:  &expired,
			CreatedAt:   now.Add(-10 * time.Minute),
			UpdatedAt:   now.Add(-2 * time.Minute),
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	s.runSchedulerTick(ctx)

	if err := s.Store.View(ctx, func(st *store.State) error {
		j1 := st.Jobs["retry-me"]
		if j1.State != store.JobPending || j1.LeaseUntil != nil {
			t.Fatalf("expected retry-me to be requeued as pending with nil LeaseUntil, got state=%s lease=%v", j1.State, j1.LeaseUntil)
		}
		j2 := st.Jobs["expire-me"]
		if j2.State != store.JobExpired {
			t.Fatalf("expected expire-me to be expired, got state=%s", j2.State)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

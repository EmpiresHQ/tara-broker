package fines

import (
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// openFinesCore opens a temporary store and starts the real core on the
// offline fines fixture. The test cleans both up.
func openFinesCore(t *testing.T, f *finesFake, svc *Service) (*tara.Core, *store.Store) {
	t.Helper()
	if f == nil || svc == nil {
		t.Fatal("openFinesCore needs a fake and the service")
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("store.Open returned an error: %v", err)
	}
	c, err := tara.New(tara.Options{
		Store:     st,
		Services:  []tara.Service{svc},
		Clock:     f.clock,
		Transport: f.Transport(),
		Policies:  map[string]tara.Policy{svc.Name(): svc.Manifest().Policy},
	})
	if err != nil {
		st.Close()
		t.Fatalf("tara.New returned an error with code %q", tara.CodeOf(err))
	}
	if err := c.Start(); err != nil {
		c.Close()
		st.Close()
		t.Fatalf("Start returned an error with code %q", tara.CodeOf(err))
	}
	t.Cleanup(func() {
		c.Close()
		st.Close()
	})
	if err := c.Enable(svc.Name(), "admin"); err != nil {
		t.Fatalf("Enable returned an error with code %q", tara.CodeOf(err))
	}
	return c, st
}

// requireFinesPending waits until the injected clock holds a timer for the
// exact due instant, so a test never advances the clock before the worker
// registered its next wait.
func requireFinesPending(t *testing.T, clock *fakeportal.FakeClock, due time.Time) {
	t.Helper()
	fakeportal.Eventually(t, func() bool {
		for _, at := range clock.PendingDeadlines() {
			if at.Equal(due) {
				return true
			}
		}
		return false
	})
}

// TestFinesNullExpires distinguishes the portal's explicit null personal code
// from an absent or malformed identity: an explicit null is the portal saying
// the session is dead and ends it at the first Probe check, while an answer
// that cannot be read is only an unsettled check that keeps the previous
// estimated bound until three of them in a row. A malformed identity at login
// is refused and publishes nothing.
func TestFinesNullExpires(t *testing.T) {
	t.Run("explicit null expires at the first probe", func(t *testing.T) {
		f := newFinesFake(t)
		svc := New(Options{Origin: f.origin})
		c, _ := openFinesCore(t, f, svc)
		finesLogin(t, f, c, finesOffer(t, c, tara.LoginSmartIDQR))

		st := finesStatusNow(t, c, "after login")
		proof := f.requestsTo(f.origin, http.MethodGet, "/api/user")
		if len(proof) != 1 {
			t.Fatalf("login made %d user request(s), want 1", len(proof))
		}
		loginExpiry := st.ExpiresAt
		if !loginExpiry.Equal(st.RefreshedAt.Add(sessionLife)) {
			t.Fatal("the login expiry is not the 14 minute estimate from the login success time")
		}
		if proof[0].At.After(st.RefreshedAt) {
			t.Fatal("the login proof request arrived after the recorded success time")
		}

		f.SetUserAnswer(t, "null")
		requireFinesPending(t, f.clock, st.RefreshedAt.Add(probeEvery))
		f.clock.Advance(probeEvery - time.Second)
		if got := len(f.requestsTo(f.origin, http.MethodGet, "/api/user")); got != 1 {
			t.Fatalf("the session was checked early: %d user request(s) before the nine minute interval", got)
		}
		f.clock.Advance(time.Second)
		fakeportal.Eventually(t, func() bool {
			s, err := c.Status("fines")
			return err == nil && s.State == tara.StateNotConnected
		})

		st = finesStatusNow(t, c, "after the explicit null probe")
		if st.Reason != "expired" {
			t.Fatalf("reason after explicit null = %q, want %q", st.Reason, "expired")
		}
		if !st.ExpiresAt.IsZero() || !st.RefreshedAt.IsZero() {
			t.Fatal("explicit null left a session bound on the expired service")
		}
		if got := len(f.requestsTo(f.origin, http.MethodGet, "/api/user")); got != 2 {
			t.Fatalf("the explicit null probe left %d user request(s) in total, want the login proof and one probe", got)
		}
		if now := f.clock.Now(); !now.Before(loginExpiry) {
			t.Fatal("the explicit null probe did not expire the session before the estimate ran out")
		}
	})

	for _, tc := range []struct {
		name string
		mode string
	}{
		{name: "absent field stays until three unsettled checks", mode: "absent"},
		{name: "malformed answer stays until three unsettled checks", mode: "malformed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFinesFake(t)
			svc := New(Options{Origin: f.origin})
			c, _ := openFinesCore(t, f, svc)
			finesLogin(t, f, c, finesOffer(t, c, tara.LoginSmartIDQR))

			st := finesStatusNow(t, c, "after login")
			proof := f.requestsTo(f.origin, http.MethodGet, "/api/user")
			if len(proof) != 1 {
				t.Fatalf("login made %d user request(s), want 1", len(proof))
			}
			probeAt := st.RefreshedAt.Add(probeEvery)
			loginExpiry := st.ExpiresAt
			if !loginExpiry.Equal(st.RefreshedAt.Add(sessionLife)) {
				t.Fatal("the login expiry is not the 14 minute estimate from the login success time")
			}
			if proof[0].At.After(st.RefreshedAt) {
				t.Fatal("the login proof request arrived after the recorded success time")
			}

			f.SetUserAnswer(t, tc.mode)
			requireFinesPending(t, f.clock, probeAt)
			f.clock.Advance(probeEvery)
			fakeportal.Eventually(t, func() bool {
				s, err := c.Status("fines")
				return err == nil && s.State == tara.StateConnected && s.LastError == tara.CodeUpstream
			})
			st = finesStatusNow(t, c, "after the first unreadable probe")
			if st.Reason != "" {
				t.Fatalf("reason after an unreadable answer = %q, want empty", st.Reason)
			}
			if !st.ExpiresAt.Equal(loginExpiry) {
				t.Fatal("an unreadable answer changed the estimated expiry instead of keeping the previous bound")
			}
			if st.ExpiryBasis != "estimated" {
				t.Fatalf("expiry basis after an unreadable answer = %q, want estimated", st.ExpiryBasis)
			}
			if got := len(f.requestsTo(f.origin, http.MethodGet, "/api/user")); got != 2 {
				t.Fatalf("after the first unreadable check the run made %d user request(s), want 2", got)
			}

			secondProbeAt := probeAt.Add(tara.RetryMin)
			requireFinesPending(t, f.clock, secondProbeAt)
			f.clock.Advance(tara.RetryMin)
			fakeportal.Eventually(t, func() bool {
				return len(f.requestsTo(f.origin, http.MethodGet, "/api/user")) == 3
			})
			if st := finesStatusNow(t, c, "after the second unreadable probe"); st.State != tara.StateConnected {
				t.Fatalf("state after the second unreadable check = %q, want connected", st.State)
			}
			if st := finesStatusNow(t, c, "after the second unreadable probe"); st.State != tara.StateConnected {
				t.Fatalf("state after the second unreadable check = %q, want connected", st.State)
			}

			thirdProbeAt := secondProbeAt.Add(2 * tara.RetryMin)
			requireFinesPending(t, f.clock, thirdProbeAt)
			f.clock.Advance(2 * tara.RetryMin)
			fakeportal.Eventually(t, func() bool {
				s, err := c.Status("fines")
				return err == nil && s.State == tara.StateNotConnected
			})
			st = finesStatusNow(t, c, "after the third unreadable probe")
			if st.Reason != "unsettled" {
				t.Fatalf("reason after three unsettled checks = %q, want %q", st.Reason, "unsettled")
			}
			if !st.ExpiresAt.IsZero() || !st.RefreshedAt.IsZero() {
				t.Fatal("three unsettled checks left a session bound on the expired service")
			}
			if got := len(f.requestsTo(f.origin, http.MethodGet, "/api/user")); got != 4 {
				t.Fatalf("three unsettled checks made %d user request(s) in total, want 4", got)
			}
			if now := f.clock.Now(); !now.Before(loginExpiry) {
				t.Fatal("the session expired from the estimate instead of the third unsettled check")
			}
		})
	}

	t.Run("malformed identity at login is refused", func(t *testing.T) {
		f := newFinesFake(t)
		svc := New(Options{Origin: f.origin})
		c, st := openFinesCore(t, f, svc)
		offer := finesOffer(t, c, tara.LoginSmartIDQR)
		f.SetUserAnswer(t, "malformed")

		view := finesAttempt(t, f, c, offer)
		if view.State != "failed" {
			t.Fatalf("login state after a malformed identity = %q, want failed", view.State)
		}
		if view.Error != "the login could not be completed" {
			t.Fatalf("login error after a malformed identity = %q, want the fixed completion message", view.Error)
		}
		status := finesStatusNow(t, c, "after the malformed login")
		if status.State != tara.StateNotConnected {
			t.Fatalf("state after a malformed login = %q, want not_connected", status.State)
		}
		if status.Principal != nil {
			t.Fatal("a malformed login published a principal")
		}
		if _, err := st.LoadSession("fines"); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("a malformed login saved a session")
		}
	})
}

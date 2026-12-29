package tara

import (
	"context"
	"net/http"
	"net/url"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
	"github.com/EmpiresHQ/tara-broker/testutil/storetest"
)

// estimateRenewService is a test plugin that reports no expiry and renews on
// the policy's estimate, with scripted renewal outcomes.
type estimateRenewService struct {
	mu   sync.Mutex
	mode string // "", "false" or "malformed"
}

func (s *estimateRenewService) Name() string   { return runService }
func (s *estimateRenewService) Title() string  { return "Test portal" }
func (s *estimateRenewService) Origin() string { return "https://portal.test" }
func (s *estimateRenewService) Endpoints() []Endpoint {
	return []Endpoint{
		{Name: "token-info", Method: "GET", Path: "/sso/token-info"},
		{Name: "refresh", Method: "GET", Path: "/sso/refresh", StateChanging: true},
	}
}
func (s *estimateRenewService) LoginStart() string {
	return "https://portal.test/sso/login?redirect_uri=" +
		url.QueryEscape("https://portal.test/toolaud/et/")
}
func (s *estimateRenewService) LoginHosts() []string { return nil }
func (s *estimateRenewService) setMode(mode string) {
	s.mu.Lock()
	s.mode = mode
	s.mu.Unlock()
}
func (s *estimateRenewService) CompleteLogin(ctx context.Context, c Client) (Actor, time.Time, error) {
	if _, err := s.Liveness(ctx, c); err != nil {
		return Actor{}, time.Time{}, err
	}
	return Actor{ID: testPrincipalID, Name: runPrincipalName, Kind: "person", Relation: "SELF"}, time.Time{}, nil
}
func (s *estimateRenewService) Liveness(ctx context.Context, c Client) (time.Time, error) {
	resp, err := c.Do(ctx, Request{Endpoint: "token-info"})
	if err != nil {
		return time.Time{}, err
	}
	switch resp.Status {
	case http.StatusUnauthorized:
		return time.Time{}, ErrExpired
	case http.StatusForbidden:
		return time.Time{}, ErrMaybeExpired
	}
	if !isSuccess(resp.Status) {
		return time.Time{}, Errf(CodeUpstream, "unexpected status %d", resp.Status)
	}
	return time.Time{}, nil
}
func (s *estimateRenewService) Refresh(ctx context.Context, c Client) (time.Time, error) {
	resp, err := c.Do(ctx, Request{Endpoint: "refresh"})
	if err != nil {
		return time.Time{}, err
	}
	s.mu.Lock()
	mode := s.mode
	s.mu.Unlock()
	switch mode {
	case "false":
		return time.Time{}, ErrExpired
	case "malformed":
		return time.Time{}, Errf(CodeUpstream, "unreadable answer")
	}
	switch resp.Status {
	case http.StatusUnauthorized:
		return time.Time{}, ErrExpired
	case http.StatusForbidden:
		return time.Time{}, ErrMaybeExpired
	}
	if !isSuccess(resp.Status) {
		return time.Time{}, Errf(CodeUpstream, "unexpected status %d", resp.Status)
	}
	return time.Time{}, nil
}

func estimateRenewPolicy(t *testing.T, def Service) Policy {
	t.Helper()
	return estimateRenewPolicyMaxAge(t, def, 0)
}

func estimateRenewPolicyMaxAge(t *testing.T, def Service, maxAge time.Duration) Policy {
	t.Helper()
	binding, ok := testGovssoBinding(def, true)
	if !ok {
		t.Fatal("the estimate renewal test service has no login binding")
	}
	binding.MaxAge = maxAge
	return Policy{
		Login:   LoginPlan{Bindings: []authn.Binding{binding}},
		Session: SessionPolicy{Mode: Renew, Estimate: 8 * time.Minute},
		Cookies: []CookieRule{{Name: "__Host-SESSION", Path: "/", Required: true}},
	}
}

func countFakePath(p *fakeportal.Portal, method, path string) int {
	count := 0
	for _, rec := range p.Requests() {
		if rec.Method == method && rec.Path == path {
			count++
		}
	}
	return count
}

func openEstimateCoreAt(t *testing.T, p *fakeportal.Portal, def Service, policy Policy, dir string) (*Core, *store.Store) {
	t.Helper()
	st := storetest.Open(t, dir)
	opts := testCoreOptions(st, p, def)
	opts.Policies = map[string]Policy{def.Name(): policy}
	c, err := New(opts)
	if err != nil {
		_ = st.Close()
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		c.Close()
		_ = st.Close()
		t.Fatalf("Start returned an error: %v", err)
	}
	return c, st
}

func seedEstimateSession(t *testing.T, st *store.Store, p *fakeportal.Portal, at time.Time) {
	t.Helper()
	recoverySession(t, st, p, at.Add(8*time.Minute), time.Time{})
}

func estimateRefreshDue(t *testing.T, c *Core) time.Time {
	t.Helper()
	s := testSvc(t, c)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sess == nil || !s.sess.nextRefreshSet {
		t.Fatal("the estimate session has no scheduled renewal")
	}
	return s.sess.nextRefreshAt
}

// refreshDueIs reports whether the next renewal is scheduled exactly at want.
func refreshDueIs(t *testing.T, c *Core, want time.Time) bool {
	t.Helper()
	s := testSvc(t, c)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sess != nil && s.sess.nextRefreshSet && s.sess.nextRefreshAt.Equal(want)
}

func requireNoRefreshBackoff(t *testing.T, what string, c *Core) {
	t.Helper()
	s := testSvc(t, c)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refreshBackoff != 0 || !s.refreshRetryAt.IsZero() || s.lastErr != "" {
		t.Fatalf("%s left a refresh failure backoff or error", what)
	}
}

// TestRenewEstimateFrozenRecoveryRenewsOnce checks the frozen-clock restart:
// recovery keeps the saved expiry, renews at once, accepts the equal estimated
// expiry as success without a retry loop, and then renews exactly eight minutes
// later.
func TestRenewEstimateFrozenRecoveryRenewsOnce(t *testing.T) {
	p := fakeportal.New(t)
	start := p.Clock.Now()
	st := testStore(t)
	def := &estimateRenewService{}
	policy := estimateRenewPolicy(t, def)
	seedEstimateSession(t, st, p, start)
	p.ResetRequests()

	c := newCoreWithPolicy(t, st, p, def, policy)
	fakeportal.Eventually(t, func() bool {
		return stateOf(testSvc(t, c)) == StateConnected &&
			countFakePath(p, http.MethodGet, "/sso/refresh") == 1
	})
	status := recoveryStatus(t, c)
	if status.State != StateConnected {
		t.Fatalf("frozen recovery left state %q, want connected", status.State)
	}
	if status.ExpiryBasis != "estimated" {
		t.Fatalf("frozen recovery expiry basis = %q, want estimated", status.ExpiryBasis)
	}
	if !status.ExpiresAt.Equal(start.Add(8 * time.Minute)) {
		t.Fatalf("frozen recovery moved the expiry by %v, want 8m from the login", status.ExpiresAt.Sub(start))
	}
	if !status.RefreshedAt.Equal(start) {
		t.Fatalf("frozen recovery changed the renewal time to %v after the login", status.RefreshedAt.Sub(start))
	}
	if status.LastError != "" {
		t.Fatalf("frozen recovery left error %q, want none", status.LastError)
	}
	requireNoRefreshBackoff(t, "frozen recovery", c)
	if due := estimateRefreshDue(t, c); !due.Equal(start.Add(8 * time.Minute)) {
		t.Fatalf("next renewal due %v after the login, want 8m", due.Sub(start))
	}
	fakeportal.Eventually(t, func() bool { return p.Clock.HasWaiter(start.Add(8 * time.Minute)) })
	fakeportal.Never(t, func() bool { return countFakePath(p, http.MethodGet, "/sso/refresh") > 1 })

	p.Clock.Advance(8 * time.Minute)
	fakeportal.Eventually(t, func() bool {
		status, err := c.Status(runService)
		return err == nil && status.RefreshedAt.Equal(start.Add(8*time.Minute))
	})
	if got := countFakePath(p, http.MethodGet, "/sso/refresh"); got != 2 {
		t.Fatalf("the scheduled eight minute renewal made %d refresh request(s) in total, want 2", got)
	}
	status = recoveryStatus(t, c)
	if !status.ExpiresAt.Equal(start.Add(16 * time.Minute)) {
		t.Fatalf("the scheduled renewal expires %v after the login, want 16m", status.ExpiresAt.Sub(start))
	}
	if !status.RefreshedAt.Equal(start.Add(8 * time.Minute)) {
		t.Fatalf("the scheduled renewal time is %v after the login, want 8m", status.RefreshedAt.Sub(start))
	}
}

// TestRenewEstimateLivenessKeepsBaseline checks that an account probe at three
// minutes keeps the expiry counted from the saved login, not from the probe,
// while the restart's immediate renewal moves it only then.
func TestRenewEstimateLivenessKeepsBaseline(t *testing.T) {
	p := fakeportal.New(t)
	start := p.Clock.Now()
	st := testStore(t)
	def := &estimateRenewService{}
	policy := estimateRenewPolicy(t, def)
	seedEstimateSession(t, st, p, start)
	p.Clock.Advance(3 * time.Minute)
	release := p.Hold(http.MethodGet, "/sso/refresh")
	defer release()
	p.ResetRequests()

	c := newCoreWithPolicy(t, st, p, def, policy)
	fakeportal.Eventually(t, func() bool {
		return countFakePath(p, http.MethodGet, "/sso/refresh") == 1
	})
	status := recoveryStatus(t, c)
	if !status.ExpiresAt.Equal(start.Add(8 * time.Minute)) {
		t.Fatalf("the account probe pushed the expiry to %v after the start, want 8m",
			status.ExpiresAt.Sub(start))
	}
	if !status.RefreshedAt.Equal(start) {
		t.Fatalf("the account probe moved the renewal baseline to %v after the start", status.RefreshedAt.Sub(start))
	}
	release()
	if err := func() error {
		// Ensure the held request really finished before reading status.
		fakeportal.Eventually(t, func() bool {
			s, err := c.Status(runService)
			return err == nil && s.RefreshedAt.Equal(start.Add(3*time.Minute))
		})
		return nil
	}(); err != nil {
		t.Fatal(err)
	}
	status = recoveryStatus(t, c)
	if !status.ExpiresAt.Equal(start.Add(11 * time.Minute)) {
		t.Fatalf("the immediate renewal expires %v after the start, want 11m", status.ExpiresAt.Sub(start))
	}
	if due := estimateRefreshDue(t, c); !due.Equal(start.Add(11 * time.Minute)) {
		t.Fatalf("next renewal due %v after the start, want 11m", due.Sub(start))
	}
}

// TestRenewEstimateJustBeforeRenewal checks a restart just before the eight
// minute deadline: recovery keeps the saved deadline, then renews at once and
// schedules the next renewal eight minutes from the renewal.
func TestRenewEstimateJustBeforeRenewal(t *testing.T) {
	p := fakeportal.New(t)
	start := p.Clock.Now()
	st := testStore(t)
	def := &estimateRenewService{}
	policy := estimateRenewPolicy(t, def)
	seedEstimateSession(t, st, p, start)
	p.Clock.Advance(8*time.Minute - time.Second)
	p.ResetRequests()

	c := newCoreWithPolicy(t, st, p, def, policy)
	fakeportal.Eventually(t, func() bool {
		return countFakePath(p, http.MethodGet, "/sso/refresh") == 1
	})
	fakeportal.Eventually(t, func() bool {
		s, err := c.Status(runService)
		return err == nil && s.RefreshedAt.Equal(start.Add(8*time.Minute-time.Second))
	})
	status := recoveryStatus(t, c)
	if want := start.Add(16*time.Minute - time.Second); !status.ExpiresAt.Equal(want) {
		t.Fatalf("just-before-renewal restart expires %v after the start, want %v",
			status.ExpiresAt.Sub(start), want.Sub(start))
	}
	if due := estimateRefreshDue(t, c); !due.Equal(start.Add(16*time.Minute - time.Second)) {
		t.Fatalf("next renewal due %v after the start, want 8m from the renewal",
			due.Sub(start.Add(8*time.Minute-time.Second)))
	}
}

// TestRenewEstimateRepeatedRestarts checks that repeated restarts at the same
// frozen second each renew once, keep the equal expiry as a success and leave
// one scheduled renewal eight minutes later without a retry loop.
func TestRenewEstimateRepeatedRestarts(t *testing.T) {
	p := fakeportal.New(t)
	start := p.Clock.Now()
	def := &estimateRenewService{}
	policy := estimateRenewPolicy(t, def)
	dir := filepath.Join(t.TempDir(), "state")
	st := storetest.Open(t, dir)
	seedEstimateSession(t, st, p, start)
	if err := st.Close(); err != nil {
		t.Fatalf("closing the seeded store returned an error: %v", err)
	}

	var c *Core
	var current *store.Store
	closeAll := func() {
		if c != nil {
			c.Close()
			c = nil
		}
		if current != nil {
			_ = current.Close()
			current = nil
		}
		p.Clock.ClearWaiters()
	}
	t.Cleanup(closeAll)

	for i := 1; i <= 3; i++ {
		before := countFakePath(p, http.MethodGet, "/sso/refresh")
		c, current = openEstimateCoreAt(t, p, def, policy, dir)
		fakeportal.Eventually(t, func() bool {
			return stateOf(testSvc(t, c)) == StateConnected &&
				countFakePath(p, http.MethodGet, "/sso/refresh") == before+1 &&
				refreshDueIs(t, c, start.Add(8*time.Minute))
		})
		if got := countFakePath(p, http.MethodGet, "/sso/refresh"); got != before+1 {
			t.Fatalf("restart %d sent %d immediate renewal(s), want 1", i, got-before)
		}
		status := recoveryStatus(t, c)
		if !status.ExpiresAt.Equal(start.Add(8 * time.Minute)) {
			t.Fatalf("restart %d moved the expiry to %v after the start", i, status.ExpiresAt.Sub(start))
		}
		if !status.RefreshedAt.Equal(start) {
			t.Fatalf("restart %d moved the renewal time to %v after the start", i, status.RefreshedAt.Sub(start))
		}
		if status.LastError != "" {
			t.Fatalf("restart %d left error %q, want none", i, status.LastError)
		}
		requireNoRefreshBackoff(t, "a repeated restart", c)
		if due := estimateRefreshDue(t, c); !due.Equal(start.Add(8 * time.Minute)) {
			t.Fatalf("restart %d scheduled the next renewal %v after the start, want 8m", i, due.Sub(start))
		}
		fakeportal.Never(t, func() bool {
			return countFakePath(p, http.MethodGet, "/sso/refresh") > before+1
		})
		closeAll()
	}
}

// TestRenewEstimateFalseAndMalformed checks the renewal answers: 200 false ends
// the session at once, while a malformed answer before the deadline keeps the
// saved bound, backs off and can recover.
func TestRenewEstimateFalseAndMalformed(t *testing.T) {
	t.Run("false ends the session", func(t *testing.T) {
		p := fakeportal.New(t)
		start := p.Clock.Now()
		st := testStore(t)
		def := &estimateRenewService{}
		def.setMode("false")
		policy := estimateRenewPolicy(t, def)
		seedEstimateSession(t, st, p, start)
		p.ResetRequests()

		c := newCoreWithPolicy(t, st, p, def, policy)
		fakeportal.Eventually(t, func() bool { return stateOf(testSvc(t, c)) == StateNotConnected })
		status := recoveryStatus(t, c)
		if status.Reason != "expired" {
			t.Fatalf("false renewal left reason %q, want expired", status.Reason)
		}
		if got := countFakePath(p, http.MethodGet, "/sso/refresh"); got != 1 {
			t.Fatalf("false renewal sent %d refresh request(s), want 1", got)
		}
		if _, err := st.LoadSession(runService); err == nil {
			t.Fatal("false renewal kept the stored session")
		}
	})

	t.Run("malformed keeps the bound until the retry", func(t *testing.T) {
		p := fakeportal.New(t)
		start := p.Clock.Now()
		st := testStore(t)
		def := &estimateRenewService{}
		def.setMode("malformed")
		policy := estimateRenewPolicy(t, def)
		seedEstimateSession(t, st, p, start)
		p.Clock.Advance(3 * time.Minute)
		p.ResetRequests()

		c := newCoreWithPolicy(t, st, p, def, policy)
		fakeportal.Eventually(t, func() bool {
			s, err := c.Status(runService)
			return err == nil && s.LastError == CodeUpstream
		})
		status := recoveryStatus(t, c)
		if status.State != StateConnected {
			t.Fatalf("malformed renewal left state %q, want connected", status.State)
		}
		if !status.ExpiresAt.Equal(start.Add(8 * time.Minute)) {
			t.Fatalf("malformed renewal moved the expiry to %v after the start", status.ExpiresAt.Sub(start))
		}
		if !status.RefreshedAt.Equal(start) {
			t.Fatalf("malformed renewal moved the renewal baseline to %v after the start", status.RefreshedAt.Sub(start))
		}
		if got := countFakePath(p, http.MethodGet, "/sso/refresh"); got != 1 {
			t.Fatalf("malformed renewal sent %d refresh request(s), want 1", got)
		}
		retryAt := start.Add(3*time.Minute + RetryMin)
		fakeportal.Eventually(t, func() bool {
			s := testSvc(t, c)
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.refreshRetryAt.Equal(retryAt)
		})
		def.setMode("")
		fakeportal.Eventually(t, func() bool { return p.Clock.HasWaiter(retryAt) })
		p.Clock.Advance(RetryMin)
		retriedAt := start.Add(3*time.Minute + RetryMin)
		fakeportal.Eventually(t, func() bool {
			s, err := c.Status(runService)
			return err == nil && s.LastError == "" && s.RefreshedAt.Equal(retriedAt)
		})
		status = recoveryStatus(t, c)
		if !status.ExpiresAt.Equal(retriedAt.Add(8 * time.Minute)) {
			t.Fatalf("the successful retry expires %v after the start, want 8m from the retry",
				status.ExpiresAt.Sub(start))
		}
	})
}

// TestRenewEstimateCappedRecoveryDoesNotSpin checks that a restart of a live
// Renew-by-estimate session whose recovered expiry is clamped by a hard cap
// does not arm an immediate renewal it can never perform. It waits at the cap
// and expires there.
func TestRenewEstimateCappedRecoveryDoesNotSpin(t *testing.T) {
	p := fakeportal.New(t)
	start := p.Clock.Now()
	st := testStore(t)
	def := &estimateRenewService{}
	policy := estimateRenewPolicyMaxAge(t, def, 10*time.Minute)
	seedEstimateSession(t, st, p, start)
	p.ResetRequests()

	c := newCoreWithPolicy(t, st, p, def, policy)
	fakeportal.Eventually(t, func() bool { return stateOf(testSvc(t, c)) == StateConnected })
	s := testSvc(t, c)
	s.mu.Lock()
	sess := s.sess
	scheduled, due := false, time.Time{}
	if sess != nil {
		scheduled, due = sess.nextRefreshSet, sess.nextRefreshAt
	}
	s.mu.Unlock()
	if scheduled {
		t.Fatalf("a capped recovery armed a maintenance schedule at %v", due)
	}
	status := recoveryStatus(t, c)
	if status.ExpiryBasis != "capped" {
		t.Fatalf("recovered capped expiry basis = %q, want capped", status.ExpiryBasis)
	}
	capAt := start.Add(5 * time.Minute)
	if !status.ExpiresAt.Equal(capAt) {
		t.Fatalf("capped recovery expiry is %v after the start, want the 10m cap from the anchor", status.ExpiresAt.Sub(start))
	}
	if got := countFakePath(p, http.MethodGet, "/sso/refresh"); got != 0 {
		t.Fatalf("capped recovery sent %d refresh request(s), want 0", got)
	}
	fakeportal.Eventually(t, func() bool { return p.Clock.HasWaiter(capAt) })
	fakeportal.Never(t, func() bool { return countFakePath(p, http.MethodGet, "/sso/refresh") > 0 })

	p.Clock.Advance(5 * time.Minute)
	fakeportal.Eventually(t, func() bool { return stateOf(testSvc(t, c)) == StateNotConnected })
	status = recoveryStatus(t, c)
	if status.Reason != "expired" {
		t.Fatalf("capped session left reason %q, want expired", status.Reason)
	}
	if got := countFakePath(p, http.MethodGet, "/sso/refresh"); got != 0 {
		t.Fatalf("capped session sent %d refresh request(s) in total, want 0", got)
	}
	if _, err := st.LoadSession(runService); err == nil {
		t.Fatal("capped session kept its stored row after the cap")
	}
}

// TestRenewEstimateConfirmNearExpiryRenewsAtDeadline checks that a successful
// liveness confirmation inside RetryMin of the deadline keeps the renewal due
// at the deadline itself rather than pushing it past expiry.
func TestRenewEstimateConfirmNearExpiryRenewsAtDeadline(t *testing.T) {
	p := fakeportal.New(t)
	start := p.Clock.Now()
	st := testStore(t)
	def := &estimateRenewService{}
	policy := estimateRenewPolicy(t, def)
	seedEstimateSession(t, st, p, start)
	p.ResetRequests()

	c := newCoreWithPolicy(t, st, p, def, policy)
	fakeportal.Eventually(t, func() bool {
		return stateOf(testSvc(t, c)) == StateConnected &&
			countFakePath(p, http.MethodGet, "/sso/refresh") == 1
	})
	expiry := start.Add(8 * time.Minute)
	fakeportal.Eventually(t, func() bool { return p.Clock.HasWaiter(expiry) })
	p.Clock.Advance(8*time.Minute - 2*time.Second)

	s := testSvc(t, c)
	s.mu.Lock()
	sess, gen := s.sess, s.gen
	s.mu.Unlock()
	expired, err := c.confirmExpiry(context.Background(), s, sess, gen)
	if err != nil {
		t.Fatalf("confirmExpiry returned an error with code %q", CodeOf(err))
	}
	if expired {
		t.Fatal("confirmExpiry expired the session two seconds before its deadline")
	}
	if !c.persist(s, sess, gen) {
		t.Fatal("the confirmed and rescheduled snapshot was not saved")
	}
	s.mu.Lock()
	scheduled, due := sess.nextRefreshSet, sess.nextRefreshAt
	s.mu.Unlock()
	if !scheduled {
		t.Fatal("confirmExpiry left the session with no scheduled renewal")
	}
	if due.After(expiry) {
		t.Fatalf("confirmExpiry pushed the next renewal %v past the expiry", due.Sub(expiry))
	}
	if !due.Equal(expiry) {
		t.Fatalf("next renewal is %v before the expiry, want the expiry itself", expiry.Sub(due))
	}
	fakeportal.Eventually(t, func() bool { return p.Clock.HasWaiter(expiry) })
	p.Clock.Advance(2 * time.Second)
	fakeportal.Eventually(t, func() bool {
		s, err := c.Status(runService)
		return err == nil && s.State == StateConnected && s.RefreshedAt.Equal(expiry)
	})
	if got := countFakePath(p, http.MethodGet, "/sso/refresh"); got != 2 {
		t.Fatalf("the deadline renewal made %d refresh request(s) in total, want 2", got)
	}
	status := recoveryStatus(t, c)
	if !status.ExpiresAt.Equal(expiry.Add(8 * time.Minute)) {
		t.Fatal("the deadline renewal did not set the expiry eight minutes from the deadline")
	}
}

// TestRenewEstimateDirtySnapshotKeepsExpiryPriority checks that a pending
// persistence retry after the deadline blocks the renewal exception at expiry:
// no renewal is sent over unsaved state and the session expires at its bound.
func TestRenewEstimateDirtySnapshotKeepsExpiryPriority(t *testing.T) {
	p := fakeportal.New(t)
	start := p.Clock.Now()
	st := testStore(t)
	def := &estimateRenewService{}
	policy := estimateRenewPolicy(t, def)
	seedEstimateSession(t, st, p, start)
	p.ResetRequests()

	c := newCoreWithPolicy(t, st, p, def, policy)
	fakeportal.Eventually(t, func() bool {
		return stateOf(testSvc(t, c)) == StateConnected &&
			countFakePath(p, http.MethodGet, "/sso/refresh") == 1
	})
	expiry := start.Add(8 * time.Minute)
	fakeportal.Eventually(t, func() bool { return p.Clock.HasWaiter(expiry) })

	p.Clock.Advance(8*time.Minute - 2*time.Second)
	now := p.Clock.Now()
	if err := st.Close(); err != nil {
		t.Fatalf("closing the store returned an error: %v", err)
	}
	s := testSvc(t, c)
	s.mu.Lock()
	sess, gen := s.sess, s.gen
	s.expiryDirty = true
	s.mu.Unlock()
	if c.persist(s, sess, gen) {
		t.Fatal("a snapshot against a closed store was reported as saved")
	}
	s.mu.Lock()
	dirty := s.dirtyLocked()
	retryAt := s.persistRetryAt
	s.mu.Unlock()
	if !dirty {
		t.Fatal("the failed snapshot did not keep the session dirty")
	}
	if !retryAt.After(expiry) {
		t.Fatalf("persistence retry is %v before the expiry, want after the deadline", expiry.Sub(retryAt))
	}
	if !retryAt.Equal(now.Add(RetryMin)) {
		t.Fatal("the persistence retry is not RetryMin after the failed snapshot")
	}

	p.Clock.Advance(expiry.Sub(p.Clock.Now()))
	fakeportal.Eventually(t, func() bool { return stateOf(testSvc(t, c)) == StateNotConnected })
	status := recoveryStatus(t, c)
	if status.Reason != "expired" {
		t.Fatalf("unsaved expiry priority left reason %q, want expired", status.Reason)
	}
	if got := countFakePath(p, http.MethodGet, "/sso/refresh"); got != 1 {
		t.Fatalf("the deadline sent %d renew request(s) in total, want only the pre-deadline recovery renewal", got)
	}
}

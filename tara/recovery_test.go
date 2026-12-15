package tara

// Tests of E3-T15: a stored session comes back after a restart without holding
// up Start, and a suspend of the machine is noticed. Every test here seeds a
// store and then builds a core on it, which is exactly what a restart is.

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// recoverySession stores what an earlier run of the daemon leaves behind: the
// enabled flag, the principal, and a session whose cookie the fake portal
// knows. It returns the cookie value, which the fake's Subject and Expire
// controls are asked about; no failure message prints it.
func recoverySession(t *testing.T, st *store.Store, p *fakeportal.Portal, expiresAt, unsettledSince time.Time) string {
	t.Helper()
	p.AddPerson(testPrincipalID, runPrincipalName)
	value := p.NewSession(testPrincipalID)
	now := p.Clock.Now()
	if err := st.SetServiceEnabled(runService, true, nil); err != nil {
		t.Fatalf("storing the enabled flag returned an error")
	}
	err := st.SaveLogin(store.Principal{ID: testPrincipalID, Name: runPrincipalName}, store.Session{
		Service:   runService,
		UserAgent: DefaultUserAgent,
		Cookies: []store.Cookie{{
			Name:     "__Host-SESSION",
			Value:    value,
			Domain:   "portal.test",
			HostOnly: true,
			Path:     "/",
			Secure:   true,
			HTTPOnly: true,
			// The browser cookie outlives the session the store records, so that
			// what a test checks is the session's expiry and not the jar's.
			Expires: expiresAt.Add(time.Hour).Unix(),
		}},
		ExpiresAt:      expiresAt.Unix(),
		RefreshedAt:    now.Unix(),
		UnsettledSince: unsettledSeconds(unsettledSince),
		CreatedAt:      now.Unix(),
	})
	if err != nil {
		t.Fatalf("storing the session returned an error")
	}
	return value
}

// recoveryStatus reads the status of the test service.
func recoveryStatus(t *testing.T, c *Core) Status {
	t.Helper()
	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error")
	}
	return status
}

// countRequests returns how many requests the fake portal received with this
// method and path.
func countRequests(p *fakeportal.Portal, method, path string) int {
	count := 0
	for _, rec := range p.Requests() {
		if rec.Method == method && rec.Path == path {
			count++
		}
	}
	return count
}

// recoveryStore is a store whose file a test can put a row in that the store
// itself refuses to read. The store holds SQLite's exclusive lock, so the file
// is edited by a short-lived second connection while the store is closed.
type recoveryStore struct {
	*store.Store
	dir string
}

// openRecoveryStore opens a store in a directory the test keeps the path of.
func openRecoveryStore(t *testing.T) *recoveryStore {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open returned an error: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return &recoveryStore{Store: st, dir: dir}
}

// rawSQL runs one statement against the store's file with the store closed,
// and leaves a store the test can build a core on. The store's API writes only
// rows it can read back, and a restart has to meet a row it cannot.
func (rs *recoveryStore) rawSQL(t *testing.T, stmt string, args ...any) {
	t.Helper()
	if err := rs.Store.Close(); err != nil {
		t.Fatalf("closing the store returned an error")
	}
	db, err := sql.Open("sqlite", filepath.Join(rs.dir, "broker.db"))
	if err != nil {
		t.Fatalf("opening the store's file returned an error")
	}
	if _, err := db.Exec(stmt, args...); err != nil {
		db.Close()
		t.Fatalf("the raw statement failed: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("closing the direct connection returned an error")
	}
	reopened, err := store.Open(rs.dir)
	if err != nil {
		t.Fatalf("reopening the store returned an error")
	}
	rs.Store = reopened
	t.Cleanup(func() { reopened.Close() })
}

// TestRecoverLiveSession checks the ordinary restart: the stored session is
// handed to the portal's own session check, which says it is alive, and the
// service becomes connected with the expiry the portal reports. The portal is
// left acting for a child, which the first operation must correct.
func TestRecoverLiveSession(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	now := p.Clock.Now()
	p.AddPerson(identityChildA, "Jaan Maasikas")
	p.AddChild(testPrincipalID, identityChildA)
	value := recoverySession(t, st, p, now.Add(time.Hour), time.Time{})
	p.SetSubject(value, identityChildA)
	p.ResetRequests()

	c := newTestCore(t, st, p, newTestService(p))
	s := testSvc(t, c)
	fakeportal.Eventually(t, func() bool { return stateOf(s) == StateConnected })

	status := recoveryStatus(t, c)
	if status.State != StateConnected {
		t.Fatalf("a recovered session is in state %q, want %q", status.State, StateConnected)
	}
	if status.Reason != "" {
		t.Fatalf("a recovered session has reason %q, want none", status.Reason)
	}
	if status.LastError != "" {
		t.Fatalf("a recovered session has the error %q, want none", status.LastError)
	}
	if status.Principal == nil {
		t.Fatalf("a recovered session has no principal")
	}
	if status.Principal.ID != testPrincipalID || status.Principal.Name != runPrincipalName {
		t.Fatalf("the recovered principal is not the stored one")
	}
	if status.Principal.Kind != "person" {
		t.Fatalf("the recovered principal is of kind %q, want %q", status.Principal.Kind, "person")
	}
	// The expiry is the portal's own, not the hour the store remembered: only
	// the session check can say how long the session really has left.
	if want := now.Add(refreshTTL); !status.ExpiresAt.Equal(want) {
		t.Fatalf("the recovered session expires %v after the restart, want %v (the portal's own lifetime)",
			status.ExpiresAt.Sub(now), refreshTTL)
	}
	if got := countRequests(p, http.MethodGet, "/sso/token-info"); got != 1 {
		t.Fatalf("the restart asked the portal's session check %d times, want once", got)
	}

	// The session check says who the session is, but not for whom it acts: the
	// operation has to switch the session back to the principal.
	result, subject, err := c.Run(context.Background(), runService, "", RunHooks{}, nopFn)
	if err != nil {
		t.Fatalf("an operation after recovery gave code %q, want none", CodeOf(err))
	}
	if result != "ok" {
		t.Fatalf("an operation after recovery did not return the handler's result")
	}
	if subject != wantPrincipal {
		t.Fatalf("an operation after recovery returned a subject that is not the principal")
	}
	if got := p.Subject(value); got != testPrincipalID {
		t.Fatalf("the session still acts for someone else after an operation as the principal")
	}
}

// TestRecoverExpiredByClock checks a session the store already knows has
// ended: nothing is asked of the portal and the row is removed.
func TestRecoverExpiredByClock(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	now := p.Clock.Now()
	recoverySession(t, st, p, now.Add(-time.Minute), time.Time{})
	p.ResetRequests()

	c := newTestCore(t, st, p, newTestService(p))

	status := recoveryStatus(t, c)
	if status.State != StateNotConnected {
		t.Fatalf("a session the store says has ended left the service in state %q, want %q", status.State, StateNotConnected)
	}
	if status.Reason != "expired" {
		t.Fatalf("a session the store says has ended left reason %q, want %q", status.Reason, "expired")
	}
	if status.Principal == nil || status.Principal.ID != testPrincipalID {
		t.Fatalf("an expired session lost the principal the store still holds")
	}
	if got := len(p.Requests()); got != 0 {
		t.Fatalf("a restart sent %d requests for a session the store says has ended, want none", got)
	}
	if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the stored session survived a restart that found it expired")
	}
}

// TestRecoverDeadOnPortal checks a session the store believes in and the
// portal has ended: the check says so and the session is dropped.
func TestRecoverDeadOnPortal(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	now := p.Clock.Now()
	value := recoverySession(t, st, p, now.Add(time.Hour), time.Time{})
	p.Expire(value)
	p.ResetRequests()

	c := newTestCore(t, st, p, newTestService(p))
	s := testSvc(t, c)
	fakeportal.Eventually(t, func() bool { return stateOf(s) == StateNotConnected })

	status := recoveryStatus(t, c)
	if status.State != StateNotConnected {
		t.Fatalf("a session the portal has ended left the service in state %q, want %q", status.State, StateNotConnected)
	}
	if status.Reason != "expired" {
		t.Fatalf("a session the portal has ended left reason %q, want %q", status.Reason, "expired")
	}
	if got := countRequests(p, http.MethodGet, "/sso/token-info"); got != 1 {
		t.Fatalf("the restart asked the portal's session check %d times, want once", got)
	}
	if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a session the portal has ended survived the restart")
	}
}

// TestRecoverUnreadable checks a session row the store cannot decode: it is
// removed, the service reports that it is unreadable, and the portal is not
// asked about a session nobody can use.
func TestRecoverUnreadable(t *testing.T) {
	rs := openRecoveryStore(t)
	p := fakeportal.New(t)
	now := p.Clock.Now()
	recoverySession(t, rs.Store, p, now.Add(time.Hour), time.Time{})
	rs.rawSQL(t, `UPDATE sessions SET cookies = ? WHERE service = ?`, `{"broken":`, runService)
	p.ResetRequests()

	c := newTestCore(t, rs.Store, p, newTestService(p))

	status := recoveryStatus(t, c)
	if status.State != StateNotConnected {
		t.Fatalf("an unreadable session left the service in state %q, want %q", status.State, StateNotConnected)
	}
	if status.Reason != "unreadable" {
		t.Fatalf("an unreadable session left reason %q, want %q", status.Reason, "unreadable")
	}
	if got := len(p.Requests()); got != 0 {
		t.Fatalf("a restart sent %d requests for a session it cannot read, want none", got)
	}
	if _, err := rs.Store.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the unreadable session row survived the restart")
	}
	if _, err := rs.Store.LoadPrincipal(runService); err != nil {
		t.Fatalf("removing an unreadable session removed the principal as well")
	}
}

// TestRecoverSessionWithoutPrincipal checks a session whose principal row is
// gone: the session cannot be used for anyone, so it is removed like an
// unreadable one.
func TestRecoverSessionWithoutPrincipal(t *testing.T) {
	rs := openRecoveryStore(t)
	p := fakeportal.New(t)
	now := p.Clock.Now()
	recoverySession(t, rs.Store, p, now.Add(time.Hour), time.Time{})
	rs.rawSQL(t, `DELETE FROM principals WHERE service = ?`, runService)
	p.ResetRequests()

	c := newTestCore(t, rs.Store, p, newTestService(p))

	status := recoveryStatus(t, c)
	if status.State != StateNotConnected {
		t.Fatalf("a session without a principal left the service in state %q, want %q", status.State, StateNotConnected)
	}
	if status.Reason != "unreadable" {
		t.Fatalf("a session without a principal left reason %q, want %q", status.Reason, "unreadable")
	}
	if status.Principal != nil {
		t.Fatalf("a service whose stored principal is gone reports one anyway")
	}
	if got := len(p.Requests()); got != 0 {
		t.Fatalf("a restart sent %d requests for a session without a principal, want none", got)
	}
	if _, err := rs.Store.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the session row of a principal that is gone survived the restart")
	}
}

// TestStartFailsOnStoreError checks the database the daemon cannot read: Start
// reports it and starts nothing, and nothing is deleted.
func TestStartFailsOnStoreError(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	now := p.Clock.Now()
	recoverySession(t, st, p, now.Add(time.Hour), time.Time{})

	c, err := New(testCoreOptions(st, p, newTestService(p)))
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if c == nil {
		t.Fatalf("New returned no core")
	}
	if err := st.Close(); err != nil {
		t.Fatalf("closing the store returned an error")
	}

	if err := c.Start(); err == nil {
		t.Fatalf("Start accepted a store it cannot read")
	}
	if got := stateOf(testSvc(t, c)); got != StateDisabled {
		t.Fatalf("a failed Start left the service in state %q, want %q", got, StateDisabled)
	}
	if got := len(p.Requests()); got != 0 {
		t.Fatalf("a failed Start sent %d requests to the portal, want none", got)
	}
	c.Close()
}

// TestRecoverTransportErrorKeepsSession checks a restart that cannot get an
// answer from the portal's session check, both when the request fails in the
// transport and when the portal answers a server error: the session is kept,
// the failure is recorded, the next attempt follows one RetryMin later, and it
// succeeds when the portal answers again.
func TestRecoverTransportErrorKeepsSession(t *testing.T) {
	faults := []struct {
		name string
		set  func(*fakeportal.Portal)
	}{
		{
			name: "transport failure",
			set: func(p *fakeportal.Portal) {
				p.TransportErrorNext(http.MethodGet, "/sso/token-info")
			},
		},
		{
			name: "portal answers 502",
			set: func(p *fakeportal.Portal) {
				p.FailNext(http.MethodGet, "/sso/token-info", http.StatusBadGateway, "")
			},
		},
	}
	for _, fault := range faults {
		t.Run(fault.name, func(t *testing.T) {
			p := fakeportal.New(t)
			st := testStore(t)
			now := p.Clock.Now()
			recoverySession(t, st, p, now.Add(time.Hour), time.Time{})
			fault.set(p)
			p.ResetRequests()

			c := newTestCore(t, st, p, newTestService(p))
			s := testSvc(t, c)

			fakeportal.Eventually(t, func() bool {
				s.mu.Lock()
				defer s.mu.Unlock()
				return s.lastErr == CodeUpstream && !s.recoverRetryAt.IsZero()
			})
			s.mu.Lock()
			delay, retryAt, state := s.recoverBackoff, s.recoverRetryAt, s.state
			s.mu.Unlock()

			if state != StateRecovering {
				t.Fatalf("a restart that did not get an answer left the service in state %q, want %q", state, StateRecovering)
			}
			if delay != RetryMin {
				t.Fatalf("the first retry waits %v, want %v", delay, RetryMin)
			}
			if want := now.Add(RetryMin); !retryAt.Equal(want) {
				t.Fatalf("the first retry is %v after the restart, want %v", retryAt.Sub(now), RetryMin)
			}
			if _, err := st.LoadSession(runService); err != nil {
				t.Fatalf("a restart that did not get an answer lost the stored session")
			}

			p.Clock.AdvanceUntil(t, time.Second, func() bool { return stateOf(s) == StateConnected })

			status := recoveryStatus(t, c)
			if status.State != StateConnected {
				t.Fatalf("the retried recovery left the service in state %q, want %q", status.State, StateConnected)
			}
			if status.LastError != "" {
				t.Fatalf("a recovered session has the error %q, want none", status.LastError)
			}
			if want := now.Add(refreshTTL); !status.ExpiresAt.Equal(want) {
				t.Fatalf("the recovered session does not carry the expiry the session check reported")
			}
			if got := countRequests(p, http.MethodGet, "/sso/token-info"); got != 2 {
				t.Fatalf("the restart asked the portal's session check %d times, want the failed one and its retry", got)
			}
		})
	}
}

// TestRecoverRetriesUntilStoredExpiry checks a restart that can never reach
// the portal: recovery is retried with backoff, and once the lifetime the
// store recorded has passed there is nothing left to recover, so the session
// is dropped without another request.
func TestRecoverRetriesUntilStoredExpiry(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	now := p.Clock.Now()
	recoverySession(t, st, p, now.Add(time.Hour), time.Time{})
	p.FailAlways(http.MethodGet, "/sso/token-info", http.StatusBadGateway, "")
	p.ResetRequests()

	c := newTestCore(t, st, p, newTestService(p))
	s := testSvc(t, c)

	p.Clock.AdvanceUntil(t, time.Minute, func() bool { return stateOf(s) == StateNotConnected })

	// The session was only given up because the lifetime the store recorded had
	// passed: expiring on the way there would throw away a session nobody had
	// asked the portal about yet.
	if got := p.Clock.Now(); got.Before(now.Add(time.Hour)) {
		t.Fatalf("the session was given up %v after the restart, want the stored hour to pass first", got.Sub(now))
	}
	status := recoveryStatus(t, c)
	if status.State != StateNotConnected {
		t.Fatalf("a session that could not be recovered left the service in state %q, want %q", status.State, StateNotConnected)
	}
	if status.Reason != "expired" {
		t.Fatalf("a session that could not be recovered left reason %q, want %q", status.Reason, "expired")
	}
	if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a session that could not be recovered survived its stored expiry")
	}
	if got := countRequests(p, http.MethodGet, "/sso/token-info"); got < 2 {
		t.Fatalf("the restart asked the portal's session check %d times, want more than one attempt", got)
	}
}

// TestNoTimeJumpAfterIdle checks that time passing while a service has no
// session is not a suspend: the session the login then establishes must not be
// sent to recovery.
func TestNoTimeJumpAfterIdle(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	c := newTestCore(t, st, p, newTestService(p))
	s := testSvc(t, c)

	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("Enable returned an error")
	}
	if got := stateOf(s); got != StateNotConnected {
		t.Fatalf("an enabled service without a session is in state %q, want %q", got, StateNotConnected)
	}
	// The worker takes the wake the Enable left and parks in a wait with no
	// timer, which is what an idle service without a session does. Nothing can
	// change while the clock stands still, so this is a settle and not a guess.
	fakeportal.Eventually(t, func() bool { return len(s.wake) == 0 })
	fakeportal.Never(t, func() bool { return stateOf(s) != StateNotConnected })

	// An hour passes without a session, and only then does the owner log in.
	p.Clock.Advance(time.Hour)
	connectSession(t, c, p)
	if got := stateOf(s); got != StateConnected {
		t.Fatalf("the service is in state %q after a login, want %q", got, StateConnected)
	}

	fakeportal.Never(t, func() bool { return stateOf(s) != StateConnected })
	if got := countRequests(p, http.MethodGet, "/sso/token-info"); got != 0 {
		t.Fatalf("a session established after an idle hour was sent to the session check %d times, want none", got)
	}
}

// TestStartDoesNotBlock checks that a restart does not wait for the portal:
// Start returns while the session check is still held, and the service says it
// is recovering.
func TestStartDoesNotBlock(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	now := p.Clock.Now()
	recoverySession(t, st, p, now.Add(time.Hour), time.Time{})
	release := p.Hold(http.MethodGet, "/sso/token-info")
	defer release()

	started := time.Now()
	c, err := New(testCoreOptions(st, p, newTestService(p)))
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error")
	}
	t.Cleanup(c.Close)
	if elapsed := time.Since(started); elapsed > 100*time.Millisecond {
		t.Fatalf("Start waited %v for the portal, want it to return at once", elapsed)
	}
	if got := stateOf(testSvc(t, c)); got != StateRecovering {
		t.Fatalf("a service whose session check is in flight is in state %q, want %q", got, StateRecovering)
	}
	// What the store remembers of the principal is an id and a name: the kind
	// is fixed and the relation waits for discovery, which cannot run while the
	// session check holds the worker.
	status := recoveryStatus(t, c)
	if status.Principal == nil {
		t.Fatalf("a service recovering a stored session has no principal")
	}
	if status.Principal.Kind != "person" {
		t.Fatalf("the stored principal is of kind %q, want %q", status.Principal.Kind, "person")
	}
	if status.Principal.Relation != "" {
		t.Fatalf("a principal read from the store has relation %q, want none until discovery", status.Principal.Relation)
	}

	// The check really is in flight: the worker sent it, and Start did not wait
	// for it.
	p.WaitRequest(t, http.MethodGet, "/sso/token-info")
}

// TestDisableDuringRecovery checks a recovery that is overtaken by Disable:
// the session check that was in flight may not bring the service back.
func TestDisableDuringRecovery(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	now := p.Clock.Now()
	recoverySession(t, st, p, now.Add(time.Hour), time.Time{})
	release := p.Hold(http.MethodGet, "/sso/token-info")
	defer release()

	c := newTestCore(t, st, p, newTestService(p))
	s := testSvc(t, c)
	if got := stateOf(s); got != StateRecovering {
		t.Fatalf("a service whose session check is in flight is in state %q, want %q", got, StateRecovering)
	}
	p.WaitRequest(t, http.MethodGet, "/sso/token-info")

	if err := c.Disable(runService, "admin"); err != nil {
		t.Fatalf("Disable returned an error")
	}
	release()

	// The check answers 200 for the session that no longer exists; the answer
	// must change nothing.
	fakeportal.Never(t, func() bool { return stateOf(s) != StateDisabled })
	status := recoveryStatus(t, c)
	if status.State != StateDisabled {
		t.Fatalf("a disabled service is in state %q after its recovery finished, want %q", status.State, StateDisabled)
	}
	if status.Reason != "" {
		t.Fatalf("a disabled service has reason %q, want none", status.Reason)
	}
	if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a recovery that finished after Disable stored a session")
	}
}

// waitRegisteredClock counts the timers the core asks for and remembers how long
// the last one asked to wait, both raised only after the clock has taken the
// timer: a test that acts on seeing them cannot race the registration. The
// requested wait is what tells two timers apart when the count alone would not:
// the same registration may happen twice in a row.
type waitRegisteredClock struct {
	inner     Clock
	waits     atomic.Int64
	requested atomic.Int64 // the last requested wait, in nanoseconds
}

func (c *waitRegisteredClock) Now() time.Time { return c.inner.Now() }

func (c *waitRegisteredClock) After(d time.Duration) <-chan time.Time {
	ch := c.inner.After(d)
	c.requested.Store(int64(d))
	c.waits.Add(1)
	return ch
}

// TestTimeJumpTriggersRecovery checks a machine that was suspended while the
// worker was waiting: the clock jumps an hour in one step, and the session the
// worker believed in is put to the portal's session check before anything else
// uses it.
func TestTimeJumpTriggersRecovery(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	now := p.Clock.Now()
	recoverySession(t, st, p, now.Add(time.Hour), time.Time{})
	clock := &waitRegisteredClock{inner: p.Clock}
	c, err := New(Options{
		Store:      st,
		Services:   []Service{newTestService(p)},
		Clock:      clock,
		Transport:  p.Transport(),
		TARABase:   p.TARAURL,
		GovSSOHost: "govsso.test",
	})
	if err != nil {
		t.Fatalf("New returned an error")
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error")
	}
	t.Cleanup(c.Close)
	s := testSvc(t, c)

	// Recovery takes no timer, so the first one the clock is asked for is the
	// connected wait of the recovered session: the worker is really waiting when
	// it appears, and nothing before it can be missed.
	fakeportal.Eventually(t, func() bool { return clock.waits.Load() > 0 })
	p.ResetRequests()

	p.Clock.Advance(time.Hour)

	fakeportal.Eventually(t, func() bool { return stateOf(s) == StateNotConnected })
	status := recoveryStatus(t, c)
	if status.State != StateNotConnected {
		t.Fatalf("a session the portal ended while the machine slept left the service in state %q, want %q",
			status.State, StateNotConnected)
	}
	if status.Reason != "expired" {
		t.Fatalf("a session the portal ended while the machine slept left reason %q, want %q", status.Reason, "expired")
	}
	if got := countRequests(p, http.MethodGet, "/sso/token-info"); got != 1 {
		t.Fatalf("the suspend sent the session check %d times, want once", got)
	}
	// The session check comes first: a refresh would have extended a session the
	// portal had already ended.
	if got := refreshCount(p); got != 0 {
		t.Fatalf("the worker refreshed %d times after the suspend, want the session check first", got)
	}
	if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the session of a machine that slept survived the restart")
	}
}

// TestUnsettledSurvivesRestart checks that the doubt of an earlier run is not
// forgotten: the recovered session is flagged in memory and the row keeps its
// timestamp.
func TestUnsettledSurvivesRestart(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	now := p.Clock.Now()
	flagged := now.Add(-time.Minute)
	recoverySession(t, st, p, now.Add(time.Hour), flagged)

	c := newTestCore(t, st, p, newTestService(p))
	s := testSvc(t, c)
	fakeportal.Eventually(t, func() bool { return stateOf(s) == StateConnected })

	status := recoveryStatus(t, c)
	if !status.Unsettled {
		t.Fatalf("the recovered session is not flagged although the store recorded a doubt about it")
	}
	stored, err := st.LoadSession(runService)
	if err != nil {
		t.Fatalf("reading the stored session returned an error")
	}
	if got := stored.UnsettledSince; got != flagged.Unix() {
		t.Fatalf("the stored row's unsettled time changed across the restart")
	}
}

// TestRecoverClearsRefreshBackoff checks that a session which comes back through
// the session check starts its refresh schedule over: the delay a failure
// before the suspend left behind must not be carried into the recovered state.
func TestRecoverClearsRefreshBackoff(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	// The portal's own session outlives the suspend, so the recovery succeeds.
	p.SetTTL(2 * time.Hour)
	clock := &waitRegisteredClock{inner: p.Clock}
	c, err := New(Options{
		Store:      st,
		Services:   []Service{newTestService(p)},
		Clock:      clock,
		Transport:  p.Transport(),
		TARABase:   p.TARAURL,
		GovSSOHost: "govsso.test",
	})
	if err != nil {
		t.Fatalf("New returned an error")
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error")
	}
	t.Cleanup(c.Close)
	start := connectForRefresh(t, c, p)
	f := &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: start}

	// The connected wait of the fresh session asks for minutes, not for the retry
	// delay: that is what makes the retry timer recognisable later on, and it
	// cannot be confused with this wait being registered a second time.
	fakeportal.Eventually(t, func() bool { return clock.requested.Load() > int64(RetryMin) })

	// One failed refresh leaves the first backoff behind.
	p.FailAlways(http.MethodGet, "/sso/refresh", http.StatusBadGateway, "")
	advanceToRefresh(t, f, time.Minute)
	waitRefreshFailure(t, f, RetryMin, start)
	// The worker waits for its retry, which it asks to wait exactly RetryMin: the
	// connected wait asks for minutes, so a registration of that wait repeated
	// once more cannot be taken for the retry timer.
	fakeportal.Eventually(t, func() bool { return clock.requested.Load() == int64(RetryMin) })

	// The machine then sleeps for an hour, which the worker has to see as a
	// suspend rather than as an ordinary wait. The failed refresh already asked
	// the session check once, so only the check of the suspend is counted.
	p.ResetRequests()
	p.Clock.Advance(time.Hour)

	// The session check answers, which clears the error the failed refresh left.
	fakeportal.Eventually(t, func() bool {
		f.s.mu.Lock()
		defer f.s.mu.Unlock()
		return f.s.lastErr == ""
	})
	if got := countRequests(p, http.MethodGet, "/sso/token-info"); got != 1 {
		t.Fatalf("the suspend sent the session check %d times, want once", got)
	}
	f.s.mu.Lock()
	delay, retryAt, state := f.s.refreshBackoff, f.s.refreshRetryAt, f.s.state
	f.s.mu.Unlock()
	if state != StateConnected {
		t.Fatalf("the recovered session is in state %q, want %q", state, StateConnected)
	}
	if delay != 0 {
		t.Fatalf("the recovered session still carries the %v backoff of the failure before the suspend", delay)
	}
	if !retryAt.IsZero() {
		t.Fatalf("the recovered session still has a refresh retry pending")
	}

	// The first failure after the recovery waits RetryMin again, not the doubled
	// delay it would use had the old backoff survived.
	attempt := advanceToRefresh(t, f, time.Minute)
	retryAt = waitRefreshFailure(t, f, RetryMin, start)
	checkDelay(t, "the first retry after the recovery", retryAt, attempt.due, attempt.seen, RetryMin)
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a failed refresh after the recovery left the service in state %q, want %q", got, StateConnected)
	}
}

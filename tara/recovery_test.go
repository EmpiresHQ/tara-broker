package tara

// Tests of E3-T15: a stored session comes back after a restart without holding
// up Start, and a suspend of the machine is noticed. Every test here seeds a
// store and then builds a core on it, which is exactly what a restart is.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"sort"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
	"github.com/EmpiresHQ/tara-broker/testutil/storetest"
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
	dir  string
	keys *store.Keyring
}

// openRecoveryStore opens a store in a directory the test keeps the path of.
func openRecoveryStore(t *testing.T) *recoveryStore {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	st := storetest.Open(t, dir)
	keyring := store.NewKeyring(st, func() time.Time { return time.Unix(1700000000, 0) }, 1000,
		func(_, password string) bool { return password == storetest.TestPassword })
	// Keep a keyring that can seal malformed test values with the same open key.
	if res := keyring.Unlock(storetest.TestPassword); res.Status != store.UnlockUnlocked {
		t.Fatalf("reopening the test keyring: %q", res.Status)
	}
	return &recoveryStore{Store: st, dir: dir, keys: keyring}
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
	rs.Store = storetest.Open(t, rs.dir)
	rs.keys = store.NewKeyring(rs.Store, func() time.Time { return time.Unix(1700000000, 0) }, 1000,
		func(_, password string) bool { return password == storetest.TestPassword })
	if res := rs.keys.Unlock(storetest.TestPassword); res.Status != store.UnlockUnlocked {
		t.Fatalf("reopening the test keyring: %q", res.Status)
	}
}

func (rs *recoveryStore) sealCookies(t *testing.T, service, plaintext string) string {
	t.Helper()
	sealed, err := rs.keys.Encrypt([]byte(plaintext), "tara-broker:session:cookies:v1:"+service)
	if err != nil {
		t.Fatalf("sealing malformed cookies: %v", err)
	}
	return sealed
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
	rs.rawSQL(t, `UPDATE sessions SET cookies = ? WHERE service = ?`, rs.sealCookies(t, runService, `{"broken":`), runService)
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
	advanceToRefresh(t, f)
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
	attempt := advanceToRefresh(t, f)
	retryAt = waitRefreshFailure(t, f, RetryMin, start)
	checkDelay(t, "the first retry after the recovery", retryAt, attempt.due, attempt.seen, RetryMin)
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a failed refresh after the recovery left the service in state %q, want %q", got, StateConnected)
	}
}

// sortedEffective returns copies of the effective grants in a stable order for
// comparisons. Failure messages never print personal codes or whole structs.
func sortedEffective(grants []store.Grant) []store.Grant {
	out := append([]store.Grant(nil), grants...)
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Service != b.Service {
			return a.Service < b.Service
		}
		if a.PrincipalID != b.PrincipalID {
			return a.PrincipalID < b.PrincipalID
		}
		if a.ActorID != b.ActorID {
			return a.ActorID < b.ActorID
		}
		if a.Write != b.Write {
			return !a.Write
		}
		if len(a.Tools) != len(b.Tools) {
			return len(a.Tools) < len(b.Tools)
		}
		for k := range a.Tools {
			if a.Tools[k].Name != b.Tools[k].Name {
				return a.Tools[k].Name < b.Tools[k].Name
			}
			if a.Tools[k].Write != b.Tools[k].Write {
				return !a.Tools[k].Write
			}
		}
		return false
	})
	return out
}

// expectEffectiveGrants fails unless the token's effective grants are exactly
// the wanted exact triples. It reports only counts and field names.
func expectEffectiveGrants(t *testing.T, st *store.Store, tokenID int64, what string, want []store.Grant) {
	t.Helper()
	got, err := st.EffectiveGrants(tokenID)
	if err != nil {
		t.Fatalf("%s: EffectiveGrants returned an error: %v", what, err)
	}
	g := sortedEffective(got)
	w := sortedEffective(want)
	if len(g) != len(w) {
		t.Fatalf("%s: EffectiveGrants returned %d triples, want %d", what, len(g), len(w))
	}
	for i := range w {
		if g[i].Service != w[i].Service {
			t.Errorf("%s: triple %d Service differs", what, i)
		}
		if g[i].PrincipalID != w[i].PrincipalID {
			t.Errorf("%s: triple %d PrincipalID differs", what, i)
		}
		if g[i].ActorID != w[i].ActorID {
			t.Errorf("%s: triple %d ActorID differs", what, i)
		}
		if g[i].Write != w[i].Write {
			t.Errorf("%s: triple %d Write differs", what, i)
		}
		if g[i].Selector != "" || g[i].PersonID != 0 || g[i].OwnerID != 0 {
			t.Errorf("%s: triple %d still carries selector configuration", what, i)
		}
		if (g[i].Tools == nil) != (w[i].Tools == nil) || len(g[i].Tools) != len(w[i].Tools) {
			t.Errorf("%s: triple %d Tools differ", what, i)
			continue
		}
		for k := range w[i].Tools {
			if g[i].Tools[k] != w[i].Tools[k] {
				t.Errorf("%s: triple %d tool %d differs", what, i, k)
			}
		}
	}
}

// TestGrantReconnect checks the tara hooks of the grant scope. After a restart
// recovery confirms the same owner but clears represented readiness, so stale
// actors cannot activate until a fresh discovery succeeds. Ordinary
// disconnection keeps the confirmed scope; a new login resets readiness until
// discovery, disable clears the scope, and a different owner never inherits the
// previous owner's rules.
func TestGrantReconnect(t *testing.T) {
	t.Run("recovery", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(72 * time.Hour)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		p.AddPerson(registryChildCode, registryChildName)
		p.AddChild(registryOwnerCode, registryChildCode)
		dir := filepath.Join(t.TempDir(), "state")
		st := openSelfStore(t, dir)
		now := p.Clock.Now()
		if err := st.SetServiceEnabled(runService, true, nil); err != nil {
			t.Fatalf("seeding the enabled flag: %v", err)
		}
		err := st.SaveLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, store.Session{
			Service:     runService,
			UserAgent:   DefaultUserAgent,
			Cookies:     []store.Cookie{{Name: "__Host-SESSION", Value: p.NewSession(registryOwnerCode), Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true, Expires: now.Add(72 * time.Hour).Unix()}},
			ExpiresAt:   now.Add(48 * time.Hour).Unix(),
			RefreshedAt: now.Unix(),
			CreatedAt:   now.Unix(),
			LoginPerson: true,
		})
		if err != nil {
			t.Fatalf("seeding the verified login: %v", err)
		}
		hash := make([]byte, 32)
		hash[0] = 7
		tok, err := st.CreateToken("grant-reconnect-recovery", hash, []store.Grant{
			{Service: runService, Selector: store.GrantSelf},
			{Service: runService, Selector: store.GrantAllRepresented},
		}, now.Unix(), nil)
		if err != nil {
			t.Fatalf("creating the token: %v", err)
		}
		if err := st.ReplaceActors(runService, registryOwnerCode, []store.ActorRow{
			{ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: now.Unix()},
			{ID: registryChildCode, Name: registryChildName, Kind: "person", Relation: "CHILD1", Switchable: "unknown", CheckedAt: now.Unix()},
		}); err != nil {
			t.Fatalf("seeding the actor cache: %v", err)
		}
		self := store.Grant{Service: runService, PrincipalID: registryOwnerCode, ActorID: registryOwnerCode}
		child := store.Grant{Service: runService, PrincipalID: registryOwnerCode, ActorID: registryChildCode}
		expectEffectiveGrants(t, st, tok.ID, "before the restart", []store.Grant{self, child})

		p.ResetRequests()
		release := p.Hold(http.MethodGet, "/api/auth/representatives")
		defer release()
		c := newTestCore(t, st, p, newTestService(p))
		fakeportal.Eventually(t, func() bool { return stateOf(testSvc(t, c)) == StateConnected })
		// Recovery succeeded but the fresh discovery has not finished: the old
		// roster must not activate represented grants.
		expectEffectiveGrants(t, st, tok.ID, "after recovery before discovery", []store.Grant{self})
		release()
		fakeportal.Eventually(t, func() bool {
			got, err := st.EffectiveGrants(tok.ID)
			return err == nil && len(got) == 2
		})
		expectEffectiveGrants(t, st, tok.ID, "after the recovery discovery", []store.Grant{self, child})
	})

	t.Run("relogin", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(48 * time.Hour)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		p.AddPerson(registryChildCode, registryChildName)
		p.AddChild(registryOwnerCode, registryChildCode)
		st := testStore(t)
		c := newTestCore(t, st, p, newTestService(p))
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service: %v", err)
		}
		completeLogin(t, c, p, registryOwnerCode)
		fakeportal.Eventually(t, func() bool {
			actors, err := c.Actors(runService)
			return err == nil && len(actors) == 2
		})
		hash := make([]byte, 32)
		hash[0] = 8
		tok, err := st.CreateToken("grant-reconnect-relogin", hash, []store.Grant{
			{Service: runService, Selector: store.GrantSelf},
			{Service: runService, Selector: store.GrantAllRepresented},
		}, p.Clock.Now().Unix(), nil)
		if err != nil {
			t.Fatalf("creating the token: %v", err)
		}
		self := store.Grant{Service: runService, PrincipalID: registryOwnerCode, ActorID: registryOwnerCode}
		child := store.Grant{Service: runService, PrincipalID: registryOwnerCode, ActorID: registryChildCode}
		expectEffectiveGrants(t, st, tok.ID, "after the first login", []store.Grant{self, child})

		// Ordinary disconnection keeps the last confirmed scope.
		if err := st.DeleteSession(runService); err != nil {
			t.Fatalf("removing the session: %v", err)
		}
		expectEffectiveGrants(t, st, tok.ID, "while disconnected", []store.Grant{self, child})

		// A restart on the disconnected store and a new login of the same owner
		// clear represented readiness until the fresh discovery completes.
		c.Close()
		c = newTestCore(t, st, p, newTestService(p))
		release := p.Hold(http.MethodGet, "/api/auth/representatives")
		completeLogin(t, c, p, registryOwnerCode)
		expectEffectiveGrants(t, st, tok.ID, "after re-login before discovery", []store.Grant{self})
		release()
		fakeportal.Eventually(t, func() bool {
			got, err := st.EffectiveGrants(tok.ID)
			return err == nil && len(got) == 2
		})
		expectEffectiveGrants(t, st, tok.ID, "after the re-login discovery", []store.Grant{self, child})

		// Disable clears the confirmed scope; enabling alone does not restore it.
		if err := c.Disable(runService, "admin"); err != nil {
			t.Fatalf("Disable: %v", err)
		}
		expectEffectiveGrants(t, st, tok.ID, "after disable", nil)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("Enable: %v", err)
		}
		expectEffectiveGrants(t, st, tok.ID, "after enable alone", nil)
		completeLogin(t, c, p, registryOwnerCode)
		fakeportal.Eventually(t, func() bool {
			got, err := st.EffectiveGrants(tok.ID)
			return err == nil && len(got) == 2
		})
		expectEffectiveGrants(t, st, tok.ID, "after the enabled login", []store.Grant{self, child})

		// A different person with the same display name logging in to the same
		// service never receives the previous owner's rules.
		p.AddPerson(pinNamesakeCode, registryOwnerName)
		if err := st.DeleteSession(runService); err != nil {
			t.Fatalf("removing the session before the different owner login: %v", err)
		}
		c.Close()
		c = newTestCore(t, st, p, newTestService(p))
		completeLogin(t, c, p, pinNamesakeCode)
		fakeportal.Eventually(t, func() bool {
			actors, err := c.Actors(runService)
			return err == nil && len(actors) == 1 && actors[0].ID == pinNamesakeCode
		})
		expectEffectiveGrants(t, st, tok.ID, "after a different owner login", nil)
	})
}

// TestRecoveryClearsCachedRosterReadiness checks that entering a recovery
// generation on startup and on a time jump clears represented readiness before
// the service is recovering, so a blocked or failing recovery cannot keep
// stale represented grants effective. Only a fresh successful discovery
// restores them.
func TestRecoveryClearsCachedRosterReadiness(t *testing.T) {
	t.Run("startup", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(72 * time.Hour)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		p.AddPerson(registryChildCode, registryChildName)
		p.AddChild(registryOwnerCode, registryChildCode)
		dir := filepath.Join(t.TempDir(), "state")
		st := openSelfStore(t, dir)
		now := p.Clock.Now()
		if err := st.SetServiceEnabled(runService, true, nil); err != nil {
			t.Fatalf("seeding the enabled flag: %v", err)
		}
		err := st.SaveLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, store.Session{
			Service:     runService,
			UserAgent:   DefaultUserAgent,
			Cookies:     []store.Cookie{{Name: "__Host-SESSION", Value: p.NewSession(registryOwnerCode), Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true, Expires: now.Add(72 * time.Hour).Unix()}},
			ExpiresAt:   now.Add(48 * time.Hour).Unix(),
			RefreshedAt: now.Unix(),
			CreatedAt:   now.Unix(),
			LoginPerson: true,
		})
		if err != nil {
			t.Fatalf("seeding the verified login: %v", err)
		}
		hash := make([]byte, 32)
		hash[0] = 9
		tok, err := st.CreateToken("grant-recovery-startup", hash, []store.Grant{
			{Service: runService, Selector: store.GrantSelf},
			{Service: runService, Selector: store.GrantAllRepresented},
		}, now.Unix(), nil)
		if err != nil {
			t.Fatalf("creating the token: %v", err)
		}
		if err := st.ReplaceActors(runService, registryOwnerCode, []store.ActorRow{
			{ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: now.Unix()},
			{ID: registryChildCode, Name: registryChildName, Kind: "person", Relation: "CHILD1", Switchable: "unknown", CheckedAt: now.Unix()},
		}); err != nil {
			t.Fatalf("seeding the actor cache: %v", err)
		}
		self := store.Grant{Service: runService, PrincipalID: registryOwnerCode, ActorID: registryOwnerCode}
		child := store.Grant{Service: runService, PrincipalID: registryOwnerCode, ActorID: registryChildCode}
		expectEffectiveGrants(t, st, tok.ID, "before the restart", []store.Grant{self, child})

		release := p.Hold(http.MethodGet, "/sso/token-info")
		defer release()
		c := newTestCore(t, st, p, newTestService(p))
		if got := stateOf(testSvc(t, c)); got != StateRecovering {
			t.Fatalf("a blocked startup recovery left the service in state %q, want %q", got, StateRecovering)
		}
		expectEffectiveGrants(t, st, tok.ID, "while startup recovery is blocked", []store.Grant{self})

		release()
		fakeportal.Eventually(t, func() bool {
			got, err := st.EffectiveGrants(tok.ID)
			return err == nil && len(got) == 2
		})
		expectEffectiveGrants(t, st, tok.ID, "after the fresh recovery discovery", []store.Grant{self, child})
	})

	t.Run("time jump", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(72 * time.Hour)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		p.AddPerson(registryChildCode, registryChildName)
		p.AddChild(registryOwnerCode, registryChildCode)
		st := testStore(t)
		c := newTestCore(t, st, p, newTestService(p))
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service: %v", err)
		}
		completeLogin(t, c, p, registryOwnerCode)
		fakeportal.Eventually(t, func() bool {
			actors, err := c.Actors(runService)
			return err == nil && len(actors) == 2
		})
		hash := make([]byte, 32)
		hash[0] = 10
		tok, err := st.CreateToken("grant-recovery-jump", hash, []store.Grant{
			{Service: runService, Selector: store.GrantSelf},
			{Service: runService, Selector: store.GrantAllRepresented},
		}, p.Clock.Now().Unix(), nil)
		if err != nil {
			t.Fatalf("creating the token: %v", err)
		}
		self := store.Grant{Service: runService, PrincipalID: registryOwnerCode, ActorID: registryOwnerCode}
		child := store.Grant{Service: runService, PrincipalID: registryOwnerCode, ActorID: registryChildCode}
		expectEffectiveGrants(t, st, tok.ID, "before the time jump", []store.Grant{self, child})

		release := p.Hold(http.MethodGet, "/sso/token-info")
		defer release()
		s := testSvc(t, c)
		s.mu.Lock()
		gen := s.gen
		s.mu.Unlock()
		c.timeJump(s, gen)
		s.signal()
		fakeportal.Eventually(t, func() bool { return stateOf(s) == StateRecovering })
		expectEffectiveGrants(t, st, tok.ID, "while the time-jump recovery is blocked", []store.Grant{self})

		release()
		fakeportal.Eventually(t, func() bool {
			got, err := st.EffectiveGrants(tok.ID)
			return err == nil && len(got) == 2
		})
		expectEffectiveGrants(t, st, tok.ID, "after the time-jump recovery discovery", []store.Grant{self, child})
	})
}

// TestStartFailsWhenRosterResetFails checks that a startup recovery does not
// begin when clearing represented readiness fails: Start returns the error and
// sends nothing to the portal.
func TestStartFailsWhenRosterResetFails(t *testing.T) {
	p := fakeportal.New(t)
	p.SetTTL(72 * time.Hour)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	rs := openRecoveryStore(t)
	now := p.Clock.Now()
	if err := rs.Store.SetServiceEnabled(runService, true, nil); err != nil {
		t.Fatalf("seeding the enabled flag: %v", err)
	}
	err := rs.Store.SaveLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, store.Session{
		Service:     runService,
		UserAgent:   DefaultUserAgent,
		Cookies:     []store.Cookie{{Name: "__Host-SESSION", Value: p.NewSession(registryOwnerCode), Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true, Expires: now.Add(72 * time.Hour).Unix()}},
		ExpiresAt:   now.Add(48 * time.Hour).Unix(),
		RefreshedAt: now.Unix(),
		CreatedAt:   now.Unix(),
		LoginPerson: true,
	})
	if err != nil {
		t.Fatalf("seeding the verified login: %v", err)
	}
	rs.rawSQL(t, `CREATE TRIGGER block_roster_reset BEFORE UPDATE ON grant_scope
		WHEN NEW.roster_ready = 0 BEGIN SELECT RAISE(ABORT, 'test'); END`)
	p.ResetRequests()

	c, err := New(testCoreOptions(rs.Store, p, newTestService(p)))
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Start(); err == nil {
		t.Fatal("Start returned nil while clearing represented readiness failed")
	}
	if got := countRequests(p, http.MethodGet, "/sso/token-info"); got != 0 {
		t.Fatalf("a failed startup reset sent %d session check request(s), want none", got)
	}
}

// TestTimeJumpResetFailureSuppressesAndRetries checks that a time jump whose
// roster readiness reset fails suppresses represented grants immediately and
// retries the failed reset before accepting recovery; only a successful retry
// followed by fresh discovery restores the matching grants.
func TestTimeJumpResetFailureSuppressesAndRetries(t *testing.T) {
	p := fakeportal.New(t)
	p.SetTTL(72 * time.Hour)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	p.AddPerson(registryChildCode, registryChildName)
	p.AddChild(registryOwnerCode, registryChildCode)
	rs := openRecoveryStore(t)
	now := p.Clock.Now()

	blockHash := make([]byte, 32)
	blockHash[0] = 11
	blockTok, err := rs.Store.CreateToken("block-roster-reset", blockHash, nil, now.Unix(), nil)
	if err != nil {
		t.Fatalf("creating the blocking token: %v", err)
	}
	rs.rawSQL(t, `CREATE TRIGGER block_roster_reset BEFORE UPDATE ON grant_scope
		WHEN NEW.roster_ready = 0
		  AND EXISTS(SELECT 1 FROM tokens WHERE label = 'block-roster-reset' AND revoked_at IS NULL)
		BEGIN SELECT RAISE(ABORT, 'test'); END`)

	c := newTestCore(t, rs.Store, p, newTestService(p))
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	completeLogin(t, c, p, registryOwnerCode)
	fakeportal.Eventually(t, func() bool {
		actors, err := c.Actors(runService)
		return err == nil && len(actors) == 2
	})
	grantHash := make([]byte, 32)
	grantHash[0] = 12
	tok, err := rs.Store.CreateToken("grant-jump-reset-fail", grantHash, []store.Grant{
		{Service: runService, Selector: store.GrantSelf},
		{Service: runService, Selector: store.GrantAllRepresented},
	}, p.Clock.Now().Unix(), nil)
	if err != nil {
		t.Fatalf("creating the grant token: %v", err)
	}
	self := store.Grant{Service: runService, PrincipalID: registryOwnerCode, ActorID: registryOwnerCode}
	child := store.Grant{Service: runService, PrincipalID: registryOwnerCode, ActorID: registryChildCode}
	expectEffectiveGrants(t, rs.Store, tok.ID, "before the time jump", []store.Grant{self, child})

	s := testSvc(t, c)
	s.mu.Lock()
	gen := s.gen
	s.mu.Unlock()
	beforeChecks := countRequests(p, http.MethodGet, "/sso/token-info")
	c.timeJump(s, gen)
	s.signal()
	fakeportal.Eventually(t, func() bool { return stateOf(s) == StateRecovering })
	expectEffectiveGrants(t, rs.Store, tok.ID, "while the failed reset is pending", []store.Grant{self})

	// The recovery must not ask the portal while the reset is still failing.
	fakeportal.Never(t, func() bool {
		return stateOf(s) != StateRecovering ||
			countRequests(p, http.MethodGet, "/sso/token-info") != beforeChecks
	})

	// Once the reset can succeed, the retry clears the pending state and the
	// recovery is accepted; a fresh discovery restores represented grants.
	if err := rs.Store.RevokeToken(blockTok.ID, p.Clock.Now().Unix(), nil); err != nil {
		t.Fatalf("removing the blocking token: %v", err)
	}
	p.Clock.AdvanceUntil(t, time.Second, func() bool { return stateOf(s) == StateConnected })
	fakeportal.Eventually(t, func() bool {
		got, err := rs.Store.EffectiveGrants(tok.ID)
		return err == nil && len(got) == 2
	})
	expectEffectiveGrants(t, rs.Store, tok.ID, "after the recovered discovery", []store.Grant{self, child})
}

// TestBothGrantScopeWritesBlockedSuppressesRepresented checks that a time jump
// whose readiness reset fails still suppresses represented grants even when the
// fallback grant_scope write fails as well: the pending suppression is kept in
// memory under the store mutex, EffectiveGrants excludes represented actors
// while it is pending, and it is cleared only after the readiness reset commits.
func TestBothGrantScopeWritesBlockedSuppressesRepresented(t *testing.T) {
	p := fakeportal.New(t)
	p.SetTTL(72 * time.Hour)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	p.AddPerson(registryChildCode, registryChildName)
	p.AddChild(registryOwnerCode, registryChildCode)
	rs := openRecoveryStore(t)
	now := p.Clock.Now()

	blockHash := make([]byte, 32)
	blockHash[0] = 13
	// The triggers fire only while the blocking token stays valid. It is created
	// after the initial login and discovery so those writes still succeed.
	rs.rawSQL(t, `
		CREATE TRIGGER block_scope_update BEFORE UPDATE ON grant_scope
		 WHEN EXISTS(SELECT 1 FROM tokens WHERE label = 'block-all-scope' AND revoked_at IS NULL)
		 BEGIN SELECT RAISE(ABORT, 'test'); END;
		CREATE TRIGGER block_scope_insert BEFORE INSERT ON grant_scope
		 WHEN EXISTS(SELECT 1 FROM tokens WHERE label = 'block-all-scope' AND revoked_at IS NULL)
		 BEGIN SELECT RAISE(ABORT, 'test'); END;
		CREATE TRIGGER block_scope_delete BEFORE DELETE ON grant_scope
		 WHEN EXISTS(SELECT 1 FROM tokens WHERE label = 'block-all-scope' AND revoked_at IS NULL)
		 BEGIN SELECT RAISE(ABORT, 'test'); END;`)

	c := newTestCore(t, rs.Store, p, newTestService(p))
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	completeLogin(t, c, p, registryOwnerCode)
	fakeportal.Eventually(t, func() bool {
		actors, err := c.Actors(runService)
		return err == nil && len(actors) == 2
	})
	grantHash := make([]byte, 32)
	grantHash[0] = 14
	tok, err := rs.Store.CreateToken("grant-both-writes-blocked", grantHash, []store.Grant{
		{Service: runService, Selector: store.GrantSelf},
		{Service: runService, Selector: store.GrantAllRepresented},
	}, p.Clock.Now().Unix(), nil)
	if err != nil {
		t.Fatalf("creating the grant token: %v", err)
	}
	blockTok, err := rs.Store.CreateToken("block-all-scope", blockHash, nil, p.Clock.Now().Unix(), nil)
	if err != nil {
		t.Fatalf("creating the blocking token: %v", err)
	}
	_ = now
	self := store.Grant{Service: runService, PrincipalID: registryOwnerCode, ActorID: registryOwnerCode}
	child := store.Grant{Service: runService, PrincipalID: registryOwnerCode, ActorID: registryChildCode}
	expectEffectiveGrants(t, rs.Store, tok.ID, "before the blocked time jump", []store.Grant{self, child})

	s := testSvc(t, c)
	s.mu.Lock()
	gen := s.gen
	s.mu.Unlock()
	beforeChecks := countRequests(p, http.MethodGet, "/sso/token-info")
	c.timeJump(s, gen)
	s.signal()
	fakeportal.Eventually(t, func() bool { return stateOf(s) == StateRecovering })
	// Both grant_scope write paths are blocked: the in-memory pending
	// suppression still excludes every represented actor.
	expectEffectiveGrants(t, rs.Store, tok.ID, "while both grant writes are blocked", []store.Grant{self})
	fakeportal.Never(t, func() bool {
		return stateOf(s) != StateRecovering ||
			countRequests(p, http.MethodGet, "/sso/token-info") != beforeChecks
	})

	// Allowing the readiness reset to commit clears the pending suppression and
	// lets the recovery finish.
	if err := rs.Store.RevokeToken(blockTok.ID, p.Clock.Now().Unix(), nil); err != nil {
		t.Fatalf("removing the blocking token: %v", err)
	}
	p.Clock.AdvanceUntil(t, time.Second, func() bool { return stateOf(s) == StateConnected })
	fakeportal.Eventually(t, func() bool {
		got, err := rs.Store.EffectiveGrants(tok.ID)
		return err == nil && len(got) == 2
	})
	expectEffectiveGrants(t, rs.Store, tok.ID, "after the reset committed and discovery ran", []store.Grant{self, child})
}

// renewPolicyWithMaxAge builds a Renew policy for the test service whose
// selected binding declares the given lifetime cap.
func renewPolicyWithMaxAge(t *testing.T, def Service, maxAge time.Duration) Policy {
	t.Helper()
	binding, ok := testGovssoBinding(def, true)
	if !ok {
		t.Fatalf("the test service has no GovSSO login binding")
	}
	binding.MaxAge = maxAge
	return Policy{
		Login:   LoginPlan{Bindings: []authn.Binding{binding}},
		Session: SessionPolicy{Mode: Renew, Margin: RefreshMargin},
	}
}

// newCoreWithPolicy builds and starts a core for one service with an explicit
// policy, closing it when the test ends.
func newCoreWithPolicy(t *testing.T, st *store.Store, p *fakeportal.Portal, def Service, policy Policy) *Core {
	t.Helper()
	opts := testCoreOptions(st, p, def)
	opts.Policies = map[string]Policy{def.Name(): policy}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	return c
}

// portalReportedExpiry reads the fake portal's own expiry for the last
// completed login directly, without going through the core.
func portalReportedExpiry(t *testing.T, p *fakeportal.Portal) time.Time {
	t.Helper()
	value := p.LastSession()
	if value == "" {
		t.Fatal("the fake portal has no completed login session")
	}
	req, err := http.NewRequest(http.MethodGet, p.URL+"/sso/token-info", nil)
	if err != nil {
		t.Fatalf("building the direct session check failed: %v", err)
	}
	req.AddCookie(&http.Cookie{Name: "__Host-SESSION", Value: value})
	resp, err := p.Transport().RoundTrip(req)
	if err != nil {
		t.Fatalf("the direct session check failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the direct session check answered %d", resp.StatusCode)
	}
	var body struct {
		ExpiresAt int64 `json:"expiresAt"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.ExpiresAt <= 0 {
		t.Fatal("the direct session check did not report an expiry")
	}
	return time.Unix(body.ExpiresAt, 0)
}

// TestHardCapSurvivesRestart checks that the binding cap is measured from the
// original authentication anchor and survives a restart: an expiry beyond the
// 12 h cap is clamped to the cap, while an earlier portal deadline is kept as
// reported rather than lengthened or replaced by the cap.
func TestHardCapSurvivesRestart(t *testing.T) {
	const cap12 = 12 * time.Hour
	t.Run("12 h cap", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(48 * time.Hour)
		p.AddPerson(testPrincipalID, runPrincipalName)
		st := testStore(t)
		def := newTestService(p)
		policy := renewPolicyWithMaxAge(t, def, cap12)
		c := newCoreWithPolicy(t, st, p, def, policy)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service: %v", err)
		}
		started := p.Clock.Now()
		completeLogin(t, c, p, testPrincipalID)
		want := started.Add(cap12)

		status := recoveryStatus(t, c)
		if !status.ExpiresAt.Equal(want) {
			t.Fatalf("capped expiry is %v after the login, want %v", status.ExpiresAt.Sub(started), cap12)
		}
		if status.ExpiryBasis != "capped" {
			t.Fatalf("capped expiry basis = %q, want %q", status.ExpiryBasis, "capped")
		}
		row, err := st.LoadSession(runService)
		if err != nil {
			t.Fatalf("LoadSession returned an error: %v", err)
		}
		if row.ExpiresAt != want.Unix() || row.AuthAt != started.Unix() || row.Binding != "govsso" {
			t.Fatalf("stored session does not hold the capped expiry and original anchor")
		}

		c.Close()
		p.Clock.Advance(10 * time.Hour)
		restarted := newCoreWithPolicy(t, st, p, def, policy)
		fakeportal.Eventually(t, func() bool { return stateOf(testSvc(t, restarted)) == StateConnected })
		status = recoveryStatus(t, restarted)
		if !status.ExpiresAt.Equal(want) {
			t.Fatalf("restarted capped expiry is %v after the login, want %v", status.ExpiresAt.Sub(started), cap12)
		}
		if status.ExpiryBasis != "capped" {
			t.Fatalf("restarted capped expiry basis = %q, want %q", status.ExpiryBasis, "capped")
		}
		row, err = st.LoadSession(runService)
		if err != nil {
			t.Fatalf("LoadSession after restart returned an error: %v", err)
		}
		if row.ExpiresAt != want.Unix() || row.AuthAt != started.Unix() {
			t.Fatalf("restart did not keep the capped expiry and original anchor")
		}
	})

	t.Run("earlier portal deadline", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(2 * time.Hour)
		p.AddPerson(testPrincipalID, runPrincipalName)
		st := testStore(t)
		def := newTestService(p)
		policy := renewPolicyWithMaxAge(t, def, cap12)
		c := newCoreWithPolicy(t, st, p, def, policy)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service: %v", err)
		}
		started := p.Clock.Now()
		completeLogin(t, c, p, testPrincipalID)

		status := recoveryStatus(t, c)
		if status.ExpiryBasis != "reported" {
			t.Fatalf("earlier portal deadline basis = %q, want %q", status.ExpiryBasis, "reported")
		}
		want := portalReportedExpiry(t, p)
		if !status.ExpiresAt.Equal(want) {
			t.Fatalf("the session expires at the portal deadline plus %v, want the reported deadline",
				status.ExpiresAt.Sub(want))
		}
		if !want.After(started.Add(2*time.Hour)) || !want.Before(started.Add(cap12)) {
			t.Fatalf("the independent portal deadline is not in the expected range")
		}
		row, err := st.LoadSession(runService)
		if err != nil {
			t.Fatalf("LoadSession returned an error: %v", err)
		}
		if row.ExpiresAt != want.Unix() || row.AuthAt != started.Unix() {
			t.Fatalf("stored session does not hold the reported expiry and original anchor")
		}

		c.Close()
		p.Clock.Advance(time.Hour)
		restarted := newCoreWithPolicy(t, st, p, def, policy)
		fakeportal.Eventually(t, func() bool { return stateOf(testSvc(t, restarted)) == StateConnected })
		status = recoveryStatus(t, restarted)
		if !status.ExpiresAt.Equal(want) {
			t.Fatalf("restart moved the earlier portal deadline by %v", status.ExpiresAt.Sub(want))
		}
		if status.ExpiryBasis != "reported" {
			t.Fatalf("restarted earlier portal deadline basis = %q, want %q", status.ExpiryBasis, "reported")
		}
	})
}

// TestRestartPreservesSuspension checks the durable card transitions across a
// restart: manual cancellation suspends, unreadable cookies suspend or keep a
// prior suspension, and a missing session row never infers eligibility.
func TestRestartPreservesSuspension(t *testing.T) {
	t.Run("manual cancellation survives restart", func(t *testing.T) {
		p, signer := cardPortal(t)
		c, st := newCardCore(t, p, func(o *Options) {
			o.Card = signer
			o.CardServices = []string{runService}
		})
		enableCardService(t, c)
		enrollCardOwner(t, c, p, st)
		expireForTest(t, c, testSvc(t, c), expiryCauseConfirmed)
		expectCardState(t, "after the confirmed expiry", cardStateOf(t, st, runService),
			registryOwnerCode, "eligible", "")

		release := p.Hold(http.MethodPost, "/auth/id/init")
		t.Cleanup(release)
		if id, err := c.BeginLogin(runService, LoginOptions{Source: AutomaticCard}); err != nil || id == "" {
			t.Fatalf("eligible automatic card login was not admitted: id empty=%v err=%v", id == "", err)
		}
		p.WaitRequest(t, http.MethodPost, "/auth/id/init")
		c.CancelLogin(runService)
		release()
		expectCardState(t, "after CancelLogin", cardStateOf(t, st, runService),
			registryOwnerCode, "suspended", "cancelled")
		if signer.count() != 0 {
			t.Fatalf("a cancelled automatic login called the signer %d time(s), want 0", signer.count())
		}

		c.Close()
		restarted := newCardCoreWith(t, st, p, signer, nil)
		expectCardState(t, "after the restart", cardStateOf(t, st, runService),
			registryOwnerCode, "suspended", "cancelled")
		status, err := restarted.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if status.CardEligible {
			t.Error("a suspended service reports card eligibility after restart")
		}
		if status.CardStop != "cancelled" {
			t.Errorf("a suspended service reports stop %q, want %q", status.CardStop, "cancelled")
		}
		if id, err := restarted.BeginLogin(runService, LoginOptions{Source: AutomaticCard}); err == nil || id != "" {
			t.Fatal("automatic card login was admitted while suspended after restart")
		}
	})

	t.Run("unreadable cookies suspend a saved enrollment", func(t *testing.T) {
		p, signer := cardPortal(t)
		rs := openRecoveryStore(t)
		now := p.Clock.Now()
		if err := rs.SetServiceEnabled(runService, true, nil); err != nil {
			t.Fatalf("SetServiceEnabled returned an error: %v", err)
		}
		value := p.NewSession(registryOwnerCode)
		err := rs.SaveLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, store.Session{
			Service:     runService,
			UserAgent:   DefaultUserAgent,
			Cookies:     []store.Cookie{{Name: "__Host-SESSION", Value: value, Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true, Expires: now.Add(time.Hour).Unix()}},
			ExpiresAt:   now.Add(time.Hour).Unix(),
			RefreshedAt: now.Unix(),
			CreatedAt:   now.Unix(),
			LoginPerson: true,
			EnrollCard:  true,
		})
		if err != nil {
			t.Fatalf("SaveLogin returned an error: %v", err)
		}
		expectCardState(t, "after the saved owner login", cardStateOf(t, rs.Store, runService),
			registryOwnerCode, "enrolled", "")
		rs.rawSQL(t, `UPDATE sessions SET cookies = ? WHERE service = ?`, rs.sealCookies(t, runService, `{"broken":`), runService)
		p.ResetRequests()

		c := newCardCoreWith(t, rs.Store, p, signer, nil)
		fakeportal.Eventually(t, func() bool { return stateOf(testSvc(t, c)) == StateNotConnected })
		status := recoveryStatus(t, c)
		if status.State != StateNotConnected || status.Reason != "unreadable" {
			t.Fatalf("an unreadable session left state %q reason %q, want %q and %q",
				status.State, status.Reason, StateNotConnected, "unreadable")
		}
		if n := len(p.Requests()); n != 0 {
			t.Fatalf("an unreadable session sent %d requests, want none", n)
		}
		expectCardState(t, "after unreadable cookies", cardStateOf(t, rs.Store, runService),
			registryOwnerCode, "suspended", "unreadable")
		if _, ok := storedRow(t, rs.Store); ok {
			t.Fatal("an unreadable session row survived the restart")
		}

		c.Close()
		restarted := newCardCoreWith(t, rs.Store, p, signer, nil)
		expectCardState(t, "after the second restart", cardStateOf(t, rs.Store, runService),
			registryOwnerCode, "suspended", "unreadable")
		if status := recoveryStatus(t, restarted); status.CardEligible || status.CardStop != "unreadable" {
			t.Errorf("the restart reports card eligible=%v stop=%q, want false and %q",
				status.CardEligible, status.CardStop, "unreadable")
		}
	})

	t.Run("existing suspension is preserved by unreadable cookies", func(t *testing.T) {
		p, signer := cardPortal(t)
		rs := openRecoveryStore(t)
		now := p.Clock.Now()
		if err := rs.SetServiceEnabled(runService, true, nil); err != nil {
			t.Fatalf("SetServiceEnabled returned an error: %v", err)
		}
		value := p.NewSession(registryOwnerCode)
		err := rs.SaveLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, store.Session{
			Service:     runService,
			UserAgent:   DefaultUserAgent,
			Cookies:     []store.Cookie{{Name: "__Host-SESSION", Value: value, Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true, Expires: now.Add(time.Hour).Unix()}},
			ExpiresAt:   now.Add(time.Hour).Unix(),
			RefreshedAt: now.Unix(),
			CreatedAt:   now.Unix(),
			LoginPerson: true,
			EnrollCard:  true,
		})
		if err != nil {
			t.Fatalf("SaveLogin returned an error: %v", err)
		}
		rs.rawSQL(t, `UPDATE services SET card_state = 'suspended', card_stop = 'cancelled' WHERE name = ?`, runService)
		rs.rawSQL(t, `UPDATE sessions SET cookies = ? WHERE service = ?`, rs.sealCookies(t, runService, `{"broken":`), runService)
		p.ResetRequests()

		c := newCardCoreWith(t, rs.Store, p, signer, nil)
		fakeportal.Eventually(t, func() bool { return stateOf(testSvc(t, c)) == StateNotConnected })
		expectCardState(t, "after unreadable cookies", cardStateOf(t, rs.Store, runService),
			registryOwnerCode, "suspended", "cancelled")
	})

	t.Run("missing session row never infers eligibility", func(t *testing.T) {
		p, signer := cardPortal(t)
		st := testStore(t)
		now := p.Clock.Now()
		if err := st.SetServiceEnabled(runService, true, nil); err != nil {
			t.Fatalf("SetServiceEnabled returned an error: %v", err)
		}
		err := st.SaveLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, store.Session{
			Service:     runService,
			UserAgent:   DefaultUserAgent,
			Cookies:     []store.Cookie{},
			ExpiresAt:   now.Add(time.Hour).Unix(),
			RefreshedAt: now.Unix(),
			CreatedAt:   now.Unix(),
			LoginPerson: true,
			EnrollCard:  true,
		})
		if err != nil {
			t.Fatalf("SaveLogin returned an error: %v", err)
		}
		if err := st.DeleteSession(runService); err != nil {
			t.Fatalf("DeleteSession returned an error: %v", err)
		}
		p.ResetRequests()

		c := newCardCoreWith(t, st, p, signer, nil)
		expectCardState(t, "with no session row", cardStateOf(t, st, runService),
			registryOwnerCode, "enrolled", "")
		status, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if status.CardEligible || status.CardStop != "" {
			t.Fatalf("a missing session row reports card eligible=%v stop=%q, want false and empty",
				status.CardEligible, status.CardStop)
		}
		if id, err := c.BeginLogin(runService, LoginOptions{Source: AutomaticCard}); err == nil || id != "" {
			t.Fatal("automatic card login was admitted from a missing session row")
		}
		if n := len(p.Requests()); n != 0 {
			t.Fatalf("a missing session row sent %d requests, want none", n)
		}
	})

	t.Run("live identity mismatch suspends card", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		def := &selfOnlyService{
			plainService: &plainService{inner: newTestService(p)},
			current:      Actor{ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF"},
		}
		signer := &testCardSigner{}
		st := testStore(t)
		c := newCardCoreFor(t, st, p, def, signer)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("Enable returned an error: %v", err)
		}
		enrollCardOwner(t, c, p, st)
		s := testSvc(t, c)
		s.mu.Lock()
		sess, gen := s.sess, s.gen
		principal := *s.principal
		s.mu.Unlock()
		def.setSelf(Actor{ID: selfOtherID, Name: "Someone Else", Kind: "person", Relation: "SELF"}, nil)
		if _, err := c.verifySelf(context.Background(), s, sess, gen, principal); err == nil {
			t.Fatal("a mismatched identity check returned no error")
		}
		expectCardState(t, "after the live identity mismatch", cardStateOf(t, st, runService),
			registryOwnerCode, "suspended", "owner_changed")
	})

	t.Run("recovery identity mismatch suspends card", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		def := &selfOnlyService{
			plainService: &plainService{inner: newTestService(p)},
			current:      Actor{ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF"},
		}
		signer := &testCardSigner{}
		st := testStore(t)
		c := newCardCoreFor(t, st, p, def, signer)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("Enable returned an error: %v", err)
		}
		enrollCardOwner(t, c, p, st)
		c.Close()

		def.setSelf(Actor{ID: selfOtherID, Name: "Someone Else", Kind: "person", Relation: "SELF"}, nil)
		restarted := newCardCoreFor(t, st, p, def, signer)
		eventually(t, "the mismatched recovery did not end the session", func() bool {
			status, err := restarted.Status(runService)
			return err == nil && status.State == StateNotConnected
		})
		expectCardState(t, "after the recovery identity mismatch", cardStateOf(t, st, runService),
			registryOwnerCode, "suspended", "owner_changed")
		if _, ok := storedRow(t, st); ok {
			t.Fatal("a mismatched recovery left a stored session")
		}
	})
}

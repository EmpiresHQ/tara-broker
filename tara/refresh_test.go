package tara

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// refreshTTL is the lifetime the fake portal gives a session when a test does
// not say otherwise (SetTTL's default).
const refreshTTL = 15 * time.Minute

// refreshCount returns how many refresh requests the fake portal received.
func refreshCount(p *fakeportal.Portal) int {
	count := 0
	for _, rec := range p.Requests() {
		if rec.Method == http.MethodGet && rec.Path == "/sso/refresh" {
			count++
		}
	}
	return count
}

// connectForRefresh connects the service with a session that ends when the fake
// portal's own does (its SetTTL), not the hour connectSession stores: a refresh
// test has to agree with the portal about when the session ends, or it would be
// testing the expiry rules instead of the refresh. The browser cookie is given a
// long life, because what a refresh extends is the portal's session, not it.
func connectForRefresh(t *testing.T, c *Core, p *fakeportal.Portal) time.Time {
	t.Helper()
	now := p.Clock.Now()
	p.AddPerson(testPrincipalID, runPrincipalName)
	cookies := []store.Cookie{{
		Name:     "__Host-SESSION",
		Value:    p.NewSession(testPrincipalID),
		Domain:   "portal.test",
		HostOnly: true,
		Path:     "/",
		Secure:   true,
		HTTPOnly: true,
		Expires:  now.Add(48 * time.Hour).Unix(),
	}}
	err := c.adoptSession(runService, wantPrincipal, store.Session{
		Service:     runService,
		UserAgent:   DefaultUserAgent,
		Cookies:     cookies,
		ExpiresAt:   now.Add(refreshTTL).Unix(),
		RefreshedAt: now.Unix(),
		CreatedAt:   now.Unix(),
	})
	if err != nil {
		t.Fatalf("adopting the session of a refresh test returned an error")
	}
	if got := stateOf(testSvc(t, c)); got != StateConnected {
		t.Fatalf("the service is in state %q after adopting a session, want %q", got, StateConnected)
	}
	return now
}

// newRefreshTest builds a connected core whose session ends when the fake
// portal's own does, and returns the clock's time at that moment.
func newRefreshTest(t *testing.T) (*execTest, time.Time) {
	t.Helper()
	p := fakeportal.New(t)
	st := testStore(t)
	c := newTestCore(t, st, p, newTestService(p))
	start := connectForRefresh(t, c, p)
	return &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: start}, start
}

// shortenSession leaves the session with less than the smallest operation
// budget. The clock is not moved: the operation that meets it is the one the
// test starts, not the worker.
func shortenSession(t *testing.T, f *execTest) time.Time {
	t.Helper()
	now := f.p.Clock.Now()
	f.s.mu.Lock()
	f.s.sess.setExpiry(now.Add(RefreshReserve+MinOpBudget-time.Second), now)
	f.s.mu.Unlock()
	return now
}

// refreshTiming reads what the worker recorded about the next refresh attempt.
func refreshTiming(s *svc) (backoffDelay time.Duration, retryAt time.Time, lastErr Code) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshBackoff, s.refreshRetryAt, s.lastErr
}

// refreshAttempt is what one refresh attempt looked like to the test: the moment
// it became due, and the clock when its request reached the portal.
type refreshAttempt struct {
	due  time.Time
	seen time.Time
}

// refreshDue is when the next refresh attempt may run.
func refreshDue(s *svc) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	var at time.Time
	if s.sess != nil {
		at = s.sess.nextRefreshAt
	}
	if s.refreshRetryAt.After(at) {
		at = s.refreshRetryAt
	}
	return at
}

// advanceToRefresh moves the clock a step at a time until one more refresh
// request has reached the portal. The clock is moved with AdvanceUntil, as the
// plan says, so that the refresh happens because the worker's own timer came
// due and not for any other reason.
//
// The request is held at the portal until AdvanceUntil has returned, so that the
// worker answers it with the clock frozen: everything it records about the
// attempt it reads from exactly the moment returned, and no further step of the
// polling can slip in between. A transport failure is answered before the hold
// is waited on, which is why the tests of that case use a range instead.
func advanceToRefresh(t *testing.T, f *execTest, step time.Duration) refreshAttempt {
	t.Helper()
	due := refreshDue(f.s)
	want := refreshCount(f.p) + 1
	release := f.p.Hold("GET", "/sso/refresh")
	defer release()

	f.p.Clock.AdvanceUntil(t, step, func() bool { return refreshCount(f.p) >= want })
	return refreshAttempt{due: due, seen: f.p.Clock.Now()}
}

// checkDelay asserts that at is the delay it should be after an attempt that
// became due at due. The worker may read the clock at any moment between due and
// the moment the polling stopped, so that range is what the test knows.
func checkDelay(t *testing.T, what string, at, due, seen time.Time, delay time.Duration) {
	t.Helper()
	got := at.Sub(due)
	if got < delay {
		t.Fatalf("%s is %v after the attempt became due, want at least %v", what, got, delay)
	}
	if slack := seen.Sub(due); got > delay+slack {
		t.Fatalf("%s is %v after the attempt became due, want at most %v (the clock moved %v in one step)",
			what, got, delay+slack, slack)
	}
}

// waitRefreshFailure waits until the worker has recorded the answer to a failed
// attempt: the delay it used and a retry that is later than the one before it,
// so that two equal delays in a row cannot be read as the earlier one. It
// returns the moment the next attempt is due.
func waitRefreshFailure(t *testing.T, f *execTest, delay time.Duration, before time.Time) time.Time {
	t.Helper()
	fakeportal.Eventually(t, func() bool {
		got, retryAt, _ := refreshTiming(f.s)
		return got == delay && retryAt.After(before)
	})
	got, retryAt, lastErr := refreshTiming(f.s)
	if got != delay {
		t.Fatalf("the failure waited %v before the next attempt, want %v", got, delay)
	}
	if lastErr != CodeUpstream {
		t.Fatalf("the failure left the error %q, want %q", lastErr, CodeUpstream)
	}
	return retryAt
}

// TestRefreshBeforeExpiry checks that nothing is refreshed while the session is
// young and that the worker refreshes it before the portal would drop it.
func TestRefreshBeforeExpiry(t *testing.T) {
	f, start := newRefreshTest(t)
	before, err := f.c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error")
	}
	if want := start.Add(refreshTTL); !before.ExpiresAt.Equal(want) {
		t.Fatalf("the session expires in %v, want %v", before.ExpiresAt.Sub(start), refreshTTL)
	}

	fakeportal.Never(t, func() bool { return refreshCount(f.p) > 0 })

	attempt := advanceToRefresh(t, f, time.Minute)

	// The refresh margin is five minutes, so the attempt may not come earlier.
	if advanced := attempt.seen.Sub(start); advanced < refreshTTL-RefreshMargin {
		t.Fatalf("the session was refreshed after %v, want at least %v", advanced, refreshTTL-RefreshMargin)
	}
	fakeportal.Eventually(t, func() bool {
		status, err := f.c.Status(runService)
		return err == nil && status.ExpiresAt.Equal(attempt.seen.Add(refreshTTL))
	})
	after, err := f.c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error")
	}
	// The portal gave the session a fresh lifetime from the moment it answered.
	if want := attempt.seen.Add(refreshTTL); !after.ExpiresAt.Equal(want) {
		t.Fatalf("the refreshed expiry is %v, want %v", after.ExpiresAt, want)
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a refreshed session left the service in state %q, want %q", got, StateConnected)
	}
}

// TestRefreshKeepsSessionAlive checks that repeated refreshes hold a session
// that would otherwise have ended long ago, and that the service never leaves
// the connected state while they do.
func TestRefreshKeepsSessionAlive(t *testing.T) {
	f, start := newRefreshTest(t)

	var leftConnected atomic.Bool
	f.p.Clock.AdvanceUntil(t, time.Minute, func() bool {
		if stateOf(f.s) != StateConnected {
			leftConnected.Store(true)
		}
		return refreshCount(f.p) >= 6
	})
	if leftConnected.Load() {
		t.Fatalf("the service left the connected state while its session was being refreshed")
	}
	if got := refreshCount(f.p); got < 6 {
		t.Fatalf("the portal saw %d refresh requests, want at least 6", got)
	}
	// Six refreshes span more than an hour of session lifetime.
	if advanced := f.p.Clock.Now().Sub(start); advanced < time.Hour {
		t.Fatalf("the clock advanced %v, want more than an hour of refreshes", advanced)
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("repeated refreshes left the service in state %q, want %q", got, StateConnected)
	}
	status, err := f.c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error")
	}
	if status.LastError != "" {
		t.Fatalf("a refreshed session has the error %q, want none", status.LastError)
	}
}

// TestRefreshFailureBacksOff checks the delays of a refresh that keeps failing:
// five seconds, then doubling up to the cap, never in a loop.
func TestRefreshFailureBacksOff(t *testing.T) {
	f, start := newRefreshTest(t)
	f.p.FailAlways("GET", "/sso/refresh", http.StatusBadGateway, "")

	want := []time.Duration{
		5 * time.Second,
		10 * time.Second,
		20 * time.Second,
		40 * time.Second,
		60 * time.Second,
		60 * time.Second,
	}
	attempt := advanceToRefresh(t, f, time.Minute)
	before := start
	for i, delay := range want {
		retryAt := waitRefreshFailure(t, f, delay, before)
		if wantAt := attempt.seen.Add(delay); !retryAt.Equal(wantAt) {
			t.Fatalf("the failure after attempt %d scheduled the next one %v after it, want %v",
				i+1, retryAt.Sub(attempt.seen), delay)
		}
		if got := stateOf(f.s); got != StateConnected {
			t.Fatalf("a failed refresh left the service in state %q, want %q", got, StateConnected)
		}
		before = retryAt
		if i+1 < len(want) {
			attempt = advanceToRefresh(t, f, time.Second)
		}
	}
	if got := refreshCount(f.p); got != len(want) {
		t.Fatalf("the portal saw %d refresh requests, want one per failure", got)
	}
}

func TestBackoffFunction(t *testing.T) {
	cases := []struct {
		prev time.Duration
		want time.Duration
	}{
		{0, RetryMin},
		{RetryMin, 2 * RetryMin},
		{10 * time.Second, 20 * time.Second},
		{20 * time.Second, 40 * time.Second},
		{40 * time.Second, RetryMax},
		{RetryMax, RetryMax},
		{2 * RetryMax, RetryMax},
	}
	for _, tc := range cases {
		if got := backoff(tc.prev); got != tc.want {
			t.Fatalf("backoff(%v) = %v, want %v", tc.prev, got, tc.want)
		}
	}
}

// TestShortLifetimeDoesNotSpin checks a portal whose lifetime is shorter than
// the refresh margin: the session is refreshed every RetryMin and not in a
// loop, and operations still run on it.
func TestShortLifetimeDoesNotSpin(t *testing.T) {
	f, _ := newRefreshTest(t)
	f.p.SetTTL(4 * time.Minute)

	attempt := advanceToRefresh(t, f, time.Minute)
	// Four minutes is less than the five minute margin, so the next attempt is
	// RetryMin away instead of immediately.
	fakeportal.Eventually(t, func() bool {
		f.s.mu.Lock()
		next := f.s.sess.nextRefreshAt
		f.s.mu.Unlock()
		return next.Equal(attempt.seen.Add(RetryMin))
	})
	fakeportal.Never(t, func() bool { return refreshCount(f.p) > 1 })

	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a short-lived session left the service in state %q, want %q", got, StateConnected)
	}
	result, subject, err := f.c.Run(context.Background(), runService, "", RunHooks{}, nopFn)
	if err != nil {
		t.Fatalf("an operation on a short-lived session gave code %q, want none", CodeOf(err))
	}
	if result != "ok" {
		t.Fatalf("an operation on a short-lived session did not return the handler's result")
	}
	if subject != wantPrincipal {
		t.Fatalf("an operation on a short-lived session returned a subject that is not the principal")
	}
}

// TestRefreshNotExtendingIsFailure checks a portal that answers 200 without
// really extending the session: the answer is not believed, the attempt is a
// failure and the next one is scheduled.
func TestRefreshNotExtendingIsFailure(t *testing.T) {
	f, _ := newRefreshTest(t)
	f.p.SetTTL(30 * time.Second)

	attempt := advanceToRefresh(t, f, time.Minute)
	waitRefreshFailure(t, f, RetryMin, attempt.seen.Add(-time.Minute))

	_, retryAt, lastErr := refreshTiming(f.s)
	if want := attempt.seen.Add(RetryMin); !retryAt.Equal(want) {
		t.Fatalf("a refresh that did not extend the session scheduled the next one %v after it, want %v",
			retryAt.Sub(attempt.seen), RetryMin)
	}
	if lastErr != CodeUpstream {
		t.Fatalf("a refresh that did not extend the session left the error %q, want %q", lastErr, CodeUpstream)
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a refresh that did not extend the session left the service in state %q, want %q", got, StateConnected)
	}
}

// TestRefreshRecovers checks that an attempt after the portal is well again
// succeeds and clears the recorded failure.
func TestRefreshRecovers(t *testing.T) {
	f, start := newRefreshTest(t)
	f.p.FailAlways("GET", "/sso/refresh", http.StatusBadGateway, "")

	attempt := advanceToRefresh(t, f, time.Minute)
	waitRefreshFailure(t, f, RetryMin, start)
	f.p.ClearFailures()

	attempt = advanceToRefresh(t, f, time.Second)
	fakeportal.Eventually(t, func() bool {
		_, _, lastErr := refreshTiming(f.s)
		return lastErr == ""
	})
	status, err := f.c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error")
	}
	if status.LastError != "" {
		t.Fatalf("a recovered session has the error %q, want none", status.LastError)
	}
	if want := attempt.seen.Add(refreshTTL); !status.ExpiresAt.Equal(want) {
		t.Fatalf("the recovered expiry is %v, want %v", status.ExpiresAt, want)
	}
}

// TestRefresh401DeadSession checks that a portal that refuses to extend a dead
// session ends it: the caller is told to log in again and the row is gone.
func TestRefresh401DeadSession(t *testing.T) {
	f, _ := newRefreshTest(t)
	f.p.Expire(portalSession(t, f))

	advanceToRefresh(t, f, time.Minute)
	fakeportal.Eventually(t, func() bool { return stateOf(f.s) == StateNotConnected })

	status, err := f.c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error")
	}
	if status.State != StateNotConnected {
		t.Fatalf("a dead session left the service in state %q, want %q", status.State, StateNotConnected)
	}
	if status.Reason != "expired" {
		t.Fatalf("a dead session left reason %q, want %q", status.Reason, "expired")
	}
	if _, err := f.st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a dead session left a session row in the store")
	}
}

// TestRefresh403AliveIsRetried checks a refresh the portal refuses while the
// session itself is still alive: the session is kept, the attempt is retried
// and the retry does not happen without time passing.
func TestRefresh403AliveIsRetried(t *testing.T) {
	f, start := newRefreshTest(t)
	f.p.FailNext("GET", "/sso/refresh", http.StatusForbidden, "")

	attempt := advanceToRefresh(t, f, time.Minute)
	retryAt := waitRefreshFailure(t, f, RetryMin, start)
	if want := attempt.seen.Add(RetryMin); !retryAt.Equal(want) {
		t.Fatalf("a refused refresh scheduled the next one %v after it, want %v", retryAt.Sub(attempt.seen), RetryMin)
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a refused refresh of a live session left the service in state %q, want %q", got, StateConnected)
	}
	if _, err := f.st.LoadSession(runService); err != nil {
		t.Fatalf("a refused refresh of a live session lost the stored session")
	}
	fakeportal.Never(t, func() bool { return refreshCount(f.p) > 1 })
}

// TestRefreshRetryDelayStartsAfterTheCheck checks that the delay before the next
// attempt is measured from the end of the session check, not from before it: a
// check that takes half of it must not eat it.
func TestRefreshRetryDelayStartsAfterTheCheck(t *testing.T) {
	f, start := newRefreshTest(t)
	f.p.FailNext("GET", "/sso/refresh", http.StatusForbidden, "")
	release := f.p.Hold("GET", "/sso/token-info")
	defer release()

	attempt := advanceToRefresh(t, f, time.Minute)
	f.p.WaitRequest(t, "GET", "/sso/token-info")

	// The check is in flight; time passes while the portal answers it.
	const spent = 30 * time.Second
	f.p.Clock.Advance(spent)
	release()

	retryAt := waitRefreshFailure(t, f, RetryMin, start)
	if want := attempt.seen.Add(spent).Add(RetryMin); !retryAt.Equal(want) {
		t.Fatalf("the retry is %v after the attempt began, want the delay measured from the end of the check (%v)",
			retryAt.Sub(attempt.seen), spent+RetryMin)
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a refused refresh of a live session left the service in state %q, want %q", got, StateConnected)
	}
}

// TestRefreshTransportError checks a refresh that never reached the portal: it
// is retried, and the session is kept.
func TestRefreshTransportError(t *testing.T) {
	f, start := newRefreshTest(t)
	f.p.TransportErrorNext("GET", "/sso/refresh")

	// The transport failure is answered before the hold is waited on, so the
	// moment the worker reads the clock is only known to lie inside the attempt.
	attempt := advanceToRefresh(t, f, time.Second)
	retryAt := waitRefreshFailure(t, f, RetryMin, start)
	checkDelay(t, "the retry of a refresh that never reached the portal", retryAt, attempt.due, attempt.seen, RetryMin)
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a refresh that never reached the portal left the service in state %q, want %q", got, StateConnected)
	}
	if _, err := f.st.LoadSession(runService); err != nil {
		t.Fatalf("a refresh that never reached the portal lost the stored session")
	}

	attempt = advanceToRefresh(t, f, time.Second)
	fakeportal.Eventually(t, func() bool {
		_, _, lastErr := refreshTiming(f.s)
		return lastErr == ""
	})
	if got := refreshCount(f.p); got != 2 {
		t.Fatalf("the portal saw %d refresh requests, want the failed one and its retry", got)
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a retried refresh left the service in state %q, want %q", got, StateConnected)
	}
	status, err := f.c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error")
	}
	if want := attempt.seen.Add(refreshTTL); !status.ExpiresAt.Equal(want) {
		t.Fatalf("the retried expiry is %v, want %v", status.ExpiresAt, want)
	}
}

// TestRefreshStoreFailureKeepsSession checks a refresh that the store cannot
// record: the new expiry is used in memory, the write stays pending with its
// retry, and the session is still connected.
func TestRefreshStoreFailureKeepsSession(t *testing.T) {
	f, _ := newRefreshTest(t)
	if err := f.st.Close(); err != nil {
		t.Fatalf("closing the store returned an error")
	}

	attempt := advanceToRefresh(t, f, time.Minute)
	// The answer is only in memory once the failed write has left its flags:
	// reading them any earlier would read the attempt before its persistence.
	fakeportal.Eventually(t, func() bool {
		f.s.mu.Lock()
		defer f.s.mu.Unlock()
		return f.s.expiryDirty && !f.s.persistRetryAt.IsZero()
	})
	f.s.mu.Lock()
	expiresAt := f.s.sess.expiresAt
	dirty, retryAt := f.s.expiryDirty, f.s.persistRetryAt
	f.s.mu.Unlock()

	if want := attempt.seen.Add(refreshTTL); !expiresAt.Equal(want) {
		t.Fatalf("the refreshed session expires at %v, want the portal's %v", expiresAt, want)
	}
	if !dirty {
		t.Fatalf("a refresh the store could not record was reported as stored")
	}
	// The write is not a request of the portal, so the moment the worker read the
	// clock for it is only known to lie inside the attempt.
	checkDelay(t, "the retry of the failed write", retryAt, attempt.due, attempt.seen, RetryMin)
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a refresh the store could not record left the service in state %q, want %q", got, StateConnected)
	}
	// The new expiry is what the operation budget uses, even unsaved.
	if !expiresAt.After(attempt.seen) {
		t.Fatalf("the unsaved expiry is not in the future of the attempt")
	}
}

// countingClock is a Clock that counts how many timers the core asks for. It is
// the seam TestNoSpin needs: a worker that is busy looping asks for timers even
// though no time is passing.
type countingClock struct {
	inner Clock
	after atomic.Int64
}

func (c *countingClock) Now() time.Time { return c.inner.Now() }

func (c *countingClock) After(d time.Duration) <-chan time.Time {
	c.after.Add(1)
	return c.inner.After(d)
}

// TestNoSpin checks that a worker whose refresh keeps failing waits for time to
// pass instead of asking for timers again and again.
func TestNoSpin(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	clock := &countingClock{inner: p.Clock}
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

	p.FailAlways("GET", "/sso/refresh", http.StatusBadGateway, "")
	// The spin risk exists only once a retry is pending: the worker has to wait
	// for it instead of trying again at once.
	p.Clock.AdvanceUntil(t, time.Minute, func() bool {
		_, _, lastErr := refreshTiming(f.s)
		return lastErr == CodeUpstream
	})

	before := clock.after.Load()
	time.Sleep(100 * time.Millisecond)
	if grown := clock.after.Load() - before; grown > 3 {
		t.Fatalf("an idle worker asked for %d timers in 100 ms, want at most 3: it is spinning", grown)
	}
}

// panickyRefreshService is the test plugin with a faulty Refresh: it lets one
// refresh request reach the portal and then panics, as a plugin bug would.
type panickyRefreshService struct {
	*testService
}

func (s *panickyRefreshService) Refresh(ctx context.Context, c Client) (time.Time, error) {
	if _, err := c.Do(ctx, Request{Endpoint: "refresh"}); err != nil {
		return time.Time{}, err
	}
	panic("secret detail of the plugin")
}

// TestRefreshPanicKeepsWorkerRunning checks that a plugin that panics while
// being refreshed is contained: the attempt is our own upstream failure, the
// session is kept, the retry is scheduled and the worker still works.
func TestRefreshPanicKeepsWorkerRunning(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	panicky := &panickyRefreshService{testService: newTestService(p)}
	c := newTestCore(t, st, p, panicky)
	start := connectForRefresh(t, c, p)
	f := &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: start}

	attempt := advanceToRefresh(t, f, time.Minute)
	retryAt := waitRefreshFailure(t, f, RetryMin, start)
	if want := attempt.seen.Add(RetryMin); !retryAt.Equal(want) {
		t.Fatalf("a panicking refresh scheduled the next one %v after it, want %v", retryAt.Sub(attempt.seen), RetryMin)
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a panicking refresh left the service in state %q, want %q", got, StateConnected)
	}
	if _, err := f.st.LoadSession(runService); err != nil {
		t.Fatalf("a panicking refresh lost the stored session")
	}

	// The worker survived the panic: it is still there for the next operation.
	result, subject, err := f.c.Run(context.Background(), runService, "", RunHooks{}, nopFn)
	if err != nil {
		t.Fatalf("an operation after a panicking refresh gave code %q, want none", CodeOf(err))
	}
	if result != "ok" {
		t.Fatalf("an operation after a panicking refresh did not return the handler's result")
	}
	if subject != wantPrincipal {
		t.Fatalf("an operation after a panicking refresh returned a subject that is not the principal")
	}
}

// TestRunRefreshesWhenBudgetShort checks that an operation that finds too
// little time left tries one refresh and then runs, because the refresh gave it
// the time it needed.
func TestRunRefreshesWhenBudgetShort(t *testing.T) {
	f, _ := newRefreshTest(t)
	shortenSession(t, f)

	var ran atomic.Bool
	result, subject, err := f.c.Run(context.Background(), runService, "", RunHooks{},
		func(context.Context, *Op) (any, error) {
			ran.Store(true)
			return "ok", nil
		})
	if err != nil {
		t.Fatalf("an operation that a refresh gave time back gave code %q, want none", CodeOf(err))
	}
	if !ran.Load() {
		t.Fatalf("the handler did not run although the refresh extended the session")
	}
	if result != "ok" {
		t.Fatalf("the operation did not return the handler's result")
	}
	if subject != wantPrincipal {
		t.Fatalf("the operation returned a subject that is not the principal")
	}
	if got := refreshCount(f.p); got != 1 {
		t.Fatalf("the portal saw %d refresh requests, want the one attempt", got)
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("the refreshed service is in state %q, want %q", got, StateConnected)
	}
}

// TestBudgetTooSmallAfterFailedRefresh checks that a refresh which fails leaves
// the operation without budget: the caller is told the session is about to
// expire, and the attempt is not repeated for it.
func TestBudgetTooSmallAfterFailedRefresh(t *testing.T) {
	f, _ := newRefreshTest(t)
	f.p.FailAlways("GET", "/sso/refresh", http.StatusBadGateway, "")
	f.p.FailAlways("GET", "/sso/token-info", http.StatusBadGateway, "")
	shortenSession(t, f)

	rec := &rejectRecorder{}
	result, subject, err := f.c.Run(context.Background(), runService, "", RunHooks{Reject: rec.hook}, nopFn)
	rec.expect(t, err, "timeout: session about to expire")
	if result != nil || subject != (Actor{}) {
		t.Fatalf("an operation without budget returned a result or a subject")
	}
	if got := refreshCount(f.p); got != 1 {
		t.Fatalf("the portal saw %d refresh requests, want the one attempt", got)
	}
}

// TestBudgetRefreshStoreFailureRejects checks that a refresh which extended the
// session but could not have its answer written does not start the operation:
// the caller is told the state could not be saved, and the handler never runs.
func TestBudgetRefreshStoreFailureRejects(t *testing.T) {
	f, _ := newRefreshTest(t)
	shortenSession(t, f)
	release := f.p.Hold("GET", "/sso/refresh")
	defer release()

	trace := &hookTrace{}
	var ran atomic.Bool
	errc := make(chan error, 1)
	go func() {
		_, _, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
			func(context.Context, *Op) (any, error) {
				ran.Store(true)
				return "ok", nil
			})
		errc <- err
	}()

	// The refresh is in flight when the store goes away, so its answer cannot be
	// stored and the operation must not be authorized on it.
	f.p.WaitRequest(t, "GET", "/sso/refresh")
	if err := f.st.Close(); err != nil {
		t.Fatalf("closing the store returned an error")
	}
	release()

	err := <-errc
	if code := CodeOf(err); code != CodeStorage {
		t.Fatalf("an operation on a refresh that could not be stored gave code %q, want %q", code, CodeStorage)
	}
	if err == nil || err.Error() != "storage_failed: could not save state" {
		t.Fatalf("an operation on a refresh that could not be stored did not give the storage failure")
	}
	if ran.Load() {
		t.Fatalf("the handler ran although the refresh could not be stored")
	}
	if got := trace.finishes(); got != 0 {
		t.Fatalf("Finish ran %d times for an operation that never started, want never", got)
	}
	rejected := trace.rejects()
	if len(rejected) != 1 {
		t.Fatalf("Reject ran %d times, want once", len(rejected))
	}
	if rejected[0] == nil || rejected[0].Error() != "storage_failed: could not save state" {
		t.Fatalf("Reject did not get the storage failure")
	}
	if got := refreshCount(f.p); got != 1 {
		t.Fatalf("the portal saw %d refresh requests, want the one attempt", got)
	}
}

// TestBudgetRefreshFindsDeadSession checks that a refresh which discovers a dead
// session tells the caller to log in again, rather than that the session is
// about to expire.
func TestBudgetRefreshFindsDeadSession(t *testing.T) {
	f, _ := newRefreshTest(t)
	f.p.Expire(portalSession(t, f))
	shortenSession(t, f)

	rec := &rejectRecorder{}
	result, subject, err := f.c.Run(context.Background(), runService, "", RunHooks{Reject: rec.hook}, nopFn)
	rec.expect(t, err, "not_connected: session expired")
	if result != nil || subject != (Actor{}) {
		t.Fatalf("an operation on a session found dead returned a result or a subject")
	}
	if got := refreshCount(f.p); got != 1 {
		t.Fatalf("the portal saw %d refresh requests, want the one attempt", got)
	}
	if got := stateOf(f.s); got != StateNotConnected {
		t.Fatalf("a session found dead by a refresh left the service in state %q, want %q", got, StateNotConnected)
	}
}

// TestPersistRetriedByWorker checks that a write the store could not take is
// tried again by the worker: a change that stays in memory unsaved must not
// stay there for ever.
func TestPersistRetriedByWorker(t *testing.T) {
	f, _ := newRefreshTest(t)
	if err := f.st.Close(); err != nil {
		t.Fatalf("closing the store returned an error")
	}

	attempt := advanceToRefresh(t, f, time.Minute)
	// The refresh itself succeeded, so its expiry has to be written.
	fakeportal.Eventually(t, func() bool {
		f.s.mu.Lock()
		defer f.s.mu.Unlock()
		return f.s.expiryDirty && !f.s.persistRetryAt.IsZero()
	})
	f.s.mu.Lock()
	first := f.s.persistRetryAt
	f.s.mu.Unlock()
	checkDelay(t, "the retry of the failed write", first, attempt.due, attempt.seen, RetryMin)

	// At the retry the store still refuses the write, so the change stays dirty
	// and the next retry is a whole RetryMin after this one. This write is the
	// worker's own, with no request in between, so both ends are a range again.
	due := first
	f.p.Clock.AdvanceUntil(t, time.Second, func() bool {
		f.s.mu.Lock()
		defer f.s.mu.Unlock()
		return f.s.persistRetryAt.After(due)
	})
	observed := f.p.Clock.Now()
	f.s.mu.Lock()
	second := f.s.persistRetryAt
	dirty := f.s.expiryDirty
	f.s.mu.Unlock()
	if !dirty {
		t.Fatalf("a write the store still refused was reported as stored")
	}
	checkDelay(t, "the second retry", second, first, observed, RetryMin)
}

// TestBlockedRefreshSkipsSessionCheck checks that a refresh blocked by the
// portal's firewall is treated like a rejected refresh: the attempt is backed
// off without a session check, so the session stays connected even when the
// portal's session check would say it is dead.
func TestBlockedRefreshSkipsSessionCheck(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	base := p.Transport()
	tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := base.RoundTrip(r)
		if err == nil && resp != nil && r.URL.Hostname() == "portal.test" && r.URL.Path == "/sso/refresh" {
			resp.Header.Set("Cf-Mitigated", "challenge")
		}
		return resp, err
	})
	opts := testCoreOptions(st, p, newTestService(p))
	opts.Transport = tr
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	start := connectForRefresh(t, c, p)
	f := &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: start}

	f.p.FailAlways(http.MethodGet, "/sso/refresh", http.StatusForbidden, "")
	f.p.FailAlways(http.MethodGet, "/sso/token-info", http.StatusUnauthorized, "")

	attempt := advanceToRefresh(t, f, time.Minute)
	fakeportal.Eventually(t, func() bool {
		got, retryAt, _ := refreshTiming(f.s)
		return stateOf(f.s) != StateConnected || (got == RetryMin && retryAt.After(start))
	})
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a blocked refresh left the service in state %q, want %q", got, StateConnected)
	}
	if _, err := f.st.LoadSession(runService); err != nil {
		t.Fatalf("a blocked refresh lost the stored session")
	}
	checks := 0
	for _, rec := range f.p.Requests() {
		if rec.Method == http.MethodGet && rec.Path == "/sso/token-info" {
			checks++
		}
	}
	if checks != 0 {
		t.Fatalf("a blocked refresh started %d session check(s), want none", checks)
	}
	_, retryAt, lastErr := refreshTiming(f.s)
	if want := attempt.seen.Add(RetryMin); !retryAt.Equal(want) {
		t.Fatalf("a blocked refresh scheduled the next one %v after it, want %v", retryAt.Sub(attempt.seen), RetryMin)
	}
	if lastErr != CodeUpstream {
		t.Fatalf("a blocked refresh left the error %q, want %q", lastErr, CodeUpstream)
	}
}

// shortRefreshService is a test plugin whose Refresh reports the expiry the
// test sets and whose Liveness can be made to fail after it.
type shortRefreshService struct {
	*testService
	refreshExp   time.Time
	liveExp      time.Time
	liveErr      error
	livenessCall atomic.Int32
}

func (s *shortRefreshService) Refresh(context.Context, Client) (time.Time, error) {
	return s.refreshExp, nil
}

func (s *shortRefreshService) Liveness(context.Context, Client) (time.Time, error) {
	s.livenessCall.Add(1)
	if s.liveErr != nil {
		return time.Time{}, s.liveErr
	}
	return s.liveExp, nil
}

// TestRefreshRetainsShortExpiry checks that a verified expiry shorter than the
// refresh reserve is still recorded when the confirmation fails, and that an
// already elapsed verified expiry ends the session at once.
func TestRefreshRetainsShortExpiry(t *testing.T) {
	t.Run("shorter expiry survives failed confirmation", func(t *testing.T) {
		var svc *shortRefreshService
		f, start := newRefreshPluginTest(t, func(p *fakeportal.Portal) Service {
			svc = &shortRefreshService{testService: newTestService(p)}
			svc.refreshExp = startFrom(p).Add(30 * time.Second)
			svc.liveErr = Errf(CodeUpstream, "the session check failed")
			return svc
		})
		f.s.mu.Lock()
		sess, gen := f.s.sess, f.s.gen
		f.s.mu.Unlock()
		f.c.refresh(f.s, sess, gen)

		want := start.Add(30 * time.Second)
		status := recoveryStatus(t, f.c)
		if !status.ExpiresAt.Equal(want) {
			t.Fatalf("the verified shorter expiry is %v after the start, want %v",
				status.ExpiresAt.Sub(start), 30*time.Second)
		}
		if status.ExpiryBasis != "reported" {
			t.Fatalf("the verified shorter expiry basis = %q, want %q", status.ExpiryBasis, "reported")
		}
		if got := svc.livenessCall.Load(); got != 1 {
			t.Fatalf("the failed confirmation ran %d liveness check(s), want 1", got)
		}
		row, err := f.st.LoadSession(runService)
		if err != nil {
			t.Fatalf("LoadSession returned an error: %v", err)
		}
		if row.ExpiresAt != want.Unix() {
			t.Fatal("the store did not keep the verified shorter expiry")
		}
		if got := stateOf(f.s); got != StateConnected {
			t.Fatalf("a session with 30 s left is in state %q, want %q", got, StateConnected)
		}
	})
	t.Run("elapsed expiry expires at once", func(t *testing.T) {
		var svc *shortRefreshService
		f, _ := newRefreshPluginTest(t, func(p *fakeportal.Portal) Service {
			svc = &shortRefreshService{testService: newTestService(p)}
			svc.refreshExp = startFrom(p)
			svc.liveExp = startFrom(p).Add(time.Hour)
			return svc
		})
		f.s.mu.Lock()
		sess, gen := f.s.sess, f.s.gen
		f.s.mu.Unlock()
		f.c.refresh(f.s, sess, gen)

		if got := stateOf(f.s); got != StateNotConnected {
			t.Fatalf("an elapsed verified expiry left the service in state %q, want %q", got, StateNotConnected)
		}
		status := recoveryStatus(t, f.c)
		if status.Reason != "expired" {
			t.Fatalf("an elapsed verified expiry left reason %q, want %q", status.Reason, "expired")
		}
		if !status.ExpiresAt.IsZero() {
			t.Fatal("an elapsed verified expiry still reports an expiry")
		}
		if got := svc.livenessCall.Load(); got != 0 {
			t.Fatalf("an elapsed verified expiry ran %d liveness check(s), want 0", got)
		}
		if _, err := f.st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("an elapsed verified expiry left a stored session")
		}
	})
}

// startFrom returns the fake portal's current clock time, the time every
// refresh test starts from.
func startFrom(p *fakeportal.Portal) time.Time { return p.Clock.Now() }

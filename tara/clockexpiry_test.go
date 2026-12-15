package tara

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// waitFor fails the test unless cond becomes true within 1 s of real time. It
// waits for goroutines only and never moves a clock.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("%s within 1 s of real time", what)
}

// logRecord is one log line captured by logSink.
type logRecord struct {
	Level   slog.Level
	Message string
	Attrs   map[string]slog.Value
}

// logSink is a slog.Handler that keeps every record for assertions. It holds
// no portal text of its own; it only records what the core logs.
type logSink struct {
	mu      sync.Mutex
	records []logRecord
}

func (s *logSink) Enabled(context.Context, slog.Level) bool { return true }

func (s *logSink) Handle(_ context.Context, r slog.Record) error {
	rec := logRecord{Level: r.Level, Message: r.Message, Attrs: make(map[string]slog.Value)}
	r.Attrs(func(a slog.Attr) bool {
		rec.Attrs[a.Key] = a.Value
		return true
	})
	s.mu.Lock()
	s.records = append(s.records, rec)
	s.mu.Unlock()
	return nil
}

func (s *logSink) WithAttrs([]slog.Attr) slog.Handler { return s }
func (s *logSink) WithGroup(string) slog.Handler      { return s }

func (s *logSink) snapshot() []logRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]logRecord(nil), s.records...)
}

func (s *logSink) withMessage(msg string) []logRecord {
	var found []logRecord
	for _, rec := range s.snapshot() {
		if rec.Message == msg {
			found = append(found, rec)
		}
	}
	return found
}

// allText returns every message, key and value the core logged, for checking
// that nothing secret reached the log.
func (s *logSink) allText() string {
	var b strings.Builder
	for _, rec := range s.snapshot() {
		b.WriteString(rec.Message)
		b.WriteByte('\n')
		for key, value := range rec.Attrs {
			b.WriteString(key)
			b.WriteByte('=')
			if value.Kind() == slog.KindString {
				b.WriteString(value.String())
			} else {
				b.WriteString(fmt.Sprint(value.Any()))
			}
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// stringAttr returns the string attribute key of rec and fails when it is not
// there or has another kind.
func stringAttr(t *testing.T, rec logRecord, key string) string {
	t.Helper()
	value, ok := rec.Attrs[key]
	if !ok {
		t.Fatalf("log line %q has no attribute %q", rec.Message, key)
	}
	if value.Kind() != slog.KindString {
		t.Fatalf("log attribute %q has kind %v, want a string", key, value.Kind())
	}
	return value.String()
}

// durationAttr returns the duration attribute key of rec and fails when it is
// not there or has another kind.
func durationAttr(t *testing.T, rec logRecord, key string) time.Duration {
	t.Helper()
	value, ok := rec.Attrs[key]
	if !ok {
		t.Fatalf("log line %q has no attribute %q", rec.Message, key)
	}
	if value.Kind() != slog.KindDuration {
		t.Fatalf("log attribute %q has kind %v, want a duration", key, value.Kind())
	}
	return value.Duration()
}

// newLoggedRefreshTest builds a refresh test whose core logs into sink.
func newLoggedRefreshTest(t *testing.T) (*execTest, time.Time, *logSink) {
	t.Helper()
	p := fakeportal.New(t)
	st := testStore(t)
	sink := &logSink{}
	opts := testCoreOptions(st, p, newTestService(p))
	opts.Logger = slog.New(sink)
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	start := connectForRefresh(t, c, p)
	return &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: start}, start, sink
}

// newRefreshPluginTest builds a refresh test around a plugin the test provides.
func newRefreshPluginTest(t *testing.T, build func(*fakeportal.Portal) Service) (*execTest, time.Time) {
	t.Helper()
	p := fakeportal.New(t)
	st := testStore(t)
	c := newTestCore(t, st, p, build(p))
	start := connectForRefresh(t, c, p)
	return &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: start}, start
}

// timerClock records the last wait the worker asked the clock for.
type timerClock struct {
	inner *fakeportal.FakeClock
	mu    sync.Mutex
	last  time.Duration
	calls int
}

func (c *timerClock) Now() time.Time { return c.inner.Now() }

func (c *timerClock) After(d time.Duration) <-chan time.Time {
	ch := c.inner.After(d)
	c.mu.Lock()
	c.last = d
	c.calls++
	c.mu.Unlock()
	return ch
}

func (c *timerClock) afterCalls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func (c *timerClock) lastWait() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last
}

// scriptedLiveness is the test plugin with a Liveness answer the test can
// replace, to exercise a check that fails without an HTTP round trip.
type scriptedLiveness struct {
	*testService
	mu    sync.Mutex
	err   error
	calls int
}

var _ Service = (*scriptedLiveness)(nil)

func (s *scriptedLiveness) Liveness(ctx context.Context, c Client) (time.Time, error) {
	s.mu.Lock()
	err := s.err
	s.calls++
	s.mu.Unlock()
	if err != nil {
		return time.Time{}, err
	}
	return s.testService.Liveness(ctx, c)
}

func (s *scriptedLiveness) setErr(err error) {
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
}

func (s *scriptedLiveness) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// TestConnectedSessionExpiresByClock checks that a connected session whose
// refresh keeps failing is retried before its expiry and ended by the clock at
// the expiry, answering the operation and the Rediscover that are waiting.
func TestConnectedSessionExpiresByClock(t *testing.T) {
	f, start := newRefreshTest(t)
	expiry := start.Add(refreshTTL)
	f.p.FailAlways("GET", "/sso/refresh", http.StatusBadGateway, "")

	advanceToRefresh(t, f, 5*time.Second)
	waitRefreshFailure(t, f, RetryMin, start)
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a failed refresh before the expiry left the service in state %q, want %q", got, StateConnected)
	}

	second := advanceToRefresh(t, f, time.Second)
	waitRefreshFailure(t, f, 2*RetryMin, second.seen.Add(-time.Minute))
	if got := refreshCount(f.p); got < 2 {
		t.Fatalf("the portal saw %d refresh requests before the expiry, want at least 2", got)
	}
	if !f.p.Clock.Now().Before(expiry) {
		t.Fatalf("the test's second refresh was not before the expiry")
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a failed refresh before the expiry left the service in state %q, want %q", got, StateConnected)
	}

	// Hold the worker in one operation, so that another operation and a
	// discovery call wait for it when the clock reaches the expiry.
	release := blockWorker(t, f.c)
	queuedErr := make(chan error, 1)
	go func() {
		_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{}, nopFn)
		queuedErr <- err
	}()
	waitFor(t, "the second operation did not wait in the queue", func() bool {
		waiting, busy := queueState(f.s)
		return busy && waiting == 1
	})
	rediscoverErr := make(chan error, 1)
	go func() {
		rediscoverErr <- f.c.Rediscover(context.Background(), runService)
	}()
	waitFor(t, "Rediscover did not wait for the worker", func() bool {
		f.s.mu.Lock()
		defer f.s.mu.Unlock()
		return len(f.s.discoverWaiters) == 1
	})

	if remaining := expiry.Sub(f.p.Clock.Now()); remaining > 0 {
		f.p.Clock.Advance(remaining)
	}
	release()

	waitFor(t, "the session did not expire when the clock reached its expiry", func() bool {
		return stateOf(f.s) == StateNotConnected
	})
	status, err := f.c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error")
	}
	if status.State != StateNotConnected {
		t.Fatalf("a session expired by the clock is in state %q, want %q", status.State, StateNotConnected)
	}
	if status.Reason != "expired" {
		t.Fatalf("a session expired by the clock has reason %q, want %q", status.Reason, "expired")
	}
	if _, err := f.st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a session expired by the clock left a session row in the store")
	}
	select {
	case err := <-queuedErr:
		if err == nil || err.Error() != "not_connected: session expired" {
			t.Fatalf("the pending operation got %q, want %q", errorText(err), "not_connected: session expired")
		}
	case <-time.After(time.Second):
		t.Fatalf("the pending operation was not answered when the session expired by the clock")
	}
	select {
	case err := <-rediscoverErr:
		if err == nil || err.Error() != "not_connected: session expired" {
			t.Fatalf("the waiting Rediscover got %q, want %q", errorText(err), "not_connected: session expired")
		}
	case <-time.After(time.Second):
		t.Fatalf("the waiting Rediscover was not answered when the session expired by the clock")
	}
}

// errorText returns the text of err without ever printing a whole struct.
func errorText(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}

// TestExpiryWakesIdleWorker checks that a long retry backoff does not keep an
// idle worker asleep past the expiry: the wait includes the expiry itself, and
// the clock expiry is logged with the service name.
func TestExpiryWakesIdleWorker(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	sink := &logSink{}
	clock := &timerClock{inner: p.Clock}
	opts := testCoreOptions(st, p, newTestService(p))
	opts.Clock = clock
	opts.Logger = slog.New(sink)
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

	waitFor(t, "the connected worker did not register its first wait", func() bool {
		return clock.afterCalls() > 0
	})

	now := p.Clock.Now()
	expiry := now.Add(2 * time.Second)
	f.s.mu.Lock()
	f.s.sess.setExpiry(expiry, now)
	f.s.refreshBackoff = RetryMax
	f.s.refreshRetryAt = now.Add(RetryMax)
	f.s.lastErr = CodeUpstream
	f.s.mu.Unlock()
	f.s.signal()

	waitFor(t, "the worker did not wait for the expiry instead of the far retry", func() bool {
		return clock.lastWait() == 2*time.Second
	})
	p.Clock.Advance(2 * time.Second)

	waitFor(t, "the idle worker did not end the session at its expiry", func() bool {
		return stateOf(f.s) == StateNotConnected
	})
	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error")
	}
	if status.Reason != "expired" {
		t.Fatalf("a session expired by the clock has reason %q, want %q", status.Reason, "expired")
	}
	if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a session expired by the clock left a session row in the store")
	}

	waitFor(t, "the clock expiry was not logged", func() bool {
		return len(sink.withMessage("session expired by the clock")) > 0
	})
	records := sink.withMessage("session expired by the clock")
	if len(records) != 1 {
		t.Fatalf("the clock expiry was logged %d times, want once", len(records))
	}
	if records[0].Level != slog.LevelWarn {
		t.Fatalf("the clock expiry was logged at %v, want %v", records[0].Level, slog.LevelWarn)
	}
	if got := stringAttr(t, records[0], "service"); got != "test" {
		t.Fatalf("the clock expiry log has service %q, want %q", got, "test")
	}
}

// TestUpstreamRefreshFailureAsksLiveness checks that an upstream refresh
// failure asks the portal's session check: dead ends the session at once, alive
// retries, and a check that cannot answer leaves the session to the retry.
func TestUpstreamRefreshFailureAsksLiveness(t *testing.T) {
	t.Run("liveness expired ends the session", func(t *testing.T) {
		f, start := newRefreshTest(t)
		expiry := start.Add(refreshTTL)
		f.p.Expire(portalSession(t, f))
		f.p.FailAlways("GET", "/sso/refresh", http.StatusInternalServerError, "")

		advanceToRefresh(t, f, 5*time.Second)
		waitFor(t, "the session did not end when Liveness declared it dead", func() bool {
			return stateOf(f.s) == StateNotConnected
		})
		status, err := f.c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error")
		}
		if status.State != StateNotConnected {
			t.Fatalf("a session Liveness declared dead is in state %q, want %q", status.State, StateNotConnected)
		}
		if status.Reason != "expired" {
			t.Fatalf("a session Liveness declared dead has reason %q, want %q", status.Reason, "expired")
		}
		if _, err := f.st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a session Liveness declared dead left a session row in the store")
		}
		if got := livenessCount(f.p); got != 1 {
			t.Fatalf("the core asked Liveness %d times, want once", got)
		}
		if got := refreshCount(f.p); got != 1 {
			t.Fatalf("the portal saw %d refresh requests, want the one failed attempt", got)
		}
		if !f.p.Clock.Now().Before(expiry) {
			t.Fatalf("the session ended at or after its expiry, want at once before it")
		}
		backoffDelay, retryAt, lastErr := refreshTiming(f.s)
		if backoffDelay != 0 || !retryAt.IsZero() || lastErr != "" {
			t.Fatalf("a session ended by Liveness kept a retry or error")
		}
	})

	t.Run("liveness alive retries", func(t *testing.T) {
		f, start := newRefreshTest(t)
		f.p.FailAlways("GET", "/sso/refresh", http.StatusInternalServerError, "")

		attempt := advanceToRefresh(t, f, 5*time.Second)
		retryAt := waitRefreshFailure(t, f, RetryMin, start)
		if want := attempt.seen.Add(RetryMin); !retryAt.Equal(want) {
			t.Fatalf("the retry after an alive session check is %v after the attempt, want %v",
				retryAt.Sub(attempt.seen), RetryMin)
		}
		if got := livenessCount(f.p); got != 1 {
			t.Fatalf("the core asked Liveness %d times, want once", got)
		}
		if got := stateOf(f.s); got != StateConnected {
			t.Fatalf("an alive session after a failed refresh is in state %q, want %q", got, StateConnected)
		}
		if _, err := f.st.LoadSession(runService); err != nil {
			t.Fatalf("an alive session after a failed refresh lost the stored session")
		}
		if got := refreshCount(f.p); got != 1 {
			t.Fatalf("the portal saw %d refresh requests, want the one failed attempt", got)
		}

		// The alive answer still retries the refresh at the backoff.
		advanceToRefresh(t, f, time.Second)
		waitRefreshFailure(t, f, 2*RetryMin, retryAt)
		if got := refreshCount(f.p); got != 2 {
			t.Fatalf("the portal saw %d refresh requests, want the failed one and its retry", got)
		}
	})

	t.Run("liveness failure keeps the session and retries", func(t *testing.T) {
		f, start := newRefreshTest(t)
		f.p.FailAlways("GET", "/sso/refresh", http.StatusInternalServerError, "")
		f.p.FailNext("GET", "/sso/token-info", http.StatusInternalServerError, "")

		attempt := advanceToRefresh(t, f, 5*time.Second)
		retryAt := waitRefreshFailure(t, f, RetryMin, start)
		if want := attempt.seen.Add(RetryMin); !retryAt.Equal(want) {
			t.Fatalf("the retry after an unchecked session is %v after the attempt, want %v",
				retryAt.Sub(attempt.seen), RetryMin)
		}
		if got := livenessCount(f.p); got != 1 {
			t.Fatalf("the core asked Liveness %d times, want once", got)
		}
		if got := stateOf(f.s); got != StateConnected {
			t.Fatalf("a session whose check answered 500 is in state %q, want %q", got, StateConnected)
		}
		if _, err := f.st.LoadSession(runService); err != nil {
			t.Fatalf("a session whose check answered 500 lost the stored session")
		}

		f.p.ClearFailures()
		second := advanceToRefresh(t, f, 10*time.Second)
		waitFor(t, "a later working refresh did not clear the failure", func() bool {
			_, _, lastErr := refreshTiming(f.s)
			return lastErr == ""
		})
		status, err := f.c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error")
		}
		if status.State != StateConnected {
			t.Fatalf("a recovered session is in state %q, want %q", status.State, StateConnected)
		}
		if status.LastError != "" {
			t.Fatalf("a recovered session has LastError %q, want none", status.LastError)
		}
		if want := second.seen.Add(refreshTTL); !status.ExpiresAt.Equal(want) {
			t.Fatalf("the recovered session expires %v after the attempt, want %v",
				status.ExpiresAt.Sub(second.seen), refreshTTL)
		}
		if got := refreshCount(f.p); got != 2 {
			t.Fatalf("the portal saw %d refresh requests, want the failed one and the recovered one", got)
		}
	})

	t.Run("liveness timeout keeps the session and retries", func(t *testing.T) {
		var scripted *scriptedLiveness
		f, start := newRefreshPluginTest(t, func(p *fakeportal.Portal) Service {
			scripted = &scriptedLiveness{testService: newTestService(p)}
			return scripted
		})
		scripted.setErr(Errf(CodeTimeout, "request timed out"))
		f.p.FailAlways("GET", "/sso/refresh", http.StatusInternalServerError, "")

		attempt := advanceToRefresh(t, f, 5*time.Second)
		retryAt := waitRefreshFailure(t, f, RetryMin, start)
		if want := attempt.seen.Add(RetryMin); !retryAt.Equal(want) {
			t.Fatalf("the retry after a timed-out check is %v after the attempt, want %v",
				retryAt.Sub(attempt.seen), RetryMin)
		}
		if got := scripted.callCount(); got != 1 {
			t.Fatalf("the core asked Liveness %d times, want once", got)
		}
		if got := stateOf(f.s); got != StateConnected {
			t.Fatalf("a session whose check timed out is in state %q, want %q", got, StateConnected)
		}
		if _, err := f.st.LoadSession(runService); err != nil {
			t.Fatalf("a session whose check timed out lost the stored session")
		}

		scripted.setErr(nil)
		f.p.ClearFailures()
		second := advanceToRefresh(t, f, 10*time.Second)
		waitFor(t, "a later working refresh did not clear the timeout failure", func() bool {
			_, _, lastErr := refreshTiming(f.s)
			return lastErr == ""
		})
		status, err := f.c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error")
		}
		if status.State != StateConnected {
			t.Fatalf("a session recovered from a timed-out check is in state %q, want %q", status.State, StateConnected)
		}
		if status.LastError != "" {
			t.Fatalf("a session recovered from a timed-out check has LastError %q, want none", status.LastError)
		}
		if want := second.seen.Add(refreshTTL); !status.ExpiresAt.Equal(want) {
			t.Fatalf("the recovered session expires %v after the attempt, want %v",
				status.ExpiresAt.Sub(second.seen), refreshTTL)
		}
	})
}

// TestRefreshFailureIsLogged checks the warning a failed refresh leaves: the
// service, the error code, the retry delay and the error's own text, and no
// response body or cookie.
func TestRefreshFailureIsLogged(t *testing.T) {
	f, start, sink := newLoggedRefreshTest(t)
	const marker = "portal-body-secret-4f1c"
	f.p.FailAlways("GET", "/sso/refresh", http.StatusBadGateway, marker)
	cookie := portalSession(t, f)

	attempt := advanceToRefresh(t, f, 5*time.Second)
	retryAt := waitRefreshFailure(t, f, RetryMin, start)
	if want := attempt.seen.Add(RetryMin); !retryAt.Equal(want) {
		t.Fatalf("the failed refresh scheduled the retry %v after the attempt, want %v",
			retryAt.Sub(attempt.seen), RetryMin)
	}
	waitFor(t, "the failed refresh was not logged", func() bool {
		return len(sink.withMessage("refresh failed")) > 0
	})
	records := sink.withMessage("refresh failed")
	if len(records) != 1 {
		t.Fatalf("refresh failed was logged %d times, want once", len(records))
	}
	rec := records[0]
	if rec.Level != slog.LevelWarn {
		t.Fatalf("refresh failed was logged at %v, want %v", rec.Level, slog.LevelWarn)
	}
	if got := stringAttr(t, rec, "service"); got != "test" {
		t.Fatalf("refresh failed logged service %q, want %q", got, "test")
	}
	if got := stringAttr(t, rec, "code"); got != string(CodeUpstream) {
		t.Fatalf("refresh failed logged code %q, want %q", got, CodeUpstream)
	}
	if got := durationAttr(t, rec, "retry_in"); got != RetryMin {
		t.Fatalf("refresh failed logged retry_in %v, want %v", got, RetryMin)
	}
	if got := stringAttr(t, rec, "error"); got != "upstream_failure: refresh answered 502" {
		t.Fatalf("refresh failed logged error %q, want %q", got, "upstream_failure: refresh answered 502")
	}
	text := sink.allText()
	if strings.Contains(text, marker) {
		t.Fatalf("the log contains the portal's response body")
	}
	if cookie != "" && strings.Contains(text, cookie) {
		t.Fatalf("the log contains the session cookie value")
	}
}

// TestRefreshSuccessAfterFailureLogged checks that a working refresh after
// failures logs one Info line and not one per later success.
func TestRefreshSuccessAfterFailureLogged(t *testing.T) {
	f, start, sink := newLoggedRefreshTest(t)
	f.p.FailAlways("GET", "/sso/refresh", http.StatusBadGateway, "")

	advanceToRefresh(t, f, 5*time.Second)
	waitRefreshFailure(t, f, RetryMin, start)

	f.p.ClearFailures()
	first := advanceToRefresh(t, f, 10*time.Second)
	waitFor(t, "the successful refresh after a failure was not logged", func() bool {
		return len(sink.withMessage("refresh succeeded")) > 0
	})
	records := sink.withMessage("refresh succeeded")
	if len(records) != 1 {
		t.Fatalf("the recovered refresh was logged %d times, want once", len(records))
	}
	if records[0].Level != slog.LevelInfo {
		t.Fatalf("the recovered refresh was logged at %v, want %v", records[0].Level, slog.LevelInfo)
	}
	if got := stringAttr(t, records[0], "service"); got != "test" {
		t.Fatalf("the recovered refresh logged service %q, want %q", got, "test")
	}
	waitFor(t, "the recovered refresh did not clear LastError", func() bool {
		status, err := f.c.Status(runService)
		return err == nil && status.LastError == ""
	})
	status, err := f.c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error")
	}
	if want := first.seen.Add(refreshTTL); !status.ExpiresAt.Equal(want) {
		t.Fatalf("the recovered session expires %v after the attempt, want %v",
			status.ExpiresAt.Sub(first.seen), refreshTTL)
	}

	second := advanceToRefresh(t, f, 10*time.Second)
	waitFor(t, "the second successful refresh did not complete", func() bool {
		status, err := f.c.Status(runService)
		return err == nil && status.ExpiresAt.Equal(second.seen.Add(refreshTTL))
	})
	fakeportal.Never(t, func() bool {
		return len(sink.withMessage("refresh succeeded")) != 1
	})
}

// refreshTimeoutService is the test plugin whose Refresh makes the refresh
// context expire and then reports a timeout, without waiting for the real 30 s.
type refreshTimeoutService struct {
	*testService
	onTimeout func()
}

var _ Service = (*refreshTimeoutService)(nil)

func (s *refreshTimeoutService) Refresh(ctx context.Context, c Client) (time.Time, error) {
	if s.onTimeout != nil {
		s.onTimeout()
	}
	if err := ctx.Err(); err == nil {
		return time.Time{}, Errf(CodeUpstream, "the test could not expire the refresh context")
	}
	return time.Time{}, Errf(CodeTimeout, "request timed out")
}

// TestRefreshTimeoutGivesLivenessItsOwnTimeout checks that a refresh whose own
// context has expired still gives the portal's session check a fresh timeout,
// so a dead session is ended instead of being retried until the clock runs out.
func TestRefreshTimeoutGivesLivenessItsOwnTimeout(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	plugin := &refreshTimeoutService{testService: newTestService(p)}
	c, err := New(testCoreOptions(st, p, plugin))
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	plugin.onTimeout = func() {
		c.cancelWork() // the refresh context ends with the old work context
		fresh, cancel := context.WithCancel(context.Background())
		c.workCtx = fresh
		c.cancelWork = cancel
	}
	start := connectForRefresh(t, c, p)
	f := &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: start}

	f.p.Expire(portalSession(t, f))
	f.s.mu.Lock()
	sess, gen := f.s.sess, f.s.gen
	f.s.mu.Unlock()
	c.refresh(f.s, sess, gen)

	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error")
	}
	if status.State != StateNotConnected {
		t.Fatalf("a timed-out refresh whose session check said dead left the service in state %q, want %q",
			status.State, StateNotConnected)
	}
	if status.Reason != "expired" {
		t.Fatalf("a timed-out refresh whose session check said dead left reason %q, want %q",
			status.Reason, "expired")
	}
	if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a timed-out refresh whose session check said dead left a session row in the store")
	}
}

package tara

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// readDataOrDenied is the plugin's own reading of the data route: a 403 or a
// 401 means the portal refused this resource, which a plugin reports as
// ErrMaybeExpired and leaves to the core to confirm.
func readDataOrDenied(ctx context.Context, op *Op) (any, error) {
	resp, err := op.Client.Do(ctx, execDataRequest(op.Subject.ID))
	if err != nil {
		return nil, err
	}
	switch {
	case resp.Status == http.StatusForbidden, resp.Status == http.StatusUnauthorized:
		return nil, ErrMaybeExpired
	case resp.Status != http.StatusOK:
		return nil, Errf(CodeUpstream, "the data route answered %d", resp.Status)
	}
	return "ok", nil
}

// livenessCount returns how many session checks the fake portal received.
func livenessCount(p *fakeportal.Portal) int {
	count := 0
	for _, rec := range p.Requests() {
		if rec.Method == http.MethodGet && rec.Path == "/sso/token-info" {
			count++
		}
	}
	return count
}

// TestData403IsResourceDenied checks that a refusal of one resource on a live
// session is the portal's answer about that resource, not about the session.
func TestData403IsResourceDenied(t *testing.T) {
	f := newIdentityTest(t)
	f.p.FailAlways("GET", "/api/data", http.StatusForbidden, "")

	trace := &hookTrace{}
	var gotSubject Actor
	result, subject, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
		func(ctx context.Context, op *Op) (any, error) {
			gotSubject = op.Subject
			return readDataOrDenied(ctx, op)
		})
	if code := CodeOf(err); code != CodeResourceDenied {
		t.Fatalf("a 403 from the data route gave code %q, want %q", code, CodeResourceDenied)
	}
	if err == nil || err.Error() != "resource_denied: the portal refused this request" {
		t.Fatalf("a 403 from the data route did not give our own resource refusal")
	}
	if result != nil {
		t.Fatalf("a refused resource returned a result")
	}
	if gotSubject != wantPrincipal {
		t.Fatalf("the handler of a refused resource did not get the principal")
	}
	if subject != wantPrincipal {
		t.Fatalf("a refused resource did not return the subject it acted as")
	}
	if got := livenessCount(f.p); got != 1 {
		t.Fatalf("the core checked the session %d times, want once", got)
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a refused resource left the service in state %q, want %q", got, StateConnected)
	}
	if _, err := f.st.LoadSession(runService); err != nil {
		t.Fatalf("a refused resource lost the stored session")
	}
	if got := trace.finishes(); got != 1 {
		t.Fatalf("Finish ran %d times, want once", got)
	}
	_, _, finishErr := trace.answered()
	if code := CodeOf(finishErr); code != CodeResourceDenied {
		t.Fatalf("Finish got code %q, want %q", code, CodeResourceDenied)
	}
}

// TestData403LivenessUnavailable checks that a session check that cannot be
// read is not taken as proof of anything: the session stays, the answer is our
// upstream failure.
func TestData403LivenessUnavailable(t *testing.T) {
	f := newIdentityTest(t)
	f.p.FailAlways("GET", "/api/data", http.StatusForbidden, "")
	f.p.FailNext("GET", "/sso/token-info", http.StatusInternalServerError, "")

	result, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
		func(ctx context.Context, op *Op) (any, error) { return readDataOrDenied(ctx, op) })
	if code := CodeOf(err); code != CodeUpstream {
		t.Fatalf("a refused resource whose session cannot be checked gave code %q, want %q", code, CodeUpstream)
	}
	if err == nil || err.Error() != "upstream_failure: could not check the session" {
		t.Fatalf("a refused resource whose session cannot be checked did not give our own upstream error")
	}
	if result != nil {
		t.Fatalf("an unconfirmed refusal returned a result")
	}
	if got := livenessCount(f.p); got != 1 {
		t.Fatalf("the core checked the session %d times, want once", got)
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("an unconfirmed refusal left the service in state %q, want %q", got, StateConnected)
	}
	if _, err := f.st.LoadSession(runService); err != nil {
		t.Fatalf("an unconfirmed refusal lost the stored session")
	}
}

// TestData403WithDeadSession checks that a refusal on a session the portal
// declares dead ends the session: the caller is told to log in again, the row
// is gone and the operations that were waiting are answered too.
func TestData403WithDeadSession(t *testing.T) {
	f := newIdentityTest(t)
	f.p.FailAlways("GET", "/api/data", http.StatusForbidden, "")
	f.p.FailNext("GET", "/sso/token-info", http.StatusUnauthorized, "")
	release := f.p.Hold("GET", "/api/data")
	defer release()

	firstErr := make(chan error, 1)
	go func() {
		_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) { return readDataOrDenied(ctx, op) })
		firstErr <- err
	}()
	f.p.WaitRequest(t, "GET", "/api/data")

	// While the first operation is held inside the portal, a second one waits in
	// the queue: ending the session has to answer it as well.
	waitingTrace := &hookTrace{}
	var queuedRan atomic.Bool
	queuedErr := make(chan error, 1)
	go func() {
		_, _, err := f.c.Run(context.Background(), runService, "", waitingTrace.hooks(),
			func(context.Context, *Op) (any, error) {
				queuedRan.Store(true)
				return "ok", nil
			})
		queuedErr <- err
	}()
	eventually(t, "the second operation is waiting in the queue", func() bool {
		waiting, busy := queueState(f.s)
		return busy && waiting == 1
	})

	release()

	if err := <-firstErr; err == nil || err.Error() != "not_connected: session expired" {
		t.Fatalf("a refusal on a dead session gave code %q, want %q", CodeOf(err), CodeNotConnected)
	}
	if err := <-queuedErr; err == nil || err.Error() != "not_connected: session expired" {
		t.Fatalf("an operation queued when the session died gave code %q, want %q", CodeOf(err), CodeNotConnected)
	}
	if queuedRan.Load() {
		t.Fatalf("an operation queued when the session died ran its handler")
	}
	rejected := waitingTrace.rejects()
	if len(rejected) != 1 || rejected[0].Error() != "not_connected: session expired" {
		t.Fatalf("Reject ran %d times for an operation queued when the session died, want once with the same error", len(rejected))
	}
	if got := livenessCount(f.p); got != 1 {
		t.Fatalf("the core checked the session %d times, want once", got)
	}
	if got := stateOf(f.s); got != StateNotConnected {
		t.Fatalf("a dead session left the service in state %q, want %q", got, StateNotConnected)
	}
	status, err := f.c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error")
	}
	if status.Reason != "expired" {
		t.Fatalf("a dead session left reason %q, want %q", status.Reason, "expired")
	}
	if _, err := f.st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a dead session left a session row in the store")
	}
	if status.Principal == nil || status.Principal.ID != testPrincipalID {
		t.Fatalf("a dead session lost the principal")
	}
}

// TestLivenessUpdatesExpiryNotRefreshedAt checks what a successful session
// check writes: the expiry the portal reports, and not the time of refresh.
func TestLivenessUpdatesExpiryNotRefreshedAt(t *testing.T) {
	f := newIdentityTest(t)
	f.p.FailNext("GET", "/api/data", http.StatusForbidden, "")

	before, err := f.c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error")
	}
	if !before.RefreshedAt.Equal(f.now) {
		t.Fatalf("the connected session was not refreshed at the time the test connected it")
	}
	if !before.ExpiresAt.Equal(f.now.Add(time.Hour)) {
		t.Fatalf("the connected session did not get the expiry the test stored")
	}

	// A minute passes before the operation, so a check that writes the wrong
	// time into refreshed_at cannot pass by being equal to the connection's.
	f.p.Clock.Advance(time.Minute)

	if _, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
		func(ctx context.Context, op *Op) (any, error) { return readDataOrDenied(ctx, op) }); CodeOf(err) != CodeResourceDenied {
		t.Fatalf("a refused resource gave code %q, want %q", CodeOf(err), CodeResourceDenied)
	}

	// The fake portal's default lifetime is 15 minutes; its session check
	// reports the expiry it holds for the session, which no advance moved.
	want := f.now.Add(15 * time.Minute)
	after, err := f.c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error")
	}
	if !after.ExpiresAt.Equal(want) {
		t.Fatalf("the session check did not move the expiry to the portal's own expiry")
	}
	if !after.RefreshedAt.Equal(f.now) {
		t.Fatalf("the session check changed the time of refresh")
	}
	// The same two times must have reached the store: an expiry that only lives
	// in memory would be lost at the next restart.
	stored, err := f.st.LoadSession(runService)
	if err != nil {
		t.Fatalf("reading the stored session returned an error")
	}
	if stored.ExpiresAt != want.Unix() {
		t.Fatalf("the stored expiry is not the expiry the session check reported")
	}
	if stored.RefreshedAt != f.now.Unix() {
		t.Fatalf("the stored time of refresh is not the connection's")
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a checked session left the service in state %q, want %q", got, StateConnected)
	}
}

// deadlineService is the test plugin with a seam that records the deadline the
// core gives its session check.
type deadlineService struct {
	*testService

	mu       sync.Mutex
	deadline time.Time
	seen     bool
}

var _ Service = (*deadlineService)(nil)

func (s *deadlineService) Liveness(ctx context.Context, c Client) (time.Time, error) {
	s.mu.Lock()
	if deadline, ok := ctx.Deadline(); ok {
		s.deadline, s.seen = deadline, true
	}
	s.mu.Unlock()
	return s.testService.Liveness(ctx, c)
}

// checkDeadline returns the deadline the session check was given.
func (s *deadlineService) checkDeadline() (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deadline, s.seen
}

// TestLivenessGetsOneRequestTimeout checks that the session check is bounded by
// one request timeout, not by what is left of the whole session.
func TestLivenessGetsOneRequestTimeout(t *testing.T) {
	var plugin *deadlineService
	f := newPluginExecTest(t, func(p *fakeportal.Portal) Service {
		plugin = &deadlineService{testService: newTestService(p)}
		return plugin
	})
	f.p.FailNext("GET", "/api/data", http.StatusForbidden, "")

	start := time.Now()
	if _, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
		func(ctx context.Context, op *Op) (any, error) { return readDataOrDenied(ctx, op) }); CodeOf(err) != CodeResourceDenied {
		t.Fatalf("a refused resource gave code %q, want %q", CodeOf(err), CodeResourceDenied)
	}
	deadline, seen := plugin.checkDeadline()
	if !seen {
		t.Fatalf("the session check got a context without a deadline")
	}
	if !deadline.After(start) {
		t.Fatalf("the session check got a deadline in the past")
	}
	// The operation's own context is as long as the session allows. The check
	// must still be cut at one request timeout after it starts.
	if limit := start.Add(RequestTimeout + 100*time.Millisecond); deadline.After(limit) {
		t.Fatalf("the session check got a deadline %s after it started, want at most one request timeout",
			deadline.Sub(start).Round(time.Second))
	}
}

// panickingLivenessService is the test plugin whose session check can be made
// to panic, as a plugin with a bug would.
type panickingLivenessService struct {
	*testService

	armed atomic.Bool
}

var _ Service = (*panickingLivenessService)(nil)

func (s *panickingLivenessService) arm() { s.armed.Store(true) }

func (s *panickingLivenessService) Liveness(ctx context.Context, c Client) (time.Time, error) {
	if s.armed.Load() {
		panic("secret plugin detail")
	}
	return s.testService.Liveness(ctx, c)
}

// TestLivenessPanicKeepsSession checks that a fault in the session check of a
// plugin is contained: the session stays, the caller gets our own upstream
// error, and Finish runs exactly once.
func TestLivenessPanicKeepsSession(t *testing.T) {
	var plugin *panickingLivenessService
	f := newPluginExecTest(t, func(p *fakeportal.Portal) Service {
		plugin = &panickingLivenessService{testService: newTestService(p)}
		return plugin
	})
	f.p.FailAlways("GET", "/api/data", http.StatusForbidden, "")
	plugin.arm()

	trace := &hookTrace{}
	result, subject, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
		func(ctx context.Context, op *Op) (any, error) { return readDataOrDenied(ctx, op) })
	if code := CodeOf(err); code != CodeUpstream {
		t.Fatalf("a panicking session check gave code %q, want %q", code, CodeUpstream)
	}
	if err == nil || err.Error() != "upstream_failure: could not check the session" {
		t.Fatalf("a panicking session check did not give our own upstream error")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("the error carries the plugin's own text")
	}
	if result != nil {
		t.Fatalf("a panicking session check returned a result")
	}
	if subject != wantPrincipal {
		t.Fatalf("a panicking session check returned a subject that is not the principal")
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a panicking session check left the service in state %q, want %q", got, StateConnected)
	}
	if _, err := f.st.LoadSession(runService); err != nil {
		t.Fatalf("a panicking session check lost the stored session")
	}
	if got := trace.finishes(); got != 1 {
		t.Fatalf("Finish ran %d times after a panicking session check, want exactly once", got)
	}
	_, value, finishErr := trace.answered()
	if value != nil {
		t.Fatalf("Finish got a result after a panicking session check, want nil")
	}
	if code := CodeOf(finishErr); code != CodeUpstream {
		t.Fatalf("Finish got code %q after a panicking session check, want %q", code, CodeUpstream)
	}
}

// TestIdentity403DeadSession checks the identity side of the same rule: an
// identity read the portal refuses on a dead session ends the session, and the
// handler never runs.
func TestIdentity403DeadSession(t *testing.T) {
	f := newIdentityTest(t)
	f.p.Expire(portalSession(t, f))

	trace := &hookTrace{}
	var ran atomic.Bool
	result, subject, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
		func(context.Context, *Op) (any, error) {
			ran.Store(true)
			return "ok", nil
		})
	if err == nil || err.Error() != "not_connected: session expired" {
		t.Fatalf("an identity read on a dead session gave code %q, want %q", CodeOf(err), CodeNotConnected)
	}
	if ran.Load() {
		t.Fatalf("the handler ran although the identity read found the session dead")
	}
	if result != nil {
		t.Fatalf("an operation whose identity read found the session dead returned a result")
	}
	if subject != (Actor{}) {
		t.Fatalf("an operation whose identity read found the session dead returned a subject")
	}
	if got := livenessCount(f.p); got != 1 {
		t.Fatalf("the core checked the session %d times, want once", got)
	}
	if got := stateOf(f.s); got != StateNotConnected {
		t.Fatalf("an identity read on a dead session left the service in state %q, want %q", got, StateNotConnected)
	}
	status, err := f.c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error")
	}
	if status.Reason != "expired" {
		t.Fatalf("an identity read on a dead session left reason %q, want %q", status.Reason, "expired")
	}
	if _, err := f.st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("an identity read on a dead session left a session row in the store")
	}
	if got := trace.finishes(); got != 1 {
		t.Fatalf("Finish ran %d times, want once", got)
	}
}

// TestRefusalLogHasStepAndStatus checks that the refusal log line of the core
// carries the endpoint name and the HTTP status of the refused request, and
// never the query, the body, an actor id or a personal code.
func TestRefusalLogHasStepAndStatus(t *testing.T) {
	f, _, sink := newLoggedRefreshTest(t)
	f.p.FailAlways(http.MethodGet, "/api/data", http.StatusForbidden, "TOPSECRET")
	f.p.ResetRequests()

	result, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
		func(ctx context.Context, op *Op) (any, error) {
			resp, derr := op.Client.Do(ctx, Request{
				Endpoint: "data",
				Query:    url.Values{"q": []string{"QUERY-MARKER"}},
				Header:   http.Header{"x-upp-personal-code": []string{op.Subject.ID}},
			})
			if derr != nil {
				return nil, derr
			}
			if resp.Status == http.StatusForbidden {
				return nil, op.Refusal(ctx, ErrMaybeExpired)
			}
			return nil, Errf(CodeUpstream, "unexpected status %d", resp.Status)
		})
	if CodeOf(err) != CodeResourceDenied {
		t.Fatalf("a refused part gave code %q, want %q", CodeOf(err), CodeResourceDenied)
	}
	if err == nil || err.Error() != "resource_denied: the portal refused this request" {
		t.Fatalf("a refused part did not give our own resource refusal")
	}
	if result != nil {
		t.Fatalf("a refused part returned a result together with an error")
	}
	if got := livenessCount(f.p); got != 1 {
		t.Fatalf("the core checked the session %d time(s), want once", got)
	}
	records := sink.withMessage("operation failed")
	if len(records) != 1 {
		t.Fatalf("the core logged %d operation failed line(s), want one", len(records))
	}
	rec := records[0]
	if got := stringAttr(t, rec, "service"); got != runService {
		t.Errorf("the refusal log service = %q, want %q", got, runService)
	}
	if got := stringAttr(t, rec, "code"); got != string(CodeResourceDenied) {
		t.Errorf("the refusal log code = %q, want %q", got, CodeResourceDenied)
	}
	if got := stringAttr(t, rec, "endpoint"); got != "data" {
		t.Errorf("the refusal log endpoint = %q, want %q", got, "data")
	}
	status, ok := rec.Attrs["status"]
	if !ok {
		t.Fatalf("the refusal log line has no attribute %q", "status")
	}
	if status.Kind() != slog.KindInt64 || status.Int64() != http.StatusForbidden {
		t.Errorf("the refusal log status = %v, want %d", status.Any(), http.StatusForbidden)
	}
	if len(rec.Attrs) != 4 {
		t.Errorf("the refusal log line has %d attribute(s), want 4", len(rec.Attrs))
	}
	text := sink.allText()
	for _, secret := range []string{testPrincipalID, "TOPSECRET", "QUERY-MARKER"} {
		if strings.Contains(text, secret) {
			t.Errorf("the refusal log repeats request data that must not be logged")
		}
	}
}

// TestRefusalAfterRunRejected checks that an Op kept after its operation ended
// cannot start a liveness check or expire the session.
func TestRefusalAfterRunRejected(t *testing.T) {
	f := newIdentityTest(t)
	f.p.FailAlways(http.MethodGet, "/api/data", http.StatusForbidden, "TOPSECRET")
	f.p.FailAlways(http.MethodGet, "/sso/token-info", http.StatusUnauthorized, "")

	var retained *Op
	_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
		func(ctx context.Context, op *Op) (any, error) {
			retained = op
			return "ok", nil
		})
	if err != nil {
		t.Fatalf("Run returned an error (code %q)", CodeOf(err))
	}
	if retained == nil {
		t.Fatalf("the handler got no operation")
	}
	before := livenessCount(f.p)

	refErr := retained.Refusal(context.Background(), ErrMaybeExpired)
	if CodeOf(refErr) != CodeBadRequest {
		t.Fatalf("Refusal on a finished operation gave code %q, want %q",
			CodeOf(refErr), CodeBadRequest)
	}
	if refErr == nil || refErr.Error() != "bad_request: operation is over" {
		t.Fatalf("Refusal on a finished operation did not give our operation-over error")
	}
	if got := livenessCount(f.p); got != before {
		t.Errorf("Refusal on a finished operation made %d liveness check(s), want none", got-before)
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Errorf("Refusal on a finished operation left the service in state %q, want %q",
			got, StateConnected)
	}
}

// TestRefusalBindsCheckToOperationContext checks that a session check started
// by Op.Refusal is bounded by the operation's own deadline, not a detached
// caller context.
func TestRefusalBindsCheckToOperationContext(t *testing.T) {
	var plugin *deadlineService
	f := newPluginExecTest(t, func(p *fakeportal.Portal) Service {
		plugin = &deadlineService{testService: newTestService(p)}
		return plugin
	})
	f.p.FailAlways(http.MethodGet, "/api/data", http.StatusForbidden, "TOPSECRET")
	now := f.p.Clock.Now()
	f.s.mu.Lock()
	f.s.sess.setExpiry(now.Add(RefreshReserve+MinOpBudget+time.Second), now)
	f.s.refreshRetryAt = now.Add(time.Hour)
	f.s.mu.Unlock()

	var opDeadline time.Time
	_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
		func(ctx context.Context, op *Op) (any, error) {
			deadline, ok := ctx.Deadline()
			if !ok {
				return nil, Errf(CodeBadRequest, "operation has no deadline")
			}
			opDeadline = deadline
			resp, derr := op.Client.Do(ctx, execDataRequest(op.Subject.ID))
			if derr != nil {
				return nil, derr
			}
			if resp.Status != http.StatusForbidden {
				return nil, Errf(CodeUpstream, "unexpected status %d", resp.Status)
			}
			return nil, op.Refusal(context.Background(), ErrMaybeExpired)
		})
	if CodeOf(err) != CodeResourceDenied {
		t.Fatalf("a refused part gave code %q, want %q", CodeOf(err), CodeResourceDenied)
	}
	deadline, seen := plugin.checkDeadline()
	if !seen {
		t.Fatalf("the session check got a context without a deadline")
	}
	if deadline.After(opDeadline) {
		t.Errorf("the session check deadline is %s after the operation deadline",
			deadline.Sub(opDeadline).Round(time.Second))
	}
}

// TestRefusalLogKeepsRefusalAfterLaterRequest checks that a later successful
// request does not erase the endpoint and status of the last refusal.
func TestRefusalLogKeepsRefusalAfterLaterRequest(t *testing.T) {
	f, _, sink := newLoggedRefreshTest(t)
	f.p.FailAlways(http.MethodGet, "/api/data", http.StatusForbidden, "TOPSECRET")
	f.p.ResetRequests()

	result, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
		func(ctx context.Context, op *Op) (any, error) {
			resp, derr := op.Client.Do(ctx, execDataRequest(op.Subject.ID))
			if derr != nil {
				return nil, derr
			}
			if resp.Status != http.StatusForbidden {
				return nil, Errf(CodeUpstream, "unexpected status %d", resp.Status)
			}
			resp2, derr := op.Client.Do(ctx, Request{
				Endpoint: "doc",
				PathArgs: map[string]string{"id": "x"},
				Header:   http.Header{"x-upp-personal-code": []string{op.Subject.ID}},
			})
			if derr != nil {
				return nil, derr
			}
			if resp2.Status != http.StatusOK {
				return nil, Errf(CodeUpstream, "unexpected status %d", resp2.Status)
			}
			return nil, op.Refusal(ctx, ErrMaybeExpired)
		})
	if CodeOf(err) != CodeResourceDenied {
		t.Fatalf("a refused part gave code %q, want %q", CodeOf(err), CodeResourceDenied)
	}
	if result != nil {
		t.Fatalf("a refused part returned a result together with an error")
	}
	records := sink.withMessage("operation failed")
	if len(records) != 1 {
		t.Fatalf("the core logged %d operation failed line(s), want one", len(records))
	}
	if got := stringAttr(t, records[0], "endpoint"); got != "data" {
		t.Errorf("the refusal log endpoint = %q, want %q", got, "data")
	}
	status, ok := records[0].Attrs["status"]
	if !ok {
		t.Fatalf("the refusal log line has no attribute %q", "status")
	}
	if status.Kind() != slog.KindInt64 || status.Int64() != http.StatusForbidden {
		t.Errorf("the refusal log status = %v, want %d", status.Any(), http.StatusForbidden)
	}
}

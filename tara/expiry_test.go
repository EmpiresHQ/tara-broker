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

	"github.com/EmpiresHQ/tara-broker/authn"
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

// newUnsettledTest builds a connected core whose logger records every line.
// The session has an hour left, so a test can move the fake clock past ten
// minutes without the worker refreshing it.
func newUnsettledTest(t *testing.T) (*execTest, *logSink) {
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
		t.Fatalf("Start returned an error")
	}
	t.Cleanup(c.Close)
	connectSession(t, c, p)
	p.ResetRequests()
	return &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: p.Clock.Now()}, sink
}

// refusalRun runs one operation as the principal whose data route the portal
// refuses, so that the core asks the portal's own session check to settle it.
func refusalRun(t *testing.T, f *execTest) error {
	t.Helper()
	result, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
		func(ctx context.Context, op *Op) (any, error) { return readDataOrDenied(ctx, op) })
	if result != nil {
		t.Fatalf("a refused operation returned a result")
	}
	return err
}

// TestUnsettledChecksExpire checks that three session checks in a row that
// give no verdict end the session exactly as a dead verdict does, and log one
// warning line with only the service name.
func TestUnsettledChecksExpire(t *testing.T) {
	const warn = "session check could not be settled three times; treating the session as expired"
	f, sink := newUnsettledTest(t)
	f.p.FailAlways(http.MethodGet, "/api/data", http.StatusForbidden, "")
	f.p.FailAlways(http.MethodGet, "/sso/token-info", http.StatusForbidden, "")

	for i := 1; i <= 2; i++ {
		err := refusalRun(t, f)
		if CodeOf(err) != CodeUpstream {
			t.Fatalf("unsettled check %d gave code %q, want %q", i, CodeOf(err), CodeUpstream)
		}
		if err == nil || err.Error() != "upstream_failure: could not check the session" {
			t.Fatalf("unsettled check %d did not give the failed session check error", i)
		}
		if got := stateOf(f.s); got != StateConnected {
			t.Fatalf("after unsettled check %d the service is in state %q, want %q", i, got, StateConnected)
		}
		if _, lerr := f.st.LoadSession(runService); lerr != nil {
			t.Fatalf("after unsettled check %d the session row is missing", i)
		}
	}
	if recs := sink.withMessage(warn); len(recs) != 0 {
		t.Fatalf("the unsettled-expiry warning was logged after fewer than three checks")
	}

	err := refusalRun(t, f)
	if CodeOf(err) != CodeNotConnected {
		t.Fatalf("the third unsettled check gave code %q, want %q", CodeOf(err), CodeNotConnected)
	}
	if err == nil || err.Error() != "not_connected: session expired" {
		t.Fatalf("the third unsettled check did not give the expired-session error")
	}
	if got := livenessCount(f.p); got != 3 {
		t.Fatalf("the core checked the session %d time(s), want 3", got)
	}
	if got := stateOf(f.s); got != StateNotConnected {
		t.Fatalf("the third unsettled check left the service in state %q, want %q", got, StateNotConnected)
	}
	status, serr := f.c.Status(runService)
	if serr != nil {
		t.Fatalf("Status returned an error")
	}
	if status.Reason != "unsettled" {
		t.Fatalf("the third unsettled check left reason %q, want %q", status.Reason, "unsettled")
	}
	if _, lerr := f.st.LoadSession(runService); !errors.Is(lerr, store.ErrNotFound) {
		t.Fatalf("the third unsettled check left a session row in the store")
	}
	recs := sink.withMessage(warn)
	if len(recs) != 1 {
		t.Fatalf("the unsettled-expiry warning was logged %d time(s), want once", len(recs))
	}
	if recs[0].Level != slog.LevelWarn {
		t.Fatalf("the unsettled-expiry log level is %v, want WARN", recs[0].Level)
	}
	if got := stringAttr(t, recs[0], "service"); got != runService {
		t.Fatalf("the unsettled-expiry log service is %q, want %q", got, runService)
	}
	if len(recs[0].Attrs) != 1 {
		t.Fatalf("the unsettled-expiry log line has %d attribute(s), want 1", len(recs[0].Attrs))
	}
	if strings.Contains(sink.allText(), testPrincipalID) {
		t.Fatalf("the log repeats the test principal's id")
	}
}

// TestSettledCheckResetsCount checks that a session check that does give a
// verdict starts the count again: two unsettled, one alive and two unsettled
// leave the session connected, and only the next unsettled check ends it.
func TestSettledCheckResetsCount(t *testing.T) {
	f, _ := newUnsettledTest(t)
	f.p.FailAlways(http.MethodGet, "/api/data", http.StatusForbidden, "")

	unsettled := func(i int) {
		t.Helper()
		f.p.FailNext(http.MethodGet, "/sso/token-info", http.StatusForbidden, "")
		err := refusalRun(t, f)
		if CodeOf(err) != CodeUpstream {
			t.Fatalf("unsettled check %d gave code %q, want %q", i, CodeOf(err), CodeUpstream)
		}
		if got := stateOf(f.s); got != StateConnected {
			t.Fatalf("after unsettled check %d the service is in state %q, want %q", i, got, StateConnected)
		}
	}
	for i := 1; i <= 2; i++ {
		unsettled(i)
	}

	if err := refusalRun(t, f); CodeOf(err) != CodeResourceDenied {
		t.Fatalf("an alive session check gave code %q, want %q", CodeOf(err), CodeResourceDenied)
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("an alive session check left the service in state %q, want %q", got, StateConnected)
	}

	for i := 3; i <= 4; i++ {
		unsettled(i)
	}
	if _, err := f.st.LoadSession(runService); err != nil {
		t.Fatalf("the session row is missing before the third unsettled check of the new run")
	}

	f.p.FailNext(http.MethodGet, "/sso/token-info", http.StatusForbidden, "")
	err := refusalRun(t, f)
	if CodeOf(err) != CodeNotConnected {
		t.Fatalf("the third unsettled check of the new run gave code %q, want %q", CodeOf(err), CodeNotConnected)
	}
	if err == nil || err.Error() != "not_connected: session expired" {
		t.Fatalf("the third unsettled check of the new run did not give the expired-session error")
	}
	if got := livenessCount(f.p); got != 6 {
		t.Fatalf("the core checked the session %d time(s), want 6", got)
	}
	if got := stateOf(f.s); got != StateNotConnected {
		t.Fatalf("the third unsettled check of the new run left the service in state %q, want %q", got, StateNotConnected)
	}
}

// TestUnsettledWindow checks that the latest two unsettled checks count with
// the new one: checks at minutes 0, 5 and 11 leave the session connected
// because the oldest is more than ten minutes back, and the check at minute 12
// ends it because the checks at minutes 5, 11 and 12 all lie within seven
// minutes.
func TestUnsettledWindow(t *testing.T) {
	f, _ := newUnsettledTest(t)
	f.p.FailAlways(http.MethodGet, "/api/data", http.StatusForbidden, "")
	f.p.FailAlways(http.MethodGet, "/sso/token-info", http.StatusForbidden, "")

	for i, advance := range []time.Duration{0, 5 * time.Minute, 6 * time.Minute} {
		if advance > 0 {
			f.p.Clock.Advance(advance)
		}
		err := refusalRun(t, f)
		if CodeOf(err) != CodeUpstream {
			t.Fatalf("spread unsettled check %d gave code %q, want %q", i+1, CodeOf(err), CodeUpstream)
		}
		if got := stateOf(f.s); got != StateConnected {
			t.Fatalf("after spread unsettled check %d the service is in state %q, want %q", i+1, got, StateConnected)
		}
	}
	if _, err := f.st.LoadSession(runService); err != nil {
		t.Fatalf("three unsettled checks spread over more than ten minutes lost the session row")
	}

	f.p.Clock.Advance(time.Minute)
	err := refusalRun(t, f)
	if CodeOf(err) != CodeNotConnected {
		t.Fatalf("the fourth check, within ten minutes of the previous two, gave code %q, want %q", CodeOf(err), CodeNotConnected)
	}
	if err == nil || err.Error() != "not_connected: session expired" {
		t.Fatalf("the fourth check, within ten minutes of the previous two, did not give the expired-session error")
	}
	if got := livenessCount(f.p); got != 4 {
		t.Fatalf("the core checked the session %d time(s), want 4", got)
	}
	if got := stateOf(f.s); got != StateNotConnected {
		t.Fatalf("the fourth check left the service in state %q, want %q", got, StateNotConnected)
	}
}

// TestBlockDoesNotCountAsUnsettled checks that a Cloudflare block on the
// session check is not an unsettled check: three blocked checks leave the
// session connected, its row in the store, and log no unsettled warning.
func TestBlockDoesNotCountAsUnsettled(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	sink := &logSink{}
	base := p.Transport()
	var checks atomic.Int32
	tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() == "portal.test" && r.URL.Path == "/sso/token-info" {
			checks.Add(1)
			return runtimeReply(http.StatusForbidden, "text/html; charset=utf-8",
				[]byte(blockChallengePage), nil), nil
		}
		return base.RoundTrip(r)
	})
	opts := testCoreOptions(st, p, newTestService(p))
	opts.Transport = tr
	opts.Logger = slog.New(sink)
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	connectSession(t, c, p)
	p.ResetRequests()
	f := &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: p.Clock.Now()}
	f.p.FailAlways(http.MethodGet, "/api/data", http.StatusForbidden, "")

	for i := 1; i <= 3; i++ {
		err := refusalRun(t, f)
		if CodeOf(err) != CodeBlocked {
			t.Fatalf("blocked check %d gave code %q, want %q", i, CodeOf(err), CodeBlocked)
		}
		if err == nil || err.Error() != wantBlockedErrText {
			t.Fatalf("blocked check %d did not give the fixed blocked error", i)
		}
		if got := stateOf(f.s); got != StateConnected {
			t.Fatalf("after blocked check %d the service is in state %q, want %q", i, got, StateConnected)
		}
		if _, lerr := f.st.LoadSession(runService); lerr != nil {
			t.Fatalf("after blocked check %d the session row is missing", i)
		}
	}
	if got := checks.Load(); got != 3 {
		t.Fatalf("the core checked the session %d time(s), want 3", got)
	}
	if recs := sink.withMessage("session check could not be settled three times; treating the session as expired"); len(recs) != 0 {
		t.Fatalf("blocked checks logged the unsettled-expiry warning %d time(s), want none", len(recs))
	}
}

// TestRecoveryResetsUnsettledCount checks that a recovery that accepts a live
// verdict starts the unsettled run over: two unsettled checks, a successful
// recovery and one more unsettled check leave the session connected.
func TestRecoveryResetsUnsettledCount(t *testing.T) {
	f, _ := newUnsettledTest(t)
	f.p.FailAlways(http.MethodGet, "/api/data", http.StatusForbidden, "")
	f.p.FailAlways(http.MethodGet, "/sso/token-info", http.StatusForbidden, "")

	for i := 1; i <= 2; i++ {
		err := refusalRun(t, f)
		if CodeOf(err) != CodeUpstream {
			t.Fatalf("unsettled check %d gave code %q, want %q", i, CodeOf(err), CodeUpstream)
		}
		if got := stateOf(f.s); got != StateConnected {
			t.Fatalf("after unsettled check %d the service is in state %q, want %q", i, got, StateConnected)
		}
	}

	// The portal's session check recovers the session: an alive verdict.
	f.p.ClearFailures()
	f.p.FailAlways(http.MethodGet, "/api/data", http.StatusForbidden, "")
	f.s.mu.Lock()
	gen := f.s.gen
	f.s.mu.Unlock()
	f.c.timeJump(f.s, gen)
	f.s.signal()
	fakeportal.Eventually(t, func() bool { return stateOf(f.s) == StateConnected })
	if got := livenessCount(f.p); got != 3 {
		t.Fatalf("the recovery asked the session check %d time(s) in total, want 3", got)
	}

	// One unsettled check after the recovery must not end the session.
	f.p.FailAlways(http.MethodGet, "/sso/token-info", http.StatusForbidden, "")
	err := refusalRun(t, f)
	if CodeOf(err) != CodeUpstream {
		t.Fatalf("the check after recovery gave code %q, want %q", CodeOf(err), CodeUpstream)
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("one unsettled check after recovery left the service in state %q, want %q", got, StateConnected)
	}
	if _, lerr := f.st.LoadSession(runService); lerr != nil {
		t.Fatalf("one unsettled check after recovery lost the session row")
	}
	if got := livenessCount(f.p); got != 4 {
		t.Fatalf("the core checked the session %d time(s), want 4", got)
	}
}

// zeroExpiryService is the test service whose session check reports a live
// session without any expiry time.
type zeroExpiryService struct {
	*testService
}

func (s *zeroExpiryService) Liveness(context.Context, Client) (time.Time, error) {
	return time.Time{}, nil
}

// probePolicyWithEstimate builds a Probe policy for the test service with the
// given estimate and no binding cap.
func probePolicyWithEstimate(t *testing.T, def Service, estimate time.Duration) Policy {
	t.Helper()
	binding, ok := testGovssoBinding(def, true)
	if !ok {
		t.Fatalf("the test service has no GovSSO login binding")
	}
	binding.MaxAge = 0
	return Policy{
		Login:   LoginPlan{Bindings: []authn.Binding{binding}},
		Session: SessionPolicy{Mode: Probe, Every: 9 * time.Minute, Estimate: estimate},
	}
}

// waitCallClock records every After duration the core asks for, so a test can
// synchronize on the worker's actual connected wait rather than on any timer.
type waitCallClock struct {
	inner *fakeportal.FakeClock
	mu    sync.Mutex
	durs  []time.Duration
}

func (c *waitCallClock) Now() time.Time { return c.inner.Now() }

func (c *waitCallClock) After(d time.Duration) <-chan time.Time {
	ch := c.inner.After(d)
	c.mu.Lock()
	c.durs = append(c.durs, d)
	c.mu.Unlock()
	return ch
}

func (c *waitCallClock) hasLongWait() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, d := range c.durs {
		if d > time.Hour {
			return true
		}
	}
	return false
}

// TestLivenessCannotRevivePastCap checks that a clock jump past the binding
// cap cannot be repaired by a live session check that reports a later expiry:
// the session is dropped at the cap.
func TestLivenessCannotRevivePastCap(t *testing.T) {
	p := fakeportal.New(t)
	p.SetTTL(48 * time.Hour)
	p.AddPerson(testPrincipalID, runPrincipalName)
	st := testStore(t)
	def := newTestService(p)
	policy := renewPolicyWithMaxAge(t, def, 12*time.Hour)
	clock := &waitCallClock{inner: p.Clock}
	opts := testCoreOptions(st, p, def)
	opts.Policies = map[string]Policy{def.Name(): policy}
	opts.Clock = clock
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	completeLogin(t, c, p, testPrincipalID)
	p.ResetRequests()
	fakeportal.Eventually(t, clock.hasLongWait)

	p.Clock.Advance(13 * time.Hour)
	fakeportal.Eventually(t, func() bool { return stateOf(testSvc(t, c)) == StateNotConnected })
	status := recoveryStatus(t, c)
	if status.Reason != "expired" {
		t.Fatalf("a session past its cap has reason %q, want %q", status.Reason, "expired")
	}
	if !status.ExpiresAt.IsZero() {
		t.Fatal("a session past its cap still reports an expiry")
	}
	if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("a session past its cap left a stored row")
	}
	if got := countRequests(p, http.MethodGet, "/sso/token-info"); got < 1 {
		t.Fatalf("the past-cap recovery made %d liveness checks, want at least 1", got)
	}
}

// TestEstimateUsesClock checks that a zero portal expiry is replaced by the
// configured estimate measured from the injected clock, and that a zero expiry
// without a configured estimate is refused without moving the old bound.
func TestEstimateUsesClock(t *testing.T) {
	t.Run("estimate from the injected clock", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		def := &zeroExpiryService{testService: newTestService(p)}
		policy := probePolicyWithEstimate(t, def, 14*time.Minute)
		c := newCoreWithPolicy(t, st, p, def, policy)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service: %v", err)
		}
		start := connectForRefresh(t, c, p)
		p.Clock.Advance(7 * time.Minute)
		p.FailAlways(http.MethodGet, "/api/data", http.StatusForbidden, "")
		if _, _, err := c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) { return readDataOrDenied(ctx, op) }); CodeOf(err) != CodeResourceDenied {
			t.Fatalf("a refused resource gave code %q, want %q", CodeOf(err), CodeResourceDenied)
		}
		now := p.Clock.Now()
		want := now.Add(14 * time.Minute)
		status := recoveryStatus(t, c)
		if !status.ExpiresAt.Equal(want) {
			t.Fatalf("estimated expiry is %v after now, want %v", status.ExpiresAt.Sub(now), 14*time.Minute)
		}
		if status.ExpiryBasis != "estimated" {
			t.Fatalf("estimated expiry basis = %q, want %q", status.ExpiryBasis, "estimated")
		}
		if got := status.ExpiresAt.Sub(start); got != 21*time.Minute {
			t.Fatalf("estimated expiry is %v after the login, want %v", got, 21*time.Minute)
		}
		row, err := st.LoadSession(runService)
		if err != nil {
			t.Fatalf("LoadSession returned an error: %v", err)
		}
		if row.ExpiresAt != want.Unix() {
			t.Fatalf("stored expiry is not the estimated expiry")
		}
	})

	t.Run("missing time without estimate is refused", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		def := &zeroExpiryService{testService: newTestService(p)}
		policy := probePolicyWithEstimate(t, def, 0)
		c := newCoreWithPolicy(t, st, p, def, policy)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service: %v", err)
		}
		start := connectForRefresh(t, c, p)
		p.Clock.Advance(7 * time.Minute)
		p.FailAlways(http.MethodGet, "/api/data", http.StatusForbidden, "")
		_, _, err := c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) { return readDataOrDenied(ctx, op) })
		if err == nil || err.Error() != "upstream_failure: session has no expiry" {
			t.Fatalf("missing time without estimate gave %v, want the fixed upstream refusal", err)
		}
		status := recoveryStatus(t, c)
		if !status.ExpiresAt.Equal(start.Add(15 * time.Minute)) {
			t.Fatal("a refused missing expiry moved the old bound")
		}
		if status.ExpiryBasis != "reported" {
			t.Fatalf("refused missing expiry changed the basis to %q, want %q", status.ExpiryBasis, "reported")
		}
	})
}

// TestAutoOnlyAfterExpiry checks that automatic card reconnect is enabled only
// by an authoritative expiry or a proven cap, and never by estimate exhaustion
// or a transient portal failure.
func TestAutoOnlyAfterExpiry(t *testing.T) {
	newAutoCore := func(t *testing.T, tweak func(*Options)) (*Core, *fakeportal.Portal, *store.Store, *testCardSigner) {
		t.Helper()
		p, signer := cardPortal(t)
		c, st := newCardCore(t, p, func(o *Options) {
			o.Card = signer
			o.CardServices = []string{runService}
			if tweak != nil {
				tweak(o)
			}
		})
		enableCardService(t, c)
		enrollCardOwner(t, c, p, st)
		return c, p, st, signer
	}

	t.Run("confirmed expiry becomes eligible and reconnects", func(t *testing.T) {
		c, _, st, signer := newAutoCore(t, nil)
		status, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if status.CardEligible || status.CardStop != "" {
			t.Fatalf("a fresh enrolled service reports card eligible=%v stop=%q, want false and empty",
				status.CardEligible, status.CardStop)
		}
		expireForTest(t, c, testSvc(t, c), expiryCauseConfirmed)
		expectCardState(t, "after the confirmed expiry", cardStateOf(t, st, runService),
			registryOwnerCode, "eligible", "")
		if _, ok := storedRow(t, st); ok {
			t.Fatal("the confirmed expiry left a session row")
		}
		status, err = c.Status(runService)
		if err != nil {
			t.Fatalf("Status after expiry returned an error: %v", err)
		}
		if status.State != StateNotConnected || status.Reason != "expired" {
			t.Fatalf("the expired service is in state %q reason %q, want %q and %q",
				status.State, status.Reason, StateNotConnected, "expired")
		}
		if !status.CardEligible || status.CardStop != "" {
			t.Fatalf("the expired service reports card eligible=%v stop=%q, want true and empty",
				status.CardEligible, status.CardStop)
		}

		id, err := c.BeginLogin(runService, LoginOptions{Source: AutomaticCard})
		if err != nil || id == "" {
			t.Fatalf("eligible automatic card login was not admitted: err=%v empty=%v", err, id == "")
		}
		fakeportal.Eventually(t, func() bool { return loginIsOver(loginOf(c).State) })
		view := loginOf(c)
		if view.State != loginStateDone || view.Source != AutomaticCard || view.Error != "" {
			t.Fatalf("automatic card login ended in state %q source %v error %q, want done automatic without error",
				view.State, view.Source, view.Error)
		}
		status, err = c.Status(runService)
		if err != nil {
			t.Fatalf("Status after reconnect returned an error: %v", err)
		}
		if status.State != StateConnected || status.Principal == nil || status.Principal.ID != registryOwnerCode {
			t.Fatal("the automatic reconnect did not connect the enrolled owner")
		}
		if signer.count() != 1 {
			t.Fatalf("the automatic reconnect called the signer %d time(s), want 1", signer.count())
		}
		expectCardState(t, "after the automatic reconnect", cardStateOf(t, st, runService),
			registryOwnerCode, "enrolled", "")
	})

	t.Run("proven hard cap becomes eligible", func(t *testing.T) {
		c, p, st, _ := newAutoCore(t, func(o *Options) {
			policy := o.Policies[runService]
			policy.Session.MaxAge = 10 * time.Minute
			o.Policies[runService] = policy
		})
		status, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if status.ExpiryBasis != "capped" {
			t.Fatalf("the capped session reports basis %q, want %q", status.ExpiryBasis, "capped")
		}
		p.ResetRequests()
		p.Clock.Advance(11 * time.Minute)
		testSvc(t, c).signal()
		fakeportal.Eventually(t, func() bool { return stateOf(testSvc(t, c)) == StateNotConnected })
		status, err = c.Status(runService)
		if err != nil {
			t.Fatalf("Status after the cap returned an error: %v", err)
		}
		if status.Reason != "expired" {
			t.Fatalf("the capped expiry left reason %q, want %q", status.Reason, "expired")
		}
		expectCardState(t, "after the proven cap", cardStateOf(t, st, runService),
			registryOwnerCode, "eligible", "")
		if n := countRequests(p, http.MethodGet, "/sso/token-info") +
			countRequests(p, http.MethodGet, "/sso/refresh"); n != 0 {
			t.Fatalf("a capped expiry sent %d maintenance requests, want none", n)
		}
	})

	t.Run("estimate exhaustion stays enrolled", func(t *testing.T) {
		c, p, st, signer := newAutoCore(t, nil)
		expireForTest(t, c, testSvc(t, c), expiryCauseEstimate)
		expectCardState(t, "after estimate exhaustion", cardStateOf(t, st, runService),
			registryOwnerCode, "enrolled", "")
		if _, ok := storedRow(t, st); ok {
			t.Fatal("estimate exhaustion left a session row")
		}
		status, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if status.CardEligible {
			t.Fatal("estimate exhaustion made card reconnect eligible")
		}
		p.ResetRequests()
		before := signer.count()
		if id, err := c.BeginLogin(runService, LoginOptions{Source: AutomaticCard}); err == nil || id != "" {
			t.Fatal("automatic card login was admitted after estimate exhaustion")
		}
		if signer.count() != before || len(p.Requests()) != 0 {
			t.Fatal("estimate exhaustion started card or portal work")
		}
	})

	t.Run("transient 500 stays enrolled and connected", func(t *testing.T) {
		c, p, st, _ := newAutoCore(t, nil)
		s := testSvc(t, c)
		s.mu.Lock()
		sess := s.sess
		gen := s.gen
		s.mu.Unlock()
		if sess == nil {
			t.Fatal("the connected service has no session")
		}
		p.FailNext(http.MethodGet, "/sso/token-info", http.StatusInternalServerError, "")
		expired, err := c.confirmExpiry(context.Background(), s, sess, gen)
		if expired {
			t.Fatal("a transient 500 confirmed the session expired")
		}
		if err == nil || CodeOf(err) != CodeUpstream {
			t.Fatalf("a transient 500 gave error %v code %q, want %q", err, CodeOf(err), CodeUpstream)
		}
		expectCardState(t, "after the transient 500", cardStateOf(t, st, runService),
			registryOwnerCode, "enrolled", "")
		if stateOf(s) != StateConnected {
			t.Fatalf("a transient 500 left the service in state %q, want %q", stateOf(s), StateConnected)
		}
		if _, ok := storedRow(t, st); !ok {
			t.Fatal("a transient 500 removed the stored session")
		}
		status, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if status.CardEligible {
			t.Fatal("a transient 500 made card reconnect eligible")
		}
	})

	t.Run("proven hard cap survives restart with estimate policy", func(t *testing.T) {
		p, signer := cardPortal(t)
		tweak := func(o *Options) {
			policy := o.Policies[runService]
			policy.Session = SessionPolicy{
				Mode: Probe, Every: time.Minute, Estimate: 14 * time.Minute, MaxAge: 10 * time.Minute,
			}
			o.Policies[runService] = policy
		}
		c, st := newCardCore(t, p, func(o *Options) {
			o.Card = signer
			o.CardServices = []string{runService}
			tweak(o)
		})
		enableCardService(t, c)
		enrollCardOwner(t, c, p, st)
		status, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if status.ExpiryBasis != "capped" {
			t.Fatalf("the capped session reports basis %q, want %q", status.ExpiryBasis, "capped")
		}
		c.Close()
		p.Clock.Advance(11 * time.Minute)
		p.ResetRequests()

		restarted := newCardCoreWith(t, st, p, signer, tweak)
		status, err = restarted.Status(runService)
		if err != nil {
			t.Fatalf("Status after restart returned an error: %v", err)
		}
		if status.State != StateNotConnected || status.Reason != "expired" {
			t.Fatalf("the restarted capped session is in state %q reason %q, want %q and %q",
				status.State, status.Reason, StateNotConnected, "expired")
		}
		expectCardState(t, "after the capped restart", cardStateOf(t, st, runService),
			registryOwnerCode, "eligible", "")
		if n := len(p.Requests()); n != 0 {
			t.Fatalf("a proven capped restart sent %d requests, want none", n)
		}
	})

	t.Run("failed atomic eligibility keeps both changes unchanged", func(t *testing.T) {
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
			AuthAt:      now.Unix(),
			Binding:     "govsso",
			LoginPerson: true,
			EnrollCard:  true,
		})
		if err != nil {
			t.Fatalf("SaveLogin returned an error: %v", err)
		}
		expectCardState(t, "before the forced failure", cardStateOf(t, rs.Store, runService),
			registryOwnerCode, "enrolled", "")
		rs.rawSQL(t, `CREATE TRIGGER block_card_eligible BEFORE UPDATE OF card_state ON services
			WHEN NEW.card_state = 'eligible' BEGIN SELECT RAISE(ABORT, 'forced'); END`)
		c := newCardCoreWith(t, rs.Store, p, signer, nil)
		fakeportal.Eventually(t, func() bool { return stateOf(testSvc(t, c)) == StateConnected })

		expireForTest(t, c, testSvc(t, c), expiryCauseConfirmed)
		expectCardState(t, "after the forced eligibility failure", cardStateOf(t, rs.Store, runService),
			registryOwnerCode, "enrolled", "")
		if _, ok := storedRow(t, rs.Store); !ok {
			t.Fatal("a failed eligibility transition deleted the session row")
		}
	})

	t.Run("new session consumes stale eligibility", func(t *testing.T) {
		p := fakeportal.New(t)
		now := p.Clock.Now().Unix()
		st := testStore(t)
		if err := st.SetServiceEnabled(runService, true, nil); err != nil {
			t.Fatalf("SetServiceEnabled returned an error: %v", err)
		}
		owner := store.Principal{ID: registryOwnerCode, Name: registryOwnerName}
		seed := store.Session{
			Service:     runService,
			UserAgent:   DefaultUserAgent,
			Cookies:     []store.Cookie{},
			ExpiresAt:   now + 3600,
			RefreshedAt: now,
			CreatedAt:   now,
			LoginPerson: true,
			EnrollCard:  true,
		}
		if err := st.SaveLogin(owner, seed); err != nil {
			t.Fatalf("SaveLogin returned an error: %v", err)
		}
		personID, err := st.LoginPerson(runService, registryOwnerCode)
		if err != nil || personID <= 0 {
			t.Fatalf("LoginPerson returned %d (err %v), want a positive reference", personID, err)
		}

		if err := st.SetCardState(runService, store.CardState{
			Owner: registryOwnerCode, State: "eligible",
		}); err != nil {
			t.Fatalf("SetCardState eligible returned an error: %v", err)
		}
		nonEnrolling := seed
		nonEnrolling.EnrollCard = false
		nonEnrolling.ExpectedPersonID = personID
		if err := st.SaveLogin(owner, nonEnrolling); err != nil {
			t.Fatalf("non-enrolling SaveLogin returned an error: %v", err)
		}
		expectCardState(t, "after the non-enrolling owner session",
			cardStateOf(t, st, runService), registryOwnerCode, "enrolled", "")

		if err := st.SetCardState(runService, store.CardState{
			Owner: registryOwnerCode, State: "eligible",
		}); err != nil {
			t.Fatalf("SetCardState eligible returned an error: %v", err)
		}
		tok, err := st.CreateTokenWithAccess("card-consume-agent", HashAgentToken("tb_card_consume_agent"), store.Access{
			Grants: []store.Grant{{
				Service: runService, PrincipalID: registryOwnerCode, ActorID: registryOwnerCode,
			}},
			MayLogin: true,
		}, now, nil)
		if err != nil {
			t.Fatalf("CreateTokenWithAccess returned an error: %v", err)
		}
		agentSess := seed
		agentSess.EnrollCard = false
		agentSess.ExpectedPersonID = personID
		if err := st.SaveAgentLogin(owner, agentSess, tok.ID, 0); err != nil {
			t.Fatalf("SaveAgentLogin returned an error: %v", err)
		}
		expectCardState(t, "after the agent session",
			cardStateOf(t, st, runService), registryOwnerCode, "enrolled", "")
	})
}

package tara

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// wantPrincipal is the identity connectSession logs in and the one every
// operation in this file acts as.
var wantPrincipal = Actor{ID: testPrincipalID, Name: runPrincipalName, Kind: "person", Relation: "SELF"}

// execTest is one started core with a connected session on the fake portal.
type execTest struct {
	c   *Core
	p   *fakeportal.Portal
	st  *store.Store
	s   *svc
	now time.Time
}

// newExecTest builds a core whose one service is connected, as a completed
// login leaves it.
func newExecTest(t *testing.T) *execTest {
	t.Helper()
	c, p, st := newRunTest(t)
	connectSession(t, c, p)
	return &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: p.Clock.Now()}
}

// newGatedExecTest is newExecTest with a plugin the test can hold in the middle
// of an operation.
func newGatedExecTest(t *testing.T) (*execTest, *gatedService) {
	t.Helper()
	p := fakeportal.New(t)
	st := testStore(t)
	g := newGatedService(p)
	c := newTestCore(t, st, p, g)
	connectSession(t, c, p)
	return &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: p.Clock.Now()}, g
}

// hookTrace records, in order, which hooks of one operation ran and what they
// were given. The worker calls the hooks, the test reads them, so every field
// is guarded.
type hookTrace struct {
	mu sync.Mutex

	order        []string
	rejected     []error
	principals   []Actor
	finishCount  int
	finishWho    Actor
	finishValue  any
	finishErr    error
	authorizeErr error
	replace      func(subject Actor, result any, err error) (any, error)
}

func (h *hookTrace) hooks() RunHooks {
	return RunHooks{
		Reject: func(err error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.order = append(h.order, "reject")
			h.rejected = append(h.rejected, err)
		},
		Authorize: func(principal Actor) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.order = append(h.order, "authorize")
			h.principals = append(h.principals, principal)
			return h.authorizeErr
		},
		Finish: func(subject Actor, result any, err error) (any, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.order = append(h.order, "finish")
			h.finishCount++
			h.finishWho, h.finishValue, h.finishErr = subject, result, err
			if h.replace != nil {
				return h.replace(subject, result, err)
			}
			return result, err
		},
	}
}

// note records an event that is not a hook, such as the handler itself.
func (h *hookTrace) note(event string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.order = append(h.order, event)
}

func (h *hookTrace) events() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.order...)
}

func (h *hookTrace) rejects() []error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]error(nil), h.rejected...)
}

func (h *hookTrace) finishes() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.finishCount
}

// answered returns what Finish was given.
func (h *hookTrace) answered() (subject Actor, result any, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.finishWho, h.finishValue, h.finishErr
}

func (h *hookTrace) authorized() []Actor {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Actor(nil), h.principals...)
}

// gatedService is the test plugin with a seam the tests use to act while the
// core is in the middle of an operation: every Name call it receives while the
// gate is closed waits until the test releases it. The seam is a plugin method,
// so the core itself needs no hook.
type gatedService struct {
	*testService
	open    atomic.Bool   // true: no call waits any more
	arrived chan struct{} // one value per Name call that is waiting
	allow   chan struct{} // one value per Name call the test lets go
}

// newGatedService returns the plugin with its gate open: only closeGate closes
// it, so that building and connecting the core is never held up.
func newGatedService(p *fakeportal.Portal) *gatedService {
	g := &gatedService{
		testService: newTestService(p),
		arrived:     make(chan struct{}, 8),
		allow:       make(chan struct{}, 8),
	}
	g.open.Store(true)
	return g
}

func (s *gatedService) Name() string {
	if !s.open.Load() {
		s.arrived <- struct{}{}
		<-s.allow
	}
	return s.testService.Name()
}

// closeGate makes every Name call wait, and opens the gate when the test ends,
// so that a failing test cannot leave the worker blocked.
func (s *gatedService) closeGate(t *testing.T) {
	t.Helper()
	s.open.Store(false)
	t.Cleanup(func() {
		s.open.Store(true)
		close(s.allow) // lets a call that is still waiting go
	})
}

// openGate lets every later Name call go without waiting.
func (s *gatedService) openGate() {
	s.open.Store(true)
	s.allow <- struct{}{} // lets the call that may be waiting go
}

// waitCall waits until a Name call is waiting at the gate.
func (s *gatedService) waitCall(t *testing.T) {
	t.Helper()
	select {
	case <-s.arrived:
	case <-time.After(2 * time.Second):
		t.Fatalf("the core did not reach the plugin within 2 s")
	}
}

// release lets one waiting Name call go.
func (s *gatedService) release() { s.allow <- struct{}{} }

// execDataRequest is one allowed agent-mode request for the fake's data route,
// sent on behalf of id.
func execDataRequest(id string) Request {
	return Request{Endpoint: "data", Header: http.Header{"x-upp-personal-code": []string{id}}}
}

// dataRequests returns the data requests the portal recorded, in order.
func dataRequests(p *fakeportal.Portal) []fakeportal.Recorded {
	var data []fakeportal.Recorded
	for _, rec := range p.Requests() {
		if rec.Method == "GET" && rec.Path == "/api/data" {
			data = append(data, rec)
		}
	}
	return data
}

func TestExecuteHappyPath(t *testing.T) {
	f := newExecTest(t)
	const body = `{"result":[{"kind":"visit"}],"subject":"P"}`
	f.p.SetData("/api/data", testPrincipalID, body)
	f.p.ResetRequests()

	// The fields of the operation are read here and asserted on the test
	// goroutine: a failure inside fn would end the worker before it delivers.
	var gotSubject, gotPrincipal Actor
	var gotNow time.Time
	var gotBody string
	var gotClient bool
	trace := &hookTrace{}
	result, subject, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
		func(ctx context.Context, op *Op) (any, error) {
			trace.note("fn")
			gotSubject, gotPrincipal, gotNow = op.Subject, op.Principal, op.Now
			gotClient = op.Client != nil
			if op.Client == nil {
				return nil, errors.New("the operation got no client")
			}
			resp, err := op.Client.Do(ctx, execDataRequest(op.Subject.ID))
			if err != nil {
				return nil, err
			}
			if resp.Status != http.StatusOK {
				return nil, Errf(CodeUpstream, "the data route answered %d", resp.Status)
			}
			gotBody = string(resp.Body)
			return "ok", nil
		})
	if err != nil {
		t.Fatalf("Run returned an error, want none")
	}
	if result != "ok" {
		t.Fatalf("Run did not return the handler's result")
	}
	if subject != wantPrincipal {
		t.Fatalf("Run returned a subject that is not the principal")
	}
	if !gotClient {
		t.Fatalf("the handler got no client")
	}
	if gotSubject != wantPrincipal {
		t.Fatalf("the operation's subject is not the principal")
	}
	if gotPrincipal != wantPrincipal {
		t.Fatalf("the operation's principal is not the logged-in one")
	}
	if !gotNow.Equal(f.now) {
		t.Fatalf("the operation's time is not the clock's")
	}
	if gotBody != body {
		t.Fatalf("the handler did not read the body the portal set")
	}
	// Only the data request is counted: a later task checks the identity before
	// the handler runs, and that request is not this test's business.
	data := dataRequests(f.p)
	if len(data) != 1 {
		t.Fatalf("the portal saw %d data requests, want the one the handler sent", len(data))
	}
	if data[0].Header.Get("x-upp-personal-code") != testPrincipalID {
		t.Fatalf("the data request did not carry the principal's personal code")
	}
	if order := trace.events(); !reflect.DeepEqual(order, []string{"authorize", "fn", "finish"}) {
		t.Fatalf("the operation ran as %v, want authorize, the handler, then finish", order)
	}
}

func TestAuthorizeErrorSkipsFnAndFinish(t *testing.T) {
	f := newExecTest(t)
	denied := errors.New("token revoked")
	trace := &hookTrace{authorizeErr: denied}

	var ran atomic.Bool
	result, subject, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
		func(context.Context, *Op) (any, error) {
			ran.Store(true)
			return "ok", nil
		})
	if !errors.Is(err, denied) {
		t.Fatalf("Run returned code %q, want the error Authorize gave", CodeOf(err))
	}
	if ran.Load() {
		t.Fatalf("the handler ran although Authorize refused the operation")
	}
	if result != nil {
		t.Fatalf("an operation Authorize refused returned a result")
	}
	if subject != (Actor{}) {
		t.Fatalf("an operation Authorize refused returned a subject")
	}
	if order := trace.events(); !reflect.DeepEqual(order, []string{"authorize"}) {
		t.Fatalf("the operation called %v, want Authorize only", order)
	}
	if got := trace.finishes(); got != 0 {
		t.Fatalf("Finish ran %d times, want never", got)
	}
	if got := len(trace.rejects()); got != 0 {
		t.Fatalf("Reject ran %d times, want never", got)
	}
}

func TestFinishCalledOnceOnSuccess(t *testing.T) {
	f := newExecTest(t)
	trace := &hookTrace{}

	result, subject, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
		func(context.Context, *Op) (any, error) { return "value", nil })
	if err != nil {
		t.Fatalf("Run returned an error, want none")
	}
	if result != "value" {
		t.Fatalf("Run did not return the handler's value")
	}
	if subject != wantPrincipal {
		t.Fatalf("Run returned a subject that is not the principal")
	}
	if got := trace.finishes(); got != 1 {
		t.Fatalf("Finish ran %d times, want once", got)
	}
	if order := trace.events(); !reflect.DeepEqual(order, []string{"authorize", "finish"}) {
		t.Fatalf("the operation called %v, want Authorize then Finish", order)
	}
	if got := len(trace.rejects()); got != 0 {
		t.Fatalf("Reject ran %d times, want never", got)
	}
	who, value, finishErr := trace.answered()
	if who != wantPrincipal {
		t.Fatalf("Finish got a subject that is not the principal")
	}
	if value != "value" || finishErr != nil {
		t.Fatalf("Finish did not get the handler's value with no error")
	}
}

func TestFinishCalledOnFnError(t *testing.T) {
	f := newExecTest(t)
	wantErr := Errf(CodeResourceDenied, "the portal refused this request")
	trace := &hookTrace{}

	result, subject, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
		func(context.Context, *Op) (any, error) { return "partial", wantErr })
	if code := CodeOf(err); code != CodeResourceDenied {
		t.Fatalf("Run returned code %q, want %q", code, CodeResourceDenied)
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("Run did not return the handler's own error unchanged")
	}
	if result != "partial" {
		t.Fatalf("Run did not return the handler's result")
	}
	if subject != wantPrincipal {
		t.Fatalf("Run returned a subject that is not the principal")
	}
	if got := trace.finishes(); got != 1 {
		t.Fatalf("Finish ran %d times, want once", got)
	}
	who, value, finishErr := trace.answered()
	if who != wantPrincipal {
		t.Fatalf("Finish got a subject that is not the principal")
	}
	if value != "partial" {
		t.Fatalf("Finish did not get the handler's result")
	}
	if !errors.Is(finishErr, wantErr) {
		t.Fatalf("Finish got code %q, want the handler's error", CodeOf(finishErr))
	}
}

func TestFinishCalledOnPanic(t *testing.T) {
	f := newExecTest(t)
	trace := &hookTrace{}

	result, subject, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
		func(context.Context, *Op) (any, error) { panic("secret handler detail") })
	if code := CodeOf(err); code != CodeUpstream {
		t.Fatalf("a panicking handler gave code %q, want %q", code, CodeUpstream)
	}
	if err == nil || err.Error() != "upstream_failure: internal error" {
		t.Fatalf("a panicking handler did not give our own internal error")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("the error carries the panic's own text")
	}
	if result != nil {
		t.Fatalf("a panicking handler returned a result")
	}
	if subject != wantPrincipal {
		t.Fatalf("a panicking handler returned a subject that is not the principal")
	}
	if got := trace.finishes(); got != 1 {
		t.Fatalf("Finish ran %d times after a panic, want once", got)
	}
	who, value, finishErr := trace.answered()
	if who != wantPrincipal {
		t.Fatalf("Finish got a subject that is not the principal")
	}
	if value != nil {
		t.Fatalf("Finish got a result after a panic, want nil")
	}
	if code := CodeOf(finishErr); code != CodeUpstream {
		t.Fatalf("Finish got code %q after a panic, want %q", code, CodeUpstream)
	}
}

func TestFinishCalledWhenCallerGaveUp(t *testing.T) {
	f := newExecTest(t)
	trace := &hookTrace{}
	started := make(chan struct{})
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errc := make(chan error, 1)
	go func() {
		_, _, err := f.c.Run(ctx, runService, "", trace.hooks(),
			func(context.Context, *Op) (any, error) {
				close(started)
				<-release
				return "late", nil
			})
		errc <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatalf("the operation did not start within 2 s")
	}

	cancel()
	if err := <-errc; CodeOf(err) != CodeTimeout {
		t.Fatalf("a caller that gave up while its operation ran got code %q, want %q", CodeOf(err), CodeTimeout)
	}
	if got := trace.finishes(); got != 0 {
		t.Fatalf("Finish ran %d times while the handler was still blocked, want 0", got)
	}

	close(release)
	// The next operation is answered only after the worker has finished the
	// one the caller gave up on, so Finish must have run by the time it ends.
	if _, _, err := f.c.Run(context.Background(), runService, "", RunHooks{}, nopFn); err != nil {
		t.Fatalf("the next operation returned an error, want none")
	}
	if got := trace.finishes(); got != 1 {
		t.Fatalf("Finish ran %d times for an abandoned operation, want once", got)
	}
	who, value, finishErr := trace.answered()
	if who != wantPrincipal {
		t.Fatalf("Finish got a subject that is not the principal")
	}
	if value != "late" || finishErr != nil {
		t.Fatalf("Finish did not get the handler's value with no error")
	}
	if got := len(trace.rejects()); got != 0 {
		t.Fatalf("Reject ran %d times for an operation the worker already had, want never", got)
	}
}

func TestFinishCanReplaceResult(t *testing.T) {
	f := newExecTest(t)
	trace := &hookTrace{replace: func(Actor, any, error) (any, error) {
		return "replaced", nil
	}}

	result, _, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
		func(context.Context, *Op) (any, error) { return "original", nil })
	if err != nil {
		t.Fatalf("Run returned an error, want none")
	}
	if result != "replaced" {
		t.Fatalf("Run did not return what Finish returned")
	}
	_, value, _ := trace.answered()
	if value != "original" {
		t.Fatalf("Finish did not get the handler's result")
	}
}

func TestClientClosedAfterHandler(t *testing.T) {
	f := newExecTest(t)
	f.p.SetData("/api/data", testPrincipalID, `{"result":[]}`)

	var kept Client
	_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
		func(ctx context.Context, op *Op) (any, error) {
			kept = op.Client
			resp, err := op.Client.Do(ctx, execDataRequest(op.Subject.ID))
			if err != nil {
				return nil, err
			}
			if resp.Status != http.StatusOK {
				return nil, Errf(CodeUpstream, "the data route answered %d", resp.Status)
			}
			return "ok", nil
		})
	if err != nil {
		t.Fatalf("Run returned an error, want none")
	}
	if kept == nil {
		t.Fatalf("the handler got no client")
	}
	_, err = kept.Do(context.Background(), execDataRequest(testPrincipalID))
	if err == nil || err.Error() != "bad_request: operation is over" {
		t.Fatalf("the client of an operation that is over gave code %q, want %q", CodeOf(err), CodeBadRequest)
	}
}

func TestBudgetTooSmall(t *testing.T) {
	f := newExecTest(t)
	// The refresh failure keeps this test's expectation when E3-T14 adds a
	// refresh attempt before the budget check. The session is left with less
	// than the reserve plus the smallest budget, without moving the clock: a
	// moved clock would let refresh and recovery act first.
	f.p.FailAlways("GET", "/sso/refresh", http.StatusBadGateway, "")
	f.p.FailAlways("GET", "/sso/token-info", http.StatusBadGateway, "")
	f.s.mu.Lock()
	f.s.sess.setExpiry(f.now.Add(RefreshReserve+MinOpBudget-time.Second), f.now)
	f.s.mu.Unlock()

	trace := &hookTrace{}
	var ran atomic.Bool
	result, subject, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
		func(context.Context, *Op) (any, error) {
			ran.Store(true)
			return "ok", nil
		})
	if code := CodeOf(err); code != CodeTimeout {
		t.Fatalf("an operation without budget gave code %q, want %q", code, CodeTimeout)
	}
	if err == nil || err.Error() != "timeout: session about to expire" {
		t.Fatalf("an operation without budget did not give the timeout it should")
	}
	if ran.Load() {
		t.Fatalf("an operation without budget ran its handler anyway")
	}
	if result != nil {
		t.Fatalf("an operation without budget returned a result")
	}
	if subject != (Actor{}) {
		t.Fatalf("an operation without budget returned a subject")
	}
	if order := trace.events(); !reflect.DeepEqual(order, []string{"reject"}) {
		t.Fatalf("an operation without budget called %v, want Reject only", order)
	}
	rejected := trace.rejects()
	if len(rejected) != 1 {
		t.Fatalf("Reject ran %d times, want once", len(rejected))
	}
	if rejected[0] == nil || rejected[0].Error() != "timeout: session about to expire" {
		t.Fatalf("Reject did not get the budget's timeout")
	}
}

func TestOpContextNotCallers(t *testing.T) {
	f := newExecTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// The handler cancels the caller's context and then waits until Run has
	// stopped waiting, so that the check below happens after the caller gave up.
	runReturned := make(chan struct{})
	checked := make(chan struct{})
	errc := make(chan error, 1)
	var callerCancelled, opStillLive bool
	go func() {
		_, _, err := f.c.Run(ctx, runService, "", RunHooks{},
			func(opCtx context.Context, op *Op) (any, error) {
				defer close(checked)
				cancel()
				<-runReturned
				callerCancelled = ctx.Err() != nil
				opStillLive = opCtx.Err() == nil
				return "ok", nil
			})
		errc <- err
		close(runReturned)
	}()

	if err := <-errc; CodeOf(err) != CodeTimeout {
		t.Fatalf("a caller that gave up while its operation ran got code %q, want %q", CodeOf(err), CodeTimeout)
	}
	<-checked
	if !callerCancelled {
		t.Fatalf("the caller's context was not cancelled, so the test proves nothing")
	}
	if !opStillLive {
		t.Fatalf("the operation's context ended with the caller's, want one of its own")
	}
}

func TestUnknownErrorIsSanitised(t *testing.T) {
	f := newExecTest(t)
	trace := &hookTrace{}

	_, _, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
		func(context.Context, *Op) (any, error) { return nil, errors.New("secret body text") })
	if code := CodeOf(err); code != CodeUpstream {
		t.Fatalf("an unknown error gave code %q, want %q", code, CodeUpstream)
	}
	if err == nil || err.Error() != "upstream_failure: upstream failure" {
		t.Fatalf("an unknown error did not become our own upstream error")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("the error carries the handler's own text")
	}
	if got := trace.finishes(); got != 1 {
		t.Fatalf("Finish ran %d times, want once", got)
	}
	_, value, finishErr := trace.answered()
	if value != nil {
		t.Fatalf("Finish got a result, want nil")
	}
	if finishErr == nil || finishErr.Error() != "upstream_failure: upstream failure" {
		t.Fatalf("Finish did not get our own upstream error")
	}
}

// TestWrappedErrorTextIsNotKept checks that a wrapped error cannot carry its
// wrapper's text to an agent or a hook: the contract's own error is what comes
// out, and a broken connection still matches ErrTransport. The two expiry
// sentinels are checked directly in TestShapeErrorKeepsSentinels: an operation
// that meets them is answered by the expiry rules of E3-T13, not by the
// original sentinel.
func TestWrappedErrorTextIsNotKept(t *testing.T) {
	const secret = "secret wrapper text"
	cases := []struct {
		name     string
		fnErr    error
		wantText string
		wantCode Code
		sentinel error // non-nil when errors.Is must still find it
	}{
		{
			name:     "our own error",
			fnErr:    fmt.Errorf("%s: %w", secret, Errf(CodeDenied, "the token may not do this")),
			wantText: "denied: the token may not do this",
			wantCode: CodeDenied,
		},
		{
			name:     "a broken connection",
			fnErr:    fmt.Errorf("%s: %w", secret, fmt.Errorf("%w: %w", Errf(CodeUpstream, "portal request failed"), ErrTransport)),
			wantText: "upstream_failure: portal request failed: transport",
			wantCode: CodeUpstream,
			sentinel: ErrTransport,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newExecTest(t)
			trace := &hookTrace{}
			_, _, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
				func(context.Context, *Op) (any, error) { return nil, tc.fnErr })
			if code := CodeOf(err); code != tc.wantCode {
				t.Fatalf("Run gave code %q, want %q", code, tc.wantCode)
			}
			if err == nil {
				t.Fatalf("Run returned no error, want %q", tc.wantText)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("Run returned an error that carries the wrapper's text")
			}
			if err.Error() != tc.wantText {
				t.Fatalf("Run returned an error of %d bytes, want the %d bytes of our own error",
					len(err.Error()), len(tc.wantText))
			}
			if tc.sentinel != nil && !errors.Is(err, tc.sentinel) {
				t.Fatalf("Run did not keep the sentinel the handler returned")
			}
			if got := trace.finishes(); got != 1 {
				t.Fatalf("Finish ran %d times, want once", got)
			}
			_, _, finishErr := trace.answered()
			if finishErr == nil || strings.Contains(finishErr.Error(), secret) {
				t.Fatalf("Finish got an error that carries the wrapper's text")
			}
			if tc.sentinel != nil && !errors.Is(finishErr, tc.sentinel) {
				t.Fatalf("Finish did not keep the sentinel the handler returned")
			}
		})
	}
}

// TestShapeErrorKeepsSentinels checks the two expiry sentinels where they are
// decided: shapeError must give back the sentinel itself, whatever text a
// wrapper around it carries. A later task turns them into their own codes
// before an agent sees them, which is why they are not driven through Run.
func TestShapeErrorKeepsSentinels(t *testing.T) {
	const secret = "secret wrapper text"
	cases := []struct {
		name     string
		sentinel error
		wantText string
	}{
		{"an expired session", ErrExpired, "session expired"},
		{"an unconfirmed session", ErrMaybeExpired, "unauthorized"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := shapeError(fmt.Errorf("%s: %w", secret, tc.sentinel))
			if got != tc.sentinel {
				t.Fatalf("shapeError did not give back the sentinel itself")
			}
			if got.Error() != tc.wantText {
				t.Fatalf("shapeError gave back an error of %d bytes, want the sentinel's %d",
					len(got.Error()), len(tc.wantText))
			}
			if strings.Contains(got.Error(), secret) {
				t.Fatalf("shapeError kept the wrapper's text")
			}
		})
	}
}

func TestCookiesPersistedAfterOperation(t *testing.T) {
	f := newExecTest(t)
	f.p.SetData("/api/data", testPrincipalID, `{"result":[]}`)
	f.p.SetCookieNext("GET", "/api/data", &http.Cookie{
		Name:   "flavour",
		Value:  "vanilla",
		Path:   "/",
		MaxAge: 3600,
	})

	_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
		func(ctx context.Context, op *Op) (any, error) {
			resp, err := op.Client.Do(ctx, execDataRequest(op.Subject.ID))
			if err != nil {
				return nil, err
			}
			if resp.Status != http.StatusOK {
				return nil, Errf(CodeUpstream, "the data route answered %d", resp.Status)
			}
			return "ok", nil
		})
	if err != nil {
		t.Fatalf("Run returned an error, want none")
	}

	stored, err := f.st.LoadSession(runService)
	if err != nil {
		t.Fatalf("the session is no longer stored")
	}
	if len(stored.Cookies) != 2 {
		t.Fatalf("the stored session holds %d cookies, want the session cookie and the one the operation set", len(stored.Cookies))
	}
	var sessionCookie, newCookie *store.Cookie
	for i := range stored.Cookies {
		switch stored.Cookies[i].Name {
		case "__Host-SESSION":
			sessionCookie = &stored.Cookies[i]
		case "flavour":
			newCookie = &stored.Cookies[i]
		}
	}
	if sessionCookie == nil {
		t.Fatalf("the stored session lost the portal's own cookie")
	}
	if newCookie == nil {
		t.Fatalf("the cookie the operation set was not stored")
	}
	if newCookie.Value != "vanilla" {
		t.Fatalf("the stored cookie does not hold the value the portal set")
	}
	if newCookie.Domain != "portal.test" || !newCookie.HostOnly || newCookie.Path != "/" {
		t.Fatalf("the stored cookie is not the host-only cookie for the portal's root path")
	}
}

func TestStorageFailureWithholdsResult(t *testing.T) {
	f := newExecTest(t)
	trace := &hookTrace{}

	result, _, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
		func(context.Context, *Op) (any, error) {
			if cerr := f.st.Close(); cerr != nil {
				return nil, cerr
			}
			return "must not escape", nil
		})
	if code := CodeOf(err); code != CodeStorage {
		t.Fatalf("an operation whose state cannot be saved gave code %q, want %q", code, CodeStorage)
	}
	if err == nil || err.Error() != "storage_failed: could not save state" {
		t.Fatalf("an operation whose state cannot be saved did not give the storage failure")
	}
	if result != nil {
		t.Fatalf("an operation whose state cannot be saved returned a result")
	}
	if got := trace.finishes(); got != 1 {
		t.Fatalf("Finish ran %d times, want once", got)
	}
	_, value, finishErr := trace.answered()
	if value != nil {
		t.Fatalf("Finish got a result, want nil")
	}
	if code := CodeOf(finishErr); code != CodeStorage {
		t.Fatalf("Finish got code %q, want %q", code, CodeStorage)
	}
}

func TestDirtyStateBlocksNextOperation(t *testing.T) {
	f := newExecTest(t)
	// An unsaved change blocks the next operation. The store stays healthy on
	// purpose: deleting the session row makes the write fail without touching
	// the health flag, so only persist can see that the change is not stored.
	if err := f.st.DeleteSession(runService); err != nil {
		t.Fatalf("deleting the stored session returned an error")
	}
	f.s.mu.Lock()
	f.s.cookiesDirty = true
	f.s.mu.Unlock()

	trace := &hookTrace{}
	var ran atomic.Bool
	result, subject, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
		func(context.Context, *Op) (any, error) {
			ran.Store(true)
			return "ok", nil
		})
	if code := CodeOf(err); code != CodeStorage {
		t.Fatalf("an operation on a service with an unsaved change gave code %q, want %q", code, CodeStorage)
	}
	if ran.Load() {
		t.Fatalf("an operation ran while a change could not be stored")
	}
	if result != nil {
		t.Fatalf("an operation ran while a change could not be stored, or it returned a result")
	}
	if subject != (Actor{}) {
		t.Fatalf("an operation with an unsaved change returned a subject")
	}
	if order := trace.events(); !reflect.DeepEqual(order, []string{"reject"}) {
		t.Fatalf("an operation with an unsaved change called %v, want Reject only", order)
	}
	if got := len(trace.rejects()); got != 1 {
		t.Fatalf("Reject ran %d times, want once", got)
	}
	if got := trace.finishes(); got != 0 {
		t.Fatalf("Finish ran %d times, want never", got)
	}

	f.s.mu.Lock()
	dirty, retryAt := f.s.cookiesDirty, f.s.persistRetryAt
	f.s.mu.Unlock()
	if !dirty {
		t.Fatalf("the unsaved cookie change was reported as stored")
	}
	if want := f.now.Add(RetryMin); !retryAt.Equal(want) {
		t.Fatalf("the retry of the failed write is at %v, want %v", retryAt, want)
	}
}

// TestDisableDuringPersistRejectsOperation drives the case the admission check
// cannot see: the service is disabled after the job was admitted and while the
// operation is being persisted, so execute has to look at the state again
// before it authorizes or runs anything.
func TestDisableDuringPersistRejectsOperation(t *testing.T) {
	f, g := newGatedExecTest(t)
	g.closeGate(t)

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

	// The first call is the one execute makes before it reads the state; the
	// second is the one persist makes, so Disable lands inside the persistence.
	g.waitCall(t)
	g.release()
	g.waitCall(t)
	if err := f.c.Disable(runService, "admin"); err != nil {
		t.Fatalf("Disable returned an error")
	}
	g.release()
	g.openGate()

	// "session changed" and not "service disabled" is what tells this case
	// apart from a job that was still waiting when the service was disabled.
	if err := <-errc; err == nil || err.Error() != "not_connected: session changed" {
		t.Fatalf("an operation whose service was disabled during persistence got code %q, want %q", CodeOf(err), CodeNotConnected)
	}
	if ran.Load() {
		t.Fatalf("the handler ran after the service was disabled during persistence")
	}
	if got := len(trace.authorized()); got != 0 {
		t.Fatalf("Authorize ran %d times after the service was disabled, want never", got)
	}
	if order := trace.events(); !reflect.DeepEqual(order, []string{"reject"}) {
		t.Fatalf("the operation called %v, want Reject only", order)
	}
}

// TestPersistDelayUsesFreshBudget checks that the budget is measured from a
// time read after the persistence, not from before it: a session that runs out
// while its state is being written must not start an operation.
func TestPersistDelayUsesFreshBudget(t *testing.T) {
	f, g := newGatedExecTest(t)
	// The refresh failure keeps this test's expectation when E3-T14 adds a
	// refresh attempt before the budget check.
	f.p.FailAlways("GET", "/sso/refresh", http.StatusBadGateway, "")
	f.p.FailAlways("GET", "/sso/token-info", http.StatusBadGateway, "")
	g.closeGate(t)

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

	g.waitCall(t)
	g.release()
	g.waitCall(t)
	f.p.Clock.Advance(time.Hour) // the session expires while persist is running
	g.release()
	g.openGate()

	if err := <-errc; CodeOf(err) != CodeTimeout {
		t.Fatalf("an operation whose session expired during persistence got code %q, want %q", CodeOf(err), CodeTimeout)
	}
	if ran.Load() {
		t.Fatalf("an operation ran although its session expired during persistence")
	}
	if order := trace.events(); !reflect.DeepEqual(order, []string{"reject"}) {
		t.Fatalf("the operation called %v, want Reject only", order)
	}
}

func TestActorOtherThanPrincipalRefused(t *testing.T) {
	f := newExecTest(t)
	f.p.AddPerson("A", "Jaan Maasikas")
	f.p.AddChild(testPrincipalID, "A")
	f.p.ResetRequests()

	trace := &hookTrace{}
	var ran atomic.Bool
	result, subject, err := f.c.Run(context.Background(), runService, "A", trace.hooks(),
		func(context.Context, *Op) (any, error) {
			ran.Store(true)
			return "ok", nil
		})
	if code := CodeOf(err); code != CodeActorRefused {
		t.Fatalf("an operation as another identity gave code %q, want %q", code, CodeActorRefused)
	}
	if err == nil || err.Error() != "actor_refused: unknown actor" {
		t.Fatalf("an operation as another identity did not give the actor refusal")
	}
	if ran.Load() {
		t.Fatalf("the handler ran for a refused identity")
	}
	if result != nil {
		t.Fatalf("a refused operation returned a result")
	}
	if subject != (Actor{}) {
		t.Fatalf("a refused operation returned a subject")
	}
	if got := len(f.p.Requests()); got != 0 {
		t.Fatalf("a refused identity caused %d portal requests, want none", got)
	}
	if got := trace.finishes(); got != 1 {
		t.Fatalf("Finish ran %d times, want once", got)
	}
	who, value, finishErr := trace.answered()
	if who != (Actor{}) {
		t.Fatalf("Finish got a subject for a refused identity, want none")
	}
	if value != nil {
		t.Fatalf("Finish got a result, want nil")
	}
	if code := CodeOf(finishErr); code != CodeActorRefused {
		t.Fatalf("Finish got code %q, want %q", code, CodeActorRefused)
	}
}

// authorityService is the test service with named write and restricted read
// endpoints, so that an operation client's authority can be observed.
type authorityService struct {
	*testService
}

func (s *authorityService) Endpoints() []Endpoint {
	endpoints := s.testService.Endpoints()
	return append(endpoints,
		Endpoint{Name: "write-a", Method: "PUT", Path: "/api/write-a", StateChanging: true, AgentWriteTool: "writer"},
		Endpoint{Name: "write-b", Method: "PUT", Path: "/api/write-b", StateChanging: true, AgentWriteTool: "other"},
		Endpoint{Name: "context", Method: "GET", Path: "/api/context", AgentReadable: true, OnlyTool: "writer"},
		Endpoint{Name: "restricted", Method: "GET", Path: "/api/restricted", AgentReadable: true, OnlyTool: "reader"},
	)
}

// TestNamedWriteOnly checks that the handler client is bound to the selected
// tool: a named write may use its own AgentWriteTool and declared context
// reads, but not another write, a restricted read, refresh or switch; a read
// tool cannot reach a write either.
func TestNamedWriteOnly(t *testing.T) {
	newAuthorityTest := func(t *testing.T) *execTest {
		t.Helper()
		f := newPluginExecTest(t, func(p *fakeportal.Portal) Service {
			return &authorityService{testService: newTestService(p)}
		})
		f.p.SetData("/api/data", testPrincipalID, `{"read":true}`)
		f.p.SetData("/api/context", testPrincipalID, `{"context":true}`)
		f.p.SetData("/api/restricted", testPrincipalID, `{"restricted":true}`)
		f.p.ResetRequests()
		return f
	}
	personalHeader := func() http.Header {
		return http.Header{"x-upp-personal-code": []string{testPrincipalID}}
	}
	expectDenied := func(ep string, err error) bool {
		return err != nil && err.Error() == "bad_request: endpoint not available to tools"
	}

	t.Run("named write reaches its own endpoint and declared context only", func(t *testing.T) {
		f := newAuthorityTest(t)
		result, subject, err := f.c.Run(context.Background(), runService, "",
			RunHooks{ToolName: "writer", Write: true},
			func(ctx context.Context, op *Op) (any, error) {
				resp, derr := op.Client.Do(ctx, Request{Endpoint: "write-a"})
				if derr != nil || resp == nil {
					return nil, Errf(CodeUpstream, "named write endpoint was refused")
				}
				resp, derr = op.Client.Do(ctx, Request{Endpoint: "context", Header: personalHeader()})
				if derr != nil || resp == nil || resp.Status != http.StatusOK {
					return nil, Errf(CodeUpstream, "declared context read failed")
				}
				for _, ep := range []string{"write-b", "refresh", "switch", "restricted"} {
					if _, derr := op.Client.Do(ctx, Request{Endpoint: ep}); !expectDenied(ep, derr) {
						return nil, Errf(CodeUpstream, "forbidden endpoint was not refused")
					}
				}
				return "ok", nil
			})
		if err != nil {
			t.Fatalf("named write operation failed: %v", err)
		}
		if result != "ok" {
			t.Fatalf("named write result = %v, want %q", result, "ok")
		}
		if subject != wantPrincipal {
			t.Fatalf("named write returned a different subject than the verified principal")
		}
		want := []string{
			"GET /api/auth/current-user",
			"PUT /api/write-a",
			"GET /api/context",
		}
		if got := requestLog(f.p); !reflect.DeepEqual(got, want) {
			t.Fatalf("named write sent %v, want %v", got, want)
		}
	})

	t.Run("read tool cannot write or use another tool's read", func(t *testing.T) {
		f := newAuthorityTest(t)
		result, _, err := f.c.Run(context.Background(), runService, "",
			RunHooks{ToolName: "reader"},
			func(ctx context.Context, op *Op) (any, error) {
				if resp, derr := op.Client.Do(ctx, Request{Endpoint: "data", Header: personalHeader()}); derr != nil || resp == nil || resp.Status != http.StatusOK {
					return nil, Errf(CodeUpstream, "declared read failed")
				}
				if resp, derr := op.Client.Do(ctx, Request{Endpoint: "restricted", Header: personalHeader()}); derr != nil || resp == nil || resp.Status != http.StatusOK {
					return nil, Errf(CodeUpstream, "OnlyTool read failed")
				}
				for _, ep := range []string{"write-a", "context", "refresh", "switch"} {
					if _, derr := op.Client.Do(ctx, Request{Endpoint: ep}); !expectDenied(ep, derr) {
						return nil, Errf(CodeUpstream, "forbidden endpoint was not refused")
					}
				}
				return "ok", nil
			})
		if err != nil {
			t.Fatalf("read operation failed: %v", err)
		}
		if result != "ok" {
			t.Fatalf("read result = %v, want %q", result, "ok")
		}
		want := []string{
			"GET /api/auth/current-user",
			"GET /api/data",
			"GET /api/restricted",
		}
		if got := requestLog(f.p); !reflect.DeepEqual(got, want) {
			t.Fatalf("read operation sent %v, want %v", got, want)
		}
	})
}

// writeBrokerService is the test service with named write endpoints, so that
// the broker's shared transport classification can be exercised on DELETE and
// PUT writes.
type writeBrokerService struct {
	*testService
}

func (s *writeBrokerService) Endpoints() []Endpoint {
	endpoints := s.testService.Endpoints()
	return append(endpoints,
		Endpoint{Name: "remove", Method: "DELETE", Path: "/api/remove/{id}", StateChanging: true, AgentWriteTool: "remover"},
		Endpoint{Name: "save", Method: "PUT", Path: "/api/save", StateChanging: true, AgentWriteTool: "writer"},
	)
}

// editResponseTransport lets a test change response headers after the fake
// portal answered, without adding a network listener.
type editResponseTransport struct {
	base http.RoundTripper
	edit func(*http.Request, *http.Response)
}

func (t editResponseTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(r)
	if err == nil && resp != nil && t.edit != nil {
		t.edit(r, resp)
	}
	return resp, err
}

// newWriteBrokerExecTest builds a connected core whose service declares the
// named DELETE and PUT writes, optionally editing responses and requiring the
// session cookie.
func newWriteBrokerExecTest(t *testing.T, edit func(*http.Request, *http.Response), requiredCookie bool) *execTest {
	t.Helper()
	p := fakeportal.New(t)
	st := testStore(t)
	def := &writeBrokerService{testService: newTestService(p)}
	opts := testCoreOptions(st, p, def)
	if edit != nil {
		opts.Transport = editResponseTransport{base: opts.Transport, edit: edit}
	}
	if policies := testLoginPoliciesFor(def); policies != nil {
		if requiredCookie {
			policy := policies[def.Name()]
			policy.Session = SessionPolicy{Mode: Passive}
			policy.Cookies = []CookieRule{{Name: "__Host-SESSION", Path: "/", Required: true}}
			policies[def.Name()] = policy
		}
		opts.Policies = policies
	}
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
	return &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: p.Clock.Now()}
}

func writeRequests(p *fakeportal.Portal, method, path string) int {
	n := 0
	for _, rec := range p.Requests() {
		if rec.Method == method && rec.Path == path {
			n++
		}
	}
	return n
}

// TestNamedDeleteThroughBroker covers an allowed bodyless DELETE and the
// refusals before dispatch: missing write authority and a body.
func TestNamedDeleteThroughBroker(t *testing.T) {
	t.Run("allowed", func(t *testing.T) {
		f := newWriteBrokerExecTest(t, nil, false)
		f.p.FailNext("DELETE", "/api/remove/42", http.StatusOK, `{"removed":true}`)
		var body string
		result, subject, err := f.c.Run(context.Background(), runService, "",
			RunHooks{ToolName: "remover", Write: true},
			func(ctx context.Context, op *Op) (any, error) {
				resp, err := op.Client.Do(ctx, Request{Endpoint: "remove", PathArgs: map[string]string{"id": "42"}})
				if err != nil {
					return nil, err
				}
				body = string(resp.Body)
				return resp.Status, nil
			})
		if err != nil {
			t.Fatalf("allowed DELETE returned an error: %v", err)
		}
		if result != http.StatusOK {
			t.Fatalf("allowed DELETE result = %v, want %d", result, http.StatusOK)
		}
		if body != `{"removed":true}` {
			t.Fatalf("allowed DELETE body = %q, want %q", body, `{"removed":true}`)
		}
		if subject != wantPrincipal {
			t.Fatalf("allowed DELETE returned a different subject")
		}
		if got := writeRequests(f.p, "DELETE", "/api/remove/42"); got != 1 {
			t.Fatalf("allowed DELETE was dispatched %d time(s), want 1", got)
		}
	})

	t.Run("without write permission", func(t *testing.T) {
		f := newWriteBrokerExecTest(t, nil, false)
		_, _, err := f.c.Run(context.Background(), runService, "",
			RunHooks{ToolName: "remover"},
			func(ctx context.Context, op *Op) (any, error) {
				resp, err := op.Client.Do(ctx, Request{Endpoint: "remove", PathArgs: map[string]string{"id": "42"}})
				if err != nil {
					return nil, err
				}
				return resp.Status, nil
			})
		if err == nil || err.Error() != "bad_request: endpoint not available to tools" {
			t.Fatalf("DELETE without write permission gave %v, want %q", err, "bad_request: endpoint not available to tools")
		}
		if got := writeRequests(f.p, "DELETE", "/api/remove/42"); got != 0 {
			t.Fatalf("a refused DELETE was dispatched %d time(s), want 0", got)
		}
	})

	t.Run("with a refused body", func(t *testing.T) {
		f := newWriteBrokerExecTest(t, nil, false)
		_, _, err := f.c.Run(context.Background(), runService, "",
			RunHooks{ToolName: "remover", Write: true},
			func(ctx context.Context, op *Op) (any, error) {
				resp, err := op.Client.Do(ctx, Request{
					Endpoint: "remove",
					PathArgs: map[string]string{"id": "42"},
					Body:     []byte(`{"body":true}`),
				})
				if err != nil {
					return nil, err
				}
				return resp.Status, nil
			})
		if err == nil || err.Error() != "bad_request: DELETE endpoint takes no body" {
			t.Fatalf("DELETE with a body gave %v, want %q", err, "bad_request: DELETE endpoint takes no body")
		}
		if got := writeRequests(f.p, "DELETE", "/api/remove/42"); got != 0 {
			t.Fatalf("a DELETE with a body was dispatched %d time(s), want 0", got)
		}
	})
}

// TestNamedWriteDeliveryUnknownThroughBroker checks that after a named write
// has left the process, a 5xx with a block marker, a block page, a timeout, a
// lost connection and a lost required cookie all become the fixed
// delivery_unknown error with exactly one dispatch. The session cleanup of a
// lost required cookie still runs.
func TestNamedWriteDeliveryUnknownThroughBroker(t *testing.T) {
	const want = "delivery_unknown: delivery unknown, check the conversation before sending again"
	invoke := func(ctx context.Context, op *Op) (any, error) {
		resp, err := op.Client.Do(ctx, Request{Endpoint: "remove", PathArgs: map[string]string{"id": "42"}})
		if err != nil {
			return nil, err
		}
		return resp.Status, nil
	}
	check := func(t *testing.T, f *execTest, err error) {
		t.Helper()
		if CodeOf(err) != CodeDeliveryUnknown {
			t.Fatalf("CodeOf(err) = %q, want %q", CodeOf(err), CodeDeliveryUnknown)
		}
		if err == nil || err.Error() != want {
			t.Fatalf("error = %v, want %q", err, want)
		}
		if got := writeRequests(f.p, "DELETE", "/api/remove/42"); got != 1 {
			t.Fatalf("the named write was dispatched %d time(s), want exactly 1", got)
		}
	}

	t.Run("5xx with a block marker", func(t *testing.T) {
		f := newWriteBrokerExecTest(t, func(r *http.Request, resp *http.Response) {
			if r.Method == "DELETE" && r.URL.Path == "/api/remove/42" {
				if resp.Header == nil {
					resp.Header = make(http.Header)
				}
				resp.Header.Set("Content-Type", "text/html")
				resp.Header.Set("Cf-Mitigated", "challenge")
			}
		}, false)
		f.p.FailNext("DELETE", "/api/remove/42", http.StatusServiceUnavailable, `<html>cf-error-details</html>`)
		_, _, err := f.c.Run(context.Background(), runService, "",
			RunHooks{ToolName: "remover", Write: true}, invoke)
		check(t, f, err)
	})

	t.Run("block page", func(t *testing.T) {
		f := newWriteBrokerExecTest(t, func(r *http.Request, resp *http.Response) {
			if r.Method == "DELETE" && r.URL.Path == "/api/remove/42" {
				if resp.Header == nil {
					resp.Header = make(http.Header)
				}
				resp.Header.Set("Content-Type", "text/html")
			}
		}, false)
		f.p.FailNext("DELETE", "/api/remove/42", http.StatusForbidden, `<html>cf-error-details</html>`)
		_, _, err := f.c.Run(context.Background(), runService, "",
			RunHooks{ToolName: "remover", Write: true}, invoke)
		check(t, f, err)
	})

	t.Run("timeout after dispatch", func(t *testing.T) {
		f := newWriteBrokerExecTest(t, nil, false)
		release := f.p.Hold("DELETE", "/api/remove/42")
		defer release()
		_, _, err := f.c.Run(context.Background(), runService, "",
			RunHooks{ToolName: "remover", Write: true},
			func(ctx context.Context, op *Op) (any, error) {
				short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
				defer cancel()
				return invoke(short, op)
			})
		check(t, f, err)
	})

	t.Run("lost connection", func(t *testing.T) {
		f := newWriteBrokerExecTest(t, nil, false)
		f.p.TransportErrorNext("DELETE", "/api/remove/42")
		_, _, err := f.c.Run(context.Background(), runService, "",
			RunHooks{ToolName: "remover", Write: true}, invoke)
		check(t, f, err)
	})

	t.Run("lost required cookie", func(t *testing.T) {
		f := newWriteBrokerExecTest(t, nil, true)
		f.p.FailNext("DELETE", "/api/remove/42", http.StatusOK, `{"removed":true}`)
		f.p.SetCookieNext("DELETE", "/api/remove/42", &http.Cookie{
			Name: "__Host-SESSION", Path: "/", Secure: true, MaxAge: -1,
		})
		_, _, err := f.c.Run(context.Background(), runService, "",
			RunHooks{ToolName: "remover", Write: true}, invoke)
		check(t, f, err)
		if _, err := f.st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("the stored session survived the required cookie deletion")
		}
	})

	t.Run("a PUT named write 5xx is also unknown", func(t *testing.T) {
		f := newWriteBrokerExecTest(t, nil, false)
		f.p.FailNext("PUT", "/api/save", http.StatusInternalServerError, `{"error":"boom"}`)
		_, _, err := f.c.Run(context.Background(), runService, "",
			RunHooks{ToolName: "writer", Write: true},
			func(ctx context.Context, op *Op) (any, error) {
				resp, err := op.Client.Do(ctx, Request{Endpoint: "save", Body: []byte(`{"value":true}`)})
				if err != nil {
					return nil, err
				}
				return resp.Status, nil
			})
		if CodeOf(err) != CodeDeliveryUnknown || err == nil || err.Error() != want {
			t.Fatalf("PUT named write 5xx gave %v, want %q", err, want)
		}
		if got := writeRequests(f.p, "PUT", "/api/save"); got != 1 {
			t.Fatalf("the PUT named write was dispatched %d time(s), want exactly 1", got)
		}
	})
}

// TestPortalWriteAdviceThroughBroker checks that the portal write advice is a
// registered safe message and keeps its text through the broker.
func TestPortalWriteAdviceThroughBroker(t *testing.T) {
	f := newWriteBrokerExecTest(t, nil, false)
	_, _, err := f.c.Run(context.Background(), runService, "",
		RunHooks{ToolName: "remover", Write: true},
		func(context.Context, *Op) (any, error) {
			return nil, Errf(CodeDeliveryUnknown, "%s", PortalUnknownMessage)
		})
	if CodeOf(err) != CodeDeliveryUnknown {
		t.Fatalf("CodeOf(err) = %q, want %q", CodeOf(err), CodeDeliveryUnknown)
	}
	want := "delivery_unknown: " + PortalUnknownMessage
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

// TestDeliveryUnknownIsFixed: an ambiguous write error reaches the caller and
// Finish as the fixed delivery_unknown error with our own message, never with a
// portal's or plugin's text — also when the caller stopped waiting while the
// write was running, so the audit outcome is fixed before the result is
// released.
func TestDeliveryUnknownIsFixed(t *testing.T) {
	const fixed = "delivery_unknown: delivery unknown, check the conversation before sending again"
	wantMessage := "delivery unknown, check the conversation before sending again"

	t.Run("plugin text is replaced", func(t *testing.T) {
		f := newExecTest(t)
		const marker = "PORTAL-TEXT-6c2b"
		_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{ToolName: "send_message", Write: true},
			func(context.Context, *Op) (any, error) {
				return nil, fmt.Errorf("wrapped: %w", Errf(CodeDeliveryUnknown, "the portal said %s", marker))
			})
		if err == nil {
			t.Fatalf("Run returned no error for an ambiguous write, want delivery_unknown")
		}
		if got := CodeOf(err); got != CodeDeliveryUnknown {
			t.Errorf("CodeOf(err) = %q, want %q", got, CodeDeliveryUnknown)
		}
		if err.Error() != fixed {
			t.Errorf("the ambiguous write error did not use the fixed message")
		}
		if strings.Contains(err.Error(), marker) {
			t.Errorf("the ambiguous write error carries the plugin's text")
		}
		var own *Error
		if !errors.As(err, &own) || own.Msg != wantMessage {
			t.Errorf("the ambiguous write error does not carry the fixed message")
		}
	})

	t.Run("Finish sees the fixed error after the caller gave up", func(t *testing.T) {
		f := newExecTest(t)
		trace := &hookTrace{}
		started := make(chan struct{})
		release := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		errc := make(chan error, 1)
		go func() {
			_, _, err := f.c.Run(ctx, runService, "", trace.hooks(),
				func(context.Context, *Op) (any, error) {
					close(started)
					<-release
					return nil, Errf(CodeDeliveryUnknown, "the portal said PORTAL-TEXT-0a91")
				})
			errc <- err
		}()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatalf("the write operation did not start within 2 s")
		}

		cancel()
		if err := <-errc; CodeOf(err) != CodeTimeout {
			t.Fatalf("a caller that gave up got code %q, want %q", CodeOf(err), CodeTimeout)
		}
		if got := trace.finishes(); got != 0 {
			t.Fatalf("Finish ran %d times while the write was still running, want 0", got)
		}

		close(release)
		if _, _, err := f.c.Run(context.Background(), runService, "", RunHooks{}, nopFn); err != nil {
			t.Fatalf("the next operation returned an error, want none")
		}
		if got := trace.finishes(); got != 1 {
			t.Fatalf("Finish ran %d times for the abandoned write, want once", got)
		}
		_, value, finishErr := trace.answered()
		if value != nil {
			t.Fatalf("Finish got a result for a lost write, want none")
		}
		if CodeOf(finishErr) != CodeDeliveryUnknown {
			t.Errorf("Finish got code %q, want %q", CodeOf(finishErr), CodeDeliveryUnknown)
		}
		if finishErr == nil || finishErr.Error() != fixed {
			t.Errorf("Finish did not get the fixed delivery unknown error")
		}
	})
}

// TestOpCarriesOwnerContact checks that every operation's Op carries the
// owner's booking phone and e-mail read from the store when the operation
// starts, and that an unset contact or an unreadable store leaves both empty.
func TestOpCarriesOwnerContact(t *testing.T) {
	const (
		phone = "+37250000021"
		email = "owner@example.test"
	)
	t.Run("set", func(t *testing.T) {
		f := newExecTest(t)
		if err := f.st.SetAdminHash("test-hash", 10, nil); err != nil {
			t.Fatalf("SetAdminHash returned an error")
		}
		initial, err := f.st.OwnerContact()
		if err != nil {
			t.Fatalf("OwnerContact returned an error")
		}
		if err := f.st.SaveOwnerContact(store.OwnerContact{
			IDCode: "01010112345", Phone: phone, Email: email, Revision: initial.Revision,
		}, 20); err != nil {
			t.Fatalf("SaveOwnerContact returned an error")
		}
		var got OwnerContact
		_, _, err = f.c.Run(context.Background(), runService, "", RunHooks{},
			func(_ context.Context, op *Op) (any, error) {
				got = op.Contact
				return "ok", nil
			})
		if err != nil {
			t.Fatalf("Run returned an error, want none")
		}
		if got != (OwnerContact{Phone: phone, Email: email}) {
			t.Errorf("Op.Contact is not the owner's stored booking contact")
		}
	})

	t.Run("unset", func(t *testing.T) {
		f := newExecTest(t)
		var got OwnerContact
		_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(_ context.Context, op *Op) (any, error) {
				got = op.Contact
				return "ok", nil
			})
		if err != nil {
			t.Fatalf("Run returned an error, want none")
		}
		if got != (OwnerContact{}) {
			t.Errorf("an operation with no stored owner contact carried one")
		}
	})

	t.Run("store error", func(t *testing.T) {
		p := fakeportal.New(t)
		rs := openRecoveryStore(t)
		recoverySession(t, rs.Store, p, p.Clock.Now().Add(time.Hour), time.Time{})
		rs.rawSQL(t, `DELETE FROM owner_contact`)
		if _, err := rs.Store.OwnerContact(); err == nil {
			t.Fatalf("the store did not fail to read the deleted owner contact")
		}
		c := newTestCore(t, rs.Store, p, newTestService(p))
		fakeportal.Eventually(t, func() bool { return stateOf(testSvc(t, c)) == StateConnected })

		var got OwnerContact
		_, _, err := c.Run(context.Background(), runService, "", RunHooks{},
			func(_ context.Context, op *Op) (any, error) {
				got = op.Contact
				return "ok", nil
			})
		if err != nil {
			t.Fatalf("Run returned an error with an unreadable owner contact, want none")
		}
		if got != (OwnerContact{}) {
			t.Errorf("an operation with an unreadable owner contact carried one")
		}
	})
}

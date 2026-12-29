package tara

import (
	"context"
	"errors"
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

// strangerID is a person the fake portal knows but who is not a child of the
// principal: the portal refuses a switch to it with its own 404. Like the
// other ids of these tests it is a stand-in, never a real personal code.
const strangerID = "G"

// identitySession returns the live session of the connected service together
// with its generation, taken under the state mutex.
func identitySession(t *testing.T, f *execTest) (*session, uint64) {
	t.Helper()
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	if f.s.sess == nil {
		t.Fatalf("the connected service holds no session")
	}
	return f.s.sess, f.s.gen
}

// unsettledOf reports whether the dashboard would see the session flagged.
func unsettledOf(t *testing.T, f *execTest) bool {
	t.Helper()
	status, err := f.c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error")
	}
	return status.Unsettled
}

// storedUnsettled returns the stored unsettled_since of the session, 0 when the
// stored row is not flagged.
func storedUnsettled(t *testing.T, f *execTest) int64 {
	t.Helper()
	stored, err := f.st.LoadSession(runService)
	if err != nil {
		t.Fatalf("reading the stored session returned an error")
	}
	return stored.UnsettledSince
}

// backdateUnsettled moves the flag d into the past in memory, so that a single
// operation decides whether it has stood long enough to be cleared.
func backdateUnsettled(t *testing.T, f *execTest, d time.Duration) {
	t.Helper()
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	if f.s.sess == nil {
		t.Fatalf("the connected service holds no session")
	}
	f.s.sess.unsettledSince = f.p.Clock.Now().Add(-d)
}

// switchStep is one scripted answer of IdentityService.Switch.
type switchStep struct {
	target string // the identity this step answers for
	res    SwitchResult
	err    error
	apply  bool   // send the real switch request first and report res afterwards
	after  func() // runs after the answer is decided and before Switch returns
}

// scriptedIdentity is the test plugin with scripted switch answers. The fake
// portal answers a switch only by what its own state allows, so a test that
// needs two different answers for the same request uses this seam.
type scriptedIdentity struct {
	*testService

	mu    sync.Mutex
	steps []switchStep
}

var _ IdentityService = (*scriptedIdentity)(nil)

// scriptSwitch queues one scripted answer for the next switch to step.target.
func (s *scriptedIdentity) scriptSwitch(step switchStep) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.steps = append(s.steps, step)
}

// Switch answers with the scripted step for this identity when there is one,
// and with the portal's own answer otherwise.
func (s *scriptedIdentity) Switch(ctx context.Context, c Client, id string) (SwitchResult, error) {
	step, found := s.take(id)
	if !found {
		return s.testService.Switch(ctx, c, id)
	}
	res, err := step.res, step.err
	if step.apply {
		applied, aerr := s.testService.Switch(ctx, c, id)
		if aerr != nil || applied != SwitchApplied {
			res, err = applied, aerr
		}
	}
	if step.after != nil {
		step.after()
	}
	return res, err
}

// take removes the next scripted step for id, oldest first.
func (s *scriptedIdentity) take(id string) (switchStep, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, step := range s.steps {
		if step.target != id {
			continue
		}
		s.steps = append(s.steps[:i], s.steps[i+1:]...)
		return step, true
	}
	return switchStep{}, false
}

// panickingCurrent is the test plugin whose own identity read can be made to
// panic, as a plugin with a bug would.
type panickingCurrent struct {
	*testService

	armed atomic.Bool
}

var _ IdentityService = (*panickingCurrent)(nil)

// arm makes every later Current call panic.
func (s *panickingCurrent) arm() { s.armed.Store(true) }

func (s *panickingCurrent) Current(ctx context.Context, c Client) (Actor, error) {
	if s.armed.Load() {
		panic("secret plugin detail")
	}
	return s.testService.Current(ctx, c)
}

// newPluginExecTest builds a connected core on the plugin build returns, with
// the actor cache seeded as a discovery leaves it.
func newPluginExecTest(t *testing.T, build func(*fakeportal.Portal) Service) *execTest {
	t.Helper()
	p := fakeportal.New(t)
	st := testStore(t)
	c := newTestCore(t, st, p, build(p))
	connectSession(t, c, p)
	seedIdentityCache(t, st, p)
	p.ResetRequests()
	return &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: p.Clock.Now()}
}

// newScriptedExecTest builds a connected core whose plugin has scripted switch
// answers.
func newScriptedExecTest(t *testing.T) (*execTest, *scriptedIdentity) {
	t.Helper()
	var scripted *scriptedIdentity
	f := newPluginExecTest(t, func(p *fakeportal.Portal) Service {
		scripted = &scriptedIdentity{testService: newTestService(p)}
		return scripted
	})
	return f, scripted
}

func TestDeniedFromPrincipalRecordsNo(t *testing.T) {
	f := newIdentityTest(t)
	f.p.AddPerson(strangerID, "Võõras Isik")
	rows := []store.ActorRow{
		{ID: testPrincipalID, Name: runPrincipalName, Kind: "person", Relation: "SELF", Switchable: "yes"},
		{ID: identityChildA, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "unknown"},
		{ID: identityChildB, Name: "Kadi Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "unknown"},
		{ID: strangerID, Name: "Võõras Isik", Kind: "person", Relation: "OTHER", Switchable: "unknown"},
	}
	if err := f.st.ReplaceActors(runService, testPrincipalID, rows); err != nil {
		t.Fatalf("seeding the actor cache returned an error")
	}

	run := runAsIdentity(t, f, strangerID, false)
	if code := CodeOf(run.err); code != CodeActorRefused {
		t.Fatalf("an identity the portal refuses gave code %q, want %q", code, CodeActorRefused)
	}
	if run.err == nil || run.err.Error() != "actor_refused: the portal does not allow acting as this identity" {
		t.Fatalf("a refusal made from the principal did not give the portal's refusal")
	}
	if run.fnRan {
		t.Fatalf("the handler ran for an identity the portal refuses")
	}
	if run.subject != (Actor{}) {
		t.Fatalf("a refused operation returned a subject")
	}
	if got := switchableOf(t, f.st, strangerID); got != SwitchNo {
		t.Fatalf("the cache says %q after the portal refused the switch, want %q", got, SwitchNo)
	}
	want := []string{
		"GET /api/auth/current-user",
		"PUT /api/auth/current-user",
		"GET /api/auth/current-user",
	}
	if got := requestLog(f.p); !reflect.DeepEqual(got, want) {
		t.Fatalf("the operation sent %v, want the check, the refused switch and the read-back", got)
	}

	// A refusal that the cache already holds costs no request at all.
	f.p.ResetRequests()
	second := runAsIdentity(t, f, strangerID, false)
	if code := CodeOf(second.err); code != CodeActorRefused {
		t.Fatalf("a second operation as the refused identity gave code %q, want %q", code, CodeActorRefused)
	}
	if second.err == nil || second.err.Error() != "actor_refused: the portal does not allow acting as this identity" {
		t.Fatalf("a cached refusal did not give the portal's refusal")
	}
	if second.fnRan {
		t.Fatalf("the handler ran for an identity the cache refuses")
	}
	if got := len(f.p.Requests()); got != 0 {
		t.Fatalf("a cached refusal caused %d portal requests, want none", got)
	}
}

func TestDeniedFromChildRetriesViaPrincipal(t *testing.T) {
	f := newIdentityTest(t)
	f.p.SetChildToChildDenied(true)
	f.p.SetSubject(portalSession(t, f), identityChildA)

	run := runAsIdentity(t, f, identityChildB, true)
	if run.err != nil {
		t.Fatalf("a switch refused from a child and retried from the principal returned an error: %v", run.err)
	}
	if !run.fnRan {
		t.Fatalf("the handler of the retried operation did not run")
	}
	want := []string{
		"GET /api/auth/current-user",
		"PUT /api/auth/current-user",
		"GET /api/auth/current-user",
		"PUT /api/auth/current-user",
		"GET /api/auth/current-user",
		"PUT /api/auth/current-user",
		"GET /api/auth/current-user",
		"GET /api/data",
	}
	if got := requestLog(f.p); !reflect.DeepEqual(got, want) {
		t.Fatalf("the operation sent %v, want the check, the refusal, the way home, the retry and the data request", got)
	}
	if run.subject.ID != identityChildB {
		t.Fatalf("the operation returned a subject that is not the retried child")
	}
	if run.fnSubject.ID != identityChildB {
		t.Fatalf("the handler did not act as the retried child")
	}
	if got := switchableOf(t, f.st, identityChildB); got != SwitchYes {
		t.Fatalf("the cache says %q after the retried switch, want %q", got, SwitchYes)
	}
	if got := f.p.Subject(portalSession(t, f)); got != identityChildB {
		t.Fatalf("the portal's subject after the retried switch is not the child")
	}
	if unsettledOf(t, f) {
		t.Fatalf("a refusal that was resolved by retrying left the session flagged")
	}
}

func TestDeniedFromChildThenDeniedFromPrincipal(t *testing.T) {
	f, scripted := newScriptedExecTest(t)
	f.p.SetSubject(portalSession(t, f), identityChildA)
	// The portal refuses the change from one child to the other, and then
	// refuses the same change made from the principal.
	scripted.scriptSwitch(switchStep{target: identityChildB, res: SwitchDenied})
	scripted.scriptSwitch(switchStep{target: testPrincipalID, res: SwitchApplied, apply: true})
	scripted.scriptSwitch(switchStep{target: identityChildB, res: SwitchDenied})

	run := runAsIdentity(t, f, identityChildB, false)
	if code := CodeOf(run.err); code != CodeActorRefused {
		t.Fatalf("a switch refused twice gave code %q, want %q", code, CodeActorRefused)
	}
	if run.err == nil || run.err.Error() != "actor_refused: the portal does not allow acting as this identity" {
		t.Fatalf("a switch refused twice did not give the portal's refusal")
	}
	if run.fnRan {
		t.Fatalf("the handler ran for an identity refused from the principal as well")
	}
	if got := switchableOf(t, f.st, identityChildB); got != SwitchNo {
		t.Fatalf("the cache says %q after the principal's refusal, want %q", got, SwitchNo)
	}
	if unsettledOf(t, f) {
		t.Fatalf("a refusal that was verified from the principal left the session flagged")
	}
}

func TestProtocolFailure(t *testing.T) {
	f := newIdentityTest(t)
	f.p.FailNext("PUT", "/api/auth/current-user", http.StatusUnsupportedMediaType, "")

	run := runAsIdentity(t, f, identityChildA, false)
	if code := CodeOf(run.err); code != CodeUpstream {
		t.Fatalf("a switch the portal rejected as malformed gave code %q, want %q", code, CodeUpstream)
	}
	if run.err == nil || run.err.Error() != "upstream_failure: identity switch rejected" {
		t.Fatalf("a malformed switch did not give our own rejection error")
	}
	if run.fnRan {
		t.Fatalf("the handler ran although the switch was rejected as malformed")
	}
	if unsettledOf(t, f) {
		t.Fatalf("a switch that was never applied flagged the session")
	}
	if got := storedUnsettled(t, f); got != 0 {
		t.Fatalf("a switch that was never applied wrote the unsettled flag")
	}
	if got := switchableOf(t, f.st, identityChildA); got != SwitchUnknown {
		t.Fatalf("the cache says %q after a malformed switch, want %q", got, SwitchUnknown)
	}
}

func TestAmbiguousSwitchFlagsUnsettled(t *testing.T) {
	f := newIdentityTest(t)
	f.p.SetSwitchMode(fakeportal.SwitchError500)

	run := runAsIdentity(t, f, identityChildA, false)
	if code := CodeOf(run.err); code != CodeUpstream {
		t.Fatalf("a switch with an unknown outcome gave code %q, want %q", code, CodeUpstream)
	}
	if run.err == nil || run.err.Error() != "upstream_failure: identity switch did not complete" {
		t.Fatalf("a switch with an unknown outcome did not give our own incomplete-switch error")
	}
	if run.fnRan {
		t.Fatalf("the handler ran although the switch's outcome was unknown")
	}
	if !unsettledOf(t, f) {
		t.Fatalf("a switch with an unknown outcome did not flag the session")
	}
	if got := storedUnsettled(t, f); got == 0 {
		t.Fatalf("a switch with an unknown outcome did not store the unsettled flag")
	}
	if got := switchableOf(t, f.st, identityChildA); got != SwitchUnknown {
		t.Fatalf("the cache says %q after an unknown outcome, want %q", got, SwitchUnknown)
	}
}

func TestDeniedButSubjectChanged(t *testing.T) {
	f := newIdentityTest(t)
	session := portalSession(t, f)
	release := f.p.Hold("PUT", "/api/auth/current-user")
	defer release()
	f.p.FailNext("PUT", "/api/auth/current-user", http.StatusNotFound, "")

	done := make(chan identityRun, 1)
	go func() { done <- runAsIdentity(t, f, identityChildA, false) }()
	f.p.WaitRequest(t, "PUT", "/api/auth/current-user")
	// The portal moves the subject by itself while the refused switch is in
	// flight, so its refusal can no longer be trusted.
	f.p.SetSubject(session, identityChildA)
	release()

	var run identityRun
	select {
	case run = <-done:
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("the operation did not return within the real-time wait limit")
	}
	if code := CodeOf(run.err); code != CodeUpstream {
		t.Fatalf("a refusal answered after the subject moved gave code %q, want %q", code, CodeUpstream)
	}
	if run.err == nil || run.err.Error() != "upstream_failure: identity switch did not complete" {
		t.Fatalf("a refusal answered after the subject moved did not give our own error")
	}
	if run.fnRan {
		t.Fatalf("the handler ran although the refusal could not be trusted")
	}
	if !unsettledOf(t, f) {
		t.Fatalf("a refusal answered after the subject moved did not flag the session")
	}
	if got := switchableOf(t, f.st, identityChildA); got != SwitchUnknown {
		t.Fatalf("the cache says %q after an untrustworthy refusal, want %q", got, SwitchUnknown)
	}
}

func TestSwitch401ReturnsMaybeExpired(t *testing.T) {
	f := newIdentityTest(t)
	f.p.FailNext("PUT", "/api/auth/current-user", http.StatusUnauthorized, "")
	sess, gen := identitySession(t, f)

	_, err := f.c.ensureSubject(context.Background(), f.s, sess, gen, wantPrincipal, identityChildA)
	if !errors.Is(err, ErrMaybeExpired) {
		t.Fatalf("a switch answered 401 did not give the maybe-expired sentinel a later task needs")
	}
	if unsettledOf(t, f) {
		t.Fatalf("a switch answered 401 flagged the session")
	}
	if got := storedUnsettled(t, f); got != 0 {
		t.Fatalf("a switch answered 401 wrote the unsettled flag")
	}
}

func TestUnsettledEndCheckDiscardsResult(t *testing.T) {
	f := newIdentityTest(t)
	sess, gen := identitySession(t, f)
	f.c.markUnsettled(f.s, sess, gen)
	if !unsettledOf(t, f) {
		t.Fatalf("marking the session did not flag it")
	}
	session := portalSession(t, f)
	f.p.ResetRequests()

	result, subject, err := f.c.Run(context.Background(), runService, "", RunHooks{},
		func(context.Context, *Op) (any, error) {
			// A switch whose outcome we did not know lands while the handler runs.
			f.p.SetSubject(session, identityChildB)
			return "value", nil
		})
	if code := CodeOf(err); code != CodeUpstream {
		t.Fatalf("a changed identity gave code %q, want %q", code, CodeUpstream)
	}
	if err == nil || err.Error() != "upstream_failure: identity changed during the call" {
		t.Fatalf("a changed identity did not give our own changed-identity error")
	}
	if result != nil {
		t.Fatalf("an operation whose identity changed returned a result")
	}
	if subject != wantPrincipal {
		t.Fatalf("the operation returned a subject that is not the principal it started as")
	}
	if !unsettledOf(t, f) {
		t.Fatalf("the flag was cleared although the identity did not match")
	}
	want := []string{
		"GET /api/auth/current-user",
		"GET /api/auth/current-user",
	}
	if got := requestLog(f.p); !reflect.DeepEqual(got, want) {
		t.Fatalf("the operation sent %v, want the identity check and the end check", got)
	}
}

func TestUnsettledEndCheckErrorDiscardsResult(t *testing.T) {
	f := newIdentityTest(t)
	sess, gen := identitySession(t, f)
	f.c.markUnsettled(f.s, sess, gen)

	result, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
		func(context.Context, *Op) (any, error) {
			// The end check is the next identity read of the operation.
			f.p.FailNext("GET", "/api/auth/current-user", http.StatusInternalServerError, "")
			return "value", nil
		})
	if code := CodeOf(err); code != CodeUpstream {
		t.Fatalf("a failed end check gave code %q, want %q", code, CodeUpstream)
	}
	if err == nil || err.Error() != "upstream_failure: identity changed during the call" {
		t.Fatalf("a failed end check did not give our own changed-identity error")
	}
	if result != nil {
		t.Fatalf("an operation whose end check failed returned a result")
	}
	if !unsettledOf(t, f) {
		t.Fatalf("a failed end check cleared the flag")
	}
}

func TestUnsettledClearsAfterWindow(t *testing.T) {
	f := newIdentityTest(t)
	sess, gen := identitySession(t, f)
	f.c.markUnsettled(f.s, sess, gen)
	backdateUnsettled(t, f, UnsettledWindow)

	result, subject, err := f.c.Run(context.Background(), runService, "", RunHooks{}, nopFn)
	if err != nil {
		t.Fatalf("an operation on a flagged session whose identity matched returned an error: %v", err)
	}
	if result != "ok" {
		t.Fatalf("an operation on a flagged session did not return the handler's result")
	}
	if subject != wantPrincipal {
		t.Fatalf("the operation returned a subject that is not the principal")
	}
	if unsettledOf(t, f) {
		t.Fatalf("the flag was not cleared after the unsettled window")
	}
	if got := storedUnsettled(t, f); got != 0 {
		t.Fatalf("clearing the flag after the unsettled window was not stored")
	}
}

func TestUnsettledPartialResultDropped(t *testing.T) {
	f := newIdentityTest(t)
	sess, gen := identitySession(t, f)
	f.c.markUnsettled(f.s, sess, gen)
	session := portalSession(t, f)
	wantErr := Errf(CodeResourceDenied, "the portal refused this request")
	trace := &hookTrace{}

	result, subject, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
		func(context.Context, *Op) (any, error) {
			// The handler gives up half way, after the session moved to another
			// identity: its partial result must not reach anyone.
			f.p.SetSubject(session, identityChildB)
			return "partial", wantErr
		})
	if code := CodeOf(err); code != CodeResourceDenied {
		t.Fatalf("an operation that failed while flagged gave code %q, want the handler's own %q", code, CodeResourceDenied)
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("an operation that failed while flagged did not return the handler's error")
	}
	if result != nil {
		t.Fatalf("an operation that failed while flagged returned a partial result")
	}
	if subject != wantPrincipal {
		t.Fatalf("the operation returned a subject that is not the principal it started as")
	}
	if got := trace.finishes(); got != 1 {
		t.Fatalf("Finish ran %d times, want once", got)
	}
	_, value, finishErr := trace.answered()
	if value != nil {
		t.Fatalf("Finish was given a partial result of an operation that ran while the session was flagged")
	}
	if !errors.Is(finishErr, wantErr) {
		t.Fatalf("Finish was given code %q, want the handler's error", CodeOf(finishErr))
	}
	if !unsettledOf(t, f) {
		t.Fatalf("a failed operation on a flagged session cleared the flag")
	}
}

func TestUnsettledEndCheckPanicKeepsFlag(t *testing.T) {
	var plugin *panickingCurrent
	f := newPluginExecTest(t, func(p *fakeportal.Portal) Service {
		plugin = &panickingCurrent{testService: newTestService(p)}
		return plugin
	})
	sess, gen := identitySession(t, f)
	f.c.markUnsettled(f.s, sess, gen)
	trace := &hookTrace{}

	result, _, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
		func(context.Context, *Op) (any, error) {
			// The plugin's own identity read breaks at the end of the call.
			plugin.arm()
			return "value", nil
		})
	if code := CodeOf(err); code != CodeUpstream {
		t.Fatalf("a panicking end check gave code %q, want %q", code, CodeUpstream)
	}
	if err == nil || err.Error() != "upstream_failure: internal error" {
		t.Fatalf("a panicking end check did not give our own internal error")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("the error carries the plugin's own panic text")
	}
	if result != nil {
		t.Fatalf("an operation whose end check panicked returned a result")
	}
	if got := trace.finishes(); got != 1 {
		t.Fatalf("Finish ran %d times after a panicking end check, want once", got)
	}
	_, value, finishErr := trace.answered()
	if value != nil {
		t.Fatalf("Finish was given a result after a panicking end check")
	}
	if code := CodeOf(finishErr); code != CodeUpstream {
		t.Fatalf("Finish was given code %q after a panicking end check, want %q", code, CodeUpstream)
	}
	if !unsettledOf(t, f) {
		t.Fatalf("a panicking end check cleared the flag")
	}
	if got := storedUnsettled(t, f); got == 0 {
		t.Fatalf("a panicking end check cleared the stored flag")
	}
}

func TestUnsettledStaysBeforeWindow(t *testing.T) {
	f := newIdentityTest(t)
	sess, gen := identitySession(t, f)
	f.c.markUnsettled(f.s, sess, gen)

	// A matching call that started just before the window is over leaves the
	// flag alone, in memory and in the store.
	backdateUnsettled(t, f, UnsettledWindow-time.Second)
	result, _, err := f.c.Run(context.Background(), runService, "", RunHooks{}, nopFn)
	if err != nil {
		t.Fatalf("an operation on a flagged session whose identity matched returned an error: %v", err)
	}
	if result != "ok" {
		t.Fatalf("an operation on a flagged session did not return the handler's result")
	}
	if !unsettledOf(t, f) {
		t.Fatalf("the flag was cleared before the unsettled window was over")
	}
	if got := storedUnsettled(t, f); got == 0 {
		t.Fatalf("the stored flag was cleared before the unsettled window was over")
	}

	// The very boundary of the window is enough to clear it.
	backdateUnsettled(t, f, UnsettledWindow)
	result, _, err = f.c.Run(context.Background(), runService, "", RunHooks{}, nopFn)
	if err != nil {
		t.Fatalf("an operation at the end of the unsettled window returned an error: %v", err)
	}
	if result != "ok" {
		t.Fatalf("an operation at the end of the unsettled window did not return the handler's result")
	}
	if unsettledOf(t, f) {
		t.Fatalf("the flag was not cleared at the end of the unsettled window")
	}
	if got := storedUnsettled(t, f); got != 0 {
		t.Fatalf("clearing the flag at the end of the unsettled window was not stored")
	}
}

func TestUnsettledNotClearedOnMismatch(t *testing.T) {
	f := newIdentityTest(t)
	sess, gen := identitySession(t, f)
	f.c.markUnsettled(f.s, sess, gen)
	backdateUnsettled(t, f, UnsettledWindow)
	session := portalSession(t, f)

	result, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
		func(context.Context, *Op) (any, error) {
			f.p.SetSubject(session, identityChildB)
			return "value", nil
		})
	if code := CodeOf(err); code != CodeUpstream {
		t.Fatalf("a changed identity gave code %q, want %q", code, CodeUpstream)
	}
	if result != nil {
		t.Fatalf("an operation whose identity changed returned a result")
	}
	if !unsettledOf(t, f) {
		t.Fatalf("a mismatching end check cleared the flag")
	}
	if got := storedUnsettled(t, f); got == 0 {
		t.Fatalf("a mismatching end check cleared the stored flag")
	}
}

func TestLateSwitchCaughtByEndCheck(t *testing.T) {
	f := newIdentityTest(t)
	f.p.SetSwitchMode(fakeportal.SwitchApplyLate)

	first := runAsIdentity(t, f, identityChildA, false)
	if code := CodeOf(first.err); code != CodeUpstream {
		t.Fatalf("a postponing switch gave code %q, want %q", code, CodeUpstream)
	}
	if !unsettledOf(t, f) {
		t.Fatalf("a switch with an unknown outcome did not flag the session")
	}
	f.p.SetSwitchMode(fakeportal.SwitchNormal)
	f.p.ResetRequests()

	result, subject, err := f.c.Run(context.Background(), runService, "", RunHooks{},
		func(context.Context, *Op) (any, error) {
			// The postponed switch lands now, while the handler is running.
			f.p.ApplyPending()
			return "value", nil
		})
	if code := CodeOf(err); code != CodeUpstream {
		t.Fatalf("a postponed switch that landed during the call gave code %q, want %q", code, CodeUpstream)
	}
	if err == nil || err.Error() != "upstream_failure: identity changed during the call" {
		t.Fatalf("a postponed switch that landed during the call did not give our own error")
	}
	if result != nil {
		t.Fatalf("an operation whose identity changed during the call returned a result")
	}
	if subject != wantPrincipal {
		t.Fatalf("the operation returned a subject that is not the principal it started as")
	}
}

func TestFallbackKeepsExpiry(t *testing.T) {
	f, scripted := newScriptedExecTest(t)
	f.p.SetChildToChildDenied(true)
	f.p.SetSubject(portalSession(t, f), identityChildA)
	// The refusal from the child is the portal's own 404; the way home that
	// follows is answered with a 401.
	scripted.scriptSwitch(switchStep{
		target: identityChildB, res: SwitchDenied, apply: true,
		after: func() {
			f.p.FailNext("PUT", "/api/auth/current-user", http.StatusUnauthorized, "")
		},
	})
	sess, gen := identitySession(t, f)

	_, err := f.c.ensureSubject(context.Background(), f.s, sess, gen, wantPrincipal, identityChildB)
	if !errors.Is(err, ErrMaybeExpired) {
		t.Fatalf("a way home answered 401 did not give the maybe-expired sentinel a later task needs")
	}
	if unsettledOf(t, f) {
		t.Fatalf("a session that may have expired was flagged unsettled")
	}
	if got := storedUnsettled(t, f); got != 0 {
		t.Fatalf("a session that may have expired wrote the unsettled flag")
	}
	if got := switchableOf(t, f.st, identityChildB); got != SwitchUnknown {
		t.Fatalf("the cache says %q after an abandoned retry, want %q", got, SwitchUnknown)
	}
}

func TestAmbiguousTimeoutFlagsUnsettled(t *testing.T) {
	f := newIdentityTest(t)
	f.c.switchTimeout = 100 * time.Millisecond
	f.p.SetSwitchMode(fakeportal.SwitchApplyThenHang)

	run := runAsIdentity(t, f, identityChildA, false)
	if code := CodeOf(run.err); code != CodeUpstream {
		t.Fatalf("a switch that timed out gave code %q, want %q", code, CodeUpstream)
	}
	if run.err == nil || run.err.Error() != "upstream_failure: identity switch did not complete" {
		t.Fatalf("a switch that timed out did not give our own incomplete-switch error")
	}
	if run.fnRan {
		t.Fatalf("the handler ran although the switch timed out")
	}
	if !unsettledOf(t, f) {
		t.Fatalf("a switch that timed out did not flag the session")
	}
	if got := storedUnsettled(t, f); got == 0 {
		t.Fatalf("a switch that timed out did not store the unsettled flag")
	}
}

func TestFallbackBudget(t *testing.T) {
	f, scripted := newScriptedExecTest(t)
	f.p.SetSubject(portalSession(t, f), identityChildA)

	// A session with room for one switch only.
	f.s.mu.Lock()
	sess := f.s.sess
	sess.expiresAt = f.p.Clock.Now().Add(RefreshReserve + f.c.switchTimeout + 5*time.Second)
	f.s.mu.Unlock()

	scripted.scriptSwitch(switchStep{target: identityChildB, res: SwitchDenied})
	scripted.scriptSwitch(switchStep{
		target: testPrincipalID, res: SwitchApplied, apply: true,
		// The way home succeeds, and the time left is then too short to try
		// the refused identity once more.
		after: func() { f.p.Clock.Advance(10 * time.Second) },
	})

	run := runAsIdentity(t, f, identityChildB, false)
	if code := CodeOf(run.err); code != CodeTimeout {
		t.Fatalf("a retry without the budget for it gave code %q, want %q", code, CodeTimeout)
	}
	if run.err == nil || run.err.Error() != "timeout: not enough time to switch identity" {
		t.Fatalf("a retry without the budget for it did not give our own timeout error")
	}
	if run.fnRan {
		t.Fatalf("the handler ran although the retry was never sent")
	}
	if unsettledOf(t, f) {
		t.Fatalf("a switch that was never sent flagged the session")
	}
	if got := switchableOf(t, f.st, identityChildB); got != SwitchUnknown {
		t.Fatalf("the cache says %q after a retry that was never sent, want %q", got, SwitchUnknown)
	}
}

func TestUnsettledWriteFailure(t *testing.T) {
	f := newIdentityTest(t)
	sess, gen := identitySession(t, f)
	if err := f.st.Close(); err != nil {
		t.Fatalf("closing the store returned an error")
	}

	f.c.markUnsettled(f.s, sess, gen)
	if !unsettledOf(t, f) {
		t.Fatalf("the session was not flagged in memory although the store could not be written")
	}
	f.s.mu.Lock()
	dirty, retryAt := f.s.unsettledDirty, f.s.persistRetryAt
	f.s.mu.Unlock()
	if !dirty {
		t.Fatalf("a flag that could not be stored is not marked dirty")
	}
	if retryAt.IsZero() {
		t.Fatalf("a flag that could not be stored has no retry time")
	}

	run := runAsIdentity(t, f, "", false)
	if code := CodeOf(run.err); code != CodeStorage {
		t.Fatalf("an operation on a session with an unsaved flag gave code %q, want %q", code, CodeStorage)
	}
	if run.fnRan {
		t.Fatalf("the handler ran although the flag could not be stored")
	}
}

func TestStaleSwitchableWrite(t *testing.T) {
	f := newIdentityTest(t)
	_, gen := identitySession(t, f)
	if err := f.c.Disable(runService, "admin"); err != nil {
		t.Fatalf("Disable returned an error")
	}

	f.c.setSwitchable(f.s, gen, testPrincipalID, identityChildA, SwitchYes)

	if got := switchableOf(t, f.st, identityChildA); got != SwitchUnknown {
		t.Fatalf("a write for a session that was replaced changed the actor cache")
	}
}

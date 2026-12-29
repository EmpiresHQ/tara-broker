package tara

import (
	"context"
	"net/http"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The two identities every identity test may act as. The ids are short
// stand-ins for personal codes: no failure message ever prints one.
const (
	identityChildA = "A"
	identityChildB = "B"
)

// newIdentityTest builds a connected core whose actor cache holds the
// principal and both children of the fake portal, as discovery leaves it, and
// forgets every request of the login that connected it.
func newIdentityTest(t *testing.T) *execTest {
	t.Helper()
	f := newExecTest(t)
	seedIdentityCache(t, f.st, f.p)
	f.p.ResetRequests()
	return f
}

// seedIdentityCache teaches the fake portal both children of the principal and
// stores them in the actor cache, as a discovery before this task would have.
func seedIdentityCache(t *testing.T, st *store.Store, p *fakeportal.Portal) {
	t.Helper()
	p.AddPerson(identityChildA, "Jaan Maasikas")
	p.AddPerson(identityChildB, "Kadi Maasikas")
	p.AddChild(testPrincipalID, identityChildA)
	p.AddChild(testPrincipalID, identityChildB)
	rows := []store.ActorRow{
		{ID: testPrincipalID, Name: runPrincipalName, Kind: "person", Relation: "SELF", Switchable: "yes"},
		{ID: identityChildA, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "unknown"},
		{ID: identityChildB, Name: "Kadi Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "unknown"},
	}
	if err := st.ReplaceActors(runService, testPrincipalID, rows); err != nil {
		t.Fatalf("seeding the actor cache returned an error")
	}
}

// requestLog returns the method and decoded path of every request the fake
// portal received, in order.
func requestLog(p *fakeportal.Portal) []string {
	var log []string
	for _, rec := range p.Requests() {
		log = append(log, rec.Method+" "+rec.Path)
	}
	return log
}

// switchableOf returns the cached value of one actor, read from the store as a
// later task's discovery would read it.
func switchableOf(t *testing.T, st *store.Store, actorID string) Switchable {
	t.Helper()
	rows, err := st.ListActors(runService, testPrincipalID)
	if err != nil {
		t.Fatalf("reading the actor cache returned an error")
	}
	for _, row := range rows {
		if row.ID == actorID {
			return Switchable(row.Switchable)
		}
	}
	t.Fatalf("the actor cache holds no row for the actor the test seeded")
	return SwitchUnknown
}

// portalSession returns the portal session cookie value the store holds for
// the service. No failure message prints it.
func portalSession(t *testing.T, f *execTest) string {
	t.Helper()
	stored, err := f.st.LoadSession(runService)
	if err != nil {
		t.Fatalf("reading the stored session returned an error")
	}
	for _, c := range stored.Cookies {
		if c.Name == "__Host-SESSION" {
			return c.Value
		}
	}
	t.Fatalf("the stored session holds no portal session cookie")
	return ""
}

// identityRun is what one operation asked as one identity did.
type identityRun struct {
	result    any
	subject   Actor
	fnSubject Actor
	fnRan     bool
	err       error
}

// runAsIdentity runs one operation as actorID and reads the data route through
// its own client, when withData is set.
func runAsIdentity(t *testing.T, f *execTest, actorID string, withData bool) identityRun {
	t.Helper()
	var run identityRun
	run.result, run.subject, run.err = f.c.Run(context.Background(), runService, actorID, RunHooks{},
		func(ctx context.Context, op *Op) (any, error) {
			run.fnRan = true
			run.fnSubject = op.Subject
			if !withData {
				return "ok", nil
			}
			resp, err := op.Client.Do(ctx, execDataRequest(op.Subject.ID))
			if err != nil {
				return nil, err
			}
			if resp.Status != http.StatusOK {
				return nil, Errf(CodeUpstream, "the data route answered %d", resp.Status)
			}
			return "ok", nil
		})
	return run
}

func TestAsPrincipalNoSwitch(t *testing.T) {
	f := newIdentityTest(t)

	run := runAsIdentity(t, f, "", false)
	if run.err != nil {
		t.Fatalf("an operation as the principal returned an error: %v", run.err)
	}
	if !run.fnRan {
		t.Fatalf("the handler of an operation as the principal did not run")
	}
	if run.subject != wantPrincipal {
		t.Fatalf("an operation as the principal returned a subject that is not the principal")
	}
	want := []string{"GET /api/auth/current-user"}
	if got := requestLog(f.p); !reflect.DeepEqual(got, want) {
		t.Fatalf("the operation sent %v, want one identity check and no switch", got)
	}
}

func TestAsChildSwitchesAndVerifies(t *testing.T) {
	f := newIdentityTest(t)
	const body = `{"result":[{"kind":"visit"}]}`
	f.p.SetData("/api/data", identityChildA, body)

	run := runAsIdentity(t, f, identityChildA, true)
	if run.err != nil {
		t.Fatalf("an operation as a child returned an error: %v", run.err)
	}
	if !run.fnRan {
		t.Fatalf("the handler of an operation as a child did not run")
	}
	want := []string{
		"GET /api/auth/current-user",
		"PUT /api/auth/current-user",
		"GET /api/auth/current-user",
		"GET /api/data",
	}
	if got := requestLog(f.p); !reflect.DeepEqual(got, want) {
		t.Fatalf("the operation sent %v, want the check, the switch, the read-back, then the data request", got)
	}
	if run.fnSubject.ID != identityChildA {
		t.Fatalf("the handler did not act as the requested child")
	}
	if run.fnSubject.Relation != "CHILD1" {
		t.Fatalf("the handler's subject has relation %q, want %q", run.fnSubject.Relation, "CHILD1")
	}
	if run.fnSubject.Name != "Jaan Maasikas" {
		t.Fatalf("the handler's subject has a name the portal did not give it")
	}
	if run.subject.ID != identityChildA {
		t.Fatalf("the operation returned a subject that is not the requested child")
	}
	if got := switchableOf(t, f.st, identityChildA); got != SwitchYes {
		t.Fatalf("the cache says %q after a verified switch, want %q", got, SwitchYes)
	}
}

func TestNotSwitchedBack(t *testing.T) {
	f := newIdentityTest(t)

	run := runAsIdentity(t, f, identityChildA, false)
	if run.err != nil {
		t.Fatalf("an operation as a child returned an error: %v", run.err)
	}
	if got := f.p.Subject(portalSession(t, f)); got != identityChildA {
		t.Fatalf("the portal's subject after the operation is not the child it was switched to")
	}
	if got := requestLog(f.p); len(got) != 3 {
		t.Fatalf("the operation sent %v, want the check, the switch and the read-back and nothing after", got)
	}
}

func TestPortalChangedSubjectBehindOurBack(t *testing.T) {
	f := newIdentityTest(t)
	f.p.SetSubject(portalSession(t, f), identityChildA)

	run := runAsIdentity(t, f, "", true)
	if run.err != nil {
		t.Fatalf("an operation as the principal returned an error: %v", run.err)
	}
	want := []string{
		"GET /api/auth/current-user",
		"PUT /api/auth/current-user",
		"GET /api/auth/current-user",
		"GET /api/data",
	}
	if got := requestLog(f.p); !reflect.DeepEqual(got, want) {
		t.Fatalf("the operation sent %v, want a switch back to the principal", got)
	}
	if run.subject.ID != testPrincipalID {
		t.Fatalf("the operation returned a subject that is not the principal")
	}
	if got := f.p.Subject(portalSession(t, f)); got != testPrincipalID {
		t.Fatalf("the portal's subject is not the principal after the operation")
	}
}

func TestUnknownActorRefusedWithoutRequests(t *testing.T) {
	f := newIdentityTest(t)

	run := runAsIdentity(t, f, "Z", false)
	if code := CodeOf(run.err); code != CodeActorRefused {
		t.Fatalf("an operation as an unknown identity gave code %q, want %q", code, CodeActorRefused)
	}
	if run.err == nil || run.err.Error() != "actor_refused: unknown actor" {
		t.Fatalf("an operation as an unknown identity did not give the unknown-actor refusal")
	}
	if run.fnRan {
		t.Fatalf("the handler ran for an identity the cache does not know")
	}
	if run.subject != (Actor{}) {
		t.Fatalf("a refused operation returned a subject")
	}
	if got := len(f.p.Requests()); got != 0 {
		t.Fatalf("a refused identity caused %d portal requests, want none", got)
	}
}

func TestKnownNoRefusedWithoutRequests(t *testing.T) {
	f := newIdentityTest(t)
	if err := f.st.SetSwitchable(runService, testPrincipalID, identityChildB, string(SwitchNo), f.p.Clock.Now().Unix()); err != nil {
		t.Fatalf("seeding the switchable flag returned an error")
	}

	run := runAsIdentity(t, f, identityChildB, false)
	if code := CodeOf(run.err); code != CodeActorRefused {
		t.Fatalf("an operation as an identity the portal refuses gave code %q, want %q", code, CodeActorRefused)
	}
	if run.err == nil || run.err.Error() != "actor_refused: the portal does not allow acting as this identity" {
		t.Fatalf("an operation as a refused identity did not give the portal's refusal")
	}
	if run.fnRan {
		t.Fatalf("the handler ran for an identity the portal refuses")
	}
	if got := len(f.p.Requests()); got != 0 {
		t.Fatalf("a cached refusal caused %d portal requests, want none", got)
	}
}

func TestCurrentErrorStopsOperation(t *testing.T) {
	f := newIdentityTest(t)
	f.p.FailNext("GET", "/api/auth/current-user", http.StatusInternalServerError, "")

	run := runAsIdentity(t, f, "", false)
	if code := CodeOf(run.err); code != CodeUpstream {
		t.Fatalf("a failed identity check gave code %q, want %q", code, CodeUpstream)
	}
	if run.err == nil || run.err.Error() != "upstream_failure: identity check failed" {
		t.Fatalf("a failed identity check did not give our own upstream error")
	}
	if run.fnRan {
		t.Fatalf("the handler ran although the identity check failed")
	}
	want := []string{"GET /api/auth/current-user"}
	if got := requestLog(f.p); !reflect.DeepEqual(got, want) {
		t.Fatalf("the operation sent %v, want only the failed identity check", got)
	}
}

func TestVerifyMismatchAfterSwitch(t *testing.T) {
	f := newIdentityTest(t)
	f.p.SetSwitchMode(fakeportal.SwitchOKNotApplied)

	run := runAsIdentity(t, f, identityChildA, false)
	if code := CodeOf(run.err); code != CodeUpstream {
		t.Fatalf("a switch the portal did not apply gave code %q, want %q", code, CodeUpstream)
	}
	if run.err == nil || run.err.Error() != "upstream_failure: identity could not be verified" {
		t.Fatalf("a switch the portal did not apply did not give the verification error")
	}
	if run.fnRan {
		t.Fatalf("the handler ran although the identity could not be verified")
	}
	want := []string{
		"GET /api/auth/current-user",
		"PUT /api/auth/current-user",
		"GET /api/auth/current-user",
	}
	if got := requestLog(f.p); !reflect.DeepEqual(got, want) {
		t.Fatalf("the operation sent %v, want the check, the switch and the read-back", got)
	}
	if got := switchableOf(t, f.st, identityChildA); got != SwitchUnknown {
		t.Fatalf("the cache says %q after an unverified switch, want %q", got, SwitchUnknown)
	}
}

func TestSwitchBudget(t *testing.T) {
	f := newIdentityTest(t)
	f.c.switchTimeout = 300 * time.Millisecond
	sess := testSession(t, f.p, testPrincipalID)
	sess.expiresAt = f.p.Clock.Now().Add(RefreshReserve + f.c.switchTimeout - time.Millisecond)
	f.p.ResetRequests()

	res, err := f.c.switchTo(context.Background(), f.s, sess, identityChildA)
	if res != SwitchProtocol {
		t.Fatalf("a switch without budget returned %v, want SwitchProtocol", res)
	}
	if code := CodeOf(err); code != CodeTimeout {
		t.Fatalf("a switch without budget gave code %q, want %q", code, CodeTimeout)
	}
	if err == nil || err.Error() != "timeout: not enough time to switch identity" {
		t.Fatalf("a switch without budget did not give our own timeout error")
	}
	if got := requestLog(f.p); len(got) != 0 {
		t.Fatalf("a switch without budget sent %v, want nothing", got)
	}
}

func TestSwitchNotCutByCaller(t *testing.T) {
	f := newIdentityTest(t)
	f.c.switchTimeout = 300 * time.Millisecond
	release := f.p.Hold("PUT", "/api/auth/current-user")
	defer release()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	finished := make(chan struct{}) // closed by Finish, on the worker
	runDone := make(chan error, 1)
	go func() {
		_, _, err := f.c.Run(ctx, runService, identityChildA, RunHooks{
			Finish: func(_ Actor, result any, err error) (any, error) {
				close(finished)
				return result, err
			},
		}, func(ctx context.Context, op *Op) (any, error) {
			resp, err := op.Client.Do(ctx, execDataRequest(op.Subject.ID))
			if err != nil {
				return nil, err
			}
			if resp.Status != http.StatusOK {
				return nil, Errf(CodeUpstream, "the data route answered %d", resp.Status)
			}
			return "ok", nil
		})
		runDone <- err
	}()

	f.p.WaitRequest(t, "PUT", "/api/auth/current-user")
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case err := <-runDone:
		if code := CodeOf(err); code != CodeTimeout {
			t.Fatalf("the caller that gave up got code %q, want %q", code, CodeTimeout)
		}
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("Run did not return after its caller gave up")
	}

	// The switch is detached from the caller: 150 ms after the goodbye it is
	// still in flight, so Finish has not run.
	select {
	case <-finished:
		t.Fatalf("the identity switch ended when the caller gave up, want it to keep running")
	case <-time.After(150 * time.Millisecond):
	}

	release()
	select {
	case <-finished:
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("the operation did not finish within the real-time wait limit after the switch was released")
	}
	if got := f.p.Subject(portalSession(t, f)); got != identityChildA {
		t.Fatalf("the released switch did not move the portal's subject to the child")
	}
}

func TestSwitchToNotCutByParent(t *testing.T) {
	f := newIdentityTest(t)
	f.c.switchTimeout = 300 * time.Millisecond
	f.s.mu.Lock()
	sess := f.s.sess
	f.s.mu.Unlock()
	if sess == nil {
		t.Fatalf("the connected service holds no session")
	}
	release := f.p.Hold("PUT", "/api/auth/current-user")
	defer release()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// switchTo is called directly: only its own check keeps the switch alive
	// once the request is on the wire, because Run's operation context is
	// derived from the core, not from the caller.
	type outcome struct {
		res SwitchResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := f.c.switchTo(ctx, f.s, sess, identityChildA)
		done <- outcome{res: res, err: err}
	}()

	f.p.WaitRequest(t, "PUT", "/api/auth/current-user")
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case got := <-done:
		t.Fatalf("the switch ended when its parent context was cancelled: %v", got.err)
	case <-time.After(150 * time.Millisecond):
	}

	release()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("the released switch returned an error: %v", got.err)
		}
		if got.res != SwitchApplied {
			t.Fatalf("the released switch returned %v, want SwitchApplied", got.res)
		}
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("the switch did not return within the real-time wait limit after it was released")
	}
	if got := f.p.Subject(portalSession(t, f)); got != identityChildA {
		t.Fatalf("the released switch did not move the portal's subject to the child")
	}
}

// storageSwitchService is the test plugin whose switch cannot record its own
// outcome and says so with a storage failure.
type storageSwitchService struct {
	*testService
}

var _ IdentityService = (*storageSwitchService)(nil)

func (s *storageSwitchService) Switch(context.Context, Client, string) (SwitchResult, error) {
	return SwitchAmbiguous, Errf(CodeStorage, "could not record the switch")
}

func TestAmbiguousSwitchIsNotPassedThrough(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	c := newTestCore(t, st, p, &storageSwitchService{testService: newTestService(p)})
	connectSession(t, c, p)
	seedIdentityCache(t, st, p)
	s := testSvc(t, c)
	s.mu.Lock()
	sess, gen := s.sess, s.gen
	s.mu.Unlock()

	_, err := c.ensureSubject(context.Background(), s, sess, gen, wantPrincipal, identityChildA)
	// Only the code is asserted: E3-T12 replaces the answer an ambiguous switch
	// gives with its own wording, and this file is not E3-T12's to edit.
	if code := CodeOf(err); code != CodeUpstream {
		t.Fatalf("an ambiguous switch that came with a storage failure gave code %q, want %q", code, CodeUpstream)
	}
}

func TestDisableDuringIdentityCheck(t *testing.T) {
	cases := []struct {
		name    string
		actorID string
	}{
		{name: "principal", actorID: ""},
		{name: "child", actorID: identityChildA},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newIdentityTest(t)
			release := f.p.Hold("GET", "/api/auth/current-user")
			defer release()

			type outcome struct {
				subject Actor
				err     error
			}
			done := make(chan outcome, 1)
			go func() {
				run := runAsIdentity(t, f, tc.actorID, true)
				done <- outcome{subject: run.subject, err: run.err}
			}()

			f.p.WaitRequest(t, "GET", "/api/auth/current-user")
			if err := f.c.Disable(runService, "admin"); err != nil {
				t.Fatalf("Disable returned an error: %v", err)
			}
			release()

			var got outcome
			select {
			case got = <-done:
			case <-time.After(fakeportal.WaitLimit):
				t.Fatalf("the operation did not return within the real-time wait limit after the service was disabled")
			}
			if code := CodeOf(got.err); code != CodeNotConnected {
				t.Fatalf("an operation whose service was disabled during the identity check gave code %q, want %q", code, CodeNotConnected)
			}
			if got.err == nil || got.err.Error() != "not_connected: session changed" {
				t.Fatalf("an operation whose session was discarded did not give our own session-changed error")
			}
			if got.subject != (Actor{}) {
				t.Fatalf("a rejected operation returned a subject")
			}
			want := []string{"GET /api/auth/current-user"}
			if log := requestLog(f.p); !reflect.DeepEqual(log, want) {
				t.Fatalf("the operation sent %v after the service was disabled, want only the identity check that was already in flight", log)
			}
		})
	}
}

// The canonical personal codes the registry tests log in with. No failure
// message prints them.
const (
	registryOwnerCode = "60001019906"
	registryOwnerName = "Mari Maasikas"
	registryChildCode = "51203011234"
	registryChildName = "Jaan Maasikas"
)

// registryTest is a started core connected as the owner with the owner and one
// child in the actor cache, both under canonical personal codes.
type registryTest struct {
	c      *Core
	p      *fakeportal.Portal
	st     *store.Store
	seedAt int64
}

// newRegistryTest builds a connected core whose service implements the identity
// interface and whose cache holds the owner and one child at seedAt.
func newRegistryTest(t *testing.T) *registryTest {
	t.Helper()
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	p.AddPerson(registryChildCode, registryChildName)
	p.AddChild(registryOwnerCode, registryChildCode)
	p.SetTTL(48 * time.Hour)
	st := testStore(t)
	c := newTestCore(t, st, p, newTestService(p))
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the test service: %v", err)
	}
	now := p.Clock.Now()
	expires := now.Add(24 * time.Hour)
	cookies := []store.Cookie{{
		Name:     "__Host-SESSION",
		Value:    p.NewSession(registryOwnerCode),
		Domain:   "portal.test",
		HostOnly: true,
		Path:     "/",
		Secure:   true,
		HTTPOnly: true,
		Expires:  expires.Unix(),
	}}
	principal := Actor{ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF"}
	if err := c.adoptSession(runService, principal, store.Session{
		Service:     runService,
		UserAgent:   DefaultUserAgent,
		Cookies:     cookies,
		ExpiresAt:   expires.Unix(),
		RefreshedAt: now.Unix(),
		CreatedAt:   now.Unix(),
	}); err != nil {
		t.Fatalf("adopting a test session: %v", err)
	}
	rows := []store.ActorRow{
		{ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: now.Unix()},
		{ID: registryChildCode, Name: registryChildName, Kind: "person", Relation: "CHILD1", Switchable: "unknown", CheckedAt: now.Unix()},
	}
	if err := st.ReplaceActors(runService, registryOwnerCode, rows); err != nil {
		t.Fatalf("seeding the actor cache: %v", err)
	}
	p.ResetRequests()
	return &registryTest{c: c, p: p, st: st, seedAt: now.Unix()}
}

// runRegistryOp runs one operation as actorID and returns the verified subject.
func runRegistryOp(t *testing.T, c *Core, actorID string) (Actor, error) {
	t.Helper()
	_, subject, err := c.Run(context.Background(), runService, actorID, RunHooks{},
		func(context.Context, *Op) (any, error) { return "ok", nil })
	return subject, err
}

// registryIdentity looks one identity up by code without ever printing it.
func registryIdentity(t *testing.T, st *store.Store, code string) (store.KnownIdentity, bool) {
	t.Helper()
	ids, err := st.KnownIdentities()
	if err != nil {
		t.Fatalf("reading the identity registry: %v", err)
	}
	for _, id := range ids {
		if id.IDCode == code {
			return id, true
		}
	}
	return store.KnownIdentity{}, false
}

// checkRegistrySource asserts the single source of an identity.
func checkRegistrySource(t *testing.T, id store.KnownIdentity, service, role, name string, first, last int64) {
	t.Helper()
	if len(id.Sources) != 1 {
		t.Fatalf("identity has %d sources, want 1", len(id.Sources))
	}
	src := id.Sources[0]
	if src.Service != service || src.Role != role {
		t.Errorf("identity source is service %q role %q, want %q and %q", src.Service, src.Role, service, role)
	}
	if src.Name != name {
		t.Error("identity source name does not match")
	}
	if src.FirstSeen != first || src.LastSeen != last {
		t.Errorf("identity source first/last seen are %d/%d, want %d/%d", src.FirstSeen, src.LastSeen, first, last)
	}
}

// TestSwitchLearnsChildOnly checks that a verified switch records the patient
// as a represented person at the broker's clock time, without changing the
// owner, and sends no request beyond the check, the switch and the read-back.
func TestSwitchLearnsChildOnly(t *testing.T) {
	f := newRegistryTest(t)
	later := f.seedAt + 3600
	f.p.Clock.Advance(time.Hour)

	subject, err := runRegistryOp(t, f.c, registryChildCode)
	if err != nil {
		t.Fatalf("an operation as the child returned an error: %v", err)
	}
	if subject.ID != registryChildCode {
		t.Fatal("the operation did not act as the child")
	}
	want := []string{
		"GET /api/auth/current-user",
		"PUT /api/auth/current-user",
		"GET /api/auth/current-user",
	}
	if got := requestLog(f.p); !reflect.DeepEqual(got, want) {
		t.Fatalf("the operation sent %v, want the check, the switch and the read-back", got)
	}

	owner, ok := registryIdentity(t, f.st, registryOwnerCode)
	if !ok {
		t.Fatal("the switch recorded no identity for the owner")
	}
	checkRegistrySource(t, owner, runService, "principal", registryOwnerName, f.seedAt, later)
	child, ok := registryIdentity(t, f.st, registryChildCode)
	if !ok {
		t.Fatal("the switch recorded no identity for the child")
	}
	checkRegistrySource(t, child, runService, "represented", registryChildName, f.seedAt, later)

	// The owner stays the principal: the child sighting changes nobody's role.
	principal, err := f.st.LoadPrincipal(runService)
	if err != nil {
		t.Fatalf("LoadPrincipal returned an error: %v", err)
	}
	if principal.ID != registryOwnerCode {
		t.Fatal("the verified child changed the stored principal")
	}
	status, err := f.c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if status.Principal == nil || status.Principal.ID != registryOwnerCode {
		t.Fatal("the verified child changed the connected principal")
	}
}

// TestStaleGenerationCannotLearn checks that a late identity reply that comes
// back after the service was disabled teaches the registry nothing, while a
// reply on the live generation does record the verified subject.
func TestStaleGenerationCannotLearn(t *testing.T) {
	t.Run("late current reply", func(t *testing.T) {
		f := newRegistryTest(t)
		learnedAt := f.seedAt + 3600
		f.p.Clock.Advance(time.Hour)
		if _, err := runRegistryOp(t, f.c, registryChildCode); err != nil {
			t.Fatalf("the first operation as the child returned an error: %v", err)
		}
		owner, ok := registryIdentity(t, f.st, registryOwnerCode)
		if !ok {
			t.Fatal("the first operation recorded no identity for the owner")
		}
		checkRegistrySource(t, owner, runService, "principal", registryOwnerName, f.seedAt, learnedAt)
		child, ok := registryIdentity(t, f.st, registryChildCode)
		if !ok {
			t.Fatal("the first operation recorded no identity for the child")
		}
		checkRegistrySource(t, child, runService, "represented", registryChildName, f.seedAt, learnedAt)

		f.p.Clock.Advance(time.Hour)
		f.p.ResetRequests()
		release := f.p.Hold(http.MethodGet, "/api/auth/current-user")
		t.Cleanup(release)
		done := make(chan error, 1)
		go func() {
			_, err := runRegistryOp(t, f.c, registryChildCode)
			done <- err
		}()
		f.p.WaitRequest(t, http.MethodGet, "/api/auth/current-user")
		if err := f.c.Disable(runService, "admin"); err != nil {
			t.Fatalf("Disable returned an error: %v", err)
		}
		release()
		select {
		case err := <-done:
			if code := CodeOf(err); code != CodeNotConnected {
				t.Fatalf("the late operation gave code %q, want %q", code, CodeNotConnected)
			}
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("the late operation did not return after the service was disabled")
		}
		owner, ok = registryIdentity(t, f.st, registryOwnerCode)
		if !ok {
			t.Fatal("the stale reply dropped the owner identity")
		}
		if owner.LastSeen != learnedAt {
			t.Errorf("a stale reply advanced the owner last_seen to %d, want %d", owner.LastSeen, learnedAt)
		}
		child, ok = registryIdentity(t, f.st, registryChildCode)
		if !ok {
			t.Fatal("the stale reply dropped the child identity")
		}
		if child.LastSeen != learnedAt {
			t.Errorf("a stale reply advanced the child last_seen to %d, want %d", child.LastSeen, learnedAt)
		}
	})

	t.Run("late switch read-back", func(t *testing.T) {
		f := newRegistryTest(t)
		start := f.seedAt + 3600
		f.p.Clock.Advance(time.Hour)
		release := f.p.Hold(http.MethodPut, "/api/auth/current-user")
		t.Cleanup(release)
		done := make(chan error, 1)
		go func() {
			_, err := runRegistryOp(t, f.c, registryChildCode)
			done <- err
		}()
		f.p.WaitRequest(t, http.MethodPut, "/api/auth/current-user")
		owner, ok := registryIdentity(t, f.st, registryOwnerCode)
		if !ok {
			t.Fatal("the check before the switch recorded no identity for the owner")
		}
		if owner.LastSeen != start {
			t.Errorf("the check before the switch recorded last_seen %d, want %d", owner.LastSeen, start)
		}
		f.p.Clock.Advance(time.Hour)
		if err := f.c.Disable(runService, "admin"); err != nil {
			t.Fatalf("Disable returned an error: %v", err)
		}
		release()
		select {
		case err := <-done:
			if code := CodeOf(err); code != CodeNotConnected {
				t.Fatalf("the stale switch operation gave code %q, want %q", code, CodeNotConnected)
			}
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("the stale switch operation did not return after the service was disabled")
		}
		owner, ok = registryIdentity(t, f.st, registryOwnerCode)
		if !ok {
			t.Fatal("the stale read-back dropped the owner identity")
		}
		if owner.LastSeen != start {
			t.Errorf("a late switch read-back advanced the owner last_seen to %d, want %d", owner.LastSeen, start)
		}
		child, ok := registryIdentity(t, f.st, registryChildCode)
		if !ok {
			t.Fatal("the seeded child identity is missing")
		}
		if child.LastSeen != f.seedAt {
			t.Errorf("a late switch read-back advanced the child last_seen to %d, want %d", child.LastSeen, f.seedAt)
		}
	})
}

// cancelingCurrent is the test plugin whose Current cancels the operation's
// context right after the portal has answered: a reply that arrives as the
// operation is canceled must teach the registry nothing.
type cancelingCurrent struct {
	*testService
	cancel func()
}

func (s *cancelingCurrent) Current(ctx context.Context, c Client) (Actor, error) {
	actor, err := s.testService.Current(ctx, c)
	if err != nil {
		return Actor{}, err
	}
	if s.cancel != nil {
		s.cancel()
	}
	return actor, nil
}

// TestCanceledCurrentDoesNotLearn checks that a canceled Current response does
// not advance the registry last_seen.
func TestCanceledCurrentDoesNotLearn(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	p.SetTTL(48 * time.Hour)
	svc := &cancelingCurrent{testService: newTestService(p)}
	st := testStore(t)
	c := newTestCore(t, st, p, svc)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	now := p.Clock.Now()
	expires := now.Add(24 * time.Hour)
	cookies := []store.Cookie{{
		Name: "__Host-SESSION", Value: p.NewSession(registryOwnerCode),
		Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
		Expires: expires.Unix(),
	}}
	if err := c.adoptSession(runService, Actor{ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF"}, store.Session{
		Service: runService, UserAgent: DefaultUserAgent, Cookies: cookies,
		ExpiresAt: expires.Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
	}); err != nil {
		t.Fatalf("adopting a session: %v", err)
	}
	seedAt := now.Unix() - 100
	if err := st.ObservePerson(runService, registryOwnerCode, store.ActorRow{
		ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF",
		Switchable: "unknown", CheckedAt: seedAt,
	}, ""); err != nil {
		t.Fatalf("seeding the identity registry: %v", err)
	}
	p.Clock.Advance(time.Hour)
	s := testSvc(t, c)
	s.mu.Lock()
	sess, gen := s.sess, s.gen
	principal := *s.principal
	s.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.cancel = cancel

	subject, err := c.ensureSubject(ctx, s, sess, gen, principal, principal.ID)
	if err != nil {
		t.Fatalf("ensureSubject with a canceled reply returned an error: %v", err)
	}
	if subject.ID != registryOwnerCode {
		t.Fatal("ensureSubject did not return the verified principal")
	}
	owner, ok := registryIdentity(t, st, registryOwnerCode)
	if !ok {
		t.Fatal("the seeded principal identity is missing from the registry")
	}
	if owner.LastSeen != seedAt {
		t.Errorf("a canceled reply advanced the owner last_seen to %d, want %d", owner.LastSeen, seedAt)
	}
}

// TestRegistryStorageFailureStopsHandler checks that a failed registry write
// stops the operation before its handler runs and reports a storage failure.
func TestRegistryStorageFailureStopsHandler(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	st := testStore(t)
	c := newTestCore(t, st, p, newTestService(p))
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	now := p.Clock.Now()
	expires := now.Add(24 * time.Hour)
	cookies := []store.Cookie{{
		Name: "__Host-SESSION", Value: p.NewSession(registryOwnerCode),
		Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
		Expires: expires.Unix(),
	}}
	if err := c.adoptSession(runService, Actor{ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF"}, store.Session{
		Service: runService, UserAgent: DefaultUserAgent, Cookies: cookies,
		ExpiresAt: expires.Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
	}); err != nil {
		t.Fatalf("adopting a session: %v", err)
	}
	release := p.Hold(http.MethodGet, "/api/auth/current-user")
	t.Cleanup(release)
	done := make(chan struct{})
	var runErr error
	var fnRan bool
	go func() {
		_, _, runErr = c.Run(context.Background(), runService, "", RunHooks{},
			func(context.Context, *Op) (any, error) { fnRan = true; return "ok", nil })
		close(done)
	}()
	p.WaitRequest(t, http.MethodGet, "/api/auth/current-user")
	if err := st.Close(); err != nil {
		t.Fatalf("closing the store: %v", err)
	}
	release()
	select {
	case <-done:
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("the operation did not return after the store was closed")
	}
	if fnRan {
		t.Fatal("the handler ran although recording the verified subject failed")
	}
	if code := CodeOf(runErr); code != CodeStorage {
		t.Fatalf("the operation gave code %q, want %q", code, CodeStorage)
	}
}

// newIdentityTestWithTransport builds a connected identity test core whose
// transport is wrap(p.Transport()), with the actor cache seeded.
func newIdentityTestWithTransport(t *testing.T, wrap func(http.RoundTripper) http.RoundTripper) *execTest {
	t.Helper()
	p := fakeportal.New(t)
	st := testStore(t)
	opts := testCoreOptions(st, p, newTestService(p))
	opts.Transport = wrap(p.Transport())
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	connectSession(t, c, p)
	seedIdentityCache(t, st, p)
	p.ResetRequests()
	return &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: p.Clock.Now()}
}

// TestBlockedIdentityCheckKeepsCode checks that a Cloudflare block during an
// identity check, switch or read-back keeps the blocked code, while an
// ambiguous switch still flags the session and gives the incomplete error.
func TestBlockedIdentityCheckKeepsCode(t *testing.T) {
	blockedReply := func(r *http.Request) (*http.Response, error) {
		h := http.Header{}
		h.Set("Cf-Mitigated", "challenge")
		h.Set("Cf-Ray", "ray-identity-test")
		return runtimeReply(http.StatusForbidden, "application/json", []byte(`{}`), h), nil
	}

	t.Run("current", func(t *testing.T) {
		f := newIdentityTestWithTransport(t, func(base http.RoundTripper) http.RoundTripper {
			return roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Hostname() == "portal.test" && r.URL.Path == "/api/auth/current-user" {
					return blockedReply(r)
				}
				return base.RoundTrip(r)
			})
		})
		run := runAsIdentity(t, f, "", true)
		if CodeOf(run.err) != CodeBlocked {
			t.Fatalf("a blocked identity check gave code %q, want %q", CodeOf(run.err), CodeBlocked)
		}
		got := ""
		if run.err != nil {
			got = run.err.Error()
		}
		if got != wantBlockedErrText {
			t.Fatalf("a blocked identity check error text = %q, want %q", got, wantBlockedErrText)
		}
		if run.fnRan {
			t.Fatalf("the handler ran although the identity check was blocked")
		}
	})

	t.Run("read-back", func(t *testing.T) {
		var gets atomic.Int32
		f := newIdentityTestWithTransport(t, func(base http.RoundTripper) http.RoundTripper {
			return roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet && r.URL.Hostname() == "portal.test" &&
					r.URL.Path == "/api/auth/current-user" && gets.Add(1) == 2 {
					return blockedReply(r)
				}
				return base.RoundTrip(r)
			})
		})
		f.p.AddPerson(identityChildA, "Jaan Maasikas")
		f.p.AddChild(testPrincipalID, identityChildA)
		run := runAsIdentity(t, f, identityChildA, false)
		if CodeOf(run.err) != CodeBlocked {
			t.Fatalf("a blocked read-back gave code %q, want %q", CodeOf(run.err), CodeBlocked)
		}
		got := ""
		if run.err != nil {
			got = run.err.Error()
		}
		if got != wantBlockedErrText {
			t.Fatalf("a blocked read-back error text = %q, want %q", got, wantBlockedErrText)
		}
		if run.fnRan {
			t.Fatalf("the handler ran although the read-back was blocked")
		}
	})

	t.Run("non-ambiguous switch", func(t *testing.T) {
		f, scripted := newScriptedExecTest(t)
		scripted.scriptSwitch(switchStep{
			target: identityChildA,
			res:    SwitchProtocol,
			err:    Errf(CodeBlocked, "%s", wantBlockedMsg),
		})
		run := runAsIdentity(t, f, identityChildA, false)
		if CodeOf(run.err) != CodeBlocked {
			t.Fatalf("a blocked switch answer gave code %q, want %q", CodeOf(run.err), CodeBlocked)
		}
		got := ""
		if run.err != nil {
			got = run.err.Error()
		}
		if got != wantBlockedErrText {
			t.Fatalf("a blocked switch answer error text = %q, want %q", got, wantBlockedErrText)
		}
	})

	t.Run("ambiguous switch keeps blocked code and safeguard", func(t *testing.T) {
		f, scripted := newScriptedExecTest(t)
		scripted.scriptSwitch(switchStep{
			target: identityChildA,
			res:    SwitchAmbiguous,
			err:    Errf(CodeBlocked, "%s", wantBlockedMsg),
		})
		run := runAsIdentity(t, f, identityChildA, false)
		if CodeOf(run.err) != CodeBlocked {
			t.Fatalf("an ambiguous blocked switch gave code %q, want %q", CodeOf(run.err), CodeBlocked)
		}
		got := ""
		if run.err != nil {
			got = run.err.Error()
		}
		if got != wantBlockedErrText {
			t.Fatalf("an ambiguous blocked switch error text = %q, want %q", got, wantBlockedErrText)
		}
		if run.fnRan {
			t.Fatalf("the handler ran although an ambiguous switch was blocked")
		}
		if !unsettledOf(t, f) {
			t.Fatalf("an ambiguous blocked switch did not flag the session unsettled")
		}
	})
}

// selfOnlyService is the test plugin of a portal that only ever acts as the
// person who logged in: it implements SelfVerifier and has no IdentityService.
// VerifySelf answers with the scripted actor, so a test can change the person
// the portal claims without another request.
type selfOnlyService struct {
	*plainService

	mu       sync.Mutex
	current  Actor
	err      error
	calls    int
	verify   func(context.Context, Client) (Actor, error)
	liveness func(context.Context, Client) error
}

var _ SelfVerifier = (*selfOnlyService)(nil)

func newSelfOnlyService(p *fakeportal.Portal) *selfOnlyService {
	return &selfOnlyService{
		plainService: &plainService{inner: newTestService(p)},
		current:      wantPrincipal,
	}
}

func (s *selfOnlyService) VerifySelf(ctx context.Context, c Client) (Actor, error) {
	s.mu.Lock()
	s.calls++
	cur, err, hook := s.current, s.err, s.verify
	s.mu.Unlock()
	if hook != nil {
		return hook(ctx, c)
	}
	if err != nil {
		return Actor{}, err
	}
	return cur, nil
}

func (s *selfOnlyService) Liveness(ctx context.Context, c Client) (time.Time, error) {
	exp, err := s.plainService.Liveness(ctx, c)
	if err != nil {
		return time.Time{}, err
	}
	s.mu.Lock()
	hook := s.liveness
	s.mu.Unlock()
	if hook != nil {
		if herr := hook(ctx, c); herr != nil {
			return time.Time{}, herr
		}
	}
	return exp, nil
}

func (s *selfOnlyService) setVerify(fn func(context.Context, Client) (Actor, error)) {
	s.mu.Lock()
	s.verify = fn
	s.mu.Unlock()
}

func (s *selfOnlyService) setLivenessHook(fn func(context.Context, Client) error) {
	s.mu.Lock()
	s.liveness = fn
	s.mu.Unlock()
}

func (s *selfOnlyService) setSelf(actor Actor, err error) {
	s.mu.Lock()
	s.current, s.err = actor, err
	s.mu.Unlock()
}

func (s *selfOnlyService) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// newSelfOnlyTest builds a connected core around a self-only plugin with the
// canonical owner as its principal.
func newSelfOnlyTest(t *testing.T) (*execTest, *selfOnlyService) {
	t.Helper()
	p := fakeportal.New(t)
	st := testStore(t)
	def := newSelfOnlyService(p)
	c := newTestCore(t, st, p, def)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service returned an error")
	}
	connectSession(t, c, p)
	return &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: p.Clock.Now()}, def
}

// selfOtherID is the second person a self-only test uses. It is a stand-in and
// never appears in a failure message.
const selfOtherID = "P9"

// runSelfData runs one operation as the principal and reads the data route
// through its own client. It reports whether the handler ran.
func runSelfData(t *testing.T, f *execTest, actorID string) (ran bool, err error) {
	t.Helper()
	_, _, err = f.c.Run(context.Background(), runService, actorID, RunHooks{},
		func(ctx context.Context, op *Op) (any, error) {
			ran = true
			resp, derr := op.Client.Do(ctx, execDataRequest(op.Subject.ID))
			if derr != nil {
				return nil, derr
			}
			return resp.Status, nil
		})
	return ran, err
}

// TestChangedPatientNoHandler checks that a self-only portal verifies the
// current canonical owner before every operation, at completion and on
// recovery. A different person is quarantined before any handler or tool
// request runs, and the pinned owner stays.
func TestChangedPatientNoHandler(t *testing.T) {
	t.Run("before every tool", func(t *testing.T) {
		f, def := newSelfOnlyTest(t)
		f.p.SetData("/api/data", testPrincipalID, `{"result":[]}`)
		f.p.ResetRequests()

		ran, err := runSelfData(t, f, "")
		if err != nil {
			t.Fatalf("an operation as the verified owner returned code %q", CodeOf(err))
		}
		if !ran {
			t.Fatal("the handler did not run for the verified owner")
		}
		if got := len(dataRequests(f.p)); got != 1 {
			t.Fatalf("the first operation sent %d data request(s), want 1", got)
		}
		if def.callCount() != 1 {
			t.Fatalf("VerifySelf ran %d time(s) before the first tool, want once", def.callCount())
		}

		// A self-only portal has no other identities and no switch.
		ran, err = runSelfData(t, f, identityChildA)
		if CodeOf(err) != CodeActorRefused || ran {
			t.Fatalf("an operation as another identity gave code %q and ran=%v, want %q and no handler",
				CodeOf(err), ran, CodeActorRefused)
		}
		if got := len(dataRequests(f.p)); got != 1 {
			t.Fatalf("an operation as another identity sent a data request")
		}

		def.setSelf(Actor{ID: selfOtherID, Name: "Someone Else", Kind: "person", Relation: "SELF"}, nil)
		ran, err = runSelfData(t, f, "")
		if err == nil {
			t.Fatal("a changed patient returned no error")
		}
		if ran {
			t.Fatal("the handler ran after the portal resolved the session to a different person")
		}
		if got := len(dataRequests(f.p)); got != 1 {
			t.Fatalf("a changed patient sent %d data request(s), want none", got-1)
		}
		if got := def.callCount(); got != 2 {
			t.Fatalf("VerifySelf ran %d time(s), want one call before every tool", got)
		}
		if state := stateOf(f.s); state != StateNotConnected {
			t.Fatalf("a changed patient left the service in state %q, want %q", state, StateNotConnected)
		}
		if _, ok := storedRow(t, f.st); ok {
			t.Fatal("a changed patient left a stored session")
		}
		status, serr := f.c.Status(runService)
		if serr != nil {
			t.Fatalf("Status returned an error")
		}
		if status.Principal == nil || status.Principal.ID != testPrincipalID {
			t.Fatal("a changed patient did not preserve the pinned owner")
		}

		ran, err = runSelfData(t, f, "")
		if err == nil || ran {
			t.Fatalf("an operation after quarantine gave code %q and ran=%v, want a refusal and no handler",
				CodeOf(err), ran)
		}
		if got := len(dataRequests(f.p)); got != 1 {
			t.Fatalf("an operation after quarantine sent a data request")
		}
	})

	t.Run("at completion", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		st := testStore(t)
		def := newSelfOnlyService(p)
		def.setSelf(Actor{ID: selfOtherID, Name: "Someone Else", Kind: "person", Relation: "SELF"}, nil)
		c := newTestCore(t, st, p, def)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service returned an error")
		}
		s := testSvc(t, c)
		session := p.NewSession(testPrincipalID)
		deadline := p.Clock.Now().Add(LoginTimeout)
		attempt := startAttempt(t, s, "self-mismatch", deadline)
		published, _ := c.completePortalAttempt(context.Background(), s, attempt, portalJar(t, p, session), deadline)
		if published {
			t.Fatal("a completion whose current person differs from its proof published a session")
		}
		if attempt.view.State != loginStateFailed || attempt.view.Error != loginMsgNotCompleted {
			t.Fatalf("a mismatched completion ended in state %q with error %q, want %q and %q",
				attempt.view.State, attempt.view.Error, loginStateFailed, loginMsgNotCompleted)
		}
		if _, ok := storedRow(t, st); ok {
			t.Fatal("a mismatched completion stored a session")
		}
		if def.callCount() != 1 {
			t.Fatalf("VerifySelf ran %d time(s) at completion, want once", def.callCount())
		}
		if got := len(dataRequests(p)); got != 0 {
			t.Fatalf("a mismatched completion sent %d data request(s), want none", got)
		}
	})

	t.Run("on recovery", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		st := testStore(t)
		def := newSelfOnlyService(p)
		c1 := newTestCore(t, st, p, def)
		if err := c1.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service returned an error")
		}
		connectSession(t, c1, p)
		c1.Close()

		def.setSelf(Actor{ID: selfOtherID, Name: "Someone Else", Kind: "person", Relation: "SELF"}, nil)
		c2 := newTestCore(t, st, p, def)
		eventually(t, "the mismatched recovery was not quarantined", func() bool {
			status, err := c2.Status(runService)
			return err == nil && status.State == StateNotConnected
		})
		if _, ok := storedRow(t, st); ok {
			t.Fatal("a mismatched recovery left a stored session")
		}
		status, err := c2.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error")
		}
		if status.Principal == nil || status.Principal.ID != testPrincipalID {
			t.Fatal("a mismatched recovery did not preserve the pinned owner")
		}
		if def.callCount() == 0 {
			t.Fatal("recovery accepted the session without calling VerifySelf")
		}
		if got := len(dataRequests(p)); got != 0 {
			t.Fatalf("a mismatched recovery sent %d data request(s), want none", got)
		}
	})

	t.Run("conflicting self report on verifier error", func(t *testing.T) {
		f, def := newSelfOnlyTest(t)
		const marker = "MARKER-VERIFY-CONFLICT"
		def.setVerify(func(ctx context.Context, c Client) (Actor, error) {
			_ = ReportSelf(c, Actor{ID: testPrincipalID, Name: runPrincipalName, Kind: "person", Relation: "SELF"}, "")
			_ = ReportSelf(c, Actor{ID: selfOtherID, Name: "Someone Else", Kind: "person", Relation: "SELF"}, "")
			return Actor{}, Errf(CodeUpstream, "%s", marker)
		})
		f.p.ResetRequests()

		ran, err := runSelfData(t, f, "")
		if ran {
			t.Fatal("the handler ran after VerifySelf latched a conflicting self report")
		}
		if err == nil || err.Error() != "upstream_failure: reported identity does not match the principal" {
			t.Fatalf("a conflicting self report gave code %q, want the fixed identity conflict", CodeOf(err))
		}
		if state := stateOf(f.s); state != StateNotConnected {
			t.Fatalf("a conflicting self report left the service in state %q, want %q", state, StateNotConnected)
		}
		if _, ok := storedRow(t, f.st); ok {
			t.Fatal("a conflicting self report left a stored session")
		}
		if got := len(dataRequests(f.p)); got != 0 {
			t.Fatalf("a conflicting self report sent %d data request(s), want none", got)
		}
	})

	t.Run("liveness self conflict on recovery", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		st := testStore(t)
		def := newSelfOnlyService(p)
		def.setLivenessHook(func(ctx context.Context, c Client) error {
			_ = ReportSelf(c, Actor{ID: testPrincipalID, Name: runPrincipalName, Kind: "person", Relation: "SELF"}, "")
			_ = ReportSelf(c, Actor{ID: selfOtherID, Name: "Someone Else", Kind: "person", Relation: "SELF"}, "")
			return nil
		})
		c1 := newTestCore(t, st, p, def)
		if err := c1.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service returned an error")
		}
		connectSession(t, c1, p)
		c1.Close()

		c2 := newTestCore(t, st, p, def)
		eventually(t, "a conflicting liveness report was not quarantined", func() bool {
			status, err := c2.Status(runService)
			return err == nil && status.State == StateNotConnected
		})
		if _, ok := storedRow(t, st); ok {
			t.Fatal("a conflicting liveness report left a stored session")
		}
		status, err := c2.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error")
		}
		if status.Principal == nil || status.Principal.ID != testPrincipalID {
			t.Fatal("a conflicting liveness report did not preserve the pinned owner")
		}
	})

	t.Run("resource denial from verifier", func(t *testing.T) {
		f, def := newSelfOnlyTest(t)
		def.setVerify(func(context.Context, Client) (Actor, error) {
			return Actor{}, Errf(CodeResourceDenied, "MARKER-RESOURCE-DENIED")
		})
		f.p.ResetRequests()
		ran, err := runSelfData(t, f, "")
		if ran {
			t.Fatal("the handler ran after VerifySelf was resource-denied")
		}
		if err == nil || err.Error() != "resource_denied: the portal refused this request" {
			t.Fatalf("a resource-denied VerifySelf gave code %q, want the sanitized %q",
				CodeOf(err), CodeResourceDenied)
		}
		if got := len(dataRequests(f.p)); got != 0 {
			t.Fatalf("a resource-denied VerifySelf sent %d data request(s), want none", got)
		}
	})

	t.Run("recovery does not publish past expiry after VerifySelf", func(t *testing.T) {
		p := fakeportal.New(t)
		p.SetTTL(5 * time.Second)
		st := testStore(t)
		def := newSelfOnlyService(p)
		now := p.Clock.Now()
		recoverySession(t, st, p, now.Add(time.Hour), time.Time{})
		def.setVerify(func(ctx context.Context, c Client) (Actor, error) {
			p.Clock.Advance(6 * time.Second)
			return wantPrincipal, nil
		})

		opts := testCoreOptions(st, p, def)
		if policies := testLoginPoliciesFor(def); policies != nil {
			opts.Policies = policies
		}
		c, err := New(opts)
		if err != nil {
			t.Fatalf("New returned an error: %v", err)
		}
		t.Cleanup(c.Close)
		s := testSvc(t, c)
		row, err := st.LoadSession(runService)
		if err != nil {
			t.Fatalf("LoadSession returned an error: %v", err)
		}
		s.gen++
		sess, err := c.sessionFromStored(s.gen, row, now, s.policy)
		if err != nil {
			t.Fatalf("sessionFromStored returned an error: %v", err)
		}
		s.mu.Lock()
		s.principal = &Actor{ID: testPrincipalID, Name: runPrincipalName, Kind: "person"}
		s.sess = sess
		s.state = StateRecovering
		s.needRecover = true
		gen := s.gen
		s.mu.Unlock()

		c.recover(s, sess, gen)
		if state := stateOf(s); state == StateConnected {
			t.Fatal("recovery published a session whose expiry passed while VerifySelf ran")
		}
		if _, ok := storedRow(t, st); ok {
			t.Fatal("recovery left a stored session whose expiry passed while VerifySelf ran")
		}
	})
}

// representedPrincipalService connects the self-only plugin but reports a
// represented principal from CompleteLogin.
type representedPrincipalService struct {
	*selfOnlyService
}

func (s *representedPrincipalService) CompleteLogin(ctx context.Context, c Client) (Actor, time.Time, error) {
	actor, exp, err := s.selfOnlyService.CompleteLogin(ctx, c)
	if err != nil {
		return Actor{}, time.Time{}, err
	}
	actor.Relation = "CHILD1"
	return actor, exp, nil
}

// dualIdentityService is the ambiguous plugin that declares both identity
// strategies: an IdentityService and a SelfVerifier.
type dualIdentityService struct {
	*testService
	calls int
}

var _ SelfVerifier = (*dualIdentityService)(nil)

func (s *dualIdentityService) VerifySelf(context.Context, Client) (Actor, error) {
	s.calls++
	return wantPrincipal, nil
}

// TestAmbiguousOwnerRefused checks that a provider cannot combine the two
// identity strategies and that a self-only portal refuses a mixed or empty
// role instead of trusting it.
func TestAmbiguousOwnerRefused(t *testing.T) {
	t.Run("dual identity strategies", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		def := &dualIdentityService{testService: newTestService(p)}
		c := newTestCore(t, st, p, def)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service returned an error")
		}
		connectSession(t, c, p)
		f := &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: p.Clock.Now()}
		f.p.ResetRequests()

		ran, err := runSelfData(t, f, "")
		if err == nil || err.Error() != "upstream_failure: service declares two identity strategies" {
			t.Fatalf("a service with two identity strategies gave code %q, want the fixed refusal", CodeOf(err))
		}
		if ran {
			t.Fatal("the handler ran for a service with two identity strategies")
		}
		if got := len(dataRequests(p)); got != 0 {
			t.Fatalf("a service with two identity strategies sent %d data request(s), want none", got)
		}
	})

	t.Run("represented principal at completion", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		st := testStore(t)
		def := &representedPrincipalService{selfOnlyService: newSelfOnlyService(p)}
		c := newTestCore(t, st, p, def)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service returned an error")
		}
		s := testSvc(t, c)
		session := p.NewSession(testPrincipalID)
		deadline := p.Clock.Now().Add(LoginTimeout)
		attempt := startAttempt(t, s, "represented-principal", deadline)
		published, _ := c.completePortalAttempt(context.Background(), s, attempt, portalJar(t, p, session), deadline)
		if published {
			t.Fatal("a completion whose principal is a represented role published a session")
		}
		if attempt.view.State != loginStateFailed || attempt.view.Error != loginMsgNotCompleted {
			t.Fatalf("a represented principal ended in state %q with error %q, want the fixed failure",
				attempt.view.State, attempt.view.Error)
		}
		if _, ok := storedRow(t, st); ok {
			t.Fatal("a represented principal stored a session")
		}
	})

	mixed := []struct {
		name  string
		actor Actor
	}{
		{"company", Actor{ID: testPrincipalID, Name: "Example OÜ", Kind: "company", Relation: "SELF"}},
		{"represented role", Actor{ID: testPrincipalID, Name: runPrincipalName, Kind: "person", Relation: "CHILD1"}},
		{"empty person", Actor{Name: runPrincipalName, Kind: "person", Relation: "SELF"}},
	}
	for _, tc := range mixed {
		t.Run(tc.name, func(t *testing.T) {
			f, def := newSelfOnlyTest(t)
			def.setSelf(tc.actor, nil)
			f.p.ResetRequests()

			ran, err := runSelfData(t, f, "")
			if err == nil || err.Error() != "upstream_failure: identity could not be verified" {
				t.Fatalf("a mixed role gave code %q, want the fixed verification refusal", CodeOf(err))
			}
			if ran {
				t.Fatal("the handler ran for a mixed role")
			}
			if got := len(dataRequests(f.p)); got != 0 {
				t.Fatalf("a mixed role sent %d data request(s), want none", got)
			}
			if state := stateOf(f.s); state != StateNotConnected {
				t.Fatalf("a mixed role left the service in state %q, want %q", state, StateNotConnected)
			}
			status, serr := f.c.Status(runService)
			if serr != nil {
				t.Fatalf("Status returned an error")
			}
			if status.Principal == nil || status.Principal.ID != testPrincipalID {
				t.Fatal("a mixed role did not preserve the pinned owner")
			}
		})
	}
}

// TestRepresentationStillSwitches checks that a portal with an IdentityService
// keeps its representation flow: after recovery it still lists the child and
// switches to it before reading data.
func TestRepresentationStillSwitches(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	p.AddPerson(identityChildA, "Jaan Maasikas")
	p.AddChild(testPrincipalID, identityChildA)
	p.SetData("/api/data", identityChildA, `{"result":[]}`)
	def := newTestService(p)

	c1 := newTestCore(t, st, p, def)
	if err := c1.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service returned an error")
	}
	connectSession(t, c1, p)
	c1.Close()

	c2 := newTestCore(t, st, p, def)
	eventually(t, "the recovered service did not discover its identities", func() bool {
		status, err := c2.Status(runService)
		if err != nil || status.State != StateConnected {
			return false
		}
		actors, aerr := c2.Actors(runService)
		return aerr == nil && len(actors) == 2
	})
	p.ResetRequests()

	ran, result, subject, err := runRepresentation(t, c2)
	if err != nil {
		t.Fatalf("an operation as a represented child gave code %q", CodeOf(err))
	}
	if !ran || result != http.StatusOK {
		t.Fatalf("the child's handler ran=%v result=%v, want a successful read", ran, result)
	}
	if subject.ID != identityChildA {
		t.Fatal("the operation did not return the represented child as subject")
	}
	want := []string{
		"GET /api/auth/current-user",
		"PUT /api/auth/current-user",
		"GET /api/auth/current-user",
		"GET /api/data",
	}
	if got := requestLog(p); !reflect.DeepEqual(got, want) {
		t.Fatalf("the represented operation sent %v, want the identity check, switch, read-back and data", got)
	}
}

// runRepresentation runs one operation as the child of the principal and reads
// the data route.
func runRepresentation(t *testing.T, c *Core) (ran bool, result any, subject Actor, err error) {
	t.Helper()
	result, subject, err = c.Run(context.Background(), runService, identityChildA, RunHooks{},
		func(ctx context.Context, op *Op) (any, error) {
			ran = true
			resp, derr := op.Client.Do(ctx, execDataRequest(op.Subject.ID))
			if derr != nil {
				return nil, derr
			}
			return resp.Status, nil
		})
	return ran, result, subject, err
}

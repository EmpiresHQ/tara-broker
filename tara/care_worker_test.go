package tara

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// careWaitTimeout bounds the real-time waits of the care worker tests on
// channels; the injected fake clock is never advanced by a wait.
const careWaitTimeout = fakeportal.WaitLimit

// careCall is the snapshot of one ReadCare callback: who it acted as and the
// clock time the core supplied.
type careCall struct {
	principal Actor
	subject   Actor
	now       time.Time
}

// careWorkerPlugin is the synthetic CareSource the worker tests use. It makes
// the one practitioner GET through the scoped client and returns the
// observation a test asks for.
type careWorkerPlugin struct {
	*testService
	mu          sync.Mutex
	reads       int
	hook        func(context.Context, *Op) (CareData, error)
	currentHook func(context.Context, Client) (Actor, error)
	switchHook  func(context.Context, Client, string) (SwitchResult, error)
	last        *careCall
}

var _ CareSource = (*careWorkerPlugin)(nil)

func (s *careWorkerPlugin) Endpoints() []Endpoint {
	return append(s.testService.Endpoints(), Endpoint{
		Name: "practitioner", Method: "GET", Path: "/api/settings/practitioner",
	})
}

func (s *careWorkerPlugin) ReadCare(ctx context.Context, op *Op) (CareData, error) {
	s.mu.Lock()
	s.reads++
	hook := s.hook
	if op != nil {
		s.last = &careCall{principal: op.Principal, subject: op.Subject, now: op.Now}
	}
	s.mu.Unlock()
	if hook != nil {
		return hook(ctx, op)
	}
	return careWorkerGET(ctx, op, careTestData())
}

func (s *careWorkerPlugin) setHook(fn func(context.Context, *Op) (CareData, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hook = fn
}

func (s *careWorkerPlugin) setCurrentHook(fn func(context.Context, Client) (Actor, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.currentHook = fn
}

func (s *careWorkerPlugin) setSwitchHook(fn func(context.Context, Client, string) (SwitchResult, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.switchHook = fn
}

func (s *careWorkerPlugin) Current(ctx context.Context, c Client) (Actor, error) {
	s.mu.Lock()
	hook := s.currentHook
	s.mu.Unlock()
	if hook != nil {
		return hook(ctx, c)
	}
	return s.testService.Current(ctx, c)
}

func (s *careWorkerPlugin) Switch(ctx context.Context, c Client, id string) (SwitchResult, error) {
	s.mu.Lock()
	hook := s.switchHook
	s.mu.Unlock()
	if hook != nil {
		return hook(ctx, c, id)
	}
	return s.testService.Switch(ctx, c, id)
}

// waitCareSignal waits for one of the test's channel signals within the short
// real-time bound.
func waitCareSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(careWaitTimeout):
		t.Fatalf("%s did not happen in time", what)
	}
}

// careWorkerCheckNoPanic runs a care check on its own goroutine and fails the
// test on assertion if a plugin panic escapes it.
func careWorkerCheckNoPanic(t *testing.T, fn func() error) (err error) {
	t.Helper()
	done := make(chan struct{})
	panicked := false
	go func() {
		defer close(done)
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		err = fn()
	}()
	select {
	case <-done:
	case <-time.After(careWaitTimeout):
		t.Fatal("the care check did not finish in time")
	}
	if panicked {
		t.Fatal("a plugin panic escaped the care worker")
	}
	return err
}

func (s *careWorkerPlugin) readCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

func (s *careWorkerPlugin) lastCall() (careCall, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.last == nil {
		return careCall{}, false
	}
	return *s.last, true
}

// careWorkerGET performs the one synthetic practitioner GET for the verified
// subject and returns data when the portal answered 200.
func careWorkerGET(ctx context.Context, op *Op, data CareData) (CareData, error) {
	resp, err := op.Client.Do(ctx, Request{
		Endpoint: "practitioner",
		Header:   http.Header{"x-upp-personal-code": []string{op.Subject.ID}},
	})
	if err != nil {
		return CareData{}, err
	}
	if resp.Status != http.StatusOK {
		return CareData{}, Errf(CodeUpstream, "practitioner read failed")
	}
	return data, nil
}

// careWorkerEnv is one connected care-source core with an enrolled owner, one
// cached child and a clean fake request log.
type careWorkerEnv struct {
	c           *Core
	p           *fakeportal.Portal
	st          *store.Store
	def         *careWorkerPlugin
	s           *svc
	now         time.Time
	nowUnix     int64
	ownerPerson int64
	childPerson int64
	gen         uint64
}

func newCareWorkerEnv(t *testing.T) *careWorkerEnv {
	t.Helper()
	return newCareWorkerEnvWithLogger(t, nil)
}

func newCareWorkerEnvWithLogger(t *testing.T, logger *slog.Logger) *careWorkerEnv {
	t.Helper()
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	p.AddPerson(registryChildCode, registryChildName)
	p.AddChild(registryOwnerCode, registryChildCode)
	p.SetTTL(48 * time.Hour)
	st := testStore(t)
	def := &careWorkerPlugin{testService: newTestService(p)}

	opts := testCoreOptions(st, p, def)
	if logger != nil {
		opts.Logger = logger
	}
	if policies := testLoginPoliciesFor(def); policies != nil {
		opts.Policies = policies
	}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error")
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error")
	}
	t.Cleanup(c.Close)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the care test service returned an error")
	}
	adoptCareSession(t, c, p, runService, true)

	now := p.Clock.Now()
	rows := []store.ActorRow{
		{ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: now.Unix()},
		{ID: registryChildCode, Name: registryChildName, Kind: "person", Relation: "CHILD1", Switchable: "unknown", CheckedAt: now.Unix()},
	}
	if err := st.ReplaceActors(runService, registryOwnerCode, rows); err != nil {
		t.Fatalf("seeding the care actor cache returned an error")
	}
	ownerPerson, err := st.LoginPerson(runService, registryOwnerCode)
	if err != nil {
		t.Fatalf("resolving the owner person reference returned an error")
	}
	child, err := st.KnownIdentity(registryChildCode)
	if err != nil {
		t.Fatalf("resolving the child person reference returned an error")
	}
	s := testSvc(t, c)
	s.mu.Lock()
	gen := s.gen
	s.mu.Unlock()
	p.ResetRequests()
	return &careWorkerEnv{
		c: c, p: p, st: st, def: def, s: s,
		now: now, nowUnix: now.Unix(),
		ownerPerson: ownerPerson, childPerson: child.PersonID,
		gen: gen,
	}
}

// careRequestLines renders the portal request log as method and path only.
func careRequestLines(recs []fakeportal.Recorded) []string {
	out := make([]string, len(recs))
	for i, rec := range recs {
		out[i] = rec.Method + " " + rec.Path
	}
	return out
}

func wantCareRequestLines(t *testing.T, got []fakeportal.Recorded, want []string) {
	t.Helper()
	lines := careRequestLines(got)
	if !reflect.DeepEqual(lines, want) {
		t.Fatalf("portal requests are %v, want %v", lines, want)
	}
}

func countCarePath(recs []fakeportal.Recorded, path string) int {
	n := 0
	for _, rec := range recs {
		if rec.Path == path {
			n++
		}
	}
	return n
}

// wantCareError asserts the code and fixed text of a care worker error
// without printing an arbitrary plugin message.
func wantCareError(t *testing.T, err error, wantText string, wantCode Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("the care check returned no error, want %q", wantText)
	}
	if CodeOf(err) != wantCode {
		t.Fatalf("the care check gave code %q, want %q", CodeOf(err), wantCode)
	}
	if err.Error() != wantText {
		t.Fatalf("the care check gave the wrong error, want %q", wantText)
	}
}

func wantNoCare(t *testing.T, st *store.Store, personIDs ...int64) {
	t.Helper()
	for _, id := range personIDs {
		page := careHistoryPage(t, st, id)
		if page.Current != nil || len(page.Previous) != 0 {
			t.Fatal("a care record was stored for an actor that must have none")
		}
	}
}

// wantCareData asserts a stored record matches data, at, source and person
// without echoing any identity or care value in failure messages.
func wantCareData(t *testing.T, page store.CarePage, at int64, personID int64, data CareData) store.CareRecord {
	t.Helper()
	if page.Current == nil {
		t.Fatal("care history has no current record")
	}
	got := *page.Current
	if got.Source != runService {
		t.Error("care record source does not match")
	}
	if got.PersonID != personID {
		t.Error("care record person reference does not match")
	}
	if got.GPCode != data.GPCode {
		t.Error("care record GP code does not match")
	}
	if got.GPName != data.GPName {
		t.Error("care record GP name does not match")
	}
	if got.GPList != data.GPList {
		t.Error("care record GP list does not match")
	}
	if got.PracticeReg != data.PracticeReg {
		t.Error("care record practice registration does not match")
	}
	if got.PracticeName != data.PracticeName {
		t.Error("care record practice name does not match")
	}
	if got.PlatformCode != data.PlatformCode {
		t.Error("care record platform code does not match")
	}
	if got.PlatformName != data.PlatformName {
		t.Error("care record platform name does not match")
	}
	if got.PlatformHost != data.PlatformHost {
		t.Error("care record platform host does not match")
	}
	if got.ValidFrom != at || got.LastCheckedAt != at || got.FirstSeen != at || got.LastSeen != at {
		t.Error("care record times do not match the injected check time")
	}
	if got.CheckSeq != 1 {
		t.Error("care record check sequence does not match a first observation")
	}
	if got.ValidTo != nil || got.ChangedAt != nil || got.StaleHint {
		t.Error("care record has unexpected validity, change or hint flags")
	}
	return got
}

func careSwitchable(t *testing.T, st *store.Store, actorID string) Switchable {
	t.Helper()
	rows, err := st.ListActors(runService, registryOwnerCode)
	if err != nil {
		t.Fatalf("ListActors returned an error")
	}
	for _, row := range rows {
		if row.ID == actorID {
			return Switchable(row.Switchable)
		}
	}
	t.Fatal("the actor is missing from the cache")
	return ""
}

func careSessionCookie(t *testing.T, st *store.Store) store.Cookie {
	t.Helper()
	sess, err := st.LoadSession(runService)
	if err != nil {
		t.Fatalf("LoadSession returned an error")
	}
	for _, c := range sess.Cookies {
		if c.Name == "__Host-SESSION" {
			return c
		}
	}
	t.Fatal("the stored session has no portal session cookie")
	return store.Cookie{}
}

// careAuditRows returns every care-check maintenance audit row.
func careAuditRows(t *testing.T, st *store.Store) []store.AuditRow {
	t.Helper()
	rows, err := st.AuditList(0, 200)
	if err != nil {
		t.Fatalf("AuditList returned an error")
	}
	var out []store.AuditRow
	for _, row := range rows {
		if row.Tool == "care-check" {
			out = append(out, row)
		}
	}
	return out
}

func careAuditOutcome(rows []store.AuditRow, outcome string) (store.AuditRow, bool) {
	for _, row := range rows {
		if row.Outcome == outcome {
			return row, true
		}
	}
	return store.AuditRow{}, false
}

// TestCareWorkerChild checks that one child lookup switches the session, reads
// the actual identity back, makes exactly one practitioner GET as the child,
// stores the observation under the child, persists cookies and leaves the
// session for the next operation to recheck.
func TestCareWorkerChild(t *testing.T) {
	env := newCareWorkerEnv(t)
	env.p.SetCookieNext("GET", "/api/settings/practitioner", &http.Cookie{
		Name: "flavour", Value: "vanilla", Path: "/", MaxAge: 3600,
	})

	if err := env.c.careWorkerCheck(env.s, env.gen, registryChildCode); err != nil {
		t.Fatalf("the child care check gave code %q, want none", CodeOf(err))
	}
	if got := env.def.readCount(); got != 1 {
		t.Fatalf("the care source was read %d time(s), want 1", got)
	}
	call, ok := env.def.lastCall()
	if !ok {
		t.Fatal("the care source was never called")
	}
	if call.principal.ID != registryOwnerCode {
		t.Error("the care source did not get the service principal")
	}
	if call.subject.ID != registryChildCode {
		t.Error("the care source did not get the verified child as subject")
	}
	if !call.now.Equal(env.now) {
		t.Error("the care source did not get the injected clock time")
	}

	reqs := env.p.Requests()
	wantCareRequestLines(t, reqs, []string{
		"GET /api/auth/current-user",
		"PUT /api/auth/current-user",
		"GET /api/auth/current-user",
		"GET /api/settings/practitioner",
	})
	if got := countCarePath(reqs, "/api/settings/practitioner"); got != 1 {
		t.Fatalf("practitioner GET count = %d, want 1", got)
	}
	last := reqs[len(reqs)-1]
	if last.Header.Get("x-upp-personal-code") != registryChildCode {
		t.Error("the practitioner GET did not carry the verified child's header")
	}

	childPage := careHistoryPage(t, env.st, env.childPerson)
	wantCareData(t, childPage, env.nowUnix, env.childPerson, careTestData())
	ownerPage := careHistoryPage(t, env.st, env.ownerPerson)
	if ownerPage.Current != nil || len(ownerPage.Previous) != 0 {
		t.Fatal("the child care check stored a record under the owner")
	}
	if got := careSwitchable(t, env.st, registryChildCode); got != SwitchYes {
		t.Fatalf("the child switch state is %q, want %q", got, SwitchYes)
	}

	sess, err := env.st.LoadSession(runService)
	if err != nil {
		t.Fatalf("LoadSession returned an error")
	}
	foundCookie := false
	for _, c := range sess.Cookies {
		if c.Name != "flavour" {
			continue
		}
		foundCookie = true
		if c.Value != "vanilla" {
			t.Error("the stored cookie does not hold the value the portal set")
		}
	}
	if !foundCookie {
		t.Error("the cookie set during the care check was not persisted")
	}

	cookie := careSessionCookie(t, env.st)
	if env.p.Subject(cookie.Value) != registryChildCode {
		t.Error("the care check did not leave the session on the verified child")
	}

	// The next operation rechecks the actual subject through the existing
	// policy instead of trusting the care check's subject.
	env.p.ResetRequests()
	_, subject, err := env.c.Run(context.Background(), runService, "", RunHooks{},
		func(context.Context, *Op) (any, error) { return "ok", nil })
	if err != nil {
		t.Fatalf("the next operation returned code %q, want none", CodeOf(err))
	}
	if subject.ID != registryOwnerCode {
		t.Error("the next operation did not act as the principal")
	}
	wantCareRequestLines(t, env.p.Requests(), []string{
		"GET /api/auth/current-user",
		"PUT /api/auth/current-user",
		"GET /api/auth/current-user",
	})
	if env.p.Subject(cookie.Value) != registryOwnerCode {
		t.Error("the next operation did not switch the session back to the principal")
	}
}

// TestCareWorkerRefusal checks that a refused actor, an unknown actor, a
// denied switch and a refused request never lead to a data request, and that
// 401/403 answers are decided by the normal expiry confirmation.
func TestCareWorkerRefusal(t *testing.T) {
	t.Run("cached refusal sends nothing", func(t *testing.T) {
		env := newCareWorkerEnv(t)
		if err := env.st.SetSwitchable(runService, registryOwnerCode, registryChildCode, "no", env.nowUnix); err != nil {
			t.Fatalf("SetSwitchable returned an error")
		}
		env.p.ResetRequests()
		err := env.c.careWorkerCheck(env.s, env.gen, registryChildCode)
		wantCareError(t, err, "actor_refused: the portal does not allow acting as this identity", CodeActorRefused)
		if got := env.def.readCount(); got != 0 {
			t.Fatalf("the care source was read %d time(s), want 0", got)
		}
		if got := len(env.p.Requests()); got != 0 {
			t.Fatalf("the portal received %d request(s), want none", got)
		}
		wantNoCare(t, env.st, env.ownerPerson, env.childPerson)
	})

	t.Run("stale generation sends nothing", func(t *testing.T) {
		env := newCareWorkerEnv(t)
		err := env.c.careWorkerCheck(env.s, env.gen-1, "")
		wantCareError(t, err, "not_connected: session changed", CodeNotConnected)
		if got := env.def.readCount(); got != 0 {
			t.Fatalf("the care source was read %d time(s), want 0", got)
		}
		if got := len(env.p.Requests()); got != 0 {
			t.Fatalf("the portal received %d request(s), want none", got)
		}
		wantNoCare(t, env.st, env.ownerPerson, env.childPerson)
	})

	t.Run("unsettled session sends nothing", func(t *testing.T) {
		env := newCareWorkerEnv(t)
		env.s.mu.Lock()
		if env.s.sess == nil {
			env.s.mu.Unlock()
			t.Fatal("the care test service has no live session")
		}
		env.s.sess.unsettledSince = env.now
		env.s.mu.Unlock()
		err := env.c.careWorkerCheck(env.s, env.gen, "")
		wantCareError(t, err, "upstream_failure: identity is not settled", CodeUpstream)
		if got := env.def.readCount(); got != 0 {
			t.Fatalf("the care source was read %d time(s), want 0", got)
		}
		if got := len(env.p.Requests()); got != 0 {
			t.Fatalf("the portal received %d request(s), want none", got)
		}
		wantNoCare(t, env.st, env.ownerPerson, env.childPerson)
	})

	t.Run("unknown actor sends nothing", func(t *testing.T) {
		env := newCareWorkerEnv(t)
		err := env.c.careWorkerCheck(env.s, env.gen, "UNKNOWN-SYNTHETIC-ACTOR")
		wantCareError(t, err, "actor_refused: unknown actor", CodeActorRefused)
		if got := env.def.readCount(); got != 0 {
			t.Fatalf("the care source was read %d time(s), want 0", got)
		}
		if got := len(env.p.Requests()); got != 0 {
			t.Fatalf("the portal received %d request(s), want none", got)
		}
		wantNoCare(t, env.st, env.ownerPerson, env.childPerson)
	})

	t.Run("portal denies the switch", func(t *testing.T) {
		env := newCareWorkerEnv(t)
		env.p.FailNext("PUT", "/api/auth/current-user", http.StatusNotFound, "")
		env.p.ResetRequests()
		err := env.c.careWorkerCheck(env.s, env.gen, registryChildCode)
		wantCareError(t, err, "actor_refused: the portal does not allow acting as this identity", CodeActorRefused)
		if got := env.def.readCount(); got != 0 {
			t.Fatalf("the care source was read %d time(s), want 0", got)
		}
		reqs := env.p.Requests()
		wantCareRequestLines(t, reqs, []string{
			"GET /api/auth/current-user",
			"PUT /api/auth/current-user",
			"GET /api/auth/current-user",
		})
		if got := countCarePath(reqs, "/api/settings/practitioner"); got != 0 {
			t.Fatalf("a data request was sent after the portal denied the switch")
		}
		if got := careSwitchable(t, env.st, registryChildCode); got != SwitchNo {
			t.Fatalf("the refused child switch state is %q, want %q", got, SwitchNo)
		}
		wantNoCare(t, env.st, env.ownerPerson, env.childPerson)
	})

	t.Run("forbidden current user confirms expiry", func(t *testing.T) {
		env := newCareWorkerEnv(t)
		env.p.FailNext("GET", "/api/auth/current-user", http.StatusForbidden, "")
		env.p.ResetRequests()
		err := env.c.careWorkerCheck(env.s, env.gen, "")
		wantCareError(t, err, "resource_denied: the portal refused this request", CodeResourceDenied)
		if got := env.def.readCount(); got != 0 {
			t.Fatalf("the care source was read %d time(s), want 0", got)
		}
		wantCareRequestLines(t, env.p.Requests(), []string{
			"GET /api/auth/current-user",
			"GET /sso/token-info",
		})
		if stateOf(env.s) != StateConnected {
			t.Error("a live session was ended by a resource refusal")
		}
		wantNoCare(t, env.st, env.ownerPerson, env.childPerson)
	})

	t.Run("dead session expires without data", func(t *testing.T) {
		env := newCareWorkerEnv(t)
		env.p.FailNext("GET", "/api/auth/current-user", http.StatusForbidden, "")
		env.p.FailNext("GET", "/sso/token-info", http.StatusUnauthorized, "")
		env.p.ResetRequests()
		err := env.c.careWorkerCheck(env.s, env.gen, "")
		wantCareError(t, err, "not_connected: session expired", CodeNotConnected)
		if got := env.def.readCount(); got != 0 {
			t.Fatalf("the care source was read %d time(s), want 0", got)
		}
		wantCareRequestLines(t, env.p.Requests(), []string{
			"GET /api/auth/current-user",
			"GET /sso/token-info",
		})
		if stateOf(env.s) != StateNotConnected {
			t.Error("a dead session stayed connected")
		}
		wantNoCare(t, env.st, env.ownerPerson, env.childPerson)
		rows := careAuditRows(t, env.st)
		if len(rows) != 1 {
			t.Fatalf("the confirmed expiry wrote %d audit rows, want exactly 1", len(rows))
		}
		if rows[0].Outcome != "not_connected" {
			t.Fatalf("the confirmed expiry audit outcome is %q, want %q", rows[0].Outcome, "not_connected")
		}
	})

	t.Run("panic in current is contained", func(t *testing.T) {
		env := newCareWorkerEnv(t)
		env.def.setCurrentHook(func(context.Context, Client) (Actor, error) {
			panic("synthetic current panic")
		})
		err := careWorkerCheckNoPanic(t, func() error {
			return env.c.careWorkerCheck(env.s, env.gen, "")
		})
		wantCareError(t, err, "upstream_failure: internal error", CodeUpstream)
		if got := env.def.readCount(); got != 0 {
			t.Fatalf("the care source was read %d time(s), want 0", got)
		}
		if got := len(env.p.Requests()); got != 0 {
			t.Fatalf("the portal received %d request(s), want none", got)
		}
		wantNoCare(t, env.st, env.ownerPerson, env.childPerson)
	})

	t.Run("panic in switch is contained", func(t *testing.T) {
		env := newCareWorkerEnv(t)
		env.def.setSwitchHook(func(context.Context, Client, string) (SwitchResult, error) {
			panic("synthetic switch panic")
		})
		err := careWorkerCheckNoPanic(t, func() error {
			return env.c.careWorkerCheck(env.s, env.gen, registryChildCode)
		})
		wantCareError(t, err, "upstream_failure: internal error", CodeUpstream)
		if got := env.def.readCount(); got != 0 {
			t.Fatalf("the care source was read %d time(s), want 0", got)
		}
		wantCareRequestLines(t, env.p.Requests(), []string{"GET /api/auth/current-user"})
		wantNoCare(t, env.st, env.ownerPerson, env.childPerson)
	})

	t.Run("late refusal after disable skips expiry confirmation", func(t *testing.T) {
		env := newCareWorkerEnv(t)
		started := make(chan struct{})
		release := make(chan struct{})
		env.def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
			if _, err := careWorkerGET(ctx, op, careTestData()); err != nil {
				return CareData{}, err
			}
			close(started)
			<-release
			return CareData{}, ErrMaybeExpired
		})
		errc := make(chan error, 1)
		go func() { errc <- env.c.careWorkerCheck(env.s, env.gen, "") }()
		waitCareSignal(t, started, "the care read start")
		if err := env.c.Disable(runService, "admin"); err != nil {
			close(release)
			t.Fatalf("Disable returned an error")
		}
		close(release)
		var err error
		select {
		case err = <-errc:
		case <-time.After(careWaitTimeout):
			t.Fatal("the care check did not finish in time")
		}
		wantCareError(t, err, "not_connected: session changed", CodeNotConnected)
		reqs := env.p.Requests()
		wantCareRequestLines(t, reqs, []string{
			"GET /api/auth/current-user",
			"GET /api/settings/practitioner",
		})
		if got := countCarePath(reqs, "/sso/token-info"); got != 0 {
			t.Fatalf("a stale refusal made %d session check request(s), want none", got)
		}
		wantNoCare(t, env.st, env.ownerPerson, env.childPerson)
		if got := len(careAuditRows(t, env.st)); got != 0 {
			t.Fatalf("the externally canceled lookup wrote %d audit rows, want none", got)
		}
	})

	t.Run("late refusal after shutdown skips expiry confirmation", func(t *testing.T) {
		env := newCareWorkerEnv(t)
		started := make(chan struct{})
		release := make(chan struct{})
		env.def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
			if _, err := careWorkerGET(ctx, op, careTestData()); err != nil {
				return CareData{}, err
			}
			close(started)
			<-release
			return CareData{}, ErrMaybeExpired
		})
		errc := make(chan error, 1)
		go func() { errc <- env.c.careWorkerCheck(env.s, env.gen, "") }()
		waitCareSignal(t, started, "the care read start")
		closeAdmission(env.s, Errf(CodeNotConnected, "shutting down"))
		close(release)
		var err error
		select {
		case err = <-errc:
		case <-time.After(careWaitTimeout):
			t.Fatal("the care check did not finish in time")
		}
		wantCareError(t, err, "not_connected: shutting down", CodeNotConnected)
		reqs := env.p.Requests()
		wantCareRequestLines(t, reqs, []string{
			"GET /api/auth/current-user",
			"GET /api/settings/practitioner",
		})
		if got := countCarePath(reqs, "/sso/token-info"); got != 0 {
			t.Fatalf("a stale refusal made %d session check request(s), want none", got)
		}
		wantNoCare(t, env.st, env.ownerPerson, env.childPerson)
		if got := len(careAuditRows(t, env.st)); got != 0 {
			t.Fatalf("the externally canceled lookup wrote %d audit rows, want none", got)
		}
	})

	t.Run("refused practitioner read confirms expiry", func(t *testing.T) {
		env := newCareWorkerEnv(t)
		env.p.FailNext("GET", "/api/settings/practitioner", http.StatusForbidden, "")
		env.def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
			resp, err := op.Client.Do(ctx, Request{
				Endpoint: "practitioner",
				Header:   http.Header{"x-upp-personal-code": []string{op.Subject.ID}},
			})
			if err != nil {
				return CareData{}, err
			}
			if resp.Status == http.StatusForbidden {
				return CareData{}, ErrMaybeExpired
			}
			return careTestData(), nil
		})
		env.p.ResetRequests()
		err := env.c.careWorkerCheck(env.s, env.gen, "")
		wantCareError(t, err, "resource_denied: the portal refused this request", CodeResourceDenied)
		if got := env.def.readCount(); got != 1 {
			t.Fatalf("the care source was read %d time(s), want 1", got)
		}
		reqs := env.p.Requests()
		wantCareRequestLines(t, reqs, []string{
			"GET /api/auth/current-user",
			"GET /api/settings/practitioner",
			"GET /sso/token-info",
		})
		if got := countCarePath(reqs, "/api/settings/practitioner"); got != 1 {
			t.Fatalf("practitioner GET count = %d, want 1", got)
		}
		if stateOf(env.s) != StateConnected {
			t.Error("a live session was ended by a practitioner refusal")
		}
		wantNoCare(t, env.st, env.ownerPerson, env.childPerson)
	})
}

// TestCareWorkerBudget checks that a session without enough time or with an
// unsaved change is refused before any portal request and without refreshing.
func TestCareWorkerBudget(t *testing.T) {
	t.Run("short session is refused without refresh", func(t *testing.T) {
		env := newCareWorkerEnv(t)
		env.s.mu.Lock()
		if env.s.sess == nil {
			env.s.mu.Unlock()
			t.Fatal("the care test service has no live session")
		}
		expires := env.now.Add(RefreshReserve + MinOpBudget - time.Second)
		env.s.sess.setExpiry(expires, env.now)
		refreshed := env.s.sess.refreshedAt
		env.s.mu.Unlock()
		env.p.ResetRequests()

		err := env.c.careWorkerCheck(env.s, env.gen, "")
		wantCareError(t, err, "timeout: session about to expire", CodeTimeout)
		if got := env.def.readCount(); got != 0 {
			t.Fatalf("the care source was read %d time(s), want 0", got)
		}
		if got := len(env.p.Requests()); got != 0 {
			t.Fatalf("the portal received %d request(s), want none", got)
		}
		env.s.mu.Lock()
		gotExpiry := env.s.sess.expiresAt
		gotRefreshed := env.s.sess.refreshedAt
		env.s.mu.Unlock()
		if !gotExpiry.Equal(expires) {
			t.Error("the care check changed the session expiry")
		}
		if !gotRefreshed.Equal(refreshed) {
			t.Error("the care check extended the session")
		}
		wantNoCare(t, env.st, env.ownerPerson, env.childPerson)
	})

	t.Run("switch without its reserve is refused", func(t *testing.T) {
		env := newCareWorkerEnv(t)
		env.s.mu.Lock()
		if env.s.sess == nil {
			env.s.mu.Unlock()
			t.Fatal("the care test service has no live session")
		}
		env.s.sess.setExpiry(env.now.Add(RefreshReserve+MinOpBudget+time.Second), env.now)
		env.s.mu.Unlock()
		env.p.ResetRequests()

		err := env.c.careWorkerCheck(env.s, env.gen, registryChildCode)
		wantCareError(t, err, "timeout: not enough time to switch identity", CodeTimeout)
		if got := env.def.readCount(); got != 0 {
			t.Fatalf("the care source was read %d time(s), want 0", got)
		}
		reqs := env.p.Requests()
		wantCareRequestLines(t, reqs, []string{"GET /api/auth/current-user"})
		if got := countCarePath(reqs, "/sso/refresh"); got != 0 {
			t.Fatalf("refresh GET count = %d, want 0", got)
		}
		wantNoCare(t, env.st, env.ownerPerson, env.childPerson)
	})

	t.Run("dirty session is refused without refresh", func(t *testing.T) {
		env := newCareWorkerEnv(t)
		retryAt := env.now.Add(RetryMin)
		env.s.mu.Lock()
		env.s.cookiesDirty = true
		env.s.persistRetryAt = retryAt
		env.s.mu.Unlock()
		env.p.ResetRequests()

		err := env.c.careWorkerCheck(env.s, env.gen, "")
		wantCareError(t, err, "storage_failed: could not save state", CodeStorage)
		if got := env.def.readCount(); got != 0 {
			t.Fatalf("the care source was read %d time(s), want 0", got)
		}
		if got := len(env.p.Requests()); got != 0 {
			t.Fatalf("the portal received %d request(s), want none", got)
		}
		env.s.mu.Lock()
		dirty, gotRetryAt := env.s.cookiesDirty, env.s.persistRetryAt
		env.s.mu.Unlock()
		if !dirty {
			t.Error("the unsaved cookie change was reported as stored")
		}
		if !gotRetryAt.Equal(retryAt) {
			t.Error("the care check changed or consumed the pending persistence retry")
		}
		wantNoCare(t, env.st, env.ownerPerson, env.childPerson)
	})
}

// TestCareWorkerCancel checks that a lookup whose session is disabled or shut
// down while the portal answer is still in flight does not commit its late
// data or write a maintenance audit row after it lost the session.
func TestCareWorkerCancel(t *testing.T) {
	startBlockedRead := func(t *testing.T, env *careWorkerEnv) (started, release chan struct{}) {
		t.Helper()
		started = make(chan struct{})
		release = make(chan struct{})
		env.def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
			data, err := careWorkerGET(ctx, op, careTestData())
			if err != nil {
				return CareData{}, err
			}
			close(started)
			<-release
			return data, nil
		})
		return started, release
	}

	t.Run("disable during read prevents the late commit", func(t *testing.T) {
		env := newCareWorkerEnv(t)
		started, release := startBlockedRead(t, env)
		errc := make(chan error, 1)
		go func() { errc <- env.c.careWorkerCheck(env.s, env.gen, registryChildCode) }()
		select {
		case <-started:
		case <-time.After(careWaitTimeout):
			t.Fatal("the care read did not start in time")
		}
		if err := env.c.Disable(runService, "admin"); err != nil {
			close(release)
			t.Fatalf("Disable returned an error")
		}
		close(release)
		var err error
		select {
		case err = <-errc:
		case <-time.After(careWaitTimeout):
			t.Fatal("the care check did not finish in time")
		}
		wantCareError(t, err, "not_connected: session changed", CodeNotConnected)
		wantNoCare(t, env.st, env.ownerPerson, env.childPerson)
		if got := len(careAuditRows(t, env.st)); got != 0 {
			t.Fatalf("the dropped care check wrote %d audit rows, want none", got)
		}
	})

	t.Run("shutdown during read prevents the late commit", func(t *testing.T) {
		env := newCareWorkerEnv(t)
		started, release := startBlockedRead(t, env)
		before := len(careAuditRows(t, env.st))
		errc := make(chan error, 1)
		go func() { errc <- env.c.careWorkerCheck(env.s, env.gen, "") }()
		select {
		case <-started:
		case <-time.After(careWaitTimeout):
			t.Fatal("the care read did not start in time")
		}
		env.c.Close()
		close(release)
		var err error
		select {
		case err = <-errc:
		case <-time.After(careWaitTimeout):
			t.Fatal("the care check did not finish in time")
		}
		wantCareError(t, err, "not_connected: shutting down", CodeNotConnected)
		wantNoCare(t, env.st, env.ownerPerson, env.childPerson)
		if got := len(careAuditRows(t, env.st)); got != before {
			t.Fatal("a dropped care check wrote an audit row after shutdown")
		}
	})

	t.Run("shutdown during read still persists cookies", func(t *testing.T) {
		env := newCareWorkerEnv(t)
		env.p.SetCookieNext("GET", "/api/settings/practitioner", &http.Cookie{
			Name: "flavour", Value: "vanilla", Path: "/", MaxAge: 3600,
		})
		started, release := startBlockedRead(t, env)
		errc := make(chan error, 1)
		go func() { errc <- env.c.careWorkerCheck(env.s, env.gen, "") }()
		waitCareSignal(t, started, "the care read start")
		closeAdmission(env.s, Errf(CodeNotConnected, "shutting down"))
		close(release)
		var err error
		select {
		case err = <-errc:
		case <-time.After(careWaitTimeout):
			t.Fatal("the care check did not finish in time")
		}
		wantCareError(t, err, "not_connected: shutting down", CodeNotConnected)
		wantNoCare(t, env.st, env.ownerPerson, env.childPerson)
		if got := len(careAuditRows(t, env.st)); got != 0 {
			t.Fatalf("the shutdown lookup wrote %d audit rows, want none", got)
		}
		sess, err := env.st.LoadSession(runService)
		if err != nil {
			t.Fatalf("LoadSession returned an error")
		}
		found := false
		for _, c := range sess.Cookies {
			if c.Name == "flavour" {
				found = true
				if c.Value != "vanilla" {
					t.Error("the persisted cookie does not hold the value the portal set")
				}
			}
		}
		if !found {
			t.Error("the cookie received during shutdown was not persisted")
		}
	})
}

// TestCareAuditNoMedicalFields checks that the background lookup writes one
// fixed maintenance audit row with only the opaque actor reference and a fixed
// outcome, and that neither the audit rows nor the logs carry personal codes,
// care values or plugin error text.
func TestCareAuditNoMedicalFields(t *testing.T) {
	var logs fakeportal.LogBuffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	env := newCareWorkerEnvWithLogger(t, logger)

	data := careTestData()
	data.GPCode = "GP-MARKER-ALPHA"
	data.GPName = "Doctor MarkerBeta"
	data.GPList = "List MarkerGamma"
	data.PracticeReg = "99990001"
	data.PracticeName = "Clinic MarkerDelta"
	data.PlatformCode = "PC-MarkerEpsilon"
	data.PlatformName = "Platform MarkerZeta"
	data.PlatformHost = "marker-host.example"
	markers := []string{
		registryOwnerCode, registryChildCode,
		data.GPCode, data.GPName, data.GPList, data.PracticeReg,
		data.PracticeName, data.PlatformCode, data.PlatformName, data.PlatformHost,
	}
	env.def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
		return careWorkerGET(ctx, op, data)
	})

	if err := env.c.careWorkerCheck(env.s, env.gen, registryChildCode); err != nil {
		t.Fatalf("the care check gave code %q, want none", CodeOf(err))
	}
	page := careHistoryPage(t, env.st, env.childPerson)
	wantCareData(t, page, env.nowUnix, env.childPerson, data)

	rows := careAuditRows(t, env.st)
	if len(rows) != 1 {
		t.Fatalf("the care check wrote %d audit rows, want exactly 1", len(rows))
	}
	row := rows[0]
	wantRef := fmt.Sprintf("person:%d", env.childPerson)
	if row.Kind != "admin" {
		t.Error("the care audit kind is not admin")
	}
	if row.Agent != "worker" {
		t.Error("the care audit agent is not the fixed maintenance agent")
	}
	if row.Service != runService {
		t.Error("the care audit service is not the care source")
	}
	if row.Tool != "care-check" {
		t.Error("the care audit tool is not the fixed care event")
	}
	if row.Outcome != "ok" {
		t.Error("the successful care audit outcome is not ok")
	}
	if row.At != env.nowUnix {
		t.Error("the care audit time is not the injected clock time")
	}
	if row.RequestedActor != wantRef || row.VerifiedActor != wantRef {
		t.Error("the care audit actor columns are not the verified child's opaque person reference")
	}
	checkCareAuditNoMarkers(t, row, markers)

	// A failing read one minute later carries a marker in the plugin's error.
	// Its log and audit row must keep only the fixed code and opaque reference.
	env.p.Clock.Advance(60 * time.Second)
	const markerInError = "MARKER-IN-PLUGIN-ERROR"
	markers = append(markers, markerInError)
	env.def.setHook(func(ctx context.Context, op *Op) (CareData, error) {
		if _, err := careWorkerGET(ctx, op, data); err != nil {
			return CareData{}, err
		}
		return CareData{}, Errf(CodeUpstream, markerInError)
	})
	err := env.c.careWorkerCheck(env.s, env.gen, registryChildCode)
	if CodeOf(err) != CodeUpstream {
		t.Fatalf("the failed care check gave code %q, want %q", CodeOf(err), CodeUpstream)
	}
	afterPage := careHistoryPage(t, env.st, env.childPerson)
	if afterPage.Current == nil || afterPage.Current.LastCheckedAt != env.nowUnix {
		t.Error("a failed care read changed the stored check time")
	}

	rows = careAuditRows(t, env.st)
	if len(rows) != 2 {
		t.Fatalf("the two care checks wrote %d audit rows, want 2", len(rows))
	}
	failRow, ok := careAuditOutcome(rows, "upstream_failure")
	if !ok {
		t.Fatal("the failed care check left no upstream_failure audit row")
	}
	if failRow.Kind != "admin" || failRow.Agent != "worker" ||
		failRow.Service != runService || failRow.Tool != "care-check" {
		t.Error("the failed care audit row does not have the fixed maintenance fields")
	}
	if failRow.At != env.nowUnix+60 {
		t.Error("the failed care audit time is not the injected clock time")
	}
	if failRow.RequestedActor != wantRef || failRow.VerifiedActor != wantRef {
		t.Error("the failed care audit actor columns are not the opaque child reference")
	}
	for _, r := range rows {
		checkCareAuditNoMarkers(t, r, markers)
	}

	fakeportal.Eventually(t, func() bool {
		return strings.Contains(logs.String(), "care check failed")
	})
	text := logs.String()
	if text == "" {
		t.Error("the failed care check wrote no log line")
	}
	if !strings.Contains(text, "care check failed") {
		t.Error("the care failure log does not carry the fixed message")
	}
	if !strings.Contains(text, "upstream_failure") {
		t.Error("the care failure log does not carry the error code")
	}
	for _, marker := range markers {
		if strings.Contains(text, marker) {
			t.Error("a care log line contains a personal code or care marker")
		}
	}
}

// checkCareAuditNoMarkers scans every text field of one audit row for personal
// codes and care markers without echoing the row or any value.
func checkCareAuditNoMarkers(t *testing.T, row store.AuditRow, markers []string) {
	t.Helper()
	fields := []string{
		row.Kind, row.Agent, row.Service, row.Tool,
		row.RequestedActor, row.VerifiedActor, row.Outcome,
	}
	for _, field := range fields {
		for _, marker := range markers {
			if strings.Contains(field, marker) {
				t.Error("an audit field contains a personal code or care marker")
			}
		}
	}
}

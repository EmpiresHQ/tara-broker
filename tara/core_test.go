package tara

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// testStore opens a store in a directory Open has to create, so that the
// directory gets the owner-only mode Open insists on, and closes it when the
// test ends.
func testStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("store.Open returned an error: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// testCoreOptions returns the options every core test uses: the fake portal's
// clock and transport, and the fake's own TARA and GovSSO hosts.
func testCoreOptions(st *store.Store, p *fakeportal.Portal, defs ...Service) Options {
	return Options{
		Store:      st,
		Services:   defs,
		Clock:      p.Clock,
		Transport:  p.Transport(),
		TARABase:   p.TARAURL,
		GovSSOHost: "govsso.test",
	}
}

// newTestCore builds and starts a core, and closes it when the test ends.
func newTestCore(t *testing.T, st *store.Store, p *fakeportal.Portal, defs ...Service) *Core {
	t.Helper()
	opts := testCoreOptions(st, p, defs...)
	if policies := testLoginPoliciesFor(defs...); policies != nil {
		// The self-observation fixtures adopt synthetic 48 h sessions, so their
		// binding is declared without a lifetime cap; cap tests declare their own
		// explicit policy instead.
		uncapped := false
		for _, def := range defs {
			if _, ok := def.(*selfService); ok {
				uncapped = true
			}
		}
		if uncapped {
			for name, policy := range policies {
				for i := range policy.Login.Bindings {
					policy.Login.Bindings[i].MaxAge = 0
				}
				policies[name] = policy
			}
		}
		opts.Policies = policies
	}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if c == nil {
		t.Fatalf("New returned no core")
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	return c
}

// testSvc returns the state of the service named "test".
func testSvc(t *testing.T, c *Core) *svc {
	t.Helper()
	s, ok := c.svcs["test"]
	if !ok || s == nil {
		t.Fatalf("the core holds no state for the test service")
	}
	return s
}

// stateOf returns the state of a service under its mutex.
func stateOf(s *svc) State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// seedStoredService stores what an earlier run of the daemon leaves behind:
// the enabled flag, the principal and the session row.
func seedStoredService(t *testing.T, st *store.Store, service, id, name string, cookies []store.Cookie, at time.Time) {
	t.Helper()
	if err := st.SetServiceEnabled(service, true, nil); err != nil {
		t.Fatalf("seeding the enabled flag: %v", err)
	}
	err := st.SaveLogin(store.Principal{ID: id, Name: name}, store.Session{
		Service:     service,
		UserAgent:   DefaultUserAgent,
		Cookies:     cookies,
		ExpiresAt:   at.Add(time.Hour).Unix(),
		RefreshedAt: at.Unix(),
		CreatedAt:   at.Unix(),
	})
	if err != nil {
		t.Fatalf("seeding the login: %v", err)
	}
}

// httpOriginService is the test service with an origin no daemon may accept.
type httpOriginService struct {
	*testService
}

func (s httpOriginService) Origin() string { return "http://portal.test" }

// namedService is the test service under another name, so that one core can
// hold more than one service.
type namedService struct {
	*testService
	name string
}

func (s namedService) Name() string { return s.name }

func TestNewValidates(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	ok := newTestService(p)

	cases := []struct {
		name string
		opts Options
		want string // the exact error, "" for a core
	}{
		{
			name: "no store",
			opts: Options{Services: []Service{ok}},
			want: "bad_request: store is required",
		},
		{
			name: "no services",
			opts: Options{Store: st},
			want: "bad_request: at least one service is required",
		},
		{
			name: "nil service",
			opts: Options{Store: st, Services: []Service{nil}},
			want: "bad_request: service is nil",
		},
		{
			name: "invalid service",
			opts: Options{Store: st, Services: []Service{httpOriginService{ok}}},
			want: "bad_request: origin scheme must be https",
		},
		{
			name: "no name",
			opts: Options{Store: st, Services: []Service{namedService{testService: ok, name: ""}}},
			want: "bad_request: service has no name",
		},
		{
			name: "duplicate name",
			opts: Options{Store: st, Services: []Service{ok, ok}},
			want: `bad_request: duplicate service name "test"`,
		},
		{
			name: "valid",
			opts: testCoreOptions(st, p, ok),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := New(tc.opts)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("New returned an error: %v", err)
				}
				if c == nil {
					t.Fatalf("New returned no core")
				}
				statuses := c.Statuses()
				if len(statuses) != 1 {
					t.Fatalf("New built %d services, want 1", len(statuses))
				}
				if statuses[0].State != StateDisabled {
					t.Fatalf("a new core has the service in state %q, want %q", statuses[0].State, StateDisabled)
				}
				return
			}
			if c != nil {
				t.Fatalf("New returned a core together with an error")
			}
			if err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestNewDefaults(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)

	c, err := New(Options{Store: st, Services: []Service{newTestService(p)}})
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if c == nil {
		t.Fatalf("New returned no core")
	}
	if c.clock == nil {
		t.Fatalf("a core without a clock has no clock at all")
	}
	if c.opts.Transport == nil {
		t.Fatalf("a core without a transport has no transport at all")
	}
	if c.opts.Logger == nil {
		t.Fatalf("a core without a logger has no logger at all")
	}
	if c.opts.TARABase != "https://tara.ria.ee" {
		t.Fatalf("default TARA base = %q, want %q", c.opts.TARABase, "https://tara.ria.ee")
	}
	if c.opts.GovSSOHost != "govsso.ria.ee" {
		t.Fatalf("default GovSSO host = %q, want %q", c.opts.GovSSOHost, "govsso.ria.ee")
	}
	if c.switchTimeout != SwitchTimeout {
		t.Fatalf("switch timeout = %v, want %v", c.switchTimeout, SwitchTimeout)
	}
	if c.shutdownGrace != ShutdownGrace {
		t.Fatalf("shutdown grace = %v, want %v", c.shutdownGrace, ShutdownGrace)
	}
	if len(c.order) != 1 || c.order[0] != "test" {
		t.Fatalf("service order = %v, want [test]", c.order)
	}
	if s := testSvc(t, c); s.ident == nil {
		t.Fatalf("the test service implements IdentityService, but the core has no identity interface for it")
	}
	c.Close()
}

func TestStartReadsEnabledFlag(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	if err := st.SetServiceEnabled("on", true, nil); err != nil {
		t.Fatalf("seeding the enabled flag: %v", err)
	}

	c := newTestCore(t, st, p,
		namedService{testService: newTestService(p), name: "on"},
		namedService{testService: newTestService(p), name: "off"})

	statuses := c.Statuses()
	if len(statuses) != 2 {
		t.Fatalf("Statuses returned %d statuses, want 2", len(statuses))
	}
	if statuses[0].Service != "on" || statuses[1].Service != "off" {
		t.Fatalf("Statuses is not in Options.Services order: %q then %q", statuses[0].Service, statuses[1].Service)
	}

	on := statuses[0]
	if on.State != StateNotConnected {
		t.Fatalf("an enabled service is in state %q after Start, want %q", on.State, StateNotConnected)
	}
	if on.Reason != "never" {
		t.Fatalf("an enabled service has reason %q after Start, want %q", on.Reason, "never")
	}
	if on.Principal != nil {
		t.Fatalf("an enabled service nobody has logged in to has a principal, want none")
	}
	if !on.ExpiresAt.IsZero() {
		t.Fatalf("Start made up an expiry %v", on.ExpiresAt)
	}

	off := statuses[1]
	if off.State != StateDisabled {
		t.Fatalf("a disabled service is in state %q after Start, want %q", off.State, StateDisabled)
	}
	if off.Reason != "" {
		t.Fatalf("a disabled service has reason %q, want none", off.Reason)
	}
	if off.Principal != nil {
		t.Fatalf("a disabled service has a principal, want none")
	}
}

func TestStartStoreError(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)

	c, err := New(testCoreOptions(st, p, newTestService(p)))
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if c == nil {
		t.Fatalf("New returned no core")
	}
	if err := st.Close(); err != nil {
		t.Fatalf("closing the store: %v", err)
	}

	if err := c.Start(); err == nil {
		t.Fatalf("Start accepted a store it cannot read")
	}
	status, err := c.Status("test")
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if status.State != StateDisabled {
		t.Fatalf("a failed Start left the service in state %q, want %q", status.State, StateDisabled)
	}
	c.Close()
}

func TestEnableWritesAudit(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	c := newTestCore(t, st, p, newTestService(p))

	if err := c.Enable("test", "admin"); err != nil {
		t.Fatalf("Enable returned an error: %v", err)
	}

	enabled, err := st.ServiceEnabled("test")
	if err != nil {
		t.Fatalf("reading the enabled flag: %v", err)
	}
	if !enabled {
		t.Fatalf("the service is not enabled in the store after Enable")
	}

	status, err := c.Status("test")
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if status.State != StateNotConnected {
		t.Fatalf("an enabled service is in state %q, want %q", status.State, StateNotConnected)
	}
	if status.Reason != "never" {
		t.Fatalf("an enabled service has reason %q, want %q", status.Reason, "never")
	}

	rows, err := st.AuditList(0, 10)
	if err != nil {
		t.Fatalf("reading the audit table: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("the audit table holds %d rows after one Enable, want 1", len(rows))
	}
	row := rows[0]
	if row.Kind != "admin" || row.Agent != "admin" || row.Service != "test" ||
		row.Tool != "enable" || row.Outcome != "ok" {
		t.Fatalf("the audit row of Enable is kind %q agent %q service %q tool %q outcome %q, "+
			"want admin/admin/test/enable/ok", row.Kind, row.Agent, row.Service, row.Tool, row.Outcome)
	}
	if row.At != p.Clock.Now().Unix() {
		t.Fatalf("the audit row is at %d, want the core's clock %d", row.At, p.Clock.Now().Unix())
	}
}

func TestDisableDeletesSessionKeepsPrincipal(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	p.AddPerson(testPrincipalID, "Mari Maasikas")
	cookies := []store.Cookie{{
		Name:     "__Host-SESSION",
		Value:    p.NewSession(testPrincipalID),
		Domain:   "portal.test",
		HostOnly: true,
		Path:     "/",
		Secure:   true,
		HTTPOnly: true,
		Expires:  p.Clock.Now().Add(time.Hour).Unix(),
	}}
	seedStoredService(t, st, "test", testPrincipalID, "Mari Maasikas", cookies, p.Clock.Now())

	c := newTestCore(t, st, p, newTestService(p))
	if _, err := st.LoadSession("test"); err != nil {
		t.Fatalf("the seeded session is not in the store: %v", err)
	}
	// Start loads the stored principal; what recovery then makes of the stored
	// session is E3-T15's business, so its state is not read here.
	before, err := c.Status("test")
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if before.Principal == nil {
		t.Fatalf("Start did not load the stored principal")
	}
	if before.Principal.ID != testPrincipalID {
		t.Fatalf("the loaded principal is not the stored one")
	}
	if before.Principal.Name != "Mari Maasikas" {
		t.Fatalf("the loaded principal's name = %q, want %q", before.Principal.Name, "Mari Maasikas")
	}

	if err := c.Disable("test", "admin"); err != nil {
		t.Fatalf("Disable returned an error: %v", err)
	}

	if _, err := st.LoadSession("test"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the session row survived Disable: %v", err)
	}
	principal, err := st.LoadPrincipal("test")
	if err != nil {
		t.Fatalf("Disable deleted the principal row as well: %v", err)
	}
	if principal.ID != testPrincipalID {
		t.Fatalf("the stored principal is not the one that logged in")
	}
	if principal.Name != "Mari Maasikas" {
		t.Fatalf("the stored principal's name = %q, want %q", principal.Name, "Mari Maasikas")
	}
	enabled, err := st.ServiceEnabled("test")
	if err != nil {
		t.Fatalf("reading the enabled flag: %v", err)
	}
	if enabled {
		t.Fatalf("the service is still enabled in the store after Disable")
	}

	status, err := c.Status("test")
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if status.State != StateDisabled {
		t.Fatalf("the service is in state %q after Disable, want %q", status.State, StateDisabled)
	}
	if status.Reason != "" {
		t.Fatalf("the disabled service has reason %q, want none", status.Reason)
	}
	if !status.ExpiresAt.IsZero() || !status.RefreshedAt.IsZero() {
		t.Fatalf("the disabled service still reports the old session times")
	}
	if status.Unsettled {
		t.Fatalf("the disabled service is still unsettled")
	}
	if status.Principal == nil || status.Principal.ID != testPrincipalID {
		t.Fatalf("Disable forgot the principal the store still holds")
	}

	rows, err := st.AuditList(0, 10)
	if err != nil {
		t.Fatalf("reading the audit table: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("the audit table holds %d rows after one Disable, want 1", len(rows))
	}
	if rows[0].Kind != "admin" || rows[0].Tool != "disable" || rows[0].Outcome != "ok" ||
		rows[0].Agent != "admin" || rows[0].Service != "test" {
		t.Fatalf("the audit row of Disable is kind %q agent %q service %q tool %q outcome %q, "+
			"want admin/admin/test/disable/ok", rows[0].Kind, rows[0].Agent, rows[0].Service,
			rows[0].Tool, rows[0].Outcome)
	}
}

func TestDisableFailsPendingJobs(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	c := newTestCore(t, st, p, newTestService(p))
	s := testSvc(t, c)

	first := &job{done: make(chan jobResult, 1)}
	second := &job{done: make(chan jobResult, 1)}
	s.mu.Lock()
	s.pending = append(s.pending, first, second)
	s.mu.Unlock()

	if err := c.Disable("test", "admin"); err != nil {
		t.Fatalf("Disable returned an error: %v", err)
	}

	for _, j := range []*job{first, second} {
		select {
		case res := <-j.done:
			if !res.rejected {
				t.Fatalf("a job failed while it was still pending is not marked rejected")
			}
			if res.err == nil || res.err.Error() != "not_connected: service disabled" {
				t.Fatalf("a job failed by Disable got %v, want %q", res.err, "not_connected: service disabled")
			}
		default:
			t.Fatalf("Disable left a pending job without an answer")
		}
	}

	s.mu.Lock()
	left := len(s.pending)
	s.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d jobs are still pending after Disable", left)
	}
}

func TestEnableStorageError(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	c := newTestCore(t, st, p, newTestService(p))

	if err := st.Close(); err != nil {
		t.Fatalf("closing the store: %v", err)
	}

	err := c.Enable("test", "admin")
	if err == nil || err.Error() != "storage_failed: could not save" {
		t.Fatalf("Enable with a closed store returned %v, want %q", err, "storage_failed: could not save")
	}
	if code := CodeOf(err); code != CodeStorage {
		t.Fatalf("Enable with a closed store gave code %q, want %q", code, CodeStorage)
	}

	status, err := c.Status("test")
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if status.State != StateDisabled {
		t.Fatalf("a failed Enable changed the state to %q, want %q", status.State, StateDisabled)
	}
	if status.Reason != "" {
		t.Fatalf("a failed Enable set the reason to %q, want none", status.Reason)
	}
}

// After Close returns nothing writes to the store (contracts section 8), and
// that includes the two admin methods.
func TestEnableDisableAfterClose(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	c := newTestCore(t, st, p, newTestService(p))
	c.Close()

	calls := map[string]func() error{
		"enable":  func() error { return c.Enable("test", "admin") },
		"disable": func() error { return c.Disable("test", "admin") },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			err := call()
			if err == nil || err.Error() != "not_connected: shutting down" {
				t.Fatalf("%s after Close returned %v, want %q", name, err, "not_connected: shutting down")
			}
			if code := CodeOf(err); code != CodeNotConnected {
				t.Fatalf("%s after Close gave code %q, want %q", name, code, CodeNotConnected)
			}
		})
	}

	rows, err := st.AuditList(0, 10)
	if err != nil {
		t.Fatalf("reading the audit table: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("Enable or Disable wrote %d audit rows after Close, want none", len(rows))
	}
	enabled, err := st.ServiceEnabled("test")
	if err != nil {
		t.Fatalf("reading the enabled flag: %v", err)
	}
	if enabled {
		t.Fatalf("Enable after Close enabled the service in the store")
	}
	if got := stateOf(testSvc(t, c)); got != StateDisabled {
		t.Fatalf("an admin call after Close changed the state to %q, want %q", got, StateDisabled)
	}
}

func TestEnableDisableUnknownService(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	c := newTestCore(t, st, p, newTestService(p))

	calls := map[string]func() error{
		"enable":  func() error { return c.Enable("nope", "admin") },
		"disable": func() error { return c.Disable("nope", "admin") },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			err := call()
			if err == nil || err.Error() != "bad_request: unknown service" {
				t.Fatalf("%s of an unknown service returned %v, want %q", name, err, "bad_request: unknown service")
			}
			if code := CodeOf(err); code != CodeBadRequest {
				t.Fatalf("%s of an unknown service gave code %q, want %q", name, code, CodeBadRequest)
			}
		})
	}

	rows, err := st.AuditList(0, 10)
	if err != nil {
		t.Fatalf("reading the audit table: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("an unknown service left %d audit rows, want none", len(rows))
	}
}

func TestEnableDisableNeedsAgent(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	c := newTestCore(t, st, p, newTestService(p))

	calls := map[string]func() error{
		"enable":  func() error { return c.Enable("test", "") },
		"disable": func() error { return c.Disable("test", "") },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			err := call()
			if err == nil || err.Error() != "bad_request: agent is required" {
				t.Fatalf("%s without an agent returned %v, want %q", name, err, "bad_request: agent is required")
			}
			if code := CodeOf(err); code != CodeBadRequest {
				t.Fatalf("%s without an agent gave code %q, want %q", name, code, CodeBadRequest)
			}
		})
	}

	if got := stateOf(testSvc(t, c)); got != StateDisabled {
		t.Fatalf("a rejected Enable or Disable changed the state to %q, want %q", got, StateDisabled)
	}
	rows, err := st.AuditList(0, 10)
	if err != nil {
		t.Fatalf("reading the audit table: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("a rejected Enable or Disable left %d audit rows, want none", len(rows))
	}
}

func TestPublishDropsStaleGeneration(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	c := newTestCore(t, st, p, newTestService(p))
	s := testSvc(t, c)

	s.mu.Lock()
	s.gen = 7
	s.mu.Unlock()

	runs := 0
	ran, err := s.publish(6, func() error {
		runs++
		s.state = StateConnected
		return nil
	})
	if ran {
		t.Fatalf("publish ran its function for a generation that is no longer current")
	}
	if err != nil {
		t.Fatalf("publish of a stale generation returned an error: %v", err)
	}
	if runs != 0 {
		t.Fatalf("publish ran its function %d times for a stale generation, want 0", runs)
	}
	if got := stateOf(s); got != StateDisabled {
		t.Fatalf("a stale publish changed the state to %q, want %q", got, StateDisabled)
	}

	want := errors.New("could not write")
	ran, err = s.publish(7, func() error {
		runs++
		s.state = StateConnected
		return want
	})
	if !ran {
		t.Fatalf("publish did not run its function for the current generation")
	}
	if !errors.Is(err, want) {
		t.Fatalf("publish returned %v, want the error of its function", err)
	}
	if runs != 1 {
		t.Fatalf("publish ran its function %d times, want 1", runs)
	}
	if got := stateOf(s); got != StateConnected {
		t.Fatalf("the state after a publish is %q, want %q", got, StateConnected)
	}
}

func TestPublishRunsUnderMutex(t *testing.T) {
	// An isolated svc: no worker shares this mutex, so a TryLock that succeeds
	// means publish itself did not hold it.
	s := &svc{}

	s.mu.Lock()
	gen := s.gen
	s.mu.Unlock()

	held := true // set to false if the function could take the mutex itself
	ran, err := s.publish(gen, func() error {
		if s.mu.TryLock() {
			held = false
			s.mu.Unlock()
		}
		return nil
	})
	if !ran || err != nil {
		t.Fatalf("publish of the current generation returned ran = %v, err = %v", ran, err)
	}
	if !held {
		t.Fatalf("publish ran its function without holding the state mutex")
	}
	if !s.mu.TryLock() {
		t.Fatalf("publish left the state mutex locked after it returned")
	}
	s.mu.Unlock()
}

func TestStatusUnknownService(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	c := newTestCore(t, st, p, newTestService(p))

	status, err := c.Status("nope")
	if err == nil || err.Error() != "bad_request: unknown service" {
		t.Fatalf("Status of an unknown service returned %v, want %q", err, "bad_request: unknown service")
	}
	if code := CodeOf(err); code != CodeBadRequest {
		t.Fatalf("Status of an unknown service gave code %q, want %q", code, CodeBadRequest)
	}
	if !reflect.DeepEqual(status, Status{}) {
		t.Fatalf("Status of an unknown service returned a filled status, want the zero value")
	}
}

// TestNewValidatesPolicies is E18-T8: a non-nil Options.Policies must cover
// Services exactly, every entry must validate on the origin of its own
// service, and a nil map stays the explicit test-only bare-fixture case.
// Each refusal is checked by its exact message.
func TestNewValidatesPolicies(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	def := newTestService(p)
	name := def.Name()
	origin := def.Origin()

	// The control: goodPolicy validates on this service's own origin.
	if err := ValidatePolicy(goodPolicy(), origin); err != nil {
		t.Fatalf("the control policy does not validate on the test origin: %v", err)
	}

	cases := []struct {
		name     string
		policies map[string]Policy
		want     string // the exact error, "" for a core
	}{
		{
			// The explicit test-only behavior: bare fixtures carry no
			// declarations and keep the legacy defaults.
			name:     "nil map",
			policies: nil,
		},
		{
			name:     "complete map",
			policies: map[string]Policy{name: goodPolicy()},
		},
		{
			name:     "empty map",
			policies: map[string]Policy{},
			want:     `bad_request: service "test" has no policy`,
		},
		{
			name:     "missing service",
			policies: map[string]Policy{"other": goodPolicy()},
			want:     `bad_request: service "test" has no policy`,
		},
		{
			name: "extra service",
			policies: map[string]Policy{
				name:    goodPolicy(),
				"ghost": goodPolicy(),
			},
			want: `bad_request: policy for unknown service "ghost"`,
		},
		{
			// The zero policy declares no binding and no mode.
			name:     "invalid policy",
			policies: map[string]Policy{name: {}},
			want:     `bad_request: policy for service "test" is invalid`,
		},
		{
			// A cookie scoped to another host does not validate on this
			// service's origin.
			name: "policy on another origin",
			policies: map[string]Policy{name: {
				Login:   LoginPlan{Bindings: []authn.Binding{policyBinding("govsso")}},
				Session: SessionPolicy{Mode: Passive},
				Cookies: []CookieRule{{Name: "SESSION", Path: "/", Domain: "elsewhere.example"}},
			}},
			want: `bad_request: policy for service "test" is invalid`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := testCoreOptions(st, p, def)
			opts.Policies = tc.policies
			c, err := New(opts)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("New returned an error: %v", err)
				}
				if c == nil {
					t.Fatalf("New returned no core")
				}
				c.Close()
				return
			}
			if c != nil {
				c.Close()
				t.Fatalf("New returned a core together with an error")
			}
			if err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if CodeOf(err) != CodeBadRequest {
				t.Fatalf("error code = %q, want %q", CodeOf(err), CodeBadRequest)
			}
		})
	}
}

// TestNewPoliciesRejectADuplicateService checks that a policy keyed by a
// service name the core does not have is refused even when every declared
// service has one: the map must cover Services exactly, in both directions.
func TestNewPoliciesRejectADuplicateService(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	a := namedService{testService: newTestService(p), name: "alpha"}
	b := namedService{testService: newTestService(p), name: "beta"}

	opts := testCoreOptions(st, p, a, b)
	opts.Policies = map[string]Policy{
		"alpha": goodPolicy(),
		"beta":  goodPolicy(),
		"gamma": goodPolicy(),
	}
	c, err := New(opts)
	if c != nil {
		c.Close()
		t.Fatalf("New returned a core together with an error")
	}
	if err == nil || err.Error() != `bad_request: policy for unknown service "gamma"` {
		t.Fatalf("error = %v, want the unknown-policy-service refusal", err)
	}
}

// TestClearWorkResetsEveryField checks that clearWorkLocked zeroes every retry
// and "not saved yet" field that outlives the session it belonged to.
func TestClearWorkResetsEveryField(t *testing.T) {
	base := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	s := &svc{
		refreshRetryAt: base.Add(time.Minute),
		refreshBackoff: 7 * time.Second,
		recoverRetryAt: base.Add(2 * time.Minute),
		recoverBackoff: 11 * time.Second,
		expiryDirty:    true,
		cookiesDirty:   true,
		unsettledDirty: true,
		persistRetryAt: base.Add(3 * time.Minute),
	}

	names := []string{
		"refreshRetryAt",
		"refreshBackoff",
		"recoverRetryAt",
		"recoverBackoff",
		"expiryDirty",
		"cookiesDirty",
		"unsettledDirty",
		"persistRetryAt",
	}
	v := reflect.ValueOf(s).Elem()
	for _, name := range names {
		f := v.FieldByName(name)
		if !f.IsValid() {
			t.Fatalf("svc has no field %s", name)
		}
		if f.IsZero() {
			t.Fatalf("field %s is zero before clearWorkLocked", name)
		}
	}

	s.clearWorkLocked()

	for _, name := range names {
		f := reflect.ValueOf(s).Elem().FieldByName(name)
		if !f.IsZero() {
			t.Fatalf("field %s is not zero after clearWorkLocked", name)
		}
	}
}

// TestDiscoveryRefusalLogsNothing checks that a refused identity-list read
// during discovery, which has no operation client, writes no "operation
// failed" line that would look like a failed tool call.
func TestDiscoveryRefusalLogsNothing(t *testing.T) {
	f, _, sink := newLoggedRefreshTest(t)
	f.p.FailAlways(http.MethodGet, "/api/auth/representatives", http.StatusForbidden, "TOPSECRET")
	f.p.ResetRequests()

	err := f.c.Rediscover(context.Background(), runService)
	if CodeOf(err) != CodeResourceDenied {
		t.Fatalf("a discovery the portal refused gave code %q, want %q",
			CodeOf(err), CodeResourceDenied)
	}
	if err == nil || err.Error() != "resource_denied: the portal refused this request" {
		t.Fatalf("a discovery the portal refused did not give our own resource refusal")
	}
	if got := livenessCount(f.p); got != 1 {
		t.Fatalf("the core checked the session %d time(s), want once", got)
	}
	if records := sink.withMessage("operation failed"); len(records) != 0 {
		t.Fatalf("a refused discovery logged %d operation failed line(s), want none", len(records))
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a refused discovery left the service in state %q, want %q", got, StateConnected)
	}
}

// TestCorePlatformIndex checks that New derives the same immutable platform
// index from Options.Policies, keeps it after the caller mutates its slices,
// and initializes an empty index for the bare test fixture.
func TestCorePlatformIndex(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	alpha := namedService{testService: newTestService(p), name: "alpha"}
	beta := namedService{testService: newTestService(p), name: "beta"}

	pa := goodPolicy()
	pa.Platforms = PlatformClaims{
		Hosts:            []string{"alpha.example"},
		Codes:            []string{"ALPHA-1"},
		PracticeRegCodes: []string{"00010001"},
	}
	pb := goodPolicy()
	pb.Platforms = PlatformClaims{
		Hosts:            []string{"beta.example"},
		Codes:            []string{"BETA-1"},
		PracticeRegCodes: []string{"00020002"},
	}
	opts := testCoreOptions(st, p, alpha, beta)
	opts.Policies = map[string]Policy{"alpha": pa, "beta": pb}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	defer c.Close()
	if c.platforms == nil {
		t.Fatal("New did not initialize the core platform index")
	}
	wantPlatformMatch(t, c.platforms, "alpha.example", "", "alpha", "host")
	wantPlatformMatch(t, c.platforms, "beta.example", "", "beta", "host")
	wantPlatformMatch(t, c.platforms, "unknown.example", "00010001", "alpha", "organization_reg_code")
	wantPlatformMatch(t, c.platforms, "unknown.example", "00020002", "beta", "organization_reg_code")

	// The index and the core's copied policy must not borrow the caller's
	// slices.
	pa.Platforms.Hosts[0] = "stolen.example"
	pa.Platforms.Codes[0] = "STOLEN"
	pa.Platforms.PracticeRegCodes[0] = "99999999"
	wantPlatformMatch(t, c.platforms, "alpha.example", "", "alpha", "host")
	wantPlatformMatch(t, c.platforms, "stolen.example", "", "", "none")
	wantPlatformMatch(t, c.platforms, "", "00010001", "alpha", "organization_reg_code")
	wantPlatformMatch(t, c.platforms, "", "99999999", "", "none")

	bare, err := New(testCoreOptions(st, p, newTestService(p)))
	if err != nil {
		t.Fatalf("New of a bare fixture returned an error: %v", err)
	}
	defer bare.Close()
	if bare.platforms == nil {
		t.Fatal("New of a bare fixture did not initialize an empty platform index")
	}
	wantPlatformMatch(t, bare.platforms, "alpha.example", "", "", "none")
}

// TestClaimCollision checks that New refuses duplicate platform claims within
// and across services, even though services start disabled, and that the three
// claim namespaces remain separate.
func TestClaimCollision(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	alpha := namedService{testService: newTestService(p), name: "alpha"}
	beta := namedService{testService: newTestService(p), name: "beta"}

	cases := []struct {
		name  string
		alpha PlatformClaims
		beta  PlatformClaims
		want  string
	}{
		{
			"duplicate host inside one service",
			PlatformClaims{Hosts: []string{"dup.example", "dup.example"}},
			PlatformClaims{},
			`bad_request: policy for service "alpha" is invalid`,
		},
		{
			"duplicate host across services",
			PlatformClaims{Hosts: []string{"same.example"}},
			PlatformClaims{Hosts: []string{"same.example"}},
			`bad_request: duplicate platform host`,
		},
		{
			"duplicate code inside one service",
			PlatformClaims{Codes: []string{"C1", "C1"}},
			PlatformClaims{},
			`bad_request: policy for service "alpha" is invalid`,
		},
		{
			"duplicate code across services",
			PlatformClaims{Codes: []string{"C1"}},
			PlatformClaims{Codes: []string{"C1"}},
			`bad_request: duplicate platform code`,
		},
		{
			"duplicate practice inside one service",
			PlatformClaims{PracticeRegCodes: []string{"00012345", "00012345"}},
			PlatformClaims{},
			`bad_request: policy for service "alpha" is invalid`,
		},
		{
			"duplicate practice across services",
			PlatformClaims{PracticeRegCodes: []string{"00012345"}},
			PlatformClaims{PracticeRegCodes: []string{"00012345"}},
			`bad_request: duplicate practice registration`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pa := goodPolicy()
			pa.Platforms = tc.alpha
			pb := goodPolicy()
			pb.Platforms = tc.beta
			opts := testCoreOptions(st, p, alpha, beta)
			opts.Policies = map[string]Policy{"alpha": pa, "beta": pb}
			c, err := New(opts)
			if c != nil {
				c.Close()
				t.Fatal("New returned a core together with a duplicate-claim error")
			}
			if err == nil || err.Error() != tc.want {
				t.Fatalf("New error = %v, want %q", err, tc.want)
			}
			if CodeOf(err) != CodeBadRequest {
				t.Fatalf("error code = %q, want %q", CodeOf(err), CodeBadRequest)
			}
		})
	}

	// One string may appear in different namespaces: hosts, optional codes
	// and practice registrations do not collide with one another.
	pa := goodPolicy()
	pa.Platforms = PlatformClaims{
		Hosts: []string{"clinic.example"},
		Codes: []string{"12345678"},
	}
	pb := goodPolicy()
	pb.Platforms = PlatformClaims{
		Codes:            []string{"clinic.example"},
		PracticeRegCodes: []string{"12345678"},
	}
	opts := testCoreOptions(st, p, alpha, beta)
	opts.Policies = map[string]Policy{"alpha": pa, "beta": pb}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New refused separate claim namespaces: %v", err)
	}
	defer c.Close()
	if c.platforms == nil {
		t.Fatal("New did not initialize the platform index")
	}
	wantPlatformMatch(t, c.platforms, "clinic.example", "", "alpha", "host")
	wantPlatformMatch(t, c.platforms, "", "12345678", "beta", "organization_reg_code")
}

// noRefreshService is a Service that implements no Refresher: it can run only
// as a probing or passive portal, never as a renewing one.
type noRefreshService struct{}

func (noRefreshService) Name() string          { return "noref" }
func (noRefreshService) Title() string         { return "No Refresh" }
func (noRefreshService) Origin() string        { return "https://portal.example" }
func (noRefreshService) Endpoints() []Endpoint { return nil }
func (noRefreshService) CompleteLogin(context.Context, Client) (Actor, time.Time, error) {
	return Actor{}, time.Time{}, nil
}
func (noRefreshService) Liveness(context.Context, Client) (time.Time, error) {
	return time.Time{}, nil
}

// TestMissingRefresher checks that Renew requires the service to implement the
// optional Refresher, both for an explicit policy and for the legacy bare
// fixture that defaults to Renew, while Probe without it is accepted.
func TestMissingRefresher(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	def := noRefreshService{}

	want := `bad_request: service "noref" renews without a refresher`
	t.Run("explicit renew", func(t *testing.T) {
		opts := testCoreOptions(st, p, def)
		opts.Policies = map[string]Policy{def.Name(): goodPolicy()}
		c, err := New(opts)
		if c != nil {
			c.Close()
			t.Fatal("New returned a core for Renew without a Refresher")
		}
		if err == nil || err.Error() != want {
			t.Fatalf("New returned %v, want %q", err, want)
		}
		if CodeOf(err) != CodeBadRequest {
			t.Fatalf("New gave code %q, want %q", CodeOf(err), CodeBadRequest)
		}
	})
	t.Run("legacy bare renew", func(t *testing.T) {
		c, err := New(testCoreOptions(st, p, def))
		if c != nil {
			c.Close()
			t.Fatal("New returned a core for the legacy Renew default without a Refresher")
		}
		if err == nil || err.Error() != want {
			t.Fatalf("New returned %v, want %q", err, want)
		}
	})
	t.Run("probe accepted", func(t *testing.T) {
		probe := goodPolicy()
		probe.Session = SessionPolicy{Mode: Probe, Every: 9 * time.Minute, Estimate: 14 * time.Minute}
		opts := testCoreOptions(st, p, def)
		opts.Policies = map[string]Policy{def.Name(): probe}
		c, err := New(opts)
		if err != nil {
			t.Fatalf("New refused a Probe policy without a Refresher: %v", err)
		}
		if c == nil {
			t.Fatal("New returned no core for a Probe policy")
		}
		c.Close()
	})
}

// adoptionSession builds one stored session row for the adoption tests.
func adoptionSession(t *testing.T, p *fakeportal.Portal, expiresAt int64, binding string, at time.Time) store.Session {
	t.Helper()
	p.AddPerson(testPrincipalID, runPrincipalName)
	return store.Session{
		Service:     runService,
		UserAgent:   DefaultUserAgent,
		Cookies:     []store.Cookie{{Name: "__Host-SESSION", Value: p.NewSession(testPrincipalID), Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true, Expires: at.Add(72 * time.Hour).Unix()}},
		ExpiresAt:   expiresAt,
		RefreshedAt: at.Unix(),
		CreatedAt:   at.Unix(),
		Binding:     binding,
	}
}

// TestAdoptSessionPolicy checks the policy rules of the adoption hook: a
// legacy binding is resolved before the caps apply, the configured estimate
// fills a missing expiry, an elapsed deadline is refused before saving, and a
// capped expiry keeps its capped basis.
func TestAdoptSessionPolicy(t *testing.T) {
	principal := Actor{ID: testPrincipalID, Name: runPrincipalName, Kind: "person", Relation: "SELF"}
	t.Run("legacy binding resolves and caps", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		def := newTestService(p)
		policy := renewPolicyWithMaxAge(t, def, 12*time.Hour)
		c := newCoreWithPolicy(t, st, p, def, policy)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service: %v", err)
		}
		now := p.Clock.Now()
		sess := adoptionSession(t, p, now.Add(24*time.Hour).Unix(), "", now)
		if err := c.adoptSession(runService, principal, sess); err != nil {
			t.Fatalf("adoptSession returned an error: %v", err)
		}
		want := now.Add(-LoginTimeout).Add(12 * time.Hour)
		status := recoveryStatus(t, c)
		if !status.ExpiresAt.Equal(want) {
			t.Fatalf("a legacy adopted session expires %v after now, want the 12 h cap from the legacy anchor",
				status.ExpiresAt.Sub(now))
		}
		if status.ExpiryBasis != "capped" {
			t.Fatalf("a capped legacy adopted session has basis %q, want %q", status.ExpiryBasis, "capped")
		}
		row, err := st.LoadSession(runService)
		if err != nil {
			t.Fatalf("LoadSession returned an error: %v", err)
		}
		if row.Binding != "govsso" || row.ExpiresAt != want.Unix() {
			t.Fatal("the adopted legacy session did not record its resolved binding and capped expiry")
		}
	})
	t.Run("capped basis is preserved", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		def := newTestService(p)
		policy := renewPolicyWithMaxAge(t, def, 12*time.Hour)
		c := newCoreWithPolicy(t, st, p, def, policy)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service: %v", err)
		}
		now := p.Clock.Now()
		sess := adoptionSession(t, p, now.Add(24*time.Hour).Unix(), "govsso", now)
		if err := c.adoptSession(runService, principal, sess); err != nil {
			t.Fatalf("adoptSession returned an error: %v", err)
		}
		status := recoveryStatus(t, c)
		if status.ExpiryBasis != "capped" {
			t.Fatalf("a capped adopted session has basis %q, want %q", status.ExpiryBasis, "capped")
		}
	})
	t.Run("missing expiry uses estimate", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		def := newTestService(p)
		policy := probePolicyWithEstimate(t, def, 14*time.Minute)
		c := newCoreWithPolicy(t, st, p, def, policy)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service: %v", err)
		}
		now := p.Clock.Now()
		sess := adoptionSession(t, p, 0, "", now)
		if err := c.adoptSession(runService, principal, sess); err != nil {
			t.Fatalf("adoptSession returned an error: %v", err)
		}
		want := now.Add(14 * time.Minute)
		status := recoveryStatus(t, c)
		if !status.ExpiresAt.Equal(want) {
			t.Fatalf("a missing expiry adopted session expires %v after now, want the 14 m estimate",
				status.ExpiresAt.Sub(now))
		}
		if status.ExpiryBasis != "estimated" {
			t.Fatalf("an estimated adopted session has basis %q, want %q", status.ExpiryBasis, "estimated")
		}
		row, err := st.LoadSession(runService)
		if err != nil {
			t.Fatalf("LoadSession returned an error: %v", err)
		}
		if row.ExpiresAt != want.Unix() {
			t.Fatal("the adopted session did not store the estimated expiry")
		}
	})
	t.Run("replaced historic binding is rejected before saving", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		def := namedService{testService: newTestService(p), name: "health"}
		binding, ok := testGovssoBinding(def, false)
		if !ok || binding.Key != "smit" {
			t.Fatal("the test service has no replacement SMIT binding")
		}
		policy := Policy{
			Login:   LoginPlan{Bindings: []authn.Binding{binding}},
			Session: SessionPolicy{Mode: Renew, Margin: RefreshMargin},
		}
		c := newCoreWithPolicy(t, st, p, def, policy)
		if err := c.Enable("health", "admin"); err != nil {
			t.Fatalf("enabling the service: %v", err)
		}
		now := p.Clock.Now()
		sess := adoptionSession(t, p, now.Add(24*time.Hour).Unix(), "", now)
		err := c.adoptSession("health", principal, sess)
		if err == nil || err.Error() != "bad_request: session binding is not available" {
			t.Fatalf("adopting a legacy session on a replaced route returned %v, want %q",
				err, "bad_request: session binding is not available")
		}
		if _, err := st.LoadSession("health"); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("a session on a replaced historic route was saved")
		}
	})
	t.Run("unknown explicit binding is rejected before saving", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		def := newTestService(p)
		policy := renewPolicyWithMaxAge(t, def, 12*time.Hour)
		c := newCoreWithPolicy(t, st, p, def, policy)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service: %v", err)
		}
		now := p.Clock.Now()
		sess := adoptionSession(t, p, now.Add(24*time.Hour).Unix(), "ghost", now)
		err := c.adoptSession(runService, principal, sess)
		if err == nil || err.Error() != "bad_request: session binding is not available" {
			t.Fatalf("adopting a session with an unknown binding returned %v, want %q",
				err, "bad_request: session binding is not available")
		}
		if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("a session with an unknown binding was saved")
		}
	})
	t.Run("unlisted service legacy binding is rejected before saving", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		def := namedService{testService: newTestService(p), name: "unlisted"}
		policy := renewPolicyWithMaxAge(t, def, 12*time.Hour)
		policy.Platforms = PlatformClaims{Hosts: []string{"unlisted.example"}}
		c := newCoreWithPolicy(t, st, p, def, policy)
		if err := c.Enable("unlisted", "admin"); err != nil {
			t.Fatalf("enabling the service: %v", err)
		}
		now := p.Clock.Now()
		sess := adoptionSession(t, p, now.Add(24*time.Hour).Unix(), "", now)
		err := c.adoptSession("unlisted", principal, sess)
		if err == nil || err.Error() != "bad_request: session binding is not available" {
			t.Fatalf("adopting a legacy session for an unlisted service returned %v, want %q",
				err, "bad_request: session binding is not available")
		}
		if _, err := st.LoadSession("unlisted"); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("a legacy session for an unlisted service was saved")
		}
	})
	t.Run("elapsed deadline is rejected before saving", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		def := newTestService(p)
		policy := renewPolicyWithMaxAge(t, def, 12*time.Hour)
		c := newCoreWithPolicy(t, st, p, def, policy)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service: %v", err)
		}
		now := p.Clock.Now()
		sess := adoptionSession(t, p, now.Add(-time.Minute).Unix(), "govsso", now)
		err := c.adoptSession(runService, principal, sess)
		if err == nil || err.Error() != "not_connected: session expired" {
			t.Fatalf("adopting an elapsed session returned %v, want %q", err, "not_connected: session expired")
		}
		if code := CodeOf(err); code != CodeNotConnected {
			t.Fatalf("adopting an elapsed session gave code %q, want %q", code, CodeNotConnected)
		}
		if got := stateOf(testSvc(t, c)); got == StateConnected {
			t.Fatal("an elapsed adopted session connected the service")
		}
		if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("an elapsed adopted session was saved")
		}
	})
}

// cardStateOf reads a service's stored card enrollment, failing on a store
// error without printing any stored value.
func cardStateOf(t *testing.T, st *store.Store, service string) store.CardState {
	t.Helper()
	got, err := st.CardState(service)
	if err != nil {
		t.Fatalf("CardState returned an error: %v", err)
	}
	return got
}

// expectCardState checks the exact card enrollment of a service. The owner is
// compared without ever printing a personal code.
func expectCardState(t *testing.T, what string, got store.CardState, wantOwner, wantState, wantStop string) {
	t.Helper()
	if got.Owner != wantOwner {
		if wantOwner == "" {
			t.Errorf("%s: card owner is not empty", what)
		} else if got.Owner == "" {
			t.Errorf("%s: card owner is empty", what)
		} else {
			t.Errorf("%s: card owner does not match", what)
		}
	}
	if got.State != wantState {
		t.Errorf("%s: card state is %q, want %q", what, got.State, wantState)
	}
	if got.Stop != wantStop {
		t.Errorf("%s: card stop is %q, want %q", what, got.Stop, wantStop)
	}
}

// newCardCoreWith starts a card-configured core on an existing store, so that
// restart tests reopen the same saved state.
func newCardCoreWith(t *testing.T, st *store.Store, p *fakeportal.Portal, signer CardSigner, tweak func(*Options)) *Core {
	t.Helper()
	def := newTestService(p)
	opts := testCoreOptions(st, p, def)
	opts.Policies = testLoginPoliciesFor(def)
	opts.Card = signer
	opts.CardServices = []string{runService}
	if tweak != nil {
		tweak(&opts)
	}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	return c
}

// newCardCoreFor starts a card-configured core for one explicit service
// definition, so a test can use a self-only or other scripted plugin.
func newCardCoreFor(t *testing.T, st *store.Store, p *fakeportal.Portal, def Service, signer CardSigner) *Core {
	t.Helper()
	opts := testCoreOptions(st, p, def)
	opts.Policies = testLoginPoliciesFor(def)
	opts.Card = signer
	opts.CardServices = []string{runService}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	return c
}

// enrollCardOwner completes one owner login on a card-configured service and
// asserts the saved enrollment.
func enrollCardOwner(t *testing.T, c *Core, p *fakeportal.Portal, st *store.Store) {
	t.Helper()
	completeLogin(t, c, p, registryOwnerCode)
	expectCardState(t, "after the owner login", cardStateOf(t, st, runService),
		registryOwnerCode, "enrolled", "")
}

// expireForTest ends the service's current session with one explicit cause.
func expireForTest(t *testing.T, c *Core, s *svc, cause expiryCause) {
	t.Helper()
	s.mu.Lock()
	if s.sess == nil {
		s.mu.Unlock()
		t.Fatal("the service has no session to expire")
	}
	gen := s.gen
	s.mu.Unlock()
	if !c.expire(s, gen, cause) {
		t.Fatal("expire did not end the service's session")
	}
}

// TestDisableReenableNoAutologin checks that disabling clears the card
// enrollment and eligibility together with the session, and that re-enabling
// or restarting never enrolls the service or admits an automatic card login.
func TestDisableReenableNoAutologin(t *testing.T) {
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

	if err := c.Disable(runService, "admin"); err != nil {
		t.Fatalf("Disable returned an error: %v", err)
	}
	expectCardState(t, "after Disable", cardStateOf(t, st, runService), "", "off", "")
	if _, ok := storedRow(t, st); ok {
		t.Fatal("Disable left a stored session")
	}

	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("Enable returned an error: %v", err)
	}
	expectCardState(t, "after re-enable", cardStateOf(t, st, runService), "", "off", "")
	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if status.CardEligible || status.CardStop != "" {
		t.Fatalf("a re-enabled service reports card eligible=%v stop=%q, want false and empty",
			status.CardEligible, status.CardStop)
	}
	if id, err := c.BeginLogin(runService, LoginOptions{Source: AutomaticCard}); err == nil || id != "" {
		t.Fatal("automatic card login was admitted after disable and re-enable")
	}

	c.Close()
	p.ResetRequests()
	restarted := newCardCoreWith(t, st, p, signer, nil)
	expectCardState(t, "after the restart", cardStateOf(t, st, runService), "", "off", "")
	status, err = restarted.Status(runService)
	if err != nil {
		t.Fatalf("Status after the restart returned an error: %v", err)
	}
	if status.CardEligible || status.CardStop != "" {
		t.Fatalf("a restarted service reports card eligible=%v stop=%q, want false and empty",
			status.CardEligible, status.CardStop)
	}
	if id, err := restarted.BeginLogin(runService, LoginOptions{Source: AutomaticCard}); err == nil || id != "" {
		t.Fatal("automatic card login was admitted after a restart following disable")
	}
	if n := len(p.Requests()); n != 0 {
		t.Fatalf("the restart sent %d requests, want none", n)
	}

	t.Run("low-level disable clears card state", func(t *testing.T) {
		p2, signer2 := cardPortal(t)
		c2, st2 := newCardCore(t, p2, func(o *Options) {
			o.Card = signer2
			o.CardServices = []string{runService}
		})
		enableCardService(t, c2)
		enrollCardOwner(t, c2, p2, st2)
		if err := st2.SetCardState(runService, store.CardState{
			Owner: registryOwnerCode, State: "eligible",
		}); err != nil {
			t.Fatalf("SetCardState returned an error: %v", err)
		}
		if err := st2.SetServiceEnabled(runService, false, nil); err != nil {
			t.Fatalf("SetServiceEnabled(false) returned an error: %v", err)
		}
		expectCardState(t, "after SetServiceEnabled(false)", cardStateOf(t, st2, runService), "", "off", "")
		if err := st2.SetServiceEnabled(runService, true, nil); err != nil {
			t.Fatalf("SetServiceEnabled(true) returned an error: %v", err)
		}
		expectCardState(t, "after SetServiceEnabled(true)", cardStateOf(t, st2, runService), "", "off", "")
	})

	t.Run("card stop codes are a fixed allowlist", func(t *testing.T) {
		st := testStore(t)
		if err := st.SetServiceEnabled(runService, true, nil); err != nil {
			t.Fatalf("SetServiceEnabled returned an error: %v", err)
		}
		if err := st.SetCardState(runService, store.CardState{
			Owner: registryOwnerCode, State: "enrolled",
		}); err != nil {
			t.Fatalf("SetCardState enrolled returned an error: %v", err)
		}
		if err := st.SetCardState(runService, store.CardState{
			Owner: registryOwnerCode, State: "suspended", Stop: "1234",
		}); err == nil {
			t.Fatal("SetCardState accepted a PIN-shaped stop code")
		}
		if err := st.SetCardState(runService, store.CardState{
			Owner: registryOwnerCode, State: "suspended", Stop: "arbitrary_note",
		}); err == nil {
			t.Fatal("SetCardState accepted an arbitrary stop string")
		}
		expectCardState(t, "after refused stop codes", cardStateOf(t, st, runService),
			registryOwnerCode, "enrolled", "")
		if err := st.SetCardState(runService, store.CardState{
			Owner: registryOwnerCode, State: "suspended", Stop: "wrong_pin",
		}); err != nil {
			t.Fatalf("SetCardState refused a fixed stop code: %v", err)
		}
		expectCardState(t, "after the fixed stop code", cardStateOf(t, st, runService),
			registryOwnerCode, "suspended", "wrong_pin")
	})
}

package tara

import (
	"context"
	"database/sql"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
	"github.com/EmpiresHQ/tara-broker/testutil/storetest"
)

// The two synthetic phone hints the observation tests report; neither is a
// real number and no failure message prints one.
const (
	selfPhoneOne = "+37250000000"
	selfPhoneTwo = "+37250000001"
)

// reportHook is the callback a test service runs after a successful portal
// method, so that the test reports the self evidence a parser would have found
// in the same response.
type reportHook func(c Client) error

// selfHooks collects the reporting hooks of one test service.
type selfHooks struct {
	complete reportHook
	refresh  reportHook
	liveness reportHook
}

// selfService wraps the non-identity test plugin and runs a test hook after a
// successful portal method. It has no IdentityService, so only an explicit
// self report can record a registry observation.
type selfService struct {
	*plainService
	hooks selfHooks
}

var _ Service = (*selfService)(nil)

func (s *selfService) CompleteLogin(ctx context.Context, c Client) (Actor, time.Time, error) {
	actor, exp, err := s.plainService.CompleteLogin(ctx, c)
	if err != nil {
		return Actor{}, time.Time{}, err
	}
	if s.hooks.complete != nil {
		if herr := s.hooks.complete(c); herr != nil {
			return Actor{}, time.Time{}, herr
		}
	}
	return actor, exp, nil
}

func (s *selfService) Refresh(ctx context.Context, c Client) (time.Time, error) {
	exp, err := s.plainService.Refresh(ctx, c)
	if err != nil {
		return time.Time{}, err
	}
	if s.hooks.refresh != nil {
		if herr := s.hooks.refresh(c); herr != nil {
			return time.Time{}, herr
		}
	}
	return exp, nil
}

func (s *selfService) Liveness(ctx context.Context, c Client) (time.Time, error) {
	exp, err := s.plainService.Liveness(ctx, c)
	if err != nil {
		return time.Time{}, err
	}
	if s.hooks.liveness != nil {
		if herr := s.hooks.liveness(c); herr != nil {
			return time.Time{}, herr
		}
	}
	return exp, nil
}

// reportedSelf is the actor a parser reports for the synthetic owner.
func reportedSelf(name string) Actor {
	return Actor{ID: registryOwnerCode, Name: name, Kind: "person", Relation: "SELF"}
}

// openSelfStore opens a store in a directory the test keeps the path of, so
// that owner_contact can be read once the core and the store are closed.
func openSelfStore(t *testing.T, dir string) *store.Store {
	t.Helper()
	st := storetest.Open(t, dir)
	t.Cleanup(func() { st.Close() })
	return st
}

// connectSelfSession adopts a live session for the canonical synthetic owner
// with a long enough lifetime that no background refresh interferes.
func connectSelfSession(t *testing.T, c *Core, p *fakeportal.Portal) {
	t.Helper()
	now := p.Clock.Now()
	p.SetTTL(72 * time.Hour)
	p.AddPerson(registryOwnerCode, "")
	value := p.NewSession(registryOwnerCode)
	cookies := []store.Cookie{{
		Name:     "__Host-SESSION",
		Value:    value,
		Domain:   "portal.test",
		HostOnly: true,
		Path:     "/",
		Secure:   true,
		HTTPOnly: true,
		Expires:  now.Add(72 * time.Hour).Unix(),
	}}
	err := c.adoptSession(runService,
		Actor{ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF"},
		store.Session{
			Service:     runService,
			UserAgent:   DefaultUserAgent,
			Cookies:     cookies,
			ExpiresAt:   now.Add(48 * time.Hour).Unix(),
			RefreshedAt: now.Unix(),
			CreatedAt:   now.Unix(),
		})
	if err != nil {
		t.Fatalf("adopting a self test session returned an error")
	}
}

// newSelfExecTest builds a connected core as the canonical synthetic owner on
// a store in a directory the test can reopen, with a reporting test service.
func newSelfExecTest(t *testing.T, hooks selfHooks) (*execTest, *selfService, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	st := openSelfStore(t, dir)
	p := fakeportal.New(t)
	svc := &selfService{plainService: &plainService{inner: newTestService(p)}, hooks: hooks}
	c := newTestCore(t, st, p, svc)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the test service returned an error")
	}
	connectSelfSession(t, c, p)
	p.ResetRequests()
	return &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: p.Clock.Now()}, svc, dir
}

// seedSelfIdentity files one earlier registry sighting of the synthetic owner.
func seedSelfIdentity(t *testing.T, st *store.Store, at int64, name string) {
	t.Helper()
	row := store.ActorRow{
		ID: registryOwnerCode, Name: name, Kind: "person", Relation: "SELF",
		Switchable: string(SwitchUnknown), CheckedAt: at,
	}
	if err := st.ObservePerson(runService, registryOwnerCode, row, ""); err != nil {
		t.Fatalf("seeding the identity registry returned an error")
	}
}

// selfIdentity returns the registry row of the synthetic owner, if any.
func selfIdentity(t *testing.T, st *store.Store) (store.KnownIdentity, bool) {
	t.Helper()
	ids, err := st.KnownIdentities()
	if err != nil {
		t.Fatalf("reading the identity registry returned an error")
	}
	for _, id := range ids {
		if id.IDCode == registryOwnerCode {
			return id, true
		}
	}
	return store.KnownIdentity{}, false
}

// selfIdentityCount returns how many registry rows exist.
func selfIdentityCount(t *testing.T, st *store.Store) int {
	t.Helper()
	ids, err := st.KnownIdentities()
	if err != nil {
		t.Fatalf("reading the identity registry returned an error")
	}
	return len(ids)
}

// checkSelfSource asserts the single principal source of the synthetic owner.
func checkSelfSource(t *testing.T, id store.KnownIdentity, name string, first, last int64) {
	t.Helper()
	if len(id.Sources) != 1 {
		t.Fatalf("identity has %d sources, want 1", len(id.Sources))
	}
	src := id.Sources[0]
	if src.Service != runService || src.Role != "principal" {
		t.Fatalf("identity source is service %q role %q, want %q and %q", src.Service, src.Role, runService, "principal")
	}
	if src.Name != name {
		t.Fatal("identity source name does not match the reported self name")
	}
	if src.FirstSeen != first || src.LastSeen != last {
		t.Fatalf("identity source first/last seen = %d/%d, want %d/%d", src.FirstSeen, src.LastSeen, first, last)
	}
}

// refreshNow runs one refresh of the test service synchronously on its live
// session, without waiting for the worker timer.
func refreshNow(t *testing.T, f *execTest) {
	t.Helper()
	f.s.mu.Lock()
	sess, gen := f.s.sess, f.s.gen
	f.s.mu.Unlock()
	if sess == nil {
		t.Fatal("the test service has no live session")
	}
	f.c.refresh(f.s, sess, gen)
}

// newSelfLoginTest builds a started core on a fresh store and fake portal with
// the reporting test service enabled for a login of the canonical owner.
func newSelfLoginTest(t *testing.T, hooks selfHooks) (*Core, *fakeportal.Portal, *store.Store) {
	t.Helper()
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, "")
	st := testStore(t)
	svc := &selfService{plainService: &plainService{inner: newTestService(p)}, hooks: hooks}
	c := newTestCore(t, st, p, svc)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the test service returned an error")
	}
	return c, p, st
}

// runPortalLogin walks one QR login to its end and returns the final view.
func runPortalLogin(t *testing.T, c *Core, p *fakeportal.Portal, person string) LoginView {
	t.Helper()
	p.LoginAs(person)
	p.ResetRequests()
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Confirm()
	// Wait for the deadline watcher and the poll wait, then fire exactly one
	// poll. The proof and publication that follow need no further tick, so the
	// clock stays frozen there and all stored timestamps are deterministic.
	p.Clock.WaitWaiters(t, 2)
	p.Clock.Advance(LoginPoll)
	eventually(t, "the portal login did not finish", func() bool {
		return loginIsOver(loginOf(c).State)
	})
	return loginOf(c)
}

// newSelfRecoveryTest seeds a store and fake portal for a restart of a session
// of the canonical synthetic owner, with a reporting test service.
func newSelfRecoveryTest(t *testing.T, hooks selfHooks) (*Core, *fakeportal.Portal, *store.Store) {
	t.Helper()
	p := fakeportal.New(t)
	p.SetTTL(72 * time.Hour)
	p.AddPerson(registryOwnerCode, "")
	st := testStore(t)
	now := p.Clock.Now()
	value := p.NewSession(registryOwnerCode)
	if err := st.SetServiceEnabled(runService, true, nil); err != nil {
		t.Fatalf("seeding the enabled flag returned an error")
	}
	err := st.SaveLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, store.Session{
		Service:   runService,
		UserAgent: DefaultUserAgent,
		Cookies: []store.Cookie{{
			Name: "__Host-SESSION", Value: value, Domain: "portal.test", HostOnly: true,
			Path: "/", Secure: true, HTTPOnly: true, Expires: now.Add(72 * time.Hour).Unix(),
		}},
		ExpiresAt:   now.Add(48 * time.Hour).Unix(),
		RefreshedAt: now.Unix(),
		CreatedAt:   now.Unix(),
	})
	if err != nil {
		t.Fatalf("seeding the stored session returned an error")
	}
	p.ResetRequests()
	svc := &selfService{plainService: &plainService{inner: newTestService(p)}, hooks: hooks}
	c := newTestCore(t, st, p, svc)
	return c, p, st
}

// ownerContactRow is the singleton owner_contact row read after the store has
// been closed. Failure messages never print its values.
type ownerContactRow struct {
	mode, manualCode, phone, phoneHint string
	personID, hintPersonID             sql.NullInt64
	revision                           int64
}

// readOwnerContact reads the singleton owner_contact row after the store has
// been closed.
func readOwnerContact(t *testing.T, dir string) ownerContactRow {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("opening the store file returned an error")
	}
	defer db.Close()
	var row ownerContactRow
	if err := db.QueryRow(
		`SELECT mode, person_id, manual_code, phone, hint_person_id, phone_hint, revision
		 FROM owner_contact WHERE id = 1`).
		Scan(&row.mode, &row.personID, &row.manualCode, &row.phone,
			&row.hintPersonID, &row.phoneHint, &row.revision); err != nil {
		t.Fatalf("reading the owner contact row failed")
	}
	return row
}

func TestReportedSelfMatchesPrincipal(t *testing.T) {
	t.Run("login", func(t *testing.T) {
		hooks := selfHooks{complete: func(c Client) error {
			return ReportSelf(c, reportedSelf(registryOwnerName), "")
		}}
		c, p, st := newSelfLoginTest(t, hooks)
		view := runPortalLogin(t, c, p, registryOwnerCode)
		if view.State != loginStateDone {
			t.Fatalf("a matching self report left the login in state %q, want %q", view.State, loginStateDone)
		}
		principal, err := st.LoadPrincipal(runService)
		if err != nil {
			t.Fatalf("LoadPrincipal returned an error")
		}
		if principal.ID != registryOwnerCode {
			t.Fatal("the stored principal is not the person who logged in")
		}
		if principal.Name != registryOwnerName {
			t.Fatal("the stored principal name does not match the reported self name")
		}
		id, ok := selfIdentity(t, st)
		if !ok {
			t.Fatal("a matching self report recorded no identity")
		}
		now := p.Clock.Now().Unix()
		checkSelfSource(t, id, registryOwnerName, now, now)
	})

	t.Run("login proof clock", func(t *testing.T) {
		// The driver must stop moving the fake clock once the proof starts:
		// the login writes the identity at the clock value it reads after
		// CompleteLogin, so an advancing driver makes that value depend on
		// how long the proof and the save happen to take.
		var proofAt atomic.Int64
		var p *fakeportal.Portal
		hooks := selfHooks{complete: func(c Client) error {
			if err := ReportSelf(c, reportedSelf(registryOwnerName), ""); err != nil {
				return err
			}
			proofAt.Store(p.Clock.Now().Unix())
			time.Sleep(20 * time.Millisecond)
			return nil
		}}
		c, portal, st := newSelfLoginTest(t, hooks)
		p = portal
		if view := runPortalLogin(t, c, p, registryOwnerCode); view.State != loginStateDone {
			t.Fatalf("a matching self report left the login in state %q, want %q", view.State, loginStateDone)
		}
		id, ok := selfIdentity(t, st)
		if !ok {
			t.Fatal("a matching self report recorded no identity")
		}
		at := proofAt.Load()
		checkSelfSource(t, id, registryOwnerName, at, at)
	})

	t.Run("login conflict", func(t *testing.T) {
		hooks := selfHooks{complete: func(c Client) error {
			return ReportSelf(c, Actor{
				ID: registryChildCode, Name: registryChildName, Kind: "person", Relation: "SELF",
			}, "")
		}}
		c, p, st := newSelfLoginTest(t, hooks)
		view := runPortalLogin(t, c, p, registryOwnerCode)
		if view.State != loginStateFailed || view.Error != loginMsgNotCompleted {
			t.Fatalf("a conflicting self report left the login in state %q with error %q, want %q and %q",
				view.State, view.Error, loginStateFailed, loginMsgNotCompleted)
		}
		status, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error")
		}
		if status.State != StateNotConnected {
			t.Fatalf("a conflicting self report left the service in state %q, want %q", status.State, StateNotConnected)
		}
		if _, ok := storedRow(t, st); ok {
			t.Fatal("a conflicting self report stored a session")
		}
		if n := selfIdentityCount(t, st); n != 0 {
			t.Fatalf("a rejected login recorded %d identity row(s), want none", n)
		}
	})

	t.Run("refresh", func(t *testing.T) {
		hooks := selfHooks{refresh: func(c Client) error {
			return ReportSelf(c, reportedSelf(registryOwnerName), "")
		}}
		f, _, _ := newSelfExecTest(t, hooks)
		seedSelfIdentity(t, f.st, f.now.Unix(), "Old Name")
		later := f.now.Add(time.Hour)
		f.p.Clock.Advance(time.Hour)

		refreshNow(t, f)

		id, ok := selfIdentity(t, f.st)
		if !ok {
			t.Fatal("a matching self report during refresh recorded no identity")
		}
		checkSelfSource(t, id, registryOwnerName, f.now.Unix(), later.Unix())
	})

	t.Run("refresh conflict", func(t *testing.T) {
		hooks := selfHooks{refresh: func(c Client) error {
			return ReportSelf(c, Actor{
				ID: registryChildCode, Name: registryChildName, Kind: "person", Relation: "SELF",
			}, "")
		}}
		f, _, _ := newSelfExecTest(t, hooks)
		seedSelfIdentity(t, f.st, f.now.Unix(), registryOwnerName)
		f.p.Clock.Advance(time.Hour)

		refreshNow(t, f)

		status, err := f.c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error")
		}
		if want := f.now.Add(48 * time.Hour); !status.ExpiresAt.Equal(want) {
			t.Fatal("a conflicting self report extended the session expiry")
		}
		if _, _, lastErr := refreshTiming(f.s); lastErr != CodeUpstream {
			t.Fatalf("a conflicting self report left the refresh error %q, want %q", lastErr, CodeUpstream)
		}
		id, ok := selfIdentity(t, f.st)
		if !ok {
			t.Fatal("the seeded owner identity is missing")
		}
		checkSelfSource(t, id, registryOwnerName, f.now.Unix(), f.now.Unix())
		if n := selfIdentityCount(t, f.st); n != 1 {
			t.Fatalf("a conflicting self report recorded an extra identity, count %d, want 1", n)
		}
	})

	t.Run("recovery", func(t *testing.T) {
		hooks := selfHooks{liveness: func(c Client) error {
			return ReportSelf(c, reportedSelf(registryOwnerName), "")
		}}
		c, p, st := newSelfRecoveryTest(t, hooks)
		p.WaitRequest(t, http.MethodGet, "/sso/token-info")
		c.Close()

		id, ok := selfIdentity(t, st)
		if !ok {
			t.Fatal("recovery with a matching self report recorded no identity")
		}
		now := p.Clock.Now().Unix()
		checkSelfSource(t, id, registryOwnerName, now, now)
	})

	t.Run("recovery conflict", func(t *testing.T) {
		hooks := selfHooks{liveness: func(c Client) error {
			return ReportSelf(c, Actor{
				ID: registryChildCode, Name: registryChildName, Kind: "person", Relation: "SELF",
			}, "")
		}}
		c, p, st := newSelfRecoveryTest(t, hooks)
		p.WaitRequest(t, http.MethodGet, "/sso/token-info")
		c.Close()

		s := testSvc(t, c)
		if got := stateOf(s); got == StateConnected {
			t.Fatalf("a conflicting self report still connected the service, state %q", got)
		}
		s.mu.Lock()
		backoff, lastErr := s.recoverBackoff, s.lastErr
		s.mu.Unlock()
		if backoff != RetryMin || lastErr != CodeUpstream {
			t.Fatal("a conflicting self report during recovery did not schedule a retry as an upstream failure")
		}
		if n := selfIdentityCount(t, st); n != 0 {
			t.Fatalf("a conflicting recovery recorded %d identity row(s), want none", n)
		}
	})

	t.Run("tool", func(t *testing.T) {
		f, _, _ := newSelfExecTest(t, selfHooks{})
		seedSelfIdentity(t, f.st, f.now.Unix(), "Old Name")
		later := f.now.Add(time.Hour)
		f.p.Clock.Advance(time.Hour)

		result, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				if rerr := ReportSelf(op.Client, reportedSelf(registryOwnerName), ""); rerr != nil {
					return nil, rerr
				}
				return "ok", nil
			})
		if err != nil {
			t.Fatalf("a tool with a matching self report returned code %q", CodeOf(err))
		}
		if result != "ok" {
			t.Fatal("a tool with a matching self report did not return its result")
		}
		id, ok := selfIdentity(t, f.st)
		if !ok {
			t.Fatal("a tool self report recorded no identity")
		}
		checkSelfSource(t, id, registryOwnerName, f.now.Unix(), later.Unix())
	})

	t.Run("tool conflict", func(t *testing.T) {
		f, _, _ := newSelfExecTest(t, selfHooks{})
		seedSelfIdentity(t, f.st, f.now.Unix(), registryOwnerName)
		f.p.Clock.Advance(time.Hour)
		trace := &hookTrace{}

		result, _, err := f.c.Run(context.Background(), runService, "", trace.hooks(),
			func(ctx context.Context, op *Op) (any, error) {
				if rerr := ReportSelf(op.Client, Actor{
					ID: registryChildCode, Name: registryChildName, Kind: "person", Relation: "SELF",
				}, ""); rerr != nil {
					return nil, rerr
				}
				return "ok", nil
			})
		if code := CodeOf(err); code != CodeUpstream {
			t.Fatalf("a conflicting tool report gave code %q, want %q", code, CodeUpstream)
		}
		if err == nil || err.Error() != "upstream_failure: reported identity does not match the principal" {
			t.Fatalf("a conflicting tool report did not give the fixed identity error")
		}
		if result != nil {
			t.Fatal("a conflicting self report returned data")
		}
		if got := trace.finishes(); got != 1 {
			t.Fatalf("Finish ran %d times, want once", got)
		}
		id, ok := selfIdentity(t, f.st)
		if !ok {
			t.Fatal("the seeded owner identity is missing")
		}
		checkSelfSource(t, id, registryOwnerName, f.now.Unix(), f.now.Unix())
		if n := selfIdentityCount(t, f.st); n != 1 {
			t.Fatalf("a conflicting tool report recorded an extra identity, count %d, want 1", n)
		}
	})

	t.Run("confirmation", func(t *testing.T) {
		hooks := selfHooks{liveness: func(c Client) error {
			return ReportSelf(c, reportedSelf(registryOwnerName), "")
		}}
		f, _, _ := newSelfExecTest(t, hooks)
		seedSelfIdentity(t, f.st, f.now.Unix(), "Old Name")
		f.p.Clock.Advance(time.Hour)
		f.p.FailAlways(http.MethodGet, "/api/data", http.StatusForbidden, "")

		_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) { return readDataOrDenied(ctx, op) })
		if code := CodeOf(err); code != CodeResourceDenied {
			t.Fatalf("a refused resource with a matching report gave code %q, want %q", code, CodeResourceDenied)
		}
		later := f.p.Clock.Now().Unix()
		id, ok := selfIdentity(t, f.st)
		if !ok {
			t.Fatal("a matching confirmation report recorded no identity")
		}
		checkSelfSource(t, id, registryOwnerName, f.now.Unix(), later)
	})

	t.Run("confirmation conflict", func(t *testing.T) {
		hooks := selfHooks{liveness: func(c Client) error {
			return ReportSelf(c, Actor{
				ID: registryChildCode, Name: registryChildName, Kind: "person", Relation: "SELF",
			}, "")
		}}
		f, _, _ := newSelfExecTest(t, hooks)
		seedSelfIdentity(t, f.st, f.now.Unix(), registryOwnerName)
		f.p.Clock.Advance(time.Hour)
		f.p.FailAlways(http.MethodGet, "/api/data", http.StatusForbidden, "")

		result, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) { return readDataOrDenied(ctx, op) })
		if code := CodeOf(err); code != CodeUpstream {
			t.Fatalf("a conflicting confirmation report gave code %q, want %q", code, CodeUpstream)
		}
		if err == nil || err.Error() != "upstream_failure: reported identity does not match the principal" {
			t.Fatalf("a conflicting confirmation report did not give the fixed identity error")
		}
		if result != nil {
			t.Fatal("a conflicting confirmation report returned data")
		}
		if got := stateOf(f.s); got != StateConnected {
			t.Fatalf("a conflicting confirmation report left the service in state %q, want %q", got, StateConnected)
		}
		id, ok := selfIdentity(t, f.st)
		if !ok {
			t.Fatal("the seeded owner identity is missing")
		}
		checkSelfSource(t, id, registryOwnerName, f.now.Unix(), f.now.Unix())
		if n := selfIdentityCount(t, f.st); n != 1 {
			t.Fatalf("a conflicting confirmation report recorded an extra identity, count %d, want 1", n)
		}
	})

	t.Run("tool identity conflict latched", func(t *testing.T) {
		f, _, _ := newSelfExecTest(t, selfHooks{})
		seedSelfIdentity(t, f.st, f.now.Unix(), registryOwnerName)
		f.p.Clock.Advance(time.Hour)

		result, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				if rerr := ReportSelf(op.Client, reportedSelf(registryOwnerName), ""); rerr != nil {
					return nil, rerr
				}
				// The plugin ignores the reporting error and returns data anyway.
				_ = ReportSelf(op.Client, Actor{
					ID: registryChildCode, Name: registryChildName, Kind: "person", Relation: "SELF",
				}, "")
				return "ok", nil
			})
		if err == nil || err.Error() != "upstream_failure: reported identity does not match the principal" {
			t.Fatal("a latched identity conflict did not give the fixed identity error")
		}
		if result != nil {
			t.Fatal("a latched identity conflict returned data")
		}
		id, ok := selfIdentity(t, f.st)
		if !ok {
			t.Fatal("the seeded owner identity is missing")
		}
		checkSelfSource(t, id, registryOwnerName, f.now.Unix(), f.now.Unix())
		if n := selfIdentityCount(t, f.st); n != 1 {
			t.Fatalf("a latched identity conflict recorded an extra identity, count %d, want 1", n)
		}
	})

	t.Run("child operation ignores report", func(t *testing.T) {
		f := newRegistryTest(t)
		f.p.Clock.Advance(time.Hour)

		result, _, err := f.c.Run(context.Background(), runService, registryChildCode, RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				if rerr := ReportSelf(op.Client, reportedSelf("A Owner Report"), ""); rerr != nil {
					return nil, rerr
				}
				return "ok", nil
			})
		if err != nil {
			t.Fatalf("an operation as the child returned code %q", CodeOf(err))
		}
		if result != "ok" {
			t.Fatal("an operation as the child did not return its result")
		}
		owner, ok := registryIdentity(t, f.st, registryOwnerCode)
		if !ok {
			t.Fatal("the seeded owner identity is missing")
		}
		if len(owner.Sources) != 1 || owner.Sources[0].Name != registryOwnerName {
			t.Fatal("an operation as the child published owner self evidence")
		}
	})

	t.Run("unsettled end check discards report", func(t *testing.T) {
		f := newRegistryTest(t)
		f.p.Clock.Advance(time.Hour)
		svc := testSvc(t, f.c)
		svc.mu.Lock()
		sess, gen := svc.sess, svc.gen
		svc.mu.Unlock()
		if sess == nil {
			t.Fatal("the connected service holds no session")
		}
		f.c.markUnsettled(svc, sess, gen)
		stored, err := f.st.LoadSession(runService)
		if err != nil {
			t.Fatalf("reading the stored session returned an error")
		}
		var cookie string
		for _, c := range stored.Cookies {
			if c.Name == "__Host-SESSION" {
				cookie = c.Value
			}
		}
		if cookie == "" {
			t.Fatal("the stored session holds no portal session cookie")
		}

		result, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				if rerr := ReportSelf(op.Client, reportedSelf("A Owner Report"), ""); rerr != nil {
					return nil, rerr
				}
				f.p.SetSubject(cookie, registryChildCode)
				return "ok", nil
			})
		if err == nil || err.Error() != "upstream_failure: identity changed during the call" {
			t.Fatal("an unsettled end check did not give the changed-identity error")
		}
		if result != nil {
			t.Fatal("an unsettled end check returned data")
		}
		owner, ok := registryIdentity(t, f.st, registryOwnerCode)
		if !ok {
			t.Fatal("the seeded owner identity is missing")
		}
		if len(owner.Sources) != 1 || owner.Sources[0].Name != registryOwnerName {
			t.Fatal("an unsettled end check published owner self evidence")
		}
	})
}

func TestReportedSelfStale(t *testing.T) {
	t.Run("refresh error response", func(t *testing.T) {
		fail := false
		hooks := selfHooks{refresh: func(c Client) error {
			if rerr := ReportSelf(c, reportedSelf(registryOwnerName), ""); rerr != nil {
				return rerr
			}
			if fail {
				return Errf(CodeUpstream, "the refresh answer was refused")
			}
			return nil
		}}
		f, _, _ := newSelfExecTest(t, hooks)
		seedSelfIdentity(t, f.st, f.now.Unix(), "Old Name")

		// Control: the same hook on a successful refresh does record the report.
		refreshNow(t, f)
		id, ok := selfIdentity(t, f.st)
		if !ok {
			t.Fatal("the control refresh recorded no identity")
		}
		checkSelfSource(t, id, registryOwnerName, f.now.Unix(), f.now.Unix())

		f.p.Clock.Advance(time.Hour)
		fail = true
		refreshNow(t, f)

		id, ok = selfIdentity(t, f.st)
		if !ok {
			t.Fatal("the control identity disappeared after a failed refresh")
		}
		checkSelfSource(t, id, registryOwnerName, f.now.Unix(), f.now.Unix())
	})

	t.Run("tool error response", func(t *testing.T) {
		f, _, _ := newSelfExecTest(t, selfHooks{})
		seedSelfIdentity(t, f.st, f.now.Unix(), registryOwnerName)
		f.p.Clock.Advance(time.Hour)

		_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				if rerr := ReportSelf(op.Client, reportedSelf("Late Name"), ""); rerr != nil {
					return nil, rerr
				}
				return nil, Errf(CodeBadRequest, "the handler refused")
			})
		if code := CodeOf(err); code != CodeBadRequest {
			t.Fatalf("a failing handler gave code %q, want %q", code, CodeBadRequest)
		}
		id, ok := selfIdentity(t, f.st)
		if !ok {
			t.Fatal("the seeded owner identity is missing")
		}
		checkSelfSource(t, id, registryOwnerName, f.now.Unix(), f.now.Unix())
	})

	t.Run("tool panic", func(t *testing.T) {
		f, _, _ := newSelfExecTest(t, selfHooks{})
		seedSelfIdentity(t, f.st, f.now.Unix(), registryOwnerName)
		f.p.Clock.Advance(time.Hour)

		_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				if rerr := ReportSelf(op.Client, reportedSelf("Late Name"), ""); rerr != nil {
					return nil, rerr
				}
				panic("secret handler detail")
			})
		if err == nil || err.Error() != "upstream_failure: internal error" {
			t.Fatalf("a panicking handler did not give the fixed internal error")
		}
		id, ok := selfIdentity(t, f.st)
		if !ok {
			t.Fatal("the seeded owner identity is missing")
		}
		checkSelfSource(t, id, registryOwnerName, f.now.Unix(), f.now.Unix())
	})

	t.Run("late refresh after disable", func(t *testing.T) {
		reported := make(chan struct{})
		proceed := make(chan struct{})
		var once sync.Once
		release := func() { once.Do(func() { close(proceed) }) }
		t.Cleanup(release)
		hooks := selfHooks{refresh: func(c Client) error {
			if rerr := ReportSelf(c, reportedSelf("Late Name"), ""); rerr != nil {
				return rerr
			}
			close(reported)
			<-proceed
			return nil
		}}
		f, _, _ := newSelfExecTest(t, hooks)
		seedSelfIdentity(t, f.st, f.now.Unix(), registryOwnerName)
		f.p.Clock.Advance(time.Hour)
		f.s.mu.Lock()
		sess, gen := f.s.sess, f.s.gen
		f.s.mu.Unlock()
		if sess == nil {
			t.Fatal("the test service has no live session")
		}

		done := make(chan struct{})
		go func() {
			f.c.refresh(f.s, sess, gen)
			close(done)
		}()
		select {
		case <-reported:
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("the refresh callback did not report within the real-time wait limit")
		}
		if err := f.c.Disable(runService, "admin"); err != nil {
			t.Fatalf("Disable returned an error")
		}
		release()
		select {
		case <-done:
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("the stale refresh did not return within the real-time wait limit")
		}
		id, ok := selfIdentity(t, f.st)
		if !ok {
			t.Fatal("the seeded owner identity is missing")
		}
		checkSelfSource(t, id, registryOwnerName, f.now.Unix(), f.now.Unix())
	})

	t.Run("login error response", func(t *testing.T) {
		hooks := selfHooks{complete: func(c Client) error {
			if rerr := ReportSelf(c, reportedSelf(registryOwnerName), ""); rerr != nil {
				return rerr
			}
			return Errf(CodeUpstream, "the proof was refused")
		}}
		c, p, st := newSelfLoginTest(t, hooks)
		view := runPortalLogin(t, c, p, registryOwnerCode)
		if view.State != loginStateFailed || view.Error != loginMsgNotCompleted {
			t.Fatalf("a failed proof left the login in state %q with error %q, want %q and %q",
				view.State, view.Error, loginStateFailed, loginMsgNotCompleted)
		}
		if _, ok := storedRow(t, st); ok {
			t.Fatal("a failed proof stored a session")
		}
		if n := selfIdentityCount(t, st); n != 0 {
			t.Fatalf("a failed proof recorded %d identity row(s), want none", n)
		}
	})

	t.Run("closed client", func(t *testing.T) {
		p := fakeportal.New(t)
		cl := newTestClient(t, p, true)
		cl.closed.Store(true)
		if err := ReportSelf(cl, reportedSelf(registryOwnerName), ""); err == nil || err.Error() != "bad_request: operation is over" {
			t.Fatal("a closed client accepted a self report")
		}
		if err := cl.ReportSelf(reportedSelf(registryOwnerName), ""); err == nil || err.Error() != "bad_request: operation is over" {
			t.Fatal("ReportSelf on a closed client did not give the operation-over error")
		}
		if n := len(p.Requests()); n != 0 {
			t.Fatalf("a closed client sent %d request(s), want none", n)
		}
	})

	t.Run("maintenance clients closed", func(t *testing.T) {
		var mu sync.Mutex
		var captured []Client
		keep := func(c Client) error {
			mu.Lock()
			captured = append(captured, c)
			mu.Unlock()
			return nil
		}
		checkClosed := func(t *testing.T) {
			t.Helper()
			mu.Lock()
			clients := append([]Client(nil), captured...)
			mu.Unlock()
			if len(clients) == 0 {
				t.Fatal("the callback received no client to check")
			}
			for _, cl := range clients {
				r, ok := cl.(SelfReporter)
				if !ok {
					t.Fatal("the captured client does not support self reports")
				}
				if err := r.ReportSelf(reportedSelf(registryOwnerName), ""); err == nil || err.Error() != "bad_request: operation is over" {
					t.Fatal("a maintenance client stayed usable after its callback returned")
				}
			}
		}

		t.Run("refresh", func(t *testing.T) {
			mu.Lock()
			captured = nil
			mu.Unlock()
			f, _, _ := newSelfExecTest(t, selfHooks{refresh: keep})
			refreshNow(t, f)
			checkClosed(t)
		})

		t.Run("recovery", func(t *testing.T) {
			mu.Lock()
			captured = nil
			mu.Unlock()
			c, p, _ := newSelfRecoveryTest(t, selfHooks{liveness: keep})
			p.WaitRequest(t, http.MethodGet, "/sso/token-info")
			c.Close()
			checkClosed(t)
		})

		t.Run("confirmation", func(t *testing.T) {
			mu.Lock()
			captured = nil
			mu.Unlock()
			f, _, _ := newSelfExecTest(t, selfHooks{liveness: keep})
			f.p.FailAlways(http.MethodGet, "/api/data", http.StatusForbidden, "")
			_, _, _ = f.c.Run(context.Background(), runService, "", RunHooks{},
				func(ctx context.Context, op *Op) (any, error) { return readDataOrDenied(ctx, op) })
			checkClosed(t)
		})
	})

	t.Run("canceled refresh report", func(t *testing.T) {
		var cancel context.CancelFunc
		hooks := selfHooks{refresh: func(c Client) error {
			if rerr := ReportSelf(c, reportedSelf(registryOwnerName), ""); rerr != nil {
				return rerr
			}
			cancel()
			return nil
		}}
		f, _, _ := newSelfExecTest(t, hooks)
		cancel = f.c.cancelWork
		seedSelfIdentity(t, f.st, f.now.Unix(), "Old Name")
		f.p.Clock.Advance(time.Hour)

		refreshNow(t, f)

		status, err := f.c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error")
		}
		if want := f.now.Add(48 * time.Hour); !status.ExpiresAt.Equal(want) {
			t.Fatal("a canceled reporting refresh extended the session expiry")
		}
		id, ok := selfIdentity(t, f.st)
		if !ok {
			t.Fatal("the seeded owner identity is missing")
		}
		if len(id.Sources) != 1 || id.Sources[0].Name != "Old Name" {
			t.Fatal("a canceled reporting refresh wrote identity evidence")
		}
	})

	t.Run("canceled confirmation report", func(t *testing.T) {
		var cancel context.CancelFunc
		hooks := selfHooks{liveness: func(c Client) error {
			if rerr := ReportSelf(c, reportedSelf(registryOwnerName), ""); rerr != nil {
				return rerr
			}
			cancel()
			return nil
		}}
		f, _, _ := newSelfExecTest(t, hooks)
		cancel = f.c.cancelWork
		seedSelfIdentity(t, f.st, f.now.Unix(), "Old Name")
		f.p.Clock.Advance(time.Hour)
		f.p.FailAlways(http.MethodGet, "/api/data", http.StatusForbidden, "")

		result, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) { return readDataOrDenied(ctx, op) })
		if code := CodeOf(err); code != CodeTimeout {
			t.Fatalf("a canceled confirmation report gave code %q, want %q", code, CodeTimeout)
		}
		if result != nil {
			t.Fatal("a canceled confirmation report returned data")
		}
		id, ok := selfIdentity(t, f.st)
		if !ok {
			t.Fatal("the seeded owner identity is missing")
		}
		if len(id.Sources) != 1 || id.Sources[0].Name != "Old Name" {
			t.Fatal("a canceled confirmation report wrote identity evidence")
		}
	})

	t.Run("canceled tool report", func(t *testing.T) {
		f, _, _ := newSelfExecTest(t, selfHooks{})
		seedSelfIdentity(t, f.st, f.now.Unix(), registryOwnerName)
		f.p.Clock.Advance(time.Hour)

		result, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				if rerr := ReportSelf(op.Client, reportedSelf("Late Name"), ""); rerr != nil {
					return nil, rerr
				}
				f.c.cancelWork()
				return "ok", nil
			})
		if code := CodeOf(err); code != CodeTimeout {
			t.Fatalf("a canceled tool report gave code %q, want %q", code, CodeTimeout)
		}
		if result != nil {
			t.Fatal("a canceled tool report returned data")
		}
		id, ok := selfIdentity(t, f.st)
		if !ok {
			t.Fatal("the seeded owner identity is missing")
		}
		if len(id.Sources) != 1 || id.Sources[0].Name != registryOwnerName {
			t.Fatal("a canceled tool report wrote identity evidence")
		}
	})
}

func TestReportedPhoneNotActive(t *testing.T) {
	t.Run("valid hint not active", func(t *testing.T) {
		hooks := selfHooks{refresh: func(c Client) error {
			return ReportSelf(c, reportedSelf(registryOwnerName), selfPhoneOne)
		}}
		f, _, dir := newSelfExecTest(t, hooks)
		seedSelfIdentity(t, f.st, f.now.Unix(), "Old Name")
		later := f.now.Add(time.Hour)
		f.p.Clock.Advance(time.Hour)

		refreshNow(t, f)

		id, ok := selfIdentity(t, f.st)
		if !ok {
			t.Fatal("a report with a phone hint recorded no identity")
		}
		ownerID := id.PersonID
		checkSelfSource(t, id, registryOwnerName, f.now.Unix(), later.Unix())

		f.c.Close()
		if err := f.st.Close(); err != nil {
			t.Fatalf("closing the store returned an error")
		}
		row := readOwnerContact(t, dir)
		if row.hintPersonID.Valid != true || row.hintPersonID.Int64 != ownerID {
			t.Fatal("owner contact does not store the hint against the verified person")
		}
		if row.phoneHint != selfPhoneOne {
			t.Fatal("owner contact does not store the reported phone hint")
		}
		if row.revision <= 1 {
			t.Fatalf("owner contact revision = %d, want it advanced by the hint", row.revision)
		}
		if row.mode != "auto" {
			t.Fatalf("owner contact mode = %q, want %q", row.mode, "auto")
		}
		if row.manualCode != "" || row.phone != "" {
			t.Fatal("owner contact carries a confirmed value after a mere hint, want empty")
		}
		if row.personID.Valid {
			t.Fatal("owner contact selected a person after a mere hint")
		}
	})

	t.Run("malformed hint rejected", func(t *testing.T) {
		f, _, _ := newSelfExecTest(t, selfHooks{})
		seedSelfIdentity(t, f.st, f.now.Unix(), registryOwnerName)
		f.p.Clock.Advance(time.Hour)
		var hintErr error

		result, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				hintErr = ReportSelf(op.Client, reportedSelf(registryOwnerName), "50000000")
				return "ok", nil
			})
		if err != nil {
			t.Fatalf("a tool that ignored a bad phone hint returned code %q", CodeOf(err))
		}
		if result != "ok" {
			t.Fatal("a tool that ignored a bad phone hint did not return its result")
		}
		if hintErr == nil || hintErr.Error() != "bad_request: phone hint is not a phone number" {
			t.Fatal("a malformed phone hint did not give the invalid-phone error")
		}
		id, ok := selfIdentity(t, f.st)
		if !ok {
			t.Fatal("the seeded owner identity is missing")
		}
		checkSelfSource(t, id, registryOwnerName, f.now.Unix(), f.now.Unix())
	})

	t.Run("conflicting hint rejected", func(t *testing.T) {
		f, _, _ := newSelfExecTest(t, selfHooks{})
		seedSelfIdentity(t, f.st, f.now.Unix(), registryOwnerName)
		f.p.Clock.Advance(time.Hour)
		var second error

		result, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				if first := ReportSelf(op.Client, reportedSelf(registryOwnerName), selfPhoneOne); first != nil {
					return nil, first
				}
				// The plugin ignores the reporting error and returns data anyway.
				second = ReportSelf(op.Client, reportedSelf(registryOwnerName), selfPhoneTwo)
				return "ok", nil
			})
		if err == nil || err.Error() != "upstream_failure: reported identity does not match the principal" {
			t.Fatal("a latched phone conflict did not give the fixed identity error")
		}
		if result != nil {
			t.Fatal("a latched phone conflict returned data")
		}
		if second == nil || second.Error() != "bad_request: conflicting self report" {
			t.Fatal("a contradictory phone hint did not give the conflict error")
		}
		id, ok := selfIdentity(t, f.st)
		if !ok {
			t.Fatal("the seeded owner identity is missing")
		}
		checkSelfSource(t, id, registryOwnerName, f.now.Unix(), f.now.Unix())
	})
}

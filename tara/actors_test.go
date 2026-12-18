package tara

// Tests of E3-T20: the cached list of identities of a principal. The list is
// read by the service's own worker, after a login and after a recovery, and on
// request through Rediscover. The ids in these tests are stand-ins for personal
// codes, and no failure message prints one.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// identityChildC is a third child a test adds to the portal while a discovery
// is in flight. Like the other ids it is a stand-in, never a real personal code.
const identityChildC = "C"

// plainService is the test plugin reduced to the Service interface: it has no
// IdentityService, so the core can only act as the principal.
type plainService struct {
	inner *testService
}

var _ Service = (*plainService)(nil)

func (s *plainService) Name() string          { return s.inner.Name() }
func (s *plainService) Title() string         { return s.inner.Title() }
func (s *plainService) Origin() string        { return s.inner.Origin() }
func (s *plainService) Endpoints() []Endpoint { return s.inner.Endpoints() }
func (s *plainService) LoginStart() string    { return s.inner.LoginStart() }
func (s *plainService) LoginHosts() []string  { return s.inner.LoginHosts() }

func (s *plainService) CompleteLogin(ctx context.Context, c Client) (Actor, time.Time, error) {
	return s.inner.CompleteLogin(ctx, c)
}

func (s *plainService) Refresh(ctx context.Context, c Client) (time.Time, error) {
	return s.inner.Refresh(ctx, c)
}

func (s *plainService) Liveness(ctx context.Context, c Client) (time.Time, error) {
	return s.inner.Liveness(ctx, c)
}

// lateSwitchIdentity is the test plugin whose list read is made to happen while
// the portal session quietly moves to another identity: the list it returns is
// that identity's, not the principal's, and only the check after the read can
// tell the two apart.
type lateSwitchIdentity struct {
	*testService

	once  sync.Once
	apply func() // moves the portal session, once, as a late switch would
}

var _ IdentityService = (*lateSwitchIdentity)(nil)

func (s *lateSwitchIdentity) ListActors(ctx context.Context, c Client) ([]Actor, error) {
	s.once.Do(s.apply)
	return s.testService.ListActors(ctx, c)
}

// cachedActorIDs returns the ids of the cached identities of the test
// principal, in the order the store returns them.
func cachedActorIDs(t *testing.T, st *store.Store) []string {
	t.Helper()
	rows, err := st.ListActors(runService, testPrincipalID)
	if err != nil {
		t.Fatalf("reading the actor cache returned an error")
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids
}

// TestDiscoveryAfterLogin checks that a completed login is followed by a
// discovery: the login proves the session, not the identities it may act as.
func TestDiscoveryAfterLogin(t *testing.T) {
	c, p, st := newFinishTest(t)
	p.AddPerson(identityChildA, "Jaan Maasikas")
	p.AddPerson(identityChildB, "Kadi Maasikas")
	p.AddChild(testPrincipalID, identityChildA)
	p.AddChild(testPrincipalID, identityChildB)

	completeLogin(t, c, p, testPrincipalID)

	var actors []KnownActor
	fakeportal.Eventually(t, func() bool {
		var err error
		actors, err = c.Actors(runService)
		return err == nil && len(actors) == 3
	})
	if actors[0].ID != testPrincipalID || actors[0].Name != runPrincipalName {
		t.Fatalf("the first cached identity is not the principal who logged in")
	}
	if actors[0].Relation != "SELF" || actors[0].Switchable != SwitchYes {
		t.Fatalf("the principal is cached with relation %q and switchable %q, want %q and %q",
			actors[0].Relation, actors[0].Switchable, "SELF", SwitchYes)
	}
	if actors[1].ID != identityChildA || actors[1].Name != "Jaan Maasikas" {
		t.Fatalf("the second cached identity is not the first child")
	}
	if actors[1].Kind != "person" || actors[1].Relation != "CHILD1" {
		t.Fatalf("the first child is cached with kind %q and relation %q, want %q and %q",
			actors[1].Kind, actors[1].Relation, "person", "CHILD1")
	}
	if actors[1].Switchable != SwitchUnknown {
		t.Fatalf("an identity nobody has switched to yet is cached as %q, want %q",
			actors[1].Switchable, SwitchUnknown)
	}
	if actors[2].ID != identityChildB || actors[2].Relation != "CHILD1" {
		t.Fatalf("the third cached identity is not the second child")
	}
	// The login stores a principal and a session, never a list of identities:
	// this row can only come from the discovery.
	if got := switchableOf(t, st, identityChildA); got != SwitchUnknown {
		t.Fatalf("the stored switchable value of the first child is %q, want %q", got, SwitchUnknown)
	}
}

// TestDiscoveryAfterRecovery checks that a session the store handed over is
// followed by a discovery once the portal has confirmed it.
func TestDiscoveryAfterRecovery(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	now := p.Clock.Now()
	p.AddPerson(identityChildA, "Jaan Maasikas")
	p.AddChild(testPrincipalID, identityChildA)
	recoverySession(t, st, p, now.Add(time.Hour), time.Time{})

	c := newTestCore(t, st, p, newTestService(p))
	var actors []KnownActor
	fakeportal.Eventually(t, func() bool {
		var err error
		actors, err = c.Actors(runService)
		return err == nil && len(actors) == 2
	})
	if actors[0].ID != testPrincipalID || actors[0].Switchable != SwitchYes {
		t.Fatalf("the recovered principal is not cached as the identity it may always act as")
	}
	if actors[1].ID != identityChildA {
		t.Fatalf("the second cached identity of a recovered session is not its child")
	}
	if actors[1].Relation != "CHILD1" || actors[1].Switchable != SwitchUnknown {
		t.Fatalf("the recovered child is cached with relation %q and switchable %q, want %q and %q",
			actors[1].Relation, actors[1].Switchable, "CHILD1", SwitchUnknown)
	}
	if got := stateOf(testSvc(t, c)); got != StateConnected {
		t.Fatalf("a discovery left the service in state %q, want %q", got, StateConnected)
	}
}

// TestDiscoveryRunsAsPrincipal checks that the list is read for the principal
// and not for whatever identity the portal session was left on: the portal
// reports a child's parents when it is asked while acting as the child.
func TestDiscoveryRunsAsPrincipal(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	now := p.Clock.Now()
	p.AddPerson(identityChildA, "Jaan Maasikas")
	value := recoverySession(t, st, p, now.Add(time.Hour), time.Time{})
	p.AddChild(testPrincipalID, identityChildA)
	p.SetSubject(value, identityChildA)

	c := newTestCore(t, st, p, newTestService(p))
	var actors []KnownActor
	fakeportal.Eventually(t, func() bool {
		var err error
		actors, err = c.Actors(runService)
		return err == nil && len(actors) == 2
	})
	if actors[1].ID != identityChildA || actors[1].Relation != "CHILD1" {
		t.Fatalf("the identity cached after a discovery has relation %q, want %q",
			actors[1].Relation, "CHILD1")
	}
	for _, actor := range actors {
		if actor.Relation == "MOTHER1" {
			t.Fatalf("the discovery read the representatives as the child and cached the parent")
		}
	}
	if got := p.Subject(value); got != testPrincipalID {
		t.Fatalf("the discovery left the portal session acting for someone other than the principal")
	}
}

// TestKnownNoSurvivesDiscovery checks that a discovery does not turn a refusal
// the portal already gave into a fresh unknown: it maps what it reads as
// unknown, and the cache keeps what it knows.
func TestKnownNoSurvivesDiscovery(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	now := p.Clock.Now()
	p.AddPerson(identityChildA, "Jaan Maasikas")
	p.AddPerson(identityChildB, "Kadi Maasikas")
	recoverySession(t, st, p, now.Add(time.Hour), time.Time{})
	p.AddChild(testPrincipalID, identityChildA)
	p.AddChild(testPrincipalID, identityChildB)
	// A restart after the portal refused the second child, and before the cache
	// ever held the first one.
	if err := st.ReplaceActors(runService, testPrincipalID, []store.ActorRow{
		{ID: testPrincipalID, Name: runPrincipalName, Kind: "person", Relation: "SELF", Switchable: "yes"},
		{ID: identityChildB, Name: "Kadi Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "no"},
	}); err != nil {
		t.Fatalf("seeding the actor cache returned an error")
	}

	c := newTestCore(t, st, p, newTestService(p))
	fakeportal.Eventually(t, func() bool {
		actors, err := c.Actors(runService)
		return err == nil && len(actors) == 3
	})
	if got := switchableOf(t, st, identityChildB); got != SwitchNo {
		t.Fatalf("a discovery forgot that the portal had refused an identity: cached %q, want %q",
			got, SwitchNo)
	}
	if got := switchableOf(t, st, identityChildA); got != SwitchUnknown {
		t.Fatalf("a child the portal never refused is cached as %q, want %q", got, SwitchUnknown)
	}
}

// TestRediscoverResetsNo checks that asking for a fresh look makes every
// refusal of that principal unknown again, so the portal is asked once more.
func TestRediscoverResetsNo(t *testing.T) {
	f := newIdentityTest(t)
	if err := f.st.SetSwitchable(runService, testPrincipalID, identityChildB, "no",
		f.p.Clock.Now().Unix()); err != nil {
		t.Fatalf("seeding the refusal returned an error")
	}

	if err := f.c.Rediscover(context.Background(), runService); err != nil {
		t.Fatalf("Rediscover returned an error: %v", err)
	}
	if got := switchableOf(t, f.st, identityChildB); got != SwitchUnknown {
		t.Fatalf("a rediscovery kept a refusal: cached %q, want %q", got, SwitchUnknown)
	}
	if got := switchableOf(t, f.st, identityChildA); got != SwitchUnknown {
		t.Fatalf("a rediscovery changed the value of an identity nobody refused: cached %q, want %q",
			got, SwitchUnknown)
	}
	// The identities the portal reported are still there: a reset is not a
	// deletion.
	if got := cachedActorIDs(t, f.st); !slices.Equal(got, []string{testPrincipalID, identityChildA, identityChildB}) {
		t.Fatalf("the rediscovery left %d cached identities, want 3", len(got))
	}
}

// TestRediscoverNotConnected checks the answers of a caller that asks a service
// without a live session, and of one that asks nothing sensible at all.
func TestRediscoverNotConnected(t *testing.T) {
	c, _, _ := newRunTest(t)

	err := c.Rediscover(context.Background(), runService)
	if code := CodeOf(err); code != CodeNotConnected {
		t.Fatalf("Rediscover on a service that is not connected gave code %q, want %q", code, CodeNotConnected)
	}
	if err == nil || err.Error() != "not_connected: log in through the dashboard" {
		t.Fatalf("Rediscover on a service that is not connected answered %v, want %q",
			err, "not_connected: log in through the dashboard")
	}
	if code := CodeOf(c.Rediscover(context.Background(), "nope")); code != CodeBadRequest {
		t.Fatalf("Rediscover on an unknown service gave code %q, want %q", code, CodeBadRequest)
	}
	if code := CodeOf(c.Rediscover(nil, runService)); code != CodeBadRequest {
		t.Fatalf("Rediscover without a context gave code %q, want %q", code, CodeBadRequest)
	}
}

// TestActorsWithoutIdentityService checks the list of a service that cannot act
// as anyone but its principal: the principal is the whole list, and the cache
// stays empty.
func TestActorsWithoutIdentityService(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	c := newTestCore(t, st, p, &plainService{inner: newTestService(p)})
	connectSession(t, c, p)

	actors, err := c.Actors(runService)
	if err != nil {
		t.Fatalf("Actors returned an error: %v", err)
	}
	if len(actors) != 1 {
		t.Fatalf("a service without an identity interface offered %d identities, want only its principal", len(actors))
	}
	if actors[0].ID != testPrincipalID || actors[0].Name != runPrincipalName {
		t.Fatalf("the one identity of a service without an identity interface is not its principal")
	}
	if actors[0].Switchable != SwitchYes {
		t.Fatalf("the principal's switchable value is %q, want %q", actors[0].Switchable, SwitchYes)
	}
	if rows, rerr := st.ListActors(runService, testPrincipalID); rerr != nil {
		t.Fatalf("reading the actor cache returned an error")
	} else if len(rows) != 0 {
		t.Fatalf("a service without an identity interface wrote %d rows to the actor cache, want none", len(rows))
	}

	// Before a login there is no principal, and so no identity at all.
	fresh := newTestCore(t, testStore(t), p, &plainService{inner: newTestService(p)})
	none, err := fresh.Actors(runService)
	if err != nil {
		t.Fatalf("Actors returned an error before a login: %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("a service nobody logged in to offered %d identities, want none", len(none))
	}
}

// TestDiscoveryFailureKeepsState checks that a list the portal would not give
// leaves the session alone and only records the error.
func TestDiscoveryFailureKeepsState(t *testing.T) {
	f := newIdentityTest(t)
	f.p.FailAlways(http.MethodGet, "/api/auth/current-user", http.StatusInternalServerError, "")

	err := f.c.Rediscover(context.Background(), runService)
	if code := CodeOf(err); code != CodeUpstream {
		t.Fatalf("a discovery the portal failed for gave code %q, want %q", code, CodeUpstream)
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a failed discovery left the service in state %q, want %q", got, StateConnected)
	}
	status, serr := f.c.Status(runService)
	if serr != nil {
		t.Fatalf("Status returned an error: %v", serr)
	}
	if status.LastError != CodeUpstream {
		t.Fatalf("a failed discovery left the last error %q, want %q", status.LastError, CodeUpstream)
	}
	// The list the cache already held is untouched: a failure is not an empty
	// list.
	if got := cachedActorIDs(t, f.st); !slices.Equal(got, []string{testPrincipalID, identityChildA, identityChildB}) {
		t.Fatalf("a failed discovery left %d cached identities, want 3", len(got))
	}
}

// TestRediscoverWaitsForCompletion checks that Rediscover answers after the work
// it asked for is done, not when the request has been queued.
func TestRediscoverWaitsForCompletion(t *testing.T) {
	f := newIdentityTest(t)
	// An identity the cache has never seen: only the discovery this test asks
	// for can put it there.
	f.p.AddPerson(identityChildC, "Kolmas Laps")
	f.p.AddChild(testPrincipalID, identityChildC)
	release := f.p.Hold(http.MethodGet, "/api/auth/representatives")
	t.Cleanup(release)

	answered := make(chan error, 1)
	go func() { answered <- f.c.Rediscover(context.Background(), runService) }()
	f.p.WaitRequest(t, http.MethodGet, "/api/auth/representatives")

	fakeportal.Never(t, func() bool { return len(answered) > 0 })

	release()
	var err error
	fakeportal.Eventually(t, func() bool {
		select {
		case err = <-answered:
			return true
		default:
			return false
		}
	})
	if err != nil {
		t.Fatalf("a rediscovery that completed returned an error: %v", err)
	}
	// The answer arrives with the list stored: the identity the cache had never
	// seen is there the moment Rediscover returns, without another wait.
	if got := cachedActorIDs(t, f.st); !slices.Equal(got, []string{testPrincipalID, identityChildA, identityChildB, identityChildC}) {
		t.Fatalf("the rediscovery answered with %d cached identities, want 4", len(got))
	}
	actors, aerr := f.c.Actors(runService)
	if aerr != nil {
		t.Fatalf("Actors returned an error: %v", aerr)
	}
	if len(actors) != 4 {
		t.Fatalf("after a rediscovery the list holds %d identities, want 4", len(actors))
	}
	if actors[3].ID != identityChildC || actors[3].Relation != "CHILD1" {
		t.Fatalf("the fourth identity of the rediscovered list has relation %q, want %q",
			actors[3].Relation, "CHILD1")
	}
}

// TestRediscoverFailsOnDisable checks that a caller waiting for a discovery
// loses its session to a disable and is told so instead of being answered with
// the discovery's own result.
func TestRediscoverFailsOnDisable(t *testing.T) {
	f := newIdentityTest(t)
	release := f.p.Hold(http.MethodGet, "/api/auth/representatives")
	t.Cleanup(release)

	answered := make(chan error, 1)
	go func() { answered <- f.c.Rediscover(context.Background(), runService) }()
	f.p.WaitRequest(t, http.MethodGet, "/api/auth/representatives")

	if err := f.c.Disable(runService, "admin"); err != nil {
		t.Fatalf("Disable returned an error: %v", err)
	}
	release()

	var err error
	fakeportal.Eventually(t, func() bool {
		select {
		case err = <-answered:
			return true
		default:
			return false
		}
	})
	if code := CodeOf(err); code != CodeNotConnected {
		t.Fatalf("a rediscovery that lost its session to a disable gave code %q, want %q",
			code, CodeNotConnected)
	}
	if got := stateOf(f.s); got != StateDisabled {
		t.Fatalf("the service is in state %q after a disable during a discovery, want %q",
			got, StateDisabled)
	}
}

// TestDiscoveryOnDeadSession checks that a discovery which meets a dead session
// has the portal say so, and the session is ended like any other.
func TestDiscoveryOnDeadSession(t *testing.T) {
	f := newIdentityTest(t)
	f.p.Expire(portalSession(t, f))

	err := f.c.Rediscover(context.Background(), runService)
	if code := CodeOf(err); code != CodeNotConnected {
		t.Fatalf("a discovery on a session the portal has ended gave code %q, want %q",
			code, CodeNotConnected)
	}
	status, serr := f.c.Status(runService)
	if serr != nil {
		t.Fatalf("Status returned an error: %v", serr)
	}
	if status.State != StateNotConnected || status.Reason != "expired" {
		t.Fatalf("a dead session found by a discovery left state %q and reason %q, want %q and %q",
			status.State, status.Reason, StateNotConnected, "expired")
	}
	if _, lerr := f.st.LoadSession(runService); !errors.Is(lerr, store.ErrNotFound) {
		t.Fatalf("the stored session survived the discovery that found it dead")
	}
}

// TestStaleDiscoveryWritesNothing checks that a discovery whose session was
// replaced while the portal was answering writes nothing: what it learned
// belongs to a session that no longer exists.
func TestStaleDiscoveryWritesNothing(t *testing.T) {
	f := newIdentityTest(t)
	want := cachedActorIDs(t, f.st)
	release := f.p.Hold(http.MethodGet, "/api/auth/representatives")
	t.Cleanup(release)

	answered := make(chan error, 1)
	go func() { answered <- f.c.Rediscover(context.Background(), runService) }()
	f.p.WaitRequest(t, http.MethodGet, "/api/auth/representatives")

	// The portal gains an identity and the service is disabled while the read is
	// in flight: the answer belongs to a session that is gone.
	f.p.AddPerson(identityChildC, "Kolmas Laps")
	f.p.AddChild(testPrincipalID, identityChildC)
	if err := f.c.Disable(runService, "admin"); err != nil {
		t.Fatalf("Disable returned an error: %v", err)
	}
	release()
	fakeportal.Eventually(t, func() bool { return len(answered) > 0 })

	if got := cachedActorIDs(t, f.st); !slices.Equal(got, want) {
		t.Fatalf("a discovery for a replaced session changed the cached identities: %d rows now, %d before",
			len(got), len(want))
	}
}

// TestLateSwitchDiscardsDiscoveredList checks that a list read while the
// session's identity is in doubt is only stored when the session still resolves
// to the principal. A switch that lands during the read makes the list somebody
// else's, and the identities of a child must never be cached under the
// principal.
func TestLateSwitchDiscardsDiscoveredList(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	late := &lateSwitchIdentity{testService: newTestService(p)}
	c := newTestCore(t, st, p, late)
	connectSession(t, c, p)
	seedIdentityCache(t, st, p)
	f := &execTest{c: c, p: p, st: st, s: testSvc(t, c), now: p.Clock.Now()}
	p.ResetRequests()

	// The switch the core could not read lands while the list is being read: the
	// portal resolves the session to the child before the list is asked for.
	value := portalSession(t, f)
	late.apply = func() { p.SetSubject(value, identityChildA) }
	sess, _ := identitySession(t, f)
	f.s.mu.Lock()
	sess.unsettledSince = p.Clock.Now()
	f.s.mu.Unlock()

	err := c.Rediscover(context.Background(), runService)
	if code := CodeOf(err); code != CodeUpstream {
		t.Fatalf("a discovery read while the session moved gave code %q, want %q", code, CodeUpstream)
	}
	if err == nil || err.Error() != "upstream_failure: identity changed during the call" {
		t.Fatalf("a discovery read while the session moved answered %v, want %q",
			err, "upstream_failure: identity changed during the call")
	}
	if got := cachedActorIDs(t, st); !slices.Equal(got, []string{testPrincipalID, identityChildA, identityChildB}) {
		t.Fatalf("a discovery stored a list it could not verify: %d cached identities, want 3", len(got))
	}
}

// TestDiscoveryContainsPluginPanic checks that a plugin which panics while its
// identity is read does not take the daemon with it: the discovery fails like
// any other upstream failure and the session is left alone.
func TestDiscoveryContainsPluginPanic(t *testing.T) {
	var plugin *panickingCurrent
	f := newPluginExecTest(t, func(p *fakeportal.Portal) Service {
		plugin = &panickingCurrent{testService: newTestService(p)}
		return plugin
	})
	plugin.arm()

	err := f.c.Rediscover(context.Background(), runService)
	if code := CodeOf(err); code != CodeUpstream {
		t.Fatalf("a discovery whose plugin panicked gave code %q, want %q", code, CodeUpstream)
	}
	if err == nil || err.Error() != "upstream_failure: internal error" {
		t.Fatalf("a discovery whose plugin panicked answered %v, want %q",
			err, "upstream_failure: internal error")
	}
	if got := stateOf(f.s); got != StateConnected {
		t.Fatalf("a discovery whose plugin panicked left the service in state %q, want %q", got, StateConnected)
	}
	status, serr := f.c.Status(runService)
	if serr != nil {
		t.Fatalf("Status returned an error: %v", serr)
	}
	if status.LastError != CodeUpstream {
		t.Fatalf("a discovery whose plugin panicked left the last error %q, want %q",
			status.LastError, CodeUpstream)
	}
}

// TestFailedDiscoveryAfterDisableIsNotConnected checks that a discovery the
// portal failed for, which finishes after a disable, answers with the loss of
// the session and not with the portal's failure: the caller has no session left
// to be told about.
func TestFailedDiscoveryAfterDisableIsNotConnected(t *testing.T) {
	f := newIdentityTest(t)
	f.p.FailAlways(http.MethodGet, "/api/auth/current-user", http.StatusInternalServerError, "")
	release := f.p.Hold(http.MethodGet, "/api/auth/current-user")
	t.Cleanup(release)

	answered := make(chan error, 1)
	go func() { answered <- f.c.Rediscover(context.Background(), runService) }()
	f.p.WaitRequest(t, http.MethodGet, "/api/auth/current-user")

	if err := f.c.Disable(runService, "admin"); err != nil {
		t.Fatalf("Disable returned an error: %v", err)
	}
	release()

	var err error
	fakeportal.Eventually(t, func() bool {
		select {
		case err = <-answered:
			return true
		default:
			return false
		}
	})
	if code := CodeOf(err); code != CodeNotConnected {
		t.Fatalf("a failed discovery that lost its session to a disable gave code %q, want %q",
			code, CodeNotConnected)
	}
	if got := stateOf(f.s); got != StateDisabled {
		t.Fatalf("the service is in state %q after a disable during a discovery, want %q",
			got, StateDisabled)
	}
}

// TestResetRefusalsStaleGeneration checks that an explicit rediscovery for a
// session that has since been replaced changes nothing and says why.
func TestResetRefusalsStaleGeneration(t *testing.T) {
	f := newIdentityTest(t)
	if err := f.st.SetSwitchable(runService, testPrincipalID, identityChildB, "no",
		f.p.Clock.Now().Unix()); err != nil {
		t.Fatalf("seeding the refusal returned an error")
	}
	release := f.p.Hold(http.MethodGet, "/api/auth/representatives")
	t.Cleanup(release)

	answered := make(chan error, 1)
	go func() { answered <- f.c.Rediscover(context.Background(), runService) }()
	f.p.WaitRequest(t, http.MethodGet, "/api/auth/representatives")
	if err := f.c.Disable(runService, "admin"); err != nil {
		t.Fatalf("Disable returned an error: %v", err)
	}
	release()

	var err error
	fakeportal.Eventually(t, func() bool {
		select {
		case err = <-answered:
			return true
		default:
			return false
		}
	})
	if code := CodeOf(err); code != CodeNotConnected {
		t.Fatalf("clearing the refusals of a replaced session gave code %q, want %q",
			code, CodeNotConnected)
	}
	if got := switchableOf(t, f.st, identityChildB); got != SwitchNo {
		t.Fatalf("clearing the refusals of a replaced session changed the cache: %q, want %q",
			got, SwitchNo)
	}
}

// TestFailedRediscoverKeepsRefusal checks that a rediscovery the portal failed
// for does not clear a refusal before the fresh list is accepted: the refused
// actor stays refused and cannot regain its grant.
func TestFailedRediscoverKeepsRefusal(t *testing.T) {
	f := newIdentityTest(t)
	if err := f.st.SetSwitchable(runService, testPrincipalID, identityChildB, "no",
		f.p.Clock.Now().Unix()); err != nil {
		t.Fatalf("seeding the refusal returned an error")
	}
	f.p.FailAlways(http.MethodGet, "/api/auth/current-user", http.StatusInternalServerError, "")

	err := f.c.Rediscover(context.Background(), runService)
	if code := CodeOf(err); code != CodeUpstream {
		t.Fatalf("a failed rediscovery gave code %q, want %q", code, CodeUpstream)
	}
	if got := switchableOf(t, f.st, identityChildB); got != SwitchNo {
		t.Fatalf("a failed rediscovery changed a refused identity to %q, want %q", got, SwitchNo)
	}
}

// TestCacheReadNoNewEvidence checks that reading the cached principal of a
// service without an identity interface is not a fresh sighting: the registry
// last_seen stays where the verified observation left it, and no request is
// sent. Failure messages never print personal codes.
func TestCacheReadNoNewEvidence(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	st := testStore(t)
	c := newTestCore(t, st, p, &plainService{inner: newTestService(p)})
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
	seedAt := now.Unix() - 500
	if err := st.ObservePerson(runService, registryOwnerCode, store.ActorRow{
		ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF",
		Switchable: "unknown", CheckedAt: seedAt,
	}, ""); err != nil {
		t.Fatalf("seeding the identity registry: %v", err)
	}
	p.Clock.Advance(time.Hour)
	p.ResetRequests()

	actors, err := c.Actors(runService)
	if err != nil {
		t.Fatalf("Actors returned an error: %v", err)
	}
	if len(actors) != 1 || actors[0].ID != registryOwnerCode {
		t.Fatalf("Actors returned %d identities, want only the cached principal", len(actors))
	}
	_, subject, err := c.Run(context.Background(), runService, "", RunHooks{},
		func(context.Context, *Op) (any, error) { return "ok", nil })
	if err != nil {
		t.Fatalf("an operation as the cached principal returned an error: %v", err)
	}
	if subject.ID != registryOwnerCode {
		t.Fatal("the operation did not act as the cached principal")
	}
	if got := len(p.Requests()); got != 0 {
		t.Fatalf("reading the cache sent %d portal request(s), want none", got)
	}
	owner, ok := registryIdentity(t, st, registryOwnerCode)
	if !ok {
		t.Fatal("the seeded principal identity is missing from the registry")
	}
	if owner.FirstSeen != seedAt || owner.LastSeen != seedAt {
		t.Errorf("reading the cache changed the identity first/last seen to %d/%d, want %d/%d",
			owner.FirstSeen, owner.LastSeen, seedAt, seedAt)
	}
	if len(owner.Sources) != 1 {
		t.Fatalf("the identity has %d sources, want 1", len(owner.Sources))
	}
	if src := owner.Sources[0]; src.LastSeen != seedAt {
		t.Errorf("reading the cache advanced the source last_seen to %d, want %d", src.LastSeen, seedAt)
	}
}

// TestDiscoveryNoImplicitRenewal checks that a discovery with too little
// session budget is rejected without refreshing, in every maintenance mode:
// discovery never implicitly renews the session.
func TestDiscoveryNoImplicitRenewal(t *testing.T) {
	modes := []struct {
		name   string
		policy func(*testing.T, Service) Policy
	}{
		{name: "renew", policy: func(t *testing.T, def Service) Policy {
			return renewPolicyWithMaxAge(t, def, 0)
		}},
		{name: "probe", policy: func(t *testing.T, def Service) Policy {
			return probePolicyWithEstimate(t, def, 14*time.Minute)
		}},
		{name: "passive", policy: func(t *testing.T, def Service) Policy {
			return passivePolicy(t, def)
		}},
	}
	for _, tc := range modes {
		t.Run(tc.name, func(t *testing.T) {
			p := fakeportal.New(t)
			st := testStore(t)
			def := newTestService(p)
			c := newCoreWithPolicy(t, st, p, def, tc.policy(t, def))
			if err := c.Enable(runService, "admin"); err != nil {
				t.Fatalf("enabling the service: %v", err)
			}
			start := connectForRefresh(t, c, p)
			s := testSvc(t, c)
			s.mu.Lock()
			s.sess.setExpiry(start.Add(RefreshReserve+MinOpBudget-time.Second), start)
			s.mu.Unlock()
			p.ResetRequests()

			err := c.Rediscover(context.Background(), runService)
			if code := CodeOf(err); code != CodeTimeout {
				t.Fatalf("a discovery with too little budget gave code %q, want %q", code, CodeTimeout)
			}
			if got := refreshCount(p); got != 0 {
				t.Fatalf("a discovery sent %d refresh request(s), want none", got)
			}
			if got := len(p.Requests()); got != 0 {
				t.Fatalf("a discovery with too little budget sent %d portal request(s) in total, want none", got)
			}
		})
	}
}

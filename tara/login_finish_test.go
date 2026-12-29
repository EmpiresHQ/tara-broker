package tara

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// finishOtherID and finishOtherName are the second person a completion test
// logs in as. The id is a stand-in, never a real personal code.
const (
	finishOtherID   = "P2"
	finishOtherName = "Jaan Tamm"
)

// newFinishTest builds a started core on a fresh store and fake portal, with
// the one service enabled and two people the fake portal knows.
func newFinishTest(t *testing.T) (*Core, *fakeportal.Portal, *store.Store) {
	t.Helper()
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	p.AddPerson(finishOtherID, finishOtherName)
	st := testStore(t)
	c := newTestCore(t, st, p, newTestService(p))
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	return c, p, st
}

// loginIsOver reports whether a login view has reached one of its end states.
func loginIsOver(state string) bool {
	return state == loginStateDone || state == loginStateFailed
}

// storedRow returns the session row the store holds for the test service, and
// whether it holds one at all.
func storedRow(t *testing.T, st *store.Store) (store.Session, bool) {
	t.Helper()
	row, err := st.LoadSession(runService)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return store.Session{}, false
	case err != nil:
		t.Fatalf("LoadSession returned an error: %v", err)
	}
	return row, true
}

// holdAccept registers a hold on TARA's accept step and releases it when the
// test ends, so that a failing test cannot leave the login waiting.
func holdAccept(t *testing.T, p *fakeportal.Portal) func() {
	t.Helper()
	release := p.Hold(http.MethodPost, "/auth/accept")
	t.Cleanup(release)
	return release
}

// completeLogin walks one QR login to its end and fails the test unless the
// service ends up connected as person.
func completeLogin(t *testing.T, c *Core, p *fakeportal.Portal, person string) {
	t.Helper()
	p.LoginAs(person)
	// A login that completed earlier left its own requests in the log; only the
	// attempt started here may be confirmed.
	p.ResetRequests()
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

	if view := loginOf(c); view.State != loginStateDone {
		t.Fatalf("the login ended in state %q with error %q, want %q", view.State, view.Error, loginStateDone)
	}
	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if status.State != StateConnected {
		t.Fatalf("after a completed login the service is in state %q, want %q", status.State, StateConnected)
	}
	if status.Principal == nil || status.Principal.ID != person {
		t.Fatalf("the connected service reports a principal other than the one that logged in")
	}
}

func TestLoginHappyPath(t *testing.T) {
	c, p, st := newFinishTest(t)
	p.LoginAs(testPrincipalID)
	startedAt := p.Clock.Now()
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

	if view := loginOf(c); view.State != loginStateDone {
		t.Fatalf("the login ended in state %q with error %q, want %q", view.State, view.Error, loginStateDone)
	}
	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if status.State != StateConnected {
		t.Fatalf("a completed login left the service in state %q, want %q", status.State, StateConnected)
	}
	if status.Principal == nil {
		t.Fatalf("a connected service reports no principal")
	}
	if status.Principal.ID != testPrincipalID {
		t.Fatalf("the principal is not the person who logged in")
	}
	if status.Principal.Name != runPrincipalName {
		t.Fatalf("the principal's name = %q, want %q", status.Principal.Name, runPrincipalName)
	}
	if status.ExpiresAt.IsZero() {
		t.Fatalf("a connected service reports no expiry")
	}
	if !status.ExpiresAt.After(p.Clock.Now()) {
		t.Fatalf("the reported expiry is not later than now")
	}

	// Only the service's own session may survive the login: TARA's and GovSSO's
	// cookies are not the portal's to keep.
	row, ok := storedRow(t, st)
	if !ok {
		t.Fatalf("the completed login stored no session")
	}
	if row.UserAgent != DefaultUserAgent {
		t.Fatalf("the stored session carries a user agent other than the default one")
	}
	if row.Binding != "govsso" {
		t.Fatalf("the stored session binding = %q, want the selected binding %q", row.Binding, "govsso")
	}
	if row.AuthAt != startedAt.Unix() {
		t.Fatalf("the stored authentication anchor = %d, want the conservative attempt start %d", row.AuthAt, startedAt.Unix())
	}
	if len(row.Cookies) != 1 {
		t.Fatalf("the stored session holds %d cookies, want exactly one", len(row.Cookies))
	}
	cookie := row.Cookies[0]
	if cookie.Name != "__Host-SESSION" {
		t.Fatalf("the stored cookie is %q, want %q", cookie.Name, "__Host-SESSION")
	}
	if cookie.Domain != "portal.test" {
		t.Fatalf("the stored cookie belongs to %q, want %q", cookie.Domain, "portal.test")
	}
	if !cookie.HostOnly {
		t.Fatalf("the stored session cookie is not host-only")
	}
	if !cookie.Secure || cookie.Path != "/" {
		t.Fatalf("the stored session cookie is not a secure cookie of path /")
	}
	// A restart trusts the stored expiry: it must be the verified one and not
	// the moment the login happened, or the session is lost on the next start.
	if row.ExpiresAt != status.ExpiresAt.Unix() {
		t.Fatalf("the stored expiry is %d, want the verified expiry %d", row.ExpiresAt, status.ExpiresAt.Unix())
	}

	principal, err := st.LoadPrincipal(runService)
	if err != nil {
		t.Fatalf("LoadPrincipal returned an error: %v", err)
	}
	if principal.ID != testPrincipalID || principal.Name != runPrincipalName {
		t.Fatalf("the stored principal is not the person who logged in")
	}

	// A published session is a working one: an operation reaches the portal.
	var gotStatus int
	_, subject, err := c.Run(context.Background(), runService, "", RunHooks{},
		func(ctx context.Context, op *Op) (any, error) {
			resp, err := op.Client.Do(ctx, execDataRequest(op.Subject.ID))
			if err != nil {
				return nil, err
			}
			gotStatus = resp.Status
			return "ok", nil
		})
	if err != nil {
		t.Fatalf("Run returned an error after a completed login: %v", err)
	}
	if gotStatus != http.StatusOK {
		t.Fatalf("the data request answered %d, want %d", gotStatus, http.StatusOK)
	}
	if subject.ID != testPrincipalID {
		t.Fatalf("the operation acted as a subject other than the person who logged in")
	}
}

func TestLoginPassesThroughVerifying(t *testing.T) {
	c, p, st := newFinishTest(t)
	p.LoginAs(testPrincipalID)
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	release := p.Hold(http.MethodGet, "/api/auth/current-user")
	t.Cleanup(release)
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginOf(c).State == loginStateVerifying })
	p.WaitRequest(t, http.MethodGet, "/api/auth/current-user")

	if _, ok := storedRow(t, st); ok {
		t.Fatalf("a login that is still verifying stored a session")
	}
	release()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })
	if view := loginOf(c); view.State != loginStateDone {
		t.Fatalf("the released login ended in state %q with error %q, want %q", view.State, view.Error, loginStateDone)
	}
}

func TestLoginRefreshIsScheduled(t *testing.T) {
	c, p, _ := newFinishTest(t)
	completeLogin(t, c, p, testPrincipalID)
	// The completed attempt's deadline timer is still pending on the fake
	// clock; the second waiter is the connected worker's refresh wait. Wait
	// for it before moving the clock, so the refresh cannot be missed.
	p.Clock.WaitWaiters(t, 2)

	if got := countRequests(p, http.MethodGet, "/sso/refresh"); got != 0 {
		t.Fatalf("the completed login already refreshed the session %d times, want none", got)
	}
	p.Clock.AdvanceUntil(t, time.Minute, func() bool {
		return countRequests(p, http.MethodGet, "/sso/refresh") > 0
	})
	if got := countRequests(p, http.MethodGet, "/sso/refresh"); got < 1 {
		t.Fatalf("the worker did not refresh the new session, it made %d refreshes", got)
	}
}

func TestCloseDuringCompletion(t *testing.T) {
	c, p, st := newFinishTest(t)
	p.LoginAs(testPrincipalID)
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	release := holdAccept(t, p)
	p.Confirm()
	// The accept request arrives and waits at the portal: nothing is published
	// while it is held.
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool {
		return countRequests(p, http.MethodPost, "/auth/accept") >= 1
	})

	closed := make(chan struct{})
	go func() {
		c.Close()
		close(closed)
	}()
	// The shutdown must be the reason the attempt stops, not the release below:
	// wait until the service has begun to close before letting the request go.
	s := testSvc(t, c)
	eventually(t, "the service did not begin to shut down", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.closing
	})
	release()
	waitClosed(t, "Close did not return while a login was completing", closed)

	if _, ok := storedRow(t, st); ok {
		t.Fatalf("a login that completed after Close stored a session")
	}
}

func TestLateCompletionOfReplacedAttempt(t *testing.T) {
	c, p, st := newFinishTest(t)
	p.LoginAs(testPrincipalID)
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	release := holdAccept(t, p)
	p.Confirm()
	// The first attempt's accept request arrives and waits at the portal.
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool {
		return countRequests(p, http.MethodPost, "/auth/accept") >= 1
	})

	// A second attempt takes the first one's place while the first is still at
	// the accept step, and the second is not confirmed yet.
	p.ResetRequests()
	secondID := beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	release()
	// The released first attempt must publish nothing: no session may appear
	// while the second attempt is still unconfirmed, whatever the second one
	// does later.
	fakeportal.Never(t, func() bool {
		_, ok := storedRow(t, st)
		return ok
	})

	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })
	view := loginOf(c)
	if view.State != loginStateDone {
		t.Fatalf("the second attempt ended in state %q with error %q, want %q", view.State, view.Error, loginStateDone)
	}
	if view.AttemptID != secondID {
		t.Fatalf("the view shows an attempt other than the one that just completed")
	}
	row, ok := storedRow(t, st)
	if !ok {
		t.Fatalf("the second attempt stored no session")
	}
	if len(row.Cookies) != 1 || row.Cookies[0].Value != p.LastSession() {
		t.Fatalf("the stored session is not the one the second attempt completed")
	}
}

func TestDisableBeforePublish(t *testing.T) {
	c, p, st := newFinishTest(t)
	p.LoginAs(testPrincipalID)
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	release := p.Hold(http.MethodGet, "/api/auth/current-user")
	t.Cleanup(release)
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginOf(c).State == loginStateVerifying })
	p.WaitRequest(t, http.MethodGet, "/api/auth/current-user")

	if err := c.Disable(runService, "admin"); err != nil {
		t.Fatalf("Disable returned an error: %v", err)
	}
	release()
	// Close waits for the login goroutine, so the assertions below see what it
	// did after it was told to stop.
	c.Close()

	if got := stateOf(testSvc(t, c)); got != StateDisabled {
		t.Fatalf("a login after a disable left the service in state %q, want %q", got, StateDisabled)
	}
	if _, ok := storedRow(t, st); ok {
		t.Fatalf("a login that finished after a disable stored a session")
	}
}

func TestSaveFailure(t *testing.T) {
	c, p, st := newFinishTest(t)
	p.LoginAs(testPrincipalID)
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	if err := st.Close(); err != nil {
		t.Fatalf("closing the store: %v", err)
	}
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

	view := loginOf(c)
	if view.State != loginStateFailed {
		t.Fatalf("a login that could not be stored ended in state %q, want %q", view.State, loginStateFailed)
	}
	if view.Error != loginMsgNotSaved {
		t.Fatalf("the view error = %q, want %q", view.Error, loginMsgNotSaved)
	}
	if got := stateOf(testSvc(t, c)); got != StateNotConnected {
		t.Fatalf("a login that could not be stored left the service in state %q, want %q", got, StateNotConnected)
	}
}

func TestCompleteLoginFailure(t *testing.T) {
	c, p, st := newFinishTest(t)
	p.LoginAs(testPrincipalID)
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.FailAlways(http.MethodGet, "/api/auth/current-user", http.StatusInternalServerError, "")
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

	view := loginOf(c)
	if view.State != loginStateFailed {
		t.Fatalf("a login the service could not finish ended in state %q, want %q", view.State, loginStateFailed)
	}
	if view.Error != loginMsgNotCompleted {
		t.Fatalf("the view error = %q, want %q", view.Error, loginMsgNotCompleted)
	}
	if got := stateOf(testSvc(t, c)); got != StateNotConnected {
		t.Fatalf("a login the service could not finish left the service in state %q, want %q", got, StateNotConnected)
	}
	if _, ok := storedRow(t, st); ok {
		t.Fatalf("a login the service could not finish stored a session")
	}
	// The failure must be the service's own verdict: the login reached the
	// accept step and asked the plugin, instead of failing earlier.
	if got := countRequests(p, http.MethodPost, "/auth/accept"); got != 1 {
		t.Fatalf("the completion accepted the login %d times, want 1", got)
	}
	if got := countRequests(p, http.MethodGet, "/api/auth/current-user"); got != 1 {
		t.Fatalf("CompleteLogin was asked %d times, want 1", got)
	}
}

func TestLoginAsDifferentPerson(t *testing.T) {
	c, p, st := newFinishTest(t)
	completeLogin(t, c, p, testPrincipalID)

	if err := c.Disable(runService, "admin"); err != nil {
		t.Fatalf("Disable returned an error: %v", err)
	}
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("Enable returned an error: %v", err)
	}
	completeLogin(t, c, p, finishOtherID)

	principal, err := st.LoadPrincipal(runService)
	if err != nil {
		t.Fatalf("LoadPrincipal returned an error: %v", err)
	}
	if principal.ID != finishOtherID {
		t.Fatalf("the stored principal is not the person who logged in last")
	}
	if principal.Name != finishOtherName {
		t.Fatalf("the stored principal's name = %q, want %q", principal.Name, finishOtherName)
	}
	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if status.Principal == nil || status.Principal.ID != finishOtherID {
		t.Fatalf("the service reports a principal other than the person who logged in last")
	}
}

func TestCompletionAfterDeadlineIsNotSent(t *testing.T) {
	c, p, st := newFinishTest(t)
	p.LoginAs(testPrincipalID)
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	// The landing page is the last request of the chain; it arrives after the
	// attempt's deadline has passed.
	release := p.Hold(http.MethodGet, "/toolaud/et/")
	t.Cleanup(release)
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool {
		return countRequests(p, http.MethodGet, "/toolaud/et/") >= 1
	})
	p.Clock.Advance(LoginTimeout + time.Second)
	release()

	eventually(t, "the login did not end after a late landing answer", func() bool {
		return loginIsOver(loginOf(c).State)
	})
	view := loginOf(c)
	if view.State != loginStateFailed {
		t.Fatalf("a login whose chain ended after the deadline ended in state %q, want %q", view.State, loginStateFailed)
	}
	if view.Error != loginMsgNotCompleted {
		t.Fatalf("the view error = %q, want %q", view.Error, loginMsgNotCompleted)
	}
	// The attempt is over: the plugin must not be asked to prove a session the
	// core will not accept.
	if got := countRequests(p, http.MethodGet, "/api/auth/current-user"); got != 0 {
		t.Fatalf("CompleteLogin was asked %d times after the deadline, want none", got)
	}
	if got := countRequests(p, http.MethodGet, "/sso/token-info"); got != 0 {
		t.Fatalf("the session check was made %d times after the deadline, want none", got)
	}
	if _, ok := storedRow(t, st); ok {
		t.Fatalf("a login that ended after the deadline stored a session")
	}
}

func TestLatePublicationIsNotStored(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	st := testStore(t)
	gated := newGatedService(p)
	c := newTestCore(t, st, p, gated)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}

	p.LoginAs(testPrincipalID)
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	// The plugin is held at the publication: the clock can pass the deadline
	// between the checks of the completion and the store write.
	gated.closeGate(t)
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool {
		return countRequests(p, http.MethodGet, "/api/auth/current-user") >= 1
	})
	gated.waitCall(t)
	p.Clock.Advance(LoginTimeout + time.Second)
	gated.openGate()

	eventually(t, "the login did not end after the deadline passed before publication", func() bool {
		return loginIsOver(loginOf(c).State)
	})
	view := loginOf(c)
	if view.State != loginStateFailed {
		t.Fatalf("a login published after the deadline ended in state %q, want %q", view.State, loginStateFailed)
	}
	if view.Error != loginMsgNotCompleted {
		t.Fatalf("the view error = %q, want %q", view.Error, loginMsgNotCompleted)
	}
	if got := stateOf(testSvc(t, c)); got != StateNotConnected {
		t.Fatalf("a login published after the deadline left the service in state %q, want %q", got, StateNotConnected)
	}
	if _, ok := storedRow(t, st); ok {
		t.Fatalf("a login that was published after the deadline stored a session")
	}
}

// nameGateService is the test plugin with a seam in Name, the plugin call the
// publication makes after the proof and before loginUpdate: while the gate is
// closed, the attempt stands exactly between proof and save. The seam lets a
// test cancel the attempt there.
type nameGateService struct {
	*testService
	armed   atomic.Bool   // true once the test wants Name to wait at the gate
	gate    chan struct{} // the test closes it to let Name return
	reached chan struct{} // one value per Name call that waits at the gate
}

func (s *nameGateService) Name() string {
	if s.armed.Load() {
		select {
		case s.reached <- struct{}{}:
		default:
		}
		<-s.gate
	}
	return s.testService.Name()
}

// portalJar returns an attempt jar holding the fake portal's session cookie
// and one issuer cookie that must not survive promotion, as an attempt that
// just returned from the chain holds them.
func portalJar(t *testing.T, p *fakeportal.Portal, session string) *Jar {
	t.Helper()
	jar := NewJar(p.Clock.Now, false)
	portalURL, err := url.Parse(p.URL)
	if err != nil {
		t.Fatalf("parsing the portal URL: %v", err)
	}
	jar.SetCookies(portalURL, []*http.Cookie{{
		Name: "__Host-SESSION", Value: session, Path: "/", Secure: true,
	}})
	taraURL, err := url.Parse(p.TARAURL)
	if err != nil {
		t.Fatalf("parsing the TARA URL: %v", err)
	}
	jar.SetCookies(taraURL, []*http.Cookie{{
		Name: "SESSION", Value: "issuer-only", Path: "/", Secure: true,
	}})
	return jar
}

// startAttempt puts the service into one live login attempt of the current
// generation, as BeginLogin would, and returns the attempt.
func startAttempt(t *testing.T, s *svc, id string, deadline time.Time) *loginAttempt {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	a := &loginAttempt{
		id:     id,
		gen:    s.gen,
		cancel: func() {},
		view:   LoginView{AttemptID: id, State: loginStatePending, Revision: 1, Deadline: deadline},
	}
	s.login = a
	s.state = StateLoggingIn
	return a
}

// TestLateReplyCannotPublish checks the shared completion: a proof that
// arrives after the attempt was cancelled between proof and save publishes
// nothing, a stale attempt changes nothing, and a live attempt publishes once
// inside loginUpdate with discovery armed afterwards.
func TestLateReplyCannotPublish(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	p.AddPerson(finishOtherID, finishOtherName)

	// A second core logs the other person in, so that a fresh portal session
	// exists for the late attempt's jar.
	other := newTestCore(t, testStore(t), p, newTestService(p))
	if err := other.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	completeLogin(t, other, p, finishOtherID)
	lateSession := p.LastSession()
	if lateSession == "" {
		t.Fatalf("the login created no portal session")
	}

	// The core under test carries a prior published session row that a failed
	// completion must leave exactly as it was.
	p.Clock.Advance(time.Minute)
	priorCookie := "prior-session"
	st := testStore(t)
	now := p.Clock.Now()
	seedStoredService(t, st, runService, testPrincipalID, runPrincipalName, []store.Cookie{{
		Name: "__Host-SESSION", Value: priorCookie, Domain: "portal.test",
		HostOnly: true, Path: "/", Secure: true,
	}}, now)
	svc := &nameGateService{testService: newTestService(p), gate: make(chan struct{}), reached: make(chan struct{}, 8)}
	c, err := New(testCoreOptions(st, p, svc))
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	s := testSvc(t, c)
	deadline := p.Clock.Now().Add(LoginTimeout)
	genBefore := s.gen

	// Cancelled between the proof and the save: no publication, and the prior
	// stored session stays intact.
	attempt := startAttempt(t, s, "late-attempt", deadline)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.armed.Store(true)
	result := make(chan bool, 1)
	go func() {
		published, _ := c.completePortalAttempt(ctx, s, attempt, portalJar(t, p, lateSession), deadline)
		result <- published
	}()
	select {
	case <-svc.reached:
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("completePortalAttempt did not reach the save step after the proof")
	}
	cancel()
	close(svc.gate)
	select {
	case published := <-result:
		if published {
			t.Fatal("completePortalAttempt published a session cancelled between proof and save")
		}
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("completePortalAttempt did not return after the attempt was cancelled")
	}
	if s.state != StateNotConnected {
		t.Fatalf("a cancelled completion left the service in state %q, want %q", s.state, StateNotConnected)
	}
	if attempt.view.State != loginStateFailed || attempt.view.Error != loginMsgNotCompleted {
		t.Fatalf("a cancelled completion left the view in state %q with error %q, want %q and %q",
			attempt.view.State, attempt.view.Error, loginStateFailed, loginMsgNotCompleted)
	}
	row, ok := storedRow(t, st)
	if !ok {
		t.Fatal("a cancelled completion deleted the prior stored session")
	}
	if len(row.Cookies) != 1 || row.Cookies[0].Value != priorCookie {
		t.Fatal("a cancelled completion changed the prior stored session")
	}
	if s.gen != genBefore {
		t.Fatalf("a cancelled completion moved the generation to %d, want it left at %d", s.gen, genBefore)
	}

	// A stale attempt of another generation changes nothing at all.
	stale := startAttempt(t, s, "stale-attempt", deadline)
	stale.gen = s.gen + 7
	if published, _ := c.completePortalAttempt(context.Background(), s, stale, portalJar(t, p, lateSession), deadline); published {
		t.Fatal("completePortalAttempt published a session for an attempt of another generation")
	}
	if s.state != StateLoggingIn {
		t.Fatalf("a stale attempt changed the service state to %q, want it left in %q", s.state, StateLoggingIn)
	}
	if stale.view.State != loginStatePending {
		t.Fatalf("a stale attempt changed its view to %q, want it left %q", stale.view.State, loginStatePending)
	}
	row, _ = storedRow(t, st)
	if len(row.Cookies) != 1 || row.Cookies[0].Value != priorCookie {
		t.Fatal("a stale attempt changed the stored session")
	}

	// A live attempt publishes once, keeps only the portal's cookie, replaces
	// the prior row and arms post-commit discovery.
	live := startAttempt(t, s, "live-attempt", deadline)
	if published, _ := c.completePortalAttempt(context.Background(), s, live, portalJar(t, p, lateSession), deadline); !published {
		t.Fatal("completePortalAttempt did not publish a live attempt")
	}
	if s.state != StateConnected {
		t.Fatalf("a completed login left the service in state %q, want %q", s.state, StateConnected)
	}
	if live.view.State != loginStateDone {
		t.Fatalf("a completed login left the view in state %q, want %q", live.view.State, loginStateDone)
	}
	if s.gen != genBefore+1 {
		t.Fatalf("a completed login moved the generation to %d, want %d", s.gen, genBefore+1)
	}
	if !s.needDiscover {
		t.Fatal("a completed login did not arm actor discovery")
	}
	if s.principal == nil || s.principal.ID != finishOtherID || s.principal.Name != finishOtherName {
		t.Fatal("a completed login did not publish the principal who proved the session")
	}
	if s.sess == nil {
		t.Fatal("a completed login published no session in memory")
	}
	row, ok = storedRow(t, st)
	if !ok {
		t.Fatal("a completed login stored no session")
	}
	if len(row.Cookies) != 1 {
		t.Fatalf("the stored session holds %d cookies, want only the portal's one", len(row.Cookies))
	}
	if row.Cookies[0].Name != "__Host-SESSION" || row.Cookies[0].Value != lateSession {
		t.Fatal("the stored session is not the portal cookie the attempt proved")
	}
	principal, err := st.LoadPrincipal(runService)
	if err != nil {
		t.Fatalf("LoadPrincipal returned an error: %v", err)
	}
	if principal.ID != finishOtherID || principal.Name != finishOtherName {
		t.Fatal("the stored principal is not the person who proved the session")
	}
}

// captureClientService is the test plugin that keeps the client CompleteLogin
// was handed, so that a test can try to use it after the proof ended.
type captureClientService struct {
	*testService
	captured Client
}

func (s *captureClientService) CompleteLogin(ctx context.Context, c Client) (Actor, time.Time, error) {
	s.captured = c
	return s.testService.CompleteLogin(ctx, c)
}

// panicProofService panics inside CompleteLogin, keeping the context and
// client it was handed, so a test can check that both were released on a panic.
type panicProofService struct {
	*testService
	proofCtx context.Context
	captured Client
}

func (s *panicProofService) CompleteLogin(ctx context.Context, c Client) (Actor, time.Time, error) {
	s.proofCtx = ctx
	s.captured = c
	panic("proof panic")
}

// lateProofService returns a valid proof only after its proof scope ended.
type lateProofService struct {
	*testService
}

func (s *lateProofService) CompleteLogin(ctx context.Context, c Client) (Actor, time.Time, error) {
	principal, exp, err := s.testService.CompleteLogin(ctx, c)
	if err != nil {
		return Actor{}, time.Time{}, err
	}
	<-ctx.Done()
	return principal, exp, nil
}

// TestCompleteLoginClientScoped checks that the client handed to CompleteLogin
// is scoped to the proof: it cannot send anything after the callback returns,
// and a proof that comes back after its scope expired is not published.
func TestCompleteLoginClientScoped(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, runPrincipalName)

	other := newTestCore(t, testStore(t), p, newTestService(p))
	if err := other.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	completeLogin(t, other, p, testPrincipalID)
	session := p.LastSession()
	if session == "" {
		t.Fatal("the login created no portal session")
	}

	svc := &captureClientService{testService: newTestService(p)}
	st := testStore(t)
	c, err := New(testCoreOptions(st, p, svc))
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	s := testSvc(t, c)
	deadline := p.Clock.Now().Add(LoginTimeout)
	attempt := startAttempt(t, s, "scoped-attempt", deadline)
	if published, _ := c.completePortalAttempt(context.Background(), s, attempt, portalJar(t, p, session), deadline); !published {
		t.Fatal("completePortalAttempt did not publish a live attempt")
	}
	if svc.captured == nil {
		t.Fatal("CompleteLogin received no client")
	}
	before := countRequests(p, http.MethodGet, "/api/auth/current-user")
	_, err = svc.captured.Do(context.Background(), Request{Endpoint: "current-user"})
	if err == nil {
		t.Fatal("the client handed to CompleteLogin kept working after publication")
	}
	if code := CodeOf(err); code != CodeBadRequest {
		t.Fatalf("a client used after publication returned code %q, want %q", code, CodeBadRequest)
	}
	if err.Error() != "bad_request: operation is over" {
		t.Fatalf("a client used after publication returned %q, want %q", err.Error(), "bad_request: operation is over")
	}
	if got := countRequests(p, http.MethodGet, "/api/auth/current-user"); got != before {
		t.Fatalf("a client used after publication sent %d request(s), want none", got-before)
	}

	// A proof that arrives after the proof scope expired is not published.
	late := &lateProofService{testService: newTestService(p)}
	st2 := testStore(t)
	c2, err := New(testCoreOptions(st2, p, late))
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	t.Cleanup(c2.Close)
	if err := c2.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	s2 := testSvc(t, c2)
	deadline2 := p.Clock.Now().Add(LoginTimeout)
	attempt2 := startAttempt(t, s2, "late-proof", deadline2)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if published, _ := c2.completePortalAttempt(ctx, s2, attempt2, portalJar(t, p, session), deadline2); published {
		t.Fatal("completePortalAttempt published a proof that arrived after its scope expired")
	}
	if s2.state != StateNotConnected {
		t.Fatalf("a late proof left the service in state %q, want %q", s2.state, StateNotConnected)
	}
	if attempt2.view.State != loginStateFailed || attempt2.view.Error != loginMsgNotCompleted {
		t.Fatalf("a late proof left the view in state %q with error %q, want %q and %q",
			attempt2.view.State, attempt2.view.Error, loginStateFailed, loginMsgNotCompleted)
	}
	if _, ok := storedRow(t, st2); ok {
		t.Fatal("a proof that arrived after its scope expired stored a session")
	}

	// A panic in CompleteLogin still cancels the proof scope and closes the
	// client it was handed.
	panicking := &panicProofService{testService: newTestService(p)}
	st3 := testStore(t)
	c3, err := New(testCoreOptions(st3, p, panicking))
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	t.Cleanup(c3.Close)
	if err := c3.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	s3 := testSvc(t, c3)
	deadline3 := p.Clock.Now().Add(LoginTimeout)
	attempt3 := startAttempt(t, s3, "panic-proof", deadline3)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("completePortalAttempt swallowed the plugin panic")
			}
		}()
		c3.completePortalAttempt(context.Background(), s3, attempt3, portalJar(t, p, session), deadline3)
	}()
	if panicking.proofCtx == nil {
		t.Fatal("CompleteLogin received no context")
	}
	if panicking.proofCtx.Err() == nil {
		t.Fatal("a panic in CompleteLogin left the proof context alive")
	}
	if panicking.captured == nil {
		t.Fatal("CompleteLogin received no client")
	}
	if _, err := panicking.captured.Do(context.Background(), Request{Endpoint: "current-user"}); err == nil {
		t.Fatal("a client handed to a panicking CompleteLogin kept working")
	}
}

// companyLoginService proves the session through the test plugin but reports
// the logged-in identity as a company with an eleven-digit registry code. It
// embeds plainService so no identity discovery can report the company as a
// person after the login.
type companyLoginService struct {
	*plainService
	actor Actor
}

func (s *companyLoginService) CompleteLogin(ctx context.Context, c Client) (Actor, time.Time, error) {
	_, exp, err := s.plainService.CompleteLogin(ctx, c)
	if err != nil {
		return Actor{}, time.Time{}, err
	}
	return s.actor, exp, nil
}

// TestCompanyLoginNotRecorded checks that a company login never becomes a
// registry person, even when its registry code has eleven digits.
func TestCompanyLoginNotRecorded(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, "Example OÜ")
	svc := &companyLoginService{
		plainService: &plainService{inner: newTestService(p)},
		actor:        Actor{ID: registryOwnerCode, Name: "Example OÜ", Kind: "company", Relation: "OWNER"},
	}
	st := testStore(t)
	c := newTestCore(t, st, p, svc)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	completeLogin(t, c, p, registryOwnerCode)

	ids, err := st.KnownIdentities()
	if err != nil {
		t.Fatalf("reading the identity registry: %v", err)
	}
	if len(ids) != 0 {
		t.Fatalf("a company login recorded %d identity row(s), want none", len(ids))
	}
	principal, err := st.LoadPrincipal(runService)
	if err != nil {
		t.Fatalf("LoadPrincipal returned an error: %v", err)
	}
	if principal.ID != registryOwnerCode {
		t.Fatal("the company login did not store its principal")
	}
}

// pinNamesakeCode is a synthetic second personal code that carries the same
// display name as registryOwnerCode. No failure message prints it.
const pinNamesakeCode = "49901010001"

// newEnrolledPinTest builds a core with the owner enrolled through the owner
// QR login, optionally with a namesake known to the portal.
func newEnrolledPinTest(t *testing.T, namesake bool) (*Core, *fakeportal.Portal, *store.Store) {
	t.Helper()
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	if namesake {
		p.AddPerson(pinNamesakeCode, registryOwnerName)
	}
	st := testStore(t)
	c := newTestCore(t, st, p, newTestService(p))
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	completeLogin(t, c, p, registryOwnerCode)
	return c, p, st
}

// TestPinSameCodeDifferentName checks the shared pre-publication comparison for
// synthetic future agent and automatic attempts: the same personal code under
// another name is the same person and is published, keeping one stable person
// reference.
func TestPinSameCodeDifferentName(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source LoginSource
	}{
		{name: "agent", source: Agent},
		{name: "automatic", source: AutomaticCard},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				c  *Core
				p  *fakeportal.Portal
				st *store.Store
			)
			if tc.source == AutomaticCard {
				var signer *testCardSigner
				p, signer = cardPortal(t)
				c, st = newCardCore(t, p, func(o *Options) {
					o.Card = signer
					o.CardServices = []string{runService}
				})
				enableCardService(t, c)
				completeLogin(t, c, p, registryOwnerCode)
				expireForTest(t, c, testSvc(t, c), expiryCauseConfirmed)
			} else {
				c, p, st = newEnrolledPinTest(t, false)
			}
			personID, err := st.LoginPerson(runService, registryOwnerCode)
			if err != nil || personID <= 0 {
				t.Fatalf("LoginPerson returned %d (err %v), want the enrolled person", personID, err)
			}
			pin, err := c.pinLoginPerson(runService, registryOwnerCode)
			if err != nil || pin == nil {
				t.Fatalf("pinLoginPerson returned no pin (err %v)", err)
			}
			if pin.personID != personID || pin.principalID != registryOwnerCode {
				t.Fatal("pinLoginPerson did not capture the stable reference and exact principal")
			}
			p.Clock.Advance(time.Second)
			p.AddPerson(registryOwnerCode, "MARI MAASIKAS")
			portalSession := p.NewSession(registryOwnerCode)
			s := testSvc(t, c)
			deadline := p.Clock.Now().Add(LoginTimeout)
			attempt := startAttempt(t, s, "pin-same-person", deadline)
			attempt.pin = pin
			attempt.view.Source = tc.source
			attempt.view.PinnedPersonID = pin.personID
			if tc.source == AutomaticCard {
				attempt.offer = authn.Offer{
					Binding: "govsso", Provider: "govsso",
					Method: authn.MethodIDCard, Input: authn.InputNone,
					Surface: authn.SurfaceNone, LocalCard: true,
				}
			}
			if tc.source == Agent {
				tok, terr := st.CreateTokenWithAccess(agentLoginLabel, HashAgentToken("tb_pin_agent_token"), store.Access{
					Grants: []store.Grant{{
						Service: runService, PrincipalID: registryOwnerCode, ActorID: registryOwnerCode,
					}},
					MayLogin: true,
				}, p.Clock.Now().Unix(), nil)
				if terr != nil {
					t.Fatalf("CreateTokenWithAccess for the pinned agent attempt: %v", terr)
				}
				attempt.starterID = tok.ID
				attempt.view.StarterID = tok.ID
			}
			if published, _ := c.completePortalAttempt(context.Background(), s, attempt, portalJar(t, p, portalSession), deadline); !published {
				t.Fatal("a pinned login with the same code and another name was not published")
			}
			if attempt.view.State != loginStateDone || attempt.view.Error != "" {
				t.Fatalf("the pinned login ended in state %q with error %q, want done without error",
					attempt.view.State, attempt.view.Error)
			}
			principal, err := st.LoadPrincipal(runService)
			if err != nil {
				t.Fatalf("LoadPrincipal after the pinned login: %v", err)
			}
			if principal.ID != registryOwnerCode || principal.Name != "MARI MAASIKAS" {
				t.Fatal("the pinned login did not store the same code with its newer name")
			}
			owner, ok := registryIdentity(t, st, registryOwnerCode)
			if !ok || owner.PersonID != personID {
				t.Fatal("the pinned login changed the stable registry person reference")
			}
			if owner.Name != "MARI MAASIKAS" {
				t.Fatal("the registry did not accept the newer spelling for the same person")
			}
			ids, err := st.KnownIdentities()
			if err != nil {
				t.Fatalf("KnownIdentities after the pinned login: %v", err)
			}
			if len(ids) != 1 {
				t.Fatalf("the pinned login left %d identities, want 1", len(ids))
			}
		})
	}
}

// TestPinNamesakesDiffer checks that the shared pre-publication comparison
// compares the code and service principal, never the display name: an equal
// name with a different code is refused with the original different-person
// error and changes nothing.
func TestPinNamesakesDiffer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source LoginSource
	}{
		{name: "agent", source: Agent},
		{name: "automatic", source: AutomaticCard},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, p, st := newEnrolledPinTest(t, true)
			personID, err := st.LoginPerson(runService, registryOwnerCode)
			if err != nil || personID <= 0 {
				t.Fatalf("LoginPerson returned %d (err %v), want the enrolled person", personID, err)
			}
			pin, err := c.pinLoginPerson(runService, registryOwnerCode)
			if err != nil || pin == nil {
				t.Fatalf("pinLoginPerson returned no pin (err %v)", err)
			}
			prior, ok := storedRow(t, st)
			if !ok {
				t.Fatal("the enrolled owner has no stored session")
			}
			priorPrincipal, err := st.LoadPrincipal(runService)
			if err != nil {
				t.Fatalf("LoadPrincipal before the namesake login: %v", err)
			}
			beforeIDs, err := st.KnownIdentities()
			if err != nil {
				t.Fatalf("KnownIdentities before the namesake login: %v", err)
			}
			portalSession := p.NewSession(pinNamesakeCode)
			s := testSvc(t, c)
			deadline := p.Clock.Now().Add(LoginTimeout)
			attempt := startAttempt(t, s, "pin-namesake", deadline)
			attempt.pin = pin
			attempt.view.Source = tc.source
			attempt.view.PinnedPersonID = pin.personID
			if published, _ := c.completePortalAttempt(context.Background(), s, attempt, portalJar(t, p, portalSession), deadline); published {
				t.Fatal("a pinned login published a namesake with a different code")
			}
			if attempt.view.State != loginStateFailed ||
				attempt.view.Error != "the login was confirmed by a different person" {
				t.Fatalf("a rejected namesake ended in state %q with error %q, want the fixed different-person failure",
					attempt.view.State, attempt.view.Error)
			}
			if got := stateOf(testSvc(t, c)); got != StateNotConnected {
				t.Fatalf("a rejected namesake left the service in state %q, want %q", got, StateNotConnected)
			}
			after, ok := storedRow(t, st)
			if !ok {
				t.Fatal("a rejected namesake removed the prior stored session")
			}
			if len(after.Cookies) != len(prior.Cookies) || after.CreatedAt != prior.CreatedAt ||
				after.ExpiresAt != prior.ExpiresAt {
				t.Fatal("a rejected namesake changed the prior stored session")
			}
			for i := range prior.Cookies {
				if after.Cookies[i].Name != prior.Cookies[i].Name ||
					after.Cookies[i].Value != prior.Cookies[i].Value ||
					after.Cookies[i].Domain != prior.Cookies[i].Domain ||
					after.Cookies[i].Path != prior.Cookies[i].Path {
					t.Fatal("a rejected namesake changed the prior stored session cookies")
				}
			}
			principal, err := st.LoadPrincipal(runService)
			if err != nil {
				t.Fatalf("LoadPrincipal after the rejected namesake: %v", err)
			}
			if principal.ID != priorPrincipal.ID || principal.Name != priorPrincipal.Name {
				t.Fatal("a rejected namesake changed the stored principal")
			}
			afterIDs, err := st.KnownIdentities()
			if err != nil {
				t.Fatalf("KnownIdentities after the rejected namesake: %v", err)
			}
			if len(afterIDs) != len(beforeIDs) {
				t.Fatalf("a rejected namesake left %d identities, want %d", len(afterIDs), len(beforeIDs))
			}
			if _, ok := registryIdentity(t, st, pinNamesakeCode); ok {
				t.Fatal("a rejected namesake learned the other person as an identity")
			}
		})
	}
}

// TestFirstOwnerEnrollment checks that an authenticated owner QR setup
// establishes the first identity, while a guarded attempt with no prior
// enrollment is refused and writes nothing.
func TestFirstOwnerEnrollment(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	st := testStore(t)
	c := newTestCore(t, st, p, newTestService(p))
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	if _, err := st.LoginPerson(runService, registryOwnerCode); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("LoginPerson before owner enrollment returned %v, want ErrNotFound", err)
	}
	if _, err := c.pinLoginPerson(runService, registryOwnerCode); err == nil {
		t.Fatal("pinLoginPerson accepted a service with no enrolled principal")
	}

	completeLogin(t, c, p, registryOwnerCode)
	personID, err := st.LoginPerson(runService, registryOwnerCode)
	if err != nil || personID <= 0 {
		t.Fatalf("LoginPerson after owner enrollment returned %d (err %v)", personID, err)
	}
	pin, err := c.pinLoginPerson(runService, registryOwnerCode)
	if err != nil || pin == nil {
		t.Fatalf("pinLoginPerson after owner enrollment returned no pin (err %v)", err)
	}
	if pin.personID != personID || pin.principalID != registryOwnerCode {
		t.Fatal("pinLoginPerson did not capture the enrolled reference and exact principal")
	}
	owner, ok := registryIdentity(t, st, registryOwnerCode)
	if !ok || len(owner.Sources) != 1 || owner.Sources[0].Role != "principal" {
		t.Fatal("the authenticated owner setup did not establish the principal source")
	}

	for _, tc := range []struct {
		name   string
		source LoginSource
	}{
		{name: "agent", source: Agent},
		{name: "automatic", source: AutomaticCard},
	} {
		t.Run(tc.name+" guarded first attempt", func(t *testing.T) {
			p2 := fakeportal.New(t)
			p2.AddPerson(registryOwnerCode, registryOwnerName)
			st2 := testStore(t)
			c2 := newTestCore(t, st2, p2, newTestService(p2))
			if err := c2.Enable(runService, "admin"); err != nil {
				t.Fatalf("enabling the service: %v", err)
			}
			portalSession := p2.NewSession(registryOwnerCode)
			s := testSvc(t, c2)
			deadline := p2.Clock.Now().Add(LoginTimeout)
			attempt := startAttempt(t, s, "guarded-first", deadline)
			attempt.pin = &loginPin{personID: 1, principalID: registryOwnerCode}
			attempt.view.Source = tc.source
			attempt.view.PinnedPersonID = 1
			if published, _ := c2.completePortalAttempt(context.Background(), s, attempt, portalJar(t, p2, portalSession), deadline); published {
				t.Fatal("a guarded attempt enrolled the first identity")
			}
			if attempt.view.State != loginStateFailed ||
				attempt.view.Error != "the login was confirmed by a different person" {
				t.Fatalf("a guarded first attempt ended in state %q with error %q, want the fixed different-person failure",
					attempt.view.State, attempt.view.Error)
			}
			if got := stateOf(testSvc(t, c2)); got != StateNotConnected {
				t.Fatalf("a guarded first attempt left the service in state %q, want %q", got, StateNotConnected)
			}
			if _, ok := storedRow(t, st2); ok {
				t.Fatal("a guarded first attempt stored a session")
			}
			if _, err := st2.LoadPrincipal(runService); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("a guarded first attempt stored a principal (err %v)", err)
			}
			if ids, err := st2.KnownIdentities(); err != nil || len(ids) != 0 {
				t.Fatalf("a guarded first attempt left %d identities (err %v), want none", len(ids), err)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		source LoginSource
	}{
		{name: "agent", source: Agent},
		{name: "automatic", source: AutomaticCard},
	} {
		t.Run(tc.name+" guarded first attempt without pin", func(t *testing.T) {
			p2 := fakeportal.New(t)
			p2.AddPerson(registryOwnerCode, registryOwnerName)
			st2 := testStore(t)
			c2 := newTestCore(t, st2, p2, newTestService(p2))
			if err := c2.Enable(runService, "admin"); err != nil {
				t.Fatalf("enabling the service: %v", err)
			}
			portalSession := p2.NewSession(registryOwnerCode)
			s := testSvc(t, c2)
			deadline := p2.Clock.Now().Add(LoginTimeout)
			attempt := startAttempt(t, s, "guarded-no-pin", deadline)
			attempt.view.Source = tc.source
			if published, _ := c2.completePortalAttempt(context.Background(), s, attempt, portalJar(t, p2, portalSession), deadline); published {
				t.Fatal("a guarded attempt without a pin enrolled the first identity")
			}
			if attempt.view.State != loginStateFailed ||
				attempt.view.Error != "the login was confirmed by a different person" {
				t.Fatalf("a guarded attempt without a pin ended in state %q with error %q",
					attempt.view.State, attempt.view.Error)
			}
			if got := stateOf(testSvc(t, c2)); got != StateNotConnected {
				t.Fatalf("a guarded attempt without a pin left the service in state %q, want %q", got, StateNotConnected)
			}
			if _, ok := storedRow(t, st2); ok {
				t.Fatal("a guarded attempt without a pin stored a session")
			}
			if _, err := st2.LoadPrincipal(runService); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("a guarded attempt without a pin stored a principal (err %v)", err)
			}
			if ids, err := st2.KnownIdentities(); err != nil || len(ids) != 0 {
				t.Fatalf("a guarded attempt without a pin left %d identities (err %v), want none", len(ids), err)
			}
		})
	}

	t.Run("stored owner push proves the selected code", func(t *testing.T) {
		p3 := fakeportal.New(t)
		p3.AddPerson(registryOwnerCode, registryOwnerName)
		p3.AddPerson(pinNamesakeCode, registryOwnerName)
		st3 := testStore(t)
		c3 := newTestCore(t, st3, p3, newTestService(p3))
		if err := c3.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service: %v", err)
		}
		if err := st3.SetAdminHash("test-admin-hash", 1, nil); err != nil {
			t.Fatalf("seeding the admin setup: %v", err)
		}
		if err := st3.SaveOwnerContact(store.OwnerContact{
			IDCode: registryOwnerCode, Phone: taraPushPhone, Revision: 1,
		}, 1); err != nil {
			t.Fatalf("saving the owner push contact: %v", err)
		}

		// A namesake with a different code never satisfies the selected code.
		p3.LoginAs(pinNamesakeCode)
		if id, err := c3.BeginLogin(runService, LoginOptions{Method: LoginMobileID}); err != nil || id == "" {
			t.Fatalf("BeginLogin refused the stored Mobile-ID push: id=%q err=%v", id, err)
		}
		p3.WaitRequest(t, http.MethodPost, "/auth/mid/init")
		p3.Confirm()
		p3.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c3).State) })
		view := loginOf(c3)
		if view.State != loginStateFailed || view.Error != "the login was confirmed by a different person" {
			t.Fatalf("a stored push confirmed by another code ended in state %q with error %q",
				view.State, view.Error)
		}
		if _, ok := storedRow(t, st3); ok {
			t.Fatal("a stored push confirmed by another code stored a session")
		}
		if ids, err := st3.KnownIdentities(); err != nil || len(ids) != 0 {
			t.Fatalf("a refused stored push left %d identities (err %v), want none", len(ids), err)
		}

		// The selected code, proved by the portal, establishes the first identity.
		p3.LoginAs(registryOwnerCode)
		p3.ResetRequests()
		if id, err := c3.BeginLogin(runService, LoginOptions{Method: LoginMobileID}); err != nil || id == "" {
			t.Fatalf("BeginLogin refused the stored Mobile-ID push: id=%q err=%v", id, err)
		}
		p3.WaitRequest(t, http.MethodPost, "/auth/mid/init")
		p3.Confirm()
		p3.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c3).State) })
		view = loginOf(c3)
		if view.State != loginStateDone || view.Error != "" {
			t.Fatalf("a stored push with the selected code ended in state %q with error %q",
				view.State, view.Error)
		}
		if _, ok := storedRow(t, st3); !ok {
			t.Fatal("a stored push with the selected code stored no session")
		}
		if personID, err := st3.LoginPerson(runService, registryOwnerCode); err != nil || personID <= 0 {
			t.Fatalf("LoginPerson after the stored push returned %d (err %v)", personID, err)
		}
		if owner, ok := registryIdentity(t, st3, registryOwnerCode); !ok || len(owner.Sources) != 1 ||
			owner.Sources[0].Role != "principal" {
			t.Fatal("the stored push did not establish the first principal source")
		}
	})

	t.Run("manual Mobile-ID code must match portal proof", func(t *testing.T) {
		p4 := fakeportal.New(t)
		p4.AddPerson(registryOwnerCode, registryOwnerName)
		p4.AddPerson(pinNamesakeCode, registryOwnerName)
		st4 := testStore(t)
		c4 := newTestCore(t, st4, p4, newTestService(p4))
		if err := c4.Enable(runService, "admin"); err != nil {
			t.Fatalf("enabling the service: %v", err)
		}
		manual := LoginOptions{Method: LoginMobileID, Phone: taraPushPhone, IDCode: registryOwnerCode}

		// The portal authenticates another person than the manually supplied code.
		p4.LoginAs(pinNamesakeCode)
		if id, err := c4.BeginLogin(runService, manual); err != nil || id == "" {
			t.Fatalf("BeginLogin refused the manual Mobile-ID login: id=%q err=%v", id, err)
		}
		p4.WaitRequest(t, http.MethodPost, "/auth/mid/init")
		p4.Confirm()
		p4.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c4).State) })
		view := loginOf(c4)
		if view.State != loginStateFailed || view.Error != "the login was confirmed by a different person" {
			t.Fatalf("a manual code proved as another person ended in state %q with error %q",
				view.State, view.Error)
		}
		if _, ok := storedRow(t, st4); ok {
			t.Fatal("a mismatched manual Mobile-ID code stored a session")
		}
		if ids, err := st4.KnownIdentities(); err != nil || len(ids) != 0 {
			t.Fatalf("a mismatched manual code left %d identities (err %v), want none", len(ids), err)
		}

		// The same manual code, proved by the portal, enrolls the first owner.
		p4.LoginAs(registryOwnerCode)
		p4.ResetRequests()
		if id, err := c4.BeginLogin(runService, manual); err != nil || id == "" {
			t.Fatalf("BeginLogin refused the matching manual Mobile-ID login: id=%q err=%v", id, err)
		}
		p4.WaitRequest(t, http.MethodPost, "/auth/mid/init")
		p4.Confirm()
		p4.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c4).State) })
		view = loginOf(c4)
		if view.State != loginStateDone || view.Error != "" {
			t.Fatalf("a matching manual Mobile-ID login ended in state %q with error %q",
				view.State, view.Error)
		}
		if _, ok := storedRow(t, st4); !ok {
			t.Fatal("a matching manual Mobile-ID login stored no session")
		}
		if personID, err := st4.LoginPerson(runService, registryOwnerCode); err != nil || personID <= 0 {
			t.Fatalf("LoginPerson after the manual login returned %d (err %v)", personID, err)
		}
	})
}

// identitiesSame compares two registry snapshots field by field without
// printing any identity value.
func identitiesSame(a, b []store.KnownIdentity) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].PersonID != b[i].PersonID || a[i].IDCode != b[i].IDCode ||
			a[i].Name != b[i].Name || a[i].FirstSeen != b[i].FirstSeen ||
			a[i].LastSeen != b[i].LastSeen || len(a[i].Sources) != len(b[i].Sources) {
			return false
		}
		for j := range a[i].Sources {
			if a[i].Sources[j] != b[i].Sources[j] {
				return false
			}
		}
	}
	return true
}

// TestLoginDifferentPersonDiscarded checks that an agent login confirmed by a
// different person is discarded before saving anything: old rows and the actor
// cache stay untouched, the fixed different-person failure is shown and no
// discovery runs.
func TestLoginDifferentPersonDiscarded(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	p.AddPerson(pinNamesakeCode, registryOwnerName)
	setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, false)
	now := p.Clock.Now().Unix()
	if err := setup.st.ReplaceActors(runService, registryOwnerCode, []store.ActorRow{
		{ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: now},
	}); err != nil {
		t.Fatalf("ReplaceActors returned an error: %v", err)
	}
	beforeIDs, err := setup.st.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities before the login: %v", err)
	}
	beforeActors, err := setup.st.ListActors(runService, registryOwnerCode)
	if err != nil {
		t.Fatalf("ListActors before the login: %v", err)
	}
	beforeGrants, err := setup.st.GrantsOf(setup.tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf before the login: %v", err)
	}
	beforePrincipal, err := setup.st.LoadPrincipal(runService)
	if err != nil {
		t.Fatalf("LoadPrincipal before the login: %v", err)
	}

	c := newTestCore(t, setup.st, p, newTestService(p))
	p.ResetRequests()
	id, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginSmartIDQR))
	if err != nil || id == "" {
		t.Fatalf("agent BeginLogin returned an error or empty id: %v", err)
	}
	view := loginOf(c)
	if view.Source != Agent || view.StarterID != setup.tok.ID || view.PinnedPersonID != setup.personID {
		t.Fatal("the agent attempt did not pin its source, starter and enrolled person")
	}
	p.LoginAs(pinNamesakeCode)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

	view = loginOf(c)
	if view.State != loginStateFailed || view.Error != "the login was confirmed by a different person" {
		t.Fatalf("the different-person attempt ended in state %q with error %q, want the fixed different-person failure",
			view.State, view.Error)
	}
	if _, err := setup.st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a different-person agent login stored a session: %v", err)
	}
	principal, err := setup.st.LoadPrincipal(runService)
	if err != nil {
		t.Fatalf("LoadPrincipal after the rejected login: %v", err)
	}
	if principal.ID != beforePrincipal.ID || principal.Name != beforePrincipal.Name {
		t.Fatal("a rejected agent login changed the stored principal")
	}
	afterIDs, err := setup.st.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities after the rejected login: %v", err)
	}
	if !identitiesSame(beforeIDs, afterIDs) {
		t.Fatal("a rejected agent login changed the identity registry")
	}
	if _, ok := registryIdentity(t, setup.st, pinNamesakeCode); ok {
		t.Fatal("a rejected agent login learned the other person")
	}
	afterActors, err := setup.st.ListActors(runService, registryOwnerCode)
	if err != nil {
		t.Fatalf("ListActors after the rejected login: %v", err)
	}
	if !actorRowsSame(beforeActors, afterActors) {
		t.Fatal("a rejected agent login changed the actor cache")
	}
	afterGrants, err := setup.st.GrantsOf(setup.tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf after the rejected login: %v", err)
	}
	if len(afterGrants) != len(beforeGrants) || len(afterGrants) == 0 ||
		afterGrants[0].Service != beforeGrants[0].Service ||
		afterGrants[0].PrincipalID != beforeGrants[0].PrincipalID ||
		afterGrants[0].ActorID != beforeGrants[0].ActorID {
		t.Fatal("a rejected agent login changed the token grants")
	}
	if got := countRequests(p, http.MethodGet, "/api/auth/representatives"); got != 0 {
		t.Fatalf("a rejected agent login ran discovery (%d discovery requests)", got)
	}
	if got := countRequests(p, http.MethodGet, "/api/auth/current-user"); got != 1 {
		t.Fatalf("a rejected agent login made %d current-user requests, want 1", got)
	}
	if got := stateOf(testSvc(t, c)); got != StateNotConnected {
		t.Fatalf("a rejected agent login left the service in state %q, want %q", got, StateNotConnected)
	}
	expectAgentAuditClosed(t, setup.st, "denied")
}

// TestAgentPinRejectsKnownChild checks that an agent attempt pinned to the
// enrolled owner cannot publish a represented child's verified session even
// when the child is already known to the registry and actor cache.
func TestAgentPinRejectsKnownChild(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	p.AddPerson(agentChildCode, "Laps Lapsik")
	p.AddChild(registryOwnerCode, agentChildCode)
	setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, false)
	now := p.Clock.Now().Unix()
	if err := setup.st.ReplaceActors(runService, registryOwnerCode, []store.ActorRow{
		{ID: registryOwnerCode, Name: registryOwnerName, Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: now},
		{ID: agentChildCode, Name: "Laps Lapsik", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: now},
	}); err != nil {
		t.Fatalf("ReplaceActors returned an error: %v", err)
	}
	child, ok := registryIdentity(t, setup.st, agentChildCode)
	if !ok || len(child.Sources) != 1 || child.Sources[0].Role != "represented" {
		t.Fatal("the fixture did not record the child as a represented person")
	}
	beforeIDs, err := setup.st.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities before the login: %v", err)
	}
	beforeActors, err := setup.st.ListActors(runService, registryOwnerCode)
	if err != nil {
		t.Fatalf("ListActors before the login: %v", err)
	}
	c := newTestCore(t, setup.st, p, newTestService(p))
	p.ResetRequests()
	id, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginSmartIDQR))
	if err != nil || id == "" {
		t.Fatalf("agent BeginLogin returned an error or empty id: %v", err)
	}
	p.LoginAs(agentChildCode)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

	view := loginOf(c)
	if view.State != loginStateFailed || view.Error != "the login was confirmed by a different person" {
		t.Fatalf("a known-child agent login ended in state %q with error %q, want the fixed different-person failure",
			view.State, view.Error)
	}
	if _, err := setup.st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a known-child agent login stored a session: %v", err)
	}
	principal, err := setup.st.LoadPrincipal(runService)
	if err != nil || principal.ID != registryOwnerCode {
		t.Fatalf("a known-child agent login changed the stored principal: %v", err)
	}
	afterIDs, err := setup.st.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities after the rejected login: %v", err)
	}
	if !identitiesSame(beforeIDs, afterIDs) {
		t.Fatal("a known-child agent login changed the identity registry")
	}
	childAfter, ok := registryIdentity(t, setup.st, agentChildCode)
	if !ok || len(childAfter.Sources) != 1 || childAfter.Sources[0].Role != "represented" {
		t.Fatal("a known-child agent login changed the child's represented role")
	}
	afterActors, err := setup.st.ListActors(runService, registryOwnerCode)
	if err != nil {
		t.Fatalf("ListActors after the rejected login: %v", err)
	}
	if !actorRowsSame(beforeActors, afterActors) {
		t.Fatal("a known-child agent login changed the actor cache")
	}
	if got := countRequests(p, http.MethodGet, "/api/auth/representatives"); got != 0 {
		t.Fatalf("a rejected known-child login ran discovery (%d requests)", got)
	}
	expectAgentAuditClosed(t, setup.st, "denied")
}

// TestAgentRevokedBeforeIdentityCommit checks that losing the starter token's
// MayLogin authorization between the portal proof and the save refuses
// publication without committing the verified identity observation.
func TestAgentRevokedBeforeIdentityCommit(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, false)
	gateSvc := &nameGateService{
		testService: newTestService(p),
		gate:        make(chan struct{}),
		reached:     make(chan struct{}, 8),
	}
	c := newTestCore(t, setup.st, p, gateSvc)
	p.ResetRequests()
	ownerBefore, ok := registryIdentity(t, setup.st, registryOwnerCode)
	if !ok {
		t.Fatal("the fixture has no owner identity")
	}
	id, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginSmartIDQR))
	if err != nil || id == "" {
		t.Fatalf("agent BeginLogin returned an error or empty id: %v", err)
	}
	p.LoginAs(registryOwnerCode)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	gateSvc.armed.Store(true)
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool {
		select {
		case <-gateSvc.reached:
			return true
		default:
			return false
		}
	})
	if err := setup.st.ReplaceAccess(setup.tok.ID, store.Access{
		Grants: []store.Grant{{
			Service: runService, PrincipalID: registryOwnerCode, ActorID: registryOwnerCode,
		}},
		MayLogin: false,
	}, p.Clock.Now().Unix(), nil); err != nil {
		t.Fatalf("ReplaceAccess returned an error: %v", err)
	}
	close(gateSvc.gate)
	eventually(t, "the revoked agent login did not end", func() bool {
		return loginIsOver(loginOf(c).State)
	})
	view := loginOf(c)
	if view.State != loginStateFailed || view.Error != "the login was confirmed by a different person" {
		t.Fatalf("a revoked agent login ended in state %q with error %q, want the fixed failure",
			view.State, view.Error)
	}
	if _, err := setup.st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a revoked agent login stored a session: %v", err)
	}
	principal, err := setup.st.LoadPrincipal(runService)
	if err != nil || principal.ID != registryOwnerCode {
		t.Fatalf("a revoked agent login changed the stored principal: %v", err)
	}
	ownerAfter, ok := registryIdentity(t, setup.st, registryOwnerCode)
	if !ok || ownerAfter.FirstSeen != ownerBefore.FirstSeen || ownerAfter.LastSeen != ownerBefore.LastSeen ||
		len(ownerAfter.Sources) != len(ownerBefore.Sources) ||
		ownerAfter.Sources[0] != ownerBefore.Sources[0] {
		t.Fatal("a revoked agent login committed an identity observation")
	}
	if got := stateOf(testSvc(t, c)); got != StateNotConnected {
		t.Fatalf("a revoked agent login left the service in state %q, want %q", got, StateNotConnected)
	}
	expectAgentAuditClosed(t, setup.st, "denied")
}

// TestAgentAuditCloseRetryKeepsOriginalOutcome checks that a failed completion
// audit write leaves the audit open with its original outcome preserved, so a
// later retry closes it with that outcome rather than overwriting it.
func TestAgentAuditCloseRetryKeepsOriginalOutcome(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, false)
	c := newTestCore(t, setup.st, p, newTestService(p))
	id, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginSmartIDQR))
	if err != nil || id == "" {
		t.Fatalf("agent BeginLogin returned an error or empty id: %v", err)
	}
	s := testSvc(t, c)
	s.mu.Lock()
	a := s.login
	s.mu.Unlock()
	if a == nil || a.auditID <= 0 || a.auditClosed {
		t.Fatal("the agent attempt did not open a completion audit row")
	}
	if err := setup.st.Close(); err != nil {
		t.Fatalf("closing the store returned an error: %v", err)
	}
	c.closeLoginAuditLocked(a, "ok", registryOwnerCode)
	if a.auditClosed {
		t.Fatal("a failed audit closure marked the audit closed")
	}
	if a.auditOutcome != "ok" {
		t.Fatalf("the failed audit closure did not keep its original outcome (got %q)", a.auditOutcome)
	}
	c.closeLoginAuditLocked(a, "cancelled", "")
	if a.auditClosed {
		t.Fatal("a second failed audit closure marked the audit closed")
	}
	if a.auditOutcome != "ok" {
		t.Fatalf("a retry overwrote the original audit outcome (got %q)", a.auditOutcome)
	}
}

// TestAgentShutdownRetriesCancelledAudit closes an agent attempt through
// Core.Close with one transient AuditFinish failure and checks that the
// deferred cancellation retries with the original outcome before the worker
// exits, leaving the completion audit row closed as cancelled.
func TestAgentShutdownRetriesCancelledAudit(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, false)
	c := newTestCore(t, setup.st, p, newTestService(p))
	p.ResetRequests()
	id, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginSmartIDQR))
	if err != nil || id == "" {
		t.Fatalf("agent BeginLogin returned an error or empty id: %v", err)
	}
	s := testSvc(t, c)
	var calls atomic.Int32
	s.mu.Lock()
	a := s.login
	if a == nil || a.auditID <= 0 {
		s.mu.Unlock()
		t.Fatal("the agent attempt did not open a completion audit row")
	}
	finish := setup.st.AuditFinish
	a.auditFinish = func(auditID int64, outcome, verified string, at int64) error {
		if calls.Add(1) == 1 {
			return errors.New("injected transient audit failure")
		}
		return finish(auditID, outcome, verified, at)
	}
	s.mu.Unlock()

	c.Close()
	if got := calls.Load(); got != 2 {
		t.Fatalf("the shutdown cancellation attempted the audit closure %d time(s), want 2", got)
	}
	row := expectAgentAuditClosed(t, setup.st, "cancelled")
	if row.Outcome != "cancelled" || row.FinishedAt == 0 {
		t.Fatal("the retried completion audit row was not closed as cancelled")
	}
}

// TestAgentDisableRetriesCancelledAudit checks that disabling a service while
// an agent attempt is active closes the completion audit as cancelled even
// when its first AuditFinish attempt fails transiently.
func TestAgentDisableRetriesCancelledAudit(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, false)
	c := newTestCore(t, setup.st, p, newTestService(p))
	p.ResetRequests()
	id, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginSmartIDQR))
	if err != nil || id == "" {
		t.Fatalf("agent BeginLogin returned an error or empty id: %v", err)
	}
	s := testSvc(t, c)
	var calls atomic.Int32
	s.mu.Lock()
	a := s.login
	if a == nil || a.auditID <= 0 {
		s.mu.Unlock()
		t.Fatal("the agent attempt did not open a completion audit row")
	}
	finish := setup.st.AuditFinish
	a.auditFinish = func(auditID int64, outcome, verified string, at int64) error {
		if calls.Add(1) == 1 {
			return errors.New("injected transient audit failure")
		}
		return finish(auditID, outcome, verified, at)
	}
	s.mu.Unlock()

	if err := c.Disable(runService, "admin"); err != nil {
		t.Fatalf("Disable returned an error: %v", err)
	}
	eventually(t, "the disable cancellation did not retry the audit closure", func() bool {
		return calls.Load() >= 2
	})
	row := expectAgentAuditClosed(t, setup.st, "cancelled")
	if row.Outcome != "cancelled" || row.FinishedAt == 0 {
		t.Fatal("the retried disable completion audit row was not closed as cancelled")
	}
}

// TestAgentPanicAuditOutcomeFailed checks that a plugin panic in an agent
// login records the failed outcome, not cancelled: panic recovery runs before
// the deferred audit cleanup and retries.
func TestAgentPanicAuditOutcomeFailed(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, false)
	def := panicLoginService{newTestService(p)}
	c := newTestCore(t, setup.st, p, def)
	p.ResetRequests()
	id, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginSmartIDQR))
	if err != nil || id == "" {
		t.Fatalf("agent BeginLogin returned an error or empty id: %v", err)
	}
	eventually(t, "the panicking agent login did not fail", func() bool {
		return loginIsOver(loginOf(c).State)
	})
	view := loginOf(c)
	if view.State != loginStateFailed || view.Error != "could not reach the login page" {
		t.Fatalf("a panicking agent login ended in state %q with error %q, want the fixed unreachable failure",
			view.State, view.Error)
	}
	row := expectAgentAuditClosed(t, setup.st, "failed")
	if row.Outcome != "failed" || row.FinishedAt == 0 {
		t.Fatal("the panicking agent login did not record the failed audit outcome")
	}
}

// TestAutoWrongPrincipal checks that automatic card publication refuses any
// authenticated principal other than the enrolled card owner, that a registry
// entry alone never enables card use, and that the transactional save guard
// repeats the same checks.
func TestAutoWrongPrincipal(t *testing.T) {
	newEligibleCard := func(t *testing.T) (*Core, *fakeportal.Portal, *store.Store, *testCardSigner) {
		t.Helper()
		p, signer := cardPortal(t)
		p.AddPerson(registryChildCode, registryChildName)
		c, st := newCardCore(t, p, func(o *Options) {
			o.Card = signer
			o.CardServices = []string{runService}
		})
		enableCardService(t, c)
		now := p.Clock.Now().Unix()
		err := st.SaveLogin(store.Principal{ID: registryChildCode, Name: registryChildName}, store.Session{
			Service:     "other",
			UserAgent:   DefaultUserAgent,
			Cookies:     []store.Cookie{},
			ExpiresAt:   now + 3600,
			RefreshedAt: now,
			CreatedAt:   now,
			LoginPerson: true,
		})
		if err != nil {
			t.Fatalf("seeding the second known identity returned an error: %v", err)
		}
		enrollCardOwner(t, c, p, st)
		expireForTest(t, c, testSvc(t, c), expiryCauseConfirmed)
		expectCardState(t, "after the confirmed expiry", cardStateOf(t, st, runService),
			registryOwnerCode, "eligible", "")
		return c, p, st, signer
	}

	t.Run("different known principal is not published", func(t *testing.T) {
		c, p, st, signer := newEligibleCard(t)
		// The fake card now authenticates the other known person.
		p.SetCard(registryChildCode, signer.cert)
		p.ResetRequests()
		id, err := c.BeginLogin(runService, LoginOptions{Source: AutomaticCard})
		if err != nil || id == "" {
			t.Fatalf("an eligible automatic card login was not admitted: err=%v empty=%v", err, id == "")
		}
		fakeportal.Eventually(t, func() bool { return loginIsOver(loginOf(c).State) })
		view := loginOf(c)
		if view.State != loginStateFailed || view.Error != loginMsgDifferentPerson {
			t.Fatalf("another principal ended in state %q with error %q, want %q and %q",
				view.State, view.Error, loginStateFailed, loginMsgDifferentPerson)
		}
		if _, ok := storedRow(t, st); ok {
			t.Fatal("a different principal stored a session")
		}
		principal, err := st.LoadPrincipal(runService)
		if err != nil {
			t.Fatalf("LoadPrincipal returned an error: %v", err)
		}
		if principal.ID != registryOwnerCode {
			t.Fatal("a rejected automatic login changed the stored principal")
		}
		expectCardState(t, "after the rejected principal", cardStateOf(t, st, runService),
			registryOwnerCode, "suspended", "owner_changed")
		ids, err := st.KnownIdentities()
		if err != nil {
			t.Fatalf("KnownIdentities returned an error: %v", err)
		}
		if len(ids) != 2 {
			t.Fatalf("a rejected automatic login left %d known identities, want 2", len(ids))
		}
	})

	t.Run("registry entry alone does not enable card use", func(t *testing.T) {
		c, p, st, signer := newEligibleCard(t)
		if err := st.SetCardState(runService, store.CardState{
			Owner: registryChildCode, State: "eligible",
		}); err != nil {
			t.Fatalf("SetCardState returned an error: %v", err)
		}
		p.ResetRequests()
		before := signer.count()
		id, err := c.BeginLogin(runService, LoginOptions{Source: AutomaticCard})
		if err == nil || id != "" {
			t.Fatal("automatic card login was admitted for a registry person who is not the enrolled principal")
		}
		if signer.count() != before {
			t.Fatalf("a refused admission called the signer %d time(s), want none", signer.count()-before)
		}
		if n := len(p.Requests()); n != 0 {
			t.Fatalf("a refused admission sent %d requests, want none", n)
		}
		expectCardState(t, "after the refused admission", cardStateOf(t, st, runService),
			registryChildCode, "eligible", "")
	})

	t.Run("transactional save guard refuses wrong principal and eligibility", func(t *testing.T) {
		_, p, st, _ := newEligibleCard(t)
		personID, err := st.LoginPerson(runService, registryOwnerCode)
		if err != nil || personID <= 0 {
			t.Fatalf("LoginPerson returned %d (err %v), want a positive reference", personID, err)
		}
		now := p.Clock.Now().Unix()
		sess := store.Session{
			Service:          runService,
			UserAgent:        DefaultUserAgent,
			Cookies:          []store.Cookie{},
			ExpiresAt:        now + 600,
			RefreshedAt:      now,
			CreatedAt:        now,
			LoginPerson:      true,
			ExpectedPersonID: personID,
		}
		if err := st.SaveCardLogin(store.Principal{ID: registryChildCode, Name: registryChildName}, sess, true); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("SaveCardLogin accepted another principal: %v", err)
		}
		if _, ok := storedRow(t, st); ok {
			t.Fatal("a refused automatic save stored a session")
		}
		expectCardState(t, "after the refused principal", cardStateOf(t, st, runService),
			registryOwnerCode, "eligible", "")
		badExpected := sess
		badExpected.ExpectedPersonID = personID + 1
		if err := st.SaveCardLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, badExpected, true); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("SaveCardLogin accepted a wrong expected person: %v", err)
		}
		expectCardState(t, "after the wrong expected person", cardStateOf(t, st, runService),
			registryOwnerCode, "eligible", "")
		if err := st.SaveCardLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, sess, true); err != nil {
			t.Fatalf("SaveCardLogin refused the eligible owner: %v", err)
		}
		expectCardState(t, "after the guarded save", cardStateOf(t, st, runService),
			registryOwnerCode, "enrolled", "")
		if _, ok := storedRow(t, st); !ok {
			t.Fatal("SaveCardLogin stored no session")
		}
	})

	t.Run("changed owner login preserves the previous owner", func(t *testing.T) {
		c, p, st, _ := newEligibleCard(t)
		completeLogin(t, c, p, registryChildCode)
		expectCardState(t, "after an owner login as another principal",
			cardStateOf(t, st, runService), registryOwnerCode, "suspended", "owner_changed")
	})

	t.Run("suspension is persisted before the failed attempt is exposed", func(t *testing.T) {
		c, p, st, _ := newEligibleCard(t)
		personID, err := st.LoginPerson(runService, registryOwnerCode)
		if err != nil || personID <= 0 {
			t.Fatalf("LoginPerson returned %d (err %v), want a positive reference", personID, err)
		}
		s := testSvc(t, c)
		deadline := p.Clock.Now().Add(LoginTimeout)
		attempt := startAttempt(t, s, "auto-audit-hook", deadline)
		attempt.pin = &loginPin{personID: personID, principalID: registryOwnerCode}
		attempt.view.Source = AutomaticCard
		attempt.view.PinnedPersonID = personID
		attempt.offer = authn.Offer{
			Binding: "govsso", Provider: "govsso",
			Method: authn.MethodIDCard, Input: authn.InputNone,
			Surface: authn.SurfaceNone, LocalCard: true,
		}
		attempt.auditID = 1
		hookRan := false
		attempt.auditFinish = func(int64, string, string, int64) error {
			hookRan = true
			return st.SetCardState(runService, store.CardState{
				Owner: registryOwnerCode, State: "enrolled", Stop: "",
			})
		}
		session := p.NewSession(registryChildCode)
		if published, _ := c.completePortalAttempt(context.Background(), s, attempt,
			portalJar(t, p, session), deadline); published {
			t.Fatal("a different principal published a session")
		}
		if !hookRan {
			t.Fatal("the failed attempt did not reach its audit hook")
		}
		if attempt.view.State != loginStateFailed || attempt.view.Error != loginMsgDifferentPerson {
			t.Fatalf("the failed attempt ended in state %q with error %q, want %q and %q",
				attempt.view.State, attempt.view.Error, loginStateFailed, loginMsgDifferentPerson)
		}
		expectCardState(t, "after the later owner decision", cardStateOf(t, st, runService),
			registryOwnerCode, "enrolled", "")
	})
}

// stepFailService is the test service whose CompleteLogin fails with a fixed
// step-tagged error, proving the completion view keeps the allowed step name.
type stepFailService struct {
	*testService
	err error
}

func (s stepFailService) CompleteLogin(context.Context, Client) (Actor, time.Time, error) {
	return Actor{}, time.Time{}, s.err
}

// TestCompleteLoginStepMessage checks that a context error from the plugin
// appears in the owner-visible failure with its allowlisted step name and no
// portal value.
func TestCompleteLoginStepMessage(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	st := testStore(t)
	def := stepFailService{
		testService: newTestService(p),
		err:         stepTestError{step: "context", err: Errf(CodeUpstream, "unreadable answer")},
	}
	c := newTestCore(t, st, p, def)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	p.LoginAs(testPrincipalID)
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })
	view := loginOf(c)
	if view.State != loginStateFailed {
		t.Fatalf("failed completion ended in state %q, want failed", view.State)
	}
	if view.Error != loginMsgNotCompleted+" (context)" {
		t.Fatalf("completion view error = %q, want fixed context step message", view.Error)
	}
	if _, ok := storedRow(t, st); ok {
		t.Fatal("failed completion stored a session")
	}
}

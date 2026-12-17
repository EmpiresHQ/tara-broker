package tara

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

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
	release := holdAccept(t, p)
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginOf(c).State == loginStateVerifying })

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
	release := holdAccept(t, p)
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginOf(c).State == loginStateVerifying })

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
		result <- c.completePortal(ctx, s, attempt, portalJar(t, p, lateSession), deadline)
	}()
	select {
	case <-svc.reached:
	case <-time.After(2 * time.Second):
		t.Fatal("completePortal did not reach the save step after the proof")
	}
	cancel()
	close(svc.gate)
	select {
	case published := <-result:
		if published {
			t.Fatal("completePortal published a session cancelled between proof and save")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("completePortal did not return after the attempt was cancelled")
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
	if c.completePortal(context.Background(), s, stale, portalJar(t, p, lateSession), deadline) {
		t.Fatal("completePortal published a session for an attempt of another generation")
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
	if !c.completePortal(context.Background(), s, live, portalJar(t, p, lateSession), deadline) {
		t.Fatal("completePortal did not publish a live attempt")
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
	if !c.completePortal(context.Background(), s, attempt, portalJar(t, p, session), deadline) {
		t.Fatal("completePortal did not publish a live attempt")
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
	if c2.completePortal(ctx, s2, attempt2, portalJar(t, p, session), deadline2) {
		t.Fatal("completePortal published a proof that arrived after its scope expired")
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
				t.Fatal("completePortal swallowed the plugin panic")
			}
		}()
		c3.completePortal(context.Background(), s3, attempt3, portalJar(t, p, session), deadline3)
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

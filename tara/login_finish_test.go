package tara

import (
	"context"
	"errors"
	"net/http"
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

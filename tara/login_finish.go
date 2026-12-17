package tara

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
)

// finishLogin completes the login TARA reported COMPLETED: it accepts the login
// on TARA's side, walks the chain back to the service and hands the attempt to
// the shared completion. Every request goes through l.do, so the allowed hosts
// and the attempt's deadline bind the accept step as well.
func (l *loginRun) finishLogin(ctx context.Context, csrf string) {
	if ctx == nil || csrf == "" {
		l.fail(loginMsgNotUnderstood)
		return
	}

	final, ans, ok := l.accept(ctx, csrf)
	if !ok {
		return
	}
	if !l.onServiceOrigin(final, ans) {
		l.fail(loginMsgNotCompleted)
		return
	}
	l.c.completePortal(ctx, l.s, l.a, l.jar, l.deadline)
}

// accept posts the CSRF token to TARA's accept endpoint and follows the chain
// it starts back to the service. TARA may answer with a page that renders a
// fresh token; that one is posted once more, and only then is the chain
// followed.
func (l *loginRun) accept(ctx context.Context, csrf string) (*url.URL, *loginAnswer, bool) {
	target := l.taraBase() + "/auth/accept"
	ans, ok := l.postAccept(ctx, target, csrf)
	if !ok {
		return nil, nil, false
	}
	if ans.status >= http.StatusBadRequest {
		l.fail(loginMsgNotCompleted)
		return nil, nil, false
	}
	if fresh := freshCSRF(ans, csrf); fresh != "" {
		ans, ok = l.postAccept(ctx, target, fresh)
		if !ok {
			return nil, nil, false
		}
		if ans.status >= http.StatusBadRequest {
			l.fail(loginMsgNotCompleted)
			return nil, nil, false
		}
	}
	return l.followFrom(ctx, target, ans)
}

// postAccept sends one accept request, with the headers TARA's AJAX endpoints
// require.
func (l *loginRun) postAccept(ctx context.Context, target, csrf string) (*loginAnswer, bool) {
	form := url.Values{"_csrf": {csrf}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		l.fail(loginMsgNotUnderstood)
		return nil, false
	}
	ajaxHeaders(req, l.taraBase(), l.taraBase()+"/auth/init")
	return l.send(req)
}

// freshCSRF returns the token a successful accept answer renders, when it is not
// the one that was sent: TARA answers a stale token with a fresh page instead of
// a redirect.
func freshCSRF(ans *loginAnswer, sent string) string {
	if ans == nil || ans.status < 200 || ans.status >= 300 {
		return ""
	}
	fresh := extractCSRF(ans.body)
	if fresh == "" || fresh == sent {
		return ""
	}
	return fresh
}

// followFrom continues the login chain at the Location of ans, or ends it where
// ans stands when it is not a redirect.
func (l *loginRun) followFrom(ctx context.Context, from string, ans *loginAnswer) (*url.URL, *loginAnswer, bool) {
	at, err := url.Parse(from)
	if err != nil || at.Scheme == "" || at.Host == "" {
		l.fail(loginMsgUnreachable)
		return nil, nil, false
	}
	if ans == nil {
		l.fail(loginMsgUnreachable)
		return nil, nil, false
	}
	if ans.status < 300 || ans.status >= 400 {
		return at, ans, true
	}
	location := ans.header.Get("Location")
	if location == "" {
		l.fail(loginMsgUnreachable)
		return nil, nil, false
	}
	next, err := at.Parse(location)
	if err != nil {
		l.fail(loginMsgUnreachable)
		return nil, nil, false
	}
	return l.follow(ctx, next.String())
}

// onServiceOrigin reports whether the chain ended on the service's own host with
// an answer that is not a failure.
func (l *loginRun) onServiceOrigin(at *url.URL, ans *loginAnswer) bool {
	if at == nil || ans == nil || at.Hostname() == "" {
		return false
	}
	if !strings.EqualFold(at.Hostname(), hostOf(l.s.def.Origin())) {
		return false
	}
	return ans.status < http.StatusBadRequest
}

// completePortal proves the session the attempt's jar holds on the portal
// itself and publishes it once inside loginUpdate. It is the one publication
// path of both the old driver and the attempt runtime: a replaced, cancelled
// or disabled attempt, a stale generation and a shutdown store nothing. It
// reports whether the session was published; on success discovery is armed and
// the worker signalled, and on failure the attempt's view carries the fixed
// error.
func (c *Core) completePortal(ctx context.Context, s *svc, a *loginAttempt, jar *Jar, deadline time.Time) bool {
	if c == nil || s == nil || a == nil || jar == nil || ctx == nil {
		return false
	}

	// Only the service's own cookies belong to the session it will carry: the
	// ones TARA and GovSSO handed out during the chain stay with the login.
	jar.KeepOnly(hostOf(s.def.Origin()))
	sess := newSession(0, DefaultUserAgent, jar.Snapshot(), c.opts.Transport,
		c.clock.Now, c.opts.AllowInsecureHTTP)

	// The chain may have ended after the deadline: a late landing answer is not
	// a reason to send the plugin's proof requests any more.
	if ctx.Err() != nil || !c.clock.Now().Before(deadline) {
		c.loginFail(s, a, loginMsgNotCompleted)
		return false
	}

	// The plugin proves the session is authenticated here, so the proof cannot
	// take longer than one portal request, nor outlive the attempt. The client
	// is scoped to the proof: its operation context is the proof context and it
	// is closed on every exit of the callback, so a plugin that keeps it cannot
	// send anything once CompleteLogin has returned.
	closed := &atomic.Bool{}
	cctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	// The proof scope must end on every exit of the callback, including a
	// plugin panic; the explicit cancel below covers the normal path after
	// the expiry has been observed.
	defer cancel()
	proved := &client{sess: sess, def: s.def, closed: closed, opCtx: cctx}
	principal, exp, err := func() (Actor, time.Time, error) {
		defer closed.Store(true)
		return s.def.CompleteLogin(cctx, proved)
	}()
	report, hasReport, reportConflict := proved.takeSelf()
	// The proof scope ends with the callback; a proof that came back after the
	// scope expired is late and not ours to believe.
	expired := cctx.Err() != nil
	cancel()
	if err != nil || expired || principal.ID == "" {
		c.loginFail(s, a, loginMsgNotCompleted)
		return false
	}
	if reportConflict {
		c.loginFail(s, a, loginMsgNotCompleted)
		return false
	}
	now := c.clock.Now()
	// Between the proof and the save the attempt may have been cancelled or the
	// deadline may have passed: a late reply is not ours to publish.
	if ctx.Err() != nil || !now.Before(deadline) || !exp.After(now.Add(RefreshReserve)) {
		// A session that is already inside the reserve, or one that arrived too
		// late, is not one the core can work with.
		c.loginFail(s, a, loginMsgNotCompleted)
		return false
	}
	// A staged self report must agree with the proof before the unpublished
	// candidate carries it: a contradiction rejects the login.
	if hasReport {
		if verr := validateSelfReport(s.def.Name(), principal, report); verr != nil {
			c.loginFail(s, a, loginMsgNotCompleted)
			return false
		}
		if report.actor.Name != "" && (principal.Name == "" || report.actor.Name < principal.Name) {
			principal.Name = report.actor.Name
		}
	}
	// The shared pre-publication comparison: a guarded attempt must still
	// resolve to the person and exact principal pinned before it started.
	if perr := c.checkAttemptPin(s.def.Name(), a.view.Source, a.pin, principal); perr != nil {
		if errors.Is(perr, errLoginDifferentPerson) {
			c.loginFail(s, a, loginMsgDifferentPerson)
		} else {
			c.loginFail(s, a, loginMsgNotCompleted)
		}
		return false
	}
	sess.setExpiry(exp, now)
	sess.refreshedAt = now

	published := c.publishLogin(ctx, s, a, sess, principal, exp, now, deadline, report, hasReport)
	if published {
		s.signal()
	}
	return published
}

// publishLogin writes the completed session and makes the service connected.
// The whole of it runs inside loginUpdate, so a replaced or cancelled attempt,
// a disabled service and a daemon that is shutting down store nothing; and the
// store write happens before the memory changes, so a failure leaves the
// service where it was. It reports whether a session was published.
func (c *Core) publishLogin(ctx context.Context, s *svc, a *loginAttempt, sess *session, principal Actor, exp, now, deadline time.Time, report selfReport, hasReport bool) bool {
	// The plugin's own string is read before the mutex is taken: a plugin
	// method is never called under it, and the call itself may take long enough
	// for the attempt to expire.
	name := s.def.Name()
	published := false
	c.loginUpdate(s, a, func() {
		// The scope is checked once more here: a reply that arrived after the
		// attempt was cancelled between proof and save cannot publish.
		if ctx.Err() != nil {
			a.view.State = loginStateFailed
			a.view.Error = loginMsgNotCompleted
			s.state = StateNotConnected
			return
		}
		// The clock is read once more here: the checks before took time, and a
		// session past the deadline or inside the refresh reserve is not one the
		// core can work with.
		fresh := c.clock.Now()
		if !fresh.Before(deadline) || !exp.After(fresh.Add(RefreshReserve)) {
			a.view.State = loginStateFailed
			a.view.Error = loginMsgNotCompleted
			s.state = StateNotConnected
			return
		}
		if a.push != nil && (a.push.push.stored || validPushCode(a.push.push.idCode)) {
			if !loginCodeMatches(name, principal.ID, a.push.push.idCode) {
				a.view.State = loginStateFailed
				a.view.Error = loginMsgDifferentPerson
				s.state = StateNotConnected
				return
			}
		}
		if perr := c.checkAttemptPin(name, a.view.Source, a.pin, principal); perr != nil {
			a.view.State = loginStateFailed
			if errors.Is(perr, errLoginDifferentPerson) {
				a.view.Error = loginMsgDifferentPerson
			} else {
				a.view.Error = loginMsgNotCompleted
			}
			s.state = StateNotConnected
			return
		}
		phoneHint := ""
		if hasReport {
			phoneHint = report.phoneHint
		}
		expectedPersonID := int64(0)
		if a.pin != nil {
			expectedPersonID = a.pin.personID
		}
		row := store.Session{
			Service:        name,
			UserAgent:      sess.userAgent,
			Cookies:        sess.jar.Snapshot(),
			ExpiresAt:      sess.expiresAt.Unix(),
			RefreshedAt:    now.Unix(),
			CreatedAt:      now.Unix(),
			UnsettledSince: 0,
			// CompleteLogin proved this principal: carry the typed person
			// observation and the optional self phone suggestion into the
			// same publication transaction. Only a person is a registry
			// observation, never a company.
			LoginPerson:      principal.Kind == "person",
			ExpectedPersonID: expectedPersonID,
			PhoneHint:        phoneHint,
		}
		principalRow := store.Principal{ID: principal.ID, Name: principal.Name}
		var saveErr error
		if a.push != nil && a.push.push.stored {
			saveErr = c.opts.Store.SaveOwnerLogin(principalRow, row, a.push.push.revision)
		} else {
			saveErr = c.opts.Store.SaveLogin(principalRow, row)
		}
		if saveErr != nil {
			a.view.State = loginStateFailed
			if a.pin != nil && errors.Is(saveErr, store.ErrNotFound) {
				a.view.Error = loginMsgDifferentPerson
			} else {
				a.view.Error = loginMsgNotSaved
			}
			s.state = StateNotConnected
			return
		}

		s.gen++
		sess.gen = s.gen
		s.sess = sess
		sess.jar.ClearDirty()
		s.principal = &principal
		s.state = StateConnected
		s.reason = ""
		s.lastErr = ""
		s.needDiscover = true
		s.clearWorkLocked()
		a.view.State = loginStateDone
		published = true
	})
	return published
}

// The fixed failures of the shared same-person guard. No failure carries a
// personal code, a name, a token or a cookie.
var (
	errLoginDifferentPerson = errors.New(loginMsgDifferentPerson)
	errLoginPinInvalid      = errors.New("login pin is invalid")
)

// guardedLoginSource reports whether an attempt source must carry a pin
// captured from a prior enrollment before it may publish.
func guardedLoginSource(source LoginSource) bool {
	switch source {
	case Agent, AutomaticCard:
		return true
	default:
		return false
	}
}

// checkAttemptPin applies the same-person guard to one attempt: agent and
// automatic attempts require a valid pin even before the comparison, while an
// owner enrollment may carry no pin.
func (c *Core) checkAttemptPin(service string, source LoginSource, pin *loginPin, principal Actor) error {
	if guardedLoginSource(source) {
		if pin == nil || pin.personID <= 0 || pin.principalID == "" {
			return errLoginDifferentPerson
		}
	}
	return c.checkLoginPin(service, pin, principal)
}

// pinLoginPerson captures the enrolled person reference and exact service
// principal of a guarded login before the attempt starts. Only the service's
// current authenticated principal with principal evidence from that service
// resolves; a represented actor or an enrollment seen only elsewhere does not.
func (c *Core) pinLoginPerson(service, principalID string) (*loginPin, error) {
	if c == nil || c.opts.Store == nil {
		return nil, errLoginPinInvalid
	}
	if service == "" || principalID == "" {
		return nil, errLoginPinInvalid
	}
	personID, err := c.opts.Store.LoginPerson(service, principalID)
	if err != nil {
		return nil, err
	}
	if personID <= 0 {
		return nil, errLoginPinInvalid
	}
	return &loginPin{personID: personID, principalID: principalID}, nil
}

// checkLoginPin compares a completed or current login identity with the pin
// captured before a guarded attempt. It uses fresh store evidence through
// LoginPerson, so a namesake, a represented actor or an identity first observed
// in the guarded attempt itself never satisfies the check.
func (c *Core) checkLoginPin(service string, pin *loginPin, principal Actor) error {
	if pin == nil {
		return nil
	}
	if c == nil || c.opts.Store == nil || service == "" || pin.personID <= 0 || pin.principalID == "" {
		return errLoginPinInvalid
	}
	if principal.Kind != "person" || principal.ID != pin.principalID {
		return errLoginDifferentPerson
	}
	personID, err := c.opts.Store.LoginPerson(service, principal.ID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errLoginDifferentPerson
		}
		return err
	}
	if personID != pin.personID {
		return errLoginDifferentPerson
	}
	return nil
}

// loginCodeMatches reports whether the authenticated principal code is the
// selected stored-push code. The eesti portal principal carries its documented
// EE prefix until the shared eleven-digit code is compared.
func loginCodeMatches(service, principalID, selected string) bool {
	if !validPushCode(selected) {
		return false
	}
	code := principalID
	if service == "eesti" && strings.HasPrefix(code, "EE") {
		code = strings.TrimPrefix(code, "EE")
	}
	return code == selected
}

package tara

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
)

// completePortalAttempt proves the session the attempt's jar holds on the
// portal itself and publishes it once inside loginUpdate. It reports whether
// the session was published and returns the loggable detail of a failure: the
// proof client's last request path and status when the proof failed, or a
// timeout detail when no HTTP answer was awaited. It is the one publication
// path of both the old driver and the attempt runtime: a replaced,
// cancelled or disabled attempt, a stale generation and a shutdown store
// nothing. On success discovery is armed and the worker signalled, and on
// failure the attempt's view carries the fixed error.
func (c *Core) completePortalAttempt(ctx context.Context, s *svc, a *loginAttempt, jar *Jar, deadline time.Time) (bool, loginLogDetail) {
	origin := ""
	if s != nil && s.def != nil {
		if canonical, _, ok := normalizeOrigin(s.def.Origin()); ok {
			origin = canonical
		}
	}
	return c.completePortalAttemptWithLanding(ctx, s, a, jar, deadline, origin, "", nil)
}

// completePortalAttemptWithLanding is completePortalAttempt with the trusted
// portal origin and landing secret captured once by the attempt runtime. The
// value never leaves the core: a declared but missing or unusable value fails
// the login with a fixed message, and a valid value is put into the session
// before CompleteLogin sends it.
func (c *Core) completePortalAttemptWithLanding(ctx context.Context, s *svc, a *loginAttempt, jar *Jar, deadline time.Time, capturedOrigin, landing string, seenValues []string) (bool, loginLogDetail) {
	if c == nil || s == nil || a == nil || jar == nil || ctx == nil {
		return false, loginLogDetail{}
	}
	if _, _, ierr := identityStrategy(s.def); ierr != nil {
		c.loginFail(s, a, loginMsgNotCompleted)
		return false, loginLogDetail{}
	}

	origin, _, originOK := normalizeOrigin(capturedOrigin)
	if !originOK {
		c.loginFail(s, a, loginMsgNotCompleted)
		return false, loginLogDetail{}
	}
	currentOrigin, _, currentOK := normalizeOrigin(s.def.Origin())
	if !currentOK || currentOrigin != origin {
		c.loginFail(s, a, loginMsgNotCompleted)
		return false, loginLogDetail{class: "landing"}
	}
	// Only the service's own declared cookies, issued by the portal's exact
	// origin, belong to the session it will carry: cookies TARA, GovSSO or a
	// sibling handed out during the chain stay with the attempt.
	legacyCookies := legacyCookiePolicy(s.policy, s.def)
	promoted, ok := promoteCookies(origin, s.policy, jar.Snapshot(), c.clock.Now(), legacyCookies)
	if !ok {
		c.loginFail(s, a, loginMsgNotCompleted)
		return false, loginLogDetail{}
	}
	sess := newScopedSessionWithLegacy(0, DefaultUserAgent, promoted, origin, s.policy, legacyCookies,
		c.opts.Transport, c.clock.Now, c.opts.AllowInsecureHTTP)
	sess.logger = c.opts.Logger

	// The chain may have ended after the deadline: a late landing answer is not
	// a reason to send the plugin's proof requests any more.
	if ctx.Err() != nil || !c.clock.Now().Before(deadline) {
		c.loginFail(s, a, loginMsgNotCompleted)
		return false, loginTimeoutDetail()
	}
	rule := landingRuleOf(s.policy)
	if rule.Query != "" {
		if !validLandingValue(landing) {
			c.loginFail(s, a, loginMsgLandingMissing)
			return false, loginLogDetail{class: "landing"}
		}
		sess.landingValue = landing
		seen := make([]string, 0, len(seenValues)+1)
		seenSet := make(map[string]bool, len(seenValues)+1)
		addSeen := func(v string) {
			if v != "" && !seenSet[v] {
				seenSet[v] = true
				seen = append(seen, v)
			}
		}
		for _, v := range seenValues {
			addSeen(v)
		}
		addSeen(landing)
		sess.filterValues = seen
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
	// A self-only portal with an explicit current-person check must prove the
	// same canonical owner before its session may be published.
	if err == nil && cctx.Err() == nil && principal.ID != "" {
		if _, _, verr := verifySelfActor(cctx, s.def, sess, principal); verr != nil {
			err = verr
		}
	}
	// The proof scope ends with the callback; a proof that came back after the
	// scope expired is late and not ours to believe.
	expired := cctx.Err() != nil
	cancel()
	if CodeOf(err) == CodeBlocked && !expired {
		c.loginFail(s, a, loginStepFailureMessage(err, loginMsgFirewallBlocked))
		return false, loginClientDetail(proved, err)
	}
	if err != nil || expired || principal.ID == "" {
		c.loginFail(s, a, loginStepFailureMessage(err, loginMsgNotCompleted))
		if expired {
			return false, loginClientTimeoutDetail(proved)
		}
		return false, loginClientDetail(proved, err)
	}
	if sess.jar.RequiredMissing() {
		c.loginFail(s, a, loginMsgNotCompleted)
		return false, loginClientDetail(proved, nil)
	}
	if reportConflict {
		msg := loginStepFailureMessage(preserveLoginStep(selfCheckStep(s.def), selfConflictError()), loginMsgNotCompleted)
		c.loginFail(s, a, msg)
		return false, loginClientDetail(proved, nil)
	}
	now := c.clock.Now()
	anchor := authenticationAnchor(a.view.Deadline, now)
	effective, expiryBasis, expErr := effectiveExpiry(s.policy, a.view.Binding, exp, anchor, now)
	// Between the proof and the save the attempt may have been cancelled or the
	// deadline may have passed: a late reply is not ours to publish.
	if ctx.Err() != nil || !now.Before(deadline) || expErr != nil || !effective.After(now.Add(RefreshReserve)) {
		// A session that is already inside the reserve, has no usable expiry, or
		// one that arrived too late, is not one the core can work with.
		c.loginFail(s, a, loginMsgNotCompleted)
		return false, loginClientTimeoutDetail(proved)
	}
	// A staged self report must agree with the proof before the unpublished
	// candidate carries it: a contradiction rejects the login.
	if hasReport {
		if verr := validateSelfReport(s.def.Name(), principal, report); verr != nil {
			msg := loginStepFailureMessage(preserveLoginStep(selfCheckStep(s.def), verr), loginMsgNotCompleted)
			c.loginFail(s, a, msg)
			return false, loginClientDetail(proved, verr)
		}
		if report.actor.Name != "" && (principal.Name == "" || report.actor.Name < principal.Name) {
			principal.Name = report.actor.Name
		}
	}
	// The shared pre-publication comparison: a guarded attempt must still
	// resolve to the person and exact principal pinned before it started.
	if perr := c.checkAttemptPin(s.def.Name(), a.view.Source, a.pin, principal); perr != nil {
		msg := loginMsgNotCompleted
		if errors.Is(perr, errLoginDifferentPerson) {
			msg = loginMsgDifferentPerson
			switch a.view.Source {
			case AutomaticCard:
				c.failAutomaticDifferentPerson(s, a, msg, principal.ID)
				return false, loginClientDetail(proved, perr)
			case AgentCard:
				c.failAgentCardDifferentPerson(s, a, msg)
				return false, loginClientDetail(proved, perr)
			}
		}
		c.loginFail(s, a, msg)
		return false, loginClientDetail(proved, perr)
	}
	sess.binding = a.view.Binding
	sess.authAt = anchor
	sess.applyExpiry(s.policy, effective, now, expiryBasis)
	sess.refreshedAt = now
	if currentOrigin, _, ok := normalizeOrigin(s.def.Origin()); !ok || currentOrigin != origin {
		c.loginFail(s, a, loginMsgNotCompleted)
		return false, loginLogDetail{class: "landing"}
	}

	published := c.publishLogin(ctx, s, a, sess, principal, effective, now, deadline, report, hasReport)
	if published {
		s.signal()
		return true, loginLogDetail{}
	}
	return false, loginClientDetail(proved, nil)
}

// failAutomaticDifferentPerson persists the incompatible-owner suspension
// inside the same guarded login update that exposes the failed automatic
// attempt. A stale attempt cannot reach the update, and no automatic admission
// can observe the failed attempt before the suspension is durable.
func (c *Core) failAutomaticDifferentPerson(s *svc, a *loginAttempt, msg, verifiedID string) {
	c.loginUpdate(s, a, func() {
		if err := c.suspendIncompatibleCard(s.def.Name(), verifiedID); err != nil {
			s.lastErr = CodeStorage
		}
		a.view.State = loginStateFailed
		a.view.Error = msg
		s.state = StateNotConnected
	})
}

// failAgentCardDifferentPerson stores the attempt-bound guarded stop of an
// assistant card attempt that verified a different authenticated person. A
// newer owner session for the original enrolled owner wins inside the guard.
func (c *Core) failAgentCardDifferentPerson(s *svc, a *loginAttempt, msg string) {
	c.loginUpdate(s, a, func() {
		if err := c.suspendAgentCardStop(s, a, cardStopOwnerChanged); err != nil {
			s.lastErr = CodeStorage
		}
		a.view.State = loginStateFailed
		a.view.Error = msg
		s.state = StateNotConnected
	})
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
				switch a.view.Source {
				case AutomaticCard:
					if serr := c.suspendIncompatibleCard(name, principal.ID); serr != nil {
						s.lastErr = CodeStorage
					}
				case AgentCard:
					if serr := c.suspendAgentCardStop(s, a, cardStopOwnerChanged); serr != nil {
						s.lastErr = CodeStorage
					}
				}
			} else {
				a.view.Error = loginMsgNotCompleted
			}
			s.state = StateNotConnected
			return
		}
		enabled, eerr := c.opts.Store.ServiceEnabled(name)
		if eerr != nil {
			a.view.State = loginStateFailed
			a.view.Error = loginMsgNotSaved
			s.state = StateNotConnected
			return
		}
		if !enabled {
			a.view.State = loginStateFailed
			a.view.Error = loginMsgNotCompleted
			s.state = StateNotConnected
			return
		}
		if a.offer.LocalCard && !c.cardCapable(name) {
			a.view.State = loginStateFailed
			a.view.Error = loginMsgNotCompleted
			s.state = StateNotConnected
			return
		}
		if a.view.Source == AutomaticCard || a.view.Source == AgentCard {
			if !a.offer.LocalCard || a.offer.Method != LoginIDCard ||
				a.offer.Input != authn.InputNone || a.offer.Surface != authn.SurfaceNone {
				a.view.State = loginStateFailed
				a.view.Error = loginMsgNotCompleted
				s.state = StateNotConnected
				return
			}
			var cerr error
			if a.view.Source == AutomaticCard {
				cerr = c.cardEligibilityError(name, a.pin)
			} else {
				cerr = c.cardToolEligibilityError(name, a)
			}
			if cerr != nil {
				a.view.State = loginStateFailed
				if errors.Is(cerr, errCardNotEligible) {
					a.view.Error = loginMsgNotCompleted
				} else {
					a.view.Error = loginMsgNotSaved
				}
				s.state = StateNotConnected
				return
			}
		}
		phoneHint := ""
		if hasReport {
			phoneHint = report.phoneHint
		}
		expectedPersonID := int64(0)
		if a.pin != nil {
			expectedPersonID = a.pin.personID
		}
		authAt := sess.authAt
		if authAt.IsZero() {
			authAt = authenticationAnchor(a.view.Deadline, fresh)
		}
		landingOrigin := ""
		if landingRuleOf(s.policy).Query != "" {
			landingOrigin = sess.portalOrigin
		}
		row := store.Session{
			Service:        name,
			UserAgent:      sess.userAgent,
			Cookies:        sess.jar.Snapshot(),
			ExpiresAt:      sess.expiresAt.Unix(),
			RefreshedAt:    now.Unix(),
			CreatedAt:      now.Unix(),
			Binding:        a.view.Binding,
			AuthAt:         authAt.Unix(),
			UnsettledSince: 0,
			LandingValue:   sess.landingValue,
			LandingOrigin:  landingOrigin,
			// CompleteLogin proved this principal: carry the typed person
			// observation and the optional self phone suggestion into the
			// same publication transaction. Only a person is a registry
			// observation, never a company.
			LoginPerson:      principal.Kind == "person",
			ExpectedPersonID: expectedPersonID,
			PhoneHint:        phoneHint,
			EnrollCard:       a.view.Source == Owner && principal.Kind == "person" && c.cardCapable(name),
		}
		principalRow := store.Principal{ID: principal.ID, Name: principal.Name}
		var saveErr error
		switch {
		case a.view.Source == Agent:
			saveErr = c.opts.Store.SaveAgentLogin(principalRow, row, a.starterID, a.pushRevision)
		case a.view.Source == AgentCard:
			saveErr = c.opts.Store.SaveAgentCardLogin(principalRow, row, a.starterID)
		case a.view.Source == AutomaticCard:
			saveErr = c.opts.Store.SaveCardLogin(principalRow, row, true)
		case a.push != nil && a.push.push.stored:
			saveErr = c.opts.Store.SaveOwnerLogin(principalRow, row, a.push.push.revision)
		default:
			saveErr = c.opts.Store.SaveLogin(principalRow, row)
		}
		if saveErr != nil {
			a.view.State = loginStateFailed
			switch {
			case errors.Is(saveErr, store.ErrNotFound) &&
				(a.view.Source == AutomaticCard || a.view.Source == AgentCard):
				a.view.Error = loginMsgNotCompleted
			case errors.Is(saveErr, store.ErrNotFound) && (a.view.Source == Agent || a.pin != nil):
				a.view.Error = loginMsgDifferentPerson
			default:
				a.view.Error = loginMsgNotSaved
			}
			s.state = StateNotConnected
			return
		}

		s.gen++
		sess.gen = s.gen
		sessGeneration := s.gen
		if sess.jar != nil {
			sess.jar.setRequiredLoss(func() {
				c.expire(s, sessGeneration, expiryCauseConfirmed)
			})
		}
		sess.binding = a.view.Binding
		sess.authAt = authAt
		s.sess = sess
		sess.jar.ClearDirty()
		s.principal = &principal
		s.state = StateConnected
		s.reason = ""
		s.lastErr = ""
		s.needDiscover = true
		s.clearWorkLocked()
		c.armCarePassLocked(s, fresh)
		a.view.State = loginStateDone
		if a.view.Source == Agent || a.view.Source == AgentCard {
			c.closeLoginAuditLocked(a, "ok", principal.ID)
		}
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
	case Agent, AutomaticCard, AgentCard:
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

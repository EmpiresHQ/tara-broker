package tara

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
)

// storedSession is what a restart found in the store for one enabled service:
// the session to hand to the portal's own session check, or the reason there is
// none.
type storedSession struct {
	row           *store.Session // the session to recover; nil when there is none
	reason        string         // "never", "expired" or "unreadable"; empty with a row
	drop          bool           // the stored row has to be deleted
	decryptFailed bool           // the row holds a secret that cannot be decrypted
	provenHardCap bool           // the stored deadline was a binding or portal hard cap now due
}

// readStoredSession reads what an earlier run left for one enabled service. A
// row that cannot be used is marked for deletion; a store that cannot answer the
// query is the error Start has to refuse, because nothing of such a database can
// be believed.
func readStoredSession(st *store.Store, name string, havePrincipal bool, policy *Policy, portalOrigin string, now time.Time) (storedSession, error) {
	row, err := st.LoadSession(name)
	switch {
	case errors.Is(err, store.ErrNotFound):
		// An ended session leaves its principal behind, so a service with a
		// principal and no session is one whose session expired.
		if havePrincipal {
			return storedSession{reason: "expired"}, nil
		}
		return storedSession{reason: "never"}, nil
	case errors.Is(err, store.ErrCorrupt):
		return storedSession{reason: "unreadable", drop: true}, nil
	case errors.Is(err, store.ErrSecretUnreadable):
		return storedSession{reason: "unreadable", decryptFailed: true}, nil
	case err != nil:
		return storedSession{}, err
	}
	switch {
	case !havePrincipal:
		// A session whose principal is gone cannot be acted as for anyone.
		return storedSession{reason: "unreadable", drop: true}, nil
	case row.ExpiresAt <= now.Unix():
		// The stored lifetime is over. The portal is not asked: its answer could
		// only be about a session the store has already given up on.
		return storedSession{
			reason: "expired", drop: true,
			provenHardCap: storedHardCapDue(name, row, policy, now),
		}, nil
	}
	binding, ok := resolveStoredBinding(name, row.Binding, policy)
	if !ok {
		// The stored session names an unknown or removed route, or a legacy
		// row cannot be assigned to one declared historic route.
		return storedSession{reason: "unreadable", drop: true}, nil
	}
	row.Binding = binding
	if exp, _, err := effectiveExpiry(policy, binding, time.Unix(row.ExpiresAt, 0),
		storedSessionAnchor(row), now); err != nil {
		return storedSession{reason: "unreadable", drop: true}, nil
	} else if !exp.After(now) {
		return storedSession{
			reason: "expired", drop: true,
			provenHardCap: storedHardCapDue(name, row, policy, now),
		}, nil
	}
	if policy != nil && len(cookieRulesOf(policy)) > 0 {
		accepted, ok := validateStoredShape(policy, row.Cookies, now, false)
		if !ok {
			return storedSession{reason: "unreadable", drop: true}, nil
		}
		row.Cookies = accepted
	}
	if row.LandingValue != "" && !validLandingValue(row.LandingValue) {
		return storedSession{reason: "unreadable", drop: true}, nil
	}
	if policy != nil && policy.Landing.Query != "" {
		storedOrigin, _, ok := normalizeOrigin(row.LandingOrigin)
		if row.LandingValue == "" || row.LandingOrigin == "" || !ok || portalOrigin == "" || storedOrigin != portalOrigin {
			return storedSession{reason: "unreadable", drop: true}, nil
		}
	}
	return storedSession{row: &row}, nil
}

// sessionFromStored rebuilds the session object of a stored row: its cookies,
// the times the store recorded, and the doubt an earlier run left about its
// identity.
func (c *Core) sessionFromStored(gen uint64, row store.Session, now time.Time, policy *Policy) (*session, error) {
	userAgent := row.UserAgent
	if userAgent == "" {
		userAgent = DefaultUserAgent
	}
	origin := ""
	s := c.svcs[row.Service]
	var def Service
	if s != nil && s.def != nil {
		def = s.def
		origin = def.Origin()
	}
	if row.LandingOrigin != "" && policy != nil && policy.Landing.Query != "" {
		if canonical, _, ok := normalizeOrigin(row.LandingOrigin); ok {
			origin = canonical
		}
	}
	legacy := legacyCookiePolicy(policy, def)
	accepted, ok := admitStoredCookiesAt(origin, policy, row.Cookies, now, legacy)
	if !ok {
		if row.Service != "" {
			_ = c.opts.Store.DeleteSession(row.Service)
		}
		dead := newScopedSessionWithLegacy(gen, userAgent, nil, origin, policy, false,
			c.opts.Transport, c.clock.Now, c.opts.AllowInsecureHTTP)
		dead.logger = c.opts.Logger
		if dead.jar != nil {
			dead.jar.invalidate()
		}
		dead.expiresAt = now.Add(-time.Second)
		return dead, nil
	}
	row.Cookies = accepted
	sess := newScopedSessionWithLegacy(gen, userAgent, accepted, origin, policy, legacy,
		c.opts.Transport, c.clock.Now, c.opts.AllowInsecureHTTP)
	sess.landingValue = row.LandingValue
	if sess.jar != nil && s != nil {
		sess.jar.setRequiredLoss(func() {
			c.expire(s, gen, expiryCauseConfirmed)
		})
	}
	sess.logger = c.opts.Logger
	sess.refreshedAt = time.Unix(row.RefreshedAt, 0)
	sess.binding = row.Binding
	sess.authAt = storedSessionAnchor(row)
	exp, basis, err := effectiveExpiry(policy, row.Binding, time.Unix(row.ExpiresAt, 0), sess.authAt, now)
	if err != nil {
		return nil, err
	}
	sess.applyExpiry(policy, exp, now, basis)
	if row.UnsettledSince != 0 {
		sess.unsettledSince = time.Unix(row.UnsettledSince, 0)
	}
	return sess, nil
}

// storedHardCapDue reports whether the stored authentication anchor plus an
// applicable policy or binding MaxAge cap has elapsed. It is the proof needed
// to treat a stored expiry as a proven hard-cap expiry even when the policy
// also supports estimated lifetimes.
func storedHardCapDue(service string, row store.Session, policy *Policy, now time.Time) bool {
	if policy == nil {
		return false
	}
	anchor := storedSessionAnchor(row)
	if anchor.IsZero() {
		return false
	}
	binding, ok := resolveStoredBinding(service, row.Binding, policy)
	if !ok {
		return false
	}
	var capAt time.Time
	consider := func(d time.Duration) {
		if d <= 0 {
			return
		}
		at := anchor.Add(d)
		if capAt.IsZero() || at.Before(capAt) {
			capAt = at
		}
	}
	consider(policy.Session.MaxAge)
	for _, b := range policy.Login.Bindings {
		if b.Key == binding {
			consider(b.MaxAge)
			break
		}
	}
	return !capAt.IsZero() && !now.Before(capAt)
}

// reconcileStartCardState applies the durable card transition of what Start
// found for one enabled service. A stored row that expired is a known bound
// and makes an enrolled owner eligible; an unreadable row or a different
// principal suspends without changing the enrolled owner; a missing session
// row never infers eligibility. Deleting an unreadable row and suspending are
// both durable.
func (c *Core) reconcileStartCardState(service string, card store.CardState, cardKnown bool,
	principal *Actor, drop bool, reason string, provenHardCap bool, policy *Policy) (bool, error) {
	if !drop {
		if cardKnown && card.State == cardStateEnrolled && card.Owner != "" &&
			principal != nil && principal.ID != card.Owner {
			next := card
			next.State, next.Stop = cardStateSuspended, cardStopOwnerChanged
			if err := c.opts.Store.SetCardState(service, next); err != nil {
				return false, err
			}
			return true, nil
		}
		return false, nil
	}
	switch reason {
	case "unreadable":
		if cardKnown && card.Owner != "" &&
			(card.State == cardStateEnrolled || card.State == cardStateEligible) {
			next := card
			next.State, next.Stop = cardStateSuspended, cardStopUnreadable
			if err := c.opts.Store.SetCardState(service, next); err != nil {
				return false, err
			}
			return true, nil
		}
		if err := c.opts.Store.DeleteSession(service); err != nil {
			return false, err
		}
		return true, nil
	case "expired":
		if cardKnown && card.State == cardStateEnrolled && card.Owner != "" {
			if principal == nil || principal.ID != card.Owner {
				next := card
				next.State, next.Stop = cardStateSuspended, cardStopOwnerChanged
				if err := c.opts.Store.SetCardState(service, next); err != nil {
					return false, err
				}
				return true, nil
			}
			if policy == nil || policy.Session.Estimate == 0 || provenHardCap {
				next := card
				next.State, next.Stop = cardStateEligible, ""
				if err := c.opts.Store.SetCardState(service, next); err != nil {
					return false, err
				}
				return true, nil
			}
		}
		if err := c.opts.Store.DeleteSession(service); err != nil {
			return false, err
		}
		return true, nil
	default:
		if err := c.opts.Store.DeleteSession(service); err != nil {
			return false, err
		}
		return true, nil
	}
}

// recoveryCause names why a failing recovery gave the session up at its bound:
// a capped session ended at its recorded real limit, an estimated or
// estimate-capable bound is estimate exhaustion, any other bound is a recovery
// failure.
func recoveryCause(p *Policy, sess *session) expiryCause {
	if sess != nil && sess.expiryBasis == expiryBasisCapped {
		return expiryCauseDeadline
	}
	if sess != nil && (sess.expiryBasis == expiryBasisEstimated || (p != nil && p.Session.Estimate > 0)) {
		return expiryCauseEstimate
	}
	return expiryCauseRecovery
}

// sessionVerification is the shared result of checking a stored session
// against the portal, used by startup recovery and the assistant card login's
// pre-card check.
type sessionVerification struct {
	now          time.Time
	principal    Actor
	hasPrincipal bool
	report       selfReport
	hasReport    bool
	effective    time.Time
	basis        string
	err          error       // unclear failure; the caller decides whether to retry
	deadCause    expiryCause // non-zero: the session is dead and must be ended
}

// verifySessionAnswer applies the shared recovery safeguards to one portal
// session check: stale-estimate guard, self-report validation, self-only
// VerifySelf, cancellation/deadline recheck and effective expiry. It does not
// write the store or change service state; the caller acts on deadCause/err or
// publishes a verified live session.
func (c *Core) verifySessionAnswer(ctx context.Context, s *svc, sess *session, name string,
	principal Actor, hasPrincipal bool, report selfReport, hasReport, reportConflict bool,
	exp time.Time, checkErr error) sessionVerification {
	vr := sessionVerification{
		now: c.clock.Now(), principal: principal, hasPrincipal: hasPrincipal,
		report: report, hasReport: hasReport, err: checkErr,
	}
	if _, _, ierr := identityStrategy(s.def); ierr != nil {
		vr.deadCause = expiryCauseConfirmed
		return vr
	}
	s.mu.Lock()
	staleEstimate := estimateExhausted(s.policy, sess, vr.now)
	s.mu.Unlock()
	if staleEstimate {
		vr.deadCause = expiryCauseEstimate
		return vr
	}

	_, selfVerifier, _ := identityStrategy(s.def)
	selfOnly := selfVerifier != nil
	if selfOnly {
		if reportConflict {
			vr.deadCause = expiryCauseIdentity
			return vr
		}
		if vr.hasReport && vr.hasPrincipal {
			if verr := validateSelfReport(name, vr.principal, vr.report); verr != nil {
				vr.deadCause = expiryCauseIdentity
				return vr
			}
		}
	}
	switch {
	case reportConflict:
		vr.err = selfConflictError()
		vr.hasReport = false
	case vr.err == nil && vr.hasReport && ctx.Err() != nil:
		vr.err = selfCanceledError()
		vr.hasReport = false
	case vr.err == nil && vr.hasReport:
		if !vr.hasPrincipal {
			vr.hasReport = false
		} else if verr := validateSelfReport(name, vr.principal, vr.report); verr != nil {
			if selfOnly {
				vr.deadCause = expiryCauseIdentity
				return vr
			}
			// An unexpected principal is an identity failure: the session check
			// must not be accepted as recovery.
			vr.err = verr
			vr.hasReport = false
		}
	}
	// A self-only portal must prove the same canonical owner on recovery
	// before the stored session may be accepted again. A mismatch quarantines
	// the session at once and preserves the pinned principal.
	if vr.err == nil && selfOnly {
		if !vr.hasPrincipal {
			vr.deadCause = expiryCauseIdentity
			return vr
		}
		_, mismatch, verr := verifySelfActor(ctx, s.def, sess, vr.principal)
		if mismatch {
			vr.deadCause = expiryCauseIdentity
			return vr
		}
		if verr != nil {
			vr.err = verr
		}
	}
	// VerifySelf may have taken time or ended the operation scope: the current
	// time, cancellation and the session's expiry bounds are read again before
	// anything is confirmed or published.
	if vr.err == nil {
		if ctx.Err() != nil {
			vr.err = selfCanceledError()
		} else {
			vr.now = c.clock.Now()
			s.mu.Lock()
			expiredEstimate := estimateExhausted(s.policy, sess, vr.now)
			s.mu.Unlock()
			if expiredEstimate {
				vr.deadCause = expiryCauseEstimate
				return vr
			}
		}
	}
	if vr.err == nil {
		var expErr error
		vr.effective, vr.basis, expErr = effectiveExpiryAt(s.policy, sess.binding, exp, sess.authAt, sess.refreshedAt, vr.now)
		if expErr != nil {
			vr.err = expErr
		} else if !vr.effective.After(vr.now) {
			vr.deadCause = expiryCauseDeadline
			return vr
		}
	}
	if vr.err != nil && errors.Is(vr.err, ErrExpired) {
		vr.deadCause = expiryCauseConfirmed
		vr.err = nil
	}
	return vr
}

// recover is the worker's first look at a session the core did not see the
// login of: the store handed it over, and only the portal's own session check
// says whether it is still alive. A dead session is dropped; one the portal
// cannot be asked about is kept and tried again, but never past the lifetime
// the store recorded, because nothing would be left to recover.
func (c *Core) recover(s *svc, sess *session, gen uint64) {
	if s == nil || s.def == nil || sess == nil {
		return
	}
	if _, _, ierr := identityStrategy(s.def); ierr != nil {
		c.expire(s, gen, expiryCauseConfirmed)
		return
	}
	// One session check, with its own deadline: a portal that does not answer
	// must not hold the worker longer than one request may take.
	ctx, cancel := context.WithTimeout(c.workCtx, RequestTimeout)
	defer cancel()

	name := s.def.Name()
	// A recovery whose readiness reset failed on a time jump must retry that
	// reset successfully before it may run the session check or be accepted.
	if c.rosterRetryPending(name) {
		if resetErr := c.opts.Store.ClearRosterReady(name); resetErr != nil {
			// Keep represented grants suppressed while the retry keeps failing.
			if serr := c.opts.Store.SuppressRoster(name); serr != nil {
				s.mu.Lock()
				s.lastErr = CodeStorage
				s.mu.Unlock()
			}
			now := c.clock.Now()
			s.mu.Lock()
			expiresAt := sess.expiresAt
			s.mu.Unlock()
			if !now.Before(expiresAt) {
				c.clearRosterRetry(name)
				c.expire(s, gen, recoveryCause(s.policy, sess))
				return
			}
			_, _ = s.publish(gen, func() error {
				s.recoverBackoff = backoff(s.recoverBackoff)
				retryAt := now.Add(s.recoverBackoff)
				if expiresAt.Before(retryAt) {
					retryAt = expiresAt
				}
				s.recoverRetryAt = retryAt
				s.lastErr = CodeStorage
				return nil
			})
			return
		}
		c.clearRosterRetry(name)
	}
	principal, hasPrincipal := s.selfPrincipal()
	closed := &atomic.Bool{}
	cl := &client{sess: sess, def: s.def, closed: closed}
	exp, err := func() (time.Time, error) {
		defer closed.Store(true)
		return sessionCheck(ctx, s.def, cl)
	}()
	report, hasReport, reportConflict := cl.takeSelf()
	vr := c.verifySessionAnswer(ctx, s, sess, name, principal, hasPrincipal, report, hasReport, reportConflict, exp, err)
	if vr.deadCause != 0 {
		c.expire(s, gen, vr.deadCause)
		return
	}
	now := vr.now
	principal, hasPrincipal = vr.principal, vr.hasPrincipal
	report, hasReport, err = vr.report, vr.hasReport, vr.err
	effective, basis := vr.effective, vr.basis

	retry := func() {
		s.mu.Lock()
		expiresAt := sess.expiresAt
		s.mu.Unlock()
		if !now.Before(expiresAt) {
			c.expire(s, gen, recoveryCause(s.policy, sess))
			return
		}
		_, _ = s.publish(gen, func() error {
			s.recoverBackoff = backoff(s.recoverBackoff)
			retryAt := now.Add(s.recoverBackoff)
			if sess.expiresAt.Before(retryAt) {
				// No attempt past the stored expiry: there would be nothing
				// left to keep.
				retryAt = sess.expiresAt
			}
			s.recoverRetryAt = retryAt
			s.lastErr = CodeUpstream
			return nil
		})
	}

	switch {
	case err == nil:
		var writeErr error
		_, _ = s.publish(gen, func() error {
			if hasReport && ctx.Err() != nil {
				writeErr = selfCanceledError()
				return nil
			}
			if s.sess != sess {
				return nil
			}
			if hasReport {
				if rerr := c.recordSelf(name, principal, report, now); rerr != nil {
					writeErr = rerr
					return nil
				}
			}
			// A verified recovery confirms the exact current service principal
			// and its verified registry person in the grant scope. Represented
			// readiness was already cleared when this recovery generation began
			// and stays cleared until a fresh principal-scoped discovery succeeds.
			if hasPrincipal {
				if cerr := c.opts.Store.ConfirmGrantScope(name, principal.ID); cerr != nil {
					writeErr = cerr
					return nil
				}
			}
			sess.applyExpiry(s.policy, effective, now, basis)
			if renewByEstimate(s.policy) && s.refresh != nil && sess.nextRefreshSet {
				// After a restart renew at once, whatever time the last renewal
				// still had left. A capped session has no maintenance schedule
				// to arm, so it expires at its cap instead.
				sess.nextRefreshAt = now
			}
			sess.unsettledCheckPrev = time.Time{}
			sess.unsettledCheckLast = time.Time{}
			s.expiryDirty = true
			s.state = StateConnected
			s.reason = ""
			s.needRecover = false
			// The check proves the session, not the list of identities it may act
			// as: that list is read again on the worker's own time.
			s.needDiscover = true
			s.recoverRetryAt = time.Time{}
			s.recoverBackoff = 0
			// The refresh schedule starts over with the session the check just
			// proved: a delay an earlier failure left behind belongs to the state
			// that was replaced, not to this one.
			s.refreshRetryAt = time.Time{}
			s.refreshBackoff = 0
			s.lastErr = ""
			c.armCarePassLocked(s, now)
			return nil
		})
		if writeErr != nil {
			retry()
		}
	case errors.Is(err, ErrExpired):
		c.expire(s, gen, expiryCauseConfirmed)
	default:
		retry()
	}
	c.persist(s, sess, gen)
}

// timeJump puts a connected session back through the portal's session check
// after a wait that overshot by much more than a timer can: the machine was
// suspended, and a session the core still remembers may have ended while it
// slept. The generation is the one the wait was entered with, so a session that
// was replaced meanwhile is left alone.
func (c *Core) timeJump(s *svc, gen uint64) {
	name := s.def.Name()
	now := c.clock.Now()
	s.mu.Lock()
	if s.state != StateConnected || s.gen != gen {
		s.mu.Unlock()
		return
	}
	if estimateExhausted(s.policy, s.sess, now) {
		s.mu.Unlock()
		// An estimate that ran out during the jump is exhausted: recovery must
		// not revive it with a later liveness answer.
		c.expire(s, gen, expiryCauseEstimate)
		return
	}
	// A new recovery generation clears represented readiness before entering the
	// recovering state, so a blocked or failing check cannot keep cached
	// represented grants effective.
	if err := c.opts.Store.ClearRosterReady(name); err != nil {
		s.lastErr = CodeStorage
		// Suppress represented grants immediately even though the reset failed;
		// recovery retries ClearRosterReady before accepting any recovered
		// session. A failed suppression keeps the retry pending as well.
		if serr := c.opts.Store.SuppressRoster(name); serr != nil {
			s.lastErr = CodeStorage
		}
		c.markRosterRetry(name)
	}
	s.state = StateRecovering
	s.needRecover = true
	s.recoverRetryAt = time.Time{}
	s.mu.Unlock()
}

// markRosterRetry records that a service's time-jump readiness reset failed and
// that recovery must retry it before being accepted.
func (c *Core) markRosterRetry(service string) {
	c.rosterMu.Lock()
	if c.rosterPending == nil {
		c.rosterPending = make(map[string]bool)
	}
	c.rosterPending[service] = true
	c.rosterMu.Unlock()
}

// rosterRetryPending reports whether the service's readiness reset is pending.
func (c *Core) rosterRetryPending(service string) bool {
	c.rosterMu.Lock()
	defer c.rosterMu.Unlock()
	return c.rosterPending[service]
}

// clearRosterRetry forgets a pending readiness reset of one service.
func (c *Core) clearRosterRetry(service string) {
	c.rosterMu.Lock()
	delete(c.rosterPending, service)
	c.rosterMu.Unlock()
}

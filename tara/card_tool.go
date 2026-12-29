package tara

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
)

const cardCheckQueueLimit = 8

type storedCheckResult struct {
	live bool
	err  error
}

type storedCheckReq struct {
	ctx    context.Context
	cancel context.CancelFunc
	done   chan storedCheckResult
}

func answerStoredCheck(req *storedCheckReq, res storedCheckResult) {
	if req == nil || req.done == nil {
		return
	}
	select {
	case req.done <- res:
	default:
	}
}

func (s *svc) failStoredChecksLocked(err error) {
	if s == nil {
		return
	}
	for _, req := range s.cardChecks {
		answerStoredCheck(req, storedCheckResult{err: err})
	}
	s.cardChecks = nil
}

func cardCheckFixed() error {
	return Errf(CodeUpstream, "could not check the session")
}

// CheckStoredSession checks an existing stored session with the portal before
// an assistant card login uses the card. The check runs on the service worker,
// serialized with refresh, recovery and queued operations. It returns true
// when the portal confirms a live session. A missing, expired or clearly
// logged-out session returns false and lets the card login continue. Any
// inconclusive or identity failure is a fixed error and never authorizes a
// card attempt.
func (c *Core) CheckStoredSession(ctx context.Context, service string) (bool, error) {
	if c == nil || c.opts.Store == nil {
		return false, Errf(CodeStorage, "could not check the session")
	}
	if c.locked() {
		return false, Errf(CodeNotConnected, "%s", store.LockedMessage)
	}
	s, ok := c.svcs[service]
	if !ok || s == nil {
		return false, Errf(CodeBadRequest, "unknown service")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	fixed := cardCheckFixed()
	if ctx.Err() != nil {
		return false, fixed
	}
	reqCtx, cancel := context.WithCancel(ctx)
	req := &storedCheckReq{ctx: reqCtx, cancel: cancel, done: make(chan storedCheckResult, 1)}
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		cancel()
		return false, fixed
	}
	if len(s.cardChecks) >= cardCheckQueueLimit {
		s.mu.Unlock()
		cancel()
		return false, fixed
	}
	s.cardChecks = append(s.cardChecks, req)
	s.mu.Unlock()
	s.signal()
	select {
	case res := <-req.done:
		cancel()
		return res.live, res.err
	case <-ctx.Done():
		s.mu.Lock()
		for i, q := range s.cardChecks {
			if q == req {
				s.cardChecks = append(s.cardChecks[:i], s.cardChecks[i+1:]...)
				break
			}
		}
		s.mu.Unlock()
		cancel()
		return false, fixed
	}
}

func (c *Core) runStoredCheck(s *svc, req *storedCheckReq) (res storedCheckResult) {
	fixed := cardCheckFixed()
	defer func() {
		if r := recover(); r != nil {
			res = storedCheckResult{err: fixed}
		}
	}()
	if req == nil || req.ctx == nil || req.ctx.Err() != nil {
		return storedCheckResult{err: fixed}
	}
	live, err := c.checkStoredSessionNow(req.ctx, s)
	if err != nil {
		return storedCheckResult{err: fixed}
	}
	return storedCheckResult{live: live}
}

func (c *Core) checkStoredSessionNow(ctx context.Context, s *svc) (bool, error) {
	fixed := cardCheckFixed()
	if ctx == nil || ctx.Err() != nil {
		return false, fixed
	}
	service := s.def.Name()
	s.mu.Lock()
	state := s.state
	gen := s.gen
	var principal Actor
	hasPrincipal := false
	if s.principal != nil && s.principal.ID != "" {
		principal = *s.principal
		hasPrincipal = true
	}
	s.mu.Unlock()
	if state == StateConnected {
		s.mu.Lock()
		sess := s.sess
		liveGen := s.gen
		nowState := s.state
		s.mu.Unlock()
		if nowState != StateConnected || sess == nil {
			return false, nil
		}
		return c.confirmCardSession(ctx, s, sess, liveGen)
	}
	if state == StateDisabled || state == StateLoggingIn {
		return false, nil
	}
	if !hasPrincipal {
		p, perr := c.opts.Store.LoadPrincipal(service)
		if perr != nil {
			return false, fixed
		}
		principal = Actor{ID: p.ID, Name: p.Name, Kind: "person"}
		hasPrincipal = true
	}
	name := s.def.Name()
	if _, _, ierr := identityStrategy(s.def); ierr != nil {
		if state == StateRecovering || state == StateNotConnected {
			c.expire(s, gen, expiryCauseConfirmed)
		}
		return false, nil
	}
	portalOrigin := ""
	if canonical, _, ok := normalizeOrigin(s.def.Origin()); ok {
		portalOrigin = canonical
	}
	now := c.clock.Now()
	stored, rerr := readStoredSession(c.opts.Store, service, hasPrincipal, s.policy, portalOrigin, now)
	if rerr != nil {
		return false, fixed
	}
	if stored.row == nil {
		if stored.decryptFailed {
			return false, nil
		}
		if stored.reason == "unreadable" {
			return false, fixed
		}
		s.mu.Lock()
		curState := s.state
		s.mu.Unlock()
		switch {
		case curState == StateRecovering:
			cause := expiryCauseRecovery
			if stored.reason == "expired" {
				if s.policy == nil || s.policy.Session.Estimate == 0 || stored.provenHardCap {
					cause = expiryCauseDeadline
				} else {
					cause = expiryCauseEstimate
				}
			}
			c.expire(s, gen, cause)
		case curState == StateNotConnected && stored.drop:
			if derr := c.opts.Store.DeleteSession(service); derr != nil {
				return false, fixed
			}
		}
		return false, nil
	}
	row := *stored.row
	sess, serr := c.sessionFromStored(gen, row, now, s.policy)
	if serr != nil {
		return false, fixed
	}
	if estimateExhausted(s.policy, sess, now) {
		c.expire(s, gen, expiryCauseEstimate)
		return false, nil
	}
	if c.rosterRetryPending(name) {
		if resetErr := c.opts.Store.ClearRosterReady(name); resetErr != nil {
			_ = c.opts.Store.SuppressRoster(name)
			nowR := c.clock.Now()
			if !nowR.Before(sess.expiresAt) {
				c.clearRosterRetry(name)
				c.expire(s, gen, recoveryCause(s.policy, sess))
				return false, nil
			}
			return false, fixed
		}
		c.clearRosterRetry(name)
	}
	closed := &atomic.Bool{}
	cl := &client{sess: sess, def: s.def, closed: closed}
	checkCtx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	exp, err := func() (time.Time, error) {
		defer closed.Store(true)
		return sessionCheck(checkCtx, s.def, cl)
	}()
	report, hasReport, reportConflict := cl.takeSelf()
	vr := c.verifySessionAnswer(checkCtx, s, sess, name, principal, hasPrincipal,
		report, hasReport, reportConflict, exp, err)
	if vr.deadCause != 0 {
		s.mu.Lock()
		curState := s.state
		curGen := s.gen
		s.mu.Unlock()
		inconclusive := vr.err != nil && !errors.Is(vr.err, ErrExpired)
		if inconclusive {
			// Normal upkeep may drop the row, but an inconclusive or timed-out
			// check never permits a card attempt.
			if curGen == gen && (curState == StateRecovering || curState == StateNotConnected) {
				c.expire(s, gen, vr.deadCause)
			}
			return false, fixed
		}
		if vr.deadCause == expiryCauseIdentity {
			if curGen == gen && (curState == StateRecovering || curState == StateNotConnected) {
				c.expire(s, gen, vr.deadCause)
			}
			return false, fixed
		}
		switch {
		case curGen == gen && curState == StateRecovering:
			c.expire(s, gen, vr.deadCause)
		case curGen == gen && curState == StateNotConnected:
			if derr := c.opts.Store.DeleteSession(service); derr != nil {
				return false, fixed
			}
		case curState == StateConnected:
			return true, nil
		}
		return false, nil
	}
	if vr.err != nil || checkCtx.Err() != nil {
		return false, fixed
	}

	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return false, fixed
	}
	if s.state == StateConnected {
		s.mu.Unlock()
		return true, nil
	}
	if s.gen != gen || (s.state != StateNotConnected && s.state != StateRecovering) {
		curState := s.state
		s.mu.Unlock()
		switch curState {
		case StateConnected:
			return true, nil
		case StateNotConnected:
			return false, nil
		default:
			return false, fixed
		}
	}
	if vr.hasReport {
		if rerr := c.recordSelf(name, vr.principal, vr.report, vr.now); rerr != nil {
			s.mu.Unlock()
			return false, fixed
		}
	}
	if vr.hasPrincipal {
		if cerr := c.opts.Store.ConfirmGrantScope(name, vr.principal.ID); cerr != nil {
			s.mu.Unlock()
			return false, fixed
		}
	}
	sess.applyExpiry(s.policy, vr.effective, vr.now, vr.basis)
	if renewByEstimate(s.policy) && s.refresh != nil && sess.nextRefreshSet {
		sess.nextRefreshAt = vr.now
	}
	sess.unsettledCheckPrev = time.Time{}
	sess.unsettledCheckLast = time.Time{}
	sess.binding = row.Binding
	sess.authAt = storedSessionAnchor(row)
	var cookies []store.Cookie
	if sess.jar != nil {
		cookies = sess.jar.Snapshot()
	}
	if err := c.opts.Store.UpdateSessionState(store.Session{
		Service: name, UserAgent: sess.userAgent, Cookies: cookies,
		ExpiresAt: sess.expiresAt.Unix(), RefreshedAt: sess.refreshedAt.Unix(),
		UnsettledSince: unsettledSeconds(sess.unsettledSince),
	}); err != nil {
		s.mu.Unlock()
		return false, fixed
	}
	s.gen++
	newGen := s.gen
	sess.gen = newGen
	if sess.jar != nil {
		sess.jar.setRequiredLoss(func() {
			c.expire(s, newGen, expiryCauseConfirmed)
		})
	}
	if vr.hasPrincipal {
		p := vr.principal
		s.principal = &p
	}
	s.sess = sess
	s.state = StateConnected
	s.reason = ""
	s.lastErr = ""
	s.needRecover = false
	s.needDiscover = true
	s.recoverRetryAt = time.Time{}
	s.recoverBackoff = 0
	s.refreshRetryAt = time.Time{}
	s.refreshBackoff = 0
	c.armCarePassLocked(s, vr.now)
	s.mu.Unlock()
	return true, nil
}

// confirmCardSession is the connected-session check for the assistant card
// tool. It runs on the service worker. A third inconclusive check may still
// end normal session upkeep as unsettled, but it never becomes permission for
// a card login: only a clear logged-out answer returns false with no error.
func (c *Core) confirmCardSession(ctx context.Context, s *svc, sess *session, gen uint64) (bool, error) {
	fixed := cardCheckFixed()
	if s == nil || s.def == nil || sess == nil || ctx == nil {
		return false, fixed
	}
	if ctx.Err() != nil {
		return false, fixed
	}
	name := s.def.Name()
	principal, hasPrincipal := s.selfPrincipal()
	closed := &atomic.Bool{}
	cl := &client{sess: sess, def: s.def, closed: closed}
	checkCtx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	exp, err := func() (time.Time, error) {
		defer closed.Store(true)
		return sessionCheck(checkCtx, s.def, cl)
	}()
	report, hasReport, reportConflict := cl.takeSelf()
	switch {
	case errors.Is(err, ErrExpired):
		if c.expire(s, gen, expiryCauseConfirmed) {
			return false, nil
		}
		return false, fixed
	case err == nil:
		if checkCtx.Err() != nil {
			return false, fixed
		}
		if reportConflict {
			return false, fixed
		}
		if hasReport && checkCtx.Err() != nil {
			return false, fixed
		}
		if hasReport {
			if !hasPrincipal {
				hasReport = false
			} else if verr := validateSelfReport(name, principal, report); verr != nil {
				return false, fixed
			}
		}
		now := c.clock.Now()
		if estimateExhausted(s.policy, sess, now) {
			if c.expire(s, gen, expiryCauseEstimate) {
				return false, nil
			}
			return false, fixed
		}
		effective, basis, expErr := effectiveExpiryAt(s.policy, sess.binding, exp, sess.authAt, sess.refreshedAt, now)
		if expErr != nil {
			return false, fixed
		}
		if !effective.After(now) {
			if c.expire(s, gen, expiryCauseDeadline) {
				return false, nil
			}
			return false, fixed
		}
		var writeErr error
		ran, _ := s.publish(gen, func() error {
			if checkCtx.Err() != nil {
				return nil
			}
			if s.sess != sess || s.state != StateConnected {
				return nil
			}
			if hasReport {
				if rerr := c.recordSelf(name, principal, report, now); rerr != nil {
					writeErr = rerr
					return nil
				}
			}
			sess.applyExpiry(s.policy, effective, now, basis)
			s.expiryDirty = true
			sess.unsettledCheckPrev = time.Time{}
			sess.unsettledCheckLast = time.Time{}
			return nil
		})
		if writeErr != nil || !ran || checkCtx.Err() != nil {
			return false, fixed
		}
		if !c.persist(s, sess, gen) {
			return false, fixed
		}
		return true, nil
	default:
		if CodeOf(err) == CodeBlocked {
			return false, fixed
		}
		if c.noteUnsettledCheck(s, sess, gen, c.clock.Now()) {
			if c.expire(s, gen, expiryCauseUnsettled) {
				c.logUnsettledExpired(name)
			}
		}
		return false, fixed
	}
}

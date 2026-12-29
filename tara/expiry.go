package tara

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// expiryCause is why the core ended a session. It distinguishes the causes
// internally; the public Status.Reason contract still sees only "expired" or
// "unsettled".
type expiryCause uint8

const (
	expiryCauseDeadline  expiryCause = iota + 1 // the recorded effective deadline elapsed
	expiryCauseConfirmed                        // the portal's own check declared the session dead
	expiryCauseEstimate                         // the estimated deadline ran out
	expiryCauseRecovery                         // recovery could not prove the session before its bound
	expiryCauseUnsettled                        // three session checks gave no verdict
	expiryCauseIdentity                         // an identity mismatch quarantined the session
)

// reason maps the internal cause to the public Status.Reason string.
func (e expiryCause) reason() string {
	if e == expiryCauseUnsettled {
		return "unsettled"
	}
	return "expired"
}

// elapsedCause names why an already elapsed deadline ended a session: an
// estimate is estimate exhaustion, any other bound is the recorded deadline.
func elapsedCause(sess *session) expiryCause {
	if sess != nil && sess.expiryBasis == expiryBasisEstimated {
		return expiryCauseEstimate
	}
	return expiryCauseDeadline
}

// estimateExhausted reports whether a session's deadline has already run out
// and no later liveness answer may revive it. A live estimate is exhausted at
// its bound, and a stored deadline under a policy that can estimate is enforced
// the same way because the store keeps only the deadline, not its basis. A
// capped session ran out at its recorded real limit, not at an estimate, so the
// caller records that deadline instead. An exhausted estimate is not a
// confirmed portal logout, but the session must not serve past it.
func estimateExhausted(p *Policy, sess *session, now time.Time) bool {
	if sess == nil || now.Before(sess.expiresAt) {
		return false
	}
	switch sess.expiryBasis {
	case expiryBasisEstimated:
		return true
	case expiryBasisCapped:
		return false
	}
	return p != nil && p.Session.Estimate > 0
}

// expire ends a session the portal has declared dead. The verdict is the
// portal's, so it is taken as it is: the session is forgotten at once, its row
// is removed and every operation that waited for it is answered. A row that
// cannot be removed does not keep a dead session alive; the storage failure is
// recorded instead.
func (c *Core) expire(s *svc, gen uint64, cause expiryCause) bool {
	if s == nil || s.def == nil {
		return false
	}
	if cause == 0 {
		cause = expiryCauseDeadline
	}
	reason := cause.reason()
	name := s.def.Name()
	dead := Errf(CodeNotConnected, "session expired")
	var waiters []chan error

	ran, _ := s.publish(gen, func() error {
		sessionHandled := false
		if cause == expiryCauseConfirmed || cause == expiryCauseDeadline || cause == expiryCauseIdentity {
			card, known, cerr := c.storedCardState(name)
			if cerr != nil {
				s.lastErr = CodeStorage
			} else if known {
				switch {
				case cause == expiryCauseIdentity:
					if (card.State == cardStateEnrolled || card.State == cardStateEligible) && card.Owner != "" {
						next := card
						next.State, next.Stop = cardStateSuspended, cardStopOwnerChanged
						if err := c.opts.Store.SetCardState(name, next); err != nil {
							s.lastErr = CodeStorage
						}
						// SetCardState removes the session atomically; never delete it
						// separately when that transition fails.
						sessionHandled = true
					}
				case card.State == cardStateEnrolled && card.Owner != "":
					next := card
					if s.principal != nil && s.principal.ID == card.Owner {
						next.State, next.Stop = cardStateEligible, ""
					} else {
						next.State, next.Stop = cardStateSuspended, cardStopOwnerChanged
					}
					if err := c.opts.Store.SetCardState(name, next); err != nil {
						s.lastErr = CodeStorage
					}
					sessionHandled = true
				}
			}
		}
		if !sessionHandled {
			if err := c.opts.Store.DeleteSession(name); err != nil {
				s.lastErr = CodeStorage
			}
		}
		s.gen++
		s.sess = nil
		s.state = StateNotConnected
		s.reason = reason
		s.expireCause = cause
		s.needRecover = false
		s.needDiscover = false
		s.clearWorkLocked()
		s.failPending(dead)
		waiters = s.discoverWaiters
		s.discoverWaiters = nil
		return nil
	})
	if !ran {
		// The session this verdict is about is no longer the live one.
		return false
	}
	answerAll(waiters, dead)
	s.signal()
	return true
}

// confirmExpiry asks the portal's own session check what a refusal meant: a
// dead session ends here, a live one only has its expiry read again. Anything
// else leaves the session alone and is our upstream failure, because a check
// that could not be read proves nothing either way.
func (c *Core) confirmExpiry(ctx context.Context, s *svc, sess *session, gen uint64) (expired bool, err error) {
	return c.confirmExpiryWithin(ctx, s, sess, gen, time.Time{})
}

// confirmExpiryWithin is confirmExpiry with an optional deadline ceiling. When
// ceiling is non-zero the confirmed live check may keep the session but must
// not move its deadline later than ceiling: a shorter valid observation is
// still applied, a later one leaves the previous usable deadline in place.
func (c *Core) confirmExpiryWithin(ctx context.Context, s *svc, sess *session, gen uint64, ceiling time.Time) (expired bool, err error) {
	switch {
	case s == nil || s.def == nil:
		return false, Errf(CodeBadRequest, "service is missing")
	case sess == nil:
		return false, Errf(CodeNotConnected, "session is missing")
	case ctx == nil:
		return false, Errf(CodeBadRequest, "context is nil")
	}

	name := s.def.Name()
	principal, hasPrincipal := s.selfPrincipal()
	closed := &atomic.Bool{}
	cl := &client{sess: sess, def: s.def, closed: closed}
	// The check is one request, not what is left of the session: it must not
	// hold the worker for the whole operation budget.
	checkCtx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	exp, err := func() (time.Time, error) {
		defer closed.Store(true)
		return sessionCheck(checkCtx, s.def, cl)
	}()
	report, hasReport, reportConflict := cl.takeSelf()
	switch {
	case errors.Is(err, ErrExpired):
		c.expire(s, gen, expiryCauseConfirmed)
		return true, nil
	case err == nil:
		if reportConflict {
			return false, selfConflictError()
		}
		if hasReport && checkCtx.Err() != nil {
			return false, selfCanceledError()
		}
		if hasReport {
			if !hasPrincipal {
				hasReport = false
			} else if verr := validateSelfReport(name, principal, report); verr != nil {
				// An unexpected principal is an identity failure: the session
				// check must not be accepted as liveness.
				return false, verr
			}
		}
		now := c.clock.Now()
		if estimateExhausted(s.policy, sess, now) {
			c.expire(s, gen, expiryCauseEstimate)
			return true, nil
		}
		effective, basis, expErr := effectiveExpiryAt(s.policy, sess.binding, exp, sess.authAt, sess.refreshedAt, now)
		if expErr != nil {
			return false, expErr
		}
		if !effective.After(now) {
			c.expire(s, gen, expiryCauseDeadline)
			return true, nil
		}
		if !ceiling.IsZero() && !ceiling.After(now) {
			c.expire(s, gen, elapsedCause(sess))
			return true, nil
		}
		keepPrevious := !ceiling.IsZero() && effective.After(ceiling)
		var writeErr error
		// The check is a verified expiry and nothing else: it does not refresh
		// the session, so refreshedAt stays as it was. The write waits for the
		// persist that follows every piece of work.
		_, _ = s.publish(gen, func() error {
			if hasReport && checkCtx.Err() != nil {
				writeErr = selfCanceledError()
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
			if !keepPrevious {
				sess.applyExpiry(s.policy, effective, now, basis)
				s.expiryDirty = true
			}
			sess.unsettledCheckPrev = time.Time{}
			sess.unsettledCheckLast = time.Time{}
			return nil
		})
		if writeErr != nil {
			return false, writeErr
		}
		return false, nil
	default:
		// A Cloudflare block is the firewall's answer, not a verdict about the
		// session: it neither starts nor counts as an unsettled check.
		if CodeOf(err) == CodeBlocked {
			return false, err
		}
		if c.noteUnsettledCheck(s, sess, gen, c.clock.Now()) {
			if c.expire(s, gen, expiryCauseUnsettled) {
				c.logUnsettledExpired(name)
			}
			return true, nil
		}
		return false, Errf(CodeUpstream, "could not check the session")
	}
}

// unsettledCheckWindow is how long a run of session checks that gave no
// verdict may last before the session is treated as expired.
const unsettledCheckWindow = 10 * time.Minute

// noteUnsettledCheck records one session check that gave no verdict, per
// session, and reports whether it was the third within unsettledCheckWindow.
// It keeps the latest two such checks: a new check ends the session when it
// and those two all lie within the window. The timestamps are kept under the
// state mutex through publish, so a check on a session that has since been
// replaced counts nothing.
func (c *Core) noteUnsettledCheck(s *svc, sess *session, gen uint64, now time.Time) bool {
	if s == nil || sess == nil {
		return false
	}
	third := false
	ran, _ := s.publish(gen, func() error {
		if s.sess != sess {
			return nil
		}
		switch {
		case sess.unsettledCheckPrev.IsZero():
			sess.unsettledCheckPrev = now
		case sess.unsettledCheckLast.IsZero():
			sess.unsettledCheckLast = now
		case now.Sub(sess.unsettledCheckPrev) <= unsettledCheckWindow:
			third = true
		default:
			sess.unsettledCheckPrev = sess.unsettledCheckLast
			sess.unsettledCheckLast = now
		}
		return nil
	})
	return ran && third
}

// logUnsettledExpired writes the one warning line for a session ended because
// its checks kept giving no verdict: the fixed message and the service name.
func (c *Core) logUnsettledExpired(service string) {
	if c == nil || c.opts.Logger == nil {
		return
	}
	c.opts.Logger.Warn("session check could not be settled three times; treating the session as expired",
		"service", service)
}

// sessionCheck calls the plugin's own session check with a panic of the plugin
// contained: a fault in a plugin must not kill the worker, and the hooks of the
// operation it was serving must still run.
func sessionCheck(ctx context.Context, def Service, cl Client) (exp time.Time, err error) {
	defer func() {
		if r := recover(); r != nil {
			exp, err = time.Time{}, Errf(CodeUpstream, "could not check the session")
		}
	}()
	return def.Liveness(ctx, cl)
}

// shapeExpiry decides the two sentinels a plugin uses for a session the portal
// may no longer accept: the session check says whether the session is dead, and
// if it is not, the refusal was about the resource the caller asked for.
func (c *Core) shapeExpiry(ctx context.Context, s *svc, sess *session, gen uint64, err error) error {
	return (&refusalState{c: c, s: s, sess: sess, gen: gen}).decide(ctx, err)
}

// refusalState is the operation-scoped memory of a refusal decision: the core,
// the service and the generation the operation was admitted on, and the one
// answer the portal's session check gave. A second refusal of the same
// operation reuses that answer instead of asking the portal again.
type refusalState struct {
	c    *Core
	s    *svc
	sess *session
	gen  uint64
	cl   *client // the operation's own client, for the last refusal's endpoint and status

	mu         sync.Mutex
	checked    bool
	expired    bool
	cerr       error
	lastLogged error // the last error this operation already logged as a refusal
}

// decide maps one refusal sentinel to the answer the caller gets and logs it.
// Any other error is returned unchanged and is not logged.
func (r *refusalState) decide(ctx context.Context, err error) error {
	if !errors.Is(err, ErrMaybeExpired) && !errors.Is(err, ErrExpired) {
		return err
	}
	if r == nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.checked {
		r.expired, r.cerr = r.c.confirmExpiry(ctx, r.s, r.sess, r.gen)
		r.checked = true
	}
	var out error
	switch {
	case r.expired:
		out = Errf(CodeNotConnected, "session expired")
	case r.cerr != nil:
		out = r.cerr
	default:
		out = Errf(CodeResourceDenied, "the portal refused this request")
	}
	r.logLocked(out)
	return out
}

// logLocked writes the refusal log line and remembers that this operation has
// already logged that error. Call it with r.mu held.
func (r *refusalState) logLocked(err error) {
	// Discovery shares the refusal decision but has no operation client, so
	// there is no endpoint or status to report and no tool call to point at.
	if r.cl == nil {
		return
	}
	r.lastLogged = err
	if r.c == nil || r.c.opts.Logger == nil || r.s == nil || r.s.def == nil {
		return
	}
	name := r.s.def.Name()
	code := CodeOf(err)
	endpoint, status := "", 0
	if r.cl != nil {
		endpoint, status = r.cl.lastRefusal()
	}
	if endpoint != "" {
		r.c.opts.Logger.Error("operation failed", "service", name, "code", string(code),
			"endpoint", endpoint, "status", status)
		return
	}
	r.c.opts.Logger.Error("operation failed", "service", name, "code", string(code))
}

// alreadyLogged reports whether err is the error this operation already logged
// as a refusal, so that the caller of a finished handler does not log it twice.
func (r *refusalState) alreadyLogged(err error) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastLogged != nil && errors.Is(err, r.lastLogged)
}

// Refusal classifies an error a plugin got in the middle of its handler the
// same way the core classifies one a handler returns at its end: a refusal of
// the resource stays resource_denied, a dead session ends the operation as
// not_connected, and a failed session check is returned as it is. Any other
// error is returned unchanged. The session check runs at most once per
// operation, and is bound to the operation's context; a call on an operation
// that is already over is refused with bad_request.
func (op *Op) Refusal(ctx context.Context, err error) error {
	if op == nil || op.refusal == nil {
		return err
	}
	r := op.refusal
	if r.cl != nil && r.cl.closed != nil && r.cl.closed.Load() {
		return Errf(CodeBadRequest, "operation is over")
	}
	if !errors.Is(err, ErrMaybeExpired) && !errors.Is(err, ErrExpired) {
		return err
	}
	if ctx == nil {
		return r.decide(ctx, err)
	}
	if r.cl != nil && r.cl.opCtx != nil {
		checkCtx, cancel := context.WithCancel(r.cl.opCtx)
		defer cancel()
		stop := context.AfterFunc(ctx, cancel)
		defer stop()
		if ctx.Err() != nil {
			cancel()
		}
		return r.decide(checkCtx, err)
	}
	return r.decide(ctx, err)
}

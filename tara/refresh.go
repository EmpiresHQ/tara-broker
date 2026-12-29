package tara

import (
	"context"
	"errors"
	"sync/atomic"
	"time"
)

// backoff returns the next delay of a retry that failed again: the first one is
// RetryMin and every further one doubles, up to RetryMax, so that a portal that
// cannot be refreshed is not asked in a loop.
func backoff(prev time.Duration) time.Duration {
	if prev == 0 {
		return RetryMin
	}
	next := 2 * prev
	if next > RetryMax {
		next = RetryMax
	}
	return next
}

// renewAllowed reports whether a policy's maintenance may invoke the portal's
// Refresh operation. Only Renew may; Probe and Passive never refresh.
func renewAllowed(p *Policy) bool {
	return maintenanceMode(p) == Renew
}

// refresh extends the session on the portal and records the verified expiry. It
// is the worker's work, so the state mutex is not held: everything it changes
// goes through publish with the session's generation. An answer that gives the
// session no more time than it needs is a failure, not a success, and a session
// the portal declares dead is ended here and nowhere else.
func (c *Core) refresh(s *svc, sess *session, gen uint64) {
	if s == nil || s.def == nil || s.refresh == nil || sess == nil {
		return
	}
	if !renewAllowed(s.policy) {
		return
	}
	// An absolute cap that controls the deadline cannot be moved by a refresh;
	// do not ask the portal for one.
	s.mu.Lock()
	capped := sess.expiryBasis == expiryBasisCapped
	s.mu.Unlock()
	if capped {
		return
	}
	name := s.def.Name()
	// One request of the plugin, which is one or two requests of the portal: it
	// gets its own deadline, so that a portal that does not answer cannot hold
	// the worker.
	ctx, cancel := context.WithTimeout(c.workCtx, RequestTimeout)
	defer cancel()

	principal, hasPrincipal := s.selfPrincipal()
	closed := &atomic.Bool{}
	cl := &client{sess: sess, def: s.def, closed: closed}
	exp, err := func() (time.Time, error) {
		defer closed.Store(true)
		return refreshCheck(ctx, s.refresh, cl)
	}()
	report, hasReport, reportConflict := cl.takeSelf()
	now := c.clock.Now()
	basis := ""
	if err == nil {
		effective, effectiveBasis, expErr := effectiveExpiry(s.policy, sess.binding, exp, sess.authAt, now)
		if expErr != nil {
			err = expErr
		} else {
			exp = effective
			basis = effectiveBasis
		}
	}

	// The current bound the refresh would have to move, read under the state
	// mutex.
	s.mu.Lock()
	prevExpiry := sess.expiresAt
	s.mu.Unlock()

	// A verified expiry inside the reserve is still a real observation: keep the
	// shorter bound even if the confirmation or the renewal later fails. An
	// elapsed verified expiry ends the session at once.
	if err == nil && !reportConflict && !exp.After(now.Add(RefreshReserve)) {
		if !exp.After(now) {
			c.expire(s, gen, expiryCauseDeadline)
			return
		}
		if exp.Before(prevExpiry) {
			_, _ = s.publish(gen, func() error {
				if s.sess != sess || s.state != StateConnected {
					return nil
				}
				sess.applyExpiry(s.policy, exp, now, basis)
				s.expiryDirty = true
				return nil
			})
		}
	} else if err == nil && !reportConflict && exp.Before(prevExpiry) {
		// A verified expiry shorter than the current bound but beyond the
		// reserve is still a real observation: keep the shorter bound. It did
		// not extend the session, so the attempt still backs off below.
		_, _ = s.publish(gen, func() error {
			if s.sess != sess || s.state != StateConnected {
				return nil
			}
			sess.applyExpiry(s.policy, exp, now, basis)
			s.expiryDirty = true
			return nil
		})
	}

	// A Renew-by-estimate portal that answers true on a frozen clock produces
	// the same estimated deadline from the new renewal instant as the one it
	// already had. That is still a successful renewal, not a failing one.
	equalProgress := renewByEstimate(s.policy) && err == nil && !reportConflict &&
		exp.After(now.Add(RefreshReserve)) && exp.Equal(prevExpiry)
	noProgress := err == nil && !reportConflict &&
		exp.After(now.Add(RefreshReserve)) && !exp.After(prevExpiry) && !equalProgress
	success := err == nil && exp.After(now.Add(RefreshReserve)) && (exp.After(prevExpiry) || equalProgress)
	// A confirmation may not move a failed or no-progress renewal later than
	// the previous usable deadline or a shorter verified observation.
	confirmCeiling := prevExpiry
	if err == nil && !reportConflict && exp.After(now) && exp.Before(prevExpiry) {
		confirmCeiling = exp
	}
	rejected := false
	switch {
	case reportConflict:
		// A latched contradiction rejects the refresh whatever the plugin did.
		success = false
		rejected = true
		err = selfConflictError()
	case success && hasReport && ctx.Err() != nil:
		// A canceled reporting callback cannot be believed.
		success = false
		rejected = true
		err = selfCanceledError()
	case success && hasReport:
		if !hasPrincipal {
			hasReport = false
		} else if verr := validateSelfReport(name, principal, report); verr != nil {
			// A report that names someone else is an identity failure: the
			// refresh must not be accepted.
			success = false
			rejected = true
			err = verr
		}
	}

	switch {
	case success:
		recovered := false
		var writeErr error
		ran, _ := s.publish(gen, func() error {
			if hasReport && ctx.Err() != nil {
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
			recovered = s.refreshBackoff > 0
			sess.applyExpiry(s.policy, exp, now, basis)
			sess.refreshedAt = now
			s.lastErr = ""
			s.refreshRetryAt = time.Time{}
			s.refreshBackoff = 0
			s.expiryDirty = true
			return nil
		})
		if writeErr != nil {
			if delay, sran := c.scheduleRefreshRetry(s, gen, c.clock.Now()); sran {
				c.logRefreshFailure(name, writeErr, delay)
			}
		} else if ran && recovered {
			c.opts.Logger.Info("refresh succeeded", "service", name)
		}
	case rejected, CodeOf(err) == CodeBlocked:
		if delay, sran := c.scheduleRefreshRetry(s, gen, c.clock.Now()); sran {
			c.logRefreshFailure(name, refreshLogError(err), delay)
		}
	case errors.Is(err, ErrExpired):
		// The portal's own session check already said the session is dead.
		c.expire(s, gen, expiryCauseConfirmed)
		c.logRefreshFailure(name, refreshLogError(err), 0)
	case noProgress:
		// The portal answered but did not move the verified bound: confirm the
		// session without letting that confirmation extend it, and back off
		// without advancing the success time.
		failErr := refreshLogError(nil)
		expired, _ := c.confirmExpiryWithin(c.workCtx, s, sess, gen, confirmCeiling)
		if expired {
			c.logRefreshFailure(name, failErr, 0)
		} else if delay, ran := c.scheduleRefreshRetry(s, gen, c.clock.Now()); ran {
			c.logRefreshFailure(name, failErr, delay)
		}
	case err == nil:
		// The portal answered with a bound inside the reserve or without enough
		// time to run an operation. Ask the session check whether the session
		// is dead and back off either way, keeping the earlier bound.
		failErr := refreshLogError(nil)
		expired, _ := c.confirmExpiryWithin(c.workCtx, s, sess, gen, confirmCeiling)
		if expired {
			c.logRefreshFailure(name, failErr, 0)
		} else if delay, ran := c.scheduleRefreshRetry(s, gen, c.clock.Now()); ran {
			c.logRefreshFailure(name, failErr, delay)
		}
	default:
		// Every other answer is a failure. The portal's own session check is the
		// authority on whether the session is really dead; a check that cannot
		// tell leaves the session to the retry and to the clock expiry. The check
		// may take time of its own, so the retry delay starts after it.
		failErr := refreshLogError(err)
		// A failed renewal never proves an extension: the confirmation may keep
		// a shorter verified bound but must not move the previous usable deadline
		// later. An ErrMaybeExpired refusal keeps its separate ordinary
		// confirmation behaviour.
		var ceiling time.Time
		if !errors.Is(err, ErrMaybeExpired) {
			ceiling = confirmCeiling
		}
		// The refresh has its own timeout and it may be the very thing that
		// expired: the session check gets a fresh one from the work context.
		expired, _ := c.confirmExpiryWithin(c.workCtx, s, sess, gen, ceiling)
		if expired {
			c.logRefreshFailure(name, failErr, 0)
		} else if delay, ran := c.scheduleRefreshRetry(s, gen, c.clock.Now()); ran {
			c.logRefreshFailure(name, failErr, delay)
		}
	}
	c.persist(s, sess, gen)
}

// probe performs one Probe maintenance check: the portal's own session check
// (Liveness) on the declared interval, with no renewal claim. A live answer
// updates the verified expiry and clears the retry backoff while leaving the
// success time alone; a confirmed expiry ends the session; any other failure
// keeps the previous bound, backs off and counts as an unsettled check.
func (c *Core) probe(s *svc, sess *session, gen uint64) {
	if s == nil || s.def == nil || sess == nil {
		return
	}
	if maintenanceMode(s.policy) != Probe {
		return
	}
	name := s.def.Name()
	ctx, cancel := context.WithTimeout(c.workCtx, RequestTimeout)
	defer cancel()

	principal, hasPrincipal := s.selfPrincipal()
	closed := &atomic.Bool{}
	cl := &client{sess: sess, def: s.def, closed: closed}
	exp, err := func() (time.Time, error) {
		defer closed.Store(true)
		return sessionCheck(ctx, s.def, cl)
	}()
	report, hasReport, reportConflict := cl.takeSelf()
	now := c.clock.Now()
	s.mu.Lock()
	staleEstimate := estimateExhausted(s.policy, sess, now)
	s.mu.Unlock()
	if staleEstimate {
		c.expire(s, gen, expiryCauseEstimate)
		c.persist(s, sess, gen)
		return
	}

	rejected := false
	if err == nil {
		switch {
		case reportConflict:
			err = selfConflictError()
			rejected = true
		case hasReport && ctx.Err() != nil:
			err = selfCanceledError()
			rejected = true
		case hasReport:
			if !hasPrincipal {
				hasReport = false
			} else if verr := validateSelfReport(name, principal, report); verr != nil {
				err = verr
				rejected = true
			}
		}
	}
	basis := ""
	if err == nil {
		effective, effectiveBasis, expErr := effectiveExpiry(s.policy, sess.binding, exp, sess.authAt, now)
		if expErr != nil {
			err = expErr
		} else if !effective.After(now) {
			// The reported deadline has run out.
			c.expire(s, gen, expiryCauseDeadline)
			c.persist(s, sess, gen)
			return
		} else {
			exp = effective
			basis = effectiveBasis
		}
	}
	if err == nil {
		var writeErr error
		_, _ = s.publish(gen, func() error {
			if hasReport && ctx.Err() != nil {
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
			sess.applyExpiry(s.policy, exp, now, basis)
			sess.unsettledCheckPrev = time.Time{}
			sess.unsettledCheckLast = time.Time{}
			s.expiryDirty = true
			s.lastErr = ""
			s.refreshRetryAt = time.Time{}
			s.refreshBackoff = 0
			return nil
		})
		if writeErr != nil {
			if delay, ran := c.scheduleRefreshRetry(s, gen, c.clock.Now()); ran {
				c.logRefreshFailure(name, writeErr, delay)
			}
		}
		c.persist(s, sess, gen)
		return
	}
	if errors.Is(err, ErrExpired) {
		c.expire(s, gen, expiryCauseConfirmed)
		c.logRefreshFailure(name, refreshLogError(err), 0)
		c.persist(s, sess, gen)
		return
	}
	failErr := refreshLogError(err)
	if !rejected && CodeOf(err) != CodeBlocked {
		if c.noteUnsettledCheck(s, sess, gen, c.clock.Now()) {
			if c.expire(s, gen, expiryCauseUnsettled) {
				c.logUnsettledExpired(name)
			}
			c.persist(s, sess, gen)
			return
		}
	}
	if delay, ran := c.scheduleRefreshRetry(s, gen, c.clock.Now()); ran {
		c.logRefreshFailure(name, failErr, delay)
	}
	c.persist(s, sess, gen)
}

// refreshLogError turns a failed refresh into the error the log line carries:
// its code and our own fixed text, never a wrapper with foreign text.
func refreshLogError(err error) error {
	if err == nil {
		return Errf(CodeUpstream, "the refresh did not extend the session")
	}
	return shapeError(err)
}

// logRefreshFailure logs one failed refresh attempt with its code, the delay
// until the next attempt and the error's own safe text.
func (c *Core) logRefreshFailure(service string, err error, retryIn time.Duration) {
	if c == nil || c.opts.Logger == nil {
		return
	}
	if err == nil {
		err = Errf(CodeUpstream, "the refresh did not extend the session")
	}
	// The diagnostic carries only a known code and one of our fixed messages,
	// never a plugin string or portal text.
	err = shapeError(err)
	code := CodeOf(err)
	if code == "" {
		code = CodeUpstream
	}
	c.opts.Logger.Warn("refresh failed",
		"service", service,
		"code", string(code),
		"retry_in", retryIn,
		"error", err.Error())
}

// refreshCheck calls the plugin's own refresh with a panic of the plugin
// contained: a fault in a plugin must not kill the worker. The attempt is then
// an ordinary upstream failure, so it is retried and its state is written like
// any other failed one.
func refreshCheck(ctx context.Context, refresher Refresher, cl Client) (exp time.Time, err error) {
	defer func() {
		if r := recover(); r != nil {
			exp, err = time.Time{}, Errf(CodeUpstream, "could not refresh the session")
		}
	}()
	return refresher.Refresh(ctx, cl)
}

// scheduleRefreshRetry puts a failed refresh off until its next attempt and
// returns the delay it used and whether the session was still the live one. It
// runs through publish, so work started for a session that has since been
// replaced schedules nothing.
func (c *Core) scheduleRefreshRetry(s *svc, gen uint64, now time.Time) (time.Duration, bool) {
	var delay time.Duration
	ran, _ := s.publish(gen, func() error {
		if s.sess != nil && s.sess.expiryBasis == expiryBasisCapped &&
			maintenanceMode(s.policy) == Renew {
			// An absolute cap controls a Renew deadline: a renewal cannot move
			// it, so rearming a retry would only make the worker select a
			// refresh that immediately returns and starve queued operations.
			// A capped Probe session still retries its liveness check and
			// counts unsettled answers like any other Probe failure.
			s.refreshBackoff = 0
			s.refreshRetryAt = time.Time{}
			s.sess.nextRefreshAt = time.Time{}
			s.sess.nextRefreshSet = false
			return nil
		}
		s.refreshBackoff = backoff(s.refreshBackoff)
		delay = s.refreshBackoff
		s.refreshRetryAt = now.Add(delay)
		if s.sess != nil {
			// A retry after a failure is due at refreshRetryAt, not at the
			// next maintenance moment an alive session check may have set.
			s.sess.nextRefreshAt = s.refreshRetryAt
			s.sess.nextRefreshSet = true
		}
		s.lastErr = CodeUpstream
		return nil
	})
	return delay, ran
}

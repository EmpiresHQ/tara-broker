package tara

import (
	"context"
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

// refresh extends the session on the portal and records the verified expiry. It
// is the worker's work, so the state mutex is not held: everything it changes
// goes through publish with the session's generation. An answer that gives the
// session no more time than it needs is a failure, not a success, and a session
// the portal declares dead is ended here and nowhere else.
func (c *Core) refresh(s *svc, sess *session, gen uint64) {
	if s == nil || s.def == nil || s.refresh == nil || sess == nil {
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

	// A verified expiry inside the reserve is still a real observation: keep the
	// shorter bound even if the confirmation or the renewal later fails. An
	// elapsed verified expiry ends the session at once.
	if err == nil && !reportConflict && !exp.After(now.Add(RefreshReserve)) {
		if !exp.After(now) {
			c.expire(s, gen, "expired")
			return
		}
		_, _ = s.publish(gen, func() error {
			if s.sess != sess || s.state != StateConnected {
				return nil
			}
			sess.applyExpiry(s.policy, exp, now, basis)
			s.expiryDirty = true
			return nil
		})
	}

	success := err == nil && exp.After(now.Add(RefreshReserve))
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
	default:
		// Every other answer is a failure. The portal's own session check is the
		// authority on whether the session is really dead; a check that cannot
		// tell leaves the session to the retry and to the clock expiry. The check
		// may take time of its own, so the retry delay starts after it.
		failErr := refreshLogError(err)
		// The refresh has its own timeout and it may be the very thing that
		// expired: the session check gets a fresh one from the work context.
		expired, _ := c.confirmExpiry(c.workCtx, s, sess, gen)
		if expired {
			c.logRefreshFailure(name, failErr, 0)
		} else if delay, ran := c.scheduleRefreshRetry(s, gen, c.clock.Now()); ran {
			c.logRefreshFailure(name, failErr, delay)
		}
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
		s.refreshBackoff = backoff(s.refreshBackoff)
		delay = s.refreshBackoff
		s.refreshRetryAt = now.Add(delay)
		if s.sess != nil {
			// A retry after a failure is due at refreshRetryAt, not at the
			// next refresh moment an alive session check may have set.
			s.sess.nextRefreshAt = time.Time{}
		}
		s.lastErr = CodeUpstream
		return nil
	})
	return delay, ran
}

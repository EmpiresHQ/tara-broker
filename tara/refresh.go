package tara

import (
	"context"
	"errors"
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
	if s == nil || s.def == nil || sess == nil {
		return
	}
	// One request of the plugin, which is one or two requests of the portal: it
	// gets its own deadline, so that a portal that does not answer cannot hold
	// the worker.
	ctx, cancel := context.WithTimeout(c.workCtx, RequestTimeout)
	defer cancel()

	cl := &client{sess: sess, def: s.def}
	exp, err := refreshCheck(ctx, s.def, cl)
	now := c.clock.Now()

	switch {
	case err == nil && exp.After(now.Add(RefreshReserve)):
		_, _ = s.publish(gen, func() error {
			sess.setExpiry(exp, now)
			sess.refreshedAt = now
			s.lastErr = ""
			s.refreshRetryAt = time.Time{}
			s.refreshBackoff = 0
			s.expiryDirty = true
			return nil
		})
	case errors.Is(err, ErrExpired) || errors.Is(err, ErrMaybeExpired):
		// The portal refused to extend the session. Only its own session check
		// says whether that is the end: a dead session is ended, a live one is
		// tried again later, because the extension is still unconfirmed. The
		// check may take time of its own, so the delay starts after it.
		if expired, _ := c.confirmExpiry(ctx, s, sess, gen); !expired {
			c.scheduleRefreshRetry(s, gen, c.clock.Now())
		}
	default:
		// Every other answer, including a success that did not really extend the
		// session and a plugin that panicked, is a failure: the session is kept
		// and the attempt is retried.
		c.scheduleRefreshRetry(s, gen, now)
	}
	c.persist(s, sess, gen)
}

// refreshCheck calls the plugin's own refresh with a panic of the plugin
// contained: a fault in a plugin must not kill the worker. The attempt is then
// an ordinary upstream failure, so it is retried and its state is written like
// any other failed one.
func refreshCheck(ctx context.Context, def Service, cl Client) (exp time.Time, err error) {
	defer func() {
		if r := recover(); r != nil {
			exp, err = time.Time{}, Errf(CodeUpstream, "could not refresh the session")
		}
	}()
	return def.Refresh(ctx, cl)
}

// scheduleRefreshRetry puts a failed refresh off until its next attempt. It runs
// through publish, so work started for a session that has since been replaced
// schedules nothing.
func (c *Core) scheduleRefreshRetry(s *svc, gen uint64, now time.Time) {
	_, _ = s.publish(gen, func() error {
		s.refreshBackoff = backoff(s.refreshBackoff)
		s.refreshRetryAt = now.Add(s.refreshBackoff)
		s.lastErr = CodeUpstream
		return nil
	})
}

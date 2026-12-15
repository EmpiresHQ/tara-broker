package tara

import (
	"context"
	"errors"
	"time"
)

// expire ends a session the portal has declared dead. The verdict is the
// portal's, so it is taken as it is: the session is forgotten at once, its row
// is removed and every operation that waited for it is answered. A row that
// cannot be removed does not keep a dead session alive; the storage failure is
// recorded instead.
func (c *Core) expire(s *svc, gen uint64, reason string) bool {
	if s == nil || s.def == nil {
		return false
	}
	name := s.def.Name()
	dead := Errf(CodeNotConnected, "session expired")
	var waiters []chan error

	ran, _ := s.publish(gen, func() error {
		if err := c.opts.Store.DeleteSession(name); err != nil {
			s.lastErr = CodeStorage
		}
		s.gen++
		s.sess = nil
		s.state = StateNotConnected
		s.reason = reason
		s.needRecover = false
		s.needDiscover = false
		s.refreshRetryAt = time.Time{}
		s.refreshBackoff = 0
		s.recoverRetryAt = time.Time{}
		s.recoverBackoff = 0
		s.expiryDirty = false
		s.cookiesDirty = false
		s.unsettledDirty = false
		s.persistRetryAt = time.Time{}
		s.failPending(dead)
		waiters = s.discoverWaiters
		s.discoverWaiters = nil
		return nil
	})
	if !ran {
		// The session this verdict is about is no longer the live one.
		return false
	}
	for _, ch := range waiters {
		select {
		case ch <- dead:
		default:
		}
	}
	s.signal()
	return true
}

// confirmExpiry asks the portal's own session check what a refusal meant: a
// dead session ends here, a live one only has its expiry read again. Anything
// else leaves the session alone and is our upstream failure, because a check
// that could not be read proves nothing either way.
func (c *Core) confirmExpiry(ctx context.Context, s *svc, sess *session, gen uint64) (expired bool, err error) {
	switch {
	case s == nil || s.def == nil:
		return false, Errf(CodeBadRequest, "service is missing")
	case sess == nil:
		return false, Errf(CodeNotConnected, "session is missing")
	case ctx == nil:
		return false, Errf(CodeBadRequest, "context is nil")
	}

	cl := &client{sess: sess, def: s.def}
	// The check is one request, not what is left of the session: it must not
	// hold the worker for the whole operation budget.
	checkCtx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	exp, err := sessionCheck(checkCtx, s.def, cl)
	switch {
	case errors.Is(err, ErrExpired):
		c.expire(s, gen, "expired")
		return true, nil
	case err == nil:
		now := c.clock.Now()
		// The check is a verified expiry and nothing else: it does not refresh
		// the session, so refreshedAt stays as it was. The write waits for the
		// persist that follows every piece of work.
		_, _ = s.publish(gen, func() error {
			sess.setExpiry(exp, now)
			s.expiryDirty = true
			return nil
		})
		return false, nil
	default:
		return false, Errf(CodeUpstream, "could not check the session")
	}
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
	if !errors.Is(err, ErrMaybeExpired) && !errors.Is(err, ErrExpired) {
		return err
	}
	expired, cerr := c.confirmExpiry(ctx, s, sess, gen)
	switch {
	case expired:
		return Errf(CodeNotConnected, "session expired")
	case cerr != nil:
		return cerr
	default:
		return Errf(CodeResourceDenied, "the portal refused this request")
	}
}

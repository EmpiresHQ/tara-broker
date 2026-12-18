package tara

import (
	"context"
	"time"
)

// The unsettled flag marks a session whose identity is not known for sure: an
// identity switch was sent and its outcome never came back. While it is set no
// operation returns data, every operation checks again who the session resolved
// to when its handler finished, and the flag keeps its place in the store until
// the window of doubt is over (contracts section 2, UnsettledWindow).

// markUnsettled flags the session at once in memory and, as soon as the store
// lets it, on disk. It runs through publish, so work started for a session that
// has since been replaced flags nothing.
func (c *Core) markUnsettled(s *svc, sess *session, gen uint64) {
	if s == nil || sess == nil {
		return
	}
	now := c.clock.Now()
	ran, _ := s.publish(gen, func() error {
		sess.unsettledSince = now
		s.unsettledDirty = true
		return nil
	})
	if !ran {
		return
	}
	// A write that fails leaves the flag dirty: the worker retries it, and rule 9
	// keeps data from being returned until it succeeds.
	c.persist(s, sess, gen)
}

// endUnsettledCall re-checks the identity of an operation that ran while the
// session was flagged: a switch whose outcome was unknown may have landed
// while the handler was working. A result is only returned when the session
// still resolves to the identity the operation started as. The flag is cleared
// once it has stood for the whole window of doubt.
func (c *Core) endUnsettledCall(ctx context.Context, s *svc, sess *session, gen uint64, subject Actor, value any) (result any, err error) {
	// A plugin that panics while being read is a fault of ours to contain: the
	// worker must not die of it, the result is dropped, and the flag stays, so
	// that no data leaves an operation whose identity could not be confirmed.
	defer func() {
		if r := recover(); r != nil {
			result = nil
			err = Errf(CodeUpstream, "internal error")
		}
	}()

	cl, closeClient := newCallbackClient(ctx, sess, s.def)
	end, err := func() (Actor, error) {
		defer closeClient()
		return s.ident.Current(ctx, cl)
	}()
	if err != nil {
		// An expiry sentinel, a timeout and a storage failure are recognised by
		// the core itself a task later; the result goes either way.
		if passed := identityErr(err); passThroughRead(passed) {
			return nil, passed
		}
		return nil, Errf(CodeUpstream, "identity changed during the call")
	}
	if !s.currentSession(sess, gen) {
		return nil, Errf(CodeNotConnected, "session changed")
	}
	if end.ID != subject.ID {
		// The flag stays: we still do not know what the session is doing.
		return nil, Errf(CodeUpstream, "identity changed during the call")
	}

	now := c.clock.Now()
	_, _ = s.publish(gen, func() error {
		if !sess.unsettledSince.IsZero() && now.Sub(sess.unsettledSince) >= UnsettledWindow {
			sess.unsettledSince = time.Time{}
			s.unsettledDirty = true
		}
		return nil
	})
	return value, nil
}

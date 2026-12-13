package tara

import "time"

// persist writes what is in memory but not yet stored: the cookies when the
// jar is dirty or cookiesDirty is set, the expiry (expiryDirty) and the
// unsettled flag (unsettledDirty). It runs through publish, so work started for
// a session that has since been replaced stores nothing.
//
// A write that succeeds clears its flag, and the jar's; one that fails keeps it
// and schedules the retry the worker performs. It reports whether everything is
// saved now.
func (c *Core) persist(s *svc, sess *session, gen uint64) (clean bool) {
	if sess == nil {
		return true
	}
	name := s.def.Name()
	now := c.clock.Now()
	clean = true

	ran, _ := s.publish(gen, func() error {
		if s.cookiesDirty || sess.jar.Dirty() {
			if err := c.opts.Store.UpdateCookies(name, sess.jar.Snapshot()); err != nil {
				s.cookiesDirty = true
				clean = false
			} else {
				s.cookiesDirty = false
				sess.jar.ClearDirty()
			}
		}
		if s.expiryDirty {
			if err := c.opts.Store.UpdateExpiry(name, sess.expiresAt.Unix(), sess.refreshedAt.Unix()); err != nil {
				s.expiryDirty = true
				clean = false
			} else {
				s.expiryDirty = false
			}
		}
		if s.unsettledDirty {
			if err := c.opts.Store.SetUnsettled(name, unsettledSeconds(sess.unsettledSince)); err != nil {
				s.unsettledDirty = true
				clean = false
			} else {
				s.unsettledDirty = false
			}
		}
		if clean {
			s.persistRetryAt = time.Time{}
		} else {
			s.persistRetryAt = now.Add(RetryMin)
		}
		return nil
	})
	if !ran {
		// The session was replaced: there is nothing of it left to store.
		return true
	}
	return clean
}

// unsettledSeconds turns the unsettled flag into the value the store keeps: 0
// clears it.
func unsettledSeconds(since time.Time) int64 {
	if since.IsZero() {
		return 0
	}
	return since.Unix()
}

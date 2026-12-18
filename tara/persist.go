package tara

import (
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
)

// persist writes what is in memory but not yet stored: the cookies when the
// jar is dirty or cookiesDirty is set, the expiry (expiryDirty), the unsettled
// flag (unsettledDirty) and the refresh time, as one coherent snapshot through
// UpdateSessionState. It runs through publish, so work started for a session
// that has since been replaced stores nothing.
//
// A write that succeeds clears its flags, and the jar's; one that fails keeps
// them all and schedules the retry the worker performs. It reports whether
// everything is saved now.
func (c *Core) persist(s *svc, sess *session, gen uint64) (clean bool) {
	if sess == nil {
		return true
	}
	name := s.def.Name()
	now := c.clock.Now()
	clean = true

	ran, _ := s.publish(gen, func() error {
		if !s.cookiesDirty && !sess.jar.Dirty() && !s.expiryDirty && !s.unsettledDirty {
			s.persistRetryAt = time.Time{}
			return nil
		}
		if now.Before(s.persistRetryAt) {
			// The failed snapshot is still waiting for its bounded retry:
			// do not retry early, do not move its deadline, and report the
			// state as unsaved so operations remain blocked until it commits.
			clean = false
			return nil
		}
		row := store.Session{
			Service:        name,
			UserAgent:      sess.userAgent,
			Cookies:        sess.jar.Snapshot(),
			ExpiresAt:      sess.expiresAt.Unix(),
			RefreshedAt:    sess.refreshedAt.Unix(),
			UnsettledSince: unsettledSeconds(sess.unsettledSince),
		}
		if err := c.opts.Store.UpdateSessionState(row); err != nil {
			if sess.jar.Dirty() {
				s.cookiesDirty = true
			}
			clean = false
			s.persistRetryAt = now.Add(RetryMin)
			return nil
		}
		s.cookiesDirty = false
		s.expiryDirty = false
		s.unsettledDirty = false
		sess.jar.ClearDirty()
		s.persistRetryAt = time.Time{}
		clean = true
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

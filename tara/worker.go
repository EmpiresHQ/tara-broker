package tara

import "time"

// setExpiry records a verified expiry and decides when to refresh next: at
// exp - RefreshMargin, but never earlier than now + RetryMin, so that a portal
// with a very short lifetime cannot make the worker refresh in a loop.
func (sess *session) setExpiry(exp, now time.Time) {
	sess.expiresAt = exp
	next := exp.Add(-RefreshMargin)
	if earliest := now.Add(RetryMin); next.Before(earliest) {
		next = earliest
	}
	sess.nextRefreshAt = next
}

// next decides what the worker does now. It runs with s.mu held, so it must
// not block: for actJob it takes the oldest job out of pending and makes it the
// running one, which is also what keeps the queue bounded.
func (c *Core) next(s *svc, now time.Time) (a action, j *job, wait time.Duration) {
	if s.closing && s.running == nil {
		s.failPending(Errf(CodeNotConnected, "shutting down"))
		return actExit, nil, 0
	}
	if s.state == StateConnected && len(s.pending) > 0 {
		j = s.pending[0]
		s.pending[0] = nil // let the job be collected while it runs
		s.pending = s.pending[1:]
		s.running = j
		return actJob, j, 0
	}
	// wait == 0: wait until the worker is woken, with no timer at all.
	return actWait, nil, 0
}

// worker is one service's worker. Everything that touches the service's
// session happens here, one thing at a time: it decides what to do with the
// state mutex held, then does it without the mutex.
func (c *Core) worker(s *svc) {
	defer c.wg.Done()
	for {
		if c.workCtx.Err() != nil { // the grace period is over
			s.mu.Lock()
			s.failPending(Errf(CodeNotConnected, "shutting down"))
			s.mu.Unlock()
			return
		}
		now := c.clock.Now()
		s.mu.Lock()
		a, j, wait := c.next(s, now)
		s.mu.Unlock()
		switch a {
		case actExit:
			return
		case actJob:
			c.execute(s, j)
			s.mu.Lock()
			s.running = nil
			s.mu.Unlock()
		case actWait:
			var timer <-chan time.Time // nil: never fires
			if wait > 0 {
				timer = c.clock.After(wait)
			}
			select {
			case <-s.wake:
			case <-timer:
			case <-c.workCtx.Done():
			}
		}
	}
}

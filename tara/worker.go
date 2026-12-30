package tara

import (
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
)

// actExpire ends a connected session whose lifetime has run out. It has no
// action number of its own in svc.go; its priority is the order of checks in
// next, before actRefresh.
const actExpire action = actJob + 1

// actCare runs one actor check of the background care change-detection pass.
// It is the lowest-priority action: expiry, recovery, persistence, refresh,
// discovery and queued operations all come first, and it has its own slot
// distinct from actExpire.
const actCare action = actJob + 2

// actProbe runs one Probe maintenance check: the portal's own session check on
// its declared interval, never a renewal.
const actProbe action = actJob + 3

// actCardCheck runs one assistant card session check on the worker, serialized
// with refresh, recovery and queued operations.
const actCardCheck action = actJob + 4

// setExpiry records a verified expiry with the legacy refresh margin and
// decides when to refresh next: at exp - RefreshMargin, but never earlier than
// now + RetryMin, so that a portal with a very short lifetime cannot make the
// worker refresh in a loop.
func (sess *session) setExpiry(exp, now time.Time) {
	sess.expiryBasis = ""
	sess.setExpiryWithMargin(exp, now, RefreshMargin)
}

// setExpiryWithMargin records exp and the next refresh moment exp-margin,
// floored at now+RetryMin.
func (sess *session) setExpiryWithMargin(exp, now time.Time, margin time.Duration) {
	sess.expiresAt = exp
	next := exp.Add(-margin)
	if earliest := now.Add(RetryMin); next.Before(earliest) {
		next = earliest
	}
	sess.nextRefreshAt = next
	sess.nextRefreshSet = true
}

// applyExpiry records the effective deadline and its basis and schedules the
// maintenance action of the policy's mode: renewal for Renew, liveness for
// Probe, nothing for Passive, and none when an absolute cap controls the
// deadline.
func (sess *session) applyExpiry(p *Policy, exp, now time.Time, basis string) {
	sess.expiresAt = exp
	sess.expiryBasis = basis
	sess.scheduleMaintenance(p, exp, now, basis)
}

// next decides what the worker does now, in the priority order of the plan. It
// runs with s.mu held, so it must not block: for actJob it takes the oldest job
// out of pending and makes it the running one, which is also what keeps the
// queue bounded.
func (c *Core) next(s *svc, now time.Time) (a action, j *job, wait time.Duration) {
	if s.closing && s.running == nil {
		s.failPending(Errf(CodeNotConnected, "shutting down"))
		return actExit, nil, 0
	}
	if c.locked() {
		s.failPending(Errf(CodeNotConnected, "%s", store.LockedMessage))
		s.failStoredChecksLocked(Errf(CodeNotConnected, "%s", store.LockedMessage))
		return actWait, nil, 0
	}
	// Expiry keeps priority even while a snapshot is unsaved: a session past its
	// lifetime is dropped rather than kept alive by a persistence retry. A
	// Renew-by-estimate portal renews at its estimated deadline, so a renewal
	// that is due at that same instant goes first on a clean session; unsaved
	// state still expires at the bound rather than renewing over it.
	if s.state == StateConnected && s.sess != nil && !now.Before(s.sess.expiresAt) {
		if renewByEstimate(s.policy) && s.refresh != nil && !s.dirtyLocked() &&
			s.sess.nextRefreshSet && !now.Before(s.sess.nextRefreshAt) && !now.Before(s.refreshRetryAt) {
			return actRefresh, nil, 0
		}
		return actExpire, nil, 0
	}
	// While a dirty snapshot awaits its bounded retry, no portal work may run on
	// unsaved session state: only expiry (above), the due persistence action,
	// and queued operations are allowed. Queued operations enter execute, which
	// refuses them with a storage failure before any portal call because their
	// own persist check sees the unsaved snapshot and the retry gate.
	if s.sess != nil && s.dirtyLocked() {
		if !now.Before(s.persistRetryAt) {
			return actPersist, nil, 0
		}
		if s.state == StateConnected && len(s.pending) > 0 {
			j = s.pending[0]
			s.pending[0] = nil
			s.pending = s.pending[1:]
			s.running = j
			return actJob, j, 0
		}
		return actWait, nil, c.waitUntil(s, now)
	}
	if s.state == StateRecovering && s.needRecover && s.sess != nil && !now.Before(s.recoverRetryAt) {
		return actRecover, nil, 0
	}
	if s.state == StateConnected && s.sess != nil && s.sess.nextRefreshSet &&
		!now.Before(s.sess.nextRefreshAt) && !now.Before(s.refreshRetryAt) {
		switch maintenanceMode(s.policy) {
		case Renew:
			if s.refresh != nil {
				return actRefresh, nil, 0
			}
		case Probe:
			return actProbe, nil, 0
		}
	}
	if s.state == StateConnected && s.sess != nil && s.needDiscover {
		return actDiscover, nil, 0
	}
	if s.state == StateConnected && len(s.pending) > 0 {
		j = s.pending[0]
		s.pending[0] = nil // let the job be collected while it runs
		s.pending = s.pending[1:]
		s.running = j
		return actJob, j, 0
	}
	if s.cardCheckCurrent == nil && len(s.cardChecks) > 0 {
		s.cardCheckCurrent = s.cardChecks[0]
		s.cardChecks = s.cardChecks[1:]
		return actCardCheck, nil, 0
	}
	if s.state == StateConnected && s.sess != nil &&
		c.careSourceFor(s) && s.careDueLocked(now) {
		return actCare, nil, 0
	}
	return actWait, nil, c.waitUntil(s, now)
}

// dirtyLocked reports whether what is in memory is not in the store yet. Call it
// with s.mu held.
func (s *svc) dirtyLocked() bool {
	if s.sess != nil && s.sess.jar != nil && s.sess.jar.Dirty() {
		return true
	}
	return s.expiryDirty || s.cookiesDirty || s.unsettledDirty
}

// waitUntil is how long an idle worker may wait: the earliest moment one of the
// actions of next can become due. Zero means "until woken". Call it with s.mu
// held, after next has decided that nothing is due now, so a positive wait is
// never needed where a condition is already true: that would spin.
func (c *Core) waitUntil(s *svc, now time.Time) time.Duration {
	var wait time.Duration
	consider := func(at time.Time) {
		if !at.After(now) {
			return
		}
		if d := at.Sub(now); wait == 0 || d < wait {
			wait = d
		}
	}
	if s.state == StateConnected && s.sess != nil {
		// The clock must wake the worker at the expiry even when the next
		// refresh is far away behind a long retry backoff.
		consider(s.sess.expiresAt)
		// A maintenance action needs both the session's own moment and the
		// retry gate, so the later of the two is when it can happen. A session
		// with no scheduled maintenance (Passive, or a controlling cap) has no
		// maintenance timer to wait for at all.
		if s.sess.nextRefreshSet {
			gate := s.sess.nextRefreshAt
			if s.refreshRetryAt.After(gate) {
				gate = s.refreshRetryAt
			}
			consider(gate)
		}
		if c.careSourceFor(s) && !s.careDue.IsZero() {
			consider(s.careDue)
		}
	}
	if s.state == StateRecovering && s.needRecover {
		consider(s.recoverRetryAt)
	}
	if s.sess != nil && s.dirtyLocked() {
		consider(s.persistRetryAt)
	}
	return wait
}

// workSnapshot is what one pass of the worker acts on, taken in the same locked
// section as the decision it belongs to: the session and the generation it was
// decided for, and — for a discovery — the principal and the callers waiting for
// it. The worker never reads these fields after unlocking, so work started for
// a session that has since been replaced cannot reach the new one.
type workSnapshot struct {
	sess      *session
	gen       uint64
	principal Actor
	waiters   []chan error // Rediscover callers this discovery answers
	reset     bool         // a caller asked for the refusals to be cleared
	check     *storedCheckReq
}

// snapshot collects the work of one pass. Call it with s.mu held, right after
// next; only a discovery needs more than the session and the generation.
func (s *svc) snapshot(a action) workSnapshot {
	snap := workSnapshot{sess: s.sess, gen: s.gen}
	if a == actCardCheck {
		snap.check = s.cardCheckCurrent
		return snap
	}
	if a != actDiscover {
		return snap
	}
	if s.principal != nil {
		snap.principal = *s.principal
	}
	// The waiting callers are answered by this discovery, and the flag is
	// cleared here so that the worker does not come back to it in a loop.
	snap.waiters = s.discoverWaiters
	s.discoverWaiters = nil
	s.needDiscover = false
	snap.reset = len(snap.waiters) > 0
	return snap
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
			s.failStoredChecksLocked(Errf(CodeUpstream, "could not check the session"))
			if s.cardCheckCurrent != nil {
				s.cardCheckCurrent.cancel()
			}
			s.mu.Unlock()
			return
		}
		now := c.clock.Now()
		s.mu.Lock()
		a, j, wait := c.next(s, now)
		snap := s.snapshot(a)
		// The work of the cases below is given the session and the generation it
		// was decided for, taken in the same locked section as the decision: the
		// worker never reads s.sess itself. Whether the wait about to be entered is
		// a connected one decides whether it is checked for a time jump.
		connected := s.state == StateConnected
		s.mu.Unlock()
		switch a {
		case actExit:
			return
		case actRecover:
			c.recover(s, snap.sess, snap.gen)
		case actPersist:
			c.persist(s, snap.sess, snap.gen)
		case actExpire:
			if c.expire(s, snap.gen, elapsedCause(snap.sess)) {
				c.opts.Logger.Warn("session expired by the clock", "service", s.def.Name())
			}
		case actRefresh:
			c.refresh(s, snap.sess, snap.gen)
		case actProbe:
			c.probe(s, snap.sess, snap.gen)
		case actDiscover:
			// The callers of Rediscover are answered only now, when the work they
			// asked for is over.
			err := c.discover(s, snap.sess, snap.gen, snap.principal, snap.reset)
			c.noteDiscovery(s, snap.gen, err == nil)
			answerAll(snap.waiters, err)
		case actJob:
			c.execute(s, j)
			s.mu.Lock()
			s.running = nil
			s.mu.Unlock()
		case actCardCheck:
			res := c.runStoredCheck(s, snap.check)
			s.mu.Lock()
			if s.cardCheckCurrent == snap.check {
				s.cardCheckCurrent = nil
			}
			s.mu.Unlock()
			answerStoredCheck(snap.check, res)
		case actCare:
			c.careTurn(s, snap.gen)
		case actWait:
			var timer <-chan time.Time // nil: never fires
			before := c.clock.Now()
			if wait > 0 {
				timer = timerFrom(c.clock, now, wait)
			}
			select {
			case <-s.wake:
			case <-timer:
			case <-c.workCtx.Done():
			}
			// Clock.Now has no monotonic reading, so how long the machine was
			// suspended is in the gap between the two readings: a timed wait of a
			// connected session that took far longer than it asked for means the
			// session has to be checked before anything else uses it.
			if wait > 0 && connected {
				if gap := c.clock.Now().Sub(before); gap > wait+TimeJump {
					c.timeJump(s, snap.gen)
				}
			}
		}
	}
}

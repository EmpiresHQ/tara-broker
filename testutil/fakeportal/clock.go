// Package fakeportal is an in-memory stand-in for a state portal, TARA and
// GovSSO, and a fake clock. Tests only.
package fakeportal

import (
	"sync"
	"testing"
	"time"
)

// WaitLimit bounds real-time waits in tests. It only catches a hang; a
// passing test must never depend on it, even on a busy machine under -race.
const WaitLimit = 30 * time.Second

// FakeClock is a clock that only moves when Advance is called. Every method is
// safe for concurrent use.
type FakeClock struct {
	mu      sync.Mutex
	now     time.Time
	waiters []*clockWaiter
	changed chan struct{} // closed and cleared whenever a waiter is added
}

// clockWaiter is one timer still waiting for its time to come.
type clockWaiter struct {
	at    time.Time
	armed time.Time // what the clock read when the timer was set
	ch    chan time.Time
}

// NewFakeClock returns a FakeClock that reads start.
func NewFakeClock(start time.Time) *FakeClock {
	// Round(0) drops the monotonic reading, so that differences show a suspend.
	return &FakeClock{now: start.Round(0)}
}

// Now returns the clock's current time.
func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// After returns a buffered channel (capacity 1). d <= 0: the value is already in it.
func (c *FakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	return c.armLocked(c.now.Add(d))
}

// At is After for a moment instead of a duration: a goroutine that read the
// clock before an Advance and sets its timer after it still gets the moment it
// meant. A moment that has come: the value is already in the channel.
func (c *FakeClock) At(at time.Time) <-chan time.Time {
	c.mu.Lock()
	return c.armLocked(at)
}

// armLocked sets a timer. It is called with the mutex held and releases it.
func (c *FakeClock) armLocked(at time.Time) <-chan time.Time {
	ch := make(chan time.Time, 1)
	if !at.After(c.now) {
		now := c.now
		c.mu.Unlock()
		ch <- now
		return ch
	}
	c.waiters = append(c.waiters, &clockWaiter{at: at, armed: c.now, ch: ch})
	if c.changed != nil {
		close(c.changed)
		c.changed = nil
	}
	c.mu.Unlock()

	return ch
}

// ArmedSince reports whether a waiting timer was set when the clock already
// read t or later.
func (c *FakeClock) ArmedSince(t time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, w := range c.waiters {
		if !w.armed.Before(t) {
			return true
		}
	}
	return false
}

// Advance moves the time forward and fires every waiter whose time has come.
func (c *FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	var waiting, due []*clockWaiter
	for _, w := range c.waiters {
		if w.at.After(now) {
			waiting = append(waiting, w)
			continue
		}
		due = append(due, w)
	}
	c.waiters = waiting
	c.mu.Unlock()

	// Each channel has room for one value and is fired once, so this never
	// blocks, whether or not anybody is still listening.
	for _, w := range due {
		w.ch <- w.at
	}
}

// AdvanceUntil advances the clock by step, sleeps 1 ms of real time, and checks
// cond; it repeats until cond is true. After WaitLimit of real time it calls
// t.Fatalf. The total advance is therefore not exact: use it for "this
// eventually happens", never to count timer firings.
func (c *FakeClock) AdvanceUntil(t testing.TB, step time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(WaitLimit)
	for {
		c.Advance(step)
		time.Sleep(time.Millisecond)
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the condition did not become true within the real-time wait limit")
		}
	}
}

// Eventually polls cond every 1 ms of real time without moving the clock.
// After WaitLimit it calls t.Fatalf.
func Eventually(t testing.TB, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(WaitLimit)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the condition did not become true within the real-time wait limit")
		}
		time.Sleep(time.Millisecond)
	}
}

// Never checks for 50 ms of real time that cond stays false, without moving the clock.
func Never(t testing.TB, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(50 * time.Millisecond)
	for time.Now().Before(deadline) {
		if cond() {
			t.Fatal("the condition became true while it had to stay false")
		}
		time.Sleep(time.Millisecond)
	}
}

// HasWaiter reports whether a timer that comes due exactly at the given moment is
// waiting on the clock.
func (c *FakeClock) HasWaiter(at time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, w := range c.waiters {
		if w.at.Equal(at) {
			return true
		}
	}
	return false
}

// WaitWaiters blocks until at least n timers are waiting on the clock. It never
// moves the clock. After WaitLimit of real time it calls t.Fatalf.
func (c *FakeClock) WaitWaiters(t testing.TB, n int) {
	t.Helper()
	var deadline <-chan time.Time // created on the first wait, not before
	for {
		c.mu.Lock()
		if len(c.waiters) >= n {
			c.mu.Unlock()
			return
		}
		if c.changed == nil {
			c.changed = make(chan struct{})
		}
		changed := c.changed
		c.mu.Unlock()

		if deadline == nil {
			deadline = time.After(WaitLimit)
		}
		select {
		case <-changed:
		case <-deadline:
			c.mu.Lock()
			got := len(c.waiters)
			c.mu.Unlock()
			t.Fatalf("the clock has %d pending waiter(s), want at least %d within the real-time wait limit", got, n)
		}
	}
}

// WaitTimer blocks until a timer that fires at from, at to or between them is
// waiting on the clock, and returns the earliest such time. Use it before a
// large Advance: a goroutine that has read the time but not yet set its timer
// would otherwise set it too late by the whole jump. It never moves the clock.
// After 2 s of real time it calls t.Fatalf.
func (c *FakeClock) WaitTimer(t testing.TB, from, to time.Time) time.Time {
	t.Helper()
	var at time.Time
	Eventually(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, w := range c.waiters {
			if w.at.Before(from) || w.at.After(to) {
				continue
			}
			if at.IsZero() || w.at.Before(at) {
				at = w.at
			}
		}
		return !at.IsZero()
	})
	return at
}

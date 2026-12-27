package fakeportal

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// start is a fixed point in time without a monotonic reading, so that every
// comparison in these tests is exact.
var start = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// receive waits for value on ch. It exists so that a timer that never fires
// fails the test with a message instead of blocking the run.
func receive(t *testing.T, ch <-chan time.Time) time.Time {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(500 * time.Millisecond):
		t.Fatal("the timer fired nothing")
		return time.Time{}
	}
}

func TestAfterFiresOnAdvance(t *testing.T) {
	c := NewFakeClock(start)
	ch := c.After(5 * time.Minute)

	// Now has no monotonic reading, so a difference shows a suspend.
	if got := c.Now().String(); strings.Contains(got, "m=") {
		t.Fatalf("Now() = %q carries a monotonic reading", got)
	}
	if got := c.Now(); !got.Equal(start) {
		t.Fatalf("Now() = %v, want %v", got, start)
	}
	// start above has no monotonic part to lose, so a clock built on a reading
	// that has one shows whether it strips it: == compares that part too.
	wall := time.Now()
	if got, want := NewFakeClock(wall).Now(), wall.Round(0); got != want {
		t.Fatalf("NewFakeClock(read from the wall clock).Now() = %v, want %v", got, want)
	}

	select {
	case v := <-ch:
		t.Fatalf("the timer fired before time passed, with %v", v)
	default:
	}

	c.Advance(4*time.Minute + 59*time.Second)
	select {
	case v := <-ch:
		t.Fatalf("the timer fired after 4m59s, with %v", v)
	default:
	}

	c.Advance(time.Second)
	if got, want := receive(t, ch), start.Add(5*time.Minute); !got.Equal(want) {
		t.Fatalf("the timer fired with %v, want %v", got, want)
	}
	if got, want := c.Now(), start.Add(5*time.Minute); !got.Equal(want) {
		t.Fatalf("Now() = %v after the advance, want %v", got, want)
	}

	// A timer fires into a channel with room for one value, so advancing while
	// nobody listens must not block.
	unread := c.After(time.Minute)
	done := make(chan struct{})
	go func() {
		c.Advance(time.Minute)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Advance blocked on a timer that nobody was reading")
	}
	if got, want := receive(t, unread), start.Add(6*time.Minute); !got.Equal(want) {
		t.Fatalf("the unread timer fired with %v, want %v", got, want)
	}
}

func TestAfterZeroFiresAtOnce(t *testing.T) {
	c := NewFakeClock(start)

	for _, d := range []time.Duration{0, -time.Second} {
		ch := c.After(d)
		select {
		case v := <-ch:
			if !v.Equal(start) {
				t.Fatalf("After(%v) fired with %v, want %v", d, v, start)
			}
		default:
			t.Fatalf("After(%v) had not fired at once", d)
		}
	}

	// Firing at once moves no time.
	if got := c.Now(); !got.Equal(start) {
		t.Fatalf("Now() = %v, want %v", got, start)
	}
}

func TestAdvanceFiresOnlyDueWaiters(t *testing.T) {
	c := NewFakeClock(start)
	first := c.After(time.Minute)
	second := c.After(2 * time.Minute)

	c.Advance(time.Minute)
	if got, want := receive(t, first), start.Add(time.Minute); !got.Equal(want) {
		t.Fatalf("the first timer fired with %v, want %v", got, want)
	}
	select {
	case v := <-second:
		t.Fatalf("the second timer fired after one minute, with %v", v)
	default:
	}

	c.Advance(time.Minute)
	if got, want := receive(t, second), start.Add(2*time.Minute); !got.Equal(want) {
		t.Fatalf("the second timer fired with %v, want %v", got, want)
	}
	if got, want := c.Now(), start.Add(2*time.Minute); !got.Equal(want) {
		t.Fatalf("Now() = %v, want %v", got, want)
	}
}

func TestAdvanceUntil(t *testing.T) {
	c := NewFakeClock(start)
	ch := c.After(10 * time.Minute)

	// The waiters are not counted (README rule 8): the predicate looks at the
	// timer without blocking and reports whether it has fired.
	var checks int
	reached := false
	var firedAt time.Time
	c.AdvanceUntil(t, time.Minute, func() bool {
		checks++
		select {
		case firedAt = <-ch:
			reached = true
			return true
		default:
			return false
		}
	})

	if !reached {
		t.Fatal("AdvanceUntil returned before the condition was reached")
	}
	if want := start.Add(10 * time.Minute); !firedAt.Equal(want) {
		t.Fatalf("the timer fired with %v, want %v", firedAt, want)
	}
	// One step of one minute before each check, so the tenth check is the first
	// that can find the timer due.
	if checks < 10 {
		t.Fatalf("the predicate ran %d times, want at least 10", checks)
	}
	if got := c.Now().Sub(start); got < 10*time.Minute {
		t.Fatalf("the clock advanced %v, want at least 10m", got)
	}
}

func TestEventuallyAndNever(t *testing.T) {
	c := NewFakeClock(start)

	var ready atomic.Bool
	go func() {
		time.Sleep(5 * time.Millisecond)
		ready.Store(true)
	}()
	Eventually(t, func() bool { return ready.Load() })
	if !ready.Load() {
		t.Fatal("Eventually returned before the condition was true")
	}
	if got := c.Now(); !got.Equal(start) {
		t.Fatalf("Eventually moved the clock to %v, want %v", got, start)
	}

	ch := c.After(time.Minute)
	var checks int
	began := time.Now()
	// The clock is frozen, so the timer must not fire while Never watches; the
	// predicate looks at it without blocking, and counts its own calls.
	Never(t, func() bool {
		checks++
		select {
		case v := <-ch:
			t.Fatalf("the timer fired with %v while the clock was frozen", v)
			return true
		default:
			return false
		}
	})
	if checks == 0 {
		t.Fatal("Never never called the predicate")
	}
	if elapsed := time.Since(began); elapsed < 50*time.Millisecond {
		t.Fatalf("Never returned after %v, want at least 50ms", elapsed)
	}
	if got := c.Now(); !got.Equal(start) {
		t.Fatalf("Never moved the clock to %v, want %v", got, start)
	}
	// The timer is a live waiter, not a dead channel: it fires once time moves.
	c.Advance(time.Minute)
	if got, want := receive(t, ch), start.Add(time.Minute); !got.Equal(want) {
		t.Fatalf("the held timer fired with %v, want %v", got, want)
	}
}

func TestConcurrentUse(t *testing.T) {
	c := NewFakeClock(start)

	// Register every timer before time starts moving, so that all of them are
	// due at a point the advancing goroutine will pass.
	const n = 200
	chans := make([]<-chan time.Time, n)
	for i := range chans {
		chans[i] = c.After(time.Duration(i+1) * time.Millisecond)
	}

	var readers sync.WaitGroup
	for _, ch := range chans {
		readers.Add(1)
		go func(ch <-chan time.Time) {
			defer readers.Done()
			<-ch
		}(ch)
	}

	var workers sync.WaitGroup
	workers.Add(2)
	go func() {
		defer workers.Done()
		for range n {
			c.Advance(time.Millisecond)
		}
	}()
	go func() {
		defer workers.Done()
		for range n {
			_ = c.Now()
			_ = c.After(0)
		}
	}()

	all := make(chan struct{})
	go func() {
		readers.Wait()
		close(all)
	}()
	select {
	case <-all:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("not every timer fired while the clock was used concurrently")
	}
	workers.Wait()

	if got, want := c.Now(), start.Add(n*time.Millisecond); !got.Equal(want) {
		t.Fatalf("Now() = %v, want %v", got, want)
	}
}

// TestWaitWaitersWaitsForRegistration checks that WaitWaiters blocks until the
// requested number of timers are pending on the clock and never moves the
// clock itself. It is what lets a test wait for a goroutine's timer to be
// registered before advancing time.
func TestWaitWaitersWaitsForRegistration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewFakeClock(start)

		first := c.After(time.Minute)
		c.WaitWaiters(t, 1)
		if got := c.Now(); !got.Equal(start) {
			t.Fatalf("WaitWaiters moved the clock to %v, want %v", got, start)
		}

		done := make(chan struct{})
		go func() {
			c.WaitWaiters(t, 2)
			close(done)
		}()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("WaitWaiters returned while only one waiter existed")
		default:
		}

		second := c.After(time.Minute)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("WaitWaiters did not return after the second waiter was registered")
		}
		if got := c.Now(); !got.Equal(start) {
			t.Fatalf("WaitWaiters moved the clock to %v, want %v", got, start)
		}

		// Both timers are live waiters: time moves and both fire.
		c.Advance(time.Minute)
		select {
		case <-first:
		default:
			t.Fatal("the first waiter did not fire after Advance")
		}
		select {
		case <-second:
		default:
			t.Fatal("the second waiter did not fire after Advance")
		}
	})
}

// TestWaitTimerWaitsForDeadline checks that WaitTimer ignores timers outside
// its window, waits for one inside it and never moves the clock.
func TestWaitTimerWaitsForDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewFakeClock(start)
		c.After(time.Hour)
		c.After(30 * time.Hour)
		go func() {
			time.Sleep(5 * time.Millisecond)
			c.After(24 * time.Hour)
		}()

		want := start.Add(24 * time.Hour)
		if got := c.WaitTimer(t, want.Add(-time.Minute), want); !got.Equal(want) {
			t.Errorf("WaitTimer = %v, want %v", got, want)
		}
		if got := c.Now(); !got.Equal(start) {
			t.Errorf("WaitTimer moved the clock to %v, want %v", got, start)
		}
	})
}

func TestFakeClockHasWaiter(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c := NewFakeClock(start)
	at := start.Add(time.Minute)
	if c.HasWaiter(at) {
		t.Fatal("a clock without timers reports a waiter")
	}
	c.After(time.Minute)
	if !c.HasWaiter(at) {
		t.Fatal("the registered timer is not reported")
	}
	if c.HasWaiter(at.Add(time.Second)) {
		t.Fatal("a timer is reported at a moment it does not come due")
	}
	c.Advance(time.Minute)
	if c.HasWaiter(at) {
		t.Fatal("a fired timer is still reported")
	}
}

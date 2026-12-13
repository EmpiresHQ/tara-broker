package tara

import (
	"context"
	"time"
)

// Close stops admitting operations, fails the queued ones, cancels login
// attempts, waits up to shutdownGrace for running operations, then cancels what
// is left and waits for every goroutine. After Close returns nothing writes to
// the store.
func (c *Core) Close() {
	c.closeOnce.Do(func() {
		shuttingDown := Errf(CodeNotConnected, "shutting down")
		for _, name := range c.order {
			closeAdmission(c.svcs[name], shuttingDown)
		}
		c.waitForWorkers(c.shutdownGrace)
	})
}

// closeAdmission tells one service that nothing new may start, and answers
// everything that is waiting: queued operations, callers of Rediscover, and the
// attempt that is logging in. An operation that is already running is left
// alone; it is the grace period's business.
func closeAdmission(s *svc, shuttingDown error) {
	s.mu.Lock()
	s.closing = true
	s.failPending(shuttingDown)
	waiters := s.discoverWaiters
	s.discoverWaiters = nil
	if s.login != nil {
		s.login.cancel()
		s.login = nil
		if s.state == StateLoggingIn {
			s.state = StateNotConnected
		}
	}
	s.mu.Unlock()

	// A waiter's channel has capacity 1 and is written once, so this send never
	// blocks: a caller that has stopped waiting simply never reads it.
	for _, ch := range waiters {
		select {
		case ch <- shuttingDown:
		default:
		}
	}
	s.signal()
}

// waitForWorkers waits for the workers and the login goroutines. When grace
// runs out it cancels the work context, which ends the operations that are
// running, and then waits without a limit: a switch in flight has a timeout of
// its own, so nothing can wait here for ever.
func (c *Core) waitForWorkers(grace time.Duration) {
	done := make(chan struct{})
	go func() {
		c.wg.Wait()
		close(done)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	select {
	case <-done:
		return
	case <-ctx.Done():
	}
	c.cancelWork()
	<-done
}

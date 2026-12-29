package tara

import (
	"context"

	"github.com/EmpiresHQ/tara-broker/store"
)

// Run executes fn as one exclusive operation on the service's session, with
// that session verified to resolve to actorID. "" means the principal.
//
// The operation is queued, not run on the caller's goroutine: the service's
// worker takes it when the previous one is over. A caller that gives up while
// its operation is still waiting takes it back; one that gives up while the
// worker has it is answered afterwards, and the worker calls the hooks.
func (c *Core) Run(ctx context.Context, service, actorID string, hooks RunHooks,
	fn func(ctx context.Context, op *Op) (any, error),
) (any, Actor, error) {
	if ctx == nil {
		return nil, Actor{}, reject(hooks, Errf(CodeBadRequest, "context is nil"))
	}
	if fn == nil {
		return nil, Actor{}, reject(hooks, Errf(CodeBadRequest, "operation is nil"))
	}
	s, ok := c.svcs[service]
	if !ok {
		return nil, Actor{}, reject(hooks, Errf(CodeBadRequest, "unknown service"))
	}
	if c.locked() {
		return nil, Actor{}, reject(hooks, Errf(CodeNotConnected, "%s", store.LockedMessage))
	}
	if !c.opts.Store.Healthy() {
		return nil, Actor{}, reject(hooks, Errf(CodeStorage, "store is not available"))
	}

	j := &job{ctx: ctx, actorID: actorID, hooks: hooks, fn: fn, done: make(chan jobResult, 1)}
	s.mu.Lock()
	j.gen = s.gen
	waitErr := s.admitJobLocked(j)
	s.mu.Unlock()
	if waitErr != nil {
		return nil, Actor{}, reject(hooks, waitErr)
	}
	s.signal()

	select {
	case res := <-j.done:
		return answer(hooks, res)
	case <-ctx.Done():
	}
	return giveUpAnswer(s, j, hooks)
}

// giveUpAnswer ends a wait for a job whose caller has stopped waiting, in one
// critical section: a result that is already there is the caller's, a job still
// in pending never runs, and a job the worker has is left to finish, so that the
// worker answers it and calls the hooks itself.
func giveUpAnswer(s *svc, j *job, hooks RunHooks) (any, Actor, error) {
	s.mu.Lock()
	select {
	case res := <-j.done:
		s.mu.Unlock()
		return answer(hooks, res)
	default:
	}
	gaveUp := Errf(CodeTimeout, "caller gave up")
	if s.dropPending(j) {
		s.mu.Unlock()
		return nil, Actor{}, reject(hooks, gaveUp)
	}
	j.abandoned = true // the worker has it; abandoning it must be known first
	s.mu.Unlock()
	return nil, Actor{}, gaveUp
}

// admitJobLocked decides whether one new job may wait, and makes it wait. Call
// it with s.mu held; a nil error means the job will be answered.
func (s *svc) admitJobLocked(j *job) error {
	switch {
	case s.closing:
		return Errf(CodeNotConnected, "shutting down")
	case s.state == StateRecovering:
		return Errf(CodeNotConnected, "recovering")
	case s.state != StateConnected:
		return Errf(CodeNotConnected, "log in through the dashboard")
	case len(s.pending) >= QueueSize:
		return Errf(CodeQueueFull, "too many operations are waiting")
	}
	s.pending = append(s.pending, j)
	return nil
}

// dropPending removes j from the waiting jobs and reports whether it was still
// there. Call it with s.mu held.
func (s *svc) dropPending(j *job) bool {
	for i, candidate := range s.pending {
		if candidate != j {
			continue
		}
		s.pending = append(s.pending[:i], s.pending[i+1:]...)
		return true
	}
	return false
}

// reject reports an error for an operation that never reached the worker.
func reject(hooks RunHooks, err error) error {
	if hooks.Reject != nil {
		hooks.Reject(err)
	}
	return err
}

// answer turns what the worker delivered into what Run returns. A rejected
// result reached the caller without any hook, so Reject is called here; a
// result the worker produced has already had its hooks called.
func answer(hooks RunHooks, res jobResult) (any, Actor, error) {
	if res.rejected {
		if hooks.Reject != nil {
			hooks.Reject(res.err)
		}
		return nil, Actor{}, res.err
	}
	return res.result, res.subject, res.err
}

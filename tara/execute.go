package tara

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
)

// execute runs one job on the service's session. This is the life of one
// operation: the session must still be the one the job was admitted for, what
// is in memory is stored before anything is returned, the operation is kept
// inside the session's budget, it gets a client of its own, and it is answered
// through the hooks of contracts section 8.
func (c *Core) execute(s *svc, j *job) {
	name := s.def.Name()

	s.mu.Lock()
	sess, gen := s.sess, s.gen
	var principal Actor
	if s.principal != nil {
		principal = *s.principal
	}
	s.mu.Unlock()

	if sess == nil || gen != j.gen {
		deliverRejected(j, Errf(CodeNotConnected, "session changed"))
		return
	}
	if !c.opts.Store.Healthy() || !c.persist(s, sess, gen) {
		deliverRejected(j, Errf(CodeStorage, "could not save state"))
		return
	}
	// The write above took time, and the service may have been disabled, the
	// session replaced or its expiry moved meanwhile: the state and the time are
	// read again under the mutex before anything is authorized or run.
	s.mu.Lock()
	stale := s.sess != sess || s.gen != gen || s.state != StateConnected
	expiresAt := sess.expiresAt
	s.mu.Unlock()
	if stale {
		deliverRejected(j, Errf(CodeNotConnected, "session changed"))
		return
	}
	now := c.clock.Now()
	remaining := expiresAt.Sub(now) - RefreshReserve
	if remaining < MinOpBudget {
		deliverRejected(j, Errf(CodeTimeout, "session about to expire"))
		return
	}
	// The operation ends with the session's budget, not with the caller: a
	// caller that gives up must not cut the work the worker has already begun.
	opCtx, cancel := context.WithTimeout(c.workCtx, remaining)
	defer cancel()

	if j.hooks.Authorize != nil {
		if err := j.hooks.Authorize(principal); err != nil {
			j.done <- jobResult{err: err}
			return
		}
	}

	subject, result, err := c.handle(s, sess, j, opCtx, principal, now)
	if err != nil {
		err = shapeError(err)
		// A portal's own text never leaves the core: a log line carries our
		// words, the service name and the code.
		c.opts.Logger.Error("operation failed", "service", name, "code", string(CodeOf(err)))
	}

	clean := c.persist(s, sess, gen)
	if !clean || !c.opts.Store.Healthy() {
		result = nil
		err = Errf(CodeStorage, "could not save state")
	}
	if j.hooks.Finish != nil {
		result, err = j.hooks.Finish(subject, result, err)
	}
	j.done <- jobResult{result: result, subject: subject, err: err}
}

// handle resolves the identity the operation acts as and runs the job's
// function with the agent-mode client it may use. The client stops working in
// every case, a panic in the handler included, and such a panic becomes
// CodeUpstream.
func (c *Core) handle(s *svc, sess *session, j *job, opCtx context.Context, principal Actor, now time.Time) (subject Actor, result any, err error) {
	cl := &client{
		sess:   sess,
		def:    s.def,
		agent:  true,
		closed: new(atomic.Bool),
		opCtx:  opCtx,
	}
	defer func() {
		cl.closed.Store(true)
		if r := recover(); r != nil {
			result = nil
			err = Errf(CodeUpstream, "internal error")
		}
	}()

	subject, err = subjectFor(j, principal)
	if err != nil {
		return Actor{}, nil, err
	}
	result, err = j.fn(opCtx, &Op{Client: cl, Subject: subject, Principal: principal, Now: now})
	return subject, result, err
}

// subjectFor decides which identity the operation acts as. Until E3-T11 checks
// the session against the portal, only the principal can be acted as.
func subjectFor(j *job, principal Actor) (Actor, error) {
	if j.actorID == "" || j.actorID == principal.ID {
		return principal, nil
	}
	return Actor{}, Errf(CodeActorRefused, "unknown actor")
}

// shapeError turns what a handler returned into an error an agent may see. An
// *Error or a sentinel of ours is kept, a wrapped one is reduced to the value we
// wrote — never to the wrapper's text — and anything else becomes our upstream
// error. A broken connection still matches ErrTransport, without the wrapper's
// text being kept.
func shapeError(err error) error {
	var own *Error
	if errors.As(err, &own) && own != nil {
		if errors.Is(err, ErrTransport) {
			return transportError(own)
		}
		return own
	}
	if errors.Is(err, ErrMaybeExpired) {
		return ErrMaybeExpired
	}
	if errors.Is(err, ErrExpired) {
		return ErrExpired
	}
	if errors.Is(err, ErrTransport) {
		return transportError(Errf(CodeUpstream, "portal request failed"))
	}
	return Errf(CodeUpstream, "upstream failure")
}

// transportError rebuilds our own error as a transport failure: the text stays
// ours and errors.Is still finds ErrTransport.
func transportError(own *Error) error {
	return fmt.Errorf("%w: %w", Errf(own.Code, "%s", own.Msg), ErrTransport)
}

// deliverRejected answers the caller of a job that never reached its handler,
// calling the one hook of contracts section 8 that belongs to that case.
func deliverRejected(j *job, err error) {
	if j.hooks.Reject != nil {
		j.hooks.Reject(err)
	}
	j.done <- jobResult{err: err}
}

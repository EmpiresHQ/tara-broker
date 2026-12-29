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
	// A session that is still flagged was left unsure about its identity by an
	// earlier switch; the operation's result has to be checked against it when
	// its handler is done.
	wasUnsettled := sess != nil && !sess.unsettledSince.IsZero()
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
	remaining, now, err := c.operationBudget(s, sess, gen, true)
	if err != nil {
		deliverRejected(j, err)
		return
	}
	// The operation ends with the session's budget, not with the caller: a
	// caller that gives up must not cut the work the worker has already begun.
	opCtx, cancel := context.WithTimeout(c.workCtx, remaining)
	defer cancel()

	st := &refusalState{c: c, s: s, sess: sess, gen: gen}

	if j.hooks.Authorize != nil {
		if err := j.hooks.Authorize(principal); err != nil {
			j.done <- jobResult{err: err}
			return
		}
	}

	// The client is handed out only after Authorize and after the session has
	// been proven to resolve to the wanted identity.
	subject, cl, result, err := c.handle(s, sess, gen, j, opCtx, principal, now, st, wasUnsettled)
	if wasUnsettled && s.ident != nil {
		if err == nil {
			// The switch we could not read may have landed while the handler ran.
			result, err = c.endUnsettledCall(opCtx, s, sess, gen, subject, result)
		} else {
			// The handler failed, so the session cannot be checked for it: the
			// half of someone's data it may have read leaves with nothing.
			result = nil
		}
	}
	if cl != nil {
		// A care storage failure latched during the handler is surfaced even
		// when the handler itself returned another error or ignored the report
		// error.
		if cerr := c.consumeToolCare(cl); cerr != nil {
			result = nil
			err = cerr
		}
		if err == nil && principal.ID != "" && sameSelfID(name, principal.ID, subject.ID) {
			// A verified self report belongs only to an operation that was
			// proven to act as the principal, after the final identity
			// validation passed.
			if cerr := c.consumeToolSelf(opCtx, s, sess, gen, principal, cl); cerr != nil {
				result = nil
				err = cerr
			}
		}
	}
	if err != nil {
		// A plugin's two expiry sentinels are decided before the generic
		// shaping: the session check says whether the session is dead or the
		// portal refused this one resource. A refusal decision logs itself;
		// any other failure is logged here with its code only.
		err = st.decide(opCtx, err)
		err = shapeError(err)
		if !st.alreadyLogged(err) {
			// A portal's own text never leaves the core: a log line carries our
			// words, the service name and the code.
			c.opts.Logger.Error("operation failed", "service", name, "code", string(CodeOf(err)))
		}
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

// operationBudget applies the budget rules of an operation to sess on gen: the
// session must still be the live connected one, what is in memory must be
// stored, and at least MinOpBudget must remain before RefreshReserve. When
// allowRefresh is true, the budget is too small and the policy's maintenance
// mode is Renew, one refresh is attempted and the budget measured again; in
// every other case no extension is requested and Passive and Probe never
// invoke Refresh.
func (c *Core) operationBudget(s *svc, sess *session, gen uint64, allowRefresh bool) (time.Duration, time.Time, error) {
	s.mu.Lock()
	stale := s.sess != sess || s.gen != gen || s.state != StateConnected
	expiresAt := sess.expiresAt
	s.mu.Unlock()
	if stale {
		return 0, time.Time{}, Errf(CodeNotConnected, "session changed")
	}
	now := c.clock.Now()
	remaining := expiresAt.Sub(now) - RefreshReserve
	if remaining >= MinOpBudget {
		return remaining, now, nil
	}
	if !allowRefresh || !renewAllowed(s.policy) {
		return 0, now, Errf(CodeTimeout, "session about to expire")
	}
	// There is not enough time left to run anything, but one refresh may give
	// the session, and so this operation, its room back. A retry that is
	// already pending is not second-guessed here: the worker owns it.
	s.mu.Lock()
	retryAt := s.refreshRetryAt
	s.mu.Unlock()
	if !now.Before(retryAt) {
		c.refresh(s, sess, gen)
	}
	// The refresh may have found the session dead, the service may have been
	// disabled or replaced while it ran, and its answer may not have reached the
	// store: only after it is done is the time read again, the state checked and
	// the budget measured afresh.
	s.mu.Lock()
	live := s.state == StateConnected && s.gen == gen && s.sess == sess
	unsaved := live && s.dirtyLocked()
	if live {
		expiresAt = sess.expiresAt
	}
	s.mu.Unlock()
	if !live {
		return 0, time.Time{}, Errf(CodeNotConnected, "session expired")
	}
	// An operation may not start on a session whose state is not stored: rule
	// 9 keeps its data from being returned, and starting it would be work on a
	// state nobody has written down yet.
	if unsaved || !c.opts.Store.Healthy() {
		return 0, time.Time{}, Errf(CodeStorage, "could not save state")
	}
	now = c.clock.Now()
	remaining = expiresAt.Sub(now) - RefreshReserve
	if remaining < MinOpBudget {
		return 0, now, Errf(CodeTimeout, "session about to expire")
	}
	return remaining, now, nil
}

// handle verifies the operation's subject, creates the selected tool's agent
// client only after that check, and runs the job's function with it. The client
// stops working in every case, a panic in the handler included, and such a
// panic becomes CodeUpstream.
func (c *Core) handle(s *svc, sess *session, gen uint64, j *job, opCtx context.Context, principal Actor, now time.Time, st *refusalState, wasUnsettled bool) (subject Actor, cl *client, result any, err error) {
	if j.hooks.Confirmed && !j.hooks.Write {
		return Actor{}, nil, nil, Errf(CodeBadRequest, "confirmed operation requires write authority")
	}
	name := s.def.Name()
	defer func() {
		if cl != nil {
			cl.closed.Store(true)
		}
		if r := recover(); r != nil {
			result = nil
			err = Errf(CodeUpstream, "internal error")
		}
	}()

	// The session must be proven to resolve to the wanted identity before the
	// client exists or the handler sees any of the portal's data.
	subject, err = c.ensureSubject(opCtx, s, sess, gen, principal, j.actorID)
	if err != nil {
		return Actor{}, nil, nil, err
	}
	cl = &client{
		sess:      sess,
		def:       s.def,
		agent:     true,
		toolName:  j.hooks.ToolName,
		toolWrite: j.hooks.Write && !j.hooks.Confirmed,
		closed:    new(atomic.Bool),
		opCtx:     opCtx,
	}
	st.cl = cl
	// Care reporting is enabled only for the one registered care source, with
	// the generation, principal, verified subject and source supplied here by
	// the core and never by the plugin.
	if c.careSourceName() == name {
		cl.care = &careTarget{
			c: c, s: s, service: name, gen: gen, sess: sess,
			principal: principal, subject: subject,
			unsettled: wasUnsettled,
		}
	} else {
		cl.practice = c.bindPracticeTarget(s, sess, gen, principal, subject, wasUnsettled)
	}
	op := &Op{Client: cl, Subject: subject, Principal: principal, Now: now, Contact: c.ownerContact(), SessionGen: gen, refusal: st}
	if !j.hooks.Confirmed {
		result, err = j.fn(opCtx, op)
		return subject, cl, result, err
	}
	if j.hooks.Confirm == nil || j.hooks.Dispatch == nil {
		return subject, cl, nil, Errf(CodeUpstream, "invalid preview")
	}
	// The read step only gets read authority: it may run prerequisite reads and
	// returns the public preview with the private state, but it cannot send the
	// mutation before the confirmation check.
	result, err = j.fn(opCtx, op)
	if err != nil {
		return subject, cl, result, err
	}
	dispatch, cerr := j.hooks.Confirm(subject, principal, result)
	if cerr != nil {
		return subject, cl, nil, cerr
	}
	if !dispatch {
		return subject, cl, result, nil
	}
	if !s.currentSession(sess, gen) {
		return subject, cl, nil, Errf(CodeNotConnected, "session changed")
	}
	// Confirm already validated and consumed the one-time id. The dispatch step
	// may send one named write; a second one is refused by the client.
	cl.toolWrite = true
	cl.singleWrite = true
	result, err = j.hooks.Dispatch(opCtx, op)
	return subject, cl, result, err
}

// ownerContact snapshots the owner's booking contact for one operation. An
// unset or unreadable contact supplies empty strings: reading it never fails
// the operation.
func (c *Core) ownerContact() OwnerContact {
	if c == nil || c.opts.Store == nil {
		return OwnerContact{}
	}
	contact, err := c.opts.Store.OwnerContact()
	if err != nil {
		return OwnerContact{}
	}
	return OwnerContact{Phone: contact.Phone, Email: contact.Email}
}

// shapeError turns what a handler returned into an error an agent may see. An
// *Error or a sentinel of ours is kept, a wrapped one is reduced to the value we
// wrote — never to the wrapper's text — and anything else becomes our upstream
// error. A broken connection still matches ErrTransport, without the wrapper's
// text being kept.
func shapeError(err error) error {
	var own *Error
	if errors.As(err, &own) && own != nil {
		// Every plugin error is first reduced to a known code and one of our
		// explicitly mapped local messages; an unknown marker can never leave.
		shaped := canonicalOwn(own)
		if CodeOf(shaped) == CodeDeliveryUnknown {
			return shaped
		}
		if errors.Is(err, ErrTransport) {
			return transportError(shaped)
		}
		return shaped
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

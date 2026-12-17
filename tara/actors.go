package tara

import (
	"context"
	"errors"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
)

// Actors returns the cached identities of the service's principal, as the
// dashboard and the router read them, the principal first. A service the core
// has no principal for has no identities; one that cannot act as anyone but its
// principal has exactly that one.
func (c *Core) Actors(service string) ([]KnownActor, error) {
	s, ok := c.svcs[service]
	if !ok {
		return nil, Errf(CodeBadRequest, "unknown service")
	}
	if s.def == nil {
		return nil, Errf(CodeBadRequest, "service is missing")
	}

	s.mu.Lock()
	var principal Actor
	havePrincipal := s.principal != nil
	if havePrincipal {
		principal = *s.principal
	}
	s.mu.Unlock()

	if !havePrincipal {
		return []KnownActor{}, nil
	}
	if s.ident == nil {
		// Without an identity interface the principal is the only identity the
		// service can act as, and no discovery ever writes a cache row for it.
		return []KnownActor{{Actor: principal, Switchable: SwitchYes}}, nil
	}

	rows, err := c.opts.Store.ListActors(service, principal.ID)
	if err != nil {
		return nil, Errf(CodeStorage, "could not read the actor list")
	}
	actors := make([]KnownActor, 0, len(rows))
	for _, row := range rows {
		actors = append(actors, KnownActor{
			Actor: Actor{
				ID:       row.ID,
				Name:     row.Name,
				Kind:     row.Kind,
				Relation: row.Relation,
			},
			Switchable: Switchable(row.Switchable),
		})
	}
	return actors, nil
}

// Rediscover reads the actor list of the service again, and answers only when
// the discovery it asked for is over. The caller's channel has capacity 1 and
// is written once, so a caller that gives up leaves a value nobody reads and
// never blocks the worker.
func (c *Core) Rediscover(ctx context.Context, service string) error {
	if ctx == nil {
		return Errf(CodeBadRequest, "context is nil")
	}
	s, ok := c.svcs[service]
	if !ok {
		return Errf(CodeBadRequest, "unknown service")
	}

	ch := make(chan error, 1)
	s.mu.Lock()
	switch {
	case s.closing:
		s.mu.Unlock()
		return Errf(CodeNotConnected, "shutting down")
	case s.state != StateConnected:
		s.mu.Unlock()
		return Errf(CodeNotConnected, "log in through the dashboard")
	}
	s.discoverWaiters = append(s.discoverWaiters, ch)
	s.needDiscover = true
	s.mu.Unlock()

	// The signal goes out after the mutex is released, as it must: the worker
	// waking up has to be able to take the same mutex.
	s.signal()
	select {
	case err := <-ch:
		return err
	case <-ctx.Done():
		return Errf(CodeTimeout, "caller gave up")
	}
}

// discover re-reads the actor list of the principal. It is the worker's work,
// so the state mutex is not held: everything it changes goes through publish
// with the generation of the session it was started for. reset is true when a
// caller of Rediscover is waiting: such a caller asked for a fresh look, so the
// identities the portal already refused are asked about again.
func (c *Core) discover(s *svc, sess *session, gen uint64, principal Actor, reset bool) error {
	if s == nil || s.def == nil {
		return Errf(CodeBadRequest, "service is missing")
	}
	if s.ident == nil {
		// Nothing to discover: the list of such a service is its principal, and
		// Actors answers it without the cache.
		return nil
	}
	if sess == nil {
		return Errf(CodeNotConnected, "session is missing")
	}

	remaining, err := c.discoveryBudget(s, sess, gen)
	if err != nil {
		c.persist(s, sess, gen)
		return err
	}
	ctx, cancel := context.WithTimeout(c.workCtx, remaining)
	defer cancel()

	if reset {
		if err := c.resetRefusals(s, gen, principal.ID); err != nil {
			c.persist(s, sess, gen)
			// A reset whose session was replaced is kept as it is: the caller has
			// no session left to be told about a stale list. Anything else is the
			// store's failure.
			if CodeOf(err) == CodeNotConnected {
				return err
			}
			return Errf(CodeStorage, "could not read the actor list")
		}
	}
	err = c.readActors(ctx, s, sess, gen, principal)
	// Every piece of work on a session leaves what it changed in the store, so
	// the discovery writes its expiry, cookies and flag like an operation does.
	c.persist(s, sess, gen)
	return err
}

// readActors reads the list the portal reports for the principal and stores it.
// The portal is asked only while the session resolves to the principal, because
// that is the identity the list belongs to; a list read as a child would hold
// that child's parents.
func (c *Core) readActors(ctx context.Context, s *svc, sess *session, gen uint64, principal Actor) error {
	name := s.def.Name()

	// A session whose identity is in doubt may move while the list is read: only
	// the check after the read tells the list of the principal from the list of
	// whoever the portal resolved the session to meanwhile.
	s.mu.Lock()
	wasUnsettled := !sess.unsettledSince.IsZero()
	s.mu.Unlock()

	var list []Actor
	err := identityCall(func() error {
		if _, cerr := c.ensureSubject(ctx, s, sess, gen, principal, principal.ID); cerr != nil {
			return cerr
		}
		cl := &client{sess: sess, def: s.def}
		var lerr error
		list, lerr = s.ident.ListActors(ctx, cl)
		return lerr
	})
	if err != nil {
		return c.discoveryFailed(ctx, s, sess, gen, err)
	}
	if wasUnsettled {
		// The list belongs to the principal only if the session still resolves to
		// the principal now. A late switch makes it somebody else's list, and the
		// identities of a child under this principal are worse than no list.
		if _, uerr := c.endUnsettledCall(ctx, s, sess, gen, principal, list); uerr != nil {
			return c.discoveryFailed(ctx, s, sess, gen, uerr)
		}
	}

	rows := actorRows(list, principal.ID, c.clock.Now().Unix())
	ran, werr := s.publish(gen, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := c.opts.Store.ReplaceActors(name, principal.ID, rows); err != nil {
			return err
		}
		// What the portal says about the principal itself is the freshest word
		// on its kind and relation; the id and the name stay as they are.
		if s.principal != nil {
			for _, actor := range list {
				if actor.ID != principal.ID {
					continue
				}
				s.principal.Kind = actor.Kind
				s.principal.Relation = actor.Relation
				break
			}
		}
		s.lastErr = ""
		return nil
	})
	switch {
	case !ran:
		// The session was replaced while the portal was answering: what belongs
		// to it is not stored, and the caller is told instead of being answered
		// with a list that is not in the cache.
		return Errf(CodeNotConnected, "session changed")
	case werr != nil:
		if errors.Is(werr, context.Canceled) || errors.Is(werr, context.DeadlineExceeded) {
			return c.discoveryFailed(ctx, s, sess, gen, Errf(CodeTimeout, "discovery stopped"))
		}
		return c.discoveryFailed(ctx, s, sess, gen, Errf(CodeStorage, "could not save the actor list"))
	}
	return nil
}

// identityCall runs one call into the plugin's identity interface with a panic
// of the plugin contained: a fault in a plugin must not kill the daemon that
// hosts it. A panic becomes our own upstream failure, so a discovery that met
// one is handled exactly like any other failed discovery.
func identityCall(work func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = Errf(CodeUpstream, "internal error")
		}
	}()
	return work()
}

// discoveryFailed records what a discovery that did not finish leaves behind.
// An expiry sentinel is decided by the portal's own session check, exactly as
// for an operation; every other failure is kept where the dashboard shows it.
// The service stays as it was: a list that could not be read is not a session
// that is gone.
func (c *Core) discoveryFailed(ctx context.Context, s *svc, sess *session, gen uint64, err error) error {
	if !s.currentSession(sess, gen) {
		// The session the discovery started on is gone. Whatever the portal
		// answered to a request nobody needs any more is not the caller's answer.
		return Errf(CodeNotConnected, "session changed")
	}
	if errors.Is(err, ErrMaybeExpired) || errors.Is(err, ErrExpired) {
		err = c.shapeExpiry(ctx, s, sess, gen, err)
	}
	err = shapeError(err)
	code := CodeOf(err)
	ran, _ := s.publish(gen, func() error {
		s.lastErr = code
		return nil
	})
	if !ran && code != CodeNotConnected {
		// The session was replaced while the failure was being decided. A verdict
		// that the session is gone is kept as it is; anything else gives way to
		// the loss of the session.
		return Errf(CodeNotConnected, "session changed")
	}
	return err
}

// resetRefusals marks every identity the portal has refused as unknown again, so
// that a caller of Rediscover gets the fresh look it asked for. It runs through
// publish: work started for a session that has since been replaced resets
// nothing, and says so.
func (c *Core) resetRefusals(s *svc, gen uint64, principalID string) error {
	name := s.def.Name()
	ran, err := s.publish(gen, func() error {
		rows, err := c.opts.Store.ListActors(name, principalID)
		if err != nil {
			return err
		}
		at := c.clock.Now().Unix()
		for _, row := range rows {
			if row.Switchable != string(SwitchNo) {
				continue
			}
			if err := c.opts.Store.SetSwitchable(name, principalID, row.ID, string(SwitchUnknown), at); err != nil {
				return err
			}
		}
		return nil
	})
	if !ran {
		return Errf(CodeNotConnected, "session changed")
	}
	return err
}

// actorRows maps what the portal reported into cache rows. Everything is
// unknown until a switch proves otherwise, except the principal, which needs no
// switch: the session is the principal's own.
func actorRows(list []Actor, principalID string, at int64) []store.ActorRow {
	rows := make([]store.ActorRow, 0, len(list))
	for _, actor := range list {
		switchable := SwitchUnknown
		if actor.ID == principalID {
			switchable = SwitchYes
		}
		rows = append(rows, store.ActorRow{
			ID:         actor.ID,
			Name:       actor.Name,
			Kind:       actor.Kind,
			Relation:   actor.Relation,
			Switchable: string(switchable),
			CheckedAt:  at,
		})
	}
	return rows
}

// discoveryBudget applies the budget rule of an operation (execute step 3) to a
// discovery: the work has to end RefreshReserve before the session does, a
// session that is nearly out of time gets one refresh attempt first, and nothing
// starts on a session that was replaced or whose state is not stored yet. It
// returns how long the discovery may take.
func (c *Core) discoveryBudget(s *svc, sess *session, gen uint64) (time.Duration, error) {
	s.mu.Lock()
	stale := s.sess != sess || s.gen != gen || s.state != StateConnected
	expiresAt := sess.expiresAt
	s.mu.Unlock()
	if stale {
		return 0, Errf(CodeNotConnected, "session changed")
	}

	now := c.clock.Now()
	remaining := expiresAt.Sub(now) - RefreshReserve
	if remaining >= MinOpBudget {
		return remaining, nil
	}
	// A retry the worker already has planned is not second-guessed here.
	s.mu.Lock()
	retryAt := s.refreshRetryAt
	s.mu.Unlock()
	if !now.Before(retryAt) {
		c.refresh(s, sess, gen)
	}
	// The refresh may have found the session dead, the service may have been
	// disabled or replaced while it ran, and its answer may not have reached the
	// store: only after it is done is the time read again and the state checked.
	s.mu.Lock()
	live := s.state == StateConnected && s.gen == gen && s.sess == sess
	unsaved := live && s.dirtyLocked()
	if live {
		expiresAt = sess.expiresAt
	}
	s.mu.Unlock()
	if !live {
		return 0, Errf(CodeNotConnected, "session expired")
	}
	if unsaved || !c.opts.Store.Healthy() {
		return 0, Errf(CodeStorage, "could not save state")
	}
	now = c.clock.Now()
	remaining = expiresAt.Sub(now) - RefreshReserve
	if remaining < MinOpBudget {
		return 0, Errf(CodeTimeout, "session about to expire")
	}
	return remaining, nil
}

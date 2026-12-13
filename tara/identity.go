package tara

import (
	"context"
	"errors"
)

// ensureSubject verifies, before an operation's handler runs, that the session
// resolves to the identity the operation asks for, and switches it when it does
// not. want == "" means the principal. The portal calls are made with a
// service-mode client: the identity check is the core's own work, not a tool's.
func (c *Core) ensureSubject(ctx context.Context, s *svc, sess *session, gen uint64, principal Actor, want string) (Actor, error) {
	switch {
	case s == nil || s.def == nil:
		return Actor{}, Errf(CodeBadRequest, "service is missing")
	case sess == nil:
		return Actor{}, Errf(CodeNotConnected, "session is missing")
	case ctx == nil:
		return Actor{}, Errf(CodeBadRequest, "context is nil")
	case principal.ID == "":
		return Actor{}, Errf(CodeBadRequest, "principal is required")
	}
	p := principal.ID
	if s.ident == nil {
		// Without an identity interface the session can only be the principal.
		if want != "" && want != p {
			return Actor{}, Errf(CodeActorRefused, "this service has no other identities")
		}
		return principal, nil
	}
	if want == "" {
		want = p
	}
	if want != p {
		// The cache decides before anything is sent: an identity we have never
		// seen, or one the portal already refused, costs no request.
		rows, err := c.opts.Store.ListActors(s.def.Name(), p)
		if err != nil {
			return Actor{}, Errf(CodeStorage, "could not read the actor list")
		}
		known, switchable := false, SwitchUnknown
		for _, row := range rows {
			if row.ID == want {
				known, switchable = true, Switchable(row.Switchable)
				break
			}
		}
		if !known {
			return Actor{}, Errf(CodeActorRefused, "unknown actor")
		}
		if switchable == SwitchNo {
			return Actor{}, Errf(CodeActorRefused, "the portal does not allow acting as this identity")
		}
	}

	// The subject is never remembered between operations: the portal may have
	// changed it, so it is read again before every one of them.
	cl := &client{sess: sess, def: s.def}
	cur, err := s.ident.Current(ctx, cl)
	if err != nil {
		return Actor{}, identityErr(err)
	}
	if !s.currentSession(sess, gen) {
		return Actor{}, Errf(CodeNotConnected, "session changed")
	}
	if cur.ID == want {
		return cur, nil
	}

	res, err := c.switchTo(ctx, s, sess, want)
	if err != nil {
		if passed := identityErr(err); passThrough(passed, res) {
			return Actor{}, passed
		}
	}
	if res != SwitchApplied {
		// E3-T12 replaces this line with the full table of refusals and
		// ambiguous outcomes.
		return Actor{}, Errf(CodeUpstream, "identity switch failed")
	}

	after, err := s.ident.Current(ctx, cl)
	if err != nil {
		return Actor{}, identityErr(err)
	}
	if !s.currentSession(sess, gen) {
		return Actor{}, Errf(CodeNotConnected, "session changed")
	}
	if after.ID != want {
		return Actor{}, Errf(CodeUpstream, "identity could not be verified")
	}
	if want != p {
		c.setSwitchable(s, gen, p, want, SwitchYes)
	}
	return after, nil
}

// currentSession reports whether the session this identity check started on is
// still the service's live one. A service disabled, expired or replaced while a
// portal call was in flight must not be acted on any more, whatever the portal
// answered.
func (s *svc) currentSession(sess *session, gen uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen == gen && s.sess == sess && s.state == StateConnected
}

// switchTo asks the portal to resolve the session to id. It returns a
// non-nil error only together with SwitchProtocol (a switch that was never
// sent) or SwitchAmbiguous (an answer of the portal that we could not read).
func (c *Core) switchTo(ctx context.Context, s *svc, sess *session, id string) (SwitchResult, error) {
	switch {
	case s == nil || s.ident == nil:
		return SwitchProtocol, Errf(CodeBadRequest, "service has no identity interface")
	case sess == nil:
		return SwitchProtocol, Errf(CodeNotConnected, "session is missing")
	case ctx == nil:
		return SwitchProtocol, Errf(CodeBadRequest, "context is nil")
	case id == "":
		return SwitchProtocol, Errf(CodeBadRequest, "identity is required")
	}
	// A switch needs its whole timeout inside the session that is left.
	if sess.expiresAt.Sub(c.clock.Now())-RefreshReserve < c.switchTimeout {
		return SwitchProtocol, Errf(CodeTimeout, "not enough time to switch identity")
	}
	s.mu.Lock()
	closing := s.closing
	s.mu.Unlock()
	if closing {
		return SwitchProtocol, Errf(CodeTimeout, "shutting down")
	}
	// The switch is detached from the caller and from the operation's deadline:
	// once it has been sent, only its own timeout may end it, so that its answer
	// is read instead of the session being left unsure.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.switchTimeout)
	defer cancel()
	cl := &client{sess: sess, def: s.def}
	return s.ident.Switch(sctx, cl, id)
}

// identityErr shapes every error an identity call returns, before anything else
// is decided: an expiry sentinel, a timeout and a storage failure are handed
// back as they are, so that a dead session is recognised and a switch that was
// never sent is never treated as ambiguous. Anything else becomes our own
// upstream error, without the portal's or the plugin's text.
func identityErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrMaybeExpired) || errors.Is(err, ErrExpired) {
		return err
	}
	var own *Error
	if errors.As(err, &own) && own != nil {
		if own.Code == CodeTimeout || own.Code == CodeStorage {
			return err
		}
	}
	return Errf(CodeUpstream, "identity check failed")
}

// passThrough reports whether an identity error is returned to the caller as it
// is rather than read as a refusal or an ambiguous switch: an expiry sentinel, a
// storage failure, or the timeout of a switch that was never sent.
func passThrough(err error, res SwitchResult) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrMaybeExpired) || errors.Is(err, ErrExpired) {
		return true
	}
	// Anything that came with an ambiguous answer may have reached the portal,
	// whatever its code: only the sentinels above are passed on.
	if res == SwitchAmbiguous {
		return false
	}
	code := CodeOf(err)
	if code == CodeStorage {
		return true
	}
	return code == CodeTimeout && res == SwitchProtocol
}

// setSwitchable records in the actor cache what the portal answered about one
// identity. It runs through publish, so work started for a session that has
// since been replaced writes nothing.
func (c *Core) setSwitchable(s *svc, gen uint64, principalID, actorID string, value Switchable) {
	if s == nil || s.def == nil {
		return
	}
	name := s.def.Name()
	at := c.clock.Now().Unix()
	_, _ = s.publish(gen, func() error {
		return c.opts.Store.SetSwitchable(name, principalID, actorID, string(value), at)
	})
}

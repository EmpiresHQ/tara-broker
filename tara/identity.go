package tara

import (
	"context"
	"errors"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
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
	if _, _, err := identityStrategy(s.def); err != nil {
		return Actor{}, err
	}
	p := principal.ID
	if s.ident == nil {
		// Without an identity interface the session can only be the principal.
		if want != "" && want != p {
			return Actor{}, Errf(CodeActorRefused, "this service has no other identities")
		}
		// A self-only portal with an explicit current-person check must prove
		// the canonical owner before every operation.
		cur, err := c.verifySelf(ctx, s, sess, gen, principal)
		if err != nil {
			return Actor{}, err
		}
		if err := c.learnSubject(ctx, s, gen, p, cur); err != nil {
			return Actor{}, err
		}
		return cur, nil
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
	// changed it, so it is read again before every one of them. The client is
	// scoped to this callback and closes on return or panic.
	cl, closeClient := newCallbackClient(ctx, sess, s.def)
	cur, err := func() (Actor, error) {
		defer closeClient()
		return s.ident.Current(ctx, cl)
	}()
	if err != nil {
		return Actor{}, identityErr(err)
	}
	if !s.currentSession(sess, gen) {
		return Actor{}, Errf(CodeNotConnected, "session changed")
	}
	// The portal proved who the session resolves to on the live generation:
	// record that sighting in the shared registry before anything else runs.
	if err := c.learnSubject(ctx, s, gen, p, cur); err != nil {
		return Actor{}, err
	}
	if cur.ID == want {
		return cur, nil
	}

	return c.actOnSwitch(ctx, s, sess, gen, principal, cur, want)
}

// selfActorMatches reports whether the current self actor the portal reported
// is the same canonical owner as the pinned principal and still a plain
// person in the SELF role. No name, local id or inferred relation counts.
func selfActorMatches(service string, principal, current Actor) bool {
	if principal.ID == "" || current.ID == "" {
		return false
	}
	if principal.Kind != "" && principal.Kind != "person" {
		return false
	}
	if principal.Relation != "" && principal.Relation != "SELF" {
		return false
	}
	if current.Kind != "person" {
		return false
	}
	if current.Relation != "" && current.Relation != "SELF" {
		return false
	}
	return sameSelfID(service, principal.ID, current.ID)
}

// verifySelfActor calls a portal's VerifySelf once and checks the reported
// actor against the pinned principal. It creates a scoped service-mode client
// for the callback, contains a plugin panic and maps a plugin error to a fixed
// local error. It does not touch the session or the generation.
func verifySelfActor(ctx context.Context, def Service, sess *session, principal Actor) (Actor, bool, error) {
	if def == nil {
		return Actor{}, false, Errf(CodeBadRequest, "service is missing")
	}
	_, self, err := identityStrategy(def)
	if err != nil {
		return Actor{}, false, err
	}
	if self == nil {
		return principal, false, nil
	}
	step := selfCheckStep(def)
	wrap := func(err error) error { return preserveLoginStep(step, err) }
	if ctx == nil {
		return Actor{}, false, Errf(CodeBadRequest, "context is nil")
	}
	if sess == nil {
		return Actor{}, false, Errf(CodeNotConnected, "session is missing")
	}
	if principal.ID == "" {
		return Actor{}, false, Errf(CodeBadRequest, "principal is required")
	}
	cl, closeClient := newCallbackClient(ctx, sess, def)
	actor, verr := func() (a Actor, e error) {
		defer closeClient()
		defer func() {
			if r := recover(); r != nil {
				a, e = Actor{}, Errf(CodeUpstream, "internal error")
			}
		}()
		return self.VerifySelf(ctx, cl)
	}()
	report, hasReport, reportConflict := cl.takeSelf()
	if reportConflict {
		return Actor{}, true, wrap(selfConflictError())
	}
	if hasReport {
		if herr := validateSelfReport(def.Name(), principal, report); herr != nil {
			return Actor{}, true, wrap(herr)
		}
	}
	if verr != nil {
		return Actor{}, false, wrap(identityErr(verr))
	}
	if !selfActorMatches(def.Name(), principal, actor) {
		return Actor{}, true, wrap(Errf(CodeUpstream, "identity could not be verified"))
	}
	return actor, false, nil
}

// selfCheckStep returns the fixed step name a portal attaches to core-side
// self verification failures, when its service opts in with an allowlisted
// name.
func selfCheckStep(def Service) string {
	if def == nil {
		return ""
	}
	stepper, ok := def.(interface{ SelfCheckStep() string })
	if !ok {
		return ""
	}
	switch step := stepper.SelfCheckStep(); step {
	case "init", "refresh", "status", "context":
		return step
	}
	return ""
}

// quarantineSelf ends a session whose current person no longer matches the
// pinned owner: the session row and memory are dropped, while the principal
// and the cached actors stay. The caller gets the fixed verification refusal.
func (c *Core) quarantineSelf(s *svc, sess *session, gen uint64, cause error) error {
	name := s.def.Name()
	if c.expire(s, gen, expiryCauseIdentity) && c.opts.Logger != nil {
		c.opts.Logger.Warn("portal session quarantined after identity mismatch", "service", name)
	}
	if cause == nil {
		return Errf(CodeUpstream, "identity could not be verified")
	}
	return cause
}

// verifySelf verifies a live session's canonical owner through its optional
// SelfVerifier. A mismatch quarantines the session before any data request.
func (c *Core) verifySelf(ctx context.Context, s *svc, sess *session, gen uint64, principal Actor) (Actor, error) {
	if s == nil || s.def == nil {
		return Actor{}, Errf(CodeBadRequest, "service is missing")
	}
	actor, mismatch, err := verifySelfActor(ctx, s.def, sess, principal)
	if err != nil {
		if mismatch {
			if !s.currentSession(sess, gen) {
				return Actor{}, err
			}
			return Actor{}, c.quarantineSelf(s, sess, gen, err)
		}
		return Actor{}, err
	}
	if _, self, _ := identityStrategy(s.def); self == nil {
		return actor, nil
	}
	if !s.currentSession(sess, gen) {
		return Actor{}, Errf(CodeNotConnected, "session changed")
	}
	return actor, nil
}

// verifyActualActor is the final gate before data is requested on behalf of a
// verified subject: the portal must have resolved the session to exactly the
// actor asked for and that actor must be a person.
func verifyActualActor(actual, want Actor) error {
	if actual.ID == "" || want.ID == "" || actual.ID != want.ID {
		return Errf(CodeUpstream, "identity could not be verified")
	}
	if actual.Kind != "person" {
		return Errf(CodeActorRefused, "the actor is not a person")
	}
	return nil
}

// attemptSwitch sends one switch and applies the pass-through rule to its
// error: an answer that has to be handed back unchanged comes back as the
// error, and every other error leaves res to say how unknown the outcome is.
// An ambiguous switch that was blocked still flags the session unsettled, but
// returns the blocked error itself.
func (c *Core) attemptSwitch(ctx context.Context, s *svc, sess *session, gen uint64, id string) (SwitchResult, error) {
	res, err := c.switchTo(ctx, s, sess, id)
	if err == nil {
		return res, nil
	}
	passed := identityErr(err)
	if passThrough(passed, res) {
		return res, passed
	}
	if res == SwitchAmbiguous && CodeOf(passed) == CodeBlocked {
		c.markUnsettled(s, sess, gen)
		return res, passed
	}
	return res, nil
}

// armSwitchUnsettled persists the unsettled snapshot before a switch is
// dispatched, keeping any prior unsettled timestamp as the value to restore.
// It runs under the generation guard and refuses the switch when the snapshot
// cannot be stored.
func (c *Core) armSwitchUnsettled(s *svc, sess *session, gen uint64) (time.Time, error) {
	now := c.clock.Now()
	var prior time.Time
	armed := false
	ran, _ := s.publish(gen, func() error {
		if s.sess != sess || s.state != StateConnected {
			return nil
		}
		prior = sess.unsettledSince
		if sess.unsettledSince.IsZero() {
			sess.unsettledSince = now
		}
		s.unsettledDirty = true
		armed = true
		return nil
	})
	if !ran || !armed {
		return time.Time{}, Errf(CodeNotConnected, "session changed")
	}
	if !c.persist(s, sess, gen) {
		return time.Time{}, Errf(CodeStorage, "could not save state")
	}
	return prior, nil
}

// restoreSwitchUnsettled restores the flag that stood before a switch after a
// confirmed outcome. An unconfirmed or ambiguous outcome leaves the session
// flagged instead. A restored flag that cannot be stored is a storage failure
// the caller has to surface before any tool handler runs.
func (c *Core) restoreSwitchUnsettled(s *svc, sess *session, gen uint64, prior time.Time) error {
	ran, _ := s.publish(gen, func() error {
		sess.unsettledSince = prior
		s.unsettledDirty = true
		return nil
	})
	if !ran {
		return nil
	}
	if !c.persist(s, sess, gen) {
		return Errf(CodeStorage, "could not save state")
	}
	return nil
}

// switchOutcomeRestorable reports whether an error returned by a switch attempt
// leaves the session flag free to return to its prior value: a refused or
// unanswered pre-dispatch switch and the expiry sentinels are confirmed enough,
// while a blocked ambiguous switch keeps the unsettled flag.
func switchOutcomeRestorable(res SwitchResult, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrMaybeExpired) || errors.Is(err, ErrExpired) {
		return true
	}
	return !(res == SwitchAmbiguous && CodeOf(err) == CodeBlocked)
}

// actOnSwitch sends the switch and turns every outcome the portal can give into
// an answer: an applied switch is verified, a refusal is read back before it is
// believed, and anything else leaves the session flagged, because only the
// portal knows what the session resolves to now. The unsettled snapshot is
// stored before the first switch leaves and the prior flag is restored only
// after a confirmed outcome.
func (c *Core) actOnSwitch(ctx context.Context, s *svc, sess *session, gen uint64, principal Actor, cur Actor, want string) (Actor, error) {
	p := principal.ID
	prior, err := c.armSwitchUnsettled(s, sess, gen)
	if err != nil {
		return Actor{}, err
	}
	restore := func() error { return c.restoreSwitchUnsettled(s, sess, gen, prior) }

	res, err := c.attemptSwitch(ctx, s, sess, gen, want)
	if err != nil {
		if switchOutcomeRestorable(res, err) {
			restore()
		}
		return Actor{}, err
	}
	switch res {
	case SwitchApplied:
		actor, err := c.verifySwitch(ctx, s, sess, gen, p, want)
		if err != nil {
			return Actor{}, err
		}
		if err := restore(); err != nil {
			return Actor{}, err
		}
		return actor, nil
	case SwitchDenied:
		after, err := c.readBack(ctx, s, sess, gen)
		if err != nil {
			return Actor{}, err
		}
		if after.ID != cur.ID {
			// The portal refused the switch and the session moved anyway: the
			// refusal says nothing about what the session is doing.
			return Actor{}, c.unsettledSwitchError(s, sess, gen)
		}
		if cur.ID == p {
			// A refusal made from the principal is final: this identity will not
			// be asked for again.
			c.setSwitchable(s, gen, p, want, SwitchNo)
			restore()
			return Actor{}, Errf(CodeActorRefused, "the portal does not allow acting as this identity")
		}
		return c.switchViaPrincipal(ctx, s, sess, gen, principal, want, restore)
	case SwitchProtocol:
		after, err := c.readBack(ctx, s, sess, gen)
		if err != nil {
			return Actor{}, err
		}
		if after.ID != cur.ID {
			return Actor{}, c.unsettledSwitchError(s, sess, gen)
		}
		// Nothing changed and the portal rejected our request: it never left the
		// identity it was on.
		restore()
		return Actor{}, Errf(CodeUpstream, "identity switch rejected")
	default:
		// The request may or may not have reached the portal.
		return Actor{}, c.unsettledSwitchError(s, sess, gen)
	}
}

// switchViaPrincipal completes a refusal the session was given while it was
// acting as another represented person: such a refusal may only mean that the
// change has to start from the principal. The switch is made once more, from
// home; a second refusal is the portal's final answer.
func (c *Core) switchViaPrincipal(ctx context.Context, s *svc, sess *session, gen uint64, principal Actor, want string, restore func() error) (Actor, error) {
	p := principal.ID

	res, err := c.attemptSwitch(ctx, s, sess, gen, p)
	if err != nil {
		if switchOutcomeRestorable(res, err) {
			restore()
		}
		return Actor{}, err
	}
	if res != SwitchApplied {
		return Actor{}, c.unsettledSwitchError(s, sess, gen)
	}
	home, err := c.readBack(ctx, s, sess, gen)
	if err != nil {
		return Actor{}, err
	}
	if home.ID != p {
		return Actor{}, c.unsettledSwitchError(s, sess, gen)
	}
	if err := c.learnSubject(ctx, s, gen, p, home); err != nil {
		restore()
		return Actor{}, err
	}

	res, err = c.attemptSwitch(ctx, s, sess, gen, want)
	if err != nil {
		if switchOutcomeRestorable(res, err) {
			restore()
		}
		return Actor{}, err
	}
	switch res {
	case SwitchApplied:
		actor, err := c.verifySwitch(ctx, s, sess, gen, p, want)
		if err != nil {
			return Actor{}, err
		}
		if err := restore(); err != nil {
			return Actor{}, err
		}
		return actor, nil
	case SwitchDenied:
		after, err := c.readBack(ctx, s, sess, gen)
		if err != nil {
			return Actor{}, err
		}
		if after.ID != p {
			return Actor{}, c.unsettledSwitchError(s, sess, gen)
		}
		// Refused from home as well: the portal means it.
		c.setSwitchable(s, gen, p, want, SwitchNo)
		restore()
		return Actor{}, Errf(CodeActorRefused, "the portal does not allow acting as this identity")
	default:
		return Actor{}, c.unsettledSwitchError(s, sess, gen)
	}
}

// verifySwitch reads back a switch the portal answered as applied and proves
// that the session really resolves to want. A mismatch is as unknown as an
// unreadable answer: the portal and we disagree about the session.
func (c *Core) verifySwitch(ctx context.Context, s *svc, sess *session, gen uint64, p, want string) (Actor, error) {
	after, err := c.readBack(ctx, s, sess, gen)
	if err != nil {
		return Actor{}, err
	}
	if after.ID != want {
		c.markUnsettled(s, sess, gen)
		return Actor{}, Errf(CodeUpstream, "identity could not be verified")
	}
	// A verified switch read-back is a fresh sighting of the patient, under the
	// pinned principal and the generation the switch was admitted on.
	if err := c.learnSubject(ctx, s, gen, p, after); err != nil {
		return Actor{}, err
	}
	if want != p {
		c.setSwitchable(s, gen, p, want, SwitchYes)
	}
	return after, nil
}

// learnSubject records one verified subject sighting in the shared registry at
// the broker's clock time, before the operation's handler runs. It runs through
// publish, so a stale generation reports that the session changed and a reply
// whose context is canceled writes nothing. An ineligible observation (not a
// person, an opaque local key or an actor outside the cached scope) is skipped;
// an actual storage failure is reported as one.
func (c *Core) learnSubject(ctx context.Context, s *svc, gen uint64, principalID string, subject Actor) error {
	if c == nil || s == nil || s.def == nil || s.ident == nil || principalID == "" || subject.ID == "" {
		return nil
	}
	if ctx == nil {
		return Errf(CodeBadRequest, "context is nil")
	}
	name := s.def.Name()
	row := store.ActorRow{
		ID:         subject.ID,
		Name:       subject.Name,
		Kind:       subject.Kind,
		Relation:   subject.Relation,
		Switchable: string(SwitchUnknown),
		CheckedAt:  c.clock.Now().Unix(),
	}
	canceled := false
	ran, err := s.publish(gen, func() error {
		if ctx.Err() != nil {
			canceled = true
			return nil
		}
		oerr := c.opts.Store.ObservePerson(name, principalID, row, "")
		if errors.Is(oerr, store.ErrNotFound) {
			return nil
		}
		return oerr
	})
	if !ran {
		return Errf(CodeNotConnected, "session changed")
	}
	if canceled {
		return nil
	}
	if err != nil {
		return Errf(CodeStorage, "could not save state")
	}
	return nil
}

// readBack asks the portal who the session resolves to while a switch's outcome
// is being decided. An error is either handed back unchanged, by the
// pass-through rule, or it leaves the outcome unknown: the session is flagged
// and the caller gets our own error.
func (c *Core) readBack(ctx context.Context, s *svc, sess *session, gen uint64) (Actor, error) {
	cl, closeClient := newCallbackClient(ctx, sess, s.def)
	cur, err := func() (Actor, error) {
		defer closeClient()
		return s.ident.Current(ctx, cl)
	}()
	if err != nil {
		if passed := identityErr(err); passThroughRead(passed) {
			return Actor{}, passed
		}
		c.markUnsettled(s, sess, gen)
		return Actor{}, Errf(CodeUpstream, "identity switch did not complete")
	}
	if !s.currentSession(sess, gen) {
		return Actor{}, Errf(CodeNotConnected, "session changed")
	}
	return cur, nil
}

// unsettledSwitchError flags the session and gives the answer of a switch whose
// outcome nobody knows: no data is returned while the flag stands.
func (c *Core) unsettledSwitchError(s *svc, sess *session, gen uint64) error {
	c.markUnsettled(s, sess, gen)
	return Errf(CodeUpstream, "identity switch did not complete")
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
	cl, closeClient := newCallbackClient(sctx, sess, s.def)
	defer closeClient()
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
	step := loginStepOf(err)
	if errors.Is(err, ErrMaybeExpired) || errors.Is(err, ErrExpired) {
		return preserveLoginStep(step, err)
	}
	var own *Error
	if errors.As(err, &own) && own != nil {
		if own.Code == CodeTimeout || own.Code == CodeStorage ||
			own.Code == CodeBlocked || own.Code == CodeResourceDenied {
			return preserveLoginStep(step, canonicalOwn(own))
		}
	}
	return preserveLoginStep(step, Errf(CodeUpstream, "identity check failed"))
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
	return passThroughRead(err)
}

// passThroughRead reports whether an error of an identity call that is not the
// switch itself (a check or a read-back) is handed back unchanged: an expiry
// sentinel, a timeout of ours, a storage failure or a blocked answer.
func passThroughRead(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrMaybeExpired) || errors.Is(err, ErrExpired) {
		return true
	}
	code := CodeOf(err)
	return code == CodeTimeout || code == CodeStorage || code == CodeBlocked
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

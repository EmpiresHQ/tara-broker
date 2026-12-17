package tara

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"

	"github.com/EmpiresHQ/tara-broker/store"
)

// ReportCare hands a verified practitioner observation to a scoped client that
// supports it. Clients without the optional CareReporter interface ignore the
// report.
func ReportCare(c Client, data CareData) error {
	if c == nil {
		return nil
	}
	r, ok := c.(CareReporter)
	if !ok {
		return nil
	}
	return r.ReportCare(data)
}

// careTarget is the core's trusted binding of one scoped client to the care
// source: the registered service, the generation, the live session, the
// current principal and the verified subject. A nil target means care
// reporting is not enabled for the client.
type careTarget struct {
	c         *Core
	s         *svc
	service   string
	gen       uint64
	sess      *session
	principal Actor
	subject   Actor
	unsettled bool
}

// careSourceName returns the name of the registered care source: the one
// service whose declaration implements CareSource. It is empty when no service
// or more than one service declares it.
func (c *Core) careSourceName() string {
	if c == nil {
		return ""
	}
	found := ""
	for _, name := range c.order {
		s := c.svcs[name]
		if s == nil || s.def == nil {
			continue
		}
		if _, ok := s.def.(CareSource); !ok {
			continue
		}
		if found != "" {
			return ""
		}
		found = name
	}
	return found
}

// normalizeCareData validates one care observation and normalizes its textual
// fields. A platform host may be a bare host or an absolute HTTPS URL; only
// the normalized host is kept. Every error message is fixed and repeats no
// reported value.
func normalizeCareData(data CareData) (CareData, error) {
	data.GPCode = strings.TrimSpace(data.GPCode)
	data.GPName = strings.TrimSpace(data.GPName)
	data.GPList = strings.TrimSpace(data.GPList)
	data.PracticeReg = strings.TrimSpace(data.PracticeReg)
	data.PracticeName = strings.TrimSpace(data.PracticeName)
	data.PlatformCode = strings.TrimSpace(data.PlatformCode)
	data.PlatformName = strings.TrimSpace(data.PlatformName)
	data.PlatformHost = strings.TrimSpace(data.PlatformHost)
	if data.GPCode == "" {
		return CareData{}, Errf(CodeBadRequest, "care report has no GP code")
	}
	if !validPracticeRegCode(data.PracticeReg) {
		return CareData{}, Errf(CodeBadRequest, "care report has an invalid practice registration")
	}
	if data.PlatformHost != "" {
		host, ok := PlatformHost(data.PlatformHost)
		if !ok {
			return CareData{}, Errf(CodeBadRequest, "care report has an invalid platform host")
		}
		data.PlatformHost = host
	}
	return data, nil
}

// checkLive verifies that the target still names the registered care source's
// live connected generation, that it is bound to an authenticated person and
// that the subject is settled. It never changes any state.
func (t *careTarget) checkLive(opCtx context.Context) error {
	if t == nil || t.c == nil || t.s == nil || t.s.def == nil {
		return Errf(CodeBadRequest, "care reporting is not enabled")
	}
	if t.service == "" || t.c.careSourceName() != t.service || t.service != t.s.def.Name() {
		return Errf(CodeBadRequest, "care reporting is not enabled")
	}
	if t.principal.ID == "" || t.subject.ID == "" {
		return Errf(CodeBadRequest, "care report is not authenticated")
	}
	if t.subject.Kind != "person" {
		return Errf(CodeBadRequest, "care report is not a person")
	}
	live, unsettled := t.s.careLive(t.gen, t.sess)
	if !live {
		return Errf(CodeNotConnected, "session changed")
	}
	if t.unsettled || unsettled {
		return Errf(CodeUpstream, "identity is not settled")
	}
	if opCtx != nil && opCtx.Err() != nil {
		return Errf(CodeTimeout, "request timed out")
	}
	return nil
}

// ReportCare validates one verified practitioner observation and commits the
// first one immediately under the current generation guard. Within one
// callback an identical duplicate is accepted without another write and a
// differing report latches a conflict and is refused. Only the registered care
// source's authenticated operation client may report; a closed client, an
// unsettled subject and malformed data are refused. A storage failure is both
// returned to the plugin and latched for the core to surface after the handler.
func (c *client) ReportCare(data CareData) error {
	if c == nil || c.sess == nil || c.def == nil {
		return Errf(CodeBadRequest, "client is not usable")
	}
	if c.closed != nil && c.closed.Load() {
		return Errf(CodeBadRequest, "operation is over")
	}
	t := c.care
	if t == nil {
		return Errf(CodeBadRequest, "care reporting is not enabled")
	}
	if err := t.checkLive(c.opCtx); err != nil {
		return err
	}
	normalized, err := normalizeCareData(data)
	if err != nil {
		return err
	}
	c.careMu.Lock()
	defer c.careMu.Unlock()
	if c.careConflict {
		return Errf(CodeBadRequest, "conflicting care report")
	}
	if c.hasCare {
		if c.careData != normalized {
			c.careConflict = true
			return Errf(CodeBadRequest, "conflicting care report")
		}
		return nil
	}
	if err := c.commitCare(t, normalized); err != nil {
		return err
	}
	c.careData, c.hasCare = normalized, true
	return nil
}

// commitCare writes one validated observation immediately, at the injected
// clock time of the report, inside the generation guard. A stale generation or
// a session that is no longer connected stores nothing. A storage failure is
// latched on the client so the core still reports it even when the plugin
// ignores the returned error.
func (c *client) commitCare(t *careTarget, data CareData) error {
	at := t.c.clock.Now().Unix()
	var writeErr error
	stored := false
	ran, _ := t.s.publish(t.gen, func() error {
		if t.s.sess != t.sess || t.s.state != StateConnected || t.s.closing {
			return nil
		}
		if t.sess != nil && !t.sess.unsettledSince.IsZero() {
			return nil
		}
		stored = true
		writeErr = t.c.recordCare(t.service, t.principal, t.subject, data, at)
		return nil
	})
	if !ran || !stored {
		return Errf(CodeNotConnected, "session changed")
	}
	if writeErr != nil {
		c.latchCareErr(writeErr)
		return writeErr
	}
	return nil
}

// latchCareErr remembers the first care storage failure of the operation so
// the core can surface it after the handler returns.
func (c *client) latchCareErr(err error) {
	if err == nil {
		return
	}
	c.careErrMu.Lock()
	defer c.careErrMu.Unlock()
	if c.careErr == nil {
		c.careErr = err
	}
}

// takeCareErr removes and returns the latched care storage failure, if any.
func (c *client) takeCareErr() error {
	if c == nil {
		return nil
	}
	c.careErrMu.Lock()
	defer c.careErrMu.Unlock()
	err := c.careErr
	c.careErr = nil
	return err
}

// recordCare writes one validated observation through the store's guarded
// care path at the injected clock time. Ineligible scope (a missing person or
// actor outside the verified roster) is skipped; an actual storage failure is
// reported.
func (c *Core) recordCare(service string, principal, subject Actor, data CareData, at int64) error {
	row := store.CareRecord{
		GPCode:       data.GPCode,
		GPName:       data.GPName,
		GPList:       data.GPList,
		PracticeReg:  data.PracticeReg,
		PracticeName: data.PracticeName,
		PlatformCode: data.PlatformCode,
		PlatformName: data.PlatformName,
		PlatformHost: data.PlatformHost,
	}
	err := c.opts.Store.RecordCare(service, principal.ID, subject.ID, row, at)
	if err == nil || errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return Errf(CodeStorage, "could not save state")
}

// consumeToolCare returns the care storage failure latched during the
// handler, if any. Observations themselves are already committed at report
// time, so a later unrelated failure or an expired operation context cannot
// erase or delay them.
func (c *Core) consumeToolCare(cl *client) error {
	return cl.takeCareErr()
}

// The fixed maintenance audit of one background care lookup: a kind, agent and
// tool that never vary, with only the service, opaque actor reference and
// outcome filled in.
const (
	careAuditAgent = "worker"
	careAuditTool  = "care-check"
)

// careWorkerCheck runs one worker-local background practitioner lookup for
// actorID on the service's current session at generation gen. actorID ""
// means the principal. It is called on the service's worker and never enqueues
// a Run of its own; a stale generation, an unsettled or closing session, an
// unsaved state or too little budget refuses the read before any data
// request, and no refresh, retry loop or login is started on failure.
func (c *Core) careWorkerCheck(s *svc, gen uint64, actorID string) (retErr error) {
	if c == nil || s == nil || s.def == nil {
		return Errf(CodeBadRequest, "service is missing")
	}
	name := s.def.Name()
	cs, ok := s.def.(CareSource)
	if !ok || name == "" || c.careSourceName() != name {
		return Errf(CodeBadRequest, "care reporting is not enabled")
	}
	snap, err := s.snapshotCare(gen)
	if err != nil {
		return err
	}
	principal := snap.principal
	requested := actorID
	if requested == "" {
		requested = principal.ID
	}
	sess := snap.sess
	verified := ""
	persistChanges := false
	confirmedExpiry := false

	// Cookie changes and switch state from a check that is still on the same
	// session generation are persisted even when shutdown is in progress; the
	// worker remains responsible for any dirty state that was there before and
	// caused this lookup to be refused. Audit publication is decided under the
	// state mutex so a concurrent generation change suppresses it, except for
	// the one not_connected row of an expiry this lookup confirmed itself.
	defer func() {
		if persistChanges {
			if current, _ := s.careGeneration(gen, sess); current {
				if !c.persist(s, sess, gen) || !c.opts.Store.Healthy() {
					if retErr == nil {
						retErr = Errf(CodeStorage, "could not save state")
					}
				}
			}
		}
		var aerr error
		s.mu.Lock()
		if careAuditAllowedLocked(s, gen, sess, confirmedExpiry) {
			aerr = c.auditCareLookup(name, requested, verified, retErr, c.clock.Now().Unix())
		}
		s.mu.Unlock()
		if aerr != nil && retErr == nil {
			retErr = aerr
		}
		if retErr != nil {
			c.logCareFailure(name, retErr)
		}
	}()

	if snap.dirty || !c.opts.Store.Healthy() {
		retErr = Errf(CodeStorage, "could not save state")
		return retErr
	}
	persistChanges = true
	if snap.unsettled {
		retErr = Errf(CodeUpstream, "identity is not settled")
		return retErr
	}
	target, err := c.resolveCareActor(s, principal, actorID)
	if err != nil {
		retErr = err
		return retErr
	}
	// A care check never extends the session to fit its work: the budget is
	// checked without the one refresh attempt a normal operation may make.
	remaining, now, err := c.operationBudget(s, sess, gen, false)
	if err != nil {
		retErr = err
		return retErr
	}
	opCtx, cancel := context.WithTimeout(c.workCtx, remaining)
	defer cancel()

	st := &refusalState{c: c, s: s, sess: sess, gen: gen}
	subject, err := careSubject(opCtx, c, s, sess, gen, principal, target.ID)
	if err != nil {
		retErr = c.careWorkerError(opCtx, st, err)
		confirmedExpiry = careRefusalExpired(st)
		return retErr
	}
	if err := verifyActualActor(subject, target); err != nil {
		retErr = shapeError(err)
		return retErr
	}
	verified = subject.ID
	if live, unsettled := s.careLive(gen, sess); !live || unsettled {
		if unsettled {
			retErr = Errf(CodeUpstream, "identity is not settled")
		} else {
			retErr = Errf(CodeNotConnected, "session changed")
		}
		return retErr
	}

	cl := &client{sess: sess, def: s.def, closed: new(atomic.Bool), opCtx: opCtx}
	st.cl = cl
	data, err := careRead(opCtx, cs, &Op{Client: cl, Subject: subject, Principal: principal, Now: now, refusal: st})
	cl.closed.Store(true)
	if err != nil {
		retErr = c.careWorkerError(opCtx, st, err)
		confirmedExpiry = careRefusalExpired(st)
		return retErr
	}
	if opCtx.Err() != nil {
		retErr = Errf(CodeTimeout, "request timed out")
		return retErr
	}
	normalized, err := normalizeCareData(data)
	if err != nil {
		retErr = shapeError(err)
		return retErr
	}

	at := c.clock.Now().Unix()
	var writeErr error
	skipped := false
	ran, _ := s.publish(gen, func() error {
		if s.sess != sess || s.state != StateConnected || s.closing || !sess.unsettledSince.IsZero() {
			skipped = true
			return nil
		}
		writeErr = c.recordCare(name, principal, subject, normalized, at)
		return nil
	})
	if writeErr != nil {
		retErr = writeErr
		return retErr
	}
	if !ran || skipped {
		s.mu.Lock()
		closing := s.closing
		s.mu.Unlock()
		switch {
		case closing:
			retErr = Errf(CodeNotConnected, "shutting down")
		case opCtx.Err() != nil:
			retErr = Errf(CodeTimeout, "request timed out")
		default:
			retErr = Errf(CodeNotConnected, "session changed")
		}
		return retErr
	}
	return nil
}

// resolveCareActor snapshots the eligible person the check acts as: the
// principal itself or one cached person under it that the portal has not
// refused. A company, an unknown key or a SwitchNo actor is refused before any
// request.
func (c *Core) resolveCareActor(s *svc, principal Actor, actorID string) (Actor, error) {
	if principal.ID == "" {
		return Actor{}, Errf(CodeBadRequest, "principal is required")
	}
	if actorID == "" || actorID == principal.ID {
		if principal.Kind != "person" {
			return Actor{}, Errf(CodeActorRefused, "the actor is not a person")
		}
		return principal, nil
	}
	if s.ident == nil {
		return Actor{}, Errf(CodeActorRefused, "this service has no other identities")
	}
	rows, err := c.opts.Store.ListActors(s.def.Name(), principal.ID)
	if err != nil {
		return Actor{}, Errf(CodeStorage, "could not read the actor list")
	}
	for _, row := range rows {
		if row.ID != actorID {
			continue
		}
		if row.Kind != "person" {
			return Actor{}, Errf(CodeActorRefused, "the actor is not a person")
		}
		if Switchable(row.Switchable) == SwitchNo {
			return Actor{}, Errf(CodeActorRefused, "the portal does not allow acting as this identity")
		}
		return Actor{ID: row.ID, Name: row.Name, Kind: row.Kind, Relation: row.Relation}, nil
	}
	return Actor{}, Errf(CodeActorRefused, "unknown actor")
}

// careRead calls the registered CareSource once with a panic of the plugin
// contained, so a plugin fault cannot kill the worker.
func careRead(ctx context.Context, cs CareSource, op *Op) (data CareData, err error) {
	defer func() {
		if r := recover(); r != nil {
			data, err = CareData{}, Errf(CodeUpstream, "internal error")
		}
	}()
	return cs.ReadCare(ctx, op)
}

// careSubject verifies the actual subject with the same panic containment as a
// normal operation, so a fault in the plugin's identity calls becomes one fixed
// upstream error instead of escaping the worker.
func careSubject(ctx context.Context, c *Core, s *svc, sess *session, gen uint64, principal Actor, want string) (subject Actor, err error) {
	defer func() {
		if r := recover(); r != nil {
			subject, err = Actor{}, Errf(CodeUpstream, "internal error")
		}
	}()
	return c.ensureSubject(ctx, s, sess, gen, principal, want)
}

// careAuditAllowedLocked reports whether the fixed maintenance audit row of
// this lookup may be written while the state mutex is held. An externally
// canceled lookup (disable, replacement or shutdown) never audits; a lookup
// that confirmed the expiry itself audits exactly once on the generation the
// expiry produced.
func careAuditAllowedLocked(s *svc, gen uint64, sess *session, confirmedExpiry bool) bool {
	if s.closing {
		return false
	}
	if confirmedExpiry {
		return s.gen == gen+1 && s.state == StateNotConnected
	}
	return s.gen == gen && s.sess == sess && s.state == StateConnected
}

// careRefusalExpired reports whether the refusal decision of this lookup
// confirmed that the portal declared the session dead.
func careRefusalExpired(st *refusalState) bool {
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.checked && st.expired
}

// careWorkerError maps an expiry sentinel through the normal confirmation and
// shapes the error to what the core may keep. Before any expiry confirmation
// it checks that the session and generation are still the live ones, so a
// refusal that arrives after disable, replacement or shutdown returns
// not_connected without another portal request.
func (c *Core) careWorkerError(ctx context.Context, st *refusalState, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrMaybeExpired) || errors.Is(err, ErrExpired) {
		if st == nil || st.s == nil {
			return Errf(CodeNotConnected, "session changed")
		}
		st.s.mu.Lock()
		current := st.s.gen == st.gen && st.s.sess == st.sess && st.s.state == StateConnected
		closing := st.s.closing
		st.s.mu.Unlock()
		if closing {
			return Errf(CodeNotConnected, "shutting down")
		}
		if !current {
			return Errf(CodeNotConnected, "session changed")
		}
	}
	err = st.decide(ctx, err)
	return shapeError(err)
}

// auditCareLookup writes the one fixed admin maintenance row of a background
// lookup: source, opaque actor references and outcome only.
func (c *Core) auditCareLookup(service, requested, verified string, lookupErr error, at int64) error {
	outcome := "ok"
	if lookupErr != nil {
		outcome = string(CodeOf(lookupErr))
		if outcome == "" {
			outcome = string(CodeUpstream)
		}
	}
	err := c.opts.Store.AuditEvent(store.AuditRow{
		At:             at,
		Kind:           "admin",
		Agent:          careAuditAgent,
		Service:        service,
		Tool:           careAuditTool,
		RequestedActor: requested,
		VerifiedActor:  verified,
		Outcome:        outcome,
	})
	if err != nil {
		return Errf(CodeStorage, "could not save state")
	}
	return nil
}

// logCareFailure writes one fixed diagnostic line with the service and the
// error code only: no actor, no care value and no plugin text.
func (c *Core) logCareFailure(service string, err error) {
	if c == nil || c.opts.Logger == nil || err == nil {
		return
	}
	code := CodeOf(err)
	if code == "" {
		code = CodeUpstream
	}
	c.opts.Logger.Warn("care check failed", "service", service, "code", string(code))
}

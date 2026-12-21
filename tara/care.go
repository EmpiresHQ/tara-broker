package tara

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/EmpiresHQ/tara-broker/store"
)

// ReportPractice hands verified practice evidence to a scoped client that
// supports it. Clients without the optional PracticeReporter interface ignore
// the report.
func ReportPractice(c Client, evidence PracticeEvidence) error {
	if c == nil {
		return nil
	}
	r, ok := c.(PracticeReporter)
	if !ok {
		return nil
	}
	return r.ReportPractice(evidence)
}

// validPracticeText reports whether one reported identifier contains no
// control characters.
func validPracticeText(v string) bool {
	for _, r := range v {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// normalizePracticeEvidence trims and validates one practice evidence report.
// Every error message is fixed and repeats no reported value.
func normalizePracticeEvidence(ev PracticeEvidence) (PracticeEvidence, error) {
	ev.PracticeReg = strings.TrimSpace(ev.PracticeReg)
	ev.GPCode = strings.TrimSpace(ev.GPCode)
	ev.LocalPractice = strings.TrimSpace(ev.LocalPractice)
	ev.LocalGP = strings.TrimSpace(ev.LocalGP)
	ev.Membership = strings.TrimSpace(ev.Membership)
	switch ev.Membership {
	case "", "member", "former":
	default:
		return PracticeEvidence{}, Errf(CodeBadRequest, "practice report has an invalid membership")
	}
	if ev.PracticeReg != "" && !validPracticeRegCode(ev.PracticeReg) {
		return PracticeEvidence{}, Errf(CodeBadRequest, "practice report has an invalid practice registration")
	}
	if !validPracticeText(ev.GPCode) {
		return PracticeEvidence{}, Errf(CodeBadRequest, "practice report has an invalid GP code")
	}
	if !validPracticeText(ev.LocalPractice) {
		return PracticeEvidence{}, Errf(CodeBadRequest, "practice report has an invalid local practice")
	}
	if !validPracticeText(ev.LocalGP) {
		return PracticeEvidence{}, Errf(CodeBadRequest, "practice report has an invalid local GP")
	}
	if (ev.Membership == "member" || ev.Membership == "former") && ev.LocalPractice == "" {
		return PracticeEvidence{}, Errf(CodeBadRequest, "practice report has no local practice")
	}
	return ev, nil
}

// practiceTarget is the core's trusted binding of one matched target portal's
// scoped client to the verified person's current care assignment, route and
// check sequence at the start of the target operation. A nil target means
// practice reporting is not enabled for the client.
type practiceTarget struct {
	c                     *Core
	s                     *svc
	service, source       string
	gen                   uint64
	sess                  *session
	principal, subject    Actor
	unsettled             bool
	personID              int64
	assignmentID, routeID int64
	checkSeq              int64
}

// checkLive verifies that the target still names the matched target of the
// registered care source's live connected generation, that it is bound to an
// authenticated person and that the subject is settled. It changes nothing.
func (t *practiceTarget) checkLive(opCtx context.Context) error {
	if t == nil || t.c == nil || t.s == nil || t.s.def == nil {
		return Errf(CodeBadRequest, "practice reporting is not enabled")
	}
	if t.service == "" || t.s.def.Name() != t.service ||
		t.source == "" || t.c.careSourceName() != t.source {
		return Errf(CodeBadRequest, "practice reporting is not enabled")
	}
	if t.personID <= 0 || t.assignmentID <= 0 || t.routeID <= 0 || t.checkSeq <= 0 {
		return Errf(CodeBadRequest, "practice reporting is not enabled")
	}
	if t.principal.ID == "" || t.subject.ID == "" {
		return Errf(CodeBadRequest, "practice report is not authenticated")
	}
	if t.subject.Kind != "person" {
		return Errf(CodeBadRequest, "practice report is not a person")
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

// bindPracticeTarget snapshots the matched target binding for one target
// operation: the verified person's current care assignment, route and check
// sequence, bound only when this service is the plugin the stored route's
// platform claims route to.
func (c *Core) bindPracticeTarget(s *svc, sess *session, gen uint64, principal, subject Actor, unsettled bool) *practiceTarget {
	if c == nil || s == nil || s.def == nil || c.platforms == nil || c.opts.Store == nil {
		return nil
	}
	source := c.careSourceName()
	name := s.def.Name()
	if source == "" || name == "" || source == name {
		return nil
	}
	if principal.ID == "" || subject.ID == "" || subject.Kind != "person" {
		return nil
	}
	code := subject.ID
	if name == "eesti" && strings.HasPrefix(code, "EE") {
		code = code[len("EE"):]
	}
	if len(code) != 11 {
		return nil
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return nil
		}
	}
	identity, err := c.opts.Store.KnownIdentity(code)
	if err != nil || identity.PersonID <= 0 {
		return nil
	}
	page, err := c.opts.Store.CareHistory(identity.PersonID, source, 0, 1)
	if err != nil || page.Current == nil {
		return nil
	}
	current := page.Current
	matched, _ := c.platforms.Match(current.PlatformHost, current.PracticeReg)
	if matched != name {
		return nil
	}
	return &practiceTarget{
		c: c, s: s, service: name, source: source,
		gen: gen, sess: sess, principal: principal, subject: subject,
		unsettled: unsettled,
		personID:  identity.PersonID, assignmentID: current.AssignmentID,
		routeID: current.RouteID, checkSeq: current.CheckSeq,
	}
}

// ReportPractice validates one practice evidence report of a matched target
// operation and applies it to the snapshot bound when the operation started.
// Only the target's verified same-person operation client may report; closed,
// unbound, unsettled and malformed reports are refused with fixed errors.
func (c *client) ReportPractice(evidence PracticeEvidence) error {
	if c == nil || c.sess == nil || c.def == nil {
		return Errf(CodeBadRequest, "client is not usable")
	}
	if c.closed != nil && c.closed.Load() {
		return Errf(CodeBadRequest, "operation is over")
	}
	t := c.practice
	if t == nil {
		return Errf(CodeBadRequest, "practice reporting is not enabled")
	}
	if err := t.checkLive(c.opCtx); err != nil {
		return err
	}
	normalized, err := normalizePracticeEvidence(evidence)
	if err != nil {
		return err
	}
	return c.commitPractice(t, normalized)
}

// commitPractice applies one validated report under the generation guard. A
// snapshot that no longer matches the stored route (a concurrent Health check
// won the race) is dropped without changing anything; an actual storage
// failure is reported.
func (c *client) commitPractice(t *practiceTarget, evidence PracticeEvidence) error {
	check := store.PracticeCheck{
		PersonID: t.personID, AssignmentID: t.assignmentID,
		RouteID: t.routeID, CheckSeq: t.checkSeq,
		Service:       t.service,
		LocalPractice: evidence.LocalPractice, LocalGP: evidence.LocalGP,
		PracticeReg: evidence.PracticeReg, GPCode: evidence.GPCode,
		Membership: evidence.Membership,
	}
	var applyErr error
	stored := false
	ran, _ := t.s.publish(t.gen, func() error {
		if t.s.sess != t.sess || t.s.state != StateConnected || t.s.closing {
			return nil
		}
		if t.sess != nil && !t.sess.unsettledSince.IsZero() {
			return nil
		}
		stored = true
		applyErr = t.c.applyPractice(check)
		return nil
	})
	if !ran || !stored {
		return Errf(CodeNotConnected, "session changed")
	}
	return applyErr
}

// applyPractice writes one practice check through the store. A stale snapshot
// is dropped silently; any other failure is a storage failure.
func (c *Core) applyPractice(check store.PracticeCheck) error {
	if c == nil || c.opts.Store == nil {
		return Errf(CodeStorage, "could not save state")
	}
	err := c.opts.Store.ApplyPracticeEvidence(check)
	if err == nil || errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return Errf(CodeStorage, "could not save state")
}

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

// ReportPractitionerRefusal hands a confirmed practitioner refusal to a scoped
// client that supports it. Clients without the optional CareReporter
// interface ignore the report.
func ReportPractitionerRefusal(c Client) error {
	if c == nil {
		return nil
	}
	r, ok := c.(CareReporter)
	if !ok {
		return nil
	}
	return r.ReportPractitionerRefusal()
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

// careSourceFor reports whether s is the registered care source without
// calling any method of the plugin, so it is safe while the state mutex is
// held.
func (c *Core) careSourceFor(s *svc) bool {
	if c == nil || s == nil || s.def == nil {
		return false
	}
	name := ""
	for _, candidate := range c.order {
		if c.svcs[candidate] == s {
			name = candidate
			break
		}
	}
	return name != "" && c.careSourceName() == name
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

// ReportPractitionerRefusal records one confirmed practitioner refusal under
// the same verified care scope and generation guard as a successful care
// observation. Within one operation it writes at most once; a closed client,
// an unsettled subject or a missing care binding is refused with a fixed error.
func (c *client) ReportPractitionerRefusal() error {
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
	c.careMu.Lock()
	defer c.careMu.Unlock()
	if c.hasRefusal {
		return nil
	}
	if err := c.commitPractitionerRefusal(t); err != nil {
		return err
	}
	c.hasRefusal = true
	return nil
}

// commitPractitionerRefusal writes one confirmed refusal at the injected clock
// time inside the generation guard. A stale generation or a session that is no
// longer connected stores nothing.
func (c *client) commitPractitionerRefusal(t *careTarget) error {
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
		writeErr = t.c.recordPractitionerRefusal(t.principal, t.subject, at)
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

// recordPractitionerRefusal writes one confirmed refusal through the store's
// verified scope at the injected clock time. Ineligible scope is skipped; an
// actual storage failure is reported.
func (c *Core) recordPractitionerRefusal(principal, subject Actor, at int64) error {
	if c == nil || c.opts.Store == nil {
		return Errf(CodeStorage, "could not save state")
	}
	err := c.opts.Store.RecordPractitionerRefusal(principal.ID, subject.ID, at)
	if err == nil || errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return Errf(CodeStorage, "could not save state")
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
	cl.care = &careTarget{
		c: c, s: s, service: name, gen: gen, sess: sess,
		principal: principal, subject: subject,
	}
	st.cl = cl
	data, err := careRead(opCtx, cs, &Op{Client: cl, Subject: subject, Principal: principal, Now: now, Contact: c.ownerContact(), refusal: st})
	if err != nil {
		wasExpiry := errors.Is(err, ErrMaybeExpired) || errors.Is(err, ErrExpired)
		retErr = c.careWorkerError(opCtx, st, err)
		confirmedExpiry = careRefusalExpired(st)
		if wasExpiry && CodeOf(retErr) == CodeResourceDenied {
			if rerr := cl.ReportPractitionerRefusal(); rerr != nil && CodeOf(rerr) == CodeNotConnected {
				retErr = rerr
			}
		}
		if lerr := cl.takeCareErr(); lerr != nil {
			retErr = lerr
		}
		cl.closed.Store(true)
		return retErr
	}
	cl.closed.Store(true)
	if lerr := cl.takeCareErr(); lerr != nil {
		retErr = lerr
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

// carePassInterval is the daily cadence of the background care
// change-detection pass while the service stays connected.
const carePassInterval = 24 * time.Hour

// armCarePassLocked schedules one immediate, generation-bound background care
// pass for the service's new session. It resets any earlier pass state and
// clears the discovery marker until a fresh principal-scoped discovery
// succeeds in this generation. Call it with s.mu held.
func (c *Core) armCarePassLocked(s *svc, now time.Time) {
	if !c.careSourceFor(s) {
		return
	}
	s.careDue = now
	s.careStart = time.Time{}
	s.careRemaining = nil
	s.careTried = nil
	s.careActive = false
	s.careRosterOK = false
}

// clearCareLocked drops any scheduled or running background care pass. Call it
// with s.mu held.
func (s *svc) clearCareLocked() {
	s.careDue = time.Time{}
	s.careStart = time.Time{}
	s.careRemaining = nil
	s.careTried = nil
	s.careActive = false
	s.careRosterOK = false
}

// careDueLocked reports whether a care check is due right now: either a pass
// is in progress (its pending actors still need a turn or reconciling) or the
// next pass's due time has come. Call it with s.mu held.
func (s *svc) careDueLocked(now time.Time) bool {
	if s.careActive {
		return true
	}
	return !s.careDue.IsZero() && !now.Before(s.careDue)
}

// finishCarePassLocked marks the current pass over and anchors the next one
// 24 h after anchor (the pass that just ran), or clears the schedule when the
// anchor is zero. Call it with s.mu held.
func (s *svc) finishCarePassLocked(anchor time.Time) {
	s.careActive = false
	s.careRemaining = nil
	s.careTried = nil
	s.careStart = time.Time{}
	if anchor.IsZero() {
		s.careDue = time.Time{}
		return
	}
	s.careDue = anchor.Add(carePassInterval)
}

// careOverdueLocked reports whether the active pass's daily anchor has been
// reached or passed, so the daily work that became due must be coalesced with
// recovery into one fresh pass anchored at the new time. Ordinary foreground
// delays under the daily interval never qualify. Call it with s.mu held.
func (s *svc) careOverdueLocked(now time.Time) bool {
	return !s.careStart.IsZero() && !now.Before(s.careStart.Add(carePassInterval))
}

// careActors lists the principal followed by the distinct verified eligible
// people of the current authorized actor cache. Only the independently proved
// principal is included when no principal-scoped discovery succeeded in this
// generation. Nothing is read while the state mutex is held.
func (c *Core) careActors(s *svc, gen uint64) (actors []string, principal Actor, ready, havePrincipal bool) {
	s.mu.Lock()
	if s.gen != gen || s.state != StateConnected || s.sess == nil || s.closing {
		s.mu.Unlock()
		return nil, Actor{}, false, false
	}
	if s.principal == nil || s.principal.ID == "" {
		s.mu.Unlock()
		return nil, Actor{}, true, false
	}
	principal = *s.principal
	rosterOK := s.careRosterOK
	s.mu.Unlock()

	actors = []string{principal.ID}
	if !rosterOK {
		return actors, principal, true, true
	}
	rows, err := c.opts.Store.ListActors(s.def.Name(), principal.ID)
	if err != nil {
		return actors, principal, true, true
	}
	seen := map[string]bool{principal.ID: true}
	for _, row := range rows {
		if row.ID == "" || seen[row.ID] || row.Kind != "person" ||
			Switchable(row.Switchable) == SwitchNo {
			continue
		}
		seen[row.ID] = true
		actors = append(actors, row.ID)
	}
	return actors, principal, true, true
}

// careTurn starts the next background pass when its due time has come, or
// continues the active pass. It runs on the service's worker, so the state
// mutex is not held; everything it changes goes through publish with the
// generation it was decided for. Between actors the worker returns to next, so
// expiry, recovery, persistence, refresh, discovery and queued work all get
// their turn first.
func (c *Core) careTurn(s *svc, gen uint64) {
	if !c.careSourceFor(s) {
		return
	}

	s.mu.Lock()
	if s.gen != gen || s.state != StateConnected || s.sess == nil || s.closing {
		s.mu.Unlock()
		return
	}
	if s.careActive {
		s.mu.Unlock()
		c.continueCarePass(s, gen)
		return
	}
	if s.careDue.IsZero() || c.clock.Now().Before(s.careDue) {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	actors, principal, ready, havePrincipal := c.careActors(s, gen)
	if !ready {
		return
	}
	now := c.clock.Now()
	if !havePrincipal {
		s.publish(gen, func() error {
			if s.state == StateConnected && s.sess != nil {
				s.careDue = now.Add(carePassInterval)
			}
			return nil
		})
		return
	}

	started := false
	ran, _ := s.publish(gen, func() error {
		if s.state != StateConnected || s.sess == nil || s.closing {
			return nil
		}
		if s.principal == nil || s.principal.ID != principal.ID {
			return nil
		}
		if s.careActive || s.careDue.IsZero() || now.Before(s.careDue) {
			return nil
		}
		s.careActive = true
		s.careStart = now
		s.careDue = time.Time{}
		s.careRemaining = actors
		s.careTried = make(map[string]bool)
		started = true
		return nil
	})
	if !ran || !started {
		return
	}
	c.continueCarePass(s, gen)
}

// continueCarePass reconciles the pending roster of the active pass with the
// current authorized cache and discovery outcome, dropping actors already
// attempted in this pass, and performs at most one actor's check. A clock jump
// that left the pass overdue is coalesced with recovery and one fresh pass
// anchored at the new time instead of finishing the overdue roster and
// starting another pass right away.
func (c *Core) continueCarePass(s *svc, gen uint64) {
	now := c.clock.Now()
	s.mu.Lock()
	if s.gen != gen || s.state != StateConnected || s.sess == nil || s.closing || !s.careActive {
		s.mu.Unlock()
		return
	}
	if s.careOverdueLocked(now) {
		s.mu.Unlock()
		c.timeJump(s, gen)
		return
	}
	s.mu.Unlock()

	actors, principal, ready, havePrincipal := c.careActors(s, gen)
	if !ready {
		return
	}
	nextActor := ""
	ran, _ := s.publish(gen, func() error {
		if s.state != StateConnected || s.sess == nil || s.closing || !s.careActive {
			return nil
		}
		if s.principal == nil || s.principal.ID != principal.ID {
			return nil
		}
		if !havePrincipal {
			s.finishCarePassLocked(s.careStart)
			return nil
		}
		// Reconcile the pending actors with the current authorized cache and
		// the latest discovery outcome, never repeating an actor already
		// attempted in this pass.
		pending := make([]string, 0, len(actors))
		for _, id := range actors {
			if id == "" || s.careTried[id] {
				continue
			}
			pending = append(pending, id)
		}
		if len(pending) == 0 {
			s.finishCarePassLocked(s.careStart)
			return nil
		}
		nextActor = pending[0]
		if s.careTried == nil {
			s.careTried = make(map[string]bool)
		}
		s.careTried[nextActor] = true
		s.careRemaining = pending[1:]
		return nil
	})
	if !ran || nextActor == "" {
		return
	}
	c.runCareActor(s, gen, nextActor)
}

// runCareActor performs one background care lookup and closes the pass when
// that was its last actor, anchoring the next pass one day after this one. If
// the last actor's read crossed the pass's daily anchor, the overdue work goes
// through the same recovery and coalesced fresh pass as a jump during an
// earlier actor instead of postponing it until tomorrow.
func (c *Core) runCareActor(s *svc, gen uint64, actorID string) {
	_ = c.careWorkerCheck(s, gen, actorID)
	now := c.clock.Now()
	overdue := false
	last := false
	ran, _ := s.publish(gen, func() error {
		if !s.careActive || len(s.careRemaining) > 0 {
			return nil
		}
		last = true
		if s.careOverdueLocked(now) {
			overdue = true
			return nil
		}
		s.finishCarePassLocked(s.careStart)
		return nil
	})
	if ran && last && overdue {
		c.timeJump(s, gen)
	}
}

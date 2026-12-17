package tara

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
)

// ReportSelf hands a verified self observation to a scoped client that
// supports it. Clients without the optional SelfReporter interface ignore the
// report.
func ReportSelf(c Client, actor Actor, phoneHint string) error {
	if c == nil {
		return nil
	}
	r, ok := c.(SelfReporter)
	if !ok {
		return nil
	}
	return r.ReportSelf(actor, phoneHint)
}

// selfReport is one normalized verified-self observation staged on a scoped
// client for the core to consume after the callback succeeds.
type selfReport struct {
	actor     Actor
	phoneHint string
}

// validSelfPhone reports whether phone is an E.164 number: a plus, then eight
// to fifteen digits with a nonzero first digit.
func validSelfPhone(phone string) bool {
	if len(phone) < 9 || len(phone) > 16 || phone[0] != '+' {
		return false
	}
	if phone[1] == '0' {
		return false
	}
	for i := 1; i < len(phone); i++ {
		if phone[i] < '0' || phone[i] > '9' {
			return false
		}
	}
	return true
}

// normalizeSelfReport validates and normalizes one self report. The messages
// are fixed and never repeat an id or a phone number.
func normalizeSelfReport(actor Actor, phoneHint string) (selfReport, error) {
	actor.ID = strings.TrimSpace(actor.ID)
	actor.Name = strings.TrimSpace(actor.Name)
	actor.Kind = strings.ToLower(strings.TrimSpace(actor.Kind))
	actor.Relation = strings.TrimSpace(actor.Relation)
	phoneHint = strings.TrimSpace(phoneHint)
	if actor.ID == "" {
		return selfReport{}, Errf(CodeBadRequest, "self report needs an actor id")
	}
	if actor.Kind == "" {
		actor.Kind = "person"
	}
	if actor.Kind != "person" {
		return selfReport{}, Errf(CodeBadRequest, "self report is not a person")
	}
	if actor.Relation == "" {
		actor.Relation = "SELF"
	}
	if phoneHint != "" && !validSelfPhone(phoneHint) {
		return selfReport{}, Errf(CodeBadRequest, "phone hint is not a phone number")
	}
	return selfReport{actor: actor, phoneHint: phoneHint}, nil
}

// mergeSelfReport merges two reports of the same person. Two different codes
// or two different nonblank phone hints are contradictions; names merge by the
// equal-time rule of contracts section 4.
func mergeSelfReport(a, b selfReport) (selfReport, bool) {
	if a.actor.ID != b.actor.ID || a.actor.Kind != b.actor.Kind {
		return a, false
	}
	switch {
	case a.actor.Name == "":
		a.actor.Name = b.actor.Name
	case b.actor.Name != "" && b.actor.Name < a.actor.Name:
		a.actor.Name = b.actor.Name
	}
	if a.actor.Relation == "" {
		a.actor.Relation = b.actor.Relation
	}
	switch {
	case a.phoneHint == "":
		a.phoneHint = b.phoneHint
	case b.phoneHint != "" && a.phoneHint != b.phoneHint:
		return a, false
	}
	return a, true
}

// selfConflictError is the fixed identity failure of a report that names
// someone else, contradicts the staged one, or cannot be believed.
func selfConflictError() error {
	return Errf(CodeUpstream, "reported identity does not match the principal")
}

// selfCanceledError is the fixed rejection of a reporting callback whose
// context ended before its evidence could be consumed.
func selfCanceledError() error {
	return Errf(CodeTimeout, "self report was canceled")
}

// ReportSelf stages one verified self observation on the scoped client. A
// contradiction latches the client so that the callback's result and evidence
// are refused even when the plugin ignores the error.
func (c *client) ReportSelf(actor Actor, phoneHint string) error {
	if c == nil || c.sess == nil || c.def == nil {
		return Errf(CodeBadRequest, "client is not usable")
	}
	if c.closed != nil && c.closed.Load() {
		return Errf(CodeBadRequest, "operation is over")
	}
	rep, err := normalizeSelfReport(actor, phoneHint)
	if err != nil {
		return err
	}
	c.obsMu.Lock()
	defer c.obsMu.Unlock()
	if c.obsConflict {
		return Errf(CodeBadRequest, "conflicting self report")
	}
	if !c.hasObs {
		c.hasObs, c.obs = true, rep
		return nil
	}
	merged, ok := mergeSelfReport(c.obs, rep)
	if !ok {
		c.obsConflict = true
		return Errf(CodeBadRequest, "conflicting self report")
	}
	c.obs = merged
	return nil
}

// takeSelf removes and returns the staged report of the client, if any, and
// whether a contradiction was latched during the callback.
func (c *client) takeSelf() (selfReport, bool, bool) {
	if c == nil {
		return selfReport{}, false, false
	}
	c.obsMu.Lock()
	defer c.obsMu.Unlock()
	conflict := c.obsConflict
	if !c.hasObs {
		return selfReport{}, false, conflict
	}
	rep := c.obs
	c.hasObs, c.obs = false, selfReport{}
	return rep, true, conflict
}

// sameSelfID reports whether a reported self id names the established
// principal. For eesti one EE prefix is ignored, as contracts section 4 says.
func sameSelfID(service, principalID, reportID string) bool {
	if principalID == "" || reportID == "" {
		return false
	}
	if principalID == reportID {
		return true
	}
	if service != "eesti" {
		return false
	}
	return strings.TrimPrefix(principalID, "EE") == strings.TrimPrefix(reportID, "EE")
}

// validateSelfReport checks a staged report against the independently
// established principal. A disagreement is an identity failure with a fixed
// message.
func validateSelfReport(service string, principal Actor, rep selfReport) error {
	if principal.ID == "" {
		return Errf(CodeBadRequest, "principal is required")
	}
	if principal.Kind != "" && principal.Kind != "person" {
		return selfConflictError()
	}
	if !sameSelfID(service, principal.ID, rep.actor.ID) {
		return selfConflictError()
	}
	return nil
}

// recordSelf writes one validated report through the store's guarded
// observation path at the injected clock time. Ineligible observations (opaque
// keys, companies) are skipped; an actual storage failure is reported.
func (c *Core) recordSelf(name string, principal Actor, rep selfReport, at time.Time) error {
	row := store.ActorRow{
		ID:         rep.actor.ID,
		Name:       rep.actor.Name,
		Kind:       "person",
		Relation:   rep.actor.Relation,
		Switchable: string(SwitchUnknown),
		CheckedAt:  at.Unix(),
	}
	err := c.opts.Store.ObservePerson(name, principal.ID, row, rep.phoneHint)
	if err == nil || errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return Errf(CodeStorage, "could not save state")
}

// selfPrincipal returns the service's established principal, if it has one.
func (s *svc) selfPrincipal() (Actor, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.principal == nil || s.principal.ID == "" {
		return Actor{}, false
	}
	return *s.principal, true
}

// consumeToolSelf validates and records the report staged on a tool handler's
// client under the current-session guard. Reports from a failed, canceled or
// stale operation are dropped.
func (c *Core) consumeToolSelf(ctx context.Context, s *svc, sess *session, gen uint64, principal Actor, cl *client) error {
	report, has, conflict := cl.takeSelf()
	if conflict {
		return selfConflictError()
	}
	if !has {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return selfCanceledError()
	}
	name := s.def.Name()
	if err := validateSelfReport(name, principal, report); err != nil {
		return err
	}
	at := c.clock.Now()
	var writeErr error
	ran, _ := s.publish(gen, func() error {
		if ctx != nil && ctx.Err() != nil {
			writeErr = selfCanceledError()
			return nil
		}
		if s.sess != sess || s.state != StateConnected {
			return nil
		}
		writeErr = c.recordSelf(name, principal, report, at)
		return nil
	})
	if writeErr != nil {
		return writeErr
	}
	if !ran {
		return nil
	}
	return nil
}

package tara

import (
	"context"
	"errors"
	"strings"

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

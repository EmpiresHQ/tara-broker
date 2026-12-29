package router

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The assistant card login tool and its fixed bounds and reasons.
const (
	toolLoginWithCard = "login_with_card"

	cardFailureWindow = 10 * time.Minute

	cardConnectedState  = "connected"
	cardInProgressState = "in_progress"

	cardDeniedText        = "login is not allowed for this token"
	cardDisabledText      = "the service is disabled"
	cardUnavailableText   = "ID card login is not available for this service"
	cardSwitchOffText     = "ID card login is switched off for this service; the owner must turn it on"
	cardNotEnrolledText   = "no ID card owner is enrolled for this service; the owner must log in with the card on the dashboard"
	cardSuspendedText     = "ID card login is suspended for this service; the owner must act on the dashboard"
	cardLockedText        = "the ID card is locked; the owner must unlock it"
	cardBusyText          = "the card is busy, wait and try again"
	cardNoPINText         = "no usable ID card PIN1 is stored; the owner must enter it on the dashboard"
	cardPINUnreadableText = "the stored ID card PIN1 cannot be used; the owner must enter it on the dashboard"
	cardWaitText          = "too many card login attempts, wait"
	cardUnclearText       = "the portal session could not be checked, try again later"
	cardCancelledText     = "the card login request was cancelled"
	cardReplacedText      = "the card login was replaced"
	cardNotWaitingText    = "service is not waiting for a login"
)

const loginWithCardOutputSchema = `{"type":"object","properties":{` +
	`"state":{"type":"string","enum":["connected","in_progress"]}},` +
	`"required":["state"],"additionalProperties":false}`

type loginWithCardArgs struct {
	Service string `json:"service"`
}

type loginWithCardAnswer struct {
	State string `json:"state"`
}

// registerLoginWithCardOn adds the assistant card login tool when a compatible
// card helper is present.
func (r *Router) registerLoginWithCardOn(server *mcp.Server) {
	server.AddTool(&mcp.Tool{
		Name: toolLoginWithCard,
		Description: "Asks the broker to log in by the owner's ID card on a disconnected " +
			"service when card login is switched on and an owner is enrolled. It starts or " +
			"joins the broker's own card attempt, waits up to fifty seconds and answers " +
			"connected, in progress, or a fixed reason. It never changes the card switch, " +
			"PIN, lock or login method.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"service":{"type":"string","description":"the service name from list_services"}},` +
			`"required":["service"],"additionalProperties":false}`),
		OutputSchema: json.RawMessage(loginWithCardOutputSchema),
	}, r.handleLoginWithCard)
}

// decodeLoginWithCardArgs decodes the closed service-only argument object and
// rejects duplicate members.
func decodeLoginWithCardArgs(raw json.RawMessage) (loginWithCardArgs, error) {
	if loginArgsHaveDuplicate(raw) {
		return loginWithCardArgs{}, tara.Errf(tara.CodeBadRequest, "invalid arguments")
	}
	var in loginWithCardArgs
	if err := service.DecodeArgs(raw, &in); err != nil {
		return loginWithCardArgs{}, err
	}
	return in, nil
}

// handleLoginWithCard starts or joins one assistant card login. Every refusal
// carries only a fixed reason; admission and completion are audited with the
// calling token, the service and the result.
func (r *Router) handleLoginWithCard(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if !r.opt.Store.Healthy() {
		return storageRefusal()
	}
	a, err := r.agentFrom(ctx, req)
	if err != nil {
		return errResult(err)
	}
	deny := func(serviceName string, err error) (*mcp.CallToolResult, error) {
		return r.failAudited(a, "denied", serviceName, toolLoginWithCard, "", err)
	}
	if r.opt.Card == nil {
		return deny("", tara.Errf(tara.CodeDenied, cardUnavailableText))
	}
	in, derr := decodeLoginWithCardArgs(argsOf(req))
	if derr != nil {
		return deny("", derr)
	}
	if in.Service == "" {
		return deny("", tara.Errf(tara.CodeBadRequest, "service is required"))
	}
	serviceKnown := r.knowsLoginService(in.Service)
	auditService := ""
	if serviceKnown {
		auditService = in.Service
	}
	fresh, ok, rerr := r.reload(a)
	if rerr != nil {
		r.logError("router: cannot check the token", rerr)
		return r.failAudited(a, "call", auditService, toolLoginWithCard, "",
			tara.Errf(tara.CodeStorage, "could not check the token"))
	}
	if !ok {
		return deny(auditService, tara.Errf(tara.CodeDenied, cardDeniedText))
	}
	if !serviceKnown {
		return deny("", tara.Errf(tara.CodeDenied, "no access to this service"))
	}
	st, serr := r.opt.Broker.Status(in.Service)
	if serr != nil {
		r.logError("router: cannot read the status of a service", serr)
		return r.failAudited(a, "call", auditService, toolLoginWithCard, "", serr)
	}
	if st.State == tara.StateDisabled {
		return deny(auditService, tara.Errf(tara.CodeDenied, cardDisabledText))
	}
	if r.locked() {
		return deny(auditService, lockedRefusal())
	}
	cs, csErr := r.opt.Store.CardState(in.Service)
	csKnown := csErr == nil
	if csErr != nil && !errors.Is(csErr, store.ErrNotFound) {
		r.logError("router: cannot read the card state of a service", csErr)
		return r.failAudited(a, "call", auditService, toolLoginWithCard, "",
			tara.Errf(tara.CodeStorage, "could not read the card state"))
	}

	var audit *cardCallAudit
	openAudit := func(principal string) (*mcp.CallToolResult, error) {
		id, aerr := r.opt.Store.AuditBegin(store.AuditRow{
			At:      r.opt.Clock.Now().Unix(),
			Agent:   fresh.label,
			Service: auditService,
			Tool:    toolLoginWithCard,
		})
		if aerr != nil {
			r.logError("router: cannot open the audit row of a card login call", aerr)
			return auditRefusal()
		}
		audit = &cardCallAudit{r: r, id: id, verified: principal}
		return nil, nil
	}
	finishAudit := func(outcome string) (*mcp.CallToolResult, error) {
		if audit == nil || audit.closed {
			return nil, nil
		}
		if ferr := audit.finish(outcome); ferr != nil {
			r.logError("router: cannot finish the audit row of a card login call", ferr)
			return auditRefusal()
		}
		return nil, nil
	}
	failAfterAudit := func(err error) (*mcp.CallToolResult, error) {
		if res, ferr := finishAudit(string(tara.CodeOf(err))); res != nil {
			return res, ferr
		}
		return errResult(err)
	}
	answerAfterAudit := func(state string) (*mcp.CallToolResult, error) {
		if res, aerr := finishAudit(state); res != nil {
			return res, aerr
		}
		return okResult(loginWithCardAnswer{State: state})
	}
	defer func() {
		if audit != nil && !audit.closed {
			_ = audit.finish(string(tara.CodeUpstream))
		}
	}()
	checkFailure := func() error {
		return tara.Errf(tara.CodeUpstream, cardUnclearText)
	}
	checkSession := func(deadline time.Time) (bool, error) {
		checker, ok := r.opt.Broker.(interface {
			CheckStoredSession(context.Context, string) (bool, error)
		})
		if !ok {
			return false, checkFailure()
		}
		checkCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		type checkReply struct {
			live bool
			err  error
		}
		replyCh := make(chan checkReply, 1)
		go func() {
			live, cerr := checker.CheckStoredSession(checkCtx, in.Service)
			replyCh <- checkReply{live: live, err: cerr}
		}()
		for {
			if ctx.Err() != nil || !r.opt.Clock.Now().Before(deadline) {
				cancel()
				return false, checkFailure()
			}
			remaining := deadline.Sub(r.opt.Clock.Now())
			step := tara.LoginPoll
			if remaining < step {
				step = remaining
			}
			if step <= 0 {
				cancel()
				return false, checkFailure()
			}
			select {
			case got := <-replyCh:
				if !r.opt.Clock.Now().Before(deadline) {
					cancel()
					return false, checkFailure()
				}
				if got.err != nil {
					r.logError("router: cannot check the stored session", got.err)
					return false, checkFailure()
				}
				return got.live, nil
			case <-ctx.Done():
				cancel()
				return false, checkFailure()
			case <-r.opt.Clock.After(step):
			}
		}
	}
	authorizeConnected := func() (*mcp.CallToolResult, error) {
		cur, valid, rerr := r.reload(a)
		if rerr != nil {
			r.logError("router: cannot check the token", rerr)
			return failAfterAudit(tara.Errf(tara.CodeStorage, "could not check the token"))
		}
		if !valid {
			return failAfterAudit(tara.Errf(tara.CodeDenied, cardDeniedText))
		}
		curStatus, serr := r.opt.Broker.Status(in.Service)
		if serr != nil {
			r.logError("router: cannot read the status of a service", serr)
			return failAfterAudit(serr)
		}
		principal := curStatus.PrincipalID()
		if curStatus.State != tara.StateConnected || principal == "" {
			return failAfterAudit(tara.Errf(tara.CodeDenied, cardDeniedText))
		}
		allowed, cerr := r.opt.Store.CanCardLogin(cur.tokenID, in.Service, principal)
		if cerr != nil {
			r.logError("router: cannot check the login authorization", cerr)
			return failAfterAudit(tara.Errf(tara.CodeStorage, "could not check the login authorization"))
		}
		if !allowed {
			return failAfterAudit(tara.Errf(tara.CodeDenied, cardDeniedText))
		}
		if audit != nil {
			audit.verified = principal
		}
		return nil, nil
	}
	refreshAfterSession := func() (tara.Status, store.CardState, bool, error) {
		st2, err := r.opt.Broker.Status(in.Service)
		if err != nil {
			return st2, store.CardState{}, false, err
		}
		cs2, cerr := r.opt.Store.CardState(in.Service)
		known := cerr == nil
		if cerr != nil && !errors.Is(cerr, store.ErrNotFound) {
			return st2, store.CardState{}, false, tara.Errf(tara.CodeStorage, "could not read the card state")
		}
		return st2, cs2, known, nil
	}

	if st.State == tara.StateLoggingIn {
		view := r.opt.Broker.Login(in.Service)
		if view.AttemptID != "" && view.Source == tara.AgentCard &&
			(view.State == loginPendingState || view.State == loginVerifyingState) {
			principal := cs.Owner
			if principal == "" {
				principal = st.PrincipalID()
			}
			if principal == "" {
				return deny(auditService, tara.Errf(tara.CodeDenied, cardDeniedText))
			}
			allowed, cerr := r.opt.Store.CanCardLogin(fresh.tokenID, in.Service, principal)
			if cerr != nil {
				r.logError("router: cannot check the login authorization", cerr)
				return r.failAudited(a, "call", auditService, toolLoginWithCard, "",
					tara.Errf(tara.CodeStorage, "could not check the login authorization"))
			}
			if !allowed {
				return deny(auditService, tara.Errf(tara.CodeDenied, cardDeniedText))
			}
			deadline := r.opt.Clock.Now().Add(loginStatusWait)
			if res, aerr := openAudit(principal); res != nil {
				return res, aerr
			}
			return r.startCardAttempt(ctx, fresh, in.Service, principal, view.AttemptID, audit, deadline, authorizeConnected)
		}
		return deny(auditService, tara.Errf(tara.CodeDenied, "another login attempt is in progress"))
	}
	if !cardToolStateAllowed(st.State) && st.State != tara.StateConnected {
		return deny(auditService, tara.Errf(tara.CodeBadRequest, cardNotWaitingText))
	}

	principal := cs.Owner
	if st.State == tara.StateConnected {
		principal = st.PrincipalID()
		if principal == "" {
			principal = cs.Owner
		}
	}
	if principal == "" {
		principal = st.PrincipalID()
	}
	if principal == "" {
		return deny(auditService, tara.Errf(tara.CodeDenied, cardDeniedText))
	}
	allowed, cerr := r.opt.Store.CanCardLogin(fresh.tokenID, in.Service, principal)
	if cerr != nil {
		r.logError("router: cannot check the login authorization", cerr)
		return r.failAudited(a, "call", auditService, toolLoginWithCard, "",
			tara.Errf(tara.CodeStorage, "could not check the login authorization"))
	}
	if !allowed {
		return deny(auditService, tara.Errf(tara.CodeDenied, cardDeniedText))
	}

	if st.State == tara.StateConnected {
		deadline := r.opt.Clock.Now().Add(loginStatusWait)
		if res, aerr := openAudit(principal); res != nil {
			return res, aerr
		}
		live, checkErr := checkSession(deadline)
		if checkErr != nil {
			return failAfterAudit(checkErr)
		}
		if live {
			if res, aerr := authorizeConnected(); res != nil {
				return res, aerr
			}
			return answerAfterAudit(cardConnectedState)
		}
		st, cs, csKnown, serr = refreshAfterSession()
		if serr != nil {
			return failAfterAudit(serr)
		}
		if st.State == tara.StateConnected {
			if res, aerr := authorizeConnected(); res != nil {
				return res, aerr
			}
			return answerAfterAudit(cardConnectedState)
		}
		if st.State == tara.StateDisabled {
			return failAfterAudit(tara.Errf(tara.CodeDenied, cardDisabledText))
		}
		if st.State == tara.StateLoggingIn {
			return failAfterAudit(tara.Errf(tara.CodeDenied, "another login attempt is in progress"))
		}
		if !cardToolStateAllowed(st.State) {
			return failAfterAudit(tara.Errf(tara.CodeBadRequest, cardNotWaitingText))
		}
		principal = cs.Owner
		if principal == "" {
			principal = st.PrincipalID()
		}
		if principal == "" {
			return failAfterAudit(tara.Errf(tara.CodeDenied, cardDeniedText))
		}
		allowed, cerr = r.opt.Store.CanCardLogin(fresh.tokenID, in.Service, principal)
		if cerr != nil {
			r.logError("router: cannot check the login authorization", cerr)
			return failAfterAudit(tara.Errf(tara.CodeStorage, "could not check the login authorization"))
		}
		if !allowed {
			return failAfterAudit(tara.Errf(tara.CodeDenied, cardDeniedText))
		}
		if err := r.cardToolAvailability(in.Service, principal, st, cs, csKnown); err != nil {
			return failAfterAudit(err)
		}
		if !r.opt.Clock.Now().Before(deadline) {
			return failAfterAudit(checkFailure())
		}
		return r.startCardAttempt(ctx, fresh, in.Service, principal, "", audit, deadline, authorizeConnected)
	}

	// A disconnected or recovering portal: check any stored session before
	// asking for a PIN or other card conditions. Grant and broker-lock checks
	// already passed above.
	deadline := r.opt.Clock.Now().Add(loginStatusWait)
	if res, aerr := openAudit(principal); res != nil {
		return res, aerr
	}
	live, checkErr := checkSession(deadline)
	if checkErr != nil {
		return failAfterAudit(checkErr)
	}
	if live {
		if res, aerr := authorizeConnected(); res != nil {
			return res, aerr
		}
		return answerAfterAudit(cardConnectedState)
	}
	st, cs, csKnown, serr = refreshAfterSession()
	if serr != nil {
		return failAfterAudit(serr)
	}
	if st.State == tara.StateConnected {
		if res, aerr := authorizeConnected(); res != nil {
			return res, aerr
		}
		return answerAfterAudit(cardConnectedState)
	}
	if st.State == tara.StateDisabled {
		return failAfterAudit(tara.Errf(tara.CodeDenied, cardDisabledText))
	}
	if st.State == tara.StateLoggingIn {
		return failAfterAudit(tara.Errf(tara.CodeDenied, "another login attempt is in progress"))
	}
	if !cardToolStateAllowed(st.State) {
		return failAfterAudit(tara.Errf(tara.CodeBadRequest, cardNotWaitingText))
	}
	principal = cs.Owner
	if principal == "" {
		principal = st.PrincipalID()
	}
	if principal == "" {
		return failAfterAudit(tara.Errf(tara.CodeDenied, cardDeniedText))
	}
	allowed, cerr = r.opt.Store.CanCardLogin(fresh.tokenID, in.Service, principal)
	if cerr != nil {
		r.logError("router: cannot check the login authorization", cerr)
		return failAfterAudit(tara.Errf(tara.CodeStorage, "could not check the login authorization"))
	}
	if !allowed {
		return failAfterAudit(tara.Errf(tara.CodeDenied, cardDeniedText))
	}
	if err := r.cardToolAvailability(in.Service, principal, st, cs, csKnown); err != nil {
		return failAfterAudit(err)
	}
	if !r.opt.Clock.Now().Before(deadline) {
		return failAfterAudit(checkFailure())
	}
	return r.startCardAttempt(ctx, fresh, in.Service, principal, "", audit, deadline, authorizeConnected)
}

// cardCallAudit is the one audit row of a login_with_card call.
type cardCallAudit struct {
	r        *Router
	id       int64
	verified string
	closed   bool
}

func (a *cardCallAudit) finish(outcome string) error {
	if a == nil || a.closed {
		return nil
	}
	if err := a.r.opt.Store.AuditFinish(a.id, outcome, a.verified, a.r.opt.Clock.Now().Unix()); err != nil {
		return err
	}
	a.closed = true
	return nil
}

// cardToolStateAllowed reports the service states in which the assistant card
// tool may look at a stored session and start or join an attempt.
func cardToolStateAllowed(state tara.State) bool {
	return state == tara.StateNotConnected || state == tara.StateRecovering
}

// cardToolAvailability is the shared admission predicate of the assistant card
// tool and the not-connected hint: switch, enrollment, suspension, card lock,
// failure window, usable stored PIN, busy helper and another login in progress.
func (r *Router) cardToolAvailability(serviceName, principal string, st tara.Status,
	cs store.CardState, csKnown bool) error {
	if !st.CardAvailable {
		return tara.Errf(tara.CodeDenied, cardUnavailableText)
	}
	if !st.CardOn {
		return tara.Errf(tara.CodeDenied, cardSwitchOffText)
	}
	if !csKnown || cs.Owner == "" {
		return tara.Errf(tara.CodeDenied, cardNotEnrolledText)
	}
	if cs.Stop != "" || cs.State == "suspended" {
		return tara.Errf(tara.CodeDenied, cardSuspendedText)
	}
	if (cs.State != "enrolled" && cs.State != "eligible") || cs.Owner != principal {
		return tara.Errf(tara.CodeDenied, cardNotEnrolledText)
	}
	if st.CardLocked || r.opt.Card.Locked() {
		return tara.Errf(tara.CodeDenied, cardLockedText)
	}
	if until := r.cardFailureUntil(serviceName, cs); r.opt.Clock.Now().Before(until) {
		return tara.Errf(tara.CodeDenied, cardWaitText)
	}
	if ready, reason := r.opt.Card.Ready(); !ready {
		if r.locked() {
			return lockedRefusal()
		}
		if reason == "pin_unreadable" {
			return tara.Errf(tara.CodeDenied, cardPINUnreadableText)
		}
		if reason == "" {
			return tara.Errf(tara.CodeNotConnected, store.LockedMessage)
		}
		return tara.Errf(tara.CodeDenied, cardNoPINText)
	}
	if r.opt.Card.Busy() || r.otherCardAttemptLoggingIn(serviceName) {
		return tara.Errf(tara.CodeDenied, cardBusyText)
	}
	return nil
}

// otherCardAttemptLoggingIn reports whether another service has a login in
// progress, keeping card attempts at one at a time.
func (r *Router) otherCardAttemptLoggingIn(serviceName string) bool {
	for _, st := range r.opt.Broker.Statuses() {
		if st.Service != serviceName && st.State == tara.StateLoggingIn {
			return true
		}
	}
	return false
}

// startCardAttempt starts or joins the broker's assistant card attempt using
// the call's already-open audit row and one admission deadline.
func (r *Router) startCardAttempt(ctx context.Context, a agent, serviceName, principal, joinAttempt string,
	audit *cardCallAudit, deadline time.Time,
	onConnected func() (*mcp.CallToolResult, error)) (*mcp.CallToolResult, error) {
	finish := func(outcome string) error {
		if audit == nil {
			return nil
		}
		return audit.finish(outcome)
	}
	attemptID, berr := r.opt.Broker.BeginLogin(serviceName, tara.LoginOptions{
		Method:            tara.LoginIDCard,
		Source:            tara.AgentCard,
		TokenID:           a.tokenID,
		ExpectedPrincipal: principal,
		JoinAttempt:       joinAttempt,
	})
	if berr != nil {
		if ferr := finish(string(tara.CodeOf(berr))); ferr != nil {
			r.logError("router: cannot finish the audit row of a card login call", ferr)
			return auditRefusal()
		}
		return errResult(berr)
	}
	state, waitErr, cancelled := r.waitCardAttempt(ctx, serviceName, attemptID, deadline)
	if cancelled {
		if ferr := finish(string(tara.CodeUpstream)); ferr != nil {
			r.logError("router: cannot finish the audit row of a card login call", ferr)
			return auditRefusal()
		}
		return errResult(tara.Errf(tara.CodeUpstream, cardCancelledText))
	}
	if waitErr != nil {
		r.noteCardFailure(serviceName)
		if ferr := finish(string(tara.CodeOf(waitErr))); ferr != nil {
			r.logError("router: cannot finish the audit row of a card login call", ferr)
			return auditRefusal()
		}
		return errResult(waitErr)
	}
	if state == cardConnectedState {
		if onConnected != nil {
			if res, aerr := onConnected(); res != nil || aerr != nil {
				return res, aerr
			}
		}
		r.clearCardFailure(serviceName)
	}
	if ferr := finish(state); ferr != nil {
		r.logError("router: cannot finish the audit row of a card login call", ferr)
		return auditRefusal()
	}
	return okResult(loginWithCardAnswer{State: state})
}

// waitCardAttempt polls the assistant card attempt on the injected clock until
// it finishes, the fifty-second wait ends, or ctx is cancelled.
func (r *Router) waitCardAttempt(ctx context.Context, serviceName, attemptID string, deadline time.Time) (string, error, bool) {
	for {
		if ctx.Err() != nil {
			return "", nil, true
		}
		view := r.opt.Broker.Login(serviceName)
		if view.AttemptID != attemptID {
			return "", tara.Errf(tara.CodeUpstream, cardReplacedText), false
		}
		switch view.State {
		case loginDoneState:
			return cardConnectedState, nil, false
		case loginFailedState:
			cs, _ := r.opt.Store.CardState(serviceName)
			return "", cardAttemptFailure(view, cs), false
		}
		remaining := deadline.Sub(r.opt.Clock.Now())
		if remaining <= 0 {
			return cardInProgressState, nil, false
		}
		step := tara.LoginPoll
		if remaining < step {
			step = remaining
		}
		select {
		case <-ctx.Done():
			return "", nil, true
		case <-r.opt.Clock.After(step):
		}
	}
}

// cardAttemptFailure maps a failed assistant card attempt to a fixed reason.
func cardAttemptFailure(view tara.LoginView, cs store.CardState) error {
	if text := cardResultText(cs.LastResult); text != "" {
		return tara.Errf(tara.CodeUpstream, "%s", text)
	}
	switch {
	case strings.Contains(view.Error, "different person"):
		return tara.Errf(tara.CodeUpstream, "the login was confirmed by a different person; the owner must act")
	case view.Error == "the login timed out":
		return tara.Errf(tara.CodeUpstream, "the ID card login timed out")
	case view.Error == "the login was cancelled":
		return tara.Errf(tara.CodeUpstream, "the ID card login was cancelled")
	}
	return tara.Errf(tara.CodeUpstream, "the ID card login failed")
}

// cardResultText maps one stored fixed card result word to a fixed agent-facing
// reason, or "" when the word is empty or not a failure.
func cardResultText(result string) string {
	switch result {
	case "", "ok":
		return ""
	case "wrong_pin":
		return "the ID card PIN1 was wrong; the owner must act on the dashboard"
	case "locked_by_us":
		return cardLockedText
	case "pin_tries_low":
		return "the ID card PIN1 retry count is not three; the owner must act on the dashboard"
	case "pin_file":
		return "the old ID card PIN file is present; the owner must enter the PIN on the dashboard"
	case "pin_missing":
		return cardNoPINText
	case "pin_unreadable":
		return cardPINUnreadableText
	case "unsupported_card":
		return "the ID card is not supported"
	case "owner_changed":
		return "the login was confirmed by a different person; the owner must act"
	case "no_reader":
		return "no card reader was found"
	case "no_card":
		return "no ID card is in the reader"
	case "card_busy":
		return cardBusyText
	case "card_removed":
		return "the ID card was removed"
	case "bad_request":
		return "the card helper refused the request"
	case "ambiguous_proof":
		return "the card did not give a clear answer; the owner must act"
	case "timeout":
		return "the ID card login timed out"
	case "cancelled":
		return "the ID card login was cancelled"
	default:
		return "the ID card login failed"
	}
}

// noteCardFailure remembers one failed assistant card attempt for the ten
// minute per-service limit across tokens.
func (r *Router) noteCardFailure(serviceName string) {
	r.cardMu.Lock()
	defer r.cardMu.Unlock()
	if r.cardFailedAt == nil {
		r.cardFailedAt = make(map[string]time.Time)
	}
	r.cardFailedAt[serviceName] = r.opt.Clock.Now()
}

// clearCardFailure forgets the in-memory failure marker after a success.
func (r *Router) clearCardFailure(serviceName string) {
	r.cardMu.Lock()
	defer r.cardMu.Unlock()
	delete(r.cardFailedAt, serviceName)
}

// cardFailureUntil returns the end of the ten-minute wait after a failure, from
// both the durable last card result and this router's own marker.
func (r *Router) cardFailureUntil(serviceName string, cs store.CardState) time.Time {
	var until time.Time
	if cs.LastResult != "" && cs.LastResult != "ok" && cs.LastAt > 0 {
		at := time.Unix(cs.LastAt, 0).Add(cardFailureWindow)
		if at.After(until) {
			until = at
		}
	}
	r.cardMu.Lock()
	if at, ok := r.cardFailedAt[serviceName]; ok {
		end := at.Add(cardFailureWindow)
		if end.After(until) {
			until = end
		}
	}
	r.cardMu.Unlock()
	return until
}

// cardToolHint reports whether this token could use login_with_card for the
// disconnected service right now. It performs no writes and never calls the
// card helper.
func (r *Router) cardToolHint(a agent, serviceName string) bool {
	if r.opt.Card == nil || r.opt.Store == nil || !r.opt.Store.Healthy() || r.locked() {
		return false
	}
	if !r.knowsLoginService(serviceName) {
		return false
	}
	fresh, ok, err := r.reload(a)
	if err != nil || !ok {
		return false
	}
	st, err := r.opt.Broker.Status(serviceName)
	if err != nil || !cardToolStateAllowed(st.State) {
		return false
	}
	cs, err := r.opt.Store.CardState(serviceName)
	if err != nil || cs.Owner == "" {
		return false
	}
	allowed, err := r.opt.Store.CanCardLogin(fresh.tokenID, serviceName, cs.Owner)
	if err != nil || !allowed {
		return false
	}
	return r.cardToolAvailability(serviceName, cs.Owner, st, cs, true) == nil
}

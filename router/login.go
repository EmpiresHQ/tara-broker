package router

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/internal/loginqr"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The login tool's fixed bounds and messages (contracts sections 3 and 11).
const (
	toolLogin       = "login"
	toolLoginStatus = "login_status"

	loginAttemptLimit  = 3
	loginAttemptWindow = 10 * time.Minute

	loginDeniedText       = "login is not allowed for this token"
	loginDisabledText     = "the service is disabled"
	loginTooManyText      = "too many login attempts, wait"
	loginUnavailableText  = "login is not available"
	loginNotWaitingText   = "service is not waiting for a login"
	loginCardText         = "an agent may not use local signing"
	loginOwnerBrowserText = "a manual browser login requires the owner"
	loginStoredPushText   = "login method does not support stored inputs"
	loginViewerText       = "login viewer is not available"
	loginAttemptText      = "the login attempt could not be confirmed"
	loginCancelledText    = "login request was cancelled"

	loginPendingState   = "pending"
	loginVerifyingState = "verifying"
	loginDoneState      = "done"
	loginFailedState    = "failed"

	loginStatusWait       = 50 * time.Second
	loginStatusFailedText = "the login could not be completed"

	loginConnectedState = string(tara.StateConnected)
	loginNoteConnected  = "already connected"
	loginNoteQR         = "Scan qr_text with the Smart-ID app, or open url in a browser; qr_text may be stale."
	loginNoteCompare    = "Compare control_code on the phone and approve the login, or open url in a browser."
	loginNoteURLOnly    = "Open url in a browser for the login picture."
	loginNoteStale      = "The picture may be stale; open url in a browser for a fresh picture."
	loginNextStatus     = "call login_status with the same service for the next step"
)

// registerLoginToolsOn adds the login pair to the server variant selected only
// for MayLogin tokens while a Live viewer issuer is configured. Both handlers
// recheck the token and attempt authorization on every call.
func (r *Router) registerLoginToolsOn(server *mcp.Server) {
	server.AddTool(&mcp.Tool{
		Name: toolLogin,
		Description: "Starts or joins an agent login on a service and returns a one-time " +
			"viewer URL with a fresh bounded QR text or comparison code. Select a supported " +
			"binding and method from list_services; no personal inputs are accepted.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"service":{"type":"string","description":"the service name from list_services"},` +
			`"binding":{"type":"string","description":"an offer binding from list_services"},` +
			`"method":{"type":"string","description":"a login method from list_services"}},` +
			`"required":["service"],"additionalProperties":false}`),
		OutputSchema: json.RawMessage(loginOutputSchema),
	}, r.handleLogin)

	server.AddTool(&mcp.Tool{
		Name: toolLoginStatus,
		Description: "Reports the state of the captured authorized agent login attempt on a " +
			"service, waiting up to fifty seconds for a new comparison code or phase. It " +
			"returns only state and fresh prompt data, never a ticket or attempt id.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"service":{"type":"string","description":"the service name from list_services"}},` +
			`"required":["service"],"additionalProperties":false}`),
		OutputSchema: json.RawMessage(loginStatusOutputSchema),
	}, r.handleLoginStatus)
}

const loginOutputSchema = `{"type":"object","properties":{` +
	`"state":{"type":"string"},` +
	`"surface":{"type":"string"},` +
	`"url":{"type":"string"},` +
	`"qr_text":{"type":"string"},` +
	`"control_code":{"type":"string"},` +
	`"note":{"type":"string"},` +
	`"next":{"type":"string"}},` +
	`"required":["state","surface","note","next"],"additionalProperties":false}`

const loginStatusOutputSchema = `{"type":"object","properties":{` +
	`"state":{"type":"string"},` +
	`"qr_text":{"type":"string"},` +
	`"control_code":{"type":"string"},` +
	`"error":{"type":"string"}},` +
	`"required":["state"],"additionalProperties":false}`

// loginArgs is the closed argument object of the login tool. Any other member,
// including personal identifiers and actor selectors, is refused before the
// broker is touched.
type loginArgs struct {
	Service string `json:"service"`
	Binding string `json:"binding"`
	Method  string `json:"method"`
}

// loginAnswer is the result of the login tool: state, surface, the optional
// viewer URL and fresh bounded picture or comparison code, a note and the next
// step. It never carries a raw device link, contact record or attempt id.
type loginAnswer struct {
	State       string `json:"state"`
	Surface     string `json:"surface"`
	URL         string `json:"url,omitempty"`
	QRText      string `json:"qr_text,omitempty"`
	ControlCode string `json:"control_code,omitempty"`
	Note        string `json:"note"`
	Next        string `json:"next"`
}

// loginStatusArgs is the closed argument object of the login_status tool.
type loginStatusArgs struct {
	Service string `json:"service"`
}

// loginStatusAnswer is the result of login_status: a state and, while an
// authorized agent attempt is live, fresh bounded prompt data or a fixed error.
// It never carries a ticket, attempt id, raw link or contact field.
type loginStatusAnswer struct {
	State       string `json:"state"`
	QRText      string `json:"qr_text,omitempty"`
	ControlCode string `json:"control_code,omitempty"`
	Error       string `json:"error,omitempty"`
}

// handleLoginStatus reports the state of the captured authorized agent
// attempt, waiting on the injected clock for a new comparison code, verifying
// phase, terminal state or replacement, for up to fifty injected seconds.
func (r *Router) handleLoginStatus(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if !r.opt.Store.Healthy() {
		return storageRefusal()
	}
	a, err := r.agentFrom(ctx, req)
	if err != nil {
		return errResult(err)
	}
	deny := func(serviceName string, err error) (*mcp.CallToolResult, error) {
		return r.failAudited(a, "denied", serviceName, toolLoginStatus, "", err)
	}

	in, derr := decodeLoginStatusArgs(argsOf(req))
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
		return r.failAudited(a, "call", auditService, toolLoginStatus, "",
			tara.Errf(tara.CodeStorage, "could not check the token"))
	}
	if !ok || !fresh.mayLogin {
		return deny(auditService, tara.Errf(tara.CodeDenied, loginDeniedText))
	}
	if !serviceKnown {
		return deny("", tara.Errf(tara.CodeDenied, "no access to this service"))
	}
	st, serr := r.opt.Broker.Status(in.Service)
	if serr != nil {
		r.logError("router: cannot read the status of a service", serr)
		return r.failAudited(a, "call", auditService, toolLoginStatus, "", serr)
	}
	if st.State == tara.StateDisabled {
		return deny(auditService, tara.Errf(tara.CodeDenied, loginDisabledText))
	}
	principal := st.PrincipalID()
	if principal == "" || !fresh.mayUse(in.Service, principal) {
		return deny(auditService, tara.Errf(tara.CodeDenied, loginDeniedText))
	}
	allowed, cerr := r.opt.Store.CanLogin(fresh.tokenID, in.Service, principal)
	if cerr != nil {
		r.logError("router: cannot check the login authorization", cerr)
		return r.failAudited(a, "call", auditService, toolLoginStatus, "",
			tara.Errf(tara.CodeStorage, "could not check the login authorization"))
	}
	if !allowed {
		return deny(auditService, tara.Errf(tara.CodeDenied, loginDeniedText))
	}
	if r.opt.Live == nil {
		return deny(auditService, tara.Errf(tara.CodeDenied, loginUnavailableText))
	}
	if r.locked() {
		return deny(auditService, lockedRefusal())
	}

	auditID, aerr := r.opt.Store.AuditBegin(store.AuditRow{
		At:      r.opt.Clock.Now().Unix(),
		Agent:   fresh.label,
		Service: auditService,
		Tool:    toolLoginStatus,
	})
	if aerr != nil {
		r.logError("router: cannot open the audit row of a login status call", aerr)
		return auditRefusal()
	}
	finish := func(outcome, verified string) error {
		return r.opt.Store.AuditFinish(auditID, outcome, verified, r.opt.Clock.Now().Unix())
	}
	fail := func(err error) (*mcp.CallToolResult, error) {
		return r.failStartedLogin(finish, principal, err)
	}

	deadline := r.opt.Clock.Now().Add(loginStatusWait)
	view := r.opt.Broker.Login(in.Service)
	capturedID := ""
	if agentLoginAttempt(view) {
		if verr := r.confirmAgentStatusAttempt(view, view.AttemptID, fresh.tokenID, in.Service, principal); verr != nil {
			return fail(verr)
		}
		capturedID = view.AttemptID
	}

	final := view
	if capturedID != "" && loginStatusShouldWait(view) {
		var cancelled bool
		final, cancelled = r.waitLoginStatus(ctx, in.Service, capturedID, view, deadline)
		if cancelled {
			return fail(tara.Errf(tara.CodeUpstream, loginCancelledText))
		}
		// Read the final snapshot before rechecking either authorization, so a
		// revocation during this read withholds any newly published prompt.
		final = r.opt.Broker.Login(in.Service)
	}

	// Recheck both authorizations after the wait: the caller's live token,
	// flag, grant and CanLogin, and the captured agent attempt and starter.
	fresh2, ok2, rerr2 := r.reload(a)
	if rerr2 != nil {
		r.logError("router: cannot check the token", rerr2)
		return fail(tara.Errf(tara.CodeStorage, "could not check the token"))
	}
	if !ok2 || !fresh2.mayLogin {
		return fail(tara.Errf(tara.CodeDenied, loginDeniedText))
	}
	st2, serr2 := r.opt.Broker.Status(in.Service)
	if serr2 != nil {
		r.logError("router: cannot read the status of a service", serr2)
		return fail(serr2)
	}
	if st2.State == tara.StateDisabled {
		return fail(tara.Errf(tara.CodeDenied, loginDisabledText))
	}
	principal2 := st2.PrincipalID()
	if principal2 == "" || !fresh2.mayUse(in.Service, principal2) {
		return fail(tara.Errf(tara.CodeDenied, loginDeniedText))
	}
	allowed2, cerr2 := r.opt.Store.CanLogin(fresh2.tokenID, in.Service, principal2)
	if cerr2 != nil {
		r.logError("router: cannot check the login authorization", cerr2)
		return fail(tara.Errf(tara.CodeStorage, "could not check the login authorization"))
	}
	if !allowed2 {
		return fail(tara.Errf(tara.CodeDenied, loginDeniedText))
	}

	if capturedID != "" && agentLoginAttempt(final) && final.AttemptID == capturedID {
		if verr := r.confirmAgentStatusAttempt(final, capturedID, fresh2.tokenID, in.Service, principal2); verr != nil {
			return fail(verr)
		}
	}
	ans := buildLoginStatusAnswer(final, capturedID)
	body, merr := json.Marshal(ans)
	if merr != nil {
		return fail(tara.Errf(tara.CodeUpstream, "result could not be encoded"))
	}
	if len(body) > tara.ResultLimit {
		return fail(tara.Errf(tara.CodeUpstream, "result too large"))
	}
	if ferr := finish("ok", principal2); ferr != nil {
		r.logError("router: cannot finish the audit row of a login status call", ferr)
		return auditRefusal()
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(body)}},
	}, nil
}

// confirmAgentStatusAttempt checks that the login view still belongs to the
// captured authorized agent attempt and that its starter (when it differs
// from the caller, as on a join) is still allowed to log in. Unlike the login
// tool it accepts terminal states, which login_status reports.
func (r *Router) confirmAgentStatusAttempt(view tara.LoginView, attemptID string,
	starterID int64, serviceName, principal string) error {
	if view.AttemptID != attemptID || view.Source != tara.Agent || view.StarterID <= 0 {
		return tara.Errf(tara.CodeUpstream, loginAttemptText)
	}
	if view.StarterID != starterID {
		starterOK, err := r.opt.Store.CanLogin(view.StarterID, serviceName, principal)
		if err != nil {
			r.logError("router: cannot check the login starter", err)
			return tara.Errf(tara.CodeStorage, "could not check the login authorization")
		}
		if !starterOK {
			return tara.Errf(tara.CodeDenied, loginDeniedText)
		}
	}
	return nil
}

// agentLoginAttempt reports whether view is an active agent-started attempt
// that may be exposed to an authorized agent caller. Owner and automatic
// attempts are never agent attempts.
func agentLoginAttempt(view tara.LoginView) bool {
	return view.AttemptID != "" && view.Source == tara.Agent && view.StarterID > 0
}

// loginStatusShouldWait reports whether the captured attempt has no immediate
// wake condition: only a pending attempt without a comparison code waits. An
// already available code is returned without waiting.
func loginStatusShouldWait(view tara.LoginView) bool {
	if view.State != loginPendingState {
		return false
	}
	return loginControlCode(view.ControlCode) == ""
}

// loginStatusWake reports whether the wait must end: a new comparison code, a
// verifying phase, a terminal state or a replacement or hidden attempt.
func loginStatusWake(view tara.LoginView, capturedID string) bool {
	if view.AttemptID != capturedID || !agentLoginAttempt(view) {
		return true
	}
	switch view.State {
	case loginVerifyingState, loginDoneState, loginFailedState:
		return true
	}
	return loginControlCode(view.ControlCode) != ""
}

// waitLoginStatus polls the captured attempt on the injected clock until it
// wakes, the deadline passes, or ctx is cancelled. It never uses real time.
func (r *Router) waitLoginStatus(ctx context.Context, serviceName, capturedID string,
	current tara.LoginView, deadline time.Time) (tara.LoginView, bool) {
	for {
		if ctx.Err() != nil {
			return current, true
		}
		remaining := deadline.Sub(r.opt.Clock.Now())
		if remaining <= 0 {
			return current, false
		}
		step := tara.LoginPoll
		if remaining < step {
			step = remaining
		}
		select {
		case <-ctx.Done():
			return current, true
		case <-r.opt.Clock.After(step):
		}
		current = r.opt.Broker.Login(serviceName)
		if loginStatusWake(current, capturedID) {
			return current, false
		}
	}
}

// buildLoginStatusAnswer projects one captured agent attempt. Attempts that
// are absent, owner-started, replaced or no longer agent attempts produce only
// an empty state; a done attempt produces only its state.
func buildLoginStatusAnswer(view tara.LoginView, capturedID string) loginStatusAnswer {
	if capturedID == "" || view.AttemptID != capturedID || !agentLoginAttempt(view) {
		return loginStatusAnswer{State: ""}
	}
	ans := loginStatusAnswer{State: view.State}
	switch view.State {
	case loginPendingState, loginVerifyingState:
		if view.Surface == authn.SurfaceCompare {
			if code := loginControlCode(view.ControlCode); code != "" {
				ans.ControlCode = code
			}
		}
		if qr := loginQRTextFor(view.Surface, view); qr != "" {
			ans.QRText = qr
		}
	case loginFailedState:
		ans.Error = loginStatusErrorText(view)
	}
	return ans
}

// loginStatusErrorText returns only an allowlisted fixed failure message
// written by us; arbitrary text, including a personal code, becomes the
// generic fixed failure.
func loginStatusErrorText(view tara.LoginView) string {
	msg := strings.TrimSpace(view.Error)
	switch msg {
	case "could not reach the login page",
		"the login chain left the allowed hosts",
		"the login page was not understood",
		"the login was rejected",
		"the TARA session expired",
		"the login timed out",
		"the login could not be completed",
		"could not save the session",
		"the owner login details changed",
		"the login was confirmed by a different person",
		"the portal's firewall refused the login; try again in a minute":
		return msg
	}
	return loginStatusFailedText
}

// decodeLoginStatusArgs decodes the closed service-only argument object and
// rejects duplicate members in addition to service.DecodeArgs's checks.
func decodeLoginStatusArgs(raw json.RawMessage) (loginStatusArgs, error) {
	if loginArgsHaveDuplicate(raw) {
		return loginStatusArgs{}, tara.Errf(tara.CodeBadRequest, "invalid arguments")
	}
	var in loginStatusArgs
	if err := service.DecodeArgs(raw, &in); err != nil {
		return loginStatusArgs{}, err
	}
	return in, nil
}

// handleLogin starts or joins one authorized agent login attempt. Every
// authorized call, including a join and an already-connected reply, counts
// against the per-service rolling limit; an authenticated refusal or an
// admitted call is audited before portal activity, and a ticket that cannot be
// delivered is invalidated.
func (r *Router) handleLogin(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if !r.opt.Store.Healthy() {
		return storageRefusal()
	}
	a, err := r.agentFrom(ctx, req)
	if err != nil {
		return errResult(err)
	}
	deny := func(serviceName string, err error) (*mcp.CallToolResult, error) {
		return r.failAudited(a, "denied", serviceName, toolLogin, "", err)
	}

	in, derr := decodeLoginArgs(argsOf(req))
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
	method, merr := validateToolLoginMethod(in.Method)
	if merr != nil {
		return deny(auditService, merr)
	}

	// Resolve the token again: MayLogin, revocation and grants can change
	// between the request's authentication and this handler.
	fresh, ok, rerr := r.reload(a)
	if rerr != nil {
		r.logError("router: cannot check the token", rerr)
		return r.failAudited(a, "call", auditService, toolLogin, "",
			tara.Errf(tara.CodeStorage, "could not check the token"))
	}
	if !ok || !fresh.mayLogin {
		return deny(auditService, tara.Errf(tara.CodeDenied, loginDeniedText))
	}

	if !serviceKnown {
		return deny("", tara.Errf(tara.CodeDenied, "no access to this service"))
	}
	st, serr := r.opt.Broker.Status(in.Service)
	if serr != nil {
		r.logError("router: cannot read the status of a service", serr)
		return r.failAudited(a, "call", auditService, toolLogin, "", serr)
	}
	if st.State == tara.StateDisabled {
		return deny(auditService, tara.Errf(tara.CodeDenied, loginDisabledText))
	}
	principal := st.PrincipalID()
	if principal == "" || !fresh.mayUse(in.Service, principal) {
		return deny(auditService, tara.Errf(tara.CodeDenied, loginDeniedText))
	}
	allowed, cerr := r.opt.Store.CanLogin(fresh.tokenID, in.Service, principal)
	if cerr != nil {
		r.logError("router: cannot check the login authorization", cerr)
		return r.failAudited(a, "call", auditService, toolLogin, "",
			tara.Errf(tara.CodeStorage, "could not check the login authorization"))
	}
	if !allowed {
		return deny(auditService, tara.Errf(tara.CodeDenied, loginDeniedText))
	}
	if r.opt.Live == nil {
		return deny(auditService, tara.Errf(tara.CodeDenied, loginUnavailableText))
	}
	if r.locked() {
		return deny(auditService, lockedRefusal())
	}

	if st.State == tara.StateConnected {
		if in.Binding != "" || method != "" {
			if _, oerr := selectToolLoginOffer(st.Offers, in.Binding, method); oerr != nil {
				return deny(auditService, oerr)
			}
		}
		if !r.reserveLoginAttempt(in.Service) {
			return deny(auditService, tara.Errf(tara.CodeDenied, loginTooManyText))
		}
		return r.answerConnectedLogin(fresh, auditService, principal)
	}
	if st.State != tara.StateNotConnected && st.State != tara.StateLoggingIn {
		return deny(auditService, tara.Errf(tara.CodeBadRequest, loginNotWaitingText))
	}

	offer, oerr := selectToolLoginOffer(st.Offers, in.Binding, method)
	if oerr != nil {
		return deny(auditService, oerr)
	}
	if !r.reserveLoginAttempt(in.Service) {
		return deny(auditService, tara.Errf(tara.CodeDenied, loginTooManyText))
	}

	// The admission row is opened before the broker may touch the portal, so an
	// operation left hanging is visible as one that started.
	auditID, aerr := r.opt.Store.AuditBegin(store.AuditRow{
		At:      r.opt.Clock.Now().Unix(),
		Agent:   fresh.label,
		Service: auditService,
		Tool:    toolLogin,
	})
	if aerr != nil {
		r.logError("router: cannot open the audit row of a login call", aerr)
		return auditRefusal()
	}
	finish := func(outcome, verified string) error {
		return r.opt.Store.AuditFinish(auditID, outcome, verified, r.opt.Clock.Now().Unix())
	}

	attemptID, berr := r.opt.Broker.BeginLogin(in.Service, tara.LoginOptions{
		Binding:           offer.Binding,
		Method:            offer.Method,
		Source:            tara.Agent,
		TokenID:           fresh.tokenID,
		ExpectedPrincipal: principal,
	})
	if berr != nil {
		if ferr := finish(string(tara.CodeOf(berr)), principal); ferr != nil {
			r.logError("router: cannot finish the audit row of a login call", ferr)
			return auditRefusal()
		}
		return errResult(berr)
	}

	view := r.opt.Broker.Login(in.Service)
	if cerr2 := r.confirmAgentAttempt(view, attemptID, fresh.tokenID, in.Service, principal); cerr2 != nil {
		return r.failStartedLogin(finish, principal, cerr2)
	}

	url, ierr := r.opt.Live.IssueAgent(in.Service, attemptID, fresh.tokenID)
	if ierr != nil {
		return r.failStartedLogin(finish, principal,
			tara.Errf(tara.CodeDenied, loginViewerText))
	}
	if ctx.Err() != nil {
		r.opt.Live.Invalidate(url)
		return r.failStartedLogin(finish, principal,
			tara.Errf(tara.CodeUpstream, loginCancelledText))
	}

	// Reload the view after issuance: the attempt can advance or end while the
	// ticket is being issued, and an obsolete comparison code must not escape.
	finalView := r.opt.Broker.Login(in.Service)
	if cerr2 := r.confirmAgentAttempt(finalView, attemptID, fresh.tokenID, in.Service, principal); cerr2 != nil {
		r.opt.Live.Invalidate(url)
		return r.failStartedLogin(finish, principal, cerr2)
	}

	ans := loginResultAnswer(finalView, offer, url)
	body, berr2 := marshalLoginAnswer(&ans)
	if berr2 != nil {
		r.opt.Live.Invalidate(url)
		return r.failStartedLogin(finish, principal, berr2)
	}
	if ctx.Err() != nil {
		r.opt.Live.Invalidate(url)
		return r.failStartedLogin(finish, principal,
			tara.Errf(tara.CodeUpstream, loginCancelledText))
	}
	if ferr := finish("ok", principal); ferr != nil {
		r.opt.Live.Invalidate(url)
		r.logError("router: cannot finish the audit row of a login call", ferr)
		return auditRefusal()
	}
	// A request canceled during audit completion must not receive a live
	// ticket: withhold it, but leave the attempt itself running.
	if ctx.Err() != nil {
		r.opt.Live.Invalidate(url)
		return errResult(tara.Errf(tara.CodeUpstream, loginCancelledText))
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(body)}},
	}, nil
}

// confirmAgentAttempt checks that the current login view still belongs to the
// authorized agent attempt, is active, and its starter (when it differs from
// the caller, as on a join) is still allowed to log in.
func (r *Router) confirmAgentAttempt(view tara.LoginView, attemptID string,
	starterID int64, serviceName, principal string) error {
	if view.AttemptID != attemptID || view.Source != tara.Agent || view.StarterID <= 0 ||
		(view.State != loginPendingState && view.State != loginVerifyingState) {
		return tara.Errf(tara.CodeUpstream, loginAttemptText)
	}
	if view.StarterID != starterID {
		starterOK, err := r.opt.Store.CanLogin(view.StarterID, serviceName, principal)
		if err != nil {
			r.logError("router: cannot check the login starter", err)
			return tara.Errf(tara.CodeStorage, "could not check the login authorization")
		}
		if !starterOK {
			return tara.Errf(tara.CodeDenied, loginDeniedText)
		}
	}
	return nil
}

// knowsLoginService reports whether a configured provider answers to name.
func (r *Router) knowsLoginService(name string) bool {
	for _, candidate := range r.opt.Services {
		if candidate.Name() == name {
			return true
		}
	}
	return false
}

// answerConnectedLogin audits and answers an authorized call on an already
// connected service: no viewer ticket is issued and the broker is not asked to
// start a login.
func (r *Router) answerConnectedLogin(a agent, serviceName, principal string) (*mcp.CallToolResult, error) {
	id, err := r.opt.Store.AuditBegin(store.AuditRow{
		At:      r.opt.Clock.Now().Unix(),
		Agent:   a.label,
		Service: serviceName,
		Tool:    toolLogin,
	})
	if err != nil {
		r.logError("router: cannot open the audit row of a login call", err)
		return auditRefusal()
	}
	body, merr := json.Marshal(loginAnswer{State: loginConnectedState, Note: loginNoteConnected})
	if merr != nil {
		if ferr := r.opt.Store.AuditFinish(id, string(tara.CodeUpstream), principal, r.opt.Clock.Now().Unix()); ferr != nil {
			r.logError("router: cannot finish the audit row of a login call", ferr)
			return auditRefusal()
		}
		return errResult(tara.Errf(tara.CodeUpstream, "result could not be encoded"))
	}
	if ferr := r.opt.Store.AuditFinish(id, "ok", principal, r.opt.Clock.Now().Unix()); ferr != nil {
		r.logError("router: cannot finish the audit row of a login call", ferr)
		return auditRefusal()
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(body)}},
	}, nil
}

// failStartedLogin finishes the admission row with the failure code and
// answers the tool error only when the audit closure succeeded.
func (r *Router) failStartedLogin(finish func(outcome, verified string) error,
	principal string, err error) (*mcp.CallToolResult, error) {
	if ferr := finish(string(tara.CodeOf(err)), principal); ferr != nil {
		r.logError("router: cannot finish the audit row of a login call", ferr)
		return auditRefusal()
	}
	return errResult(err)
}

// reserveLoginAttempt reserves one of the three rolling admissions of service
// under the router's injected clock. The mutex is never held across I/O.
func (r *Router) reserveLoginAttempt(serviceName string) bool {
	r.loginLimitMu.Lock()
	defer r.loginLimitMu.Unlock()
	now := r.opt.Clock.Now()
	if r.loginAdmitted == nil {
		r.loginAdmitted = make(map[string][]time.Time)
	}
	cutoff := now.Add(-loginAttemptWindow)
	times := r.loginAdmitted[serviceName]
	kept := times[:0]
	for _, at := range times {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	if len(kept) >= loginAttemptLimit {
		r.loginAdmitted[serviceName] = kept
		return false
	}
	r.loginAdmitted[serviceName] = append(kept, now)
	return true
}

// decodeLoginArgs decodes the closed argument object and rejects duplicate
// members in addition to service.DecodeArgs's unknown, null and wrong-case
// checks.
func decodeLoginArgs(raw json.RawMessage) (loginArgs, error) {
	if loginArgsHaveDuplicate(raw) {
		return loginArgs{}, tara.Errf(tara.CodeBadRequest, "invalid arguments")
	}
	var in loginArgs
	if err := service.DecodeArgs(raw, &in); err != nil {
		return loginArgs{}, err
	}
	return in, nil
}

// loginArgsHaveDuplicate reports whether the raw argument object repeats a
// member name. Malformed input is left for service.DecodeArgs to refuse.
func loginArgsHaveDuplicate(raw json.RawMessage) bool {
	body := bytes.TrimSpace(raw)
	if len(body) == 0 || string(body) == "null" {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return false
	}
	seen := make(map[string]bool, 4)
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		key, ok := tok.(string)
		if !ok {
			return false
		}
		if seen[key] {
			return true
		}
		seen[key] = true
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return false
		}
	}
	return false
}

// validateToolLoginMethod checks the optional method selector and refuses the
// local card method for agents.
func validateToolLoginMethod(raw string) (tara.LoginMethod, error) {
	if raw == "" {
		return "", nil
	}
	m := tara.LoginMethod(raw)
	switch m {
	case tara.LoginSmartIDQR, tara.LoginSmartIDCode, tara.LoginMobileID:
		return m, nil
	case tara.LoginIDCard:
		return "", tara.Errf(tara.CodeBadRequest, loginCardText)
	default:
		return "", tara.Errf(tara.CodeBadRequest, "unknown login method")
	}
}

// selectToolLoginOffer resolves the optional binding and method against the
// service's effective offers. With no method it selects only an available QR
// offer; it never falls back to a single stored-push or other input-taking
// offer, and it refuses local card and caller-input offers.
func selectToolLoginOffer(offers []authn.Offer, binding string, method tara.LoginMethod) (authn.Offer, error) {
	candidates := offers
	if binding != "" {
		filtered := make([]authn.Offer, 0, len(candidates))
		for _, o := range candidates {
			if o.Binding == binding {
				filtered = append(filtered, o)
			}
		}
		if len(filtered) == 0 {
			return authn.Offer{}, tara.Errf(tara.CodeBadRequest, "login binding is not available")
		}
		candidates = filtered
	}

	var chosen authn.Offer
	if method != "" {
		filtered := make([]authn.Offer, 0, len(candidates))
		for _, o := range candidates {
			if o.Method == method {
				filtered = append(filtered, o)
			}
		}
		if len(filtered) == 0 {
			return authn.Offer{}, tara.Errf(tara.CodeBadRequest, "login method is not offered")
		}
		if len(filtered) > 1 {
			return authn.Offer{}, tara.Errf(tara.CodeBadRequest, "login selection is ambiguous")
		}
		chosen = filtered[0]
	} else {
		var qrs []authn.Offer
		for _, o := range candidates {
			if o.Method == authn.MethodSmartIDQR {
				qrs = append(qrs, o)
			}
		}
		switch {
		case len(qrs) == 1:
			chosen = qrs[0]
		case len(qrs) > 1:
			return authn.Offer{}, tara.Errf(tara.CodeBadRequest, "login selection is ambiguous")
		default:
			return authn.Offer{}, tara.Errf(tara.CodeBadRequest, "login method is not offered")
		}
	}

	if chosen.LocalCard || chosen.Method == tara.LoginIDCard {
		return authn.Offer{}, tara.Errf(tara.CodeBadRequest, loginCardText)
	}
	if manualBrowserOffer(chosen) {
		return authn.Offer{}, tara.Errf(tara.CodeBadRequest, loginOwnerBrowserText)
	}
	if !agentToolLoginOffer(chosen) {
		return authn.Offer{}, tara.Errf(tara.CodeBadRequest, loginStoredPushText)
	}
	return chosen, nil
}

// manualBrowserOffer reports whether an offer is a provider page or manual
// chooser that owns its input and comparison and therefore needs the owner.
func manualBrowserOffer(o authn.Offer) bool {
	return len(o.Choices) > 0 || o.Input == authn.InputWidget ||
		o.Surface == authn.SurfaceWidget || o.Surface == authn.SurfaceRedirect
}

// agentToolLoginOffer reports whether an offer is one the agent login tool can
// select: no local card, widget or redirect, and only a proved scan-only QR
// offer or a supported stored push.
func agentToolLoginOffer(o authn.Offer) bool {
	if o.LocalCard || o.Method == tara.LoginIDCard || manualBrowserOffer(o) {
		return false
	}
	switch o.Method {
	case authn.MethodSmartIDQR:
		return o.Input == authn.InputNone &&
			(o.Surface == authn.SurfaceQRLink || o.Surface == authn.SurfaceQRPNG)
	case authn.MethodSmartIDCode, authn.MethodMobileID:
		return o.StoredPush && o.Surface == authn.SurfaceCompare
	default:
		return false
	}
}

// loginResultAnswer builds the pending attempt's answer from the fresh view
// and the effective offer. The raw device link is rendered to bounded terminal
// text and never returned itself.
func loginResultAnswer(view tara.LoginView, offer authn.Offer, url string) loginAnswer {
	surface := view.Surface
	if surface == "" {
		surface = offer.Surface
	}
	ans := loginAnswer{
		State:   view.State,
		Surface: string(surface),
		URL:     url,
		Next:    loginNextStatus,
	}
	if ans.State == "" {
		ans.State = loginPendingState
	}
	if surface == authn.SurfaceCompare && !manualBrowserOffer(offer) {
		if code := loginControlCode(view.ControlCode); code != "" {
			ans.ControlCode = code
		}
	}
	if qr := loginQRTextFor(surface, view); qr != "" {
		ans.QRText = qr
	}
	switch {
	case ans.ControlCode != "":
		ans.Note = loginNoteCompare
	case ans.QRText != "":
		ans.Note = loginNoteQR
	default:
		ans.Note = loginNoteURLOnly
	}
	return ans
}

// loginControlCode returns a four-digit comparison code, or "" for anything
// else so that a contact field can never be echoed as a code.
func loginControlCode(raw string) string {
	if len(raw) != 4 {
		return ""
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return ""
		}
	}
	return raw
}

// loginQRText renders the fresh picture of a QR surface as bounded terminal
// text. Any invalid, absent or non-QR picture is omitted rather than failing
// the login call.
func loginQRText(view tara.LoginView) string {
	return loginQRTextFor(view.Surface, view)
}

// loginQRTextFor renders the fresh picture only for an explicit QR surface; a
// widget, redirect or comparison surface never becomes a fake text QR code.
func loginQRTextFor(surface authn.Surface, view tara.LoginView) string {
	if surface != authn.SurfaceQRLink && surface != authn.SurfaceQRPNG {
		return ""
	}
	if view.DeviceLink == "" && view.QRPNG == "" {
		return ""
	}
	text, err := loginqr.Terminal(view.DeviceLink, view.QRPNG)
	if err != nil || text == "" {
		return ""
	}
	return text
}

// marshalLoginAnswer encodes the answer under the result limit. A snapshot
// that does not fit drops qr_text and keeps the page URL with a stale-picture
// warning; anything still too large is an upstream failure so the caller can
// invalidate the undelivered ticket.
func marshalLoginAnswer(ans *loginAnswer) ([]byte, error) {
	body, err := json.Marshal(ans)
	if err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "result could not be encoded")
	}
	if len(body) > tara.ResultLimit && ans.QRText != "" {
		ans.QRText = ""
		ans.Note = loginNoteStale
		body, err = json.Marshal(ans)
		if err != nil {
			return nil, tara.Errf(tara.CodeUpstream, "result could not be encoded")
		}
	}
	if len(body) > tara.ResultLimit {
		return nil, tara.Errf(tara.CodeUpstream, "result too large")
	}
	return body, nil
}

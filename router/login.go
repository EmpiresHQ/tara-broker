package router

import (
	"bytes"
	"context"
	"encoding/json"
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
	toolLogin = "login"

	loginAttemptLimit  = 3
	loginAttemptWindow = 10 * time.Minute

	loginDeniedText      = "login is not allowed for this token"
	loginDisabledText    = "the service is disabled"
	loginTooManyText     = "too many login attempts, wait"
	loginUnavailableText = "login is not available"
	loginNotWaitingText  = "service is not waiting for a login"
	loginCardText        = "an agent may not use local signing"
	loginStoredPushText  = "login method does not support stored inputs"
	loginViewerText      = "login viewer is not available"
	loginAttemptText     = "the login attempt could not be confirmed"
	loginCancelledText   = "login request was cancelled"

	loginPendingState   = "pending"
	loginVerifyingState = "verifying"

	loginConnectedState = string(tara.StateConnected)
	loginNoteConnected  = "already connected"
	loginNoteQR         = "Scan qr_text with the Smart-ID app, or open url in a browser; qr_text may be stale."
	loginNoteCompare    = "Compare control_code on the phone and approve the login, or open url in a browser."
	loginNoteURLOnly    = "Open url in a browser for the login picture."
	loginNoteStale      = "The picture may be stale; open url in a browser for a fresh picture."
	loginNextStatus     = "call login_status with the same service for the next step"
)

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
	if r.opt.Live == nil {
		return deny(auditService, tara.Errf(tara.CodeDenied, loginUnavailableText))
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

	if chosen.LocalCard || chosen.Method == tara.LoginIDCard ||
		chosen.Surface == authn.SurfaceWidget || chosen.Surface == authn.SurfaceRedirect {
		return authn.Offer{}, tara.Errf(tara.CodeBadRequest, loginCardText)
	}
	if chosen.Method != authn.MethodSmartIDQR && !chosen.StoredPush {
		return authn.Offer{}, tara.Errf(tara.CodeBadRequest, loginStoredPushText)
	}
	return chosen, nil
}

// loginResultAnswer builds the pending attempt's answer from the fresh view
// and the effective offer. The raw device link is rendered to bounded terminal
// text and never returned itself.
func loginResultAnswer(view tara.LoginView, offer authn.Offer, url string) loginAnswer {
	ans := loginAnswer{
		State:   view.State,
		Surface: string(view.Surface),
		URL:     url,
		Next:    loginNextStatus,
	}
	if ans.State == "" {
		ans.State = loginPendingState
	}
	if ans.Surface == "" {
		ans.Surface = string(offer.Surface)
	}
	if code := loginControlCode(view.ControlCode); code != "" {
		ans.ControlCode = code
	}
	if qr := loginQRText(view); qr != "" {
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

// loginQRText renders the fresh picture as bounded terminal text. Any invalid
// or absent picture is omitted rather than failing the login call.
func loginQRText(view tara.LoginView) string {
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

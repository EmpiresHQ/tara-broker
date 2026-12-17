package tara

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// The messages a failed login attempt shows. The dashboard draws them, and none
// of them holds text from a portal (contracts sections 3 and 8).
const (
	loginMsgUnreachable     = "could not reach the login page"
	loginMsgLeftHosts       = "the login chain left the allowed hosts"
	loginMsgNotUnderstood   = "the login page was not understood"
	loginMsgRejected        = "the login was rejected"
	loginMsgSessionGone     = "the TARA session expired"
	loginMsgTimedOut        = "the login timed out"
	loginMsgNotCompleted    = "the login could not be completed"
	loginMsgNotSaved        = "could not save the session"
	loginMsgDetailsChanged  = "the owner login details changed"
	loginMsgDifferentPerson = "the login was confirmed by a different person"
	loginMsgFirewallBlocked = "the portal's firewall refused the login; try again in a minute"
)

// The states a login view reports: "done" is reached by the completion that
// publishes the session.
const (
	loginStatePending   = "pending"
	loginStateVerifying = "verifying"
	loginStateDone      = "done"
	loginStateFailed    = "failed"
)

// The fixed refusals of a login selection. They carry no caller-supplied value.
const (
	loginErrUnknownMethod      = "unknown login method"
	loginErrBindingUnavailable = "login binding is not available"
	loginErrMethodUnavailable  = "login method is not offered"
	loginErrSelectionAmbiguous = "login selection is ambiguous"
	loginErrSourceUnavailable  = "login source is not available"
	loginErrUnknownSource      = "unknown login source"
	loginErrMethodUnsupported  = "login method is not supported"
	loginErrStoredPushMissing  = "login method does not support stored inputs"
)

// The production issuer origins whose test base overrides may be aliased.
const (
	defaultTARABase     = "https://tara.ria.ee"
	defaultGovSSOOrigin = "https://govsso.ria.ee"
)

// errProofLanding says a provider returned a proof that its actual landing did
// not support.
var errProofLanding = errors.New("login proof does not match the actual landing")

// loginRun is one attempt's own work: its own cookie jar, its attempt runtime
// and the selected binding. Nothing it does can touch the service's live
// session.
type loginRun struct {
	c        *Core
	s        *svc
	a        *loginAttempt
	jar      *Jar
	rt       *loginRuntime
	deadline time.Time
	binding  authn.Binding
	offer    authn.Offer
}

// BeginLogin starts a login attempt on the service and returns its id. The
// attempt resolves the selected binding's offer, prepares it, runs the
// provider, finalizes the proof and proves the portal session through the
// shared completion. The service is StateLoggingIn from the moment this
// returns.
func (c *Core) BeginLogin(service string, opt LoginOptions) (string, error) {
	s, ok := c.svcs[service]
	if !ok || s == nil {
		return "", Errf(CodeBadRequest, "unknown service")
	}
	// Provider methods are never called under the service mutex: selection
	// works from the immutable offer snapshot built in New.
	offers := copyOfferList(c.offers[service])

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closing {
		return "", Errf(CodeNotConnected, "shutting down")
	}
	if s.state != StateNotConnected && s.state != StateLoggingIn {
		return "", Errf(CodeBadRequest, "service is not waiting for a login")
	}
	switch opt.Source {
	case Owner:
	case Agent, AutomaticCard:
		// Their source guards land with E16-T3c and E17.
		return "", Errf(CodeBadRequest, loginErrSourceUnavailable)
	default:
		return "", Errf(CodeBadRequest, loginErrUnknownSource)
	}
	if s.policy == nil {
		return "", Errf(CodeBadRequest, loginErrMethodUnavailable)
	}
	offer, err := selectLoginOffer(offers, opt)
	if err != nil {
		return "", err
	}
	binding, ok := s.loginBinding(offer.Binding)
	if !ok {
		return "", Errf(CodeBadRequest, loginErrBindingUnavailable)
	}
	// The runner drives the method that was actually selected, not whatever
	// the caller happened to leave in opt.Method.
	opt.Method = offer.Method
	switch offer.Method {
	case LoginSmartIDQR, LoginSmartIDCode, LoginMobileID:
	default:
		return "", Errf(CodeBadRequest, loginErrMethodUnsupported)
	}
	if !offer.StoredPush && (offer.Method == LoginSmartIDCode || offer.Method == LoginMobileID) &&
		opt.Phone == "" && opt.IDCode == "" {
		return "", Errf(CodeBadRequest, loginErrStoredPushMissing)
	}
	push, err := c.resolveOwnerPush(opt, offer.Method)
	if err != nil {
		return "", err
	}
	if offer.Method == LoginMobileID {
		if push == nil || push.push.idCode == "" || push.push.phone == "" {
			return "", Errf(CodeBadRequest, loginErrPhoneAndCode)
		}
	}

	id, err := newLoginID()
	if err != nil {
		return "", Errf(CodeUpstream, "could not start a login")
	}

	ctx, cancel := context.WithCancel(c.workCtx)
	deadline := c.clock.Now().Add(LoginTimeout)
	a := &loginAttempt{
		id:     id,
		gen:    s.gen,
		cancel: cancel,
		view: LoginView{
			AttemptID: id,
			Binding:   offer.Binding,
			Provider:  offer.Provider,
			Method:    offer.Method,
			State:     loginStatePending,
			Surface:   offer.Surface,
			Need:      offer.Input,
			Revision:  1,
			Deadline:  deadline,
			Source:    opt.Source,
		},
		push: push,
	}
	a.browser = newBrowserController(ctx, c.clock, service, id, s.gen, opt.Source, offer.Method, deadline)
	jar := NewJar(c.clock.Now, c.opts.AllowInsecureHTTP)
	rt, err := newLoginRuntime(ctx, loginRuntimeConfig{
		Clock:            c.clock,
		Logger:           c.opts.Logger,
		Service:          s.def.Name(),
		Jar:              jar,
		Transport:        c.opts.Transport,
		AllowInsecure:    c.opts.AllowInsecureHTTP,
		PortalOrigin:     s.def.Origin(),
		Routes:           binding.Routes,
		ProviderRoutes:   binding.ProviderRoutes,
		AllowHTTPLanding: true,
		Inputs:           push,
		Browser:          a.browser,
		Show: func(p authn.Prompt) error {
			return c.applyLoginPrompt(s, a, p)
		},
		OriginAliases: c.loginOriginAliases(),
		Deadline:      deadline,
	})
	if err != nil {
		cancel()
		return "", Errf(CodeBadRequest, "could not start a login")
	}

	if s.login != nil {
		s.login.cancel()
	}
	s.login = a
	s.state = StateLoggingIn

	l := &loginRun{
		c:        c,
		s:        s,
		a:        a,
		jar:      jar,
		rt:       rt,
		deadline: deadline,
		binding:  binding,
		offer:    offer,
	}
	c.wg.Add(1)
	go l.run(ctx)
	return id, nil
}

// copyOfferList returns a deep copy of an offer snapshot, so a caller can
// never mutate the offers the core selects from.
func copyOfferList(in []authn.Offer) []authn.Offer {
	if in == nil {
		return nil
	}
	out := make([]authn.Offer, len(in))
	for i, o := range in {
		out[i] = copyLoginOffer(o)
	}
	return out
}

// loginBinding returns the service's selected binding by key. The policy copy
// is immutable, so the binding is returned as a value copy.
func (s *svc) loginBinding(key string) (authn.Binding, bool) {
	if s == nil || s.policy == nil {
		return authn.Binding{}, false
	}
	for _, b := range s.policy.Login.Bindings {
		if b.Key == key {
			return copiedBinding(b), true
		}
	}
	return authn.Binding{}, false
}

// loginOriginAliases maps the production issuer origins to the test-only base
// overrides of Options, when they differ from production. Production runs with
// no alias.
func (c *Core) loginOriginAliases() map[string]string {
	aliases := make(map[string]string)
	if base := strings.TrimSuffix(c.opts.TARABase, "/"); base != "" && base != defaultTARABase {
		aliases[defaultTARABase] = base
	}
	if host := c.opts.GovSSOHost; host != "" {
		origin := host
		if !strings.Contains(origin, "://") {
			origin = "https://" + origin
		}
		if origin != defaultGovSSOOrigin {
			aliases[defaultGovSSOOrigin] = origin
		}
	}
	if len(aliases) == 0 {
		return nil
	}
	return aliases
}

// selectLoginOffer resolves a login selection against the service's declared
// bindings and offers. With no method named it prefers Smart-ID QR only when
// that method is advertised, and refuses an ambiguous or unsupported choice
// before any request is sent.
func selectLoginOffer(offers []authn.Offer, opt LoginOptions) (authn.Offer, error) {
	if opt.Method != "" && !validLoginMethod(opt.Method) {
		return authn.Offer{}, Errf(CodeBadRequest, loginErrUnknownMethod)
	}
	candidates := offers
	if opt.Binding != "" {
		filtered := make([]authn.Offer, 0, len(candidates))
		for _, o := range candidates {
			if o.Binding == opt.Binding {
				filtered = append(filtered, o)
			}
		}
		if len(filtered) == 0 {
			return authn.Offer{}, Errf(CodeBadRequest, loginErrBindingUnavailable)
		}
		candidates = filtered
	}
	if opt.Method != "" {
		filtered := make([]authn.Offer, 0, len(candidates))
		for _, o := range candidates {
			if o.Method == opt.Method {
				filtered = append(filtered, o)
			}
		}
		if len(filtered) == 0 {
			return authn.Offer{}, Errf(CodeBadRequest, loginErrMethodUnavailable)
		}
		if len(filtered) > 1 {
			return authn.Offer{}, Errf(CodeBadRequest, loginErrSelectionAmbiguous)
		}
		return filtered[0], nil
	}
	var qrs []authn.Offer
	for _, o := range candidates {
		if o.Method == authn.MethodSmartIDQR {
			qrs = append(qrs, o)
		}
	}
	switch {
	case len(qrs) == 1:
		return qrs[0], nil
	case len(qrs) > 1:
		return authn.Offer{}, Errf(CodeBadRequest, loginErrSelectionAmbiguous)
	case len(candidates) == 1:
		return candidates[0], nil
	case len(candidates) == 0:
		return authn.Offer{}, Errf(CodeBadRequest, loginErrMethodUnavailable)
	default:
		return authn.Offer{}, Errf(CodeBadRequest, loginErrSelectionAmbiguous)
	}
}

// validLoginMethod reports whether m is one of the four declared methods.
func validLoginMethod(m LoginMethod) bool {
	switch m {
	case LoginSmartIDQR, LoginSmartIDCode, LoginMobileID, LoginIDCard:
		return true
	}
	return false
}

// Login returns what the dashboard draws for the service's current attempt: a
// copy of what the attempt's goroutine last published, or the zero view when
// there is no attempt.
func (c *Core) Login(service string) LoginView {
	s, ok := c.svcs[service]
	if !ok || s == nil {
		return LoginView{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.login == nil {
		return LoginView{}
	}
	view := s.login.view
	now := c.clock.Now()
	switch {
	case !view.Deadline.IsZero() && !now.Before(view.Deadline):
		clearLoginFrame(&view)
	case !view.FrameUntil.IsZero() && !now.Before(view.FrameUntil):
		clearLoginFrame(&view)
	}
	return view
}

// CancelLogin gives up on the current attempt and puts the service back to not
// connected. In any other state it does nothing: there is nothing to give up.
func (c *Core) CancelLogin(service string) {
	s, ok := c.svcs[service]
	if !ok || s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != StateLoggingIn || s.login == nil {
		return
	}
	s.login.cancel()
	s.login = nil
	s.state = StateNotConnected
}

// CancelAttempt gives up on one exact attempt of the service. It reports
// whether that attempt was the current one and was cancelled.
func (c *Core) CancelAttempt(service, attemptID string) bool {
	if attemptID == "" {
		return false
	}
	s, ok := c.svcs[service]
	if !ok || s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != StateLoggingIn || s.login == nil {
		return false
	}
	if s.login.id != attemptID || s.login.gen != s.gen {
		return false
	}
	s.login.cancel()
	s.login = nil
	s.state = StateNotConnected
	return true
}

// clearLoginFrame forgets the frame and comparison code of an old stage.
func clearLoginFrame(view *LoginView) {
	view.DeviceLink = ""
	view.QRPNG = ""
	view.ControlCode = ""
}

// loginUpdate runs fn under the state mutex, and only while the attempt is
// still the service's own: a replaced or cancelled attempt, a service that was
// disabled, and a daemon that is shutting down all change nothing.
//
// A phase change clears the old frame and code and advances the revision; a
// prompt change inside the same stage keeps the stage revision.
func (c *Core) loginUpdate(s *svc, a *loginAttempt, fn func()) bool {
	if s == nil || a == nil || fn == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || s.state != StateLoggingIn || s.login != a || s.gen != a.gen {
		return false
	}
	before := a.view
	fn()
	after := a.view
	if after.State != before.State {
		clearLoginFrame(&after)
		after.Revision = before.Revision + 1
	}
	a.view = after
	return true
}

// loginFail marks the attempt failed with one of the fixed messages and puts
// the service back to not connected. It reports whether the attempt was still
// the service's own, so a replaced or cancelled attempt changes nothing.
func (c *Core) loginFail(s *svc, a *loginAttempt, msg string) bool {
	return c.loginUpdate(s, a, func() {
		a.view.State = loginStateFailed
		a.view.Error = msg
		s.state = StateNotConnected
	})
}

// newLoginID returns the id of one attempt: 16 random bytes as hex.
func newLoginID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// run executes one attempt in order: Prepare, provider Run, proof validation
// against the binding and actual landing, Finalize, then completePortal. Each
// step runs at most once on the attempt's jar and runtime; any failure ends the
// attempt with a fixed message and nothing published.
func (l *loginRun) run(ctx context.Context) {
	defer l.c.wg.Done()
	// A plugin that panics ends its attempt and not the daemon: the worker and
	// everything else must survive a fault of one plugin.
	defer func() {
		if r := recover(); r != nil {
			l.fail(loginMsgUnreachable, nil)
		}
	}()
	defer l.rt.Close()
	defer l.a.browser.retire()

	start, err := l.binding.Prepare(ctx, l.rt, l.offer)
	if err != nil {
		l.handleError(ctx, err)
		return
	}
	if start.Redirect != "" {
		if err := l.rt.approveStart(start.Redirect); err != nil {
			l.handleError(ctx, err)
			return
		}
	}
	proof, err := l.binding.Provider.Run(ctx, l.rt, l.offer, start)
	if err != nil {
		l.handleError(ctx, err)
		return
	}
	if err := l.validateProof(proof); err != nil {
		l.handleError(ctx, err)
		return
	}
	if ctx.Err() != nil {
		return
	}
	if err := l.binding.Finalize(ctx, l.rt, proof); err != nil {
		l.handleError(ctx, err)
		return
	}
	if ctx.Err() != nil {
		return
	}
	if !l.c.loginUpdate(l.s, l.a, func() { l.a.view.State = loginStateVerifying }) {
		return
	}
	l.rt.Close()
	if published, detail := l.c.completePortalAttempt(ctx, l.s, l.a, l.jar, l.deadline); !published {
		if reason, failed := l.attemptFailure(); failed {
			// A proof timeout has no step of its own: name the step the
			// attempt's runtime last reached, without claiming an answer.
			if detail.step == "" && detail.class == "timeout" && l.rt != nil {
				if step, _ := l.rt.lastHTTPStep(); step != "" {
					detail.step = step
				}
			}
			l.logFailure(reason, detail)
		}
	}
}

// validateProof checks the proof shape and that it is supported by what the
// attempt really did: a landed proof needs a successful landing on the exact
// portal origin, and a session-in-jar proof needs a portal cookie in the jar.
func (l *loginRun) validateProof(proof authn.Proof) error {
	if err := authn.ValidateProof(proof); err != nil {
		return err
	}
	switch proof.Kind {
	case authn.Landed:
		if !l.rt.landedOnPortal() {
			return errProofLanding
		}
	case authn.SessionInJar:
		u, err := url.Parse(l.rt.portalOrigin)
		if err != nil || u.Hostname() == "" || len(l.jar.Cookies(u)) == 0 {
			return errProofLanding
		}
	}
	return nil
}

// loginLogDetail is what the failure log line reports about the failing step:
// its loggable host and path, the HTTP status of the answer (0 when there was
// no HTTP answer) and the fixed error class, logged when status is 0.
type loginLogDetail struct {
	step   string
	status int
	class  string
}

// loginTimeoutDetail is the detail of a failure that had no HTTP answer because
// the attempt deadline passed or the answer came too late.
func loginTimeoutDetail() loginLogDetail {
	return loginLogDetail{class: "timeout"}
}

// loginClientTimeoutDetail is the detail of a proof timeout: the proof
// client's own last request step, with no HTTP answer and the timeout class.
func loginClientTimeoutDetail(cl *client) loginLogDetail {
	step := ""
	if cl != nil {
		step, _ = cl.lastRequest()
	}
	return loginLogDetail{step: step, class: "timeout"}
}

// loginClientDetail builds the detail of a failure of the proof client: its
// last request's loggable step and status, and the fixed class of err. A class
// that by nature has no HTTP answer reports status 0.
func loginClientDetail(cl *client, err error) loginLogDetail {
	step, status := "", 0
	if cl != nil {
		step, status = cl.lastRequest()
	}
	class := loginErrorClass(err)
	if loginFailureWithoutAnswer(class) {
		status = 0
	}
	return loginLogDetail{step: step, status: status, class: class}
}

// fail records the attempt's failure and goes no further. A failure that was
// recorded for the attempt logs its one warning line.
func (l *loginRun) fail(msg string, err error) {
	if l.c.loginFail(l.s, l.a, msg) {
		l.logFailure(msg, l.runtimeFailureDetail(msg, err))
	}
}

// runtimeFailureDetail builds the detail of a runner failure from the last
// step the attempt's runtime reached. A failure class that by nature has no
// HTTP answer reports status 0, and a deadline failure is always a timeout
// with no answer, whatever the previous request answered.
func (l *loginRun) runtimeFailureDetail(msg string, err error) loginLogDetail {
	step, status := "", 0
	if l.rt != nil {
		step, status = l.rt.lastHTTPStep()
	}
	class := loginErrorClass(err)
	if msg == loginMsgTimedOut {
		class = "timeout"
	}
	if loginFailureWithoutAnswer(class) {
		status = 0
	}
	return loginLogDetail{step: step, status: status, class: class}
}

// loginFailureWithoutAnswer reports whether a failure class means the failing
// step itself had no HTTP answer.
func loginFailureWithoutAnswer(class string) bool {
	switch class {
	case "transport", "timeout", "cancelled", "url", "request", "prompt", "card", "contact", "input":
		return true
	}
	return false
}

// attemptFailure reports the fixed reason of a failure already recorded for
// the attempt, when the attempt is still the service's own and has failed.
func (l *loginRun) attemptFailure() (string, bool) {
	if l == nil || l.s == nil || l.a == nil {
		return "", false
	}
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	if l.s.login != l.a || l.a.view.State != loginStateFailed {
		return "", false
	}
	return l.a.view.Error, true
}

// logFailure writes the single warning line of a failed attempt: the service,
// the selected method, the loggable host and path of the failing step, its
// HTTP status (0 without an HTTP answer) and the owner-facing reason. A
// failure without an HTTP answer also names the error class. No query, body,
// cookie, token, dynamic path segment, personal code or phone ever enters the
// line.
func (l *loginRun) logFailure(reason string, detail loginLogDetail) {
	if l == nil || l.c == nil || l.c.opts.Logger == nil || l.s == nil || l.s.def == nil {
		return
	}
	attrs := []any{
		"service", l.s.def.Name(),
		"method", string(l.offer.Method),
		"step", detail.step,
		"status", detail.status,
		"reason", reason,
	}
	if detail.status == 0 {
		attrs = append(attrs, "class", detail.class)
	}
	l.c.opts.Logger.Warn("login failed", attrs...)
}

// loginErrorClass names the fixed class of a failure. It is one of a small set
// of words written here, never a portal value.
func loginErrorClass(err error) string {
	switch {
	case err == nil:
		return "login"
	case errors.Is(err, errLoginRuntimeTransport):
		return "transport"
	case errors.Is(err, errLoginRuntimeBlocked):
		return "blocked"
	case errors.Is(err, errLoginRuntimeExpired), errors.Is(err, errLoginRuntimeLateLanding):
		return "timeout"
	case errors.Is(err, errLoginRuntimeOver):
		return "cancelled"
	case errors.Is(err, errLoginRuntimeRedirects):
		return "redirects"
	case errors.Is(err, errLoginRuntimeURL), errors.Is(err, errLoginRuntimeRoute),
		errors.Is(err, errLoginRuntimeKey):
		return "url"
	case errors.Is(err, errLoginRuntimeBody), errors.Is(err, errLoginRuntimeEncoding),
		errors.Is(err, errLoginRuntimeImage):
		return "body"
	case errors.Is(err, errLoginRuntimeStatus):
		return "status"
	case errors.Is(err, errLoginRuntimeDecode):
		return "decode"
	case errors.Is(err, errLoginRuntimeRequest), errors.Is(err, errLoginRuntimeArgs):
		return "request"
	case errors.Is(err, errLoginRuntimePrompt):
		return "prompt"
	case errors.Is(err, errLoginRuntimeNoCard):
		return "card"
	case errors.Is(err, errLoginRuntimeContact):
		return "contact"
	case errors.Is(err, errLoginRuntimeInput), errors.Is(err, errLoginRuntimeUsed):
		return "input"
	case errors.Is(err, errProofLanding):
		return "landing"
	}
	var taraErr *Error
	if errors.As(err, &taraErr) {
		switch taraErr.Code {
		case CodeTimeout:
			return "timeout"
		case CodeUpstream:
			if errors.Is(err, ErrTransport) {
				return "transport"
			}
			return "upstream"
		case CodeBadRequest:
			return "request"
		case CodeResourceDenied, CodeDenied:
			return "denied"
		case CodeStorage:
			return "storage"
		}
		return "provider"
	}
	return "provider"
}

// handleError records the fixed failure of one runner step. A cancelled
// attempt has already been cleared, so nothing is published for it.
func (l *loginRun) handleError(ctx context.Context, err error) {
	if ctx != nil && ctx.Err() != nil {
		return
	}
	var msg string
	switch {
	case errors.Is(err, errLoginRuntimeLateLanding):
		msg = loginMsgNotCompleted
	case errors.Is(err, errLoginRuntimeContact):
		msg = loginMsgDetailsChanged
	case l.c.clock != nil && !l.c.clock.Now().Before(l.deadline):
		msg = loginMsgTimedOut
	default:
		msg = loginFailureMessage(err)
	}
	l.fail(msg, err)
}

// loginFailureMessage maps a runtime or provider failure to the fixed message
// the view may show. No portal text is ever carried over.
func loginFailureMessage(err error) string {
	switch {
	case err == nil:
		return loginMsgNotCompleted
	case errors.Is(err, errLoginRuntimeExpired):
		return loginMsgTimedOut
	case errors.Is(err, errLoginRuntimeBlocked):
		return loginMsgFirewallBlocked
	case errors.Is(err, errLoginRuntimeContact):
		return loginMsgDetailsChanged
	case errors.Is(err, errLoginRuntimeURL):
		return loginMsgLeftHosts
	case errors.Is(err, errLoginRuntimeRedirects):
		return loginMsgUnreachable
	case errors.Is(err, errLoginRuntimeTransport):
		return loginMsgUnreachable
	case errors.Is(err, errLoginRuntimeOver), errors.Is(err, errLoginRuntimeArgs):
		return loginMsgNotCompleted
	case errors.Is(err, errLoginRuntimeBody), errors.Is(err, errLoginRuntimeEncoding),
		errors.Is(err, errLoginRuntimeImage), errors.Is(err, errLoginRuntimeStatus),
		errors.Is(err, errLoginRuntimeDecode), errors.Is(err, errLoginRuntimeRequest),
		errors.Is(err, errLoginRuntimeKey):
		return loginMsgNotUnderstood
	case errors.Is(err, errLoginRuntimePrompt):
		return loginMsgNotUnderstood
	case errors.Is(err, errLoginRuntimeLateLanding):
		return loginMsgNotCompleted
	case errors.Is(err, errLoginRuntimeNoCard), errors.Is(err, errProofLanding):
		return loginMsgNotCompleted
	case errors.Is(err, errLoginRuntimeUsed), errors.Is(err, errLoginRuntimeInput):
		return loginMsgNotCompleted
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "login was rejected"), strings.Contains(msg, "USER_REFUSED"):
		return loginMsgRejected
	case strings.Contains(msg, "session expired"):
		return loginMsgSessionGone
	case strings.Contains(msg, "was not understood"), strings.Contains(msg, "not understood"):
		return loginMsgNotUnderstood
	default:
		return loginMsgNotCompleted
	}
}

// applyLoginPrompt publishes one validated provider prompt into the attempt's
// view: only the surface's payload is kept and the revision advances.
func (c *Core) applyLoginPrompt(s *svc, a *loginAttempt, p authn.Prompt) error {
	if err := validRuntimePrompt(p); err != nil {
		return err
	}
	ok := c.loginUpdate(s, a, func() {
		a.view.DeviceLink = ""
		a.view.QRPNG = ""
		a.view.ControlCode = ""
		switch p.Surface {
		case authn.SurfaceQRLink:
			a.view.DeviceLink = p.DeviceLink
		case authn.SurfaceQRPNG:
			a.view.QRPNG = p.PNGDataURI
		case authn.SurfaceCompare:
			a.view.ControlCode = p.ControlCode
		}
		a.view.FrameUntil = p.FrameUntil
		if p.Verifying {
			a.view.State = loginStateVerifying
		}
	})
	if !ok {
		return errLoginRuntimeOver
	}
	return nil
}

// upgradeHopToHTTPS turns an http URL into https, dropping an explicit port
// :80. Any other scheme, and an https URL at all, is left as it is.
func upgradeHopToHTTPS(u *url.URL) {
	if u == nil || u.Scheme != "http" {
		return
	}
	u.Scheme = "https"
	if u.Port() != "80" {
		return
	}
	host := u.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	u.Host = host
}

// hostOf returns the host name of an absolute URL, or "" when it has none.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

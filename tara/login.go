package tara

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// The messages a failed login attempt shows. The dashboard draws them, and none
// of them holds text from TARA (contracts sections 3 and 8).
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
)

// The states a login view reports: "done" is reached by the completion that
// publishes the session.
const (
	loginStatePending   = "pending"
	loginStateVerifying = "verifying"
	loginStateDone      = "done"
	loginStateFailed    = "failed"
)

// The answers TARA's QR poll reports.
const (
	loginStatusPending   = "PENDING"
	loginStatusCompleted = "COMPLETED"
)

// loginAccept is the Accept header TARA's AJAX endpoints require: a bare
// request without it gets the HTML page instead of an answer.
const loginAccept = "application/json, text/plain, */*"

// errLoginStopped is what do returns when it refused to send a request and has
// already recorded why. The caller has nothing left to do but stop.
var errLoginStopped = errors.New("login stopped")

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

// loginRun is one attempt's own work: its own cookie jar and HTTP client, so
// that nothing it does can touch the service's live session.
type loginRun struct {
	c        *Core
	s        *svc
	a        *loginAttempt
	jar      *Jar
	httpc    *http.Client
	deadline time.Time
	inputs   *loginPushInputs // pinned owner push inputs, nil when none
}

// BeginLogin starts a login attempt on the service and returns its id. The
// attempt walks the service's login chain to TARA on its own goroutine, with
// its own cookie jar, and polls until TARA reports COMPLETED (E3-T18) or it
// fails. The service is StateLoggingIn from the moment this returns.
func (c *Core) BeginLogin(service string, opt LoginOptions) (string, error) {
	s, ok := c.svcs[service]
	if !ok || s == nil {
		return "", Errf(CodeBadRequest, "unknown service")
	}
	// Provider methods are never called under the service mutex: collect the
	// effective offers before taking it, then select from that snapshot.
	configured := s.policy != nil
	var offers []authn.Offer
	if configured {
		offers = s.offerList()
	}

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
	offer, err := selectLoginOffer(configured, offers, opt)
	if err != nil {
		return "", err
	}
	// The driver runs the method that was actually selected, not whatever the
	// caller happened to leave in opt.Method.
	opt.Method = offer.Method
	switch offer.Method {
	case LoginSmartIDQR, LoginMobileID:
	default:
		// Other methods arrive with the provider runner.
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
	driverOpt := opt
	if offer.Method == LoginMobileID {
		if push == nil || push.push.idCode == "" || push.push.phone == "" {
			return "", Errf(CodeBadRequest, loginErrPhoneAndCode)
		}
		driverOpt.Phone = push.push.phone
		driverOpt.IDCode = push.push.idCode
	}

	id, err := newLoginID()
	if err != nil {
		return "", Errf(CodeUpstream, "could not start a login")
	}
	if s.login != nil {
		s.login.cancel()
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
	s.login = a
	s.state = StateLoggingIn

	jar := NewJar(c.clock.Now, c.opts.AllowInsecureHTTP)
	l := &loginRun{
		c:   c,
		s:   s,
		a:   a,
		jar: jar,
		httpc: &http.Client{
			Transport:     c.opts.Transport,
			Jar:           jar,
			Timeout:       RequestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		// The whole attempt, from this moment to publication, must finish
		// before the deadline.
		deadline: deadline,
		inputs:   push,
	}
	c.wg.Add(1)
	go l.run(ctx, driverOpt)
	return id, nil
}

// selectLoginOffer resolves a login selection against the service's declared
// bindings and offers. With no method named it prefers Smart-ID QR only when
// that method is advertised, and refuses an ambiguous or unsupported choice
// before any request is sent.
func selectLoginOffer(configured bool, offers []authn.Offer, opt LoginOptions) (authn.Offer, error) {
	if !configured {
		// Bare test fixtures keep the legacy two-method driver until E19-T4.
		if opt.Binding != "" {
			return authn.Offer{}, Errf(CodeBadRequest, loginErrBindingUnavailable)
		}
		switch opt.Method {
		case "", LoginSmartIDQR:
			return authn.Offer{Method: LoginSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink}, nil
		case LoginMobileID:
			return authn.Offer{
				Method: LoginMobileID, Input: authn.InputPhoneAndCode,
				Surface: authn.SurfaceCompare, StoredPush: true,
			}, nil
		default:
			if !validLoginMethod(opt.Method) {
				return authn.Offer{}, Errf(CodeBadRequest, loginErrUnknownMethod)
			}
			return authn.Offer{}, Errf(CodeBadRequest, loginErrMethodUnavailable)
		}
	}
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
// A phase change clears the old frame and code, and any visible change to the
// snapshot advances its revision.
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
	}
	if after != before {
		after.Revision = before.Revision + 1
	}
	a.view = after
	return true
}

// loginFail marks the attempt failed with one of the fixed messages and puts
// the service back to not connected. It does not lock the state mutex itself.
func (c *Core) loginFail(s *svc, a *loginAttempt, msg string) {
	c.loginUpdate(s, a, func() {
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

// run walks one attempt from the service's login start to its poll loop. opt
// carries what the Mobile-ID exchange needs and never leaves this call: neither
// the phone number nor the personal code is kept anywhere else.
func (l *loginRun) run(ctx context.Context, opt LoginOptions) {
	defer l.c.wg.Done()
	// A plugin that panics ends its attempt and not the daemon: the worker and
	// everything else must survive a fault of one plugin.
	defer func() {
		if r := recover(); r != nil {
			l.fail(loginMsgUnreachable)
		}
	}()

	final, ans, ok := l.follow(ctx, l.s.def.LoginStart())
	if !ok {
		return
	}
	csrf, ok := l.loginPage(final, ans)
	if !ok {
		return
	}
	if opt.Method == LoginMobileID {
		next, ok := l.initMID(ctx, csrf, opt)
		if !ok {
			return
		}
		l.pollMID(ctx, next)
		return
	}
	if !l.initQR(ctx, csrf) {
		return
	}
	l.poll(ctx, csrf)
}

// fail records the attempt's failure and goes no further.
func (l *loginRun) fail(msg string) {
	l.c.loginFail(l.s, l.a, msg)
}

// loginAnswer is the part of one answer of the login that the login needs.
type loginAnswer struct {
	status int
	header http.Header
	body   []byte
}

// do sends one request of the login, and it is the only way a request of the
// login is ever sent: a URL outside the allowed hosts and a spent deadline are
// refused here, before anything leaves the process.
func (l *loginRun) do(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		l.fail(loginMsgUnreachable)
		return nil, errLoginStopped
	}
	// A portal may hand the login chain back on plain http (measured on
	// hoiatustrahv.politsei.ee): the hop is sent as https instead, and the
	// host check below applies to the changed URL as before. In the tests'
	// insecure mode nothing changes.
	if !l.c.opts.AllowInsecureHTTP && req.URL.Scheme == "http" {
		upgradeHopToHTTPS(req.URL)
		req.Host = req.URL.Host
	}
	if !l.allowedHop(req.URL) {
		l.fail(loginMsgLeftHosts)
		return nil, errLoginStopped
	}
	if l.inputs != nil {
		if err := l.inputs.recheck(req.Context()); err != nil {
			l.fail(loginMsgDetailsChanged)
			return nil, errLoginStopped
		}
	}
	if !l.c.clock.Now().Before(l.deadline) {
		l.fail(loginMsgTimedOut)
		return nil, errLoginStopped
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	return l.httpc.Do(req)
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

// send performs one request of the login and reads its answer. A request do
// refused to send has already recorded the attempt's failure.
func (l *loginRun) send(req *http.Request) (*loginAnswer, bool) {
	resp, err := l.do(req)
	if err != nil {
		if !errors.Is(err, errLoginStopped) {
			l.fail(loginMsgUnreachable)
		}
		return nil, false
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		l.fail(loginMsgUnreachable)
		return nil, false
	}
	return &loginAnswer{status: resp.StatusCode, header: resp.Header, body: body}, true
}

// allowedHop reports whether the login may request u: https (http in a test
// core) on a host of the service, a host the service names for its login, the
// TARA host or the GovSSO host.
func (l *loginRun) allowedHop(u *url.URL) bool {
	if u == nil || u.Hostname() == "" {
		return false
	}
	if u.Scheme != "https" && !(l.c.opts.AllowInsecureHTTP && u.Scheme == "http") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, allowed := range l.allowedHosts() {
		if host == strings.ToLower(allowed) {
			return true
		}
	}
	return false
}

// allowedHosts returns the host names the login chain may pass through.
func (l *loginRun) allowedHosts() []string {
	hosts := append([]string(nil), l.s.def.LoginHosts()...)
	return append(hosts, hostOf(l.s.def.Origin()), hostOf(l.c.opts.TARABase), l.c.opts.GovSSOHost)
}

// hostOf returns the host name of an absolute URL, or "" when it has none.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// originOf returns the scheme and host of an absolute URL, or "" when it has
// none.
func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// taraBase is the TARA base URL the login builds its endpoints on.
func (l *loginRun) taraBase() string {
	return strings.TrimSuffix(l.c.opts.TARABase, "/")
}

// follow walks the redirect chain from start to the page it ends on. It stops at
// the first answer that is not a redirect and hands back where it ended and what
// the portal said there: which page that has to be is the caller's business, so
// that the completion (E3-T18) can follow the same chain back to the service.
func (l *loginRun) follow(ctx context.Context, start string) (*url.URL, *loginAnswer, bool) {
	current, err := url.Parse(start)
	if err != nil || current.Host == "" {
		l.fail(loginMsgUnreachable)
		return nil, nil, false
	}
	for hops := 0; hops < MaxLoginHops; hops++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, current.String(), nil)
		if err != nil {
			l.fail(loginMsgUnreachable)
			return nil, nil, false
		}
		ans, ok := l.send(req)
		if !ok {
			return nil, nil, false
		}
		if ans.status < 300 || ans.status >= 400 {
			return current, ans, true
		}
		location := ans.header.Get("Location")
		if location == "" {
			l.fail(loginMsgUnreachable)
			return nil, nil, false
		}
		next, err := current.Parse(location)
		if err != nil {
			l.fail(loginMsgUnreachable)
			return nil, nil, false
		}
		current = next
	}
	l.fail(loginMsgUnreachable)
	return nil, nil, false
}

// loginPage checks that the chain ended on TARA's login page and reads the CSRF
// token the page renders.
func (l *loginRun) loginPage(at *url.URL, ans *loginAnswer) (string, bool) {
	if !strings.EqualFold(at.Hostname(), hostOf(l.c.opts.TARABase)) || ans.status != http.StatusOK {
		l.fail(loginMsgUnreachable)
		return "", false
	}
	csrf := extractCSRF(ans.body)
	if csrf == "" {
		l.fail(loginMsgNotUnderstood)
		return "", false
	}
	return csrf, true
}

// ajaxHeaders sets the headers TARA's AJAX endpoints demand: the QR and
// Mobile-ID inits and the accept request are the same kind of form post.
func ajaxHeaders(req *http.Request, taraBase, referer string) {
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", loginAccept)
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Origin", originOf(taraBase))
	req.Header.Set("Referer", referer)
}

// initQR starts the QR exchange on TARA's login page.
func (l *loginRun) initQR(ctx context.Context, csrf string) bool {
	base := l.taraBase()
	form := url.Values{"_csrf": {csrf}, "remember": {"on"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		base+"/auth/sid/qr-code/init", strings.NewReader(form.Encode()))
	if err != nil {
		l.fail(loginMsgNotUnderstood)
		return false
	}
	ajaxHeaders(req, base, base+"/auth/init")
	ans, ok := l.send(req)
	if !ok {
		return false
	}
	if ans.status >= 400 {
		l.fail(loginMsgNotUnderstood)
		return false
	}
	return true
}

// pollAnswer is what one of TARA's poll exchanges answers. The QR exchange
// reports a device link and a status; the Mobile-ID exchange reports its status
// under "name". The message that comes with an error is never used.
type pollAnswer struct {
	Status     string `json:"status"`
	Name       string `json:"name"`
	DeviceLink string `json:"deviceLink"`
	Error      string `json:"error"`
}

// pollExchange is one of the two exchanges a login follows to its end: the QR
// code a human scans and the Mobile-ID prompt a phone answers. They differ only
// in where they are polled, which page a poll belongs to, how the answer spells
// its status, and whether the poll names a Smart-ID session.
type pollExchange struct {
	path    string // endpoint path on TARA
	referer string // the page a poll belongs to
	// nameStatus is set for the Mobile-ID exchange: it reports its status in
	// "name" and only falls back to "status" when that is empty.
	nameStatus bool
	// deviceSession is set for the QR exchange: once a device link has been seen,
	// every poll names the Smart-ID session it carried.
	deviceSession bool
}

// statusOf returns the status an answer to this exchange reports.
func (ex pollExchange) statusOf(a pollAnswer) string {
	if ex.nameStatus && a.Name != "" {
		return a.Name
	}
	return a.Status
}

// qrExchange is the QR exchange of TARA's login page.
func qrExchange(base string) pollExchange {
	return pollExchange{
		path:          "/auth/sid/qr-code/poll",
		referer:       base + "/auth/sid/qr-code/init",
		deviceSession: true,
	}
}

// poll asks TARA what became of the QR code until the attempt ends.
func (l *loginRun) poll(ctx context.Context, csrf string) {
	l.pollUntil(ctx, csrf, qrExchange(l.taraBase()))
}

// pollUntil asks TARA what became of one exchange until the attempt ends. Every
// poll is a GET, never a POST: TARA treats a POST as a duplicate request and
// ends the whole login session.
func (l *loginRun) pollUntil(ctx context.Context, csrf string, ex pollExchange) {
	base := l.taraBase()
	sessionToken := ""

	for {
		// There is no separate deadline timer: two timers that are ready at once
		// would make the outcome random. The deadline is compared after waking.
		select {
		case <-ctx.Done():
			return // the attempt was cancelled or replaced
		case <-l.c.clock.After(LoginPoll):
		}
		if !l.c.clock.Now().Before(l.deadline) {
			l.fail(loginMsgTimedOut)
			return
		}

		target := base + ex.path
		if ex.deviceSession && sessionToken != "" {
			target += "?sessionToken=" + url.QueryEscape(sessionToken)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			l.fail(loginMsgNotUnderstood)
			return
		}
		req.Header.Set("Accept", loginAccept)
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
		req.Header.Set("Referer", ex.referer)
		ans, ok := l.send(req)
		if !ok {
			return
		}
		// The answer may have taken long enough for the deadline to pass while it
		// was on its way; such an answer is not ours to believe.
		if !l.c.clock.Now().Before(l.deadline) {
			l.fail(loginMsgTimedOut)
			return
		}
		if strings.HasPrefix(strings.TrimSpace(string(ans.body)), "<") {
			l.fail(loginMsgSessionGone)
			return
		}

		// The message TARA sends with an error is ours to ignore: it may hold
		// anything, and none of it may reach the view.
		var body pollAnswer
		if err := json.Unmarshal(ans.body, &body); err != nil {
			l.fail(loginMsgNotUnderstood)
			return
		}
		// Only the QR exchange has a device link: a Mobile-ID answer that carries one
		// anyway is not the view's to show.
		if ex.deviceSession && body.DeviceLink != "" {
			if token := linkParam(body.DeviceLink, "sessionToken"); token != "" {
				sessionToken = token
			}
			link := body.DeviceLink
			l.c.loginUpdate(l.s, l.a, func() { l.a.view.DeviceLink = link })
		}
		if body.Error != "" {
			l.fail(loginMsgRejected)
			return
		}
		switch ex.statusOf(body) {
		case loginStatusPending, "":
			// The human has not confirmed yet.
		case loginStatusCompleted:
			l.c.loginUpdate(l.s, l.a, func() { l.a.view.State = loginStateVerifying })
			l.finishLogin(ctx, csrf)
			return
		default:
			l.fail(loginMsgNotUnderstood)
			return
		}
	}
}

package tara

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// qrLogin is the login every test of this file begins with.
var qrLogin = LoginOptions{Method: LoginSmartIDQR}

// newLoginTest builds a started core on a fresh store and fake portal, with the
// one service enabled and waiting for a login, which is the state BeginLogin
// accepts.
func newLoginTest(t *testing.T) (*Core, *fakeportal.Portal) {
	t.Helper()
	p := fakeportal.New(t)
	c := newTestCore(t, testStore(t), p, newTestService(p))
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	return c, p
}

// newLoginTestWith builds a started core for one login test whose transport
// is rec instead of the fake portal's own, and whose AllowInsecureHTTP is
// insecure. The one service is enabled and waiting for a login.
func newLoginTestWith(t *testing.T, p *fakeportal.Portal, rec http.RoundTripper, insecure bool) *Core {
	t.Helper()
	opts := testCoreOptions(testStore(t), p, newTestService(p))
	opts.Transport = rec
	opts.AllowInsecureHTTP = insecure
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	return c
}

// recordedHop is one request as it reached the transport: the URL pieces and
// the Host field the login tests assert on.
type recordedHop struct {
	method      string
	scheme      string
	host        string // the URL's host as sent, including a port
	requestHost string // the request's own Host field as sent
	path        string
}

// hopTransport wraps the fake portal's transport, records every request that
// reaches it, and can replace the Location of the portal's login callback so
// that the last hop of the login chain is the URL a test asks for instead of
// the portal's own landing page.
type hopTransport struct {
	base    http.RoundTripper
	landing string // when set, the portal's callback redirects here

	mu   sync.Mutex
	hops []recordedHop
}

func (h *hopTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r == nil || r.URL == nil {
		return nil, errors.New("hopTransport: request without a URL")
	}
	h.mu.Lock()
	h.hops = append(h.hops, recordedHop{
		method:      r.Method,
		scheme:      r.URL.Scheme,
		host:        r.URL.Host,
		requestHost: r.Host,
		path:        r.URL.Path,
	})
	h.mu.Unlock()
	resp, err := h.base.RoundTrip(r)
	if err != nil || h.landing == "" {
		return resp, err
	}
	if r.Method == http.MethodGet && r.URL.Hostname() == "portal.test" &&
		r.URL.Path == "/sso/callback" && resp != nil && resp.Header.Get("Location") != "" {
		resp.Header.Set("Location", h.landing)
	}
	return resp, nil
}

// hopsTo returns the recorded requests whose path is path, in order.
func (h *hopTransport) hopsTo(path string) []recordedHop {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []recordedHop
	for _, hop := range h.hops {
		if hop.path == path {
			out = append(out, hop)
		}
	}
	return out
}

// allHops returns every recorded request, in order.
func (h *hopTransport) allHops() []recordedHop {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]recordedHop(nil), h.hops...)
}

// beginTestLogin starts a QR login that has to be accepted and returns its id.
func beginTestLogin(t *testing.T, c *Core) string {
	t.Helper()
	id, err := c.BeginLogin(runService, qrLogin)
	if err != nil {
		t.Fatalf("BeginLogin returned an error: %v", err)
	}
	if id == "" {
		t.Fatalf("BeginLogin returned an empty attempt id")
	}
	return id
}

// loginOf returns the view the core shows for the test service's login.
func loginOf(c *Core) LoginView { return c.Login(runService) }

// requestsToHost reports whether the fake portal received any request for this
// host. It records a request for a host it does not serve too, so a false
// answer means nothing left the core for that host.
func requestsToHost(p *fakeportal.Portal, host string) bool {
	for _, rec := range p.Requests() {
		if rec.Host == host {
			return true
		}
	}
	return false
}

// pollRecords returns the poll requests of TARA's QR exchange, in order.
func pollRecords(p *fakeportal.Portal) []fakeportal.Recorded {
	var out []fakeportal.Recorded
	for _, rec := range p.Requests() {
		if rec.Method == http.MethodGet && rec.Path == "/auth/sid/qr-code/poll" {
			out = append(out, rec)
		}
	}
	return out
}

func TestBeginSetsPendingSynchronously(t *testing.T) {
	c, _ := newLoginTest(t)

	id, err := c.BeginLogin(runService, qrLogin)
	if err != nil {
		t.Fatalf("BeginLogin returned an error: %v", err)
	}
	if id == "" {
		t.Fatalf("BeginLogin returned an empty attempt id")
	}

	view := c.Login(runService)
	if view.AttemptID != id {
		t.Fatalf("Login returned attempt %q right after BeginLogin returned %q", view.AttemptID, id)
	}
	if view.Method != LoginSmartIDQR {
		t.Fatalf("the attempt's method is %q, want %q", view.Method, LoginSmartIDQR)
	}
	if view.State != "pending" {
		t.Fatalf("a fresh attempt is in state %q, want %q", view.State, "pending")
	}
	if view.DeviceLink != "" || view.ControlCode != "" || view.Error != "" {
		t.Fatalf("a fresh attempt already carries a device link, a control code or an error")
	}

	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if status.State != StateLoggingIn {
		t.Fatalf("the service is in state %q while logging in, want %q", status.State, StateLoggingIn)
	}
}

func TestBeginRequiresState(t *testing.T) {
	cases := []struct {
		name string
		core func(t *testing.T) *Core
		svc  string
		opt  LoginOptions
		code Code
		want string
	}{
		{
			name: "connected",
			core: func(t *testing.T) *Core { return newExecTest(t).c },
			svc:  runService,
			opt:  qrLogin,
			code: CodeBadRequest,
			want: "bad_request: service is not waiting for a login",
		},
		{
			name: "disabled",
			core: func(t *testing.T) *Core {
				p := fakeportal.New(t)
				return newTestCore(t, testStore(t), p, newTestService(p))
			},
			svc:  runService,
			opt:  qrLogin,
			code: CodeBadRequest,
			want: "bad_request: service is not waiting for a login",
		},
		{
			name: "unknown service",
			core: func(t *testing.T) *Core { c, _ := newLoginTest(t); return c },
			svc:  "nope",
			opt:  qrLogin,
			code: CodeBadRequest,
			want: "bad_request: unknown service",
		},
		{
			name: "unknown method",
			core: func(t *testing.T) *Core { c, _ := newLoginTest(t); return c },
			svc:  runService,
			opt:  LoginOptions{Method: LoginMethod("sms")},
			code: CodeBadRequest,
			want: "bad_request: unknown login method",
		},
		{
			name: "after close",
			core: func(t *testing.T) *Core { c, _ := newLoginTest(t); c.Close(); return c },
			svc:  runService,
			opt:  qrLogin,
			code: CodeNotConnected,
			want: "not_connected: shutting down",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.core(t)
			id, err := c.BeginLogin(tc.svc, tc.opt)
			if id != "" {
				t.Fatalf("BeginLogin returned an attempt id together with a refusal")
			}
			if err == nil || err.Error() != tc.want {
				t.Fatalf("BeginLogin returned %v, want %q", err, tc.want)
			}
			if code := CodeOf(err); code != tc.code {
				t.Fatalf("BeginLogin gave code %q, want %q", code, tc.code)
			}
			if view := c.Login(tc.svc); view != (LoginView{}) {
				t.Fatalf("a refused BeginLogin left an attempt with state %q behind", view.State)
			}
			if tc.svc != runService {
				return
			}
			if got := stateOf(testSvc(t, c)); got == StateLoggingIn {
				t.Fatalf("a refused BeginLogin put the service in state %q", got)
			}
		})
	}
}

func TestDeviceLinkAppearsAndRotates(t *testing.T) {
	c, p := newLoginTest(t)
	beginTestLogin(t, c)

	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginOf(c).DeviceLink != "" })
	first := loginOf(c).DeviceLink
	if first == "" {
		t.Fatalf("the login never showed a device link")
	}
	link, err := url.Parse(first)
	if err != nil {
		t.Fatalf("the device link is not a URL")
	}
	token := link.Query().Get("sessionToken")
	if token == "" {
		t.Fatalf("the device link carries no session token")
	}

	// Every poll hands out a new device link, so the QR code the dashboard
	// draws changes with it.
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginOf(c).DeviceLink != first })
	second := loginOf(c).DeviceLink
	if second == first {
		t.Fatalf("the device link did not rotate")
	}
	if link, err := url.Parse(second); err != nil || link.Query().Get("sessionToken") != token {
		t.Fatalf("the rotated device link does not carry the same session")
	}

	// Once a device link has been seen, its session token is part of every poll.
	polls := pollRecords(p)
	if len(polls) != 3 {
		t.Fatalf("the exchange polled %d times, want 3", len(polls))
	}
	if polls[0].RawQuery != "" {
		t.Fatalf("the first poll carried a query, want none")
	}
	if want := "sessionToken=" + url.QueryEscape(token); polls[2].RawQuery != want {
		t.Fatalf("the poll after the device link did not carry the session token of that link")
	}
}

func TestLoginNeverPostsPoll(t *testing.T) {
	c, p := newLoginTest(t)
	beginTestLogin(t, c)

	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginOf(c).DeviceLink != "" })

	posts := 0
	for _, rec := range p.Requests() {
		if rec.Path != "/auth/sid/qr-code/poll" {
			continue
		}
		if rec.Method != http.MethodGet {
			posts++
			continue
		}
		if got := rec.Header.Get("Referer"); got != p.TARAURL+"/auth/sid/qr-code/init" {
			t.Fatalf("a poll carried Referer %q, want the QR init page", got)
		}
		if got := rec.Header.Get("X-Requested-With"); got != "XMLHttpRequest" {
			t.Fatalf("a poll was not an XMLHttpRequest")
		}
		if got := rec.Header.Get("Accept"); got != "application/json, text/plain, */*" {
			t.Fatalf("a poll carried Accept %q, want the JSON accept", got)
		}
	}
	if posts != 0 {
		t.Fatalf("%d polls used a method other than GET", posts)
	}
	if polls := pollRecords(p); len(polls) == 0 {
		t.Fatalf("no poll reached TARA")
	}

	inits := 0
	for _, rec := range p.Requests() {
		if rec.Method != http.MethodPost || rec.Path != "/auth/sid/qr-code/init" {
			continue
		}
		inits++
		if got := rec.Header.Get("Content-Type"); got != "application/x-www-form-urlencoded" {
			t.Fatalf("the QR init carried Content-Type %q", got)
		}
		if got := rec.Header.Get("Origin"); got != p.TARAURL {
			t.Fatalf("the QR init carried Origin %q, want %q", got, p.TARAURL)
		}
		if got := rec.Header.Get("Referer"); got != p.TARAURL+"/auth/init" {
			t.Fatalf("the QR init carried Referer %q, want the TARA login page", got)
		}
	}
	if inits != 1 {
		t.Fatalf("the exchange started the QR init %d times, want 1", inits)
	}
}

func TestLoginTimeout(t *testing.T) {
	c, p := newLoginTest(t)
	beginTestLogin(t, c)

	p.Clock.Advance(LoginTimeout + time.Second)
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginOf(c).State == "failed" })

	view := loginOf(c)
	if view.Error != "the login timed out" {
		t.Fatalf("a login past its deadline ended with %q, want %q", view.Error, "the login timed out")
	}
	if got := stateOf(testSvc(t, c)); got != StateNotConnected {
		t.Fatalf("a timed-out login left the service in state %q, want %q", got, StateNotConnected)
	}
}

func TestPollAfterDeadlineTimesOut(t *testing.T) {
	c, p := newLoginTest(t)
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Confirm()

	// The poll TARA would answer with COMPLETED is held at the portal while the
	// attempt's deadline passes: what comes back is a late answer.
	release := p.Hold(http.MethodGet, "/auth/sid/qr-code/poll")
	t.Cleanup(release)
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool {
		return countRequests(p, http.MethodGet, "/auth/sid/qr-code/poll") >= 1
	})
	p.Clock.Advance(LoginTimeout + time.Second)
	release()

	eventually(t, "the late poll answer was processed as if it were in time", func() bool {
		return loginOf(c).State == "failed"
	})
	view := loginOf(c)
	if view.Error != "the login timed out" {
		t.Fatalf("a poll that answered after the deadline did not end the attempt with the timeout message")
	}
	if got := stateOf(testSvc(t, c)); got != StateNotConnected {
		t.Fatalf("a login that timed out while polling left the service in state %q, want %q", got, StateNotConnected)
	}
}

// panicLoginService is the test service whose login start panics.
type panicLoginService struct {
	*testService
}

func (s panicLoginService) LoginStart() string { panic("login start failed") }

func TestLoginStartPanic(t *testing.T) {
	p := fakeportal.New(t)
	c := newTestCore(t, testStore(t), p, panicLoginService{newTestService(p)})
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	beginTestLogin(t, c)

	// A plugin that panics ends an attempt; it does not take the daemon with it.
	eventually(t, "a panicking LoginStart did not end the attempt", func() bool {
		return loginOf(c).State == "failed"
	})
	view := loginOf(c)
	if view.Error != "could not reach the login page" {
		t.Fatalf("a panicking login start did not report the fixed message for an unreachable page")
	}
	if got := stateOf(testSvc(t, c)); got != StateNotConnected {
		t.Fatalf("a panicking login start left the service in state %q, want %q", got, StateNotConnected)
	}

	// The login goroutine took the panic with it: Close returns.
	closed := make(chan struct{})
	go func() {
		c.Close()
		close(closed)
	}()
	waitClosed(t, "Close did not return after a login start panicked", closed)
}

// loginStartService is the test service with a login start the core may not
// request.
type loginStartService struct {
	*testService
	start string
}

func (s loginStartService) LoginStart() string { return s.start }

func TestLoginStartURLChecked(t *testing.T) {
	p := fakeportal.New(t)
	def := loginStartService{testService: newTestService(p), start: "https://evil.test/x"}
	c := newTestCore(t, testStore(t), p, def)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	beginTestLogin(t, c)

	eventually(t, "the login did not refuse its start URL", func() bool {
		return loginOf(c).State == "failed"
	})
	view := loginOf(c)
	if view.Error != "the login chain left the allowed hosts" {
		t.Fatalf("a login start outside the allowed hosts failed with %q", view.Error)
	}
	if requestsToHost(p, "evil.test") {
		t.Fatalf("the core sent a request to the host LoginStart named")
	}
}

func TestLoginRejected(t *testing.T) {
	c, p := newLoginTest(t)
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodGet, "/auth/init")

	// The message TARA reports must never reach the view.
	p.FailLogin("SECRET")
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginOf(c).State == "failed" })

	view := loginOf(c)
	if view.Error != "the login was rejected" {
		t.Fatalf("a rejected login did not end with the fixed rejection message")
	}
	if strings.Contains(view.Error, "SECRET") {
		t.Fatalf("the view carries text from TARA's answer")
	}
	if got := stateOf(testSvc(t, c)); got != StateNotConnected {
		t.Fatalf("a rejected login left the service in state %q, want %q", got, StateNotConnected)
	}
}

func TestSecondBeginCancelsFirst(t *testing.T) {
	c, p := newLoginTest(t)
	first := beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")

	// The first attempt is confirmed, so it would complete if it were still the
	// service's own attempt.
	p.LoginAs(testPrincipalID)
	p.Confirm()

	// Take the first attempt itself and make its cancellation visible: a second
	// BeginLogin must cancel it, not merely stop pointing at it.
	s := testSvc(t, c)
	cancelled := make(chan struct{})
	var once sync.Once
	s.mu.Lock()
	firstAttempt := s.login
	if firstAttempt == nil || firstAttempt.id != first {
		s.mu.Unlock()
		t.Fatalf("the service does not hold the attempt BeginLogin returned")
	}
	cancelFirst := firstAttempt.cancel
	firstAttempt.cancel = func() {
		once.Do(func() { close(cancelled) })
		cancelFirst()
	}
	s.mu.Unlock()

	second := beginTestLogin(t, c)
	if second == first {
		t.Fatalf("BeginLogin returned the same attempt id twice")
	}
	if view := loginOf(c); view.AttemptID != second || view.State != "pending" {
		t.Fatalf("the second attempt shows as attempt %q in state %q, want a pending second attempt",
			view.AttemptID, view.State)
	}
	// The replaced attempt was cancelled by BeginLogin itself, before it
	// returned; leaving it running is not the same as replacing it.
	select {
	case <-cancelled:
	default:
		t.Fatalf("BeginLogin did not cancel the attempt it replaced")
	}
	// And the pointer it kept is as dead as its context: no update of the
	// replaced attempt is published, and Close is not what makes that true.
	if ran := c.loginUpdate(s, firstAttempt, func() {}); ran {
		t.Fatalf("loginUpdate accepted the attempt BeginLogin replaced")
	}

	// The replaced attempt's later answers change nothing: the second attempt is
	// still polling and still pending. Waiting for the second attempt's own
	// device link is what makes this ordering certain: only its own updates are
	// published now.
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool {
		view := loginOf(c)
		return view.AttemptID == second && view.DeviceLink != ""
	})
	view := loginOf(c)
	if view.AttemptID != second {
		t.Fatalf("the view names attempt %q after the replaced attempt polled, want the second", view.AttemptID)
	}
	if view.State != "pending" || view.Error != "" {
		t.Fatalf("the replaced attempt changed the view to state %q with an error", view.State)
	}

	// Both goroutines have an owner: Close returns only once they have ended.
	closed := make(chan struct{})
	go func() {
		c.Close()
		close(closed)
	}()
	waitClosed(t, "Close did not return after a replaced login attempt", closed)
}

func TestCancelLogin(t *testing.T) {
	c, p := newLoginTest(t)
	first := beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodGet, "/auth/init")

	c.CancelLogin(runService)

	if view := loginOf(c); view != (LoginView{}) {
		t.Fatalf("a cancelled login still shows state %q", view.State)
	}
	if got := stateOf(testSvc(t, c)); got != StateNotConnected {
		t.Fatalf("a cancelled login left the service in state %q, want %q", got, StateNotConnected)
	}

	// The cancelled goroutine cannot publish anything later, also not after the
	// clock has passed its deadline.
	p.Clock.Advance(LoginTimeout + time.Second)
	if view := loginOf(c); view != (LoginView{}) {
		t.Fatalf("a cancelled login came back with state %q", view.State)
	}

	// The state is back to what a fresh login needs.
	second := beginTestLogin(t, c)
	if second == first {
		t.Fatalf("the login after a cancelled one reused its attempt id")
	}
	if view := loginOf(c); view.AttemptID != second || view.State != "pending" {
		t.Fatalf("the login after a cancelled one shows as attempt %q in state %q",
			view.AttemptID, view.State)
	}

	closed := make(chan struct{})
	go func() {
		c.Close()
		close(closed)
	}()
	waitClosed(t, "Close did not return after a cancelled login", closed)
}

func TestCancelLoginWhenConnectedDoesNothing(t *testing.T) {
	f := newExecTest(t)

	// An attempt left behind by a login that finished must not be touched: a
	// connected service is not logging in.
	cancelled := false
	s := f.s
	s.mu.Lock()
	s.login = &loginAttempt{
		id:     "left-over",
		gen:    s.gen,
		cancel: func() { cancelled = true },
		view:   LoginView{AttemptID: "left-over", State: "pending"},
	}
	s.mu.Unlock()

	f.c.CancelLogin(runService)

	if cancelled {
		t.Fatalf("CancelLogin cancelled an attempt of a connected service")
	}
	s.mu.Lock()
	login, state := s.login, s.state
	s.mu.Unlock()
	if login == nil {
		t.Fatalf("CancelLogin removed the attempt of a connected service")
	}
	if state != StateConnected {
		t.Fatalf("CancelLogin changed the state of a connected service to %q", state)
	}
	if view := loginOf(f.c); view.AttemptID != "left-over" || view.State != "pending" {
		t.Fatalf("CancelLogin changed the view of a connected service to %q", view.State)
	}
	if _, err := f.st.LoadSession(runService); err != nil {
		t.Fatalf("CancelLogin removed the stored session of a connected service")
	}
}

func TestDisableDuringLogin(t *testing.T) {
	c, p := newLoginTest(t)
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodGet, "/auth/init")

	if err := c.Disable(runService, "admin"); err != nil {
		t.Fatalf("Disable returned an error: %v", err)
	}

	if got := stateOf(testSvc(t, c)); got != StateDisabled {
		t.Fatalf("the service is in state %q after Disable during a login, want %q", got, StateDisabled)
	}
	if view := loginOf(c); view != (LoginView{}) {
		t.Fatalf("a login disabled in flight still shows state %q", view.State)
	}

	p.Clock.Advance(LoginTimeout + time.Second)
	if got := stateOf(testSvc(t, c)); got != StateDisabled {
		t.Fatalf("the login goroutine put a disabled service back to %q", got)
	}

	// The login goroutine ended: Close waits for it.
	closed := make(chan struct{})
	go func() {
		c.Close()
		close(closed)
	}()
	waitClosed(t, "Close did not return after a login was disabled", closed)
}

func TestLoginChainLeavesAllowedHosts(t *testing.T) {
	c, p := newLoginTest(t)
	p.SetLoginDetour("https://evil.test/x")
	beginTestLogin(t, c)

	eventually(t, "the login did not refuse a detour outside its hosts", func() bool {
		return loginOf(c).State == "failed"
	})
	view := loginOf(c)
	if view.Error != "the login chain left the allowed hosts" {
		t.Fatalf("a detour outside the allowed hosts failed with %q", view.Error)
	}
	if requestsToHost(p, "evil.test") {
		t.Fatalf("the core sent a request to the detour's host")
	}
	if got := countRequests(p, http.MethodGet, "/sso/login"); got != 1 {
		t.Fatalf("the login did not start at the service's own login URL")
	}
	if got := stateOf(testSvc(t, c)); got != StateNotConnected {
		t.Fatalf("a login that left its hosts left the service in state %q", got)
	}
}

func TestLoginHopLimit(t *testing.T) {
	c, p := newLoginTest(t)
	// The login start redirects to itself, so the chain never ends.
	p.SetLoginDetour(p.URL + "/sso/login")
	beginTestLogin(t, c)

	eventually(t, "the login did not stop at its hop limit", func() bool {
		return loginOf(c).State == "failed"
	})
	view := loginOf(c)
	if view.Error != "could not reach the login page" {
		t.Fatalf("a chain that never ended failed with %q", view.Error)
	}
	if got := countRequests(p, http.MethodGet, "/sso/login"); got != MaxLoginHops {
		t.Fatalf("the login followed %d redirects, want exactly the limit of %d", got, MaxLoginHops)
	}
}

func TestCloseCancelsLogin(t *testing.T) {
	c, p := newLoginTest(t)
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodGet, "/auth/init")

	closed := make(chan struct{})
	go func() {
		c.Close()
		close(closed)
	}()
	waitClosed(t, "Close did not return while a login was in flight", closed)

	if got := stateOf(testSvc(t, c)); got != StateNotConnected {
		t.Fatalf("a service shut down during a login is in state %q, want %q", got, StateNotConnected)
	}
	s := testSvc(t, c)
	s.mu.Lock()
	login := s.login
	s.mu.Unlock()
	if login != nil {
		t.Fatalf("Close left the login attempt in place")
	}
	if view := loginOf(c); view != (LoginView{}) {
		t.Fatalf("Close left a login view in state %q behind", view.State)
	}
}

func TestStatusReasonOnlyWhenNotConnected(t *testing.T) {
	c, _ := newLoginTest(t)

	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if status.State != StateNotConnected || status.Reason != "never" {
		t.Fatalf("an enabled service reports state %q with reason %q before a login", status.State, status.Reason)
	}

	beginTestLogin(t, c)
	status, err = c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if status.State != StateLoggingIn {
		t.Fatalf("the service is in state %q during a login, want %q", status.State, StateLoggingIn)
	}
	if status.Reason != "" {
		t.Fatalf("a service that is logging in reports a reason, which contracts section 8 gives only to not_connected")
	}

	c.CancelLogin(runService)
	status, err = c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if status.State != StateNotConnected || status.Reason != "never" {
		t.Fatalf("the service reports state %q with reason %q after a cancelled login", status.State, status.Reason)
	}
}

func TestLoginUpgradesHTTPRedirect(t *testing.T) {
	cases := []struct {
		name    string
		landing string
	}{
		{name: "no port", landing: "http://portal.test/toolaud/et/"},
		{name: "explicit port 80", landing: "http://portal.test:80/toolaud/et/"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := fakeportal.New(t)
			p.AddPerson(testPrincipalID, runPrincipalName)
			rec := &hopTransport{base: p.Transport(), landing: tc.landing}
			c := newLoginTestWith(t, p, rec, false)

			completeLogin(t, c, p, testPrincipalID)

			hops := rec.hopsTo("/toolaud/et/")
			if len(hops) != 1 {
				t.Fatalf("the chain's last hop reached the transport %d times, want 1", len(hops))
			}
			if hops[0].method != http.MethodGet {
				t.Fatalf("the chain's last hop was sent with method %q, want %q", hops[0].method, http.MethodGet)
			}
			if hops[0].scheme != "https" {
				t.Fatalf("the chain's last hop was sent with scheme %q, want %q", hops[0].scheme, "https")
			}
			if hops[0].host != "portal.test" {
				t.Fatalf("the chain's last hop has URL host %q, want %q", hops[0].host, "portal.test")
			}
			if hops[0].requestHost != "portal.test" {
				t.Fatalf("the chain's last hop has request Host %q, want %q", hops[0].requestHost, "portal.test")
			}
			for _, hop := range rec.allHops() {
				if hop.scheme != "https" {
					t.Fatalf("the login sent a %s request with scheme %q, want only https", hop.method, hop.scheme)
				}
			}
		})
	}
}

func TestLoginUpgradedHopStillHostChecked(t *testing.T) {
	c, p := newLoginTest(t)
	rec := &hopTransport{base: p.Transport()}
	s := testSvc(t, c)
	a := &loginAttempt{id: "probe", view: LoginView{State: loginStatePending}}
	s.mu.Lock()
	s.state = StateLoggingIn
	s.login = a
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.login = nil
		s.state = StateNotConnected
		s.mu.Unlock()
	}()
	l := &loginRun{
		c:        c,
		s:        s,
		a:        a,
		httpc:    &http.Client{Transport: rec},
		deadline: c.clock.Now().Add(time.Minute),
	}
	req, err := http.NewRequest(http.MethodGet, "http://evil.example/", nil)
	if err != nil {
		t.Fatalf("building the hop request returned an error: %v", err)
	}
	resp, err := l.do(req)
	if resp != nil {
		t.Fatalf("do() returned a response for a hop outside the allowed hosts")
	}
	if !errors.Is(err, errLoginStopped) {
		t.Fatalf("do() returned an error other than stopping the login")
	}
	if got := len(rec.allHops()); got != 0 {
		t.Fatalf("do() sent %d requests for a hop outside the allowed hosts, want 0", got)
	}
	view := loginOf(c)
	if view.State != loginStateFailed {
		t.Fatalf("the refused hop left the attempt in state %q, want %q", view.State, loginStateFailed)
	}
	if view.Error != loginMsgLeftHosts {
		t.Fatalf("the refused hop failed with %q, want %q", view.Error, loginMsgLeftHosts)
	}
	if req.URL.Scheme != "https" {
		t.Fatalf("the hop's scheme is %q, want it upgraded to %q before the host check", req.URL.Scheme, "https")
	}
	if req.URL.Host != "evil.example" {
		t.Fatalf("the refused hop's URL host is %q, want %q", req.URL.Host, "evil.example")
	}
	if req.Host != "evil.example" {
		t.Fatalf("the refused hop's request Host is %q, want %q", req.Host, "evil.example")
	}
}

func TestLoginHTTPUnchangedInInsecureMode(t *testing.T) {
	cases := []struct {
		name     string
		landing  string
		wantHost string
	}{
		{name: "no port", landing: "http://portal.test/toolaud/et/", wantHost: "portal.test"},
		{name: "explicit port 80", landing: "http://portal.test:80/toolaud/et/", wantHost: "portal.test:80"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := fakeportal.New(t)
			p.AddPerson(testPrincipalID, runPrincipalName)
			rec := &hopTransport{base: p.Transport(), landing: tc.landing}
			c := newLoginTestWith(t, p, rec, true)

			completeLogin(t, c, p, testPrincipalID)

			hops := rec.hopsTo("/toolaud/et/")
			if len(hops) != 1 {
				t.Fatalf("the chain's last hop reached the transport %d times, want 1", len(hops))
			}
			if hops[0].scheme != "http" {
				t.Fatalf("in insecure mode the chain's last hop was sent with scheme %q, want %q", hops[0].scheme, "http")
			}
			if hops[0].host != tc.wantHost {
				t.Fatalf("in insecure mode the chain's last hop has URL host %q, want %q", hops[0].host, tc.wantHost)
			}
			if hops[0].requestHost != tc.wantHost {
				t.Fatalf("in insecure mode the chain's last hop has request Host %q, want %q", hops[0].requestHost, tc.wantHost)
			}
		})
	}
}

// TestCancelStaleID covers E19-T1: CancelAttempt cancels only the exact current
// attempt, identified by its id and session generation. A stale id leaves a
// replacement untouched.
func TestCancelStaleID(t *testing.T) {
	c, p := newLoginTest(t)

	first := beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodGet, "/auth/init")

	if c.CancelAttempt(runService, "") {
		t.Fatalf("an empty attempt id cancelled an attempt")
	}
	if c.CancelAttempt("nope", first) {
		t.Fatalf("an unknown service cancelled an attempt")
	}

	second := beginTestLogin(t, c)
	if second == first {
		t.Fatalf("BeginLogin returned the same attempt id twice")
	}
	if c.CancelAttempt(runService, first) {
		t.Fatalf("a stale attempt id cancelled its replacement")
	}
	if view := loginOf(c); view.AttemptID != second || view.State != loginStatePending {
		t.Fatalf("a stale cancellation changed the replacement's view")
	}
	if got := stateOf(testSvc(t, c)); got != StateLoggingIn {
		t.Fatalf("a stale cancellation changed the service state to %q", got)
	}

	p.Clock.AdvanceUntil(t, LoginPoll, func() bool {
		view := loginOf(c)
		return view.AttemptID == second && view.DeviceLink != ""
	})

	if !c.CancelAttempt(runService, second) {
		t.Fatalf("CancelAttempt did not cancel the current attempt")
	}
	if view := loginOf(c); view != (LoginView{}) {
		t.Fatalf("a cancelled attempt left a view in state %q behind", view.State)
	}
	if got := stateOf(testSvc(t, c)); got != StateNotConnected {
		t.Fatalf("a cancelled attempt left the service in state %q", got)
	}

	third := beginTestLogin(t, c)
	if c.CancelAttempt(runService, second) {
		t.Fatalf("the id of a cancelled attempt cancelled a later one")
	}
	if view := loginOf(c); view.AttemptID != third || view.State != loginStatePending {
		t.Fatalf("a stale cancellation changed the later attempt's view")
	}
	if !c.CancelAttempt(runService, third) {
		t.Fatalf("CancelAttempt did not cancel the fresh attempt")
	}

	// An attempt from another service generation is stale even when its id
	// still matches what the service holds.
	fourth := beginTestLogin(t, c)
	s := testSvc(t, c)
	s.mu.Lock()
	s.gen++
	s.mu.Unlock()
	if c.CancelAttempt(runService, fourth) {
		t.Fatalf("an attempt of an earlier generation was cancelled")
	}
	if view := loginOf(c); view.AttemptID != fourth {
		t.Fatalf("a stale-generation cancellation cleared the attempt's view")
	}
}

// TestOmittedMethodStartsSelectedOffer covers E19-T1: when no method is named
// and the only advertised offer is Mobile-ID, the attempt must actually run
// the Mobile-ID exchange rather than defaulting back to QR.
func TestOmittedMethodStartsSelectedOffer(t *testing.T) {
	offers := []authn.Offer{{
		Binding: "govsso", Provider: "snap",
		Method: authn.MethodMobileID, Input: authn.InputPhoneAndCode, Surface: authn.SurfaceCompare,
	}}
	c, p, _ := newSnapshotCore(t, offers)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("Enable returned an error: %v", err)
	}
	id, err := c.BeginLogin(runService, LoginOptions{Phone: midPhone, IDCode: midCode})
	if err != nil {
		t.Fatalf("BeginLogin returned an error: %v", err)
	}
	if id == "" {
		t.Fatalf("BeginLogin returned an empty attempt id")
	}
	eventually(t, "the omitted-method login started no exchange", func() bool {
		return countRequests(p, http.MethodPost, "/auth/mid/init") > 0 ||
			countRequests(p, http.MethodPost, "/auth/sid/qr-code/init") > 0
	})
	if got := countRequests(p, http.MethodPost, "/auth/mid/init"); got != 1 {
		t.Fatalf("the omitted method started the Mobile-ID exchange %d times, want 1", got)
	}
	if got := countRequests(p, http.MethodPost, "/auth/sid/qr-code/init"); got != 0 {
		t.Fatalf("the omitted method started the QR exchange %d times, want 0", got)
	}
	if view := loginOf(c); view.Method != LoginMobileID {
		t.Fatalf("the attempt's view names method %q, want %q", view.Method, LoginMobileID)
	}
}

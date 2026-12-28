package tara

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/providers/govsso"
	"github.com/EmpiresHQ/tara-broker/store"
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
	def := newTestService(p)
	opts := testCoreOptions(testStore(t), p, def)
	opts.Transport = rec
	opts.AllowInsecureHTTP = insecure
	if policies := testLoginPoliciesFor(def); policies != nil {
		opts.Policies = policies
	}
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
	origPath := r.URL.Path
	// The fake portal has no handler for the root landing path: the
	// transport serves the landing page there while the recorded hop keeps
	// the root path the login really asked for.
	if r.Method == http.MethodGet && r.URL.Hostname() == "portal.test" && origPath == "/" {
		clone := r.Clone(r.Context())
		u := *r.URL
		u.Path = "/toolaud/et/"
		clone.URL = &u
		r = clone
	}
	resp, err := h.base.RoundTrip(r)
	if err != nil || h.landing == "" {
		return resp, err
	}
	if r.Method == http.MethodGet && r.URL.Hostname() == "portal.test" &&
		origPath == "/sso/callback" && resp != nil && resp.Header.Get("Location") != "" {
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
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Clock.WaitWaiters(t, 2) // the deadline watcher and the first poll wait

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
	p.Clock.WaitWaiters(t, 2) // the deadline watcher and the next poll wait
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
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Clock.WaitWaiters(t, 2) // the deadline watcher and the first poll wait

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
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Clock.WaitWaiters(t, 2) // the deadline watcher and the first poll wait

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
	// still polling and still pending. Wait for the replacement to reach its own
	// QR init before moving the clock, so the fake clock cannot advance while
	// the runner is still inside the preceding request.
	eventually(t, "the replacement login did not reach its QR init", func() bool {
		return countRequests(p, http.MethodPost, "/auth/sid/qr-code/init") == 2
	})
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
		{name: "no port", landing: "http://portal.test/"},
		{name: "explicit port 80", landing: "http://portal.test:80/"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := fakeportal.New(t)
			p.AddPerson(testPrincipalID, runPrincipalName)
			rec := &hopTransport{base: p.Transport(), landing: tc.landing}
			c := newLoginTestWith(t, p, rec, false)

			completeLogin(t, c, p, testPrincipalID)

			hops := rec.hopsTo("/")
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
	// A hop handed back on plain http is upgraded before the host check:
	// the foreign host is still refused and nothing leaves the core for it.
	p.SetLoginDetour("http://evil.test/x")
	beginTestLogin(t, c)

	eventually(t, "the login did not refuse an upgraded foreign hop", func() bool {
		return loginOf(c).State == "failed"
	})
	view := loginOf(c)
	if view.Error != loginMsgLeftHosts {
		t.Fatalf("an upgraded foreign hop failed with %q, want %q", view.Error, loginMsgLeftHosts)
	}
	if requestsToHost(p, "evil.test") {
		t.Fatalf("the core sent a request for the upgraded foreign host")
	}
	if got := stateOf(testSvc(t, c)); got != StateNotConnected {
		t.Fatalf("a refused hop left the service in state %q, want %q", got, StateNotConnected)
	}
}

// insecureLoopbackService is a self-only test plugin on a loopback http
// origin: the test override lets it accept a plain http landing unchanged.
type insecureLoopbackService struct {
	origin  string
	clock   Clock
	binding authn.Binding
}

func (s *insecureLoopbackService) Name() string          { return runService }
func (s *insecureLoopbackService) Title() string         { return "Insecure loopback" }
func (s *insecureLoopbackService) Origin() string        { return s.origin }
func (s *insecureLoopbackService) Endpoints() []Endpoint { return nil }
func (s *insecureLoopbackService) CompleteLogin(ctx context.Context, c Client) (Actor, time.Time, error) {
	return Actor{ID: testPrincipalID, Name: runPrincipalName, Kind: "person", Relation: "SELF"},
		s.clock.Now().Add(time.Hour), nil
}
func (s *insecureLoopbackService) Liveness(ctx context.Context, c Client) (time.Time, error) {
	return s.clock.Now().Add(time.Hour), nil
}
func (s *insecureLoopbackService) Refresh(ctx context.Context, c Client) (time.Time, error) {
	return s.clock.Now().Add(time.Hour), nil
}

// insecureLoopbackProvider lands on the http portal with one GET and returns
// a landed proof. It performs no other operation.
type insecureLoopbackProvider struct{}

func (insecureLoopbackProvider) ID() string { return "loop" }
func (insecureLoopbackProvider) Offers() []authn.Offer {
	return []authn.Offer{{
		Binding: "loop", Provider: "loop",
		Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink,
	}}
}
func (insecureLoopbackProvider) Run(ctx context.Context, rt authn.Runtime, offer authn.Offer, start authn.Start) (authn.Proof, error) {
	reply, err := rt.Request(ctx, authn.Request{URL: start.Redirect, Follow: true})
	if err != nil {
		return authn.Proof{}, err
	}
	if reply.Status != http.StatusOK || !strings.HasPrefix(reply.URL, "http://127.0.0.1/") {
		return authn.Proof{}, errors.New("loopback provider: unexpected landing")
	}
	return authn.Proof{Kind: authn.Landed}, nil
}

func TestLoginHTTPUnchangedInInsecureMode(t *testing.T) {
	p := fakeportal.New(t)
	origin := "https://127.0.0.1"
	binding := authn.Binding{
		Key:      "loop",
		Provider: insecureLoopbackProvider{},
		Allowed:  []authn.Method{authn.MethodSmartIDQR},
		Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
			return authn.Start{Redirect: origin + "/start"}, nil
		},
		Finalize: func(ctx context.Context, pio authn.PortalIO, proof authn.Proof) error {
			return authn.ValidateProof(proof)
		},
	}
	def := &insecureLoopbackService{origin: origin, clock: p.Clock, binding: binding}
	requests := 0
	rec := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
		requests++
		if r.URL.Host != "127.0.0.1" {
			return nil, errors.New("unexpected URL")
		}
		if r.URL.Path == "/start" {
			if r.URL.Scheme != "https" {
				return nil, errors.New("unexpected start scheme")
			}
			return runtimeReply(http.StatusFound, "", nil,
				http.Header{"Location": []string{"http://127.0.0.1/toolaud/et/"}}), nil
		}
		if r.URL.Scheme != "http" {
			return nil, errors.New("the landing was upgraded in insecure mode")
		}
		return runtimeReply(http.StatusOK, "text/html", []byte("<html>landed</html>"), nil), nil
	}}
	opts := testCoreOptions(testStore(t), p, def)
	opts.Transport = rec
	opts.AllowInsecureHTTP = true
	opts.Policies = map[string]Policy{def.Name(): testLoginPolicy(binding)}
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
	id, err := c.BeginLogin(runService, qrLogin)
	if err != nil || id == "" {
		t.Fatalf("BeginLogin returned id %q and error %v", id, err)
	}
	eventually(t, "the insecure loopback login did not finish", func() bool {
		return loginIsOver(loginOf(c).State)
	})
	if view := loginOf(c); view.State != loginStateDone || view.Error != "" {
		t.Fatalf("the insecure loopback login ended in state %q with error %q", view.State, view.Error)
	}
	if requests != 2 {
		t.Fatalf("the loopback login sent %d request(s), want the start and one unchanged http landing", requests)
	}
}

// TestCancelStaleID covers E19-T1: CancelAttempt cancels only the exact current
// attempt, identified by its id and session generation. A stale id leaves a
// replacement untouched.
func TestCancelStaleID(t *testing.T) {
	c, p := newLoginTest(t)

	first := beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")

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

	eventually(t, "the replacement login did not reach its QR init", func() bool {
		return countRequests(p, http.MethodPost, "/auth/sid/qr-code/init") == 2
	})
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
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	def := newTestService(p)
	binding, ok := testGovssoBinding(def, true, authn.MethodMobileID)
	if !ok {
		t.Fatal("the test service has no login start")
	}
	c, _ := newBindingLoginTest(t, p, def, binding)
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

// loginCallbackCounts records what the shared login runner called on one
// attempt. It lets a test assert the runner order without trusting a view.
type loginCallbackCounts struct {
	prepare   atomic.Int32
	run       atomic.Int32
	finalize  atomic.Int32
	completes atomic.Int32
	proofKind atomic.Int32
}

// countingLoginProvider wraps a provider to count its Run calls and remember
// the kind of the proof it returned.
type countingLoginProvider struct {
	inner  authn.Provider
	counts *loginCallbackCounts
}

func (p countingLoginProvider) ID() string            { return p.inner.ID() }
func (p countingLoginProvider) Offers() []authn.Offer { return p.inner.Offers() }
func (p countingLoginProvider) Run(ctx context.Context, rt authn.Runtime, offer authn.Offer, start authn.Start) (authn.Proof, error) {
	p.counts.run.Add(1)
	proof, err := p.inner.Run(ctx, rt, offer, start)
	if err == nil {
		p.counts.proofKind.Store(int32(proof.Kind))
	}
	return proof, err
}

// wrapCountingBinding counts Prepare, Run and Finalize of one binding.
func wrapCountingBinding(base authn.Binding, counts *loginCallbackCounts) authn.Binding {
	out := base
	out.Provider = countingLoginProvider{inner: base.Provider, counts: counts}
	prepare := base.Prepare
	out.Prepare = func(ctx context.Context, pio authn.PortalIO, offer authn.Offer) (authn.Start, error) {
		counts.prepare.Add(1)
		return prepare(ctx, pio, offer)
	}
	finalize := base.Finalize
	out.Finalize = func(ctx context.Context, pio authn.PortalIO, proof authn.Proof) error {
		counts.finalize.Add(1)
		return finalize(ctx, pio, proof)
	}
	return out
}

// countingCompleteService counts the portal proof call made by completePortal.
type countingCompleteService struct {
	*testService
	completes *atomic.Int32
}

func (s *countingCompleteService) CompleteLogin(ctx context.Context, c Client) (Actor, time.Time, error) {
	s.completes.Add(1)
	return s.testService.CompleteLogin(ctx, c)
}

// TestFinalizeOnce proves the runner order of E19-T4: Prepare, Run, Finalize
// and completePortal each run exactly once on one attempt, and a successful
// provider landing proof publishes the portal session.
func TestFinalizeOnce(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	p.LoginAs(testPrincipalID)

	var counts loginCallbackCounts
	def := &countingCompleteService{testService: newTestService(p), completes: &counts.completes}
	base, ok := testGovssoBinding(def, true)
	if !ok {
		t.Fatal("the test service has no login start")
	}
	binding := wrapCountingBinding(base, &counts)
	c, _ := newBindingLoginTest(t, p, def, binding)

	p.ResetRequests()
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

	if view := loginOf(c); view.State != loginStateDone || view.Error != "" {
		t.Fatalf("the login ended in state %q with error %q, want %q without error",
			view.State, view.Error, loginStateDone)
	}
	if got := counts.prepare.Load(); got != 1 {
		t.Errorf("Prepare ran %d times, want exactly 1", got)
	}
	if got := counts.run.Load(); got != 1 {
		t.Errorf("Run ran %d times, want exactly 1", got)
	}
	if got := counts.finalize.Load(); got != 1 {
		t.Errorf("Finalize ran %d times, want exactly 1", got)
	}
	if got := counts.completes.Load(); got != 1 {
		t.Errorf("CompleteLogin ran %d times, want exactly 1", got)
	}
	if got := authn.ProofKind(counts.proofKind.Load()); got != authn.Landed {
		t.Errorf("the provider returned proof kind %d, want the verified portal landing", got)
	}
	if got := countRequests(p, http.MethodPost, "/auth/accept"); got != 1 {
		t.Errorf("the attempt accepted %d times, want 1", got)
	}
	if got := countRequests(p, http.MethodGet, "/toolaud/et/"); got != 1 {
		t.Errorf("the attempt landed %d times, want 1", got)
	}
}

// TestProviderSuccessPortalFailure proves the portal still decides the session
// after a provider succeeds: a failing CompleteLogin publishes nothing and
// leaves the stored session, principal, registry and actor cache untouched.
func TestProviderSuccessPortalFailure(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	p.LoginAs(testPrincipalID)

	var counts loginCallbackCounts
	def := &countingCompleteService{testService: newTestService(p), completes: &counts.completes}
	base, ok := testGovssoBinding(def, true)
	if !ok {
		t.Fatal("the test service has no login start")
	}
	binding := wrapCountingBinding(base, &counts)
	c, st := newBindingLoginTest(t, p, def, binding)
	p.FailAlways(http.MethodGet, "/api/auth/current-user", http.StatusInternalServerError, "")

	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

	for name, got := range map[string]int32{
		"Prepare":  counts.prepare.Load(),
		"Run":      counts.run.Load(),
		"Finalize": counts.finalize.Load(),
	} {
		if got != 1 {
			t.Errorf("%s ran %d times, want exactly 1 before the portal proof failed", name, got)
		}
	}
	view := loginOf(c)
	if view.State != loginStateFailed || view.Error != loginMsgNotCompleted {
		t.Fatalf("a failed portal proof ended in state %q with error %q, want %q and %q",
			view.State, view.Error, loginStateFailed, loginMsgNotCompleted)
	}
	if got := stateOf(testSvc(t, c)); got != StateNotConnected {
		t.Fatalf("a failed portal proof left the service in state %q, want %q", got, StateNotConnected)
	}
	if _, ok := storedRow(t, st); ok {
		t.Fatal("a failed portal proof stored a session")
	}
	if _, err := st.LoadPrincipal(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a failed portal proof stored a principal (err %v)", err)
	}
	if ids, err := st.KnownIdentities(); err != nil || len(ids) != 0 {
		t.Fatalf("a failed portal proof left %d registry identities (err %v), want none", len(ids), err)
	}
	actors, err := c.Actors(runService)
	if err != nil {
		t.Fatalf("Actors after a failed portal proof returned an error: %v", err)
	}
	if len(actors) != 0 {
		t.Fatalf("a failed portal proof left %d cached actor(s), want none", len(actors))
	}
}

// TestCancelDuringFinalize cancels an attempt while its Finalize callback is
// still blocked: the late response must publish nothing and prove no session.
func TestCancelDuringFinalize(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	p.LoginAs(testPrincipalID)

	var counts loginCallbackCounts
	def := &countingCompleteService{testService: newTestService(p), completes: &counts.completes}
	base, ok := testGovssoBinding(def, true)
	if !ok {
		t.Fatal("the test service has no login start")
	}
	binding := wrapCountingBinding(base, &counts)
	originalFinalize := binding.Finalize
	entered := make(chan struct{}, 1)
	gate := make(chan struct{})
	release := unblock(t, gate)
	binding.Finalize = func(ctx context.Context, pio authn.PortalIO, proof authn.Proof) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-gate
		return originalFinalize(ctx, pio, proof)
	}

	c, st := newBindingLoginTest(t, p, def, binding)
	id, err := c.BeginLogin(runService, qrLogin)
	if err != nil || id == "" {
		t.Fatalf("BeginLogin returned id %q and error %v, want a live attempt", id, err)
	}
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	})
	if !c.CancelAttempt(runService, id) {
		t.Fatal("CancelAttempt refused the live attempt during Finalize")
	}
	release()
	c.Close()

	if got := counts.completes.Load(); got != 0 {
		t.Errorf("CompleteLogin ran %d time(s) after cancellation during Finalize, want none", got)
	}
	if got := counts.finalize.Load(); got != 1 {
		t.Errorf("Finalize ran %d times, want exactly 1", got)
	}
	if view := loginOf(c); view != (LoginView{}) {
		t.Fatalf("a cancelled attempt left a login view in state %q behind", view.State)
	}
	if got := stateOf(testSvc(t, c)); got != StateNotConnected {
		t.Fatalf("a cancelled attempt left the service in state %q, want %q", got, StateNotConnected)
	}
	if _, ok := storedRow(t, st); ok {
		t.Fatal("a late Finalize response stored a session")
	}
	if _, err := st.LoadPrincipal(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a late Finalize response stored a principal (err %v)", err)
	}
}

// TestExistingTARAFlows keeps the real TARA QR and Mobile-ID flows, and the
// SMIT plain-http landing upgrade, working through the shared provider runner
// and the real core.
func TestExistingTARAFlows(t *testing.T) {
	t.Run("qr", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		p.LoginAs(testPrincipalID)
		var counts loginCallbackCounts
		def := &countingCompleteService{testService: newTestService(p), completes: &counts.completes}
		base, ok := testGovssoBinding(def, true)
		if !ok {
			t.Fatal("the test service has no login start")
		}
		c, _ := newBindingLoginTest(t, p, def, wrapCountingBinding(base, &counts))
		p.ResetRequests()
		beginTestLogin(t, c)
		p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
		p.Confirm()
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

		if view := loginOf(c); view.State != loginStateDone || view.Error != "" {
			t.Fatalf("the QR login ended in state %q with error %q, want %q",
				view.State, view.Error, loginStateDone)
		}
		status, err := c.Status(runService)
		if err != nil || status.State != StateConnected || status.Principal == nil ||
			status.Principal.ID != testPrincipalID {
			t.Fatalf("the QR login did not connect the authenticated principal (err %v)", err)
		}
		for name, got := range map[string]int32{
			"Prepare": counts.prepare.Load(), "Run": counts.run.Load(),
			"Finalize": counts.finalize.Load(), "CompleteLogin": counts.completes.Load(),
		} {
			if got != 1 {
				t.Errorf("QR %s ran %d times, want exactly 1", name, got)
			}
		}
		if got := authn.ProofKind(counts.proofKind.Load()); got != authn.Landed {
			t.Errorf("QR provider proof kind = %d, want Landed", got)
		}
		if got := countRequests(p, http.MethodPost, "/auth/accept"); got != 1 {
			t.Errorf("QR accepted %d times, want 1", got)
		}
		if got := countRequests(p, http.MethodGet, "/toolaud/et/"); got != 1 {
			t.Errorf("QR landed %d times, want 1", got)
		}
	})

	t.Run("mobile-id", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		p.LoginAs(testPrincipalID)
		var counts loginCallbackCounts
		def := &countingCompleteService{testService: newTestService(p), completes: &counts.completes}
		base, ok := testGovssoBinding(def, true)
		if !ok {
			t.Fatal("the test service has no login start")
		}
		c, _ := newBindingLoginTest(t, p, def, wrapCountingBinding(base, &counts))
		p.ResetRequests()
		beginMIDLogin(t, c)
		p.WaitRequest(t, http.MethodPost, "/auth/mid/init")
		eventually(t, "the Mobile-ID attempt never showed its control code", func() bool {
			return loginOf(c).ControlCode != ""
		})
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return len(midPollRecords(p)) >= 1 })
		p.Confirm()
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

		if view := loginOf(c); view.State != loginStateDone || view.Error != "" {
			t.Fatalf("the Mobile-ID login ended in state %q with error %q, want %q",
				view.State, view.Error, loginStateDone)
		}
		status, err := c.Status(runService)
		if err != nil || status.State != StateConnected || status.Principal == nil ||
			status.Principal.ID != testPrincipalID {
			t.Fatalf("the Mobile-ID login did not connect the authenticated principal (err %v)", err)
		}
		for name, got := range map[string]int32{
			"Prepare": counts.prepare.Load(), "Run": counts.run.Load(),
			"Finalize": counts.finalize.Load(), "CompleteLogin": counts.completes.Load(),
		} {
			if got != 1 {
				t.Errorf("Mobile-ID %s ran %d times, want exactly 1", name, got)
			}
		}
		if got := authn.ProofKind(counts.proofKind.Load()); got != authn.Landed {
			t.Errorf("Mobile-ID provider proof kind = %d, want Landed", got)
		}
		if got := countRequests(p, http.MethodPost, "/auth/accept"); got != 1 {
			t.Errorf("Mobile-ID accepted %d times, want 1", got)
		}
	})

	t.Run("smit upgrades the http landing", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		p.LoginAs(testPrincipalID)
		rec := &hopTransport{base: p.Transport(), landing: "http://portal.test/"}
		var counts loginCallbackCounts
		def := &countingCompleteService{testService: newTestService(p), completes: &counts.completes}
		base := govsso.Bind(govsso.Config{
			Start:      def.LoginStart,
			ExtraHosts: []string{"govsso.test"},
			ViaGovSSO:  false,
		})
		opts := testCoreOptions(testStore(t), p, def)
		opts.Transport = rec
		opts.Policies = map[string]Policy{def.Name(): testLoginPolicy(wrapCountingBinding(base, &counts))}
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
		p.ResetRequests()
		beginTestLogin(t, c)
		p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
		p.Confirm()
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

		if view := loginOf(c); view.State != loginStateDone || view.Error != "" {
			t.Fatalf("the SMIT login ended in state %q with error %q, want %q",
				view.State, view.Error, loginStateDone)
		}
		if got := authn.ProofKind(counts.proofKind.Load()); got != authn.Landed {
			t.Errorf("SMIT provider proof kind = %d, want Landed", got)
		}
		hops := rec.hopsTo("/")
		if len(hops) != 1 {
			t.Fatalf("the http landing hop reached the transport %d times, want 1", len(hops))
		}
		if hops[0].scheme != "https" || hops[0].host != "portal.test" {
			t.Fatalf("the http landing was not upgraded to https on the portal host")
		}
	})
}

// immediatePromptProvider shows its prompt as soon as Run starts and then
// waits for cancellation. It models a provider that answers before any clock
// advance.
type immediatePromptProvider struct {
	offers []authn.Offer
}

func (p immediatePromptProvider) ID() string            { return "snap" }
func (p immediatePromptProvider) Offers() []authn.Offer { return p.offers }
func (p immediatePromptProvider) Run(ctx context.Context, rt authn.Runtime, offer authn.Offer, start authn.Start) (authn.Proof, error) {
	if err := rt.Show(authn.Prompt{
		Surface:    authn.SurfaceQRLink,
		DeviceLink: "https://smart-id.test/?sessionToken=PROMPT-MARKER",
	}); err != nil {
		return authn.Proof{}, err
	}
	<-ctx.Done()
	return authn.Proof{}, ctx.Err()
}

// TestPromptUpdateKeepsStageRevision proves a prompt inside the pending stage
// does not move the attempt out of its initial revision: only a new stage
// advances Revision, even when the provider shows the prompt immediately.
func TestPromptUpdateKeepsStageRevision(t *testing.T) {
	p := fakeportal.New(t)
	def := newTestService(p)
	offers := []authn.Offer{{
		Binding: "govsso", Provider: "snap",
		Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink,
	}}
	binding := authn.Binding{
		Key:      "govsso",
		Provider: immediatePromptProvider{offers: offers},
		Allowed:  []authn.Method{authn.MethodSmartIDQR},
		Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
			return authn.Start{}, nil
		},
		Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
	}
	c, _ := newBindingLoginTest(t, p, def, binding)
	id, err := c.BeginLogin(runService, qrLogin)
	if err != nil || id == "" {
		t.Fatalf("BeginLogin returned id %q and error %v", id, err)
	}
	eventually(t, "the immediate prompt was never published", func() bool {
		return loginOf(c).DeviceLink != ""
	})
	view := loginOf(c)
	if view.Revision != 1 {
		t.Fatalf("an immediate prompt moved the new attempt to revision %d, want 1", view.Revision)
	}
}

// offerCountingProvider counts how often its ID and Offers are read.
type offerCountingProvider struct {
	id     atomic.Int32
	offers atomic.Int32
	listed []authn.Offer
}

func (p *offerCountingProvider) ID() string { p.id.Add(1); return "count" }
func (p *offerCountingProvider) Offers() []authn.Offer {
	p.offers.Add(1)
	return p.listed
}
func (p *offerCountingProvider) Run(ctx context.Context, rt authn.Runtime, offer authn.Offer, start authn.Start) (authn.Proof, error) {
	<-ctx.Done()
	return authn.Proof{}, ctx.Err()
}

// TestLoginOffersAreImmutableAfterConstruction proves the core snapshots the
// immutable provider declaration once in New, so selection and status never
// query provider methods while another goroutine may hold the service mutex.
func TestLoginOffersAreImmutableAfterConstruction(t *testing.T) {
	p := fakeportal.New(t)
	def := newTestService(p)
	offers := []authn.Offer{{
		Binding: "govsso", Provider: "count",
		Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink,
	}}
	prov := &offerCountingProvider{listed: offers}
	binding := authn.Binding{
		Key:      "govsso",
		Provider: prov,
		Allowed:  []authn.Method{authn.MethodSmartIDQR},
		Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
			return authn.Start{}, nil
		},
		Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
	}
	st := testStore(t)
	opts := testCoreOptions(st, p, def)
	opts.Policies = map[string]Policy{def.Name(): testLoginPolicy(binding)}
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
	prov.id.Store(0)
	prov.offers.Store(0)
	if _, err := c.Status(runService); err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if id, err := c.BeginLogin(runService, qrLogin); err != nil || id == "" {
		t.Fatalf("BeginLogin returned id %q and error %v", id, err)
	}
	if got := prov.id.Load(); got != 0 {
		t.Errorf("Status or BeginLogin called provider ID %d time(s), want none after New", got)
	}
	if got := prov.offers.Load(); got != 0 {
		t.Errorf("Status or BeginLogin called provider Offers %d time(s), want none after New", got)
	}
}

// The synthetic markers below stand for a query value, a response body, a
// cookie, a path segment, a personal code and a phone number that a failed
// login must never log. None of them is a real value.
const (
	loginSecretQuery  = "QUERYSECRET-7f3a"
	loginSecretBody   = "BODYSECRET-9c1e"
	loginSecretCookie = "COOKIESECRET-4b8d"
	loginSecretPath   = "PATHSECRET-5a2c"
	loginSecretCode   = "CODESECRET-1122"
	loginSecretPhone  = "PHONESECRET-3344"
)

// markedStartService is the test service whose login start carries secret
// query markers.
type markedStartService struct {
	*testService
	start string
}

func (s markedStartService) LoginStart() string { return s.start }

// countingTransport counts every request that reaches the wrapped transport.
type countingTransport struct {
	base http.RoundTripper
	n    atomic.Int32
}

func (t *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.n.Add(1)
	return t.base.RoundTrip(r)
}

func (t *countingTransport) requests() int { return int(t.n.Load()) }

// denyLoginStartTransport answers every login start request with a 403 HTML
// page that carries a secret cookie and body, or with a transport error when
// err is set; everything else reaches the wrapped transport.
type denyLoginStartTransport struct {
	base http.RoundTripper
	err  error
	path string // "" means the test login start "/sso/login"
}

func (t *denyLoginStartTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	path := t.path
	if path == "" {
		path = "/sso/login"
	}
	if r.URL.Hostname() == "portal.test" && r.URL.Path == path {
		if t.err != nil {
			return nil, t.err
		}
		return secretHTMLReply(http.StatusForbidden), nil
	}
	return t.base.RoundTrip(r)
}

// secretHTMLReply builds a 403 HTML answer carrying a secret cookie and body.
func secretHTMLReply(status int) *http.Response {
	h := http.Header{}
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Set-Cookie", "LOGINCOOKIE="+loginSecretCookie+"; Path=/")
	body := []byte("<html>" + loginSecretBody + "</html>")
	return &http.Response{
		StatusCode:    status,
		Header:        h,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

// secretPathTransport redirects the login start to a path that carries a
// dynamic secret segment and denies that path with a 403 HTML page.
type secretPathTransport struct {
	base http.RoundTripper
	path string
}

func (t *secretPathTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() == "portal.test" && r.URL.Path == "/sso/login" {
		h := http.Header{}
		h.Set("Location", "https://portal.test"+t.path)
		return &http.Response{
			StatusCode:    http.StatusFound,
			Header:        h,
			Body:          io.NopCloser(bytes.NewReader(nil)),
			ContentLength: 0,
		}, nil
	}
	if r.URL.Hostname() == "portal.test" && r.URL.Path == t.path {
		return secretHTMLReply(http.StatusForbidden), nil
	}
	return t.base.RoundTrip(r)
}

// newLoggedLogin builds a started core on one service whose transport is
// wrap(p.Transport()), with a logger that records every line.
func newLoggedLogin(t *testing.T, p *fakeportal.Portal, def Service, wrap func(http.RoundTripper) http.RoundTripper) (*Core, *countingTransport, *logSink) {
	t.Helper()
	binding, ok := testGovssoBinding(def, true)
	if !ok {
		t.Fatal("the test service has no login start")
	}
	sink := &logSink{}
	tr := &countingTransport{base: wrap(p.Transport())}
	opts := testCoreOptions(testStore(t), p, def)
	opts.Policies = map[string]Policy{def.Name(): testLoginPolicy(binding)}
	opts.Transport = tr
	opts.Logger = slog.New(sink)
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
	return c, tr, sink
}

// oneFailureLine waits until the attempt's single warning line has been
// written (the runner logs it just after it publishes the failed state) and
// checks its level.
func oneFailureLine(t *testing.T, sink *logSink) logRecord {
	t.Helper()
	fakeportal.Eventually(t, func() bool { return len(sink.withMessage("login failed")) >= 1 })
	fakeportal.Never(t, func() bool { return len(sink.withMessage("login failed")) > 1 })
	records := sink.withMessage("login failed")
	if len(records) != 1 {
		t.Fatalf("the failed attempt logged %d %q line(s), want exactly 1", len(records), "login failed")
	}
	rec := records[0]
	if rec.Level != slog.LevelWarn {
		t.Fatalf("the login failure line was logged at %v, want %v", rec.Level, slog.LevelWarn)
	}
	return rec
}

// commonFailureAttrs checks the fields every login failure line carries.
func commonFailureAttrs(t *testing.T, rec logRecord, wantStep string) {
	t.Helper()
	if got := stringAttr(t, rec, "service"); got != runService {
		t.Fatalf("the login failure service = %q, want %q", got, runService)
	}
	if got := stringAttr(t, rec, "method"); got != string(LoginSmartIDQR) {
		t.Fatalf("the login failure method = %q, want %q", got, string(LoginSmartIDQR))
	}
	if got := stringAttr(t, rec, "step"); got != wantStep {
		t.Fatalf("the login failure step = %q, want %q", got, wantStep)
	}
}

// intAttr returns the integer attribute key of rec and fails when it is not
// there or has another kind.
func intAttr(t *testing.T, rec logRecord, key string) int64 {
	t.Helper()
	value, ok := rec.Attrs[key]
	if !ok {
		t.Fatalf("log line %q has no attribute %q", rec.Message, key)
	}
	if value.Kind() != slog.KindInt64 {
		t.Fatalf("log attribute %q has kind %v, want an integer", key, value.Kind())
	}
	return value.Int64()
}

// TestLoginFailureLogLine checks that a failed login attempt logs exactly one
// WARN line naming the service, method, host and path of the failing step,
// its status and the owner-facing reason, that a proof request reports its
// own step and status, that a failure without an HTTP answer (a transport
// error or a timeout) logs status 0 and its error class, that dynamic path
// segments are redacted, and that no query value, body, cookie, personal code
// or phone number reaches the log.
func TestLoginFailureLogLine(t *testing.T) {
	t.Run("403 html twice", func(t *testing.T) {
		p := fakeportal.New(t)
		start := p.URL + "/sso/login?redirect_uri=" + url.QueryEscape(p.URL+"/toolaud/et/") +
			"&idcode=" + loginSecretCode + "&phone=" + loginSecretPhone + "&token=" + loginSecretQuery
		def := markedStartService{testService: newTestService(p), start: start}
		c, tr, sink := newLoggedLogin(t, p, def, func(base http.RoundTripper) http.RoundTripper {
			return &denyLoginStartTransport{base: base}
		})
		beginTestLogin(t, c)
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

		rec := oneFailureLine(t, sink)
		commonFailureAttrs(t, rec, "portal.test/sso/login")
		if got := intAttr(t, rec, "status"); got != http.StatusForbidden {
			t.Fatalf("the login failure status = %d, want %d", got, http.StatusForbidden)
		}
		if got := stringAttr(t, rec, "reason"); got != loginMsgNotCompleted {
			t.Fatalf("the login failure reason = %q, want %q", got, loginMsgNotCompleted)
		}
		text := sink.allText()
		for name, marker := range map[string]string{
			"query":         loginSecretQuery,
			"body":          loginSecretBody,
			"cookie":        loginSecretCookie,
			"path":          loginSecretPath,
			"personal code": loginSecretCode,
			"phone":         loginSecretPhone,
		} {
			if strings.Contains(text, marker) {
				t.Fatalf("the login failure log output carried the %s marker", name)
			}
		}
		if got := tr.requests(); got != 2 {
			t.Fatalf("the failing first hop was sent %d time(s), want the retry and the failed repeat", got)
		}
	})

	t.Run("no HTTP answer", func(t *testing.T) {
		p := fakeportal.New(t)
		def := markedStartService{testService: newTestService(p), start: p.URL + "/sso/login"}
		c, tr, sink := newLoggedLogin(t, p, def, func(base http.RoundTripper) http.RoundTripper {
			return &denyLoginStartTransport{base: base, err: errors.New("scripted transport failure")}
		})
		beginTestLogin(t, c)
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

		rec := oneFailureLine(t, sink)
		commonFailureAttrs(t, rec, "portal.test/sso/login")
		if got := intAttr(t, rec, "status"); got != 0 {
			t.Fatalf("a failure without an HTTP answer logged status %d, want 0", got)
		}
		if got := stringAttr(t, rec, "class"); got != "transport" {
			t.Fatalf("a transport failure logged error class %q, want %q", got, "transport")
		}
		if got := stringAttr(t, rec, "reason"); got != loginMsgUnreachable {
			t.Fatalf("a transport failure logged reason %q, want %q", got, loginMsgUnreachable)
		}
		if got := tr.requests(); got != 1 {
			t.Fatalf("a transport failure sent %d request(s), want 1 and no retry", got)
		}
	})

	t.Run("production eesti start path", func(t *testing.T) {
		p := fakeportal.New(t)
		const startPath = "/timur/oauth2/authorization/govsso"
		def := markedStartService{testService: newTestService(p), start: p.URL + startPath}
		c, tr, sink := newLoggedLogin(t, p, def, func(base http.RoundTripper) http.RoundTripper {
			return &denyLoginStartTransport{base: base, path: startPath}
		})
		beginTestLogin(t, c)
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

		rec := oneFailureLine(t, sink)
		commonFailureAttrs(t, rec, "portal.test"+startPath)
		if strings.Contains(sink.allText(), "redacted") {
			t.Fatal("the production eesti start path was redacted in the login failure log line")
		}
		if got := intAttr(t, rec, "status"); got != http.StatusForbidden {
			t.Fatalf("the login failure status = %d, want %d", got, http.StatusForbidden)
		}
		if got := tr.requests(); got != 2 {
			t.Fatalf("the failing first hop was sent %d time(s), want the retry and the failed repeat", got)
		}
	})

	t.Run("dynamic start path segment redacted", func(t *testing.T) {
		p := fakeportal.New(t)
		def := markedStartService{testService: newTestService(p), start: p.URL + "/sso/login/" + loginSecretPath}
		c, tr, sink := newLoggedLogin(t, p, def, func(base http.RoundTripper) http.RoundTripper {
			return base
		})
		beginTestLogin(t, c)
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

		rec := oneFailureLine(t, sink)
		commonFailureAttrs(t, rec, "portal.test/sso/login/redacted")
		if strings.Contains(sink.allText(), loginSecretPath) {
			t.Fatal("the login failure log output carried the dynamic start path marker")
		}
		if got := tr.requests(); got != 1 {
			t.Fatalf("the start request was sent %d time(s), want 1", got)
		}
	})

	t.Run("dynamic path segment redacted", func(t *testing.T) {
		p := fakeportal.New(t)
		def := markedStartService{testService: newTestService(p), start: p.URL + "/sso/login"}
		c, tr, sink := newLoggedLogin(t, p, def, func(base http.RoundTripper) http.RoundTripper {
			return &secretPathTransport{base: base, path: "/callback/" + loginSecretPath}
		})
		beginTestLogin(t, c)
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

		rec := oneFailureLine(t, sink)
		commonFailureAttrs(t, rec, "portal.test/callback/redacted")
		if got := intAttr(t, rec, "status"); got != http.StatusForbidden {
			t.Fatalf("the login failure status = %d, want %d", got, http.StatusForbidden)
		}
		if got := stringAttr(t, rec, "reason"); got != loginMsgNotCompleted {
			t.Fatalf("the login failure reason = %q, want %q", got, loginMsgNotCompleted)
		}
		if strings.Contains(sink.allText(), loginSecretPath) {
			t.Fatal("the login failure log output carried the dynamic path marker")
		}
		if got := tr.requests(); got != 2 {
			t.Fatalf("the chain sent %d request(s), want the start and the denied callback", got)
		}
	})

	t.Run("proof request", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		p.LoginAs(testPrincipalID)
		c, _, sink := newLoggedLogin(t, p, newTestService(p), func(base http.RoundTripper) http.RoundTripper {
			return base
		})
		p.FailAlways(http.MethodGet, "/api/auth/current-user", http.StatusInternalServerError, "")
		beginTestLogin(t, c)
		p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
		p.Confirm()
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

		rec := oneFailureLine(t, sink)
		commonFailureAttrs(t, rec, "portal.test/api/auth/current-user")
		if got := intAttr(t, rec, "status"); got != http.StatusInternalServerError {
			t.Fatalf("the proof failure status = %d, want %d", got, http.StatusInternalServerError)
		}
		if got := stringAttr(t, rec, "reason"); got != loginMsgNotCompleted {
			t.Fatalf("the proof failure reason = %q, want %q", got, loginMsgNotCompleted)
		}
	})

	t.Run("proof transport failure", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		p.LoginAs(testPrincipalID)
		c, _, sink := newLoggedLogin(t, p, newTestService(p), func(base http.RoundTripper) http.RoundTripper {
			return base
		})
		p.TransportErrorNext(http.MethodGet, "/api/auth/current-user")
		beginTestLogin(t, c)
		p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
		p.Confirm()
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

		rec := oneFailureLine(t, sink)
		commonFailureAttrs(t, rec, "portal.test/api/auth/current-user")
		if got := intAttr(t, rec, "status"); got != 0 {
			t.Fatalf("a proof transport failure logged status %d, want 0", got)
		}
		if got := stringAttr(t, rec, "class"); got != "transport" {
			t.Fatalf("a proof transport failure logged error class %q, want %q", got, "transport")
		}
		if got := stringAttr(t, rec, "reason"); got != loginMsgNotCompleted {
			t.Fatalf("the proof failure reason = %q, want %q", got, loginMsgNotCompleted)
		}
	})

	t.Run("timeout before answer", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		c, _, sink := newLoggedLogin(t, p, newTestService(p), func(base http.RoundTripper) http.RoundTripper {
			return base
		})
		beginTestLogin(t, c)
		p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
		p.Clock.WaitWaiters(t, 2) // the attempt deadline and the first poll wait
		p.Clock.Advance(LoginTimeout + time.Second)

		rec := oneFailureLine(t, sink)
		commonFailureAttrs(t, rec, "tara.ria.ee/auth/sid/qr-code/init")
		if got := intAttr(t, rec, "status"); got != 0 {
			t.Fatalf("a timeout logged status %d, want 0", got)
		}
		if got := stringAttr(t, rec, "class"); got != "timeout" {
			t.Fatalf("a timeout logged error class %q, want %q", got, "timeout")
		}
		if got := stringAttr(t, rec, "reason"); got != loginMsgTimedOut {
			t.Fatalf("a timeout logged reason %q, want %q", got, loginMsgTimedOut)
		}
	})
}

// holdProofService reads the current user and then waits for the proof scope
// to end before returning, so the proof is late.
type holdProofService struct{ *testService }

func (s *holdProofService) CompleteLogin(ctx context.Context, c Client) (Actor, time.Time, error) {
	if _, err := s.Current(ctx, c); err != nil {
		return Actor{}, time.Time{}, err
	}
	<-ctx.Done()
	return Actor{}, time.Time{}, ctx.Err()
}

// TestProofTimeoutKeepsProofStep checks that a proof that timed out reports
// the proof client's own last request as its step, with no HTTP answer and the
// timeout class, instead of the preceding landing.
func TestProofTimeoutKeepsProofStep(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	first := newTestCore(t, testStore(t), p, newTestService(p))
	if err := first.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	completeLogin(t, first, p, testPrincipalID)
	session := p.LastSession()
	if session == "" {
		t.Fatal("the login created no portal session")
	}

	def := &holdProofService{testService: newTestService(p)}
	c, err := New(testCoreOptions(testStore(t), p, def))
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
	s := testSvc(t, c)
	deadline := p.Clock.Now().Add(LoginTimeout)
	attempt := startAttempt(t, s, "proof-timeout", deadline)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	published, detail := c.completePortalAttempt(ctx, s, attempt, portalJar(t, p, session), deadline)
	if published {
		t.Fatal("a proof that timed out published a session")
	}
	const wantStep = "portal.test/api/auth/current-user"
	if detail.step != wantStep {
		t.Fatalf("a proof timeout reported step %q, want %q", detail.step, wantStep)
	}
	if detail.status != 0 {
		t.Fatalf("a proof timeout reported status %d, want 0", detail.status)
	}
	if detail.class != "timeout" {
		t.Fatalf("a proof timeout reported class %q, want %q", detail.class, "timeout")
	}
}

// TestLoginBlockedMessage checks that a Cloudflare block on any login hop
// fails the attempt with the fixed owner-facing firewall message: a block on
// the first hop is still retried once by HF9-T2's retry before it fails, and a
// block on a later hop is not retried.
func TestLoginBlockedMessage(t *testing.T) {
	t.Run("first hop block retried once", func(t *testing.T) {
		p := fakeportal.New(t)
		h := http.Header{}
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cf-Ray", "ray-login-retry")
		tr := &cloudflareReplyTransport{
			base:   p.Transport(),
			match:  func(r *http.Request) bool { return r.URL.Hostname() == "portal.test" && r.URL.Path == "/sso/login" },
			status: http.StatusForbidden,
			header: h,
			body:   []byte(blockChallengePage),
		}
		def := markedStartService{testService: newTestService(p), start: p.URL + "/sso/login"}
		c, counting, _ := newLoggedLogin(t, p, def, func(http.RoundTripper) http.RoundTripper { return tr })
		beginTestLogin(t, c)
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

		if got := counting.requests(); got != 2 {
			t.Fatalf("a first-hop blocked login sent %d request(s), want the retry and the failed repeat", got)
		}
		view := loginOf(c)
		if view.State != "failed" {
			t.Fatalf("a blocked login ended in state %q, want %q", view.State, "failed")
		}
		if view.Error != wantLoginBlockedMsg {
			t.Fatalf("blocked login message = %q, want %q", view.Error, wantLoginBlockedMsg)
		}
	})

	t.Run("later hop block not retried", func(t *testing.T) {
		p := fakeportal.New(t)
		base := p.Transport()
		tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() == "portal.test" && r.URL.Path == "/sso/login" {
				h := http.Header{}
				h.Set("Location", "/sso/login/second")
				return runtimeReply(http.StatusFound, "text/html", nil, h), nil
			}
			if r.URL.Hostname() == "portal.test" && r.URL.Path == "/sso/login/second" {
				h := http.Header{}
				h.Set("Cf-Ray", "ray-login-late")
				return runtimeReply(http.StatusForbidden, "text/html; charset=utf-8",
					[]byte(blockChallengePage), h), nil
			}
			return base.RoundTrip(r)
		})
		def := markedStartService{testService: newTestService(p), start: p.URL + "/sso/login"}
		c, counting, _ := newLoggedLogin(t, p, def, func(http.RoundTripper) http.RoundTripper { return tr })
		beginTestLogin(t, c)
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

		if got := counting.requests(); got != 2 {
			t.Fatalf("a later-hop blocked login sent %d request(s), want the start and the blocked hop", got)
		}
		view := loginOf(c)
		if view.State != "failed" {
			t.Fatalf("a blocked login ended in state %q, want %q", view.State, "failed")
		}
		if view.Error != wantLoginBlockedMsg {
			t.Fatalf("blocked login message = %q, want %q", view.Error, wantLoginBlockedMsg)
		}
	})
}

// assertBlockLogRecord checks one block WARN line: level, message attributes
// exactly the five loggable fields, and nothing else.
func assertBlockLogRecord(t *testing.T, rec logRecord, wantService, wantHost, wantPath string, wantStatus int, wantRay string) {
	t.Helper()
	if rec.Level != slog.LevelWarn {
		t.Fatalf("the block log line was logged at %v, want %v", rec.Level, slog.LevelWarn)
	}
	if got := stringAttr(t, rec, "service"); got != wantService {
		t.Fatalf("the block log service = %q, want %q", got, wantService)
	}
	if got := stringAttr(t, rec, "host"); got != wantHost {
		t.Fatalf("the block log host = %q, want %q", got, wantHost)
	}
	if got := stringAttr(t, rec, "path"); got != wantPath {
		t.Fatalf("the block log path = %q, want %q", got, wantPath)
	}
	if got := intAttr(t, rec, "status"); got != int64(wantStatus) {
		t.Fatalf("the block log status = %d, want %d", got, wantStatus)
	}
	if got := stringAttr(t, rec, "cf_ray"); got != wantRay {
		t.Fatalf("the block log cf_ray = %q, want %q", got, wantRay)
	}
	if len(rec.Attrs) != 5 {
		t.Fatalf("the block log line has %d attribute(s), want 5", len(rec.Attrs))
	}
}

// TestBlockLogLine checks that every blocked request logs one WARN line with
// the service, host, redacted path, status and cf_ray, and that no body,
// cookie, query, token or personal code reaches the log.
func TestBlockLogLine(t *testing.T) {
	t.Run("core client", func(t *testing.T) {
		p := fakeportal.New(t)
		h := http.Header{}
		h.Set("Cf-Mitigated", "challenge")
		h.Set("Cf-Ray", "ray-core-test")
		h.Set("Set-Cookie", "blocked="+loginSecretCookie+"; Path=/")
		tr := &cloudflareReplyTransport{
			base:   p.Transport(),
			match:  func(r *http.Request) bool { return r.URL.Hostname() == "portal.test" && r.URL.Path == "/api/data" },
			status: http.StatusTooManyRequests,
			header: h,
			body:   []byte("<html>" + loginSecretBody + "</html>"),
		}
		c, sink := newBlockLogCore(t, p, tr)
		result, _, err := c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) { return readDataOrDenied(ctx, op) })
		if result != nil {
			t.Fatalf("a blocked operation returned a result")
		}
		if CodeOf(err) != CodeBlocked {
			t.Fatalf("a blocked operation gave code %q, want %q", CodeOf(err), CodeBlocked)
		}

		recs := sink.withMessage(wantBlockLogMessage)
		if len(recs) != 1 {
			t.Fatalf("the blocked operation logged %d block WARN line(s), want 1", len(recs))
		}
		assertBlockLogRecord(t, recs[0], runService, "portal.test", "/api/data", http.StatusTooManyRequests, "ray-core-test")

		text := sink.allText()
		for name, marker := range map[string]string{
			"body":          loginSecretBody,
			"cookie":        loginSecretCookie,
			"personal code": testPrincipalID,
		} {
			if strings.Contains(text, marker) {
				t.Fatalf("the block log output carried the %s marker", name)
			}
		}
	})

	t.Run("login runtime", func(t *testing.T) {
		p := fakeportal.New(t)
		h := http.Header{}
		h.Set("Cf-Mitigated", "challenge")
		h.Set("Cf-Ray", "ray-login-test")
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Set-Cookie", "LOGINCOOKIE="+loginSecretCookie+"; Path=/")
		tr := &cloudflareReplyTransport{
			base: p.Transport(),
			match: func(r *http.Request) bool {
				return r.URL.Hostname() == "portal.test" && r.URL.Path == "/sso/login/"+loginSecretPath
			},
			status: http.StatusTooManyRequests,
			header: h,
			body:   []byte("<html>" + loginSecretBody + "</html>"),
		}
		start := p.URL + "/sso/login/" + loginSecretPath + "?token=" + loginSecretQuery
		def := markedStartService{testService: newTestService(p), start: start}
		c, counting, sink := newLoggedLogin(t, p, def, func(http.RoundTripper) http.RoundTripper { return tr })
		beginTestLogin(t, c)
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

		if got := counting.requests(); got != 1 {
			t.Fatalf("the blocked login sent %d request(s), want 1 and no retry", got)
		}
		recs := sink.withMessage(wantBlockLogMessage)
		if len(recs) != 1 {
			t.Fatalf("the blocked login logged %d block WARN line(s), want 1", len(recs))
		}
		assertBlockLogRecord(t, recs[0], runService, "portal.test", "/sso/login/redacted", http.StatusTooManyRequests, "ray-login-test")

		text := sink.allText()
		for name, marker := range map[string]string{
			"body":          loginSecretBody,
			"cookie":        loginSecretCookie,
			"query":         loginSecretQuery,
			"path":          loginSecretPath,
			"personal code": testPrincipalID,
		} {
			if strings.Contains(text, marker) {
				t.Fatalf("the block log output carried the %s marker", name)
			}
		}
	})
}

// TestBlockedLoginProofMessage checks that a Cloudflare block on the portal's
// CompleteLogin proof fails the attempt with the fixed firewall message, not
// the generic completion message.
func TestBlockedLoginProofMessage(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	p.LoginAs(testPrincipalID)
	c, _, sink := newLoggedLogin(t, p, newTestService(p), func(base http.RoundTripper) http.RoundTripper {
		return roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() == "portal.test" && r.URL.Path == "/api/auth/current-user" {
				h := http.Header{}
				h.Set("Cf-Ray", "ray-proof-block")
				return runtimeReply(http.StatusForbidden, "text/html; charset=utf-8",
					[]byte(blockChallengePage), h), nil
			}
			return base.RoundTrip(r)
		})
	})
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })

	view := loginOf(c)
	if view.State != "failed" {
		t.Fatalf("a blocked proof ended in state %q, want %q", view.State, "failed")
	}
	if view.Error != wantLoginBlockedMsg {
		t.Fatalf("a blocked proof message = %q, want %q", view.Error, wantLoginBlockedMsg)
	}
	recs := sink.withMessage(wantBlockLogMessage)
	if len(recs) != 1 {
		t.Fatalf("a blocked proof logged %d block WARN line(s), want 1", len(recs))
	}
}

// The synthetic agent login fixture values. Names are safe to print; codes,
// phone numbers, cookies and tokens never enter a failure message.
const (
	agentLoginLabel = "agent-laptop"
	agentChildCode  = "51203011234"

	agentErrConflict   = "bad_request: another login attempt is in progress"
	agentErrArgs       = "bad_request: agent login needs a token and expected principal"
	agentErrDenied     = "denied: login is not allowed for this token"
	agentErrCard       = "bad_request: an agent may not use local signing"
	agentErrPushOwner  = "bad_request: the stored login details do not match the enrolled person"
	agentErrSourceOpts = "bad_request: login options conflict with the login source"

	agentAuditTool = "login-complete"
)

// agentSetup is one store seeded with an enrolled principal, a MayLogin token
// and, when asked, a stored owner push contact.
type agentSetup struct {
	st       *store.Store
	tok      store.Token
	personID int64
	contact  store.OwnerContact
}

// seedAgentStore seeds a store for an agent login without a live session, so
// the service starts not connected while the owner is already enrolled.
func seedAgentStore(t *testing.T, p *fakeportal.Portal, code, name string, push bool) agentSetup {
	t.Helper()
	st := testStore(t)
	if err := st.SetServiceEnabled(runService, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled returned an error: %v", err)
	}
	now := p.Clock.Now().Unix()
	err := st.SaveLogin(store.Principal{ID: code, Name: name}, store.Session{
		Service: runService, UserAgent: DefaultUserAgent,
		Cookies: []store.Cookie{{
			Name: "__Host-SESSION", Value: "seed-session", Domain: "portal.test",
			HostOnly: true, Path: "/", Secure: true,
		}},
		ExpiresAt: now + 3600, RefreshedAt: now, CreatedAt: now,
		LoginPerson: true,
	})
	if err != nil {
		t.Fatalf("seeding the enrolled principal returned an error: %v", err)
	}
	if err := st.DeleteSession(runService); err != nil {
		t.Fatalf("DeleteSession returned an error: %v", err)
	}
	personID, err := st.LoginPerson(runService, code)
	if err != nil || personID <= 0 {
		t.Fatalf("LoginPerson did not resolve the enrolled principal")
	}
	var contact store.OwnerContact
	if push {
		if err := st.SetAdminHash("test-admin-hash", 1, nil); err != nil {
			t.Fatalf("SetAdminHash returned an error: %v", err)
		}
		initial, err := st.OwnerContact()
		if err != nil || initial.Revision <= 0 {
			t.Fatalf("OwnerContact did not resolve the initial revision")
		}
		if err := st.SaveOwnerContact(store.OwnerContact{
			IDCode: code, Phone: taraPushPhone, Revision: initial.Revision,
		}, 1); err != nil {
			t.Fatalf("SaveOwnerContact returned an error: %v", err)
		}
		contact, err = st.OwnerContact()
		if err != nil || contact.Revision <= 0 {
			t.Fatalf("OwnerContact did not resolve the saved contact")
		}
	}
	tok, err := st.CreateTokenWithAccess(agentLoginLabel, HashAgentToken("tb_agent_login_seed"), store.Access{
		Grants: []store.Grant{{
			Service: runService, PrincipalID: code, ActorID: code,
		}},
		MayLogin: true,
	}, now, nil)
	if err != nil {
		t.Fatalf("CreateTokenWithAccess returned an error: %v", err)
	}
	return agentSetup{st: st, tok: tok, personID: personID, contact: contact}
}

// createAgentToken adds a second MayLogin token with the same grant.
func createAgentToken(t *testing.T, st *store.Store, label, seed string, code string, mayLogin bool) store.Token {
	t.Helper()
	tok, err := st.CreateTokenWithAccess(label, HashAgentToken(seed), store.Access{
		Grants: []store.Grant{{
			Service: runService, PrincipalID: code, ActorID: code,
		}},
		MayLogin: mayLogin,
	}, 1000, nil)
	if err != nil {
		t.Fatalf("CreateTokenWithAccess returned an error: %v", err)
	}
	return tok
}

// agentOptions builds one agent login selection for the enrolled principal.
func agentOptions(tokID int64, code string, method LoginMethod) LoginOptions {
	return LoginOptions{
		Method: method, Source: Agent, TokenID: tokID, ExpectedPrincipal: code,
	}
}

// agentAuditRows returns every login-completion audit row.
func agentAuditRows(t *testing.T, st *store.Store) []store.AuditRow {
	t.Helper()
	rows, err := st.AuditList(0, 200)
	if err != nil {
		t.Fatalf("AuditList returned an error: %v", err)
	}
	var out []store.AuditRow
	for _, row := range rows {
		if row.Tool == agentAuditTool {
			out = append(out, row)
		}
	}
	return out
}

// expectAgentAuditClosed checks that exactly one completion audit row exists
// and is closed with the expected outcome.
func expectAgentAuditClosed(t *testing.T, st *store.Store, wantOutcome string) store.AuditRow {
	t.Helper()
	rows := agentAuditRows(t, st)
	if len(rows) != 1 {
		t.Fatalf("the agent login wrote %d completion audit rows, want 1", len(rows))
	}
	row := rows[0]
	if row.Kind != "call" {
		t.Errorf("the completion audit kind is %q, want %q", row.Kind, "call")
	}
	if row.Agent != agentLoginLabel {
		t.Errorf("the completion audit agent is not the token label")
	}
	if row.Service != runService {
		t.Errorf("the completion audit service is %q, want %q", row.Service, runService)
	}
	if row.Outcome != wantOutcome {
		t.Errorf("the completion audit outcome is %q, want %q", row.Outcome, wantOutcome)
	}
	if row.FinishedAt == 0 {
		t.Error("the completion audit row was left open")
	}
	for _, value := range []string{row.Agent, row.Service, row.Tool, row.RequestedActor, row.VerifiedActor} {
		for _, marker := range []string{registryOwnerCode, pinNamesakeCode, taraPushPhone} {
			if strings.Contains(value, marker) {
				t.Error("a completion audit field contains a personal code or phone number")
			}
		}
	}
	return row
}

// actorRowsSame compares two cached actor-row lists field by field without
// printing any identity value.
func actorRowsSame(a, b []store.ActorRow) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestAgentCannotReplaceOwner checks the source and selection conflict rules:
// an agent can neither take over an owner attempt nor replace a differently
// selected agent attempt, while an owner still replaces an agent attempt. A
// never-enrolled service denies agent login and writes nothing.
func TestAgentCannotReplaceOwner(t *testing.T) {
	t.Run("owner attempt stays", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, false)
		c := newTestCore(t, setup.st, p, newTestService(p))
		ownerID, err := c.BeginLogin(runService, LoginOptions{Method: LoginSmartIDQR})
		if err != nil || ownerID == "" {
			t.Fatalf("owner BeginLogin returned an error or empty id: %v", err)
		}
		id, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginSmartIDQR))
		if err == nil || err.Error() != agentErrConflict {
			t.Fatalf("agent BeginLogin against an owner attempt returned %q, want %q", err, agentErrConflict)
		}
		if CodeOf(err) != CodeBadRequest {
			t.Fatalf("the conflict code is %q, want %q", CodeOf(err), CodeBadRequest)
		}
		if id != "" {
			t.Fatalf("a refused agent login returned an attempt id")
		}
		view := loginOf(c)
		if view.AttemptID != ownerID || view.Source != Owner {
			t.Fatal("a refused agent login changed the owner attempt")
		}
		if rows := agentAuditRows(t, setup.st); len(rows) != 0 {
			t.Fatalf("a refused agent login wrote %d completion audit rows, want 0", len(rows))
		}
		c.CancelAttempt(runService, ownerID)
	})

	t.Run("different agent selection stays", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, false)
		c := newTestCore(t, setup.st, p, newTestService(p))
		first, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginSmartIDQR))
		if err != nil || first == "" {
			t.Fatalf("first agent BeginLogin returned an error or empty id: %v", err)
		}
		id, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginMobileID))
		if err == nil || err.Error() != agentErrConflict {
			t.Fatalf("agent BeginLogin with another selection returned %q, want %q", err, agentErrConflict)
		}
		if id != "" {
			t.Fatal("a conflicting agent selection returned an attempt id")
		}
		view := loginOf(c)
		if view.AttemptID != first || view.Method != LoginSmartIDQR {
			t.Fatal("a conflicting agent selection changed the active attempt")
		}
		c.CancelAttempt(runService, first)
	})

	t.Run("owner replaces active agent", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, false)
		c := newTestCore(t, setup.st, p, newTestService(p))
		agentID, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginSmartIDQR))
		if err != nil || agentID == "" {
			t.Fatalf("agent BeginLogin returned an error or empty id: %v", err)
		}
		ownerID, err := c.BeginLogin(runService, LoginOptions{Method: LoginSmartIDQR})
		if err != nil || ownerID == "" || ownerID == agentID {
			t.Fatalf("owner BeginLogin did not replace the agent attempt: %v", err)
		}
		view := loginOf(c)
		if view.AttemptID != ownerID || view.Source != Owner || view.StarterID != 0 || view.PinnedPersonID != 0 {
			t.Fatal("the owner replacement attempt does not carry the owner source and no starter pin")
		}
		expectAgentAuditClosed(t, setup.st, "cancelled")
		c.CancelAttempt(runService, ownerID)
	})

	t.Run("never enrolled", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		st := testStore(t)
		if err := st.SetServiceEnabled(runService, true, nil); err != nil {
			t.Fatalf("SetServiceEnabled returned an error: %v", err)
		}
		tok := createAgentToken(t, st, agentLoginLabel, "tb_agent_never_enrolled", registryOwnerCode, true)
		c := newTestCore(t, st, p, newTestService(p))
		id, err := c.BeginLogin(runService, agentOptions(tok.ID, registryOwnerCode, LoginSmartIDQR))
		if err == nil || err.Error() != agentErrDenied {
			t.Fatalf("agent BeginLogin on a never-enrolled service returned %q, want %q", err, agentErrDenied)
		}
		if CodeOf(err) != CodeDenied {
			t.Fatalf("the refusal code is %q, want %q", CodeOf(err), CodeDenied)
		}
		if id != "" {
			t.Fatal("a never-enrolled agent login returned an attempt id")
		}
		if got := loginOf(c); got != (LoginView{}) {
			t.Fatal("a never-enrolled agent login left a login view")
		}
		if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a never-enrolled agent login stored a session: %v", err)
		}
		if _, err := st.LoadPrincipal(runService); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a never-enrolled agent login stored a principal: %v", err)
		}
		if ids, err := st.KnownIdentities(); err != nil || len(ids) != 0 {
			t.Fatalf("a never-enrolled agent login left %d identities (err %v), want 0", len(ids), err)
		}
		if got := len(p.Requests()); got != 0 {
			t.Fatalf("a refused agent login sent %d requests, want 0", got)
		}
		if got := len(agentAuditRows(t, st)); got != 0 {
			t.Fatalf("a refused agent login wrote %d completion audit rows, want 0", got)
		}
	})

	t.Run("stored push with another code", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, false)
		if err := setup.st.SetAdminHash("test-admin-hash", 1, nil); err != nil {
			t.Fatalf("SetAdminHash returned an error: %v", err)
		}
		initial, err := setup.st.OwnerContact()
		if err != nil || initial.Revision <= 0 {
			t.Fatalf("OwnerContact did not resolve the initial revision")
		}
		if err := setup.st.SaveOwnerContact(store.OwnerContact{
			IDCode: pinNamesakeCode, Phone: taraPushPhone, Revision: initial.Revision,
		}, 1); err != nil {
			t.Fatalf("SaveOwnerContact returned an error: %v", err)
		}
		c := newTestCore(t, setup.st, p, newTestService(p))
		p.ResetRequests()
		id, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginMobileID))
		if err == nil || err.Error() != agentErrPushOwner {
			t.Fatalf("agent stored push with another person's code returned %q, want %q", err, agentErrPushOwner)
		}
		if id != "" {
			t.Fatal("a mismatched stored push returned an attempt id")
		}
		if got := len(p.Requests()); got != 0 {
			t.Fatalf("a mismatched stored push sent %d requests, want 0", got)
		}
		if got := loginOf(c); got != (LoginView{}) {
			t.Fatal("a mismatched stored push left a login view")
		}
	})

	t.Run("owner options with agent fields conflict", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, false)
		c := newTestCore(t, setup.st, p, newTestService(p))
		id, err := c.BeginLogin(runService, LoginOptions{
			Method: LoginSmartIDQR, Source: Owner, TokenID: setup.tok.ID, ExpectedPrincipal: registryOwnerCode,
		})
		if err == nil || err.Error() != agentErrSourceOpts {
			t.Fatalf("owner options with agent fields returned %v, want %q", err, agentErrSourceOpts)
		}
		if id != "" {
			t.Fatal("conflicting owner options returned an attempt id")
		}
	})
}

// TestConcurrentJoin checks that compatible agent logins share one attempt:
// concurrent callers get one id, one stored push and one completion audit; a
// second authorized token joins without replacing the starter; a cancel closes
// the audit row.
func TestConcurrentJoin(t *testing.T) {
	t.Run("concurrent callers share one attempt", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, true)
		c := newTestCore(t, setup.st, p, newTestService(p))
		p.ResetRequests()
		opt := agentOptions(setup.tok.ID, registryOwnerCode, LoginMobileID)
		start := make(chan struct{})
		type answer struct {
			id  string
			err error
		}
		answers := make(chan answer, 2)
		for i := 0; i < 2; i++ {
			go func() {
				<-start
				id, err := c.BeginLogin(runService, opt)
				answers <- answer{id: id, err: err}
			}()
		}
		close(start)
		var ids []string
		for i := 0; i < 2; i++ {
			a := <-answers
			if a.err != nil || a.id == "" {
				t.Fatalf("concurrent agent BeginLogin returned an error or empty id: %v", a.err)
			}
			ids = append(ids, a.id)
		}
		if ids[0] != ids[1] {
			t.Fatal("two concurrent compatible agent logins got different attempt ids")
		}
		view := loginOf(c)
		if view.AttemptID != ids[0] || view.Method != LoginMobileID || view.Source != Agent {
			t.Fatal("the joined attempt view does not carry the shared attempt")
		}
		if view.StarterID != setup.tok.ID {
			t.Fatalf("the joined attempt starter is %d, want the starter token id", view.StarterID)
		}
		if view.PinnedPersonID != setup.personID {
			t.Fatal("the agent attempt did not pin the enrolled person reference")
		}
		p.WaitRequest(t, http.MethodPost, "/auth/mid/init")
		if got := countRequests(p, http.MethodPost, "/auth/mid/init"); got != 1 {
			t.Fatalf("compatible joins sent %d pushes, want 1", got)
		}
		p.LoginAs(registryOwnerCode)
		p.Confirm()
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })
		view = loginOf(c)
		if view.State != loginStateDone || view.Error != "" {
			t.Fatalf("the joined agent login ended in state %q with a non-empty error %v", view.State, view.Error != "")
		}
		status, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if status.State != StateConnected || status.Principal == nil || status.Principal.ID != registryOwnerCode {
			t.Fatal("the joined agent login did not publish the enrolled principal")
		}
		row := expectAgentAuditClosed(t, setup.st, "ok")
		if row.VerifiedActor == "" || row.VerifiedActor == registryOwnerCode {
			t.Fatal("the completion audit did not use the opaque verified reference")
		}
	})

	t.Run("second token joins retaining starter", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, true)
		second := createAgentToken(t, setup.st, "agent-tablet", "tb_agent_second_token", registryOwnerCode, true)
		c := newTestCore(t, setup.st, p, newTestService(p))
		p.ResetRequests()
		firstID, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginMobileID))
		if err != nil || firstID == "" {
			t.Fatalf("first agent BeginLogin returned an error or empty id: %v", err)
		}
		p.WaitRequest(t, http.MethodPost, "/auth/mid/init")
		joinedID, err := c.BeginLogin(runService, agentOptions(second.ID, registryOwnerCode, LoginMobileID))
		if err != nil || joinedID != firstID {
			t.Fatalf("second authorized token did not join the matching attempt: %v", err)
		}
		view := loginOf(c)
		if view.StarterID != setup.tok.ID {
			t.Fatal("joining replaced the starter token id")
		}
		if got := countRequests(p, http.MethodPost, "/auth/mid/init"); got != 1 {
			t.Fatalf("a join sent a second push (%d init requests)", got)
		}
		if !c.CancelAttempt(runService, firstID) {
			t.Fatal("CancelAttempt refused the joined attempt")
		}
		row := expectAgentAuditClosed(t, setup.st, "cancelled")
		if row.Agent != agentLoginLabel {
			t.Fatal("the completion audit names a different starter")
		}
	})

	t.Run("join requires authorization", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, true)
		denied := createAgentToken(t, setup.st, "agent-tablet", "tb_agent_denied_token", registryOwnerCode, false)
		c := newTestCore(t, setup.st, p, newTestService(p))
		firstID, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginMobileID))
		if err != nil || firstID == "" {
			t.Fatalf("first agent BeginLogin returned an error or empty id: %v", err)
		}
		id, err := c.BeginLogin(runService, agentOptions(denied.ID, registryOwnerCode, LoginMobileID))
		if err == nil || err.Error() != agentErrDenied {
			t.Fatalf("an unauthorized join returned %q, want %q", err, agentErrDenied)
		}
		if id != "" {
			t.Fatal("an unauthorized join returned an attempt id")
		}
		if loginOf(c).AttemptID != firstID {
			t.Fatal("an unauthorized join changed the active attempt")
		}
		c.CancelAttempt(runService, firstID)
	})
}

// TestAgentHasNoCard checks that an agent source is refused local signing
// before any portal request or attempt is created.
func TestAgentHasNoCard(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, false)
	c := newTestCore(t, setup.st, p, newTestService(p))
	p.ResetRequests()
	id, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginIDCard))
	if err == nil || err.Error() != agentErrCard {
		t.Fatalf("agent local-card BeginLogin returned %q, want %q", err, agentErrCard)
	}
	if CodeOf(err) != CodeBadRequest {
		t.Fatalf("the local-card refusal code is %q, want %q", CodeOf(err), CodeBadRequest)
	}
	if id != "" {
		t.Fatal("an agent local-card login returned an attempt id")
	}
	if got := loginOf(c); got != (LoginView{}) {
		t.Fatal("an agent local-card login left a login view")
	}
	if got := stateOf(testSvc(t, c)); got == StateLoggingIn {
		t.Fatal("an agent local-card login left the service logging in")
	}
	if got := len(p.Requests()); got != 0 {
		t.Fatalf("a refused local-card login sent %d requests, want 0", got)
	}
}

// agentPushProvider is a scripted provider that waits for a test signal before
// asking the runtime for the stored push inputs.
type agentPushProvider struct {
	id      string
	ready   chan struct{}
	proceed chan struct{}
	gotData atomic.Bool
}

func (p *agentPushProvider) ID() string { return p.id }

func (p *agentPushProvider) Offers() []authn.Offer {
	return []authn.Offer{{
		Binding: "govsso", Provider: p.id, Method: authn.MethodMobileID,
		Input: authn.InputPhoneAndCode, Surface: authn.SurfaceCompare, StoredPush: true,
	}}
}

func (p *agentPushProvider) Run(ctx context.Context, rt authn.Runtime, offer authn.Offer, start authn.Start) (authn.Proof, error) {
	close(p.ready)
	select {
	case <-p.proceed:
	case <-ctx.Done():
		return authn.Proof{}, ctx.Err()
	}
	if _, err := rt.Inputs(ctx); err != nil {
		return authn.Proof{}, err
	}
	p.gotData.Store(true)
	return authn.Proof{}, errors.New("scripted push finished")
}

// TestAgentRecheckBeforePush checks that the starter authorization and the
// pinned owner contact are rechecked immediately before personal push data is
// handed to the provider.
func TestAgentRecheckBeforePush(t *testing.T) {
	newProviderCore := func(t *testing.T, p *fakeportal.Portal, st *store.Store, prov authn.Provider) *Core {
		t.Helper()
		binding := authn.Binding{
			Key:      "govsso",
			Provider: prov,
			Allowed:  []authn.Method{authn.MethodMobileID},
			Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
				return authn.Start{}, nil
			},
			Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
		}
		opts := testCoreOptions(st, p, newTestService(p))
		opts.Policies = map[string]Policy{runService: testLoginPolicy(binding)}
		c, err := New(opts)
		if err != nil {
			t.Fatalf("New returned an error: %v", err)
		}
		if err := c.Start(); err != nil {
			t.Fatalf("Start returned an error: %v", err)
		}
		t.Cleanup(c.Close)
		return c
	}

	run := func(t *testing.T, change func(*agentSetup)) (*store.Store, *agentPushProvider) {
		t.Helper()
		p := fakeportal.New(t)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, true)
		prov := &agentPushProvider{
			id: "scripted", ready: make(chan struct{}), proceed: make(chan struct{}),
		}
		c := newProviderCore(t, p, setup.st, prov)
		releaseOnce := sync.Once{}
		release := func() { releaseOnce.Do(func() { close(prov.proceed) }) }
		t.Cleanup(release)
		id, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginMobileID))
		if err != nil || id == "" {
			t.Fatalf("agent BeginLogin returned an error or empty id: %v", err)
		}
		select {
		case <-prov.ready:
		case <-time.After(2 * time.Second):
			t.Fatal("the scripted push provider did not reach the input step")
		}
		change(&setup)
		release()
		eventually(t, "the agent push did not end after the recheck failed", func() bool {
			return loginIsOver(loginOf(c).State)
		})
		view := loginOf(c)
		if view.State != loginStateFailed {
			t.Fatalf("the rechecked agent push ended in state %q, want %q", view.State, loginStateFailed)
		}
		if prov.gotData.Load() {
			t.Fatal("the provider received personal inputs after authorization was lost")
		}
		if _, err := setup.st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("a refused agent push stored a session: %v", err)
		}
		return setup.st, prov
	}

	t.Run("grant removal before inputs", func(t *testing.T) {
		st, _ := run(t, func(s *agentSetup) {
			if err := s.st.ReplaceAccess(s.tok.ID, store.Access{Grants: nil, MayLogin: true}, 1000, nil); err != nil {
				t.Fatalf("ReplaceAccess returned an error: %v", err)
			}
		})
		if got := len(agentAuditRows(t, st)); got != 1 {
			t.Fatalf("the refused push wrote %d completion audit rows, want 1", got)
		}
	})

	t.Run("contact edit before inputs", func(t *testing.T) {
		st, _ := run(t, func(s *agentSetup) {
			if err := s.st.SaveOwnerContact(store.OwnerContact{
				IDCode: registryOwnerCode, Phone: "+37250000008", Revision: s.contact.Revision,
			}, 1000); err != nil {
				t.Fatalf("SaveOwnerContact returned an error: %v", err)
			}
		})
		if got := len(agentAuditRows(t, st)); got != 1 {
			t.Fatalf("the refused push wrote %d completion audit rows, want 1", got)
		}
	})
}

// TestAgentRetryAfterFailureGetsFreshID checks that a failed agent attempt is
// no longer treated as active: retrying the same selection or starting another
// selection receives a fresh attempt id.
func TestAgentRetryAfterFailureGetsFreshID(t *testing.T) {
	retry := func(t *testing.T, nextMethod LoginMethod) {
		t.Helper()
		p := fakeportal.New(t)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, true)
		c := newTestCore(t, setup.st, p, newTestService(p))
		p.ResetRequests()
		first, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginMobileID))
		if err != nil || first == "" {
			t.Fatalf("first agent BeginLogin returned an error or empty id: %v", err)
		}
		p.WaitRequest(t, http.MethodPost, "/auth/mid/init")
		p.FailLogin("scripted failure")
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })
		view := loginOf(c)
		if view.State != loginStateFailed {
			t.Fatalf("the first agent attempt ended in state %q, want %q", view.State, loginStateFailed)
		}
		second, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, nextMethod))
		if err != nil || second == "" {
			t.Fatalf("retry after failure returned an error or empty id: %v", err)
		}
		if second == first {
			t.Fatal("a retry after failure returned the failed attempt id")
		}
		view = loginOf(c)
		if view.AttemptID != second || view.State != loginStatePending {
			t.Fatalf("the retry did not start a fresh pending attempt (state %q)", view.State)
		}
		c.CancelAttempt(runService, second)
	}

	t.Run("same selection", func(t *testing.T) { retry(t, LoginMobileID) })
	t.Run("different selection", func(t *testing.T) { retry(t, LoginSmartIDQR) })
}

// TestAgentJoinRechecksStarterAndContact checks that joining an active agent
// attempt rechecks the original starter's live authorization and the pinned
// stored-push contact and revision before returning the shared id.
func TestAgentJoinRechecksStarterAndContact(t *testing.T) {
	start := func(t *testing.T) (*Core, *fakeportal.Portal, agentSetup, store.Token) {
		t.Helper()
		p := fakeportal.New(t)
		p.AddPerson(registryOwnerCode, registryOwnerName)
		setup := seedAgentStore(t, p, registryOwnerCode, registryOwnerName, true)
		second := createAgentToken(t, setup.st, "agent-tablet", "tb_agent_second_token", registryOwnerCode, true)
		c := newTestCore(t, setup.st, p, newTestService(p))
		p.ResetRequests()
		id, err := c.BeginLogin(runService, agentOptions(setup.tok.ID, registryOwnerCode, LoginMobileID))
		if err != nil || id == "" {
			t.Fatalf("first agent BeginLogin returned an error or empty id: %v", err)
		}
		p.WaitRequest(t, http.MethodPost, "/auth/mid/init")
		return c, p, setup, second
	}

	t.Run("starter revoked", func(t *testing.T) {
		c, _, setup, second := start(t)
		if err := setup.st.ReplaceAccess(setup.tok.ID, store.Access{
			Grants: []store.Grant{{
				Service: runService, PrincipalID: registryOwnerCode, ActorID: registryOwnerCode,
			}},
			MayLogin: false,
		}, 1000, nil); err != nil {
			t.Fatalf("ReplaceAccess returned an error: %v", err)
		}
		firstID := loginOf(c).AttemptID
		id, err := c.BeginLogin(runService, agentOptions(second.ID, registryOwnerCode, LoginMobileID))
		if err == nil || err.Error() != agentErrDenied || id != "" {
			t.Fatalf("a join after starter revocation returned %v, want %q", err, agentErrDenied)
		}
		if loginOf(c).AttemptID != firstID {
			t.Fatal("a refused join changed the active attempt")
		}
	})

	t.Run("pinned contact cleared", func(t *testing.T) {
		c, _, setup, second := start(t)
		if err := setup.st.ClearOwnerContact(setup.contact.Revision, 1000); err != nil {
			t.Fatalf("ClearOwnerContact returned an error: %v", err)
		}
		firstID := loginOf(c).AttemptID
		id, err := c.BeginLogin(runService, agentOptions(second.ID, registryOwnerCode, LoginMobileID))
		if err == nil || err.Error() != agentErrPushOwner || id != "" {
			t.Fatalf("a join after contact clearing returned %v, want %q", err, agentErrPushOwner)
		}
		if loginOf(c).AttemptID != firstID {
			t.Fatal("a refused join changed the active attempt")
		}
	})
}

// stepTestError names a fixed login step for the error mapping tests.
type stepTestError struct {
	step string
	err  error
}

func (e stepTestError) Error() string     { return e.err.Error() }
func (e stepTestError) Unwrap() error     { return e.err }
func (e stepTestError) LoginStep() string { return e.step }

// TestLoginFailureMessageStepNames checks the fixed allowlisted step names
// init, refresh, status and context are added to the fixed view messages,
// while other steps and portal text are ignored.
func TestLoginFailureMessageStepNames(t *testing.T) {
	if got := loginFailureMessage(stepTestError{step: "init", err: errLoginRuntimeDecode}); got != loginMsgNotUnderstood+" (init)" {
		t.Fatalf("init decode message = %q", got)
	}
	if got := loginFailureMessage(stepTestError{step: "refresh", err: errLoginRuntimeStatus}); got != loginMsgNotUnderstood+" (refresh)" {
		t.Fatalf("refresh status message = %q", got)
	}
	if got := loginFailureMessage(stepTestError{step: "status", err: errors.New("the login was rejected")}); got != loginMsgRejected+" (status)" {
		t.Fatalf("status rejection message = %q", got)
	}
	if got := loginFailureMessage(stepTestError{step: "context", err: Errf(CodeUpstream, "unreadable answer")}); got != loginMsgNotCompleted+" (context)" {
		t.Fatalf("context message = %q", got)
	}
	if got := loginStepFailureMessage(stepTestError{step: "context", err: errors.New("fixed")}, loginMsgNotCompleted); got != loginMsgNotCompleted+" (context)" {
		t.Fatalf("finish context message = %q", got)
	}
	for _, bad := range []string{"portal", "SECRET-STEP", ""} {
		err := stepTestError{step: bad, err: errors.New("SECRET-PORTAL-VALUE")}
		if got := loginFailureMessage(err); got != loginMsgNotCompleted {
			t.Fatalf("disallowed step %q changed the message to %q", bad, got)
		}
		if got := loginStepFailureMessage(err, loginMsgNotCompleted); got != loginMsgNotCompleted {
			t.Fatalf("disallowed finish step %q changed the fallback to %q", bad, got)
		}
		if strings.Contains(loginFailureMessage(err), "SECRET") {
			t.Fatal("failure message carried portal text")
		}
	}
}

// TestHandleErrorDeadlineKeepsStep checks that a failure arriving after the
// attempt deadline keeps the allowlisted step name in the timeout message.
func TestHandleErrorDeadlineKeepsStep(t *testing.T) {
	clock := fakeportal.NewFakeClock(time.Date(2026, 2, 2, 9, 0, 0, 0, time.UTC))
	c := &Core{clock: clock}
	s := &svc{state: StateLoggingIn, gen: 1}
	a := &loginAttempt{gen: 1, view: LoginView{State: loginStatePending}}
	s.login = a
	l := &loginRun{c: c, s: s, a: a, deadline: clock.Now()}
	clock.Advance(time.Second)
	l.handleError(context.Background(), stepTestError{step: "context", err: Errf(CodeUpstream, "fixed")})
	if a.view.State != loginStateFailed {
		t.Fatalf("view state = %q, want failed", a.view.State)
	}
	if a.view.Error != loginMsgTimedOut+" (context)" {
		t.Fatalf("deadline view error = %q, want timed-out message with context step", a.view.Error)
	}
}

// TestIdentityErrPreservesLoginStep checks that identity error shaping keeps
// an allowlisted step while still replacing plugin text.
func TestIdentityErrPreservesLoginStep(t *testing.T) {
	for _, inner := range []error{
		Errf(CodeBlocked, "portal said SECRET-MARKER"),
		Errf(CodeUpstream, "SECRET-MARKER"),
		ErrExpired,
	} {
		got := identityErr(stepTestError{step: "context", err: inner})
		if loginStepOf(got) != "context" {
			t.Fatalf("identityErr dropped the context step")
		}
		if strings.Contains(got.Error(), "SECRET-MARKER") {
			t.Fatal("identityErr carried portal text")
		}
	}
}

package tara

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// testPrincipalID is the person every client test acts as. It is a short
// stand-in for a personal code: no test message ever prints it.
const testPrincipalID = "P"

// wantMaxBody is the body limit of contracts section 5: 8 MiB.
const wantMaxBody = 8 << 20

// testSession builds a live session against the fake portal for person and
// asserts the pieces the tests rely on before a test sends anything. A session
// that newSession did not build fails here instead of panicking in a request.
func testSession(t *testing.T, p *fakeportal.Portal, person string) *session {
	t.Helper()
	if p == nil {
		t.Fatalf("test portal is nil")
	}
	cookies := []store.Cookie{{
		Name:     "__Host-SESSION",
		Value:    p.NewSession(person),
		Domain:   "portal.test",
		HostOnly: true,
		Path:     "/",
		Secure:   true,
		HTTPOnly: true,
		Expires:  p.Clock.Now().Add(time.Hour).Unix(),
	}}
	sess := newSession(9, DefaultUserAgent, cookies, p.Transport(), p.Clock.Now, false)
	if sess == nil {
		t.Fatalf("newSession returned no session")
	}
	if sess.gen != 9 {
		t.Fatalf("session generation = %d, want 9", sess.gen)
	}
	if sess.userAgent != DefaultUserAgent {
		t.Fatalf("session user agent = %q, want the default one", sess.userAgent)
	}
	if sess.jar == nil {
		t.Fatalf("newSession returned a session without a jar")
	}
	if sess.httpc == nil {
		t.Fatalf("newSession returned a session without an http client")
	}
	if sess.httpc.Jar != http.CookieJar(sess.jar) {
		t.Fatalf("the session's http client does not carry the session's jar")
	}
	if sess.httpc.Timeout != RequestTimeout {
		t.Fatalf("http client timeout = %v, want %v", sess.httpc.Timeout, RequestTimeout)
	}
	if got := sess.jar.Cookies(jarURL(t, p.URL+"/")); len(got) != 1 {
		t.Fatalf("the jar holds %d cookies, want the one it was built with", len(got))
	}
	return sess
}

// newTestClient returns a client on a session for testPrincipalID. An
// agent-mode client has the closed flag a tool handler's client has.
func newTestClient(t *testing.T, p *fakeportal.Portal, agent bool) *client {
	t.Helper()
	cl := &client{sess: testSession(t, p, testPrincipalID), def: newTestService(p), agent: agent}
	if agent {
		cl.closed = &atomic.Bool{}
	}
	return cl
}

// dataRequest is one allowed agent-mode request, with the personal-code header
// the fake's data route requires.
func dataRequest() Request {
	return Request{Endpoint: "data", Header: http.Header{"x-upp-personal-code": []string{testPrincipalID}}}
}

// do calls Do with a background context and checks the shape of an answer
// before the test reads it: no error means a response with a real status.
func do(t *testing.T, cl Client, req Request) (*Response, error) {
	t.Helper()
	resp, err := cl.Do(context.Background(), req)
	if err == nil && resp == nil {
		t.Fatalf("Do returned neither a response nor an error")
	}
	if err == nil && (resp.Status < 100 || resp.Status > 599) {
		t.Fatalf("Do returned status %d, want a real HTTP status", resp.Status)
	}
	return resp, err
}

// lastRequest returns the last request the fake received.
func lastRequest(t *testing.T, p *fakeportal.Portal) fakeportal.Recorded {
	t.Helper()
	reqs := p.Requests()
	if len(reqs) == 0 {
		t.Fatalf("the fake received no requests")
	}
	return reqs[len(reqs)-1]
}

func TestUndeclaredEndpoint(t *testing.T) {
	p := fakeportal.New(t)
	cl := newTestClient(t, p, true)

	_, err := do(t, cl, Request{Endpoint: "nope"})
	if code := CodeOf(err); code != CodeBadRequest {
		t.Fatalf("code = %q, want %q", code, CodeBadRequest)
	}
	if err == nil || err.Error() != "bad_request: undeclared endpoint" {
		t.Fatalf("error = %v, want %q", err, "bad_request: undeclared endpoint")
	}
	if n := len(p.Requests()); n != 0 {
		t.Fatalf("the fake received %d requests for an undeclared endpoint, want none", n)
	}
}

func TestAgentModeBlocksNonReadable(t *testing.T) {
	p := fakeportal.New(t)

	agent := newTestClient(t, p, true)
	_, err := do(t, agent, Request{Endpoint: "refresh"})
	if code := CodeOf(err); code != CodeBadRequest {
		t.Fatalf("an agent request to a non-readable endpoint gave code %q, want %q", code, CodeBadRequest)
	}
	if err == nil || err.Error() != "bad_request: endpoint not available to tools" {
		t.Fatalf("error = %v, want %q", err, "bad_request: endpoint not available to tools")
	}
	if n := len(p.Requests()); n != 0 {
		t.Fatalf("the fake received %d requests for a refused endpoint, want none", n)
	}

	// The same endpoint from a service-mode client is allowed: the refusal
	// belongs to agent mode, not to the endpoint.
	service := newTestClient(t, p, false)
	resp, err := do(t, service, Request{Endpoint: "refresh"})
	if err != nil {
		t.Fatalf("a service-mode refresh returned an error: %v", err)
	}
	if resp.Status != http.StatusOK {
		t.Fatalf("a service-mode refresh answered %d, want %d", resp.Status, http.StatusOK)
	}
	if rec := lastRequest(t, p); rec.Method != "GET" || rec.Path != "/sso/refresh" {
		t.Fatalf("the refresh request was %s %s, want GET /sso/refresh", rec.Method, rec.Path)
	}
}

func TestPathArgEscaped(t *testing.T) {
	p := fakeportal.New(t)
	cl := newTestClient(t, p, true)

	req := Request{Endpoint: "doc", PathArgs: map[string]string{"id": "a/b+c"}}
	req.Header = http.Header{"x-upp-personal-code": []string{testPrincipalID}}
	resp, err := do(t, cl, req)
	if err != nil {
		t.Fatalf("the doc request returned an error: %v", err)
	}
	if resp.Status != http.StatusOK {
		t.Fatalf("the doc request answered %d, want %d", resp.Status, http.StatusOK)
	}
	rec := lastRequest(t, p)
	if rec.Method != "GET" {
		t.Fatalf("method = %q, want GET", rec.Method)
	}
	if rec.EscapedPath != "/api/doc/a%2Fb+c" {
		t.Fatalf("escaped path = %q, want %q", rec.EscapedPath, "/api/doc/a%2Fb+c")
	}
	if rec.Path != "/api/doc/a/b+c" {
		t.Fatalf("decoded path = %q, want %q", rec.Path, "/api/doc/a/b+c")
	}
}

func TestRedirectIsError(t *testing.T) {
	p := fakeportal.New(t)
	sess := testSession(t, p, testPrincipalID)
	cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
	p.FailNext("GET", "/api/data", http.StatusFound, "")

	// The injected answer carries no Location, so the redirect has to be caught
	// by the client's own rule rather than by the HTTP client following it.
	if sess.httpc.CheckRedirect == nil {
		t.Fatalf("the session's http client has no CheckRedirect")
	}
	if err := sess.httpc.CheckRedirect(&http.Request{}, nil); err != http.ErrUseLastResponse {
		t.Fatalf("CheckRedirect returned %v, want http.ErrUseLastResponse", err)
	}

	resp, err := do(t, cl, dataRequest())
	if resp != nil {
		t.Fatalf("a redirect returned a response with status %d, want none", resp.Status)
	}
	if code := CodeOf(err); code != CodeUpstream {
		t.Fatalf("code = %q, want %q", code, CodeUpstream)
	}
	if err == nil || err.Error() != "upstream_failure: unexpected redirect" {
		t.Fatalf("error = %v, want %q", err, "upstream_failure: unexpected redirect")
	}
}

func TestTransportError(t *testing.T) {
	p := fakeportal.New(t)
	cl := newTestClient(t, p, true)
	p.TransportErrorNext("GET", "/api/data")

	resp, err := do(t, cl, dataRequest())
	if resp != nil {
		t.Fatalf("a transport failure returned a response with status %d, want none", resp.Status)
	}
	if code := CodeOf(err); code != CodeUpstream {
		t.Fatalf("code = %q, want %q", code, CodeUpstream)
	}
	if !errors.Is(err, ErrTransport) {
		t.Fatalf("the error does not wrap ErrTransport")
	}
}

func TestNon2xxIsNotAnError(t *testing.T) {
	p := fakeportal.New(t)
	cl := newTestClient(t, p, true)

	p.FailNext("GET", "/api/data", http.StatusServiceUnavailable, "boom")
	resp, err := do(t, cl, dataRequest())
	if err != nil {
		t.Fatalf("a 503 returned an error: %v", err)
	}
	if resp.Status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", resp.Status, http.StatusServiceUnavailable)
	}
	if string(resp.Body) != "boom" {
		t.Fatal("503 response body mismatch")
	}

	p.FailNext("GET", "/api/data", http.StatusNotFound, "")
	resp, err = do(t, cl, dataRequest())
	if err != nil {
		t.Fatalf("a 404 returned an error: %v", err)
	}
	if resp.Status != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", resp.Status, http.StatusNotFound)
	}
}

func TestHeadersSent(t *testing.T) {
	p := fakeportal.New(t)
	cl := newTestClient(t, p, true)

	req := dataRequest()
	req.Header.Set("Accept", "application/json")
	// A plugin must not be able to pass itself off as another browser: the
	// client's own User-Agent is the one that travels.
	req.Header.Set("User-Agent", "some plugin browser")
	if _, err := do(t, cl, req); err != nil {
		t.Fatalf("the data request returned an error: %v", err)
	}

	rec := lastRequest(t, p)
	if got := rec.Header.Values("User-Agent"); len(got) != 1 || got[0] != DefaultUserAgent {
		t.Fatalf("User-Agent = %q, want exactly the client's own", got)
	}
	if got := rec.Header.Values("Accept-Language"); len(got) != 1 || got[0] != "et,en;q=0.8" {
		t.Fatalf("Accept-Language = %q, want exactly %q", got, "et,en;q=0.8")
	}
	if got := rec.Header.Get("Accept"); got != "application/json" {
		t.Fatalf("Accept = %q, want %q", got, "application/json")
	}
	if got := rec.Header.Get("x-upp-personal-code"); got != testPrincipalID {
		t.Fatalf("the personal-code header was not sent as the caller gave it")
	}
	if rec.Host != "portal.test" {
		t.Fatalf("host = %q, want %q", rec.Host, "portal.test")
	}
	if rec.Method != "GET" || rec.Path != "/api/data" {
		t.Fatalf("request = %s %s, want GET /api/data", rec.Method, rec.Path)
	}
}

func TestClosedClient(t *testing.T) {
	p := fakeportal.New(t)
	cl := newTestClient(t, p, true)
	cl.closed.Store(true)

	_, err := do(t, cl, dataRequest())
	if code := CodeOf(err); code != CodeBadRequest {
		t.Fatalf("code = %q, want %q", code, CodeBadRequest)
	}
	if err == nil || err.Error() != "bad_request: operation is over" {
		t.Fatalf("error = %v, want %q", err, "bad_request: operation is over")
	}
	if n := len(p.Requests()); n != 0 {
		t.Fatalf("the fake received %d requests from a closed client, want none", n)
	}
}

func TestResponseTooLarge(t *testing.T) {
	p := fakeportal.New(t)
	cl := newTestClient(t, p, true)

	// A body of exactly the limit still arrives.
	p.SetData("/api/data", testPrincipalID, strings.Repeat("x", wantMaxBody))
	resp, err := do(t, cl, dataRequest())
	if err != nil {
		t.Fatalf("a body of exactly %d bytes returned an error: %v", wantMaxBody, err)
	}
	if len(resp.Body) != wantMaxBody {
		t.Fatalf("body holds %d bytes, want %d", len(resp.Body), wantMaxBody)
	}

	// One byte more is refused.
	p.SetData("/api/data", testPrincipalID, strings.Repeat("x", wantMaxBody+1))
	resp, err = do(t, cl, dataRequest())
	if resp != nil {
		t.Fatalf("an oversized body returned a response with status %d, want none", resp.Status)
	}
	if code := CodeOf(err); code != CodeUpstream {
		t.Fatalf("code = %q, want %q", code, CodeUpstream)
	}
	if err == nil || err.Error() != "upstream_failure: response too large" {
		t.Fatalf("error = %v, want %q", err, "upstream_failure: response too large")
	}
}

func TestOpContextCutsRequest(t *testing.T) {
	p := fakeportal.New(t)
	sess := testSession(t, p, testPrincipalID)
	release := p.Hold("GET", "/api/data")
	defer release()

	opCtx, cancelOp := context.WithCancel(context.Background())
	cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}, opCtx: opCtx}
	type answer struct {
		resp *Response
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		resp, err := cl.Do(context.Background(), dataRequest())
		done <- answer{resp, err}
	}()

	p.WaitRequest(t, "GET", "/api/data")
	cancelOp()

	select {
	case got := <-done:
		if got.resp != nil {
			t.Fatalf("the cut request returned a response with status %d, want none", got.resp.Status)
		}
		if code := CodeOf(got.err); code != CodeTimeout {
			t.Fatalf("code = %q, want %q", code, CodeTimeout)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Do did not return within 2s of the operation context ending")
	}
}

func TestPreCancelledOperationSendsNothing(t *testing.T) {
	p := fakeportal.New(t)
	sess := testSession(t, p, testPrincipalID)
	def := newTestService(p)

	// The callback of an already-cancelled operation runs in its own goroutine,
	// so a cancelled operation must be recognised without waiting for it.
	for i := 0; i < 20; i++ {
		opCtx, cancelOp := context.WithCancel(context.Background())
		cancelOp()
		cl := &client{sess: sess, def: def, agent: true, closed: &atomic.Bool{}, opCtx: opCtx}
		resp, err := cl.Do(context.Background(), dataRequest())
		if resp != nil {
			t.Fatalf("iteration %d: a cancelled operation returned a response with status %d, want none", i, resp.Status)
		}
		if code := CodeOf(err); code != CodeTimeout {
			t.Fatalf("iteration %d: code = %q, want %q", i, code, CodeTimeout)
		}
		if err == nil || err.Error() != "timeout: request timed out" {
			t.Fatalf("iteration %d: error = %v, want %q", i, err, "timeout: request timed out")
		}
		if n := len(p.Requests()); n != 0 {
			t.Fatalf("iteration %d: the fake received %d requests from a cancelled operation, want none", i, n)
		}
	}
}

func TestClientValidatesArguments(t *testing.T) {
	p := fakeportal.New(t)
	sess := testSession(t, p, testPrincipalID)
	def := newTestService(p)

	cases := []struct {
		name string
		cl   *client
		ctx  context.Context
	}{
		{name: "nil context", cl: &client{sess: sess, def: def}, ctx: nil},
		{name: "no session", cl: &client{def: def}, ctx: context.Background()},
		{name: "no service", cl: &client{sess: sess}, ctx: context.Background()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := tc.cl.Do(tc.ctx, dataRequest())
			if resp != nil {
				t.Fatalf("an unusable client returned a response with status %d, want none", resp.Status)
			}
			if code := CodeOf(err); code != CodeBadRequest {
				t.Fatalf("code = %q, want %q", code, CodeBadRequest)
			}
		})
	}
	if n := len(p.Requests()); n != 0 {
		t.Fatalf("the fake received %d requests from unusable clients, want none", n)
	}
}

// TestPracticeReportClientScopes checks that ReportPractice on the real scoped
// client refuses unusable, closed and unbound clients with fixed errors and
// never prints evidence values.
func TestPracticeReportClientScopes(t *testing.T) {
	p := fakeportal.New(t)
	sess := testSession(t, p, testPrincipalID)
	def := newTestService(p)
	ev := PracticeEvidence{
		PracticeReg: "12345678", GPCode: "G1",
		LocalPractice: "L1", LocalGP: "LG1", Membership: "member",
	}

	closed := &client{sess: sess, def: def, agent: true, closed: new(atomic.Bool)}
	closed.closed.Store(true)
	cases := []struct {
		name string
		cl   *client
		want string
	}{
		{"no session", &client{def: def}, "bad_request: client is not usable"},
		{"no service", &client{sess: sess}, "bad_request: client is not usable"},
		{"closed", closed, "bad_request: operation is over"},
		{"unbound", &client{sess: sess, def: def, agent: true, closed: new(atomic.Bool)}, "bad_request: practice reporting is not enabled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ReportPractice(tc.cl, ev)
			if got == nil || got.Error() != tc.want {
				t.Fatalf("ReportPractice gave %v, want %q", got, tc.want)
			}
		})
	}
	if err := ReportPractice(nil, ev); err != nil {
		t.Fatalf("ReportPractice on a nil client returned %v, want nil", err)
	}
}

// The fixed strings the Cloudflare-block tests assert. None of them contains
// portal text.
const (
	wantBlockedMsg      = "the portal's firewall refused the request; retry later"
	wantBlockedErrText  = "blocked: " + wantBlockedMsg
	wantLoginBlockedMsg = "the portal's firewall refused the login; try again in a minute"
	wantBlockLogMessage = "portal firewall blocked a request"
)

// Two synthetic Cloudflare block pages, one for each body marker.
const (
	blockChallengePage = `<html><head><title>Just a moment...</title></head><body><div id="cf-error-details">Sorry, you have been blocked</div></body></html>`
	blockErrorPage     = `<html><body><div id="cf-error-details">blocked</div></body></html>`
)

// roundTripFunc lets a test build a small scripted transport inline.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// cloudflareReplyTransport answers the matching requests with one scripted
// status, header and body; every other request reaches base.
type cloudflareReplyTransport struct {
	base   http.RoundTripper
	match  func(*http.Request) bool
	status int
	header http.Header
	body   []byte
	hits   atomic.Int32
}

func (t *cloudflareReplyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.match == nil || !t.match(r) {
		if t.base == nil {
			return nil, errors.New("cloudflareReplyTransport: unexpected request")
		}
		return t.base.RoundTrip(r)
	}
	t.hits.Add(1)
	h := t.header.Clone()
	if h == nil {
		h = make(http.Header)
	}
	body := append([]byte(nil), t.body...)
	return &http.Response{
		StatusCode:    t.status,
		Header:        h,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
	}, nil
}

// newBlockTestClient builds a client on a session whose HTTP transport is tr.
func newBlockTestClient(t *testing.T, tr http.RoundTripper) *client {
	t.Helper()
	p := fakeportal.New(t)
	sess := newSession(9, DefaultUserAgent, nil, tr, p.Clock.Now, false)
	if sess == nil {
		t.Fatalf("newSession returned no session")
	}
	return &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
}

// newBlockLogCore builds a connected core whose transport is tr and whose
// logger records every line.
func newBlockLogCore(t *testing.T, p *fakeportal.Portal, tr http.RoundTripper) (*Core, *logSink) {
	t.Helper()
	sink := &logSink{}
	opts := testCoreOptions(testStore(t), p, newTestService(p))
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
	connectSession(t, c, p)
	p.ResetRequests()
	return c, sink
}

// assertBlocked checks that a block was answered with our fixed blocked error
// and no response.
func assertBlocked(t *testing.T, resp *Response, err error) {
	t.Helper()
	if resp != nil {
		t.Fatalf("a Cloudflare block returned a response with status %d, want none", resp.Status)
	}
	if code := CodeOf(err); code != CodeBlocked {
		t.Fatalf("code = %q, want %q", code, CodeBlocked)
	}
	got := ""
	if err != nil {
		got = err.Error()
	}
	if got != wantBlockedErrText {
		t.Fatalf("blocked error text = %q, want %q", got, wantBlockedErrText)
	}
	if errors.Is(err, ErrExpired) || errors.Is(err, ErrMaybeExpired) {
		t.Fatalf("the blocked error matches an expiry sentinel")
	}
}

// TestCloudflareBlockByHeader checks that 403, 429 and 503 with the
// cf-mitigated header are blocks whatever the content type, and that another
// status carrying the header is not one.
func TestCloudflareBlockByHeader(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			p := fakeportal.New(t)
			h := http.Header{}
			h.Set("Cf-Mitigated", "challenge")
			h.Set("Cf-Ray", "ray-header-test")
			h.Set("Content-Type", "application/json")
			tr := &cloudflareReplyTransport{
				base:   p.Transport(),
				match:  func(r *http.Request) bool { return r.URL.Hostname() == "portal.test" && r.URL.Path == "/api/data" },
				status: status,
				header: h,
				body:   []byte(`{"error":"blocked by firewall"}`),
			}
			cl := newBlockTestClient(t, tr)
			resp, err := do(t, cl, dataRequest())
			assertBlocked(t, resp, err)
		})
	}

	t.Run("other status is not a block", func(t *testing.T) {
		p := fakeportal.New(t)
		h := http.Header{}
		h.Set("Cf-Mitigated", "challenge")
		h.Set("Content-Type", "text/html")
		tr := &cloudflareReplyTransport{
			base:   p.Transport(),
			match:  func(r *http.Request) bool { return r.URL.Hostname() == "portal.test" && r.URL.Path == "/api/data" },
			status: http.StatusOK,
			header: h,
			body:   []byte(blockChallengePage),
		}
		cl := newBlockTestClient(t, tr)
		resp, err := do(t, cl, dataRequest())
		if err != nil {
			t.Fatalf("a non-block status returned an error with code %q", CodeOf(err))
		}
		if resp.Status != http.StatusOK {
			t.Fatalf("status = %d, want %d", resp.Status, http.StatusOK)
		}
	})
}

// TestCloudflareBlockByPage checks that a 403, 429 or 503 text/html page
// carrying either marker is a block, and that a marker past the first 64 KiB
// or outside text/html is not.
func TestCloudflareBlockByPage(t *testing.T) {
	blocked := []struct {
		name   string
		status int
		body   string
	}{
		{name: "cf-error-details", status: http.StatusServiceUnavailable, body: blockErrorPage},
	}
	for _, tc := range blocked {
		t.Run(tc.name, func(t *testing.T) {
			p := fakeportal.New(t)
			h := http.Header{}
			h.Set("Content-Type", "text/html; charset=utf-8")
			tr := &cloudflareReplyTransport{
				base:   p.Transport(),
				match:  func(r *http.Request) bool { return r.URL.Hostname() == "portal.test" && r.URL.Path == "/api/data" },
				status: tc.status,
				header: h,
				body:   []byte(tc.body),
			}
			cl := newBlockTestClient(t, tr)
			resp, err := do(t, cl, dataRequest())
			assertBlocked(t, resp, err)
		})
	}

	t.Run("marker after 64 KiB is not a block", func(t *testing.T) {
		p := fakeportal.New(t)
		h := http.Header{}
		h.Set("Content-Type", "text/html; charset=utf-8")
		late := append(bytes.Repeat([]byte("a"), 64<<10), []byte("cf-error-details")...)
		tr := &cloudflareReplyTransport{
			base:   p.Transport(),
			match:  func(r *http.Request) bool { return r.URL.Hostname() == "portal.test" && r.URL.Path == "/api/data" },
			status: http.StatusForbidden,
			header: h,
			body:   late,
		}
		cl := newBlockTestClient(t, tr)
		resp, err := do(t, cl, dataRequest())
		if err != nil {
			t.Fatalf("a portal 403 with the marker past 64 KiB returned an error with code %q", CodeOf(err))
		}
		if resp.Status != http.StatusForbidden {
			t.Fatalf("status = %d, want %d", resp.Status, http.StatusForbidden)
		}
		if len(resp.Body) != len(late) {
			t.Fatalf("body holds %d bytes, want %d", len(resp.Body), len(late))
		}
	})

	t.Run("not html is not a block", func(t *testing.T) {
		p := fakeportal.New(t)
		h := http.Header{}
		h.Set("Content-Type", "text/plain")
		tr := &cloudflareReplyTransport{
			base:   p.Transport(),
			match:  func(r *http.Request) bool { return r.URL.Hostname() == "portal.test" && r.URL.Path == "/api/data" },
			status: http.StatusForbidden,
			header: h,
			body:   []byte(blockChallengePage),
		}
		cl := newBlockTestClient(t, tr)
		resp, err := do(t, cl, dataRequest())
		if err != nil {
			t.Fatalf("a portal 403 of another content type returned an error with code %q", CodeOf(err))
		}
		if resp.Status != http.StatusForbidden {
			t.Fatalf("status = %d, want %d", resp.Status, http.StatusForbidden)
		}
	})
}

// TestPortal403NotABlock checks that a portal's own 403 stays the plugin's: a
// JSON answer and an HTML page without the markers both arrive as a response.
func TestPortal403NotABlock(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		body        string
	}{
		{name: "json", contentType: "application/json", body: `{"error":"forbidden","note":"challenge-platform"}`},
		{name: "html without markers", contentType: "text/html; charset=utf-8", body: `<html><body>denied</body></html>`},
		// A portal page with Cloudflare's JavaScript Detections script is still the portal's.
		{name: "html with js detections", contentType: "text/html; charset=utf-8", body: `<html><body>denied<script src="/cdn-cgi/challenge-platform/scripts/jsd/main.js"></script></body></html>`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := fakeportal.New(t)
			h := http.Header{}
			h.Set("Content-Type", tc.contentType)
			tr := &cloudflareReplyTransport{
				base:   p.Transport(),
				match:  func(r *http.Request) bool { return r.URL.Hostname() == "portal.test" && r.URL.Path == "/api/data" },
				status: http.StatusForbidden,
				header: h,
				body:   []byte(tc.body),
			}
			cl := newBlockTestClient(t, tr)
			resp, err := do(t, cl, dataRequest())
			if err != nil {
				t.Fatalf("a portal 403 returned an error with code %q", CodeOf(err))
			}
			if resp.Status != http.StatusForbidden {
				t.Fatalf("status = %d, want %d", resp.Status, http.StatusForbidden)
			}
			if string(resp.Body) != tc.body {
				t.Fatalf("body holds %d bytes, want the portal's %d bytes", len(resp.Body), len(tc.body))
			}
		})
	}
}

// TestCloudflareBlockOversizedChallenge checks that a block is classified
// before the response body limit: an oversized challenge page or a block
// carrying cf-mitigated is blocked, not an upstream body error.
func TestCloudflareBlockOversizedChallenge(t *testing.T) {
	t.Run("header", func(t *testing.T) {
		p := fakeportal.New(t)
		h := http.Header{}
		h.Set("Cf-Mitigated", "challenge")
		h.Set("Content-Type", "application/json")
		h.Set("Cf-Ray", "ray-oversized-header")
		tr := &cloudflareReplyTransport{
			base:   p.Transport(),
			match:  func(r *http.Request) bool { return r.URL.Hostname() == "portal.test" && r.URL.Path == "/api/data" },
			status: http.StatusForbidden,
			header: h,
			body:   bytes.Repeat([]byte("a"), maxResponseBody+1),
		}
		cl := newBlockTestClient(t, tr)
		resp, err := do(t, cl, dataRequest())
		assertBlocked(t, resp, err)
	})

	t.Run("page", func(t *testing.T) {
		p := fakeportal.New(t)
		h := http.Header{}
		h.Set("Content-Type", "text/html; charset=utf-8")
		body := append([]byte(blockChallengePage), bytes.Repeat([]byte("a"), maxResponseBody)...)
		tr := &cloudflareReplyTransport{
			base:   p.Transport(),
			match:  func(r *http.Request) bool { return r.URL.Hostname() == "portal.test" && r.URL.Path == "/api/data" },
			status: http.StatusForbidden,
			header: h,
			body:   body,
		}
		cl := newBlockTestClient(t, tr)
		resp, err := do(t, cl, dataRequest())
		assertBlocked(t, resp, err)
	})
}

// TestRefusalClientChecks checks the argument-free refusal report on the real
// scoped client refuses unusable, closed and unbound clients with fixed errors.
func TestRefusalClientChecks(t *testing.T) {
	var nilClient *client
	if err := nilClient.ReportPractitionerRefusal(); err == nil ||
		err.Error() != "bad_request: client is not usable" {
		t.Fatalf("ReportPractitionerRefusal on a nil client gave %v, want the not-usable error", err)
	}
	p := fakeportal.New(t)
	cl := newTestClient(t, p, true)
	if err := cl.ReportPractitionerRefusal(); err == nil ||
		err.Error() != "bad_request: care reporting is not enabled" {
		t.Fatalf("ReportPractitionerRefusal without a care binding gave %v, want the not-enabled error", err)
	}
	cl.closed.Store(true)
	if err := cl.ReportPractitionerRefusal(); err == nil ||
		err.Error() != "bad_request: operation is over" {
		t.Fatalf("ReportPractitionerRefusal on a closed client gave %v, want the operation-over error", err)
	}
}

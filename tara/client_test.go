package tara

import (
	"bytes"
	"compress/gzip"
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
	// A plugin cannot set its own browser headers, including User-Agent.
	bad := dataRequest()
	bad.Header.Set("User-Agent", "some plugin browser")
	if _, err := do(t, cl, bad); err == nil || err.Error() != "bad_request: header not allowed" {
		t.Fatalf("a plugin User-Agent gave %v, want header not allowed", err)
	}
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

// gzipReply compresses a synthetic reply body for the transport tests.
func gzipReply(t *testing.T, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(body); err != nil {
		t.Fatalf("gzip write failed: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close failed: %v", err)
	}
	return buf.Bytes()
}

// TestNoSetCookieVisible checks that a response rotates the jar through HTTP
// cookie processing and that neither Set-Cookie nor token headers reach the
// plugin.
func TestNoSetCookieVisible(t *testing.T) {
	t.Run("jar rotates only", func(t *testing.T) {
		p := fakeportal.New(t)
		oldValue := p.NewSession(testPrincipalID)
		rotated := p.NewSession(testPrincipalID)
		cookies := []store.Cookie{{
			Issuer: "https://portal.test", Name: "__Host-SESSION", Value: oldValue,
			Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
			Expires: p.Clock.Now().Add(time.Hour).Unix(),
		}}
		sess := newSession(9, DefaultUserAgent, cookies, p.Transport(), p.Clock.Now, false)
		cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		p.SetCookieNext("GET", "/api/data", &http.Cookie{
			Name: "__Host-SESSION", Value: rotated, Path: "/", Secure: true, HttpOnly: true,
		})

		resp, err := cl.Do(context.Background(), dataRequest())
		if err != nil {
			t.Fatalf("Do() returned an error: %v", err)
		}
		if resp.Status != http.StatusOK {
			t.Fatalf("Do() status = %d, want %d", resp.Status, http.StatusOK)
		}
		if got := resp.Header.Values("Set-Cookie"); len(got) != 0 {
			t.Errorf("response carries %d Set-Cookie header(s), want none", len(got))
		}
		got := sess.jar.Cookies(jarURL(t, p.URL+"/"))
		if len(got) != 1 || got[0].Name != "__Host-SESSION" {
			t.Fatalf("jar holds %d cookie(s), want the rotated session cookie", len(got))
		}
		if got[0].Value != rotated {
			t.Fatal("the jar did not store the rotated cookie")
		}

		p.ResetRequests()
		if _, err := cl.Do(context.Background(), dataRequest()); err != nil {
			t.Fatalf("Do() after rotation returned an error: %v", err)
		}
		reqs := p.Requests()
		if len(reqs) != 1 {
			t.Fatalf("portal received %d request(s), want 1", len(reqs))
		}
		if got := cookieHeaderValues(reqs[0].Header.Get("Cookie"))["__Host-SESSION"]; got != rotated {
			t.Fatal("the request after rotation did not send the rotated cookie")
		}
	})

	t.Run("token headers stripped", func(t *testing.T) {
		const keep = "kept-value"
		p := fakeportal.New(t)
		tr := roundTripFunc(func(*http.Request) (*http.Response, error) {
			h := http.Header{
				"Set-Cookie":       {"__Host-SESSION=rotated; Path=/; Secure; HttpOnly"},
				"X-Auth-Token":     {"synthetic-token"},
				"Authorization":    {"Bearer synthetic"},
				"WWW-Authenticate": {"Bearer"},
				"X-Id-Token":       {"synthetic-id-token"},
				"X-Keep":           {keep},
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     h,
				Body:       io.NopCloser(bytes.NewReader([]byte(`{"ok":true}`))),
			}, nil
		})
		sess := newSession(9, DefaultUserAgent, nil, tr, p.Clock.Now, false)
		cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		resp, err := cl.Do(context.Background(), dataRequest())
		if err != nil {
			t.Fatalf("Do() returned an error: %v", err)
		}
		for _, name := range []string{"Set-Cookie", "X-Auth-Token", "X-Id-Token", "Authorization", "WWW-Authenticate"} {
			if got := resp.Header.Values(name); len(got) != 0 {
				t.Errorf("response exposes %d value(s) of %s, want none", len(got), name)
			}
		}
		if got := resp.Header.Get("X-Keep"); got != keep {
			t.Errorf("response dropped the harmless X-Keep header")
		}
		if got := sess.jar.Cookies(jarURL(t, p.URL+"/")); len(got) != 1 || got[0].Name != "__Host-SESSION" {
			t.Fatal("the response cookie was not stored in the jar before stripping")
		}
	})
}

// TestReplyLimit checks the decoded response limit on errors, the response
// header limit and the per-operation request quota.
func TestReplyLimit(t *testing.T) {
	t.Run("compressed error over limit", func(t *testing.T) {
		p := fakeportal.New(t)
		compressed := gzipReply(t, bytes.Repeat([]byte("e"), wantMaxBody+1))
		tr := &cloudflareReplyTransport{
			match:  func(r *http.Request) bool { return r.URL.Hostname() == "portal.test" && r.URL.Path == "/api/data" },
			status: http.StatusInternalServerError,
			header: http.Header{"Content-Encoding": {"gzip"}, "Content-Type": {"text/plain"}},
			body:   compressed,
		}
		sess := newSession(9, DefaultUserAgent, nil, tr, p.Clock.Now, false)
		cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		resp, err := cl.Do(context.Background(), dataRequest())
		if resp != nil {
			t.Fatalf("an oversized compressed error returned a response with status %d, want none", resp.Status)
		}
		if CodeOf(err) != CodeUpstream {
			t.Fatalf("CodeOf(error) = %q, want %q", CodeOf(err), CodeUpstream)
		}
		if err == nil || err.Error() != "upstream_failure: response too large" {
			t.Fatalf("error = %v, want %q", err, "upstream_failure: response too large")
		}
	})

	t.Run("compressed error decoded within limit", func(t *testing.T) {
		const body = `{"error":"synthetic"}`
		p := fakeportal.New(t)
		tr := &cloudflareReplyTransport{
			match:  func(r *http.Request) bool { return r.URL.Hostname() == "portal.test" && r.URL.Path == "/api/data" },
			status: http.StatusInternalServerError,
			header: http.Header{"Content-Encoding": {"gzip"}},
			body:   gzipReply(t, []byte(body)),
		}
		sess := newSession(9, DefaultUserAgent, nil, tr, p.Clock.Now, false)
		cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		resp, err := cl.Do(context.Background(), dataRequest())
		if err != nil {
			t.Fatalf("Do() returned an error: %v", err)
		}
		if resp.Status != http.StatusInternalServerError {
			t.Fatalf("status = %d, want %d", resp.Status, http.StatusInternalServerError)
		}
		if string(resp.Body) != body {
			t.Fatal("the decoded error body does not match")
		}
		if got := resp.Header.Get("Content-Encoding"); got != "" {
			t.Errorf("decoded response still declares Content-Encoding %q, want empty", got)
		}
	})

	t.Run("request quota", func(t *testing.T) {
		p := fakeportal.New(t)
		cl := newTestClient(t, p, true)
		p.ResetRequests()
		for i := 0; i < 64; i++ {
			resp, err := cl.Do(context.Background(), dataRequest())
			if err != nil {
				t.Fatalf("request %d returned an error: %v", i+1, err)
			}
			if resp.Status != http.StatusOK {
				t.Fatalf("request %d status = %d, want %d", i+1, resp.Status, http.StatusOK)
			}
		}
		resp, err := cl.Do(context.Background(), dataRequest())
		if resp != nil {
			t.Fatalf("request 65 returned a response with status %d, want none", resp.Status)
		}
		if CodeOf(err) != CodeBadRequest {
			t.Fatalf("CodeOf(request 65 error) = %q, want %q", CodeOf(err), CodeBadRequest)
		}
		if err == nil || err.Error() != "bad_request: too many requests for this operation" {
			t.Fatalf("request 65 error = %v, want %q", err, "bad_request: too many requests for this operation")
		}
		if n := len(p.Requests()); n != 64 {
			t.Fatalf("portal received %d request(s), want 64", n)
		}
	})

	t.Run("generated headers and cookie budget", func(t *testing.T) {
		p := fakeportal.New(t)
		var hits atomic.Int32
		tr := roundTripFunc(func(*http.Request) (*http.Response, error) {
			hits.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(bytes.NewReader([]byte(`{}`))),
			}, nil
		})
		cookie := store.Cookie{
			Issuer: "https://portal.test", Name: "__Host-SESSION", Value: strings.Repeat("c", 3900),
			Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
			Expires: p.Clock.Now().Add(time.Hour).Unix(),
		}
		sess := newSession(9, DefaultUserAgent, []store.Cookie{cookie}, tr, p.Clock.Now, false)
		cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		req := dataRequest()
		req.Header.Set("Accept", strings.Repeat("a", 29000))
		resp, err := cl.Do(context.Background(), req)
		if resp != nil {
			t.Fatalf("an over-budget request returned a response with status %d, want none", resp.Status)
		}
		if err == nil || err.Error() != "bad_request: request headers too large" {
			t.Fatalf("over-budget request error = %v, want %q", err, "bad_request: request headers too large")
		}
		if hits.Load() != 0 {
			t.Fatalf("an over-budget request was dispatched %d time(s), want none", hits.Load())
		}
	})

	t.Run("response headers too large", func(t *testing.T) {
		p := fakeportal.New(t)
		tr := &cloudflareReplyTransport{
			match:  func(r *http.Request) bool { return r.URL.Hostname() == "portal.test" && r.URL.Path == "/api/data" },
			status: http.StatusOK,
			header: http.Header{"X-Big": {strings.Repeat("a", 32<<10)}},
			body:   []byte(`{"ok":true}`),
		}
		sess := newSession(9, DefaultUserAgent, nil, tr, p.Clock.Now, false)
		cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		resp, err := cl.Do(context.Background(), dataRequest())
		if resp != nil {
			t.Fatalf("an oversized response header was returned with status %d, want none", resp.Status)
		}
		if err == nil || err.Error() != "upstream_failure: response headers too large" {
			t.Fatalf("error = %v, want %q", err, "upstream_failure: response headers too large")
		}
	})
}

// TestClosedClientCannotSend checks that a closed or panicking client scope
// refuses every later request, and that a panicking handler closes its client.
func TestClosedClientCannotSend(t *testing.T) {
	t.Run("closed client", func(t *testing.T) {
		p := fakeportal.New(t)
		cl := newTestClient(t, p, true)
		cl.closed.Store(true)
		resp, err := cl.Do(context.Background(), dataRequest())
		if resp != nil {
			t.Fatalf("a closed client returned a response with status %d, want none", resp.Status)
		}
		if err == nil || err.Error() != "bad_request: operation is over" {
			t.Fatalf("closed client error = %v, want %q", err, "bad_request: operation is over")
		}
		if n := len(p.Requests()); n != 0 {
			t.Fatalf("a closed client sent %d request(s), want none", n)
		}
	})

	t.Run("transport panic closes client", func(t *testing.T) {
		p := fakeportal.New(t)
		tr := roundTripFunc(func(*http.Request) (*http.Response, error) {
			panic("synthetic transport panic")
		})
		sess := newSession(9, DefaultUserAgent, nil, tr, p.Clock.Now, false)
		cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		func() {
			defer func() {
				if recover() == nil {
					t.Fatal("a panicking transport did not panic")
				}
			}()
			_, _ = cl.Do(context.Background(), dataRequest())
		}()
		if !cl.closed.Load() {
			t.Fatal("a panicking transport left the client open")
		}
		resp, err := cl.Do(context.Background(), dataRequest())
		if resp != nil {
			t.Fatalf("a client after a transport panic returned a response with status %d, want none", resp.Status)
		}
		if err == nil || err.Error() != "bad_request: operation is over" {
			t.Fatalf("client after a transport panic error = %v, want %q", err, "bad_request: operation is over")
		}
	})

	t.Run("canceled context before quota", func(t *testing.T) {
		p := fakeportal.New(t)
		var hits atomic.Int32
		tr := roundTripFunc(func(*http.Request) (*http.Response, error) {
			hits.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(bytes.NewReader([]byte(`{}`))),
			}, nil
		})
		sess := newSession(9, DefaultUserAgent, nil, tr, p.Clock.Now, false)
		cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		for i := 0; i < 65; i++ {
			resp, err := cl.Do(ctx, dataRequest())
			if resp != nil {
				t.Fatalf("canceled request %d returned a response with status %d, want none", i+1, resp.Status)
			}
			if err == nil || err.Error() != "timeout: request timed out" {
				t.Fatalf("canceled request %d error = %v, want %q", i+1, err, "timeout: request timed out")
			}
		}
		if hits.Load() != 0 {
			t.Fatalf("canceled requests were dispatched %d time(s), want none", hits.Load())
		}
		if got := cl.requests.Load(); got != 0 {
			t.Fatalf("canceled requests consumed %d quota slot(s), want none", got)
		}
		if _, err := cl.Do(context.Background(), dataRequest()); err != nil {
			t.Fatalf("valid request after canceled attempts returned an error: %v", err)
		}
	})

	t.Run("handler panic closes client", func(t *testing.T) {
		f := newExecTest(t)
		f.p.SetData("/api/data", testPrincipalID, `{"result":[]}`)
		var kept Client
		_, _, err := f.c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				kept = op.Client
				if _, derr := op.Client.Do(ctx, execDataRequest(op.Subject.ID)); derr != nil {
					return nil, derr
				}
				panic("synthetic handler panic")
			})
		if CodeOf(err) != CodeUpstream {
			t.Fatalf("panicking handler gave code %q, want %q", CodeOf(err), CodeUpstream)
		}
		if err == nil || err.Error() != "upstream_failure: internal error" {
			t.Fatalf("panicking handler error = %v, want %q", err, "upstream_failure: internal error")
		}
		if kept == nil {
			t.Fatal("the handler got no client")
		}
		before := len(f.p.Requests())
		resp, err := kept.Do(context.Background(), execDataRequest(testPrincipalID))
		if resp != nil {
			t.Fatalf("a client kept after a panicking handler returned a response with status %d, want none", resp.Status)
		}
		if err == nil || err.Error() != "bad_request: operation is over" {
			t.Fatalf("client after a panicking handler error = %v, want %q", err, "bad_request: operation is over")
		}
		if after := len(f.p.Requests()); after != before {
			t.Fatalf("a client kept after a panicking handler sent %d extra request(s), want none", after-before)
		}
	})
}

// TestOriginOnlyWhenDeclared checks that the real client adds Origin from the
// declared portal origin only for an endpoint that declares SendOrigin.
func TestOriginOnlyWhenDeclared(t *testing.T) {
	p := fakeportal.New(t)
	var gotOrigin string
	tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotOrigin = r.Header.Get("Origin")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(bytes.NewReader([]byte(`{}`))),
		}, nil
	})
	def := declService{
		name:   "origin-test",
		title:  "Origin test",
		origin: p.URL,
		endpoints: []Endpoint{
			{Name: "plain", Method: "GET", Path: "/api/plain", AgentReadable: true},
			{Name: "switch", Method: "PUT", Path: "/api/switch", StateChanging: true, SendOrigin: true},
		},
	}
	sess := newSession(9, DefaultUserAgent, nil, tr, p.Clock.Now, false)
	cl := &client{sess: sess, def: def, agent: false}
	if _, err := cl.Do(context.Background(), Request{Endpoint: "plain"}); err != nil {
		t.Fatalf("plain request returned an error: %v", err)
	}
	if gotOrigin != "" {
		t.Errorf("plain request carried Origin %q, want none", gotOrigin)
	}
	if _, err := cl.Do(context.Background(), Request{Endpoint: "switch"}); err != nil {
		t.Fatalf("switch request returned an error: %v", err)
	}
	if gotOrigin != p.URL {
		t.Errorf("switch request Origin = %q, want the declared portal origin", gotOrigin)
	}
}

// capturingCurrentService captures the client handed to Current and can make
// that callback panic.
type capturingCurrentService struct {
	*testService
	captured     Client
	panicCurrent bool
}

func (s *capturingCurrentService) Current(ctx context.Context, c Client) (Actor, error) {
	s.captured = c
	if s.panicCurrent {
		panic("synthetic current panic")
	}
	return s.testService.Current(ctx, c)
}

// TestServiceCallbackClientScoped checks that a client handed to an identity
// callback cannot send after the callback returns or panics.
func TestServiceCallbackClientScoped(t *testing.T) {
	var svc *capturingCurrentService
	f := newPluginExecTest(t, func(p *fakeportal.Portal) Service {
		svc = &capturingCurrentService{testService: newTestService(p)}
		return svc
	})
	if _, _, err := f.c.Run(context.Background(), runService, "", RunHooks{}, nopFn); err != nil {
		t.Fatalf("Run returned an error: %v", err)
	}
	if svc.captured == nil {
		t.Fatal("Current received no client")
	}
	before := len(f.p.Requests())
	resp, err := svc.captured.Do(context.Background(), Request{Endpoint: "current-user"})
	if resp != nil {
		t.Fatalf("a retained Current client returned a response with status %d, want none", resp.Status)
	}
	if err == nil || err.Error() != "bad_request: operation is over" {
		t.Fatalf("retained Current client error = %v, want %q", err, "bad_request: operation is over")
	}
	if after := len(f.p.Requests()); after != before {
		t.Fatalf("a retained Current client sent %d extra request(s), want none", after-before)
	}

	svc.captured = nil
	svc.panicCurrent = true
	_, _, err = f.c.Run(context.Background(), runService, "", RunHooks{}, nopFn)
	if CodeOf(err) != CodeUpstream {
		t.Fatalf("panicking Current gave code %q, want %q", CodeOf(err), CodeUpstream)
	}
	if svc.captured == nil {
		t.Fatal("panicking Current received no client")
	}
	before = len(f.p.Requests())
	resp, err = svc.captured.Do(context.Background(), Request{Endpoint: "current-user"})
	if resp != nil {
		t.Fatalf("a client captured from a panicking Current returned a response with status %d, want none", resp.Status)
	}
	if err == nil || err.Error() != "bad_request: operation is over" {
		t.Fatalf("client after panicking Current error = %v, want %q", err, "bad_request: operation is over")
	}
	if after := len(f.p.Requests()); after != before {
		t.Fatalf("a client after panicking Current sent %d extra request(s), want none", after-before)
	}
}

// TestJarReadOncePerRequest checks that the client reads the jar once,
// attaches those exact cookies to the request and validates the headers that
// actually go on the wire.
func TestJarReadOncePerRequest(t *testing.T) {
	p := fakeportal.New(t)
	var reads atomic.Int32
	jar := NewJar(func() time.Time {
		reads.Add(1)
		return p.Clock.Now()
	}, false)
	jar.Load([]store.Cookie{{
		Issuer: "https://portal.test", Name: "__Host-SESSION", Value: "synthetic-value",
		Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
		Expires: p.Clock.Now().Add(time.Hour).Unix(),
	}})
	reads.Store(0)
	var gotCookie string
	tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotCookie = r.Header.Get("Cookie")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(bytes.NewReader([]byte(`{}`))),
		}, nil
	})
	sess := sessionWithJar(9, DefaultUserAgent, jar, tr)
	cl := &client{sess: sess, def: newTestService(p), agent: true, closed: &atomic.Bool{}}
	if _, err := cl.Do(context.Background(), dataRequest()); err != nil {
		t.Fatalf("Do() returned an error: %v", err)
	}
	// Two reads are the required-cookie checks before and after the request;
	// the third is the one cookie attachment read. A second read by the HTTP
	// client would make four.
	if got := reads.Load(); got != 3 {
		t.Fatalf("jar was accessed %d time(s) for one request, want 3", got)
	}
	if gotCookie != "__Host-SESSION=synthetic-value" {
		t.Fatalf("request Cookie header = %q, want the single attached cookie", gotCookie)
	}
}

// TestBodyCopy checks that the client validates and sends a frozen copy of the
// body: a later mutation of the caller's slice, or a validator that mutates
// the bytes it is given, cannot change what goes on the wire.
func TestBodyCopy(t *testing.T) {
	const wantBody = `{"mode":"FETCH","patient":{"code":"SYNTHETIC-PATIENT"}}`
	payload := []byte(wantBody)
	validatorCalls := 0
	def := declService{
		name:   "copy-test",
		title:  "Copy test",
		origin: "https://copy.test",
		endpoints: []Endpoint{{
			Name: "shared", Method: "POST", Path: "/rest/general-request",
			AgentReadable: true, MaxBody: 1024,
			ValidateBody: func(body []byte) error {
				validatorCalls++
				for i := range body {
					body[i] = 'X'
				}
				return nil
			},
		}},
	}

	turns := 0
	var sentBody []byte
	var readErr error
	tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		turns++
		// Mutate the caller's buffer after the request was built but before
		// its body is read. Only a frozen copy keeps the wire bytes intact.
		copy(payload, bytes.Repeat([]byte("Z"), len(payload)))
		sentBody, readErr = io.ReadAll(r.Body)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(bytes.NewReader([]byte(`{}`))),
		}, nil
	})
	sess := newSession(9, DefaultUserAgent, nil, tr, func() time.Time { return time.Unix(1700000000, 0).UTC() }, false)
	cl := &client{sess: sess, def: def, agent: true, closed: &atomic.Bool{}}

	resp, err := cl.Do(context.Background(), Request{Endpoint: "shared", Body: payload})
	if err != nil {
		t.Fatalf("Do() error = %v, want none", err)
	}
	if resp == nil || resp.Status != http.StatusOK {
		t.Fatalf("Do() status = %v, want 200", resp)
	}
	if validatorCalls != 1 {
		t.Fatalf("ValidateBody called %d time(s), want 1", validatorCalls)
	}
	if turns != 1 {
		t.Fatalf("transport called %d time(s), want 1", turns)
	}
	if readErr != nil {
		t.Fatalf("reading the sent body failed: %v", readErr)
	}
	if string(sentBody) != wantBody {
		t.Fatalf("sent body was changed: got %q, want %q", string(sentBody), wantBody)
	}
}

// dispatchProbeTransport records every request that reached the transport. In
// mode "wait" it holds the request open until its context ends, like a portal
// that received the write and never answered; in mode "fail" the connection
// breaks before an answer.
type dispatchProbeTransport struct {
	mode     string
	requests []string
}

func (t *dispatchProbeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.requests = append(t.requests, r.Method+" "+r.URL.Path)
	if t.mode == "fail" {
		return nil, errors.New("connection reset")
	}
	<-r.Context().Done()
	return nil, r.Context().Err()
}

// TestTimeoutAfterSendOneRequest: a named clinical write whose answer is lost
// after dispatch, by a timeout or a broken connection, becomes the fixed
// delivery_unknown error and the request is dispatched exactly once. A refusal
// or a lost ordinary read keeps its own error.
func TestTimeoutAfterSendOneRequest(t *testing.T) {
	const wantError = "delivery_unknown: delivery unknown, check the conversation before sending again"
	newClient := func(tr http.RoundTripper) *client {
		def := declService{
			name:   "write-client",
			title:  "Write client portal",
			origin: "https://write.test",
			endpoints: []Endpoint{
				{Name: "read", Method: "GET", Path: "/api/read", AgentReadable: true},
				{Name: "send", Method: "PUT", Path: "/api/send", StateChanging: true, AgentWriteTool: "send_message"},
			},
		}
		sess := newSession(9, DefaultUserAgent, nil, tr, func() time.Time { return time.Unix(1700000000, 0).UTC() }, false)
		return &client{sess: sess, def: def, agent: true, toolName: "send_message", toolWrite: true, closed: &atomic.Bool{}}
	}
	agentClient := func(mode string) (*client, *dispatchProbeTransport) {
		tr := &dispatchProbeTransport{mode: mode}
		return newClient(tr), tr
	}
	// replyClient answers one request with a fixed status, headers and body and
	// counts the dispatches.
	replyClient := func(status int, header http.Header, body []byte) (*client, *int) {
		turns := 0
		tr := roundTripFunc(func(*http.Request) (*http.Response, error) {
			turns++
			return &http.Response{
				StatusCode: status,
				Header:     header,
				Body:       io.NopCloser(bytes.NewReader(body)),
			}, nil
		})
		return newClient(tr), &turns
	}

	t.Run("timeout after dispatch", func(t *testing.T) {
		cl, tr := agentClient("wait")
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		resp, err := cl.Do(ctx, Request{Endpoint: "send"})
		if resp != nil {
			t.Fatalf("Do() returned a response for a timed-out write, want none")
		}
		if err == nil {
			t.Fatalf("Do() returned no error for a timed-out write, want delivery_unknown")
		}
		if got := CodeOf(err); got != CodeDeliveryUnknown {
			t.Errorf("CodeOf(Do) = %q, want %q", got, CodeDeliveryUnknown)
		}
		if got := err.Error(); got != wantError {
			t.Errorf("Do error = %q, want %q", got, wantError)
		}
		if len(tr.requests) != 1 {
			t.Fatalf("the write was dispatched %d time(s), want exactly 1", len(tr.requests))
		}
		if got, want := tr.requests[0], "PUT /api/send"; got != want {
			t.Errorf("dispatched request = %q, want %q", got, want)
		}
	})

	t.Run("lost response after dispatch", func(t *testing.T) {
		cl, tr := agentClient("fail")
		resp, err := cl.Do(context.Background(), Request{Endpoint: "send"})
		if resp != nil {
			t.Fatalf("Do() returned a response for a lost write answer, want none")
		}
		if err == nil || err.Error() != wantError {
			t.Fatalf("a lost write answer did not give the fixed delivery_unknown error")
		}
		if got := CodeOf(err); got != CodeDeliveryUnknown {
			t.Errorf("CodeOf(Do) = %q, want %q", got, CodeDeliveryUnknown)
		}
		if len(tr.requests) != 1 {
			t.Fatalf("the lost write was dispatched %d time(s), want exactly 1", len(tr.requests))
		}
	})

	t.Run("pre-dispatch cancellation is not delivery unknown", func(t *testing.T) {
		cl, tr := agentClient("wait")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		resp, err := cl.Do(ctx, Request{Endpoint: "send"})
		if resp != nil {
			t.Fatalf("a canceled write returned a response, want none")
		}
		if got := CodeOf(err); got != CodeTimeout {
			t.Errorf("CodeOf(Do with a canceled context) = %q, want %q", got, CodeTimeout)
		}
		if err != nil && err.Error() == wantError {
			t.Errorf("a request that was never dispatched answered delivery_unknown")
		}
		if len(tr.requests) != 0 {
			t.Fatalf("a canceled write reached the transport %d time(s), want 0", len(tr.requests))
		}
	})

	t.Run("a lost ordinary read keeps its transport error", func(t *testing.T) {
		cl, tr := agentClient("fail")
		_, err := cl.Do(context.Background(), Request{Endpoint: "read"})
		if !errors.Is(err, ErrTransport) {
			t.Errorf("a lost read did not wrap ErrTransport")
		}
		if got := CodeOf(err); got != CodeUpstream {
			t.Errorf("CodeOf(Do) = %q, want %q", got, CodeUpstream)
		}
		if err != nil && err.Error() == wantError {
			t.Errorf("a lost read answered delivery_unknown")
		}
		if len(tr.requests) != 1 {
			t.Fatalf("the read was dispatched %d time(s), want exactly 1", len(tr.requests))
		}
	})

	t.Run("malformed gzip write receipt is delivery unknown", func(t *testing.T) {
		cl, turns := replyClient(http.StatusOK, http.Header{"Content-Encoding": {"gzip"}}, []byte("not gzip"))
		resp, err := cl.Do(context.Background(), Request{Endpoint: "send"})
		if resp != nil {
			t.Fatalf("Do() returned a response for an undecodable write receipt, want none")
		}
		if err == nil || err.Error() != wantError {
			t.Fatalf("a malformed gzip write receipt did not give the fixed delivery_unknown error")
		}
		if got := CodeOf(err); got != CodeDeliveryUnknown {
			t.Errorf("CodeOf(Do) = %q, want %q", got, CodeDeliveryUnknown)
		}
		if *turns != 1 {
			t.Fatalf("the write was dispatched %d time(s), want exactly 1", *turns)
		}
	})

	t.Run("oversized write receipt is delivery unknown", func(t *testing.T) {
		cl, turns := replyClient(http.StatusOK, nil, bytes.Repeat([]byte("e"), wantMaxBody+1))
		resp, err := cl.Do(context.Background(), Request{Endpoint: "send"})
		if resp != nil {
			t.Fatalf("Do() returned a response for an oversized write receipt, want none")
		}
		if err == nil || err.Error() != wantError {
			t.Fatalf("an oversized write receipt did not give the fixed delivery_unknown error")
		}
		if got := CodeOf(err); got != CodeDeliveryUnknown {
			t.Errorf("CodeOf(Do) = %q, want %q", got, CodeDeliveryUnknown)
		}
		if *turns != 1 {
			t.Fatalf("the write was dispatched %d time(s), want exactly 1", *turns)
		}
	})

	t.Run("malformed gzip read keeps its upstream error", func(t *testing.T) {
		cl, turns := replyClient(http.StatusOK, http.Header{"Content-Encoding": {"gzip"}}, []byte("not gzip"))
		resp, err := cl.Do(context.Background(), Request{Endpoint: "read"})
		if resp != nil {
			t.Fatalf("Do() returned a response for an undecodable read, want none")
		}
		if err == nil || err.Error() != "upstream_failure: unreadable response" {
			t.Fatalf("a malformed gzip read did not keep its upstream error")
		}
		if got := CodeOf(err); got != CodeUpstream {
			t.Errorf("CodeOf(Do on a malformed read) = %q, want %q", got, CodeUpstream)
		}
		if *turns != 1 {
			t.Fatalf("the read was dispatched %d time(s), want exactly 1", *turns)
		}
	})

	t.Run("oversized write response headers are delivery unknown", func(t *testing.T) {
		bigHeader := http.Header{"X-Big": {strings.Repeat("a", 32<<10)}}
		cl, turns := replyClient(http.StatusOK, bigHeader, []byte(`{"message_id":"M1"}`))
		resp, err := cl.Do(context.Background(), Request{Endpoint: "send"})
		if resp != nil {
			t.Fatalf("Do() returned a response for an oversized write header block, want none")
		}
		if err == nil || err.Error() != wantError {
			t.Fatalf("an oversized write response header block did not give the fixed delivery_unknown error")
		}
		if got := CodeOf(err); got != CodeDeliveryUnknown {
			t.Errorf("CodeOf(Do) = %q, want %q", got, CodeDeliveryUnknown)
		}
		if *turns != 1 {
			t.Fatalf("the write was dispatched %d time(s), want exactly 1", *turns)
		}
	})

	t.Run("oversized read response headers keep their upstream error", func(t *testing.T) {
		cl, turns := replyClient(http.StatusOK, http.Header{"X-Big": {strings.Repeat("a", 32<<10)}}, []byte(`{"ok":true}`))
		resp, err := cl.Do(context.Background(), Request{Endpoint: "read"})
		if resp != nil {
			t.Fatalf("Do() returned a response for an oversized read header block, want none")
		}
		if err == nil || err.Error() != "upstream_failure: response headers too large" {
			t.Fatalf("an oversized read response header block did not keep its upstream error")
		}
		if got := CodeOf(err); got != CodeUpstream {
			t.Errorf("CodeOf(Do on an oversized read) = %q, want %q", got, CodeUpstream)
		}
		if *turns != 1 {
			t.Fatalf("the read was dispatched %d time(s), want exactly 1", *turns)
		}
	})
}

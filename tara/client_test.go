package tara

import (
	"context"
	"errors"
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

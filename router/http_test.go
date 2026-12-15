package router

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// initializeBody is one MCP initialize request. It is the smallest body the MCP
// handler answers, so a request that got past the HTTP layer sees a real answer
// rather than an error of the SDK.
const initializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"router-test","version":"1"}}}`

// newHTTPFixture opens a store and a router over it, and serves the router's
// handler from a test server. The router's only Host is the one the server
// listens on, so that the Host check and the test's requests agree. No failing
// message of a test over this fixture carries a token: it is a secret.
func newHTTPFixture(t *testing.T) (r *Router, s *store.Store, srv *httptest.Server, host string) {
	t.Helper()
	s = openTestStore(t)
	srv = httptest.NewUnstartedServer(nil)
	host = srv.Listener.Addr().String()
	r, err := New(Options{
		Broker: taratest.NewFakeBroker(),
		Store:  s,
		Clock:  fakeportal.NewFakeClock(tokenTestNow),
		Hosts:  []string{host},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv.Config.Handler = r.Handler()
	srv.Start()
	t.Cleanup(srv.Close)
	return r, s, srv, host
}

// postMCP sends one MCP initialize request to /mcp with the given bearer token.
// The empty token sends no Authorization header. mutate may change the request
// before it goes out; it may be nil. The caller closes the body.
func postMCP(t *testing.T, srv *httptest.Server, token string, mutate func(*http.Request)) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/mcp", strings.NewReader(initializeBody))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if mutate != nil {
		mutate(req)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("request to the router: %v", err)
	}
	return resp
}

// bodyOf reads a response body and closes it.
func bodyOf(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading the response body: %v", err)
	}
	return body
}

// requireRefusedAs checks that a response is the refusal of the HTTP layer: the
// given status, no body, and for a 401 the WWW-Authenticate header.
func requireRefusedAs(t *testing.T, resp *http.Response, body []byte, status int) {
	t.Helper()
	if resp.StatusCode != status {
		t.Fatalf("status = %d, want %d", resp.StatusCode, status)
	}
	if status == http.StatusUnauthorized {
		if got := resp.Header.Get("WWW-Authenticate"); got != "Bearer" {
			t.Errorf("WWW-Authenticate = %q, want %q", got, "Bearer")
		}
	}
	if len(body) != 0 {
		t.Errorf("the refusal's body is %d bytes, want none", len(body))
	}
}

// TestNoTokenIs401: a request without an Authorization header never reaches the
// MCP handler. It is refused with the challenge of the scheme and an empty
// body, and it is counted.
func TestNoTokenIs401(t *testing.T) {
	r, _, srv, _ := newHTTPFixture(t)

	resp := postMCP(t, srv, "", nil)
	body := bodyOf(t, resp)
	requireRefusedAs(t, resp, body, http.StatusUnauthorized)

	if n := r.unauthenticated.Load(); n != 1 {
		t.Errorf("unauthenticated = %d, want 1 after one refused request", n)
	}
}

// TestBadTokenIs401: a string that cannot be a token, and one that could be but
// is in no store, are refused the same way: the router says nothing about which
// of the two it was.
func TestBadTokenIs401(t *testing.T) {
	r, _, srv, _ := newHTTPFixture(t)
	unknown, _ := validToken(t) // never stored, so the hash is not used

	cases := []struct{ name, token string }{
		{"no prefix", strings.Repeat("A", agentTokenLen)},
		{"too short", "tb_short"},
		{"well formed but unknown", unknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before := r.unauthenticated.Load()

			resp := postMCP(t, srv, c.token, nil)
			body := bodyOf(t, resp)
			requireRefusedAs(t, resp, body, http.StatusUnauthorized)

			if n := r.unauthenticated.Load(); n != before+1 {
				t.Errorf("unauthenticated = %d, want %d after one refused request", n, before+1)
			}
		})
	}
}

// TestRevokedTokenIs401: a token the owner took away opens nothing. The store
// keeps its row, so the refusal has to come from the store's own rule.
func TestRevokedTokenIs401(t *testing.T) {
	r, s, srv, _ := newHTTPFixture(t)
	token, tok := storeToken(t, s, "laptop", principalGrants())
	if err := s.RevokeToken(tok.ID, tokenTestNow.Unix(), nil); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}

	resp := postMCP(t, srv, token, nil)
	body := bodyOf(t, resp)
	requireRefusedAs(t, resp, body, http.StatusUnauthorized)

	if n := r.unauthenticated.Load(); n != 1 {
		t.Errorf("unauthenticated = %d, want 1 after one refused request", n)
	}
}

// TestUnauthenticatedIsCountedNotStored: a refused request is a number on the
// router and nothing in the database. It never became an operation, so it has
// no audit row.
func TestUnauthenticatedIsCountedNotStored(t *testing.T) {
	r, s, srv, _ := newHTTPFixture(t)

	for i := 0; i < 3; i++ {
		bodyOf(t, postMCP(t, srv, "", nil))
	}

	if n := r.unauthenticated.Load(); n != 3 {
		t.Errorf("unauthenticated = %d, want 3 after three refused requests", n)
	}
	rows, err := s.AuditList(0, 10)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("the audit table has %d rows, want none: a refused request is not an operation", len(rows))
	}
}

// TestStoreErrorIs503: when the store cannot be read the endpoint cannot tell
// a live token from a dead one. That is a failure of the daemon, not a bad
// token: it answers 503 and counts nothing.
func TestStoreErrorIs503(t *testing.T) {
	r, s, srv, _ := newHTTPFixture(t)
	token, _ := storeToken(t, s, "laptop", principalGrants())
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	resp := postMCP(t, srv, token, nil)
	body := bodyOf(t, resp)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusServiceUnavailable)
	}
	if len(body) != 0 {
		t.Errorf("the 503 body is %d bytes, want none", len(body))
	}
	if n := r.unauthenticated.Load(); n != 0 {
		t.Errorf("unauthenticated = %d, want 0: a store that cannot be read is not a bad token", n)
	}
}

// TestWrongHostIs403: the endpoint answers only to the Host headers it was
// configured with. A request for another name is refused before its token is
// looked at, so the counter does not move.
func TestWrongHostIs403(t *testing.T) {
	r, s, srv, _ := newHTTPFixture(t)
	token, _ := storeToken(t, s, "laptop", principalGrants())

	resp := postMCP(t, srv, token, func(req *http.Request) { req.Host = "evil.example" })
	body := bodyOf(t, resp)
	requireRefusedAs(t, resp, body, http.StatusForbidden)

	if n := r.unauthenticated.Load(); n != 0 {
		t.Errorf("unauthenticated = %d, want 0: the Host check comes before the token", n)
	}
}

// TestCrossOriginIs403: a request that names an Origin must name this very
// endpoint, as http:// and the Host it was sent to. Any other value is refused,
// including the same host over https, which this endpoint does not speak.
func TestCrossOriginIs403(t *testing.T) {
	r, s, srv, host := newHTTPFixture(t)
	token, _ := storeToken(t, s, "laptop", principalGrants())

	cases := []struct{ name, origin string }{
		{"another site", "http://evil.example"},
		{"another port", "http://" + host + ".example"},
		{"https", "https://" + host},
		{"empty", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resp := postMCP(t, srv, token, func(req *http.Request) {
				req.Header.Set("Origin", c.origin)
			})
			body := bodyOf(t, resp)
			requireRefusedAs(t, resp, body, http.StatusForbidden)
		})
	}
	if n := r.unauthenticated.Load(); n != 0 {
		t.Errorf("unauthenticated = %d, want 0: the Origin check comes before the token", n)
	}
}

// TestSameOriginAllowed: the endpoint's own origin is not a cross-origin
// request, so a valid token behind it reaches the MCP handler and is
// initialised.
func TestSameOriginAllowed(t *testing.T) {
	_, s, srv, host := newHTTPFixture(t)
	token, _ := storeToken(t, s, "laptop", principalGrants())

	resp := postMCP(t, srv, token, func(req *http.Request) {
		req.Header.Set("Origin", "http://"+host)
	})
	body := bodyOf(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}

	var out struct {
		Result struct {
			ServerInfo struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("the initialize answer is not JSON: %v", err)
	}
	if got := out.Result.ServerInfo.Name; got != "tara-broker" {
		t.Errorf("server name = %q, want %q", got, "tara-broker")
	}
}

// TestGetIs405: the endpoint is POST only, and that is decided before the
// token: a GET is not authenticated, it is the wrong method, with or without a
// token. The counter stays where it was.
func TestGetIs405(t *testing.T) {
	r, s, srv, _ := newHTTPFixture(t)
	token, _ := storeToken(t, s, "laptop", principalGrants())

	for _, bearer := range []string{"", token} {
		req, err := http.NewRequest(http.MethodGet, srv.URL+"/mcp", nil)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("GET to the router: %v", err)
		}
		body := bodyOf(t, resp)
		requireRefusedAs(t, resp, body, http.StatusMethodNotAllowed)
	}
	if n := r.unauthenticated.Load(); n != 0 {
		t.Errorf("unauthenticated = %d, want 0: the method check comes before the token", n)
	}
}

// TestDuplicateAuthorizationIs401: one request names one token. Two
// Authorization headers are refused even when the first of them is a live
// token, so that neither a proxy nor a page can smuggle a second one past the
// check. The refusal counts and writes nothing.
func TestDuplicateAuthorizationIs401(t *testing.T) {
	r, s, srv, _ := newHTTPFixture(t)
	token, _ := storeToken(t, s, "laptop", principalGrants())
	short := "tb_short"

	cases := []struct{ name, first, second string }{
		{"live one first", token, short},
		{"live one second", short, token},
		{"both live", token, token},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before := r.unauthenticated.Load()

			resp := postMCP(t, srv, c.first, func(req *http.Request) {
				req.Header.Add("Authorization", "Bearer "+c.second)
			})
			body := bodyOf(t, resp)
			requireRefusedAs(t, resp, body, http.StatusUnauthorized)

			if n := r.unauthenticated.Load(); n != before+1 {
				t.Errorf("unauthenticated = %d, want %d after one refused request", n, before+1)
			}
			rows, err := s.AuditList(0, 10)
			if err != nil {
				t.Fatalf("AuditList: %v", err)
			}
			if len(rows) != 0 {
				t.Errorf("the audit table has %d rows, want none: the request never became an operation", len(rows))
			}
		})
	}
}

// bearerTransport adds the agent's token to every request the SDK client makes.
type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (t bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+t.token)
	return t.base.RoundTrip(clone)
}

// TestInitializeWithToken: the SDK's own client, given a valid token, connects
// to the endpoint and finds the server of this package: exactly the three
// meta-tools of contracts section 11, and none of the services' own tools.
func TestInitializeWithToken(t *testing.T) {
	_, s, srv, _ := newHTTPFixture(t)
	token, _ := storeToken(t, s, "laptop", principalGrants())

	client := mcp.NewClient(&mcp.Implementation{Name: "router-test-client", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearerTransport{token: token, base: http.DefaultTransport}},
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })

	if got := session.InitializeResult().ServerInfo.Name; got != "tara-broker" {
		t.Errorf("server name = %q, want %q", got, "tara-broker")
	}
	res, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	names := make([]string, 0, len(res.Tools))
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	want := []string{"call", "describe_service", "list_services"}
	if !slices.Equal(names, want) {
		t.Errorf("ListTools returned %v, want exactly %v", names, want)
	}
}

// TestWithBearerContext: withBearer is the only place that authenticates a
// request, so it must hand the agent on to the handler it wraps. The check is
// agentFrom over the wrapped request's own context: a handler that cannot read
// the agent from there has no agent at all.
func TestWithBearerContext(t *testing.T) {
	r, s, _, _ := newHTTPFixture(t)
	token, tok := storeToken(t, s, "laptop", principalGrants())

	var (
		code  int
		got   agent
		gotOK bool
		err   error
	)
	h := r.withBearer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		got, err = r.agentFrom(req.Context(), nil)
		code = http.StatusNoContent
		w.WriteHeader(code)
	}))

	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initializeBody))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d: a live token was refused", rec.Code, http.StatusNoContent)
	}
	if err != nil {
		t.Fatalf("agentFrom over the wrapped request's context: %v", err)
	}
	gotOK = got.tokenID != 0
	if !gotOK {
		t.Fatal("the wrapped handler got no agent: withBearer did not put one into the context")
	}
	if got.tokenID != tok.ID || got.label != "laptop" {
		t.Errorf("agent = {%d, %q}, want {%d, %q}", got.tokenID, got.label, tok.ID, "laptop")
	}
	if want := principalGrants(); len(got.grants) != len(want) {
		t.Errorf("agent has %d grants, want %d", len(got.grants), len(want))
	} else {
		for i := range want {
			g, w := got.grants[i], want[i]
			same := g.Service == w.Service && g.PrincipalID == w.PrincipalID &&
				g.ActorID == w.ActorID && g.Write == w.Write &&
				(g.Tools == nil) == (w.Tools == nil) && len(g.Tools) == len(w.Tools)
			for j := 0; same && j < len(w.Tools); j++ {
				same = g.Tools[j] == w.Tools[j]
			}
			if !same {
				t.Errorf("grant %d differs from the expected grant", i)
			}
		}
	}
}

// TestAgentFrom: a tool call takes the agent the HTTP layer put into its
// context; when there is none it resolves the token the MCP request carries;
// with neither it reports denied, never an empty agent and no error.
func TestAgentFrom(t *testing.T) {
	r, s, _, _ := newHTTPFixture(t)
	token, tok := storeToken(t, s, "laptop", principalGrants())

	want := agent{tokenID: tok.ID, label: "laptop"}

	t.Run("from the context", func(t *testing.T) {
		ctx := context.WithValue(context.Background(), agentKey{}, want)

		got, err := r.agentFrom(ctx, nil)
		if err != nil {
			t.Fatalf("agentFrom with an agent in the context: %v", err)
		}
		if got.tokenID != tok.ID || got.label != "laptop" {
			t.Errorf("agent = {%d, %q}, want {%d, %q}", got.tokenID, got.label, tok.ID, "laptop")
		}
	})

	t.Run("from the request header", func(t *testing.T) {
		req := &mcp.CallToolRequest{
			Params: &mcp.CallToolParamsRaw{Name: "list_services"},
			Extra: &mcp.RequestExtra{Header: http.Header{
				"Authorization": []string{"Bearer " + token},
			}},
		}

		got, err := r.agentFrom(context.Background(), req)
		if err != nil {
			t.Fatalf("agentFrom with a token in the request: %v", err)
		}
		if got.tokenID != tok.ID || got.label != "laptop" {
			t.Errorf("agent = {%d, %q}, want {%d, %q}", got.tokenID, got.label, tok.ID, "laptop")
		}
		if len(got.grants) != len(principalGrants()) {
			t.Errorf("agent has %d grants, want %d", len(got.grants), len(principalGrants()))
		}
	})

	t.Run("from nowhere", func(t *testing.T) {
		got, err := r.agentFrom(context.Background(), nil)
		if err == nil {
			t.Fatalf("agentFrom with no agent and no request returned the agent %d", got.tokenID)
		}
		if code := tara.CodeOf(err); code != tara.CodeDenied {
			t.Errorf("code = %q, want %q", code, tara.CodeDenied)
		}
		if got.tokenID != 0 || got.label != "" {
			t.Error("agentFrom returned a non-empty agent together with its error")
		}
	})

	t.Run("from a revoked token", func(t *testing.T) {
		if err := s.RevokeToken(tok.ID, tokenTestNow.Unix(), nil); err != nil {
			t.Fatalf("RevokeToken: %v", err)
		}
		req := &mcp.CallToolRequest{
			Params: &mcp.CallToolParamsRaw{Name: "list_services"},
			Extra: &mcp.RequestExtra{Header: http.Header{
				"Authorization": []string{"Bearer " + token},
			}},
		}

		got, err := r.agentFrom(context.Background(), req)
		if code := tara.CodeOf(err); code != tara.CodeDenied {
			t.Errorf("code of a revoked token = %q, want %q", code, tara.CodeDenied)
		}
		if got.tokenID != 0 || got.label != "" {
			t.Error("agentFrom of a revoked token returned a non-empty agent")
		}
	})

	t.Run("with two Authorization headers", func(t *testing.T) {
		// A live token first is the order that a first-value-wins reading would
		// accept; the second header has to make the whole call unauthenticated.
		live, _ := storeToken(t, s, "duplicate", principalGrants())
		req := &mcp.CallToolRequest{
			Params: &mcp.CallToolParamsRaw{Name: "list_services"},
			Extra: &mcp.RequestExtra{Header: http.Header{
				"Authorization": []string{"Bearer " + live, "Bearer " + live},
			}},
		}

		got, err := r.agentFrom(context.Background(), req)
		if code := tara.CodeOf(err); code != tara.CodeDenied {
			t.Errorf("code of two Authorization headers = %q, want %q", code, tara.CodeDenied)
		}
		if got.tokenID != 0 || got.label != "" {
			t.Error("agentFrom of two Authorization headers returned a non-empty agent")
		}
	})

	t.Run("from a store that cannot be read", func(t *testing.T) {
		if err := s.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		req := &mcp.CallToolRequest{
			Params: &mcp.CallToolParamsRaw{Name: "list_services"},
			Extra: &mcp.RequestExtra{Header: http.Header{
				"Authorization": []string{"Bearer " + token},
			}},
		}

		got, err := r.agentFrom(context.Background(), req)
		if code := tara.CodeOf(err); code != tara.CodeDenied {
			t.Errorf("code over a closed store = %q, want %q", code, tara.CodeDenied)
		}
		if err == nil || !strings.Contains(err.Error(), "unauthenticated") {
			t.Errorf("message over a closed store = %v, want it to say unauthenticated", err)
		}
		if got.tokenID != 0 || got.label != "" {
			t.Error("agentFrom over a closed store returned a non-empty agent")
		}
	})
}

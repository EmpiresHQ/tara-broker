package dashboard

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The JSON routes the agents installer uses: login, the services and actors an
// agent may be granted, and token creation. No failure message of this file
// prints a token, a cookie, a CSRF value or the admin password.

const (
	// apiOrigin is the dashboard's own Origin header, as its guard expects it.
	apiOrigin = "http://" + testHost
	// apiTestMCPURL is the MCP address the daemon reports for the installer.
	apiTestMCPURL = "http://127.0.0.1:8787/mcp"
	// apiLabel is the label these tests give the token they create.
	apiLabel = "claude"
)

// apiFixture is a dashboard over a store with an admin password, a broker the
// test configured, a fake clock, a captured log and the MCP address the daemon
// hands the dashboard.
type apiFixture struct {
	d      *Dashboard
	store  *store.Store
	clock  *fakeportal.FakeClock
	broker *taratest.FakeBroker
	logs   *bytes.Buffer
}

// newAPIFixture builds an apiFixture over services, with mcpURL as Options.MCPURL.
func newAPIFixture(t *testing.T, mcpURL string, services ...taratest.FakeService) *apiFixture {
	t.Helper()
	s := openStore(t)
	if err := s.SetAdminHash(testAdminHash, testStart.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash: %v", err)
	}
	broker := taratest.NewFakeBroker(services...)
	clock := fakeportal.NewFakeClock(testStart)
	var logs bytes.Buffer
	d, err := New(Options{
		Broker:             broker,
		Store:              s,
		Clock:              clock,
		Hosts:              []string{testHost},
		MCPURL:             mcpURL,
		Logger:             slog.New(slog.NewTextHandler(&logs, nil)),
		PasswordIterations: testPasswordIterations,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// These tests are not about deriving a PBKDF2 key.
	d.SetPasswordCheck(func(hash, password string) bool { return password == testPassword })
	return &apiFixture{d: d, store: s, clock: clock, broker: broker, logs: &logs}
}

// apiHealthService is the health service connected as tokenPrincipal, with the
// two identities the tokens tests use.
func apiHealthService() taratest.FakeService {
	return taratest.FakeService{
		Name:      "health",
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
		Actors:    tokensBrokerActors(),
	}
}

// apiRequest is one request to the JSON routes.
type apiRequest struct {
	method string
	path   string
	body   string
	cookie string // the tb_admin cookie value; "" sends no cookie
	csrf   string // the X-CSRF-Token header value; "" sends no header
	origin string // the Origin header value; "" sends no header
	host   string // the Host header; "" means testHost
}

// send puts one request through the whole dashboard.
func (fx *apiFixture) send(t *testing.T, r apiRequest) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(r.method, r.path, strings.NewReader(r.body))
	req.Host = testHost
	if r.host != "" {
		req.Host = r.host
	}
	if r.body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if r.origin != "" {
		req.Header.Set("Origin", r.origin)
	}
	if r.cookie != "" {
		req.AddCookie(&http.Cookie{Name: adminCookieName, Value: r.cookie})
	}
	if r.csrf != "" {
		req.Header.Set("X-CSRF-Token", r.csrf)
	}
	rec := httptest.NewRecorder()
	fx.d.Handler().ServeHTTP(rec, req)
	return rec
}

// apiJSONBody marshals a value into the body of one request.
func apiJSONBody(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshalling a request body: %v", err)
	}
	return string(b)
}

// decodeAPIAnswer decodes the answer's body into v. A failure message never
// prints the body: it may carry a token.
func decodeAPIAnswer(t *testing.T, rec *httptest.ResponseRecorder, v any) {
	t.Helper()
	b, err := io.ReadAll(rec.Result().Body)
	if err != nil {
		t.Fatalf("reading the response body: %v", err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("the answer is not the JSON this route promises")
	}
}

// assertAPIHeaders checks the two headers every JSON answer carries.
func assertAPIHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
}

// assertAPIError asserts a status and the {"error": ...} answer with it.
func assertAPIError(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantMsg string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status %d, want %d", rec.Code, wantStatus)
	}
	assertAPIHeaders(t, rec)
	var got struct {
		Error string `json:"error"`
	}
	decodeAPIAnswer(t, rec, &got)
	if got.Error != wantMsg {
		t.Errorf("error = %q, want %q", got.Error, wantMsg)
	}
}

// formSession logs the owner in through the HTML form and returns the session
// cookie and the CSRF value of the tokens page. Tests of the JSON token routes
// use it so that a broken JSON login does not hide behind them.
func (fx *apiFixture) formSession(t *testing.T) (cookie, csrf string) {
	t.Helper()
	form := url.Values{"password": {testPassword}}.Encode()
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form))
	req.Host = testHost
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", apiOrigin)
	rec := httptest.NewRecorder()
	fx.d.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /login: status %d, want 303", rec.Code)
	}
	c, ok := cookieNamed(rec, adminCookieName)
	if !ok {
		t.Fatal("POST /login: the answer carries no session cookie")
	}

	pageReq := httptest.NewRequest(http.MethodGet, "/tokens", nil)
	pageReq.Host = testHost
	pageReq.AddCookie(&http.Cookie{Name: adminCookieName, Value: c.Value})
	pageRec := httptest.NewRecorder()
	fx.d.Handler().ServeHTTP(pageRec, pageReq)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET /tokens with the session: status %d, want 200", pageRec.Code)
	}
	return c.Value, csrfOf(t, pageRec)
}

// recordGrants calls GET /api/grants with the session cookie, so the session
// remembers the principals the owner was shown there.
func (fx *apiFixture) recordGrants(t *testing.T, cookie string) {
	t.Helper()
	rec := fx.send(t, apiRequest{
		method: http.MethodGet,
		path:   "/api/grants",
		cookie: cookie,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/grants: status %d, want 200", rec.Code)
	}
}

// postFormLogin sends one wrong password through the HTML login form, so that
// a test can see the shared throttle from both sides.
func (fx *apiFixture) postFormLogin(wrongPassword string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/login",
		strings.NewReader(url.Values{"password": {wrongPassword}}.Encode()))
	req.Host = testHost
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", apiOrigin)
	rec := httptest.NewRecorder()
	fx.d.Handler().ServeHTTP(rec, req)
	return rec
}

func TestAPILogin(t *testing.T) {
	fx := newAPIFixture(t, apiTestMCPURL, apiHealthService())

	rec := fx.send(t, apiRequest{
		method: http.MethodPost,
		path:   "/api/login",
		body:   apiJSONBody(t, map[string]string{"password": testPassword}),
		origin: apiOrigin,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/login: status %d, want 200", rec.Code)
	}
	assertAPIHeaders(t, rec)

	c, ok := cookieNamed(rec, adminCookieName)
	if !ok {
		t.Fatal("POST /api/login: the answer carries no session cookie")
	}
	if c.Path != "/" {
		t.Errorf("the session cookie has Path %q, want /", c.Path)
	}
	if !c.HttpOnly {
		t.Error("the session cookie is not HttpOnly")
	}
	if c.SameSite != http.SameSiteStrictMode {
		t.Error("the session cookie is not SameSite=Strict")
	}
	if c.Secure {
		t.Error("the session cookie is Secure, but the dashboard has no TLS")
	}
	if c.MaxAge != 0 {
		t.Errorf("the session cookie has Max-Age %d, want none", c.MaxAge)
	}
	if len(c.Value) != 43 {
		t.Fatalf("the session cookie carries %d characters, want 43", len(c.Value))
	}

	var out struct {
		CSRF string `json:"csrf"`
	}
	decodeAPIAnswer(t, rec, &out)
	if len(out.CSRF) != 43 {
		t.Fatalf("the CSRF value carries %d characters, want 43", len(out.CSRF))
	}
	if out.CSRF == c.Value {
		t.Error("the CSRF value is the session id")
	}

	// The CSRF value works on the next call: creating a token with it succeeds
	// directly after login, without reading the grants first.
	create := fx.send(t, apiRequest{
		method: http.MethodPost,
		path:   "/api/tokens",
		body: apiJSONBody(t, map[string]any{
			"label":  apiLabel,
			"grants": []map[string]string{{"service": "health", "actor": tokenChild}},
		}),
		cookie: c.Value,
		csrf:   out.CSRF,
		origin: apiOrigin,
	})
	if create.Code != http.StatusOK {
		t.Fatalf("POST /api/tokens with the CSRF value of the login: status %d, want 200", create.Code)
	}
	var created struct {
		Token string `json:"token"`
	}
	decodeAPIAnswer(t, create, &created)
	if !tokenPattern.MatchString(created.Token) {
		t.Error("POST /api/tokens: the answer carries no agent token")
	}
}

func TestAPILoginWrongPassword(t *testing.T) {
	fx := newAPIFixture(t, apiTestMCPURL, apiHealthService())

	rec := fx.send(t, apiRequest{
		method: http.MethodPost,
		path:   "/api/login",
		body:   apiJSONBody(t, map[string]string{"password": testPassword + "x"}),
		origin: apiOrigin,
	})
	assertAPIError(t, rec, http.StatusUnauthorized, "wrong password")
	if _, ok := cookieNamed(rec, adminCookieName); ok {
		t.Error("POST /api/login with a wrong password: the answer sets a session cookie")
	}
	if n := fx.d.SessionCount(); n != 0 {
		t.Errorf("the dashboard keeps %d sessions after a wrong password, want 0", n)
	}

	// A body that is not this JSON object is refused before the password is
	// looked at, with a JSON error answer.
	for _, tc := range []struct{ name, body string }{
		{"empty body", ""},
		{"form encoded", "password=" + testPassword},
		{"JSON array", `["` + testPassword + `"]`},
		{"missing password", `{}`},
		{"null password", `{"password":null}`},
		{"case alias password", `{"Password":"` + testPassword + `"}`},
		{"unknown field", `{"password":"` + testPassword + `","extra":true}`},
		{"trailing data", `{"password":"` + testPassword + `"}{}`},
	} {
		rec := fx.send(t, apiRequest{
			method: http.MethodPost,
			path:   "/api/login",
			body:   tc.body,
			origin: apiOrigin,
		})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST /api/login with %s: status %d, want 400", tc.name, rec.Code)
			continue
		}
		assertAPIHeaders(t, rec)
		var e struct {
			Error string `json:"error"`
		}
		decodeAPIAnswer(t, rec, &e)
		if e.Error == "" {
			t.Errorf("POST /api/login with %s: the 400 answer carries no error message", tc.name)
		}
	}
	if n := fx.d.SessionCount(); n != 0 {
		t.Errorf("the dashboard keeps %d sessions after refused bodies, want 0", n)
	}
}

func TestAPILoginThrottled(t *testing.T) {
	fx := newAPIFixture(t, apiTestMCPURL, apiHealthService())

	var mu sync.Mutex
	checks := 0
	fx.d.SetPasswordCheck(func(hash, password string) bool {
		mu.Lock()
		defer mu.Unlock()
		checks++
		return password == testPassword
	})
	checked := func() int {
		mu.Lock()
		defer mu.Unlock()
		return checks
	}

	// The form's own limit of wrong attempts fills the shared throttle.
	for i := 1; i <= throttleLimit; i++ {
		rec := fx.postFormLogin(testPassword + "x")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("the form's wrong attempt %d: status %d, want 401", i, rec.Code)
		}
	}
	if got := checked(); got != throttleLimit {
		t.Fatalf("%d password checks after %d wrong form attempts, want %d", got, throttleLimit, throttleLimit)
	}

	// The JSON route is throttled by them and does not check the password, not
	// even when the right one is given.
	rec := fx.send(t, apiRequest{
		method: http.MethodPost,
		path:   "/api/login",
		body:   apiJSONBody(t, map[string]string{"password": testPassword}),
		origin: apiOrigin,
	})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("POST /api/login while throttled: status %d, want 429", rec.Code)
	}
	assertAPIHeaders(t, rec)
	var throttle struct {
		Error             string `json:"error"`
		RetryAfterSeconds int    `json:"retry_after_seconds"`
	}
	decodeAPIAnswer(t, rec, &throttle)
	if throttle.Error != "too many attempts" {
		t.Errorf("the throttled answer's error = %q, want %q", throttle.Error, "too many attempts")
	}
	if throttle.RetryAfterSeconds != 60 {
		t.Errorf("retry_after_seconds = %d, want 60", throttle.RetryAfterSeconds)
	}
	if got := checked(); got != throttleLimit {
		t.Errorf("the throttled JSON login checked the password: %d checks, want %d", got, throttleLimit)
	}
	if rec := fx.postFormLogin(testPassword + "x"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("the form while throttled: status %d, want 429", rec.Code)
	}

	// Past the window both routes work again, and failures through the JSON
	// route throttle the form too.
	fx.clock.Advance(61 * time.Second)
	for i := 1; i <= throttleLimit; i++ {
		rec := fx.send(t, apiRequest{
			method: http.MethodPost,
			path:   "/api/login",
			body:   apiJSONBody(t, map[string]string{"password": testPassword + "x"}),
			origin: apiOrigin,
		})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("JSON wrong attempt %d after the window: status %d, want 401", i, rec.Code)
		}
	}
	if got := checked(); got != 2*throttleLimit {
		t.Errorf("%d password checks after %d JSON wrong attempts, want %d", got, throttleLimit, 2*throttleLimit)
	}
	if rec := fx.postFormLogin(testPassword + "x"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("the form after %d JSON failures: status %d, want 429", throttleLimit, rec.Code)
	}
}

func TestAPILoginForeignOrigin(t *testing.T) {
	fx := newAPIFixture(t, apiTestMCPURL, apiHealthService())

	// Control: the route works from the dashboard's own Origin, so a 403 below
	// is the guard and not a missing route.
	control := fx.send(t, apiRequest{
		method: http.MethodPost,
		path:   "/api/login",
		body:   apiJSONBody(t, map[string]string{"password": testPassword}),
		origin: apiOrigin,
	})
	if control.Code != http.StatusOK {
		t.Fatalf("POST /api/login with the dashboard's Origin: status %d, want 200", control.Code)
	}

	for _, tc := range []struct {
		name   string
		origin string
		host   string
	}{
		{"foreign origin", "http://evil.example", ""},
		{"missing origin", "", ""},
		{"null origin", "null", ""},
		{"foreign host", apiOrigin, "evil.example:8788"},
	} {
		rec := fx.send(t, apiRequest{
			method: http.MethodPost,
			path:   "/api/login",
			body:   apiJSONBody(t, map[string]string{"password": testPassword}),
			origin: tc.origin,
			host:   tc.host,
		})
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST /api/login with %s: status %d, want 403", tc.name, rec.Code)
		}
		if c, ok := cookieNamed(rec, adminCookieName); ok && c.Value != "" {
			t.Errorf("POST /api/login with %s: the refusal sets a session cookie", tc.name)
		}
	}
	if n := fx.d.SessionCount(); n != 1 {
		t.Errorf("the dashboard keeps %d sessions, want 1", n)
	}
}

func TestAPIGrantsNeedsSession(t *testing.T) {
	fx := newAPIFixture(t, apiTestMCPURL, apiHealthService())

	for _, tc := range []struct{ name, cookie string }{
		{"no cookie", ""},
		{"unknown session", "not-a-session"},
	} {
		rec := fx.send(t, apiRequest{
			method: http.MethodGet,
			path:   "/api/grants",
			cookie: tc.cookie,
		})
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("GET /api/grants with %s: status %d, want 401", tc.name, rec.Code)
			continue
		}
		assertAPIError(t, rec, http.StatusUnauthorized, "not logged in")
	}
}

func TestAPIGrants(t *testing.T) {
	emta := taratest.FakeService{
		Name:  "emta",
		Title: "e-MTA",
		State: tara.StateNotConnected,
	}
	fx := newAPIFixture(t, apiTestMCPURL, apiHealthService(), emta)
	cookie, _ := fx.formSession(t)

	rec := fx.send(t, apiRequest{
		method: http.MethodGet,
		path:   "/api/grants",
		cookie: cookie,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/grants: status %d, want 200", rec.Code)
	}
	assertAPIHeaders(t, rec)
	want := `{"mcp_url":"` + apiTestMCPURL + `","services":[` +
		`{"name":"health","title":"Terviseportaal","connected":true,"actors":[` +
		`{"id":"` + tokenPrincipal + `","name":"Mari Tamm","relation":"SELF"},` +
		`{"id":"` + tokenChild + `","name":"Jaan Tamm","relation":"CHILD1"}]},` +
		`{"name":"emta","title":"e-MTA","connected":false,"actors":[]}]}`
	if got := strings.TrimSpace(body(t, rec)); got != want {
		t.Error("GET /api/grants: the JSON does not match the exact answer expected")
	}

	// An empty MCPURL is allowed and is answered as an empty string.
	emptyFixture := newAPIFixture(t, "", apiHealthService())
	emptyCookie, _ := emptyFixture.formSession(t)
	emptyRec := emptyFixture.send(t, apiRequest{
		method: http.MethodGet,
		path:   "/api/grants",
		cookie: emptyCookie,
	})
	if emptyRec.Code != http.StatusOK {
		t.Fatalf("GET /api/grants with an empty MCPURL: status %d, want 200", emptyRec.Code)
	}
	assertAPIHeaders(t, emptyRec)
	wantEmpty := `{"mcp_url":"","services":[{"name":"health","title":"Terviseportaal","connected":true,"actors":[` +
		`{"id":"` + tokenPrincipal + `","name":"Mari Tamm","relation":"SELF"},` +
		`{"id":"` + tokenChild + `","name":"Jaan Tamm","relation":"CHILD1"}]}]}`
	if got := strings.TrimSpace(body(t, emptyRec)); got != wantEmpty {
		t.Error("GET /api/grants with an empty MCPURL: the JSON does not match the exact answer expected")
	}
}

func TestAPICreateToken(t *testing.T) {
	fx := newAPIFixture(t, apiTestMCPURL, apiHealthService())
	cookie, csrf := fx.formSession(t)
	fx.recordGrants(t, cookie)

	rec := fx.send(t, apiRequest{
		method: http.MethodPost,
		path:   "/api/tokens",
		body: apiJSONBody(t, map[string]any{
			"label": apiLabel,
			"grants": []map[string]string{
				{"service": "health", "actor": tokenPrincipal},
				{"service": "health", "actor": tokenChild},
			},
		}),
		cookie: cookie,
		csrf:   csrf,
		origin: apiOrigin,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/tokens: status %d, want 200", rec.Code)
	}
	assertAPIHeaders(t, rec)
	var out struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	decodeAPIAnswer(t, rec, &out)
	if out.ID != "1" {
		t.Errorf("the created token's id is %q, want %q", out.ID, "1")
	}
	if !tokenPattern.MatchString(out.Token) {
		t.Error("the answer carries no agent token")
	}
	if len(out.Token) != 46 {
		t.Errorf("the token has %d characters, want 46", len(out.Token))
	}

	// The token authenticates in the store and carries exactly the grants asked
	// for.
	tok, err := fx.store.FindToken(tara.HashAgentToken(out.Token))
	if err != nil {
		t.Fatalf("FindToken with the hash of the returned token: %v", err)
	}
	if tok.ID != 1 {
		t.Errorf("the stored token's id is %d, want 1", tok.ID)
	}
	if tok.Label != apiLabel {
		t.Errorf("the stored token's label is %q, want %q", tok.Label, apiLabel)
	}
	if tok.CreatedAt != testStart.Unix() {
		t.Errorf("the stored token's created_at is %d, want %d", tok.CreatedAt, testStart.Unix())
	}
	if tok.RevokedAt != 0 {
		t.Error("the newly created token is already revoked")
	}
	grants, err := fx.store.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf returned an error: %v", err)
	}
	if len(grants) != 2 {
		t.Fatalf("the token has %d grants, want 2", len(grants))
	}
	type grantKey struct{ service, principalID, actorID string }
	key := func(g store.Grant) grantKey {
		return grantKey{g.Service, g.PrincipalID, g.ActorID}
	}
	wantGrants := map[grantKey]bool{
		{service: "health", principalID: tokenPrincipal, actorID: tokenPrincipal}: true,
		{service: "health", principalID: tokenPrincipal, actorID: tokenChild}:     true,
	}
	for _, g := range grants {
		if !wantGrants[key(g)] || g.Write || g.Tools != nil {
			t.Errorf("the token carries an unexpected grant: service %q", g.Service)
		}
		delete(wantGrants, key(g))
	}
	if len(wantGrants) != 0 {
		t.Errorf("the token is missing %d of the requested grants", len(wantGrants))
	}

	// The audit holds the login row of the fixture and the creation row, and no
	// column of any row contains the token.
	rows := auditRows(t, fx.store)
	if len(rows) != 2 {
		t.Fatalf("the audit holds %d rows after one creation, want 2", len(rows))
	}
	createRows := 0
	for _, row := range rows {
		if row.Tool == "token-create" {
			createRows++
			if row.Kind != "admin" {
				t.Errorf("the creation audit row's kind is not %q", "admin")
			}
			if row.Agent != "admin" {
				t.Errorf("the creation audit row's agent is not %q", "admin")
			}
			if row.RequestedActor != apiLabel {
				t.Error("the creation audit row does not carry the label as the requested actor")
			}
			if row.Outcome != "ok" {
				t.Errorf("the creation audit row's outcome is not %q", "ok")
			}
			if row.At != testStart.Unix() {
				t.Errorf("the creation audit row's at is %d, want %d", row.At, testStart.Unix())
			}
		}
		for _, column := range []string{row.Kind, row.Agent, row.Service, row.Tool,
			row.RequestedActor, row.VerifiedActor, row.Outcome} {
			if strings.Contains(column, out.Token) {
				t.Error("the audit contains the token")
			}
		}
	}
	if createRows != 1 {
		t.Errorf("the audit holds %d token-create rows, want 1", createRows)
	}
}

func TestAPICreateTokenNeedsCSRF(t *testing.T) {
	fx := newAPIFixture(t, apiTestMCPURL, apiHealthService())
	cookie, csrf := fx.formSession(t)
	reqBody := apiJSONBody(t, map[string]any{
		"label":  apiLabel,
		"grants": []map[string]string{{"service": "health", "actor": tokenChild}},
	})

	// Without a session the route answers 401 before it looks at CSRF.
	noSession := fx.send(t, apiRequest{
		method: http.MethodPost,
		path:   "/api/tokens",
		body:   reqBody,
		csrf:   csrf,
		origin: apiOrigin,
	})
	if noSession.Code != http.StatusUnauthorized {
		t.Fatalf("POST /api/tokens without a session: status %d, want 401", noSession.Code)
	}
	assertAPIError(t, noSession, http.StatusUnauthorized, "not logged in")

	for _, tc := range []struct{ name, header string }{
		{"no header", ""},
		{"wrong header", "not-the-token"},
	} {
		rec := fx.send(t, apiRequest{
			method: http.MethodPost,
			path:   "/api/tokens",
			body:   reqBody,
			cookie: cookie,
			csrf:   tc.header,
			origin: apiOrigin,
		})
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST /api/tokens with %s: status %d, want 403", tc.name, rec.Code)
			continue
		}
		assertAPIError(t, rec, http.StatusForbidden, "forbidden")
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after refused creations, want 0", n)
	}
	for _, row := range auditRows(t, fx.store) {
		if row.Tool == "token-create" {
			t.Error("a refused creation wrote a token-create audit row")
		}
	}
}

func TestAPICreateTokenRefusesUnknownActor(t *testing.T) {
	fx := newAPIFixture(t, apiTestMCPURL, apiHealthService())
	cookie, csrf := fx.formSession(t)
	fx.recordGrants(t, cookie)

	for _, tc := range []struct {
		name    string
		service string
		actor   string
		wantErr string
	}{
		{"unknown actor", "health", "actor-ghost", unknownIdentityText},
		{"unknown service", "nosuch", tokenChild, unknownServiceText},
	} {
		rec := fx.send(t, apiRequest{
			method: http.MethodPost,
			path:   "/api/tokens",
			body: apiJSONBody(t, map[string]any{
				"label":  apiLabel,
				"grants": []map[string]string{{"service": tc.service, "actor": tc.actor}},
			}),
			cookie: cookie,
			csrf:   csrf,
			origin: apiOrigin,
		})
		assertAPIError(t, rec, http.StatusBadRequest, tc.wantErr)
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after refused creations, want 0", n)
	}
	for _, row := range auditRows(t, fx.store) {
		if row.Tool == "token-create" {
			t.Error("a refused creation wrote a token-create audit row")
		}
	}
}

func TestAPICreateTokenRefusesUnknownField(t *testing.T) {
	fx := newAPIFixture(t, apiTestMCPURL, apiHealthService())
	cookie, csrf := fx.formSession(t)
	fx.recordGrants(t, cookie)

	unknownTop := `{"label":"` + apiLabel + `","grants":[{"service":"health","actor":"` +
		tokenChild + `"}],"extra":true}`
	unknownGrant := `{"label":"` + apiLabel + `","grants":[{"service":"health","actor":"` +
		tokenChild + `","principal":"` + tokenPrincipal + `"}]}`
	pascalLabel := `{"Label":"` + apiLabel + `","grants":[{"service":"health","actor":"` +
		tokenChild + `"}]}`
	pascalGrants := `{"label":"` + apiLabel + `","Grants":[{"service":"health","actor":"` +
		tokenChild + `"}]}`
	pascalService := `{"label":"` + apiLabel + `","grants":[{"Service":"health","actor":"` +
		tokenChild + `"}]}`
	pascalActor := `{"label":"` + apiLabel + `","grants":[{"service":"health","Actor":"` +
		tokenChild + `"}]}`
	aliasOverride := `{"label":"` + apiLabel + `","grants":[{"service":"health","actor":"` +
		tokenPrincipal + `","Actor":"` + tokenChild + `"}]}`
	// A body over 64 KiB whose only known fields are valid: without the limit
	// it would be accepted and the duplicate grants collapsed into one.
	bigGrant := `{"service":"health","actor":"` + tokenChild + `"},`
	oversized := `{"label":"` + apiLabel + `","grants":[` +
		strings.TrimSuffix(strings.Repeat(bigGrant, 3000), ",") + `]}`

	for _, tc := range []struct{ name, body string }{
		{"unknown top-level field", unknownTop},
		{"unknown grant field", unknownGrant},
		{"case alias label", pascalLabel},
		{"case alias grants", pascalGrants},
		{"case alias service", pascalService},
		{"case alias actor", pascalActor},
		{"case alias overriding actor", aliasOverride},
		{"not JSON", "label=" + apiLabel},
		{"JSON array", "[]"},
		{"body too large", oversized},
	} {
		rec := fx.send(t, apiRequest{
			method: http.MethodPost,
			path:   "/api/tokens",
			body:   tc.body,
			cookie: cookie,
			csrf:   csrf,
			origin: apiOrigin,
		})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST /api/tokens with %s: status %d, want 400", tc.name, rec.Code)
			continue
		}
		assertAPIHeaders(t, rec)
		var e struct {
			Error string `json:"error"`
		}
		decodeAPIAnswer(t, rec, &e)
		if e.Error != apiBadBodyText {
			t.Errorf("POST /api/tokens with %s: error = %q, want %q", tc.name, e.Error, apiBadBodyText)
		}
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after refused bodies, want 0", n)
	}
	for _, row := range auditRows(t, fx.store) {
		if row.Tool == "token-create" {
			t.Error("a refused creation wrote a token-create audit row")
		}
	}
}

// TestAPICreateTokenRefusesPrincipalChange: the actor list the owner read
// belongs to the principal the grants route listed. A switch to another
// principal that lists the same actor id may not turn that submission into a
// grant under the new identity.
func TestAPICreateTokenRefusesPrincipalChange(t *testing.T) {
	fx := newAPIFixture(t, apiTestMCPURL, apiHealthService())
	cookie, csrf := fx.formSession(t)
	fx.recordGrants(t, cookie)

	// The session moves to somebody else who also lists tokenChild.
	fx.broker.SetStatus(tara.Status{
		Service: "health", Title: "Terviseportaal", State: tara.StateConnected,
		Principal: &tara.Actor{ID: "actor-kadri", Name: "Kadri Tamm", Kind: "person", Relation: "SELF"},
	})
	fx.broker.SetActors("health", []tara.KnownActor{
		{Actor: tara.Actor{ID: tokenChild, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1"},
			Switchable: tara.SwitchYes},
		{Actor: tara.Actor{ID: "actor-kadri", Name: "Kadri Tamm", Kind: "person", Relation: "SELF"},
			Switchable: tara.SwitchYes},
	})

	reqBody := apiJSONBody(t, map[string]any{
		"label":  apiLabel,
		"grants": []map[string]string{{"service": "health", "actor": tokenChild}},
	})
	rec := fx.send(t, apiRequest{
		method: http.MethodPost,
		path:   "/api/tokens",
		body:   reqBody,
		cookie: cookie,
		csrf:   csrf,
		origin: apiOrigin,
	})
	assertAPIError(t, rec, http.StatusBadRequest, stalePrincipalText)
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after a principal change, want 0", n)
	}

	// Reading the grants again records the new principal, and the same request
	// is then accepted under it.
	fx.recordGrants(t, cookie)
	rec = fx.send(t, apiRequest{
		method: http.MethodPost,
		path:   "/api/tokens",
		body:   reqBody,
		cookie: cookie,
		csrf:   csrf,
		origin: apiOrigin,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/tokens after the grants were read again: status %d, want 200", rec.Code)
	}
	if n := tokenCount(t, fx.store); n != 1 {
		t.Errorf("the store holds %d tokens after the second submission, want 1", n)
	}
}

func TestAPITokenNotLogged(t *testing.T) {
	fx := newAPIFixture(t, apiTestMCPURL, apiHealthService())
	cookie, csrf := fx.formSession(t)
	fx.recordGrants(t, cookie)

	rec := fx.send(t, apiRequest{
		method: http.MethodPost,
		path:   "/api/tokens",
		body: apiJSONBody(t, map[string]any{
			"label":  apiLabel,
			"grants": []map[string]string{{"service": "health", "actor": tokenChild}},
		}),
		cookie: cookie,
		csrf:   csrf,
		origin: apiOrigin,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/tokens: status %d, want 200", rec.Code)
	}
	var out struct {
		Token string `json:"token"`
	}
	decodeAPIAnswer(t, rec, &out)
	if !tokenPattern.MatchString(out.Token) {
		t.Fatal("POST /api/tokens: the answer carries no agent token")
	}

	logs := fx.logs.String()
	if strings.Contains(logs, out.Token) {
		t.Error("the log contains the token of a successful creation")
	}
	if strings.Contains(logs, csrf) {
		t.Error("the log contains the CSRF value of the session")
	}
	if strings.Contains(logs, cookie) {
		t.Error("the log contains the session cookie of the owner")
	}
	if strings.Contains(logs, testPassword) {
		t.Error("the log contains the admin password")
	}
}

// TestInstallerCannotOptIn: the installer's JSON token route refuses any
// may_login field, in either value, and tokens it creates default to false.
func TestInstallerCannotOptIn(t *testing.T) {
	fx := newAPIFixture(t, apiTestMCPURL, apiHealthService())
	cookie, csrf := fx.formSession(t)
	fx.recordGrants(t, cookie)

	// may_login is not a field of the installer's token creation body: both
	// values are refused as unknown fields before any token is stored.
	for _, tc := range []struct{ name, field string }{
		{"may_login true", `"may_login":true`},
		{"may_login false", `"may_login":false`},
	} {
		payload := `{"label":"` + apiLabel + `","grants":[{"service":"health","actor":"` +
			tokenChild + `"}],` + tc.field + `}`
		rec := fx.send(t, apiRequest{
			method: http.MethodPost,
			path:   "/api/tokens",
			body:   payload,
			cookie: cookie,
			csrf:   csrf,
			origin: apiOrigin,
		})
		assertAPIError(t, rec, http.StatusBadRequest, apiBadBodyText)
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after refused may_login bodies, want 0", n)
	}
	for _, row := range auditRows(t, fx.store) {
		if row.Tool == "token-create" {
			t.Error("a refused may_login body wrote a token-create audit row")
		}
	}

	// A valid installer creation succeeds and its token has MayLogin false.
	rec := fx.send(t, apiRequest{
		method: http.MethodPost,
		path:   "/api/tokens",
		body: apiJSONBody(t, map[string]any{
			"label":  apiLabel,
			"grants": []map[string]string{{"service": "health", "actor": tokenChild}},
		}),
		cookie: cookie,
		csrf:   csrf,
		origin: apiOrigin,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/tokens without may_login: status %d, want 200", rec.Code)
	}
	var out struct {
		Token string `json:"token"`
	}
	decodeAPIAnswer(t, rec, &out)
	if !tokenPattern.MatchString(out.Token) {
		t.Fatal("POST /api/tokens: the answer carries no agent token")
	}
	if tok := tokenWithLabel(t, fx.store, apiLabel); tok.MayLogin {
		t.Error("the installer created a token with MayLogin true; it must default off")
	}
}

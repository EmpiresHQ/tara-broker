package fakeportal

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// newPortal builds the portal and checks, before any test touches a field,
// that the constructor delivered one with the clock and the three URLs every
// test relies on. A zero-valued constructor fails here with an assertion
// instead of panicking on a nil field later.
func newPortal(t *testing.T) *Portal {
	t.Helper()
	p := New(t)
	if p == nil {
		t.Fatal("New returned no portal")
	}
	if p.Clock == nil {
		t.Fatal("New returned a portal without a clock")
	}
	if p.URL == "" || p.TARAURL == "" || p.GovSSOURL == "" {
		t.Fatal("New returned a portal without its three URLs")
	}
	return p
}

// testRequest builds a request to rawURL, with a session cookie when session is
// not empty and with body as the request body when it is not empty.
func testRequest(t *testing.T, method, rawURL, body, session string) *http.Request {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, rawURL, r)
	if err != nil {
		t.Fatalf("building a request to %s: %v", rawURL, err)
	}
	if session != "" {
		req.AddCookie(&http.Cookie{Name: "__Host-SESSION", Value: session})
	}
	return req
}

// roundTrip sends req through the portal's transport and fails the test when
// the portal does not answer at all.
func roundTrip(t *testing.T, p *Portal, req *http.Request) *http.Response {
	t.Helper()
	rt := p.Transport()
	if rt == nil {
		t.Fatal("Transport returned nil")
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("the fake did not answer %s %s: %v", req.Method, req.URL.Path, err)
	}
	if resp == nil {
		t.Fatalf("the fake answered %s %s with no response", req.Method, req.URL.Path)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func requireStatus(t *testing.T, resp *http.Response, want int) {
	t.Helper()
	if resp.StatusCode != want {
		t.Fatalf("status %d, want %d", resp.StatusCode, want)
	}
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading the response body: %v", err)
	}
	return string(b)
}

func requireBody(t *testing.T, resp *http.Response, want string) {
	t.Helper()
	if got := readAll(t, resp); got != want {
		t.Fatal("the response body is not what the portal sends")
	}
}

func decodeBody(t *testing.T, resp *http.Response, v any) {
	t.Helper()
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatalf("the response is not the expected JSON: %v", err)
	}
}

// TestTokenInfo covers the GET /sso/token-info row: it answers 401, empty for a
// dead session and the expiry plus the authentication method for a live one.
func TestTokenInfo(t *testing.T) {
	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	session := p.NewSession("P1")

	resp := roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/token-info", "", session))
	requireStatus(t, resp, http.StatusOK)
	var got struct {
		ExpiresAt int64  `json:"expiresAt"`
		AMR       string `json:"amr"`
	}
	decodeBody(t, resp, &got)
	if want := p.Clock.Now().Add(15 * time.Minute).Unix(); got.ExpiresAt != want {
		t.Fatal("token-info does not report the session expiry")
	}
	if got.AMR != "smartid" {
		t.Fatalf("announced authentication method %q, want smartid", got.AMR)
	}

	// An unknown cookie and an expired session are both dead.
	resp = roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/token-info", "", "no-such-session"))
	requireStatus(t, resp, http.StatusUnauthorized)
	requireBody(t, resp, "")

	p.Expire(session)
	resp = roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/token-info", "", session))
	requireStatus(t, resp, http.StatusUnauthorized)
	requireBody(t, resp, "")
}

// TestRefresh covers the GET /sso/refresh row: it answers 401 for a dead
// session, and otherwise slides the expiry by the TTL without setting a cookie.
func TestRefresh(t *testing.T) {
	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	session := p.NewSession("P1")
	p.Clock.Advance(10 * time.Minute)

	resp := roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/refresh", "", session))
	requireStatus(t, resp, http.StatusOK)
	requireBody(t, resp, "")
	if got := resp.Header.Values("Set-Cookie"); len(got) != 0 {
		t.Fatalf("refresh set %d cookies, want none", len(got))
	}

	resp = roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/token-info", "", session))
	requireStatus(t, resp, http.StatusOK)
	var got struct {
		ExpiresAt int64 `json:"expiresAt"`
	}
	decodeBody(t, resp, &got)
	if want := p.Clock.Now().Add(15 * time.Minute).Unix(); got.ExpiresAt != want {
		t.Fatal("refresh did not move the expiry to now plus the TTL")
	}

	resp = roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/refresh", "", "no-such-session"))
	requireStatus(t, resp, http.StatusUnauthorized)
	requireBody(t, resp, "")

	p.Expire(session)
	resp = roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/refresh", "", session))
	requireStatus(t, resp, http.StatusUnauthorized)
	requireBody(t, resp, "")
}

// TestRefreshSlides shows that every refresh starts a fresh TTL from now, not
// from the old expiry and not from the session's start.
func TestRefreshSlides(t *testing.T) {
	p := newPortal(t)
	p.SetTTL(10 * time.Minute)
	session := p.NewSession("P1")

	expiry := func() int64 {
		t.Helper()
		resp := roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/token-info", "", session))
		requireStatus(t, resp, http.StatusOK)
		var got struct {
			ExpiresAt int64 `json:"expiresAt"`
		}
		decodeBody(t, resp, &got)
		return got.ExpiresAt
	}
	refresh := func() {
		t.Helper()
		resp := roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/refresh", "", session))
		requireStatus(t, resp, http.StatusOK)
		requireBody(t, resp, "")
	}

	began := p.Clock.Now()
	if got, want := expiry(), began.Add(10*time.Minute).Unix(); got != want {
		t.Fatal("a new session does not expire one TTL after it began")
	}

	p.Clock.Advance(9 * time.Minute)
	refresh()
	if got, want := expiry(), p.Clock.Now().Add(10*time.Minute).Unix(); got != want {
		t.Fatal("the first refresh did not slide the expiry")
	}

	p.Clock.Advance(9 * time.Minute)
	refresh()
	if got, want := expiry(), p.Clock.Now().Add(10*time.Minute).Unix(); got != want {
		t.Fatal("the second refresh did not slide the expiry")
	}
}

// TestCurrentUser covers the GET /api/auth/current-user row: the subject and
// its name, the representation type, no personal-code header needed, and 403
// for a dead session.
func TestCurrentUser(t *testing.T) {
	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	p.AddPerson("A", "Laps Lapsik")
	p.AddChild("P1", "A")
	session := p.NewSession("P1")

	if got := p.Subject(session); got != "P1" {
		t.Fatal("a new session is not on its principal")
	}

	var got struct {
		IDCode              string   `json:"idCode"`
		Name                string   `json:"name"`
		RepresentationTypes []string `json:"representationTypes"`
	}

	resp := roundTrip(t, p, testRequest(t, "GET", p.URL+"/api/auth/current-user", "", session))
	requireStatus(t, resp, http.StatusOK)
	decodeBody(t, resp, &got)
	if got.IDCode != "P1" {
		t.Fatal("current-user does not report the principal as the subject")
	}
	if got.Name != "Mari Maasikas" {
		t.Fatalf("current-user name %q, want Mari Maasikas", got.Name)
	}
	if len(got.RepresentationTypes) != 1 || got.RepresentationTypes[0] != "SELF" {
		t.Fatalf("representation types %v, want [SELF]", got.RepresentationTypes)
	}

	// A subject the portal changed by itself is reported as a child.
	p.SetSubject(session, "A")
	if got := p.Subject(session); got != "A" {
		t.Fatal("SetSubject did not change the subject")
	}
	resp = roundTrip(t, p, testRequest(t, "GET", p.URL+"/api/auth/current-user", "", session))
	requireStatus(t, resp, http.StatusOK)
	decodeBody(t, resp, &got)
	if got.IDCode != "A" {
		t.Fatal("current-user does not report the changed subject")
	}
	if got.Name != "Laps Lapsik" {
		t.Fatalf("current-user name %q, want Laps Lapsik", got.Name)
	}
	if len(got.RepresentationTypes) != 1 || got.RepresentationTypes[0] != "CHILD1" {
		t.Fatalf("representation types %v, want [CHILD1]", got.RepresentationTypes)
	}

	p.Expire(session)
	resp = roundTrip(t, p, testRequest(t, "GET", p.URL+"/api/auth/current-user", "", session))
	requireStatus(t, resp, http.StatusForbidden)
	requireBody(t, resp, "")
}

// TestSwitchCurrentUser covers the PUT /api/auth/current-user row: 403 for a
// dead session, 415 for a wrong content type, 400 for a wrong body, 200 for the
// principal or its child, and 404 for anybody else.
func TestSwitchCurrentUser(t *testing.T) {
	const contentType = "application/vnd.health-portal.current-user.put-request+json;version=1.0;charset=utf-8"

	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	p.AddPerson("A", "Laps Lapsik")
	p.AddPerson("X", "Someone Else")
	p.AddChild("P1", "A")
	session := p.NewSession("P1")

	switchBody := func(id string) string {
		return `{"id":{"root":"1.3.6.1.4.1.28284.6.2.2.1","extension":"` + id + `"}}`
	}
	put := func(session, mediaType, body string) *http.Response {
		t.Helper()
		req := testRequest(t, "PUT", p.URL+"/api/auth/current-user", body, session)
		if mediaType != "" {
			req.Header.Set("Content-Type", mediaType)
		}
		return roundTrip(t, p, req)
	}

	// A plain JSON content type is refused and nothing changes.
	resp := put(session, "application/json", switchBody("A"))
	requireStatus(t, resp, http.StatusUnsupportedMediaType)
	requireBody(t, resp, "")
	if got := p.Subject(session); got != "P1" {
		t.Fatal("a refused content type changed the subject")
	}

	// The body must be the representative object with the right OID root.
	for _, body := range []string{
		"not json",
		`{"id":{"root":"1.2.3","extension":"A"}}`,
		`{"id":{"root":"1.3.6.1.4.1.28284.6.2.2.1"}}`,
		`{"id":{"root":"1.3.6.1.4.1.28284.6.2.2.1","extension":""}}`,
		`{"extension":"A"}`,
	} {
		resp = put(session, contentType, body)
		requireStatus(t, resp, http.StatusBadRequest)
		requireBody(t, resp, "")
	}
	if got := p.Subject(session); got != "P1" {
		t.Fatal("a refused body changed the subject")
	}

	// A child of the principal may be taken.
	resp = put(session, contentType, switchBody("A"))
	requireStatus(t, resp, http.StatusOK)
	requireBody(t, resp, "")
	if got := p.Subject(session); got != "A" {
		t.Fatal("switching to a child did not change the subject")
	}

	// The principal may always be taken back.
	resp = put(session, contentType, switchBody("P1"))
	requireStatus(t, resp, http.StatusOK)
	requireBody(t, resp, "")
	if got := p.Subject(session); got != "P1" {
		t.Fatal("switching back to the principal did not change the subject")
	}

	// Anybody else is refused with the portal's own 404 body.
	p.SetSubject(session, "A")
	resp = put(session, contentType, switchBody("X"))
	requireStatus(t, resp, http.StatusNotFound)
	requireBody(t, resp, `{"code":"","params":{}}`)
	if got := p.Subject(session); got != "A" {
		t.Fatal("a refused identity changed the subject")
	}

	// A dead session cannot switch, whatever the request looks like.
	p.Expire(session)
	resp = put(session, contentType, switchBody("P1"))
	requireStatus(t, resp, http.StatusForbidden)
	requireBody(t, resp, "")
}

// repID is the id object of a representative entry.
type repID struct {
	Root      string `json:"root"`
	Extension string `json:"extension"`
}

// rep is one entry of a representatives answer.
type rep struct {
	ID         repID    `json:"id"`
	GivenName  string   `json:"givenName"`
	FamilyName string   `json:"familyName"`
	Types      []string `json:"types"`
}

// indexReps maps the answers by the id the portal put in them.
func indexReps(t *testing.T, entries []rep) map[string]rep {
	t.Helper()
	byID := make(map[string]rep, len(entries))
	for _, e := range entries {
		if _, seen := byID[e.ID.Extension]; seen {
			t.Fatal("the representatives answer holds one id twice")
		}
		byID[e.ID.Extension] = e
	}
	return byID
}

// TestRepresentatives covers the GET /api/auth/representatives row: 403 for a
// dead session, 400 without the personal-code header, the children for the
// principal, and the parents for a child.
func TestRepresentatives(t *testing.T) {
	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	p.AddPerson("A", "Laps Lapsik")
	p.AddPerson("B", "Teine Laps")
	p.AddPerson("Q", "Other Parent")
	p.AddChild("P1", "A")
	p.AddChild("P1", "B")
	p.AddChild("Q", "A")
	session := p.NewSession("P1")

	reps := func(session, code string) *http.Response {
		t.Helper()
		req := testRequest(t, "GET", p.URL+"/api/auth/representatives?type=TRUST,GRD,CHILD,TRUSTEE,GUARDIAN,MOTHER,FATHER", "", session)
		if code != "" {
			req.Header.Set("x-upp-personal-code", code)
		}
		return roundTrip(t, p, req)
	}
	var answer struct {
		Result []rep `json:"result"`
	}

	dead := p.NewSession("P1")
	p.Expire(dead)
	resp := reps(dead, "P1")
	requireStatus(t, resp, http.StatusForbidden)
	requireBody(t, resp, "")

	// The header may differ from the subject; only its presence is required.
	resp = reps(session, "")
	requireStatus(t, resp, http.StatusBadRequest)
	requireBody(t, resp, "")

	resp = reps(session, "ignored")
	requireStatus(t, resp, http.StatusOK)
	decodeBody(t, resp, &answer)
	byID := indexReps(t, answer.Result)
	if len(byID) != 2 {
		t.Fatalf("the principal has %d representatives, want 2", len(byID))
	}
	for _, want := range []struct {
		id     string
		given  string
		family string
		types  []string
	}{
		{"A", "Laps", "Lapsik", []string{"CHILD1"}},
		{"B", "Teine", "Laps", []string{"CHILD1"}},
	} {
		got, ok := byID[want.id]
		if !ok {
			t.Fatalf("the representatives of the principal do not hold the child %s", want.id)
		}
		if got.ID.Root != "1.3.6.1.4.1.28284.6.2.2.1" {
			t.Fatalf("the representative %s has the wrong OID root", want.id)
		}
		if got.GivenName != want.given || got.FamilyName != want.family {
			t.Fatalf("the representative %s has the wrong name split", want.id)
		}
		if len(got.Types) != 1 || got.Types[0] != want.types[0] {
			t.Fatalf("the representative %s has the wrong types", want.id)
		}
	}

	// A child sees the parents that may act for it.
	p.SetSubject(session, "A")
	resp = reps(session, "ignored")
	requireStatus(t, resp, http.StatusOK)
	decodeBody(t, resp, &answer)
	byID = indexReps(t, answer.Result)
	if len(byID) != 2 {
		t.Fatalf("the child has %d representatives, want 2", len(byID))
	}
	for _, want := range []struct {
		id     string
		given  string
		family string
	}{
		{"P1", "Mari", "Maasikas"},
		{"Q", "Other", "Parent"},
	} {
		got, ok := byID[want.id]
		if !ok {
			t.Fatalf("the representatives of the child do not hold the parent %s", want.id)
		}
		if got.GivenName != want.given || got.FamilyName != want.family {
			t.Fatalf("the parent %s has the wrong name split", want.id)
		}
		if len(got.Types) != 1 || got.Types[0] != "MOTHER1" {
			t.Fatalf("the parent %s has the wrong types", want.id)
		}
	}
}

// TestData covers the GET /api/... row: 403 for a dead session, 400 without
// the personal-code header, 403 in strict mode for a mismatched header, 406 for
// a wrong Accept, and the stored body (or the empty default) otherwise.
func TestData(t *testing.T) {
	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	p.AddPerson("A", "Laps Lapsik")
	p.AddChild("P1", "A")
	session := p.NewSession("P1")

	data := func(session, path, code, accept string) *http.Response {
		t.Helper()
		req := testRequest(t, "GET", p.URL+path, "", session)
		if code != "" {
			req.Header.Set("x-upp-personal-code", code)
		}
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		return roundTrip(t, p, req)
	}

	dead := p.NewSession("P1")
	p.Expire(dead)
	resp := data(dead, "/api/data", "P1", "")
	requireStatus(t, resp, http.StatusForbidden)
	requireBody(t, resp, "")

	resp = data(session, "/api/data", "", "")
	requireStatus(t, resp, http.StatusBadRequest)
	requireBody(t, resp, "")

	// Without stored data the answer names the subject and holds no items.
	resp = data(session, "/api/data", "P1", "")
	requireStatus(t, resp, http.StatusOK)
	requireBody(t, resp, `{"result":[],"subject":"P1"}`)

	// Stored data is returned as it was stored, per path and subject.
	p.SetData("/api/data", "P1", `{"hello":"world"}`)
	p.SetData("/api/data", "A", `{"other":"subject"}`)
	resp = data(session, "/api/data", "P1", "")
	requireStatus(t, resp, http.StatusOK)
	requireBody(t, resp, `{"hello":"world"}`)

	p.SetSubject(session, "A")
	resp = data(session, "/api/data", "A", "")
	requireStatus(t, resp, http.StatusOK)
	requireBody(t, resp, `{"other":"subject"}`)

	resp = data(session, "/api/elsewhere", "A", "")
	requireStatus(t, resp, http.StatusOK)
	requireBody(t, resp, `{"result":[],"subject":"A"}`)

	// Strict mode refuses a personal-code header that is not the subject.
	p.SetStrictPersonalCode(true)
	resp = data(session, "/api/data", "P1", "")
	requireStatus(t, resp, http.StatusForbidden)
	requireBody(t, resp, "")
	resp = data(session, "/api/data", "A", "")
	requireStatus(t, resp, http.StatusOK)
	p.SetStrictPersonalCode(false)

	// A required Accept is compared literally.
	p.RequireAccept("/api/data", "application/vnd.example+json")
	resp = data(session, "/api/data", "A", "")
	requireStatus(t, resp, http.StatusNotAcceptable)
	requireBody(t, resp, "")
	resp = data(session, "/api/data", "A", "application/vnd.example+json")
	requireStatus(t, resp, http.StatusOK)
	requireBody(t, resp, `{"other":"subject"}`)
}

// TestUnknownRoute covers the last row of the table: anything the portal does
// not serve is a 404, on every host, and every request is recorded even then.
func TestUnknownRoute(t *testing.T) {
	p := newPortal(t)

	resp := roundTrip(t, p, testRequest(t, "GET", p.URL+"/nope", "", ""))
	requireStatus(t, resp, http.StatusNotFound)
	requireBody(t, resp, "")
	records := p.Requests()
	if len(records) != 1 {
		t.Fatalf("the fake recorded %d requests, want 1", len(records))
	}
	if records[0].Path != "/nope" {
		t.Fatalf("recorded path %q, want /nope", records[0].Path)
	}

	for _, req := range []*http.Request{
		testRequest(t, "POST", p.URL+"/api/auth/current-user", "{}", ""),
		testRequest(t, "DELETE", p.URL+"/api/data", "", ""),
		testRequest(t, "GET", p.URL+"/", "", ""),
		testRequest(t, "GET", p.TARAURL+"/nope", "", ""),
		testRequest(t, "GET", p.GovSSOURL+"/nope", "", ""),
	} {
		resp := roundTrip(t, p, req)
		requireStatus(t, resp, http.StatusNotFound)
		requireBody(t, resp, "")
	}
}

// TestExpiryByClock covers the session lifetime: it ends when the fake clock
// passes the expiry, at once after Expire, and an unknown cookie names no
// session.
func TestExpiryByClock(t *testing.T) {
	p := newPortal(t)
	p.SetTTL(10 * time.Minute)
	session := p.NewSession("P1")

	tokenInfo := func(session string) *http.Response {
		t.Helper()
		return roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/token-info", "", session))
	}

	requireStatus(t, tokenInfo(session), http.StatusOK)
	p.Clock.Advance(10*time.Minute - time.Second)
	requireStatus(t, tokenInfo(session), http.StatusOK)
	p.Clock.Advance(2 * time.Second)
	requireStatus(t, tokenInfo(session), http.StatusUnauthorized)

	live := p.NewSession("P1")
	if got := p.Subject(live); got != "P1" {
		t.Fatal("a new session is not on its principal")
	}
	requireStatus(t, tokenInfo(live), http.StatusOK)
	p.Expire(live)
	requireStatus(t, tokenInfo(live), http.StatusUnauthorized)

	if got := p.Subject("no-such-session"); got != "" {
		t.Fatal("an unknown session has a subject")
	}
}

// TestUnknownHostFails covers the transport rule: the three fake hosts are
// served, and a request to any other host fails instead of reaching a network.
func TestUnknownHostFails(t *testing.T) {
	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	session := p.NewSession("P1")

	req := testRequest(t, "GET", "https://evil.test/sso/token-info", "", session)
	rt := p.Transport()
	if rt == nil {
		t.Fatal("Transport returned nil")
	}
	resp, err := rt.RoundTrip(req)
	if err == nil {
		if resp != nil {
			_ = resp.Body.Close()
		}
		t.Fatal("a request to an unknown host did not fail")
	}

	// The known hosts answer with a response, not with an error.
	requireStatus(t, roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/token-info", "", session)), http.StatusOK)
	requireStatus(t, roundTrip(t, p, testRequest(t, "GET", p.TARAURL+"/nope", "", "")), http.StatusNotFound)
	requireStatus(t, roundTrip(t, p, testRequest(t, "GET", p.GovSSOURL+"/nope", "", "")), http.StatusNotFound)

	// A request that could not be routed is still one the fake received.
	routed := false
	for _, rec := range p.Requests() {
		if rec.Host == "evil.test" {
			routed = true
		}
	}
	if !routed {
		t.Fatal("a request to an unknown host was not recorded")
	}
}

// TestEscapedPathRecorded covers the request log: the decoded path, the escaped
// path, the query, the header and ResetRequests.
func TestEscapedPathRecorded(t *testing.T) {
	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	session := p.NewSession("P1")

	req := testRequest(t, "GET", p.URL+"/api/doc/a%2Fb?q=1", "", session)
	req.Header.Set("x-upp-personal-code", "P1")
	resp := roundTrip(t, p, req)
	requireStatus(t, resp, http.StatusOK)
	requireBody(t, resp, `{"result":[],"subject":"P1"}`)

	records := p.Requests()
	if len(records) != 1 {
		t.Fatalf("the fake recorded %d requests, want 1", len(records))
	}
	rec := records[0]
	if rec.Host != "portal.test" {
		t.Fatalf("recorded host %q, want portal.test", rec.Host)
	}
	if rec.Method != "GET" {
		t.Fatalf("recorded method %q, want GET", rec.Method)
	}
	if rec.Path != "/api/doc/a/b" {
		t.Fatalf("recorded path %q, want the decoded path /api/doc/a/b", rec.Path)
	}
	if rec.EscapedPath != "/api/doc/a%2Fb" {
		t.Fatalf("recorded escaped path %q, want /api/doc/a%%2Fb", rec.EscapedPath)
	}
	if rec.RawQuery != "q=1" {
		t.Fatalf("recorded query %q, want q=1", rec.RawQuery)
	}
	if got := rec.Header.Get("x-upp-personal-code"); got != "P1" {
		t.Fatal("the recorded header does not hold the personal code that was sent")
	}

	p.ResetRequests()
	if got := len(p.Requests()); got != 0 {
		t.Fatalf("the fake recorded %d requests after a reset, want 0", got)
	}
}

// TestRequestsReturnsCopies covers the request log: what a caller does to a
// returned record or header must not change the log itself.
func TestRequestsReturnsCopies(t *testing.T) {
	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	session := p.NewSession("P1")

	req := testRequest(t, "GET", p.URL+"/api/data", "", session)
	req.Header.Set("x-upp-personal-code", "P1")
	requireStatus(t, roundTrip(t, p, req), http.StatusOK)

	records := p.Requests()
	if len(records) != 1 {
		t.Fatalf("the fake recorded %d requests, want 1", len(records))
	}
	records[0].Header.Set("x-upp-personal-code", "changed")
	records[0].Path = "/changed"
	records[0].Method = "POST"

	again := p.Requests()
	if got := again[0].Header.Get("x-upp-personal-code"); got != "P1" {
		t.Fatal("changing a returned header changed the request log")
	}
	if again[0].Path != "/api/data" || again[0].Method != "GET" {
		t.Fatal("changing a returned record changed the request log")
	}
}

// TestSwitchBodyIsStrict covers the exact switch body: capitalised keys, extra
// fields, repeated keys and anything after the object are all 400, and a body
// over the read limit is refused instead of being cut into valid JSON.
func TestSwitchBodyIsStrict(t *testing.T) {
	const contentType = "application/vnd.health-portal.current-user.put-request+json;version=1.0;charset=utf-8"
	const root = "1.3.6.1.4.1.28284.6.2.2.1"

	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	p.AddPerson("A", "Laps Lapsik")
	p.AddChild("P1", "A")
	session := p.NewSession("P1")

	put := func(body string) *http.Response {
		t.Helper()
		req := testRequest(t, "PUT", p.URL+"/api/auth/current-user", body, session)
		req.Header.Set("Content-Type", contentType)
		return roundTrip(t, p, req)
	}
	valid := `{"id":{"root":"` + root + `","extension":"A"}}`

	for name, body := range map[string]string{
		"capitalised keys":       `{"ID":{"Root":"` + root + `","Extension":"A"}}`,
		"extra id field":         `{"id":{"root":"` + root + `","extension":"A","other":"x"}}`,
		"extra top-level field":  `{"id":{"root":"` + root + `","extension":"A"},"other":1}`,
		"trailing garbage":       valid + "x",
		"a second object":        valid + valid,
		"repeated root":          `{"id":{"root":"` + root + `","root":"` + root + `","extension":"A"}}`,
		"a number as the target": `{"id":{"root":"` + root + `","extension":123}}`,
		"beyond the size limit":  valid + strings.Repeat(" ", 1<<20),
	} {
		t.Run(name, func(t *testing.T) {
			resp := put(body)
			requireStatus(t, resp, http.StatusBadRequest)
			requireBody(t, resp, "")
			if got := p.Subject(session); got != "P1" {
				t.Fatal("a refused body changed the subject")
			}
		})
	}

	// The exact body still switches, so the strictness is not a blanket refusal.
	requireStatus(t, put(valid), http.StatusOK)
	if got := p.Subject(session); got != "A" {
		t.Fatal("the exact switch body did not change the subject")
	}
}

// TestRefreshDoesNotReviveAnExpiredSession covers a refresh that reads the
// clock before it takes the state lock: an expiry that falls in that gap must
// not be overwritten, reviving a session that is dead.
func TestRefreshDoesNotReviveAnExpiredSession(t *testing.T) {
	p := newPortal(t)
	session := p.NewSession("P1")

	// The session lives for one more second, so a reading taken before the
	// advance below still sees it alive.
	p.mu.Lock()
	p.sessions[session].expires = p.Clock.Now().Add(time.Second)
	p.mu.Unlock()

	req := testRequest(t, "GET", p.URL+"/sso/refresh", "", session)

	// Hold the state lock: the handler reads the clock and then waits here.
	p.mu.Lock()
	done := make(chan *http.Response, 1)
	go func() {
		rec := httptest.NewRecorder()
		p.servePortal(rec, req)
		done <- rec.Result()
	}()
	// Give the handler time to read the clock and block on the state lock.
	time.Sleep(50 * time.Millisecond)
	p.Clock.Advance(10 * time.Second)
	p.mu.Unlock()

	var resp *http.Response
	select {
	case resp = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the refresh did not finish")
	}
	requireStatus(t, resp, http.StatusUnauthorized)

	// The session stays dead for every later request too.
	requireStatus(t, roundTrip(t, p, testRequest(t, "GET", p.URL+"/sso/token-info", "", session)), http.StatusUnauthorized)
}

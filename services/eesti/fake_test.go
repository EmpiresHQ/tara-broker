package eesti

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The exact origins of the offline eesti fixture: the synthetic portal host,
// the GovSSO issuer and TARA. Every request must name one of them exactly; the
// transport has no fallback.
const (
	fakeEestiOrigin       = "https://www.eesti.test"
	fakeEestiTARAOrigin   = "https://tara.test"
	fakeEestiGovSSOOrigin = "https://govsso.test"
	fakeEestiGovSSOHost   = "govsso.test"

	fakeEestiPhone       = "+37250000000"
	fakeEestiControlCode = "4321"

	fakeEestiLoginTTL  = 30 * time.Minute
	fakeEestiGovssoTTL = 15 * time.Minute

	fakeEestiLoginStartPath   = "/timur/oauth2/authorization/govsso"
	fakeEestiAuthenticatePath = "/timur/authenticate"
	fakeEestiUserinfoPath     = "/timur/jwt/userinfo"
	fakeEestiExtendPath       = "/timur/jwt/extend-jwt-session"

	fakeEestiCompanyCode = "EE12345678"

	eestiCompanyRefusalText = "bad_request: eesti.ee is acting as a company in this session; " +
		"switch back to yourself on the portal"
)

// eestiRecordedRequest is one request the fixture saw, including the injected
// clock reading at arrival. Headers are a copy and are never printed.
type eestiRecordedRequest struct {
	At     time.Time
	Origin string
	Method string
	Path   string
	Query  string
	Header http.Header
}

// eestiTARAAttempt is one TARA login page and what became of it.
type eestiTARAAttempt struct {
	csrf      string
	confirmed bool
	as        string
}

// eestiPortalSession is one authenticated portal session. The JWTTOKEN cookie
// identifies it in the sessions map; the /timur SESSION cookie must match too.
type eestiPortalSession struct {
	person string
	timur  string
}

// eestiFake scripts the GovSSO/TARA login chain and the portal session answers
// of eesti.ee on exact origins, using the injected fake clock. Every handler
// validates the request it is given; nothing falls through to a network.
type eestiFake struct {
	origin string
	clock  *fakeportal.FakeClock
	base   http.RoundTripper

	mu        sync.Mutex
	seq       int
	requests  []eestiRecordedRequest
	arrived   chan struct{}
	loginAs   string
	current   string
	attempts  map[string]*eestiTARAAttempt
	codes     map[string]string
	sessions  map[string]*eestiPortalSession
	lastJWT   string
	lastTimur string
	userMode  string
	failInfo  int
	failCount int
}

// newEestiFake builds the fixture with its clock at a fixed synthetic instant.
func newEestiFake(t *testing.T) *eestiFake {
	t.Helper()
	f := &eestiFake{
		origin:   fakeEestiOrigin,
		clock:    fakeportal.NewFakeClock(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)),
		attempts: make(map[string]*eestiTARAAttempt),
		codes:    make(map[string]string),
		sessions: make(map[string]*eestiPortalSession),
		arrived:  make(chan struct{}),
		userMode: "citizen",
	}
	f.base = fakeportal.Transport(map[string]http.Handler{
		fakeEestiOrigin:       http.HandlerFunc(f.servePortal),
		fakeEestiTARAOrigin:   http.HandlerFunc(f.serveTARA),
		fakeEestiGovSSOOrigin: http.HandlerFunc(f.serveGovSSO),
	})
	return f
}

// Transport returns the exact-origin transport of the fixture. It records
// every attempted request before dispatching, so a foreign origin is visible
// instead of silently missing.
func (f *eestiFake) Transport() http.RoundTripper { return eestiFakeTransport{f} }

type eestiFakeTransport struct{ f *eestiFake }

func (tr eestiFakeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r == nil || r.URL == nil {
		return nil, fmt.Errorf("eesti fake: request without a URL")
	}
	f := tr.f
	if f == nil {
		return nil, fmt.Errorf("eesti fake: transport has no fixture")
	}
	var header http.Header
	if r.Header != nil {
		header = r.Header.Clone()
	}
	origin := strings.ToLower(r.URL.Scheme) + "://" + strings.ToLower(r.URL.Host)
	f.mu.Lock()
	f.requests = append(f.requests, eestiRecordedRequest{
		At:     f.clock.Now(),
		Origin: origin,
		Method: r.Method,
		Path:   r.URL.Path,
		Query:  r.URL.RawQuery,
		Header: header,
	})
	arrived := f.arrived
	f.arrived = make(chan struct{})
	f.mu.Unlock()
	if arrived != nil {
		close(arrived)
	}
	if r.Body != nil {
		defer r.Body.Close()
	}
	return f.base.RoundTrip(r)
}

// tokenLocked returns a fresh synthetic value. Call it with f.mu held.
func (f *eestiFake) tokenLocked(prefix string) string {
	f.seq++
	return fmt.Sprintf("%s-%d", prefix, f.seq)
}

// Requests returns a copy of every request the fixture saw, in order.
func (f *eestiFake) Requests() []eestiRecordedRequest {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]eestiRecordedRequest, len(f.requests))
	for i, rec := range f.requests {
		if rec.Header != nil {
			rec.Header = rec.Header.Clone()
		}
		out[i] = rec
	}
	return out
}

// requestsTo returns the recorded requests of one exact origin, method and
// path.
func (f *eestiFake) requestsTo(origin, method, path string) []eestiRecordedRequest {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []eestiRecordedRequest
	for _, rec := range f.requests {
		if rec.Origin == origin && rec.Method == method && rec.Path == path {
			if rec.Header != nil {
				rec.Header = rec.Header.Clone()
			}
			out = append(out, rec)
		}
	}
	return out
}

// countOriginMethodPath counts the recorded requests of one exact origin,
// method and path.
func (f *eestiFake) countOriginMethodPath(origin, method, path string) int {
	return len(f.requestsTo(origin, method, path))
}

// WaitRequest blocks until a request with this method and path arrives, or
// fails after 2 seconds of real time. It prints only the method and path.
func (f *eestiFake) WaitRequest(t *testing.T, method, path string) {
	t.Helper()
	if f == nil {
		t.Fatal("WaitRequest needs a fixture")
	}
	if method == "" || path == "" {
		t.Fatal("WaitRequest needs a method and a path")
	}
	var deadline <-chan time.Time
	for {
		f.mu.Lock()
		arrived := f.arrived
		seen := false
		for _, rec := range f.requests {
			if rec.Method == method && rec.Path == path {
				seen = true
				break
			}
		}
		if arrived == nil {
			arrived = make(chan struct{})
			f.arrived = arrived
		}
		f.mu.Unlock()
		if seen {
			return
		}
		if deadline == nil {
			deadline = time.After(2 * time.Second)
		}
		select {
		case <-arrived:
		case <-deadline:
			t.Fatalf("no %s %s request arrived within 2s of real time", method, path)
		}
	}
}

// LoginAs records who confirms the next login.
func (f *eestiFake) LoginAs(id string) {
	if f == nil || id == "" {
		return
	}
	f.mu.Lock()
	f.loginAs = id
	f.mu.Unlock()
}

// Confirm marks the current TARA login page as confirmed by the person LoginAs
// named at this moment. A page without such a person stays pending.
func (f *eestiFake) Confirm() {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.loginAs == "" || f.current == "" {
		return
	}
	if a := f.attempts[f.current]; a != nil && !a.confirmed {
		a.confirmed = true
		a.as = f.loginAs
	}
}

// SetUserinfoMode chooses the GET /timur/jwt/userinfo answer: "citizen",
// "business" or "expired". The mode is global to the fixture so a test can
// simulate the portal switching the represented party or expiring the session.
func (f *eestiFake) SetUserinfoMode(t *testing.T, mode string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetUserinfoMode needs a fixture")
	}
	switch mode {
	case "citizen", "business", "expired":
	default:
		t.Fatalf("unknown eesti userinfo mode %q", mode)
	}
	f.mu.Lock()
	f.userMode = mode
	f.mu.Unlock()
}

// FailNextUserinfo makes the next count userinfo requests answer status. It
// models a partial failure right after an extension rotated the JWT cookie.
func (f *eestiFake) FailNextUserinfo(t *testing.T, status, count int) {
	t.Helper()
	if f == nil {
		t.Fatal("FailNextUserinfo needs a fixture")
	}
	if status < 400 || status > 599 {
		t.Fatalf("userinfo failure status %d is not an HTTP error status", status)
	}
	if count <= 0 {
		t.Fatalf("userinfo failure count %d must be positive", count)
	}
	f.mu.Lock()
	f.failInfo = status
	f.failCount = count
	f.mu.Unlock()
}

// latestJWTValue returns the synthetic JWTTOKEN cookie value of the latest
// portal session. Callers compare it and never print it.
func (f *eestiFake) latestJWTValue() string {
	if f == nil {
		return ""
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastJWT
}

// latestTimurValue returns the synthetic SESSION cookie value of the latest
// portal session. Callers compare it and never print it.
func (f *eestiFake) latestTimurValue() string {
	if f == nil {
		return ""
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastTimur
}

// liveSessionLocked returns the live session a request names, or false when
// either declared cookie is missing, unknown or mismatched. Call it with f.mu
// held.
func (f *eestiFake) liveSessionLocked(r *http.Request) (*eestiPortalSession, bool) {
	jwt, jerr := r.Cookie(jwtCookie)
	timur, serr := r.Cookie(sessionCookie)
	if jerr != nil || serr != nil || jwt.Value == "" || timur.Value == "" {
		return nil, false
	}
	s := f.sessions[jwt.Value]
	if s == nil || s.timur != timur.Value {
		return nil, false
	}
	return s, true
}

// servePortal routes the exact portal origin.
func (f *eestiFake) servePortal(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == fakeEestiLoginStartPath:
		f.servePortalLoginStart(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeEestiAuthenticatePath:
		f.servePortalAuthenticate(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeEestiUserinfoPath:
		f.serveUserinfo(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeEestiExtendPath:
		f.serveExtend(w, r)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// servePortalLoginStart starts the measured GovSSO chain. The measured start
// takes no query parameters.
func (f *eestiFake) servePortalLoginStart(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	challenge := f.tokenLocked("challenge")
	f.mu.Unlock()
	eestiRedirect(w, fakeEestiGovSSOOrigin+"/oauth2/auth?login_challenge="+url.QueryEscape(challenge))
}

// servePortalAuthenticate finishes the chain, creates the portal session and
// sets both measured cookies on their exact paths.
func (f *eestiFake) servePortalAuthenticate(w http.ResponseWriter, r *http.Request) {
	code := r.URL.Query().Get("code")
	if code == "" || r.URL.Query().Get("callback_url") != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	person, ok := f.codes[code]
	if ok {
		delete(f.codes, code)
	}
	if !ok || person == "" {
		f.mu.Unlock()
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	jwt := f.tokenLocked("jwt")
	timur := f.tokenLocked("timur")
	f.sessions[jwt] = &eestiPortalSession{person: person, timur: timur}
	f.lastJWT = jwt
	f.lastTimur = timur
	f.mu.Unlock()

	w.Header().Add("Set-Cookie", (&http.Cookie{
		Name: jwtCookie, Value: jwt, Path: "/", Secure: true, HttpOnly: true,
	}).String())
	w.Header().Add("Set-Cookie", (&http.Cookie{
		Name: sessionCookie, Value: timur, Path: "/timur", Secure: true, HttpOnly: true,
	}).String())
	eestiWriteHTML(w, "<html><body>eesti landing</body></html>")
}

// serveUserinfo answers GET /timur/jwt/userinfo. A missing session or either
// declared cookie answers the measured empty 400. The active mode selects a
// citizen answer, a business answer or the expired response.
func (f *eestiFake) serveUserinfo(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Accept") != acceptJSON {
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	if r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	now := f.clock.Now()
	f.mu.Lock()
	if f.failCount > 0 {
		status := f.failInfo
		f.failCount--
		f.mu.Unlock()
		w.WriteHeader(status)
		return
	}
	mode := f.userMode
	if mode == "expired" {
		f.mu.Unlock()
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	sess, ok := f.liveSessionLocked(r)
	if !ok {
		f.mu.Unlock()
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	person := sess.person
	f.mu.Unlock()

	kind := "CITIZEN"
	code := "EE" + person
	partyID := 123456
	if mode == "business" {
		kind = "BUSINESS"
		code = fakeEestiCompanyCode
		partyID = 654321
	}
	loginExpire := now.Add(fakeEestiLoginTTL).UnixMilli()
	govssoExpire := now.Add(fakeEestiGovssoTTL).Unix()
	body := fmt.Sprintf(
		`{"acr":"substantial","authMethod":"smartid","authenticatedAs":%q,`+
			`"currentTimestamp":%d,"firstName":"MARI","fullName":%q,"lastName":"MAASIKAS",`+
			`"hash":"synthetic-hash","loggedInDate":%d,"loginExpireDate":%d,`+
			`"personalCode":%q,"govsso":{"sessionId":"synthetic-session","expiration":%d},`+
			`"representedParty":{"id":%d,"type":%q,"code":%q}}`,
		"EE"+person, now.Unix(), testSubjectName, now.Add(-fakeEestiLoginTTL).UnixMilli(),
		loginExpire, "EE"+person, govssoExpire, partyID, kind, code)
	eestiWriteJSON(w, http.StatusOK, body)
}

// serveExtend answers GET /timur/jwt/extend-jwt-session: it issues a fresh
// JWTTOKEN and invalidates the old one at once. The /timur SESSION cookie is
// kept.
func (f *eestiFake) serveExtend(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Accept") != acceptJSON {
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	if r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	if f.userMode == "expired" {
		f.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	sess, ok := f.liveSessionLocked(r)
	if !ok {
		f.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	jwt, _ := r.Cookie(jwtCookie)
	newJWT := f.tokenLocked("jwt")
	delete(f.sessions, jwt.Value)
	f.sessions[newJWT] = &eestiPortalSession{person: sess.person, timur: sess.timur}
	f.lastJWT = newJWT
	f.mu.Unlock()

	w.Header().Add("Set-Cookie", (&http.Cookie{
		Name: jwtCookie, Value: newJWT, Path: "/", Secure: true, HttpOnly: true,
	}).String())
	w.WriteHeader(http.StatusOK)
}

// serveGovSSO routes the exact GovSSO origin.
func (f *eestiFake) serveGovSSO(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/oauth2/auth":
		if r.URL.Query().Get("login_challenge") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		value := f.tokenLocked("govsso-auth")
		f.mu.Unlock()
		w.Header().Add("Set-Cookie", (&http.Cookie{
			Name: "__Host-AUTH", Value: value, Path: "/", Secure: true, HttpOnly: true,
		}).String())
		eestiRedirect(w, fakeEestiTARAOrigin+"/auth/init?login_challenge="+
			url.QueryEscape(r.URL.Query().Get("login_challenge")))
	case r.Method == http.MethodGet && r.URL.Path == "/oauth2/callback":
		code := r.URL.Query().Get("code")
		if code == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		_, ok := f.codes[code]
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		eestiRedirect(w, f.origin+fakeEestiAuthenticatePath+"?code="+url.QueryEscape(code))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// serveTARA routes the exact TARA origin.
func (f *eestiFake) serveTARA(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/auth/init":
		f.serveTARAInit(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/auth/sid/qr-code/init":
		f.serveQRInit(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/auth/sid/qr-code/poll":
		f.serveQRPoll(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/auth/mid/init":
		f.serveMIDInit(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/auth/mid/poll":
		f.serveMIDPoll(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/auth/accept":
		f.serveAccept(w, r)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// serveTARAInit hands out TARA's login page with a fresh CSRF token and
// session cookie.
func (f *eestiFake) serveTARAInit(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("login_challenge") == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	csrf := f.tokenLocked("tara-csrf")
	session := f.tokenLocked("tara-session")
	f.attempts[session] = &eestiTARAAttempt{csrf: csrf}
	f.current = session
	f.mu.Unlock()
	w.Header().Add("Set-Cookie", (&http.Cookie{
		Name: sessionCookie, Value: session, Path: "/", Secure: true, HttpOnly: true,
	}).String())
	eestiWriteHTML(w, `<!DOCTYPE html><html><body><form id="sidQrCodeForm" method="post">`+
		`<input type="hidden" name="_csrf" value="`+csrf+`"/></form></body></html>`)
}

// attemptLocked returns the TARA attempt named by the request's SESSION
// cookie. Call it with f.mu held.
func (f *eestiFake) attemptLocked(r *http.Request) (*eestiTARAAttempt, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return nil, false
	}
	a := f.attempts[c.Value]
	if a == nil {
		return nil, false
	}
	return a, true
}

// postedAttemptLocked returns the TARA attempt of a form post whose _csrf
// matches the page's token. Call it with f.mu held after ParseForm.
func (f *eestiFake) postedAttemptLocked(r *http.Request) (*eestiTARAAttempt, bool) {
	a, ok := f.attemptLocked(r)
	if !ok || a.csrf == "" || r.PostFormValue("_csrf") != a.csrf {
		return nil, false
	}
	return a, true
}

func (f *eestiFake) serveQRInit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	_, ok := f.postedAttemptLocked(r)
	f.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	eestiWriteJSON(w, http.StatusOK, `{}`)
}

func (f *eestiFake) serveQRPoll(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Requested-With") != "XMLHttpRequest" ||
		r.Header.Get("Referer") != fakeEestiTARAOrigin+"/auth/sid/qr-code/init" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	f.mu.Lock()
	a, ok := f.attemptLocked(r)
	confirmed := ok && a.confirmed
	f.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if confirmed {
		eestiWriteJSON(w, http.StatusOK, `{"status":"COMPLETED"}`)
		return
	}
	eestiWriteJSON(w, http.StatusOK, `{"status":"PENDING"}`)
}

func (f *eestiFake) serveMIDInit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	_, ok := f.postedAttemptLocked(r)
	f.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.PostFormValue("telephone_number") == "" || r.PostFormValue("id_code") == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	eestiWriteHTML(w, `<html><body><p>Kontrollkood: `+fakeEestiControlCode+`</p></body></html>`)
}

func (f *eestiFake) serveMIDPoll(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Requested-With") != "XMLHttpRequest" ||
		r.Header.Get("Referer") != fakeEestiTARAOrigin+"/auth/mid/init" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	f.mu.Lock()
	a, ok := f.attemptLocked(r)
	confirmed := ok && a.confirmed
	f.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if confirmed {
		eestiWriteJSON(w, http.StatusOK, `{"name":"COMPLETED"}`)
		return
	}
	eestiWriteJSON(w, http.StatusOK, `{"name":"PENDING"}`)
}

func (f *eestiFake) serveAccept(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	a, ok := f.postedAttemptLocked(r)
	confirmed := ok && a.confirmed && a.as != ""
	var code string
	if confirmed {
		code = f.tokenLocked("accept-code")
		f.codes[code] = a.as
	}
	f.mu.Unlock()
	if !confirmed {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	eestiRedirect(w, fakeEestiGovSSOOrigin+"/oauth2/callback?code="+url.QueryEscape(code))
}

func eestiWriteJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func eestiWriteHTML(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, body)
}

func eestiRedirect(w http.ResponseWriter, target string) {
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusFound)
}

// eestiCookieValues parses the Cookie header of one recorded request into a
// name-to-value map. Callers compare values and never print them.
func eestiCookieValues(rec eestiRecordedRequest) map[string]string {
	out := make(map[string]string)
	if rec.Header == nil {
		return out
	}
	req := &http.Request{Header: rec.Header}
	for _, c := range req.Cookies() {
		out[c.Name] = c.Value
	}
	return out
}

// requireEestiBothCookies asserts that one request carried exactly the two
// declared session cookies with the expected values. It never prints a value.
func requireEestiBothCookies(t *testing.T, what string, rec eestiRecordedRequest, wantJWT, wantTimur string) {
	t.Helper()
	if what == "" {
		t.Fatal("requireEestiBothCookies needs a description")
	}
	if wantJWT == "" || wantTimur == "" {
		t.Fatal("the fixture has no session cookie values to compare with")
	}
	values := eestiCookieValues(rec)
	if len(values) != 2 {
		t.Fatalf("%s carried %d cookie(s), want exactly the two declared session cookies", what, len(values))
	}
	if got, ok := values[jwtCookie]; !ok || got != wantJWT {
		t.Fatalf("%s did not carry the expected JWTTOKEN cookie", what)
	}
	if got, ok := values[sessionCookie]; !ok || got != wantTimur {
		t.Fatalf("%s did not carry the expected /timur SESSION cookie", what)
	}
}

// requireEestiOnlyOrigins asserts that every request went to one of the three
// exact origins and that the portal saw only the declared session routes.
func requireEestiOnlyOrigins(t *testing.T, f *eestiFake, reqs []eestiRecordedRequest) {
	t.Helper()
	if f == nil {
		t.Fatal("requireEestiOnlyOrigins needs a fixture")
	}
	for _, rec := range reqs {
		switch rec.Origin {
		case f.origin:
			switch {
			case rec.Method == http.MethodGet && rec.Path == fakeEestiLoginStartPath:
			case rec.Method == http.MethodGet && rec.Path == fakeEestiAuthenticatePath:
			case rec.Method == http.MethodGet && rec.Path == fakeEestiUserinfoPath:
			case rec.Method == http.MethodGet && rec.Path == fakeEestiExtendPath:
			default:
				t.Fatalf("the lifecycle sent an undeclared portal request %s %s", rec.Method, rec.Path)
			}
		case fakeEestiGovSSOOrigin:
			switch {
			case rec.Method == http.MethodGet && rec.Path == "/oauth2/auth":
			case rec.Method == http.MethodGet && rec.Path == "/oauth2/callback":
			default:
				t.Fatalf("the lifecycle sent an undeclared GovSSO request %s %s", rec.Method, rec.Path)
			}
		case fakeEestiTARAOrigin:
			switch {
			case rec.Method == http.MethodGet && rec.Path == "/auth/init":
			case rec.Method == http.MethodPost && rec.Path == "/auth/sid/qr-code/init":
			case rec.Method == http.MethodGet && rec.Path == "/auth/sid/qr-code/poll":
			case rec.Method == http.MethodPost && rec.Path == "/auth/mid/init":
			case rec.Method == http.MethodGet && rec.Path == "/auth/mid/poll":
			case rec.Method == http.MethodPost && rec.Path == "/auth/accept":
			default:
				t.Fatalf("the lifecycle sent an undeclared TARA request %s %s", rec.Method, rec.Path)
			}
		default:
			t.Fatalf("the lifecycle sent a request to an unexpected origin %q", rec.Origin)
		}
	}
}

// requireEestiIdentity asserts the connected service reports the synthetic
// person as the logged-in principal with the exact wallet identity fields.
func requireEestiIdentity(t *testing.T, what string, st tara.Status, wantRelation string) {
	t.Helper()
	if what == "" {
		t.Fatal("requireEestiIdentity needs a description")
	}
	if st.State != tara.StateConnected {
		t.Fatalf("%s: state is %q, want connected", what, st.State)
	}
	if st.Principal == nil {
		t.Fatalf("%s: the connected service reports no principal", what)
	}
	if st.Principal.ID != testSubjectCode {
		t.Fatalf("%s: the principal is not the logged-in person", what)
	}
	if st.Principal.Name != testSubjectName {
		t.Fatalf("%s: the principal name does not match", what)
	}
	if st.Principal.Kind != "person" {
		t.Fatalf("%s: the principal kind is %q, want person", what, st.Principal.Kind)
	}
	if wantRelation != "" && st.Principal.Relation != wantRelation {
		t.Fatalf("%s: the principal relation is %q, want %q", what, st.Principal.Relation, wantRelation)
	}
}

// eestiLogin drives one advertised login offer through the fake GovSSO/TARA
// chain to a connected session of the synthetic identity.
func eestiLogin(t *testing.T, f *eestiFake, broker tara.Broker, offer authn.Offer) {
	t.Helper()
	if f == nil || broker == nil {
		t.Fatal("eestiLogin needs a fake and a broker")
	}
	if offer.Binding != "govsso" {
		t.Fatalf("the eesti binding is %q, want %q", offer.Binding, "govsso")
	}
	switch offer.Method {
	case tara.LoginSmartIDQR, tara.LoginMobileID:
	default:
		t.Fatalf("the eesti login offered unsupported method %q", offer.Method)
	}
	f.LoginAs(testSubjectCode)
	opts := tara.LoginOptions{Binding: offer.Binding, Method: offer.Method}
	if offer.Method == tara.LoginMobileID {
		opts.Phone = fakeEestiPhone
		opts.IDCode = testSubjectCode
	}
	id, err := broker.BeginLogin("eesti", opts)
	if err != nil {
		t.Fatalf("BeginLogin returned an error with code %q", tara.CodeOf(err))
	}
	if id == "" {
		t.Fatal("BeginLogin returned an empty attempt id")
	}
	pollPath := "/auth/sid/qr-code/poll"
	switch offer.Method {
	case tara.LoginSmartIDQR:
		f.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	case tara.LoginMobileID:
		pollPath = "/auth/mid/poll"
		f.WaitRequest(t, http.MethodPost, "/auth/mid/init")
		fakeportal.Eventually(t, func() bool {
			return broker.Login("eesti").ControlCode == fakeEestiControlCode
		})
	}
	f.Confirm()
	// Advance exactly to the single poll the provider is waiting for, then
	// freeze the clock: publication may lag the poll answer, and moving the
	// clock while it runs would put the proof's expiry and the recorded
	// success time at different instants.
	pollDue := f.clock.Now().Add(tara.LoginPoll)
	fakeportal.Eventually(t, func() bool {
		for _, at := range f.clock.PendingDeadlines() {
			if at.Equal(pollDue) {
				return true
			}
		}
		return false
	})
	f.clock.Advance(tara.LoginPoll)
	f.WaitRequest(t, http.MethodGet, pollPath)
	fakeportal.Eventually(t, func() bool {
		view := broker.Login("eesti")
		if view.State != "done" && view.State != "failed" {
			return false
		}
		st, err := broker.Status("eesti")
		return err == nil && st.State == tara.StateConnected &&
			st.Principal != nil && st.Principal.ID == testSubjectCode && !st.ExpiresAt.IsZero()
	})
	if view := broker.Login("eesti"); view.State != "done" {
		t.Fatalf("the login ended in state %q with code %q, want done", view.State, view.Code)
	}
}

// eestiRunTool runs one plugin tool through the broker as the self principal.
// It validates its arguments explicitly and reports whether the handler ran.
func eestiRunTool(t *testing.T, broker tara.Broker, svc *Service, tool, args string) (any, tara.Actor, error, bool) {
	t.Helper()
	if broker == nil || svc == nil {
		t.Fatal("eestiRunTool needs a broker and the service")
	}
	if tool == "" {
		t.Fatal("eestiRunTool needs a tool name")
	}
	if args == "" {
		t.Fatal("eestiRunTool needs an explicit argument object")
	}
	var chosen service.Tool
	found := false
	for _, candidate := range svc.Tools() {
		if candidate.Name == tool {
			chosen = candidate
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("the plugin offers no tool named %q", tool)
	}
	ran := false
	result, subject, err := broker.Run(context.Background(), svc.Name(), "",
		tara.RunHooks{ToolName: tool, Write: chosen.Write},
		func(ctx context.Context, op *tara.Op) (any, error) {
			ran = true
			return chosen.Handler(ctx, op, json.RawMessage(args))
		})
	return result, subject, err, ran
}

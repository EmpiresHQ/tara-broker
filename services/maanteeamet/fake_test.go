package maanteeamet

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
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The exact origins of the offline Maanteeamet fixture: the synthetic portal
// host, the identity broker GovSSO and TARA. Every request must name one of
// them exactly; the transport has no fallback.
const (
	fakeMntOrigin       = "https://eteenindus.mnt.test"
	fakeMntHost         = "eteenindus.mnt.test"
	fakeMntTARAOrigin   = "https://tara.test"
	fakeMntGovSSOOrigin = "https://govsso.test"
	fakeMntGovSSOHost   = "govsso.test"

	fakeMntPhone       = "+37250000000"
	fakeMntControlCode = "4321"

	fakeMntLoginStartPath   = "/oauth2/authorization/govsso"
	fakeMntAuthenticatePath = "/oauth2/callback"
	fakeMntMainPath         = "/main.jsf"
	fakeMntPagePath         = "/pages/main.jsf"
)

// mntCookieValues holds the four synthetic cookies of one logged-in fixture
// session. They are compared, never printed.
type mntCookieValues struct {
	JSessionID string
	ClientID   string
	RouteID    string
	CFBM       string
}

// mntRecordedRequest is one request the fixture saw, including the injected
// clock reading at arrival. Headers are a copy and are never printed.
type mntRecordedRequest struct {
	At     time.Time
	Origin string
	Method string
	Path   string
	Query  string
	Header http.Header
}

type mntTARAAttempt struct {
	csrf      string
	confirmed bool
	as        string
}

type mntPortalSession struct {
	person string
	mntCookieValues
}

// mntFake scripts the GovSSO/TARA login chain and the portal main page on
// exact origins, using the injected fake clock.
type mntFake struct {
	origin string
	clock  *fakeportal.FakeClock
	base   http.RoundTripper

	mu          sync.Mutex
	seq         int
	requests    []mntRecordedRequest
	arrived     chan struct{}
	loginAs     string
	current     string
	attempts    map[string]*mntTARAAttempt
	codes       map[string]string
	sessions    map[string]*mntPortalSession
	lastCookies mntCookieValues
	pageMode    string
}

func newMntFake(t *testing.T) *mntFake {
	t.Helper()
	f := &mntFake{
		origin:   fakeMntOrigin,
		clock:    fakeportal.NewFakeClock(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)),
		attempts: make(map[string]*mntTARAAttempt),
		codes:    make(map[string]string),
		sessions: make(map[string]*mntPortalSession),
		arrived:  make(chan struct{}),
		pageMode: "person",
	}
	f.base = fakeportal.Transport(map[string]http.Handler{
		fakeMntOrigin:       http.HandlerFunc(f.servePortal),
		fakeMntTARAOrigin:   http.HandlerFunc(f.serveTARA),
		fakeMntGovSSOOrigin: http.HandlerFunc(f.serveGovSSO),
	})
	return f
}

func (f *mntFake) Transport() http.RoundTripper { return mntFakeTransport{f} }

type mntFakeTransport struct{ f *mntFake }

func (tr mntFakeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r == nil || r.URL == nil {
		return nil, fmt.Errorf("maanteeamet fake: request without a URL")
	}
	f := tr.f
	var header http.Header
	if r.Header != nil {
		header = r.Header.Clone()
	}
	origin := strings.ToLower(r.URL.Scheme) + "://" + strings.ToLower(r.URL.Host)
	f.mu.Lock()
	f.requests = append(f.requests, mntRecordedRequest{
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

func (f *mntFake) tokenLocked(prefix string) string {
	f.seq++
	return fmt.Sprintf("%s-%d", prefix, f.seq)
}

func (f *mntFake) Requests() []mntRecordedRequest {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]mntRecordedRequest, len(f.requests))
	for i, rec := range f.requests {
		if rec.Header != nil {
			rec.Header = rec.Header.Clone()
		}
		out[i] = rec
	}
	return out
}

func (f *mntFake) requestsTo(origin, method, path string) []mntRecordedRequest {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []mntRecordedRequest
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

func (f *mntFake) countOriginMethodPath(origin, method, path string) int {
	return len(f.requestsTo(origin, method, path))
}

// waitRequestAfter waits until a request of method and path arrives after the
// recorded request boundary mark.
func (f *mntFake) waitRequestAfter(t *testing.T, mark int, method, path string) {
	t.Helper()
	if mark < 0 {
		mark = 0
	}
	fakeportal.Eventually(t, func() bool {
		reqs := f.Requests()
		for i := mark; i < len(reqs); i++ {
			if reqs[i].Method == method && reqs[i].Path == path {
				return true
			}
		}
		return false
	})
}

func (f *mntFake) WaitRequest(t *testing.T, method, path string) {
	t.Helper()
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

func (f *mntFake) LoginAs(id string) {
	if f == nil || id == "" {
		return
	}
	f.mu.Lock()
	f.loginAs = id
	f.mu.Unlock()
}

func (f *mntFake) Confirm() {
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

func (f *mntFake) SetPageMode(t *testing.T, mode string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetPageMode needs a fixture")
	}
	switch mode {
	case "person", "logged_out", "company", "missing_role", "missing_name", "missing_code",
		"missing_greeting", "notfound", "garbage", "both_markers",
		"hidden_login_input", "title_login", "hidden_logout", "hidden_ancestor_login", "partial_login":
	default:
		t.Fatalf("unknown maanteeamet page mode %q", mode)
	}
	f.mu.Lock()
	f.pageMode = mode
	f.mu.Unlock()
}

func (f *mntFake) latestCookies() mntCookieValues {
	if f == nil {
		return mntCookieValues{}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastCookies
}

func (f *mntFake) liveSessionLocked(r *http.Request) *mntPortalSession {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return nil
	}
	s := f.sessions[c.Value]
	if s == nil {
		return nil
	}
	for name, want := range map[string]string{
		clientCookie:     s.ClientID,
		routeCookie:      s.RouteID,
		cloudflareCookie: s.CFBM,
	} {
		got, err := r.Cookie(name)
		if err != nil || got.Value != want {
			return nil
		}
	}
	return s
}

func (f *mntFake) servePortal(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == fakeMntLoginStartPath:
		f.servePortalLoginStart(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeMntAuthenticatePath:
		f.servePortalAuthenticate(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeMntPagePath:
		f.serveMainPage(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeMntMainPath:
		// Measured: /main.jsf answers 302 to /pages/main.jsf?lang=et. The
		// plugin must call the page directly; the core client refuses redirects.
		mntRedirect(w, fakeMntOrigin+fakeMntPagePath+"?lang=et")
	case r.Method == http.MethodGet:
		// Measured: an unknown address gives 404 with a page that looks logged out.
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, loggedOutPageHTML())
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *mntFake) servePortalLoginStart(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	challenge := f.tokenLocked("challenge")
	f.mu.Unlock()
	mntRedirect(w, fakeMntGovSSOOrigin+"/oauth2/auth?login_challenge="+url.QueryEscape(challenge))
}

func (f *mntFake) servePortalAuthenticate(w http.ResponseWriter, r *http.Request) {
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
	cookies := mntCookieValues{
		JSessionID: f.tokenLocked("jsession"),
		ClientID:   f.tokenLocked("client"),
		RouteID:    f.tokenLocked("route"),
		CFBM:       f.tokenLocked("cfbm"),
	}
	f.sessions[cookies.JSessionID] = &mntPortalSession{person: person, mntCookieValues: cookies}
	f.lastCookies = cookies
	f.mu.Unlock()

	w.Header().Add("Set-Cookie", fmt.Sprintf("%s=%s; Path=/; Secure; HttpOnly", sessionCookie, cookies.JSessionID))
	w.Header().Add("Set-Cookie", fmt.Sprintf("%s=%s; Path=/; Secure; HttpOnly", clientCookie, cookies.ClientID))
	w.Header().Add("Set-Cookie", fmt.Sprintf("%s=%s; Path=/; Secure; HttpOnly", routeCookie, cookies.RouteID))
	w.Header().Add("Set-Cookie", fmt.Sprintf("%s=%s; Domain=.%s; Path=/; Secure; HttpOnly", cloudflareCookie, cookies.CFBM, fakeMntHost))
	// An undeclared cookie must never be persisted by the core jar.
	w.Header().Add("Set-Cookie", "OTHER=synthetic; Path=/; Secure")
	mntWriteHTML(w, http.StatusOK, "<!DOCTYPE html><html><body>Maanteeamet landing</body></html>")
}

func (f *mntFake) serveMainPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if r.Header.Get("Accept") != acceptHTML {
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	f.mu.Lock()
	mode := f.pageMode
	sess := f.liveSessionLocked(r)
	f.mu.Unlock()

	if mode == "notfound" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, loggedOutPageHTML())
		return
	}
	if mode == "partial_login" {
		mntWriteHTML(w, http.StatusPartialContent, loggedOutPageHTML())
		return
	}
	if sess == nil {
		mntWriteHTML(w, http.StatusOK, loggedOutPageHTML())
		return
	}
	var body string
	switch mode {
	case "person":
		body = loggedInHTML(testSubjectName, testSubjectName, testSubjectCode, pageOptions{})
	case "company":
		body = loggedInHTML(fakeCompanyName, testSubjectName, testSubjectCode, pageOptions{})
	case "logged_out":
		body = loggedOutPageHTML()
	case "missing_role":
		body = loggedInHTML(testSubjectName, testSubjectName, testSubjectCode, pageOptions{noRole: true})
	case "missing_name":
		body = loggedInHTML(testSubjectName, testSubjectName, testSubjectCode, pageOptions{noName: true})
	case "missing_code":
		body = loggedInHTML(testSubjectName, testSubjectName, testSubjectCode, pageOptions{noCode: true})
	case "missing_greeting":
		body = loggedInHTML(testSubjectName, testSubjectName, testSubjectCode, pageOptions{noGreeting: true})
	case "both_markers":
		body = `<html><body><button>Väljun</button><button>SISENEN</button></body></html>`
	case "garbage":
		body = "not html " + testMarker
	case "hidden_login_input":
		body = `<html><body><input type="hidden" value="SISENEN"></body></html>`
	case "title_login":
		body = `<html><head><title>SISENEN</title></head><body></body></html>`
	case "hidden_logout":
		body = loggedInHTML(testSubjectName, testSubjectName, testSubjectCode, pageOptions{noLogout: true})
		body = strings.Replace(body, "</form>", `<input type="hidden" value="Väljun"></form>`, 1)
	case "hidden_ancestor_login":
		body = `<html><body><div hidden><button>SISENEN</button></div></body></html>`
	default:
		body = loggedInHTML(testSubjectName, testSubjectName, testSubjectCode, pageOptions{})
	}
	body = strings.Replace(body, "</body>", strings.Repeat(`<div class="pad"></div>`, 2500)+"</body>", 1)
	mntWriteHTML(w, http.StatusOK, body)
}

func loggedOutPageHTML() string {
	return `<!DOCTYPE html><html><body><form id="header"><button type="submit">SISENEN</button></form><p>Logi sisse</p></body></html>`
}

func (f *mntFake) serveGovSSO(w http.ResponseWriter, r *http.Request) {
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
		mntRedirect(w, fakeMntTARAOrigin+"/auth/init?login_challenge="+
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
		mntRedirect(w, f.origin+fakeMntAuthenticatePath+"?code="+url.QueryEscape(code))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *mntFake) serveTARA(w http.ResponseWriter, r *http.Request) {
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

func (f *mntFake) serveTARAInit(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("login_challenge") == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	csrf := f.tokenLocked("tara-csrf")
	session := f.tokenLocked("tara-session")
	f.attempts[session] = &mntTARAAttempt{csrf: csrf}
	f.current = session
	f.mu.Unlock()
	w.Header().Add("Set-Cookie", (&http.Cookie{
		Name: "SESSION", Value: session, Path: "/", Secure: true, HttpOnly: true,
	}).String())
	// The live TARA login page is large (over 64 KiB); the broker's HTML route
	// must carry it within the 1 MiB limit.
	page := `<!DOCTYPE html><html><body><form id="sidQrCodeForm" method="post">` +
		`<input type="hidden" name="_csrf" value="` + csrf + `"/>` +
		`<button type="submit">ID-kaart</button></form>` +
		strings.Repeat(`<div class="pad">TARA</div>`, 5000) +
		`</body></html>`
	mntWriteHTML(w, http.StatusOK, page)
}

func (f *mntFake) attemptLocked(r *http.Request) (*mntTARAAttempt, bool) {
	c, err := r.Cookie("SESSION")
	if err != nil || c.Value == "" {
		return nil, false
	}
	a := f.attempts[c.Value]
	if a == nil {
		return nil, false
	}
	return a, true
}

func (f *mntFake) postedAttemptLocked(r *http.Request) (*mntTARAAttempt, bool) {
	a, ok := f.attemptLocked(r)
	if !ok || a.csrf == "" || r.PostFormValue("_csrf") != a.csrf {
		return nil, false
	}
	return a, true
}

func (f *mntFake) serveQRInit(w http.ResponseWriter, r *http.Request) {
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
	mntWriteJSON(w, http.StatusOK, `{}`)
}

func (f *mntFake) serveQRPoll(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Requested-With") != "XMLHttpRequest" ||
		r.Header.Get("Referer") != fakeMntTARAOrigin+"/auth/sid/qr-code/init" {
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
		mntWriteJSON(w, http.StatusOK, `{"status":"COMPLETED"}`)
		return
	}
	mntWriteJSON(w, http.StatusOK, `{"status":"PENDING"}`)
}

func (f *mntFake) serveMIDInit(w http.ResponseWriter, r *http.Request) {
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
	mntWriteHTML(w, http.StatusOK, `<html><body><p>Kontrollkood: `+fakeMntControlCode+`</p></body></html>`)
}

func (f *mntFake) serveMIDPoll(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Requested-With") != "XMLHttpRequest" ||
		r.Header.Get("Referer") != fakeMntTARAOrigin+"/auth/mid/init" {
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
		mntWriteJSON(w, http.StatusOK, `{"name":"COMPLETED"}`)
		return
	}
	mntWriteJSON(w, http.StatusOK, `{"name":"PENDING"}`)
}

func (f *mntFake) serveAccept(w http.ResponseWriter, r *http.Request) {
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
	mntRedirect(w, fakeMntGovSSOOrigin+"/oauth2/callback?code="+url.QueryEscape(code))
}

func mntWriteJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func mntWriteHTML(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func mntRedirect(w http.ResponseWriter, target string) {
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusFound)
}

func mntCookiesOf(rec mntRecordedRequest) map[string]string {
	out := make(map[string]string)
	for _, c := range (&http.Request{Header: rec.Header}).Cookies() {
		out[c.Name] = c.Value
	}
	return out
}

func requireMntOnlySessionCookies(t *testing.T, what string, rec mntRecordedRequest, want mntCookieValues) {
	t.Helper()
	if want.JSessionID == "" || want.ClientID == "" || want.RouteID == "" || want.CFBM == "" {
		t.Fatal("the fixture has no complete session cookie set to compare with")
	}
	got := mntCookiesOf(rec)
	if len(got) != 4 {
		t.Fatalf("%s carried %d cookie(s), want exactly the four declared cookies", what, len(got))
	}
	if got[sessionCookie] != want.JSessionID || got[clientCookie] != want.ClientID ||
		got[routeCookie] != want.RouteID || got[cloudflareCookie] != want.CFBM {
		t.Fatalf("%s did not carry the portal's own session cookies", what)
	}
}

func requireMntNoForbiddenHeaders(t *testing.T, reqs []mntRecordedRequest) {
	t.Helper()
	for _, rec := range reqs {
		if rec.Header == nil {
			continue
		}
		if rec.Header.Get("Represented-Id") != "" || rec.Header.Get("X-XSRF-TOKEN") != "" {
			t.Fatal("a request carried an undeclared identity or CSRF header")
		}
	}
}

func requireMntOnlyOrigins(t *testing.T, f *mntFake, reqs []mntRecordedRequest) {
	t.Helper()
	if f == nil {
		t.Fatal("requireMntOnlyOrigins needs a fixture")
	}
	requireMntNoForbiddenHeaders(t, reqs)
	for _, rec := range reqs {
		switch rec.Origin {
		case f.origin:
			switch {
			case rec.Method == http.MethodGet && rec.Path == fakeMntLoginStartPath:
			case rec.Method == http.MethodGet && rec.Path == fakeMntAuthenticatePath:
			case rec.Method == http.MethodGet && rec.Path == fakeMntPagePath:
			default:
				t.Fatalf("the lifecycle sent an undeclared portal request %s %s", rec.Method, rec.Path)
			}
		case fakeMntGovSSOOrigin:
			switch {
			case rec.Method == http.MethodGet && rec.Path == "/oauth2/auth":
			case rec.Method == http.MethodGet && rec.Path == "/oauth2/callback":
			default:
				t.Fatalf("the lifecycle sent an undeclared GovSSO request %s %s", rec.Method, rec.Path)
			}
		case fakeMntTARAOrigin:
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

func requireMntIdentity(t *testing.T, what string, st tara.Status, wantRelation string) {
	t.Helper()
	if st.State != tara.StateConnected {
		t.Fatalf("%s: state is %q, want connected", what, st.State)
	}
	if st.Principal == nil {
		t.Fatalf("%s: the connected service reports no principal", what)
	}
	if st.Principal.ID != testSubjectCode || st.Principal.Name != testSubjectName {
		t.Fatalf("%s: the principal is not the logged-in synthetic person", what)
	}
	if st.Principal.Kind != "person" {
		t.Fatalf("%s: principal kind is %q, want person", what, st.Principal.Kind)
	}
	if wantRelation != "" && st.Principal.Relation != wantRelation {
		t.Fatalf("%s: principal relation is %q, want %q", what, st.Principal.Relation, wantRelation)
	}
}

func mntStatusNow(t *testing.T, broker tara.Broker, what string) tara.Status {
	t.Helper()
	st, err := broker.Status("maanteeamet")
	if err != nil {
		t.Fatalf("%s: Status returned an error with code %q", what, tara.CodeOf(err))
	}
	return st
}

func mntOffer(t *testing.T, broker tara.Broker, method tara.LoginMethod) authn.Offer {
	t.Helper()
	st := mntStatusNow(t, broker, "offer lookup")
	for _, offer := range st.Offers {
		if offer.Binding == "govsso" && offer.Method == method {
			return offer
		}
	}
	t.Fatalf("the maanteeamet service does not offer login method %q", method)
	return authn.Offer{}
}

func mntLogin(t *testing.T, f *mntFake, broker tara.Broker, offer authn.Offer) {
	t.Helper()
	view := mntAttempt(t, f, broker, offer)
	if view.State != "done" {
		t.Fatalf("the login ended in state %q with code %q, want done", view.State, view.Code)
	}
	fakeportal.Eventually(t, func() bool {
		st, err := broker.Status("maanteeamet")
		return err == nil && st.State == tara.StateConnected &&
			st.Principal != nil && st.Principal.ID == testSubjectCode && !st.ExpiresAt.IsZero()
	})
}

func mntAttempt(t *testing.T, f *mntFake, broker tara.Broker, offer authn.Offer) tara.LoginView {
	t.Helper()
	if f == nil || broker == nil {
		t.Fatal("mntAttempt needs a fake and a broker")
	}
	if offer.Binding != "govsso" {
		t.Fatalf("the maanteeamet binding is %q, want govsso", offer.Binding)
	}
	f.LoginAs(testSubjectCode)
	opts := tara.LoginOptions{Binding: offer.Binding, Method: offer.Method}
	if offer.Method == tara.LoginMobileID {
		opts.Phone = fakeMntPhone
		opts.IDCode = testSubjectCode
	}
	mark := len(f.Requests())
	id, err := broker.BeginLogin("maanteeamet", opts)
	if err != nil {
		t.Fatalf("BeginLogin returned an error with code %q", tara.CodeOf(err))
	}
	if id == "" {
		t.Fatal("BeginLogin returned an empty attempt id")
	}
	pollPath := "/auth/sid/qr-code/poll"
	switch offer.Method {
	case tara.LoginSmartIDQR:
		f.waitRequestAfter(t, mark, http.MethodPost, "/auth/sid/qr-code/init")
	case tara.LoginMobileID:
		pollPath = "/auth/mid/poll"
		f.waitRequestAfter(t, mark, http.MethodPost, "/auth/mid/init")
		fakeportal.Eventually(t, func() bool {
			return broker.Login("maanteeamet").ControlCode == fakeMntControlCode
		})
	}
	f.Confirm()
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
	f.waitRequestAfter(t, mark, http.MethodGet, pollPath)
	fakeportal.Eventually(t, func() bool {
		view := broker.Login("maanteeamet")
		return view.State == "done" || view.State == "failed"
	})
	return broker.Login("maanteeamet")
}

func mntRunTool(t *testing.T, broker tara.Broker, svc *Service, tool, args string) (any, tara.Actor, error, bool) {
	t.Helper()
	if broker == nil || svc == nil {
		t.Fatal("mntRunTool needs a broker and the service")
	}
	if tool == "" {
		t.Fatal("mntRunTool needs a tool name")
	}
	if args == "" {
		t.Fatal("mntRunTool needs an explicit argument object")
	}
	chosen := taratest.ToolNamed(t, svc, tool)
	ran := false
	result, subject, err := broker.Run(context.Background(), svc.Name(), "",
		tara.RunHooks{ToolName: tool, Write: chosen.Write},
		func(ctx context.Context, op *tara.Op) (any, error) {
			ran = true
			return chosen.Handler(ctx, op, json.RawMessage(args))
		})
	return result, subject, err, ran
}

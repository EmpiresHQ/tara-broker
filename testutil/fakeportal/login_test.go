package fakeportal

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

// csrfValueRe reads the CSRF token out of TARA's login page.
var csrfValueRe = regexp.MustCompile(`name="_csrf" value="([^"]+)"`)

// Every failure message of this file names a method, a path or a status, and
// nothing else. A login carries CSRF tokens, Smart-ID session tokens, session
// cookies and personal codes, and no diagnostic may print one of those.

// loginBrowser returns a browser that only talks to the fake: the portal's
// transport, a standard cookie jar, and redirects followed as a browser does.
func loginBrowser(t *testing.T, p *Portal) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal("the cookie jar could not be built")
	}
	return &http.Client{Transport: p.Transport(), Jar: jar}
}

// noRedirectBrowser is loginBrowser with the redirects left to the test.
func noRedirectBrowser(t *testing.T, p *Portal) *http.Client {
	t.Helper()
	c := loginBrowser(t, p)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

// browserSend sends req and returns the final URL, the status and the body. The
// final URL and the body stay with the caller: a failure here names the method
// and the path only.
func browserSend(t *testing.T, c *http.Client, req *http.Request) (final string, status int, body string) {
	t.Helper()
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s got no answer", req.Method, req.URL.Path)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("the answer to %s %s could not be read", req.Method, req.URL.Path)
	}
	return resp.Request.URL.String(), resp.StatusCode, string(raw)
}

// browserRequest builds one request of the login flow. A non-nil form is sent
// as a urlencoded body.
func browserRequest(t *testing.T, method, rawURL string, form url.Values) *http.Request {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, rawURL, body)
	if err != nil {
		t.Fatalf("a %s request could not be built", method)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return req
}

// redirectOf sends req without following and returns the status of the answer
// and its Location. Only the caller sees the Location.
func redirectOf(t *testing.T, c *http.Client, req *http.Request) (status int, location string) {
	t.Helper()
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s got no answer", req.Method, req.URL.Path)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, resp.Header.Get("Location")
}

// reachTARA walks the chain from the portal's login start to TARA's login page
// and returns the CSRF token the page carries.
func reachTARA(t *testing.T, p *Portal, c *http.Client) string {
	t.Helper()
	start := p.URL + "/sso/login?redirect_uri=" + url.QueryEscape(p.URL+landingPath)
	final, status, body := browserSend(t, c, browserRequest(t, http.MethodGet, start, nil))
	if status != http.StatusOK {
		t.Fatalf("the login chain ended with status %d, want 200", status)
	}
	if !strings.HasPrefix(final, p.TARAURL+"/auth/init") {
		t.Fatal("the login chain did not end on TARA's login page")
	}
	m := csrfValueRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("TARA's login page carries no CSRF token")
	}
	return m[1]
}

// startQRInit posts TARA's QR init the way the login page does.
func startQRInit(t *testing.T, p *Portal, c *http.Client, csrf string) {
	t.Helper()
	form := url.Values{"_csrf": {csrf}, "remember": {"on"}}
	_, status, body := browserSend(t, c, browserRequest(t, http.MethodPost, p.TARAURL+"/auth/sid/qr-code/init", form))
	if status != http.StatusOK {
		t.Fatalf("the QR init answered %d, want 200", status)
	}
	if body != "{}" {
		t.Fatal("the QR init does not answer {}")
	}
}

// pollQR sends one QR poll. A non-empty sessionToken is added to the query, as
// the login page does once it has seen a device link.
func pollQR(t *testing.T, c *http.Client, p *Portal, sessionToken string) (status int, body string) {
	t.Helper()
	target := p.TARAURL + "/auth/sid/qr-code/poll"
	if sessionToken != "" {
		target += "?sessionToken=" + url.QueryEscape(sessionToken)
	}
	req := browserRequest(t, http.MethodGet, target, nil)
	req.Header.Set("Referer", p.TARAURL+"/auth/sid/qr-code/init")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	_, status, body = browserSend(t, c, req)
	return status, body
}

// mustPoll sends one poll that has to answer 200 with JSON.
func mustPoll(t *testing.T, c *http.Client, p *Portal, sessionToken string) string {
	t.Helper()
	status, body := pollQR(t, c, p, sessionToken)
	if status != http.StatusOK {
		t.Fatalf("a poll answered %d, want 200", status)
	}
	return body
}

// qrAnswer is the part of a QR poll answer the tests look at.
type qrAnswer struct {
	Status     string  `json:"status"`
	DeviceLink *string `json:"deviceLink"`
}

// decodeQR decodes a QR poll answer. A failure never prints the answer: a
// device link carries a token.
func decodeQR(t *testing.T, body string) qrAnswer {
	t.Helper()
	var got qrAnswer
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal("the QR poll answer is not JSON")
	}
	return got
}

// linkParam returns one query parameter of a device link.
func linkParam(t *testing.T, link, name string) string {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal("the device link does not parse")
	}
	return u.Query().Get(name)
}

// isHTMLEntry reports whether body is the page TARA answers instead of JSON.
func isHTMLEntry(body string) bool {
	return strings.HasPrefix(strings.TrimSpace(body), "<")
}

// browserCookie returns the value of the session cookie the browser holds for
// the portal. It is a session token: no failure message ever prints it.
func browserCookie(t *testing.T, p *Portal, c *http.Client) string {
	t.Helper()
	u, err := url.Parse(p.URL)
	if err != nil {
		t.Fatal("the portal URL does not parse")
	}
	for _, ck := range c.Jar.Cookies(u) {
		if ck.Name == sessionCookieName {
			return ck.Value
		}
	}
	return ""
}

// loginCode returns the code the portal's callback was last given. It is a
// token: no failure message ever prints it.
func loginCode(t *testing.T, p *Portal) string {
	t.Helper()
	code := ""
	for _, rec := range p.Requests() {
		if rec.Host != portalHost || rec.Path != "/sso/callback" {
			continue
		}
		u, err := url.Parse("/?" + rec.RawQuery)
		if err != nil {
			continue
		}
		if c := u.Query().Get("code"); c != "" {
			code = c
		}
	}
	return code
}

// confirmedSetup walks one login to TARA's login page and starts the QR
// exchange, which is where the poll tests begin.
func confirmedSetup(t *testing.T) (*Portal, *http.Client, string) {
	t.Helper()
	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	p.LoginAs("P1")
	c := loginBrowser(t, p)
	csrf := reachTARA(t, p, c)
	startQRInit(t, p, c, csrf)
	return p, c, csrf
}

// completeLogin walks one whole login: the chain to TARA, the confirmation and
// the accept step back onto the portal.
func completeLogin(t *testing.T, p *Portal, c *http.Client) {
	t.Helper()
	csrf := reachTARA(t, p, c)
	startQRInit(t, p, c, csrf)
	p.Confirm()
	final, status, _ := browserSend(t, c, browserRequest(t, http.MethodPost, p.TARAURL+"/auth/accept", url.Values{"_csrf": {csrf}}))
	if status != http.StatusOK {
		t.Fatalf("the accept step answered %d, want 200", status)
	}
	if final != p.URL+landingPath {
		t.Fatal("the chain did not end on the portal's landing page")
	}
}

// TestLoginChainHappyPath walks the whole chain the way a browser would: the
// portal hands over to GovSSO, GovSSO to TARA, the QR code is polled until the
// phone confirms, and the accept step lands on the portal with a live session.
// The session is then used through the browser itself, not handed in.
func TestLoginChainHappyPath(t *testing.T) {
	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	p.LoginAs("P1")
	c := loginBrowser(t, p)

	csrf := reachTARA(t, p, c)
	startQRInit(t, p, c, csrf)

	status, body := pollQR(t, c, p, "")
	if status != http.StatusOK {
		t.Fatalf("the first poll answered %d, want 200", status)
	}
	if got := decodeQR(t, body); got.DeviceLink != nil {
		t.Fatal("the first poll already shows a device link")
	}

	_, body = pollQR(t, c, p, "")
	link := decodeQR(t, body).DeviceLink
	if link == nil || *link == "" {
		t.Fatal("a later poll shows no device link")
	}
	token := linkParam(t, *link, "sessionToken")
	if token == "" {
		t.Fatal("the device link names no Smart-ID session")
	}

	p.Confirm()
	_, body = pollQR(t, c, p, token)
	if got := decodeQR(t, body).Status; got != "COMPLETED" {
		t.Fatalf("the poll after the confirmation reports %q, want COMPLETED", got)
	}

	final, status, body := browserSend(t, c, browserRequest(t, http.MethodPost, p.TARAURL+"/auth/accept", url.Values{"_csrf": {csrf}}))
	if status != http.StatusOK {
		t.Fatalf("the chain ended with status %d, want 200", status)
	}
	if final != p.URL+landingPath {
		t.Fatal("the chain did not end on the portal's landing page")
	}
	if body != portalLandingPage {
		t.Fatal("the landing page is not the portal's shell")
	}

	session := p.LastSession()
	if session == "" {
		t.Fatal("the login created no session")
	}
	held := browserCookie(t, p, c)
	if held == "" {
		t.Fatal("the browser holds no portal session cookie")
	}
	if held != session {
		t.Fatal("the browser's session cookie is not the session the login created")
	}
	if got := p.Subject(session); got != "P1" {
		t.Fatal("the session does not resolve to the person that logged in")
	}

	_, status, _ = browserSend(t, c, browserRequest(t, http.MethodGet, p.URL+"/sso/token-info", nil))
	if status != http.StatusOK {
		t.Fatalf("the portal does not accept the browser's session: status %d", status)
	}
}

// TestFirstPollHasNullLink covers the first row of the poll: the device link is
// not there yet.
func TestFirstPollHasNullLink(t *testing.T) {
	p, c, _ := confirmedSetup(t)

	status, body := pollQR(t, c, p, "")
	if status != http.StatusOK {
		t.Fatalf("the first poll answered %d, want 200", status)
	}
	if want := `{"status":"PENDING","deviceLink":null}`; body != want {
		t.Fatal("the first poll does not answer a pending status with a null device link")
	}
}

// TestLinkRotates covers the later polls: each one shows the device link with a
// different authentication code.
func TestLinkRotates(t *testing.T) {
	p, c, _ := confirmedSetup(t)

	if _, body := pollQR(t, c, p, ""); decodeQR(t, body).DeviceLink != nil {
		t.Fatal("the first poll already shows a device link")
	}

	first := decodeQR(t, mustPoll(t, c, p, "")).DeviceLink
	second := decodeQR(t, mustPoll(t, c, p, "")).DeviceLink
	if first == nil || second == nil {
		t.Fatal("a poll after the first shows no device link")
	}
	if *first == *second {
		t.Fatal("two polls showed the same device link")
	}
	for _, link := range []string{*first, *second} {
		if !strings.HasPrefix(link, smartIDDeviceLink) {
			t.Fatal("the device link is not a Smart-ID device link")
		}
		if linkParam(t, link, "sessionToken") == "" {
			t.Fatal("the device link names no Smart-ID session")
		}
	}
	if linkParam(t, *first, "authCode") == linkParam(t, *second, "authCode") {
		t.Fatal("two polls showed the same authentication code")
	}
}

// TestPollWithoutRefererGetsHTML covers the guard of the poll: TARA only
// answers the page that asked, and hands the login page to anyone else.
func TestPollWithoutRefererGetsHTML(t *testing.T) {
	p, c, _ := confirmedSetup(t)

	req := browserRequest(t, http.MethodGet, p.TARAURL+"/auth/sid/qr-code/poll", nil)
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	_, status, body := browserSend(t, c, req)
	if status != http.StatusOK {
		t.Fatalf("a poll without a Referer answered %d, want 200", status)
	}
	if !isHTMLEntry(body) {
		t.Fatal("a poll without a Referer was not answered with TARA's page")
	}

	req = browserRequest(t, http.MethodGet, p.TARAURL+"/auth/sid/qr-code/poll", nil)
	req.Header.Set("Referer", p.TARAURL+"/auth/sid/qr-code/init")
	_, status, body = browserSend(t, c, req)
	if status != http.StatusOK {
		t.Fatalf("a poll without the Ajax header answered %d, want 200", status)
	}
	if !isHTMLEntry(body) {
		t.Fatal("a poll without the Ajax header was not answered with TARA's page")
	}
}

// TestPostPollKillsAttempt covers the POST to the poll endpoint: it is refused
// and the attempt is dead from then on.
func TestPostPollKillsAttempt(t *testing.T) {
	p, c, _ := confirmedSetup(t)

	_, status, _ := browserSend(t, c, browserRequest(t, http.MethodPost, p.TARAURL+"/auth/sid/qr-code/poll", url.Values{}))
	if status != http.StatusForbidden {
		t.Fatalf("a POST to the poll answered %d, want 403", status)
	}

	status, body := pollQR(t, c, p, "")
	if status != http.StatusOK {
		t.Fatalf("the poll after the POST answered %d, want 200", status)
	}
	if !isHTMLEntry(body) {
		t.Fatal("the poll after the POST was not answered with TARA's page")
	}
}

// TestAcceptBeforeConfirm covers the accept step: nothing is accepted before
// the phone confirmed, and afterwards the chain goes on through GovSSO.
func TestAcceptBeforeConfirm(t *testing.T) {
	p, c, csrf := confirmedSetup(t)

	accept := func() (final string, status int, body string) {
		t.Helper()
		return browserSend(t, c, browserRequest(t, http.MethodPost, p.TARAURL+"/auth/accept", url.Values{"_csrf": {csrf}}))
	}

	if _, status, _ := accept(); status != http.StatusForbidden {
		t.Fatalf("the accept step before the confirmation answered %d, want 403", status)
	}
	for _, rec := range p.Requests() {
		if rec.Host == govssoHost && rec.Path == "/oauth2/callback" {
			t.Fatal("a refused accept step still went through GovSSO")
		}
	}

	p.Confirm()
	final, status, body := accept()
	if status != http.StatusOK {
		t.Fatalf("the accept step answered %d, want 200 after the chain", status)
	}
	if final != p.URL+landingPath {
		t.Fatal("the chain did not end on the portal's landing page")
	}
	if body != portalLandingPage {
		t.Fatal("the landing page is not the portal's shell")
	}

	callback := false
	for _, rec := range p.Requests() {
		if rec.Host != govssoHost || rec.Path != "/oauth2/callback" {
			continue
		}
		callback = true
		if !strings.Contains(rec.RawQuery, "code=") {
			t.Fatal("GovSSO's callback was not given a code")
		}
	}
	if !callback {
		t.Fatal("the accept step did not go through GovSSO's callback")
	}
}

// TestConfirmationBelongsToAttempt covers the confirmation: it belongs to the
// login it was given for, and a replacement login waits for its own.
func TestConfirmationBelongsToAttempt(t *testing.T) {
	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	p.LoginAs("P1")

	first := loginBrowser(t, p)
	firstCSRF := reachTARA(t, p, first)
	startQRInit(t, p, first, firstCSRF)
	p.Confirm() // the first login is confirmed

	// A replacement login starts while the first one is confirmed.
	second := loginBrowser(t, p)
	secondCSRF := reachTARA(t, p, second)
	startQRInit(t, p, second, secondCSRF)

	if got := decodeQR(t, mustPoll(t, second, p, "")).Status; got != "PENDING" {
		t.Fatalf("a replacement login reports %q before its own confirmation, want PENDING", got)
	}
	if _, status, _ := browserSend(t, second, browserRequest(t, http.MethodPost, p.TARAURL+"/auth/accept", url.Values{"_csrf": {secondCSRF}})); status != http.StatusForbidden {
		t.Fatalf("a replacement login was accepted with %d, want 403", status)
	}

	p.Confirm() // now the replacement login
	if got := decodeQR(t, mustPoll(t, second, p, "")).Status; got != "COMPLETED" {
		t.Fatalf("the confirmed login reports %q, want COMPLETED", got)
	}
	final, status, _ := browserSend(t, second, browserRequest(t, http.MethodPost, p.TARAURL+"/auth/accept", url.Values{"_csrf": {secondCSRF}}))
	if status != http.StatusOK {
		t.Fatalf("the confirmed login's accept step answered %d, want 200", status)
	}
	if final != p.URL+landingPath {
		t.Fatal("the chain did not end on the portal's landing page")
	}
}

// TestConfirmedIdentityIsFixed covers the identity: the person who confirmed is
// the one the portal lets in, whatever LoginAs says afterwards.
func TestConfirmedIdentityIsFixed(t *testing.T) {
	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	p.AddPerson("P2", "Jüri Kuusk")
	p.LoginAs("P1")
	c := loginBrowser(t, p)

	csrf := reachTARA(t, p, c)
	startQRInit(t, p, c, csrf)
	p.Confirm()
	p.LoginAs("P2") // the portal is told a different person afterwards

	final, status, _ := browserSend(t, c, browserRequest(t, http.MethodPost, p.TARAURL+"/auth/accept", url.Values{"_csrf": {csrf}}))
	if status != http.StatusOK {
		t.Fatalf("the accept step answered %d, want 200", status)
	}
	if final != p.URL+landingPath {
		t.Fatal("the chain did not end on the portal's landing page")
	}

	session := p.LastSession()
	if session == "" {
		t.Fatal("the login created no session")
	}
	if got := p.Subject(session); got != "P1" {
		t.Fatal("the login authenticated someone other than the person who confirmed")
	}
}

// TestCallbackRejectsUnknownAndReusedCode covers the code the accept step hands
// out: the portal lets it in once, never twice, and never one it did not issue.
func TestCallbackRejectsUnknownAndReusedCode(t *testing.T) {
	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	p.LoginAs("P1")
	c := loginBrowser(t, p)

	completeLogin(t, p, c)
	session := p.LastSession()
	if session == "" {
		t.Fatal("the login created no session")
	}
	code := loginCode(t, p)
	if code == "" {
		t.Fatal("the portal's callback was given no code")
	}

	if _, status, _ := browserSend(t, c, browserRequest(t, http.MethodGet, p.URL+"/sso/callback?code=not-a-code", nil)); status != http.StatusBadRequest {
		t.Fatalf("the portal accepted a code it never issued with %d, want 400", status)
	}
	if got := p.LastSession(); got != session {
		t.Fatal("a code the portal never issued created a session")
	}

	if _, status, _ := browserSend(t, c, browserRequest(t, http.MethodGet, p.URL+"/sso/callback?code="+url.QueryEscape(code), nil)); status != http.StatusBadRequest {
		t.Fatalf("the portal accepted a reused code with %d, want 400", status)
	}
	if got := p.LastSession(); got != session {
		t.Fatal("a reused code created a second session")
	}
}

// TestMobileID covers the Mobile-ID chain: the init shows the control code and
// the poll reports the confirmation.
func TestMobileID(t *testing.T) {
	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	p.LoginAs("P1")
	c := loginBrowser(t, p)
	csrf := reachTARA(t, p, c)

	form := url.Values{
		"_csrf":            {csrf},
		"telephone_number": {"+37251000000"},
		"id_code":          {"38001010000"},
	}
	_, status, body := browserSend(t, c, browserRequest(t, http.MethodPost, p.TARAURL+"/auth/mid/init", form))
	if status != http.StatusOK {
		t.Fatalf("the Mobile-ID init answered %d, want 200", status)
	}
	if !strings.Contains(body, "Kontrollkood: "+midControlCode) {
		t.Fatal("the Mobile-ID init page does not show the control code")
	}

	midPoll := func() (status int, body string) {
		t.Helper()
		req := browserRequest(t, http.MethodGet, p.TARAURL+"/auth/mid/poll", nil)
		req.Header.Set("Referer", p.TARAURL+"/auth/mid/init")
		_, status, body = browserSend(t, c, req)
		return status, body
	}

	status, body = midPoll()
	if status != http.StatusOK {
		t.Fatalf("the Mobile-ID poll answered %d, want 200", status)
	}
	if want := `{"name":"PENDING"}`; body != want {
		t.Fatalf("the Mobile-ID poll does not answer %q", want)
	}

	p.Confirm()
	status, body = midPoll()
	if status != http.StatusOK {
		t.Fatalf("the Mobile-ID poll after the confirmation answered %d, want 200", status)
	}
	if want := `{"name":"COMPLETED"}`; body != want {
		t.Fatalf("the Mobile-ID poll after the confirmation does not answer %q", want)
	}
}

// TestLoginDetour covers SetLoginDetour: the login start goes elsewhere and the
// fake itself never follows it.
func TestLoginDetour(t *testing.T) {
	p := newPortal(t)
	c := noRedirectBrowser(t, p)

	p.SetLoginDetour("https://evil.test/x")
	status, location := redirectOf(t, c, browserRequest(t, http.MethodGet, p.URL+"/sso/login", nil))
	if status != http.StatusFound {
		t.Fatalf("the login start answered %d, want 302", status)
	}
	if location != "https://evil.test/x" {
		t.Fatal("the login start did not redirect to the detour")
	}
	for _, rec := range p.Requests() {
		if rec.Host == "evil.test" {
			t.Fatal("the fake asked the detour host itself")
		}
	}

	p.SetLoginDetour("")
	status, location = redirectOf(t, c, browserRequest(t, http.MethodGet, p.URL+"/sso/login", nil))
	if status != http.StatusFound {
		t.Fatalf("the login start answered %d, want 302", status)
	}
	if !strings.HasPrefix(location, p.GovSSOURL+"/oauth2/auth?login_challenge=") {
		t.Fatal("the login start did not redirect to GovSSO")
	}
}

// TestFailLogin covers FailLogin: the next poll reports an error and the one
// after it is normal again.
func TestFailLogin(t *testing.T) {
	p, c, _ := confirmedSetup(t)

	p.FailLogin("SECRET")
	status, body := pollQR(t, c, p, "")
	if status != http.StatusOK {
		t.Fatalf("the poll after FailLogin answered %d, want 200", status)
	}
	if want := `{"status":"ERROR","error":"X","message":"SECRET"}`; body != want {
		t.Fatalf("the poll after FailLogin does not answer %q", want)
	}

	if got := decodeQR(t, mustPoll(t, c, p, "")).Status; got != "PENDING" {
		t.Fatalf("the poll after the failed one reports %q, want PENDING", got)
	}
}

// TestFailLoginEmptyMessage covers FailLogin with an empty message: TARA still
// reports the failure it was asked for.
func TestFailLoginEmptyMessage(t *testing.T) {
	p, c, _ := confirmedSetup(t)

	p.FailLogin("")
	status, body := pollQR(t, c, p, "")
	if status != http.StatusOK {
		t.Fatalf("the poll after FailLogin answered %d, want 200", status)
	}
	if want := `{"status":"ERROR","error":"X","message":""}`; body != want {
		t.Fatalf("the poll after FailLogin does not answer %q", want)
	}

	if got := decodeQR(t, mustPoll(t, c, p, "")).Status; got != "PENDING" {
		t.Fatalf("the poll after the failed one reports %q, want PENDING", got)
	}
}

// TestLoginRoutesConfigurable covers the test-specific login start, callback
// and landing paths and the TARA accept callback override. The shared login
// chain keeps serving its default routes when no custom routes are set.
func TestLoginRoutesConfigurable(t *testing.T) {
	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	p.LoginAs("P1")
	p.SetLoginRoutes("/custom/start", "/custom/callback", "/custom/landing")
	p.SetTARACallback(p.URL + "/custom/callback")

	c := noRedirectBrowser(t, p)
	status, _ := redirectOf(t, c, browserRequest(t, http.MethodGet, p.URL+"/sso/login", nil))
	if status != http.StatusNotFound {
		t.Fatalf("the replaced default login start answered %d, want 404", status)
	}
	status, location := redirectOf(t, c, browserRequest(t, http.MethodGet, p.URL+"/custom/start", nil))
	if status != http.StatusFound {
		t.Fatalf("the custom login start answered %d, want 302", status)
	}
	if !strings.HasPrefix(location, p.GovSSOURL+"/oauth2/auth?login_challenge=") {
		t.Fatal("the custom login start did not redirect to GovSSO")
	}

	browser := loginBrowser(t, p)
	final, status, body := browserSend(t, browser, browserRequest(t, http.MethodGet, p.URL+"/custom/start", nil))
	if status != http.StatusOK {
		t.Fatalf("the custom login chain ended with status %d, want 200", status)
	}
	if !strings.HasPrefix(final, p.TARAURL+"/auth/init") {
		t.Fatal("the custom login chain did not end on TARA's login page")
	}
	m := csrfValueRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("TARA's login page carries no CSRF token")
	}
	p.Confirm()

	noFollow := &http.Client{
		Transport: p.Transport(),
		Jar:       browser.Jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	accept := browserRequest(t, http.MethodPost, p.TARAURL+"/auth/accept", url.Values{"_csrf": {m[1]}})
	resp, err := noFollow.Do(accept)
	if err != nil {
		t.Fatalf("the accept request got no answer: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("the accept step answered %d, want 302", resp.StatusCode)
	}
	if got := resp.Header.Get("Location"); !strings.HasPrefix(got, p.URL+"/custom/callback?code=") {
		t.Fatalf("the accept step did not redirect to the configured TARA callback")
	}

	final, status, _ = browserSend(t, browser, browserRequest(t, http.MethodPost, p.TARAURL+"/auth/accept", url.Values{"_csrf": {m[1]}}))
	if status != http.StatusOK {
		t.Fatalf("the custom landing answered %d, want 200", status)
	}
	if final != p.URL+"/custom/landing" {
		t.Fatalf("the chain ended at %q, want the configured landing path", final)
	}
	if p.LastSession() == "" {
		t.Fatal("the configured login routes created no session")
	}

	// An empty TARA callback restores the shared GovSSO return chain.
	p.SetTARACallback("")
	browser2 := loginBrowser(t, p)
	final, status, body = browserSend(t, browser2, browserRequest(t, http.MethodGet, p.URL+"/custom/start", nil))
	if status != http.StatusOK {
		t.Fatalf("the login chain answered %d, want 200", status)
	}
	m = csrfValueRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("TARA's login page carries no CSRF token")
	}
	p.Confirm()
	resp, err = (&http.Client{
		Transport: p.Transport(),
		Jar:       browser2.Jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}).Do(browserRequest(t, http.MethodPost, p.TARAURL+"/auth/accept", url.Values{"_csrf": {m[1]}}))
	if err != nil {
		t.Fatalf("the accept request got no answer: %v", err)
	}
	_ = resp.Body.Close()
	if got := resp.Header.Get("Location"); !strings.HasPrefix(got, p.GovSSOURL+"/oauth2/callback?code=") {
		t.Fatal("clearing the TARA callback did not restore the shared GovSSO return chain")
	}
	if final == "" {
		t.Fatal("the login chain ended at no URL")
	}
}

// TestLoginRoutesUnderAPI checks that configured login start, callback and
// landing paths below /api/ win over the generic portal data handler.
func TestLoginRoutesUnderAPI(t *testing.T) {
	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	p.LoginAs("P1")
	p.SetLoginRoutes("/api/start", "/api/callback", "/api/landing")
	p.SetTARACallback(p.URL + "/api/callback")

	browser := loginBrowser(t, p)
	final, status, body := browserSend(t, browser, browserRequest(t, http.MethodGet, p.URL+"/api/start", nil))
	if status != http.StatusOK {
		t.Fatalf("the configured /api login chain ended with status %d, want 200", status)
	}
	if !strings.HasPrefix(final, p.TARAURL+"/auth/init") {
		t.Fatal("the configured /api login chain did not end on TARA's login page")
	}
	m := csrfValueRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("TARA's login page carries no CSRF token")
	}
	p.Confirm()
	final, status, _ = browserSend(t, browser, browserRequest(t, http.MethodPost, p.TARAURL+"/auth/accept", url.Values{"_csrf": {m[1]}}))
	if status != http.StatusOK {
		t.Fatalf("the configured /api callback or landing answered %d, want 200", status)
	}
	if final != p.URL+"/api/landing" {
		t.Fatalf("the chain ended at %q, want the configured /api landing path", final)
	}
	if p.LastSession() == "" {
		t.Fatal("the configured /api login routes created no session")
	}
}

// cardFakeKey builds a synthetic P-384 certificate and key for the fake card
// protocol test. It is test material only.
func cardFakeKey(t *testing.T) (*ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generating synthetic P-384 key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "synthetic card"},
		NotBefore:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("creating synthetic certificate: %v", err)
	}
	return key, der
}

func cardFakeDigest(origin, nonce string) [48]byte {
	o := sha512.Sum384([]byte(origin))
	n := sha512.Sum384([]byte(nonce))
	buf := make([]byte, 0, 96)
	buf = append(buf, o[:]...)
	buf = append(buf, n[:]...)
	return sha512.Sum384(buf)
}

func cardFakeLoginBody(t *testing.T, key *ecdsa.PrivateKey, certDER []byte, nonce string) string {
	t.Helper()
	digest := cardFakeDigest(cardTARAOrigin, nonce)
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatalf("signing synthetic card proof: %v", err)
	}
	raw := make([]byte, 96)
	rb := r.Bytes()
	sb := s.Bytes()
	copy(raw[48-len(rb):48], rb)
	copy(raw[96-len(sb):], sb)
	return `{"authToken":{"unverifiedCertificate":"` + base64.StdEncoding.EncodeToString(certDER) +
		`","algorithm":"ES384","signature":"` + base64.StdEncoding.EncodeToString(raw) +
		`","format":"web-eid:1.0","appVersion":"https://github.com/EmpiresHQ/tara-broker"},` +
		`"extensionVersion":"none","nativeAppVersion":"tara-cardsign 1","statusDurationMs":"0"}`
}

func startCardInit(t *testing.T, p *Portal, c *http.Client, csrf string) string {
	t.Helper()
	req := browserRequest(t, http.MethodPost, p.TARAURL+"/auth/id/init", nil)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-CSRF-TOKEN", csrf)
	req.Header.Set("Origin", p.TARAURL)
	req.Header.Set("Referer", p.TARAURL+"/auth/init?login_challenge=CHAL")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("the card init got no answer: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the card init answered %d, want 200", resp.StatusCode)
	}
	var ans struct {
		Nonce string `json:"nonce"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&ans); err != nil {
		t.Fatal("the card init answer is not JSON")
	}
	if len(ans.Nonce) < 44 || len(ans.Nonce) > 128 {
		t.Fatal("the card init answered a nonce outside the protocol length")
	}
	return ans.Nonce
}

func postCardLogin(t *testing.T, p *Portal, c *http.Client, csrf, body string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, p.TARAURL+"/auth/id/login", strings.NewReader(body))
	if err != nil {
		t.Fatal("the card login request could not be built")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-CSRF-TOKEN", csrf)
	req.Header.Set("Origin", p.TARAURL)
	req.Header.Set("Referer", p.TARAURL+"/auth/init?login_challenge=CHAL")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("the card login got no answer: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// TestCardLoginFake covers the fake TARA card protocol: a synthetic P-384
// signature over the exact digest is accepted, the nonce is bound to its
// session and consumed once.
func TestCardLoginFake(t *testing.T) {
	p := newPortal(t)
	p.AddPerson("P1", "Mari Maasikas")
	key, certDER := cardFakeKey(t)
	p.SetCard("P1", certDER)

	first := loginBrowser(t, p)
	csrfFirst := reachTARA(t, p, first)
	nonceFirst := startCardInit(t, p, first, csrfFirst)

	second := loginBrowser(t, p)
	csrfSecond := reachTARA(t, p, second)
	nonceSecond := startCardInit(t, p, second, csrfSecond)

	// A proof signed over the other session's nonce is refused.
	if status := postCardLogin(t, p, second, csrfSecond, cardFakeLoginBody(t, key, certDER, nonceFirst)); status != http.StatusBadRequest {
		t.Fatalf("a proof over another session's nonce answered %d, want 400", status)
	}
	// The matching session's nonce succeeds once.
	body := cardFakeLoginBody(t, key, certDER, nonceFirst)
	if status := postCardLogin(t, p, first, csrfFirst, body); status != http.StatusOK {
		t.Fatalf("a valid card proof answered %d, want 200", status)
	}
	// A replay is refused: the nonce was consumed.
	if status := postCardLogin(t, p, first, csrfFirst, body); status != http.StatusBadRequest {
		t.Fatalf("a replayed card proof answered %d, want 400", status)
	}
	if nonceFirst == "" || nonceSecond == "" {
		t.Fatal("the card init answered no nonce")
	}
}

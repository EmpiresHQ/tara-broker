package fakeportal

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// loginSessionCookieName is the session cookie TARA's login page hands out.
	loginSessionCookieName = "SESSION"
	// govssoCookieName is the cookie GovSSO hands out before it hands over to TARA.
	govssoCookieName = "__Host-AUTH"
	// loginStartPath is where the portal login chain starts by default.
	loginStartPath = "/sso/login"
	// callbackPath is where the login chain returns to the portal by default.
	callbackPath = "/sso/callback"
	// landingPath is where the portal puts the user after a completed login.
	landingPath = "/toolaud/et/"
	// midControlCode is the Mobile-ID control code TARA shows and the phone's
	// SIM displays as well.
	midControlCode = "4321"
	// smartIDDeviceLink is the Smart-ID device link TARA's QR code points at.
	smartIDDeviceLink = "https://smart-id.com/device-link/?"
	// firstAuthCode is the authentication code the first device link carries;
	// every later poll adds one, so that no two links show the same code.
	firstAuthCode = 1000
	// cardTARAOrigin is the fixed protocol origin the Web eID digest covers.
	cardTARAOrigin = "https://tara.ria.ee"
)

// loginState is the login side of the fake: who a completed login
// authenticates, whether the user confirmed on the phone, and the login
// sessions TARA handed out. Every field is guarded by Portal.mu.
type loginState struct {
	as          string                   // LoginAs: who the next confirmation authenticates
	detour      string                   // SetLoginDetour: where /sso/login goes instead
	current     string                   // TARA session cookie value of the latest login page
	failPending bool                     // FailLogin was called: the next poll reports it
	failMsg     string                   // the message that poll carries
	last        string                   // LastSession: the session of the last login
	attempts    map[string]*loginAttempt // TARA session cookie value -> attempt
	codes       map[string]string        // accept code -> id of the person that confirmed
	startPath   string                   // SetLoginRoutes: portal login start path
	returnPath  string                   // SetLoginRoutes: portal callback path
	landing     string                   // SetLoginRoutes: portal landing path
	taraReturn  string                   // SetTARACallback: TARA accept redirect target
	cardPerson  string                   // SetCard: person the card authenticates
	cardCertDER []byte                   // SetCard: synthetic certificate DER
	cardKey     *ecdsa.PublicKey         // SetCard: synthetic public key
}

// loginAttempt is one login the fake is walking: what TARA's login page handed
// to one browser. A confirmation belongs to one attempt, so that a replacement
// login has to be confirmed in its own right.
type loginAttempt struct {
	csrf           string    // the token TARA's login page carries
	dead           bool      // a POST to the poll endpoint ended this attempt
	polls          int       // QR polls answered so far
	sessionToken   string    // the Smart-ID session the device link names
	confirmed      bool      // this attempt's own confirmation
	as             string    // the person that confirmed this attempt
	cardNonce      string    // single-use card login nonce bound to this attempt
	cardNonceUntil time.Time // card nonce expiry on the fake clock
}

// The pages and answers of the login. They are plain strings, so that the shape
// a plugin parses is visible in one place.
const (
	taraLoginPage = `<!DOCTYPE html><html><head><title>TARA</title></head><body>` +
		`<form id="sidQrCodeForm" method="post">` +
		`<input type="hidden" name="_csrf" value="%[1]s"/></form>` +
		`<form id="idCardForm" method="post">` +
		`<input type="hidden" name="_csrf" value="%[1]s"/></form></body></html>`
	taraGonePage      = `<!DOCTYPE html><html><body><p>Your session has expired.</p></body></html>`
	taraMIDInitPage   = `<!DOCTYPE html><html><body><p>Kontrollkood: %s</p></body></html>`
	portalLandingPage = `<html>shell</html>`
)

// qrPollAnswer is the answer of the QR poll endpoint. A nil DeviceLink is
// written as null, which is what the first poll reports.
type qrPollAnswer struct {
	Status     string  `json:"status"`
	DeviceLink *string `json:"deviceLink"`
}

// statusAnswer is an answer that carries nothing but a status.
type statusAnswer struct {
	Status string `json:"status"`
}

// nameAnswer is the answer of the Mobile-ID poll endpoint.
type nameAnswer struct {
	Name string `json:"name"`
}

// errorAnswer is what FailLogin makes the next poll report. The error code is
// ours; the message is the one the test asked for.
type errorAnswer struct {
	Status  string `json:"status"`
	Error   string `json:"error"`
	Message string `json:"message"`
}

type cardInitAnswer struct {
	Nonce string `json:"nonce"`
}

type cardLoginBody struct {
	AuthToken struct {
		UnverifiedCertificate string `json:"unverifiedCertificate"`
		Algorithm             string `json:"algorithm"`
		Signature             string `json:"signature"`
		Format                string `json:"format"`
		AppVersion            string `json:"appVersion"`
	} `json:"authToken"`
	ExtensionVersion string `json:"extensionVersion"`
	NativeAppVersion string `json:"nativeAppVersion"`
	StatusDurationMs string `json:"statusDurationMs"`
}

// LoginAs records who is authenticated when the login is confirmed. An empty
// id is ignored.
func (p *Portal) LoginAs(id string) {
	if id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loginLocked()
	p.login.as = id
}

// Confirm records that the user confirmed the login on the phone: the attempt
// TARA's current login page belongs to, and nobody else. The person
// LoginAs named at this moment is the one the login will authenticate; a later
// LoginAs changes nothing for this attempt.
func (p *Portal) Confirm() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loginLocked()
	a := p.login.attempts[p.login.current]
	if a == nil || a.dead {
		return
	}
	a.confirmed = true
	a.as = p.login.as
}

// FailLogin makes the next poll answer an error carrying msg, also when msg is
// empty. The failure belongs to the next poll of either exchange.
func (p *Portal) FailLogin(msg string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loginLocked()
	p.login.failPending = true
	p.login.failMsg = msg
}

// LastSession returns the cookie value of the session the last completed login
// created, or "" when no login has completed.
func (p *Portal) LastSession() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loginLocked()
	return p.login.last
}

// SetLoginRoutes sets the portal paths of the shared login chain: the login
// start, the return callback from TARA and the landing page after the session
// cookie is set. An empty argument keeps the current value. A path that is not
// absolute on the portal is ignored.
func (p *Portal) SetLoginRoutes(start, callback, landing string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loginLocked()
	if validPortalPath(start) {
		p.login.startPath = start
	}
	if validPortalPath(callback) {
		p.login.returnPath = callback
	}
	if validPortalPath(landing) {
		p.login.landing = landing
	}
}

// validPortalPath reports whether path is an absolute path on the portal.
func validPortalPath(path string) bool {
	if path == "" || path[0] != '/' || strings.HasPrefix(path, "//") {
		return false
	}
	return !strings.ContainsAny(path, "?#")
}

// SetTARACallback sets the exact URL the TARA accept step redirects to,
// instead of the shared GovSSO callback chain. An empty value restores the
// default. A value that is not an absolute URL is ignored.
func (p *Portal) SetTARACallback(rawURL string) {
	target := ""
	if rawURL != "" {
		u, err := url.Parse(rawURL)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return
		}
		target = rawURL
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loginLocked()
	p.login.taraReturn = target
}

// loginPaths returns the portal-side login paths currently in force.
func (p *Portal) loginPaths() (start, callback, landing string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	start, callback, landing = loginStartPath, callbackPath, landingPath
	if p.login.startPath != "" {
		start = p.login.startPath
	}
	if p.login.returnPath != "" {
		callback = p.login.returnPath
	}
	if p.login.landing != "" {
		landing = p.login.landing
	}
	return start, callback, landing
}

// SetLoginDetour makes GET /sso/login redirect to rawURL instead of to GovSSO.
// An empty URL restores the normal chain; a URL that is not absolute is
// ignored, because a Location header needs one.
func (p *Portal) SetLoginDetour(rawURL string) {
	target := ""
	if rawURL != "" {
		u, err := url.Parse(rawURL)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return
		}
		target = rawURL
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loginLocked()
	p.login.detour = target
}

// loginLocked allocates the login state of a Portal that was not built by New.
// Call it with p.mu held.
func (p *Portal) loginLocked() {
	if p.login.attempts == nil {
		p.login.attempts = make(map[string]*loginAttempt)
	}
	if p.login.codes == nil {
		p.login.codes = make(map[string]string)
	}
}

// takeFailureLocked reports whether this poll must answer the failure FailLogin
// registered, and takes it: it is one-shot, so a failed poll does not fail the
// next one. Call it with p.mu held.
func (p *Portal) takeLoginFailureLocked() (string, bool) {
	if !p.login.failPending {
		return "", false
	}
	msg := p.login.failMsg
	p.login.failPending = false
	p.login.failMsg = ""
	return msg, true
}

// randomTokenLocked returns 16 random bytes as hex. crypto/rand failing is not
// something a test can provoke; the counter keeps the values apart when it
// does. Call it with p.mu held.
func (p *Portal) randomTokenLocked() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	p.nextID++
	return fmt.Sprintf("token-%d", p.nextID)
}

// loginCookie writes one Set-Cookie header. Every cookie of the login is
// Secure and host-only, which is what the __Host- prefix demands as well.
func loginCookie(w http.ResponseWriter, name, value string) {
	w.Header().Add("Set-Cookie", (&http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		Secure:   true,
		HttpOnly: true,
	}).String())
}

// redirect answers with a 302 to target.
func redirect(w http.ResponseWriter, target string) {
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusFound)
}

// writeHTML answers with an HTML page.
func writeHTML(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, body)
}

// loginCookieValue returns the value of one of the login's own cookies.
func loginCookieValue(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}

// pollRequest reports whether r is the poll of TARA's own page and not a plain
// GET. A POST to the poll endpoint is never one.
func pollRequest(r *http.Request, taraURL, initPath string) bool {
	return r.Method == http.MethodGet &&
		r.Header.Get("Referer") == taraURL+initPath &&
		r.Header.Get("X-Requested-With") == "XMLHttpRequest"
}

// serveTARA routes a request on tara.test.
func (p *Portal) serveTARA(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/auth/init":
		p.serveTARAInit(w)
	case r.Method == http.MethodPost && r.URL.Path == "/auth/sid/qr-code/init":
		p.serveQRInit(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/auth/sid/qr-code/poll":
		p.serveQRPoll(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/auth/sid/qr-code/poll":
		p.serveQRPollKill(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/auth/mid/init":
		p.serveMIDInit(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/auth/mid/poll":
		p.serveMIDPoll(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/auth/id/init":
		p.serveCardInit(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/auth/id/login":
		p.serveCardLogin(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/auth/accept":
		p.serveAccept(w, r)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// serveTARAInit hands out TARA's login page and the session that goes with it.
// This attempt becomes the current one, which is the only one Confirm marks.
func (p *Portal) serveTARAInit(w http.ResponseWriter) {
	p.mu.Lock()
	p.loginLocked()
	csrf := p.randomTokenLocked()
	value := p.randomTokenLocked()
	p.login.attempts[value] = &loginAttempt{csrf: csrf, sessionToken: p.randomTokenLocked()}
	p.login.current = value
	p.mu.Unlock()

	loginCookie(w, loginSessionCookieName, value)
	writeHTML(w, fmt.Sprintf(taraLoginPage, csrf))
}

// attemptLocked returns the attempt the request's TARA cookie names and the
// CSRF token of the form it posted. ok is false when the attempt is unknown or
// dead, or when the token does not match. Call it with p.mu held, after the
// form has been parsed.
func (p *Portal) attemptLocked(r *http.Request) (*loginAttempt, bool) {
	a := p.login.attempts[loginCookieValue(r, loginSessionCookieName)]
	if a == nil || a.dead {
		return nil, false
	}
	if r.PostFormValue("_csrf") != a.csrf {
		return nil, false
	}
	return a, true
}

// serveQRInit answers POST /auth/sid/qr-code/init: the QR exchange starts for
// the browser that holds TARA's session and its CSRF token.
func (p *Portal) serveQRInit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	p.mu.Lock()
	p.loginLocked()
	_, ok := p.attemptLocked(r)
	p.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	writeJSON(w, http.StatusOK, struct{}{})
}

// serveQRPoll answers GET /auth/sid/qr-code/poll.
func (p *Portal) serveQRPoll(w http.ResponseWriter, r *http.Request) {
	if !pollRequest(r, p.TARAURL, "/auth/sid/qr-code/init") {
		writeHTML(w, taraGonePage)
		return
	}

	p.mu.Lock()
	p.loginLocked()
	a := p.login.attempts[loginCookieValue(r, loginSessionCookieName)]
	if a == nil || a.dead {
		p.mu.Unlock()
		writeHTML(w, taraGonePage)
		return
	}
	if msg, due := p.takeLoginFailureLocked(); due {
		p.mu.Unlock()
		writeJSON(w, http.StatusOK, errorAnswer{Status: "ERROR", Error: "X", Message: msg})
		return
	}
	if a.confirmed {
		p.mu.Unlock()
		writeJSON(w, http.StatusOK, statusAnswer{Status: "COMPLETED"})
		return
	}
	a.polls++
	answer := qrPollAnswer{Status: "PENDING"}
	if a.polls > 1 {
		link := fmt.Sprintf("%ssessionToken=%s&authCode=%d", smartIDDeviceLink, a.sessionToken, firstAuthCode+a.polls)
		answer.DeviceLink = &link
	}
	p.mu.Unlock()
	writeJSON(w, http.StatusOK, answer)
}

// serveQRPollKill answers POST /auth/sid/qr-code/poll: it is never the page's
// way to poll, and the attempt is dead afterwards.
func (p *Portal) serveQRPollKill(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.loginLocked()
	if a := p.login.attempts[loginCookieValue(r, loginSessionCookieName)]; a != nil {
		a.dead = true
	}
	p.mu.Unlock()
	w.WriteHeader(http.StatusForbidden)
}

// serveMIDInit answers POST /auth/mid/init: the Mobile-ID exchange starts and
// TARA shows the control code the phone's SIM displays as well.
func (p *Portal) serveMIDInit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	p.mu.Lock()
	p.loginLocked()
	_, ok := p.attemptLocked(r)
	p.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	// The number and the code are not stored: a real TARA keeps them in the
	// exchange, and the fake does not need them to answer.
	if r.PostFormValue("telephone_number") == "" || r.PostFormValue("id_code") == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	writeHTML(w, fmt.Sprintf(taraMIDInitPage, midControlCode))
}

// serveMIDPoll answers GET /auth/mid/poll.
func (p *Portal) serveMIDPoll(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Referer") != p.TARAURL+"/auth/mid/init" {
		writeHTML(w, taraGonePage)
		return
	}

	p.mu.Lock()
	p.loginLocked()
	a := p.login.attempts[loginCookieValue(r, loginSessionCookieName)]
	if a == nil || a.dead {
		p.mu.Unlock()
		writeHTML(w, taraGonePage)
		return
	}
	if msg, due := p.takeLoginFailureLocked(); due {
		p.mu.Unlock()
		writeJSON(w, http.StatusOK, errorAnswer{Status: "ERROR", Error: "X", Message: msg})
		return
	}
	confirmed := a.confirmed
	p.mu.Unlock()

	if confirmed {
		writeJSON(w, http.StatusOK, nameAnswer{Name: "COMPLETED"})
		return
	}
	writeJSON(w, http.StatusOK, nameAnswer{Name: "PENDING"})
}

// serveAccept answers POST /auth/accept: a confirmed login hands the browser
// back to GovSSO with a code of its own. The code stands for the person that
// confirmed, so that a later LoginAs cannot change who the portal lets in.
func (p *Portal) serveAccept(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	p.mu.Lock()
	p.loginLocked()
	a, ok := p.attemptLocked(r)
	confirmed := ok && a.confirmed
	var code string
	if confirmed {
		code = p.randomTokenLocked()
		p.login.codes[code] = a.as
	}
	p.mu.Unlock()
	if !confirmed {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	target := p.GovSSOURL + "/oauth2/callback?code=" + url.QueryEscape(code)
	p.mu.Lock()
	p.loginLocked()
	if p.login.taraReturn != "" {
		u, err := url.Parse(p.login.taraReturn)
		if err == nil {
			q := u.Query()
			q.Set("code", code)
			u.RawQuery = q.Encode()
			target = u.String()
		}
	}
	p.mu.Unlock()
	redirect(w, target)
}

// serveGovSSO routes a request on govsso.test.
func (p *Portal) serveGovSSO(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/oauth2/auth":
		p.serveGovSSOAuth(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/oauth2/callback":
		p.serveGovSSOCallback(w, r)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// serveGovSSOAuth answers GET /oauth2/auth: GovSSO marks the browser and hands
// it over to TARA with the same login challenge.
func (p *Portal) serveGovSSOAuth(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.loginLocked()
	value := p.randomTokenLocked()
	p.mu.Unlock()

	loginCookie(w, govssoCookieName, value)
	redirect(w, p.TARAURL+"/auth/init?login_challenge="+url.QueryEscape(r.URL.Query().Get("login_challenge")))
}

// serveGovSSOCallback answers GET /oauth2/callback: GovSSO hands the code on to
// the portal it serves.
func (p *Portal) serveGovSSOCallback(w http.ResponseWriter, r *http.Request) {
	_, callback, _ := p.loginPaths()
	redirect(w, p.URL+callback+"?code="+url.QueryEscape(r.URL.Query().Get("code")))
}

// serveLoginStart answers GET /sso/login: the portal starts the login at
// GovSSO, or at the detour a test registered.
func (p *Portal) serveLoginStart(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.loginLocked()
	detour := p.login.detour
	challenge := p.randomTokenLocked()
	p.mu.Unlock()

	if detour != "" {
		redirect(w, detour)
		return
	}
	redirect(w, p.GovSSOURL+"/oauth2/auth?login_challenge="+url.QueryEscape(challenge))
}

// serveLoginCallback answers GET /sso/callback: the login completed, so the
// portal creates the session of the person the code stands for and puts the
// browser on its landing page. A code it did not issue, or one it already used,
// lets nobody in.
func (p *Portal) serveLoginCallback(w http.ResponseWriter, r *http.Request) {
	code := r.URL.Query().Get("code")

	p.mu.Lock()
	p.loginLocked()
	as, known := p.login.codes[code]
	if known {
		delete(p.login.codes, code)
	}
	if !known || as == "" {
		p.mu.Unlock()
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	p.nextID++
	value := p.newSessionValueLocked()
	p.sessions[value] = &portalSession{
		principal: as,
		subject:   as,
		expires:   p.Clock.Now().Add(p.ttl),
	}
	p.login.last = value
	p.mu.Unlock()

	loginCookie(w, sessionCookieName, value)
	_, _, landing := p.loginPaths()
	redirect(w, landing)
}

// serveLoginLanding answers GET /toolaud/et/, where the chain ends.
func (p *Portal) serveLoginLanding(w http.ResponseWriter, r *http.Request) {
	writeHTML(w, portalLandingPage)
}

// SetCard registers the synthetic card certificate, public key and person the
// fake card login authenticates. Invalid material is ignored.
func (p *Portal) SetCard(id string, certDER []byte) {
	if id == "" || len(certDER) == 0 {
		return
	}
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P384() {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loginLocked()
	p.login.cardPerson = id
	p.login.cardCertDER = append([]byte(nil), certDER...)
	p.login.cardKey = pub
}

// randomNonceLocked returns a 48-character hex nonce. Call it with p.mu held.
func (p *Portal) randomNonceLocked() string {
	var b [24]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	p.nextID++
	return fmt.Sprintf("%048x", p.nextID)
}

// cardRequestHeadersOK checks the exact headers of TARA's card operations.
func (p *Portal) cardRequestHeadersOK(r *http.Request, a *loginAttempt, wantJSON bool) bool {
	if r.Header.Get("Accept") != "application/json" {
		return false
	}
	if r.Header.Get("X-CSRF-TOKEN") != a.csrf {
		return false
	}
	origin := canonicalOrigin(p.TARAURL)
	if r.Header.Get("Origin") != origin {
		return false
	}
	ref, err := url.Parse(r.Header.Get("Referer"))
	if err != nil {
		return false
	}
	if got, ok := originOfURL(ref); !ok || got != origin || ref.Path != "/auth/init" {
		return false
	}
	ct := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0]))
	if wantJSON {
		return ct == "application/json"
	}
	return ct == ""
}

// serveCardInit answers POST /auth/id/init with a fresh nonce bound to the
// TARA login session.
func (p *Portal) serveCardInit(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.loginLocked()
	a := p.login.attempts[loginCookieValue(r, loginSessionCookieName)]
	if a == nil || a.dead || !p.cardRequestHeadersOK(r, a, false) {
		p.mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
		return
	}
	nonce := p.randomNonceLocked()
	a.cardNonce = nonce
	a.cardNonceUntil = p.Clock.Now().Add(5 * time.Minute)
	p.mu.Unlock()
	writeJSON(w, http.StatusOK, cardInitAnswer{Nonce: nonce})
}

// cardDigestFake verifies the exact Web eID digest over the fixed protocol
// origin and the nonce as sent, independently of the provider package.
func cardDigestFake(origin, nonce string) [48]byte {
	o := sha512.Sum384([]byte(origin))
	n := sha512.Sum384([]byte(nonce))
	buf := make([]byte, 0, 96)
	buf = append(buf, o[:]...)
	buf = append(buf, n[:]...)
	return sha512.Sum384(buf)
}

func validCardLoginFake(body []byte, certDER []byte, pub *ecdsa.PublicKey, nonce string) bool {
	var req cardLoginBody
	if err := json.Unmarshal(body, &req); err != nil {
		return false
	}
	if req.AuthToken.Algorithm != "ES384" || req.AuthToken.Format != "web-eid:1.0" ||
		req.AuthToken.AppVersion != "https://github.com/EmpiresHQ/tara-broker" ||
		req.ExtensionVersion != "none" || req.NativeAppVersion != "tara-cardsign 1" ||
		req.StatusDurationMs != "0" {
		return false
	}
	cert, err := base64.StdEncoding.Strict().DecodeString(req.AuthToken.UnverifiedCertificate)
	if err != nil || !bytes.Equal(cert, certDER) {
		return false
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(req.AuthToken.Signature)
	if err != nil || len(sig) != 96 {
		return false
	}
	digest := cardDigestFake(cardTARAOrigin, nonce)
	rr := new(big.Int).SetBytes(sig[:48])
	ss := new(big.Int).SetBytes(sig[48:])
	return ecdsa.Verify(pub, digest[:], rr, ss)
}

// serveCardLogin verifies one issuer-bound card proof, consumes the session's
// nonce exactly once, and marks the attempt confirmed for the shared accept
// chain.
func (p *Portal) serveCardLogin(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10+1))
	if err != nil || len(body) > 64<<10 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	p.loginLocked()
	a := p.login.attempts[loginCookieValue(r, loginSessionCookieName)]
	if a == nil || a.dead || !p.cardRequestHeadersOK(r, a, true) ||
		p.login.cardPerson == "" || len(p.login.cardCertDER) == 0 || p.login.cardKey == nil {
		p.mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
		return
	}
	nonce := a.cardNonce
	until := a.cardNonceUntil
	a.cardNonce = ""
	a.cardNonceUntil = time.Time{}
	if nonce == "" || !p.Clock.Now().Before(until) {
		p.mu.Unlock()
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	certDER := append([]byte(nil), p.login.cardCertDER...)
	pub := p.login.cardKey
	person := p.login.cardPerson
	p.mu.Unlock()

	if !validCardLoginFake(body, certDER, pub, nonce) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	p.mu.Lock()
	a.confirmed = true
	a.as = person
	p.mu.Unlock()
	writeJSON(w, http.StatusOK, statusAnswer{Status: "COMPLETED"})
}

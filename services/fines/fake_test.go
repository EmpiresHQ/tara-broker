package fines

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

// The exact origins of the offline fines fixture: the synthetic portal host,
// the identity broker the SMIT route passes through, and TARA. Every request
// must name one of them exactly; the transport has no fallback.
const (
	fakeFinesPortalOrigin = "https://hoiatustrahv.test"
	fakeFinesPortalHost   = "hoiatustrahv.test"
	fakeFinesSMITOrigin   = "https://autentimine.smit.ee"
	fakeFinesTARAOrigin   = "https://tara.ria.ee"

	fakeFinesPhone        = "+37250000000"
	fakeFinesControlCode  = "4321"
	fakeFinesDecoyCookie  = "TRACK"
	fakeFinesAckNumber    = "3234567890"
	fakeFinesListNumber   = "1234567890"
	fakeFinesReceivedPath = "/api/trahvkattesaadud"
	fakeFinesNotedPath    = "/api/trahvjoustunud"

	// fakeFinesProofDelay models a login publication that lags a little behind
	// the confirmed TARA poll answer. The login harness must stop advancing
	// the fake clock once that poll arrives, so the probe deadline the core
	// scheduled and the one the harness waits for stay the same instant.
	fakeFinesProofDelay = 8 * time.Millisecond

	finesUserNullBody      = `{"valid":true,"msg":null,"data":{"personalCode":null,"name":null,"selectedLanguage":null}}`
	finesUserAbsentBody    = `{"valid":true,"msg":null,"data":{"name":"MARI MAASIKAS","selectedLanguage":null}}`
	finesUserMalformedBody = `{"valid":true,"msg":null,"data":{`
	finesLoginStartPath    = "/autentimisele"
)

// finesRecordedRequest is one request the fixture saw, including the injected
// clock reading at arrival. Headers are a copy and are never printed.
type finesRecordedRequest struct {
	At     time.Time
	Origin string
	Method string
	Path   string
	Header http.Header
}

// finesAck is one acknowledgement the portal accepted.
type finesAck struct {
	Path   string
	Number string
}

// finesTARAAttempt is one TARA login page and what became of it.
type finesTARAAttempt struct {
	csrf      string
	confirmed bool
	as        string
}

// finesFake scripts the SMIT, TARA and portal responses of the warning fines
// login and portal API on exact origins, using the injected fake clock. Every
// handler validates the request it is given; nothing falls through to a
// network.
type finesFake struct {
	origin string
	clock  *fakeportal.FakeClock
	base   http.RoundTripper

	mu        sync.Mutex
	seq       int
	requests  []finesRecordedRequest
	arrived   chan struct{}
	loginAs   string
	attempts  map[string]*finesTARAAttempt
	codes     map[string]string
	landing   string
	sessions  map[string]string
	taraVal   string
	smitVal   string
	portalVal string
	userMode  string
	proofLag  time.Duration
	lagProof  bool
	acks      []finesAck
	finesBody string
	fineBody  map[string]string
}

// newFinesFake builds the fixture with its clock at a fixed synthetic instant.
func newFinesFake(t *testing.T) *finesFake {
	t.Helper()
	f := &finesFake{
		origin:    fakeFinesPortalOrigin,
		clock:     fakeportal.NewFakeClock(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)),
		attempts:  make(map[string]*finesTARAAttempt),
		codes:     make(map[string]string),
		sessions:  make(map[string]string),
		arrived:   make(chan struct{}),
		userMode:  "valid",
		proofLag:  fakeFinesProofDelay,
		finesBody: testdata(t, "fines.json"),
		fineBody: map[string]string{
			fakeFinesAckNumber:  testdata(t, "fine.unopened.json"),
			fakeFinesListNumber: testdata(t, "fine.json"),
		},
	}
	f.base = fakeportal.Transport(map[string]http.Handler{
		fakeFinesPortalOrigin: http.HandlerFunc(f.servePortal),
		fakeFinesSMITOrigin:   http.HandlerFunc(f.serveSMIT),
		fakeFinesTARAOrigin:   http.HandlerFunc(f.serveTARA),
	})
	return f
}

// Transport returns the exact-origin transport of the fixture. It records
// every attempted request before dispatching, so an unupgraded or foreign
// origin is visible instead of silently missing.
func (f *finesFake) Transport() http.RoundTripper { return finesFakeTransport{f} }

type finesFakeTransport struct{ f *finesFake }

func (tr finesFakeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r == nil || r.URL == nil {
		return nil, fmt.Errorf("fines fake: request without a URL")
	}
	f := tr.f
	var header http.Header
	if r.Header != nil {
		header = r.Header.Clone()
	}
	origin := strings.ToLower(r.URL.Scheme) + "://" + strings.ToLower(r.URL.Host)
	f.mu.Lock()
	f.requests = append(f.requests, finesRecordedRequest{
		At:     f.clock.Now(),
		Origin: origin,
		Method: r.Method,
		Path:   r.URL.Path,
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
func (f *finesFake) tokenLocked(prefix string) string {
	f.seq++
	return fmt.Sprintf("%s-%d", prefix, f.seq)
}

// Requests returns a copy of every request the fixture saw, in order.
func (f *finesFake) Requests() []finesRecordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]finesRecordedRequest, len(f.requests))
	for i, rec := range f.requests {
		if rec.Header != nil {
			rec.Header = rec.Header.Clone()
		}
		out[i] = rec
	}
	return out
}

// seen reports whether a request with this method and path has arrived.
func (f *finesFake) seen(method, path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, rec := range f.requests {
		if rec.Method == method && rec.Path == path {
			return true
		}
	}
	return false
}

// WaitRequest blocks until a request with this method and path arrives, or
// fails after 2 seconds of real time. It prints only the method and path.
func (f *finesFake) WaitRequest(t *testing.T, method, path string) {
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

// requestsTo returns the recorded requests of one exact origin, method and
// path.
func (f *finesFake) requestsTo(origin, method, path string) []finesRecordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []finesRecordedRequest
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
func (f *finesFake) countOriginMethodPath(origin, method, path string) int {
	return len(f.requestsTo(origin, method, path))
}

// acks returns the acknowledgements the portal accepted.
func (f *finesFake) acknowledgements() []finesAck {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]finesAck(nil), f.acks...)
}

// SetUserAnswer chooses the GET /api/user answer: "valid", "null", "absent"
// or "malformed".
func (f *finesFake) SetUserAnswer(t *testing.T, mode string) {
	t.Helper()
	switch mode {
	case "valid", "null", "absent", "malformed":
	default:
		t.Fatalf("unknown user answer mode %q", mode)
	}
	f.mu.Lock()
	f.userMode = mode
	f.mu.Unlock()
}

// LoginAs records who confirms the next login.
func (f *finesFake) LoginAs(id string) {
	if id == "" {
		return
	}
	f.mu.Lock()
	f.loginAs = id
	f.mu.Unlock()
}

// Confirm marks the current TARA login page as confirmed by the person
// LoginAs named at this moment. A page without such a person stays pending.
func (f *finesFake) Confirm() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.loginAs == "" {
		return
	}
	for _, a := range f.attempts {
		if a != nil && !a.confirmed {
			a.confirmed = true
			a.as = f.loginAs
		}
	}
}

// portalSessionValue, taraSessionValue and smitSessionValue expose the
// synthetic cookie values of the fixture for equality assertions. Failure
// messages never print them.
func (f *finesFake) portalSessionValue() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.portalVal
}

func (f *finesFake) taraSessionValue() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.taraVal
}

func (f *finesFake) smitSessionValue() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.smitVal
}

// servePortal routes the exact portal origin.
func (f *finesFake) servePortal(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == finesLoginStartPath:
		f.servePortalLoginStart(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/":
		f.servePortalLanding(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/user":
		f.serveUser(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/trahviteated":
		f.serveFines(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/trahviteade/"):
		f.serveFine(w, r)
	case r.Method == http.MethodPut && r.URL.Path == fakeFinesReceivedPath:
		f.serveAck(w, r, "received")
	case r.Method == http.MethodPut && r.URL.Path == fakeFinesNotedPath:
		f.serveAck(w, r, "noted")
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// servePortalLoginStart begins the measured SMIT chain: the portal sends the
// attempt on to the identity broker.
func (f *finesFake) servePortalLoginStart(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	challenge := f.tokenLocked("challenge")
	f.mu.Unlock()
	finesRedirect(w, fakeFinesSMITOrigin+"/autentimine?challenge="+url.QueryEscape(challenge))
}

// servePortalLanding creates the portal session for the person the SMIT chain
// handed over, sets the declared SESSION cookie and an undeclared decoy
// cookie the policy must drop, and answers the landing page.
func (f *finesFake) servePortalLanding(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	person := f.landing
	if person == "" {
		f.mu.Unlock()
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.landing = ""
	value := f.tokenLocked("portal-session")
	f.sessions[value] = person
	f.portalVal = value
	f.lagProof = true
	f.mu.Unlock()
	w.Header().Add("Set-Cookie", (&http.Cookie{
		Name: sessionCookie, Value: value, Path: "/", Secure: true, HttpOnly: true,
	}).String())
	w.Header().Add("Set-Cookie", (&http.Cookie{
		Name: fakeFinesDecoyCookie, Value: "untracked", Path: "/", Secure: true,
	}).String())
	finesWriteHTML(w, "<html><body>fines landing</body></html>")
}

// portalPersonLocked returns the person a live portal session belongs to, or
// false when the request carries no known SESSION cookie. Call it with f.mu
// held.
func (f *finesFake) portalPersonLocked(r *http.Request) (string, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return "", false
	}
	person, ok := f.sessions[c.Value]
	if !ok || person == "" {
		return "", false
	}
	return person, true
}

// serveUser answers GET /api/user. The "null", "absent" and "malformed" modes
// are scripted identity failures; the valid mode names the session's person.
func (f *finesFake) serveUser(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Accept") != acceptJSON {
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	if r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	mode := f.userMode
	person, live := f.portalPersonLocked(r)
	lag := time.Duration(0)
	if live && f.lagProof {
		lag = f.proofLag
		f.lagProof = false
	}
	f.mu.Unlock()
	switch mode {
	case "null":
		finesWriteJSON(w, http.StatusOK, finesUserNullBody)
	case "absent":
		finesWriteJSON(w, http.StatusOK, finesUserAbsentBody)
	case "malformed":
		finesWriteJSON(w, http.StatusOK, finesUserMalformedBody)
	case "valid":
		if !live || person == "" {
			finesWriteJSON(w, http.StatusOK, finesUserNullBody)
			return
		}
		if lag > 0 {
			time.Sleep(lag)
		}
		finesWriteJSON(w, http.StatusOK,
			`{"valid":true,"msg":null,"data":{"personalCode":`+quoteJSON(person)+
				`,"name":`+quoteJSON(testSubjectName)+`,"selectedLanguage":null}}`)
	default:
		w.WriteHeader(http.StatusInternalServerError)
	}
}

// quoteJSON encodes s as one JSON string.
func quoteJSON(s string) string {
	raw, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(raw)
}

// serveFines answers GET /api/trahviteated: the portal answers 500 without a
// live session, as measured.
func (f *finesFake) serveFines(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Accept") != acceptJSON {
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	if r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	_, live := f.portalPersonLocked(r)
	body := f.finesBody
	f.mu.Unlock()
	if !live {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	finesWriteJSON(w, http.StatusOK, body)
}

// serveFine answers GET /api/trahviteade/{nr}.
func (f *finesFake) serveFine(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Accept") != acceptJSON {
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	number := strings.TrimPrefix(r.URL.Path, "/api/trahviteade/")
	if number == "" || strings.Contains(number, "/") || r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	f.mu.Lock()
	_, live := f.portalPersonLocked(r)
	body, known := f.fineBody[number]
	f.mu.Unlock()
	if !live {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if !known {
		finesWriteJSON(w, http.StatusNotFound, `{}`)
		return
	}
	finesWriteJSON(w, http.StatusOK, body)
}

// serveAck answers the two labelled acknowledgement PUT endpoints. It accepts
// exactly one JSON member, trahviteateNr, with a valid fine number.
func (f *finesFake) serveAck(w http.ResponseWriter, r *http.Request, kind string) {
	if r.Header.Get("Accept") != acceptJSON {
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	if r.Header.Get("Content-Type") != acceptJSON {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	if r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4097))
	if err != nil || len(raw) > 4096 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(raw, &payload); err != nil || len(payload) != 1 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	rawNumber, ok := payload["trahviteateNr"]
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var number string
	if err := json.Unmarshal(rawNumber, &number); err != nil || !validFineNumber(number) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	_, live := f.portalPersonLocked(r)
	if live {
		f.acks = append(f.acks, finesAck{Path: r.URL.Path, Number: number})
	}
	f.mu.Unlock()
	if !live {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	status := "TASUMATA"
	if kind == "noted" {
		status = "JOUSTUNUD_KINNITATUD"
	}
	finesWriteJSON(w, http.StatusOK,
		`{"valid":true,"msg":null,"data":{"trahviteateNr":`+quoteJSON(number)+
			`,"trahvStaatusEnum":`+quoteJSON(status)+`}}`)
}

// serveSMIT routes the exact SMIT origin of the login chain.
func (f *finesFake) serveSMIT(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/autentimine":
		challenge := r.URL.Query().Get("challenge")
		if challenge == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		value := f.tokenLocked("smit-session")
		f.smitVal = value
		f.mu.Unlock()
		w.Header().Add("Set-Cookie", (&http.Cookie{
			Name: sessionCookie, Value: value, Path: "/", Secure: true, HttpOnly: true,
		}).String())
		finesRedirect(w, fakeFinesTARAOrigin+"/auth/init?login_challenge="+url.QueryEscape(challenge))
	case r.Method == http.MethodGet && r.URL.Path == "/oauth/complete":
		code := r.URL.Query().Get("code")
		if code == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		person, ok := f.codes[code]
		if ok {
			delete(f.codes, code)
			if person != "" {
				f.landing = person
			} else {
				ok = false
			}
		}
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// The measured SMIT landing is the one plain http hop on the portal
		// root; the attempt runtime must upgrade it to https before transport.
		finesRedirect(w, "http://"+fakeFinesPortalHost+"/")
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// serveTARA routes the exact TARA origin.
func (f *finesFake) serveTARA(w http.ResponseWriter, r *http.Request) {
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
func (f *finesFake) serveTARAInit(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("login_challenge") == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	csrf := f.tokenLocked("tara-csrf")
	session := f.tokenLocked("tara-session")
	f.attempts[session] = &finesTARAAttempt{csrf: csrf}
	f.taraVal = session
	f.mu.Unlock()
	w.Header().Add("Set-Cookie", (&http.Cookie{
		Name: sessionCookie, Value: session, Path: "/", Secure: true, HttpOnly: true,
	}).String())
	finesWriteHTML(w, `<!DOCTYPE html><html><body><form id="sidQrCodeForm" method="post">`+
		`<input type="hidden" name="_csrf" value="`+csrf+`"/></form></body></html>`)
}

// attemptLocked returns the TARA attempt named by the request's SESSION
// cookie. Call it with f.mu held.
func (f *finesFake) attemptLocked(r *http.Request) (*finesTARAAttempt, bool) {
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
func (f *finesFake) postedAttemptLocked(r *http.Request) (*finesTARAAttempt, bool) {
	a, ok := f.attemptLocked(r)
	if !ok || a.csrf == "" || r.PostFormValue("_csrf") != a.csrf {
		return nil, false
	}
	return a, true
}

func (f *finesFake) serveQRInit(w http.ResponseWriter, r *http.Request) {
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
	finesWriteJSON(w, http.StatusOK, `{}`)
}

func (f *finesFake) serveQRPoll(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Requested-With") != "XMLHttpRequest" ||
		r.Header.Get("Referer") != fakeFinesTARAOrigin+"/auth/sid/qr-code/init" {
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
		finesWriteJSON(w, http.StatusOK, `{"status":"COMPLETED"}`)
		return
	}
	finesWriteJSON(w, http.StatusOK, `{"status":"PENDING"}`)
}

func (f *finesFake) serveMIDInit(w http.ResponseWriter, r *http.Request) {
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
	finesWriteHTML(w, `<html><body><p>Kontrollkood: `+fakeFinesControlCode+`</p></body></html>`)
}

func (f *finesFake) serveMIDPoll(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Requested-With") != "XMLHttpRequest" ||
		r.Header.Get("Referer") != fakeFinesTARAOrigin+"/auth/mid/init" {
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
		finesWriteJSON(w, http.StatusOK, `{"name":"COMPLETED"}`)
		return
	}
	finesWriteJSON(w, http.StatusOK, `{"name":"PENDING"}`)
}

func (f *finesFake) serveAccept(w http.ResponseWriter, r *http.Request) {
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
	finesRedirect(w, fakeFinesSMITOrigin+"/oauth/complete?code="+url.QueryEscape(code))
}

func finesWriteJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func finesWriteHTML(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, body)
}

func finesRedirect(w http.ResponseWriter, target string) {
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusFound)
}

// finesCookies parses the Cookie header of one recorded request.
func finesCookies(rec finesRecordedRequest) []*http.Cookie {
	r := &http.Request{Header: rec.Header}
	return r.Cookies()
}

// requireFinesPortalSessionCookie asserts that one request carried exactly the
// declared portal SESSION cookie with the expected value. It never prints a
// cookie value.
func requireFinesPortalSessionCookie(t *testing.T, what string, rec finesRecordedRequest, want string) {
	t.Helper()
	if want == "" {
		t.Fatal("the fixture has no portal session cookie to compare with")
	}
	cookies := finesCookies(rec)
	if len(cookies) != 1 {
		t.Fatalf("%s carried %d cookie(s), want exactly the declared SESSION cookie", what, len(cookies))
	}
	if cookies[0].Name != sessionCookie {
		t.Fatalf("%s carried cookie %q, want %q", what, cookies[0].Name, sessionCookie)
	}
	if cookies[0].Value != want {
		t.Fatalf("%s did not carry the portal's own session cookie", what)
	}
}

// requireFinesIsolatedSessions asserts that the fixture issued three distinct
// synthetic session values, one per origin.
func requireFinesIsolatedSessions(t *testing.T, f *finesFake) {
	t.Helper()
	portal, tara, smit := f.portalSessionValue(), f.taraSessionValue(), f.smitSessionValue()
	if portal == "" || tara == "" || smit == "" {
		t.Fatal("the login fixture did not set one session cookie per origin")
	}
	if portal == tara || portal == smit || tara == smit {
		t.Fatal("two origins shared one synthetic session value")
	}
}

// requireFinesLoginChain asserts the exact login chain the fixture scripted:
// the SMIT extra host, TARA and the portal on their exact origins, the plain
// http landing upgraded to https, and only the offered exchange.
func requireFinesLoginChain(t *testing.T, f *finesFake, offer authn.Offer) {
	t.Helper()
	reqs := f.Requests()
	for _, rec := range reqs {
		if strings.HasPrefix(rec.Origin, "http://") {
			t.Fatal("a login request used plain http instead of its exact https origin")
		}
	}
	count := func(origin, method, path string) int {
		return f.countOriginMethodPath(origin, method, path)
	}
	if got := count(f.origin, http.MethodGet, finesLoginStartPath); got != 1 {
		t.Fatalf("the login chain requested %s %d time(s), want 1", finesLoginStartPath, got)
	}
	if got := count(fakeFinesSMITOrigin, http.MethodGet, "/autentimine"); got != 1 {
		t.Fatalf("the login chain reached the SMIT identity broker %d time(s), want 1", got)
	}
	if got := count(fakeFinesSMITOrigin, http.MethodGet, "/oauth/complete"); got != 1 {
		t.Fatalf("the login chain returned through SMIT %d time(s), want 1", got)
	}
	if got := count(fakeFinesTARAOrigin, http.MethodGet, "/auth/init"); got != 1 {
		t.Fatalf("the login chain landed on TARA %d time(s), want 1", got)
	}
	if got := count(fakeFinesTARAOrigin, http.MethodPost, "/auth/accept"); got != 1 {
		t.Fatalf("the login chain accepted on TARA %d time(s), want 1", got)
	}
	if got := count(f.origin, http.MethodGet, "/"); got != 1 {
		t.Fatalf("the login landed on the upgrade https portal root %d time(s), want 1", got)
	}
	switch offer.Method {
	case tara.LoginSmartIDQR:
		if got := count(fakeFinesTARAOrigin, http.MethodPost, "/auth/sid/qr-code/init"); got != 1 {
			t.Fatalf("the QR exchange started %d time(s), want 1", got)
		}
		if got := count(fakeFinesTARAOrigin, http.MethodGet, "/auth/sid/qr-code/poll"); got != 1 {
			t.Fatalf("the QR exchange polled %d time(s), want 1", got)
		}
		if got := count(fakeFinesTARAOrigin, http.MethodPost, "/auth/mid/init"); got != 0 {
			t.Fatalf("the QR login sent %d Mobile-ID start(s), want 0", got)
		}
		if got := count(fakeFinesTARAOrigin, http.MethodGet, "/auth/mid/poll"); got != 0 {
			t.Fatalf("the QR login sent %d Mobile-ID poll(s), want 0", got)
		}
	case tara.LoginMobileID:
		if got := count(fakeFinesTARAOrigin, http.MethodPost, "/auth/mid/init"); got != 1 {
			t.Fatalf("the Mobile-ID exchange started %d time(s), want 1", got)
		}
		if got := count(fakeFinesTARAOrigin, http.MethodGet, "/auth/mid/poll"); got != 1 {
			t.Fatalf("the Mobile-ID exchange polled %d time(s), want 1", got)
		}
		if got := count(fakeFinesTARAOrigin, http.MethodPost, "/auth/sid/qr-code/init"); got != 0 {
			t.Fatalf("the Mobile-ID login sent %d QR start(s), want 0", got)
		}
		if got := count(fakeFinesTARAOrigin, http.MethodGet, "/auth/sid/qr-code/poll"); got != 0 {
			t.Fatalf("the Mobile-ID login sent %d QR poll(s), want 0", got)
		}
	default:
		t.Fatalf("the login offered an unsupported method %q", offer.Method)
	}
}

// requireFinesOnlyOrigins asserts that every request went to one of the three
// exact origins and that the portal saw only declared paths: no GovSSO origin
// and no payment route.
func requireFinesOnlyOrigins(t *testing.T, f *finesFake, reqs []finesRecordedRequest) {
	t.Helper()
	allowed := map[string]bool{
		f.origin:            true,
		fakeFinesSMITOrigin: true,
		fakeFinesTARAOrigin: true,
	}
	for _, rec := range reqs {
		if strings.Contains(strings.ToLower(rec.Origin), "govsso") {
			t.Fatal("the lifecycle sent a request to a GovSSO origin")
		}
		if !allowed[rec.Origin] {
			t.Fatalf("the lifecycle sent a request to an unexpected origin %q", rec.Origin)
		}
		if rec.Origin != f.origin {
			continue
		}
		switch {
		case rec.Method == http.MethodGet && rec.Path == finesLoginStartPath:
		case rec.Method == http.MethodGet && rec.Path == "/":
		case rec.Method == http.MethodGet && rec.Path == "/api/user":
		case rec.Method == http.MethodGet && rec.Path == "/api/trahviteated":
		case rec.Method == http.MethodGet && strings.HasPrefix(rec.Path, "/api/trahviteade/"):
			if strings.TrimPrefix(rec.Path, "/api/trahviteade/") == "" {
				t.Fatal("the lifecycle requested an empty fine number")
			}
		case rec.Method == http.MethodPut && (rec.Path == fakeFinesReceivedPath || rec.Path == fakeFinesNotedPath):
		default:
			t.Fatalf("the lifecycle sent an undeclared portal request %s %s", rec.Method, rec.Path)
		}
	}
}

// finesAttempt drives one advertised login offer through the fake chain to
// the final login view, without judging the outcome.
func finesAttempt(t *testing.T, f *finesFake, broker tara.Broker, offer authn.Offer) tara.LoginView {
	t.Helper()
	if f == nil || broker == nil {
		t.Fatal("finesAttempt needs a fake and a broker")
	}
	if offer.Binding != "smit" {
		t.Fatalf("the fines binding is %q, want %q", offer.Binding, "smit")
	}
	switch offer.Method {
	case tara.LoginSmartIDQR, tara.LoginMobileID:
	default:
		t.Fatalf("the fines login offered unsupported method %q", offer.Method)
	}
	f.LoginAs(testSubjectCode)
	opts := tara.LoginOptions{Binding: offer.Binding, Method: offer.Method}
	if offer.Method == tara.LoginMobileID {
		opts.Phone = fakeFinesPhone
		opts.IDCode = testSubjectCode
	}
	id, err := broker.BeginLogin("fines", opts)
	if err != nil {
		t.Fatalf("BeginLogin returned an error with code %q", tara.CodeOf(err))
	}
	if id == "" {
		t.Fatal("BeginLogin returned an empty attempt id")
	}
	var pollPath string
	switch offer.Method {
	case tara.LoginSmartIDQR:
		f.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
		f.Confirm()
		pollPath = "/auth/sid/qr-code/poll"
	case tara.LoginMobileID:
		f.WaitRequest(t, http.MethodPost, "/auth/mid/init")
		fakeportal.Eventually(t, func() bool {
			return broker.Login("fines").ControlCode == fakeFinesControlCode
		})
		f.Confirm()
		pollPath = "/auth/mid/poll"
	}
	// Advance exactly to the confirmed poll and freeze the clock there:
	// publication can lag behind the poll answer for several milliseconds,
	// and moving the clock while it runs would put the harness's probe
	// deadline at a later instant than the one the core scheduled.
	f.advanceConfirmedPoll(t, pollPath)
	fakeportal.Eventually(t, func() bool {
		view := broker.Login("fines")
		return view.State == "done" || view.State == "failed"
	})
	return broker.Login("fines")
}

// advanceConfirmedPoll moves the frozen fake clock by one poll interval once
// the provider has registered its poll wait, then waits for the poll request
// without touching the clock again.
func (f *finesFake) advanceConfirmedPoll(t *testing.T, pollPath string) {
	t.Helper()
	if pollPath == "" {
		t.Fatal("advanceConfirmedPoll needs a poll path")
	}
	if f.seen(http.MethodGet, pollPath) {
		t.Fatal("the poll arrived before the harness advanced the clock")
	}
	want := f.clock.Now().Add(tara.LoginPoll)
	fakeportal.Eventually(t, func() bool {
		for _, at := range f.clock.PendingDeadlines() {
			if at.Equal(want) {
				return true
			}
		}
		return false
	})
	f.clock.Advance(tara.LoginPoll)
	f.WaitRequest(t, http.MethodGet, pollPath)
}

// finesLogin drives one advertised login offer to a connected session of the
// synthetic identity and asserts the fixture served the exact chain.
func finesLogin(t *testing.T, f *finesFake, broker tara.Broker, offer authn.Offer) {
	t.Helper()
	view := finesAttempt(t, f, broker, offer)
	if view.State != "done" {
		t.Fatalf("the login ended in state %q with code %q, want done", view.State, view.Code)
	}
	fakeportal.Eventually(t, func() bool {
		st, err := broker.Status("fines")
		return err == nil && st.State == tara.StateConnected &&
			st.Principal != nil && st.Principal.ID == testSubjectCode && !st.ExpiresAt.IsZero()
	})
	polls := f.finesPolls(t, offer)
	if len(polls) != 1 {
		t.Fatalf("the login made %d confirmed TARA poll(s), want 1", len(polls))
	}
	st := finesStatusNow(t, broker, "after login")
	if !st.RefreshedAt.Equal(polls[0].At) {
		t.Fatal("the login harness advanced the injected clock after the confirmed TARA poll arrived")
	}
}

// finesPolls returns the recorded poll requests of the offered exchange.
func (f *finesFake) finesPolls(t *testing.T, offer authn.Offer) []finesRecordedRequest {
	t.Helper()
	switch offer.Method {
	case tara.LoginSmartIDQR:
		return f.requestsTo(fakeFinesTARAOrigin, http.MethodGet, "/auth/sid/qr-code/poll")
	case tara.LoginMobileID:
		return f.requestsTo(fakeFinesTARAOrigin, http.MethodGet, "/auth/mid/poll")
	default:
		t.Fatalf("the login offered an unsupported method %q", offer.Method)
		return nil
	}
}

// finesOffer returns the advertised offer of one login method.
func finesOffer(t *testing.T, broker tara.Broker, method tara.LoginMethod) authn.Offer {
	t.Helper()
	st := finesStatusNow(t, broker, "offer lookup")
	for _, offer := range st.Offers {
		if offer.Method == method {
			return offer
		}
	}
	t.Fatalf("the fines service does not offer login method %q", method)
	return authn.Offer{}
}

// finesStatusNow reads the fines status and fails with the error code only.
func finesStatusNow(t *testing.T, broker tara.Broker, what string) tara.Status {
	t.Helper()
	if broker == nil {
		t.Fatal("finesStatusNow needs a broker")
	}
	st, err := broker.Status("fines")
	if err != nil {
		t.Fatalf("%s: Status returned an error with code %q", what, tara.CodeOf(err))
	}
	return st
}

// finesRunTool runs one plugin tool through the broker as the self principal.
// It validates its arguments explicitly and reports whether the handler ran.
func finesRunTool(t *testing.T, broker tara.Broker, svc *Service, tool, args string) (any, tara.Actor, error, bool) {
	t.Helper()
	if broker == nil || svc == nil {
		t.Fatal("finesRunTool needs a broker and the service")
	}
	if tool == "" {
		t.Fatal("finesRunTool needs a tool name")
	}
	if args == "" {
		t.Fatal("finesRunTool needs an explicit argument object")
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
	result, subject, err := broker.Run(context.Background(), svc.Name(), "", tara.RunHooks{ToolName: tool, Write: chosen.Write},
		func(ctx context.Context, op *tara.Op) (any, error) {
			ran = true
			return chosen.Handler(ctx, op, json.RawMessage(args))
		})
	return result, subject, err, ran
}

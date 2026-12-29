package perearst24

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	fakePortalOrigin = "https://www.perearst24.ee"

	fakeOwnerCode     = "60001019906"
	fakeOwnerID       = 900001
	fakeOwnerPersonID = 800002

	fakeOtherCode     = "51203011234"
	fakeOtherID       = 900101
	fakeOtherPersonID = 800102
)

// fakeConfigState selects the synthetic GET /api/config answer.
type fakeConfigState int

const (
	fakeConfigAuto fakeConfigState = iota
	fakeConfigAnonymous
	fakeConfigSelf
	fakeConfigOtherPerson
	fakeConfigMissingLoggedInUser
	fakeConfigMissingPersonID
	fakeConfigDokobitDisabled
	fakeConfigWrongDokobitPath
)

// fakeWriteOutcome selects the scripted answer of the local write endpoints.
type fakeWriteOutcome int

const (
	fakeWriteAccepted fakeWriteOutcome = iota
	fakeWriteRefused
	fakeWriteServerError
	fakeWriteLostReply
)

// fakeRequest is one request the fake received, including refused ones.
type fakeRequest struct {
	Host     string
	Method   string
	Path     string
	RawQuery string
	Header   http.Header
	Body     []byte
	Origin   string
}

// fakeFixtureResponse is the status and body of a synthetic fixture answer.
type fakeFixtureResponse struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

// fakeFixtureCase is one fixture entry carrying a request and a response.
type fakeFixtureCase struct {
	Response fakeFixtureResponse `json:"response"`
}

// fakeOutcomeFixture is one entry of writes.json fake_outcomes.
type fakeOutcomeFixture struct {
	Status    int             `json:"status"`
	Body      json.RawMessage `json:"body"`
	Transport string          `json:"transport"`
}

// fakeAttempt is one minted pre-auth attempt.
type fakeAttempt struct {
	index        int
	sessionToken string
	preauth      string
	rotated      string
	xauth        string
	secret       string
	personalCode string
	approved     bool
	finished     bool
	card         bool
}

// fakeSession is an authenticated session after a successful finish.
type fakeSession struct {
	certID       string
	xauth        string
	personalCode string
}

// fakePortal is an in-process synthetic perearst24 portal with a scripted
// controller and a fixture-backed patient backend. Nothing listens on a port
// and no request leaves the process.
type fakePortal struct {
	t      testing.TB
	origin string

	originScheme string
	originHost   string
	originPort   string

	mu       sync.Mutex
	requests []fakeRequest

	nextMint int
	nextSeed int
	attempts map[string]*fakeAttempt // session token -> attempt
	preauth  map[string]*fakeAttempt // pre-auth cookie value -> attempt
	sessions map[string]*fakeSession // rotated CERTIFIC_SESSION_ID -> session

	configState  fakeConfigState
	writeOutcome fakeWriteOutcome

	finishStatus  int
	finishBody    []byte
	finishBodySet bool

	configBodies   map[string]json.RawMessage
	contactEntries []json.RawMessage
	timelineBodies map[string]json.RawMessage // contact id -> fixture body
	clinicsBody    json.RawMessage
	typesBody      json.RawMessage
	writeOutcomes  map[string]fakeOutcomeFixture
}

func newFakePortal(t testing.TB) *fakePortal {
	return newFakePortalAt(t, fakePortalOrigin)
}

func newFakePortalAt(t testing.TB, origin string) *fakePortal {
	t.Helper()
	u, err := url.Parse(origin)
	if err != nil || u.Scheme == "" || u.Host == "" {
		t.Fatalf("fake portal origin is not an absolute URL")
	}
	f := &fakePortal{
		t:              t,
		origin:         strings.TrimRight(origin, "/"),
		originScheme:   u.Scheme,
		originHost:     u.Hostname(),
		originPort:     fakeEffectivePort(u),
		attempts:       make(map[string]*fakeAttempt),
		preauth:        make(map[string]*fakeAttempt),
		sessions:       make(map[string]*fakeSession),
		configBodies:   make(map[string]json.RawMessage),
		timelineBodies: make(map[string]json.RawMessage),
		writeOutcomes:  make(map[string]fakeOutcomeFixture),
	}
	f.loadFixtures()
	return f
}

// Origin returns the portal origin the fake serves.
func (f *fakePortal) Origin() string { return f.origin }

// Transport returns the in-memory RoundTripper. Any host other than the fake's
// origin fails instead of reaching a network.
func (f *fakePortal) Transport() http.RoundTripper { return fakeTransport{f: f} }

// NewClient returns a client with its own fresh cookie jar.
func (f *fakePortal) NewClient() *http.Client {
	jar, err := cookiejar.New(nil)
	if err != nil {
		f.t.Fatalf("creating cookie jar: %v", err)
	}
	return &http.Client{Transport: f.Transport(), Jar: jar}
}

// SetConfigState selects the answer of GET /api/config. fakeConfigAuto derives
// the answer from the request's authenticated session.
func (f *fakePortal) SetConfigState(state fakeConfigState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configState = state
}

// SetWriteOutcome selects the scripted answer of the write endpoints.
func (f *fakePortal) SetWriteOutcome(outcome fakeWriteOutcome) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writeOutcome = outcome
}

// SetClinicsBody replaces the synthetic patient clinics answer served by the
// fake.
func (f *fakePortal) SetClinicsBody(body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clinicsBody = json.RawMessage(body)
}

// SeedSession registers an authenticated owner session directly in the fake
// without running the Dokobit controller and returns the two cookie values the
// seeded store session must carry. It never prints the cookie values.
func (f *fakePortal) SeedSession(personalCode string) (cert, xauth string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextSeed++
	n := f.nextSeed
	cert = fmt.Sprintf("synthetic-seeded-cert-%d", n)
	xauth = fmt.Sprintf("synthetic-seeded-xauth-%d", n)
	f.sessions[cert] = &fakeSession{certID: cert, xauth: xauth, personalCode: personalCode}
	return cert, xauth
}

// ApproveDokobit models the Dokobit controller succeeding for a minted session.
// It returns the one-time opaque return token the portal accepts at finish.
func (f *fakePortal) ApproveDokobit(sessionToken, personalCode string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := f.attempts[sessionToken]
	if a == nil || personalCode == "" {
		f.t.Fatalf("fake controller approval for an unknown mint or an empty personal code")
	}
	a.approved = true
	a.personalCode = personalCode
	a.secret = fmt.Sprintf("synthetic-secret-token-%d", a.index)
	return a.secret
}

// ApproveDokobitCard models the card exchange succeeding for a minted session
// with the exact secret token the fake Dokobit host returned.
func (f *fakePortal) ApproveDokobitCard(sessionToken, personalCode, secret string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := f.attempts[sessionToken]
	if a == nil || personalCode == "" || secret == "" {
		f.t.Fatalf("fake card approval for an unknown mint, personal code or secret")
	}
	a.approved = true
	a.personalCode = personalCode
	a.secret = secret
	a.card = true
}

// SetFinishResponse overrides the next finish answer status and body.
func (f *fakePortal) SetFinishResponse(status int, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finishStatus = status
	f.finishBodySet = true
	f.finishBody = append([]byte(nil), body...)
}

// fakeSendBodyValid verifies the exact write shape both send routes accept,
// independently of the production validator: {"infoText": <nonblank string>,
// "infoFileIds": []} and nothing else. A malformed body is refused with 400.
func fakeSendBodyValid(body []byte) bool {
	return fakeTextWriteBodyValid(body, "infoText", "infoFileIds")
}

// fakeTextWriteBodyValid verifies the exact two-key body shared by the local
// write routes: one nonblank text member and one empty file-id array.
func fakeTextWriteBodyValid(body []byte, textKey, filesKey string) bool {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil || len(doc) != 2 {
		return false
	}
	textRaw, ok := doc[textKey]
	if !ok {
		return false
	}
	var text string
	if err := json.Unmarshal(textRaw, &text); err != nil || strings.TrimSpace(text) == "" {
		return false
	}
	filesRaw, ok := doc[filesKey]
	if !ok {
		return false
	}
	var files []json.RawMessage
	if err := json.Unmarshal(filesRaw, &files); err != nil || files == nil || len(files) != 0 {
		return false
	}
	return true
}

// writeAttempts counts the POST requests the fake received on the two
// send_message routes: info and reopen. Every attempt is counted, including a
// refused or lost one, because the fake records a request before answering it.
func (f *fakePortal) writeAttempts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r.Method == http.MethodPost && fakeSendWritePath(r.Path) {
			n++
		}
	}
	return n
}

// sendWriteRequests returns the recorded send_message write attempts in order.
func (f *fakePortal) sendWriteRequests() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeRequest
	for _, r := range f.requests {
		if r.Method == http.MethodPost && fakeSendWritePath(r.Path) {
			out = append(out, r)
		}
	}
	return out
}

func fakeSendWritePath(path string) bool {
	if !strings.HasPrefix(path, contactsPath+"/") {
		return false
	}
	return strings.HasSuffix(path, "/info") || strings.HasSuffix(path, "/reopen")
}

// fakeAnswerBodyValid verifies the exact completion write shape independently
// of the production validator: {"answer": <nonblank string>,
// "answerFileIds": []} and nothing else. A malformed body is refused with 400.
func fakeAnswerBodyValid(body []byte) bool {
	return fakeTextWriteBodyValid(body, "answer", "answerFileIds")
}

// fakeAnswerWritePath reports whether path is a numerically keyed inquiry
// completion route.
func fakeAnswerWritePath(path string) bool {
	rest, ok := strings.CutPrefix(path, "/api/prm/patient/actions/")
	if !ok {
		return false
	}
	parts := strings.Split(rest, "/")
	return len(parts) == 3 && fakeNumericID(parts[0]) && parts[1] == "inquiry" && parts[2] == "complete"
}

// fakeFallbackBodyValid verifies the exact fallback write shape independently
// of the production validator: the seven exact keys, positive integer ids,
// nonblank preserved text, an empty fileIds array and both explicit nulls. A
// malformed body is refused with 400.
func fakeFallbackBodyValid(body []byte) bool {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil || len(doc) != 7 {
		return false
	}
	var contactType string
	if raw, ok := doc["eContactType"]; !ok {
		return false
	} else if err := json.Unmarshal(raw, &contactType); err != nil || strings.TrimSpace(contactType) == "" ||
		strings.TrimSpace(contactType) != contactType {
		return false
	}
	for _, key := range []string{"patientPersonId", "clinicId"} {
		raw, ok := doc[key]
		if !ok {
			return false
		}
		value, ok := decodeJSONInteger(raw)
		if !ok || value <= 0 {
			return false
		}
	}
	var text string
	if raw, ok := doc["text"]; !ok {
		return false
	} else if err := json.Unmarshal(raw, &text); err != nil || strings.TrimSpace(text) == "" {
		return false
	}
	filesRaw, ok := doc["fileIds"]
	if !ok {
		return false
	}
	var files []json.RawMessage
	if err := json.Unmarshal(filesRaw, &files); err != nil || files == nil || len(files) != 0 {
		return false
	}
	for _, key := range []string{"aiQuestionnaireId", "sickLeaveType"} {
		raw, ok := doc[key]
		if !ok || !isJSONNull(raw) {
			return false
		}
	}
	return true
}

// fakeFallbackWritePath reports whether path is the one simple fallback write
// route.
func fakeFallbackWritePath(path string) bool {
	return path == contactsPath+"/fallback"
}

// fallbackAttempts counts the POST requests the fake received on the fallback
// route. Every attempt is counted, including a refused or lost one.
func (f *fakePortal) fallbackAttempts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r.Method == http.MethodPost && fakeFallbackWritePath(r.Path) {
			n++
		}
	}
	return n
}

// fallbackWriteRequests returns the recorded fallback write attempts in order.
func (f *fakePortal) fallbackWriteRequests() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeRequest
	for _, r := range f.requests {
		if r.Method == http.MethodPost && fakeFallbackWritePath(r.Path) {
			out = append(out, r)
		}
	}
	return out
}

// answerWriteRequests returns the recorded inquiry completion write attempts in
// order.
func (f *fakePortal) answerWriteRequests() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeRequest
	for _, r := range f.requests {
		if r.Method == http.MethodPost && fakeAnswerWritePath(r.Path) {
			out = append(out, r)
		}
	}
	return out
}

// answerAttempts counts the POST requests the fake received on the inquiry
// completion route. Every attempt is counted, including a refused or lost one.
func (f *fakePortal) answerAttempts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r.Method == http.MethodPost && fakeAnswerWritePath(r.Path) {
			n++
		}
	}
	return n
}

// Requests returns a copy of every request the fake received, in order.
func (f *fakePortal) Requests() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeRequest, len(f.requests))
	for i, r := range f.requests {
		out[i] = r
		out[i].Header = r.Header.Clone()
		out[i].Body = append([]byte(nil), r.Body...)
	}
	return out
}

func fakeLoadJSON(t testing.TB, name string, dst any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("reading testdata/%s: %v", name, err)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		t.Fatalf("testdata/%s is not valid JSON", name)
	}
}

// fakeTimelineFixture returns the synthetic response body of one named entry
// in testdata/timeline.json.
func fakeTimelineFixture(t testing.TB, name string) string {
	t.Helper()
	var all map[string]json.RawMessage
	fakeLoadJSON(t, "timeline.json", &all)
	raw, ok := all[name]
	if !ok {
		t.Fatalf("timeline.json has no %s fixture", name)
	}
	var entry fakeFixtureCase
	if err := json.Unmarshal(raw, &entry); err != nil || len(entry.Response.Body) == 0 {
		t.Fatalf("timeline.json %s fixture is malformed", name)
	}
	return string(entry.Response.Body)
}

// fakeClinicsFixture returns the synthetic response body of one named entry
// in testdata/clinics.json (clinics, clinics_multiple_members or types).
func fakeClinicsFixture(t testing.TB, name string) string {
	t.Helper()
	var all map[string]json.RawMessage
	fakeLoadJSON(t, "clinics.json", &all)
	raw, ok := all[name]
	if !ok {
		t.Fatalf("clinics.json has no %s fixture", name)
	}
	var entry fakeFixtureCase
	if err := json.Unmarshal(raw, &entry); err != nil || len(entry.Response.Body) == 0 {
		t.Fatalf("clinics.json %s fixture is malformed", name)
	}
	return string(entry.Response.Body)
}

func (f *fakePortal) loadFixtures() {
	f.t.Helper()

	var config map[string]json.RawMessage
	fakeLoadJSON(f.t, "config.json", &config)
	for _, name := range []string{
		"anonymous", "self", "other_person",
		"missing_logged_in_user", "missing_person_id",
		"dokobit_disabled", "wrong_dokobit_path",
	} {
		var c fakeFixtureResponse
		if err := json.Unmarshal(config[name], &c); err != nil {
			f.t.Fatalf("testdata/config.json entry %s is malformed", name)
		}
		if len(c.Body) == 0 {
			f.t.Fatalf("testdata/config.json entry %s has no body", name)
		}
		f.configBodies[name] = c.Body
	}

	var contacts map[string]json.RawMessage
	fakeLoadJSON(f.t, "contacts.json", &contacts)
	var selfPage fakeFixtureCase
	if err := json.Unmarshal(contacts["self_page"], &selfPage); err != nil {
		f.t.Fatalf("testdata/contacts.json self_page is malformed")
	}
	var pageBody struct {
		EContacts []json.RawMessage `json:"eContacts"`
	}
	if err := json.Unmarshal(selfPage.Response.Body, &pageBody); err != nil {
		f.t.Fatalf("testdata/contacts.json self_page body is malformed")
	}
	f.contactEntries = pageBody.EContacts

	var timeline map[string]json.RawMessage
	fakeLoadJSON(f.t, "timeline.json", &timeline)
	for id, key := range map[string]string{
		"5001": "completed",
		"5002": "waiting_inquiry",
		"5003": "not_waiting",
	} {
		var c fakeFixtureCase
		if err := json.Unmarshal(timeline[key], &c); err != nil {
			f.t.Fatalf("testdata/timeline.json entry %s is malformed", key)
		}
		if len(c.Response.Body) == 0 {
			f.t.Fatalf("testdata/timeline.json entry %s has no body", key)
		}
		f.timelineBodies[id] = c.Response.Body
	}

	var clinics map[string]json.RawMessage
	fakeLoadJSON(f.t, "clinics.json", &clinics)
	for key, dst := range map[string]*json.RawMessage{
		"clinics": &f.clinicsBody,
		"types":   &f.typesBody,
	} {
		var c fakeFixtureCase
		if err := json.Unmarshal(clinics[key], &c); err != nil {
			f.t.Fatalf("testdata/clinics.json entry %s is malformed", key)
		}
		if len(c.Response.Body) == 0 {
			f.t.Fatalf("testdata/clinics.json entry %s has no body", key)
		}
		*dst = c.Response.Body
	}

	var writes map[string]json.RawMessage
	fakeLoadJSON(f.t, "writes.json", &writes)
	if err := json.Unmarshal(writes["fake_outcomes"], &f.writeOutcomes); err != nil {
		f.t.Fatalf("testdata/writes.json fake_outcomes is malformed")
	}
}

type fakeTransport struct {
	f *fakePortal
}

func (t fakeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r == nil || r.URL == nil {
		return nil, errors.New("fake perearst24: request without a URL")
	}
	var body []byte
	if r.Body != nil {
		var err error
		body, err = io.ReadAll(r.Body)
		r.Body.Close()
		if err != nil {
			return nil, err
		}
	}
	t.f.record(r, body)
	return t.f.serve(r, body)
}

func (f *fakePortal) record(r *http.Request, body []byte) {
	header := r.Header.Clone()
	if header == nil {
		header = make(http.Header)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, fakeRequest{
		Host:     r.URL.Hostname(),
		Method:   r.Method,
		Path:     r.URL.Path,
		RawQuery: r.URL.RawQuery,
		Header:   header,
		Body:     append([]byte(nil), body...),
		Origin:   r.Header.Get("Origin"),
	})
}

func (f *fakePortal) serve(r *http.Request, body []byte) (*http.Response, error) {
	if !f.matchesDestination(r.URL) {
		return nil, fmt.Errorf("fake perearst24: no route to the configured origin")
	}
	if r.Header.Get("Origin") != f.origin {
		return fakeResponse(r, http.StatusForbidden, nil), nil
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	path := r.URL.Path
	switch path {
	case "/api/config":
		if r.Method != http.MethodGet {
			return fakeResponse(r, http.StatusMethodNotAllowed, nil), nil
		}
		return f.configLocked(r), nil
	case "/api/dokobit-session":
		if r.Method != http.MethodPost {
			return fakeResponse(r, http.StatusMethodNotAllowed, nil), nil
		}
		return f.mintLocked(r, body), nil
	case "/api/login/dokobit":
		if r.Method != http.MethodPost {
			return fakeResponse(r, http.StatusMethodNotAllowed, nil), nil
		}
		return f.finishLocked(r, body), nil
	case "/api/prm/patient/e-contacts":
		if r.Method != http.MethodGet {
			return fakeResponse(r, http.StatusMethodNotAllowed, nil), nil
		}
		return f.contactsLocked(r), nil
	case "/api/prm/patient/e-contacts/fallback":
		if r.Method != http.MethodPost {
			return fakeResponse(r, http.StatusMethodNotAllowed, nil), nil
		}
		if !fakeFallbackBodyValid(body) {
			return fakeResponse(r, http.StatusBadRequest, nil), nil
		}
		return f.writeAnswerLocked(r, body)
	case "/api/prm/patient/clinics":
		if r.Method != http.MethodGet {
			return fakeResponse(r, http.StatusMethodNotAllowed, nil), nil
		}
		return f.clinicsLocked(r), nil
	case "/api/prm/patient/e-contact-types":
		if r.Method != http.MethodGet {
			return fakeResponse(r, http.StatusMethodNotAllowed, nil), nil
		}
		return f.typesLocked(r), nil
	}

	if fakeForbiddenPath(path) {
		return fakeResponse(r, http.StatusForbidden, nil), nil
	}

	if rest, ok := strings.CutPrefix(path, "/api/prm/patient/e-contacts/"); ok {
		parts := strings.Split(rest, "/")
		if len(parts) == 2 && fakeNumericID(parts[0]) {
			id, action := parts[0], parts[1]
			switch action {
			case "timeline":
				if r.Method != http.MethodGet {
					return fakeResponse(r, http.StatusMethodNotAllowed, nil), nil
				}
				return f.timelineLocked(r, id), nil
			case "info", "reopen":
				if r.Method != http.MethodPost {
					return fakeResponse(r, http.StatusMethodNotAllowed, nil), nil
				}
				if _, ok := f.timelineBodies[id]; !ok {
					return fakeResponse(r, http.StatusNotFound, nil), nil
				}
				if !fakeSendBodyValid(body) {
					return fakeResponse(r, http.StatusBadRequest, nil), nil
				}
				return f.writeAnswerLocked(r, body)
			}
		}
		return fakeResponse(r, http.StatusNotFound, nil), nil
	}

	if rest, ok := strings.CutPrefix(path, "/api/prm/patient/actions/"); ok {
		parts := strings.Split(rest, "/")
		if len(parts) == 3 && fakeNumericID(parts[0]) && parts[1] == "inquiry" && parts[2] == "complete" {
			if r.Method != http.MethodPost {
				return fakeResponse(r, http.StatusMethodNotAllowed, nil), nil
			}
			if !fakeAnswerBodyValid(body) {
				return fakeResponse(r, http.StatusBadRequest, nil), nil
			}
			return f.writeAnswerLocked(r, body)
		}
		return fakeResponse(r, http.StatusNotFound, nil), nil
	}

	return fakeResponse(r, http.StatusNotFound, nil), nil
}

func (f *fakePortal) matchesDestination(u *url.URL) bool {
	return u.Scheme == f.originScheme &&
		u.Hostname() == f.originHost &&
		fakeEffectivePort(u) == f.originPort
}

func fakeEffectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch u.Scheme {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}

func fakeForbiddenPath(path string) bool {
	for _, prefix := range []string{"/api/prm/clinic", "/api/prm/misp", "/api/persons", "/api/ws-prm"} {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

func fakeNumericID(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func fakeCookie(name, value string) *http.Cookie {
	// Live shapes (2026-12-20): both at /api; x-auth is Secure, CERTIFIC_SESSION_ID is not.
	return &http.Cookie{Name: name, Value: value, Path: "/api", HttpOnly: true, Secure: name == "x-auth"}
}

func fakeResponse(r *http.Request, status int, body []byte, cookies ...*http.Cookie) *http.Response {
	header := make(http.Header)
	if body != nil {
		header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		header.Add("Set-Cookie", c.String())
	}
	if body == nil {
		body = []byte{}
	}
	return &http.Response{
		StatusCode:    status,
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:        header,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       r,
	}
}

func (f *fakePortal) sessionLocked(r *http.Request) *fakeSession {
	cert, err := r.Cookie("CERTIFIC_SESSION_ID")
	if err != nil || cert.Value == "" {
		return nil
	}
	xauth, err := r.Cookie("x-auth")
	if err != nil || xauth.Value == "" {
		return nil
	}
	s := f.sessions[cert.Value]
	if s == nil || s.xauth != xauth.Value {
		return nil
	}
	return s
}

func (f *fakePortal) requireOwnerLocked(r *http.Request) *http.Response {
	s := f.sessionLocked(r)
	if s == nil {
		return fakeResponse(r, http.StatusUnauthorized, nil)
	}
	if s.personalCode != fakeOwnerCode {
		return fakeResponse(r, http.StatusForbidden, nil)
	}
	return nil
}

func (f *fakePortal) configLocked(r *http.Request) *http.Response {
	switch f.configState {
	case fakeConfigAnonymous:
		return fakeResponse(r, http.StatusOK, f.configBodies["anonymous"])
	case fakeConfigSelf:
		return fakeResponse(r, http.StatusOK, f.configBodies["self"])
	case fakeConfigOtherPerson:
		return fakeResponse(r, http.StatusOK, f.configBodies["other_person"])
	case fakeConfigMissingLoggedInUser:
		return fakeResponse(r, http.StatusOK, f.configBodies["missing_logged_in_user"])
	case fakeConfigMissingPersonID:
		return fakeResponse(r, http.StatusOK, f.configBodies["missing_person_id"])
	case fakeConfigDokobitDisabled:
		return fakeResponse(r, http.StatusOK, f.configBodies["dokobit_disabled"])
	case fakeConfigWrongDokobitPath:
		return fakeResponse(r, http.StatusOK, f.configBodies["wrong_dokobit_path"])
	}
	s := f.sessionLocked(r)
	if s == nil {
		return fakeResponse(r, http.StatusOK, f.configBodies["anonymous"])
	}
	switch s.personalCode {
	case fakeOwnerCode:
		return fakeResponse(r, http.StatusOK, f.configBodies["self"])
	case fakeOtherCode:
		return fakeResponse(r, http.StatusOK, f.configBodies["other_person"])
	}
	body, err := fakeWithPersonalCode(f.configBodies["self"], s.personalCode)
	if err != nil {
		return fakeResponse(r, http.StatusInternalServerError, nil)
	}
	return fakeResponse(r, http.StatusOK, body)
}

func fakeWithPersonalCode(raw json.RawMessage, code string) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	user, ok := doc["loggedInUser"].(map[string]any)
	if !ok {
		return nil, errors.New("config has no loggedInUser object")
	}
	user["personalCode"] = code
	return json.Marshal(doc)
}

func (f *fakePortal) mintLocked(r *http.Request, body []byte) *http.Response {
	if f.configState == fakeConfigDokobitDisabled || f.configState == fakeConfigWrongDokobitPath {
		return fakeResponse(r, http.StatusForbidden, nil)
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) != 0 && !bytes.Equal(trimmed, []byte("{}")) {
		return fakeResponse(r, http.StatusBadRequest, nil)
	}
	f.nextMint++
	n := f.nextMint
	a := &fakeAttempt{
		index:        n,
		sessionToken: fmt.Sprintf("synthetic-session-token-%d", n),
		preauth:      fmt.Sprintf("synthetic-preauth-%d", n),
		rotated:      fmt.Sprintf("synthetic-session-%d", n),
		xauth:        fmt.Sprintf("synthetic-xauth-%d", n),
	}
	f.attempts[a.sessionToken] = a
	f.preauth[a.preauth] = a

	out, err := json.Marshal(map[string]string{"sessionToken": a.sessionToken})
	if err != nil {
		return fakeResponse(r, http.StatusInternalServerError, nil)
	}
	return fakeResponse(r, http.StatusOK, out, fakeCookie("CERTIFIC_SESSION_ID", a.preauth))
}

func (f *fakePortal) finishLocked(r *http.Request, body []byte) *http.Response {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return fakeResponse(r, http.StatusBadRequest, nil)
	}
	if len(raw) != 2 {
		return fakeResponse(r, http.StatusBadRequest, nil)
	}
	tokenRaw, ok := raw["dokobitReturnToken"]
	if !ok {
		return fakeResponse(r, http.StatusBadRequest, nil)
	}
	localeRaw, ok := raw["locale"]
	if !ok {
		return fakeResponse(r, http.StatusBadRequest, nil)
	}
	var token, locale string
	if err := json.Unmarshal(tokenRaw, &token); err != nil || token == "" {
		return fakeResponse(r, http.StatusBadRequest, nil)
	}
	if err := json.Unmarshal(localeRaw, &locale); err != nil || locale != "et" {
		return fakeResponse(r, http.StatusBadRequest, nil)
	}

	cert, err := r.Cookie("CERTIFIC_SESSION_ID")
	if err != nil || cert.Value == "" {
		return fakeResponse(r, http.StatusBadRequest, nil)
	}
	a := f.preauth[cert.Value]
	if a == nil {
		return fakeResponse(r, http.StatusBadRequest, nil)
	}
	if token == a.sessionToken {
		return fakeResponse(r, http.StatusInternalServerError, nil)
	}
	if a.finished || !a.approved || a.secret == "" || token != a.secret {
		return fakeResponse(r, http.StatusBadRequest, nil)
	}

	a.finished = true
	f.sessions[a.rotated] = &fakeSession{
		certID:       a.rotated,
		xauth:        a.xauth,
		personalCode: a.personalCode,
	}
	status := http.StatusOK
	var replyBody []byte
	if a.card {
		replyBody = []byte(`{"expiration":"SYNTHETIC","subject":"SYNTHETIC","userClaim":"SYNTHETIC"}`)
	}
	if f.finishStatus != 0 {
		status = f.finishStatus
	}
	if f.finishBodySet {
		replyBody = append([]byte(nil), f.finishBody...)
	}
	return fakeResponse(r, status, replyBody,
		fakeCookie("CERTIFIC_SESSION_ID", a.rotated),
		fakeCookie("x-auth", a.xauth))
}

func (f *fakePortal) contactsLocked(r *http.Request) *http.Response {
	if deny := f.requireOwnerLocked(r); deny != nil {
		return deny
	}
	q := r.URL.Query()
	for k, vals := range q {
		if k != "size" && k != "page" {
			return fakeResponse(r, http.StatusBadRequest, nil)
		}
		if len(vals) != 1 {
			return fakeResponse(r, http.StatusBadRequest, nil)
		}
	}
	size := 20
	page := 0
	if vals, ok := q["size"]; ok {
		n, err := strconv.Atoi(vals[0])
		if err != nil || n < 1 || n > 100 {
			return fakeResponse(r, http.StatusBadRequest, nil)
		}
		size = n
	}
	if vals, ok := q["page"]; ok {
		n, err := strconv.Atoi(vals[0])
		if err != nil || n < 0 {
			return fakeResponse(r, http.StatusBadRequest, nil)
		}
		page = n
	}
	entries := []json.RawMessage{}
	if page <= len(f.contactEntries)/size {
		start := page * size
		if start < len(f.contactEntries) {
			end := start + size
			if end > len(f.contactEntries) {
				end = len(f.contactEntries)
			}
			entries = append(entries, f.contactEntries[start:end]...)
		}
	}
	out, err := json.Marshal(struct {
		EContacts []json.RawMessage `json:"eContacts"`
	}{EContacts: entries})
	if err != nil {
		return fakeResponse(r, http.StatusInternalServerError, nil)
	}
	return fakeResponse(r, http.StatusOK, out)
}

func (f *fakePortal) timelineLocked(r *http.Request, id string) *http.Response {
	if deny := f.requireOwnerLocked(r); deny != nil {
		return deny
	}
	body, ok := f.timelineBodies[id]
	if !ok {
		return fakeResponse(r, http.StatusNotFound, nil)
	}
	return fakeResponse(r, http.StatusOK, body)
}

func (f *fakePortal) clinicsLocked(r *http.Request) *http.Response {
	if deny := f.requireOwnerLocked(r); deny != nil {
		return deny
	}
	q := r.URL.Query()
	if len(q) != 2 || len(q["personId"]) != 1 || len(q["locale"]) != 1 {
		return fakeResponse(r, http.StatusBadRequest, nil)
	}
	if q.Get("locale") != "et" {
		return fakeResponse(r, http.StatusBadRequest, nil)
	}
	if q.Get("personId") != strconv.Itoa(fakeOwnerPersonID) {
		return fakeResponse(r, http.StatusForbidden, nil)
	}
	return fakeResponse(r, http.StatusOK, f.clinicsBody)
}

func (f *fakePortal) typesLocked(r *http.Request) *http.Response {
	if deny := f.requireOwnerLocked(r); deny != nil {
		return deny
	}
	q := r.URL.Query()
	if len(q) != 1 || len(q["locale"]) != 1 || q.Get("locale") != "et" {
		return fakeResponse(r, http.StatusBadRequest, nil)
	}
	return fakeResponse(r, http.StatusOK, f.typesBody)
}

func (f *fakePortal) writeAnswerLocked(r *http.Request, body []byte) (*http.Response, error) {
	if deny := f.requireOwnerLocked(r); deny != nil {
		return deny, nil
	}
	name := "accepted"
	switch f.writeOutcome {
	case fakeWriteAccepted:
		name = "accepted"
	case fakeWriteRefused:
		name = "refused"
	case fakeWriteServerError:
		name = "server_error"
	case fakeWriteLostReply:
		name = "lost_reply"
	}
	o, ok := f.writeOutcomes[name]
	if !ok {
		return fakeResponse(r, http.StatusInternalServerError, nil), nil
	}
	if o.Transport != "" {
		return nil, errors.New("fake perearst24: synthetic lost reply")
	}
	return fakeResponse(r, o.Status, o.Body), nil
}

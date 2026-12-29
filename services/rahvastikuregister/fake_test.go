package rahvastikuregister

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The exact origins of the offline population register fixture.
const (
	fakeRROrigin       = "https://www.rr.test"
	fakeRRTARAOrigin   = "https://tara.test"
	fakeRRGovSSOOrigin = "https://govsso.test"
	fakeRRGovSSOHost   = "govsso.test"

	fakeRRPhone       = "+37250000000"
	fakeRRControlCode = "4321"
	fakeRRRoleUser    = "ROLE_USER"
	fakeRRRoleCheck   = "ROLE_DATAUPDATEREQUIRED"

	fakeRRLoginStartPath     = "/oauth2/authorization/oidc"
	fakeRRLandingPath        = "/auth"
	fakeRRAccountPath        = "/api/account"
	fakeRRApplicantsPath     = "/api/personaldata/applicant-people"
	fakeRRPersonDataPrefix   = "/api/personaldata/data/"
	fakeRRPropertiesPath     = "/api/property/all"
	fakeRRApplicationsPath   = "/api/application/all"
	fakeRRNoticesPath        = "/api/notifications/get"
	fakeRRRestrictionsPath   = "/api/access-restriction/all"
	fakeRRRestrictionSetPath = "/api/access-restriction/lae"
	fakeRRDataTrackerPath    = "/api/data-tracker"

	fakeRRResidenceDetailPrefix  = "/api/application/residence/"
	fakeRRResidenceConfirmPrefix = "/api/application/residence/confirm/"
	fakeRRResidenceCancelPrefix  = "/api/application/residence/cancel/"
	fakeRRRenewPath              = "/jwt/applyrefreshtoken"

	fakeRRSessionCookie = "__Host-sessionHandle"
)

// rrRecordedRequest is one request the fixture saw, including the injected
// clock reading at arrival. Headers are a copy and are never printed.
type rrRecordedRequest struct {
	At     time.Time
	Origin string
	Method string
	Path   string
	Query  string
	Header http.Header
	Body   []byte
}

type rrTARAAttempt struct {
	csrf      string
	confirmed bool
	as        string
}

type rrPortalSession struct {
	person  string
	role    string
	landing string
}

// rrFake scripts the GovSSO/TARA login chain, the landing and the portal
// session answers on exact origins, using the injected fake clock.
type rrFake struct {
	origin string
	clock  *fakeportal.FakeClock
	base   http.RoundTripper

	mu            sync.Mutex
	seq           int
	requests      []rrRecordedRequest
	arrived       chan struct{}
	loginAs       string
	current       string
	attempts      map[string]*rrTARAAttempt
	codes         map[string]string
	landings      map[string]string
	sessions      map[string]*rrPortalSession
	lastCookie    string
	lastLanding   string
	role          string
	accountMode   string
	renewMode     string
	nextRenewMode []string
	renewCalls    int

	applicants   string
	personData   map[string]string
	properties   string
	applications string
	notices      string
	restrictions string
	dataTracker  string

	restrictionWriteStatus int
	restrictionWriteBody   string
	restrictionPosted      bool
	restrictionAfterReads  []string

	residenceDetails     map[string]string
	residenceWriteStatus int
	residenceWriteBody   string
}

func newRRFake(t *testing.T) *rrFake {
	t.Helper()
	f := &rrFake{
		origin:           fakeRROrigin,
		clock:            fakeportal.NewFakeClock(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)),
		attempts:         make(map[string]*rrTARAAttempt),
		codes:            make(map[string]string),
		landings:         make(map[string]string),
		sessions:         make(map[string]*rrPortalSession),
		arrived:          make(chan struct{}),
		role:             fakeRRRoleUser,
		accountMode:      "ok",
		renewMode:        "true",
		applicants:       "[]",
		personData:       make(map[string]string),
		residenceDetails: make(map[string]string),
	}
	f.base = fakeportal.Transport(map[string]http.Handler{
		fakeRROrigin:       http.HandlerFunc(f.servePortal),
		fakeRRTARAOrigin:   http.HandlerFunc(f.serveTARA),
		fakeRRGovSSOOrigin: http.HandlerFunc(f.serveGovSSO),
	})
	return f
}

func (f *rrFake) Transport() http.RoundTripper { return rrFakeTransport{f} }

type rrFakeTransport struct{ f *rrFake }

func (tr rrFakeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r == nil || r.URL == nil {
		return nil, fmt.Errorf("rahvastikuregister fake: request without a URL")
	}
	f := tr.f
	var header http.Header
	if r.Header != nil {
		header = r.Header.Clone()
	}
	origin := strings.ToLower(r.URL.Scheme) + "://" + strings.ToLower(r.URL.Host)
	var body []byte
	if r.Body != nil {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, fmt.Errorf("rahvastikuregister fake: could not read request body")
		}
		_ = r.Body.Close()
		body = append([]byte(nil), data...)
		r.Body = io.NopCloser(bytes.NewReader(data))
	}
	f.mu.Lock()
	f.requests = append(f.requests, rrRecordedRequest{
		At:     f.clock.Now(),
		Origin: origin,
		Method: r.Method,
		Path:   r.URL.Path,
		Query:  r.URL.RawQuery,
		Header: header,
		Body:   append([]byte(nil), body...),
	})
	arrived := f.arrived
	f.arrived = make(chan struct{})
	f.mu.Unlock()
	if arrived != nil {
		close(arrived)
	}
	return f.base.RoundTrip(r)
}

func (f *rrFake) tokenLocked(prefix string) string {
	f.seq++
	return fmt.Sprintf("%s-%d", prefix, f.seq)
}

func (f *rrFake) Requests() []rrRecordedRequest {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]rrRecordedRequest, len(f.requests))
	for i, rec := range f.requests {
		if rec.Header != nil {
			rec.Header = rec.Header.Clone()
		}
		rec.Body = append([]byte(nil), rec.Body...)
		out[i] = rec
	}
	return out
}

func (f *rrFake) requestsTo(origin, method, path string) []rrRecordedRequest {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []rrRecordedRequest
	for _, rec := range f.requests {
		if rec.Origin == origin && rec.Method == method && rec.Path == path {
			if rec.Header != nil {
				rec.Header = rec.Header.Clone()
			}
			rec.Body = append([]byte(nil), rec.Body...)
			out = append(out, rec)
		}
	}
	return out
}

func (f *rrFake) countOriginMethodPath(origin, method, path string) int {
	return len(f.requestsTo(origin, method, path))
}

func (f *rrFake) WaitRequest(t *testing.T, method, path string) {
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
			deadline = time.After(fakeportal.WaitLimit)
		}
		select {
		case <-arrived:
		case <-deadline:
			t.Fatalf("no %s %s request arrived within the real-time wait limit", method, path)
		}
	}
}

func (f *rrFake) LoginAs(id string) {
	if f == nil || id == "" {
		return
	}
	f.mu.Lock()
	f.loginAs = id
	f.mu.Unlock()
}

func (f *rrFake) Confirm() {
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

func (f *rrFake) SetRole(t *testing.T, role string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetRole needs a fixture")
	}
	if role == "" {
		t.Fatal("SetRole needs a role")
	}
	f.mu.Lock()
	f.role = role
	for _, s := range f.sessions {
		s.role = role
	}
	f.mu.Unlock()
}

func (f *rrFake) SetAccountMode(t *testing.T, mode string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetAccountMode needs a fixture")
	}
	switch mode {
	case "ok", "unauthorized", "forbidden", "malformed":
	default:
		t.Fatalf("unknown account mode %q", mode)
	}
	f.mu.Lock()
	f.accountMode = mode
	f.mu.Unlock()
}

func (f *rrFake) SetRenewMode(t *testing.T, mode string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetRenewMode needs a fixture")
	}
	switch mode {
	case "true", "false", "malformed", "html", "empty", "500", "401", "403":
	default:
		t.Fatalf("unknown renewal mode %q", mode)
	}
	f.mu.Lock()
	f.renewMode = mode
	f.mu.Unlock()
}

func (f *rrFake) SetApplicants(t *testing.T, body string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetApplicants needs a fixture")
	}
	f.mu.Lock()
	f.applicants = body
	f.mu.Unlock()
}

func (f *rrFake) SetPersonData(t *testing.T, code, body string) {
	t.Helper()
	if f == nil || code == "" {
		t.Fatal("SetPersonData needs a fixture and a code")
	}
	f.mu.Lock()
	if f.personData == nil {
		f.personData = make(map[string]string)
	}
	f.personData[code] = body
	f.mu.Unlock()
}

func (f *rrFake) SetProperties(t *testing.T, body string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetProperties needs a fixture")
	}
	f.mu.Lock()
	f.properties = body
	f.mu.Unlock()
}

func (f *rrFake) SetApplications(t *testing.T, body string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetApplications needs a fixture")
	}
	f.mu.Lock()
	f.applications = body
	f.mu.Unlock()
}

func (f *rrFake) SetNotices(t *testing.T, body string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetNotices needs a fixture")
	}
	f.mu.Lock()
	f.notices = body
	f.mu.Unlock()
}

func (f *rrFake) SetRestrictions(t *testing.T, body string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetRestrictions needs a fixture")
	}
	f.mu.Lock()
	f.restrictions = body
	f.mu.Unlock()
}

func (f *rrFake) SetResidenceDetail(t *testing.T, id, body string) {
	t.Helper()
	if f == nil || id == "" {
		t.Fatal("SetResidenceDetail needs a fixture and an id")
	}
	f.mu.Lock()
	if f.residenceDetails == nil {
		f.residenceDetails = make(map[string]string)
	}
	f.residenceDetails[id] = body
	f.mu.Unlock()
}

func (f *rrFake) SetResidenceWrite(t *testing.T, status int, body string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetResidenceWrite needs a fixture")
	}
	f.mu.Lock()
	f.residenceWriteStatus = status
	f.residenceWriteBody = body
	f.mu.Unlock()
}

func (f *rrFake) SetDataTracker(t *testing.T, body string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetDataTracker needs a fixture")
	}
	f.mu.Lock()
	f.dataTracker = body
	f.mu.Unlock()
}

func (f *rrFake) SetRestrictionWrite(t *testing.T, status int, body string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetRestrictionWrite needs a fixture")
	}
	f.mu.Lock()
	f.restrictionWriteStatus = status
	f.restrictionWriteBody = body
	f.mu.Unlock()
}

func (f *rrFake) QueueRestrictionPostReads(t *testing.T, bodies ...string) {
	t.Helper()
	if f == nil {
		t.Fatal("QueueRestrictionPostReads needs a fixture")
	}
	f.mu.Lock()
	f.restrictionAfterReads = append(f.restrictionAfterReads, bodies...)
	f.mu.Unlock()
}

func (f *rrFake) QueueRenewModes(t *testing.T, modes ...string) {
	t.Helper()
	if f == nil {
		t.Fatal("QueueRenewModes needs a fixture")
	}
	for _, mode := range modes {
		switch mode {
		case "true", "false", "malformed", "html", "empty", "500", "401", "403":
		default:
			t.Fatalf("unknown renewal mode %q", mode)
		}
	}
	f.mu.Lock()
	f.nextRenewMode = append(f.nextRenewMode, modes...)
	f.mu.Unlock()
}

func (f *rrFake) latestCookieValue() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastCookie
}

func (f *rrFake) latestLandingValue() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastLanding
}

func (f *rrFake) renewalCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.renewCalls
}

// liveSessionLocked returns the session named by the declared cookie. Call it
// with f.mu held.
func (f *rrFake) liveSessionLocked(r *http.Request) (*rrPortalSession, bool) {
	c, err := r.Cookie(fakeRRSessionCookie)
	if err != nil || c.Value == "" {
		return nil, false
	}
	s := f.sessions[c.Value]
	if s == nil {
		return nil, false
	}
	return s, true
}

// hasPortalHeaders reports whether the request carries the core's declared
// landing header and constant language header for this session.
func hasPortalHeaders(r *http.Request, s *rrPortalSession) bool {
	return s != nil && r.Header.Get(tara.LandingHeaderTabID) == s.landing &&
		r.Header.Get(tara.CurrentLanguageName) == tara.CurrentLanguageET
}

func (f *rrFake) servePortal(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == fakeRRLoginStartPath:
		f.servePortalLoginStart(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeRRLandingPath:
		f.serveLanding(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeRRAccountPath:
		f.serveAccount(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeRRApplicantsPath:
		f.serveApplicants(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, fakeRRPersonDataPrefix):
		f.servePersonData(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeRRPropertiesPath:
		f.serveProperties(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeRRApplicationsPath:
		f.serveApplications(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeRRNoticesPath:
		f.serveNotices(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeRRRestrictionsPath:
		f.serveRestrictions(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeRRDataTrackerPath:
		f.serveDataTracker(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, fakeRRResidenceDetailPrefix):
		f.serveResidenceDetail(w, r)
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, fakeRRResidenceConfirmPrefix):
		f.serveResidenceWrite(w, r)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, fakeRRResidenceCancelPrefix):
		f.serveResidenceWrite(w, r)
	case r.Method == http.MethodPost && r.URL.Path == fakeRRRestrictionSetPath:
		f.serveRestrictionSet(w, r)
	case r.Method == http.MethodPost && r.URL.Path == fakeRRRenewPath:
		f.serveRenew(w, r)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *rrFake) servePortalLoginStart(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if len(q) != 1 || q.Get("ui_locales") != "et" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	challenge := f.tokenLocked("challenge")
	f.mu.Unlock()
	rrRedirect(w, fakeRRGovSSOOrigin+"/oauth2/auth?login_challenge="+url.QueryEscape(challenge))
}

func (f *rrFake) serveLanding(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	values := q["TabId"]
	if len(values) != 1 || values[0] == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	landing := values[0]
	f.mu.Lock()
	person, ok := f.landings[landing]
	if ok {
		delete(f.landings, landing)
	}
	if !ok || person == "" {
		f.mu.Unlock()
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	cookie := f.tokenLocked("sess")
	f.sessions[cookie] = &rrPortalSession{person: person, role: f.role, landing: landing}
	f.lastCookie = cookie
	f.lastLanding = landing
	f.mu.Unlock()

	w.Header().Add("Set-Cookie", (&http.Cookie{
		Name: fakeRRSessionCookie, Value: cookie, Path: "/", Secure: true, HttpOnly: true,
	}).String())
	w.Header().Add("Set-Cookie", (&http.Cookie{
		Name: "DECOY", Value: "synthetic-decoy", Path: "/", Secure: true, HttpOnly: true,
	}).String())
	rrWriteHTML(w, "<html><body>Rahvastikuregister landing</body></html>")
}

func (f *rrFake) serveAccount(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Accept") != acceptJSON {
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	if r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	mode := f.accountMode
	sess, ok := f.liveSessionLocked(r)
	if !ok || !hasPortalHeaders(r, sess) {
		f.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch mode {
	case "unauthorized":
		f.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		return
	case "forbidden":
		f.mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
		return
	case "malformed":
		f.mu.Unlock()
		rrWriteJSON(w, http.StatusOK, `{"marker":"`+testMarker+`","code":`)
		return
	}
	person := sess.person
	role := sess.role
	f.mu.Unlock()

	body := fmt.Sprintf(
		`{"code":%q,"id":%q,"login":"mari.maasikas","firstName":"MARI","lastName":"MAASIKAS",`+
			`"authorities":[%q],"activated":true,"extra":null}`,
		person, "EE"+person, role)
	rrWriteJSON(w, http.StatusOK, body)
}

func (f *rrFake) serveReadAnswer(w http.ResponseWriter, r *http.Request, body string) {
	if r.Header.Get("Accept") != acceptJSON {
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	if r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	_, ok := f.liveSessionLocked(r)
	headersOK := false
	if ok {
		sess, _ := f.liveSessionLocked(r)
		headersOK = hasPortalHeaders(r, sess)
	}
	f.mu.Unlock()
	if !ok || !headersOK {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if body == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	rrWriteJSON(w, http.StatusOK, body)
}

func (f *rrFake) serveApplicants(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	body := f.applicants
	f.mu.Unlock()
	f.serveReadAnswer(w, r, body)
}

func (f *rrFake) servePersonData(w http.ResponseWriter, r *http.Request) {
	code := strings.TrimPrefix(r.URL.Path, fakeRRPersonDataPrefix)
	if code == "" || strings.Contains(code, "/") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	f.mu.Lock()
	body := f.personData[code]
	f.mu.Unlock()
	f.serveReadAnswer(w, r, body)
}

func (f *rrFake) serveProperties(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	body := f.properties
	f.mu.Unlock()
	f.serveReadAnswer(w, r, body)
}

func (f *rrFake) serveApplications(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	body := f.applications
	f.mu.Unlock()
	f.serveReadAnswer(w, r, body)
}

func (f *rrFake) serveResidenceDetail(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, fakeRRResidenceDetailPrefix)
	if id == "" || strings.Contains(id, "/") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	f.mu.Lock()
	body := f.residenceDetails[id]
	f.mu.Unlock()
	f.serveReadAnswer(w, r, body)
}

func (f *rrFake) serveResidenceWrite(w http.ResponseWriter, r *http.Request) {
	var id string
	if r.Method == http.MethodPut {
		id = strings.TrimPrefix(r.URL.Path, fakeRRResidenceConfirmPrefix)
	} else {
		id = strings.TrimPrefix(r.URL.Path, fakeRRResidenceCancelPrefix)
	}
	if id == "" || strings.Contains(id, "/") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if r.Header.Get("Accept") != acceptJSON {
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	if r.Method == http.MethodPut {
		if r.Header.Get("Content-Type") != acceptJSON {
			w.WriteHeader(http.StatusNotAcceptable)
			return
		}
	} else if r.Header.Get("Content-Type") != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var body []byte
	if r.Body != nil {
		data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body = data
	}
	if r.Method == http.MethodPut {
		if string(body) != `{"observe":"response"}` {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	} else if len(body) != 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	_, ok := f.liveSessionLocked(r)
	headersOK := false
	if ok {
		sess, _ := f.liveSessionLocked(r)
		headersOK = hasPortalHeaders(r, sess)
	}
	status := f.residenceWriteStatus
	respBody := f.residenceWriteBody
	f.mu.Unlock()
	if !ok || !headersOK {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if status == 0 {
		status = http.StatusOK
		if respBody == "" {
			respBody = `{}`
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, respBody)
}

func (f *rrFake) serveNotices(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Accept") != acceptJSON {
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	q := r.URL.Query()
	filters, filtered := q["filter"]
	if filtered && (len(filters) != 1 || filters[0] == "") {
		w.WriteHeader(http.StatusInternalServerError) // what the live portal does
		return
	}
	if len(q["page"]) != 1 || len(q["pageSize"]) != 1 || len(q) > 3 || (len(q) == 3 && !filtered) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	page, err := strconv.Atoi(q.Get("page"))
	if err != nil || page < 1 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	size, err := strconv.Atoi(q.Get("pageSize"))
	if err != nil || size < 1 || size > maxNoticesPageSize {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	filter := q.Get("filter")
	if filter != "" && filter != unreadNoticesFilter {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	body := f.notices
	_, ok := f.liveSessionLocked(r)
	headersOK := false
	if ok {
		sess, _ := f.liveSessionLocked(r)
		headersOK = hasPortalHeaders(r, sess)
	}
	f.mu.Unlock()
	if !ok || !headersOK {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if body == "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	rrWriteJSON(w, http.StatusOK, body)
}

func (f *rrFake) serveRestrictions(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	body := f.restrictions
	if f.restrictionPosted {
		f.restrictionPosted = false
		if len(f.restrictionAfterReads) > 0 {
			body = f.restrictionAfterReads[0]
			f.restrictionAfterReads = f.restrictionAfterReads[1:]
		}
	}
	f.mu.Unlock()
	f.serveReadAnswer(w, r, body)
}

func (f *rrFake) serveRestrictionSet(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Accept") != acceptJSON || r.Header.Get("Content-Type") != acceptJSON {
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	if r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	_, ok := f.liveSessionLocked(r)
	headersOK := false
	if ok {
		sess, _ := f.liveSessionLocked(r)
		headersOK = hasPortalHeaders(r, sess)
	}
	if !ok || !headersOK {
		f.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	status := f.restrictionWriteStatus
	respBody := f.restrictionWriteBody
	if status == 0 {
		status = http.StatusOK
		if respBody == "" {
			respBody = `{}`
		}
	}
	if status >= 200 && status < 300 {
		updated, updateErr := updateRestrictionBody(f.restrictions, body)
		if updateErr != nil {
			f.mu.Unlock()
			rrWriteJSON(w, http.StatusBadRequest, `{"customCode":1}`)
			return
		}
		f.restrictions = updated
		f.restrictionPosted = true
	}
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, respBody)
}

func updateRestrictionBody(current string, posted []byte) (string, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(current), &top); err != nil || top == nil {
		return "", fmt.Errorf("current restrictions are not an object")
	}
	var branch map[string]json.RawMessage
	if err := json.Unmarshal(posted, &branch); err != nil || branch == nil {
		return "", fmt.Errorf("posted branch is not an object")
	}
	var typ string
	if err := json.Unmarshal(branch["type"], &typ); err != nil {
		return "", fmt.Errorf("posted branch has no type")
	}
	key := "advertPersonRestrictions"
	if typ == restrictionKindResearch {
		key = "researchPersonRestrictions"
	} else if typ != restrictionKindAdvert {
		return "", fmt.Errorf("posted branch has an unknown type")
	}
	var rows []map[string]any
	if err := json.Unmarshal(branch["restrictions"], &rows); err != nil {
		return "", fmt.Errorf("posted branch has no restriction rows")
	}
	for _, row := range rows {
		row["valid"] = true
	}
	rowsRaw, err := json.Marshal(rows)
	if err != nil {
		return "", err
	}
	branch["restrictions"] = rowsRaw
	branchRaw, err := json.Marshal(branch)
	if err != nil {
		return "", err
	}
	top[key] = branchRaw
	updated, err := json.Marshal(top)
	if err != nil {
		return "", err
	}
	return string(updated), nil
}

func (f *rrFake) serveDataTracker(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	body := f.dataTracker
	f.mu.Unlock()
	f.serveReadAnswer(w, r, body)
}

func (f *rrFake) serveRenew(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Accept") != acceptJSON {
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	if r.Header.Get("Content-Type") != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if r.Body != nil {
		body, err := io.ReadAll(io.LimitReader(r.Body, 8))
		if err != nil || len(body) != 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	}
	f.mu.Lock()
	f.renewCalls++
	mode := f.renewMode
	if len(f.nextRenewMode) > 0 {
		mode = f.nextRenewMode[0]
		f.nextRenewMode = f.nextRenewMode[1:]
	}
	sess, ok := f.liveSessionLocked(r)
	if !ok || !hasPortalHeaders(r, sess) {
		f.mu.Unlock()
		rrWriteJSON(w, http.StatusOK, "false")
		return
	}
	switch mode {
	case "false":
		c, _ := r.Cookie(fakeRRSessionCookie)
		if c != nil {
			delete(f.sessions, c.Value)
		}
		f.mu.Unlock()
		rrWriteJSON(w, http.StatusOK, "false")
	case "malformed":
		f.mu.Unlock()
		rrWriteJSON(w, http.StatusOK, `{"renewed":true,"marker":"`+testMarker+`"}`)
	case "html":
		f.mu.Unlock()
		rrWriteHTML(w, "<html><body>"+testMarker+"</body></html>")
	case "empty":
		f.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	case "500":
		f.mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	case "401":
		f.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
	case "403":
		f.mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
	default:
		f.mu.Unlock()
		rrWriteJSON(w, http.StatusOK, "true")
	}
}

func (f *rrFake) serveGovSSO(w http.ResponseWriter, r *http.Request) {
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
		rrRedirect(w, fakeRRTARAOrigin+"/auth/init?login_challenge="+
			url.QueryEscape(r.URL.Query().Get("login_challenge")))
	case r.Method == http.MethodGet && r.URL.Path == "/oauth2/callback":
		code := r.URL.Query().Get("code")
		if code == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		person, ok := f.codes[code]
		if ok {
			delete(f.codes, code)
		}
		landing := f.tokenLocked("tab")
		if ok && person != "" {
			f.landings[landing] = person
		}
		f.mu.Unlock()
		if !ok || person == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		rrRedirect(w, f.origin+fakeRRLandingPath+"?TabId="+url.QueryEscape(landing))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *rrFake) serveTARA(w http.ResponseWriter, r *http.Request) {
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

func (f *rrFake) serveTARAInit(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("login_challenge") == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	csrf := f.tokenLocked("tara-csrf")
	session := f.tokenLocked("tara-session")
	f.attempts[session] = &rrTARAAttempt{csrf: csrf}
	f.current = session
	f.mu.Unlock()
	w.Header().Add("Set-Cookie", (&http.Cookie{
		Name: "SESSION", Value: session, Path: "/", Secure: true, HttpOnly: true,
	}).String())
	rrWriteHTML(w, `<!DOCTYPE html><html><body><form id="sidQrCodeForm" method="post">`+
		`<input type="hidden" name="_csrf" value="`+csrf+`"/></form></body></html>`)
}

func (f *rrFake) attemptLocked(r *http.Request) (*rrTARAAttempt, bool) {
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

func (f *rrFake) postedAttemptLocked(r *http.Request) (*rrTARAAttempt, bool) {
	a, ok := f.attemptLocked(r)
	if !ok || a.csrf == "" || r.PostFormValue("_csrf") != a.csrf {
		return nil, false
	}
	return a, true
}

func (f *rrFake) serveQRInit(w http.ResponseWriter, r *http.Request) {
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
	rrWriteJSON(w, http.StatusOK, `{}`)
}

func (f *rrFake) serveQRPoll(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Requested-With") != "XMLHttpRequest" ||
		r.Header.Get("Referer") != fakeRRTARAOrigin+"/auth/sid/qr-code/init" {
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
		rrWriteJSON(w, http.StatusOK, `{"status":"COMPLETED"}`)
		return
	}
	rrWriteJSON(w, http.StatusOK, `{"status":"PENDING"}`)
}

func (f *rrFake) serveMIDInit(w http.ResponseWriter, r *http.Request) {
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
	rrWriteHTML(w, `<html><body><p>Kontrollkood: `+fakeRRControlCode+`</p></body></html>`)
}

func (f *rrFake) serveMIDPoll(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Requested-With") != "XMLHttpRequest" ||
		r.Header.Get("Referer") != fakeRRTARAOrigin+"/auth/mid/init" {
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
		rrWriteJSON(w, http.StatusOK, `{"name":"COMPLETED"}`)
		return
	}
	rrWriteJSON(w, http.StatusOK, `{"name":"PENDING"}`)
}

func (f *rrFake) serveAccept(w http.ResponseWriter, r *http.Request) {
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
	rrRedirect(w, fakeRRGovSSOOrigin+"/oauth2/callback?code="+url.QueryEscape(code))
}

func rrWriteJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func rrWriteHTML(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, body)
}

func rrRedirect(w http.ResponseWriter, target string) {
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusFound)
}

func rrCookieValues(rec rrRecordedRequest) map[string]string {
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

func requireRRPortalHeaders(t *testing.T, what string, rec rrRecordedRequest, landing string) {
	t.Helper()
	if what == "" {
		t.Fatal("requireRRPortalHeaders needs a description")
	}
	if landing == "" {
		t.Fatal("requireRRPortalHeaders needs the expected landing value")
	}
	if got := rec.Header.Get(tara.LandingHeaderTabID); got != landing {
		t.Fatalf("%s did not carry the saved tabId landing header", what)
	}
	if got := rec.Header.Get(tara.CurrentLanguageName); got != "et" {
		t.Fatalf("%s carried currentLanguage %q, want et", what, got)
	}
}

func requireRRPortalCookie(t *testing.T, what string, rec rrRecordedRequest, cookie string) {
	t.Helper()
	if cookie == "" {
		t.Fatal("requireRRPortalCookie needs the expected cookie value")
	}
	values := rrCookieValues(rec)
	if len(values) != 1 {
		t.Fatalf("%s carried %d cookie(s), want exactly the declared session cookie", what, len(values))
	}
	if got, ok := values[fakeRRSessionCookie]; !ok || got != cookie {
		t.Fatalf("%s did not carry the declared __Host-sessionHandle cookie", what)
	}
}

func rrLogin(t *testing.T, f *rrFake, broker tara.Broker, offer authn.Offer) {
	t.Helper()
	if f == nil || broker == nil {
		t.Fatal("rrLogin needs a fake and a broker")
	}
	if offer.Binding != "govsso" {
		t.Fatalf("the population register binding is %q, want govsso", offer.Binding)
	}
	switch offer.Method {
	case tara.LoginSmartIDQR, tara.LoginMobileID:
	default:
		t.Fatalf("the population register login offered unsupported method %q", offer.Method)
	}
	f.LoginAs(testSubjectCode)
	startMark := len(f.Requests())
	opts := tara.LoginOptions{Binding: offer.Binding, Method: offer.Method}
	if offer.Method == tara.LoginMobileID {
		opts.Phone = fakeRRPhone
		opts.IDCode = testSubjectCode
	}
	id, err := broker.BeginLogin("rahvastikuregister", opts)
	if err != nil {
		t.Fatalf("BeginLogin returned an error with code %q", tara.CodeOf(err))
	}
	if id == "" {
		t.Fatal("BeginLogin returned an empty attempt id")
	}
	pollPath := "/auth/sid/qr-code/poll"
	switch offer.Method {
	case tara.LoginSmartIDQR:
		rrWaitRequestSince(t, f, startMark, http.MethodPost, "/auth/sid/qr-code/init")
	case tara.LoginMobileID:
		pollPath = "/auth/mid/poll"
		rrWaitRequestSince(t, f, startMark, http.MethodPost, "/auth/mid/init")
		fakeportal.Eventually(t, func() bool {
			return broker.Login("rahvastikuregister").ControlCode == fakeRRControlCode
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
	rrWaitRequestSince(t, f, startMark, http.MethodGet, pollPath)
	fakeportal.Eventually(t, func() bool {
		view := broker.Login("rahvastikuregister")
		if view.State != "done" && view.State != "failed" {
			return false
		}
		st, err := broker.Status("rahvastikuregister")
		return err == nil && st.State == tara.StateConnected &&
			st.Principal != nil && st.Principal.ID == testSubjectCode && !st.ExpiresAt.IsZero()
	})
	if view := broker.Login("rahvastikuregister"); view.State != "done" {
		t.Fatalf("the login ended in state %q with code %q, want done", view.State, view.Code)
	}
}

func rrWaitRequestSince(t *testing.T, f *rrFake, mark int, method, path string) {
	t.Helper()
	if mark < 0 || mark > len(f.Requests()) {
		t.Fatal("rrWaitRequestSince needs a valid starting mark")
	}
	fakeportal.Eventually(t, func() bool {
		for _, rec := range f.Requests()[mark:] {
			if rec.Method == method && rec.Path == path {
				return true
			}
		}
		return false
	})
}

func rrRunTool(t *testing.T, broker tara.Broker, svc *Service, tool, args string) (any, tara.Actor, error, bool) {
	t.Helper()
	if broker == nil || svc == nil {
		t.Fatal("rrRunTool needs a broker and the service")
	}
	if tool == "" {
		t.Fatal("rrRunTool needs a tool name")
	}
	if args == "" {
		t.Fatal("rrRunTool needs an explicit argument object")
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

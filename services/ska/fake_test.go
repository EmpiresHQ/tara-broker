package ska

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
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

// The exact origins of the offline SKA fixture: the synthetic portal host,
// the identity broker GovSSO and TARA. Every request must name one of them
// exactly; the transport has no fallback.
const (
	fakeSKAOrigin       = "https://iseteenindus.ska.test"
	fakeSKATARAOrigin   = "https://tara.test"
	fakeSKAGovSSOOrigin = "https://govsso.test"
	fakeSKAGovSSOHost   = "govsso.test"

	fakeSKAPhone       = "+37250000000"
	fakeSKAControlCode = "4321"
	fakeSKASessionTTL  = 10 * time.Minute
	fakeSKACSRFValue   = "synthetic-xsrf"

	fakeSKALoginStartPath   = "/auth/login"
	fakeSKAAuthenticatePath = "/auth/authenticate"
	fakeSKAUserinfoPath     = "/auth/session/userinfo"

	fakeSKABenefitsPath    = "/auth/gateway/benefit/portal/api/benefits"
	fakeSKABenefitPathBase = "/auth/gateway/benefit/portal/api/benefits/"
	fakeSKAPaymentsPath    = "/auth/gateway/parental-benefit/portal/api/payout-notice/all"
	fakeSKAPaymentPathBase = "/auth/gateway/parental-benefit/portal/api/payout-notice/"
)

// skaRecordedRequest is one request the fixture saw, including the injected
// clock reading at arrival. Headers are a copy and are never printed.
type skaRecordedRequest struct {
	At     time.Time
	Origin string
	Method string
	Path   string
	Query  string
	Header http.Header
}

// skaInquiryWrite is one validated multipart inquiry write the fake accepted.
type skaInquiryWrite struct {
	Kind     string
	ID       string
	PartName string
	Body     string
}

// skaPlanWrite is one validated child leave plan write the fake accepted.
type skaPlanWrite struct {
	Body string
}

type skaTARAAttempt struct {
	csrf      string
	confirmed bool
	as        string
}

type skaPortalSession struct {
	person string
	expiry time.Time
}

// skaFake scripts the GovSSO/TARA login chain and the portal session answers
// on exact origins, using the injected fake clock.
type skaFake struct {
	origin string
	clock  *fakeportal.FakeClock
	base   http.RoundTripper

	mu                 sync.Mutex
	seq                int
	requests           []skaRecordedRequest
	arrived            chan struct{}
	loginAs            string
	current            string
	attempts           map[string]*skaTARAAttempt
	codes              map[string]string
	sessions           map[string]*skaPortalSession
	lastValue          string
	lastCSRF           string
	omitLoginCSRF      bool
	userMode           string
	dataMode           string
	paymentsPageBody   string
	inboxItems         []string
	inquiryStatus      int
	inquiryBody        string
	messageSubjectsSeq []string
	messageSubjectsIdx int
	writes             []skaInquiryWrite
	planStatus         int
	planBody           string
	planWrites         []skaPlanWrite
	responses          map[string]skaPathResponse
}

type skaPathResponse struct {
	status int
	body   string
}

func newSkaFake(t *testing.T) *skaFake {
	t.Helper()
	f := &skaFake{
		origin:    fakeSKAOrigin,
		clock:     fakeportal.NewFakeClock(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)),
		attempts:  make(map[string]*skaTARAAttempt),
		codes:     make(map[string]string),
		sessions:  make(map[string]*skaPortalSession),
		arrived:   make(chan struct{}),
		userMode:  "live",
		dataMode:  "live",
		responses: make(map[string]skaPathResponse),
	}
	f.base = fakeportal.Transport(map[string]http.Handler{
		fakeSKAOrigin:       http.HandlerFunc(f.servePortal),
		fakeSKATARAOrigin:   http.HandlerFunc(f.serveTARA),
		fakeSKAGovSSOOrigin: http.HandlerFunc(f.serveGovSSO),
	})
	return f
}

func (f *skaFake) Transport() http.RoundTripper { return skaFakeTransport{f} }

type skaFakeTransport struct{ f *skaFake }

func (tr skaFakeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r == nil || r.URL == nil {
		return nil, fmt.Errorf("ska fake: request without a URL")
	}
	f := tr.f
	var header http.Header
	if r.Header != nil {
		header = r.Header.Clone()
	}
	origin := strings.ToLower(r.URL.Scheme) + "://" + strings.ToLower(r.URL.Host)
	f.mu.Lock()
	f.requests = append(f.requests, skaRecordedRequest{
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

func (f *skaFake) tokenLocked(prefix string) string {
	f.seq++
	return fmt.Sprintf("%s-%d", prefix, f.seq)
}

func (f *skaFake) Requests() []skaRecordedRequest {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]skaRecordedRequest, len(f.requests))
	for i, rec := range f.requests {
		if rec.Header != nil {
			rec.Header = rec.Header.Clone()
		}
		out[i] = rec
	}
	return out
}

func (f *skaFake) requestsTo(origin, method, path string) []skaRecordedRequest {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []skaRecordedRequest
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

func (f *skaFake) requestsToQuery(origin, method, path, query string) []skaRecordedRequest {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []skaRecordedRequest
	for _, rec := range f.requests {
		if rec.Origin == origin && rec.Method == method && rec.Path == path && rec.Query == query {
			if rec.Header != nil {
				rec.Header = rec.Header.Clone()
			}
			out = append(out, rec)
		}
	}
	return out
}

func (f *skaFake) countOriginMethodPath(origin, method, path string) int {
	return len(f.requestsTo(origin, method, path))
}

func (f *skaFake) WaitRequest(t *testing.T, method, path string) {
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

func (f *skaFake) LoginAs(id string) {
	if f == nil || id == "" {
		return
	}
	f.mu.Lock()
	f.loginAs = id
	f.mu.Unlock()
}

func (f *skaFake) Confirm() {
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

func (f *skaFake) SetUserinfoMode(t *testing.T, mode string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetUserinfoMode needs a fixture")
	}
	switch mode {
	case "live", "expired", "html":
	default:
		t.Fatalf("unknown SKA userinfo mode %q", mode)
	}
	f.mu.Lock()
	f.userMode = mode
	f.mu.Unlock()
}

func (f *skaFake) SetDataMode(t *testing.T, mode string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetDataMode needs a fixture")
	}
	switch mode {
	case "live", "html":
	default:
		t.Fatalf("unknown SKA data mode %q", mode)
	}
	f.mu.Lock()
	f.dataMode = mode
	f.mu.Unlock()
}

func (f *skaFake) SetPaymentsPageBody(t *testing.T, body string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetPaymentsPageBody needs a fixture")
	}
	f.mu.Lock()
	f.paymentsPageBody = body
	f.mu.Unlock()
}

func (f *skaFake) SetPathResponse(t *testing.T, path string, status int, body string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetPathResponse needs a fixture")
	}
	f.mu.Lock()
	f.responses[path] = skaPathResponse{status: status, body: body}
	f.mu.Unlock()
}

func (f *skaFake) latestSessionValue() string {
	if f == nil {
		return ""
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastValue
}

func (f *skaFake) latestCSRFValue() string {
	if f == nil {
		return ""
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastCSRF
}

func (f *skaFake) SetOmitLoginCSRF(t *testing.T, omit bool) {
	t.Helper()
	if f == nil {
		t.Fatal("SetOmitLoginCSRF needs a fixture")
	}
	f.mu.Lock()
	f.omitLoginCSRF = omit
	f.mu.Unlock()
}

func (f *skaFake) SetInboxItems(t *testing.T, items []string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetInboxItems needs a fixture")
	}
	f.mu.Lock()
	f.inboxItems = append([]string(nil), items...)
	f.mu.Unlock()
}

func (f *skaFake) SetMessageSubjectsSequence(t *testing.T, bodies ...string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetMessageSubjectsSequence needs a fixture")
	}
	f.mu.Lock()
	f.messageSubjectsSeq = append([]string(nil), bodies...)
	f.messageSubjectsIdx = 0
	f.mu.Unlock()
}

func (f *skaFake) SetInquiryWriteResponse(t *testing.T, status int, body string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetInquiryWriteResponse needs a fixture")
	}
	f.mu.Lock()
	f.inquiryStatus = status
	f.inquiryBody = body
	f.mu.Unlock()
}

func (f *skaFake) InquiryWrites() []skaInquiryWrite {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]skaInquiryWrite(nil), f.writes...)
}

func (f *skaFake) SetPlanWriteResponse(t *testing.T, status int, body string) {
	t.Helper()
	if f == nil {
		t.Fatal("SetPlanWriteResponse needs a fixture")
	}
	f.mu.Lock()
	f.planStatus = status
	f.planBody = body
	f.mu.Unlock()
}

func (f *skaFake) PlanWrites() []skaPlanWrite {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]skaPlanWrite(nil), f.planWrites...)
}

func (f *skaFake) liveSessionLocked(r *http.Request, now time.Time) (*skaPortalSession, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return nil, false
	}
	s := f.sessions[c.Value]
	if s == nil || !now.Before(s.expiry) {
		return nil, false
	}
	return s, true
}

func (f *skaFake) servePortal(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == fakeSKALoginStartPath:
		f.servePortalLoginStart(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKAAuthenticatePath:
		f.servePortalAuthenticate(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKAUserinfoPath:
		f.serveUserinfo(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKABenefitsPath:
		f.serveBenefitsList(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, fakeSKABenefitPathBase):
		f.serveBenefitDetail(w, r, strings.TrimPrefix(r.URL.Path, fakeSKABenefitPathBase))
	case r.Method == http.MethodGet && r.URL.Path == fakeSKAPaymentsPath:
		f.servePaymentsList(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, fakeSKAPaymentPathBase):
		f.servePaymentDetail(w, r, strings.TrimPrefix(r.URL.Path, fakeSKAPaymentPathBase))
	case r.Method == http.MethodGet && r.URL.Path == fakeSKAAllowancePlanningPath:
		f.serveFixedData(w, r, fakeSKAAllowancePlanningPath, fakeSKAAllowancePlanningJSON)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKAPaternityLeavePath:
		f.serveFixedData(w, r, fakeSKAPaternityLeavePath, fakeSKAPaternityLeaveJSON)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKASeniorityPath:
		f.serveFixedData(w, r, fakeSKASeniorityPath, fakeSKASeniorityJSON)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKAPensionDataPath:
		f.serveFixedData(w, r, fakeSKAPensionDataPath, fakeSKAPensionDataJSON)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKAFundedVisibilityPath:
		f.serveFixedData(w, r, fakeSKAFundedVisibilityPath, fakeSKAFundedVisibilityJSON)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKAFundedPensionPath:
		f.serveFixedData(w, r, fakeSKAFundedPensionPath, fakeSKAFundedPensionJSON)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKADisabilityAppsPath:
		f.serveFixedData(w, r, fakeSKADisabilityAppsPath, fakeSKADisabilityAppsJSON)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKADisabilityQualsPath:
		f.serveFixedData(w, r, fakeSKADisabilityQualsPath, fakeSKADisabilityQualsJSON)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKAPensionAppsPath:
		f.serveFixedData(w, r, fakeSKAPensionAppsPath, fakeSKAPensionAppsJSON)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKAAlimonyReportsPath:
		f.serveFixedData(w, r, fakeSKAAlimonyReportsPath, fakeSKAAlimonyReportsJSON)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKAEligibilityPath:
		f.serveFixedData(w, r, fakeSKAEligibilityPath, fakeSKAEligibilityJSON)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKAInboxPath:
		f.serveInbox(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKAMessageSubjectsPath:
		f.serveMessageSubjects(w, r)
	case r.Method == http.MethodPost && r.URL.Path == fakeSKAInboxNewPath:
		f.serveInquiryNew(w, r)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, fakeSKAInboxPath+"/") &&
		strings.HasSuffix(r.URL.Path, "/reply"):
		f.serveInquiryReply(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKAChildLeaveMetaPath:
		f.serveChildLeaveMeta(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKAChildLeaveAccountsPath:
		f.serveChildLeaveAccounts(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKAChildLeaveEmployersPath:
		f.serveChildLeaveEmployers(w, r)
	case r.Method == http.MethodPost && r.URL.Path == fakeSKAChildLeavePlanPath:
		f.serveChildLeavePlan(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeSKADocumentsIncomingPath:
		f.serveDocuments(w, r, fakeSKADocumentsIncomingPath, "incoming")
	case r.Method == http.MethodGet && r.URL.Path == fakeSKADocumentsOtherPath:
		f.serveDocuments(w, r, fakeSKADocumentsOtherPath, "other")
	default:
		// Measured: an unknown path may answer 200 with an HTML body.
		skaWriteHTML(w, `<html><body>unknown path</body></html>`)
	}
}

func (f *skaFake) servePortalLoginStart(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	challenge := f.tokenLocked("challenge")
	f.mu.Unlock()
	skaRedirect(w, fakeSKAGovSSOOrigin+"/oauth2/auth?login_challenge="+url.QueryEscape(challenge))
}

func (f *skaFake) servePortalAuthenticate(w http.ResponseWriter, r *http.Request) {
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
	value := f.tokenLocked("session")
	f.sessions[value] = &skaPortalSession{
		person: person,
		expiry: f.clock.Now().Add(fakeSKASessionTTL),
	}
	f.lastValue = value
	omitCSRF := f.omitLoginCSRF
	if omitCSRF {
		f.lastCSRF = ""
	} else {
		f.lastCSRF = fakeSKACSRFValue
	}
	f.mu.Unlock()

	w.Header().Add("Set-Cookie", (&http.Cookie{
		Name: sessionCookie, Value: value, Path: "/", Secure: true, HttpOnly: true,
	}).String())
	if !omitCSRF {
		w.Header().Add("Set-Cookie", (&http.Cookie{
			Name: csrfCookie, Value: fakeSKACSRFValue, Path: "/", Secure: true,
		}).String())
	}
	skaWriteHTML(w, "<html><body>SKA landing</body></html>")
}

func (f *skaFake) serveUserinfo(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Accept") != acceptJSON {
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	if r.Header.Get("Represented-Id") != "" || r.Header.Get("X-XSRF-TOKEN") != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	now := f.clock.Now()
	f.mu.Lock()
	mode := f.userMode
	if mode == "html" {
		f.mu.Unlock()
		skaWriteHTML(w, `<html><body>`+testMarker+`</body></html>`)
		return
	}
	if mode == "expired" {
		f.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	sess, ok := f.liveSessionLocked(r, now)
	if !ok {
		f.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	query := r.URL.RawQuery
	switch query {
	case "":
	case "userActive=true":
		sess.expiry = now.Add(fakeSKASessionTTL)
	default:
		f.mu.Unlock()
		skaWriteHTML(w, `<html><body>bad query</body></html>`)
		return
	}
	person := sess.person
	expiry := sess.expiry.UnixMilli()
	f.mu.Unlock()

	body := fmt.Sprintf(
		`{"app":"iseteenindus","familyName":"MAASIKAS","givenName":"MARI",`+
			`"name":%q,"personalCode":%q,"representations":[{"customer":`+
			`{"code":%q,"id":123456,"name":%q,"type":"NATURAL"},"types":["SELF"]}],`+
			`"roles":[],"scope":"SELF","sessionExpiry":%d,"userId":123456}`,
		testSubjectName, "EE"+person, "EE"+person, testSubjectName, expiry)
	skaWriteJSON(w, http.StatusOK, body)
}

func (f *skaFake) requireDataSession(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Accept") != acceptJSON {
		w.WriteHeader(http.StatusNotAcceptable)
		return false
	}
	if r.Header.Get("Represented-Id") != "" || r.Header.Get("X-XSRF-TOKEN") != "" {
		w.WriteHeader(http.StatusBadRequest)
		return false
	}
	f.mu.Lock()
	mode := f.dataMode
	_, ok := f.liveSessionLocked(r, f.clock.Now())
	f.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return false
	}
	if mode == "html" {
		skaWriteHTML(w, `<html><body>`+fakeSKAAccount+` `+testMarker+`</body></html>`)
		return false
	}
	return true
}

func (f *skaFake) serveBenefitsList(w http.ResponseWriter, r *http.Request) {
	if !f.requireDataSession(w, r) {
		return
	}
	skaWriteJSON(w, http.StatusOK, fakeSKABenefitsListJSON)
}

func (f *skaFake) serveBenefitDetail(w http.ResponseWriter, r *http.Request, id string) {
	if !f.requireDataSession(w, r) {
		return
	}
	if id != fakeSKABenefitID {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	skaWriteJSON(w, http.StatusOK, fakeSKABenefitDetailJSON)
}

func (f *skaFake) servePaymentsList(w http.ResponseWriter, r *http.Request) {
	if !f.requireDataSession(w, r) {
		return
	}
	q := r.URL.Query()
	if q.Get("sort") != paymentSort {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	page, err := strconv.Atoi(q.Get("page"))
	if err != nil || page < 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	size, err := strconv.Atoi(q.Get("size"))
	if err != nil || size < 1 || size > maxPaymentLimit {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	override := f.paymentsPageBody
	f.mu.Unlock()
	if override != "" {
		skaWriteJSON(w, http.StatusOK, override)
		return
	}
	skaWriteJSON(w, http.StatusOK, fakeSKAPaymentsPageJSON(page, size))
}

func (f *skaFake) servePaymentDetail(w http.ResponseWriter, r *http.Request, id string) {
	if !f.requireDataSession(w, r) {
		return
	}
	if id != fakeSKAPaymentID {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	skaWriteJSON(w, http.StatusOK, fakeSKAPaymentDetailJSON)
}

func (f *skaFake) writeDataJSON(w http.ResponseWriter, path, body string) {
	f.mu.Lock()
	override, ok := f.responses[path]
	f.mu.Unlock()
	if ok {
		status := override.status
		if status != 0 && status != http.StatusOK {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(status)
			if override.body != "" {
				_, _ = io.WriteString(w, override.body)
			}
			return
		}
		if override.body != "" {
			body = override.body
		}
	}
	skaWriteJSON(w, http.StatusOK, body)
}

func (f *skaFake) serveFixedData(w http.ResponseWriter, r *http.Request, path, body string) {
	if !f.requireDataSession(w, r) {
		return
	}
	f.writeDataJSON(w, path, body)
}

func (f *skaFake) serveInbox(w http.ResponseWriter, r *http.Request) {
	if !f.requireDataSession(w, r) {
		return
	}
	q := r.URL.Query()
	page, err := strconv.Atoi(q.Get("page"))
	if err != nil || page < 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	size, err := strconv.Atoi(q.Get("size"))
	if err != nil || size < 1 || size > maxPaymentLimit {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	items := append([]string(nil), f.inboxItems...)
	f.mu.Unlock()
	if items == nil {
		items = fakeSKAInquiries
	}
	f.writeDataJSON(w, fakeSKAInboxPath, fakeSKAInboxPageItemsJSON(items, page, size))
}

func (f *skaFake) serveMessageSubjects(w http.ResponseWriter, r *http.Request) {
	if !f.requireDataSession(w, r) {
		return
	}
	f.mu.Lock()
	seq := append([]string(nil), f.messageSubjectsSeq...)
	idx := f.messageSubjectsIdx
	if len(seq) > 0 {
		f.messageSubjectsIdx++
	}
	f.mu.Unlock()
	if len(seq) > 0 {
		if idx >= len(seq) {
			idx = len(seq) - 1
		}
		skaWriteJSON(w, http.StatusOK, seq[idx])
		return
	}
	f.writeDataJSON(w, fakeSKAMessageSubjectsPath, fakeSKAMessageSubjectsJSON)
}

func (f *skaFake) requireInquiryWriteSession(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Accept") != acceptJSON {
		w.WriteHeader(http.StatusNotAcceptable)
		return false
	}
	if r.Header.Get("Represented-Id") != "" {
		w.WriteHeader(http.StatusBadRequest)
		return false
	}
	c, err := r.Cookie(csrfCookie)
	if err != nil || c.Value == "" || r.Header.Get(csrfHeader) != c.Value {
		w.WriteHeader(http.StatusForbidden)
		return false
	}
	f.mu.Lock()
	_, ok := f.liveSessionLocked(r, f.clock.Now())
	f.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return false
	}
	return true
}

func readInquiryMultipartPart(r *http.Request, want string) ([]byte, error) {
	ct := r.Header.Get("Content-Type")
	media, params, err := mime.ParseMediaType(ct)
	if err != nil || media != "multipart/form-data" || params["boundary"] == "" {
		return nil, errors.New("not multipart/form-data")
	}
	mr := multipart.NewReader(r.Body, params["boundary"])
	part, err := mr.NextPart()
	if err != nil {
		return nil, err
	}
	if part.FormName() != want {
		return nil, errors.New("wrong part name")
	}
	partType, _, err := mime.ParseMediaType(part.Header.Get("Content-Type"))
	if err != nil || partType != "application/json" {
		return nil, errors.New("wrong part type")
	}
	data, err := io.ReadAll(part)
	if err != nil {
		return nil, err
	}
	if _, err := mr.NextPart(); !errors.Is(err, io.EOF) {
		return nil, errors.New("extra part")
	}
	return data, nil
}

func (f *skaFake) writeInquiryResponse(w http.ResponseWriter) {
	f.mu.Lock()
	status := f.inquiryStatus
	body := f.inquiryBody
	f.mu.Unlock()
	if status == 0 {
		status = http.StatusAccepted
	}
	if body != "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	if body != "" {
		_, _ = io.WriteString(w, body)
	}
}

func (f *skaFake) serveInquiryNew(w http.ResponseWriter, r *http.Request) {
	if !f.requireInquiryWriteSession(w, r) {
		return
	}
	body, err := readInquiryMultipartPart(r, "message")
	if err != nil || validateNewInquiryBody(body) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.writes = append(f.writes, skaInquiryWrite{
		Kind: "new", PartName: "message", Body: string(body),
	})
	f.mu.Unlock()
	f.writeInquiryResponse(w)
}

func (f *skaFake) serveInquiryReply(w http.ResponseWriter, r *http.Request) {
	if !f.requireInquiryWriteSession(w, r) {
		return
	}
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, fakeSKAInboxPath+"/"), "/reply")
	if id == "" || strings.Contains(id, "/") {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	body, err := readInquiryMultipartPart(r, "reply")
	if err != nil || validateReplyInquiryBody(body) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.writes = append(f.writes, skaInquiryWrite{
		Kind: "reply", ID: id, PartName: "reply", Body: string(body),
	})
	f.mu.Unlock()
	f.writeInquiryResponse(w)
}

func (f *skaFake) serveChildLeaveMeta(w http.ResponseWriter, r *http.Request) {
	if !f.requireDataSession(w, r) {
		return
	}
	q := r.URL.Query()
	if len(q) != 1 || q.Get("subjectId") == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.writeDataJSON(w, fakeSKAChildLeaveMetaPath, fakeSKAChildLeaveMetaJSON)
}

func (f *skaFake) serveChildLeaveAccounts(w http.ResponseWriter, r *http.Request) {
	if !f.requireDataSession(w, r) {
		return
	}
	if r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.writeDataJSON(w, fakeSKAChildLeaveAccountsPath, fakeSKAChildLeaveAccountsJSON)
}

func (f *skaFake) serveChildLeaveEmployers(w http.ResponseWriter, r *http.Request) {
	if !f.requireDataSession(w, r) {
		return
	}
	q := r.URL.Query()
	if q.Get("userId") != "" {
		skaWriteHTML(w, `<html><body>bad employer query</body></html>`)
		return
	}
	for key := range q {
		if key != "receiverId" {
			skaWriteHTML(w, `<html><body>bad employer query</body></html>`)
			return
		}
	}
	f.writeDataJSON(w, fakeSKAChildLeaveEmployersPath, fakeSKAChildLeaveEmployersJSON)
}

func (f *skaFake) serveChildLeavePlan(w http.ResponseWriter, r *http.Request) {
	if !f.requireInquiryWriteSession(w, r) {
		return
	}
	if r.Header.Get("Content-Type") != acceptJSON {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil || validatePlanChildLeaveBody(body) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.planWrites = append(f.planWrites, skaPlanWrite{Body: string(body)})
	f.mu.Unlock()
	f.writePlanResponse(w)
}

func (f *skaFake) writePlanResponse(w http.ResponseWriter) {
	f.mu.Lock()
	status := f.planStatus
	body := f.planBody
	f.mu.Unlock()
	if status == 0 {
		status = http.StatusAccepted
	}
	if body != "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	if body != "" {
		_, _ = io.WriteString(w, body)
	}
}

func (f *skaFake) serveDocuments(w http.ResponseWriter, r *http.Request, path, kind string) {
	if !f.requireDataSession(w, r) {
		return
	}
	q := r.URL.Query()
	page, err := strconv.Atoi(q.Get("page"))
	if err != nil || page < 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	size, err := strconv.Atoi(q.Get("size"))
	if err != nil || size < 1 || size > maxPaymentLimit {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.writeDataJSON(w, path, fakeSKADocumentsPageJSON(kind, page, size))
}

func (f *skaFake) serveGovSSO(w http.ResponseWriter, r *http.Request) {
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
		skaRedirect(w, fakeSKATARAOrigin+"/auth/init?login_challenge="+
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
		skaRedirect(w, f.origin+fakeSKAAuthenticatePath+"?code="+url.QueryEscape(code))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *skaFake) serveTARA(w http.ResponseWriter, r *http.Request) {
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

func (f *skaFake) serveTARAInit(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("login_challenge") == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	csrf := f.tokenLocked("tara-csrf")
	session := f.tokenLocked("tara-session")
	f.attempts[session] = &skaTARAAttempt{csrf: csrf}
	f.current = session
	f.mu.Unlock()
	w.Header().Add("Set-Cookie", (&http.Cookie{
		Name: sessionCookie, Value: session, Path: "/", Secure: true, HttpOnly: true,
	}).String())
	skaWriteHTML(w, `<!DOCTYPE html><html><body><form id="sidQrCodeForm" method="post">`+
		`<input type="hidden" name="_csrf" value="`+csrf+`"/></form></body></html>`)
}

func (f *skaFake) attemptLocked(r *http.Request) (*skaTARAAttempt, bool) {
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

func (f *skaFake) postedAttemptLocked(r *http.Request) (*skaTARAAttempt, bool) {
	a, ok := f.attemptLocked(r)
	if !ok || a.csrf == "" || r.PostFormValue("_csrf") != a.csrf {
		return nil, false
	}
	return a, true
}

func (f *skaFake) serveQRInit(w http.ResponseWriter, r *http.Request) {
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
	skaWriteJSON(w, http.StatusOK, `{}`)
}

func (f *skaFake) serveQRPoll(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Requested-With") != "XMLHttpRequest" ||
		r.Header.Get("Referer") != fakeSKATARAOrigin+"/auth/sid/qr-code/init" {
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
		skaWriteJSON(w, http.StatusOK, `{"status":"COMPLETED"}`)
		return
	}
	skaWriteJSON(w, http.StatusOK, `{"status":"PENDING"}`)
}

func (f *skaFake) serveMIDInit(w http.ResponseWriter, r *http.Request) {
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
	skaWriteHTML(w, `<html><body><p>Kontrollkood: `+fakeSKAControlCode+`</p></body></html>`)
}

func (f *skaFake) serveMIDPoll(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Requested-With") != "XMLHttpRequest" ||
		r.Header.Get("Referer") != fakeSKATARAOrigin+"/auth/mid/init" {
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
		skaWriteJSON(w, http.StatusOK, `{"name":"COMPLETED"}`)
		return
	}
	skaWriteJSON(w, http.StatusOK, `{"name":"PENDING"}`)
}

func (f *skaFake) serveAccept(w http.ResponseWriter, r *http.Request) {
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
	skaRedirect(w, fakeSKAGovSSOOrigin+"/oauth2/callback?code="+url.QueryEscape(code))
}

func skaWriteJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func skaWriteHTML(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, body)
}

func skaRedirect(w http.ResponseWriter, target string) {
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusFound)
}

func skaCookies(rec skaRecordedRequest) []*http.Cookie {
	return (&http.Request{Header: rec.Header}).Cookies()
}

func requireSKASessionCookies(t *testing.T, what string, rec skaRecordedRequest, wantSession, wantCSRF string) {
	t.Helper()
	if wantSession == "" {
		t.Fatal("the fixture has no session cookie to compare with")
	}
	cookies := skaCookies(rec)
	sessionSeen := 0
	csrfSeen := 0
	sessionValue := ""
	csrfValue := ""
	for _, cookie := range cookies {
		switch cookie.Name {
		case sessionCookie:
			sessionSeen++
			sessionValue = cookie.Value
		case csrfCookie:
			csrfSeen++
			csrfValue = cookie.Value
		default:
			t.Fatalf("%s carried an undeclared cookie", what)
		}
	}
	if sessionSeen != 1 || sessionValue != wantSession {
		t.Fatalf("%s did not carry exactly the portal's own SESSION cookie", what)
	}
	if wantCSRF == "" {
		if csrfSeen != 0 {
			t.Fatalf("%s carried XSRF-TOKEN, want none", what)
		}
		return
	}
	if csrfSeen != 1 || csrfValue != wantCSRF {
		t.Fatalf("%s did not carry exactly the portal's own XSRF-TOKEN cookie", what)
	}
}

func requireSKANoForbiddenHeaders(t *testing.T, reqs []skaRecordedRequest) {
	t.Helper()
	for _, rec := range reqs {
		if rec.Header == nil {
			continue
		}
		if rec.Header.Get("Represented-Id") != "" {
			t.Fatal("a request carried Represented-Id, want none")
		}
		if rec.Header.Get("X-XSRF-TOKEN") != "" {
			t.Fatal("a request carried X-XSRF-TOKEN, want none")
		}
	}
}

func requireSKAOnlyOrigins(t *testing.T, f *skaFake, reqs []skaRecordedRequest) {
	t.Helper()
	if f == nil {
		t.Fatal("requireSKAOnlyOrigins needs a fixture")
	}
	requireSKANoForbiddenHeaders(t, reqs)
	for _, rec := range reqs {
		switch rec.Origin {
		case f.origin:
			switch {
			case rec.Method == http.MethodGet && rec.Path == fakeSKALoginStartPath:
			case rec.Method == http.MethodGet && rec.Path == fakeSKAAuthenticatePath:
			case rec.Method == http.MethodGet && rec.Path == fakeSKAUserinfoPath:
			default:
				t.Fatalf("the lifecycle sent an undeclared portal request %s %s", rec.Method, rec.Path)
			}
		case fakeSKAGovSSOOrigin:
			switch {
			case rec.Method == http.MethodGet && rec.Path == "/oauth2/auth":
			case rec.Method == http.MethodGet && rec.Path == "/oauth2/callback":
			default:
				t.Fatalf("the lifecycle sent an undeclared GovSSO request %s %s", rec.Method, rec.Path)
			}
		case fakeSKATARAOrigin:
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

func requireSKAIdentity(t *testing.T, what string, st tara.Status, wantRelation string) {
	t.Helper()
	if what == "" {
		t.Fatal("requireSKAIdentity needs a description")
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

func skaLogin(t *testing.T, f *skaFake, broker tara.Broker, offer authn.Offer) {
	t.Helper()
	if f == nil || broker == nil {
		t.Fatal("skaLogin needs a fake and a broker")
	}
	if offer.Binding != "govsso" {
		t.Fatalf("the ska binding is %q, want %q", offer.Binding, "govsso")
	}
	switch offer.Method {
	case tara.LoginSmartIDQR, tara.LoginMobileID:
	default:
		t.Fatalf("the ska login offered unsupported method %q", offer.Method)
	}
	f.LoginAs(testSubjectCode)
	opts := tara.LoginOptions{Binding: offer.Binding, Method: offer.Method}
	if offer.Method == tara.LoginMobileID {
		opts.Phone = fakeSKAPhone
		opts.IDCode = testSubjectCode
	}
	id, err := broker.BeginLogin("ska", opts)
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
			return broker.Login("ska").ControlCode == fakeSKAControlCode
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
	f.WaitRequest(t, http.MethodGet, pollPath)
	fakeportal.Eventually(t, func() bool {
		view := broker.Login("ska")
		if view.State != "done" && view.State != "failed" {
			return false
		}
		st, err := broker.Status("ska")
		return err == nil && st.State == tara.StateConnected &&
			st.Principal != nil && st.Principal.ID == testSubjectCode && !st.ExpiresAt.IsZero()
	})
	if view := broker.Login("ska"); view.State != "done" {
		t.Fatalf("the login ended in state %q with code %q, want done", view.State, view.Code)
	}
}

func skaAttempt(t *testing.T, f *skaFake, broker tara.Broker, offer authn.Offer) tara.LoginView {
	t.Helper()
	if f == nil || broker == nil {
		t.Fatal("skaAttempt needs a fake and a broker")
	}
	if offer.Binding != "govsso" {
		t.Fatalf("the ska binding is %q, want %q", offer.Binding, "govsso")
	}
	f.LoginAs(testSubjectCode)
	opts := tara.LoginOptions{Binding: offer.Binding, Method: offer.Method}
	if offer.Method == tara.LoginMobileID {
		opts.Phone = fakeSKAPhone
		opts.IDCode = testSubjectCode
	}
	id, err := broker.BeginLogin("ska", opts)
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
			return broker.Login("ska").ControlCode == fakeSKAControlCode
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
	f.WaitRequest(t, http.MethodGet, pollPath)
	fakeportal.Eventually(t, func() bool {
		view := broker.Login("ska")
		return view.State == "done" || view.State == "failed"
	})
	return broker.Login("ska")
}

func skaStatusNow(t *testing.T, broker tara.Broker, what string) tara.Status {
	t.Helper()
	if broker == nil {
		t.Fatal("skaStatusNow needs a broker")
	}
	st, err := broker.Status("ska")
	if err != nil {
		t.Fatalf("%s: Status returned an error with code %q", what, tara.CodeOf(err))
	}
	return st
}

func skaOffer(t *testing.T, broker tara.Broker, method tara.LoginMethod) authn.Offer {
	t.Helper()
	st := skaStatusNow(t, broker, "offer lookup")
	for _, offer := range st.Offers {
		if offer.Binding == "govsso" && offer.Method == method {
			return offer
		}
	}
	t.Fatalf("the ska service does not offer login method %q", method)
	return authn.Offer{}
}

func skaRunTool(t *testing.T, broker tara.Broker, svc *Service, tool, args string) (any, tara.Actor, error, bool) {
	t.Helper()
	if broker == nil || svc == nil {
		t.Fatal("skaRunTool needs a broker and the service")
	}
	if tool == "" {
		t.Fatal("skaRunTool needs a tool name")
	}
	if args == "" {
		t.Fatal("skaRunTool needs an explicit argument object")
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

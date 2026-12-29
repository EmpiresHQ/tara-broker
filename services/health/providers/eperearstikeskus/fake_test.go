package eperearstikeskus

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

const (
	fakePortalOrigin = "https://eperearstikeskus.test"
	fakeQRBody       = `{"application":"PATIENT","uiModule":"DESKTOP"}`
	malformedMarker  = "FAKE-PORTAL-SECRET-MARKER"

	fakeALBCookie     = "AWSALB"
	fakeALBCORSCookie = "AWSALBCORS"

	fakeALBLifetime = 7 * 24 * time.Hour
)

const (
	opInit           = "init"
	opRefresh        = "refresh"
	opStatus         = "status"
	opContext        = "context"
	opClassificators = "classificators"
	opGeneral        = "general"
	opFetch          = "fetch"
	opSave           = "save"
	opSavePartial    = "save_partial"
	opCardChallenge  = "card_challenge"
	opCardAuth       = "card_auth"
)

type fakeContextMode int

const (
	fakeContextAuto fakeContextMode = iota
	fakeContextAnonymous
	fakeContextFalse
	fakeContextSelf
	fakeContextRepresentative
	fakeContextTermsMissing
	fakeContextMissingFlag
	fakeContextMalformedJSON
	fakeContextMismatch
	fakeContextBlocked
	fakeContextOtherSelf
	fakeContextTermsNull
)

type fakeQRMode int

const (
	fakeQRNormal fakeQRMode = iota
	fakeQRMalformedInit
	fakeQRMalformedRefresh
	fakeQRMalformedStatus
	fakeQRInit201
	fakeQRStatus201
	fakeQRRefused
	fakeQRTimeout
	fakeQRFailure006
	fakeQRFailure006MissingDetail
	fakeQRFailure006NullDetail
	fakeQRFailure006MixedDetail
	fakeQRSuccessLookingRefusal
)

type fakeCardMode int

const (
	fakeCardNormal fakeCardMode = iota
	fakeCardChallengeMalformed
	fakeCardChallengeMissingNonce
	fakeCardChallengeShortNonce
	fakeCardChallengeLongNonce
	fakeCardAuthERR
	fakeCardAuthREJ
	fakeCardAuth201
	fakeCardAuth500
)

type fakeGeneralOutcome int

const (
	fakeGeneralAccepted fakeGeneralOutcome = iota
	fakeGeneralREJ
	fakeGeneralERR
	fakeGeneralMalformed
)

type fakeRequest struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

type fakeSession struct {
	number        int
	cookie        string
	alb           string
	authenticated bool
	activeQR      bool
	frame         int
	cardNonce     string
	principalID   int64
}

// measuredCookies returns the Set-Cookie shapes measured live on 2026-12-29:
// JSESSIONID and AWSALB without Secure, and AWSALBCORS with Secure and
// SameSite=None. Both balancer cookies expire seven days after the response
// time. All values are synthetic.
func measuredCookies(session, alb string, now time.Time) []string {
	return []string{
		jsessionCookie + "=" + session + "; Path=" + cookiePath + "; HttpOnly",
		fakeALBCookieHeader(alb, now),
		fakeALBCORSCookieHeader(alb, now),
	}
}

func fakeALBCookieHeader(alb string, now time.Time) string {
	return fakeALBCookie + "=" + alb + "; Expires=" + fakeALBExpires(now) + "; Path=/"
}

func fakeALBCORSCookieHeader(alb string, now time.Time) string {
	return fakeALBCORSCookie + "=" + alb + "-cors; Expires=" + fakeALBExpires(now) + "; Path=/; SameSite=None; Secure"
}

func fakeALBExpires(now time.Time) string {
	return now.Add(fakeALBLifetime).UTC().Format(http.TimeFormat)
}

func addSetCookies(header http.Header, values []string) {
	for _, value := range values {
		header.Add("Set-Cookie", value)
	}
}

type fakePortal struct {
	t      testing.TB
	origin string
	host   string

	mu       sync.Mutex
	requests []fakeRequest
	counts   map[string]int
	sessions map[string]*fakeSession // cookie value -> session
	order    []*fakeSession
	last     *fakeSession
	next     int
	now      func() time.Time

	contextMode       fakeContextMode
	contextSequence   []fakeContextMode
	cardMode          fakeCardMode
	cardCertDER       []byte
	contextSeqIndex   int
	qrMode            fakeQRMode
	generalOutcome    fakeGeneralOutcome
	generalSequence   []fakeGeneralOutcome
	generalSeqIndex   int
	refreshHold       chan struct{}
	cardChallengeHold chan struct{}
	secondClass       bool
	duplicateClass    bool
	staleFrames       bool
	termsOverride     *bool

	contextBodies map[fakeContextMode][]byte
	classA        []byte
	classB        []byte
	acceptedEmpty []byte
	rejectedBody  []byte
	frames        []string
}

func newFakePortal(t testing.TB) *fakePortal {
	t.Helper()
	f := &fakePortal{
		t:      t,
		origin: fakePortalOrigin,
		host:   "eperearstikeskus.test",
		counts: map[string]int{
			opInit: 0, opRefresh: 0, opStatus: 0, opContext: 0,
			opClassificators: 0, opGeneral: 0, opFetch: 0, opSave: 0, opSavePartial: 0,
			opCardChallenge: 0, opCardAuth: 0,
		},
		sessions:      make(map[string]*fakeSession),
		contextBodies: make(map[fakeContextMode][]byte),
	}
	f.contextBodies[fakeContextAnonymous] = contextFixture(t, "anonymous")
	f.contextBodies[fakeContextSelf] = contextFixture(t, "self")
	f.contextBodies[fakeContextRepresentative] = contextFixture(t, "representative")
	f.contextBodies[fakeContextTermsMissing] = contextFixture(t, "terms_missing")
	f.contextBodies[fakeContextMissingFlag] = contextFixture(t, "malformed_missing_flag")
	f.contextBodies[fakeContextMalformedJSON] = []byte(`{"` + malformedMarker + `":`)

	falseTop := contextFixtureTop(t, "self")
	falseTop["isAuthorizedUser"] = json.RawMessage("false")
	f.contextBodies[fakeContextFalse] = marshalJSON(t, falseTop)

	mismatchTop := contextFixtureTop(t, "self")
	var principal map[string]json.RawMessage
	if err := json.Unmarshal(mismatchTop["principal"], &principal); err != nil {
		t.Fatal("principal fixture is malformed")
	}
	principal["personalCode"] = json.RawMessage(`"39001010000"`)
	mismatchTop["principal"] = marshalJSON(t, principal)
	f.contextBodies[fakeContextMismatch] = marshalJSON(t, mismatchTop)

	otherTop := contextFixtureTop(t, "self")
	otherTop["personalCode"] = json.RawMessage(`"00000000002"`)
	for _, key := range []string{"principal", "representerPerson"} {
		var person map[string]json.RawMessage
		if err := json.Unmarshal(otherTop[key], &person); err != nil {
			t.Fatalf("%s fixture is malformed", key)
		}
		person["id"] = json.RawMessage("500002")
		person["personalCode"] = json.RawMessage(`"00000000002"`)
		if key == "principal" {
			person["firstName"] = json.RawMessage(`"Other"`)
			person["lastName"] = json.RawMessage(`"Person"`)
		}
		otherTop[key] = marshalJSON(t, person)
	}
	f.contextBodies[fakeContextOtherSelf] = marshalJSON(t, otherTop)

	nullTermsTop := contextFixtureTop(t, "self")
	nullTermsTop["termsOutput"] = json.RawMessage("null")
	f.contextBodies[fakeContextTermsNull] = marshalJSON(t, nullTermsTop)

	var fetch map[string]json.RawMessage
	if err := json.Unmarshal(readTestdata(t, "fetch.json"), &fetch); err != nil {
		t.Fatal("fetch.json is not JSON")
	}
	f.classA = fixtureNestedBody(t, fetch, "classificators_session_a")
	f.classB = fixtureNestedBody(t, fetch, "classificators_session_b")
	f.acceptedEmpty = fixtureNestedBody(t, fetch, "accepted_empty")
	f.rejectedBody = fixtureNestedBody(t, fetch, "rejected_unscoped")
	for i := 0; i < 64; i++ {
		f.frames = append(f.frames, fakeFrameDataURI(t, i))
	}
	return f
}

func fixtureNestedBody(t testing.TB, all map[string]json.RawMessage, name string) []byte {
	t.Helper()
	raw, ok := all[name]
	if !ok {
		t.Fatalf("fetch.json has no %s fixture", name)
	}
	var entry struct {
		HTTPStatus int             `json:"http_status"`
		Body       json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(raw, &entry); err != nil || entry.HTTPStatus == 0 || len(entry.Body) == 0 {
		t.Fatalf("fetch.json %s fixture is malformed", name)
	}
	return append([]byte(nil), entry.Body...)
}

func fetchRequestFixture(t testing.TB, name string) []byte {
	t.Helper()
	var all map[string]json.RawMessage
	if err := json.Unmarshal(readTestdata(t, "fetch.json"), &all); err != nil {
		t.Fatal("fetch.json is not JSON")
	}
	raw, ok := all[name]
	if !ok {
		t.Fatalf("fetch.json has no %s fixture", name)
	}
	return append([]byte(nil), raw...)
}

func fakeFrameDataURI(t testing.TB, index int) string {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 1, 1))
	img.SetGray(0, 0, color.Gray{Y: uint8(index)})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal("building a synthetic QR frame failed")
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func (f *fakePortal) Origin() string               { return f.origin }
func (f *fakePortal) Transport() http.RoundTripper { return fakeTransport{f: f} }

func (f *fakePortal) SetNow(now func() time.Time) {
	f.mu.Lock()
	f.now = now
	f.mu.Unlock()
}

func (f *fakePortal) responseTimeLocked() time.Time {
	if f.now != nil {
		return f.now()
	}
	return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
}

type fakeTransport struct{ f *fakePortal }

func (tr fakeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f := tr.f
	if f == nil || r == nil || r.URL == nil {
		return nil, errors.New("fake eperearstikeskus: request without a URL")
	}
	if r.URL.Scheme != "https" || r.URL.Hostname() != f.host || r.URL.Port() != "" ||
		r.URL.RawQuery != "" || r.URL.Fragment != "" {
		return nil, errors.New("fake eperearstikeskus: unexpected origin, query or fragment")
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
	header := r.Header.Clone()
	if header == nil {
		header = make(http.Header)
	}
	f.mu.Lock()
	f.requests = append(f.requests, fakeRequest{
		Method: r.Method,
		Path:   r.URL.Path,
		Header: header,
		Body:   append([]byte(nil), body...),
	})
	var hold chan struct{}
	if r.URL.Path == qrRefreshPath && f.refreshHold != nil {
		hold = f.refreshHold
		f.refreshHold = nil
	}
	if r.URL.Path == cardChallengePath && f.cardChallengeHold != nil {
		hold = f.cardChallengeHold
		f.cardChallengeHold = nil
	}
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	f.mu.Lock()
	resp := f.handleLocked(r, body)
	f.mu.Unlock()
	return resp, nil
}

// balancedFake models two portal backends behind the load balancer: a
// session lives on one backend, and reads answer "not authorised" when the
// AWSALB cookie is missing or names the other backend. A response can rotate
// the AWSALB value of its backend.
type balancedFake struct {
	origin string
	host   string
	a, b   *fakePortal

	mu                sync.Mutex
	requests          []fakeRequest
	owner             map[string]string // JSESSIONID value -> backend
	albA              string
	albA2             string
	albB              string
	currentA          string
	rotateNextContext bool
	rotated           bool
}

func newBalancedFake(t testing.TB) *balancedFake {
	t.Helper()
	a := newFakePortal(t)
	b := newFakePortal(t)
	return &balancedFake{
		origin:   a.Origin(),
		host:     a.host,
		a:        a,
		b:        b,
		owner:    make(map[string]string),
		albA:     "synthetic-alb-a",
		albA2:    "synthetic-alb-a2",
		albB:     "synthetic-alb-b",
		currentA: "synthetic-alb-a",
	}
}

func (p *balancedFake) Origin() string               { return p.origin }
func (p *balancedFake) Transport() http.RoundTripper { return balancedTransport{p} }
func (p *balancedFake) SetNow(now func() time.Time)  { p.a.SetNow(now); p.b.SetNow(now) }
func (p *balancedFake) Approve()                     { p.a.Approve(); p.b.Approve() }
func (p *balancedFake) Count(kind string) int        { return p.a.Count(kind) + p.b.Count(kind) }

func (p *balancedFake) Requests() []fakeRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]fakeRequest, len(p.requests))
	for i, rec := range p.requests {
		out[i] = fakeRequest{
			Method: rec.Method,
			Path:   rec.Path,
			Header: rec.Header.Clone(),
			Body:   append([]byte(nil), rec.Body...),
		}
	}
	return out
}

func (p *balancedFake) RotateALBOnNextContext() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rotateNextContext = true
}

func (p *balancedFake) CurrentALB() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.currentA
}

func (p *balancedFake) InitialALB() string      { return p.albA }
func (p *balancedFake) OtherBackendALB() string { return p.albB }

type balancedTransport struct{ p *balancedFake }

func (tr balancedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	p := tr.p
	if p == nil || r == nil || r.URL == nil {
		return nil, errors.New("fake eperearstikeskus: request without a URL")
	}
	if r.URL.Scheme != "https" || r.URL.Hostname() != p.host || r.URL.Port() != "" ||
		r.URL.RawQuery != "" || r.URL.Fragment != "" {
		return nil, errors.New("fake eperearstikeskus: unexpected origin, query or fragment")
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
	header := r.Header.Clone()
	if header == nil {
		header = make(http.Header)
	}
	p.mu.Lock()
	p.requests = append(p.requests, fakeRequest{
		Method: r.Method,
		Path:   r.URL.Path,
		Header: header,
		Body:   append([]byte(nil), body...),
	})
	p.mu.Unlock()

	if r.URL.Path == qrInitPath || r.URL.Path == cardChallengePath {
		p.a.mu.Lock()
		resp := p.a.handleLocked(r, body)
		now := p.a.responseTimeLocked()
		session := ""
		if p.a.last != nil {
			session = p.a.last.cookie
		}
		p.a.mu.Unlock()
		if session != "" {
			p.mu.Lock()
			p.owner[session] = "a"
			alb := p.albA
			if p.rotated {
				alb = p.albA2
			}
			p.mu.Unlock()
			stripAWSALBHeaders(resp)
			resp.Header.Add("Set-Cookie", fakeALBCookieHeader(alb, now))
			resp.Header.Add("Set-Cookie", fakeALBCORSCookieHeader(alb, now))
		}
		return resp, nil
	}

	sessionCookie, sessionErr := r.Cookie(jsessionCookie)
	albCookie, albErr := r.Cookie(fakeALBCookie)
	if sessionErr != nil || albErr != nil {
		return fakeTextResponse(http.StatusForbidden, "not authorised"), nil
	}
	p.mu.Lock()
	owner := p.owner[sessionCookie.Value]
	expected := ""
	switch owner {
	case "a":
		expected = p.currentA
	case "b":
		expected = p.albB
	}
	rotate := owner == "a" && p.rotateNextContext && r.URL.Path == contextPath && !p.rotated
	if expected == "" || albCookie.Value != expected {
		p.mu.Unlock()
		return fakeTextResponse(http.StatusForbidden, "not authorised"), nil
	}
	backend := p.a
	if owner == "b" {
		backend = p.b
	}
	p.mu.Unlock()

	backend.mu.Lock()
	resp := backend.handleLocked(r, body)
	now := backend.responseTimeLocked()
	backend.mu.Unlock()
	if rotate && resp != nil && resp.StatusCode == http.StatusOK {
		p.mu.Lock()
		p.currentA = p.albA2
		p.rotated = true
		p.rotateNextContext = false
		alb := p.currentA
		p.mu.Unlock()
		resp.Header.Add("Set-Cookie", fakeALBCookieHeader(alb, now))
		resp.Header.Add("Set-Cookie", fakeALBCORSCookieHeader(alb, now))
	}
	return resp, nil
}

func stripAWSALBHeaders(resp *http.Response) {
	if resp == nil {
		return
	}
	values := resp.Header.Values("Set-Cookie")
	resp.Header.Del("Set-Cookie")
	for _, value := range values {
		if strings.HasPrefix(value, fakeALBCookie+"=") || strings.HasPrefix(value, fakeALBCORSCookie+"=") {
			continue
		}
		resp.Header.Add("Set-Cookie", value)
	}
}

func balancedDo(t *testing.T, p *balancedFake, method, path, cookie string, body []byte) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, p.Origin()+path, reader)
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	req.Header.Set("Accept", acceptJSON)
	req.Header.Set("Content-Type", contentTypeJSON)
	req.Header.Set("Origin", p.Origin())
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := p.Transport().RoundTrip(req)
	if err != nil {
		t.Fatalf("%s %s failed before a response: %v", method, path, err)
	}
	return resp
}

func responseCookieValue(t *testing.T, resp *http.Response, name string) string {
	t.Helper()
	for _, ck := range resp.Cookies() {
		if ck.Name == name {
			return ck.Value
		}
	}
	t.Fatalf("response has no %s cookie", name)
	return ""
}

func readResponseBody(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal("reading fake response failed")
	}
	return raw
}

func (f *fakePortal) handleLocked(r *http.Request, body []byte) *http.Response {
	switch r.URL.Path {
	case qrInitPath:
		if r.Method != http.MethodPost {
			return fakeTextResponse(http.StatusMethodNotAllowed, "method not allowed")
		}
		return f.handleInitLocked(r, body)
	case qrRefreshPath:
		if r.Method != http.MethodPost {
			return fakeTextResponse(http.StatusMethodNotAllowed, "method not allowed")
		}
		return f.handleRefreshLocked(r, body)
	case qrStatusPath:
		if r.Method != http.MethodPost {
			return fakeTextResponse(http.StatusMethodNotAllowed, "method not allowed")
		}
		return f.handleStatusLocked(r, body)
	case cardChallengePath:
		if r.Method != http.MethodGet {
			return fakeTextResponse(http.StatusMethodNotAllowed, "method not allowed")
		}
		return f.handleCardChallengeLocked(r, body)
	case cardAuthPath:
		if r.Method != http.MethodPost {
			return fakeTextResponse(http.StatusMethodNotAllowed, "method not allowed")
		}
		return f.handleCardAuthLocked(r, body)
	case contextPath:
		if r.Method != http.MethodGet {
			return fakeTextResponse(http.StatusMethodNotAllowed, "method not allowed")
		}
		return f.handleContextLocked(r)
	case classificatorsPath:
		if r.Method != http.MethodPost {
			return fakeTextResponse(http.StatusMethodNotAllowed, "method not allowed")
		}
		return f.handleClassificatorsLocked(r, body)
	case generalRequestPath:
		if r.Method != http.MethodPost {
			return fakeTextResponse(http.StatusMethodNotAllowed, "method not allowed")
		}
		return f.handleGeneralLocked(r, body)
	default:
		return fakeTextResponse(http.StatusNotFound, "not found")
	}
}

func (f *fakePortal) headersOK(r *http.Request) bool {
	return r.Header.Get("Accept") == acceptJSON &&
		r.Header.Get("Content-Type") == contentTypeJSON &&
		r.Header.Get("Origin") == f.origin
}

func (f *fakePortal) handleInitLocked(r *http.Request, body []byte) *http.Response {
	if !f.headersOK(r) {
		return fakeJSONResponse(http.StatusBadRequest, map[string]any{"error": "headers"})
	}
	if !fakeInitBodyValid(body) {
		return fakeJSONResponse(http.StatusBadRequest, map[string]any{"error": "body"})
	}
	f.counts[opInit]++
	f.next++
	s := &fakeSession{
		number:      f.next,
		cookie:      fmt.Sprintf("synthetic-session-%d", f.next),
		alb:         fmt.Sprintf("synthetic-alb-%d", f.next),
		activeQR:    true,
		principalID: testOwnerPersonID,
	}
	f.sessions[s.cookie] = s
	f.order = append(f.order, s)
	f.last = s
	header := http.Header{}
	addSetCookies(header, measuredCookies(s.cookie, s.alb, f.responseTimeLocked()))
	if f.qrMode == fakeQRMalformedInit {
		return fakeJSONResponseWithHeader(http.StatusOK, header, []byte(`{"`+malformedMarker+`":`))
	}
	status := http.StatusOK
	if f.qrMode == fakeQRInit201 {
		status = http.StatusCreated
	}
	bodyOut := f.qrPendingBodyLocked(s, true, true)
	return fakeJSONResponseWithHeader(status, header, bodyOut)
}

func (f *fakePortal) handleRefreshLocked(r *http.Request, body []byte) *http.Response {
	if !f.headersOK(r) {
		return fakeJSONResponse(http.StatusBadRequest, map[string]any{"error": "headers"})
	}
	s := f.sessionFromRequestLocked(r)
	if s == nil || !s.activeQR {
		return fakeTextResponse(http.StatusForbidden, "forbidden")
	}
	if !fakeInitBodyValid(body) {
		return fakeJSONResponse(http.StatusBadRequest, map[string]any{"error": "body"})
	}
	f.counts[opRefresh]++
	if f.qrMode == fakeQRMalformedRefresh {
		return fakeJSONResponse(http.StatusOK, []byte(`{"`+malformedMarker+`":`))
	}
	if !f.staleFrames {
		s.frame++
	}
	return fakeJSONResponse(http.StatusOK, f.qrPendingBodyLocked(s, true, true))
}

func (f *fakePortal) handleStatusLocked(r *http.Request, body []byte) *http.Response {
	if !f.headersOK(r) {
		return fakeJSONResponse(http.StatusBadRequest, map[string]any{"error": "headers"})
	}
	s := f.sessionFromRequestLocked(r)
	if s == nil || !s.activeQR {
		return fakeTextResponse(http.StatusForbidden, "forbidden")
	}
	if !fakeInitBodyValid(body) {
		return fakeJSONResponse(http.StatusBadRequest, map[string]any{"error": "body"})
	}
	f.counts[opStatus]++
	switch f.qrMode {
	case fakeQRMalformedStatus:
		return fakeJSONResponse(http.StatusOK, []byte(`{"`+malformedMarker+`":`))
	case fakeQRInit201:
		return fakeJSONResponse(http.StatusOK, f.qrAuthenticatedBodyLocked(s))
	case fakeQRStatus201:
		return fakeJSONResponse(http.StatusCreated, f.qrAuthenticatedBodyLocked(s))
	case fakeQRRefused:
		return fakeJSONResponse(http.StatusOK, fakeFailureBody("USER_REFUSED", "REJ", "REJ", nil))
	case fakeQRTimeout:
		return fakeJSONResponse(http.StatusOK, fakeFailureBody("SESSION_TIMEOUT", "ERR", "ERR", nil))
	case fakeQRFailure006:
		return fakeJSONResponse(http.StatusOK, fakeFailureBody("SMART_006", "ERR", "ERR", nil))
	case fakeQRFailure006MissingDetail:
		return fakeJSONResponse(http.StatusOK, fakeFailureDetailsBody("ERR", []any{
			fakeFailureDetail("SMART_006", "ERR"),
			map[string]any{"message": "Synthetic second failure text.", "personalCode": nil, "responseCode": "REJ"},
		}, nil))
	case fakeQRFailure006NullDetail:
		return fakeJSONResponse(http.StatusOK, fakeFailureDetailsBody("ERR", []any{
			fakeFailureDetail("SMART_006", "ERR"),
			map[string]any{"message": "Synthetic second failure text.", "messageCode": nil, "personalCode": nil, "responseCode": "REJ"},
		}, nil))
	case fakeQRFailure006MixedDetail:
		return fakeJSONResponse(http.StatusOK, fakeFailureDetailsBody("ERR", []any{
			fakeFailureDetail("SMART_006", "ERR"),
			fakeFailureDetail("USER_REFUSED", "REJ"),
		}, nil))
	case fakeQRSuccessLookingRefusal:
		return fakeJSONResponse(http.StatusOK, fakeFailureBody("USER_REFUSED", "REJ", "REJ", map[string]any{
			"status":    "USER_AUTHENTICATED",
			"sessionId": fmt.Sprintf("synthetic-qr-session-%d", s.number),
		}))
	}
	if s.authenticated {
		s.activeQR = false
		return fakeJSONResponse(http.StatusOK, f.qrAuthenticatedBodyLocked(s))
	}
	return fakeJSONResponse(http.StatusOK, map[string]any{
		"acknowledgment":          fakeACK("ACC"),
		"smartIdAuthenticateData": map[string]any{"status": "OUTSTANDING_TRANSACTION", "sessionId": fmt.Sprintf("synthetic-qr-session-%d", s.number)},
	})
}

func (f *fakePortal) qrPendingBodyLocked(s *fakeSession, includeIntervals, includeFrame bool) []byte {
	data := map[string]any{
		"status":    "OUTSTANDING_TRANSACTION",
		"sessionId": fmt.Sprintf("synthetic-qr-session-%d", s.number),
	}
	if includeFrame {
		data["qrCodeDataUri"] = f.frames[s.frame%len(f.frames)]
	}
	if includeIntervals {
		data["qrRefreshIntervalMs"] = expectedRefreshMS
		data["statusPollIntervalMs"] = expectedPollMS
	}
	return marshalJSON(f.t, map[string]any{
		"acknowledgment":          fakeACK("ACC"),
		"smartIdAuthenticateData": data,
	})
}

func (f *fakePortal) qrAuthenticatedBodyLocked(s *fakeSession) []byte {
	return marshalJSON(f.t, map[string]any{
		"acknowledgment": fakeACK("ACC"),
		"smartIdAuthenticateData": map[string]any{
			"status":    "USER_AUTHENTICATED",
			"sessionId": fmt.Sprintf("synthetic-qr-session-%d", s.number),
		},
	})
}

func fakeACK(code string) map[string]any {
	return map[string]any{"responseCode": code, "acknowledgmentDetailList": nil}
}

func fakeFailureDetail(messageCode, responseCode string) map[string]any {
	return map[string]any{
		"message":      "Synthetic failure text.",
		"messageCode":  messageCode,
		"personalCode": nil,
		"responseCode": responseCode,
	}
}

func fakeFailureDetailsBody(responseCode string, details []any, data any) []byte {
	return []byte(marshalJSONNoTest(map[string]any{
		"acknowledgment": map[string]any{
			"responseCode":             responseCode,
			"acknowledgmentDetailList": details,
		},
		"smartIdAuthenticateData": data,
	}))
}

func fakeFailureBody(messageCode, detailResponse, responseCode string, data any) []byte {
	return fakeFailureDetailsBody(responseCode, []any{fakeFailureDetail(messageCode, detailResponse)}, data)
}

func marshalJSONNoTest(v any) []byte {
	raw, _ := json.Marshal(v)
	return raw
}

func (f *fakePortal) handleCardChallengeLocked(r *http.Request, body []byte) *http.Response {
	f.counts[opCardChallenge]++
	if !f.headersOK(r) || len(body) != 0 {
		return fakeJSONResponse(http.StatusBadRequest, map[string]any{"error": "request"})
	}
	switch f.cardMode {
	case fakeCardChallengeMalformed:
		return fakeJSONResponse(http.StatusOK, []byte(`{"`+malformedMarker+`":`))
	case fakeCardChallengeMissingNonce:
		return fakeJSONResponse(http.StatusOK, map[string]any{"other": "synthetic"})
	case fakeCardChallengeShortNonce:
		return fakeJSONResponse(http.StatusOK, map[string]any{"nonce": "short-nonce"})
	case fakeCardChallengeLongNonce:
		return fakeJSONResponse(http.StatusOK, map[string]any{"nonce": strings.Repeat("N", 129)})
	}
	f.next++
	nonce := fmt.Sprintf("SYNTH-CARD-%03d-%s", f.next, strings.Repeat("N", 30))
	s := &fakeSession{
		number:      f.next,
		cookie:      fmt.Sprintf("synthetic-session-%d", f.next),
		alb:         fmt.Sprintf("synthetic-alb-%d", f.next),
		cardNonce:   nonce,
		principalID: testOwnerPersonID,
	}
	f.sessions[s.cookie] = s
	f.order = append(f.order, s)
	f.last = s
	header := http.Header{}
	addSetCookies(header, measuredCookies(s.cookie, s.alb, f.responseTimeLocked()))
	return fakeJSONResponseWithHeader(http.StatusOK, header, marshalJSONNoTest(map[string]any{"nonce": nonce}))
}

func (f *fakePortal) handleCardAuthLocked(r *http.Request, body []byte) *http.Response {
	f.counts[opCardAuth]++
	if !f.headersOK(r) {
		return fakeJSONResponse(http.StatusBadRequest, map[string]any{"error": "headers"})
	}
	s := f.sessionFromRequestLocked(r)
	if s == nil || s.cardNonce == "" {
		return fakeTextResponse(http.StatusForbidden, "forbidden")
	}
	nonce := s.cardNonce
	s.cardNonce = ""
	if !fakeCardAuthBodyValid(body, f.origin, nonce, f.cardCertDER) {
		return fakeCardRefusalResponse(http.StatusForbidden, "REJ")
	}
	switch f.cardMode {
	case fakeCardAuthERR:
		return fakeJSONResponse(http.StatusOK, fakeFailureBody("CARD_ERR", "ERR", "ERR", nil))
	case fakeCardAuthREJ:
		return fakeJSONResponse(http.StatusOK, fakeFailureBody("CARD_REJ", "REJ", "REJ", nil))
	case fakeCardAuth201:
		s.authenticated = true
		return fakeJSONResponse(http.StatusCreated, map[string]any{"acknowledgment": fakeACK("ACC")})
	case fakeCardAuth500:
		return fakeJSONResponse(http.StatusInternalServerError, map[string]any{"acknowledgment": fakeACK("ACC")})
	}
	s.authenticated = true
	return fakeJSONResponse(http.StatusOK, map[string]any{"acknowledgment": fakeACK("ACC")})
}

func fakeCardRefusalResponse(status int, code string) *http.Response {
	return fakeJSONResponse(status, map[string]any{
		"acknowledgment": map[string]any{
			"responseCode":             code,
			"acknowledgmentDetailList": []any{fakeFailureDetail("CARD_REFUSED", code)},
		},
	})
}

func fakeCardAuthBodyValid(body []byte, origin, nonce string, certDER []byte) bool {
	var outer map[string]json.RawMessage
	if err := json.Unmarshal(body, &outer); err != nil || outer == nil {
		return false
	}
	if !exactJSONKeys(outer, "application", "uiModule", "authToken") {
		return false
	}
	app, ok := decodeJSONString(outer["application"])
	if !ok || app != "PATIENT" {
		return false
	}
	ui, ok := decodeJSONString(outer["uiModule"])
	if !ok || ui != "DESKTOP" {
		return false
	}
	tokenText, ok := decodeJSONString(outer["authToken"])
	if !ok {
		return false
	}
	var tokDoc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(tokenText), &tokDoc); err != nil || tokDoc == nil {
		return false
	}
	if !exactJSONKeys(tokDoc, "unverifiedCertificate", "algorithm", "signature", "format", "appVersion") {
		return false
	}
	certText, ok := decodeJSONString(tokDoc["unverifiedCertificate"])
	if !ok {
		return false
	}
	algorithm, ok := decodeJSONString(tokDoc["algorithm"])
	if !ok || algorithm != "ES384" {
		return false
	}
	sigText, ok := decodeJSONString(tokDoc["signature"])
	if !ok {
		return false
	}
	format, ok := decodeJSONString(tokDoc["format"])
	if !ok || format != "web-eid:1.0" {
		return false
	}
	appVersion, ok := decodeJSONString(tokDoc["appVersion"])
	if !ok || appVersion == "" {
		return false
	}
	cert, err := base64.StdEncoding.Strict().DecodeString(certText)
	if err != nil || len(cert) == 0 || len(certDER) == 0 || !bytes.Equal(cert, certDER) {
		return false
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(sigText)
	if err != nil || len(sig) != 96 {
		return false
	}
	parsed, err := x509.ParseCertificate(cert)
	if err != nil {
		return false
	}
	pub, ok := parsed.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		return false
	}
	o := sha512.Sum384([]byte(origin))
	n := sha512.Sum384([]byte(nonce))
	joined := make([]byte, 0, 96)
	joined = append(joined, o[:]...)
	joined = append(joined, n[:]...)
	digest := sha512.Sum384(joined)
	r := new(big.Int).SetBytes(sig[:48])
	s := new(big.Int).SetBytes(sig[48:])
	return ecdsa.Verify(pub, digest[:], r, s)
}

func (f *fakePortal) SetCardMode(mode fakeCardMode) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cardMode = mode
}

func (f *fakePortal) SetCardCert(certDER []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cardCertDER = append([]byte(nil), certDER...)
}

func (f *fakePortal) HoldNextCardChallenge() func() {
	f.mu.Lock()
	hold := make(chan struct{})
	f.cardChallengeHold = hold
	f.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(hold) }) }
}

func (f *fakePortal) handleContextLocked(r *http.Request) *http.Response {
	if !f.headersOK(r) {
		return fakeJSONResponse(http.StatusBadRequest, map[string]any{"error": "headers"})
	}
	f.counts[opContext]++
	mode := f.contextMode
	if len(f.contextSequence) > 0 {
		idx := f.contextSeqIndex
		if idx >= len(f.contextSequence) {
			idx = len(f.contextSequence) - 1
		}
		mode = f.contextSequence[idx]
		if f.contextSeqIndex < len(f.contextSequence) {
			f.contextSeqIndex++
		}
	}
	if mode == fakeContextAuto {
		if s := f.sessionFromRequestLocked(r); s != nil && s.authenticated {
			mode = fakeContextSelf
		} else {
			mode = fakeContextAnonymous
		}
	}
	if mode == fakeContextBlocked {
		return fakeBlockResponse()
	}
	body, ok := f.contextBodies[mode]
	if !ok {
		body = f.contextBodies[fakeContextAnonymous]
	}
	if f.termsOverride != nil && (mode == fakeContextSelf || mode == fakeContextAuto) {
		var top map[string]json.RawMessage
		if err := json.Unmarshal(body, &top); err == nil {
			var terms map[string]json.RawMessage
			if raw, ok := top["termsOutput"]; ok && json.Unmarshal(raw, &terms) == nil {
				terms["termsAccepted"] = json.RawMessage(fmt.Sprintf("%t", *f.termsOverride))
				top["termsOutput"] = marshalJSON(f.t, terms)
				body = marshalJSONNoTest(top)
			}
		}
	}
	if session := f.sessionFromRequestLocked(r); session != nil {
		if principalID, ok := contextPrincipalID(body); ok {
			session.principalID = principalID
		}
	}
	return fakeJSONResponse(http.StatusOK, body)
}

func contextPrincipalID(body []byte) (int64, bool) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil || top == nil {
		return 0, false
	}
	principalRaw, ok := top["principal"]
	if !ok || !isJSONObject(principalRaw) {
		return 0, false
	}
	var principal map[string]json.RawMessage
	if err := json.Unmarshal(principalRaw, &principal); err != nil || principal == nil {
		return 0, false
	}
	idRaw, ok := principal["id"]
	if !ok {
		return 0, false
	}
	id, ok := decodeJSONInteger(idRaw)
	return id, ok && id > 0
}

func (f *fakePortal) handleClassificatorsLocked(r *http.Request, body []byte) *http.Response {
	f.counts[opClassificators]++
	if !f.headersOK(r) {
		return fakeJSONResponse(http.StatusBadRequest, map[string]any{"error": "headers"})
	}
	s := f.sessionFromRequestLocked(r)
	if s == nil || !s.authenticated {
		return fakeTextResponse(http.StatusForbidden, "forbidden")
	}
	var requested []string
	if err := json.Unmarshal(body, &requested); err != nil ||
		len(requested) != 3 ||
		requested[0] != "MESSAGE_TYPE" ||
		requested[1] != "MESSAGE_DIRECTION" ||
		requested[2] != "MESSAGE_STATUS" {
		return fakeJSONResponse(http.StatusBadRequest, map[string]any{"error": "body"})
	}
	raw := f.classA
	if f.secondClass {
		raw = f.classB
	}
	if f.duplicateClass {
		var groups []map[string]any
		if err := json.Unmarshal(raw, &groups); err == nil && len(groups) > 0 {
			if codes, ok := groups[0]["classificatorCodes"].([]any); ok && len(codes) > 0 {
				groups[0]["classificatorCodes"] = append(codes, codes[0])
				raw = marshalJSONNoTest(groups)
			}
		}
	}
	return fakeJSONResponse(http.StatusOK, raw)
}

func (f *fakePortal) handleGeneralLocked(r *http.Request, body []byte) *http.Response {
	f.counts[opGeneral]++
	if !f.headersOK(r) {
		return fakeJSONResponse(http.StatusBadRequest, map[string]any{"error": "headers"})
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil || doc == nil {
		return fakeJSONResponse(http.StatusBadRequest, map[string]any{"error": "body"})
	}
	modeRaw, ok := doc["mode"]
	if !ok {
		return fakeJSONResponse(http.StatusBadRequest, map[string]any{"error": "body"})
	}
	mode, ok := decodeJSONString(modeRaw)
	if !ok || mode == "" {
		return fakeJSONResponse(http.StatusBadRequest, map[string]any{"error": "body"})
	}
	switch mode {
	case "FETCH":
		f.counts[opFetch]++
	case "SAVE":
		f.counts[opSave]++
	case "SAVE_PARTIAL":
		f.counts[opSavePartial]++
	default:
		return fakeJSONResponse(http.StatusBadRequest, map[string]any{"error": "mode"})
	}
	s := f.sessionFromRequestLocked(r)
	if s == nil || !s.authenticated {
		return fakeTextResponse(http.StatusForbidden, "forbidden")
	}
	valid := false
	switch mode {
	case "FETCH":
		valid = f.validateFetchRequest(doc, s.principalID)
	default:
		valid = f.validateSaveRequest(doc, mode)
	}
	if !valid {
		if mode == "FETCH" {
			return fakeJSONResponse(http.StatusOK, f.rejectedBody)
		}
		return fakeJSONResponse(http.StatusBadRequest, map[string]any{"error": "request"})
	}
	outcome := f.nextGeneralOutcomeLocked()
	switch outcome {
	case fakeGeneralREJ:
		return fakeJSONResponse(http.StatusOK, f.rejectedBody)
	case fakeGeneralERR:
		return fakeJSONResponse(http.StatusOK, []byte(`{"acknowledgment":{"acknowledgmentDetailList":[{"message":"Synthetic error text.","messageCode":"TEST_ERR_CODE","personalCode":null,"responseCode":"ERR"}],"responseCode":"ERR"},"items":[],"mode":"FETCH","pagination":{"count":null,"limit":10,"offset":0,"totalCount":null,"useCount":false}}`))
	case fakeGeneralMalformed:
		return fakeJSONResponse(http.StatusOK, []byte(`{"`+malformedMarker+`":`))
	default:
		return fakeJSONResponse(http.StatusOK, f.acceptedGeneralBodyLocked(mode))
	}
}

func (f *fakePortal) nextGeneralOutcomeLocked() fakeGeneralOutcome {
	if f.generalSeqIndex < len(f.generalSequence) {
		outcome := f.generalSequence[f.generalSeqIndex]
		f.generalSeqIndex++
		return outcome
	}
	return f.generalOutcome
}

func (f *fakePortal) acceptedGeneralBodyLocked(mode string) []byte {
	switch mode {
	case "FETCH":
		return f.acceptedEmpty
	case "SAVE":
		return []byte(`{"acknowledgment":{"acknowledgmentDetailList":null,"responseCode":"ACC"},"items":[{"id":880001}]}`)
	default:
		return []byte(`{"acknowledgment":{"acknowledgmentDetailList":null,"responseCode":"ACC"},"items":[]}`)
	}
}

func exactJSONKeys(doc map[string]json.RawMessage, keys ...string) bool {
	if len(doc) != len(keys) {
		return false
	}
	for _, key := range keys {
		if _, ok := doc[key]; !ok {
			return false
		}
	}
	return true
}

func jsonStringArray(raw json.RawMessage) ([]string, bool) {
	if !isJSONArray(raw) {
		return nil, false
	}
	var values []string
	if err := json.Unmarshal(raw, &values); err != nil || values == nil {
		return nil, false
	}
	return values, true
}

func fetchField(raw json.RawMessage) (string, string, bool) {
	if !isJSONObject(raw) {
		return "", "", false
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return "", "", false
	}
	if !exactJSONKeys(doc, "type", "name", "value", "partial") {
		return "", "", false
	}
	kind, ok := decodeJSONString(doc["type"])
	if !ok || kind != "field" {
		return "", "", false
	}
	name, ok := decodeJSONString(doc["name"])
	if !ok || name == "" {
		return "", "", false
	}
	values, ok := jsonStringArray(doc["value"])
	if !ok || len(values) != 1 || values[0] == "" {
		return "", "", false
	}
	if !isJSONNull(doc["partial"]) {
		return "", "", false
	}
	return name, values[0], true
}

func fetchSortValid(raw json.RawMessage) bool {
	if !isJSONObject(raw) {
		return false
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return false
	}
	if !exactJSONKeys(doc, "type", "name", "order") {
		return false
	}
	kind, ok := decodeJSONString(doc["type"])
	if !ok || kind != "sort" {
		return false
	}
	name, ok := decodeJSONString(doc["name"])
	if !ok || name != "Message.insertTime" {
		return false
	}
	order, ok := decodeJSONString(doc["order"])
	return ok && order == "desc"
}

type fakeFetchIDs struct {
	inboundDirection  string
	outboundDirection string
	inProgressStatus  string
}

func (f *fakePortal) fetchIDs() fakeFetchIDs {
	if f.secondClass {
		return fakeFetchIDs{inboundDirection: "311", outboundDirection: "310", inProgressStatus: "317"}
	}
	return fakeFetchIDs{inboundDirection: "111", outboundDirection: "110", inProgressStatus: "117"}
}

// fetchAndValid accepts only the exact and-group of each canonical read:
// one recipient field for inbound, one sender field for outbound, or the two
// inbox constraints beside the recipient field. Both person fields together
// and every partial inbox combination are refused.
func fetchAndValid(raw json.RawMessage, direction, personID string, ids fakeFetchIDs) bool {
	if !isJSONObject(raw) {
		return false
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return false
	}
	if !exactJSONKeys(doc, "type", "element") {
		return false
	}
	kind, ok := decodeJSONString(doc["type"])
	if !ok || kind != "and" || !isJSONArray(doc["element"]) {
		return false
	}
	var elements []json.RawMessage
	if err := json.Unmarshal(doc["element"], &elements); err != nil || len(elements) == 0 {
		return false
	}
	if personID == "" {
		return false
	}
	switch len(elements) {
	case 1:
		name, value, ok := fetchField(elements[0])
		if !ok || value != personID {
			return false
		}
		switch name {
		case "Message.sentToPersonId":
			return direction == ids.inboundDirection
		case "Message.sentByPersonId":
			return direction == ids.outboundDirection
		default:
			return false
		}
	case 3:
		name1, value1, ok1 := fetchField(elements[0])
		name2, value2, ok2 := fetchField(elements[1])
		name3, value3, ok3 := fetchField(elements[2])
		return ok1 && ok2 && ok3 &&
			direction == ids.inboundDirection &&
			name1 == "Message.sentToPersonId" && value1 == personID &&
			name2 == "Message.threadTop" && value2 == "true" &&
			name3 == "Message.statusCodeId" && value3 == ids.inProgressStatus
	default:
		return false
	}
}

func (f *fakePortal) validateFetchRequest(doc map[string]json.RawMessage, principalID int64) bool {
	if !exactJSONKeys(doc, "mode", "application", "filter", "pagination") {
		return false
	}
	application, ok := decodeJSONString(doc["application"])
	if !ok || application != "PATIENT" {
		return false
	}
	if !isJSONObject(doc["filter"]) {
		return false
	}
	var filter map[string]json.RawMessage
	if err := json.Unmarshal(doc["filter"], &filter); err != nil || filter == nil {
		return false
	}
	if !exactJSONKeys(filter, "type", "element", "includeRelation") {
		return false
	}
	kind, ok := decodeJSONString(filter["type"])
	if !ok || kind != "filter" || !isJSONArray(filter["element"]) {
		return false
	}
	relations, ok := jsonStringArray(filter["includeRelation"])
	wantRelations := []string{"masterMessage", "attachmentList", "sentByPerson", "sentToPerson", "typeCode", "insertedBy"}
	if !ok || len(relations) != len(wantRelations) {
		return false
	}
	for i := range wantRelations {
		if relations[i] != wantRelations[i] {
			return false
		}
	}
	var elements []json.RawMessage
	if err := json.Unmarshal(filter["element"], &elements); err != nil {
		return false
	}
	ids := f.fetchIDs()
	personID := ""
	if principalID > 0 {
		personID = fmt.Sprintf("%d", principalID)
	}
	switch len(elements) {
	case 2:
		name, value, ok := fetchField(elements[0])
		if !ok || name != "Message.id" || !positiveDecimal(value) || !fetchSortValid(elements[1]) {
			return false
		}
	case 3:
		name, value, ok := fetchField(elements[0])
		if !ok || name != "Message.directionCodeId" || !positiveDecimal(value) ||
			!fetchAndValid(elements[1], value, personID, ids) || !fetchSortValid(elements[2]) {
			return false
		}
	default:
		return false
	}
	if !isJSONObject(doc["pagination"]) {
		return false
	}
	var pagination map[string]json.RawMessage
	if err := json.Unmarshal(doc["pagination"], &pagination); err != nil || pagination == nil {
		return false
	}
	if !exactJSONKeys(pagination, "limit", "offset") {
		return false
	}
	limit, ok := decodeJSONInteger(pagination["limit"])
	if !ok || limit <= 0 || limit > 1000 {
		return false
	}
	offset, ok := decodeJSONInteger(pagination["offset"])
	return ok && offset >= 0
}

func (f *fakePortal) questionTypeID() int64 {
	if f.secondClass {
		return 301
	}
	return 101
}

func (f *fakePortal) validateSaveRequest(doc map[string]json.RawMessage, mode string) bool {
	if !exactJSONKeys(doc, "mode", "items") || !isJSONArray(doc["items"]) {
		return false
	}
	var items []json.RawMessage
	if err := json.Unmarshal(doc["items"], &items); err != nil || len(items) != 1 {
		return false
	}
	if !isJSONObject(items[0]) {
		return false
	}
	var item map[string]json.RawMessage
	if err := json.Unmarshal(items[0], &item); err != nil || item == nil {
		return false
	}
	itemTypeRaw, ok := item["type"]
	if !ok {
		return false
	}
	itemType, ok := decodeJSONString(itemTypeRaw)
	if !ok || itemType != "message" {
		return false
	}
	if mode == "SAVE_PARTIAL" {
		if raw, ok := item["attachmentList"]; ok {
			if !isJSONArray(raw) {
				return false
			}
			var files []json.RawMessage
			if err := json.Unmarshal(raw, &files); err != nil || len(files) != 0 {
				return false
			}
		}
		idRaw, ok := item["id"]
		if !ok {
			return false
		}
		id, ok := decodeJSONInteger(idRaw)
		if !ok || id <= 0 {
			return false
		}
		statusRaw, ok := item["statusCodeId"]
		if !ok {
			return false
		}
		status, ok := decodeJSONInteger(statusRaw)
		return ok && status > 0
	}
	if !exactJSONKeys(item, "type", "typeCodeId", "subject", "content", "attachmentList") {
		return false
	}
	typeCodeID, ok := decodeJSONInteger(item["typeCodeId"])
	if !ok || typeCodeID != f.questionTypeID() {
		return false
	}
	subject, ok := decodeJSONString(item["subject"])
	if !ok || !utf8.ValidString(subject) || len(subject) > 256 || strings.TrimSpace(subject) == "" {
		return false
	}
	content, ok := decodeJSONString(item["content"])
	if !ok || !utf8.ValidString(content) || len(content) > 8192 || strings.TrimSpace(content) == "" {
		return false
	}
	attachmentRaw, ok := item["attachmentList"]
	if !ok || !isJSONArray(attachmentRaw) {
		return false
	}
	var files []json.RawMessage
	return json.Unmarshal(attachmentRaw, &files) == nil && len(files) == 0
}

func (f *fakePortal) sessionFromRequestLocked(r *http.Request) *fakeSession {
	cookie, err := r.Cookie(jsessionCookie)
	if err != nil || cookie == nil {
		return nil
	}
	return f.sessions[cookie.Value]
}

func fakeInitBodyValid(body []byte) bool {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil || len(doc) != 2 {
		return false
	}
	var app, ui string
	if err := json.Unmarshal(doc["application"], &app); err != nil || app != "PATIENT" {
		return false
	}
	if err := json.Unmarshal(doc["uiModule"], &ui); err != nil || ui != "DESKTOP" {
		return false
	}
	return true
}

func fakeJSONResponse(status int, payload any) *http.Response {
	var raw []byte
	switch value := payload.(type) {
	case []byte:
		raw = value
	case json.RawMessage:
		raw = value
	default:
		raw = marshalJSONNoTest(payload)
	}
	return fakeJSONResponseWithHeader(status, nil, raw)
}

func fakeJSONResponseWithHeader(status int, header http.Header, payload []byte) *http.Response {
	h := http.Header{}
	if header != nil {
		h = header.Clone()
	}
	h.Set("Content-Type", "application/json")
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		StatusCode:    status,
		Header:        h,
		Body:          io.NopCloser(bytes.NewReader(payload)),
		ContentLength: int64(len(payload)),
	}
}

func fakeBlockResponse() *http.Response {
	body := []byte("<html><body>Synthetic firewall block CF-ERROR-DETAILS-MARKER</body></html>")
	h := http.Header{}
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("cf-mitigated", "challenge")
	return &http.Response{
		Status:        "403 Forbidden",
		StatusCode:    http.StatusForbidden,
		Header:        h,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

func fakeTextResponse(status int, text string) *http.Response {
	body := []byte(text)
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		StatusCode:    status,
		Header:        http.Header{"Content-Type": []string{"text/plain"}},
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

func (f *fakePortal) newClient(t testing.TB) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("creating cookie jar: %v", err)
	}
	return &http.Client{Transport: f.Transport(), Jar: jar}
}

func fakeDo(t testing.TB, f *fakePortal, c *http.Client, method, path string, body []byte) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, f.Origin()+path, reader)
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	req.Header.Set("Accept", acceptJSON)
	req.Header.Set("Content-Type", contentTypeJSON)
	req.Header.Set("Origin", f.Origin())
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s failed before a response: %v", method, path, err)
	}
	return resp
}

func fakeReadBody(t testing.TB, resp *http.Response) []byte {
	t.Helper()
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal("reading fake response failed")
	}
	return body
}

func fakeHeaderValue(body []byte, key string) (json.RawMessage, bool) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return nil, false
	}
	raw, ok := top[key]
	return raw, ok
}

func (f *fakePortal) SetContextRole(mode fakeContextMode) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.contextMode = mode
	f.contextSequence = nil
	f.contextSeqIndex = 0
}

func (f *fakePortal) SetContextSequence(modes ...fakeContextMode) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.contextSequence = append([]fakeContextMode(nil), modes...)
	f.contextSeqIndex = 0
}

func (f *fakePortal) SetQRMode(mode fakeQRMode) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.qrMode = mode
}

func (f *fakePortal) SetGeneralOutcome(outcome fakeGeneralOutcome) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.generalOutcome = outcome
	f.generalSequence = nil
	f.generalSeqIndex = 0
}

func (f *fakePortal) SetGeneralOutcomeSequence(outcomes ...fakeGeneralOutcome) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.generalSequence = append([]fakeGeneralOutcome(nil), outcomes...)
	f.generalSeqIndex = 0
}

func (f *fakePortal) HoldNextRefresh() func() {
	f.mu.Lock()
	hold := make(chan struct{})
	f.refreshHold = hold
	f.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(hold) }) }
}

func (f *fakePortal) UseSecondClassificators(second bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.secondClass = second
}

func (f *fakePortal) SetDuplicateClassificators(duplicate bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.duplicateClass = duplicate
}

func (f *fakePortal) SetStaleFrames(stale bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.staleFrames = stale
}

func (f *fakePortal) SetTermsAccepted(accepted bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.termsOverride = &accepted
}

func (f *fakePortal) Approve() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.last != nil {
		f.last.authenticated = true
	}
}

func (f *fakePortal) ApproveSession(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.order {
		if s.number == n {
			s.authenticated = true
			return
		}
	}
}

func (f *fakePortal) Count(kind string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[kind]
}

func (f *fakePortal) Counts() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]int, len(f.counts))
	for key, value := range f.counts {
		out[key] = value
	}
	return out
}

func (f *fakePortal) DataCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[opClassificators] + f.counts[opGeneral]
}

func (f *fakePortal) Requests() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeRequest, len(f.requests))
	for i, rec := range f.requests {
		out[i] = fakeRequest{
			Method: rec.Method,
			Path:   rec.Path,
			Header: rec.Header.Clone(),
			Body:   append([]byte(nil), rec.Body...),
		}
	}
	return out
}

// syntheticPanelChecks uses every switchable mode exactly once so that the
// fake's operation counters stay clean and distinguishable.
func TestFakeRejectsWrongJar(t *testing.T) {
	f := newFakePortal(t)
	a := f.newClient(t)
	b := f.newClient(t)
	fresh := f.newClient(t)

	resp := fakeDo(t, f, a, http.MethodPost, qrInitPath, []byte(fakeQRBody))
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("init status = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()
	resp = fakeDo(t, f, b, http.MethodPost, qrInitPath, []byte(fakeQRBody))
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("second init status = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()

	f.ApproveSession(1)

	resp = fakeDo(t, f, a, http.MethodPost, qrStatusPath, []byte(fakeQRBody))
	bodyA := fakeReadBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner status = %d, want 200", resp.StatusCode)
	}
	dataA, ok := fakeHeaderValue(bodyA, "smartIdAuthenticateData")
	if !ok || !bytes.Contains(dataA, []byte(`"USER_AUTHENTICATED"`)) {
		t.Fatal("owner status did not authenticate its own session")
	}

	resp = fakeDo(t, f, b, http.MethodPost, qrStatusPath, []byte(fakeQRBody))
	bodyB := fakeReadBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("other jar status = %d, want 200", resp.StatusCode)
	}
	dataB, ok := fakeHeaderValue(bodyB, "smartIdAuthenticateData")
	if !ok || !bytes.Contains(dataB, []byte(`"OUTSTANDING_TRANSACTION"`)) {
		t.Fatal("other jar status saw the owner's authenticated session")
	}

	resp = fakeDo(t, f, fresh, http.MethodPost, qrStatusPath, []byte(fakeQRBody))
	if resp.StatusCode != http.StatusForbidden {
		resp.Body.Close()
		t.Fatalf("status without the session jar = %d, want 403", resp.StatusCode)
	}
	resp.Body.Close()

	resp = fakeDo(t, f, b, http.MethodPost, qrRefreshPath, []byte(fakeQRBody))
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("other jar refresh = %d, want 200", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestFakeSessionTimeout(t *testing.T) {
	f := newFakePortal(t)
	f.SetContextRole(fakeContextAnonymous)
	c := f.newClient(t)
	resp := fakeDo(t, f, c, http.MethodGet, contextPath, nil)
	body := fakeReadBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("anonymous context status = %d, want 200", resp.StatusCode)
	}
	raw, ok := fakeHeaderValue(body, "isAuthorizedUser")
	if !ok {
		t.Fatal("anonymous context has no isAuthorizedUser key")
	}
	if string(bytes.TrimSpace(raw)) != "null" {
		t.Fatalf("anonymous context flag is not null")
	}
	sc, authenticated, err := parseContext(body)
	if err != nil {
		t.Fatalf("anonymous context did not parse")
	}
	if authenticated || sc.actor.ID != "" {
		t.Fatal("anonymous context parsed as authenticated")
	}

	f.SetContextRole(fakeContextFalse)
	resp = fakeDo(t, f, c, http.MethodGet, contextPath, nil)
	body = fakeReadBody(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("false context status = %d, want 200", resp.StatusCode)
	}
	raw, ok = fakeHeaderValue(body, "isAuthorizedUser")
	if !ok || string(bytes.TrimSpace(raw)) != "false" {
		t.Fatal("false context did not return false")
	}
	if _, authenticated, err = parseContext(body); err != nil || authenticated {
		t.Fatal("false context parsed as authenticated or malformed")
	}

	f.SetContextRole(fakeContextMissingFlag)
	resp = fakeDo(t, f, c, http.MethodGet, contextPath, nil)
	body = fakeReadBody(t, resp)
	resp.Body.Close()
	if _, _, err := parseContext(body); !errors.Is(err, errUnreadableAnswer) {
		t.Fatal("missing flag did not parse as malformed")
	}
}

func TestFakeDistinguishesModes(t *testing.T) {
	f := newFakePortal(t)
	c := f.newClient(t)

	resp := fakeDo(t, f, c, http.MethodPost, qrInitPath, []byte(fakeQRBody))
	resp.Body.Close()
	resp = fakeDo(t, f, c, http.MethodPost, qrRefreshPath, []byte(fakeQRBody))
	resp.Body.Close()
	resp = fakeDo(t, f, c, http.MethodPost, qrStatusPath, []byte(fakeQRBody))
	resp.Body.Close()
	resp = fakeDo(t, f, c, http.MethodGet, contextPath, nil)
	resp.Body.Close()
	f.Approve()
	resp = fakeDo(t, f, c, http.MethodPost, classificatorsPath,
		[]byte(`["MESSAGE_TYPE","MESSAGE_DIRECTION","MESSAGE_STATUS"]`))
	resp.Body.Close()

	fetchBody := fetchRequestFixture(t, "request_inbound")
	resp = fakeDo(t, f, c, http.MethodPost, generalRequestPath, fetchBody)
	body := fakeReadBody(t, resp)
	ack, _ := fakeHeaderValue(body, "acknowledgment")
	if !bytes.Contains(ack, []byte(`"ACC"`)) {
		t.Fatal("valid FETCH did not return ACC")
	}
	saveBody := `{"mode":"SAVE","items":[{"type":"message","typeCodeId":101,"subject":"Synthetic","content":"Synthetic","attachmentList":[]}]}`
	resp = fakeDo(t, f, c, http.MethodPost, generalRequestPath, []byte(saveBody))
	body = fakeReadBody(t, resp)
	ack, _ = fakeHeaderValue(body, "acknowledgment")
	if !bytes.Contains(ack, []byte(`"ACC"`)) {
		t.Fatal("valid SAVE did not return ACC")
	}
	partialBody := `{"mode":"SAVE_PARTIAL","items":[{"type":"message","id":910001,"statusCodeId":118}]}`
	resp = fakeDo(t, f, c, http.MethodPost, generalRequestPath, []byte(partialBody))
	body = fakeReadBody(t, resp)
	ack, _ = fakeHeaderValue(body, "acknowledgment")
	if !bytes.Contains(ack, []byte(`"ACC"`)) {
		t.Fatal("valid SAVE_PARTIAL did not return ACC")
	}

	want := map[string]int{
		opInit: 1, opRefresh: 1, opStatus: 1, opContext: 1,
		opClassificators: 1, opGeneral: 3, opFetch: 1, opSave: 1, opSavePartial: 1,
	}
	got := f.Counts()
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s count = %d, want %d", key, got[key], value)
		}
	}

	// Staged outcomes follow the configured order and then fall back.
	f.SetGeneralOutcomeSequence(fakeGeneralREJ, fakeGeneralERR, fakeGeneralMalformed, fakeGeneralAccepted)
	for i, wantResult := range []string{"REJ", "ERR", "invalid", "ACC"} {
		resp = fakeDo(t, f, c, http.MethodPost, generalRequestPath, fetchBody)
		body = fakeReadBody(t, resp)
		switch wantResult {
		case "invalid":
			var ignored any
			if json.Unmarshal(body, &ignored) == nil {
				t.Fatalf("staged outcome %d was not malformed JSON", i)
			}
		default:
			ack, _ = fakeHeaderValue(body, "acknowledgment")
			if !bytes.Contains(ack, []byte(`"`+wantResult+`"`)) {
				t.Fatalf("staged outcome %d did not return %s", i, wantResult)
			}
		}
	}
	if f.Count(opGeneral) != 7 || f.Count(opFetch) != 5 || f.Count(opSave) != 1 || f.Count(opSavePartial) != 1 {
		t.Fatal("staged outcome calls did not move only FETCH counters")
	}

	f.UseSecondClassificators(true)
	f.SetDuplicateClassificators(true)
	resp = fakeDo(t, f, c, http.MethodPost, classificatorsPath,
		[]byte(`["MESSAGE_TYPE","MESSAGE_DIRECTION","MESSAGE_STATUS"]`))
	body = fakeReadBody(t, resp)
	var groups []struct {
		ClassificatorCodes []json.RawMessage `json:"classificatorCodes"`
	}
	if err := json.Unmarshal(body, &groups); err != nil || len(groups) != 3 {
		t.Fatal("duplicate classificator mode returned an unexpected answer")
	}
	if len(groups[0].ClassificatorCodes) != 10 {
		t.Fatalf("duplicate classificator mode returned %d codes, want 10", len(groups[0].ClassificatorCodes))
	}
	if f.Count(opClassificators) != 2 {
		t.Fatal("classificator switch did not record exactly one more call")
	}

	f.SetContextRole(fakeContextRepresentative)
	resp = fakeDo(t, f, c, http.MethodGet, contextPath, nil)
	body = fakeReadBody(t, resp)
	if !bytes.Contains(body, []byte(`"51203011234"`)) {
		t.Fatal("representative role did not switch the context answer")
	}
	f.SetTermsAccepted(false)
	f.SetContextRole(fakeContextSelf)
	resp = fakeDo(t, f, c, http.MethodGet, contextPath, nil)
	body = fakeReadBody(t, resp)
	if !bytes.Contains(body, []byte(`"termsAccepted":false`)) {
		t.Fatal("terms switch did not alter the accepted terms flag")
	}

	before := f.Counts()
	resp = fakeDo(t, f, c, http.MethodGet, "/egp_core/rest/unexpected", nil)
	if resp.StatusCode != http.StatusNotFound {
		resp.Body.Close()
		t.Fatal("unexpected path was not refused")
	}
	resp.Body.Close()
	after := f.Counts()
	for key := range before {
		if before[key] != after[key] {
			t.Fatalf("unexpected request changed the %s operation count", key)
		}
	}
}

func TestFakeGeneralRejectsShapes(t *testing.T) {
	f := newFakePortal(t)
	c := f.newClient(t)
	resp := fakeDo(t, f, c, http.MethodPost, qrInitPath, []byte(fakeQRBody))
	resp.Body.Close()
	f.Approve()

	rejectFetch := func(name string, body []byte) {
		t.Helper()
		resp := fakeDo(t, f, c, http.MethodPost, generalRequestPath, body)
		raw := fakeReadBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status = %d, want 200 rejection envelope", name, resp.StatusCode)
		}
		ack, _ := fakeHeaderValue(raw, "acknowledgment")
		if !bytes.Contains(ack, []byte(`"REJ"`)) || bytes.Contains(ack, []byte(`"ACC"`)) {
			t.Fatalf("%s did not return a REJ envelope", name)
		}
		saveCount := f.Count(opSave)
		partialCount := f.Count(opSavePartial)
		if saveCount != 0 || partialCount != 0 {
			t.Fatalf("%s moved SAVE counters", name)
		}
	}

	beforeFetch := f.Count(opFetch)
	rejectFetch("unscoped FETCH", fetchRequestFixture(t, "request_rejected_unscoped"))
	rejectFetch("wrong application", []byte(`{"mode":"FETCH","application":"HCP","filter":{"type":"filter","element":[{"type":"field","name":"Message.id","value":["910001"],"partial":null},{"type":"sort","name":"Message.insertTime","order":"desc"}],"includeRelation":["masterMessage","attachmentList","sentByPerson","sentToPerson","typeCode","insertedBy"]},"pagination":{"limit":10,"offset":0}}`))
	rejectFetch("missing person scope", []byte(`{"mode":"FETCH","application":"PATIENT","filter":{"type":"filter","element":[{"type":"field","name":"Message.directionCodeId","value":["111"],"partial":null},{"type":"and","element":[{"type":"field","name":"Message.threadTop","value":["true"],"partial":null}]},{"type":"sort","name":"Message.insertTime","order":"desc"}],"includeRelation":["masterMessage","attachmentList","sentByPerson","sentToPerson","typeCode","insertedBy"]},"pagination":{"limit":10,"offset":0}}`))
	if f.Count(opFetch) != beforeFetch+3 {
		t.Fatal("rejected FETCH shapes were not counted as attempts")
	}

	beforeTotal := f.Count(opGeneral)
	resp = fakeDo(t, f, c, http.MethodPost, generalRequestPath, []byte(`{"mode":"DELETE","items":[]}`))
	raw := fakeReadBody(t, resp)
	if resp.StatusCode == http.StatusOK || bytes.Contains(raw, []byte(`"ACC"`)) {
		t.Fatal("DELETE was accepted")
	}
	if f.Count(opGeneral) != beforeTotal+1 || f.Count(opSave) != 0 || f.Count(opSavePartial) != 0 {
		t.Fatal("DELETE counters are wrong")
	}

	badSave := fakeDo(t, f, c, http.MethodPost, generalRequestPath, []byte(`{"mode":"SAVE","items":[{"type":"message"}]}`))
	badSaveBody := fakeReadBody(t, badSave)
	if badSave.StatusCode == http.StatusOK || bytes.Contains(badSaveBody, []byte(`"ACC"`)) {
		t.Fatal("incomplete SAVE was accepted")
	}
	if f.Count(opSave) != 1 || f.Count(opSavePartial) != 0 {
		t.Fatal("rejected SAVE did not increment only the SAVE attempt counter")
	}
	badPartial := fakeDo(t, f, c, http.MethodPost, generalRequestPath, []byte(`{"mode":"SAVE_PARTIAL","items":[{"type":"message","statusCodeId":118}]}`))
	badPartialBody := fakeReadBody(t, badPartial)
	if badPartial.StatusCode == http.StatusOK || bytes.Contains(badPartialBody, []byte(`"ACC"`)) {
		t.Fatal("incomplete SAVE_PARTIAL was accepted")
	}
	if f.Count(opSavePartial) != 1 {
		t.Fatal("rejected SAVE_PARTIAL did not increment its attempt counter")
	}
}

func TestFakeQuestionSaveExactShape(t *testing.T) {
	f := newFakePortal(t)
	c := f.newClient(t)
	resp := fakeDo(t, f, c, http.MethodPost, qrInitPath, []byte(fakeQRBody))
	resp.Body.Close()
	f.Approve()

	validItem := map[string]any{
		"type": "message", "typeCodeId": 101,
		"subject": "Synthetic subject", "content": "Synthetic question text.",
		"attachmentList": []any{},
	}
	maybeSend := func(name string, body []byte) {
		t.Helper()
		attempts := f.Count(opSave)
		resp := fakeDo(t, f, c, http.MethodPost, generalRequestPath, body)
		raw := fakeReadBody(t, resp)
		ack, _ := fakeHeaderValue(raw, "acknowledgment")
		if resp.StatusCode == http.StatusOK || bytes.Contains(ack, []byte(`"ACC"`)) {
			t.Fatalf("%s was accepted", name)
		}
		if f.Count(opSave) != attempts+1 {
			t.Fatalf("%s did not count exactly one SAVE attempt", name)
		}
	}

	body := marshalJSON(t, map[string]any{"mode": "SAVE", "items": []any{validItem}})
	resp = fakeDo(t, f, c, http.MethodPost, generalRequestPath, body)
	raw := fakeReadBody(t, resp)
	ack, _ := fakeHeaderValue(raw, "acknowledgment")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(ack, []byte(`"ACC"`)) {
		t.Fatal("valid new-question SAVE did not return ACC")
	}

	keys := []string{"type", "typeCodeId", "subject", "content", "attachmentList"}
	for _, key := range keys {
		item := make(map[string]any, len(validItem))
		for k, v := range validItem {
			if k != key {
				item[k] = v
			}
		}
		maybeSend("SAVE missing "+key,
			marshalJSON(t, map[string]any{"mode": "SAVE", "items": []any{item}}))
	}
	for _, key := range []string{
		"masterMessageId", "sentToPersonId", "registerId", "personWardId",
		"crossCommunicationStatus", "extra",
	} {
		item := make(map[string]any, len(validItem)+1)
		for k, v := range validItem {
			item[k] = v
		}
		item[key] = "Synthetic extra"
		maybeSend("SAVE extra "+key,
			marshalJSON(t, map[string]any{"mode": "SAVE", "items": []any{item}}))
	}
	wrongType := make(map[string]any, len(validItem))
	for k, v := range validItem {
		wrongType[k] = v
	}
	wrongType["typeCodeId"] = 102
	maybeSend("SAVE with a non-question type code",
		marshalJSON(t, map[string]any{"mode": "SAVE", "items": []any{wrongType}}))
}

func TestFakeFetchExactReadCombinations(t *testing.T) {
	f := newFakePortal(t)
	c := f.newClient(t)
	resp := fakeDo(t, f, c, http.MethodPost, qrInitPath, []byte(fakeQRBody))
	resp.Body.Close()
	f.Approve()

	check := func(name string, body []byte, wantCode string) {
		t.Helper()
		resp := fakeDo(t, f, c, http.MethodPost, generalRequestPath, body)
		raw := fakeReadBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status = %d, want 200 envelope", name, resp.StatusCode)
		}
		ack, _ := fakeHeaderValue(raw, "acknowledgment")
		if !bytes.Contains(ack, []byte(`"`+wantCode+`"`)) {
			t.Fatalf("%s acknowledgment = %s, want %s", name, ack, wantCode)
		}
	}
	mutate := func(raw []byte, fn func(map[string]any)) []byte {
		t.Helper()
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal("fetch fixture is not JSON")
		}
		fn(doc)
		return marshalJSON(t, doc)
	}
	andGroup := func(doc map[string]any) []any {
		return doc["filter"].(map[string]any)["element"].([]any)[1].(map[string]any)["element"].([]any)
	}

	for _, name := range []string{"request_inbound", "request_outbound", "request_inbox", "request_detail"} {
		check(name, fetchRequestFixture(t, name), "ACC")
	}

	both := mutate(fetchRequestFixture(t, "request_inbound"), func(doc map[string]any) {
		group := andGroup(doc)
		group = append(group, map[string]any{
			"type": "field", "name": "Message.sentByPersonId", "value": []any{"500001"}, "partial": nil,
		})
		doc["filter"].(map[string]any)["element"].([]any)[1].(map[string]any)["element"] = group
	})
	check("both person fields in one group", both, "REJ")

	incompleteStatus := mutate(fetchRequestFixture(t, "request_inbox"), func(doc map[string]any) {
		group := andGroup(doc)
		doc["filter"].(map[string]any)["element"].([]any)[1].(map[string]any)["element"] = group[:2]
	})
	check("incomplete inbox without status", incompleteStatus, "REJ")

	incompleteTop := mutate(fetchRequestFixture(t, "request_inbox"), func(doc map[string]any) {
		group := andGroup(doc)
		doc["filter"].(map[string]any)["element"].([]any)[1].(map[string]any)["element"] = []any{group[0], group[2]}
	})
	check("incomplete inbox without thread top", incompleteTop, "REJ")

	inboxSender := mutate(fetchRequestFixture(t, "request_inbox"), func(doc map[string]any) {
		andGroup(doc)[0].(map[string]any)["name"] = "Message.sentByPersonId"
	})
	check("inbox with sender field", inboxSender, "REJ")

	wrongDirection := mutate(fetchRequestFixture(t, "request_inbound"), func(doc map[string]any) {
		doc["filter"].(map[string]any)["element"].([]any)[0].(map[string]any)["value"] = []any{"110"}
	})
	check("inbound with outbound direction", wrongDirection, "REJ")

	foreignInbound := mutate(fetchRequestFixture(t, "request_inbound"), func(doc map[string]any) {
		andGroup(doc)[0].(map[string]any)["value"] = []any{"500002"}
	})
	check("foreign person on inbound", foreignInbound, "REJ")
	foreignOutbound := mutate(fetchRequestFixture(t, "request_outbound"), func(doc map[string]any) {
		andGroup(doc)[0].(map[string]any)["value"] = []any{"500002"}
	})
	check("foreign person on outbound", foreignOutbound, "REJ")
	foreignInbox := mutate(fetchRequestFixture(t, "request_inbox"), func(doc map[string]any) {
		andGroup(doc)[0].(map[string]any)["value"] = []any{"500002"}
	})
	check("foreign person on inbox", foreignInbox, "REJ")

	f.UseSecondClassificators(true)
	secondInbound := mutate(fetchRequestFixture(t, "request_inbound"), func(doc map[string]any) {
		doc["filter"].(map[string]any)["element"].([]any)[0].(map[string]any)["value"] = []any{"311"}
	})
	check("second session inbound", secondInbound, "ACC")
	secondInbox := mutate(fetchRequestFixture(t, "request_inbox"), func(doc map[string]any) {
		elements := doc["filter"].(map[string]any)["element"].([]any)
		elements[0].(map[string]any)["value"] = []any{"311"}
		andGroup(doc)[2].(map[string]any)["value"] = []any{"317"}
	})
	check("second session inbox", secondInbox, "ACC")

	f.UseSecondClassificators(false)
	f.SetContextRole(fakeContextOtherSelf)
	resp = fakeDo(t, f, c, http.MethodGet, contextPath, nil)
	resp.Body.Close()
	otherInbound := mutate(fetchRequestFixture(t, "request_inbound"), func(doc map[string]any) {
		andGroup(doc)[0].(map[string]any)["value"] = []any{"500002"}
	})
	check("active session principal on inbound", otherInbound, "ACC")
}

func TestFakeStaleFrames(t *testing.T) {
	f := newFakePortal(t)
	c := f.newClient(t)
	resp := fakeDo(t, f, c, http.MethodPost, qrInitPath, []byte(fakeQRBody))
	initBody := fakeReadBody(t, resp)
	first := smartDataString(t, initBody, "qrCodeDataUri")
	resp = fakeDo(t, f, c, http.MethodPost, qrRefreshPath, []byte(fakeQRBody))
	refreshBody := fakeReadBody(t, resp)
	second := smartDataString(t, refreshBody, "qrCodeDataUri")
	if first == second {
		t.Fatal("normal refresh did not rotate the frame")
	}
	f.SetStaleFrames(true)
	resp = fakeDo(t, f, c, http.MethodPost, qrRefreshPath, []byte(fakeQRBody))
	staleBody := fakeReadBody(t, resp)
	third := smartDataString(t, staleBody, "qrCodeDataUri")
	if third != second {
		t.Fatal("stale-frame switch did not repeat the previous frame")
	}
}

// Verify that the synthetic frame generator is strict base64 PNG and that the
// fixture files are present. This keeps the fake independent of testdata edits.
func TestFakeFixtureFilesLoad(t *testing.T) {
	for _, name := range []string{"qr.json", "context.json", "fetch.json", "thread.json"} {
		if _, err := os.Stat(filepath.Join("testdata", name)); err != nil {
			t.Fatalf("missing testdata/%s", name)
		}
	}
	f := newFakePortal(t)
	if len(f.frames) != 64 || !strings.HasPrefix(f.frames[0], "data:image/png;base64,") {
		t.Fatal("synthetic frame table is not populated with PNG data URIs")
	}
}

func TestFakeSendsMeasuredCookies(t *testing.T) {
	f := newFakePortal(t)
	now := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	f.SetNow(func() time.Time { return now })
	resp := fakeDo(t, f, f.newClient(t), http.MethodPost, qrInitPath, []byte(fakeQRBody))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("init status = %d, want 200", resp.StatusCode)
	}
	values := resp.Header.Values("Set-Cookie")
	if len(values) != 3 {
		t.Fatalf("init sent %d Set-Cookie headers, want 3 measured cookies", len(values))
	}
	find := func(name string) string {
		t.Helper()
		for _, value := range values {
			if strings.HasPrefix(value, name+"=") {
				return value
			}
		}
		t.Fatalf("init did not send %s", name)
		return ""
	}
	jsession := find(jsessionCookie)
	if !strings.Contains(jsession, "; Path="+cookiePath) || !strings.Contains(jsession, "; HttpOnly") ||
		strings.Contains(jsession, "; Secure") {
		t.Fatal("JSESSIONID header is not the measured non-Secure /egp_core HttpOnly shape")
	}
	alb := find(fakeALBCookie)
	if !strings.Contains(alb, "; Expires=") || !strings.Contains(alb, "; Path=/") ||
		strings.Contains(alb, "; Secure") {
		t.Fatal("AWSALB header is not the measured non-Secure root path expiring shape")
	}
	cors := find(fakeALBCORSCookie)
	if !strings.Contains(cors, "; Expires=") || !strings.Contains(cors, "; Path=/") ||
		!strings.Contains(cors, "; Secure") || !strings.Contains(cors, "; SameSite=None") {
		t.Fatal("AWSALBCORS header is not the measured Secure SameSite=None shape")
	}
	wantExpiry := now.Add(fakeALBLifetime)
	parsed := map[string]*http.Cookie{}
	for _, ck := range resp.Cookies() {
		parsed[ck.Name] = ck
	}
	for _, name := range []string{fakeALBCookie, fakeALBCORSCookie} {
		ck := parsed[name]
		if ck == nil || !ck.Expires.Equal(wantExpiry) {
			t.Fatalf("%s expiry is not the injected response time plus seven days", name)
		}
	}
	if js := parsed[jsessionCookie]; js == nil || !js.Expires.IsZero() {
		t.Fatal("JSESSIONID is not a session cookie without expiry")
	}
}

func TestFakeTwoBackendsRequireAWSALB(t *testing.T) {
	p := newBalancedFake(t)
	initResp := balancedDo(t, p, http.MethodPost, qrInitPath, "", []byte(fakeQRBody))
	readResponseBody(t, initResp)
	if initResp.StatusCode != http.StatusOK {
		t.Fatalf("init status = %d, want 200", initResp.StatusCode)
	}
	jsession := responseCookieValue(t, initResp, jsessionCookie)
	alb := responseCookieValue(t, initResp, fakeALBCookie)
	if alb != p.InitialALB() {
		t.Fatal("init did not carry the first backend's AWSALB value")
	}
	p.Approve()

	resp := balancedDo(t, p, http.MethodGet, contextPath, jsessionCookie+"="+jsession+"; "+fakeALBCookie+"="+alb, nil)
	body := readResponseBody(t, resp)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"isAuthorizedUser": true`)) {
		t.Fatalf("context with both cookies status = %d, want the authenticated answer", resp.StatusCode)
	}

	for _, tc := range []struct {
		name, cookie string
	}{
		{"missing AWSALB", jsessionCookie + "=" + jsession},
		{"other backend AWSALB", jsessionCookie + "=" + jsession + "; " + fakeALBCookie + "=" + p.OtherBackendALB()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := balancedDo(t, p, http.MethodGet, contextPath, tc.cookie, nil)
			body := readResponseBody(t, resp)
			if resp.StatusCode != http.StatusForbidden || string(body) != "not authorised" {
				t.Fatalf("status/body = %d/%q, want 403 not authorised", resp.StatusCode, body)
			}
		})
	}
}

package perearst24

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
	"github.com/EmpiresHQ/tara-broker/testutil/writecheck"
)

const (
	perearst24DokobitOrigin = "https://id.dokobit.com"
	perearst24PollEvery     = 3 * time.Second
	perearst24ControlCode   = "0439"
)

// dokobitFakeRequest is one request the fake Dokobit host received.
type dokobitFakeRequest struct {
	Host   string
	Method string
	Path   string
	Query  string
	Header http.Header
	Body   []byte
}

// dokobitFakeAttempt is the per-token state of the synthetic Dokobit host.
type dokobitFakeAttempt struct {
	index          int
	configCalls    int
	starts         int
	statusCalls    int
	challengeCalls int
	logins         int
	cardNonce      string
	cardSecret     string
	approved       bool
	secret         string
}

// fakeDokobit is the synthetic headless Dokobit host of the E22-T1 addendum:
// only the three declared templated routes on the exact id.dokobit.com origin.
// It publishes the four-digit control code 0439 verbatim and returns waiting
// on the first status poll and ok with the approved secret on the next one.
type fakeDokobit struct {
	t testing.TB

	mu          sync.Mutex
	requests    []dokobitFakeRequest
	attempts    map[string]*dokobitFakeAttempt
	order       []string
	cardCert    []byte
	cardOrigin  string
	onCardLogin func(sessionToken, secret string)

	cardConfig          func(token string) string
	cardChallengeStatus int
	cardChallengeAnswer string
	cardLoginStatus     int
	cardLoginAnswer     string
}

func newFakeDokobit(t testing.TB) *fakeDokobit {
	t.Helper()
	return &fakeDokobit{t: t, attempts: make(map[string]*dokobitFakeAttempt)}
}

func (d *fakeDokobit) attemptLocked(token string) *dokobitFakeAttempt {
	a := d.attempts[token]
	if a == nil {
		a = &dokobitFakeAttempt{index: len(d.order) + 1}
		d.attempts[token] = a
		d.order = append(d.order, token)
	}
	return a
}

// setCardProof configures the synthetic Web eID card verification and the
// callback that approves the minted portal attempt with the returned secret.
func (d *fakeDokobit) setCardProof(cert []byte, origin string, onLogin func(sessionToken, secret string)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cardCert = append([]byte(nil), cert...)
	d.cardOrigin = origin
	d.onCardLogin = onLogin
}

// RoundTrip serves the synthetic Dokobit origin in memory and refuses every
// other host.
func (d *fakeDokobit) RoundTrip(r *http.Request) (*http.Response, error) {
	if r == nil || r.URL == nil {
		return nil, errors.New("fake dokobit: request without a URL")
	}
	if r.URL.Scheme != "https" || strings.ToLower(r.URL.Hostname()) != "id.dokobit.com" || r.URL.Port() != "" {
		return nil, errors.New("fake dokobit: unexpected origin")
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
	d.mu.Lock()
	d.requests = append(d.requests, dokobitFakeRequest{
		Host:   strings.ToLower(r.URL.Hostname()),
		Method: r.Method,
		Path:   r.URL.Path,
		Query:  r.URL.RawQuery,
		Header: header,
		Body:   append([]byte(nil), body...),
	})
	defer d.mu.Unlock()
	return d.serveLocked(r, body), nil
}

func (d *fakeDokobit) serveLocked(r *http.Request, body []byte) *http.Response {
	path := r.URL.Path
	if token, ok := strings.CutPrefix(path, "/auth/"); ok {
		if r.Method != http.MethodGet || token == "" || strings.Contains(token, "/") {
			return fakeResponse(r, http.StatusNotFound, nil)
		}
		q := r.URL.Query()
		if len(q) != 2 || q.Get("locale") != "et" || q.Get("version") != "2" ||
			r.Header.Get("X-Requested-With") != "XMLHttpRequest" {
			return fakeResponse(r, http.StatusBadRequest, nil)
		}
		a := d.attemptLocked(token)
		a.configCalls++
		return fakeResponseWithType(r, http.StatusOK, "text/html; charset=utf-8", []byte(d.cardConfigFor(token)))
	}
	if rest, ok := strings.CutPrefix(path, "/api/authentication/"); ok {
		parts := strings.Split(rest, "/")
		if r.Header.Get("X-Requested-With") != "XMLHttpRequest" {
			return fakeResponse(r, http.StatusBadRequest, nil)
		}
		switch {
		case len(parts) == 2 && parts[0] != "" && parts[1] == "smartid":
			if r.Method != http.MethodPost ||
				r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
				return fakeResponse(r, http.StatusMethodNotAllowed, nil)
			}
			form, err := url.ParseQuery(string(body))
			if err != nil || len(form) != 2 || form.Get("codeSmartid") != fakeOwnerCode ||
				form.Get("countrySmartid") != "ee" {
				return fakeResponse(r, http.StatusBadRequest, nil)
			}
			a := d.attemptLocked(parts[0])
			a.starts++
			if a.starts != 1 {
				return fakeResponse(r, http.StatusConflict, nil)
			}
			return fakeResponse(r, http.StatusOK, []byte(`{"status":"ok","control_code":"`+perearst24ControlCode+`"}`))
		case len(parts) == 3 && parts[0] != "" && parts[1] == "smartid" && parts[2] == "status":
			if r.Method != http.MethodGet {
				return fakeResponse(r, http.StatusMethodNotAllowed, nil)
			}
			a := d.attemptLocked(parts[0])
			a.statusCalls++
			if a.statusCalls == 1 || !a.approved || a.secret == "" {
				return fakeResponse(r, http.StatusOK, []byte(`{"status":"waiting"}`))
			}
			out, err := json.Marshal(map[string]string{"status": "ok", "secretToken": a.secret})
			if err != nil {
				return fakeResponse(r, http.StatusInternalServerError, nil)
			}
			return fakeResponse(r, http.StatusOK, out)
		case len(parts) == 3 && parts[0] != "" && parts[1] == "web-eid" && parts[2] == "challenge":
			return d.serveCardLocked(r, parts[0], "challenge", body)
		case len(parts) == 3 && parts[0] != "" && parts[1] == "web-eid" && parts[2] == "login":
			return d.serveCardLocked(r, parts[0], "login", body)
		}
	}
	return fakeResponse(r, http.StatusNotFound, nil)
}

func perearst24DokobitHTML(token string) string {
	methods := `[{"id":"mobile","attributes":[]},{"id":"smartid","attributes":[]},{"id":"smartcard","attributes":[]}]`
	form := `{"fields":{"codeSmartid":{},"countrySmartid":{"value":"ee"}},` +
		`"method":"POST","action":"/api/authentication/` + token + `/smartid"}`
	webEID := `{"loginUrl":"/api/authentication/` + token + `/web-eid/login",` +
		`"challengeUrl":"/api/authentication/` + token + `/web-eid/challenge",` +
		`"mobileLoginUrl":"/api/authentication/` + token + `/mobile/login"}`
	return `<div id="dokobit-identity-config"` +
		` data-supported-methods="` + html.EscapeString(methods) + `"` +
		` data-smart-id-form="` + html.EscapeString(form) + `"` +
		` data-smart-id-status-url="` + html.EscapeString(`/api/authentication/`+token+`/smartid/status`) + `"` +
		` data-web-e-id-config="` + html.EscapeString(webEID) + `"` +
		`></div>`
}

func fakeResponseWithType(r *http.Request, status int, contentType string, body []byte) *http.Response {
	resp := fakeResponse(r, status, body)
	resp.Header.Set("Content-Type", contentType)
	return resp
}

// Dokobit state helpers used by the lifecycle callback and assertions. They
// never print tokens, secrets or personal codes.
func (d *fakeDokobit) startCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, a := range d.attempts {
		n += a.starts
	}
	return n
}

func (d *fakeDokobit) lastStartedToken() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := len(d.order) - 1; i >= 0; i-- {
		token := d.order[i]
		if a := d.attempts[token]; a != nil && a.starts > 0 {
			return token
		}
	}
	return ""
}

func (d *fakeDokobit) approve(token, secret string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if a := d.attempts[token]; a != nil {
		a.approved = true
		a.secret = secret
	}
}

func (d *fakeDokobit) statusCalls(token string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if a := d.attempts[token]; a != nil {
		return a.statusCalls
	}
	return 0
}

func (d *fakeDokobit) startCountFor(token string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if a := d.attempts[token]; a != nil {
		return a.starts
	}
	return 0
}

func (d *fakeDokobit) configCountFor(token string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if a := d.attempts[token]; a != nil {
		return a.configCalls
	}
	return 0
}

func (d *fakeDokobit) Requests() []dokobitFakeRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]dokobitFakeRequest, len(d.requests))
	for i, rec := range d.requests {
		out[i] = rec
		out[i].Header = rec.Header.Clone()
		out[i].Body = append([]byte(nil), rec.Body...)
	}
	return out
}

// perearst24Transport dispatches only the two approved exact origins: the
// synthetic perearst24 portal and the synthetic Dokobit host. Portal responses
// get Secure Set-Cookie attributes because production runs over https.
type perearst24Transport struct {
	f *fakePortal
	d *fakeDokobit
}

func (tr *perearst24Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if tr == nil || tr.f == nil || tr.d == nil {
		return nil, errors.New("transport is not configured")
	}
	if r == nil || r.URL == nil {
		return nil, errors.New("no request URL")
	}
	if r.URL.Scheme != "https" {
		return nil, errors.New("unexpected request scheme")
	}
	switch strings.ToLower(r.URL.Hostname()) {
	case "id.dokobit.com":
		return tr.d.RoundTrip(r)
	case "www.perearst24.ee":
		resp, err := tr.f.Transport().RoundTrip(r)
		if err != nil || resp == nil {
			return resp, err
		}
		secureTestSetCookies(resp)
		return resp, nil
	default:
		return nil, errors.New("unexpected request host")
	}
}

func secureTestSetCookies(resp *http.Response) {
	values := resp.Header.Values("Set-Cookie")
	if len(values) == 0 {
		return
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if !strings.Contains(strings.ToLower(value), "; secure") && !strings.HasPrefix(strings.ToLower(value), "secure=") {
			value += "; Secure"
		}
		out = append(out, value)
	}
	resp.Header.Del("Set-Cookie")
	for _, value := range out {
		resp.Header.Add("Set-Cookie", value)
	}
}

func fakePortalAttemptByToken(t testing.TB, f *fakePortal, token string) fakeAttempt {
	t.Helper()
	if f == nil {
		t.Fatal("fakePortalAttemptByToken needs the portal fake")
	}
	if token == "" {
		t.Fatal("fakePortalAttemptByToken needs the minted token")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	a := f.attempts[token]
	if a == nil {
		t.Fatal("the portal fake has no minted attempt for the Dokobit token")
	}
	copied := *a
	return copied
}

func fakePortalLatestFinishedAttempt(t testing.TB, f *fakePortal) fakeAttempt {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var best *fakeAttempt
	for _, a := range f.attempts {
		if !a.finished {
			continue
		}
		if best == nil || a.index > best.index {
			copied := *a
			best = &copied
		}
	}
	if best == nil {
		t.Fatal("the portal fake has no finished login attempt")
	}
	return *best
}

func requireCookieValue(t *testing.T, what, header, name, value string) {
	t.Helper()
	if what == "" || header == "" || name == "" || value == "" {
		t.Fatal("requireCookieValue needs a request, cookie name and expected value")
	}
	for _, part := range strings.Split(header, ";") {
		part = strings.TrimSpace(part)
		if !strings.HasPrefix(part, name+"=") {
			continue
		}
		if part == name+"="+value {
			return
		}
		t.Fatalf("%s carried a different %s cookie", what, name)
	}
	t.Fatalf("%s did not carry the %s cookie", what, name)
}

func requirePerearst24OnlyOrigins(t *testing.T, f *fakePortal, d *fakeDokobit) {
	t.Helper()
	for _, rec := range f.Requests() {
		if rec.Host != "www.perearst24.ee" || rec.Origin != fakePortalOrigin {
			t.Fatal("the lifecycle sent a portal request to an unexpected origin")
		}
		switch {
		case rec.Method == http.MethodGet && rec.Path == "/api/config":
		case rec.Method == http.MethodPost && rec.Path == "/api/dokobit-session":
		case rec.Method == http.MethodPost && rec.Path == "/api/login/dokobit":
		case rec.Method == http.MethodGet && rec.Path == "/api/prm/patient/e-contacts":
		default:
			t.Fatalf("the lifecycle sent an undeclared portal request %s %s", rec.Method, rec.Path)
		}
		if strings.Contains(rec.Path+rec.RawQuery, fakeOwnerCode) {
			t.Fatal("a portal URL carried the personal code")
		}
	}
	for _, rec := range d.Requests() {
		if rec.Host != "id.dokobit.com" {
			t.Fatal("a Dokobit request left the exact issuer origin")
		}
		path := rec.Path
		switch {
		case rec.Method == http.MethodGet && strings.HasPrefix(path, "/auth/"):
		case rec.Method == http.MethodPost && strings.HasPrefix(path, "/api/authentication/") && strings.HasSuffix(path, "/smartid"):
		case rec.Method == http.MethodGet && strings.HasPrefix(path, "/api/authentication/") && strings.HasSuffix(path, "/smartid/status"):
		default:
			t.Fatalf("the lifecycle sent an undeclared Dokobit request %s %s", rec.Method, path)
		}
	}
}

// perearst24RunTool runs one plugin tool through the broker as the self
// principal, validating its arguments explicitly and reporting whether the
// handler ran.
func perearst24RunTool(t *testing.T, broker tara.Broker, svc *Service, tool, args string) (any, tara.Actor, error, bool) {
	t.Helper()
	if broker == nil || svc == nil {
		t.Fatal("perearst24RunTool needs a broker and the service")
	}
	if tool == "" {
		t.Fatal("perearst24RunTool needs a tool name")
	}
	var handler service.Handler
	for _, candidate := range svc.Tools() {
		if candidate.Name == tool {
			handler = candidate.Handler
			break
		}
	}
	if handler == nil {
		t.Fatalf("the service has no tool %q", tool)
	}
	ran := false
	wrapped := func(ctx context.Context, op *tara.Op) (any, error) {
		ran = true
		return handler(ctx, op, json.RawMessage(args))
	}
	result, subject, err := broker.Run(context.Background(), svc.Name(), "",
		tara.RunHooks{ToolName: tool}, wrapped)
	return result, subject, err, ran
}

// perearst24PortalCase builds the one offline lifecycle fixture: the real
// core drives the verified headless classic Smart-ID login through the fake
// Dokobit host and fake Certific portal, a verified conversations call, a
// simulated restart over saved cookies, passive expiry, re-login, revocation
// and disable.
func perearst24PortalCase(t *testing.T) taratest.PortalCase {
	t.Helper()
	f := newFakePortal(t)
	clock := fakeportal.NewFakeClock(time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC))
	d := newFakeDokobit(t)
	tr := &perearst24Transport{f: f, d: d}
	svc := Plugin().(*Service)

	var (
		loginCalls            int
		initialLoginStart     time.Time
		loginExpiry           time.Time
		sawControlCode        bool
		requestsBeforeRestart int
		requestsAfterRecovery int
	)

	return taratest.PortalCase{
		Plugin: svc,
		Options: tara.Options{
			Clock:     clock,
			Transport: tr,
		},
		Login: func(t *testing.T, broker tara.Broker, offer authn.Offer) {
			t.Helper()
			loginCalls++
			if loginCalls == 1 {
				initialLoginStart = clock.Now()
			}
			if offer.Binding != bindingKey || offer.Provider != "dokobit" ||
				offer.Method != authn.MethodSmartIDCode || offer.Input != authn.InputPersonalCode ||
				offer.Surface != authn.SurfaceCompare || !offer.StoredPush {
				t.Fatal("the lifecycle offer is not the verified headless classic Smart-ID push")
			}
			startsBefore := d.startCount()
			id, err := broker.BeginLogin("perearst24", tara.LoginOptions{
				Binding: offer.Binding,
				Method:  offer.Method,
				IDCode:  fakeOwnerCode,
			})
			if err != nil {
				t.Fatalf("BeginLogin returned an error with code %q", tara.CodeOf(err))
			}
			if id == "" {
				t.Fatal("BeginLogin returned an empty attempt id")
			}
			var view tara.LoginView
			fakeportal.Eventually(t, func() bool {
				view = broker.Login("perearst24")
				if view.State == "failed" {
					return true
				}
				return d.startCount() > startsBefore && view.ControlCode == perearst24ControlCode
			})
			if view.State == "failed" {
				t.Fatalf("the login ended in state failed with code %q", view.Code)
			}
			sawControlCode = view.ControlCode == perearst24ControlCode
			token := d.lastStartedToken()
			if token == "" {
				t.Fatal("the Dokobit start carried no minted token")
			}
			if d.startCountFor(token) != 1 {
				t.Fatal("the headless binding did not send exactly one start")
			}
			attempt := fakePortalAttemptByToken(t, f, token)
			if attempt.sessionToken != token {
				t.Fatal("the Dokobit token does not match the minted portal session")
			}
			secret := f.ApproveDokobit(token, fakeOwnerCode)
			d.approve(token, secret)

			clock.AdvanceUntil(t, perearst24PollEvery, func() bool {
				v := broker.Login("perearst24")
				return v.State == "done" || v.State == "failed"
			})
			if v := broker.Login("perearst24"); v.State != "done" {
				t.Fatalf("the login finished in state %q with code %q", v.State, v.Code)
			}
			fakeportal.Eventually(t, func() bool {
				st, serr := broker.Status("perearst24")
				return serr == nil && st.State == tara.StateConnected &&
					st.Principal != nil && st.Principal.ID == fakeOwnerCode && !st.ExpiresAt.IsZero()
			})
		},
		Call: func(t *testing.T, broker tara.Broker) {
			t.Helper()
			// The kit judges this result: after login it must succeed, past
			// the passive expiry and after revocation it must be refused as
			// not_connected.
			_, _, _, _ = perearst24RunTool(t, broker, svc, "conversations", `{}`)
		},
		Advance: func(t *testing.T, d time.Duration) {
			t.Helper()
			if d < 0 {
				t.Fatal("the lifecycle advanced the injected clock backwards")
			}
			clock.Advance(d)
			requestsBeforeRestart = len(f.Requests())
		},
		Check: func(t *testing.T, label string, broker tara.Broker) {
			t.Helper()
			requirePerearst24OnlyOrigins(t, f, d)
			status := func() tara.Status {
				st, err := broker.Status("perearst24")
				if err != nil {
					t.Fatalf("%s: Status returned an error with code %q", label, tara.CodeOf(err))
				}
				return st
			}
			switch label {
			case "login":
				st := status()
				if st.State != tara.StateConnected {
					t.Fatalf("state at login is %q, want connected", st.State)
				}
				if st.Principal == nil || st.Principal.ID != fakeOwnerCode {
					t.Fatal("the connected service does not report the logged-in principal")
				}
				if st.Principal.Kind != "person" || st.Principal.Relation != "SELF" {
					t.Fatal("the connected principal is not the self person")
				}
				if st.ExpiryBasis != "capped" {
					t.Fatalf("expiry basis at login is %q, want capped", st.ExpiryBasis)
				}
				anchor := time.Unix(initialLoginStart.Unix(), 0)
				if want := anchor.Add(9 * time.Hour); !st.ExpiresAt.Equal(want) {
					t.Fatal("the connected expiry is not the nine-hour budget from the authentication anchor")
				}
				if !st.ExpiresAt.After(clock.Now()) {
					t.Fatal("the connected session has no future expiry")
				}
				loginExpiry = st.ExpiresAt
				if !sawControlCode {
					t.Fatal("the four-digit control code was not published on the compare surface")
				}

				attempt := fakePortalLatestFinishedAttempt(t, f)
				token := attempt.sessionToken
				if d.configCountFor(token) != 1 || d.startCountFor(token) != 1 ||
					d.statusCalls(token) != 2 {
					t.Fatal("the login did not make exactly one config, one start and two status calls")
				}
				startBody := "codeSmartid=" + fakeOwnerCode + "&countrySmartid=ee"
				foundStart := false
				for _, rec := range d.Requests() {
					if rec.Method == http.MethodPost && strings.HasSuffix(rec.Path, "/smartid") {
						if string(rec.Body) != startBody {
							t.Fatal("the Dokobit start body is not the exact form-urlencoded classic start")
						}
						foundStart = true
					}
				}
				if !foundStart {
					t.Fatal("the login sent no Dokobit start")
				}

				recs := f.Requests()
				if len(recs) < 3 {
					t.Fatalf("the login made only %d portal request(s)", len(recs))
				}
				if recs[0].Method != http.MethodGet || recs[0].Path != "/api/config" {
					t.Fatal("the login did not start with the config check")
				}
				if recs[1].Method != http.MethodPost || recs[1].Path != "/api/dokobit-session" || len(recs[1].Body) != 0 {
					t.Fatal("the login mint is not the empty-body POST /api/dokobit-session")
				}
				if recs[2].Method != http.MethodPost || recs[2].Path != "/api/login/dokobit" {
					t.Fatal("the login finish is not POST /api/login/dokobit")
				}
				wantFinish := `{"dokobitReturnToken":"` + attempt.secret + `","locale":"et"}`
				if string(recs[2].Body) != wantFinish {
					t.Fatal("the finish body is not the exact return token and locale")
				}
				requireCookieValue(t, "the finish request", recs[2].Header.Get("Cookie"),
					"CERTIFIC_SESSION_ID", attempt.preauth)
				if attempt.rotated == attempt.preauth || attempt.xauth == "" {
					t.Fatal("the fake finish did not rotate the session cookies")
				}
				lastConfig := recs[0]
				for _, rec := range recs {
					if rec.Method == http.MethodGet && rec.Path == "/api/config" {
						lastConfig = rec
					}
				}
				requireCookieValue(t, "the login proof request", lastConfig.Header.Get("Cookie"),
					"CERTIFIC_SESSION_ID", attempt.rotated)
				requireCookieValue(t, "the login proof request", lastConfig.Header.Get("Cookie"),
					"x-auth", attempt.xauth)

			case "call":
				st := status()
				if st.State != tara.StateConnected || st.Principal == nil || st.Principal.ID != fakeOwnerCode {
					t.Fatal("the service is not connected to the verified owner during the call")
				}
				if !st.ExpiresAt.Equal(loginExpiry) {
					t.Fatal("the Passive session expiry moved during a verified call")
				}
				result, subject, err, ran := perearst24RunTool(t, broker, svc, "conversations", `{}`)
				if err != nil {
					t.Fatalf("conversations returned an error with code %q", tara.CodeOf(err))
				}
				if !ran {
					t.Fatal("conversations succeeded without running its handler")
				}
				if subject.ID != fakeOwnerCode {
					t.Fatal("conversations acted as a different subject")
				}
				raw, merr := json.Marshal(result)
				if merr != nil {
					t.Fatal("the conversations result does not marshal")
				}
				var out struct {
					Items []struct {
						ID              string  `json:"id"`
						WaitingFor      *string `json:"waitingFor"`
						WaitsForPatient bool    `json:"waits_for_patient"`
					} `json:"items"`
					Total    int  `json:"total"`
					Page     int  `json:"page"`
					Size     int  `json:"size"`
					Complete bool `json:"complete"`
					NextPage *int `json:"next_page"`
				}
				if jerr := json.Unmarshal(raw, &out); jerr != nil {
					t.Fatal("the conversations result has an unexpected shape")
				}
				if out.Total != 3 || out.Page != 0 || out.Size != 20 || !out.Complete || out.NextPage != nil {
					t.Fatal("the conversations page envelope is not the expected complete default page")
				}
				if len(out.Items) != 3 {
					t.Fatalf("conversations returned %d item(s), want 3", len(out.Items))
				}
				wantIDs := []string{"5003", "5002", "5001"}
				for i, want := range wantIDs {
					if out.Items[i].ID != want {
						t.Fatalf("conversation item %d is not in newest-first order", i)
					}
				}
				if out.Items[0].WaitingFor != nil || out.Items[0].WaitsForPatient ||
					out.Items[1].WaitingFor == nil || *out.Items[1].WaitingFor != "PATIENT" ||
					!out.Items[1].WaitsForPatient {
					t.Fatal("waitingFor and waits_for_patient are not projected correctly")
				}
				attempt := fakePortalLatestFinishedAttempt(t, f)
				var listReq *fakeRequest
				recs := f.Requests()
				for i := range recs {
					if recs[i].Method == http.MethodGet && recs[i].Path == contactsPath {
						listReq = &recs[i]
					}
				}
				if listReq == nil {
					t.Fatal("conversations made no e-contacts request")
				}
				q, qerr := url.ParseQuery(listReq.RawQuery)
				if qerr != nil || len(q) != 2 || q.Get("size") != "20" || q.Get("page") != "0" {
					t.Fatal("the e-contacts query is not the measured size and page 0")
				}
				if listReq.Header.Get("Accept") != acceptJSON || listReq.Header.Get("Content-Type") != contentTypeJSON {
					t.Fatal("the e-contacts request did not carry the portal JSON headers")
				}
				requireCookieValue(t, "the list request", listReq.Header.Get("Cookie"),
					"CERTIFIC_SESSION_ID", attempt.rotated)
				requireCookieValue(t, "the list request", listReq.Header.Get("Cookie"),
					"x-auth", attempt.xauth)
				requestsBeforeRestart = len(f.Requests())

			case "recovery":
				st := status()
				if st.State != tara.StateConnected {
					t.Fatalf("state after recovery is %q, want connected", st.State)
				}
				if st.Principal == nil || st.Principal.ID != fakeOwnerCode {
					t.Fatal("recovery changed the principal")
				}
				if !st.ExpiresAt.Equal(loginExpiry) {
					t.Fatal("Passive recovery changed the bounded expiry")
				}
				attempt := fakePortalLatestFinishedAttempt(t, f)
				recs := f.Requests()
				if requestsBeforeRestart < 0 || requestsBeforeRestart > len(recs) {
					t.Fatal("the pre-restart request boundary is outside the recorded requests")
				}
				var recoveryConfigs []fakeRequest
				for _, rec := range recs[requestsBeforeRestart:] {
					if rec.Method == http.MethodGet && rec.Path == "/api/config" {
						recoveryConfigs = append(recoveryConfigs, rec)
					}
				}
				if len(recoveryConfigs) < 2 {
					t.Fatalf("recovery made %d config request(s) after the pre-restart boundary, want the session and identity checks", len(recoveryConfigs))
				}
				for _, rec := range recoveryConfigs {
					requireCookieValue(t, "a recovery config request", rec.Header.Get("Cookie"),
						"CERTIFIC_SESSION_ID", attempt.rotated)
					requireCookieValue(t, "a recovery config request", rec.Header.Get("Cookie"),
						"x-auth", attempt.xauth)
				}

				result, subject, err, ran := perearst24RunTool(t, broker, svc, "conversations", `{}`)
				if err != nil {
					t.Fatalf("recovery conversations returned an error with code %q", tara.CodeOf(err))
				}
				if !ran || subject.ID != fakeOwnerCode || result == nil {
					t.Fatal("recovery conversations did not run for the verified owner")
				}
				requestsAfterRecovery = len(f.Requests())

			case "expiry":
				st := status()
				if st.State != tara.StateNotConnected {
					t.Fatalf("state after the passive budget is %q, want not_connected", st.State)
				}
				if st.Reason != "expired" {
					t.Fatalf("expiry reason is %q, want expired", st.Reason)
				}
				if !st.ExpiresAt.IsZero() {
					t.Fatal("the expired session kept a future expiry")
				}
				if got := len(f.Requests()); got != requestsAfterRecovery {
					t.Fatalf("the passive expiry made %d further portal request(s), want none", got-requestsAfterRecovery)
				}

			case "disable":
				st := status()
				if st.State != tara.StateDisabled {
					t.Fatalf("state after disable is %q, want disabled", st.State)
				}
			}
		},
	}
}

// TestPortalLifecycle runs the full offline lifecycle of the registered
// portal: headless classic Smart-ID through the fake Dokobit host, the
// pre-auth cookie exchange, cookie promotion and rotation, a verified
// conversations call, restart over saved state, the passive nine-hour budget,
// re-login, upstream revocation and disable.
func TestPortalLifecycle(t *testing.T) {
	m := Plugin().Manifest()
	if len(m.Policy.Login.Bindings) == 0 {
		t.Fatal("the portal manifest declares no login binding")
	}
	taratest.CheckPortal(t, perearst24PortalCase)
}

// Synthetic evidence for the clinic practice-hint tests. No value is a real
// clinic, practice registration, person or platform.
const (
	clinicCareSourceName        = "synthetic-care-source"
	clinicLinkedID              = int64(7101)
	clinicUnrelatedID           = int64(7102)
	clinicOtherID               = int64(7103)
	clinicAliasID               = int64(7201)
	clinicPracticeReg           = "00123456"
	clinicOtherReg              = "87654321"
	clinicSyntheticPracticeName = "Synthetic Practice"
)

// clinicCareSource is a minimal synthetic care source plugin: it supplies the
// stored practitioner observation the target perearst24 route is matched
// against. Its own stored session is expired so no background care pass runs.
type clinicCareSource struct {
	name, origin string
	owner        tara.Actor
	expires      time.Time
	data         tara.CareData
}

func (s *clinicCareSource) Name() string               { return s.name }
func (s *clinicCareSource) Title() string              { return "Synthetic Care Source" }
func (s *clinicCareSource) Origin() string             { return s.origin }
func (s *clinicCareSource) Endpoints() []tara.Endpoint { return nil }

func (s *clinicCareSource) CompleteLogin(ctx context.Context, c tara.Client) (tara.Actor, time.Time, error) {
	return s.owner, s.expires, nil
}

func (s *clinicCareSource) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	return time.Time{}, tara.ErrExpired
}

func (s *clinicCareSource) ReadCare(ctx context.Context, op *tara.Op) (tara.CareData, error) {
	return s.data, nil
}

var _ tara.CareSource = (*clinicCareSource)(nil)

// clinicCareEnv is one real core and store over the local fake portal with a
// seeded perearst24 session and a stored care route matched to perearst24.
type clinicCareEnv struct {
	f        *fakePortal
	clock    *fakeportal.FakeClock
	svc      *Service
	core     *tara.Core
	store    *store.Store
	personID int64
	at       int64
}

// newClinicCareEnv seeds a connected perearst24 session and one care route of
// the synthetic source with the given platform host and practice registration.
func newClinicCareEnv(t *testing.T, routeHost, routePractice string) *clinicCareEnv {
	t.Helper()
	f := newFakePortal(t)
	clock := fakeportal.NewFakeClock(time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC))
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("store.Open returned an error")
	}
	t.Cleanup(func() { _ = st.Close() })
	now := clock.Now().Unix()
	if routeHost == "" {
		routeHost = platformHostWWW
	}
	if routePractice == "" {
		routePractice = clinicPracticeReg
	}
	if err := st.SetServiceEnabled(clinicCareSourceName, true, nil); err != nil {
		t.Fatalf("enabling the synthetic care source failed")
	}
	if err := st.SetServiceEnabled("perearst24", true, nil); err != nil {
		t.Fatalf("enabling perearst24 failed")
	}
	if err := st.SaveLogin(store.Principal{ID: fakeOwnerCode, Name: "Synthetic Owner"}, store.Session{
		Service:     clinicCareSourceName,
		UserAgent:   tara.DefaultUserAgent,
		ExpiresAt:   now + 3600,
		RefreshedAt: now,
		CreatedAt:   now,
		Binding:     bindingKey,
		AuthAt:      now,
		LoginPerson: true,
	}); err != nil {
		t.Fatalf("seeding the synthetic care source login failed")
	}
	careData := tara.CareData{
		GPCode:       "G1",
		GPName:       "Doctor One",
		GPList:       "List One",
		PracticeReg:  routePractice,
		PracticeName: clinicSyntheticPracticeName,
		PlatformHost: routeHost,
	}
	if err := st.RecordCare(clinicCareSourceName, fakeOwnerCode, fakeOwnerCode, store.CareRecord{
		GPCode:       careData.GPCode,
		GPName:       careData.GPName,
		GPList:       careData.GPList,
		PracticeReg:  careData.PracticeReg,
		PracticeName: careData.PracticeName,
		PlatformHost: careData.PlatformHost,
	}, now); err != nil {
		t.Fatalf("seeding the care route failed")
	}
	person, err := st.KnownIdentity(fakeOwnerCode)
	if err != nil || person.PersonID <= 0 {
		t.Fatalf("the synthetic owner has no registry person reference")
	}
	cert, xauth := f.SeedSession(fakeOwnerCode)
	cookieExpires := now + 3600
	if err := st.SaveLogin(store.Principal{ID: fakeOwnerCode, Name: "Synthetic Owner"}, store.Session{
		Service:   "perearst24",
		UserAgent: tara.DefaultUserAgent,
		Cookies: []store.Cookie{
			{Issuer: fakePortalOrigin, Name: certCookie, Value: cert, Domain: platformHostWWW, HostOnly: true, Path: "/api", Secure: true, HTTPOnly: true, Expires: cookieExpires},
			{Issuer: fakePortalOrigin, Name: xauthCookie, Value: xauth, Domain: platformHostWWW, HostOnly: true, Path: "/api", Secure: true, HTTPOnly: true, Expires: cookieExpires},
		},
		ExpiresAt:   now + 3600,
		RefreshedAt: now,
		CreatedAt:   now,
		Binding:     bindingKey,
		AuthAt:      now,
		LoginPerson: true,
	}); err != nil {
		t.Fatalf("seeding the perearst24 session failed")
	}
	if err := st.ReplaceActors("perearst24", fakeOwnerCode, []store.ActorRow{{
		ID: fakeOwnerCode, Name: "Synthetic Owner", Kind: "person",
		Relation: "SELF", Switchable: "yes", CheckedAt: now,
	}}); err != nil {
		t.Fatalf("seeding the perearst24 actor cache failed")
	}
	svc := Plugin().(*Service)
	source := &clinicCareSource{
		name: clinicCareSourceName, origin: fakePortalOrigin,
		owner:   tara.Actor{ID: fakeOwnerCode, Name: "Synthetic Owner", Kind: "person", Relation: "SELF"},
		expires: time.Unix(now+3600, 0), data: careData,
	}
	basePolicy := svc.Manifest().Policy
	sourcePolicy := tara.Policy{Login: basePolicy.Login, Session: basePolicy.Session}
	core, err := tara.New(tara.Options{
		Store:     st,
		Services:  []tara.Service{source, svc},
		Clock:     clock,
		Transport: f.Transport(),
		Policies: map[string]tara.Policy{
			clinicCareSourceName: sourcePolicy,
			"perearst24":         basePolicy,
		},
	})
	if err != nil {
		t.Fatalf("tara.New returned an error with code %q", tara.CodeOf(err))
	}
	if err := core.Start(); err != nil {
		t.Fatalf("Start returned an error with code %q", tara.CodeOf(err))
	}
	t.Cleanup(core.Close)
	fakeportal.Eventually(t, func() bool {
		status, serr := core.Status("perearst24")
		return serr == nil && status.State == tara.StateConnected
	})
	return &clinicCareEnv{f: f, clock: clock, svc: svc, core: core, store: st, personID: person.PersonID, at: now}
}

// runClinicsWithCrosswalk runs the clinics handler through the real broker
// with the supplied synthetic crosswalk so the operation client is bound to
// the matched practice target.
func (e *clinicCareEnv) runClinicsWithCrosswalk(t *testing.T, crosswalk clinicPracticeCrosswalk) (any, error) {
	t.Helper()
	result, _, err := e.core.Run(context.Background(), "perearst24", "", tara.RunHooks{ToolName: "clinics"},
		func(ctx context.Context, op *tara.Op) (any, error) {
			return e.svc.handleClinicsWithCrosswalk(ctx, op, json.RawMessage(`{}`), crosswalk)
		})
	return result, err
}

// runClinics runs the production clinics handler through the real broker.
func (e *clinicCareEnv) runClinics(t *testing.T) (any, error) {
	t.Helper()
	result, _, err := e.core.Run(context.Background(), "perearst24", "", tara.RunHooks{ToolName: "clinics"},
		func(ctx context.Context, op *tara.Op) (any, error) {
			return e.svc.handleClinics(ctx, op, json.RawMessage(`{}`))
		})
	return result, err
}

func requireClinicResult(t *testing.T, what string, result any, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s returned an error with code %q", what, tara.CodeOf(err))
	}
	if result == nil {
		t.Fatalf("%s returned no result", what)
	}
}

func clinicCarePage(t *testing.T, env *clinicCareEnv) store.CarePage {
	t.Helper()
	page, err := env.store.CareHistory(env.personID, clinicCareSourceName, 0, 20)
	if err != nil {
		t.Fatalf("CareHistory returned an error")
	}
	return page
}

func clinicCareCurrent(t *testing.T, env *clinicCareEnv) store.CareRecord {
	t.Helper()
	page := clinicCarePage(t, env)
	if page.Current == nil {
		t.Fatal("the synthetic care route is missing")
	}
	return *page.Current
}

func timePointerText(p *int64) string {
	if p == nil {
		return "nil"
	}
	return strconv.FormatInt(*p, 10)
}

// requireSameClinicCare compares every field of two stored care records
// without printing a whole struct or any identity value.
func requireSameClinicCare(t *testing.T, what string, got, want store.CareRecord) {
	t.Helper()
	if got.AssignmentID != want.AssignmentID || got.RouteID != want.RouteID {
		t.Errorf("%s: assignment or route id changed", what)
	}
	if got.PersonID != want.PersonID {
		t.Errorf("%s: person binding changed", what)
	}
	if got.CheckSeq != want.CheckSeq {
		t.Errorf("%s: check sequence changed", what)
	}
	if got.Source != want.Source || got.GPCode != want.GPCode || got.GPName != want.GPName || got.GPList != want.GPList {
		t.Errorf("%s: GP fields changed", what)
	}
	if got.PracticeReg != want.PracticeReg || got.PracticeName != want.PracticeName {
		t.Errorf("%s: practice fields changed", what)
	}
	if got.PlatformCode != want.PlatformCode || got.PlatformName != want.PlatformName || got.PlatformHost != want.PlatformHost {
		t.Errorf("%s: platform fields changed", what)
	}
	if got.ValidFrom != want.ValidFrom || got.LastCheckedAt != want.LastCheckedAt || got.FirstSeen != want.FirstSeen || got.LastSeen != want.LastSeen {
		t.Errorf("%s: care dates changed", what)
	}
	if (got.ValidTo == nil) != (want.ValidTo == nil) || (got.ValidTo != nil && *got.ValidTo != *want.ValidTo) {
		t.Errorf("%s: valid_to changed from %s to %s", what, timePointerText(want.ValidTo), timePointerText(got.ValidTo))
	}
	if (got.ChangedAt == nil) != (want.ChangedAt == nil) || (got.ChangedAt != nil && *got.ChangedAt != *want.ChangedAt) {
		t.Errorf("%s: changed_at changed from %s to %s", what, timePointerText(want.ChangedAt), timePointerText(got.ChangedAt))
	}
	if got.StaleHint != want.StaleHint {
		t.Errorf("%s: stale hint is %v, want %v", what, got.StaleHint, want.StaleHint)
	}
}

// requireClinicToolRequests checks that one clinics operation made only the
// expected read requests and no hint-specific portal call.
func requireClinicToolRequests(t *testing.T, env *clinicCareEnv, what string, start int) {
	t.Helper()
	reqs := env.f.Requests()
	if start < 0 || start > len(reqs) {
		t.Fatalf("%s: request boundary is outside the recorded requests", what)
	}
	added := reqs[start:]
	if len(added) != 4 {
		t.Fatalf("%s sent %d portal request(s), want the self check, config, clinics and types", what, len(added))
	}
	for _, rec := range added {
		if rec.Method != http.MethodGet {
			t.Errorf("%s sent a non-GET portal request", what)
		}
		switch rec.Path {
		case configPath, clinicsPath, contactTypesPath:
		default:
			t.Errorf("%s sent an undeclared portal request %s", what, rec.Path)
		}
	}
}

// TestLostMembershipHint checks that a verified crosswalk links the member
// clinic to the current route and that an explicit member:false for that same
// clinic marks only that route with the stale hint.
func TestLostMembershipHint(t *testing.T) {
	env := newClinicCareEnv(t, platformHostWWW, clinicPracticeReg)
	before := clinicCareCurrent(t, env)
	if before.StaleHint {
		t.Fatal("the seeded route already has a stale hint")
	}
	crosswalk := clinicPracticeCrosswalk{clinicLinkedID: clinicPracticeReg}
	env.f.SetClinicsBody(syntheticClinicsBody(t,
		clinicRowSpec{ID: clinicLinkedID, Name: "Synthetic Linked Clinic", Open: false, Member: true},
		clinicRowSpec{ID: clinicUnrelatedID, Name: "Invented Unrelated Clinic", Open: true, Member: false},
	))
	start := len(env.f.Requests())
	result, err := env.runClinicsWithCrosswalk(t, crosswalk)
	requireClinicResult(t, "member clinics call", result, err)
	requireClinicToolRequests(t, env, "member clinics call", start)
	afterMember := clinicCareCurrent(t, env)
	requireSameClinicCare(t, "after verified member evidence", afterMember, before)

	env.f.SetClinicsBody(syntheticClinicsBody(t,
		clinicRowSpec{ID: clinicLinkedID, Name: "Synthetic Linked Clinic", Open: true, Member: false},
		clinicRowSpec{ID: clinicUnrelatedID, Name: "Invented Unrelated Clinic", Open: true, Member: false},
	))
	start = len(env.f.Requests())
	result, err = env.runClinicsWithCrosswalk(t, crosswalk)
	requireClinicResult(t, "former membership call", result, err)
	requireClinicToolRequests(t, env, "former membership call", start)
	afterFormer := clinicCareCurrent(t, env)
	want := before
	want.StaleHint = true
	requireSameClinicCare(t, "after explicit member:false", afterFormer, want)
	if page := clinicCarePage(t, env); len(page.Previous) != 0 {
		t.Error("the stale hint created care history")
	}
}

// TestMultipleMappedMembershipsNoHint checks that a second mapped member
// clinic does not become evidence of a changed current practice while the
// patient remains a member of the linked clinic, and that the original link
// still turns an explicit member:false of the linked clinic into the hint.
func TestMultipleMappedMembershipsNoHint(t *testing.T) {
	env := newClinicCareEnv(t, platformHostWWW, clinicPracticeReg)
	crosswalk := clinicPracticeCrosswalk{
		clinicLinkedID: clinicPracticeReg,
		clinicOtherID:  clinicOtherReg,
	}
	env.f.SetClinicsBody(syntheticClinicsBody(t,
		clinicRowSpec{ID: clinicLinkedID, Name: "Synthetic Linked Clinic", Open: true, Member: true},
	))
	result, err := env.runClinicsWithCrosswalk(t, crosswalk)
	requireClinicResult(t, "linked member call", result, err)
	before := clinicCareCurrent(t, env)

	env.f.SetClinicsBody(syntheticClinicsBody(t,
		clinicRowSpec{ID: clinicLinkedID, Name: "Synthetic Linked Clinic", Open: true, Member: true},
		clinicRowSpec{ID: clinicOtherID, Name: "Synthetic Other Member Clinic", Open: true, Member: true, Types: []string{"REQUEST_LABS"}},
	))
	start := len(env.f.Requests())
	result, err = env.runClinicsWithCrosswalk(t, crosswalk)
	requireClinicResult(t, "multiple mapped memberships call", result, err)
	requireClinicToolRequests(t, env, "multiple mapped memberships call", start)
	requireSameClinicCare(t, "after a second mapped membership", clinicCareCurrent(t, env), before)

	env.f.SetClinicsBody(syntheticClinicsBody(t,
		clinicRowSpec{ID: clinicLinkedID, Name: "Synthetic Linked Clinic", Open: true, Member: false},
	))
	result, err = env.runClinicsWithCrosswalk(t, crosswalk)
	requireClinicResult(t, "linked former call", result, err)
	want := before
	want.StaleHint = true
	requireSameClinicCare(t, "after the linked clinic explicit member:false", clinicCareCurrent(t, env), want)
}

// TestUnmappedLinkedMemberAlongsideMappedMemberNoHint checks that a member
// clinic linked before it lost its crosswalk entry still makes the membership
// ambiguous when another member clinic is mapped, so the mapped membership
// does not set the hint while the linked clinic remains a member.
func TestUnmappedLinkedMemberAlongsideMappedMemberNoHint(t *testing.T) {
	env := newClinicCareEnv(t, platformHostWWW, clinicPracticeReg)
	env.f.SetClinicsBody(syntheticClinicsBody(t,
		clinicRowSpec{ID: clinicLinkedID, Name: "Synthetic Linked Clinic", Open: true, Member: true},
	))
	result, err := env.runClinicsWithCrosswalk(t, clinicPracticeCrosswalk{clinicLinkedID: clinicPracticeReg})
	requireClinicResult(t, "initial linked member call", result, err)
	before := clinicCareCurrent(t, env)

	env.f.SetClinicsBody(syntheticClinicsBody(t,
		clinicRowSpec{ID: clinicLinkedID, Name: "Synthetic Linked Clinic", Open: true, Member: true},
		clinicRowSpec{ID: clinicOtherID, Name: "Synthetic Other Member Clinic", Open: true, Member: true, Types: []string{"REQUEST_LABS"}},
	))
	start := len(env.f.Requests())
	result, err = env.runClinicsWithCrosswalk(t, clinicPracticeCrosswalk{clinicOtherID: clinicOtherReg})
	requireClinicResult(t, "unmapped linked member with mapped member call", result, err)
	requireClinicToolRequests(t, env, "unmapped linked member with mapped member call", start)
	requireSameClinicCare(t, "after an unmapped linked member with a mapped member", clinicCareCurrent(t, env), before)

	env.f.SetClinicsBody(syntheticClinicsBody(t,
		clinicRowSpec{ID: clinicLinkedID, Name: "Synthetic Linked Clinic", Open: true, Member: false},
	))
	result, err = env.runClinicsWithCrosswalk(t, clinicPracticeCrosswalk{clinicOtherID: clinicOtherReg})
	requireClinicResult(t, "linked former call", result, err)
	want := before
	want.StaleHint = true
	requireSameClinicCare(t, "after the unmapped linked clinic explicit member:false", clinicCareCurrent(t, env), want)
}

// TestFirstReadMemberFalseWithMatchingCrosswalkHints checks that a verified
// matching crosswalk lets an explicit member:false of that clinic establish the
// exact local match and set the hint on the first read, with no prior
// membership observation.
func TestFirstReadMemberFalseWithMatchingCrosswalkHints(t *testing.T) {
	env := newClinicCareEnv(t, platformHostWWW, clinicPracticeReg)
	env.f.SetClinicsBody(syntheticClinicsBody(t,
		clinicRowSpec{ID: clinicLinkedID, Name: "Synthetic Linked Clinic", Open: true, Member: false},
	))
	start := len(env.f.Requests())
	result, err := env.runClinicsWithCrosswalk(t, clinicPracticeCrosswalk{clinicLinkedID: clinicPracticeReg})
	requireClinicResult(t, "first-read member:false call", result, err)
	requireClinicToolRequests(t, env, "first-read member:false call", start)
	after := clinicCareCurrent(t, env)
	if !after.StaleHint {
		t.Fatal("a first-read member:false with a matching verified crosswalk did not set the hint")
	}
	if after.GPCode != "G1" || after.PracticeReg != clinicPracticeReg || after.ValidTo != nil || after.ChangedAt != nil {
		t.Error("the first-read hint changed the GP, practice or assignment dates")
	}
}

// TestOtherNonmemberIgnored checks that unrelated nonmembers, a missing row
// and the open flag leave the hint clear.
func TestOtherNonmemberIgnored(t *testing.T) {
	crosswalk := clinicPracticeCrosswalk{clinicLinkedID: clinicPracticeReg}

	t.Run("unrelated nonmember", func(t *testing.T) {
		env := newClinicCareEnv(t, platformHostWWW, clinicPracticeReg)
		env.f.SetClinicsBody(syntheticClinicsBody(t,
			clinicRowSpec{ID: clinicLinkedID, Name: "Synthetic Linked Clinic", Open: true, Member: true},
		))
		result, err := env.runClinicsWithCrosswalk(t, crosswalk)
		requireClinicResult(t, "linked member call", result, err)
		before := clinicCareCurrent(t, env)

		env.f.SetClinicsBody(syntheticClinicsBody(t,
			clinicRowSpec{ID: clinicUnrelatedID, Name: "Invented Unrelated Clinic", Open: true, Member: false, Types: []string{"REQUEST_LABS"}},
		))
		start := len(env.f.Requests())
		result, err = env.runClinicsWithCrosswalk(t, crosswalk)
		requireClinicResult(t, "unrelated nonmember call", result, err)
		requireClinicToolRequests(t, env, "unrelated nonmember call", start)
		requireSameClinicCare(t, "after an unrelated nonmember", clinicCareCurrent(t, env), before)
	})

	t.Run("missing row", func(t *testing.T) {
		env := newClinicCareEnv(t, platformHostWWW, clinicPracticeReg)
		env.f.SetClinicsBody(syntheticClinicsBody(t,
			clinicRowSpec{ID: clinicLinkedID, Name: "Synthetic Linked Clinic", Open: true, Member: true},
		))
		result, err := env.runClinicsWithCrosswalk(t, crosswalk)
		requireClinicResult(t, "linked member call", result, err)
		before := clinicCareCurrent(t, env)

		env.f.SetClinicsBody(syntheticClinicsBody(t,
			clinicRowSpec{ID: clinicOtherID, Name: "Synthetic Other Clinic", Open: true, Member: true, Types: []string{"REQUEST_LABS"}},
		))
		start := len(env.f.Requests())
		result, err = env.runClinicsWithCrosswalk(t, crosswalk)
		requireClinicResult(t, "missing row call", result, err)
		requireClinicToolRequests(t, env, "missing row call", start)
		requireSameClinicCare(t, "after a missing clinic row", clinicCareCurrent(t, env), before)
	})

	t.Run("closed clinic", func(t *testing.T) {
		env := newClinicCareEnv(t, platformHostWWW, clinicPracticeReg)
		env.f.SetClinicsBody(syntheticClinicsBody(t,
			clinicRowSpec{ID: clinicLinkedID, Name: "Synthetic Linked Clinic", Open: true, Member: true},
		))
		result, err := env.runClinicsWithCrosswalk(t, crosswalk)
		requireClinicResult(t, "linked member call", result, err)
		before := clinicCareCurrent(t, env)

		env.f.SetClinicsBody(syntheticClinicsBody(t,
			clinicRowSpec{ID: clinicLinkedID, Name: "Synthetic Linked Clinic", Open: false, Member: true},
			clinicRowSpec{ID: clinicUnrelatedID, Name: "Invented Unrelated Clinic", Open: false, Member: false},
		))
		start := len(env.f.Requests())
		result, err = env.runClinicsWithCrosswalk(t, crosswalk)
		requireClinicResult(t, "closed clinic call", result, err)
		requireClinicToolRequests(t, env, "closed clinic call", start)
		requireSameClinicCare(t, "after an open:false member clinic", clinicCareCurrent(t, env), before)
	})
}

// TestClinicHintNoReroute checks that the stale hint leaves the old GP, route,
// dates, session and token grants intact and starts no login, switch or message.
func TestClinicHintNoReroute(t *testing.T) {
	env := newClinicCareEnv(t, platformHostWWW, clinicPracticeReg)
	_, hash, err := tara.NewAgentToken()
	if err != nil {
		t.Fatalf("NewAgentToken returned an error")
	}
	token, err := env.store.CreateToken("synthetic-hint-token", hash, []store.Grant{{
		Service: "perearst24", PrincipalID: fakeOwnerCode, ActorID: fakeOwnerCode,
		Tools: []store.ToolAccess{{Name: "clinics"}},
	}}, env.at, nil)
	if err != nil {
		t.Fatalf("CreateToken returned an error")
	}
	grantsBefore, err := env.store.EffectiveGrants(token.ID)
	if err != nil {
		t.Fatalf("EffectiveGrants returned an error")
	}
	if len(grantsBefore) != 1 {
		t.Fatalf("seed token has %d effective grant(s), want 1", len(grantsBefore))
	}
	statusBefore, err := env.core.Status("perearst24")
	if err != nil || statusBefore.State != tara.StateConnected || statusBefore.Principal == nil {
		t.Fatal("perearst24 is not connected to the seeded principal")
	}
	principalID := statusBefore.Principal.ID
	before := clinicCareCurrent(t, env)

	crosswalk := clinicPracticeCrosswalk{clinicLinkedID: clinicPracticeReg}
	env.f.SetClinicsBody(syntheticClinicsBody(t,
		clinicRowSpec{ID: clinicLinkedID, Name: "Synthetic Linked Clinic", Open: false, Member: true},
	))
	result, err := env.runClinicsWithCrosswalk(t, crosswalk)
	requireClinicResult(t, "linked member call", result, err)

	env.f.SetClinicsBody(syntheticClinicsBody(t,
		clinicRowSpec{ID: clinicLinkedID, Name: "Synthetic Linked Clinic", Open: true, Member: false},
	))
	start := len(env.f.Requests())
	result, err = env.runClinicsWithCrosswalk(t, crosswalk)
	requireClinicResult(t, "former membership call", result, err)
	requireClinicToolRequests(t, env, "former membership call", start)

	want := before
	want.StaleHint = true
	after := clinicCareCurrent(t, env)
	requireSameClinicCare(t, "after the stale hint", after, want)
	page := clinicCarePage(t, env)
	if len(page.Previous) != 0 {
		t.Error("the stale hint changed care history")
	}
	if page.Current == nil || page.Current.ValidTo != nil || page.Current.ChangedAt != nil {
		t.Error("the stale hint closed or changed the assignment")
	}
	grantsAfter, err := env.store.EffectiveGrants(token.ID)
	if err != nil {
		t.Fatalf("EffectiveGrants after the hint returned an error")
	}
	if !reflect.DeepEqual(grantsAfter, grantsBefore) {
		t.Error("the stale hint changed the token's effective grants")
	}
	statusAfter, err := env.core.Status("perearst24")
	if err != nil || statusAfter.State != tara.StateConnected || statusAfter.Principal == nil {
		t.Error("the stale hint disconnected or replaced the session")
	} else {
		if statusAfter.Principal.ID != principalID {
			t.Error("the stale hint changed the principal")
		}
		if !statusAfter.ExpiresAt.Equal(statusBefore.ExpiresAt) {
			t.Error("the stale hint changed the session expiry")
		}
	}
	for _, rec := range env.f.Requests() {
		if rec.Method != http.MethodGet {
			t.Errorf("the hint flow sent a non-GET portal request %s", rec.Path)
		}
		switch rec.Path {
		case configPath, clinicsPath, contactTypesPath:
		default:
			t.Errorf("the hint flow sent an undeclared portal request %s", rec.Path)
		}
	}
}

// TestPublicAliasAdvisoryOnly checks that a public clinic and practice name
// alias is advisory only: without a verified host or practice registration the
// route stays unmatched, no hint is produced, and no patient or grant appears.
func TestPublicAliasAdvisoryOnly(t *testing.T) {
	t.Run("without verified host or practice number the route stays unmatched", func(t *testing.T) {
		idx, err := tara.NewPlatformIndex(map[string]tara.PlatformClaims{
			"perearst24": Plugin().Manifest().Policy.Platforms,
		})
		if err != nil {
			t.Fatalf("NewPlatformIndex returned an error with code %q", tara.CodeOf(err))
		}
		if gotService, gotBy := idx.Match("alias-clinic.example", clinicPracticeReg); gotService != "" || gotBy != "none" {
			t.Errorf("Match on an unverified alias host = (%q, %q), want unmatched", gotService, gotBy)
		}

		env := newClinicCareEnv(t, "alias-clinic.example", clinicPracticeReg)
		before := clinicCareCurrent(t, env)
		crosswalk := clinicPracticeCrosswalk{clinicAliasID: clinicPracticeReg}
		env.f.SetClinicsBody(syntheticClinicsBody(t,
			clinicRowSpec{ID: clinicAliasID, Name: clinicSyntheticPracticeName, Open: true, Member: true},
		))
		result, err := env.runClinicsWithCrosswalk(t, crosswalk)
		requireClinicResult(t, "unmatched member call", result, err)
		env.f.SetClinicsBody(syntheticClinicsBody(t,
			clinicRowSpec{ID: clinicAliasID, Name: clinicSyntheticPracticeName, Open: true, Member: false},
		))
		start := len(env.f.Requests())
		result, err = env.runClinicsWithCrosswalk(t, crosswalk)
		requireClinicResult(t, "unmatched former call", result, err)
		requireClinicToolRequests(t, env, "unmatched former call", start)
		requireSameClinicCare(t, "after unmatched alias evidence", clinicCareCurrent(t, env), before)
	})

	t.Run("a public alias name alone cannot hint, identify a patient or grant access", func(t *testing.T) {
		env := newClinicCareEnv(t, platformHostWWW, clinicPracticeReg)
		identitiesBefore, err := env.store.KnownIdentities()
		if err != nil {
			t.Fatalf("KnownIdentities returned an error")
		}
		_, hash, err := tara.NewAgentToken()
		if err != nil {
			t.Fatalf("NewAgentToken returned an error")
		}
		unauthorized, err := env.store.CreateTokenWithAccess("synthetic-alias-token", hash,
			store.Access{MayLogin: true}, env.at, nil)
		if err != nil {
			t.Fatalf("CreateTokenWithAccess returned an error")
		}
		grantsBefore, err := env.store.EffectiveGrants(unauthorized.ID)
		if err != nil {
			t.Fatalf("EffectiveGrants returned an error")
		}
		if len(grantsBefore) != 0 {
			t.Fatalf("the seed token already has %d effective grant(s), want none", len(grantsBefore))
		}
		canBefore, err := env.store.CanLogin(unauthorized.ID, "perearst24", fakeOwnerCode)
		if err != nil {
			t.Fatalf("CanLogin returned an error")
		}
		if canBefore {
			t.Fatal("the seed token could already start a login")
		}
		before := clinicCareCurrent(t, env)
		env.f.SetClinicsBody(syntheticClinicsBody(t,
			clinicRowSpec{ID: clinicAliasID, Name: clinicSyntheticPracticeName, Open: true, Member: true},
		))
		result, err := env.runClinics(t)
		requireClinicResult(t, "alias member call", result, err)
		env.f.SetClinicsBody(syntheticClinicsBody(t,
			clinicRowSpec{ID: clinicAliasID, Name: clinicSyntheticPracticeName, Open: true, Member: false},
		))
		start := len(env.f.Requests())
		result, err = env.runClinics(t)
		requireClinicResult(t, "alias former call", result, err)
		requireClinicToolRequests(t, env, "alias former call", start)
		requireSameClinicCare(t, "after public alias evidence", clinicCareCurrent(t, env), before)
		identitiesAfter, err := env.store.KnownIdentities()
		if err != nil {
			t.Fatalf("KnownIdentities after the alias call returned an error")
		}
		if len(identitiesAfter) != len(identitiesBefore) {
			t.Error("a public alias name created a known identity")
		}
		grantsAfter, err := env.store.EffectiveGrants(unauthorized.ID)
		if err != nil {
			t.Fatalf("EffectiveGrants after the alias call returned an error")
		}
		if !reflect.DeepEqual(grantsAfter, grantsBefore) || len(grantsAfter) != 0 {
			t.Error("the public alias flow granted effective access to an unauthorized token")
		}
		canAfter, err := env.store.CanLogin(unauthorized.ID, "perearst24", fakeOwnerCode)
		if err != nil {
			t.Fatalf("CanLogin after the alias call returned an error")
		}
		if canAfter {
			t.Error("the public alias flow enabled login access for an unauthorized token")
		}
		base := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(syntheticClinicsBody(t, clinicRowSpec{ID: clinicAliasID, Name: clinicSyntheticPracticeName, Open: true, Member: false})),
			parsedOK(fakeClinicsFixture(t, "types")),
		)
		rec := &practiceRecorderClient{contactClient: base}
		reportClinicPractice(&tara.Op{Client: rec, Subject: ownerToolSubject(), Principal: ownerToolSubject()},
			[]portalClinic{{ID: clinicAliasID, Name: clinicSyntheticPracticeName, Open: true, Member: false}}, measuredClinicPractices())
		if len(rec.reports) != 1 {
			t.Fatalf("production alias evidence reported %d value(s), want exactly the local former observation", len(rec.reports))
		}
		if rec.reports[0].PracticeReg != "" || rec.reports[0].Membership != "former" || rec.reports[0].LocalPractice != strconv.FormatInt(clinicAliasID, 10) {
			t.Error("a public alias name produced a verified practice registration or different membership")
		}
		if len(measuredClinicPractices()) != 0 {
			t.Error("the production crosswalk holds an unmeasured mapping")
		}
		reqs := env.f.Requests()
		for _, rec := range reqs {
			if rec.Path == clinicsPath {
				query, qerr := url.ParseQuery(rec.RawQuery)
				if qerr != nil || query.Get("personId") != strconv.Itoa(fakeOwnerPersonID) {
					t.Error("the clinics request did not use the verified personId")
				}
			}
			for _, forbidden := range []string{"/api/persons", "/api/prm/clinic", "/api/login/extend"} {
				if rec.Path == forbidden || strings.HasPrefix(rec.Path, forbidden+"/") {
					t.Errorf("the alias flow sent a forbidden portal request %s", rec.Path)
				}
			}
		}
	})
}

// sendEnv is one real core and store over the local fake portal with a
// seeded perearst24 owner session, used to exercise send_message through the
// real router, grants and audit rows.
type sendEnv struct {
	f     *fakePortal
	clock *fakeportal.FakeClock
	svc   *Service
	core  *tara.Core
	st    *store.Store
}

func newSendEnv(t *testing.T) *sendEnv {
	t.Helper()
	f := newFakePortal(t)
	clock := fakeportal.NewFakeClock(time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC))
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("store.Open returned an error")
	}
	t.Cleanup(func() { _ = st.Close() })
	now := clock.Now().Unix()
	if err := st.SetServiceEnabled("perearst24", true, nil); err != nil {
		t.Fatalf("enabling perearst24 failed")
	}
	cert, xauth := f.SeedSession(fakeOwnerCode)
	if err := st.SaveLogin(store.Principal{ID: fakeOwnerCode, Name: "Synthetic Owner"}, store.Session{
		Service:   "perearst24",
		UserAgent: tara.DefaultUserAgent,
		Cookies: []store.Cookie{
			{Issuer: fakePortalOrigin, Name: certCookie, Value: cert, Domain: platformHostWWW, HostOnly: true, Path: "/api", Secure: true, HTTPOnly: true, Expires: now + 3600},
			{Issuer: fakePortalOrigin, Name: xauthCookie, Value: xauth, Domain: platformHostWWW, HostOnly: true, Path: "/api", Secure: true, HTTPOnly: true, Expires: now + 3600},
		},
		ExpiresAt:   now + 3600,
		RefreshedAt: now,
		CreatedAt:   now,
		Binding:     bindingKey,
		AuthAt:      now,
		LoginPerson: true,
	}); err != nil {
		t.Fatalf("seeding the perearst24 session failed")
	}
	if err := st.ReplaceActors("perearst24", fakeOwnerCode, []store.ActorRow{{
		ID: fakeOwnerCode, Name: "Synthetic Owner", Kind: "person",
		Relation: "SELF", Switchable: "yes", CheckedAt: now,
	}}); err != nil {
		t.Fatalf("seeding the perearst24 actor cache failed")
	}
	svc := Plugin().(*Service)
	core, err := tara.New(tara.Options{
		Store:     st,
		Services:  []tara.Service{svc},
		Clock:     clock,
		Transport: f.Transport(),
		Policies:  map[string]tara.Policy{"perearst24": svc.Manifest().Policy},
	})
	if err != nil {
		t.Fatalf("tara.New returned an error with code %q", tara.CodeOf(err))
	}
	if err := core.Start(); err != nil {
		t.Fatalf("Start returned an error with code %q", tara.CodeOf(err))
	}
	t.Cleanup(core.Close)
	fakeportal.Eventually(t, func() bool {
		status, serr := core.Status("perearst24")
		return serr == nil && status.State == tara.StateConnected
	})
	return &sendEnv{f: f, clock: clock, svc: svc, core: core, st: st}
}

// TestSendGrantAudit checks the one named write through the real router with
// real grants and audit rows: an unrestricted read grant and a sibling tool
// grant dispatch nothing, the matching named write dispatches exactly one
// info POST with the exact body, and no audit row, log or response repeats the
// synthetic body marker.
func TestSendGrantAudit(t *testing.T) {
	env := newSendEnv(t)
	const marker = "SYNTHETIC-BODY-MARKER-SEND-7f3a"
	args := `{"conversation_id":"5003","text":"` + marker + `"}`
	writecheck.Check(t, writecheck.Case{
		Plugin:        env.svc,
		Broker:        env.core,
		Store:         env.st,
		Clock:         env.clock,
		PrincipalID:   fakeOwnerCode,
		Tool:          "send_message",
		OtherTool:     "conversation",
		Args:          args,
		Outcome:       "ok",
		Marker:        marker,
		Mutations:     env.f.writeAttempts,
		WantMutations: 1,
	})

	writes := env.f.sendWriteRequests()
	if len(writes) != 1 {
		t.Fatalf("the named write sent %d write attempt(s), want exactly one", len(writes))
	}
	write := writes[0]
	if write.Method != http.MethodPost {
		t.Errorf("write method = %q, want POST", write.Method)
	}
	if want := contactsPath + "/5003/info"; write.Path != want {
		t.Errorf("write path = %q, want the exact info route", write.Path)
	}
	wantBody := `{"infoText":"` + marker + `","infoFileIds":[]}`
	if string(write.Body) != wantBody {
		t.Error("write body is not the exact infoText and empty infoFileIds body")
	}
	if write.Origin != env.f.Origin() {
		t.Error("write request did not carry the configured portal origin")
	}
	if got := write.Header.Get("Accept"); got != acceptJSON {
		t.Errorf("write Accept = %q, want %q", got, acceptJSON)
	}
	if got := write.Header.Get("Content-Type"); got != contentTypeJSON {
		t.Errorf("write Content-Type = %q, want %q", got, contentTypeJSON)
	}
	for _, rec := range env.f.Requests() {
		if rec.Method == http.MethodPost {
			if rec.Path != write.Path {
				t.Errorf("an unexpected POST reached %q", rec.Path)
			}
		}
	}
	rows, err := env.st.AuditList(0, 20)
	if err != nil {
		t.Fatal("the audit rows could not be read")
	}
	if len(rows) != 3 {
		t.Fatalf("audit rows = %d, want two denied rows and one authorized call", len(rows))
	}
	if rows[0].Kind != "call" || rows[0].Tool != "send_message" || rows[0].Outcome != "ok" {
		t.Error("the newest audit row is not the finished authorized send_message call")
	}
	for _, row := range rows {
		for _, field := range []string{row.Kind, row.Agent, row.Service, row.Tool, row.RequestedActor, row.VerifiedActor, row.Outcome} {
			if strings.Contains(field, marker) {
				t.Error("an audit field contains the synthetic body marker")
				break
			}
		}
	}
}

// TestAnswerGrantAudit checks the answer_question write through the real
// router with real grants and audit rows: an unrestricted read grant and a
// sibling write tool grant dispatch nothing, the matching named write
// dispatches exactly one completion POST with the exact body and path, and no
// audit row, log or response repeats the synthetic body marker.
func TestAnswerGrantAudit(t *testing.T) {
	env := newSendEnv(t)
	const marker = "SYNTHETIC-BODY-MARKER-ANSWER-7f3a"
	args := `{"conversation_id":"5002","action_id":"6004","text":"` + marker + `"}`
	writecheck.Check(t, writecheck.Case{
		Plugin:      env.svc,
		Broker:      env.core,
		Store:       env.st,
		Clock:       env.clock,
		PrincipalID: fakeOwnerCode,
		Tool:        "answer_question",
		OtherTool:   "send_message",
		Args:        args,
		Outcome:     "ok",
		Marker:      marker,
		Mutations: func() int {
			return env.f.answerAttempts() + env.f.writeAttempts()
		},
		WantMutations: 1,
	})

	writes := env.f.answerWriteRequests()
	if len(writes) != 1 {
		t.Fatalf("the named write sent %d completion attempt(s), want exactly one", len(writes))
	}
	write := writes[0]
	if write.Method != http.MethodPost {
		t.Errorf("write method = %q, want POST", write.Method)
	}
	if want := "/api/prm/patient/actions/6004/inquiry/complete"; write.Path != want {
		t.Errorf("write path = %q, want the exact completion route", write.Path)
	}
	wantBody := `{"answer":"` + marker + `","answerFileIds":[]}`
	if string(write.Body) != wantBody {
		t.Error("write body is not the exact answer and empty answerFileIds body")
	}
	if write.Origin != env.f.Origin() {
		t.Error("write request did not carry the configured portal origin")
	}
	if got := write.Header.Get("Accept"); got != acceptJSON {
		t.Errorf("write Accept = %q, want %q", got, acceptJSON)
	}
	if got := write.Header.Get("Content-Type"); got != contentTypeJSON {
		t.Errorf("write Content-Type = %q, want %q", got, contentTypeJSON)
	}
	for _, rec := range env.f.Requests() {
		if rec.Method == http.MethodPost && rec.Path != write.Path {
			t.Errorf("an unexpected POST reached %q", rec.Path)
		}
	}
	rows, err := env.st.AuditList(0, 20)
	if err != nil {
		t.Fatal("the audit rows could not be read")
	}
	if len(rows) != 3 {
		t.Fatalf("audit rows = %d, want two denied rows and one authorized call", len(rows))
	}
	if rows[0].Kind != "call" || rows[0].Tool != "answer_question" || rows[0].Outcome != "ok" {
		t.Error("the newest audit row is not the finished authorized answer_question call")
	}
	for _, row := range rows {
		for _, field := range []string{row.Kind, row.Agent, row.Service, row.Tool, row.RequestedActor, row.VerifiedActor, row.Outcome} {
			if strings.Contains(field, marker) {
				t.Error("an audit field contains the synthetic body marker")
				break
			}
		}
	}
}

// TestFallbackGrantAudit checks the new_conversation write through the real
// router with real grants and audit rows: an unrestricted read grant and a
// sibling write tool grant dispatch nothing, the matching named write
// dispatches exactly one fallback POST with the exact body and path, and no
// audit row, log or response repeats the synthetic body marker.
func TestFallbackGrantAudit(t *testing.T) {
	env := newSendEnv(t)
	const marker = "SYNTHETIC-BODY-MARKER-NEW-7f3a"
	args := `{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":"` + marker + `"}`
	writecheck.Check(t, writecheck.Case{
		Plugin:        env.svc,
		Broker:        env.core,
		Store:         env.st,
		Clock:         env.clock,
		PrincipalID:   fakeOwnerCode,
		Tool:          "new_conversation",
		OtherTool:     "send_message",
		Args:          args,
		Outcome:       "ok",
		Marker:        marker,
		Mutations:     env.f.fallbackAttempts,
		WantMutations: 1,
	})

	writes := env.f.fallbackWriteRequests()
	if len(writes) != 1 {
		t.Fatalf("the named write sent %d fallback attempt(s), want exactly one", len(writes))
	}
	write := writes[0]
	if write.Method != http.MethodPost {
		t.Errorf("write method = %q, want POST", write.Method)
	}
	if want := contactsPath + "/fallback"; write.Path != want {
		t.Errorf("write path = %q, want the exact fallback route", write.Path)
	}
	wantBody := `{"eContactType":"OTHER_PROBLEM","patientPersonId":800002,"clinicId":7001,"text":"` + marker + `","fileIds":[],"aiQuestionnaireId":null,"sickLeaveType":null}`
	if string(write.Body) != wantBody {
		t.Error("write body is not the exact fallback shape with fresh personId, empty fileIds and both nulls")
	}
	if write.Origin != env.f.Origin() {
		t.Error("write request did not carry the configured portal origin")
	}
	if got := write.Header.Get("Accept"); got != acceptJSON {
		t.Errorf("write Accept = %q, want %q", got, acceptJSON)
	}
	if got := write.Header.Get("Content-Type"); got != contentTypeJSON {
		t.Errorf("write Content-Type = %q, want %q", got, contentTypeJSON)
	}
	for _, rec := range env.f.Requests() {
		if rec.Method == http.MethodPost && rec.Path != write.Path {
			t.Errorf("an unexpected POST reached %q", rec.Path)
		}
		if strings.Contains(rec.Path+rec.RawQuery, "questionnaire") {
			t.Error("the fallback write called an AI questionnaire route")
		}
	}
	rows, err := env.st.AuditList(0, 20)
	if err != nil {
		t.Fatal("the audit rows could not be read")
	}
	if len(rows) != 3 {
		t.Fatalf("audit rows = %d, want two denied rows and one authorized call", len(rows))
	}
	if rows[0].Kind != "call" || rows[0].Tool != "new_conversation" || rows[0].Outcome != "ok" {
		t.Error("the newest audit row is not the finished authorized new_conversation call")
	}
	for _, row := range rows {
		for _, field := range []string{row.Kind, row.Agent, row.Service, row.Tool, row.RequestedActor, row.VerifiedActor, row.Outcome} {
			if strings.Contains(field, marker) {
				t.Error("an audit field contains the synthetic body marker")
				break
			}
		}
	}
}

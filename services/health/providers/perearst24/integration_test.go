package perearst24

import (
	"context"
	"encoding/json"
	"errors"
	"html"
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
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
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
	configCalls int
	starts      int
	statusCalls int
	approved    bool
	secret      string
}

// fakeDokobit is the synthetic headless Dokobit host of the E22-T1 addendum:
// only the three declared templated routes on the exact id.dokobit.com origin.
// It publishes the four-digit control code 0439 verbatim and returns waiting
// on the first status poll and ok with the approved secret on the next one.
type fakeDokobit struct {
	t testing.TB

	mu       sync.Mutex
	requests []dokobitFakeRequest
	attempts map[string]*dokobitFakeAttempt
	order    []string
}

func newFakeDokobit(t testing.TB) *fakeDokobit {
	t.Helper()
	return &fakeDokobit{t: t, attempts: make(map[string]*dokobitFakeAttempt)}
}

func (d *fakeDokobit) attemptLocked(token string) *dokobitFakeAttempt {
	a := d.attempts[token]
	if a == nil {
		a = &dokobitFakeAttempt{}
		d.attempts[token] = a
		d.order = append(d.order, token)
	}
	return a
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
		return fakeResponseWithType(r, http.StatusOK, "text/html; charset=utf-8", []byte(perearst24DokobitHTML(token)))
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
		}
	}
	return fakeResponse(r, http.StatusNotFound, nil)
}

func perearst24DokobitHTML(token string) string {
	methods := `["mobile","smartid","smartcard"]`
	form := `{"fields":{"codeSmartid":{},"countrySmartid":{"value":"ee"}},` +
		`"method":"POST","action":"/api/authentication/` + token + `/smartid"}`
	return `<div id="dokobit-identity-config"` +
		` data-supported-methods="` + html.EscapeString(methods) + `"` +
		` data-smart-id-form="` + html.EscapeString(form) + `"` +
		` data-smart-id-status-url="` + html.EscapeString(`/api/authentication/`+token+`/smartid/status`) + `"` +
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

package tara

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

const (
	csrfCookieName   = "XSRF-TOKEN"
	csrfHeaderName   = "X-XSRF-TOKEN"
	csrfTestValue    = "SYNTHETIC-XSRF-VALUE-0001"
	csrfRenewedValue = "SYNTHETIC-XSRF-VALUE-0002"
	csrfRestartValue = "SYNTHETIC-XSRF-VALUE-0003"
	csrfLogValue     = "0123456789abcdef-ABC"
)

// csrfService is the test service with a named write endpoint and a movable
// origin, so that the CSRF rules can be checked on the same fake portal.
type csrfService struct {
	*testService
	mu     sync.Mutex
	origin string
}

func (s *csrfService) Origin() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.origin != "" {
		return s.origin
	}
	return s.testService.Origin()
}

func (s *csrfService) setOrigin(origin string) {
	s.mu.Lock()
	s.origin = origin
	s.mu.Unlock()
}

func (s *csrfService) Endpoints() []Endpoint {
	endpoints := s.testService.Endpoints()
	return append(endpoints,
		Endpoint{Name: "save", Method: "PUT", Path: "/api/save", StateChanging: true, AgentWriteTool: "writer"},
	)
}

func csrfPolicyFor(t *testing.T, def Service) Policy {
	t.Helper()
	binding, ok := testGovssoBinding(def, true)
	if !ok {
		t.Fatal("the test service has no GovSSO binding")
	}
	return Policy{
		Login:   LoginPlan{Bindings: []authn.Binding{binding}},
		Session: SessionPolicy{Mode: Renew, Margin: RefreshMargin},
		Cookies: []CookieRule{{Name: "__Host-SESSION", Path: "/", Required: true}},
		CSRF:    CSRFPolicy{Cookie: csrfCookieName, Header: csrfHeaderName},
	}
}

func startCSRFCore(t *testing.T, st *store.Store, p *fakeportal.Portal, def Service, policy Policy, mutate ...func(*Options)) *Core {
	t.Helper()
	opts := testCoreOptions(st, p, def)
	opts.Policies = map[string]Policy{def.Name(): policy}
	for _, fn := range mutate {
		fn(&opts)
	}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		c.Close()
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	return c
}

func csrfCookie(value string, expires time.Time) store.Cookie {
	return store.Cookie{
		Issuer: "https://portal.test", Name: csrfCookieName, Value: value,
		Domain: "portal.test", HostOnly: true, Path: "/", Secure: true,
		Expires: expires.Unix(),
	}
}

func sessionCookie(p *fakeportal.Portal, value string, expires time.Time) store.Cookie {
	return store.Cookie{
		Name: "__Host-SESSION", Value: value, Domain: "portal.test", HostOnly: true,
		Path: "/", Secure: true, HTTPOnly: true, Expires: expires.Unix(),
	}
}

func adoptCSRFSession(t *testing.T, c *Core, p *fakeportal.Portal, csrfValues ...string) {
	t.Helper()
	p.AddPerson(testPrincipalID, runPrincipalName)
	now := p.Clock.Now()
	expires := now.Add(48 * time.Hour)
	cookies := []store.Cookie{sessionCookie(p, p.NewSession(testPrincipalID), expires)}
	for _, value := range csrfValues {
		cookies = append(cookies, csrfCookie(value, expires))
	}
	err := c.adoptSession(runService, wantPrincipal, store.Session{
		Service: runService, UserAgent: DefaultUserAgent, Cookies: cookies,
		ExpiresAt: now.Add(refreshTTL).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
	})
	if err != nil {
		t.Fatalf("adopting the CSRF test session returned an error: %v", err)
	}
}

func currentSession(t *testing.T, s *svc) *session {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sess == nil {
		t.Fatal("the service has no live session")
	}
	return s.sess
}

func csrfHeaderValues(header http.Header) []string {
	var out []string
	for name, values := range header {
		if strings.EqualFold(name, csrfHeaderName) {
			out = append(out, values...)
		}
	}
	return out
}

func requireCSRFHeader(t *testing.T, rec fakeportal.Recorded, want, what string) {
	t.Helper()
	got := csrfHeaderValues(rec.Header)
	if len(got) != 1 || got[0] != want {
		t.Fatalf("%s carried %d CSRF header value(s), want exactly the declared cookie value", what, len(got))
	}
}

func requireNoCSRFHeader(t *testing.T, rec fakeportal.Recorded, what string) {
	t.Helper()
	if got := csrfHeaderValues(rec.Header); len(got) != 0 {
		t.Fatalf("%s carried %d CSRF header value(s), want none", what, len(got))
	}
}

func cookieContains(header http.Header, want string) bool {
	return strings.Contains(header.Get("Cookie"), want)
}

func writeClientFor(sess *session, def Service) *client {
	return &client{
		sess: sess, def: def, agent: true, toolName: "writer", toolWrite: true,
		closed: &atomic.Bool{},
	}
}

func serviceClientFor(sess *session, def Service) *client {
	return &client{sess: sess, def: def}
}

func lastRequestTo(p *fakeportal.Portal, method, path string) (fakeportal.Recorded, bool) {
	var found fakeportal.Recorded
	ok := false
	for _, rec := range p.Requests() {
		if rec.Method == method && rec.Path == path {
			found, ok = rec, true
		}
	}
	return found, ok
}

func runCSRFWrite(t *testing.T, c *Core, capture **Response) error {
	t.Helper()
	_, _, err := c.Run(context.Background(), runService, "", RunHooks{ToolName: "writer", Write: true},
		func(ctx context.Context, op *Op) (any, error) {
			resp, derr := op.Client.Do(ctx, Request{Endpoint: "save", Body: []byte(`{}`)})
			if capture != nil {
				*capture = resp
			}
			if derr != nil {
				return nil, derr
			}
			return resp.Status, nil
		})
	return err
}

func runCSRFRead(t *testing.T, c *Core, capture **Response) error {
	t.Helper()
	_, _, err := c.Run(context.Background(), runService, "", RunHooks{ToolName: "reader"},
		func(ctx context.Context, op *Op) (any, error) {
			resp, derr := op.Client.Do(ctx, Request{
				Endpoint: "data",
				Header:   http.Header{"x-upp-personal-code": []string{op.Subject.ID}},
			})
			if capture != nil {
				*capture = resp
			}
			if derr != nil {
				return nil, derr
			}
			return resp.Status, nil
		})
	return err
}

// TestCSRFPolicyValidation checks the optional declaration and its boundaries.
func TestCSRFPolicyValidation(t *testing.T) {
	withCSRF := func(mut func(*Policy)) error {
		p := goodPolicy()
		p.CSRF = CSRFPolicy{Cookie: csrfCookieName, Header: csrfHeaderName}
		if mut != nil {
			mut(&p)
		}
		return ValidatePolicy(p, policyOrigin)
	}
	if err := withCSRF(nil); err != nil {
		t.Fatalf("a valid CSRF declaration failed validation: %v", err)
	}
	if err := withCSRF(func(p *Policy) {
		p.Cookies = append(p.Cookies, CookieRule{Name: csrfCookieName, Path: "/portal"})
	}); err != nil {
		t.Fatalf("a valid explicit optional CSRF cookie rule failed validation: %v", err)
	}

	cases := []struct {
		name string
		mut  func(*Policy)
		want string
	}{
		{"cookie only", func(p *Policy) { p.CSRF.Header = "" }, "csrf rule needs a cookie name and a header name"},
		{"header only", func(p *Policy) { p.CSRF.Cookie = "" }, "csrf rule needs a cookie name and a header name"},
		{"bad cookie name", func(p *Policy) { p.CSRF.Cookie = "XSRF TOKEN" }, "csrf rule has no usable cookie name"},
		{"bad header name", func(p *Policy) { p.CSRF.Header = "X XSRF" }, "csrf header is not usable"},
		{"reserved header", func(p *Policy) { p.CSRF.Header = "User-Agent" }, "csrf header is not usable"},
		{"plugin subject header", func(p *Policy) { p.CSRF.Header = "x-upp-personal-code" }, "csrf header is not usable"},
		{"landing header collision", func(p *Policy) {
			p.Landing = testLandingRule()
			p.CSRF.Header = "tabId"
		}, "csrf header collides with the landing header"},
		{"constant header collision", func(p *Policy) {
			p.ConstantHeaders = []ConstantHeader{{Name: CurrentLanguageName, Value: CurrentLanguageET}}
			p.CSRF.Header = CurrentLanguageName
		}, "csrf header collides with a constant header"},
		{"required csrf cookie", func(p *Policy) {
			p.Cookies = append(p.Cookies, CookieRule{Name: csrfCookieName, Path: "/", Required: true})
		}, "csrf cookie must be optional"},
		{"duplicate csrf cookie rules", func(p *Policy) {
			p.Cookies = append(p.Cookies,
				CookieRule{Name: csrfCookieName, Path: "/"},
				CookieRule{Name: csrfCookieName, Path: "/portal"},
			)
		}, "csrf cookie is declared more than once"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := withCSRF(tc.mut)
			if err == nil {
				t.Fatalf("ValidatePolicy returned no error, want one mentioning %q", tc.want)
			}
			if CodeOf(err) != CodeBadRequest {
				t.Fatalf("code = %q, want %q", CodeOf(err), CodeBadRequest)
			}
			if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.want)) {
				t.Fatalf("error = %q, want it to mention %q", err, tc.want)
			}
		})
	}
}

// TestCSRFHeaderOnlyOnNamedWrites checks that the core fills the header on an
// AgentWriteTool endpoint and on nothing else: not reads, not state-changing
// renewal GETs, and not service-mode operations. A portal with no CSRF
// declaration gets no header.
func TestCSRFHeaderOnlyOnNamedWrites(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	def := &csrfService{testService: newTestService(p)}
	policy := csrfPolicyFor(t, def)
	c := startCSRFCore(t, st, p, def, policy)
	adoptCSRFSession(t, c, p, csrfTestValue)
	sess := currentSession(t, testSvc(t, c))
	p.ResetRequests()

	service := serviceClientFor(sess, def)
	resp, err := service.Do(context.Background(), Request{
		Endpoint: "data", Header: http.Header{"x-upp-personal-code": []string{testPrincipalID}},
	})
	if err != nil || resp == nil || resp.Status != http.StatusOK {
		t.Fatal("the read operation failed")
	}
	readRec, ok := lastRequestTo(p, http.MethodGet, "/api/data")
	if !ok {
		t.Fatal("the read request was not recorded")
	}
	requireNoCSRFHeader(t, readRec, "a read")
	if !cookieContains(readRec.Header, csrfCookieName+"="+csrfTestValue) {
		t.Fatal("the read request did not carry the CSRF cookie")
	}

	resp, err = service.Do(context.Background(), Request{Endpoint: "refresh"})
	if err != nil || resp == nil || resp.Status != http.StatusOK {
		t.Fatal("the state-changing renewal GET failed")
	}
	refreshRec, ok := lastRequestTo(p, http.MethodGet, "/sso/refresh")
	if !ok {
		t.Fatal("the renewal request was not recorded")
	}
	requireNoCSRFHeader(t, refreshRec, "a state-changing renewal GET")

	p.FailNext("PUT", "/api/save", http.StatusOK, `{"ok":true}`)
	write := writeClientFor(sess, def)
	resp, err = write.Do(context.Background(), Request{Endpoint: "save", Body: []byte(`{}`)})
	if err != nil || resp == nil || resp.Status != http.StatusOK {
		t.Fatal("the named write failed")
	}
	writeRec, ok := lastRequestTo(p, http.MethodPut, "/api/save")
	if !ok {
		t.Fatal("the named write request was not recorded")
	}
	requireCSRFHeader(t, writeRec, csrfTestValue, "a named write")
	if !cookieContains(writeRec.Header, csrfCookieName+"="+csrfTestValue) {
		t.Fatal("the named write did not carry the CSRF cookie in the same snapshot")
	}

	// A portal with no CSRF declaration keeps its previous behavior even when
	// it stores a cookie with the same name.
	plain := csrfPolicyFor(t, def)
	plain.CSRF = CSRFPolicy{}
	plain.Cookies = append(plain.Cookies, CookieRule{Name: csrfCookieName, Path: "/"})
	p2 := fakeportal.New(t)
	st2 := testStore(t)
	def2 := &csrfService{testService: newTestService(p2)}
	c2 := startCSRFCore(t, st2, p2, def2, plain)
	adoptCSRFSession(t, c2, p2, csrfTestValue)
	sess2 := currentSession(t, testSvc(t, c2))
	p2.ResetRequests()
	p2.FailNext("PUT", "/api/save", http.StatusOK, `{"ok":true}`)
	plainWrite := writeClientFor(sess2, def2)
	if _, err := plainWrite.Do(context.Background(), Request{Endpoint: "save", Body: []byte(`{}`)}); err != nil {
		t.Fatalf("the undeclared write failed: %v", err)
	}
	rec2, ok := lastRequestTo(p2, http.MethodPut, "/api/save")
	if !ok {
		t.Fatal("the undeclared write was not recorded")
	}
	requireNoCSRFHeader(t, rec2, "a portal declaring no CSRF header")
}

// TestCSRFPluginCannotSetOrOverrideHeader checks that plugin-supplied CSRF
// headers are refused before dispatch and cannot replace the core's value.
func TestCSRFPluginCannotSetOrOverrideHeader(t *testing.T) {
	// Even a header name the base allowlist accepts on one endpoint is refused
	// when the policy declares it as the core-owned CSRF header.
	endpoints := []Endpoint{{
		Name: "data_systems", Method: "GET", Path: "/andmejalgija/api/v1/data-systems", AgentReadable: true,
	}}
	_, _, err := CheckAuthorizedForPolicy(endpoints, Authority{Agent: true},
		Request{Endpoint: "data_systems", Header: http.Header{"X-Correlation-Id": []string{"caller"}}},
		Policy{CSRF: CSRFPolicy{Cookie: csrfCookieName, Header: "X-Correlation-Id"}})
	if err == nil || err.Error() != "bad_request: header not allowed" {
		t.Fatalf("CheckAuthorizedForPolicy accepted a plugin CSRF header: %v", err)
	}

	p := fakeportal.New(t)
	st := testStore(t)
	def := &csrfService{testService: newTestService(p)}
	c := startCSRFCore(t, st, p, def, csrfPolicyFor(t, def))
	adoptCSRFSession(t, c, p, csrfTestValue)
	sess := currentSession(t, testSvc(t, c))
	p.ResetRequests()

	write := writeClientFor(sess, def)
	for _, headerName := range []string{csrfHeaderName, "x-xsrf-token", "X-Xsrf-ToKeN"} {
		_, err := write.Do(context.Background(), Request{
			Endpoint: "save",
			Header:   http.Header{headerName: []string{"attacker"}},
			Body:     []byte(`{}`),
		})
		if err == nil || err.Error() != "bad_request: header not allowed" {
			t.Fatalf("the write accepted a plugin header spelled %q: %v", headerName, err)
		}
	}
	if got := len(p.Requests()); got != 0 {
		t.Fatalf("refused plugin headers sent %d request(s), want 0", got)
	}

	p.FailNext("PUT", "/api/save", http.StatusOK, `{"ok":true}`)
	if _, err := write.Do(context.Background(), Request{Endpoint: "save", Body: []byte(`{}`)}); err != nil {
		t.Fatalf("a legitimate write after the refusals returned an error: %v", err)
	}
	rec, ok := lastRequestTo(p, http.MethodPut, "/api/save")
	if !ok {
		t.Fatal("the legitimate write was not recorded")
	}
	requireCSRFHeader(t, rec, csrfTestValue, "the legitimate write")
}

// TestCSRFMissingCookieRefusesWriteBeforeSend checks the fixed refusal and
// that no portal request is made for the write.
func TestCSRFMissingCookieRefusesWriteBeforeSend(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	def := &csrfService{testService: newTestService(p)}
	c := startCSRFCore(t, st, p, def, csrfPolicyFor(t, def))
	adoptCSRFSession(t, c, p)
	sess := currentSession(t, testSvc(t, c))
	p.ResetRequests()

	write := writeClientFor(sess, def)
	resp, err := write.Do(context.Background(), Request{Endpoint: "save", Body: []byte(`{}`)})
	if resp != nil {
		t.Fatalf("a write without the CSRF cookie returned a response with status %d", resp.Status)
	}
	if CodeOf(err) != CodeNotConnected || err.Error() != "not_connected: "+CSRFMissingMessage {
		t.Fatalf("write without CSRF cookie gave %v, want the fixed not_connected refusal", err)
	}
	if got := len(p.Requests()); got != 0 {
		t.Fatalf("the refused write sent %d portal request(s), want 0", got)
	}

	// Through an operation the refusal is preserved by error shaping, and the
	// session stays usable for reads.
	if err := runCSRFWrite(t, c, nil); err == nil || err.Error() != "not_connected: "+CSRFMissingMessage {
		t.Fatalf("the operation write without CSRF cookie gave %v, want the fixed refusal", err)
	}
	if got := countRequests(p, http.MethodPut, "/api/save"); got != 0 {
		t.Fatalf("a write without the CSRF cookie reached the portal %d time(s), want 0", got)
	}
	p.SetData("/api/data", testPrincipalID, `{"ok":true}`)
	if err := runCSRFRead(t, c, nil); err != nil {
		t.Fatalf("a read after the refused write returned an error: %v", err)
	}
}

// TestCSRFLoginOptionalCookie checks that a login without the cookie succeeds
// and stores no CSRF cookie, while a cookie set during login is kept and used.
func TestCSRFLoginOptionalCookie(t *testing.T) {
	t.Run("without cookie", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		st := testStore(t)
		def := &csrfService{testService: newTestService(p)}
		c := startCSRFCore(t, st, p, def, csrfPolicyFor(t, def))
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("Enable returned an error: %v", err)
		}
		completeLogin(t, c, p, testPrincipalID)
		for _, rec := range p.Requests() {
			requireNoCSRFHeader(t, rec, "a login request")
		}
		row, err := st.LoadSession(runService)
		if err != nil {
			t.Fatalf("LoadSession returned an error: %v", err)
		}
		for _, ck := range row.Cookies {
			if ck.Name == csrfCookieName {
				t.Fatal("the login stored a CSRF cookie the portal never set")
			}
		}
		p.SetData("/api/data", testPrincipalID, `{"ok":true}`)
		if err := runCSRFRead(t, c, nil); err != nil {
			t.Fatalf("a read after a cookie-free login returned an error: %v", err)
		}
		if err := runCSRFWrite(t, c, nil); err == nil || err.Error() != "not_connected: "+CSRFMissingMessage {
			t.Fatalf("the write after a cookie-free login gave %v, want the fixed refusal", err)
		}
	})

	t.Run("cookie captured at login", func(t *testing.T) {
		p := fakeportal.New(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		st := testStore(t)
		def := &csrfService{testService: newTestService(p)}
		c := startCSRFCore(t, st, p, def, csrfPolicyFor(t, def))
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("Enable returned an error: %v", err)
		}
		p.SetCookieNext(http.MethodGet, "/api/auth/current-user", &http.Cookie{
			Name: csrfCookieName, Value: csrfTestValue, Path: "/", Secure: true,
		})
		completeLogin(t, c, p, testPrincipalID)
		for _, rec := range p.Requests() {
			requireNoCSRFHeader(t, rec, "a login request")
		}
		row, err := st.LoadSession(runService)
		if err != nil {
			t.Fatalf("LoadSession returned an error: %v", err)
		}
		found := false
		for _, ck := range row.Cookies {
			if ck.Name == csrfCookieName && ck.Value == csrfTestValue {
				found = true
			}
		}
		if !found {
			t.Fatal("the login did not persist the optional CSRF cookie")
		}
		p.FailNext("PUT", "/api/save", http.StatusOK, `{"ok":true}`)
		if err := runCSRFWrite(t, c, nil); err != nil {
			t.Fatalf("the write after a login with a CSRF cookie returned an error: %v", err)
		}
		rec, ok := lastRequestTo(p, http.MethodPut, "/api/save")
		if !ok {
			t.Fatal("the write was not recorded")
		}
		requireCSRFHeader(t, rec, csrfTestValue, "the write after login")
	})
}

// TestCSRFRecoveryWithoutCookieReadsRenewsAndRefusesWrite checks a saved
// session without the optional cookie: recovery, reads and a successful
// renewal work, and only the write is refused.
func TestCSRFRecoveryWithoutCookieReadsRenewsAndRefusesWrite(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	now := p.Clock.Now()
	p.AddPerson(testPrincipalID, runPrincipalName)
	if err := st.SetServiceEnabled(runService, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled returned an error: %v", err)
	}
	err := st.SaveLogin(store.Principal{ID: testPrincipalID, Name: runPrincipalName}, store.Session{
		Service: runService, UserAgent: DefaultUserAgent,
		Cookies:     []store.Cookie{sessionCookie(p, p.NewSession(testPrincipalID), now.Add(48*time.Hour))},
		ExpiresAt:   now.Add(refreshTTL).Unix(),
		RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
	})
	if err != nil {
		t.Fatalf("SaveLogin returned an error: %v", err)
	}
	p.ResetRequests()

	def := &csrfService{testService: newTestService(p)}
	c := startCSRFCore(t, st, p, def, csrfPolicyFor(t, def))
	s := testSvc(t, c)
	fakeportal.Eventually(t, func() bool { return stateOf(s) == StateConnected })
	if got := countRequests(p, http.MethodGet, "/sso/token-info"); got != 1 {
		t.Fatalf("recovery made %d session checks, want 1", got)
	}
	for _, rec := range p.Requests() {
		requireNoCSRFHeader(t, rec, "recovery")
	}

	p.SetData("/api/data", testPrincipalID, `{"ok":true}`)
	if err := runCSRFRead(t, c, nil); err != nil {
		t.Fatalf("the read after recovery returned an error: %v", err)
	}
	for _, rec := range p.Requests() {
		if rec.Method == http.MethodGet && rec.Path == "/api/data" {
			requireNoCSRFHeader(t, rec, "a read after recovery")
		}
	}

	// Renewal succeeds without the CSRF cookie; the clock moves first so the
	// portal's new expiry is later than the stored one.
	before := now.Add(refreshTTL)
	p.Clock.Advance(2 * time.Minute)
	s.mu.Lock()
	gen := s.gen
	sess := s.sess
	s.mu.Unlock()
	p.ResetRequests()
	c.refresh(s, sess, gen)
	if got := stateOf(s); got != StateConnected {
		t.Fatalf("a successful renewal left the service in state %q, want %q", got, StateConnected)
	}
	if got := countRequests(p, http.MethodGet, "/sso/refresh"); got != 1 {
		t.Fatalf("renewal made %d refresh requests, want 1", got)
	}
	for _, rec := range p.Requests() {
		requireNoCSRFHeader(t, rec, "a renewal request")
	}
	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if !status.ExpiresAt.After(before) {
		t.Fatal("the successful renewal did not extend the session expiry")
	}

	p.ResetRequests()
	if err := runCSRFWrite(t, c, nil); err == nil || err.Error() != "not_connected: "+CSRFMissingMessage {
		t.Fatalf("the write after a cookie-free renewal gave %v, want the fixed refusal", err)
	}
	if got := countRequests(p, http.MethodPut, "/api/save"); got != 0 {
		t.Fatalf("the refused write reached the portal %d time(s), want 0", got)
	}
	if got := stateOf(s); got != StateConnected {
		t.Fatalf("the refused write left the service in state %q, want %q", got, StateConnected)
	}
}

// TestCSRFValueChangesAfterRenewalAndRestart checks that the header follows a
// rotated cookie value after a renewal and after a restart, from the same
// request snapshot as the Cookie header.
func TestCSRFValueChangesAfterRenewalAndRestart(t *testing.T) {
	p := fakeportal.New(t)
	dir := t.TempDir()
	st, err := store.Open(dir + "/state")
	if err != nil {
		t.Fatalf("store.Open returned an error: %v", err)
	}
	def := &csrfService{testService: newTestService(p)}
	policy := csrfPolicyFor(t, def)
	c := startCSRFCore(t, st, p, def, policy)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("Enable returned an error: %v", err)
	}
	adoptCSRFSession(t, c, p, csrfTestValue)
	s := testSvc(t, c)

	// Renewal rotates the CSRF cookie.
	p.SetCookieNext(http.MethodGet, "/sso/refresh", &http.Cookie{
		Name: csrfCookieName, Value: csrfRenewedValue, Path: "/", Secure: true,
	})
	p.Clock.Advance(time.Minute)
	s.mu.Lock()
	gen := s.gen
	sess := s.sess
	s.mu.Unlock()
	p.ResetRequests()
	c.refresh(s, sess, gen)
	refreshRec, ok := lastRequestTo(p, http.MethodGet, "/sso/refresh")
	if !ok {
		t.Fatal("the renewal request was not recorded")
	}
	requireNoCSRFHeader(t, refreshRec, "a renewal request")
	if !cookieContains(refreshRec.Header, csrfCookieName+"="+csrfTestValue) {
		t.Fatal("the renewal request did not carry the old CSRF cookie")
	}
	row, err := st.LoadSession(runService)
	if err != nil {
		t.Fatalf("LoadSession after renewal: %v", err)
	}
	hasRenewed := false
	for _, ck := range row.Cookies {
		if ck.Name == csrfCookieName && ck.Value == csrfRenewedValue {
			hasRenewed = true
		}
	}
	if !hasRenewed {
		t.Fatal("the renewed CSRF cookie was not persisted")
	}

	p.FailNext("PUT", "/api/save", http.StatusOK, `{"ok":true}`)
	if err := runCSRFWrite(t, c, nil); err != nil {
		t.Fatalf("the write after renewal returned an error: %v", err)
	}
	writeRec, ok := lastRequestTo(p, http.MethodPut, "/api/save")
	if !ok {
		t.Fatal("the write after renewal was not recorded")
	}
	requireCSRFHeader(t, writeRec, csrfRenewedValue, "the write after renewal")
	if !cookieContains(writeRec.Header, csrfCookieName+"="+csrfRenewedValue) {
		t.Fatal("the write did not send the renewed CSRF cookie in the same snapshot")
	}

	// A restart recovers the stored value, and recovery may rotate it again.
	c.Close()
	if err := st.Close(); err != nil {
		t.Fatalf("closing the first store: %v", err)
	}
	st2, err := store.Open(dir + "/state")
	if err != nil {
		t.Fatalf("reopening the store: %v", err)
	}
	t.Cleanup(func() { st2.Close() })
	p.SetCookieNext(http.MethodGet, "/sso/token-info", &http.Cookie{
		Name: csrfCookieName, Value: csrfRestartValue, Path: "/", Secure: true,
	})
	p.ResetRequests()
	c2 := startCSRFCore(t, st2, p, def, policy)
	s2 := testSvc(t, c2)
	fakeportal.Eventually(t, func() bool { return stateOf(s2) == StateConnected })
	tokenRec, ok := lastRequestTo(p, http.MethodGet, "/sso/token-info")
	if !ok {
		t.Fatal("the recovery session check was not recorded")
	}
	requireNoCSRFHeader(t, tokenRec, "a recovery session check")
	fakeportal.Eventually(t, func() bool {
		row, err := st2.LoadSession(runService)
		if err != nil {
			return false
		}
		for _, ck := range row.Cookies {
			if ck.Name == csrfCookieName && ck.Value == csrfRestartValue {
				return true
			}
		}
		return false
	})

	p.FailNext("PUT", "/api/save", http.StatusOK, `{"ok":true}`)
	if err := runCSRFWrite(t, c2, nil); err != nil {
		t.Fatalf("the write after restart returned an error: %v", err)
	}
	restartRec, ok := lastRequestTo(p, http.MethodPut, "/api/save")
	if !ok {
		t.Fatal("the write after restart was not recorded")
	}
	requireCSRFHeader(t, restartRec, csrfRestartValue, "the write after restart")
	if !cookieContains(restartRec.Header, csrfCookieName+"="+csrfRestartValue) {
		t.Fatal("the write after restart did not send the recovered CSRF cookie in the same snapshot")
	}
	if cookieContains(restartRec.Header, csrfRenewedValue) {
		t.Fatal("the write after restart still sent the older CSRF cookie value")
	}
}

// TestCSRFNeverSentToOtherOrigin checks that a changed origin is refused
// before dispatch and that a redirect target never receives the header.
func TestCSRFNeverSentToOtherOrigin(t *testing.T) {
	t.Run("changed origin", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		def := &csrfService{testService: newTestService(p)}
		c := startCSRFCore(t, st, p, def, csrfPolicyFor(t, def))
		adoptCSRFSession(t, c, p, csrfTestValue)
		sess := currentSession(t, testSvc(t, c))
		write := writeClientFor(sess, def)

		def.setOrigin("https://portal.test:8443")
		p.ResetRequests()
		resp, err := write.Do(context.Background(), Request{Endpoint: "save", Body: []byte(`{}`)})
		if resp != nil {
			t.Fatalf("a write to a changed origin returned a response with status %d", resp.Status)
		}
		if CodeOf(err) != CodeNotConnected || err.Error() != "not_connected: "+CSRFMissingMessage {
			t.Fatalf("a write to a changed origin gave %v, want the fixed refusal", err)
		}
		if got := len(p.Requests()); got != 0 {
			t.Fatalf("a write to a changed origin sent %d request(s), want 0", got)
		}
	})

	t.Run("redirect", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		def := &csrfService{testService: newTestService(p)}
		edit := func(req *http.Request, resp *http.Response) {
			if req.Method == http.MethodPut && req.URL.Path == "/api/save" {
				resp.StatusCode = http.StatusFound
				resp.Header = make(http.Header)
				resp.Header.Set("Location", "https://other.test/steal")
			}
		}
		c := startCSRFCore(t, st, p, def, csrfPolicyFor(t, def), func(opts *Options) {
			opts.Transport = editResponseTransport{base: opts.Transport, edit: edit}
		})
		adoptCSRFSession(t, c, p, csrfTestValue)
		sess := currentSession(t, testSvc(t, c))
		write := writeClientFor(sess, def)
		p.ResetRequests()
		resp, err := write.Do(context.Background(), Request{Endpoint: "save", Body: []byte(`{}`)})
		if resp != nil {
			t.Fatalf("a redirected write returned a response with status %d", resp.Status)
		}
		if err == nil || err.Error() != "upstream_failure: unexpected redirect" {
			t.Fatalf("a redirected write gave %v, want the fixed redirect error", err)
		}
		for _, rec := range p.Requests() {
			if rec.Host == "other.test" {
				t.Fatal("the redirect target received a request")
			}
			if rec.Method == http.MethodPut && rec.Path == "/api/save" {
				requireCSRFHeader(t, rec, csrfTestValue, "the portal write before the redirect")
			}
		}
	})
}

// TestCSRFValueNeverExposed checks that the value is absent from plugin
// responses, logs, audit rows, status, view and errors, and that the declared
// response header is stripped in any casing.
func TestCSRFValueNeverExposed(t *testing.T) {
	t.Run("response echo", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		def := &csrfService{testService: newTestService(p)}
		edit := func(req *http.Request, resp *http.Response) {
			if req.Method == http.MethodPut && req.URL.Path == "/api/save" {
				resp.Header["x-xsrf-ToKeN"] = []string{"server-value"}
				resp.Header["X-Echo"] = []string{csrfTestValue}
				resp.Header["X-Keep"] = []string{"kept"}
			}
		}
		var logs bytes.Buffer
		c := startCSRFCore(t, st, p, def, csrfPolicyFor(t, def), func(opts *Options) {
			opts.Transport = editResponseTransport{base: opts.Transport, edit: edit}
			opts.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		})
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("Enable returned an error: %v", err)
		}
		adoptCSRFSession(t, c, p, csrfTestValue)
		p.FailNext("PUT", "/api/save", http.StatusOK, `{"ok":true}`)
		var got *Response
		if err := runCSRFWrite(t, c, &got); err != nil {
			t.Fatalf("the write with echoed response headers returned an error: %v", err)
		}
		if got == nil {
			t.Fatal("the write returned no response")
		}
		for name := range got.Header {
			if strings.EqualFold(name, csrfHeaderName) {
				t.Fatalf("the plugin response exposed the CSRF header %q", name)
			}
			for _, value := range got.Header[name] {
				if strings.Contains(value, csrfTestValue) {
					t.Fatalf("the plugin response header %q exposed the CSRF value", name)
				}
			}
		}
		if got.Header.Get("X-Keep") != "kept" {
			t.Fatal("the response filtering dropped a harmless header")
		}
		if strings.Contains(string(got.Body), csrfTestValue) {
			t.Fatal("the plugin response body exposed the CSRF value")
		}

		// A value echoed in a response body fails closed, for a read and write.
		p.SetData("/api/data", testPrincipalID, `{"leak":"`+csrfTestValue+`"}`)
		var readResp *Response
		err := runCSRFRead(t, c, &readResp)
		if readResp != nil || err == nil || err.Error() != "upstream_failure: response carried a protected value" {
			t.Fatal("a read echoing the CSRF value did not give the fixed protected-value error")
		}
		if strings.Contains(err.Error(), csrfTestValue) {
			t.Fatal("the read error contained the CSRF value")
		}
		p.FailNext("PUT", "/api/save", http.StatusOK, "echo "+csrfTestValue)
		err = runCSRFWrite(t, c, nil)
		if err == nil || CodeOf(err) != CodeDeliveryUnknown {
			t.Fatalf("a write with a body echo gave code %q, want delivery_unknown", CodeOf(err))
		}
		if strings.Contains(err.Error(), csrfTestValue) {
			t.Fatal("the write error contained the CSRF value")
		}
		if strings.Contains(logs.String(), csrfTestValue) {
			t.Fatal("the log contained the CSRF value")
		}
		rows, err := st.AuditList(0, 200)
		if err != nil {
			t.Fatalf("AuditList returned an error: %v", err)
		}
		if len(rows) == 0 {
			t.Fatal("the test expected at least one audit row")
		}
		for _, row := range rows {
			if strings.Contains(fmt.Sprintf("%+v", row), csrfTestValue) {
				t.Fatal("an audit row contained the CSRF value")
			}
		}
		status, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if strings.Contains(fmt.Sprintf("%+v", status), csrfTestValue) ||
			strings.Contains(fmt.Sprintf("%+v", c.Login(runService)), csrfTestValue) {
			t.Fatal("a status or login view contained the CSRF value")
		}
	})

	t.Run("block log", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		def := &csrfService{testService: newTestService(p)}
		edit := func(req *http.Request, resp *http.Response) {
			if req.Method == http.MethodPut && req.URL.Path == "/api/save" {
				resp.StatusCode = http.StatusForbidden
				resp.Header = make(http.Header)
				resp.Header.Set("cf-mitigated", "challenge")
				resp.Header.Set("Cf-Ray", csrfLogValue)
			}
		}
		var logs bytes.Buffer
		c := startCSRFCore(t, st, p, def, csrfPolicyFor(t, def), func(opts *Options) {
			opts.Transport = editResponseTransport{base: opts.Transport, edit: edit}
			opts.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		})
		adoptCSRFSession(t, c, p, csrfLogValue)
		if err := runCSRFWrite(t, c, nil); err == nil || CodeOf(err) != CodeDeliveryUnknown {
			t.Fatalf("the blocked write gave code %q, want delivery_unknown", CodeOf(err))
		}
		if strings.Contains(logs.String(), csrfLogValue) {
			t.Fatal("the block log echoed the CSRF cookie value")
		}
		if !strings.Contains(logs.String(), "cf_ray=present") {
			t.Fatal("the block log did not mark the echoed Cf-Ray as present")
		}
		rows, err := st.AuditList(0, 200)
		if err != nil {
			t.Fatalf("AuditList returned an error: %v", err)
		}
		for _, row := range rows {
			if strings.Contains(fmt.Sprintf("%+v", row), csrfLogValue) {
				t.Fatal("an audit row contained the CSRF value")
			}
		}
	})
}

// TestCSRFResponseCookieValuesProtected checks that every CSRF cookie value in
// a response's Set-Cookie headers is protected, including values later
// overwritten in the jar or rejected for their path.
func TestCSRFResponseCookieValuesProtected(t *testing.T) {
	t.Run("overwritten value header echo", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		def := &csrfService{testService: newTestService(p)}
		var calls atomic.Int32
		edit := func(req *http.Request, resp *http.Response) {
			if req.Method != http.MethodPut || req.URL.Path != "/api/save" || calls.Add(1) != 1 {
				return
			}
			resp.Header.Add("Set-Cookie", csrfCookieName+"="+csrfRenewedValue+"; Path=/; Secure")
			resp.Header.Add("Set-Cookie", csrfCookieName+"="+csrfRestartValue+"; Path=/; Secure")
			resp.Header.Set("X-Echo", csrfRenewedValue)
			resp.Header.Set("X-Keep", "kept")
		}
		c := startCSRFCore(t, st, p, def, csrfPolicyFor(t, def), func(opts *Options) {
			opts.Transport = editResponseTransport{base: opts.Transport, edit: edit}
		})
		adoptCSRFSession(t, c, p, csrfTestValue)
		p.FailNext("PUT", "/api/save", http.StatusOK, `{"ok":true}`)
		var got *Response
		if err := runCSRFWrite(t, c, &got); err != nil {
			t.Fatal("the write with an overwritten cookie value returned an error")
		}
		if got == nil {
			t.Fatal("the write returned no response")
		}
		for name, values := range got.Header {
			for _, value := range values {
				if strings.Contains(value, csrfRenewedValue) {
					t.Fatalf("the response header %q exposed an overwritten CSRF value", name)
				}
			}
		}
		if got.Header.Get("X-Keep") != "kept" {
			t.Fatal("the response filtering dropped a harmless header")
		}
		p.FailNext("PUT", "/api/save", http.StatusOK, `{"ok":true}`)
		if err := runCSRFWrite(t, c, nil); err != nil {
			t.Fatal("the follow-up write returned an error")
		}
		rec, ok := lastRequestTo(p, http.MethodPut, "/api/save")
		if !ok {
			t.Fatal("the follow-up write was not recorded")
		}
		requireCSRFHeader(t, rec, csrfRestartValue, "the write after an overwritten cookie")
	})

	t.Run("rejected value body echo", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		def := &csrfService{testService: newTestService(p)}
		const rejected = "SYNTHETIC-XSRF-REJECTED-0004"
		edit := func(req *http.Request, resp *http.Response) {
			if req.Method == http.MethodPut && req.URL.Path == "/api/save" {
				resp.Header.Add("Set-Cookie", csrfCookieName+"="+rejected+"; Path=/elsewhere; Secure")
			}
		}
		c := startCSRFCore(t, st, p, def, csrfPolicyFor(t, def), func(opts *Options) {
			opts.Transport = editResponseTransport{base: opts.Transport, edit: edit}
		})
		adoptCSRFSession(t, c, p, csrfTestValue)
		p.FailNext("PUT", "/api/save", http.StatusOK, "echo "+rejected)
		err := runCSRFWrite(t, c, nil)
		if err == nil || CodeOf(err) != CodeDeliveryUnknown {
			t.Fatalf("a write echoing a rejected cookie value gave code %q, want delivery_unknown", CodeOf(err))
		}
		if strings.Contains(err.Error(), rejected) {
			t.Fatal("the write error exposed the rejected CSRF value")
		}
		p.FailNext("PUT", "/api/save", http.StatusOK, `{"ok":true}`)
		if err := runCSRFWrite(t, c, nil); err != nil {
			t.Fatal("the follow-up write returned an error")
		}
		rec, ok := lastRequestTo(p, http.MethodPut, "/api/save")
		if !ok {
			t.Fatal("the follow-up write was not recorded")
		}
		requireCSRFHeader(t, rec, csrfTestValue, "the write after a rejected cookie")
	})

	t.Run("overwritten value block log", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		def := &csrfService{testService: newTestService(p)}
		edit := func(req *http.Request, resp *http.Response) {
			if req.Method == http.MethodPut && req.URL.Path == "/api/save" {
				resp.StatusCode = http.StatusForbidden
				resp.Header = make(http.Header)
				resp.Header.Set("cf-mitigated", "challenge")
				resp.Header.Set("Cf-Ray", csrfLogValue)
				resp.Header.Add("Set-Cookie", csrfCookieName+"="+csrfLogValue+"; Path=/; Secure")
				resp.Header.Add("Set-Cookie", csrfCookieName+"="+csrfRestartValue+"; Path=/; Secure")
			}
		}
		var logs bytes.Buffer
		c := startCSRFCore(t, st, p, def, csrfPolicyFor(t, def), func(opts *Options) {
			opts.Transport = editResponseTransport{base: opts.Transport, edit: edit}
			opts.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		})
		adoptCSRFSession(t, c, p, csrfTestValue)
		if err := runCSRFWrite(t, c, nil); err == nil || CodeOf(err) != CodeDeliveryUnknown {
			t.Fatalf("the blocked write gave code %q, want delivery_unknown", CodeOf(err))
		}
		if strings.Contains(logs.String(), csrfLogValue) {
			t.Fatal("the block log echoed an overwritten CSRF value")
		}
		if !strings.Contains(logs.String(), "cf_ray=present") {
			t.Fatal("the block log did not mark the echoed Cf-Ray as present")
		}
	})
}

// Keep errors imported when future subcases change; this assertion also checks
// the fixed refusal does not match an expiry sentinel.
func TestCSRFRefusalIsNotExpiry(t *testing.T) {
	err := csrfMissingError()
	if errors.Is(err, ErrExpired) || errors.Is(err, ErrMaybeExpired) {
		t.Fatal("the missing CSRF refusal matched an expiry sentinel")
	}
	if CodeOf(err) != CodeNotConnected || err.Error() != "not_connected: "+CSRFMissingMessage {
		t.Fatalf("csrfMissingError = %v, want the fixed not_connected message", err)
	}
}

func newCSRFLoginRuntime(t *testing.T, tr http.RoundTripper, logs *bytes.Buffer) *loginRuntime {
	t.Helper()
	clock := fakeportal.NewFakeClock(runtimeBaseTime)
	cfg := loginRuntimeConfig{
		Clock:          clock,
		Jar:            NewJar(clock.Now, false),
		Transport:      tr,
		PortalOrigin:   "https://portal.test",
		Routes:         []authn.Route{{Key: "data", Method: http.MethodGet, Path: "/api/data"}},
		ProviderRoutes: []authn.OriginRule{{Origin: "https://tara.test", AllowRedirectGET: true}},
		CSRF:           CSRFPolicy{Cookie: csrfCookieName, Header: csrfHeaderName},
	}
	if logs != nil {
		cfg.Logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		cfg.Service = "test"
	}
	rt, err := newLoginRuntime(context.Background(), cfg)
	if err != nil {
		t.Fatalf("newLoginRuntime returned an error: %v", err)
	}
	t.Cleanup(rt.Close)
	return rt
}

func runtimeRequestHeaders(r *http.Request) []string {
	var out []string
	for name, values := range r.Header {
		if strings.EqualFold(name, csrfHeaderName) {
			out = append(out, values...)
		}
	}
	return out
}

// TestLoginRuntimeCSRFProtection checks that the login attempt transport
// protects a CSRF cookie value echoed in a page, JSON, Location or block log,
// and refuses a provider-supplied declared CSRF header.
func TestLoginRuntimeCSRFProtection(t *testing.T) {
	t.Run("body echo scrubbed", func(t *testing.T) {
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() != "portal.test" || r.URL.Path != "/start" {
				return nil, fmt.Errorf("unexpected URL %s", r.URL.String())
			}
			h := http.Header{}
			h.Add("Set-Cookie", csrfCookieName+"="+csrfTestValue+"; Path=/; Secure")
			body := `<a href="https://portal.test/echo?token=` + csrfTestValue + `">x</a>`
			return runtimeReply(http.StatusOK, "text/html", []byte(body), h), nil
		}}
		rt := newCSRFLoginRuntime(t, tr, nil)
		if err := rt.approveStart("https://portal.test/start"); err != nil {
			t.Fatalf("approveStart returned an error: %v", err)
		}
		reply, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/start"})
		if err != nil {
			t.Fatalf("Request returned an error: %v", err)
		}
		if strings.Contains(string(reply.Body), csrfTestValue) ||
			strings.Contains(string(reply.Body), "token=") {
			t.Fatal("the login reply body exposed the CSRF cookie value")
		}
		if got := rt.jar.cookieValues(csrfCookieName); len(got) != 1 || got[0] != csrfTestValue {
			t.Fatal("the attempt jar did not keep the CSRF cookie value")
		}
	})

	t.Run("unremovable body echo fails closed", func(t *testing.T) {
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			h := http.Header{}
			h.Add("Set-Cookie", csrfCookieName+"="+csrfTestValue+"; Path=/; Secure")
			return runtimeReply(http.StatusOK, "text/html", []byte("echo "+csrfTestValue), h), nil
		}}
		rt := newCSRFLoginRuntime(t, tr, nil)
		if err := rt.approveStart("https://portal.test/start"); err != nil {
			t.Fatalf("approveStart returned an error: %v", err)
		}
		_, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/start"})
		if !errors.Is(err, errLoginRuntimeSecret) {
			t.Fatalf("Request error = %v, want the fixed protected-value error", err)
		}
		if strings.Contains(err.Error(), csrfTestValue) {
			t.Fatal("the fixed error exposed the CSRF cookie value")
		}
	})

	t.Run("JSON echo fails closed", func(t *testing.T) {
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			h := http.Header{}
			h.Add("Set-Cookie", csrfCookieName+"="+csrfTestValue+"; Path=/; Secure")
			return runtimeReply(http.StatusOK, "application/json",
				[]byte(`{"leak":"`+csrfTestValue+`"}`), h), nil
		}}
		rt := newCSRFLoginRuntime(t, tr, nil)
		var out map[string]any
		err := rt.JSON(context.Background(), "data", nil, &out)
		if !errors.Is(err, errLoginRuntimeSecret) {
			t.Fatalf("JSON error = %v, want the fixed protected-value error", err)
		}
		if strings.Contains(err.Error(), csrfTestValue) {
			t.Fatal("the fixed JSON error exposed the CSRF cookie value")
		}
	})

	t.Run("Location echo fails closed", func(t *testing.T) {
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			h := http.Header{}
			h.Add("Set-Cookie", csrfCookieName+"="+csrfTestValue+"; Path=/; Secure")
			h.Set("Location", "https://tara.test/next?leak="+csrfTestValue)
			return runtimeReply(http.StatusFound, "text/html", nil, h), nil
		}}
		rt := newCSRFLoginRuntime(t, tr, nil)
		if err := rt.approveStart("https://portal.test/start"); err != nil {
			t.Fatalf("approveStart returned an error: %v", err)
		}
		reply, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/start"})
		if !errors.Is(err, errLoginRuntimeSecret) {
			t.Fatal("Request with an echoed Location did not give the fixed protected-value error")
		}
		if strings.Contains(reply.Location, csrfTestValue) || strings.Contains(err.Error(), csrfTestValue) {
			t.Fatal("the redirect reply or error exposed the CSRF cookie value")
		}
	})

	t.Run("block log Cf-Ray", func(t *testing.T) {
		var logs bytes.Buffer
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			h := http.Header{}
			h.Set("Cf-Mitigated", "challenge")
			h.Set("Cf-Ray", csrfLogValue)
			h.Add("Set-Cookie", csrfCookieName+"="+csrfLogValue+"; Path=/; Secure")
			return runtimeReply(http.StatusForbidden, "text/plain", []byte("blocked"), h), nil
		}}
		rt := newCSRFLoginRuntime(t, tr, &logs)
		if err := rt.approveStart("https://portal.test/start"); err != nil {
			t.Fatalf("approveStart returned an error: %v", err)
		}
		if _, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/start"}); !errors.Is(err, errLoginRuntimeBlocked) {
			t.Fatalf("Request error = %v, want blocked", err)
		}
		if strings.Contains(logs.String(), csrfLogValue) {
			t.Fatal("the login block log echoed the CSRF cookie value")
		}
		if !strings.Contains(logs.String(), "cf_ray=present") {
			t.Fatal("the login block log did not mark the echoed Cf-Ray as present")
		}
	})

	t.Run("provider header refused and never added", func(t *testing.T) {
		var mu sync.Mutex
		var sent int
		var carried []string
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			sent++
			carried = append(carried, runtimeRequestHeaders(r)...)
			mu.Unlock()
			h := http.Header{}
			if r.URL.Path == "/start" {
				h.Add("Set-Cookie", csrfCookieName+"="+csrfTestValue+"; Path=/; Secure")
			}
			return runtimeReply(http.StatusOK, "text/html", []byte("ok"), h), nil
		}}
		rt := newCSRFLoginRuntime(t, tr, nil)
		if err := rt.approveStart("https://portal.test/start"); err != nil {
			t.Fatalf("approveStart returned an error: %v", err)
		}
		for _, header := range []map[string]string{
			{csrfHeaderName: "attacker"},
			{"x-xsrf-token": "attacker"},
		} {
			if _, err := rt.Request(context.Background(), authn.Request{
				URL:    "https://portal.test/start",
				Header: header,
			}); !errors.Is(err, errLoginRuntimeRequest) {
				t.Fatalf("provider header %v gave %v, want the fixed request error", header, err)
			}
		}
		if got := func() int { mu.Lock(); defer mu.Unlock(); return sent }(); got != 0 {
			t.Fatalf("refused provider CSRF headers sent %d request(s), want 0", got)
		}
		if _, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/start"}); err != nil {
			t.Fatalf("the portal start returned an error: %v", err)
		}
		if err := rt.approveStart("https://portal.test/next"); err != nil {
			t.Fatalf("approveStart returned an error: %v", err)
		}
		if _, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/next"}); err != nil {
			t.Fatalf("the follow-up login request returned an error: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if sent != 2 {
			t.Fatalf("the login runtime sent %d request(s), want 2", sent)
		}
		if len(carried) != 0 {
			t.Fatal("a login request carried the core-owned CSRF header")
		}
	})
}

// TestLoginRuntimeCSRFValidLongCookie checks that a valid long cookie is
// tracked through the full cookie size limit for clean and echoed login
// answers, and that an untrackable value fails before the current answer is
// exposed.
func TestLoginRuntimeCSRFValidLongCookie(t *testing.T) {
	longValue := strings.Repeat("a", 1500)

	t.Run("clean answers", func(t *testing.T) {
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			h := http.Header{}
			h.Add("Set-Cookie", csrfCookieName+"="+longValue+"; Path=/; Secure")
			if r.URL.Path == "/api/data" {
				return runtimeReply(http.StatusOK, "application/json", []byte(`{"ok":true}`), h), nil
			}
			return runtimeReply(http.StatusOK, "text/html", []byte("ok"), h), nil
		}}
		rt := newCSRFLoginRuntime(t, tr, nil)
		if err := rt.approveStart("https://portal.test/start"); err != nil {
			t.Fatal("approveStart failed for the long-cookie clean login")
		}
		reply, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/start"})
		if err != nil {
			t.Fatal("the clean login request failed with a valid long cookie")
		}
		if strings.Contains(string(reply.Body), longValue) {
			t.Fatal("the clean login reply exposed the long cookie value")
		}
		if got := rt.jar.cookieValues(csrfCookieName); len(got) != 1 || got[0] != longValue {
			t.Fatal("the attempt jar did not keep the valid long cookie")
		}
		var out map[string]any
		if err := rt.JSON(context.Background(), "data", nil, &out); err != nil {
			t.Fatal("the clean JSON login answer failed with a valid long cookie")
		}
	})

	t.Run("echoed answers fail closed", func(t *testing.T) {
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			h := http.Header{}
			h.Add("Set-Cookie", csrfCookieName+"="+longValue+"; Path=/; Secure")
			return runtimeReply(http.StatusOK, "text/html", []byte("echo "+longValue), h), nil
		}}
		rt := newCSRFLoginRuntime(t, tr, nil)
		if err := rt.approveStart("https://portal.test/start"); err != nil {
			t.Fatal("approveStart failed for the long-cookie echoed login")
		}
		_, err := rt.Request(context.Background(), authn.Request{URL: "https://portal.test/start"})
		if !errors.Is(err, errLoginRuntimeSecret) {
			t.Fatal("the echoed long-cookie login request did not fail closed")
		}
		if strings.Contains(err.Error(), longValue) {
			t.Fatal("the echoed long-cookie login error exposed the value")
		}

		trJSON := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			h := http.Header{}
			h.Add("Set-Cookie", csrfCookieName+"="+longValue+"; Path=/; Secure")
			return runtimeReply(http.StatusOK, "application/json",
				[]byte(`{"leak":"`+longValue+`"}`), h), nil
		}}
		rtJSON := newCSRFLoginRuntime(t, trJSON, nil)
		var out map[string]any
		err = rtJSON.JSON(context.Background(), "data", nil, &out)
		if !errors.Is(err, errLoginRuntimeSecret) {
			t.Fatal("the echoed long-cookie JSON login answer did not fail closed")
		}
		if strings.Contains(err.Error(), longValue) {
			t.Fatal("the echoed long-cookie JSON error exposed the value")
		}
	})

	t.Run("untrackable value fails current JSON answer", func(t *testing.T) {
		huge := strings.Repeat("b", maxProtectedCookieValueBytes+1)
		tr := &scriptedTransport{handle: func(r *http.Request) (*http.Response, error) {
			h := http.Header{}
			h.Add("Set-Cookie", csrfCookieName+"="+huge+"; Path=/; Secure")
			return runtimeReply(http.StatusOK, "application/json", []byte(`{"ok":true}`), h), nil
		}}
		rt := newCSRFLoginRuntime(t, tr, nil)
		var out map[string]any
		if err := rt.JSON(context.Background(), "data", nil, &out); !errors.Is(err, errLoginRuntimeSecret) {
			t.Fatal("an untrackable CSRF cookie value did not fail the current JSON answer")
		}
		if out != nil {
			t.Fatal("the untrackable current JSON answer was still exposed")
		}
	})
}

// TestCSRFLoginRuntimeConfigFromPolicy checks that a core login attempt gets
// the CSRF policy from its service and keeps an echoed value out of the block
// log during the real login chain.
func TestCSRFLoginRuntimeConfigFromPolicy(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, runPrincipalName)
	st := testStore(t)
	def := newTestService(p)
	policy := csrfPolicyFor(t, def)
	var logs bytes.Buffer
	opts := testCoreOptions(st, p, def)
	opts.Policies = map[string]Policy{def.Name(): policy}
	opts.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	opts.Transport = editResponseTransport{
		base: opts.Transport,
		edit: func(req *http.Request, resp *http.Response) {
			if req.Method == http.MethodGet && req.URL.Hostname() == "portal.test" && req.URL.Path == "/sso/login" {
				resp.StatusCode = http.StatusForbidden
				resp.Header = make(http.Header)
				resp.Header.Set("cf-mitigated", "challenge")
				resp.Header.Set("Cf-Ray", csrfLogValue)
				resp.Header.Add("Set-Cookie", csrfCookieName+"="+csrfLogValue+"; Path=/; Secure")
				resp.ContentLength = 0
			}
		},
	}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		c.Close()
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("Enable returned an error: %v", err)
	}
	beginTestLogin(t, c)
	fakeportal.Eventually(t, func() bool { return loginIsOver(loginOf(c).State) })
	view := loginOf(c)
	if view.State != loginStateFailed {
		t.Fatalf("the blocked login ended in state %q, want %q", view.State, loginStateFailed)
	}
	if strings.Contains(view.Error, csrfLogValue) {
		t.Fatal("the login view error contained the CSRF value")
	}
	if strings.Contains(logs.String(), csrfLogValue) {
		t.Fatal("the core login block log echoed the CSRF value")
	}
	if !strings.Contains(logs.String(), "cf_ray=present") {
		t.Fatal("the core login block log did not mark the Cf-Ray as present")
	}
	rows, err := st.AuditList(0, 200)
	if err != nil {
		t.Fatalf("AuditList returned an error: %v", err)
	}
	for _, row := range rows {
		if strings.Contains(fmt.Sprintf("%+v", row), csrfLogValue) {
			t.Fatal("an audit row contained the CSRF value")
		}
	}
}

package tara

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// TestLegacySingleBinding checks a stored session from before v6, whose
// binding and authentication columns are null, on a portal that declares one
// login binding: recovery infers that single route and uses created_at minus
// LoginTimeout as the conservative authentication anchor, and a later write
// preserves both the column values and the anchor.
func TestLegacySingleBinding(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	now := p.Clock.Now()
	recoverySession(t, st, p, now.Add(time.Hour), time.Time{})

	c := newTestCore(t, st, p, newTestService(p))
	s := testSvc(t, c)
	fakeportal.Eventually(t, func() bool { return stateOf(s) == StateConnected })

	s.mu.Lock()
	sess := s.sess
	if sess == nil {
		s.mu.Unlock()
		t.Fatal("the recovered service has no live session")
	}
	binding, authAt, gen := sess.binding, sess.authAt, s.gen
	s.mu.Unlock()

	if binding != "govsso" {
		t.Fatalf("legacy session binding = %q, want the single declared route %q", binding, "govsso")
	}
	wantAnchor := time.Unix(now.Unix(), 0).Add(-LoginTimeout)
	if !authAt.Equal(wantAnchor) {
		t.Fatalf("legacy session authentication anchor = %v, want created_at minus LoginTimeout %v", authAt, wantAnchor)
	}

	// A later write must not move the inferred anchor or rewrite the legacy
	// binding and auth_at columns in the store.
	s.mu.Lock()
	sess.expiresAt = sess.expiresAt.Add(time.Minute)
	s.expiryDirty = true
	s.mu.Unlock()
	if !c.persist(s, sess, gen) {
		t.Fatal("persisting the recovered session reported the state unsaved")
	}
	s.mu.Lock()
	gotBinding, gotAuthAt := sess.binding, sess.authAt
	s.mu.Unlock()
	if gotBinding != "govsso" {
		t.Fatalf("the inferred binding changed to %q after a write", gotBinding)
	}
	if !gotAuthAt.Equal(wantAnchor) {
		t.Fatalf("the conservative anchor moved to %v after a write", gotAuthAt)
	}
	row, err := st.LoadSession(runService)
	if err != nil {
		t.Fatalf("LoadSession returned an error")
	}
	if row.Binding != "" || row.AuthAt != 0 {
		t.Fatal("a legacy session row's binding or auth_at column was rewritten")
	}
	if row.CreatedAt != now.Unix() {
		t.Fatalf("the stored creation time changed to %d, want %d", row.CreatedAt, now.Unix())
	}
}

// seedBoundSession stores a principal and a live fake-portal session whose
// binding column is the given value; an empty binding stores NULL, as a
// pre-v6 row does.
func seedBoundSession(t *testing.T, st *store.Store, p *fakeportal.Portal, service, binding string) {
	t.Helper()
	p.AddPerson(testPrincipalID, runPrincipalName)
	now := p.Clock.Now()
	if err := st.SetServiceEnabled(service, true, nil); err != nil {
		t.Fatalf("seeding the enabled flag returned an error")
	}
	err := st.SaveLogin(store.Principal{ID: testPrincipalID, Name: runPrincipalName}, store.Session{
		Service:   service,
		UserAgent: DefaultUserAgent,
		Cookies: []store.Cookie{{
			Name:     "__Host-SESSION",
			Value:    p.NewSession(testPrincipalID),
			Domain:   "portal.test",
			HostOnly: true,
			Path:     "/",
			Secure:   true,
			HTTPOnly: true,
			Expires:  now.Add(2 * time.Hour).Unix(),
		}},
		ExpiresAt:   now.Add(time.Hour).Unix(),
		RefreshedAt: now.Unix(),
		CreatedAt:   now.Unix(),
		Binding:     binding,
	})
	if err != nil {
		t.Fatalf("storing the bound session returned an error")
	}
}

// TestWrongBindingDropped checks that recovery refuses a stored session whose
// binding was removed from the portal policy and a legacy row that cannot be
// inferred because the policy declares more than one historic route. A row
// naming a declared route is still accepted.
func TestWrongBindingDropped(t *testing.T) {
	cases := []struct {
		name    string
		service string
		binding string
		policy  Policy
	}{
		{
			name:    "removed route",
			service: runService,
			binding: "smt",
			policy:  testLoginPolicy(policyBinding("govsso")),
		},
		{
			name:    "ambiguous legacy route",
			service: runService,
			binding: "",
			policy:  testLoginPolicy(policyBinding("govsso"), policyBinding("smt")),
		},
		{
			name:    "sole replacement route",
			service: runService,
			binding: "",
			policy:  testLoginPolicy(policyBinding("native")),
		},
		{
			name:    "health historic govsso route replaced by smit",
			service: "health",
			binding: "",
			policy:  testLoginPolicy(policyBinding("smit")),
		},
		{
			name:    "unknown service has no historic route",
			service: "unknown-portal",
			binding: "",
			policy:  testLoginPolicy(policyBinding("govsso")),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := fakeportal.New(t)
			st := testStore(t)
			seedBoundSession(t, st, p, tc.service, tc.binding)
			var def Service = newTestService(p)
			if tc.service != runService {
				def = namedService{testService: newTestService(p), name: tc.service}
			}
			opts := testCoreOptions(st, p, def)
			opts.Policies = map[string]Policy{def.Name(): tc.policy}
			c, err := New(opts)
			if err != nil {
				t.Fatalf("New returned an error: %v", err)
			}
			t.Cleanup(c.Close)
			if err := c.Start(); err != nil {
				t.Fatalf("Start returned an error: %v", err)
			}

			if _, err := st.LoadSession(tc.service); !errors.Is(err, store.ErrNotFound) {
				t.Fatalf("a wrongly bound session row survived Start (LoadSession error: %v)", err)
			}
			status, err := c.Status(tc.service)
			if err != nil {
				t.Fatalf("Status returned an error: %v", err)
			}
			if status.State != StateNotConnected {
				t.Fatalf("service state after dropping the row = %q, want %q", status.State, StateNotConnected)
			}
			if status.Reason != "unreadable" {
				t.Fatalf("service reason after dropping the row = %q, want %q", status.Reason, "unreadable")
			}
		})
	}

	t.Run("declared route survives", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		seedBoundSession(t, st, p, runService, "smt")
		def := newTestService(p)
		opts := testCoreOptions(st, p, def)
		opts.Policies = map[string]Policy{
			def.Name(): testLoginPolicy(policyBinding("govsso"), policyBinding("smt")),
		}
		c, err := New(opts)
		if err != nil {
			t.Fatalf("New returned an error: %v", err)
		}
		t.Cleanup(c.Close)
		if err := c.Start(); err != nil {
			t.Fatalf("Start returned an error: %v", err)
		}
		if _, err := st.LoadSession(runService); err != nil {
			t.Fatalf("a session naming a declared route was not kept: %v", err)
		}
	})
}

// timurTestService is a synthetic portal with the two cookie names and paths
// of the eesti.ee session: JWTTOKEN at / and SESSION at /timur.
type timurTestService struct{ origin string }

func (timurTestService) Name() string  { return "timur" }
func (timurTestService) Title() string { return "Timur test portal" }
func (s timurTestService) Origin() string {
	if s.origin != "" {
		return s.origin
	}
	return "https://portal.test"
}

func (timurTestService) Endpoints() []Endpoint {
	return []Endpoint{
		{Name: "userinfo", Method: "GET", Path: "/timur/jwt/userinfo"},
		{Name: "extend", Method: "GET", Path: "/timur/jwt/extend-jwt-session", AgentReadable: true},
	}
}

func (s timurTestService) Liveness(ctx context.Context, c Client) (time.Time, error) {
	resp, err := c.Do(ctx, Request{Endpoint: "userinfo"})
	if err != nil {
		return time.Time{}, err
	}
	if resp.Status == http.StatusUnauthorized {
		return time.Time{}, ErrExpired
	}
	if resp.Status != http.StatusOK {
		return time.Time{}, Errf(CodeUpstream, "the session check answered an unexpected status")
	}
	var body struct {
		ExpiresAt int64 `json:"expiresAt"`
	}
	if err := json.Unmarshal(resp.Body, &body); err != nil || body.ExpiresAt == 0 {
		return time.Time{}, Errf(CodeUpstream, "could not read the session check")
	}
	return time.Unix(body.ExpiresAt, 0), nil
}

func (s timurTestService) CompleteLogin(ctx context.Context, c Client) (Actor, time.Time, error) {
	exp, err := s.Liveness(ctx, c)
	if err != nil {
		return Actor{}, time.Time{}, err
	}
	return Actor{ID: testPrincipalID, Name: runPrincipalName, Kind: "person", Relation: "SELF"}, exp, nil
}

// timurTransport answers the two synthetic timur endpoints and records the
// cookie headers the session check carried.
type timurTransport struct {
	mu              sync.Mutex
	userinfoCookies []string
	expiresAt       time.Time
}

func (tr *timurTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r == nil || r.URL == nil || r.URL.Hostname() != "portal.test" {
		return nil, errors.New("timur transport: unexpected host")
	}
	switch r.URL.Path {
	case "/timur/jwt/userinfo":
		tr.mu.Lock()
		tr.userinfoCookies = append(tr.userinfoCookies, r.Header.Get("Cookie"))
		expires := tr.expiresAt
		tr.mu.Unlock()
		body := fmt.Sprintf(`{"expiresAt":%d}`, expires.Unix())
		return timurResponse(r, http.StatusOK,
			http.Header{"Content-Type": []string{"application/json"}}, body), nil
	case "/timur/jwt/extend-jwt-session":
		header := http.Header{}
		header.Add("Set-Cookie", (&http.Cookie{
			Name: "JWTTOKEN", Value: "synthetic-jwt-rotated", Path: "/",
			Secure: true, HttpOnly: true, MaxAge: 900,
		}).String())
		return timurResponse(r, http.StatusOK, header, ""), nil
	default:
		return timurResponse(r, http.StatusNotFound, nil, ""), nil
	}
}

func timurResponse(r *http.Request, status int, header http.Header, body string) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		StatusCode:    status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        header,
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       r,
	}
}

func cookieNames(cs []*http.Cookie) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.Name)
	}
	return out
}

func cookieHeaderValues(header string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(header, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if name, value, ok := strings.Cut(part, "="); ok {
			out[name] = value
		}
	}
	return out
}

// TestTimurRotation checks that the two path-scoped cookies of the timur
// portal survive a rotation and a restart: the rotated JWTTOKEN is stored with
// its trusted issuer at /, the SESSION cookie stays at /timur, and both are
// sent to the session check after replaying the saved state.
func TestTimurRotation(t *testing.T) {
	const (
		jwtOld       = "synthetic-jwt-old"
		timurSession = "synthetic-timur-session"
		jwtNew       = "synthetic-jwt-rotated"
	)
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	clock := fakeportal.NewFakeClock(start)
	tr := &timurTransport{expiresAt: start.Add(2 * time.Hour)}
	svc := timurTestService{}
	policy := Policy{
		Login:   LoginPlan{Bindings: []authn.Binding{policyBinding("govsso")}},
		Session: SessionPolicy{Mode: Passive},
		Cookies: []CookieRule{
			{Name: "JWTTOKEN", Path: "/", Required: true},
			{Name: "SESSION", Path: "/timur", Required: true},
		},
	}
	newOpts := func(st *store.Store) Options {
		return Options{
			Store:     st,
			Services:  []Service{svc},
			Clock:     clock,
			Transport: tr,
			Policies:  map[string]Policy{svc.Name(): policy},
		}
	}
	dir := filepath.Join(t.TempDir(), "state")
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open returned an error: %v", err)
	}
	if err := st.SetServiceEnabled(svc.Name(), true, nil); err != nil {
		st.Close()
		t.Fatalf("SetServiceEnabled returned an error: %v", err)
	}
	c, err := New(newOpts(st))
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	cookies := []store.Cookie{
		{
			Issuer: "https://portal.test", Name: "JWTTOKEN", Value: jwtOld,
			Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
			Expires: start.Add(2 * time.Hour).Unix(),
		},
		{
			Issuer: "https://portal.test", Name: "SESSION", Value: timurSession,
			Domain: "portal.test", HostOnly: true, Path: "/timur", Secure: true, HTTPOnly: true,
			Expires: start.Add(2 * time.Hour).Unix(),
		},
	}
	err = c.adoptSession(svc.Name(), Actor{ID: testPrincipalID, Name: runPrincipalName, Kind: "person", Relation: "SELF"}, store.Session{
		Cookies: cookies, ExpiresAt: start.Add(time.Hour).Unix(), RefreshedAt: start.Unix(), CreatedAt: start.Unix(), Binding: "govsso",
	})
	if err != nil {
		c.Close()
		st.Close()
		t.Fatalf("adoptSession returned an error: %v", err)
	}

	_, _, err = c.Run(context.Background(), svc.Name(), "", RunHooks{},
		func(ctx context.Context, op *Op) (any, error) {
			resp, err := op.Client.Do(ctx, Request{Endpoint: "extend"})
			if err != nil {
				return nil, err
			}
			if resp.Status != http.StatusOK {
				return nil, Errf(CodeUpstream, "the rotation route answered an unexpected status")
			}
			return "ok", nil
		})
	if err != nil {
		c.Close()
		st.Close()
		t.Fatalf("the rotation operation returned an error: %v", err)
	}

	row, err := st.LoadSession(svc.Name())
	if err != nil {
		c.Close()
		st.Close()
		t.Fatalf("LoadSession after rotation returned an error: %v", err)
	}
	if len(row.Cookies) != 2 {
		c.Close()
		st.Close()
		t.Fatalf("stored session holds %d cookies, want 2", len(row.Cookies))
	}
	got := make(map[string]store.Cookie, 2)
	for _, ck := range row.Cookies {
		got[ck.Name] = ck
		if ck.Issuer != "https://portal.test" {
			c.Close()
			st.Close()
			t.Fatalf("stored cookie %q does not carry the trusted issuer", ck.Name)
		}
	}
	jwt, ok := got["JWTTOKEN"]
	if !ok || jwt.Path != "/" || jwt.Value != jwtNew {
		c.Close()
		st.Close()
		t.Fatal("the rotated JWTTOKEN was not stored at its root path with the new value")
	}
	timur, ok := got["SESSION"]
	if !ok || timur.Path != "/timur" || timur.Value != timurSession {
		c.Close()
		st.Close()
		t.Fatal("the /timur SESSION cookie was not preserved")
	}

	s := c.svcs[svc.Name()]
	s.mu.Lock()
	sess := s.sess
	s.mu.Unlock()
	if sess == nil {
		c.Close()
		st.Close()
		t.Fatal("the service has no live session before the restart")
	}
	if names := cookieNames(sess.jar.Cookies(jarURL(t, "https://portal.test/other"))); !reflect.DeepEqual(names, []string{"JWTTOKEN"}) {
		c.Close()
		st.Close()
		t.Fatalf("a root-path request carried cookie names %v, want only the root JWTTOKEN", names)
	}
	if names := cookieNames(sess.jar.Cookies(jarURL(t, "https://portal.test/timur/jwt/userinfo"))); !reflect.DeepEqual(names, []string{"JWTTOKEN", "SESSION"}) {
		c.Close()
		st.Close()
		t.Fatalf("a /timur request carried cookie names %v, want both path-scoped cookies", names)
	}

	c.Close()
	if err := st.Close(); err != nil {
		t.Fatalf("closing the store returned an error: %v", err)
	}
	st2, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopening the store returned an error: %v", err)
	}
	c2, err := New(newOpts(st2))
	if err != nil {
		st2.Close()
		t.Fatalf("New after restart returned an error: %v", err)
	}
	if err := c2.Start(); err != nil {
		c2.Close()
		st2.Close()
		t.Fatalf("Start after restart returned an error: %v", err)
	}
	t.Cleanup(func() { c2.Close(); st2.Close() })

	fakeportal.Eventually(t, func() bool {
		tr.mu.Lock()
		defer tr.mu.Unlock()
		return len(tr.userinfoCookies) > 0
	})
	tr.mu.Lock()
	header := tr.userinfoCookies[len(tr.userinfoCookies)-1]
	tr.mu.Unlock()
	sent := cookieHeaderValues(header)
	if len(sent) != 2 {
		t.Fatalf("the recovered session check sent %d cookies, want 2", len(sent))
	}
	if sent["JWTTOKEN"] != jwtNew {
		t.Fatal("the recovered session did not carry the rotated JWTTOKEN")
	}
	if sent["SESSION"] != timurSession {
		t.Fatal("the recovered session lost the /timur SESSION cookie")
	}

	fakeportal.Eventually(t, func() bool {
		status, err := c2.Status(svc.Name())
		return err == nil && status.State == StateConnected
	})
	s2 := c2.svcs[svc.Name()]
	s2.mu.Lock()
	sess2 := s2.sess
	s2.mu.Unlock()
	if sess2 == nil {
		t.Fatal("the recovered service has no live session")
	}
	if names := cookieNames(sess2.jar.Cookies(jarURL(t, "https://portal.test/timur/jwt/userinfo"))); !reflect.DeepEqual(names, []string{"JWTTOKEN", "SESSION"}) {
		t.Fatalf("the recovered jar carried cookie names %v for /timur, want both cookies", names)
	}
}

// TestRequiredDeletion checks that deleting a required cookie makes the jar
// unusable at once and that a stored session which lost a required cookie is
// dropped on restart without sending any portal request.
func TestRequiredDeletion(t *testing.T) {
	policy := &Policy{Cookies: []CookieRule{{Name: "__Host-SESSION", Path: "/", Required: true}}}
	clk := &jarClock{t: jarBaseTime}
	portalURL := jarURL(t, "https://portal.test/")

	j := newScopedJar(clk.Now, false, "https://portal.test", policy)
	j.SetCookies(portalURL, []*http.Cookie{{
		Name: "__Host-SESSION", Value: "synthetic-session", Path: "/", Secure: true,
	}})
	if j.RequiredMissing() {
		t.Fatal("the required cookie is reported missing before it is deleted")
	}
	j.SetCookies(portalURL, []*http.Cookie{{
		Name: "__Host-SESSION", Path: "/", Secure: true, MaxAge: -1,
	}})
	if len(j.Snapshot()) != 0 {
		t.Fatalf("snapshot holds %d cookies after deleting the required one, want 0", len(j.Snapshot()))
	}
	if !j.RequiredMissing() {
		t.Fatal("deleting the required cookie was not detected as required-cookie loss")
	}
	if cs := j.Cookies(portalURL); len(cs) != 0 {
		t.Fatalf("a jar that lost its required cookie sent %d cookies, want 0", len(cs))
	}

	p := fakeportal.New(t)
	st := testStore(t)
	now := p.Clock.Now()
	seedStoredService(t, st, runService, testPrincipalID, runPrincipalName, nil, now)
	def := newTestService(p)
	opts := testCoreOptions(st, p, def)
	opts.Policies = map[string]Policy{
		def.Name(): {
			Login:   LoginPlan{Bindings: []authn.Binding{policyBinding("govsso")}},
			Session: SessionPolicy{Mode: Passive},
			Cookies: []CookieRule{{Name: "__Host-SESSION", Path: "/", Required: true}},
		},
	}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a stored session missing its required cookie survived Start")
	}
	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if status.State != StateNotConnected {
		t.Fatalf("service state after dropping the unusable session = %q, want %q", status.State, StateNotConnected)
	}
	if status.Reason != "unreadable" {
		t.Fatalf("service reason after dropping the unusable session = %q, want %q", status.Reason, "unreadable")
	}

	// Live session: a response deleting the required cookie invalidates the
	// session at once, refuses later reuse and removes the stored row.
	t.Run("live session deletion refuses reuse", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		def := newTestService(p)
		opts := testCoreOptions(st, p, def)
		opts.Policies = map[string]Policy{
			def.Name(): {
				Login:   LoginPlan{Bindings: []authn.Binding{policyBinding("govsso")}},
				Session: SessionPolicy{Mode: Passive},
				Cookies: []CookieRule{{Name: "__Host-SESSION", Path: "/", Required: true}},
			},
		}
		c, err := New(opts)
		if err != nil {
			t.Fatalf("New returned an error: %v", err)
		}
		t.Cleanup(c.Close)
		if err := c.Start(); err != nil {
			t.Fatalf("Start returned an error: %v", err)
		}
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("Enable returned an error: %v", err)
		}
		now := p.Clock.Now()
		value := p.NewSession(testPrincipalID)
		err = c.adoptSession(runService, Actor{ID: testPrincipalID, Name: runPrincipalName, Kind: "person", Relation: "SELF"}, store.Session{
			Cookies: []store.Cookie{{
				Issuer: "https://portal.test", Name: "__Host-SESSION", Value: value,
				Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
				Expires: now.Add(2 * time.Hour).Unix(),
			}},
			ExpiresAt: now.Add(time.Hour).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(), Binding: "govsso",
		})
		if err != nil {
			t.Fatalf("adoptSession returned an error: %v", err)
		}
		p.SetCookieNext("GET", "/api/data", &http.Cookie{
			Name: "__Host-SESSION", Path: "/", Secure: true, MaxAge: -1,
		})
		_, _, err = c.Run(context.Background(), runService, "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				resp, err := op.Client.Do(ctx, Request{
					Endpoint: "data",
					Header:   http.Header{"x-upp-personal-code": []string{testPrincipalID}},
				})
				if err != nil {
					return nil, err
				}
				if resp.Status != http.StatusOK {
					return nil, Errf(CodeUpstream, "the data route answered an unexpected status")
				}
				return "ok", nil
			})
		if err == nil || CodeOf(err) != CodeNotConnected {
			t.Fatalf("the operation whose response deleted the required cookie gave code %q, want %q", CodeOf(err), CodeNotConnected)
		}
		if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("the stored session survived the required cookie deletion")
		}
		status, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if status.State != StateNotConnected {
			t.Fatalf("service state after live required deletion = %q, want %q", status.State, StateNotConnected)
		}
		var ran atomic.Bool
		_, _, err = c.Run(context.Background(), runService, "", RunHooks{},
			func(context.Context, *Op) (any, error) {
				ran.Store(true)
				return "ok", nil
			})
		if err == nil || CodeOf(err) != CodeNotConnected {
			t.Fatalf("a later operation after required deletion gave code %q, want %q", CodeOf(err), CodeNotConnected)
		}
		if ran.Load() {
			t.Fatal("a later handler ran after the required cookie was deleted")
		}
	})

	// Recovery: a response deleting the required cookie during the session
	// check must leave the service disconnected and remove the stored row.
	t.Run("deletion during recovery invalidates the session", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		def := newTestService(p)
		opts := testCoreOptions(st, p, def)
		opts.Policies = map[string]Policy{
			def.Name(): {
				Login:   LoginPlan{Bindings: []authn.Binding{policyBinding("govsso")}},
				Session: SessionPolicy{Mode: Passive},
				Cookies: []CookieRule{{Name: "__Host-SESSION", Path: "/", Required: true}},
			},
		}
		now := p.Clock.Now()
		value := p.NewSession(testPrincipalID)
		if err := st.SetServiceEnabled(runService, true, nil); err != nil {
			t.Fatalf("SetServiceEnabled returned an error: %v", err)
		}
		if err := st.SaveLogin(store.Principal{ID: testPrincipalID, Name: runPrincipalName}, store.Session{
			Service: runService, UserAgent: DefaultUserAgent,
			Cookies: []store.Cookie{{
				Issuer: "https://portal.test", Name: "__Host-SESSION", Value: value,
				Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
				Expires: now.Add(2 * time.Hour).Unix(),
			}},
			ExpiresAt: now.Add(time.Hour).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(), Binding: "govsso",
		}); err != nil {
			t.Fatalf("SaveLogin returned an error: %v", err)
		}
		p.SetCookieNext("GET", "/sso/token-info", &http.Cookie{
			Name: "__Host-SESSION", Path: "/", Secure: true, MaxAge: -1,
		})
		c, err := New(opts)
		if err != nil {
			t.Fatalf("New returned an error: %v", err)
		}
		t.Cleanup(c.Close)
		if err := c.Start(); err != nil {
			t.Fatalf("Start returned an error: %v", err)
		}
		deadline := time.Now().Add(500 * time.Millisecond)
		for {
			status, err := c.Status(runService)
			if err == nil && status.State != StateRecovering {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("recovery did not settle after the required cookie deletion")
			}
			time.Sleep(5 * time.Millisecond)
		}
		status, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status after recovery deletion returned an error: %v", err)
		}
		if status.State != StateNotConnected {
			t.Fatalf("service state after recovery required deletion = %q, want %q", status.State, StateNotConnected)
		}
		if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("the stored session survived a required cookie deletion during recovery")
		}
		var ran atomic.Bool
		_, _, err = c.Run(context.Background(), runService, "", RunHooks{},
			func(context.Context, *Op) (any, error) {
				ran.Store(true)
				return "ok", nil
			})
		if err == nil || CodeOf(err) != CodeNotConnected {
			t.Fatalf("an operation after recovery required deletion gave code %q, want %q", CodeOf(err), CodeNotConnected)
		}
		if ran.Load() {
			t.Fatal("a handler ran after recovery lost the required cookie")
		}
	})
}

// TestRecoveryIssuerMatchesConfiguredOrigin checks that stored issuers are
// validated against the service's configured origin, scheme and port, and that
// a legacy row without an issuer is inferred from that trusted origin.
func TestRecoveryIssuerMatchesConfiguredOrigin(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	policyFor := func() Policy {
		return Policy{
			Login:   LoginPlan{Bindings: []authn.Binding{policyBinding("govsso")}},
			Session: SessionPolicy{Mode: Passive},
			Cookies: []CookieRule{
				{Name: "JWTTOKEN", Path: "/", Required: true},
				{Name: "SESSION", Path: "/timur", Required: true},
			},
		}
	}
	seed := func(t *testing.T, st *store.Store, issuer string) {
		t.Helper()
		if err := st.SetServiceEnabled("timur", true, nil); err != nil {
			t.Fatalf("SetServiceEnabled returned an error: %v", err)
		}
		cookies := []store.Cookie{
			{
				Issuer: issuer, Name: "JWTTOKEN", Value: "synthetic-jwt",
				Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
				Expires: start.Add(2 * time.Hour).Unix(),
			},
			{
				Issuer: issuer, Name: "SESSION", Value: "synthetic-timur",
				Domain: "portal.test", HostOnly: true, Path: "/timur", Secure: true, HTTPOnly: true,
				Expires: start.Add(2 * time.Hour).Unix(),
			},
		}
		if err := st.SaveLogin(store.Principal{ID: testPrincipalID, Name: runPrincipalName}, store.Session{
			Service: "timur", UserAgent: DefaultUserAgent, Cookies: cookies,
			ExpiresAt: start.Add(time.Hour).Unix(), RefreshedAt: start.Unix(), CreatedAt: start.Unix(), Binding: "govsso",
		}); err != nil {
			t.Fatalf("SaveLogin returned an error: %v", err)
		}
	}

	for _, bad := range []string{"https://portal.test:8443", "http://portal.test", "https://portal.test:9443"} {
		t.Run("mismatched stored issuer "+bad, func(t *testing.T) {
			clock := fakeportal.NewFakeClock(start)
			tr := &timurTransport{expiresAt: start.Add(2 * time.Hour)}
			st := testStore(t)
			seed(t, st, bad)
			svc := timurTestService{}
			c, err := New(Options{
				Store: st, Services: []Service{svc}, Clock: clock, Transport: tr,
				Policies: map[string]Policy{svc.Name(): policyFor()},
			})
			if err != nil {
				t.Fatalf("New returned an error: %v", err)
			}
			t.Cleanup(c.Close)
			if err := c.Start(); err != nil {
				t.Fatalf("Start returned an error: %v", err)
			}
			if _, err := st.LoadSession("timur"); !errors.Is(err, store.ErrNotFound) {
				t.Fatal("a stored session with a mismatched issuer survived Start")
			}
			tr.mu.Lock()
			requests := len(tr.userinfoCookies)
			tr.mu.Unlock()
			if requests != 0 {
				t.Fatalf("recovery sent %d portal request(s) with a mismatched stored issuer, want 0", requests)
			}
		})
	}

	t.Run("legacy issuer inferred from configured origin with port", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(start)
		tr := &timurTransport{expiresAt: start.Add(2 * time.Hour)}
		st := testStore(t)
		seed(t, st, "")
		svc := timurTestService{origin: "https://portal.test:443"}
		c, err := New(Options{
			Store: st, Services: []Service{svc}, Clock: clock, Transport: tr,
			Policies: map[string]Policy{svc.Name(): policyFor()},
		})
		if err != nil {
			t.Fatalf("New returned an error: %v", err)
		}
		t.Cleanup(c.Close)
		if err := c.Start(); err != nil {
			t.Fatalf("Start returned an error: %v", err)
		}
		fakeportal.Eventually(t, func() bool {
			tr.mu.Lock()
			defer tr.mu.Unlock()
			return len(tr.userinfoCookies) > 0
		})
		tr.mu.Lock()
		header := tr.userinfoCookies[0]
		tr.mu.Unlock()
		sent := cookieHeaderValues(header)
		if sent["JWTTOKEN"] != "synthetic-jwt" || sent["SESSION"] != "synthetic-timur" {
			t.Fatal("the legacy row was not inferred from the configured origin and its effective port")
		}
	})
}

// strictZeroService is a non-fixture service with an explicit policy that
// declares no cookie rules: undeclared cookies must be refused on receipt,
// promotion and reload.
type strictZeroService struct{ *testService }

func (strictZeroService) LegacyCookieFixture() bool { return false }

// TestExplicitZeroRulesCorePaths checks the actual core paths of an explicit
// zero-rule policy: a login cannot promote an undeclared cookie, a restored
// session with one is dropped before any portal request, and a live session
// jar refuses one at receipt.
func TestExplicitZeroRulesCorePaths(t *testing.T) {
	zeroPolicy := func(def Service) Policy {
		binding, ok := testGovssoBinding(def, true)
		if !ok {
			t.Fatal("the strict zero-rule service has no GovSSO binding")
		}
		return Policy{
			Login:   LoginPlan{Bindings: []authn.Binding{binding}},
			Session: SessionPolicy{Mode: Passive},
		}
	}
	t.Run("promotion", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		def := strictZeroService{testService: newTestService(p)}
		opts := testCoreOptions(st, p, def)
		opts.Policies = map[string]Policy{def.Name(): zeroPolicy(def)}
		c, err := New(opts)
		if err != nil {
			t.Fatalf("New returned an error: %v", err)
		}
		t.Cleanup(c.Close)
		if err := c.Start(); err != nil {
			t.Fatalf("Start returned an error: %v", err)
		}
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("Enable returned an error: %v", err)
		}
		p.LoginAs(testPrincipalID)
		beginTestLogin(t, c)
		p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
		p.Confirm()
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })
		if view := loginOf(c); view.State == loginStateDone {
			t.Fatal("a login promoted an undeclared cookie under an explicit zero-rule policy")
		}
		if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("a login stored a session with an undeclared cookie under an explicit zero-rule policy")
		}
	})
	t.Run("reload", func(t *testing.T) {
		p := fakeportal.New(t)
		st := testStore(t)
		p.AddPerson(testPrincipalID, runPrincipalName)
		now := p.Clock.Now()
		seedStoredService(t, st, runService, testPrincipalID, runPrincipalName, []store.Cookie{{
			Issuer: "https://portal.test", Name: "__Host-SESSION", Value: p.NewSession(testPrincipalID),
			Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
			Expires: now.Add(2 * time.Hour).Unix(),
		}}, now)
		def := strictZeroService{testService: newTestService(p)}
		opts := testCoreOptions(st, p, def)
		opts.Policies = map[string]Policy{def.Name(): zeroPolicy(def)}
		c, err := New(opts)
		if err != nil {
			t.Fatalf("New returned an error: %v", err)
		}
		t.Cleanup(c.Close)
		if err := c.Start(); err != nil {
			t.Fatalf("Start returned an error: %v", err)
		}
		if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("a stored session with an undeclared cookie survived Start under an explicit zero-rule policy")
		}
		status, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if status.State == StateConnected {
			t.Fatalf("service state after an explicit zero-rule session = %q, want not connected", status.State)
		}
		if n := len(p.Requests()); n != 0 {
			t.Fatalf("recovery sent %d portal request(s) for an explicit zero-rule session, want 0", n)
		}
	})
	t.Run("receipt", func(t *testing.T) {
		start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
		clock := fakeportal.NewFakeClock(start)
		tr := &timurTransport{expiresAt: start.Add(2 * time.Hour)}
		st := testStore(t)
		svc := timurTestService{}
		policy := Policy{
			Login:   LoginPlan{Bindings: []authn.Binding{policyBinding("govsso")}},
			Session: SessionPolicy{Mode: Passive},
		}
		c, err := New(Options{
			Store: st, Services: []Service{svc}, Clock: clock, Transport: tr,
			Policies: map[string]Policy{svc.Name(): policy},
		})
		if err != nil {
			t.Fatalf("New returned an error: %v", err)
		}
		t.Cleanup(c.Close)
		if err := c.Start(); err != nil {
			t.Fatalf("Start returned an error: %v", err)
		}
		if err := c.Enable(svc.Name(), "admin"); err != nil {
			t.Fatalf("Enable returned an error: %v", err)
		}
		// A valid cookie-free session: the extend response's undeclared
		// JWTTOKEN is the only cookie the live session jar could receive.
		err = c.adoptSession(svc.Name(), Actor{ID: testPrincipalID, Name: runPrincipalName, Kind: "person", Relation: "SELF"}, store.Session{
			ExpiresAt: start.Add(time.Hour).Unix(), RefreshedAt: start.Unix(), CreatedAt: start.Unix(), Binding: "govsso",
		})
		if err != nil {
			t.Fatalf("adoptSession returned an unexpected error: %v", err)
		}
		_, _, err = c.Run(context.Background(), svc.Name(), "", RunHooks{},
			func(ctx context.Context, op *Op) (any, error) {
				resp, err := op.Client.Do(ctx, Request{Endpoint: "extend"})
				if err != nil {
					return nil, err
				}
				if resp.Status != http.StatusOK {
					return nil, Errf(CodeUpstream, "the extend route answered an unexpected status")
				}
				return "ok", nil
			})
		if err != nil {
			t.Fatalf("the extend operation on a zero-rule session returned an error: %v", err)
		}
		live := c.svcs[svc.Name()]
		live.mu.Lock()
		sess := live.sess
		live.mu.Unlock()
		if sess == nil {
			t.Fatal("the zero-rule session disappeared after the extend operation")
		}
		for _, ck := range sess.jar.Snapshot() {
			if ck.Name == "JWTTOKEN" {
				t.Fatal("the live zero-rule session jar accepted the undeclared JWTTOKEN cookie")
			}
		}
		row, err := st.LoadSession(svc.Name())
		if err != nil {
			t.Fatalf("LoadSession returned an error: %v", err)
		}
		for _, ck := range row.Cookies {
			if ck.Name == "JWTTOKEN" {
				t.Fatal("the undeclared JWTTOKEN cookie reached storage")
			}
		}
	})
}

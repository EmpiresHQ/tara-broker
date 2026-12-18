package tara

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/providers/govsso"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The constants of the fake portal's switch route and personal-code header.
const (
	testServiceSwitchContentType = "application/vnd.health-portal.current-user.put-request+json;version=1.0;charset=utf-8"
	testServicePersonalCodeRoot  = "1.3.6.1.4.1.28284.6.2.2.1"
	testServiceRepresentatives   = "TRUST,GRD,CHILD,TRUSTEE,GUARDIAN,MOTHER,FATHER"
)

// testService is the plugin the epic is tested with: the health portal's
// endpoints and the status mapping of docs/service-contract.md, against the
// fake portal. It holds nothing but the portal, as a plugin must not.
type testService struct {
	p *fakeportal.Portal
}

var (
	_ Service         = (*testService)(nil)
	_ IdentityService = (*testService)(nil)
)

// newTestService returns the test plugin for this fake portal.
func newTestService(p *fakeportal.Portal) *testService { return &testService{p: p} }

func (s *testService) Name() string   { return "test" }
func (s *testService) Title() string  { return "Test portal" }
func (s *testService) Origin() string { return s.p.URL }

// Endpoints returns a fresh declaration on every call, so that a caller
// cannot change what the next one sees.
func (s *testService) Endpoints() []Endpoint {
	return []Endpoint{
		{Name: "token-info", Method: "GET", Path: "/sso/token-info"},
		{Name: "refresh", Method: "GET", Path: "/sso/refresh", StateChanging: true},
		{Name: "current-user", Method: "GET", Path: "/api/auth/current-user", AgentReadable: true},
		{Name: "switch", Method: "PUT", Path: "/api/auth/current-user", StateChanging: true},
		{Name: "representatives", Method: "GET", Path: "/api/auth/representatives", Query: []string{"type"}},
		{Name: "data", Method: "GET", Path: "/api/data", Query: []string{"q"}, AgentReadable: true},
		{Name: "doc", Method: "GET", Path: "/api/doc/{id}", AgentReadable: true},
	}
}

// LoginStart is the URL whose redirect chain ends on the login page.
func (s *testService) LoginStart() string {
	return s.p.URL + "/sso/login?redirect_uri=" + url.QueryEscape(s.p.URL+"/toolaud/et/")
}

func (s *testService) LoginHosts() []string { return nil }

// Liveness reads the portal's own session check: 401 means dead, 403 means
// "maybe" and is left to the core.
func (s *testService) Liveness(ctx context.Context, c Client) (time.Time, error) {
	resp, err := c.Do(ctx, Request{Endpoint: "token-info"})
	if err != nil {
		return time.Time{}, err
	}
	switch {
	case resp.Status == http.StatusUnauthorized:
		return time.Time{}, ErrExpired
	case resp.Status == http.StatusForbidden:
		return time.Time{}, ErrMaybeExpired
	case isSuccess(resp.Status):
		var body struct {
			ExpiresAt int64 `json:"expiresAt"`
		}
		if err := json.Unmarshal(resp.Body, &body); err != nil {
			return time.Time{}, Errf(CodeUpstream, "could not read the session check")
		}
		return time.Unix(body.ExpiresAt, 0), nil
	default:
		return time.Time{}, Errf(CodeUpstream, "session check answered %d", resp.Status)
	}
}

// Refresh extends the session and then asks the session check for the new,
// verified expiry.
func (s *testService) Refresh(ctx context.Context, c Client) (time.Time, error) {
	resp, err := c.Do(ctx, Request{Endpoint: "refresh"})
	if err != nil {
		return time.Time{}, err
	}
	switch {
	case resp.Status == http.StatusUnauthorized, resp.Status == http.StatusForbidden:
		return time.Time{}, ErrMaybeExpired
	case resp.Status == http.StatusNotFound:
		return time.Time{}, Errf(CodeResourceDenied, "resource denied")
	case isSuccess(resp.Status):
		return s.Liveness(ctx, c)
	default:
		return time.Time{}, Errf(CodeUpstream, "refresh answered %d", resp.Status)
	}
}

// CompleteLogin proves the session is authenticated and reports who logged in
// and until when the session is valid.
func (s *testService) CompleteLogin(ctx context.Context, c Client) (Actor, time.Time, error) {
	principal, err := s.Current(ctx, c)
	if err != nil {
		return Actor{}, time.Time{}, err
	}
	expiresAt, err := s.Liveness(ctx, c)
	if err != nil {
		return Actor{}, time.Time{}, err
	}
	return principal, expiresAt, nil
}

// Current reads who the session resolves to right now.
func (s *testService) Current(ctx context.Context, c Client) (Actor, error) {
	resp, err := c.Do(ctx, Request{Endpoint: "current-user"})
	if err != nil {
		return Actor{}, err
	}
	switch {
	case resp.Status == http.StatusUnauthorized, resp.Status == http.StatusForbidden:
		return Actor{}, ErrMaybeExpired
	case resp.Status == http.StatusNotFound:
		return Actor{}, Errf(CodeResourceDenied, "resource denied")
	case isSuccess(resp.Status):
		var body struct {
			IDCode              string   `json:"idCode"`
			Name                string   `json:"name"`
			RepresentationTypes []string `json:"representationTypes"`
		}
		if err := json.Unmarshal(resp.Body, &body); err != nil {
			return Actor{}, Errf(CodeUpstream, "could not read the current user")
		}
		return Actor{
			ID:       body.IDCode,
			Name:     body.Name,
			Kind:     "person",
			Relation: firstOrEmpty(body.RepresentationTypes),
		}, nil
	default:
		return Actor{}, Errf(CodeUpstream, "current user answered %d", resp.Status)
	}
}

// Switch asks the portal to resolve the session to id.
func (s *testService) Switch(ctx context.Context, c Client, id string) (SwitchResult, error) {
	var body struct {
		ID struct {
			Root      string `json:"root"`
			Extension string `json:"extension"`
		} `json:"id"`
	}
	body.ID.Root = testServicePersonalCodeRoot
	body.ID.Extension = id
	raw, err := json.Marshal(body)
	if err != nil {
		return SwitchProtocol, Errf(CodeBadRequest, "could not build the switch request")
	}
	resp, err := c.Do(ctx, Request{
		Endpoint: "switch",
		Header:   http.Header{"Content-Type": []string{testServiceSwitchContentType}},
		Body:     raw,
	})
	if err != nil {
		return SwitchAmbiguous, err
	}
	switch {
	case isSuccess(resp.Status):
		return SwitchApplied, nil
	case resp.Status == http.StatusNotFound:
		return SwitchDenied, nil
	case resp.Status == http.StatusBadRequest, resp.Status == http.StatusNotAcceptable,
		resp.Status == http.StatusUnsupportedMediaType:
		return SwitchProtocol, nil
	case resp.Status == http.StatusUnauthorized, resp.Status == http.StatusForbidden:
		return SwitchAmbiguous, ErrMaybeExpired
	default:
		return SwitchAmbiguous, Errf(CodeUpstream, "switch answered %d", resp.Status)
	}
}

// ListActors reads the identities the principal may act as. The core calls it
// only while the session resolves to the principal, so the current user is the
// principal whose personal code the representatives route needs.
func (s *testService) ListActors(ctx context.Context, c Client) ([]Actor, error) {
	principal, err := s.Current(ctx, c)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(ctx, Request{
		Endpoint: "representatives",
		Query:    url.Values{"type": []string{testServiceRepresentatives}},
		Header:   http.Header{"x-upp-personal-code": []string{principal.ID}},
	})
	if err != nil {
		return nil, err
	}
	switch {
	case resp.Status == http.StatusUnauthorized, resp.Status == http.StatusForbidden:
		return nil, ErrMaybeExpired
	case resp.Status == http.StatusNotFound:
		return nil, Errf(CodeResourceDenied, "resource denied")
	case isSuccess(resp.Status):
		var body struct {
			Result []struct {
				ID struct {
					Root      string `json:"root"`
					Extension string `json:"extension"`
				} `json:"id"`
				GivenName  string   `json:"givenName"`
				FamilyName string   `json:"familyName"`
				Types      []string `json:"types"`
			} `json:"result"`
		}
		if err := json.Unmarshal(resp.Body, &body); err != nil {
			return nil, Errf(CodeUpstream, "could not read the representatives")
		}
		actors := make([]Actor, 1, len(body.Result)+1)
		actors[0] = principal
		for _, entry := range body.Result {
			actors = append(actors, Actor{
				ID:       entry.ID.Extension,
				Name:     strings.TrimSpace(entry.GivenName + " " + entry.FamilyName),
				Kind:     "person",
				Relation: firstOrEmpty(entry.Types),
			})
		}
		return actors, nil
	default:
		return nil, Errf(CodeUpstream, "representatives answered %d", resp.Status)
	}
}

// isSuccess reports whether status is a 2xx.
func isSuccess(status int) bool { return status >= 200 && status < 300 }

// firstOrEmpty returns the first element of list, or "".
func firstOrEmpty(list []string) string {
	if len(list) == 0 {
		return ""
	}
	return list[0]
}

func TestEndpointsReturnsAFreshSlice(t *testing.T) {
	svc := newTestService(fakeportal.New(t))

	first := svc.Endpoints()
	if len(first) != 7 {
		t.Fatalf("Endpoints returned %d endpoints, want 7", len(first))
	}
	if first[0].Name != "token-info" {
		t.Fatalf("first endpoint = %q, want %q", first[0].Name, "token-info")
	}
	// A caller may change what it was given; the next call must not see it.
	first[0].Name = "tampered"
	first[4].Query[0] = "tampered"

	second := svc.Endpoints()
	if second[0].Name != "token-info" {
		t.Fatalf("a second call returned endpoint %q after the first was changed, want %q", second[0].Name, "token-info")
	}
	if got := second[4].Query; len(got) != 1 || got[0] != "type" {
		t.Fatalf("a second call returned query %q after the first was changed, want [type]", got)
	}
}

func TestListActorsIncludesPrincipal(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, "Mari Maasikas")
	p.AddPerson("A", "Jaan Maasikas")
	p.AddChild(testPrincipalID, "A")
	svc := newTestService(p)
	cl := &client{sess: testSession(t, p, testPrincipalID), def: svc}

	actors, err := svc.ListActors(context.Background(), cl)
	if err != nil {
		t.Fatalf("ListActors returned an error: %v", err)
	}
	if len(actors) != 2 {
		t.Fatalf("ListActors returned %d actors, want the principal and one child", len(actors))
	}
	if actors[0].ID != testPrincipalID {
		t.Fatalf("the first actor is not the principal")
	}
	if actors[0].Name != "Mari Maasikas" {
		t.Fatalf("the principal's name = %q, want %q", actors[0].Name, "Mari Maasikas")
	}
	if actors[0].Relation != "SELF" {
		t.Fatalf("the principal's relation = %q, want %q", actors[0].Relation, "SELF")
	}
	if actors[1].ID != "A" {
		t.Fatal("the second actor is not the expected child")
	}
	if actors[1].Name != "Jaan Maasikas" {
		t.Fatalf("the child's name = %q, want %q", actors[1].Name, "Jaan Maasikas")
	}
	if actors[1].Relation != "CHILD1" {
		t.Fatalf("the child's relation = %q, want %q", actors[1].Relation, "CHILD1")
	}
}

func TestNotFoundIsResourceDenied(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, "Mari Maasikas")
	svc := newTestService(p)
	cl := &client{sess: testSession(t, p, testPrincipalID), def: svc}
	ctx := context.Background()

	cases := []struct {
		name   string
		fail   func()
		call   func() error
		answer string
	}{
		{
			name:   "refresh",
			fail:   func() { p.FailNext("GET", "/sso/refresh", http.StatusNotFound, "") },
			call:   func() error { _, err := svc.Refresh(ctx, cl); return err },
			answer: "resource_denied: resource denied",
		},
		{
			name:   "current user",
			fail:   func() { p.FailNext("GET", "/api/auth/current-user", http.StatusNotFound, "") },
			call:   func() error { _, err := svc.Current(ctx, cl); return err },
			answer: "resource_denied: resource denied",
		},
		{
			name:   "representatives",
			fail:   func() { p.FailNext("GET", "/api/auth/representatives", http.StatusNotFound, "") },
			call:   func() error { _, err := svc.ListActors(ctx, cl); return err },
			answer: "resource_denied: resource denied",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.fail()
			err := tc.call()
			if code := CodeOf(err); code != CodeResourceDenied {
				t.Fatalf("a 404 gave code %q, want %q", code, CodeResourceDenied)
			}
			if err == nil || err.Error() != tc.answer {
				t.Fatalf("error = %v, want %q", err, tc.answer)
			}
		})
	}
}

// testGovssoBinding builds one explicit GovSSO binding for a test service
// whose concrete login start and extra hosts are the service's own hooks. The
// allowed list narrows what the portal advertises when it is not empty.
func testGovssoBinding(def Service, viaGovSSO bool, allowed ...authn.Method) (authn.Binding, bool) {
	starter, ok := def.(interface{ LoginStart() string })
	if !ok {
		return authn.Binding{}, false
	}
	var extra []string
	if hosts, ok := def.(interface{ LoginHosts() []string }); ok {
		extra = hosts.LoginHosts()
	}
	binding := govsso.Bind(govsso.Config{
		Start:      starter.LoginStart,
		ExtraHosts: extra,
		ViaGovSSO:  viaGovSSO,
	})
	if len(allowed) > 0 {
		binding.Allowed = append([]authn.Method(nil), allowed...)
	}
	return binding, true
}

// testLoginPolicy builds one renewing login policy around the given bindings.
// The shared test fixture always behaved as Renew; tests that need Passive
// declare it explicitly.
func testLoginPolicy(bindings ...authn.Binding) Policy {
	return Policy{
		Login:   LoginPlan{Bindings: bindings},
		Session: SessionPolicy{Mode: Renew, Margin: RefreshMargin},
	}
}

// testLoginPoliciesFor builds explicit renewing login policies for every
// service in defs that carries the concrete login start hook. It returns nil
// when a service has none, leaving that core on the bare fixture.
func testLoginPoliciesFor(defs ...Service) map[string]Policy {
	policies := make(map[string]Policy, len(defs))
	for _, def := range defs {
		if def == nil {
			return nil
		}
		binding, ok := testGovssoBinding(def, true)
		if !ok {
			return nil
		}
		policies[def.Name()] = testLoginPolicy(binding)
	}
	return policies
}

// newBindingLoginTest starts an enabled core on a fresh store and fake portal
// with the given explicit bindings as the service's policy.
func newBindingLoginTest(t *testing.T, p *fakeportal.Portal, def Service, bindings ...authn.Binding) (*Core, *store.Store) {
	t.Helper()
	st := testStore(t)
	opts := testCoreOptions(st, p, def)
	opts.Policies = map[string]Policy{def.Name(): testLoginPolicy(bindings...)}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	return c, st
}

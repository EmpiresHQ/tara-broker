package fines

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// The synthetic identity the tests use. It is not a personal code and no
// failure message prints it.
const (
	testSubjectCode = "48001010001"
	testSubjectName = "MARI MAASIKAS"
	testMarker      = "TOPSECRET"
	sessionLife     = 14 * time.Minute
)

// newTestService is the plugin under test, with the production origin.
func newTestService() *Service { return New(Options{}) }

// declaredEndpoints are the endpoints the tests configure answers for.
var declaredEndpoints = []string{"user", "fines", "fine", "received", "noted"}

// requireDeclared fails before a fake client can panic on an unknown endpoint.
func requireDeclared(t *testing.T, svc *Service) {
	t.Helper()
	have := make(map[string]bool)
	for _, ep := range svc.Endpoints() {
		have[ep.Name] = true
	}
	for _, name := range declaredEndpoints {
		if !have[name] {
			t.Fatalf("the service does not declare endpoint %q", name)
		}
	}
}

// newTestClient is a service-mode fake, the client the core hands the plugin.
func newTestClient(t *testing.T) *taratest.FakeClient {
	t.Helper()
	svc := newTestService()
	requireDeclared(t, svc)
	return taratest.NewFakeClient(svc, false)
}

// testSubjectActor is the verified subject of a tool call.
func testSubjectActor() tara.Actor {
	return tara.Actor{ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF"}
}

// testPrincipalActor is the identity the session logged in as.
func testPrincipalActor() tara.Actor {
	return tara.Actor{ID: "TEST-PRINCIPAL", Name: "Principal Person", Kind: "person", Relation: "SELF"}
}

// requireActor compares two actors without printing the identity itself.
func requireActor(t *testing.T, what string, got, want tara.Actor) {
	t.Helper()
	if got.ID != want.ID {
		t.Errorf("%s: unexpected identity", what)
		return
	}
	if got.Name != want.Name {
		t.Errorf("%s: unexpected name", what)
	}
	if got.Kind != want.Kind {
		t.Errorf("%s: unexpected kind", what)
	}
	if got.Relation != want.Relation {
		t.Errorf("%s: unexpected relation", what)
	}
}

// requireAccept fails unless req was sent with the Accept header want.
func requireAccept(t *testing.T, what string, req tara.Request, want string) {
	t.Helper()
	if got := req.Header.Get("Accept"); got != want {
		t.Errorf("%s Accept = %q, want %q", what, got, want)
	}
}

// requireNoQuery fails unless req was sent without query parameters.
func requireNoQuery(t *testing.T, what string, req tara.Request) {
	t.Helper()
	if len(req.Query) != 0 {
		t.Errorf("%s sent %d query parameter(s), want none", what, len(req.Query))
	}
}

// requireNoContentType fails unless req carries no Content-Type.
func requireNoContentType(t *testing.T, what string, req tara.Request) {
	t.Helper()
	if got := req.Header.Get("Content-Type"); got != "" {
		t.Errorf("%s Content-Type = %q, want none", what, got)
	}
}

func TestLoginStart(t *testing.T) {
	cases := []struct {
		name        string
		origin      string
		wantOrigin  string
		wantStart   string
		wantName    string
		wantTitle   string
		wantHosts   []string
		wantOrigins int
	}{
		{
			name:       "default origin",
			wantOrigin: "https://hoiatustrahv.politsei.ee",
			wantStart:  "https://hoiatustrahv.politsei.ee/autentimisele",
			wantName:   "fines",
			wantTitle:  "Hoiatustrahvid",
			wantHosts:  []string{"autentimine.smit.ee"},
		},
		{
			name:       "custom origin",
			origin:     "https://fines.test",
			wantOrigin: "https://fines.test",
			wantStart:  "https://fines.test/autentimisele",
			wantName:   "fines",
			wantTitle:  "Hoiatustrahvid",
			wantHosts:  []string{"autentimine.smit.ee"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := New(Options{Origin: tc.origin})
			if got := svc.Name(); got != tc.wantName {
				t.Errorf("Name() = %q, want %q", got, tc.wantName)
			}
			if got := svc.Title(); got != tc.wantTitle {
				t.Errorf("Title() = %q, want %q", got, tc.wantTitle)
			}
			if got := svc.Origin(); got != tc.wantOrigin {
				t.Errorf("Origin() = %q, want %q", got, tc.wantOrigin)
			}
			if got := svc.LoginStart(); got != tc.wantStart {
				t.Errorf("LoginStart() = %q, want %q", got, tc.wantStart)
			}
			if got := svc.LoginHosts(); !reflect.DeepEqual(got, tc.wantHosts) {
				t.Errorf("LoginHosts() = %v, want %v", got, tc.wantHosts)
			}
			if _, ok := any(svc).(tara.IdentityService); ok {
				t.Errorf("the service implements tara.IdentityService, want it not to")
			}
		})
	}
}

func TestOnlyDeclaredEndpoints(t *testing.T) {
	svc := newTestService()
	if err := tara.ValidateService(svc, false); err != nil {
		t.Fatalf("ValidateService() error (%T), want nil", err)
	}

	want := []tara.Endpoint{
		{Name: "user", Method: "GET", Path: "/api/user", StateChanging: true},
		{Name: "fines", Method: "GET", Path: "/api/trahviteated", AgentReadable: true},
		{Name: "fine", Method: "GET", Path: "/api/trahviteade/{nr}", AgentReadable: true},
		{Name: "received", Method: "PUT", Path: "/api/trahvkattesaadud", AgentReadable: true},
		{Name: "noted", Method: "PUT", Path: "/api/trahvjoustunud", AgentReadable: true},
	}
	got := svc.Endpoints()
	if len(got) != len(want) {
		t.Fatalf("Endpoints() has %d endpoints, want %d", len(got), len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("Endpoints()[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	for _, ep := range got {
		for _, forbidden := range []string{"remember", "download", "bank", "check"} {
			if strings.Contains(ep.Path, forbidden) {
				t.Errorf("endpoint %q names a forbidden part of the portal", ep.Name)
			}
		}
	}
}

func TestCompleteLogin(t *testing.T) {
	fc := newTestClient(t)
	fc.On("user", 200, testdata(t, "user.json"))

	before := time.Now()
	actor, expiresAt, err := newTestService().CompleteLogin(context.Background(), fc)
	after := time.Now()
	if err != nil {
		t.Fatalf("CompleteLogin() returned an error (code %q)", tara.CodeOf(err))
	}
	requireActor(t, "CompleteLogin()", actor, tara.Actor{
		ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF",
	})
	if expiresAt.Before(before.Add(sessionLife)) || expiresAt.After(after.Add(sessionLife)) {
		t.Errorf("CompleteLogin() expiry is not now + 14 minutes")
	}

	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("CompleteLogin() made %d request(s), want 1", len(reqs))
	}
	req := reqs[0]
	if req.Endpoint != "user" {
		t.Errorf("CompleteLogin() asked for %q, want %q", req.Endpoint, "user")
	}
	requireAccept(t, "CompleteLogin", req, "application/json")
	requireNoContentType(t, "CompleteLogin", req)
	requireNoQuery(t, "CompleteLogin", req)
	if len(req.Body) != 0 {
		t.Errorf("CompleteLogin() sent a request body, want none")
	}
}

func TestCompleteLoginAnonymous(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{name: "anonymous user answer", status: 200, body: testdata(t, "user.anonymous.json")},
		{name: "empty personal code", status: 200,
			body: `{"valid":true,"msg":null,"data":{"personalCode":"","name":null}}`},
		{name: "not json", status: 200, body: "not json " + testMarker},
		{name: "server error with marker", status: 500, body: `{"detail":"` + testMarker + `"}`},
		{name: "201 created is not a login", status: 201, body: testdata(t, "user.json")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newTestClient(t)
			fc.On("user", tc.status, tc.body)

			actor, expiresAt, err := newTestService().CompleteLogin(context.Background(), fc)
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("CompleteLogin() error code = %q, want %q",
					tara.CodeOf(err), tara.CodeUpstream)
			}
			if actor != (tara.Actor{}) {
				t.Errorf("CompleteLogin() returned an identity together with an error")
			}
			if !expiresAt.IsZero() {
				t.Errorf("CompleteLogin() returned an expiry together with an error")
			}
			if strings.Contains(err.Error(), testMarker) ||
				strings.Contains(err.Error(), "personalCode") {
				t.Errorf("CompleteLogin() error text carries the response body")
			}
		})
	}
}

func TestLivenessExpired(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{name: "anonymous user answer", status: 200, body: testdata(t, "user.anonymous.json")},
		{name: "empty personal code", status: 200,
			body: `{"valid":true,"msg":null,"data":{"personalCode":"","name":null}}`},
		{name: "401", status: 401, body: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newTestClient(t)
			fc.On("user", tc.status, tc.body)

			expiresAt, err := newTestService().Liveness(context.Background(), fc)
			if !errors.Is(err, tara.ErrExpired) {
				t.Fatalf("Liveness() error = %v, want tara.ErrExpired", err)
			}
			if !expiresAt.IsZero() {
				t.Errorf("Liveness() returned an expiry together with an error")
			}
		})
	}
}

// TestPersonalCodeAbsentUnreadable checks that a user answer without the
// personalCode field at all is an unreadable answer, not an expired session.
func TestPersonalCodeAbsentUnreadable(t *testing.T) {
	absent := `{"valid":true,"msg":null,"data":{"name":"` + testSubjectName +
		`","selectedLanguage":null}}`
	for _, method := range []string{"Liveness", "Refresh"} {
		t.Run(method, func(t *testing.T) {
			fc := newTestClient(t)
			fc.On("user", 200, absent)

			svc := newTestService()
			var expiresAt time.Time
			var err error
			if method == "Liveness" {
				expiresAt, err = svc.Liveness(context.Background(), fc)
			} else {
				expiresAt, err = svc.Refresh(context.Background(), fc)
			}
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("%s() error code = %q, want %q",
					method, tara.CodeOf(err), tara.CodeUpstream)
			}
			if errors.Is(err, tara.ErrExpired) {
				t.Errorf("%s() treated a missing personalCode as tara.ErrExpired", method)
			}
			if want := "upstream_failure: unreadable answer"; err.Error() != want {
				t.Errorf("%s() error text = %q, want %q", method, err.Error(), want)
			}
			if !expiresAt.IsZero() {
				t.Errorf("%s() returned an expiry together with an error", method)
			}
		})
	}
}

func TestLivenessAliveAndRefresh(t *testing.T) {
	for _, method := range []string{"Liveness", "Refresh"} {
		t.Run(method, func(t *testing.T) {
			fc := newTestClient(t)
			fc.On("user", 200, testdata(t, "user.json"))

			before := time.Now()
			var expiresAt time.Time
			var err error
			svc := newTestService()
			if method == "Liveness" {
				expiresAt, err = svc.Liveness(context.Background(), fc)
			} else {
				expiresAt, err = svc.Refresh(context.Background(), fc)
			}
			after := time.Now()
			if err != nil {
				t.Fatalf("%s() returned an error (code %q)", method, tara.CodeOf(err))
			}
			if expiresAt.Before(before.Add(sessionLife)) || expiresAt.After(after.Add(sessionLife)) {
				t.Errorf("%s() expiry is not now + 14 minutes", method)
			}
			reqs := fc.Requests()
			if len(reqs) != 1 {
				t.Fatalf("%s() made %d request(s), want 1", method, len(reqs))
			}
			if reqs[0].Endpoint != "user" {
				t.Errorf("%s() asked for %q, want %q", method, reqs[0].Endpoint, "user")
			}
			requireAccept(t, method, reqs[0], "application/json")
		})
	}
}

// reportedSelf is one staged self report a fake reporter received.
type reportedSelf struct {
	actor tara.Actor
	phone string
}

// reportClient is a fake client that records every self report the plugin
// stages, so that the tests assert the parser's exact evidence.
type reportClient struct {
	*taratest.FakeClient
	mu      sync.Mutex
	reports []reportedSelf
}

// ReportSelf records one staged report.
func (c *reportClient) ReportSelf(actor tara.Actor, phoneHint string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reports = append(c.reports, reportedSelf{actor: actor, phone: phoneHint})
	return nil
}

// takeReports returns and clears the reports recorded so far.
func (c *reportClient) takeReports() []reportedSelf {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := append([]reportedSelf(nil), c.reports...)
	c.reports = nil
	return out
}

// requireReportedSelf asserts exactly one report of want with no phone hint.
// The identity itself is never printed.
func requireReportedSelf(t *testing.T, what string, reports []reportedSelf, want tara.Actor) {
	t.Helper()
	if len(reports) != 1 {
		t.Fatalf("%s reported %d self observation(s), want 1", what, len(reports))
	}
	if reports[0].actor.ID != want.ID {
		t.Errorf("%s reported a different identity", what)
		return
	}
	if reports[0].actor.Name != want.Name {
		t.Errorf("%s reported a different name", what)
	}
	if reports[0].actor.Kind != want.Kind {
		t.Errorf("%s reported a different kind", what)
	}
	if reports[0].actor.Relation != want.Relation {
		t.Errorf("%s reported a different relation", what)
	}
	if reports[0].phone != "" {
		t.Errorf("%s reported a phone hint, want none", what)
	}
}

// requireNoSelfReport asserts that no self observation was staged.
func requireNoSelfReport(t *testing.T, what string, reports []reportedSelf) {
	t.Helper()
	if len(reports) != 0 {
		t.Errorf("%s reported %d self observation(s), want none", what, len(reports))
	}
}

func TestFinesRegistryUser(t *testing.T) {
	owner := tara.Actor{
		ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF",
	}

	t.Run("valid user response is reported for every session read", func(t *testing.T) {
		t.Run("CompleteLogin", func(t *testing.T) {
			fc := newTestClient(t)
			rc := &reportClient{FakeClient: fc}
			fc.On("user", 200, testdata(t, "user.json"))

			actor, expiresAt, err := newTestService().CompleteLogin(context.Background(), rc)
			if err != nil {
				t.Fatalf("CompleteLogin() error code %q, want nil", tara.CodeOf(err))
			}
			requireActor(t, "CompleteLogin()", actor, owner)
			if expiresAt.IsZero() {
				t.Errorf("CompleteLogin() returned a zero expiry")
			}
			requireReportedSelf(t, "CompleteLogin", rc.takeReports(), owner)
			reqs := fc.Requests()
			if len(reqs) != 1 || reqs[0].Endpoint != "user" {
				t.Errorf("CompleteLogin() made %d request(s), want one user request", len(reqs))
			}
		})
		for _, method := range []string{"Liveness", "Refresh"} {
			t.Run(method, func(t *testing.T) {
				fc := newTestClient(t)
				rc := &reportClient{FakeClient: fc}
				fc.On("user", 200, testdata(t, "user.json"))

				var expiresAt time.Time
				var err error
				svc := newTestService()
				if method == "Liveness" {
					expiresAt, err = svc.Liveness(context.Background(), rc)
				} else {
					expiresAt, err = svc.Refresh(context.Background(), rc)
				}
				if err != nil {
					t.Fatalf("%s() error code %q, want nil", method, tara.CodeOf(err))
				}
				if expiresAt.IsZero() {
					t.Errorf("%s() returned a zero expiry", method)
				}
				requireReportedSelf(t, method, rc.takeReports(), owner)
				reqs := fc.Requests()
				if len(reqs) != 1 || reqs[0].Endpoint != "user" {
					t.Errorf("%s() made %d request(s), want one user request", method, len(reqs))
				}
			})
		}
	})

	t.Run("anonymous user response reports nothing", func(t *testing.T) {
		t.Run("CompleteLogin", func(t *testing.T) {
			fc := newTestClient(t)
			rc := &reportClient{FakeClient: fc}
			fc.On("user", 200, testdata(t, "user.anonymous.json"))

			if _, _, err := newTestService().CompleteLogin(context.Background(), rc); tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("CompleteLogin() error code = %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
			}
			requireNoSelfReport(t, "CompleteLogin", rc.takeReports())
			if reqs := fc.Requests(); len(reqs) != 1 || reqs[0].Endpoint != "user" {
				t.Errorf("CompleteLogin() made %d request(s), want one user request", len(reqs))
			}
		})
		for _, method := range []string{"Liveness", "Refresh"} {
			t.Run(method, func(t *testing.T) {
				fc := newTestClient(t)
				rc := &reportClient{FakeClient: fc}
				fc.On("user", 200, testdata(t, "user.anonymous.json"))

				svc := newTestService()
				var err error
				if method == "Liveness" {
					_, err = svc.Liveness(context.Background(), rc)
				} else {
					_, err = svc.Refresh(context.Background(), rc)
				}
				if !errors.Is(err, tara.ErrExpired) {
					t.Fatalf("%s() error = %v, want tara.ErrExpired", method, err)
				}
				requireNoSelfReport(t, method, rc.takeReports())
				if reqs := fc.Requests(); len(reqs) != 1 || reqs[0].Endpoint != "user" {
					t.Errorf("%s() made %d request(s), want one user request", method, len(reqs))
				}
			})
		}
	})

	t.Run("rejected and malformed user responses report nothing", func(t *testing.T) {
		cases := []struct {
			name   string
			status int
			body   string
			method string
		}{
			{name: "401 liveness", status: 401, body: "", method: "Liveness"},
			{name: "403 refresh", status: 403, body: "", method: "Refresh"},
			{name: "500 login", status: 500, body: `{"detail":"` + testMarker + `"}`, method: "CompleteLogin"},
			{name: "malformed json", status: 200, body: "not json " + testMarker, method: "Liveness"},
			{name: "absent personal code", status: 200,
				body:   `{"valid":true,"msg":null,"data":{"name":"` + testSubjectName + `"}}`,
				method: "CompleteLogin"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fc := newTestClient(t)
				rc := &reportClient{FakeClient: fc}
				fc.On("user", tc.status, tc.body)
				svc := newTestService()
				var err error
				switch tc.method {
				case "CompleteLogin":
					_, _, err = svc.CompleteLogin(context.Background(), rc)
				case "Liveness":
					_, err = svc.Liveness(context.Background(), rc)
				case "Refresh":
					_, err = svc.Refresh(context.Background(), rc)
				default:
					t.Fatalf("test case has an unknown method")
				}
				if err == nil {
					t.Fatalf("%s() accepted a rejected or malformed user response", tc.method)
				}
				if strings.Contains(err.Error(), testMarker) {
					t.Errorf("%s() error text carries the response body", tc.method)
				}
				requireNoSelfReport(t, tc.method, rc.takeReports())
				if reqs := fc.Requests(); len(reqs) != 1 || reqs[0].Endpoint != "user" {
					t.Errorf("%s() made %d request(s), want one user request", tc.method, len(reqs))
				}
			})
		}
	})

	t.Run("whoami rejected response reports nothing", func(t *testing.T) {
		fc := newToolClient(t)
		rc := &reportClient{FakeClient: fc}
		fc.On("fines", 500, `{"detail":"`+testMarker+`"}`)
		op := taratest.NewOp(fc, owner, owner)
		op.Client = rc
		got, err := callTool(t, op, "whoami", "")
		if !errors.Is(err, tara.ErrMaybeExpired) {
			t.Fatalf("whoami() error = %v, want tara.ErrMaybeExpired", err)
		}
		if got != nil {
			t.Errorf("whoami returned a result together with an error")
		}
		if strings.Contains(err.Error(), testMarker) {
			t.Errorf("whoami error text carries the response body")
		}
		requireNoSelfReport(t, "whoami", rc.takeReports())
		if reqs := fc.Requests(); len(reqs) != 1 || reqs[0].Endpoint != "fines" {
			t.Errorf("whoami made %d request(s), want one fines request", len(reqs))
		}
	})

	t.Run("explicitly invalid user response is rejected without reporting", func(t *testing.T) {
		body := `{"valid":false,"msg":"FORBIDDEN","data":{"personalCode":"` +
			testSubjectCode + `","name":"` + testSubjectName + `","selectedLanguage":null}}`
		for _, method := range []string{"CompleteLogin", "Liveness", "Refresh"} {
			t.Run(method, func(t *testing.T) {
				fc := newTestClient(t)
				rc := &reportClient{FakeClient: fc}
				fc.On("user", 200, body)
				svc := newTestService()
				var err error
				switch method {
				case "CompleteLogin":
					_, _, err = svc.CompleteLogin(context.Background(), rc)
				case "Liveness":
					_, err = svc.Liveness(context.Background(), rc)
				case "Refresh":
					_, err = svc.Refresh(context.Background(), rc)
				}
				if err == nil {
					t.Fatalf("%s() accepted a user answer with valid false", method)
				}
				if tara.CodeOf(err) != tara.CodeUpstream {
					t.Errorf("%s() error code = %q, want %q", method, tara.CodeOf(err), tara.CodeUpstream)
				}
				requireNoSelfReport(t, method, rc.takeReports())
				if reqs := fc.Requests(); len(reqs) != 1 || reqs[0].Endpoint != "user" {
					t.Errorf("%s() made %d request(s), want one user request", method, len(reqs))
				}
			})
		}
	})

	for _, tc := range []struct {
		name string
		body string
	}{
		{
			name: "rejected status envelope",
			body: `{"valid":true,"msg":null,"data":{"responseValidationEnum":"FORBIDDEN",` +
				`"eraTrahvidGrupp":{"adressaatNimetus":"` + testSubjectName + `",` +
				`"adresaatKood":"` + testSubjectCode + `","adressaatNimi":"` + testSubjectName + `",` +
				`"juriidilineVormEnum":"ERA","info":"refused","trahvidList":[]},` +
				`"jurTrahvidGruppList":[]}}`,
		},
		{
			name: "valid false envelope",
			body: `{"valid":false,"msg":"FORBIDDEN","data":{"responseValidationEnum":"OK",` +
				`"eraTrahvidGrupp":{"adressaatNimetus":"` + testSubjectName + `",` +
				`"adresaatKood":"` + testSubjectCode + `","adressaatNimi":"` + testSubjectName + `",` +
				`"juriidilineVormEnum":"ERA","info":"refused","trahvidList":[]},` +
				`"jurTrahvidGruppList":[]}}`,
		},
	} {
		t.Run("whoami "+tc.name+" reports nothing", func(t *testing.T) {
			fc := newToolClient(t)
			rc := &reportClient{FakeClient: fc}
			fc.On("fines", 200, tc.body)
			op := taratest.NewOp(fc, owner, owner)
			op.Client = rc
			got, err := callTool(t, op, "whoami", "")
			if err != nil {
				t.Fatalf("whoami returned an error (code %q)", tara.CodeOf(err))
			}
			requireJSONText(t, "whoami", got,
				`{"personal_code":"`+testSubjectCode+`","name":"`+testSubjectName+`"}`)
			requireNoSelfReport(t, "whoami", rc.takeReports())
			if reqs := fc.Requests(); len(reqs) != 1 || reqs[0].Endpoint != "fines" {
				t.Errorf("whoami made %d request(s), want one fines request", len(reqs))
			}
		})
	}

	t.Run("whoami person that does not match is not reported", func(t *testing.T) {
		fc := newToolClient(t)
		rc := &reportClient{FakeClient: fc}
		fc.On("fines", 200, testdata(t, "fines.json"))
		op := taratest.NewOp(fc, testPrincipalActor(), testPrincipalActor())
		op.Client = rc
		got, err := callTool(t, op, "whoami", "")
		if err != nil {
			t.Fatalf("whoami returned an error (code %q)", tara.CodeOf(err))
		}
		requireJSONText(t, "whoami", got,
			`{"personal_code":"`+testSubjectCode+`","name":"`+testSubjectName+`"}`)
		requireNoSelfReport(t, "whoami with a different person", rc.takeReports())
		if reqs := fc.Requests(); len(reqs) != 1 || reqs[0].Endpoint != "fines" {
			t.Errorf("whoami made %d request(s), want one fines request", len(reqs))
		}
	})
}

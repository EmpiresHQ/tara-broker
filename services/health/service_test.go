package health

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// The synthetic identities these tests run as. They are not personal codes and
// no failure message prints them.
const (
	testPrincipal      = "TEST-PRINCIPAL"
	testChild          = "TEST-CHILD"
	testChildTwo       = "TEST-CHILD-TWO"
	testChildExtension = "TEST-CHILD-EXTENSION"
	// testMarker is what a leaked response body is recognised by.
	testMarker = "TOPSECRET"
)

// newTestService is the plugin under test, with the production origin.
func newTestService() *Service { return New(Options{}) }

// declaredEndpoints are the endpoints these unit tests configure answers for.
// They are checked before the fake is built, so that a missing declaration is
// a test failure and not a panic inside taratest.
var declaredEndpoints = []string{
	"token-info",
	"refresh",
	"current-user",
	"switch",
	"representatives",
}

// newTestClient is a service-mode fake, the client the core hands the plugin.
func newTestClient(t *testing.T) *taratest.FakeClient {
	t.Helper()
	svc := newTestService()
	declared := make(map[string]bool, len(svc.Endpoints()))
	for _, ep := range svc.Endpoints() {
		declared[ep.Name] = true
	}
	for _, name := range declaredEndpoints {
		if !declared[name] {
			t.Fatalf("the service does not declare endpoint %q", name)
		}
	}
	return taratest.NewFakeClient(svc, false)
}

// requireNoPersonalCode fails when a request carries x-upp-personal-code. It
// never prints the header, which in a real run is a personal code.
func requireNoPersonalCode(t *testing.T, what string, req tara.Request) {
	t.Helper()
	if req.Header.Get("x-upp-personal-code") != "" {
		t.Errorf("%s sent a personal-code header, want none", what)
	}
}

// switchResultText names a SwitchResult, so that a failure is readable.
func switchResultText(r tara.SwitchResult) string {
	switch r {
	case tara.SwitchApplied:
		return "SwitchApplied"
	case tara.SwitchDenied:
		return "SwitchDenied"
	case tara.SwitchProtocol:
		return "SwitchProtocol"
	case tara.SwitchAmbiguous:
		return "SwitchAmbiguous"
	}
	return "unknown SwitchResult"
}

func TestLoginStart(t *testing.T) {
	cases := []struct {
		name       string
		origin     string
		wantOrigin string
		want       string
		wantHosts  []string
	}{
		{
			name:       "default origin",
			wantOrigin: "https://minu.terviseportaal.ee",
			want: "https://minu.terviseportaal.ee/sso/login?redirect_uri=" +
				"https%3A%2F%2Fminu.terviseportaal.ee%2Ftoolaud%2Fet%2F&ui_locales=et",
		},
		{
			name:       "custom origin",
			origin:     "https://health.test",
			wantOrigin: "https://health.test",
			want:       "https://health.test/sso/login?redirect_uri=https%3A%2F%2Fhealth.test%2Ftoolaud%2Fet%2F&ui_locales=et",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := New(Options{Origin: tc.origin})
			if got := svc.Origin(); got != tc.wantOrigin {
				t.Errorf("Origin() = %q, want %q", got, tc.wantOrigin)
			}
			if got := svc.LoginStart(); got != tc.want {
				t.Errorf("LoginStart() = %q, want %q", got, tc.want)
			}
			if got := svc.LoginHosts(); !reflect.DeepEqual(got, tc.wantHosts) {
				t.Errorf("LoginHosts() = %v, want %v", got, tc.wantHosts)
			}
		})
	}
}

func TestEndpointsValid(t *testing.T) {
	svc := newTestService()
	if err := tara.ValidateService(svc, false); err != nil {
		t.Fatalf("ValidateService() = %v, want nil", err)
	}

	want := []tara.Endpoint{
		{Name: "token-info", Method: "GET", Path: "/sso/token-info"},
		{Name: "refresh", Method: "GET", Path: "/sso/refresh", StateChanging: true},
		{Name: "current-user", Method: "GET", Path: "/api/auth/current-user", AgentReadable: true},
		{Name: "switch", Method: "PUT", Path: "/api/auth/current-user", StateChanging: true, SendOrigin: true},
		{Name: "representatives", Method: "GET", Path: "/api/auth/representatives", Query: []string{"type"}},
		{Name: "appointments", Method: "GET", Path: "/api/appointments", AgentReadable: true},
		{Name: "referrals", Method: "GET", Path: "/api/referrals", AgentReadable: true},
		{
			Name: "prescriptions", Method: "GET", Path: "/api/prescriptions",
			Query: []string{"startDate", "endDate", "requestTypes"}, AgentReadable: true,
		},
		{
			Name: "health-history", Method: "GET", Path: "/api/health-history",
			Query: []string{"startFrom", "dateTo"}, AgentReadable: true,
		},
		{Name: "health-history-item", Method: "GET", Path: "/api/health-history/{id}", AgentReadable: true},
		{Name: "immunizations", Method: "GET", Path: "/api/immunizations", AgentReadable: true},
		{
			Name: "immunization-recommendations", Method: "GET",
			Path: "/api/immunizations/recommendations", AgentReadable: true,
		},
		{Name: "dental-benefit", Method: "GET", Path: "/api/benefits/dental-benefit", AgentReadable: true},
		{
			Name: "dental-prosthesis-benefit", Method: "GET",
			Path: "/api/benefits/dental-prosthesis-benefit", AgentReadable: true,
		},
		{Name: "blood-type", Method: "GET", Path: "/api/dashboard/blood-type", AgentReadable: true},
		{Name: "quicklinks", Method: "GET", Path: "/api/dashboard/quicklinks", AgentReadable: true},
		{Name: "practitioner", Method: "GET", Path: "/api/settings/practitioner", AgentReadable: true},
		{Name: "contact-details", Method: "GET", Path: "/api/settings/contact-details", AgentReadable: true},
		{
			Name: "ehic", Method: "GET",
			Path: "/api/settings/european-health-insurance-card", AgentReadable: true,
		},
		{Name: "work-incapacity", Method: "GET", Path: "/api/work-incapacity", AgentReadable: true},
		{
			Name: "work-ability", Method: "GET", Path: "/api/work-ability",
			Query: []string{"startDate"}, AgentReadable: true,
		},
		{Name: "dental", Method: "GET", Path: "/api/dental", AgentReadable: true},
		{Name: "dental-visits", Method: "GET", Path: "/api/dental/visit", AgentReadable: true},
		{
			Name: "health-certificate", Method: "GET",
			Path: "/api/health-certificates/{id}", AgentReadable: true,
		},
		{
			Name: "digital-registry-services", Method: "GET",
			Path:          "/api/digital-registry/services",
			Query:         []string{"requestType", "excludePaid", "searchTerm"},
			AgentReadable: true,
		},
		{
			Name: "digital-registry-providers", Method: "GET",
			Path:  "/api/digital-registry/service-provider-county",
			Query: []string{"serviceCodeContains"}, AgentReadable: true,
		},
		{
			Name: "digital-registry-slots", Method: "POST",
			Path: "/api/digital-registry/slots/search", AgentReadable: true, SendOrigin: true,
		},
		{
			Name: "digital-registry-appointments", Method: "GET",
			Path:  "/api/digital-registry/appointments",
			Query: []string{"dateFrom", "dateTo"}, AgentReadable: true,
		},
		{
			Name: "patient-lookup", Method: "GET", Path: "/api/settings/patients/lookup",
			AgentReadable: true, OnlyTool: "book",
		},
		{
			Name: "dr-create-held", Method: "POST",
			Path:          "/api/digital-registry/dr-appointments/create-held",
			StateChanging: true, AgentWriteTool: "book", SendOrigin: true,
		},
		{
			Name: "dr-create", Method: "POST",
			Path:          "/api/digital-registry/dr-appointments/create",
			StateChanging: true, AgentWriteTool: "book", SendOrigin: true,
		},
		{
			Name: "dr-cancel", Method: "POST",
			Path:          "/api/digital-registry/appointments/cancel",
			StateChanging: true, AgentWriteTool: "cancel_appointment", SendOrigin: true,
		},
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

	wantAccept := map[string]string{
		"token-info":                    "*/*",
		"refresh":                       "*/*",
		"current-user":                  "*/*",
		"switch":                        "*/*",
		"representatives":               "*/*",
		"appointments":                  "*/*",
		"referrals":                     "*/*",
		"prescriptions":                 "application/vnd.health-portal.prescription.list+json; version=4.0; charset=utf-8",
		"health-history":                "*/*",
		"health-history-item":           "*/*",
		"immunizations":                 "*/*",
		"immunization-recommendations":  "*/*",
		"dental-benefit":                "*/*",
		"dental-prosthesis-benefit":     "application/vnd.health-portal.benefits.dental-prosthesis-benefit+json;version=1.0",
		"blood-type":                    "*/*",
		"quicklinks":                    "*/*",
		"practitioner":                  "application/vnd.health-portal.practitioner.details+json; version=2.0;charset=utf-8",
		"contact-details":               "*/*",
		"ehic":                          "*/*",
		"work-incapacity":               "application/vnd.health-portal.work.incapacity.list+json; version=2.0; charset=utf-8",
		"work-ability":                  "application/vnd.health-portal.work.ability.list+json; version=2.0; charset=utf-8",
		"dental":                        "*/*",
		"dental-visits":                 "*/*",
		"health-certificate":            "application/vnd.health-portal.health-certificate.details+json;version=1.0;charset=utf-8",
		"digital-registry-services":     "application/vnd.health-portal.digital-registry.service.list+json; version=2.0; charset=utf-8",
		"digital-registry-providers":    "*/*",
		"digital-registry-slots":        "application/vnd.health-portal.slots.search.response+json; version=5.0; charset=utf-8",
		"digital-registry-appointments": "application/vnd.health-portal.digital-registry.appointments-history+json; version=1.0; charset=utf-8",
		"patient-lookup":                "*/*",
		"dr-create-held":                "*/*",
		"dr-create":                     "*/*",
		"dr-cancel":                     "*/*",
	}
	if len(acceptHeaders) != len(wantAccept) {
		t.Fatalf("acceptHeaders has %d entries, want %d", len(acceptHeaders), len(wantAccept))
	}
	for name, accept := range wantAccept {
		if got := acceptHeaders[name]; got != accept {
			t.Errorf("acceptHeaders[%q] = %q, want %q", name, got, accept)
		}
	}
}

// TestEndpointsIsolated checks that a caller cannot change the declarations of
// every service instance by editing what Endpoints returned.
func TestEndpointsIsolated(t *testing.T) {
	first := newTestService().Endpoints()
	touched := 0
	for i := range first {
		if len(first[i].Query) == 0 {
			continue
		}
		first[i].Query[0] = "tampered"
		touched++
	}
	if touched == 0 {
		t.Fatalf("no endpoint declared a query parameter to tamper with")
	}

	second := newTestService().Endpoints()
	for _, ep := range second {
		for _, name := range ep.Query {
			if name == "tampered" {
				t.Fatalf("endpoint %q shares its query arguments with the caller", ep.Name)
			}
		}
	}
	// The declarations the tests rely on are unchanged as well.
	for _, ep := range second {
		if ep.Name != "prescriptions" {
			continue
		}
		want := []string{"startDate", "endDate", "requestTypes"}
		if !reflect.DeepEqual(ep.Query, want) {
			t.Errorf("prescriptions query = %v, want %v", ep.Query, want)
		}
	}
}

func TestLivenessAlive(t *testing.T) {
	fc := newTestClient(t)
	fc.On("token-info", 200, `{"expiresAt":1766000000,"amr":"smartid"}`)

	got, err := newTestService().Liveness(context.Background(), fc)
	if err != nil {
		t.Fatalf("Liveness() error = %v, want nil", err)
	}
	want := time.Unix(1766000000, 0)
	if !got.Equal(want) {
		t.Errorf("Liveness() = %v, want %v", got.UTC(), want.UTC())
	}
	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("Liveness() made %d requests, want 1", len(reqs))
	}
	if reqs[0].Endpoint != "token-info" {
		t.Errorf("Liveness() asked for %q, want %q", reqs[0].Endpoint, "token-info")
	}
	requireNoPersonalCode(t, "Liveness", reqs[0])
}

func TestLiveness401IsExpired(t *testing.T) {
	fc := newTestClient(t)
	fc.On("token-info", 401, `{"error":"SESSION_TIMEOUT"}`)

	_, err := newTestService().Liveness(context.Background(), fc)
	if !errors.Is(err, tara.ErrExpired) {
		t.Fatalf("Liveness() error = %v, want tara.ErrExpired", err)
	}
	if errors.Is(err, tara.ErrMaybeExpired) {
		t.Errorf("Liveness() error is ErrMaybeExpired, want ErrExpired")
	}
}

func TestLiveness403IsMaybeExpired(t *testing.T) {
	fc := newTestClient(t)
	fc.On("token-info", 403, `{"error":"FORBIDDEN"}`)

	_, err := newTestService().Liveness(context.Background(), fc)
	if !errors.Is(err, tara.ErrMaybeExpired) {
		t.Fatalf("Liveness() error = %v, want tara.ErrMaybeExpired", err)
	}
	if errors.Is(err, tara.ErrExpired) {
		t.Errorf("Liveness() error is ErrExpired, want ErrMaybeExpired")
	}
}

func TestLiveness500IsUpstream(t *testing.T) {
	fc := newTestClient(t)
	fc.On("token-info", 500, `{"error":"boom"}`)

	_, err := newTestService().Liveness(context.Background(), fc)
	if tara.CodeOf(err) != tara.CodeUpstream {
		t.Fatalf("Liveness() error = %v, want code %q", err, tara.CodeUpstream)
	}
	if want := "upstream_failure: unexpected status 500"; err.Error() != want {
		t.Errorf("Liveness() error text = %q, want %q", err.Error(), want)
	}
}

// TestLivenessBadBody checks that a body without a usable expiry is an
// upstream failure, never a zero time and never a success.
func TestLivenessBadBody(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{name: "not json", body: "not json at all"},
		{name: "no expiry", body: `{"amr":"smartid"}`},
		{name: "zero expiry", body: `{"expiresAt":0}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newTestClient(t)
			fc.On("token-info", 200, tc.body)

			got, err := newTestService().Liveness(context.Background(), fc)
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("Liveness() error = %v, want code %q", err, tara.CodeUpstream)
			}
			if !got.IsZero() {
				t.Errorf("Liveness() = %v with an error, want the zero time", got.UTC())
			}
		})
	}
}

func TestRefreshCallsRefreshThenTokenInfo(t *testing.T) {
	fc := newTestClient(t)
	fc.On("refresh", 200, "")
	fc.On("token-info", 200, `{"expiresAt":1766000300}`)

	got, err := newTestService().Refresh(context.Background(), fc)
	if err != nil {
		t.Fatalf("Refresh() error = %v, want nil", err)
	}
	want := time.Unix(1766000300, 0)
	if !got.Equal(want) {
		t.Errorf("Refresh() = %v, want %v", got.UTC(), want.UTC())
	}

	reqs := fc.Requests()
	if len(reqs) != 2 {
		t.Fatalf("Refresh() made %d requests, want 2", len(reqs))
	}
	if reqs[0].Endpoint != "refresh" || reqs[1].Endpoint != "token-info" {
		t.Errorf("Refresh() asked for %q then %q, want %q then %q",
			reqs[0].Endpoint, reqs[1].Endpoint, "refresh", "token-info")
	}
	for _, req := range reqs {
		requireNoPersonalCode(t, "Refresh", req)
	}
}

func TestCurrentSendsNoPersonalCode(t *testing.T) {
	fc := newTestClient(t)
	fc.On("current-user", 200,
		`{"idCode":"`+testPrincipal+`","name":"Mari Tamm","representationTypes":["SELF"],"roles":["PATIENT"]}`)

	got, err := newTestService().Current(context.Background(), fc)
	if err != nil {
		t.Fatalf("Current() error = %v, want nil", err)
	}
	taratest.RequireActor(t, "Current()", got, tara.Actor{
		ID: testPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF",
	})

	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("Current() made %d requests, want 1", len(reqs))
	}
	if reqs[0].Endpoint != "current-user" {
		t.Errorf("Current() asked for %q, want %q", reqs[0].Endpoint, "current-user")
	}
	requireNoPersonalCode(t, "Current", reqs[0])
}

func TestCurrentEmptyIDCode(t *testing.T) {
	fc := newTestClient(t)
	fc.On("current-user", 200, `{"name":"Mari Tamm","representationTypes":["SELF"]}`)

	got, err := newTestService().Current(context.Background(), fc)
	if tara.CodeOf(err) != tara.CodeUpstream {
		t.Fatalf("Current() error = %v, want code %q", err, tara.CodeUpstream)
	}
	if got.ID != "" {
		t.Errorf("Current() returned an identity together with an error")
	}
}

func TestSwitchRequest(t *testing.T) {
	fc := newTestClient(t)
	fc.On("switch", 200, "")

	got, err := newTestService().Switch(context.Background(), fc, testChild)
	if err != nil {
		t.Fatalf("Switch() error = %v, want nil", err)
	}
	if got != tara.SwitchApplied {
		t.Fatalf("Switch() = %s, want SwitchApplied", switchResultText(got))
	}

	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("Switch() made %d requests, want 1", len(reqs))
	}
	req := reqs[0]
	if req.Endpoint != "switch" {
		t.Errorf("Switch() asked for %q, want %q", req.Endpoint, "switch")
	}
	if got, want := req.Header.Get("Content-Type"),
		"application/vnd.health-portal.current-user.put-request+json;version=1.0;charset=utf-8"; got != want {
		t.Errorf("Switch() Content-Type = %q, want %q", got, want)
	}
	if got := req.Header.Get("Accept"); got != "*/*" {
		t.Errorf("Switch() Accept = %q, want %q", got, "*/*")
	}
	wantBody := `{"id":{"root":"1.3.6.1.4.1.28284.6.2.2.1","extension":"` + testChild + `"}}`
	if got := string(req.Body); got != wantBody {
		t.Errorf("Switch() body = %s, want %s", got, wantBody)
	}
	if got := req.Header.Get("Origin"); got != newTestService().Origin() {
		t.Errorf("Switch() Origin = %q, want the declared portal origin", got)
	}
	requireNoPersonalCode(t, "Switch", req)
}

func TestSwitchStatusMapping(t *testing.T) {
	answer := func(status int) func(*taratest.FakeClient) {
		return func(fc *taratest.FakeClient) { fc.On("switch", status, "") }
	}
	cases := []struct {
		name      string
		id        string
		setup     func(*taratest.FakeClient)
		want      tara.SwitchResult
		wantErr   string // "none", "maybe-expired", "upstream" or "transport"
		wantText  string
		wantCalls int
	}{
		{name: "200", id: testChild, setup: answer(200), want: tara.SwitchApplied, wantErr: "none", wantCalls: 1},
		{name: "204", id: testChild, setup: answer(204), want: tara.SwitchApplied, wantErr: "none", wantCalls: 1},
		{name: "206", id: testChild, setup: answer(206), want: tara.SwitchApplied, wantErr: "none", wantCalls: 1},
		{name: "404", id: testChild, setup: answer(404), want: tara.SwitchDenied, wantErr: "none", wantCalls: 1},
		{name: "400", id: testChild, setup: answer(400), want: tara.SwitchProtocol, wantErr: "none", wantCalls: 1},
		{name: "406", id: testChild, setup: answer(406), want: tara.SwitchProtocol, wantErr: "none", wantCalls: 1},
		{name: "415", id: testChild, setup: answer(415), want: tara.SwitchProtocol, wantErr: "none", wantCalls: 1},
		{
			name: "401", id: testChild, setup: answer(401),
			want: tara.SwitchAmbiguous, wantErr: "maybe-expired", wantCalls: 1,
		},
		{
			name: "403", id: testChild, setup: answer(403),
			want: tara.SwitchAmbiguous, wantErr: "maybe-expired", wantCalls: 1,
		},
		{
			name: "429", id: testChild, setup: answer(429),
			want: tara.SwitchAmbiguous, wantErr: "upstream",
			wantText: "upstream_failure: unexpected status 429", wantCalls: 1,
		},
		{
			name: "500", id: testChild, setup: answer(500),
			want: tara.SwitchAmbiguous, wantErr: "upstream",
			wantText: "upstream_failure: unexpected status 500", wantCalls: 1,
		},
		{
			name: "broken connection", id: testChild,
			setup:     func(fc *taratest.FakeClient) { fc.FailTransport("switch") },
			want:      tara.SwitchAmbiguous,
			wantErr:   "transport",
			wantCalls: 1,
		},
		{name: "empty id", id: "", setup: nil, want: tara.SwitchProtocol, wantErr: "none", wantCalls: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newTestClient(t)
			if tc.setup != nil {
				tc.setup(fc)
			}
			got, err := newTestService().Switch(context.Background(), fc, tc.id)
			if got != tc.want {
				t.Errorf("Switch() = %s, want %s", switchResultText(got), switchResultText(tc.want))
			}
			switch tc.wantErr {
			case "none":
				if err != nil {
					t.Fatalf("Switch() error = %v, want nil", err)
				}
			case "maybe-expired":
				if !errors.Is(err, tara.ErrMaybeExpired) {
					t.Fatalf("Switch() error = %v, want tara.ErrMaybeExpired", err)
				}
			case "upstream":
				if tara.CodeOf(err) != tara.CodeUpstream {
					t.Fatalf("Switch() error = %v, want code %q", err, tara.CodeUpstream)
				}
				if err.Error() != tc.wantText {
					t.Errorf("Switch() error text = %q, want %q", err.Error(), tc.wantText)
				}
			case "transport":
				if !errors.Is(err, tara.ErrTransport) || tara.CodeOf(err) != tara.CodeUpstream {
					t.Fatalf("Switch() error = %v, want an upstream transport failure", err)
				}
				if errors.Is(err, tara.ErrMaybeExpired) {
					t.Errorf("Switch() error is ErrMaybeExpired, want a transport failure")
				}
			default:
				t.Fatalf("test case %q has no valid wantErr", tc.name)
			}
			if n := len(fc.Requests()); n != tc.wantCalls {
				t.Errorf("Switch() made %d requests, want %d", n, tc.wantCalls)
			}
		})
	}
}

func TestListActors(t *testing.T) {
	t.Run("principal and children", func(t *testing.T) {
		fc := newTestClient(t)
		fc.On("current-user", 200,
			`{"idCode":"`+testPrincipal+`","name":"Mari Tamm","representationTypes":["SELF"]}`)
		// The first representative carries an idCode that differs from the
		// extension of its id: the idCode wins.
		fc.On("representatives", 200, `{"result":[`+
			`{"id":{"root":"1.3.6.1.4.1.28284.6.2.2.1","extension":"`+testChildExtension+`"},`+
			`"givenName":"Jaan","familyName":"Tamm","idCode":"`+testChild+`","types":["CHILD1"]},`+
			`{"id":{"root":"1.3.6.1.4.1.28284.6.2.2.1","extension":"`+testChildTwo+`"},`+
			`"givenName":"Kati","familyName":"Tamm","types":["CHILD2"]}]}`)

		got, err := newTestService().ListActors(context.Background(), fc)
		if err != nil {
			t.Fatalf("ListActors() error = %v, want nil", err)
		}
		want := []tara.Actor{
			{ID: testPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
			{ID: testChild, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1"},
			{ID: testChildTwo, Name: "Kati Tamm", Kind: "person", Relation: "CHILD2"},
		}
		if len(got) != len(want) {
			t.Fatalf("ListActors() returned %d actors, want %d", len(got), len(want))
		}
		for i := range want {
			taratest.RequireActor(t, "ListActors()", got[i], want[i])
		}

		reqs := fc.Requests()
		if len(reqs) != 2 {
			t.Fatalf("ListActors() made %d requests, want 2", len(reqs))
		}
		if reqs[0].Endpoint != "current-user" || reqs[1].Endpoint != "representatives" {
			t.Errorf("ListActors() asked for %q then %q, want %q then %q",
				reqs[0].Endpoint, reqs[1].Endpoint, "current-user", "representatives")
		}
		if got, want := reqs[1].Query.Get("type"),
			"TRUST,GRD,CHILD,TRUSTEE,GUARDIAN,MOTHER,FATHER"; got != want {
			t.Errorf("representatives query type = %q, want %q", got, want)
		}
		requireNoPersonalCode(t, "ListActors current-user", reqs[0])
		if reqs[1].Header.Get("x-upp-personal-code") != testPrincipal {
			t.Errorf("representatives request did not carry the principal's code")
		}
	})

	t.Run("principal without a relation", func(t *testing.T) {
		fc := newTestClient(t)
		fc.On("current-user", 200, `{"idCode":"`+testPrincipal+`","name":"Mari Tamm"}`)
		fc.On("representatives", 200, `{"result":[]}`)

		got, err := newTestService().ListActors(context.Background(), fc)
		if err != nil {
			t.Fatalf("ListActors() error = %v, want nil", err)
		}
		if len(got) != 1 {
			t.Fatalf("ListActors() returned %d actors, want 1", len(got))
		}
		// E4-T2 step 9: the principal is the first actor and its relation is SELF,
		// whatever the portal's current-user answer leaves out.
		taratest.RequireActor(t, "ListActors()", got[0], tara.Actor{
			ID: testPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF",
		})
	})
}

func TestErrorsCarryNoBody(t *testing.T) {
	cases := []struct {
		name     string
		endpoint string
		call     func(*Service, *taratest.FakeClient) error
	}{
		{
			name:     "Current",
			endpoint: "current-user",
			call: func(s *Service, fc *taratest.FakeClient) error {
				_, err := s.Current(context.Background(), fc)
				return err
			},
		},
		{
			name:     "Liveness",
			endpoint: "token-info",
			call: func(s *Service, fc *taratest.FakeClient) error {
				_, err := s.Liveness(context.Background(), fc)
				return err
			},
		},
		{
			name:     "Refresh",
			endpoint: "refresh",
			call: func(s *Service, fc *taratest.FakeClient) error {
				_, err := s.Refresh(context.Background(), fc)
				return err
			},
		},
		{
			name:     "Switch",
			endpoint: "switch",
			call: func(s *Service, fc *taratest.FakeClient) error {
				_, err := s.Switch(context.Background(), fc, testChild)
				return err
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newTestClient(t)
			fc.On(tc.endpoint, 500, `{"detail":"`+testMarker+`"}`)

			err := tc.call(newTestService(), fc)
			if err == nil {
				t.Fatalf("%s() error = nil, want a failure", tc.name)
			}
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Errorf("%s() error = %v, want code %q", tc.name, err, tara.CodeUpstream)
			}
			if strings.Contains(err.Error(), testMarker) {
				t.Errorf("%s() error text carries the response body", tc.name)
			}
		})
	}
}

// TestNilClient checks that a plugin given no client refuses instead of
// panicking on a nil interface. A switch that was never sent reports the same
// pair as any other switch whose outcome is unknown.
func TestNilClient(t *testing.T) {
	svc := newTestService()
	ctx := context.Background()
	var c tara.Client

	cases := []struct {
		name string
		call func() error
	}{
		{name: "Liveness", call: func() error { _, err := svc.Liveness(ctx, c); return err }},
		{name: "Refresh", call: func() error { _, err := svc.Refresh(ctx, c); return err }},
		{name: "CompleteLogin", call: func() error { _, _, err := svc.CompleteLogin(ctx, c); return err }},
		{name: "Current", call: func() error { _, err := svc.Current(ctx, c); return err }},
		{name: "ListActors", call: func() error { _, err := svc.ListActors(ctx, c); return err }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(); tara.CodeOf(err) != tara.CodeBadRequest {
				t.Errorf("%s() error = %v, want code %q", tc.name, err, tara.CodeBadRequest)
			}
		})
	}

	t.Run("Switch", func(t *testing.T) {
		res, err := svc.Switch(ctx, c, testChild)
		if res != tara.SwitchAmbiguous {
			t.Errorf("Switch() = %s, want SwitchAmbiguous", switchResultText(res))
		}
		if tara.CodeOf(err) != tara.CodeBadRequest {
			t.Errorf("Switch() error = %v, want code %q", err, tara.CodeBadRequest)
		}
	})
}

func TestCompleteLogin(t *testing.T) {
	fc := newTestClient(t)
	fc.On("current-user", 200,
		`{"idCode":"`+testPrincipal+`","name":"Mari Tamm","representationTypes":["SELF"]}`)
	fc.On("token-info", 200, `{"expiresAt":1766000000}`)

	principal, expiresAt, err := newTestService().CompleteLogin(context.Background(), fc)
	if err != nil {
		t.Fatalf("CompleteLogin() error = %v, want nil", err)
	}
	taratest.RequireActor(t, "CompleteLogin()", principal, tara.Actor{
		ID: testPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF",
	})
	if want := time.Unix(1766000000, 0); !expiresAt.Equal(want) {
		t.Errorf("CompleteLogin() expiry = %v, want %v", expiresAt.UTC(), want.UTC())
	}
	reqs := fc.Requests()
	if len(reqs) != 2 {
		t.Fatalf("CompleteLogin() made %d request(s), want 2", len(reqs))
	}
	if reqs[0].Endpoint != "current-user" || reqs[1].Endpoint != "token-info" {
		t.Errorf("CompleteLogin() asked for %q then %q, want current-user then token-info",
			reqs[0].Endpoint, reqs[1].Endpoint)
	}

	fc.On("token-info", 401, "")
	if _, _, err := newTestService().CompleteLogin(context.Background(), fc); !errors.Is(err, tara.ErrExpired) {
		t.Errorf("CompleteLogin() with a dead session = %v, want tara.ErrExpired", err)
	}
}

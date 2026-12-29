package ska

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

// The synthetic identity and marker the tests use. They are not real personal
// data and no failure message prints the identity.
const (
	testSubjectCode = "48001010001"
	testSubjectName = "MARI MAASIKAS"
	// testMarker is what a leaked response body is recognised by.
	testMarker = "TOPSECRET"
)

// newTestService is the plugin under test with the production origin.
func newTestService() *Service { return New(Options{}) }

// declaredEndpoints are the endpoints these tests configure answers for.
var declaredEndpoints = []string{
	"userinfo", "extend", "benefits", "benefit", "payments", "payment",
	"allowance_planning", "paternity_leave", "seniority", "pension_data",
	"funded_visibility", "funded_pension", "disability_applications",
	"disability_qualifications", "pension_applications", "alimony_reports",
	"maintenance_eligibility", "inbox", "inquiry_inbox", "message_subjects",
	"inquiry_new", "inquiry_reply", "documents_incoming", "documents_other",
	"child_leave_planning", "child_leave_meta", "child_leave_accounts",
	"child_leave_employers", "child_leave_plan",
}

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

// newToolClient is the read-grant whoami client a tool handler receives.
func newToolClient(t *testing.T) *taratest.FakeClient {
	t.Helper()
	svc := newTestService()
	requireDeclared(t, svc)
	return taratest.NewToolClient(svc, "whoami", false)
}

// wantExpiry is the sessionExpiry of testdata/userinfo.json in milliseconds.
var wantExpiry = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

func TestLoginStart(t *testing.T) {
	cases := []struct {
		name       string
		origin     string
		wantOrigin string
		wantStart  string
	}{
		{
			name:       "default origin",
			wantOrigin: "https://iseteenindus.sotsiaalkindlustusamet.ee",
			wantStart:  "https://iseteenindus.sotsiaalkindlustusamet.ee/auth/login",
		},
		{
			name:       "custom origin",
			origin:     "https://ska.test",
			wantOrigin: "https://ska.test",
			wantStart:  "https://ska.test/auth/login",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := New(Options{Origin: tc.origin})
			if got := svc.Name(); got != "ska" {
				t.Errorf("Name() = %q, want %q", got, "ska")
			}
			if got := svc.Title(); got != "Sotsiaalkindlustusamet" {
				t.Errorf("Title() = %q, want %q", got, "Sotsiaalkindlustusamet")
			}
			if got := svc.Origin(); got != tc.wantOrigin {
				t.Errorf("Origin() = %q, want %q", got, tc.wantOrigin)
			}
			if got := svc.LoginStart(); got != tc.wantStart {
				t.Errorf("LoginStart() = %q, want %q", got, tc.wantStart)
			}
			if got := svc.LoginHosts(); len(got) != 0 {
				t.Errorf("LoginHosts() has %d host(s), want none", len(got))
			}
		})
	}
}

func TestEndpointsValid(t *testing.T) {
	svc := newTestService()
	if err := tara.ValidateService(svc, false); err != nil {
		t.Fatalf("ValidateService() error (%T), want nil", err)
	}
	want := []tara.Endpoint{
		{Name: "userinfo", Method: "GET", Path: "/auth/session/userinfo", AgentReadable: true},
		{Name: "extend", Method: "GET", Path: "/auth/session/userinfo",
			Query: []string{"userActive"}, StateChanging: true},
		{Name: "benefits", Method: "GET", Path: "/auth/gateway/benefit/portal/api/benefits",
			AgentReadable: true, OnlyTool: "benefits"},
		{Name: "benefit", Method: "GET", Path: "/auth/gateway/benefit/portal/api/benefits/{id}",
			AgentReadable: true, OnlyTool: "benefits"},
		{Name: "payments", Method: "GET", Path: "/auth/gateway/parental-benefit/portal/api/payout-notice/all",
			Query: []string{"page", "size", "sort"}, AgentReadable: true, OnlyTool: "payments"},
		{Name: "payment", Method: "GET", Path: "/auth/gateway/parental-benefit/portal/api/payout-notice/{id}",
			AgentReadable: true, OnlyTool: "payments"},
		{Name: "allowance_planning", Method: "GET",
			Path:          "/auth/gateway/dashboard/portal/api/allowance-planning",
			AgentReadable: true, OnlyTool: "leave_days"},
		{Name: "child_leave_planning", Method: "GET",
			Path:          "/auth/gateway/dashboard/portal/api/allowance-planning",
			AgentReadable: true, OnlyTool: "plan_child_leave"},
		{Name: "child_leave_meta", Method: "GET",
			Path:          "/auth/gateway/parental-benefit/portal/api/allowances/child-leave-allowance-plan-meta-info",
			Query:         []string{"subjectId"},
			AgentReadable: true, OnlyTool: "plan_child_leave"},
		{Name: "child_leave_accounts", Method: "GET",
			Path:          "/auth/gateway/parental-benefit/portal/api/allowances/allowance-creation-bank-accounts",
			AgentReadable: true, OnlyTool: "plan_child_leave"},
		{Name: "child_leave_employers", Method: "GET",
			Path:          "/auth/gateway/parental-benefit/portal/api/allowances/allowance-creation-employers",
			Query:         []string{"receiverId"},
			AgentReadable: true, OnlyTool: "plan_child_leave"},
		{Name: "child_leave_plan", Method: "POST",
			Path:           "/auth/gateway/parental-benefit/portal/api/allowances",
			StateChanging:  true,
			AgentWriteTool: "plan_child_leave",
			AcceptAny2xx:   true,
			ValidateBody:   validatePlanChildLeaveBody},
		{Name: "paternity_leave", Method: "GET",
			Path:          "/auth/gateway/familyallowance/portal/api/paternity-leave",
			AgentReadable: true, OnlyTool: "leave_days"},
		{Name: "seniority", Method: "GET",
			Path:          "/auth/gateway/pension-seniority/portal/api/qualifying-periods/seniority-total",
			AgentReadable: true, OnlyTool: "pension"},
		{Name: "pension_data", Method: "GET",
			Path:          "/auth/gateway/pension-application/portal/api/applicant/pension-data",
			AgentReadable: true, OnlyTool: "pension"},
		{Name: "funded_visibility", Method: "GET",
			Path:          "/auth/gateway/funded-pension-payments/portal/api/benefit/visibility",
			AgentReadable: true, OnlyTool: "pension"},
		{Name: "funded_pension", Method: "GET",
			Path:          "/auth/gateway/funded-pension-payments/portal/api/benefit/list",
			AgentReadable: true, OnlyTool: "pension"},
		{Name: "disability_applications", Method: "GET",
			Path:          "/auth/gateway/disability-application/portal/api/applications",
			AgentReadable: true, OnlyTool: "applications"},
		{Name: "disability_qualifications", Method: "GET",
			Path:          "/auth/gateway/disability-application/portal/api/qualifications",
			AgentReadable: true, OnlyTool: "applications"},
		{Name: "pension_applications", Method: "GET",
			Path:          "/auth/gateway/pension-application/portal/api/applications",
			AgentReadable: true, OnlyTool: "applications"},
		{Name: "alimony_reports", Method: "GET",
			Path:          "/auth/gateway/maintenance-allowance/portal/api/alimony-reports",
			AgentReadable: true, OnlyTool: "applications"},
		{Name: "maintenance_eligibility", Method: "GET",
			Path:          "/auth/gateway/maintenance-allowance/portal/api/alimony-reports/eligibility",
			AgentReadable: true, OnlyTool: "applications"},
		{Name: "inbox", Method: "GET",
			Path:          "/auth/gateway/client-inquiry/portal/api/inbox",
			Query:         []string{"page", "size"},
			AgentReadable: true, OnlyTool: "inbox"},
		{Name: "inquiry_inbox", Method: "GET",
			Path:          "/auth/gateway/client-inquiry/portal/api/inbox",
			Query:         []string{"page", "size"},
			AgentReadable: true, OnlyTool: "send_inquiry"},
		{Name: "message_subjects", Method: "GET",
			Path:          "/auth/gateway/client-inquiry/portal/api/message-subjects",
			AgentReadable: true, OnlyTool: "send_inquiry"},
		{Name: "inquiry_new", Method: "POST",
			Path:              "/auth/gateway/client-inquiry/portal/api/inbox/new",
			StateChanging:     true,
			AgentWriteTool:    "send_inquiry",
			AcceptAny2xx:      true,
			MultipartJSONPart: "message",
			ValidateBody:      validateNewInquiryBody},
		{Name: "inquiry_reply", Method: "POST",
			Path:              "/auth/gateway/client-inquiry/portal/api/inbox/{id}/reply",
			StateChanging:     true,
			AgentWriteTool:    "send_inquiry",
			AcceptAny2xx:      true,
			MultipartJSONPart: "reply",
			ValidateBody:      validateReplyInquiryBody},
		{Name: "documents_incoming", Method: "GET",
			Path:          "/auth/gateway/document-management/portal/api/documents/incoming",
			Query:         []string{"page", "size"},
			AgentReadable: true, OnlyTool: "inbox"},
		{Name: "documents_other", Method: "GET",
			Path:          "/auth/gateway/document-management/portal/api/documents/other",
			Query:         []string{"page", "size"},
			AgentReadable: true, OnlyTool: "inbox"},
	}
	got := svc.Endpoints()
	if len(got) != len(want) {
		t.Fatalf("Endpoints() has %d endpoints, want %d", len(got), len(want))
	}
	for i := range want {
		gotBody := got[i].ValidateBody != nil
		wantBody := want[i].ValidateBody != nil
		if gotBody != wantBody {
			t.Errorf("Endpoints()[%d] ValidateBody present = %v, want %v", i, gotBody, wantBody)
		}
		gotEP, wantEP := got[i], want[i]
		gotEP.ValidateBody, wantEP.ValidateBody = nil, nil
		if !reflect.DeepEqual(gotEP, wantEP) {
			t.Errorf("Endpoints()[%d] = %+v, want %+v", i, gotEP, wantEP)
		}
	}
}

func TestCompleteLogin(t *testing.T) {
	fc := newTestClient(t)
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))

	actor, expiresAt, err := newTestService().CompleteLogin(context.Background(), fc)
	if err != nil {
		t.Fatalf("CompleteLogin() returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireActor(t, "CompleteLogin()", actor, tara.Actor{
		ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF",
	})
	if !expiresAt.Equal(wantExpiry) {
		t.Errorf("CompleteLogin() expiry = %s, want %s",
			expiresAt.UTC().Format(time.RFC3339), wantExpiry.Format(time.RFC3339))
	}
	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("CompleteLogin() made %d request(s), want 1", len(reqs))
	}
	if reqs[0].Endpoint != "userinfo" {
		t.Errorf("CompleteLogin() asked for %q, want %q", reqs[0].Endpoint, "userinfo")
	}
	requireSKARequest(t, "CompleteLogin()", reqs[0])
}

func TestLivenessAlive(t *testing.T) {
	fc := newTestClient(t)
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))

	expiresAt, err := newTestService().Liveness(context.Background(), fc)
	if err != nil {
		t.Fatalf("Liveness() returned an error (code %q)", tara.CodeOf(err))
	}
	if !expiresAt.Equal(wantExpiry) {
		t.Errorf("Liveness() expiry = %s, want %s",
			expiresAt.UTC().Format(time.RFC3339), wantExpiry.Format(time.RFC3339))
	}
	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("Liveness() made %d request(s), want 1", len(reqs))
	}
	if reqs[0].Endpoint != "userinfo" {
		t.Errorf("Liveness() asked for %q, want %q", reqs[0].Endpoint, "userinfo")
	}
	requireSKARequest(t, "Liveness()", reqs[0])
}

func TestRefreshExtends(t *testing.T) {
	fc := newTestClient(t)
	fc.On("extend", 200, taratest.Testdata(t, "userinfo.json"))

	expiresAt, err := newTestService().Refresh(context.Background(), fc)
	if err != nil {
		t.Fatalf("Refresh() returned an error (code %q)", tara.CodeOf(err))
	}
	if !expiresAt.Equal(wantExpiry) {
		t.Errorf("Refresh() expiry = %s, want %s",
			expiresAt.UTC().Format(time.RFC3339), wantExpiry.Format(time.RFC3339))
	}
	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("Refresh() made %d request(s), want 1", len(reqs))
	}
	if reqs[0].Endpoint != "extend" {
		t.Errorf("Refresh() asked for %q, want %q", reqs[0].Endpoint, "extend")
	}
	if got := reqs[0].Query.Get("userActive"); got != "true" {
		t.Errorf("Refresh() userActive = %q, want %q", got, "true")
	}
	requireSKARequest(t, "Refresh()", reqs[0])
}

func TestSessionStatusErrors(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		method     string
		wantCode   tara.Code
		wantExpire bool
		wantMaybe  bool
		wantText   string
	}{
		{name: "login 401", status: 401, method: "CompleteLogin", wantExpire: true},
		{name: "login 403", status: 403, method: "CompleteLogin", wantMaybe: true},
		{name: "login 500", status: 500, body: `{"detail":"` + testMarker + `"}`,
			method: "CompleteLogin", wantCode: tara.CodeUpstream, wantText: "upstream_failure: unexpected status 500"},
		{name: "login html", status: 200, body: `<html>` + testMarker + `</html>`,
			method: "CompleteLogin", wantCode: tara.CodeUpstream, wantText: "upstream_failure: unreadable answer"},
		{name: "login missing expiry", status: 200,
			body:   `{"name":"` + testSubjectName + `","personalCode":"EE` + testSubjectCode + `"}`,
			method: "CompleteLogin", wantCode: tara.CodeUpstream, wantText: "upstream_failure: unreadable answer"},
		{name: "liveness 401", status: 401, method: "Liveness", wantExpire: true},
		{name: "liveness 403", status: 403, method: "Liveness", wantMaybe: true},
		{name: "liveness 500", status: 500, body: `{"detail":"` + testMarker + `"}`,
			method: "Liveness", wantCode: tara.CodeUpstream, wantText: "upstream_failure: unexpected status 500"},
		{name: "liveness null body", status: 200, body: `null`,
			method: "Liveness", wantCode: tara.CodeUpstream, wantText: "upstream_failure: unreadable answer"},
		{name: "liveness html", status: 200, body: `<html>` + testMarker + `</html>`,
			method: "Liveness", wantCode: tara.CodeUpstream, wantText: "upstream_failure: unreadable answer"},
		{name: "liveness invalid code", status: 200,
			body: `{"name":"` + testSubjectName + `","personalCode":"EE123",` +
				`"sessionExpiry":1893456000000}`,
			method: "Liveness", wantCode: tara.CodeUpstream, wantText: "upstream_failure: unreadable answer"},
		{name: "liveness missing name", status: 200,
			body:   `{"personalCode":"EE` + testSubjectCode + `","sessionExpiry":1893456000000}`,
			method: "Liveness", wantCode: tara.CodeUpstream, wantText: "upstream_failure: unreadable answer"},
		{name: "refresh 401", status: 401, method: "Refresh", wantExpire: true},
		{name: "refresh 403", status: 403, method: "Refresh", wantMaybe: true},
		{name: "refresh 500", status: 500, body: `{"detail":"` + testMarker + `"}`,
			method: "Refresh", wantCode: tara.CodeUpstream, wantText: "upstream_failure: unexpected status 500"},
		{name: "refresh html", status: 200, body: `<html>` + testMarker + `</html>`,
			method: "Refresh", wantCode: tara.CodeUpstream, wantText: "upstream_failure: unreadable answer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newTestClient(t)
			endpoint := "userinfo"
			if tc.method == "Refresh" {
				endpoint = "extend"
			}
			if tc.status == 401 || tc.status == 403 || tc.method == "Refresh" {
				fc.On(endpoint, tc.status, tc.body)
			} else {
				fc.On("userinfo", tc.status, tc.body)
			}
			svc := newTestService()
			var err error
			var actor tara.Actor
			var expiresAt time.Time
			switch tc.method {
			case "CompleteLogin":
				actor, expiresAt, err = svc.CompleteLogin(context.Background(), fc)
			case "Liveness":
				expiresAt, err = svc.Liveness(context.Background(), fc)
			case "Refresh":
				expiresAt, err = svc.Refresh(context.Background(), fc)
			default:
				t.Fatalf("test case has an unknown method")
			}
			if err == nil {
				t.Fatalf("%s() accepted a rejected or malformed answer", tc.method)
			}
			if tc.wantExpire && !errors.Is(err, tara.ErrExpired) {
				t.Errorf("%s() error = %v, want tara.ErrExpired", tc.method, err)
			}
			if tc.wantMaybe && !errors.Is(err, tara.ErrMaybeExpired) {
				t.Errorf("%s() error = %v, want tara.ErrMaybeExpired", tc.method, err)
			}
			if tc.wantCode != "" && tara.CodeOf(err) != tc.wantCode {
				t.Errorf("%s() error code = %q, want %q", tc.method, tara.CodeOf(err), tc.wantCode)
			}
			if tc.wantText != "" && err.Error() != tc.wantText {
				t.Errorf("%s() error text = %q, want %q", tc.method, err.Error(), tc.wantText)
			}
			if strings.Contains(err.Error(), testMarker) {
				t.Errorf("%s() error text carries the response body", tc.method)
			}
			if actor != (tara.Actor{}) || !expiresAt.IsZero() {
				t.Errorf("%s() returned a result together with an error", tc.method)
			}
		})
	}
}

// reportedSelf is one staged self report a fake reporter received.
type reportedSelf struct {
	actor tara.Actor
	phone string
}

// reportClient records every self report the plugin stages.
type reportClient struct {
	*taratest.FakeClient
	mu      sync.Mutex
	reports []reportedSelf
}

func (c *reportClient) ReportSelf(actor tara.Actor, phoneHint string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reports = append(c.reports, reportedSelf{actor: actor, phone: phoneHint})
	return nil
}

func (c *reportClient) takeReports() []reportedSelf {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := append([]reportedSelf(nil), c.reports...)
	c.reports = nil
	return out
}

func requireReportedSelf(t *testing.T, what string, reports []reportedSelf, want tara.Actor) {
	t.Helper()
	if len(reports) != 1 {
		t.Fatalf("%s reported %d self observation(s), want 1", what, len(reports))
	}
	if reports[0].actor.ID != want.ID || reports[0].actor.Name != want.Name ||
		reports[0].actor.Kind != want.Kind || reports[0].actor.Relation != want.Relation {
		t.Errorf("%s reported a different identity", what)
	}
	if reports[0].phone != "" {
		t.Errorf("%s reported a phone hint, want none", what)
	}
}

func TestRegistrySelfReports(t *testing.T) {
	owner := tara.Actor{
		ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF",
	}
	for _, method := range []string{"CompleteLogin", "Liveness", "Refresh"} {
		t.Run(method, func(t *testing.T) {
			fc := newTestClient(t)
			rc := &reportClient{FakeClient: fc}
			endpoint := "userinfo"
			if method == "Refresh" {
				endpoint = "extend"
			}
			fc.On(endpoint, 200, taratest.Testdata(t, "userinfo.json"))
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
			if err != nil {
				t.Fatalf("%s() error code %q, want nil", method, tara.CodeOf(err))
			}
			requireReportedSelf(t, method, rc.takeReports(), owner)
		})
	}

	t.Run("whoami", func(t *testing.T) {
		fc := newToolClient(t)
		rc := &reportClient{FakeClient: fc}
		fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
		op := taratest.NewOp(fc, owner, owner)
		op.Client = rc
		if _, err := newTestService().handleWhoami(context.Background(), op, []byte(`{}`)); err != nil {
			t.Fatalf("whoami error code %q, want nil", tara.CodeOf(err))
		}
		requireReportedSelf(t, "whoami", rc.takeReports(), owner)
	})

	t.Run("malformed answer reports nothing", func(t *testing.T) {
		fc := newTestClient(t)
		rc := &reportClient{FakeClient: fc}
		fc.On("userinfo", 200, `<html>`+testMarker+`</html>`)
		if _, err := newTestService().Liveness(context.Background(), rc); err == nil {
			t.Fatal("Liveness() accepted an HTML answer")
		}
		if got := len(rc.takeReports()); got != 0 {
			t.Errorf("malformed answer reported %d self observation(s), want 0", got)
		}
	})
}

package rahvastikuregister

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

// The synthetic identity and marker the tests use. They are not real personal
// data and no failure message prints the identity.
const (
	testSubjectCode = "48001010001"
	testSubjectName = "MARI MAASIKAS"
	testMarker      = "RR-SECRET-MARKER"
)

func newTestService() *Service { return New(Options{}) }

var declaredEndpoints = []string{
	"account", "applicant_people", "person_data", "properties",
	"applications", "notices", "data_use", "restrictions",
	"restriction_applicants", "restriction_list", "restriction_set",
	"residence_applications", "residence_detail", "residence_confirm", "residence_cancel",
	"renew",
}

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

func newServiceClient(t *testing.T) *taratest.FakeClient {
	t.Helper()
	svc := newTestService()
	requireDeclared(t, svc)
	return taratest.NewFakeClient(svc, false)
}

func newWhoamiClient(t *testing.T) *taratest.FakeClient {
	t.Helper()
	svc := newTestService()
	requireDeclared(t, svc)
	return taratest.NewToolClient(svc, "whoami", false)
}

func requireAccountRequest(t *testing.T, what string, req tara.Request) {
	t.Helper()
	if req.Endpoint != "account" {
		t.Errorf("%s asked for %q, want account", what, req.Endpoint)
	}
	if got := req.Header.Get("Accept"); got != acceptJSON {
		t.Errorf("%s Accept = %q, want %q", what, got, acceptJSON)
	}
	if req.Body != nil {
		t.Errorf("%s sent a body, want none", what)
	}
}

func TestLoginStart(t *testing.T) {
	cases := []struct {
		name       string
		origin     string
		wantOrigin string
		wantStart  string
	}{
		{
			name:       "default origin",
			wantOrigin: "https://www.rahvastikuregister.ee",
			wantStart:  "https://www.rahvastikuregister.ee/oauth2/authorization/oidc?ui_locales=et",
		},
		{
			name:       "custom origin",
			origin:     "https://rr.test",
			wantOrigin: "https://rr.test",
			wantStart:  "https://rr.test/oauth2/authorization/oidc?ui_locales=et",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := New(Options{Origin: tc.origin})
			if got := svc.Name(); got != "rahvastikuregister" {
				t.Errorf("Name() = %q, want rahvastikuregister", got)
			}
			if got := svc.Title(); got != "Rahvastikuregister" {
				t.Errorf("Title() = %q, want Rahvastikuregister", got)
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
		{Name: "account", Method: "GET", Path: "/api/account", AgentReadable: true},
		{Name: "applicant_people", Method: "GET", Path: "/api/personaldata/applicant-people", AgentReadable: true, OnlyTool: "person"},
		{Name: "person_data", Method: "GET", Path: "/api/personaldata/data/{code}", AgentReadable: true, OnlyTool: "person"},
		{Name: "properties", Method: "GET", Path: "/api/property/all", AgentReadable: true, OnlyTool: "properties"},
		{Name: "applications", Method: "GET", Path: "/api/application/all", AgentReadable: true, OnlyTool: "applications"},
		{Name: "notices", Method: "GET", Path: "/api/notifications/get", Query: []string{"page", "pageSize", "filter"}, AgentReadable: true, OnlyTool: "notices"},
		{Name: "data_use", Method: "GET", Path: "/api/data-tracker", AgentReadable: true, OnlyTool: "data_use"},
		{Name: "restrictions", Method: "GET", Path: "/api/access-restriction/all", AgentReadable: true, OnlyTool: "restrictions"},
		{Name: "restriction_applicants", Method: "GET", Path: "/api/personaldata/applicant-people", AgentReadable: true, OnlyTool: "set_restriction"},
		{Name: "restriction_list", Method: "GET", Path: "/api/access-restriction/all", AgentReadable: true, OnlyTool: "set_restriction"},
		{Name: "restriction_set", Method: "POST", Path: "/api/access-restriction/lae", StateChanging: true, AgentWriteTool: "set_restriction", AcceptAny2xx: true},
		{Name: "residence_applications", Method: "GET", Path: "/api/application/all", AgentReadable: true, OnlyTool: "answer_residence_consent"},
		{Name: "residence_detail", Method: "GET", Path: "/api/application/residence/{id}", AgentReadable: true, OnlyTool: "answer_residence_consent"},
		{Name: "residence_confirm", Method: "PUT", Path: "/api/application/residence/confirm/{id}", StateChanging: true, AgentWriteTool: "answer_residence_consent", AcceptAny2xx: true, ValidateBody: validateResidenceConfirmBody},
		{Name: "residence_cancel", Method: "DELETE", Path: "/api/application/residence/cancel/{id}", StateChanging: true, AgentWriteTool: "answer_residence_consent", AcceptAny2xx: true},
		{Name: "renew", Method: "POST", Path: "/jwt/applyrefreshtoken", StateChanging: true},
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
	writes := 0
	for _, ep := range got {
		if ep.AgentWriteTool != "" {
			writes++
			if ep.AgentWriteTool != "set_restriction" && ep.AgentWriteTool != answerResidenceConsentTool {
				t.Errorf("endpoint %q declares unknown write tool %q", ep.Name, ep.AgentWriteTool)
			}
		}
	}
	if writes != 3 {
		t.Errorf("endpoints declare %d write endpoint(s), want 3", writes)
	}
}

func TestCompleteLogin(t *testing.T) {
	fc := newServiceClient(t)
	fc.On("account", 200, taratest.Testdata(t, "account.json"))

	actor, expiresAt, err := newTestService().CompleteLogin(context.Background(), fc)
	if err != nil {
		t.Fatalf("CompleteLogin() returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireActor(t, "CompleteLogin()", actor, tara.Actor{
		ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF",
	})
	if !expiresAt.IsZero() {
		t.Fatalf("CompleteLogin() returned expiry %v, want zero for the core estimate", expiresAt)
	}
	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("CompleteLogin() made %d request(s), want 1", len(reqs))
	}
	requireAccountRequest(t, "CompleteLogin()", reqs[0])
}

func TestCompleteLoginRestrictedStillSucceeds(t *testing.T) {
	fc := newServiceClient(t)
	fc.On("account", 200, taratest.Testdata(t, "account.restricted.json"))
	actor, _, err := newTestService().CompleteLogin(context.Background(), fc)
	if err != nil {
		t.Fatalf("CompleteLogin() with a data-check role returned an error (code %q)", tara.CodeOf(err))
	}
	if actor.ID != testSubjectCode || actor.Name != testSubjectName {
		t.Fatal("CompleteLogin() with a data-check role returned a different person")
	}
}

func TestLiveness(t *testing.T) {
	fc := newServiceClient(t)
	fc.On("account", 200, taratest.Testdata(t, "account.json"))
	expiry, err := newTestService().Liveness(context.Background(), fc)
	if err != nil {
		t.Fatalf("Liveness() returned an error (code %q)", tara.CodeOf(err))
	}
	if !expiry.IsZero() {
		t.Fatalf("Liveness() expiry = %v, want zero for the core renewal baseline", expiry)
	}
	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("Liveness() made %d request(s), want 1", len(reqs))
	}
	requireAccountRequest(t, "Liveness()", reqs[0])
}

func TestSessionStatusMapping(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		wantErr error
		wantMsg string
	}{
		{name: "login 401 expired", status: 401, wantErr: tara.ErrExpired},
		{name: "login 403 maybe expired", status: 403, wantErr: tara.ErrMaybeExpired},
		{name: "login 500 upstream", status: 500, wantMsg: "upstream_failure: unexpected status 500"},
		{name: "login malformed", status: 200, body: `{"marker":"` + testMarker + `","code":`, wantMsg: "upstream_failure: unreadable answer"},
		{name: "login wrong code", status: 200, body: `{"code":"EE48001010001","firstName":"MARI","lastName":"MAASIKAS","authorities":["ROLE_USER"]}`, wantMsg: "upstream_failure: unreadable answer"},
		{name: "login no authorities", status: 200, body: `{"code":"48001010001","firstName":"MARI","lastName":"MAASIKAS"}`, wantMsg: "upstream_failure: unreadable answer"},
		{name: "login no name", status: 200, body: `{"code":"48001010001","firstName":"","lastName":"","authorities":["ROLE_USER"]}`, wantMsg: "upstream_failure: unreadable answer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, method := range []string{"CompleteLogin", "Liveness"} {
				fc := newServiceClient(t)
				fc.On("account", tc.status, tc.body)
				var err error
				if method == "CompleteLogin" {
					_, _, err = newTestService().CompleteLogin(context.Background(), fc)
				} else {
					_, err = newTestService().Liveness(context.Background(), fc)
				}
				if tc.wantErr != nil {
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("%s err = %v (code %q), want %v", method, err, tara.CodeOf(err), tc.wantErr)
					}
					continue
				}
				if err == nil || err.Error() != tc.wantMsg {
					t.Fatalf("%s err = %v, want %q", method, err, tc.wantMsg)
				}
				if strings.Contains(err.Error(), testMarker) {
					t.Fatalf("%s error repeated the response body marker", method)
				}
			}
		})
	}
}

func TestRefresh(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		wantErr error
		wantMsg string
	}{
		{name: "true succeeds", status: 200, body: "true"},
		{name: "true with whitespace succeeds", status: 200, body: " true\n"},
		{name: "false expires", status: 200, body: "false", wantErr: tara.ErrExpired},
		{name: "malformed body", status: 200, body: `{"marker":"` + testMarker + `"}`, wantMsg: "upstream_failure: unreadable answer"},
		{name: "html body", status: 200, body: `<html>` + testMarker + `</html>`, wantMsg: "upstream_failure: unreadable answer"},
		{name: "empty body", status: 200, body: "", wantMsg: "upstream_failure: unreadable answer"},
		{name: "null body", status: 200, body: "null", wantMsg: "upstream_failure: unreadable answer"},
		{name: "401 expires", status: 401, wantErr: tara.ErrExpired},
		{name: "403 maybe", status: 403, wantErr: tara.ErrMaybeExpired},
		{name: "500 upstream", status: 500, body: testMarker, wantMsg: "upstream_failure: unexpected status 500"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newServiceClient(t)
			fc.On("renew", tc.status, tc.body)
			expiry, err := newTestService().Refresh(context.Background(), fc)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Refresh() err = %v (code %q), want %v", err, tara.CodeOf(err), tc.wantErr)
				}
			} else if tc.wantMsg != "" {
				if err == nil || err.Error() != tc.wantMsg {
					t.Fatalf("Refresh() err = %v, want %q", err, tc.wantMsg)
				}
			} else if err != nil {
				t.Fatalf("Refresh() returned an error (code %q)", tara.CodeOf(err))
			}
			if !expiry.IsZero() {
				t.Fatalf("Refresh() expiry = %v, want zero", expiry)
			}
			reqs := fc.Requests()
			if len(reqs) != 1 {
				t.Fatalf("Refresh() made %d request(s), want 1", len(reqs))
			}
			req := reqs[0]
			if req.Endpoint != "renew" {
				t.Fatalf("Refresh() used %q, want the renew endpoint", req.Endpoint)
			}
			if got := req.Header.Get("Accept"); got != acceptJSON {
				t.Errorf("Refresh() Accept = %q, want %q", got, acceptJSON)
			}
			if req.Header.Get("Content-Type") != "" {
				t.Errorf("Refresh() sent Content-Type %q for an empty body", req.Header.Get("Content-Type"))
			}
			if len(req.Body) != 0 {
				t.Errorf("Refresh() sent %d body byte(s), want an empty body", len(req.Body))
			}
			if err != nil && strings.Contains(err.Error(), testMarker) {
				t.Fatal("Refresh() error repeated the response body marker")
			}
		})
	}
}

func TestWhoami(t *testing.T) {
	fc := newWhoamiClient(t)
	fc.On("account", 200, taratest.Testdata(t, "account.json"))
	result, err := newTestService().handleWhoami(context.Background(), &tara.Op{
		Client:    fc,
		Subject:   tara.Actor{ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF"},
		Principal: tara.Actor{ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF"},
	}, []byte(`{}`))
	if err != nil {
		t.Fatalf("whoami returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "whoami", result,
		`{"personal_code":"`+testSubjectCode+`","name":"`+testSubjectName+`"}`)
	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("whoami made %d request(s), want 1", len(reqs))
	}
	requireAccountRequest(t, "whoami", reqs[0])
}

func TestWhoamiWorksWhenDataCheckRequired(t *testing.T) {
	fc := newWhoamiClient(t)
	fc.On("account", 200, taratest.Testdata(t, "account.restricted.json"))
	result, err := newTestService().handleWhoami(context.Background(), &tara.Op{
		Client:    fc,
		Subject:   tara.Actor{ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF"},
		Principal: tara.Actor{ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF"},
	}, []byte(`{}`))
	if err != nil {
		t.Fatalf("whoami with a data-check role returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "restricted whoami", result,
		`{"personal_code":"`+testSubjectCode+`","name":"`+testSubjectName+`"}`)
}

func TestWhoamiStatusMapping(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		wantErr error
	}{
		{name: "401 maybe expired", status: 401, wantErr: tara.ErrMaybeExpired},
		{name: "403 maybe expired", status: 403, wantErr: tara.ErrMaybeExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fc := newWhoamiClient(t)
			fc.On("account", tc.status, tc.body)
			_, err := newTestService().handleWhoami(context.Background(), &tara.Op{
				Client:    fc,
				Subject:   tara.Actor{ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF"},
				Principal: tara.Actor{ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF"},
			}, []byte(`{}`))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("whoami err = %v (code %q), want %v", err, tara.CodeOf(err), tc.wantErr)
			}
		})
	}
}

func TestUsableAccountStopsOnDataCheckRole(t *testing.T) {
	t.Run("restricted", func(t *testing.T) {
		fc := newWhoamiClient(t)
		fc.On("account", 200, taratest.Testdata(t, "account.restricted.json"))
		acc, err := newTestService().usableAccount(context.Background(), fc)
		if acc != nil {
			t.Fatal("usableAccount returned an account for a data-check role")
		}
		if !errors.Is(err, errDataCheckRequired) {
			t.Fatalf("usableAccount err = %v, want the fixed data-check refusal", err)
		}
		if got := err.Error(); got != errDataCheckRequired.Error() {
			t.Fatalf("usableAccount err text = %q, want the fixed message", got)
		}
		if !strings.Contains(err.Error(), "https://www.rahvastikuregister.ee") {
			t.Fatal("the data-check refusal does not name the portal address")
		}
		reqs := fc.Requests()
		if len(reqs) != 1 {
			t.Fatalf("usableAccount made %d request(s), want only the account check", len(reqs))
		}
		requireAccountRequest(t, "usableAccount", reqs[0])
	})
	t.Run("normal", func(t *testing.T) {
		fc := newWhoamiClient(t)
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		acc, err := newTestService().usableAccount(context.Background(), fc)
		if err != nil {
			t.Fatalf("usableAccount returned an error (code %q)", tara.CodeOf(err))
		}
		if acc == nil || acc.Code != testSubjectCode || acc.restricted() {
			t.Fatal("usableAccount returned a different or restricted account")
		}
		if got := len(fc.Requests()); got != 1 {
			t.Fatalf("usableAccount made %d request(s), want 1", got)
		}
	})
	t.Run("malformed authorities", func(t *testing.T) {
		base := `{"code":"48001010001","id":"EE48001010001","login":"mari.maasikas",` +
			`"firstName":"MARI","lastName":"MAASIKAS"`
		cases := []struct {
			name string
			body string
		}{
			{name: "missing", body: base + `}`},
			{name: "null", body: base + `,"authorities":null}`},
			{name: "empty", body: base + `,"authorities":[]}`},
			{name: "null entry", body: base + `,"authorities":[null]}`},
			{name: "blank entry", body: base + `,"authorities":[""]}`},
			{name: "whitespace entry", body: base + `,"authorities":["   "]}`},
			{name: "padded normal role", body: base + `,"authorities":[" ROLE_USER"]}`},
			{name: "trailing padded normal role", body: base + `,"authorities":["ROLE_USER "]}`},
			{name: "padded data-check role", body: base + `,"authorities":[" ROLE_DATAUPDATEREQUIRED "]}`},
			{name: "blank beside data-check role", body: base + `,"authorities":["ROLE_DATAUPDATEREQUIRED",""]}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fc := newWhoamiClient(t)
				fc.On("account", 200, tc.body)
				acc, err := newTestService().usableAccount(context.Background(), fc)
				if acc != nil {
					t.Fatal("usableAccount accepted malformed authorities")
				}
				if err == nil || err.Error() != errUnreadableAnswer.Error() {
					t.Fatalf("usableAccount err = %v, want the fixed unreadable answer", err)
				}
				reqs := fc.Requests()
				if len(reqs) != 1 {
					t.Fatalf("usableAccount made %d request(s), want only the account check", len(reqs))
				}
				requireAccountRequest(t, "usableAccount", reqs[0])
			})
		}
	})
}

func TestParseAccount(t *testing.T) {
	acc, err := parseAccount([]byte(taratest.Testdata(t, "account.json")))
	if err != nil {
		t.Fatalf("parseAccount returned an error (code %q)", tara.CodeOf(err))
	}
	if acc.Code != testSubjectCode || acc.ID != "EE"+testSubjectCode ||
		acc.Login != "mari.maasikas" || acc.name() != testSubjectName || acc.restricted() {
		t.Fatalf("parseAccount read unexpected fields")
	}
	if acc.restricted() {
		t.Fatal("normal account unexpectedly restricted")
	}
	// Verify the restricted fixture is recognised and normal one is not.
	restricted, err := parseAccount([]byte(taratest.Testdata(t, "account.restricted.json")))
	if err != nil {
		t.Fatalf("parseAccount restricted returned an error (code %q)", tara.CodeOf(err))
	}
	if !restricted.restricted() {
		t.Fatal("restricted account was not recognised as restricted")
	}
}

func TestOtherRolesAreNotInventedAsRestricted(t *testing.T) {
	for _, role := range []string{"ROLE_USER", "ROLE_LIMITED_USER", "ROLE_EIDAS_USER", "ROLE_DISABLED_USER"} {
		body := `{"code":"48001010001","id":"EE48001010001","login":"mari.maasikas",` +
			`"firstName":"MARI","lastName":"MAASIKAS","authorities":["` + role + `"]}`
		acc, err := parseAccount([]byte(body))
		if err != nil {
			t.Fatalf("role %q was refused as unreadable (code %q)", role, tara.CodeOf(err))
		}
		if acc.restricted() {
			t.Fatalf("role %q was treated as the data-check role without evidence", role)
		}
	}
}

func TestManifest(t *testing.T) {
	plug := Plugin()
	if plug == nil {
		t.Fatal("Plugin returned nil")
	}
	svc, ok := plug.(*Service)
	if !ok {
		t.Fatalf("Plugin returned %T, want *Service", plug)
	}
	m := svc.Manifest()
	if m.Category != "state" || m.Order != 50 || m.Icon != "flag" {
		t.Fatalf("manifest category/order/icon = %q/%d/%q, want state/50/flag",
			m.Category, m.Order, m.Icon)
	}
	sess := m.Policy.Session
	if sess.Mode != tara.Renew {
		t.Fatalf("Session.Mode = %d, want Renew", sess.Mode)
	}
	if sess.Estimate != renewEvery || renewEvery != 8*time.Minute {
		t.Fatalf("Session.Estimate = %v, want the measured 8m renewal interval", sess.Estimate)
	}
	if sess.Margin != 0 || sess.Every != 0 || sess.MaxAge != 0 {
		t.Fatalf("Session has unexpected fields: Margin=%v Every=%v MaxAge=%v",
			sess.Margin, sess.Every, sess.MaxAge)
	}
	wantCookie := tara.CookieRule{Name: "__Host-sessionHandle", Path: "/", Required: true}
	if len(m.Policy.Cookies) != 1 || !reflect.DeepEqual(m.Policy.Cookies[0], wantCookie) {
		t.Fatalf("Cookies = %+v, want exactly %+v", m.Policy.Cookies, wantCookie)
	}
	wantLanding := tara.LandingRule{Path: "/auth", Query: "TabId", Header: "tabId"}
	if !reflect.DeepEqual(m.Policy.Landing, wantLanding) {
		t.Fatalf("Landing = %+v, want %+v", m.Policy.Landing, wantLanding)
	}
	wantConstants := []tara.ConstantHeader{{Name: "currentLanguage", Value: "et"}}
	if !reflect.DeepEqual(m.Policy.ConstantHeaders, wantConstants) {
		t.Fatalf("ConstantHeaders = %+v, want %+v", m.Policy.ConstantHeaders, wantConstants)
	}
	bindings := m.Policy.Login.Bindings
	if len(bindings) != 1 {
		t.Fatalf("Login.Bindings has %d entries, want 1", len(bindings))
	}
	b := bindings[0]
	if b.Key != "govsso" || b.Provider == nil || b.Provider.ID() != "govsso" {
		t.Fatal("binding is not the govsso binding")
	}
	if b.MaxAge != 12*time.Hour {
		t.Fatalf("binding MaxAge = %v, want the 12h GovSSO cap", b.MaxAge)
	}
	if err := tara.ValidatePolicy(m.Policy, svc.Origin()); err != nil {
		t.Fatalf("ValidatePolicy returned an error: %v", err)
	}
}

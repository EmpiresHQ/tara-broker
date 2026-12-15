package eesti

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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
	// testMarker is what a leaked response body is recognised by.
	testMarker = "TOPSECRET"
)

// newTestService is the plugin under test, with the production origin.
func newTestService() *Service { return New(Options{}) }

// declaredEndpoints are the endpoints these tests configure answers for.
var declaredEndpoints = []string{"userinfo", "extend", "data_systems", "usages"}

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

// testdata returns the contents of a file in services/eesti/testdata.
func testdata(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("cannot read testdata/%s", name)
	}
	return string(data)
}

// requireActor compares two actors without printing the identity itself.
func requireActor(t *testing.T, what string, got, want tara.Actor) {
	t.Helper()
	if got.ID != want.ID {
		t.Errorf("%s: unexpected identity", what)
		return
	}
	if got.Name != want.Name || got.Kind != want.Kind || got.Relation != want.Relation {
		t.Errorf("%s: name %q kind %q relation %q, want name %q kind %q relation %q",
			what, got.Name, got.Kind, got.Relation, want.Name, want.Kind, want.Relation)
	}
}

// wantLoginExpiry is the earlier expiry of testdata/userinfo.json:
// loginExpireDate 1893456000000 ms and govsso.expiration 1893456300 s.
var wantLoginExpiry = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

// wantGovssoExpiry is the earlier expiry of testdata/userinfo.govsso-earlier.json.
var wantGovssoExpiry = time.Date(2030, 1, 1, 0, 5, 0, 0, time.UTC)

func TestLoginStart(t *testing.T) {
	cases := []struct {
		name       string
		origin     string
		wantOrigin string
		wantStart  string
	}{
		{
			name:       "default origin",
			wantOrigin: "https://www.eesti.ee",
			wantStart:  "https://www.eesti.ee/timur/oauth2/authorization/govsso",
		},
		{
			name:       "custom origin",
			origin:     "https://eesti.test",
			wantOrigin: "https://eesti.test",
			wantStart:  "https://eesti.test/timur/oauth2/authorization/govsso",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := New(Options{Origin: tc.origin})
			if got := svc.Name(); got != "eesti" {
				t.Errorf("Name() = %q, want %q", got, "eesti")
			}
			if got := svc.Title(); got != "eesti.ee" {
				t.Errorf("Title() = %q, want %q", got, "eesti.ee")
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
		{Name: "userinfo", Method: "GET", Path: "/timur/jwt/userinfo", AgentReadable: true},
		{Name: "extend", Method: "GET", Path: "/timur/jwt/extend-jwt-session", StateChanging: true},
		{Name: "data_systems", Method: "GET", Path: "/andmejalgija/api/v1/data-systems", AgentReadable: true},
		{Name: "usages", Method: "GET", Path: "/andmejalgija/api/v1/usages", Query: []string{"dataSystemCodes"}, AgentReadable: true},
		{Name: "person", Method: "GET", Path: "/api/xroad/v3/rr/kodanik/info", AgentReadable: true},
		{Name: "documents", Method: "GET", Path: "/api/xroad/v3/politsei_ja_piirivalveamet/kodanik/dokumentide_loetelu", AgentReadable: true},
		{Name: "licences", Method: "GET", Path: "/api/xroad/v2/liiklusregister/kodanik/juhilubade_loetelu", AgentReadable: true},
		{Name: "vehicles", Method: "GET", Path: "/api/xroad/v2/liiklusregister/kodanik/soidukite_loetelu", Query: []string{"size"}, AgentReadable: true},
		{Name: "properties", Method: "GET", Path: "/api/xroad/v2/kinnistusraamat/kodanik/kinnistud_loetelu", Query: []string{"size"}, AgentReadable: true},
		{Name: "insurance", Method: "GET", Path: "/api/xroad/v2/haigekassa/kodanik/info", AgentReadable: true},
		{Name: "ehic", Method: "GET", Path: "/api/xroad/v2/haigekassa/kodanik/euroopa_ravikindlustuskaart", AgentReadable: true},
		{Name: "dental", Method: "GET", Path: "/api/xroad/v2/haigekassa/kodanik/hambaravi_jaak", AgentReadable: true},
		{Name: "prosthetics", Method: "GET", Path: "/api/xroad/v2/haigekassa/kodanik/proteesiravi_jaak", AgentReadable: true},
		{Name: "payout_account", Method: "GET", Path: "/api/xroad/v2/haigekassa/kodanik/konto", AgentReadable: true},
		{Name: "health_certificates", Method: "GET", Path: "/api/xroad/v2/digilugu/kodanik/tervisetoendid", AgentReadable: true},
		{Name: "work_ability", Method: "GET", Path: "/api/xroad/v1/tkis/kodanik/tvhtoend", AgentReadable: true},
		{Name: "notary", Method: "GET", Path: "/api/xroad/v2/notar/kodanik/tehingute_loetelu", AgentReadable: true},
		{Name: "sick_leave", Method: "GET", Path: "/api/xroad/v2/haigekassa/kodanik/tvl_loetelu", Query: []string{"fromDate", "toDate", "size"}, AgentReadable: true},
		{Name: "tax_debt", Method: "GET", Path: "/api/xroad/v1/vpt", Query: []string{"date"}, AgentReadable: true},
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
}

func TestCompleteLogin(t *testing.T) {
	cases := []struct {
		name    string
		fixture string
		want    time.Time
	}{
		{name: "login expiry earlier", fixture: "userinfo.json", want: wantLoginExpiry},
		{name: "govsso expiry earlier", fixture: "userinfo.govsso-earlier.json", want: wantGovssoExpiry},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newTestClient(t)
			fc.On("userinfo", 200, testdata(t, tc.fixture))

			actor, expiresAt, err := newTestService().CompleteLogin(context.Background(), fc)
			if err != nil {
				t.Fatalf("CompleteLogin() returned an error (code %q)", tara.CodeOf(err))
			}
			requireActor(t, "CompleteLogin()", actor, tara.Actor{
				ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF",
			})
			if !expiresAt.Equal(tc.want) {
				t.Errorf("CompleteLogin() expiry = %s, want %s",
					expiresAt.UTC().Format(time.RFC3339), tc.want.Format(time.RFC3339))
			}
			reqs := fc.Requests()
			if len(reqs) != 1 {
				t.Fatalf("CompleteLogin() made %d request(s), want 1", len(reqs))
			}
			if reqs[0].Endpoint != "userinfo" {
				t.Errorf("CompleteLogin() asked for %q, want %q", reqs[0].Endpoint, "userinfo")
			}
		})
	}
}

func TestCompleteLoginRefused(t *testing.T) {
	cases := []struct {
		name   string
		status int
		want   error
	}{
		{name: "400", status: 400, want: tara.ErrExpired},
		{name: "401", status: 401, want: tara.ErrExpired},
		{name: "403", status: 403, want: tara.ErrMaybeExpired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newTestClient(t)
			fc.On("userinfo", tc.status, "")

			actor, expiresAt, err := newTestService().CompleteLogin(context.Background(), fc)
			if err == nil {
				t.Fatalf("CompleteLogin() with status %d returned no error", tc.status)
			}
			if !errors.Is(err, tc.want) {
				t.Errorf("CompleteLogin() with status %d is not %v (code %q)",
					tc.status, tc.want, tara.CodeOf(err))
			}
			if actor != (tara.Actor{}) {
				t.Errorf("CompleteLogin() returned an identity together with an error")
			}
			if !expiresAt.IsZero() {
				t.Errorf("CompleteLogin() returned an expiry together with an error")
			}
		})
	}
}

func TestLivenessExpired(t *testing.T) {
	cases := []struct {
		name   string
		status int
		want   error
	}{
		{name: "400", status: 400, want: tara.ErrExpired},
		{name: "401", status: 401, want: tara.ErrExpired},
		{name: "403", status: 403, want: tara.ErrMaybeExpired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newTestClient(t)
			fc.On("userinfo", tc.status, "")

			expiresAt, err := newTestService().Liveness(context.Background(), fc)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Liveness() with status %d is not %v (code %q)",
					tc.status, tc.want, tara.CodeOf(err))
			}
			if !expiresAt.IsZero() {
				t.Errorf("Liveness() returned an expiry together with an error")
			}
		})
	}
}

func TestRefreshExtendsThenReads(t *testing.T) {
	fc := newTestClient(t)
	fc.On("extend", 200, "")
	fc.On("userinfo", 200, testdata(t, "userinfo.json"))

	expiresAt, err := newTestService().Refresh(context.Background(), fc)
	if err != nil {
		t.Fatalf("Refresh() returned an error (code %q)", tara.CodeOf(err))
	}
	if !expiresAt.Equal(wantLoginExpiry) {
		t.Errorf("Refresh() expiry = %s, want %s",
			expiresAt.UTC().Format(time.RFC3339), wantLoginExpiry.Format(time.RFC3339))
	}
	reqs := fc.Requests()
	if len(reqs) != 2 {
		t.Fatalf("Refresh() made %d request(s), want 2", len(reqs))
	}
	if reqs[0].Endpoint != "extend" {
		t.Errorf("Refresh() first asked for %q, want %q", reqs[0].Endpoint, "extend")
	}
	if reqs[1].Endpoint != "userinfo" {
		t.Errorf("Refresh() second asked for %q, want %q", reqs[1].Endpoint, "userinfo")
	}
}

func TestRefreshExpired(t *testing.T) {
	cases := []struct {
		name        string
		extend      int
		userinfo    int
		wantRequest int
		want        error
	}{
		{name: "extend 400", extend: 400, wantRequest: 1, want: tara.ErrExpired},
		{name: "extend 401", extend: 401, wantRequest: 1, want: tara.ErrExpired},
		{name: "extend 403", extend: 403, wantRequest: 1, want: tara.ErrMaybeExpired},
		{name: "userinfo 400 after extend", extend: 200, userinfo: 400, wantRequest: 2,
			want: tara.ErrExpired},
		{name: "userinfo 403 after extend", extend: 200, userinfo: 403, wantRequest: 2,
			want: tara.ErrMaybeExpired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newTestClient(t)
			fc.On("extend", tc.extend, "")
			if tc.wantRequest == 2 {
				fc.On("userinfo", tc.userinfo, "")
			}

			expiresAt, err := newTestService().Refresh(context.Background(), fc)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Refresh() with status %d is not %v (code %q)",
					tc.extend, tc.want, tara.CodeOf(err))
			}
			if !expiresAt.IsZero() {
				t.Errorf("Refresh() returned an expiry together with an error")
			}
			if reqs := fc.Requests(); len(reqs) != tc.wantRequest {
				t.Errorf("Refresh() made %d request(s), want %d", len(reqs), tc.wantRequest)
			}
		})
	}
}

// TestPersonUserinfoStatusMapping checks the status mapping of the userinfo
// read a tool starts with: 400, 401 and 403 all mean tara.ErrMaybeExpired.
func TestPersonUserinfoStatusMapping(t *testing.T) {
	for _, status := range []int{400, 401, 403} {
		t.Run(httpStatusName(status), func(t *testing.T) {
			fc := newTestClient(t)
			fc.On("userinfo", status, "")

			info, err := newTestService().personUserinfo(context.Background(), fc)
			if !errors.Is(err, tara.ErrMaybeExpired) {
				t.Fatalf("personUserinfo() with status %d is not tara.ErrMaybeExpired (code %q)",
					status, tara.CodeOf(err))
			}
			if errors.Is(err, tara.ErrExpired) {
				t.Errorf("personUserinfo() with status %d reported tara.ErrExpired", status)
			}
			if info != nil {
				t.Errorf("personUserinfo() returned data together with an error")
			}
		})
	}
}

func TestActingAsCompanyRefused(t *testing.T) {
	t.Run("business session is refused", func(t *testing.T) {
		fc := newTestClient(t)
		fc.On("userinfo", 200, testdata(t, "userinfo.company.json"))

		info, err := newTestService().personUserinfo(context.Background(), fc)
		if err == nil {
			t.Fatalf("personUserinfo() accepted a company session")
		}
		if tara.CodeOf(err) != tara.CodeBadRequest {
			t.Errorf("personUserinfo() error code = %q, want %q",
				tara.CodeOf(err), tara.CodeBadRequest)
		}
		wantText := "bad_request: eesti.ee is acting as a company in this session; " +
			"switch back to yourself on the portal"
		if err.Error() != wantText {
			t.Errorf("personUserinfo() error = %q, want %q", err.Error(), wantText)
		}
		if info != nil {
			t.Errorf("personUserinfo() returned data together with the error")
		}
		reqs := fc.Requests()
		if len(reqs) != 1 {
			t.Fatalf("personUserinfo() made %d request(s), want 1", len(reqs))
		}
		if reqs[0].Endpoint != "userinfo" {
			t.Errorf("personUserinfo() asked for %q, want %q", reqs[0].Endpoint, "userinfo")
		}
	})

	t.Run("person session is accepted", func(t *testing.T) {
		fc := newTestClient(t)
		fc.On("userinfo", 200, testdata(t, "userinfo.json"))

		info, err := newTestService().personUserinfo(context.Background(), fc)
		if err != nil {
			t.Fatalf("personUserinfo() refused a person session (code %q)", tara.CodeOf(err))
		}
		if info == nil {
			t.Fatalf("personUserinfo() returned no data")
		}
		if info.PersonalCode != "EE"+testSubjectCode {
			t.Errorf("personUserinfo() did not return the logged-in person's data")
		}
		if !info.Expiry.Equal(wantLoginExpiry) {
			t.Errorf("personUserinfo() expiry = %s, want %s",
				info.Expiry.UTC().Format(time.RFC3339), wantLoginExpiry.Format(time.RFC3339))
		}
		if reqs := fc.Requests(); len(reqs) != 1 || reqs[0].Endpoint != "userinfo" {
			t.Errorf("personUserinfo() made %d request(s), want just userinfo", len(reqs))
		}
	})
}

func TestNotAnIdentityService(t *testing.T) {
	svc := New(Options{})
	if _, ok := any(svc).(tara.IdentityService); ok {
		t.Errorf("Service implements tara.IdentityService, want it not to")
	}
	if _, ok := any(svc).(tara.Service); !ok {
		t.Errorf("Service does not implement tara.Service")
	}
}

func TestErrorsNeverCarryTheBody(t *testing.T) {
	badJSON := "not json " + testMarker
	withMarker := `{"detail":"` + testMarker + `"}`
	// withMarkerUserinfo is a valid userinfo answer that carries the marker in
	// an unused field, so that a wrongly accepted status cannot fail on parsing
	// instead of on the status.
	withMarkerUserinfo := strings.Replace(
		testdata(t, "userinfo.json"), "synthetic-hash", testMarker, 1)
	malformedCode := `{"personalCode":"` + testMarker + `","fullName":"` + testSubjectName +
		`","loginExpireDate":1893456000000,"govsso":{"expiration":1893456300}}`

	type callFunc func(*Service, context.Context, tara.Client) error
	completeLogin := func(s *Service, ctx context.Context, c tara.Client) error {
		_, _, err := s.CompleteLogin(ctx, c)
		return err
	}
	liveness := func(s *Service, ctx context.Context, c tara.Client) error {
		_, err := s.Liveness(ctx, c)
		return err
	}
	refresh := func(s *Service, ctx context.Context, c tara.Client) error {
		_, err := s.Refresh(ctx, c)
		return err
	}
	person := func(s *Service, ctx context.Context, c tara.Client) error {
		_, err := s.personUserinfo(ctx, c)
		return err
	}

	cases := []struct {
		name  string
		setup func(*taratest.FakeClient)
		call  callFunc
	}{
		{
			name:  "CompleteLogin 500",
			setup: func(fc *taratest.FakeClient) { fc.On("userinfo", 500, withMarker) },
			call:  completeLogin,
		},
		{
			name:  "CompleteLogin 201",
			setup: func(fc *taratest.FakeClient) { fc.On("userinfo", 201, withMarkerUserinfo) },
			call:  completeLogin,
		},
		{
			name:  "CompleteLogin unreadable json",
			setup: func(fc *taratest.FakeClient) { fc.On("userinfo", 200, badJSON) },
			call:  completeLogin,
		},
		{
			name:  "CompleteLogin malformed personal code",
			setup: func(fc *taratest.FakeClient) { fc.On("userinfo", 200, malformedCode) },
			call:  completeLogin,
		},
		{
			name:  "Liveness 500",
			setup: func(fc *taratest.FakeClient) { fc.On("userinfo", 500, withMarker) },
			call:  liveness,
		},
		{
			name: "Refresh extend 500",
			setup: func(fc *taratest.FakeClient) {
				fc.On("extend", 500, withMarker)
				fc.On("userinfo", 200, testdata(t, "userinfo.json"))
			},
			call: refresh,
		},
		{
			name: "Refresh extend 201",
			setup: func(fc *taratest.FakeClient) {
				fc.On("extend", 201, withMarker)
				fc.On("userinfo", 200, testdata(t, "userinfo.json"))
			},
			call: refresh,
		},
		{
			name:  "personUserinfo 500",
			setup: func(fc *taratest.FakeClient) { fc.On("userinfo", 500, withMarker) },
			call:  person,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newTestClient(t)
			tc.setup(fc)

			err := tc.call(newTestService(), context.Background(), fc)
			if err == nil {
				t.Fatalf("%s: returned no error", tc.name)
			}
			if code := tara.CodeOf(err); code != tara.CodeUpstream {
				t.Errorf("%s: error code = %q, want %q", tc.name, code, tara.CodeUpstream)
			}
			if strings.Contains(err.Error(), testMarker) {
				t.Errorf("%s: error text carries the portal body", tc.name)
			}
		})
	}
}

// httpStatusName names a status for a subtest without importing net/http.
func httpStatusName(status int) string {
	switch status {
	case 400:
		return "400"
	case 401:
		return "401"
	case 403:
		return "403"
	}
	return "other status"
}

package maanteeamet

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

const (
	testSubjectCode = "48001010001"
	testSubjectName = "Mari Maasikas"
	fakeCompanyName = "NÄIDIS OÜ"
	fakeCompanyCode = "12345678"
	testMarker      = "TOPSECRET"
)

func newTestService() *Service { return New(Options{}) }

func pageFixture(t *testing.T) string {
	t.Helper()
	return taratest.Testdata(t, "page.html")
}

func TestManifestAndCookies(t *testing.T) {
	plug := Plugin()
	svc, ok := plug.(*Service)
	if !ok {
		t.Fatalf("Plugin returned %T, want *Service", plug)
	}
	if plug.Name() != "maanteeamet" || plug.Title() != "Transpordiamet" ||
		plug.Origin() != "https://eteenindus.mnt.ee" {
		t.Fatal("service name, title or origin differs from the portal constants")
	}
	if got := svc.LoginStart(); got != "https://eteenindus.mnt.ee/oauth2/authorization/govsso" {
		t.Fatalf("LoginStart = %q", got)
	}
	if got := svc.LoginHosts(); len(got) != 0 {
		t.Fatalf("LoginHosts = %v, want nil", got)
	}

	m := plug.Manifest()
	if m.Category != "state" || m.Order != 60 || m.Icon != "car" {
		t.Fatalf("manifest = category %q order %d icon %q", m.Category, m.Order, m.Icon)
	}
	wantSession := tara.SessionPolicy{
		Mode: tara.Probe, Every: 4 * time.Minute,
		Estimate: 4 * time.Hour, MaxAge: 4 * time.Hour,
	}
	if !reflect.DeepEqual(m.Policy.Session, wantSession) {
		t.Fatalf("session policy = %+v, want %+v", m.Policy.Session, wantSession)
	}
	wantCookies := []tara.CookieRule{
		{Name: "JSESSIONID", Path: "/", Required: true},
		{Name: "mntClientId", Path: "/", Required: true},
		{Name: "ROUTEID", Path: "/", Required: true},
		{Name: "__cf_bm", Path: "/", Domain: "eteenindus.mnt.ee", Required: true},
	}
	if !reflect.DeepEqual(m.Policy.Cookies, wantCookies) {
		t.Fatalf("cookie rules = %+v, want %+v", m.Policy.Cookies, wantCookies)
	}

	bindings := m.Policy.Login.Bindings
	if len(bindings) != 1 {
		t.Fatalf("bindings = %d, want 1", len(bindings))
	}
	b := bindings[0]
	if b.Key != "govsso" || b.Provider == nil || b.Provider.ID() != "govsso" {
		t.Fatal("binding is not the govsso provider")
	}
	if b.MaxAge != 12*time.Hour {
		t.Fatalf("binding MaxAge = %v, want 12h", b.MaxAge)
	}
	if want := []authn.Method{authn.MethodSmartIDQR, authn.MethodMobileID, authn.MethodIDCard}; !reflect.DeepEqual(b.Allowed, want) {
		t.Fatalf("binding Allowed = %v, want %v", b.Allowed, want)
	}
	var origins []string
	for _, rule := range b.ProviderRoutes {
		origins = append(origins, rule.Origin)
	}
	if want := []string{"https://tara.ria.ee", "https://govsso.ria.ee"}; !reflect.DeepEqual(origins, want) {
		t.Fatalf("provider origins = %v, want %v", origins, want)
	}
	var cardOffer bool
	for _, offer := range b.Provider.Offers() {
		if offer.Method == authn.MethodIDCard && offer.LocalCard && offer.Input == authn.InputNone && offer.Surface == authn.SurfaceNone {
			cardOffer = true
		}
	}
	if !cardOffer {
		t.Fatal("provider does not advertise the local ID card offer")
	}
	start, err := b.Prepare(context.Background(), &countingPortalIO{}, authn.Offer{
		Binding: b.Key, Provider: b.Provider.ID(), Method: authn.MethodSmartIDQR,
	})
	if err != nil || start.Redirect != svc.LoginStart() {
		t.Fatal("binding Prepare did not return the service LoginStart")
	}
	if err := tara.ValidatePolicy(m.Policy, svc.Origin()); err != nil {
		t.Fatalf("ValidatePolicy: %v", err)
	}
	if _, err := service.Compile([]service.Provider{plug}); err != nil {
		t.Fatalf("service.Compile: %v", err)
	}
}

type countingPortalIO struct{ calls int }

func (c *countingPortalIO) JSON(context.Context, string, any, any) error {
	c.calls++
	return nil
}

func TestManifestUsesTestOriginHostForCFCookie(t *testing.T) {
	svc := New(Options{Origin: "https://eteenindus.mnt.test"})
	cookies := svc.Manifest().Policy.Cookies
	if len(cookies) != 4 || cookies[3].Name != "__cf_bm" || cookies[3].Domain != "eteenindus.mnt.test" {
		t.Fatal("__cf_bm rule does not follow the configured origin host")
	}
}

func TestEndpoints(t *testing.T) {
	svc := newTestService()
	if err := tara.ValidateService(svc, false); err != nil {
		t.Fatalf("ValidateService: %v", err)
	}
	want := []tara.Endpoint{
		{Name: "main", Method: "GET", Path: "/pages/main.jsf", AgentReadable: true},
		{Name: "navigate", Method: "POST", Path: "/pages/main.jsf", AgentReadable: true},
		{Name: "documents", Method: "GET", Path: "/pages/juht/minudokumendid/dokumendid.jsf", AgentReadable: true},
		{Name: "vehicles", Method: "GET", Path: "/pages/soiduk/minusoidukid/minuSoidukid.jsf", AgentReadable: true},
		{Name: "state_fees", Method: "GET", Path: "/pages/juht/riigiloivud/riigiloivudeVaatamine.jsf", AgentReadable: true},
	}
	got := svc.Endpoints()
	if len(got) != len(want) {
		t.Fatalf("Endpoints has %d entries, want %d", len(got), len(want))
	}
	if got[1].ValidateBody == nil {
		t.Fatal("navigation endpoint has no body validator")
	}
	comparable := append([]tara.Endpoint(nil), got...)
	comparable[1].ValidateBody = nil
	if !reflect.DeepEqual(comparable, want) {
		t.Fatalf("Endpoints = %+v, want %+v", comparable, want)
	}
}

func TestParsePagePerson(t *testing.T) {
	body := pageFixture(t)
	page, err := parsePage([]byte(body))
	if err != nil {
		t.Fatalf("parsePage: %v", err)
	}
	if page.kind != pageLoggedIn {
		t.Fatalf("page kind = %d, want logged in", page.kind)
	}
	want := tara.Actor{ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF"}
	if page.actor != want {
		t.Fatalf("actor = %+v, want %+v", page.actor, want)
	}
	if strings.Contains(page.actor.Name, fakeCompanyName) || strings.Contains(page.actor.ID, fakeCompanyCode) {
		t.Fatal("company role data leaked into the actor")
	}
}

func TestParsePageLoggedOut(t *testing.T) {
	for _, body := range []string{
		`<!DOCTYPE html><html><body><form id="header"><button>SISENEN</button></form></body></html>`,
		`<!DOCTYPE html><html><body><input type="submit" value="SISENEN"></body></html>`,
		`<!DOCTYPE html><html><body><a href="/login">SISENEN</a></body></html>`,
	} {
		page, err := parsePage([]byte(body))
		if err != nil {
			t.Fatalf("parsePage: %v", err)
		}
		if page.kind != pageLoggedOut {
			t.Fatalf("page kind = %d, want logged out", page.kind)
		}
		if page.actor != (tara.Actor{}) {
			t.Fatalf("logged-out page returned an actor: %+v", page.actor)
		}
	}
}

type pageOptions struct {
	noLogout, noGreeting, noRole, noName, noCode bool
}

func loggedInHTML(active, name, code string, opts pageOptions) string {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><html><body><form id="header">`)
	if !opts.noRole {
		b.WriteString(`<p class="role"><span class="name">` + active + `</span></p>`)
	}
	if !opts.noLogout {
		b.WriteString(`<button>Väljun</button>`)
	}
	b.WriteString(`</form>`)
	if !opts.noGreeting {
		b.WriteString(`<h1>Tere, ` + name + `!</h1>`)
	}
	b.WriteString(`<div id="roleDialog"><form id="rollivalik"><div class="select-role icon icon-success">`)
	if !opts.noName {
		b.WriteString(`<h2><a href="#">` + name + `</a></h2>`)
	}
	if !opts.noCode {
		b.WriteString(`<p>` + code + `</p>`)
	}
	b.WriteString(`</div><ul class="role-list"><li><h2><a href="#">` + fakeCompanyName + `</a></h2><p>` + fakeCompanyCode + `</p></li></ul></form></div></body></html>`)
	return b.String()
}

func TestParsePageRejectsMissingLabelsAndWrongRole(t *testing.T) {
	cases := []struct {
		name string
		body string
		code tara.Code
		want string
	}{
		{"missing active role", loggedInHTML(strings.ToUpper(testSubjectName), testSubjectName, testSubjectCode, pageOptions{noRole: true}), tara.CodeUpstream, "unreadable answer"},
		{"missing name", loggedInHTML(strings.ToUpper(testSubjectName), testSubjectName, testSubjectCode, pageOptions{noName: true}), tara.CodeUpstream, "unreadable answer"},
		{"missing code", loggedInHTML(strings.ToUpper(testSubjectName), testSubjectName, testSubjectCode, pageOptions{noCode: true}), tara.CodeUpstream, "unreadable answer"},
		{"missing greeting", loggedInHTML(strings.ToUpper(testSubjectName), testSubjectName, testSubjectCode, pageOptions{noGreeting: true}), tara.CodeUpstream, "unreadable answer"},
		{"EE prefix refused", loggedInHTML(strings.ToUpper(testSubjectName), testSubjectName, "EE"+testSubjectCode, pageOptions{}), tara.CodeUpstream, "unreadable answer"},
		{"company role refused", loggedInHTML(fakeCompanyName, testSubjectName, testSubjectCode, pageOptions{}), tara.CodeActorRefused, "the portal is acting as another role"},
		{"different name refused", loggedInHTML("JUHAN TAMM", testSubjectName, testSubjectCode, pageOptions{}), tara.CodeActorRefused, "the portal is acting as another role"},
		{"no logged-in marker", loggedInHTML(strings.ToUpper(testSubjectName), testSubjectName, testSubjectCode, pageOptions{noLogout: true}), tara.CodeUpstream, "unreadable answer"},
		{"both markers", `<html><body><button>Väljun</button><button>SISENEN</button></body></html>`, tara.CodeUpstream, "unreadable answer"},
		{"garbage", "not html at all", tara.CodeUpstream, "unreadable answer"},
		{"hidden login input", `<html><body><input type="hidden" value="SISENEN"></body></html>`, tara.CodeUpstream, "unreadable answer"},
		{"hidden login input in hidden ancestor", `<html><body><div hidden><button>SISENEN</button></div></body></html>`, tara.CodeUpstream, "unreadable answer"},
		{"hidden login input by style", `<html><body><div style="display: none"><button>SISENEN</button></div></body></html>`, tara.CodeUpstream, "unreadable answer"},
		{"title text is not a control", `<html><head><title>SISENEN</title></head><body></body></html>`, tara.CodeUpstream, "unreadable answer"},
		{"leaf text is not a control", `<html><body><span>SISENEN</span></body></html>`, tara.CodeUpstream, "unreadable answer"},
		{"hidden logout input", loggedInHTML(strings.ToUpper(testSubjectName), testSubjectName, testSubjectCode, pageOptions{noLogout: true}) +
			`<input type="hidden" value="Väljun">`, tara.CodeUpstream, "unreadable answer"},
		{"hidden logout button", loggedInHTML(strings.ToUpper(testSubjectName), testSubjectName, testSubjectCode, pageOptions{noLogout: true}) +
			`<div hidden><button>Väljun</button></div>`, tara.CodeUpstream, "unreadable answer"},
		{"hidden logout button attribute", loggedInHTML(strings.ToUpper(testSubjectName), testSubjectName, testSubjectCode, pageOptions{noLogout: true}) +
			`<button hidden>Väljun</button>`, tara.CodeUpstream, "unreadable answer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parsePage([]byte(tc.body))
			if err == nil {
				t.Fatal("parsePage accepted the page")
			}
			if tara.CodeOf(err) != tc.code || err.Error() != string(tc.code)+": "+tc.want {
				t.Fatalf("parsePage error = %q, want code %q message %q", err, tc.code, tc.want)
			}
		})
	}
}

func TestParsePageAcceptsRoleNameInAnotherCase(t *testing.T) {
	cases := []struct {
		name   string
		active string
	}{
		{"header capitals", "MARI MAASIKAS"},
		{"header lower case", "mari maasikas"},
		{"header mixed case", "Mari Maasikas"},
		{"Estonian letters", "ÕPILANE MÄGI"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			name := testSubjectName
			if tc.name == "Estonian letters" {
				name = "Õpilane Mägi"
			}
			body := loggedInHTML(tc.active, name, testSubjectCode, pageOptions{})
			page, err := parsePage([]byte(body))
			if err != nil {
				t.Fatalf("parsePage: %v", err)
			}
			if page.kind != pageLoggedIn || page.actor.Name != name || page.actor.ID != testSubjectCode {
				t.Fatalf("page = %+v, want actor %q", page, name)
			}
		})
	}
}

func TestPageMethods(t *testing.T) {
	svc := newTestService()
	person := pageFixture(t)
	ctx := context.Background()

	t.Run("complete login", func(t *testing.T) {
		fc := taratest.NewFakeClient(svc, false)
		fc.On("main", 200, person)
		actor, exp, err := svc.CompleteLogin(ctx, fc)
		if err != nil {
			t.Fatalf("CompleteLogin code %q", tara.CodeOf(err))
		}
		if actor.ID != testSubjectCode || actor.Name != testSubjectName || actor.Kind != "person" || actor.Relation != "SELF" {
			t.Fatalf("CompleteLogin actor = %+v", actor)
		}
		if !exp.IsZero() {
			t.Fatalf("CompleteLogin expiry = %v, want zero", exp)
		}
		reqs := fc.Requests()
		if len(reqs) != 1 || reqs[0].Endpoint != "main" || reqs[0].Header.Get("Accept") != acceptHTML {
			t.Fatal("CompleteLogin did not send one HTML main request")
		}
	})

	t.Run("liveness and verify self", func(t *testing.T) {
		fc := taratest.NewFakeClient(svc, false)
		fc.On("main", 200, person)
		exp, err := svc.Liveness(ctx, fc)
		if err != nil || !exp.IsZero() {
			t.Fatalf("Liveness exp=%v err=%v", exp, err)
		}
		fc2 := taratest.NewFakeClient(svc, false)
		fc2.On("main", 200, person)
		actor, err := svc.VerifySelf(ctx, fc2)
		if err != nil || actor.ID != testSubjectCode || actor.Name != testSubjectName {
			t.Fatalf("VerifySelf actor=%+v err=%v", actor, err)
		}
	})

	t.Run("logged out is expired", func(t *testing.T) {
		loggedOut := `<html><body><button>SISENEN</button></body></html>`
		for _, run := range []struct {
			name string
			fn   func(*taratest.FakeClient) error
		}{
			{"CompleteLogin", func(fc *taratest.FakeClient) error {
				_, _, err := svc.CompleteLogin(ctx, fc)
				return err
			}},
			{"Liveness", func(fc *taratest.FakeClient) error {
				_, err := svc.Liveness(ctx, fc)
				return err
			}},
			{"VerifySelf", func(fc *taratest.FakeClient) error {
				_, err := svc.VerifySelf(ctx, fc)
				return err
			}},
		} {
			t.Run(run.name, func(t *testing.T) {
				fc := taratest.NewFakeClient(svc, false)
				fc.On("main", 200, loggedOut)
				err := run.fn(fc)
				if !errors.Is(err, tara.ErrExpired) {
					t.Fatalf("logged-out page error = %v, want ErrExpired", err)
				}
			})
		}
	})

	t.Run("404 is not expired", func(t *testing.T) {
		fc := taratest.NewFakeClient(svc, false)
		fc.On("main", 404, `<html><body><button>SISENEN</button></body></html>`)
		_, err := svc.Liveness(ctx, fc)
		if err == nil || errors.Is(err, tara.ErrExpired) || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("Liveness 404 error = %v, want upstream failure", err)
		}
		fc2 := taratest.NewFakeClient(svc, false)
		fc2.On("main", 404, `<html><body><button>SISENEN</button></body></html>`)
		_, err = svc.VerifySelf(ctx, fc2)
		if err == nil || errors.Is(err, tara.ErrExpired) || tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Fatalf("VerifySelf 404 error = %v, want resource_denied", err)
		}
	})

	t.Run("missing label is unreadable", func(t *testing.T) {
		body := loggedInHTML(strings.ToUpper(testSubjectName), testSubjectName, testSubjectCode, pageOptions{noRole: true})
		fc := taratest.NewFakeClient(svc, false)
		fc.On("main", 200, body)
		_, err := svc.Liveness(ctx, fc)
		if err == nil || errors.Is(err, tara.ErrExpired) || err.Error() != "upstream_failure: unreadable answer" {
			t.Fatalf("Liveness missing label error = %v", err)
		}
	})

	t.Run("status mapping", func(t *testing.T) {
		cases := []struct {
			status int
			want   error
			code   tara.Code
		}{
			{401, tara.ErrExpired, tara.CodeUpstream},
			{403, tara.ErrMaybeExpired, tara.CodeUpstream},
			{500, nil, tara.CodeUpstream},
			{429, nil, tara.CodeUpstream},
		}
		for _, tc := range cases {
			fc := taratest.NewFakeClient(svc, false)
			fc.On("main", tc.status, testMarker)
			_, err := svc.Liveness(ctx, fc)
			if tc.want != nil {
				if !errors.Is(err, tc.want) {
					t.Errorf("Liveness %d error = %v, want %v", tc.status, err, tc.want)
				}
			} else if tara.CodeOf(err) != tc.code {
				t.Errorf("Liveness %d code = %q, want %q", tc.status, tara.CodeOf(err), tc.code)
			}
			if err != nil && strings.Contains(err.Error(), testMarker) {
				t.Errorf("Liveness %d error repeats the body", tc.status)
			}
		}
		fc := taratest.NewFakeClient(svc, false)
		fc.On("main", 401, "")
		if _, err := svc.VerifySelf(ctx, fc); !errors.Is(err, tara.ErrMaybeExpired) {
			t.Errorf("VerifySelf 401 = %v, want ErrMaybeExpired", err)
		}
	})

	t.Run("206 is not parsed as a page", func(t *testing.T) {
		fc := taratest.NewFakeClient(svc, false)
		fc.On("main", http.StatusPartialContent, `<html><body><button>SISENEN</button></body></html>`)
		_, err := svc.Liveness(ctx, fc)
		if err == nil || errors.Is(err, tara.ErrExpired) || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("Liveness 206 error = %v, want upstream failure", err)
		}
		fc2 := taratest.NewFakeClient(svc, false)
		fc2.On("main", http.StatusPartialContent, person)
		if _, _, err := svc.CompleteLogin(ctx, fc2); err == nil || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("CompleteLogin 206 error = %v, want upstream failure", err)
		}
		fc3 := taratest.NewFakeClient(svc, false)
		fc3.On("main", http.StatusPartialContent, person)
		if _, err := svc.VerifySelf(ctx, fc3); err == nil || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("VerifySelf 206 error = %v, want upstream failure", err)
		}
	})

	t.Run("company role refused", func(t *testing.T) {
		body := loggedInHTML(fakeCompanyName, testSubjectName, testSubjectCode, pageOptions{})
		fc := taratest.NewFakeClient(svc, false)
		fc.On("main", 200, body)
		_, _, err := svc.CompleteLogin(ctx, fc)
		if err == nil || tara.CodeOf(err) != tara.CodeActorRefused {
			t.Fatalf("CompleteLogin company role error = %v", err)
		}
	})

	t.Run("nil client", func(t *testing.T) {
		if _, _, err := svc.CompleteLogin(ctx, nil); tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatal("nil client not refused")
		}
	})
}

func TestWhoamiTool(t *testing.T) {
	svc := newTestService()
	cli := taratest.NewToolClient(svc, "whoami", false)
	cli.On("main", 200, pageFixture(t))
	op := taratest.NewOp(cli,
		tara.Actor{ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF"},
		tara.Actor{ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF"})
	var handler service.Handler
	for _, tool := range svc.Tools() {
		if tool.Name == "whoami" {
			handler = tool.Handler
			break
		}
	}
	if handler == nil {
		t.Fatal("no whoami tool")
	}
	result, err := handler(context.Background(), op, []byte(`{}`))
	if err != nil {
		t.Fatalf("whoami error code %q", tara.CodeOf(err))
	}
	got, ok := result.(whoamiResult)
	if !ok || got.PersonalCode != testSubjectCode || got.Name != testSubjectName {
		t.Fatalf("whoami result = %#v", result)
	}
	reqs := cli.Requests()
	if len(reqs) != 1 || reqs[0].Endpoint != "main" || reqs[0].Header.Get("Accept") != acceptHTML {
		t.Fatal("whoami did not send one HTML main request")
	}
}

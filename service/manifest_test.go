package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The manifest tests run on synthetic plugins only: a fixed https origin,
// one scripted authn provider per binding, and tools with closed schemas.

const testOrigin = "https://svc.example"

// fakeProvider is a scripted authn.Provider with a fixed offer list.
type fakeProvider struct {
	id      string
	binding string
	offers  []authn.Offer
}

func (f *fakeProvider) ID() string { return f.id }

func (f *fakeProvider) Offers() []authn.Offer { return f.offers }

func (f *fakeProvider) Run(context.Context, authn.Runtime, authn.Offer, authn.Start) (authn.Proof, error) {
	return authn.Proof{Kind: authn.SessionInJar}, nil
}

// qrOffer is the plain Smart-ID QR offer on one binding and provider.
func qrOffer(binding, provider string) authn.Offer {
	return authn.Offer{
		Binding:  binding,
		Provider: provider,
		Method:   authn.MethodSmartIDQR,
		Input:    authn.InputNone,
		Surface:  authn.SurfaceQRLink,
	}
}

// testBinding returns a binding that passes authn.ValidateBinding on
// testOrigin: the QR method, one route, working Prepare and Finalize.
func testBinding(key string) authn.Binding {
	return authn.Binding{
		Key: key,
		Provider: &fakeProvider{
			id:      key,
			binding: key,
			offers:  []authn.Offer{qrOffer(key, key)},
		},
		Allowed: []authn.Method{authn.MethodSmartIDQR},
		Routes:  []authn.Route{{Key: "start", Method: "GET", Path: "/sso/login"}},
		Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
			return authn.Start{}, nil
		},
		Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
	}
}

// fakePlugin is a complete, valid portal declaration unless a test breaks
// one of its parts.
type fakePlugin struct {
	name      string
	origin    string
	tools     []Tool
	manifest  Manifest
	endpoints []tara.Endpoint // nil means the default single GET endpoint
}

var _ Plugin = (*fakePlugin)(nil)

func (p *fakePlugin) Name() string   { return p.name }
func (p *fakePlugin) Title() string  { return "Fake portal" }
func (p *fakePlugin) Origin() string { return p.origin }
func (p *fakePlugin) Endpoints() []tara.Endpoint {
	if p.endpoints != nil {
		return p.endpoints
	}
	return []tara.Endpoint{{Name: "data", Method: "GET", Path: "/api/data", AgentReadable: true}}
}
func (p *fakePlugin) LoginStart() string   { return p.origin + "/sso/login" }
func (p *fakePlugin) LoginHosts() []string { return nil }
func (p *fakePlugin) CompleteLogin(context.Context, tara.Client) (tara.Actor, time.Time, error) {
	return tara.Actor{}, time.Time{}, nil
}
func (p *fakePlugin) Refresh(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, nil
}
func (p *fakePlugin) Liveness(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, nil
}
func (p *fakePlugin) Tools() []Tool      { return p.tools }
func (p *fakePlugin) Manifest() Manifest { return p.manifest }

// validPlugin returns a plugin named name whose every declaration passes.
func validPlugin(name string) *fakePlugin {
	return &fakePlugin{
		name:   name,
		origin: testOrigin,
		tools:  []Tool{validTool("one")},
		manifest: Manifest{
			Category: "state",
			Icon:     "shield",
			Order:    10,
			Policy:   validPolicy(),
		},
	}
}

func validPolicy() tara.Policy {
	return tara.Policy{
		Login:   tara.LoginPlan{Bindings: []authn.Binding{testBinding("govsso")}},
		Session: tara.SessionPolicy{Mode: tara.Renew, Margin: 5 * time.Minute},
		Cookies: []tara.CookieRule{{Name: "SESSION", Path: "/", Required: true}},
	}
}

func validTool(name string) Tool {
	return Tool{
		Name:        name,
		Description: "Reads one thing.",
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false}`),
		Handler:     func(context.Context, *tara.Op, json.RawMessage) (any, error) { return nil, nil },
	}
}

// wantCompileFails asserts Compile refuses providers: with a bad_request
// whose message names want, and with no policy map handed back.
func wantCompileFails(t *testing.T, providers []Provider, want string) {
	t.Helper()
	got, err := Compile(providers)
	if err == nil {
		t.Fatalf("Compile returned no error, want one mentioning %q", want)
	}
	if code := tara.CodeOf(err); code != tara.CodeBadRequest {
		t.Fatalf("code = %q, want bad_request (err %q)", code, err)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %q, want it to mention %q", err, want)
	}
	if got != nil {
		t.Fatalf("Compile returned a map together with its error: %v", got)
	}
}

func TestCompileRejectsDuplicates(t *testing.T) {
	// Control: distinct services, bindings, routes and tools compile, and
	// the map is keyed by the existing service names.
	alpha := validPlugin("alpha")
	beta := validPlugin("beta")
	beta.origin = "https://other.example"
	beta.manifest.Policy.Login.Bindings = []authn.Binding{
		testBinding("govsso"),
		testBinding("smit"),
	}
	beta.tools = []Tool{validTool("one"), validTool("two")}
	got, err := Compile([]Provider{alpha, beta})
	if err != nil {
		t.Fatalf("Compile of distinct providers returned an error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("Compile returned %d policies, want 2", len(got))
	}
	if _, ok := got["alpha"]; !ok {
		t.Fatalf("Compile has no policy for service alpha: %v", keysOf(got))
	}
	if _, ok := got["beta"]; !ok {
		t.Fatalf("Compile has no policy for service beta: %v", keysOf(got))
	}

	t.Run("duplicate service", func(t *testing.T) {
		other := validPlugin("alpha")
		other.origin = "https://other.example"
		wantCompileFails(t, []Provider{validPlugin("alpha"), other}, "service")
	})

	t.Run("duplicate binding", func(t *testing.T) {
		p := validPlugin("a")
		p.manifest.Policy.Login.Bindings = []authn.Binding{
			testBinding("govsso"),
			testBinding("govsso"),
		}
		wantCompileFails(t, []Provider{p}, "binding")
	})

	t.Run("duplicate route", func(t *testing.T) {
		p := validPlugin("a")
		b := testBinding("govsso")
		b.Routes = []authn.Route{
			{Key: "start", Method: "GET", Path: "/sso/login"},
			{Key: "start", Method: "POST", Path: "/sso/accept"},
		}
		p.manifest.Policy.Login.Bindings = []authn.Binding{b}
		wantCompileFails(t, []Provider{p}, "route")
	})

	t.Run("duplicate tool", func(t *testing.T) {
		p := validPlugin("a")
		p.tools = []Tool{validTool("one"), validTool("one")}
		wantCompileFails(t, []Provider{p}, "tool")
	})
}

func keysOf(m map[string]tara.Policy) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// bareProvider is a Provider without a Manifest: a legacy test fixture that
// Compile cannot give a policy for.
type bareProvider struct{ name string }

func (b bareProvider) Name() string   { return b.name }
func (b bareProvider) Title() string  { return "Bare" }
func (b bareProvider) Origin() string { return testOrigin }
func (b bareProvider) Endpoints() []tara.Endpoint {
	return []tara.Endpoint{{Name: "data", Method: "GET", Path: "/api/data", AgentReadable: true}}
}
func (b bareProvider) LoginStart() string   { return testOrigin + "/sso/login" }
func (b bareProvider) LoginHosts() []string { return nil }
func (b bareProvider) CompleteLogin(context.Context, tara.Client) (tara.Actor, time.Time, error) {
	return tara.Actor{}, time.Time{}, nil
}
func (b bareProvider) Refresh(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, nil
}
func (b bareProvider) Liveness(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, nil
}
func (b bareProvider) Tools() []Tool { return nil }

var _ Provider = bareProvider{}

func TestCompileRejectsBadList(t *testing.T) {
	t.Run("empty list", func(t *testing.T) {
		wantCompileFails(t, nil, "provider")
	})
	t.Run("nil provider", func(t *testing.T) {
		wantCompileFails(t, []Provider{nil}, "provider")
	})
	t.Run("provider without a manifest", func(t *testing.T) {
		wantCompileFails(t, []Provider{bareProvider{name: "old"}}, "manifest")
	})
}

func TestBadTool(t *testing.T) {
	// Control: the valid tool compiles.
	if _, err := Compile([]Provider{validPlugin("a")}); err != nil {
		t.Fatalf("Compile of the valid plugin returned an error: %v", err)
	}

	cases := []struct {
		name string
		mut  func(*Tool)
		want string
	}{
		{"no name", func(tl *Tool) { tl.Name = "" }, "name"},
		{"no description", func(tl *Tool) { tl.Description = "" }, "description"},
		{"nil handler", func(tl *Tool) { tl.Handler = nil }, "handler"},
		{"missing schema", func(tl *Tool) { tl.InputSchema = nil }, "schema"},
		{"open schema", func(tl *Tool) {
			tl.InputSchema = json.RawMessage(`{"type":"object"}`)
		}, "schema"},
		{"additionalProperties true", func(tl *Tool) {
			tl.InputSchema = json.RawMessage(`{"type":"object","additionalProperties":true}`)
		}, "schema"},
		{"additionalProperties not a bool", func(tl *Tool) {
			tl.InputSchema = json.RawMessage(`{"type":"object","additionalProperties":"false"}`)
		}, "schema"},
		{"schema is not an object", func(tl *Tool) {
			tl.InputSchema = json.RawMessage(`[1,2]`)
		}, "schema"},
		{"schema type is not object", func(tl *Tool) {
			tl.InputSchema = json.RawMessage(`{"type":"array","additionalProperties":false}`)
		}, "schema"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bad := validTool("one")
			c.mut(&bad)
			p := validPlugin("a")
			p.tools = []Tool{bad}
			wantCompileFails(t, []Provider{p}, "tool")
		})
	}
}

// careSourcePlugin is a valid plugin that also declares the care source.
type careSourcePlugin struct{ *fakePlugin }

func (*careSourcePlugin) ReadCare(context.Context, *tara.Op) (tara.CareData, error) {
	return tara.CareData{}, nil
}

// embeddedCareSource gets its ReadCare only by embedding another care source.
type embeddedCareSource struct{ *careSourcePlugin }

// overriddenCareSource embeds another care source and replaces ReadCare with
// its own implementation.
type overriddenCareSource struct{ *careSourcePlugin }

func (*overriddenCareSource) ReadCare(context.Context, *tara.Op) (tara.CareData, error) {
	return tara.CareData{}, nil
}

// bareCareSource is a care source plugin with no stored read.
func bareCareSource(name, origin string) *careSourcePlugin {
	p := &careSourcePlugin{fakePlugin: validPlugin(name)}
	p.origin = origin
	p.tools = []Tool{validTool("one")}
	return p
}

// storedReadTool is the one stored read descriptor of the care source.
func storedReadTool() Tool {
	return Tool{
		Name:        "care_team",
		Description: "Returns the stored family doctor evidence.",
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`),
		Handler: func(context.Context, *tara.Op, json.RawMessage) (any, error) {
			return CareQuery{}, nil
		},
		StoredRead: "care_team",
	}
}

func careSource() *careSourcePlugin {
	p := &careSourcePlugin{fakePlugin: validPlugin("health")}
	p.tools = []Tool{validTool("one"), storedReadTool()}
	return p
}

func TestCompileStoredRead(t *testing.T) {
	// Control: one care source with its one stored read compiles.
	if _, err := Compile([]Provider{careSource()}); err != nil {
		t.Fatalf("Compile of a valid stored read returned an error: %v", err)
	}

	t.Run("stored read on an ordinary provider", func(t *testing.T) {
		p := validPlugin("a")
		p.tools = []Tool{validTool("one"), storedReadTool()}
		wantCompileFails(t, []Provider{p}, "care source")
	})
	t.Run("wrong stored operation", func(t *testing.T) {
		p := careSource()
		tool := storedReadTool()
		tool.StoredRead = "fines"
		p.tools = []Tool{validTool("one"), tool}
		wantCompileFails(t, []Provider{p}, "care_team")
	})
	t.Run("wrong stored tool name", func(t *testing.T) {
		p := careSource()
		tool := storedReadTool()
		tool.Name = "care_history"
		p.tools = []Tool{validTool("one"), tool}
		wantCompileFails(t, []Provider{p}, "care_team")
	})
	t.Run("stored read writing", func(t *testing.T) {
		p := careSource()
		tool := storedReadTool()
		tool.Write = true
		p.tools = []Tool{validTool("one"), tool}
		wantCompileFails(t, []Provider{p}, "write")
	})
	t.Run("stored read with an effect", func(t *testing.T) {
		p := careSource()
		tool := storedReadTool()
		tool.Effect = "acknowledges receipt"
		p.tools = []Tool{validTool("one"), tool}
		wantCompileFails(t, []Provider{p}, "effect")
	})
	t.Run("competing care source", func(t *testing.T) {
		second := &careSourcePlugin{fakePlugin: validPlugin("other")}
		second.origin = "https://other.example"
		second.tools = []Tool{validTool("one")}
		wantCompileFails(t, []Provider{careSource(), second}, "care source")
	})
	t.Run("competing stored read source", func(t *testing.T) {
		second := &careSourcePlugin{fakePlugin: validPlugin("other")}
		second.origin = "https://other.example"
		second.tools = []Tool{validTool("one"), storedReadTool()}
		wantCompileFails(t, []Provider{careSource(), second}, "care source")
	})
	t.Run("competing care source without stored read", func(t *testing.T) {
		first := bareCareSource("alpha", testOrigin)
		second := bareCareSource("beta", "https://other.example")
		wantCompileFails(t, []Provider{first, second}, "care source")
	})
	t.Run("competing embedded care source", func(t *testing.T) {
		first := &embeddedCareSource{careSourcePlugin: bareCareSource("alpha", testOrigin)}
		second := &embeddedCareSource{careSourcePlugin: bareCareSource("beta", "https://other.example")}
		wantCompileFails(t, []Provider{first, second}, "care source")
	})
	t.Run("competing overridden care source", func(t *testing.T) {
		first := &overriddenCareSource{careSourcePlugin: bareCareSource("alpha", testOrigin)}
		second := &overriddenCareSource{careSourcePlugin: bareCareSource("beta", "https://other.example")}
		wantCompileFails(t, []Provider{first, second}, "care source")
	})
}

func TestPolicyCopies(t *testing.T) {
	cookies := []tara.CookieRule{{Name: "SESSION", Path: "/keep", Required: true}}
	allowed := []authn.Method{authn.MethodSmartIDQR, authn.MethodSmartIDCode}
	routes := []authn.Route{{Key: "start", Method: "GET", Path: "/sso/login"}}
	ruleRoutes := []authn.Route{{Key: "poll", Method: "GET", Path: "/poll"}}
	providerRoutes := []authn.OriginRule{{Origin: "https://issuer.example", Routes: ruleRoutes}}
	prov := &fakeProvider{
		id:      "govsso",
		binding: "govsso",
		offers: []authn.Offer{
			qrOffer("govsso", "govsso"),
			{
				Binding:  "govsso",
				Provider: "govsso",
				Method:   authn.MethodSmartIDCode,
				Input:    authn.InputWidget,
				Surface:  authn.SurfaceWidget,
				Choices:  []authn.Method{authn.MethodSmartIDCode, authn.MethodSmartIDQR},
			},
		},
	}
	b := authn.Binding{
		Key:            "govsso",
		Provider:       prov,
		Allowed:        allowed,
		Routes:         routes,
		ProviderRoutes: providerRoutes,
		Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
			return authn.Start{}, nil
		},
		Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
		MaxAge:   12 * time.Hour,
	}
	bindings := []authn.Binding{b}
	pol := tara.Policy{
		Login:   tara.LoginPlan{Bindings: bindings},
		Session: tara.SessionPolicy{Mode: tara.Renew, Margin: 5 * time.Minute, MaxAge: time.Hour},
		Cookies: cookies,
	}
	p := validPlugin("a")
	p.manifest.Policy = pol

	got, err := Compile([]Provider{p})
	if err != nil {
		t.Fatalf("Compile returned an error: %v", err)
	}
	compiled, ok := got["a"]
	if !ok {
		t.Fatalf("Compile has no policy for service a: %v", keysOf(got))
	}

	// Mutate every nested slice of the original declaration in place. The
	// compiled result must not move.
	cookies[0].Name = "STOLEN"
	cookies[0].Path = "/evil"
	bindings[0].Key = "other"
	allowed[0] = authn.MethodMobileID
	routes[0].Method = "DELETE"
	routes[0].Path = "/gone"
	providerRoutes[0].Origin = "https://evil.example"
	ruleRoutes[0].Key = "renamed"

	if len(compiled.Cookies) != 1 {
		t.Fatalf("compiled has %d cookie rules, want 1", len(compiled.Cookies))
	}
	if compiled.Cookies[0].Name != "SESSION" || compiled.Cookies[0].Path != "/keep" || !compiled.Cookies[0].Required {
		t.Fatalf("compiled cookie rule changed: %+v", compiled.Cookies[0])
	}
	if len(compiled.Login.Bindings) != 1 {
		t.Fatalf("compiled has %d bindings, want 1", len(compiled.Login.Bindings))
	}
	cb := compiled.Login.Bindings[0]
	if cb.Key != "govsso" {
		t.Fatalf("compiled binding key changed: %q", cb.Key)
	}
	if cb.MaxAge != 12*time.Hour {
		t.Fatalf("compiled binding MaxAge = %v, want 12h", cb.MaxAge)
	}
	if len(cb.Allowed) != 2 || cb.Allowed[0] != authn.MethodSmartIDQR || cb.Allowed[1] != authn.MethodSmartIDCode {
		t.Fatalf("compiled allowed methods changed: %v", cb.Allowed)
	}
	if len(cb.Routes) != 1 || cb.Routes[0] != (authn.Route{Key: "start", Method: "GET", Path: "/sso/login"}) {
		t.Fatalf("compiled routes changed: %v", cb.Routes)
	}
	if len(cb.ProviderRoutes) != 1 {
		t.Fatalf("compiled has %d provider rules, want 1", len(cb.ProviderRoutes))
	}
	cr := cb.ProviderRoutes[0]
	if cr.Origin != "https://issuer.example" {
		t.Fatalf("compiled provider origin changed: %q", cr.Origin)
	}
	if len(cr.Routes) != 1 || cr.Routes[0].Key != "poll" {
		t.Fatalf("compiled provider routes changed: %v", cr.Routes)
	}
	if compiled.Session != (tara.SessionPolicy{Mode: tara.Renew, Margin: 5 * time.Minute, MaxAge: time.Hour}) {
		t.Fatalf("compiled session policy changed: %+v", compiled.Session)
	}
}

func TestCompileRejectsBadManifest(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*Manifest)
		want string
	}{
		{"empty category", func(m *Manifest) { m.Category = "" }, "category"},
		{"empty category segment", func(m *Manifest) { m.Category = "health//labs" }, "category"},
		{"uppercase category", func(m *Manifest) { m.Category = "Health" }, "category"},
		{"category with space", func(m *Manifest) { m.Category = "state " }, "category"},
		{"category with dot path", func(m *Manifest) { m.Category = "../etc" }, "category"},
		{"empty icon", func(m *Manifest) { m.Icon = "" }, "icon"},
		{"icon with slash", func(m *Manifest) { m.Icon = "a/b" }, "icon"},
		{"negative order", func(m *Manifest) { m.Order = -1 }, "order"},
		{"unknown method in a binding", func(m *Manifest) {
			b := testBinding("govsso")
			b.Allowed = []authn.Method{"carrier-pigeon"}
			m.Policy.Login.Bindings = []authn.Binding{b}
		}, "method"},
		{"impossible schedule", func(m *Manifest) {
			m.Policy.Session = tara.SessionPolicy{Mode: tara.Probe}
		}, "probe"},
		{"malformed cookie", func(m *Manifest) {
			m.Policy.Cookies = []tara.CookieRule{{Name: "a=b", Path: "/"}}
		}, "cookie"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := validPlugin("a")
			c.mut(&p.manifest)
			wantCompileFails(t, []Provider{p}, c.want)
		})
	}
	// Order zero is legal: it sorts last, it is not broken.
	p := validPlugin("a")
	p.manifest.Order = 0
	if _, err := Compile([]Provider{p}); err != nil {
		t.Fatalf("Compile of a zero-order plugin returned an error: %v", err)
	}
}

// TestCompileRejectsClaimCollision checks that Compile validates the claims
// of the whole provider set, including duplicates inside one manifest and
// across two providers.
func TestCompileRejectsClaimCollision(t *testing.T) {
	withClaims := func(name, origin string, claims tara.PlatformClaims) *fakePlugin {
		p := validPlugin(name)
		p.origin = origin
		p.manifest.Policy.Platforms = claims
		return p
	}
	cases := []struct {
		name      string
		providers []Provider
		want      string
	}{
		{
			"host inside one plugin",
			[]Provider{withClaims("a", testOrigin, tara.PlatformClaims{
				Hosts: []string{"portal.example", "portal.example"},
			})},
			"host",
		},
		{
			"host across plugins",
			[]Provider{
				withClaims("a", testOrigin, tara.PlatformClaims{Hosts: []string{"portal.example"}}),
				withClaims("b", "https://other.example", tara.PlatformClaims{Hosts: []string{"portal.example"}}),
			},
			"host",
		},
		{
			"host is not normalized",
			[]Provider{withClaims("a", testOrigin, tara.PlatformClaims{
				Hosts: []string{"https://portal.example/path"},
			})},
			"host",
		},
		{
			"code inside one plugin",
			[]Provider{withClaims("a", testOrigin, tara.PlatformClaims{
				Codes: []string{"P1", "P1"},
			})},
			"code",
		},
		{
			"code across plugins",
			[]Provider{
				withClaims("a", testOrigin, tara.PlatformClaims{Codes: []string{"P1"}}),
				withClaims("b", "https://other.example", tara.PlatformClaims{Codes: []string{"P1"}}),
			},
			"code",
		},
		{
			"empty code",
			[]Provider{withClaims("a", testOrigin, tara.PlatformClaims{
				Codes: []string{""},
			})},
			"code",
		},
		{
			"practice inside one plugin",
			[]Provider{withClaims("a", testOrigin, tara.PlatformClaims{
				PracticeRegCodes: []string{"00012345", "00012345"},
			})},
			"practice",
		},
		{
			"practice across plugins",
			[]Provider{
				withClaims("a", testOrigin, tara.PlatformClaims{PracticeRegCodes: []string{"00012345"}}),
				withClaims("b", "https://other.example", tara.PlatformClaims{PracticeRegCodes: []string{"00012345"}}),
			},
			"practice",
		},
		{
			"malformed practice",
			[]Provider{withClaims("a", testOrigin, tara.PlatformClaims{
				PracticeRegCodes: []string{"1234567"},
			})},
			"practice",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wantCompileFails(t, c.providers, c.want)
		})
	}
}

// TestClaimsFrozen checks that Compile copies every platform claim slice and
// that mutating the manifest after compilation cannot move the compiled policy.
func TestClaimsFrozen(t *testing.T) {
	hosts := []string{"portal.example"}
	codes := []string{"P1"}
	regs := []string{"00012345"}
	p := validPlugin("a")
	p.manifest.Policy.Platforms = tara.PlatformClaims{
		Hosts:            hosts,
		Codes:            codes,
		PracticeRegCodes: regs,
	}
	got, err := Compile([]Provider{p})
	if err != nil {
		t.Fatalf("Compile returned an error: %v", err)
	}
	compiled := got["a"]
	if len(compiled.Platforms.Hosts) != 1 || compiled.Platforms.Hosts[0] != "portal.example" {
		t.Fatalf("compiled hosts = %v, want [portal.example]", compiled.Platforms.Hosts)
	}
	if len(compiled.Platforms.Codes) != 1 || compiled.Platforms.Codes[0] != "P1" {
		t.Fatalf("compiled codes = %v, want [P1]", compiled.Platforms.Codes)
	}
	if len(compiled.Platforms.PracticeRegCodes) != 1 || compiled.Platforms.PracticeRegCodes[0] != "00012345" {
		t.Fatalf("compiled practice registrations = %v, want [00012345]", compiled.Platforms.PracticeRegCodes)
	}

	hosts[0] = "stolen.example"
	codes[0] = "STOLEN"
	regs[0] = "99999999"
	if compiled.Platforms.Hosts[0] != "portal.example" {
		t.Fatalf("compiled host changed to %q after the manifest was mutated", compiled.Platforms.Hosts[0])
	}
	if compiled.Platforms.Codes[0] != "P1" {
		t.Fatalf("compiled code changed to %q after the manifest was mutated", compiled.Platforms.Codes[0])
	}
	if compiled.Platforms.PracticeRegCodes[0] != "00012345" {
		t.Fatalf("compiled practice registration changed to %q after the manifest was mutated",
			compiled.Platforms.PracticeRegCodes[0])
	}

	idx, err := tara.NewPlatformIndex(map[string]tara.PlatformClaims{"a": compiled.Platforms})
	if err != nil {
		t.Fatalf("NewPlatformIndex of the compiled claims returned an error: %v", err)
	}
	wantPlatformMatch(t, idx, "portal.example", "", "a", "host")
	wantPlatformMatch(t, idx, "stolen.example", "", "", "none")
}

// wantPlatformMatch is the service-side check of one platform lookup.
func wantPlatformMatch(t *testing.T, idx *tara.PlatformIndex, host, reg, service, kind string) {
	t.Helper()
	gotService, gotKind := idx.Match(host, reg)
	if gotService != service || gotKind != kind {
		t.Fatalf("Match returned (%q, %q), want (%q, %q)", gotService, gotKind, service, kind)
	}
}

// TestCompileRequiresMultiplexedValidators checks that Compile refuses a
// plugin whose multiplexed POST operations omit a validator, and accepts the
// same operations when each declares its own.
func TestCompileRequiresMultiplexedValidators(t *testing.T) {
	const path = "/rest/general-request"
	valid := func([]byte) error { return errors.New("fetch payload only") }
	other := func([]byte) error { return errors.New("save payload only") }
	endpoints := []tara.Endpoint{
		{Name: "fetch", Method: "POST", Path: path, AgentReadable: true, ValidateBody: valid},
		{Name: "save", Method: "POST", Path: path, StateChanging: true, ValidateBody: other},
	}

	p := validPlugin("a")
	p.endpoints = endpoints
	if _, err := Compile([]Provider{p}); err != nil {
		t.Fatalf("Compile() of two validated operations = %v, want nil", err)
	}

	missing := append([]tara.Endpoint(nil), endpoints...)
	missing[1].ValidateBody = nil
	bad := validPlugin("a")
	bad.endpoints = missing
	wantCompileFails(t, []Provider{bad}, "multiplexed POST requires a body validator")
}

// TestNamedWriteOnly checks that Compile binds endpoint tool references to
// exact declared tools: AgentWriteTool must name a declared write tool and
// OnlyTool must name a declared tool, spelling included.
func TestNamedWriteOnly(t *testing.T) {
	readTool := validTool("reader")
	writeTool := validTool("writer")
	writeTool.Write = true

	base := func() *fakePlugin {
		p := validPlugin("a")
		p.tools = []Tool{readTool, writeTool}
		p.endpoints = []tara.Endpoint{
			{Name: "read", Method: "GET", Path: "/api/read", AgentReadable: true},
			{Name: "restricted", Method: "GET", Path: "/api/restricted", AgentReadable: true, OnlyTool: "reader"},
			{Name: "context", Method: "GET", Path: "/api/context", AgentReadable: true, OnlyTool: "writer"},
			{Name: "save", Method: "PUT", Path: "/api/save", StateChanging: true, AgentWriteTool: "writer"},
		}
		return p
	}
	if _, err := Compile([]Provider{base()}); err != nil {
		t.Fatalf("Compile() of exact endpoint tool references = %v, want nil", err)
	}

	cases := []struct {
		name string
		mut  func(*fakePlugin)
		want string
	}{
		{
			name: "write endpoint names an undeclared tool",
			mut:  func(p *fakePlugin) { p.endpoints[3].AgentWriteTool = "missing" },
			want: `bad_request: service a: endpoint "save" names tool "missing", which is not a declared write tool`,
		},
		{
			name: "write endpoint names a read tool",
			mut:  func(p *fakePlugin) { p.endpoints[3].AgentWriteTool = "reader" },
			want: `bad_request: service a: endpoint "save" names tool "reader", which is not a declared write tool`,
		},
		{
			name: "write endpoint reference is case-sensitive",
			mut:  func(p *fakePlugin) { p.endpoints[3].AgentWriteTool = "Writer" },
			want: `bad_request: service a: endpoint "save" names tool "Writer", which is not a declared write tool`,
		},
		{
			name: "only-tool reference names an undeclared tool",
			mut:  func(p *fakePlugin) { p.endpoints[2].OnlyTool = "missing" },
			want: `bad_request: service a: endpoint "context" names only tool "missing", which is not declared`,
		},
		{
			name: "only-tool reference is case-sensitive",
			mut:  func(p *fakePlugin) { p.endpoints[1].OnlyTool = "Reader" },
			want: `bad_request: service a: endpoint "restricted" names only tool "Reader", which is not declared`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := base()
			tc.mut(p)
			got, err := Compile([]Provider{p})
			if err == nil {
				t.Fatalf("Compile(%s) returned no error, want %q", tc.name, tc.want)
			}
			if got != nil {
				t.Fatalf("Compile(%s) returned policies together with an error", tc.name)
			}
			if code := tara.CodeOf(err); code != tara.CodeBadRequest {
				t.Fatalf("Compile(%s) code = %q, want %q", tc.name, code, tara.CodeBadRequest)
			}
			if err.Error() != tc.want {
				t.Fatalf("Compile(%s) = %q, want %q", tc.name, err.Error(), tc.want)
			}
		})
	}
}

func TestCompileConfirmedTool(t *testing.T) {
	confirmed := func() Tool {
		tl := validTool("transfer")
		tl.Write = true
		tl.Confirmed = true
		tl.Dispatch = func(context.Context, *tara.Op, json.RawMessage) (any, error) {
			return nil, nil
		}
		return tl
	}

	t.Run("valid confirmed tool compiles", func(t *testing.T) {
		p := validPlugin("bank")
		p.tools = []Tool{confirmed()}
		if _, err := Compile([]Provider{p}); err != nil {
			t.Fatalf("Compile of a valid confirmed tool returned %v", err)
		}
	})
	t.Run("confirmed tool must write", func(t *testing.T) {
		p := validPlugin("bank")
		tl := confirmed()
		tl.Write = false
		p.tools = []Tool{tl}
		wantCompileFails(t, []Provider{p}, "must write")
	})
	t.Run("confirmed tool needs dispatch", func(t *testing.T) {
		p := validPlugin("bank")
		tl := confirmed()
		tl.Dispatch = nil
		p.tools = []Tool{tl}
		wantCompileFails(t, []Provider{p}, "no dispatch")
	})
	t.Run("dispatch requires confirmed", func(t *testing.T) {
		p := validPlugin("bank")
		tl := confirmed()
		tl.Confirmed = false
		p.tools = []Tool{tl}
		wantCompileFails(t, []Provider{p}, "requires a confirmed tool")
	})
}

func TestCompileToolActions(t *testing.T) {
	base := func() *fakePlugin {
		p := validPlugin("bank")
		p.tools = []Tool{validTool("transfer")}
		return p
	}
	t.Run("confirmed tool declares fixed words", func(t *testing.T) {
		p := base()
		tl := p.tools[0]
		tl.Write = true
		tl.Confirmed = true
		tl.Actions = []string{"preview", "ban"}
		tl.Dispatch = func(context.Context, *tara.Op, json.RawMessage) (any, error) { return nil, nil }
		p.tools = []Tool{tl}
		if _, err := Compile([]Provider{p}); err != nil {
			t.Fatalf("Compile of a confirmed tool with fixed actions returned %v", err)
		}
	})
	t.Run("read tool declares a marker word", func(t *testing.T) {
		p := base()
		tl := p.tools[0]
		tl.Actions = []string{"child"}
		p.tools = []Tool{tl}
		if _, err := Compile([]Provider{p}); err != nil {
			t.Fatalf("Compile of a read tool with a fixed marker returned %v", err)
		}
	})
	t.Run("non-confirmed write cannot declare actions", func(t *testing.T) {
		p := base()
		tl := p.tools[0]
		tl.Write = true
		tl.Actions = []string{"ban"}
		p.tools = []Tool{tl}
		wantCompileFails(t, []Provider{p}, "non-confirmed write tool cannot declare actions")
	})
	for _, word := range []string{"", "Ban", "two words", "ban2", "ban!", "_ban", "ban_", "ban__lift", strings.Repeat("a", 33)} {
		p := base()
		tl := p.tools[0]
		tl.Actions = []string{word}
		p.tools = []Tool{tl}
		wantCompileFails(t, []Provider{p}, "not a fixed word")
	}
	t.Run("duplicate action word", func(t *testing.T) {
		p := base()
		tl := p.tools[0]
		tl.Actions = []string{"ban", "ban"}
		p.tools = []Tool{tl}
		wantCompileFails(t, []Provider{p}, "duplicate action")
	})
}

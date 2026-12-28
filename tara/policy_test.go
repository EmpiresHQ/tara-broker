package tara

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// The policy tests run on synthetic declarations against a fixed https
// origin; nothing here touches a portal.

const policyOrigin = "https://portal.example"

// policyProvider is a scripted authn.Provider offering Smart-ID QR.
type policyProvider struct {
	id      string
	binding string
}

func (f policyProvider) ID() string { return f.id }

func (f policyProvider) Offers() []authn.Offer {
	return []authn.Offer{{
		Binding:  f.binding,
		Provider: f.id,
		Method:   authn.MethodSmartIDQR,
		Input:    authn.InputNone,
		Surface:  authn.SurfaceQRLink,
	}}
}

func (f policyProvider) Run(context.Context, authn.Runtime, authn.Offer, authn.Start) (authn.Proof, error) {
	return authn.Proof{}, nil
}

// policyBinding returns a binding that passes authn.ValidateBinding on
// policyOrigin.
func policyBinding(key string) authn.Binding {
	return authn.Binding{
		Key:      key,
		Provider: policyProvider{id: key, binding: key},
		Allowed:  []authn.Method{authn.MethodSmartIDQR},
		Routes:   []authn.Route{{Key: "start", Method: "GET", Path: "/sso/login"}},
		Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
			return authn.Start{}, nil
		},
		Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
	}
}

// goodPolicy is a whole policy that must pass on policyOrigin.
func goodPolicy() Policy {
	return Policy{
		Login:   LoginPlan{Bindings: []authn.Binding{policyBinding("govsso")}},
		Session: SessionPolicy{Mode: Renew, Margin: RefreshMargin},
		Cookies: []CookieRule{{Name: "__Host-SESSION", Path: "/", Required: true}},
	}
}

func TestBadPolicy(t *testing.T) {
	// Control: the good policy passes.
	if err := ValidatePolicy(goodPolicy(), policyOrigin); err != nil {
		t.Fatalf("ValidatePolicy of a good policy returned an error: %v", err)
	}
	// Passive with no schedule passes too: it asks for nothing.
	passive := goodPolicy()
	passive.Session = SessionPolicy{Mode: Passive}
	if err := ValidatePolicy(passive, policyOrigin); err != nil {
		t.Fatalf("ValidatePolicy of a Passive policy returned an error: %v", err)
	}
	// Renew by estimate uses zero margin and passes validation.
	estimate := goodPolicy()
	estimate.Session = SessionPolicy{Mode: Renew, Estimate: 8 * time.Minute}
	if err := ValidatePolicy(estimate, policyOrigin); err != nil {
		t.Fatalf("ValidatePolicy of a Renew-by-estimate policy returned an error: %v", err)
	}

	cases := []struct {
		name string
		mut  func(*Policy)
		fix  string
	}{
		{"no bindings", func(p *Policy) { p.Login = LoginPlan{} }, "binding"},
		{"binding without a key", func(p *Policy) {
			b := policyBinding("")
			p.Login.Bindings = []authn.Binding{b}
		}, "binding"},
		{"unknown method", func(p *Policy) {
			b := policyBinding("govsso")
			b.Allowed = []authn.Method{"carrier-pigeon"}
			p.Login.Bindings = []authn.Binding{b}
		}, "method"},
		{"unknown route method", func(p *Policy) {
			b := policyBinding("govsso")
			b.Routes = []authn.Route{{Key: "start", Method: "TRACE", Path: "/sso/login"}}
			p.Login.Bindings = []authn.Binding{b}
		}, "route"},
		{"no mode", func(p *Policy) { p.Session = SessionPolicy{} }, "mode"},
		{"unknown mode", func(p *Policy) {
			p.Session = SessionPolicy{Mode: Maintenance(42), Margin: time.Minute}
		}, "mode"},
		{"renew without margin", func(p *Policy) {
			p.Session = SessionPolicy{Mode: Renew}
		}, "margin"},
		{"renew with a negative margin", func(p *Policy) {
			p.Session = SessionPolicy{Mode: Renew, Margin: -time.Minute}
		}, "negative"},
		{"renew with both margin and estimate", func(p *Policy) {
			p.Session = SessionPolicy{Mode: Renew, Margin: time.Minute, Estimate: 8 * time.Minute}
		}, "margin"},
		{"renew estimate with nonzero margin", func(p *Policy) {
			p.Session = SessionPolicy{Mode: Renew, Margin: time.Second, Estimate: 8 * time.Minute}
		}, "margin"},
		{"probe without an interval", func(p *Policy) {
			p.Session = SessionPolicy{Mode: Probe, Estimate: 14 * time.Minute}
		}, "probe"},
		{"probe with a negative estimate", func(p *Policy) {
			p.Session = SessionPolicy{Mode: Probe, Every: 9 * time.Minute, Estimate: -time.Minute}
		}, "negative"},
		{"probe estimate not longer than interval", func(p *Policy) {
			p.Session = SessionPolicy{Mode: Probe, Every: 14 * time.Minute, Estimate: 14 * time.Minute}
		}, "estimate"},
		{"passive with a schedule", func(p *Policy) {
			p.Session = SessionPolicy{Mode: Passive, Every: time.Minute}
		}, "passive"},
		{"negative max age", func(p *Policy) {
			p.Session.MaxAge = -time.Second
		}, "negative"},
		{"renew margin not shorter than max age", func(p *Policy) {
			p.Session = SessionPolicy{Mode: Renew, Margin: time.Hour, MaxAge: time.Hour}
		}, "margin"},
		{"cookie without a name", func(p *Policy) {
			p.Cookies = []CookieRule{{Path: "/"}}
		}, "cookie"},
		{"cookie name with an equals sign", func(p *Policy) {
			p.Cookies = []CookieRule{{Name: "a=b", Path: "/"}}
		}, "cookie"},
		{"cookie name with a space", func(p *Policy) {
			p.Cookies = []CookieRule{{Name: "a b", Path: "/"}}
		}, "cookie"},
		{"host cookie with a path", func(p *Policy) {
			p.Cookies = []CookieRule{{Name: "__Host-SESSION", Path: "/app"}}
		}, "host"},
		{"host cookie with a domain", func(p *Policy) {
			p.Cookies = []CookieRule{{Name: "__Host-SESSION", Path: "/", Domain: "portal.example"}}
		}, "host"},
		{"cookie path not a path", func(p *Policy) {
			p.Cookies = []CookieRule{{Name: "S", Path: "timur"}}
		}, "path"},
		{"cookie path empty", func(p *Policy) {
			p.Cookies = []CookieRule{{Name: "S", Path: ""}}
		}, "path"},
		{"cookie path with a query", func(p *Policy) {
			p.Cookies = []CookieRule{{Name: "S", Path: "/x?y=1"}}
		}, "path"},
		{"cookie path with a semicolon", func(p *Policy) {
			p.Cookies = []CookieRule{{Name: "S", Path: "/a;/b"}}
		}, "path"},
		{"cookie domain with a slash", func(p *Policy) {
			p.Cookies = []CookieRule{{Name: "S", Path: "/", Domain: "portal.example/x"}}
		}, "domain"},
		{"cookie domain outside the portal", func(p *Policy) {
			p.Cookies = []CookieRule{{Name: "S", Path: "/", Domain: "evil.example"}}
		}, "domain"},
		{"cookie domain with a port", func(p *Policy) {
			p.Cookies = []CookieRule{{Name: "S", Path: "/", Domain: "portal.example:443"}}
		}, "domain"},
		{"platform host is a url", func(p *Policy) {
			p.Platforms.Hosts = []string{"https://portal.example"}
		}, "platform"},
		{"platform host is uppercase", func(p *Policy) {
			p.Platforms.Hosts = []string{"Portal.Example"}
		}, "platform"},
		{"platform host has a port", func(p *Policy) {
			p.Platforms.Hosts = []string{"portal.example:443"}
		}, "platform"},
		{"empty platform host", func(p *Policy) {
			p.Platforms.Hosts = []string{""}
		}, "platform"},
		{"duplicate platform host", func(p *Policy) {
			p.Platforms.Hosts = []string{"portal.example", "portal.example"}
		}, "host"},
		{"practice registration too short", func(p *Policy) {
			p.Platforms.PracticeRegCodes = []string{"1234567"}
		}, "practice"},
		{"practice registration not digits", func(p *Policy) {
			p.Platforms.PracticeRegCodes = []string{"1234abcd"}
		}, "practice"},
		{"empty practice registration", func(p *Policy) {
			p.Platforms.PracticeRegCodes = []string{""}
		}, "practice"},
		{"duplicate practice registration", func(p *Policy) {
			p.Platforms.PracticeRegCodes = []string{"00012345", "00012345"}
		}, "practice"},
		{"empty platform code", func(p *Policy) {
			p.Platforms.Codes = []string{""}
		}, "code"},
		{"duplicate platform code", func(p *Policy) {
			p.Platforms.Codes = []string{"P1", "P1"}
		}, "code"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bad := goodPolicy()
			c.mut(&bad)
			err := ValidatePolicy(bad, policyOrigin)
			if err == nil {
				t.Fatalf("ValidatePolicy returned no error, want one mentioning %q", c.fix)
			}
			if code := CodeOf(err); code != CodeBadRequest {
				t.Fatalf("code = %q, want bad_request (err %q)", code, err)
			}
			if !strings.Contains(strings.ToLower(err.Error()), c.fix) {
				t.Fatalf("err = %q, want it to mention %q", err, c.fix)
			}
		})
	}

	// A domain that the portal host stands inside is legal: a cookie scoped
	// to the parent of a subdomain portal.
	sub := goodPolicy()
	sub.Cookies = []CookieRule{{Name: "S", Path: "/", Domain: "example"}}
	if err := ValidatePolicy(sub, "https://a.portal.example"); err != nil {
		t.Fatalf("ValidatePolicy refused a covering domain: %v", err)
	}

	// Valid platform claims pass validation on the same policy.
	claimed := goodPolicy()
	claimed.Platforms = PlatformClaims{
		Hosts:            []string{"portal.example"},
		Codes:            []string{"P1"},
		PracticeRegCodes: []string{"00012345"},
	}
	if err := ValidatePolicy(claimed, policyOrigin); err != nil {
		t.Fatalf("ValidatePolicy refused valid platform claims: %v", err)
	}
}

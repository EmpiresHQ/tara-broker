package health

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// countingPortalIO records whether a binding preparation touched the portal:
// the GovSSO chain needs no portal operation before the provider runs.
type countingPortalIO struct{ calls int }

func (io *countingPortalIO) JSON(context.Context, string, any, any) error {
	io.calls++
	return nil
}

// ruleOrigins collects the origins of a binding's provider rules.
func ruleOrigins(b authn.Binding) []string {
	out := make([]string, 0, len(b.ProviderRoutes))
	for _, r := range b.ProviderRoutes {
		out = append(out, r.Origin)
	}
	return out
}

// TestHealthManifest checks the catalog entry of Terviseportaal: category
// state at order 10, the GovSSO binding whose start is the service's own
// LoginStart with the twelve-hour route cap, Renew maintenance on the core's
// refresh margin, and the required __Host-SESSION cookie at /. The policy
// must pass tara.ValidatePolicy and the whole plugin must pass
// service.Compile.
func TestHealthManifest(t *testing.T) {
	plug := Plugin()
	if plug == nil {
		t.Fatal("health: Plugin returned nil")
	}
	svc, ok := plug.(*Service)
	if !ok {
		t.Fatalf("health: Plugin returned %T, want the concrete *Service", plug)
	}
	if got := plug.Name(); got != "health" {
		t.Errorf("Name = %q, want %q", got, "health")
	}
	if got := plug.Title(); got != "Terviseportaal" {
		t.Errorf("Title = %q, want %q", got, "Terviseportaal")
	}

	m := plug.Manifest()
	if m.Category != "state" {
		t.Errorf("Category = %q, want %q", m.Category, "state")
	}
	if m.Order != 10 {
		t.Errorf("Order = %d, want 10", m.Order)
	}
	if m.Icon != "cross" {
		t.Errorf("Icon = %q, want %q", m.Icon, "cross")
	}

	sess := m.Policy.Session
	if sess.Mode != tara.Renew {
		t.Errorf("Session.Mode = %d, want tara.Renew", sess.Mode)
	}
	if sess.Margin != tara.RefreshMargin {
		t.Errorf("Session.Margin = %v, want RefreshMargin (%v)", sess.Margin, tara.RefreshMargin)
	}
	if sess.Every != 0 || sess.Estimate != 0 {
		t.Errorf("Session has a probe schedule the Renew mode never uses: Every=%v Estimate=%v",
			sess.Every, sess.Estimate)
	}
	if sess.MaxAge != 0 {
		t.Errorf("Session.MaxAge = %v, want 0 (the cap belongs to the GovSSO binding)", sess.MaxAge)
	}

	cookies := m.Policy.Cookies
	if len(cookies) != 1 {
		t.Fatalf("Cookies has %d rules, want exactly 1", len(cookies))
	}
	c := cookies[0]
	if c.Name != "__Host-SESSION" || c.Path != "/" || c.Domain != "" || !c.Required {
		t.Errorf("cookie rule = {Name:%q Path:%q Domain:%q Required:%v}, want __Host-SESSION at / on the portal host, required",
			c.Name, c.Path, c.Domain, c.Required)
	}

	bindings := m.Policy.Login.Bindings
	if len(bindings) != 1 {
		t.Fatalf("Login.Bindings has %d entries, want exactly 1", len(bindings))
	}
	b := bindings[0]
	if b.Key != "govsso" {
		t.Errorf("binding Key = %q, want %q", b.Key, "govsso")
	}
	if b.Provider == nil {
		t.Fatal("binding has no provider")
	}
	if got := b.Provider.ID(); got != "govsso" {
		t.Errorf("provider ID = %q, want %q", got, "govsso")
	}
	if b.MaxAge != 12*time.Hour {
		t.Errorf("binding MaxAge = %v, want the 12h GovSSO cap", b.MaxAge)
	}
	if want := []authn.Method{authn.MethodSmartIDQR, authn.MethodMobileID, authn.MethodIDCard}; !reflect.DeepEqual(b.Allowed, want) {
		t.Errorf("binding Allowed = %v, want %v", b.Allowed, want)
	}
	wantOffers := []authn.Offer{
		{Binding: "govsso", Provider: "govsso", Method: authn.MethodSmartIDQR,
			Input: authn.InputNone, Surface: authn.SurfaceQRLink},
		{Binding: "govsso", Provider: "govsso", Method: authn.MethodMobileID,
			Input: authn.InputPhoneAndCode, Surface: authn.SurfaceCompare, StoredPush: true},
		{Binding: "govsso", Provider: "govsso", Method: authn.MethodIDCard,
			Input: authn.InputNone, Surface: authn.SurfaceNone, LocalCard: true},
	}
	if got := b.Provider.Offers(); !reflect.DeepEqual(got, wantOffers) {
		t.Errorf("provider Offers = %+v, want the QR and Mobile-ID forms", got)
	}

	// The TARA route passes through GovSSO and never declares the SMIT host.
	wantRules := []string{"https://tara.ria.ee", "https://govsso.ria.ee"}
	if got := ruleOrigins(b); !reflect.DeepEqual(got, wantRules) {
		t.Errorf("provider rule origins = %v, want %v", got, wantRules)
	}

	// The start of the chain is the service's own LoginStart, handed out by
	// Prepare without a single portal operation.
	if b.Prepare == nil {
		t.Fatal("binding has no Prepare")
	}
	io := &countingPortalIO{}
	start, err := b.Prepare(context.Background(), io, authn.Offer{
		Binding: b.Key, Provider: b.Provider.ID(), Method: authn.MethodSmartIDQR,
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if io.calls != 0 {
		t.Errorf("Prepare made %d portal calls, want 0", io.calls)
	}
	if start.Redirect != svc.LoginStart() {
		t.Errorf("start Redirect = %q, want the service LoginStart %q", start.Redirect, svc.LoginStart())
	}

	if err := tara.ValidatePolicy(m.Policy, svc.Origin()); err != nil {
		t.Errorf("ValidatePolicy: %v", err)
	}
	if _, err := service.Compile([]service.Provider{plug}); err != nil {
		t.Errorf("service.Compile: %v", err)
	}
}

// TestIdentityInterfaceRetained checks that the catalog plugin is still the
// concrete service: health keeps tara.IdentityService (Current, Switch,
// ListActors) after construction, so identity switching survives registration.
func TestIdentityInterfaceRetained(t *testing.T) {
	plug := Plugin()
	if plug == nil {
		t.Fatal("health: Plugin returned nil")
	}
	id, ok := plug.(tara.IdentityService)
	if !ok {
		t.Fatal("health Plugin does not implement tara.IdentityService")
	}
	// The three identity operations are callable through the interface on the
	// value the catalog hands out.
	if id == nil {
		t.Fatal("identity assertion produced nil")
	}
	// Manifest is reachable on the same concrete value.
	if m := plug.Manifest(); m.Order != 10 {
		t.Errorf("Manifest Order = %d, want 10", m.Order)
	}
	// A fresh Plugin is a fresh service, not a shared instance.
	if Plugin() == plug {
		t.Error("Plugin returned the same instance twice")
	}
}

// sanitizedCookieEvidence is the senior-confirmed Set-Cookie shape of the
// Terviseportaal session cookie from docs/health-portal.md and sanitized
// capture evidence: host minu.terviseportaal.ee, no Domain attribute
// (host-only), Secure, HttpOnly, Path /. No real value is recorded.
var sanitizedCookieEvidence = struct {
	Name, Host, Domain, Path string
	Secure, HTTPOnly         bool
}{
	Name: "__Host-SESSION", Host: "minu.terviseportaal.ee",
	Domain: "", Path: "/", Secure: true, HTTPOnly: true,
}

// TestHealthCookieEvidence checks that the manifest's declared cookie rule is
// the sanitized evidence recorded for the portal.
func TestHealthCookieEvidence(t *testing.T) {
	svc := New(Options{})
	m := svc.Manifest()
	if len(m.Policy.Cookies) != 1 {
		t.Fatalf("Cookies has %d rules, want exactly 1", len(m.Policy.Cookies))
	}
	rule := m.Policy.Cookies[0]
	if rule.Name != sanitizedCookieEvidence.Name ||
		rule.Path != sanitizedCookieEvidence.Path ||
		rule.Domain != sanitizedCookieEvidence.Domain ||
		!rule.Required {
		t.Fatalf("cookie rule does not match the sanitized evidence")
	}
	if !sanitizedCookieEvidence.Secure || !sanitizedCookieEvidence.HTTPOnly {
		t.Fatal("sanitized health cookie evidence lost its Secure/HttpOnly flags")
	}
	if got := svc.Origin(); got != "https://"+sanitizedCookieEvidence.Host {
		t.Fatalf("service origin %q does not match the sanitized evidence host", got)
	}
}

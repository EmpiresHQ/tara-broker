package fines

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
// the SMIT chain needs no portal operation before the provider runs.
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

// TestFinesManifest checks the catalog entry of the warning fines portal:
// category state at order 20, the SMIT binding that declares its extra host
// (autentimine.smit.ee) and carries no GovSSO twelve-hour cap, Probe
// maintenance every nine minutes with the measured fourteen-minute estimate,
// and the SESSION cookie declared on the exact fines host. The policy must
// pass tara.ValidatePolicy and the whole plugin must pass service.Compile.
func TestFinesManifest(t *testing.T) {
	plug := Plugin()
	if plug == nil {
		t.Fatal("fines: Plugin returned nil")
	}
	svc, ok := plug.(*Service)
	if !ok {
		t.Fatalf("fines: Plugin returned %T, want the concrete *Service", plug)
	}
	if got := plug.Name(); got != "fines" {
		t.Errorf("Name = %q, want %q", got, "fines")
	}
	if got := plug.Title(); got != "Hoiatustrahvid" {
		t.Errorf("Title = %q, want %q", got, "Hoiatustrahvid")
	}

	m := plug.Manifest()
	if m.Category != "state" {
		t.Errorf("Category = %q, want %q", m.Category, "state")
	}
	if m.Order != 20 {
		t.Errorf("Order = %d, want 20", m.Order)
	}
	if m.Icon != "car" {
		t.Errorf("Icon = %q, want %q", m.Icon, "car")
	}

	sess := m.Policy.Session
	if sess.Mode != tara.Probe {
		t.Errorf("Session.Mode = %d, want tara.Probe", sess.Mode)
	}
	if sess.Every != 9*time.Minute {
		t.Errorf("Session.Every = %v, want 9m", sess.Every)
	}
	if sess.Estimate != 14*time.Minute {
		t.Errorf("Session.Estimate = %v, want the measured 14m session lifetime", sess.Estimate)
	}
	if sess.Margin != 0 {
		t.Errorf("Session.Margin = %v, want 0 (Probe never refreshes)", sess.Margin)
	}
	if sess.MaxAge != 0 {
		t.Errorf("Session.MaxAge = %v, want 0 (the SMIT route has no cap)", sess.MaxAge)
	}

	cookies := m.Policy.Cookies
	if len(cookies) != 1 {
		t.Fatalf("Cookies has %d rules, want exactly 1", len(cookies))
	}
	c := cookies[0]
	if c.Name != "SESSION" || c.Path != "/" || c.Domain != "hoiatustrahv.politsei.ee" || !c.Required {
		t.Errorf("cookie rule = {Name:%q Path:%q Domain:%q Required:%v}, want SESSION at / on the exact fines host, required",
			c.Name, c.Path, c.Domain, c.Required)
	}

	bindings := m.Policy.Login.Bindings
	if len(bindings) != 1 {
		t.Fatalf("Login.Bindings has %d entries, want exactly 1", len(bindings))
	}
	b := bindings[0]
	if b.Key != "smit" {
		t.Errorf("binding Key = %q, want %q", b.Key, "smit")
	}
	if b.Provider == nil {
		t.Fatal("binding has no provider")
	}
	if got := b.Provider.ID(); got != "govsso" {
		t.Errorf("provider ID = %q, want %q", got, "govsso")
	}
	if b.MaxAge != 0 {
		t.Errorf("binding MaxAge = %v, want 0: the SMIT route never passes through GovSSO", b.MaxAge)
	}
	if want := []authn.Method{authn.MethodSmartIDQR, authn.MethodMobileID}; !reflect.DeepEqual(b.Allowed, want) {
		t.Errorf("binding Allowed = %v, want %v", b.Allowed, want)
	}

	// The SMIT route declares only its own extra host besides TARA, and never
	// the GovSSO host.
	wantRules := []string{"https://tara.ria.ee", "https://autentimine.smit.ee"}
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

// TestFinesCookieFollowsOrigin checks that the cookie domain is derived from
// the concrete service, not hard-coded: a service built on another host
// declares SESSION on that host instead, and the policy still validates.
func TestFinesCookieFollowsOrigin(t *testing.T) {
	svc := New(Options{Origin: "https://fines.example"})
	m := svc.Manifest()
	if len(m.Policy.Cookies) != 1 {
		t.Fatalf("Cookies has %d rules, want exactly 1", len(m.Policy.Cookies))
	}
	if got := m.Policy.Cookies[0].Domain; got != "fines.example" {
		t.Errorf("cookie Domain = %q, want %q", got, "fines.example")
	}
	if err := tara.ValidatePolicy(m.Policy, svc.Origin()); err != nil {
		t.Errorf("ValidatePolicy on the custom origin: %v", err)
	}
}

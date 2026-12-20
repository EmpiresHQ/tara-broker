package eesti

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

// TestEestiManifest checks the catalog entry of eesti.ee: category state at
// order 30, the GovSSO binding whose start is the service's own LoginStart
// with the twelve-hour route cap, Renew maintenance on the core's refresh
// margin, and the two measured session cookies on their exact paths:
// JWTTOKEN at / and SESSION at /timur. The policy must pass
// tara.ValidatePolicy and the whole plugin must pass service.Compile.
func TestEestiManifest(t *testing.T) {
	plug := Plugin()
	if plug == nil {
		t.Fatal("eesti: Plugin returned nil")
	}
	svc, ok := plug.(*Service)
	if !ok {
		t.Fatalf("eesti: Plugin returned %T, want the concrete *Service", plug)
	}
	if got := plug.Name(); got != "eesti" {
		t.Errorf("Name = %q, want %q", got, "eesti")
	}
	if got := plug.Title(); got != "eesti.ee" {
		t.Errorf("Title = %q, want %q", got, "eesti.ee")
	}
	if got := plug.Origin(); got != "https://www.eesti.ee" {
		t.Errorf("Origin = %q, want %q", got, "https://www.eesti.ee")
	}

	m := plug.Manifest()
	if m.Category != "state" {
		t.Errorf("Category = %q, want %q", m.Category, "state")
	}
	if m.Order != 30 {
		t.Errorf("Order = %d, want 30", m.Order)
	}
	if m.Icon != "flag" {
		t.Errorf("Icon = %q, want %q", m.Icon, "flag")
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

	// The two cookie paths, exactly as measured (docs/plan/E12-eesti.md).
	cookies := m.Policy.Cookies
	if len(cookies) != 2 {
		t.Fatalf("Cookies has %d rules, want exactly 2", len(cookies))
	}
	want := []tara.CookieRule{
		{Name: "JWTTOKEN", Path: "/", Domain: "www.eesti.ee", Required: true},
		{Name: "SESSION", Path: "/timur", Required: true},
	}
	if !reflect.DeepEqual(cookies, want) {
		t.Errorf("cookie rules = %v, want %v", cookies, want)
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

// sanitizedCookieEvidence is the senior-confirmed Set-Cookie shape of the two
// eesti.ee session cookies from docs/plan/E12-eesti.md and sanitized capture
// evidence: JWTTOKEN with Domain=www.eesti.ee (live 2026-12-20), SESSION host-only, both Secure, JWTTOKEN at / and SESSION
// at /timur. No real value is recorded.
var sanitizedCookieEvidence = []struct {
	Name, Host, Domain, Path string
	Secure                   bool
}{
	{Name: "JWTTOKEN", Host: "www.eesti.ee", Domain: "www.eesti.ee", Path: "/", Secure: true},
	{Name: "SESSION", Host: "www.eesti.ee", Domain: "", Path: "/timur", Secure: true},
}

// TestEestiCookieEvidence checks that the manifest's declared cookie rules
// match the sanitized portal evidence.
func TestEestiCookieEvidence(t *testing.T) {
	svc := New(Options{})
	m := svc.Manifest()
	if len(m.Policy.Cookies) != len(sanitizedCookieEvidence) {
		t.Fatalf("Cookies has %d rules, want %d", len(m.Policy.Cookies), len(sanitizedCookieEvidence))
	}
	for i, want := range sanitizedCookieEvidence {
		got := m.Policy.Cookies[i]
		if got.Name != want.Name || got.Path != want.Path || got.Domain != want.Domain || !got.Required {
			t.Fatalf("cookie rule %d does not match the sanitized evidence", i)
		}
		if !want.Secure {
			t.Fatal("sanitized eesti cookie evidence lost its Secure flag")
		}
		if svc.Origin() != "https://"+want.Host {
			t.Fatalf("service origin %q does not match the sanitized evidence host", svc.Origin())
		}
	}
}

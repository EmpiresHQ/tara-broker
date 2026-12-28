package ska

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

// TestSkaManifest checks the catalog entry of Sotsiaalkindlustusamet:
// category state at order 40, the GovSSO binding whose start is the service's
// own LoginStart with the twelve-hour route cap, Renew maintenance on the
// core's refresh margin, and the single required host-only SESSION cookie on
// the strict Secure policy.
func TestSkaManifest(t *testing.T) {
	plug := Plugin()
	if plug == nil {
		t.Fatal("ska: Plugin returned nil")
	}
	svc, ok := plug.(*Service)
	if !ok {
		t.Fatalf("ska: Plugin returned %T, want the concrete *Service", plug)
	}
	if got := plug.Name(); got != "ska" {
		t.Errorf("Name = %q, want %q", got, "ska")
	}
	if got := plug.Title(); got != "Sotsiaalkindlustusamet" {
		t.Errorf("Title = %q, want %q", got, "Sotsiaalkindlustusamet")
	}
	if got := plug.Origin(); got != "https://iseteenindus.sotsiaalkindlustusamet.ee" {
		t.Errorf("Origin = %q, want %q", got, "https://iseteenindus.sotsiaalkindlustusamet.ee")
	}

	m := plug.Manifest()
	if m.Category != "state" {
		t.Errorf("Category = %q, want %q", m.Category, "state")
	}
	if m.Order != 40 {
		t.Errorf("Order = %d, want 40", m.Order)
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
	if sess.Every != 0 || sess.Estimate != 0 || sess.MaxAge != 0 {
		t.Errorf("Session has unexpected probe, estimate or cap fields: Every=%v Estimate=%v MaxAge=%v",
			sess.Every, sess.Estimate, sess.MaxAge)
	}

	cookies := m.Policy.Cookies
	if len(cookies) != 1 {
		t.Fatalf("Cookies has %d rules, want exactly 1", len(cookies))
	}
	wantCookie := tara.CookieRule{Name: "SESSION", Path: "/", Required: true}
	if !reflect.DeepEqual(cookies[0], wantCookie) {
		t.Errorf("cookie rule = %+v, want %+v", cookies[0], wantCookie)
	}

	bindings := m.Policy.Login.Bindings
	if len(bindings) != 1 {
		t.Fatalf("Login.Bindings has %d entries, want exactly 1", len(bindings))
	}
	b := bindings[0]
	if b.Key != "govsso" {
		t.Errorf("binding Key = %q, want %q", b.Key, "govsso")
	}
	if b.Provider == nil || b.Provider.ID() != "govsso" {
		t.Fatal("binding does not carry the govsso provider")
	}
	if b.MaxAge != 12*time.Hour {
		t.Errorf("binding MaxAge = %v, want the 12h GovSSO cap", b.MaxAge)
	}
	if want := []authn.Method{authn.MethodSmartIDQR, authn.MethodMobileID, authn.MethodIDCard}; !reflect.DeepEqual(b.Allowed, want) {
		t.Errorf("binding Allowed = %v, want %v", b.Allowed, want)
	}
	wantOrigins := []string{"https://tara.ria.ee", "https://govsso.ria.ee"}
	var gotOrigins []string
	for _, rule := range b.ProviderRoutes {
		gotOrigins = append(gotOrigins, rule.Origin)
	}
	if !reflect.DeepEqual(gotOrigins, wantOrigins) {
		t.Errorf("provider rule origins = %v, want %v", gotOrigins, wantOrigins)
	}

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

// TestSkaCookieEvidence checks the declared cookie against the sanitized
// measured cookie shape: SESSION on the portal host only, path /, Secure under
// the strict policy (no UpgradeSecure). XSRF-TOKEN is not persisted.
func TestSkaCookieEvidence(t *testing.T) {
	svc := New(Options{})
	cookies := svc.Manifest().Policy.Cookies
	if len(cookies) != 1 {
		t.Fatalf("Cookies has %d rules, want exactly the one SESSION rule", len(cookies))
	}
	got := cookies[0]
	if got.Name != "SESSION" || got.Path != "/" || got.Domain != "" ||
		!got.Required || got.UpgradeSecure {
		t.Errorf("cookie rule = %+v, want required host-only strict Secure SESSION on /", got)
	}
	if svc.Origin() != "https://iseteenindus.sotsiaalkindlustusamet.ee" {
		t.Error("service origin is not the measured portal origin")
	}
	for _, rule := range cookies {
		if rule.Name == "XSRF-TOKEN" {
			t.Error("XSRF-TOKEN is declared, want it not persisted")
		}
	}
}

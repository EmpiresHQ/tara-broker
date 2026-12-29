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
// core's refresh margin, the required SESSION cookie and the optional
// XSRF-TOKEN cookie on the strict Secure policy, and the CSRF header pair.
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
	if len(cookies) != 2 {
		t.Fatalf("Cookies has %d rules, want exactly 2", len(cookies))
	}
	wantCookies := []tara.CookieRule{
		{Name: "SESSION", Path: "/", Required: true},
		{Name: "XSRF-TOKEN", Path: "/", Required: false},
	}
	if !reflect.DeepEqual(cookies, wantCookies) {
		t.Errorf("cookie rules = %+v, want %+v", cookies, wantCookies)
	}
	wantCSRF := tara.CSRFPolicy{Cookie: "XSRF-TOKEN", Header: "X-XSRF-TOKEN"}
	if m.Policy.CSRF != wantCSRF {
		t.Errorf("CSRF = %+v, want %+v", m.Policy.CSRF, wantCSRF)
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

// TestSkaCookieEvidence checks the declared cookies against the sanitized
// measured cookie shape: SESSION required and XSRF-TOKEN optional, both on the
// portal host only, path /, Secure under the strict policy (no UpgradeSecure).
func TestSkaCookieEvidence(t *testing.T) {
	svc := New(Options{})
	policy := svc.Manifest().Policy
	cookies := policy.Cookies
	if len(cookies) != 2 {
		t.Fatalf("Cookies has %d rules, want exactly the SESSION and XSRF-TOKEN rules", len(cookies))
	}
	session := cookies[0]
	if session.Name != "SESSION" || session.Path != "/" || session.Domain != "" ||
		!session.Required || session.UpgradeSecure {
		t.Errorf("SESSION rule = %+v, want required host-only strict Secure on /", session)
	}
	csrf := cookies[1]
	if csrf.Name != "XSRF-TOKEN" || csrf.Path != "/" || csrf.Domain != "" ||
		csrf.Required || csrf.UpgradeSecure {
		t.Errorf("XSRF-TOKEN rule = %+v, want optional host-only strict Secure on /", csrf)
	}
	if policy.CSRF.Cookie != "XSRF-TOKEN" || policy.CSRF.Header != "X-XSRF-TOKEN" {
		t.Errorf("CSRF pair = %+v, want XSRF-TOKEN and X-XSRF-TOKEN", policy.CSRF)
	}
	if svc.Origin() != "https://iseteenindus.sotsiaalkindlustusamet.ee" {
		t.Error("service origin is not the measured portal origin")
	}
}

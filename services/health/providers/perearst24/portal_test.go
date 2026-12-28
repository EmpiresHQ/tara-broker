package perearst24

import (
	"context"
	"reflect"
	"testing"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// offerGatePortalIO records whether a binding preparation touched the portal.
type offerGatePortalIO struct {
	calls int
}

func (c *offerGatePortalIO) JSON(context.Context, string, any, any) error {
	c.calls++
	return nil
}

// TestNoUnapprovedOffer checks that the registered portal exposes only the
// verified headless classic Smart-ID stored push and the local ID card, with
// no widget, QR, Mobile-ID or redirect capability, that its catalog manifest declares
// the passive nine-hour session budget and the two exact session cookies, and
// that the configured origin gate refuses a foreign tenant before any portal
// request.
func TestNoUnapprovedOffer(t *testing.T) {
	plug := Plugin()
	if plug == nil {
		t.Fatal("Plugin returned nil")
	}
	svc, ok := plug.(*Service)
	if !ok {
		t.Fatalf("Plugin returned %T, want the concrete *Service", plug)
	}
	if plug.Name() != "perearst24" {
		t.Errorf("Name = %q, want perearst24", plug.Name())
	}
	if plug.Title() != "Perearst24" {
		t.Errorf("Title = %q, want Perearst24", plug.Title())
	}
	if plug.Origin() != "https://www.perearst24.ee" {
		t.Error("Origin is not the one production portal origin")
	}

	m := plug.Manifest()
	if m.Category != "health/providers" {
		t.Errorf("Category = %q, want health/providers", m.Category)
	}
	if m.Icon != "cross" {
		t.Errorf("Icon = %q, want cross", m.Icon)
	}
	if m.Order != 0 {
		t.Errorf("Order = %d, want 0", m.Order)
	}
	if m.Policy.Session != sessionPolicy() {
		t.Error("the manifest session policy differs from the T7a passive nine-hour policy")
	}
	cookies := m.Policy.Cookies
	if len(cookies) != 2 {
		t.Fatalf("Cookies has %d rules, want exactly 2", len(cookies))
	}
	wantCookies := []tara.CookieRule{
		{Name: "CERTIFIC_SESSION_ID", Path: "/api", Required: true, UpgradeSecure: true},
		{Name: "x-auth", Path: "/api", Required: true},
	}
	if !reflect.DeepEqual(cookies, wantCookies) {
		t.Error("cookie rules are not the two measured session cookies on the root path of the portal host")
	}

	bindings := m.Policy.Login.Bindings
	if len(bindings) != 1 {
		t.Fatalf("Login.Bindings has %d entries, want exactly 1", len(bindings))
	}
	b := bindings[0]
	if b.Key != "dokobit-headless" {
		t.Errorf("binding Key = %q, want dokobit-headless", b.Key)
	}
	if b.Provider == nil || b.Provider.ID() != "dokobit" {
		t.Fatal("binding does not carry the dokobit provider")
	}
	if want := []authn.Method{authn.MethodSmartIDCode, authn.MethodIDCard}; !reflect.DeepEqual(b.Allowed, want) {
		t.Error("binding Allowed is not exactly classic Smart-ID and the local ID card")
	}
	if len(b.ProviderRoutes) != 1 || b.ProviderRoutes[0].Origin != "https://id.dokobit.com" {
		t.Error("the binding does not declare exactly the Dokobit issuer origin")
	}
	if b.ProviderRoutes[0].AllowRedirectGET {
		t.Error("the Dokobit route rule permits redirects")
	}

	offers := b.Provider.Offers()
	if len(offers) != 2 {
		t.Fatalf("the provider offers %d method(s), want classic Smart-ID and the local ID card", len(offers))
	}
	var classic, card *authn.Offer
	for i := range offers {
		switch offers[i].Method {
		case authn.MethodSmartIDCode:
			classic = &offers[i]
		case authn.MethodIDCard:
			card = &offers[i]
		}
	}
	if classic == nil {
		t.Fatal("the provider does not offer classic Smart-ID")
	}
	if classic.Binding != "dokobit-headless" || classic.Provider != "dokobit" ||
		classic.Input != authn.InputPersonalCode || classic.Surface != authn.SurfaceCompare ||
		!classic.StoredPush || classic.LocalCard || len(classic.Choices) != 0 {
		t.Error("the classic offer is not the verified headless classic Smart-ID stored push")
	}
	if card == nil {
		t.Fatal("the provider does not offer the local ID card")
	}
	if card.Binding != "dokobit-headless" || card.Provider != "dokobit" ||
		card.Input != authn.InputNone || card.Surface != authn.SurfaceNone ||
		card.StoredPush || !card.LocalCard || len(card.Choices) != 0 {
		t.Error("the card offer is not the input-free local ID card")
	}
	for _, offer := range offers {
		for _, forbidden := range []authn.Method{authn.MethodSmartIDQR, authn.MethodMobileID} {
			if offer.Method == forbidden {
				t.Errorf("an unapproved method %q is offered", forbidden)
			}
		}
		for _, forbidden := range []authn.Surface{authn.SurfaceWidget, authn.SurfaceRedirect, authn.SurfaceQRLink, authn.SurfaceQRPNG} {
			if offer.Surface == forbidden {
				t.Errorf("an unapproved surface %q is offered", forbidden)
			}
		}
	}

	if err := tara.ValidatePolicy(m.Policy, svc.Origin()); err != nil {
		t.Errorf("ValidatePolicy refused the portal policy: code %q", tara.CodeOf(err))
	}
	if _, err := service.Compile([]service.Provider{plug}); err != nil {
		t.Errorf("service.Compile refused the plugin: code %q", tara.CodeOf(err))
	}

	// The manifest omits login bindings for an unapproved origin: a service
	// built for another tenant, or for the matching-only bare alias, exposes
	// zero offers.
	for _, origin := range []string{
		"https://emo24.ee",
		"https://earsts.lv",
		"https://perearst24.ee",
	} {
		t.Run(origin, func(t *testing.T) {
			foreign := newService(origin)
			fb := foreign.Manifest().Policy.Login.Bindings
			if len(fb) != 0 {
				t.Fatalf("the foreign manifest exposes %d login binding(s), want none", len(fb))
			}
			offers := 0
			for _, binding := range fb {
				if binding.Provider != nil {
					offers += len(binding.Provider.Offers())
				}
			}
			if offers != 0 {
				t.Fatalf("the foreign manifest exposes %d offer(s), want none", offers)
			}

			// The raw binding still validates and refuses Prepare before touching
			// the portal.
			raw := foreign.loginBinding()
			if err := authn.ValidateBinding(raw, origin); err != nil {
				t.Fatalf("the binding of the foreign fixture does not validate: %v", err)
			}
			rawOffers := raw.Provider.Offers()
			if len(rawOffers) != 2 {
				t.Fatalf("the raw foreign binding offers %d method(s), want 2", len(rawOffers))
			}
			pio := &offerGatePortalIO{}
			_, prepErr := raw.Prepare(context.Background(), pio, rawOffers[0])
			if prepErr == nil {
				t.Fatal("Prepare accepted a foreign tenant origin")
			}
			if tara.CodeOf(prepErr) != tara.CodeBadRequest {
				t.Errorf("foreign origin refusal code = %q, want %q", tara.CodeOf(prepErr), tara.CodeBadRequest)
			}
			if pio.calls != 0 {
				t.Errorf("a refused foreign origin touched the portal %d time(s), want none", pio.calls)
			}
		})
	}

	// The local fake origin remains usable for the package's offline fakes.
	local := newService("https://portal.test")
	if err := tara.ValidatePolicy(local.Manifest().Policy, local.Origin()); err != nil {
		t.Errorf("ValidatePolicy refused the local fake origin: code %q", tara.CodeOf(err))
	}
}

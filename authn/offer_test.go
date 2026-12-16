package authn

import (
	"testing"
)

// offerOn is one offer of the named binding, so a case states only the method,
// input and surface it is about.
func offerOn(binding, provider string, m Method, in InputKind, s Surface) Offer {
	return Offer{Binding: binding, Provider: provider, Method: m, Input: in, Surface: s}
}

// classicOffer and mobileOffer are the two real offers a browser chooser in
// the tests points at.
func classicOffer() Offer {
	return offerOn("govsso", "govsso", MethodSmartIDCode, InputPersonalCode, SurfaceCompare)
}

func mobileOffer() Offer {
	return offerOn("govsso", "govsso", MethodMobileID, InputPhoneAndCode, SurfaceCompare)
}

// TestOffersByMethod checks the fixed pairing of a method with its input and
// its surface: Smart-ID QR takes no input and shows a link or a picture,
// classic takes the personal code alone, Mobile-ID takes phone and code, and
// both may also present on a widget or a redirect that owns the entry and the
// comparison; the local card is the card method on no surface with the
// LocalCard flag; and a chooser is widget-only and lists only methods another
// offer proves. Within one binding a method is offered once, so a selection
// by binding and method is never ambiguous. Every mixed form is rejected.
func TestOffersByMethod(t *testing.T) {
	accepted := []struct {
		name   string
		offers []Offer
	}{
		{"qr link", []Offer{offerOn("govsso", "govsso", MethodSmartIDQR, InputNone, SurfaceQRLink)}},
		{"qr png", []Offer{offerOn("govsso", "govsso", MethodSmartIDQR, InputNone, SurfaceQRPNG)}},
		{"classic code only", []Offer{classicOffer()}},
		{"classic in a widget", []Offer{
			offerOn("govsso", "govsso", MethodSmartIDCode, InputPersonalCode, SurfaceWidget),
		}},
		{"classic widget owns entry and comparison", []Offer{
			offerOn("govsso", "govsso", MethodSmartIDCode, InputWidget, SurfaceWidget),
		}},
		{"mobile phone plus code", []Offer{mobileOffer()}},
		{"mobile widget owns entry", []Offer{
			offerOn("govsso", "govsso", MethodMobileID, InputWidget, SurfaceWidget),
		}},
		{"mobile behind a redirect", []Offer{
			offerOn("govsso", "govsso", MethodMobileID, InputPhoneAndCode, SurfaceRedirect),
		}},
		{"mobile redirect owns entry", []Offer{
			offerOn("govsso", "govsso", MethodMobileID, InputWidget, SurfaceRedirect),
		}},
		{"stored push classic", []Offer{{
			Binding: "govsso", Provider: "govsso",
			Method: MethodSmartIDCode, Input: InputPersonalCode, Surface: SurfaceCompare,
			StoredPush: true,
		}}},
		{"stored push mobile", []Offer{{
			Binding: "govsso", Provider: "govsso",
			Method: MethodMobileID, Input: InputPhoneAndCode, Surface: SurfaceCompare,
			StoredPush: true,
		}}},
		{"local card", []Offer{{
			Binding: "govsso", Provider: "govsso",
			Method: MethodIDCard, Input: InputNone, Surface: SurfaceNone,
			LocalCard: true,
		}}},
		{"widget card without the helper", []Offer{
			offerOn("govsso", "govsso", MethodIDCard, InputNone, SurfaceWidget),
		}},
		{"browser chooser", []Offer{
			mobileOffer(),
			{
				Binding: "govsso", Provider: "govsso",
				Method: MethodSmartIDCode, Input: InputWidget, Surface: SurfaceWidget,
				Choices: []Method{MethodSmartIDCode, MethodMobileID},
			},
		}},
	}
	for _, c := range accepted {
		if err := validateOffers(c.offers); err != nil {
			t.Errorf("validateOffers(%s) = %v, want nil", c.name, err)
		}
	}

	rejected := []struct {
		name   string
		offers []Offer
	}{
		{"no offers", nil},
		{"qr wants no input", []Offer{offerOn("govsso", "govsso", MethodSmartIDQR, InputPersonalCode, SurfaceQRLink)}},
		{"qr on a comparison surface", []Offer{offerOn("govsso", "govsso", MethodSmartIDQR, InputNone, SurfaceCompare)}},
		{"qr in a widget", []Offer{offerOn("govsso", "govsso", MethodSmartIDQR, InputNone, SurfaceWidget)}},
		{"both qr forms, one method listed twice", []Offer{
			offerOn("govsso", "govsso", MethodSmartIDQR, InputNone, SurfaceQRLink),
			offerOn("govsso", "govsso", MethodSmartIDQR, InputNone, SurfaceQRPNG),
		}},
		{"classic with a phone", []Offer{offerOn("govsso", "govsso", MethodSmartIDCode, InputPhoneAndCode, SurfaceCompare)}},
		{"classic without its code", []Offer{offerOn("govsso", "govsso", MethodSmartIDCode, InputNone, SurfaceCompare)}},
		{"classic as a qr", []Offer{offerOn("govsso", "govsso", MethodSmartIDCode, InputPersonalCode, SurfaceQRLink)}},
		{"classic widget input on compare", []Offer{
			offerOn("govsso", "govsso", MethodSmartIDCode, InputWidget, SurfaceCompare),
		}},
		{"mobile without its phone", []Offer{offerOn("govsso", "govsso", MethodMobileID, InputPersonalCode, SurfaceCompare)}},
		{"mobile as a qr", []Offer{offerOn("govsso", "govsso", MethodMobileID, InputPhoneAndCode, SurfaceQRPNG)}},
		{"card on a qr surface", []Offer{offerOn("govsso", "govsso", MethodIDCard, InputNone, SurfaceQRLink)}},
		{"card on a comparison surface", []Offer{offerOn("govsso", "govsso", MethodIDCard, InputNone, SurfaceCompare)}},
		{"card without the local flag", []Offer{offerOn("govsso", "govsso", MethodIDCard, InputNone, SurfaceNone)}},
		{"card asking for an input", []Offer{offerOn("govsso", "govsso", MethodIDCard, InputPersonalCode, SurfaceNone)}},
		{"card on a redirect", []Offer{offerOn("govsso", "govsso", MethodIDCard, InputNone, SurfaceRedirect)}},
		{"widget card reaching for the helper", []Offer{{
			Binding: "govsso", Provider: "govsso",
			Method: MethodIDCard, Input: InputNone, Surface: SurfaceWidget,
			LocalCard: true,
		}}},
		{"card offered as local and as widget", []Offer{
			{
				Binding: "govsso", Provider: "govsso",
				Method: MethodIDCard, Input: InputNone, Surface: SurfaceNone,
				LocalCard: true,
			},
			offerOn("govsso", "govsso", MethodIDCard, InputNone, SurfaceWidget),
		}},
		{"local card flag on classic", []Offer{{
			Binding: "govsso", Provider: "govsso",
			Method: MethodSmartIDCode, Input: InputPersonalCode, Surface: SurfaceCompare,
			LocalCard: true,
		}}},
		{"stored push on a qr", []Offer{{
			Binding: "govsso", Provider: "govsso",
			Method: MethodSmartIDQR, Input: InputNone, Surface: SurfaceQRPNG,
			StoredPush: true,
		}}},
		{"stored push on a card", []Offer{{
			Binding: "govsso", Provider: "govsso",
			Method: MethodIDCard, Input: InputNone, Surface: SurfaceNone,
			LocalCard: true, StoredPush: true,
		}}},
		{"browser-only entry advertises stored push", []Offer{{
			Binding: "govsso", Provider: "govsso",
			Method: MethodMobileID, Input: InputPhoneAndCode, Surface: SurfaceWidget,
			StoredPush: true,
		}}},
		{"choices outside a chooser", []Offer{{
			Binding: "govsso", Provider: "govsso",
			Method: MethodSmartIDCode, Input: InputPersonalCode, Surface: SurfaceCompare,
			Choices: []Method{MethodMobileID},
		}}},
		{"choices on a redirect", []Offer{{
			Binding: "govsso", Provider: "govsso",
			Method: MethodMobileID, Input: InputPhoneAndCode, Surface: SurfaceRedirect,
			Choices: []Method{MethodMobileID},
		}}},
		{"card asking for an input in a widget", []Offer{{
			Binding: "govsso", Provider: "govsso",
			Method: MethodIDCard, Input: InputWidget, Surface: SurfaceWidget,
		}}},
		{"chooser lists an unproved method", []Offer{
			{
				Binding: "govsso", Provider: "govsso",
				Method: MethodSmartIDCode, Input: InputWidget, Surface: SurfaceWidget,
				Choices: []Method{MethodSmartIDCode, MethodMobileID},
			},
		}},
		{"duplicate choices", []Offer{
			mobileOffer(),
			{
				Binding: "govsso", Provider: "govsso",
				Method: MethodSmartIDCode, Input: InputWidget, Surface: SurfaceWidget,
				Choices: []Method{MethodMobileID, MethodMobileID},
			},
		}},
		{"a choice is no method", []Offer{
			mobileOffer(),
			{
				Binding: "govsso", Provider: "govsso",
				Method: MethodSmartIDCode, Input: InputWidget, Surface: SurfaceWidget,
				Choices: []Method{"sms"},
			},
		}},
		{"duplicate offer", []Offer{
			offerOn("govsso", "govsso", MethodSmartIDQR, InputNone, SurfaceQRLink),
			offerOn("govsso", "govsso", MethodSmartIDQR, InputNone, SurfaceQRLink),
		}},
		{"unknown method", []Offer{offerOn("govsso", "govsso", "sms", InputNone, SurfaceCompare)}},
		{"unknown input", []Offer{offerOn("govsso", "govsso", MethodSmartIDQR, "pin", SurfaceQRLink)}},
		{"unknown surface", []Offer{offerOn("govsso", "govsso", MethodSmartIDQR, InputNone, "terminal")}},
		{"offer without a binding", []Offer{offerOn("", "govsso", MethodSmartIDQR, InputNone, SurfaceQRLink)}},
		{"offer without a provider", []Offer{offerOn("govsso", "", MethodSmartIDQR, InputNone, SurfaceQRLink)}},
	}
	for _, c := range rejected {
		if err := validateOffers(c.offers); err == nil {
			t.Errorf("validateOffers(%s) = nil, want an error", c.name)
		}
	}
}

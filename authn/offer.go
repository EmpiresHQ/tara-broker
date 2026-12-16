package authn

import (
	"context"
	"errors"
)

// An Offer is one way a provider can authenticate a person on one binding:
// the method, what must be asked of them, what they see, and the two
// capabilities a surface may carry. A provider lists its offers; the broker
// only ever runs one that passed ValidateBinding.
type Offer struct {
	Binding  string // stable portal-local key, e.g. "govsso", "smit", "native"
	Provider string // stable implementation ID, e.g. "govsso", "direct", "dokobit"
	Method   Method
	Input    InputKind
	Surface  Surface
	// StoredPush permits one direct, bound push with the inputs the broker
	// has saved for the owner. It is advertised only for classic and
	// Mobile-ID attempts whose inputs the broker itself collects.
	StoredPush bool
	// LocalCard marks the offer that may ask the local card helper for a
	// proof: always the card method on no surface, never a browser one.
	LocalCard bool
	// Choices belongs to a provider-managed chooser only: the methods the
	// chooser really can run - its own method and plain offers of the same
	// binding - each inside the binding's allowed subset.
	Choices []Method
}

// A Selection names the binding and method an attempt should use.
type Selection struct {
	Binding string
	Method  Method
}

// A Provider runs one authentication protocol. ID is a stable implementation
// name; Offers lists what the provider can do for its binding; Run drives one
// attempt through the Runtime and returns a Proof. A provider holds no state
// between calls and reaches no network of its own.
type Provider interface {
	ID() string
	Offers() []Offer
	Run(context.Context, Runtime, Offer, Start) (Proof, error)
}

// validateOffers checks the whole offer list a provider gives for one binding:
// it is not empty, every offer stands on its own, every method is offered at
// most once so a selection by binding and method is never ambiguous, and an
// embedded chooser lists only methods it can actually run.
func validateOffers(offers []Offer) error {
	if len(offers) == 0 {
		return errors.New("authn: provider lists no offers")
	}
	// A selection names a binding and a method, so one binding may be offered
	// one form per method: a second QR surface for the same method would make
	// the selection ambiguous without ever adding a capability.
	methods := make(map[[2]string]bool, len(offers))
	for _, o := range offers {
		if err := validateOffer(o); err != nil {
			return err
		}
		key := [2]string{o.Binding, string(o.Method)}
		if methods[key] {
			return errors.New("authn: a binding lists one method twice")
		}
		methods[key] = true
	}
	for _, o := range offers {
		if len(o.Choices) == 0 {
			continue
		}
		for _, c := range o.Choices {
			if !choiceProved(offers, o, c) {
				return errors.New("authn: chooser lists a method no offer of its binding proves")
			}
		}
	}
	return nil
}

// choiceProved reports whether the chooser can actually run method c: either
// it is the chooser's own method, which the chooser itself offers, or another
// offer of the same binding, a plain one without choices, runs it directly. A
// method listed nowhere but the chooser's own line would advertise a decision
// nothing implements.
func choiceProved(offers []Offer, chooser Offer, c Method) bool {
	if c == chooser.Method {
		return true
	}
	for _, o := range offers {
		if o.Binding == chooser.Binding && len(o.Choices) == 0 && o.Method == c {
			return true
		}
	}
	return false
}

// validateOffer checks one offer: closed variants, the fixed pairing of a
// method with its input and its surface, and the rules for the two capability
// flags. It is the pure form of "separate method, input and presentation".
func validateOffer(o Offer) error {
	if o.Binding == "" || o.Provider == "" {
		return errors.New("authn: offer without a binding or provider")
	}
	if !validMethod(o.Method) {
		return errors.New("authn: offer names an unknown method")
	}
	if !validInput(o.Input) {
		return errors.New("authn: offer names an unknown input")
	}
	if !validSurface(o.Surface) {
		return errors.New("authn: offer names an unknown surface")
	}
	if err := validateForm(o); err != nil {
		return err
	}
	// StoredPush is a push the broker sends itself, from saved inputs: only
	// for classic and Mobile-ID, only in the broker-managed comparison form.
	// A browser-only entry never advertises it.
	if o.StoredPush && (o.Method == MethodSmartIDQR || o.Method == MethodIDCard || o.Surface != SurfaceCompare) {
		return errors.New("authn: StoredPush on a form that is not a broker-managed push")
	}
	// The local card is the card method alone, on no surface: it is proved by
	// the helper on this machine, and a widget has no access to it.
	if o.LocalCard && (o.Method != MethodIDCard || o.Surface != SurfaceNone) {
		return errors.New("authn: LocalCard on an offer that is not the local card")
	}
	if err := validateChooser(o); err != nil {
		return err
	}
	return nil
}

// validateForm enforces the fixed pairing of each method with its input and
// its surfaces: QR shows a link or a picture and asks nothing; classic takes
// the personal code and Mobile-ID takes phone and code, each on the
// comparison surface or on a widget or a redirect, where the page owns the
// entry and the comparison (the widget input says exactly that); the card
// asks nothing and shows nothing or a widget.
func validateForm(o Offer) error {
	switch o.Method {
	case MethodSmartIDQR:
		if o.Input != InputNone {
			return errors.New("authn: Smart-ID QR takes no input")
		}
		if o.Surface != SurfaceQRLink && o.Surface != SurfaceQRPNG {
			return errors.New("authn: Smart-ID QR shows a link or a picture")
		}
	case MethodSmartIDCode:
		switch o.Input {
		case InputPersonalCode:
			if !codeSurface(o.Surface) {
				return errors.New("authn: classic Smart-ID compares or presents a browser form")
			}
		case InputWidget:
			// The page owns the entry and the comparison: only a browser
			// surface can say so.
			if o.Surface != SurfaceWidget && o.Surface != SurfaceRedirect {
				return errors.New("authn: a widget input belongs on a widget or a redirect")
			}
		default:
			return errors.New("authn: classic Smart-ID takes the personal code")
		}
	case MethodMobileID:
		switch o.Input {
		case InputPhoneAndCode:
			if !codeSurface(o.Surface) {
				return errors.New("authn: Mobile-ID compares or presents a browser form")
			}
		case InputWidget:
			if o.Surface != SurfaceWidget && o.Surface != SurfaceRedirect {
				return errors.New("authn: a widget input belongs on a widget or a redirect")
			}
		default:
			return errors.New("authn: Mobile-ID takes phone and code")
		}
	case MethodIDCard:
		if o.Input != InputNone {
			return errors.New("authn: the card method asks for no input")
		}
		switch o.Surface {
		case SurfaceNone:
			// The local card: no surface, no input, and the helper flag is
			// its whole point; without it nothing could ever complete.
			if !o.LocalCard {
				return errors.New("authn: the local card is the card method with LocalCard")
			}
		case SurfaceWidget:
			// A card run inside a provider page: allowed, and the LocalCard
			// rule in validateOffer keeps the helper out of it.
		default:
			return errors.New("authn: the card method shows nothing or a widget")
		}
	}
	return nil
}

// codeSurface reports the surfaces classic Smart-ID and Mobile-ID may present
// on: the broker's comparison page, or a provider page reached as a widget or
// a redirect.
func codeSurface(s Surface) bool {
	return s == SurfaceCompare || s == SurfaceWidget || s == SurfaceRedirect
}

// validateChooser checks what an embedded chooser may and must carry: only a
// widget owns one, and its choices are closed variants without duplicates.
// Whether each listed method can actually run is a whole-list question,
// answered by validateOffers. A single-method widget entry (no choices) is
// allowed too: the page owns its entry and comparison without anyone picking.
func validateChooser(o Offer) error {
	if len(o.Choices) == 0 {
		return nil
	}
	if o.Surface != SurfaceWidget {
		return errors.New("authn: a chooser is widget-only")
	}
	seen := make(map[Method]bool, len(o.Choices))
	for _, c := range o.Choices {
		if !validMethod(c) {
			return errors.New("authn: chooser lists an unknown method")
		}
		if seen[c] {
			return errors.New("authn: duplicate choice")
		}
		seen[c] = true
	}
	return nil
}

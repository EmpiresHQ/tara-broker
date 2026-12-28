// Package direct implements the shared authentication provider for native
// portals whose login exchanges are declared by the portal itself (contracts
// section 6). The provider holds only the configuration of one binding and no
// state between attempts: every Run builds a fresh Exchange and drives the
// declared JSON routes through the attempt's authn.Runtime.
package direct

import (
	"context"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// providerID is the stable provider identifier for every direct binding.
const providerID = "direct"

// Config is what a native portal hands the provider: the portal routes private
// to login, relative to the portal origin, and one optional exchange factory
// per supported method. A nil factory means the portal does not offer that
// method; Bind never adds a capability the configuration did not declare.
type Config struct {
	Origin    string          // the portal origin pinned for its native card proof
	Endpoints []authn.Route   // private to login, relative to Origin
	QR        func() Exchange // Smart-ID QR frames and status
	Classic   func() Exchange // Smart-ID classic, ID code only, when supported
	Mobile    func() Exchange // Mobile-ID push, phone and ID code, when supported
	Card      *CardFlow       // local ID card challenge and submit, when supported
}

// Bind compiles one native portal's binding. The provider is keyed by the
// portal's binding key and exposes only the methods whose exchange factory the
// configuration supplied. Exchange factories are called once per attempt, so
// no exchange state can leak between portals, attempts or goroutines.
func Bind(key string, cfg Config) authn.Binding {
	routes := append([]authn.Route(nil), cfg.Endpoints...)
	declared := make(map[string]bool, len(routes))
	for _, r := range routes {
		declared[r.Key] = true
	}
	p := provider{
		key:     key,
		origin:  cfg.Origin,
		routes:  declared,
		qr:      cfg.QR,
		classic: cfg.Classic,
		mobile:  cfg.Mobile,
	}
	if flow := cloneCardFlow(cfg.Card); flow != nil && flow.usable() {
		if routes := cardRoutesFor(cfg.Endpoints, flow); len(routes) == 2 {
			p.card = flow
			p.cardRoutes = routes
		}
	}
	return authn.Binding{
		Key:      key,
		Provider: p,
		Allowed:  p.allowedMethods(),
		Routes:   routes,
		Prepare:  prepare,
		Finalize: finalize,
	}
}

// provider holds one binding's immutable configuration: the key it answers for,
// the declared login route keys, and the configured exchange factories. It has
// no mutable state and reaches no network of its own.
type provider struct {
	key        string
	origin     string
	routes     map[string]bool
	qr         func() Exchange
	classic    func() Exchange
	mobile     func() Exchange
	card       *CardFlow
	cardRoutes []authn.Route
}

var _ authn.Provider = provider{}

func (p provider) ID() string { return providerID }

// allowedMethods lists the methods this binding allows, in stable order. It is
// exactly the set whose exchange factory is configured: no implicit method.
func (p provider) allowedMethods() []authn.Method {
	var methods []authn.Method
	if p.qr != nil {
		methods = append(methods, authn.MethodSmartIDQR)
	}
	if p.classic != nil {
		methods = append(methods, authn.MethodSmartIDCode)
	}
	if p.mobile != nil {
		methods = append(methods, authn.MethodMobileID)
	}
	if p.card != nil {
		methods = append(methods, authn.MethodIDCard)
	}
	return methods
}

// Offers returns a fresh offer list for each configured method: QR frames as
// a picture, classic Smart-ID as one broker-managed push with the personal
// code, and Mobile-ID as one broker-managed push with both saved values.
func (p provider) Offers() []authn.Offer {
	offers := make([]authn.Offer, 0, 4)
	if p.qr != nil {
		offers = append(offers, authn.Offer{
			Binding:  p.key,
			Provider: providerID,
			Method:   authn.MethodSmartIDQR,
			Input:    authn.InputNone,
			Surface:  authn.SurfaceQRPNG,
		})
	}
	if p.classic != nil {
		offers = append(offers, authn.Offer{
			Binding:    p.key,
			Provider:   providerID,
			Method:     authn.MethodSmartIDCode,
			Input:      authn.InputPersonalCode,
			Surface:    authn.SurfaceCompare,
			StoredPush: true,
		})
	}
	if p.mobile != nil {
		offers = append(offers, authn.Offer{
			Binding:    p.key,
			Provider:   providerID,
			Method:     authn.MethodMobileID,
			Input:      authn.InputPhoneAndCode,
			Surface:    authn.SurfaceCompare,
			StoredPush: true,
		})
	}
	if p.card != nil {
		offers = append(offers, authn.Offer{
			Binding:   p.key,
			Provider:  providerID,
			Method:    authn.MethodIDCard,
			Input:     authn.InputNone,
			Surface:   authn.SurfaceNone,
			LocalCard: true,
		})
	}
	return offers
}

// Run drives one attempt of the selected offer. Foreign offers, methods the
// configuration does not provide and a cancelled attempt are refused before
// any runtime operation. The configured factory is called for this attempt
// alone and produces a fresh Exchange.
func (p provider) Run(ctx context.Context, rt authn.Runtime, offer authn.Offer, start authn.Start) (authn.Proof, error) {
	if offer.Provider != providerID || offer.Binding != p.key {
		return authn.Proof{}, errForeignOffer
	}
	if rt == nil {
		return authn.Proof{}, errNoRuntime
	}
	if ctx == nil {
		return authn.Proof{}, errNoContext
	}
	if err := ctx.Err(); err != nil {
		return authn.Proof{}, err
	}
	var factory func() Exchange
	switch offer.Method {
	case authn.MethodSmartIDQR:
		factory = p.qr
	case authn.MethodSmartIDCode:
		factory = p.classic
	case authn.MethodMobileID:
		factory = p.mobile
	default:
		factory = nil
	}
	if offer.Method == authn.MethodIDCard {
		if p.card == nil || !offer.LocalCard || offer.Input != authn.InputNone ||
			offer.Surface != authn.SurfaceNone {
			return authn.Proof{}, errBadMethod
		}
		return p.runCard(ctx, rt)
	}
	if factory == nil {
		return authn.Proof{}, errBadMethod
	}
	return p.runExchange(ctx, rt, offer.Method, factory())
}

// prepare checks the attempt boundary for a direct binding: there is no
// pre-authentication redirect chain to start, so Prepare touches nothing and
// hands back an empty Start.
func prepare(ctx context.Context, pio authn.PortalIO, offer authn.Offer) (authn.Start, error) {
	if ctx == nil {
		return authn.Start{}, errNoContext
	}
	if err := ctx.Err(); err != nil {
		return authn.Start{}, err
	}
	if pio == nil {
		return authn.Start{}, errNoPortalIO
	}
	return authn.Start{}, nil
}

// finalize checks the proof boundary for a direct binding. A direct exchange
// proves a session by its explicit status success and returns SessionInJar;
// no other proof kind belongs to this provider, and a malformed proof never
// carries any payload into the error.
func finalize(ctx context.Context, pio authn.PortalIO, proof authn.Proof) error {
	if ctx == nil {
		return errNoContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if pio == nil {
		return errNoPortalIO
	}
	if proof.Kind != authn.SessionInJar {
		return errBadProof
	}
	if err := authn.ValidateProof(proof); err != nil {
		return errBadProof
	}
	return nil
}

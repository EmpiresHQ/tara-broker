package tara

import (
	"context"
	"errors"
	"testing"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// providerRouteCardProvider binds its local card proof to the portal origin
// while its card operations live on a declared provider origin.
type providerRouteCardProvider struct {
	key, portalOrigin, routeOrigin string
	routes                         []authn.Route
	emptyRouteOrigin               bool
}

func (p providerRouteCardProvider) ID() string { return "provider-route-card" }

func (p providerRouteCardProvider) Offers() []authn.Offer {
	return []authn.Offer{{
		Binding: p.key, Provider: "provider-route-card",
		Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink,
	}, {
		Binding: p.key, Provider: "provider-route-card",
		Method: authn.MethodIDCard, Input: authn.InputNone,
		Surface: authn.SurfaceNone, LocalCard: true,
	}}
}

func (p providerRouteCardProvider) Run(context.Context, authn.Runtime, authn.Offer, authn.Start) (authn.Proof, error) {
	return authn.Proof{}, errors.New("provider route card test stop")
}

func (p providerRouteCardProvider) LocalCardOffer() (authn.Offer, bool) {
	return authn.Offer{
		Binding: p.key, Provider: "provider-route-card",
		Method: authn.MethodIDCard, Input: authn.InputNone,
		Surface: authn.SurfaceNone, LocalCard: true,
	}, true
}

func (p providerRouteCardProvider) LocalCardOrigin() string { return p.portalOrigin }
func (p providerRouteCardProvider) LocalCardRouteOrigin() string {
	if p.emptyRouteOrigin {
		return ""
	}
	return p.routeOrigin
}
func (p providerRouteCardProvider) LocalCardRoutes() []authn.Route {
	return append([]authn.Route(nil), p.routes...)
}

// TestCardAdapterProviderRoutesWithPortalProofOrigin checks that a card
// adapter may bind its proof to the portal origin while its declared routes
// stay on a provider origin, without merging duplicate rules.
func TestCardAdapterProviderRoutesWithPortalProofOrigin(t *testing.T) {
	p := fakeportal.New(t)
	def := newTestService(p)
	key, cert := syntheticCardIdentity(t)
	signer := &testCardSigner{key: key, cert: cert}
	routeOrigin := "https://issuer.test"
	routes := []authn.Route{
		{Key: "card-challenge", Method: "POST", Path: "/issuer/card/challenge"},
		{Key: "card-submit", Method: "POST", Path: "/issuer/card/submit"},
	}
	prov := providerRouteCardProvider{
		key: "native-test", portalOrigin: def.Origin(), routeOrigin: routeOrigin, routes: routes,
	}
	binding := authn.Binding{
		Key:      "native-test",
		Provider: prov,
		Allowed:  []authn.Method{authn.MethodSmartIDQR, authn.MethodIDCard},
		ProviderRoutes: []authn.OriginRule{{
			Origin: routeOrigin,
			Routes: append([]authn.Route(nil), routes...),
		}},
		Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
			return authn.Start{}, nil
		},
		Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
	}
	st := testStore(t)
	opts := testCoreOptions(st, p, def)
	opts.Policies = map[string]Policy{def.Name(): testLoginPolicy(binding)}
	opts.Card = signer
	opts.CardServices = []string{runService}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	enableCardService(t, c)
	id, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard})
	if err != nil || id == "" {
		t.Fatalf("provider-route card login did not start: err=%v id=%q", err, id)
	}
	c.CancelLogin(runService)
}

// TestCardAdapterEmptyRouteOriginHidesCard checks that an adapter without a
// route origin never advertises a visible card offer that BeginLogin cannot
// resolve.
func TestCardAdapterEmptyRouteOriginHidesCard(t *testing.T) {
	p := fakeportal.New(t)
	def := newTestService(p)
	key, cert := syntheticCardIdentity(t)
	signer := &testCardSigner{key: key, cert: cert}
	routeOrigin := "https://issuer.test"
	routes := []authn.Route{
		{Key: "card-challenge", Method: "POST", Path: "/issuer/card/challenge"},
		{Key: "card-submit", Method: "POST", Path: "/issuer/card/submit"},
	}
	prov := providerRouteCardProvider{
		key: "native-test", portalOrigin: def.Origin(), routeOrigin: routeOrigin,
		routes: routes, emptyRouteOrigin: true,
	}
	binding := authn.Binding{
		Key:      "native-test",
		Provider: prov,
		Allowed:  []authn.Method{authn.MethodSmartIDQR, authn.MethodIDCard},
		ProviderRoutes: []authn.OriginRule{{
			Origin: routeOrigin,
			Routes: append([]authn.Route(nil), routes...),
		}},
		Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
			return authn.Start{}, nil
		},
		Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
	}
	st := testStore(t)
	opts := testCoreOptions(st, p, def)
	opts.Policies = map[string]Policy{def.Name(): testLoginPolicy(binding)}
	opts.Card = signer
	opts.CardServices = []string{runService}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	enableCardService(t, c)
	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	if status.CardAvailable {
		t.Fatal("a card adapter without a route origin was reported as card-capable")
	}
	for _, o := range status.Offers {
		if o.LocalCard || o.Method == authn.MethodIDCard {
			t.Fatal("a card adapter without a route origin advertised the card")
		}
	}
	if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard}); err == nil {
		t.Fatal("a card adapter without a route origin started a card login")
	}
}

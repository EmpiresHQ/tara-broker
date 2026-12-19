// Package govsso implements the GovSSO identity provider: the binding that
// walks a portal's login chain to TARA and runs TARA's Smart-ID QR and
// Mobile-ID exchanges behind the authn.Provider contract. Both exchanges
// finish through the accept boundary and land on the exact starting portal
// (E18-T4 and E19-T4), so every successful attempt returns a landed proof
// that the core still proves on the portal itself (docs/plan/contracts.md
// section 6).
package govsso

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// Config is what a portal hands the provider: the URL whose redirect chain
// lands on TARA's login page (the service's concrete LoginStart), the extra
// hosts the chain may pass through besides TARA, and whether the chain runs
// through GovSSO (the TARA route of the portals) or reaches TARA directly
// (the SMIT route).
type Config struct {
	Start      func() string
	ExtraHosts []string
	ViaGovSSO  bool
}

// Bind compiles one portal's GovSSO binding: the provider for the portal's
// own binding key, the methods TARA's login page really offers here (Smart-ID
// QR and Mobile-ID), the provider origins an attempt may request besides the
// portal itself, and the preparation that hands the provider its start URL.
// The GovSSO route adds the twelve-hour lifetime cap measured on it; the SMIT
// route declares only its extra hosts and carries no cap. Finalize is the
// proof boundary: the accept chain runs inside the provider's Run, and
// Finalize still checks only that the proof is well-shaped — the broker
// proves the session on the portal itself.
func Bind(c Config) authn.Binding {
	key := bindingSMIT
	if c.ViaGovSSO {
		key = bindingGovSSO
	}

	routes := append(qrRoutes(), midRoutes()...)
	routes = append(routes, acceptRoutes()...)
	rules := []authn.OriginRule{{
		Origin:           taraOrigin,
		Routes:           routes,
		AllowRedirectGET: true,
	}}
	if c.ViaGovSSO {
		rules = append(rules, authn.OriginRule{
			Origin:           govSSOOrigin,
			AllowRedirectGET: true,
		})
	}
	for _, h := range c.ExtraHosts {
		if h == "" {
			continue
		}
		rules = append(rules, authn.OriginRule{
			Origin:           "https://" + h,
			AllowRedirectGET: true,
		})
	}

	// The twelve-hour cap belongs to sessions authenticated through GovSSO;
	// the SMIT route never passes through it and adds no bound of its own.
	var maxAge time.Duration
	if c.ViaGovSSO {
		maxAge = govSSOCap
	}

	return authn.Binding{
		Key:            key,
		Provider:       provider{key: key},
		Allowed:        []authn.Method{authn.MethodSmartIDQR, authn.MethodMobileID, authn.MethodIDCard},
		ProviderRoutes: rules,
		Prepare:        prepareStart(c.Start),
		Finalize:       finalizeProof,
		MaxAge:         maxAge,
	}
}

// provider runs one GovSSO authentication protocol for one binding key. It
// holds that key and nothing else: no state survives a Run.
type provider struct{ key string }

func (p provider) ID() string { return providerID }

// Offers lists what this provider can do for its binding: Smart-ID QR,
// Mobile-ID and the local ID card. TARA production answers the
// notification-based Smart-ID route with 404 (docs/tara-login.md), so
// classic is never advertised. Mobile-ID takes the phone number and the
// personal code and shows the comparison (E18-T4). The offer is pure data,
// fresh slices, identical between calls.
func (p provider) Offers() []authn.Offer {
	return []authn.Offer{{
		Binding:  p.key,
		Provider: providerID,
		Method:   authn.MethodSmartIDQR,
		Input:    authn.InputNone,
		Surface:  authn.SurfaceQRLink,
	}, {
		Binding:    p.key,
		Provider:   providerID,
		Method:     authn.MethodMobileID,
		Input:      authn.InputPhoneAndCode,
		Surface:    authn.SurfaceCompare,
		StoredPush: true,
	}, {
		Binding:   p.key,
		Provider:  providerID,
		Method:    authn.MethodIDCard,
		Input:     authn.InputNone,
		Surface:   authn.SurfaceNone,
		LocalCard: true,
	}}
}

// Run drives one attempt of the selected offer. An offer of another binding
// or provider, and a method TARA does not run here, are refused before the
// first operation of the runtime.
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
	switch offer.Method {
	case authn.MethodSmartIDQR:
		return runQR(ctx, rt, start)
	case authn.MethodMobileID:
		return runMobile(ctx, rt, start)
	case authn.MethodIDCard:
		if !offer.LocalCard || offer.Input != authn.InputNone || offer.Surface != authn.SurfaceNone {
			return authn.Proof{}, errBadMethod
		}
		return runCard(ctx, rt, start)
	default:
		// smartid-code is disabled on TARA (docs/tara-login.md); the card
		// is handled above only in its local-card shape.
		return authn.Proof{}, errBadMethod
	}
}

// prepareStart builds the binding's Prepare: the GovSSO chain needs no
// portal operation before the provider runs — the start URL is the service's
// own — so Prepare checks its arguments, hands out the configured start and
// touches nothing else.
func prepareStart(start func() string) func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
	return func(ctx context.Context, pio authn.PortalIO, offer authn.Offer) (authn.Start, error) {
		if ctx == nil {
			return authn.Start{}, errNoContext
		}
		if err := ctx.Err(); err != nil {
			return authn.Start{}, err
		}
		if pio == nil {
			return authn.Start{}, errors.New("govsso: prepare without portal IO")
		}
		if start == nil {
			return authn.Start{}, errNoStart
		}
		upgraded, ok := httpsStart(start())
		if !ok {
			return authn.Start{}, errBadStart
		}
		return authn.Start{Redirect: upgraded}, nil
	}
}

// httpsStart checks the start URL and lifts a plain http one to https,
// dropping an explicit port 80: production requires HTTPS, and the current
// login chain upgrades an http landing hop the same way (tara/login.go).
func httpsStart(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return "", false
	}
	switch u.Scheme {
	case "https":
		return raw, true
	case "http":
		u.Scheme = "https"
		if u.Port() == "80" {
			host := u.Hostname()
			if strings.Contains(host, ":") {
				host = "[" + host + "]"
			}
			u.Host = host
		}
		return u.String(), true
	default:
		return "", false
	}
}

// finalizeProof is the proof boundary: the accept chain ran inside Run, so
// Finalize performs no portal operation and checks only that the provider
// returned a well-shaped proof. The broker proves the session on the portal
// before it saves anything (contracts section 6).
func finalizeProof(ctx context.Context, pio authn.PortalIO, proof authn.Proof) error {
	if ctx == nil {
		return errNoContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if pio == nil {
		return errors.New("govsso: finalize without portal IO")
	}
	return authn.ValidateProof(proof)
}

package perearst24

import (
	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The catalog entry of the perearst24 family-doctor portal (E22-T7c): one
// disabled-by-default provider under health/providers. Its order is zero so it
// sorts by name among unordered providers until a display order is specified.
const (
	manifestCategory = "health/providers"
	manifestIcon     = "cross"
	manifestOrder    = 0

	// The verified production platform hosts of E22-T1 and the owner's
	// family-practice addition: the production origin host and the bare alias
	// for matching only. They never add an HTTP origin; every portal request
	// still goes to https://www.perearst24.ee.
	platformHostWWW   = "www.perearst24.ee"
	platformHostAlias = "perearst24.ee"

	// The two session cookies the portal leaves after the Dokobit finish is
	// verified by config. Only these names may join the published session.
	certCookie  = "CERTIFIC_SESSION_ID"
	xauthCookie = "x-auth"
	// Both cookies come without Path from /api/... answers: RFC 6265 default-path
	// "/api" (measured 2026-12-20 for CERTIFIC_SESSION_ID).
	cookiePath = "/api"
)

// Plugin builds the perearst24 portal as a catalog plugin. The concrete
// service declared with newService("") is itself the service.Plugin, so its
// SelfVerifier survives registration.
func Plugin() service.Plugin { return newService("") }

// Manifest is the catalog entry of the perearst24 portal: one verified
// headless Dokobit binding (key dokobit-headless) with classic Smart-ID and
// the local ID card, the T7a passive nine-hour session budget with no extend
// route, the two declared session cookies on the root path of the portal host,
// and the two exact platform hosts for care matching with no unmeasured codes
// or practice registrations.
func (s *Service) Manifest() service.Manifest {
	// Only an approved portal origin gets a login binding. Another brand or
	// the matching-only bare alias exposes no offer at all.
	var bindings []authn.Binding
	if validPortalOrigin(s.origin) {
		bindings = []authn.Binding{s.loginBinding()}
	}
	return service.Manifest{
		Category: manifestCategory,
		Icon:     manifestIcon,
		Order:    manifestOrder,
		Policy: tara.Policy{
			Platforms: tara.PlatformClaims{
				Hosts: []string{platformHostWWW, platformHostAlias},
			},
			Login:   tara.LoginPlan{Bindings: bindings},
			Session: sessionPolicy(),
			Cookies: []tara.CookieRule{
				{Name: certCookie, Path: cookiePath, Required: true, UpgradeSecure: true},
				{Name: xauthCookie, Path: cookiePath, Required: true},
			},
		},
	}
}

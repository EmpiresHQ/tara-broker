package fines

import (
	"net/url"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/providers/govsso"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The catalog entry of the warning fines portal (E18-T6): shown under state
// at order 20, after health (10).
const (
	manifestCategory = "state"
	manifestIcon     = "car"
	manifestOrder    = 20

	// probeEvery is how often the core checks the session with Liveness. A
	// live check returns no expiry, so the core estimates sessionLifetime
	// (14 min, the page's own timer) from its injected clock. Probe never
	// refreshes, and the SMIT route adds no lifetime cap of its own.
	probeEvery = 9 * time.Minute

	// sessionCookie is the portal's one session cookie, measured on the
	// portal host. E20-T4 enforces this exact declared host, name and site
	// root path and Secure attribute recorded in the sanitized evidence
	// fixture in portal_test.go at receipt, promotion, rotation and reload; no
	// parent domain or guessed path is accepted.
	sessionCookie = "SESSION"
	sessionPath   = "/"
)

// Plugin builds the warning fines portal as a catalog plugin. The concrete
// service declared with New(Options{}) is itself the service.Plugin — no
// wrapper — so the existing service methods and E11 behavior are untouched.
func Plugin() service.Plugin { return New(Options{}) }

// Manifest is the catalog entry of the warning fines portal: the SMIT route
// (TARA reached directly, through the portal's one declared extra host, with
// no GovSSO cap), Probe maintenance on the measured intervals, and the
// SESSION cookie scoped to the exact host this service stands on.
func (s *Service) Manifest() service.Manifest {
	return service.Manifest{
		Category: manifestCategory,
		Icon:     manifestIcon,
		Order:    manifestOrder,
		Policy: tara.Policy{
			Login: tara.LoginPlan{Bindings: []authn.Binding{
				govsso.Bind(govsso.Config{
					Start:      s.LoginStart,
					ExtraHosts: s.LoginHosts(),
					ViaGovSSO:  false,
				}),
			}},
			Session: tara.SessionPolicy{
				Mode:     tara.Probe,
				Every:    probeEvery,
				Estimate: sessionLifetime,
			},
			Cookies: []tara.CookieRule{{
				Name:     sessionCookie,
				Path:     sessionPath,
				Domain:   s.host(),
				Required: true,
				// Live SESSION has no Secure attribute (measured 2026-12-20).
				UpgradeSecure: true,
			}},
		},
	}
}

// host returns the lower-case host of the service origin: the cookie is
// declared on the exact fines host, whatever origin this service was built
// on. The origin is fixed at New and parses; an unparsable one declares no
// domain, which the policy validation then reads as the portal host only.
func (s *Service) host() string {
	u, err := url.Parse(s.origin)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

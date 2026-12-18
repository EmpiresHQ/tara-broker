package health

import (
	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/providers/govsso"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The catalog entry of Terviseportaal (E18-T6): shown under state at order
// 10, before fines (20) and eesti (30, E18-T7).
const (
	manifestCategory = "state"
	manifestIcon     = "cross"
	manifestOrder    = 10

	// sessionCookie is the TARA session cookie of this portal: a __Host-
	// prefixed cookie scoped to the whole origin (docs/health-portal.md:
	// HttpOnly, Secure, Path /, no Domain). E20-T4 enforces the prefix, the
	// Secure and exact host-only rules at receipt, promotion, rotation and
	// reload. The sanitized evidence fixture in portal_test.go records the
	// confirmed host, host-only domain, Secure/HttpOnly flags and path. The
	// twelve-hour cap belongs to the GovSSO binding itself (providers/govsso).
	sessionCookie     = "__Host-SESSION"
	sessionCookiePath = "/"
)

// Plugin builds the health portal as a catalog plugin. The concrete service
// declared with New(Options{}) is itself the service.Plugin — no wrapper — so
// every optional interface it implements (tara.IdentityService above all)
// survives registration.
func Plugin() service.Plugin { return New(Options{}) }

// Manifest is the catalog entry of Terviseportaal: the TARA route through
// GovSSO with the core's refresh margin, and the required __Host-SESSION
// cookie at /. The binding takes the start from this service's own
// LoginStart, so a service built on another origin declares its own chain.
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
					ViaGovSSO:  true,
				}),
			}},
			Session: tara.SessionPolicy{
				Mode:   tara.Renew,
				Margin: tara.RefreshMargin,
			},
			Cookies: []tara.CookieRule{{
				Name:     sessionCookie,
				Path:     sessionCookiePath,
				Required: true,
			}},
		},
	}
}

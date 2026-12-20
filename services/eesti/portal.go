package eesti

import (
	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/providers/govsso"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
	"net/url"
	"strings"
)

// The catalog entry of eesti.ee (E18-T7): shown under state at order 30,
// after health (10) and fines (20).
const (
	manifestCategory = "state"
	manifestIcon     = "flag"
	manifestOrder    = 30

	// The two cookies the portal leaves behind after the GovSSO chain,
	// measured 2026-12-15 (docs/plan/E12-eesti.md): JWTTOKEN scoped to the
	// whole origin and SESSION scoped to /timur. E20-T4 enforces both exact
	// paths, the trusted origin and the Secure attributes recorded in the
	// sanitized evidence fixture in portal_test.go at receipt, promotion,
	// rotation and reload. The twelve-hour cap belongs to the GovSSO binding
	// itself (providers/govsso), not to this policy.
	jwtCookie     = "JWTTOKEN"
	jwtCookiePath = "/"
	sessionCookie = "SESSION"
	sessionPath   = "/timur"
)

// Plugin builds the eesti.ee portal as a catalog plugin. The concrete service
// declared with New(Options{}) is itself the service.Plugin — no wrapper — so
// every method it has today (Refresh included) survives registration.
func Plugin() service.Plugin { return New(Options{}) }

// Manifest is the catalog entry of eesti.ee: the TARA route through GovSSO
// with the core's refresh margin, Renew maintenance, and the two measured
// session cookies on their exact paths. The binding takes the start from this
// service's own LoginStart, so a service built on another origin declares its
// own chain.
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
			Cookies: []tara.CookieRule{
				{
					Name: jwtCookie,
					Path: jwtCookiePath,
					// Live JWTTOKEN carries Domain=www.eesti.ee, not host-only
					// (measured 2026-12-20).
					Domain:   s.host(),
					Required: true,
				},
				{
					Name:     sessionCookie,
					Path:     sessionPath,
					Required: true,
				},
			},
		},
	}
}

// host returns the lower-case host of the service origin.
func (s *Service) host() string {
	u, err := url.Parse(s.origin)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

package ska

import (
	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/providers/govsso"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The catalog entry of Sotsiaalkindlustusamet: shown under state at order 40,
// after health (10), fines (20) and eesti (30).
const (
	manifestCategory = "state"
	manifestIcon     = "flag"
	manifestOrder    = 40
)

// Plugin builds the Sotsiaalkindlustusamet portal as a catalog plugin.
func Plugin() service.Plugin { return New(Options{}) }

// Manifest is the catalog entry: the GovSSO binding whose start is the
// service's own LoginStart, Renew maintenance on the core's refresh margin,
// the required SESSION cookie and the optional XSRF-TOKEN cookie, both at the
// root path under the strict Secure rule, and the CSRF header pair.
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
				{Name: sessionCookie, Path: "/", Required: true},
				{Name: csrfCookie, Path: "/", Required: false},
			},
			CSRF: tara.CSRFPolicy{Cookie: csrfCookie, Header: csrfHeader},
		},
	}
}

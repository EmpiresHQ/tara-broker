package rahvastikuregister

import (
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/providers/govsso"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The catalog entry of the population register: shown under state at order 50,
// after health (10), fines (20), eesti (30) and ska (40).
const (
	manifestCategory = "state"
	manifestIcon     = "flag"
	manifestOrder    = 50

	// The one cookie the portal sets after the GovSSO chain: __Host-sessionHandle
	// on the root path of the portal host only, required.
	sessionCookie = "__Host-sessionHandle"
	sessionPath   = "/"

	// renewEvery is how often the portal session is renewed and how long it is
	// believed to last from login or the last successful renewal.
	renewEvery = 8 * time.Minute
)

// Plugin builds the population register portal as a catalog plugin.
func Plugin() service.Plugin { return New(Options{}) }

// Manifest is the catalog entry: the GovSSO binding whose start is the
// service's own LoginStart, Renew maintenance on the measured eight minute
// lifetime, the measured session cookie, and the landing secret and constant
// language header the core keeps and sends for this origin.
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
				Mode:     tara.Renew,
				Estimate: renewEvery,
			},
			Cookies: []tara.CookieRule{{
				Name:     sessionCookie,
				Path:     sessionPath,
				Required: true,
			}},
			Landing: tara.LandingRule{
				Path:   tara.LandingPathAuth,
				Query:  tara.LandingQueryTabID,
				Header: tara.LandingHeaderTabID,
			},
			ConstantHeaders: []tara.ConstantHeader{{
				Name:  tara.CurrentLanguageName,
				Value: tara.CurrentLanguageET,
			}},
		},
	}
}

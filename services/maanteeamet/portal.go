package maanteeamet

import (
	"net/url"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/providers/govsso"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The catalog entry of Maanteeamet / Transpordiamet: shown under state at
// order 60, after health (10), fines (20), eesti (30), ska (40) and
// rahvastikuregister (50).
const (
	manifestCategory = "state"
	manifestIcon     = "car"
	manifestOrder    = 60
)

// The measured cookies of the portal: three host cookies on the root path and
// Cloudflare's __cf_bm scoped to the portal's domain rather than host-only.
// The host cookies are required for a usable session. __cf_bm is not: it is
// Cloudflare's short-lived bot check, it runs out long before the session does,
// and Cloudflare issues a new one with the next answer.
const (
	sessionCookie    = "JSESSIONID"
	clientCookie     = "mntClientId"
	routeCookie      = "ROUTEID"
	cloudflareCookie = "__cf_bm"
	cookiePath       = "/"
)

// The session lifetime measured live on 2026-12-28/29: checks every four
// minutes stopped being good after just under four hours. Activity did not
// extend the limit and shorter gaps made no difference, so the plugin probes
// every four minutes and caps the session at four hours from authentication.
// The portal reports no expiry, so the policy also needs a fallback Estimate
// longer than Every; the measured four hours is that fallback, not a claimed
// idle lifetime.
const (
	sessionEvery    = 4 * time.Minute
	sessionMaxAge   = 4 * time.Hour
	sessionEstimate = sessionMaxAge
)

// Plugin builds the Maanteeamet portal as a catalog plugin.
func Plugin() service.Plugin { return New(Options{}) }

// Manifest is the catalog entry: the GovSSO binding whose start is the
// service's own LoginStart, Probe maintenance on the measured four-minute
// interval and four-hour limit, and the four measured cookie rules.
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
				Mode:     tara.Probe,
				Every:    sessionEvery,
				Estimate: sessionEstimate,
				MaxAge:   sessionMaxAge,
			},
			Cookies: s.cookies(),
		},
	}
}

// cookies returns the exact measured cookie rules: JSESSIONID, mntClientId
// and ROUTEID are host-only on /, and __cf_bm belongs to the portal's domain
// on / and may be missing.
func (s *Service) cookies() []tara.CookieRule {
	return []tara.CookieRule{
		{Name: sessionCookie, Path: cookiePath, Required: true},
		{Name: clientCookie, Path: cookiePath, Required: true},
		{Name: routeCookie, Path: cookiePath, Required: true},
		{Name: cloudflareCookie, Path: cookiePath, Domain: s.host()},
	}
}

// host returns the lower-case host of the service origin. The production
// origin gives the measured domain eteenindus.mnt.ee for __cf_bm.
func (s *Service) host() string {
	u, err := url.Parse(s.origin)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

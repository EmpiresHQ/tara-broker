package eperearstikeskus

import (
	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The catalog entry of the e-Perearstikeskus family-doctor portal (E21-T3c):
// one disabled-by-default provider under health/providers. Its order is zero
// so it sorts by name among unordered providers until a display order is
// specified.
const (
	manifestCategory = "health/providers"
	manifestIcon     = "cross"
	manifestOrder    = 0

	// platformHost is the one verified production platform host. It never adds
	// an HTTP origin; every portal request still goes to
	// https://eperearstikeskus.ee.
	platformHost = "eperearstikeskus.ee"
)

// Plugin builds the e-Perearstikeskus portal as a catalog plugin. The concrete
// service declared with newService("") is itself the service.Plugin, so its
// SelfVerifier survives registration.
func Plugin() service.Plugin { return newService("") }

// Manifest is the catalog entry of the e-Perearstikeskus portal: one verified
// direct Smart-ID QR binding (key native), the passive four-minute session
// estimate, the single required host-only JSESSIONID cookie on /egp_core under
// the strict Secure rule, and the one exact platform host with no unmeasured
// codes or practice registrations. The optional AWSALB and AWSALBCORS cookies
// stay out of persistence until their path and expiry are measured.
func (s *Service) Manifest() service.Manifest {
	// Only an approved portal origin gets a login binding. A foreign origin
	// exposes no offer at all.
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
				Hosts: []string{platformHost},
			},
			Login:   tara.LoginPlan{Bindings: bindings},
			Session: sessionPolicy(),
			Cookies: sessionCookies(),
		},
	}
}

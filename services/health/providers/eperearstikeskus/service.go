package eperearstikeskus

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// defaultOrigin is the one production portal origin.
	defaultOrigin = "https://eperearstikeskus.ee"

	portalName  = "eperearstikeskus"
	portalTitle = "e-Perearstikeskus"

	acceptJSON      = "application/json"
	contentTypeJSON = "application/json"

	// sessionEstimate is the local four-minute Passive estimate of T3a. No
	// measured server lifetime is claimed and no keepalive is built on it.
	sessionEstimate = 4 * time.Minute

	// jsessionCookie and awsALBCookie are the measured session and
	// load-balancer cookies of the portal.
	jsessionCookie = "JSESSIONID"
	awsALBCookie   = "AWSALB"
	cookiePath     = "/egp_core"
)

// Service is the e-Perearstikeskus plugin. It is stateless between calls: no
// cached identity, expiry or cookie.
type Service struct {
	origin string
}

var (
	_ tara.Service      = (*Service)(nil)
	_ tara.SelfVerifier = (*Service)(nil)
)

// newService builds the plugin for one origin. Production leaves origin empty
// and keeps the measured portal host; tests pass their local fake origin.
func newService(origin string) *Service {
	if origin == "" {
		origin = defaultOrigin
	}
	return &Service{origin: origin}
}

// Name is the service name agents use.
func (s *Service) Name() string { return portalName }

// Title is the name of the portal.
func (s *Service) Title() string { return portalTitle }

// Origin is the portal the plugin talks to.
func (s *Service) Origin() string { return s.origin }

// Endpoints returns the declared requests of the plugin.
func (s *Service) Endpoints() []tara.Endpoint {
	return service.CopyEndpoints(endpoints)
}

// sessionPolicy declares Passive maintenance with the local four-minute
// estimate. There is no Refresher and no keepalive route.
func sessionPolicy() tara.SessionPolicy {
	return tara.SessionPolicy{Mode: tara.Passive, Estimate: sessionEstimate}
}

// sessionCookies returns the measured session cookie rules: the required
// JSESSIONID on /egp_core and the optional AWSALB on /. Both arrive without
// Secure from the https portal and are stored as Secure. AWSALBCORS is not
// needed.
func sessionCookies() []tara.CookieRule {
	return []tara.CookieRule{
		{Name: jsessionCookie, Path: cookiePath, Required: true, UpgradeSecure: true},
		{Name: awsALBCookie, Path: "/", UpgradeSecure: true},
	}
}

// Errors the plugin writes itself. Their messages are fixed and never repeat a
// portal response body, a personal code, a session id or a cookie.
var (
	errNoClient         = tara.Errf(tara.CodeBadRequest, "client is nil")
	errNoContext        = tara.Errf(tara.CodeBadRequest, "context is nil")
	errNoResponse       = tara.Errf(tara.CodeUpstream, "no response")
	errUnreadableAnswer = tara.Errf(tara.CodeUpstream, "unreadable answer")
	errNotSelf          = tara.Errf(tara.CodeUpstream, "the session does not prove this person")
	errTermsNotAccepted = tara.Errf(tara.CodeUpstream, "the portal terms are not accepted")
	errWrongPortalHost  = tara.Errf(tara.CodeBadRequest, "not the eperearstikeskus portal origin")
)

// validPortalOrigin accepts the one production portal origin and local fake
// origins used by tests.
func validPortalOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return false
	}
	if u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "eperearstikeskus.ee" {
		if !strings.EqualFold(u.Scheme, "https") {
			return false
		}
		return u.Port() == "" || u.Port() == "443"
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	return localFakeHost(host)
}

func localFakeHost(host string) bool {
	if host == "localhost" || isLoopbackIP(host) {
		return true
	}
	for _, suffix := range []string{".test", ".example", ".invalid"} {
		if strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
			return true
		}
	}
	return false
}

func isLoopbackIP(host string) bool {
	if host == "::1" {
		return true
	}
	if strings.Contains(host, ":") {
		groups := strings.Split(host, ":")
		if len(groups) != 8 {
			return false
		}
		for i, group := range groups {
			if group == "" || len(group) > 4 {
				return false
			}
			value, err := strconv.ParseUint(group, 16, 16)
			if err != nil {
				return false
			}
			want := uint64(0)
			if i == 7 {
				want = 1
			}
			if value != want {
				return false
			}
		}
		return true
	}
	parts := strings.Split(host, ".")
	if len(parts) != 4 {
		return false
	}
	numbers := make([]int, 4)
	for i, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return false
		}
		for j := 0; j < len(part); j++ {
			if part[j] < '0' || part[j] > '9' {
				return false
			}
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || n > 255 {
			return false
		}
		numbers[i] = n
	}
	return numbers[0] == 127
}

// CompleteLogin proves the session is authenticated and is a verified self
// session, reports who logged in, and requires accepted terms. The portal
// reports no expiry, so the core applies the local estimate.
func (s *Service) CompleteLogin(ctx context.Context, c tara.Client) (tara.Actor, time.Time, error) {
	sc, err := s.readSession(ctx, c, false, true)
	if err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	if err := tara.ReportSelf(c, sc.actor, ""); err != nil {
		return tara.Actor{}, time.Time{}, withContextStep(err)
	}
	return sc.actor, time.Time{}, nil
}

// Liveness reports the current expiry by reading the session context.
func (s *Service) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	sc, err := s.readSession(ctx, c, true, false)
	if err != nil {
		return time.Time{}, err
	}
	if err := tara.ReportSelf(c, sc.actor, ""); err != nil {
		return time.Time{}, withContextStep(err)
	}
	return time.Time{}, nil
}

// SelfCheckStep tells the core to keep the fixed context step on core-side
// verification failures after VerifySelf.
func (s *Service) SelfCheckStep() string { return "context" }

// VerifySelf reads who the session resolves to right now and requires the
// current terms to be accepted. The core compares the returned owner with the
// pinned principal before data or recovery.
func (s *Service) VerifySelf(ctx context.Context, c tara.Client) (tara.Actor, error) {
	sc, err := s.readSession(ctx, c, false, true)
	if err != nil {
		return tara.Actor{}, err
	}
	if err := tara.ReportSelf(c, sc.actor, ""); err != nil {
		return tara.Actor{}, withContextStep(err)
	}
	return sc.actor, nil
}

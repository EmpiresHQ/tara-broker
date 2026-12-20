package tara

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// Policy is what a portal declares about itself before it is ever used: how a
// person may log in, how the core keeps the session alive, and which cookies
// the session may hold. It is pure data. service.Compile validates every
// declaration at startup and the frozen copy is what the core runs on; see
// docs/plan/contracts.md section 6.
type Policy struct {
	Platforms PlatformClaims // E19-T10b, zero when this portal has no claims
	Login     LoginPlan
	Session   SessionPolicy
	Cookies   []CookieRule
}

// LoginPlan lists the authentication bindings a portal accepts: ordered, one
// or more, and each attempt selects exactly one of them.
type LoginPlan struct {
	Bindings []authn.Binding
}

// Maintenance is how the core keeps a session alive. The zero value is no
// mode at all, so a policy that was never filled in cannot pass as Passive.
type Maintenance uint8

const (
	// Renew extends the session before it expires: the service implements
	// Refresher and the schedule runs at max(now+RetryMin, expiry−Margin).
	Renew Maintenance = iota + 1
	// Probe checks liveness on a positive schedule and never refreshes.
	Probe
	// Passive has no maintenance: the session lives until its expiry.
	Passive
)

// SessionPolicy is the maintenance schedule of one service. Every interval
// is measured in wall time and must not be negative; the intervals a mode
// needs must be positive.
type SessionPolicy struct {
	Mode Maintenance
	// Margin is the Renew lead time before expiry.
	Margin time.Duration
	// Every is the Probe interval.
	Every time.Duration
	// Estimate is how long a live Probed session is believed to last; it
	// clamps the reported expiry when the portal reports none.
	Estimate time.Duration
	// MaxAge is a hard upper bound measured from the authentication anchor;
	// zero adds no bound of its own.
	MaxAge time.Duration
}

// CookieRule is one cookie the session may hold: the exact name, the
// permitted path, and the host scope. It never carries a value.
type CookieRule struct {
	Name, Path string // exact name, permitted cookie path
	Domain     string // empty means the portal host only
	Required   bool
	// UpgradeSecure accepts this cookie from an https portal that omits the
	// Secure attribute and stores it as Secure, so it still never travels over
	// plain http (perearst24, measured 2026-12-20).
	UpgradeSecure bool
}

// Refresher is the service side of Renew: it extends the session and returns
// the new, verified expiry.
type Refresher interface {
	Refresh(context.Context, Client) (time.Time, error)
}

// SelfVerifier is a portal that only ever acts as the person who logged in.
// It is never combined with IdentityService.
type SelfVerifier interface {
	VerifySelf(context.Context, Client) (Actor, error)
}

// ValidatePolicy checks a declared policy against the origin of the portal it
// belongs to: the ordered, uniquely keyed login bindings and everything
// authn.ValidateBinding proves about each one, a maintenance schedule the
// mode can actually run, and cookie rules that name a real cookie on a path
// of the declared host only. It is pure: it makes no request, and an error
// never echoes a declared value back.
func ValidatePolicy(p Policy, portalOrigin string) error {
	if err := validateLoginPlan(p.Login, portalOrigin); err != nil {
		return err
	}
	if err := validateSessionPolicy(p.Session); err != nil {
		return err
	}
	if err := validatePlatformClaims(p.Platforms); err != nil {
		return err
	}
	host, err := policyHost(portalOrigin)
	if err != nil {
		return err
	}
	for _, c := range p.Cookies {
		if err := validateCookieRule(c, host); err != nil {
			return err
		}
	}
	return nil
}

// validateLoginPlan checks the ordered bindings: at least one, each one
// valid on the portal origin through authn.ValidateBinding, and each key
// distinct, because a selection names its binding.
func validateLoginPlan(plan LoginPlan, origin string) error {
	if len(plan.Bindings) == 0 {
		return Errf(CodeBadRequest, "login plan has no binding")
	}
	keys := make(map[string]bool, len(plan.Bindings))
	for _, b := range plan.Bindings {
		if b.Provider == nil {
			return Errf(CodeBadRequest, "login binding has no provider")
		}
		if err := authn.ValidateBinding(b, origin); err != nil {
			return Errf(CodeBadRequest, "login binding is invalid: %s", err)
		}
		if keys[b.Key] {
			return Errf(CodeBadRequest, "duplicate binding key")
		}
		keys[b.Key] = true
	}
	return nil
}

// validateSessionPolicy checks that the schedule matches the mode: Renew
// needs a positive margin, Probe a positive interval, Passive runs nothing
// and so declares no interval of its own; an unknown or missing mode has no
// schedule at all, and no interval may be negative.
func validateSessionPolicy(s SessionPolicy) error {
	switch s.Mode {
	case Renew, Probe, Passive:
	default:
		return Errf(CodeBadRequest, "session policy has no maintenance mode")
	}
	if s.Margin < 0 || s.Every < 0 || s.Estimate < 0 || s.MaxAge < 0 {
		return Errf(CodeBadRequest, "session policy has a negative interval")
	}
	switch s.Mode {
	case Renew:
		if s.Margin <= 0 {
			return Errf(CodeBadRequest, "renew needs a positive margin")
		}
		if s.MaxAge > 0 && s.Margin >= s.MaxAge {
			return Errf(CodeBadRequest, "renew margin must be shorter than its maximum age")
		}
	case Probe:
		if s.Every <= 0 {
			return Errf(CodeBadRequest, "probe needs a positive interval")
		}
		if s.Estimate > 0 && s.Every >= s.Estimate {
			return Errf(CodeBadRequest, "probe estimate must be longer than its interval")
		}
	case Passive:
		if s.Margin != 0 || s.Every != 0 {
			return Errf(CodeBadRequest, "passive has no schedule to declare")
		}
	}
	return nil
}

// policyHost returns the lower-case host of a portal origin. A malformed
// origin is refused here too, so the cookie rules below always have a host
// to scope against.
func policyHost(origin string) (string, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" {
		return "", Errf(CodeBadRequest, "portal origin does not parse")
	}
	return strings.ToLower(u.Hostname()), nil
}

// validateCookieRule checks one cookie declaration: a name that is a token,
// a path that is a path, and a domain that is empty or a host the portal
// itself stands on. The rule names a cookie, never a value.
func validateCookieRule(c CookieRule, portalHost string) error {
	if !validCookieName(c.Name) {
		return Errf(CodeBadRequest, "cookie rule has no usable name")
	}
	if !validCookiePath(c.Path) {
		return Errf(CodeBadRequest, "cookie rule for %q has no usable path", c.Name)
	}
	if strings.HasPrefix(c.Name, "__Host-") && (c.Path != "/" || c.Domain != "") {
		return Errf(CodeBadRequest, "host cookie rule for %q must cover the root path of the portal host only", c.Name)
	}
	if c.Domain == "" {
		return nil
	}
	domain := strings.ToLower(c.Domain)
	if !validCookieDomain(domain) {
		return Errf(CodeBadRequest, "cookie rule for %q has a malformed domain", c.Name)
	}
	// RFC 6265: the portal may scope a cookie to its own host or to a parent
	// domain of it, and to nothing else.
	if portalHost != domain && !strings.HasSuffix(portalHost, "."+domain) {
		return Errf(CodeBadRequest, "cookie rule for %q has a domain outside the portal", c.Name)
	}
	return nil
}

// validCookieName reports a non-empty RFC 6265 token: the characters a
// Set-Cookie line separates on are exactly the ones excluded.
func validCookieName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// validCookiePath reports a permitted cookie path: absolute, and none of the
// characters that would end the attribute or change its meaning.
func validCookiePath(s string) bool {
	if !strings.HasPrefix(s, "/") {
		return false
	}
	return !strings.ContainsAny(s, "?#;\r\n\t ") && !strings.ContainsFunc(s, func(r rune) bool {
		return r < 0x20 || r == 0x7f
	})
}

// validCookieDomain reports a plain host name of dotted labels: no port, no
// address syntax, no empty label and no label that starts or ends with a
// hyphen.
func validCookieDomain(s string) bool {
	if s == "" || strings.ContainsAny(s, ":/@_") {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// The three ways the effective expiry of a session can be set, as reported in
// Status.ExpiryBasis. They are fixed strings: reported by the portal, taken
// from the configured estimate because the portal reported none, or clamped to
// a binding or portal maximum.
const (
	expiryBasisReported  = "reported"
	expiryBasisEstimated = "estimated"
	expiryBasisCapped    = "capped"
)

// effectiveExpiry computes the deadline of one session from what the portal
// reported, the configured estimate and every applicable positive maximum of
// the policy and the session's selected binding. A reported time is used as it
// is unless a maximum is earlier; a zero reported time needs a positive
// Estimate, measured from now, and is otherwise refused. Both kinds of maximum
// are measured from the original authentication anchor. The returned basis is
// "reported", "estimated" or "capped".
func effectiveExpiry(p *Policy, binding string, reported, anchor, now time.Time) (time.Time, string, error) {
	exp := reported
	basis := expiryBasisReported
	if exp.IsZero() {
		var estimate time.Duration
		if p != nil {
			estimate = p.Session.Estimate
		}
		if estimate <= 0 {
			return time.Time{}, "", Errf(CodeUpstream, "session has no expiry")
		}
		exp = now.Add(estimate)
		basis = expiryBasisEstimated
	}
	if p == nil || anchor.IsZero() {
		return exp, basis, nil
	}
	clamp := func(limit time.Time) {
		if !limit.After(exp) {
			exp = limit
			basis = expiryBasisCapped
		}
	}
	if p.Session.MaxAge > 0 {
		clamp(anchor.Add(p.Session.MaxAge))
	}
	if binding != "" {
		for _, b := range p.Login.Bindings {
			if b.Key == binding && b.MaxAge > 0 {
				clamp(anchor.Add(b.MaxAge))
				break
			}
		}
	}
	return exp, basis, nil
}

// refreshMargin is the lead time before expiry a session refreshes with: the
// declared Renew margin when the policy has one, otherwise the legacy constant
// the bare test fixture keeps using.
func refreshMargin(p *Policy) time.Duration {
	if p != nil && p.Session.Mode == Renew && p.Session.Margin > 0 {
		return p.Session.Margin
	}
	return RefreshMargin
}

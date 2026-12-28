package tara

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// Policy is what a portal declares about itself before it is ever used: how a
// person may log in, how the core keeps the session alive, which cookies the
// session may hold and which landing secret and constant headers its origin
// needs. It is pure data. service.Compile validates every
// declaration at startup and the frozen copy is what the core runs on; see
// docs/plan/contracts.md section 6.
type Policy struct {
	Platforms       PlatformClaims // E19-T10b, zero when this portal has no claims
	Login           LoginPlan
	Session         SessionPolicy
	Cookies         []CookieRule
	Landing         LandingRule
	ConstantHeaders []ConstantHeader
	CSRF            CSRFPolicy
}

// CSRFPolicy declares the cookie whose value is copied into the header on
// named agent writes. Both fields are empty when a portal declares nothing.
type CSRFPolicy struct {
	Cookie string // exact cookie name
	Header string // header sent on AgentWriteTool endpoints
}

// LandingRule declares the one query parameter of the final portal landing
// whose value the core keeps as a session secret and sends back in Header.
// Zero declares no landing secret.
type LandingRule struct {
	Path   string // "/auth"
	Query  string // "TabId"
	Header string // "tabId"
}

// ConstantHeader is one fixed header a portal declares for its own origin.
type ConstantHeader struct {
	Name, Value string
}

// The only constant header declarations the core supports, alongside the one
// measured landing rule. They are kept narrow like the X-Correlation-Id
// exception in check.go.
const (
	LandingPathAuth     = "/auth"
	LandingQueryTabID   = "TabId"
	LandingHeaderTabID  = "tabId"
	CurrentLanguageName = "currentLanguage"
	CurrentLanguageET   = "et"
)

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
	// Estimate is how long a live session is believed to last when the portal
	// reports no expiry: a Probed session is checked from now, while a Renew
	// session is counted from its login or last successful renewal.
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
	if err := validateLandingRule(p.Landing); err != nil {
		return err
	}
	if err := validateConstantHeaders(p.ConstantHeaders, p.Landing); err != nil {
		return err
	}
	if err := validateCSRFPolicy(p); err != nil {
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

// validateLandingRule checks a portal's landing declaration: both fields set
// or both empty, a plain query parameter name, and a safe header name that no
// transport header or constant header owns.
func validateLandingRule(rule LandingRule) error {
	if rule.Path == "" && rule.Query == "" && rule.Header == "" {
		return nil
	}
	if rule.Path == "" || rule.Query == "" || rule.Header == "" {
		return Errf(CodeBadRequest, "landing rule needs a path, a query parameter and a header")
	}
	if rule.Path != LandingPathAuth || rule.Query != LandingQueryTabID || rule.Header != LandingHeaderTabID {
		return Errf(CodeBadRequest, "landing rule is not supported")
	}
	return nil
}

// validateConstantHeaders checks declared constant headers against the narrow
// supported set, without duplicates and without colliding with the landing
// header.
func validateConstantHeaders(headers []ConstantHeader, landing LandingRule) error {
	seen := make(map[string]bool, len(headers))
	for _, h := range headers {
		lower := strings.ToLower(h.Name)
		if seen[lower] {
			return Errf(CodeBadRequest, "duplicate constant header")
		}
		seen[lower] = true
		if !validHeaderName(h.Name) || !validHeaderValue(h.Value) || portalHeaderReserved(h.Name) {
			return Errf(CodeBadRequest, "constant header is not usable")
		}
		if landing.Header != "" && strings.EqualFold(h.Name, landing.Header) {
			return Errf(CodeBadRequest, "constant header collides with the landing header")
		}
		switch {
		case h.Name == CurrentLanguageName && h.Value == CurrentLanguageET:
		default:
			return Errf(CodeBadRequest, "constant header is not supported")
		}
	}
	return nil
}

// validateCSRFPolicy checks the optional cookie/header pair: both fields or
// neither, a usable cookie name and a core-owned header name that collides
// with no other declaration, and an optional cookie rule when one is declared.
func validateCSRFPolicy(p Policy) error {
	c := p.CSRF
	if c.Cookie == "" && c.Header == "" {
		return nil
	}
	if c.Cookie == "" || c.Header == "" {
		return Errf(CodeBadRequest, "csrf rule needs a cookie name and a header name")
	}
	if !validCookieName(c.Cookie) {
		return Errf(CodeBadRequest, "csrf rule has no usable cookie name")
	}
	if !validHeaderName(c.Header) || !validHeaderValue(c.Header) || csrfHeaderReserved(c.Header) {
		return Errf(CodeBadRequest, "csrf header is not usable")
	}
	if p.Landing.Header != "" && strings.EqualFold(c.Header, p.Landing.Header) {
		return Errf(CodeBadRequest, "csrf header collides with the landing header")
	}
	for _, h := range p.ConstantHeaders {
		if strings.EqualFold(c.Header, h.Name) {
			return Errf(CodeBadRequest, "csrf header collides with a constant header")
		}
	}
	matches := 0
	for _, rule := range p.Cookies {
		if rule.Name != c.Cookie {
			continue
		}
		matches++
		if rule.Required {
			return Errf(CodeBadRequest, "csrf cookie must be optional")
		}
	}
	if matches > 1 {
		return Errf(CodeBadRequest, "csrf cookie is declared more than once")
	}
	return nil
}

// csrfHeaderReserved reports the headers the core or the plugin request
// allowlist already owns; a CSRF header may use none of them.
func csrfHeaderReserved(name string) bool {
	if portalHeaderReserved(name) {
		return true
	}
	switch strings.ToLower(name) {
	case "x-upp-personal-code", "x-correlation-id":
		return true
	}
	return false
}

// cookieRulesOf returns the effective cookie rules of a policy: its declared
// rules plus one implicit optional root cookie for a CSRF declaration that
// names no rule of its own.
func cookieRulesOf(p *Policy) []CookieRule {
	if p == nil {
		return nil
	}
	rules := append([]CookieRule(nil), p.Cookies...)
	if p.CSRF.Cookie == "" {
		return rules
	}
	for _, r := range rules {
		if r.Name == p.CSRF.Cookie {
			return rules
		}
	}
	return append(rules, CookieRule{
		Name:          p.CSRF.Cookie,
		Path:          "/",
		UpgradeSecure: true,
	})
}

// portalHeaderReserved reports the headers the core owns on the wire: peer
// selection, cookie transport, credentials and the built-in browser headers.
func portalHeaderReserved(name string) bool {
	switch strings.ToLower(name) {
	case "host", "cookie", "set-cookie", "content-length", "transfer-encoding",
		"connection", "keep-alive", "proxy-authorization", "proxy-connection",
		"te", "trailer", "upgrade", "authorization", "accept", "content-type",
		"user-agent", "origin", "accept-language", "referer":
		return true
	}
	return false
}

// maxLandingValueBytes bounds the captured landing secret. Its characters are
// URL-safe unreserved ASCII, so it is safe in a query and a header.
const maxLandingValueBytes = 256

// validLandingValue reports whether v may be kept and sent as the landing
// header value.
func validLandingValue(v string) bool {
	if len(v) == 0 || len(v) > maxLandingValueBytes {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '.', c == '_', c == '~', c == '-':
		default:
			return false
		}
	}
	return true
}

// landingRuleOf returns the landing declaration of a policy, or zero.
func landingRuleOf(p *Policy) LandingRule {
	if p == nil {
		return LandingRule{}
	}
	return p.Landing
}

// csrfPolicyOf returns the CSRF declaration of a policy, or zero.
func csrfPolicyOf(p *Policy) CSRFPolicy {
	if p == nil {
		return CSRFPolicy{}
	}
	return p.CSRF
}

// constantHeadersOf returns a copy of the constant headers of a policy.
func constantHeadersOf(p *Policy) []ConstantHeader {
	if p == nil || len(p.ConstantHeaders) == 0 {
		return nil
	}
	return append([]ConstantHeader(nil), p.ConstantHeaders...)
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
// needs a positive margin, unless it renews on its Estimate alone, Probe a
// positive interval, Passive runs nothing and so declares no interval of its
// own; an unknown or missing mode has no schedule at all, and no interval may
// be negative.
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
		if s.Estimate > 0 {
			if s.Margin != 0 {
				return Errf(CodeBadRequest, "renew estimate requires zero margin")
			}
		} else if s.Margin <= 0 {
			return Errf(CodeBadRequest, "renew needs a positive margin")
		}
		if s.Margin > 0 && s.MaxAge > 0 && s.Margin >= s.MaxAge {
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

// renewByEstimate reports whether a Renew portal reports no expiry and renews
// on its Estimate: the estimate is then counted from the login or last
// successful renewal, and a liveness check never moves that baseline.
func renewByEstimate(p *Policy) bool {
	return p != nil && p.Session.Mode == Renew && p.Session.Estimate > 0
}

// effectiveExpiry computes the deadline of one session from what the portal
// reported, the configured estimate and every applicable positive maximum of
// the policy and the session's selected binding, with a zero reported time
// counted from now.
func effectiveExpiry(p *Policy, binding string, reported, anchor, now time.Time) (time.Time, string, error) {
	return effectiveExpiryAt(p, binding, reported, anchor, now, now)
}

// effectiveExpiryAt is effectiveExpiry with the renewal baseline for a
// Renew-by-estimate session: login and successful renewal pass now, while a
// liveness or recovery probe passes the saved last renewal time so it cannot
// push the deadline back.
func effectiveExpiryAt(p *Policy, binding string, reported, anchor, renewalBase, now time.Time) (time.Time, string, error) {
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
		if renewByEstimate(p) {
			if renewalBase.IsZero() {
				renewalBase = now
			}
			exp = renewalBase.Add(estimate)
		} else {
			exp = now.Add(estimate)
		}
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
// declared Renew margin when the policy has one, zero for a Renew-by-estimate
// portal, and the legacy constant for the bare test fixture.
func refreshMargin(p *Policy) time.Duration {
	if p != nil && p.Session.Mode == Renew {
		if renewByEstimate(p) || p.Session.Margin > 0 {
			return p.Session.Margin
		}
	}
	return RefreshMargin
}

package tara

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
)

// DefaultUserAgent is the browser every request to a portal claims to be. A
// portal session belongs to a browser, so the core always sends one. It
// matches the Chrome 120 TLS and HTTP/2 fingerprint that
// daemon.go impersonates through imroc/req; keep the two in step.
const DefaultUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"

// session is declared in svc.go: it belongs to the service state, whose
// fields E3-T7 fixed there.

// knownHistoricBinding reports whether key is the binding that could have
// authenticated a pre-v6 session of this service. Legacy rows may only be
// assigned to that still-declared route; a replacement route introduced later
// cannot claim an unbound row, and a legacy session from one service never
// borrows another service's historic route. A service with no known historic
// route cannot have a legacy session inferred at all; the synthetic "test"
// fixture used by the core tests declares its historic govsso route explicitly.
func knownHistoricBinding(service, key string) bool {
	switch service {
	case "health", "eesti", "test":
		return key == "govsso"
	case "fines":
		return key == "smit"
	default:
		return false
	}
}

// resolveStoredBinding decides which portal login binding a stored session
// belongs to. An explicit binding must still be declared by the policy; a
// legacy null binding is inferred only when the policy declares exactly one
// route and it is this service's known historic binding. A bare test fixture
// without a policy keeps an unbound legacy row and refuses an unknown binding.
func resolveStoredBinding(service, binding string, policy *Policy) (string, bool) {
	if policy == nil {
		return binding, binding == ""
	}
	declared := make(map[string]bool, len(policy.Login.Bindings))
	for _, b := range policy.Login.Bindings {
		declared[b.Key] = true
	}
	if binding != "" {
		if declared[binding] {
			return binding, true
		}
		return "", false
	}
	if len(policy.Login.Bindings) == 1 {
		key := policy.Login.Bindings[0].Key
		if knownHistoricBinding(service, key) {
			return key, true
		}
	}
	return "", false
}

// unixOrZero turns a stored Unix-seconds field into a time, keeping zero as
// the zero time so a missing expiry or timestamp can be told from 1970.
func unixOrZero(seconds int64) time.Time {
	if seconds == 0 {
		return time.Time{}
	}
	return time.Unix(seconds, 0)
}

// storedSessionAnchor returns the original authentication time of a stored
// session: its auth_at when known, otherwise the conservative legacy estimate
// created_at minus LoginTimeout.
func storedSessionAnchor(row store.Session) time.Time {
	if row.AuthAt != 0 {
		return time.Unix(row.AuthAt, 0)
	}
	return time.Unix(row.CreatedAt, 0).Add(-LoginTimeout)
}

// authenticationAnchor is the conservative authentication time of one login:
// the attempt's start, which is LoginTimeout before its deadline, truncated to
// the store's seconds. A missing deadline falls back to now.
func authenticationAnchor(deadline, now time.Time) time.Time {
	if deadline.IsZero() {
		return time.Unix(now.Unix(), 0)
	}
	return time.Unix(deadline.Add(-LoginTimeout).Unix(), 0)
}

// maintenanceMode returns the maintenance mode a service runs on: its declared
// policy mode, or Renew for the legacy bare test fixture without a policy.
func maintenanceMode(p *Policy) Maintenance {
	if p == nil {
		return Renew
	}
	return p.Session.Mode
}

// scheduleMaintenance records the next maintenance action of a session whose
// effective expiry is exp, with the state mutex held (or before publication).
// Renew refreshes at max(now+RetryMin, exp-Margin), unless an absolute cap
// controls the expiry: a refresh cannot move a cap, so no renewal is scheduled.
// Probe checks liveness every Every. Passive has no maintenance timer at all.
// nextRefreshSet is explicit so a zero time is never read as "due now".
func (sess *session) scheduleMaintenance(p *Policy, exp, now time.Time, basis string) {
	sess.nextRefreshAt = time.Time{}
	sess.nextRefreshSet = false
	switch maintenanceMode(p) {
	case Renew:
		if basis == expiryBasisCapped {
			return
		}
		next := exp.Add(-refreshMargin(p))
		if earliest := now.Add(RetryMin); next.Before(earliest) {
			next = earliest
		}
		if next.After(exp) {
			next = exp
		}
		sess.nextRefreshAt = next
		sess.nextRefreshSet = true
	case Probe:
		var every time.Duration
		if p != nil {
			every = p.Session.Every
		}
		if every <= 0 {
			return
		}
		sess.nextRefreshAt = now.Add(every)
		sess.nextRefreshSet = true
	}
}

// newSession builds a session from stored cookies: a jar holding them, and an
// HTTP client that carries that jar, follows no redirect, and gives up after
// one request timeout.
func newSession(gen uint64, userAgent string, cookies []store.Cookie, transport http.RoundTripper, now func() time.Time, allowInsecure bool) *session {
	jar := NewJar(now, allowInsecure)
	jar.Load(cookies)
	return sessionWithJar(gen, userAgent, jar, transport)
}

// newScopedSession builds a session whose jar enforces one portal's trusted
// issuer and declared cookie rules at receipt, rotation and reload.
func newScopedSession(gen uint64, userAgent string, cookies []store.Cookie, origin string, policy *Policy, transport http.RoundTripper, now func() time.Time, allowInsecure bool) *session {
	return newScopedSessionWithLegacy(gen, userAgent, cookies, origin, policy, false, transport, now, allowInsecure)
}

// newScopedSessionWithLegacy is newScopedSession with the explicit test
// fixture compatibility flag.
func newScopedSessionWithLegacy(gen uint64, userAgent string, cookies []store.Cookie, origin string, policy *Policy, legacy bool, transport http.RoundTripper, now func() time.Time, allowInsecure bool) *session {
	jar := newScopedJarWithLegacy(now, allowInsecure, origin, policy, legacy)
	jar.Load(cookies)
	sess := sessionWithJar(gen, userAgent, jar, transport)
	if canonical, _, ok := normalizeOrigin(origin); ok {
		sess.portalOrigin = canonical
	}
	applySessionPolicyHeaders(sess, policy)
	return sess
}

// sessionWithJar wraps one jar into the session's HTTP client: no redirects,
// one request timeout, and the browser's user agent.
func sessionWithJar(gen uint64, userAgent string, jar *Jar, transport http.RoundTripper) *session {
	return &session{
		gen:       gen,
		jar:       jar,
		userAgent: userAgent,
		httpc: &http.Client{
			Transport:     transport,
			Jar:           jar,
			Timeout:       RequestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// applyDeclaredHeaders removes caller-supplied headers of the declared names
// first, then adds the core's values only to a request on the exact portal
// origin the session was built for. A changed service origin or port never
// receives the secret or the constant headers.
func (sess *session) applyDeclaredHeaders(target *url.URL, header http.Header) {
	if sess == nil || header == nil {
		return
	}
	for name := range header {
		if sess.declaredHeaderName(name) {
			delete(header, name)
		}
	}
	if target == nil || sess.portalOrigin == "" {
		return
	}
	origin, _, ok := normalizeOrigin(originOf(target))
	if !ok || origin != sess.portalOrigin {
		return
	}
	if sess.landingHeader != "" && validLandingValue(sess.landingValue) {
		header.Set(sess.landingHeader, sess.landingValue)
	}
	for _, h := range sess.constantHeaders {
		header.Set(h.Name, h.Value)
	}
}

// csrfMatchesTarget reports whether target is the exact portal origin the
// session was bound to, where its declared CSRF pair may be used.
func (sess *session) csrfMatchesTarget(target *url.URL) bool {
	if sess == nil || target == nil || sess.portalOrigin == "" {
		return false
	}
	origin, _, ok := normalizeOrigin(originOf(target))
	return ok && origin == sess.portalOrigin
}

func (sess *session) declaredHeaderName(name string) bool {
	if sess == nil {
		return false
	}
	if sess.landingHeader != "" && strings.EqualFold(name, sess.landingHeader) {
		return true
	}
	if sess.csrfHeader != "" && strings.EqualFold(name, sess.csrfHeader) {
		return true
	}
	for _, h := range sess.constantHeaders {
		if strings.EqualFold(name, h.Name) {
			return true
		}
	}
	return false
}

func (sess *session) protectedValues(extra ...string) []string {
	if sess == nil {
		return nil
	}
	var out []string
	if len(sess.filterValues) > 0 {
		out = append(out, sess.filterValues...)
	} else if sess.landingValue != "" {
		out = append(out, sess.landingValue)
	}
	if sess.csrfCookie != "" && sess.jar != nil {
		out = append(out, sess.jar.cookieValues(sess.csrfCookie)...)
	}
	for _, v := range extra {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func applySessionPolicyHeaders(sess *session, policy *Policy) {
	if sess == nil {
		return
	}
	rule := landingRuleOf(policy)
	sess.landingHeader = rule.Header
	sess.landingQuery = rule.Query
	sess.constantHeaders = constantHeadersOf(policy)
	if policy != nil {
		sess.csrfCookie = policy.CSRF.Cookie
		sess.csrfHeader = policy.CSRF.Header
	}
}

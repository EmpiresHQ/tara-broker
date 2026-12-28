package tara

import (
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
)

// A jar never holds more than 64 cookies, and one cookie is at most 4096
// bytes of name and value (contracts section 6).
const (
	jarCookieLimit = 64
	jarCookieBytes = 4096
)

// Jar is a cookie jar whose whole content can be saved and restored, so that a
// portal session survives a restart. It implements http.CookieJar.
//
// A stored cookie is identified by its trusted issuer, its domain, its path
// and its name, so that one issuer can never overwrite another issuer's
// cookie. The jar never reads the real time: it asks the function NewJar was
// given.
type Jar struct {
	mu             sync.Mutex
	cookies        map[cookieKey]store.Cookie
	dirty          bool
	now            func() time.Time
	allowInsecure  bool
	scope          *jarScope
	exactIssuer    bool   // login-attempt jars send only to the exact canonical issuer
	invalid        bool   // a response removed a required cookie
	onRequiredLoss func() // session invalidation hook, nil for attempt jars
}

var _ http.CookieJar = (*Jar)(nil)

// cookieKey is one stored cookie: the trusted issuer plus the tuple of
// RFC 6265, section 5.3.
type cookieKey struct {
	issuer string
	domain string
	path   string
	name   string
}

// jarScope binds a jar to one portal origin and its declared cookie rules.
type jarScope struct {
	issuer string // trusted origin, e.g. https://www.eesti.ee
	host   string // lower-case portal host
	rules  []CookieRule
	legacy bool // retained zero-rule test fixture compatibility
}

// NewJar returns an empty jar. now supplies the current time; allowInsecure
// lets Secure cookies travel over http (tests). A nil now means the zero time,
// which keeps every stored cookie valid.
func NewJar(now func() time.Time, allowInsecure bool) *Jar {
	if now == nil {
		now = func() time.Time { return time.Time{} }
	}
	return &Jar{
		cookies:       make(map[cookieKey]store.Cookie),
		now:           now,
		allowInsecure: allowInsecure,
	}
}

// requireExactIssuer makes this jar send a cookie only to the request whose
// canonical origin (scheme, host and port) equals the cookie's issuer. Login
// attempt jars require this.
func (j *Jar) requireExactIssuer() {
	j.mu.Lock()
	j.exactIssuer = true
	j.mu.Unlock()
}

// newScopedJar returns a jar bound to one portal origin and its declared
// cookie rules. A cookie is accepted only from the exact issuer, only at a
// declared exact name, domain and path, and only within the prefix, Secure,
// size, count and expiry limits.
func newScopedJar(now func() time.Time, allowInsecure bool, origin string, policy *Policy) *Jar {
	return newScopedJarWithLegacy(now, allowInsecure, origin, policy, false)
}

// newScopedJarWithLegacy is newScopedJar with the explicit retained bare/test
// fixture compatibility flag. Only test fixtures with zero cookie rules use it;
// an explicit policy with zero rules rejects every undeclared cookie.
func newScopedJarWithLegacy(now func() time.Time, allowInsecure bool, origin string, policy *Policy, legacy bool) *Jar {
	j := NewJar(now, allowInsecure)
	issuer, host, ok := normalizeOrigin(origin)
	rules := cookieRulesOf(policy)
	scope := &jarScope{issuer: issuer, host: host, legacy: legacy && len(rules) == 0}
	if policy != nil {
		scope.rules = rules
		for i := range scope.rules {
			scope.rules[i].Domain = strings.ToLower(scope.rules[i].Domain)
		}
	}
	if !ok {
		// Fail closed: an unparsable origin never admits a cookie.
		scope.issuer = ""
		scope.host = ""
	}
	j.scope = scope
	return j
}

// normalizeOrigin validates a bare origin (scheme, host and optional port; no
// path, query, fragment or credentials) and returns its canonical string and
// lower-case host. Default ports are dropped.
func normalizeOrigin(raw string) (origin, host string, ok bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", false
	}
	host = strings.ToLower(u.Hostname())
	if host == "" {
		return "", "", false
	}
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	hostport := host
	if port != "" {
		hostport = net.JoinHostPort(host, port)
	}
	return scheme + "://" + hostport, host, true
}

// originOf returns the canonical origin of a request URL, or "" when it has
// no usable scheme and host.
func originOf(u *url.URL) string {
	if u == nil {
		return ""
	}
	raw := strings.ToLower(u.Scheme) + "://" + u.Host
	if origin, _, ok := normalizeOrigin(raw); ok {
		return origin
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + host
}

// issuerCanSend reports whether a cookie set by issuer may be sent to request
// u: the issuer's host must be the request host or a parent of it, and an
// explicit port on either side must match both the exact port and scheme. A
// cookie issued by a sibling, another port or an unrelated host never leaks.
func issuerCanSend(issuer string, u *url.URL) bool {
	if issuer == "" {
		return true
	}
	if u == nil {
		return false
	}
	issuerOrigin, issuerHost, ok := normalizeOrigin(issuer)
	if !ok {
		return false
	}
	requestOrigin := originOf(u)
	if requestOrigin == "" {
		return false
	}
	_, requestHost, ok := normalizeOrigin(requestOrigin)
	if !ok {
		return false
	}
	if requestHost != issuerHost && !strings.HasSuffix(requestHost, "."+issuerHost) {
		return false
	}
	_, issuerPort := splitHostPort(issuerOrigin)
	_, requestPort := splitHostPort(requestOrigin)
	if issuerPort != "" || requestPort != "" {
		issuerScheme, _ := splitScheme(issuerOrigin)
		requestScheme, _ := splitScheme(requestOrigin)
		return issuerPort == requestPort && issuerScheme == requestScheme
	}
	return true
}

// splitScheme returns the lower-case scheme and the rest after "://".
func splitScheme(origin string) (scheme, rest string) {
	if i := strings.Index(origin, "://"); i >= 0 {
		return strings.ToLower(origin[:i]), origin[i+3:]
	}
	return "", origin
}

// splitHostPort separates an origin's authority into host and explicit port.
func splitHostPort(origin string) (host, port string) {
	_, rest := splitScheme(origin)
	if h, p, err := net.SplitHostPort(rest); err == nil {
		return strings.ToLower(h), p
	}
	return strings.ToLower(rest), ""
}

// allows reports whether a cookie tuple matches a declared rule of the scope.
// With no declared rules the bare fixture keeps only exact-host cookies.
func (sc *jarScope) allows(name, domain string, hostOnly bool, path string) bool {
	if len(sc.rules) == 0 {
		if sc.legacy {
			return hostOnly && domain == sc.host
		}
		return false
	}
	for _, r := range sc.rules {
		if sc.matches(r, name, domain, hostOnly, path) {
			return true
		}
	}
	return false
}

// upgrades reports whether the exact declared rule matching a cookie tuple
// lets a non-Secure cookie from an https portal be stored as Secure.
func (sc *jarScope) upgrades(name, domain string, hostOnly bool, path string) bool {
	for _, r := range sc.rules {
		if r.UpgradeSecure && sc.matches(r, name, domain, hostOnly, path) {
			return true
		}
	}
	return false
}

// matches reports whether one declared rule covers a cookie tuple exactly:
// name, path and domain (host-only on the portal host when the rule has none).
func (sc *jarScope) matches(r CookieRule, name, domain string, hostOnly bool, path string) bool {
	if r.Name != name || r.Path != path {
		return false
	}
	domain = strings.ToLower(domain)
	ruleDomain := strings.ToLower(r.Domain)
	if ruleDomain == "" {
		return hostOnly && domain == sc.host
	}
	return domain == ruleDomain
}

// cookiePrefixAllowed enforces the cookie name prefix rules and the Secure
// transport rule at receipt.
func cookiePrefixAllowed(c *http.Cookie, u *url.URL, allowInsecure bool) bool {
	secureOrigin := strings.EqualFold(u.Scheme, "https") || allowInsecure
	if c.Secure && strings.EqualFold(u.Scheme, "http") && !allowInsecure {
		return false
	}
	switch {
	case strings.HasPrefix(c.Name, "__Host-"):
		return c.Secure && c.Path == "/" && c.Domain == "" && secureOrigin
	case strings.HasPrefix(c.Name, "__Secure-"):
		return c.Secure && secureOrigin
	}
	return true
}

// SetCookies stores the cookies the portal sent in answer to a request to u.
// A nil u, a nil cookie and a cookie without a name are ignored. Cookies that
// violate the declared scope, the size or count limit, the prefix or Secure
// rules, or that came from another issuer are not stored. A Secure cookie is
// never downgraded by a rotation.
func (j *Jar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	if u == nil || len(cookies) == 0 {
		return
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return
	}
	issuer := originOf(u)
	if issuer == "" {
		return
	}

	j.mu.Lock()
	now := j.now()
	hadRequired := j.scope != nil && len(j.scope.rules) > 0 && j.requiredSatisfiedLocked(now)

	for _, c := range cookies {
		if c == nil || c.Name == "" || !validCookieName(c.Name) {
			continue
		}
		if len(c.Name)+len(c.Value) > jarCookieBytes {
			continue
		}
		if !cookiePrefixAllowed(c, u, j.allowInsecure) {
			continue
		}
		domain, hostOnly, ok := cookieDomain(host, c.Domain)
		if !ok {
			continue
		}
		path := c.Path
		if path == "" || !strings.HasPrefix(path, "/") {
			path = defaultPath(u)
		}
		if j.scope != nil {
			if issuer != j.scope.issuer {
				continue
			}
			if !j.scope.allows(c.Name, domain, hostOnly, path) {
				continue
			}
		}
		key := cookieKey{issuer: issuer, domain: domain, path: path, name: c.Name}
		deleting := c.MaxAge < 0 || (c.MaxAge == 0 && !c.Expires.IsZero() && !c.Expires.After(now))
		secure := c.Secure
		if !deleting && j.scope != nil && len(j.scope.rules) > 0 &&
			strings.HasPrefix(issuer, "https://") && !secure {
			if !j.scope.upgrades(c.Name, domain, hostOnly, path) {
				continue
			}
			secure = true
		}
		if old, found := j.cookies[key]; found && old.Secure && !secure && !deleting {
			continue
		}

		if c.MaxAge < 0 {
			j.remove(key)
			continue
		}
		expires := c.Expires
		if c.MaxAge > 0 {
			expires = now.Add(time.Duration(c.MaxAge) * time.Second)
		} else if !c.Expires.IsZero() && !c.Expires.After(now) {
			j.remove(key)
			continue
		}
		if _, exists := j.cookies[key]; !exists && len(j.cookies) >= jarCookieLimit {
			continue
		}

		stored := store.Cookie{
			Issuer:   issuer,
			Name:     c.Name,
			Value:    c.Value,
			Domain:   domain,
			HostOnly: hostOnly,
			Path:     path,
			Secure:   secure,
			HTTPOnly: c.HttpOnly,
			Expires:  unixSeconds(expires),
		}
		if old, found := j.cookies[key]; found && old == stored {
			continue
		}
		j.cookies[key] = stored
		j.dirty = true
	}

	lost := j.scope != nil && len(j.scope.rules) > 0 && hadRequired && !j.requiredSatisfiedLocked(now)
	if lost {
		j.invalid = true
	}
	hook := j.onRequiredLoss
	j.mu.Unlock()

	if lost && hook != nil {
		hook()
	}
}

// Cookies returns the cookies to send with a request to u, sorted by name.
// Only the name and the value are set on the returned cookies. The path is
// compared as it travels on the wire (EscapedPath), so a %2F inside a segment
// is not mistaken for a separator.
func (j *Jar) Cookies(u *url.URL) []*http.Cookie {
	if u == nil {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return nil
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	https := u.Scheme == "https"

	j.mu.Lock()
	defer j.mu.Unlock()
	now := j.now()
	if j.invalid {
		return nil
	}
	if j.scope != nil {
		if originOf(u) != j.scope.issuer {
			return nil
		}
		if !j.requiredSatisfiedLocked(now) {
			return nil
		}
	}

	var out []*http.Cookie
	for _, c := range j.cookies {
		if c.Expires != 0 && c.Expires <= now.Unix() {
			continue
		}
		if !hostMatches(host, c) {
			continue
		}
		if !pathMatches(path, c.Path) {
			continue
		}
		if c.Secure && !https && !j.allowInsecure {
			continue
		}
		if j.exactIssuer {
			if c.Issuer == "" || originOf(u) != c.Issuer {
				continue
			}
		} else if !issuerCanSend(c.Issuer, u) {
			continue
		}
		if j.scope != nil && c.Issuer != j.scope.issuer {
			continue
		}
		if j.scope != nil && !j.scope.allows(c.Name, c.Domain, c.HostOnly, c.Path) {
			continue
		}
		out = append(out, &http.Cookie{Name: c.Name, Value: c.Value})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// cookieValues returns every live stored value of one cookie name. It is used
// to keep a declared CSRF value out of responses and logs.
func (j *Jar) cookieValues(name string) []string {
	if j == nil || name == "" {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	now := j.now()
	var out []string
	for _, c := range j.cookies {
		if c.Name != name {
			continue
		}
		if c.Expires != 0 && c.Expires <= now.Unix() {
			continue
		}
		out = append(out, c.Value)
	}
	sort.Strings(out)
	return out
}

// requiredSatisfiedLocked reports whether every required declared rule has a
// live cookie in the jar. Call it with the mutex held.
func (j *Jar) requiredSatisfiedLocked(now time.Time) bool {
	if j.scope == nil {
		return true
	}
	for _, r := range j.scope.rules {
		if !r.Required {
			continue
		}
		if !j.hasRuleCookieLocked(r, now) {
			return false
		}
	}
	return true
}

// hasRuleCookieLocked reports whether one live stored cookie satisfies r.
func (j *Jar) hasRuleCookieLocked(r CookieRule, now time.Time) bool {
	ruleDomain := strings.ToLower(r.Domain)
	for _, c := range j.cookies {
		if c.Name != r.Name || c.Path != r.Path || c.Issuer != j.scope.issuer {
			continue
		}
		if c.Expires != 0 && c.Expires <= now.Unix() {
			continue
		}
		if ruleDomain == "" {
			if c.HostOnly && c.Domain == j.scope.host {
				return true
			}
			continue
		}
		if c.Domain == ruleDomain {
			return true
		}
	}
	return false
}

// RequiredMissing reports whether a required declared cookie is absent or
// expired, or the jar was invalidated by a deletion. A scoped jar that lost a
// required cookie refuses to send cookies.
func (j *Jar) RequiredMissing() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.invalid || !j.requiredSatisfiedLocked(j.now())
}

// Invalid reports whether the jar was invalidated by a required-cookie loss.
func (j *Jar) Invalid() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.invalid
}

// invalidate marks the jar unusable after a required-cookie loss.
func (j *Jar) invalidate() {
	j.mu.Lock()
	j.invalid = true
	j.mu.Unlock()
}

// setRequiredLoss installs the session invalidation hook.
func (j *Jar) setRequiredLoss(fn func()) {
	j.mu.Lock()
	j.onRequiredLoss = fn
	j.mu.Unlock()
}

// Snapshot returns the content, sorted by domain, path and name, so that two
// snapshots of the same content are identical.
func (j *Jar) Snapshot() []store.Cookie {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := make([]store.Cookie, 0, len(j.cookies))
	for _, c := range j.cookies {
		out = append(out, c)
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Domain != out[b].Domain {
			return out[a].Domain < out[b].Domain
		}
		if out[a].Path != out[b].Path {
			return out[a].Path < out[b].Path
		}
		if out[a].Name != out[b].Name {
			return out[a].Name < out[b].Name
		}
		return out[a].Issuer < out[b].Issuer
	})
	return out
}

// Load replaces the content with cookies and clears the dirty flag. A scoped
// jar keeps only cookies that belong to its trusted issuer and declared rules,
// and drops expired, oversized and malformed cookies.
func (j *Jar) Load(cookies []store.Cookie) {
	j.mu.Lock()
	defer j.mu.Unlock()
	now := j.now()
	j.cookies = make(map[cookieKey]store.Cookie, len(cookies))
	j.invalid = false
	for _, c := range cookies {
		if c.Name == "" || !validCookieName(c.Name) || len(c.Name)+len(c.Value) > jarCookieBytes {
			continue
		}
		if strings.HasPrefix(c.Name, "__Host-") && (!c.Secure || c.Path != "/" || !c.HostOnly) {
			continue
		}
		if strings.HasPrefix(c.Name, "__Secure-") && !c.Secure {
			continue
		}
		if c.Expires != 0 && c.Expires <= now.Unix() {
			continue
		}
		if j.scope != nil {
			if c.Issuer != j.scope.issuer {
				continue
			}
			if len(j.scope.rules) > 0 && strings.HasPrefix(c.Issuer, "https://") && !c.Secure {
				continue
			}
			if !j.scope.allows(c.Name, strings.ToLower(c.Domain), c.HostOnly, c.Path) {
				continue
			}
		}
		key := cookieKey{issuer: c.Issuer, domain: c.Domain, path: c.Path, name: c.Name}
		if _, exists := j.cookies[key]; !exists && len(j.cookies) >= jarCookieLimit {
			continue
		}
		j.cookies[key] = c
	}
	j.dirty = false
}

// Dirty reports whether the content changed since the last Load or ClearDirty.
func (j *Jar) Dirty() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.dirty
}

// ClearDirty marks the content as saved.
func (j *Jar) ClearDirty() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.dirty = false
}

// KeepOnly drops every cookie whose domain is not host, compared lower-cased
// and exactly: cookies of a subdomain go too.
func (j *Jar) KeepOnly(host string) {
	host = strings.ToLower(host)
	j.mu.Lock()
	defer j.mu.Unlock()
	for key := range j.cookies {
		if key.domain != host {
			j.remove(key)
		}
	}
}

// remove deletes one stored cookie and sets the dirty flag if it was there.
// Call it with the mutex held.
func (j *Jar) remove(key cookieKey) {
	if _, found := j.cookies[key]; !found {
		return
	}
	delete(j.cookies, key)
	j.dirty = true
}

// cookieDomain works out the domain and host-only flag of a cookie sent in
// answer to a request to host, and reports whether the request host may store
// it at all.
func cookieDomain(host, attr string) (domain string, hostOnly bool, ok bool) {
	if attr == "" {
		return host, true, true
	}
	domain = strings.ToLower(strings.TrimPrefix(attr, "."))
	if domain == "" {
		return "", false, false
	}
	if host != domain && !strings.HasSuffix(host, "."+domain) {
		return "", false, false
	}
	return domain, false, true
}

// hostMatches reports whether the stored cookie may be sent to host.
func hostMatches(host string, c store.Cookie) bool {
	if c.HostOnly {
		return host == c.Domain
	}
	return host == c.Domain || strings.HasSuffix(host, "."+c.Domain)
}

// defaultPath is the default-path of RFC 6265, section 5.1.4, for a request
// to u. It reads the path as it travels on the wire (EscapedPath): the decoded
// path would turn a %2F inside a segment into a separator that is not there.
func defaultPath(u *url.URL) string {
	path := u.EscapedPath()
	if path == "" || !strings.HasPrefix(path, "/") {
		return "/"
	}
	if i := strings.LastIndexByte(path, '/'); i > 0 {
		return path[:i]
	}
	return "/"
}

// pathMatches is the path-match of RFC 6265, section 5.1.4.
func pathMatches(requestPath, cookiePath string) bool {
	if requestPath == cookiePath {
		return true
	}
	if !strings.HasPrefix(requestPath, cookiePath) {
		return false
	}
	if strings.HasSuffix(cookiePath, "/") {
		return true
	}
	return requestPath[len(cookiePath)] == '/'
}

// unixSeconds turns an expiry into the Unix seconds of store.Cookie; the zero
// time means a session cookie.
func unixSeconds(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// legacyCookiePolicy reports whether a service is an explicitly identified
// test fixture running a policy with no cookie rules. The bare nil policy is
// the retained test-only fixture; any non-nil zero-rule policy is strict
// unless its Service explicitly implements LegacyCookieFixture() bool and
// returns true.
func legacyCookiePolicy(policy *Policy, def Service) bool {
	if policy == nil {
		return true
	}
	if len(cookieRulesOf(policy)) != 0 {
		return false
	}
	fixture, ok := def.(interface{ LegacyCookieFixture() bool })
	return ok && fixture.LegacyCookieFixture()
}

// validateStoredShape checks a stored cookie list structurally without a
// configured portal origin: sizes, prefixes, Secure flags, declared exact
// name/path/domain rules, expiry and required-cookie presence. The trusted
// origin and exact issuer are checked again in sessionFromStored when the
// service origin is known.
func validateStoredShape(policy *Policy, cookies []store.Cookie, now time.Time, legacy bool) ([]store.Cookie, bool) {
	if policy == nil {
		return cookies, true
	}
	rules := cookieRulesOf(policy)
	if len(rules) == 0 {
		if legacy {
			return cookies, true
		}
		if len(cookies) > 0 {
			return nil, false
		}
		return []store.Cookie{}, true
	}
	if len(cookies) > jarCookieLimit {
		return nil, false
	}
	out := make([]store.Cookie, 0, len(cookies))
	seen := make(map[cookieKey]bool, len(cookies))
	for _, c := range cookies {
		if !validCookieName(c.Name) || len(c.Name)+len(c.Value) > jarCookieBytes {
			return nil, false
		}
		domain := strings.ToLower(c.Domain)
		if domain == "" || !validCookieDomain(domain) {
			return nil, false
		}
		if strings.HasPrefix(c.Name, "__Host-") && (!c.Secure || c.Path != "/" || !c.HostOnly) {
			return nil, false
		}
		if strings.HasPrefix(c.Name, "__Secure-") && !c.Secure {
			return nil, false
		}
		if c.Issuer != "" {
			normalized, _, ok := normalizeOrigin(c.Issuer)
			if !ok {
				return nil, false
			}
			if !c.Secure && strings.HasPrefix(normalized, "https://") {
				return nil, false
			}
		}
		if c.Expires != 0 && c.Expires <= now.Unix() {
			continue
		}
		if !c.Secure && strings.HasPrefix(c.Name, "__Host-") {
			return nil, false
		}
		matches := 0
		for _, r := range rules {
			if r.Name != c.Name || r.Path != c.Path {
				continue
			}
			ruleDomain := strings.ToLower(r.Domain)
			if ruleDomain == "" {
				if c.HostOnly && domain != "" {
					matches++
				}
				continue
			}
			if domain == ruleDomain {
				matches++
			}
		}
		if matches != 1 {
			return nil, false
		}
		// Declared session cookies are HTTPS session cookies of the portal.
		if !c.Secure {
			return nil, false
		}
		key := cookieKey{issuer: c.Issuer, domain: domain, path: c.Path, name: c.Name}
		if seen[key] {
			return nil, false
		}
		seen[key] = true
		if len(out) >= jarCookieLimit {
			return nil, false
		}
		out = append(out, c)
	}
	for _, r := range rules {
		if !r.Required {
			continue
		}
		if !cookiesSatisfyShape(out, r) {
			return nil, false
		}
	}
	return out, true
}

// cookiesSatisfyShape reports whether accepted shape-valid cookies hold a
// cookie that structurally fulfils r.
func cookiesSatisfyShape(cookies []store.Cookie, r CookieRule) bool {
	ruleDomain := strings.ToLower(r.Domain)
	for _, c := range cookies {
		if c.Name != r.Name || c.Path != r.Path {
			continue
		}
		if ruleDomain == "" {
			if c.HostOnly && c.Domain != "" {
				return true
			}
			continue
		}
		if strings.ToLower(c.Domain) == ruleDomain {
			return true
		}
	}
	return false
}

// admitStoredCookies validates stored session cookies against a portal policy
// and the service's configured portal origin. It returns the accepted cookies
// with their trusted issuer filled in for legacy rows (inferred only from the
// configured origin). A policy with zero cookie rules is strict unless the
// caller passes the explicit legacy-fixture flag.
func admitStoredCookiesAt(origin string, policy *Policy, cookies []store.Cookie, now time.Time, legacy bool) ([]store.Cookie, bool) {
	trustedIssuer, trustedHost, originOK := normalizeOrigin(origin)
	if policy == nil {
		if !originOK {
			return cookies, true
		}
		out := append([]store.Cookie(nil), cookies...)
		for i := range out {
			if out[i].Issuer == "" {
				out[i].Issuer = trustedIssuer
			}
		}
		return out, true
	}
	if !originOK {
		return nil, false
	}
	rules := cookieRulesOf(policy)
	if len(rules) == 0 {
		if legacy {
			out := append([]store.Cookie(nil), cookies...)
			for i := range out {
				if out[i].Issuer == "" {
					out[i].Issuer = trustedIssuer
				} else if normalized, _, ok := normalizeOrigin(out[i].Issuer); !ok || normalized != trustedIssuer {
					return nil, false
				}
			}
			return out, true
		}
		if len(cookies) > 0 {
			return nil, false
		}
		return []store.Cookie{}, true
	}
	if len(cookies) > jarCookieLimit {
		return nil, false
	}
	out := make([]store.Cookie, 0, len(cookies))
	seen := make(map[cookieKey]bool, len(cookies))
	for _, c := range cookies {
		if !validCookieName(c.Name) || len(c.Name)+len(c.Value) > jarCookieBytes {
			return nil, false
		}
		domain := strings.ToLower(c.Domain)
		if domain == "" || !validCookieDomain(domain) {
			return nil, false
		}
		if strings.HasPrefix(c.Name, "__Host-") && (!c.Secure || c.Path != "/" || !c.HostOnly) {
			return nil, false
		}
		if strings.HasPrefix(c.Name, "__Secure-") && !c.Secure {
			return nil, false
		}
		if c.Issuer == "" {
			// Legacy rows are inferred from the trusted origin and must be
			// unambiguous exact-host cookies of that origin.
			if !c.HostOnly || domain != trustedHost {
				return nil, false
			}
		} else {
			normalized, _, ok := normalizeOrigin(c.Issuer)
			if !ok || normalized != trustedIssuer {
				return nil, false
			}
		}
		if c.Secure && !strings.HasPrefix(trustedIssuer, "https://") {
			return nil, false
		}
		if !c.Secure && strings.HasPrefix(trustedIssuer, "https://") {
			return nil, false
		}
		if c.Expires != 0 && c.Expires <= now.Unix() {
			continue
		}
		matches := 0
		for _, r := range rules {
			if r.Name != c.Name || r.Path != c.Path {
				continue
			}
			ruleDomain := strings.ToLower(r.Domain)
			if ruleDomain == "" {
				if c.HostOnly && domain == trustedHost {
					matches++
				}
				continue
			}
			if domain != ruleDomain {
				continue
			}
			if c.HostOnly {
				if trustedHost == ruleDomain {
					matches++
				}
				continue
			}
			if trustedHost == ruleDomain || strings.HasSuffix(trustedHost, "."+ruleDomain) {
				matches++
			}
		}
		if matches != 1 {
			return nil, false
		}
		c.Issuer = trustedIssuer
		c.Domain = domain
		key := cookieKey{issuer: trustedIssuer, domain: domain, path: c.Path, name: c.Name}
		if seen[key] {
			return nil, false
		}
		seen[key] = true
		if len(out) >= jarCookieLimit {
			return nil, false
		}
		out = append(out, c)
	}
	for _, r := range rules {
		if !r.Required {
			continue
		}
		if !cookiesSatisfyRule(out, r, trustedIssuer) {
			return nil, false
		}
	}
	return out, true
}

// admitStoredCookies is the compatibility wrapper of admitStoredCookiesAt for
// callers without a configured origin. It validates through the wrapper only
// for tests and chooses the origin from the cookie issuer or exact host.
func admitStoredCookies(policy *Policy, cookies []store.Cookie, now time.Time, legacyFlag ...bool) ([]store.Cookie, bool) {
	if policy == nil {
		return cookies, true
	}
	if len(cookieRulesOf(policy)) == 0 {
		legacy := len(legacyFlag) > 0 && legacyFlag[0]
		if legacy {
			return cookies, true
		}
		if len(cookies) > 0 {
			return nil, false
		}
		return []store.Cookie{}, true
	}
	origin := ""
	for _, c := range cookies {
		if c.Issuer != "" {
			if normalized, _, ok := normalizeOrigin(c.Issuer); ok {
				origin = normalized
			}
			break
		}
		if c.HostOnly && c.Domain != "" {
			origin = "https://" + strings.ToLower(c.Domain)
			break
		}
	}
	legacy := len(legacyFlag) > 0 && legacyFlag[0]
	return admitStoredCookiesAt(origin, policy, cookies, now, legacy)
}

// cookiesSatisfyRule reports whether accepted cookies hold a live cookie that
// fulfils r for the row's trusted issuer.
func cookiesSatisfyRule(cookies []store.Cookie, r CookieRule, issuer string) bool {
	ruleDomain := strings.ToLower(r.Domain)
	_, issuerHost, ok := normalizeOrigin(issuer)
	if !ok {
		return false
	}
	for _, c := range cookies {
		if c.Name != r.Name || c.Path != r.Path {
			continue
		}
		if ruleDomain == "" {
			if c.HostOnly && c.Domain == issuerHost {
				return true
			}
			continue
		}
		if c.Domain == ruleDomain {
			return true
		}
	}
	return false
}

// promoteCookies selects the attempt jar's cookies that may join the published
// session: only cookies issued by the portal's exact origin and allowed by the
// declared rules (or exact-host cookies for the bare fixture). Every required
// declared rule must be present and required Secure attributes are validated;
// intermediate issuer cookies stay behind in the attempt.
func promoteCookies(origin string, policy *Policy, cookies []store.Cookie, now time.Time, legacyFlag ...bool) ([]store.Cookie, bool) {
	issuer, host, ok := normalizeOrigin(origin)
	if !ok {
		return nil, false
	}
	rules := cookieRulesOf(policy)
	legacy := len(legacyFlag) > 0 && legacyFlag[0] && len(rules) == 0
	for i := range rules {
		rules[i].Domain = strings.ToLower(rules[i].Domain)
	}
	scope := &jarScope{issuer: issuer, host: host, rules: rules, legacy: legacy}
	out := make([]store.Cookie, 0, len(cookies))
	for _, c := range cookies {
		if c.Issuer != issuer {
			continue
		}
		if !validCookieName(c.Name) || len(c.Name)+len(c.Value) > jarCookieBytes {
			continue
		}
		if strings.HasPrefix(c.Name, "__Host-") && (!c.Secure || c.Path != "/" || !c.HostOnly) {
			continue
		}
		if strings.HasPrefix(c.Name, "__Secure-") && !c.Secure {
			continue
		}
		if c.Expires != 0 && c.Expires <= now.Unix() {
			continue
		}
		if len(rules) > 0 && strings.HasPrefix(issuer, "https://") && !c.Secure &&
			scope.allows(c.Name, strings.ToLower(c.Domain), c.HostOnly, c.Path) {
			if !scope.upgrades(c.Name, strings.ToLower(c.Domain), c.HostOnly, c.Path) {
				return nil, false
			}
			c.Secure = true
		}
		if !scope.allows(c.Name, strings.ToLower(c.Domain), c.HostOnly, c.Path) {
			continue
		}
		if len(out) >= jarCookieLimit {
			return nil, false
		}
		out = append(out, c)
	}
	for _, r := range rules {
		if !r.Required {
			continue
		}
		if !cookiesSatisfyRule(out, r, issuer) {
			return nil, false
		}
	}
	return out, true
}

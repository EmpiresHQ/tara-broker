package dokobit

import (
	"errors"
	"net/url"
	"strings"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// The observed hosted-return variant and its bounds.
const (
	hostedReturnMintMethod   = "POST"
	hostedReturnMintPath     = "/api/dokobit-session/redirect"
	hostedReturnSPAPath      = "/login/dokobit/redirect"
	hostedReturnProviderHost = "id.dokobit.com"
	maxRedirectURIBytes      = 4096
)

// Fixed reasons for refusing the hosted-return candidate. Every message is
// written here: no token, state, URL, personal code or portal text stands in
// one.
var (
	errRedirectStateMissing          = errors.New("dokobit: hosted return has no state")
	errRedirectStateMismatch         = errors.New("dokobit: hosted return state does not match")
	errRedirectStateUsed             = errors.New("dokobit: hosted return state was already used")
	errRedirectStateEntropy          = errors.New("dokobit: could not create a hosted return state")
	errHostedReturnCandidate         = errors.New("dokobit: hosted return candidate is malformed")
	errHostedReturnProvider          = errors.New("dokobit: hosted return candidate does not carry an id.dokobit.com URL")
	errHostedReturnNoJar             = errors.New("dokobit: hosted return candidate has no pre-auth jar")
	errHostedReturnMethodUnsupported = errors.New("dokobit: hosted return method is not verified for this tenant")
	errHostedReturnDestination       = errors.New("dokobit: hosted return destination is not the exact approved landing")
	errHostedReturnPortalOnly        = errors.New("dokobit: hosted return lands only on the portal SPA")
	errHostedReturnNoBridge          = errors.New("dokobit: hosted return has no documented broker-compatible bridge")
)

// hostedReturnCandidate is the observed hosted-return variant of the portal's
// Dokobit mint: POST /api/dokobit-session/redirect on the portal with a fresh
// state answers with a provider URL on id.dokobit.com, and the browser is
// expected to land on the portal SPA at /login/dokobit/redirect.
type hostedReturnCandidate struct {
	PortalOrigin string
	HTTPMethod   string
	Path         string
	State        string
	ProviderURL  string
	Destination  string
	AuthMethod   authn.Method
	PreAuthJar   bool
	Bridge       string
}

// redirectState binds one hosted return to the fresh state minted for it. It
// is one-use: a mismatched state is refused without consuming the state, and
// the exact state is accepted once.
type redirectState struct {
	value string
	used  bool
}

// newRedirectState makes one fresh opaque state for one hosted-return attempt.
func newRedirectState() (*redirectState, error) {
	value, err := freshState()
	if err != nil || !validOpaque(value) {
		return nil, errRedirectStateEntropy
	}
	return &redirectState{value: value}, nil
}

func (s *redirectState) state() string {
	if s == nil {
		return ""
	}
	return s.value
}

// accept checks one returned state against the fresh one. A mismatch leaves
// the state pending so only the exact state can consume it; the exact state is
// accepted once and every replay is refused.
func (s *redirectState) accept(got string) error {
	if s == nil {
		return errRedirectStateMismatch
	}
	if s.used {
		return errRedirectStateUsed
	}
	if !validOpaque(s.value) || !validOpaque(got) || got != s.value {
		return errRedirectStateMismatch
	}
	s.used = true
	return nil
}

// validateHostedReturn checks the observed hosted-return candidate in full.
// Every argument is checked before any use, and the only destination T1
// measured - the portal SPA - is refused: the broker cannot intercept a portal
// callback, and no broker-compatible return bridge is documented for this
// tenant.
func validateHostedReturn(c hostedReturnCandidate) error {
	portalOrigin, ok := canonicalFrameOrigin(c.PortalOrigin)
	if !ok {
		return errHostedReturnCandidate
	}
	if c.HTTPMethod != hostedReturnMintMethod || c.Path != hostedReturnMintPath {
		return errHostedReturnCandidate
	}
	if !validHostedReturnProviderURL(c.ProviderURL) {
		return errHostedReturnProvider
	}
	if !c.PreAuthJar {
		return errHostedReturnNoJar
	}
	if c.AuthMethod != authn.MethodSmartIDCode {
		return errHostedReturnMethodUnsupported
	}
	if !validOpaque(c.State) {
		return errRedirectStateMissing
	}

	portalURL, err := url.Parse(portalOrigin)
	if err != nil {
		return errHostedReturnCandidate
	}
	target, ok := resolveHostedReturnDestination(portalURL, c.Destination)
	if !ok {
		return errHostedReturnDestination
	}
	if !strings.EqualFold(target.Hostname(), portalURL.Hostname()) {
		if len(c.Bridge) > maxRouteKeyBytes || !validRouteKey(c.Bridge) ||
			!redirectBridgeDocumented(c.AuthMethod) {
			return errHostedReturnNoBridge
		}
		return errHostedReturnDestination
	}
	if target.Path != hostedReturnSPAPath || target.RawPath != "" {
		return errHostedReturnDestination
	}
	query, err := url.ParseQuery(target.RawQuery)
	if err != nil || len(query) != 2 {
		return errHostedReturnDestination
	}
	tokens, states := query["session_token"], query["state"]
	if len(tokens) != 1 || len(states) != 1 {
		return errHostedReturnDestination
	}
	if !validOpaque(tokens[0]) || !validOpaque(states[0]) {
		return errHostedReturnDestination
	}
	if states[0] != c.State {
		return errRedirectStateMismatch
	}
	return errHostedReturnPortalOnly
}

// validHostedReturnProviderURL accepts only an exact https id.dokobit.com URL
// without credentials, fragment or query.
func validHostedReturnProviderURL(raw string) bool {
	if !validRedirectURI(raw) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil {
		return false
	}
	if !strings.EqualFold(u.Hostname(), hostedReturnProviderHost) {
		return false
	}
	if port := u.Port(); port != "" && port != "443" {
		return false
	}
	if u.Fragment != "" || u.RawFragment != "" || strings.Contains(raw, "#") {
		return false
	}
	if u.RawQuery != "" || u.ForceQuery {
		return false
	}
	if !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		return false
	}
	return !strings.ContainsAny(u.Path, `\`)
}

// resolveHostedReturnDestination resolves an absolute or portal-relative
// destination and checks its origin, port and fragment. It does not accept a
// non-https destination, credentials or a malformed URL.
func resolveHostedReturnDestination(portalURL *url.URL, raw string) (*url.URL, bool) {
	if !validRedirectURI(raw) {
		return nil, false
	}
	ref, err := url.Parse(raw)
	if err != nil || ref.Opaque != "" || ref.User != nil {
		return nil, false
	}
	if ref.Fragment != "" || ref.RawFragment != "" || strings.Contains(raw, "#") {
		return nil, false
	}
	var target *url.URL
	if ref.IsAbs() {
		if ref.Scheme != "https" {
			return nil, false
		}
		target = ref
	} else {
		target = portalURL.ResolveReference(ref)
	}
	if target.Scheme != "https" || target.Opaque != "" || target.User != nil ||
		target.Hostname() == "" || target.Fragment != "" || target.RawFragment != "" {
		return nil, false
	}
	if port := target.Port(); port != "" && port != "443" {
		return nil, false
	}
	return target, true
}

// validRedirectURI bounds a raw URI and refuses controls, spaces and
// non-ASCII bytes.
func validRedirectURI(raw string) bool {
	if raw == "" || len(raw) > maxRedirectURIBytes || strings.TrimSpace(raw) != raw {
		return false
	}
	if strings.ContainsRune(raw, '\\') {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= 0x20 || raw[i] >= 0x7f {
			return false
		}
	}
	return true
}

// redirectBridgeDocumented reports whether T1 documented a broker-compatible
// hosted-return bridge for a method. None is documented for this tenant: the
// observed hosted return lands only on the portal SPA, so every method stays
// false until a measured bridge is added here.
func redirectBridgeDocumented(m authn.Method) bool {
	switch m {
	case authn.MethodSmartIDCode, authn.MethodSmartIDQR, authn.MethodMobileID, authn.MethodIDCard:
		return false
	}
	return false
}

// hostedReturnOffer is the gate for a hosted-return offer. T1 proved no
// broker-compatible return for this tenant, so validation refuses every
// candidate and no offer is produced; the redirect surface stays absent.
func hostedReturnOffer(key string, c hostedReturnCandidate) (authn.Offer, bool) {
	if key == "" {
		return authn.Offer{}, false
	}
	if err := validateHostedReturn(c); err != nil {
		return authn.Offer{}, false
	}
	return authn.Offer{}, false
}

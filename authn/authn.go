// Package authn declares the values a login is made of: the ways a person can
// authenticate (Method), what must be asked of them (InputKind), what the
// broker shows them (Surface), the offers a provider lists for a portal
// binding, the routes an attempt may use, and the proof a provider returns at
// the end of an attempt. The package holds no transport, no clock, no state
// and no goroutines: every value here is data, and every check is pure. See
// docs/plan/contracts.md section 6.
package authn

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// A Method is one way of authenticating: a closed set of the four names below
// and nothing else.
type Method string

const (
	MethodSmartIDQR   Method = "smartid-qr"
	MethodSmartIDCode Method = "smartid-code"
	MethodMobileID    Method = "mobile-id"
	MethodIDCard      Method = "id-card"
)

// An InputKind names the values the broker must collect before an attempt can
// run: a closed set of the four names below.
type InputKind string

const (
	InputNone         InputKind = "none"
	InputPersonalCode InputKind = "personal-code"
	InputPhoneAndCode InputKind = "phone-and-code"
	InputWidget       InputKind = "widget"
)

// A Surface names what a person sees during an attempt: a closed set of the
// six names below.
type Surface string

const (
	SurfaceQRLink   Surface = "qr-link"
	SurfaceQRPNG    Surface = "qr-png"
	SurfaceCompare  Surface = "compare"
	SurfaceWidget   Surface = "widget"
	SurfaceRedirect Surface = "redirect"
	SurfaceNone     Surface = "none"
)

// A ProofKind selects the payload of a Proof. The zero value is no kind, so a
// Proof that was never filled in cannot pass as one.
type ProofKind uint8

const (
	// Landed proves that the browser came back to the portal itself; the
	// landing is verified by the broker, so the value carries no payload.
	Landed ProofKind = iota + 1
	// SessionInJar proves the session by a cookie in the attempt jar and
	// carries no payload of its own.
	SessionInJar
	// ReturnToken carries one opaque token the portal handed back.
	ReturnToken
	// RedirectResult carries the token and the state that was sent out.
	RedirectResult
)

// A Start is what the binding's Prepare hands the provider: an approved
// landing URL, an optional session token for a link that must be refreshed,
// and an optional state to carry through a redirect.
type Start struct {
	Redirect, SessionToken, State string
}

// A Proof is what a provider returns when its Run ends. No proof is a
// published session: the broker proves the session on the portal before it
// saves anything.
type Proof struct {
	Kind               ProofKind
	ReturnToken, State string
}

// An Input holds the contact values a stored push may send. They are personal
// data: never log or echo this type.
type Input struct {
	IDCode, Phone string
}

// A Prompt is one instruction to show a person while an attempt runs. A
// Prompt must not carry both a link and a picture: each surface has its own
// field.
type Prompt struct {
	Surface     Surface
	DeviceLink  string
	PNGDataURI  string
	ControlCode string
	FrameUntil  time.Time
	Verifying   bool
}

// A Request is one pre-authentication HTTP request a provider asks the broker
// to make: Route names a declared provider route, and URL must sit on exactly
// the origin that rule declares.
type Request struct {
	Route    string
	URL      string
	PathArgs map[string]string
	Query    url.Values
	Header   map[string]string
	Body     []byte
	Follow   bool
}

// A Reply is what a Request came back with, after the broker's limits.
type Reply struct {
	Status   int
	URL      string
	Location string
	Body     []byte
}

// A BrowserLaunch describes an approved browser interaction for one attempt.
type BrowserLaunch struct {
	Origin, Path, SessionToken, State, Challenge string
	Method                                       Method
	Until                                        time.Time
}

// A BrowserResult is what the browser hands back for a launch.
type BrowserResult struct {
	Challenge, ReturnToken, State string
}

// A WebEIDToken is an unverified Web eID signature proof. The certificate is
// unverified until the portal itself accepts the proof.
type WebEIDToken struct {
	UnverifiedCertificate string `json:"unverifiedCertificate"`
	Algorithm             string `json:"algorithm"`
	Signature             string `json:"signature"`
	Format                string `json:"format"`
	AppVersion            string `json:"appVersion"`
}

// PortalIO is the same-origin face of one attempt: JSON takes a declared
// portal route key, an input value (nil for no body) and a pointer to decode
// the answer into. A nil output asks for status only: the request is sent, a
// 2xx answer is required, the body is discarded within the small JSON limit
// and nothing is decoded.
type PortalIO interface {
	JSON(context.Context, string, any, any) error
}

// A Runtime is the whole world of one attempt, handed to a provider's Run:
// the portal calls, the clock, the wait, the inputs, the prompts, the browser
// and the card proof.
type Runtime interface {
	PortalIO
	Now() time.Time
	Wait(context.Context, time.Duration) error
	Inputs(context.Context) (Input, error)
	Show(Prompt) error
	Browser(context.Context, BrowserLaunch) (BrowserResult, error)
	Request(context.Context, Request) (Reply, error)
	CardProof(context.Context, string) (WebEIDToken, error)
}

// A Binding ties one portal to one provider: which methods the portal allows,
// the routes an attempt may use, and the preparation and finalization that
// run around the provider. A zero MaxAge adds no upper bound of its own.
type Binding struct {
	Key            string
	Provider       Provider
	Allowed        []Method
	Routes         []Route
	ProviderRoutes []OriginRule
	Prepare        func(context.Context, PortalIO, Offer) (Start, error)
	Finalize       func(context.Context, PortalIO, Proof) error
	MaxAge         time.Duration
}

// A Route is one declared pre-authentication operation: an exact path, a
// closed method, and the key the attempt runtime addresses it by.
type Route struct {
	Key, Method, Path string
	// HTML declares a provider GET route, or one of the approved TARA POST
	// page routes, whose reply is a page within the HTML limit.
	HTML bool
	// Require200 accepts only exactly HTTP 200 for this route. Other routes
	// keep accepting any 2xx answer.
	Require200 bool
}

// An OriginRule approves one provider origin: the keyed routes it may be
// called on, and whether GET chains may follow redirects there.
type OriginRule struct {
	Origin string
	Routes []Route
	// AllowRedirectGET permits a bounded GET redirect chain on exactly this
	// origin.
	AllowRedirectGET bool
}

// ValidateBinding checks a binding and the origin of the portal it belongs
// to: the binding, its provider, the allowed subset of methods, duplicates,
// the origins with their effective ports, the route paths and the disjointness
// of all request keys. The portal may narrow what the provider can do, never
// add to it: every allowed method must be offered, while a provider may list
// methods this portal leaves unused, and no chooser may reach outside the
// allowed subset. It is pure: it makes no request and runs no attempt.
// An error never echoes a declared value back.
func ValidateBinding(b Binding, portalOrigin string) error {
	if b.Key == "" {
		return errors.New("authn: binding without a key")
	}
	if b.Provider == nil {
		return errors.New("authn: binding without a provider")
	}
	if b.Provider.ID() == "" {
		return errors.New("authn: provider without an ID")
	}
	if b.Prepare == nil {
		return errors.New("authn: binding without Prepare")
	}
	if b.Finalize == nil {
		return errors.New("authn: binding without Finalize")
	}
	if b.MaxAge < 0 {
		return errors.New("authn: negative MaxAge")
	}
	if err := validMethods(b.Allowed); err != nil {
		return err
	}

	portal, err := canonicalOrigin(portalOrigin)
	if err != nil {
		return err
	}

	keys := make(map[string]bool)
	for _, r := range b.Routes {
		if err := validateRoute(r, false, ""); err != nil {
			return err
		}
		if keys[r.Key] {
			return errors.New("authn: duplicate route key")
		}
		keys[r.Key] = true
	}

	ruleOrigins := make(map[string]bool)
	for _, rule := range b.ProviderRoutes {
		origin, err := canonicalOrigin(rule.Origin)
		if err != nil {
			return err
		}
		if origin == portal {
			return errors.New("authn: provider rule on the portal origin")
		}
		if ruleOrigins[origin] {
			return errors.New("authn: duplicate provider origin")
		}
		ruleOrigins[origin] = true
		for _, r := range rule.Routes {
			if err := validateRoute(r, true, origin); err != nil {
				return err
			}
			// Request keys share one namespace across the portal routes and
			// every provider rule: one key must name exactly one route.
			if keys[r.Key] {
				return errors.New("authn: duplicate route key")
			}
			keys[r.Key] = true
		}
	}

	offers := b.Provider.Offers()
	if err := validateOffers(offers); err != nil {
		return err
	}
	for _, o := range offers {
		if o.Binding != b.Key {
			return errors.New("authn: offer of another binding")
		}
		if o.Provider != b.Provider.ID() {
			return errors.New("authn: offer of another provider")
		}
		for _, c := range o.Choices {
			if !methodAllowed(b.Allowed, c) {
				return errors.New("authn: chooser lists a method outside the allowed subset")
			}
		}
	}
	// Allowed is a subset of the provider's capabilities: a method the
	// provider never offers is a capability the portal invented. The other
	// direction - a provider method the portal does not allow - is legal: the
	// binding narrows, the broker intersects.
	for _, m := range b.Allowed {
		offered := false
		for _, o := range offers {
			if o.Method == m {
				offered = true
				break
			}
		}
		if !offered {
			return errors.New("authn: the portal allows a method the provider does not offer")
		}
	}
	return nil
}

// validMethods checks a binding's allowed list: closed variants, no
// duplicates, and at least one method.
func validMethods(allowed []Method) error {
	if len(allowed) == 0 {
		return errors.New("authn: binding allows no method")
	}
	seen := make(map[Method]bool, len(allowed))
	for _, m := range allowed {
		if !validMethod(m) {
			return errors.New("authn: allowed value is no method variant")
		}
		if seen[m] {
			return errors.New("authn: duplicate allowed method")
		}
		seen[m] = true
	}
	return nil
}

func methodAllowed(allowed []Method, m Method) bool {
	for _, a := range allowed {
		if a == m {
			return true
		}
	}
	return false
}

func validMethod(m Method) bool {
	switch m {
	case MethodSmartIDQR, MethodSmartIDCode, MethodMobileID, MethodIDCard:
		return true
	}
	return false
}

func validInput(in InputKind) bool {
	switch in {
	case InputNone, InputPersonalCode, InputPhoneAndCode, InputWidget:
		return true
	}
	return false
}

func validSurface(s Surface) bool {
	switch s {
	case SurfaceQRLink, SurfaceQRPNG, SurfaceCompare, SurfaceWidget, SurfaceRedirect, SurfaceNone:
		return true
	}
	return false
}

// validateRoute checks one declared route: a key, a closed HTTP method and an
// exact path or templated path. A path addresses one operation on the rule's
// own origin: it carries no query and no fragment, no traversal, and only
// characters an origin-joined reference may hold. A `{name}` template may
// stand as one whole segment; the runtime substitutes one argument into it.
func validateRoute(r Route, provider bool, origin string) error {
	if r.Key == "" {
		return errors.New("authn: route without a key")
	}
	switch r.Method {
	case "GET", "POST", "PUT":
	default:
		return errors.New("authn: route method must be GET, POST or PUT")
	}
	switch {
	case !strings.HasPrefix(r.Path, "/"):
		return errors.New("authn: route path must start with /")
	case strings.HasPrefix(r.Path, "//"):
		return errors.New("authn: route path must not start with //")
	case strings.ContainsAny(r.Path, "?#"):
		return errors.New("authn: route path must be an exact path")
	case !provider && strings.ContainsAny(r.Path, "{}"):
		return errors.New("authn: route path must be an exact path")
	}
	if r.HTML {
		if !provider {
			return errors.New("authn: only a provider route may declare an HTML reply")
		}
		switch r.Method {
		case "GET":
		case "POST":
			if !approvedTARAHTMLPostRoute(origin, r) {
				return errors.New("authn: an HTML POST route must be an approved TARA route")
			}
		default:
			return errors.New("authn: an HTML route must be a GET or POST route")
		}
	}
	return validateRoutePath(r.Path)
}

// approvedTARAHTMLPostRoute reports whether r is one of the three TARA POST
// operations whose reply is an HTML page.
func approvedTARAHTMLPostRoute(origin string, r Route) bool {
	if origin != "https://tara.ria.ee" {
		return false
	}
	switch r.Key {
	case "qr-init":
		return r.Path == "/auth/sid/qr-code/init"
	case "mid-init":
		return r.Path == "/auth/mid/init"
	case "accept":
		return r.Path == "/auth/accept"
	}
	return false
}

// wholeRouteArg reports whether seg is exactly "{name}" with a non-empty name
// that carries no braces, and returns that name.
func wholeRouteArg(seg string) (name string, ok bool) {
	if len(seg) < 3 || seg[0] != '{' || seg[len(seg)-1] != '}' {
		return "", false
	}
	name = seg[1 : len(seg)-1]
	if name == "" || strings.ContainsAny(name, "{}") {
		return "", false
	}
	return name, true
}

// validateRoutePath checks the declared path as URI syntax: every segment is
// a plain path segment - no "." or "..", no control characters, no spaces and
// no non-ASCII byte that a URI would have to carry percent-encoded - and each
// segment unescapes once without error, without becoming a dot segment and
// without introducing a slash. Nothing here is normalized away: a route is the
// exact path an attempt sends, so a path that would change meaning in transit
// is rejected as declared.
func validateRoutePath(path string) error {
	seen := make(map[string]bool)
	for _, segment := range strings.Split(path, "/") {
		if strings.ContainsAny(segment, "{}") {
			name, ok := wholeRouteArg(segment)
			if !ok {
				return errors.New("authn: route path argument is not a whole segment")
			}
			if seen[name] {
				return errors.New("authn: route path repeats a path argument")
			}
			seen[name] = true
			continue
		}
		if segment == "." || segment == ".." {
			return errors.New("authn: route path must not contain traversal")
		}
		for i := 0; i < len(segment); i++ {
			if segment[i] == '%' {
				continue
			}
			if !isPathChar(segment[i]) {
				return errors.New("authn: route path carries a character a URI path cannot hold")
			}
		}
		decoded, err := url.PathUnescape(segment)
		if err != nil {
			return errors.New("authn: route path carries a malformed escape")
		}
		if decoded == "." || decoded == ".." {
			return errors.New("authn: route path must not contain traversal")
		}
		if strings.Contains(decoded, "/") {
			return errors.New("authn: route path must not contain an escaped slash")
		}
	}
	return nil
}

// isPathChar reports whether c may stand unescaped in a URI path segment
// (RFC 3986 pchar): letters, digits, the marks, the sub-delimiters, ":" and
// "@". Everything else - control bytes, NUL, space, quotes, angle brackets,
// backslash, caret, backtick, braces, pipe and every non-ASCII byte - is out.
func isPathChar(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		return true
	}
	return strings.IndexByte("-._~!$&'()*+,;=:@", c) >= 0
}

// canonicalOrigin checks that raw names an origin alone: the https scheme, a
// host, and at most the effective port of that scheme. The canonical form
// drops the default port, so "https://host" and "https://host:443" are one
// origin and cannot hide from a duplicate check. An error never echoes raw.
func canonicalOrigin(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("authn: empty origin")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("authn: origin does not parse")
	}
	if u.Scheme != "https" {
		return "", errors.New("authn: origin scheme must be https")
	}
	if u.User != nil {
		return "", errors.New("authn: origin carries userinfo")
	}
	host := u.Hostname()
	if host == "" {
		return "", errors.New("authn: origin has no host")
	}
	// The path must be absent, not merely empty of a name: "https://host/" is
	// a URL with a path, and an origin is a host on its own.
	if u.Path != "" {
		return "", errors.New("authn: origin has a path")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", errors.New("authn: origin has a query")
	}
	if u.Fragment != "" || u.RawFragment != "" || strings.Contains(raw, "#") {
		return "", errors.New("authn: origin has a fragment")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", errors.New("authn: origin port does not parse")
		}
		// 443 is the effective port of https and may be written out; no other
		// port is declared here.
		if n != 443 {
			return "", errors.New("authn: origin port is not the effective port of its scheme")
		}
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return "https://" + strings.ToLower(host), nil
}

// ValidateProof checks that a proof carries exactly the payload its kind
// declares. The empty proof, a payload no kind uses, a payload a kind requires
// that is missing, and an unknown kind are all rejected. An error never
// repeats a token or a state.
func ValidateProof(p Proof) error {
	switch p.Kind {
	case Landed, SessionInJar:
		// Both prove their fact outside the value; neither may carry a
		// competing token or state along.
		if p.ReturnToken != "" || p.State != "" {
			return errors.New("authn: this proof kind carries no payload")
		}
	case ReturnToken:
		// One opaque token, and no state: with a state this would be a
		// RedirectResult.
		if p.ReturnToken == "" {
			return errors.New("authn: return token proof without its token")
		}
		if p.State != "" {
			return errors.New("authn: return token proof carries a competing state")
		}
	case RedirectResult:
		if p.ReturnToken == "" {
			return errors.New("authn: redirect result without its token")
		}
		if p.State == "" {
			return errors.New("authn: redirect result without its state")
		}
	default:
		return errors.New("authn: unknown proof kind")
	}
	return nil
}

package tara

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/internal/loginqr"
)

// The decoded body bounds of one attempt (contracts section 6): HTML pages,
// the small authentication JSON, frame JSON and PNG images.
const (
	loginHTMLBodyLimit      = 1 << 20
	loginSmallJSONBodyLimit = 64 << 10
	loginFrameJSONBodyLimit = 256 << 10
	loginPNGBodyLimit       = 128 << 10

	// loginFirstHopRetryWait is how long the runtime waits before repeating
	// an attempt's first request that answered 403 with an HTML page.
	loginFirstHopRetryWait = time.Second
)

// The fixed failures of the attempt runtime. Every message is written here:
// no URL, body, token or cookie ever stands in one.
var (
	errLoginRuntimeArgs      = errors.New("login runtime: invalid configuration")
	errLoginRuntimeContext   = errors.New("login runtime: operation without a context")
	errLoginRuntimeOver      = errors.New("login runtime: the attempt is over")
	errLoginRuntimeExpired   = errors.New("login runtime: the attempt deadline passed")
	errLoginRuntimeKey       = errors.New("login runtime: unknown route key")
	errLoginRuntimeURL       = errors.New("login runtime: url is not on a declared origin")
	errLoginRuntimeRoute     = errors.New("login runtime: url does not match the declared route")
	errLoginRuntimeRedirects = errors.New("login runtime: too many redirects")
	errLoginRuntimeBody      = errors.New("login runtime: response body too large")
	errLoginRuntimeEncoding  = errors.New("login runtime: unsupported content encoding")
	errLoginRuntimeImage     = errors.New("login runtime: unsupported image type")
	errLoginRuntimeStatus    = errors.New("login runtime: unexpected answer status")
	errLoginRuntimeBlocked   = errors.New("login runtime: the portal's firewall refused the request")
	errLoginRuntimeDecode    = errors.New("login runtime: could not read the answer")
	errLoginRuntimeSecret    = errors.New("login runtime: answer carried a protected value")
	errLoginRuntimeRequest   = errors.New("login runtime: could not build the request")
	errLoginRuntimeTransport = errors.New("login runtime: the request failed")
	errLoginRuntimePrompt    = errors.New("login runtime: invalid prompt")
	errLoginRuntimeAuth      = errors.New("login runtime: the login is not authorized")
	errLoginRuntimeNoCard    = errors.New("login runtime: card proof is not available")
	// errLoginRuntimeLateLanding is the expiry seen after a portal answer
	// arrived too late: the chain was already home, so the fixed completion
	// failure is the one the view shows.
	errLoginRuntimeLateLanding = errors.New("login runtime: the portal answered after the deadline")
)

// loginRuntimeConfig is what one attempt hands the runtime transport: the
// attempt's jar and clock, the portal origin and the declared portal and
// issuer routes of the selected binding. FrameRoutes names the route keys whose
// replies are QR frames and therefore carry the 256 KiB frame allowance.
type loginRuntimeConfig struct {
	Clock          Clock
	Logger         *slog.Logger // receives the one block warning line; nil discards it
	Service        string       // service name for the block warning line
	Jar            *Jar
	Transport      http.RoundTripper
	AllowInsecure  bool
	PortalOrigin   string
	Routes         []authn.Route      // portal routes, addressed by JSON
	ProviderRoutes []authn.OriginRule // issuer origins and keyed routes, addressed by Request
	FrameRoutes    []string           // route keys whose replies are frames (256 KiB)
	// AllowHTTPLanding permits the one measured fines/SMIT plain http landing
	// redirect back to the portal root. It is off by default.
	AllowHTTPLanding bool
	// Inputs pins the owner push inputs of a stored push, if any.
	Inputs *loginPushInputs
	// Recheck verifies a guarded agent attempt's live authorization right
	// before personal inputs are transmitted.
	Recheck func(context.Context) error
	// Browser is the attempt's browser controller, nil when it has none.
	Browser *browserController
	// BrowserOrigins are the separately approved browser integration origins.
	BrowserOrigins []string
	// Show receives every accepted prompt of the attempt. It is required when
	// a provider shows a prompt to the person.
	Show func(authn.Prompt) error
	// Card is the local signer adapter, CardOrigin the pinned issuer origin,
	// CardAllowed whether this attempt selected an eligible local card and
	// BeforeCard the generation and deadline recheck before signing.
	Card        CardSigner
	CardOrigin  string
	CardAllowed bool
	BeforeCard  func(context.Context) error
	// OriginAliases map a declared issuer origin to the transport origin used
	// for it. It is the test-only base override (TARABase and GovSSOHost);
	// production runs with no alias at all.
	OriginAliases map[string]string
	// Landing is the portal's declared landing secret rule and ConstantHeaders
	// its declared fixed portal-origin headers. Both apply only to the portal
	// origin, never to an issuer or a redirect to it.
	Landing         LandingRule
	ConstantHeaders []ConstantHeader
	// CSRF is the portal's declared CSRF cookie and header names. The value is
	// protected throughout the attempt; the header is reserved but never added
	// to login requests.
	CSRF     CSRFPolicy
	Deadline time.Time // zero means now + LoginTimeout
}

// issuerRoute is one keyed operation of a provider origin rule.
type issuerRoute struct {
	origin string
	route  authn.Route
}

// issuerRule is one approved provider origin of the binding and whether GET
// redirect chains may travel on it.
type issuerRule struct {
	origin           string
	allowRedirectGET bool
}

// authorizedTarget is one redirect target the runtime itself approved. The
// raw Location form and the upgraded https form of an http landing redirect
// point at the same record, which may be used once.
type authorizedTarget struct {
	target *url.URL
}

// loginRuntime is the transport of one login attempt (contracts section 6): it
// sends the attempt's declared portal (JSON) and issuer (Request) operations
// over the attempt jar, on exact origins only, with bounded GET redirects and
// bounded decoded bodies, and it owns the attempt's cancelling scope: Close
// cancels the runtime context and joins the injected-clock deadline watcher.
type loginRuntime struct {
	clock            Clock
	logger           *slog.Logger
	service          string
	jar              *Jar
	transport        http.RoundTripper
	allowInsecure    bool
	allowHTTPLanding bool
	httpc            *http.Client

	portalOrigin    string
	portal          map[string]authn.Route      // portal keys only
	issuer          map[string]issuerRoute      // issuer keys only; disjoint from portal
	rules           map[string]issuerRule       // canonical issuer origin -> rule
	frame           map[string]bool             // route keys whose replies are frames
	require200      map[string]bool             // route keys that accept only HTTP 200
	inputs          *loginPushInputs            // pinned owner push inputs, nil when none
	inputsSeen      atomic.Bool                 // Inputs has handed personal data once
	recheck         func(context.Context) error // guarded attempt authorization recheck
	browser         *browserController          // one browser controller per attempt
	browserOrigins  map[string]bool             // separately approved browser integration origins
	show            func(authn.Prompt) error
	landingPath     string
	landingQuery    string
	landingHeader   string
	constantHeaders []ConstantHeader
	csrfCookie      string
	csrfHeader      string
	card            CardSigner                  // local signer adapter, nil when none
	cardOrigin      string                      // origin pinned by the selected card adapter; TARA for GovSSO
	cardAllowed     bool                        // selected offer/source may use the local card
	beforeCard      func(context.Context) error // generation and deadline recheck before signing

	aliases        map[string]string // declared issuer origin -> transport origin
	reverseAliases map[string]string // transport origin -> declared issuer origin

	mu            sync.Mutex
	cardUsed      bool                         // one card proof per attempt
	start         string                       // the one approved start URL, "" when none
	redirects     map[string]*authorizedTarget // redirect targets the runtime approved
	portalLanded  bool                         // a successful landing on the portal was observed
	landingSeen   bool                         // the first declared landing path was answered
	landingOK     bool                         // the bound landing value is valid
	landingValue  string                       // the bound landing secret, never exposed
	landingValues map[string]struct{}          // every landing value seen in this attempt
	csrfValues    map[string]struct{}          // every CSRF cookie value seen in this attempt
	unfilterable  bool                         // a seen landing or CSRF value could not be tracked

	// firstRequestSent marks that the attempt's first request went out: only
	// that request is ever repeated after an HTML 403. lastStep and lastStatus
	// are the loggable host and path of the last request and its answer status
	// (0 while no HTTP answer has arrived), for the failure log line.
	firstRequestSent bool
	lastStep         string
	lastStatus       int
	// safeSegments holds the literal segments of the declared static route
	// paths and the known static login-chain paths: only those may appear in a
	// log line; any other path segment, including a segment of the approved
	// start path, is redacted. safePatterns remembers declared templated route
	// paths so a value in a {name} segment is always redacted, even when it
	// happens to equal a literal segment of another route.
	safeSegments map[string]bool
	safePatterns [][]string

	// frameMu serializes prompt publication and frame expiry: the revision
	// tells a stale expiry timer that a newer frame has replaced its own.
	frameMu    sync.Mutex
	frameRev   uint64
	frameUntil time.Time
	frameLive  bool
	frameWG    sync.WaitGroup

	ctx       context.Context
	cancel    context.CancelFunc
	deadline  time.Time
	watchDone chan struct{}
	closed    atomic.Bool
	closeOnce sync.Once
}

var _ authn.PortalIO = (*loginRuntime)(nil)
var _ authn.Runtime = (*loginRuntime)(nil)

// newLoginRuntime builds the transport of one attempt. It validates the
// declaration: the portal origin and every provider origin are exact origins
// (https, or loopback http only under the test override), route keys are
// disjoint between the portal and issuer namespaces, no provider rule stands on
// the portal origin, and every frame key names a declared route. The
// five-minute cancellation timer is registered on the injected clock before the
// runtime is returned; the caller must Close the runtime on every exit of the
// attempt.
func newLoginRuntime(parent context.Context, cfg loginRuntimeConfig) (*loginRuntime, error) {
	if parent == nil || cfg.Clock == nil || cfg.Jar == nil {
		return nil, errLoginRuntimeArgs
	}
	portalOrigin, err := declaredRuntimeOrigin(cfg.PortalOrigin, cfg.AllowInsecure)
	if err != nil {
		return nil, errLoginRuntimeArgs
	}
	if err := validateLandingRule(cfg.Landing); err != nil {
		return nil, errLoginRuntimeArgs
	}
	if err := validateConstantHeaders(cfg.ConstantHeaders, cfg.Landing); err != nil {
		return nil, errLoginRuntimeArgs
	}
	if err := validateCSRFPolicy(Policy{
		CSRF:            cfg.CSRF,
		Landing:         cfg.Landing,
		ConstantHeaders: cfg.ConstantHeaders,
	}); err != nil {
		return nil, errLoginRuntimeArgs
	}
	cfg.Jar.requireExactIssuer()
	if cfg.Card != nil {
		if cfg.CardOrigin == "" {
			return nil, errLoginRuntimeArgs
		}
		if _, err := declaredRuntimeOrigin(cfg.CardOrigin, cfg.AllowInsecure); err != nil {
			return nil, errLoginRuntimeArgs
		}
	}
	rt := &loginRuntime{
		clock:            cfg.Clock,
		logger:           cfg.Logger,
		service:          cfg.Service,
		jar:              cfg.Jar,
		transport:        cfg.Transport,
		allowInsecure:    cfg.AllowInsecure,
		allowHTTPLanding: cfg.AllowHTTPLanding,
		portalOrigin:     portalOrigin,
		portal:           make(map[string]authn.Route),
		issuer:           make(map[string]issuerRoute),
		rules:            make(map[string]issuerRule),
		frame:            make(map[string]bool),
		require200:       make(map[string]bool),
		redirects:        make(map[string]*authorizedTarget),
		safeSegments:     make(map[string]bool),
		safePatterns:     nil,
		browserOrigins:   make(map[string]bool),
		aliases:          make(map[string]string),
		reverseAliases:   make(map[string]string),
		show:             cfg.Show,
		recheck:          cfg.Recheck,
		landingPath:      cfg.Landing.Path,
		landingQuery:     cfg.Landing.Query,
		landingHeader:    cfg.Landing.Header,
		landingValues:    make(map[string]struct{}),
		csrfCookie:       cfg.CSRF.Cookie,
		csrfHeader:       cfg.CSRF.Header,
		csrfValues:       make(map[string]struct{}),
		constantHeaders:  append([]ConstantHeader(nil), cfg.ConstantHeaders...),
		card:             cfg.Card,
		cardOrigin:       cfg.CardOrigin,
		cardAllowed:      cfg.CardAllowed,
		beforeCard:       cfg.BeforeCard,
	}
	// The measured static paths of the login chains the broker walks: the
	// portal login starts, their returns and the GovSSO, SMIT and TARA hops
	// that are not declared provider routes. They are logging metadata only:
	// the runtime logs their literal path segments unredacted and replaces
	// every other path segment with the fixed word "redacted", so a dynamic
	// segment (a token, a ticket, a code) of a redirect or of a service's
	// approved start path never reaches the log. The list is local to each
	// runtime, so no package-level mutable state exists.
	staticLoginPaths := [...]string{
		// Portal login starts.
		"/timur/oauth2/authorization/govsso", // eesti.ee
		"/sso/login",                         // Terviseportaal
		"/autentimisele",                     // hoiatustrahvid
		// Portal returns and landings.
		"/timur/authenticate",
		"/sso/callback",
		"/toolaud/et/",
		"/tagasi",
		// GovSSO and SMIT chain hops.
		"/oauth2/auth",
		"/login/init",
		"/login/taracallback",
		"/consent/init",
		"/oauth/authorize",
		"/login",
		"/login/callback/tara",
		// TARA entry points that are not declared provider routes.
		"/oidc/authorize",
		"/auth/consent",
	}
	for _, path := range staticLoginPaths {
		rt.addSafePathLocked(path)
	}
	if rt.transport == nil {
		rt.transport = http.DefaultTransport
	}
	if cfg.Inputs != nil {
		inputs := *cfg.Inputs
		rt.inputs = &inputs
	}
	rt.browser = cfg.Browser
	for _, raw := range cfg.BrowserOrigins {
		origin, err := declaredRuntimeOrigin(raw, cfg.AllowInsecure)
		if err != nil {
			return nil, errLoginRuntimeArgs
		}
		if rt.browserOrigins[origin] {
			return nil, errLoginRuntimeArgs
		}
		rt.browserOrigins[origin] = true
	}
	for _, r := range cfg.Routes {
		if !validRuntimeRoute(r, false, "") {
			return nil, errLoginRuntimeArgs
		}
		if _, dup := rt.portal[r.Key]; dup {
			return nil, errLoginRuntimeArgs
		}
		rt.portal[r.Key] = r
		if r.Require200 {
			rt.require200[r.Key] = true
		}
		rt.addSafePathLocked(r.Path)
	}
	for _, rule := range cfg.ProviderRoutes {
		origin, err := declaredRuntimeOrigin(rule.Origin, cfg.AllowInsecure)
		if err != nil {
			return nil, errLoginRuntimeArgs
		}
		if origin == portalOrigin {
			return nil, errLoginRuntimeArgs
		}
		if _, dup := rt.rules[origin]; dup {
			return nil, errLoginRuntimeArgs
		}
		rt.rules[origin] = issuerRule{origin: origin, allowRedirectGET: rule.AllowRedirectGET}
		for _, r := range rule.Routes {
			if !validRuntimeRoute(r, true, origin) {
				return nil, errLoginRuntimeArgs
			}
			// The portal and issuer key namespaces are disjoint: one key names
			// exactly one operation on exactly one origin.
			if _, dup := rt.portal[r.Key]; dup {
				return nil, errLoginRuntimeArgs
			}
			if _, dup := rt.issuer[r.Key]; dup {
				return nil, errLoginRuntimeArgs
			}
			rt.issuer[r.Key] = issuerRoute{origin: origin, route: r}
			rt.addSafePathLocked(r.Path)
		}
	}
	for _, key := range cfg.FrameRoutes {
		if key == "" {
			return nil, errLoginRuntimeArgs
		}
		if _, ok := rt.portal[key]; !ok {
			if _, ok := rt.issuer[key]; !ok {
				return nil, errLoginRuntimeArgs
			}
		}
		rt.frame[key] = true
	}
	for declaredRaw, transportRaw := range cfg.OriginAliases {
		declared, err := declaredRuntimeOrigin(declaredRaw, cfg.AllowInsecure)
		if err != nil {
			return nil, errLoginRuntimeArgs
		}
		transport, err := declaredRuntimeOrigin(transportRaw, cfg.AllowInsecure)
		if err != nil || transport == declared || declared == portalOrigin || transport == portalOrigin {
			return nil, errLoginRuntimeArgs
		}
		if _, dup := rt.aliases[declared]; dup {
			return nil, errLoginRuntimeArgs
		}
		if _, dup := rt.reverseAliases[transport]; dup {
			return nil, errLoginRuntimeArgs
		}
		rt.aliases[declared] = transport
		rt.reverseAliases[transport] = declared
	}
	rt.deadline = cfg.Deadline
	if rt.deadline.IsZero() {
		rt.deadline = rt.clock.Now().Add(LoginTimeout)
	}
	rt.httpc = &http.Client{
		Transport:     rt.transport,
		Jar:           rt.jar,
		Timeout:       RequestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	rt.ctx, rt.cancel = context.WithCancel(parent)
	rt.watchDone = make(chan struct{})
	if timer := rt.armDeadlineWatcher(); timer == nil {
		close(rt.watchDone)
	} else {
		go rt.watch(timer)
	}
	return rt, nil
}

// maxDeadlineRegistrations bounds how often the watcher registers its timer
// when the injected clock moves between reading the time and registering the
// wait. A real clock moves by microseconds on every read, so the loop must
// stop after a few attempts with the last registered timer instead of
// re-registering for ever.
const maxDeadlineRegistrations = 4

// armDeadlineWatcher registers the deadline timer on the injected clock before
// the runtime is returned, so no clock advance can slip between reading the
// time and registering the wait. It rechecks the expiry after every
// registration: an advance that happened meanwhile either cancels at once or
// makes it register a new timer from the new instant, so cancellation is never
// postponed past the deadline. Registration is retried at most
// maxDeadlineRegistrations times. It returns nil when the runtime is already
// expired (and has been cancelled).
func (rt *loginRuntime) armDeadlineWatcher() <-chan time.Time {
	var timer <-chan time.Time
	for attempt := 0; attempt < maxDeadlineRegistrations; attempt++ {
		remaining := rt.deadline.Sub(rt.clock.Now())
		if remaining <= 0 {
			rt.cancel()
			return nil
		}
		timer = rt.clock.After(remaining)
		after := rt.clock.Now()
		if !after.Before(rt.deadline) {
			rt.cancel()
			return nil
		}
		if remaining2 := rt.deadline.Sub(after); remaining2 >= remaining {
			return timer
		}
	}
	// The clock kept moving while we registered: keep the last timer, with
	// one final expiry check, and let the per-operation clock checks guard
	// the rest.
	if !rt.clock.Now().Before(rt.deadline) {
		rt.cancel()
		return nil
	}
	return timer
}

// watch cancels the attempt scope when the registered deadline timer fires. It
// ends as soon as the scope is closed either way, so Close can join it.
func (rt *loginRuntime) watch(timer <-chan time.Time) {
	defer close(rt.watchDone)
	select {
	case <-rt.ctx.Done():
	case <-timer:
		rt.cancel()
	}
}

// Close ends the attempt's scope: it marks the runtime closed, cancels its
// context, stops the deadline watcher and waits until the watcher has exited.
// It is safe to call more than once.
func (rt *loginRuntime) Close() {
	if rt == nil {
		return
	}
	rt.closeOnce.Do(func() {
		rt.closed.Store(true)
		if rt.browser != nil {
			rt.browser.retire()
		}
		if rt.cancel != nil {
			rt.cancel()
		}
		// No prompt may register a frame watcher after closed is set and
		// before Wait begins: Show checks closed under frameMu.
		rt.frameMu.Lock()
		rt.frameMu.Unlock()
		rt.frameWG.Wait()
		if rt.watchDone != nil {
			<-rt.watchDone
		}
		rt.clearFrameOnClose()
	})
}

// scope opens the cancelling scope of one runtime operation: a child of both
// the caller's context and the attempt scope, bounded by the per-request
// timeout. The returned close function releases every resource of the scope
// (its timer, its parent hooks and its context) and every caller closes it on
// every exit, error paths included.
func (rt *loginRuntime) scope(ctx context.Context) (context.Context, func(), error) {
	if ctx == nil {
		return nil, nil, errLoginRuntimeContext
	}
	if rt == nil || rt.closed.Load() || rt.ctx == nil {
		return nil, nil, errLoginRuntimeOver
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, errLoginRuntimeOver
	}
	if rt.ctx.Err() != nil || !rt.clock.Now().Before(rt.deadline) {
		return nil, nil, errLoginRuntimeExpired
	}
	base, cancelBase := context.WithCancel(ctx)
	stop := context.AfterFunc(rt.ctx, cancelBase)
	opCtx, cancelTimeout := context.WithTimeout(base, RequestTimeout)
	close := func() {
		cancelTimeout()
		stop()
		cancelBase()
	}
	return opCtx, close, nil
}

// approveStart records the start URL the binding's Prepare handed the provider:
// the one unkeyed URL the attempt may open besides the redirect targets the
// runtime itself authorised. The start must sit on an approved origin and is
// never upgraded from http.
func (rt *loginRuntime) approveStart(raw string) error {
	if rt == nil || raw == "" {
		return errLoginRuntimeArgs
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errLoginRuntimeURL
	}
	if err := rt.checkBareURL(u); err != nil {
		return err
	}
	if err := rt.checkApprovedTarget(u, false); err != nil {
		return err
	}
	rt.mu.Lock()
	rt.start = u.String()
	rt.mu.Unlock()
	return nil
}

// Now reports the runtime's injected clock. It never reads the real time.
func (rt *loginRuntime) Now() time.Time {
	if rt == nil || rt.clock == nil {
		return time.Time{}
	}
	return rt.clock.Now()
}

// Wait waits on the injected clock's After channel until d has passed, the
// attempt is cancelled or the deadline expires. A wait past the deadline
// returns the fixed expired failure.
func (rt *loginRuntime) Wait(ctx context.Context, d time.Duration) error {
	if rt == nil {
		return errLoginRuntimeArgs
	}
	if ctx == nil {
		return errLoginRuntimeContext
	}
	if d < 0 {
		return errLoginRuntimeArgs
	}
	if rt.closed.Load() || rt.ctx == nil || rt.ctx.Err() != nil {
		if rt.clock != nil && !rt.clock.Now().Before(rt.deadline) {
			return errLoginRuntimeExpired
		}
		return errLoginRuntimeOver
	}
	if err := ctx.Err(); err != nil {
		return errLoginRuntimeOver
	}
	if !rt.clock.Now().Before(rt.deadline) {
		return errLoginRuntimeExpired
	}
	timer := rt.clock.After(d)
	select {
	case <-ctx.Done():
		if !rt.clock.Now().Before(rt.deadline) {
			return errLoginRuntimeExpired
		}
		return errLoginRuntimeOver
	case <-rt.ctx.Done():
		if !rt.clock.Now().Before(rt.deadline) {
			return errLoginRuntimeExpired
		}
		return errLoginRuntimeOver
	case <-timer:
		if ctx.Err() != nil || rt.closed.Load() {
			if !rt.clock.Now().Before(rt.deadline) {
				return errLoginRuntimeExpired
			}
			return errLoginRuntimeOver
		}
		if !rt.clock.Now().Before(rt.deadline) || rt.ctx.Err() != nil {
			if !rt.clock.Now().Before(rt.deadline) {
				return errLoginRuntimeExpired
			}
			return errLoginRuntimeOver
		}
		return nil
	}
}

// Show validates one prompt of the attempt and hands it to the core's view.
// It refuses a prompt on a surface the broker does not draw or carrying a
// payload of the wrong shape. A PNG picture is validated and reduced to its
// bounded standard-Base64 pixels before the view ever sees it. FrameUntil is
// enforced on the runtime clock: an already expired frame carries no payload,
// and a live frame is retired by a clock timer even while the provider is
// blocked on its next request. A QR picture prompt without an image is a
// pending prompt, not a failure.
func (rt *loginRuntime) Show(p authn.Prompt) error {
	if rt == nil {
		return errLoginRuntimeArgs
	}
	if rt.closed.Load() || rt.ctx == nil || rt.ctx.Err() != nil {
		return errLoginRuntimeOver
	}
	if !rt.clock.Now().Before(rt.deadline) || rt.ctx.Err() != nil {
		return errLoginRuntimeExpired
	}
	if err := validRuntimePrompt(p); err != nil {
		return err
	}
	if rt.show == nil {
		return errLoginRuntimeArgs
	}
	prepared, err := rt.preparePrompt(p)
	if err != nil {
		return err
	}
	rt.frameMu.Lock()
	defer rt.frameMu.Unlock()
	if rt.closed.Load() || rt.ctx == nil || rt.ctx.Err() != nil {
		return errLoginRuntimeOver
	}
	now := rt.clock.Now()
	if !now.Before(rt.deadline) {
		return errLoginRuntimeExpired
	}
	// A stale image is retired before the next prompt is applied, so a
	// response that arrives just after FrameUntil cannot revive or overlap it.
	if rt.frameLive && !rt.frameUntil.IsZero() && !now.Before(rt.frameUntil) {
		if err := rt.clearFrameLocked(); err != nil {
			return err
		}
	}
	if err := rt.show(prepared); err != nil {
		return err
	}
	rt.frameRev++
	rt.frameLive = promptHasPayload(prepared)
	rt.frameUntil = time.Time{}
	if rt.frameLive {
		rt.frameUntil = prepared.FrameUntil
		if !rt.frameUntil.IsZero() {
			rev := rt.frameRev
			until := rt.frameUntil
			rt.frameWG.Add(1)
			go rt.watchFrame(rev, until)
		}
	}
	return nil
}

// preparePrompt checks and normalizes one validated prompt: a PNG picture
// goes through loginqr.ValidatePNG and becomes standard Base64, and FrameUntil
// is bounded by the runtime clock and the attempt deadline. An expired frame
// loses its payload and stays pending.
func (rt *loginRuntime) preparePrompt(p authn.Prompt) (authn.Prompt, error) {
	if p.Surface == authn.SurfaceQRPNG && p.PNGDataURI != "" {
		base64PNG, err := loginqr.ValidatePNG(p.PNGDataURI)
		if err != nil {
			return authn.Prompt{}, errLoginRuntimePrompt
		}
		p.PNGDataURI = base64PNG
	}
	if !p.FrameUntil.IsZero() {
		now := rt.clock.Now()
		switch {
		case !now.Before(p.FrameUntil):
			p.DeviceLink = ""
			p.PNGDataURI = ""
			p.ControlCode = ""
			p.FrameUntil = time.Time{}
		case p.FrameUntil.After(rt.deadline):
			p.FrameUntil = rt.deadline
		}
	}
	return p, nil
}

// promptHasPayload reports whether a prompt carries something the person
// draws or compares.
func promptHasPayload(p authn.Prompt) bool {
	return p.DeviceLink != "" || p.PNGDataURI != "" || p.ControlCode != ""
}

// maxFrameRegistrations bounds how often the frame watcher re-registers its
// timer when the injected clock moves between reading it and registering the
// wait, mirroring armDeadlineWatcher. The clock check of each loop iteration
// guards any advance beyond the last registration.
const maxFrameRegistrations = 4

// armFrameTimer registers one timer for until on the injected clock. It
// rechecks the clock immediately after registration: a frame already at or
// past its FrameUntil reports expired at once, and a partial advance during
// registration re-registers for the shorter remaining delay, at most
// maxFrameRegistrations times. When the retries run out it keeps the last
// timer, after one final expiry check.
func (rt *loginRuntime) armFrameTimer(until time.Time) (<-chan time.Time, bool) {
	var timer <-chan time.Time
	for attempt := 0; attempt < maxFrameRegistrations; attempt++ {
		remaining := until.Sub(rt.clock.Now())
		if remaining <= 0 {
			return nil, true
		}
		timer = rt.clock.After(remaining)
		after := rt.clock.Now()
		if !after.Before(until) {
			return nil, true
		}
		if until.Sub(after) >= remaining {
			return timer, false
		}
	}
	if !rt.clock.Now().Before(until) {
		return nil, true
	}
	return timer, false
}

// watchFrame retires the frame of one revision when its FrameUntil passes on
// the runtime clock. A newer frame changes frameRev, so this timer then does
// nothing.
func (rt *loginRuntime) watchFrame(rev uint64, until time.Time) {
	defer rt.frameWG.Done()
	for {
		rt.frameMu.Lock()
		if rt.closed.Load() || rt.frameRev != rev || !rt.frameLive || rt.ctx == nil {
			rt.frameMu.Unlock()
			return
		}
		if !rt.clock.Now().Before(until) {
			_ = rt.clearFrameLocked()
			rt.frameMu.Unlock()
			return
		}
		rt.frameMu.Unlock()
		timer, expired := rt.armFrameTimer(until)
		if expired {
			rt.frameMu.Lock()
			if !rt.closed.Load() && rt.frameRev == rev && rt.frameLive && rt.ctx != nil &&
				!rt.clock.Now().Before(until) {
				_ = rt.clearFrameLocked()
			}
			rt.frameMu.Unlock()
			return
		}
		select {
		case <-rt.ctx.Done():
			return
		case <-timer:
		}
	}
}

// clearFrameLocked retires the currently shown frame through the core's view.
// Call it with frameMu held.
func (rt *loginRuntime) clearFrameLocked() error {
	if !rt.frameLive {
		return nil
	}
	rt.frameLive = false
	rt.frameUntil = time.Time{}
	rt.frameRev++
	if rt.show == nil {
		return nil
	}
	return rt.show(authn.Prompt{Surface: authn.SurfaceQRPNG})
}

// clearFrameOnClose retires any frame still shown when the attempt ends.
func (rt *loginRuntime) clearFrameOnClose() {
	rt.frameMu.Lock()
	defer rt.frameMu.Unlock()
	_ = rt.clearFrameLocked()
}

// validRuntimePrompt checks the shape of one prompt: a surface the broker
// draws, one payload for that surface and bounded values.
func validRuntimePrompt(p authn.Prompt) error {
	switch p.Surface {
	case authn.SurfaceQRLink:
		if p.DeviceLink == "" || len(p.DeviceLink) > 8<<10 || p.PNGDataURI != "" || p.ControlCode != "" {
			return errLoginRuntimePrompt
		}
	case authn.SurfaceQRPNG:
		// A QR picture may be missing while the provider still waits for its
		// first frame: the surface stays pending with no image.
		if len(p.PNGDataURI) > 512<<10 || p.DeviceLink != "" || p.ControlCode != "" {
			return errLoginRuntimePrompt
		}
	case authn.SurfaceCompare:
		if len(p.ControlCode) != 4 || p.DeviceLink != "" || p.PNGDataURI != "" {
			return errLoginRuntimePrompt
		}
		for i := 0; i < len(p.ControlCode); i++ {
			if p.ControlCode[i] < '0' || p.ControlCode[i] > '9' {
				return errLoginRuntimePrompt
			}
		}
	default:
		return errLoginRuntimePrompt
	}
	return nil
}

// effectiveURL maps a declared-space URL to the transport origin of its alias,
// if any. It returns a fresh copy and never changes the original.
func (rt *loginRuntime) effectiveURL(u *url.URL) *url.URL {
	if u == nil {
		return nil
	}
	out := *u
	origin, err := runtimeOriginOf(u, rt.allowInsecure)
	if err != nil {
		return &out
	}
	alias, ok := rt.aliases[origin]
	if !ok {
		return &out
	}
	parsed, perr := url.Parse(alias)
	if perr != nil || parsed.Host == "" {
		return &out
	}
	out.Scheme = parsed.Scheme
	out.Host = parsed.Host
	return &out
}

// declaredURL maps a transport-origin URL back into the declared origin space
// of the binding, so validation and the provider see one consistent origin.
func (rt *loginRuntime) declaredURL(u *url.URL) *url.URL {
	if u == nil {
		return nil
	}
	out := *u
	origin, err := runtimeOriginOf(u, rt.allowInsecure)
	if err != nil {
		return &out
	}
	// An origin the binding itself declares stays in declared space: only a
	// transport alias that is not a declared rule is rewritten back.
	if origin == rt.portalOrigin {
		return &out
	}
	if _, declaredHere := rt.rules[origin]; declaredHere {
		return &out
	}
	alias, ok := rt.reverseAliases[origin]
	if !ok {
		return &out
	}
	parsed, perr := url.Parse(alias)
	if perr != nil || parsed.Host == "" {
		return &out
	}
	out.Scheme = parsed.Scheme
	out.Host = parsed.Host
	return &out
}

// effectiveHeaderValue rewrites a declared issuer origin inside a header value
// to its transport alias; production has no aliases and leaves values alone.
func (rt *loginRuntime) effectiveHeaderValue(value string) string {
	u, err := url.Parse(value)
	if err != nil || u.Host == "" {
		return value
	}
	return rt.effectiveURL(u).String()
}

// declaredLocation resolves one Location against current and rewrites it from
// a transport alias back to its declared origin. A scheme-less Location becomes
// absolute on current so the callback URL has an origin to sanitize against.
func (rt *loginRuntime) declaredLocation(current *url.URL, location string) string {
	if strings.TrimSpace(location) == "" {
		return location
	}
	u, err := url.Parse(location)
	if err != nil {
		return location
	}
	if u.Scheme == "" {
		if current == nil {
			return location
		}
		resolved, rerr := current.Parse(location)
		if rerr != nil || resolved.Host == "" {
			return location
		}
		u = resolved
	}
	return rt.declaredURL(u).String()
}

// landedOnPortal reports whether a successful non-redirect answer on the exact
// portal origin was observed during the attempt.
func (rt *loginRuntime) landedOnPortal() bool {
	if rt == nil {
		return false
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.portalLanded
}

// capturedLanding returns the landing secret bound at the declared landing
// path. The value is for the core only and is never logged or rendered.
func (rt *loginRuntime) capturedLanding() (string, bool) {
	if rt == nil || rt.landingQuery == "" {
		return "", false
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if !rt.landingSeen || !rt.landingOK || !validLandingValue(rt.landingValue) {
		return "", false
	}
	return rt.landingValue, true
}

func (rt *loginRuntime) landingOrigin() string {
	if rt == nil {
		return ""
	}
	return rt.portalOrigin
}

func (rt *loginRuntime) learnProtectedURL(u *url.URL) {
	if rt == nil || u == nil || rt.landingQuery == "" {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.landingValues == nil {
		rt.landingValues = make(map[string]struct{})
	}
	if !addURLProtectedValues(u, rt.landingQuery, rt.landingValues) {
		rt.unfilterable = true
	}
}

func (rt *loginRuntime) learnRawProtected(raw string) {
	if rt == nil || raw == "" || rt.landingQuery == "" {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.landingValues == nil {
		rt.landingValues = make(map[string]struct{})
	}
	if !addRawProtectedValues(raw, rt.landingQuery, rt.landingValues) {
		rt.unfilterable = true
	}
}

func (rt *loginRuntime) noProtectedTracking() bool {
	if rt == nil {
		return false
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.unfilterable
}

func (rt *loginRuntime) seenValues() []string {
	if rt == nil {
		return nil
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return protectedValueList(rt.landingValues)
}

// sanitizedURL returns a URL safe to hand to a plugin callback: the whole
// query is dropped when the URL carries the declared parameter or a captured
// value.
func (rt *loginRuntime) sanitizedURL(raw string) string {
	if rt == nil || raw == "" {
		return raw
	}
	query, values := rt.protectedValues()
	return callbackURL(raw, query, values, rt.portalOrigin)
}

// landingQueryValue extracts one valid bounded landing value from a portal
// URL. A missing, repeated, empty or malformed value reports false.
func landingQueryValue(at *url.URL, name string) (string, bool) {
	value, _, ok := landingQueryState(at, name)
	return value, ok
}

// landingQueryState extracts the declared landing parameter from a portal URL.
// A parse error counts as an explicitly unusable landing, not as absence.
func landingQueryState(at *url.URL, name string) (value string, present, ok bool) {
	if at == nil || name == "" {
		return "", false, false
	}
	values, err := url.ParseQuery(at.RawQuery)
	if err != nil {
		return "", true, false
	}
	list, found := values[name]
	if !found {
		return "", false, false
	}
	if len(list) != 1 {
		return "", true, false
	}
	if !validLandingValue(list[0]) {
		return list[0], true, false
	}
	return list[0], true, true
}

// protectedValues returns the declared query name and a snapshot of every
// value seen in this attempt for response filtering, including the declared
// CSRF cookie values held by the attempt jar or returned in a response.
func (rt *loginRuntime) protectedValues() (query string, values []string) {
	if rt == nil {
		return "", nil
	}
	var jarValues []string
	if rt.csrfCookie != "" && rt.jar != nil {
		jarValues = rt.jar.cookieValues(rt.csrfCookie)
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	values = protectedValueList(rt.landingValues)
	values = append(values, protectedValueList(rt.csrfValues)...)
	values = append(values, jarValues...)
	return rt.landingQuery, values
}

// csrfProtectedValues returns every CSRF cookie value seen in this attempt so
// a redirect carrying one can fail closed even when no landing rule exists.
func (rt *loginRuntime) csrfProtectedValues() []string {
	if rt == nil || rt.csrfCookie == "" {
		return nil
	}
	var out []string
	if rt.jar != nil {
		out = append(out, rt.jar.cookieValues(rt.csrfCookie)...)
	}
	rt.mu.Lock()
	out = append(out, protectedValueList(rt.csrfValues)...)
	rt.mu.Unlock()
	return out
}

// learnCSRFResponse records every declared CSRF cookie value in a response's
// Set-Cookie header, even if the jar would refuse to store the cookie.
func (rt *loginRuntime) learnCSRFResponse(resp *http.Response) {
	if rt == nil || resp == nil || rt.csrfCookie == "" {
		return
	}
	for _, c := range resp.Cookies() {
		if c == nil || c.Name != rt.csrfCookie || c.Value == "" {
			continue
		}
		rt.mu.Lock()
		if rt.csrfValues == nil {
			rt.csrfValues = make(map[string]struct{})
		}
		if !addCookieProtectedValue(rt.csrfValues, c.Value) {
			rt.unfilterable = true
		}
		rt.mu.Unlock()
	}
}

// JSON performs one declared portal operation of the attempt (contracts
// section 6): key names a portal route only, nil input sends no body, and out
// receives the decoded answer. A nil out is status-only: the request is sent,
// a 2xx answer is required, its body is read and discarded within the small
// JSON limit, and nothing is decoded. An ordinary authentication answer is
// bounded by the small JSON limit whatever its content type says; only a route
// declared in FrameRoutes gets the frame allowance. A non-2xx answer is refused.
func (rt *loginRuntime) JSON(ctx context.Context, key string, in, out any) error {
	if rt == nil {
		return errLoginRuntimeArgs
	}
	route, ok := rt.portal[key]
	if key == "" || !ok {
		return errLoginRuntimeKey
	}
	opCtx, closeScope, err := rt.scope(ctx)
	if err != nil {
		return err
	}
	defer closeScope()
	if rt.noProtectedTracking() {
		return errLoginRuntimeSecret
	}

	var body []byte
	if in != nil {
		body, err = json.Marshal(in)
		if err != nil {
			return errLoginRuntimeRequest
		}
	}
	target, err := url.Parse(rt.portalOrigin + route.Path)
	if err != nil {
		return errLoginRuntimeRequest
	}
	header := http.Header{}
	header.Set("Accept", "application/json")
	header.Set("Content-Type", "application/json")
	header.Set("Origin", rt.portalOrigin)
	if !rt.clock.Now().Before(rt.deadline) || rt.ctx.Err() != nil {
		return errLoginRuntimeExpired
	}
	if err := rt.recheckInputs(opCtx); err != nil {
		return err
	}
	resp, err := rt.doOnce(opCtx, route.Method, target, header, body)
	if err != nil {
		if errors.Is(err, errLoginRuntimeLateLanding) {
			return errLoginRuntimeExpired
		}
		return err
	}
	defer resp.Body.Close()
	if berr := rt.blockIfMatched(target, resp, nil); berr != nil {
		return berr
	}
	limit := int64(loginSmallJSONBodyLimit)
	if out != nil && rt.frame[key] {
		limit = loginFrameJSONBodyLimit
	}
	answer, prefix, err := readRuntimeBody(resp, limit)
	if berr := rt.blockIfMatched(target, resp, prefix); berr != nil {
		return berr
	}
	if err != nil {
		return err
	}
	if !rt.clock.Now().Before(rt.deadline) || rt.ctx.Err() != nil {
		return errLoginRuntimeExpired
	}
	if rt.require200[key] {
		if resp.StatusCode != http.StatusOK {
			return errLoginRuntimeStatus
		}
	} else if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errLoginRuntimeStatus
	}
	if out == nil {
		return nil
	}
	query, values := rt.protectedValues()
	answer, ok = scrubProtectedJSON(answer, query, values)
	if !ok {
		return errLoginRuntimeSecret
	}
	if err := json.Unmarshal(answer, out); err != nil {
		return errLoginRuntimeDecode
	}
	return nil
}

// Request performs one pre-authentication HTTP request of the attempt
// (contracts section 6). A keyed request uses only a declared provider route
// on its exact origin, path and method. An unkeyed request is allowed only for
// the approved start or for a redirect target the runtime itself authorised;
// Follow walks a bounded chain of GET redirects on approved origins only. A
// body is never forwarded across an origin and a redirect is never a repost.
func (rt *loginRuntime) Request(ctx context.Context, q authn.Request) (authn.Reply, error) {
	if rt == nil {
		return authn.Reply{}, errLoginRuntimeArgs
	}
	opCtx, closeScope, err := rt.scope(ctx)
	if err != nil {
		return authn.Reply{}, err
	}
	defer closeScope()

	if q.URL == "" {
		return authn.Reply{}, errLoginRuntimeURL
	}
	target, err := url.Parse(q.URL)
	if err != nil || target.Host == "" {
		return authn.Reply{}, errLoginRuntimeURL
	}

	method := http.MethodGet
	follow := q.Follow
	// An unkeyed request walks the login chain, which returns HTML pages; a
	// keyed request is an ordinary authentication answer unless its route is
	// declared as a frame operation. PathArgs and Query belong to keyed
	// requests only: an unkeyed request keeps its exact URL as before.
	op := opHTML
	if q.Route != "" {
		ir, ok := rt.issuer[q.Route]
		if !ok {
			return authn.Reply{}, errLoginRuntimeKey
		}
		resolved, err := rt.routeTarget(target, ir, q)
		if err != nil {
			return authn.Reply{}, err
		}
		target = resolved
		method = ir.route.Method
		op = opAuth
		if ir.route.HTML {
			op = opHTML
		}
		if rt.frame[q.Route] {
			op = opFrame
		}
		// Only a GET follows redirects: a posted body is never repeated to the
		// place a redirect points at.
		follow = q.Follow && method == http.MethodGet
	} else {
		if len(q.PathArgs) != 0 || q.Query != nil {
			return authn.Reply{}, errLoginRuntimeURL
		}
		approved, ok := rt.unkeyedTarget(target)
		if !ok {
			return authn.Reply{}, errLoginRuntimeURL
		}
		target = approved
	}

	var payload []byte
	if len(q.Body) > 0 {
		if method == http.MethodGet {
			return authn.Reply{}, errLoginRuntimeRequest
		}
		payload = append([]byte(nil), q.Body...)
	}
	if err := rt.recheckInputs(opCtx); err != nil {
		return authn.Reply{}, err
	}

	current := target
	requests := 0
	for {
		requests++
		if requests > MaxLoginHops {
			return authn.Reply{}, errLoginRuntimeRedirects
		}
		rt.learnProtectedURL(current)
		if rt.noProtectedTracking() {
			return authn.Reply{}, errLoginRuntimeSecret
		}
		header := http.Header{}
		if requests == 1 {
			for name, value := range q.Header {
				header.Set(name, value)
			}
		}
		// A redirect hop is a bare GET: the form headers and the body stay
		// with the first request of their own origin.
		if requests > 1 {
			payload = nil
		}
		resp, err := rt.doOnce(opCtx, method, current, header, payload)
		if err != nil {
			return authn.Reply{}, err
		}
		if berr := rt.blockIfMatched(current, resp, nil); berr != nil {
			resp.Body.Close()
			return authn.Reply{}, berr
		}
		limit, err := requestBodyLimit(op, resp.Header.Get("Content-Type"))
		if err != nil {
			resp.Body.Close()
			return authn.Reply{}, err
		}
		body, prefix, err := readRuntimeBody(resp, limit)
		resp.Body.Close()
		if berr := rt.blockIfMatched(current, resp, prefix); berr != nil {
			return authn.Reply{}, berr
		}
		if err != nil {
			return authn.Reply{}, err
		}
		if !rt.clock.Now().Before(rt.deadline) || rt.ctx.Err() != nil {
			if rt.portalOriginMatches(current) {
				return authn.Reply{}, errLoginRuntimeLateLanding
			}
			return authn.Reply{}, errLoginRuntimeExpired
		}
		isRedirect := runtimeRedirect(resp.StatusCode)
		location := resp.Header.Get("Location")
		if location != "" {
			rt.learnRawProtected(location)
			if locURL, lerr := current.Parse(strings.TrimSpace(location)); lerr == nil {
				rt.learnProtectedURL(rt.declaredURL(locURL))
			}
			if rt.noProtectedTracking() {
				return authn.Reply{}, errLoginRuntimeSecret
			}
		}
		if !isRedirect {
			rt.recordLanding(current, resp.StatusCode)
			if rt.noProtectedTracking() {
				return authn.Reply{}, errLoginRuntimeSecret
			}
			query, values := rt.protectedValues()
			cleanBody, ok := scrubProtectedBytes(body, query, values)
			if !ok {
				return authn.Reply{}, errLoginRuntimeSecret
			}
			reply := authn.Reply{
				Status: resp.StatusCode,
				URL:    rt.sanitizedURL(current.String()),
				Body:   cleanBody,
			}
			return reply, nil
		}
		declaredLoc := rt.declaredLocation(current, location)
		reply := authn.Reply{Status: resp.StatusCode, Location: rt.sanitizedURL(declaredLoc)}
		if !follow {
			query, values := rt.protectedValues()
			cleanBody, ok := scrubProtectedBytes(body, query, values)
			if !ok {
				return authn.Reply{}, errLoginRuntimeSecret
			}
			reply.URL = rt.sanitizedURL(current.String())
			reply.Body = cleanBody
		}
		next, raw, rerr := rt.resolveRedirect(current, declaredLoc)
		if rerr != nil {
			if errors.Is(rerr, errLoginRuntimeSecret) || follow {
				return authn.Reply{}, rerr
			}
			return reply, nil
		}
		if !follow {
			// The provider will ask for the redirect target next: authorise
			// exactly that URL once instead of leaving unkeyed GETs open.
			rt.recordRedirect(raw, next, reply.Location)
			return reply, nil
		}
		current = next
		method = http.MethodGet
	}
}

// recordLanding notes a successful final answer on the exact portal origin.
// The first successful answer on the declared landing path binds the value
// once; later answers only add their values to the filtering set.
func (rt *loginRuntime) recordLanding(at *url.URL, status int) {
	if at == nil || status < 200 || status >= 300 {
		return
	}
	if !rt.portalOriginMatches(at) {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.portalLanded = true
	if rt.landingQuery == "" {
		return
	}
	if rt.landingValues == nil {
		rt.landingValues = make(map[string]struct{})
	}
	if !addURLProtectedValues(at, rt.landingQuery, rt.landingValues) {
		rt.unfilterable = true
	}
	if rt.landingPath == "" || at.EscapedPath() != rt.landingPath || rt.landingSeen {
		return
	}
	rt.landingSeen = true
	value, present, ok := landingQueryState(at, rt.landingQuery)
	if present && value != "" {
		if !addProtectedValue(rt.landingValues, value) {
			rt.unfilterable = true
		}
	}
	if present && ok {
		rt.landingValue = value
		rt.landingOK = true
		return
	}
	rt.landingValue = ""
	rt.landingOK = false
}

// doOnce sends one HTTP request of the attempt inside opCtx: it checks the
// injected-clock deadline and the attempt scope before and after the transport,
// copies only allowed headers, sets the default user agent, and refuses to
// follow redirects (the caller walks approved chains itself).
//
// The attempt's very first request is repeated once, after one second on the
// injected clock, when it answers 403 with an HTML page: a portal's first hop
// sometimes refuses the first attempt that way and serves the next one. No
// other request is ever repeated.
func (rt *loginRuntime) doOnce(opCtx context.Context, method string, target *url.URL, header http.Header, body []byte) (*http.Response, error) {
	first := rt.noteRequest(target)
	resp, err := rt.sendOnce(opCtx, method, target, header, body)
	if err != nil {
		return nil, err
	}
	if first && loginFirstHopDenied(resp) {
		// The retry still applies to a first-hop block page: classify the
		// bounded decoded prefix and log the block once, then repeat the
		// request once as HF9-T2 allows.
		preview := readRuntimePrefix(resp, cloudflareBlockBodyLimit)
		_ = rt.blockIfMatched(target, resp, preview)
		resp.Body.Close()
		if err := rt.Wait(opCtx, loginFirstHopRetryWait); err != nil {
			return nil, err
		}
		rt.noteRequest(target)
		return rt.sendOnce(opCtx, method, target, header, body)
	}
	return resp, nil
}

// blockIfMatched reports a Cloudflare block answer: it logs the one WARN line
// and returns the fixed blocked runtime error, or nil when the answer is not a
// block.
func (rt *loginRuntime) blockIfMatched(target *url.URL, resp *http.Response, body []byte) error {
	if rt == nil || resp == nil || !isCloudflareBlock(resp.StatusCode, resp.Header, body) {
		return nil
	}
	if loc := resp.Header.Get("Location"); loc != "" {
		rt.learnRawProtected(loc)
		if target != nil {
			if locURL, err := target.Parse(strings.TrimSpace(loc)); err == nil {
				rt.learnProtectedURL(rt.declaredURL(locURL))
			}
		}
	}
	host, path := "", ""
	if target != nil {
		host = target.Host
		rt.mu.Lock()
		path = rt.safePathLocked(target)
		rt.mu.Unlock()
	}
	_, values := rt.protectedValues()
	logPortalBlock(rt.logger, rt.service, host, path, resp.StatusCode,
		safeCFRay(resp.Header.Get("cf-ray"), values))
	return errLoginRuntimeBlocked
}

// noteRequest records the loggable host and path of the request about to go
// out, resets the recorded answer status, and reports whether this is the
// attempt's very first request.
func (rt *loginRuntime) noteRequest(target *url.URL) (first bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	first = !rt.firstRequestSent
	rt.firstRequestSent = true
	rt.lastStep = rt.safeStepLocked(target)
	rt.lastStatus = 0
	return first
}

// addSafePathLocked records one known static path (a declared route path or a
// measured chain path seeded by newLoginRuntime) whose literal segments may
// appear in the failure log line. The approved start path is not added: a
// service picks it and it may carry dynamic segments. Call it with rt.mu
// held, or during construction.
func (rt *loginRuntime) addSafePathLocked(path string) {
	if path == "" || !strings.HasPrefix(path, "/") {
		return
	}
	if rt.safeSegments == nil {
		rt.safeSegments = make(map[string]bool)
	}
	segments := strings.Split(path, "/")
	hasTemplate := false
	for _, segment := range segments {
		if segment == "" {
			continue
		}
		if _, ok := wholePathArg(segment); ok {
			hasTemplate = true
			continue
		}
		rt.safeSegments[segment] = true
	}
	if hasTemplate {
		rt.safePatterns = append(rt.safePatterns, segments)
	}
}

// safeStepLocked builds the loggable step of a request target: the host and
// the escaped path, with every path segment that is not a literal segment of
// a declared static route replaced by the fixed word "redacted". A dynamic
// path segment (a token, a ticket, a code), of a redirect or of the start
// path, therefore never reaches the log. Call it with rt.mu held.
func (rt *loginRuntime) safeStepLocked(target *url.URL) string {
	if target == nil {
		return ""
	}
	return target.Host + rt.safePathLocked(target)
}

// safePathLocked builds the loggable path of target with every non-literal
// segment replaced by the fixed word "redacted". Call it with rt.mu held, or
// during construction.
func (rt *loginRuntime) safePathLocked(target *url.URL) string {
	if target == nil {
		return ""
	}
	path := target.EscapedPath()
	if path == "" {
		path = "/"
	}
	parts := strings.Split(path, "/")
	for _, pattern := range rt.safePatterns {
		if len(pattern) != len(parts) {
			continue
		}
		matched := true
		for i, segment := range pattern {
			if _, ok := wholePathArg(segment); ok {
				continue
			}
			if segment != parts[i] {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		for i, segment := range pattern {
			if _, ok := wholePathArg(segment); ok {
				parts[i] = "redacted"
			}
		}
		break
	}
	for i, part := range parts {
		if part == "" || rt.safeSegments[part] {
			continue
		}
		parts[i] = "redacted"
	}
	return strings.Join(parts, "/")
}

// recordAnswer records the HTTP status of the last request.
func (rt *loginRuntime) recordAnswer(status int) {
	rt.mu.Lock()
	rt.lastStatus = status
	rt.mu.Unlock()
}

// lastHTTPStep reports the host and path of the attempt's last request and the
// status of its answer, 0 when no HTTP answer arrived. It feeds the failure
// log line and never carries a query, body or header value.
func (rt *loginRuntime) lastHTTPStep() (step string, status int) {
	if rt == nil {
		return "", 0
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.lastStep, rt.lastStatus
}

// loginFirstHopDenied reports whether a response is the one retryable first-hop
// answer: 403 with an HTML page.
func loginFirstHopDenied(resp *http.Response) bool {
	if resp == nil || resp.StatusCode != http.StatusForbidden {
		return false
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		media = strings.TrimSpace(resp.Header.Get("Content-Type"))
	}
	return strings.EqualFold(strings.TrimSpace(media), "text/html")
}

// sendOnce builds one fresh HTTP request and sends it inside opCtx. Every call
// builds a new request object and reader, so a repeated request is never a
// replay of the first one.
func (rt *loginRuntime) sendOnce(opCtx context.Context, method string, target *url.URL, header http.Header, body []byte) (*http.Response, error) {
	if !rt.clock.Now().Before(rt.deadline) || rt.ctx.Err() != nil {
		return nil, errLoginRuntimeExpired
	}
	var rdr io.Reader
	if len(body) > 0 {
		rdr = bytes.NewReader(body)
	}
	effective := rt.effectiveURL(target)
	req, err := http.NewRequestWithContext(opCtx, method, effective.String(), rdr)
	if err != nil {
		return nil, errLoginRuntimeRequest
	}
	for name, values := range header {
		if !runtimeHeaderAllowed(name) || rt.reservedPortalHeader(name) {
			return nil, errLoginRuntimeRequest
		}
		for _, value := range values {
			if strings.EqualFold(name, "Referer") || strings.EqualFold(name, "Origin") {
				value = rt.effectiveHeaderValue(value)
			}
			req.Header.Add(name, value)
		}
	}
	rt.applyPortalHeaders(req, target)
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", DefaultUserAgent)
	}
	if method != http.MethodGet && req.Header.Get("Origin") == "" {
		if origin, oerr := runtimeOriginOf(effective, rt.allowInsecure); oerr == nil {
			req.Header.Set("Origin", origin)
		}
	}
	resp, err := rt.httpc.Do(req)
	if err != nil {
		switch {
		case !rt.clock.Now().Before(rt.deadline) || rt.ctx.Err() != nil:
			if rt.portalOriginMatches(target) {
				return nil, errLoginRuntimeLateLanding
			}
			return nil, errLoginRuntimeExpired
		case opCtx.Err() != nil:
			return nil, errLoginRuntimeOver
		default:
			return nil, errLoginRuntimeTransport
		}
	}
	// An answer that arrives after the attempt ended is not the attempt's to
	// believe. A portal landing that arrived too late reports the fixed
	// completion failure of the old chain; anything else is a timeout.
	if !rt.clock.Now().Before(rt.deadline) || rt.ctx.Err() != nil {
		resp.Body.Close()
		if rt.portalOriginMatches(target) {
			return nil, errLoginRuntimeLateLanding
		}
		return nil, errLoginRuntimeExpired
	}
	rt.recordAnswer(resp.StatusCode)
	rt.learnCSRFResponse(resp)
	if rt.noProtectedTracking() {
		resp.Body.Close()
		return nil, errLoginRuntimeSecret
	}
	return resp, nil
}

// runtimeBodyReader returns the decoded reader of resp and its close function.
// Only identity and gzip encodings are accepted.
func runtimeBodyReader(resp *http.Response) (io.Reader, func(), error) {
	encoding := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	switch encoding {
	case "", "identity":
		return resp.Body, func() {}, nil
	case "gzip":
		zr, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, nil, errLoginRuntimeEncoding
		}
		return zr, func() { zr.Close() }, nil
	default:
		return nil, nil, errLoginRuntimeEncoding
	}
}

// readRuntimePrefix reads at most limit decoded bytes of resp without
// consuming the response beyond that prefix.
func readRuntimePrefix(resp *http.Response, limit int64) []byte {
	if resp == nil || resp.Body == nil {
		return nil
	}
	reader, closeReader, err := runtimeBodyReader(resp)
	if err != nil {
		return nil
	}
	defer closeReader()
	prefix, _ := io.ReadAll(io.LimitReader(reader, limit))
	return prefix
}

// readRuntimeBody reads a response body with its decoded size bounded by
// limit: a gzip-encoded answer is decompressed first and bounded after
// decompression, so a small compressed body cannot expand past the limit. Any
// other content encoding is refused. prefix always holds the bounded decoded
// prefix read, even when the full body is past the limit, so that a Cloudflare
// challenge page is classified before the limit error.
func readRuntimeBody(resp *http.Response, limit int64) (body, prefix []byte, err error) {
	reader, closeReader, rerr := runtimeBodyReader(resp)
	if rerr != nil {
		return nil, nil, rerr
	}
	defer closeReader()
	// One byte past the limit tells us the body does not fit, without reading
	// the rest of it.
	data, rerr := io.ReadAll(io.LimitReader(reader, limit+1))
	if rerr != nil {
		return nil, nil, errLoginRuntimeTransport
	}
	prefix = data
	if int64(len(data)) > limit {
		return nil, prefix, errLoginRuntimeBody
	}
	return data, prefix, nil
}

// runtimeOperation is what kind of reply an attempt operation expects: an
// ordinary authentication answer (64 KiB whatever its content type says), an
// HTML page of the login chain (1 MiB), or a frame reply (256 KiB JSON, 128 KiB
// PNG). The allowance belongs to the declared operation, not to the label a
// server puts on its body.
type runtimeOperation uint8

const (
	opAuth runtimeOperation = iota
	opHTML
	opFrame
)

// requestBodyLimit returns the most decoded bytes one reply of this operation
// may carry (contracts section 6). Any image type other than PNG is refused
// everywhere. A PNG earns the 128 KiB PNG allowance only on an operation that
// expects frames; elsewhere it stays under the operation's own limit. An
// ordinary authentication operation keeps 64 KiB whatever the server labels
// its reply; only a declared HTML provider GET route, or one of the approved
// TARA POST page routes, gets the 1 MiB HTML limit.
func requestBodyLimit(op runtimeOperation, contentType string) (int64, error) {
	media, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		media = strings.TrimSpace(contentType)
	}
	media = strings.ToLower(media)
	if strings.HasPrefix(media, "image/") {
		if media != "image/png" {
			return 0, errLoginRuntimeImage
		}
		if op == opFrame {
			return loginPNGBodyLimit, nil
		}
	}
	switch op {
	case opHTML:
		return loginHTMLBodyLimit, nil
	case opFrame:
		return loginFrameJSONBodyLimit, nil
	default:
		return loginSmallJSONBodyLimit, nil
	}
}

// runtimeHeaderAllowed reports whether a provider may set this header on an
// attempt request. Headers that choose the peer, replay the jar or frame the
// body belong to the transport, not the provider.
func runtimeHeaderAllowed(name string) bool {
	if name == "" {
		return false
	}
	switch strings.ToLower(name) {
	case "host", "cookie", "set-cookie", "content-length", "transfer-encoding",
		"connection", "keep-alive", "proxy-authorization", "proxy-connection",
		"te", "trailer", "upgrade", "authorization":
		return false
	}
	return true
}

// reservedPortalHeader reports whether a provider tries to set a header the
// core owns: the landing secret, the declared CSRF header or a declared
// constant header.
func (rt *loginRuntime) reservedPortalHeader(name string) bool {
	if rt == nil {
		return false
	}
	if rt.landingHeader != "" && strings.EqualFold(name, rt.landingHeader) {
		return true
	}
	if rt.csrfHeader != "" && strings.EqualFold(name, rt.csrfHeader) {
		return true
	}
	for _, h := range rt.constantHeaders {
		if strings.EqualFold(name, h.Name) {
			return true
		}
	}
	return false
}

// applyPortalHeaders adds the declared constant headers and the captured
// landing secret, and only to a request on the exact portal origin.
func (rt *loginRuntime) applyPortalHeaders(req *http.Request, target *url.URL) {
	if rt == nil || req == nil || !rt.portalOriginMatches(target) {
		return
	}
	for _, h := range rt.constantHeaders {
		req.Header.Set(h.Name, h.Value)
	}
	if rt.landingHeader == "" {
		return
	}
	rt.mu.Lock()
	value, ok := rt.landingValue, rt.landingOK
	rt.mu.Unlock()
	if ok && validLandingValue(value) {
		req.Header.Set(rt.landingHeader, value)
	}
}

// runtimeRedirect reports whether status starts a redirect chain.
func runtimeRedirect(status int) bool { return status >= 300 && status < 400 }

// routeTarget checks a keyed provider request against its declared route and
// returns the target the runtime sends: the URL must sit on exactly the
// route's origin (scheme, host and effective port, port included) and carry
// no userinfo or fragment. An exact-path route keeps its path unchanged. A
// templated route substitutes each PathArg value into exactly one whole
// {name} segment and refuses an empty, missing, extra or unsafe value before
// transport; the runtime encodes the keyed Query. A keyed request is never
// upgraded from http.
func (rt *loginRuntime) routeTarget(u *url.URL, ir issuerRoute, q authn.Request) (*url.URL, error) {
	if err := rt.checkBareURL(u); err != nil {
		return nil, err
	}
	origin, err := runtimeOriginOf(u, rt.allowInsecure)
	if err != nil || origin != ir.origin {
		return nil, errLoginRuntimeURL
	}
	names := pathArgNames(ir.route.Path)
	if !routeArgsExact(names, q.PathArgs) {
		return nil, errLoginRuntimeRoute
	}
	if len(names) == 0 {
		if u.EscapedPath() != ir.route.Path {
			return nil, errLoginRuntimeRoute
		}
		out := *u
		if q.Query != nil {
			out.RawQuery = q.Query.Encode()
			out.ForceQuery = false
		}
		return &out, nil
	}
	resolved, ok := substituteRoutePath(ir.route.Path, q.PathArgs)
	if !ok {
		return nil, errLoginRuntimeRoute
	}
	if path := u.EscapedPath(); path != "" && path != "/" && path != resolved && path != ir.route.Path {
		return nil, errLoginRuntimeRoute
	}
	out := *u
	out.Path = resolved
	out.RawPath = ""
	if q.Query != nil {
		out.RawQuery = q.Query.Encode()
		out.ForceQuery = false
	}
	return &out, nil
}

// routeArgsExact reports whether args carries exactly one value for every
// {name} segment of a validated route path and no other name.
func routeArgsExact(names []string, args map[string]string) bool {
	if len(names) != len(args) {
		return false
	}
	for _, name := range names {
		if _, ok := args[name]; !ok {
			return false
		}
	}
	return true
}

// substituteRoutePath fills each whole {name} segment of a validated route
// path with its one argument value. The value stands for one segment: it must
// be non-empty, at most 256 bytes, avoid dot segments and carry only
// characters a path segment may hold unescaped.
func substituteRoutePath(template string, args map[string]string) (string, bool) {
	segments := strings.Split(template, "/")
	for i, segment := range segments {
		name, ok := wholePathArg(segment)
		if !ok {
			continue
		}
		value, ok := args[name]
		if !ok || !validRouteArgValue(value) {
			return "", false
		}
		segments[i] = value
	}
	return strings.Join(segments, "/"), true
}

// validRouteArgValue reports whether v may stand as one whole path segment
// of a templated provider route: at most 256 bytes from the safe unreserved
// set, no dot or dot-dot value and no embedded "..".
func validRouteArgValue(v string) bool {
	if v == "" || len(v) > 256 || v == "." || v == ".." || strings.Contains(v, "..") {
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

// portalOriginMatches reports whether u sits on the portal origin. Under the
// test override a plain http URL on the very same loopback host and port is
// the portal too: the old insecure test override sent the landing over http.
func (rt *loginRuntime) portalOriginMatches(u *url.URL) bool {
	if u == nil || u.Host == "" {
		return false
	}
	origin, err := runtimeOriginOf(u, rt.allowInsecure)
	if err == nil && origin == rt.portalOrigin {
		return true
	}
	if !rt.allowInsecure || !strings.EqualFold(u.Scheme, "http") || !loopbackHost(u.Hostname()) {
		return false
	}
	portal, perr := url.Parse(rt.portalOrigin)
	if perr != nil || portal.Hostname() == "" {
		return false
	}
	return strings.EqualFold(u.Hostname(), portal.Hostname()) && u.Port() == portal.Port()
}

// checkApprovedTarget checks a request or redirect target: a bare URL on the
// portal origin or on one of the declared provider origins. A redirect target
// on a provider origin is allowed only when that origin's rule permits redirect
// GET chains. Plain http is refused here; the one http landing redirect is
// lifted before this check in resolveRedirect.
func (rt *loginRuntime) checkApprovedTarget(u *url.URL, redirectTarget bool) error {
	if err := rt.checkBareURL(u); err != nil {
		return err
	}
	origin, err := runtimeOriginOf(u, rt.allowInsecure)
	if rt.portalOriginMatches(u) {
		return nil
	}
	if err != nil {
		return errLoginRuntimeURL
	}
	if origin == rt.portalOrigin {
		return nil
	}
	rule, ok := rt.rules[origin]
	if !ok {
		return errLoginRuntimeURL
	}
	if redirectTarget && !rule.allowRedirectGET {
		return errLoginRuntimeURL
	}
	return nil
}

// checkRedirectOrigin checks that the origin answering with a redirect may be
// part of a redirect chain: the portal itself, or a provider origin whose rule
// permits redirect GET chains.
func (rt *loginRuntime) checkRedirectOrigin(from *url.URL) error {
	origin, err := runtimeOriginOf(from, rt.allowInsecure)
	if err != nil {
		return errLoginRuntimeURL
	}
	if origin == rt.portalOrigin {
		return nil
	}
	rule, ok := rt.rules[origin]
	if !ok || !rule.allowRedirectGET {
		return errLoginRuntimeURL
	}
	return nil
}

// resolveRedirect turns a Location from current into the target the runtime
// requests: only when the runtime was explicitly created for a portal that
// needs it (AllowHTTPLanding, the fines/SMIT route) is the one measured plain
// http landing redirect — back to the portal origin's root, without a query —
// lifted to https before transport. Every other http target, including a plain
// http root redirect on a runtime without that setting, is refused, and the
// result must sit on an approved origin that may be reached by a redirect.
// raw is the resolved Location before the upgrade, so the provider's own
// absolute form of the same redirect can be authorised later.
func (rt *loginRuntime) resolveRedirect(current *url.URL, location string) (*url.URL, *url.URL, error) {
	if strings.TrimSpace(location) == "" {
		return nil, nil, errLoginRuntimeURL
	}
	if err := rt.checkRedirectOrigin(current); err != nil {
		return nil, nil, err
	}
	raw, err := current.Parse(location)
	if err != nil || raw.Host == "" {
		return nil, nil, errLoginRuntimeURL
	}
	raw = rt.declaredURL(raw)
	if err := rt.checkBareURL(raw); err != nil {
		return nil, nil, errLoginRuntimeURL
	}
	next := *raw
	if strings.EqualFold(raw.Scheme, "http") && !rt.allowInsecure {
		if !rt.allowHTTPLanding {
			return nil, nil, errLoginRuntimeURL
		}
		if next.Path != "" && next.Path != "/" {
			return nil, nil, errLoginRuntimeURL
		}
		if next.RawQuery != "" || next.ForceQuery {
			return nil, nil, errLoginRuntimeURL
		}
		upgradeHopToHTTPS(&next)
		origin, oerr := runtimeOriginOf(&next, false)
		if oerr != nil || origin != rt.portalOrigin {
			return nil, nil, errLoginRuntimeURL
		}
	}
	if err := rt.checkApprovedTarget(&next, true); err != nil {
		return nil, nil, err
	}
	if rt.csrfCookie != "" {
		if rt.noProtectedTracking() {
			return nil, nil, errLoginRuntimeSecret
		}
		csrfValues := rt.csrfProtectedValues()
		if containsProtectedValue(next.String(), csrfValues) ||
			(raw != nil && containsProtectedValue(raw.String(), csrfValues)) {
			return nil, nil, errLoginRuntimeSecret
		}
	}
	if rt.landingQuery != "" {
		if rt.noProtectedTracking() {
			return nil, nil, errLoginRuntimeSecret
		}
		_, values := rt.protectedValues()
		if !rt.portalOriginMatches(&next) {
			clean, _ := stripQueryFromURL(&next, rt.landingQuery)
			next = *clean
			if containsProtectedValue(next.String(), values) {
				return nil, nil, errLoginRuntimeSecret
			}
		}
		if raw != nil && !rt.portalOriginMatches(raw) {
			clean, _ := stripQueryFromURL(raw, rt.landingQuery)
			raw = clean
			if containsProtectedValue(raw.String(), values) {
				return nil, nil, errLoginRuntimeSecret
			}
		}
	}
	return &next, raw, nil
}

// recordRedirect authorises one redirect target the runtime approved: the raw
// Location form and the upgraded form both lead to the same one-use record.
func (rt *loginRuntime) recordRedirect(raw, next *url.URL, aliases ...string) {
	rec := &authorizedTarget{target: next}
	keys := make([]string, 0, 4+len(aliases))
	for _, alias := range aliases {
		if alias != "" {
			keys = append(keys, alias)
		}
	}
	add := func(u *url.URL) {
		if u == nil {
			return
		}
		key := u.String()
		if key != "" {
			keys = append(keys, key)
		}
		// A provider receives the sanitized Location and may ask for it next:
		// that alias must authorize the same one-use target that carries the
		// secret query.
		if clean := rt.sanitizedURL(key); clean != "" {
			keys = append(keys, clean)
		}
	}
	add(raw)
	add(next)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for _, key := range keys {
		rt.redirects[key] = rec
	}
}

// unkeyedTarget reports whether an unkeyed request may be sent: it must be the
// approved start or a redirect target the runtime itself authorised, and an
// authorisation is spent by the request it lets through.
func (rt *loginRuntime) unkeyedTarget(u *url.URL) (*url.URL, bool) {
	if err := rt.checkBareURL(u); err != nil {
		return nil, false
	}
	key := u.String()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rec, ok := rt.redirects[key]
	if !ok {
		if rt.start != "" && key == rt.start {
			return u, true
		}
		return nil, false
	}
	for k, v := range rt.redirects {
		if v == rec {
			delete(rt.redirects, k)
		}
	}
	return rec.target, true
}

// checkBareURL rejects what no attempt request may carry: userinfo, an opaque
// URL, a fragment or an empty host. A plain http URL is not upgraded here.
func (rt *loginRuntime) checkBareURL(u *url.URL) error {
	if u == nil || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return errLoginRuntimeURL
	}
	if u.Fragment != "" || u.RawFragment != "" {
		return errLoginRuntimeURL
	}
	return nil
}

// validRuntimeRoute checks a declared route: a key, a closed method and an
// exact or templated absolute path with no query, fragment or traversal. A
// `{name}` template may stand as one whole segment and an HTML reply may be
// declared on a provider GET route or an approved TARA POST page route; a
// partial brace, an empty name or a repeated name is refused.
func validRuntimeRoute(r authn.Route, provider bool, origin string) bool {
	if r.Key == "" {
		return false
	}
	switch r.Method {
	case http.MethodGet, http.MethodPost, http.MethodPut:
	default:
		return false
	}
	if r.Path == "" || !strings.HasPrefix(r.Path, "/") || strings.HasPrefix(r.Path, "//") {
		return false
	}
	if strings.ContainsAny(r.Path, "?#") {
		return false
	}
	if !provider && strings.ContainsAny(r.Path, "{}") {
		return false
	}
	if r.HTML {
		if !provider {
			return false
		}
		switch r.Method {
		case http.MethodGet:
		case http.MethodPost:
			if !approvedRuntimeHTMLPostRoute(origin, r) {
				return false
			}
		default:
			return false
		}
	}
	if pathArgProblem(r.Path) != "" {
		return false
	}
	for _, segment := range strings.Split(r.Path, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

// approvedRuntimeHTMLPostRoute reports whether r is one of the three TARA
// POST operations whose reply is an HTML page.
func approvedRuntimeHTMLPostRoute(origin string, r authn.Route) bool {
	if origin != defaultTARABase {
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

// declaredRuntimeOrigin parses a declared origin: an exact origin with no
// userinfo, path, query or fragment, https (or loopback http only under the
// test override) and the effective port of its scheme at most. The canonical
// form is lower-cased and drops the default port.
func declaredRuntimeOrigin(raw string, allowInsecure bool) (string, error) {
	if raw == "" {
		return "", errLoginRuntimeArgs
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return "", errLoginRuntimeArgs
	}
	if u.User != nil || u.Opaque != "" || u.Path != "" || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.RawFragment != "" || strings.Contains(raw, "#") {
		return "", errLoginRuntimeArgs
	}
	return runtimeOriginOf(u, allowInsecure)
}

// runtimeOriginOf returns the canonical origin of a bare URL: lower-case
// scheme and host, the explicit port kept unless it is the effective port of
// the scheme. Only https (or loopback http under the test override) is
// accepted.
func runtimeOriginOf(u *url.URL, allowInsecure bool) (string, error) {
	if u == nil || u.Host == "" || u.Hostname() == "" {
		return "", errLoginRuntimeURL
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", errLoginRuntimeURL
	}
	defaultPort := ""
	switch scheme {
	case "https":
		defaultPort = "443"
	case "http":
		if !allowInsecure || !loopbackHost(host) {
			return "", errLoginRuntimeURL
		}
		defaultPort = "80"
	default:
		return "", errLoginRuntimeURL
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", errLoginRuntimeURL
		}
		port = strconv.Itoa(n)
		if port == defaultPort {
			port = ""
		}
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host, nil
}

// loopbackHost reports whether host is a loopback address or localhost, the
// only hosts an http origin may name under the test override.
func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// recheckInputs rechecks the pinned owner contact and the guarded attempt's
// authorization before a transmission of personal data: once Inputs has
// handed personal data to the provider, every request of the attempt rechecks
// them first.
func (rt *loginRuntime) recheckInputs(ctx context.Context) error {
	if rt == nil || rt.inputs == nil || !rt.inputsSeen.Load() {
		return nil
	}
	if err := rt.recheckAuth(ctx); err != nil {
		return err
	}
	return rt.inputs.recheck(ctx)
}

// recheckAuth runs the guarded attempt's authorization recheck, when one was
// installed.
func (rt *loginRuntime) recheckAuth(ctx context.Context) error {
	if rt == nil || rt.recheck == nil {
		return nil
	}
	if ctx == nil {
		return errLoginRuntimeContext
	}
	if err := ctx.Err(); err != nil {
		return errLoginRuntimeOver
	}
	return rt.recheck(ctx)
}

// Inputs serves the pinned inputs of the selected push, rechecking the owner
// contact before handing personal data to the provider. A QR push receives
// neither value and never reads the owner record.
func (rt *loginRuntime) Inputs(ctx context.Context) (authn.Input, error) {
	if rt == nil || rt.inputs == nil {
		return authn.Input{}, errLoginRuntimeArgs
	}
	if ctx == nil {
		return authn.Input{}, errLoginRuntimeContext
	}
	opCtx, closeScope, err := rt.scope(ctx)
	if err != nil {
		return authn.Input{}, err
	}
	defer closeScope()
	if rt.inputs.method != LoginSmartIDQR {
		if err := rt.recheckAuth(opCtx); err != nil {
			return authn.Input{}, err
		}
		if err := rt.inputs.recheck(opCtx); err != nil {
			return authn.Input{}, err
		}
		// The store lookup may have taken time: recheck the deadline and
		// cancellation before delivering anything.
		if !rt.clock.Now().Before(rt.deadline) {
			return authn.Input{}, errLoginRuntimeExpired
		}
		if rt.closed.Load() || rt.ctx == nil || rt.ctx.Err() != nil || opCtx.Err() != nil {
			return authn.Input{}, errLoginRuntimeOver
		}
	}
	in, err := rt.inputs.input()
	if err != nil {
		return authn.Input{}, err
	}
	if !rt.inputsSeen.CompareAndSwap(false, true) {
		return authn.Input{}, errLoginRuntimeUsed
	}
	return in, nil
}

// checkBrowserLaunch validates one provider's browser launch against the
// attempt's approved origins, the selected method and the value bounds. The
// challenge is always generated by the controller, never by the provider.
func (rt *loginRuntime) checkBrowserLaunch(launch *authn.BrowserLaunch) error {
	if launch == nil || rt.browser == nil {
		return errBrowserArgs
	}
	if launch.Origin == "" || !boundedBrowserText(launch.Origin) {
		return errBrowserArgs
	}
	origin, err := declaredRuntimeOrigin(launch.Origin, rt.allowInsecure)
	if err != nil {
		return errBrowserArgs
	}
	if !rt.browserOrigins[origin] {
		return errBrowserArgs
	}
	if !validBrowserPath(launch.Path) {
		return errBrowserArgs
	}
	if !validBrowserToken(launch.SessionToken) || !boundedBrowserText(launch.State) {
		return errBrowserArgs
	}
	if !validLoginMethod(launch.Method) || launch.Method != rt.browser.method {
		return errBrowserArgs
	}
	launch.Origin = origin
	return nil
}

// Browser runs one approved browser interaction and waits for its one result,
// the launch deadline or cancellation of the attempt.
func (rt *loginRuntime) Browser(ctx context.Context, launch authn.BrowserLaunch) (authn.BrowserResult, error) {
	if rt == nil {
		return authn.BrowserResult{}, errLoginRuntimeArgs
	}
	if ctx == nil {
		return authn.BrowserResult{}, errLoginRuntimeContext
	}
	if ctx.Err() != nil {
		return authn.BrowserResult{}, errLoginRuntimeOver
	}
	if rt.browser == nil {
		return authn.BrowserResult{}, errLoginRuntimeBrowser
	}
	if rt.closed.Load() || rt.ctx == nil || rt.ctx.Err() != nil {
		return authn.BrowserResult{}, errLoginRuntimeOver
	}
	if !rt.clock.Now().Before(rt.deadline) {
		return authn.BrowserResult{}, errLoginRuntimeExpired
	}
	if err := rt.checkBrowserLaunch(&launch); err != nil {
		return authn.BrowserResult{}, err
	}
	until := launch.Until
	if until.IsZero() || until.After(rt.browser.deadline) {
		until = rt.browser.deadline
	}
	if until.After(rt.deadline) {
		until = rt.deadline
	}
	now := rt.clock.Now()
	if ctx.Err() != nil || rt.closed.Load() || rt.ctx.Err() != nil {
		return authn.BrowserResult{}, errLoginRuntimeOver
	}
	if !now.Before(rt.deadline) || until.IsZero() || !now.Before(until) {
		return authn.BrowserResult{}, errBrowserExpired
	}
	ready, err := rt.browser.begin(launch, until)
	if err != nil {
		return authn.BrowserResult{}, err
	}
	timer := rt.clock.After(until.Sub(now))
	select {
	case <-ready:
		return rt.browser.take(), nil
	case <-ctx.Done():
		rt.browser.retire()
		return authn.BrowserResult{}, errLoginRuntimeOver
	case <-rt.ctx.Done():
		rt.browser.retire()
		return authn.BrowserResult{}, errLoginRuntimeOver
	case <-rt.browser.stopped():
		rt.browser.retire()
		return authn.BrowserResult{}, errBrowserClosed
	case <-timer:
		if res := rt.browser.take(); res.Challenge != "" {
			return res, nil
		}
		rt.browser.retire()
		return authn.BrowserResult{}, errBrowserExpired
	}
}

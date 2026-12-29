package tara

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// svc is one service as the core holds it: the plugin, the identity interface
// it may implement, and everything the core knows about its session. These
// fields are fixed by docs/plan/E3-core.md: a later task adds behaviour, not a
// field.
type svc struct {
	def     Service
	ident   IdentityService // nil when def does not implement it
	refresh Refresher       // nil unless def implements Renew's refresher

	// policy is the compiled policy this service runs on, copied out of
	// Options.Policies by New; nil is the explicit test-only bare fixture
	// (login disabled, legacy maintenance defaults).
	policy *Policy

	mu          sync.Mutex // the state mutex: guards every field below
	gen         uint64     // moves whenever sess is replaced or removed
	state       State
	reason      string
	expireCause expiryCause // internal cause of the last expiry, guarded by mu
	sess        *session    // non-nil only in StateConnected and StateRecovering
	principal   *Actor
	lastErr     Code
	login       *loginAttempt
	closing     bool // Close was called: admit nothing

	pending []*job // waiting agent operations, oldest first, at most QueueSize
	running *job

	cardChecks       []*storedCheckReq // waiting worker-serialized session checks
	cardCheckCurrent *storedCheckReq   // the check the worker is running now

	needRecover     bool         // a liveness check of a restored session is due
	needDiscover    bool         // the actor list should be re-read
	discoverWaiters []chan error // Rediscover callers; each channel has capacity 1

	refreshRetryAt time.Time     // zero: no retry pending
	refreshBackoff time.Duration // last delay used
	recoverRetryAt time.Time
	recoverBackoff time.Duration

	// The background care change-detection pass, guarded by the state mutex and
	// bound to one session generation (E19-T10f).
	careDue       time.Time       // when the next pass is due; zero when none is scheduled
	careStart     time.Time       // when the current pass started
	careRemaining []string        // actor ids left in the current pass
	careTried     map[string]bool // actors already attempted in the current pass
	careActive    bool            // a pass is in progress
	careRosterOK  bool            // a principal-scoped discovery succeeded in this generation

	// What is in memory but not yet in the store. Memory is always changed
	// first; a failed write leaves the flag set and is retried.
	expiryDirty    bool
	cookiesDirty   bool
	unsettledDirty bool
	persistRetryAt time.Time

	wake chan struct{} // capacity 1
}

// session is one portal session: the cookies, the HTTP client that carries
// them, and the times we know about it. Every field is guarded by the state
// mutex of the service the session belongs to.
type session struct {
	gen         uint64
	jar         *Jar
	httpc       *http.Client
	userAgent   string
	logger      *slog.Logger // the core's logger for block warnings; nil in a bare test session
	expiresAt   time.Time
	expiryBasis string // reported, estimated or capped
	// refreshedAt is when the portal last extended the session; it is not the
	// same as expiresAt moving, which liveness also does.
	refreshedAt time.Time
	// nextRefreshAt is when the next maintenance action is due (a Renew
	// refresh or a Probe liveness check), and nextRefreshSet says whether one
	// is scheduled at all: the zero time is never a "due now" action.
	nextRefreshAt  time.Time
	nextRefreshSet bool
	binding        string
	authAt         time.Time
	// unsettledSince is when an identity switch became ambiguous; zero when the
	// session is not flagged.
	unsettledSince time.Time
	// unsettledCheckPrev and unsettledCheckLast are the two latest session
	// checks that gave no verdict; a zero time means there is no such check.
	unsettledCheckPrev time.Time
	unsettledCheckLast time.Time
	// landingHeader, landingQuery, landingValue, constantHeaders and the CSRF
	// pair are the portal's declared headers and secrets. landingValue and the
	// CSRF cookie value are secrets with the same protection as a cookie: never
	// logged, shown to the plugin or put into an error. portalOrigin binds them
	// to the origin they were captured from.
	landingHeader   string
	landingQuery    string
	landingValue    string
	filterValues    []string
	portalOrigin    string
	constantHeaders []ConstantHeader
	csrfCookie      string
	csrfHeader      string
}

// job is one agent operation on its way to the worker.
type job struct {
	ctx     context.Context // the caller's
	gen     uint64
	actorID string
	hooks   RunHooks
	fn      func(ctx context.Context, op *Op) (any, error)
	done    chan jobResult // capacity 1
	// abandoned is set under svc.mu when the caller stopped waiting for a running job.
	abandoned bool
}

// jobResult is what the worker tells the caller of a job.
type jobResult struct {
	result  any
	subject Actor
	err     error
	// rejected: the job was failed while it was still in pending. Nobody has
	// called a hook for it; Run calls hooks.Reject.
	rejected bool
}

// The worker's possible actions, in the priority order of E3-T14.
type action int

const (
	actWait action = iota
	actExit
	actRecover
	actPersist
	actRefresh
	actDiscover
	actJob
)

// loginPin is the enrolled identity captured before a guarded login attempt:
// the stable registry person reference and the exact service principal id.
type loginPin struct {
	personID    int64
	principalID string
}

// loginAttempt is one login in flight. Its fields are guarded by the state
// mutex of the service the attempt belongs to.
type loginAttempt struct {
	id            string // 16 random bytes, hex
	gen           uint64 // svc.gen when the attempt began
	cancel        context.CancelFunc
	view          LoginView
	offer         authn.Offer                              // the selected offer pinned at admission
	pin           *loginPin                                // expected enrolled person of a guarded attempt
	cardPIN       []byte                                   // newly entered owner card PIN1, cleared when the attempt ends
	cardResult    string                                   // fixed display result of the card proof, guarded by mu
	cardStop      string                                   // fixed terminal stop classification of the proof, guarded by mu
	push          *loginPushInputs                         // pinned owner push inputs, nil when none
	pushRevision  int64                                    // pinned owner contact revision of a stored push, 0 otherwise
	starterID     int64                                    // starter token id of an agent attempt
	auditID       int64                                    // open login-completion audit row of a new agent attempt
	auditClosed   bool                                     // the completion audit row completed successfully
	auditOutcome  string                                   // original outcome of a closure that has not succeeded yet
	auditVerified string                                   // original verified actor of that closure
	auditFinish   func(int64, string, string, int64) error // defaults to the store's AuditFinish
	browser       *browserController                       // one browser controller per attempt
	startedAt     int64                                    // Unix time the attempt started, for guarded tool stops
}

// publish runs fn under the state mutex, and only while gen is still the
// service's generation: work started for a session that has since been
// replaced must not change anything. fn runs with the mutex held, so it must
// not lock svc.mu again and must not call publish. A stale generation changes
// nothing and reports ran == false.
func (s *svc) publish(gen uint64, fn func() error) (ran bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen != gen {
		return false, nil
	}
	return true, fn()
}

// admitLocked is the rule of contracts section 8 that binds the admin methods:
// once Close has been called, nothing writes to the store. Call it with s.mu
// held; it returns the error the caller hands back.
func (s *svc) admitLocked() error {
	if s.closing {
		return Errf(CodeNotConnected, "shutting down")
	}
	return nil
}

// copiedPolicy returns a policy that shares no slice with the one the caller
// holds: the cookie rules and the login bindings, with every list inside each
// binding, become new ones. An authentication provider is an immutable
// declaration and travels as it is.
func copiedPolicy(p Policy) Policy {
	out := p
	if p.Cookies != nil {
		out.Cookies = append([]CookieRule(nil), p.Cookies...)
	}
	if p.ConstantHeaders != nil {
		out.ConstantHeaders = append([]ConstantHeader(nil), p.ConstantHeaders...)
	}
	if p.Login.Bindings != nil {
		out.Login.Bindings = make([]authn.Binding, len(p.Login.Bindings))
		for i, b := range p.Login.Bindings {
			out.Login.Bindings[i] = copiedBinding(b)
		}
	}
	return out
}

// copiedBinding copies one declared binding and the lists it holds.
func copiedBinding(b authn.Binding) authn.Binding {
	out := b
	if b.Allowed != nil {
		out.Allowed = append([]authn.Method(nil), b.Allowed...)
	}
	if b.Routes != nil {
		out.Routes = append([]authn.Route(nil), b.Routes...)
	}
	if b.ProviderRoutes != nil {
		out.ProviderRoutes = make([]authn.OriginRule, len(b.ProviderRoutes))
		for i, rule := range b.ProviderRoutes {
			if rule.Routes != nil {
				rule.Routes = append([]authn.Route(nil), rule.Routes...)
			}
			out.ProviderRoutes[i] = rule
		}
	}
	return out
}

// careWork is the snapshot one worker-local care check starts from: the
// session and generation it may act on, the service principal and whether the
// state mutex saw the session unsettled.
type careWork struct {
	sess      *session
	gen       uint64
	principal Actor
	unsettled bool
	dirty     bool
}

// snapshotCare copies the current connected session, generation and principal
// for one worker-local care check. A closing or replaced session is refused
// without any portal traffic.
func (s *svc) snapshotCare(gen uint64) (careWork, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closing:
		return careWork{}, Errf(CodeNotConnected, "shutting down")
	case s.gen != gen || s.sess == nil || s.state != StateConnected:
		return careWork{}, Errf(CodeNotConnected, "session changed")
	case s.principal == nil || s.principal.ID == "":
		return careWork{}, Errf(CodeBadRequest, "principal is required")
	}
	return careWork{
		sess:      s.sess,
		gen:       gen,
		principal: *s.principal,
		unsettled: !s.sess.unsettledSince.IsZero(),
		dirty:     s.dirtyLocked(),
	}, nil
}

// careGeneration reports whether gen and sess still name the service's
// session, independently of shutdown, and whether the service is closing.
func (s *svc) careGeneration(gen uint64, sess *session) (current, closing bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen == gen && s.sess == sess, s.closing
}

// careLive reports whether gen and sess still name the service's live
// connected session and whether that session is flagged unsettled. It takes
// the state mutex and changes nothing.
func (s *svc) careLive(gen uint64, sess *session) (live, unsettled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	live = s.gen == gen && s.sess == sess && s.state == StateConnected && !s.closing
	unsettled = sess != nil && !sess.unsettledSince.IsZero()
	return live, unsettled
}

// signal wakes the worker. It never blocks.
func (s *svc) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// failPending empties s.pending, giving every job jobResult{err: err,
// rejected: true}. Call it with s.mu held. It never blocks: done has capacity
// 1 and is written once.
func (s *svc) failPending(err error) {
	for _, j := range s.pending {
		j.done <- jobResult{err: err, rejected: true}
	}
	s.pending = nil
}

// localCardAdapter is the optional provider capability that supplies the
// tested local-card offer and its issuer routes. The core only asks for it
// when a service is enabled and opted in with a configured card signer.
type localCardAdapter interface {
	LocalCardOffer() (authn.Offer, bool)
	LocalCardOrigin() string
	LocalCardRoutes() []authn.Route
}

// localCardRouteOriginAdapter is the optional provider capability that names
// a provider-route origin other than the signing origin of the local card.
type localCardRouteOriginAdapter interface {
	LocalCardRouteOrigin() string
}

// cardRouteSnapshot is the immutable card origin and routes captured with the
// offer snapshot in Core.New. origin binds the proof; routeOrigin names the
// origin of the declared card routes, defaulting to origin when absent.
type cardRouteSnapshot struct {
	origin      string
	routeOrigin string
	routes      []authn.Route
}

// offerSnapshot is the immutable per-service offer and card-route snapshot
// built once in Core.New.
type offerSnapshot struct {
	offers     []authn.Offer
	cardRoutes map[string]cardRouteSnapshot
}

// offerList returns the effective offers of s, kept for callers that only
// need the offer list.
func (s *svc) offerList(allowCard bool) []authn.Offer {
	return s.offerSnapshot(allowCard).offers
}

// offerSnapshot builds fresh deep copies of the effective login offers and the
// card adapter routes for one service. Local-card offers come only from the
// tested adapter and are intersected with Binding.Allowed.
func (s *svc) offerSnapshot(allowCard bool) offerSnapshot {
	if s.policy == nil {
		return offerSnapshot{}
	}
	var out []authn.Offer
	var cardRoutes map[string]cardRouteSnapshot
	for _, b := range s.policy.Login.Bindings {
		if b.Provider == nil {
			continue
		}
		providerID := b.Provider.ID()
		for _, o := range b.Provider.Offers() {
			if o.Binding != b.Key || o.Provider != providerID {
				continue
			}
			if o.LocalCard {
				// A local-card offer is only ever taken from the tested adapter.
				continue
			}
			if !loginMethodAllowed(b.Allowed, o.Method) {
				continue
			}
			if !loginOfferVisible(o) {
				continue
			}
			out = append(out, copyLoginOffer(o))
		}
		if !allowCard {
			continue
		}
		adapter, ok := b.Provider.(localCardAdapter)
		if !ok {
			continue
		}
		offer, ok := adapter.LocalCardOffer()
		if !ok || offer.Binding != b.Key || offer.Provider != providerID ||
			offer.Method != authn.MethodIDCard || offer.Input != authn.InputNone ||
			offer.Surface != authn.SurfaceNone || !offer.LocalCard {
			continue
		}
		if !loginMethodAllowed(b.Allowed, offer.Method) {
			continue
		}
		origin := adapter.LocalCardOrigin()
		routes := adapter.LocalCardRoutes()
		if origin == "" || len(routes) == 0 {
			continue
		}
		routeOrigin := origin
		if adapterRoute, ok := b.Provider.(localCardRouteOriginAdapter); ok {
			routeOrigin = adapterRoute.LocalCardRouteOrigin()
			if routeOrigin == "" {
				continue
			}
		}
		duplicate := false
		for _, existing := range out {
			if existing.Binding == offer.Binding && existing.Method == offer.Method {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		out = append(out, copyLoginOffer(offer))
		if cardRoutes == nil {
			cardRoutes = make(map[string]cardRouteSnapshot)
		}
		copiedRoutes := make([]authn.Route, len(routes))
		copy(copiedRoutes, routes)
		cardRoutes[b.Key] = cardRouteSnapshot{origin: origin, routeOrigin: routeOrigin, routes: copiedRoutes}
	}
	return offerSnapshot{offers: out, cardRoutes: cardRoutes}
}

// loginMethodAllowed reports whether one binding's allowed list names m.
func loginMethodAllowed(allowed []authn.Method, m authn.Method) bool {
	for _, a := range allowed {
		if a == m {
			return true
		}
	}
	return false
}

// loginOfferVisible hides the browser-only forms until their epic enables
// them. Local-card visibility is decided separately with the card-offer
// eligibility filter.
func loginOfferVisible(o authn.Offer) bool {
	if o.Surface == authn.SurfaceWidget || o.Surface == authn.SurfaceRedirect {
		return false
	}
	return true
}

// copyLoginOffer copies an offer and its nested choices slice.
func copyLoginOffer(o authn.Offer) authn.Offer {
	out := o
	if o.Choices != nil {
		out.Choices = append([]authn.Method(nil), o.Choices...)
	}
	return out
}

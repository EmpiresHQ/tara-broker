package tara

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
)

// Core is the broker: one worker per service, each with its own session.
type Core struct {
	opts          Options
	clock         Clock
	svcs          map[string]*svc
	order         []string                                // service names in Options.Services order
	offers        map[string][]authn.Offer                // immutable offer snapshot per service
	cardOffers    map[string][]authn.Offer                // snapshot with the local-card offer included
	cardRoutes    map[string]map[string]cardRouteSnapshot // service -> binding -> card snapshot
	cardServices  map[string]bool                         // services named by -card-services
	cardBindings  map[string]bool                         // services whose policy offers local card login
	platforms     *PlatformIndex
	workCtx       context.Context // cancelled when the shutdown grace is over
	cancelWork    context.CancelFunc
	wg            sync.WaitGroup // workers and login goroutines
	closeOnce     sync.Once
	switchTimeout time.Duration // SwitchTimeout; tests shorten it
	shutdownGrace time.Duration // ShutdownGrace; tests shorten it

	// rosterMu guards rosterPending: services whose time-jump readiness reset
	// failed and whose recovery must retry that reset before being accepted.
	rosterMu      sync.Mutex
	rosterPending map[string]bool

	// cardMu guards the one shared automatic or assistant card attempt.
	cardMu        sync.Mutex
	cardService   string
	cardAttemptID string

	// restoreMu guards restored: stored sessions are restored once per
	// locked-to-unlocked transition, on the workers Start already launched.
	restoreMu sync.Mutex
	restored  bool
}

func (c *Core) locked() bool {
	return c != nil && c.opts.Locked != nil && c.opts.Locked()
}

// Wake signals every service worker after the public lock opens.
func (c *Core) Wake() {
	if c == nil {
		return
	}
	for _, name := range c.order {
		if s := c.svcs[name]; s != nil {
			s.signal()
		}
	}
}

// A *Core is what the router and the dashboard take.
var _ Broker = (*Core)(nil)

// The durable card reconnect state values and the fixed stop codes the core
// writes. They mirror docs/plan/contracts.md section 9 and carry no secrets.
const (
	cardStateOff       = "off"
	cardStateEnrolled  = "enrolled"
	cardStateEligible  = "eligible"
	cardStateSuspended = "suspended"

	cardStopCancelled    = "cancelled"
	cardStopOwnerChanged = "owner_changed"
	cardStopUnreadable   = "unreadable"
)

// errCardNotEligible is the internal refusal of a card attempt whose durable
// enrollment, helper capability or expiry evidence no longer permits it.
var errCardNotEligible = errors.New("card login is not eligible")

// cardAvailable reports whether a compatible helper and a card-capable binding
// exist for the service, independent of the switch.
func (c *Core) cardAvailable(service string) bool {
	return c != nil && c.opts.Card != nil && service != "" && c.cardBindings[service]
}

// cardCapable reports whether local card login is switched on for service: by
// the stored dashboard switch or by -card-services, with a compatible helper.
func (c *Core) cardCapable(service string) bool {
	if !c.cardAvailable(service) {
		return false
	}
	if c.cardServices[service] {
		return true
	}
	if c.opts.Store == nil {
		return false
	}
	on, err := c.opts.Store.CardEnabled(service)
	return err == nil && on
}

// cardOffersFor returns the offer snapshot that matches the current switch.
func (c *Core) cardOffersFor(service string) []authn.Offer {
	if c.cardCapable(service) {
		return c.cardOffers[service]
	}
	return c.offers[service]
}

// storedCardState reads one service's durable card enrollment. A missing
// service row is reported as no known enrollment.
func (c *Core) storedCardState(service string) (store.CardState, bool, error) {
	if c == nil || c.opts.Store == nil || service == "" {
		return store.CardState{}, false, nil
	}
	card, err := c.opts.Store.CardState(service)
	if errors.Is(err, store.ErrNotFound) {
		return store.CardState{}, false, nil
	}
	if err != nil {
		return store.CardState{}, false, err
	}
	return card, true, nil
}

// suspendCardIfActive records one durable suspension of an enrolled or
// eligible service without touching an already suspended stop or an off state.
func (c *Core) suspendCardIfActive(service, stop string) error {
	card, known, err := c.storedCardState(service)
	if err != nil || !known {
		return err
	}
	if card.State != cardStateEnrolled && card.State != cardStateEligible {
		return nil
	}
	card.State = cardStateSuspended
	card.Stop = stop
	return c.opts.Store.SetCardState(service, card)
}

// suspendIncompatibleCard suspends an active enrollment after an automatic
// attempt proved a different principal than the enrolled owner key. The owner
// key itself is preserved.
func (c *Core) suspendIncompatibleCard(service, verifiedID string) error {
	card, known, err := c.storedCardState(service)
	if err != nil || !known {
		return err
	}
	if card.State != cardStateEnrolled && card.State != cardStateEligible {
		return nil
	}
	if card.Owner == "" || (verifiedID != "" && card.Owner == verifiedID) {
		return nil
	}
	card.State = cardStateSuspended
	card.Stop = cardStopOwnerChanged
	return c.opts.Store.SetCardState(service, card)
}

// cardEligibilityError checks the current enabled service, helper capability,
// durable eligibility and enrolled owner key through the registry guard. It
// returns errCardNotEligible for any refusal that is not a storage failure.
func (c *Core) cardEligibilityError(service string, pin *loginPin) error {
	if !c.cardCapable(service) {
		return errCardNotEligible
	}
	enabled, err := c.opts.Store.ServiceEnabled(service)
	if err != nil {
		return err
	}
	if !enabled {
		return errCardNotEligible
	}
	card, known, err := c.storedCardState(service)
	if err != nil {
		return err
	}
	if !known || card.State != cardStateEligible || card.Owner == "" || card.Stop != "" {
		return errCardNotEligible
	}
	if pin == nil || card.Owner != pin.principalID {
		return errCardNotEligible
	}
	resolved, err := c.pinLoginPerson(service, card.Owner)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errCardNotEligible
		}
		return err
	}
	if resolved.personID != pin.personID || resolved.principalID != pin.principalID {
		return errCardNotEligible
	}
	return nil
}

// admitAutomaticCard applies the admission guard of an automatic card login:
// enabled service, helper capability, durable eligibility and the exact
// enrolled owner resolved through the registry guard.
func (c *Core) admitAutomaticCard(service string) (*loginPin, error) {
	if !c.cardCapable(service) {
		return nil, Errf(CodeBadRequest, loginErrSourceUnavailable)
	}
	enabled, err := c.opts.Store.ServiceEnabled(service)
	if err != nil {
		return nil, Errf(CodeStorage, "could not check the login authorization")
	}
	if !enabled {
		return nil, Errf(CodeBadRequest, loginErrSourceUnavailable)
	}
	card, known, err := c.storedCardState(service)
	if err != nil {
		return nil, Errf(CodeStorage, "could not check the login authorization")
	}
	if !known || card.State != cardStateEligible || card.Owner == "" || card.Stop != "" {
		return nil, Errf(CodeBadRequest, loginErrSourceUnavailable)
	}
	pin, perr := c.pinLoginPerson(service, card.Owner)
	if perr != nil {
		if errors.Is(perr, store.ErrNotFound) {
			return nil, Errf(CodeBadRequest, loginErrSourceUnavailable)
		}
		return nil, Errf(CodeStorage, "could not check the login authorization")
	}
	return pin, nil
}

// New validates the options and builds one svc per service, disabled.
func New(opts Options) (*Core, error) {
	if opts.Store == nil {
		return nil, Errf(CodeBadRequest, "store is required")
	}
	if len(opts.Services) == 0 {
		return nil, Errf(CodeBadRequest, "at least one service is required")
	}

	c := &Core{
		opts:          opts,
		clock:         opts.Clock,
		svcs:          make(map[string]*svc, len(opts.Services)),
		rosterPending: make(map[string]bool),
		switchTimeout: SwitchTimeout,
		shutdownGrace: ShutdownGrace,
	}
	if c.clock == nil {
		c.clock = RealClock{}
	}
	if c.opts.Transport == nil {
		c.opts.Transport = http.DefaultTransport
	}
	if c.opts.TARABase == "" {
		c.opts.TARABase = "https://tara.ria.ee"
	}
	if c.opts.GovSSOHost == "" {
		c.opts.GovSSOHost = "govsso.ria.ee"
	}
	if c.opts.Logger == nil {
		c.opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	for _, def := range opts.Services {
		if err := ValidateService(def, opts.AllowInsecureHTTP); err != nil {
			return nil, err
		}
		name := def.Name()
		if name == "" {
			return nil, Errf(CodeBadRequest, "service has no name")
		}
		if _, duplicate := c.svcs[name]; duplicate {
			return nil, Errf(CodeBadRequest, "duplicate service name %q", name)
		}
		s := &svc{def: def, state: StateDisabled, wake: make(chan struct{}, 1)}
		if ident, ok := def.(IdentityService); ok {
			s.ident = ident
		}
		if refresher, ok := def.(Refresher); ok {
			s.refresh = refresher
		}
		c.svcs[name] = s
		c.order = append(c.order, name)
	}

	// A non-nil policy map must cover the services exactly and hold a policy
	// that is valid on the origin of its own service: the compiled declarations
	// of contracts section 6 are checked again here, because the core runs on
	// them. A nil map is the explicit test-only bare fixture: no declarations,
	// login disabled and the legacy maintenance defaults.
	if opts.Policies != nil {
		if err := c.bindPolicies(opts.Policies); err != nil {
			return nil, err
		}
	}
	for _, name := range c.order {
		s := c.svcs[name]
		mode := Renew // the legacy bare fixture keeps the renewing default
		if s.policy != nil {
			mode = s.policy.Session.Mode
		}
		if mode == Renew && s.refresh == nil {
			return nil, Errf(CodeBadRequest, "service %q renews without a refresher", name)
		}
	}
	claims := make(map[string]PlatformClaims, len(c.order))
	for _, name := range c.order {
		if s := c.svcs[name]; s.policy != nil {
			claims[name] = s.policy.Platforms
		}
	}
	platforms, err := NewPlatformIndex(claims)
	if err != nil {
		return nil, err
	}
	c.platforms = platforms
	// Provider offers are immutable declarations: read them once before any
	// worker exists, so selection and status never call provider methods
	// while another goroutine may hold a service mutex.
	c.cardServices = make(map[string]bool, len(c.opts.CardServices))
	for _, name := range c.opts.CardServices {
		if name != "" {
			c.cardServices[name] = true
		}
	}
	c.offers = make(map[string][]authn.Offer, len(c.order))
	c.cardOffers = make(map[string][]authn.Offer, len(c.order))
	c.cardRoutes = make(map[string]map[string]cardRouteSnapshot, len(c.order))
	c.cardBindings = make(map[string]bool, len(c.order))
	for _, name := range c.order {
		base := c.svcs[name].offerSnapshot(false)
		full := c.svcs[name].offerSnapshot(true)
		if base.offers != nil {
			c.offers[name] = base.offers
		}
		if len(full.offers) > len(base.offers) {
			c.cardBindings[name] = true
			c.cardOffers[name] = full.offers
		}
		if len(full.cardRoutes) > 0 {
			c.cardRoutes[name] = full.cardRoutes
		}
	}

	c.workCtx, c.cancelWork = context.WithCancel(context.Background())
	return c, nil
}

// bindPolicies validates the policy map against the services it must cover and
// copies each entry into its service. The cover is checked in both directions
// first — the map must name every service and nothing else — and only then the
// declarations themselves, so a policy of a service the core does not have is
// reported as such whatever its contents are. A policy is stored as its own
// value, so no later change to the caller's map moves what the core runs on.
func (c *Core) bindPolicies(policies map[string]Policy) error {
	for _, name := range c.order {
		if _, declared := policies[name]; !declared {
			return Errf(CodeBadRequest, "service %q has no policy", name)
		}
	}
	for name := range policies {
		if _, known := c.svcs[name]; !known {
			return Errf(CodeBadRequest, "policy for unknown service %q", name)
		}
	}
	for _, name := range c.order {
		s := c.svcs[name]
		policy := policies[name]
		if err := ValidatePolicy(policy, s.def.Origin()); err != nil {
			return Errf(CodeBadRequest, "policy for service %q is invalid", name)
		}
		stored := copiedPolicy(policy)
		stored.Platforms = copyPlatformClaims(policy.Platforms)
		s.policy = &stored
	}
	return nil
}

// Start reads the stored state of every service first, and starts one worker
// per service only when every read succeeded: a core that half remembers its
// services is worse than one that does not start. Only the non-secret state is
// read while the broker is locked; stored sessions are restored on unlock. A
// stored session is not waited for here: the worker hands it to the portal's
// session check after Start has returned.
func (c *Core) Start() error {
	now := c.clock.Now()
	locked := c.locked()
	restored, err := c.readStoredServices(!locked, now)
	if err != nil {
		return err
	}
	if err := c.applyStoredServices(restored, now, !locked); err != nil {
		return err
	}
	if !locked {
		c.restoreMu.Lock()
		c.restored = true
		c.restoreMu.Unlock()
	}

	for _, name := range c.order {
		c.wg.Add(1)
		go c.worker(c.svcs[name])
	}
	return nil
}

// RestoreSessions restores the stored sessions after the owner unlocked the
// data key. It runs once per locked-to-unlocked transition, on the workers
// Start already launched; the unlock step retries it after a failed step.
func (c *Core) RestoreSessions() error {
	if c == nil {
		return nil
	}
	c.restoreMu.Lock()
	defer c.restoreMu.Unlock()
	if c.restored {
		return nil
	}
	now := c.clock.Now()
	restored, err := c.readStoredServices(true, now)
	if err != nil {
		return err
	}
	if err := c.applyStoredServices(restored, now, true); err != nil {
		return err
	}
	c.restored = true
	for _, name := range c.order {
		c.svcs[name].signal()
	}
	return nil
}

type storedServiceState struct {
	enabled   bool
	principal *Actor
	session   storedSession
	card      store.CardState
	cardKnown bool
}

func (c *Core) readStoredServices(withSessions bool, now time.Time) (map[string]storedServiceState, error) {
	restored := make(map[string]storedServiceState, len(c.order))
	for _, name := range c.order {
		enabled, err := c.opts.Store.ServiceEnabled(name)
		if err != nil {
			return nil, err
		}
		var principal *Actor
		p, err := c.opts.Store.LoadPrincipal(name)
		switch {
		case err == nil:
			// The store keeps an id and a name only: the kind and the relation
			// discovery learns are not remembered.
			principal = &Actor{ID: p.ID, Name: p.Name, Kind: "person"}
		case errors.Is(err, store.ErrNotFound):
			// Nobody has logged in to this service yet.
		default:
			return nil, err
		}
		found := storedServiceState{enabled: enabled, principal: principal}
		card, cardErr := c.opts.Store.CardState(name)
		switch {
		case cardErr == nil:
			found.card, found.cardKnown = card, true
		case errors.Is(cardErr, store.ErrNotFound):
		default:
			return nil, cardErr
		}
		if withSessions && enabled {
			portalOrigin := ""
			if s := c.svcs[name]; s != nil && s.def != nil {
				if canonical, _, ok := normalizeOrigin(s.def.Origin()); ok {
					portalOrigin = canonical
				}
			}
			found.session, err = readStoredSession(c.opts.Store, name, principal != nil, c.svcs[name].policy, portalOrigin, now)
			if err != nil {
				return nil, err
			}
		}
		restored[name] = found
	}
	return restored, nil
}

func (c *Core) applyStoredServices(restored map[string]storedServiceState, now time.Time, reconcile bool) error {
	for _, name := range c.order {
		s := c.svcs[name]
		got := restored[name]
		var dropErr error
		if reconcile && got.enabled && !got.session.decryptFailed {
			// A row nobody may use is removed before the worker starts, together
			// with the durable card transition its reason calls for. It is not a
			// read: a store that cannot take the write does not keep the daemon
			// from starting.
			removed, rerr := c.reconcileStartCardState(name, got.card, got.cardKnown,
				got.principal, got.session.drop, got.session.reason,
				got.session.provenHardCap, c.svcs[name].policy)
			if rerr != nil {
				dropErr = rerr
			}
			if removed && got.session.row != nil {
				got.session.row = nil
				got.session.reason = "expired"
			}
		} else if got.enabled && got.session.decryptFailed {
			// A value that cannot be decrypted keeps its row and its card state.
			// It is not expired and no automatic card attempt may treat it as
			// eligible.
			got.session.row = nil
			got.session.reason = "unreadable"
		} else if !got.enabled && got.session.drop {
			dropErr = c.opts.Store.DeleteSession(name)
		}
		if got.session.row != nil {
			// A new recovery generation starts with represented readiness cleared,
			// so cached actors of an earlier run cannot keep represented grants
			// effective while recovery is blocked or failing. A store that cannot
			// take the reset does not begin recovery at all.
			if err := c.opts.Store.ClearRosterReady(name); err != nil {
				return err
			}
		}
		s.mu.Lock()
		s.principal = got.principal
		switch {
		case !got.enabled:
			s.state = StateDisabled
			s.reason = ""
		case got.session.row != nil:
			// A session in the store is not trusted until recovery has checked
			// it, so the service is not connected yet.
			s.gen++
			sess, serr := c.sessionFromStored(s.gen, *got.session.row, now, s.policy)
			if serr != nil {
				s.mu.Unlock()
				return serr
			}
			s.sess = sess
			s.state = StateRecovering
			s.reason = ""
			s.needRecover = true
		default:
			s.state = StateNotConnected
			s.reason = got.session.reason
		}
		if dropErr != nil {
			s.lastErr = CodeStorage
		}
		s.mu.Unlock()
	}
	return nil
}

// adoptSession stores a session and its principal and makes the service
// connected, exactly as the end of a login does. It is the test hook E3-T8
// needs, and it does the work the login completion will do.
//
// The state mutex is held from the admission check through the store write and
// the publication, so that a concurrent Disable cannot delete the row this
// call is about to publish: the store and the memory tell the same story.
func (c *Core) adoptSession(service string, principal Actor, sess store.Session) error {
	s, ok := c.svcs[service]
	if !ok {
		return Errf(CodeBadRequest, "unknown service")
	}
	if principal.ID == "" {
		return Errf(CodeBadRequest, "principal is required")
	}
	if c.locked() {
		return Errf(CodeNotConnected, "%s", store.LockedMessage)
	}
	if sess.UserAgent == "" {
		sess.UserAgent = DefaultUserAgent
	}
	sess.Service = service
	now := c.clock.Now()
	binding, ok := resolveStoredBinding(service, sess.Binding, s.policy)
	if !ok {
		return Errf(CodeBadRequest, "session binding is not available")
	}
	sess.Binding = binding
	eff, basis, err := effectiveExpiry(s.policy, binding,
		unixOrZero(sess.ExpiresAt), storedSessionAnchor(sess), now)
	if err != nil {
		return err
	}
	if !eff.After(now) {
		return Errf(CodeNotConnected, "session expired")
	}
	sess.ExpiresAt = eff.Unix()

	s.mu.Lock()
	if unusable := s.admitLocked(); unusable != nil {
		s.mu.Unlock()
		return unusable // nothing writes to the store once Close was called
	}
	if err := c.opts.Store.SaveLogin(
		store.Principal{ID: principal.ID, Name: principal.Name}, sess); err != nil {
		s.mu.Unlock()
		return Errf(CodeStorage, "could not save the session")
	}
	s.gen++
	session, serr := c.sessionFromStored(s.gen, sess, now, s.policy)
	if serr != nil {
		s.mu.Unlock()
		return serr
	}
	session.applyExpiry(s.policy, eff, now, basis)
	adopted := principal
	s.sess = session
	s.principal = &adopted
	s.state = StateConnected
	s.reason = ""
	s.mu.Unlock()

	s.signal()
	return nil
}

// Statuses returns one Status per service, in Options.Services order.
func (c *Core) Statuses() []Status {
	statuses := make([]Status, 0, len(c.order))
	for _, name := range c.order {
		statuses = append(statuses, c.status(c.svcs[name]))
	}
	return statuses
}

// Status returns one service as the dashboard and the router see it.
func (c *Core) Status(service string) (Status, error) {
	s, ok := c.svcs[service]
	if !ok {
		return Status{}, Errf(CodeBadRequest, "unknown service")
	}
	return c.status(s), nil
}

// status copies the state of one service. The plugin's own strings are read
// before the mutex is taken: a plugin method is never called under it.
func (c *Core) status(s *svc) Status {
	name, title := s.def.Name(), s.def.Title()
	offers := copyOfferList(c.cardOffersFor(name))
	cardAvailable := c.cardAvailable(name)
	cardOn := c.cardCapable(name)
	cardForced := cardAvailable && c.cardServices[name]
	cardLocked := false
	if cardAvailable {
		if reporter, ok := c.opts.Card.(interface{ CardLocked() bool }); ok && reporter.CardLocked() {
			cardLocked = true
		}
	}
	card, cardKnown, cardErr := c.storedCardState(name)
	if cardErr != nil {
		cardKnown = false
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.state == StateDisabled {
		hasLocalCard := false
		for _, o := range offers {
			if o.LocalCard {
				hasLocalCard = true
				break
			}
		}
		if hasLocalCard {
			filtered := make([]authn.Offer, 0, len(offers))
			for _, o := range offers {
				if !o.LocalCard {
					filtered = append(filtered, o)
				}
			}
			offers = filtered
		}
	}
	status := Status{
		Offers:        offers,
		Service:       name,
		Title:         title,
		State:         s.state,
		LastError:     s.lastErr,
		CardAvailable: cardAvailable,
		CardOn:        cardOn,
		CardForced:    cardForced,
		CardLocked:    cardLocked,
	}
	if s.state == StateNotConnected {
		// contracts section 8: a reason belongs to not_connected and to nothing
		// else.
		status.Reason = s.reason
	}
	if s.principal != nil {
		principal := *s.principal
		status.Principal = &principal
	}
	if s.sess != nil {
		status.SessionGen = s.sess.gen
		status.ExpiresAt = s.sess.expiresAt
		status.RefreshedAt = s.sess.refreshedAt
		status.ExpiryBasis = s.sess.expiryBasis
		status.Unsettled = !s.sess.unsettledSince.IsZero()
	}
	if cardKnown {
		if card.State == cardStateSuspended {
			status.CardStop = card.Stop
		}
		if card.LastAt > 0 {
			status.CardLastAt = time.Unix(card.LastAt, 0)
			status.CardLastResult = card.LastResult
		}
		if s.state == StateNotConnected && card.State == cardStateEligible &&
			card.Owner != "" && cardOn && !c.locked() && s.reason != "unreadable" {
			status.CardEligible = true
		}
	}
	return status
}

// adminArgs validates what Enable and Disable are given: an audit row without
// an agent, or for a service that does not exist, must never be written.
func (c *Core) adminArgs(service, by string) (*svc, error) {
	if by == "" {
		return nil, Errf(CodeBadRequest, "agent is required")
	}
	s, ok := c.svcs[service]
	if !ok {
		return nil, Errf(CodeBadRequest, "unknown service")
	}
	return s, nil
}

// Enable records the service as enabled, with its audit row, in one
// transaction, and then lets the worker take over.
func (c *Core) Enable(service, by string) error {
	s, err := c.adminArgs(service, by)
	if err != nil {
		return err
	}
	now := c.clock.Now().Unix()

	s.mu.Lock()
	if cerr := s.admitLocked(); cerr != nil {
		s.mu.Unlock()
		return cerr
	}
	werr := c.opts.Store.SetServiceEnabled(service, true, &store.AuditRow{
		Kind: "admin", Agent: by, Service: service, Tool: "enable", Outcome: "ok", At: now,
	})
	if werr != nil {
		s.mu.Unlock()
		return Errf(CodeStorage, "could not save")
	}
	if s.state == StateDisabled {
		s.state = StateNotConnected
		s.reason = "never"
	}
	s.mu.Unlock()

	s.signal()
	return nil
}

// Disable records the service as disabled, deletes its session and audits the
// change in one transaction, and then forgets everything about the session in
// memory.
func (c *Core) Disable(service, by string) error {
	s, err := c.adminArgs(service, by)
	if err != nil {
		return err
	}
	if c.locked() {
		return Errf(CodeNotConnected, "%s", store.LockedMessage)
	}
	now := c.clock.Now().Unix()
	disabled := Errf(CodeNotConnected, "service disabled")

	s.mu.Lock()
	if cerr := s.admitLocked(); cerr != nil {
		s.mu.Unlock()
		return cerr
	}
	if werr := c.opts.Store.DisableService(service, &store.AuditRow{
		Kind: "admin", Agent: by, Service: service, Tool: "disable", Outcome: "ok", At: now,
	}); werr != nil {
		s.mu.Unlock()
		return Errf(CodeStorage, "could not save")
	}
	if s.login != nil {
		c.releaseCardAttempt(service, s.login.id)
		if loginAttemptActiveLocked(s, s.login) {
			c.recordCardCancellationLocked(s, s.login)
		}
		clearCardPIN(s.login)
		s.login.cancel()
		s.login = nil
	}
	s.gen++
	s.sess = nil
	s.state = StateDisabled
	s.reason = ""
	s.needRecover = false
	s.needDiscover = false
	s.clearWorkLocked()
	c.clearRosterRetry(service)
	s.failPending(disabled)
	waiters := s.discoverWaiters
	s.discoverWaiters = nil
	s.mu.Unlock()

	answerAll(waiters, disabled)
	s.signal()
	return nil
}

// SetCardEnabled stores the owner's per-portal ID card switch and audits it.
// Turning it on enrolls nobody. Turning it off clears the enrollment and stop
// and cancels a running card attempt; it never removes the shared card lock.
func (c *Core) SetCardEnabled(service, by string, enabled bool) error {
	s, err := c.adminArgs(service, by)
	if err != nil {
		return err
	}
	if !c.cardAvailable(service) {
		return Errf(CodeBadRequest, "ID card login is not available for this service")
	}
	if c.cardServices[service] {
		if enabled {
			return nil
		}
		return Errf(CodeBadRequest, "ID card login is set by -card-services")
	}
	outcome := "off"
	if enabled {
		outcome = "on"
	}
	now := c.clock.Now().Unix()

	s.mu.Lock()
	defer s.mu.Unlock()
	if cerr := s.admitLocked(); cerr != nil {
		return cerr
	}
	if werr := c.opts.Store.SetCardEnabled(service, enabled, &store.AuditRow{
		Kind: "admin", Agent: by, Service: service, Tool: "card-switch", Outcome: outcome, At: now,
	}); werr != nil {
		if errors.Is(werr, store.ErrNotFound) {
			return Errf(CodeBadRequest, "unknown service")
		}
		return Errf(CodeStorage, "could not save")
	}
	if !enabled && loginAttemptActiveLocked(s, s.login) && s.login.offer.LocalCard {
		c.releaseCardAttempt(service, s.login.id)
		c.recordCardCancellationLocked(s, s.login)
		c.closeLoginAuditLocked(s.login, "cancelled", "")
		clearCardPIN(s.login)
		s.login.cancel()
		s.login = nil
		s.state = StateNotConnected
	}
	return nil
}

// clearWorkLocked zeroes the retry and "not saved yet" fields that belong to
// the session being replaced or forgotten. Call it with s.mu held.
func (s *svc) clearWorkLocked() {
	s.refreshRetryAt = time.Time{}
	s.refreshBackoff = 0
	s.recoverRetryAt = time.Time{}
	s.recoverBackoff = 0
	s.expiryDirty = false
	s.cookiesDirty = false
	s.unsettledDirty = false
	s.persistRetryAt = time.Time{}
	s.clearCareLocked()
}

// answerAll delivers err to every waiting caller. Each channel has room for
// one value and is answered once, so the send never blocks.
func answerAll(waiters []chan error, err error) {
	for _, ch := range waiters {
		select {
		case ch <- err:
		default:
		}
	}
}

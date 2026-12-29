package tara

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
)

// The messages a failed login attempt shows. The dashboard draws them, and none
// of them holds text from a portal (contracts sections 3 and 8).
const (
	loginMsgUnreachable     = "could not reach the login page"
	loginMsgLeftHosts       = "the login chain left the allowed hosts"
	loginMsgNotUnderstood   = "the login page was not understood"
	loginMsgRejected        = "the login was rejected"
	loginMsgSessionGone     = "the TARA session expired"
	loginMsgTimedOut        = "the login timed out"
	loginMsgNotCompleted    = "the login could not be completed"
	loginMsgNotSaved        = "could not save the session"
	loginMsgDetailsChanged  = "the owner login details changed"
	loginMsgDifferentPerson = "the login was confirmed by a different person"
	loginMsgFirewallBlocked = "the portal's firewall refused the login; try again in a minute"
	loginMsgLandingMissing  = "the portal did not return the required login landing value"
)

// The states a login view reports: "done" is reached by the completion that
// publishes the session.
const (
	loginStatePending   = "pending"
	loginStateVerifying = "verifying"
	loginStateDone      = "done"
	loginStateFailed    = "failed"
)

// The fixed refusals of a login selection. They carry no caller-supplied value.
const (
	loginErrUnknownMethod      = "unknown login method"
	loginErrBindingUnavailable = "login binding is not available"
	loginErrMethodUnavailable  = "login method is not offered"
	loginErrSelectionAmbiguous = "login selection is ambiguous"
	loginErrSourceUnavailable  = "login source is not available"
	loginErrUnknownSource      = "unknown login source"
	loginErrMethodUnsupported  = "login method is not supported"
	loginErrStoredPushMissing  = "login method does not support stored inputs"
	loginErrAgentArgs          = "agent login needs a token and expected principal"
	loginErrSourceConflict     = "login options conflict with the login source"
	loginErrSourceInputs       = "login details are not accepted for this source"
	loginErrAgentCard          = "an agent may not use local signing"
	loginErrCardPIN            = "the card PIN is not accepted for this login"
	loginErrAgentDenied        = "login is not allowed for this token"
	loginErrAttemptConflict    = "another login attempt is in progress"
	loginErrAttemptGone        = "the login attempt is no longer running"
	loginErrCardBusy           = "the card is busy, wait and try again"
	loginErrCardWait           = "too many card login attempts, wait"
	loginErrCardPINMissing     = "no usable ID card PIN1 is stored; the owner must enter it on the dashboard"
	loginErrCardPINUnreadable  = "the stored ID card PIN1 cannot be used; the owner must enter it on the dashboard"
	loginErrPushOwner          = "the stored login details do not match the enrolled person"

	cardToolFailureWindow = 10 * time.Minute

	loginCompleteTool     = "login-complete"
	loginCardCompleteTool = "login-with-card-complete"
)

// The production issuer origins whose test base overrides may be aliased.
const (
	defaultTARABase     = "https://tara.ria.ee"
	defaultGovSSOOrigin = "https://govsso.ria.ee"
)

// errProofLanding says a provider returned a proof that its actual landing did
// not support.
var errProofLanding = errors.New("login proof does not match the actual landing")

// loginRun is one attempt's own work: its own cookie jar, its attempt runtime
// and the selected binding. Nothing it does can touch the service's live
// session.
type loginRun struct {
	c        *Core
	s        *svc
	a        *loginAttempt
	jar      *Jar
	rt       *loginRuntime
	deadline time.Time
	binding  authn.Binding
	offer    authn.Offer
}

// restrictedPortalIO is the only face Prepare and Finalize receive: JSON for
// declared portal operations, never the attempt runtime or its card signer.
type restrictedPortalIO struct {
	pio authn.PortalIO
}

func (r restrictedPortalIO) JSON(ctx context.Context, key string, in, out any) error {
	if r.pio == nil {
		return errLoginRuntimeArgs
	}
	return r.pio.JSON(ctx, key, in, out)
}

// BeginLogin starts a login attempt on the service and returns its id. The
// attempt resolves the selected binding's offer, prepares it, runs the
// provider, finalizes the proof and proves the portal session through the
// shared completion. The service is StateLoggingIn from the moment this
// returns.
func (c *Core) BeginLogin(service string, opt LoginOptions) (string, error) {
	if c.locked() {
		return "", Errf(CodeNotConnected, "%s", store.LockedMessage)
	}
	s, ok := c.svcs[service]
	if !ok || s == nil {
		return "", Errf(CodeBadRequest, "unknown service")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	// Provider methods are never called under the service mutex: selection
	// works from the immutable offer snapshots built in New.
	offers := copyOfferList(c.cardOffersFor(service))

	if s.closing {
		return "", Errf(CodeNotConnected, "shutting down")
	}
	if s.state != StateNotConnected && s.state != StateLoggingIn {
		return "", Errf(CodeBadRequest, "service is not waiting for a login")
	}
	serviceName := s.def.Name()
	switch opt.Source {
	case Owner:
		if opt.TokenID != 0 || opt.ExpectedPrincipal != "" || opt.JoinAttempt != "" {
			return "", Errf(CodeBadRequest, loginErrSourceConflict)
		}
	case Agent:
		if opt.JoinAttempt != "" {
			return "", Errf(CodeBadRequest, loginErrSourceConflict)
		}
		if opt.CardPIN != "" {
			return "", Errf(CodeBadRequest, loginErrCardPIN)
		}
		if opt.TokenID <= 0 || opt.ExpectedPrincipal == "" {
			return "", Errf(CodeBadRequest, loginErrAgentArgs)
		}
		if opt.Phone != "" || opt.IDCode != "" {
			return "", Errf(CodeBadRequest, loginErrSourceInputs)
		}
		if opt.Method == LoginIDCard {
			return "", Errf(CodeBadRequest, loginErrAgentCard)
		}
	case AutomaticCard:
		if opt.JoinAttempt != "" {
			return "", Errf(CodeBadRequest, loginErrSourceConflict)
		}
		if opt.CardPIN != "" {
			return "", Errf(CodeBadRequest, loginErrCardPIN)
		}
		if opt.TokenID != 0 || opt.ExpectedPrincipal != "" {
			return "", Errf(CodeBadRequest, loginErrSourceConflict)
		}
		if opt.Phone != "" || opt.IDCode != "" {
			return "", Errf(CodeBadRequest, loginErrSourceInputs)
		}
		if !c.cardCapable(serviceName) {
			return "", Errf(CodeBadRequest, loginErrSourceUnavailable)
		}
		if opt.Method != "" && opt.Method != LoginIDCard {
			return "", Errf(CodeBadRequest, loginErrMethodUnsupported)
		}
		if s.state == StateLoggingIn {
			return "", Errf(CodeBadRequest, loginErrAttemptConflict)
		}
		opt.Method = LoginIDCard
	case AgentCard:
		if opt.CardPIN != "" {
			return "", Errf(CodeBadRequest, loginErrCardPIN)
		}
		if opt.TokenID <= 0 || opt.ExpectedPrincipal == "" {
			return "", Errf(CodeBadRequest, loginErrAgentArgs)
		}
		if opt.Phone != "" || opt.IDCode != "" {
			return "", Errf(CodeBadRequest, loginErrSourceInputs)
		}
		if !c.cardCapable(serviceName) {
			return "", Errf(CodeBadRequest, loginErrSourceUnavailable)
		}
		if opt.Method != "" && opt.Method != LoginIDCard {
			return "", Errf(CodeBadRequest, loginErrMethodUnsupported)
		}
		opt.Method = LoginIDCard
	default:
		return "", Errf(CodeBadRequest, loginErrUnknownSource)
	}
	if s.policy == nil {
		return "", Errf(CodeBadRequest, loginErrMethodUnavailable)
	}
	offer, err := selectLoginOffer(offers, opt)
	if err != nil {
		return "", err
	}
	binding, ok := s.loginBinding(offer.Binding)
	if !ok {
		return "", Errf(CodeBadRequest, loginErrBindingUnavailable)
	}
	// The runner drives the method that was actually selected, not whatever
	// the caller happened to leave in opt.Method.
	opt.Method = offer.Method
	if opt.Source == Agent && (offer.LocalCard || offer.Method == LoginIDCard) {
		return "", Errf(CodeBadRequest, loginErrAgentCard)
	}
	switch offer.Method {
	case LoginSmartIDQR, LoginSmartIDCode, LoginMobileID:
	case LoginIDCard:
		if !offer.LocalCard {
			return "", Errf(CodeBadRequest, loginErrMethodUnsupported)
		}
		if opt.Source == AgentCard {
			if offer.Input != authn.InputNone || offer.Surface != authn.SurfaceNone {
				return "", Errf(CodeBadRequest, loginErrSourceUnavailable)
			}
		}
	default:
		return "", Errf(CodeBadRequest, loginErrMethodUnsupported)
	}
	if opt.CardPIN != "" {
		if opt.Source != Owner || !offer.LocalCard || offer.Method != LoginIDCard || !validCardPINBytes([]byte(opt.CardPIN)) {
			return "", Errf(CodeBadRequest, loginErrCardPIN)
		}
	}

	var pin *loginPin
	if opt.Source == AutomaticCard {
		if !offer.LocalCard || offer.Method != LoginIDCard ||
			offer.Input != authn.InputNone || offer.Surface != authn.SurfaceNone {
			return "", Errf(CodeBadRequest, loginErrSourceUnavailable)
		}
		p, perr := c.admitAutomaticCard(serviceName)
		if perr != nil {
			return "", perr
		}
		pin = p
	}
	if opt.Source == AgentCard {
		if !offer.LocalCard || offer.Method != LoginIDCard ||
			offer.Input != authn.InputNone || offer.Surface != authn.SurfaceNone {
			return "", Errf(CodeBadRequest, loginErrSourceUnavailable)
		}
		p, perr := c.admitAgentCard(serviceName, opt.TokenID, opt.ExpectedPrincipal)
		if perr != nil {
			return "", perr
		}
		pin = p
		active := c.activeLoginAttemptLocked(s)
		if opt.JoinAttempt != "" {
			if active == nil || active.id != opt.JoinAttempt || !sameAgentCardAttempt(active, offer, pin) {
				return "", Errf(CodeDenied, loginErrAttemptGone)
			}
			if err := c.recheckAgentCardJoin(serviceName, active, opt.TokenID, opt.ExpectedPrincipal); err != nil {
				return "", err
			}
			return active.id, nil
		}
		if active != nil {
			if sameAgentCardAttempt(active, offer, pin) {
				if err := c.recheckAgentCardJoin(serviceName, active, opt.TokenID, opt.ExpectedPrincipal); err != nil {
					return "", err
				}
				return active.id, nil
			}
			return "", Errf(CodeBadRequest, loginErrAttemptConflict)
		}
		if err := c.agentCardStartAllowed(serviceName); err != nil {
			return "", err
		}
	}
	if opt.Source == Agent {
		allowed, cerr := c.opts.Store.CanLogin(opt.TokenID, serviceName, opt.ExpectedPrincipal)
		if cerr != nil {
			return "", Errf(CodeStorage, "could not check the login authorization")
		}
		if !allowed {
			return "", Errf(CodeDenied, loginErrAgentDenied)
		}
		p, perr := c.pinLoginPerson(serviceName, opt.ExpectedPrincipal)
		if perr != nil {
			if errors.Is(perr, store.ErrNotFound) {
				return "", Errf(CodeDenied, loginErrAgentDenied)
			}
			return "", Errf(CodeStorage, "could not check the login authorization")
		}
		pin = p
		if active := c.activeLoginAttemptLocked(s); active != nil {
			if sameAgentAttempt(active, offer, pin) {
				if err := c.recheckAgentJoin(serviceName, active); err != nil {
					return "", err
				}
				return active.id, nil
			}
			return "", Errf(CodeBadRequest, loginErrAttemptConflict)
		}
	}

	var push *loginPushInputs
	if offer.Method == LoginIDCard {
		if opt.Phone != "" || opt.IDCode != "" {
			return "", Errf(CodeBadRequest, "login details are not accepted for this method")
		}
		push = &loginPushInputs{method: offer.Method}
	} else {
		if !offer.StoredPush && (offer.Method == LoginSmartIDCode || offer.Method == LoginMobileID) &&
			opt.Phone == "" && opt.IDCode == "" {
			return "", Errf(CodeBadRequest, loginErrStoredPushMissing)
		}
		push, err = c.resolveOwnerPush(opt, offer.Method)
		if err != nil {
			return "", err
		}
	}
	if offer.Method == LoginMobileID {
		if push == nil || push.push.idCode == "" || push.push.phone == "" {
			return "", Errf(CodeBadRequest, loginErrPhoneAndCode)
		}
	}
	if opt.Source == Agent && offer.Method != LoginSmartIDQR {
		if push == nil || !push.push.stored ||
			!loginCodeMatches(serviceName, opt.ExpectedPrincipal, push.push.idCode) ||
			(push.push.personID > 0 && push.push.personID != pin.personID) {
			return "", Errf(CodeBadRequest, loginErrPushOwner)
		}
	}
	var pushRevision int64
	if push != nil && push.push.stored {
		pushRevision = push.push.revision
	}
	var cardPIN []byte
	if opt.CardPIN != "" {
		cardPIN = []byte(opt.CardPIN)
	}

	id, err := newLoginID()
	if err != nil {
		return "", Errf(CodeUpstream, "could not start a login")
	}

	ctx, cancel := context.WithCancel(c.workCtx)
	deadline := c.clock.Now().Add(LoginTimeout)
	view := LoginView{
		AttemptID:    id,
		Binding:      offer.Binding,
		Provider:     offer.Provider,
		Method:       offer.Method,
		State:        loginStatePending,
		Surface:      offer.Surface,
		Need:         offer.Input,
		Revision:     1,
		Deadline:     deadline,
		Source:       opt.Source,
		PushRevision: pushRevision,
	}
	starterID := int64(0)
	if opt.Source == Agent || opt.Source == AgentCard {
		starterID = opt.TokenID
		view.StarterID = opt.TokenID
		view.PinnedPersonID = pin.personID
	}
	if opt.Source == AutomaticCard && pin != nil {
		view.PinnedPersonID = pin.personID
	}
	a := &loginAttempt{
		id:           id,
		gen:          s.gen,
		cancel:       cancel,
		view:         view,
		offer:        copyLoginOffer(offer),
		pin:          pin,
		cardPIN:      cardPIN,
		push:         push,
		pushRevision: pushRevision,
		starterID:    starterID,
		startedAt:    c.clock.Now().Unix(),
	}
	a.browser = newBrowserController(ctx, c.clock, service, id, s.gen, opt.Source, offer.Method, deadline)
	jar := NewJar(c.clock.Now, c.opts.AllowInsecureHTTP)
	var recheck func(context.Context) error
	if opt.Source == AgentCard {
		tokenID := opt.TokenID
		principal := pin.principalID
		recheck = func(checkCtx context.Context) error {
			if checkCtx == nil {
				return errLoginRuntimeContext
			}
			if cerr := checkCtx.Err(); cerr != nil {
				return errLoginRuntimeOver
			}
			ok, cerr := c.opts.Store.CanCardLogin(tokenID, serviceName, principal)
			if cerr != nil || !ok {
				return errLoginRuntimeAuth
			}
			return nil
		}
	}
	if opt.Source == Agent {
		tokenID := opt.TokenID
		expected := opt.ExpectedPrincipal
		recheck = func(checkCtx context.Context) error {
			if checkCtx == nil {
				return errLoginRuntimeContext
			}
			if cerr := checkCtx.Err(); cerr != nil {
				return errLoginRuntimeOver
			}
			ok, cerr := c.opts.Store.CanLogin(tokenID, serviceName, expected)
			if cerr != nil || !ok {
				return errLoginRuntimeAuth
			}
			return nil
		}
	}
	aliases := c.loginOriginAliases()
	providerRoutes := binding.ProviderRoutes
	cardOrigin := strings.TrimSuffix(c.opts.TARABase, "/")
	if offer.LocalCard {
		snap, ok := c.cardRoutes[serviceName][offer.Binding]
		if !ok {
			cancel()
			return "", Errf(CodeBadRequest, "could not start a login")
		}
		var serr error
		providerRoutes, cardOrigin, serr = c.cardAttemptSetup(s, binding, snap, providerRoutes, aliases)
		if serr != nil {
			cancel()
			return "", Errf(CodeBadRequest, "could not start a login")
		}
	}
	var attemptCard CardSigner
	if c.opts.Card != nil {
		attemptCard = attemptCardSigner{
			inner: c.opts.Card,
			attempt: CardAttempt{
				Service:   serviceName,
				AttemptID: id,
				Source:    opt.Source,
				PIN:       opt.CardPIN,
			},
			onResult: func(result, stop string) {
				s.mu.Lock()
				a.cardResult = result
				a.cardStop = stop
				s.mu.Unlock()
			},
		}
	}
	attemptOrigin := s.def.Origin()
	rt, err := newLoginRuntime(ctx, loginRuntimeConfig{
		Clock:            c.clock,
		Logger:           c.opts.Logger,
		Service:          serviceName,
		Jar:              jar,
		Transport:        c.opts.Transport,
		AllowInsecure:    c.opts.AllowInsecureHTTP,
		PortalOrigin:     attemptOrigin,
		Routes:           binding.Routes,
		ProviderRoutes:   providerRoutes,
		AllowHTTPLanding: true,
		Inputs:           push,
		Recheck:          recheck,
		Browser:          a.browser,
		Show: func(p authn.Prompt) error {
			return c.applyLoginPrompt(s, a, p)
		},
		Card:            attemptCard,
		CardOrigin:      cardOrigin,
		CardAllowed:     localCardAttempt(offer, opt.Source),
		Landing:         landingRuleOf(s.policy),
		ConstantHeaders: constantHeadersOf(s.policy),
		CSRF:            csrfPolicyOf(s.policy),
		BeforeCard: func(ctx context.Context) error {
			if err := c.checkCardBeforeSign(s, a); err != nil {
				return errLoginRuntimeNoCard
			}
			return c.cardBeforeSign(s, a)(ctx)
		},
		OriginAliases: aliases,
		Deadline:      deadline,
	})
	if err != nil {
		cancel()
		return "", Errf(CodeBadRequest, "could not start a login")
	}
	if opt.Source == AutomaticCard || opt.Source == AgentCard {
		if !c.reserveCardAttempt(serviceName, id) {
			rt.Close()
			cancel()
			return "", Errf(CodeDenied, loginErrCardBusy)
		}
	}

	if opt.Source == Agent || opt.Source == AgentCard {
		label, lerr := c.agentTokenLabel(opt.TokenID)
		if lerr != nil {
			rt.Close()
			cancel()
			c.releaseCardAttempt(serviceName, id)
			return "", Errf(CodeStorage, "could not audit the login")
		}
		tool := loginCompleteTool
		if opt.Source == AgentCard {
			tool = loginCardCompleteTool
		}
		auditID, aerr := c.opts.Store.AuditBegin(store.AuditRow{
			At:      c.clock.Now().Unix(),
			Agent:   label,
			Service: serviceName,
			Tool:    tool,
		})
		if aerr != nil {
			rt.Close()
			cancel()
			c.releaseCardAttempt(serviceName, id)
			return "", Errf(CodeStorage, "could not audit the login")
		}
		a.auditID = auditID
	}

	if s.login != nil {
		c.releaseCardAttempt(serviceName, s.login.id)
		if loginAttemptActiveLocked(s, s.login) {
			c.recordCardCancellationLocked(s, s.login)
		}
		c.closeLoginAuditLocked(s.login, "cancelled", "")
		clearCardPIN(s.login)
		s.login.cancel()
	}
	s.login = a
	s.state = StateLoggingIn

	l := &loginRun{
		c:        c,
		s:        s,
		a:        a,
		jar:      jar,
		rt:       rt,
		deadline: deadline,
		binding:  binding,
		offer:    offer,
	}
	c.wg.Add(1)
	go l.run(ctx)
	return id, nil
}

// cardAttemptSetup resolves the card origin and provider rules of one
// selected local-card attempt from the adapter snapshot. A native adapter
// whose routes sit on the portal origin must declare them as portal routes
// already and bind its proof to that same origin. A provider-route adapter
// either names the declared routes of its rule already or adds them to that
// issuer rule, as TARA does. The test origin aliases stay in effect for the
// signer origin too.
func (c *Core) cardAttemptSetup(s *svc, binding authn.Binding, snap cardRouteSnapshot,
	base []authn.OriginRule, aliases map[string]string) ([]authn.OriginRule, string, error) {
	portalOrigin, err := declaredRuntimeOrigin(s.def.Origin(), c.opts.AllowInsecureHTTP)
	if err != nil {
		return nil, "", err
	}
	cardOrigin, err := declaredRuntimeOrigin(snap.origin, c.opts.AllowInsecureHTTP)
	if err != nil {
		return nil, "", err
	}
	routeOrigin := cardOrigin
	if snap.routeOrigin != "" {
		routeOrigin, err = declaredRuntimeOrigin(snap.routeOrigin, c.opts.AllowInsecureHTTP)
		if err != nil {
			return nil, "", err
		}
	}
	if len(snap.routes) == 0 {
		return nil, "", errors.New("card routes are missing")
	}
	if routeOrigin == portalOrigin {
		if cardOrigin != portalOrigin {
			return nil, "", errors.New("native card adapter does not match the portal")
		}
		allDeclared := true
		for _, cr := range snap.routes {
			matched := false
			for _, dr := range binding.Routes {
				if cr == dr {
					matched = true
					break
				}
			}
			if !matched {
				allDeclared = false
				break
			}
		}
		if !allDeclared {
			return nil, "", errors.New("native card adapter does not match the portal")
		}
		return base, effectiveCardOrigin(cardOrigin, aliases, c.opts.AllowInsecureHTTP), nil
	}
	present := 0
	for _, cr := range snap.routes {
		declared := false
		keySeen := false
		for _, rule := range base {
			origin, oerr := declaredRuntimeOrigin(rule.Origin, c.opts.AllowInsecureHTTP)
			if oerr != nil {
				return nil, "", oerr
			}
			for _, dr := range rule.Routes {
				if dr.Key == cr.Key {
					keySeen = true
				}
				if origin == routeOrigin && dr == cr {
					declared = true
				}
			}
		}
		if !declared {
			if keySeen {
				return nil, "", errors.New("card adapter route does not match its provider rule")
			}
			continue
		}
		present++
	}
	switch present {
	case 0:
		return cardProviderRoutes(base, routeOrigin, snap.routes),
			effectiveCardOrigin(cardOrigin, aliases, c.opts.AllowInsecureHTTP), nil
	case len(snap.routes):
		return base, effectiveCardOrigin(cardOrigin, aliases, c.opts.AllowInsecureHTTP), nil
	default:
		return nil, "", errors.New("card adapter routes are only partially declared")
	}
}

// effectiveCardOrigin maps a declared issuer origin through the test-only
// origin aliases, if one names it. Production has no alias and leaves the
// declared origin as it is.
func effectiveCardOrigin(origin string, aliases map[string]string, allowInsecure bool) string {
	for declared, transport := range aliases {
		d, derr := declaredRuntimeOrigin(declared, allowInsecure)
		t, terr := declaredRuntimeOrigin(transport, allowInsecure)
		if derr == nil && terr == nil && d == origin {
			return t
		}
	}
	return origin
}

// checkCardBeforeSign rechecks the card attempt's durable authorization
// immediately before a signer call: enabled service, helper capability, the
// local-card offer shape, and for an automatic attempt the exact eligibility
// and enrolled owner key resolved through the registry guard.
func (c *Core) checkCardBeforeSign(s *svc, a *loginAttempt) error {
	if c == nil || s == nil || s.def == nil || a == nil || c.opts.Store == nil {
		return errCardNotEligible
	}
	name := s.def.Name()
	if !c.cardCapable(name) || !a.offer.LocalCard || a.offer.Method != LoginIDCard ||
		a.offer.Input != authn.InputNone || a.offer.Surface != authn.SurfaceNone {
		return errCardNotEligible
	}
	enabled, err := c.opts.Store.ServiceEnabled(name)
	if err != nil || !enabled {
		return errCardNotEligible
	}
	switch a.view.Source {
	case Owner:
		return nil
	case AutomaticCard:
		return c.cardEligibilityError(name, a.pin)
	case AgentCard:
		return c.cardToolEligibilityError(name, a)
	default:
		return errCardNotEligible
	}
}

// activeLoginAttemptLocked returns the service's live login attempt when it is
// still logging in, of the current generation and not past its deadline.
// Call it with the service mutex held.
func (c *Core) activeLoginAttemptLocked(s *svc) *loginAttempt {
	if s == nil || s.state != StateLoggingIn || s.login == nil || s.login.gen != s.gen {
		return nil
	}
	deadline := s.login.view.Deadline
	if !deadline.IsZero() && !c.clock.Now().Before(deadline) {
		return nil
	}
	return s.login
}

// recheckAgentJoin verifies the original starter token's live authorization
// and the pinned stored-push contact and revision before a join returns the
// shared attempt id.
func (c *Core) recheckAgentJoin(service string, a *loginAttempt) error {
	if a == nil || a.pin == nil || a.starterID <= 0 {
		return Errf(CodeDenied, loginErrAgentDenied)
	}
	allowed, err := c.opts.Store.CanLogin(a.starterID, service, a.pin.principalID)
	if err != nil {
		return Errf(CodeStorage, "could not check the login authorization")
	}
	if !allowed {
		return Errf(CodeDenied, loginErrAgentDenied)
	}
	return c.recheckAgentPush(service, a.pin, a.push, a.pushRevision)
}

// recheckAgentPush verifies that a stored push attempt's pinned owner contact
// values and revision are still current.
func (c *Core) recheckAgentPush(service string, pin *loginPin, push *loginPushInputs, pushRevision int64) error {
	if push == nil || !push.push.stored {
		return nil
	}
	if pin == nil || pushRevision <= 0 {
		return Errf(CodeBadRequest, loginErrPushOwner)
	}
	contact, err := c.opts.Store.OwnerContact()
	if errors.Is(err, store.ErrNotFound) {
		return Errf(CodeBadRequest, loginErrPushOwner)
	}
	if err != nil {
		return Errf(CodeStorage, "could not read the owner login details")
	}
	if contact.Revision != pushRevision || contact.IDCode != push.push.idCode ||
		(push.push.phone != "" && contact.Phone != push.push.phone) ||
		(contact.PersonID > 0 && contact.PersonID != pin.personID) ||
		(push.push.personID > 0 && contact.PersonID > 0 && contact.PersonID != push.push.personID) ||
		!loginCodeMatches(service, pin.principalID, contact.IDCode) {
		return Errf(CodeBadRequest, loginErrPushOwner)
	}
	return nil
}

// sameAgentCardAttempt reports whether an active attempt is the same
// assistant card login attempt this caller may join: same source, offer and
// pinned enrolled person.
func sameAgentCardAttempt(a *loginAttempt, offer authn.Offer, pin *loginPin) bool {
	if a == nil || a.view.Source != AgentCard || a.pin == nil || pin == nil {
		return false
	}
	if a.pin.personID != pin.personID || a.pin.principalID != pin.principalID {
		return false
	}
	return sameLoginOffer(a.offer, offer)
}

// recheckAgentCardJoin verifies the joining caller's live card login
// authorization against the enrolled person before returning the shared id.
func (c *Core) recheckAgentCardJoin(service string, a *loginAttempt, tokenID int64, expected string) error {
	if a == nil || a.pin == nil || tokenID <= 0 || expected == "" || expected != a.pin.principalID {
		return Errf(CodeDenied, loginErrAgentDenied)
	}
	allowed, err := c.opts.Store.CanCardLogin(tokenID, service, a.pin.principalID)
	if err != nil {
		return Errf(CodeStorage, "could not check the login authorization")
	}
	if !allowed {
		return Errf(CodeDenied, loginErrAgentDenied)
	}
	return nil
}

// sameAgentAttempt reports whether an active attempt is the same agent
// selection and pinned principal that a new agent login asks for, so the
// caller joins it instead of replacing it.
func sameAgentAttempt(a *loginAttempt, offer authn.Offer, pin *loginPin) bool {
	if a == nil || a.view.Source != Agent || a.pin == nil || pin == nil {
		return false
	}
	if a.pin.personID != pin.personID || a.pin.principalID != pin.principalID {
		return false
	}
	return sameLoginOffer(a.offer, offer)
}

// sameLoginOffer compares two selected offers by every capability field.
func sameLoginOffer(a, b authn.Offer) bool {
	if a.Binding != b.Binding || a.Provider != b.Provider || a.Method != b.Method ||
		a.Input != b.Input || a.Surface != b.Surface || a.StoredPush != b.StoredPush ||
		a.LocalCard != b.LocalCard || len(a.Choices) != len(b.Choices) {
		return false
	}
	for i := range a.Choices {
		if a.Choices[i] != b.Choices[i] {
			return false
		}
	}
	return true
}

// agentTokenLabel resolves the label of the starter token for its completion
// audit row, without ever holding the token string itself.
func (c *Core) agentTokenLabel(id int64) (string, error) {
	tokens, err := c.opts.Store.ListTokens()
	if err != nil {
		return "", err
	}
	for _, tok := range tokens {
		if tok.ID != id {
			continue
		}
		if tok.Label == "" {
			return "agent", nil
		}
		return tok.Label, nil
	}
	return "", errors.New("token not found")
}

// closeLoginAuditLocked closes the open login-completion audit row of one
// attempt, marking it closed only after AuditFinish succeeds. A failed closure
// keeps the original outcome and verified actor so a later call can retry it.
// Call it with the service mutex held.
func (c *Core) closeLoginAuditLocked(a *loginAttempt, outcome, verified string) bool {
	if a == nil || a.auditID <= 0 {
		return true
	}
	if a.auditClosed {
		return true
	}
	if a.auditOutcome == "" {
		a.auditOutcome = outcome
		a.auditVerified = verified
	}
	if c == nil {
		return false
	}
	finish := a.auditFinish
	if finish == nil {
		if c.opts.Store == nil {
			return false
		}
		finish = c.opts.Store.AuditFinish
	}
	if err := finish(a.auditID, a.auditOutcome, a.auditVerified, c.clock.Now().Unix()); err != nil {
		return false
	}
	a.auditClosed = true
	return true
}

// retryLoginAuditLocked retries a failed completion audit closure a bounded
// number of times with the attempt's original outcome before the worker
// exits. Call it with the service mutex held.
func (c *Core) retryLoginAuditLocked(a *loginAttempt, outcome, verified string) {
	const attempts = 3
	for i := 0; i < attempts; i++ {
		if c.closeLoginAuditLocked(a, outcome, verified) {
			return
		}
	}
}

// copyOfferList returns a deep copy of an offer snapshot, so a caller can
// never mutate the offers the core selects from.
func copyOfferList(in []authn.Offer) []authn.Offer {
	if in == nil {
		return nil
	}
	out := make([]authn.Offer, len(in))
	for i, o := range in {
		out[i] = copyLoginOffer(o)
	}
	return out
}

// loginBinding returns the service's selected binding by key. The policy copy
// is immutable, so the binding is returned as a value copy.
func (s *svc) loginBinding(key string) (authn.Binding, bool) {
	if s == nil || s.policy == nil {
		return authn.Binding{}, false
	}
	for _, b := range s.policy.Login.Bindings {
		if b.Key == key {
			return copiedBinding(b), true
		}
	}
	return authn.Binding{}, false
}

// loginOriginAliases maps the production issuer origins to the test-only base
// overrides of Options, when they differ from production. Production runs with
// no alias.
func (c *Core) loginOriginAliases() map[string]string {
	aliases := make(map[string]string)
	if base := strings.TrimSuffix(c.opts.TARABase, "/"); base != "" && base != defaultTARABase {
		aliases[defaultTARABase] = base
	}
	if host := c.opts.GovSSOHost; host != "" {
		origin := host
		if !strings.Contains(origin, "://") {
			origin = "https://" + origin
		}
		if origin != defaultGovSSOOrigin {
			aliases[defaultGovSSOOrigin] = origin
		}
	}
	if len(aliases) == 0 {
		return nil
	}
	return aliases
}

// selectLoginOffer resolves a login selection against the service's declared
// bindings and offers. With no method named it prefers Smart-ID QR only when
// that method is advertised, and refuses an ambiguous or unsupported choice
// before any request is sent.
func selectLoginOffer(offers []authn.Offer, opt LoginOptions) (authn.Offer, error) {
	if opt.Method != "" && !validLoginMethod(opt.Method) {
		return authn.Offer{}, Errf(CodeBadRequest, loginErrUnknownMethod)
	}
	candidates := offers
	if opt.Binding != "" {
		filtered := make([]authn.Offer, 0, len(candidates))
		for _, o := range candidates {
			if o.Binding == opt.Binding {
				filtered = append(filtered, o)
			}
		}
		if len(filtered) == 0 {
			return authn.Offer{}, Errf(CodeBadRequest, loginErrBindingUnavailable)
		}
		candidates = filtered
	}
	if opt.Method != "" {
		filtered := make([]authn.Offer, 0, len(candidates))
		for _, o := range candidates {
			if o.Method == opt.Method {
				filtered = append(filtered, o)
			}
		}
		if len(filtered) == 0 {
			return authn.Offer{}, Errf(CodeBadRequest, loginErrMethodUnavailable)
		}
		if len(filtered) > 1 {
			return authn.Offer{}, Errf(CodeBadRequest, loginErrSelectionAmbiguous)
		}
		return filtered[0], nil
	}
	var qrs []authn.Offer
	for _, o := range candidates {
		if o.Method == authn.MethodSmartIDQR {
			qrs = append(qrs, o)
		}
	}
	switch {
	case len(qrs) == 1:
		return qrs[0], nil
	case len(qrs) > 1:
		return authn.Offer{}, Errf(CodeBadRequest, loginErrSelectionAmbiguous)
	case len(candidates) == 1:
		return candidates[0], nil
	case len(candidates) == 0:
		return authn.Offer{}, Errf(CodeBadRequest, loginErrMethodUnavailable)
	default:
		return authn.Offer{}, Errf(CodeBadRequest, loginErrSelectionAmbiguous)
	}
}

// validLoginMethod reports whether m is one of the four declared methods.
func validLoginMethod(m LoginMethod) bool {
	switch m {
	case LoginSmartIDQR, LoginSmartIDCode, LoginMobileID, LoginIDCard:
		return true
	}
	return false
}

// Login returns what the dashboard draws for the service's current attempt: a
// copy of what the attempt's goroutine last published, or the zero view when
// there is no attempt.
func (c *Core) Login(service string) LoginView {
	s, ok := c.svcs[service]
	if !ok || s == nil {
		return LoginView{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.login == nil {
		return LoginView{}
	}
	view := s.login.view
	now := c.clock.Now()
	switch {
	case !view.Deadline.IsZero() && !now.Before(view.Deadline):
		clearLoginFrame(&view)
	case !view.FrameUntil.IsZero() && !now.Before(view.FrameUntil):
		clearLoginFrame(&view)
	}
	return view
}

// CancelLogin gives up on the current attempt and puts the service back to not
// connected. In any other state it does nothing: there is nothing to give up.
func (c *Core) CancelLogin(service string) {
	s, ok := c.svcs[service]
	if !ok || s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != StateLoggingIn || s.login == nil {
		return
	}
	if err := c.suspendCardIfActive(s.def.Name(), cardStopCancelled); err != nil {
		s.lastErr = CodeStorage
	}
	c.releaseCardAttempt(s.def.Name(), s.login.id)
	c.recordCardCancellationLocked(s, s.login)
	c.closeLoginAuditLocked(s.login, "cancelled", "")
	clearCardPIN(s.login)
	s.login.cancel()
	s.login = nil
	s.state = StateNotConnected
}

// CancelAttempt gives up on one exact attempt of the service. It reports
// whether that attempt was the current one and was cancelled.
func (c *Core) CancelAttempt(service, attemptID string) bool {
	if attemptID == "" {
		return false
	}
	s, ok := c.svcs[service]
	if !ok || s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != StateLoggingIn || s.login == nil {
		return false
	}
	if s.login.id != attemptID || s.login.gen != s.gen {
		return false
	}
	if err := c.suspendCardIfActive(s.def.Name(), cardStopCancelled); err != nil {
		s.lastErr = CodeStorage
	}
	c.releaseCardAttempt(s.def.Name(), s.login.id)
	c.recordCardCancellationLocked(s, s.login)
	c.closeLoginAuditLocked(s.login, "cancelled", "")
	clearCardPIN(s.login)
	s.login.cancel()
	s.login = nil
	s.state = StateNotConnected
	return true
}

// clearLoginFrame forgets the frame and comparison code of an old stage.
func clearLoginFrame(view *LoginView) {
	view.DeviceLink = ""
	view.QRPNG = ""
	view.ControlCode = ""
}

// loginAttemptActiveLocked reports an actually running login attempt. A
// finished attempt keeps its view for the dashboard, so s.login alone is not
// enough to call a cancellation a result.
func loginAttemptActiveLocked(s *svc, a *loginAttempt) bool {
	if s == nil || a == nil || s.login != a || s.state != StateLoggingIn || a.gen != s.gen {
		return false
	}
	return a.view.State == loginStatePending || a.view.State == loginStateVerifying
}

// loginUpdate runs fn under the state mutex, and only while the attempt is
// still the service's own: a replaced or cancelled attempt, a service that was
// disabled, and a daemon that is shutting down all change nothing.
//
// A phase change clears the old frame and code and advances the revision; a
// prompt change inside the same stage keeps the stage revision.
func (c *Core) loginUpdate(s *svc, a *loginAttempt, fn func()) bool {
	if s == nil || a == nil || fn == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || s.state != StateLoggingIn || s.login != a || s.gen != a.gen {
		return false
	}
	before := a.view
	fn()
	after := a.view
	if after.State != before.State {
		clearLoginFrame(&after)
		after.Revision = before.Revision + 1
		switch after.State {
		case loginStateDone:
			c.saveOwnerCardPINLocked(s, a)
			c.recordCardResultLocked(s, a, "ok")
		case loginStateFailed:
			result := cardFailureResult(a, after.Error)
			stop := a.cardStop
			if !validCardTerminalStop(stop) && validCardTerminalStop(result) {
				stop = result
			}
			if a.offer.LocalCard && validCardTerminalStop(stop) {
				switch a.view.Source {
				case Owner:
					if err := c.suspendCardIfActive(s.def.Name(), stop); err != nil {
						s.lastErr = CodeStorage
					}
				case AgentCard:
					if err := c.suspendAgentCardStop(s, a, stop); err != nil {
						s.lastErr = CodeStorage
					}
				}
			}
			outcome := "failed"
			if after.Error == loginMsgDifferentPerson {
				outcome = "denied"
			}
			c.recordCardResultLocked(s, a, result)
			c.closeLoginAuditLocked(a, outcome, "")
		}
		if after.State == loginStateDone || after.State == loginStateFailed {
			if s.def != nil {
				c.releaseCardAttempt(s.def.Name(), a.id)
			}
			clearCardPIN(a)
		}
	}
	a.view = after
	return true
}

// loginFail marks the attempt failed with one of the fixed messages and puts
// the service back to not connected. It reports whether the attempt was still
// the service's own, so a replaced or cancelled attempt changes nothing.
func (c *Core) loginFail(s *svc, a *loginAttempt, msg string) bool {
	return c.loginUpdate(s, a, func() {
		a.view.State = loginStateFailed
		a.view.Error = msg
		s.state = StateNotConnected
	})
}

// newLoginID returns the id of one attempt: 16 random bytes as hex.
func newLoginID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// run executes one attempt in order: Prepare, provider Run, proof validation
// against the binding and actual landing, Finalize, then completePortal. Each
// step runs at most once on the attempt's jar and runtime; any failure ends the
// attempt with a fixed message and nothing published.
func (l *loginRun) run(ctx context.Context) {
	defer l.c.wg.Done()
	// Register the audit cleanup before the panic recovery defer, so that
	// unwinding runs recovery first and the audit records the real failure
	// outcome, then the cleanup retries any still-open closure.
	defer func() {
		l.s.mu.Lock()
		if l.a.auditID > 0 && !l.a.auditClosed {
			outcome := l.a.auditOutcome
			if outcome == "" {
				outcome = "cancelled"
			}
			l.c.retryLoginAuditLocked(l.a, outcome, l.a.auditVerified)
		}
		l.s.mu.Unlock()
	}()
	// A plugin that panics ends its attempt and not the daemon: the worker and
	// everything else must survive a fault of one plugin.
	defer func() {
		if r := recover(); r != nil {
			l.fail(loginMsgUnreachable, nil)
		}
	}()
	defer l.rt.Close()
	defer l.a.browser.retire()

	pio := restrictedPortalIO{pio: l.rt}
	start, err := l.binding.Prepare(ctx, pio, l.offer)
	if err != nil {
		l.handleError(ctx, err)
		return
	}
	if start.Redirect != "" {
		if err := l.rt.approveStart(start.Redirect); err != nil {
			l.handleError(ctx, err)
			return
		}
	}
	proof, err := l.binding.Provider.Run(ctx, l.rt, l.offer, start)
	if err != nil {
		l.handleError(ctx, err)
		return
	}
	if err := l.validateProof(proof); err != nil {
		l.handleError(ctx, err)
		return
	}
	if ctx.Err() != nil {
		return
	}
	if rule := landingRuleOf(l.s.policy); rule.Query != "" {
		if _, ok := l.rt.capturedLanding(); !ok {
			if l.c.loginFail(l.s, l.a, loginMsgLandingMissing) {
				l.logFailure(loginMsgLandingMissing, loginLogDetail{class: "landing"})
			}
			return
		}
	}
	if err := l.binding.Finalize(ctx, pio, proof); err != nil {
		l.handleError(ctx, err)
		return
	}
	if ctx.Err() != nil {
		return
	}
	if !l.c.loginUpdate(l.s, l.a, func() { l.a.view.State = loginStateVerifying }) {
		return
	}
	landing, _ := l.rt.capturedLanding()
	landingOrigin := l.rt.landingOrigin()
	seenValues := l.rt.seenValues()
	l.rt.Close()
	if published, detail := l.c.completePortalAttemptWithLanding(ctx, l.s, l.a, l.jar, l.deadline, landingOrigin, landing, seenValues); !published {
		if reason, failed := l.attemptFailure(); failed {
			// A proof timeout has no step of its own: name the step the
			// attempt's runtime last reached, without claiming an answer.
			if detail.step == "" && detail.class == "timeout" && l.rt != nil {
				if step, _ := l.rt.lastHTTPStep(); step != "" {
					detail.step = step
				}
			}
			l.logFailure(reason, detail)
		}
	}
}

// validateProof checks the proof shape and that it is supported by what the
// attempt really did: a landed proof needs a successful landing on the exact
// portal origin, and a session-in-jar proof needs a portal cookie in the jar.
func (l *loginRun) validateProof(proof authn.Proof) error {
	if err := authn.ValidateProof(proof); err != nil {
		return err
	}
	switch proof.Kind {
	case authn.Landed:
		if !l.rt.landedOnPortal() {
			return errProofLanding
		}
	case authn.SessionInJar:
		u, err := url.Parse(l.rt.portalOrigin)
		if err != nil || u.Hostname() == "" {
			return errProofLanding
		}
		issuer := originOf(u)
		found := false
		for _, c := range l.jar.Snapshot() {
			if c.Issuer == issuer {
				found = true
				break
			}
		}
		if !found {
			return errProofLanding
		}
	}
	return nil
}

// loginLogDetail is what the failure log line reports about the failing step:
// its loggable host and path, the HTTP status of the answer (0 when there was
// no HTTP answer) and the fixed error class, logged when status is 0.
type loginLogDetail struct {
	step   string
	status int
	class  string
}

// loginTimeoutDetail is the detail of a failure that had no HTTP answer because
// the attempt deadline passed or the answer came too late.
func loginTimeoutDetail() loginLogDetail {
	return loginLogDetail{class: "timeout"}
}

// loginClientTimeoutDetail is the detail of a proof timeout: the proof
// client's own last request step, with no HTTP answer and the timeout class.
func loginClientTimeoutDetail(cl *client) loginLogDetail {
	step := ""
	if cl != nil {
		step, _ = cl.lastRequest()
	}
	return loginLogDetail{step: step, class: "timeout"}
}

// loginClientDetail builds the detail of a failure of the proof client: its
// last request's loggable step and status, and the fixed class of err. A class
// that by nature has no HTTP answer reports status 0.
func loginClientDetail(cl *client, err error) loginLogDetail {
	step, status := "", 0
	if cl != nil {
		step, status = cl.lastRequest()
	}
	class := loginErrorClass(err)
	if loginFailureWithoutAnswer(class) {
		status = 0
	}
	return loginLogDetail{step: step, status: status, class: class}
}

// fail records the attempt's failure and goes no further. A failure that was
// recorded for the attempt logs its one warning line.
func (l *loginRun) fail(msg string, err error) {
	if l.c.loginFail(l.s, l.a, msg) {
		l.logFailure(msg, l.runtimeFailureDetail(msg, err))
	}
}

// runtimeFailureDetail builds the detail of a runner failure from the last
// step the attempt's runtime reached. A failure class that by nature has no
// HTTP answer reports status 0, and a deadline failure is always a timeout
// with no answer, whatever the previous request answered.
func (l *loginRun) runtimeFailureDetail(msg string, err error) loginLogDetail {
	step, status := "", 0
	if l.rt != nil {
		step, status = l.rt.lastHTTPStep()
	}
	class := loginErrorClass(err)
	if msg == loginMsgTimedOut {
		class = "timeout"
	}
	if loginFailureWithoutAnswer(class) {
		status = 0
	}
	return loginLogDetail{step: step, status: status, class: class}
}

// loginFailureWithoutAnswer reports whether a failure class means the failing
// step itself had no HTTP answer.
func loginFailureWithoutAnswer(class string) bool {
	switch class {
	case "transport", "timeout", "cancelled", "url", "request", "prompt", "card", "contact", "input", "auth":
		return true
	}
	return false
}

// attemptFailure reports the fixed reason of a failure already recorded for
// the attempt, when the attempt is still the service's own and has failed.
func (l *loginRun) attemptFailure() (string, bool) {
	if l == nil || l.s == nil || l.a == nil {
		return "", false
	}
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	if l.s.login != l.a || l.a.view.State != loginStateFailed {
		return "", false
	}
	return l.a.view.Error, true
}

// logFailure writes the single warning line of a failed attempt: the service,
// the selected method, the loggable host and path of the failing step, its
// HTTP status (0 without an HTTP answer) and the owner-facing reason. A
// failure without an HTTP answer also names the error class. No query, body,
// cookie, token, dynamic path segment, personal code or phone ever enters the
// line.
func (l *loginRun) logFailure(reason string, detail loginLogDetail) {
	if l == nil || l.c == nil || l.c.opts.Logger == nil || l.s == nil || l.s.def == nil {
		return
	}
	attrs := []any{
		"service", l.s.def.Name(),
		"method", string(l.offer.Method),
		"step", detail.step,
		"status", detail.status,
		"reason", reason,
	}
	if detail.status == 0 {
		attrs = append(attrs, "class", detail.class)
	}
	l.c.opts.Logger.Warn("login failed", attrs...)
}

// loginErrorClass names the fixed class of a failure. It is one of a small set
// of words written here, never a portal value.
func loginErrorClass(err error) string {
	switch {
	case err == nil:
		return "login"
	case errors.Is(err, errLoginRuntimeTransport):
		return "transport"
	case errors.Is(err, errLoginRuntimeBlocked):
		return "blocked"
	case errors.Is(err, errLoginRuntimeExpired), errors.Is(err, errLoginRuntimeLateLanding):
		return "timeout"
	case errors.Is(err, errLoginRuntimeOver):
		return "cancelled"
	case errors.Is(err, errLoginRuntimeRedirects):
		return "redirects"
	case errors.Is(err, errLoginRuntimeURL), errors.Is(err, errLoginRuntimeRoute),
		errors.Is(err, errLoginRuntimeKey):
		return "url"
	case errors.Is(err, errLoginRuntimeBody), errors.Is(err, errLoginRuntimeEncoding),
		errors.Is(err, errLoginRuntimeImage):
		return "body"
	case errors.Is(err, errLoginRuntimeStatus):
		return "status"
	case errors.Is(err, errLoginRuntimeDecode), errors.Is(err, errLoginRuntimeSecret):
		return "decode"
	case errors.Is(err, errLoginRuntimeRequest), errors.Is(err, errLoginRuntimeArgs):
		return "request"
	case errors.Is(err, errLoginRuntimePrompt):
		return "prompt"
	case errors.Is(err, errLoginRuntimeAuth):
		return "auth"
	case errors.Is(err, errLoginRuntimeNoCard), errors.Is(err, errLoginRuntimeCard),
		errors.Is(err, errLoginRuntimeCardUsed):
		return "card"
	case errors.Is(err, errLoginRuntimeContact):
		return "contact"
	case errors.Is(err, errLoginRuntimeInput), errors.Is(err, errLoginRuntimeUsed):
		return "input"
	case errors.Is(err, errProofLanding):
		return "landing"
	}
	var taraErr *Error
	if errors.As(err, &taraErr) {
		switch taraErr.Code {
		case CodeTimeout:
			return "timeout"
		case CodeUpstream:
			if errors.Is(err, ErrTransport) {
				return "transport"
			}
			return "upstream"
		case CodeBadRequest:
			return "request"
		case CodeResourceDenied, CodeDenied:
			return "denied"
		case CodeStorage:
			return "storage"
		}
		return "provider"
	}
	return "provider"
}

// handleError records the fixed failure of one runner step. A cancelled
// attempt has already been cleared, so nothing is published for it.
func (l *loginRun) handleError(ctx context.Context, err error) {
	if ctx != nil && ctx.Err() != nil {
		return
	}
	var msg string
	switch {
	case errors.Is(err, errLoginRuntimeLateLanding):
		msg = loginStepFailureMessage(err, loginMsgNotCompleted)
	case errors.Is(err, errLoginRuntimeContact):
		msg = loginStepFailureMessage(err, loginMsgDetailsChanged)
	case l.c.clock != nil && !l.c.clock.Now().Before(l.deadline):
		msg = loginStepFailureMessage(err, loginMsgTimedOut)
	default:
		msg = loginFailureMessage(err)
	}
	l.fail(msg, err)
}

// loginStepReporter names the fixed step of a failed login. Only the four
// allowlisted names init, refresh, status and context are accepted.
type loginStepReporter interface {
	LoginStep() string
}

// loginStepOf returns the allowlisted step an error names, or "" when it names
// none or a value outside the fixed set.
func loginStepOf(err error) string {
	if err == nil {
		return ""
	}
	var reporter loginStepReporter
	if !errors.As(err, &reporter) {
		return ""
	}
	switch step := reporter.LoginStep(); step {
	case "init", "refresh", "status", "context":
		return step
	}
	return ""
}

// loginFailureMessage maps a runtime or provider failure to the fixed message
// the view may show. No portal text is ever carried over.
func loginFailureMessage(err error) string {
	msg := loginBaseFailureMessage(err)
	if step := loginStepOf(err); step != "" {
		return msg + " (" + step + ")"
	}
	return msg
}

// loginStepFailureMessage appends an allowlisted step name to a fixed fallback
// message when err names one.
func loginStepFailureMessage(err error, fallback string) string {
	if step := loginStepOf(err); step != "" {
		return fallback + " (" + step + ")"
	}
	return fallback
}

// loginStepError keeps one fixed step name attached to a replacement error.
type loginStepError struct {
	step string
	err  error
}

func (e loginStepError) Error() string     { return e.err.Error() }
func (e loginStepError) Unwrap() error     { return e.err }
func (e loginStepError) LoginStep() string { return e.step }

// preserveLoginStep reattaches step to err unless err already names one.
func preserveLoginStep(step string, err error) error {
	if err == nil || step == "" || loginStepOf(err) != "" {
		return err
	}
	return loginStepError{step: step, err: err}
}

// loginBaseFailureMessage is the fixed message before an allowlisted step name
// is added.
func loginBaseFailureMessage(err error) string {
	switch {
	case err == nil:
		return loginMsgNotCompleted
	case errors.Is(err, errLoginRuntimeExpired):
		return loginMsgTimedOut
	case errors.Is(err, errLoginRuntimeBlocked):
		return loginMsgFirewallBlocked
	case errors.Is(err, errLoginRuntimeContact):
		return loginMsgDetailsChanged
	case errors.Is(err, errLoginRuntimeAuth):
		return loginMsgNotCompleted
	case errors.Is(err, errLoginRuntimeURL):
		return loginMsgLeftHosts
	case errors.Is(err, errLoginRuntimeRedirects):
		return loginMsgUnreachable
	case errors.Is(err, errLoginRuntimeTransport):
		return loginMsgUnreachable
	case errors.Is(err, errLoginRuntimeOver), errors.Is(err, errLoginRuntimeArgs):
		return loginMsgNotCompleted
	case errors.Is(err, errLoginRuntimeBody), errors.Is(err, errLoginRuntimeEncoding),
		errors.Is(err, errLoginRuntimeImage), errors.Is(err, errLoginRuntimeStatus),
		errors.Is(err, errLoginRuntimeDecode), errors.Is(err, errLoginRuntimeSecret),
		errors.Is(err, errLoginRuntimeRequest), errors.Is(err, errLoginRuntimeKey):
		return loginMsgNotUnderstood
	case errors.Is(err, errLoginRuntimePrompt):
		return loginMsgNotUnderstood
	case errors.Is(err, errLoginRuntimeLateLanding):
		return loginMsgNotCompleted
	case errors.Is(err, errLoginRuntimeNoCard), errors.Is(err, errLoginRuntimeCard),
		errors.Is(err, errLoginRuntimeCardUsed), errors.Is(err, errProofLanding):
		return loginMsgNotCompleted
	case errors.Is(err, errLoginRuntimeUsed), errors.Is(err, errLoginRuntimeInput):
		return loginMsgNotCompleted
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "login was rejected"), strings.Contains(msg, "USER_REFUSED"):
		return loginMsgRejected
	case strings.Contains(msg, "session expired"):
		return loginMsgSessionGone
	case strings.Contains(msg, "was not understood"), strings.Contains(msg, "not understood"):
		return loginMsgNotUnderstood
	default:
		return loginMsgNotCompleted
	}
}

// applyLoginPrompt publishes one validated provider prompt into the attempt's
// view: only the surface's payload is kept and the revision advances.
func (c *Core) applyLoginPrompt(s *svc, a *loginAttempt, p authn.Prompt) error {
	if err := validRuntimePrompt(p); err != nil {
		return err
	}
	ok := c.loginUpdate(s, a, func() {
		a.view.DeviceLink = ""
		a.view.QRPNG = ""
		a.view.ControlCode = ""
		switch p.Surface {
		case authn.SurfaceQRLink:
			a.view.DeviceLink = p.DeviceLink
		case authn.SurfaceQRPNG:
			a.view.QRPNG = p.PNGDataURI
		case authn.SurfaceCompare:
			a.view.ControlCode = p.ControlCode
		}
		a.view.FrameUntil = p.FrameUntil
		if p.Verifying {
			a.view.State = loginStateVerifying
		}
	})
	if !ok {
		return errLoginRuntimeOver
	}
	return nil
}

// upgradeHopToHTTPS turns an http URL into https, dropping an explicit port
// :80. Any other scheme, and an https URL at all, is left as it is.
func upgradeHopToHTTPS(u *url.URL) {
	if u == nil || u.Scheme != "http" {
		return
	}
	u.Scheme = "https"
	if u.Port() != "80" {
		return
	}
	host := u.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	u.Host = host
}

// hostOf returns the host name of an absolute URL, or "" when it has none.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

package taratest

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// fakeNow is the time every Op the fake builds carries: tools must not read
// the real clock, and a fixed value makes their results reproducible.
var fakeNow = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// opTimeout bounds the handler, like one operation on the real core does. The
// handler gets a context of its own, detached from the caller's.
const opTimeout = 30 * time.Second

// FakeService is one service as it is handed to NewFakeBroker.
type FakeService struct {
	Name, Title string
	State       tara.State // "" means tara.StateDisabled
	Principal   *tara.Actor
	Actors      []tara.KnownActor
	Client      tara.Client // handed to tool handlers inside Run; may be nil
	Offers      []authn.Offer
	Clock       tara.Clock // nil means tara.RealClock{}
}

// Call is one recorded method call.
type Call struct {
	Method    string // "Enable", "Run", ...
	Service   string
	By        string            // Enable and Disable only
	ActorID   string            // Run only
	Login     tara.LoginOptions // BeginLogin only
	Enabled   bool              // SetCardEnabled only
	AttemptID string            // CancelAttempt and the browser methods only
	ViewerID  string            // ClaimBrowser and SubmitBrowser only
}

// serviceState is everything the fake remembers about one service.
type serviceState struct {
	status   tara.Status
	actors   []tara.KnownActor
	client   tara.Client
	login    tara.LoginView
	attempts int // logins started for this service, for the attempt id
	// notConnectedReason is the reason the service will show if it goes back
	// to not_connected. It is kept while the service is logging in or
	// connected, where Status.Reason must be empty.
	notConnectedReason string
	// offersConfigured distinguishes explicitly declared offers (including
	// empty or fully hidden sets) from an omitted Offers list, which keeps the
	// legacy test-fixture login methods.
	offersConfigured bool
	// cardOffers keeps the declared local-card offers that visibleOffers hides
	// from the base offer list.
	cardOffers []authn.Offer
	clock      tara.Clock

	// loginOffer and agentPrincipal pin the active attempt's selection and
	// expected principal for matching agent joins.
	loginOffer     authn.Offer
	agentPrincipal string

	// Browser controller state of the current attempt, mirroring the core.
	browserLaunch     authn.BrowserLaunch
	browserHasLaunch  bool
	browserController string
	browserChallenge  string
	browserResult     authn.BrowserResult
	browserDelivered  bool
}

// now reads the service clock; NewFakeBroker always installs one.
func (s *serviceState) now() time.Time {
	if s.clock == nil {
		return tara.RealClock{}.Now()
	}
	return s.clock.Now()
}

// FakeBroker implements tara.Broker in memory. All methods are safe for
// concurrent use.
type FakeBroker struct {
	mu       sync.Mutex
	order    []string // service names, in construction order
	state    map[string]*serviceState
	calls    []Call
	failures map[string]error // FailNext, by method name; one shot
	block    chan struct{}    // BlockRun, nil when Run must not wait
}

// NewFakeBroker builds a broker with the given services, in that order. It
// panics on a service without a name or with a name already used: either would
// make Statuses and the lookups disagree with what the test meant.
func NewFakeBroker(services ...FakeService) *FakeBroker {
	b := &FakeBroker{
		state:    make(map[string]*serviceState, len(services)),
		failures: make(map[string]error),
	}
	for _, s := range services {
		if s.Name == "" {
			panic("taratest.NewFakeBroker: a service has no name")
		}
		if _, dup := b.state[s.Name]; dup {
			panic(fmt.Sprintf("taratest.NewFakeBroker: two services are named %q", s.Name))
		}
		state := s.State
		if state == "" {
			state = tara.StateDisabled
		}
		clock := s.Clock
		if clock == nil {
			clock = tara.RealClock{}
		}
		b.order = append(b.order, s.Name)
		b.state[s.Name] = &serviceState{
			status: tara.Status{
				Offers:    visibleOffers(s.Offers),
				Service:   s.Name,
				Title:     s.Title,
				State:     state,
				Principal: copyActor(s.Principal),
			},
			actors:           append([]tara.KnownActor(nil), s.Actors...),
			client:           s.Client,
			offersConfigured: s.Offers != nil,
			cardOffers:       localCardOffers(s.Offers),
			clock:            clock,
		}
	}
	return b
}

// --- controls for tests
//
// The controls are not tara.Broker methods, so they record no Call. A control
// that names a service the broker does not have panics: silently doing nothing
// would hide a typo in the test.

// SetStatus replaces the whole status of st.Service.
func (b *FakeBroker) SetStatus(st tara.Status) {
	b.mu.Lock()
	defer b.mu.Unlock()
	svc := b.serviceLocked(st.Service, "SetStatus")
	svc.offersConfigured = st.Offers != nil
	svc.cardOffers = localCardOffers(st.Offers)
	st.Offers = visibleOffers(st.Offers)
	svc.status = copyStatus(st)
	if st.State == tara.StateNotConnected {
		svc.notConnectedReason = st.Reason
	}
}

// SetActors replaces the actor list of service.
func (b *FakeBroker) SetActors(service string, a []tara.KnownActor) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.serviceLocked(service, "SetActors").actors = append([]tara.KnownActor(nil), a...)
}

// SetLogin replaces the login view of service.
func (b *FakeBroker) SetLogin(service string, v tara.LoginView) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.serviceLocked(service, "SetLogin").login = v
}

// SetClient replaces the client that Run hands to tool handlers.
func (b *FakeBroker) SetClient(service string, c tara.Client) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.serviceLocked(service, "SetClient").client = c
}

// FinishLogin makes the current login attempt succeed: state connected,
// principal set, view "done".
func (b *FakeBroker) FinishLogin(service string, principal tara.Actor) {
	b.mu.Lock()
	defer b.mu.Unlock()
	svc := b.serviceLocked(service, "FinishLogin")
	svc.status.State = tara.StateConnected
	svc.status.Reason = ""
	svc.status.Principal = copyActor(&principal)
	svc.status.SessionGen++
	resetFakeBrowser(svc)
	advanceLoginView(&svc.login, "done", "")
}

// FailLogin makes the current login attempt fail: state not_connected, view
// "failed" with msg. The reason is the one the service had before the attempt:
// a login that failed says nothing about why the previous session ended.
func (b *FakeBroker) FailLogin(service, msg string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	svc := b.serviceLocked(service, "FailLogin")
	svc.status.State = tara.StateNotConnected
	svc.status.Reason = svc.notConnectedReason
	resetFakeBrowser(svc)
	advanceLoginView(&svc.login, "failed", msg)
}

// FailNext makes the next call of the named method return err. method is the
// Go method name: "Enable", "Disable", "BeginLogin", "Run", "Rediscover",
// "Actors", "Status". It panics on any other name, and on a nil error, so that
// a typo cannot leave the injection silently unarmed.
func (b *FakeBroker) FailNext(method string, err error) {
	switch method {
	case "Enable", "Disable", "SetCardEnabled", "BeginLogin", "Run", "Rediscover", "Actors", "Status", "ClaimBrowser", "SubmitBrowser", "CheckStoredSession":
	default:
		panic(fmt.Sprintf("taratest.FakeBroker.FailNext: no method named %q can fail", method))
	}
	if err == nil {
		panic("taratest.FakeBroker.FailNext: nil error")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failures[method] = err
}

// BlockRun makes Run wait, after it was called and before authorize, until
// release is called. release may be called more than once.
func (b *FakeBroker) BlockRun() (release func()) {
	b.mu.Lock()
	block := make(chan struct{})
	b.block = block
	b.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			if b.block == block {
				b.block = nil
			}
			b.mu.Unlock()
			close(block)
		})
	}
}

// Calls returns every recorded call, in order.
func (b *FakeBroker) Calls() []Call {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]Call(nil), b.calls...)
}

// ResetCalls forgets every recorded call.
func (b *FakeBroker) ResetCalls() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = nil
}

// --- tara.Broker

func (b *FakeBroker) Statuses() []tara.Status {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, Call{Method: "Statuses"})

	out := make([]tara.Status, 0, len(b.order))
	for _, name := range b.order {
		out = append(out, copyStatus(b.state[name].status))
	}
	return out
}

func (b *FakeBroker) Status(service string) (tara.Status, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	svc, err := b.beginLocked(Call{Method: "Status", Service: service})
	if err != nil {
		return tara.Status{}, err
	}
	return copyStatus(svc.status), nil
}

func (b *FakeBroker) SetCardEnabled(service, by string, enabled bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	svc, err := b.beginLocked(Call{Method: "SetCardEnabled", Service: service, By: by, Enabled: enabled})
	if err != nil {
		return err
	}
	svc.status.CardOn = enabled
	if !enabled {
		svc.status.CardEligible = false
		svc.status.CardStop = ""
	}
	return nil
}

func (b *FakeBroker) Enable(service, by string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	svc, err := b.beginLocked(Call{Method: "Enable", Service: service, By: by})
	if err != nil {
		return err
	}
	if svc.status.State == tara.StateDisabled {
		svc.status.State = tara.StateNotConnected
		svc.status.Reason = "never"
		svc.notConnectedReason = "never"
	}
	return nil
}

func (b *FakeBroker) Disable(service, by string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	svc, err := b.beginLocked(Call{Method: "Disable", Service: service, By: by})
	if err != nil {
		return err
	}
	svc.status.State = tara.StateDisabled
	svc.status.Reason = ""
	svc.login = tara.LoginView{}
	svc.loginOffer = authn.Offer{}
	svc.agentPrincipal = ""
	resetFakeBrowser(svc)
	return nil
}

func (b *FakeBroker) BeginLogin(service string, opt tara.LoginOptions) (attemptID string, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	svc, err := b.beginLocked(Call{Method: "BeginLogin", Service: service, Login: opt})
	if err != nil {
		return "", err
	}
	if svc.status.State != tara.StateNotConnected && svc.status.State != tara.StateLoggingIn {
		return "", tara.Errf(tara.CodeBadRequest, "service is not waiting for a login")
	}
	switch opt.Source {
	case tara.Owner:
		if opt.TokenID != 0 || opt.ExpectedPrincipal != "" {
			return "", tara.Errf(tara.CodeBadRequest, fakeLoginErrSourceConflict)
		}
	case tara.Agent:
		if opt.TokenID <= 0 || opt.ExpectedPrincipal == "" {
			return "", tara.Errf(tara.CodeBadRequest, fakeLoginErrAgentArgs)
		}
		if opt.Phone != "" || opt.IDCode != "" {
			return "", tara.Errf(tara.CodeBadRequest, fakeLoginErrSourceInputs)
		}
		if opt.Method == tara.LoginIDCard {
			return "", tara.Errf(tara.CodeBadRequest, fakeLoginErrAgentCard)
		}
	case tara.AutomaticCard:
		return "", tara.Errf(tara.CodeBadRequest, fakeLoginErrSourceUnavailable)
	case tara.AgentCard:
		if opt.TokenID <= 0 || opt.ExpectedPrincipal == "" {
			return "", tara.Errf(tara.CodeBadRequest, fakeLoginErrAgentArgs)
		}
		if opt.Phone != "" || opt.IDCode != "" {
			return "", tara.Errf(tara.CodeBadRequest, fakeLoginErrSourceInputs)
		}
		if opt.Method != "" && opt.Method != tara.LoginIDCard {
			return "", tara.Errf(tara.CodeBadRequest, fakeLoginErrMethodUnsupported)
		}
		opt.Method = tara.LoginIDCard
	default:
		return "", tara.Errf(tara.CodeBadRequest, fakeLoginErrUnknownSource)
	}
	var offer authn.Offer
	if opt.Source == tara.AgentCard {
		if len(svc.cardOffers) == 0 {
			return "", tara.Errf(tara.CodeBadRequest, fakeLoginErrSourceUnavailable)
		}
		offer, err = selectFakeOffer(svc.cardOffers, true, opt)
	} else {
		offer, err = selectFakeOffer(svc.status.Offers, svc.offersConfigured, opt)
	}
	if err != nil {
		return "", err
	}
	if opt.Source == tara.Agent && (offer.LocalCard || offer.Method == tara.LoginIDCard) {
		return "", tara.Errf(tara.CodeBadRequest, fakeLoginErrAgentCard)
	}
	switch offer.Method {
	case tara.LoginSmartIDQR:
	case tara.LoginIDCard:
		if !offer.LocalCard || (opt.Source != tara.AgentCard && opt.Source != tara.Owner) {
			return "", tara.Errf(tara.CodeBadRequest, fakeLoginErrMethodUnsupported)
		}
	case tara.LoginSmartIDCode:
		if opt.Source != tara.Agent {
			return "", tara.Errf(tara.CodeBadRequest, fakeLoginErrMethodUnsupported)
		}
		if !offer.StoredPush {
			return "", tara.Errf(tara.CodeBadRequest, fakeLoginErrStoredPushMissing)
		}
	case tara.LoginMobileID:
		if opt.Source == tara.Agent {
			if !offer.StoredPush {
				return "", tara.Errf(tara.CodeBadRequest, fakeLoginErrStoredPushMissing)
			}
		} else if opt.Phone == "" || opt.IDCode == "" {
			return "", tara.Errf(tara.CodeBadRequest, "phone number and personal code are required")
		}
	default:
		return "", tara.Errf(tara.CodeBadRequest, fakeLoginErrMethodUnsupported)
	}
	active := svc.status.State == tara.StateLoggingIn && svc.login.AttemptID != "" &&
		(svc.login.Deadline.IsZero() || svc.now().Before(svc.login.Deadline))
	if opt.Source == tara.Agent && active {
		if svc.login.Source == tara.Agent && svc.agentPrincipal == opt.ExpectedPrincipal &&
			sameFakeLoginOffer(svc.loginOffer, offer) {
			return svc.login.AttemptID, nil
		}
		return "", tara.Errf(tara.CodeBadRequest, fakeLoginErrAttemptConflict)
	}
	if opt.Source == tara.AgentCard && opt.JoinAttempt != "" {
		if active && svc.login.Source == tara.AgentCard && svc.login.AttemptID == opt.JoinAttempt &&
			svc.agentPrincipal == opt.ExpectedPrincipal && sameFakeLoginOffer(svc.loginOffer, offer) {
			return svc.login.AttemptID, nil
		}
		return "", tara.Errf(tara.CodeDenied, "the login attempt is no longer running")
	}
	if opt.Source == tara.AgentCard && active {
		if svc.login.Source == tara.AgentCard && svc.agentPrincipal == opt.ExpectedPrincipal &&
			sameFakeLoginOffer(svc.loginOffer, offer) {
			return svc.login.AttemptID, nil
		}
		return "", tara.Errf(tara.CodeBadRequest, fakeLoginErrAttemptConflict)
	}

	// The reason belongs to not_connected; remember it for when the login ends.
	if svc.status.State == tara.StateNotConnected {
		svc.notConnectedReason = svc.status.Reason
	}
	svc.attempts++
	svc.status.State = tara.StateLoggingIn
	svc.status.Reason = ""
	resetFakeBrowser(svc)
	svc.loginOffer = copyOffer(offer)
	svc.agentPrincipal = ""
	view := tara.LoginView{
		AttemptID: fmt.Sprintf("attempt-%d", svc.attempts),
		Binding:   offer.Binding,
		Provider:  offer.Provider,
		Method:    offer.Method,
		State:     "pending",
		Surface:   offer.Surface,
		Need:      offer.Input,
		Revision:  1,
		Deadline:  svc.now().Add(tara.LoginTimeout),
		Source:    opt.Source,
	}
	if opt.Source == tara.Agent || opt.Source == tara.AgentCard {
		svc.agentPrincipal = opt.ExpectedPrincipal
		view.StarterID = opt.TokenID
	}
	svc.login = view
	return svc.login.AttemptID, nil
}

func (b *FakeBroker) Login(service string) tara.LoginView {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, Call{Method: "Login", Service: service})
	svc, ok := b.state[service]
	if !ok {
		return tara.LoginView{}
	}
	view := svc.login
	now := svc.now()
	switch {
	case !view.Deadline.IsZero() && !now.Before(view.Deadline):
		clearFakePrompts(&view)
	case !view.FrameUntil.IsZero() && !now.Before(view.FrameUntil):
		clearFakePrompts(&view)
	}
	return view
}

func (b *FakeBroker) CancelAttempt(service, attemptID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, Call{Method: "CancelAttempt", Service: service, AttemptID: attemptID})
	if attemptID == "" {
		return false
	}
	svc, ok := b.state[service]
	if !ok {
		return false
	}
	if svc.status.State != tara.StateLoggingIn || svc.login.AttemptID != attemptID {
		return false
	}
	b.cancelLocked(svc)
	return true
}

// cancelLocked puts a logging-in service back to not connected and forgets
// its view, keeping the reason it had before the attempt.
func (b *FakeBroker) cancelLocked(svc *serviceState) {
	svc.status.State = tara.StateNotConnected
	svc.status.Reason = svc.notConnectedReason
	svc.login = tara.LoginView{}
	svc.loginOffer = authn.Offer{}
	svc.agentPrincipal = ""
	resetFakeBrowser(svc)
}

func (b *FakeBroker) CancelLogin(service string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, Call{Method: "CancelLogin", Service: service})
	svc, ok := b.state[service]
	if !ok {
		return
	}
	if svc.status.State != tara.StateLoggingIn {
		return
	}
	// Cancelling a login says nothing about why the previous session ended, so
	// the reason it had before the attempt comes back.
	b.cancelLocked(svc)
}

// SetBrowserLaunch arms the one browser launch the next browser controller
// claim hands out for service. It refuses a second interaction on the same
// attempt and any launch outside the real controller's bounds.
func (b *FakeBroker) SetBrowserLaunch(service string, launch authn.BrowserLaunch) {
	b.mu.Lock()
	defer b.mu.Unlock()
	svc := b.serviceLocked(service, "SetBrowserLaunch")
	if svc.status.State != tara.StateLoggingIn {
		panic("taratest.FakeBroker.SetBrowserLaunch: no login attempt is active")
	}
	if svc.browserHasLaunch || svc.browserDelivered || svc.browserController != "" || svc.browserChallenge != "" {
		panic("taratest.FakeBroker.SetBrowserLaunch: the attempt already has a browser interaction")
	}
	checked, ok := validFakeBrowserLaunch(svc, launch)
	if !ok {
		panic("taratest.FakeBroker.SetBrowserLaunch: invalid browser launch")
	}
	svc.browserLaunch = checked
	svc.browserHasLaunch = true
}

// BrowserResult returns the browser result consumed for the service's current
// attempt, if any.
func (b *FakeBroker) BrowserResult(service string) (authn.BrowserResult, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	svc := b.serviceLocked(service, "BrowserResult")
	if !svc.browserDelivered {
		return authn.BrowserResult{}, false
	}
	return svc.browserResult, true
}

// resetFakeBrowser forgets the browser interaction of one attempt.
func resetFakeBrowser(svc *serviceState) {
	svc.browserLaunch = authn.BrowserLaunch{}
	svc.browserHasLaunch = false
	svc.browserController = ""
	svc.browserChallenge = ""
	svc.browserResult = authn.BrowserResult{}
	svc.browserDelivered = false
}

const (
	fakeBrowserValueLimit = 4096
	fakeBrowserPathLimit  = 2048
)

func fakeBrowserText(s string) bool {
	if len(s) > fakeBrowserValueLimit {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	return true
}

func fakeBrowserToken(s string) bool { return s != "" && fakeBrowserText(s) }

func validFakeBrowserResult(r authn.BrowserResult) bool {
	return fakeBrowserToken(r.Challenge) && fakeBrowserToken(r.ReturnToken) && fakeBrowserText(r.State)
}

func validFakeBrowserPath(path string) bool {
	if path == "" {
		return true
	}
	if len(path) > fakeBrowserPathLimit || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return false
	}
	if strings.ContainsAny(path, "?#\\ ") {
		return false
	}
	for i := 0; i < len(path); i++ {
		if path[i] < 0x20 || path[i] == 0x7f {
			return false
		}
	}
	for _, segment := range strings.Split(path, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

func validFakeBrowserOrigin(raw string) bool {
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil ||
		u.Opaque != "" || u.Path != "" || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.RawFragment != "" {
		return false
	}
	return !strings.ContainsAny(raw, "#? ")
}

// validFakeBrowserLaunch mirrors the real controller's launch bounds and
// method checks and clamps the launch deadline to the attempt's deadline.
func validFakeBrowserLaunch(svc *serviceState, launch authn.BrowserLaunch) (authn.BrowserLaunch, bool) {
	switch launch.Method {
	case tara.LoginSmartIDQR, tara.LoginSmartIDCode, tara.LoginMobileID, tara.LoginIDCard:
	default:
		return authn.BrowserLaunch{}, false
	}
	if launch.Method != svc.login.Method {
		return authn.BrowserLaunch{}, false
	}
	if !fakeBrowserText(launch.Origin) || !validFakeBrowserOrigin(launch.Origin) {
		return authn.BrowserLaunch{}, false
	}
	if !validFakeBrowserPath(launch.Path) {
		return authn.BrowserLaunch{}, false
	}
	if !fakeBrowserToken(launch.SessionToken) || !fakeBrowserText(launch.State) {
		return authn.BrowserLaunch{}, false
	}
	now := svc.now()
	if !svc.login.Deadline.IsZero() && !now.Before(svc.login.Deadline) {
		return authn.BrowserLaunch{}, false
	}
	if launch.Until.IsZero() || launch.Until.After(svc.login.Deadline) {
		launch.Until = svc.login.Deadline
	}
	if !launch.Until.IsZero() && !now.Before(launch.Until) {
		return authn.BrowserLaunch{}, false
	}
	return launch, true
}

func fakeBrowserChallenge() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf[:]), nil
}

// ClaimBrowser reserves the one browser controller of the named attempt.
func (b *FakeBroker) ClaimBrowser(service, attemptID, viewerID string) (authn.BrowserLaunch, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, Call{Method: "ClaimBrowser", Service: service, AttemptID: attemptID, ViewerID: viewerID})
	if !fakeBrowserToken(viewerID) || attemptID == "" || service == "" {
		return authn.BrowserLaunch{}, tara.Errf(tara.CodeBadRequest, "invalid browser login arguments")
	}
	svc, ok := b.state[service]
	if !ok {
		return authn.BrowserLaunch{}, tara.Errf(tara.CodeBadRequest, "unknown service")
	}
	if err := b.takeFailureLocked("ClaimBrowser"); err != nil {
		return authn.BrowserLaunch{}, err
	}
	if svc.status.State != tara.StateLoggingIn || svc.login.AttemptID != attemptID {
		return authn.BrowserLaunch{}, tara.Errf(tara.CodeBadRequest, "no such login attempt")
	}
	if svc.login.Source != tara.Owner {
		return authn.BrowserLaunch{}, tara.Errf(tara.CodeBadRequest, "this login may not use a browser")
	}
	now := svc.now()
	if !svc.login.Deadline.IsZero() && !now.Before(svc.login.Deadline) {
		return authn.BrowserLaunch{}, tara.Errf(tara.CodeTimeout, "the browser login timed out")
	}
	if svc.browserHasLaunch && !svc.browserLaunch.Until.IsZero() && !now.Before(svc.browserLaunch.Until) {
		return authn.BrowserLaunch{}, tara.Errf(tara.CodeTimeout, "the browser login timed out")
	}
	if svc.browserDelivered {
		return authn.BrowserLaunch{}, tara.Errf(tara.CodeBadRequest, "the browser result was already submitted")
	}
	if !svc.browserHasLaunch {
		return authn.BrowserLaunch{}, tara.Errf(tara.CodeBadRequest, "no browser interaction is waiting")
	}
	if svc.browserController != "" {
		return authn.BrowserLaunch{}, tara.Errf(tara.CodeBadRequest, "the login attempt already has a controller")
	}
	challenge, err := fakeBrowserChallenge()
	if err != nil {
		return authn.BrowserLaunch{}, tara.Errf(tara.CodeUpstream, "could not start a browser login")
	}
	launch := svc.browserLaunch
	launch.Challenge = challenge
	svc.browserController = viewerID
	svc.browserChallenge = challenge
	return launch, nil
}

// SubmitBrowser consumes the controller's browser result once.
func (b *FakeBroker) SubmitBrowser(service, attemptID, viewerID string, result authn.BrowserResult) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, Call{Method: "SubmitBrowser", Service: service, AttemptID: attemptID, ViewerID: viewerID})
	if !fakeBrowserToken(viewerID) || !validFakeBrowserResult(result) || attemptID == "" || service == "" {
		return tara.Errf(tara.CodeBadRequest, "invalid browser login arguments")
	}
	svc, ok := b.state[service]
	if !ok {
		return tara.Errf(tara.CodeBadRequest, "unknown service")
	}
	if err := b.takeFailureLocked("SubmitBrowser"); err != nil {
		return err
	}
	if svc.status.State != tara.StateLoggingIn || svc.login.AttemptID != attemptID {
		return tara.Errf(tara.CodeBadRequest, "no such login attempt")
	}
	if svc.login.Source != tara.Owner {
		return tara.Errf(tara.CodeBadRequest, "this login may not use a browser")
	}
	now := svc.now()
	if !svc.login.Deadline.IsZero() && !now.Before(svc.login.Deadline) {
		return tara.Errf(tara.CodeTimeout, "the browser login timed out")
	}
	if !svc.browserHasLaunch {
		return tara.Errf(tara.CodeBadRequest, "no browser interaction is waiting")
	}
	if !svc.browserLaunch.Until.IsZero() && !now.Before(svc.browserLaunch.Until) {
		return tara.Errf(tara.CodeTimeout, "the browser login timed out")
	}
	if svc.browserDelivered {
		return tara.Errf(tara.CodeBadRequest, "the browser result was already submitted")
	}
	if svc.browserController == "" || svc.browserController != viewerID {
		return tara.Errf(tara.CodeBadRequest, "not the browser controller of this login")
	}
	if result.Challenge != svc.browserChallenge || result.State != svc.browserLaunch.State {
		return tara.Errf(tara.CodeBadRequest, "the browser result does not match the launch")
	}
	svc.browserResult = result
	svc.browserDelivered = true
	return nil
}

// Run follows the order of events the real core documents: Reject or
// Authorize, then the handler, then Finish.
func (b *FakeBroker) Run(ctx context.Context, service, actorID string, hooks tara.RunHooks,
	fn func(ctx context.Context, op *tara.Op) (any, error),
) (result any, subject tara.Actor, err error) {
	b.mu.Lock()
	b.calls = append(b.calls, Call{Method: "Run", Service: service, ActorID: actorID})
	if err := b.takeFailureLocked("Run"); err != nil {
		b.mu.Unlock()
		// An injected failure ends the operation before Authorize, so it is a
		// rejection like any other: exactly one hook runs per Run.
		reject(hooks, err)
		return nil, tara.Actor{}, err
	}
	svc, ok := b.state[service]
	if !ok {
		b.mu.Unlock()
		err := tara.Errf(tara.CodeBadRequest, "unknown service")
		reject(hooks, err)
		return nil, tara.Actor{}, err
	}
	status := copyStatus(svc.status)
	actors := append([]tara.KnownActor(nil), svc.actors...)
	client := svc.client
	block := b.block
	b.mu.Unlock()

	if status.State != tara.StateConnected {
		err := tara.Errf(tara.CodeNotConnected, "service is not connected")
		reject(hooks, err)
		return nil, tara.Actor{}, err
	}

	// A waiting Run models an operation queued behind another one.
	if block != nil {
		select {
		case <-block:
			// Release and cancellation can be ready at the same moment, and
			// select then picks either case. Ask again before treating the
			// operation as live: a caller that gave up is never authorized.
			if ctx.Err() != nil {
				err := tara.Errf(tara.CodeTimeout, "the caller gave up while the operation was queued")
				reject(hooks, err)
				return nil, tara.Actor{}, err
			}
		case <-ctx.Done():
			err := tara.Errf(tara.CodeTimeout, "the caller gave up while the operation was queued")
			reject(hooks, err)
			return nil, tara.Actor{}, err
		}
	}

	var principal tara.Actor
	if status.Principal != nil {
		principal = *status.Principal
	}

	if hooks.Authorize != nil {
		if err := hooks.Authorize(principal); err != nil {
			return nil, tara.Actor{}, err
		}
	}

	if hooks.Confirmed && !hooks.Write {
		err = tara.Errf(tara.CodeBadRequest, "confirmed operation requires write authority")
	} else if subject, ok = resolveActor(actorID, principal, actors); !ok {
		err = tara.Errf(tara.CodeActorRefused, "the portal does not let this session act as that identity")
		subject = tara.Actor{}
	} else {
		var contact tara.OwnerContact
		if fc, ok := client.(*FakeClient); ok && fc != nil {
			fc.mu.Lock()
			contact = fc.contact
			fc.mu.Unlock()
		}
		opCtx, cancel := context.WithTimeout(context.Background(), opTimeout)
		defer cancel()
		op := &tara.Op{Subject: subject, Principal: principal, Now: fakeNow, Contact: contact, SessionGen: status.SessionGen}
		newClient := func(write, single bool) (tara.Client, func()) {
			if fc, ok := client.(*FakeClient); ok && fc != nil {
				authority := tara.Authority{Agent: true, ToolName: hooks.ToolName, Write: write}
				fork := fc.forkWithAuthority(&authority)
				fork.singleWrite = single
				return fork, fork.Close
			}
			return client, nil
		}
		grantConfirmedWrite := func(c tara.Client) {
			if fc, ok := c.(*FakeClient); ok && fc != nil {
				fc.mu.Lock()
				fc.hasAuthority = true
				fc.toolAuthority = tara.Authority{Agent: true, ToolName: hooks.ToolName, Write: true}
				fc.singleWrite = true
				fc.mu.Unlock()
			}
		}
		runStep := func(step func(context.Context, *tara.Op) (any, error), c tara.Client, closeClient func()) (any, error) {
			op.Client = c
			if closeClient == nil {
				return callHandler(step, opCtx, op)
			}
			defer closeClient()
			return callHandler(step, opCtx, op)
		}
		if !hooks.Confirmed {
			c, closeClient := newClient(hooks.Write, false)
			result, err = runStep(fn, c, closeClient)
		} else {
			runConfirmed := func() (any, error) {
				c, closeClient := newClient(false, false)
				if closeClient != nil {
					defer closeClient()
				}
				op.Client = c
				result, err := callHandler(fn, opCtx, op)
				if err != nil {
					return result, err
				}
				if hooks.Confirm == nil || hooks.Dispatch == nil {
					return nil, tara.Errf(tara.CodeUpstream, "invalid preview")
				}
				dispatch, cerr := hooks.Confirm(subject, principal, result)
				if cerr != nil {
					return nil, cerr
				}
				if !dispatch {
					return result, nil
				}
				b.mu.Lock()
				cur := b.state[service]
				same := cur != nil && cur.status.State == tara.StateConnected &&
					cur.status.SessionGen == status.SessionGen
				b.mu.Unlock()
				if !same {
					return nil, tara.Errf(tara.CodeNotConnected, "session changed")
				}
				grantConfirmedWrite(c)
				return callHandler(hooks.Dispatch, opCtx, op)
			}
			result, err = runConfirmed()
		}
	}

	if hooks.Finish != nil {
		result, err = hooks.Finish(subject, result, err)
	}
	return result, subject, err
}

func (b *FakeBroker) Actors(service string) ([]tara.KnownActor, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	svc, err := b.beginLocked(Call{Method: "Actors", Service: service})
	if err != nil {
		return nil, err
	}
	return append([]tara.KnownActor(nil), svc.actors...), nil
}

// CheckStoredSession reports whether a fake service currently presents a live
// connected session; it records a call and supports FailNext.
func (b *FakeBroker) CheckStoredSession(ctx context.Context, service string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	svc, err := b.beginLocked(Call{Method: "CheckStoredSession", Service: service})
	if err != nil {
		return false, err
	}
	return svc.status.State == tara.StateConnected, nil
}

func (b *FakeBroker) Rediscover(ctx context.Context, service string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	svc, err := b.beginLocked(Call{Method: "Rediscover", Service: service})
	if err != nil {
		return err
	}
	if svc.status.State != tara.StateConnected {
		return tara.Errf(tara.CodeNotConnected, "service is not connected")
	}
	return nil
}

// beginLocked records a call, consumes the FailNext armed for its method and
// finds the service it names. It is the prologue every failing method shares:
// a call is recorded before anything else, including before a failure.
func (b *FakeBroker) beginLocked(c Call) (*serviceState, error) {
	b.calls = append(b.calls, c)
	if err := b.takeFailureLocked(c.Method); err != nil {
		return nil, err
	}
	svc, ok := b.state[c.Service]
	if !ok {
		return nil, tara.Errf(tara.CodeBadRequest, "unknown service")
	}
	return svc, nil
}

// serviceLocked finds a service for a control, under b.mu. It panics on an
// unknown name: a control that names a service the test never built is a bug
// in the test, and doing nothing would hide it.
func (b *FakeBroker) serviceLocked(service, method string) *serviceState {
	svc, ok := b.state[service]
	if !ok {
		panic(fmt.Sprintf("taratest.FakeBroker.%s: unknown service %q", method, service))
	}
	return svc
}

// takeFailureLocked consumes the FailNext armed for method, under b.mu.
func (b *FakeBroker) takeFailureLocked(method string) error {
	err, ok := b.failures[method]
	if !ok {
		return nil
	}
	delete(b.failures, method)
	return err
}

// reject calls hooks.Reject when the caller set one.
func reject(hooks tara.RunHooks, err error) {
	if hooks.Reject != nil {
		hooks.Reject(err)
	}
}

// resolveActor turns the actorID of Run into the subject, and reports whether
// the session may act as it: "" is the principal; anyone else has to be in the
// service's actor list and not marked SwitchNo.
func resolveActor(actorID string, principal tara.Actor, actors []tara.KnownActor) (tara.Actor, bool) {
	if actorID == "" || actorID == principal.ID {
		return principal, true
	}
	for _, a := range actors {
		if a.ID != actorID {
			continue
		}
		if a.Switchable == tara.SwitchNo {
			return tara.Actor{}, false
		}
		return a.Actor, true
	}
	return tara.Actor{}, false
}

// callHandler runs a tool handler and turns a panic into the error the core
// would report. The panic value itself is dropped: it may hold portal text.
func callHandler(fn func(context.Context, *tara.Op) (any, error), ctx context.Context, op *tara.Op) (result any, err error) {
	if fn == nil {
		return nil, nil
	}
	defer func() {
		if r := recover(); r != nil {
			result = nil
			err = tara.Errf(tara.CodeUpstream, "internal error")
		}
	}()
	return fn(ctx, op)
}

// copyActor copies what a caller could otherwise change behind the fake's
// back, and keeps a nil pointer nil.
func copyActor(a *tara.Actor) *tara.Actor {
	if a == nil {
		return nil
	}
	c := *a
	return &c
}

// copyStatus copies a status, principal and offers included.
func copyStatus(st tara.Status) tara.Status {
	st.Principal = copyActor(st.Principal)
	st.Offers = copyOffers(st.Offers)
	return st
}

// copyOffers copies offers and their nested choices slices.
func copyOffers(in []authn.Offer) []authn.Offer {
	if in == nil {
		return nil
	}
	out := make([]authn.Offer, len(in))
	for i, o := range in {
		out[i] = copyOffer(o)
	}
	return out
}

func localCardOffers(in []authn.Offer) []authn.Offer {
	var out []authn.Offer
	for _, o := range in {
		if o.LocalCard {
			out = append(out, copyOffer(o))
		}
	}
	return out
}

func copyOffer(o authn.Offer) authn.Offer {
	out := o
	if o.Choices != nil {
		out.Choices = append([]authn.Method(nil), o.Choices...)
	}
	return out
}

// visibleOffers copies the offers that are enabled at this stage: browser-only
// forms wait for E22 and the local card waits for E17, as in the core.
func visibleOffers(in []authn.Offer) []authn.Offer {
	var out []authn.Offer
	for _, o := range in {
		if o.LocalCard || o.Surface == authn.SurfaceWidget || o.Surface == authn.SurfaceRedirect {
			continue
		}
		out = append(out, copyOffer(o))
	}
	return out
}

// The fixed refusals of a login selection, kept identical to the core's.
const (
	fakeLoginErrUnknownMethod      = "unknown login method"
	fakeLoginErrBindingUnavailable = "login binding is not available"
	fakeLoginErrMethodUnavailable  = "login method is not offered"
	fakeLoginErrSelectionAmbiguous = "login selection is ambiguous"
	fakeLoginErrSourceUnavailable  = "login source is not available"
	fakeLoginErrUnknownSource      = "unknown login source"
	fakeLoginErrMethodUnsupported  = "login method is not supported"
	fakeLoginErrStoredPushMissing  = "login method does not support stored inputs"
	fakeLoginErrAgentArgs          = "agent login needs a token and expected principal"
	fakeLoginErrSourceConflict     = "login options conflict with the login source"
	fakeLoginErrSourceInputs       = "login details are not accepted for this source"
	fakeLoginErrAgentCard          = "an agent may not use local signing"
	fakeLoginErrAttemptConflict    = "another login attempt is in progress"
)

// sameFakeLoginOffer compares two offers by every capability field.
func sameFakeLoginOffer(a, b authn.Offer) bool {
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

// selectFakeOffer resolves a selection like the core does.
func selectFakeOffer(offers []authn.Offer, configured bool, opt tara.LoginOptions) (authn.Offer, error) {
	if !configured {
		if opt.Binding != "" {
			return authn.Offer{}, tara.Errf(tara.CodeBadRequest, fakeLoginErrBindingUnavailable)
		}
		switch opt.Method {
		case "", tara.LoginSmartIDQR:
			return authn.Offer{Method: tara.LoginSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink}, nil
		case tara.LoginMobileID:
			return authn.Offer{Method: tara.LoginMobileID, Input: authn.InputPhoneAndCode, Surface: authn.SurfaceCompare}, nil
		default:
			if !validFakeMethod(opt.Method) {
				return authn.Offer{}, tara.Errf(tara.CodeBadRequest, fakeLoginErrUnknownMethod)
			}
			return authn.Offer{}, tara.Errf(tara.CodeBadRequest, fakeLoginErrMethodUnavailable)
		}
	}
	if opt.Method != "" && !validFakeMethod(opt.Method) {
		return authn.Offer{}, tara.Errf(tara.CodeBadRequest, fakeLoginErrUnknownMethod)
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
			return authn.Offer{}, tara.Errf(tara.CodeBadRequest, fakeLoginErrBindingUnavailable)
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
			return authn.Offer{}, tara.Errf(tara.CodeBadRequest, fakeLoginErrMethodUnavailable)
		}
		if len(filtered) > 1 {
			return authn.Offer{}, tara.Errf(tara.CodeBadRequest, fakeLoginErrSelectionAmbiguous)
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
		return authn.Offer{}, tara.Errf(tara.CodeBadRequest, fakeLoginErrSelectionAmbiguous)
	case len(candidates) == 1:
		return candidates[0], nil
	case len(candidates) == 0:
		return authn.Offer{}, tara.Errf(tara.CodeBadRequest, fakeLoginErrMethodUnavailable)
	default:
		return authn.Offer{}, tara.Errf(tara.CodeBadRequest, fakeLoginErrSelectionAmbiguous)
	}
}

func validFakeMethod(m tara.LoginMethod) bool {
	switch m {
	case tara.LoginSmartIDQR, tara.LoginSmartIDCode, tara.LoginMobileID, tara.LoginIDCard:
		return true
	}
	return false
}

// clearFakePrompts forgets a frame, image and comparison code.
func clearFakePrompts(v *tara.LoginView) {
	v.DeviceLink = ""
	v.QRPNG = ""
	v.ControlCode = ""
}

// advanceLoginView moves the fake's view to a new phase, clearing the old
// frame and code on a phase change and advancing its revision on any change.
func advanceLoginView(v *tara.LoginView, state, msg string) {
	before := *v
	v.State = state
	v.Error = msg
	if v.State != before.State {
		clearFakePrompts(v)
	}
	if *v != before {
		v.Revision = before.Revision + 1
	}
}

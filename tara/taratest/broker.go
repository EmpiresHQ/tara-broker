package taratest

import (
	"context"
	"fmt"
	"sync"
	"time"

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
}

// Call is one recorded method call.
type Call struct {
	Method  string // "Enable", "Run", ...
	Service string
	By      string            // Enable and Disable only
	ActorID string            // Run only
	Login   tara.LoginOptions // BeginLogin only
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
		b.order = append(b.order, s.Name)
		b.state[s.Name] = &serviceState{
			status: tara.Status{
				Service:   s.Name,
				Title:     s.Title,
				State:     state,
				Principal: copyActor(s.Principal),
			},
			actors: append([]tara.KnownActor(nil), s.Actors...),
			client: s.Client,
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
	svc.login.State = "done"
	svc.login.Error = ""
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
	svc.login.State = "failed"
	svc.login.Error = msg
}

// FailNext makes the next call of the named method return err. method is the
// Go method name: "Enable", "Disable", "BeginLogin", "Run", "Rediscover",
// "Actors", "Status". It panics on any other name, and on a nil error, so that
// a typo cannot leave the injection silently unarmed.
func (b *FakeBroker) FailNext(method string, err error) {
	switch method {
	case "Enable", "Disable", "BeginLogin", "Run", "Rediscover", "Actors", "Status":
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
		return "", tara.Errf(tara.CodeBadRequest, "a login cannot start in state %q", string(svc.status.State))
	}
	switch opt.Method {
	case tara.LoginSmartIDQR:
	case tara.LoginMobileID:
		if opt.Phone == "" || opt.IDCode == "" {
			return "", tara.Errf(tara.CodeBadRequest, "mobile-id needs a phone number and an identity code")
		}
	default:
		return "", tara.Errf(tara.CodeBadRequest, "unknown login method")
	}

	// The reason belongs to not_connected; remember it for when the login ends.
	if svc.status.State == tara.StateNotConnected {
		svc.notConnectedReason = svc.status.Reason
	}
	svc.attempts++
	svc.status.State = tara.StateLoggingIn
	svc.status.Reason = ""
	svc.login = tara.LoginView{
		AttemptID: fmt.Sprintf("attempt-%d", svc.attempts),
		Method:    opt.Method,
		State:     "pending",
	}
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
	return svc.login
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
	svc.status.State = tara.StateNotConnected
	svc.status.Reason = svc.notConnectedReason
	svc.login = tara.LoginView{}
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

	subject, ok = resolveActor(actorID, principal, actors)
	if !ok {
		err = tara.Errf(tara.CodeActorRefused, "the portal does not let this session act as that identity")
		subject = tara.Actor{}
	} else {
		opCtx, cancel := context.WithTimeout(context.Background(), opTimeout)
		defer cancel()
		op := &tara.Op{Client: client, Subject: subject, Principal: principal, Now: fakeNow}
		result, err = callHandler(fn, opCtx, op)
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

// copyStatus copies a status, principal included.
func copyStatus(st tara.Status) tara.Status {
	st.Principal = copyActor(st.Principal)
	return st
}

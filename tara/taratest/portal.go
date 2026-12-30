package taratest

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
	"github.com/EmpiresHQ/tara-broker/testutil/storetest"
)

// PortalCase is one portal's lifecycle case for CheckPortal. Login drives one
// advertised offer; Call performs a verified call (it is called once after
// login and once past the expiry, so it reports no test failure on a clean
// expiry refusal and lets the kit judge the outcome); Advance moves the
// injected clock by the duration and lets the fixture settle the time-based
// work (the kit also calls Advance with 0 to settle asynchronous work);
// Check receives the labels login, call, recovery, expiry and disable once the
// kit's own precondition for that label held. Options.Store is always replaced
// by a temporary store; a nil Clock and a nil Transport are replaced by a new
// fake clock and a fail-closed exact-origin transport.
type PortalCase struct {
	Plugin  service.Plugin
	Options tara.Options
	Login   func(*testing.T, tara.Broker, authn.Offer)
	Call    func(*testing.T, tara.Broker)
	Advance func(*testing.T, time.Duration)
	Check   func(*testing.T, string, tara.Broker)
}

// Check labels passed to PortalCase.Check.
const (
	portalLabelLogin    = "login"
	portalLabelCall     = "call"
	portalLabelRecovery = "recovery"
	portalLabelExpiry   = "expiry"
	portalLabelDisable  = "disable"
)

// The fixed-named lifecycle phase subtests of CheckPortal. Every healthy
// portal runs all of them; a top-level pass without them is not evidence that
// the lifecycle ran.
const (
	portalPhaseSetup        = "setup"
	portalPhaseWrongSubject = "wrong-subject"
	portalPhaseMaintenance  = "maintenance"
	portalPhaseRevocation   = "revocation"
)

// isPortalPhase reports whether name is one of the fixed lifecycle phase
// subtest names.
func isPortalPhase(name string) bool {
	switch name {
	case portalPhaseSetup, portalLabelLogin, portalLabelCall, portalPhaseWrongSubject,
		portalPhaseMaintenance, portalLabelRecovery, portalLabelExpiry,
		portalPhaseRevocation, portalLabelDisable:
		return true
	}
	return false
}

// portalProbeTimeout bounds the kit's own small operations. It is a deadline,
// not a wait.
const portalProbeTimeout = 2 * time.Second

// portalExpiryMargin is how far past the login-reported expiry the kit drives
// the clock so that the portal session is certainly over while a broken
// renewal may still claim a false future expiry.
const portalExpiryMargin = time.Minute

// portalMaxAdvanceStep keeps each clock advance small enough that a worker
// which misses a step still sees a gap well below tara.TimeJump.
const portalMaxAdvanceStep = 30 * time.Second

// CheckPortal runs the portal lifecycle checks of makeCase as fixed-named
// phase subtests of t. The kit owns a temporary store, a fake clock when
// Options.Clock is nil, and a fail-closed exact-origin transport when
// Options.Transport is nil. It enables the service, drives every advertised
// login offer, a verified call, a wrong subject, maintenance or expiry, close
// and reopen over saved state, and disable. The case's Check callback is called
// with the labels login, call, recovery, expiry and disable once the kit's own
// precondition for that label held.
func CheckPortal(t *testing.T, makeCase func(*testing.T) PortalCase) {
	t.Helper()
	failures, names := portalChecks(t, makeCase)
	byName := make(map[string][]Failure, len(failures))
	for _, f := range failures {
		byName[f.Subtest] = append(byName[f.Subtest], f)
	}
	for _, name := range names {
		name := name
		t.Run(name, func(t *testing.T) {
			for _, f := range byName[name] {
				t.Error(f.Msg)
			}
		})
	}
}

// checkPortal runs the lifecycle and returns what it found. It is the kit's
// own test seam: *testing.T cannot be faked.
func checkPortal(t *testing.T, makeCase func(*testing.T) PortalCase) []Failure {
	failures, _ := portalChecks(t, makeCase)
	return failures
}

// portalChecks runs every offer's lifecycle and reports both what it found
// and the fixed-named phase subtests that ran.
func portalChecks(t *testing.T, makeCase func(*testing.T) PortalCase) ([]Failure, []string) {
	t.Helper()
	if makeCase == nil {
		return []Failure{{Subtest: portalPhaseSetup, Msg: "CheckPortal needs a case factory"}}, []string{portalPhaseSetup}
	}
	probe := makeCase(t)
	if probe.Plugin == nil {
		return []Failure{{Subtest: portalPhaseSetup, Msg: "the portal case has no plugin"}}, []string{portalPhaseSetup}
	}
	offers := portalOffers(probe.Plugin)
	if len(offers) == 0 {
		return []Failure{{Subtest: portalPhaseSetup, Msg: "the portal advertises no login offer"}}, []string{portalPhaseSetup}
	}
	var failures []Failure
	var names []string
	seen := make(map[string]bool)
	for i, offer := range offers {
		c := probe
		if i > 0 {
			c = makeCase(t)
		}
		fails, ran := runPortalOffer(t, c, offer)
		failures = append(failures, fails...)
		for _, name := range ran {
			if !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	return failures, names
}

// portalOffers returns the effective visible login offers of a plugin: the
// provider offers allowed by each declared binding, without browser-only or
// local-card forms.
func portalOffers(p service.Plugin) []authn.Offer {
	m := p.Manifest()
	seen := make(map[[2]string]bool)
	var out []authn.Offer
	for _, b := range m.Policy.Login.Bindings {
		if b.Provider == nil {
			continue
		}
		providerID := b.Provider.ID()
		for _, o := range b.Provider.Offers() {
			if o.Binding != b.Key || o.Provider != providerID {
				continue
			}
			if !portalMethodAllowed(b.Allowed, o.Method) {
				continue
			}
			if o.LocalCard || o.Surface == authn.SurfaceWidget || o.Surface == authn.SurfaceRedirect {
				continue
			}
			key := [2]string{o.Binding, string(o.Method)}
			if seen[key] {
				continue
			}
			seen[key] = true
			copied := o
			if o.Choices != nil {
				copied.Choices = append([]authn.Method(nil), o.Choices...)
			}
			out = append(out, copied)
		}
	}
	return out
}

func portalMethodAllowed(allowed []authn.Method, m authn.Method) bool {
	for _, a := range allowed {
		if a == m {
			return true
		}
	}
	return false
}

func portalOfferLabel(o authn.Offer) string {
	return o.Binding + "/" + string(o.Method)
}

// portalObservation is one Run the broker wrapper saw.
type portalObservation struct {
	actorID    string
	handlerRan bool
	errCode    tara.Code
}

// portalRun is the state of one offer's lifecycle run.
type portalRun struct {
	t           *testing.T
	c           PortalCase
	plugin      service.Plugin
	serviceName string
	offer       authn.Offer
	options     tara.Options
	clock       tara.Clock

	storeDir string
	st       *store.Store
	core     *tara.Core

	principalID string // synthetic or real identity, never printed
	loginExpiry time.Time

	mu             sync.Mutex
	phase          string
	names          []string
	obs            []portalObservation
	failures       []Failure
	rec            *kitTransport
	rotatedCookies map[string]string
	probeDue       time.Time
	probeValid     bool
}

func runPortalOffer(t *testing.T, c PortalCase, offer authn.Offer) ([]Failure, []string) {
	t.Helper()
	r := &portalRun{
		t:           t,
		c:           c,
		plugin:      c.Plugin,
		serviceName: c.Plugin.Name(),
		offer:       offer,
	}
	failures := r.run()
	return failures, r.snapshotNames()
}

// markPhase records that a fixed-named lifecycle phase subtest ran.
func (r *portalRun) markPhase(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, have := range r.names {
		if have == name {
			return
		}
	}
	r.names = append(r.names, name)
}

func (r *portalRun) snapshotNames() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.names...)
}

// record attaches a failure to its fixed-named subtest. Internal phase labels
// such as clock fall back to the lifecycle phase that was running.
func (r *portalRun) record(phase, msg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sub := phase
	if !isPortalPhase(sub) {
		if isPortalPhase(r.phase) {
			sub = r.phase
		} else {
			sub = portalPhaseSetup
		}
	}
	r.failures = append(r.failures, Failure{Subtest: sub, Msg: msg})
}

func (r *portalRun) fail(format string, args ...any) {
	r.record(portalPhaseSetup, fmt.Sprintf("offer %s: %s", portalOfferLabel(r.offer), fmt.Sprintf(format, args...)))
}

func (r *portalRun) failPhase(phase, format string, args ...any) {
	r.record(phase, fmt.Sprintf("offer %s %s: %s", portalOfferLabel(r.offer), phase, fmt.Sprintf(format, args...)))
}

func (r *portalRun) failureCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.failures)
}

func (r *portalRun) failedSince(before int) bool { return r.failureCount() > before }

func (r *portalRun) snapshotFailures() []Failure {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Failure(nil), r.failures...)
}

func (r *portalRun) currentPhase() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.phase
}

func (r *portalRun) observations() []portalObservation {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]portalObservation(nil), r.obs...)
}

func (r *portalRun) buildOptions() error {
	if r.c.Login == nil {
		return fmt.Errorf("the portal case has no Login callback")
	}
	if r.c.Call == nil {
		return fmt.Errorf("the portal case has no Call callback")
	}
	if r.c.Advance == nil {
		return fmt.Errorf("the portal case has no Advance callback")
	}
	if r.c.Check == nil {
		return fmt.Errorf("the portal case has no Check callback")
	}
	opts := r.c.Options
	if opts.Clock == nil {
		opts.Clock = fakeportal.NewFakeClock(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	}
	if opts.Transport == nil {
		opts.Transport = fakeportal.Transport(nil)
	}
	r.rec = &kitTransport{
		base:       opts.Transport,
		origin:     kitOriginOf(r.plugin.Origin()),
		setCookies: make(map[string]string),
	}
	opts.Transport = r.rec
	policy := r.plugin.Manifest().Policy
	if r.c.Options.Policies != nil {
		if p, ok := r.c.Options.Policies[r.serviceName]; ok {
			policy = p
		}
	}
	opts.Store = nil
	opts.Services = []tara.Service{r.plugin}
	opts.Policies = map[string]tara.Policy{r.serviceName: policy}
	r.options = opts
	r.clock = opts.Clock
	return nil
}

// openCore opens a temporary store in dir (when empty, a fresh directory),
// builds the real core and starts it.
func (r *portalRun) openCore() error {
	if r.storeDir == "" {
		dir := filepath.Join(r.t.TempDir(), "state")
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
		r.storeDir = dir
	}
	st := storetest.Open(r.t, r.storeDir)
	opts := r.options
	opts.Store = st
	core, err := tara.New(opts)
	if err != nil {
		_ = st.Close()
		return err
	}
	if err := core.Start(); err != nil {
		core.Close()
		_ = st.Close()
		return err
	}
	r.st, r.core = st, core
	return nil
}

func (r *portalRun) closeCore() {
	if r.core != nil {
		r.core.Close()
		r.core = nil
	}
	if c, ok := r.clock.(interface{ ClearWaiters() }); ok {
		c.ClearWaiters()
	}
	if r.st != nil {
		_ = r.st.Close()
		r.st = nil
	}
}

func (r *portalRun) status() (tara.Status, error) {
	if r.core == nil {
		return tara.Status{}, tara.Errf(tara.CodeNotConnected, "core is closed")
	}
	return r.core.Status(r.serviceName)
}

func (r *portalRun) beginPhase(phase string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.phase = phase
	r.obs = nil
}

// advance moves the injected clock through the fixture callback and verifies
// that the clock really progressed by the requested duration. It stops at the
// next scheduled worker action, waits until the worker has registered its
// timer for that action, advances to it, and waits for the observable outcome
// of the action before moving on. Expiry needs no wait here: the operation
// that follows synchronizes with the worker's expiry priority.
func (r *portalRun) advance(total time.Duration) {
	if total <= 0 {
		before := r.clock.Now()
		r.c.Advance(r.t, 0)
		if after := r.clock.Now(); !after.Equal(before) {
			r.failPhase("clock", "the fixture's Advance(0) moved the injected clock")
		}
		return
	}
	target := r.clock.Now().Add(total)
	for {
		now := r.clock.Now()
		if !now.Before(target) {
			return
		}
		step := target.Sub(now)
		if step > portalMaxAdvanceStep {
			step = portalMaxAdvanceStep
		}
		kind, due, hasDue := r.nextWorkerDue()
		if hasDue {
			if due.After(now) && !due.After(now.Add(step)) {
				step = due.Sub(now)
			} else if !due.After(now) && step > time.Second {
				step = time.Second
			}
		}
		if hasDue && due.After(now) {
			r.waitForTimerAt(due)
		}
		mark := r.rec.mark()
		// Register the completion signal before advancing across the due time
		// so a worker that finishes while Advance runs cannot be missed.
		reachesDue := hasDue && !due.After(r.clock.Now().Add(step))
		var probeSig <-chan struct{}
		var refreshBefore tara.Status
		if reachesDue {
			switch kind {
			case "refresh":
				refreshBefore, _ = r.status()
			case "probe":
				probeSig = r.rec.nextEventSignal()
			}
		}
		beforeClock := r.clock.Now()
		r.c.Advance(r.t, step)
		after := r.clock.Now()
		if want := beforeClock.Add(step); !after.Equal(want) {
			r.failPhase("clock", "the fixture's Advance did not move the injected clock by the requested duration")
			return
		}
		if reachesDue {
			switch kind {
			case "refresh":
				r.awaitRefresh(due)
				afterRefresh, err := r.status()
				if err != nil || !afterRefresh.RefreshedAt.After(refreshBefore.RefreshedAt) ||
					!afterRefresh.ExpiresAt.After(refreshBefore.ExpiresAt) {
					r.failPhase("maintenance", "the scheduled Renew refresh did not advance the refresh time or the session expiry")
					return
				}
			case "probe":
				r.awaitProbe(mark, probeSig)
			}
		}
	}
}

// nextWorkerDue returns the earliest scheduled worker action of the connected
// session: expiry, Renew refresh or Probe liveness.
func (r *portalRun) nextWorkerDue() (kind string, due time.Time, ok bool) {
	st, err := r.status()
	if err != nil || st.State != tara.StateConnected {
		return "", time.Time{}, false
	}
	policy := r.options.Policies[r.serviceName]
	consider := func(k string, at time.Time) {
		if at.IsZero() {
			return
		}
		if !ok || at.Before(due) {
			kind, due, ok = k, at, true
		}
	}
	consider("expire", st.ExpiresAt)
	switch policy.Session.Mode {
	case tara.Renew:
		if st.ExpiryBasis != "capped" {
			refresh := st.ExpiresAt.Add(-policy.Session.Margin)
			if floor := st.RefreshedAt.Add(tara.RetryMin); refresh.Before(floor) {
				refresh = floor
			}
			// A zero-margin Renew-by-estimate portal renews at its expiry; the
			// renewal goes first when both fall on the same instant.
			if ok && refresh.Equal(due) {
				kind, due, ok = "refresh", refresh, true
			} else {
				consider("refresh", refresh)
			}
		}
	case tara.Probe:
		if r.probeValid {
			consider("probe", r.probeDue)
		}
	}
	return kind, due, ok
}

// pendingDeadlines returns the due times of the clock's pending timers.
func (r *portalRun) pendingDeadlines() []time.Time {
	if c, ok := r.clock.(interface{ PendingDeadlines() []time.Time }); ok {
		return c.PendingDeadlines()
	}
	return nil
}

// nextWaiterSignal returns a channel closed when the clock next gains a timer.
func (r *portalRun) nextWaiterSignal() <-chan struct{} {
	if c, ok := r.clock.(interface{ NextWaiterSignal() <-chan struct{} }); ok {
		return c.NextWaiterSignal()
	}
	return nil
}

// waitForTimerAt blocks until the worker has registered its timer for the next
// scheduled action at due, or the session left the connected state.
func (r *portalRun) waitForTimerAt(due time.Time) {
	for {
		for _, at := range r.pendingDeadlines() {
			if at.Equal(due) {
				return
			}
		}
		if st, err := r.status(); err == nil && st.State != tara.StateConnected {
			return
		}
		sig := r.nextWaiterSignal()
		for _, at := range r.pendingDeadlines() {
			if at.Equal(due) {
				return
			}
		}
		if st, err := r.status(); err == nil && st.State != tara.StateConnected {
			return
		}
		if sig == nil {
			return
		}
		<-sig
	}
}

// awaitRefresh waits until the worker finished the refresh action due at due
// and registered its next timer: one set when the clock already read due. A
// timer set earlier says nothing about the refresh. The caller inspects the
// status afterwards, so a renewal that scheduled a retry without advancing the
// expiry is a failed maintenance check rather than a wait for another timer.
func (r *portalRun) awaitRefresh(due time.Time) {
	c, ok := r.clock.(interface{ ArmedSince(time.Time) bool })
	if !ok {
		return
	}
	r.settle(func() bool {
		if st, err := r.status(); err == nil && st.State != tara.StateConnected {
			return true
		}
		return c.ArmedSince(due)
	})
}

// awaitProbe waits until the worker sent its liveness request.
func (r *portalRun) awaitProbe(mark int, sig <-chan struct{}) {
	origin := kitOriginOf(r.plugin.Origin())
	for {
		if r.rec.countOriginSince(mark, origin) > 0 {
			break
		}
		if st, err := r.status(); err == nil && st.State != tara.StateConnected {
			break
		}
		if sig == nil {
			break
		}
		<-sig
		sig = nil
	}
	policy := r.options.Policies[r.serviceName]
	r.probeDue = r.clock.Now().Add(policy.Session.Every)
}

// settle waits until cond holds. The observable wake-up is the worker
// registering its next timer on the fake clock.
func (r *portalRun) settle(cond func() bool) bool {
	for {
		if cond() {
			return true
		}
		sig := r.nextWaiterSignal()
		if cond() {
			return true
		}
		if sig == nil {
			return false
		}
		<-sig
	}
}

func (r *portalRun) run() []Failure {
	r.markPhase(portalPhaseSetup)
	if err := r.buildOptions(); err != nil {
		r.fail("%s", err.Error())
		return r.snapshotFailures()
	}
	if err := r.openCore(); err != nil {
		r.fail("the core did not start: code %q", tara.CodeOf(err))
		return r.snapshotFailures()
	}
	r.t.Cleanup(r.closeCore)
	if err := r.core.Enable(r.serviceName, "admin"); err != nil {
		r.fail("enable failed with code %q", tara.CodeOf(err))
		return r.snapshotFailures()
	}

	// Enabled service starts as not_connected; verify the offer is advertised.
	st, err := r.status()
	if err != nil {
		r.fail("status failed with code %q", tara.CodeOf(err))
		return r.snapshotFailures()
	}
	if !portalHasOffer(st.Offers, r.offer) {
		r.fail("the advertised offer %s is missing from the service status", portalOfferLabel(r.offer))
		return r.snapshotFailures()
	}

	broker := &portalBroker{Broker: r.core, r: r}

	// login
	r.markPhase(portalLabelLogin)
	before := r.failureCount()
	r.beginPhase(portalLabelLogin)
	r.c.Login(r.t, broker, r.offer)
	connected := r.settle(func() bool {
		s, err := r.status()
		return err == nil && (s.State == tara.StateConnected || s.State == tara.StateNotConnected || s.State == tara.StateDisabled)
	})
	st, err = r.status()
	if err != nil {
		r.failPhase(portalLabelLogin, "status failed with code %q", tara.CodeOf(err))
		return r.snapshotFailures()
	}
	if st.State != tara.StateConnected {
		r.failPhase(portalLabelLogin, "the offer did not connect (state %q)", st.State)
		return r.snapshotFailures()
	}
	if !connected {
		r.failPhase(portalLabelLogin, "the core did not settle after login (state %q)", st.State)
		return r.snapshotFailures()
	}
	if st.Principal == nil || st.Principal.ID == "" {
		r.failPhase(portalLabelLogin, "the connected service reports no principal")
		return r.snapshotFailures()
	}
	if st.ExpiresAt.IsZero() || !st.ExpiresAt.After(r.clock.Now()) {
		r.failPhase(portalLabelLogin, "the connected session has no future expiry")
		return r.snapshotFailures()
	}
	r.principalID = st.Principal.ID
	r.loginExpiry = st.ExpiresAt
	if policy := r.options.Policies[r.serviceName]; policy.Session.Mode == tara.Probe {
		r.probeDue = r.clock.Now().Add(policy.Session.Every)
		r.probeValid = true
	}
	if r.failedSince(before) {
		return r.snapshotFailures()
	}
	view := r.core.Login(r.serviceName)
	if view.Binding != r.offer.Binding || view.Method != r.offer.Method {
		r.failPhase(portalLabelLogin, "the login ran binding %q with method %q, want the advertised offer %s",
			view.Binding, string(view.Method), portalOfferLabel(r.offer))
		return r.snapshotFailures()
	}
	if !r.check(portalLabelLogin, broker) {
		return r.snapshotFailures()
	}

	// verified call
	r.markPhase(portalLabelCall)
	before = r.failureCount()
	r.beginPhase(portalLabelCall)
	r.c.Call(r.t, broker)
	if len(r.observations()) == 0 {
		r.failPhase(portalLabelCall, "the verified call phase ran no operation")
		return r.snapshotFailures()
	}
	r.judgeStrict(portalLabelCall)
	st, err = r.status()
	if err != nil {
		r.failPhase(portalLabelCall, "status failed with code %q", tara.CodeOf(err))
		return r.snapshotFailures()
	}
	if st.State != tara.StateConnected {
		r.failPhase(portalLabelCall, "the service is in state %q after the verified call", st.State)
		return r.snapshotFailures()
	}
	if r.failedSince(before) {
		return r.snapshotFailures()
	}
	if !r.check(portalLabelCall, broker) {
		return r.snapshotFailures()
	}

	// wrong subject
	r.markPhase(portalPhaseWrongSubject)
	before = r.failureCount()
	r.wrongSubject()
	if r.failedSince(before) {
		return r.snapshotFailures()
	}

	// maintenance advance before restart, so that a rotated cookie has to
	// survive close and reopen.
	r.markPhase(portalPhaseMaintenance)
	before = r.failureCount()
	r.driveMaintenance()
	if r.failedSince(before) {
		return r.snapshotFailures()
	}

	// recovery over saved state
	r.markPhase(portalLabelRecovery)
	before = r.failureCount()
	if !r.recoverPhase() {
		return r.snapshotFailures()
	}
	broker = &portalBroker{Broker: r.core, r: r}
	if r.failedSince(before) {
		return r.snapshotFailures()
	}
	if !r.check(portalLabelRecovery, broker) {
		return r.snapshotFailures()
	}

	// expiry
	r.markPhase(portalLabelExpiry)
	before = r.failureCount()
	r.expiryPhase(broker)
	if r.failedSince(before) {
		return r.snapshotFailures()
	}
	if !r.check(portalLabelExpiry, broker) {
		return r.snapshotFailures()
	}

	// upstream revocation of a live session
	r.markPhase(portalPhaseRevocation)
	before = r.failureCount()
	r.revokePhase(broker)
	if r.failedSince(before) {
		return r.snapshotFailures()
	}

	// disable
	r.markPhase(portalLabelDisable)
	before = r.failureCount()
	r.disablePhase()
	if r.failedSince(before) {
		return r.snapshotFailures()
	}
	if !r.check(portalLabelDisable, broker) {
		return r.snapshotFailures()
	}
	return r.snapshotFailures()
}

func portalHasOffer(offers []authn.Offer, want authn.Offer) bool {
	for _, o := range offers {
		if o.Binding == want.Binding && o.Method == want.Method && o.Provider == want.Provider {
			return true
		}
	}
	return false
}

// check invokes the case's Check callback for one label. It reports whether
// the callback returned normally.
func (r *portalRun) check(label string, broker tara.Broker) bool {
	before := r.failureCount()
	r.beginPhase(label)
	r.c.Check(r.t, label, broker)
	return !r.failedSince(before)
}

// portalBroker wraps the real core so the kit can observe every operation.
type portalBroker struct {
	tara.Broker
	r *portalRun
}

func (b *portalBroker) Run(ctx context.Context, service, actorID string, hooks tara.RunHooks,
	fn func(context.Context, *tara.Op) (any, error),
) (any, tara.Actor, error) {
	if fn == nil {
		return b.Broker.Run(ctx, service, actorID, hooks, fn)
	}
	var mu sync.Mutex
	ran := false
	subjectID := ""
	wrapped := func(opCtx context.Context, op *tara.Op) (any, error) {
		mu.Lock()
		ran = true
		if op != nil {
			subjectID = op.Subject.ID
		}
		mu.Unlock()
		b.r.observeHandler(actorID, op)
		return fn(opCtx, op)
	}
	result, subject, err := b.Broker.Run(ctx, service, actorID, hooks, wrapped)
	mu.Lock()
	ranNow, gotSubject := ran, subjectID
	mu.Unlock()
	b.r.observeRun(actorID, ranNow, subject, gotSubject, err)
	return result, subject, err
}

func (r *portalRun) observeHandler(actorID string, op *tara.Op) {
	label := r.currentPhase()
	if label == "" {
		label = "operation"
	}
	if op == nil {
		r.failPhase(label, "the handler received no operation")
		return
	}
	if op.Principal.ID == "" {
		r.failPhase(label, "the handler received no principal")
		return
	}
	if r.principalID != "" && op.Principal.ID != r.principalID {
		r.failPhase(label, "the handler received a principal other than the logged-in one")
		return
	}
	if op.Subject.ID == "" {
		r.failPhase(label, "the handler received an unverified subject")
		return
	}
	want := actorID
	if want == "" {
		want = r.principalID
	}
	if want != "" && op.Subject.ID != want {
		r.failPhase(label, "the handler received a subject other than the verified one")
	}
}

func (r *portalRun) observeRun(actorID string, ran bool, subject tara.Actor, handlerSubject string, err error) {
	phase := r.currentPhase()
	obs := portalObservation{actorID: actorID, handlerRan: ran, errCode: tara.CodeOf(err)}
	if err == nil && ran && subject.ID != "" && subject.ID != handlerSubject {
		r.failPhase(phase, "the operation reported a subject other than the verified one")
	}
	if err != nil && r.principalID != "" && strings.Contains(err.Error(), r.principalID) {
		r.failPhase(phase, "an operation error repeats the logged-in person's id")
	}
	r.mu.Lock()
	r.obs = append(r.obs, obs)
	r.mu.Unlock()
}

// judgeStrict requires every operation of the phase to have succeeded.
func (r *portalRun) judgeStrict(label string) {
	for _, o := range r.observations() {
		if o.errCode == "" {
			if !o.handlerRan {
				r.failPhase(label, "an operation succeeded without running its handler")
			}
			continue
		}
		r.failPhase(label, "the verified call failed with code %q", o.errCode)
	}
}

// wrongSubject asks the broker for an unknown actor: the operation must be
// refused before any handler runs and must report no subject.
func (r *portalRun) wrongSubject() {
	wrong := "WRONG-ACTOR-KIT"
	if r.principalID == wrong {
		wrong = "WRONG-ACTOR-KIT-2"
	}
	ctx, cancel := context.WithTimeout(context.Background(), portalProbeTimeout)
	defer cancel()
	ran := false
	result, subject, err := r.core.Run(ctx, r.serviceName, wrong, tara.RunHooks{},
		func(context.Context, *tara.Op) (any, error) {
			ran = true
			return "probe", nil
		})
	if err == nil {
		r.failPhase("wrong-subject", "an operation as an unknown actor was accepted")
		return
	}
	if code := tara.CodeOf(err); code != tara.CodeActorRefused {
		r.failPhase("wrong-subject", "an unknown actor gave code %q, want %q", code, tara.CodeActorRefused)
	}
	if ran {
		r.failPhase("wrong-subject", "the handler ran for an unknown actor")
	}
	if result != nil {
		r.failPhase("wrong-subject", "an unknown actor returned a result")
	}
	if subject != (tara.Actor{}) {
		r.failPhase("wrong-subject", "an unknown actor reported a subject")
	}
	if r.principalID != "" && strings.Contains(err.Error(), r.principalID) {
		r.failPhase("wrong-subject", "the refusal repeats the logged-in person's id")
	}
}

// driveMaintenance advances the clock to the first maintenance moment,
// verifies that the scheduled work really reached the portal (and that a
// passive portal made no request), and records any rotated session cookie so
// recovery can check the rotated value was restored.
func (r *portalRun) driveMaintenance() {
	r.beginPhase(portalPhaseMaintenance)
	st, err := r.status()
	if err != nil || st.State != tara.StateConnected {
		return
	}
	before := r.failureCount()
	policy := r.options.Policies[r.serviceName]
	mode := policy.Session.Mode
	mark := r.rec.mark()
	beforeCookies := r.rec.cookieSnapshot()
	now := r.clock.Now()
	origin := kitOriginOf(r.plugin.Origin())
	switch mode {
	case tara.Renew:
		due := st.ExpiresAt.Add(-policy.Session.Margin)
		if floor := now.Add(tara.RetryMin); due.Before(floor) {
			due = floor
		}
		if due.After(now) {
			r.advance(due.Sub(now))
		} else {
			r.advance(0)
		}
		if r.failedSince(before) {
			return
		}
		after, err := r.status()
		if err != nil {
			return
		}
		if r.rec.countOriginSince(mark, origin) == 0 {
			r.failPhase("maintenance", "no scheduled Renew refresh reached the portal before the session expiry")
			return
		}
		if !after.RefreshedAt.After(st.RefreshedAt) || !after.ExpiresAt.After(st.ExpiresAt) {
			r.failPhase("maintenance", "the scheduled Renew refresh did not advance the refresh time or the session expiry")
		}
	case tara.Probe:
		r.advance(policy.Session.Every)
		if r.failedSince(before) {
			return
		}
		if r.rec.countOriginSince(mark, origin) == 0 {
			r.failPhase("maintenance", "no scheduled Probe liveness check reached the portal")
		}
	default:
		r.advance(0)
		if r.failedSince(before) {
			return
		}
		if r.rec.countOriginSince(mark, origin) > 0 {
			r.failPhase("maintenance", "a passive portal made a maintenance request on a clock advance")
		}
	}
	afterCookies := r.rec.cookieSnapshot()
	r.rotatedCookies = make(map[string]string)
	for name, after := range afterCookies {
		if before, ok := beforeCookies[name]; ok && before != after {
			r.rotatedCookies[name] = after
		}
	}
}

// recoverPhase closes the core and store, reopens the same saved state and
// requires the session to recover with the same principal.
func (r *portalRun) recoverPhase() bool {
	r.beginPhase(portalLabelRecovery)
	mark := r.rec.mark()
	r.closeCore()
	if err := r.openCore(); err != nil {
		r.failPhase(portalLabelRecovery, "the core did not reopen: code %q", tara.CodeOf(err))
		return false
	}
	r.settle(func() bool {
		st, err := r.status()
		return err == nil && st.State != tara.StateRecovering
	})
	st, err := r.status()
	if err != nil {
		r.failPhase(portalLabelRecovery, "status failed with code %q", tara.CodeOf(err))
		return false
	}
	if st.State != tara.StateConnected {
		r.failPhase(portalLabelRecovery, "the session did not recover (state %q)", st.State)
		return false
	}
	if st.Principal == nil || st.Principal.ID != r.principalID {
		r.failPhase(portalLabelRecovery, "recovery changed the principal")
		return false
	}
	if st.ExpiresAt.IsZero() || !st.ExpiresAt.After(r.clock.Now()) {
		r.failPhase(portalLabelRecovery, "the recovered session has no future expiry")
		return false
	}
	if policy := r.options.Policies[r.serviceName]; policy.Session.Mode == tara.Probe {
		r.probeDue = r.clock.Now().Add(policy.Session.Every)
		r.probeValid = true
	}
	if len(r.rotatedCookies) > 0 {
		reqs := r.rec.observationsSince(mark, kitOriginOf(r.plugin.Origin()))
		for _, problem := range staleRotatedCookieProblems(r.rotatedCookies, reqs) {
			r.failPhase(portalLabelRecovery, "%s", problem)
		}
	}
	return true
}

// expiryPhase advances the clock past the login-reported expiry and probes a
// verified call: it must either succeed with a renewed future expiry or be
// refused cleanly as not_connected.
func (r *portalRun) expiryPhase(broker tara.Broker) {
	r.beginPhase(portalLabelExpiry)
	st, err := r.status()
	if err != nil {
		r.failPhase(portalLabelExpiry, "status failed with code %q", tara.CodeOf(err))
		return
	}
	if st.State != tara.StateConnected {
		r.failPhase(portalLabelExpiry, "the service is in state %q before the expiry advance", st.State)
		return
	}
	horizon := r.loginExpiry.Add(portalExpiryMargin)
	beforeAdvance := r.failureCount()
	if now := r.clock.Now(); horizon.After(now) {
		r.advance(horizon.Sub(now))
	}
	if r.failedSince(beforeAdvance) {
		return
	}
	r.advance(0)
	r.beginPhase(portalLabelExpiry)
	r.c.Call(r.t, broker)
	after, err := r.status()
	if err != nil {
		r.failPhase(portalLabelExpiry, "status failed with code %q", tara.CodeOf(err))
		return
	}
	obs := r.observations()
	if len(obs) == 0 {
		r.failPhase(portalLabelExpiry, "the probe after the expiry advance ran no operation")
		return
	}
	succeeded, failed := 0, 0
	var failCode tara.Code
	for _, o := range obs {
		if o.errCode == "" {
			if !o.handlerRan {
				r.failPhase(portalLabelExpiry, "an operation succeeded without running its handler")
			}
			succeeded++
			continue
		}
		failed++
		if failCode == "" {
			failCode = o.errCode
		}
	}
	switch {
	case succeeded > 0 && failed == 0:
		if after.State != tara.StateConnected {
			r.failPhase(portalLabelExpiry, "the service is in state %q after a successful call past the expiry", after.State)
			return
		}
		if !after.ExpiresAt.After(r.clock.Now()) {
			r.failPhase(portalLabelExpiry, "the session reported an expiry that is not in the future after the advance")
		}
	case succeeded == 0:
		if failCode != tara.CodeNotConnected {
			r.failPhase(portalLabelExpiry, "an operation past the expiry failed with code %q, want success or %q",
				failCode, tara.CodeNotConnected)
			return
		}
		if after.State != tara.StateNotConnected {
			r.failPhase(portalLabelExpiry, "the service is in state %q after the expiry refusal, want %q",
				after.State, tara.StateNotConnected)
		}
	default:
		r.failPhase(portalLabelExpiry, "operations past the expiry disagreed (%d succeeded, %d failed with code %q)",
			succeeded, failed, failCode)
	}
}

// revokePhase revokes the live portal session upstream (the transport answers
// every portal request with 401) and requires the next verified operation to
// be refused as not_connected before the service is disabled. When the session
// already ended at expiry (passive portal), the advertised offer reconnects
// first so a live session exists to revoke.
func (r *portalRun) revokePhase(broker tara.Broker) {
	st, err := r.status()
	if err != nil {
		r.failPhase("revocation", "status failed with code %q", tara.CodeOf(err))
		return
	}
	if st.State != tara.StateConnected {
		before := r.failureCount()
		r.beginPhase(portalLabelLogin)
		r.c.Login(r.t, broker, r.offer)
		r.settle(func() bool {
			s, err := r.status()
			return err == nil && (s.State == tara.StateConnected || s.State == tara.StateNotConnected)
		})
		st, err = r.status()
		if err != nil {
			r.failPhase("revocation", "status failed with code %q", tara.CodeOf(err))
			return
		}
		if st.State != tara.StateConnected || r.failedSince(before) {
			r.failPhase("revocation", "no live session could be re-established to revoke (state %q)", st.State)
			return
		}
		if st.Principal == nil || st.Principal.ID != r.principalID {
			r.failPhase("revocation", "the re-established session reports another principal")
			return
		}
	}
	r.rec.revoke()
	r.beginPhase("revocation")
	r.c.Call(r.t, broker)
	obs := r.observations()
	after, err := r.status()
	if err != nil {
		r.failPhase("revocation", "status failed with code %q", tara.CodeOf(err))
		return
	}
	if len(obs) == 0 {
		r.failPhase("revocation", "the probe after the portal revoked the session ran no operation")
		return
	}
	for _, o := range obs {
		if o.errCode == "" {
			r.failPhase("revocation", "an operation was served after the portal revoked the session")
			return
		}
		if o.errCode != tara.CodeNotConnected {
			r.failPhase("revocation", "after the portal revoked the session an operation gave code %q, want %q",
				o.errCode, tara.CodeNotConnected)
			return
		}
	}
	if after.State != tara.StateNotConnected {
		r.failPhase("revocation", "the service is in state %q after the revoked session was refused, want %q",
			after.State, tara.StateNotConnected)
	}
}

// disablePhase disables the service and requires every operation to be
// refused as not_connected before any handler runs.
func (r *portalRun) disablePhase() {
	r.beginPhase(portalLabelDisable)
	if err := r.core.Disable(r.serviceName, "admin"); err != nil {
		r.failPhase(portalLabelDisable, "disable failed with code %q", tara.CodeOf(err))
		return
	}
	st, err := r.status()
	if err != nil {
		r.failPhase(portalLabelDisable, "status failed with code %q", tara.CodeOf(err))
		return
	}
	if st.State != tara.StateDisabled {
		r.failPhase(portalLabelDisable, "state after disable is %q, want %q", st.State, tara.StateDisabled)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), portalProbeTimeout)
	defer cancel()
	ran := false
	result, subject, err := r.core.Run(ctx, r.serviceName, "", tara.RunHooks{},
		func(context.Context, *tara.Op) (any, error) {
			ran = true
			return "probe", nil
		})
	if err == nil {
		r.failPhase(portalLabelDisable, "an operation on a disabled service was accepted")
		return
	}
	if code := tara.CodeOf(err); code != tara.CodeNotConnected {
		r.failPhase(portalLabelDisable, "an operation on a disabled service gave code %q, want %q",
			code, tara.CodeNotConnected)
	}
	if ran {
		r.failPhase(portalLabelDisable, "the handler ran on a disabled service")
	}
	if result != nil {
		r.failPhase(portalLabelDisable, "a disabled service returned a result")
	}
	if subject != (tara.Actor{}) {
		r.failPhase(portalLabelDisable, "a disabled service reported a subject")
	}
}

// kitRequestObservation is one request the kit transport saw, reduced to the
// origin and the cookie values it carried.
type kitRequestObservation struct {
	origin  string
	cookies map[string]string
	set     map[string]string
}

// staleRotatedCookieProblems checks the requests after a restart in order: a
// request must carry the value expected at that moment, and a Set-Cookie on a
// response moves the expected value to the newly issued one, so a valid second
// rotation during recovery is accepted.
func staleRotatedCookieProblems(rotated map[string]string, reqs []kitRequestObservation) []string {
	names := make([]string, 0, len(rotated))
	for name := range rotated {
		names = append(names, name)
	}
	sort.Strings(names)
	expect := make(map[string]string, len(rotated))
	for _, name := range names {
		expect[name] = rotated[name]
	}
	stale := make(map[string]bool)
	seen := make(map[string]bool)
	confirmed := make(map[string]bool)
	for _, req := range reqs {
		for _, name := range names {
			got, ok := req.cookies[name]
			if !ok {
				continue
			}
			if got == expect[name] {
				seen[name] = true
				confirmed[name] = true
			} else {
				stale[name] = true
			}
		}
		for _, name := range names {
			if !confirmed[name] {
				continue
			}
			if value, ok := req.set[name]; ok && value != "" {
				expect[name] = value
			}
		}
	}
	var problems []string
	for _, name := range names {
		if stale[name] {
			problems = append(problems, fmt.Sprintf("a request after restart carried a stale value of cookie %q", name))
		}
		if !seen[name] {
			problems = append(problems, fmt.Sprintf("no request after restart carried the rotated cookie %q", name))
		}
	}
	return problems
}

// kitEvent is one request the kit transport observed.
type kitEvent struct {
	origin  string
	method  string
	path    string
	cookies map[string]string
	set     map[string]string
	status  int
}

// kitTransport delegates to the caller's exact-origin transport, records the
// requests and Set-Cookie values for the portal origin, and can simulate an
// upstream revocation by answering every request to the portal origin with
// 401. It never holds a fallback transport.
type kitTransport struct {
	base   http.RoundTripper
	origin string

	mu         sync.Mutex
	revoked    bool
	events     []kitEvent
	setCookies map[string]string
	changed    chan struct{}
}

func kitOriginOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.Host == "" {
		return raw
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

func kitURLOperation(u *url.URL) string {
	if u == nil {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

func (t *kitTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r == nil || r.URL == nil {
		return t.base.RoundTrip(r)
	}
	origin := kitURLOperation(r.URL)
	cookies := make(map[string]string)
	for _, c := range r.Cookies() {
		cookies[c.Name] = c.Value
	}
	t.mu.Lock()
	revoked := t.revoked && origin == t.origin
	t.mu.Unlock()

	var resp *http.Response
	var err error
	if revoked {
		resp = &http.Response{
			StatusCode: http.StatusUnauthorized,
			Status:     "401 Unauthorized",
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    r,
		}
	} else {
		resp, err = t.base.RoundTrip(r)
	}
	var set map[string]string
	status := 0
	if resp != nil {
		status = resp.StatusCode
		if origin == t.origin {
			set = kitResponseCookies(resp.Header)
		}
	}
	t.mu.Lock()
	t.events = append(t.events, kitEvent{
		origin:  origin,
		method:  r.Method,
		path:    r.URL.Path,
		cookies: cookies,
		set:     set,
		status:  status,
	})
	for name, value := range set {
		if t.setCookies == nil {
			t.setCookies = make(map[string]string)
		}
		t.setCookies[name] = value
	}
	if t.changed != nil {
		close(t.changed)
		t.changed = nil
	}
	t.mu.Unlock()
	return resp, err
}

// nextEventSignal returns a channel closed when the next request event is
// recorded.
func (t *kitTransport) nextEventSignal() <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.changed == nil {
		t.changed = make(chan struct{})
	}
	return t.changed
}

func kitResponseCookies(header http.Header) map[string]string {
	if header == nil {
		return nil
	}
	resp := http.Response{Header: header}
	out := make(map[string]string)
	for _, c := range resp.Cookies() {
		out[c.Name] = c.Value
	}
	return out
}

func (t *kitTransport) revoke() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.revoked = true
}

func (t *kitTransport) mark() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.events)
}

func (t *kitTransport) countOriginSince(mark int, origin string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	count := 0
	for i := mark; i < len(t.events); i++ {
		if t.events[i].origin == origin {
			count++
		}
	}
	return count
}

func (t *kitTransport) cookieSnapshot() map[string]string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make(map[string]string, len(t.setCookies))
	for name, value := range t.setCookies {
		out[name] = value
	}
	return out
}

func (t *kitTransport) observationsSince(mark int, origin string) []kitRequestObservation {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []kitRequestObservation
	for i := mark; i < len(t.events); i++ {
		e := t.events[i]
		if e.origin != origin {
			continue
		}
		cookies := make(map[string]string, len(e.cookies))
		for name, value := range e.cookies {
			cookies[name] = value
		}
		set := make(map[string]string, len(e.set))
		for name, value := range e.set {
			set[name] = value
		}
		out = append(out, kitRequestObservation{origin: e.origin, cookies: cookies, set: set})
	}
	return out
}

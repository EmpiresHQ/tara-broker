package tara

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// snapshotProvider is a scripted provider that lists the offers a snapshot
// test declares and runs no protocol.
type snapshotProvider struct {
	id     string
	offers []authn.Offer
}

func (p snapshotProvider) ID() string { return p.id }

func (p snapshotProvider) Offers() []authn.Offer { return p.offers }

func (p snapshotProvider) Run(ctx context.Context, rt authn.Runtime, offer authn.Offer, start authn.Start) (authn.Proof, error) {
	switch offer.Method {
	case authn.MethodSmartIDQR:
		if err := rt.Show(authn.Prompt{
			Surface:    authn.SurfaceQRLink,
			DeviceLink: "https://smart-id.test/?sessionToken=SNAP-MARKER",
		}); err != nil {
			return authn.Proof{}, err
		}
	case authn.MethodMobileID:
		if err := rt.Show(authn.Prompt{Surface: authn.SurfaceCompare, ControlCode: "4321"}); err != nil {
			return authn.Proof{}, err
		}
	}
	<-ctx.Done()
	return authn.Proof{}, ctx.Err()
}

// newSnapshotCore builds a started core whose service declares the given
// provider offers through one policy binding.
func newSnapshotCore(t *testing.T, offers []authn.Offer) (*Core, *fakeportal.Portal, snapshotProvider) {
	t.Helper()
	p := fakeportal.New(t)
	def := newTestService(p)
	prov := snapshotProvider{id: "snap", offers: offers}
	var allowed []authn.Method
	seen := make(map[authn.Method]bool)
	for _, o := range offers {
		if !seen[o.Method] {
			seen[o.Method] = true
			allowed = append(allowed, o.Method)
		}
	}
	binding := authn.Binding{
		Key:      "govsso",
		Provider: prov,
		Allowed:  allowed,
		Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
			return authn.Start{}, nil
		},
		Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
	}
	policy := Policy{
		Login:   LoginPlan{Bindings: []authn.Binding{binding}},
		Session: SessionPolicy{Mode: Passive},
	}
	opts := testCoreOptions(testStore(t), p, def)
	opts.Policies = map[string]Policy{def.Name(): policy}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	return c, p, prov
}

// TestViewSnapshots covers E19-T1: status snapshots carry deeply copied
// offers and cannot be mutated through the returned value; a login view hides
// an expired QR frame and clears the old frame and code on a phase change.
func TestViewSnapshots(t *testing.T) {
	offers := []authn.Offer{
		{
			Binding: "govsso", Provider: "snap",
			Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink,
		},
		{
			Binding: "govsso", Provider: "snap",
			Method: authn.MethodMobileID, Input: authn.InputPhoneAndCode, Surface: authn.SurfaceCompare,
			StoredPush: true,
		},
		{
			Binding: "govsso", Provider: "snap",
			Method: authn.MethodSmartIDCode, Input: authn.InputWidget, Surface: authn.SurfaceWidget,
			Choices: []authn.Method{authn.MethodSmartIDCode, authn.MethodMobileID},
		},
		{
			Binding: "govsso", Provider: "snap",
			Method: authn.MethodIDCard, Input: authn.InputNone, Surface: authn.SurfaceNone,
			LocalCard: true,
		},
	}
	wantOffers := []authn.Offer{offers[0], offers[1]}

	t.Run("offers are deep copies", func(t *testing.T) {
		c, _, prov := newSnapshotCore(t, offers)

		st, err := c.Status(runService)
		if err != nil {
			t.Fatalf("Status returned an error: %v", err)
		}
		if !reflect.DeepEqual(st.Offers, wantOffers) {
			t.Fatalf("Status.Offers has %d offer(s), want the two visible offers in order", len(st.Offers))
		}

		st.Offers[0].Binding = "mutated"
		st.Offers[0].Method = authn.MethodIDCard
		st.Offers[1].StoredPush = false
		st.Offers = append(st.Offers, authn.Offer{
			Binding: "ghost", Provider: "snap",
			Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink,
		})

		again, err := c.Status(runService)
		if err != nil {
			t.Fatalf("second Status returned an error: %v", err)
		}
		if !reflect.DeepEqual(again.Offers, wantOffers) {
			t.Fatalf("mutating the returned status changed the service's offers")
		}
		if !reflect.DeepEqual(prov.Offers(), offers) {
			t.Fatalf("mutating the returned status changed the provider's offers")
		}

		all := c.Statuses()
		if len(all) != 1 || len(all[0].Offers) != len(wantOffers) {
			t.Fatalf("Statuses returned an unexpected number of services or offers")
		}
		all[0].Offers[0].Binding = "mutated"
		last, err := c.Status(runService)
		if err != nil {
			t.Fatalf("third Status returned an error: %v", err)
		}
		if !reflect.DeepEqual(last.Offers, wantOffers) {
			t.Fatalf("mutating a Statuses snapshot changed the service's offers")
		}
	})

	t.Run("login view is a snapshot and clears on phase change", func(t *testing.T) {
		c, p, _ := newSnapshotCore(t, offers)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("Enable returned an error: %v", err)
		}
		id, err := c.BeginLogin(runService, LoginOptions{Method: LoginSmartIDQR})
		if err != nil {
			t.Fatalf("BeginLogin returned an error: %v", err)
		}
		if id == "" {
			t.Fatalf("BeginLogin returned an empty attempt id")
		}

		view := loginOf(c)
		if view.AttemptID != id {
			t.Fatalf("Login returned a different attempt id than BeginLogin")
		}
		if view.Binding != "govsso" || view.Provider != "snap" ||
			view.Method != LoginSmartIDQR || view.Surface != authn.SurfaceQRLink ||
			view.Need != authn.InputNone || view.Source != Owner {
			t.Fatalf("the login view does not carry the selected offer's fields")
		}
		if view.Revision != 1 {
			t.Fatalf("a new attempt has revision %d, want 1", view.Revision)
		}
		if view.Deadline.IsZero() || !view.Deadline.After(p.Clock.Now()) {
			t.Fatalf("a new attempt carries no future deadline")
		}

		eventually(t, "the login never showed a device link", func() bool { return loginOf(c).DeviceLink != "" })
		link := loginOf(c).DeviceLink
		if link == "" {
			t.Fatalf("the login never showed a device link")
		}
		mutated := loginOf(c)
		mutated.DeviceLink = "mutated"
		mutated.QRPNG = "mutated"
		if again := loginOf(c); again.DeviceLink != link {
			t.Fatalf("mutating a returned login view changed the core's view")
		}

		s := testSvc(t, c)
		s.mu.Lock()
		a := s.login
		if a == nil {
			s.mu.Unlock()
			t.Fatalf("the service holds no login attempt")
		}
		before := a.view.Revision
		a.view.QRPNG = "PNG-MARKER"
		a.view.ControlCode = "4321"
		s.mu.Unlock()
		if !c.loginUpdate(s, a, func() { a.view.State = loginStateVerifying }) {
			t.Fatalf("loginUpdate refused the current attempt")
		}
		after := loginOf(c)
		if after.State != loginStateVerifying {
			t.Fatalf("the phase change left the view in state %q", after.State)
		}
		if after.DeviceLink != "" || after.QRPNG != "" || after.ControlCode != "" {
			t.Fatalf("a phase change kept the old frame or comparison code")
		}
		if after.Revision <= before {
			t.Fatalf("a phase change did not advance the revision")
		}
	})

	t.Run("expired QR vanishes", func(t *testing.T) {
		c, p, _ := newSnapshotCore(t, offers[:2])
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("Enable returned an error: %v", err)
		}
		id, err := c.BeginLogin(runService, LoginOptions{Method: LoginSmartIDQR})
		if err != nil {
			t.Fatalf("BeginLogin returned an error: %v", err)
		}
		eventually(t, "the login never showed a device link", func() bool { return loginOf(c).DeviceLink != "" })
		if loginOf(c).DeviceLink == "" {
			t.Fatalf("the login never showed a device link")
		}

		s := testSvc(t, c)
		s.mu.Lock()
		a := s.login
		if a == nil {
			s.mu.Unlock()
			t.Fatalf("the service holds no login attempt")
		}
		a.view.QRPNG = "PNG-MARKER"
		a.view.ControlCode = "4321"
		a.view.FrameUntil = p.Clock.Now()
		s.mu.Unlock()

		expiredFrame := loginOf(c)
		if expiredFrame.DeviceLink != "" || expiredFrame.QRPNG != "" || expiredFrame.ControlCode != "" {
			t.Fatalf("an expired QR frame or its comparison code was still returned")
		}

		s.mu.Lock()
		a.view.Deadline = p.Clock.Now()
		s.mu.Unlock()
		expiredAttempt := loginOf(c)
		if expiredAttempt.DeviceLink != "" || expiredAttempt.QRPNG != "" || expiredAttempt.ControlCode != "" {
			t.Fatalf("an expired attempt still returned a frame or comparison code")
		}
		if expiredAttempt.AttemptID != id {
			t.Fatalf("an expired attempt lost its id")
		}
	})
}

// lockCheckingProvider reports when its methods are called while the test
// service's state mutex is held.
type lockCheckingProvider struct {
	id     string
	offers []authn.Offer
	check  func()
}

func (p lockCheckingProvider) ID() string { p.check(); return p.id }

func (p lockCheckingProvider) Offers() []authn.Offer { p.check(); return p.offers }

func (p lockCheckingProvider) Run(context.Context, authn.Runtime, authn.Offer, authn.Start) (authn.Proof, error) {
	return authn.Proof{}, nil
}

// TestLoginSelectionReadsProviderOutsideLock covers the locking rule: a
// provider's ID and Offers must never be called while the service mutex is
// held, because a provider may re-enter core code.
func TestLoginSelectionReadsProviderOutsideLock(t *testing.T) {
	p := fakeportal.New(t)
	def := newTestService(p)
	offers := []authn.Offer{{
		Binding: "govsso", Provider: "snap",
		Method: authn.MethodSmartIDQR, Input: authn.InputNone, Surface: authn.SurfaceQRLink,
	}}
	var armed bool
	var underLock bool
	var s *svc
	check := func() {
		if !armed || s == nil {
			return
		}
		if s.mu.TryLock() {
			s.mu.Unlock()
			return
		}
		underLock = true
	}
	prov := lockCheckingProvider{id: "snap", offers: offers, check: check}
	binding := authn.Binding{
		Key:      "govsso",
		Provider: prov,
		Allowed:  []authn.Method{authn.MethodSmartIDQR},
		Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
			return authn.Start{}, nil
		},
		Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
	}
	opts := testCoreOptions(testStore(t), p, def)
	opts.Policies = map[string]Policy{
		def.Name(): {
			Login:   LoginPlan{Bindings: []authn.Binding{binding}},
			Session: SessionPolicy{Mode: Passive},
		},
	}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("Enable returned an error: %v", err)
	}
	s = testSvc(t, c)
	armed = true
	id, err := c.BeginLogin(runService, LoginOptions{Method: LoginSmartIDQR})
	if err != nil {
		t.Fatalf("BeginLogin returned an error: %v", err)
	}
	if id == "" {
		t.Fatalf("BeginLogin returned an empty attempt id")
	}
	if underLock {
		t.Fatalf("login selection called provider methods while holding the service mutex")
	}
}

// browserOutcome is what the browser runner returns from one launch.
type browserOutcome struct {
	res authn.BrowserResult
	err error
}

// newBrowserAttempt starts an owner QR attempt on a started core and returns
// the core, the fake portal and the attempt id.
func newBrowserAttempt(t *testing.T) (*Core, *fakeportal.Portal, string) {
	t.Helper()
	p := fakeportal.New(t)
	c := newTestCore(t, testStore(t), p, newTestService(p))
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	id, err := c.BeginLogin(runService, LoginOptions{Method: LoginSmartIDQR})
	if err != nil {
		t.Fatalf("BeginLogin returned an error: %v", err)
	}
	if id == "" {
		t.Fatal("BeginLogin returned an empty attempt id")
	}
	return c, p, id
}

// attemptBrowserOf returns the current attempt's browser controller.
func attemptBrowserOf(t *testing.T, c *Core, id string) *browserController {
	t.Helper()
	s := testSvc(t, c)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.login == nil || s.login.id != id {
		t.Fatal("the service no longer holds the expected login attempt")
	}
	return s.login.browser
}

// newAttemptBrowserRuntime builds a login runtime carrying the attempt's
// browser controller, with one separately approved browser origin.
func newAttemptBrowserRuntime(t *testing.T, c *Core, p *fakeportal.Portal, ctrl *browserController) *loginRuntime {
	t.Helper()
	rt, err := newLoginRuntime(context.Background(), loginRuntimeConfig{
		Clock:          p.Clock,
		Jar:            NewJar(p.Clock.Now, false),
		Transport:      p.Transport(),
		PortalOrigin:   p.URL,
		ProviderRoutes: []authn.OriginRule{{Origin: "https://id.example"}},
		BrowserOrigins: []string{"https://id.example"},
		Browser:        ctrl,
		Deadline:       loginOf(c).Deadline,
	})
	if err != nil {
		t.Fatalf("newLoginRuntime returned an error: %v", err)
	}
	t.Cleanup(rt.Close)
	return rt
}

// testBrowserLaunch is one valid browser launch for an owner QR attempt.
func testBrowserLaunch(clock Clock, state string) authn.BrowserLaunch {
	return authn.BrowserLaunch{
		Origin:       "https://id.example",
		Path:         "/bridge",
		SessionToken: "browser-session-token",
		State:        state,
		Method:       LoginSmartIDQR,
		Until:        clock.Now().Add(time.Minute),
	}
}

// TestConcurrentClaim covers E19-T3c: one controller per attempt, bounded
// launch and result values, a fresh challenge, and a result consumed once and
// delivered to the waiting runner without touching the ordinary login view.
func TestConcurrentClaim(t *testing.T) {
	t.Run("invalid launch", func(t *testing.T) {
		c, p, id := newBrowserAttempt(t)
		ctrl := attemptBrowserOf(t, c, id)
		rt := newAttemptBrowserRuntime(t, c, p, ctrl)
		valid := testBrowserLaunch(p.Clock, "state-valid")
		cases := []struct {
			name   string
			launch authn.BrowserLaunch
		}{
			{"oversized session token", func() authn.BrowserLaunch {
				l := valid
				l.SessionToken = strings.Repeat("s", browserValueLimit+1)
				return l
			}()},
			{"oversized state", func() authn.BrowserLaunch {
				l := valid
				l.State = strings.Repeat("t", browserValueLimit+1)
				return l
			}()},
			{"foreign origin", func() authn.BrowserLaunch {
				l := valid
				l.Origin = "https://evil.example"
				return l
			}()},
			{"origin with path", func() authn.BrowserLaunch {
				l := valid
				l.Origin = "https://id.example/path"
				return l
			}()},
			{"path traversal", func() authn.BrowserLaunch {
				l := valid
				l.Path = "/a/../b"
				return l
			}()},
			{"oversized path", func() authn.BrowserLaunch {
				l := valid
				l.Path = "/" + strings.Repeat("p", browserPathLimit)
				return l
			}()},
			{"wrong method", func() authn.BrowserLaunch {
				l := valid
				l.Method = LoginMobileID
				return l
			}()},
			{"past deadline", func() authn.BrowserLaunch {
				l := valid
				l.Until = p.Clock.Now().Add(-time.Second)
				return l
			}()},
		}
		for _, tc := range cases {
			if _, err := rt.Browser(context.Background(), tc.launch); err == nil {
				t.Fatalf("%s: rt.Browser accepted an invalid launch", tc.name)
			}
			if ctrl != nil && ctrl.pending() {
				t.Fatalf("%s: an invalid launch was registered", tc.name)
			}
		}
		if _, err := rt.Browser(nil, valid); err == nil {
			t.Fatal("rt.Browser accepted a nil context")
		}
		if ctrl != nil && ctrl.pending() {
			t.Fatal("a nil context registered a browser launch")
		}
		if _, err := c.ClaimBrowser(runService, id, "viewer-1"); err == nil {
			t.Fatal("ClaimBrowser succeeded without a pending launch")
		} else if err.Error() != "bad_request: no browser interaction is waiting" {
			t.Fatalf("ClaimBrowser without a launch returned %q, want the fixed refusal", err.Error())
		}
	})

	t.Run("one winner", func(t *testing.T) {
		c, p, id := newBrowserAttempt(t)
		ctrl := attemptBrowserOf(t, c, id)
		rt := newAttemptBrowserRuntime(t, c, p, ctrl)
		launch := testBrowserLaunch(p.Clock, "state-one")
		outcome := make(chan browserOutcome, 1)
		go func() {
			res, err := rt.Browser(context.Background(), launch)
			outcome <- browserOutcome{res: res, err: err}
		}()
		if ctrl != nil {
			eventually(t, "the browser launch did not become pending", func() bool { return ctrl.pending() })
		}
		before := loginOf(c)
		const contenders = 8
		type claimResult struct {
			launch authn.BrowserLaunch
			err    error
			viewer string
		}
		results := make(chan claimResult, contenders)
		for i := 0; i < contenders; i++ {
			viewer := fmt.Sprintf("viewer-%d", i)
			go func() {
				l, err := c.ClaimBrowser(runService, id, viewer)
				results <- claimResult{launch: l, err: err, viewer: viewer}
			}()
		}
		var winners []claimResult
		for i := 0; i < contenders; i++ {
			r := <-results
			if r.err == nil {
				winners = append(winners, r)
				continue
			}
			if code := CodeOf(r.err); code != CodeBadRequest {
				t.Fatalf("a losing browser claim gave code %q, want %q", code, CodeBadRequest)
			}
		}
		if len(winners) != 1 {
			t.Fatalf("concurrent browser claims produced %d winners, want 1", len(winners))
		}
		winner := winners[0]
		if winner.launch.Origin != launch.Origin || winner.launch.Path != launch.Path ||
			winner.launch.State != launch.State || winner.launch.Method != launch.Method {
			t.Fatal("the claimed launch does not carry the requested interaction")
		}
		if winner.launch.Challenge == "" || len(winner.launch.Challenge) > browserValueLimit {
			t.Fatal("the claimed launch carries no bounded fresh challenge")
		}
		if got := loginOf(c); got != before {
			t.Fatal("claiming a browser controller changed the ordinary login view")
		}
		if _, err := c.ClaimBrowser(runService, id, winner.viewer); err == nil {
			t.Fatal("a second browser claim succeeded")
		} else if err.Error() != "bad_request: the login attempt already has a controller" {
			t.Fatalf("a second claim returned %q, want the fixed refusal", err.Error())
		}

		good := authn.BrowserResult{
			Challenge:   winner.launch.Challenge,
			ReturnToken: "return-token",
			State:       launch.State,
		}
		if err := c.SubmitBrowser(runService, id, "not-the-controller", good); err == nil {
			t.Fatal("SubmitBrowser accepted a foreign viewer")
		} else if err.Error() != "bad_request: not the browser controller of this login" {
			t.Fatalf("a foreign viewer result returned %q, want the fixed refusal", err.Error())
		}
		wrongChallenge := good
		wrongChallenge.Challenge = "wrong-challenge"
		if err := c.SubmitBrowser(runService, id, winner.viewer, wrongChallenge); err == nil {
			t.Fatal("SubmitBrowser accepted a wrong challenge")
		} else if err.Error() != "bad_request: the browser result does not match the launch" {
			t.Fatalf("a wrong challenge returned %q, want the fixed refusal", err.Error())
		}
		wrongState := good
		wrongState.State = "other-state"
		if err := c.SubmitBrowser(runService, id, winner.viewer, wrongState); err == nil {
			t.Fatal("SubmitBrowser accepted a wrong state")
		} else if err.Error() != "bad_request: the browser result does not match the launch" {
			t.Fatalf("a wrong state returned %q, want the fixed refusal", err.Error())
		}
		emptyToken := good
		emptyToken.ReturnToken = ""
		if err := c.SubmitBrowser(runService, id, winner.viewer, emptyToken); err == nil {
			t.Fatal("SubmitBrowser accepted an empty return token")
		} else if CodeOf(err) != CodeBadRequest {
			t.Fatalf("an empty return token gave code %q, want %q", CodeOf(err), CodeBadRequest)
		}
		bigToken := good
		bigToken.ReturnToken = strings.Repeat("r", browserValueLimit+1)
		if err := c.SubmitBrowser(runService, id, winner.viewer, bigToken); err == nil {
			t.Fatal("SubmitBrowser accepted an oversized return token")
		} else if CodeOf(err) != CodeBadRequest {
			t.Fatalf("an oversized return token gave code %q, want %q", CodeOf(err), CodeBadRequest)
		}

		if err := c.SubmitBrowser(runService, id, winner.viewer, good); err != nil {
			t.Fatalf("SubmitBrowser refused the controller's valid result: %v", err)
		}
		select {
		case out := <-outcome:
			if out.err != nil {
				t.Fatalf("the browser runner returned an error after a valid result: %v", out.err)
			}
			if out.res != good {
				t.Fatal("the browser runner did not receive the submitted result")
			}
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("the browser runner did not wake on the submitted result")
		}
		if err := c.SubmitBrowser(runService, id, winner.viewer, good); err == nil {
			t.Fatal("SubmitBrowser accepted the same result twice")
		} else if err.Error() != "bad_request: the browser result was already submitted" {
			t.Fatalf("a duplicate result returned %q, want the fixed refusal", err.Error())
		}
		if got := loginOf(c); got != before {
			t.Fatal("a browser result changed the ordinary login view")
		}
	})
}

// TestOldViewerBlocked covers E19-T3c: after a replacement attempt the old
// viewer, attempt and nonce are refused, and the replacement has its own
// fresh challenge and controller.
func TestOldViewerBlocked(t *testing.T) {
	c, p, idA := newBrowserAttempt(t)
	ctrlA := attemptBrowserOf(t, c, idA)
	rtA := newAttemptBrowserRuntime(t, c, p, ctrlA)
	launchA := testBrowserLaunch(p.Clock, "state-A")
	outcomeA := make(chan browserOutcome, 1)
	go func() {
		res, err := rtA.Browser(context.Background(), launchA)
		outcomeA <- browserOutcome{res: res, err: err}
	}()
	if ctrlA != nil {
		eventually(t, "the first browser launch did not become pending", func() bool { return ctrlA.pending() })
	}
	claimedA, err := c.ClaimBrowser(runService, idA, "viewer-A")
	if err != nil {
		t.Fatalf("ClaimBrowser on the live attempt returned an error: %v", err)
	}
	if claimedA.Challenge == "" {
		t.Fatal("the claimed launch carries no challenge")
	}
	idB, err := c.BeginLogin(runService, LoginOptions{Method: LoginSmartIDQR})
	if err != nil {
		t.Fatalf("the replacement BeginLogin returned an error: %v", err)
	}
	if idB == "" || idB == idA {
		t.Fatal("the replacement attempt did not get a fresh id")
	}
	if ctrlA != nil {
		select {
		case out := <-outcomeA:
			if out.err == nil {
				t.Fatal("the first attempt's browser runner returned success after replacement")
			}
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("replacing the attempt did not release its browser runner")
		}
	}
	old := authn.BrowserResult{
		Challenge:   claimedA.Challenge,
		ReturnToken: "old-return-token",
		State:       launchA.State,
	}
	if err := c.SubmitBrowser(runService, idA, "viewer-A", old); err == nil {
		t.Fatal("SubmitBrowser accepted a result for a replaced attempt")
	}
	if _, err := c.ClaimBrowser(runService, idA, "viewer-A"); err == nil {
		t.Fatal("ClaimBrowser succeeded for a replaced attempt")
	}

	ctrlB := attemptBrowserOf(t, c, idB)
	rtB := newAttemptBrowserRuntime(t, c, p, ctrlB)
	launchB := testBrowserLaunch(p.Clock, "state-B")
	outcomeB := make(chan browserOutcome, 1)
	go func() {
		res, err := rtB.Browser(context.Background(), launchB)
		outcomeB <- browserOutcome{res: res, err: err}
	}()
	if ctrlB != nil {
		eventually(t, "the replacement browser launch did not become pending", func() bool { return ctrlB.pending() })
	}
	claimedB, err := c.ClaimBrowser(runService, idB, "viewer-B")
	if err != nil {
		t.Fatalf("ClaimBrowser on the replacement attempt returned an error: %v", err)
	}
	if claimedB.Challenge == "" || claimedB.Challenge == claimedA.Challenge {
		t.Fatal("the replacement attempt did not issue a fresh challenge")
	}
	if err := c.SubmitBrowser(runService, idB, "viewer-A", old); err == nil {
		t.Fatal("SubmitBrowser accepted the old viewer on the replacement attempt")
	}
	stale := authn.BrowserResult{
		Challenge:   claimedA.Challenge,
		ReturnToken: "old-return-token",
		State:       launchB.State,
	}
	if err := c.SubmitBrowser(runService, idB, "viewer-B", stale); err == nil {
		t.Fatal("SubmitBrowser accepted a stale nonce after replacement")
	} else if CodeOf(err) != CodeBadRequest {
		t.Fatalf("a stale nonce gave code %q, want %q", CodeOf(err), CodeBadRequest)
	}
	fresh := authn.BrowserResult{
		Challenge:   claimedB.Challenge,
		ReturnToken: "new-return-token",
		State:       launchB.State,
	}
	if err := c.SubmitBrowser(runService, idB, "viewer-B", fresh); err != nil {
		t.Fatalf("SubmitBrowser refused the replacement controller's fresh result: %v", err)
	}
	select {
	case out := <-outcomeB:
		if out.err != nil || out.res != fresh {
			t.Fatal("the replacement browser runner did not receive its fresh result")
		}
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("the replacement browser runner did not wake")
	}

	agent := newBrowserController(context.Background(), p.Clock, runService, "agent-attempt", 1,
		Agent, LoginSmartIDQR, p.Clock.Now().Add(LoginTimeout))
	if agent == nil {
		t.Fatal("the test browser controller was not created")
	}
	agentRT := newAttemptBrowserRuntime(t, c, p, agent)
	if _, err := agentRT.Browser(context.Background(), testBrowserLaunch(p.Clock, "state-agent")); err == nil {
		t.Fatal("an agent source started a browser interaction")
	}
	if agent.pending() {
		t.Fatal("a refused source registered a browser launch")
	}
}

// TestCancelDuringBrowser covers E19-T3c: cancelling the attempt and the
// launch deadline each release the waiting runner and refuse a late result.
func TestCancelDuringBrowser(t *testing.T) {
	t.Run("cancel releases the waiter", func(t *testing.T) {
		c, p, id := newBrowserAttempt(t)
		ctrl := attemptBrowserOf(t, c, id)
		rt := newAttemptBrowserRuntime(t, c, p, ctrl)
		launch := testBrowserLaunch(p.Clock, "state-cancel")
		outcome := make(chan browserOutcome, 1)
		go func() {
			res, err := rt.Browser(context.Background(), launch)
			outcome <- browserOutcome{res: res, err: err}
		}()
		if ctrl != nil {
			eventually(t, "the browser launch did not become pending", func() bool { return ctrl.pending() })
		}
		claimed, err := c.ClaimBrowser(runService, id, "viewer-cancel")
		if err != nil {
			t.Fatalf("ClaimBrowser returned an error: %v", err)
		}
		select {
		case out := <-outcome:
			t.Fatalf("the browser runner returned before cancellation (err %v)", out.err)
		default:
		}
		if !c.CancelAttempt(runService, id) {
			t.Fatal("CancelAttempt refused the live attempt")
		}
		select {
		case out := <-outcome:
			if out.err == nil {
				t.Fatal("a cancelled browser interaction returned success")
			}
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("cancelling the attempt did not release the browser runner")
		}
		late := authn.BrowserResult{
			Challenge:   claimed.Challenge,
			ReturnToken: "late-return-token",
			State:       launch.State,
		}
		if err := c.SubmitBrowser(runService, id, "viewer-cancel", late); err == nil {
			t.Fatal("a cancelled attempt accepted a browser result")
		}
		if _, err := c.ClaimBrowser(runService, id, "viewer-other"); err == nil {
			t.Fatal("a cancelled attempt accepted a browser claim")
		}
	})

	t.Run("deadline releases the waiter", func(t *testing.T) {
		c, p, id := newBrowserAttempt(t)
		ctrl := attemptBrowserOf(t, c, id)
		rt := newAttemptBrowserRuntime(t, c, p, ctrl)
		launch := testBrowserLaunch(p.Clock, "state-deadline")
		launch.Until = p.Clock.Now().Add(30 * time.Second)
		outcome := make(chan browserOutcome, 1)
		go func() {
			res, err := rt.Browser(context.Background(), launch)
			outcome <- browserOutcome{res: res, err: err}
		}()
		if ctrl != nil {
			eventually(t, "the browser launch did not become pending", func() bool { return ctrl.pending() })
		}
		claimed, err := c.ClaimBrowser(runService, id, "viewer-deadline")
		if err != nil {
			t.Fatalf("ClaimBrowser returned an error: %v", err)
		}
		var out browserOutcome
		p.Clock.AdvanceUntil(t, time.Second, func() bool {
			select {
			case out = <-outcome:
				return true
			default:
				return false
			}
		})
		if out.err == nil {
			t.Fatal("an expired browser interaction returned success")
		}
		if !errors.Is(out.err, errBrowserExpired) {
			t.Fatalf("an expired browser interaction returned %v, want the fixed expiry error", out.err)
		}
		late := authn.BrowserResult{
			Challenge:   claimed.Challenge,
			ReturnToken: "late-return-token",
			State:       launch.State,
		}
		if err := c.SubmitBrowser(runService, id, "viewer-deadline", late); err == nil {
			t.Fatal("an expired browser interaction accepted a late result")
		} else if CodeOf(err) != CodeTimeout {
			t.Fatalf("a late result gave code %q, want %q", CodeOf(err), CodeTimeout)
		}
	})

	t.Run("caller cancellation retires an unclaimed launch", func(t *testing.T) {
		c, p, id := newBrowserAttempt(t)
		ctrl := attemptBrowserOf(t, c, id)
		rt := newAttemptBrowserRuntime(t, c, p, ctrl)
		launch := testBrowserLaunch(p.Clock, "state-caller-cancel")
		ctx, cancel := context.WithCancel(context.Background())
		outcome := make(chan browserOutcome, 1)
		go func() {
			res, err := rt.Browser(ctx, launch)
			outcome <- browserOutcome{res: res, err: err}
		}()
		eventually(t, "the browser launch did not become pending", func() bool { return ctrl.pending() })
		cancel()
		select {
		case out := <-outcome:
			if out.err == nil {
				t.Fatal("a browser interaction with a canceled caller context returned success")
			}
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("canceling the caller context did not release the browser runner")
		}
		if _, err := c.ClaimBrowser(runService, id, "viewer-after-cancel"); err == nil {
			t.Fatal("a canceled browser interaction still accepted a claim")
		} else if err.Error() != "bad_request: the browser interaction is over" {
			t.Fatalf("a claim after caller cancellation returned %q, want the fixed refusal", err.Error())
		}
	})

	t.Run("caller cancellation retires a claimed launch", func(t *testing.T) {
		c, p, id := newBrowserAttempt(t)
		ctrl := attemptBrowserOf(t, c, id)
		rt := newAttemptBrowserRuntime(t, c, p, ctrl)
		launch := testBrowserLaunch(p.Clock, "state-caller-cancel-claimed")
		ctx, cancel := context.WithCancel(context.Background())
		outcome := make(chan browserOutcome, 1)
		go func() {
			res, err := rt.Browser(ctx, launch)
			outcome <- browserOutcome{res: res, err: err}
		}()
		eventually(t, "the browser launch did not become pending", func() bool { return ctrl.pending() })
		claimed, err := c.ClaimBrowser(runService, id, "viewer-caller-cancel")
		if err != nil {
			t.Fatalf("ClaimBrowser returned an error: %v", err)
		}
		cancel()
		select {
		case out := <-outcome:
			if out.err == nil {
				t.Fatal("a claimed browser interaction with a canceled caller context returned success")
			}
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("canceling the caller context did not release the claimed browser runner")
		}
		late := authn.BrowserResult{
			Challenge:   claimed.Challenge,
			ReturnToken: "late-return-token",
			State:       launch.State,
		}
		if err := c.SubmitBrowser(runService, id, "viewer-caller-cancel", late); err == nil {
			t.Fatal("a canceled browser interaction still accepted a result")
		} else if err.Error() != "bad_request: the browser interaction is over" {
			t.Fatalf("a result after caller cancellation returned %q, want the fixed refusal", err.Error())
		}
	})

	t.Run("already canceled context is refused", func(t *testing.T) {
		c, p, id := newBrowserAttempt(t)
		ctrl := attemptBrowserOf(t, c, id)
		rt := newAttemptBrowserRuntime(t, c, p, ctrl)
		launch := testBrowserLaunch(p.Clock, "state-already-canceled")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		res, err := rt.Browser(ctx, launch)
		if err == nil || res != (authn.BrowserResult{}) {
			t.Fatal("rt.Browser accepted an already canceled context")
		}
		if ctrl.pending() {
			t.Fatal("an already canceled context registered a browser launch")
		}
		if _, err := c.ClaimBrowser(runService, id, "viewer-already-canceled"); err == nil {
			t.Fatal("an already canceled browser call left a claimable launch")
		}
	})

	t.Run("runtime closure retires the interaction", func(t *testing.T) {
		c, p, id := newBrowserAttempt(t)
		ctrl := attemptBrowserOf(t, c, id)
		rt := newAttemptBrowserRuntime(t, c, p, ctrl)
		launch := testBrowserLaunch(p.Clock, "state-close")
		outcome := make(chan browserOutcome, 1)
		go func() {
			res, err := rt.Browser(context.Background(), launch)
			outcome <- browserOutcome{res: res, err: err}
		}()
		eventually(t, "the browser launch did not become pending", func() bool { return ctrl.pending() })
		claimed, err := c.ClaimBrowser(runService, id, "viewer-close")
		if err != nil {
			t.Fatalf("ClaimBrowser returned an error: %v", err)
		}
		rt.Close()
		select {
		case out := <-outcome:
			if out.err == nil {
				t.Fatal("a browser interaction in a closed runtime returned success")
			}
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("closing the runtime did not release the browser runner")
		}
		late := authn.BrowserResult{
			Challenge:   claimed.Challenge,
			ReturnToken: "late-return-token",
			State:       launch.State,
		}
		if err := c.SubmitBrowser(runService, id, "viewer-close", late); err == nil {
			t.Fatal("a closed runtime's browser interaction still accepted a result")
		} else if err.Error() != "bad_request: the browser interaction is over" {
			t.Fatalf("a result after runtime closure returned %q, want the fixed refusal", err.Error())
		}
	})
}

// TestBrowserOriginApproval checks that a browser launch needs a separately
// approved browser integration origin, not the portal itself or a transport
// provider origin.
func TestBrowserOriginApproval(t *testing.T) {
	c, p, id := newBrowserAttempt(t)
	ctrl := attemptBrowserOf(t, c, id)
	rt, err := newLoginRuntime(context.Background(), loginRuntimeConfig{
		Clock:          p.Clock,
		Jar:            NewJar(p.Clock.Now, false),
		Transport:      p.Transport(),
		PortalOrigin:   p.URL,
		ProviderRoutes: []authn.OriginRule{{Origin: "https://transport.example"}},
		BrowserOrigins: []string{"https://id.example"},
		Browser:        ctrl,
		Deadline:       loginOf(c).Deadline,
	})
	if err != nil {
		t.Fatalf("newLoginRuntime returned an error: %v", err)
	}
	t.Cleanup(rt.Close)
	approved := testBrowserLaunch(p.Clock, "state-approved")
	approved.Origin = "https://id.example"
	if err := rt.checkBrowserLaunch(&approved); err != nil {
		t.Fatalf("an approved browser integration origin was refused: %v", err)
	}
	cases := []struct {
		name   string
		origin string
	}{
		{"transport origin without browser approval", "https://transport.example"},
		{"portal origin is not a browser integration origin", p.URL},
		{"foreign origin", "https://evil.example"},
	}
	for _, tc := range cases {
		launch := testBrowserLaunch(p.Clock, "state-origin")
		launch.Origin = tc.origin
		if err := rt.checkBrowserLaunch(&launch); err == nil {
			t.Fatalf("%s: a browser launch origin without approval was accepted", tc.name)
		}
		if _, err := rt.Browser(context.Background(), launch); err == nil {
			t.Fatalf("%s: rt.Browser accepted an unapproved launch origin", tc.name)
		}
		if ctrl.pending() {
			t.Fatalf("%s: an unapproved launch was registered", tc.name)
		}
	}
}

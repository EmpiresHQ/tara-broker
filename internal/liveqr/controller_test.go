package liveqr

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// controllerTestBroker records the live browser controller operations and
// supports owner and agent attempts for the liveqr policy tests.
type controllerTestBroker struct {
	*taratest.FakeBroker
	clock tara.Clock

	mu          sync.Mutex
	status      tara.Status
	view        tara.LoginView
	launch      authn.BrowserLaunch
	claimCalls  int
	submitCalls int
	controller  string
	challenge   string
	submitted   *authn.BrowserResult
	onClaim     func()
}

func newControllerTestBroker(t *testing.T, clock tara.Clock, status tara.Status, view tara.LoginView, launch authn.BrowserLaunch) *controllerTestBroker {
	t.Helper()
	base := taratest.NewFakeBroker(taratest.FakeService{Name: testService, Title: "Test", Clock: clock})
	return &controllerTestBroker{
		FakeBroker: base,
		clock:      clock,
		status:     status,
		view:       view,
		launch:     launch,
	}
}

func (b *controllerTestBroker) Status(service string) (tara.Status, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if service != testService {
		return tara.Status{}, tara.Errf(tara.CodeBadRequest, "unknown service")
	}
	return b.status, nil
}

func (b *controllerTestBroker) Login(service string) tara.LoginView {
	b.mu.Lock()
	defer b.mu.Unlock()
	if service != testService {
		return tara.LoginView{}
	}
	return b.view
}

func (b *controllerTestBroker) ClaimBrowser(service, attemptID, viewerID string) (authn.BrowserLaunch, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.claimCalls++
	if service != testService || attemptID == "" || attemptID != b.view.AttemptID || viewerID == "" {
		return authn.BrowserLaunch{}, tara.Errf(tara.CodeBadRequest, "invalid browser login arguments")
	}
	if b.view.Source != tara.Owner && b.view.Source != tara.Agent {
		return authn.BrowserLaunch{}, tara.Errf(tara.CodeBadRequest, "this login may not use a browser")
	}
	now := b.clock.Now()
	if !b.view.Deadline.IsZero() && !now.Before(b.view.Deadline) {
		return authn.BrowserLaunch{}, tara.Errf(tara.CodeTimeout, "the browser login timed out")
	}
	if !b.launch.Until.IsZero() && !now.Before(b.launch.Until) {
		return authn.BrowserLaunch{}, tara.Errf(tara.CodeTimeout, "the browser login timed out")
	}
	if b.controller != "" {
		return authn.BrowserLaunch{}, tara.Errf(tara.CodeBadRequest, "the login attempt already has a controller")
	}
	if b.challenge == "" {
		b.challenge = "synthetic-browser-challenge"
	}
	launch := b.launch
	launch.Challenge = b.challenge
	if launch.Until.IsZero() || (!b.view.Deadline.IsZero() && launch.Until.After(b.view.Deadline)) {
		launch.Until = b.view.Deadline
	}
	b.controller = viewerID
	if b.onClaim != nil {
		hook := b.onClaim
		b.onClaim = nil
		hook()
	}
	return launch, nil
}

func (b *controllerTestBroker) SubmitBrowser(service, attemptID, viewerID string, result authn.BrowserResult) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.submitCalls++
	if service != testService || attemptID == "" || attemptID != b.view.AttemptID || viewerID == "" {
		return tara.Errf(tara.CodeBadRequest, "invalid browser login arguments")
	}
	if b.view.Source != tara.Owner && b.view.Source != tara.Agent {
		return tara.Errf(tara.CodeBadRequest, "this login may not use a browser")
	}
	now := b.clock.Now()
	if !b.view.Deadline.IsZero() && !now.Before(b.view.Deadline) {
		return tara.Errf(tara.CodeTimeout, "the browser login timed out")
	}
	if b.submitted != nil {
		return tara.Errf(tara.CodeBadRequest, "the browser result was already submitted")
	}
	if b.controller == "" || b.controller != viewerID {
		return tara.Errf(tara.CodeBadRequest, "not the browser controller of this login")
	}
	if result.Challenge != b.challenge || result.State != b.launch.State {
		return tara.Errf(tara.CodeBadRequest, "the browser result does not match the launch")
	}
	copied := result
	b.submitted = &copied
	return nil
}

func armOwnerController(t *testing.T, w *ownerWorld, until time.Time) authn.BrowserLaunch {
	t.Helper()
	launch := authn.BrowserLaunch{
		Origin:       "https://id.dokobit.com",
		Path:         "/auth/synthetic-session",
		SessionToken: "synthetic-session-token",
		State:        "synthetic-browser-state",
		Method:       testOffer.Method,
		Until:        until,
	}
	w.broker.SetBrowserLaunch(testService, launch)
	return launch
}

func redeemWithView(t *testing.T, m *Manager, service, attemptID string) (Viewer, View) {
	t.Helper()
	viewer := mustRedeem(t, m, ticketOf(t, mustIssueOwner(t, m, service, attemptID)))
	view, err := m.View(viewer.ID, viewer.Secret)
	if err != nil {
		t.Fatal("View refused a freshly redeemed viewer")
	}
	return viewer, view
}

func TestDuplicateResult(t *testing.T) {
	t.Run("accepts one result", func(t *testing.T) {
		w := newOwnerWorld(t)
		armed := armOwnerController(t, w, testStart.Add(2*time.Minute))
		viewer, view := redeemWithView(t, w.m, testService, w.attemptID)
		if view.Nonce == "" {
			t.Fatal("the viewer has no per-view CSRF nonce")
		}
		launch, err := w.m.Claim(viewer.ID, viewer.Secret, view.Nonce)
		if err != nil {
			t.Fatal("Claim refused the fresh live viewer")
		}
		if launch.Origin != armed.Origin || launch.Path != armed.Path ||
			launch.SessionToken != armed.SessionToken || launch.State != armed.State ||
			launch.Method != armed.Method {
			t.Fatal("Claim did not return the live launch fields")
		}
		if launch.Challenge == "" {
			t.Fatal("Claim returned no one-time launch challenge")
		}
		result := authn.BrowserResult{
			Challenge:   launch.Challenge,
			ReturnToken: "synthetic-return-token",
			State:       launch.State,
		}
		if err := w.m.Submit(viewer.ID, viewer.Secret, view.Nonce, result); err != nil {
			t.Fatal("Submit refused the controller's valid result")
		}
		if err := w.m.Submit(viewer.ID, viewer.Secret, view.Nonce, result); err == nil {
			t.Fatal("Submit accepted the same result twice")
		} else if !errors.Is(err, errControllerDone) {
			t.Fatal("the duplicate Submit returned an unexpected error")
		}
		got, ok := w.broker.BrowserResult(testService)
		if !ok || got != result {
			t.Fatal("the broker did not receive the exact accepted result")
		}
	})

	t.Run("rejects bad nonce challenge and foreign viewer", func(t *testing.T) {
		w := newOwnerWorld(t)
		armOwnerController(t, w, testStart.Add(2*time.Minute))
		viewer, view := redeemWithView(t, w.m, testService, w.attemptID)
		other, otherView := redeemWithView(t, w.m, testService, w.attemptID)
		launch, err := w.m.Claim(viewer.ID, viewer.Secret, view.Nonce)
		if err != nil {
			t.Fatal("Claim refused the fresh live viewer")
		}
		if _, err := w.m.Claim(other.ID, other.Secret, otherView.Nonce); err == nil {
			t.Fatal("Claim accepted a second controller for one attempt")
		} else if !errors.Is(err, errControllerClaimed) {
			t.Fatal("the second Claim returned an unexpected error")
		}
		result := authn.BrowserResult{
			Challenge:   launch.Challenge,
			ReturnToken: "synthetic-return-token",
			State:       launch.State,
		}
		if err := w.m.Submit(viewer.ID, viewer.Secret, "wrong-synthetic-nonce", result); err == nil {
			t.Fatal("Submit accepted a wrong per-view CSRF nonce")
		}
		wrongChallenge := result
		wrongChallenge.Challenge = "wrong-synthetic-challenge"
		if err := w.m.Submit(viewer.ID, viewer.Secret, view.Nonce, wrongChallenge); err == nil {
			t.Fatal("Submit accepted a wrong launch challenge")
		}
		oversized := result
		oversized.ReturnToken = string(make([]byte, 4097))
		if err := w.m.Submit(viewer.ID, viewer.Secret, view.Nonce, oversized); err == nil {
			t.Fatal("Submit accepted an oversized return token")
		}
		if err := w.m.Submit(other.ID, other.Secret, otherView.Nonce, result); err == nil {
			t.Fatal("Submit accepted a foreign viewer's result")
		}
		if err := w.m.Submit(viewer.ID, viewer.Secret, view.Nonce, result); err != nil {
			t.Fatal("Submit refused the valid result after refused attempts")
		}
	})
}

func TestExpiredController(t *testing.T) {
	t.Run("expiry requires a fresh attempt", func(t *testing.T) {
		w := newOwnerWorld(t)
		armOwnerController(t, w, testStart.Add(2*time.Minute))
		viewer, view := redeemWithView(t, w.m, testService, w.attemptID)
		spare, spareView := redeemWithView(t, w.m, testService, w.attemptID)
		launch, err := w.m.Claim(viewer.ID, viewer.Secret, view.Nonce)
		if err != nil {
			t.Fatal("Claim refused the fresh live viewer")
		}
		result := authn.BrowserResult{
			Challenge:   launch.Challenge,
			ReturnToken: "synthetic-return-token",
			State:       launch.State,
		}
		w.clock.Advance(2*time.Minute + time.Second)
		if err := w.m.Submit(viewer.ID, viewer.Secret, view.Nonce, result); err == nil {
			t.Fatal("Submit accepted a result after the controller deadline")
		}
		if _, err := w.m.Claim(spare.ID, spare.Secret, spareView.Nonce); err == nil {
			t.Fatal("Claim replaced an expired controller on the same attempt")
		}

		nextID, err := w.broker.BeginLogin(testService, tara.LoginOptions{Method: authn.MethodSmartIDQR})
		if err != nil || nextID == "" {
			t.Fatal("the fresh attempt did not start")
		}
		armOwnerController(t, w, w.clock.Now().Add(2*time.Minute))
		freshViewer, freshView := redeemWithView(t, w.m, testService, nextID)
		if _, err := w.m.Claim(freshViewer.ID, freshViewer.Secret, freshView.Nonce); err != nil {
			t.Fatal("Claim refused the fresh replacement attempt")
		}
	})

	t.Run("replacement", func(t *testing.T) {
		w := newOwnerWorld(t)
		armOwnerController(t, w, testStart.Add(2*time.Minute))
		viewer, view := redeemWithView(t, w.m, testService, w.attemptID)
		launch, err := w.m.Claim(viewer.ID, viewer.Secret, view.Nonce)
		if err != nil {
			t.Fatal("Claim refused the fresh live viewer")
		}
		result := authn.BrowserResult{
			Challenge:   launch.Challenge,
			ReturnToken: "synthetic-return-token",
			State:       launch.State,
		}
		nextID, err := w.broker.BeginLogin(testService, tara.LoginOptions{Method: authn.MethodSmartIDQR})
		if err != nil || nextID == "" {
			t.Fatal("the replacement attempt did not start")
		}
		if err := w.m.Submit(viewer.ID, viewer.Secret, view.Nonce, result); err == nil {
			t.Fatal("Submit accepted a result for a replaced attempt")
		}
		if _, err := w.m.Claim(viewer.ID, viewer.Secret, view.Nonce); err == nil {
			t.Fatal("Claim accepted a replaced attempt's controller")
		}
	})

	t.Run("revocation", func(t *testing.T) {
		w := newStoredPushWorld(t)
		status, err := w.broker.Status(testService)
		if err != nil {
			t.Fatal("Status failed")
		}
		view := w.broker.Login(testService)
		launch := authn.BrowserLaunch{
			Origin:       "https://id.dokobit.com",
			Path:         "/auth/synthetic-session",
			SessionToken: "synthetic-session-token",
			State:        "synthetic-browser-state",
			Method:       view.Method,
			Until:        testStart.Add(2 * time.Minute),
		}
		cb := newControllerTestBroker(t, w.clock, status, view, launch)
		m := newTestManager(t, w.clock, cb, w.st)
		viewer := mustRedeem(t, m, ticketOf(t, mustIssueAgent(t, m, testService, w.attemptID, w.starter.ID)))
		liveView, err := m.View(viewer.ID, viewer.Secret)
		if err != nil {
			t.Fatal("View refused the fresh agent viewer")
		}
		claimed, err := m.Claim(viewer.ID, viewer.Secret, liveView.Nonce)
		if err != nil {
			t.Fatal("Claim refused the supported stored-push agent viewer")
		}
		result := authn.BrowserResult{
			Challenge:   claimed.Challenge,
			ReturnToken: "synthetic-return-token",
			State:       claimed.State,
		}
		if err := w.st.RevokeToken(w.starter.ID, w.clock.Now().Unix(), nil); err != nil {
			t.Fatal("RevokeToken failed")
		}
		if err := m.Submit(viewer.ID, viewer.Secret, liveView.Nonce, result); err == nil {
			t.Fatal("Submit accepted a result after the starter token was revoked")
		}
		cb.mu.Lock()
		calls := cb.submitCalls
		cb.mu.Unlock()
		if calls != 0 {
			t.Fatal("Submit contacted the broker after the token was revoked")
		}
	})

	t.Run("revocation during claim", func(t *testing.T) {
		w := newStoredPushWorld(t)
		status, err := w.broker.Status(testService)
		if err != nil {
			t.Fatal("Status failed")
		}
		view := w.broker.Login(testService)
		launch := authn.BrowserLaunch{
			Origin:       "https://id.dokobit.com",
			Path:         "/auth/synthetic-session",
			SessionToken: "synthetic-session-token",
			State:        "synthetic-browser-state",
			Method:       view.Method,
			Until:        testStart.Add(2 * time.Minute),
		}
		cb := newControllerTestBroker(t, w.clock, status, view, launch)
		cb.onClaim = func() {
			if err := w.st.RevokeToken(w.starter.ID, w.clock.Now().Unix(), nil); err != nil {
				t.Error("RevokeToken failed")
			}
		}
		m := newTestManager(t, w.clock, cb, w.st)
		viewer := mustRedeem(t, m, ticketOf(t, mustIssueAgent(t, m, testService, w.attemptID, w.starter.ID)))
		liveView, err := m.View(viewer.ID, viewer.Secret)
		if err != nil {
			t.Fatal("View refused the fresh agent viewer")
		}
		got, err := m.Claim(viewer.ID, viewer.Secret, liveView.Nonce)
		if err == nil {
			t.Fatal("Claim succeeded after authorization was revoked during the broker call")
		}
		if got != (authn.BrowserLaunch{}) {
			t.Fatal("Claim exposed launch data after authorization was revoked")
		}
	})

	t.Run("expiry during submit authorization", func(t *testing.T) {
		w := newOwnerWorld(t)
		armOwnerController(t, w, testStart.Add(2*time.Minute))
		hooked := &hookBroker{FakeBroker: w.broker}
		m := newTestManager(t, w.clock, hooked, w.st)
		viewer, view := redeemWithView(t, m, testService, w.attemptID)
		launch, err := m.Claim(viewer.ID, viewer.Secret, view.Nonce)
		if err != nil {
			t.Fatal("Claim refused the fresh live viewer")
		}
		result := authn.BrowserResult{
			Challenge:   launch.Challenge,
			ReturnToken: "synthetic-return-token",
			State:       launch.State,
		}
		hooked.onLogin = func() {
			hooked.onLogin = nil
			w.clock.Advance(2*time.Minute + time.Second)
		}
		w.broker.ResetCalls()
		if err := m.Submit(viewer.ID, viewer.Secret, view.Nonce, result); err == nil {
			t.Fatal("Submit succeeded after the controller expired during authorization")
		}
		for _, call := range w.broker.Calls() {
			if call.Method == "SubmitBrowser" {
				t.Fatal("Submit dispatched the broker result after the deadline passed")
			}
		}
	})

	t.Run("shutdown during submit authorization", func(t *testing.T) {
		w := newOwnerWorld(t)
		armOwnerController(t, w, testStart.Add(2*time.Minute))
		hooked := &hookBroker{FakeBroker: w.broker}
		m := newTestManager(t, w.clock, hooked, w.st)
		viewer, view := redeemWithView(t, m, testService, w.attemptID)
		launch, err := m.Claim(viewer.ID, viewer.Secret, view.Nonce)
		if err != nil {
			t.Fatal("Claim refused the fresh live viewer")
		}
		result := authn.BrowserResult{
			Challenge:   launch.Challenge,
			ReturnToken: "synthetic-return-token",
			State:       launch.State,
		}
		hooked.onLogin = func() {
			hooked.onLogin = nil
			m.Close()
		}
		w.broker.ResetCalls()
		if err := m.Submit(viewer.ID, viewer.Secret, view.Nonce, result); !errors.Is(err, errClosed) {
			t.Fatal("Submit did not refuse the closed manager after authorization")
		}
		for _, call := range w.broker.Calls() {
			if call.Method == "SubmitBrowser" {
				t.Fatal("Submit dispatched the broker result after the manager closed")
			}
		}
	})
}

func TestAgentCannotLaunchArbitraryPush(t *testing.T) {
	t.Run("unrestricted chooser denied", func(t *testing.T) {
		w := newAgentWorld(t)
		baseStatus, err := w.broker.Status(testService)
		if err != nil {
			t.Fatal("Status failed")
		}
		view := w.broker.Login(testService)
		chooser := authn.Offer{
			Binding: "chooser", Provider: "direct",
			Method: authn.MethodSmartIDCode, Input: authn.InputWidget,
			Surface: authn.SurfaceWidget,
			Choices: []authn.Method{authn.MethodSmartIDCode, authn.MethodMobileID},
		}
		status := baseStatus
		status.State = tara.StateLoggingIn
		status.Offers = []authn.Offer{chooser}
		view.Binding = chooser.Binding
		view.Provider = chooser.Provider
		view.Method = chooser.Method
		view.Surface = chooser.Surface
		view.Need = chooser.Input
		view.Source = tara.Agent
		view.StarterID = w.starter.ID
		view.PinnedPersonID = w.personID
		launch := authn.BrowserLaunch{
			Origin: "https://id.dokobit.com", Path: "/auth/chooser",
			SessionToken: "synthetic-session-token", State: "synthetic-browser-state",
			Method: chooser.Method, Until: testStart.Add(2 * time.Minute),
		}
		cb := newControllerTestBroker(t, w.clock, status, view, launch)
		m := newTestManager(t, w.clock, cb, w.st)
		viewer := mustRedeem(t, m, ticketOf(t, mustIssueAgent(t, m, testService, w.attemptID, w.starter.ID)))
		liveView, err := m.View(viewer.ID, viewer.Secret)
		if err != nil {
			t.Fatal("View refused the agent viewer")
		}
		if _, err := m.Claim(viewer.ID, viewer.Secret, liveView.Nonce); err == nil {
			t.Fatal("Claim allowed an agent viewer to control an unrestricted chooser")
		}
		cb.mu.Lock()
		calls := cb.claimCalls
		cb.mu.Unlock()
		if calls != 0 {
			t.Fatal("Claim contacted the broker for an unrestricted agent chooser")
		}
	})

	t.Run("scan-only allowed", func(t *testing.T) {
		w := newAgentWorld(t)
		status, err := w.broker.Status(testService)
		if err != nil {
			t.Fatal("Status failed")
		}
		view := w.broker.Login(testService)
		launch := authn.BrowserLaunch{
			Origin: "https://id.dokobit.com", Path: "/auth/scan",
			SessionToken: "synthetic-session-token", State: "synthetic-browser-state",
			Method: view.Method, Until: testStart.Add(2 * time.Minute),
		}
		cb := newControllerTestBroker(t, w.clock, status, view, launch)
		m := newTestManager(t, w.clock, cb, w.st)
		viewer := mustRedeem(t, m, ticketOf(t, mustIssueAgent(t, m, testService, w.attemptID, w.starter.ID)))
		liveView, err := m.View(viewer.ID, viewer.Secret)
		if err != nil {
			t.Fatal("View refused the agent viewer")
		}
		if _, err := m.Claim(viewer.ID, viewer.Secret, liveView.Nonce); err != nil {
			t.Fatal("Claim refused a proved scan-only agent viewer")
		}
	})

	t.Run("stored push has no owner gate", func(t *testing.T) {
		w := newStoredPushWorld(t)
		status, err := w.broker.Status(testService)
		if err != nil {
			t.Fatal("Status failed")
		}
		view := w.broker.Login(testService)
		launch := authn.BrowserLaunch{
			Origin: "https://id.dokobit.com", Path: "/auth/push",
			SessionToken: "synthetic-session-token", State: "synthetic-browser-state",
			Method: view.Method, Until: testStart.Add(2 * time.Minute),
		}
		cb := newControllerTestBroker(t, w.clock, status, view, launch)
		m := newTestManager(t, w.clock, cb, w.st)
		viewer := mustRedeem(t, m, ticketOf(t, mustIssueAgent(t, m, testService, w.attemptID, w.starter.ID)))
		liveView, err := m.View(viewer.ID, viewer.Secret)
		if err != nil {
			t.Fatal("View refused the agent viewer")
		}
		if _, err := m.Claim(viewer.ID, viewer.Secret, liveView.Nonce); err != nil {
			t.Fatal("Claim put an owner gate on a supported stored agent push")
		}
	})
}

package liveqr

import (
	"crypto/subtle"
	"errors"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The browser controller bounds mirror the core's browser login bounds.
const (
	controllerValueLimit = 4096
)

var (
	errControllerInvalid = errors.New("live viewer controller is invalid")
	errControllerClaimed = errors.New("live viewer controller is already claimed")
	errControllerBusy    = errors.New("live viewer controller result is being submitted")
	errControllerDone    = errors.New("live viewer controller result was already submitted")
)

// controllerEntry is the one reserved browser controller of one attempt. It is
// guarded by Manager.mu; broker calls never happen while that lock is held.
type controllerEntry struct {
	viewerID        string
	binding         binding
	launch          authn.BrowserLaunch
	hasLaunch       bool
	submitting      bool
	completed       bool
	deadline        time.Time
	attemptDeadline time.Time
}

func attemptControllerKey(service, attemptID string) string {
	return service + "\x00" + attemptID
}

func boundedControllerText(s string) bool {
	if len(s) > controllerValueLimit {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	return true
}

func validControllerToken(s string) bool {
	return s != "" && boundedControllerText(s)
}

func validControllerResult(r authn.BrowserResult) bool {
	return validControllerToken(r.Challenge) && validControllerToken(r.ReturnToken) &&
		boundedControllerText(r.State)
}

func manualChooser(o authn.Offer) bool {
	return len(o.Choices) > 0 || o.Input == authn.InputWidget ||
		o.Surface == authn.SurfaceWidget || o.Surface == authn.SurfaceRedirect
}

// controllerAllowed keeps the manual push-capable chooser owner-only and lets
// an agent viewer control only a proved scan-only or approved stored one-shot.
func controllerAllowed(b *binding) bool {
	if b == nil {
		return false
	}
	o := b.offer
	switch b.source {
	case tara.Owner:
		return true
	case tara.Agent:
		if manualChooser(o) {
			return false
		}
		if o.Method == authn.MethodSmartIDQR && o.Input == authn.InputNone &&
			(o.Surface == authn.SurfaceQRLink || o.Surface == authn.SurfaceQRPNG) {
			return true
		}
		if o.StoredPush && !o.LocalCard && o.Surface == authn.SurfaceCompare &&
			(o.Method == authn.MethodSmartIDCode || o.Method == authn.MethodMobileID) {
			return true
		}
		return false
	default:
		return false
	}
}

func controllerDeadline(b *binding, launch authn.BrowserLaunch) time.Time {
	until := launch.Until
	if until.IsZero() {
		until = b.deadline
	} else if !b.deadline.IsZero() && until.After(b.deadline) {
		until = b.deadline
	}
	if !b.attemptDeadline.IsZero() && !until.Before(b.attemptDeadline) {
		until = b.attemptDeadline
	}
	return until
}

func (m *Manager) viewerFor(id, secret, nonce string) (*viewerEntry, binding, bool) {
	ent, ok := m.views[id]
	if !ok {
		return nil, binding{}, false
	}
	want := digestOf(secret)
	if subtle.ConstantTimeCompare(ent.secretDigest[:], want[:]) != 1 {
		return nil, binding{}, false
	}
	if nonce == "" || subtle.ConstantTimeCompare([]byte(ent.nonce), []byte(nonce)) != 1 {
		return nil, binding{}, false
	}
	return ent, ent.binding, true
}

// Claim reserves the one browser controller of the viewer's attempt under the
// manager lock, then rechecks the live broker authorization outside it.
func (m *Manager) Claim(id, secret, nonce string) (authn.BrowserLaunch, error) {
	if m == nil || !validControllerToken(id) || !validControllerToken(secret) || !validControllerToken(nonce) {
		return authn.BrowserLaunch{}, errControllerInvalid
	}
	now := m.clock.Now()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return authn.BrowserLaunch{}, errClosed
	}
	m.purgeExpiredLocked(now)
	ent, b, ok := m.viewerFor(id, secret, nonce)
	if !ok {
		m.mu.Unlock()
		return authn.BrowserLaunch{}, errViewerInvalid
	}
	m.mu.Unlock()

	if !controllerAllowed(&b) {
		return authn.BrowserLaunch{}, errControllerInvalid
	}
	if _, ok := m.authorizeEntry(&b, now); !ok {
		m.dropViewer(id, ent)
		return authn.BrowserLaunch{}, errViewerInvalid
	}

	key := attemptControllerKey(b.service, b.attemptID)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return authn.BrowserLaunch{}, errClosed
	}
	now = m.clock.Now()
	m.purgeExpiredLocked(now)
	cur, _, ok := m.viewerFor(id, secret, nonce)
	if !ok || cur != ent {
		m.mu.Unlock()
		return authn.BrowserLaunch{}, errViewerInvalid
	}
	if !now.Before(b.deadline) || !now.Before(b.attemptDeadline) {
		m.mu.Unlock()
		return authn.BrowserLaunch{}, errViewerInvalid
	}
	if _, exists := m.controllers[key]; exists {
		m.mu.Unlock()
		return authn.BrowserLaunch{}, errControllerClaimed
	}
	ctrl := &controllerEntry{
		viewerID:        id,
		binding:         b,
		attemptDeadline: b.attemptDeadline,
	}
	m.controllers[key] = ctrl
	m.mu.Unlock()

	// The broker call is the live recheck and must run outside Manager.mu.
	launch, err := m.broker.ClaimBrowser(b.service, b.attemptID, id)
	if err != nil {
		m.mu.Lock()
		if m.controllers[key] == ctrl && !ctrl.hasLaunch {
			delete(m.controllers, key)
		}
		m.mu.Unlock()
		return authn.BrowserLaunch{}, err
	}
	if !validControllerToken(launch.Challenge) || !validControllerToken(launch.SessionToken) ||
		!boundedControllerText(launch.State) {
		m.mu.Lock()
		if m.controllers[key] == ctrl && !ctrl.hasLaunch {
			delete(m.controllers, key)
		}
		m.mu.Unlock()
		return authn.BrowserLaunch{}, errControllerInvalid
	}
	// The broker call can take time: recheck live authorization after it
	// returns before any launch data is released, then confirm the viewer and
	// reservation under the lock.
	if _, ok := m.authorizeEntry(&b, m.clock.Now()); !ok {
		m.dropViewer(id, ent)
		return authn.BrowserLaunch{}, errViewerInvalid
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return authn.BrowserLaunch{}, errClosed
	}
	if m.controllers[key] != ctrl {
		return authn.BrowserLaunch{}, errControllerClaimed
	}
	cur, _, ok = m.viewerFor(id, secret, nonce)
	if !ok || cur != ent {
		return authn.BrowserLaunch{}, errViewerInvalid
	}
	now = m.clock.Now()
	if !now.Before(b.deadline) || !now.Before(b.attemptDeadline) {
		return authn.BrowserLaunch{}, errViewerInvalid
	}
	ctrl.launch = launch
	ctrl.hasLaunch = true
	ctrl.deadline = controllerDeadline(&b, launch)
	if !now.Before(ctrl.deadline) {
		return authn.BrowserLaunch{}, errControllerInvalid
	}
	return launch, nil
}

// Submit consumes the browser result of the reserved controller once, after
// rechecking the broker outside the manager lock.
func (m *Manager) Submit(id, secret, nonce string, result authn.BrowserResult) error {
	if m == nil || !validControllerToken(id) || !validControllerToken(secret) ||
		!validControllerToken(nonce) || !validControllerResult(result) {
		return errControllerInvalid
	}
	now := m.clock.Now()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errClosed
	}
	m.purgeExpiredLocked(now)
	ent, b, ok := m.viewerFor(id, secret, nonce)
	if !ok {
		m.mu.Unlock()
		return errViewerInvalid
	}
	key := attemptControllerKey(b.service, b.attemptID)
	ctrl := m.controllers[key]
	if ctrl == nil || ctrl.viewerID != id || !ctrl.hasLaunch {
		m.mu.Unlock()
		return errControllerInvalid
	}
	if ctrl.completed {
		m.mu.Unlock()
		return errControllerDone
	}
	if ctrl.submitting {
		m.mu.Unlock()
		return errControllerBusy
	}
	if !now.Before(ctrl.deadline) || !now.Before(b.deadline) || !now.Before(b.attemptDeadline) {
		m.mu.Unlock()
		return errControllerInvalid
	}
	if subtle.ConstantTimeCompare([]byte(result.Challenge), []byte(ctrl.launch.Challenge)) != 1 ||
		subtle.ConstantTimeCompare([]byte(result.State), []byte(ctrl.launch.State)) != 1 {
		m.mu.Unlock()
		return errControllerInvalid
	}
	if !controllerAllowed(&b) {
		m.mu.Unlock()
		return errControllerInvalid
	}
	ctrl.submitting = true
	m.mu.Unlock()

	if _, ok := m.authorizeEntry(&b, now); !ok {
		m.mu.Lock()
		if m.controllers[key] == ctrl {
			ctrl.submitting = false
		}
		m.mu.Unlock()
		m.dropViewer(id, ent)
		return errViewerInvalid
	}

	// Authorization may have waited: recheck closure, the viewer, controller
	// ownership and all current deadlines under the lock before dispatching.
	m.mu.Lock()
	if m.closed {
		if m.controllers != nil && m.controllers[key] == ctrl {
			ctrl.submitting = false
		}
		m.mu.Unlock()
		return errClosed
	}
	if m.controllers[key] != ctrl || ctrl.viewerID != id || !ctrl.hasLaunch || ctrl.completed || !ctrl.submitting {
		if m.controllers != nil && m.controllers[key] == ctrl {
			ctrl.submitting = false
		}
		m.mu.Unlock()
		return errControllerInvalid
	}
	cur, _, ok := m.viewerFor(id, secret, nonce)
	if !ok || cur != ent {
		if m.controllers[key] == ctrl {
			ctrl.submitting = false
		}
		m.mu.Unlock()
		return errViewerInvalid
	}
	now = m.clock.Now()
	if !now.Before(ctrl.deadline) || !now.Before(b.deadline) || !now.Before(b.attemptDeadline) {
		if m.controllers[key] == ctrl {
			ctrl.submitting = false
		}
		m.mu.Unlock()
		return errControllerInvalid
	}
	m.mu.Unlock()

	err := m.broker.SubmitBrowser(b.service, b.attemptID, id, result)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.controllers[key] != ctrl {
		if m.closed {
			return errClosed
		}
		return errControllerInvalid
	}
	ctrl.submitting = false
	if err != nil {
		return err
	}
	ctrl.completed = true
	return nil
}

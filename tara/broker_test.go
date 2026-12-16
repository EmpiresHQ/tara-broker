package tara

import (
	"context"
	"reflect"
	"testing"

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

func (p snapshotProvider) Run(context.Context, authn.Runtime, authn.Offer, authn.Start) (authn.Proof, error) {
	return authn.Proof{}, nil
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

		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginOf(c).DeviceLink != "" })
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
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginOf(c).DeviceLink != "" })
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

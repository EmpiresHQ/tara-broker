package tara

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The synthetic confirmed phone the owner push tests use; it is not a real
// number and no failing assertion prints it.
const taraPushPhone = "+37250000009"

// newPushRuntime builds a login runtime whose pinned owner push inputs are the
// given ones. The transport answers one JSON request so that a recheck before
// a transmission can be observed.
func newPushRuntime(t *testing.T, clock Clock, inputs *loginPushInputs) (*loginRuntime, *scriptedTransport) {
	t.Helper()
	tr := &scriptedTransport{handle: func(*http.Request) (*http.Response, error) {
		return runtimeReply(http.StatusOK, "application/json", []byte(`{}`), nil), nil
	}}
	rt, err := newLoginRuntime(context.Background(), loginRuntimeConfig{
		Clock:        clock,
		Jar:          NewJar(clock.Now, false),
		Transport:    tr,
		PortalOrigin: "https://portal.test",
		Routes:       []authn.Route{{Key: "op", Method: "POST", Path: "/op"}},
		Inputs:       inputs,
	})
	if err != nil {
		t.Fatalf("newLoginRuntime returned an error: %v", err)
	}
	t.Cleanup(rt.Close)
	return rt, tr
}

// TestSupplyOnce covers E19-T3c: Runtime.Inputs supplies only the values the
// selected push needs, from the pinned owner contact, rechecks the contact
// before every transmission of personal data, and refuses once the contact
// changed instead of delivering new values.
func TestSupplyOnce(t *testing.T) {
	contact := store.OwnerContact{
		IDCode:   registryOwnerCode,
		Phone:    taraPushPhone,
		PersonID: 4,
		Revision: 9,
	}

	t.Run("classic gets only the code", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		current := contact
		calls := 0
		recheck := func(context.Context) (store.OwnerContact, error) {
			calls++
			return current, nil
		}
		push := loginPush{stored: true, revision: contact.Revision, idCode: registryOwnerCode, personID: contact.PersonID}
		rt, tr := newPushRuntime(t, clock, &loginPushInputs{
			method: LoginSmartIDCode, push: push, ownerContact: recheck,
		})

		in, err := rt.Inputs(context.Background())
		if err != nil {
			t.Fatalf("Inputs refused the pinned classic push: %v", err)
		}
		if in.IDCode != registryOwnerCode {
			t.Fatal("the classic input did not carry the pinned personal code")
		}
		if in.Phone != "" {
			t.Fatal("the classic input carried a phone number, want only the personal code")
		}
		if calls != 1 {
			t.Fatalf("Inputs rechecked the owner contact %d times, want 1", calls)
		}
		again, err := rt.Inputs(context.Background())
		if !errors.Is(err, errLoginRuntimeUsed) {
			t.Fatalf("a second Inputs call returned %v, want the fixed reuse refusal", err)
		}
		if again != (authn.Input{}) {
			t.Fatal("a second Inputs call delivered the credentials again")
		}
		calls = 0
		var out map[string]any
		if err := rt.JSON(context.Background(), "op", map[string]string{"k": "v"}, &out); err != nil {
			t.Fatalf("a transmission with an unchanged owner contact returned an error: %v", err)
		}
		if calls != 1 {
			t.Fatalf("a transmission rechecked the owner contact %d times, want 1", calls)
		}
		if n := len(tr.recorded()); n != 1 {
			t.Fatalf("the transport received %d requests, want 1", n)
		}

		current.Revision = contact.Revision + 1
		if _, err := rt.Inputs(context.Background()); !errors.Is(err, errLoginRuntimeContact) {
			t.Fatalf("Inputs accepted a changed contact revision: %v", err)
		}
		if err := rt.JSON(context.Background(), "op", map[string]string{"k": "v"}, &out); !errors.Is(err, errLoginRuntimeContact) {
			t.Fatalf("a transmission was sent after the contact revision changed: %v", err)
		}
		if n := len(tr.recorded()); n != 1 {
			t.Fatalf("a refused transmission reached the transport (%d requests, want 1)", n)
		}
		current = contact
		current.IDCode = registryChildCode
		if err := rt.JSON(context.Background(), "op", map[string]string{"k": "v"}, &out); !errors.Is(err, errLoginRuntimeContact) {
			t.Fatalf("a transmission was sent after the contact identity changed: %v", err)
		}
		if n := len(tr.recorded()); n != 1 {
			t.Fatalf("a transmission with a changed identity reached the transport (%d requests, want 1)", n)
		}
		if _, err := rt.Inputs(nil); !errors.Is(err, errLoginRuntimeContext) {
			t.Fatalf("Inputs with a nil context returned %v, want the fixed context error", err)
		}
	})

	t.Run("mobile gets both", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		current := contact
		recheck := func(context.Context) (store.OwnerContact, error) { return current, nil }
		push := loginPush{
			stored: true, revision: contact.Revision, idCode: registryOwnerCode,
			phone: taraPushPhone, personID: contact.PersonID,
		}
		rt, _ := newPushRuntime(t, clock, &loginPushInputs{
			method: LoginMobileID, push: push, ownerContact: recheck,
		})
		in, err := rt.Inputs(context.Background())
		if err != nil {
			t.Fatalf("Inputs refused the pinned Mobile-ID push: %v", err)
		}
		if in.IDCode != registryOwnerCode || in.Phone != taraPushPhone {
			t.Fatal("the Mobile-ID input did not carry the pinned code and phone")
		}
		if again, err := rt.Inputs(context.Background()); !errors.Is(err, errLoginRuntimeUsed) || again != (authn.Input{}) {
			t.Fatalf("a second Mobile-ID Inputs call returned %v, want the fixed reuse refusal", err)
		}
		current.Phone = "+37250000008"
		if _, err := rt.Inputs(context.Background()); !errors.Is(err, errLoginRuntimeContact) {
			t.Fatalf("Inputs accepted a changed phone with the same revision: %v", err)
		}
		current = contact
		current.IDCode = registryChildCode
		if _, err := rt.Inputs(context.Background()); !errors.Is(err, errLoginRuntimeContact) {
			t.Fatalf("Inputs accepted a changed identity with the same revision: %v", err)
		}
		current = contact
		current.PersonID = contact.PersonID + 1
		if _, err := rt.Inputs(context.Background()); !errors.Is(err, errLoginRuntimeContact) {
			t.Fatalf("Inputs accepted a changed person reference with the same revision: %v", err)
		}
	})

	t.Run("qr gets neither", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		calls := 0
		recheck := func(context.Context) (store.OwnerContact, error) {
			calls++
			return contact, nil
		}
		rt, tr := newPushRuntime(t, clock, &loginPushInputs{
			method: LoginSmartIDQR, ownerContact: recheck,
		})
		in, err := rt.Inputs(context.Background())
		if err != nil {
			t.Fatalf("Inputs refused a QR push: %v", err)
		}
		if in.IDCode != "" || in.Phone != "" {
			t.Fatal("the QR push was given inputs")
		}
		if again, err := rt.Inputs(context.Background()); !errors.Is(err, errLoginRuntimeUsed) || again != (authn.Input{}) {
			t.Fatalf("a repeated QR Inputs call returned %v, want the fixed reuse refusal", err)
		}
		if calls != 0 {
			t.Fatalf("the QR push read the owner contact %d times, want none", calls)
		}
		var out map[string]any
		if err := rt.JSON(context.Background(), "op", map[string]string{"k": "v"}, &out); err != nil {
			t.Fatalf("a QR transmission returned an error: %v", err)
		}
		if calls != 0 {
			t.Fatalf("a QR transmission read the owner contact %d times, want none", calls)
		}
		if n := len(tr.recorded()); n != 1 {
			t.Fatalf("the QR transport received %d requests, want 1", n)
		}
	})

	t.Run("concurrent calls deliver once", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		recheck := func(context.Context) (store.OwnerContact, error) { return contact, nil }
		push := loginPush{
			stored: true, revision: contact.Revision, idCode: registryOwnerCode,
			phone: taraPushPhone, personID: contact.PersonID,
		}
		rt, _ := newPushRuntime(t, clock, &loginPushInputs{
			method: LoginMobileID, push: push, ownerContact: recheck,
		})
		const callers = 8
		type inputResult struct {
			in  authn.Input
			err error
		}
		results := make(chan inputResult, callers)
		var wg sync.WaitGroup
		for i := 0; i < callers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				in, err := rt.Inputs(context.Background())
				results <- inputResult{in: in, err: err}
			}()
		}
		wg.Wait()
		close(results)
		delivered := 0
		for r := range results {
			if r.err == nil {
				delivered++
				if r.in.IDCode != registryOwnerCode || r.in.Phone != taraPushPhone {
					t.Fatal("the one concurrent delivery did not carry the pinned inputs")
				}
				continue
			}
			if !errors.Is(r.err, errLoginRuntimeUsed) {
				t.Fatalf("a concurrent Inputs call returned %v, want the fixed reuse refusal", r.err)
			}
		}
		if delivered != 1 {
			t.Fatalf("concurrent Inputs calls delivered credentials %d times, want 1", delivered)
		}
	})

	t.Run("cancellation during lookup does not deliver", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		first := true
		recheck := func(context.Context) (store.OwnerContact, error) {
			if first {
				first = false
				cancel()
			}
			return contact, nil
		}
		push := loginPush{stored: true, revision: contact.Revision, idCode: registryOwnerCode, personID: contact.PersonID}
		rt, _ := newPushRuntime(t, clock, &loginPushInputs{
			method: LoginSmartIDCode, push: push, ownerContact: recheck,
		})
		in, err := rt.Inputs(ctx)
		if err == nil || in != (authn.Input{}) {
			t.Fatal("Inputs delivered credentials after the caller context was canceled during the lookup")
		}
		again, err := rt.Inputs(context.Background())
		if err != nil {
			t.Fatalf("Inputs refused a fresh call after the canceled lookup delivered nothing: %v", err)
		}
		if again.IDCode != registryOwnerCode || again.Phone != "" {
			t.Fatal("the delivery after a canceled lookup did not carry the pinned classic code")
		}
	})

	t.Run("deadline during lookup does not deliver", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(runtimeBaseTime)
		advanced := false
		recheck := func(context.Context) (store.OwnerContact, error) {
			if !advanced {
				advanced = true
				clock.Advance(LoginTimeout + time.Second)
			}
			return contact, nil
		}
		push := loginPush{stored: true, revision: contact.Revision, idCode: registryOwnerCode, personID: contact.PersonID}
		rt, _ := newPushRuntime(t, clock, &loginPushInputs{
			method: LoginSmartIDCode, push: push, ownerContact: recheck,
		})
		in, err := rt.Inputs(context.Background())
		if !errors.Is(err, errLoginRuntimeExpired) || in != (authn.Input{}) {
			t.Fatalf("Inputs after the attempt deadline passed during the lookup returned %v, want expired with no input", err)
		}
	})
}

// TestStoredPushRequiresOfferPermission checks that stored Mobile-ID
// credentials are resolved only for an offer that explicitly advertises
// StoredPush, and that the refusal sends nothing.
func TestStoredPushRequiresOfferPermission(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	def := newTestService(p)
	prov := snapshotProvider{id: "snap", offers: []authn.Offer{{
		Binding: "govsso", Provider: "snap",
		Method: authn.MethodMobileID, Input: authn.InputPhoneAndCode, Surface: authn.SurfaceCompare,
	}}}
	binding := authn.Binding{
		Key:      "govsso",
		Provider: prov,
		Allowed:  []authn.Method{authn.MethodMobileID},
		Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
			return authn.Start{}, nil
		},
		Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
	}
	opts := testCoreOptions(st, p, def)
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
		t.Fatalf("enabling the service: %v", err)
	}
	if err := st.SetAdminHash("test-admin-hash", 1, nil); err != nil {
		t.Fatalf("seeding the admin setup returned an error: %v", err)
	}
	if err := st.SaveOwnerContact(store.OwnerContact{IDCode: registryOwnerCode, Phone: taraPushPhone, Revision: 1}, 1); err != nil {
		t.Fatalf("saving the owner push contact returned an error: %v", err)
	}
	p.LoginAs(registryOwnerCode)
	id, err := c.BeginLogin(runService, LoginOptions{Method: LoginMobileID})
	if id != "" {
		t.Fatal("BeginLogin returned an attempt id for an offer without StoredPush")
	}
	if err == nil {
		t.Fatal("BeginLogin accepted stored Mobile-ID credentials on an offer without StoredPush")
	}
	if CodeOf(err) != CodeBadRequest {
		t.Fatalf("BeginLogin without StoredPush gave code %q, want %q", CodeOf(err), CodeBadRequest)
	}
	if err.Error() != "bad_request: login method does not support stored inputs" {
		t.Fatalf("BeginLogin without StoredPush returned %q, want the fixed refusal", err.Error())
	}
	if got := len(p.Requests()); got != 0 {
		t.Fatalf("BeginLogin without StoredPush sent %d requests, want none", got)
	}
	if got := stateOf(testSvc(t, c)); got == StateLoggingIn {
		t.Fatal("a refused stored push left the service logging in")
	}
	if got := loginOf(c); got != (LoginView{}) {
		t.Fatal("a refused stored push left a login view behind")
	}
}

// TestKnownCodeAcrossProviders covers the owner addition to E19-T3c: a code
// learned on one portal supplies a classic push on another provider without
// re-entry, and only the phone confirmed by the owner lets Mobile-ID use both.
func TestKnownCodeAcrossProviders(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	c := newTestCore(t, st, p, newTestService(p))
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	at := p.Clock.Now().Unix()
	if err := st.SaveLogin(store.Principal{ID: "EE" + registryOwnerCode, Name: registryOwnerName}, store.Session{
		Service: "eesti", UserAgent: "test", ExpiresAt: at + 3600,
		RefreshedAt: at, CreatedAt: at, LoginPerson: true,
	}); err != nil {
		t.Fatalf("seeding a verified principal on another portal returned an error: %v", err)
	}
	contact, err := st.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact returned an error: %v", err)
	}
	if contact.Mode != "auto" || contact.IDCode != registryOwnerCode || contact.Revision <= 0 {
		t.Fatal("the code learned on another portal was not resolved as the known owner")
	}

	classic, err := c.resolveOwnerPush(LoginOptions{Method: LoginSmartIDCode}, LoginSmartIDCode)
	if err != nil {
		t.Fatalf("resolving the classic owner push returned an error: %v", err)
	}
	if classic == nil {
		t.Fatal("resolving the classic owner push returned nothing")
	}
	if !classic.push.stored || classic.push.revision != contact.Revision {
		t.Fatal("the classic owner push was not pinned to the current contact revision")
	}
	clock := fakeportal.NewFakeClock(runtimeBaseTime)
	rt, _ := newPushRuntime(t, clock, classic)
	in, err := rt.Inputs(context.Background())
	if err != nil {
		t.Fatalf("Inputs refused the known cross-portal code: %v", err)
	}
	if in.IDCode != registryOwnerCode || in.Phone != "" {
		t.Fatal("classic on another provider did not receive just the known personal code")
	}

	if err := st.SetAdminHash("test-admin-hash", 1, nil); err != nil {
		t.Fatalf("seeding the admin setup returned an error: %v", err)
	}
	if err := st.SaveOwnerContact(store.OwnerContact{
		PersonID: contact.PersonID, Phone: taraPushPhone, Revision: contact.Revision,
	}, 20); err != nil {
		t.Fatalf("saving the confirmed owner phone returned an error: %v", err)
	}
	updated, err := st.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the phone confirmation returned an error: %v", err)
	}
	if updated.Mode != "selected" || updated.IDCode != registryOwnerCode || updated.Phone != taraPushPhone {
		t.Fatal("the confirmed owner phone was not stored for the known person")
	}
	mobile, err := c.resolveOwnerPush(LoginOptions{Method: LoginMobileID}, LoginMobileID)
	if err != nil {
		t.Fatalf("resolving the Mobile-ID owner push returned an error: %v", err)
	}
	if mobile == nil {
		t.Fatal("resolving the Mobile-ID owner push returned nothing")
	}
	rt2, _ := newPushRuntime(t, clock, mobile)
	in2, err := rt2.Inputs(context.Background())
	if err != nil {
		t.Fatalf("Inputs refused the Mobile-ID push after the phone confirmation: %v", err)
	}
	if in2.IDCode != registryOwnerCode || in2.Phone != taraPushPhone {
		t.Fatal("Mobile-ID on another provider did not receive the known code and confirmed phone")
	}
}

// TestAutoCandidateChangedDuringPush covers the owner addition to E19-T3c: a
// conflicting automatic owner selection during a push invalidates the pinned
// contact, stops transmissions and refuses publication.
func TestAutoCandidateChangedDuringPush(t *testing.T) {
	p := fakeportal.New(t)
	st := testStore(t)
	c := newTestCore(t, st, p, newTestService(p))
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("enabling the service: %v", err)
	}
	at := p.Clock.Now().Unix()
	if err := st.SaveLogin(store.Principal{ID: "EE" + registryOwnerCode, Name: registryOwnerName}, store.Session{
		Service: "eesti", UserAgent: "test", ExpiresAt: at + 3600,
		RefreshedAt: at, CreatedAt: at, LoginPerson: true,
	}); err != nil {
		t.Fatalf("seeding the first verified principal returned an error: %v", err)
	}
	first, err := st.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact returned an error: %v", err)
	}
	if first.Mode != "auto" || first.IDCode != registryOwnerCode {
		t.Fatal("the single verified principal was not resolved as the owner")
	}
	inputs, err := c.resolveOwnerPush(LoginOptions{Method: LoginSmartIDCode}, LoginSmartIDCode)
	if err != nil {
		t.Fatalf("resolving the classic owner push returned an error: %v", err)
	}
	if inputs == nil {
		t.Fatal("resolving the classic owner push returned nothing")
	}
	clock := fakeportal.NewFakeClock(runtimeBaseTime)
	rt, tr := newPushRuntime(t, clock, inputs)
	in, err := rt.Inputs(context.Background())
	if err != nil {
		t.Fatalf("Inputs refused the pinned automatic push: %v", err)
	}
	if in.IDCode != registryOwnerCode || in.Phone != "" {
		t.Fatal("the automatic push did not receive just the known personal code")
	}

	if err := st.SaveLogin(store.Principal{ID: registryChildCode, Name: registryChildName}, store.Session{
		Service: "health", UserAgent: "test", ExpiresAt: at + 3600,
		RefreshedAt: at, CreatedAt: at, LoginPerson: true,
	}); err != nil {
		t.Fatalf("seeding a conflicting verified principal returned an error: %v", err)
	}
	second, err := st.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the conflict returned an error: %v", err)
	}
	if second.Revision <= first.Revision {
		t.Fatal("a conflicting automatic owner did not advance the owner contact revision")
	}
	if second.IDCode != "" {
		t.Fatal("an ambiguous automatic owner still resolved a personal code")
	}
	if _, err := rt.Inputs(context.Background()); !errors.Is(err, errLoginRuntimeContact) {
		t.Fatalf("Inputs accepted a conflicting automatic owner: %v", err)
	}
	var out map[string]any
	if err := rt.JSON(context.Background(), "op", map[string]string{"k": "v"}, &out); !errors.Is(err, errLoginRuntimeContact) {
		t.Fatalf("a transmission was sent after the automatic owner conflicted: %v", err)
	}
	if n := len(tr.recorded()); n != 0 {
		t.Fatalf("a push transmitted %d requests after the automatic owner conflicted, want none", n)
	}
	sess := store.Session{
		Service: runService, UserAgent: "test", ExpiresAt: at + 3600,
		RefreshedAt: at, CreatedAt: at, LoginPerson: true,
	}
	if err := st.SaveOwnerLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName},
		sess, first.Revision); err == nil {
		t.Fatal("publication with the stale automatic owner revision was saved")
	}
	if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a refused automatic publication stored a session (err %v)", err)
	}
}

// TestClearedDuringPush covers E19-T3c: clearing the owner contact while a
// stored push is completing refuses the late publication, leaving no session
// or principal behind.
func TestClearedDuringPush(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	st := testStore(t)
	if err := st.SetAdminHash("test-admin-hash", 1, nil); err != nil {
		t.Fatalf("seeding the admin setup returned an error: %v", err)
	}
	if err := st.SaveOwnerContact(store.OwnerContact{IDCode: registryOwnerCode, Phone: taraPushPhone, Revision: 1}, 1); err != nil {
		t.Fatalf("saving the owner push contact returned an error: %v", err)
	}
	contact, err := st.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact returned an error: %v", err)
	}
	if contact.IDCode != registryOwnerCode || contact.Phone != taraPushPhone {
		t.Fatal("the stored owner contact is not the synthetic push contact")
	}
	gated := &nameGateService{
		testService: newTestService(p),
		gate:        make(chan struct{}),
		reached:     make(chan struct{}, 1),
	}
	opts := testCoreOptions(st, p, gated)
	if policies := testLoginPoliciesFor(gated); policies != nil {
		opts.Policies = policies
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
		t.Fatalf("enabling the service: %v", err)
	}
	p.LoginAs(registryOwnerCode)
	id, err := c.BeginLogin(runService, LoginOptions{Method: LoginMobileID})
	if err != nil {
		t.Fatalf("BeginLogin refused the stored Mobile-ID push: %v", err)
	}
	if id == "" {
		t.Fatal("BeginLogin returned an empty attempt id")
	}
	p.WaitRequest(t, http.MethodPost, "/auth/mid/init")
	if got := countRequests(p, http.MethodPost, "/auth/mid/init"); got != 1 {
		t.Fatalf("the stored push sent its init %d times, want 1", got)
	}
	gated.armed.Store(true)
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return len(gated.reached) > 0 })
	select {
	case <-gated.reached:
	default:
		t.Fatal("the stored push did not reach publication")
	}
	if err := st.ClearOwnerContact(contact.Revision, 2); err != nil {
		t.Fatalf("clearing the owner contact returned an error: %v", err)
	}
	close(gated.gate)
	eventually(t, "the login did not end after the owner contact was cleared", func() bool {
		return loginIsOver(loginOf(c).State)
	})
	view := loginOf(c)
	if view.State != loginStateFailed {
		t.Fatalf("a login whose owner contact was cleared ended in state %q, want %q", view.State, loginStateFailed)
	}
	if view.Error != loginMsgNotSaved {
		t.Fatalf("a login whose owner contact was cleared reported %q, want %q", view.Error, loginMsgNotSaved)
	}
	if got := stateOf(testSvc(t, c)); got != StateNotConnected {
		t.Fatalf("a login whose owner contact was cleared left the service in state %q, want %q", got, StateNotConnected)
	}
	if _, ok := storedRow(t, st); ok {
		t.Fatal("a login whose owner contact was cleared stored a session")
	}
	if _, err := st.LoadPrincipal(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a login whose owner contact was cleared stored a principal (err %v)", err)
	}
	if got := countRequests(p, http.MethodPost, "/auth/accept"); got != 1 {
		t.Fatalf("the stored push accepted %d times, want 1", got)
	}
}

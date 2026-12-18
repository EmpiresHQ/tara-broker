package liveqr

import (
	"errors"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

const (
	testService = "health"
	testCode    = "01010101010"
	testName    = "Synthetic Person"
	testBase    = "https://broker.test:8788"
)

var (
	testStart = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	testOffer = authn.Offer{
		Binding: "demo", Provider: "direct",
		Method: authn.MethodSmartIDQR, Input: authn.InputNone,
		Surface: authn.SurfaceQRLink,
	}
	storedPushOffer = authn.Offer{
		Binding: "demo", Provider: "direct",
		Method: authn.MethodSmartIDCode, Input: authn.InputPersonalCode,
		Surface: authn.SurfaceCompare, StoredPush: true,
	}
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal("store.Open failed")
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Error("store.Close failed")
		}
	})
	return st
}

func newTestManager(t *testing.T, clock tara.Clock, broker tara.Broker, st *store.Store) *Manager {
	t.Helper()
	m, err := New(clock, broker, st, testBase)
	if err != nil || m == nil {
		t.Fatal("New did not build a manager")
	}
	t.Cleanup(m.Close)
	return m
}

func requireErrIs(t *testing.T, err, want error, msg string) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatal(msg)
	}
}

func mustIssueOwner(t *testing.T, m *Manager, service, attemptID string) string {
	t.Helper()
	u, err := m.IssueOwner(service, attemptID)
	if err != nil || u == "" {
		t.Fatal("IssueOwner did not issue a ticket")
	}
	return u
}

func mustIssueAgent(t *testing.T, m *Manager, service, attemptID string, tokenID int64) string {
	t.Helper()
	u, err := m.IssueAgent(service, attemptID, tokenID)
	if err != nil || u == "" {
		t.Fatal("IssueAgent did not issue a ticket")
	}
	return u
}

func ticketOf(t *testing.T, issuedURL string) string {
	t.Helper()
	u, err := url.Parse(issuedURL)
	if err != nil {
		t.Fatal("issued viewer URL did not parse")
	}
	const prefix = "/live/"
	if !strings.HasPrefix(u.Path, prefix) {
		t.Fatal("issued viewer URL is not a live ticket path")
	}
	ticket := strings.TrimPrefix(u.Path, prefix)
	if ticket == "" || strings.Contains(ticket, "/") {
		t.Fatal("issued viewer URL does not carry one ticket segment")
	}
	return ticket
}

func mustRedeem(t *testing.T, m *Manager, ticket string) Viewer {
	t.Helper()
	v, err := m.Redeem(ticket)
	if err != nil || v.ID == "" || v.Secret == "" || v.Until.IsZero() {
		t.Fatal("Redeem did not return viewer credentials")
	}
	return v
}

// hookBroker runs a callback after each login snapshot is read, so a test can
// move time or revoke authorization between snapshot retrieval and its checks.
type hookBroker struct {
	*taratest.FakeBroker
	onLogin func()
}

func (b *hookBroker) Login(service string) tara.LoginView {
	view := b.FakeBroker.Login(service)
	if b.onLogin != nil {
		b.onLogin()
	}
	return view
}

type ownerWorld struct {
	clock     *fakeportal.FakeClock
	st        *store.Store
	broker    *taratest.FakeBroker
	m         *Manager
	attemptID string
}

func newOwnerWorld(t *testing.T) *ownerWorld {
	t.Helper()
	clock := fakeportal.NewFakeClock(testStart)
	st := openTestStore(t)
	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name: testService, Title: "Test", State: tara.StateNotConnected, Clock: clock,
		Offers: []authn.Offer{testOffer},
	})
	id, err := broker.BeginLogin(testService, tara.LoginOptions{Method: authn.MethodSmartIDQR})
	if err != nil || id == "" {
		t.Fatal("owner BeginLogin failed")
	}
	m := newTestManager(t, clock, broker, st)
	return &ownerWorld{clock: clock, st: st, broker: broker, m: m, attemptID: id}
}

type agentWorld struct {
	clock     *fakeportal.FakeClock
	st        *store.Store
	broker    *taratest.FakeBroker
	m         *Manager
	starter   store.Token
	joiner    store.Token
	personID  int64
	attemptID string
}

func createTestToken(t *testing.T, st *store.Store, clock tara.Clock, label, seed string) store.Token {
	t.Helper()
	tok, err := st.CreateTokenWithAccess(label, tara.HashAgentToken(seed), store.Access{
		Grants: []store.Grant{{
			Service: testService, PrincipalID: testCode, ActorID: testCode,
		}},
		MayLogin: true,
	}, clock.Now().Unix(), nil)
	if err != nil || tok.ID <= 0 {
		t.Fatal("CreateTokenWithAccess did not create a token")
	}
	return tok
}

func newAgentWorld(t *testing.T) *agentWorld {
	t.Helper()
	return newAgentWorldWithOffer(t, testOffer, false)
}

func newStoredPushWorld(t *testing.T) *agentWorld {
	t.Helper()
	return newAgentWorldWithOffer(t, storedPushOffer, true)
}

func newAgentWorldWithOffer(t *testing.T, offer authn.Offer, withContact bool) *agentWorld {
	t.Helper()
	clock := fakeportal.NewFakeClock(testStart)
	st := openTestStore(t)
	if err := st.SetServiceEnabled(testService, true, nil); err != nil {
		t.Fatal("SetServiceEnabled failed")
	}
	now := clock.Now().Unix()
	err := st.SaveLogin(store.Principal{ID: testCode, Name: testName}, store.Session{
		Service: testService, UserAgent: "liveqr-test",
		ExpiresAt: now + 3600, RefreshedAt: now, CreatedAt: now,
		LoginPerson: true,
	})
	if err != nil {
		t.Fatal("seeding the enrolled principal failed")
	}
	if err := st.DeleteSession(testService); err != nil {
		t.Fatal("DeleteSession failed")
	}
	personID, err := st.LoginPerson(testService, testCode)
	if err != nil || personID <= 0 {
		t.Fatal("LoginPerson did not resolve the seeded principal")
	}
	var pushRevision int64
	if withContact {
		if err := st.SetAdminHash("synthetic-admin-hash", now, nil); err != nil {
			t.Fatal("SetAdminHash failed")
		}
		initial, err := st.OwnerContact()
		if err != nil || initial.Revision <= 0 {
			t.Fatal("OwnerContact did not resolve the initial revision")
		}
		if err := st.SaveOwnerContact(store.OwnerContact{
			PersonID: personID, Revision: initial.Revision,
		}, now); err != nil {
			t.Fatal("SaveOwnerContact failed")
		}
		contact, err := st.OwnerContact()
		if err != nil || contact.Revision <= 0 {
			t.Fatal("OwnerContact did not resolve the saved revision")
		}
		pushRevision = contact.Revision
	}
	starter := createTestToken(t, st, clock, "starter-token", "synthetic-starter-seed")
	joiner := createTestToken(t, st, clock, "joiner-token", "synthetic-joiner-seed")
	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name: testService, Title: "Test", State: tara.StateNotConnected, Clock: clock,
		Principal: &tara.Actor{ID: testCode, Name: testName, Kind: "person", Relation: "SELF"},
		Offers:    []authn.Offer{offer},
	})
	id, err := broker.BeginLogin(testService, tara.LoginOptions{
		Method: offer.Method, Source: tara.Agent,
		TokenID: starter.ID, ExpectedPrincipal: testCode,
	})
	if err != nil || id == "" {
		t.Fatal("agent BeginLogin failed")
	}
	view := broker.Login(testService)
	view.PinnedPersonID = personID
	if offer.StoredPush {
		view.PushRevision = pushRevision
	}
	broker.SetLogin(testService, view)
	m := newTestManager(t, clock, broker, st)
	return &agentWorld{
		clock: clock, st: st, broker: broker, m: m,
		starter: starter, joiner: joiner, personID: personID, attemptID: id,
	}
}

func clearOwnerContact(t *testing.T, w *agentWorld) {
	t.Helper()
	contact, err := w.st.OwnerContact()
	if err != nil || contact.Revision <= 0 {
		t.Fatal("OwnerContact did not resolve the seeded contact")
	}
	if err := w.st.ClearOwnerContact(contact.Revision, w.clock.Now().Unix()); err != nil {
		t.Fatal("ClearOwnerContact failed")
	}
}

func editOwnerContactPhone(t *testing.T, w *agentWorld) {
	t.Helper()
	contact, err := w.st.OwnerContact()
	if err != nil || contact.Revision <= 0 {
		t.Fatal("OwnerContact did not resolve the seeded contact")
	}
	if err := w.st.SaveOwnerContact(store.OwnerContact{
		PersonID: w.personID, Phone: "+37250000001", Revision: contact.Revision,
	}, w.clock.Now().Unix()); err != nil {
		t.Fatal("SaveOwnerContact failed")
	}
}

// TestOneRedemptionRace proves that one ticket has exactly one redeeming
// caller, and that the winner gets working viewer credentials.
func TestOneRedemptionRace(t *testing.T) {
	w := newOwnerWorld(t)
	boardView := w.broker.Login(testService)
	boardView.DeviceLink = "https://synthetic.invalid/qr"
	w.broker.SetLogin(testService, boardView)
	ticket := ticketOf(t, mustIssueOwner(t, w.m, testService, w.attemptID))

	const callers = 32
	start := make(chan struct{})
	type result struct {
		viewer Viewer
		err    error
	}
	results := make(chan result, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			v, err := w.m.Redeem(ticket)
			results <- result{viewer: v, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	winners := 0
	var winner Viewer
	for r := range results {
		if r.err == nil {
			winners++
			winner = r.viewer
			continue
		}
		requireErrIs(t, r.err, errTicketInvalid, "a losing Redeem returned an unexpected error")
	}
	if winners != 1 {
		t.Fatalf("Redeem had %d winners, want 1", winners)
	}
	if want := testStart.Add(5 * time.Minute); !winner.Until.Equal(want) {
		t.Fatal("the viewer deadline is not the attempt deadline")
	}
	view, err := w.m.View(winner.ID, winner.Secret)
	if err != nil {
		t.Fatal("the winning viewer credentials were not accepted")
	}
	if view.State != "pending" || view.Surface != string(testOffer.Surface) {
		t.Fatal("the viewer did not receive the live attempt state and surface")
	}
	if view.DeviceLink != "https://synthetic.invalid/qr" {
		t.Fatal("the viewer did not receive the fresh device link")
	}
	if view.Nonce == "" {
		t.Fatal("the viewer has no per-view nonce")
	}
}

// TestTicketDiesWithAttempt covers every way an attempt or credential ends:
// replacement, terminal state, expiry, explicit invalidation and shutdown.
func TestTicketDiesWithAttempt(t *testing.T) {
	t.Run("replacement", func(t *testing.T) {
		w := newOwnerWorld(t)
		viewer := mustRedeem(t, w.m, ticketOf(t, mustIssueOwner(t, w.m, testService, w.attemptID)))
		spare := ticketOf(t, mustIssueOwner(t, w.m, testService, w.attemptID))
		if _, err := w.broker.BeginLogin(testService, tara.LoginOptions{Method: authn.MethodSmartIDQR}); err != nil {
			t.Fatal("the replacement attempt did not start")
		}
		_, err := w.m.View(viewer.ID, viewer.Secret)
		requireErrIs(t, err, errViewerInvalid, "View accepted a viewer of a replaced attempt")
		_, err = w.m.Redeem(spare)
		requireErrIs(t, err, errTicketInvalid, "Redeem accepted a ticket of a replaced attempt")
	})

	t.Run("terminal", func(t *testing.T) {
		for _, finish := range []struct {
			name string
			end  func(*ownerWorld, string)
		}{
			{"done", func(w *ownerWorld, id string) {
				w.broker.FinishLogin(testService, tara.Actor{ID: testCode, Name: testName, Kind: "person"})
			}},
			{"failed", func(w *ownerWorld, id string) {
				w.broker.FailLogin(testService, "synthetic failure")
			}},
			{"cancelled", func(w *ownerWorld, id string) {
				if !w.broker.CancelAttempt(testService, id) {
					t.Fatal("CancelAttempt did not cancel the live attempt")
				}
			}},
		} {
			t.Run(finish.name, func(t *testing.T) {
				w := newOwnerWorld(t)
				viewer := mustRedeem(t, w.m, ticketOf(t, mustIssueOwner(t, w.m, testService, w.attemptID)))
				spare := ticketOf(t, mustIssueOwner(t, w.m, testService, w.attemptID))
				finish.end(w, w.attemptID)
				_, err := w.m.View(viewer.ID, viewer.Secret)
				requireErrIs(t, err, errViewerInvalid, "View accepted a viewer of a terminal attempt")
				_, err = w.m.Redeem(spare)
				requireErrIs(t, err, errTicketInvalid, "Redeem accepted a ticket of a terminal attempt")
			})
		}
	})

	t.Run("time", func(t *testing.T) {
		w := newOwnerWorld(t)
		view := w.broker.Login(testService)
		view.Deadline = testStart.Add(10 * time.Minute)
		w.broker.SetLogin(testService, view)
		viewer := mustRedeem(t, w.m, ticketOf(t, mustIssueOwner(t, w.m, testService, w.attemptID)))
		spare := ticketOf(t, mustIssueOwner(t, w.m, testService, w.attemptID))
		if _, err := w.m.View(viewer.ID, viewer.Secret); err != nil {
			t.Fatal("the unexpired viewer was refused")
		}
		w.clock.Advance(4*time.Minute + 59*time.Second)
		if _, err := w.m.View(viewer.ID, viewer.Secret); err != nil {
			t.Fatal("the viewer expired before five minutes")
		}
		w.clock.Advance(2 * time.Second)
		_, err := w.m.View(viewer.ID, viewer.Secret)
		requireErrIs(t, err, errViewerInvalid, "View accepted a viewer after five minutes")
		_, err = w.m.Redeem(spare)
		requireErrIs(t, err, errTicketInvalid, "Redeem accepted a ticket after five minutes")
	})

	t.Run("earlier attempt deadline", func(t *testing.T) {
		w := newOwnerWorld(t)
		view := w.broker.Login(testService)
		view.Deadline = testStart.Add(2 * time.Minute)
		w.broker.SetLogin(testService, view)
		spare := ticketOf(t, mustIssueOwner(t, w.m, testService, w.attemptID))
		w.clock.Advance(2 * time.Minute)
		_, err := w.m.Redeem(spare)
		requireErrIs(t, err, errTicketInvalid, "Redeem accepted a ticket past the attempt deadline")
	})

	t.Run("invalidate", func(t *testing.T) {
		w := newOwnerWorld(t)
		invalidatedURL := mustIssueOwner(t, w.m, testService, w.attemptID)
		keptURL := mustIssueOwner(t, w.m, testService, w.attemptID)
		w.m.Invalidate("not a viewer url")
		w.m.Invalidate(invalidatedURL)
		_, err := w.m.Redeem(ticketOf(t, invalidatedURL))
		requireErrIs(t, err, errTicketInvalid, "Invalidate did not revoke the issued ticket")
		mustRedeem(t, w.m, ticketOf(t, keptURL))
	})

	t.Run("shutdown", func(t *testing.T) {
		w := newOwnerWorld(t)
		viewer := mustRedeem(t, w.m, ticketOf(t, mustIssueOwner(t, w.m, testService, w.attemptID)))
		spare := ticketOf(t, mustIssueOwner(t, w.m, testService, w.attemptID))
		w.m.Close()
		w.m.Close()
		_, err := w.m.View(viewer.ID, viewer.Secret)
		requireErrIs(t, err, errClosed, "View worked after shutdown")
		_, err = w.m.Redeem(spare)
		requireErrIs(t, err, errClosed, "Redeem worked after shutdown")
		_, err = w.m.IssueOwner(testService, w.attemptID)
		requireErrIs(t, err, errClosed, "IssueOwner worked after shutdown")
		w.m.Invalidate("https://broker.test:8788/live/anything")
	})
}

// TestRevokedTicket proves that revoking the starter token or a joining
// token's authorization invalidates every viewer credential of the attempt
// that depends on it.
func TestRevokedTicket(t *testing.T) {
	t.Run("starter revoked", func(t *testing.T) {
		w := newAgentWorld(t)
		starterViewer := mustRedeem(t, w.m, ticketOf(t, mustIssueAgent(t, w.m, testService, w.attemptID, w.starter.ID)))
		joinerViewer := mustRedeem(t, w.m, ticketOf(t, mustIssueAgent(t, w.m, testService, w.attemptID, w.joiner.ID)))
		spare := ticketOf(t, mustIssueAgent(t, w.m, testService, w.attemptID, w.starter.ID))
		if err := w.st.RevokeToken(w.starter.ID, w.clock.Now().Unix(), nil); err != nil {
			t.Fatal("RevokeToken failed")
		}
		_, err := w.m.View(starterViewer.ID, starterViewer.Secret)
		requireErrIs(t, err, errViewerInvalid, "View accepted a viewer after its starter was revoked")
		_, err = w.m.View(joinerViewer.ID, joinerViewer.Secret)
		requireErrIs(t, err, errViewerInvalid, "View accepted a joiner viewer after the starter was revoked")
		_, err = w.m.Redeem(spare)
		requireErrIs(t, err, errTicketInvalid, "Redeem accepted a ticket after its starter was revoked")
		_, err = w.m.IssueAgent(testService, w.attemptID, w.joiner.ID)
		requireErrIs(t, err, errTicketInvalid, "IssueAgent worked after the starter was revoked")
	})

	t.Run("joiner revoked", func(t *testing.T) {
		w := newAgentWorld(t)
		starterViewer := mustRedeem(t, w.m, ticketOf(t, mustIssueAgent(t, w.m, testService, w.attemptID, w.starter.ID)))
		joinerViewer := mustRedeem(t, w.m, ticketOf(t, mustIssueAgent(t, w.m, testService, w.attemptID, w.joiner.ID)))
		joinerSpare := ticketOf(t, mustIssueAgent(t, w.m, testService, w.attemptID, w.joiner.ID))
		if err := w.st.RevokeToken(w.joiner.ID, w.clock.Now().Unix(), nil); err != nil {
			t.Fatal("RevokeToken failed")
		}
		_, err := w.m.View(joinerViewer.ID, joinerViewer.Secret)
		requireErrIs(t, err, errViewerInvalid, "View accepted a joiner viewer after the joiner was revoked")
		_, err = w.m.Redeem(joinerSpare)
		requireErrIs(t, err, errTicketInvalid, "Redeem accepted a joiner ticket after the joiner was revoked")
		_, err = w.m.IssueAgent(testService, w.attemptID, w.joiner.ID)
		requireErrIs(t, err, errTicketInvalid, "IssueAgent worked after the joiner was revoked")
		if _, err := w.m.View(starterViewer.ID, starterViewer.Secret); err != nil {
			t.Fatal("revoking the joiner broke the starter's viewer")
		}
	})

	t.Run("revocation during snapshot retrieval", func(t *testing.T) {
		w := newAgentWorld(t)
		hooked := &hookBroker{FakeBroker: w.broker}
		m, err := New(w.clock, hooked, w.st, testBase)
		if err != nil || m == nil {
			t.Fatal("New did not build a manager")
		}
		defer m.Close()
		viewer := mustRedeem(t, m, ticketOf(t, mustIssueAgent(t, m, testService, w.attemptID, w.joiner.ID)))
		hooked.onLogin = func() {
			hooked.onLogin = nil
			if err := w.st.RevokeToken(w.joiner.ID, w.clock.Now().Unix(), nil); err != nil {
				t.Fatal("RevokeToken failed")
			}
		}
		_, err = m.View(viewer.ID, viewer.Secret)
		requireErrIs(t, err, errViewerInvalid, "View returned a frame generated after the joiner was revoked")
	})

	t.Run("stored push contact cleared", func(t *testing.T) {
		t.Run("before issuance", func(t *testing.T) {
			w := newStoredPushWorld(t)
			clearOwnerContact(t, w)
			if u, err := w.m.IssueAgent(testService, w.attemptID, w.starter.ID); !errors.Is(err, errTicketInvalid) || u != "" {
				t.Fatal("IssueAgent issued a stored-push ticket after the contact was cleared")
			}
		})

		t.Run("before redemption", func(t *testing.T) {
			w := newStoredPushWorld(t)
			ticket := ticketOf(t, mustIssueAgent(t, w.m, testService, w.attemptID, w.starter.ID))
			clearOwnerContact(t, w)
			_, err := w.m.Redeem(ticket)
			requireErrIs(t, err, errTicketInvalid, "Redeem accepted a stored-push ticket after the contact was cleared")
		})

		t.Run("before viewing", func(t *testing.T) {
			w := newStoredPushWorld(t)
			view := w.broker.Login(testService)
			view.ControlCode = "0042"
			w.broker.SetLogin(testService, view)
			viewer := mustRedeem(t, w.m, ticketOf(t, mustIssueAgent(t, w.m, testService, w.attemptID, w.starter.ID)))
			clearOwnerContact(t, w)
			_, err := w.m.View(viewer.ID, viewer.Secret)
			requireErrIs(t, err, errViewerInvalid, "View returned a comparison code after the contact was cleared")
		})
	})

	t.Run("stored push revision changed", func(t *testing.T) {
		t.Run("before issuance after phone edit", func(t *testing.T) {
			w := newStoredPushWorld(t)
			mustIssueAgent(t, w.m, testService, w.attemptID, w.starter.ID)
			editOwnerContactPhone(t, w)
			if u, err := w.m.IssueAgent(testService, w.attemptID, w.starter.ID); !errors.Is(err, errTicketInvalid) || u != "" {
				t.Fatal("IssueAgent issued a fresh stored-push ticket after the contact revision changed")
			}
		})

		t.Run("before redemption", func(t *testing.T) {
			w := newStoredPushWorld(t)
			ticket := ticketOf(t, mustIssueAgent(t, w.m, testService, w.attemptID, w.starter.ID))
			editOwnerContactPhone(t, w)
			_, err := w.m.Redeem(ticket)
			requireErrIs(t, err, errTicketInvalid, "Redeem accepted a stored-push ticket after the contact revision changed")
		})

		t.Run("before viewing", func(t *testing.T) {
			w := newStoredPushWorld(t)
			viewer := mustRedeem(t, w.m, ticketOf(t, mustIssueAgent(t, w.m, testService, w.attemptID, w.starter.ID)))
			editOwnerContactPhone(t, w)
			_, err := w.m.View(viewer.ID, viewer.Secret)
			requireErrIs(t, err, errViewerInvalid, "View returned a frame after the contact revision changed")
		})
	})

	t.Run("revoked joiner capacity reclaimed", func(t *testing.T) {
		w := newAgentWorld(t)
		for i := 0; i < 16; i++ {
			mustIssueAgent(t, w.m, testService, w.attemptID, w.joiner.ID)
		}
		if u, err := w.m.IssueAgent(testService, w.attemptID, w.starter.ID); !errors.Is(err, errLimit) || u != "" {
			t.Fatal("IssueAgent was not at the per-attempt bound before the joiner was revoked")
		}
		if err := w.st.RevokeToken(w.joiner.ID, w.clock.Now().Unix(), nil); err != nil {
			t.Fatal("RevokeToken failed")
		}
		url := mustIssueAgent(t, w.m, testService, w.attemptID, w.starter.ID)
		viewer := mustRedeem(t, w.m, ticketOf(t, url))
		if _, err := w.m.View(viewer.ID, viewer.Secret); err != nil {
			t.Fatal("the starter's reclaimed ticket did not yield a working viewer")
		}
	})
}

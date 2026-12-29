package tara

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
	"github.com/EmpiresHQ/tara-broker/testutil/storetest"
)

const lockedOwnerCode = "60001019906"

func seedCoreSession(t *testing.T, p *fakeportal.Portal, st *store.Store, service string, expiresAt time.Time) (string, store.Session) {
	t.Helper()
	p.AddPerson(lockedOwnerCode, runPrincipalName)
	value := p.NewSession(lockedOwnerCode)
	now := p.Clock.Now()
	if err := st.SetServiceEnabled(service, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled %s: %v", service, err)
	}
	sess := store.Session{
		Service: service, UserAgent: DefaultUserAgent,
		Cookies: []store.Cookie{{
			Name: "__Host-SESSION", Value: value, Domain: "portal.test",
			HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
			Expires: expiresAt.Add(time.Hour).Unix(),
		}},
		ExpiresAt: expiresAt.Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
		Binding: "govsso", AuthAt: now.Unix(),
		LandingValue: "SYNTHETIC-LANDING-" + service, LandingOrigin: "https://portal.example",
	}
	if err := st.SaveLogin(store.Principal{ID: lockedOwnerCode, Name: runPrincipalName}, sess); err != nil {
		t.Fatalf("SaveLogin %s: %v", service, err)
	}
	return value, sess
}

func openLockedCore(t *testing.T, st *store.Store, p *fakeportal.Portal, defs ...Service) (*Core, *atomic.Bool) {
	t.Helper()
	var locked atomic.Bool
	locked.Store(true)
	opts := testCoreOptions(st, p, defs...)
	if policies := testLoginPoliciesFor(defs...); policies != nil {
		opts.Policies = policies
	}
	opts.Locked = locked.Load
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(c.Close)
	return c, &locked
}

// TestLockedCoreStartKeepsRowsAndUnlockRestores checks that a locked start
// leaves every stored row untouched, uses no session and refuses new logins;
// unlocking restores and checks the stored sessions once.
func TestLockedCoreStartKeepsRowsAndUnlockRestores(t *testing.T) {
	p := fakeportal.New(t)
	p.SetTTL(3 * time.Hour)
	dir := filepath.Join(t.TempDir(), "state")
	seedStore := storetest.Open(t, dir)
	expires := p.Clock.Now().Add(time.Hour)
	value, _ := seedCoreSession(t, p, seedStore, runService, expires)
	if err := seedStore.SetCardState(runService, store.CardState{Owner: lockedOwnerCode, State: "enrolled"}); err != nil {
		t.Fatalf("SetCardState: %v", err)
	}
	if err := seedStore.Close(); err != nil {
		t.Fatalf("closing seeded store: %v", err)
	}

	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open locked: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	c, locked := openLockedCore(t, st, p, newTestService(p))
	p.ResetRequests()

	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status while locked: %v", err)
	}
	if status.State != StateNotConnected {
		t.Fatalf("enabled service while locked is %q, want %q", status.State, StateNotConnected)
	}
	if status.CardEligible {
		t.Fatal("a locked start reported an automatic card attempt as eligible")
	}
	if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginSmartIDQR}); err == nil ||
		CodeOf(err) != CodeNotConnected || !contains(err.Error(), store.LockedMessage) {
		t.Fatalf("BeginLogin while locked = %v, want locked message", err)
	}
	if _, _, err := c.Run(context.Background(), runService, "", RunHooks{}, func(context.Context, *Op) (any, error) {
		return nil, nil
	}); err == nil || CodeOf(err) != CodeNotConnected || !contains(err.Error(), store.LockedMessage) {
		t.Fatalf("Run while locked = %v, want locked message", err)
	}
	if _, err := c.CheckStoredSession(context.Background(), runService); err == nil ||
		!contains(err.Error(), store.LockedMessage) {
		t.Fatalf("CheckStoredSession while locked = %v, want locked message", err)
	}
	if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrKeyLocked) {
		t.Fatalf("LoadSession while locked = %v, want ErrKeyLocked", err)
	}
	p.Clock.Advance(56 * time.Minute)
	if got := len(p.Requests()); got != 0 {
		t.Fatalf("locked start sent %d portal request(s), want none", got)
	}
	if status, err := c.Status(runService); err != nil || status.State != StateNotConnected || status.Reason == "expired" {
		t.Fatalf("session expired into %q reason %q while locked", status.State, status.Reason)
	}

	storetest.Unlock(t, st)
	if err := c.RestoreSessions(); err != nil {
		t.Fatalf("RestoreSessions: %v", err)
	}
	locked.Store(false)
	c.Wake()
	fakeportal.Eventually(t, func() bool {
		st, err := c.Status(runService)
		return err == nil && st.State == StateConnected
	})
	if got := livenessCount(p); got != 1 {
		t.Fatalf("unlock and restore checked the portal %d time(s), want once", got)
	}
	if got := p.Subject(value); got != lockedOwnerCode {
		t.Fatal("restored session did not use the stored cookie")
	}
	row, err := st.LoadSession(runService)
	if err != nil || row.LandingValue != "SYNTHETIC-LANDING-"+runService {
		t.Fatalf("LoadSession after unlock: %v", err)
	}
	card, err := st.CardState(runService)
	if err != nil || card.State != "enrolled" || card.Owner != lockedOwnerCode {
		t.Fatalf("unlock changed the card state to %+v, %v", card, err)
	}

	// A second unlock step run must not check the session again.
	if err := c.RestoreSessions(); err != nil {
		t.Fatalf("second RestoreSessions: %v", err)
	}
	if got := livenessCount(p); got != 1 {
		t.Fatalf("a second RestoreSessions checked the portal again: %d checks", got)
	}
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// TestLockedCoreSessionExpiringWhileLocked checks that a session whose time
// ran out while locked is reported as expired and removed only after unlock.
func TestLockedCoreSessionExpiringWhileLocked(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	seedStore := storetest.Open(t, dir)
	seedCoreSession(t, p, seedStore, runService, p.Clock.Now().Add(time.Minute))
	if err := seedStore.Close(); err != nil {
		t.Fatalf("closing seeded store: %v", err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open locked: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	c, locked := openLockedCore(t, st, p, newTestService(p))
	p.ResetRequests()
	p.Clock.Advance(10 * time.Minute)
	if got := len(p.Requests()); got != 0 {
		t.Fatalf("locked core sent %d portal request(s), want none", got)
	}
	storetest.Unlock(t, st)
	if err := c.RestoreSessions(); err != nil {
		t.Fatalf("RestoreSessions: %v", err)
	}
	locked.Store(false)
	c.Wake()
	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status after unlock: %v", err)
	}
	if status.State != StateNotConnected || status.Reason != "expired" {
		t.Fatalf("expired-while-locked session is %q reason %q, want expired", status.State, status.Reason)
	}
	if got := len(p.Requests()); got != 0 {
		t.Fatalf("expired stored session was checked at the portal after unlock: %d request(s)", got)
	}
	if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expired session row survived unlock: %v", err)
	}
}

// TestLockedStartKeepsMismatchedOwnerAndRefusesDisable checks a locked start
// does not suspend an enrolled owner that differs from the stored principal,
// and a locked Disable request is refused without touching the stored row.
func TestLockedStartKeepsMismatchedOwnerAndRefusesDisable(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	seedStore := storetest.Open(t, dir)
	now := p.Clock.Now()
	const otherPrincipal = "51203011234"
	if err := seedStore.SetServiceEnabled(runService, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	if err := seedStore.SaveLogin(store.Principal{ID: otherPrincipal, Name: "Other Person"}, store.Session{
		Service: runService, UserAgent: DefaultUserAgent,
		Cookies: []store.Cookie{{
			Name: "__Host-SESSION", Value: "synthetic-owner-check", Domain: "portal.test",
			HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
			Expires: now.Add(2 * time.Hour).Unix(),
		}},
		ExpiresAt: now.Add(time.Hour).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
		Binding: "govsso",
	}); err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	if err := seedStore.SetCardState(runService, store.CardState{Owner: lockedOwnerCode, State: "enrolled"}); err != nil {
		t.Fatalf("SetCardState: %v", err)
	}
	if err := seedStore.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open locked: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	c, _ := openLockedCore(t, st, p, newTestService(p))
	card, err := st.CardState(runService)
	if err != nil || card.State != "enrolled" || card.Owner != lockedOwnerCode {
		t.Fatalf("locked start changed card state to %+v, %v", card, err)
	}
	if err := c.Disable(runService, "admin"); err == nil || CodeOf(err) != CodeNotConnected ||
		!contains(err.Error(), store.LockedMessage) {
		t.Fatalf("Disable while locked = %v, want locked refusal", err)
	}
	card, err = st.CardState(runService)
	if err != nil || card.State != "enrolled" || card.Owner != lockedOwnerCode {
		t.Fatalf("refused locked Disable changed card state to %+v, %v", card, err)
	}
	storetest.Unlock(t, st)
	row, err := st.LoadSession(runService)
	if err != nil || len(row.Cookies) != 1 || row.Cookies[0].Value != "synthetic-owner-check" {
		t.Fatalf("locked start or refused Disable removed/changed the stored row: %v", err)
	}
	if card, err = st.CardState(runService); err != nil || card.State != "enrolled" || card.Owner != lockedOwnerCode {
		t.Fatalf("card state after unlock check = %+v, %v", card, err)
	}
}

// seedDamagedEnrolledStore seeds an enrolled owner with an undecryptable
// session row and returns the reopened store.
func seedDamagedEnrolledStore(t *testing.T, p *fakeportal.Portal, dir string) *store.Store {
	t.Helper()
	seedStore := storetest.Open(t, dir)
	now := p.Clock.Now()
	if err := seedStore.SetServiceEnabled(runService, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	if err := seedStore.SaveLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, store.Session{
		Service: runService, UserAgent: DefaultUserAgent, Cookies: []store.Cookie{},
		ExpiresAt: now.Add(2 * time.Hour).Unix(), RefreshedAt: now.Unix(),
		CreatedAt: now.Add(-time.Hour).Unix(), Binding: "govsso", AuthAt: now.Add(-time.Hour).Unix(),
		LoginPerson: true, EnrollCard: true,
	}); err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	if err := seedStore.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	raw, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("raw open: %v", err)
	}
	if _, err := raw.Exec(`UPDATE sessions SET cookies = 'tbenc:v1:damaged' WHERE service = ?`, runService); err != nil {
		raw.Close()
		t.Fatalf("damaging session: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("raw close: %v", err)
	}
	return storetest.Open(t, dir)
}

// TestCardStopsPreserveUndecryptableSession covers cancellation, terminal
// owner card failure and assistant card failure with an enrolled service: the
// card stop is recorded while the original undecryptable ciphertext survives,
// and only a successful login replaces it.
func TestCardStopsPreserveUndecryptableSession(t *testing.T) {
	t.Run("owner cancellation keeps row until new login", func(t *testing.T) {
		p, base := cardPortal(t)
		dir := filepath.Join(t.TempDir(), "state")
		st := seedDamagedEnrolledStore(t, p, dir)
		c := newCardCoreWith(t, st, p, base, func(o *Options) {
			o.Card = base
			o.CardServices = []string{runService}
		})
		id, err := c.BeginLogin(runService, LoginOptions{Method: LoginSmartIDQR})
		if err != nil || id == "" {
			t.Fatalf("BeginLogin: %v", err)
		}
		if !c.CancelAttempt(runService, id) {
			t.Fatal("CancelAttempt did not cancel the active attempt")
		}
		expectCardState(t, "after cancel", cardStateOf(t, st, runService),
			registryOwnerCode, "suspended", "cancelled")
		if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrSecretUnreadable) {
			t.Fatalf("cancel removed or changed the undecryptable row: %v", err)
		}

		p.ResetRequests()
		if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginSmartIDQR}); err != nil {
			t.Fatalf("successful BeginLogin: %v", err)
		}
		p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
		p.LoginAs(registryOwnerCode)
		p.Confirm()
		p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginIsOver(loginOf(c).State) })
		if view := loginOf(c); view.State != loginStateDone {
			t.Fatalf("replacement login ended in %q with error %q", view.State, view.Error)
		}
		row, err := st.LoadSession(runService)
		if err != nil || len(row.Cookies) == 0 {
			t.Fatalf("successful login did not replace the old row: %v", err)
		}
	})

	t.Run("terminal owner card failure keeps row", func(t *testing.T) {
		p, base := cardPortal(t)
		signer := &codedCardSigner{testCardSigner: base}
		signer.setFail("wrong_pin")
		dir := filepath.Join(t.TempDir(), "state")
		st := seedDamagedEnrolledStore(t, p, dir)
		c := newCardCoreWith(t, st, p, signer, func(o *Options) {
			o.Card = signer
			o.CardServices = []string{runService}
		})
		if _, err := c.BeginLogin(runService, LoginOptions{Method: LoginIDCard}); err != nil {
			t.Fatalf("BeginLogin: %v", err)
		}
		if view := waitCardLoginOver(t, c); view.State != loginStateFailed {
			t.Fatalf("failed owner card login ended in %q, want failed", view.State)
		}
		expectCardState(t, "after owner card failure", cardStateOf(t, st, runService),
			registryOwnerCode, "suspended", "wrong_pin")
		if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrSecretUnreadable) {
			t.Fatalf("owner card failure removed or changed the undecryptable row: %v", err)
		}
	})

	t.Run("terminal assistant card failure keeps row", func(t *testing.T) {
		p, base := cardPortal(t)
		signer := &codedCardSigner{testCardSigner: base}
		signer.setFail("wrong_pin")
		dir := filepath.Join(t.TempDir(), "state")
		st := seedDamagedEnrolledStore(t, p, dir)
		now := p.Clock.Now().Unix()
		tok, err := st.CreateTokenWithAccess(cardToolAgentLabel, HashAgentToken("tb_card_assistant_tool"), store.Access{
			Grants: []store.Grant{{Service: runService, PrincipalID: registryOwnerCode, ActorID: registryOwnerCode}},
		}, now, nil)
		if err != nil {
			t.Fatalf("CreateTokenWithAccess: %v", err)
		}
		c := newCardCoreWith(t, st, p, signer, func(o *Options) {
			o.Card = signer
			o.CardServices = []string{runService}
		})
		if _, err := c.BeginLogin(runService, LoginOptions{
			Method: LoginIDCard, Source: AgentCard,
			TokenID: tok.ID, ExpectedPrincipal: registryOwnerCode,
		}); err != nil {
			t.Fatalf("BeginLogin assistant card: %v", err)
		}
		if view := waitCardLoginOver(t, c); view.State != loginStateFailed {
			t.Fatalf("failed assistant card login ended in %q, want failed", view.State)
		}
		expectCardState(t, "after assistant card failure", cardStateOf(t, st, runService),
			registryOwnerCode, "suspended", "wrong_pin")
		if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrSecretUnreadable) {
			t.Fatalf("assistant card failure removed or changed the undecryptable row: %v", err)
		}
	})
}

// TestRestoreSessionsRetriesAfterFailedStep checks a failed unlock restore
// leaves the service waiting, succeeds on the next unlock, and checks the
// portal once after success.
func TestRestoreSessionsRetriesAfterFailedStep(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	seedStore := storetest.Open(t, dir)
	p.AddPerson(lockedOwnerCode, runPrincipalName)
	now := p.Clock.Now()
	if err := seedStore.SetServiceEnabled(runService, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	value := p.NewSession(lockedOwnerCode)
	sess := store.Session{
		Service: runService, UserAgent: DefaultUserAgent,
		Cookies: []store.Cookie{{
			Name: "__Host-SESSION", Value: value, Domain: "portal.test",
			HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
			Expires: now.Add(2 * time.Hour).Unix(),
		}},
		ExpiresAt: now.Add(time.Hour).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
		Binding: "govsso", AuthAt: now.Unix(), LoginPerson: true,
	}
	if err := seedStore.SaveLogin(store.Principal{ID: lockedOwnerCode, Name: runPrincipalName}, sess); err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	if err := seedStore.Close(); err != nil {
		t.Fatalf("closing seeded store: %v", err)
	}
	raw, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("raw open: %v", err)
	}
	if _, err := raw.Exec(`CREATE TRIGGER block_first_restore BEFORE UPDATE ON grant_scope
		WHEN (SELECT favorite FROM services WHERE name = 'test') = 0
		BEGIN SELECT RAISE(ABORT, 'synthetic restore failure'); END`); err != nil {
		raw.Close()
		t.Fatalf("creating restore failure trigger: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("raw close: %v", err)
	}

	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open locked: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	c, locked := openLockedCore(t, st, p, newTestService(p))
	storetest.Unlock(t, st)
	if err := c.RestoreSessions(); err == nil {
		t.Fatal("RestoreSessions succeeded while its readiness reset write failed")
	}
	status, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status after failed restore: %v", err)
	}
	if status.State != StateNotConnected {
		t.Fatalf("failed restore left service in state %q, want %q", status.State, StateNotConnected)
	}
	if got := len(p.Requests()); got != 0 {
		t.Fatalf("failed restore sent %d portal request(s), want none", got)
	}
	if _, err := st.LoadSession(runService); err != nil {
		t.Fatalf("failed restore removed the stored session: %v", err)
	}

	// Make the readiness reset succeed and retry the same restore call.
	if err := st.ToggleServiceFavorite(runService, p.Clock.Now().Unix()); err != nil {
		t.Fatalf("ToggleServiceFavorite: %v", err)
	}
	if err := c.RestoreSessions(); err != nil {
		t.Fatalf("retried RestoreSessions: %v", err)
	}
	locked.Store(false)
	c.Wake()
	fakeportal.Eventually(t, func() bool {
		s, err := c.Status(runService)
		return err == nil && s.State == StateConnected
	})
	if got := livenessCount(p); got != 1 {
		t.Fatalf("retried restore checked the portal %d time(s), want once", got)
	}
	if err := c.RestoreSessions(); err != nil {
		t.Fatalf("second RestoreSessions after success: %v", err)
	}
	if got := livenessCount(p); got != 1 {
		t.Fatalf("restore after success checked the portal again: %d checks", got)
	}
	if got := p.Subject(value); got != lockedOwnerCode {
		t.Fatal("retried restoration used the wrong stored cookie")
	}
}

// TestDamagedSessionBesideHealthyPortal checks one undecryptable row keeps its
// row and card state, does not suspend or delete, and does not stop a healthy
// portal from starting.
func TestDamagedSessionBesideHealthyPortal(t *testing.T) {
	healthyPortal := fakeportal.New(t)
	badPortal := fakeportal.New(t)
	badPortal.URL = "https://second.test"
	dir := filepath.Join(t.TempDir(), "state")
	seedStore := storetest.Open(t, dir)
	expires := healthyPortal.Clock.Now().Add(time.Hour)
	seedCoreSession(t, healthyPortal, seedStore, runService, expires)
	seedCoreSession(t, badPortal, seedStore, "second", expires)
	if err := seedStore.Close(); err != nil {
		t.Fatalf("closing seeded store: %v", err)
	}
	// Replace the second row's cookies with a damaged value and force its
	// card state eligible so a silent attempt would be possible if the status
	// still reported it eligible.
	raw, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("raw open: %v", err)
	}
	if _, err := raw.Exec(`UPDATE sessions SET cookies = 'tbenc:v1:damaged' WHERE service = 'second'`); err != nil {
		raw.Close()
		t.Fatalf("damaging second session: %v", err)
	}
	if _, err := raw.Exec(`UPDATE services SET card_state = 'eligible', card_owner = ? WHERE name = 'second'`, lockedOwnerCode); err != nil {
		raw.Close()
		t.Fatalf("marking second eligible: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("raw close: %v", err)
	}

	st := storetest.Open(t, dir)
	t.Cleanup(func() { _ = st.Close() })
	defs := []Service{
		newTestService(healthyPortal),
		namedService{testService: newTestService(badPortal), name: "second"},
	}
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL != nil && r.URL.Hostname() == "second.test" {
			return badPortal.Transport().RoundTrip(r)
		}
		return healthyPortal.Transport().RoundTrip(r)
	})
	c, err := New(func() Options {
		o := testCoreOptions(st, healthyPortal, defs...)
		o.Policies = testLoginPoliciesFor(defs...)
		o.Transport = transport
		return o
	}())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start with one damaged session beside a healthy portal failed: %v", err)
	}
	t.Cleanup(c.Close)
	fakeportal.Eventually(t, func() bool {
		s, err := c.Status(runService)
		return err == nil && s.State == StateConnected
	})
	if got := livenessCount(healthyPortal); got != 1 {
		t.Fatalf("healthy portal session checks = %d, want 1", got)
	}
	if got := len(badPortal.Requests()); got != 0 {
		t.Fatalf("damaged session sent %d request(s) to its portal during recovery", got)
	}
	bad, err := c.Status("second")
	if err != nil {
		t.Fatalf("Status second: %v", err)
	}
	if bad.State != StateNotConnected || bad.Reason != "unreadable" {
		t.Fatalf("damaged session is state %q reason %q, want not connected unreadable", bad.State, bad.Reason)
	}
	if bad.CardEligible {
		t.Fatal("an undecryptable row counts as card eligible")
	}
	if _, err := st.LoadSession("second"); !errors.Is(err, store.ErrSecretUnreadable) || errors.Is(err, store.ErrCorrupt) {
		t.Fatalf("damaged row LoadSession = %v, want ErrSecretUnreadable", err)
	}
	card, err := st.CardState("second")
	if err != nil || card.State != "eligible" || card.Owner != lockedOwnerCode {
		t.Fatalf("recovery changed the enrolled card state: %+v, %v", card, err)
	}
	before := len(badPortal.Requests())
	live, err := c.CheckStoredSession(context.Background(), "second")
	if err != nil || live {
		t.Fatalf("CheckStoredSession on undecryptable row = %v, %v; want false, nil", live, err)
	}
	if got := len(badPortal.Requests()); got != before {
		t.Fatalf("CheckStoredSession on undecryptable row sent %d request(s) to its portal", got-before)
	}
	if got := len(badPortal.Requests()); got != 0 {
		t.Fatalf("damaged session sent %d request(s) to its portal", got)
	}
	if _, err := st.LoadSession("second"); !errors.Is(err, store.ErrSecretUnreadable) {
		t.Fatalf("CheckStoredSession deleted or changed the damaged row: %v", err)
	}
}

// TestFailedLoginKeepsUndecryptableRowAndNewLoginReplacesIt checks that a
// failed new login removes nothing, and a successful one replaces the row.
func TestFailedLoginKeepsUndecryptableRowAndNewLoginReplacesIt(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	seedStore := storetest.Open(t, dir)
	seedCoreSession(t, p, seedStore, runService, p.Clock.Now().Add(time.Hour))
	if err := seedStore.Close(); err != nil {
		t.Fatalf("closing seeded store: %v", err)
	}
	raw, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("raw open: %v", err)
	}
	if _, err := raw.Exec(`UPDATE sessions SET cookies = 'tbenc:v1:damaged' WHERE service = ?`, runService); err != nil {
		raw.Close()
		t.Fatalf("damaging session: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("raw close: %v", err)
	}
	st := storetest.Open(t, dir)
	t.Cleanup(func() { _ = st.Close() })
	def := newTestService(p)
	c := newTestCore(t, st, p, def)
	status, err := c.Status(runService)
	if err != nil || status.State != StateNotConnected || status.Reason != "unreadable" {
		t.Fatalf("damaged row status = %q reason %q, want unreadable", status.State, status.Reason)
	}

	// A failed login leaves the old row untouched.
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodGet, "/auth/init")
	p.FailLogin("scripted failure")
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool { return loginOf(c).State == "failed" })
	if _, err := st.LoadSession(runService); !errors.Is(err, store.ErrSecretUnreadable) {
		t.Fatalf("failed login removed or replaced the old row: %v", err)
	}

	// A successful new login replaces it.
	p.ResetRequests()
	beginTestLogin(t, c)
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.LoginAs(lockedOwnerCode)
	p.Confirm()
	p.Clock.AdvanceUntil(t, LoginPoll, func() bool {
		v := loginOf(c)
		return v.State == "done"
	})
	if view := loginOf(c); view.State != "done" {
		t.Fatalf("successful login ended in %q with error %q", view.State, view.Error)
	}
	row, err := st.LoadSession(runService)
	if err != nil || len(row.Cookies) != 1 || row.Cookies[0].Value == "" {
		t.Fatalf("successful login did not replace the damaged row: %v", err)
	}
}

// TestSessionsAfterNewKey checks old-key rows survive an explicit new key as
// undecryptable rows, beside a portal that logs in with the new key.
func TestSessionsAfterNewKey(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	seedStore := storetest.Open(t, dir)
	expires := p.Clock.Now().Add(time.Hour)
	seedCoreSession(t, p, seedStore, runService, expires)
	seedCoreSession(t, p, seedStore, "second", expires)
	if err := seedStore.Close(); err != nil {
		t.Fatalf("closing seeded store: %v", err)
	}
	st := storetest.Open(t, dir)
	k := storetest.Unlock(t, st)
	if err := k.CreateNewKey(storetest.TestPassword); err != nil {
		t.Fatalf("CreateNewKey: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("closing new-key store: %v", err)
	}

	st2 := storetest.Open(t, dir)
	defs := []Service{
		newTestService(p),
		namedService{testService: newTestService(p), name: "second"},
	}
	opts := testCoreOptions(st2, p, defs...)
	opts.Policies = testLoginPoliciesFor(defs...)
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New after new key: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start after new key: %v", err)
	}
	for _, svc := range []string{runService, "second"} {
		status, err := c.Status(svc)
		if err != nil || status.State != StateNotConnected || status.Reason != "unreadable" {
			t.Fatalf("%s after new key = %q reason %q, want unreadable", svc, status.State, status.Reason)
		}
		if _, err := st2.LoadSession(svc); !errors.Is(err, store.ErrSecretUnreadable) {
			t.Fatalf("%s old-key row was deleted or changed: %v", svc, err)
		}
	}
	c.Close()
	if err := st2.Close(); err != nil {
		t.Fatalf("closing st2: %v", err)
	}

	// A successful new login with the new key replaces the row; the second
	// old-key row stays until its own replacement.
	st3 := storetest.Open(t, dir)
	t.Cleanup(func() { _ = st3.Close() })
	value, _ := seedCoreSession(t, p, st3, runService, expires)
	if _, err := st3.LoadSession("second"); !errors.Is(err, store.ErrSecretUnreadable) {
		t.Fatalf("second old-key row changed before its replacement: %v", err)
	}
	opts3 := testCoreOptions(st3, p, defs...)
	opts3.Policies = testLoginPoliciesFor(defs...)
	c3, err := New(opts3)
	if err != nil {
		t.Fatalf("New with replacement login: %v", err)
	}
	if err := c3.Start(); err != nil {
		t.Fatalf("Start with replacement login: %v", err)
	}
	t.Cleanup(c3.Close)
	fakeportal.Eventually(t, func() bool {
		st, err := c3.Status(runService)
		return err == nil && st.State == StateConnected
	})
	if got := p.Subject(value); got != lockedOwnerCode {
		t.Fatal("replacement session did not use the new stored cookie")
	}
	if _, err := st3.LoadSession("second"); !errors.Is(err, store.ErrSecretUnreadable) {
		t.Fatalf("second old-key row did not stay: %v", err)
	}
}

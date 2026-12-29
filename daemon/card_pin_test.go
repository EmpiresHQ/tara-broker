package daemon

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/services/health"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

type cardPINFixture struct {
	p          *fakeportal.Portal
	dir        string
	st         *store.Store
	keys       *store.Keyring
	signer     *cardSigner
	core       *tara.Core
	helperCall string
	logs       *syncLogBuffer
}

func newCardPINFixtureWithConfig(t *testing.T, mode, storedPIN string, seed func(*store.Store, time.Time)) *cardPINFixture {
	t.Helper()
	_, certDER, keyDER := newCardLoopTestKey(t)
	p := fakeportal.New(t)
	p.TARAURL = "https://tara.ria.ee"
	p.AddPerson(cardLoopPersonCode, cardLoopPersonName)
	p.SetCard(cardLoopPersonCode, certDER)

	dir := filepath.Join(t.TempDir(), "state")
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	at := p.Clock.Now().Unix()
	if _, err := st.AdminHash(); errors.Is(err, store.ErrNotFound) {
		if _, err := st.InitAdminHashWithKey(e2eAdminHash, e2eAdminPassword, 1000, at, nil); err != nil {
			t.Fatalf("InitAdminHashWithKey: %v", err)
		}
	}
	seedKeys := store.NewKeyring(st, p.Clock.Now, 1000, func(_, pw string) bool { return pw == e2eAdminPassword })
	if res := seedKeys.Unlock(e2eAdminPassword); res.Status != store.UnlockUnlocked {
		t.Fatalf("unlocking the fixture keyring before seeding = %q", res.Status)
	}
	if err := st.TakeoverSessions(); err != nil {
		t.Fatalf("session takeover before seeding: %v", err)
	}
	if seed != nil {
		seed(st, p.Clock.Now())
	}
	keys := store.NewKeyring(st, p.Clock.Now, 1000, func(_, pw string) bool { return pw == e2eAdminPassword })
	if res := keys.Unlock(e2eAdminPassword); res.Status != store.UnlockUnlocked {
		t.Fatalf("unlocking the fixture keyring = %q", res.Status)
	}
	if storedPIN != "" {
		cipher, err := keys.EncryptCardPIN([]byte(storedPIN))
		if err != nil {
			t.Fatalf("EncryptCardPIN: %v", err)
		}
		if err := st.SetCardPIN(cipher, at); err != nil {
			t.Fatalf("SetCardPIN: %v", err)
		}
	}
	helperCall := writeFakeCardHelperConfig(t, dir, mode, certDER, keyDER)
	helper := fakeCardHelperPath(t)
	signer, err := newCardSigner(helper, dir, st, keys, p.Clock.Now)
	if err != nil {
		t.Fatalf("newCardSigner: %v", err)
	}
	var logs syncLogBuffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	svc := health.New(health.Options{Origin: p.URL})
	policies := map[string]tara.Policy{"health": svc.Manifest().Policy}
	core, err := tara.New(tara.Options{
		Store:             st,
		Services:          []tara.Service{svc},
		Policies:          policies,
		Clock:             p.Clock,
		Transport:         p.Transport(),
		TARABase:          p.TARAURL,
		GovSSOHost:        "govsso.test",
		AllowInsecureHTTP: true,
		Card:              signer,
		CardServices:      []string{"health"},
		Logger:            logger,
	})
	if err != nil {
		t.Fatalf("tara.New: %v", err)
	}
	if err := core.Start(); err != nil {
		t.Fatalf("core.Start: %v", err)
	}
	t.Cleanup(core.Close)
	if err := core.Enable("health", "admin"); err != nil {
		t.Fatalf("core.Enable: %v", err)
	}
	return &cardPINFixture{
		p: p, dir: dir, st: st, keys: keys, signer: signer, core: core,
		helperCall: helperCall, logs: &logs,
	}
}

func newCardPINFixture(t *testing.T, mode, storedPIN string) *cardPINFixture {
	t.Helper()
	return newCardPINFixtureWithConfig(t, mode, storedPIN, nil)
}

func waitLoginOver(t *testing.T, c *tara.Core) tara.LoginView {
	t.Helper()
	var view tara.LoginView
	waitCardCondition(t, func() bool {
		view = c.Login("health")
		return view.State == "done" || view.State == "failed"
	})
	return view
}

func assertStoredPIN(t *testing.T, st *store.Store, keys *store.Keyring, want string) {
	t.Helper()
	cipher, present, err := st.CardPIN()
	if err != nil || !present {
		t.Fatalf("stored PIN present=%v err=%v; want present", present, err)
	}
	if strings.Contains(cipher, want) {
		t.Fatal("the stored ciphertext carries the plain PIN")
	}
	plain, err := keys.DecryptCardPIN(cipher)
	if err != nil || string(plain) != want {
		t.Fatalf("stored PIN does not decrypt to the entered PIN: %v", err)
	}
}

func TestCardPINStoredOnlyAfterOwnerSuccess(t *testing.T) {
	const oldPIN = "135790"
	const newPIN = "246810"

	t.Run("success stores the entered PIN and replaces an earlier one", func(t *testing.T) {
		fx := newCardPINFixture(t, "success", oldPIN)
		before, present, err := fx.st.CardPIN()
		if err != nil || !present {
			t.Fatalf("reading seeded PIN: present=%v err=%v", present, err)
		}
		if _, err := fx.core.BeginLogin("health", tara.LoginOptions{Method: tara.LoginIDCard, CardPIN: newPIN}); err != nil {
			t.Fatalf("starting owner card login: %v", err)
		}
		view := waitLoginOver(t, fx.core)
		if view.State != "done" {
			t.Fatalf("owner card login state = %q, want done", view.State)
		}
		after, present, err := fx.st.CardPIN()
		if err != nil || !present {
			t.Fatalf("reading replaced PIN: present=%v err=%v", present, err)
		}
		if after == before {
			t.Fatal("a successful replacement left the old PIN ciphertext unchanged")
		}
		assertStoredPIN(t, fx.st, fx.keys, newPIN)
		fx.signer.outMu.Lock()
		outcomes := append([]cardSignOutcome(nil), fx.signer.outcomes...)
		fx.signer.outMu.Unlock()
		if len(outcomes) == 0 {
			t.Fatal("the signer recorded no outcome for the owner login")
		}
		for _, outcome := range outcomes {
			if outcome.attempt.PIN != "" {
				t.Fatal("the signer outcome log retained a plaintext PIN")
			}
		}
		if fakeCardHelperCallCount(fx.helperCall) != 1 {
			t.Fatal("the helper did not run once for the successful login")
		}
		logText := fx.logs.String()
		if strings.Contains(logText, oldPIN) || strings.Contains(logText, newPIN) {
			t.Fatal("a log line contains a PIN")
		}
		rows, err := fx.st.AuditList(0, 100)
		if err != nil {
			t.Fatalf("AuditList: %v", err)
		}
		for _, row := range rows {
			if strings.Contains(row.Outcome+row.Tool+row.RequestedActor+row.VerifiedActor, oldPIN) ||
				strings.Contains(row.Outcome+row.Tool+row.RequestedActor+row.VerifiedActor, newPIN) {
				t.Fatal("an audit row contains a PIN")
			}
		}
		// The database file holds no plain PIN.
		path := filepath.Join(fx.dir, "broker.db")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading database file: %v", err)
		}
		if bytes.Contains(data, []byte(oldPIN)) || bytes.Contains(data, []byte(newPIN)) {
			t.Fatal("the database file contains a plain PIN")
		}
	})

	t.Run("success with no stored PIN stores the entered one", func(t *testing.T) {
		fx := newCardPINFixture(t, "success", "")
		if _, _, err := fx.st.CardPIN(); err != nil {
			t.Fatalf("CardPIN before login: %v", err)
		}
		if _, err := fx.core.BeginLogin("health", tara.LoginOptions{Method: tara.LoginIDCard, CardPIN: oldPIN}); err != nil {
			t.Fatalf("starting owner card login: %v", err)
		}
		if view := waitLoginOver(t, fx.core); view.State != "done" {
			t.Fatalf("owner card login state = %q, want done", view.State)
		}
		assertStoredPIN(t, fx.st, fx.keys, oldPIN)
	})

	for _, tc := range []struct {
		name string
		run  func(t *testing.T, fx *cardPINFixture)
	}{
		{
			name: "failed login stores nothing and keeps the stored PIN",
			run: func(t *testing.T, fx *cardPINFixture) {
				fx.p.FailNext(http.MethodPost, "/auth/id/login", http.StatusBadRequest, "")
				if _, err := fx.core.BeginLogin("health", tara.LoginOptions{Method: tara.LoginIDCard, CardPIN: newPIN}); err != nil {
					t.Fatalf("starting owner card login: %v", err)
				}
				if view := waitLoginOver(t, fx.core); view.State != "failed" {
					t.Fatalf("login state = %q, want failed", view.State)
				}
			},
		},
		{
			name: "cancelled login stores nothing and keeps the stored PIN",
			run: func(t *testing.T, fx *cardPINFixture) {
				release := fx.p.Hold(http.MethodPost, "/auth/id/init")
				t.Cleanup(release)
				if _, err := fx.core.BeginLogin("health", tara.LoginOptions{Method: tara.LoginIDCard, CardPIN: newPIN}); err != nil {
					t.Fatalf("starting owner card login: %v", err)
				}
				fx.p.WaitRequest(t, http.MethodPost, "/auth/id/init")
				fx.core.CancelLogin("health")
			},
		},
		{
			name: "timed-out login stores nothing and keeps the stored PIN",
			run: func(t *testing.T, fx *cardPINFixture) {
				release := fx.p.Hold(http.MethodPost, "/auth/id/init")
				t.Cleanup(release)
				if _, err := fx.core.BeginLogin("health", tara.LoginOptions{Method: tara.LoginIDCard, CardPIN: newPIN}); err != nil {
					t.Fatalf("starting owner card login: %v", err)
				}
				fx.p.WaitRequest(t, http.MethodPost, "/auth/id/init")
				fx.p.Clock.Advance(tara.LoginTimeout + time.Second)
				waitCardCondition(t, func() bool {
					v := fx.core.Login("health")
					return v.State == "failed"
				})
				release()
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newCardPINFixture(t, "success", oldPIN)
			before, present, err := fx.st.CardPIN()
			if err != nil || !present {
				t.Fatalf("reading seeded PIN: present=%v err=%v", present, err)
			}
			tc.run(t, fx)
			after, present, err := fx.st.CardPIN()
			if err != nil || !present {
				t.Fatalf("reading stored PIN after failed login: present=%v err=%v", present, err)
			}
			if after != before {
				t.Fatal("a failed, cancelled or timed-out login changed the stored PIN")
			}
			assertStoredPIN(t, fx.st, fx.keys, oldPIN)
		})
	}
}

func TestCardPINWrongStoredDeletesItAndWrongCandidateKeepsRow(t *testing.T) {
	t.Run("wrong stored PIN is deleted", func(t *testing.T) {
		fx := newCardPINFixture(t, "wrong_pin", cardLoopPIN)
		if _, err := fx.core.BeginLogin("health", tara.LoginOptions{Method: tara.LoginIDCard}); err != nil {
			t.Fatalf("starting owner card login with the stored PIN: %v", err)
		}
		if view := waitLoginOver(t, fx.core); view.State != "failed" {
			t.Fatalf("wrong stored PIN login state = %q, want failed", view.State)
		}
		if _, present, err := fx.st.CardPIN(); err != nil || present {
			t.Fatalf("a wrong stored PIN left the PIN row: present=%v err=%v", present, err)
		}
		if _, err := os.Stat(filepath.Join(fx.dir, "card.lock")); err != nil {
			t.Fatal("a wrong stored PIN did not leave the durable card lock")
		}
	})

	t.Run("wrong candidate over a good row keeps the good row", func(t *testing.T) {
		fx := newCardPINFixture(t, "wrong_pin", cardLoopPIN)
		before, _, _ := fx.st.CardPIN()
		if _, err := fx.core.BeginLogin("health", tara.LoginOptions{Method: tara.LoginIDCard, CardPIN: "999999"}); err != nil {
			t.Fatalf("starting owner card login with a wrong candidate: %v", err)
		}
		if view := waitLoginOver(t, fx.core); view.State != "failed" {
			t.Fatalf("wrong candidate login state = %q, want failed", view.State)
		}
		after, present, err := fx.st.CardPIN()
		if err != nil || !present || after != before {
			t.Fatalf("a wrong replacement changed the good row: present=%v changed=%v err=%v", present, after != before, err)
		}
		if _, err := os.Stat(filepath.Join(fx.dir, "card.lock")); err != nil {
			t.Fatal("a wrong replacement did not leave the durable card lock")
		}
	})

	t.Run("wrong candidate over an unreadable row keeps the row", func(t *testing.T) {
		fx := newCardPINFixture(t, "wrong_pin", "")
		damaged := "tbenc:v1:AAAA"
		if err := fx.st.SetCardPIN(damaged, fx.p.Clock.Now().Unix()); err != nil {
			t.Fatalf("seeding damaged row: %v", err)
		}
		if _, err := fx.core.BeginLogin("health", tara.LoginOptions{Method: tara.LoginIDCard, CardPIN: "999999"}); err != nil {
			t.Fatalf("starting owner card login with a wrong candidate: %v", err)
		}
		if view := waitLoginOver(t, fx.core); view.State != "failed" {
			t.Fatalf("wrong candidate login state = %q, want failed", view.State)
		}
		after, present, err := fx.st.CardPIN()
		if err != nil || !present || after != damaged {
			t.Fatalf("a wrong replacement changed the unreadable row: present=%v err=%v", present, err)
		}
		if _, err := os.Stat(filepath.Join(fx.dir, "card.lock")); err != nil {
			t.Fatal("a wrong replacement over an unreadable row did not leave the card lock")
		}
	})
}

func TestCardPINUnreadableRowStopsWithoutCardAndOldFileIgnored(t *testing.T) {
	t.Run("damaged row stops without touching the card and replaces after success", func(t *testing.T) {
		fx := newCardPINFixture(t, "success", "")
		damaged := "tbenc:v1:AAAA"
		if err := fx.st.SetCardPIN(damaged, fx.p.Clock.Now().Unix()); err != nil {
			t.Fatalf("seeding damaged row: %v", err)
		}
		if err := os.WriteFile(filepath.Join(fx.dir, "card.pin"), []byte("1111"), 0o600); err != nil {
			t.Fatalf("writing old card.pin: %v", err)
		}
		if _, err := fx.core.BeginLogin("health", tara.LoginOptions{Method: tara.LoginIDCard}); err != nil {
			t.Fatalf("starting owner card login: %v", err)
		}
		view := waitLoginOver(t, fx.core)
		if view.State != "failed" {
			t.Fatalf("damaged row login state = %q, want failed", view.State)
		}
		if fakeCardHelperCallCount(fx.helperCall) != 0 {
			t.Fatal("a damaged row reached the card helper")
		}
		if after, present, err := fx.st.CardPIN(); err != nil || !present || after != damaged {
			t.Fatalf("a damaged row was changed or deleted: present=%v err=%v", present, err)
		}

		// A successful owner login with a new PIN replaces the damaged row.
		fx.core.CancelLogin("health")
		fx.p.Clock.Advance(time.Minute)
		// The last failed owner login may have no card state to suspend in this
		// fresh store; start a new owner attempt with the new PIN.
		if err := fx.st.SetServiceEnabled("health", true, nil); err != nil {
			t.Fatalf("re-enabling health: %v", err)
		}
		if _, err := fx.core.BeginLogin("health", tara.LoginOptions{Method: tara.LoginIDCard, CardPIN: "246810"}); err != nil {
			t.Fatalf("starting owner card login with a replacement PIN: %v", err)
		}
		if view := waitLoginOver(t, fx.core); view.State != "done" {
			t.Fatalf("replacement login state = %q, want done", view.State)
		}
		assertStoredPIN(t, fx.st, fx.keys, "246810")
		if fakeCardHelperCallCount(fx.helperCall) != 1 {
			t.Fatal("the replacement login did not run the helper exactly once")
		}
	})

	t.Run("row of another key stops without card", func(t *testing.T) {
		fx := newCardPINFixture(t, "success", cardLoopPIN)
		if err := fx.keys.CreateNewKey(e2eAdminPassword); err != nil {
			t.Fatalf("CreateNewKey: %v", err)
		}
		before, present, err := fx.st.CardPIN()
		if err != nil || !present {
			t.Fatalf("reading old-key row: present=%v err=%v", present, err)
		}
		if err := os.WriteFile(filepath.Join(fx.dir, "card.pin"), []byte("1111"), 0o600); err != nil {
			t.Fatalf("writing old card.pin: %v", err)
		}
		if _, err := fx.core.BeginLogin("health", tara.LoginOptions{Method: tara.LoginIDCard}); err != nil {
			t.Fatalf("starting owner card login: %v", err)
		}
		if view := waitLoginOver(t, fx.core); view.State != "failed" {
			t.Fatalf("another-key row login state = %q, want failed", view.State)
		}
		if fakeCardHelperCallCount(fx.helperCall) != 0 {
			t.Fatal("a row of another key reached the card helper")
		}
		after, present, err := fx.st.CardPIN()
		if err != nil || !present || after != before {
			t.Fatalf("a row of another key was changed or deleted: present=%v err=%v", present, err)
		}

		// A successful owner login with a new PIN replaces the old-key row.
		if _, err := fx.core.BeginLogin("health", tara.LoginOptions{Method: tara.LoginIDCard, CardPIN: "246810"}); err != nil {
			t.Fatalf("starting owner card login with a replacement PIN: %v", err)
		}
		if view := waitLoginOver(t, fx.core); view.State != "done" {
			t.Fatalf("replacement after new key state = %q, want done", view.State)
		}
		replaced, present, err := fx.st.CardPIN()
		if err != nil || !present || replaced == before {
			t.Fatalf("replacement after new key did not replace the row: present=%v err=%v", present, err)
		}
		assertStoredPIN(t, fx.st, fx.keys, "246810")
		if fakeCardHelperCallCount(fx.helperCall) != 1 {
			t.Fatal("the replacement after a new key did not run the helper once")
		}
	})
}

func TestCardPINAutomaticLoginUsesStoredPINAndWrongDeletesIt(t *testing.T) {
	t.Run("automatic login uses the stored PIN", func(t *testing.T) {
		fx := newCardPINFixtureWithConfig(t, "success", "", func(st *store.Store, now time.Time) {
			if _, err := st.InitAdminHashWithKey(e2eAdminHash, e2eAdminPassword, 1000, now.Unix(), nil); err != nil {
				t.Fatalf("InitAdminHashWithKey: %v", err)
			}
			// Save an owner login and make the portal card-eligible.
			if err := st.SetServiceEnabled("health", true, nil); err != nil {
				t.Fatalf("SetServiceEnabled: %v", err)
			}
			if err := st.SaveLogin(store.Principal{ID: cardLoopPersonCode, Name: cardLoopPersonName}, store.Session{
				Service: "health", UserAgent: tara.DefaultUserAgent,
				Cookies: []store.Cookie{{Name: "__Host-SESSION", Value: "synthetic-session",
					Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
					Expires: now.Add(time.Hour).Unix()}},
				ExpiresAt: now.Add(time.Hour).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
				Binding: "govsso", AuthAt: now.Unix(), LoginPerson: true, EnrollCard: true,
			}); err != nil {
				t.Fatalf("SaveLogin: %v", err)
			}
			if err := st.SetCardState("health", store.CardState{Owner: cardLoopPersonCode, State: "eligible"}); err != nil {
				t.Fatalf("SetCardState: %v", err)
			}
		})
		// Store the PIN after the fixture keyring was built.
		cipher, err := fx.keys.EncryptCardPIN([]byte(cardLoopPIN))
		if err != nil {
			t.Fatalf("EncryptCardPIN: %v", err)
		}
		if err := fx.st.SetCardPIN(cipher, fx.p.Clock.Now().Unix()); err != nil {
			t.Fatalf("SetCardPIN: %v", err)
		}
		// Remove the seeded session so the service is waiting for the automatic login.
		fx.core.Close()
		if err := fx.st.DeleteSession("health"); err != nil {
			t.Fatalf("DeleteSession: %v", err)
		}
		core2, err := tara.New(tara.Options{
			Store: fx.st, Services: []tara.Service{health.New(health.Options{Origin: fx.p.URL})},
			Policies: map[string]tara.Policy{"health": health.New(health.Options{Origin: fx.p.URL}).Manifest().Policy},
			Clock:    fx.p.Clock, Transport: fx.p.Transport(), TARABase: fx.p.TARAURL,
			GovSSOHost: "govsso.test", AllowInsecureHTTP: true,
			Card: fx.signer, CardServices: []string{"health"},
		})
		if err != nil {
			t.Fatalf("tara.New: %v", err)
		}
		if err := core2.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer core2.Close()
		if _, err := core2.BeginLogin("health", tara.LoginOptions{Source: tara.AutomaticCard}); err != nil {
			t.Fatalf("starting automatic card login: %v", err)
		}
		waitCardCondition(t, func() bool {
			v := core2.Login("health")
			return v.State == "done"
		})
		if fakeCardHelperCallCount(fx.helperCall) != 1 {
			t.Fatal("the automatic login did not run the helper once")
		}
	})

	t.Run("wrong stored PIN deletes it", func(t *testing.T) {
		fx := newCardPINFixture(t, "wrong_pin", cardLoopPIN)
		if _, err := fx.core.BeginLogin("health", tara.LoginOptions{Method: tara.LoginIDCard}); err != nil {
			t.Fatalf("starting owner card login: %v", err)
		}
		if view := waitLoginOver(t, fx.core); view.State != "failed" {
			t.Fatalf("wrong stored PIN state = %q, want failed", view.State)
		}
		if _, present, err := fx.st.CardPIN(); err != nil || present {
			t.Fatalf("wrong stored PIN left row: present=%v err=%v", present, err)
		}
	})
}

func TestCardPINLockedBrokerSkipsLoopAndUnlockResumes(t *testing.T) {
	_, certDER, keyDER := newCardLoopTestKey(t)
	p := fakeportal.New(t)
	p.TARAURL = "https://tara.ria.ee"
	p.AddPerson(cardLoopPersonCode, cardLoopPersonName)
	p.SetCard(cardLoopPersonCode, certDER)
	dir := seedDir(t, func(st *store.Store) {
		seedCardEligibleService(t, st, "health", cardLoopPersonCode, cardLoopPersonName, p.Clock.Now())
		if err := st.SetCardEnabled("health", true, nil); err != nil {
			t.Fatalf("SetCardEnabled: %v", err)
		}
	})
	writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
	helper := fakeCardHelperPath(t)

	var liveStore *store.Store
	var logs syncLogBuffer
	d := cardDaemonDeps(p, &logs, func(st *store.Store) { liveStore = st })
	d.unlockPassword = ""
	cfg := Config{
		StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
		CardHelper: helper, CardServices: []string{"health"},
	}
	h := startRun(t, cfg, d)
	info := h.waitReady(t)
	waitParkedDeadline(t, p.Clock, 1)
	if liveStore == nil {
		t.Fatal("the store was not observed")
	}
	if rows := cardLoopAuditRows(t, liveStore); len(rows) != 0 {
		t.Fatal("a locked broker recorded an automatic card attempt")
	}
	cs, err := liveStore.CardState("health")
	if err != nil || cs.State != "eligible" || cs.Stop != "" {
		t.Fatalf("a locked broker changed the card state: state=%q stop=%q err=%v", cs.State, cs.Stop, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "card.lock")); !os.IsNotExist(err) {
		t.Fatal("a locked broker touched the card lock")
	}

	page := newE2EDashboard(t, info.DashboardURL)
	page.login()
	p.Clock.Advance(time.Minute)
	waitCardCondition(t, func() bool {
		_, err := liveStore.LoadSession("health")
		if err != nil {
			return false
		}
		cs, err := liveStore.CardState("health")
		return err == nil && cs.State == "enrolled"
	})
	if err := h.stop(t); err != nil {
		t.Fatalf("daemon stop: %v", err)
	}
	if strings.Contains(logs.String(), cardLoopPIN) {
		t.Fatal("the card loop log contains the PIN")
	}
}

func TestCardPINOldFileNotReadByHelperRequest(t *testing.T) {
	fx := newCardPINFixture(t, "success", "")
	if err := os.WriteFile(filepath.Join(fx.dir, "card.pin"), []byte(cardLoopPIN), 0o600); err != nil {
		t.Fatalf("writing old card.pin: %v", err)
	}
	if _, _, err := fx.signer.Sign(context.Background(), "https://tara.ria.ee", strings.Repeat("n", 44)); err == nil {
		t.Fatal("the signer accepted a login with only the old card.pin file")
	} else if !strings.Contains(err.Error(), "enter it on the dashboard") {
		t.Fatalf("missing stored PIN error = %q", err.Error())
	}
	if fakeCardHelperCallCount(fx.helperCall) != 0 {
		t.Fatal("the signer ran the helper when only the old card.pin file existed")
	}
}

func TestCardPINLockedCandidateNeverReachesCard(t *testing.T) {
	fx := newCardPINFixture(t, "success", "")
	fx.keys.Lock()
	if _, err := fx.core.BeginLogin("health", tara.LoginOptions{Method: tara.LoginIDCard, CardPIN: "246810"}); err != nil {
		t.Fatalf("starting the locked candidate login: %v", err)
	}
	if view := waitLoginOver(t, fx.core); view.State != "failed" {
		t.Fatalf("locked candidate login state = %q, want failed", view.State)
	}
	if fakeCardHelperCallCount(fx.helperCall) != 0 {
		t.Fatal("a locked broker supplied a candidate PIN to the card helper")
	}
	if _, present, err := fx.st.CardPIN(); err != nil || present {
		t.Fatalf("a locked candidate login stored a PIN: present=%v err=%v", present, err)
	}
}

type controlCardBroker struct {
	*ctlSelectorBroker
	status tara.Status
}

func (b *controlCardBroker) Status(service string) (tara.Status, error) {
	if service == b.status.Service {
		return b.status, nil
	}
	return b.ctlSelectorBroker.Status(service)
}

func TestControlCardLoginRefusedWhenLocked(t *testing.T) {
	st, _, clock := openLockTestStore(t)
	offers := []authn.Offer{{
		Binding: "card", Provider: "direct", Method: authn.MethodIDCard,
		Input: authn.InputNone, Surface: authn.SurfaceNone, LocalCard: true,
	}}
	base := taratest.NewFakeBroker(taratest.FakeService{
		Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected,
	})
	broker := &controlCardBroker{
		ctlSelectorBroker: &ctlSelectorBroker{FakeBroker: base},
		status: tara.Status{
			Service: "health", Title: "Terviseportaal",
			State: tara.StateNotConnected, Offers: offers,
		},
	}
	locked := true
	h := newControlWith(broker, st, clock, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), controlSettings{
		locked: func() bool { return locked },
	})
	for _, body := range []string{`{"method":"id-card"}`, `{}`} {
		rec := ctlServe(t, h, http.MethodPost, "/v1/login/health", body)
		if rec.Code != http.StatusConflict {
			t.Fatalf("locked control login %s: status %d, want 409", body, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), store.LockedMessage) {
			t.Errorf("locked control login %s did not answer the fixed locked message", body)
		}
	}
	if calls := broker.loginCalls(); len(calls) != 0 {
		t.Fatalf("a locked control card login started %d attempt(s), want none", len(calls))
	}
	rows, err := st.AuditList(0, 10)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("a locked control card login wrote %d audit row(s), want none", len(rows))
	}

	locked = false
	rec := ctlServe(t, h, http.MethodPost, "/v1/login/health", `{"method":"id-card"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("unlocked control card login: status %d, want 202", rec.Code)
	}
	if calls := broker.loginCalls(); len(calls) != 1 {
		t.Fatalf("unlocked control card login started %d attempt(s), want 1", len(calls))
	}
}

func seedCardEligibleServiceNoPIN(t *testing.T, st *store.Store, serviceName, code, name string, now time.Time) {
	t.Helper()
	if err := st.SetServiceEnabled(serviceName, true, nil); err != nil {
		t.Fatalf("seeding the enabled card service failed: %v", err)
	}
	err := st.SaveLogin(store.Principal{ID: code, Name: name}, store.Session{
		Service:   serviceName,
		UserAgent: tara.DefaultUserAgent,
		Cookies: []store.Cookie{{
			Name:     "__Host-SESSION",
			Value:    "synthetic-session",
			Domain:   "portal.test",
			HostOnly: true,
			Path:     "/",
			Secure:   true,
			HTTPOnly: true,
			Expires:  now.Add(time.Hour).Unix(),
		}},
		ExpiresAt:   now.Add(time.Hour).Unix(),
		RefreshedAt: now.Unix(),
		CreatedAt:   now.Unix(),
		Binding:     "govsso",
		AuthAt:      now.Unix(),
		LoginPerson: true,
		EnrollCard:  true,
	})
	if err != nil {
		t.Fatalf("seeding the card owner login failed: %v", err)
	}
	if err := st.SetCardState(serviceName, store.CardState{
		Owner: code, State: "eligible", Stop: "",
	}); err != nil {
		t.Fatalf("seeding the eligible card state failed: %v", err)
	}
}

func TestCardLoopSkipsAutomaticLoginWithoutUsablePIN(t *testing.T) {
	for _, mode := range []string{"absent", "damaged", "old_key"} {
		t.Run(mode, func(t *testing.T) {
			_, certDER, keyDER := newCardLoopTestKey(t)
			p := fakeportal.New(t)
			p.TARAURL = "https://tara.ria.ee"
			p.AddPerson(cardLoopPersonCode, cardLoopPersonName)
			p.SetCard(cardLoopPersonCode, certDER)

			var seedKeys *store.Keyring
			dir := seedDir(t, func(st *store.Store) {
				if _, err := st.InitAdminHashWithKey(e2eAdminHash, e2eAdminPassword, 1000, p.Clock.Now().Unix(), nil); err != nil {
					t.Fatalf("InitAdminHashWithKey: %v", err)
				}
				keys := store.NewKeyring(st, p.Clock.Now, 1000, func(_, password string) bool {
					return password == e2eAdminPassword
				})
				if res := keys.Unlock(e2eAdminPassword); res.Status != store.UnlockUnlocked {
					t.Fatalf("unlocking the gap keyring = %q", res.Status)
				}
				seedCardEligibleServiceNoPIN(t, st, "health", cardLoopPersonCode, cardLoopPersonName, p.Clock.Now())
				switch mode {
				case "damaged":
					if err := st.SetCardPIN("tbenc:v1:AAAA", p.Clock.Now().Unix()); err != nil {
						t.Fatalf("seeding a damaged PIN row: %v", err)
					}
				case "old_key":
					cipher, err := keys.EncryptCardPIN([]byte(cardLoopPIN))
					if err != nil {
						t.Fatalf("EncryptCardPIN: %v", err)
					}
					if err := st.SetCardPIN(cipher, p.Clock.Now().Unix()); err != nil {
						t.Fatalf("SetCardPIN: %v", err)
					}
					if err := keys.CreateNewKey(e2eAdminPassword); err != nil {
						t.Fatalf("CreateNewKey: %v", err)
					}
				}
				seedKeys = keys
			})
			callsPath := writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
			helper := fakeCardHelperPath(t)

			var liveStore *store.Store
			var logs syncLogBuffer
			cfg := Config{
				StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
				CardHelper: helper, CardServices: []string{"health"},
			}
			h := startRun(t, cfg, cardDaemonDeps(p, &logs, func(st *store.Store) { liveStore = st }))
			h.waitReady(t)
			started := p.Clock.Now()
			if liveStore == nil {
				t.Fatal("the live store was not observed")
			}
			wantReason := "pin_missing"
			if mode != "absent" {
				wantReason = "pin_unreadable"
			}
			reasonLog := "reason=" + wantReason
			reasonCount := func() int { return strings.Count(logs.String(), reasonLog) }
			fakeportal.Eventually(t, func() bool { return reasonCount() == 1 })
			// The card loop's parked deadline after its first scan is one
			// minute after start; waiting for it means that scan has finished.
			p.Clock.WaitTimer(t, started.Add(time.Minute), started.Add(time.Minute))
			checkNoAttempt := func(stage string) {
				t.Helper()
				if got := fakeCardHelperCallCount(callsPath); got != 0 {
					t.Fatalf("%s: helper ran %d time(s) without a usable PIN, want 0", stage, got)
				}
				if got := len(p.Requests()); got != 0 {
					t.Fatalf("%s: the loop made %d portal request(s) without a usable PIN, want 0", stage, got)
				}
				if rows := cardLoopAuditRows(t, liveStore); len(rows) != 0 {
					t.Fatalf("%s: loop recorded %d audit row(s) without a usable PIN, want 0", stage, len(rows))
				}
				cs, err := liveStore.CardState("health")
				if err != nil || cs.State != "eligible" || cs.Stop != "" {
					t.Fatalf("%s: card state changed without a usable PIN: state=%q stop=%q err=%v", stage, cs.State, cs.Stop, err)
				}
			}
			checkNoAttempt("first scan")
			p.Clock.Advance(time.Minute)
			fakeportal.Eventually(t, func() bool { return reasonCount() == 2 })
			p.Clock.WaitTimer(t, started.Add(2*time.Minute), started.Add(2*time.Minute))
			checkNoAttempt("second scan")

			replacement, err := seedKeys.EncryptCardPIN([]byte("246810"))
			if err != nil {
				t.Fatalf("EncryptCardPIN replacement: %v", err)
			}
			if err := liveStore.SetCardPIN(replacement, p.Clock.Now().Unix()); err != nil {
				t.Fatalf("SetCardPIN replacement: %v", err)
			}
			p.Clock.AdvanceUntil(t, cardLoopScanStep, func() bool {
				return fakeCardHelperCallCount(callsPath) == 1
			})
			p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool {
				return len(cardLoopAuditRows(t, liveStore)) == 1
			})
			if _, err := liveStore.LoadSession("health"); err != nil {
				t.Fatalf("the loop did not reconnect after the PIN replacement: %v", err)
			}
			if strings.Contains(logs.String(), cardLoopPIN) || strings.Contains(logs.String(), "246810") {
				t.Fatal("the card loop log contains a PIN")
			}
			if err := h.stop(t); err != nil {
				t.Fatalf("daemon stop: %v", err)
			}
		})
	}
}

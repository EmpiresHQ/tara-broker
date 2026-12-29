package tara

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

const cardToolAgentLabel = "card-assistant"

type toolCardFixture struct {
	t        *testing.T
	p        *fakeportal.Portal
	signer   *codedCardSigner
	base     *testCardSigner
	c        *Core
	st       *store.Store
	dir      string
	tok      store.Token
	personID int64
}

func newToolCardFixture(t *testing.T, options func(*Options)) *toolCardFixture {
	t.Helper()
	p, base := cardPortal(t)
	signer := &codedCardSigner{testCardSigner: base}
	dir := filepath.Join(t.TempDir(), "state")
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := st.SetServiceEnabled(runService, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	now := p.Clock.Now().Unix()
	err = st.SaveLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, store.Session{
		Service:     runService,
		UserAgent:   DefaultUserAgent,
		Cookies:     []store.Cookie{},
		ExpiresAt:   now + 3600,
		RefreshedAt: now,
		CreatedAt:   now,
		LoginPerson: true,
		EnrollCard:  true,
	})
	if err != nil {
		t.Fatalf("seeding the owner enrollment: %v", err)
	}
	if err := st.DeleteSession(runService); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	personID, err := st.LoginPerson(runService, registryOwnerCode)
	if err != nil || personID <= 0 {
		t.Fatalf("LoginPerson: %d, %v", personID, err)
	}
	tok, err := st.CreateTokenWithAccess(cardToolAgentLabel, HashAgentToken("tb_card_assistant_tool"), store.Access{
		Grants: []store.Grant{{
			Service: runService, PrincipalID: registryOwnerCode, ActorID: registryOwnerCode,
		}},
		MayLogin: false,
	}, now, nil)
	if err != nil {
		t.Fatalf("CreateTokenWithAccess: %v", err)
	}
	db := newTestService(p)
	opts := testCoreOptions(st, p, db)
	opts.Policies = testLoginPoliciesFor(db)
	opts.Card = signer
	opts.CardServices = []string{runService}
	if options != nil {
		options(&opts)
	}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	return &toolCardFixture{t: t, p: p, signer: signer, base: base, c: c, st: st, dir: dir, tok: tok, personID: personID}
}

func (f *toolCardFixture) options(tokenID int64, expected string) LoginOptions {
	return LoginOptions{
		Method:            LoginIDCard,
		Source:            AgentCard,
		TokenID:           tokenID,
		ExpectedPrincipal: expected,
	}
}

func (f *toolCardFixture) waitOver() LoginView {
	f.t.Helper()
	fakeportal.Eventually(f.t, func() bool { return loginIsOver(f.c.Login(runService).State) })
	return f.c.Login(runService)
}

func TestAgentCardAdmissionRefusals(t *testing.T) {
	t.Run("no grant", func(t *testing.T) {
		f := newToolCardFixture(t, nil)
		tok, err := f.st.CreateTokenWithAccess("no-grant", HashAgentToken("tb_card_assistant_none"), store.Access{MayLogin: true}, f.p.Clock.Now().Unix(), nil)
		if err != nil {
			t.Fatalf("CreateTokenWithAccess: %v", err)
		}
		f.p.ResetRequests()
		if id, err := f.c.BeginLogin(runService, f.options(tok.ID, registryOwnerCode)); err == nil || id != "" || CodeOf(err) != CodeDenied {
			t.Fatalf("BeginLogin without a grant = %q, %v; want denied", id, err)
		}
		if f.signer.count() != 0 || len(f.p.Requests()) != 0 {
			t.Fatal("a refused card admission touched the signer or portal")
		}
	})

	t.Run("switch off", func(t *testing.T) {
		f := newToolCardFixture(t, func(o *Options) { o.CardServices = nil })
		if err := f.st.SetCardState(runService, store.CardState{Owner: registryOwnerCode, State: "enrolled"}); err != nil {
			t.Fatalf("SetCardState: %v", err)
		}
		f.p.ResetRequests()
		if id, err := f.c.BeginLogin(runService, f.options(f.tok.ID, registryOwnerCode)); err == nil || id != "" {
			t.Fatal("an assistant card login was admitted with the switch off")
		}
		if f.signer.count() != 0 || len(f.p.Requests()) != 0 {
			t.Fatal("a switch-off refusal touched the signer or portal")
		}
	})

	t.Run("not enrolled", func(t *testing.T) {
		f := newToolCardFixture(t, nil)
		if err := f.st.SetCardState(runService, store.CardState{State: "off"}); err != nil {
			t.Fatalf("SetCardState: %v", err)
		}
		f.p.ResetRequests()
		if id, err := f.c.BeginLogin(runService, f.options(f.tok.ID, registryOwnerCode)); err == nil || id != "" {
			t.Fatal("an assistant card login was admitted without an enrollment")
		}
		if f.signer.count() != 0 || len(f.p.Requests()) != 0 {
			t.Fatal("a not-enrolled refusal touched the signer or portal")
		}
	})

	t.Run("suspended", func(t *testing.T) {
		f := newToolCardFixture(t, nil)
		if err := f.st.SetCardState(runService, store.CardState{Owner: registryOwnerCode, State: "suspended", Stop: "wrong_pin"}); err != nil {
			t.Fatalf("SetCardState: %v", err)
		}
		f.p.ResetRequests()
		if id, err := f.c.BeginLogin(runService, f.options(f.tok.ID, registryOwnerCode)); err == nil || id != "" {
			t.Fatal("an assistant card login was admitted while suspended")
		}
		if f.signer.count() != 0 || len(f.p.Requests()) != 0 {
			t.Fatal("a suspended refusal touched the signer or portal")
		}
	})

	t.Run("locked card", func(t *testing.T) {
		f := newToolCardFixture(t, nil)
		f.signer.setLocked(true)
		f.p.ResetRequests()
		if id, err := f.c.BeginLogin(runService, f.options(f.tok.ID, registryOwnerCode)); err == nil || id != "" {
			t.Fatal("an assistant card login was admitted while the card was locked")
		}
		if f.signer.count() != 0 || len(f.p.Requests()) != 0 {
			t.Fatal("a locked-card refusal touched the signer or portal")
		}
	})

	t.Run("wrong expected principal", func(t *testing.T) {
		f := newToolCardFixture(t, nil)
		f.p.ResetRequests()
		if id, err := f.c.BeginLogin(runService, f.options(f.tok.ID, "59901019906")); err == nil || id != "" || CodeOf(err) != CodeDenied {
			t.Fatalf("BeginLogin for another principal = %q, %v; want denied", id, err)
		}
		if f.signer.count() != 0 || len(f.p.Requests()) != 0 {
			t.Fatal("a wrong-principal refusal touched the signer or portal")
		}
	})

	t.Run("disabled service", func(t *testing.T) {
		f := newToolCardFixture(t, nil)
		if err := f.c.Disable(runService, "admin"); err != nil {
			t.Fatalf("Disable: %v", err)
		}
		f.p.ResetRequests()
		if id, err := f.c.BeginLogin(runService, f.options(f.tok.ID, registryOwnerCode)); err == nil || id != "" {
			t.Fatal("an assistant card login was admitted on a disabled service")
		}
		if f.signer.count() != 0 || len(f.p.Requests()) != 0 {
			t.Fatal("a disabled-service refusal touched the signer or portal")
		}
	})
}

func TestAgentCardToolSignsFromEnrolledWithoutSession(t *testing.T) {
	f := newToolCardFixture(t, nil)
	p := f.p
	// The loop keeps its stricter eligible-only rule for a missing session row.
	if id, err := f.c.BeginLogin(runService, LoginOptions{Source: AutomaticCard}); err == nil || id != "" {
		t.Fatal("the automatic card loop was admitted from a missing session row")
	}
	if f.signer.count() != 0 || len(p.Requests()) != 0 {
		t.Fatal("the refused automatic attempt touched the card or portal")
	}
	if id, err := f.c.BeginLogin(runService, f.options(f.tok.ID, registryOwnerCode)); err != nil || id == "" {
		t.Fatalf("the assistant card login was not admitted from enrolled: %v", err)
	}
	view := f.waitOver()
	if view.State != loginStateDone || view.Source != AgentCard || view.Error != "" {
		t.Fatalf("assistant card attempt ended state %q source %v error %q", view.State, view.Source, view.Error)
	}
	if view.StarterID != f.tok.ID || view.PinnedPersonID != f.personID {
		t.Fatal("the assistant card attempt is not bound to the starting token and enrolled person")
	}
	if f.signer.count() != 1 {
		t.Fatalf("assistant card signer calls = %d, want 1", f.signer.count())
	}
	if f.signer.lastOrigin() != cardTestOrigin {
		t.Fatal("assistant card proof was not bound to the configured TARA base")
	}
	status, err := f.c.Status(runService)
	if err != nil || status.State != StateConnected || status.Principal == nil || status.Principal.ID != registryOwnerCode {
		t.Fatal("the assistant card login did not connect the enrolled owner")
	}
	if _, ok := storedRow(t, f.st); !ok {
		t.Fatal("the assistant card login stored no session")
	}
	expectCardState(t, "after the assistant login", cardStateOf(t, f.st, runService),
		registryOwnerCode, "enrolled", "")
	cs := cardStateOf(t, f.st, runService)
	if cs.LastResult != "ok" || cs.LastAt == 0 {
		t.Fatal("the assistant card login recorded no ok result")
	}
	rows, err := f.st.AuditList(0, 50)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	completions := 0
	for _, row := range rows {
		if row.Tool == "login-with-card-complete" {
			completions++
			if row.Agent != cardToolAgentLabel || row.Service != runService || row.Outcome != "ok" {
				t.Fatal("the assistant card completion audit row has unexpected fixed fields")
			}
		}
	}
	if completions != 1 {
		t.Fatalf("assistant card completion audit rows = %d, want 1", completions)
	}
}

func TestAgentCardToolUsedUpEstimateSignsButLoopDoesNot(t *testing.T) {
	p, signer := cardPortal(t)
	c, st := newCardCore(t, p, func(o *Options) {
		o.Card = signer
		o.CardServices = []string{runService}
	})
	enableCardService(t, c)
	enrollCardOwner(t, c, p, st)
	personID, err := st.LoginPerson(runService, registryOwnerCode)
	if err != nil || personID <= 0 {
		t.Fatalf("LoginPerson: %d, %v", personID, err)
	}
	tok, err := st.CreateTokenWithAccess(cardToolAgentLabel, HashAgentToken("tb_card_assistant_est"), store.Access{
		Grants: []store.Grant{{
			Service: runService, PrincipalID: registryOwnerCode, ActorID: registryOwnerCode,
		}},
		MayLogin: false,
	}, p.Clock.Now().Unix(), nil)
	if err != nil {
		t.Fatalf("CreateTokenWithAccess: %v", err)
	}
	fakeportal.Eventually(t, func() bool {
		return countRequests(p, http.MethodGet, "/api/auth/representatives") >= 1
	})
	expireForTest(t, c, testSvc(t, c), expiryCauseEstimate)
	expectCardState(t, "after estimate exhaustion", cardStateOf(t, st, runService),
		registryOwnerCode, "enrolled", "")
	if _, ok := storedRow(t, st); ok {
		t.Fatal("estimate exhaustion left a session row")
	}
	p.ResetRequests()
	if id, err := c.BeginLogin(runService, LoginOptions{Source: AutomaticCard}); err == nil || id != "" {
		t.Fatal("the automatic loop was admitted after estimate exhaustion")
	}
	if signer.count() != 0 || len(p.Requests()) != 0 {
		t.Fatal("the refused loop attempt touched the card or portal")
	}
	if id, err := c.BeginLogin(runService, LoginOptions{
		Method: LoginIDCard, Source: AgentCard, TokenID: tok.ID, ExpectedPrincipal: registryOwnerCode,
	}); err != nil || id == "" {
		t.Fatalf("the assistant card login was not admitted after estimate exhaustion: %v", err)
	}
	fakeportal.Eventually(t, func() bool { return loginIsOver(loginOf(c).State) })
	if view := loginOf(c); view.State != loginStateDone {
		t.Fatalf("assistant card attempt after estimate exhaustion ended %q with %q", view.State, view.Error)
	}
	if signer.count() != 1 {
		t.Fatalf("assistant card signer calls = %d, want 1", signer.count())
	}
}

func TestAgentCardToolRevocationAndJoin(t *testing.T) {
	t.Run("revoked before signing", func(t *testing.T) {
		f := newToolCardFixture(t, nil)
		release := f.p.Hold(http.MethodPost, "/auth/id/init")
		t.Cleanup(release)
		if id, err := f.c.BeginLogin(runService, f.options(f.tok.ID, registryOwnerCode)); err != nil || id == "" {
			t.Fatalf("BeginLogin: %v", err)
		}
		f.p.WaitRequest(t, http.MethodPost, "/auth/id/init")
		if err := f.st.ReplaceAccess(f.tok.ID, store.Access{Grants: nil, MayLogin: false}, f.p.Clock.Now().Unix(), nil); err != nil {
			t.Fatalf("ReplaceAccess: %v", err)
		}
		release()
		view := f.waitOver()
		if view.State != loginStateFailed {
			t.Fatalf("revoked before sign ended %q, want failed", view.State)
		}
		if f.signer.count() != 0 {
			t.Fatalf("revoked before sign called the signer %d time(s), want 0", f.signer.count())
		}
		if _, ok := storedRow(t, f.st); ok {
			t.Fatal("revocation before sign stored a session")
		}
	})

	t.Run("revoked after sign before save", func(t *testing.T) {
		p, base := cardPortal(t)
		blocker := &stopBlockingSigner{inner: base, started: make(chan struct{}), release: make(chan struct{})}
		var once sync.Once
		release := func() { once.Do(func() { close(blocker.release) }) }
		t.Cleanup(release)
		f := newToolCardFixtureWithSigner(t, p, blocker, nil)
		if id, err := f.c.BeginLogin(runService, f.options(f.tok.ID, registryOwnerCode)); err != nil || id == "" {
			t.Fatalf("BeginLogin: %v", err)
		}
		select {
		case <-blocker.started:
		case <-time.After(1500 * time.Millisecond):
			t.Fatal("the assistant card attempt did not reach the signer")
		}
		if err := f.st.ReplaceAccess(f.tok.ID, store.Access{Grants: nil, MayLogin: false}, f.p.Clock.Now().Unix(), nil); err != nil {
			t.Fatalf("ReplaceAccess: %v", err)
		}
		release()
		view := f.waitOver()
		if view.State != loginStateFailed {
			t.Fatalf("revoked after sign ended %q, want failed", view.State)
		}
		if f.base.count() != 1 {
			t.Fatalf("signer calls = %d, want 1", f.base.count())
		}
		if _, ok := storedRow(t, f.st); ok {
			t.Fatal("revocation after sign stored a session")
		}
	})

	t.Run("owner replaced during attempt wins", func(t *testing.T) {
		p, base := cardPortal(t)
		blocker := &stopBlockingSigner{inner: base, started: make(chan struct{}), release: make(chan struct{})}
		var once sync.Once
		release := func() { once.Do(func() { close(blocker.release) }) }
		t.Cleanup(release)
		f := newToolCardFixtureWithSigner(t, p, blocker, nil)
		if id, err := f.c.BeginLogin(runService, f.options(f.tok.ID, registryOwnerCode)); err != nil || id == "" {
			t.Fatalf("BeginLogin: %v", err)
		}
		select {
		case <-blocker.started:
		case <-time.After(1500 * time.Millisecond):
			t.Fatal("the assistant card attempt did not reach the signer")
		}
		now := p.Clock.Now().Unix()
		err := f.st.SaveLogin(store.Principal{ID: "39001010000", Name: "Jaan Tamm"}, store.Session{
			Service: runService, UserAgent: DefaultUserAgent,
			Cookies: []store.Cookie{{
				Name: "__Host-SESSION", Value: p.NewSession("39001010000"), Domain: "portal.test",
				HostOnly: true, Path: "/", Secure: true, HTTPOnly: true, Expires: now + 3600,
			}},
			ExpiresAt: now + 3600, RefreshedAt: now, CreatedAt: now + 1,
			LoginPerson: true, EnrollCard: true,
		})
		if err != nil {
			t.Fatalf("replacing owner login: %v", err)
		}
		release()
		view := f.waitOver()
		if view.State != loginStateFailed {
			t.Fatalf("replaced-owner attempt ended %q, want failed", view.State)
		}
		row, ok := storedRow(t, f.st)
		if !ok {
			t.Fatal("the newer owner session was lost")
		}
		if len(row.Cookies) == 0 {
			t.Fatal("the newer owner session has no cookies")
		}
		principal, err := f.st.LoadPrincipal(runService)
		if err != nil || principal.ID != "39001010000" {
			t.Fatal("the old attempt overwrote the newer owner's principal")
		}
		expectCardState(t, "after a replaced owner", cardStateOf(t, f.st, runService),
			registryOwnerCode, "suspended", "owner_changed")
	})

	t.Run("second token joins and unauthorized token refused", func(t *testing.T) {
		p, base := cardPortal(t)
		blocker := &stopBlockingSigner{inner: base, started: make(chan struct{}), release: make(chan struct{})}
		var once sync.Once
		release := func() { once.Do(func() { close(blocker.release) }) }
		t.Cleanup(release)
		f := newToolCardFixtureWithSigner(t, p, blocker, nil)
		now := p.Clock.Now().Unix()
		tok2, err := f.st.CreateTokenWithAccess("card-second", HashAgentToken("tb_card_assistant_two"), store.Access{
			Grants: []store.Grant{{
				Service: runService, PrincipalID: registryOwnerCode, ActorID: registryOwnerCode,
			}},
			MayLogin: false,
		}, now, nil)
		if err != nil {
			t.Fatalf("CreateTokenWithAccess: %v", err)
		}
		tokNone, err := f.st.CreateTokenWithAccess("card-none", HashAgentToken("tb_card_assistant_xxx"), store.Access{MayLogin: true}, now, nil)
		if err != nil {
			t.Fatalf("CreateTokenWithAccess: %v", err)
		}
		first, err := f.c.BeginLogin(runService, f.options(f.tok.ID, registryOwnerCode))
		if err != nil || first == "" {
			t.Fatalf("first BeginLogin: %v", err)
		}
		select {
		case <-blocker.started:
		case <-time.After(1500 * time.Millisecond):
			t.Fatal("the first assistant card attempt did not reach the signer")
		}
		second, err := f.c.BeginLogin(runService, f.options(tok2.ID, registryOwnerCode))
		if err != nil || second != first {
			t.Fatalf("the second token did not join: id=%q err=%v", second, err)
		}
		if _, err := f.c.BeginLogin(runService, f.options(tokNone.ID, registryOwnerCode)); err == nil || CodeOf(err) != CodeDenied {
			t.Fatalf("an unauthorized token joined the attempt: %v", err)
		}
		release()
		view := f.waitOver()
		if view.State != loginStateDone {
			t.Fatalf("the joined attempt ended %q with %q", view.State, view.Error)
		}
		if base.count() != 1 {
			t.Fatalf("the joined attempt called the signer %d time(s), want 1", base.count())
		}
	})
}

// newToolCardFixtureWithSigner builds the same fixture with a custom signer
// over an existing fake portal.
func newToolCardFixtureWithSigner(t *testing.T, p *fakeportal.Portal, signer CardSigner, options func(*Options)) *toolCardFixture {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := st.SetServiceEnabled(runService, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	now := p.Clock.Now().Unix()
	err = st.SaveLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, store.Session{
		Service: runService, UserAgent: DefaultUserAgent, Cookies: []store.Cookie{},
		ExpiresAt: now + 3600, RefreshedAt: now, CreatedAt: now,
		LoginPerson: true, EnrollCard: true,
	})
	if err != nil {
		t.Fatalf("seeding enrollment: %v", err)
	}
	if err := st.DeleteSession(runService); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	personID, err := st.LoginPerson(runService, registryOwnerCode)
	if err != nil || personID <= 0 {
		t.Fatalf("LoginPerson: %d, %v", personID, err)
	}
	tok, err := st.CreateTokenWithAccess(cardToolAgentLabel, HashAgentToken("tb_card_assistant_tool"), store.Access{
		Grants: []store.Grant{{
			Service: runService, PrincipalID: registryOwnerCode, ActorID: registryOwnerCode,
		}},
		MayLogin: false,
	}, now, nil)
	if err != nil {
		t.Fatalf("CreateTokenWithAccess: %v", err)
	}
	db := newTestService(p)
	opts := testCoreOptions(st, p, db)
	opts.Policies = testLoginPoliciesFor(db)
	opts.Card = signer
	opts.CardServices = []string{runService}
	if options != nil {
		options(&opts)
	}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	f := &toolCardFixture{t: t, p: p, c: c, st: st, dir: dir, tok: tok, personID: personID}
	if s, ok := signer.(*stopBlockingSigner); ok {
		f.base = s.inner
	}
	return f
}

func TestAgentCardWrongPINStopsLaterAttemptsAndSurvivesRestart(t *testing.T) {
	f := newToolCardFixture(t, nil)
	f.signer.setFail("wrong_pin")
	if id, err := f.c.BeginLogin(runService, f.options(f.tok.ID, registryOwnerCode)); err != nil || id == "" {
		t.Fatalf("BeginLogin: %v", err)
	}
	view := f.waitOver()
	if view.State != loginStateFailed {
		t.Fatalf("wrong PIN attempt ended %q, want failed", view.State)
	}
	expectCardState(t, "after wrong PIN", cardStateOf(t, f.st, runService),
		registryOwnerCode, "suspended", "wrong_pin")
	cs := cardStateOf(t, f.st, runService)
	if cs.LastResult != "wrong_pin" || cs.LastAt == 0 {
		t.Fatal("wrong PIN recorded no wrong_pin result")
	}
	if _, ok := storedRow(t, f.st); ok {
		t.Fatal("wrong PIN stored a session")
	}
	rows, err := f.st.AuditList(0, 50)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	completion := 0
	for _, row := range rows {
		if row.Tool == "login-with-card-complete" {
			completion++
			if row.Agent != cardToolAgentLabel || row.Service != runService || row.Outcome != "failed" {
				t.Fatal("failed assistant card audit row has unexpected fixed fields")
			}
		}
	}
	if completion != 1 {
		t.Fatalf("failed assistant card completion rows = %d, want 1", completion)
	}
	if err := f.st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened, err := store.Open(f.dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	restarted := newCardCoreWith(t, reopened, f.p, f.signer, func(o *Options) {
		o.Card = f.signer
		o.CardServices = []string{runService}
	})
	if id, err := restarted.BeginLogin(runService, f.options(f.tok.ID, registryOwnerCode)); err == nil || id != "" {
		t.Fatal("the assistant card login was admitted after restart while suspended")
	}
	status, err := restarted.Status(runService)
	if err != nil || status.CardStop != "wrong_pin" {
		t.Fatalf("restart lost the wrong_pin stop: %v", err)
	}
}

func TestAgentCardDifferentAuthenticatedPersonSuspendsEnrollment(t *testing.T) {
	f := newToolCardFixture(t, nil)
	f.p.AddPerson(finishOtherID, finishOtherName)
	f.p.SetCard(finishOtherID, f.base.cert)
	if id, err := f.c.BeginLogin(runService, f.options(f.tok.ID, registryOwnerCode)); err != nil || id == "" {
		t.Fatalf("BeginLogin: %v", err)
	}
	view := f.waitOver()
	if view.State != loginStateFailed {
		t.Fatalf("different-person attempt ended %q, want failed", view.State)
	}
	expectCardState(t, "after a different authenticated person", cardStateOf(t, f.st, runService),
		registryOwnerCode, "suspended", "owner_changed")
	if _, ok := storedRow(t, f.st); ok {
		t.Fatal("a different authenticated person stored a session")
	}
}

func TestCheckStoredSessionBeforeCardLogin(t *testing.T) {
	t.Run("live session answered without card", func(t *testing.T) {
		f := newToolCardFixture(t, nil)
		now := f.p.Clock.Now()
		value := f.p.NewSession(registryOwnerCode)
		err := f.st.SaveLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, store.Session{
			Service: runService, UserAgent: DefaultUserAgent,
			Cookies: []store.Cookie{{
				Name: "__Host-SESSION", Value: value, Domain: "portal.test",
				HostOnly: true, Path: "/", Secure: true, HTTPOnly: true, Expires: now.Add(time.Hour).Unix(),
			}},
			ExpiresAt: now.Add(time.Hour).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
			LoginPerson: true,
		})
		if err != nil {
			t.Fatalf("SaveLogin: %v", err)
		}
		f.p.ResetRequests()
		live, err := f.c.CheckStoredSession(context.Background(), runService)
		if err != nil || !live {
			t.Fatalf("CheckStoredSession = %v, %v; want true, nil", live, err)
		}
		if f.signer.count() != 0 {
			t.Fatal("a live stored session touched the card signer")
		}
		status, err := f.c.Status(runService)
		if err != nil || status.State != StateConnected {
			t.Fatalf("live stored session not adopted: %v", err)
		}
		row, err := f.st.LoadSession(runService)
		if err != nil {
			t.Fatalf("LoadSession after check: %v", err)
		}
		if row.ExpiresAt != now.Add(15*time.Minute).Unix() {
			t.Fatalf("the checked expiry was not persisted: got %d, want %d",
				row.ExpiresAt, now.Add(15*time.Minute).Unix())
		}
	})

	t.Run("unclear check changes nothing and signs nothing", func(t *testing.T) {
		f := newToolCardFixture(t, nil)
		now := f.p.Clock.Now()
		value := f.p.NewSession(registryOwnerCode)
		err := f.st.SaveLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, store.Session{
			Service: runService, UserAgent: DefaultUserAgent,
			Cookies: []store.Cookie{{
				Name: "__Host-SESSION", Value: value, Domain: "portal.test",
				HostOnly: true, Path: "/", Secure: true, HTTPOnly: true, Expires: now.Add(time.Hour).Unix(),
			}},
			ExpiresAt: now.Add(time.Hour).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
			LoginPerson: true,
		})
		if err != nil {
			t.Fatalf("SaveLogin: %v", err)
		}
		f.p.FailNext(http.MethodGet, "/sso/token-info", http.StatusInternalServerError, "")
		live, err := f.c.CheckStoredSession(context.Background(), runService)
		if err == nil || live {
			t.Fatalf("CheckStoredSession with a transient error = %v, %v; want an error", live, err)
		}
		if f.signer.count() != 0 {
			t.Fatal("an unclear session check touched the card signer")
		}
		status, err := f.c.Status(runService)
		if err != nil || status.State == StateConnected {
			t.Fatalf("an unclear session check connected the service: %v", err)
		}
	})
}

func TestCheckStoredSessionRecoveringDeadSessionAllowsCardTool(t *testing.T) {
	p, signer := cardPortal(t)
	st := testStore(t)
	if err := st.SetServiceEnabled(runService, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	now := p.Clock.Now()
	value := p.NewSession(registryOwnerCode)
	p.Expire(value)
	err := st.SaveLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, store.Session{
		Service: runService, UserAgent: DefaultUserAgent,
		Cookies: []store.Cookie{{
			Name: "__Host-SESSION", Value: value, Domain: "portal.test",
			HostOnly: true, Path: "/", Secure: true, HTTPOnly: true, Expires: now.Add(time.Hour).Unix(),
		}},
		ExpiresAt: now.Add(time.Hour).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
		LoginPerson: true, EnrollCard: true,
	})
	if err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	tok, err := st.CreateTokenWithAccess(cardToolAgentLabel, HashAgentToken("tb_card_assistant_rec"), store.Access{
		Grants: []store.Grant{{
			Service: runService, PrincipalID: registryOwnerCode, ActorID: registryOwnerCode,
		}},
		MayLogin: false,
	}, now.Unix(), nil)
	if err != nil {
		t.Fatalf("CreateTokenWithAccess: %v", err)
	}
	release := p.Hold(http.MethodGet, "/sso/token-info")
	t.Cleanup(release)
	c := newCardCoreWith(t, st, p, signer, func(o *Options) {
		o.Card = signer
		o.CardServices = []string{runService}
	})
	if err := c.SetCardEnabled(runService, "admin", true); err != nil {
		t.Fatalf("SetCardEnabled: %v", err)
	}
	fakeportal.Eventually(t, func() bool {
		return stateOf(testSvc(t, c)) == StateRecovering
	})
	type checkResult struct {
		live bool
		err  error
	}
	ch := make(chan checkResult, 1)
	go func() {
		live, err := c.CheckStoredSession(context.Background(), runService)
		ch <- checkResult{live, err}
	}()
	svc := testSvc(t, c)
	fakeportal.Eventually(t, func() bool {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		return len(svc.cardChecks) > 0 || svc.cardCheckCurrent != nil
	})
	release()
	var got checkResult
	select {
	case got = <-ch:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("CheckStoredSession did not finish")
	}
	if got.err != nil || got.live {
		t.Fatalf("dead recovering session check = %v, %v; want false, nil", got.live, got.err)
	}
	status, err := c.Status(runService)
	if err != nil || status.State != StateNotConnected {
		t.Fatalf("dead recovering session left state %q err %v, want not_connected", status.State, err)
	}
	if id, err := c.BeginLogin(runService, LoginOptions{
		Method: LoginIDCard, Source: AgentCard, TokenID: tok.ID, ExpectedPrincipal: registryOwnerCode,
	}); err != nil || id == "" {
		t.Fatalf("assistant card login after dead recovering session: id=%q err=%v", id, err)
	}
	fakeportal.Eventually(t, func() bool { return loginIsOver(loginOf(c).State) })
	if view := loginOf(c); view.State != loginStateDone {
		t.Fatalf("assistant card login after dead recovering session ended %q with %q", view.State, view.Error)
	}
	if signer.count() != 1 {
		t.Fatalf("signer calls = %d, want 1", signer.count())
	}
	status, err = c.Status(runService)
	if err != nil || status.State != StateConnected {
		t.Fatalf("assistant card login did not connect after dead recovering session")
	}
}

func TestCheckStoredSessionStorageAndIdentityFailures(t *testing.T) {
	t.Run("principal storage error returns fixed error", func(t *testing.T) {
		f := newToolCardFixture(t, nil)
		if err := f.st.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		s := testSvc(t, f.c)
		s.mu.Lock()
		s.principal = nil
		s.mu.Unlock()
		live, err := f.c.CheckStoredSession(context.Background(), runService)
		if live || err == nil || err.Error() != "upstream_failure: could not check the session" {
			t.Fatalf("CheckStoredSession with a storage error = %v, %v; want fixed upstream error", live, err)
		}
		if f.signer.count() != 0 {
			t.Fatal("a storage error touched the card signer")
		}
	})

	t.Run("conflicting self report returns fixed error without connecting", func(t *testing.T) {
		hooks := selfHooks{liveness: func(c Client) error {
			return ReportSelf(c, Actor{
				ID: registryChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "SELF",
			}, "")
		}}
		c, _, _ := newSelfRecoveryTest(t, hooks)
		fakeportal.Eventually(t, func() bool {
			return stateOf(testSvc(t, c)) == StateRecovering
		})
		live, err := c.CheckStoredSession(context.Background(), runService)
		if live || err == nil || err.Error() != "upstream_failure: could not check the session" {
			t.Fatalf("CheckStoredSession with a conflicting identity = %v, %v; want fixed upstream error", live, err)
		}
		status, serr := c.Status(runService)
		if serr != nil || status.State == StateConnected {
			t.Fatalf("a conflicting identity connected the service: state %q err %v", status.State, serr)
		}
	})
}

type stopCodeCardError struct {
	result string
	stop   string
}

func (e stopCodeCardError) Error() string          { return "the card proof failed" }
func (e stopCodeCardError) CardResultCode() string { return e.result }
func (e stopCodeCardError) CardStopCode() string   { return e.stop }

type stopCodeSigner struct {
	inner *testCardSigner
	err   error
}

func (s *stopCodeSigner) Sign(ctx context.Context, origin, nonce string) ([]byte, []byte, error) {
	if s.err != nil {
		return nil, nil, s.err
	}
	return s.inner.Sign(ctx, origin, nonce)
}

func TestAgentCardSharedStopClassificationTimeout(t *testing.T) {
	p, base := cardPortal(t)
	signer := &stopCodeSigner{inner: base, err: stopCodeCardError{result: "timeout", stop: "ambiguous_proof"}}
	f := newToolCardFixtureWithSigner(t, p, signer, nil)
	if id, err := f.c.BeginLogin(runService, f.options(f.tok.ID, registryOwnerCode)); err != nil || id == "" {
		t.Fatalf("BeginLogin: %v", err)
	}
	view := f.waitOver()
	if view.State != loginStateFailed {
		t.Fatalf("timeout attempt ended %q, want failed", view.State)
	}
	expectCardState(t, "after a classified timeout", cardStateOf(t, f.st, runService),
		registryOwnerCode, "suspended", "ambiguous_proof")
	cs := cardStateOf(t, f.st, runService)
	if cs.LastResult != "timeout" {
		t.Fatalf("display result = %q, want timeout kept separate from the stop", cs.LastResult)
	}
	if err := f.st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened, err := store.Open(f.dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	cs, err = reopened.CardState(runService)
	if err != nil || cs.State != "suspended" || cs.Stop != "ambiguous_proof" || cs.LastResult != "timeout" {
		t.Fatalf("durable timeout stop after restart = %+v, %v", cs, err)
	}
}

type countingErrSigner struct {
	inner *testCardSigner
	mu    sync.Mutex
	fail  string
	calls int
}

func (s *countingErrSigner) Sign(ctx context.Context, origin, nonce string) ([]byte, []byte, error) {
	s.mu.Lock()
	s.calls++
	fail := s.fail
	s.mu.Unlock()
	if fail != "" {
		return nil, nil, codedCardError(fail)
	}
	return s.inner.Sign(ctx, origin, nonce)
}

func (s *countingErrSigner) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func (s *countingErrSigner) setFail(code string) {
	s.mu.Lock()
	s.fail = code
	s.mu.Unlock()
}

func TestAgentCardStaleJoinFailureWindowAndPINReadiness(t *testing.T) {
	t.Run("stale join never starts a fresh attempt", func(t *testing.T) {
		p, base := cardPortal(t)
		signer := &countingErrSigner{inner: base}
		f := newToolCardFixtureWithSigner(t, p, signer, nil)
		tok2, err := f.st.CreateTokenWithAccess("card-second", HashAgentToken("tb_card_assistant_stale"), store.Access{
			Grants: []store.Grant{{
				Service: runService, PrincipalID: registryOwnerCode, ActorID: registryOwnerCode,
			}},
			MayLogin: false,
		}, p.Clock.Now().Unix(), nil)
		if err != nil {
			t.Fatalf("CreateTokenWithAccess: %v", err)
		}
		signer.setFail("no_card")
		if id, err := f.c.BeginLogin(runService, f.options(f.tok.ID, registryOwnerCode)); err != nil || id == "" {
			t.Fatalf("BeginLogin: %v", err)
		}
		view := f.waitOver()
		if view.State != loginStateFailed || view.AttemptID == "" {
			t.Fatalf("first attempt ended %q with id %q", view.State, view.AttemptID)
		}
		oldID := view.AttemptID
		if signer.count() != 1 {
			t.Fatalf("signer calls after first failure = %d, want 1", signer.count())
		}
		opts := f.options(tok2.ID, registryOwnerCode)
		opts.JoinAttempt = oldID
		if id, err := f.c.BeginLogin(runService, opts); err == nil || id != "" {
			t.Fatalf("stale join started a new attempt: id=%q err=%v", id, err)
		}
		if signer.count() != 1 {
			t.Fatalf("stale join called the signer: %d", signer.count())
		}
		if id, err := f.c.BeginLogin(runService, f.options(tok2.ID, registryOwnerCode)); err == nil || id != "" || CodeOf(err) != CodeDenied {
			t.Fatalf("fresh start inside the failure window = %q, %v; want denied", id, err)
		}
		if signer.count() != 1 {
			t.Fatalf("failure window allowed a new signer call: %d", signer.count())
		}
		p.Clock.Advance(10*time.Minute + time.Second)
		signer.setFail("")
		if id, err := f.c.BeginLogin(runService, f.options(tok2.ID, registryOwnerCode)); err != nil || id == "" {
			t.Fatalf("start after the failure window: %v", err)
		}
		if view := f.waitOver(); view.State != loginStateDone {
			t.Fatalf("attempt after the failure window ended %q with %q", view.State, view.Error)
		}
	})

	t.Run("PIN readiness rechecked under admission lock", func(t *testing.T) {
		p, base := cardPortal(t)
		signer := &pinReadyTestSigner{testCardSigner: base}
		f := newToolCardFixtureWithSigner(t, p, signer, nil)
		if id, err := f.c.BeginLogin(runService, f.options(f.tok.ID, registryOwnerCode)); err == nil || id != "" || CodeOf(err) != CodeDenied {
			t.Fatalf("BeginLogin without a usable PIN = %q, %v; want denied", id, err)
		}
		if base.count() != 0 {
			t.Fatal("a missing stored PIN reached the card signer")
		}
		signer.ready = true
		if id, err := f.c.BeginLogin(runService, f.options(f.tok.ID, registryOwnerCode)); err != nil || id == "" {
			t.Fatalf("BeginLogin with a usable PIN: %v", err)
		}
		if view := f.waitOver(); view.State != loginStateDone {
			t.Fatalf("login with a usable PIN ended %q with %q", view.State, view.Error)
		}
	})
}

type pinReadyTestSigner struct {
	*testCardSigner
	ready bool
}

func (s *pinReadyTestSigner) CardPINReady() (bool, string) {
	if s.ready {
		return true, ""
	}
	return false, "pin_missing"
}

func TestAgentCardOneSharedAttemptAcrossTwoServices(t *testing.T) {
	p, signer := cardPortal(t)
	st := testStore(t)
	alpha := namedService{testService: newTestService(p), name: "alpha"}
	beta := namedService{testService: newTestService(p), name: "beta"}
	now := p.Clock.Now()
	tokens := map[string]store.Token{}
	for _, name := range []string{"alpha", "beta"} {
		if err := st.SetServiceEnabled(name, true, nil); err != nil {
			t.Fatalf("SetServiceEnabled %s: %v", name, err)
		}
		err := st.SaveLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, store.Session{
			Service: name, UserAgent: DefaultUserAgent, Cookies: []store.Cookie{},
			ExpiresAt: now.Add(time.Hour).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
			LoginPerson: true, EnrollCard: true,
		})
		if err != nil {
			t.Fatalf("SaveLogin %s: %v", name, err)
		}
		if err := st.DeleteSession(name); err != nil {
			t.Fatalf("DeleteSession %s: %v", name, err)
		}
		label := "card-" + name
		seed := "tb_card_assistant_" + name
		tok, err := st.CreateTokenWithAccess(label, HashAgentToken(seed), store.Access{
			Grants: []store.Grant{{
				Service: name, PrincipalID: registryOwnerCode, ActorID: registryOwnerCode,
			}},
			MayLogin: false,
		}, now.Unix(), nil)
		if err != nil {
			t.Fatalf("CreateTokenWithAccess %s: %v", name, err)
		}
		tokens[name] = tok
	}
	opts := testCoreOptions(st, p, alpha, beta)
	opts.Policies = testLoginPoliciesFor(alpha, beta)
	opts.Card = signer
	opts.CardServices = []string{"alpha", "beta"}
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(c.Close)
	release := p.Hold(http.MethodPost, "/auth/id/init")
	t.Cleanup(release)

	type result struct {
		name string
		id   string
		err  error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, name := range []string{"alpha", "beta"} {
		go func(name string) {
			<-start
			id, err := c.BeginLogin(name, LoginOptions{
				Method: LoginIDCard, Source: AgentCard,
				TokenID: tokens[name].ID, ExpectedPrincipal: registryOwnerCode,
			})
			results <- result{name: name, id: id, err: err}
		}(name)
	}
	close(start)
	okCount, busyCount := 0, 0
	for i := 0; i < 2; i++ {
		r := <-results
		if r.err == nil && r.id != "" {
			okCount++
			continue
		}
		if CodeOf(r.err) == CodeDenied {
			busyCount++
		}
	}
	if okCount != 1 || busyCount != 1 {
		t.Fatalf("simultaneous starts: ok=%d busy=%d, want one each", okCount, busyCount)
	}
	loggingIn := 0
	for _, name := range []string{"alpha", "beta"} {
		if status, err := c.Status(name); err == nil && status.State == StateLoggingIn {
			loggingIn++
		}
	}
	if loggingIn != 1 {
		t.Fatalf("simultaneous starts left %d logging-in services, want 1", loggingIn)
	}
	release()
}

func TestAgentCardDifferentPersonAfterNewerOwnerSessionKeepsSession(t *testing.T) {
	p, base := cardPortal(t)
	blocker := &stopBlockingSigner{inner: base, started: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(blocker.release) }) }
	t.Cleanup(release)
	f := newToolCardFixtureWithSigner(t, p, blocker, nil)
	p.AddPerson(finishOtherID, finishOtherName)
	p.SetCard(finishOtherID, base.cert)
	if id, err := f.c.BeginLogin(runService, f.options(f.tok.ID, registryOwnerCode)); err != nil || id == "" {
		t.Fatalf("BeginLogin: %v", err)
	}
	select {
	case <-blocker.started:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("the assistant card attempt did not reach the signer")
	}
	now := p.Clock.Now()
	value := p.NewSession(registryOwnerCode)
	err := f.st.SaveLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, store.Session{
		Service: runService, UserAgent: DefaultUserAgent,
		Cookies: []store.Cookie{{
			Name: "__Host-SESSION", Value: value, Domain: "portal.test",
			HostOnly: true, Path: "/", Secure: true, HTTPOnly: true, Expires: now.Add(time.Hour).Unix(),
		}},
		ExpiresAt: now.Add(time.Hour).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix() + 1,
		AuthAt: now.Unix() + 1, LoginPerson: true,
	})
	if err != nil {
		t.Fatalf("saving the newer owner session: %v", err)
	}
	release()
	view := f.waitOver()
	if view.State != loginStateFailed {
		t.Fatalf("different-person attempt ended %q, want failed", view.State)
	}
	if _, ok := storedRow(t, f.st); !ok {
		t.Fatal("the guarded different-person stop deleted the newer owner session")
	}
	expectCardState(t, "after different person with newer session", cardStateOf(t, f.st, runService),
		registryOwnerCode, "enrolled", "")
}

func TestCheckStoredSessionSerializedWithWorker(t *testing.T) {
	newConnected := func(t *testing.T) (*Core, *fakeportal.Portal, *store.Store) {
		t.Helper()
		p, base := cardPortal(t)
		p.SetTTL(15 * time.Minute)
		st := testStore(t)
		if err := st.SetServiceEnabled(runService, true, nil); err != nil {
			t.Fatalf("SetServiceEnabled: %v", err)
		}
		now := p.Clock.Now()
		value := p.NewSession(registryOwnerCode)
		err := st.SaveLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, store.Session{
			Service: runService, UserAgent: DefaultUserAgent,
			Cookies: []store.Cookie{{
				Name: "__Host-SESSION", Value: value, Domain: "portal.test",
				HostOnly: true, Path: "/", Secure: true, HTTPOnly: true, Expires: now.Add(time.Hour).Unix(),
			}},
			ExpiresAt: now.Add(time.Hour).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
			LoginPerson: true, EnrollCard: true,
		})
		if err != nil {
			t.Fatalf("SaveLogin: %v", err)
		}
		def := newTestService(p)
		opts := testCoreOptions(st, p, def)
		opts.Policies = testLoginPoliciesFor(def)
		opts.Card = base
		opts.CardServices = []string{runService}
		c, err := New(opts)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if err := c.Start(); err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(c.Close)
		if err := c.Enable(runService, "admin"); err != nil {
			t.Fatalf("Enable: %v", err)
		}
		fakeportal.Eventually(t, func() bool { return stateOf(testSvc(t, c)) == StateConnected })
		return c, p, st
	}

	t.Run("held portal operation", func(t *testing.T) {
		c, p, _ := newConnected(t)
		started := make(chan struct{})
		release := make(chan struct{})
		runDone := make(chan error, 1)
		go func() {
			_, _, err := c.Run(context.Background(), runService, "", RunHooks{},
				func(ctx context.Context, op *Op) (any, error) {
					close(started)
					<-release
					return "ok", nil
				})
			runDone <- err
		}()
		<-started
		p.ResetRequests()
		checkCh := make(chan struct {
			live bool
			err  error
		}, 1)
		go func() {
			live, err := c.CheckStoredSession(context.Background(), runService)
			checkCh <- struct {
				live bool
				err  error
			}{live, err}
		}()
		svc := testSvc(t, c)
		fakeportal.Eventually(t, func() bool {
			svc.mu.Lock()
			defer svc.mu.Unlock()
			return len(svc.cardChecks) > 0 || svc.cardCheckCurrent != nil
		})
		fakeportal.Never(t, func() bool {
			return countRequests(p, http.MethodGet, "/sso/token-info") != 0
		})
		close(release)
		select {
		case err := <-runDone:
			if err != nil {
				t.Fatalf("held operation returned %v", err)
			}
		case <-time.After(1500 * time.Millisecond):
			t.Fatal("held operation did not finish")
		}
		select {
		case got := <-checkCh:
			if got.err != nil || !got.live {
				t.Fatalf("serialized check = %v, %v; want true, nil", got.live, got.err)
			}
		case <-time.After(1500 * time.Millisecond):
			t.Fatal("serialized check did not finish")
		}
		if got := countRequests(p, http.MethodGet, "/sso/token-info"); got != 1 {
			t.Fatalf("session checks = %d, want one after the operation", got)
		}
	})

	t.Run("held refresh", func(t *testing.T) {
		c, p, _ := newConnected(t)
		releaseRefresh := p.Hold(http.MethodGet, "/sso/refresh")
		t.Cleanup(releaseRefresh)
		p.Clock.Advance(10 * time.Minute)
		p.WaitRequest(t, http.MethodGet, "/sso/refresh")
		p.ResetRequests()
		checkCh := make(chan struct {
			live bool
			err  error
		}, 1)
		go func() {
			live, err := c.CheckStoredSession(context.Background(), runService)
			checkCh <- struct {
				live bool
				err  error
			}{live, err}
		}()
		svc := testSvc(t, c)
		fakeportal.Eventually(t, func() bool {
			svc.mu.Lock()
			defer svc.mu.Unlock()
			return len(svc.cardChecks) > 0 || svc.cardCheckCurrent != nil
		})
		fakeportal.Never(t, func() bool {
			return countRequests(p, http.MethodGet, "/sso/token-info") != 0
		})
		releaseRefresh()
		select {
		case got := <-checkCh:
			if got.err != nil || !got.live {
				t.Fatalf("check beside refresh = %v, %v; want true, nil", got.live, got.err)
			}
		case <-time.After(1500 * time.Millisecond):
			t.Fatal("check beside refresh did not finish")
		}
	})

	t.Run("simultaneous checks serialize", func(t *testing.T) {
		c, p, _ := newConnected(t)
		p.ResetRequests()
		const n = 4
		results := make(chan error, n)
		for i := 0; i < n; i++ {
			go func() {
				live, err := c.CheckStoredSession(context.Background(), runService)
				if err != nil {
					results <- err
					return
				}
				if !live {
					results <- errors.New("check reported not live")
					return
				}
				results <- nil
			}()
		}
		for i := 0; i < n; i++ {
			select {
			case err := <-results:
				if err != nil {
					t.Fatalf("simultaneous check: %v", err)
				}
			case <-time.After(1500 * time.Millisecond):
				t.Fatal("simultaneous checks did not finish")
			}
		}
		if got := countRequests(p, http.MethodGet, "/sso/token-info"); got != n {
			t.Fatalf("simultaneous check requests = %d, want %d", got, n)
		}
	})
}

func TestCheckStoredSessionDeleteSessionFailure(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(registryOwnerCode, registryOwnerName)
	dir := filepath.Join(t.TempDir(), "state")
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.SetServiceEnabled(runService, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	now := p.Clock.Now()
	err = st.SaveLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, store.Session{
		Service: runService, UserAgent: DefaultUserAgent, Cookies: []store.Cookie{},
		ExpiresAt: now.Add(-time.Hour).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
		LoginPerson: true,
	})
	if err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := db.Exec(`CREATE TRIGGER block_session_delete BEFORE DELETE ON sessions BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
		db.Close()
		t.Fatalf("installing the failing delete trigger: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("closing trigger db: %v", err)
	}
	st2, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = st2.Close() })
	def := newTestService(p)
	opts := testCoreOptions(st2, p, def)
	opts.Policies = testLoginPoliciesFor(def)
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(c.Close)
	live, err := c.CheckStoredSession(context.Background(), runService)
	if live || err == nil || err.Error() != "upstream_failure: could not check the session" {
		t.Fatalf("CheckStoredSession with a failing session delete = %v, %v; want fixed upstream error", live, err)
	}
}

func TestCheckStoredSessionRecoveringInconclusiveAfterEstimate(t *testing.T) {
	p, signer := cardPortal(t)
	st := testStore(t)
	if err := st.SetServiceEnabled(runService, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	now := p.Clock.Now()
	value := p.NewSession(registryOwnerCode)
	err := st.SaveLogin(store.Principal{ID: registryOwnerCode, Name: registryOwnerName}, store.Session{
		Service: runService, UserAgent: DefaultUserAgent,
		Cookies: []store.Cookie{{
			Name: "__Host-SESSION", Value: value, Domain: "portal.test",
			HostOnly: true, Path: "/", Secure: true, HTTPOnly: true, Expires: now.Add(time.Hour).Unix(),
		}},
		ExpiresAt: now.Add(5 * time.Minute).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
		LoginPerson: true, EnrollCard: true,
	})
	if err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	def := newTestService(p)
	policy := estimateRenewPolicy(t, def)
	opts := testCoreOptions(st, p, def)
	opts.Policies = map[string]Policy{def.Name(): policy}
	opts.Card = signer
	opts.CardServices = []string{runService}
	p.FailNext(http.MethodGet, "/sso/token-info", http.StatusInternalServerError, "")
	c, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(c.Close)
	svc := testSvc(t, c)
	fakeportal.Eventually(t, func() bool {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		return svc.state == StateRecovering && !svc.recoverRetryAt.IsZero()
	})
	p.ResetRequests()
	p.FailNext(http.MethodGet, "/sso/token-info", http.StatusInternalServerError, "")
	release := p.Hold(http.MethodGet, "/sso/token-info")
	t.Cleanup(release)
	type checkResult struct {
		live bool
		err  error
	}
	ch := make(chan checkResult, 1)
	go func() {
		live, err := c.CheckStoredSession(context.Background(), runService)
		ch <- checkResult{live, err}
	}()
	fakeportal.Eventually(t, func() bool {
		return countRequests(p, http.MethodGet, "/sso/token-info") >= 1
	})
	p.Clock.Advance(6 * time.Minute)
	release()
	var got checkResult
	select {
	case got = <-ch:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("CheckStoredSession did not finish")
	}
	if got.live || got.err == nil || got.err.Error() != "upstream_failure: could not check the session" {
		t.Fatalf("inconclusive recovering check = %v, %v; want fixed failure", got.live, got.err)
	}
	if signer.count() != 0 {
		t.Fatalf("inconclusive recovering check called the signer %d time(s)", signer.count())
	}
	if view := loginOf(c); view.AttemptID != "" {
		t.Fatal("inconclusive recovering check started a login attempt")
	}
	expectCardState(t, "after inconclusive recovering check", cardStateOf(t, st, runService),
		registryOwnerCode, "enrolled", "")
}

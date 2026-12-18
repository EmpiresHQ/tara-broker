package router

import (
	"bytes"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The identities the tokens in these tests are granted. A grant names the
// principal it was made for and the actor it may act as; the principal is
// SELF and tokenChildA is one child.
const (
	tokenPrincipal = "actor-mari"
	tokenChildA    = "actor-jaan"
)

// tokenTestNow is the time the fixture's clock stands at.
var tokenTestNow = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// validToken returns a well-formed token that is in no store: the caller gets
// the string and its hash, and never stores it.
func validToken(t *testing.T) (token string, hash []byte) {
	t.Helper()
	token, hash, err := tara.NewAgentToken()
	if err != nil {
		t.Fatalf("NewAgentToken: %v", err)
	}
	return token, hash
}

// openTestStore opens a store in a temporary directory and closes it when the
// test ends.
func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// newTokenRouter is a router over an empty fake broker and the given store. Its
// clock stands still at tokenTestNow.
func newTokenRouter(t *testing.T, s *store.Store) *Router {
	t.Helper()
	r, err := New(Options{
		Broker: taratest.NewFakeBroker(),
		Store:  s,
		Clock:  fakeportal.NewFakeClock(tokenTestNow),
		Hosts:  []string{"127.0.0.1:8787"},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if r == nil {
		t.Fatal("New returned no router and no error")
	}
	return r
}

// newTokenFixture opens a store with a router over it.
func newTokenFixture(t *testing.T) (*Router, *store.Store) {
	t.Helper()
	s := openTestStore(t)
	return newTokenRouter(t, s), s
}

// storeToken stores a token with the given label and grants and returns the
// token string and the stored row. The string is never printed by a test.
func storeToken(t *testing.T, s *store.Store, label string, grants []store.Grant) (string, store.Token) {
	t.Helper()
	token, hash := validToken(t)
	tok, err := s.CreateToken(label, hash, grants, tokenTestNow.Unix(), nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	return token, tok
}

// principalGrants are the grants a token for the principal itself carries: one
// for the principal and one for the first child. The store returns them ordered
// by service, principal and actor, so they are listed in that order.
func principalGrants() []store.Grant {
	return []store.Grant{
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChildA},
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal},
	}
}

// TestResolveValid: a token that is stored and not revoked resolves to the
// agent the store knows, with its label, its hash and all its grants.
func TestResolveValid(t *testing.T) {
	r, s := newTokenFixture(t)
	token, tok := storeToken(t, s, "laptop", principalGrants())

	a, ok, err := r.resolve(token)
	if err != nil {
		t.Fatalf("resolve of a stored token: %v", err)
	}
	if !ok {
		t.Fatal("resolve of a stored token reported no agent")
	}
	if a.tokenID != tok.ID {
		t.Errorf("tokenID = %d, want %d", a.tokenID, tok.ID)
	}
	if a.label != "laptop" {
		t.Errorf("label = %q, want %q", a.label, "laptop")
	}
	if !bytes.Equal(a.hash, tara.HashAgentToken(token)) {
		t.Error("hash is not the SHA-256 of the token")
	}
	if want := principalGrants(); !reflect.DeepEqual(a.grants, want) {
		t.Errorf("grants = %v, want %v", a.grants, want)
	}
}

// TestResolveRevoked: the store keeps a revoked token's row, so resolve has to
// report no agent rather than hand out a token the owner took away.
func TestResolveRevoked(t *testing.T) {
	r, s := newTokenFixture(t)
	token, tok := storeToken(t, s, "laptop", principalGrants())
	if _, ok, err := r.resolve(token); err != nil || !ok {
		t.Fatalf("resolve of the token before it was revoked: ok = %v, err = %v", ok, err)
	}
	if err := s.RevokeToken(tok.ID, tokenTestNow.Unix(), nil); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}

	a, ok, err := r.resolve(token)
	if err != nil {
		t.Fatalf("resolve of a revoked token returned an error: %v", err)
	}
	if ok {
		t.Fatal("resolve accepted a revoked token")
	}
	if a.tokenID != 0 {
		t.Errorf("tokenID = %d, want 0 for a revoked token", a.tokenID)
	}
	if a.label != "" {
		t.Errorf("label = %q, want the empty label of no agent", a.label)
	}
	if a.hash != nil {
		t.Errorf("hash = %v, want none for a revoked token", a.hash)
	}
	if a.grants != nil {
		t.Errorf("grants = %v, want none for a revoked token", a.grants)
	}
}

// TestResolveUnknown: a well-formed token that was never stored resolves to no
// agent, and that is not an error: a stranger's token is turned away, not
// reported as a broken database.
func TestResolveUnknown(t *testing.T) {
	r, s := newTokenFixture(t)
	// A stored token is the contrast: whatever the unknown one runs into is
	// not how every string is treated.
	stored, _ := storeToken(t, s, "laptop", principalGrants())
	if _, ok, err := r.resolve(stored); err != nil || !ok {
		t.Fatalf("resolve of a stored token: ok = %v, err = %v", ok, err)
	}

	token, _ := validToken(t)

	a, ok, err := r.resolve(token)
	if err != nil {
		t.Fatalf("resolve of an unknown token returned an error: %v", err)
	}
	if ok {
		t.Fatal("resolve accepted a token that was never stored")
	}
	if a.tokenID != 0 {
		t.Errorf("tokenID = %d, want 0 for an unknown token", a.tokenID)
	}
	if a.grants != nil {
		t.Errorf("grants = %v, want none for an unknown token", a.grants)
	}
}

// TestResolveMalformedSkipsDatabase: a string that cannot be a token is
// rejected before any query. The store is closed, so a lookup would fail; the
// malformed strings must still report no agent and no error, while a
// well-formed token has to show that the closed store is really noticed.
func TestResolveMalformedSkipsDatabase(t *testing.T) {
	r, s := newTokenFixture(t)
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	malformed := []struct {
		name  string
		token string
	}{
		{"empty", ""},
		{"prefix only", "tb_"},
		{"one byte short", "tb_" + strings.Repeat("A", 42)},
		{"one byte long", "tb_" + strings.Repeat("A", 44)},
		{"no prefix", strings.Repeat("A", 46)},
		{"wrong case prefix", "TB_" + strings.Repeat("A", 43)},
	}
	for _, c := range malformed {
		t.Run(c.name, func(t *testing.T) {
			a, ok, err := r.resolve(c.token)
			if err != nil {
				t.Fatalf("resolve of a malformed token returned an error: %v", err)
			}
			if ok {
				t.Fatal("resolve accepted a malformed token")
			}
			if a.tokenID != 0 || a.label != "" || a.hash != nil || a.grants != nil {
				t.Error("resolve of a malformed token returned a non-empty agent")
			}
		})
	}

	// The closed store is the proof that the cases above skipped it.
	if _, ok, err := r.resolve("tb_" + strings.Repeat("A", 43)); ok || err == nil {
		t.Fatalf("resolve of a well-formed token over a closed store: ok = %v, err = %v", ok, err)
	}
}

// TestReloadAfterRevoke: reload reads the token again, so it sees a revocation
// that happened after the agent was resolved; before that it finds the same
// agent again.
func TestReloadAfterRevoke(t *testing.T) {
	r, s := newTokenFixture(t)
	token, tok := storeToken(t, s, "laptop", principalGrants())

	a, ok, err := r.resolve(token)
	if err != nil || !ok {
		t.Fatalf("resolve of a stored token: ok = %v, err = %v", ok, err)
	}

	// The agent handed to reload carries the grants the store gave resolve. If
	// reload reused them instead of reading them again, the wrong grant below
	// would come back and the comparison would catch it.
	a.grants[0].ActorID = "stale"

	fresh, ok, err := r.reload(a)
	if err != nil {
		t.Fatalf("reload of a live token returned an error: %v", err)
	}
	if !ok {
		t.Fatal("reload of a live token reported no agent")
	}
	if fresh.tokenID != tok.ID {
		t.Errorf("tokenID = %d, want %d", fresh.tokenID, tok.ID)
	}
	if fresh.label != "laptop" {
		t.Errorf("label = %q, want %q", fresh.label, "laptop")
	}
	if want := principalGrants(); !reflect.DeepEqual(fresh.grants, want) {
		t.Errorf("grants = %v, want %v", fresh.grants, want)
	}

	if err := s.RevokeToken(tok.ID, tokenTestNow.Unix(), nil); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}

	fresh, ok, err = r.reload(a)
	if err != nil {
		t.Fatalf("reload of a revoked token returned an error: %v", err)
	}
	if ok {
		t.Fatal("reload accepted a revoked token")
	}
	if fresh.tokenID != 0 || fresh.label != "" || fresh.grants != nil {
		t.Error("reload of a revoked token returned a non-empty agent")
	}
}

// TestEffectiveGrantReload: resolution and reload both read effective grants,
// so a dormant selector is absent, its expansion appears after the verified
// login, and disabling the service, reopening it without a fresh login, or
// revoking the token removes the expanded grant again.
func TestEffectiveGrantReload(t *testing.T) {
	setup := func(s *store.Store) []store.Grant {
		seedRuleLogin(t, s)
		seedRuleRoster(t, s, ruleActorRows())
		return []store.Grant{{Service: testProviderName, Selector: store.GrantSelf}}
	}
	f := newCallFixtureWithSetup(t, ruleBroker(), []service.Provider{testProvider{}}, setup)

	a, ok, err := f.r.resolve(f.token)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if !ok {
		t.Fatal("resolve returned no agent for a live token")
	}
	if len(a.grants) != 1 {
		t.Fatalf("resolved agent has %d grants, want 1 expanded self grant", len(a.grants))
	}
	expectResolvedGrant(t, "resolved", a.grants[0], ruleOwnerCode, false, nil)

	fresh, ok, err := f.r.reload(a)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !ok {
		t.Fatal("reload returned no agent for a live token")
	}
	if len(fresh.grants) != 1 {
		t.Fatalf("reloaded agent has %d grants, want 1 expanded self grant", len(fresh.grants))
	}
	expectResolvedGrant(t, "reloaded", fresh.grants[0], ruleOwnerCode, false, nil)

	// Disabling the service removes the confirmed scope, so the selector no
	// longer expands and the agent may not call the service at all.
	if err := f.s.SetServiceEnabled(testProviderName, false, nil); err != nil {
		t.Fatalf("SetServiceEnabled false: %v", err)
	}
	fresh, ok, err = f.r.reload(a)
	if err != nil {
		t.Fatalf("reload after disable: %v", err)
	}
	if !ok {
		t.Fatal("reload after disable returned no agent for a live token")
	}
	if len(fresh.grants) != 0 {
		t.Fatalf("reload after disable returned %d grants, want none", len(fresh.grants))
	}
	res := f.call(toolCall, callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, ""))
	if !res.IsError {
		t.Fatal("a call succeeded after the service was disabled")
	}
	if got, want := resultText(t, res), "denied: no access to this service"; got != want {
		t.Errorf("call answer after disable = %q, want %q", got, want)
	}

	// Enabling again without a fresh verified login does not restore a scope.
	if err := f.s.SetServiceEnabled(testProviderName, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled true: %v", err)
	}
	fresh, ok, err = f.r.reload(a)
	if err != nil {
		t.Fatalf("reload after enable: %v", err)
	}
	if !ok {
		t.Fatal("reload after enable returned no agent for a live token")
	}
	if len(fresh.grants) != 0 {
		t.Fatalf("reload after enable without login returned %d grants, want none", len(fresh.grants))
	}

	// A fresh verified login restores the scope and the expansion.
	seedRuleLogin(t, f.s)
	fresh, ok, err = f.r.reload(a)
	if err != nil {
		t.Fatalf("reload after re-login: %v", err)
	}
	if !ok {
		t.Fatal("reload after re-login returned no agent for a live token")
	}
	if len(fresh.grants) != 1 {
		t.Fatalf("reload after re-login returned %d grants, want 1 expanded self grant", len(fresh.grants))
	}
	expectResolvedGrant(t, "reloaded after re-login", fresh.grants[0], ruleOwnerCode, false, nil)

	// Revoking the token removes the agent and its grants at reload.
	tok := f.tokenRow()
	if err := f.s.RevokeToken(tok.ID, tokenTestNow.Unix(), nil); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	fresh, ok, err = f.r.reload(a)
	if err != nil {
		t.Fatalf("reload after revoke: %v", err)
	}
	if ok {
		t.Fatal("reload accepted a revoked token")
	}
	if fresh.tokenID != 0 || fresh.label != "" || fresh.grants != nil {
		t.Error("reload of a revoked token returned a non-empty agent")
	}
	if _, ok, err := f.r.resolve(f.token); err != nil || ok {
		t.Fatalf("resolve after revoke: ok = %v, err = %v", ok, err)
	}
}

// TestAgentByHashRechecksToken: reading the token and its effective grants are
// two store reads, so a revocation and roster discovery between them could
// otherwise hand out newly granted identities. The token is read again after
// the grants and a missing, revoked or replaced token is rejected, while a
// storage failure is propagated.
func TestAgentByHashRechecksToken(t *testing.T) {
	t.Run("revocation and discovery between the reads", func(t *testing.T) {
		setup := func(s *store.Store) []store.Grant {
			seedRuleLogin(t, s)
			seedRuleRoster(t, s, []store.ActorRow{ruleOwnerRow()})
			return []store.Grant{{Service: testProviderName, Selector: store.GrantAllRepresented}}
		}
		f := newCallFixtureWithSetup(t, ruleBroker(), []service.Provider{testProvider{}}, setup)
		tok := f.tokenRow()

		before, ok, err := f.r.resolve(f.token)
		if err != nil {
			t.Fatalf("resolve before the sequence: %v", err)
		}
		if !ok {
			t.Fatal("resolve before the sequence returned no agent")
		}
		if len(before.grants) != 0 {
			t.Fatalf("before the sequence the agent had %d grants, want none", len(before.grants))
		}

		interleaved := false
		a, ok, err := agentByHashWith(tara.HashAgentToken(f.token), f.s.FindToken,
			func(tokenID int64) ([]store.Grant, error) {
				if tokenID != tok.ID {
					t.Fatal("effective grants asked for a different token id")
				}
				if err := f.s.RevokeToken(tok.ID, tokenTestNow.Unix(), nil); err != nil {
					t.Fatalf("RevokeToken: %v", err)
				}
				seedRuleRoster(t, f.s, ruleActorRows())
				interleaved = true
				return f.s.EffectiveGrants(tokenID)
			})
		if err != nil {
			t.Fatalf("agentByHashWith: %v", err)
		}
		if !interleaved {
			t.Fatal("the revocation and discovery did not run between the two reads")
		}
		if ok {
			t.Fatal("a token revoked between the token and grant reads was accepted")
		}
		if len(a.grants) != 0 {
			t.Fatalf("the rejected agent still carries %d grants", len(a.grants))
		}
		if a.tokenID != 0 || a.label != "" || a.hash != nil {
			t.Error("the rejected agent is not empty")
		}
	})

	tok := store.Token{ID: 7, Label: "laptop"}
	grants := []store.Grant{{Service: "health", PrincipalID: "p", ActorID: "p"}}

	t.Run("mismatched token id on recheck", func(t *testing.T) {
		calls := 0
		a, ok, err := agentByHashWith([]byte{0x01},
			func([]byte) (store.Token, error) {
				calls++
				if calls == 1 {
					return tok, nil
				}
				return store.Token{ID: tok.ID + 1, Label: "replacement"}, nil
			},
			func(int64) ([]store.Grant, error) { return grants, nil })
		if err != nil {
			t.Fatalf("agentByHashWith: %v", err)
		}
		if calls != 2 {
			t.Errorf("FindToken was called %d times, want 2: the token is rechecked", calls)
		}
		if ok {
			t.Fatal("a replaced token id was accepted")
		}
		if a.tokenID != 0 || a.label != "" || a.grants != nil {
			t.Error("the rejected agent is not empty")
		}
	})

	t.Run("missing token on recheck", func(t *testing.T) {
		calls := 0
		a, ok, err := agentByHashWith([]byte{0x02},
			func([]byte) (store.Token, error) {
				calls++
				if calls == 1 {
					return tok, nil
				}
				return store.Token{}, store.ErrNotFound
			},
			func(int64) ([]store.Grant, error) { return grants, nil })
		if err != nil {
			t.Fatalf("agentByHashWith: %v", err)
		}
		if calls != 2 {
			t.Errorf("FindToken was called %d times, want 2: the token is rechecked", calls)
		}
		if ok {
			t.Fatal("a token missing on recheck was accepted")
		}
		if a.tokenID != 0 || a.label != "" || a.grants != nil {
			t.Error("the rejected agent is not empty")
		}
	})

	t.Run("storage error on recheck", func(t *testing.T) {
		boom := errors.New("storage read failed")
		calls := 0
		a, ok, err := agentByHashWith([]byte{0x03},
			func([]byte) (store.Token, error) {
				calls++
				if calls == 1 {
					return tok, nil
				}
				return store.Token{}, boom
			},
			func(int64) ([]store.Grant, error) { return grants, nil })
		if calls != 2 {
			t.Errorf("FindToken was called %d times, want 2: the token is rechecked", calls)
		}
		if !errors.Is(err, boom) {
			t.Error("the storage error of the recheck was not propagated")
		}
		if ok {
			t.Fatal("a token whose recheck failed was accepted")
		}
		if a.tokenID != 0 || a.label != "" || a.grants != nil {
			t.Error("the failed agent is not empty")
		}
	})
}

// TestNewRequiresItsOptions: New refuses options it cannot work with instead of
// failing on a request later, and hands back no router together with the error.
func TestNewRequiresItsOptions(t *testing.T) {
	s := openTestStore(t)
	broker := taratest.NewFakeBroker()
	clock := fakeportal.NewFakeClock(tokenTestNow)

	valid := func() Options {
		return Options{
			Broker: broker,
			Store:  s,
			Clock:  clock,
			Hosts:  []string{"127.0.0.1:8787"},
		}
	}

	if _, err := New(valid()); err != nil {
		t.Fatalf("New with every option set: %v", err)
	}

	cases := []struct {
		name    string
		breakIt func(*Options)
	}{
		{"no broker", func(o *Options) { o.Broker = nil }},
		{"no store", func(o *Options) { o.Store = nil }},
		{"no clock", func(o *Options) { o.Clock = nil }},
		{"no hosts", func(o *Options) { o.Hosts = nil }},
		{"empty hosts", func(o *Options) { o.Hosts = []string{} }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			opt := valid()
			c.breakIt(&opt)

			r, err := New(opt)
			if err == nil {
				t.Fatalf("New accepted options with %s", c.name)
			}
			if r != nil {
				t.Errorf("New returned a router together with the error for %s", c.name)
			}
		})
	}
}

// TestResolveMayLogin: the MayLogin flag is carried through both resolve and
// reload, so a caller that lost the opt-in is refused even if it was resolved
// a moment earlier with the flag set.
func TestResolveMayLogin(t *testing.T) {
	r, s := newTokenFixture(t)

	token, hash := validToken(t)
	tok, err := s.CreateTokenWithAccess("with-login", hash,
		store.Access{Grants: principalGrants(), MayLogin: true}, tokenTestNow.Unix(), nil)
	if err != nil {
		t.Fatalf("CreateTokenWithAccess: %v", err)
	}
	a, ok, err := r.resolve(token)
	if err != nil {
		t.Fatal("resolve of a MayLogin token failed")
	}
	if !ok {
		t.Fatal("resolve of a MayLogin token reported no agent")
	}
	if !a.mayLogin {
		t.Error("resolve did not carry the token's MayLogin flag")
	}

	if err := s.ReplaceAccess(tok.ID, store.Access{Grants: principalGrants(), MayLogin: false},
		tokenTestNow.Unix(), nil); err != nil {
		t.Fatalf("ReplaceAccess: %v", err)
	}
	fresh, ok, err := r.reload(a)
	if err != nil {
		t.Fatal("reload after removing MayLogin failed")
	}
	if !ok {
		t.Fatal("reload after removing MayLogin reported no agent")
	}
	if fresh.mayLogin {
		t.Error("reload did not clear the removed MayLogin flag")
	}

	if err := s.ReplaceAccess(tok.ID, store.Access{Grants: principalGrants(), MayLogin: true},
		tokenTestNow.Unix(), nil); err != nil {
		t.Fatalf("ReplaceAccess: %v", err)
	}
	fresh, ok, err = r.reload(a)
	if err != nil {
		t.Fatal("reload after granting MayLogin failed")
	}
	if !ok {
		t.Fatal("reload after granting MayLogin reported no agent")
	}
	if !fresh.mayLogin {
		t.Error("reload did not carry the newly granted MayLogin flag")
	}

	plain, _ := storeToken(t, s, "plain", principalGrants())
	defaultAgent, ok, err := r.resolve(plain)
	if err != nil || !ok {
		t.Fatal("resolve of a plain token failed")
	}
	if defaultAgent.mayLogin {
		t.Error("resolve reported MayLogin true for a default token")
	}
}

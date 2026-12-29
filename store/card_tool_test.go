package store

import (
	"errors"
	"path/filepath"
	"testing"
)

const cardToolTestCode = "60001019906"

func newCardToolStore(t *testing.T) (*Store, Token, int64) {
	t.Helper()
	s := openUnlockedTest(t)
	seedAdminSetup(t, s)
	if err := s.SetServiceEnabled("health", true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	seedPrincipal(t, s, "health", cardToolTestCode, "Mari Maasikas", 100, "")
	if err := s.DeleteSession("health"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	personID, err := s.LoginPerson("health", cardToolTestCode)
	if err != nil || personID <= 0 {
		t.Fatalf("LoginPerson: %d, %v", personID, err)
	}
	tok, err := s.CreateTokenWithAccess("card-tool", testTokenHash(120), Access{
		Grants: []Grant{{
			Service: "health", PrincipalID: cardToolTestCode, ActorID: cardToolTestCode,
		}},
		MayLogin: false,
	}, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateTokenWithAccess: %v", err)
	}
	if err := s.SetCardState("health", CardState{Owner: cardToolTestCode, State: "enrolled"}); err != nil {
		t.Fatalf("SetCardState: %v", err)
	}
	return s, tok, personID
}

func TestCanCardLoginWithoutMayLogin(t *testing.T) {
	s, tok, _ := newCardToolStore(t)
	allowed, err := s.CanCardLogin(tok.ID, "health", cardToolTestCode)
	if err != nil || !allowed {
		t.Fatalf("CanCardLogin without MayLogin = %v, %v; want true, nil", allowed, err)
	}
	mayLogin, err := s.CanLogin(tok.ID, "health", cardToolTestCode)
	if err != nil || mayLogin {
		t.Fatalf("CanLogin without MayLogin = %v, %v; want false, nil", mayLogin, err)
	}

	if allowed, err := s.CanCardLogin(tok.ID, "health", "51111111111"); err != nil || allowed {
		t.Fatalf("CanCardLogin with another principal = %v, %v; want false, nil", allowed, err)
	}
	if err := s.ReplaceAccess(tok.ID, Access{Grants: nil, MayLogin: false}, tokenTestAt+1, nil); err != nil {
		t.Fatalf("ReplaceAccess: %v", err)
	}
	if allowed, err := s.CanCardLogin(tok.ID, "health", cardToolTestCode); err != nil || allowed {
		t.Fatalf("CanCardLogin without a grant = %v, %v; want false, nil", allowed, err)
	}
	if err := s.ReplaceAccess(tok.ID, Access{Grants: []Grant{{
		Service: "health", PrincipalID: cardToolTestCode, ActorID: cardToolTestCode,
	}}, MayLogin: false}, tokenTestAt+2, nil); err != nil {
		t.Fatalf("ReplaceAccess restore: %v", err)
	}
	if err := s.SetServiceEnabled("health", false, nil); err != nil {
		t.Fatalf("SetServiceEnabled off: %v", err)
	}
	if allowed, err := s.CanCardLogin(tok.ID, "health", cardToolTestCode); err != nil || allowed {
		t.Fatalf("CanCardLogin on a disabled service = %v, %v; want false, nil", allowed, err)
	}
	if err := s.SetServiceEnabled("health", true, nil); err != nil {
		t.Fatalf("SetServiceEnabled on: %v", err)
	}
	if err := s.SetCardState("health", CardState{Owner: cardToolTestCode, State: "enrolled"}); err != nil {
		t.Fatalf("SetCardState restore: %v", err)
	}
	if err := s.RevokeToken(tok.ID, tokenTestAt+3, nil); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if allowed, err := s.CanCardLogin(tok.ID, "health", cardToolTestCode); err != nil || allowed {
		t.Fatalf("CanCardLogin of a revoked token = %v, %v; want false, nil", allowed, err)
	}
}

func TestSaveAgentCardLoginCommitsAndRechecksGrant(t *testing.T) {
	s, tok, personID := newCardToolStore(t)
	sess := Session{
		Service: "health", UserAgent: "assistant-card", Cookies: testCookies(),
		ExpiresAt: 900, RefreshedAt: 800, CreatedAt: 700,
		LoginPerson: true, ExpectedPersonID: personID,
	}
	p := Principal{ID: cardToolTestCode, Name: "Mari Maasikas"}
	if err := s.SaveAgentCardLogin(p, sess, tok.ID); err != nil {
		t.Fatalf("SaveAgentCardLogin: %v", err)
	}
	got, err := s.LoadSession("health")
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if diff := sessionDiff(got, sess); len(diff) > 0 {
		t.Fatalf("saved assistant card session differs: %v", diff)
	}
	cs, err := s.CardState("health")
	if err != nil || cs.State != "enrolled" || cs.Owner != cardToolTestCode {
		t.Fatalf("card state after save = %+v, %v", cs, err)
	}

	if err := s.DeleteSession("health"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if err := s.ReplaceAccess(tok.ID, Access{Grants: nil, MayLogin: false}, tokenTestAt+1, nil); err != nil {
		t.Fatalf("ReplaceAccess: %v", err)
	}
	if err := s.SaveAgentCardLogin(p, sess, tok.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SaveAgentCardLogin after grant removal = %v, want ErrNotFound", err)
	}
	if _, err := s.LoadSession("health"); !errors.Is(err, ErrNotFound) {
		t.Fatal("a refused assistant card save stored a session")
	}
}

func TestSaveAgentCardLoginRefusesStateAndOwnerMismatch(t *testing.T) {
	cases := []struct {
		name  string
		state CardState
	}{
		{"off", CardState{State: "off"}},
		{"suspended", CardState{Owner: cardToolTestCode, State: "suspended", Stop: "wrong_pin"}},
		{"other owner", CardState{Owner: "51111111111", State: "enrolled"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, tok, personID := newCardToolStore(t)
			if err := s.SetCardState("health", tc.state); err != nil {
				t.Fatalf("SetCardState: %v", err)
			}
			sess := Session{
				Service: "health", UserAgent: "assistant-card", Cookies: testCookies(),
				ExpiresAt: 900, RefreshedAt: 800, CreatedAt: 700,
				LoginPerson: true, ExpectedPersonID: personID,
			}
			if err := s.SaveAgentCardLogin(Principal{ID: cardToolTestCode, Name: "Mari Maasikas"}, sess, tok.ID); !errors.Is(err, ErrNotFound) {
				t.Fatalf("SaveAgentCardLogin = %v, want ErrNotFound", err)
			}
			if _, err := s.LoadSession("health"); !errors.Is(err, ErrNotFound) {
				t.Fatal("a refused assistant card save stored a session")
			}
		})
	}
}

func TestGuardAgentCardStopWidensEnrolledAndKeepsNewerSession(t *testing.T) {
	t.Run("enrolled with no session suspends and survives reopen", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		s, err := Open(dir)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		seedAdminSetup(t, s)
		if err := s.SetServiceEnabled("health", true, nil); err != nil {
			t.Fatalf("SetServiceEnabled: %v", err)
		}
		seedPrincipal(t, s, "health", cardToolTestCode, "Mari Maasikas", 100, "")
		if err := s.SetCardState("health", CardState{Owner: cardToolTestCode, State: "enrolled"}); err != nil {
			t.Fatalf("SetCardState: %v", err)
		}
		applied, err := s.GuardAgentCardStop("health", cardToolTestCode, "wrong_pin", 1000)
		if err != nil || !applied {
			t.Fatalf("GuardAgentCardStop = %v, %v; want true, nil", applied, err)
		}
		cs, err := s.CardState("health")
		if err != nil || cs.State != "suspended" || cs.Stop != "wrong_pin" || cs.Owner != cardToolTestCode {
			t.Fatalf("card state after guarded stop = %+v, %v", cs, err)
		}
		if err := s.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		reopened, err := Open(dir)
		if err != nil {
			t.Fatalf("reopen: %v", err)
		}
		defer reopened.Close()
		cs, err = reopened.CardState("health")
		if err != nil || cs.State != "suspended" || cs.Stop != "wrong_pin" {
			t.Fatalf("card state after restart = %+v, %v", cs, err)
		}
	})

	t.Run("newer owner session wins", func(t *testing.T) {
		s, _, personID := newCardToolStore(t)
		_ = personID
		now := int64(2000)
		sess := Session{
			Service: "health", UserAgent: "owner-newer", Cookies: testCookies(),
			ExpiresAt: 3000, RefreshedAt: now, CreatedAt: now, AuthAt: now,
			LoginPerson: true,
		}
		if err := s.SaveLogin(Principal{ID: cardToolTestCode, Name: "Mari Maasikas"}, sess); err != nil {
			t.Fatalf("SaveLogin: %v", err)
		}
		applied, err := s.GuardAgentCardStop("health", cardToolTestCode, "wrong_pin", 1500)
		if err != nil || applied {
			t.Fatalf("GuardAgentCardStop with newer session = %v, %v; want false, nil", applied, err)
		}
		cs, err := s.CardState("health")
		if err != nil || cs.State != "enrolled" || cs.Stop != "" {
			t.Fatalf("card state after refused stop = %+v, %v", cs, err)
		}
		if _, err := s.LoadSession("health"); err != nil {
			t.Fatalf("a refused guarded stop deleted the newer session: %v", err)
		}
	})

	t.Run("older stale session is cleared by the stop", func(t *testing.T) {
		s, _, _ := newCardToolStore(t)
		sess := Session{
			Service: "health", UserAgent: "old-row", Cookies: testCookies(),
			ExpiresAt: 900, RefreshedAt: 100, CreatedAt: 100, AuthAt: 100,
			LoginPerson: true,
		}
		if err := s.SaveLogin(Principal{ID: cardToolTestCode, Name: "Mari Maasikas"}, sess); err != nil {
			t.Fatalf("SaveLogin: %v", err)
		}
		applied, err := s.GuardAgentCardStop("health", cardToolTestCode, "wrong_pin", 1500)
		if err != nil || !applied {
			t.Fatalf("GuardAgentCardStop with older row = %v, %v; want true, nil", applied, err)
		}
		if _, err := s.LoadSession("health"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("guarded stop left the old session row: %v", err)
		}
	})
}

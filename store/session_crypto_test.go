package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func rawSessionColumns(t *testing.T, s *Store, service string) (string, string) {
	t.Helper()
	var cookies, landing any
	if err := queryOne(s, []any{&cookies, &landing},
		`SELECT cookies, landing_value FROM sessions WHERE service = ?`, service); err != nil {
		t.Fatalf("reading raw session columns: %v", err)
	}
	cookieText, _ := cookies.(string)
	landingText, _ := landing.(string)
	return cookieText, landingText
}

func assertNoPlaintextInDB(t *testing.T, dir string, markers ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading state dir: %v", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if name != "broker.db" && !strings.HasPrefix(name, "broker.db-") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("reading %s: %v", name, err)
		}
		for _, marker := range markers {
			if marker != "" && strings.Contains(string(data), marker) {
				t.Fatalf("%s still contains a plaintext session secret", name)
			}
		}
	}
}

// TestMigrateV15ToV16Takeover upgrades a filled version-15 database, keeps
// every plaintext row untouched while locked and across a locked restart, then
// encrypts cookies and the landing value in one transaction and leaves no
// plaintext copy in the database or journal files.
func TestMigrateV15ToV16Takeover(t *testing.T) {
	const (
		cookieValue     = "SYNTHETIC-COOKIE-VALUE-9a1f"
		cookieJSON      = `[{"name":"SESSION","value":"` + cookieValue + `","domain":"portal.example","host_only":true,"path":"/","secure":true,"http_only":true,"expires":0}]`
		landingValue    = "SYNTHETIC-LANDING-SECRET-7c2d"
		otherCookie     = "SYNTHETIC-OTHER-COOKIE-4b8e"
		otherCookieJSON = `[{"name":"SESSION","value":"` + otherCookie + `","domain":"portal.example","host_only":true,"path":"/","secure":true,"http_only":true,"expires":0}]`
		userAgent       = "Mozilla/5.0 (v15 fixture)"
	)
	dir := legacyDir(t, 15, func(db *sql.DB) {
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := db.Exec(query, args...); err != nil {
				t.Fatalf("seeding version-15 database: %v", err)
			}
		}
		exec(`INSERT INTO admin(id, password_hash, updated_at) VALUES(1, 'synthetic-hash', 1700000000)`)
		exec(`INSERT INTO services(name, enabled, card_owner, card_state) VALUES('health', 1, ?, 'enrolled')`, identityOwnerCode)
		exec(`INSERT INTO services(name, enabled, card_owner, card_state) VALUES('eesti', 1, '', 'off')`)
		exec(`INSERT INTO principals(service, id, name, updated_at) VALUES('health', ?, 'MARI MAASIKAS', 1700000000)`, identityOwnerCode)
		exec(`INSERT INTO principals(service, id, name, updated_at) VALUES('eesti', ?, 'MARI MAASIKAS', 1700000000)`, identityOwnerCode)
		exec(`INSERT INTO sessions(service, user_agent, cookies, expires_at, refreshed_at, unsettled_since, created_at, binding, auth_at, landing_value, landing_origin)
			VALUES('health', ?, ?, 1700003600, 1700000100, 0, 1700000000, 'govsso', 1699999700, ?, 'https://portal.example')`,
			userAgent, cookieJSON, landingValue)
		exec(`INSERT INTO sessions(service, user_agent, cookies, expires_at, refreshed_at, unsettled_since, created_at, binding, auth_at)
			VALUES('eesti', ?, ?, 1700003600, 1700000100, 0, 1700000000, 'govsso', 1699999700)`,
			userAgent, otherCookieJSON)
		exec(`INSERT INTO services(name, enabled) VALUES('fines', 0)`)
		exec(`INSERT INTO owner_contact(id, mode) VALUES(1, 'auto') ON CONFLICT(id) DO NOTHING`)
	})

	// The migration runs, but while locked no session column is changed.
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open of version-15 database: %v", err)
	}
	if v := metaValue(t, s, "schema_version"); v != "16" {
		t.Fatalf("schema_version = %q, want 16", v)
	}
	if v := metaValue(t, s, sessionEncryptionMetaKey); v != sessionEncryptionPending {
		t.Fatalf("session takeover marker = %q, want pending", v)
	}
	if got, _ := rawSessionColumns(t, s, "health"); got != cookieJSON {
		t.Fatal("health cookies changed before unlock")
	}
	if _, got := rawSessionColumns(t, s, "health"); got != landingValue {
		t.Fatal("health landing value changed before unlock")
	}
	if got, _ := rawSessionColumns(t, s, "eesti"); got != otherCookieJSON {
		t.Fatal("eesti cookies changed before unlock")
	}
	if _, err := s.LoadSession("health"); !errors.Is(err, ErrKeyLocked) {
		t.Fatalf("LoadSession while locked = %v, want ErrKeyLocked", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// A restart while still locked leaves every row as it was.
	s, err = Open(dir)
	if err != nil {
		t.Fatalf("reopen while locked: %v", err)
	}
	if got, _ := rawSessionColumns(t, s, "health"); got != cookieJSON {
		t.Fatal("health cookies changed across a locked restart")
	}
	if _, got := rawSessionColumns(t, s, "health"); got != landingValue {
		t.Fatal("health landing value changed across a locked restart")
	}
	if n := rowCount(t, s, `SELECT count(*) FROM data_key`); n != 0 {
		t.Fatal("a locked start created a data key")
	}

	k := newTestKeyring(s, ptrTime(time.Date(2026, 4, 5, 10, 0, 0, 0, time.UTC)), unlockedTestPassword)
	if res := k.Unlock(unlockedTestPassword); res.Status != UnlockUnlocked {
		t.Fatalf("unlock = %q, want unlocked", res.Status)
	}
	if got, _ := rawSessionColumns(t, s, "health"); got != cookieJSON {
		t.Fatal("creating the key changed legacy plaintext before the takeover")
	}
	if err := s.TakeoverSessions(); err != nil {
		t.Fatalf("TakeoverSessions: %v", err)
	}
	// No plaintext copy may remain in broker.db or its rollback journal while
	// the exclusive connection is still open.
	assertNoPlaintextInDB(t, dir, cookieJSON, cookieValue, landingValue, otherCookieJSON, otherCookie)
	if v := metaValue(t, s, sessionEncryptionMetaKey); v != sessionEncryptionDone {
		t.Fatalf("session takeover marker = %q, want done", v)
	}
	rawCookies, rawLanding := rawSessionColumns(t, s, "health")
	if !strings.HasPrefix(rawCookies, encryptedPrefix) || !strings.HasPrefix(rawLanding, encryptedPrefix) {
		t.Fatal("takeover did not encrypt both health session columns")
	}
	if strings.Contains(rawCookies, cookieValue) || strings.Contains(rawLanding, landingValue) {
		t.Fatal("takeover left a plaintext secret in the session row")
	}
	otherRaw, _ := rawSessionColumns(t, s, "eesti")
	if !strings.HasPrefix(otherRaw, encryptedPrefix) || strings.Contains(otherRaw, otherCookie) {
		t.Fatal("takeover did not encrypt the eesti cookies")
	}
	health, err := s.LoadSession("health")
	if err != nil {
		t.Fatalf("LoadSession health: %v", err)
	}
	if health.UserAgent != userAgent || health.LandingValue != landingValue || health.LandingOrigin != "https://portal.example" ||
		len(health.Cookies) != 1 || health.Cookies[0].Value != cookieValue {
		t.Fatal("health session did not round-trip after takeover")
	}
	eesti, err := s.LoadSession("eesti")
	if err != nil {
		t.Fatalf("LoadSession eesti: %v", err)
	}
	if eesti.LandingValue != "" || len(eesti.Cookies) != 1 || eesti.Cookies[0].Value != otherCookie {
		t.Fatal("eesti session did not round-trip after takeover")
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close after takeover: %v", err)
	}
	assertNoPlaintextInDB(t, dir, cookieJSON, cookieValue, landingValue, otherCookieJSON, otherCookie)

	// Reopening and unlocking again does not re-encrypt or replace the rows.
	reopened := openUnlockedDir(t, dir)
	againCookies, againLanding := rawSessionColumns(t, reopened, "health")
	if againCookies != rawCookies || againLanding != rawLanding {
		t.Fatal("a later unlock re-encrypted or changed an already encrypted row")
	}
	if got, err := reopened.LoadSession("health"); err != nil || got.LandingValue != landingValue {
		t.Fatalf("LoadSession after restart: %v", err)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

// TestTakeoverInterruptedRollsBack checks that a failure after some session
// rows were replaced rolls back every row and the marker, so a later unlock
// retries from the original plaintext state.
func TestTakeoverInterruptedRollsBack(t *testing.T) {
	const (
		cookieValue  = "SYNTHETIC-INTERRUPTED-COOKIE-55aa"
		landingValue = "SYNTHETIC-INTERRUPTED-LANDING-66bb"
		otherCookie  = "SYNTHETIC-INTERRUPTED-OTHER-77cc"
	)
	cookieJSON := `[{"name":"SESSION","value":"` + cookieValue + `","domain":"portal.example","host_only":true,"path":"/","secure":true,"http_only":true,"expires":0}]`
	otherCookieJSON := `[{"name":"SESSION","value":"` + otherCookie + `","domain":"portal.example","host_only":true,"path":"/","secure":true,"http_only":true,"expires":0}]`
	dir := legacyDir(t, 15, func(db *sql.DB) {
		if _, err := db.Exec(`INSERT INTO admin(id, password_hash, updated_at) VALUES(1, 'synthetic-hash', 1700000000)`); err != nil {
			t.Fatalf("seeding admin: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO sessions(service, user_agent, cookies, expires_at, refreshed_at, created_at, landing_value)
			VALUES('health', 'UA', ?, 100, 10, 10, ?)`, cookieJSON, landingValue); err != nil {
			t.Fatalf("seeding health session: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO sessions(service, user_agent, cookies, expires_at, refreshed_at, created_at)
			VALUES('eesti', 'UA', ?, 100, 10, 10)`, otherCookieJSON); err != nil {
			t.Fatalf("seeding eesti session: %v", err)
		}
	})
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	k := newTestKeyring(s, ptrTime(time.Date(2026, 4, 5, 10, 0, 0, 0, time.UTC)), unlockedTestPassword)
	if res := k.Unlock(unlockedTestPassword); res.Status != UnlockUnlocked {
		t.Fatalf("unlock = %q", res.Status)
	}
	// Let every session replacement run, then fail the marker update that ends
	// the takeover transaction. The whole transaction must roll back.
	if err := execRaw(s, `CREATE TEMP TRIGGER takeover_fail BEFORE UPDATE ON meta
		WHEN OLD.key = 'session_encryption' BEGIN SELECT RAISE(ABORT, 'synthetic takeover failure'); END`); err != nil {
		t.Fatalf("installing failing marker trigger: %v", err)
	}
	if err := s.TakeoverSessions(); err == nil {
		t.Fatal("TakeoverSessions succeeded while the marker update trigger failed")
	}
	if v := metaValue(t, s, sessionEncryptionMetaKey); v != sessionEncryptionPending {
		t.Fatalf("marker after failed takeover = %q, want pending", v)
	}
	if got, landing := rawSessionColumns(t, s, "health"); got != cookieJSON || landing != landingValue {
		t.Fatal("a failed takeover changed the health session columns")
	}
	if got, _ := rawSessionColumns(t, s, "eesti"); got != otherCookieJSON {
		t.Fatal("a failed takeover changed the eesti session columns")
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close after failed takeover: %v", err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatalf("reopen after failed takeover: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	k = newTestKeyring(s, ptrTime(time.Date(2026, 4, 5, 10, 0, 0, 0, time.UTC)), unlockedTestPassword)
	if res := k.Unlock(unlockedTestPassword); res.Status != UnlockUnlocked {
		t.Fatalf("unlock after reopen = %q", res.Status)
	}
	if got, landing := rawSessionColumns(t, s, "health"); got != cookieJSON || landing != landingValue {
		t.Fatal("reopening after failed takeover changed the health session columns")
	}
	if got, _ := rawSessionColumns(t, s, "eesti"); got != otherCookieJSON {
		t.Fatal("reopening after failed takeover changed the eesti session columns")
	}
	if v := metaValue(t, s, sessionEncryptionMetaKey); v != sessionEncryptionPending {
		t.Fatalf("marker after reopen = %q, want pending", v)
	}
	if err := s.TakeoverSessions(); err != nil {
		t.Fatalf("TakeoverSessions retry: %v", err)
	}
	if v := metaValue(t, s, sessionEncryptionMetaKey); v != sessionEncryptionDone {
		t.Fatalf("marker after retry = %q, want done", v)
	}
	if got, err := s.LoadSession("health"); err != nil || got.LandingValue != landingValue ||
		len(got.Cookies) != 1 || got.Cookies[0].Value != cookieValue {
		t.Fatalf("LoadSession health after retry: %v", err)
	}
	if got, err := s.LoadSession("eesti"); err != nil || len(got.Cookies) != 1 || got.Cookies[0].Value != otherCookie {
		t.Fatalf("LoadSession eesti after retry: %v", err)
	}
}

// TestSessionSecretsBoundToRow checks that values from one row or column
// cannot be swapped into another: the decrypt fails as the nonfatal result and
// the row is kept.
func TestSessionSecretsBoundToRow(t *testing.T) {
	t.Run("swapped portal cookies", func(t *testing.T) {
		s := openUnlockedTest(t)
		for _, svc := range []string{"health", "eesti"} {
			if err := s.SaveLogin(Principal{ID: "1", Name: "One"}, Session{
				Service: svc, UserAgent: "agent",
				Cookies:   []Cookie{{Name: "SESSION", Value: "value-" + svc, Domain: "portal.example", Path: "/", Expires: 10}},
				ExpiresAt: 100, RefreshedAt: 90, CreatedAt: 80,
			}); err != nil {
				t.Fatalf("SaveLogin %s: %v", svc, err)
			}
		}
		healthCookies, _ := rawSessionColumns(t, s, "health")
		if err := execRaw(s, `UPDATE sessions SET cookies = ? WHERE service = 'eesti'`, healthCookies); err != nil {
			t.Fatalf("swapping cookies: %v", err)
		}
		if _, err := s.LoadSession("eesti"); err == nil || !errors.Is(err, ErrSecretUnreadable) || errors.Is(err, ErrCorrupt) {
			t.Fatalf("swapped cookies LoadSession = %v, want ErrSecretUnreadable", err)
		}
		if n := rowCount(t, s, `SELECT count(*) FROM sessions`); n != 2 {
			t.Fatalf("swapped row was deleted: %d rows left", n)
		}
		if _, err := s.LoadSession("health"); err != nil {
			t.Fatalf("healthy row failed beside swapped row: %v", err)
		}
	})

	t.Run("swapped landing and cookies columns", func(t *testing.T) {
		s := openUnlockedTest(t)
		if err := s.SaveLogin(Principal{ID: "1", Name: "One"}, Session{
			Service: "health", UserAgent: "agent",
			Cookies:      []Cookie{{Name: "SESSION", Value: "value", Domain: "portal.example", Path: "/", Expires: 10}},
			LandingValue: "synthetic-landing", LandingOrigin: "https://portal.example",
			ExpiresAt: 100, RefreshedAt: 90, CreatedAt: 80,
		}); err != nil {
			t.Fatalf("SaveLogin: %v", err)
		}
		cookies, landing := rawSessionColumns(t, s, "health")
		if landing == "" {
			t.Fatal("landing value was not stored encrypted")
		}
		if err := execRaw(s, `UPDATE sessions SET cookies = ?, landing_value = ? WHERE service = 'health'`, landing, cookies); err != nil {
			t.Fatalf("swapping columns: %v", err)
		}
		if _, err := s.LoadSession("health"); err == nil || !errors.Is(err, ErrSecretUnreadable) || errors.Is(err, ErrCorrupt) {
			t.Fatalf("swapped columns LoadSession = %v, want ErrSecretUnreadable", err)
		}
	})
}

// TestDamagedAndPlaintextSessionSecretsAfterTakeover checks each session
// secret column independently: empty text, damaged prefix and plaintext put
// back after the takeover are nonfatal, stay unchanged across restart/unlock,
// and leave the other column valid.
func TestDamagedAndPlaintextSessionSecretsAfterTakeover(t *testing.T) {
	type damageCase struct {
		name string
		bad  string
	}
	cases := []damageCase{
		{name: "empty text", bad: ""},
		{name: "damaged prefix", bad: encryptedPrefix + "damaged"},
		{name: "plaintext missing prefix", bad: `[{"name":"SESSION","value":"plaintext-cookie"}]`},
	}
	for _, column := range []string{"cookies", "landing_value"} {
		for _, tc := range cases {
			t.Run(column+"/"+tc.name, func(t *testing.T) {
				bad := tc.bad
				if column == "landing_value" && tc.name == "plaintext missing prefix" {
					bad = "plaintext-landing"
				}
				dir := filepath.Join(t.TempDir(), "state")
				s, err := Open(dir)
				if err != nil {
					t.Fatalf("Open: %v", err)
				}
				unlockTestStore(t, s)
				if err := s.SaveLogin(Principal{ID: "1", Name: "One"}, Session{
					Service: "health", UserAgent: "agent",
					Cookies:      []Cookie{{Name: "SESSION", Value: "synthetic-value", Domain: "portal.example", Path: "/", Expires: 10}},
					LandingValue: "synthetic-landing", LandingOrigin: "https://portal.example",
					ExpiresAt: 100, RefreshedAt: 90, CreatedAt: 80,
				}); err != nil {
					t.Fatalf("SaveLogin: %v", err)
				}
				otherColumn := "landing_value"
				if column == "landing_value" {
					otherColumn = "cookies"
				}
				var otherBefore any
				if err := queryOne(s, []any{&otherBefore}, `SELECT `+otherColumn+` FROM sessions WHERE service = 'health'`); err != nil {
					t.Fatalf("reading other column: %v", err)
				}
				if err := execRaw(s, `UPDATE sessions SET `+column+` = ? WHERE service = 'health'`, bad); err != nil {
					t.Fatalf("damaging %s: %v", column, err)
				}
				if _, err := s.LoadSession("health"); !errors.Is(err, ErrSecretUnreadable) || errors.Is(err, ErrCorrupt) {
					t.Fatalf("LoadSession damaged %s = %v, want ErrSecretUnreadable", column, err)
				}
				if n := rowCount(t, s, `SELECT count(*) FROM sessions`); n != 1 {
					t.Fatal("damaged row was deleted")
				}
				if err := s.Close(); err != nil {
					t.Fatalf("Close: %v", err)
				}
				reopened := openUnlockedDir(t, dir)
				var afterBad, afterOther any
				if err := queryOne(reopened, []any{&afterBad, &afterOther},
					`SELECT `+column+`, `+otherColumn+` FROM sessions WHERE service = 'health'`); err != nil {
					t.Fatalf("reading damaged columns after reopen: %v", err)
				}
				if afterBad != bad {
					t.Fatalf("reopening rewrote damaged %s", column)
				}
				if afterOther != otherBefore {
					t.Fatalf("reopening changed valid %s", otherColumn)
				}
				if _, err := reopened.LoadSession("health"); !errors.Is(err, ErrSecretUnreadable) || errors.Is(err, ErrCorrupt) {
					t.Fatalf("LoadSession after restart/unlock = %v, want ErrSecretUnreadable", err)
				}
				if n := rowCount(t, reopened, `SELECT count(*) FROM sessions`); n != 1 {
					t.Fatal("row was deleted after restart/unlock")
				}
			})
		}
	}
}

// TestTakeoverMarkerMustBePending checks that a lost or damaged marker after
// the takeover never lets TakeoverSessions treat plaintext or damaged prefixes
// as legacy input.
func TestTakeoverMarkerMustBePending(t *testing.T) {
	for _, markerCase := range []string{"missing", "damaged"} {
		for _, replacement := range []string{"plaintext", "damaged prefix"} {
			t.Run(markerCase+"/"+replacement, func(t *testing.T) {
				s := openUnlockedTest(t)
				for _, svc := range []string{"health", "eesti"} {
					if err := s.SaveLogin(Principal{ID: "1", Name: "One"}, Session{
						Service: svc, UserAgent: "agent",
						Cookies:      []Cookie{{Name: "SESSION", Value: "value-" + svc, Domain: "portal.example", Path: "/", Expires: 10}},
						LandingValue: "landing-" + svc, LandingOrigin: "https://portal.example",
						ExpiresAt: 100, RefreshedAt: 90, CreatedAt: 80,
					}); err != nil {
						t.Fatalf("SaveLogin %s: %v", svc, err)
					}
				}
				badCookie := `[{"name":"SESSION","value":"plaintext-cookie"}]`
				if replacement == "damaged prefix" {
					badCookie = encryptedPrefix + "damaged"
				}
				if err := execRaw(s, `UPDATE sessions SET cookies = ? WHERE service = 'health'`, badCookie); err != nil {
					t.Fatalf("replacing cookies: %v", err)
				}
				eestiCookies, eestiLanding := rawSessionColumns(t, s, "eesti")
				switch markerCase {
				case "missing":
					if err := execRaw(s, `DELETE FROM meta WHERE key = ?`, sessionEncryptionMetaKey); err != nil {
						t.Fatalf("removing marker: %v", err)
					}
				case "damaged":
					if err := execRaw(s, `UPDATE meta SET value = 'damaged' WHERE key = ?`, sessionEncryptionMetaKey); err != nil {
						t.Fatalf("damaging marker: %v", err)
					}
				}
				if err := s.TakeoverSessions(); err != nil {
					t.Fatalf("TakeoverSessions with %s marker: %v", markerCase, err)
				}
				if got, _ := rawSessionColumns(t, s, "health"); got != badCookie {
					t.Fatalf("TakeoverSessions rewrote the %s row with a %s marker", replacement, markerCase)
				}
				if _, err := s.LoadSession("health"); !errors.Is(err, ErrSecretUnreadable) || errors.Is(err, ErrCorrupt) {
					t.Fatalf("LoadSession health = %v, want ErrSecretUnreadable", err)
				}
				if got, err := s.LoadSession("eesti"); err != nil || len(got.Cookies) != 1 || got.Cookies[0].Value != "value-eesti" {
					t.Fatalf("LoadSession eesti after marker %s: %v", markerCase, err)
				}
				if got, gotLanding := rawSessionColumns(t, s, "eesti"); got != eestiCookies || gotLanding != eestiLanding {
					t.Fatal("TakeoverSessions changed a valid encrypted row")
				}
			})
		}
	}
}

// TestSessionWritePathsEncrypt checks every session write path stores
// ciphertext while callers keep seeing plain values.
func TestSessionWritePathsEncrypt(t *testing.T) {
	s := openUnlockedTest(t)
	p := Principal{ID: "60001019906", Name: "Mari Maasikas"}
	first := Session{
		Service: "health", UserAgent: "agent",
		Cookies:      testCookies(),
		LandingValue: "synthetic-landing-1", LandingOrigin: "https://portal.example",
		ExpiresAt: 1000, RefreshedAt: 900, CreatedAt: 800,
	}
	if err := s.SaveLogin(p, first); err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	cookies, landing := rawSessionColumns(t, s, "health")
	if !strings.HasPrefix(cookies, encryptedPrefix) || !strings.HasPrefix(landing, encryptedPrefix) {
		t.Fatal("SaveLogin did not encrypt cookies and landing value")
	}
	if strings.Contains(cookies, "abc123") || strings.Contains(landing, "synthetic-landing-1") {
		t.Fatal("SaveLogin stored a plaintext secret")
	}
	rotated := []Cookie{{Name: "SESSION", Value: "rotated", Domain: "portal.example", Path: "/", Expires: 500}}
	if err := s.UpdateSessionState(Session{
		Service: "health", Cookies: rotated, ExpiresAt: 500, RefreshedAt: 510, UnsettledSince: 511,
	}); err != nil {
		t.Fatalf("UpdateSessionState: %v", err)
	}
	updatedCookies, updatedLanding := rawSessionColumns(t, s, "health")
	if updatedCookies == cookies || !strings.HasPrefix(updatedCookies, encryptedPrefix) {
		t.Fatal("UpdateSessionState did not encrypt cookies")
	}
	if updatedLanding != landing {
		t.Fatal("UpdateSessionState re-encrypted the landing value")
	}
	got, err := s.LoadSession("health")
	if err != nil || got.LandingValue != "synthetic-landing-1" || len(got.Cookies) != 1 || got.Cookies[0].Value != "rotated" {
		t.Fatalf("LoadSession after UpdateSessionState: %v", err)
	}
	if err := s.UpdateCookies("health", testCookies()); err != nil {
		t.Fatalf("UpdateCookies: %v", err)
	}
	cookieOnly, _ := rawSessionColumns(t, s, "health")
	if cookieOnly == updatedCookies || !strings.HasPrefix(cookieOnly, encryptedPrefix) ||
		strings.Contains(cookieOnly, "abc123") {
		t.Fatal("UpdateCookies did not encrypt cookies")
	}
	if err := s.SetServiceEnabled("health", true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	cardSess := Session{
		Service: "health", UserAgent: "card-agent", Cookies: testCookies(),
		LandingValue: "synthetic-card-landing", LandingOrigin: "https://portal.example",
		ExpiresAt: 2000, RefreshedAt: 1900, CreatedAt: 1800, LoginPerson: true,
	}
	if err := s.SaveCardLogin(p, cardSess, false); err != nil {
		t.Fatalf("SaveCardLogin: %v", err)
	}
	cardCookies, cardLanding := rawSessionColumns(t, s, "health")
	if !strings.HasPrefix(cardCookies, encryptedPrefix) || !strings.HasPrefix(cardLanding, encryptedPrefix) ||
		strings.Contains(cardCookies, "abc123") || strings.Contains(cardLanding, "synthetic-card-landing") {
		t.Fatal("SaveCardLogin did not encrypt session secrets")
	}
	got, err = s.LoadSession("health")
	if err != nil || got.LandingValue != "synthetic-card-landing" || len(got.Cookies) != 2 {
		t.Fatalf("LoadSession after SaveCardLogin: %v", err)
	}
}

// TestLockedStoreRefusesPlaintextWrites checks a locked store never writes a
// session in plaintext.
func TestLockedStoreRefusesPlaintextWrites(t *testing.T) {
	s := openTest(t)
	if err := execRaw(s, `INSERT INTO sessions(service, user_agent, cookies, expires_at, refreshed_at, created_at)
		VALUES('health', 'agent', '[]', 100, 90, 80)`); err != nil {
		t.Fatalf("seeding raw session row: %v", err)
	}
	if _, err := s.LoadSession("health"); !errors.Is(err, ErrKeyLocked) {
		t.Fatalf("LoadSession on a locked store = %v, want ErrKeyLocked", err)
	}
	p := Principal{ID: "1", Name: "One"}
	sess := Session{Service: "health", Cookies: testCookies(), LandingValue: "synthetic-landing", CreatedAt: 10}
	if err := s.SaveLogin(p, sess); !errors.Is(err, ErrKeyLocked) {
		t.Fatalf("SaveLogin on a locked store = %v, want ErrKeyLocked", err)
	}
	locked := Session{Service: "health", Cookies: testCookies(), LandingValue: "synthetic-landing",
		CreatedAt: 10, LoginPerson: true, ExpectedPersonID: 1}
	if err := s.SaveCardLogin(p, locked, false); !errors.Is(err, ErrKeyLocked) {
		t.Fatalf("SaveCardLogin on a locked store = %v, want ErrKeyLocked", err)
	}
	if err := s.SaveOwnerLogin(p, locked, 1); !errors.Is(err, ErrKeyLocked) {
		t.Fatalf("SaveOwnerLogin on a locked store = %v, want ErrKeyLocked", err)
	}
	if err := s.SaveAgentLogin(p, locked, 1, 0); !errors.Is(err, ErrKeyLocked) {
		t.Fatalf("SaveAgentLogin on a locked store = %v, want ErrKeyLocked", err)
	}
	if err := s.UpdateCookies("health", testCookies()); !errors.Is(err, ErrKeyLocked) {
		t.Fatalf("UpdateCookies on a locked store = %v, want ErrKeyLocked", err)
	}
	if err := s.UpdateSessionState(Session{Service: "health", Cookies: testCookies()}); !errors.Is(err, ErrKeyLocked) {
		t.Fatalf("UpdateSessionState on a locked store = %v, want ErrKeyLocked", err)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM sessions`); n != 1 {
		t.Fatalf("a locked store changed the session row count to %d", n)
	}
	if !s.Healthy() {
		t.Fatal("locked refusals cleared the healthy flag")
	}
}

// TestSessionsAndPINDoNotAllowSilentKeyReplacement checks that every
// registered session column keeps a missing wrapped key from being replaced,
// with and without the initialization marker and with a PIN present too.
func TestSessionsAndPINDoNotAllowSilentKeyReplacement(t *testing.T) {
	for _, withPIN := range []bool{false, true} {
		for _, removeMarker := range []bool{false, true} {
			name := "sessions"
			if withPIN {
				name += "+pin"
			}
			if removeMarker {
				name += ", marker removed"
			} else {
				name += ", marker kept"
			}
			t.Run(name, func(t *testing.T) {
				st, dir, now := openKeyTestStore(t)
				seedKeyTestAdmin(t, st, *now)
				k := newTestKeyring(st, now, keyTestPassword)
				if res := k.Unlock(keyTestPassword); res.Status != UnlockUnlocked {
					t.Fatalf("unlock = %q", res.Status)
				}
				pinCipher := ""
				if withPIN {
					var err error
					pinCipher, err = k.EncryptCardPIN([]byte(cardPINTestValue))
					if err != nil {
						t.Fatalf("EncryptCardPIN: %v", err)
					}
					if err := st.SetCardPIN(pinCipher, now.Unix()); err != nil {
						t.Fatalf("SetCardPIN: %v", err)
					}
				}
				if err := st.SaveLogin(Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}, Session{
					Service: "health", UserAgent: "agent", Cookies: testCookies(),
					LandingValue: "synthetic-landing", LandingOrigin: "https://portal.example",
					ExpiresAt: 1000, RefreshedAt: 900, CreatedAt: 800,
				}); err != nil {
					t.Fatalf("SaveLogin: %v", err)
				}
				if err := st.TakeoverSessions(); err != nil {
					t.Fatalf("TakeoverSessions: %v", err)
				}
				cookiesBefore, landingBefore := rawSessionColumns(t, st, "health")
				if err := execRaw(st, `DELETE FROM data_key`); err != nil {
					t.Fatalf("removing wrapped key: %v", err)
				}
				if removeMarker {
					if err := execRaw(st, `DELETE FROM meta WHERE key = ?`, keyMarkerName); err != nil {
						t.Fatalf("removing marker: %v", err)
					}
				}
				if err := st.Close(); err != nil {
					t.Fatalf("Close before restart: %v", err)
				}
				reopened, err := Open(dir)
				if err != nil {
					t.Fatalf("reopen after removing wrapped key: %v", err)
				}
				st = reopened
				t.Cleanup(func() { _ = st.Close() })
				assertRowsUnchanged := func(stage string) {
					t.Helper()
					cookies, landing := rawSessionColumns(t, st, "health")
					if cookies != cookiesBefore || landing != landingBefore {
						t.Fatalf("%s: encrypted session row changed", stage)
					}
					if withPIN {
						got, present, err := st.CardPIN()
						if err != nil || !present || got != pinCipher {
							t.Fatalf("%s: PIN row changed or vanished (present=%v err=%v)", stage, present, err)
						}
					}
				}
				assertNoKey := func(stage string) {
					t.Helper()
					var n int64
					if err := queryOne(st, []any{&n}, `SELECT count(*) FROM data_key`); err != nil || n != 0 {
						t.Fatalf("%s: a new key was created silently (%d rows, err=%v)", stage, n, err)
					}
				}

				restarted := newTestKeyring(st, now, keyTestPassword)
				res := restarted.Unlock(keyTestPassword)
				if res.Status != UnlockRecoveryNeeded || restarted.KeyStatus() != KeyStatusMissing {
					t.Fatalf("unlock after removing wrapped key = %q status %q", res.Status, restarted.KeyStatus())
				}
				assertNoKey("after restart unlock")
				assertRowsUnchanged("after restart unlock")

				*now = now.Add(time.Minute)
				if err := st.ChangeAdminPassword("synthetic-new-hash", keyTestPassword, keyTestNewPassword, 1000, now.Unix(), nil); err != nil {
					t.Fatalf("ChangeAdminPassword: %v", err)
				}
				assertNoKey("after password change")
				assertRowsUnchanged("after password change")
				if err := st.Close(); err != nil {
					t.Fatalf("Close after password change: %v", err)
				}
				st, err = Open(dir)
				if err != nil {
					t.Fatalf("reopen after password change: %v", err)
				}
				t.Cleanup(func() { _ = st.Close() })

				changed := newTestKeyring(st, now, keyTestNewPassword)
				if res := changed.Unlock(keyTestNewPassword); res.Status != UnlockRecoveryNeeded || changed.KeyStatus() != KeyStatusMissing {
					t.Fatalf("login after password change = %q status %q", res.Status, changed.KeyStatus())
				}
				assertNoKey("after password change login")
				assertRowsUnchanged("after password change login")

				if err := changed.CreateNewKey(keyTestNewPassword); err != nil {
					t.Fatalf("CreateNewKey: %v", err)
				}
				assertRowsUnchanged("after explicit new key")
				if _, err := st.LoadSession("health"); !errors.Is(err, ErrSecretUnreadable) || errors.Is(err, ErrCorrupt) {
					t.Fatalf("LoadSession with new key = %v, want ErrSecretUnreadable", err)
				}
				if withPIN {
					if _, err := changed.DecryptCardPIN(pinCipher); err == nil {
						t.Fatal("the new key decrypted the old PIN row")
					}
					replacementPIN, err := changed.EncryptCardPIN([]byte("112233"))
					if err != nil {
						t.Fatalf("EncryptCardPIN with new key: %v", err)
					}
					if err := st.SetCardPIN(replacementPIN, now.Add(time.Minute).Unix()); err != nil {
						t.Fatalf("SetCardPIN replacement: %v", err)
					}
				}
				replacement := Session{
					Service: "health", UserAgent: "new-agent", Cookies: testCookies(),
					LandingValue: "synthetic-new-landing", LandingOrigin: "https://portal.example",
					ExpiresAt: 3000, RefreshedAt: 2900, CreatedAt: 2800,
				}
				if err := st.SaveLogin(Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}, replacement); err != nil {
					t.Fatalf("SaveLogin replacement: %v", err)
				}
				newCookies, newLanding := rawSessionColumns(t, st, "health")
				if newCookies == cookiesBefore || newLanding == landingBefore ||
					!strings.HasPrefix(newCookies, encryptedPrefix) || !strings.HasPrefix(newLanding, encryptedPrefix) {
					t.Fatal("successful new login did not replace the old encrypted row")
				}
				if got, err := st.LoadSession("health"); err != nil || got.LandingValue != "synthetic-new-landing" {
					t.Fatalf("LoadSession new login: %v", err)
				}
			})
		}
	}
}

func dumpUserTables(t *testing.T, dir string) map[string]string {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("opening raw database: %v", err)
	}
	defer db.Close()
	tables := []string{
		"services", "principals", "sessions", "actors", "tokens", "grants",
		"grant_tools", "admin", "audit", "known_identities", "identity_sources",
		"owner_contact", "care_assignments", "care_routes", "care_targets",
		"grant_rules", "grant_rule_tools", "grant_scope", "owner_care",
		"practitioner_refusals", "data_key", "card_pin",
	}
	out := make(map[string]string, len(tables))
	for _, table := range tables {
		rows, err := db.Query(`SELECT * FROM "` + table + `"`)
		if err != nil {
			t.Fatalf("dumping table %s: %v", table, err)
		}
		cols, err := rows.Columns()
		if err != nil {
			rows.Close()
			t.Fatalf("columns of %s: %v", table, err)
		}
		h := sha256.New()
		for rows.Next() {
			values := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range values {
				ptrs[i] = &values[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				t.Fatalf("scanning table %s: %v", table, err)
			}
			for _, v := range values {
				switch x := v.(type) {
				case nil:
					h.Write([]byte("NULL|"))
				case []byte:
					h.Write([]byte("b" + hex.EncodeToString(x) + "|"))
				default:
					h.Write([]byte(fmt.Sprint(x) + "|"))
				}
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			t.Fatalf("reading table %s: %v", table, err)
		}
		rows.Close()
		out[table] = hex.EncodeToString(h.Sum(nil))
	}
	return out
}

// TestOlderBrokerRefusalKeepsUserData checks the schema refusal writes only
// the lock row and leaves every user table byte for byte unchanged.
func TestOlderBrokerRefusalKeepsUserData(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	unlockTestStore(t, s)
	at := int64(1700000000)
	if err := s.SetServiceEnabled("health", true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	if err := s.SaveLogin(Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}, Session{
		Service: "health", UserAgent: "agent", Cookies: testCookies(),
		LandingValue: "synthetic-landing", LandingOrigin: "https://portal.example",
		ExpiresAt: 2000, RefreshedAt: 1900, CreatedAt: 1800,
	}); err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	if _, err := s.CreateToken("laptop", testTokenHash(233), []Grant{{
		Service: "health", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode,
	}}, at, nil); err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	before := dumpUserTables(t, dir)
	raw, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("raw open: %v", err)
	}
	if _, err := raw.Exec(`UPDATE meta SET value = '17' WHERE key = 'schema_version'`); err != nil {
		t.Fatalf("raising schema_version: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("raw close: %v", err)
	}
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "database is newer than this binary") {
		t.Fatalf("Open of a newer database = %v, want schema refusal", err)
	}
	after := dumpUserTables(t, dir)
	for table, want := range before {
		if after[table] != want {
			t.Errorf("user table %s changed during the older-broker refusal", table)
		}
	}
}

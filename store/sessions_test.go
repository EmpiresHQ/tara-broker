package store

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// testCookies returns two cookies: a persistent host-only one and a session
// cookie (Expires 0).
func testCookies() []Cookie {
	return []Cookie{
		{
			Name:     "SESSION",
			Value:    "abc123",
			Domain:   "minu.terviseportaal.ee",
			HostOnly: true,
			Path:     "/",
			Secure:   true,
			HTTPOnly: true,
			Expires:  1767225600,
		},
		{
			Name:    "language",
			Value:   "et",
			Domain:  "minu.terviseportaal.ee",
			Path:    "/app",
			Expires: 0,
		},
	}
}

// rowCount reports how many rows query returns.
func rowCount(t *testing.T, s *Store, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := queryOne(s, []any{&n}, query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// auditRow is one row of the audit table as the tests read it.
type auditRow struct {
	ID         int64
	At         int64
	Kind       string
	Agent      string
	Service    string
	Tool       string
	Outcome    string
	FinishedAt int64
}

// lastAudit returns the newest audit row, and fails when there is none.
func lastAudit(t *testing.T, s *Store) auditRow {
	t.Helper()
	var r auditRow
	err := queryOne(s,
		[]any{&r.ID, &r.At, &r.Kind, &r.Agent, &r.Service, &r.Tool, &r.Outcome, &r.FinishedAt},
		`SELECT id, at, kind, agent, service, tool, outcome, finished_at FROM audit ORDER BY id DESC LIMIT 1`)
	if err != nil {
		t.Fatalf("reading the newest audit row: %v", err)
	}
	return r
}

func TestSaveAndLoadSession(t *testing.T) {
	s := openUnlockedTest(t)
	p := Principal{ID: "60001019906", Name: "Mari Maasikas"}
	sess := Session{
		Service:        "health",
		UserAgent:      "Mozilla/5.0 (test)",
		Cookies:        testCookies(),
		ExpiresAt:      1767225600,
		RefreshedAt:    1767222000,
		UnsettledSince: 1767222123,
		CreatedAt:      1767139200,
		Binding:        "govsso",
		AuthAt:         1767138000,
		LandingValue:   "synthetic-landing-value",
		LandingOrigin:  "https://portal.example",
	}
	if err := s.SaveLogin(p, sess); err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}

	got, err := s.LoadSession("health")
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	reportSessionDiff(t, "LoadSession", got, sess)

	gotPrincipal, err := s.LoadPrincipal("health")
	if err != nil {
		t.Fatalf("LoadPrincipal: %v", err)
	}
	reportPrincipalDiff(t, "LoadPrincipal", gotPrincipal, p)
}

func TestSaveLoginReplaces(t *testing.T) {
	s := openUnlockedTest(t)
	first := Session{
		Service:     "health",
		UserAgent:   "first agent",
		Cookies:     []Cookie{{Name: "SESSION", Value: "one", Domain: "a.example", Path: "/", Expires: 1}},
		ExpiresAt:   100,
		RefreshedAt: 90,
		CreatedAt:   80,
	}
	second := Session{
		Service:        "health",
		UserAgent:      "second agent",
		Cookies:        []Cookie{{Name: "SESSION", Value: "two", Domain: "a.example", HostOnly: true, Path: "/", Expires: 1}},
		ExpiresAt:      200,
		RefreshedAt:    190,
		UnsettledSince: 185,
		CreatedAt:      180,
	}
	if err := s.SaveLogin(Principal{ID: "1", Name: "Old Name"}, first); err != nil {
		t.Fatalf("first SaveLogin: %v", err)
	}
	if err := s.SaveLogin(Principal{ID: "2", Name: "New Name"}, second); err != nil {
		t.Fatalf("second SaveLogin: %v", err)
	}

	got, err := s.LoadSession("health")
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	reportSessionDiff(t, "LoadSession", got, second)

	wantPrincipal := Principal{ID: "2", Name: "New Name"}
	gotPrincipal, err := s.LoadPrincipal("health")
	if err != nil {
		t.Fatalf("LoadPrincipal: %v", err)
	}
	reportPrincipalDiff(t, "LoadPrincipal", gotPrincipal, wantPrincipal)

	if n := rowCount(t, s, `SELECT count(*) FROM sessions`); n != 1 {
		t.Errorf("sessions holds %d rows after two logins, want 1", n)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM principals`); n != 1 {
		t.Errorf("principals holds %d rows after two logins, want 1", n)
	}
}

func TestDeleteSessionKeepsPrincipal(t *testing.T) {
	s := openUnlockedTest(t)
	p := Principal{ID: "60001019906", Name: "Mari Maasikas"}
	sess := Session{Service: "health", UserAgent: "agent", Cookies: testCookies(), CreatedAt: 10}
	if err := s.SaveLogin(p, sess); err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	if err := s.DeleteSession("health"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}

	if _, err := s.LoadSession("health"); !errors.Is(err, ErrNotFound) {
		t.Errorf("LoadSession after DeleteSession returned %v, want ErrNotFound", err)
	}
	gotPrincipal, err := s.LoadPrincipal("health")
	if err != nil {
		t.Fatalf("LoadPrincipal after DeleteSession: %v", err)
	}
	reportPrincipalDiff(t, "LoadPrincipal", gotPrincipal, p)

	// Deleting a session that is not there is not an error.
	if err := s.DeleteSession("health"); err != nil {
		t.Errorf("second DeleteSession: %v", err)
	}
}

func TestUpdateMissingSession(t *testing.T) {
	s := openUnlockedTest(t)
	cases := []struct {
		name string
		call func() error
	}{
		{"UpdateSessionState", func() error {
			return s.UpdateSessionState(Session{
				Service: "health", Cookies: testCookies(), ExpiresAt: 200, RefreshedAt: 100,
			})
		}},
		{"UpdateCookies", func() error { return s.UpdateCookies("health", testCookies()) }},
		{"UpdateExpiry", func() error { return s.UpdateExpiry("health", 200, 100) }},
		{"SetUnsettled", func() error { return s.SetUnsettled("health", 123) }},
	}
	for _, c := range cases {
		if err := c.call(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s on a missing session returned %v, want ErrNotFound", c.name, err)
		}
	}
	if !s.Healthy() {
		t.Error("Healthy() is false after three caller errors")
	}
}

func TestUnreadableCookies(t *testing.T) {
	s := openUnlockedTest(t)
	sess := Session{Service: "health", UserAgent: "agent", Cookies: testCookies(), CreatedAt: 10}
	if err := s.SaveLogin(Principal{ID: "1", Name: "One"}, sess); err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	sealedMalformed, serr := s.encryptSessionCookies("health", "not json at all")
	if serr != nil {
		t.Fatalf("sealing malformed cookies: %v", serr)
	}
	if err := execRaw(s, `UPDATE sessions SET cookies = ? WHERE service = 'health'`, sealedMalformed); err != nil {
		t.Fatalf("writing unreadable cookies: %v", err)
	}

	_, err := s.LoadSession("health")
	if err == nil {
		t.Fatal("LoadSession returned nil for unreadable cookies")
	}
	if errors.Is(err, ErrNotFound) {
		t.Errorf("LoadSession returned ErrNotFound for an unreadable row: %v", err)
	}
	if !strings.HasPrefix(err.Error(), "unreadable session") {
		t.Errorf("LoadSession returned %q, want a message starting with %q", err, "unreadable session")
	}
}

func TestLoadSessionCorrupt(t *testing.T) {
	s := openUnlockedTest(t)
	sess := Session{Service: "health", UserAgent: "agent", Cookies: testCookies(), CreatedAt: 10}
	if err := s.SaveLogin(Principal{ID: "1", Name: "One"}, sess); err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	sealed, serr := s.encryptSessionCookies("health", `{"name": "SESSION"}`)
	if serr != nil {
		t.Fatalf("sealing malformed cookies: %v", serr)
	}
	if err := execRaw(s, `UPDATE sessions SET cookies = ? WHERE service = 'health'`, sealed); err != nil {
		t.Fatalf("writing unreadable cookies: %v", err)
	}

	_, err := s.LoadSession("health")
	if err == nil {
		t.Fatal("LoadSession returned nil for an unreadable row")
	}
	if !errors.Is(err, ErrCorrupt) {
		t.Errorf("LoadSession returned %v, want an error wrapping ErrCorrupt", err)
	}
}

func TestLoadSessionCorruptFields(t *testing.T) {
	cases := []struct {
		name     string
		write    string
		sealJSON string
	}{
		{name: "expires_at is not a number", write: `UPDATE sessions SET expires_at = 'invalid' WHERE service = 'health'`},
		{name: "refreshed_at is not a number", write: `UPDATE sessions SET refreshed_at = 'invalid' WHERE service = 'health'`},
		{name: "created_at is not a number", write: `UPDATE sessions SET created_at = 'invalid' WHERE service = 'health'`},
		{name: "unsettled_since is not a number", write: `UPDATE sessions SET unsettled_since = 'invalid' WHERE service = 'health'`},
		{name: "landing_value is not text", write: `UPDATE sessions SET landing_value = x'01' WHERE service = 'health'`},
		{name: "cookies is null", sealJSON: "null"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := openUnlockedTest(t)
			sess := Session{
				Service:     "health",
				UserAgent:   "agent",
				Cookies:     testCookies(),
				ExpiresAt:   100,
				RefreshedAt: 90,
				CreatedAt:   80,
			}
			if err := s.SaveLogin(Principal{ID: "1", Name: "One"}, sess); err != nil {
				t.Fatalf("SaveLogin: %v", err)
			}
			if c.sealJSON != "" {
				sealed, serr := s.encryptSessionCookies("health", c.sealJSON)
				if serr != nil {
					t.Fatalf("sealing %s: %v", c.name, serr)
				}
				if err := execRaw(s, `UPDATE sessions SET cookies = ? WHERE service = 'health'`, sealed); err != nil {
					t.Fatalf("writing %s: %v", c.name, err)
				}
			} else if err := execRaw(s, c.write); err != nil {
				t.Fatalf("writing %s: %v", c.name, err)
			}

			_, err := s.LoadSession("health")
			if err == nil {
				t.Fatal("LoadSession returned nil for a row it cannot decode")
			}
			if !errors.Is(err, ErrCorrupt) {
				t.Errorf("LoadSession returned %v, want an error wrapping ErrCorrupt", err)
			}
			if !strings.HasPrefix(err.Error(), "unreadable session") {
				t.Errorf("LoadSession returned %q, want a message starting with %q", err, "unreadable session")
			}
		})
	}
}

// TestRotatedCookieAtomic checks that UpdateSessionState writes the new
// cookies and the shorter bound as one snapshot: after closing and reopening
// the store both are there, while creation, user agent, binding and
// authentication time stay as they were.
func TestRotatedCookieAtomic(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open returned an error: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	unlockTestStore(t, s)
	before := Session{
		Service:       "health",
		UserAgent:     "agent",
		Cookies:       []Cookie{{Name: "SESSION", Value: "old", Domain: "portal.example", HostOnly: true, Path: "/", Expires: 1000}},
		ExpiresAt:     1000,
		RefreshedAt:   900,
		CreatedAt:     800,
		Binding:       "govsso",
		AuthAt:        700,
		LandingValue:  "synthetic-landing-secret",
		LandingOrigin: "https://portal.example",
	}
	if err := s.SaveLogin(Principal{ID: "1", Name: "One"}, before); err != nil {
		t.Fatalf("SaveLogin returned an error: %v", err)
	}
	rotated := []Cookie{
		{Name: "SESSION", Value: "new", Domain: "portal.example", HostOnly: true, Path: "/", Expires: 400},
		{Name: "extra", Value: "new2", Domain: "portal.example", Path: "/app", Expires: 400},
	}
	if err := s.UpdateSessionState(Session{
		Service:        "health",
		UserAgent:      "tampered",
		Cookies:        rotated,
		ExpiresAt:      400,
		RefreshedAt:    410,
		UnsettledSince: 411,
		CreatedAt:      1,
		Binding:        "smt",
		AuthAt:         1,
	}); err != nil {
		t.Fatalf("UpdateSessionState returned an error: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close returned an error: %v", err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen returned an error: %v", err)
	}
	defer reopened.Close()
	unlockTestStore(t, reopened)

	got, err := reopened.LoadSession("health")
	if err != nil {
		t.Fatalf("LoadSession after reopen returned an error: %v", err)
	}
	if got.ExpiresAt >= before.ExpiresAt {
		t.Fatalf("the stored bound after reopen is %d, want a shorter one than %d", got.ExpiresAt, before.ExpiresAt)
	}
	if diff := cookieDiff(got.Cookies, rotated); len(diff) > 0 {
		t.Fatalf("the stored cookies after reopen differ in %s", strings.Join(diff, ", "))
	}
	if got.ExpiresAt != 400 || got.RefreshedAt != 410 || got.UnsettledSince != 411 {
		t.Fatalf("the stored timing fields after reopen are %d/%d/%d, want 400/410/411",
			got.ExpiresAt, got.RefreshedAt, got.UnsettledSince)
	}
	if got.CreatedAt != 800 || got.UserAgent != "agent" || got.Binding != "govsso" || got.AuthAt != 700 {
		t.Fatal("UpdateSessionState changed creation, user agent, binding or authentication time")
	}
	if got.LandingValue != "synthetic-landing-secret" {
		t.Fatal("UpdateSessionState lost the session landing secret")
	}
	if got.LandingOrigin != "https://portal.example" {
		t.Fatal("UpdateSessionState lost the session landing origin")
	}
}

func TestServiceEnabledDefault(t *testing.T) {
	s := openUnlockedTest(t)
	enabled, err := s.ServiceEnabled("health")
	if err != nil {
		t.Fatalf("ServiceEnabled for an unknown service: %v", err)
	}
	if enabled {
		t.Error("ServiceEnabled for an unknown service returned true")
	}

	if err := s.SetServiceEnabled("health", true, nil); err != nil {
		t.Fatalf("SetServiceEnabled(true): %v", err)
	}
	if enabled, err := s.ServiceEnabled("health"); err != nil || !enabled {
		t.Errorf("ServiceEnabled after enabling returned %v, %v; want true, nil", enabled, err)
	}

	if err := s.SetServiceEnabled("health", false, nil); err != nil {
		t.Fatalf("SetServiceEnabled(false): %v", err)
	}
	if enabled, err := s.ServiceEnabled("health"); err != nil || enabled {
		t.Errorf("ServiceEnabled after disabling returned %v, %v; want false, nil", enabled, err)
	}

	if n := rowCount(t, s, `SELECT count(*) FROM services`); n != 1 {
		t.Errorf("services holds %d rows after two calls for one service, want 1", n)
	}
}

func TestDisableServiceIsAtomic(t *testing.T) {
	s := openUnlockedTest(t)
	sess := Session{Service: "health", UserAgent: "agent", Cookies: testCookies(), CreatedAt: 10}
	if err := s.SaveLogin(Principal{ID: "1", Name: "One"}, sess); err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	if err := s.SetServiceEnabled("health", true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	if err := execRaw(s, `CREATE TEMP TRIGGER audit_fail BEFORE INSERT ON audit BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
		t.Fatalf("installing the failing audit trigger: %v", err)
	}

	err := s.DisableService("health", &AuditRow{At: 1767225600, Agent: "admin", Service: "health", Outcome: "ok"})
	if err == nil {
		t.Fatal("DisableService returned nil while the audit insert failed")
	}

	if enabled, err := s.ServiceEnabled("health"); err != nil || !enabled {
		t.Errorf("ServiceEnabled after a failed DisableService returned %v, %v; want true, nil", enabled, err)
	}
	if _, err := s.LoadSession("health"); err != nil {
		t.Errorf("the session row is gone after a failed DisableService: %v", err)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM audit`); n != 0 {
		t.Errorf("audit holds %d rows after a failed insert, want 0", n)
	}
}

func TestSetServiceEnabledWritesAudit(t *testing.T) {
	s := openUnlockedTest(t)
	at := int64(1767225600)
	row := &AuditRow{
		Kind:    "call", // forced to "admin"
		Agent:   "admin",
		Service: "health",
		Tool:    "enable",
		Outcome: "ok",
		At:      at,
	}
	if err := s.SetServiceEnabled("health", true, row); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}

	got := lastAudit(t, s)
	want := auditRow{ID: got.ID, At: at, Kind: "admin", Agent: "admin", Service: "health", Tool: "enable", Outcome: "ok", FinishedAt: at}
	if got != want {
		t.Errorf("audit row is %+v, want %+v", got, want)
	}

	// DisableService deletes the session and writes its own audit row.
	sess := Session{Service: "health", UserAgent: "agent", Cookies: testCookies(), CreatedAt: 10}
	if err := s.SaveLogin(Principal{ID: "1", Name: "One"}, sess); err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	offAt := at + 60
	if err := s.DisableService("health", &AuditRow{At: offAt, Agent: "admin", Service: "health", Outcome: "ok"}); err != nil {
		t.Fatalf("DisableService: %v", err)
	}
	if enabled, err := s.ServiceEnabled("health"); err != nil || enabled {
		t.Errorf("ServiceEnabled after DisableService returned %v, %v; want false, nil", enabled, err)
	}
	if _, err := s.LoadSession("health"); !errors.Is(err, ErrNotFound) {
		t.Errorf("LoadSession after DisableService returned %v, want ErrNotFound", err)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM audit`); n != 2 {
		t.Errorf("audit holds %d rows after two administrative changes, want 2", n)
	}
	if got := lastAudit(t, s); got.Kind != "admin" || got.FinishedAt != offAt || got.At != offAt {
		t.Errorf("newest audit row is %+v, want kind admin at %d with finished_at %d", got, offAt, offAt)
	}
}

// sessionDiff names the Session fields where got differs from want. It never
// prints the values: the cookie values are session secrets.
func sessionDiff(got, want Session) []string {
	var diff []string
	add := func(name string, differs bool) {
		if differs {
			diff = append(diff, name)
		}
	}
	add("Service", got.Service != want.Service)
	add("UserAgent", got.UserAgent != want.UserAgent)
	add("ExpiresAt", got.ExpiresAt != want.ExpiresAt)
	add("RefreshedAt", got.RefreshedAt != want.RefreshedAt)
	add("UnsettledSince", got.UnsettledSince != want.UnsettledSince)
	add("CreatedAt", got.CreatedAt != want.CreatedAt)
	add("Binding", got.Binding != want.Binding)
	add("AuthAt", got.AuthAt != want.AuthAt)
	add("LandingValue", got.LandingValue != want.LandingValue)
	add("LandingOrigin", got.LandingOrigin != want.LandingOrigin)
	return append(diff, cookieDiff(got.Cookies, want.Cookies)...)
}

// cookieDiff names the cookie fields that differ, without their values.
func cookieDiff(got, want []Cookie) []string {
	if len(got) != len(want) {
		return []string{fmt.Sprintf("Cookies length %d, want %d", len(got), len(want))}
	}
	var diff []string
	for i := range want {
		add := func(name string, differs bool) {
			if differs {
				diff = append(diff, fmt.Sprintf("Cookies[%d].%s", i, name))
			}
		}
		add("Name", got[i].Name != want[i].Name)
		add("Value", got[i].Value != want[i].Value)
		add("Domain", got[i].Domain != want[i].Domain)
		add("HostOnly", got[i].HostOnly != want[i].HostOnly)
		add("Path", got[i].Path != want[i].Path)
		add("Secure", got[i].Secure != want[i].Secure)
		add("HTTPOnly", got[i].HTTPOnly != want[i].HTTPOnly)
		add("Expires", got[i].Expires != want[i].Expires)
	}
	return diff
}

// principalDiff names the Principal fields that differ, without their values:
// a principal id is a personal code.
func principalDiff(got, want Principal) []string {
	var diff []string
	if got.ID != want.ID {
		diff = append(diff, "ID")
	}
	if got.Name != want.Name {
		diff = append(diff, "Name")
	}
	return diff
}

// reportSessionDiff fails when got does not equal want, naming the fields only.
func reportSessionDiff(t *testing.T, what string, got, want Session) {
	t.Helper()
	if diff := sessionDiff(got, want); len(diff) > 0 {
		t.Errorf("%s fields differ from what was saved: %s", what, strings.Join(diff, ", "))
	}
}

// reportPrincipalDiff fails when got does not equal want, naming the fields only.
func reportPrincipalDiff(t *testing.T, what string, got, want Principal) {
	t.Helper()
	if diff := principalDiff(got, want); len(diff) > 0 {
		t.Errorf("%s fields differ from what was saved: %s", what, strings.Join(diff, ", "))
	}
}

// TestSaveOwnerLoginGuards checks the owner stored-push save: it stores the
// principal and session only while the pinned owner contact revision and its
// resolved identity are still current, and every refusal leaves the store as
// it was.
func TestSaveOwnerLoginGuards(t *testing.T) {
	const (
		ownerPhone = "+37250000009"
		otherPhone = "+37250000008"
		otherCode  = "51203011234"
	)
	s := openUnlockedTest(t)
	seedAdminSetup(t, s)
	if err := s.SaveOwnerContact(OwnerContact{IDCode: legacyHealthCode, Phone: ownerPhone, Revision: 1}, 10); err != nil {
		t.Fatalf("SaveOwnerContact returned an error: %v", err)
	}
	contact, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact returned an error: %v", err)
	}
	if contact.IDCode != legacyHealthCode || contact.Phone != ownerPhone || contact.Revision <= 0 {
		t.Fatalf("the stored owner contact is not the one saved")
	}
	p := Principal{ID: legacyHealthCode, Name: "Mari Maasikas"}
	sess := Session{
		Service:     "health",
		UserAgent:   "agent",
		Cookies:     testCookies(),
		ExpiresAt:   500,
		RefreshedAt: 400,
		CreatedAt:   400,
		LoginPerson: true,
	}
	if err := s.SaveOwnerLogin(p, sess, 0); err == nil {
		t.Fatal("SaveOwnerLogin accepted a zero contact revision")
	}
	if err := s.SaveOwnerLogin(p, sess, -1); err == nil {
		t.Fatal("SaveOwnerLogin accepted a negative contact revision")
	}
	if err := s.SaveOwnerLogin(p, sess, contact.Revision+1); err == nil {
		t.Fatal("SaveOwnerLogin accepted a stale contact revision")
	}
	other := Principal{ID: otherCode, Name: "Jaan Maasikas"}
	if err := s.SaveOwnerLogin(other, sess, contact.Revision); err == nil {
		t.Fatal("SaveOwnerLogin accepted a principal that is not the owner contact")
	}
	noPerson := sess
	noPerson.LoginPerson = false
	if err := s.SaveOwnerLogin(p, noPerson, contact.Revision); err == nil {
		t.Fatal("SaveOwnerLogin accepted a session without a verified person")
	}
	if _, err := s.LoadSession("health"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a refused owner login stored a session (err %v)", err)
	}
	if _, err := s.LoadPrincipal("health"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a refused owner login stored a principal (err %v)", err)
	}
	identities, err := s.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities returned an error: %v", err)
	}
	if len(identities) != 0 {
		t.Fatalf("a refused owner login created %d registry identities, want none", len(identities))
	}

	if err := s.SaveOwnerLogin(p, sess, contact.Revision); err != nil {
		t.Fatalf("SaveOwnerLogin refused the current owner contact: %v", err)
	}
	got, err := s.LoadSession("health")
	if err != nil {
		t.Fatalf("LoadSession after SaveOwnerLogin returned an error: %v", err)
	}
	if diff := sessionDiff(got, sess); len(diff) > 0 {
		t.Errorf("the saved owner session fields differ: %s", strings.Join(diff, ","))
	}
	gotPrincipal, err := s.LoadPrincipal("health")
	if err != nil {
		t.Fatalf("LoadPrincipal after SaveOwnerLogin returned an error: %v", err)
	}
	if diff := principalDiff(gotPrincipal, p); len(diff) > 0 {
		t.Errorf("the saved owner principal fields differ: %s", strings.Join(diff, ","))
	}
	if _, err := s.KnownIdentity(legacyHealthCode); err != nil {
		t.Fatalf("a saved owner login did not record the verified person")
	}
	saved := got

	// An edit of the contact invalidates the pinned revision.
	contact2, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the save returned an error: %v", err)
	}
	if err := s.SaveOwnerContact(OwnerContact{PersonID: contact2.PersonID, Phone: otherPhone, Revision: contact2.Revision}, 20); err != nil {
		t.Fatalf("editing the owner contact returned an error: %v", err)
	}
	edited, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the edit returned an error: %v", err)
	}
	if edited.Revision <= contact2.Revision || edited.Phone != otherPhone {
		t.Fatalf("editing the owner contact did not advance the revision and store the phone")
	}
	if err := s.SaveOwnerLogin(p, sess, contact2.Revision); err == nil {
		t.Fatal("SaveOwnerLogin accepted the revision of an edited owner contact")
	}
	afterEdit, err := s.LoadSession("health")
	if err != nil {
		t.Fatalf("LoadSession after a refused edit returned an error: %v", err)
	}
	if diff := sessionDiff(afterEdit, saved); len(diff) > 0 {
		t.Errorf("a refused owner login changed the stored session: %s", strings.Join(diff, ","))
	}

	// A clear invalidates the pinned revision and no cleared contact saves.
	if err := s.ClearOwnerContact(edited.Revision, 30); err != nil {
		t.Fatalf("ClearOwnerContact returned an error: %v", err)
	}
	cleared, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the clear returned an error: %v", err)
	}
	if cleared.Mode != "cleared" || cleared.IDCode != "" || cleared.Phone != "" || cleared.Revision <= edited.Revision {
		t.Fatalf("the cleared owner contact is not empty with an advanced revision")
	}
	if err := s.SaveOwnerLogin(p, sess, edited.Revision); err == nil {
		t.Fatal("SaveOwnerLogin accepted the revision of a cleared owner contact")
	}
	if err := s.SaveOwnerLogin(p, sess, cleared.Revision); err == nil {
		t.Fatal("SaveOwnerLogin accepted a cleared owner contact")
	}
	afterClear, err := s.LoadSession("health")
	if err != nil {
		t.Fatalf("LoadSession after a refused clear returned an error: %v", err)
	}
	if diff := sessionDiff(afterClear, saved); len(diff) > 0 {
		t.Errorf("a refused owner login after a clear changed the stored session: %s", strings.Join(diff, ","))
	}
}

// TestPinSameCodeDifferentName checks the transactional guard: a guarded save
// for the same personal code under another spelling is accepted, keeps the
// stable registry reference and records the newer name.
func TestPinSameCodeDifferentName(t *testing.T) {
	s := openUnlockedTest(t)
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")
	personID, err := s.LoginPerson("health", identityOwnerCode)
	if err != nil || personID <= 0 {
		t.Fatalf("LoginPerson did not resolve the enrolled person: id=%d err=%v", personID, err)
	}
	sess := Session{
		Service:          "health",
		UserAgent:        "agent",
		Cookies:          testCookies(),
		ExpiresAt:        500,
		RefreshedAt:      400,
		CreatedAt:        300,
		LoginPerson:      true,
		ExpectedPersonID: personID,
	}
	if err := s.SaveLogin(Principal{ID: identityOwnerCode, Name: "MARI MAASIKAS"}, sess); err != nil {
		t.Fatalf("guarded SaveLogin with the same code and a different name: %v", err)
	}
	after, err := s.LoginPerson("health", identityOwnerCode)
	if err != nil || after != personID {
		t.Fatalf("LoginPerson after the guarded save returned %d (err %v), want %d", after, err, personID)
	}
	ids := identitiesByCode(t, s)
	if len(ids) != 1 {
		t.Fatalf("the guarded save left %d registry identities, want 1", len(ids))
	}
	owner, ok := ids[identityOwnerCode]
	if !ok || owner.PersonID != personID {
		t.Fatal("the guarded save changed the stable person reference")
	}
	if owner.Name != "MARI MAASIKAS" {
		t.Fatalf("the registry display name is %q, want the newer name", owner.Name)
	}
	expectSource(t, owner, 0, "health", "principal", "MARI MAASIKAS", 100, 300)
	principal, err := s.LoadPrincipal("health")
	if err != nil {
		t.Fatalf("LoadPrincipal after the guarded save: %v", err)
	}
	if principal.Name != "MARI MAASIKAS" {
		t.Fatal("the stored principal did not take the newer name")
	}
}

// TestPinNamesakesDiffer checks the transactional guard compares the personal
// code and service principal, never a display name: an equal name with a
// different code is refused and changes nothing.
func TestPinNamesakesDiffer(t *testing.T) {
	s := openUnlockedTest(t)
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")
	personID, err := s.LoginPerson("health", identityOwnerCode)
	if err != nil || personID <= 0 {
		t.Fatalf("LoginPerson did not resolve the enrolled person: id=%d err=%v", personID, err)
	}
	prior, err := s.LoadSession("health")
	if err != nil {
		t.Fatalf("LoadSession before the guarded save: %v", err)
	}
	beforeIDs := identitiesByCode(t, s)
	sess := Session{
		Service:          "health",
		UserAgent:        "agent",
		Cookies:          testCookies(),
		ExpiresAt:        500,
		RefreshedAt:      400,
		CreatedAt:        300,
		LoginPerson:      true,
		ExpectedPersonID: personID,
	}
	err = s.SaveLogin(Principal{ID: identityOtherCode, Name: "Mari Maasikas"}, sess)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("guarded SaveLogin accepted a namesake with a different code: %v", err)
	}
	got, err := s.LoadSession("health")
	if err != nil {
		t.Fatalf("LoadSession after the refused save: %v", err)
	}
	if diff := sessionDiff(got, prior); len(diff) > 0 {
		t.Errorf("a refused guarded save changed the stored session: %s", strings.Join(diff, ", "))
	}
	afterIDs := identitiesByCode(t, s)
	if len(afterIDs) != len(beforeIDs) {
		t.Fatalf("a refused guarded save left %d identities, want %d", len(afterIDs), len(beforeIDs))
	}
	if _, ok := afterIDs[identityOtherCode]; ok {
		t.Fatal("a refused guarded save learned the namesake as a new identity")
	}
	principal, err := s.LoadPrincipal("health")
	if err != nil {
		t.Fatalf("LoadPrincipal after the refused save: %v", err)
	}
	if principal.ID != identityOwnerCode || principal.Name != "Mari Maasikas" {
		t.Fatal("a refused guarded save changed the stored principal")
	}
	if !s.Healthy() {
		t.Error("a refused guarded save cleared the healthy flag")
	}
}

// TestPinChangeBeforeSave checks the guard rechecks the enrolled person and
// the service principal inside the write transaction: a changed code or a
// changed service principal refuses the save and leaves the prior session,
// registry and grants unchanged.
func TestPinChangeBeforeSave(t *testing.T) {
	t.Run("different authenticated code", func(t *testing.T) {
		s := openUnlockedTest(t)
		seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")
		personID, err := s.LoginPerson("health", identityOwnerCode)
		if err != nil || personID <= 0 {
			t.Fatalf("LoginPerson did not resolve the enrolled person: id=%d err=%v", personID, err)
		}
		tok, err := s.CreateToken(tokenTestLabel, testTokenHash(90), []Grant{{
			Service: "health", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode,
		}}, tokenTestAt, nil)
		if err != nil {
			t.Fatalf("CreateToken: %v", err)
		}
		prior, err := s.LoadSession("health")
		if err != nil {
			t.Fatalf("LoadSession before the guarded save: %v", err)
		}
		beforeIDs := identitiesByCode(t, s)
		beforeGrants, err := s.GrantsOf(tok.ID)
		if err != nil {
			t.Fatalf("GrantsOf before the guarded save: %v", err)
		}
		sess := Session{
			Service: "health", UserAgent: "agent", Cookies: testCookies(),
			ExpiresAt: 500, RefreshedAt: 400, CreatedAt: 300,
			LoginPerson: true, ExpectedPersonID: personID,
		}
		if err := s.SaveLogin(Principal{ID: identityOtherCode, Name: "Mari Maasikas"}, sess); !errors.Is(err, ErrNotFound) {
			t.Fatalf("guarded SaveLogin accepted a different authenticated code: %v", err)
		}
		assertPinStateUnchanged(t, s, tok.ID, prior, beforeIDs, beforeGrants)
	})

	t.Run("service principal changed", func(t *testing.T) {
		s := openUnlockedTest(t)
		seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")
		personID, err := s.LoginPerson("health", identityOwnerCode)
		if err != nil || personID <= 0 {
			t.Fatalf("LoginPerson did not resolve the enrolled person: id=%d err=%v", personID, err)
		}
		tok, err := s.CreateToken(tokenTestLabel, testTokenHash(91), []Grant{{
			Service: "health", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode,
		}}, tokenTestAt, nil)
		if err != nil {
			t.Fatalf("CreateToken: %v", err)
		}
		prior, err := s.LoadSession("health")
		if err != nil {
			t.Fatalf("LoadSession before the guarded save: %v", err)
		}
		beforeIDs := identitiesByCode(t, s)
		beforeGrants, err := s.GrantsOf(tok.ID)
		if err != nil {
			t.Fatalf("GrantsOf before the guarded save: %v", err)
		}
		if err := execRaw(s, `UPDATE principals SET id = ? WHERE service = 'health'`, identityOtherCode); err != nil {
			t.Fatalf("changing the service principal: %v", err)
		}
		sess := Session{
			Service: "health", UserAgent: "agent", Cookies: testCookies(),
			ExpiresAt: 500, RefreshedAt: 400, CreatedAt: 300,
			LoginPerson: true, ExpectedPersonID: personID,
		}
		if err := s.SaveLogin(Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}, sess); !errors.Is(err, ErrNotFound) {
			t.Fatalf("guarded SaveLogin accepted a stale service principal: %v", err)
		}
		assertPinStateUnchanged(t, s, tok.ID, prior, beforeIDs, beforeGrants)
	})
}

// assertPinStateUnchanged checks that a refused guarded save left the prior
// session, registry and grants exactly as they were.
func assertPinStateUnchanged(t *testing.T, s *Store, tokenID int64, prior Session,
	beforeIDs map[string]KnownIdentity, beforeGrants []Grant) {
	t.Helper()
	got, err := s.LoadSession("health")
	if err != nil {
		t.Fatalf("LoadSession after the refused save: %v", err)
	}
	if diff := sessionDiff(got, prior); len(diff) > 0 {
		t.Errorf("a refused guarded save changed the stored session: %s", strings.Join(diff, ", "))
	}
	afterIDs := identitiesByCode(t, s)
	if len(afterIDs) != len(beforeIDs) {
		t.Fatalf("a refused guarded save left %d identities, want %d", len(afterIDs), len(beforeIDs))
	}
	for code, before := range beforeIDs {
		after, ok := afterIDs[code]
		if !ok || after.PersonID != before.PersonID || after.Name != before.Name ||
			after.FirstSeen != before.FirstSeen || after.LastSeen != before.LastSeen {
			t.Fatal("a refused guarded save changed the registry")
		}
	}
	afterGrants, err := s.GrantsOf(tokenID)
	if err != nil {
		t.Fatalf("GrantsOf after the refused save: %v", err)
	}
	if diff := grantDiff(afterGrants, beforeGrants); len(diff) > 0 {
		t.Errorf("a refused guarded save changed the grants: %s", strings.Join(diff, ", "))
	}
	if !s.Healthy() {
		t.Error("a refused guarded save cleared the healthy flag")
	}
}

// TestFirstOwnerEnrollment checks that a guarded save cannot enroll a new
// identity on a fresh service, while an explicit owner setup establishes it.
func TestFirstOwnerEnrollment(t *testing.T) {
	s := openUnlockedTest(t)
	sess := Session{
		Service: "health", UserAgent: "agent", Cookies: testCookies(),
		ExpiresAt: 500, RefreshedAt: 400, CreatedAt: 300,
		LoginPerson: true, ExpectedPersonID: 1,
	}
	if err := s.SaveLogin(Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}, sess); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a guarded save enrolled a first identity: %v", err)
	}
	if _, err := s.LoadSession("health"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a refused guarded first enrollment stored a session: %v", err)
	}
	if _, err := s.LoadPrincipal("health"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a refused guarded first enrollment stored a principal: %v", err)
	}
	if ids := identitiesByCode(t, s); len(ids) != 0 {
		t.Fatalf("a refused guarded first enrollment left %d identities, want none", len(ids))
	}

	negative := sess
	negative.ExpectedPersonID = -1
	if err := s.SaveLogin(Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}, negative); err == nil {
		t.Fatal("SaveLogin accepted a negative expected person reference")
	}
	unproven := sess
	unproven.LoginPerson = false
	if err := s.SaveLogin(Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}, unproven); err == nil {
		t.Fatal("a guarded save accepted a session without a verified person")
	}
	if ids := identitiesByCode(t, s); len(ids) != 0 {
		t.Fatalf("refused guarded saves left %d identities, want none", len(ids))
	}

	// Explicit owner setup without a guard may establish the first identity.
	owner := sess
	owner.ExpectedPersonID = 0
	if err := s.SaveLogin(Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}, owner); err != nil {
		t.Fatalf("explicit owner setup on a fresh store: %v", err)
	}
	personID, err := s.LoginPerson("health", identityOwnerCode)
	if err != nil || personID <= 0 {
		t.Fatalf("LoginPerson after owner setup returned %d (err %v), want a positive reference", personID, err)
	}
	if ids := identitiesByCode(t, s); len(ids) != 1 {
		t.Fatalf("owner setup left %d identities, want 1", len(ids))
	}
}

// newAgentSaveTest builds a store with an enrolled verified principal, a
// MayLogin token, a stored owner contact and a session that a guarded agent
// save must leave alone when it refuses.
func newAgentSaveTest(t *testing.T) (*Store, Token, int64, OwnerContact, Session) {
	t.Helper()
	s := openUnlockedTest(t)
	seedAdminSetup(t, s)
	if err := s.SetServiceEnabled("health", true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")
	personID, err := s.LoginPerson("health", identityOwnerCode)
	if err != nil || personID <= 0 {
		t.Fatalf("LoginPerson did not resolve the enrolled principal")
	}
	initial, err := s.OwnerContact()
	if err != nil || initial.Revision <= 0 {
		t.Fatalf("OwnerContact did not resolve the initial revision")
	}
	if err := s.SaveOwnerContact(OwnerContact{
		IDCode: identityOwnerCode, Phone: "+37250000009", Revision: initial.Revision,
	}, 10); err != nil {
		t.Fatalf("SaveOwnerContact: %v", err)
	}
	contact, err := s.OwnerContact()
	if err != nil || contact.Revision <= 0 {
		t.Fatalf("OwnerContact did not resolve the saved contact")
	}
	tok, err := s.CreateTokenWithAccess("agent-laptop", testTokenHash(110), Access{
		Grants: []Grant{{
			Service: "health", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode,
		}},
		MayLogin: true,
	}, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateTokenWithAccess: %v", err)
	}
	sess := Session{
		Service: "health", UserAgent: "agent-login", Cookies: testCookies(),
		ExpiresAt: 900, RefreshedAt: 800, CreatedAt: 700,
		LoginPerson: true, ExpectedPersonID: personID,
	}
	return s, tok, personID, contact, sess
}

// TestRevokeBeforeSave checks that the guarded agent login save repeats the
// starter token's authorization and the pinned owner contact check inside its
// write transaction: a stale contact, a removed grant, a lost MayLogin flag or
// a revoked token refuses publication and changes nothing.
func TestRevokeBeforeSave(t *testing.T) {
	capture := func(t *testing.T, s *Store, tok Token) (Session, map[string]KnownIdentity, []Grant) {
		t.Helper()
		prior, err := s.LoadSession("health")
		if err != nil {
			t.Fatalf("LoadSession before the guarded agent save: %v", err)
		}
		beforeIDs := identitiesByCode(t, s)
		beforeGrants, err := s.GrantsOf(tok.ID)
		if err != nil {
			t.Fatalf("GrantsOf before the guarded agent save: %v", err)
		}
		return prior, beforeIDs, beforeGrants
	}
	expectRefused := func(t *testing.T, s *Store, p Principal, sess Session, tok Token, contactRevision int64) {
		t.Helper()
		prior, beforeIDs, beforeGrants := capture(t, s, tok)
		err := s.SaveAgentLogin(p, sess, tok.ID, contactRevision)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("SaveAgentLogin accepted an unauthorized agent login: %v", err)
		}
		after, lerr := s.LoadSession("health")
		if lerr != nil {
			t.Fatalf("LoadSession after the refused agent save: %v", lerr)
		}
		if diff := sessionDiff(after, prior); len(diff) > 0 {
			t.Errorf("a refused agent save changed the stored session: %s", strings.Join(diff, ", "))
		}
		assertRegistryAndGrantsUnchanged(t, s, tok.ID, beforeIDs, beforeGrants)
	}

	t.Run("authorized save commits", func(t *testing.T) {
		s, tok, _, contact, sess := newAgentSaveTest(t)
		p := Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}
		if err := s.SaveAgentLogin(p, sess, tok.ID, contact.Revision); err != nil {
			t.Fatalf("SaveAgentLogin refused the authorized agent login: %v", err)
		}
		got, err := s.LoadSession("health")
		if err != nil {
			t.Fatalf("LoadSession after the agent save: %v", err)
		}
		if diff := sessionDiff(got, sess); len(diff) > 0 {
			t.Errorf("the saved agent session fields differ: %s", strings.Join(diff, ", "))
		}
		principal, err := s.LoadPrincipal("health")
		if err != nil {
			t.Fatalf("LoadPrincipal after the agent save: %v", err)
		}
		if diff := principalDiff(principal, p); len(diff) > 0 {
			t.Errorf("the saved agent principal fields differ: %s", strings.Join(diff, ", "))
		}
	})

	t.Run("stale contact", func(t *testing.T) {
		s, tok, _, contact, sess := newAgentSaveTest(t)
		if err := s.SaveOwnerContact(OwnerContact{
			IDCode: identityOwnerCode, Phone: "+37250000008", Revision: contact.Revision,
		}, 20); err != nil {
			t.Fatalf("editing the owner contact: %v", err)
		}
		expectRefused(t, s, Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}, sess, tok, contact.Revision)
	})

	t.Run("grant removal", func(t *testing.T) {
		s, tok, _, contact, sess := newAgentSaveTest(t)
		if err := s.ReplaceAccess(tok.ID, Access{Grants: nil, MayLogin: true}, tokenTestAt+60, nil); err != nil {
			t.Fatalf("ReplaceAccess to remove the grant: %v", err)
		}
		expectRefused(t, s, Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}, sess, tok, contact.Revision)
	})

	t.Run("flag loss", func(t *testing.T) {
		s, tok, _, contact, sess := newAgentSaveTest(t)
		if err := s.ReplaceAccess(tok.ID, Access{
			Grants: []Grant{{
				Service: "health", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode,
			}},
			MayLogin: false,
		}, tokenTestAt+60, nil); err != nil {
			t.Fatalf("ReplaceAccess to clear MayLogin: %v", err)
		}
		expectRefused(t, s, Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}, sess, tok, contact.Revision)
	})

	t.Run("revoked token", func(t *testing.T) {
		s, tok, _, contact, sess := newAgentSaveTest(t)
		if err := s.RevokeToken(tok.ID, tokenTestAt+60, nil); err != nil {
			t.Fatalf("RevokeToken: %v", err)
		}
		expectRefused(t, s, Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}, sess, tok, contact.Revision)
	})

	t.Run("wrong expected person", func(t *testing.T) {
		s, tok, personID, contact, sess := newAgentSaveTest(t)
		sess.ExpectedPersonID = personID + 1
		expectRefused(t, s, Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}, sess, tok, contact.Revision)
	})

	t.Run("invalid arguments", func(t *testing.T) {
		s, tok, _, contact, sess := newAgentSaveTest(t)
		p := Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}
		prior, beforeIDs, beforeGrants := capture(t, s, tok)
		cases := []struct {
			name     string
			tokenID  int64
			revision int64
			mutate   func(*Session)
		}{
			{name: "zero token id", tokenID: 0, revision: contact.Revision},
			{name: "negative contact revision", tokenID: tok.ID, revision: -1},
			{name: "missing verified person", tokenID: tok.ID, revision: contact.Revision,
				mutate: func(s *Session) { s.LoginPerson = false }},
			{name: "missing expected person", tokenID: tok.ID, revision: contact.Revision,
				mutate: func(s *Session) { s.ExpectedPersonID = 0 }},
			{name: "negative expected person", tokenID: tok.ID, revision: contact.Revision,
				mutate: func(s *Session) { s.ExpectedPersonID = -1 }},
		}
		for _, tc := range cases {
			got := sess
			if tc.mutate != nil {
				tc.mutate(&got)
			}
			if err := s.SaveAgentLogin(p, got, tc.tokenID, tc.revision); err == nil {
				t.Errorf("SaveAgentLogin accepted invalid arguments: %s", tc.name)
			}
		}
		after, err := s.LoadSession("health")
		if err != nil {
			t.Fatalf("LoadSession after rejected arguments: %v", err)
		}
		if diff := sessionDiff(after, prior); len(diff) > 0 {
			t.Errorf("rejected arguments changed the stored session: %s", strings.Join(diff, ", "))
		}
		assertRegistryAndGrantsUnchanged(t, s, tok.ID, beforeIDs, beforeGrants)
	})
}

// assertRegistryAndGrantsUnchanged checks that a refused agent save left the
// registry and the token's grants exactly as they were.
func assertRegistryAndGrantsUnchanged(t *testing.T, s *Store, tokenID int64,
	beforeIDs map[string]KnownIdentity, beforeGrants []Grant) {
	t.Helper()
	afterIDs := identitiesByCode(t, s)
	if len(afterIDs) != len(beforeIDs) {
		t.Fatalf("a refused agent save left %d identities, want %d", len(afterIDs), len(beforeIDs))
	}
	for code, before := range beforeIDs {
		after, ok := afterIDs[code]
		if !ok || after.PersonID != before.PersonID || after.Name != before.Name ||
			after.FirstSeen != before.FirstSeen || after.LastSeen != before.LastSeen {
			t.Fatal("a refused agent save changed the registry")
		}
	}
	afterGrants, err := s.GrantsOf(tokenID)
	if err != nil {
		t.Fatalf("GrantsOf after the refused agent save: %v", err)
	}
	if diff := grantDiff(afterGrants, beforeGrants); len(diff) > 0 {
		t.Errorf("a refused agent save changed the grants: %s", strings.Join(diff, ", "))
	}
}

// TestAgentSaveStorageFailureClearsHealthy checks that an unexpected owner
// contact read error during SaveAgentLogin is reported as a storage failure,
// not as a caller error that leaves the healthy flag untouched.
func TestAgentSaveStorageFailureClearsHealthy(t *testing.T) {
	s, tok, _, contact, sess := newAgentSaveTest(t)
	if err := execRaw(s, `PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatalf("disabling foreign keys for the fixture: %v", err)
	}
	if err := execRaw(s, `UPDATE owner_contact SET mode = 'selected', person_id = 999, manual_code = '', phone = '' WHERE id = 1`); err != nil {
		t.Fatalf("corrupting the owner contact fixture: %v", err)
	}
	if !s.Healthy() {
		t.Fatal("the fixture write left the store unhealthy before the test")
	}
	err := s.SaveAgentLogin(Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}, sess, tok.ID, contact.Revision)
	if err == nil {
		t.Fatal("SaveAgentLogin accepted an unreadable owner contact")
	}
	if s.Healthy() {
		t.Fatal("an unexpected owner contact read error left the store healthy")
	}
}

// TestGuardCardStop covers the guarded card suspension used by the background
// card loop: it suspends only a still-eligible owner with no newer session, and
// leaves a newer owner login or session untouched.
func TestGuardCardStop(t *testing.T) {
	sessFor := func() Session {
		return Session{
			Service:     "health",
			UserAgent:   "test agent",
			Cookies:     testCookies(),
			ExpiresAt:   2000000000,
			RefreshedAt: 100,
			CreatedAt:   100,
			LoginPerson: true,
			EnrollCard:  true,
		}
	}
	enroll := func(t *testing.T, s *Store, owner string) {
		t.Helper()
		if err := s.SetServiceEnabled("health", true, nil); err != nil {
			t.Fatalf("SetServiceEnabled: %v", err)
		}
		if err := s.SaveLogin(Principal{ID: owner, Name: "Mari Maasikas"}, sessFor()); err != nil {
			t.Fatalf("SaveLogin: %v", err)
		}
	}
	expireEligible := func(t *testing.T, s *Store, owner string) {
		t.Helper()
		if err := s.SetCardState("health", CardState{Owner: owner, State: "eligible", Stop: ""}); err != nil {
			t.Fatalf("SetCardState: %v", err)
		}
	}

	t.Run("eligible owner with no session is suspended", func(t *testing.T) {
		s := openUnlockedTest(t)
		enroll(t, s, identityOwnerCode)
		expireEligible(t, s, identityOwnerCode)
		applied, err := s.GuardCardStop("health", identityOwnerCode, "pin_file")
		if err != nil {
			t.Fatalf("GuardCardStop: %v", err)
		}
		if !applied {
			t.Fatal("GuardCardStop did not suspend the eligible owner")
		}
		got, err := s.CardState("health")
		if err != nil {
			t.Fatalf("CardState: %v", err)
		}
		if got.State != "suspended" || got.Stop != "pin_file" || got.Owner != identityOwnerCode {
			t.Fatal("GuardCardStop did not store the fixed suspended stop state")
		}
		if _, err := s.LoadSession("health"); !errors.Is(err, ErrNotFound) {
			t.Fatal("GuardCardStop left a session row for the suspended service")
		}
	})

	t.Run("newer owner session is left alone", func(t *testing.T) {
		s := openUnlockedTest(t)
		enroll(t, s, identityOwnerCode)
		applied, err := s.GuardCardStop("health", identityOwnerCode, "pin_file")
		if err != nil {
			t.Fatalf("GuardCardStop: %v", err)
		}
		if applied {
			t.Fatal("GuardCardStop suspended a newer owner session")
		}
		got, err := s.CardState("health")
		if err != nil {
			t.Fatalf("CardState: %v", err)
		}
		if got.State != "enrolled" || got.Stop != "" || got.Owner != identityOwnerCode {
			t.Fatal("GuardCardStop changed the newer owner's enrolled card state")
		}
		if _, err := s.LoadSession("health"); err != nil {
			t.Fatal("GuardCardStop deleted the newer owner session")
		}
	})

	t.Run("different owner is left alone", func(t *testing.T) {
		s := openUnlockedTest(t)
		enroll(t, s, identityOwnerCode)
		expireEligible(t, s, identityOwnerCode)
		applied, err := s.GuardCardStop("health", identityOtherCode, "pin_file")
		if err != nil {
			t.Fatalf("GuardCardStop: %v", err)
		}
		if applied {
			t.Fatal("GuardCardStop suspended an eligible state of a different owner")
		}
		got, err := s.CardState("health")
		if err != nil {
			t.Fatalf("CardState: %v", err)
		}
		if got.State != "eligible" || got.Stop != "" || got.Owner != identityOwnerCode {
			t.Fatal("GuardCardStop changed another owner's eligible card state")
		}
	})

	t.Run("validates arguments", func(t *testing.T) {
		s := openUnlockedTest(t)
		enroll(t, s, identityOwnerCode)
		expireEligible(t, s, identityOwnerCode)
		for _, tc := range []struct {
			service, owner, stop string
		}{
			{"", identityOwnerCode, "pin_file"},
			{"health", "", "pin_file"},
			{"health", identityOwnerCode, ""},
			{"health", identityOwnerCode, "not-a-code"},
			{"health", "not-a-code", "pin_file"},
		} {
			applied, err := s.GuardCardStop(tc.service, tc.owner, tc.stop)
			if err == nil || applied {
				t.Fatal("GuardCardStop accepted an invalid argument")
			}
		}
	})
}

// TestMigrateV9ToV10 upgrades a filled version-9 database: every existing
// session and row stays, and the new landing column starts empty.
func TestMigrateV9ToV10(t *testing.T) {
	const (
		userAgent  = "Mozilla/5.0 (version-9 fixture)"
		cookieJSON = `[{"name":"SESSION","value":"synthetic-cookie","domain":"portal.example","host_only":true,"path":"/","secure":true,"http_only":true,"expires":0}]`
		auditAt    = int64(1700000123)
	)
	dir := legacyDir(t, 9, func(db *sql.DB) {
		exec := func(query string, args ...any) int64 {
			t.Helper()
			res, err := db.Exec(query, args...)
			if err != nil {
				t.Fatalf("seeding the version-9 database: %v", err)
			}
			id, _ := res.LastInsertId()
			return id
		}
		exec(`INSERT INTO services(name, enabled, favorite, card_owner, card_state, card_stop)
			VALUES('health', 1, 1, '', 'off', '')`)
		exec(`INSERT INTO principals(service, id, name, updated_at) VALUES('health', ?, 'MARI MAASIKAS', 1700000000)`,
			identityOwnerCode)
		exec(`INSERT INTO sessions(service, user_agent, cookies, expires_at, refreshed_at, unsettled_since, created_at, binding, auth_at)
			VALUES('health', ?, ?, 1700003600, 1700000100, 1700000050, 1700000000, 'govsso', 1699999700)`,
			userAgent, cookieJSON)
		exec(`INSERT INTO actors(service, principal_id, id, name, kind, relation, switchable, checked_at)
			VALUES('health', ?, ?, 'MARI MAASIKAS', 'person', 'SELF', 'no', 1700000000)`,
			identityOwnerCode, identityOwnerCode)
		tokenID := exec(`INSERT INTO tokens(label, hash, created_at, revoked_at, may_login)
			VALUES('migration-agent', ?, 1700000001, NULL, 1)`, testTokenHash(202))
		exec(`INSERT INTO grants(token_id, service, principal_id, actor_id, write, limited)
			VALUES(?, 'health', ?, ?, 1, 1)`, tokenID, identityOwnerCode, identityChildCode)
		exec(`INSERT INTO grant_tools(token_id, service, principal_id, actor_id, tool, write)
			VALUES(?, 'health', ?, ?, 'appointments', 1)`, tokenID, identityOwnerCode, identityChildCode)
		exec(`INSERT INTO admin(id, password_hash, updated_at) VALUES(1, 'synthetic-hash', 1700000002)`)
		exec(`INSERT INTO audit(at, kind, agent, service, tool, requested_actor, verified_actor, outcome, finished_at)
			VALUES(?, 'call', 'migration-agent', 'health', 'appointments', 'person:1', 'person:2', 'ok', ?)`, auditAt, auditAt+1)
		ownerID := exec(`INSERT INTO known_identities(personal_code, name, first_seen, last_seen)
			VALUES(?, 'MARI MAASIKAS', 1700000000, 1700000005)`, identityOwnerCode)
		childID := exec(`INSERT INTO known_identities(personal_code, name, first_seen, last_seen)
			VALUES(?, 'JAAN MAASIKAS', 1700000001, 1700000006)`, identityChildCode)
		exec(`INSERT INTO identity_sources(person_id, service, role, name, name_at, first_seen, last_seen)
			VALUES(?, 'health', 'principal', 'MARI MAASIKAS', 1700000000, 1700000000, 1700000005)`, ownerID)
		exec(`UPDATE owner_contact SET email = 'owner@example.invalid' WHERE id = 1`)
		assignmentID := exec(`INSERT INTO care_assignments(person_id, source, gp_code, gp_name, gp_list, valid_from, valid_to, last_checked_at, changed_at, check_seq)
			VALUES(?, 'health', 'GP-1', 'Synthetic GP', 'Synthetic list', 1700000000, NULL, 1700000000, NULL, 1)`, ownerID)
		routeID := exec(`INSERT INTO care_routes(assignment_id, practice_reg, practice_name, platform_code, platform_name, platform_host, first_seen, last_seen)
			VALUES(?, '00000001', 'Synthetic Practice', '', '', '', 1700000000, 1700000000)`, assignmentID)
		exec(`INSERT INTO care_targets(route_id, service, local_practice, local_gp)
			VALUES(?, 'health', 'local', 'local-gp')`, routeID)
		exec(`INSERT INTO grant_rules(rule_id, token_id, service, selector, person_id, owner_id, write, limited)
			VALUES(1, ?, 'health', 'self', NULL, NULL, 0, 0)`, tokenID)
		exec(`INSERT INTO grant_rule_tools(rule_id, tool, write) VALUES(1, 'appointments', 0)`)
		exec(`INSERT INTO grant_scope(service, owner_id, roster_ready) VALUES('health', ?, 1)`, ownerID)
		exec(`INSERT INTO owner_care(person_id, owner_id, recorded_at, gp_name, practice_name, platform_host, cleared)
			VALUES(?, ?, 1700000000, 'Synthetic GP', 'Synthetic Practice', '', 0)`, childID, ownerID)
		exec(`INSERT INTO practitioner_refusals(owner_id, person_id, refused_at) VALUES(?, ?, 1700000000)`, ownerID, childID)
	})
	beforeCounts := func(t *testing.T, s *Store) map[string]int64 {
		t.Helper()
		tables := []string{
			"services", "principals", "sessions", "actors", "tokens", "grants",
			"grant_tools", "admin", "audit", "known_identities", "identity_sources",
			"owner_contact", "care_assignments", "care_routes", "care_targets",
			"grant_rules", "grant_rule_tools", "grant_scope", "owner_care",
			"practitioner_refusals",
		}
		out := make(map[string]int64, len(tables))
		for _, table := range tables {
			out[table] = rowCount(t, s, `SELECT count(*) FROM `+table)
		}
		return out
	}
	rawDir := dir
	// Read the seeded counts through a direct connection before Open migrates
	// it, so the test compares the same filled database.
	raw, err := sql.Open("sqlite", filepath.Join(rawDir, "broker.db"))
	if err != nil {
		t.Fatalf("opening the seeded database: %v", err)
	}
	countRows := func(t *testing.T, db *sql.DB, table string) int64 {
		t.Helper()
		var n int64
		if err := db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatalf("counting %s before migration: %v", table, err)
		}
		return n
	}
	tables := []string{
		"services", "principals", "sessions", "actors", "tokens", "grants",
		"grant_tools", "admin", "audit", "known_identities", "identity_sources",
		"owner_contact", "care_assignments", "care_routes", "care_targets",
		"grant_rules", "grant_rule_tools", "grant_scope", "owner_care",
		"practitioner_refusals",
	}
	before := make(map[string]int64, len(tables))
	for _, table := range tables {
		before[table] = countRows(t, raw, table)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("closing the seeded database: %v", err)
	}

	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open of a version-9 database: %v", err)
	}
	defer s.Close()
	if v := metaValue(t, s, "schema_version"); v != "16" {
		t.Errorf("schema_version is %q after the upgrade, want \"16\"", v)
	}
	after := beforeCounts(t, s)
	for _, table := range tables {
		if after[table] != before[table] {
			t.Errorf("table %s holds %d row(s) after the upgrade, want %d", table, after[table], before[table])
		}
	}
	unlockTestStore(t, s)
	sess, err := s.LoadSession("health")
	if err != nil {
		t.Fatalf("LoadSession after the upgrade: %v", err)
	}
	if sess.UserAgent != userAgent || sess.ExpiresAt != 1700003600 || sess.RefreshedAt != 1700000100 ||
		sess.UnsettledSince != 1700000050 || sess.CreatedAt != 1700000000 ||
		sess.Binding != "govsso" || sess.AuthAt != 1699999700 || len(sess.Cookies) != 1 ||
		sess.Cookies[0].Value != "synthetic-cookie" {
		t.Error("the version-9 session was not preserved exactly")
	}
	if sess.LandingValue != "" {
		t.Error("the migrated session has a landing value, want empty")
	}
	var tool string
	if err := queryOne(s, []any{&tool}, `SELECT tool FROM grant_tools WHERE service = 'health' AND tool = 'appointments'`); err != nil {
		t.Fatalf("reading the migrated grant tool: %v", err)
	}
	if tool != "appointments" {
		t.Errorf("the migrated grant tool = %q, want %q", tool, "appointments")
	}
	var auditOutcome string
	if err := queryOne(s, []any{&auditOutcome}, `SELECT outcome FROM audit WHERE at = ?`, auditAt); err != nil {
		t.Fatalf("reading the migrated audit row: %v", err)
	}
	if auditOutcome != "ok" {
		t.Errorf("the migrated audit outcome = %q, want %q", auditOutcome, "ok")
	}
}

// TestMigrateV10ToV11 upgrades a filled version-10 database: every existing
// session and row stays, and the new landing origin column starts empty.
func TestMigrateV10ToV11(t *testing.T) {
	const (
		userAgent  = "Mozilla/5.0 (version-10 fixture)"
		cookieJSON = `[{"name":"SESSION","value":"synthetic-cookie","domain":"portal.example","host_only":true,"path":"/","secure":true,"http_only":true,"expires":0}]`
		landing    = "SYNTHETIC-LANDING-VALUE"
		auditAt    = int64(1700000223)
	)
	dir := legacyDir(t, 10, func(db *sql.DB) {
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := db.Exec(query, args...); err != nil {
				t.Fatalf("seeding the version-10 database: %v", err)
			}
		}
		exec(`INSERT INTO services(name, enabled, favorite, card_owner, card_state, card_stop)
			VALUES('health', 1, 1, '', 'off', '')`)
		exec(`INSERT INTO principals(service, id, name, updated_at) VALUES('health', ?, 'MARI MAASIKAS', 1700000000)`,
			identityOwnerCode)
		exec(`INSERT INTO sessions(service, user_agent, cookies, expires_at, refreshed_at, unsettled_since, created_at, binding, auth_at, landing_value)
			VALUES('health', ?, ?, 1700003600, 1700000100, 1700000050, 1700000000, 'govsso', 1699999700, ?)`,
			userAgent, cookieJSON, landing)
		exec(`INSERT INTO actors(service, principal_id, id, name, kind, relation, switchable, checked_at)
			VALUES('health', ?, ?, 'MARI MAASIKAS', 'person', 'SELF', 'no', 1700000000)`,
			identityOwnerCode, identityOwnerCode)
		tokenID := int64(0)
		res, err := db.Exec(`INSERT INTO tokens(label, hash, created_at, revoked_at, may_login)
			VALUES('migration-agent', ?, 1700000001, NULL, 1)`, testTokenHash(203))
		if err != nil {
			t.Fatalf("seeding token: %v", err)
		}
		tokenID, _ = res.LastInsertId()
		exec(`INSERT INTO grants(token_id, service, principal_id, actor_id, write, limited)
			VALUES(?, 'health', ?, ?, 1, 0)`, tokenID, identityOwnerCode, identityChildCode)
		exec(`INSERT INTO admin(id, password_hash, updated_at) VALUES(1, 'synthetic-hash', 1700000002)`)
		exec(`INSERT INTO audit(at, kind, agent, service, tool, requested_actor, verified_actor, outcome, finished_at)
			VALUES(?, 'call', 'migration-agent', 'health', 'appointments', 'person:1', 'person:2', 'ok', ?)`, auditAt, auditAt+1)
		exec(`INSERT INTO known_identities(personal_code, name, first_seen, last_seen)
			VALUES(?, 'MARI MAASIKAS', 1700000000, 1700000005)`, identityOwnerCode)
		exec(`UPDATE owner_contact SET email = 'owner@example.invalid' WHERE id = 1`)
	})

	raw, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("opening the seeded database: %v", err)
	}
	tables := []string{"services", "principals", "sessions", "actors", "tokens", "grants", "admin", "audit", "known_identities", "owner_contact"}
	before := make(map[string]int64, len(tables))
	for _, table := range tables {
		var n int64
		if err := raw.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatalf("counting %s before migration: %v", table, err)
		}
		before[table] = n
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("closing the seeded database: %v", err)
	}

	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open of a version-10 database: %v", err)
	}
	defer s.Close()
	if v := metaValue(t, s, "schema_version"); v != "16" {
		t.Errorf("schema_version is %q after the upgrade, want \"16\"", v)
	}
	for _, table := range tables {
		if got := rowCount(t, s, `SELECT count(*) FROM `+table); got != before[table] {
			t.Errorf("table %s holds %d row(s) after the upgrade, want %d", table, got, before[table])
		}
	}
	unlockTestStore(t, s)
	sess, err := s.LoadSession("health")
	if err != nil {
		t.Fatalf("LoadSession after the upgrade: %v", err)
	}
	if sess.UserAgent != userAgent || sess.LandingValue != landing || sess.LandingOrigin != "" {
		t.Error("the version-10 session was not preserved with an empty landing origin")
	}
	if len(sess.Cookies) != 1 || sess.Cookies[0].Value != "synthetic-cookie" {
		t.Error("the version-10 session cookies were not preserved")
	}
	var email string
	if err := queryOne(s, []any{&email}, `SELECT email FROM owner_contact WHERE id = 1`); err != nil {
		t.Fatalf("reading the migrated owner contact: %v", err)
	}
	if email != "owner@example.invalid" {
		t.Errorf("the migrated owner contact email = %q", email)
	}
}

// TestCardSwitchAndResult covers the per-portal dashboard switch and the
// monotonic last card result: turning on enrolls nobody, turning off clears the
// enrollment and stop, and an older success cannot replace a newer failure.
func TestCardSwitchAndResult(t *testing.T) {
	s := openUnlockedTest(t)
	if err := s.SetServiceEnabled("health", true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	if err := s.SetCardState("health", CardState{Owner: identityOwnerCode, State: "suspended", Stop: "wrong_pin"}); err != nil {
		t.Fatalf("SetCardState: %v", err)
	}
	if err := s.SetCardEnabled("health", true, &AuditRow{
		At: 100, Kind: "admin", Agent: "admin", Service: "health", Tool: "card-switch", Outcome: "on",
	}); err != nil {
		t.Fatalf("SetCardEnabled on: %v", err)
	}
	card, err := s.CardState("health")
	if err != nil {
		t.Fatalf("CardState: %v", err)
	}
	if !card.Enabled || card.Owner != identityOwnerCode || card.State != "suspended" || card.Stop != "wrong_pin" {
		t.Error("turning the switch on changed the existing enrollment")
	}
	if on, err := s.CardEnabled("health"); err != nil || !on {
		t.Errorf("CardEnabled after switch on = %v, %v; want true", on, err)
	}
	if err := s.RecordCardResult("health", "ok", 100); err != nil {
		t.Fatalf("RecordCardResult ok: %v", err)
	}
	if err := s.RecordCardResult("health", "wrong_pin", 200); err != nil {
		t.Fatalf("RecordCardResult wrong_pin: %v", err)
	}
	if err := s.RecordCardResult("health", "ok", 150); err != nil {
		t.Fatalf("RecordCardResult older success: %v", err)
	}
	card, err = s.CardState("health")
	if err != nil {
		t.Fatalf("CardState after results: %v", err)
	}
	if card.LastAt != 200 || card.LastResult != "wrong_pin" {
		t.Errorf("last result = %q at %d, want wrong_pin at 200", card.LastResult, card.LastAt)
	}
	if err := s.SetCardEnabled("health", false, &AuditRow{
		At: 300, Kind: "admin", Agent: "admin", Service: "health", Tool: "card-switch", Outcome: "off",
	}); err != nil {
		t.Fatalf("SetCardEnabled off: %v", err)
	}
	card, err = s.CardState("health")
	if err != nil {
		t.Fatalf("CardState after switch off: %v", err)
	}
	if card.Enabled || card.Owner != "" || card.State != "off" || card.Stop != "" {
		t.Error("turning the switch off did not clear the enrollment and stop")
	}
	if card.LastAt != 200 || card.LastResult != "wrong_pin" {
		t.Error("turning the switch off erased the last card login result")
	}
	if _, err := s.CardEnabled("missing"); err != nil {
		t.Errorf("CardEnabled on missing service returned an error: %v", err)
	}
	if err := s.RecordCardResult("health", "not-a-code", 300); err == nil {
		t.Error("RecordCardResult accepted arbitrary result text")
	}
}

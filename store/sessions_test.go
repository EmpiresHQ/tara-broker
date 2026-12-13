package store

import (
	"errors"
	"fmt"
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
	s := openTest(t)
	p := Principal{ID: "60001019906", Name: "Mari Maasikas"}
	sess := Session{
		Service:        "health",
		UserAgent:      "Mozilla/5.0 (test)",
		Cookies:        testCookies(),
		ExpiresAt:      1767225600,
		RefreshedAt:    1767222000,
		UnsettledSince: 1767222123,
		CreatedAt:      1767139200,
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
	s := openTest(t)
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
	s := openTest(t)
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
	s := openTest(t)
	cases := []struct {
		name string
		call func() error
	}{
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
	s := openTest(t)
	sess := Session{Service: "health", UserAgent: "agent", Cookies: testCookies(), CreatedAt: 10}
	if err := s.SaveLogin(Principal{ID: "1", Name: "One"}, sess); err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	if err := execRaw(s, `UPDATE sessions SET cookies = 'not json at all' WHERE service = 'health'`); err != nil {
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
	s := openTest(t)
	sess := Session{Service: "health", UserAgent: "agent", Cookies: testCookies(), CreatedAt: 10}
	if err := s.SaveLogin(Principal{ID: "1", Name: "One"}, sess); err != nil {
		t.Fatalf("SaveLogin: %v", err)
	}
	if err := execRaw(s, `UPDATE sessions SET cookies = '{"name": "SESSION"}' WHERE service = 'health'`); err != nil {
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
		name  string
		write string
	}{
		{"expires_at is not a number", `UPDATE sessions SET expires_at = 'invalid' WHERE service = 'health'`},
		{"refreshed_at is not a number", `UPDATE sessions SET refreshed_at = 'invalid' WHERE service = 'health'`},
		{"created_at is not a number", `UPDATE sessions SET created_at = 'invalid' WHERE service = 'health'`},
		{"unsettled_since is not a number", `UPDATE sessions SET unsettled_since = 'invalid' WHERE service = 'health'`},
		{"cookies is null", `UPDATE sessions SET cookies = 'null' WHERE service = 'health'`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := openTest(t)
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
			if err := execRaw(s, c.write); err != nil {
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

func TestServiceEnabledDefault(t *testing.T) {
	s := openTest(t)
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
	s := openTest(t)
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
	s := openTest(t)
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

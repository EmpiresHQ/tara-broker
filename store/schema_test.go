package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// legacyDir creates a broker.db at the given schema version (0 means no
// schema at all), runs setup against the raw connection and closes it.
func legacyDir(t *testing.T, version int, setup func(db *sql.DB)) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("creating %s: %v", dir, err)
	}
	raw, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("opening a raw database: %v", err)
	}
	mustExec := func(query string, args ...any) {
		t.Helper()
		if _, err := raw.Exec(query, args...); err != nil {
			t.Fatalf("running a statement on the legacy database: %v", err)
		}
	}
	for _, step := range []struct {
		version int
		sql     string
	}{
		{1, schemaV1}, {2, schemaV2}, {3, schemaV3}, {4, schemaV4}, {5, schemaV5}, {6, schemaV6}, {7, schemaV7}, {8, schemaV8}, {9, schemaV9}, {10, schemaV10},
	} {
		if version >= step.version {
			mustExec(step.sql)
		}
	}
	if version > 0 {
		mustExec(`INSERT INTO meta(key, value) VALUES('schema_version', ?)`, strconv.Itoa(version))
	}
	if setup != nil {
		setup(raw)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("closing the raw database: %v", err)
	}
	return dir
}

// TestV5DefaultsOff migrates a version-4 database holding existing installer
// tokens, exact grants, tool limits and a selector rule to version 5: the new
// may_login flag defaults to off, every existing row stays exactly as it was,
// and the legacy creation path still defaults off after the upgrade.
func TestV5DefaultsOff(t *testing.T) {
	const (
		installerLabel = "installer-agent"
		installerAt    = int64(1700000000)
	)
	installerHash := testTokenHash(70)
	revokedHash := testTokenHash(71)
	var installerID, revokedID int64
	dir := legacyDir(t, 4, func(db *sql.DB) {
		exec := func(query string, args ...any) int64 {
			t.Helper()
			res, err := db.Exec(query, args...)
			if err != nil {
				t.Fatalf("seeding the version-4 database: %v", err)
			}
			id, err := res.LastInsertId()
			if err != nil {
				t.Fatalf("reading a seeded row id: %v", err)
			}
			return id
		}
		installerID = exec(`INSERT INTO tokens(label, hash, created_at) VALUES(?, ?, ?)`,
			installerLabel, installerHash, installerAt)
		exec(`INSERT INTO grants(token_id, service, principal_id, actor_id, write, limited) VALUES(?, 'health', ?, ?, 1, 1)`,
			installerID, identityOwnerCode, identityOwnerCode)
		exec(`INSERT INTO grant_tools(token_id, service, principal_id, actor_id, tool, write) VALUES(?, 'health', ?, ?, 'appointments', 1)`,
			installerID, identityOwnerCode, identityOwnerCode)
		exec(`INSERT INTO grant_tools(token_id, service, principal_id, actor_id, tool, write) VALUES(?, 'health', ?, ?, 'prescriptions', 0)`,
			installerID, identityOwnerCode, identityOwnerCode)
		exec(`INSERT INTO grants(token_id, service, principal_id, actor_id, write, limited) VALUES(?, 'health', ?, ?, 0, 0)`,
			installerID, identityOwnerCode, identityChildCode)
		exec(`INSERT INTO grant_rules(token_id, service, selector, person_id, owner_id, write, limited) VALUES(?, 'health', 'self', NULL, NULL, 0, 0)`,
			installerID)
		revokedID = exec(`INSERT INTO tokens(label, hash, created_at, revoked_at) VALUES(?, ?, ?, ?)`,
			"retired-agent", revokedHash, installerAt-10, installerAt-5)
	})

	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open of a version-4 database: %v", err)
	}
	defer s.Close()

	if v := metaValue(t, s, "schema_version"); v != "11" {
		t.Errorf("schema_version is %q after the upgrade, want \"11\"", v)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM pragma_table_info('tokens') WHERE name = 'may_login'`); n != 1 {
		t.Errorf("tokens has %d may_login columns after the upgrade, want 1", n)
	}
	for _, id := range []int64{installerID, revokedID} {
		var flag int64
		if err := queryOne(s, []any{&flag}, `SELECT may_login FROM tokens WHERE id = ?`, id); err != nil {
			t.Fatalf("reading may_login of an upgraded token: %v", err)
		}
		if flag != 0 {
			t.Errorf("may_login is %d for upgraded token %d, want the default 0", flag, id)
		}
	}

	tokens, err := s.ListTokens()
	if err != nil {
		t.Fatalf("ListTokens: %v", err)
	}
	if len(tokens) != 2 {
		t.Fatalf("ListTokens returned %d tokens after the upgrade, want 2", len(tokens))
	}
	for _, tok := range tokens {
		if tok.MayLogin {
			t.Errorf("ListTokens returned token %d with MayLogin true after the upgrade, want false", tok.ID)
		}
	}
	found, err := s.FindToken(installerHash)
	if err != nil {
		t.Fatalf("FindToken of the installer token: %v", err)
	}
	if found.ID != installerID || found.Label != installerLabel || found.CreatedAt != installerAt || found.MayLogin {
		t.Errorf("FindToken returned the installer token with unexpected id, label, creation time or MayLogin")
	}

	wantGrants := []Grant{
		{
			Service: "health", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode, Write: true,
			Tools: []ToolAccess{{Name: "appointments", Write: true}, {Name: "prescriptions"}},
		},
		{Service: "health", PrincipalID: identityOwnerCode, ActorID: identityChildCode},
		{Service: "health", Selector: GrantSelf},
	}
	gotGrants, err := s.GrantsOf(installerID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	if diff := grantRowDiff(gotGrants, wantGrants); len(diff) > 0 {
		t.Errorf("GrantsOf after the upgrade differs in %s", strings.Join(diff, ", "))
	}
	wantCounts := grantCounts{grants: 2, grantTools: 2, rules: 1, ruleTools: 0}
	expectGrantCounts(t, "after the upgrade", readGrantCounts(t, s, installerID), wantCounts)

	// The legacy creation path still defaults off, and the grant wrapper keeps
	// that default through an edit.
	fresh, err := s.CreateToken("fresh-agent", testTokenHash(72), testGrants(), installerAt+10, nil)
	if err != nil {
		t.Fatalf("CreateToken on the upgraded store: %v", err)
	}
	if fresh.MayLogin {
		t.Error("CreateToken returned MayLogin true, want the default off")
	}
	if err := s.ReplaceGrants(fresh.ID, testGrants()[:1], installerAt+20, nil); err != nil {
		t.Fatalf("ReplaceGrants on the upgraded store: %v", err)
	}
	expectMayLogin(t, s, fresh.ID, testTokenHash(72), false)
}

func TestIdentityMigrationRollback(t *testing.T) {
	const code = "60001019906"
	dir := legacyDir(t, 3, func(db *sql.DB) {
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := db.Exec(query, args...); err != nil {
				t.Fatalf("inserting a legacy fixture row: %v", err)
			}
		}
		// A conflicting object late in the v4 DDL forces the step to fail
		// after earlier statements and the seed have already run.
		exec(`CREATE TABLE practitioner_refusals (bogus INTEGER)`)
		exec(`INSERT INTO principals(service, id, name, updated_at) VALUES('health', ?, 'Mari Maasikas', 100)`, code)
		exec(`INSERT INTO actors(service, principal_id, id, name, kind, relation, switchable, checked_at)
			VALUES('health', ?, ?, 'Mari Maasikas', 'person', 'SELF', 'no', 110)`, code, code)
		exec(`INSERT INTO sessions(service, user_agent, cookies, expires_at, refreshed_at, unsettled_since, created_at)
			VALUES('health', 'UA', '[]', 500, 100, NULL, 100)`)
	})

	if _, err := Open(dir); err == nil {
		t.Fatal("Open succeeded despite the failing v4 upgrade")
	}

	raw, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("opening the raw database after the failed upgrade: %v", err)
	}
	var version string
	if err := raw.QueryRow(`SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&version); err != nil {
		t.Fatalf("reading schema_version after the failed upgrade: %v", err)
	}
	if version != "3" {
		t.Errorf("schema_version is %q after the failed upgrade, want \"3\"", version)
	}
	for _, name := range []string{
		"known_identities", "identity_sources", "owner_contact", "care_assignments",
		"care_routes", "care_targets", "grant_rules", "grant_rule_tools", "grant_scope",
		"owner_care",
	} {
		var n int64
		if err := raw.QueryRow(
			`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&n); err != nil {
			t.Fatalf("looking for table %q after the failed upgrade: %v", name, err)
		}
		if n != 0 {
			t.Errorf("table %q survived the rolled-back upgrade", name)
		}
	}
	var principalID string
	if err := raw.QueryRow(`SELECT id FROM principals WHERE service = 'health'`).Scan(&principalID); err != nil {
		t.Fatalf("reading the legacy principal after the failed upgrade: %v", err)
	}
	if principalID != code {
		t.Error("the legacy principal id changed during the failed upgrade")
	}
	var actors int64
	if err := raw.QueryRow(`SELECT count(*) FROM actors`).Scan(&actors); err != nil {
		t.Fatalf("counting legacy actors after the failed upgrade: %v", err)
	}
	if actors != 1 {
		t.Errorf("actors holds %d rows after the failed upgrade, want 1", actors)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("closing the raw database: %v", err)
	}

	// Removing the obstruction lets the very same upgrade succeed and seed.
	raw2, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("reopening the raw database: %v", err)
	}
	if _, err := raw2.Exec(`DROP TABLE practitioner_refusals`); err != nil {
		t.Fatalf("dropping the conflicting table: %v", err)
	}
	if err := raw2.Close(); err != nil {
		t.Fatalf("closing the raw database: %v", err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open after removing the conflict: %v", err)
	}
	defer s.Close()
	if v := metaValue(t, s, "schema_version"); v != "11" {
		t.Errorf("schema_version is %q after the retried upgrade, want \"11\"", v)
	}
	byCode := identitiesByCode(t, s)
	owner, ok := byCode[code]
	if !ok {
		t.Fatal("the seeded identity is missing after the retried upgrade")
	}
	if len(owner.Sources) != 1 {
		t.Fatalf("the seeded identity has %d sources, want 1", len(owner.Sources))
	}
	expectSource(t, owner, 0, "health", "principal", "Mari Maasikas", 100, 110)
}

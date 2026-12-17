package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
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
		{1, schemaV1}, {2, schemaV2}, {3, schemaV3},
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
	if v := metaValue(t, s, "schema_version"); v != "4" {
		t.Errorf("schema_version is %q after the retried upgrade, want \"4\"", v)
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

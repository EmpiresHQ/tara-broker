package store

import (
	"database/sql"
	"fmt"
	"reflect"
	"testing"
)

const legacyHealthCode = "60001019906"

// TestContactMigration upgrades fresh, v1, v2 and v3 databases to v4 in one
// step and leaves every existing key untouched.
func TestContactMigration(t *testing.T) {
	for _, version := range []int{0, 1, 2, 3} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			var tokenID int64
			var wantGrants []Grant
			var wantTokenHash []byte
			wantSession := Session{
				Service:        "health",
				UserAgent:      "legacy-agent",
				Cookies:        testCookies(),
				ExpiresAt:      900,
				RefreshedAt:    100,
				UnsettledSince: 0,
				CreatedAt:      100,
			}
			dir := legacyDir(t, version, func(db *sql.DB) {
				if version == 0 {
					return
				}
				exec := func(query string, args ...any) sql.Result {
					t.Helper()
					res, err := db.Exec(query, args...)
					if err != nil {
						t.Fatalf("inserting a legacy fixture row: %v", err)
					}
					return res
				}
				exec(`INSERT INTO services(name, enabled) VALUES('health', 1)`)
				exec(`INSERT INTO principals(service, id, name, updated_at) VALUES('health', ?, 'Mari Maasikas', 100)`,
					legacyHealthCode)
				cookiesJSON, err := encodeCookies(wantSession.Cookies)
				if err != nil {
					t.Fatalf("encoding fixture cookies: %v", err)
				}
				exec(`INSERT INTO sessions(service, user_agent, cookies, expires_at, refreshed_at, unsettled_since, created_at)
					VALUES('health', ?, ?, ?, ?, NULL, ?)`,
					wantSession.UserAgent, cookiesJSON, wantSession.ExpiresAt, wantSession.RefreshedAt, wantSession.CreatedAt)
				exec(`INSERT INTO actors(service, principal_id, id, name, kind, relation, switchable, checked_at)
					VALUES('health', ?, ?, 'Mari Maasikas', 'person', 'SELF', 'no', 110)`,
					legacyHealthCode, legacyHealthCode)
				exec(`INSERT INTO actors(service, principal_id, id, name, kind, relation, switchable, checked_at)
					VALUES('health', ?, '51203011234', 'Jaan Maasikas', 'person', 'CHILD1', 'yes', 120)`,
					legacyHealthCode)

				wantTokenHash = testTokenHash(byte(100 + version))
				res := exec(`INSERT INTO tokens(label, hash, created_at) VALUES(?, ?, ?)`,
					tokenTestLabel, wantTokenHash, tokenTestAt)
				id, err := res.LastInsertId()
				if err != nil {
					t.Fatalf("reading the fixture token id: %v", err)
				}
				tokenID = id
				switch version {
				case 1:
					exec(`INSERT INTO grants(token_id, service, principal_id, actor_id) VALUES(?, 'health', ?, ?)`,
						tokenID, legacyHealthCode, legacyHealthCode)
					exec(`INSERT INTO grants(token_id, service, principal_id, actor_id) VALUES(?, 'health', ?, '51203011234')`,
						tokenID, legacyHealthCode)
					wantGrants = []Grant{
						{Service: "health", PrincipalID: legacyHealthCode, ActorID: legacyHealthCode},
						{Service: "health", PrincipalID: legacyHealthCode, ActorID: "51203011234"},
					}
				case 2:
					exec(`INSERT INTO grants(token_id, service, principal_id, actor_id, write)
						VALUES(?, 'health', ?, ?, 1)`, tokenID, legacyHealthCode, legacyHealthCode)
					exec(`INSERT INTO grants(token_id, service, principal_id, actor_id, write)
						VALUES(?, 'health', ?, '51203011234', 0)`, tokenID, legacyHealthCode)
					wantGrants = []Grant{
						{Service: "health", PrincipalID: legacyHealthCode, ActorID: legacyHealthCode, Write: true},
						{Service: "health", PrincipalID: legacyHealthCode, ActorID: "51203011234"},
					}
				case 3:
					exec(`INSERT INTO grants(token_id, service, principal_id, actor_id, write, limited)
						VALUES(?, 'health', ?, ?, 0, 1)`, tokenID, legacyHealthCode, legacyHealthCode)
					exec(`INSERT INTO grant_tools(token_id, service, principal_id, actor_id, tool, write)
						VALUES(?, 'health', ?, ?, 'prescriptions', 0)`,
						tokenID, legacyHealthCode, legacyHealthCode)
					exec(`INSERT INTO grants(token_id, service, principal_id, actor_id, write, limited)
						VALUES(?, 'health', ?, '51203011234', 1, 0)`, tokenID, legacyHealthCode)
					wantGrants = []Grant{
						{
							Service: "health", PrincipalID: legacyHealthCode, ActorID: legacyHealthCode,
							Tools: []ToolAccess{{Name: "prescriptions"}},
						},
						{Service: "health", PrincipalID: legacyHealthCode, ActorID: "51203011234", Write: true},
					}
				}
			})

			s, err := Open(dir)
			if err != nil {
				t.Fatalf("Open of a version-%d database: %v", version, err)
			}
			if v := metaValue(t, s, "schema_version"); v != "4" {
				t.Fatalf("schema_version is %q after the upgrade, want \"4\"", v)
			}
			for _, name := range []string{
				"meta", "services", "principals", "sessions", "actors", "tokens",
				"grants", "grant_tools", "admin", "audit",
				"known_identities", "identity_sources", "owner_contact",
				"care_assignments", "care_routes", "care_targets",
				"grant_rules", "grant_rule_tools", "grant_scope",
				"owner_care", "practitioner_refusals",
			} {
				if n := tableCount(t, s, name); n != 1 {
					t.Errorf("table %q exists %d times after the upgrade, want 1", name, n)
				}
			}

			// The singleton contact row exists in its initial state.
			if n := rowCount(t, s, `SELECT count(*) FROM owner_contact`); n != 1 {
				t.Fatalf("owner_contact holds %d rows after the upgrade, want 1", n)
			}
			var mode, manualCode, phone, phoneHint string
			var personID, hintPersonID sql.NullInt64
			var revision int64
			if err := queryOne(s, []any{&mode, &personID, &manualCode, &phone, &hintPersonID, &phoneHint, &revision},
				`SELECT mode, person_id, manual_code, phone, hint_person_id, phone_hint, revision
				 FROM owner_contact WHERE id = 1`); err != nil {
				t.Fatalf("reading the initial owner_contact row: %v", err)
			}
			if mode != "auto" {
				t.Errorf("initial owner_contact mode is %q, want %q", mode, "auto")
			}
			if personID.Valid {
				t.Error("initial owner_contact has a person_id, want NULL")
			}
			if manualCode != "" || phone != "" || phoneHint != "" {
				t.Error("initial owner_contact carries a code, phone or hint, want empty values")
			}
			if hintPersonID.Valid {
				t.Error("initial owner_contact has a hint_person_id, want NULL")
			}
			if revision != 1 {
				t.Errorf("initial owner_contact revision is %d, want 1", revision)
			}

			if version > 0 {
				p, err := s.LoadPrincipal("health")
				if err != nil {
					t.Fatalf("LoadPrincipal after the upgrade: %v", err)
				}
				if p.ID != legacyHealthCode || p.Name != "Mari Maasikas" {
					t.Error("the stored principal changed during the upgrade")
				}
				sess, err := s.LoadSession("health")
				if err != nil {
					t.Fatalf("LoadSession after the upgrade: %v", err)
				}
				if !reflect.DeepEqual(sess, wantSession) {
					t.Error("the stored session changed during the upgrade")
				}
				actors, err := s.ListActors("health", legacyHealthCode)
				if err != nil {
					t.Fatalf("ListActors after the upgrade: %v", err)
				}
				if len(actors) != 2 {
					t.Fatalf("ListActors returned %d rows after the upgrade, want 2", len(actors))
				}
				self := actorByID(t, actors, legacyHealthCode)
				if self.Name != "Mari Maasikas" || self.Kind != "person" || self.Relation != "SELF" ||
					self.Switchable != "no" || self.CheckedAt != 110 {
					t.Error("the cached principal actor changed during the upgrade")
				}
				child := actorByID(t, actors, "51203011234")
				if child.Name != "Jaan Maasikas" || child.Kind != "person" || child.Relation != "CHILD1" ||
					child.Switchable != "yes" || child.CheckedAt != 120 {
					t.Error("the cached child actor changed during the upgrade")
				}
				grants, err := s.GrantsOf(tokenID)
				if err != nil {
					t.Fatalf("GrantsOf after the upgrade: %v", err)
				}
				if diff := grantDiff(grants, wantGrants); len(diff) > 0 {
					t.Errorf("GrantsOf returned grants that differ in %v", diff)
				}
				tok, err := s.FindToken(wantTokenHash)
				if err != nil {
					t.Fatalf("FindToken after the upgrade: %v", err)
				}
				if tok.ID != tokenID || tok.Label != tokenTestLabel || tok.CreatedAt != tokenTestAt {
					t.Error("the stored token changed during the upgrade")
				}
			}

			// A sentinel revision proves the upgrade and its seed ran once only.
			if err := execRaw(s, `UPDATE owner_contact SET revision = 7 WHERE id = 1`); err != nil {
				t.Fatalf("writing the revision sentinel: %v", err)
			}
			if err := s.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			s2, err := Open(dir)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			defer s2.Close()
			if v := metaValue(t, s2, "schema_version"); v != "4" {
				t.Errorf("schema_version is %q after a reopen, want \"4\"", v)
			}
			var gotRevision int64
			if err := queryOne(s2, []any{&gotRevision}, `SELECT revision FROM owner_contact WHERE id = 1`); err != nil {
				t.Fatalf("reading the revision after reopen: %v", err)
			}
			if gotRevision != 7 {
				t.Errorf("owner_contact revision is %d after reopen, want 7 (migration ran twice)", gotRevision)
			}
			if n := rowCount(t, s2, `SELECT count(*) FROM owner_contact`); n != 1 {
				t.Errorf("owner_contact holds %d rows after reopen, want 1", n)
			}
		})
	}
}

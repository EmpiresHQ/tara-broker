package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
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
			if v := metaValue(t, s, "schema_version"); v != "16" {
				t.Fatalf("schema_version is %q after the upgrade, want \"16\"", v)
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
				unlockTestStore(t, s)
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
			if v := metaValue(t, s2, "schema_version"); v != "16" {
				t.Errorf("schema_version is %q after a reopen, want \"16\"", v)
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

// seedAdminSetup gives the store an administrative password hash, without which
// the owner contact writes are refused.
func seedAdminSetup(t *testing.T, s *Store) {
	t.Helper()
	if err := s.SetAdminHash("test-admin-hash", 1, nil); err != nil {
		t.Fatalf("seeding the admin setup: %v", err)
	}
}

// seedVerifiedLogin stores one verified login of a service: the principal row,
// the registry observation and the session, with an optional phone hint.
func seedPrincipal(t *testing.T, s *Store, service, id, name string, at int64, hint string) {
	t.Helper()
	unlockTestStore(t, s)
	err := s.SaveLogin(Principal{ID: id, Name: name}, Session{
		Service:     service,
		UserAgent:   "test-agent",
		Cookies:     testCookies(),
		ExpiresAt:   at + 3600,
		RefreshedAt: at,
		CreatedAt:   at,
		LoginPerson: true,
		PhoneHint:   hint,
	})
	if err != nil {
		t.Fatalf("seeding a verified login for service %q: %v", service, err)
	}
}

// expectOwnerContact compares a resolved owner contact field by field. Failure
// messages never print a personal code, a phone number or the whole struct.
func expectOwnerContact(t *testing.T, what string, got, want OwnerContact) {
	t.Helper()
	if got.Mode != want.Mode {
		t.Errorf("%s: mode is %q, want %q", what, got.Mode, want.Mode)
	}
	if got.IDCode != want.IDCode {
		t.Errorf("%s: the resolved personal code does not match", what)
	}
	if got.Phone != want.Phone {
		t.Errorf("%s: the resolved phone does not match", what)
	}
	if got.PersonID != want.PersonID {
		t.Errorf("%s: person reference is %d, want %d", what, got.PersonID, want.PersonID)
	}
	if got.Revision != want.Revision {
		t.Errorf("%s: revision is %d, want %d", what, got.Revision, want.Revision)
	}
}

// TestContactValidation checks that every argument of the contact writes is
// validated explicitly and that a refused write leaves the singleton alone.
func TestContactValidation(t *testing.T) {
	const (
		phoneMarker = "+37250000000"
		shortCode   = "6000101990"
		badCode     = "6000101990A"
	)
	s := openTest(t)

	// Without an admin setup both writes are refused and nothing changes.
	if err := s.SaveOwnerContact(OwnerContact{IDCode: identityOwnerCode, Phone: phoneMarker, Revision: 1}, 10); err == nil {
		t.Fatal("SaveOwnerContact succeeded without an admin setup")
	}
	if err := s.ClearOwnerContact(1, 10); err == nil {
		t.Fatal("ClearOwnerContact succeeded without an admin setup")
	}
	if !s.Healthy() {
		t.Error("a refused write without an admin setup cleared the healthy flag")
	}
	initial, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact on a fresh store: %v", err)
	}
	expectOwnerContact(t, "fresh store", initial, OwnerContact{Mode: "auto", Revision: 1})

	seedAdminSetup(t, s)
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")
	owner, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact: %v", err)
	}
	if owner.Mode != "auto" || owner.IDCode != identityOwnerCode || owner.PersonID <= 0 || owner.Revision != 2 {
		t.Fatal("one verified principal was not resolved as the automatic owner")
	}

	rejected := []struct {
		name string
		args OwnerContact
	}{
		{"missing selector", OwnerContact{Phone: phoneMarker, Revision: owner.Revision}},
		{"conflicting selectors", OwnerContact{PersonID: owner.PersonID, IDCode: identityOwnerCode, Revision: owner.Revision}},
		{"negative person reference", OwnerContact{PersonID: -1, Revision: owner.Revision}},
		{"unknown person reference", OwnerContact{PersonID: 9999, Revision: owner.Revision}},
		{"short code", OwnerContact{IDCode: shortCode, Revision: owner.Revision}},
		{"non-digit code", OwnerContact{IDCode: badCode, Revision: owner.Revision}},
		{"phone without plus", OwnerContact{IDCode: identityOwnerCode, Phone: "37250000000", Revision: owner.Revision}},
		{"phone with leading zero", OwnerContact{IDCode: identityOwnerCode, Phone: "+0123456789", Revision: owner.Revision}},
		{"phone too short", OwnerContact{IDCode: identityOwnerCode, Phone: "+3725000", Revision: owner.Revision}},
		{"phone with a letter", OwnerContact{IDCode: identityOwnerCode, Phone: "+3725000000a", Revision: owner.Revision}},
		{"save in auto mode", OwnerContact{Mode: "auto", PersonID: owner.PersonID, Revision: owner.Revision}},
		{"save in cleared mode", OwnerContact{Mode: "cleared", PersonID: owner.PersonID, Revision: owner.Revision}},
		{"negative time", OwnerContact{PersonID: owner.PersonID, Revision: owner.Revision}},
	}
	for i, tc := range rejected {
		at := int64(20)
		if tc.name == "negative time" {
			at = -1
		}
		err := s.SaveOwnerContact(tc.args, at)
		if err == nil {
			t.Errorf("SaveOwnerContact accepted %s", tc.name)
		} else {
			for _, marker := range []string{phoneMarker, shortCode, badCode, identityOwnerCode, "37250000000"} {
				if strings.Contains(err.Error(), marker) {
					t.Errorf("the error for %s contains a contact value", tc.name)
				}
			}
		}
		if !s.Healthy() {
			t.Errorf("%s: a refused write cleared the healthy flag", tc.name)
		}
		got, err := s.OwnerContact()
		if err != nil {
			t.Fatalf("OwnerContact after rejected %s: %v", tc.name, err)
		}
		expectOwnerContact(t, fmt.Sprintf("after rejected %s (#%d)", tc.name, i), got, owner)
	}
	if err := s.ClearOwnerContact(0, 20); err == nil {
		t.Error("ClearOwnerContact accepted revision zero")
	}
	if err := s.ClearOwnerContact(owner.Revision, -1); err == nil {
		t.Error("ClearOwnerContact accepted a negative time")
	}

	// A represented child is not a proven owner candidate.
	if err := s.ReplaceActors("health", identityOwnerCode, []ActorRow{
		{ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "no", CheckedAt: 110},
		{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 110},
	}); err != nil {
		t.Fatalf("ReplaceActors: %v", err)
	}
	if err := s.ObservePerson("health", identityOwnerCode, ActorRow{
		ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 120,
	}, ""); err != nil {
		t.Fatalf("ObservePerson for a child: %v", err)
	}
	child, err := s.KnownIdentity(identityChildCode)
	if err != nil {
		t.Fatalf("KnownIdentity for the child: %v", err)
	}
	if err := s.SaveOwnerContact(OwnerContact{PersonID: child.PersonID, Revision: owner.Revision}, 30); err == nil {
		t.Error("SaveOwnerContact accepted a represented child as the owner")
	}
	current, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after rejecting the child: %v", err)
	}
	expectOwnerContact(t, "after rejecting the child", current, owner)

	// A manual code alone is allowed while the owner is not yet known, and a
	// blank phone leaves the phone empty.
	if err := s.SaveOwnerContact(OwnerContact{IDCode: identityOtherCode, Revision: owner.Revision}, 40); err != nil {
		t.Fatal("SaveOwnerContact rejected a manual personal code without a phone")
	}
	manual, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after a manual save: %v", err)
	}
	expectOwnerContact(t, "manual code alone", manual, OwnerContact{
		Mode: "selected", IDCode: identityOtherCode, Phone: "", PersonID: 0, Revision: owner.Revision + 1,
	})

	// A valid confirmed phone is stored, and an empty phone removes it again.
	if err := s.SaveOwnerContact(OwnerContact{IDCode: identityOtherCode, Phone: phoneMarker, Revision: manual.Revision}, 50); err != nil {
		t.Fatal("SaveOwnerContact rejected a valid E.164 phone")
	}
	withPhone, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after saving a phone: %v", err)
	}
	expectOwnerContact(t, "manual code with a phone", withPhone, OwnerContact{
		Mode: "selected", IDCode: identityOtherCode, Phone: phoneMarker, PersonID: 0, Revision: manual.Revision + 1,
	})
	if err := s.SaveOwnerContact(OwnerContact{IDCode: identityOtherCode, Phone: "", Revision: withPhone.Revision}, 60); err != nil {
		t.Fatal("SaveOwnerContact rejected removing the phone")
	}
	noPhone, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after removing the phone: %v", err)
	}
	expectOwnerContact(t, "phone removed", noPhone, OwnerContact{
		Mode: "selected", IDCode: identityOtherCode, Phone: "", PersonID: 0, Revision: withPhone.Revision + 1,
	})

	// A short but valid E.164 number (plus eight digits) is accepted too.
	if err := s.SaveOwnerContact(OwnerContact{IDCode: identityOtherCode, Phone: "+37250000", Revision: noPhone.Revision}, 70); err != nil {
		t.Fatal("SaveOwnerContact rejected a valid eight-digit E.164 phone")
	}
	short, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the short phone: %v", err)
	}
	if short.Phone != "+37250000" {
		t.Error("the accepted eight-digit E.164 phone was not stored")
	}
}

// TestContactClear checks that clearing erases both values while advancing the
// revision, forbids stale resurrection and keeps the registry crossed by restart.
func TestContactClear(t *testing.T) {
	const phone = "+37250000002"
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	seedAdminSetup(t, s)
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")

	owner, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact: %v", err)
	}
	if owner.Mode != "auto" || owner.IDCode != identityOwnerCode || owner.PersonID <= 0 || owner.Revision != 2 {
		t.Fatal("one verified principal was not resolved as the automatic owner")
	}
	if err := s.SaveOwnerContact(OwnerContact{PersonID: owner.PersonID, Phone: phone, Revision: owner.Revision}, 110); err != nil {
		t.Fatal("SaveOwnerContact rejected a proven owner with a valid phone")
	}
	saved, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the save: %v", err)
	}
	expectOwnerContact(t, "saved owner", saved, OwnerContact{
		Mode: "selected", IDCode: identityOwnerCode, Phone: phone, PersonID: owner.PersonID, Revision: owner.Revision + 1,
	})

	if err := s.ClearOwnerContact(saved.Revision, 120); err != nil {
		t.Fatal("ClearOwnerContact rejected the current revision")
	}
	cleared, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the clear: %v", err)
	}
	expectOwnerContact(t, "cleared owner", cleared, OwnerContact{Mode: "cleared", Revision: saved.Revision + 1})

	// The row really erased both the selection and the hint columns.
	var personID, hintPerson sql.NullInt64
	var manualCode, storedPhone, hintPhone string
	if err := queryOne(s, []any{&personID, &manualCode, &storedPhone, &hintPerson, &hintPhone},
		`SELECT person_id, manual_code, phone, hint_person_id, phone_hint FROM owner_contact WHERE id = 1`); err != nil {
		t.Fatalf("reading the cleared owner contact row: %v", err)
	}
	if personID.Valid || manualCode != "" || storedPhone != "" || hintPerson.Valid || hintPhone != "" {
		t.Error("ClearOwnerContact left a contact value in the row")
	}

	// Clearing never deletes the shared registry.
	ids, err := s.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities: %v", err)
	}
	if len(ids) != 1 || ids[0].IDCode != identityOwnerCode {
		t.Error("ClearOwnerContact changed the shared registry")
	}

	// A stale save cannot resurrect the cleared contact, and a stale clear is
	// refused.
	if err := s.SaveOwnerContact(OwnerContact{PersonID: owner.PersonID, Phone: phone, Revision: saved.Revision}, 130); err == nil {
		t.Fatal("a stale SaveOwnerContact resurrected the cleared contact")
	}
	if err := s.ClearOwnerContact(saved.Revision, 131); err == nil {
		t.Fatal("a stale ClearOwnerContact was accepted")
	}
	still, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the stale writes: %v", err)
	}
	expectOwnerContact(t, "after the stale writes", still, OwnerContact{Mode: "cleared", Revision: saved.Revision + 1})

	// Restart keeps the cleared mode and the revision.
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	afterRestart, err := reopened.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the restart: %v", err)
	}
	expectOwnerContact(t, "cleared owner after the restart", afterRestart, OwnerContact{Mode: "cleared", Revision: saved.Revision + 1})
}

// TestContactAuditRollback forces the audit insert to fail and checks that the
// whole write rolls back and that no contact value ever reaches audit or an
// error text.
func TestContactAuditRollback(t *testing.T) {
	const (
		phoneMarker = "+37250000003"
		nextPhone   = "+37250000004"
		codeMarker  = identityOwnerCode
	)
	s := openTest(t)
	seedAdminSetup(t, s)
	seedPrincipal(t, s, "health", codeMarker, "Mari Maasikas", 100, "")

	owner, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact: %v", err)
	}
	if owner.Mode != "auto" || owner.PersonID <= 0 {
		t.Fatal("the verified owner was not resolved for the rollback test")
	}
	if err := s.SaveOwnerContact(OwnerContact{PersonID: owner.PersonID, Phone: phoneMarker, Revision: owner.Revision}, 110); err != nil {
		t.Fatal("SaveOwnerContact rejected a valid selection")
	}
	before, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the first save: %v", err)
	}
	rows := auditRows(t, s)

	if err := execRaw(s, `CREATE TEMP TRIGGER audit_fail BEFORE INSERT ON audit
		BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
		t.Fatalf("installing the failing audit trigger: %v", err)
	}

	saveErr := s.SaveOwnerContact(OwnerContact{
		PersonID: before.PersonID, Phone: nextPhone, Revision: before.Revision,
	}, 120)
	if saveErr == nil {
		t.Fatal("SaveOwnerContact succeeded while the audit insert failed")
	}
	for _, marker := range []string{codeMarker, phoneMarker, nextPhone} {
		if strings.Contains(saveErr.Error(), marker) {
			t.Fatal("the rollback error text of a save contains a contact value")
		}
	}
	after, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the failed save: %v", err)
	}
	expectOwnerContact(t, "after a failed save audit", after, before)
	if n := auditRows(t, s); n != rows {
		t.Errorf("a failed save audit left %d new audit row(s), want none", n-rows)
	}

	clearErr := s.ClearOwnerContact(before.Revision, 121)
	if clearErr == nil {
		t.Fatal("ClearOwnerContact succeeded while the audit insert failed")
	}
	for _, marker := range []string{codeMarker, phoneMarker, nextPhone} {
		if strings.Contains(clearErr.Error(), marker) {
			t.Fatal("the rollback error text of a clear contains a contact value")
		}
	}
	after, err = s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the failed clear: %v", err)
	}
	expectOwnerContact(t, "after a failed clear audit", after, before)
	if n := auditRows(t, s); n != rows {
		t.Errorf("a failed clear audit left %d new audit row(s), want none", n-rows)
	}

	for _, marker := range []string{codeMarker, phoneMarker, nextPhone} {
		if auditPersistedMarker(t, s, marker, 0) {
			t.Error("a stored audit row contains a contact value")
		}
	}

	if err := execRaw(s, `DROP TRIGGER audit_fail`); err != nil {
		t.Fatalf("dropping the failing audit trigger: %v", err)
	}
	if err := s.SaveOwnerContact(OwnerContact{
		PersonID: before.PersonID, Phone: nextPhone, Revision: before.Revision,
	}, 130); err != nil {
		t.Fatal("SaveOwnerContact after the audit trigger was dropped failed")
	}
	if n := auditRows(t, s); n != rows+1 {
		t.Errorf("a successful save wrote %d audit rows, want 1", n-rows)
	}
	last, err := s.AuditList(0, 1)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	if len(last) != 1 {
		t.Fatalf("AuditList returned %d rows, want 1", len(last))
	}
	if last[0].Kind != "admin" || last[0].Agent != "admin" || last[0].Tool != "login-details-save" ||
		last[0].Service != "" || last[0].RequestedActor != "" || last[0].VerifiedActor != "" ||
		last[0].Outcome != "ok" || last[0].At != 130 || last[0].FinishedAt != 130 {
		t.Error("the audit row of a contact save is not the fixed login-details-save admin event")
	}
	saved, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the successful save: %v", err)
	}
	if err := s.ClearOwnerContact(saved.Revision, 140); err != nil {
		t.Fatal("ClearOwnerContact after the audit trigger was dropped failed")
	}
	last, err = s.AuditList(0, 1)
	if err != nil {
		t.Fatalf("AuditList after the clear: %v", err)
	}
	if len(last) != 1 || last[0].Tool != "login-details-clear" || last[0].Kind != "admin" ||
		last[0].Agent != "admin" || last[0].Service != "" || last[0].RequestedActor != "" ||
		last[0].VerifiedActor != "" || last[0].Outcome != "ok" || last[0].At != 140 {
		t.Error("the audit row of a contact clear is not the fixed login-details-clear admin event")
	}
	for _, marker := range []string{codeMarker, phoneMarker, nextPhone} {
		if auditPersistedMarker(t, s, marker, 0) {
			t.Error("the audit rows of the contact writes contain a contact value")
		}
	}
}

// TestContactSyncErrorRollsBack checks that an owner-resolution write fails and
// rolls back when the contact state cannot be read, while a write that does not
// touch owner resolution still succeeds.
func TestContactSyncErrorRollsBack(t *testing.T) {
	s := openTest(t)
	seedAdminSetup(t, s)
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")
	before, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact: %v", err)
	}
	if before.Mode != "auto" || before.IDCode != identityOwnerCode || before.Revision != 2 {
		t.Fatal("the verified principal was not resolved before the registry became unreadable")
	}

	if err := execRaw(s, `ALTER TABLE known_identities RENAME TO known_identities_away`); err != nil {
		t.Fatalf("making the registry unreadable: %v", err)
	}
	// A write that does not touch owner resolution still succeeds.
	if err := s.AuditEvent(AuditRow{At: 110, Kind: "admin", Agent: "admin", Tool: "login", Outcome: "ok"}); err != nil {
		t.Fatal("an unrelated write failed while the contact state was unreadable")
	}
	// A write that changes the stored principal must not change the automatic
	// owner silently: the unreadable contact state fails it and rolls it back.
	err = s.SaveLogin(Principal{ID: identityOtherCode, Name: "Other Person"}, Session{
		Service:     "health",
		UserAgent:   "test-agent",
		Cookies:     testCookies(),
		ExpiresAt:   500,
		RefreshedAt: 200,
		CreatedAt:   200,
	})
	if err == nil {
		t.Fatal("a principal change succeeded while the owner contact state was unreadable")
	}
	if err := execRaw(s, `ALTER TABLE known_identities_away RENAME TO known_identities`); err != nil {
		t.Fatalf("restoring the registry: %v", err)
	}
	p, err := s.LoadPrincipal("health")
	if err != nil {
		t.Fatalf("LoadPrincipal: %v", err)
	}
	if p.ID != identityOwnerCode {
		t.Error("the rolled back principal change was kept")
	}
	after, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the rollback: %v", err)
	}
	expectOwnerContact(t, "after the rolled back write", after, before)
	if n := auditRows(t, s); n != 1 {
		t.Errorf("audit holds %d rows after one unrelated write and one rolled back write, want 1", n)
	}
}

// TestOwnerContactEmail checks that the booking e-mail is stored, read back,
// protected by the revision guard and removed by a clear.
func TestOwnerContactEmail(t *testing.T) {
	const (
		email       = "owner@example.test"
		otherEmail  = "other@example.test"
		phoneMarker = "+37250000021"
	)
	s := openTest(t)
	seedAdminSetup(t, s)
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")

	owner, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact: %v", err)
	}
	if owner.Mode != "auto" || owner.PersonID <= 0 {
		t.Fatal("the verified owner was not resolved as the automatic owner")
	}
	if err := s.SaveOwnerContact(OwnerContact{
		PersonID: owner.PersonID, Phone: phoneMarker, Email: email, Revision: owner.Revision,
	}, 110); err != nil {
		t.Fatal("SaveOwnerContact rejected a valid e-mail")
	}
	saved, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after saving an e-mail: %v", err)
	}
	if saved.Email != email {
		t.Error("the saved booking e-mail was not read back")
	}
	if saved.Phone != phoneMarker {
		t.Error("saving the e-mail dropped the confirmed phone")
	}
	if saved.Revision != owner.Revision+1 {
		t.Errorf("revision is %d after saving an e-mail, want %d", saved.Revision, owner.Revision+1)
	}

	// A stale revision cannot replace the stored e-mail.
	staleErr := s.SaveOwnerContact(OwnerContact{
		PersonID: owner.PersonID, Phone: phoneMarker, Email: otherEmail, Revision: owner.Revision,
	}, 120)
	if staleErr == nil {
		t.Fatal("a stale SaveOwnerContact replaced the booking e-mail")
	}
	if strings.Contains(staleErr.Error(), otherEmail) {
		t.Error("the stale-revision error contains the rejected e-mail")
	}
	afterStale, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after a stale save: %v", err)
	}
	if afterStale.Email != email || afterStale.Revision != saved.Revision {
		t.Error("a stale save changed the stored booking e-mail or revision")
	}

	// A blank e-mail removes the e-mail while keeping the phone.
	if err := s.SaveOwnerContact(OwnerContact{
		PersonID: owner.PersonID, Phone: phoneMarker, Email: "", Revision: saved.Revision,
	}, 130); err != nil {
		t.Fatal("SaveOwnerContact rejected clearing the e-mail with a blank value")
	}
	blank, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after clearing the e-mail: %v", err)
	}
	if blank.Email != "" {
		t.Error("a blank e-mail did not remove the stored booking e-mail")
	}

	// Setting it again and clearing the contact removes the e-mail too.
	if err := s.SaveOwnerContact(OwnerContact{
		PersonID: owner.PersonID, Phone: phoneMarker, Email: email, Revision: blank.Revision,
	}, 140); err != nil {
		t.Fatal("SaveOwnerContact rejected setting the e-mail again")
	}
	restored, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after restoring the e-mail: %v", err)
	}
	if err := s.ClearOwnerContact(restored.Revision, 150); err != nil {
		t.Fatalf("ClearOwnerContact: %v", err)
	}
	cleared, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after clear: %v", err)
	}
	if cleared.Mode != "cleared" || cleared.Email != "" || cleared.Phone != "" {
		t.Error("ClearOwnerContact left the booking e-mail or phone behind")
	}
	var storedEmail string
	if err := queryOne(s, []any{&storedEmail}, `SELECT email FROM owner_contact WHERE id = 1`); err != nil {
		t.Fatalf("reading the stored email column: %v", err)
	}
	if storedEmail != "" {
		t.Error("ClearOwnerContact left the email column non-empty")
	}
}

// TestOwnerContactEmailInvalid checks the table of malformed booking e-mail
// addresses: every one is refused without echoing it and leaves the contact
// alone.
func TestOwnerContactEmailInvalid(t *testing.T) {
	const goodEmail = "owner@example.test"
	cases := []struct {
		name  string
		email string
	}{
		{"no at", "plainaddress"},
		{"two ats", "a@b@c.test"},
		{"empty local part", "@example.test"},
		{"empty domain", "owner@"},
		{"domain without dot", "owner@localhost"},
		{"space in local part", "own er@example.test"},
		{"space in domain", "owner@exam ple.test"},
		{"newline control", "owner@example.test\n"},
		{"nul control", "owner\x00@example.test"},
		{"too long", strings.Repeat("a", 250) + "@example.test"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openTest(t)
			seedAdminSetup(t, s)
			seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")
			owner, err := s.OwnerContact()
			if err != nil {
				t.Fatalf("OwnerContact: %v", err)
			}
			if err := s.SaveOwnerContact(OwnerContact{
				PersonID: owner.PersonID, Email: goodEmail, Revision: owner.Revision,
			}, 110); err != nil {
				t.Fatal("SaveOwnerContact rejected the baseline e-mail")
			}
			before, err := s.OwnerContact()
			if err != nil {
				t.Fatalf("OwnerContact after baseline save: %v", err)
			}
			err = s.SaveOwnerContact(OwnerContact{
				PersonID: owner.PersonID, Email: tc.email, Revision: before.Revision,
			}, 120)
			if err == nil {
				t.Fatal("SaveOwnerContact accepted an invalid e-mail")
			}
			if tc.email != "" && strings.Contains(err.Error(), tc.email) {
				t.Error("the error contains the rejected e-mail")
			}
			if !s.Healthy() {
				t.Error("a refused e-mail cleared the healthy flag")
			}
			after, err := s.OwnerContact()
			if err != nil {
				t.Fatalf("OwnerContact after rejected e-mail: %v", err)
			}
			if after.Email != goodEmail || after.Revision != before.Revision {
				t.Error("a rejected e-mail changed the stored value or revision")
			}
		})
	}
}

// TestMigrateV8ToV9 upgrades an existing version-8 database: it keeps the
// stored owner contact and gains an empty booking e-mail column.
func TestMigrateV8ToV9(t *testing.T) {
	const (
		manualCode = identityOwnerCode
		phone      = "+37250000022"
		revision   = int64(5)
	)
	dir := legacyDir(t, 8, func(db *sql.DB) {
		if _, err := db.Exec(
			`UPDATE owner_contact SET mode = 'selected', person_id = NULL, manual_code = ?,
			 phone = ?, revision = ? WHERE id = 1`, manualCode, phone, revision); err != nil {
			t.Fatalf("seeding the version-8 owner contact: %v", err)
		}
	})
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open of a version-8 database: %v", err)
	}
	defer s.Close()
	if v := metaValue(t, s, "schema_version"); v != "16" {
		t.Errorf("schema_version is %q after the upgrade, want \"16\"", v)
	}
	var email string
	if err := queryOne(s, []any{&email}, `SELECT email FROM owner_contact WHERE id = 1`); err != nil {
		t.Fatalf("reading the new email column: %v", err)
	}
	if email != "" {
		t.Error("the migrated owner contact does not have an empty e-mail")
	}
	got, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the upgrade: %v", err)
	}
	if got.Mode != "selected" || got.IDCode != manualCode || got.Phone != phone || got.Email != "" || got.Revision != revision {
		t.Error("the version-8 owner contact was not preserved with an empty e-mail")
	}
}

package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

const (
	identityOwnerCode       = "60001019906"
	identityChildCode       = "51203011234"
	identityFinesCode       = "40102030405"
	identityOtherCode       = "49901010001"
	identityRelationCode    = "39001010009"
	identityEqualCode       = "49001010001"
	identityBlankCode       = "39001010002"
	identityBlankOnlyCode   = "31001010003"
	identityEmptyNameCode   = "32001010005"
	identityRoleCode        = "38001010004"
	identityUnknownCode     = "99999999999"
	identityMalformedCode   = "6000101990"
	identityNonDigitCode    = "6000101990A"
	identityUnmergedNewCode = "33001010006"
)

// mergeObs runs one transaction-local merge observation.
func mergeObs(t *testing.T, s *Store, service, role, code, name string, at int64) {
	t.Helper()
	err := s.write(func(tx *sql.Tx) error {
		_, err := mergePerson(tx, service, role, code, name, at)
		return err
	})
	if err != nil {
		t.Fatalf("mergePerson for service %q role %q: %v", service, role, err)
	}
}

// identitiesByCode reads every identity, asserts the returned ordering and
// returns them keyed by personal code. Failure messages never print a code.
func identitiesByCode(t *testing.T, s *Store) map[string]KnownIdentity {
	t.Helper()
	ids, err := s.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities: %v", err)
	}
	byCode := make(map[string]KnownIdentity, len(ids))
	var previous int64
	for i, id := range ids {
		if id.PersonID <= 0 {
			t.Errorf("identity %d has non-positive PersonID %d", i, id.PersonID)
		}
		if i > 0 && id.PersonID <= previous {
			t.Errorf("identities are not sorted by PersonID at row %d", i)
		}
		previous = id.PersonID
		if _, duplicate := byCode[id.IDCode]; duplicate {
			t.Errorf("KnownIdentities returned a duplicate row at index %d", i)
		}
		byCode[id.IDCode] = id
		for j := 1; j < len(id.Sources); j++ {
			prev, cur := id.Sources[j-1], id.Sources[j]
			if prev.Service > cur.Service || (prev.Service == cur.Service && prev.Role >= cur.Role) {
				t.Errorf("identity %d sources are not sorted by service and role at index %d", i, j)
			}
		}
	}
	return byCode
}

// expectSource asserts one source of an identity without printing identifiers.
func expectSource(t *testing.T, id KnownIdentity, index int, service, role, name string, first, last int64) {
	t.Helper()
	if index >= len(id.Sources) {
		t.Fatalf("identity has %d sources, want at least %d", len(id.Sources), index+1)
	}
	src := id.Sources[index]
	if src.Service != service {
		t.Errorf("source %d service does not match", index)
	}
	if src.Role != role {
		t.Errorf("source %d role does not match", index)
	}
	if src.Name != name {
		t.Errorf("source %d name does not match", index)
	}
	if src.FirstSeen != first {
		t.Errorf("source %d first_seen is %d, want %d", index, src.FirstSeen, first)
	}
	if src.LastSeen != last {
		t.Errorf("source %d last_seen is %d, want %d", index, src.LastSeen, last)
	}
}

func TestIdentityMerge(t *testing.T) {
	s := openUnlockedTest(t)

	// Two portals with different spellings, plus an out-of-order older
	// observation that widens first_seen without rolling the name back.
	mergeObs(t, s, "health", "principal", identityOwnerCode, "Mari Maasikas", 100)
	mergeObs(t, s, "eesti", "principal", identityOwnerCode, "MARI MAASIKAS", 200)
	mergeObs(t, s, "health", "principal", identityOwnerCode, "Mari Older", 50)

	// Equal times pick the lexicographically smaller name in one source, and
	// the service then role order across sources.
	mergeObs(t, s, "health", "principal", identityEqualCode, "Zeta", 300)
	mergeObs(t, s, "eesti", "principal", identityEqualCode, "Alpha", 300)
	mergeObs(t, s, "health", "principal", identityEqualCode, "Beta", 300)
	mergeObs(t, s, "health", "principal", identityEqualCode, "Aardvark", 300)
	mergeObs(t, s, "health", "principal", identityEqualCode, "Zzz", 300)
	mergeObs(t, s, "eesti", "principal", identityEqualCode, "Newest", 301)
	mergeObs(t, s, "eesti", "principal", identityEqualCode, "Old", 250)

	mergeObs(t, s, "health", "principal", identityRoleCode, "Ppp", 400)
	mergeObs(t, s, "health", "represented", identityRoleCode, "Rrr", 400)
	mergeObs(t, s, "health", "represented", identityRoleCode, "Aaa", 400)

	// Blank observations never clear a name and never advance name_at.
	mergeObs(t, s, "health", "principal", identityBlankCode, "Mari", 100)
	mergeObs(t, s, "health", "principal", identityBlankCode, "", 200)
	mergeObs(t, s, "health", "principal", identityBlankCode, "   ", 300)
	mergeObs(t, s, "health", "principal", identityBlankCode, "Zed", 150)

	mergeObs(t, s, "eesti", "represented", identityBlankOnlyCode, "", 100)
	mergeObs(t, s, "eesti", "represented", identityBlankOnlyCode, "   ", 300)
	mergeObs(t, s, "eesti", "represented", identityBlankOnlyCode, "Johanna", 250)

	mergeObs(t, s, "health", "represented", identityEmptyNameCode, "", 120)

	byCode := identitiesByCode(t, s)
	if len(byCode) != 6 {
		t.Fatalf("KnownIdentities returned %d identities, want 6", len(byCode))
	}

	owner, ok := byCode[identityOwnerCode]
	if !ok {
		t.Fatal("the merged two-portal identity is missing")
	}
	if owner.Name != "MARI MAASIKAS" {
		t.Error("display name does not match the newest source's name")
	}
	if owner.FirstSeen != 50 || owner.LastSeen != 200 {
		t.Errorf("identity first/last seen are %d/%d, want 50/200", owner.FirstSeen, owner.LastSeen)
	}
	if len(owner.Sources) != 2 {
		t.Fatalf("the merged identity has %d sources, want 2", len(owner.Sources))
	}
	expectSource(t, owner, 0, "eesti", "principal", "MARI MAASIKAS", 200, 200)
	expectSource(t, owner, 1, "health", "principal", "Mari Maasikas", 50, 100)

	equal, ok := byCode[identityEqualCode]
	if !ok {
		t.Fatal("the equal-time identity is missing")
	}
	if equal.Name != "Newest" {
		t.Error("display name does not match the newest source's name")
	}
	if equal.FirstSeen != 250 || equal.LastSeen != 301 {
		t.Errorf("identity first/last seen are %d/%d, want 250/301", equal.FirstSeen, equal.LastSeen)
	}
	if len(equal.Sources) != 2 {
		t.Fatalf("the equal-time identity has %d sources, want 2", len(equal.Sources))
	}
	expectSource(t, equal, 0, "eesti", "principal", "Newest", 250, 301)
	expectSource(t, equal, 1, "health", "principal", "Aardvark", 300, 300)

	role, ok := byCode[identityRoleCode]
	if !ok {
		t.Fatal("the role-tie identity is missing")
	}
	if role.Name != "Ppp" {
		t.Error("display name does not match the principal role's name")
	}
	if len(role.Sources) != 2 {
		t.Fatalf("the role-tie identity has %d sources, want 2", len(role.Sources))
	}
	expectSource(t, role, 0, "health", "principal", "Ppp", 400, 400)
	expectSource(t, role, 1, "health", "represented", "Aaa", 400, 400)

	blank, ok := byCode[identityBlankCode]
	if !ok {
		t.Fatal("the blank-observation identity is missing")
	}
	if blank.Name != "Zed" {
		t.Error("display name does not match the observation after the blanks")
	}
	if len(blank.Sources) != 1 {
		t.Fatalf("the blank-observation identity has %d sources, want 1", len(blank.Sources))
	}
	expectSource(t, blank, 0, "health", "principal", "Zed", 100, 300)

	blankOnly, ok := byCode[identityBlankOnlyCode]
	if !ok {
		t.Fatal("the late-name identity is missing")
	}
	if blankOnly.Name != "Johanna" {
		t.Error("display name does not match the first nonblank name")
	}
	expectSource(t, blankOnly, 0, "eesti", "represented", "Johanna", 100, 300)

	empty, ok := byCode[identityEmptyNameCode]
	if !ok {
		t.Fatal("the name-less identity is missing")
	}
	if empty.Name != "" {
		t.Error("name of a blank-only identity is not empty")
	}
	expectSource(t, empty, 0, "health", "represented", "", 120, 120)

	// KnownIdentities returns copies rather than internal state.
	first, err := s.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities: %v", err)
	}
	firstSourceCount := len(first[0].Sources)
	first[0].Name = "MUTATED"
	first[0].Sources[0].Name = "MUTATED"
	first[0].Sources = append(first[0].Sources, IdentitySource{Service: "x"})
	again, err := s.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities after mutation: %v", err)
	}
	if again[0].Name == "MUTATED" || again[0].Sources[0].Name == "MUTATED" ||
		len(again[0].Sources) != firstSourceCount {
		t.Error("KnownIdentities returned state aliased with the caller's copy")
	}

	// KnownIdentity reads one identity and requires valid evidence.
	one, err := s.KnownIdentity(identityOwnerCode)
	if err != nil {
		t.Fatalf("KnownIdentity: %v", err)
	}
	if one.PersonID != owner.PersonID || one.IDCode != owner.IDCode || one.Name != owner.Name ||
		one.FirstSeen != owner.FirstSeen || one.LastSeen != owner.LastSeen ||
		len(one.Sources) != len(owner.Sources) {
		t.Error("KnownIdentity returned an identity that differs from KnownIdentities")
	}
	for _, code := range []string{identityUnknownCode, "", identityMalformedCode, identityNonDigitCode} {
		if _, err := s.KnownIdentity(code); !errors.Is(err, ErrNotFound) {
			t.Errorf("KnownIdentity for an unknown or malformed code returned %v, want ErrNotFound", err)
		}
	}

	// Invalid observations are rejected before touching the row.
	before := len(again)
	for _, bad := range []struct {
		name                string
		service, role, code string
		at                  int64
	}{
		{"empty service", "", "principal", identityUnmergedNewCode, 10},
		{"unknown role", "health", "child", identityUnmergedNewCode, 10},
		{"malformed code", "health", "principal", "12345", 10},
		{"negative time", "health", "principal", identityUnmergedNewCode, -1},
	} {
		err := s.write(func(tx *sql.Tx) error {
			_, err := mergePerson(tx, bad.service, bad.role, bad.code, "Name", bad.at)
			return err
		})
		if err == nil {
			t.Errorf("%s: mergePerson returned no error", bad.name)
		}
	}
	after, err := s.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities after rejected observations: %v", err)
	}
	if len(after) != before {
		t.Errorf("KnownIdentities holds %d rows after rejected observations, want %d", len(after), before)
	}
}

func TestSeedOwnerAndChild(t *testing.T) {
	t.Run("legacy principals and actors", func(t *testing.T) {
		dir := legacyDir(t, 3, func(db *sql.DB) {
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := db.Exec(query, args...); err != nil {
					t.Fatalf("inserting a legacy fixture row: %v", err)
				}
			}
			exec(`INSERT INTO principals(service, id, name, updated_at) VALUES('health', ?, 'Mari Maasikas', 100)`,
				identityOwnerCode)
			exec(`INSERT INTO principals(service, id, name, updated_at) VALUES('eesti', ?, 'MARI MAASIKAS', 200)`,
				"EE"+identityOwnerCode)
			exec(`INSERT INTO principals(service, id, name, updated_at) VALUES('fines', ?, 'Fines Person', 90)`,
				identityFinesCode)
			exec(`INSERT INTO principals(service, id, name, updated_at) VALUES('other', ?, 'Other Person', 250)`,
				identityOtherCode)
			actors := []struct {
				id, name, kind, relation, switchable string
				at                                   int64
			}{
				{identityOwnerCode, "Mari Maasikas", "person", "SELF", "no", 110},
				{identityChildCode, "Jaan Maasikas", "person", "CHILD1", "yes", 120},
				{identityRelationCode, "Relation Trick", "person", "SELF", "no", 130},
				{"12345678", "Example OÜ", "company", "OWNER", "no", 120},
				{"PATIENT-42", "Local Person", "person", "SELF", "no", 120},
				{"10101010101", "Eleven OÜ", "company", "OWNER", "no", 120},
			}
			for _, a := range actors {
				exec(`INSERT INTO actors(service, principal_id, id, name, kind, relation, switchable, checked_at)
					VALUES('health', ?, ?, ?, ?, ?, ?, ?)`,
					identityOwnerCode, a.id, a.name, a.kind, a.relation, a.switchable, a.at)
			}
		})
		s, err := Open(dir)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer s.Close()

		byCode := identitiesByCode(t, s)
		if len(byCode) != 4 {
			t.Fatalf("KnownIdentities returned %d identities, want 4", len(byCode))
		}

		owner, ok := byCode[identityOwnerCode]
		if !ok {
			t.Fatal("the owner identity is missing")
		}
		if owner.Name != "MARI MAASIKAS" {
			t.Error("owner display name does not match the newest source's name")
		}
		if owner.FirstSeen != 100 || owner.LastSeen != 200 {
			t.Errorf("owner first/last seen are %d/%d, want 100/200", owner.FirstSeen, owner.LastSeen)
		}
		if len(owner.Sources) != 2 {
			t.Fatalf("owner has %d sources, want 2", len(owner.Sources))
		}
		expectSource(t, owner, 0, "eesti", "principal", "MARI MAASIKAS", 200, 200)
		expectSource(t, owner, 1, "health", "principal", "Mari Maasikas", 100, 110)

		child, ok := byCode[identityChildCode]
		if !ok {
			t.Fatal("the child identity is missing")
		}
		if child.Name != "Jaan Maasikas" {
			t.Error("child display name does not match")
		}
		if len(child.Sources) != 1 {
			t.Fatalf("child has %d sources, want 1", len(child.Sources))
		}
		expectSource(t, child, 0, "health", "represented", "Jaan Maasikas", 120, 120)

		relation, ok := byCode[identityRelationCode]
		if !ok {
			t.Fatal("the actor with a SELF relation label is missing")
		}
		if len(relation.Sources) != 1 {
			t.Fatalf("the relation-label identity has %d sources, want 1", len(relation.Sources))
		}
		expectSource(t, relation, 0, "health", "represented", "Relation Trick", 130, 130)

		fines, ok := byCode[identityFinesCode]
		if !ok {
			t.Fatal("the fines principal identity is missing")
		}
		if len(fines.Sources) != 1 {
			t.Fatalf("the fines identity has %d sources, want 1", len(fines.Sources))
		}
		expectSource(t, fines, 0, "fines", "principal", "Fines Person", 90, 90)

		for _, rejected := range []string{identityOtherCode, "12345678", "PATIENT-42", "10101010101"} {
			if _, ok := byCode[rejected]; ok {
				t.Error("an unseeded service or non-person actor became a known identity")
			}
		}

		// Seeding never rewrites the stored principal keys.
		eesti, err := s.LoadPrincipal("eesti")
		if err != nil {
			t.Fatalf("LoadPrincipal eesti: %v", err)
		}
		if eesti.ID != "EE"+identityOwnerCode {
			t.Error("migration rewrote the stored eesti principal id")
		}
		other, err := s.LoadPrincipal("other")
		if err != nil {
			t.Fatalf("LoadPrincipal other: %v", err)
		}
		if other.ID != identityOtherCode {
			t.Error("migration rewrote the unseeded service's principal id")
		}
	})

	t.Run("rejects unusable principals and local actors", func(t *testing.T) {
		dir := legacyDir(t, 3, func(db *sql.DB) {
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := db.Exec(query, args...); err != nil {
					t.Fatalf("inserting a legacy fixture row: %v", err)
				}
			}
			exec(`INSERT INTO principals(service, id, name, updated_at) VALUES('health', 'HEALTH-LOCAL', 'Local', 100)`)
			exec(`INSERT INTO principals(service, id, name, updated_at) VALUES('fines', '12345678', 'Company', 100)`)
			exec(`INSERT INTO principals(service, id, name, updated_at) VALUES('eesti', 'EE123', 'Short', 100)`)
			exec(`INSERT INTO actors(service, principal_id, id, name, kind, relation, switchable, checked_at)
				VALUES('health', 'HEALTH-LOCAL', ?, 'Jaan Maasikas', 'person', 'CHILD1', 'unknown', 100)`,
				identityChildCode)
			exec(`INSERT INTO actors(service, principal_id, id, name, kind, relation, switchable, checked_at)
				VALUES('health', 'HEALTH-LOCAL', 'LOCAL-1', 'Local Child', 'person', 'CHILD1', 'unknown', 100)`)
		})
		s, err := Open(dir)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer s.Close()

		byCode := identitiesByCode(t, s)
		if len(byCode) != 1 {
			t.Fatalf("KnownIdentities returned %d identities, want 1", len(byCode))
		}
		child, ok := byCode[identityChildCode]
		if !ok {
			t.Fatal("the valid child under an opaque principal is missing")
		}
		if len(child.Sources) != 1 {
			t.Fatalf("child has %d sources, want 1", len(child.Sources))
		}
		expectSource(t, child, 0, "health", "represented", "Jaan Maasikas", 100, 100)
	})

	t.Run("actor cached under an earlier principal", func(t *testing.T) {
		const earlierPrincipal = "49001010007"
		const earlierChild = "49301010008"
		dir := legacyDir(t, 3, func(db *sql.DB) {
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := db.Exec(query, args...); err != nil {
					t.Fatalf("inserting a legacy fixture row: %v", err)
				}
			}
			exec(`INSERT INTO principals(service, id, name, updated_at) VALUES('health', ?, 'Mari Maasikas', 100)`,
				identityOwnerCode)
			exec(`INSERT INTO actors(service, principal_id, id, name, kind, relation, switchable, checked_at)
				VALUES('health', ?, ?, 'Earlier Child', 'person', 'CHILD1', 'yes', 95)`,
				earlierPrincipal, earlierChild)
		})
		s, err := Open(dir)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer s.Close()

		byCode := identitiesByCode(t, s)
		child, ok := byCode[earlierChild]
		if !ok {
			t.Fatal("the child cached under an earlier principal is missing")
		}
		if len(child.Sources) != 1 {
			t.Fatalf("the earlier-principal child has %d sources, want 1", len(child.Sources))
		}
		expectSource(t, child, 0, "health", "represented", "Earlier Child", 95, 95)
	})
}

// TestLoginRegistryAtomic checks that a verified login records its principal in
// the registry in the same transaction as the principal and session rows: a
// failed session write leaves no observation behind, and a save without the
// verified-login marker records nothing. Failure messages never print codes.
func TestLoginRegistryAtomic(t *testing.T) {
	s := openUnlockedTest(t)

	if err := execRaw(s, `CREATE TEMP TRIGGER sessions_fail BEFORE INSERT ON sessions
		BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
		t.Fatalf("installing the failing session trigger: %v", err)
	}
	p := Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}
	sess := Session{
		Service:     "health",
		UserAgent:   "agent",
		Cookies:     testCookies(),
		ExpiresAt:   200,
		RefreshedAt: 190,
		CreatedAt:   100,
		LoginPerson: true,
	}
	if err := s.SaveLogin(p, sess); err == nil {
		t.Fatal("SaveLogin returned nil while the session write failed")
	}
	if got := identitiesByCode(t, s); len(got) != 0 {
		t.Errorf("a failed login write left %d identity observation(s), want none", len(got))
	}
	if n := rowCount(t, s, `SELECT count(*) FROM principals`); n != 0 {
		t.Errorf("a failed login write left %d principal row(s), want none", n)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM sessions`); n != 0 {
		t.Errorf("a failed login write left %d session row(s), want none", n)
	}

	if err := execRaw(s, `DROP TRIGGER sessions_fail`); err != nil {
		t.Fatalf("dropping the failing session trigger: %v", err)
	}

	// The other direction: a registry write that fails must roll the principal
	// and the session back with it, which only holds in one transaction.
	if err := execRaw(s, `CREATE TEMP TRIGGER identity_sources_fail BEFORE INSERT ON identity_sources
		BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
		t.Fatalf("installing the failing registry trigger: %v", err)
	}
	if err := s.SaveLogin(p, sess); err == nil {
		t.Fatal("SaveLogin returned nil while the registry write failed")
	}
	if got := identitiesByCode(t, s); len(got) != 0 {
		t.Errorf("a failed registry write left %d identity row(s), want none", len(got))
	}
	if n := rowCount(t, s, `SELECT count(*) FROM principals`); n != 0 {
		t.Errorf("a failed registry write left %d principal row(s), want none", n)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM sessions`); n != 0 {
		t.Errorf("a failed registry write left %d session row(s), want none", n)
	}
	if err := execRaw(s, `DROP TRIGGER identity_sources_fail`); err != nil {
		t.Fatalf("dropping the failing registry trigger: %v", err)
	}

	if err := s.SaveLogin(p, sess); err != nil {
		t.Fatalf("SaveLogin after the triggers were dropped: %v", err)
	}
	byCode := identitiesByCode(t, s)
	if len(byCode) != 1 {
		t.Fatalf("a successful login recorded %d identities, want 1", len(byCode))
	}
	owner, ok := byCode[identityOwnerCode]
	if !ok {
		t.Fatal("the successful login recorded no identity for its principal")
	}
	if owner.Name != p.Name {
		t.Error("the login identity name does not match the principal's name")
	}
	if owner.FirstSeen != 100 || owner.LastSeen != 100 {
		t.Errorf("the login identity first/last seen are %d/%d, want 100/100", owner.FirstSeen, owner.LastSeen)
	}
	if len(owner.Sources) != 1 {
		t.Fatalf("the login identity has %d sources, want 1", len(owner.Sources))
	}
	expectSource(t, owner, 0, "health", "principal", p.Name, 100, 100)

	// A plain save (no verified-login marker) stores the session but teaches the
	// registry nothing.
	if err := s.SaveLogin(Principal{ID: identityOtherCode, Name: "Other Person"}, Session{
		Service:     "health",
		UserAgent:   "agent",
		Cookies:     testCookies(),
		ExpiresAt:   200,
		RefreshedAt: 190,
		CreatedAt:   150,
	}); err != nil {
		t.Fatalf("SaveLogin without the verified-login marker: %v", err)
	}
	after := identitiesByCode(t, s)
	if len(after) != 1 {
		t.Fatalf("a save without the verified-login marker left %d identities, want 1", len(after))
	}
	if _, ok := after[identityOtherCode]; ok {
		t.Error("a save without the verified-login marker observed its principal")
	}
}

// TestLoginPhoneHintAtomic checks that a verified phone suggestion is stored
// in the login transaction and rolled back with it, and that ObservePerson
// persists a principal hint only for the matching verified person.
func TestLoginPhoneHintAtomic(t *testing.T) {
	s := openUnlockedTest(t)
	const hint = "+37250000000"

	ownerContact := func(t *testing.T) (hintPerson sql.NullInt64, hintPhone string, revision int64) {
		t.Helper()
		if err := queryOne(s, []any{&hintPerson, &hintPhone, &revision},
			`SELECT hint_person_id, phone_hint, revision FROM owner_contact WHERE id = 1`); err != nil {
			t.Fatalf("reading owner_contact: %v", err)
		}
		return hintPerson, hintPhone, revision
	}

	if err := execRaw(s, `CREATE TEMP TRIGGER sessions_hint_fail BEFORE INSERT ON sessions
		BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
		t.Fatalf("installing the failing session trigger: %v", err)
	}
	p := Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}
	sess := Session{
		Service:     "health",
		UserAgent:   "agent",
		Cookies:     testCookies(),
		ExpiresAt:   200,
		RefreshedAt: 190,
		CreatedAt:   100,
		LoginPerson: true,
		PhoneHint:   hint,
	}
	if err := s.SaveLogin(p, sess); err == nil {
		t.Fatal("SaveLogin returned nil while the session write failed")
	}
	hintPerson, hintPhone, revision := ownerContact(t)
	if hintPerson.Valid || hintPhone != "" || revision != 1 {
		t.Errorf("a failed login write changed owner_contact (valid=%v, phone set=%v, revision=%d)",
			hintPerson.Valid, hintPhone != "", revision)
	}
	if err := execRaw(s, `DROP TRIGGER sessions_hint_fail`); err != nil {
		t.Fatalf("dropping the failing session trigger: %v", err)
	}

	if err := s.SaveLogin(p, sess); err != nil {
		t.Fatalf("SaveLogin with a phone hint: %v", err)
	}
	byCode := identitiesByCode(t, s)
	owner, ok := byCode[identityOwnerCode]
	if !ok {
		t.Fatal("the successful login recorded no identity for its principal")
	}
	hintPerson, hintPhone, revision = ownerContact(t)
	if !hintPerson.Valid || hintPerson.Int64 != owner.PersonID {
		t.Error("the login did not store the hint against the verified person")
	}
	if hintPhone != hint {
		t.Error("the login did not store the phone hint")
	}
	if revision != 2 {
		t.Errorf("owner_contact revision = %d, want 2 after the first hint", revision)
	}

	// An invalid phone suggestion is refused before anything is written.
	badSess := sess
	badSess.PhoneHint = "12345"
	if err := s.SaveLogin(p, badSess); err == nil {
		t.Fatal("SaveLogin accepted a malformed phone suggestion")
	}
	// An unchanged sighting does not advance the revision.
	if err := s.ObservePerson("health", identityOwnerCode, ActorRow{
		ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF",
		Switchable: "unknown", CheckedAt: 200,
	}, hint); err != nil {
		t.Fatalf("ObservePerson with the same hint: %v", err)
	}
	if _, _, got := ownerContact(t); got != 2 {
		t.Errorf("owner_contact revision = %d after an unchanged hint, want 2", got)
	}
	// A represented child's observation never writes the owner's hint.
	if err := s.ReplaceActors("health", identityOwnerCode, []ActorRow{{
		ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1",
		Switchable: "unknown", CheckedAt: 200,
	}}); err != nil {
		t.Fatalf("seeding the child actor: %v", err)
	}
	if err := s.ObservePerson("health", identityOwnerCode, ActorRow{
		ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1",
		Switchable: "unknown", CheckedAt: 200,
	}, "+37250000001"); err != nil {
		t.Fatalf("ObservePerson for a child: %v", err)
	}
	_, gotPhone, _ := ownerContact(t)
	if gotPhone != hint {
		t.Error("a child observation changed the owner phone hint")
	}
}

// TestOneKnownOwner checks that one person known through two portals resolves
// automatically in auto mode, with no owner input and no extra revision bump
// for the second portal.
func TestOneKnownOwner(t *testing.T) {
	s := openUnlockedTest(t)
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")
	seedPrincipal(t, s, "eesti", "EE"+identityOwnerCode, "MARI MAASIKAS", 200, "")

	identity, err := s.KnownIdentity(identityOwnerCode)
	if err != nil {
		t.Fatalf("KnownIdentity: %v", err)
	}
	contact, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact: %v", err)
	}
	expectOwnerContact(t, "one owner known through two portals", contact, OwnerContact{
		Mode: "auto", IDCode: identityOwnerCode, PersonID: identity.PersonID, Revision: 2,
	})

	form, err := s.ContactForm()
	if err != nil {
		t.Fatalf("ContactForm: %v", err)
	}
	if len(form.Candidates) != 1 {
		t.Fatalf("ContactForm returned %d candidates for one person on two portals, want 1", len(form.Candidates))
	}
	if form.Candidates[0].IDCode != identityOwnerCode || form.Candidates[0].PersonID != identity.PersonID {
		t.Error("the candidate is not the one person both portals proved")
	}
	if len(form.Candidates[0].Sources) != 2 {
		t.Errorf("the candidate has %d portal sources, want 2", len(form.Candidates[0].Sources))
	}
	expectOwnerContact(t, "form contact", form.Contact, contact)
	if form.PhoneHint != "" {
		t.Error("an owner with no portal phone has a phone hint")
	}
}

// TestOwnerAmbiguity checks that two verified principals leave the automatic
// mode without any silent choice and that a represented child never becomes a
// candidate.
func TestOwnerAmbiguity(t *testing.T) {
	s := openUnlockedTest(t)
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")
	seedPrincipal(t, s, "fines", identityFinesCode, "Fines Person", 200, "")

	contact, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact: %v", err)
	}
	expectOwnerContact(t, "two verified principals", contact, OwnerContact{Mode: "auto", Revision: 3})

	form, err := s.ContactForm()
	if err != nil {
		t.Fatalf("ContactForm: %v", err)
	}
	if len(form.Candidates) != 2 {
		t.Fatalf("ContactForm returned %d candidates for two principals, want 2", len(form.Candidates))
	}
	if form.Candidates[0].PersonID >= form.Candidates[1].PersonID {
		t.Error("candidates are not sorted by registry reference")
	}
	seen := map[string]bool{form.Candidates[0].IDCode: true, form.Candidates[1].IDCode: true}
	if !seen[identityOwnerCode] || !seen[identityFinesCode] {
		t.Error("the candidates are not exactly the two proved principals")
	}
	expectOwnerContact(t, "ambiguous form contact", form.Contact, OwnerContact{Mode: "auto", Revision: 3})

	// A represented child never becomes an owner candidate or a tie-break.
	if err := s.ReplaceActors("health", identityOwnerCode, []ActorRow{
		{ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "no", CheckedAt: 210},
		{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 210},
	}); err != nil {
		t.Fatalf("ReplaceActors: %v", err)
	}
	if err := s.ObservePerson("health", identityOwnerCode, ActorRow{
		ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 220,
	}, ""); err != nil {
		t.Fatalf("ObservePerson for a child: %v", err)
	}
	after, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after a represented child sighting: %v", err)
	}
	expectOwnerContact(t, "after a represented child sighting", after, OwnerContact{Mode: "auto", Revision: 3})
	form, err = s.ContactForm()
	if err != nil {
		t.Fatalf("ContactForm after a represented child sighting: %v", err)
	}
	if len(form.Candidates) != 2 {
		t.Fatalf("a represented child changed the candidate count to %d, want 2", len(form.Candidates))
	}
	for _, candidate := range form.Candidates {
		if candidate.IDCode == identityChildCode {
			t.Error("a represented child became an owner candidate")
		}
	}
}

// TestClearSurvivesRediscovery checks that a cleared owner contact stays off
// across a fresh verified login, actor discovery and a restart, and that no
// portal phone suggestion is stored any more.
func TestClearSurvivesRediscovery(t *testing.T) {
	const phone = "+37250000005"
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	seedAdminSetup(t, s)
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, phone)

	owner, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact: %v", err)
	}
	if owner.Mode != "auto" || owner.IDCode != identityOwnerCode || owner.PersonID <= 0 || owner.Phone != "" {
		t.Fatal("a verified login with a phone hint did not resolve the automatic owner")
	}
	if err := s.SaveOwnerContact(OwnerContact{PersonID: owner.PersonID, Phone: phone, Revision: owner.Revision}, 110); err != nil {
		t.Fatal("SaveOwnerContact rejected the confirmed phone")
	}
	if err := s.ClearOwnerContact(owner.Revision+1, 120); err != nil {
		t.Fatal("ClearOwnerContact rejected the current revision")
	}
	cleared, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the clear: %v", err)
	}
	expectOwnerContact(t, "cleared owner", cleared, OwnerContact{Mode: "cleared", Revision: owner.Revision + 2})

	// Rediscovery: a fresh verified login with a phone hint, an actor list and a
	// principal observation must not restore any input or hint.
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 300, phone)
	if err := s.ReplaceActors("health", identityOwnerCode, []ActorRow{
		{ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "no", CheckedAt: 310},
		{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 310},
	}); err != nil {
		t.Fatalf("ReplaceActors: %v", err)
	}
	if err := s.ObservePerson("health", identityOwnerCode, ActorRow{
		ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "no", CheckedAt: 320,
	}, phone); err != nil {
		t.Fatalf("ObservePerson with a phone hint: %v", err)
	}

	after, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after rediscovery: %v", err)
	}
	expectOwnerContact(t, "cleared owner after rediscovery", after, cleared)
	form, err := s.ContactForm()
	if err != nil {
		t.Fatalf("ContactForm after rediscovery: %v", err)
	}
	expectOwnerContact(t, "cleared form contact after rediscovery", form.Contact, cleared)
	if form.PhoneHint != "" {
		t.Error("a cleared owner displays a phone hint after rediscovery")
	}
	if n := rowCount(t, s, `SELECT count(*) FROM owner_contact
		WHERE phone_hint <> '' OR hint_person_id IS NOT NULL`); n != 0 {
		t.Error("a cleared owner stored a new phone hint after rediscovery")
	}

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
	expectOwnerContact(t, "cleared owner after the restart", afterRestart, cleared)
}

// TestOwnerChangeClearsPhone checks that a confirmed phone is never carried to
// another owner and that its portal hint is not shown for the other owner.
func TestOwnerChangeClearsPhone(t *testing.T) {
	const phone = "+37250000006"
	s := openUnlockedTest(t)
	seedAdminSetup(t, s)
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, phone)
	seedPrincipal(t, s, "fines", identityFinesCode, "Fines Person", 200, "")

	firstID, err := s.KnownIdentity(identityOwnerCode)
	if err != nil {
		t.Fatalf("KnownIdentity of the health owner: %v", err)
	}
	secondID, err := s.KnownIdentity(identityFinesCode)
	if err != nil {
		t.Fatalf("KnownIdentity of the fines owner: %v", err)
	}
	contact, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact: %v", err)
	}
	expectOwnerContact(t, "two verified principals", contact, OwnerContact{Mode: "auto", Revision: 3})

	form, err := s.ContactForm()
	if err != nil {
		t.Fatalf("ContactForm: %v", err)
	}
	if form.PhoneHint != "" {
		t.Error("a phone hint was displayed while no owner is selected")
	}

	if err := s.SaveOwnerContact(OwnerContact{PersonID: firstID.PersonID, Phone: phone, Revision: contact.Revision}, 210); err != nil {
		t.Fatal("SaveOwnerContact rejected a proven owner with its confirmed phone")
	}
	first, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after selecting the first owner: %v", err)
	}
	expectOwnerContact(t, "first selected owner", first, OwnerContact{
		Mode: "selected", IDCode: identityOwnerCode, Phone: phone, PersonID: firstID.PersonID, Revision: 4,
	})
	form, err = s.ContactForm()
	if err != nil {
		t.Fatalf("ContactForm for the first owner: %v", err)
	}
	if form.PhoneHint != phone {
		t.Error("the portal hint of the selected owner is not offered as its suggestion")
	}

	// Switching the owner without a new phone removes the old confirmed phone.
	if err := s.SaveOwnerContact(OwnerContact{PersonID: secondID.PersonID, Revision: first.Revision}, 220); err != nil {
		t.Fatal("SaveOwnerContact rejected switching to the other proven owner")
	}
	second, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the owner change: %v", err)
	}
	expectOwnerContact(t, "changed owner", second, OwnerContact{
		Mode: "selected", IDCode: identityFinesCode, Phone: "", PersonID: secondID.PersonID, Revision: 5,
	})
	form, err = s.ContactForm()
	if err != nil {
		t.Fatalf("ContactForm for the new owner: %v", err)
	}
	if form.PhoneHint != "" {
		t.Error("the previous owner's phone hint is displayed for the new owner")
	}
	var storedPhone string
	if err := queryOne(s, []any{&storedPhone}, `SELECT phone FROM owner_contact WHERE id = 1`); err != nil {
		t.Fatalf("reading the stored phone: %v", err)
	}
	if storedPhone != "" {
		t.Error("the previous confirmed phone survived the owner change")
	}
}

// TestPhoneHintNeedsConfirmation checks that a portal phone hint is stored
// privately, is never returned as a push input, advances the revision only
// when it changes, and is suppressed after a clear.
func TestPhoneHintNeedsConfirmation(t *testing.T) {
	const hint = "+37250000007"
	s := openUnlockedTest(t)
	seedAdminSetup(t, s)
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, hint)

	owner, err := s.KnownIdentity(identityOwnerCode)
	if err != nil {
		t.Fatalf("KnownIdentity: %v", err)
	}
	contact, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact: %v", err)
	}
	// A mere hint is never submitted: the resolved contact has no phone.
	expectOwnerContact(t, "hint only", contact, OwnerContact{
		Mode: "auto", IDCode: identityOwnerCode, PersonID: owner.PersonID, Phone: "", Revision: 2,
	})

	form, err := s.ContactForm()
	if err != nil {
		t.Fatalf("ContactForm: %v", err)
	}
	if form.PhoneHint != hint {
		t.Error("the verified portal suggestion is not offered on the contact form")
	}
	if form.Contact.Phone != "" {
		t.Error("a mere phone hint was filled in as the confirmed phone")
	}
	expectOwnerContact(t, "form contact with a hint only", form.Contact, contact)

	// An unchanged sighting with the same hint does not advance the revision.
	if err := s.ObservePerson("health", identityOwnerCode, ActorRow{
		ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "no", CheckedAt: 200,
	}, hint); err != nil {
		t.Fatalf("ObservePerson with an unchanged hint: %v", err)
	}
	again, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after an unchanged hint: %v", err)
	}
	expectOwnerContact(t, "after an unchanged hint", again, contact)

	// Only an explicit save confirms the number for a push.
	if err := s.SaveOwnerContact(OwnerContact{PersonID: owner.PersonID, Phone: hint, Revision: again.Revision}, 210); err != nil {
		t.Fatal("SaveOwnerContact rejected confirming the suggested phone")
	}
	confirmed, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the confirmation: %v", err)
	}
	expectOwnerContact(t, "confirmed owner contact", confirmed, OwnerContact{
		Mode: "selected", IDCode: identityOwnerCode, Phone: hint, PersonID: owner.PersonID, Revision: again.Revision + 1,
	})

	// A clear suppresses the hint and every later hint until the owner restores.
	if err := s.ClearOwnerContact(confirmed.Revision, 220); err != nil {
		t.Fatal("ClearOwnerContact rejected the current revision")
	}
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 300, hint)
	clearedForm, err := s.ContactForm()
	if err != nil {
		t.Fatalf("ContactForm after the clear: %v", err)
	}
	if clearedForm.PhoneHint != "" {
		t.Error("a cleared owner showed a phone hint")
	}
	if clearedForm.Contact.Mode != "cleared" || clearedForm.Contact.Phone != "" || clearedForm.Contact.IDCode != "" {
		t.Error("a cleared owner offered a contact input")
	}
}

// TestManualOwnerBecomesReference checks that portal proof of a manually
// entered owner code converts the selection to its registry reference, clears
// the manual code, keeps the confirmed phone and survives a restart.
func TestManualOwnerBecomesReference(t *testing.T) {
	const phone = "+37250000008"
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	seedAdminSetup(t, s)

	if err := s.SaveOwnerContact(OwnerContact{IDCode: identityOwnerCode, Phone: phone, Revision: 1}, 10); err != nil {
		t.Fatal("SaveOwnerContact rejected a manual personal code")
	}
	manual, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the manual save: %v", err)
	}
	expectOwnerContact(t, "manual owner before the proof", manual, OwnerContact{
		Mode: "selected", IDCode: identityOwnerCode, Phone: phone, PersonID: 0, Revision: 2,
	})

	// A verified portal login proves the person with that exact code.
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 20, "")
	proven, err := s.KnownIdentity(identityOwnerCode)
	if err != nil {
		t.Fatalf("KnownIdentity after the proof: %v", err)
	}
	converted, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact after the proof: %v", err)
	}
	expectOwnerContact(t, "converted owner", converted, OwnerContact{
		Mode: "selected", IDCode: identityOwnerCode, Phone: phone, PersonID: proven.PersonID, Revision: 3,
	})
	var personID sql.NullInt64
	var manualCode, storedPhone string
	if err := queryOne(s, []any{&personID, &manualCode, &storedPhone},
		`SELECT person_id, manual_code, phone FROM owner_contact WHERE id = 1`); err != nil {
		t.Fatalf("reading the converted owner contact row: %v", err)
	}
	if !personID.Valid || personID.Int64 != proven.PersonID {
		t.Error("the proved manual owner was not converted to its registry reference")
	}
	if manualCode != "" {
		t.Error("the manual owner code was not cleared after the proof")
	}
	if storedPhone != phone {
		t.Error("the confirmed phone was not preserved by the conversion")
	}

	// The conversion survives a restart.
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
	expectOwnerContact(t, "converted owner after the restart", afterRestart, converted)
	var afterPerson sql.NullInt64
	var afterManual string
	if err := queryOne(reopened, []any{&afterPerson, &afterManual},
		`SELECT person_id, manual_code FROM owner_contact WHERE id = 1`); err != nil {
		t.Fatalf("reading the converted row after the restart: %v", err)
	}
	if !afterPerson.Valid || afterPerson.Int64 != proven.PersonID || afterManual != "" {
		t.Error("the converted owner reverted after the restart")
	}
}

// TestOtherPrincipalHintIgnored checks that in selected mode a phone hint is
// stored only for the selected owner: hints of other people are ignored and the
// selected owner's suggestion stays.
func TestOtherPrincipalHintIgnored(t *testing.T) {
	const (
		ownerHint = "+37250000009"
		otherHint = "+37250000010"
	)
	s := openUnlockedTest(t)
	seedAdminSetup(t, s)
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")
	seedPrincipal(t, s, "fines", identityFinesCode, "Fines Person", 200, "")

	ownerID, err := s.KnownIdentity(identityOwnerCode)
	if err != nil {
		t.Fatalf("KnownIdentity of the health owner: %v", err)
	}
	if _, err := s.KnownIdentity(identityFinesCode); err != nil {
		t.Fatalf("KnownIdentity of the fines owner: %v", err)
	}
	contact, err := s.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact: %v", err)
	}
	expectOwnerContact(t, "two verified principals", contact, OwnerContact{Mode: "auto", Revision: 3})

	if err := s.SaveOwnerContact(OwnerContact{PersonID: ownerID.PersonID, Revision: contact.Revision}, 210); err != nil {
		t.Fatal("SaveOwnerContact rejected selecting the health owner")
	}
	// The selected owner's own observation stores its hint.
	if err := s.ObservePerson("health", identityOwnerCode, ActorRow{
		ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "no", CheckedAt: 220,
	}, ownerHint); err != nil {
		t.Fatalf("ObservePerson for the selected owner: %v", err)
	}
	before, err := s.ContactForm()
	if err != nil {
		t.Fatalf("ContactForm: %v", err)
	}
	if before.PhoneHint != ownerHint {
		t.Fatal("the selected owner's own phone hint was not stored")
	}
	expectOwnerContact(t, "selected owner with its hint", before.Contact, OwnerContact{
		Mode: "selected", IDCode: identityOwnerCode, PersonID: ownerID.PersonID, Revision: 5,
	})

	// Another verified principal's hint must neither replace nor hide it.
	seedPrincipal(t, s, "fines", identityFinesCode, "Fines Person", 300, otherHint)
	after, err := s.ContactForm()
	if err != nil {
		t.Fatalf("ContactForm after the other principal's login: %v", err)
	}
	if after.PhoneHint != ownerHint {
		t.Error("another principal's phone hint replaced the selected owner's suggestion")
	}
	expectOwnerContact(t, "selected owner after another principal's hint", after.Contact, before.Contact)
	var hintPerson sql.NullInt64
	var storedHint string
	if err := queryOne(s, []any{&hintPerson, &storedHint},
		`SELECT hint_person_id, phone_hint FROM owner_contact WHERE id = 1`); err != nil {
		t.Fatalf("reading the stored hint: %v", err)
	}
	if !hintPerson.Valid || hintPerson.Int64 != ownerID.PersonID || storedHint != ownerHint {
		t.Error("another principal's observation overwrote the stored hint")
	}

	// A manual selection ignores hints of other people and keeps the exact
	// entered code's own hint when its portal proof arrives.
	m := openUnlockedTest(t)
	seedAdminSetup(t, m)
	if err := m.SaveOwnerContact(OwnerContact{IDCode: identityOtherCode, Revision: 1}, 10); err != nil {
		t.Fatal("SaveOwnerContact rejected a manual personal code")
	}
	seedPrincipal(t, m, "health", identityOwnerCode, "Mari Maasikas", 20, ownerHint)
	form, err := m.ContactForm()
	if err != nil {
		t.Fatalf("ContactForm after another person's hint: %v", err)
	}
	if form.PhoneHint != "" {
		t.Error("a hint of a person other than the manually entered code was displayed")
	}
	if n := rowCount(t, m, `SELECT count(*) FROM owner_contact
		WHERE phone_hint <> '' OR hint_person_id IS NOT NULL`); n != 0 {
		t.Error("a hint of a person other than the manually entered code was stored")
	}
	seedPrincipal(t, m, "fines", identityOtherCode, "Other Person", 30, otherHint)
	form, err = m.ContactForm()
	if err != nil {
		t.Fatalf("ContactForm after the manual owner's proof: %v", err)
	}
	if form.PhoneHint != otherHint {
		t.Error("the proved manual owner's hint was not stored")
	}
	manualProven, err := m.KnownIdentity(identityOtherCode)
	if err != nil {
		t.Fatalf("KnownIdentity of the manual owner: %v", err)
	}
	expectOwnerContact(t, "manual owner after its proof", form.Contact, OwnerContact{
		Mode: "selected", IDCode: identityOtherCode, Phone: "", PersonID: manualProven.PersonID, Revision: 4,
	})
}

// TestChildIsNotOwner checks that LoginPerson resolves only the service's
// current authenticated principal with principal evidence from that service: a
// represented child and a person enrolled only on another portal are refused
// even when the service's current principal row names them.
func TestChildIsNotOwner(t *testing.T) {
	t.Run("enrolled principal", func(t *testing.T) {
		s := openUnlockedTest(t)
		seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")
		owner, err := s.KnownIdentity(identityOwnerCode)
		if err != nil {
			t.Fatalf("KnownIdentity of the health principal: %v", err)
		}
		personID, err := s.LoginPerson("health", identityOwnerCode)
		if err != nil {
			t.Fatalf("LoginPerson of the health principal: %v", err)
		}
		if personID != owner.PersonID || personID <= 0 {
			t.Fatalf("LoginPerson returned person reference %d, want the enrolled principal's %d", personID, owner.PersonID)
		}
		if _, err := s.LoginPerson("fines", identityOwnerCode); !errors.Is(err, ErrNotFound) {
			t.Fatalf("LoginPerson accepted a service with no current principal: %v", err)
		}
		if _, err := s.LoginPerson("health", identityMalformedCode); !errors.Is(err, ErrNotFound) {
			t.Fatalf("LoginPerson accepted a malformed personal code: %v", err)
		}
		if _, err := s.LoginPerson("", identityOwnerCode); err == nil {
			t.Fatal("LoginPerson accepted an empty service")
		}
		if _, err := s.LoginPerson("health", ""); err == nil {
			t.Fatal("LoginPerson accepted an empty principal")
		}
	})

	t.Run("represented candidate as current principal", func(t *testing.T) {
		s := openUnlockedTest(t)
		seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")
		if err := s.ReplaceActors("health", identityOwnerCode, []ActorRow{
			{ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "no", CheckedAt: 110},
			{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 110},
		}); err != nil {
			t.Fatalf("seeding the represented child: %v", err)
		}
		if err := execRaw(s, `UPDATE principals SET id = ? WHERE service = 'health'`, identityChildCode); err != nil {
			t.Fatalf("setting the represented candidate as current principal: %v", err)
		}
		if _, err := s.LoginPerson("health", identityChildCode); !errors.Is(err, ErrNotFound) {
			t.Fatalf("LoginPerson accepted a represented child as principal: %v", err)
		}
	})

	t.Run("other service enrollment as current principal", func(t *testing.T) {
		s := openUnlockedTest(t)
		seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")
		seedPrincipal(t, s, "eesti", "EE"+identityOtherCode, "Other Person", 120, "")
		if err := execRaw(s, `UPDATE principals SET id = ? WHERE service = 'health'`, identityOtherCode); err != nil {
			t.Fatalf("setting the other-service candidate as current principal: %v", err)
		}
		if _, err := s.LoginPerson("health", identityOtherCode); !errors.Is(err, ErrNotFound) {
			t.Fatalf("LoginPerson accepted a person enrolled only on another portal: %v", err)
		}
		if _, err := s.LoginPerson("eesti", "EE"+identityOtherCode); err != nil {
			t.Fatalf("LoginPerson of the eesti principal: %v", err)
		}
	})
}

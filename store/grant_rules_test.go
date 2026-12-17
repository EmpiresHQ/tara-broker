package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// sortedGrantRows returns a copy of grants in a stable order for comparisons:
// service, then legacy triples before selector rules, then selector and person
// and owner references. It never prints a value.
func sortedGrantRows(grants []Grant) []Grant {
	sorted := append([]Grant(nil), grants...)
	sort.Slice(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.Service != b.Service {
			return a.Service < b.Service
		}
		if a.PrincipalID != b.PrincipalID {
			return a.PrincipalID < b.PrincipalID
		}
		if a.ActorID != b.ActorID {
			return a.ActorID < b.ActorID
		}
		if a.Selector != b.Selector {
			return a.Selector < b.Selector
		}
		if a.PersonID != b.PersonID {
			return a.PersonID < b.PersonID
		}
		return a.OwnerID < b.OwnerID
	})
	return sorted
}

// grantRowDiff names the Grant fields where got differs from want. It never
// prints a value: personal codes, names and whole structs stay out of the test
// output.
func grantRowDiff(got, want []Grant) []string {
	if len(got) != len(want) {
		return []string{fmt.Sprintf("length %d, want %d", len(got), len(want))}
	}
	g := sortedGrantRows(got)
	w := sortedGrantRows(want)
	var diff []string
	for i := range w {
		add := func(name string, differs bool) {
			if differs {
				diff = append(diff, fmt.Sprintf("[%d].%s", i, name))
			}
		}
		add("Service", g[i].Service != w[i].Service)
		add("PrincipalID", g[i].PrincipalID != w[i].PrincipalID)
		add("ActorID", g[i].ActorID != w[i].ActorID)
		add("Selector", g[i].Selector != w[i].Selector)
		add("PersonID", g[i].PersonID != w[i].PersonID)
		add("OwnerID", g[i].OwnerID != w[i].OwnerID)
		add("Write", g[i].Write != w[i].Write)
		for _, field := range toolsDiff(g[i].Tools, w[i].Tools) {
			diff = append(diff, fmt.Sprintf("[%d].Tools%s", i, field))
		}
	}
	return diff
}

// expectGrants fails unless the store returns exactly want.
func expectGrants(t *testing.T, s *Store, tokenID int64, what string, want []Grant) {
	t.Helper()
	got, err := s.GrantsOf(tokenID)
	if err != nil {
		t.Fatalf("%s: GrantsOf: %v", what, err)
	}
	if diff := grantRowDiff(got, want); len(diff) > 0 {
		t.Errorf("%s: GrantsOf returned grants that differ in %s", what, strings.Join(diff, ", "))
	}
}

// grantCounts is the row count of every grant table for one token.
type grantCounts struct {
	grants, grantTools, rules, ruleTools int64
}

func readGrantCounts(t *testing.T, s *Store, tokenID int64) grantCounts {
	t.Helper()
	return grantCounts{
		grants:     rowCount(t, s, `SELECT count(*) FROM grants WHERE token_id = ?`, tokenID),
		grantTools: rowCount(t, s, `SELECT count(*) FROM grant_tools WHERE token_id = ?`, tokenID),
		rules:      rowCount(t, s, `SELECT count(*) FROM grant_rules WHERE token_id = ?`, tokenID),
		ruleTools: rowCount(t, s,
			`SELECT count(*) FROM grant_rule_tools t JOIN grant_rules r ON r.rule_id = t.rule_id WHERE r.token_id = ?`,
			tokenID),
	}
}

func expectGrantCounts(t *testing.T, what string, got, want grantCounts) {
	t.Helper()
	if got.grants != want.grants {
		t.Errorf("%s: grants holds %d rows, want %d", what, got.grants, want.grants)
	}
	if got.grantTools != want.grantTools {
		t.Errorf("%s: grant_tools holds %d rows, want %d", what, got.grantTools, want.grantTools)
	}
	if got.rules != want.rules {
		t.Errorf("%s: grant_rules holds %d rows, want %d", what, got.rules, want.rules)
	}
	if got.ruleTools != want.ruleTools {
		t.Errorf("%s: grant_rule_tools holds %d rows, want %d", what, got.ruleTools, want.ruleTools)
	}
}

// grantPersonID reads the registry reference of one known personal code.
func grantPersonID(t *testing.T, s *Store, code string) int64 {
	t.Helper()
	id, err := s.KnownIdentity(code)
	if err != nil {
		t.Fatalf("KnownIdentity: %v", err)
	}
	if id.PersonID <= 0 {
		t.Fatalf("KnownIdentity returned non-positive person reference %d", id.PersonID)
	}
	return id.PersonID
}

// TestDormantRulesRoundTrip stores a legacy exact grant next to a named-person
// rule and both symbolic choices for a disabled or never-connected service,
// reopens the store and checks that every field, owner pin and tool limit
// survived while the rules stayed in the v4 rule tables.
func TestDormantRulesRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	closed := false
	defer func() {
		if !closed {
			s.Close()
		}
	}()

	seedPrincipal(t, s, "health", identityOwnerCode, "Owner Name", 100, "")
	ownerID := grantPersonID(t, s, identityOwnerCode)
	mergeObs(t, s, "health", roleRepresented, identityChildCode, "Child Name", 110)
	childID := grantPersonID(t, s, identityChildCode)
	if err := s.SetServiceEnabled("fines", false, nil); err != nil {
		t.Fatalf("SetServiceEnabled fines false: %v", err)
	}
	if err := s.SetServiceEnabled("eesti", true, nil); err != nil {
		t.Fatalf("SetServiceEnabled eesti true: %v", err)
	}

	grants := []Grant{
		{
			Service: "health", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode,
			Tools: []ToolAccess{{Name: "appointments"}},
		},
		{Service: "fines", Selector: GrantSelf},
		{
			Service: "fines", Selector: GrantPerson, PersonID: childID,
			Tools: []ToolAccess{{Name: "fine", Write: true}},
		},
		{Service: "eesti", Selector: GrantAllRepresented, Write: true},
	}
	hash := testTokenHash(101)
	tok, err := s.CreateToken(tokenTestLabel, hash, grants, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken with dormant rules: %v", err)
	}
	if tok.ID <= 0 {
		t.Fatalf("CreateToken returned non-positive id %d", tok.ID)
	}

	want := []Grant{
		{
			Service: "health", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode,
			Tools: []ToolAccess{{Name: "appointments"}},
		},
		{Service: "fines", Selector: GrantSelf, OwnerID: ownerID},
		{
			Service: "fines", Selector: GrantPerson, PersonID: childID, OwnerID: ownerID,
			Write: true, Tools: []ToolAccess{{Name: "fine", Write: true}},
		},
		{Service: "eesti", Selector: GrantAllRepresented, OwnerID: ownerID, Write: true},
	}
	wantCounts := grantCounts{grants: 1, grantTools: 1, rules: 3, ruleTools: 1}
	expectGrants(t, s, tok.ID, "before reopen", want)
	expectGrantCounts(t, "before reopen", readGrantCounts(t, s, tok.ID), wantCounts)

	// The selector rules live in grant_rules with the sole verified owner
	// pinned; no selector string was written into an actor id.
	if n := rowCount(t, s, `SELECT count(*) FROM grant_rules WHERE token_id = ? AND owner_id = ?`, tok.ID, ownerID); n != 3 {
		t.Errorf("grant_rules holds %d rows pinned to the sole verified owner, want 3", n)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_rules WHERE token_id = ? AND owner_id IS NULL`, tok.ID); n != 0 {
		t.Errorf("grant_rules holds %d unpinned rows with one verified owner, want 0", n)
	}
	if n := rowCount(t, s,
		`SELECT count(*) FROM grants WHERE token_id = ? AND (actor_id IN ('self','person','all_represented') OR principal_id = '')`,
		tok.ID); n != 0 {
		t.Errorf("grants holds %d rows that look like selector rules, want 0", n)
	}
	if n := rowCount(t, s,
		`SELECT count(*) FROM grant_rules WHERE token_id = ? AND selector = ? AND person_id IS NOT NULL AND limited = 1 AND write = 1`,
		tok.ID, GrantPerson); n != 1 {
		t.Errorf("the named-person rule row has %d matching limited writing rows, want 1", n)
	}
	if n := rowCount(t, s,
		`SELECT count(*) FROM grant_rule_tools t JOIN grant_rules r ON r.rule_id = t.rule_id
		 WHERE r.token_id = ? AND r.selector = ? AND t.tool = 'fine' AND t.write = 1`,
		tok.ID, GrantPerson); n != 1 {
		t.Errorf("grant_rule_tools holds %d writing rows for the named-person rule's tool, want 1", n)
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	closed = true
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()

	enabled, err := reopened.ServiceEnabled("fines")
	if err != nil {
		t.Fatalf("ServiceEnabled fines after reopen: %v", err)
	}
	if enabled {
		t.Error("the disabled service fines is enabled after reopen, want disabled")
	}
	expectGrants(t, reopened, tok.ID, "after reopen", want)
	expectGrantCounts(t, "after reopen", readGrantCounts(t, reopened, tok.ID), wantCounts)
	found, err := reopened.FindToken(hash)
	if err != nil {
		t.Fatalf("FindToken after reopen: %v", err)
	}
	if found.ID != tok.ID {
		t.Errorf("FindToken returned id %d after reopen, want %d", found.ID, tok.ID)
	}
}

// TestRuleEditRollback changes a token whose limits and pins are set with a
// failing validation and with a failing audit insert, and checks that the exact
// rows, pins and limits survive both failures.
func TestRuleEditRollback(t *testing.T) {
	s := openTest(t)
	seedPrincipal(t, s, "health", identityOwnerCode, "Owner Name", 100, "")
	ownerID := grantPersonID(t, s, identityOwnerCode)
	mergeObs(t, s, "health", roleRepresented, identityChildCode, "Child Name", 110)
	childID := grantPersonID(t, s, identityChildCode)

	initial := []Grant{
		{
			Service: "health", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode,
			Tools: []ToolAccess{{Name: "appointments"}},
		},
		{
			Service: "fines", Selector: GrantSelf, OwnerID: ownerID,
			Tools: []ToolAccess{{Name: "fine"}, {Name: "fines", Write: true}},
		},
		{Service: "eesti", Selector: GrantPerson, PersonID: childID, OwnerID: ownerID, Write: true},
	}
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(102), initial, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	want := []Grant{
		{
			Service: "health", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode,
			Tools: []ToolAccess{{Name: "appointments"}},
		},
		{
			Service: "fines", Selector: GrantSelf, OwnerID: ownerID, Write: true,
			Tools: []ToolAccess{{Name: "fine"}, {Name: "fines", Write: true}},
		},
		{Service: "eesti", Selector: GrantPerson, PersonID: childID, OwnerID: ownerID, Write: true},
	}
	wantCounts := grantCounts{grants: 1, grantTools: 1, rules: 2, ruleTools: 2}
	expectGrants(t, s, tok.ID, "initial", want)
	expectGrantCounts(t, "initial", readGrantCounts(t, s, tok.ID), wantCounts)

	auditRow := func(at int64) *AuditRow {
		return &AuditRow{At: at, Kind: "admin", Agent: "admin", Service: "fines", Tool: "edit-token", Outcome: "ok"}
	}

	// A validation failure halfway through the list rolls back the valid
	// replacement that came before it.
	const unknownPerson = int64(987654321)
	invalid := []Grant{
		{
			Service: "fines", Selector: GrantSelf,
			Tools: []ToolAccess{{Name: "changed"}},
		},
		{Service: "fines", Selector: GrantPerson, PersonID: unknownPerson},
	}
	err = s.ReplaceGrants(tok.ID, invalid, tokenTestAt+120, auditRow(tokenTestAt+120))
	if err == nil {
		t.Fatal("ReplaceGrants accepted a rule with a forged person reference")
	}
	if !s.Healthy() {
		t.Error("Healthy() is false after a rejected rule edit: that is the caller's fault")
	}
	if n := auditRows(t, s); n != 0 {
		t.Errorf("audit holds %d rows after a rejected rule edit, want 0", n)
	}
	expectGrants(t, s, tok.ID, "after rejected validation", want)
	expectGrantCounts(t, "after rejected validation", readGrantCounts(t, s, tok.ID), wantCounts)

	// A failing audit insert rolls the whole replacement back, including the
	// rules and their tool rows.
	if err := execRaw(s, `CREATE TEMP TRIGGER rule_audit_fail BEFORE INSERT ON audit BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
		t.Fatalf("installing the failing audit trigger: %v", err)
	}
	replacement := []Grant{
		{Service: "fines", Selector: GrantSelf, OwnerID: ownerID, Tools: []ToolAccess{{Name: "fines"}}},
		{Service: "fines", Selector: GrantAllRepresented, OwnerID: ownerID},
	}
	err = s.ReplaceGrants(tok.ID, replacement, tokenTestAt+180, auditRow(tokenTestAt+180))
	if err == nil {
		t.Fatal("ReplaceGrants returned nil while the audit insert failed")
	}
	if err := execRaw(s, `DROP TRIGGER rule_audit_fail`); err != nil {
		t.Fatalf("dropping the failing audit trigger: %v", err)
	}
	if n := auditRows(t, s); n != 0 {
		t.Errorf("audit holds %d rows after a rolled back edit, want 0", n)
	}
	expectGrants(t, s, tok.ID, "after audit rollback", want)
	expectGrantCounts(t, "after audit rollback", readGrantCounts(t, s, tok.ID), wantCounts)

	// The original pins and limits are still the exact stored rows.
	if n := rowCount(t, s, `SELECT count(*) FROM grant_rules WHERE token_id = ? AND owner_id = ?`, tok.ID, ownerID); n != 2 {
		t.Errorf("grant_rules holds %d rows pinned to the original owner after rollback, want 2", n)
	}
	if n := rowCount(t, s,
		`SELECT count(*) FROM grant_rule_tools t JOIN grant_rules r ON r.rule_id = t.rule_id
		 WHERE r.token_id = ? AND r.selector = ? AND t.tool = 'fines' AND t.write = 1`,
		tok.ID, GrantSelf); n != 1 {
		t.Errorf("the writing tool limit of the self rule is %d matching rows after rollback, want 1", n)
	}
	if n := rowCount(t, s,
		`SELECT count(*) FROM grant_rule_tools t JOIN grant_rules r ON r.rule_id = t.rule_id
		 WHERE r.token_id = ? AND r.selector = ? AND t.tool = 'fine' AND t.write = 0`,
		tok.ID, GrantSelf); n != 1 {
		t.Errorf("the reading tool limit of the self rule is %d matching rows after rollback, want 1", n)
	}
}

// TestRuleRejectsUnknownPerson checks every forged or impossible rule
// reference and selector shape on create and edit, and that nothing is written.
func TestRuleRejectsUnknownPerson(t *testing.T) {
	const forgedPerson = int64(987654321)
	cases := []struct {
		name  string
		build func(t *testing.T, s *Store) Grant
	}{
		{
			name: "unknown person reference",
			build: func(t *testing.T, s *Store) Grant {
				return Grant{Service: "fines", Selector: GrantPerson, PersonID: forgedPerson}
			},
		},
		{
			name: "zero person reference",
			build: func(t *testing.T, s *Store) Grant {
				return Grant{Service: "fines", Selector: GrantPerson}
			},
		},
		{
			name: "unknown owner reference",
			build: func(t *testing.T, s *Store) Grant {
				return Grant{Service: "fines", Selector: GrantSelf, OwnerID: forgedPerson}
			},
		},
		{
			name: "represented person as owner",
			build: func(t *testing.T, s *Store) Grant {
				mergeObs(t, s, "health", roleRepresented, identityChildCode, "Child Name", 110)
				return Grant{Service: "fines", Selector: GrantSelf, OwnerID: grantPersonID(t, s, identityChildCode)}
			},
		},
		{
			name: "unknown selector",
			build: func(t *testing.T, s *Store) Grant {
				return Grant{Service: "fines", Selector: "everyone"}
			},
		},
		{
			name: "person reference on self selector",
			build: func(t *testing.T, s *Store) Grant {
				return Grant{Service: "fines", Selector: GrantSelf, PersonID: 1}
			},
		},
		{
			name: "selector string in actor field",
			build: func(t *testing.T, s *Store) Grant {
				return Grant{Service: "fines", Selector: GrantSelf, PrincipalID: "self", ActorID: "self"}
			},
		},
		{
			name: "selector string in legacy actor field",
			build: func(t *testing.T, s *Store) Grant {
				return Grant{Service: "fines", PrincipalID: "self", ActorID: "self"}
			},
		},
		{
			name: "owner reference on legacy grant",
			build: func(t *testing.T, s *Store) Grant {
				return Grant{
					Service: "fines", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode, OwnerID: 1,
				}
			},
		},
		{
			name: "empty service",
			build: func(t *testing.T, s *Store) Grant {
				return Grant{Selector: GrantSelf}
			},
		},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := openTest(t)
			seedPrincipal(t, s, "health", identityOwnerCode, "Owner Name", 100, "")

			grants := []Grant{c.build(t, s)}
			_, err := s.CreateToken(tokenTestLabel, testTokenHash(byte(110+i)), grants, tokenTestAt,
				&AuditRow{At: tokenTestAt, Kind: "admin", Agent: "admin", Outcome: "ok"})
			if err == nil {
				t.Fatalf("CreateToken accepted a grant with %s", c.name)
			}
			if !s.Healthy() {
				t.Error("Healthy() is false after a rejected grant: that is the caller's fault")
			}
			for _, table := range []string{"tokens", "grants", "grant_tools", "grant_rules", "grant_rule_tools", "audit"} {
				if n := rowCount(t, s, `SELECT count(*) FROM `+table); n != 0 {
					t.Errorf("%s holds %d rows after a rejected token, want 0", table, n)
				}
			}
			if strings.Contains(err.Error(), identityOwnerCode) || strings.Contains(err.Error(), identityChildCode) {
				t.Error("the validation error contains a personal code")
			}
		})
	}

	t.Run("duplicate rule key", func(t *testing.T) {
		s := openTest(t)
		seedPrincipal(t, s, "health", identityOwnerCode, "Owner Name", 100, "")
		ownerID := grantPersonID(t, s, identityOwnerCode)

		// One valid rule is accepted and stored as a rule with its pin.
		first := []Grant{{Service: "fines", Selector: GrantSelf}}
		if _, err := s.CreateToken(tokenTestLabel, testTokenHash(130), first, tokenTestAt, nil); err != nil {
			t.Fatalf("CreateToken with one valid rule: %v", err)
		}

		// The same service and selector twice is a duplicate rule key.
		duplicate := []Grant{
			{Service: "fines", Selector: GrantSelf},
			{Service: "fines", Selector: GrantSelf},
		}
		_, err := s.CreateToken("agent-tablet", testTokenHash(131), duplicate, tokenTestAt,
			&AuditRow{At: tokenTestAt, Kind: "admin", Agent: "admin", Outcome: "ok"})
		if err == nil {
			t.Fatal("CreateToken accepted the same selector rule twice")
		}
		if !s.Healthy() {
			t.Error("Healthy() is false after a rejected duplicate rule: that is the caller's fault")
		}
		if n := rowCount(t, s, `SELECT count(*) FROM tokens`); n != 1 {
			t.Errorf("tokens holds %d rows after a rejected duplicate, want 1", n)
		}
		if n := rowCount(t, s, `SELECT count(*) FROM grant_rules`); n != 1 {
			t.Errorf("grant_rules holds %d rows after a rejected duplicate, want 1", n)
		}
		if n := rowCount(t, s, `SELECT count(*) FROM grant_rules WHERE owner_id = ?`, ownerID); n != 1 {
			t.Errorf("grant_rules holds %d pinned rows after a rejected duplicate, want 1", n)
		}
		if n := auditRows(t, s); n != 0 {
			t.Errorf("audit holds %d rows after a rejected duplicate, want 0", n)
		}
	})

	t.Run("replace with forged reference", func(t *testing.T) {
		s := openTest(t)
		seedPrincipal(t, s, "health", identityOwnerCode, "Owner Name", 100, "")
		ownerID := grantPersonID(t, s, identityOwnerCode)
		want := []Grant{{Service: "fines", Selector: GrantSelf, OwnerID: ownerID}}
		tok, err := s.CreateToken(tokenTestLabel, testTokenHash(104), want, tokenTestAt, nil)
		if err != nil {
			t.Fatalf("CreateToken: %v", err)
		}
		bad := []Grant{
			{Service: "fines", Selector: GrantSelf, OwnerID: ownerID},
			{Service: "fines", Selector: GrantPerson, PersonID: forgedPerson},
		}
		err = s.ReplaceGrants(tok.ID, bad, tokenTestAt+120,
			&AuditRow{At: tokenTestAt + 120, Kind: "admin", Agent: "admin", Tool: "edit-token", Outcome: "ok"})
		if err == nil {
			t.Fatal("ReplaceGrants accepted a rule with a forged person reference")
		}
		if n := auditRows(t, s); n != 0 {
			t.Errorf("audit holds %d rows after a rejected edit, want 0", n)
		}
		expectGrants(t, s, tok.ID, "after forged edit", want)
		expectGrantCounts(t, "after forged edit", readGrantCounts(t, s, tok.ID),
			grantCounts{rules: 1})
	})
}

// TestRuleEditNoRepin follows a rule from explicit pending enrollment through
// the sole verified owner to a second verified owner, and checks that an edit
// keeps the original pin, rejects a different owner and requires an explicit
// choice for a new rule when two owners are plausible.
func TestRuleEditNoRepin(t *testing.T) {
	s := openTest(t)
	mergeObs(t, s, "health", roleRepresented, identityChildCode, "Child Name", 110)
	childID := grantPersonID(t, s, identityChildCode)

	// With no verified owner the rules are accepted with an explicit pending
	// enrollment (OwnerID zero).
	unbound := []Grant{
		{Service: "fines", Selector: GrantSelf, Tools: []ToolAccess{{Name: "fine"}}},
		{Service: "eesti", Selector: GrantPerson, PersonID: childID},
	}
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(105), unbound, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken without a verified owner: %v", err)
	}
	wantUnbound := []Grant{
		{Service: "fines", Selector: GrantSelf, Tools: []ToolAccess{{Name: "fine"}}},
		{Service: "eesti", Selector: GrantPerson, PersonID: childID},
	}
	expectGrants(t, s, tok.ID, "pending enrollment", wantUnbound)
	if n := rowCount(t, s, `SELECT count(*) FROM grant_rules WHERE token_id = ? AND owner_id IS NULL`, tok.ID); n != 2 {
		t.Errorf("grant_rules holds %d unpinned rows without a verified owner, want 2", n)
	}

	// The first successful human enrollment is the sole verified owner, so the
	// next edit pins both rules to that owner.
	seedPrincipal(t, s, "health", identityOwnerCode, "Owner A", 100, "")
	ownerA := grantPersonID(t, s, identityOwnerCode)
	if err := s.ReplaceGrants(tok.ID, unbound, tokenTestAt+120, nil); err != nil {
		t.Fatalf("ReplaceGrants with one verified owner: %v", err)
	}
	wantPinnedA := []Grant{
		{Service: "fines", Selector: GrantSelf, OwnerID: ownerA, Tools: []ToolAccess{{Name: "fine"}}},
		{Service: "eesti", Selector: GrantPerson, PersonID: childID, OwnerID: ownerA},
	}
	expectGrants(t, s, tok.ID, "pinned to the sole owner", wantPinnedA)

	// A second verified owner appears. The existing pin must stay on A even
	// when an edit submits the rule without an owner reference.
	seedPrincipal(t, s, "eesti", identityFinesCode, "Owner B", 200, "")
	ownerB := grantPersonID(t, s, identityFinesCode)
	if ownerB == ownerA {
		t.Fatal("the two verified owners resolved to the same registry reference")
	}
	if err := s.ReplaceGrants(tok.ID, unbound, tokenTestAt+180, nil); err != nil {
		t.Fatalf("ReplaceGrants preserving the pin: %v", err)
	}
	expectGrants(t, s, tok.ID, "after second owner connects", wantPinnedA)

	// Reassignment to the different owner is refused and nothing changes, even
	// when the rest of the submitted list is valid.
	attempt := []Grant{
		{Service: "fines", Selector: GrantSelf, OwnerID: ownerB, Tools: []ToolAccess{{Name: "changed"}}},
		{Service: "eesti", Selector: GrantPerson, PersonID: childID, OwnerID: ownerA},
	}
	err = s.ReplaceGrants(tok.ID, attempt, tokenTestAt+240,
		&AuditRow{At: tokenTestAt + 240, Kind: "admin", Agent: "admin", Tool: "edit-token", Outcome: "ok"})
	if err == nil {
		t.Fatal("ReplaceGrants accepted a different owner for an already bound rule")
	}
	if !s.Healthy() {
		t.Error("Healthy() is false after a rejected repin: that is the caller's fault")
	}
	if n := auditRows(t, s); n != 0 {
		t.Errorf("audit holds %d rows after a rejected repin, want 0", n)
	}
	expectGrants(t, s, tok.ID, "after rejected repin", wantPinnedA)

	// With two plausible owners a newly added rule without a pin is refused
	// rather than guessed.
	newUnpinned := []Grant{{Service: "fines", Selector: GrantAllRepresented}}
	if err := s.ReplaceGrants(tok.ID, newUnpinned, tokenTestAt+300, nil); err == nil {
		t.Fatal("ReplaceGrants guessed an owner for a new rule with two verified owners")
	}
	expectGrants(t, s, tok.ID, "after refused ambiguous rule", wantPinnedA)

	// An explicit owner choice for the new rule is accepted.
	newPinned := []Grant{{Service: "fines", Selector: GrantAllRepresented, OwnerID: ownerB}}
	if err := s.ReplaceGrants(tok.ID, newPinned, tokenTestAt+360, nil); err != nil {
		t.Fatalf("ReplaceGrants with an explicit owner: %v", err)
	}
	expectGrants(t, s, tok.ID, "new rule with explicit owner", newPinned)

	// The forged/ambiguous failures left the token in place and returned a
	// caller error, not ErrNotFound.
	if _, err := s.GrantsOf(tok.ID); errors.Is(err, ErrNotFound) {
		t.Error("GrantsOf returned ErrNotFound for a token that exists")
	}
}

// expectEffectiveGrants fails unless EffectiveGrants returns exactly want.
func expectEffectiveGrants(t *testing.T, s *Store, tokenID int64, what string, want []Grant) {
	t.Helper()
	got, err := s.EffectiveGrants(tokenID)
	if err != nil {
		t.Fatalf("%s: EffectiveGrants: %v", what, err)
	}
	if diff := grantRowDiff(got, want); len(diff) > 0 {
		t.Errorf("%s: EffectiveGrants returned grants that differ in %s", what, strings.Join(diff, ", "))
	}
}

// expectGrantScope checks the single confirmed scope row of one service. It
// never prints a person reference.
func expectGrantScope(t *testing.T, s *Store, what, service string, ownerID int64, ready bool) {
	t.Helper()
	if n := rowCount(t, s, `SELECT count(*) FROM grant_scope WHERE service = ?`, service); n != 1 {
		t.Fatalf("%s: grant_scope holds %d rows for the service, want 1", what, n)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_scope WHERE service = ? AND owner_id = ?`,
		service, ownerID); n != 1 {
		t.Errorf("%s: grant_scope owner does not match the verified owner", what)
	}
	want := int64(0)
	if ready {
		want = 1
	}
	if n := rowCount(t, s,
		`SELECT count(*) FROM grant_scope WHERE service = ? AND roster_ready = ?`, service, want); n != 1 {
		t.Errorf("%s: grant_scope roster_ready is not %d", what, want)
	}
}

// TestDormantGrantBindsByPersonalCode checks that rules saved before any owner
// enrollment stay inert, pin to the first verified human enrollment, and that a
// named-person rule matches the exact target actor code and registry identity:
// an equal name with another code never matches, and an equal code with another
// spelling does.
func TestDormantGrantBindsByPersonalCode(t *testing.T) {
	s := openTest(t)
	const service = "health"
	if err := s.SetServiceEnabled(service, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}

	// Two represented people known before any owner exists: the child the rule
	// targets and a namesake with the same display name and another code.
	mergeObs(t, s, service, roleRepresented, identityChildCode, "Jaan Maasikas", 90)
	childID := grantPersonID(t, s, identityChildCode)
	mergeObs(t, s, service, roleRepresented, identityOtherCode, "Jaan Maasikas", 90)
	namesakeID := grantPersonID(t, s, identityOtherCode)

	rules := []Grant{
		{Service: service, Selector: GrantPerson, PersonID: childID, Tools: []ToolAccess{{Name: "laps"}}},
		{Service: service, Selector: GrantSelf},
		{Service: "fines", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode,
			Tools: []ToolAccess{{Name: "vana"}}},
	}
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(140), rules, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken with dormant rules: %v", err)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_rules WHERE token_id = ? AND owner_id IS NULL`, tok.ID); n != 2 {
		t.Fatalf("grant_rules holds %d unpinned rules before any enrollment, want 2", n)
	}
	legacy := Grant{
		Service: "fines", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode,
		Tools: []ToolAccess{{Name: "vana"}},
	}
	expectEffectiveGrants(t, s, tok.ID, "before any enrollment", []Grant{legacy})

	// The first verified human enrollment pins the dormant rules and confirms
	// the service scope with represented readiness cleared.
	seedPrincipal(t, s, service, identityOwnerCode, "Mari Maasikas", 100, "")
	ownerID := grantPersonID(t, s, identityOwnerCode)
	if n := rowCount(t, s, `SELECT count(*) FROM grant_rules WHERE token_id = ? AND owner_id = ?`,
		tok.ID, ownerID); n != 2 {
		t.Errorf("grant_rules holds %d rules pinned to the first verified owner, want 2", n)
	}
	expectGrantScope(t, s, "after the first enrollment", service, ownerID, false)
	selfTriple := Grant{Service: service, PrincipalID: identityOwnerCode, ActorID: identityOwnerCode}
	expectEffectiveGrants(t, s, tok.ID, "after the login before discovery", []Grant{selfTriple, legacy})

	// The discovery brings a namesake (same name, different code) and the
	// targeted child under another spelling (same code).
	rows := []ActorRow{
		{ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 110},
		{ID: identityOtherCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 110},
		{ID: identityChildCode, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1", Switchable: "unknown", CheckedAt: 110},
	}
	if err := s.ReplaceActors(service, identityOwnerCode, rows); err != nil {
		t.Fatalf("ReplaceActors: %v", err)
	}
	expectGrantScope(t, s, "after discovery", service, ownerID, true)
	childTriple := Grant{
		Service: service, PrincipalID: identityOwnerCode, ActorID: identityChildCode,
		Tools: []ToolAccess{{Name: "laps"}},
	}
	expectEffectiveGrants(t, s, tok.ID, "after discovery", []Grant{selfTriple, childTriple, legacy})

	// The expansion lives only in memory: the saved configuration is unchanged.
	if n := rowCount(t, s, `SELECT count(*) FROM grants WHERE token_id = ?`, tok.ID); n != 1 {
		t.Errorf("grants holds %d exact rows for the token, want the one legacy row", n)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_rules WHERE token_id = ?`, tok.ID); n != 2 {
		t.Errorf("grant_rules holds %d configuration rows, want 2", n)
	}

	// A rule naming the namesake binds to that exact other code, never to the
	// child with the same name.
	namesakeRule := []Grant{{Service: service, Selector: GrantPerson, PersonID: namesakeID}}
	namesakeTok, err := s.CreateToken("agent-tablet", testTokenHash(141), namesakeRule, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken for the namesake rule: %v", err)
	}
	expectEffectiveGrants(t, s, namesakeTok.ID, "namesake rule", []Grant{
		{Service: service, PrincipalID: identityOwnerCode, ActorID: identityOtherCode},
	})

	if _, err := s.EffectiveGrants(0); err == nil {
		t.Error("EffectiveGrants accepted a non-positive token id")
	}
}

// TestAllRepresentedGrant checks that an all_represented rule dynamically
// covers each currently accepted represented person of the principal, includes
// a child discovered later and removes departed or refused actors immediately,
// while excluding the principal itself, companies, opaque keys and refused
// actors.
func TestAllRepresentedGrant(t *testing.T) {
	s := openTest(t)
	const service = "health"
	if err := s.SetServiceEnabled(service, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	seedPrincipal(t, s, service, identityOwnerCode, "Mari Maasikas", 100, "")
	ownerID := grantPersonID(t, s, identityOwnerCode)

	tools := []ToolAccess{{Name: "list"}, {Name: "send", Write: true}}
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(142), []Grant{
		{Service: service, Selector: GrantAllRepresented, Write: true, Tools: tools},
	}, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken with all_represented: %v", err)
	}
	expectEffectiveGrants(t, s, tok.ID, "before discovery", nil)

	rows := []ActorRow{
		{ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 110},
		{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 110},
		{ID: identityOtherCode, Name: "Kadi Maasikas", Kind: "person", Relation: "CHILD2", Switchable: "unknown", CheckedAt: 110},
		{ID: identityRelationCode, Name: "Refused Child", Kind: "person", Relation: "CHILD1", Switchable: "no", CheckedAt: 110},
		{ID: "12345678", Name: "Example OÜ", Kind: "company", Relation: "OWNER", Switchable: "yes", CheckedAt: 110},
		{ID: "LOCAL-42", Name: "Local Child", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 110},
	}
	if err := s.ReplaceActors(service, identityOwnerCode, rows); err != nil {
		t.Fatalf("first ReplaceActors: %v", err)
	}
	triple := func(actorID string) Grant {
		return Grant{
			Service: service, PrincipalID: identityOwnerCode, ActorID: actorID,
			Write: true, Tools: []ToolAccess{{Name: "list"}, {Name: "send", Write: true}},
		}
	}
	expectEffectiveGrants(t, s, tok.ID, "first discovery", []Grant{
		triple(identityChildCode), triple(identityOtherCode),
	})

	// A child discovered later joins the dynamic coverage.
	later := append(append([]ActorRow(nil), rows...),
		ActorRow{ID: identityRoleCode, Name: "Later Child", Kind: "person", Relation: "CHILD1", Switchable: "unknown", CheckedAt: 120})
	if err := s.ReplaceActors(service, identityOwnerCode, later); err != nil {
		t.Fatalf("second ReplaceActors: %v", err)
	}
	expectEffectiveGrants(t, s, tok.ID, "a later child joins", []Grant{
		triple(identityChildCode), triple(identityOtherCode), triple(identityRoleCode),
	})

	// A departed actor stops matching immediately.
	departed := []ActorRow{
		{ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 130},
		{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 130},
		{ID: identityRoleCode, Name: "Later Child", Kind: "person", Relation: "CHILD1", Switchable: "unknown", CheckedAt: 130},
	}
	if err := s.ReplaceActors(service, identityOwnerCode, departed); err != nil {
		t.Fatalf("third ReplaceActors: %v", err)
	}
	expectEffectiveGrants(t, s, tok.ID, "a departed actor", []Grant{
		triple(identityChildCode), triple(identityRoleCode),
	})

	// A refusal removes the actor from the coverage and a later acceptance
	// brings it back; the rule itself is untouched.
	if err := s.SetSwitchable(service, identityOwnerCode, identityChildCode, "no", 140); err != nil {
		t.Fatalf("SetSwitchable no: %v", err)
	}
	expectEffectiveGrants(t, s, tok.ID, "a refused actor", []Grant{triple(identityRoleCode)})
	if err := s.SetSwitchable(service, identityOwnerCode, identityChildCode, "yes", 150); err != nil {
		t.Fatalf("SetSwitchable yes: %v", err)
	}
	expectEffectiveGrants(t, s, tok.ID, "an accepted actor", []Grant{
		triple(identityChildCode), triple(identityRoleCode),
	})

	// A roster with no eligible represented person authorizes nothing.
	onlySelf := []ActorRow{{
		ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 160,
	}}
	if err := s.ReplaceActors(service, identityOwnerCode, onlySelf); err != nil {
		t.Fatalf("fourth ReplaceActors: %v", err)
	}
	expectEffectiveGrants(t, s, tok.ID, "an empty represented set", nil)

	if n := rowCount(t, s, `SELECT count(*) FROM grants WHERE token_id = ?`, tok.ID); n != 0 {
		t.Errorf("grants holds %d materialized rows for an all_represented rule, want 0", n)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_rules WHERE token_id = ? AND selector = ?`,
		tok.ID, GrantAllRepresented); n != 1 {
		t.Errorf("grant_rules holds %d all_represented rows, want 1", n)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_rules WHERE token_id = ? AND owner_id = ?`,
		tok.ID, ownerID); n != 1 {
		t.Errorf("the all_represented rule is not pinned to the verified owner")
	}
}

// TestNewOwnerNoTransfer checks that unbound rules pin once to the first
// successful human enrollment, and that a later owner on the same or another
// service never receives them: the original pin is kept and the rules stay
// inert for the new owner.
func TestNewOwnerNoTransfer(t *testing.T) {
	s := openTest(t)
	for _, service := range []string{"health", "eesti"} {
		if err := s.SetServiceEnabled(service, true, nil); err != nil {
			t.Fatalf("SetServiceEnabled %q: %v", service, err)
		}
	}
	// No verified owner yet: both rules are stored explicitly unbound.
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(143), []Grant{
		{Service: "health", Selector: GrantSelf},
		{Service: "eesti", Selector: GrantAllRepresented},
	}, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken without a verified owner: %v", err)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_rules WHERE token_id = ? AND owner_id IS NULL`, tok.ID); n != 2 {
		t.Fatalf("grant_rules holds %d unpinned rules, want 2", n)
	}
	expectEffectiveGrants(t, s, tok.ID, "before any enrollment", nil)

	// The first human enrollment is owner A on health.
	seedPrincipal(t, s, "health", identityOwnerCode, "Owner A", 100, "")
	ownerA := grantPersonID(t, s, identityOwnerCode)
	if n := rowCount(t, s, `SELECT count(*) FROM grant_rules WHERE token_id = ? AND owner_id = ?`,
		tok.ID, ownerA); n != 2 {
		t.Fatalf("grant_rules holds %d rules pinned to the first owner, want 2", n)
	}
	expectGrantScope(t, s, "after the first owner enrollment", "health", ownerA, false)
	if err := s.ReplaceActors("health", identityOwnerCode, []ActorRow{{
		ID: identityOwnerCode, Name: "Owner A", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 110,
	}}); err != nil {
		t.Fatalf("ReplaceActors health: %v", err)
	}
	expectGrantScope(t, s, "after health discovery", "health", ownerA, true)
	expectEffectiveGrants(t, s, tok.ID, "owner A on health", []Grant{
		{Service: "health", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode},
	})

	// A second human owner B enrolls on another service. The all_represented
	// rule stays pinned to A and does not activate for B.
	seedPrincipal(t, s, "eesti", "EE"+identityFinesCode, "Owner B", 200, "")
	ownerB := grantPersonID(t, s, identityFinesCode)
	if ownerB == ownerA {
		t.Fatal("the two owners resolved to the same registry reference")
	}
	expectGrantScope(t, s, "after the second service enrollment", "eesti", ownerB, false)
	if err := s.ReplaceActors("eesti", "EE"+identityFinesCode, []ActorRow{
		{ID: "EE" + identityFinesCode, Name: "Owner B", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 210},
		{ID: "EE" + identityChildCode, Name: "Child", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 210},
	}); err != nil {
		t.Fatalf("ReplaceActors eesti: %v", err)
	}
	expectGrantScope(t, s, "after eesti discovery", "eesti", ownerB, true)
	expectEffectiveGrants(t, s, tok.ID, "owner B on eesti", []Grant{
		{Service: "health", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode},
	})

	// A principal change on health to owner B confirms the new scope but the
	// old A-pinned self rule is never transferred to B.
	seedPrincipal(t, s, "health", identityFinesCode, "Owner B", 300, "")
	expectGrantScope(t, s, "after the health principal change", "health", ownerB, false)
	if err := s.ReplaceActors("health", identityFinesCode, []ActorRow{
		{ID: identityFinesCode, Name: "Owner B", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 310},
		{ID: identityChildCode, Name: "Child", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 310},
	}); err != nil {
		t.Fatalf("ReplaceActors health for owner B: %v", err)
	}
	expectGrantScope(t, s, "after the new owner discovery", "health", ownerB, true)
	expectEffectiveGrants(t, s, tok.ID, "after the owner change", nil)
	if n := rowCount(t, s, `SELECT count(*) FROM grant_rules WHERE token_id = ? AND owner_id = ?`,
		tok.ID, ownerA); n != 2 {
		t.Errorf("grant_rules holds %d rows pinned to the original owner after the change, want 2", n)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_rules WHERE token_id = ? AND owner_id = ?`,
		tok.ID, ownerB); n != 0 {
		t.Errorf("grant_rules holds %d rows repinned to the new owner, want 0", n)
	}
}

// TestStaleRosterCannotActivate checks that a new login generation clears
// represented readiness, that a stale or foreign roster callback cannot
// activate grants, that disabled services keep selectors inert, and that a
// fresh principal-scoped discovery re-evaluates them.
func TestStaleRosterCannotActivate(t *testing.T) {
	s := openTest(t)
	const service = "health"
	if err := s.SetServiceEnabled(service, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	seedPrincipal(t, s, service, identityOwnerCode, "Mari Maasikas", 100, "")
	ownerID := grantPersonID(t, s, identityOwnerCode)
	mergeObs(t, s, service, roleRepresented, identityChildCode, "Jaan Maasikas", 90)
	childID := grantPersonID(t, s, identityChildCode)

	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(144), []Grant{
		{Service: service, Selector: GrantSelf},
		{Service: service, Selector: GrantPerson, PersonID: childID},
		{Service: service, Selector: GrantAllRepresented},
	}, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	rows := []ActorRow{
		{ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 110},
		{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 110},
	}
	if err := s.ReplaceActors(service, identityOwnerCode, rows); err != nil {
		t.Fatalf("first ReplaceActors: %v", err)
	}
	expectGrantScope(t, s, "after the first discovery", service, ownerID, true)
	selfTriple := Grant{Service: service, PrincipalID: identityOwnerCode, ActorID: identityOwnerCode}
	childTriple := Grant{Service: service, PrincipalID: identityOwnerCode, ActorID: identityChildCode}
	expectEffectiveGrants(t, s, tok.ID, "after the first discovery", []Grant{selfTriple, childTriple, childTriple})

	// A new login generation clears readiness while the cached roster rows
	// remain in the table. Only the trusted self login matches.
	seedPrincipal(t, s, service, identityOwnerCode, "Mari Maasikas", 120, "")
	if n := rowCount(t, s, `SELECT count(*) FROM actors WHERE service = ? AND principal_id = ?`,
		service, identityOwnerCode); n != 2 {
		t.Fatalf("the cached roster holds %d rows before the fresh discovery, want the 2 stale rows", n)
	}
	expectGrantScope(t, s, "after a new login", service, ownerID, false)
	expectEffectiveGrants(t, s, tok.ID, "after a new login before discovery", []Grant{selfTriple})

	// A roster replacement for a foreign principal is ignored: it neither marks
	// readiness nor expands the current grants.
	if err := s.ReplaceActors(service, identityOtherCode, []ActorRow{{
		ID: identityOtherCode, Name: "Other", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 125,
	}}); err != nil {
		t.Fatalf("ReplaceActors for a foreign principal: %v", err)
	}
	expectGrantScope(t, s, "after a foreign roster", service, ownerID, false)
	expectEffectiveGrants(t, s, tok.ID, "after a foreign roster", []Grant{selfTriple})

	// A fresh principal-scoped discovery marks readiness and re-evaluates the
	// rules; an explicit rediscovery that drops the child removes its grants.
	if err := s.ReplaceActors(service, identityOwnerCode, rows); err != nil {
		t.Fatalf("second ReplaceActors: %v", err)
	}
	expectGrantScope(t, s, "after the fresh discovery", service, ownerID, true)
	expectEffectiveGrants(t, s, tok.ID, "after the fresh discovery", []Grant{selfTriple, childTriple, childTriple})

	// Disable clears the confirmed scope; re-enabling alone cannot reactivate
	// the selectors from cached rows.
	if err := s.DisableService(service, nil); err != nil {
		t.Fatalf("DisableService: %v", err)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_scope WHERE service = ?`, service); n != 0 {
		t.Fatalf("grant_scope holds %d rows after disable, want 0", n)
	}
	expectEffectiveGrants(t, s, tok.ID, "after disable", nil)
	if err := s.ConfirmGrantScope(service, identityOwnerCode); err != nil {
		t.Fatalf("ConfirmGrantScope on a disabled service: %v", err)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_scope WHERE service = ?`, service); n != 0 {
		t.Fatalf("a disabled service established %d scope rows, want 0", n)
	}
	if err := s.SetServiceEnabled(service, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled after disable: %v", err)
	}
	if err := s.ReplaceActors(service, identityOwnerCode, rows); err != nil {
		t.Fatalf("ReplaceActors after re-enable: %v", err)
	}
	expectEffectiveGrants(t, s, tok.ID, "after re-enable alone", nil)

	// A verified login re-confirms the scope and a fresh discovery restores the
	// matching triples.
	if err := s.ConfirmGrantScope(service, identityOwnerCode); err != nil {
		t.Fatalf("ConfirmGrantScope: %v", err)
	}
	expectGrantScope(t, s, "after a verified confirmation", service, ownerID, false)
	expectEffectiveGrants(t, s, tok.ID, "after a verified confirmation", []Grant{selfTriple})
	if err := s.ReplaceActors(service, identityOwnerCode, rows); err != nil {
		t.Fatalf("third ReplaceActors: %v", err)
	}
	expectEffectiveGrants(t, s, tok.ID, "after the restored discovery", []Grant{selfTriple, childTriple, childTriple})

	// A principal change replaces the scope owner. The old rules stay inert
	// and a stale roster callback for the previous principal leaves the new
	// confirmed scope untouched.
	seedPrincipal(t, s, service, identityFinesCode, "Teine Omanik", 140, "")
	otherOwner := grantPersonID(t, s, identityFinesCode)
	expectGrantScope(t, s, "after a principal change", service, otherOwner, false)
	if err := s.ReplaceActors(service, identityFinesCode, []ActorRow{
		{ID: identityFinesCode, Name: "Teine Omanik", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 150},
	}); err != nil {
		t.Fatalf("ReplaceActors for the new principal: %v", err)
	}
	expectGrantScope(t, s, "after the new principal discovery", service, otherOwner, true)
	expectEffectiveGrants(t, s, tok.ID, "after the principal change", nil)
	if err := s.ReplaceActors(service, identityOwnerCode, rows); err != nil {
		t.Fatalf("stale ReplaceActors for the old principal: %v", err)
	}
	expectGrantScope(t, s, "after a stale roster callback", service, otherOwner, true)
	expectEffectiveGrants(t, s, tok.ID, "after a stale roster callback", nil)

	// A confirmation for a principal that is no longer current is ignored.
	if err := s.ConfirmGrantScope(service, identityOwnerCode); err != nil {
		t.Fatalf("stale ConfirmGrantScope: %v", err)
	}
	expectGrantScope(t, s, "after a stale confirmation", service, otherOwner, true)

	// Invalid arguments are refused without touching the scope.
	if err := s.ConfirmGrantScope("", identityOwnerCode); err == nil {
		t.Error("ConfirmGrantScope accepted an empty service")
	}
	if err := s.ConfirmGrantScope(service, ""); err == nil {
		t.Error("ConfirmGrantScope accepted an empty principal")
	}
	expectGrantScope(t, s, "after ignored invalid calls", service, otherOwner, true)
}

// TestDuplicateConfirmKeepsConfirmedRoster checks that a repeated
// ConfirmGrantScope for the same current principal and owner is idempotent and
// keeps an already confirmed roster, while ClearRosterReady clears represented
// availability for a new recovery generation until a fresh discovery marks it
// ready again.
func TestDuplicateConfirmKeepsConfirmedRoster(t *testing.T) {
	s := openTest(t)
	const service = "health"
	if err := s.SetServiceEnabled(service, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	seedPrincipal(t, s, service, identityOwnerCode, "Mari Maasikas", 100, "")
	ownerID := grantPersonID(t, s, identityOwnerCode)
	mergeObs(t, s, service, roleRepresented, identityChildCode, "Jaan Maasikas", 90)
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(145), []Grant{
		{Service: service, Selector: GrantAllRepresented},
	}, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	rows := []ActorRow{
		{ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 110},
		{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 110},
	}
	if err := s.ReplaceActors(service, identityOwnerCode, rows); err != nil {
		t.Fatalf("ReplaceActors: %v", err)
	}
	expectGrantScope(t, s, "after discovery", service, ownerID, true)
	childTriple := Grant{Service: service, PrincipalID: identityOwnerCode, ActorID: identityChildCode}
	expectEffectiveGrants(t, s, tok.ID, "after discovery", []Grant{childTriple})

	// A duplicate confirmation for the same current owner must not withdraw the
	// already confirmed roster.
	if err := s.ConfirmGrantScope(service, identityOwnerCode); err != nil {
		t.Fatalf("duplicate ConfirmGrantScope: %v", err)
	}
	expectGrantScope(t, s, "after duplicate confirmation", service, ownerID, true)
	expectEffectiveGrants(t, s, tok.ID, "after duplicate confirmation", []Grant{childTriple})

	// A new recovery generation clears represented readiness while keeping the
	// owner pin, so represented grants are inert until a fresh discovery.
	if err := s.ClearRosterReady(service); err != nil {
		t.Fatalf("ClearRosterReady: %v", err)
	}
	expectGrantScope(t, s, "after clearing readiness", service, ownerID, false)
	expectEffectiveGrants(t, s, tok.ID, "after clearing readiness", nil)

	// Confirming the same owner again stays idempotent and keeps readiness
	// cleared rather than restoring stale actors.
	if err := s.ConfirmGrantScope(service, identityOwnerCode); err != nil {
		t.Fatalf("ConfirmGrantScope after clear: %v", err)
	}
	expectGrantScope(t, s, "after confirmation while cleared", service, ownerID, false)
	expectEffectiveGrants(t, s, tok.ID, "after confirmation while cleared", nil)

	if err := s.ReplaceActors(service, identityOwnerCode, rows); err != nil {
		t.Fatalf("fresh ReplaceActors: %v", err)
	}
	expectGrantScope(t, s, "after fresh discovery", service, ownerID, true)
	expectEffectiveGrants(t, s, tok.ID, "after fresh discovery", []Grant{childTriple})

	if err := s.ClearRosterReady(""); err == nil {
		t.Error("ClearRosterReady accepted an empty service")
	}
	expectGrantScope(t, s, "after invalid clear", service, ownerID, true)
}

// TestSuppressionInMemorySurvivesReadOnlyStore checks that pending roster
// suppression is kept in Go memory under the store mutex, independent of
// SQLite writes: it must succeed and hide represented selector expansions even
// while the database refuses every write, and clearing it only happens after a
// successful reset transaction.
func TestSuppressionInMemorySurvivesReadOnlyStore(t *testing.T) {
	s := openTest(t)
	const service = "health"
	if err := s.SetServiceEnabled(service, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	seedPrincipal(t, s, service, identityOwnerCode, "Mari Maasikas", 100, "")
	mergeObs(t, s, service, roleRepresented, identityChildCode, "Jaan Maasikas", 90)
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(146), []Grant{
		{Service: service, Selector: GrantSelf},
		{Service: service, Selector: GrantAllRepresented},
	}, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if err := s.ReplaceActors(service, identityOwnerCode, []ActorRow{
		{ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 110},
		{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 110},
	}); err != nil {
		t.Fatalf("ReplaceActors: %v", err)
	}
	self := Grant{Service: service, PrincipalID: identityOwnerCode, ActorID: identityOwnerCode}
	child := Grant{Service: service, PrincipalID: identityOwnerCode, ActorID: identityChildCode}
	expectEffectiveGrants(t, s, tok.ID, "before suppression", []Grant{self, child})

	if err := execRaw(s, `PRAGMA query_only = ON`); err != nil {
		t.Fatalf("switching the store read-only: %v", err)
	}
	queryOnly := true
	defer func() {
		if queryOnly {
			_ = execRaw(s, `PRAGMA query_only = OFF`)
		}
	}()

	if err := s.SuppressRoster(service); err != nil {
		t.Fatalf("SuppressRoster on a read-only store: %v", err)
	}
	expectEffectiveGrants(t, s, tok.ID, "while suppressed on a read-only store", []Grant{self})

	// A reset that cannot commit leaves the in-memory suppression in place.
	if err := s.ClearRosterReady(service); err == nil {
		t.Fatal("ClearRosterReady returned nil while the store was read-only")
	}
	expectEffectiveGrants(t, s, tok.ID, "after a failed reset", []Grant{self})

	if err := execRaw(s, `PRAGMA query_only = OFF`); err != nil {
		t.Fatalf("switching the store writable again: %v", err)
	}
	queryOnly = false
	if err := s.ClearRosterReady(service); err != nil {
		t.Fatalf("ClearRosterReady after the store became writable: %v", err)
	}
	expectEffectiveGrants(t, s, tok.ID, "after the committed reset", []Grant{self})
	if err := s.ReplaceActors(service, identityOwnerCode, []ActorRow{
		{ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 110},
		{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 110},
	}); err != nil {
		t.Fatalf("ReplaceActors after the reset: %v", err)
	}
	expectEffectiveGrants(t, s, tok.ID, "after fresh discovery", []Grant{self, child})
}

// TestSuppressionKeepsLegacyExactGrants checks that pending suppression applies
// only to selector expansion: legacy exact grants are returned unchanged, as
// contracts section 9 requires.
func TestSuppressionKeepsLegacyExactGrants(t *testing.T) {
	s := openTest(t)
	const service = "health"
	if err := s.SetServiceEnabled(service, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	seedPrincipal(t, s, service, identityOwnerCode, "Mari Maasikas", 100, "")
	mergeObs(t, s, service, roleRepresented, identityChildCode, "Jaan Maasikas", 90)
	legacy := Grant{
		Service: service, PrincipalID: identityOtherCode, ActorID: identityChildCode,
		Tools: []ToolAccess{{Name: "legacy"}},
	}
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(147), []Grant{
		legacy,
		{Service: service, Selector: GrantAllRepresented},
	}, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if err := s.ReplaceActors(service, identityOwnerCode, []ActorRow{
		{ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 110},
		{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 110},
	}); err != nil {
		t.Fatalf("ReplaceActors: %v", err)
	}
	selectorChild := Grant{Service: service, PrincipalID: identityOwnerCode, ActorID: identityChildCode}
	expectEffectiveGrants(t, s, tok.ID, "before suppression", []Grant{legacy, selectorChild})

	if err := s.SuppressRoster(service); err != nil {
		t.Fatalf("SuppressRoster: %v", err)
	}
	expectEffectiveGrants(t, s, tok.ID, "while suppressed", []Grant{legacy})
}

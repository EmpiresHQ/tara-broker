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

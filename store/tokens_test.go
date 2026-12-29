package store

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
)

const (
	tokenTestLabel = "agent-laptop"
	tokenTestAt    = int64(1767225600)
)

// testTokenHash returns a distinct 32-byte value for each seed. It is not the
// SHA-256 of anything: the store only ever sees the hash.
func testTokenHash(seed byte) []byte {
	hash := make([]byte, 32)
	for i := range hash {
		hash[i] = seed + byte(i)
	}
	return hash
}

// testGrants returns the principal's own grant and one for a child.
func testGrants() []Grant {
	return []Grant{
		{Service: "health", PrincipalID: "60001019906", ActorID: "60001019906"},
		{Service: "health", PrincipalID: "60001019906", ActorID: "51203011234"},
	}
}

func TestCreateAndFindToken(t *testing.T) {
	s := openTest(t)
	hash := testTokenHash(1)

	tok, err := s.CreateToken(tokenTestLabel, hash, testGrants(), tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if tok.ID <= 0 {
		t.Errorf("the created token has id %d, want a positive id", tok.ID)
	}
	want := Token{ID: tok.ID, Label: tokenTestLabel, CreatedAt: tokenTestAt}
	if diff := tokenDiff(tok, want); len(diff) > 0 {
		t.Errorf("CreateToken returned a token whose %s differ from what was inserted", strings.Join(diff, ", "))
	}

	found, err := s.FindToken(hash)
	if err != nil {
		t.Fatalf("FindToken: %v", err)
	}
	if diff := tokenDiff(found, want); len(diff) > 0 {
		t.Errorf("FindToken returned a token whose %s differ from the one that was created", strings.Join(diff, ", "))
	}

	// A hash that was never stored is not found.
	if _, err := s.FindToken(testTokenHash(2)); !errors.Is(err, ErrNotFound) {
		t.Errorf("FindToken for an unknown hash returned %v, want ErrNotFound", err)
	}

	tokens, err := s.ListTokens()
	if err != nil {
		t.Fatalf("ListTokens: %v", err)
	}
	if len(tokens) != 1 {
		t.Fatalf("ListTokens returned %d tokens after one CreateToken, want 1", len(tokens))
	}
	if diff := tokenDiff(tokens[0], want); len(diff) > 0 {
		t.Errorf("ListTokens returned a token whose %s differ from the one that was created", strings.Join(diff, ", "))
	}
}

func TestRevokedTokenNotFound(t *testing.T) {
	s := openTest(t)
	hash := testTokenHash(3)
	tok, err := s.CreateToken(tokenTestLabel, hash, testGrants(), tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if _, err := s.FindToken(hash); err != nil {
		t.Fatalf("FindToken before revoking: %v", err)
	}

	revokedAt := tokenTestAt + 60
	if err := s.RevokeToken(tok.ID, revokedAt, nil); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if _, err := s.FindToken(hash); !errors.Is(err, ErrNotFound) {
		t.Errorf("FindToken of a revoked token returned %v, want ErrNotFound", err)
	}

	// A revoked token is still listed, with the time of the first revocation.
	tokens, err := s.ListTokens()
	if err != nil {
		t.Fatalf("ListTokens: %v", err)
	}
	if len(tokens) != 1 {
		t.Fatalf("ListTokens returned %d tokens, want 1", len(tokens))
	}
	if tokens[0].RevokedAt != revokedAt {
		t.Errorf("RevokedAt after RevokeToken is %d, want %d", tokens[0].RevokedAt, revokedAt)
	}

	// Revoking a revoked token is not an error and keeps the first time.
	if err := s.RevokeToken(tok.ID, revokedAt+60, nil); err != nil {
		t.Fatalf("second RevokeToken: %v", err)
	}
	tokens, err = s.ListTokens()
	if err != nil {
		t.Fatalf("ListTokens after the second revocation: %v", err)
	}
	if tokens[0].RevokedAt != revokedAt {
		t.Errorf("RevokedAt after a second RevokeToken is %d, want the first time %d", tokens[0].RevokedAt, revokedAt)
	}
	if !s.Healthy() {
		t.Error("Healthy() is false after a not-found read and a second revocation")
	}
}

func TestGrantsOf(t *testing.T) {
	s := openTest(t)
	grants := testGrants()
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(4), grants, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	got, err := s.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	if diff := grantDiff(got, grants); len(diff) > 0 {
		t.Errorf("GrantsOf returned grants that differ from what was inserted in %s", strings.Join(diff, ", "))
	}

	// The grants of another token do not mix in.
	other := []Grant{{Service: "health", PrincipalID: "39001010000", ActorID: "39001010000"}}
	otherTok, err := s.CreateToken("agent-tablet", testTokenHash(5), other, tokenTestAt+10, nil)
	if err != nil {
		t.Fatalf("second CreateToken: %v", err)
	}
	gotOther, err := s.GrantsOf(otherTok.ID)
	if err != nil {
		t.Fatalf("GrantsOf for the second token: %v", err)
	}
	if diff := grantDiff(gotOther, other); len(diff) > 0 {
		t.Errorf("GrantsOf of the second token returned grants that differ from what was inserted in %s", strings.Join(diff, ", "))
	}

	// A token id that does not exist has no grants and is not an error.
	empty, err := s.GrantsOf(tok.ID + 1000)
	if err != nil {
		t.Fatalf("GrantsOf for an unknown token: %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("GrantsOf for an unknown token returned %d grants, want 0", len(empty))
	}
}

func TestDuplicateLabel(t *testing.T) {
	s := openTest(t)
	first := testTokenHash(6)
	if _, err := s.CreateToken(tokenTestLabel, first, testGrants(), tokenTestAt, nil); err != nil {
		t.Fatalf("first CreateToken: %v", err)
	}

	_, err := s.CreateToken(tokenTestLabel, testTokenHash(7), testGrants(), tokenTestAt, nil)
	if err == nil {
		t.Fatal("CreateToken accepted a label that is already in use")
	}
	if !strings.Contains(err.Error(), "label already used") {
		t.Errorf("CreateToken for a duplicate label returned %q, want a message containing %q", err, "label already used")
	}
	if !s.Healthy() {
		t.Error("Healthy() is false after a caller error: a duplicate label is the caller's fault")
	}
	if n := rowCount(t, s, `SELECT count(*) FROM tokens`); n != 1 {
		t.Errorf("tokens holds %d rows after a rejected duplicate, want 1", n)
	}
	if _, err := s.FindToken(first); err != nil {
		t.Errorf("the first token is no longer findable after a rejected duplicate: %v", err)
	}
}

func TestCreateTokenRejectsMalformedHash(t *testing.T) {
	cases := []struct {
		name string
		hash []byte
	}{
		{"nil", nil},
		{"empty", []byte{}},
		{"16 bytes", testTokenHash(20)[:16]},
		{"33 bytes", append(testTokenHash(21), 0)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := openTest(t)
			_, err := s.CreateToken(tokenTestLabel, c.hash, testGrants(), tokenTestAt,
				&AuditRow{At: tokenTestAt, Agent: "admin", Service: "health", Outcome: "ok"})
			if err == nil {
				t.Fatal("CreateToken accepted a hash that is not a SHA-256 sum")
			}
			if !s.Healthy() {
				t.Error("Healthy() is false after a malformed hash: that is the caller's fault")
			}
			for _, table := range []string{"tokens", "grants", "audit"} {
				if n := rowCount(t, s, `SELECT count(*) FROM `+table); n != 0 {
					t.Errorf("%s holds %d rows after a rejected token, want 0", table, n)
				}
			}

			// The rejected attempt wrote nothing: the label is still free.
			if _, err := s.CreateToken(tokenTestLabel, testTokenHash(22), testGrants(), tokenTestAt, nil); err != nil {
				t.Fatalf("CreateToken with a valid hash after a rejected one: %v", err)
			}
		})
	}
}

func TestCreateTokenRejectsDuplicateHash(t *testing.T) {
	s := openTest(t)
	hash := testTokenHash(30)
	if _, err := s.CreateToken(tokenTestLabel, hash, testGrants(), tokenTestAt, nil); err != nil {
		t.Fatalf("first CreateToken: %v", err)
	}

	_, err := s.CreateToken("agent-tablet", hash,
		[]Grant{{Service: "health", PrincipalID: "39001010000", ActorID: "39001010000"}},
		tokenTestAt+10,
		&AuditRow{At: tokenTestAt + 10, Agent: "admin", Service: "health", Outcome: "ok"})
	if err == nil {
		t.Fatal("CreateToken accepted a hash that is already in use")
	}
	if !s.Healthy() {
		t.Error("Healthy() is false after a duplicate hash: that is the caller's fault")
	}
	for _, c := range []struct {
		table string
		want  int64
	}{
		{"tokens", 1}, // only the first token
		{"grants", 2}, // only the first token's grants
		{"audit", 0},  // the rejected attempt wrote no audit row
	} {
		if n := rowCount(t, s, `SELECT count(*) FROM `+c.table); n != c.want {
			t.Errorf("%s holds %d rows after a rejected duplicate hash, want %d", c.table, n, c.want)
		}
	}

	// The first token is untouched and still findable by its hash.
	if _, err := s.FindToken(hash); err != nil {
		t.Errorf("the first token is no longer findable after a rejected duplicate: %v", err)
	}
}

func TestGrantsDeletedWithToken(t *testing.T) {
	s := openTest(t)
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(8), testGrants(), tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grants`); n != 2 {
		t.Fatalf("grants holds %d rows after CreateToken with two grants, want 2", n)
	}

	if err := execRaw(s, `DELETE FROM tokens WHERE id = ?`, tok.ID); err != nil {
		t.Fatalf("deleting the token row: %v", err)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grants`); n != 0 {
		t.Errorf("grants holds %d rows after the token was deleted, want 0: the cascade did not run", n)
	}
}

func TestAdminHash(t *testing.T) {
	s := openTest(t)
	if _, err := s.AdminHash(); !errors.Is(err, ErrNotFound) {
		t.Errorf("AdminHash with no stored hash returned %v, want ErrNotFound", err)
	}
	if !s.Healthy() {
		t.Error("Healthy() is false after AdminHash found nothing")
	}

	// The values are not printed: they are password hashes.
	const first = "pbkdf2-sha256$600000$c2FsdG9uZQ$Zmlyc3RrZXk"
	if err := s.SetAdminHash(first, tokenTestAt, nil); err != nil {
		t.Fatalf("SetAdminHash: %v", err)
	}
	got, err := s.AdminHash()
	if err != nil {
		t.Fatalf("AdminHash: %v", err)
	}
	if got != first {
		t.Error("AdminHash does not return the hash that SetAdminHash stored")
	}

	const second = "pbkdf2-sha256$600000$c2FsdHR3bw$c2Vjb25ka2V5"
	if err := s.SetAdminHash(second, tokenTestAt+60, nil); err != nil {
		t.Fatalf("second SetAdminHash: %v", err)
	}
	got, err = s.AdminHash()
	if err != nil {
		t.Fatalf("AdminHash after the second SetAdminHash: %v", err)
	}
	if got != second {
		t.Error("AdminHash does not return the second hash that SetAdminHash stored")
	}
	if n := rowCount(t, s, `SELECT count(*) FROM admin`); n != 1 {
		t.Errorf("admin holds %d rows after two SetAdminHash calls, want 1", n)
	}
	var updatedAt int64
	if err := queryOne(s, []any{&updatedAt}, `SELECT updated_at FROM admin WHERE id = 1`); err != nil {
		t.Fatalf("reading updated_at: %v", err)
	}
	if updatedAt != tokenTestAt+60 {
		t.Errorf("updated_at is %d after the second SetAdminHash, want %d", updatedAt, tokenTestAt+60)
	}
}

func TestCreateTokenWritesAudit(t *testing.T) {
	s := openTest(t)
	row := &AuditRow{
		Kind:    "call", // forced to "admin"
		Agent:   "admin",
		Service: "health",
		Tool:    "create-token",
		Outcome: "ok",
		At:      tokenTestAt,
	}
	if _, err := s.CreateToken(tokenTestLabel, testTokenHash(10), testGrants(), tokenTestAt, row); err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM audit`); n != 1 {
		t.Fatalf("audit holds %d rows after CreateToken with an audit row, want 1", n)
	}

	got := lastAudit(t, s)
	want := auditRow{
		ID: got.ID, At: tokenTestAt, Kind: "admin", Agent: "admin",
		Service: "health", Tool: "create-token", Outcome: "ok", FinishedAt: tokenTestAt,
	}
	if got != want {
		t.Errorf("audit row is %+v, want %+v", got, want)
	}
}

func TestCreateTokenRollsBackWithAudit(t *testing.T) {
	s := openTest(t)
	if err := execRaw(s, `CREATE TEMP TRIGGER audit_fail BEFORE INSERT ON audit BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
		t.Fatalf("installing the failing audit trigger: %v", err)
	}

	_, err := s.CreateToken(tokenTestLabel, testTokenHash(11), testGrants(), tokenTestAt,
		&AuditRow{At: tokenTestAt, Agent: "admin", Service: "health", Outcome: "ok"})
	if err == nil {
		t.Fatal("CreateToken returned nil while the audit insert failed")
	}
	if n := rowCount(t, s, `SELECT count(*) FROM tokens`); n != 0 {
		t.Errorf("tokens holds %d rows after a rolled back CreateToken, want 0", n)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grants`); n != 0 {
		t.Errorf("grants holds %d rows after a rolled back CreateToken, want 0", n)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM audit`); n != 0 {
		t.Errorf("audit holds %d rows after a failed insert, want 0", n)
	}

	// The rolled back label is still free.
	if err := execRaw(s, `DROP TRIGGER audit_fail`); err != nil {
		t.Fatalf("dropping the failing audit trigger: %v", err)
	}
	if _, err := s.CreateToken(tokenTestLabel, testTokenHash(11), testGrants(), tokenTestAt, nil); err != nil {
		t.Fatalf("CreateToken after a rolled back attempt: %v", err)
	}
}

func TestRevokeWritesAudit(t *testing.T) {
	s := openTest(t)
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(12), testGrants(), tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	revokedAt := tokenTestAt + 60
	row := &AuditRow{At: revokedAt, Agent: "admin", Service: "health", Tool: "revoke-token", Outcome: "ok"}
	if err := s.RevokeToken(tok.ID, revokedAt, row); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM audit`); n != 1 {
		t.Fatalf("audit holds %d rows after RevokeToken with an audit row, want 1", n)
	}
	got := lastAudit(t, s)
	want := auditRow{
		ID: got.ID, At: revokedAt, Kind: "admin", Agent: "admin",
		Service: "health", Tool: "revoke-token", Outcome: "ok", FinishedAt: revokedAt,
	}
	if got != want {
		t.Errorf("audit row is %+v, want %+v", got, want)
	}

	// Revoking twice writes a second audit row.
	secondAt := revokedAt + 60
	if err := s.RevokeToken(tok.ID, secondAt,
		&AuditRow{At: secondAt, Agent: "admin", Service: "health", Outcome: "ok"}); err != nil {
		t.Fatalf("second RevokeToken: %v", err)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM audit`); n != 2 {
		t.Errorf("audit holds %d rows after two RevokeToken calls, want 2", n)
	}

	// An unknown token id is a caller error and writes nothing.
	err = s.RevokeToken(tok.ID+1000, revokedAt,
		&AuditRow{At: revokedAt, Agent: "admin", Service: "health", Outcome: "ok"})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("RevokeToken for an unknown id returned %v, want ErrNotFound", err)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM audit`); n != 2 {
		t.Errorf("audit holds %d rows after a rejected RevokeToken, want 2", n)
	}
	if !s.Healthy() {
		t.Error("Healthy() is false after revoking an unknown token: that is the caller's fault")
	}
}

func TestGrantToolsRoundTrip(t *testing.T) {
	s := openTest(t)
	grants := []Grant{
		{
			Service: "health", PrincipalID: "60001019906", ActorID: "60001019906", Write: true,
			Tools: []ToolAccess{
				{Name: "prescriptions", Write: false},
				{Name: "appointments", Write: true},
			},
		},
	}
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(60), grants, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	got, err := s.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	want := []Grant{
		{
			Service: "health", PrincipalID: "60001019906", ActorID: "60001019906", Write: true,
			Tools: []ToolAccess{
				{Name: "appointments", Write: true},
				{Name: "prescriptions", Write: false},
			},
		},
	}
	if diff := grantDiff(got, want); len(diff) > 0 {
		t.Errorf("GrantsOf returned grants that differ in %s", strings.Join(diff, ", "))
	}
	if len(got) == 1 {
		if got[0].Tools == nil {
			t.Error("GrantsOf returned a nil tool list for a limited grant, want the stored list")
		}
		for i := 1; i < len(got[0].Tools); i++ {
			if got[0].Tools[i-1].Name > got[0].Tools[i].Name {
				t.Errorf("GrantsOf returned the tools out of name order at position %d", i)
			}
		}
	}

	var limited int64
	if err := queryOne(s, []any{&limited},
		`SELECT limited FROM grants WHERE token_id = ? AND actor_id = ?`, tok.ID, "60001019906"); err != nil {
		t.Fatalf("reading limited: %v", err)
	}
	if limited != 1 {
		t.Errorf("limited is %d for a grant with a tool list, want 1", limited)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_tools WHERE token_id = ?`, tok.ID); n != 2 {
		t.Errorf("grant_tools holds %d rows for a grant with two tools, want 2", n)
	}
	if n := rowCount(t, s,
		`SELECT count(*) FROM grant_tools WHERE token_id = ? AND service = ? AND principal_id = ? AND actor_id = ? AND tool = ? AND write = 1`,
		tok.ID, "health", "60001019906", "60001019906", "appointments"); n != 1 {
		t.Errorf("grant_tools holds %d rows for the writing tool with write = 1, want 1", n)
	}
	if n := rowCount(t, s,
		`SELECT count(*) FROM grant_tools WHERE token_id = ? AND service = ? AND principal_id = ? AND actor_id = ? AND tool = ? AND write = 0`,
		tok.ID, "health", "60001019906", "60001019906", "prescriptions"); n != 1 {
		t.Errorf("grant_tools holds %d rows for the reading tool with write = 0, want 1", n)
	}
}

func TestGrantToolsNilMeansAll(t *testing.T) {
	s := openTest(t)
	grants := testGrants()
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(61), grants, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	got, err := s.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	if len(got) != len(grants) {
		t.Fatalf("GrantsOf returned %d grants, want %d", len(got), len(grants))
	}
	for i, g := range got {
		if g.Tools != nil {
			t.Errorf("grant %d has a non-nil tool list, want nil (every tool)", i)
		}
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grants WHERE token_id = ? AND limited = 1`, tok.ID); n != 0 {
		t.Errorf("%d grants are marked limited, want 0", n)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_tools WHERE token_id = ?`, tok.ID); n != 0 {
		t.Errorf("grant_tools holds %d rows for a grant with no list, want 0", n)
	}
}

func TestGrantsOfMixedToolLists(t *testing.T) {
	s := openTest(t)
	grants := []Grant{
		{
			Service: "health", PrincipalID: "60001019906", ActorID: "60001019906",
			Tools: []ToolAccess{{Name: "prescriptions"}, {Name: "appointments", Write: true}},
		},
		{Service: "health", PrincipalID: "60001019906", ActorID: "51203011234"},
		{
			Service: "eesti", PrincipalID: "60001019906", ActorID: "60001019906",
			Tools: []ToolAccess{{Name: "data_use"}},
		},
		{Service: "eesti", PrincipalID: "60001019906", ActorID: "51203011234"},
	}
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(67), grants, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	got, err := s.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	want := []Grant{
		{Service: "eesti", PrincipalID: "60001019906", ActorID: "51203011234"},
		{
			Service: "eesti", PrincipalID: "60001019906", ActorID: "60001019906",
			Tools: []ToolAccess{{Name: "data_use"}},
		},
		{Service: "health", PrincipalID: "60001019906", ActorID: "51203011234"},
		{
			Service: "health", PrincipalID: "60001019906", ActorID: "60001019906", Write: true,
			Tools: []ToolAccess{{Name: "appointments", Write: true}, {Name: "prescriptions"}},
		},
	}
	if diff := grantDiff(got, want); len(diff) > 0 {
		t.Errorf("GrantsOf returned grants that differ in %s", strings.Join(diff, ", "))
	}
	if len(got) != len(want) {
		t.Fatalf("GrantsOf returned %d grants, want %d", len(got), len(want))
	}
	for i, wantNil := range []bool{true, false, true, false} {
		if (got[i].Tools == nil) != wantNil {
			t.Errorf("grant %d has a nil tool list of %v, want nil of %v", i, got[i].Tools == nil, wantNil)
		}
	}
	for i := 1; i < len(got[3].Tools); i++ {
		if got[3].Tools[i-1].Name > got[3].Tools[i].Name {
			t.Errorf("GrantsOf returned the tools out of name order at position %d", i)
		}
	}
}

func TestGrantsOfUnlimitedIgnoresToolRows(t *testing.T) {
	s := openTest(t)
	grants := []Grant{{Service: "health", PrincipalID: "60001019906", ActorID: "60001019906"}}
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(68), grants, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if err := execRaw(s,
		`INSERT INTO grant_tools(token_id, service, principal_id, actor_id, tool, write) VALUES(?, ?, ?, ?, ?, 1)`,
		tok.ID, "health", "60001019906", "60001019906", "prescriptions"); err != nil {
		t.Fatalf("inserting a stray tool row for an unlimited grant: %v", err)
	}

	got, err := s.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("GrantsOf returned %d grants, want 1", len(got))
	}
	if got[0].Tools != nil {
		t.Error("GrantsOf returned a non-nil tool list for an unlimited grant with a stray tool row, want nil")
	}
	if got[0].Write {
		t.Error("GrantsOf returned Write true for a read-only unlimited grant, want false")
	}
}

// TestGrantsOfLimitedWithoutToolRows: a limited grant whose grant_tools rows
// are gone (removed in the database behind the store's back) must still read
// back as limited: Tools non-nil and empty. nil means every tool, so reading
// such a grant back as nil would hand a token the whole tool set it was never
// granted.
func TestGrantsOfLimitedWithoutToolRows(t *testing.T) {
	s := openTest(t)
	grants := []Grant{{
		Service: "health", PrincipalID: "60001019906", ActorID: "60001019906",
		Tools: []ToolAccess{{Name: "prescriptions"}, {Name: "appointments", Write: true}},
	}}
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(69), grants, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if err := execRaw(s, `DELETE FROM grant_tools WHERE token_id = ?`, tok.ID); err != nil {
		t.Fatalf("deleting the tool rows of a limited grant: %v", err)
	}

	got, err := s.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("GrantsOf returned %d grants, want 1", len(got))
	}
	if got[0].Tools == nil {
		t.Error("GrantsOf returned a nil tool list for a limited grant with no tool rows, want an empty non-nil one")
	} else if len(got[0].Tools) != 0 {
		t.Errorf("GrantsOf returned %d tools for a limited grant with no tool rows, want 0", len(got[0].Tools))
	}
	if !got[0].Write {
		t.Error("GrantsOf returned Write false for a limited grant stored with a writing tool, want the stored flag kept")
	}
}

func TestGrantToolsInvalid(t *testing.T) {
	cases := []struct {
		name  string
		tools []ToolAccess
	}{
		{"empty list", []ToolAccess{}},
		{"empty name", []ToolAccess{{Name: ""}}},
		{"repeated name", []ToolAccess{{Name: "appointments"}, {Name: "appointments", Write: true}}},
		{"name over 80 bytes", []ToolAccess{{Name: strings.Repeat("x", 81)}}},
	}
	for _, c := range cases {
		t.Run("create "+c.name, func(t *testing.T) {
			s := openTest(t)
			grants := []Grant{{
				Service: "health", PrincipalID: "60001019906", ActorID: "60001019906",
				Tools: c.tools,
			}}
			_, err := s.CreateToken(tokenTestLabel, testTokenHash(62), grants, tokenTestAt,
				&AuditRow{At: tokenTestAt, Agent: "admin", Service: "health", Outcome: "ok"})
			if err == nil {
				t.Fatalf("CreateToken accepted a grant with %s tools", c.name)
			}
			if !s.Healthy() {
				t.Errorf("Healthy() is false after a rejected tool list: that is the caller's fault")
			}
			for _, table := range []string{"tokens", "grants", "grant_tools", "audit"} {
				if n := rowCount(t, s, `SELECT count(*) FROM `+table); n != 0 {
					t.Errorf("%s holds %d rows after a rejected token, want 0", table, n)
				}
			}
		})

		t.Run("replace "+c.name, func(t *testing.T) {
			s := openTest(t)
			want := []Grant{{
				Service: "health", PrincipalID: "60001019906", ActorID: "60001019906",
				Tools: []ToolAccess{{Name: "appointments"}},
			}}
			tok, err := s.CreateToken(tokenTestLabel, testTokenHash(63), want, tokenTestAt, nil)
			if err != nil {
				t.Fatalf("CreateToken: %v", err)
			}

			bad := []Grant{{
				Service: "health", PrincipalID: "60001019906", ActorID: "60001019906",
				Tools: c.tools,
			}}
			err = s.ReplaceGrants(tok.ID, bad, tokenTestAt+120,
				&AuditRow{At: tokenTestAt + 120, Agent: "admin", Service: "health", Outcome: "ok"})
			if err == nil {
				t.Fatalf("ReplaceGrants accepted a grant with %s tools", c.name)
			}
			if !s.Healthy() {
				t.Errorf("Healthy() is false after a rejected tool list: that is the caller's fault")
			}
			got, err := s.GrantsOf(tok.ID)
			if err != nil {
				t.Fatalf("GrantsOf: %v", err)
			}
			if diff := grantDiff(got, want); len(diff) > 0 {
				t.Errorf("a rejected ReplaceGrants changed the grants in %s", strings.Join(diff, ", "))
			}
			if n := rowCount(t, s, `SELECT count(*) FROM grant_tools WHERE token_id = ?`, tok.ID); n != 1 {
				t.Errorf("grant_tools holds %d rows after a rejected ReplaceGrants, want the original 1", n)
			}
			if n := rowCount(t, s, `SELECT count(*) FROM audit`); n != 0 {
				t.Errorf("audit holds %d rows after a rejected ReplaceGrants, want 0", n)
			}
		})
	}

	t.Run("name of 80 bytes is allowed", func(t *testing.T) {
		s := openTest(t)
		name := strings.Repeat("x", 80)
		grants := []Grant{{
			Service: "health", PrincipalID: "60001019906", ActorID: "60001019906",
			Tools: []ToolAccess{{Name: name}},
		}}
		tok, err := s.CreateToken(tokenTestLabel, testTokenHash(64), grants, tokenTestAt, nil)
		if err != nil {
			t.Fatalf("CreateToken rejected a tool name of 80 bytes: %v", err)
		}
		got, err := s.GrantsOf(tok.ID)
		if err != nil {
			t.Fatalf("GrantsOf: %v", err)
		}
		if diff := grantDiff(got, grants); len(diff) > 0 {
			t.Errorf("GrantsOf differs in %s", strings.Join(diff, ", "))
		}
	})
}

func TestReplaceGrantsReplacesTools(t *testing.T) {
	s := openTest(t)
	first := []Grant{{
		Service: "health", PrincipalID: "60001019906", ActorID: "60001019906",
		Tools: []ToolAccess{{Name: "appointments"}, {Name: "prescriptions"}},
	}}
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(65), first, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	second := []Grant{{
		Service: "health", PrincipalID: "60001019906", ActorID: "60001019906", Write: true,
		Tools: []ToolAccess{{Name: "prescriptions", Write: true}, {Name: "vaccinations"}},
	}}
	if err := s.ReplaceGrants(tok.ID, second, tokenTestAt+120, nil); err != nil {
		t.Fatalf("ReplaceGrants: %v", err)
	}
	got, err := s.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf after ReplaceGrants: %v", err)
	}
	want := []Grant{{
		Service: "health", PrincipalID: "60001019906", ActorID: "60001019906", Write: true,
		Tools: []ToolAccess{{Name: "prescriptions", Write: true}, {Name: "vaccinations"}},
	}}
	if diff := grantDiff(got, want); len(diff) > 0 {
		t.Errorf("GrantsOf after ReplaceGrants differs in %s", strings.Join(diff, ", "))
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_tools WHERE token_id = ?`, tok.ID); n != 2 {
		t.Errorf("grant_tools holds %d rows after ReplaceGrants, want 2", n)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_tools WHERE token_id = ? AND tool = ?`, tok.ID, "appointments"); n != 0 {
		t.Errorf("grant_tools still holds %d rows for the tool that was replaced away, want 0", n)
	}

	// A grant that goes back to no list has no tool rows either.
	unlimited := []Grant{{Service: "health", PrincipalID: "60001019906", ActorID: "60001019906"}}
	if err := s.ReplaceGrants(tok.ID, unlimited, tokenTestAt+180, nil); err != nil {
		t.Fatalf("second ReplaceGrants: %v", err)
	}
	got, err = s.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf after the second ReplaceGrants: %v", err)
	}
	if diff := grantDiff(got, unlimited); len(diff) > 0 {
		t.Errorf("GrantsOf after the second ReplaceGrants differs in %s", strings.Join(diff, ", "))
	}
	if len(got) == 1 && got[0].Tools != nil {
		t.Error("GrantsOf returned a non-nil tool list after ReplaceGrants with no list, want nil")
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_tools WHERE token_id = ?`, tok.ID); n != 0 {
		t.Errorf("grant_tools holds %d rows after ReplaceGrants with no list, want 0", n)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grants WHERE token_id = ? AND limited = 1`, tok.ID); n != 0 {
		t.Errorf("%d grants are marked limited after ReplaceGrants with no list, want 0", n)
	}
}

func TestRevokeKeepsNoOrphanTools(t *testing.T) {
	s := openTest(t)
	grants := []Grant{
		{
			Service: "health", PrincipalID: "60001019906", ActorID: "60001019906",
			Tools: []ToolAccess{{Name: "appointments"}},
		},
		{
			Service: "health", PrincipalID: "60001019906", ActorID: "51203011234",
			Tools: []ToolAccess{{Name: "prescriptions"}},
		},
	}
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(66), grants, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_tools WHERE token_id = ?`, tok.ID); n != 2 {
		t.Fatalf("grant_tools holds %d rows after CreateToken, want 2", n)
	}

	// Deleting one grant takes its tool rows with it and leaves the other's.
	if err := execRaw(s, `DELETE FROM grants WHERE token_id = ? AND actor_id = ?`, tok.ID, "51203011234"); err != nil {
		t.Fatalf("deleting one grant: %v", err)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_tools WHERE token_id = ?`, tok.ID); n != 1 {
		t.Errorf("grant_tools holds %d rows after one grant was deleted, want 1", n)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_tools WHERE token_id = ? AND tool = ?`, tok.ID, "prescriptions"); n != 0 {
		t.Errorf("grant_tools still holds %d rows for the deleted grant's tool, want 0", n)
	}

	// Deleting the token deletes the remaining grant and its tool rows.
	if err := s.RevokeToken(tok.ID, tokenTestAt+60, nil); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if err := execRaw(s, `DELETE FROM tokens WHERE id = ?`, tok.ID); err != nil {
		t.Fatalf("deleting the token row: %v", err)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grants WHERE token_id = ?`, tok.ID); n != 0 {
		t.Errorf("grants holds %d rows after the token was deleted, want 0", n)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_tools WHERE token_id = ?`, tok.ID); n != 0 {
		t.Errorf("grant_tools holds %d rows after the token was deleted, want 0", n)
	}
}

func TestGrantWriteRoundTrip(t *testing.T) {
	s := openTest(t)
	grants := []Grant{
		{Service: "health", PrincipalID: "60001019906", ActorID: "60001019906", Write: true},
		{Service: "health", PrincipalID: "60001019906", ActorID: "51203011234", Write: false},
	}
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(50), grants, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	got, err := s.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	if diff := grantDiff(got, grants); len(diff) > 0 {
		t.Errorf("GrantsOf returned grants that differ in %s", strings.Join(diff, ", "))
	}
	writes := 0
	for _, g := range got {
		if g.Write {
			writes++
		}
	}
	if writes != 1 {
		t.Errorf("GrantsOf returned %d grants with Write true, want 1", writes)
	}
}

func TestGrantToolsWriteDerivedFromEntries(t *testing.T) {
	// checkedWrite reports the Grant.Write that GrantsOf and the grants row hold.
	checkStoredWrite := func(t *testing.T, s *Store, tokenID int64, want bool) {
		t.Helper()
		got, err := s.GrantsOf(tokenID)
		if err != nil {
			t.Fatalf("GrantsOf: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("GrantsOf returned %d grants, want 1", len(got))
		}
		if got[0].Write != want {
			t.Errorf("GrantsOf returned a limited grant with Write %v, want %v", got[0].Write, want)
		}
		var raw int64
		if err := queryOne(s, []any{&raw}, `SELECT write FROM grants WHERE token_id = ?`, tokenID); err != nil {
			t.Fatalf("reading grants.write: %v", err)
		}
		if (raw != 0) != want {
			t.Errorf("the grants row holds write = %d, want %v as 0/1", raw, want)
		}
	}

	t.Run("create all-read entries with Grant.Write true", func(t *testing.T) {
		s := openTest(t)
		grants := []Grant{{
			Service: "health", PrincipalID: "60001019906", ActorID: "60001019906", Write: true,
			Tools: []ToolAccess{{Name: "appointments"}, {Name: "prescriptions"}},
		}}
		tok, err := s.CreateToken(tokenTestLabel, testTokenHash(70), grants, tokenTestAt, nil)
		if err != nil {
			t.Fatalf("CreateToken: %v", err)
		}
		checkStoredWrite(t, s, tok.ID, false)
	})

	t.Run("create one-writing entry with Grant.Write false", func(t *testing.T) {
		s := openTest(t)
		grants := []Grant{{
			Service: "health", PrincipalID: "60001019906", ActorID: "60001019906", Write: false,
			Tools: []ToolAccess{{Name: "appointments", Write: true}, {Name: "prescriptions"}},
		}}
		tok, err := s.CreateToken(tokenTestLabel, testTokenHash(71), grants, tokenTestAt, nil)
		if err != nil {
			t.Fatalf("CreateToken: %v", err)
		}
		checkStoredWrite(t, s, tok.ID, true)
	})

	t.Run("replace all-read entries with Grant.Write true", func(t *testing.T) {
		s := openTest(t)
		initial := []Grant{{
			Service: "health", PrincipalID: "60001019906", ActorID: "60001019906", Write: true,
			Tools: []ToolAccess{{Name: "appointments", Write: true}},
		}}
		tok, err := s.CreateToken(tokenTestLabel, testTokenHash(72), initial, tokenTestAt, nil)
		if err != nil {
			t.Fatalf("CreateToken: %v", err)
		}
		replacement := []Grant{{
			Service: "health", PrincipalID: "60001019906", ActorID: "60001019906", Write: true,
			Tools: []ToolAccess{{Name: "appointments"}, {Name: "prescriptions"}},
		}}
		if err := s.ReplaceGrants(tok.ID, replacement, tokenTestAt+120, nil); err != nil {
			t.Fatalf("ReplaceGrants: %v", err)
		}
		checkStoredWrite(t, s, tok.ID, false)
	})

	t.Run("replace one-writing entry with Grant.Write false", func(t *testing.T) {
		s := openTest(t)
		initial := []Grant{{
			Service: "health", PrincipalID: "60001019906", ActorID: "60001019906", Write: false,
			Tools: []ToolAccess{{Name: "appointments"}},
		}}
		tok, err := s.CreateToken(tokenTestLabel, testTokenHash(73), initial, tokenTestAt, nil)
		if err != nil {
			t.Fatalf("CreateToken: %v", err)
		}
		replacement := []Grant{{
			Service: "health", PrincipalID: "60001019906", ActorID: "60001019906", Write: false,
			Tools: []ToolAccess{{Name: "appointments", Write: true}, {Name: "prescriptions"}},
		}}
		if err := s.ReplaceGrants(tok.ID, replacement, tokenTestAt+120, nil); err != nil {
			t.Fatalf("ReplaceGrants: %v", err)
		}
		checkStoredWrite(t, s, tok.ID, true)
	})
}

func TestReplaceGrants(t *testing.T) {
	s := openTest(t)
	hash := testTokenHash(51)
	tok, err := s.CreateToken(tokenTestLabel, hash, testGrants(), tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	newGrants := []Grant{
		{Service: "health", PrincipalID: "60001019906", ActorID: "60001019906", Write: true},
	}
	at := tokenTestAt + 120
	row := &AuditRow{
		At:      at,
		Kind:    "admin",
		Agent:   "admin",
		Service: "health",
		Tool:    "edit-token",
		Outcome: "ok",
	}
	if err := s.ReplaceGrants(tok.ID, newGrants, at, row); err != nil {
		t.Fatalf("ReplaceGrants: %v", err)
	}

	got, err := s.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	if diff := grantDiff(got, newGrants); len(diff) > 0 {
		t.Errorf("GrantsOf after ReplaceGrants differs in %s", strings.Join(diff, ", "))
	}
	if n := auditRows(t, s); n != 1 {
		t.Fatalf("audit holds %d rows after ReplaceGrants with an audit row, want 1", n)
	}
	gotRow := lastAudit(t, s)
	wantRow := auditRow{
		ID: gotRow.ID, At: at, Kind: "admin", Agent: "admin",
		Service: "health", Tool: "edit-token", Outcome: "ok", FinishedAt: at,
	}
	if gotRow != wantRow {
		t.Errorf("the audit row after ReplaceGrants is %+v, want %+v", gotRow, wantRow)
	}

	tokens, err := s.ListTokens()
	if err != nil {
		t.Fatalf("ListTokens: %v", err)
	}
	if len(tokens) != 1 {
		t.Fatalf("ListTokens returned %d tokens after ReplaceGrants, want 1", len(tokens))
	}
	wantTok := Token{ID: tok.ID, Label: tokenTestLabel, CreatedAt: tokenTestAt}
	if diff := tokenDiff(tokens[0], wantTok); len(diff) > 0 {
		t.Errorf("the token changed in %s after ReplaceGrants", strings.Join(diff, ", "))
	}
	found, err := s.FindToken(hash)
	if err != nil {
		t.Fatalf("FindToken after ReplaceGrants: %v", err)
	}
	if diff := tokenDiff(found, wantTok); len(diff) > 0 {
		t.Errorf("FindToken after ReplaceGrants returned a token that differs in %s", strings.Join(diff, ", "))
	}
}

func TestReplaceGrantsEmpty(t *testing.T) {
	s := openTest(t)
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(52), testGrants(), tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if err := s.ReplaceGrants(tok.ID, nil, tokenTestAt+120, nil); err != nil {
		t.Fatalf("ReplaceGrants with no grants: %v", err)
	}
	got, err := s.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("GrantsOf returned %d grants after ReplaceGrants with no grants, want 0", len(got))
	}
	if _, err := s.FindToken(testTokenHash(52)); err != nil {
		t.Errorf("the token is no longer findable after ReplaceGrants with no grants: %v", err)
	}
}

func TestReplaceGrantsRevoked(t *testing.T) {
	s := openTest(t)
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(53), testGrants(), tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if err := s.RevokeToken(tok.ID, tokenTestAt+60, nil); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}

	newGrants := []Grant{{Service: "health", PrincipalID: "60001019906", ActorID: "60001019906", Write: true}}
	err = s.ReplaceGrants(tok.ID, newGrants, tokenTestAt+120,
		&AuditRow{At: tokenTestAt + 120, Kind: "admin", Agent: "admin", Tool: "edit-token", Outcome: "ok"})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("ReplaceGrants of a revoked token returned %v, want ErrNotFound", err)
	}
	if !s.Healthy() {
		t.Error("Healthy() is false after ReplaceGrants of a revoked token: that is the caller's fault")
	}
	got, err := s.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	if diff := grantDiff(got, testGrants()); len(diff) > 0 {
		t.Errorf("the grants of a revoked token changed in %s", strings.Join(diff, ", "))
	}
	if n := auditRows(t, s); n != 0 {
		t.Errorf("audit holds %d rows after a rejected ReplaceGrants, want 0", n)
	}
}

func TestReplaceGrantsUnknown(t *testing.T) {
	s := openTest(t)
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(54), testGrants(), tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	newGrants := []Grant{{Service: "health", PrincipalID: "60001019906", ActorID: "60001019906", Write: true}}
	err = s.ReplaceGrants(tok.ID+1000, newGrants, tokenTestAt+120,
		&AuditRow{At: tokenTestAt + 120, Kind: "admin", Agent: "admin", Tool: "edit-token", Outcome: "ok"})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("ReplaceGrants for an unknown token returned %v, want ErrNotFound", err)
	}
	if !s.Healthy() {
		t.Error("Healthy() is false after ReplaceGrants for an unknown token: that is the caller's fault")
	}
	if n := auditRows(t, s); n != 0 {
		t.Errorf("audit holds %d rows after a rejected ReplaceGrants, want 0", n)
	}
	got, err := s.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	if diff := grantDiff(got, testGrants()); len(diff) > 0 {
		t.Errorf("ReplaceGrants for an unknown token changed the existing token's grants in %s", strings.Join(diff, ", "))
	}
}

func TestReplaceGrantsAtomic(t *testing.T) {
	s := openTest(t)
	tok, err := s.CreateToken(tokenTestLabel, testTokenHash(55), testGrants(), tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	invalid := []Grant{
		{Service: "health", PrincipalID: "60001019906", ActorID: "39001010000", Write: true},
		{Service: "health", PrincipalID: "60001019906", ActorID: "39001010000", Write: false},
	}
	err = s.ReplaceGrants(tok.ID, invalid, tokenTestAt+120,
		&AuditRow{At: tokenTestAt + 120, Kind: "admin", Agent: "admin", Tool: "edit-token", Outcome: "ok"})
	if err == nil {
		t.Fatal("ReplaceGrants accepted a list with the same service, principal and actor twice")
	}
	if !s.Healthy() {
		t.Error("Healthy() is false after a rejected grant list: that is the caller's fault")
	}
	got, err := s.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	if diff := grantDiff(got, testGrants()); len(diff) > 0 {
		t.Errorf("a rejected ReplaceGrants changed the grants in %s", strings.Join(diff, ", "))
	}
	if n := auditRows(t, s); n != 0 {
		t.Errorf("audit holds %d rows after a rejected ReplaceGrants, want 0", n)
	}
}

// tokenDiff names the Token fields where got differs from want. It never prints
// the values: a label identifies an agent and an id finds it.
func tokenDiff(got, want Token) []string {
	var diff []string
	add := func(name string, differs bool) {
		if differs {
			diff = append(diff, name)
		}
	}
	add("ID", got.ID != want.ID)
	add("Label", got.Label != want.Label)
	add("CreatedAt", got.CreatedAt != want.CreatedAt)
	add("RevokedAt", got.RevokedAt != want.RevokedAt)
	add("MayLogin", got.MayLogin != want.MayLogin)
	return diff
}

// grantDiff names the Grant fields where got differs from want. Both lists are
// put in the store's own order first, so that the caller's insertion order does
// not matter. It never prints the values: principal and actor ids are personal
// codes.
func grantDiff(got, want []Grant) []string {
	if len(got) != len(want) {
		return []string{fmt.Sprintf("length %d, want %d", len(got), len(want))}
	}
	got = sortedGrants(got)
	want = sortedGrants(want)
	var diff []string
	for i := range want {
		add := func(name string, differs bool) {
			if differs {
				diff = append(diff, fmt.Sprintf("[%d].%s", i, name))
			}
		}
		add("Service", got[i].Service != want[i].Service)
		add("PrincipalID", got[i].PrincipalID != want[i].PrincipalID)
		add("ActorID", got[i].ActorID != want[i].ActorID)
		add("Write", got[i].Write != want[i].Write)
		for _, field := range toolsDiff(got[i].Tools, want[i].Tools) {
			diff = append(diff, fmt.Sprintf("[%d].Tools%s", i, field))
		}
	}
	return diff
}

// toolsDiff names the differences between two tool lists, treating nil (every
// tool) as different from an empty non-nil list. It never prints tool names.
func toolsDiff(got, want []ToolAccess) []string {
	if (got == nil) != (want == nil) {
		return []string{" (nil or not)"}
	}
	gotSorted := sortedTools(got)
	wantSorted := sortedTools(want)
	if len(gotSorted) != len(wantSorted) {
		return []string{fmt.Sprintf(" (length %d, want %d)", len(gotSorted), len(wantSorted))}
	}
	var diff []string
	for i := range wantSorted {
		if gotSorted[i].Name != wantSorted[i].Name {
			diff = append(diff, fmt.Sprintf(" (%d.Name)", i))
		}
		if gotSorted[i].Write != wantSorted[i].Write {
			diff = append(diff, fmt.Sprintf(" (%d.Write)", i))
		}
	}
	return diff
}

// sortedTools returns a copy of tools ordered by name, the order GrantsOf uses.
// A nil list stays nil.
func sortedTools(tools []ToolAccess) []ToolAccess {
	if tools == nil {
		return nil
	}
	sorted := append([]ToolAccess(nil), tools...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	return sorted
}

// sortedGrants returns a sorted copy of grants, in the order GrantsOf uses.
func sortedGrants(grants []Grant) []Grant {
	sorted := append([]Grant(nil), grants...)
	sort.Slice(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.Service != b.Service {
			return a.Service < b.Service
		}
		if a.PrincipalID != b.PrincipalID {
			return a.PrincipalID < b.PrincipalID
		}
		return a.ActorID < b.ActorID
	})
	return sorted
}

func TestInitAdminHashOnce(t *testing.T) {
	s := openTest(t)
	const (
		firstHash  = "first-stored-hash"
		secondHash = "second-stored-hash"
	)
	audit := &AuditRow{
		At:      tokenTestAt,
		Kind:    "admin",
		Agent:   "admin",
		Tool:    "set-password",
		Outcome: "ok",
	}

	inserted, err := s.InitAdminHash(firstHash, tokenTestAt, audit)
	if err != nil {
		t.Fatalf("InitAdminHash on an empty admin table returned an error: %v", err)
	}
	if !inserted {
		t.Error("the first InitAdminHash reported false, want true: the row was inserted")
	}
	gotHash, err := s.AdminHash()
	if err != nil {
		t.Fatalf("AdminHash after InitAdminHash returned an error: %v", err)
	}
	if gotHash != firstHash {
		t.Error("AdminHash does not return the hash that InitAdminHash stored")
	}
	if n := auditRows(t, s); n != 1 {
		t.Fatalf("the audit holds %d rows after the first InitAdminHash, want 1", n)
	}
	rows, err := s.AuditList(0, 10)
	if err != nil {
		t.Fatalf("AuditList returned an error: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("AuditList returned %d rows, want 1", len(rows))
	}
	row := rows[0]
	if row.Kind != "admin" {
		t.Errorf("the audit row's kind is not %q", "admin")
	}
	if row.Agent != "admin" {
		t.Errorf("the audit row's agent is not %q", "admin")
	}
	if row.Tool != "set-password" {
		t.Errorf("the audit row's tool is not %q", "set-password")
	}
	if row.Outcome != "ok" {
		t.Errorf("the audit row's outcome is not %q", "ok")
	}
	if row.At != tokenTestAt {
		t.Errorf("the audit row's at is %d, want %d", row.At, tokenTestAt)
	}

	// The second call changes nothing and writes no second audit row.
	inserted, err = s.InitAdminHash(secondHash, tokenTestAt+60, &AuditRow{
		At:      tokenTestAt + 60,
		Kind:    "admin",
		Agent:   "admin",
		Tool:    "set-password",
		Outcome: "ok",
	})
	if err != nil {
		t.Fatalf("the second InitAdminHash returned an error: %v", err)
	}
	if inserted {
		t.Error("the second InitAdminHash reported true, want false: a hash was already stored")
	}
	gotHash, err = s.AdminHash()
	if err != nil {
		t.Fatalf("AdminHash after the second InitAdminHash returned an error: %v", err)
	}
	if gotHash != firstHash {
		t.Error("the second InitAdminHash changed the stored hash")
	}
	if n := auditRows(t, s); n != 1 {
		t.Errorf("the audit holds %d rows after the second InitAdminHash, want still 1", n)
	}
}

// expectMayLogin asserts the token's MayLogin flag through ListTokens, the raw
// column and, when hash is given, FindToken. Failure messages never print
// labels, hashes or whole structs.
func expectMayLogin(t *testing.T, s *Store, id int64, hash []byte, want bool) {
	t.Helper()
	wantFlag := int64(0)
	if want {
		wantFlag = 1
	}
	var raw int64
	if err := queryOne(s, []any{&raw}, `SELECT may_login FROM tokens WHERE id = ?`, id); err != nil {
		t.Fatalf("reading may_login: %v", err)
	}
	if raw != wantFlag {
		t.Errorf("tokens.may_login is %d for token %d, want %d", raw, id, wantFlag)
	}
	tokens, err := s.ListTokens()
	if err != nil {
		t.Fatalf("ListTokens: %v", err)
	}
	seen := false
	for _, tok := range tokens {
		if tok.ID != id {
			continue
		}
		seen = true
		if tok.MayLogin != want {
			t.Errorf("ListTokens reports MayLogin %t for token %d, want %t", tok.MayLogin, id, want)
		}
	}
	if !seen {
		t.Fatalf("ListTokens did not return token %d", id)
	}
	if hash != nil {
		found, err := s.FindToken(hash)
		if err != nil {
			t.Fatalf("FindToken of token %d: %v", id, err)
		}
		if found.ID != id {
			t.Errorf("FindToken returned token %d, want %d", found.ID, id)
		}
		if found.MayLogin != want {
			t.Errorf("FindToken reports MayLogin %t for token %d, want %t", found.MayLogin, id, want)
		}
	}
}

// TestReplaceAccessRollback forces the audit insert and the grant validation
// to fail while changing MayLogin and the grants, and checks that neither the
// flag nor any grant row changes until one whole transaction succeeds.
func TestReplaceAccessRollback(t *testing.T) {
	s := openTest(t)
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")
	if err := s.SetServiceEnabled("health", true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}

	hash := testTokenHash(80)
	initial := []Grant{
		{
			Service: "health", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode,
			Tools: []ToolAccess{{Name: "appointments"}},
		},
		{Service: "health", PrincipalID: identityOwnerCode, ActorID: identityChildCode},
	}
	tok, err := s.CreateTokenWithAccess("agent-laptop", hash,
		Access{Grants: initial, MayLogin: true}, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateTokenWithAccess: %v", err)
	}
	if tok.ID <= 0 {
		t.Fatalf("CreateTokenWithAccess returned non-positive id %d", tok.ID)
	}
	if !tok.MayLogin {
		t.Fatal("CreateTokenWithAccess returned MayLogin false, want the value that was stored")
	}
	expectMayLogin(t, s, tok.ID, hash, true)

	replacement := Access{
		Grants: []Grant{{
			Service: "health", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode, Write: true,
			Tools: []ToolAccess{{Name: "prescriptions", Write: true}},
		}},
		MayLogin: false,
	}
	at := tokenTestAt + 120
	audit := &AuditRow{At: at, Kind: "admin", Agent: "admin", Service: "health", Tool: "edit-token", Outcome: "ok"}

	if err := execRaw(s, `CREATE TEMP TRIGGER access_audit_fail BEFORE INSERT ON audit BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
		t.Fatalf("installing the failing audit trigger: %v", err)
	}
	err = s.ReplaceAccess(tok.ID, replacement, at, audit)
	if err == nil {
		t.Fatal("ReplaceAccess returned nil while the audit insert failed")
	}
	if err := execRaw(s, `DROP TRIGGER access_audit_fail`); err != nil {
		t.Fatalf("dropping the failing audit trigger: %v", err)
	}
	expectMayLogin(t, s, tok.ID, hash, true)
	expectGrants(t, s, tok.ID, "after audit rollback", initial)
	expectGrantCounts(t, "after audit rollback", readGrantCounts(t, s, tok.ID), grantCounts{grants: 2, grantTools: 1})
	if n := auditRows(t, s); n != 0 {
		t.Errorf("audit holds %d rows after a rolled back ReplaceAccess, want 0", n)
	}

	// A rejected grant list leaves the flag alone as well.
	invalid := Access{
		Grants:   []Grant{{Service: "health", PrincipalID: identityOwnerCode, ActorID: ""}},
		MayLogin: false,
	}
	if err := s.ReplaceAccess(tok.ID, invalid, at, nil); err == nil {
		t.Fatal("ReplaceAccess accepted a grant without an actor id")
	}
	expectMayLogin(t, s, tok.ID, hash, true)
	expectGrants(t, s, tok.ID, "after rejected grants", initial)

	// An unknown token id is ErrNotFound and writes nothing.
	err = s.ReplaceAccess(tok.ID+1000, replacement, at, audit)
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("ReplaceAccess for an unknown token returned %v, want ErrNotFound", err)
	}
	if n := auditRows(t, s); n != 0 {
		t.Errorf("audit holds %d rows after a rejected ReplaceAccess, want 0", n)
	}

	// One successful call replaces the grants, flips the flag and writes the
	// audit row together.
	if err := s.ReplaceAccess(tok.ID, replacement, at, audit); err != nil {
		t.Fatalf("ReplaceAccess: %v", err)
	}
	expectMayLogin(t, s, tok.ID, hash, false)
	expectGrants(t, s, tok.ID, "after ReplaceAccess", replacement.Grants)
	expectGrantCounts(t, "after ReplaceAccess", readGrantCounts(t, s, tok.ID), grantCounts{grants: 1, grantTools: 1})
	if n := auditRows(t, s); n != 1 {
		t.Fatalf("audit holds %d rows after ReplaceAccess with an audit row, want 1", n)
	}
	gotRow := lastAudit(t, s)
	wantRow := auditRow{
		ID: gotRow.ID, At: at, Kind: "admin", Agent: "admin",
		Service: "health", Tool: "edit-token", Outcome: "ok", FinishedAt: at,
	}
	if gotRow != wantRow {
		t.Errorf("the audit row after ReplaceAccess is %+v, want %+v", gotRow, wantRow)
	}
}

// TestRevokedMayLogin checks the CanLogin predicate against revocation, flag
// removal, a stale stored principal and a disabled service, and also covers
// child-only grants, the registry principal source and invalid arguments.
func TestRevokedMayLogin(t *testing.T) {
	// childOnlyGrants grants only a represented child, never the principal's
	// own actor: a login of the principal still needs no self grant.
	childOnlyGrants := func() []Grant {
		return []Grant{{Service: "health", PrincipalID: identityOwnerCode, ActorID: identityChildCode}}
	}
	seedHealth := func(t *testing.T) (*Store, Token, []byte) {
		t.Helper()
		s := openTest(t)
		seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")
		if err := s.SetServiceEnabled("health", true, nil); err != nil {
			t.Fatalf("SetServiceEnabled: %v", err)
		}
		hash := testTokenHash(81)
		tok, err := s.CreateTokenWithAccess("agent-laptop", hash,
			Access{Grants: childOnlyGrants(), MayLogin: true}, tokenTestAt, nil)
		if err != nil {
			t.Fatalf("CreateTokenWithAccess: %v", err)
		}
		return s, tok, hash
	}
	expectCanLogin := func(t *testing.T, s *Store, tokenID int64, service, principal string, want bool) {
		t.Helper()
		got, err := s.CanLogin(tokenID, service, principal)
		if err != nil {
			t.Fatalf("CanLogin returned an error: %v", err)
		}
		if got != want {
			t.Errorf("CanLogin returned %t, want %t", got, want)
		}
	}

	t.Run("child-only grant allows login", func(t *testing.T) {
		s, tok, _ := seedHealth(t)
		expectCanLogin(t, s, tok.ID, "health", identityOwnerCode, true)
		// A grant for another principal or another service does not match.
		expectCanLogin(t, s, tok.ID, "health", identityOtherCode, false)
		expectCanLogin(t, s, tok.ID, "eesti", identityOwnerCode, false)
	})

	t.Run("revocation", func(t *testing.T) {
		s, tok, hash := seedHealth(t)
		expectCanLogin(t, s, tok.ID, "health", identityOwnerCode, true)
		if err := s.RevokeToken(tok.ID, tokenTestAt+60, nil); err != nil {
			t.Fatalf("RevokeToken: %v", err)
		}
		expectMayLogin(t, s, tok.ID, nil, true)
		if _, err := s.FindToken(hash); !errors.Is(err, ErrNotFound) {
			t.Errorf("FindToken of the revoked token returned %v, want ErrNotFound", err)
		}
		expectCanLogin(t, s, tok.ID, "health", identityOwnerCode, false)
		// An unknown token id cannot log in either.
		expectCanLogin(t, s, tok.ID+1000, "health", identityOwnerCode, false)
	})

	t.Run("flag removal", func(t *testing.T) {
		s, tok, hash := seedHealth(t)
		if err := s.ReplaceAccess(tok.ID, Access{Grants: childOnlyGrants(), MayLogin: false}, tokenTestAt+60, nil); err != nil {
			t.Fatalf("ReplaceAccess to clear MayLogin: %v", err)
		}
		expectMayLogin(t, s, tok.ID, hash, false)
		expectCanLogin(t, s, tok.ID, "health", identityOwnerCode, false)
		// The flag alone is not enough: without any grant there is no login.
		if err := s.ReplaceAccess(tok.ID, Access{Grants: nil, MayLogin: true}, tokenTestAt+120, nil); err != nil {
			t.Fatalf("ReplaceAccess to clear grants: %v", err)
		}
		expectCanLogin(t, s, tok.ID, "health", identityOwnerCode, false)
	})

	t.Run("stale owner", func(t *testing.T) {
		s, tok, hash := seedHealth(t)
		expectCanLogin(t, s, tok.ID, "health", identityOwnerCode, true)
		// A new verified login for another person replaces the stored principal.
		seedPrincipal(t, s, "health", identityOtherCode, "Other Person", 200, "")
		expectCanLogin(t, s, tok.ID, "health", identityOwnerCode, false)
		expectCanLogin(t, s, tok.ID, "health", identityOtherCode, false)
		// A grant bound to the new principal works; the old grant stays stale.
		if err := s.ReplaceAccess(tok.ID, Access{
			Grants:   []Grant{{Service: "health", PrincipalID: identityOtherCode, ActorID: identityOtherCode}},
			MayLogin: true,
		}, tokenTestAt+120, nil); err != nil {
			t.Fatalf("ReplaceAccess for the new principal: %v", err)
		}
		expectMayLogin(t, s, tok.ID, hash, true)
		expectCanLogin(t, s, tok.ID, "health", identityOtherCode, true)
		expectCanLogin(t, s, tok.ID, "health", identityOwnerCode, false)
	})

	t.Run("disabled service", func(t *testing.T) {
		s, tok, _ := seedHealth(t)
		expectCanLogin(t, s, tok.ID, "health", identityOwnerCode, true)
		if err := s.SetServiceEnabled("health", false, nil); err != nil {
			t.Fatalf("SetServiceEnabled false: %v", err)
		}
		expectCanLogin(t, s, tok.ID, "health", identityOwnerCode, false)
		if err := s.SetServiceEnabled("health", true, nil); err != nil {
			t.Fatalf("SetServiceEnabled true: %v", err)
		}
		expectCanLogin(t, s, tok.ID, "health", identityOwnerCode, true)
	})

	t.Run("known matching principal", func(t *testing.T) {
		s := openUnlockedTest(t)
		if err := s.SetServiceEnabled("eesti", true, nil); err != nil {
			t.Fatalf("SetServiceEnabled: %v", err)
		}
		// A stored principal without a verified registry principal source is
		// not a known matching principal yet.
		if err := s.SaveLogin(Principal{ID: identityFinesCode, Name: "Unverified"}, Session{
			Service: "eesti", UserAgent: "test", Cookies: testCookies(),
			ExpiresAt: 1000, RefreshedAt: 900, CreatedAt: 800,
		}); err != nil {
			t.Fatalf("SaveLogin without LoginPerson: %v", err)
		}
		tok, err := s.CreateTokenWithAccess("agent-laptop", testTokenHash(82), Access{
			Grants:   []Grant{{Service: "eesti", PrincipalID: identityFinesCode, ActorID: identityFinesCode}},
			MayLogin: true,
		}, tokenTestAt, nil)
		if err != nil {
			t.Fatalf("CreateTokenWithAccess: %v", err)
		}
		expectCanLogin(t, s, tok.ID, "eesti", identityFinesCode, false)
		// Once a verified login records the principal source, the same token
		// may start a login.
		if err := s.SaveLogin(Principal{ID: identityFinesCode, Name: "Verified"}, Session{
			Service: "eesti", UserAgent: "test", Cookies: testCookies(),
			ExpiresAt: 1000, RefreshedAt: 900, CreatedAt: 800, LoginPerson: true,
		}); err != nil {
			t.Fatalf("SaveLogin with LoginPerson: %v", err)
		}
		expectCanLogin(t, s, tok.ID, "eesti", identityFinesCode, true)
	})

	t.Run("service without principal", func(t *testing.T) {
		s := openTest(t)
		if err := s.SetServiceEnabled("health", true, nil); err != nil {
			t.Fatalf("SetServiceEnabled: %v", err)
		}
		tok, err := s.CreateTokenWithAccess("agent-laptop", testTokenHash(83),
			Access{Grants: childOnlyGrants(), MayLogin: true}, tokenTestAt, nil)
		if err != nil {
			t.Fatalf("CreateTokenWithAccess: %v", err)
		}
		expectCanLogin(t, s, tok.ID, "health", identityOwnerCode, false)
	})

	t.Run("invalid arguments", func(t *testing.T) {
		s, tok, _ := seedHealth(t)
		if _, err := s.CanLogin(0, "health", identityOwnerCode); err == nil {
			t.Error("CanLogin accepted a zero token id")
		}
		if _, err := s.CanLogin(tok.ID, "", identityOwnerCode); err == nil {
			t.Error("CanLogin accepted an empty service")
		}
		if _, err := s.CanLogin(tok.ID, "health", ""); err == nil {
			t.Error("CanLogin accepted an empty principal")
		}
		if !s.Healthy() {
			t.Error("Healthy() is false after rejected CanLogin arguments: that is the caller's fault")
		}
	})
}

// TestGrantWrapperPreservesFlag checks that the legacy CreateToken path still
// defaults MayLogin off, that ReplaceGrants preserves the flag while replacing
// the grants, and that E13 tool and write limits survive both wrappers.
func TestGrantWrapperPreservesFlag(t *testing.T) {
	s := openTest(t)
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", 100, "")
	if err := s.SetServiceEnabled("health", true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}

	writing := []Grant{{
		Service: "health", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode, Write: true,
	}}
	legacyHash := testTokenHash(90)
	legacy, err := s.CreateToken("legacy-agent", legacyHash, writing, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if legacy.MayLogin {
		t.Error("CreateToken returned MayLogin true, want the default off even with a writing grant")
	}
	expectMayLogin(t, s, legacy.ID, legacyHash, false)

	hash := testTokenHash(91)
	initial := []Grant{
		{
			Service: "health", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode,
			Tools: []ToolAccess{{Name: "appointments"}, {Name: "prescriptions", Write: true}},
		},
		{Service: "health", PrincipalID: identityOwnerCode, ActorID: identityChildCode},
	}
	tok, err := s.CreateTokenWithAccess("login-agent", hash,
		Access{Grants: initial, MayLogin: true}, tokenTestAt, nil)
	if err != nil {
		t.Fatalf("CreateTokenWithAccess: %v", err)
	}
	if !tok.MayLogin {
		t.Fatal("CreateTokenWithAccess returned MayLogin false, want true")
	}
	expectMayLogin(t, s, tok.ID, hash, true)

	next := []Grant{
		{
			Service: "health", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode,
			Tools: []ToolAccess{{Name: "appointments"}, {Name: "vaccinations", Write: true}},
		},
		{Service: "eesti", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode},
	}
	if err := s.ReplaceGrants(tok.ID, next, tokenTestAt+60, nil); err != nil {
		t.Fatalf("ReplaceGrants: %v", err)
	}
	expectMayLogin(t, s, tok.ID, hash, true)
	want := []Grant{
		{Service: "eesti", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode},
		{
			Service: "health", PrincipalID: identityOwnerCode, ActorID: identityOwnerCode, Write: true,
			Tools: []ToolAccess{{Name: "appointments"}, {Name: "vaccinations", Write: true}},
		},
	}
	got, err := s.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	if diff := grantDiff(got, want); len(diff) > 0 {
		t.Errorf("GrantsOf after ReplaceGrants differs in %s", strings.Join(diff, ", "))
	}
	expectGrantCounts(t, "after ReplaceGrants", readGrantCounts(t, s, tok.ID),
		grantCounts{grants: 2, grantTools: 2})

	// The legacy token stays off across the wrapper edit, even with a write
	// grant: permission is never inferred from Write.
	if err := s.ReplaceGrants(legacy.ID, writing, tokenTestAt+120, nil); err != nil {
		t.Fatalf("ReplaceGrants on the legacy token: %v", err)
	}
	expectMayLogin(t, s, legacy.ID, legacyHash, false)
}

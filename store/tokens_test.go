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
	}
	return diff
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

package store

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"sort"
)

// Token is one agent token as the store knows it: the label, the hash and the
// times. The token string itself never reaches this package.
type Token struct {
	ID        int64
	Label     string
	CreatedAt int64
	RevokedAt int64 // 0 while valid
	MayLogin  bool
}

// Access is one token's complete permission state: its grants and the
// MayLogin flag. Both are written in one transaction.
type Access struct {
	Grants   []Grant
	MayLogin bool
}

// ToolAccess is one tool of a grant's tool list, with the write permission of
// that tool.
type ToolAccess struct {
	Name  string
	Write bool
}

// Grant is one (service, principal, actor) triple a token may use, with the
// write permission of that triple and, optionally, the tools it is limited to.
// For a limited grant Write is stored as whether any tool in Tools writes.
type Grant struct {
	Service     string
	PrincipalID string
	ActorID     string
	Write       bool
	Tools       []ToolAccess // nil: every tool

	// Selector is empty for a legacy exact triple. Otherwise it is one of
	// GrantSelf, GrantPerson or GrantAllRepresented and the rule lives in
	// grant_rules instead of grants.
	Selector string
	// PersonID is the registry reference of a GrantPerson rule only.
	PersonID int64
	// OwnerID is the registry reference pinning the verified owner. It is zero
	// only until the first human owner enrollment binds it.
	OwnerID int64
}

// ReplaceGrants replaces every grant of a token with grants and writes the
// audit row, all in one transaction. The token's MayLogin flag is preserved.
// A token that does not exist or is revoked is ErrNotFound and changes nothing.
func (s *Store) ReplaceGrants(tokenID int64, grants []Grant, at int64, audit *AuditRow) error {
	return s.replaceAccess(tokenID, grants, nil, at, audit)
}

// replaceAccess is the shared transaction of ReplaceGrants and ReplaceAccess.
// mayLogin nil preserves the stored flag; a non-nil value sets it explicitly.
func (s *Store) replaceAccess(tokenID int64, grants []Grant, mayLogin *bool, at int64, audit *AuditRow) error {
	if tokenID <= 0 {
		return userError(errors.New("token id is invalid"))
	}
	return s.write(func(tx *sql.Tx) error {
		var n int64
		if err := tx.QueryRow(
			`SELECT count(*) FROM tokens WHERE id = ? AND revoked_at IS NULL`, tokenID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return userError(ErrNotFound)
		}
		pins, err := readRulePins(tx, tokenID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM grants WHERE token_id = ?`, tokenID); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM grant_rules WHERE token_id = ?`, tokenID); err != nil {
			return err
		}
		if err := insertGrants(tx, tokenID, grants, pins); err != nil {
			return err
		}
		if mayLogin != nil {
			flag := 0
			if *mayLogin {
				flag = 1
			}
			if _, err := tx.Exec(`UPDATE tokens SET may_login = ? WHERE id = ?`, flag, tokenID); err != nil {
				return err
			}
		}
		return insertAudit(tx, audit)
	})
}

// CreateToken inserts the token, its grants and the audit row in one
// transaction and returns the token with its id. MayLogin defaults off.
func (s *Store) CreateToken(label string, hash []byte, grants []Grant, at int64, audit *AuditRow) (Token, error) {
	return s.CreateTokenWithAccess(label, hash, Access{Grants: grants}, at, audit)
}

// CreateTokenWithAccess inserts the token with its MayLogin flag, its grants,
// their tool rows and the supplied audit row in one transaction and returns the
// token with its id. A malformed or already used hash and a label that is
// already in use are the caller's fault, not the database's.
func (s *Store) CreateTokenWithAccess(label string, hash []byte, a Access, at int64, audit *AuditRow) (Token, error) {
	token := Token{Label: label, CreatedAt: at, MayLogin: a.MayLogin}
	err := s.write(func(tx *sql.Tx) error {
		if err := validateTokenHash(tx, hash); err != nil {
			return err
		}
		if err := validateTokenLabel(tx, label); err != nil {
			return err
		}
		id, err := insertToken(tx, label, hash, at, a.MayLogin)
		if err != nil {
			return err
		}
		token.ID = id
		if err := insertGrants(tx, id, a.Grants, nil); err != nil {
			return err
		}
		return insertAudit(tx, audit)
	})
	if err != nil {
		return Token{}, err
	}
	return token, nil
}

// ReplaceAccess replaces the grants of one token and sets its MayLogin flag,
// writing the supplied audit row in the same transaction. A token that does
// not exist or is revoked is ErrNotFound and changes nothing.
func (s *Store) ReplaceAccess(id int64, a Access, at int64, audit *AuditRow) error {
	return s.replaceAccess(id, a.Grants, &a.MayLogin, at, audit)
}

// CanLogin reports whether the token may start a login for the stored
// principal of service. It requires a live token with MayLogin set, an enabled
// service, a current nonempty stored principal matching principal with a
// verified registry principal source, and at least one effective grant bound
// to that principal (a child-only grant suffices). It never writes anything.
func (s *Store) CanLogin(id int64, service, principal string) (bool, error) {
	return s.canLoginWithFlag(id, service, principal, true)
}

// CanCardLogin reports whether the token holds a normal grant on the stored
// principal of service for an assistant card login. It needs no MayLogin flag
// and shares every other condition of CanLogin. It never writes anything.
func (s *Store) CanCardLogin(id int64, service, principal string) (bool, error) {
	return s.canLoginWithFlag(id, service, principal, false)
}

// canLoginWithFlag runs the shared login authorization predicate with or
// without the token's MayLogin flag.
func (s *Store) canLoginWithFlag(id int64, service, principal string, needMayLogin bool) (bool, error) {
	if id <= 0 {
		return false, userError(errors.New("token id is invalid"))
	}
	if service == "" {
		return false, userError(errors.New("login check has no service"))
	}
	if principal == "" {
		return false, userError(errors.New("login check has no principal"))
	}
	allowed := false
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.readLocked(func(tx *sql.Tx) error {
		var err error
		if needMayLogin {
			allowed, err = canLoginTx(tx, id, service, principal, s.suppressed)
		} else {
			allowed, err = canCardLoginTx(tx, id, service, principal, s.suppressed)
		}
		return err
	})
	if err != nil {
		return false, err
	}
	return allowed, nil
}

// canLoginTx is the transaction-local login authorization predicate shared by
// CanLogin and the guarded agent login save. It requires a live token with
// MayLogin set, an enabled service, the current nonempty stored principal
// matching principal with a verified registry principal source, and at least
// one effective grant bound to that principal (a child-only grant suffices).
func canLoginTx(tx *sql.Tx, id int64, service, principal string, suppressed map[string]bool) (bool, error) {
	var mayLogin int64
	err := tx.QueryRow(
		`SELECT may_login FROM tokens WHERE id = ? AND revoked_at IS NULL`, id).Scan(&mayLogin)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if mayLogin == 0 {
		return false, nil
	}
	return cardLoginAllowedTx(tx, id, service, principal, suppressed)
}

// canCardLoginTx is the transaction-local assistant card login authorization
// predicate: the same as canLoginTx without the MayLogin requirement.
func canCardLoginTx(tx *sql.Tx, id int64, service, principal string, suppressed map[string]bool) (bool, error) {
	var live int64
	err := tx.QueryRow(
		`SELECT 1 FROM tokens WHERE id = ? AND revoked_at IS NULL`, id).Scan(&live)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return cardLoginAllowedTx(tx, id, service, principal, suppressed)
}

// cardLoginAllowedTx checks the shared part of the login authorization: an
// enabled service, the stored principal, its verified registry source and one
// effective grant bound to that principal.
func cardLoginAllowedTx(tx *sql.Tx, id int64, service, principal string, suppressed map[string]bool) (bool, error) {
	var enabled int64
	err := tx.QueryRow(`SELECT enabled FROM services WHERE name = ?`, service).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if enabled == 0 {
		return false, nil
	}
	var stored string
	err = tx.QueryRow(`SELECT id FROM principals WHERE service = ?`, service).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if stored == "" || stored != principal {
		return false, nil
	}
	if _, err := loginPersonTx(tx, service, principal); err != nil {
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	grants, err := effectiveGrantsTx(tx, id, suppressed)
	if err != nil {
		return false, err
	}
	for _, g := range grants {
		if g.Service == service && g.PrincipalID == principal {
			return true, nil
		}
	}
	return false, nil
}

// validateTokenHash checks the hash before it is inserted. Both violations are
// the caller's fault: left to the insert, SQLite's NOT NULL and UNIQUE
// constraints would report them as storage failures and clear the healthy flag.
// The hash itself is never put in the message.
func validateTokenHash(tx *sql.Tx, hash []byte) error {
	if len(hash) != sha256.Size {
		return userError(fmt.Errorf("token hash is %d bytes, want %d", len(hash), sha256.Size))
	}
	var n int64
	if err := tx.QueryRow(`SELECT count(*) FROM tokens WHERE hash = ?`, hash).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return userError(errors.New("token hash is already used"))
	}
	return nil
}

// validateTokenLabel turns SQLite's unique constraint on the label into the
// message the caller gets, for the same reason as validateTokenHash.
func validateTokenLabel(tx *sql.Tx, label string) error {
	var n int64
	if err := tx.QueryRow(`SELECT count(*) FROM tokens WHERE label = ?`, label).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return userError(fmt.Errorf("label already used: %q", label))
	}
	return nil
}

// insertToken writes the token row with its MayLogin flag and reports its id.
func insertToken(tx *sql.Tx, label string, hash []byte, at int64, mayLogin bool) (int64, error) {
	flag := 0
	if mayLogin {
		flag = 1
	}
	res, err := tx.Exec(
		`INSERT INTO tokens(label, hash, created_at, may_login) VALUES(?, ?, ?, ?)`, label, hash, at, flag)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// maxToolNameLen is the longest tool name a grant may be limited to.
const maxToolNameLen = 80

// insertGrants writes the legacy exact triples and the selector rules of one
// token with their tool lists. previous holds the owner pins of the token's
// rules before an edit (nil on create), so that a bound owner is preserved.
// A repeated triple or rule key would collide on a primary key and read as a
// storage failure, so every shape, duplicate and reference is rejected as the
// caller's fault before anything is written.
func insertGrants(tx *sql.Tx, tokenID int64, grants []Grant, previous map[ruleKey]int64) error {
	rules, err := validateGrantList(tx, grants)
	if err != nil {
		return err
	}
	owners := make([]int64, len(rules))
	for i, g := range rules {
		owner, err := resolveRuleOwner(tx, g, previous)
		if err != nil {
			return err
		}
		owners[i] = owner
	}
	if err := insertExactGrants(tx, tokenID, grants); err != nil {
		return err
	}
	return insertGrantRules(tx, tokenID, rules, owners)
}

// validateGrantList checks every grant of one list and returns the selector
// rules in their original order. A repeated exact triple or rule key is a
// caller error, not a primary-key failure.
func validateGrantList(tx *sql.Tx, grants []Grant) ([]Grant, error) {
	type triple struct{ service, principalID, actorID string }
	seenLegacy := make(map[triple]bool, len(grants))
	seenRules := make(map[ruleKey]bool, len(grants))
	var rules []Grant
	for _, g := range grants {
		if err := validateGrantShape(tx, g); err != nil {
			return nil, err
		}
		if g.Selector == "" {
			key := triple{g.Service, g.PrincipalID, g.ActorID}
			if seenLegacy[key] {
				return nil, userError(errors.New("the grant list contains the same service, principal and actor twice"))
			}
			seenLegacy[key] = true
			continue
		}
		key := ruleKeyFor(g)
		if seenRules[key] {
			return nil, userError(errors.New("the grant list contains the same rule twice"))
		}
		seenRules[key] = true
		rules = append(rules, g)
	}
	return rules, nil
}

// insertExactGrants writes the legacy exact triples of a validated list.
func insertExactGrants(tx *sql.Tx, tokenID int64, grants []Grant) error {
	for _, g := range grants {
		if g.Selector != "" {
			continue
		}
		write := 0
		if grantWrites(g) {
			write = 1
		}
		limited := 0
		if g.Tools != nil {
			limited = 1
		}
		if _, err := tx.Exec(
			`INSERT INTO grants(token_id, service, principal_id, actor_id, write, limited) VALUES(?, ?, ?, ?, ?, ?)`,
			tokenID, g.Service, g.PrincipalID, g.ActorID, write, limited); err != nil {
			return err
		}
		for _, tool := range g.Tools {
			toolWrite := 0
			if tool.Write {
				toolWrite = 1
			}
			if _, err := tx.Exec(
				`INSERT INTO grant_tools(token_id, service, principal_id, actor_id, tool, write) VALUES(?, ?, ?, ?, ?, ?)`,
				tokenID, g.Service, g.PrincipalID, g.ActorID, tool.Name, toolWrite); err != nil {
				return err
			}
		}
	}
	return nil
}

// grantWrites reports the write flag stored on a grant: the caller's Write for
// a grant without a tool list, and for a limited grant whether any of its tools
// may write.
func grantWrites(g Grant) bool {
	if g.Tools == nil {
		return g.Write
	}
	for _, tool := range g.Tools {
		if tool.Write {
			return true
		}
	}
	return false
}

// validateGrantTools rejects a tool list the store cannot keep: a non-nil
// empty list, an empty or repeated name, or a name over maxToolNameLen bytes.
func validateGrantTools(tools []ToolAccess) error {
	if tools == nil {
		return nil
	}
	if len(tools) == 0 {
		return userError(errors.New("a grant's tool list is empty; leave it nil for every tool"))
	}
	seen := make(map[string]bool, len(tools))
	for _, tool := range tools {
		if tool.Name == "" {
			return userError(errors.New("a grant's tool list contains an empty tool name"))
		}
		if len(tool.Name) > maxToolNameLen {
			return userError(fmt.Errorf("a tool name is longer than %d bytes", maxToolNameLen))
		}
		if seen[tool.Name] {
			return userError(errors.New("a grant's tool list contains the same tool twice"))
		}
		seen[tool.Name] = true
	}
	return nil
}

// ListTokens returns every token, revoked ones included, newest first.
func (s *Store) ListTokens() ([]Token, error) {
	var tokens []Token
	err := s.read(func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT id, label, created_at, revoked_at, may_login FROM tokens ORDER BY created_at DESC, id DESC`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			tok, err := scanToken(rows.Scan)
			if err != nil {
				return err
			}
			tokens = append(tokens, tok)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return tokens, nil
}

// GrantsOf returns the grants of one token, ordered by service, principal and
// actor, each with its tool list sorted by name (nil when the grant is not
// limited). A token id with no grants has an empty list.
func (s *Store) GrantsOf(tokenID int64) ([]Grant, error) {
	var grants []Grant
	err := s.read(func(tx *sql.Tx) error {
		var err error
		grants, err = scanGrants(tx, tokenID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return grants, nil
}

// scanGrants reads the exact triples and selector rules of one token with
// their tool lists. A grant with no tool list has Tools nil (every tool); a
// limited grant has a non-nil list sorted by tool name. Selector rules are
// returned as stored, without expansion.
func scanGrants(tx *sql.Tx, tokenID int64) ([]Grant, error) {
	grants, err := scanExactGrants(tx, tokenID)
	if err != nil {
		return nil, err
	}
	rules, err := scanGrantRules(tx, tokenID)
	if err != nil {
		return nil, err
	}
	grants = append(grants, rules...)
	sort.SliceStable(grants, func(i, j int) bool { return grantLess(grants[i], grants[j]) })
	return grants, nil
}

// scanExactGrants reads the legacy exact triples of one token and their tool
// lists in one query.
func scanExactGrants(tx *sql.Tx, tokenID int64) ([]Grant, error) {
	rows, err := tx.Query(
		`SELECT g.service, g.principal_id, g.actor_id, g.write, g.limited, t.tool, t.write
		 FROM grants g
		 LEFT JOIN grant_tools t ON g.limited = 1 AND t.token_id = g.token_id AND t.service = g.service
		   AND t.principal_id = g.principal_id AND t.actor_id = g.actor_id
		 WHERE g.token_id = ?
		 ORDER BY g.service, g.principal_id, g.actor_id, t.tool`, tokenID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var grants []Grant
	for rows.Next() {
		var service, principalID, actorID string
		var write, limited int64
		var tool sql.NullString
		var toolWrite sql.NullInt64
		if err := rows.Scan(&service, &principalID, &actorID, &write, &limited, &tool, &toolWrite); err != nil {
			return nil, err
		}
		if len(grants) == 0 || !sameGrant(grants[len(grants)-1], service, principalID, actorID) {
			g := Grant{
				Service: service, PrincipalID: principalID, ActorID: actorID,
				Write: write != 0,
			}
			if limited != 0 {
				g.Tools = make([]ToolAccess, 0)
			}
			grants = append(grants, g)
		}
		if !tool.Valid {
			continue
		}
		last := &grants[len(grants)-1]
		last.Tools = append(last.Tools, ToolAccess{Name: tool.String, Write: toolWrite.Int64 != 0})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return grants, nil
}

// grantLess orders grants as GrantsOf returns them: by service, then principal
// and actor (empty for selector rules), then selector, person and owner.
func grantLess(a, b Grant) bool {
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
}

// sameGrant reports whether a grant row belongs to g.
func sameGrant(g Grant, service, principalID, actorID string) bool {
	return g.Service == service && g.PrincipalID == principalID && g.ActorID == actorID
}

// RevokeToken sets revoked_at on a valid token, with its audit row in the same
// transaction. Revoking a revoked token is not an error and writes its own
// audit row; an id that does not exist is ErrNotFound and writes nothing.
func (s *Store) RevokeToken(id int64, at int64, audit *AuditRow) error {
	return s.write(func(tx *sql.Tx) error {
		var n int64
		if err := tx.QueryRow(`SELECT count(*) FROM tokens WHERE id = ?`, id).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return userError(ErrNotFound)
		}
		if _, err := tx.Exec(
			`UPDATE tokens SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, at, id); err != nil {
			return err
		}
		return insertAudit(tx, audit)
	})
}

// FindToken returns the token with this hash if it exists and is not revoked.
func (s *Store) FindToken(hash []byte) (Token, error) {
	var tok Token
	err := s.read(func(tx *sql.Tx) error {
		var scanErr error
		tok, scanErr = scanToken(tx.QueryRow(
			`SELECT id, label, created_at, revoked_at, may_login FROM tokens WHERE hash = ? AND revoked_at IS NULL`,
			hash).Scan)
		return scanErr
	})
	if err != nil {
		return Token{}, err
	}
	return tok, nil
}

// scanToken decodes one token row. revoked_at is NULL while the token is
// valid and is reported as 0.
func scanToken(scan func(dest ...any) error) (Token, error) {
	var tok Token
	var revokedAt sql.NullInt64
	var mayLogin int64
	if err := scan(&tok.ID, &tok.Label, &tok.CreatedAt, &revokedAt, &mayLogin); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Token{}, ErrNotFound
		}
		return Token{}, err
	}
	if revokedAt.Valid {
		tok.RevokedAt = revokedAt.Int64
	}
	tok.MayLogin = mayLogin != 0
	return tok, nil
}

// AdminHash returns the stored administrative password hash.
func (s *Store) AdminHash() (string, error) {
	var hash string
	err := s.read(func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT password_hash FROM admin WHERE id = 1`).Scan(&hash)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return hash, nil
}

// SetAdminHash stores the administrative password hash, with its audit row in
// the same transaction.
func (s *Store) SetAdminHash(hash string, at int64, audit *AuditRow) error {
	return s.write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(
			`INSERT INTO admin(id, password_hash, updated_at) VALUES(1, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET password_hash = excluded.password_hash, updated_at = excluded.updated_at`,
			hash, at); err != nil {
			return err
		}
		return insertAudit(tx, audit)
	})
}

// InitAdminHash stores the administrative password hash only if no admin row
// exists yet, with its audit row in the same transaction. It reports whether
// the row was inserted: a false with a nil error means somebody stored a hash
// first and nothing was changed or audited.
func (s *Store) InitAdminHash(hash string, at int64, audit *AuditRow) (bool, error) {
	inserted := false
	err := s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec(
			`INSERT INTO admin(id, password_hash, updated_at) VALUES(1, ?, ?)
			 ON CONFLICT(id) DO NOTHING`,
			hash, at)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		inserted = true
		return insertAudit(tx, audit)
	})
	if err != nil {
		return false, err
	}
	return inserted, nil
}

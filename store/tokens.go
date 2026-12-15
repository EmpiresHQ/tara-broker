package store

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
)

// Token is one agent token as the store knows it: the label, the hash and the
// times. The token string itself never reaches this package.
type Token struct {
	ID        int64
	Label     string
	CreatedAt int64
	RevokedAt int64 // 0 while valid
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
}

// ReplaceGrants replaces every grant of a token with grants and writes the
// audit row, all in one transaction. A token that does not exist or is revoked
// is ErrNotFound and changes nothing.
func (s *Store) ReplaceGrants(tokenID int64, grants []Grant, at int64, audit *AuditRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.writeLocked(func(tx *sql.Tx) error {
		var n int64
		if err := tx.QueryRow(
			`SELECT count(*) FROM tokens WHERE id = ? AND revoked_at IS NULL`, tokenID).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return userError(ErrNotFound)
		}
		if _, err := tx.Exec(`DELETE FROM grants WHERE token_id = ?`, tokenID); err != nil {
			return err
		}
		if err := insertGrants(tx, tokenID, grants); err != nil {
			return err
		}
		return insertAudit(tx, audit)
	})
}

// CreateToken inserts the token, its grants and the audit row in one
// transaction and returns the token with its id. A malformed or already used
// hash and a label that is already in use are the caller's fault, not the
// database's.
func (s *Store) CreateToken(label string, hash []byte, grants []Grant, at int64, audit *AuditRow) (Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	token := Token{Label: label, CreatedAt: at}
	err := s.writeLocked(func(tx *sql.Tx) error {
		if err := validateTokenHash(tx, hash); err != nil {
			return err
		}
		if err := validateTokenLabel(tx, label); err != nil {
			return err
		}
		id, err := insertToken(tx, label, hash, at)
		if err != nil {
			return err
		}
		token.ID = id
		if err := insertGrants(tx, id, grants); err != nil {
			return err
		}
		return insertAudit(tx, audit)
	})
	if err != nil {
		return Token{}, err
	}
	return token, nil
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

// insertToken writes the token row and reports its id.
func insertToken(tx *sql.Tx, label string, hash []byte, at int64) (int64, error) {
	res, err := tx.Exec(
		`INSERT INTO tokens(label, hash, created_at) VALUES(?, ?, ?)`, label, hash, at)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// maxToolNameLen is the longest tool name a grant may be limited to.
const maxToolNameLen = 80

// insertGrants writes the grants of one token and their tool lists. A repeated
// triple would collide on the primary key and read as a storage failure, so it
// and a malformed tool list are rejected as the caller's fault before anything
// is written.
func insertGrants(tx *sql.Tx, tokenID int64, grants []Grant) error {
	type triple struct{ service, principalID, actorID string }
	seen := make(map[triple]bool, len(grants))
	for _, g := range grants {
		key := triple{g.Service, g.PrincipalID, g.ActorID}
		if seen[key] {
			return userError(errors.New("the grant list contains the same service, principal and actor twice"))
		}
		seen[key] = true
		if err := validateGrantTools(g.Tools); err != nil {
			return err
		}
	}
	for _, g := range grants {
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
	s.mu.Lock()
	defer s.mu.Unlock()

	var tokens []Token
	err := s.readLocked(func(tx *sql.Tx) error {
		rows, err := tx.Query(`SELECT id, label, created_at, revoked_at FROM tokens ORDER BY created_at DESC, id DESC`)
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
	s.mu.Lock()
	defer s.mu.Unlock()

	var grants []Grant
	err := s.readLocked(func(tx *sql.Tx) error {
		var err error
		grants, err = scanGrants(tx, tokenID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return grants, nil
}

// scanGrants reads the grants of one token and, for the limited ones, their
// tool rows.
func scanGrants(tx *sql.Tx, tokenID int64) ([]Grant, error) {
	grants, limited, err := scanGrantRows(tx, tokenID)
	if err != nil {
		return nil, err
	}
	for _, i := range limited {
		tools, err := scanGrantTools(tx, tokenID, grants[i])
		if err != nil {
			return nil, err
		}
		grants[i].Tools = tools
	}
	return grants, nil
}

// scanGrantRows reads the grants of one token without their tool lists and
// returns the indexes of the limited ones.
func scanGrantRows(tx *sql.Tx, tokenID int64) ([]Grant, []int, error) {
	rows, err := tx.Query(
		`SELECT service, principal_id, actor_id, write, limited FROM grants WHERE token_id = ?
		 ORDER BY service, principal_id, actor_id`, tokenID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var grants []Grant
	var limited []int
	for rows.Next() {
		var g Grant
		var write, isLimited int64
		if err := rows.Scan(&g.Service, &g.PrincipalID, &g.ActorID, &write, &isLimited); err != nil {
			return nil, nil, err
		}
		g.Write = write != 0
		if isLimited != 0 {
			limited = append(limited, len(grants))
		}
		grants = append(grants, g)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return grants, limited, nil
}

// scanGrantTools reads the tool list of one limited grant, sorted by name.
func scanGrantTools(tx *sql.Tx, tokenID int64, g Grant) ([]ToolAccess, error) {
	rows, err := tx.Query(
		`SELECT tool, write FROM grant_tools
		 WHERE token_id = ? AND service = ? AND principal_id = ? AND actor_id = ?
		 ORDER BY tool`, tokenID, g.Service, g.PrincipalID, g.ActorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tools := make([]ToolAccess, 0)
	for rows.Next() {
		var tool ToolAccess
		var write int64
		if err := rows.Scan(&tool.Name, &write); err != nil {
			return nil, err
		}
		tool.Write = write != 0
		tools = append(tools, tool)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return tools, nil
}

// RevokeToken sets revoked_at on a valid token, with its audit row in the same
// transaction. Revoking a revoked token is not an error and writes its own
// audit row; an id that does not exist is ErrNotFound and writes nothing.
func (s *Store) RevokeToken(id int64, at int64, audit *AuditRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.writeLocked(func(tx *sql.Tx) error {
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
	s.mu.Lock()
	defer s.mu.Unlock()

	var tok Token
	err := s.readLocked(func(tx *sql.Tx) error {
		var scanErr error
		tok, scanErr = scanToken(tx.QueryRow(
			`SELECT id, label, created_at, revoked_at FROM tokens WHERE hash = ? AND revoked_at IS NULL`,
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
	if err := scan(&tok.ID, &tok.Label, &tok.CreatedAt, &revokedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Token{}, ErrNotFound
		}
		return Token{}, err
	}
	if revokedAt.Valid {
		tok.RevokedAt = revokedAt.Int64
	}
	return tok, nil
}

// AdminHash returns the stored administrative password hash.
func (s *Store) AdminHash() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var hash string
	err := s.readLocked(func(tx *sql.Tx) error {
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
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.writeLocked(func(tx *sql.Tx) error {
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
	s.mu.Lock()
	defer s.mu.Unlock()

	inserted := false
	err := s.writeLocked(func(tx *sql.Tx) error {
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

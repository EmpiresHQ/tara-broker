// Package store is the SQLite database: schema, migrations and transactions.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	sqlite "modernc.org/sqlite" // SQLite driver, registered as "sqlite"; isBusy needs its error type
)

var (
	// ErrLocked is returned by Open when another process holds the database.
	ErrLocked = errors.New("database is in use by another tara-brokerd")
	// ErrNotFound is returned when the requested row does not exist.
	ErrNotFound = errors.New("not found")
)

// Store is the one connection to broker.db in the state directory. Every query
// goes through conn; mu guards all of it, the flags included.
type Store struct {
	db       *sql.DB
	conn     *sql.Conn
	stateDir string
	cipher   atomic.Pointer[storeCipher]

	mu      sync.Mutex
	healthy bool
	dead    bool
	closed  bool

	// suppressed holds services whose represented grants are suppressed while
	// a failed time-jump readiness reset is retried. Guarded by mu.
	suppressed map[string]bool
}

// storeCipher is one immutable copy of the open data key for store writes
// and reads. Keyring publishes it so the store never takes the keyring mutex
// while holding its own lock.
type storeCipher struct {
	key []byte
}

// AuditRow is one row of the audit table. Methods the owner triggers take an
// optional *AuditRow and insert it in the same transaction as the change.
type AuditRow struct {
	ID             int64
	At             int64
	Kind           string
	Agent          string
	Service        string
	Tool           string
	RequestedActor string
	VerifiedActor  string
	Outcome        string
	FinishedAt     int64
	Action         string
}

// userErr marks an error that is the caller's fault, not the database's.
type userErr struct {
	err error
}

func (e *userErr) Error() string { return e.err.Error() }

func (e *userErr) Unwrap() error { return e.err }

// userError wraps err so that a failed write does not clear the healthy flag.
func userError(err error) error { return &userErr{err: err} }

// isUserErr reports whether err is a caller error on its own. An error joined
// with a rollback failure is not: the write failed for a reason of the
// database's too, and the flags have to show that.
func isUserErr(err error) bool {
	if _, joined := err.(interface{ Unwrap() []error }); joined {
		return false
	}
	var ue *userErr
	return errors.As(err, &ue)
}

// isBusy reports whether SQLite refused because another process holds the
// database: SQLITE_BUSY is the primary result code 5.
func isBusy(err error) bool {
	var se *sqlite.Error
	return errors.As(err, &se) && se.Code()&0xff == 5
}

// isDeadErr reports whether the pinned connection itself is gone.
func isDeadErr(err error) bool {
	return errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone)
}

// Open prepares the state directory, opens broker.db inside it, takes the
// exclusive lock and migrates the schema.
func Open(stateDir string) (*Store, error) {
	if err := prepareDir(stateDir); err != nil {
		return nil, err
	}

	db, err := sql.Open("sqlite", filepath.Join(stateDir, "broker.db"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(context.Background())
	if err != nil {
		db.Close()
		return nil, err
	}

	s := &Store{db: db, conn: conn, stateDir: stateDir, healthy: true}
	if err := s.prepare(); err != nil {
		s.closeHandles()
		if isBusy(err) {
			return nil, ErrLocked
		}
		return nil, err
	}
	return s, nil
}

// prepare sets the pragmas, takes the exclusive lock and migrates the schema.
// On failure it leaves it to Open to close the handles.
func (s *Store) prepare() error {
	for _, pragma := range []string{
		`PRAGMA busy_timeout = 0`,
		`PRAGMA journal_mode = DELETE`,
		`PRAGMA locking_mode = EXCLUSIVE`,
		`PRAGMA temp_store = MEMORY`,
		`PRAGMA secure_delete = ON`,
		`PRAGMA journal_size_limit = 0`,
		`PRAGMA foreign_keys = ON`,
	} {
		if _, err := s.conn.ExecContext(context.Background(), pragma); err != nil {
			return err
		}
	}
	if err := s.takeLock(); err != nil {
		return err
	}
	if err := s.checkPragmas(); err != nil {
		return err
	}
	if err := s.migrate(); err != nil {
		return err
	}
	return s.prepareContactDirty()
}

// prepareContactDirty installs a connection-local change marker for the
// owner-resolution tables: they live in the in-memory temp schema, are never
// persisted and never change the stored schema. A write transaction clears the
// marker first and afterwards knows from it whether it touched the owner
// resolution at all. A table that is missing when the store opens is skipped:
// any write that touches it fails on its own, and the remaining tables still
// mark their writes, so an unreadable registry still fails those writes.
func (s *Store) prepareContactDirty() error {
	ctx := context.Background()
	if _, err := s.conn.ExecContext(ctx,
		`CREATE TEMP TABLE IF NOT EXISTS owner_contact_dirty (id INTEGER PRIMARY KEY CHECK (id = 1))`); err != nil {
		return err
	}
	for _, table := range []string{"principals", "known_identities", "identity_sources", "owner_contact"} {
		var n int64
		if err := s.conn.QueryRowContext(ctx,
			`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		for _, event := range []string{"INSERT", "UPDATE", "DELETE"} {
			stmt := fmt.Sprintf(`CREATE TEMP TRIGGER IF NOT EXISTS %s_%s_dirty AFTER %s ON %s
				BEGIN INSERT OR IGNORE INTO owner_contact_dirty(id) VALUES(1); END`,
				table, strings.ToLower(event), event, table)
			if _, err := s.conn.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
	}
	return nil
}

// takeLock writes a fresh random value into meta under the exclusive lock, so
// that the write really happens and the lock is really taken.
func (s *Store) takeLock() error {
	return s.immediateTx(context.Background(), s.writeLockValue)
}

// immediateTx runs fn in one BEGIN IMMEDIATE transaction on the pinned
// connection and leaves no transaction open whatever happens. The error of fn
// wins, with a rollback failure joined to it; a COMMIT failure is returned on
// its own, so that Open can still map SQLITE_BUSY with isBusy.
func (s *Store) immediateTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if _, err := s.conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	if err := fn(ctx); err != nil {
		if rbErr := s.rollbackTx(ctx); rbErr != nil {
			return errors.Join(err, rbErr)
		}
		return err
	}
	if _, err := s.conn.ExecContext(ctx, `COMMIT`); err != nil {
		// The transaction may still be open, so it is ended here as well; the
		// COMMIT error is the one the caller has to see, so a rollback failure
		// is dropped.
		s.rollbackTx(ctx)
		return err
	}
	return nil
}

// rollbackTx ends the transaction of immediateTx.
func (s *Store) rollbackTx(ctx context.Context) error {
	_, err := s.conn.ExecContext(ctx, `ROLLBACK`)
	return err
}

// writeLockValue runs the two statements of takeLock's transaction.
func (s *Store) writeLockValue(ctx context.Context) error {
	if _, err := s.conn.ExecContext(ctx,
		`CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
		return err
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return err
	}
	_, err := s.conn.ExecContext(ctx,
		`INSERT INTO meta(key, value) VALUES('lock', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		hex.EncodeToString(buf))
	return err
}

// checkPragmas reads the two pragmas back that must have taken effect.
func (s *Store) checkPragmas() error {
	ctx := context.Background()
	for _, want := range []struct{ pragma, value string }{
		{`PRAGMA journal_mode`, "delete"},
		{`PRAGMA locking_mode`, "exclusive"},
		{`PRAGMA secure_delete`, "1"},
		{`PRAGMA journal_size_limit`, "0"},
	} {
		var got string
		if err := s.conn.QueryRowContext(ctx, want.pragma).Scan(&got); err != nil {
			return err
		}
		if got != want.value {
			return fmt.Errorf("%s is %q, want %q", want.pragma, got, want.value)
		}
	}
	return nil
}

// schemaStep is one increment of the schema: the SQL that brings a database
// from version from to version to. Each step runs in one transaction together
// with the new schema_version.
type schemaStep struct {
	from  int
	to    int
	sql   string
	after func(identityTx) error
}

// migrate brings the schema up to the latest step, or refuses a newer
// database. A new version is one more entry in steps and nothing else.
func (s *Store) migrate() error {
	ctx := context.Background()
	var raw string
	err := s.conn.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&raw)
	version := 0
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	default:
		version, err = strconv.Atoi(raw)
		if err != nil {
			return fmt.Errorf("schema_version %q is not a number", raw)
		}
	}

	steps := []schemaStep{
		{from: 0, to: 1, sql: schemaV1},
		{from: 1, to: 2, sql: schemaV2},
		{from: 2, to: 3, sql: schemaV3},
		{from: 3, to: 4, sql: schemaV4, after: seedKnownIdentities},
		{from: 4, to: 5, sql: schemaV5},
		{from: 5, to: 6, sql: schemaV6},
		{from: 6, to: 7, sql: schemaV7},
		{from: 7, to: 8, sql: schemaV8},
		{from: 8, to: 9, sql: schemaV9},
		{from: 9, to: 10, sql: schemaV10},
		{from: 10, to: 11, sql: schemaV11},
		{from: 11, to: 12, sql: schemaV12},
		{from: 12, to: 13, sql: schemaV13},
		{from: 13, to: 14, sql: schemaV14},
		{from: 14, to: 15, sql: schemaV15},
		{from: 15, to: 16, sql: schemaV16},
	}
	latest := steps[len(steps)-1].to
	if version > latest {
		return fmt.Errorf("database is newer than this binary (schema version %d)", version)
	}

	version = max(version, 0)
	for _, step := range steps {
		if step.from != version {
			continue
		}
		if err := s.immediateTx(ctx, func(ctx context.Context) error {
			return s.applySchemaStep(ctx, step)
		}); err != nil {
			return err
		}
		version = step.to
	}
	if version != latest {
		return fmt.Errorf("schema_version %d could not be migrated to %d", version, latest)
	}
	return nil
}

// applySchemaStep runs one schema step's transaction: the step's SQL, its
// optional seed on the same connection and the new schema_version.
func (s *Store) applySchemaStep(ctx context.Context, step schemaStep) error {
	if _, err := s.conn.ExecContext(ctx, step.sql); err != nil {
		return err
	}
	if step.after != nil {
		if err := step.after(s.conn); err != nil {
			return err
		}
	}
	_, err := s.conn.ExecContext(ctx,
		`INSERT INTO meta(key, value) VALUES('schema_version', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		strconv.Itoa(step.to))
	return err
}

// Close closes the connection and the database. It is safe to call twice.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	s.healthy = false
	return s.closeHandles()
}

// closeHandles closes conn and then db. The caller holds mu, or Open has not
// published the Store yet.
func (s *Store) closeHandles() error {
	var errs []error
	if s.conn != nil {
		if err := s.conn.Close(); err != nil {
			errs = append(errs, err)
		}
		s.conn = nil
	}
	if s.db != nil {
		if err := s.db.Close(); err != nil {
			errs = append(errs, err)
		}
		s.db = nil
	}
	return errors.Join(errs...)
}

// Healthy reports whether the last write succeeded.
func (s *Store) Healthy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.healthy
}

// Dead reports whether the pinned connection is gone for good.
func (s *Store) Dead() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dead
}

// Ping performs a trivial write of a fresh random value, leaving the failed
// state. The value has to differ every time: a write that changes nothing
// proves nothing about the database.
func (s *Store) Ping() error {
	return s.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO meta(key, value) VALUES('ping', hex(randomblob(16))) ON CONFLICT(key) DO UPDATE SET value = excluded.value`)
		return err
	})
}

// write runs fn in one transaction and sets the health flags from its outcome.
// An error wrapped by userError is the caller's fault and leaves the healthy
// flag alone.
func (s *Store) write(fn func(tx *sql.Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeLocked(fn)
}

// writeLocked is write for callers that already hold mu. In the same
// transaction it advances the owner contact revision when the write changed
// the proven owner candidates, the effective automatic owner or the displayed
// phone hint, unless the write bumped the revision itself. A write that
// touched any owner-resolution table fails and rolls back when the contact
// state cannot be read, so the automatic owner can never change without the
// revision advancing; a write that touched none of them is unaffected.
func (s *Store) writeLocked(fn func(tx *sql.Tx) error) error {
	if err := s.begin(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM owner_contact_dirty`); err != nil {
			return err
		}
		before, beforeRevision, beforeErr := readOwnerContactState(tx)
		if err := fn(tx); err != nil {
			return err
		}
		var touched int64
		if err := tx.QueryRow(`SELECT count(*) FROM owner_contact_dirty`).Scan(&touched); err != nil {
			return err
		}
		if touched == 0 {
			return nil
		}
		if beforeErr != nil {
			return beforeErr
		}
		after, afterRevision, err := readOwnerContactState(tx)
		if err != nil {
			return err
		}
		if afterRevision != beforeRevision || after == before {
			return nil
		}
		res, err := tx.Exec(`UPDATE owner_contact SET revision = revision + 1 WHERE id = 1`)
		if err != nil {
			return err
		}
		return requireOneRow(res)
	}); err != nil {
		if isUserErr(err) {
			return err
		}
		return s.failed(err)
	}
	s.healthy = true
	return nil
}

// read runs fn in one transaction without touching the healthy flag.
func (s *Store) read(fn func(tx *sql.Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readLocked(fn)
}

// readLocked is read for callers that already hold mu.
func (s *Store) readLocked(fn func(tx *sql.Tx) error) error {
	if err := s.begin(fn); err != nil {
		if isDeadErr(err) {
			s.dead = true
		}
		return err
	}
	return nil
}

// begin runs fn in one transaction on the pinned connection and commits it, or
// rolls it back when fn fails.
func (s *Store) begin(fn func(tx *sql.Tx) error) error {
	if s.closed || s.conn == nil {
		return errors.New("store is closed")
	}
	tx, err := s.conn.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	// Commit and Rollback both end the transaction, so on the normal paths this
	// is a no-op; it keeps the transaction from staying open on the pinned
	// connection when fn panics.
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			return errors.Join(err, rbErr)
		}
		return err
	}
	return tx.Commit()
}

// failed records a write that failed because of the database.
func (s *Store) failed(err error) error {
	s.healthy = false
	if isDeadErr(err) {
		s.dead = true
	}
	return err
}

// insertAudit inserts r as an administrative audit row in the caller's
// transaction. A nil r does nothing. Identity-bearing actor values are
// resolved through the same boundary as every other audit writer; only the
// requested label of the three token-management tools stays as written.
func insertAudit(tx *sql.Tx, r *AuditRow) error {
	if r == nil {
		return nil
	}
	if err := ensureAuditRefCutoff(tx); err != nil {
		return err
	}
	requested, err := auditActorValue(tx, "admin", r.Service, r.Tool, true, r.RequestedActor)
	if err != nil {
		return err
	}
	verified, err := auditActorValue(tx, "admin", r.Service, r.Tool, false, r.VerifiedActor)
	if err != nil {
		return err
	}
	_, err = tx.Exec(
		`INSERT INTO audit(at, kind, agent, service, tool, requested_actor, verified_actor, outcome, finished_at)
		 VALUES(?, 'admin', ?, ?, ?, ?, ?, ?, ?)`,
		r.At, r.Agent, r.Service, r.Tool, requested, verified, r.Outcome, r.At)
	return err
}

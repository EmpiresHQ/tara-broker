# E2. Store

**Executor: CODER.** Package `store`: one SQLite file, one connection, all persistent state. Read contracts sections 9 and 10 before starting.

Design points that every task in this epic must respect:

- **One connection.** `Open` takes one `*sql.Conn` from `*sql.DB` and keeps it for the life of the `Store`. Every query goes through that `*sql.Conn`. Never call a query method on the `*sql.DB` itself.
- **One mutex.** `Store` has a `sync.Mutex`; every exported method locks it for its whole duration. Callers never see a transaction object.
- **Short work only.** No method does network I/O or waits for anything.
- **Failure flag.** If any write returns an error, the store remembers it: `Healthy()` returns false until a later write succeeds.
- **Dead flag.** If the pinned connection itself is gone (an error for which `errors.Is(err, driver.ErrBadConn)` or `errors.Is(err, sql.ErrConnDone)` holds), `Dead()` returns true from then on. The daemon stops when it sees that.
- **Administrative changes carry their audit row.** Methods that the owner triggers take an `audit *AuditRow`; when it is not nil the row is inserted in the same transaction as the change (kind forced to `admin`, `finished_at = at`). If the insert fails, the change is rolled back.
- **The store never reads the clock.** Every time it stores is passed in.
- **`Close` is final.** After `Close`, `Healthy()` is false for good and every method returns an error.
- `AuditRow` is declared in E2-T1 (in `store/store.go`), because `insertAudit` needs it from the start. In E2-T1 the driver is imported by name — `sqlite "modernc.org/sqlite"` — because `isBusy` uses `sqlite.Error`; that import also registers the driver.

## API of the package

This is the complete exported surface. Tasks implement it piece by piece.

```go
package store

type Store struct{ /* unexported */ }

var ErrLocked = errors.New("database is in use by another tara-brokerd")
var ErrNotFound = errors.New("not found")
// ErrCorrupt: a stored row exists but cannot be decoded (for example the
// cookies column is not valid JSON).
var ErrCorrupt = errors.New("stored data is unreadable")

// Open prepares the state directory, opens broker.db inside it, takes the
// exclusive lock and migrates the schema.
func Open(stateDir string) (*Store, error)
func (s *Store) Close() error
func (s *Store) Healthy() bool
func (s *Store) Dead() bool
// Ping performs a trivial write. Used to leave the failed state.
func (s *Store) Ping() error

// --- services
func (s *Store) ServiceEnabled(name string) (bool, error) // unknown name: false, nil
func (s *Store) SetServiceEnabled(name string, enabled bool, audit *AuditRow) error
// DisableService clears the enabled flag and deletes the session row (not the
// principal) in one transaction.
func (s *Store) DisableService(name string, audit *AuditRow) error

// --- sessions and principals
type Principal struct{ ID, Name string }

type Session struct {
	Service        string
	UserAgent      string
	Cookies        []Cookie
	ExpiresAt      int64
	RefreshedAt    int64
	UnsettledSince int64 // 0 when not flagged
	CreatedAt      int64
}

// SaveLogin stores the principal and the session in one transaction.
func (s *Store) SaveLogin(p Principal, sess Session) error
func (s *Store) LoadSession(service string) (Session, error)       // ErrNotFound
func (s *Store) LoadPrincipal(service string) (Principal, error)   // ErrNotFound
func (s *Store) UpdateCookies(service string, cookies []Cookie) error
func (s *Store) UpdateExpiry(service string, expiresAt, refreshedAt int64) error
func (s *Store) SetUnsettled(service string, since int64) error    // 0 clears
func (s *Store) DeleteSession(service string) error                // keeps the principal

// --- actors
type ActorRow struct {
	ID, Name, Kind, Relation string
	Switchable               string // "yes", "no", "unknown"
	CheckedAt                int64
}

// ReplaceActors makes the cached list for (service, principalID) equal to rows,
// except that an existing row's Switchable is kept when the incoming one is "unknown".
func (s *Store) ReplaceActors(service, principalID string, rows []ActorRow) error
func (s *Store) ListActors(service, principalID string) ([]ActorRow, error)
func (s *Store) SetSwitchable(service, principalID, actorID, value string, at int64) error

// --- tokens and grants
type Token struct {
	ID        int64
	Label     string
	CreatedAt int64
	RevokedAt int64 // 0 while valid
}

type Grant struct{ Service, PrincipalID, ActorID string }

func (s *Store) CreateToken(label string, hash []byte, grants []Grant, at int64, audit *AuditRow) (Token, error)
func (s *Store) ListTokens() ([]Token, error)
func (s *Store) GrantsOf(tokenID int64) ([]Grant, error)
func (s *Store) RevokeToken(id int64, at int64, audit *AuditRow) error
// FindToken returns the token with this hash if it exists and is not revoked.
func (s *Store) FindToken(hash []byte) (Token, error)              // ErrNotFound

// --- admin
func (s *Store) AdminHash() (string, error)                        // ErrNotFound when unset
func (s *Store) SetAdminHash(hash string, at int64, audit *AuditRow) error

// --- audit
type AuditRow struct {
	ID                                             int64
	At                                             int64
	Kind, Agent, Service, Tool                     string
	RequestedActor, VerifiedActor, Outcome         string
	FinishedAt                                     int64
}

// AuditBegin inserts a row with outcome "pending" and returns its id.
func (s *Store) AuditBegin(r AuditRow) (int64, error)
func (s *Store) AuditFinish(id int64, outcome, verifiedActor string, at int64) error
// AuditEvent inserts a finished row of any kind ("call", "denied" or "admin").
// The outcome must not be empty or "pending".
func (s *Store) AuditEvent(r AuditRow) error
// AuditInterruptPending sets outcome "interrupted" on every row still "pending".
func (s *Store) AuditInterruptPending(at int64) (int64, error)
// AuditList returns rows with id < beforeID (0 means from the newest), newest first.
func (s *Store) AuditList(beforeID int64, limit int) ([]AuditRow, error)
// AuditTrim deletes rows older than olderThan, and then the oldest rows beyond maxRows.
// It deletes at most 500 rows per call and reports how many it deleted.
func (s *Store) AuditTrim(olderThan int64, maxRows int) (int64, error)
```

---

## E2-T1. Open, lock, migrate

**Goal:** `Open`, `Close`, `Healthy`, `Ping`, and the schema.

**Files:** `store/store.go`, `store/schema.go`, `store/dir_unix.go`, `store/dir_other.go`, `store/store_test.go`, `store/store_unix_test.go`. Delete `store/doc.go` and `store/deps.go` after moving their content into `store/store.go`.

**Do**
1. `store/dir_unix.go` (first line `//go:build unix`): `func prepareDir(dir string) error`. If `dir` does not exist, create it with `os.MkdirAll(dir, 0o700)`. Then `os.Stat` it: if it is not a directory, or if `info.Mode().Perm() & 0o077 != 0`, return an error saying the directory must be accessible only by its owner. Do not change permissions of an existing directory.
2. `store/dir_other.go` (first line `//go:build !unix`): `prepareDir` only calls `os.MkdirAll(dir, 0o700)`. Add the comment `// Windows ACL handling is deferred; see docs/architecture.md.`
3. `store/schema.go`: a constant `schemaV1` holding the SQL from contracts section 9 verbatim.
4. `Open(stateDir)`:
   1. `prepareDir(stateDir)`.
   2. `sql.Open("sqlite", filepath.Join(stateDir, "broker.db"))`. Do not put pragmas in the DSN.
   3. `db.SetMaxOpenConns(1)`, then `conn, err := db.Conn(context.Background())`. Keep both `db` and `conn` in the `Store`.
   4. On `conn`, execute in this order, each as its own `ExecContext`:
      ```
      PRAGMA busy_timeout = 0
      PRAGMA journal_mode = DELETE
      PRAGMA locking_mode = EXCLUSIVE
      PRAGMA temp_store = MEMORY
      PRAGMA secure_delete = ON
      PRAGMA foreign_keys = ON
      ```
   5. Take the lock: `BEGIN IMMEDIATE`, then `CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`, then `INSERT INTO meta(key,value) VALUES('lock', ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value` with 16 random bytes from `crypto/rand` as a hex string (the value must change on every open, so that the write really happens and the exclusive lock is really taken), then `COMMIT`.
   6. Read back `PRAGMA journal_mode` and `PRAGMA locking_mode`; they must be `delete` and `exclusive`, else return an error.
   7. **Busy means locked.** Any statement of steps 4 to 6 — the pragmas included — can fail because another process holds the database. Write `func isBusy(err error) bool`: `var se *sqlite.Error; errors.As(err, &se) && se.Code()&0xff == 5` (the type is from `modernc.org/sqlite`; 5 is `SQLITE_BUSY`). If `isBusy(err)`: roll back if a transaction is open, close `conn` and `db`, return `ErrLocked`. Any other error: do the same cleanup and return it.
   8. Migrate: read `value` for key `schema_version` from `meta` (absent means 0). If 0: in one transaction execute `schemaV1` (it must not try to create `meta` again — use `CREATE TABLE IF NOT EXISTS meta` in the constant) and set `schema_version` to `1`. If 1: nothing. If greater than 1: return an error "database is newer than this binary".
5. `Close`: close `conn`, then `db`. Safe to call twice.
6. Write a private helper `func (s *Store) write(fn func(tx *sql.Tx) error) error` that begins a transaction on `conn`, runs `fn`, commits or rolls back, and sets the flags: healthy `false` on any error, `true` on success; dead `true` on a lost connection. Errors that are the caller's fault (`ErrNotFound`, a duplicate label, an invalid value) are returned by `fn` wrapped in a private type `userErr` and do **not** clear the healthy flag. Write a private helper `read` that does the same without touching the healthy flag. Write `func insertAudit(tx *sql.Tx, r *AuditRow) error` that does nothing when `r == nil`. All later tasks use these helpers.
7. `Ping` uses `write` to update `meta` key `ping`.

The store never reads the system time: every method that stores a time takes it as an argument.

**Tests** (`store/store_test.go`; each uses `filepath.Join(t.TempDir(), "state")` as the state directory, so that `Open` creates it with the right mode — `t.TempDir()` itself is not owner-only)
- `TestOpenCreatesSchema`: open, then query `sqlite_master` through a test-only helper and assert all nine tables of section 9 exist.
- `TestOpenTwiceFails`: open the same directory a second time while the first `Store` is open; assert `errors.Is(err, ErrLocked)`.
- `TestReopenAfterClose`: open, close, open again; no error; `schema_version` is still `1`.
- `TestRejectsOpenDirectory` (in `store/store_unix_test.go`, first line `//go:build unix`): create the directory with mode `0o755`; `Open` must fail and must not create `broker.db`.
- `TestOpenTwiceFailsFromAnotherProcess`: the test re-executes its own binary (`os.Args[0]` with `-test.run=TestHelperOpen` and an environment variable naming the directory) while holding the store open; the child must exit with a message containing `ErrLocked`'s text.
- `TestUserErrorKeepsHealthy`: an `ErrNotFound` from a write does not make `Healthy()` false.
- `TestHealthyFlag`: after `Open`, `Healthy()` is true; force a failing write (call the private `write` with a function that returns an error) and assert false; `Ping()` and assert true.

**Accept:** `go test -race -count=1 ./store/`

**Do not**
- Do not use WAL mode. Do not set `busy_timeout` above 0: a second daemon must fail immediately, not wait.
- Do not keep a transaction open after `Open` returns. The exclusive locking mode keeps the lock by itself.
- If `TestOpenTwiceFails` cannot be made to pass with the steps above, stop and write to `QUESTIONS.md`. Do not replace the mechanism with a lock file.

## E2-T2. Services, sessions, principals

**Goal:** the methods under "services" and "sessions and principals".

**Files:** `store/cookie.go`, `store/sessions.go`, `store/sessions_test.go`.

**Do**
1. `store/cookie.go`: the `Cookie` struct from contracts section 9.
2. `SetServiceEnabled` is an upsert plus `insertAudit`, in one transaction. `DisableService` sets `enabled = 0` (upsert), deletes the `sessions` row and inserts the audit row, in one transaction. `ServiceEnabled` returns `false, nil` for a name with no row.
3. `SaveLogin`: in one `write`: upsert `principals` (set `updated_at` to `sess.CreatedAt`), then upsert `sessions`. `Cookies` is stored with `json.Marshal`; a nil slice is stored as `[]`.
4. `LoadSession`: `sql.ErrNoRows` becomes `ErrNotFound`. A `cookies` value that is not valid JSON returns a plain error (not `ErrNotFound`) whose text starts with `unreadable session`.
5. `UpdateCookies`, `UpdateExpiry`, `SetUnsettled` are `UPDATE ... WHERE service = ?`. If no row was affected, return `ErrNotFound`. `SetUnsettled(service, 0)` stores `NULL`.
6. `DeleteSession` deletes the `sessions` row only. Deleting a missing row is not an error.

**Tests**
- `TestSaveAndLoadSession`: every field round-trips, including a cookie with `HostOnly: true` and one with `Expires: 0`.
- `TestSaveLoginReplaces`: a second `SaveLogin` for the same service replaces both rows.
- `TestDeleteSessionKeepsPrincipal`.
- `TestUpdateMissingSession`: each of the three update methods returns `ErrNotFound`.
- `TestUnreadableCookies`: write garbage into `cookies` with a raw statement; `LoadSession` returns an error that is not `ErrNotFound`.
- `TestServiceEnabledDefault`.
- `TestDisableServiceIsAtomic`: first install, with a raw statement on the store's connection, `CREATE TEMP TRIGGER audit_fail BEFORE INSERT ON audit BEGIN SELECT RAISE(ABORT, 'test'); END` → `DisableService` returns an error; the enabled flag and the session row are unchanged. (Use the same trigger for every "rolls back with audit" test in this epic.)
- `TestSetServiceEnabledWritesAudit`.

**Accept:** `go test -race -count=1 ./store/`

## E2-T3. Actors

**Files:** `store/actors.go`, `store/actors_test.go`.

**Do**
1. `ReplaceActors` in one transaction: read the existing rows for `(service, principalID)` into a map by id; delete them all; insert `rows`, and for each incoming row whose `Switchable` is `"unknown"` use the old row's `Switchable` and `CheckedAt` if an old row with that id existed.
2. `ListActors` orders by `relation = 'SELF'` first, then by `name`.
3. `SetSwitchable` returns `ErrNotFound` when the row does not exist. Reject values other than the three allowed with a plain error before touching the database.

**Tests:** `TestReplaceKeepsKnownSwitchable` (old `no` survives an incoming `unknown`; an incoming `yes` overwrites an old `no`), `TestReplaceRemovesMissing`, `TestActorsAreScopedByPrincipal` (same service, two principals, lists do not mix), `TestSetSwitchableValidates`.

**Accept:** `go test -race -count=1 ./store/`

## E2-T4. Tokens, grants, admin

**Files:** `store/tokens.go`, `store/tokens_test.go`.

**Do**
1. `CreateToken` inserts the token, all grants and the audit row in one transaction and returns the token with its id. A duplicate label returns a plain error whose text contains `label already used`.
2. `FindToken` matches on `hash` and requires `revoked_at IS NULL`.
3. `RevokeToken` sets `revoked_at` only if it is NULL and inserts the audit row in the same transaction; revoking twice is not an error (and writes a second audit row); an unknown id returns `ErrNotFound` and writes nothing.
4. `ListTokens` returns revoked tokens too, newest first.
5. `AdminHash` / `SetAdminHash` use the single row `id = 1` (upsert); `SetAdminHash` inserts the audit row in the same transaction.

**Tests:** `TestCreateAndFindToken`, `TestRevokedTokenNotFound`, `TestGrantsOf`, `TestDuplicateLabel`, `TestGrantsDeletedWithToken` (delete the token row with a raw statement and assert its grants are gone — proves `foreign_keys` is on), `TestAdminHash`, `TestCreateTokenWritesAudit`, `TestCreateTokenRollsBackWithAudit` (a failing audit insert leaves no token), `TestRevokeWritesAudit`.

**Accept:** `go test -race -count=1 ./store/`

**Do not** store or accept the token string itself anywhere in this package. It only ever sees the hash.

## E2-T5. Audit

**Files:** `store/audit.go`, `store/audit_test.go`.

**Do**
1. `AuditBegin` forces `Kind = "call"`, `Outcome = "pending"`, `FinishedAt = NULL`.
2. `AuditFinish` updates the row only if its outcome is still `pending`; otherwise returns `ErrNotFound`.
3. `AuditEvent` requires `Kind` to be `"denied"` or `"admin"` and sets `finished_at = at`.
4. `AuditList` caps `limit` to the range 1..200.
5. `AuditTrim`: first `DELETE FROM audit WHERE id IN (SELECT id FROM audit WHERE at < ? ORDER BY id LIMIT 500)`. If that deleted fewer than 500, also delete the oldest rows beyond `maxRows`, again at most 500 minus the first count.

**Tests:** `TestAuditBeginFinish`, `TestAuditFinishTwice`, `TestAuditInterruptPending` (two pending and one finished row; only the two change), `TestAuditListPaging` (insert 5, read 2 + 2 + 1 with `beforeID`), `TestAuditTrimByAge`, `TestAuditTrimByCount`, `TestAuditTrimBatch` (insert 600 old rows; one call deletes exactly 500).

**Accept:** `go test -race -count=1 ./store/`

Additions to this epic's tasks:

- **E2-T1:** on any failure after the database was opened — a failed migration included — `Open` closes both `conn` and `db` before returning.
- **E2-T2:** `LoadSession` returns `ErrCorrupt` (wrapped with `%w`) when the row exists but its `cookies` value is not valid JSON; test `TestLoadSessionCorrupt` writes such a value with a raw statement.
- **E2-T5:** `AuditTrim` never deletes a row whose outcome is `pending` (both of its delete statements carry `AND outcome <> 'pending'`); test `TestTrimKeepsPending`. `AuditEvent` rejects an empty outcome and `pending` with an error that does not clear the healthy flag; tests `TestAuditEventAcceptsCallKind`, `TestAuditEventRejectsPending`.
- **E2-T1:** tests `TestCloseMakesUnhealthy`, `TestOpenClosesHandlesOnMigrationFailure` (create a database file whose `schema_version` is `999` → `Open` fails, and a second `Open` reports the same error rather than `ErrLocked`).

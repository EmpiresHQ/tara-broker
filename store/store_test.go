package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// helperEnv names the state directory for the child process of
// TestOpenTwiceFailsFromAnotherProcess.
const helperEnv = "TARA_BROKERD_TEST_OPEN_DIR"

var storeTemplate struct {
	once sync.Once
	data []byte
	err  error
}

// templateStoreBytes builds the migrated empty database once per test process
// and returns its bytes. It holds no admin password or data key, so every copy
// starts fresh and creates its own.
func templateStoreBytes(t *testing.T) []byte {
	t.Helper()
	storeTemplate.once.Do(func() {
		root, err := os.MkdirTemp("", "tara-store-template-")
		if err != nil {
			storeTemplate.err = err
			return
		}
		defer os.RemoveAll(root)
		dir := filepath.Join(root, "state")
		s, err := Open(dir)
		if err != nil {
			storeTemplate.err = err
			return
		}
		if err := s.Close(); err != nil {
			storeTemplate.err = err
			return
		}
		data, err := os.ReadFile(filepath.Join(dir, "broker.db"))
		if err != nil {
			storeTemplate.err = err
			return
		}
		storeTemplate.data = data
	})
	if storeTemplate.err != nil {
		t.Fatalf("store template: %v", storeTemplate.err)
	}
	return storeTemplate.data
}

// openTest opens a fresh copy of the migrated empty database in a directory
// that Open has to create, so that the directory gets the owner-only mode Open
// insists on. Tests of schema creation, migrations, old databases and key
// creation use Open directly or openTestReal instead.
func openTest(t *testing.T) *Store {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("creating the state directory: %v", err)
	}
	data := templateStoreBytes(t)
	dst, err := os.OpenFile(filepath.Join(dir, "broker.db"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatalf("creating the test database: %v", err)
	}
	if _, err := dst.Write(data); err != nil {
		dst.Close()
		t.Fatalf("writing the test database: %v", err)
	}
	if err := dst.Close(); err != nil {
		t.Fatalf("closing the test database: %v", err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// openTestReal opens a fresh store through the real Open path from zero.
func openTestReal(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

const (
	unlockedTestPassword = "synthetic storetest password"
	unlockedTestAdmin    = "synthetic storetest admin hash"
)

func unlockTestStore(t *testing.T, s *Store) *Keyring {
	t.Helper()
	if _, err := s.AdminHash(); errors.Is(err, ErrNotFound) {
		if err := s.SetAdminHash(unlockedTestAdmin, 1700000000, nil); err != nil {
			t.Fatalf("SetAdminHash for test unlock: %v", err)
		}
	} else if err != nil {
		t.Fatalf("AdminHash for test unlock: %v", err)
	}
	k := NewKeyring(s, func() time.Time { return time.Unix(1700000000, 0) }, 1000,
		func(_, password string) bool { return password == unlockedTestPassword })
	if res := k.Unlock(unlockedTestPassword); res.Status != UnlockUnlocked {
		t.Fatalf("test keyring unlock = %q, want unlocked", res.Status)
	}
	if err := s.TakeoverSessions(); err != nil {
		t.Fatalf("TakeoverSessions: %v", err)
	}
	return k
}

// openUnlockedTest is openTest with the synthetic data key open and the
// session takeover completed, as a running daemon has it.
func openUnlockedTest(t *testing.T) *Store {
	t.Helper()
	s := openTest(t)
	unlockTestStore(t, s)
	return s
}

func openUnlockedDir(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	unlockTestStore(t, s)
	return s
}

// queryOne runs one query on the store's pinned connection and scans the first
// row into dest. It is the test-only way of looking at the file behind the API.
func queryOne(s *Store, dest []any, query string, args ...any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn == nil {
		return errors.New("store has no connection")
	}
	return s.conn.QueryRowContext(context.Background(), query, args...).Scan(dest...)
}

// execRaw runs one statement on the store's pinned connection.
func execRaw(s *Store, query string, args ...any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn == nil {
		return errors.New("store has no connection")
	}
	_, err := s.conn.ExecContext(context.Background(), query, args...)
	return err
}

// tableCount reports how many tables of sqlite_master are called name.
func tableCount(t *testing.T, s *Store, name string) int64 {
	t.Helper()
	var n int64
	if err := queryOne(s, []any{&n}, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name); err != nil {
		t.Fatalf("counting table %q: %v", name, err)
	}
	return n
}

// metaValue reads one value of the meta table.
func metaValue(t *testing.T, s *Store, key string) string {
	t.Helper()
	var v string
	if err := queryOne(s, []any{&v}, `SELECT value FROM meta WHERE key = ?`, key); err != nil {
		t.Fatalf("reading meta %q: %v", key, err)
	}
	return v
}

func TestOpenCreatesSchema(t *testing.T) {
	s := openTestReal(t)
	for _, name := range []string{
		"meta", "services", "principals", "sessions", "actors",
		"tokens", "grants", "grant_tools", "admin", "audit",
	} {
		if n := tableCount(t, s, name); n != 1 {
			t.Errorf("table %q exists %d times, want 1", name, n)
		}
	}
}

func TestMigrateV1ToV2(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("creating %s: %v", dir, err)
	}
	raw, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("opening a raw database: %v", err)
	}
	hash := testTokenHash(40)
	mustExec := func(query string, args ...any) sql.Result {
		t.Helper()
		res, err := raw.Exec(query, args...)
		if err != nil {
			t.Fatalf("running a statement on the version-1 database: %v", err)
		}
		return res
	}
	mustExec(schemaV1)
	mustExec(`INSERT INTO meta(key, value) VALUES('schema_version', '1')`)
	res := mustExec(`INSERT INTO tokens(label, hash, created_at) VALUES(?, ?, ?)`, tokenTestLabel, hash, tokenTestAt)
	tokenID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("reading the token id: %v", err)
	}
	want := testGrants()
	for _, g := range want {
		mustExec(`INSERT INTO grants(token_id, service, principal_id, actor_id) VALUES(?, ?, ?, ?)`,
			tokenID, g.Service, g.PrincipalID, g.ActorID)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("closing the raw database: %v", err)
	}

	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open of a version-1 database: %v", err)
	}
	defer s.Close()

	if v := metaValue(t, s, "schema_version"); v != "16" {
		t.Errorf("schema_version is %q after the migration, want \"16\"", v)
	}
	got, err := s.GrantsOf(tokenID)
	if err != nil {
		t.Fatalf("GrantsOf after the migration: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("GrantsOf returned %d grants after the migration, want %d", len(got), len(want))
	}
	for _, g := range got {
		if g.Write {
			t.Errorf("a grant of the version-1 database has Write true after the migration, want false")
		}
		if g.Tools != nil {
			t.Errorf("a grant of the version-1 database has a tool list after the migration, want nil")
		}
	}
	if diff := grantDiff(got, want); len(diff) > 0 {
		t.Errorf("GrantsOf after the migration returned grants that differ in %s", strings.Join(diff, ", "))
	}
}

func TestMigrateV2ToV3(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("creating %s: %v", dir, err)
	}
	raw, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("opening a raw database: %v", err)
	}
	mustExec := func(query string, args ...any) sql.Result {
		t.Helper()
		res, err := raw.Exec(query, args...)
		if err != nil {
			t.Fatalf("running a statement on the version-2 database: %v", err)
		}
		return res
	}
	mustExec(schemaV1)
	mustExec(schemaV2)
	mustExec(`INSERT INTO meta(key, value) VALUES('schema_version', '2')`)
	res := mustExec(`INSERT INTO tokens(label, hash, created_at) VALUES(?, ?, ?)`, tokenTestLabel, testTokenHash(41), tokenTestAt)
	tokenID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("reading the token id: %v", err)
	}
	want := []Grant{
		{Service: "health", PrincipalID: "60001019906", ActorID: "60001019906", Write: true},
		{Service: "health", PrincipalID: "60001019906", ActorID: "51203011234"},
	}
	for _, g := range want {
		write := 0
		if g.Write {
			write = 1
		}
		mustExec(`INSERT INTO grants(token_id, service, principal_id, actor_id, write) VALUES(?, ?, ?, ?, ?)`,
			tokenID, g.Service, g.PrincipalID, g.ActorID, write)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("closing the raw database: %v", err)
	}

	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open of a version-2 database: %v", err)
	}
	defer s.Close()

	if v := metaValue(t, s, "schema_version"); v != "16" {
		t.Errorf("schema_version is %q after the migration, want \"16\"", v)
	}
	got, err := s.GrantsOf(tokenID)
	if err != nil {
		t.Fatalf("GrantsOf after the migration: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("GrantsOf returned %d grants after the migration, want %d", len(got), len(want))
	}
	for _, g := range got {
		if g.Tools != nil {
			t.Errorf("a grant of the version-2 database has a tool list after the migration, want nil")
		}
	}
	if diff := grantDiff(got, want); len(diff) > 0 {
		t.Errorf("GrantsOf after the migration returned grants that differ in %s", strings.Join(diff, ", "))
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_tools`); n != 0 {
		t.Errorf("grant_tools holds %d rows after the migration, want 0", n)
	}
}

func TestMigrateV1ToV3InOneOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("creating %s: %v", dir, err)
	}
	raw, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("opening a raw database: %v", err)
	}
	mustExec := func(query string, args ...any) sql.Result {
		t.Helper()
		res, err := raw.Exec(query, args...)
		if err != nil {
			t.Fatalf("running a statement on the version-1 database: %v", err)
		}
		return res
	}
	mustExec(schemaV1)
	mustExec(`INSERT INTO meta(key, value) VALUES('schema_version', '1')`)
	hash := testTokenHash(42)
	res := mustExec(`INSERT INTO tokens(label, hash, created_at) VALUES(?, ?, ?)`, tokenTestLabel, hash, tokenTestAt)
	tokenID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("reading the token id: %v", err)
	}
	want := testGrants()
	for _, g := range want {
		mustExec(`INSERT INTO grants(token_id, service, principal_id, actor_id) VALUES(?, ?, ?, ?)`,
			tokenID, g.Service, g.PrincipalID, g.ActorID)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("closing the raw database: %v", err)
	}

	// One Open must run both the v1->v2 and the v2->v3 step.
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open of a version-1 database: %v", err)
	}
	defer s.Close()

	if v := metaValue(t, s, "schema_version"); v != "16" {
		t.Errorf("schema_version is %q after one Open, want \"16\"", v)
	}
	if n := tableCount(t, s, "grant_tools"); n != 1 {
		t.Errorf("table \"grant_tools\" exists %d times after the migration, want 1", n)
	}
	for _, c := range []struct{ column, query string }{
		{"write", `SELECT count(*) FROM pragma_table_info('grants') WHERE name = 'write'`},
		{"limited", `SELECT count(*) FROM pragma_table_info('grants') WHERE name = 'limited'`},
	} {
		var n int64
		if err := queryOne(s, []any{&n}, c.query); err != nil {
			t.Fatalf("looking for the %s column of grants: %v", c.column, err)
		}
		if n != 1 {
			t.Errorf("grants has %d %s columns after the migration, want 1", n, c.column)
		}
	}
	got, err := s.GrantsOf(tokenID)
	if err != nil {
		t.Fatalf("GrantsOf after the migration: %v", err)
	}
	if diff := grantDiff(got, want); len(diff) > 0 {
		t.Errorf("GrantsOf after the migration returned grants that differ in %s", strings.Join(diff, ", "))
	}
	for i, g := range got {
		if g.Write {
			t.Errorf("grant %d has Write true after the migration, want false", i)
		}
		if g.Tools != nil {
			t.Errorf("grant %d has a tool list after the migration, want nil", i)
		}
	}
	if n := rowCount(t, s, `SELECT count(*) FROM grant_tools`); n != 0 {
		t.Errorf("grant_tools holds %d rows after the migration, want 0", n)
	}
	tok, err := s.FindToken(hash)
	if err != nil {
		t.Fatalf("FindToken after the migration: %v", err)
	}
	if tok.ID != tokenID || tok.Label != tokenTestLabel || tok.CreatedAt != tokenTestAt {
		t.Errorf("the token changed during the migration")
	}
}

func TestMigrateNegativeVersionAsZero(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("creating %s: %v", dir, err)
	}
	raw, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("opening a raw database: %v", err)
	}
	if _, err := raw.Exec(`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
		t.Fatalf("creating meta: %v", err)
	}
	if _, err := raw.Exec(`INSERT INTO meta(key, value) VALUES('schema_version', '-1')`); err != nil {
		t.Fatalf("writing schema_version: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("closing the raw database: %v", err)
	}

	// A negative version takes the fresh-database path, as it did before.
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open of a database with a negative schema_version: %v", err)
	}
	defer s.Close()

	if v := metaValue(t, s, "schema_version"); v != "16" {
		t.Errorf("schema_version is %q after the migration, want \"16\"", v)
	}
	if n := tableCount(t, s, "grant_tools"); n != 1 {
		t.Errorf("table \"grant_tools\" exists %d times after the migration, want 1", n)
	}
}

func TestOpenNewDatabaseIsV7(t *testing.T) {
	s := openTestReal(t)
	if v := metaValue(t, s, "schema_version"); v != "16" {
		t.Errorf("schema_version of a new database is %q, want \"16\"", v)
	}
	if n := tableCount(t, s, "grant_tools"); n != 1 {
		t.Errorf("table \"grant_tools\" exists %d times in a new database, want 1", n)
	}
	var limited int64
	if err := queryOne(s, []any{&limited}, `SELECT count(*) FROM pragma_table_info('grants') WHERE name = 'limited'`); err != nil {
		t.Fatalf("looking for the limited column of grants: %v", err)
	}
	if limited != 1 {
		t.Errorf("grants has %d limited columns, want 1", limited)
	}
}

func TestOpenRefusesNewerSchema(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("creating %s: %v", dir, err)
	}
	raw, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("opening a raw database: %v", err)
	}
	if _, err := raw.Exec(`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
		t.Fatalf("creating meta: %v", err)
	}
	if _, err := raw.Exec(`INSERT INTO meta(key, value) VALUES('schema_version', '17')`); err != nil {
		t.Fatalf("writing schema_version: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("closing the raw database: %v", err)
	}

	_, err = Open(dir)
	if err == nil {
		t.Fatal("Open accepted a database at schema version 17")
	}
	const want = "database is newer than this binary (schema version 17)"
	if err.Error() != want {
		t.Errorf("Open returned %q, want %q", err, want)
	}
}

func TestOpenTwiceFails(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	defer s.Close()

	if _, err := Open(dir); !errors.Is(err, ErrLocked) {
		t.Fatalf("second Open returned %v, want ErrLocked", err)
	}
}

func TestReopenAfterClose(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("first Open: %v", err)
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
}

func TestOpenTwiceFailsFromAnotherProcess(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	defer s.Close()

	cmd := exec.Command(os.Args[0], "-test.run=TestHelperOpen")
	cmd.Env = append(os.Environ(), helperEnv+"="+dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("child process opened the locked database: %s", out)
	}
	if !strings.Contains(string(out), ErrLocked.Error()) {
		t.Fatalf("child output %q does not contain %q", out, ErrLocked.Error())
	}
}

// TestHelperOpen is the child half of TestOpenTwiceFailsFromAnotherProcess. It
// does nothing unless that test names a state directory in the environment.
func TestHelperOpen(t *testing.T) {
	dir := os.Getenv(helperEnv)
	if dir == "" {
		t.Skip("helper process for TestOpenTwiceFailsFromAnotherProcess")
	}
	s, err := Open(dir)
	if err != nil {
		fmt.Println("helper: Open:", err)
		os.Exit(1)
	}
	s.Close()
	fmt.Println("helper: Open succeeded")
	os.Exit(0)
}

func TestUserErrorKeepsHealthy(t *testing.T) {
	s := openTest(t)

	// An error that is the caller's fault leaves the healthy flag alone.
	err := s.write(func(tx *sql.Tx) error { return userError(ErrNotFound) })
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("write returned %v, want ErrNotFound", err)
	}
	if !s.Healthy() {
		t.Fatal("Healthy() is false after a caller error")
	}

	// A failure of the database itself clears the flag.
	if err := s.write(func(tx *sql.Tx) error { return errors.New("disk is on fire") }); err == nil {
		t.Fatal("write returned nil for a function that failed")
	}
	if s.Healthy() {
		t.Fatal("Healthy() is true after a failing write")
	}

	// ... and a caller error after it does not restore it.
	if err := s.write(func(tx *sql.Tx) error { return userError(ErrNotFound) }); !errors.Is(err, ErrNotFound) {
		t.Fatalf("write returned %v, want ErrNotFound", err)
	}
	if s.Healthy() {
		t.Fatal("a caller error restored the healthy flag")
	}
}

func TestHealthyFlag(t *testing.T) {
	s := openTest(t)
	if !s.Healthy() {
		t.Fatal("Healthy() is false after Open")
	}

	if err := s.write(func(tx *sql.Tx) error { return errors.New("disk is on fire") }); err == nil {
		t.Fatal("write returned nil for a function that failed")
	}
	if s.Healthy() {
		t.Fatal("Healthy() is true after a failing write")
	}

	if err := s.Ping(); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if !s.Healthy() {
		t.Fatal("Healthy() is false after a successful Ping")
	}
}

func TestCloseMakesUnhealthy(t *testing.T) {
	s := openTest(t)
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if s.Healthy() {
		t.Error("Healthy() is true after Close")
	}
	if err := s.Ping(); err == nil {
		t.Error("Ping() returned nil after Close")
	}
	if err := s.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

func TestOpenClosesHandlesOnMigrationFailure(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("creating %s: %v", dir, err)
	}
	raw, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("opening a raw database: %v", err)
	}
	if _, err := raw.Exec(`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
		t.Fatalf("creating meta: %v", err)
	}
	if _, err := raw.Exec(`INSERT INTO meta(key, value) VALUES('schema_version', '999')`); err != nil {
		t.Fatalf("writing schema_version: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("closing the raw database: %v", err)
	}

	_, err1 := Open(dir)
	if err1 == nil {
		t.Fatal("Open accepted a database with a newer schema")
	}
	if !strings.Contains(err1.Error(), "newer") {
		t.Errorf("first Open returned %q, want an error about a newer database", err1)
	}

	_, err2 := Open(dir)
	if err2 == nil {
		t.Fatal("second Open succeeded after a failed migration")
	}
	if errors.Is(err2, ErrLocked) {
		t.Errorf("second Open returned ErrLocked: the failed Open did not close its handles")
	}
	if err2.Error() != err1.Error() {
		t.Errorf("second Open returned %q, want the first error %q", err2, err1)
	}
}

func TestPingWritesNewValue(t *testing.T) {
	s := openTest(t)
	if err := s.Ping(); err != nil {
		t.Fatalf("first Ping: %v", err)
	}
	first := metaValue(t, s, "ping")
	if len(first) != 32 {
		t.Fatalf("ping value %q is not 16 random bytes as hex", first)
	}
	if err := s.Ping(); err != nil {
		t.Fatalf("second Ping: %v", err)
	}
	if second := metaValue(t, s, "ping"); second == first {
		t.Fatalf("the second Ping wrote the same value %q", first)
	}
}

func TestJoinedUserErrorIsNotUserError(t *testing.T) {
	if !isUserErr(userError(ErrNotFound)) {
		t.Fatal("a standalone caller error was not recognised")
	}
	joined := errors.Join(userError(ErrNotFound), errors.New("rollback failed"))
	if !errors.Is(joined, ErrNotFound) {
		t.Fatal("the joined error lost the caller error")
	}
	if isUserErr(joined) {
		t.Fatal("a caller error joined with a rollback failure was treated as standalone")
	}
}

func TestJoinedUserErrorMakesUnhealthy(t *testing.T) {
	s := openTest(t)
	joined := errors.Join(userError(ErrNotFound), errors.New("rollback failed"))
	if err := s.write(func(tx *sql.Tx) error { return joined }); !errors.Is(err, ErrNotFound) {
		t.Fatalf("write returned %v, want the caller error in it", err)
	}
	if s.Healthy() {
		t.Fatal("Healthy() is true after a caller error joined with a rollback failure")
	}
}

func TestCallbackPanicLeavesNoTransaction(t *testing.T) {
	// Deliberately not openTest: while the transaction of a panicking callback
	// is still open, the leaked transaction holds the only connection, so a
	// cleanup Close would hang behind it.
	s, err := Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	func() {
		defer func() { _ = recover() }()
		_ = s.write(func(*sql.Tx) error { panic("test panic") })
	}()

	done := make(chan error, 1)
	go func() { done <- s.Ping() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Ping after a write callback panicked: %v", err)
		}
		s.Close()
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("a callback that panicked left the transaction open: the next Ping never returned")
	}
}

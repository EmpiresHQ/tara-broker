package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Synthetic passwords used only by these tests. They are never printed in a
// failure message.
const (
	keyTestPassword    = "synthetic key password one"
	keyTestNewPassword = "synthetic key password two"
)

func keyTestCheck(accepted string) func(hash, password string) bool {
	return func(_ string, password string) bool { return password == accepted }
}

func openKeyTestStore(t *testing.T) (*Store, string, *time.Time) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Date(2026, 4, 5, 10, 0, 0, 0, time.UTC)
	return st, dir, &now
}

func seedKeyTestAdmin(t *testing.T, st *Store, at time.Time) {
	t.Helper()
	if err := st.SetAdminHash("synthetic-admin-hash", at.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash: %v", err)
	}
}

func newTestKeyring(st *Store, now *time.Time, accepted string) *Keyring {
	return NewKeyring(st, func() time.Time { return *now }, 1000, keyTestCheck(accepted))
}

func TestKeyCreateUnlockRestartAndEncrypt(t *testing.T) {
	st, _, now := openKeyTestStore(t)
	seedKeyTestAdmin(t, st, *now)
	k := newTestKeyring(st, now, keyTestPassword)

	if !k.Locked() {
		t.Fatal("a fresh keyring is not locked")
	}
	res := k.Unlock(keyTestPassword)
	if res.Status != UnlockUnlocked || k.Locked() {
		t.Fatalf("first unlock = %q, locked=%v; want unlocked", res.Status, k.Locked())
	}
	if v := metaValue(t, st, keyMarkerName); v != "1" {
		t.Fatalf("initialization marker = %q, want 1", v)
	}
	var keyID string
	var iterations int64
	if err := queryOne(st, []any{&keyID, &iterations}, `SELECT key_id, iterations FROM data_key WHERE id = 1`); err != nil {
		t.Fatalf("reading data_key: %v", err)
	}
	if keyID == "" || iterations != 1000 {
		t.Fatalf("stored key_id or iterations unexpected: id empty=%v iterations=%d", keyID == "", iterations)
	}

	sealed, err := k.Encrypt([]byte("synthetic plaintext"), "session:health")
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if !strings.HasPrefix(sealed, encryptedPrefix) {
		t.Fatal("Encrypt did not use the encrypted format")
	}
	if strings.Contains(sealed, "synthetic plaintext") {
		t.Fatal("Encrypt leaked the plaintext into the stored value")
	}
	plain, err := k.Decrypt(sealed, "session:health")
	if err != nil || string(plain) != "synthetic plaintext" {
		t.Fatalf("Decrypt = %q, %v; want the plaintext", plain, err)
	}
	if _, err := k.Decrypt(sealed, "session:fines"); err == nil {
		t.Fatal("Decrypt accepted another associated data value")
	}

	// A restart starts locked with no key in memory.
	k.Lock()
	if !k.Locked() {
		t.Fatal("Lock did not lock the keyring")
	}
	if k.KeyStatus() == KeyStatusReady {
		t.Fatal("Lock left the key status ready")
	}
	if _, err := k.Decrypt(sealed, "session:health"); !errors.Is(err, ErrKeyLocked) {
		t.Fatalf("Decrypt while locked = %v, want ErrKeyLocked", err)
	}
	restarted := newTestKeyring(st, now, keyTestPassword)
	if !restarted.Locked() {
		t.Fatal("a keyring after restart is not locked")
	}
	if res := restarted.Unlock(keyTestPassword); res.Status != UnlockUnlocked {
		t.Fatalf("unlock after restart = %q, want unlocked", res.Status)
	}
	plain, err = restarted.Decrypt(sealed, "session:health")
	if err != nil || string(plain) != "synthetic plaintext" {
		t.Fatalf("Decrypt after restart = %q, %v; want the plaintext", plain, err)
	}

}

func keyDBPath(t *testing.T, st *Store) string {
	t.Helper()
	var path string
	if err := queryOne(st, []any{&path}, `SELECT file FROM pragma_database_list WHERE name = 'main'`); err != nil {
		t.Fatalf("reading database path: %v", err)
	}
	return path
}

func TestKeyPasswordAndOpenKeyNotInDatabase(t *testing.T) {
	st, _, now := openKeyTestStore(t)
	seedKeyTestAdmin(t, st, *now)
	k := newTestKeyring(st, now, keyTestPassword)
	if res := k.Unlock(keyTestPassword); res.Status != UnlockUnlocked {
		t.Fatalf("unlock = %q", res.Status)
	}
	plainKey := append([]byte(nil), k.key...)
	if len(plainKey) != keyLen {
		t.Fatalf("open key length = %d, want %d", len(plainKey), keyLen)
	}
	path := keyDBPath(t, st)
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the database file: %v", err)
	}
	if bytes.Contains(data, []byte(keyTestPassword)) {
		t.Fatal("the database file contains the password")
	}
	for _, leak := range []string{
		string(plainKey),
		hex.EncodeToString(plainKey),
		base64.StdEncoding.EncodeToString(plainKey),
		base64.RawStdEncoding.EncodeToString(plainKey),
		base64.URLEncoding.EncodeToString(plainKey),
		base64.RawURLEncoding.EncodeToString(plainKey),
	} {
		if bytes.Contains(data, []byte(leak)) {
			t.Fatal("the database file contains the data key or one of its text encodings")
		}
	}
}

func TestKeyUnlockResultsAndThrottle(t *testing.T) {
	st, _, now := openKeyTestStore(t)
	k := newTestKeyring(st, now, keyTestPassword)

	if res := k.Unlock(keyTestPassword); res.Status != UnlockNoPassword || res.Verified {
		t.Fatalf("unlock without an admin password = %q verified=%v, want no_password not verified", res.Status, res.Verified)
	}
	var nilKeyring *Keyring
	if res := nilKeyring.Unlock(keyTestPassword); res.Status != UnlockRecoveryNeeded || res.Verified {
		t.Fatalf("nil keyring unlock = %q verified=%v, want recovery_needed not verified", res.Status, res.Verified)
	}

	seedKeyTestAdmin(t, st, *now)
	for i := 1; i <= unlockLimit; i++ {
		res := k.Unlock("wrong password")
		if res.Status != UnlockWrongPassword {
			t.Fatalf("wrong attempt %d = %q, want wrong_password", i, res.Status)
		}
	}
	res := k.Unlock(keyTestPassword)
	if res.Status != UnlockWait || res.WaitSeconds != 60 || res.Verified {
		t.Fatalf("throttled unlock = %q %ds verified=%v, want wait 60s not verified", res.Status, res.WaitSeconds, res.Verified)
	}
	*now = now.Add(61 * time.Second)
	if res := k.Unlock(keyTestPassword); res.Status != UnlockUnlocked || !res.Verified {
		t.Fatalf("unlock after the throttle window = %q verified=%v, want unlocked verified", res.Status, res.Verified)
	}
}

func TestKeyCreationRequiresNoEncryptedValues(t *testing.T) {
	st, _, now := openKeyTestStore(t)
	seedKeyTestAdmin(t, st, *now)
	if err := execRaw(st, `INSERT INTO sessions(service, user_agent, cookies, expires_at, refreshed_at, created_at)
		VALUES('health', 'test', ?, 0, 0, 0)`, encryptedPrefix+"c2FsdA"); err != nil {
		t.Fatalf("seeding an encrypted row: %v", err)
	}
	if err := execRaw(st, `DELETE FROM meta WHERE key = ?`, keyMarkerName); err != nil {
		t.Fatalf("removing the marker: %v", err)
	}
	k := newTestKeyring(st, now, keyTestPassword)
	res := k.Unlock(keyTestPassword)
	if res.Status != UnlockRecoveryNeeded {
		t.Fatalf("unlock with encrypted rows and no wrapper = %q, want recovery_needed", res.Status)
	}
	if k.KeyStatus() != KeyStatusMissing {
		t.Fatalf("key status = %q, want missing", k.KeyStatus())
	}
	var n int64
	if err := queryOne(st, []any{&n}, `SELECT count(*) FROM data_key`); err != nil {
		t.Fatalf("counting data_key: %v", err)
	}
	if n != 0 {
		t.Fatal("login created a new key although an encrypted row exists")
	}
	if err := execRaw(st, `DELETE FROM sessions`); err != nil {
		t.Fatalf("clearing encrypted rows: %v", err)
	}
	// With no encrypted value anywhere the first unlock after the update
	// creates the key.
	restarted := newTestKeyring(st, now, keyTestPassword)
	if res := restarted.Unlock(keyTestPassword); res.Status != UnlockUnlocked {
		t.Fatalf("unlock with no encrypted rows = %q, want unlocked", res.Status)
	}
}

func TestKeyMissingAndDamagedApart(t *testing.T) {
	t.Run("missing wrapper after restart", func(t *testing.T) {
		st, _, now := openKeyTestStore(t)
		seedKeyTestAdmin(t, st, *now)
		k := newTestKeyring(st, now, keyTestPassword)
		if res := k.Unlock(keyTestPassword); res.Status != UnlockUnlocked {
			t.Fatalf("unlock = %q", res.Status)
		}
		if err := execRaw(st, `DELETE FROM data_key`); err != nil {
			t.Fatalf("removing the wrapper: %v", err)
		}
		k2 := newTestKeyring(st, now, keyTestPassword)
		res := k2.Unlock(keyTestPassword)
		if res.Status != UnlockRecoveryNeeded || k2.KeyStatus() != KeyStatusMissing {
			t.Fatalf("missing wrapper unlock = %q status %q, want recovery_needed missing", res.Status, k2.KeyStatus())
		}
		var n int64
		if err := queryOne(st, []any{&n}, `SELECT count(*) FROM data_key`); err != nil {
			t.Fatalf("counting data_key: %v", err)
		}
		if n != 0 {
			t.Fatal("missing wrapper was silently replaced")
		}
	})

	t.Run("damaged wrapper is not a wrong password", func(t *testing.T) {
		st, _, now := openKeyTestStore(t)
		seedKeyTestAdmin(t, st, *now)
		k := newTestKeyring(st, now, keyTestPassword)
		if res := k.Unlock(keyTestPassword); res.Status != UnlockUnlocked {
			t.Fatalf("unlock = %q", res.Status)
		}
		if err := execRaw(st, `UPDATE data_key SET wrapped = zeroblob(length(wrapped)) WHERE id = 1`); err != nil {
			t.Fatalf("damaging the wrapper: %v", err)
		}
		k2 := newTestKeyring(st, now, keyTestPassword)
		if res := k2.Unlock("wrong password"); res.Status != UnlockWrongPassword {
			t.Fatalf("wrong password on damaged wrapper = %q, want wrong_password", res.Status)
		}
		*now = now.Add(time.Minute)
		res := k2.Unlock(keyTestPassword)
		if res.Status != UnlockRecoveryNeeded {
			t.Fatalf("right password on damaged wrapper = %q, want recovery_needed", res.Status)
		}
		if k2.KeyStatus() != KeyStatusUnopenable {
			t.Fatalf("damaged wrapper status = %q, want unopenable", k2.KeyStatus())
		}
	})
}

func TestKeyPasswordChangeKeepsKey(t *testing.T) {
	st, _, now := openKeyTestStore(t)
	seedKeyTestAdmin(t, st, *now)
	k := newTestKeyring(st, now, keyTestPassword)
	if res := k.Unlock(keyTestPassword); res.Status != UnlockUnlocked {
		t.Fatalf("unlock = %q", res.Status)
	}
	sealed, err := k.Encrypt([]byte("synthetic session"), "session:health")
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if err := st.ChangeAdminPassword("synthetic-new-hash", keyTestPassword, keyTestNewPassword, 1000, now.Add(time.Minute).Unix(), nil); err != nil {
		t.Fatalf("ChangeAdminPassword: %v", err)
	}
	k.Lock()
	restarted := newTestKeyring(st, now, keyTestNewPassword)
	if res := restarted.Unlock(keyTestPassword); res.Status != UnlockWrongPassword {
		t.Fatalf("old password after change = %q, want wrong_password", res.Status)
	}
	*now = now.Add(time.Minute)
	if res := restarted.Unlock(keyTestNewPassword); res.Status != UnlockUnlocked {
		t.Fatalf("new password after change = %q, want unlocked", res.Status)
	}
	plain, err := restarted.Decrypt(sealed, "session:health")
	if err != nil || string(plain) != "synthetic session" {
		t.Fatalf("Decrypt after password change = %q, %v; want the old data", plain, err)
	}
}

func TestKeyResetRecoveryAndNewKey(t *testing.T) {
	st, _, now := openKeyTestStore(t)
	seedKeyTestAdmin(t, st, *now)
	k := newTestKeyring(st, now, keyTestPassword)
	if res := k.Unlock(keyTestPassword); res.Status != UnlockUnlocked {
		t.Fatalf("unlock = %q", res.Status)
	}
	sealed, err := k.Encrypt([]byte("synthetic row"), "session:health")
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	var before []byte
	if err := queryOne(st, []any{&before}, `SELECT wrapped FROM data_key WHERE id = 1`); err != nil {
		t.Fatalf("reading old wrapper: %v", err)
	}
	if err := st.SetAdminHash("synthetic-reset-hash", now.Add(time.Minute).Unix(), nil); err != nil {
		t.Fatalf("reset AdminHash: %v", err)
	}
	var afterReset []byte
	if err := queryOne(st, []any{&afterReset}, `SELECT wrapped FROM data_key WHERE id = 1`); err != nil {
		t.Fatalf("reading wrapper after reset: %v", err)
	}
	if !bytes.Equal(before, afterReset) {
		t.Fatal("reset set-password changed the old wrapped key")
	}

	recovery := newTestKeyring(st, now, keyTestNewPassword)
	res := recovery.Unlock(keyTestNewPassword)
	if res.Status != UnlockRecoveryNeeded || recovery.KeyStatus() != KeyStatusUnopenable {
		t.Fatalf("login after reset = %q status %q, want recovery_needed unopenable", res.Status, recovery.KeyStatus())
	}
	// The previous password does not match the admin hash check now; the
	// recovery action opens the wrapper with it and wraps with the new one.
	if err := recovery.RewrapWithPreviousPassword("wrong previous", keyTestNewPassword); !errors.Is(err, ErrKeyDoesNotMatch) {
		t.Fatalf("rewrap with a wrong previous password = %v, want ErrKeyDoesNotMatch", err)
	}
	*now = now.Add(time.Minute)
	if err := recovery.RewrapWithPreviousPassword(keyTestPassword, keyTestNewPassword); err != nil {
		t.Fatalf("rewrap with the previous password: %v", err)
	}
	if recovery.Locked() {
		t.Fatal("rewrap left the keyring locked")
	}
	plain, err := recovery.Decrypt(sealed, "session:health")
	if err != nil || string(plain) != "synthetic row" {
		t.Fatalf("Decrypt after rewrap = %q, %v", plain, err)
	}

	// A damaged wrapper offers a new key, deletes nothing, and old rows stay.
	if err := execRaw(st, `UPDATE data_key SET wrapped = zeroblob(length(wrapped)) WHERE id = 1`); err != nil {
		t.Fatalf("damaging the wrapper: %v", err)
	}
	if err := execRaw(st, `INSERT INTO sessions(service, user_agent, cookies, expires_at, refreshed_at, created_at)
		VALUES('fines', 'test', ?, 0, 0, 0)`, encryptedPrefix+"b2xk"); err != nil {
		t.Fatalf("seeding an old encrypted row: %v", err)
	}
	reset := newTestKeyring(st, now, keyTestNewPassword)
	res = reset.Unlock(keyTestNewPassword)
	if res.Status != UnlockRecoveryNeeded {
		t.Fatalf("unlock of damaged wrapper = %q, want recovery_needed", res.Status)
	}
	if err := reset.CreateNewKey(keyTestNewPassword); err != nil {
		t.Fatalf("CreateNewKey: %v", err)
	}
	if _, err := reset.Decrypt(sealed, "session:health"); err == nil {
		t.Fatal("a new key decrypted an old row")
	}
	var rows int64
	if err := queryOne(st, []any{&rows}, `SELECT count(*) FROM sessions`); err != nil {
		t.Fatalf("counting sessions: %v", err)
	}
	if rows != 1 {
		t.Fatalf("CreateNewKey left %d session rows, want the old row still present", rows)
	}
}

func TestEncryptedColumnsRegistryCoversSchema(t *testing.T) {
	st := openTest(t)
	registered := make(map[string]bool)
	for _, ref := range encryptedColumns {
		registered[ref.table+"."+ref.column] = true
	}

	scan := func() []string {
		var bad []string
		tables, err := st.conn.QueryContext(context.Background(),
			`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
		if err != nil {
			t.Fatalf("listing schema tables: %v", err)
		}
		var names []string
		for tables.Next() {
			var name string
			if err := tables.Scan(&name); err != nil {
				t.Fatalf("scanning a table name: %v", err)
			}
			names = append(names, name)
		}
		tables.Close()
		for _, table := range names {
			rows, err := st.conn.QueryContext(context.Background(),
				fmt.Sprintf(`SELECT name FROM pragma_table_info('%s')`, table))
			if err != nil {
				t.Fatalf("listing columns of %s: %v", table, err)
			}
			var cols []string
			for rows.Next() {
				var col string
				if err := rows.Scan(&col); err != nil {
					t.Fatalf("scanning a column name: %v", err)
				}
				cols = append(cols, col)
			}
			rows.Close()
			for _, col := range cols {
				var n int64
				query := fmt.Sprintf(
					`SELECT count(*) FROM "%s" WHERE typeof("%s") IN ('text','blob') AND CAST("%s" AS TEXT) LIKE ?`,
					table, col, col)
				if err := st.conn.QueryRowContext(context.Background(), query, encryptedPrefix+"%").Scan(&n); err != nil {
					t.Fatalf("scanning %s.%s: %v", table, col, err)
				}
				if n > 0 && !registered[table+"."+col] {
					bad = append(bad, table+"."+col)
				}
			}
		}
		return bad
	}

	if bad := scan(); len(bad) > 0 {
		t.Fatalf("encrypted values outside encryptedColumns: %v", bad)
	}
	if err := execRaw(st, `INSERT INTO meta(key, value) VALUES('probe', ?)`, encryptedPrefix+"cHJvYmU"); err != nil {
		t.Fatalf("inserting an unregistered encrypted value: %v", err)
	}
	if bad := scan(); len(bad) != 1 || bad[0] != "meta.value" {
		t.Fatalf("unregistered encrypted scan = %v, want meta.value", bad)
	}
	if err := execRaw(st, `DELETE FROM meta WHERE key = 'probe'`); err != nil {
		t.Fatalf("removing the probe: %v", err)
	}
	if err := execRaw(st, `INSERT INTO sessions(service, user_agent, cookies, expires_at, refreshed_at, created_at)
		VALUES('health', 'test', ?, 0, 0, 0)`, encryptedPrefix+"c2FsdA"); err != nil {
		t.Fatalf("inserting a registered encrypted value: %v", err)
	}
	if !mustHasEncrypted(t, st) {
		t.Fatal("HasEncryptedValues did not see the registered encrypted row")
	}

	// The landing value alone is a registered encrypted column: plain empty
	// cookies beside an encrypted landing value must still count as encrypted,
	// and a missing wrapped key must not silently create a new key for it.
	if err := execRaw(st, `DELETE FROM sessions`); err != nil {
		t.Fatalf("clearing sessions: %v", err)
	}
	if err := execRaw(st, `INSERT INTO sessions(service, user_agent, cookies, landing_value, expires_at, refreshed_at, created_at)
		VALUES('health', 'test', '[]', ?, 0, 0, 0)`, encryptedPrefix+"bGFuZGluZw"); err != nil {
		t.Fatalf("inserting an encrypted landing value: %v", err)
	}
	if bad := scan(); len(bad) != 0 {
		t.Fatalf("encrypted landing_value outside encryptedColumns: %v", bad)
	}
	if !mustHasEncrypted(t, st) {
		t.Fatal("HasEncryptedValues did not see the encrypted landing_value row")
	}
	if err := st.SetAdminHash("synthetic-admin-hash", 1700000000, nil); err != nil {
		t.Fatalf("SetAdminHash: %v", err)
	}
	now := time.Date(2026, 4, 5, 10, 0, 0, 0, time.UTC)
	k := NewKeyring(st, func() time.Time { return now }, 1000, keyTestCheck(keyTestPassword))
	res := k.Unlock(keyTestPassword)
	if res.Status != UnlockRecoveryNeeded || k.KeyStatus() != KeyStatusMissing {
		t.Fatalf("unlock with only an encrypted landing value = %q status %q, want recovery_needed missing", res.Status, k.KeyStatus())
	}
	if n := rowCount(t, st, `SELECT count(*) FROM data_key`); n != 0 {
		t.Fatalf("a new key was created silently for an encrypted landing value (%d data_key rows)", n)
	}
}

func mustHasEncrypted(t *testing.T, st *Store) bool {
	t.Helper()
	found, err := st.HasEncryptedValues()
	if err != nil {
		t.Fatalf("HasEncryptedValues: %v", err)
	}
	return found
}

func TestMigrateV12ToV13KeepsData(t *testing.T) {
	dir := legacyDir(t, 12, func(db *sql.DB) {
		if _, err := db.Exec(`INSERT INTO admin(id, password_hash, updated_at) VALUES(1, 'synthetic-hash', 1700000000)`); err != nil {
			t.Fatalf("seeding admin: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO sessions(service, user_agent, cookies, expires_at, refreshed_at, created_at)
			VALUES('health', 'UA', '[]', 100, 10, 10)`); err != nil {
			t.Fatalf("seeding session: %v", err)
		}
	})
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open of a version-12 database: %v", err)
	}
	defer s.Close()
	if v := metaValue(t, s, "schema_version"); v != "16" {
		t.Fatalf("schema_version = %q, want 16", v)
	}
	hash, err := s.AdminHash()
	if err != nil || hash != "synthetic-hash" {
		t.Fatalf("admin hash after migration = %q, %v", hash, err)
	}
	var rows int64
	if err := queryOne(s, []any{&rows}, `SELECT count(*) FROM sessions`); err != nil || rows != 1 {
		t.Fatalf("sessions after migration = %d, %v; want 1", rows, err)
	}
	var keys int64
	if err := queryOne(s, []any{&keys}, `SELECT count(*) FROM data_key`); err != nil || keys != 0 {
		t.Fatalf("data_key rows after migration = %d, %v; want 0", keys, err)
	}
	initialized, err := s.KeyInitialized()
	if err != nil || initialized {
		t.Fatalf("KeyInitialized after migration = %v, %v; want false", initialized, err)
	}
}

func TestKeyIterationsFloor(t *testing.T) {
	const (
		lowHash  = "pbkdf2-sha256$1000$dGVzdC1zYWx0LTEwMDBpdA$F8VUOaxyUZ/RW5gTPQ/MPdvegzNQqdUKcRRbGB+EjD8"
		highHash = "pbkdf2-sha256$4000$dGVzdC1zYWx0LTQwMDBpdA$i6aW9LEM+MZJM8T7mL6fWsYelbRAekHuFWplUuOq0U0"
	)
	readIterations := func(t *testing.T, st *Store) int {
		t.Helper()
		var iterations int64
		if err := queryOne(st, []any{&iterations}, `SELECT iterations FROM data_key WHERE id = 1`); err != nil {
			t.Fatalf("reading wrapper iterations: %v", err)
		}
		return int(iterations)
	}

	t.Run("hash below floor uses floor on creation", func(t *testing.T) {
		st, _, now := openKeyTestStore(t)
		if err := st.SetAdminHash(lowHash, now.Unix(), nil); err != nil {
			t.Fatalf("SetAdminHash: %v", err)
		}
		k := NewKeyring(st, func() time.Time { return *now }, 2000, keyTestCheck(keyTestPassword))
		if res := k.Unlock(keyTestPassword); res.Status != UnlockUnlocked {
			t.Fatalf("unlock = %q, want unlocked", res.Status)
		}
		if got := readIterations(t, st); got != 2000 {
			t.Fatalf("wrapper iterations = %d, want the configured floor 2000", got)
		}
	})

	t.Run("higher stored count is kept", func(t *testing.T) {
		st, _, now := openKeyTestStore(t)
		if err := st.SetAdminHash(highHash, now.Unix(), nil); err != nil {
			t.Fatalf("SetAdminHash: %v", err)
		}
		k := NewKeyring(st, func() time.Time { return *now }, 2000, keyTestCheck(keyTestPassword))
		if res := k.Unlock(keyTestPassword); res.Status != UnlockUnlocked {
			t.Fatalf("unlock = %q, want unlocked", res.Status)
		}
		if got := readIterations(t, st); got != 4000 {
			t.Fatalf("wrapper iterations = %d, want the stored count 4000", got)
		}
	})

	t.Run("recovery uses floor", func(t *testing.T) {
		st, _, now := openKeyTestStore(t)
		if err := st.SetAdminHash(lowHash, now.Unix(), nil); err != nil {
			t.Fatalf("SetAdminHash: %v", err)
		}
		k := NewKeyring(st, func() time.Time { return *now }, 2000, keyTestCheck(keyTestPassword))
		if res := k.Unlock(keyTestPassword); res.Status != UnlockUnlocked {
			t.Fatalf("unlock = %q, want unlocked", res.Status)
		}
		if err := st.SetAdminHash(lowHash, now.Add(time.Minute).Unix(), nil); err != nil {
			t.Fatalf("SetAdminHash reset: %v", err)
		}
		rec := NewKeyring(st, func() time.Time { return *now }, 3000, keyTestCheck(keyTestNewPassword))
		if res := rec.Unlock(keyTestNewPassword); res.Status != UnlockRecoveryNeeded {
			t.Fatalf("recovery unlock = %q, want recovery_needed", res.Status)
		}
		if err := rec.RewrapWithPreviousPassword(keyTestPassword, keyTestNewPassword); err != nil {
			t.Fatalf("rewrap: %v", err)
		}
		if got := readIterations(t, st); got != 3000 {
			t.Fatalf("rewrapped iterations = %d, want the configured floor 3000", got)
		}
	})
}

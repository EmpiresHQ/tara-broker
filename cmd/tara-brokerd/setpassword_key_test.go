package main

import (
	"bytes"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/dashboard"
	"github.com/EmpiresHQ/tara-broker/store"
)

const (
	adminKeyOldPassword = "synthetic old admin password"
	adminKeyOldHash     = "pbkdf2-sha256$1000$Y21kLXNhbHQtb2xkLTEwMA$oXGG73juj1S4QBKUx1KPuUybHMuH2OyhcX5rU370INY"
	adminKeyNewPassword = "synthetic new admin password"
)

func seedInitializedAdmin(t *testing.T, dir string) []byte {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	inserted, err := st.InitAdminHashWithKey(adminKeyOldHash, adminKeyOldPassword, 1000, 1700000000, nil)
	if err != nil || !inserted {
		t.Fatalf("InitAdminHashWithKey = %v, %v", inserted, err)
	}
	keys := store.NewKeyring(st, time.Now, 1000, dashboard.CheckPassword)
	if res := keys.Unlock(adminKeyOldPassword); res.Status != store.UnlockUnlocked {
		t.Fatalf("seeding unlock = %q", res.Status)
	}
	sealed, err := keys.Encrypt([]byte("synthetic stored row"), "session:health")
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return []byte(sealed)
}

func readWrapper(t *testing.T, dir string) []byte {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("opening raw database: %v", err)
	}
	defer db.Close()
	var wrapped []byte
	if err := db.QueryRow(`SELECT wrapped FROM data_key WHERE id = 1`).Scan(&wrapped); err != nil {
		t.Fatalf("reading wrapper: %v", err)
	}
	return wrapped
}

func TestSetPasswordRefusesResetWithoutConfirmation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	seedInitializedAdmin(t, dir)
	before := append([]byte(nil), readWrapper(t, dir)...)

	res := runBin(t, adminKeyNewPassword+"\n", "admin", "set-password", "--state-dir", dir)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1; stderr=%q", res.code, res.stderr)
	}
	if !strings.Contains(res.stderr, "encrypted data key") {
		t.Errorf("stderr = %q, want the encrypted key notice", res.stderr)
	}
	if strings.Contains(res.stdout+res.stderr, adminKeyNewPassword) || strings.Contains(res.stdout+res.stderr, adminKeyOldPassword) {
		t.Fatal("the refused command printed a password")
	}
	if !bytes.Equal(before, readWrapper(t, dir)) {
		t.Fatal("the refused reset changed the wrapped key")
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	hash, err := st.AdminHash()
	if err != nil || hash != adminKeyOldHash {
		t.Fatalf("the refused reset changed the admin hash")
	}
	rows, err := st.AuditList(0, 10)
	if err != nil || len(rows) != 0 {
		t.Fatalf("the refused reset wrote %d audit rows, want 0", len(rows))
	}
}

func TestSetPasswordConfirmResetKeepsOldWrapper(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	seedInitializedAdmin(t, dir)
	before := append([]byte(nil), readWrapper(t, dir)...)

	res := runBin(t, adminKeyNewPassword+"\n", "admin", "set-password",
		"--state-dir", dir, "--confirm-reset")
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, res.stderr)
	}
	if strings.Contains(res.stdout+res.stderr, adminKeyNewPassword) || strings.Contains(res.stdout+res.stderr, adminKeyOldPassword) {
		t.Fatal("the command printed a password")
	}
	after := readWrapper(t, dir)
	if !bytes.Equal(before, after) {
		t.Fatal("a confirmed reset replaced the old wrapped key")
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	hash, err := st.AdminHash()
	if err != nil {
		t.Fatalf("AdminHash: %v", err)
	}
	if !dashboard.CheckPassword(hash, adminKeyNewPassword) || dashboard.CheckPassword(hash, adminKeyOldPassword) {
		t.Fatal("the confirmed reset did not store the new password hash")
	}
	keys := store.NewKeyring(st, time.Now, 1000, dashboard.CheckPassword)
	resUnlock := keys.Unlock(adminKeyNewPassword)
	if resUnlock.Status != store.UnlockRecoveryNeeded || !keys.Locked() {
		t.Fatalf("login after reset = %q locked=%v, want recovery_needed locked", resUnlock.Status, keys.Locked())
	}
	rows, err := st.AuditList(0, 10)
	if err != nil || len(rows) != 1 || rows[0].Tool != "set-password" || rows[0].Outcome != "ok" {
		t.Fatalf("audit after confirmed reset: %d rows, %v", len(rows), err)
	}
}

func TestSetPasswordRewrapKeepsKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	sealed := string(seedInitializedAdmin(t, dir))
	before := append([]byte(nil), readWrapper(t, dir)...)

	res := runBin(t, adminKeyOldPassword+"\n"+adminKeyNewPassword+"\n",
		"admin", "set-password", "--state-dir", dir, "--rewrap")
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, res.stderr)
	}
	if strings.Contains(res.stdout+res.stderr, adminKeyNewPassword) || strings.Contains(res.stdout+res.stderr, adminKeyOldPassword) {
		t.Fatal("the command printed a password")
	}
	after := readWrapper(t, dir)
	if bytes.Equal(before, after) {
		t.Fatal("rewrap left the wrapped key unchanged")
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	hash, err := st.AdminHash()
	if err != nil || !dashboard.CheckPassword(hash, adminKeyNewPassword) {
		t.Fatalf("rewrap did not store the new admin hash: %v", err)
	}
	keys := store.NewKeyring(st, time.Now, 1000, dashboard.CheckPassword)
	if res := keys.Unlock(adminKeyNewPassword); res.Status != store.UnlockUnlocked {
		t.Fatalf("unlock with the new password after rewrap = %q, want unlocked", res.Status)
	}
	plain, err := keys.Decrypt(sealed, "session:health")
	if err != nil || string(plain) != "synthetic stored row" {
		t.Fatalf("Decrypt after rewrap = %q, %v", plain, err)
	}
}

func TestSetPasswordRewrapWrongOldPassword(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	seedInitializedAdmin(t, dir)
	before := append([]byte(nil), readWrapper(t, dir)...)
	res := runBin(t, "not the old synthetic password\n"+adminKeyNewPassword+"\n",
		"admin", "set-password", "--state-dir", dir, "--rewrap")
	if res.code == 0 {
		t.Fatal("rewrap accepted a wrong old password")
	}
	if !bytes.Equal(before, readWrapper(t, dir)) {
		t.Fatal("a refused rewrap changed the wrapped key")
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	hash, err := st.AdminHash()
	if err != nil || hash != adminKeyOldHash {
		t.Fatal("a refused rewrap changed the admin hash")
	}
	if rows, err := st.AuditList(0, 10); err != nil || len(rows) != 0 {
		t.Fatalf("a refused rewrap wrote %d audit rows", len(rows))
	}
}

func TestSetPasswordFreshCreatesKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	res := runBin(t, adminKeyNewPassword+"\n", "admin", "set-password", "--state-dir", dir)
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", res.code, res.stderr)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	initialized, err := st.KeyInitialized()
	if err != nil || !initialized {
		t.Fatalf("KeyInitialized after first CLI password = %v, %v; want true", initialized, err)
	}
	keys := store.NewKeyring(st, time.Now, 1000, dashboard.CheckPassword)
	if res := keys.Unlock(adminKeyNewPassword); res.Status != store.UnlockUnlocked {
		t.Fatalf("unlock after first CLI password = %q, want unlocked", res.Status)
	}
}

func TestSetPasswordRewrapMissingKeyFails(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	seedInitializedAdmin(t, dir)
	db, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("opening raw database: %v", err)
	}
	if _, err := db.Exec(`DELETE FROM data_key`); err != nil {
		db.Close()
		t.Fatalf("removing wrapper: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("closing raw database: %v", err)
	}

	res := runBin(t, adminKeyOldPassword+"\n"+adminKeyNewPassword+"\n",
		"admin", "set-password", "--state-dir", dir, "--rewrap")
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1; stderr=%q", res.code, res.stderr)
	}
	if !strings.Contains(res.stderr, "data key is missing") {
		t.Errorf("stderr = %q, want the missing key message", res.stderr)
	}
	if strings.Contains(res.stdout+res.stderr, adminKeyNewPassword) || strings.Contains(res.stdout+res.stderr, adminKeyOldPassword) {
		t.Fatal("the command printed a password")
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	hash, err := st.AdminHash()
	if err != nil || hash != adminKeyOldHash {
		t.Fatal("the refused rewrap changed the admin hash")
	}
	present, err := st.WrappedKeyPresent()
	if err != nil || present {
		t.Fatalf("WrappedKeyPresent after refused rewrap = %v, %v; want false", present, err)
	}
	initialized, err := st.KeyInitialized()
	if err != nil || !initialized {
		t.Fatalf("KeyInitialized after refused rewrap = %v, %v; want true", initialized, err)
	}
	if rows, err := st.AuditList(0, 10); err != nil || len(rows) != 0 {
		t.Fatalf("a refused rewrap wrote %d audit rows, want 0", len(rows))
	}
}

func TestSetPasswordRewrapRejectsPreKeyAndFreshStore(t *testing.T) {
	t.Run("pre-key admin store", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		st, err := store.Open(dir)
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		if err := st.SetAdminHash(adminKeyOldHash, 1700000000, nil); err != nil {
			t.Fatalf("SetAdminHash: %v", err)
		}
		if err := st.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		res := runBin(t, adminKeyOldPassword+"\n"+adminKeyNewPassword+"\n",
			"admin", "set-password", "--state-dir", dir, "--rewrap")
		if res.code != 1 {
			t.Fatalf("exit code = %d, want 1; stderr=%q", res.code, res.stderr)
		}
		if !strings.Contains(res.stderr, "no wrapped data key") {
			t.Errorf("stderr = %q, want the missing-wrapper refusal", res.stderr)
		}
		if strings.Contains(res.stdout+res.stderr, adminKeyNewPassword) || strings.Contains(res.stdout+res.stderr, adminKeyOldPassword) {
			t.Fatal("the command printed a password")
		}
		st2, err := store.Open(dir)
		if err != nil {
			t.Fatalf("reopen: %v", err)
		}
		defer st2.Close()
		hash, err := st2.AdminHash()
		if err != nil || hash != adminKeyOldHash {
			t.Fatal("the rejected --rewrap changed the admin hash")
		}
		present, err := st2.WrappedKeyPresent()
		if err != nil || present {
			t.Fatalf("WrappedKeyPresent after rejected --rewrap = %v, %v; want false", present, err)
		}
		if rows, err := st2.AuditList(0, 10); err != nil || len(rows) != 0 {
			t.Fatalf("the rejected --rewrap wrote %d audit rows, want 0", len(rows))
		}
	})

	t.Run("fresh store", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		res := runBin(t, adminKeyOldPassword+"\n"+adminKeyNewPassword+"\n",
			"admin", "set-password", "--state-dir", dir, "--rewrap")
		if res.code != 1 {
			t.Fatalf("exit code = %d, want 1; stderr=%q", res.code, res.stderr)
		}
		if !strings.Contains(res.stderr, "no wrapped data key") {
			t.Errorf("stderr = %q, want the missing-wrapper refusal", res.stderr)
		}
		st, err := store.Open(dir)
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		defer st.Close()
		if _, err := st.AdminHash(); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("AdminHash after rejected --rewrap on a fresh store = %v, want ErrNotFound", err)
		}
		if rows, err := st.AuditList(0, 10); err != nil || len(rows) != 0 {
			t.Fatalf("the rejected --rewrap wrote %d audit rows, want 0", len(rows))
		}
	})
}

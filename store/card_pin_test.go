package store

import (
	"bytes"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"
)

const cardPINTestValue = "482913"

func TestCardPINEncryptedRowAndDelete(t *testing.T) {
	st, _, now := openKeyTestStore(t)
	seedKeyTestAdmin(t, st, *now)
	k := newTestKeyring(st, now, keyTestPassword)
	if res := k.Unlock(keyTestPassword); res.Status != UnlockUnlocked {
		t.Fatalf("unlock = %q", res.Status)
	}
	ciphertext, err := k.EncryptCardPIN([]byte(cardPINTestValue))
	if err != nil {
		t.Fatalf("EncryptCardPIN: %v", err)
	}
	if strings.Contains(ciphertext, cardPINTestValue) || !strings.HasPrefix(ciphertext, encryptedPrefix) {
		t.Fatal("the encrypted PIN row is not in the encrypted format")
	}
	if err := st.SetCardPIN(ciphertext, now.Unix()); err != nil {
		t.Fatalf("SetCardPIN: %v", err)
	}
	got, present, err := st.CardPIN()
	if err != nil || !present || got != ciphertext {
		t.Fatalf("CardPIN present=%v err=%v; want the stored ciphertext", present, err)
	}
	plain, err := k.DecryptCardPIN(got)
	if err != nil || string(plain) != cardPINTestValue {
		t.Fatalf("DecryptCardPIN did not return the stored PIN: %v", err)
	}
	if matched, err := st.DeleteCardPINIfMatch("tbenc:v1:other"); err != nil || matched {
		t.Fatalf("DeleteCardPINIfMatch with another ciphertext = %v, %v; want false, nil", matched, err)
	}
	if _, present, _ := st.CardPIN(); !present {
		t.Fatal("a mismatched delete removed the stored PIN")
	}
	if matched, err := st.DeleteCardPINIfMatch(ciphertext); err != nil || !matched {
		t.Fatalf("DeleteCardPINIfMatch = %v, %v; want true, nil", matched, err)
	}
	if _, present, _ := st.CardPIN(); present {
		t.Fatal("the matching delete left the stored PIN row")
	}
	if err := st.SetCardPIN(ciphertext, now.Unix()); err != nil {
		t.Fatalf("SetCardPIN again: %v", err)
	}
	if err := st.DeleteCardPIN(); err != nil {
		t.Fatalf("DeleteCardPIN: %v", err)
	}
	if _, present, _ := st.CardPIN(); present {
		t.Fatal("DeleteCardPIN left the stored PIN row")
	}

	// The database file must not hold the PIN in plain text.
	if err := st.SetCardPIN(ciphertext, now.Unix()); err != nil {
		t.Fatalf("SetCardPIN for the file check: %v", err)
	}
	path := keyDBPath(t, st)
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the database file: %v", err)
	}
	if bytes.Contains(data, []byte(cardPINTestValue)) {
		t.Fatal("the database file contains the plain PIN")
	}
}

func TestLegacyCardPINFileIsOnlyCheckedNotRead(t *testing.T) {
	st, dir, _ := openKeyTestStore(t)
	if err := os.WriteFile(dir+"/card.pin", []byte("1111"), 0o600); err != nil {
		t.Fatalf("writing old card.pin: %v", err)
	}
	present, err := st.LegacyCardPINPresent()
	if err != nil || !present {
		t.Fatalf("LegacyCardPINPresent = %v, %v; want true", present, err)
	}
	if _, present, err := st.CardPIN(); err != nil || present {
		t.Fatalf("old card.pin was taken over as a stored PIN: present=%v err=%v", present, err)
	}
	if err := os.Remove(dir + "/card.pin"); err != nil {
		t.Fatalf("removing old card.pin: %v", err)
	}
	present, err = st.LegacyCardPINPresent()
	if err != nil || present {
		t.Fatalf("LegacyCardPINPresent after removal = %v, %v; want false", present, err)
	}
}

func TestMigrateV13ToV14KeepsData(t *testing.T) {
	dir := legacyDir(t, 13, func(db *sql.DB) {
		if _, err := db.Exec(`INSERT INTO admin(id, password_hash, updated_at) VALUES(1, 'synthetic-hash', 1700000000)`); err != nil {
			t.Fatalf("seeding admin: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO services(name, enabled, card_enabled, card_state) VALUES('health', 1, 1, 'enrolled')`); err != nil {
			t.Fatalf("seeding service: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO sessions(service, user_agent, cookies, expires_at, refreshed_at, created_at)
			VALUES('health', 'UA', '[]', 100, 10, 10)`); err != nil {
			t.Fatalf("seeding session: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO data_key(key_id, iterations, salt, nonce, wrapped, id)
			VALUES('synthetic-key-id', 1000, zeroblob(16), zeroblob(12), zeroblob(48), 1)`); err != nil {
			t.Fatalf("seeding data_key: %v", err)
		}
	})
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open of a version-13 database: %v", err)
	}
	defer s.Close()
	if v := metaValue(t, s, "schema_version"); v != "15" {
		t.Fatalf("schema_version = %q, want 15", v)
	}
	hash, err := s.AdminHash()
	if err != nil || hash != "synthetic-hash" {
		t.Fatalf("admin hash after migration = %q, %v", hash, err)
	}
	var services, sessions, keys, pins int64
	if err := queryOne(s, []any{&services}, `SELECT count(*) FROM services WHERE name = 'health' AND card_state = 'enrolled'`); err != nil || services != 1 {
		t.Fatalf("service after migration = %d, %v; want 1", services, err)
	}
	if err := queryOne(s, []any{&sessions}, `SELECT count(*) FROM sessions`); err != nil || sessions != 1 {
		t.Fatalf("sessions after migration = %d, %v; want 1", sessions, err)
	}
	if err := queryOne(s, []any{&keys}, `SELECT count(*) FROM data_key`); err != nil || keys != 1 {
		t.Fatalf("data_key after migration = %d, %v; want 1", keys, err)
	}
	if err := queryOne(s, []any{&pins}, `SELECT count(*) FROM card_pin`); err != nil || pins != 0 {
		t.Fatalf("card_pin after migration = %d, %v; want 0", pins, err)
	}
}

func TestCardPINBlocksSilentKeyReplacement(t *testing.T) {
	for _, removeMarker := range []bool{false, true} {
		name := "marker kept"
		if removeMarker {
			name = "marker removed"
		}
		t.Run(name, func(t *testing.T) {
			st, _, now := openKeyTestStore(t)
			seedKeyTestAdmin(t, st, *now)
			k := newTestKeyring(st, now, keyTestPassword)
			if res := k.Unlock(keyTestPassword); res.Status != UnlockUnlocked {
				t.Fatalf("unlock = %q", res.Status)
			}
			ciphertext, err := k.EncryptCardPIN([]byte(cardPINTestValue))
			if err != nil {
				t.Fatalf("EncryptCardPIN: %v", err)
			}
			at := now.Unix()
			if err := st.SetCardPIN(ciphertext, at); err != nil {
				t.Fatalf("SetCardPIN: %v", err)
			}
			if err := execRaw(st, `DELETE FROM data_key`); err != nil {
				t.Fatalf("removing the wrapped key: %v", err)
			}
			if removeMarker {
				if err := execRaw(st, `DELETE FROM meta WHERE key = ?`, keyMarkerName); err != nil {
					t.Fatalf("removing the marker: %v", err)
				}
			}
			assertPINUnchanged := func(stage string) {
				t.Helper()
				got, present, err := st.CardPIN()
				if err != nil || !present || got != ciphertext {
					t.Fatalf("%s: PIN row changed or vanished (present=%v err=%v)", stage, present, err)
				}
			}
			assertNoKey := func(stage string) {
				t.Helper()
				var n int64
				if err := queryOne(st, []any{&n}, `SELECT count(*) FROM data_key`); err != nil || n != 0 {
					t.Fatalf("%s: a new key was created silently (%d rows, err=%v)", stage, n, err)
				}
			}

			restarted := newTestKeyring(st, now, keyTestPassword)
			res := restarted.Unlock(keyTestPassword)
			if res.Status != UnlockRecoveryNeeded || restarted.KeyStatus() != KeyStatusMissing {
				t.Fatalf("unlock after removing the wrapped key = %q status %q, want recovery_needed missing", res.Status, restarted.KeyStatus())
			}
			assertNoKey("after restart unlock")
			assertPINUnchanged("after restart unlock")

			*now = now.Add(time.Minute)
			if err := st.ChangeAdminPassword("synthetic-new-hash", keyTestPassword, keyTestNewPassword, 1000, now.Unix(), nil); err != nil {
				t.Fatalf("ChangeAdminPassword: %v", err)
			}
			assertNoKey("after password change")
			assertPINUnchanged("after password change")

			changed := newTestKeyring(st, now, keyTestNewPassword)
			if res := changed.Unlock(keyTestNewPassword); res.Status != UnlockRecoveryNeeded || changed.KeyStatus() != KeyStatusMissing {
				t.Fatalf("login after password change = %q status %q, want recovery_needed missing", res.Status, changed.KeyStatus())
			}
			assertNoKey("after password change login")

			if err := changed.CreateNewKey(keyTestNewPassword); err != nil {
				t.Fatalf("CreateNewKey: %v", err)
			}
			assertPINUnchanged("after explicit new key")
			if _, err := changed.DecryptCardPIN(ciphertext); err == nil {
				t.Fatal("the new key decrypted the old PIN row")
			}
			replacement, err := changed.EncryptCardPIN([]byte("112233"))
			if err != nil {
				t.Fatalf("EncryptCardPIN with the new key: %v", err)
			}
			if err := st.SetCardPIN(replacement, now.Add(time.Minute).Unix()); err != nil {
				t.Fatalf("SetCardPIN replacement: %v", err)
			}
			var rows int64
			if err := queryOne(st, []any{&rows}, `SELECT count(*) FROM card_pin`); err != nil || rows != 1 {
				t.Fatalf("card_pin rows after replacement = %d, %v; want 1", rows, err)
			}
			plain, err := changed.DecryptCardPIN(replacement)
			if err != nil || string(plain) != "112233" {
				t.Fatalf("replacement PIN does not decrypt to the new PIN: %v", err)
			}
		})
	}
}

func TestCardPINRequiresEncryptedFormat(t *testing.T) {
	st, _, now := openKeyTestStore(t)
	seedKeyTestAdmin(t, st, *now)
	if err := st.SetCardPIN(cardPINTestValue, now.Unix()); err == nil {
		t.Fatal("SetCardPIN accepted a plain PIN")
	}
	if _, present, err := st.CardPIN(); err != nil || present {
		t.Fatalf("a refused plain PIN left a row: present=%v err=%v", present, err)
	}
	if err := st.SetCardPIN(encryptedPrefix+"broken", now.Unix()); err != nil {
		t.Fatalf("SetCardPIN refused a damaged encrypted row: %v", err)
	}
}

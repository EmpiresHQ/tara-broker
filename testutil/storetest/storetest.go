// Package storetest opens and unlocks a synthetic store for tests.
package storetest

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
)

// TestPassword is the synthetic password every storetest fixture uses.
const TestPassword = "synthetic storetest password"

// TestAdminHash is the placeholder admin hash of a storetest store.
const TestAdminHash = "synthetic storetest admin hash"

func now() time.Time { return time.Unix(1700000000, 0) }

// Open opens the store at dir and leaves it unlocked with the takeover done.
func Open(t testing.TB, dir string) *store.Store {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("storetest store Close: %v", err)
		}
	})
	Unlock(t, st)
	return st
}

// OpenTemp opens a fresh store in a temporary state directory.
func OpenTemp(t testing.TB) *store.Store {
	t.Helper()
	return Open(t, filepath.Join(t.TempDir(), "state"))
}

// Unlock opens the synthetic data key on st and completes the session
// encryption takeover. It fails when the store holds a key another password
// wraps or when recovery is needed.
func Unlock(t testing.TB, st *store.Store) *store.Keyring {
	t.Helper()
	if _, err := st.AdminHash(); errors.Is(err, store.ErrNotFound) {
		if err := st.SetAdminHash(TestAdminHash, now().Unix(), nil); err != nil {
			t.Fatalf("storetest SetAdminHash: %v", err)
		}
	} else if err != nil {
		t.Fatalf("storetest AdminHash: %v", err)
	}
	k := store.NewKeyring(st, now, 1000, func(_, password string) bool {
		return password == TestPassword
	})
	res := k.Unlock(TestPassword)
	if res.Status != store.UnlockUnlocked {
		t.Fatalf("storetest unlock status %q", res.Status)
	}
	if err := st.TakeoverSessions(); err != nil {
		t.Fatalf("storetest session takeover: %v", err)
	}
	return k
}

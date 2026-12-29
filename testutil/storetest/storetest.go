// Package storetest opens and unlocks a synthetic store for tests.
package storetest

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
)

// TestPassword is the synthetic password every storetest fixture uses.
const TestPassword = "synthetic storetest password"

// TestAdminHash is the placeholder admin hash of a storetest store.
const TestAdminHash = "synthetic storetest admin hash"

func now() time.Time { return time.Unix(1700000000, 0) }

var template struct {
	once sync.Once
	data []byte
	err  error
}

// templateBytes builds the migrated empty database once per test process and
// returns its bytes. The store is closed cleanly and its temporary directory
// removed before the bytes are cached; the template holds no admin password
// or data key, so every copy starts fresh and creates its own.
func templateBytes(t testing.TB) []byte {
	t.Helper()
	template.once.Do(func() {
		root, err := os.MkdirTemp("", "tara-broker-storetest-")
		if err != nil {
			template.err = err
			return
		}
		defer os.RemoveAll(root)
		stateDir := filepath.Join(root, "state")
		st, err := store.Open(stateDir)
		if err != nil {
			template.err = err
			return
		}
		if err := st.Close(); err != nil {
			template.err = err
			return
		}
		data, err := os.ReadFile(filepath.Join(stateDir, "broker.db"))
		if err != nil {
			template.err = err
			return
		}
		template.data = data
	})
	if template.err != nil {
		t.Fatalf("storetest template: %v", template.err)
	}
	return template.data
}

// prepare writes the migrated empty template into dir when dir has no
// database yet. An existing database is left untouched for the caller to open
// through the real path.
func prepare(t testing.TB, dir string) {
	t.Helper()
	_, err := os.Stat(filepath.Join(dir, "broker.db"))
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return
	}
	data := templateBytes(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("creating the state directory: %v", err)
	}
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
}

// Open opens the store at dir and leaves it unlocked with the takeover done.
// A fresh directory gets its own copy of the migrated empty template.
func Open(t testing.TB, dir string) *store.Store {
	t.Helper()
	prepare(t, dir)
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

// OpenEmpty opens an empty migrated store at dir without an admin password or
// data key. A fresh directory gets its own copy of the migrated empty template.
func OpenEmpty(t testing.TB, dir string) *store.Store {
	t.Helper()
	prepare(t, dir)
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("storetest store Close: %v", err)
		}
	})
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

//go:build unix

package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRejectsOpenDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("creating %s: %v", dir, err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	if _, err := Open(dir); err == nil {
		t.Fatal("Open accepted a directory that is not accessible only by its owner")
	}
	if _, err := os.Stat(filepath.Join(dir, "broker.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("broker.db exists after a rejected Open (Stat returned %v)", err)
	}
}

//go:build unix

package store

import (
	"fmt"
	"os"
)

// prepareDir creates the state directory when it is missing and refuses one
// that other users can reach. It never changes the permissions of a directory
// that already exists.
func prepareDir(dir string) error {
	if _, err := os.Stat(dir); err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}

	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("state directory %s is not a directory", dir)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("state directory %s has mode %04o: it must be accessible only by its owner", dir, perm)
	}
	return nil
}

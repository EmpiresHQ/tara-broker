//go:build !unix

package store

import "os"

// Windows ACL handling is deferred; see docs/architecture.md.
func prepareDir(dir string) error {
	return os.MkdirAll(dir, 0o700)
}

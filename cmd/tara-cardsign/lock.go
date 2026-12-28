package main

import (
	"errors"
	"os"
	"path/filepath"
)

type lockOps struct {
	lstat         func(string) (os.FileInfo, error)
	openExclusive func(string, int, os.FileMode) (*os.File, error)
	syncFile      func(*os.File) error
	syncDir       func(string) error
	remove        func(string) error
}

func defaultLockOps() *lockOps {
	return &lockOps{
		lstat: os.Lstat,
		openExclusive: func(path string, flag int, perm os.FileMode) (*os.File, error) {
			return os.OpenFile(path, flag, perm)
		},
		syncFile: func(f *os.File) error { return f.Sync() },
		syncDir: func(path string) error {
			d, err := os.Open(path)
			if err != nil {
				return err
			}
			defer d.Close()
			return d.Sync()
		},
		remove: os.Remove,
	}
}

func (o *lockOps) withDefaults() *lockOps {
	defaults := defaultLockOps()
	if o == nil {
		return defaults
	}
	out := *o
	if out.lstat == nil {
		out.lstat = defaults.lstat
	}
	if out.openExclusive == nil {
		out.openExclusive = defaults.openExclusive
	}
	if out.syncFile == nil {
		out.syncFile = defaults.syncFile
	}
	if out.syncDir == nil {
		out.syncDir = defaults.syncDir
	}
	if out.remove == nil {
		out.remove = defaults.remove
	}
	return &out
}

func lockPresent(path string, ops *lockOps) (bool, error) {
	o := ops.withDefaults()
	if path == "" {
		return false, fail(codeBadRequest)
	}
	_, err := o.lstat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func createLock(path string, ops *lockOps) error {
	o := ops.withDefaults()
	f, err := o.openExclusive(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err := f.Write([]byte("tara-cardsign\n")); err != nil {
		_ = f.Close()
		return err
	}
	if err := o.syncFile(f); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return o.syncDir(filepath.Dir(path))
}

func removeLock(path string, ops *lockOps) error {
	o := ops.withDefaults()
	if err := o.remove(path); err != nil {
		return err
	}
	return o.syncDir(filepath.Dir(path))
}

func clearBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

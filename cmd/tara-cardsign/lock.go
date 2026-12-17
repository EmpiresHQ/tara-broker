package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
)

type lockOps struct {
	lstat         func(string) (os.FileInfo, error)
	openRead      func(string) (*os.File, error)
	statFile      func(*os.File) (os.FileInfo, error)
	openExclusive func(string, int, os.FileMode) (*os.File, error)
	syncFile      func(*os.File) error
	syncDir       func(string) error
	remove        func(string) error
}

func defaultLockOps() *lockOps {
	return &lockOps{
		lstat:    os.Lstat,
		openRead: openNoFollow,
		statFile: func(f *os.File) (os.FileInfo, error) { return f.Stat() },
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
	if out.openRead == nil {
		out.openRead = defaults.openRead
	}
	if out.statFile == nil {
		out.statFile = defaults.statFile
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

func readPINFile(path string, ops *lockOps) ([]byte, error) {
	o := ops.withDefaults()
	if path == "" {
		return nil, fail(codePINFile)
	}
	linfo, err := o.lstat(path)
	if err != nil {
		return nil, fail(codePINFile)
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() || linfo.Mode().Perm() != 0600 {
		return nil, fail(codePINFile)
	}
	f, err := o.openRead(path)
	if err != nil {
		return nil, fail(codePINFile)
	}
	defer f.Close()
	finfo, err := o.statFile(f)
	if err != nil {
		return nil, fail(codePINFile)
	}
	if !os.SameFile(linfo, finfo) || !finfo.Mode().IsRegular() || finfo.Mode().Perm() != 0600 {
		return nil, fail(codePINFile)
	}
	raw, err := io.ReadAll(io.LimitReader(f, 65))
	if err != nil || len(raw) > 64 {
		clearBytes(raw)
		return nil, fail(codePINFile)
	}
	defer clearBytes(raw)
	if len(raw) > 0 && raw[len(raw)-1] == '\n' {
		raw = raw[:len(raw)-1]
	}
	if len(raw) < 4 || len(raw) > 12 {
		return nil, fail(codePINFile)
	}
	for _, b := range raw {
		if b < '0' || b > '9' {
			return nil, fail(codePINFile)
		}
	}
	pin := make([]byte, len(raw))
	copy(pin, raw)
	return pin, nil
}

func clearBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

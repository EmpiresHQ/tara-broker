package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNoVerifyWhenLocked(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "card.lock")
	pinPath := filepath.Join(dir, "card.pin")
	if err := os.WriteFile(lock, []byte("locked\n"), 0600); err != nil {
		t.Fatal("write lock fixture")
	}
	if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
		t.Fatal("write pin fixture")
	}
	profile := newFakeProfile(t)
	tr := &fakeTransport{atr: profile.atr}
	openCnt := 0
	deps := helperDeps{
		open: func() (cardTransport, error) {
			openCnt++
			return tr, nil
		},
		profiles: []cardProfile{profile},
	}
	var out, errOut bytes.Buffer
	code := runHelper([]string{"-pin-file", pinPath, "-lock-file", lock},
		strings.NewReader(validRequestLine()), &out, &errOut, deps)
	r := helperRun{code: code, stdout: out.String(), stderr: errOut.String(), openCnt: openCnt}
	assertFailure(t, r, codeLockedByUs)
	if openCnt != 0 {
		t.Fatalf("transport opened %d times while locked, want 0", openCnt)
	}
	if profile.verifyCalls != 0 {
		t.Fatalf("verify calls = %d while locked, want 0", profile.verifyCalls)
	}
}

func TestNoVerifyBadPinFile(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, pinPath string)
	}{
		{
			name: "missing",
			setup: func(*testing.T, string) {
			},
		},
		{
			name: "mode 0644",
			setup: func(t *testing.T, pinPath string) {
				if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
					t.Fatal("write pin fixture")
				}
				if err := os.Chmod(pinPath, 0644); err != nil {
					t.Fatal("chmod pin fixture")
				}
			},
		},
		{
			name: "symlink",
			setup: func(t *testing.T, pinPath string) {
				target := filepath.Join(filepath.Dir(pinPath), "real.pin")
				if err := os.WriteFile(target, []byte(testPIN), 0600); err != nil {
					t.Fatal("write pin target")
				}
				if err := os.Symlink(target, pinPath); err != nil {
					t.Fatal("make pin symlink")
				}
			},
		},
		{
			name: "letters",
			setup: func(t *testing.T, pinPath string) {
				if err := os.WriteFile(pinPath, []byte("12ab56"), 0600); err != nil {
					t.Fatal("write pin fixture")
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			lock := filepath.Join(dir, "card.lock")
			pinPath := filepath.Join(dir, "card.pin")
			tc.setup(t, pinPath)
			profile := newFakeProfile(t)
			tr := &fakeTransport{atr: profile.atr}
			deps := helperDeps{
				open:     func() (cardTransport, error) { return tr, nil },
				profiles: []cardProfile{profile},
			}
			var out, errOut bytes.Buffer
			code := runHelper([]string{"-pin-file", pinPath, "-lock-file", lock},
				strings.NewReader(validRequestLine()), &out, &errOut, deps)
			r := helperRun{code: code, stdout: out.String(), stderr: errOut.String(), profile: profile}
			assertFailure(t, r, codePINFile)
			if profile.verifyCalls != 0 {
				t.Fatalf("verify calls = %d, want 0", profile.verifyCalls)
			}
			if _, err := os.Lstat(lock); !os.IsNotExist(err) {
				t.Fatal("lock marker was written for an invalid pin file")
			}
		})
	}
}

func TestLockWrittenBeforeVerify(t *testing.T) {
	type runResult struct {
		r       helperRun
		tr      *fakeTransport
		profile *fakeProfile
		lock    string
		sawLock bool
	}
	run := func(t *testing.T, ops *lockOps, wantCode string) runResult {
		t.Helper()
		dir := t.TempDir()
		lock := filepath.Join(dir, "card.lock")
		pinPath := filepath.Join(dir, "card.pin")
		if err := os.WriteFile(pinPath, []byte(testPIN), 0600); err != nil {
			t.Fatal("write pin fixture")
		}
		profile := newFakeProfile(t)
		sawLock := false
		profile.onVerify = func() {
			_, err := os.Stat(lock)
			sawLock = err == nil
		}
		tr := &fakeTransport{atr: profile.atr}
		deps := helperDeps{
			open:     func() (cardTransport, error) { return tr, nil },
			profiles: []cardProfile{profile},
			ops:      ops,
		}
		var out, errOut bytes.Buffer
		code := runHelper([]string{"-pin-file", pinPath, "-lock-file", lock},
			strings.NewReader(validRequestLine()), &out, &errOut, deps)
		r := helperRun{code: code, stdout: out.String(), stderr: errOut.String(), profile: profile}
		if wantCode != "" {
			assertFailure(t, r, wantCode)
		}
		return runResult{r: r, tr: tr, profile: profile, lock: lock, sawLock: sawLock}
	}

	t.Run("file fsync failure", func(t *testing.T) {
		ops := defaultLockOps()
		ops.syncFile = func(*os.File) error { return errors.New("sync failed") }
		res := run(t, ops, codeInternal)
		if res.profile.verifyCalls != 0 {
			t.Fatalf("verify calls = %d after file fsync failure, want 0", res.profile.verifyCalls)
		}
		if _, err := os.Stat(res.lock); err != nil {
			t.Fatal("durable marker disappeared after a failed fsync")
		}
	})

	t.Run("directory fsync failure", func(t *testing.T) {
		ops := defaultLockOps()
		ops.syncDir = func(string) error { return errors.New("dir sync failed") }
		res := run(t, ops, codeInternal)
		if res.profile.verifyCalls != 0 {
			t.Fatalf("verify calls = %d after directory fsync failure, want 0", res.profile.verifyCalls)
		}
		if _, err := os.Stat(res.lock); err != nil {
			t.Fatal("durable marker disappeared after a failed directory fsync")
		}
	})

	t.Run("marker exists at verify", func(t *testing.T) {
		res := run(t, nil, "")
		if res.r.code != 0 {
			t.Fatalf("exit code = %d, want 0", res.r.code)
		}
		if !res.sawLock {
			t.Fatal("lock marker was not present when VERIFY ran")
		}
		if res.profile.verifyCalls != 1 {
			t.Fatalf("verify calls = %d, want 1", res.profile.verifyCalls)
		}
		if res.tr.beginCount != 1 || res.tr.endCount != 1 || res.tr.closeCount != 1 {
			t.Fatal("expected one transaction and one close")
		}
		if _, err := os.Stat(res.lock); !os.IsNotExist(err) {
			t.Fatal("lock marker was not removed after success")
		}
	})
}

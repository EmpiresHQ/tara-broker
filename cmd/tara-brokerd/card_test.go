package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func cardTestRun(t *testing.T, d cardDeps, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = cardCommand(args, strings.NewReader(stdin), &out, &errOut, d)
	return code, out.String(), errOut.String()
}

func cardTestScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tara-cardsign")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatalf("writing the fake helper script: %v", err)
	}
	return path
}

func cardTestTerminalDeps(answers ...string) cardDeps {
	return cardDeps{
		IsTerminal: func(io.Reader) bool { return true },
		ReadPassword: func(stdin io.Reader, stderr io.Writer, prompt string) ([]byte, error) {
			_, _ = io.WriteString(stderr, prompt)
			answer := ""
			if len(answers) > 0 {
				answer = answers[0]
				answers = answers[1:]
			}
			return []byte(answer), nil
		},
	}
}

func TestCardSetPin(t *testing.T) {
	t.Run("pipe writes mode 0600 and replaces atomically", func(t *testing.T) {
		dir := t.TempDir()
		pinPath := filepath.Join(dir, "card.pin")
		if err := os.WriteFile(pinPath, []byte("1111"), 0o644); err != nil {
			t.Fatalf("writing the old PIN file: %v", err)
		}
		code, stdout, stderr := cardTestRun(t, cardDeps{}, "4321\n", "set-pin", "--state-dir", dir)
		if code != 0 {
			t.Fatalf("card set-pin over a pipe exited %d, want 0 (stderr=%q)", code, stderr)
		}
		if strings.Contains(stdout+stderr, "4321") {
			t.Error("card set-pin printed the PIN value")
		}
		data, err := os.ReadFile(pinPath)
		if err != nil {
			t.Fatalf("reading card.pin: %v", err)
		}
		if string(data) != "4321" {
			t.Errorf("card.pin holds %d bytes, want the four digit PIN", len(data))
		}
		info, err := os.Stat(pinPath)
		if err != nil {
			t.Fatalf("stat of card.pin: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("card.pin mode = %04o, want 0600", perm)
		}
	})

	t.Run("terminal reads twice without echo", func(t *testing.T) {
		dir := t.TempDir()
		d := cardTestTerminalDeps("9876", "9876")
		code, stdout, stderr := cardTestRun(t, d, "", "set-pin", "--state-dir", dir)
		if code != 0 {
			t.Fatalf("card set-pin on a terminal exited %d, want 0 (stderr=%q)", code, stderr)
		}
		if strings.Contains(stdout+stderr, "9876") {
			t.Error("card set-pin echoed the PIN value")
		}
		if !strings.Contains(stderr, "New PIN1") || !strings.Contains(stderr, "Repeat PIN1") {
			t.Error("card set-pin did not ask for the PIN twice on the terminal")
		}
		data, err := os.ReadFile(filepath.Join(dir, "card.pin"))
		if err != nil {
			t.Fatalf("reading card.pin: %v", err)
		}
		if string(data) != "9876" {
			t.Errorf("card.pin holds %d bytes, want the four digit PIN", len(data))
		}
		info, err := os.Stat(filepath.Join(dir, "card.pin"))
		if err != nil {
			t.Fatalf("stat of card.pin: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("card.pin mode = %04o, want 0600", perm)
		}
	})

	t.Run("terminal mismatch is refused", func(t *testing.T) {
		dir := t.TempDir()
		pinPath := filepath.Join(dir, "card.pin")
		if err := os.WriteFile(pinPath, []byte("1111"), 0o600); err != nil {
			t.Fatalf("writing the old PIN file: %v", err)
		}
		d := cardTestTerminalDeps("1234", "1235")
		code, stdout, stderr := cardTestRun(t, d, "", "set-pin", "--state-dir", dir)
		if code != 1 {
			t.Fatalf("a PIN mismatch exited %d, want 1", code)
		}
		if !strings.Contains(stderr, "do not match") {
			t.Errorf("a PIN mismatch did not print the fixed mismatch message")
		}
		if strings.Contains(stdout+stderr, "1234") || strings.Contains(stdout+stderr, "1235") {
			t.Error("the mismatch output carries a PIN value")
		}
		data, err := os.ReadFile(pinPath)
		if err != nil {
			t.Fatalf("reading card.pin: %v", err)
		}
		if string(data) != "1111" {
			t.Error("a refused PIN change modified the existing PIN file")
		}
	})

	t.Run("invalid PIN is refused", func(t *testing.T) {
		for _, input := range []string{"12ab\n", "123\n", "1234567890123\n", "\n"} {
			dir := t.TempDir()
			code, stdout, stderr := cardTestRun(t, cardDeps{}, input, "set-pin", "--state-dir", dir)
			if code != 1 {
				t.Errorf("invalid PIN input exited %d, want 1", code)
			}
			if strings.Contains(stdout+stderr, strings.TrimSpace(input)) && strings.TrimSpace(input) != "" {
				t.Error("the refusal printed the invalid input")
			}
			if _, err := os.Stat(filepath.Join(dir, "card.pin")); !os.IsNotExist(err) {
				t.Error("an invalid PIN created a PIN file")
			}
		}
	})

	t.Run("changing PIN never removes a marker", func(t *testing.T) {
		dir := t.TempDir()
		lockPath := filepath.Join(dir, "card.lock")
		const marker = "tara-cardsign\n"
		if err := os.WriteFile(lockPath, []byte(marker), 0o600); err != nil {
			t.Fatalf("writing the lock marker: %v", err)
		}
		code, _, stderr := cardTestRun(t, cardDeps{}, "2468\n", "set-pin", "--state-dir", dir)
		if code != 0 {
			t.Fatalf("card set-pin with a marker present exited %d, want 0 (stderr=%q)", code, stderr)
		}
		data, err := os.ReadFile(lockPath)
		if err != nil {
			t.Fatalf("the lock marker is gone after a PIN change: %v", err)
		}
		if string(data) != marker {
			t.Error("a PIN change altered the lock marker")
		}
		pinData, err := os.ReadFile(filepath.Join(dir, "card.pin"))
		if err != nil {
			t.Fatalf("reading card.pin after the PIN change: %v", err)
		}
		if string(pinData) != "2468" {
			t.Errorf("card.pin holds %d bytes, want the four digit PIN", len(pinData))
		}
		info, err := os.Stat(filepath.Join(dir, "card.pin"))
		if err != nil {
			t.Fatalf("stat of card.pin: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("card.pin mode = %04o, want 0600", perm)
		}
	})

	t.Run("busy guard refuses a concurrent change", func(t *testing.T) {
		dir := t.TempDir()
		release, err := acquireCardGuard(filepath.Join(dir, "card.guard"))
		if err != nil {
			t.Fatalf("acquiring the guard for the test: %v", err)
		}
		defer func() { _ = release() }()
		code, _, stderr := cardTestRun(t, cardDeps{}, "1357\n", "set-pin", "--state-dir", dir)
		if code != 1 {
			t.Fatalf("card set-pin while the guard is held exited %d, want 1", code)
		}
		if !strings.Contains(stderr, "busy") {
			t.Errorf("card set-pin while the guard is held did not report busy")
		}
		if _, err := os.Stat(filepath.Join(dir, "card.pin")); !os.IsNotExist(err) {
			t.Error("card set-pin wrote the PIN while the guard was held")
		}
	})
}

func TestCardStatus(t *testing.T) {
	t.Run("reports helper mode lock and services without values", func(t *testing.T) {
		dir := t.TempDir()
		helper := cardTestScript(t, "printf '1\\n'\n")
		const pinValue = "918273"
		pinPath := filepath.Join(dir, "card.pin")
		if err := os.WriteFile(pinPath, []byte(pinValue), 0o600); err != nil {
			t.Fatalf("writing card.pin: %v", err)
		}
		lockPath := filepath.Join(dir, "card.lock")
		const lockMarker = "SYNTHETIC-LOCK-MARKER-8341"
		if err := os.WriteFile(lockPath, []byte(lockMarker), 0o600); err != nil {
			t.Fatalf("writing card.lock: %v", err)
		}
		code, stdout, stderr := cardTestRun(t, cardDeps{}, "",
			"status", "--state-dir", dir, "--card-helper", helper, "--card-services", "health,fines")
		if code != 0 {
			t.Fatalf("card status exited %d, want 0 (stderr=%q)", code, stderr)
		}
		for _, want := range []string{
			"helper: " + helper,
			"protocol: 1",
			"pin file: " + pinPath + " (mode 0600)",
			"lock: present",
			"services: health, fines",
		} {
			if !strings.Contains(stdout, want) {
				t.Errorf("card status output does not contain %q", want)
			}
		}
		if strings.Contains(stdout+stderr, pinValue) {
			t.Error("card status printed the PIN value")
		}
		if strings.Contains(stdout+stderr, lockMarker) {
			t.Error("card status printed the lock marker content")
		}
	})

	t.Run("missing pin wrong mode and absent lock", func(t *testing.T) {
		dir := t.TempDir()
		helper := cardTestScript(t, "printf '1\\n'\n")
		pinPath := filepath.Join(dir, "card.pin")
		if err := os.WriteFile(pinPath, []byte("551122"), 0o644); err != nil {
			t.Fatalf("writing card.pin: %v", err)
		}
		code, stdout, stderr := cardTestRun(t, cardDeps{}, "",
			"status", "--state-dir", dir, "--card-helper", helper)
		if code != 0 {
			t.Fatalf("card status exited %d, want 0 (stderr=%q)", code, stderr)
		}
		for _, want := range []string{
			"pin file: " + pinPath + " (mode 0644)",
			"lock: absent",
			"services: none",
		} {
			if !strings.Contains(stdout, want) {
				t.Errorf("card status output does not contain %q", want)
			}
		}
		if strings.Contains(stdout+stderr, "551122") {
			t.Error("card status printed the PIN value")
		}

		missingDir := t.TempDir()
		code, stdout, _ = cardTestRun(t, cardDeps{}, "",
			"status", "--state-dir", missingDir, "--card-helper", filepath.Join(missingDir, "no-helper"))
		if code != 0 {
			t.Errorf("card status with an unavailable helper exited %d, want 0", code)
		}
		if !strings.Contains(stdout, "protocol: unavailable") {
			t.Error("card status did not report the helper as unavailable")
		}
		if !strings.Contains(stdout, "pin file: "+filepath.Join(missingDir, "card.pin")+" (missing)") {
			t.Error("card status did not report the missing PIN file")
		}
	})

	t.Run("default helper beside executable and env services", func(t *testing.T) {
		if got := defaultCardHelperBeside("/opt/bin/tara-brokerd"); got != "/opt/bin/tara-cardsign" {
			t.Errorf("defaultCardHelperBeside = %q, want %q", got, "/opt/bin/tara-cardsign")
		}
		t.Setenv("TARA_BROKERD_CARD_SERVICES", " health , fines,health ")
		got := parseCardServicesList(flagOrEnv("", "TARA_BROKERD_CARD_SERVICES"))
		if want := []string{"health", "fines"}; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
			t.Errorf("TARA_BROKERD_CARD_SERVICES parsed to %q, want %q", got, want)
		}
		got = parseCardServicesList(flagOrEnv("eesti", "TARA_BROKERD_CARD_SERVICES"))
		if len(got) != 1 || got[0] != "eesti" {
			t.Errorf("the -card-services flag did not override the environment: %q", got)
		}

		dir := t.TempDir()
		probed := ""
		d := cardDeps{
			Executable: func() (string, error) { return "/opt/bin/tara-brokerd", nil },
			Probe: func(_ context.Context, helper string) (int, error) {
				probed = helper
				return 1, nil
			},
		}
		code, stdout, stderr := cardTestRun(t, d, "", "status", "--state-dir", dir, "--card-services", "health")
		if code != 0 {
			t.Fatalf("card status with the default helper exited %d, want 0 (stderr=%q)", code, stderr)
		}
		if probed != "/opt/bin/tara-cardsign" {
			t.Errorf("card status probed helper %q, want the sibling of the executable", probed)
		}
		if !strings.Contains(stdout, "helper: /opt/bin/tara-cardsign") {
			t.Error("card status did not show the default helper path")
		}
		if !strings.Contains(stdout, "protocol: 1") {
			t.Error("card status did not show the probed protocol")
		}
	})
}

func TestCardUnlockAsks(t *testing.T) {
	writeLock := func(t *testing.T, dir string) string {
		t.Helper()
		path := filepath.Join(dir, "card.lock")
		if err := os.WriteFile(path, []byte("tara-cardsign\n"), 0o600); err != nil {
			t.Fatalf("writing card.lock: %v", err)
		}
		return path
	}

	t.Run("default answer is no", func(t *testing.T) {
		dir := t.TempDir()
		lockPath := writeLock(t, dir)
		code, stdout, stderr := cardTestRun(t, cardDeps{}, "\n", "unlock", "--state-dir", dir)
		if code != 1 {
			t.Fatalf("card unlock with the default answer exited %d, want 1", code)
		}
		if !strings.Contains(stderr, "[y/N]") || !strings.Contains(stderr, "PIN1") {
			t.Error("card unlock did not ask the explicit default-no PIN1 confirmation")
		}
		if strings.Contains(stdout, "removed") {
			t.Error("card unlock reported removal for the default no answer")
		}
		if _, err := os.Stat(lockPath); err != nil {
			t.Error("the default answer removed the card lock")
		}
	})

	t.Run("explicit no keeps the lock", func(t *testing.T) {
		dir := t.TempDir()
		lockPath := writeLock(t, dir)
		code, _, _ := cardTestRun(t, cardDeps{}, "n\n", "unlock", "--state-dir", dir)
		if code != 1 {
			t.Fatalf("card unlock with n exited %d, want 1", code)
		}
		if _, err := os.Stat(lockPath); err != nil {
			t.Error("an explicit no removed the card lock")
		}
	})

	t.Run("busy guard rejects before removing", func(t *testing.T) {
		dir := t.TempDir()
		lockPath := writeLock(t, dir)
		release, err := acquireCardGuard(filepath.Join(dir, "card.guard"))
		if err != nil {
			t.Fatalf("acquiring the guard for the test: %v", err)
		}
		code, _, stderr := cardTestRun(t, cardDeps{}, "y\n", "unlock", "--state-dir", dir)
		_ = release()
		if code != 1 {
			t.Fatalf("card unlock while the guard is held exited %d, want 1", code)
		}
		if !strings.Contains(stderr, "busy") {
			t.Errorf("card unlock while the guard is held did not report busy")
		}
		if _, err := os.Stat(lockPath); err != nil {
			t.Error("card unlock removed the lock while the guard was held")
		}
	})

	t.Run("yes removes the lock", func(t *testing.T) {
		dir := t.TempDir()
		lockPath := writeLock(t, dir)
		code, stdout, stderr := cardTestRun(t, cardDeps{}, "y\n", "unlock", "--state-dir", dir)
		if code != 0 {
			t.Fatalf("card unlock with y exited %d, want 0 (stderr=%q)", code, stderr)
		}
		if !strings.Contains(stdout, "removed") {
			t.Error("card unlock with y did not report removal")
		}
		if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
			t.Error("card unlock with y left the card lock in place")
		}
	})

	t.Run("answers on an open stdin without waiting for EOF", func(t *testing.T) {
		cases := []struct {
			name      string
			answer    string
			wantCode  int
			lockStays bool
		}{
			{"default no", "\n", 1, true},
			{"yes", "y\n", 0, false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				lockPath := writeLock(t, dir)
				pr, pw := io.Pipe()
				done := make(chan int, 1)
				var stdout, stderr bytes.Buffer
				go func() {
					done <- cardCommand([]string{"unlock", "--state-dir", dir}, pr, &stdout, &stderr, cardDeps{})
				}()
				if _, err := io.WriteString(pw, tc.answer); err != nil {
					t.Fatalf("writing the confirmation: %v", err)
				}
				// Keep pw open: the command must return on the newline alone.
				select {
				case code := <-done:
					if code != tc.wantCode {
						t.Errorf("card unlock exited %d, want %d (stderr=%q)", code, tc.wantCode, stderr.String())
					}
				case <-time.After(time.Second):
					_ = pw.Close()
					t.Fatal("card unlock waited for EOF instead of returning on the newline")
				}
				_ = pw.Close()
				_, statErr := os.Stat(lockPath)
				if lockPresent := statErr == nil; lockPresent != tc.lockStays {
					t.Errorf("lock present = %t, want %t", lockPresent, tc.lockStays)
				}
			})
		}
	})

	t.Run("not locked is reported without removing", func(t *testing.T) {
		dir := t.TempDir()
		code, stdout, _ := cardTestRun(t, cardDeps{}, "", "unlock", "--state-dir", dir)
		if code != 0 {
			t.Errorf("card unlock without a lock exited %d, want 0", code)
		}
		if !strings.Contains(stdout, "not locked") {
			t.Error("card unlock without a lock did not say it was not locked")
		}
	})
}

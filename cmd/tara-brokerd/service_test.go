package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type serviceRunnerCall struct {
	name string
	args []string
}

type serviceRunner struct {
	calls  []serviceRunnerCall
	err    error
	onCall func(name string, args []string)
}

func (r *serviceRunner) run(_ context.Context, name string, args ...string) error {
	copied := append([]string(nil), args...)
	r.calls = append(r.calls, serviceRunnerCall{name: name, args: copied})
	if r.onCall != nil {
		r.onCall(name, copied)
	}
	return r.err
}

func runServiceTest(d serviceDeps, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := serviceCommand(args, &stdout, &stderr, d)
	return code, stdout.String(), stderr.String()
}

func writeServiceAddresses(t *testing.T, stateDir, dashboardAddr string) {
	t.Helper()
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("creating the state directory: %v", err)
	}
	content := `{"mcp_addr":"127.0.0.1:8787","dashboard_addr":"` + dashboardAddr + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(stateDir, "addresses.json"), []byte(content), 0o600); err != nil {
		t.Fatalf("writing addresses.json: %v", err)
	}
}

func writeServiceFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("creating the parent directory: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("writing the test file: %v", err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("setting the test file mode: %v", err)
	}
}

func serviceTestDeps(home, stateDir, executable string, runner *serviceRunner) serviceDeps {
	return serviceDeps{
		GOOS:     "linux",
		Home:     home,
		StateDir: stateDir,
		Executable: func() (string, error) {
			return executable, nil
		},
		Run: runner.run,
	}
}

func assertSystemctlCalls(t *testing.T, runner *serviceRunner, want [][]string) {
	t.Helper()
	if len(runner.calls) != len(want) {
		t.Fatalf("systemctl calls = %d, want %d", len(runner.calls), len(want))
	}
	for i, wantArgs := range want {
		call := runner.calls[i]
		if call.name != "systemctl" {
			t.Errorf("call %d program = %q, want systemctl", i, call.name)
		}
		if !slices.Equal(call.args, wantArgs) {
			t.Errorf("call %d args = %q, want %q", i, call.args, wantArgs)
		}
	}
}

func TestServiceInstallLinux(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(t.TempDir(), "state")
	if _, err := os.Stat(stateDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state directory exists before install (stat error: %v)", err)
	}
	source := filepath.Join(t.TempDir(), "tara-brokerd-src")
	writeServiceFile(t, source, "test binary\n", 0o755)
	// The systemd unit's StateDirectory= creates the state directory before
	// the daemon starts; the fake runner does the same when enable --now runs.
	runner := &serviceRunner{onCall: func(name string, args []string) {
		if name == "systemctl" && slices.Contains(args, "enable") {
			writeServiceAddresses(t, stateDir, "127.0.0.1:9123")
		}
	}}
	d := serviceTestDeps(home, stateDir, source, runner)

	code, stdout, stderr := runServiceTest(d, "install")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", code, stderr)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty", stderr)
	}
	if want := "dashboard: http://127.0.0.1:9123/\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}

	unitPath := filepath.Join(home, ".config", "systemd", "user", "tara-brokerd.service")
	got, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatalf("reading the written unit: %v", err)
	}
	if !bytes.Equal(got, serviceUnit) {
		t.Errorf("written unit does not equal the embedded unit (%d bytes vs %d)", len(got), len(serviceUnit))
	}
	if len(serviceUnit) == 0 {
		t.Error("the embedded unit is empty")
	}
	if !strings.Contains(string(serviceUnit), "ExecStart=%h/.local/bin/tara-brokerd run") {
		t.Error("the embedded unit does not start tara-brokerd from ~/.local/bin")
	}
	for _, want := range []string{"StateDirectory=tara-brokerd", "StateDirectoryMode=0700"} {
		if !strings.Contains(string(serviceUnit), want) {
			t.Errorf("the embedded unit does not contain %q", want)
		}
	}
	const wantReadWrite = "ReadWritePaths=%h/.local/bin"
	if !strings.Contains(string(serviceUnit), wantReadWrite+"\n") {
		t.Errorf("the embedded unit does not contain %q, so the binary directory stays read-only under ProtectSystem=strict", wantReadWrite)
	}
	for _, line := range strings.Split(string(serviceUnit), "\n") {
		if strings.HasPrefix(line, "ReadWritePaths=") && line != wantReadWrite {
			t.Errorf("the embedded unit has an unexpected %q, want only %q and no state-directory exception", line, wantReadWrite)
		}
	}
	assertSystemctlCalls(t, runner, [][]string{
		{"--user", "daemon-reload"},
		{"--user", "enable", "--now", "tara-brokerd"},
	})
}

func TestServiceInstallCopiesBinary(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(t.TempDir(), "state")
	writeServiceAddresses(t, stateDir, "127.0.0.1:9124")
	const content = "#!/bin/sh\necho test-binary\n"
	realSource := filepath.Join(t.TempDir(), "real-tara-brokerd")
	writeServiceFile(t, realSource, content, 0o700)
	link := filepath.Join(t.TempDir(), "linked-tara-brokerd")
	if err := os.Symlink(realSource, link); err != nil {
		t.Fatalf("creating the symlink: %v", err)
	}
	runner := &serviceRunner{}
	d := serviceTestDeps(home, stateDir, link, runner)

	code, stdout, stderr := runServiceTest(d, "install")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stdout=%q stderr=%q", code, stdout, stderr)
	}

	target := filepath.Join(home, ".local", "bin", "tara-brokerd")
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("reading the copied binary: %v", err)
	}
	if string(got) != content {
		t.Errorf("copied binary = %q, want %q", string(got), content)
	}
	info, err := os.Lstat(target)
	if err != nil {
		t.Fatalf("stating the copied binary: %v", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Error("the installed binary is a symlink, want a copied regular file")
	}
	if info.Mode().Perm() != 0o755 {
		t.Errorf("copied binary mode = %04o, want 0755", info.Mode().Perm())
	}
	entries, err := os.ReadDir(filepath.Dir(target))
	if err != nil {
		t.Fatalf("reading the binary directory: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "tara-brokerd" {
		t.Errorf("binary directory entries = %d, want only tara-brokerd", len(entries))
	}
}

func TestServiceInstallAlreadyInPlace(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(t.TempDir(), "state")
	writeServiceAddresses(t, stateDir, "127.0.0.1:9125")
	target := filepath.Join(home, ".local", "bin", "tara-brokerd")
	writeServiceFile(t, target, "already-here\n", 0o700)
	runner := &serviceRunner{}
	d := serviceTestDeps(home, stateDir, target, runner)

	code, stdout, stderr := runServiceTest(d, "install")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stdout=%q stderr=%q", code, stdout, stderr)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("reading the binary already in place: %v", err)
	}
	if string(got) != "already-here\n" {
		t.Errorf("binary content = %q, want it unchanged", string(got))
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatalf("stating the binary already in place: %v", err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("binary mode = %04o, want 0700 unchanged", info.Mode().Perm())
	}
	entries, err := os.ReadDir(filepath.Dir(target))
	if err != nil {
		t.Fatalf("reading the binary directory: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "tara-brokerd" {
		t.Errorf("binary directory entries = %d, want only tara-brokerd", len(entries))
	}
	assertSystemctlCalls(t, runner, [][]string{
		{"--user", "daemon-reload"},
		{"--user", "enable", "--now", "tara-brokerd"},
	})
}

func TestServiceInstallMacOSPointsToBrew(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(t.TempDir(), "state")
	runner := &serviceRunner{}
	d := serviceTestDeps(home, stateDir, "", runner)
	d.GOOS = "darwin"

	code, stdout, stderr := runServiceTest(d, "install")
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	const want = "tara-brokerd: on macOS install with Homebrew: brew services start tara-broker\n"
	if stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
	if len(runner.calls) != 0 {
		t.Errorf("runner calls = %d, want 0", len(runner.calls))
	}
	if _, err := os.Stat(filepath.Join(home, ".local")); !errors.Is(err, os.ErrNotExist) {
		t.Error("macOS install created files under the home directory")
	}
}

func TestServiceInstallUnsupported(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(t.TempDir(), "state")
	runner := &serviceRunner{}
	d := serviceTestDeps(home, stateDir, "", runner)
	d.GOOS = "windows"

	code, stdout, stderr := runServiceTest(d, "install")
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	const want = "tara-brokerd: service install is not supported on windows yet\n"
	if stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
	if len(runner.calls) != 0 {
		t.Errorf("runner calls = %d, want 0", len(runner.calls))
	}
	if _, err := os.Stat(filepath.Join(home, ".config")); !errors.Is(err, os.ErrNotExist) {
		t.Error("unsupported install created service files under the home directory")
	}
}

func TestServiceUninstall(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(t.TempDir(), "state")
	unitPath := filepath.Join(home, ".config", "systemd", "user", "tara-brokerd.service")
	binaryPath := filepath.Join(home, ".local", "bin", "tara-brokerd")
	writeServiceFile(t, unitPath, "unit content\n", 0o644)
	writeServiceFile(t, binaryPath, "binary content\n", 0o755)
	stateFile := filepath.Join(stateDir, "broker.db")
	writeServiceFile(t, stateFile, "state content\n", 0o600)
	runner := &serviceRunner{}
	d := serviceTestDeps(home, stateDir, "", runner)

	code, stdout, stderr := runServiceTest(d, "uninstall")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr=%q", code, stderr)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty", stderr)
	}
	want := "removed " + unitPath + "; kept " + binaryPath + " and " + stateDir + "\n"
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	if _, err := os.Stat(unitPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the unit still exists after uninstall (stat error: %v)", err)
	}
	gotBinary, err := os.ReadFile(binaryPath)
	if err != nil {
		t.Fatalf("reading the binary after uninstall: %v", err)
	}
	if string(gotBinary) != "binary content\n" {
		t.Errorf("binary content = %q, want it kept", string(gotBinary))
	}
	gotState, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatalf("reading the state after uninstall: %v", err)
	}
	if string(gotState) != "state content\n" {
		t.Errorf("state content = %q, want it kept", string(gotState))
	}
	assertSystemctlCalls(t, runner, [][]string{
		{"--user", "disable", "--now", "tara-brokerd"},
	})
}

func TestDeployUnitIsRelativeSymlink(t *testing.T) {
	link := filepath.Join("..", "..", "deploy", "tara-brokerd.service")
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatalf("deploy/tara-brokerd.service is not a symlink: %v", err)
	}
	const want = "../cmd/tara-brokerd/tara-brokerd.service"
	if target != want {
		t.Errorf("deploy symlink target = %q, want %q", target, want)
	}
}

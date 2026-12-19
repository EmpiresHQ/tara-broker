package main

// The tests run the built command, not its functions: the exit codes, the
// standard output and the state it leaves behind are the behaviour an operator
// and systemd see, and they are what these tests assert.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/daemon"
	"github.com/EmpiresHQ/tara-broker/dashboard"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/update"
)

// binaryPath is the tara-brokerd binary under test, built once by TestMain.
var binaryPath string

func TestMain(m *testing.M) {
	os.Exit(testMain(m))
}

// testMain builds the command into a temporary directory and runs the tests
// against that binary.
func testMain(m *testing.M) int {
	dir, err := os.MkdirTemp("", "tara-brokerd-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot create a temporary directory:", err)
		return 1
	}
	defer os.RemoveAll(dir)

	overlayPath, err := cheapPasswordOverlay(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot prepare the test build overlay:", err)
		return 1
	}
	bin := filepath.Join(dir, "tara-brokerd")
	build := exec.Command("go", "build", "-overlay="+overlayPath, "-o", bin, ".")
	build.Env = append(os.Environ(), "GOPROXY=off")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "cannot build tara-brokerd: %v\n%s\n", err, out)
		return 1
	}
	binaryPath = bin
	return m.Run()
}

// cheapPasswordOverlay writes a temporary overlay that lowers the dashboard's
// PBKDF2 iteration count to 1000 for the test binary only. The production
// build is not changed.
func cheapPasswordOverlay(dir string) (string, error) {
	src, err := filepath.Abs(filepath.Join("..", "..", "dashboard", "password.go"))
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return "", err
	}
	const production = "passwordIterations    = 600000"
	const cheap = "passwordIterations    = 1000"
	if strings.Count(string(data), production) != 1 {
		return "", errors.New("dashboard/password.go does not contain the production passwordIterations constant")
	}
	patchedPath := filepath.Join(dir, "password.go")
	patched := strings.Replace(string(data), production, cheap, 1)
	if err := os.WriteFile(patchedPath, []byte(patched), 0o600); err != nil {
		return "", err
	}
	overlay := struct {
		Replace map[string]string
	}{Replace: map[string]string{src: patchedPath}}
	out, err := json.Marshal(overlay)
	if err != nil {
		return "", err
	}
	overlayPath := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlayPath, out, 0o600); err != nil {
		return "", err
	}
	return overlayPath, nil
}

// result is what one run of the binary left behind.
type result struct {
	stdout string
	stderr string
	code   int
}

// runTimeout bounds one run of the binary. No test waits on it in the passing
// path: it only turns a command that fails to exit into a test failure instead
// of a hung suite.
const runTimeout = 30 * time.Second

// requireCheapHashIterations checks that the test binary produced the cheap
// 1000-iteration admin hash instead of the production 600000-iteration one. It
// never prints the hash.
func requireCheapHashIterations(t *testing.T, hash string) {
	t.Helper()
	prefix := ""
	if parts := strings.Split(hash, "$"); len(parts) == 4 {
		prefix = parts[0] + "$" + parts[1] + "$"
	}
	if prefix != "pbkdf2-sha256$1000$" {
		t.Fatalf("stored hash prefix %q, want pbkdf2-sha256$1000$", prefix)
	}
}

// runBin runs the binary with args, feeding stdin, and reports what it did.
func runBin(t *testing.T, stdin string, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binaryPath, args...)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("running tara-brokerd %v: %v", args, err)
		}
		code = exit.ExitCode()
	}
	return result{stdout: stdout.String(), stderr: stderr.String(), code: code}
}

// TestUsage: no argument, "help" and an unknown subcommand all print the usage
// on standard error and exit 2.
func TestUsage(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"no arguments", nil},
		{"help", []string{"help"}},
		{"unknown subcommand", []string{"no-such-command"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := runBin(t, "", c.args...)
			if res.code != 2 {
				t.Errorf("exit code = %d, want 2", res.code)
			}
			if !strings.HasPrefix(res.stderr, "usage: tara-brokerd") {
				t.Errorf("stderr = %q, want it to start with %q", res.stderr, "usage: tara-brokerd")
			}
			if res.stdout != "" {
				t.Errorf("stdout = %q, want nothing on standard output", res.stdout)
			}
		})
	}
}

// TestVersion: "version" prints the command's name and its version.
func TestVersion(t *testing.T) {
	res := runBin(t, "", "version")
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0", res.code)
	}
	const want = "tara-brokerd dev\n"
	if res.stdout != want {
		t.Errorf("stdout = %q, want %q", res.stdout, want)
	}
	if res.stderr != "" {
		t.Errorf("stderr = %q, want nothing on standard error", res.stderr)
	}
}

// TestSetPasswordFromStdin: a password read from a pipe is stored as its hash,
// with the one audit row of the change, and never printed.
func TestSetPasswordFromStdin(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	const password = "correct-horse-battery"

	res := runBin(t, password+"\n", "admin", "set-password", "--state-dir", dir)
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0", res.code)
	}
	if strings.Contains(res.stdout+res.stderr, password) {
		t.Fatalf("the command printed the password")
	}

	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open after set-password: %v", err)
	}
	defer st.Close()

	hash, err := st.AdminHash()
	if err != nil {
		t.Fatalf("AdminHash: %v", err)
	}
	requireCheapHashIterations(t, hash)
	if !dashboard.CheckPassword(hash, password) {
		t.Errorf("the stored hash does not accept the password that was set")
	}
	if dashboard.CheckPassword(hash, "another-password-123") {
		t.Errorf("the stored hash accepts a password that was never set")
	}

	rows, err := st.AuditList(0, 10)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("audit holds %d rows, want 1", len(rows))
	}
	row := rows[0]
	if row.Kind != "admin" || row.Agent != "cli" || row.Tool != "set-password" || row.Outcome != "ok" {
		t.Errorf("audit row = kind %q, agent %q, tool %q, outcome %q; want admin, cli, set-password, ok",
			row.Kind, row.Agent, row.Tool, row.Outcome)
	}
}

// TestSetPasswordStateDirFromEnv: when --state-dir is not given, admin
// set-password uses the directory named by TARA_BROKERD_STATE_DIR.
func TestSetPasswordStateDirFromEnv(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	t.Setenv("TARA_BROKERD_STATE_DIR", dir)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	const password = "env-state-directory-password"

	res := runBin(t, password+"\n", "admin", "set-password")
	if res.code != 0 {
		t.Fatalf("exit code = %d, want 0", res.code)
	}
	if strings.Contains(res.stdout+res.stderr, password) {
		t.Fatalf("the command printed the password")
	}

	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open after set-password: %v", err)
	}
	defer st.Close()

	hash, err := st.AdminHash()
	if err != nil {
		t.Fatalf("AdminHash in the environment's state directory: %v", err)
	}
	requireCheapHashIterations(t, hash)
	if !dashboard.CheckPassword(hash, password) {
		t.Errorf("the stored hash does not accept the password that was set")
	}
}

// TestSetPasswordWhileRunning: while a daemon holds the state directory the
// command refuses with the one message an operator can act on, and changes
// nothing.
func TestSetPasswordWhileRunning(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	res := runBin(t, "correct-horse-battery\n", "admin", "set-password", "--state-dir", dir)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1", res.code)
	}
	const want = "tara-brokerd is already running on this state directory"
	if !strings.Contains(res.stderr, want) {
		t.Errorf("stderr = %q, want it to contain %q", res.stderr, want)
	}
	if _, err := st.AdminHash(); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("AdminHash = %v, want store.ErrNotFound: a refused run must not set a hash", err)
	}
}

// TestRunRejectsWildcardAddress: "run" refuses an address that is not loopback
// or Tailscale, before it reports readiness.
func TestRunRejectsWildcardAddress(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	res := runBin(t, "", "run",
		"--state-dir", dir,
		"--mcp-addr", "0.0.0.0:8787",
		"--dashboard-addr", "127.0.0.1:0",
	)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1", res.code)
	}
	const want = "listen address must be a loopback or Tailscale IP address"
	if !strings.Contains(res.stderr, want) {
		t.Errorf("stderr = %q, want it to contain %q", res.stderr, want)
	}
	if strings.Contains(res.stdout, "mcp:") {
		t.Errorf("stdout = %q: ready was called for an address the daemon refuses", res.stdout)
	}
}

// TestRunBusyPortHint: when a port is already in use, "run" prints the one
// line that names the flags which choose other ports.
func TestRunBusyPortHint(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	dir := filepath.Join(t.TempDir(), "state")
	res := runBin(t, "", "run",
		"--state-dir", dir,
		"--mcp-addr", ln.Addr().String(),
		"--dashboard-addr", "127.0.0.1:0",
	)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1", res.code)
	}
	const hint = `another program uses that port; start with -mcp-addr and -dashboard-addr, and give the dashboard address to "agents install -dashboard"`
	if !strings.HasSuffix(res.stderr, hint+"\n") {
		t.Errorf("stderr = %q, want it to end with the busy-port hint %q", res.stderr, hint)
	}
	if got := strings.Count(res.stderr, hint); got != 1 {
		t.Errorf("busy-port hint printed %d times, want 1", got)
	}
	if strings.Contains(res.stdout, "mcp:") {
		t.Errorf("stdout = %q: ready was called although a port is in use", res.stdout)
	}
}

// fakeUpdateChecker is the release feed of the update command tests.
type fakeUpdateChecker struct {
	latestTag   string
	latestErr   error
	fetchBinary []byte
	fetchErr    error
	latestCalls int
	fetchTags   []string
}

func (f *fakeUpdateChecker) Latest(context.Context) (string, error) {
	f.latestCalls++
	if f.latestErr != nil {
		return "", f.latestErr
	}
	return f.latestTag, nil
}

func (f *fakeUpdateChecker) Fetch(_ context.Context, tag string) ([]byte, error) {
	f.fetchTags = append(f.fetchTags, tag)
	if f.fetchErr != nil {
		return nil, f.fetchErr
	}
	return append([]byte(nil), f.fetchBinary...), nil
}

// runUpdateTest runs updateCommand in-process with the injected deps.
func runUpdateTest(d daemon.UpdateCommandOptions, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := updateCommand(args, &stdout, &stderr, d)
	return code, stdout.String(), stderr.String()
}

// TestUpdateCommand checks each outcome of "tara-brokerd update" and the exact
// line it prints.
func TestUpdateCommand(t *testing.T) {
	t.Run("development build", func(t *testing.T) {
		checker := &fakeUpdateChecker{latestTag: "v1.2.4", fetchBinary: []byte("new binary")}
		code, stdout, stderr := runUpdateTest(daemon.UpdateCommandOptions{
			Version: "dev",
			GOOS:    "linux",
			Checker: checker,
		})
		if code != 0 {
			t.Errorf("exit code = %d, want 0", code)
		}
		if want := "a development build does not update\n"; stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
		if stderr != "" {
			t.Errorf("stderr = %q, want empty", stderr)
		}
		if checker.latestCalls != 0 {
			t.Errorf("a development build asked for the latest release %d times, want 0", checker.latestCalls)
		}
	})

	t.Run("already up to date on Linux", func(t *testing.T) {
		checker := &fakeUpdateChecker{latestTag: "v1.2.3"}
		code, stdout, stderr := runUpdateTest(daemon.UpdateCommandOptions{
			Version: "v1.2.3",
			GOOS:    "linux",
			Checker: checker,
			Executable: func() (string, error) {
				t.Errorf("an up-to-date binary looked up its executable, want no lookup")
				return "", nil
			},
		})
		if code != 0 {
			t.Errorf("exit code = %d, want 0", code)
		}
		if want := "already up to date (v1.2.3)\n"; stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
		if stderr != "" {
			t.Errorf("stderr = %q, want empty", stderr)
		}
		if len(checker.fetchTags) != 0 {
			t.Errorf("an up-to-date binary fetched %v, want nothing", checker.fetchTags)
		}
	})

	t.Run("updated on Linux", func(t *testing.T) {
		exe := filepath.Join(t.TempDir(), "tara-brokerd")
		if err := os.WriteFile(exe, []byte("old binary"), 0o644); err != nil {
			t.Fatalf("writing the old binary: %v", err)
		}
		checker := &fakeUpdateChecker{latestTag: "v1.2.4", fetchBinary: []byte("new binary")}
		var replacedPath string
		code, stdout, stderr := runUpdateTest(daemon.UpdateCommandOptions{
			Version:    "v1.2.3",
			GOOS:       "linux",
			Checker:    checker,
			Executable: func() (string, error) { return exe, nil },
			Writable:   func(string) bool { return true },
			Replace: func(path string, binary []byte) error {
				replacedPath = path
				return update.Replace(path, binary)
			},
		})
		if code != 0 {
			t.Errorf("exit code = %d, want 0; stderr=%q", code, stderr)
		}
		if want := "updated to v1.2.4; restart the service: systemctl --user restart tara-brokerd\n"; stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
		if stderr != "" {
			t.Errorf("stderr = %q, want empty", stderr)
		}
		if len(checker.fetchTags) != 1 || checker.fetchTags[0] != "v1.2.4" {
			t.Errorf("fetched tags = %v, want only %q", checker.fetchTags, "v1.2.4")
		}
		if replacedPath != exe {
			t.Errorf("replaced path = %q, want %q", replacedPath, exe)
		}
		got, err := os.ReadFile(exe)
		if err != nil {
			t.Fatalf("reading the replaced binary: %v", err)
		}
		if string(got) != "new binary" {
			t.Errorf("the binary on disk is not the fetched release")
		}
		info, err := os.Stat(exe)
		if err != nil {
			t.Fatalf("stat of the replaced binary: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o755 {
			t.Errorf("the replaced binary's mode = %o, want %o", perm, 0o755)
		}
	})

	t.Run("macOS newer", func(t *testing.T) {
		checker := &fakeUpdateChecker{latestTag: "v1.2.4", fetchBinary: []byte("new binary")}
		executableCalled := false
		writableCalled := false
		replaceCalled := false
		code, stdout, stderr := runUpdateTest(daemon.UpdateCommandOptions{
			Version: "v1.2.3",
			GOOS:    "darwin",
			Checker: checker,
			Executable: func() (string, error) {
				executableCalled = true
				return "", nil
			},
			Writable: func(string) bool {
				writableCalled = true
				return true
			},
			Replace: func(string, []byte) error {
				replaceCalled = true
				return nil
			},
		})
		if code != 0 {
			t.Errorf("exit code = %d, want 0", code)
		}
		if want := "brew upgrade tara-broker && brew services restart tara-broker\n"; stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
		if stderr != "" {
			t.Errorf("stderr = %q, want empty", stderr)
		}
		if len(checker.fetchTags) != 0 {
			t.Errorf("macOS fetched %v, want nothing", checker.fetchTags)
		}
		if executableCalled || writableCalled || replaceCalled {
			t.Errorf("macOS touched the binary (executable %v, writable %v, replace %v), want nothing touched",
				executableCalled, writableCalled, replaceCalled)
		}
	})

	t.Run("macOS up to date", func(t *testing.T) {
		checker := &fakeUpdateChecker{latestTag: "v1.2.3"}
		code, stdout, stderr := runUpdateTest(daemon.UpdateCommandOptions{
			Version: "v1.2.3",
			GOOS:    "darwin",
			Checker: checker,
		})
		if code != 0 {
			t.Errorf("exit code = %d, want 0", code)
		}
		if want := "already up to date (v1.2.3)\n"; stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
		if stderr != "" {
			t.Errorf("stderr = %q, want empty", stderr)
		}
	})

	t.Run("Linux not writable", func(t *testing.T) {
		exe := filepath.Join(t.TempDir(), "tara-brokerd")
		if err := os.WriteFile(exe, []byte("old binary"), 0o755); err != nil {
			t.Fatalf("writing the old binary: %v", err)
		}
		checker := &fakeUpdateChecker{latestTag: "v1.2.4", fetchBinary: []byte("new binary")}
		code, stdout, stderr := runUpdateTest(daemon.UpdateCommandOptions{
			Version:    "v1.2.3",
			GOOS:       "linux",
			Checker:    checker,
			Executable: func() (string, error) { return exe, nil },
			Writable:   func(string) bool { return false },
		})
		if code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if want := "tara-brokerd: the running binary is not writable\n"; stderr != want {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
		if len(checker.fetchTags) != 0 {
			t.Errorf("a non-writable binary fetched %v, want nothing", checker.fetchTags)
		}
	})

	t.Run("check fails", func(t *testing.T) {
		checker := &fakeUpdateChecker{latestErr: errors.New("the release check failed")}
		code, stdout, stderr := runUpdateTest(daemon.UpdateCommandOptions{
			Version: "v1.2.3",
			GOOS:    "linux",
			Checker: checker,
		})
		if code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if want := "tara-brokerd: the release check failed\n"; stderr != want {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
	})

	t.Run("fetch fails", func(t *testing.T) {
		exe := filepath.Join(t.TempDir(), "tara-brokerd")
		if err := os.WriteFile(exe, []byte("old binary"), 0o755); err != nil {
			t.Fatalf("writing the old binary: %v", err)
		}
		checker := &fakeUpdateChecker{
			latestTag: "v1.2.4",
			fetchErr:  errors.New("the release signature does not verify"),
		}
		replaceCalled := false
		code, stdout, stderr := runUpdateTest(daemon.UpdateCommandOptions{
			Version:    "v1.2.3",
			GOOS:       "linux",
			Checker:    checker,
			Executable: func() (string, error) { return exe, nil },
			Writable:   func(string) bool { return true },
			Replace: func(string, []byte) error {
				replaceCalled = true
				return nil
			},
		})
		if code != 1 {
			t.Errorf("exit code = %d, want 1", code)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if want := "tara-brokerd: the release signature does not verify\n"; stderr != want {
			t.Errorf("stderr = %q, want %q", stderr, want)
		}
		if replaceCalled {
			t.Errorf("a failed fetch replaced the binary, want nothing replaced")
		}
	})

	t.Run("extra argument", func(t *testing.T) {
		code, stdout, stderr := runUpdateTest(daemon.UpdateCommandOptions{Version: "v1.2.3", GOOS: "linux", Checker: &fakeUpdateChecker{latestTag: "v1.2.3"}}, "now")
		if code != 2 {
			t.Errorf("exit code = %d, want 2", code)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if !strings.HasPrefix(stderr, "usage: tara-brokerd") {
			t.Errorf("stderr = %q, want it to start with %q", stderr, "usage: tara-brokerd")
		}
	})
}

// TestRunRejectsUnknownCardService: "run" refuses a card service name that is
// not a known portal before it reports readiness.
func TestRunRejectsUnknownCardService(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	res := runBin(t, "", "run",
		"--state-dir", dir,
		"--mcp-addr", "127.0.0.1:0",
		"--dashboard-addr", "127.0.0.1:0",
		"--card-services", "nope",
	)
	if res.code != 1 {
		t.Fatalf("exit code = %d, want 1 (stderr=%q)", res.code, res.stderr)
	}
	const want = `unknown card service "nope"`
	if !strings.Contains(res.stderr, want) {
		t.Errorf("stderr = %q, want it to contain %q", res.stderr, want)
	}
	if strings.Contains(res.stdout, "mcp:") {
		t.Errorf("stdout = %q: ready was called for a refused card service", res.stdout)
	}
}

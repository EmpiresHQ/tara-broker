package main

// The tests run the built command, not its functions: the exit codes, the
// standard output and the state it leaves behind are the behaviour an operator
// and systemd see, and they are what these tests assert.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/dashboard"
	"github.com/EmpiresHQ/tara-broker/store"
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

	bin := filepath.Join(dir, "tara-brokerd")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Env = append(os.Environ(), "GOPROXY=off")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "cannot build tara-brokerd: %v\n%s\n", err, out)
		return 1
	}
	binaryPath = bin
	return m.Run()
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

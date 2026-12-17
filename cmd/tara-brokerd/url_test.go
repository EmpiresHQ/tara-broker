package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeURLAddresses writes addresses.json into a state directory with the
// given content, creating the directory when needed.
func writeURLAddresses(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("creating the state directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "addresses.json"), []byte(content), 0o600); err != nil {
		t.Fatalf("writing addresses.json: %v", err)
	}
}

// urlNoDaemonLine is the one line stderr must carry when no addresses file or
// no asked address is there.
func urlNoDaemonLine(dir string) string {
	return "the daemon is not running or has not written its addresses yet (" + filepath.Join(dir, "addresses.json") + ")\n"
}

// TestURLPrintsBoth: without an argument the command prints both URLs on
// standard output, exactly as aligned, and exits 0.
func TestURLPrintsBoth(t *testing.T) {
	dir := t.TempDir()
	writeURLAddresses(t, dir, `{"mcp_addr":"127.0.0.1:9122","dashboard_addr":"127.0.0.1:9123"}`+"\n")

	res := runBin(t, "", "url", "--state-dir", dir)
	if res.code != 0 {
		t.Errorf("exit code = %d, want 0 (stderr: %q)", res.code, res.stderr)
	}
	const want = "dashboard: http://127.0.0.1:9123/\nmcp:       http://127.0.0.1:9122/mcp\n"
	if res.stdout != want {
		t.Errorf("stdout = %q, want %q", res.stdout, want)
	}
	if res.stderr != "" {
		t.Errorf("stderr = %q, want nothing", res.stderr)
	}
}

// TestURLOne: "url dashboard" and "url mcp" each print only that bare URL.
func TestURLOne(t *testing.T) {
	cases := []struct {
		name    string
		arg     string
		content string
		want    string
	}{
		{"dashboard", "dashboard", `{"mcp_addr":"127.0.0.1:9222","dashboard_addr":"[::1]:9223"}`, "http://[::1]:9223/\n"},
		{"mcp", "mcp", `{"mcp_addr":"127.0.0.1:9222","dashboard_addr":"[::1]:9223"}`, "http://127.0.0.1:9222/mcp\n"},
		{"dashboard only", "dashboard", `{"dashboard_addr":"[::1]:9223"}`, "http://[::1]:9223/\n"},
		{"mcp only", "mcp", `{"mcp_addr":"127.0.0.1:9222"}`, "http://127.0.0.1:9222/mcp\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			writeURLAddresses(t, dir, c.content+"\n")
			res := runBin(t, "", "url", "--state-dir", dir, c.arg)
			if res.code != 0 {
				t.Errorf("exit code = %d, want 0 (stderr: %q)", res.code, res.stderr)
			}
			if res.stdout != c.want {
				t.Errorf("stdout = %q, want %q", res.stdout, c.want)
			}
			if res.stderr != "" {
				t.Errorf("stderr = %q, want nothing", res.stderr)
			}
		})
	}
}

// TestURLNoDaemon: without addresses.json, and with an addresses.json that
// lacks either address, the command exits 1, prints the one fixed line on
// standard error and nothing on standard output.
func TestURLNoDaemon(t *testing.T) {
	cases := []struct {
		name    string
		content string
		write   bool
		args    []string
	}{
		{"no file", "", false, nil},
		{"no file mcp", "", false, []string{"mcp"}},
		{"no dashboard addr", `{"mcp_addr":"127.0.0.1:9122"}`, true, nil},
		{"no mcp addr", `{"dashboard_addr":"127.0.0.1:9123"}`, true, nil},
		{"no mcp addr asked", `{"dashboard_addr":"127.0.0.1:9123"}`, true, []string{"mcp"}},
		{"non-loopback address", `{"mcp_addr":"127.0.0.1:9122","dashboard_addr":"192.168.1.10:8788"}`, true, []string{"dashboard"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if c.write {
				writeURLAddresses(t, dir, c.content+"\n")
			}
			res := runBin(t, "", append([]string{"url", "--state-dir", dir}, c.args...)...)
			if res.code != 1 {
				t.Errorf("exit code = %d, want 1", res.code)
			}
			if res.stdout != "" {
				t.Errorf("stdout = %q, want nothing", res.stdout)
			}
			if want := urlNoDaemonLine(dir); res.stderr != want {
				t.Errorf("stderr = %q, want %q", res.stderr, want)
			}
		})
	}
}

// TestURLStateDirEnv: when -state-dir is not given the command reads
// addresses.json from TARA_BROKERD_STATE_DIR.
func TestURLStateDirEnv(t *testing.T) {
	dir := t.TempDir()
	writeURLAddresses(t, dir, `{"mcp_addr":"127.0.0.1:9322","dashboard_addr":"[::1]:9323"}`+"\n")
	t.Setenv("TARA_BROKERD_STATE_DIR", dir)

	res := runBin(t, "", "url")
	if res.code != 0 {
		t.Errorf("exit code = %d, want 0 (stderr: %q)", res.code, res.stderr)
	}
	const want = "dashboard: http://[::1]:9323/\nmcp:       http://127.0.0.1:9322/mcp\n"
	if res.stdout != want {
		t.Errorf("stdout = %q, want %q", res.stdout, want)
	}
	if res.stderr != "" {
		t.Errorf("stderr = %q, want nothing", res.stderr)
	}
}

// TestURLBadArg: any selector other than dashboard or mcp, or more than one
// selector, is a usage error: exit 2, usage on standard error, empty stdout.
func TestURLBadArg(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"unknown selector", []string{"bogus"}},
		{"empty selector", []string{""}},
		{"two selectors", []string{"dashboard", "mcp"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			writeURLAddresses(t, dir, `{"mcp_addr":"127.0.0.1:9122","dashboard_addr":"127.0.0.1:9123"}`+"\n")
			res := runBin(t, "", append([]string{"url", "--state-dir", dir}, c.args...)...)
			if res.code != 2 {
				t.Errorf("exit code = %d, want 2", res.code)
			}
			if res.stdout != "" {
				t.Errorf("stdout = %q, want nothing", res.stdout)
			}
			if !strings.HasPrefix(res.stderr, "usage: tara-brokerd") {
				t.Errorf("stderr does not start with the usage text: %q", res.stderr)
			}
		})
	}
}

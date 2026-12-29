package daemon

// The tests of addresses.json: the daemon saves the two listen addresses in
// its state directory on the first start, keeps them on later starts, moves
// only on a first start whose default is busy, and refuses a damaged file.

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// addrFile is the path of addresses.json inside a state directory.
func addrFile(dir string) string { return filepath.Join(dir, "addresses.json") }

// wantAddrContent is the exact bytes a saved pair of addresses has.
func wantAddrContent(mcp, dash string) string {
	return `{"mcp_addr":"` + mcp + `","dashboard_addr":"` + dash + `"}` + "\n"
}

// writeAddrFile creates the state directory and writes addresses.json with
// exactly content.
func writeAddrFile(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("creating the state directory: %v", err)
	}
	if err := os.WriteFile(addrFile(dir), []byte(content), 0o600); err != nil {
		t.Fatalf("writing addresses.json: %v", err)
	}
}

// readAddrFile reads addresses.json, failing the test when it is missing.
func readAddrFile(t *testing.T, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(addrFile(dir))
	if err != nil {
		t.Fatalf("addresses.json was not readable: %v", err)
	}
	return string(raw)
}

// wantAddrFile asserts the exact content of addresses.json.
func wantAddrFile(t *testing.T, dir, mcp, dash string) {
	t.Helper()
	if got, want := readAddrFile(t, dir), wantAddrContent(mcp, dash); got != want {
		t.Errorf("addresses.json = %q, want %q", got, want)
	}
}

// occupyAddr takes addr and keeps it until the test ends. The returned
// listener may be closed earlier to free the address for a later step.
func occupyAddr(t *testing.T, addr string) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("occupying %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

// freeStepAddrs returns n free loopback addresses whose port+2 is free too, and
// those next addresses. All the probes are held at the same time, so no
// address of either slice collides with another or with a real listener.
func freeStepAddrs(t *testing.T, n int) (base, next []string) {
	t.Helper()
	var listeners []net.Listener
	var ports []int
	for len(ports) < n {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listening on a kernel-assigned address: %v", err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		if port+2 > 65535 {
			_ = ln.Close()
			continue
		}
		ln2, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port+2))
		if err != nil {
			_ = ln.Close()
			continue
		}
		listeners = append(listeners, ln, ln2)
		ports = append(ports, port)
	}
	for _, ln := range listeners {
		if err := ln.Close(); err != nil {
			t.Fatalf("closing a probe listener: %v", err)
		}
	}
	for _, port := range ports {
		base = append(base, "127.0.0.1:"+strconv.Itoa(port))
		next = append(next, "127.0.0.1:"+strconv.Itoa(port+2))
	}
	return base, next
}

// testDepsOn is testDeps with the first-start default addresses replaced by
// free ones, so a test never collides with whatever the test machine listens
// on at 127.0.0.1:8787 or 127.0.0.1:8788.
func testDepsOn(p *fakeportal.Portal, mcpDefault, dashDefault string) deps {
	d := testDeps(p)
	d.mcpDefault = mcpDefault
	d.dashDefault = dashDefault
	return d
}

// waitStartError waits for a run that must be refused before it reports ready.
// A run that starts is stopped and fails the test.
func waitStartError(t *testing.T, h *runHandle) error {
	t.Helper()
	select {
	case err := <-h.done:
		h.finished = true
		if err == nil {
			t.Fatalf("run returned nil, want an error")
		}
		return err
	case <-h.ready:
		_ = h.stop(t)
		t.Fatalf("run started and called ready, want the start to fail")
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("run neither called ready nor returned within the real-time wait limit")
	}
	return nil
}

func TestAddressesSavedOnFirstStart(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	base := freeAddrs(t, 2)
	h := startRun(t, Config{StateDir: dir}, testDepsOn(p, base[0], base[1]))
	info := h.waitReady(t)

	if want := "http://" + base[0] + "/mcp"; info.MCPURL != want {
		t.Errorf("MCPURL = %q, want the default %q", info.MCPURL, want)
	}
	if want := "http://" + base[1] + "/"; info.DashboardURL != want {
		t.Errorf("DashboardURL = %q, want the default %q", info.DashboardURL, want)
	}
	wantAddrFile(t, dir, base[0], base[1])
	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

func TestAddressesReusedOnRestart(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	base, next := freeStepAddrs(t, 2)
	d := testDepsOn(p, base[0], base[1])
	mcpBusy := occupyAddr(t, base[0])
	dashBusy := occupyAddr(t, base[1])

	first := startRun(t, Config{StateDir: dir}, d)
	firstInfo := first.waitReady(t)
	if want := "http://" + next[0] + "/mcp"; firstInfo.MCPURL != want {
		t.Errorf("first start MCPURL = %q, want %q", firstInfo.MCPURL, want)
	}
	if want := "http://" + next[1] + "/"; firstInfo.DashboardURL != want {
		t.Errorf("first start DashboardURL = %q, want %q", firstInfo.DashboardURL, want)
	}
	if err := first.stop(t); err != nil {
		t.Errorf("first run returned %v after its context ended, want nil", err)
	}
	if err := mcpBusy.Close(); err != nil {
		t.Fatalf("freeing the MCP default address: %v", err)
	}
	if err := dashBusy.Close(); err != nil {
		t.Fatalf("freeing the dashboard default address: %v", err)
	}

	// The defaults are free again, but the saved ports are the ones used.
	second := startRun(t, Config{StateDir: dir}, d)
	secondInfo := second.waitReady(t)
	if want := "http://" + next[0] + "/mcp"; secondInfo.MCPURL != want {
		t.Errorf("second start MCPURL = %q, want the saved %q", secondInfo.MCPURL, want)
	}
	if want := "http://" + next[1] + "/"; secondInfo.DashboardURL != want {
		t.Errorf("second start DashboardURL = %q, want the saved %q", secondInfo.DashboardURL, want)
	}
	wantAddrFile(t, dir, next[0], next[1])
	if err := second.stop(t); err != nil {
		t.Errorf("second run returned %v after its context ended, want nil", err)
	}
}

func TestFirstStartSkipsBusyDefault(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	base, next := freeStepAddrs(t, 2)
	occupyAddr(t, base[0])

	h := startRun(t, Config{StateDir: dir}, testDepsOn(p, base[0], base[1]))
	info := h.waitReady(t)
	if want := "http://" + next[0] + "/mcp"; info.MCPURL != want {
		t.Errorf("MCPURL = %q, want the first free port by twos %q", info.MCPURL, want)
	}
	if want := "http://" + base[1] + "/"; info.DashboardURL != want {
		t.Errorf("DashboardURL = %q, want the still free default %q", info.DashboardURL, want)
	}
	wantAddrFile(t, dir, next[0], base[1])
	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

func TestSavedAddressBusyFails(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	addrs := freeAddrs(t, 2)
	defaults := freeAddrs(t, 2)
	content := wantAddrContent(addrs[0], addrs[1])
	writeAddrFile(t, dir, content)
	occupyAddr(t, addrs[0])
	occupyAddr(t, addrs[1])

	h := startRun(t, Config{StateDir: dir}, testDepsOn(p, defaults[0], defaults[1]))
	err := waitStartError(t, h)
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Errorf("run with a busy saved address returned %v, want syscall.EADDRINUSE", err)
	}
	if !strings.Contains(err.Error(), addrs[0]) {
		t.Errorf("run error = %q, want it to name the busy saved address %q", err.Error(), addrs[0])
	}
	if got := readAddrFile(t, dir); got != content {
		t.Errorf("addresses.json = %q after the refused start, want it unchanged %q", got, content)
	}
}

func TestFlagsOverrideSaved(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	addrs := freeAddrs(t, 4)
	writeAddrFile(t, dir, wantAddrContent(addrs[0], addrs[1]))

	defaults := freeAddrs(t, 2)
	cfg := Config{StateDir: dir, MCPAddr: addrs[2], DashboardAddr: addrs[3]}
	h := startRun(t, cfg, testDepsOn(p, defaults[0], defaults[1]))
	info := h.waitReady(t)
	if want := "http://" + addrs[2] + "/mcp"; info.MCPURL != want {
		t.Errorf("MCPURL = %q, want the flagged %q", info.MCPURL, want)
	}
	if want := "http://" + addrs[3] + "/"; info.DashboardURL != want {
		t.Errorf("DashboardURL = %q, want the flagged %q", info.DashboardURL, want)
	}
	wantAddrFile(t, dir, addrs[2], addrs[3])
	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

func TestAddressesDamaged(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{name: "bad JSON", content: "{"},
		{name: "non-loopback address", content: wantAddrContent("0.0.0.0:8787", "127.0.0.1:8788")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := fakeportal.New(t)
			dir := filepath.Join(t.TempDir(), "state")
			writeAddrFile(t, dir, c.content)

			defaults := freeAddrs(t, 2)
			h := startRun(t, Config{StateDir: dir}, testDepsOn(p, defaults[0], defaults[1]))
			err := waitStartError(t, h)
			want := "addresses.json in " + dir + " is damaged; remove it or start with -mcp-addr and -dashboard-addr"
			if err.Error() != want {
				t.Errorf("run error = %q, want %q", err.Error(), want)
			}
			if got := readAddrFile(t, dir); got != c.content {
				t.Errorf("addresses.json = %q after the refused start, want it unchanged %q", got, c.content)
			}
		})
	}
}

func TestAddressesFileMode(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	defaults := freeAddrs(t, 2)
	h := startRun(t, Config{StateDir: dir}, testDepsOn(p, defaults[0], defaults[1]))
	h.waitReady(t)

	info, err := os.Stat(addrFile(dir))
	if err != nil {
		t.Fatalf("addresses.json was not written: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("addresses.json mode = %04o, want 0600", perm)
	}
	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

func TestAddressesNotSavedForExplicitBinds(t *testing.T) {
	t.Run("no saved file", func(t *testing.T) {
		p := fakeportal.New(t)
		dir := filepath.Join(t.TempDir(), "state")
		cfg := Config{StateDir: dir, MCPAddr: "127.0.0.2:0", DashboardAddr: "127.0.0.1:0"}
		h := startRun(t, cfg, testDeps(p))
		info := h.waitReady(t)
		if !strings.HasPrefix(info.MCPURL, "http://127.0.0.2:") || !strings.HasSuffix(info.MCPURL, "/mcp") {
			t.Errorf("MCPURL = %q, want http://127.0.0.2:<port>/mcp", info.MCPURL)
		}
		if !strings.HasPrefix(info.DashboardURL, "http://127.0.0.1:") || !strings.HasSuffix(info.DashboardURL, "/") {
			t.Errorf("DashboardURL = %q, want http://127.0.0.1:<port>/", info.DashboardURL)
		}
		if _, err := os.Stat(addrFile(dir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("addresses.json exists for an explicit 127.0.0.2 bind; want no file saved")
		}
		if err := h.stop(t); err != nil {
			t.Errorf("run returned %v after its context ended, want nil", err)
		}
	})

	t.Run("saved pair unchanged", func(t *testing.T) {
		p := fakeportal.New(t)
		dir := filepath.Join(t.TempDir(), "state")
		saved := freeAddrs(t, 2)
		content := wantAddrContent(saved[0], saved[1])
		writeAddrFile(t, dir, content)
		cfg := Config{StateDir: dir, MCPAddr: "127.0.0.2:0", DashboardAddr: "127.0.0.1:0"}
		h := startRun(t, cfg, testDeps(p))
		h.waitReady(t)
		if got := readAddrFile(t, dir); got != content {
			t.Errorf("addresses.json = %q, want the saved pair unchanged %q", got, content)
		}
		if err := h.stop(t); err != nil {
			t.Errorf("run returned %v after its context ended, want nil", err)
		}
	})
}

func TestFirstStartDashboardFlagKeepsItsPort(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	base, next := freeStepAddrs(t, 1)
	// The dashboard flag takes the MCP default port; MCP must move instead.
	cfg := Config{StateDir: dir, DashboardAddr: base[0]}
	h := startRun(t, cfg, testDepsOn(p, base[0], base[0]))
	info := h.waitReady(t)
	if want := "http://" + base[0] + "/"; info.DashboardURL != want {
		t.Errorf("DashboardURL = %q, want the flagged %q", info.DashboardURL, want)
	}
	if want := "http://" + next[0] + "/mcp"; info.MCPURL != want {
		t.Errorf("MCPURL = %q, want the first free port by twos %q", info.MCPURL, want)
	}
	wantAddrFile(t, dir, next[0], base[0])
	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

func TestAddressesReadAfterStoreLock(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	defaults := freeAddrs(t, 2)
	d := testDepsOn(p, defaults[0], defaults[1])
	first := startRun(t, Config{StateDir: dir}, d)
	first.waitReady(t)

	writeAddrFile(t, dir, "{")

	second := startRun(t, Config{StateDir: dir}, d)
	err := waitStartError(t, second)
	if !errors.Is(err, store.ErrLocked) {
		t.Errorf("second run with a damaged addresses.json returned %v, want store.ErrLocked", err)
	}
	if err := first.stop(t); err != nil {
		t.Errorf("first run returned %v after its context ended, want nil", err)
	}
}

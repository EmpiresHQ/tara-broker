package daemon

import (
	"net"
	"path/filepath"
	"reflect"
	"testing"
)

// wantListenAddrRejected asserts that checkListenAddr refuses addr with the
// message the daemon owes an operator who configured an exposed address.
func wantListenAddrRejected(t *testing.T, addr string) {
	t.Helper()
	err := checkListenAddr(addr)
	if err == nil {
		t.Errorf("checkListenAddr(%q) = nil, want an error", addr)
		return
	}
	const want = "listen address must be a loopback or Tailscale IP address"
	if err.Error() != want {
		t.Errorf("checkListenAddr(%q) error = %q, want %q", addr, err.Error(), want)
	}
}

func TestDefaults(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)

	wantDir := filepath.Join(state, "tara-brokerd")
	dir, err := DefaultStateDir()
	if err != nil {
		t.Fatalf("DefaultStateDir: %v", err)
	}
	if dir != wantDir {
		t.Fatalf("DefaultStateDir = %q, want %q", dir, wantDir)
	}

	got, err := Config{}.withDefaults()
	if err != nil {
		t.Fatalf("Config{}.withDefaults: %v", err)
	}
	if got.StateDir != wantDir {
		t.Errorf("withDefaults StateDir = %q, want %q", got.StateDir, wantDir)
	}
	if got.MCPAddr != "127.0.0.1:8787" {
		t.Errorf("withDefaults MCPAddr = %q, want %q", got.MCPAddr, "127.0.0.1:8787")
	}
	if got.DashboardAddr != "127.0.0.1:8788" {
		t.Errorf("withDefaults DashboardAddr = %q, want %q", got.DashboardAddr, "127.0.0.1:8788")
	}

	home := t.TempDir()
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("HOME", home)
	dir, err = DefaultStateDir()
	if err != nil {
		t.Fatalf("DefaultStateDir without XDG_STATE_HOME: %v", err)
	}
	wantHome := filepath.Join(home, ".local", "state", "tara-brokerd")
	if dir != wantHome {
		t.Errorf("DefaultStateDir without XDG_STATE_HOME = %q, want %q", dir, wantHome)
	}

	given := Config{
		StateDir:      filepath.Join(state, "explicit"),
		MCPAddr:       "127.0.0.1:1",
		DashboardAddr: "127.0.0.1:2",
		ExtraHosts:    []string{"box.tailnet.ts.net:8788"},
	}
	got, err = given.withDefaults()
	if err != nil {
		t.Fatalf("withDefaults on a filled Config: %v", err)
	}
	if !reflect.DeepEqual(got, given) {
		t.Errorf("withDefaults changed a filled Config: got %+v, want %+v", got, given)
	}
}

func TestRejectsWildcard(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:1", "[::]:1", ":8787", "localhost:8787"} {
		wantListenAddrRejected(t, addr)
	}
}

func TestRejectsLANAndPublic(t *testing.T) {
	for _, addr := range []string{"192.168.1.5:1", "8.8.8.8:1"} {
		wantListenAddrRejected(t, addr)
	}
}

func TestAcceptsLoopback(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:1", "[::1]:1", "127.0.0.1:0"} {
		if err := checkListenAddr(addr); err != nil {
			t.Errorf("checkListenAddr(%q) = %v, want nil", addr, err)
		}
	}
}

func TestAcceptsTailscale(t *testing.T) {
	for _, addr := range []string{"100.101.102.103:1", "[fd7a:115c:a1e0::1]:1"} {
		if err := checkListenAddr(addr); err != nil {
			t.Errorf("checkListenAddr(%q) = %v, want nil", addr, err)
		}
	}
}

func TestListenClosesFirstOnFailure(t *testing.T) {
	// Both addresses are picked by the kernel here, so they never collide.
	mcpLn, dashLn, err := listenResolved("127.0.0.1:0", "127.0.0.1:0", false, false)
	if err != nil {
		t.Fatalf("listenResolved on two kernel-assigned addresses: %v", err)
	}
	if mcpLn == nil || dashLn == nil {
		t.Fatalf("listenResolved returned listeners %v and %v, want both", mcpLn, dashLn)
	}
	mcpAddr := mcpLn.Addr().String()
	dashAddr := dashLn.Addr().String()
	if mcpAddr == dashAddr {
		t.Fatalf("both listeners are on %q; the test needs two different addresses", mcpAddr)
	}

	// Free the MCP address while the dashboard listener keeps its own: the
	// second listen therefore succeeds on the first address and fails on the
	// second, and must close the one it opened.
	if err := mcpLn.Close(); err != nil {
		t.Fatalf("close the MCP listener: %v", err)
	}
	defer dashLn.Close()

	failedMCP, failedDash, err := listenResolved(mcpAddr, dashAddr, false, false)
	if err == nil {
		t.Fatalf("listenResolved with the dashboard address taken = %v, %v, nil; want an error", failedMCP, failedDash)
	}
	if failedMCP != nil || failedDash != nil {
		t.Fatalf("listenResolved failed but returned listeners %v and %v, want nil", failedMCP, failedDash)
	}

	// The MCP listener must have been closed: its address is free again.
	ln, err := net.Listen("tcp", mcpAddr)
	if err != nil {
		t.Fatalf("the first listener is still open: %v", err)
	}
	if err := ln.Close(); err != nil {
		t.Fatalf("close the rebind probe: %v", err)
	}
}

func TestAllowedHosts(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	addr := ln.Addr().String()
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("SplitHostPort(%q): %v", addr, err)
	}
	extra := "box.tailnet.ts.net:8788"

	got := allowedHosts(ln, []string{extra})
	want := []string{addr, "localhost:" + port, extra}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("allowedHosts = %q, want %q", got, want)
	}

	got = allowedHosts(ln, nil)
	want = []string{addr, "localhost:" + port}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("allowedHosts without extra hosts = %q, want %q", got, want)
	}
}

// TestCardConfigDefaults checks the card configuration fields and the default
// helper path beside the executable.
func TestCardConfigDefaults(t *testing.T) {
	given := Config{
		CardHelper:   "/opt/tara/tara-cardsign",
		CardServices: []string{"health"},
	}
	got, err := given.withDefaults()
	if err != nil {
		t.Fatalf("withDefaults on a card Config: %v", err)
	}
	if got.CardHelper != given.CardHelper {
		t.Errorf("withDefaults changed CardHelper to %q, want the given path", got.CardHelper)
	}
	if !reflect.DeepEqual(got.CardServices, given.CardServices) {
		t.Errorf("withDefaults changed CardServices to %q, want %q", got.CardServices, given.CardServices)
	}
	if got := cardHelperBeside("/usr/local/bin/tara-brokerd"); got != "/usr/local/bin/tara-cardsign" {
		t.Errorf("cardHelperBeside = %q, want %q", got, "/usr/local/bin/tara-cardsign")
	}
}

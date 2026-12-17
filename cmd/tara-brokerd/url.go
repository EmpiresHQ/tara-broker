package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"

	"github.com/EmpiresHQ/tara-broker/daemon"
)

// runURL implements "tara-brokerd url": it prints the dashboard and MCP URLs
// the running daemon wrote to addresses.json, or the one URL named by the
// selector, and nothing else. It never waits or retries: a missing file or a
// missing asked address is an immediate error.
func runURL(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tara-brokerd url", flag.ContinueOnError)
	fs.SetOutput(stderr)
	stateDir := fs.String("state-dir", "", "state directory (default: the user's state directory)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	var selector string
	switch fs.NArg() {
	case 0:
	case 1:
		selector = fs.Arg(0)
		if selector != "dashboard" && selector != "mcp" {
			usage(stderr)
			return 2
		}
	default:
		usage(stderr)
		return 2
	}

	dir := flagOrEnv(*stateDir, "TARA_BROKERD_STATE_DIR")
	if dir == "" {
		def, err := daemon.DefaultStateDir()
		if err != nil {
			return fail(stderr, err)
		}
		dir = def
	}

	addrs, ok := urlAddresses(dir)
	if !ok {
		return urlNoDaemon(stderr, dir)
	}
	switch selector {
	case "dashboard":
		ok = urlAddrValid(addrs.DashboardAddr)
	case "mcp":
		ok = urlAddrValid(addrs.MCPAddr)
	default:
		ok = urlAddrValid(addrs.DashboardAddr) && urlAddrValid(addrs.MCPAddr)
	}
	if !ok {
		return urlNoDaemon(stderr, dir)
	}

	dashboardURL := "http://" + addrs.DashboardAddr + "/"
	mcpURL := "http://" + addrs.MCPAddr + "/mcp"
	switch selector {
	case "dashboard":
		fmt.Fprintln(stdout, dashboardURL)
	case "mcp":
		fmt.Fprintln(stdout, mcpURL)
	default:
		fmt.Fprintf(stdout, "dashboard: %s\nmcp:       %s\n", dashboardURL, mcpURL)
	}
	return 0
}

// urlNoDaemon reports that no usable addresses file is there and returns the
// exit code of the command.
func urlNoDaemon(stderr io.Writer, dir string) int {
	fmt.Fprintf(stderr, "the daemon is not running or has not written its addresses yet (%s)\n",
		filepath.Join(dir, "addresses.json"))
	return 1
}

// urlAddresses reads addresses.json from dir without validating either
// address. ok is false when the file is missing or does not parse.
func urlAddresses(dir string) (daemon.Addresses, bool) {
	data, err := os.ReadFile(filepath.Join(dir, "addresses.json"))
	if err != nil {
		return daemon.Addresses{}, false
	}
	var addrs daemon.Addresses
	if err := json.Unmarshal(data, &addrs); err != nil {
		return daemon.Addresses{}, false
	}
	return addrs, true
}

// urlAddrValid reports whether addr is one of the two forms addresses.json
// may name: 127.0.0.1:<port> or [::1]:<port>.
func urlAddrValid(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host != "127.0.0.1" && host != "::1" {
		return false
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return false
	}
	return true
}

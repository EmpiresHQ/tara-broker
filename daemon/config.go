// Package daemon is the one public entry point: Run starts the store, the
// listeners and the core, reports readiness and the listener addresses, and
// shuts down in order when the context ends.
package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
)

// Config is the daemon's configuration. Empty fields are filled in by
// withDefaults.
type Config struct {
	StateDir      string
	MCPAddr       string
	DashboardAddr string
	ExtraHosts    []string
	AutoUpdate    bool
	Version       string
	CardHelper    string
	CardServices  []string
}

// Info reports the URLs the daemon is reachable on.
type Info struct {
	MCPURL       string
	DashboardURL string
}

const (
	defaultMCPAddr       = "127.0.0.1:8787"
	defaultDashboardAddr = "127.0.0.1:8788"
)

// addressesFileName is the file in the state directory that keeps the two
// listen addresses the daemon chose on its first start.
const addressesFileName = "addresses.json"

// Addresses is the content of addresses.json.
type Addresses struct {
	MCPAddr       string `json:"mcp_addr"`
	DashboardAddr string `json:"dashboard_addr"`
}

// addressesPath is the path of addresses.json inside a state directory.
func addressesPath(dir string) string {
	return filepath.Join(dir, addressesFileName)
}

// damagedAddressesError is the refusal of an addresses.json that does not
// parse or names an address the daemon may not listen on. The file is left
// untouched.
func damagedAddressesError(dir string) error {
	return fmt.Errorf("addresses.json in %s is damaged; remove it or start with -mcp-addr and -dashboard-addr", dir)
}

// ReadAddresses reads addresses.json from stateDir. A missing file returns
// the zero Addresses and a nil error. A file that does not parse or names an
// address that is not a loopback address is the damaged-file error.
func ReadAddresses(stateDir string) (Addresses, error) {
	a, ok, err := readAddresses(stateDir)
	if err != nil || !ok {
		return Addresses{}, err
	}
	return a, nil
}

// readAddresses reads and validates addresses.json. ok is false when the file
// does not exist.
func readAddresses(stateDir string) (Addresses, bool, error) {
	data, err := os.ReadFile(addressesPath(stateDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Addresses{}, false, nil
		}
		return Addresses{}, false, err
	}
	var a Addresses
	if err := json.Unmarshal(data, &a); err != nil {
		return Addresses{}, false, damagedAddressesError(stateDir)
	}
	if !savedListenAddr(a.MCPAddr) || !savedListenAddr(a.DashboardAddr) {
		return Addresses{}, false, damagedAddressesError(stateDir)
	}
	return a, true, nil
}

// savedListenAddr reports whether addr is one of the two forms addresses.json
// may name: 127.0.0.1:<port> or [::1]:<port>.
func savedListenAddr(addr string) bool {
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

// saveAddresses writes addresses.json atomically: a temp file in the same
// directory, mode 0600, then a rename over the old file.
func saveAddresses(stateDir string, a Addresses) error {
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(stateDir, addressesFileName+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, addressesPath(stateDir)); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// DefaultStateDir returns the state directory used when Config.StateDir is
// empty: $XDG_STATE_HOME/tara-brokerd, else ~/.local/state/tara-brokerd.
func DefaultStateDir() (string, error) {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "tara-brokerd"), nil
}

// withDefaults fills in the empty fields of c.
func (c Config) withDefaults() (Config, error) {
	if c.StateDir == "" {
		dir, err := DefaultStateDir()
		if err != nil {
			return Config{}, err
		}
		c.StateDir = dir
	}
	if c.MCPAddr == "" {
		c.MCPAddr = defaultMCPAddr
	}
	if c.DashboardAddr == "" {
		c.DashboardAddr = defaultDashboardAddr
	}
	return c, nil
}

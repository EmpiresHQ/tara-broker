// Package daemon is the one public entry point: Run starts the store, the
// listeners and the core, reports readiness and the listener addresses, and
// shuts down in order when the context ends.
package daemon

import (
	"os"
	"path/filepath"
)

// Config is the daemon's configuration. Empty fields are filled in by
// withDefaults.
type Config struct {
	StateDir      string
	MCPAddr       string
	DashboardAddr string
	ExtraHosts    []string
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

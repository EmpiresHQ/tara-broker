package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	_ "embed"

	"github.com/EmpiresHQ/tara-broker/daemon"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// serviceName is the systemd unit and service name.
const serviceName = "tara-brokerd"

// serviceBinaryName is the installed binary's file name.
const serviceBinaryName = "tara-brokerd"

// serviceUnitName is the unit's file name in the user's systemd directory.
const serviceUnitName = "tara-brokerd.service"

// serviceAddressWait is how long install waits for the daemon to write the
// dashboard address into addresses.json after enable --now.
const serviceAddressWait = 10 * time.Second

// serviceAddressPoll is how often install checks for addresses.json.
const serviceAddressPoll = 100 * time.Millisecond

//go:embed tara-brokerd.service
var serviceUnit []byte

// serviceDeps are the parts of the service commands a test replaces.
type serviceDeps struct {
	GOOS       string
	Home       string
	StateDir   string
	Executable func() (string, error)
	Run        func(context.Context, string, ...string) error
	Clock      tara.Clock
}

// productionServiceDeps is what the real service commands use.
func productionServiceDeps() serviceDeps {
	return serviceDeps{
		GOOS:       runtime.GOOS,
		Executable: os.Executable,
		Run:        runSystemctl,
		Clock:      tara.RealClock{},
	}
}

// runService implements "tara-brokerd service ...".
func runService(args []string, stdout, stderr io.Writer) int {
	return serviceCommand(args, stdout, stderr, productionServiceDeps())
}

// serviceCommand dispatches "tara-brokerd service install" and
// "tara-brokerd service uninstall".
func serviceCommand(args []string, stdout, stderr io.Writer, d serviceDeps) int {
	if len(args) != 1 {
		usage(stderr)
		return 2
	}
	goos := d.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	switch args[0] {
	case "install":
		switch goos {
		case "darwin":
			return fail(stderr, errors.New("on macOS install with Homebrew: brew services start tara-broker"))
		case "linux":
			if err := serviceInstall(stdout, d); err != nil {
				return fail(stderr, err)
			}
			return 0
		default:
			return fail(stderr, fmt.Errorf("service install is not supported on %s yet", goos))
		}
	case "uninstall":
		if goos != "linux" {
			return fail(stderr, fmt.Errorf("service uninstall is not supported on %s yet", goos))
		}
		if err := serviceUninstall(stdout, d); err != nil {
			return fail(stderr, err)
		}
		return 0
	default:
		usage(stderr)
		return 2
	}
}

// serviceInstall installs the running binary, writes the embedded systemd user
// unit, reloads and starts the unit, waits for the daemon to write its
// addresses, and prints the dashboard address.
func serviceInstall(stdout io.Writer, d serviceDeps) error {
	home, err := d.homeDir()
	if err != nil {
		return err
	}
	source, err := d.executablePath()
	if err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(source)
	if err != nil {
		return fmt.Errorf("cannot resolve the running program: %w", err)
	}
	binaryPath := filepath.Join(home, ".local", "bin", serviceBinaryName)
	if resolved != binaryPath {
		if err := copyFileAtomic(resolved, binaryPath, 0o755); err != nil {
			return fmt.Errorf("cannot install the binary: %w", err)
		}
	}

	unitPath := filepath.Join(home, ".config", "systemd", "user", serviceUnitName)
	if len(serviceUnit) == 0 {
		return errors.New("the embedded service unit is empty")
	}
	if err := writeFileAtomic(unitPath, serviceUnit, 0o644); err != nil {
		return fmt.Errorf("cannot write the service unit: %w", err)
	}

	ctx := context.Background()
	if err := d.run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
		return fmt.Errorf("systemctl --user daemon-reload: %w", err)
	}
	if err := d.run(ctx, "systemctl", "--user", "enable", "--now", serviceName); err != nil {
		return fmt.Errorf("systemctl --user enable --now %s: %w", serviceName, err)
	}

	stateDir, err := d.stateDir()
	if err != nil {
		return err
	}
	addr, err := waitDashboardAddr(stateDir, d.clock())
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "dashboard: http://%s/\n", addr)
	return nil
}

// serviceUninstall stops and disables the unit and removes its file, keeping
// the binary and the state directory.
func serviceUninstall(stdout io.Writer, d serviceDeps) error {
	home, err := d.homeDir()
	if err != nil {
		return err
	}
	stateDir, err := d.stateDir()
	if err != nil {
		return err
	}
	unitPath := filepath.Join(home, ".config", "systemd", "user", serviceUnitName)
	binaryPath := filepath.Join(home, ".local", "bin", serviceBinaryName)
	if err := d.run(context.Background(), "systemctl", "--user", "disable", "--now", serviceName); err != nil {
		return fmt.Errorf("systemctl --user disable --now %s: %w", serviceName, err)
	}
	if err := os.Remove(unitPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cannot remove the service unit: %w", err)
	}
	fmt.Fprintf(stdout, "removed %s; kept %s and %s\n", unitPath, binaryPath, stateDir)
	return nil
}

// homeDir returns the injected home directory or the user's home.
func (d serviceDeps) homeDir() (string, error) {
	if d.Home != "" {
		return d.Home, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot find the home directory: %w", err)
	}
	if home == "" {
		return "", errors.New("cannot find the home directory")
	}
	return home, nil
}

// stateDir returns the injected state directory or the daemon's default.
func (d serviceDeps) stateDir() (string, error) {
	if d.StateDir != "" {
		return d.StateDir, nil
	}
	return daemon.DefaultStateDir()
}

// executablePath returns the injected running-binary path or os.Executable.
func (d serviceDeps) executablePath() (string, error) {
	if d.Executable != nil {
		return d.Executable()
	}
	return os.Executable()
}

// run runs one systemctl command through the injected runner.
func (d serviceDeps) run(ctx context.Context, name string, args ...string) error {
	if d.Run != nil {
		return d.Run(ctx, name, args...)
	}
	return runSystemctl(ctx, name, args...)
}

// clock returns the injected clock or the real clock.
func (d serviceDeps) clock() tara.Clock {
	if d.Clock != nil {
		return d.Clock
	}
	return tara.RealClock{}
}

// runSystemctl runs systemctl in production. Its output is discarded.
func runSystemctl(ctx context.Context, name string, args ...string) error {
	return exec.CommandContext(ctx, name, args...).Run()
}

// waitDashboardAddr waits until addresses.json in stateDir names a dashboard
// address, for up to serviceAddressWait.
func waitDashboardAddr(stateDir string, clock tara.Clock) (string, error) {
	deadline := clock.Now().Add(serviceAddressWait)
	for {
		saved, err := daemon.ReadAddresses(stateDir)
		if err != nil {
			return "", err
		}
		if saved.DashboardAddr != "" {
			return saved.DashboardAddr, nil
		}
		if !clock.Now().Before(deadline) {
			return "", fmt.Errorf(
				"the service did not write addresses.json in %s within %s; check journalctl --user -u %s",
				stateDir, serviceAddressWait, serviceName)
		}
		<-clock.After(serviceAddressPoll)
	}
}

// copyFileAtomic copies a regular file to dst through a temp file in the same
// directory and a rename, with the given mode.
func copyFileAtomic(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("the running program is not a regular file")
	}
	return writeAtomic(dst, in, mode)
}

// writeFileAtomic writes data to path through a temp file in the same
// directory and a rename, with the given mode.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	return writeAtomic(path, bytes.NewReader(data), mode)
}

// writeAtomic writes r to path through a temp file in the same directory and a
// rename, with the given mode.
func writeAtomic(path string, r io.Reader, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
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
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := io.Copy(tmp, r); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

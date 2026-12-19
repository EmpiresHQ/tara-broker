package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/EmpiresHQ/tara-broker/daemon"
)

// The private card files in the state directory and the helper contract.
const (
	cardHelperName    = "tara-cardsign"
	cardPINName       = "card.pin"
	cardLockName      = "card.lock"
	cardGuardName     = "card.guard"
	cardHelperVersion = 1

	cardHelperTimeout = 60 * time.Second
	cardProtocolLimit = 16
)

// Fixed card command failures. No PIN value, helper output or file content
// ever enters one.
var (
	errCardBusy        = errors.New("the card is busy")
	errCardGuardFailed = errors.New("the card guard is unavailable")
)

// cardDeps are the parts of the card commands a test replaces.
type cardDeps struct {
	Executable   func() (string, error)
	IsTerminal   func(io.Reader) bool
	ReadPassword func(stdin io.Reader, stderr io.Writer, prompt string) ([]byte, error)
	Probe        func(context.Context, string) (int, error)
}

func (d cardDeps) withDefaults() cardDeps {
	if d.Executable == nil {
		d.Executable = os.Executable
	}
	if d.IsTerminal == nil {
		d.IsTerminal = func(r io.Reader) bool {
			f, ok := r.(*os.File)
			return ok && term.IsTerminal(int(f.Fd()))
		}
	}
	if d.ReadPassword == nil {
		d.ReadPassword = readCardPasswordTerminal
	}
	if d.Probe == nil {
		d.Probe = probeCardHelper
	}
	return d
}

// runCard implements "tara-brokerd card ...".
func runCard(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return cardCommand(args, stdin, stdout, stderr, cardDeps{})
}

// cardCommand dispatches card set-pin, status and unlock.
func cardCommand(args []string, stdin io.Reader, stdout, stderr io.Writer, d cardDeps) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	sub := args[0]
	switch sub {
	case "set-pin", "status", "unlock":
	default:
		usage(stderr)
		return 2
	}
	d = d.withDefaults()

	fs := flag.NewFlagSet("tara-brokerd card "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	stateDirFlag := fs.String("state-dir", "", "state directory (default: the user's state directory)")
	var cardHelperFlag, cardServicesFlag *string
	if sub == "status" {
		cardHelperFlag = fs.String("card-helper", "", "path to the ID card helper (default: tara-cardsign beside the executable)")
		cardServicesFlag = fs.String("card-services", "", "comma-separated card services (default: TARA_BROKERD_CARD_SERVICES)")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		usage(stderr)
		return 2
	}
	dir := flagOrEnv(*stateDirFlag, "TARA_BROKERD_STATE_DIR")
	if dir == "" {
		def, err := daemon.DefaultStateDir()
		if err != nil {
			return fail(stderr, errors.New("cannot find the state directory"))
		}
		dir = def
	}
	switch sub {
	case "set-pin":
		return cardSetPIN(dir, stdin, stdout, stderr, d)
	case "unlock":
		return cardUnlock(dir, stdin, stdout, stderr, d)
	default:
		helper := *cardHelperFlag
		if helper == "" {
			if exe, err := d.Executable(); err == nil {
				helper = defaultCardHelperBeside(exe)
			}
		}
		services := parseCardServicesList(flagOrEnv(*cardServicesFlag, "TARA_BROKERD_CARD_SERVICES"))
		return cardStatus(dir, helper, services, stdout, stderr, d)
	}
}

// defaultCardHelperBeside returns the helper path beside the executable.
func defaultCardHelperBeside(executable string) string {
	if executable == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(executable), cardHelperName)
}

// parseCardServicesList parses a comma-separated service list, trimming spaces
// and removing duplicates while preserving order.
func parseCardServicesList(value string) []string {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(value, ",") {
		name := strings.TrimSpace(part)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// readCardPasswordTerminal prompts and reads one PIN without echo.
func readCardPasswordTerminal(stdin io.Reader, stderr io.Writer, prompt string) ([]byte, error) {
	f, ok := stdin.(*os.File)
	if !ok {
		return nil, errors.New("the PIN1 must be read from a terminal")
	}
	fmt.Fprint(stderr, prompt)
	raw, err := term.ReadPassword(int(f.Fd()))
	fmt.Fprintln(stderr)
	if err != nil {
		return nil, errors.New("cannot read PIN1")
	}
	return raw, nil
}

// readBoundedLine reads at most max bytes up to the first newline. It returns
// as soon as the newline arrives and never waits for EOF, so an interactive
// answer on a still-open terminal or pipe works.
func readBoundedLine(r io.Reader, max int) ([]byte, error) {
	if r == nil {
		return nil, errors.New("no input")
	}
	br := bufio.NewReaderSize(r, max+2)
	line, err := br.ReadSlice('\n')
	switch {
	case err == nil:
	case errors.Is(err, bufio.ErrBufferFull):
		return nil, errors.New("input is too long")
	case errors.Is(err, io.EOF):
	default:
		return nil, err
	}
	if n := len(line); n > 0 && line[n-1] == '\n' {
		line = line[:n-1]
	}
	line = bytes.TrimSuffix(line, []byte{'\r'})
	if len(line) > max {
		return nil, errors.New("input is too long")
	}
	return append([]byte(nil), line...), nil
}

func validCardPIN(pin []byte) bool {
	if len(pin) < 4 || len(pin) > 12 {
		return false
	}
	for _, b := range pin {
		if b < '0' || b > '9' {
			return false
		}
	}
	return true
}

func clearCardBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// writeCardPINAtomic writes card.pin with mode 0600 in the state directory.
func writeCardPINAtomic(stateDir string, pin []byte) error {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return errors.New("cannot create the state directory")
	}
	tmp, err := os.CreateTemp(stateDir, cardPINName+".tmp-*")
	if err != nil {
		return errors.New("cannot write the card PIN file")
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
		return errors.New("cannot write the card PIN file")
	}
	if _, err := tmp.Write(pin); err != nil {
		_ = tmp.Close()
		return errors.New("cannot write the card PIN file")
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return errors.New("cannot write the card PIN file")
	}
	if err := tmp.Close(); err != nil {
		return errors.New("cannot write the card PIN file")
	}
	if err := os.Rename(tmpName, filepath.Join(stateDir, cardPINName)); err != nil {
		return errors.New("cannot write the card PIN file")
	}
	cleanup = false
	if dir, err := os.Open(stateDir); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

// cardSetPIN reads PIN1 twice without echo on a terminal or once from a pipe
// and writes it atomically with mode 0600. It never removes a lock marker.
func cardSetPIN(stateDir string, stdin io.Reader, stdout, stderr io.Writer, d cardDeps) int {
	if strings.TrimSpace(stateDir) == "" {
		return fail(stderr, errors.New("no state directory"))
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return fail(stderr, errors.New("cannot create the state directory"))
	}
	release, err := acquireCardGuard(filepath.Join(stateDir, cardGuardName))
	if err != nil {
		if errors.Is(err, errCardBusy) {
			return fail(stderr, errCardBusy)
		}
		return fail(stderr, errCardGuardFailed)
	}
	defer func() { _ = release() }()

	var pin []byte
	if d.IsTerminal(stdin) {
		first, err := d.ReadPassword(stdin, stderr, "New PIN1: ")
		if err != nil || len(first) == 0 {
			clearCardBytes(first)
			return fail(stderr, errors.New("cannot read PIN1"))
		}
		second, err := d.ReadPassword(stdin, stderr, "Repeat PIN1: ")
		if err != nil || len(second) == 0 {
			clearCardBytes(first)
			clearCardBytes(second)
			return fail(stderr, errors.New("cannot read PIN1"))
		}
		match := bytes.Equal(first, second)
		clearCardBytes(second)
		if !match {
			clearCardBytes(first)
			return fail(stderr, errors.New("the PINs do not match"))
		}
		if !validCardPIN(first) {
			clearCardBytes(first)
			return fail(stderr, errors.New("PIN1 must be 4 to 12 digits"))
		}
		pin = first
	} else {
		line, err := readBoundedLine(stdin, 32)
		if err != nil {
			return fail(stderr, errors.New("cannot read PIN1"))
		}
		if !validCardPIN(line) {
			clearCardBytes(line)
			return fail(stderr, errors.New("PIN1 must be 4 to 12 digits"))
		}
		pin = line
	}
	defer clearCardBytes(pin)

	if err := writeCardPINAtomic(stateDir, pin); err != nil {
		return fail(stderr, err)
	}
	fmt.Fprintln(stdout, "PIN1 saved")
	return 0
}

// cardStatus reports the helper, its protocol, the PIN file mode, the lock
// state and the configured services without ever reading or printing values.
func cardStatus(stateDir, helper string, services []string, stdout, stderr io.Writer, d cardDeps) int {
	helperDisplay := helper
	if helperDisplay == "" {
		helperDisplay = "(none)"
	}
	protocol := "unavailable"
	if helper != "" {
		if version, err := d.Probe(context.Background(), helper); err == nil && version == cardHelperVersion {
			protocol = fmt.Sprintf("%d", version)
		}
	}

	pinPath := filepath.Join(stateDir, cardPINName)
	pinState := "missing"
	if info, err := os.Lstat(pinPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			pinState = "not a regular file"
		} else {
			pinState = fmt.Sprintf("mode %04o", info.Mode().Perm())
		}
	} else if !os.IsNotExist(err) {
		pinState = "unreadable"
	}

	lockState := "absent"
	if _, err := os.Lstat(filepath.Join(stateDir, cardLockName)); err == nil {
		lockState = "present"
	} else if !os.IsNotExist(err) {
		lockState = "unreadable"
	}

	servicesDisplay := "none"
	if len(services) > 0 {
		servicesDisplay = strings.Join(services, ", ")
	}

	fmt.Fprintf(stdout, "helper: %s\n", helperDisplay)
	fmt.Fprintf(stdout, "protocol: %s\n", protocol)
	fmt.Fprintf(stdout, "pin file: %s (%s)\n", pinPath, pinState)
	fmt.Fprintf(stdout, "lock: %s\n", lockState)
	fmt.Fprintf(stdout, "services: %s\n", servicesDisplay)
	return 0
}

func cardConfirmYes(answer []byte) bool {
	s := strings.ToLower(strings.TrimSpace(string(answer)))
	return s == "y" || s == "yes"
}

// cardUnlock removes the durable lock marker only after an explicit default-no
// confirmation that PIN1 has been checked.
func cardUnlock(stateDir string, stdin io.Reader, stdout, stderr io.Writer, d cardDeps) int {
	lockPath := filepath.Join(stateDir, cardLockName)
	if _, err := os.Lstat(lockPath); err != nil {
		if os.IsNotExist(err) {
			fmt.Fprintln(stdout, "the card is not locked")
			return 0
		}
		return fail(stderr, errors.New("cannot read the card lock"))
	}
	release, err := acquireCardGuard(filepath.Join(stateDir, cardGuardName))
	if err != nil {
		if errors.Is(err, errCardBusy) {
			return fail(stderr, errCardBusy)
		}
		return fail(stderr, errCardGuardFailed)
	}
	defer func() { _ = release() }()

	if _, err := os.Lstat(lockPath); err != nil {
		if os.IsNotExist(err) {
			fmt.Fprintln(stdout, "the card is not locked")
			return 0
		}
		return fail(stderr, errors.New("cannot read the card lock"))
	}
	fmt.Fprint(stderr, "Confirm that PIN1 has been checked and is not blocked. Remove the card lock? [y/N] ")
	answer, err := readBoundedLine(stdin, 32)
	if err != nil {
		return fail(stderr, errors.New("cannot read the confirmation"))
	}
	if !cardConfirmYes(answer) {
		return fail(stderr, errors.New("the card lock was not removed"))
	}
	if err := os.Remove(lockPath); err != nil {
		return fail(stderr, errors.New("cannot remove the card lock"))
	}
	if dir, err := os.Open(stateDir); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	fmt.Fprintln(stdout, "the card lock was removed")
	return 0
}

// probeCardHelper runs the helper with -protocol and requires the exact
// protocol answer, suppressing stderr and bounding stdout.
func probeCardHelper(ctx context.Context, helper string) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(helper) == "" {
		return 0, errors.New("no card helper")
	}
	path, err := filepath.Abs(helper)
	if err != nil {
		return 0, errors.New("no card helper")
	}
	probeCtx, cancel := context.WithTimeout(ctx, cardHelperTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, path, "-protocol")
	configureCardProbeCommand(cmd)
	cmd.Stderr = io.Discard
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, errors.New("no card helper")
	}
	if err := cmd.Start(); err != nil {
		return 0, errors.New("no card helper")
	}
	data, readErr := io.ReadAll(io.LimitReader(stdout, cardProtocolLimit+1))
	if len(data) > cardProtocolLimit {
		cancel()
		_ = cmd.Cancel()
		_ = stdout.Close()
		_ = cmd.Wait()
		return 0, errors.New("unusable card helper")
	}
	waitErr := cmd.Wait()
	if probeCtx.Err() != nil || readErr != nil || waitErr != nil {
		return 0, errors.New("no card helper")
	}
	if string(data) != "1\n" && string(data) != "1" {
		return 0, errors.New("unsupported card helper protocol")
	}
	return cardHelperVersion, nil
}

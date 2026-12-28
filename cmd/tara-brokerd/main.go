// Command tara-brokerd is the singleton daemon: it serves the MCP endpoint and
// the dashboard over one state directory, and keeps the portal sessions alive.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/EmpiresHQ/tara-broker/daemon"
	"github.com/EmpiresHQ/tara-broker/dashboard"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/update"
)

// version is the command's version. A release build sets it with
// -ldflags "-X main.version=<version>".
var version = "dev"

// lockedMessage is what an operator sees when a state directory is already
// held by a running daemon. The same message is used by every subcommand that
// opens the store, so that the answer does not depend on what was asked.
const lockedMessage = "tara-brokerd is already running on this state directory"

// busyPortHint is the line after a listen error when another program holds the
// port. Agents keep the MCP address, so the operator chooses another port
// instead of the daemon silently moving.
const busyPortHint = `another program uses that port; start with -mcp-addr and -dashboard-addr, and give the dashboard address to "agents install -dashboard"`

const usageText = `usage: tara-brokerd <command> [flags]

commands:
  run                  run the daemon
  url                  print the dashboard and MCP URLs
  login                log in to a portal from the terminal
  admin set-password   set the dashboard's administrator password
  agents install       connect the AI agents installed on this machine
  service install      install and start the background service (Linux)
  service uninstall    stop and remove the background service (Linux)
  card                 manage the ID card PIN1 and lock
  update               check for and install a release
  version              print the version

"tara-brokerd <command> -h" prints the flags of a command.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run dispatches the subcommands and returns the process exit code: 0 for a
// normal stop, 1 for an error, 2 for a usage mistake.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "run":
		return runDaemon(args[1:], stdout, stderr)
	case "url":
		return runURL(args[1:], stdout, stderr)
	case "login":
		return runLogin(args[1:], os.Stdin, stdout, stderr)
	case "admin":
		return runAdmin(args[1:], stdout, stderr)
	case "agents":
		return runAgents(args[1:], os.Stdin, stdout, stderr)
	case "service":
		return runService(args[1:], stdout, stderr)
	case "card":
		return runCard(args[1:], os.Stdin, stdout, stderr)
	case "update":
		return runUpdate(args[1:], stdout, stderr)
	case "version":
		if len(args) != 1 {
			usage(stderr)
			return 2
		}
		fmt.Fprintf(stdout, "tara-brokerd %s\n", version)
		return 0
	default:
		// "help", "-h" and an unknown word all get the usage on standard error.
		usage(stderr)
		return 2
	}
}

// usage writes the usage text.
func usage(w io.Writer) {
	fmt.Fprint(w, usageText)
}

// fail reports err to the operator and returns the exit code of a failed
// command. The error text is written by us, never read from a portal.
func fail(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "tara-brokerd: %v\n", err)
	return 1
}

// runDaemon implements "tara-brokerd run". It returns when the daemon has
// stopped: nil from daemon.Run means the context ended.
func runDaemon(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tara-brokerd run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	stateDir := fs.String("state-dir", "", "state directory (default: the user's state directory)")
	mcpAddr := fs.String("mcp-addr", "", "address of the MCP endpoint (default 127.0.0.1:8787)")
	dashAddr := fs.String("dashboard-addr", "", "address of the dashboard (default 127.0.0.1:8788)")
	var extraHosts stringList
	fs.Var(&extraHosts, "extra-host", "an extra Host header the daemon answers to; repeatable")
	logLevel := fs.String("log-level", "info", "log level: debug, info, warn or error")
	autoUpdateDefault, err := autoUpdateFromEnv(os.Getenv("TARA_BROKERD_AUTO_UPDATE"))
	if err != nil {
		fmt.Fprintf(stderr, "tara-brokerd: %v\n", err)
		return 2
	}
	autoUpdate := fs.Bool("auto-update", autoUpdateDefault, "install new releases on Linux (default true)")
	defaultHelper := ""
	if exe, err := os.Executable(); err == nil && exe != "" {
		defaultHelper = defaultCardHelperBeside(exe)
	}
	cardHelper := fs.String("card-helper", defaultHelper, "path to the ID card helper (default: tara-cardsign beside the executable)")
	cardServices := fs.String("card-services", "", "comma-separated services forced on for ID card login (default: TARA_BROKERD_CARD_SERVICES; dashboard switches cover the rest)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		usage(stderr)
		return 2
	}

	level, err := parseLevel(*logLevel)
	if err != nil {
		fmt.Fprintf(stderr, "tara-brokerd: %v\n", err)
		return 2
	}
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))

	cfg := daemon.Config{
		StateDir:      flagOrEnv(*stateDir, "TARA_BROKERD_STATE_DIR"),
		MCPAddr:       flagOrEnv(*mcpAddr, "TARA_BROKERD_MCP_ADDR"),
		DashboardAddr: flagOrEnv(*dashAddr, "TARA_BROKERD_DASHBOARD_ADDR"),
		ExtraHosts:    extraHosts.hosts("TARA_BROKERD_EXTRA_HOSTS"),
		AutoUpdate:    *autoUpdate,
		Version:       version,
		CardHelper:    *cardHelper,
		CardServices:  parseCardServicesList(flagOrEnv(*cardServices, "TARA_BROKERD_CARD_SERVICES")),
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger.Info("starting")
	err = daemon.Run(ctx, cfg, func(info daemon.Info) {
		fmt.Fprintf(stdout, "mcp: %s\n", info.MCPURL)
		fmt.Fprintf(stdout, "dashboard: %s\n", info.DashboardURL)
	})
	if err != nil {
		if errors.Is(err, store.ErrLocked) {
			fmt.Fprintln(stderr, lockedMessage)
			return 1
		}
		if errors.Is(err, syscall.EADDRINUSE) {
			fmt.Fprintf(stderr, "tara-brokerd: %v\n", err)
			fmt.Fprintln(stderr, busyPortHint)
			return 1
		}
		return fail(stderr, err)
	}
	logger.Info("stopped")
	return 0
}

// productionUpdateOptions is what the real update command is built of. The
// defaults of the rest are filled in one place: daemon.UpdateCommandLine.
func productionUpdateOptions() daemon.UpdateCommandOptions {
	return daemon.UpdateCommandOptions{
		Version: version,
		Checker: &update.Checker{},
	}
}

// runUpdate implements "tara-brokerd update".
func runUpdate(args []string, stdout, stderr io.Writer) int {
	return updateCommand(args, stdout, stderr, productionUpdateOptions())
}

// updateCommand checks for a release once and prints the line an operator can
// act on.
func updateCommand(args []string, stdout, stderr io.Writer, d daemon.UpdateCommandOptions) int {
	if len(args) != 0 {
		usage(stderr)
		return 2
	}
	line, err := daemon.UpdateCommandLine(context.Background(), d)
	if err != nil {
		return fail(stderr, err)
	}
	fmt.Fprintln(stdout, line)
	return 0
}

// autoUpdateFromEnv turns TARA_BROKERD_AUTO_UPDATE into the default of the
// -auto-update flag: empty or "1" is on, "0" is off.
func autoUpdateFromEnv(value string) (bool, error) {
	switch value {
	case "", "1":
		return true, nil
	case "0":
		return false, nil
	default:
		return false, errors.New("TARA_BROKERD_AUTO_UPDATE must be 0 or 1")
	}
}

// runAdmin implements "tara-brokerd admin set-password".
func runAdmin(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "set-password" {
		usage(stderr)
		return 2
	}
	fs := flag.NewFlagSet("tara-brokerd admin set-password", flag.ContinueOnError)
	fs.SetOutput(stderr)
	stateDir := fs.String("state-dir", "", "state directory (default: the user's state directory)")
	confirmReset := fs.Bool("confirm-reset", false, "change the password without opening the encrypted data key")
	rewrap := fs.Bool("rewrap", false, "enter the old password first and wrap the data key with the new password (pipe: old line, then new password)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		usage(stderr)
		return 2
	}
	if *confirmReset && *rewrap {
		fmt.Fprintln(stderr, "tara-brokerd: use either -rewrap or -confirm-reset, not both")
		return 2
	}

	dir := flagOrEnv(*stateDir, "TARA_BROKERD_STATE_DIR")
	if dir == "" {
		// The daemon fills in the same default, so the command and the daemon
		// always agree on which file holds the password.
		d, err := daemon.DefaultStateDir()
		if err != nil {
			return fail(stderr, err)
		}
		dir = d
	}

	st, err := store.Open(dir)
	if err != nil {
		if errors.Is(err, store.ErrLocked) {
			fmt.Fprintln(stderr, lockedMessage)
			return 1
		}
		return fail(stderr, err)
	}
	defer st.Close()

	initialized, err := st.KeyInitialized()
	if err != nil {
		return fail(stderr, err)
	}
	if *rewrap {
		present, err := st.WrappedKeyPresent()
		if err != nil {
			return fail(stderr, err)
		}
		if !present {
			if initialized {
				return fail(stderr, errors.New("the data key is missing; use the dashboard recovery or -confirm-reset"))
			}
			return fail(stderr, errors.New("there is no wrapped data key to rewrap"))
		}
	}
	terminal := term.IsTerminal(int(os.Stdin.Fd()))
	var oldPassword, password string
	rewrapOld := *rewrap && initialized

	switch {
	case rewrapOld:
		if terminal {
			oldPassword, err = readPasswordOnce(stderr, int(os.Stdin.Fd()), "Old password: ")
			if err != nil {
				return fail(stderr, err)
			}
			password, err = readPassword(stderr)
			if err != nil {
				return fail(stderr, err)
			}
		} else {
			br := bufio.NewReader(os.Stdin)
			oldPassword, err = readPipedLine(br)
			if err != nil {
				return fail(stderr, err)
			}
			password, err = readPipedLine(br)
			if err != nil {
				return fail(stderr, err)
			}
		}
	case initialized && !*confirmReset:
		if !terminal {
			return fail(stderr, errors.New("the store has an encrypted data key; pass -rewrap to keep it or -confirm-reset to reset the password without it"))
		}
		old, err := readPasswordOnce(stderr, int(os.Stdin.Fd()), "Old password (leave empty to reset without it): ")
		if err != nil {
			return fail(stderr, err)
		}
		if old != "" {
			oldPassword = old
			rewrapOld = true
			password, err = readPassword(stderr)
			if err != nil {
				return fail(stderr, err)
			}
		} else {
			fmt.Fprint(stderr, "The data key stays locked with the old password. Type reset to change the password without it: ")
			line, rerr := bufio.NewReader(os.Stdin).ReadString('\n')
			if rerr != nil && !errors.Is(rerr, io.EOF) {
				return fail(stderr, fmt.Errorf("cannot read the confirmation: %w", rerr))
			}
			if strings.TrimSpace(line) != "reset" {
				return fail(stderr, errors.New("password not changed"))
			}
			password, err = readPassword(stderr)
			if err != nil {
				return fail(stderr, err)
			}
		}
	default:
		password, err = readPassword(stderr)
		if err != nil {
			return fail(stderr, err)
		}
	}

	if rewrapOld {
		present, err := st.WrappedKeyPresent()
		if err != nil {
			return fail(stderr, err)
		}
		if !present {
			return fail(stderr, errors.New("the data key is missing; use the dashboard recovery or -confirm-reset"))
		}
		stored, err := st.AdminHash()
		if err != nil {
			return fail(stderr, err)
		}
		if !dashboard.CheckPassword(stored, oldPassword) {
			return fail(stderr, errors.New("the old password is wrong"))
		}
	}
	hash, err := dashboard.HashPassword(password)
	if err != nil {
		return fail(stderr, err)
	}
	now := tara.RealClock{}.Now().Unix()
	audit := &store.AuditRow{
		Kind:    "admin",
		Agent:   "cli",
		Tool:    "set-password",
		Outcome: "ok",
		At:      now,
	}
	if rewrapOld {
		err = st.ChangeAdminPassword(hash, oldPassword, password, dashboard.DefaultPasswordIterations(), now, audit)
	} else if _, herr := st.AdminHash(); errors.Is(herr, store.ErrNotFound) {
		// The very first password from the command line creates the data key
		// just as the dashboard setup page does.
		_, err = st.InitAdminHashWithKey(hash, password, dashboard.DefaultPasswordIterations(), now, audit)
	} else if herr != nil {
		return fail(stderr, herr)
	} else {
		err = st.SetAdminHash(hash, now, audit)
	}
	if err != nil {
		return fail(stderr, err)
	}
	fmt.Fprintln(stdout, "password set")
	return 0
}

// readPipedLine reads one line for the non-interactive set-password path.
func readPipedLine(br *bufio.Reader) (string, error) {
	line, err := br.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("cannot read the password: %w", err)
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// readPassword reads the password from standard input. On a terminal it is
// read twice without echo and the two reads must match; from a pipe one line
// is read. Neither the password nor the hash is ever written to a stream.
func readPassword(stderr io.Writer) (string, error) {
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		first, err := readPasswordOnce(stderr, fd, "New password: ")
		if err != nil {
			return "", err
		}
		second, err := readPasswordOnce(stderr, fd, "Repeat password: ")
		if err != nil {
			return "", err
		}
		if first != second {
			return "", errors.New("the passwords do not match")
		}
		return first, nil
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("cannot read the password: %w", err)
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// readPasswordOnce prompts, reads one line without echo and ends the prompt.
func readPasswordOnce(stderr io.Writer, fd int, prompt string) (string, error) {
	fmt.Fprint(stderr, prompt)
	raw, err := term.ReadPassword(fd)
	fmt.Fprintln(stderr)
	if err != nil {
		return "", fmt.Errorf("cannot read the password: %w", err)
	}
	return string(raw), nil
}

// stringList collects the values of a repeatable flag.
type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ",") }

// Set appends one value. An empty value is refused: a Host header of "" would
// never match a request.
func (l *stringList) Set(v string) error {
	if v == "" {
		return errors.New("a value is required")
	}
	*l = append(*l, v)
	return nil
}

// hosts returns the flag values, or the comma-separated environment variable
// when the flag was not given: a flag overrides the variable.
func (l stringList) hosts(env string) []string {
	if len(l) > 0 {
		return []string(l)
	}
	var hosts []string
	for _, h := range strings.Split(os.Getenv(env), ",") {
		if h = strings.TrimSpace(h); h != "" {
			hosts = append(hosts, h)
		}
	}
	return hosts
}

// flagOrEnv returns the flag value, or the environment variable when the flag
// was not given: a flag overrides the variable.
func flagOrEnv(flagValue, env string) string {
	if flagValue != "" {
		return flagValue
	}
	return os.Getenv(env)
}

// parseLevel turns the --log-level value into a slog level.
func parseLevel(s string) (slog.Level, error) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(s)); err != nil {
		return 0, fmt.Errorf("unknown log level %q: use debug, info, warn or error", s)
	}
	return level, nil
}

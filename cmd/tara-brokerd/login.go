package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/skip2/go-qrcode"
	"golang.org/x/term"

	"github.com/EmpiresHQ/tara-broker/daemon"
)

// The login command talks only to the running daemon's control socket. It
// starts the same attempt the dashboard starts and follows its event stream.
// A device link and a Mobile-ID personal code are secrets: neither is printed
// by this file, and no error message carries one.

const (
	// loginSocketName is the control socket's file name in the state dir.
	loginSocketName = "control.sock"
	// loginDialTimeout bounds the probe that tells whether a daemon listens.
	loginDialTimeout = 5 * time.Second
	// loginCancelTimeout bounds the DELETE sent on an interrupt.
	loginCancelTimeout = 5 * time.Second
	// loginBodyLimit is the most stdin may hold in -json Mobile-ID mode.
	loginBodyLimit = 8 << 10

	// loginClearScreen homes the cursor and clears the terminal.
	loginClearScreen = "\x1b[H\x1b[2J"
	// loginSmartIDHint is the one line under the QR code.
	loginSmartIDHint = "Scan with the Smart-ID app. Ctrl-C cancels.\n"
	// loginPhonePrompt and loginIDCodePrompt ask for Mobile-ID data on the
	// terminal (standard error, so standard output stays clean).
	loginPhonePrompt  = "Phone (+372…): "
	loginIDCodePrompt = "Personal code: "

	loginSmartIDQR = "smartid-qr"
	loginMobileID  = "mobile-id"
)

// loginDeps are the parts of the login command a test replaces.
type loginDeps struct {
	// Terminal is true when standard output is a terminal. Tests set it.
	Terminal bool
}

// loginEvent is one NDJSON line of the control socket's events stream.
type loginEvent struct {
	AttemptID   string `json:"attempt_id"`
	Method      string `json:"method"`
	State       string `json:"state"`
	DeviceLink  string `json:"device_link"`
	ControlCode string `json:"control_code"`
	Error       string `json:"error"`
}

// loginRequest is the body of POST /v1/login/{service}.
type loginRequest struct {
	Method string `json:"method"`
	Phone  string `json:"phone,omitempty"`
	IDCode string `json:"id_code,omitempty"`
}

// loginMobileIDInput is the one JSON object -json -mobile-id reads from stdin.
type loginMobileIDInput struct {
	Phone  string `json:"phone"`
	IDCode string `json:"id_code"`
}

// runLogin implements "tara-brokerd login".
func runLogin(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return loginCommand(ctx, args, stdin, stdout, stderr, loginDeps{
		Terminal: loginStdoutIsTerminal(stdout),
	})
}

// loginStdoutIsTerminal reports whether w is a terminal.
func loginStdoutIsTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// loginCommand runs one login against the daemon's control socket and returns
// the process exit code.
func loginCommand(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, d loginDeps) int {
	fs := flag.NewFlagSet("tara-brokerd login", flag.ContinueOnError)
	fs.SetOutput(stderr)
	stateDir := fs.String("state-dir", "", "state directory (default: the user's state directory)")
	mobileID := fs.Bool("mobile-id", false, "log in with Mobile-ID")
	jsonOut := fs.Bool("json", false, "print the login events as JSON lines")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 || fs.Arg(0) == "" {
		usage(stderr)
		return 2
	}
	service := fs.Arg(0)

	dir := flagOrEnv(*stateDir, "TARA_BROKERD_STATE_DIR")
	if dir == "" {
		def, err := daemon.DefaultStateDir()
		if err != nil {
			return fail(stderr, err)
		}
		dir = def
	}

	sock := filepath.Join(dir, loginSocketName)
	conn, err := net.DialTimeout("unix", sock, loginDialTimeout)
	if err != nil {
		return fail(stderr, fmt.Errorf("the daemon is not running (no control socket in %s)", dir))
	}
	_ = conn.Close()

	if !d.Terminal && !*jsonOut && !*mobileID {
		return fail(stderr, errors.New("the QR code needs a terminal; use ssh -t or -json"))
	}

	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", sock)
		},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	const base = "http://control"
	servicePath := "/v1/login/" + url.PathEscape(service)

	method := loginSmartIDQR
	var phone, idCode string
	if *mobileID {
		method = loginMobileID
		var interrupted bool
		phone, idCode, interrupted, err = loginReadMobileID(ctx, stdin, stderr, *jsonOut)
		if interrupted {
			return 130
		}
		if err != nil {
			return fail(stderr, err)
		}
	}

	payload, err := json.Marshal(loginRequest{Method: method, Phone: phone, IDCode: idCode})
	if err != nil {
		return fail(stderr, errors.New("cannot encode the login request"))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+servicePath, bytes.NewReader(payload))
	if err != nil {
		return fail(stderr, errors.New("cannot start the login"))
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return loginInterrupted(client, base, servicePath)
		}
		return fail(stderr, errors.New("the daemon did not answer the login request"))
	}
	answer, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	_ = resp.Body.Close()
	if ctx.Err() != nil {
		return loginInterrupted(client, base, servicePath)
	}
	if resp.StatusCode != http.StatusAccepted {
		msg := "the login could not start"
		var answerError struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(answer, &answerError) == nil && answerError.Error != "" {
			msg = answerError.Error
		}
		return fail(stderr, errors.New(msg))
	}
	if readErr != nil {
		return fail(stderr, errors.New("the daemon did not answer the login request"))
	}

	eventsReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+servicePath+"/events", nil)
	if err != nil {
		return fail(stderr, errors.New("cannot read the login events"))
	}
	eventsResp, err := client.Do(eventsReq)
	if err != nil {
		if ctx.Err() != nil {
			return loginInterrupted(client, base, servicePath)
		}
		return fail(stderr, errors.New("the daemon did not answer the login events"))
	}
	defer eventsResp.Body.Close()
	if eventsResp.StatusCode != http.StatusOK {
		return fail(stderr, errors.New("the daemon did not answer the login events"))
	}

	return loginFollowEvents(ctx, client, base, servicePath, service, eventsResp.Body, stdout, stderr, d, *jsonOut)
}

// loginFollowEvents reads the event stream until the attempt ends, printing
// what the mode asks for. It returns the process exit code.
func loginFollowEvents(ctx context.Context, client *http.Client, base, servicePath, service string,
	body io.Reader, stdout, stderr io.Writer, d loginDeps, jsonOut bool) int {
	br := bufio.NewReader(body)
	var lastLink, lastCode string
	for {
		line, readErr := br.ReadBytes('\n')
		if ctx.Err() != nil {
			if closer, ok := body.(io.Closer); ok {
				_ = closer.Close()
			}
			return loginInterrupted(client, base, servicePath)
		}
		if len(line) > 0 {
			if jsonOut {
				if _, err := stdout.Write(line); err != nil {
					return 1
				}
				if !bytes.HasSuffix(line, []byte("\n")) {
					fmt.Fprintln(stdout)
				}
			}
			var ev loginEvent
			if err := json.Unmarshal(bytes.TrimRight(line, "\r\n"), &ev); err != nil {
				return fail(stderr, errors.New("the daemon sent an unreadable login event"))
			}
			if d.Terminal && !jsonOut && ev.DeviceLink != "" && ev.DeviceLink != lastLink {
				lastLink = ev.DeviceLink
				qr, err := qrcode.New(ev.DeviceLink, qrcode.Low)
				if err != nil {
					return fail(stderr, errors.New("the QR code could not be drawn"))
				}
				fmt.Fprint(stdout, loginClearScreen)
				fmt.Fprint(stdout, qr.ToSmallString(false))
				fmt.Fprint(stdout, loginSmartIDHint)
			}
			if !jsonOut && ev.ControlCode != "" && ev.ControlCode != lastCode {
				lastCode = ev.ControlCode
				fmt.Fprintf(stdout, "Check that your phone shows %s, then enter PIN1.\n", ev.ControlCode)
			}
			switch ev.State {
			case "done":
				if !jsonOut {
					fmt.Fprintf(stdout, "Logged in to %s.\n", service)
				}
				return 0
			case "failed":
				msg := ev.Error
				if msg == "" {
					msg = "the login failed"
				}
				return fail(stderr, errors.New(msg))
			case "":
				return fail(stderr, errors.New("the login attempt ended"))
			}
		}
		if readErr != nil {
			if ctx.Err() != nil {
				if closer, ok := body.(io.Closer); ok {
					_ = closer.Close()
				}
				return loginInterrupted(client, base, servicePath)
			}
			if errors.Is(readErr, io.EOF) {
				return fail(stderr, errors.New("the login did not finish"))
			}
			return fail(stderr, errors.New("cannot read the login events"))
		}
	}
}

// loginInterrupted sends DELETE for the attempt and returns the exit code of
// an interrupted command (128 + SIGINT).
func loginInterrupted(client *http.Client, base, servicePath string) int {
	ctx, cancel := context.WithTimeout(context.Background(), loginCancelTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, base+servicePath, nil)
	if err == nil {
		if resp, derr := client.Do(req); derr == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}
	return 130
}

// loginReadMobileID runs the Mobile-ID input reader so that an interrupt while
// standard input is still open ends at once. interrupted is true when ctx
// ended before the input arrived.
func loginReadMobileID(ctx context.Context, stdin io.Reader, stderr io.Writer, jsonOut bool) (phone, idCode string, interrupted bool, err error) {
	type result struct {
		phone, idCode string
		err           error
	}
	ch := make(chan result, 1)
	go func() {
		var r result
		if jsonOut {
			r.phone, r.idCode, r.err = readLoginMobileIDJSON(stdin)
		} else {
			r.phone, r.idCode, r.err = readLoginMobileIDTerminal(stdin, stderr)
		}
		ch <- r
	}()
	select {
	case <-ctx.Done():
		return "", "", true, nil
	case r := <-ch:
		if ctx.Err() != nil {
			return "", "", true, nil
		}
		return r.phone, r.idCode, false, r.err
	}
}

// readLoginMobileIDTerminal asks for the phone number and personal code on the
// terminal. The answers come from standard input only, never flags or the
// environment, and no error carries what was typed.
func readLoginMobileIDTerminal(stdin io.Reader, stderr io.Writer) (phone, idCode string, err error) {
	br := bufio.NewReader(stdin)
	phone, err = readLoginAnswer(br, stderr, loginPhonePrompt)
	if err != nil {
		return "", "", errors.New("a phone number is required")
	}
	idCode, err = readLoginAnswer(br, stderr, loginIDCodePrompt)
	if err != nil {
		return "", "", errors.New("a personal code is required")
	}
	return phone, idCode, nil
}

// readLoginAnswer prompts and reads one non-empty line.
func readLoginAnswer(br *bufio.Reader, stderr io.Writer, prompt string) (string, error) {
	fmt.Fprint(stderr, prompt)
	line, err := br.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	value := strings.TrimSpace(line)
	if value == "" {
		return "", errors.New("empty answer")
	}
	return value, nil
}

// readLoginMobileIDJSON reads the one JSON object -json -mobile-id takes on
// standard input and checks it completely.
func readLoginMobileIDJSON(stdin io.Reader) (phone, idCode string, err error) {
	invalid := errors.New("cannot read the Mobile-ID phone and personal code from standard input")
	dec := json.NewDecoder(io.LimitReader(stdin, loginBodyLimit))
	dec.DisallowUnknownFields()
	var in loginMobileIDInput
	if err := dec.Decode(&in); err != nil {
		return "", "", invalid
	}
	if in.Phone == "" || in.IDCode == "" {
		return "", "", errors.New("Mobile-ID needs a phone number and a personal code")
	}
	return in.Phone, in.IDCode, nil
}

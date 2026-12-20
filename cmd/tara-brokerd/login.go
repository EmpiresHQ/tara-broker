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
	"time"

	"golang.org/x/term"

	"github.com/EmpiresHQ/tara-broker/daemon"
	"github.com/EmpiresHQ/tara-broker/internal/loginqr"
)

// The login command talks only to the running daemon's control socket. It
// starts the same attempt the dashboard starts and follows its event stream.
// The saved owner login details stay in the broker: this command sends only a
// method and binding selector and never asks for a phone number or personal
// code. A device link, provider picture and comparison code are login secrets:
// none is printed raw by this file, and no error message carries one.

const (
	// loginDialTimeout bounds the probe that tells whether a daemon listens.
	loginDialTimeout = 5 * time.Second
	// loginCancelTimeout bounds the DELETE sent on an interrupt.
	loginCancelTimeout = 5 * time.Second
	// loginAnswerLimit is the most the control socket's answers may hold.
	loginAnswerLimit = 4 << 10
	// loginServicesLimit is the most GET /v1/services may hold.
	loginServicesLimit = 1 << 20

	// loginClearScreen homes the cursor and clears the terminal.
	loginClearScreen = "\x1b[H\x1b[2J"
	// loginSmartIDHint is the one line under the QR code.
	loginSmartIDHint = "Scan with the Smart-ID app. Ctrl-C cancels.\n"
	// loginBrowserHint precedes the owner URL of a browser-required login. The
	// CLI only prints the URL; the owner opens it by explicit action.
	loginBrowserHint = "Open this URL in a browser to log in:\n"

	// The login methods and surfaces the command can render.
	loginMethodQR         = "smartid-qr"
	loginSmartIDCode      = "smartid-code"
	loginMobileID         = "mobile-id"
	loginMethodIDCard     = "id-card"
	loginSurfaceQRLink    = "qr-link"
	loginSurfaceQRPNG     = "qr-png"
	loginSurfaceCompare   = "compare"
	loginSurfaceWidget    = "widget"
	loginSurfaceRedirect  = "redirect"
	loginInputNone        = "none"
	loginInputPersonal    = "personal-code"
	loginInputPhoneAndPin = "phone-and-code"
)

// The fixed refusals of the login command. Each is written here and never
// carries a contact value, a device link, a token or a personal code.
const (
	loginErrQRNeedsTerminal = "the QR code needs a terminal; use ssh -t or -json"
	loginErrMethodConflict  = "-mobile-id and -method select different methods"
	loginErrServices        = "the daemon did not answer the login offers"
	loginErrServicesRead    = "the daemon sent unreadable login offers"
	loginErrUnknownService  = "the daemon does not know that service"
	loginErrBinding         = "login binding is not available"
	loginErrMethod          = "login method is not offered"
	loginErrAmbiguous       = "login selection is ambiguous; choose -binding and -method"
	loginErrNoQR            = "no QR login is available; choose -method"
	loginErrMethodSupport   = "login method is not supported"
	loginErrStart           = "the login could not start"
	loginErrStartAnswer     = "the daemon did not answer the login request"
	loginErrAttempt         = "the daemon did not return a login attempt"
	loginErrEventsAnswer    = "the daemon did not answer the login events"
	loginErrEventsRead      = "cannot read the login events"
	loginErrEvent           = "the daemon sent an unreadable login event"
	loginErrEnded           = "the login attempt ended"
	loginErrUnfinished      = "the login did not finish"
	loginErrPicture         = "the login picture could not be drawn"
)

// loginEvent is one NDJSON line of the control socket's events stream.
type loginEvent struct {
	AttemptID       string `json:"attempt_id"`
	Binding         string `json:"binding"`
	Provider        string `json:"provider"`
	Method          string `json:"method"`
	State           string `json:"state"`
	Surface         string `json:"surface"`
	Revision        uint64 `json:"revision"`
	Deadline        string `json:"deadline"`
	FrameUntil      string `json:"frame_until"`
	DeviceLink      string `json:"device_link"`
	QRPNG           string `json:"qr_png"`
	ControlCode     string `json:"control_code"`
	BrowserRequired bool   `json:"browser_required"`
	BrowserURL      string `json:"browser_url"`
	Code            string `json:"code"`
	Error           string `json:"error"`
}

// loginService is one service in the answer of GET /v1/services.
type loginService struct {
	Service string       `json:"service"`
	Title   string       `json:"title"`
	State   string       `json:"state"`
	Offers  []loginOffer `json:"offers"`
}

// loginOffer is one effective login offer of a service. It names only the
// selector and rendering shape, never a contact value.
type loginOffer struct {
	Binding    string `json:"binding"`
	Provider   string `json:"provider"`
	Method     string `json:"method"`
	Input      string `json:"input"`
	Surface    string `json:"surface"`
	StoredPush bool   `json:"stored_push"`
}

// loginRequest is the selector-only body of POST /v1/login/{service}. Contact
// fields are never part of it.
type loginRequest struct {
	Method  string `json:"method,omitempty"`
	Binding string `json:"binding,omitempty"`
}

// runLogin implements "tara-brokerd login".
func runLogin(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return loginCommand(ctx, args, stdin, stdout, stderr, loginStdoutIsTerminal(stdout))
}

// loginStdoutIsTerminal reports whether w is a terminal.
func loginStdoutIsTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// loginCommand runs one login against the daemon's control socket and returns
// the process exit code. stdin is accepted for compatibility and never read.
func loginCommand(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, terminal bool) int {
	fs := flag.NewFlagSet("tara-brokerd login", flag.ContinueOnError)
	fs.SetOutput(stderr)
	stateDir := fs.String("state-dir", "", "state directory (default: the user's state directory)")
	bindingFlag := fs.String("binding", "", "login binding (optional)")
	methodFlag := fs.String("method", "", "login method: smartid-qr, smartid-code, mobile-id or id-card")
	mobileID := fs.Bool("mobile-id", false, "log in with Mobile-ID (alias for -method mobile-id)")
	jsonOut := fs.Bool("json", false, "print the login events as JSON lines")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 || fs.Arg(0) == "" {
		usage(stderr)
		return 2
	}
	service := fs.Arg(0)

	method := *methodFlag
	if *mobileID {
		if method != "" && method != loginMobileID {
			return fail(stderr, errors.New(loginErrMethodConflict))
		}
		method = loginMobileID
	}

	dir := flagOrEnv(*stateDir, "TARA_BROKERD_STATE_DIR")
	if dir == "" {
		def, err := daemon.DefaultStateDir()
		if err != nil {
			return fail(stderr, err)
		}
		dir = def
	}

	sock := daemon.ControlSocketPath(dir)
	conn, err := net.DialTimeout("unix", sock, loginDialTimeout)
	if err != nil {
		return fail(stderr, fmt.Errorf("the daemon is not running (no control socket in %s)", dir))
	}
	_ = conn.Close()

	// The default is QR, so it still needs a terminal unless -json or an
	// explicit comparison method was chosen.
	if !terminal && !*jsonOut && (method == "" || method == loginMethodQR) {
		return fail(stderr, errors.New(loginErrQRNeedsTerminal))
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

	services, err := loginFetchServices(ctx, client, base)
	if err != nil {
		if ctx.Err() != nil {
			return 130
		}
		return fail(stderr, err)
	}
	offer, err := loginChooseOffer(services, service, *bindingFlag, method)
	if err != nil {
		return fail(stderr, err)
	}

	payload, err := json.Marshal(loginRequest{Method: offer.Method, Binding: offer.Binding})
	if err != nil {
		return fail(stderr, errors.New(loginErrStart))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+servicePath, bytes.NewReader(payload))
	if err != nil {
		return fail(stderr, errors.New(loginErrStart))
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return loginInterrupted(client, base, servicePath, "")
		}
		return fail(stderr, errors.New(loginErrStartAnswer))
	}
	answer, readErr := io.ReadAll(io.LimitReader(resp.Body, loginAnswerLimit))
	_ = resp.Body.Close()
	if ctx.Err() != nil {
		return loginInterrupted(client, base, servicePath, "")
	}
	if resp.StatusCode != http.StatusAccepted {
		msg := loginErrStart
		var answerError struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(answer, &answerError) == nil && answerError.Error != "" {
			msg = answerError.Error
		}
		return fail(stderr, loginStartFailure(msg))
	}
	if readErr != nil {
		return fail(stderr, errors.New(loginErrStartAnswer))
	}
	var start struct {
		AttemptID string `json:"attempt_id"`
	}
	if err := json.Unmarshal(answer, &start); err != nil || start.AttemptID == "" {
		return fail(stderr, errors.New(loginErrAttempt))
	}
	attemptID := start.AttemptID

	eventsQuery := url.Values{"attempt_id": {attemptID}}.Encode()
	eventsReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+servicePath+"/events?"+eventsQuery, nil)
	if err != nil {
		return fail(stderr, errors.New(loginErrEventsRead))
	}
	eventsResp, err := client.Do(eventsReq)
	if err != nil {
		if ctx.Err() != nil {
			return loginInterrupted(client, base, servicePath, attemptID)
		}
		return fail(stderr, errors.New(loginErrEventsAnswer))
	}
	defer eventsResp.Body.Close()
	if eventsResp.StatusCode != http.StatusOK {
		return fail(stderr, errors.New(loginErrEventsAnswer))
	}

	return loginFollowEvents(ctx, client, base, servicePath, attemptID, service, eventsResp.Body, stdout, stderr, terminal, *jsonOut)
}

// loginFetchServices reads the effective service offers from the control
// socket within the fixed bound.
func loginFetchServices(ctx context.Context, client *http.Client, base string) ([]loginService, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/services", nil)
	if err != nil {
		return nil, errors.New(loginErrServices)
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New(loginErrServices)
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, loginServicesLimit+1))
	if resp.StatusCode != http.StatusOK || readErr != nil || len(body) > loginServicesLimit {
		return nil, errors.New(loginErrServicesRead)
	}
	var services []loginService
	if err := json.Unmarshal(body, &services); err != nil {
		return nil, errors.New(loginErrServicesRead)
	}
	return services, nil
}

// loginChooseOffer resolves the command's method and binding against the
// service's effective offers. With no method it defaults to Smart-ID QR only
// when that offer is available; unsupported or ambiguous choices are refused
// before any POST.
func loginChooseOffer(services []loginService, service, binding, method string) (loginOffer, error) {
	var found *loginService
	for i := range services {
		if services[i].Service != service {
			continue
		}
		if found != nil {
			return loginOffer{}, errors.New(loginErrUnknownService)
		}
		found = &services[i]
	}
	if found == nil {
		return loginOffer{}, errors.New(loginErrUnknownService)
	}
	if method != "" && !loginMethodSupported(method) {
		return loginOffer{}, errors.New(loginErrMethodSupport)
	}
	var candidates []loginOffer
	for _, offer := range found.Offers {
		if binding != "" && offer.Binding != binding {
			continue
		}
		if method != "" && offer.Method != method {
			continue
		}
		candidates = append(candidates, offer)
	}
	if method == "" {
		var qrs []loginOffer
		for _, offer := range candidates {
			if offer.Method == loginMethodQR {
				qrs = append(qrs, offer)
			}
		}
		if len(qrs) == 0 {
			if binding != "" && !loginHasBinding(found.Offers, binding) {
				return loginOffer{}, errors.New(loginErrBinding)
			}
			return loginOffer{}, errors.New(loginErrNoQR)
		}
		candidates = qrs
	}
	if len(candidates) == 0 {
		if binding != "" && !loginHasBinding(found.Offers, binding) {
			return loginOffer{}, errors.New(loginErrBinding)
		}
		return loginOffer{}, errors.New(loginErrMethod)
	}
	if len(candidates) > 1 {
		return loginOffer{}, errors.New(loginErrAmbiguous)
	}
	offer := candidates[0]
	if !loginOfferUsable(offer) {
		return loginOffer{}, errors.New(loginErrMethodSupport)
	}
	return offer, nil
}

// loginHasBinding reports whether any offer belongs to the named binding.
func loginHasBinding(offers []loginOffer, binding string) bool {
	for _, offer := range offers {
		if offer.Binding == binding {
			return true
		}
	}
	return false
}

// loginMethodSupported reports whether the command knows how to select and
// render this method.
func loginMethodSupported(method string) bool {
	switch method {
	case loginMethodQR, loginSmartIDCode, loginMobileID, loginMethodIDCard:
		return true
	}
	return false
}

// loginOfferBrowserRequired reports whether an offer is completed in a
// browser page, handed off through the owner socket as a live URL.
func loginOfferBrowserRequired(offer loginOffer) bool {
	return offer.Surface == loginSurfaceWidget || offer.Surface == loginSurfaceRedirect
}

// loginOfferUsable reports whether an offer needs only the stored login
// details or a browser handoff and has a rendering shape the command supports.
func loginOfferUsable(offer loginOffer) bool {
	switch offer.Method {
	case loginMethodQR:
		return offer.Input == loginInputNone &&
			(offer.Surface == loginSurfaceQRLink || offer.Surface == loginSurfaceQRPNG)
	case loginSmartIDCode:
		if offer.StoredPush && offer.Surface == loginSurfaceCompare && offer.Input == loginInputPersonal {
			return true
		}
		return loginOfferBrowserRequired(offer)
	case loginMobileID:
		if offer.StoredPush && offer.Surface == loginSurfaceCompare && offer.Input == loginInputPhoneAndPin {
			return true
		}
		return loginOfferBrowserRequired(offer)
	case loginMethodIDCard:
		// Only the browser widget card is reachable here; a local signing
		// offer has surface "none" and stays refused.
		return offer.Input == loginInputNone && offer.Surface == loginSurfaceWidget
	default:
		return false
	}
}

// loginStartFailure returns the fixed message for a refused POST, pointing a
// missing saved login detail at the dashboard where it is edited.
func loginStartFailure(msg string) error {
	switch msg {
	case "a personal code is required",
		"phone number and personal code are required",
		"a confirmed phone number is required":
		return errors.New(msg + " (set up the login details on the dashboard)")
	default:
		return errors.New(msg)
	}
}

// loginFollowEvents reads the scoped event stream until the attempt ends,
// printing what the mode asks for. It returns the process exit code.
func loginFollowEvents(ctx context.Context, client *http.Client, base, servicePath, attemptID, service string,
	body io.Reader, stdout, stderr io.Writer, terminal bool, jsonOut bool) int {
	br := bufio.NewReader(body)
	type pictureKey struct{ link, png string }
	var lastPicture pictureKey
	var lastCode string
	var lastBrowserURL string
	clearPrompt := func() {
		if jsonOut || (lastPicture == (pictureKey{}) && lastCode == "" && lastBrowserURL == "") {
			return
		}
		fmt.Fprint(stdout, loginClearScreen)
		lastPicture = pictureKey{}
		lastCode = ""
		lastBrowserURL = ""
	}
	for {
		line, readErr := br.ReadBytes('\n')
		if ctx.Err() != nil {
			clearPrompt()
			return loginInterrupted(client, base, servicePath, attemptID)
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
				clearPrompt()
				return fail(stderr, errors.New(loginErrEvent))
			}
			if !jsonOut {
				browserOwned := ev.BrowserRequired || ev.BrowserURL != "" ||
					ev.Surface == loginSurfaceWidget || ev.Surface == loginSurfaceRedirect
				if browserOwned {
					// A browser-required attempt owns its prompt and comparison.
					// One URL is shown, never a fake QR picture or widget code.
					if ev.BrowserURL != "" && ev.BrowserURL != lastBrowserURL {
						fmt.Fprint(stdout, loginClearScreen)
						lastPicture = pictureKey{}
						lastCode = ""
						lastBrowserURL = ev.BrowserURL
						fmt.Fprintf(stdout, "%s%s\n", loginBrowserHint, ev.BrowserURL)
					}
				} else {
					if lastBrowserURL != "" {
						fmt.Fprint(stdout, loginClearScreen)
						lastBrowserURL = ""
					}
					picture := pictureKey{link: ev.DeviceLink, png: ev.QRPNG}
					if picture.link != "" || picture.png != "" {
						if picture != lastPicture {
							out, err := loginqr.Terminal(picture.link, picture.png)
							if err != nil {
								clearPrompt()
								return fail(stderr, errors.New(loginErrPicture))
							}
							fmt.Fprint(stdout, loginClearScreen)
							fmt.Fprint(stdout, out)
							fmt.Fprint(stdout, loginSmartIDHint)
							lastPicture = picture
							lastCode = ""
						}
					} else if lastPicture != (pictureKey{}) {
						fmt.Fprint(stdout, loginClearScreen)
						lastPicture = pictureKey{}
					}
					if ev.ControlCode != "" {
						if ev.ControlCode != lastCode {
							if lastPicture != (pictureKey{}) || lastCode != "" {
								fmt.Fprint(stdout, loginClearScreen)
								lastPicture = pictureKey{}
							}
							lastCode = ev.ControlCode
							fmt.Fprintf(stdout, "Check that your phone shows %s, then enter PIN1.\n", ev.ControlCode)
						}
					} else if lastCode != "" {
						fmt.Fprint(stdout, loginClearScreen)
						lastCode = ""
					}
				}
			}
			switch ev.State {
			case "done":
				clearPrompt()
				if !jsonOut {
					fmt.Fprintf(stdout, "Logged in to %s.\n", service)
				}
				return 0
			case "failed":
				clearPrompt()
				msg := ev.Error
				if msg == "" {
					msg = "the login failed"
				}
				return fail(stderr, errors.New(msg))
			case "":
				clearPrompt()
				return fail(stderr, errors.New(loginErrEnded))
			}
		}
		if readErr != nil {
			if ctx.Err() != nil {
				clearPrompt()
				return loginInterrupted(client, base, servicePath, attemptID)
			}
			if errors.Is(readErr, io.EOF) {
				clearPrompt()
				return fail(stderr, errors.New(loginErrUnfinished))
			}
			clearPrompt()
			return fail(stderr, errors.New(loginErrEventsRead))
		}
	}
}

// loginInterrupted sends DELETE for the one returned attempt and returns the
// exit code of an interrupted command (128 + SIGINT). Before an attempt id is
// known it sends nothing: an unscoped DELETE could cancel a different attempt.
func loginInterrupted(client *http.Client, base, servicePath, attemptID string) int {
	if attemptID != "" {
		ctx, cancel := context.WithTimeout(context.Background(), loginCancelTimeout)
		defer cancel()
		query := url.Values{"attempt_id": {attemptID}}.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, base+servicePath+"?"+query, nil)
		if err == nil {
			if resp, derr := client.Do(req); derr == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
		}
	}
	return 130
}

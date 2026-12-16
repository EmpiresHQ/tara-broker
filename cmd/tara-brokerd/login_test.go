package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skip2/go-qrcode"
)

// startLoginFake serves h on a unix socket named control.sock in a fresh
// temporary directory and returns that state directory.
func startLoginFake(t *testing.T, h http.Handler) string {
	t.Helper()
	t.Setenv("GOTMPDIR", "/tmp")
	dir := t.TempDir()
	sock := filepath.Join(dir, "control.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listening on the fake control socket: %v", err)
	}
	srv := &http.Server{Handler: h}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-done
	})
	return dir
}

// loginQRText is the small terminal QR of one link, as the command must draw
// it.
func loginQRText(t *testing.T, link string) string {
	t.Helper()
	qr, err := qrcode.New(link, qrcode.Low)
	if err != nil {
		t.Fatalf("building the expected QR code: %v", err)
	}
	return qr.ToSmallString(false)
}

// loginAnswer accepts the POST of a login and answers the attempt id.
func loginAnswer(t *testing.T, w http.ResponseWriter, attemptID string) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	body, err := json.Marshal(struct {
		AttemptID string `json:"attempt_id"`
	}{AttemptID: attemptID})
	if err != nil {
		t.Errorf("encoding the fake login answer: %v", err)
		return
	}
	if _, err := w.Write(body); err != nil {
		t.Errorf("writing the fake login answer: %v", err)
	}
}

// loginEvents writes the given NDJSON lines and flushes them.
func loginEvents(w http.ResponseWriter, lines ...string) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	for _, line := range lines {
		_, _ = io.WriteString(w, line+"\n")
	}
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// loginPostBody is the JSON body the command POSTs to start a login.
type loginPostBody struct {
	Method string `json:"method"`
	Phone  string `json:"phone"`
	IDCode string `json:"id_code"`
}

// TestLoginDrawsQRPerLink: on a terminal the command draws the QR of every new
// device link, clearing the screen before each, prints the one hint line and
// never prints the link text itself.
func TestLoginDrawsQRPerLink(t *testing.T) {
	const (
		linkA = "smart-id://test-link-one"
		linkB = "smart-id://test-link-two"
	)
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			var body loginPostBody
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decoding the login POST body: %v", err)
				http.Error(w, "bad body", http.StatusBadRequest)
				return
			}
			if body.Method != "smartid-qr" {
				t.Errorf("login POST method = %q, want %q", body.Method, "smartid-qr")
			}
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			loginEvents(w,
				`{"attempt_id":"attempt-1","method":"smartid-qr","state":"pending","device_link":"`+linkA+`"}`,
				`{"attempt_id":"attempt-1","method":"smartid-qr","state":"pending","device_link":"`+linkB+`"}`,
				`{"attempt_id":"attempt-1","method":"smartid-qr","state":"done"}`,
			)
		default:
			http.NotFound(w, r)
		}
	}))

	var stdout, stderr bytes.Buffer
	code := loginCommand(context.Background(),
		[]string{"-state-dir", dir, "health"},
		strings.NewReader(""), &stdout, &stderr, true)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr is not empty, want nothing on standard error")
	}

	out := stdout.String()
	qrA := loginQRText(t, linkA)
	qrB := loginQRText(t, linkB)
	if got := strings.Count(out, qrA); got != 1 {
		t.Errorf("the first QR code is drawn %d times, want 1", got)
	}
	if got := strings.Count(out, qrB); got != 1 {
		t.Errorf("the second QR code is drawn %d times, want 1", got)
	}
	if got := strings.Count(out, "\x1b[H\x1b[2J"); got != 2 {
		t.Errorf("the screen is cleared %d times, want 2", got)
	}
	const hint = "Scan with the Smart-ID app. Ctrl-C cancels.\n"
	if got := strings.Count(out, hint); got != 2 {
		t.Errorf("the Smart-ID hint is printed %d times, want 2", got)
	}
	if strings.Contains(out, linkA) || strings.Contains(out, linkB) {
		t.Errorf("standard output printed a device link; the link is a login secret")
	}
	if !strings.Contains(out, "Logged in to health.\n") {
		t.Errorf("standard output is missing the logged-in line")
	}
	if i, j := strings.Index(out, qrA), strings.Index(out, qrB); i < 0 || j < 0 || i > j {
		t.Errorf("the QR codes are not drawn in the order the links arrived")
	}
}

// TestLoginStateDirFromEnv: when -state-dir is not given, login finds the
// control socket in the directory named by TARA_BROKERD_STATE_DIR.
func TestLoginStateDirFromEnv(t *testing.T) {
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			loginEvents(w, `{"attempt_id":"attempt-1","method":"smartid-qr","state":"done"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Setenv("TARA_BROKERD_STATE_DIR", dir)

	var stdout, stderr bytes.Buffer
	code := loginCommand(context.Background(),
		[]string{"-json", "health"},
		strings.NewReader(""), &stdout, &stderr, true)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	const want = `{"attempt_id":"attempt-1","method":"smartid-qr","state":"done"}` + "\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr is not empty, want nothing on standard error")
	}
}

// TestLoginNoTerminalRefuses: without a terminal and without -json or
// -mobile-id the command refuses before sending anything to the daemon.
func TestLoginNoTerminalRefuses(t *testing.T) {
	requests := make(chan string, 4)
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case requests <- r.Method + " " + r.URL.Path:
		default:
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			loginEvents(w, `{"attempt_id":"attempt-1","method":"smartid-qr","state":"done"}`)
		default:
			http.NotFound(w, r)
		}
	}))

	var stdout, stderr bytes.Buffer
	code := loginCommand(context.Background(),
		[]string{"-state-dir", dir, "health"},
		strings.NewReader(""), &stdout, &stderr, false)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout is not empty, want nothing on standard output")
	}
	const want = "tara-brokerd: the QR code needs a terminal; use ssh -t or -json\n"
	if stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
	select {
	case got := <-requests:
		t.Errorf("a request reached the control socket: %s", got)
	default:
	}
}

// TestLoginDone: a done event prints one line and exits 0.
func TestLoginDone(t *testing.T) {
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			loginEvents(w,
				`{"attempt_id":"attempt-1","method":"smartid-qr","state":"pending"}`,
				`{"attempt_id":"attempt-1","method":"smartid-qr","state":"done"}`,
			)
		default:
			http.NotFound(w, r)
		}
	}))

	var stdout, stderr bytes.Buffer
	code := loginCommand(context.Background(),
		[]string{"-state-dir", dir, "health"},
		strings.NewReader(""), &stdout, &stderr, true)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	const want = "Logged in to health.\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr is not empty, want nothing on standard error")
	}
}

// TestLoginFailed: a failed event prints the event's error and exits 1.
func TestLoginFailed(t *testing.T) {
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			loginEvents(w,
				`{"attempt_id":"attempt-1","method":"smartid-qr","state":"failed","error":"the owner did not confirm"}`,
			)
		default:
			http.NotFound(w, r)
		}
	}))

	var stdout, stderr bytes.Buffer
	code := loginCommand(context.Background(),
		[]string{"-state-dir", dir, "health"},
		strings.NewReader(""), &stdout, &stderr, true)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout is not empty, want nothing on standard output")
	}
	const want = "tara-brokerd: the owner did not confirm\n"
	if stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
}

// TestLoginRejectsNonStringEventMetadata: an event whose attempt_id or method
// is not a string is refused as an unreadable login event, even though the
// login command does not use either metadata field.
func TestLoginRejectsNonStringEventMetadata(t *testing.T) {
	cases := []struct {
		name  string
		event string
	}{
		{"attempt_id", `{"attempt_id":1,"method":"smartid-qr","state":"done"}`},
		{"method", `{"attempt_id":"attempt-1","method":1,"state":"done"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
					loginAnswer(t, w, "attempt-1")
				case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
					loginEvents(w, c.event)
				default:
					http.NotFound(w, r)
				}
			}))

			var stdout, stderr bytes.Buffer
			code := loginCommand(context.Background(),
				[]string{"-state-dir", dir, "health"},
				strings.NewReader(""), &stdout, &stderr, true)
			if code != 1 {
				t.Fatalf("exit code = %d, want 1", code)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout is not empty, want nothing on standard output")
			}
			const want = "tara-brokerd: the daemon sent an unreadable login event\n"
			if stderr.String() != want {
				t.Errorf("stderr = %q, want %q", stderr.String(), want)
			}
		})
	}
}

// TestLoginJSONPassesLines: with -json every event line is copied to standard
// output unchanged and nothing is drawn, even on a terminal.
func TestLoginJSONPassesLines(t *testing.T) {
	const (
		link  = "smart-id://test-link-json"
		line1 = `{"attempt_id":"attempt-1","method":"smartid-qr","state":"pending","device_link":"` + link + `"}`
		line2 = `{"attempt_id":"attempt-1","method":"smartid-qr","state":"done"}`
	)
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			loginEvents(w, line1, line2)
		default:
			http.NotFound(w, r)
		}
	}))

	var stdout, stderr bytes.Buffer
	code := loginCommand(context.Background(),
		[]string{"-state-dir", dir, "-json", "health"},
		strings.NewReader(""), &stdout, &stderr, true)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	want := line1 + "\n" + line2 + "\n"
	if stdout.String() != want {
		t.Errorf("stdout does not hold exactly the two event lines copied from the stream")
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr is not empty, want nothing on standard error")
	}
}

// TestLoginMobileIDAsksAndShowsCode: -mobile-id asks for the phone number and
// personal code on standard input, sends them in the POST body, prints the
// control-code sentence once and never prints the personal code.
func TestLoginMobileIDAsksAndShowsCode(t *testing.T) {
	const (
		phone   = "+3725000000"
		idCode  = "60001019906"
		control = "1234"
	)
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			var body loginPostBody
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decoding the Mobile-ID POST body: %v", err)
				http.Error(w, "bad body", http.StatusBadRequest)
				return
			}
			if body.Method != "mobile-id" {
				t.Errorf("login POST method = %q, want %q", body.Method, "mobile-id")
			}
			if body.Phone != phone {
				t.Errorf("the phone number in the POST body differs from the one typed")
			}
			if body.IDCode != idCode {
				t.Errorf("the personal code in the POST body differs from the one typed")
			}
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			loginEvents(w,
				`{"attempt_id":"attempt-1","method":"mobile-id","state":"pending","control_code":"`+control+`"}`,
				`{"attempt_id":"attempt-1","method":"mobile-id","state":"verifying","control_code":"`+control+`"}`,
				`{"attempt_id":"attempt-1","method":"mobile-id","state":"done"}`,
			)
		default:
			http.NotFound(w, r)
		}
	}))

	var stdout, stderr bytes.Buffer
	code := loginCommand(context.Background(),
		[]string{"-state-dir", dir, "-mobile-id", "health"},
		strings.NewReader(phone+"\n"+idCode+"\n"), &stdout, &stderr, true)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	const wantOut = "Check that your phone shows " + control + ", then enter PIN1.\nLogged in to health.\n"
	if stdout.String() != wantOut {
		t.Errorf("stdout = %q, want %q", stdout.String(), wantOut)
	}
	const wantErr = "Phone (+372…): Personal code: "
	if stderr.String() != wantErr {
		t.Errorf("stderr = %q, want %q", stderr.String(), wantErr)
	}
	if strings.Contains(stdout.String(), idCode) || strings.Contains(stderr.String(), idCode) {
		t.Errorf("the command printed the personal code")
	}
	if strings.Contains(stdout.String(), phone) || strings.Contains(stderr.String(), phone) {
		t.Errorf("the command printed the phone number")
	}
}

// TestLoginNoDaemon: without a control socket the command says the daemon is
// not running and exits 1.
func TestLoginNoDaemon(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := loginCommand(context.Background(),
		[]string{"-state-dir", dir, "health"},
		strings.NewReader(""), &stdout, &stderr, false)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout is not empty, want nothing on standard output")
	}
	want := "tara-brokerd: the daemon is not running (no control socket in " + dir + ")\n"
	if stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
	if _, err := os.Lstat(filepath.Join(dir, "control.sock")); !os.IsNotExist(err) {
		t.Errorf("the command created a control socket file")
	}
}

// loginBlockingStdin blocks every Read until stop is called, and signals the
// first Read attempt on started.
type loginBlockingStdin struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func newLoginBlockingStdin() *loginBlockingStdin {
	return &loginBlockingStdin{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
}

func (b *loginBlockingStdin) stop() {
	b.once.Do(func() { close(b.release) })
}

func (b *loginBlockingStdin) Read(p []byte) (int, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	<-b.release
	return 0, io.EOF
}

// TestLoginInterruptDuringPostAnswer: an interrupt while the POST answer is
// still arriving sends DELETE and exits 130.
func TestLoginInterruptDuringPostAnswer(t *testing.T) {
	postStarted := make(chan struct{})
	deleteCalled := make(chan struct{}, 1)
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"attempt_id":`)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(postStarted)
			<-r.Context().Done()
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/login/health":
			select {
			case deleteCalled <- struct{}{}:
			default:
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr bytes.Buffer
	resultCh := make(chan int, 1)
	go func() {
		resultCh <- loginCommand(ctx,
			[]string{"-state-dir", dir, "health"},
			strings.NewReader(""), &stdout, &stderr, true)
	}()
	<-postStarted
	// Let the POST answer's headers reach the command before the interrupt,
	// so the cancellation lands while its body is being read.
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case code := <-resultCh:
		if code != 130 {
			t.Fatalf("exit code = %d, want 130", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("login did not exit after the interrupt")
	}
	select {
	case <-deleteCalled:
	case <-time.After(time.Second):
		t.Errorf("no DELETE request reached the control socket after the interrupt")
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout is not empty, want nothing on standard output")
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr is not empty, want nothing on standard error")
	}
}

// TestLoginInterruptDuringPartialEvent: an interrupt that arrives with a
// partial event line sends DELETE and exits 130 instead of reporting a bad
// event.
func TestLoginInterruptDuringPartialEvent(t *testing.T) {
	partialSent := make(chan struct{})
	deleteCalled := make(chan struct{}, 1)
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"attempt_id":"attempt-1"`)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(partialSent)
			<-r.Context().Done()
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/login/health":
			select {
			case deleteCalled <- struct{}{}:
			default:
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr bytes.Buffer
	resultCh := make(chan int, 1)
	go func() {
		resultCh <- loginCommand(ctx,
			[]string{"-state-dir", dir, "health"},
			strings.NewReader(""), &stdout, &stderr, true)
	}()
	<-partialSent
	// Let the partial event line reach the command before the interrupt.
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case code := <-resultCh:
		if code != 130 {
			t.Fatalf("exit code = %d, want 130", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("login did not exit after the interrupt")
	}
	select {
	case <-deleteCalled:
	case <-time.After(time.Second):
		t.Errorf("no DELETE request reached the control socket after the interrupt")
	}
}

// TestLoginInterruptWhileAskingMobileID: an interrupt while either Mobile-ID
// input path is waiting for standard input exits 130 at once.
func TestLoginInterruptWhileAskingMobileID(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"terminal", []string{"-mobile-id", "health"}},
		{"json", []string{"-json", "-mobile-id", "health"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			deleteCalled := make(chan struct{}, 1)
			postCalled := make(chan struct{}, 1)
			dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
					select {
					case postCalled <- struct{}{}:
					default:
					}
					http.Error(w, "unexpected", http.StatusInternalServerError)
				case r.Method == http.MethodDelete && r.URL.Path == "/v1/login/health":
					select {
					case deleteCalled <- struct{}{}:
					default:
					}
					w.WriteHeader(http.StatusNoContent)
				default:
					http.NotFound(w, r)
				}
			}))

			stdin := newLoginBlockingStdin()
			defer stdin.stop()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var stdout, stderr bytes.Buffer
			resultCh := make(chan int, 1)
			args := append([]string{"-state-dir", dir}, c.args...)
			go func() {
				resultCh <- loginCommand(ctx, args, stdin, &stdout, &stderr, false)
			}()
			select {
			case <-stdin.started:
			case code := <-resultCh:
				t.Fatalf("login exited with code %d before reading standard input", code)
			}
			cancel()

			select {
			case code := <-resultCh:
				if code != 130 {
					t.Fatalf("exit code = %d, want 130", code)
				}
			case <-time.After(2 * time.Second):
				stdin.stop()
				<-resultCh
				t.Fatal("login stayed blocked on standard input after the interrupt")
			}
			select {
			case <-deleteCalled:
				t.Errorf("a DELETE request reached the control socket although the login had not started")
			default:
			}
			select {
			case <-postCalled:
				t.Errorf("a login POST was sent although the command was interrupted while reading standard input")
			default:
			}
		})
	}
}

// TestLoginJSONMobileIDDoesNotWaitForEOF: a complete Mobile-ID JSON object on
// standard input is enough; the command proceeds while standard input stays
// open.
func TestLoginJSONMobileIDDoesNotWaitForEOF(t *testing.T) {
	const input = `{"phone":"+3725000000","id_code":"60001019906"}`
	const doneLine = `{"attempt_id":"attempt-1","method":"mobile-id","state":"done"}`
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			loginEvents(w, doneLine)
		default:
			http.NotFound(w, r)
		}
	}))

	stdin, stdinWriter := io.Pipe()
	defer stdinWriter.Close()
	go func() {
		_, _ = io.WriteString(stdinWriter, input)
	}()
	var stdout, stderr bytes.Buffer
	resultCh := make(chan int, 1)
	go func() {
		resultCh <- loginCommand(context.Background(),
			[]string{"-state-dir", dir, "-json", "-mobile-id", "health"},
			stdin, &stdout, &stderr, false)
	}()

	select {
	case code := <-resultCh:
		if code != 0 {
			t.Fatalf("exit code = %d, want 0", code)
		}
	case <-time.After(time.Second):
		_ = stdinWriter.Close()
		<-resultCh
		t.Fatal("login waited for the end of standard input after a complete Mobile-ID JSON object")
	}
	if stdout.String() != doneLine+"\n" {
		t.Errorf("stdout does not hold exactly the done event line")
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr is not empty, want nothing on standard error")
	}
}

// TestLoginInterruptCancels: an interrupt while the events stream is open
// sends DELETE and exits 130.
func TestLoginInterruptCancels(t *testing.T) {
	streamOpen := make(chan struct{})
	deleteCalled := make(chan struct{}, 1)
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"attempt_id":"attempt-1","method":"smartid-qr","state":"pending"}`+"\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(streamOpen)
			<-r.Context().Done()
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/login/health":
			select {
			case deleteCalled <- struct{}{}:
			default:
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr bytes.Buffer
	resultCh := make(chan int, 1)
	go func() {
		resultCh <- loginCommand(ctx,
			[]string{"-state-dir", dir, "health"},
			strings.NewReader(""), &stdout, &stderr, true)
	}()

	select {
	case <-streamOpen:
		cancel()
	case code := <-resultCh:
		t.Fatalf("login exited with code %d before the event stream was open", code)
	}

	select {
	case code := <-resultCh:
		if code != 130 {
			t.Fatalf("exit code = %d, want 130", code)
		}
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("login did not exit after the interrupt")
	}

	select {
	case <-deleteCalled:
	case <-time.After(time.Second):
		t.Errorf("no DELETE request reached the control socket after the interrupt")
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout is not empty, want nothing on standard output")
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr is not empty, want nothing on standard error")
	}
}

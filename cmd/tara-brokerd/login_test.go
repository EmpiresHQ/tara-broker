package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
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

// loginServicesAnswer writes one GET /v1/services answer.
func loginServicesAnswer(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, body)
}

// loginObservedWriter is a concurrency-safe buffer that signals when the
// expected terminal prompt has been written.
type loginObservedWriter struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	want string
	seen chan struct{}
	once sync.Once
}

func newLoginObservedWriter(want string) *loginObservedWriter {
	return &loginObservedWriter{want: want, seen: make(chan struct{})}
}

func (w *loginObservedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	n, err := w.buf.Write(p)
	hit := strings.Contains(w.buf.String(), w.want)
	w.mu.Unlock()
	if hit {
		w.once.Do(func() { close(w.seen) })
	}
	return n, err
}

func (w *loginObservedWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// loginOfferFixtures are the effective offers the CLI tests resolve against.
const (
	loginQRCodeServices = `[{"service":"health","title":"Terviseportaal","state":"not_connected","offers":[{"binding":"govsso","provider":"govsso","method":"smartid-qr","input":"none","surface":"qr-link"},{"binding":"native","provider":"direct","method":"smartid-code","input":"personal-code","surface":"compare","stored_push":true},{"binding":"govsso","provider":"govsso","method":"mobile-id","input":"phone-and-code","surface":"compare","stored_push":true}]}]`
	loginTARAServices   = `[{"service":"health","title":"Terviseportaal","state":"not_connected","offers":[{"binding":"govsso","provider":"govsso","method":"smartid-qr","input":"none","surface":"qr-link"},{"binding":"govsso","provider":"govsso","method":"mobile-id","input":"phone-and-code","surface":"compare","stored_push":true}]}]`
	loginQRPNGServices  = `[{"service":"health","title":"Terviseportaal","state":"not_connected","offers":[{"binding":"native","provider":"direct","method":"smartid-qr","input":"none","surface":"qr-png"}]}]`
	loginMobileServices = `[{"service":"health","title":"Terviseportaal","state":"not_connected","offers":[{"binding":"govsso","provider":"govsso","method":"mobile-id","input":"phone-and-code","surface":"compare","stored_push":true}]}]`
	loginNoQRServices   = `[{"service":"health","title":"Terviseportaal","state":"not_connected","offers":[{"binding":"native","provider":"direct","method":"smartid-code","input":"personal-code","surface":"compare","stored_push":true}]}]`
)

// requireSelectorBody checks that a login POST body carries only the chosen
// method and binding, and never the removed raw contact fields or any value.
func requireSelectorBody(t *testing.T, r *http.Request, wantMethod, wantBinding string) {
	t.Helper()
	var raw map[string]any
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		t.Errorf("the login POST body is not a JSON object")
		return
	}
	for _, key := range []string{"phone", "id_code"} {
		if _, present := raw[key]; present {
			t.Errorf("the login POST body carries the removed raw field %q", key)
		}
	}
	wantKeys := 1
	if wantBinding != "" {
		wantKeys = 2
	}
	if len(raw) != wantKeys {
		t.Errorf("the login POST body carries %d keys, want %d selector keys", len(raw), wantKeys)
	}
	if got, _ := raw["method"].(string); got != wantMethod {
		t.Errorf("login POST method = %q, want %q", got, wantMethod)
	}
	if wantBinding != "" {
		if got, _ := raw["binding"].(string); got != wantBinding {
			t.Errorf("login POST binding = %q, want %q", got, wantBinding)
		}
	}
}

// requireAttemptQuery checks that an events or DELETE request is scoped to one
// exact attempt id.
func requireAttemptQuery(t *testing.T, r *http.Request, want string) {
	t.Helper()
	query := r.URL.Query()
	if got := query.Get("attempt_id"); got != want {
		t.Errorf("attempt_id query = %q, want %q", got, want)
	}
	if len(query) != 1 || len(query["attempt_id"]) != 1 {
		t.Errorf("the control request has %d query fields, want only one attempt_id", len(query))
	}
}

// TestCLIClassicIDOnly covers E19-T8: a classic Smart-ID login sends only the
// selector (method and binding), never a personal code or phone on stdin or in
// the POST body, and prints each comparison code once per change.
func TestCLIClassicIDOnly(t *testing.T) {
	const (
		controlA = "1234"
		controlB = "5678"
	)
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, loginQRCodeServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			requireSelectorBody(t, r, "smartid-code", "native")
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			requireAttemptQuery(t, r, "attempt-1")
			loginEvents(w,
				`{"attempt_id":"attempt-1","method":"smartid-code","surface":"compare","state":"pending","control_code":"`+controlA+`"}`,
				`{"attempt_id":"attempt-1","method":"smartid-code","surface":"compare","state":"verifying","control_code":"`+controlA+`"}`,
				`{"attempt_id":"attempt-1","method":"smartid-code","surface":"compare","state":"pending","control_code":"`+controlB+`"}`,
				`{"attempt_id":"attempt-1","method":"smartid-code","surface":"compare","state":"done"}`,
			)
		default:
			http.NotFound(w, r)
		}
	}))

	stdin := strings.NewReader("60001019906\n+37250000000\n")
	before := stdin.Len()
	var stdout, stderr bytes.Buffer
	code := loginCommand(context.Background(),
		[]string{"-state-dir", dir, "-method", "smartid-code", "-binding", "native", "health"},
		stdin, &stdout, &stderr, true)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if stdin.Len() != before {
		t.Errorf("the command read from standard input, want it never to ask for contact values")
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr is not empty, want nothing on standard error")
	}
	want := "Check that your phone shows " + controlA + ", then enter PIN1.\n" +
		loginClearScreen +
		"Check that your phone shows " + controlB + ", then enter PIN1.\n" +
		loginClearScreen +
		"Logged in to health.\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	if got := strings.Count(stdout.String(), loginClearScreen); got != 2 {
		t.Errorf("the screen is cleared %d times, want 2 (code change and finish)", got)
	}
	if strings.Contains(stdout.String(), "60001019906") || strings.Contains(stderr.String(), "60001019906") {
		t.Errorf("the command printed the personal code")
	}
}

// TestCLIRejectsTARAClassic covers E19-T8: classic Smart-ID is refused before
// any login POST when the service's effective offers do not include it.
func TestCLIRejectsTARAClassic(t *testing.T) {
	servicesSeen := make(chan struct{}, 1)
	posts := make(chan struct{}, 1)
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			select {
			case servicesSeen <- struct{}{}:
			default:
			}
			loginServicesAnswer(w, loginTARAServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			select {
			case posts <- struct{}{}:
			default:
			}
			http.Error(w, "unexpected login POST", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))

	var stdout, stderr bytes.Buffer
	code := loginCommand(context.Background(),
		[]string{"-state-dir", dir, "-method", "smartid-code", "-binding", "govsso", "health"},
		strings.NewReader(""), &stdout, &stderr, true)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout is not empty, want nothing on standard output")
	}
	const want = "tara-brokerd: login method is not offered\n"
	if stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
	select {
	case <-servicesSeen:
	case <-time.After(fakeportal.WaitLimit):
		t.Errorf("the command did not read GET /v1/services before refusing")
	}
	select {
	case <-posts:
		t.Errorf("a login POST was sent for an unsupported method")
	default:
	}
}

// TestCLIDefaultQRRequiresOffer covers E19-T8: without -method the command
// defaults to QR only when a QR offer is available.
func TestCLIDefaultQRRequiresOffer(t *testing.T) {
	posts := make(chan struct{}, 1)
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, loginNoQRServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			select {
			case posts <- struct{}{}:
			default:
			}
			http.Error(w, "unexpected login POST", http.StatusInternalServerError)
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
	const want = "tara-brokerd: no QR login is available; choose -method\n"
	if stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
	select {
	case <-posts:
		t.Errorf("a login POST was sent for the missing QR offer")
	default:
	}
}

// testLoginPNGBase64 encodes a synthetic opaque image as standard Base64 PNG.
func testLoginPNGBase64(t *testing.T, img image.Image) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encoding the synthetic PNG: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// TestTerminalPNG covers E19-T8: a qr-png provider frame is rendered from its
// actual PNG pixels on change, a repeated frame is not redrawn, and stale
// pictures are cleared on replacement and terminal events.
func TestTerminalPNG(t *testing.T) {
	frameA := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	frameA.SetNRGBA(0, 0, color.NRGBA{R: 0, G: 0, B: 0, A: 255})
	frameA.SetNRGBA(1, 0, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	frameA.SetNRGBA(0, 1, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	frameA.SetNRGBA(1, 1, color.NRGBA{R: 0, G: 0, B: 0, A: 255})
	pngA := testLoginPNGBase64(t, frameA)

	frameB := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	frameB.SetNRGBA(0, 0, color.NRGBA{R: 255, G: 0, B: 0, A: 255})
	pngB := testLoginPNGBase64(t, frameB)

	const decoyLink = "https://tara.ria.ee/login/device?token=decoy-link-token"
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, loginQRPNGServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			requireSelectorBody(t, r, "smartid-qr", "native")
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			requireAttemptQuery(t, r, "attempt-1")
			loginEvents(w,
				`{"attempt_id":"attempt-1","method":"smartid-qr","surface":"qr-png","state":"pending","qr_png":"`+pngA+`","device_link":"`+decoyLink+`"}`,
				`{"attempt_id":"attempt-1","method":"smartid-qr","surface":"qr-png","state":"verifying","qr_png":"`+pngA+`","device_link":"`+decoyLink+`"}`,
				`{"attempt_id":"attempt-1","method":"smartid-qr","surface":"qr-png","state":"pending","qr_png":"`+pngB+`"}`,
				`{"attempt_id":"attempt-1","method":"smartid-qr","surface":"qr-png","state":"done"}`,
			)
		default:
			http.NotFound(w, r)
		}
	}))

	stdin := strings.NewReader("raw-stdin-must-not-be-read\n")
	before := stdin.Len()
	var stdout, stderr bytes.Buffer
	code := loginCommand(context.Background(),
		[]string{"-state-dir", dir, "health"},
		stdin, &stdout, &stderr, true)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if stdin.Len() != before {
		t.Errorf("the command read from standard input")
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr is not empty, want nothing on standard error")
	}
	out := stdout.String()
	if !strings.Contains(out, "▀") {
		t.Errorf("the terminal output does not draw the PNG pixels with half blocks")
	}
	if strings.Count(out, "\x1b[38;2;0;0;0m") != 1 || strings.Count(out, "\x1b[48;2;255;255;255m") != 1 {
		t.Errorf("the first PNG frame was not drawn exactly once from its dark and light pixels")
	}
	if strings.Count(out, "\x1b[38;2;255;0;0m") != 1 {
		t.Errorf("the second PNG frame was not drawn exactly once from its red pixel")
	}
	if got := strings.Count(out, "\x1b[H\x1b[2J"); got != 3 {
		t.Errorf("the screen is cleared %d times, want 3 (two frames and a terminal clear)", got)
	}
	if strings.Contains(out, pngA) || strings.Contains(out, pngB) {
		t.Errorf("terminal output carries raw PNG Base64")
	}
	if strings.Contains(out, decoyLink) || strings.Contains(out, "decoy-link-token") {
		t.Errorf("terminal output carries the device link")
	}
	if strings.Contains(out, loginQRText(t, decoyLink)) {
		t.Errorf("the CLI drew the link as a QR code instead of the provider's PNG frame")
	}
	if !strings.Contains(out, "Logged in to health.\n") {
		t.Errorf("terminal output is missing the logged-in line")
	}
}

// TestJSONEvents covers E19-T8: -json forwards every event line unchanged in
// order with all fields, without drawing or reading stdin, and keeps the exit
// code of the terminal state.
func TestJSONEvents(t *testing.T) {
	lines := []string{
		`{"attempt_id":"attempt-1","binding":"govsso","provider":"govsso","method":"mobile-id","state":"pending","surface":"compare","revision":1,"deadline":"2026-03-04T05:11:07Z","frame_until":"2026-03-04T05:07:07Z","control_code":"1234"}`,
		`{"attempt_id":"attempt-1","binding":"govsso","provider":"govsso","method":"mobile-id","state":"verifying","surface":"compare","revision":2,"deadline":"2026-03-04T05:11:07Z","control_code":"1234"}`,
		`{"attempt_id":"attempt-1","binding":"govsso","provider":"govsso","method":"mobile-id","state":"pending","surface":"compare","revision":3,"deadline":"2026-03-04T05:11:07Z","control_code":"5678"}`,
		`{"attempt_id":"attempt-1","binding":"govsso","provider":"govsso","method":"mobile-id","state":"failed","surface":"compare","revision":4,"deadline":"2026-03-04T05:11:07Z","code":"timeout","error":"the login timed out"}`,
	}
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, loginMobileServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			requireSelectorBody(t, r, "mobile-id", "govsso")
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			requireAttemptQuery(t, r, "attempt-1")
			loginEvents(w, lines...)
		default:
			http.NotFound(w, r)
		}
	}))

	stdin := strings.NewReader("raw-stdin-must-not-be-read\n")
	before := stdin.Len()
	var stdout, stderr bytes.Buffer
	code := loginCommand(context.Background(),
		[]string{"-state-dir", dir, "-json", "-mobile-id", "health"},
		stdin, &stdout, &stderr, false)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if stdin.Len() != before {
		t.Errorf("the command read from standard input")
	}
	want := strings.Join(lines, "\n") + "\n"
	if stdout.String() != want {
		t.Errorf("stdout does not hold the event lines unchanged and in order")
	}
	if stderr.String() != "tara-brokerd: the login timed out\n" {
		t.Errorf("stderr = %q, want the fixed failed-login error", stderr.String())
	}
}

// TestInterruptOldAttempt covers E19-T8: an interrupt cancels only the attempt
// id returned by the POST, never an unscoped current attempt.
func TestInterruptOldAttempt(t *testing.T) {
	streamOpen := make(chan struct{})
	deletes := make(chan *http.Request, 2)
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, loginQRCodeServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			requireSelectorBody(t, r, "smartid-qr", "govsso")
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			requireAttemptQuery(t, r, "attempt-1")
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"attempt_id":"attempt-1","method":"smartid-qr","state":"pending"}`+"\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(streamOpen)
			<-r.Context().Done()
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/login/health":
			deletes <- r.Clone(context.Background())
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
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("the event stream did not open")
	}

	select {
	case code := <-resultCh:
		if code != 130 {
			t.Fatalf("exit code = %d, want 130", code)
		}
	case <-time.After(fakeportal.WaitLimit):
		cancel()
		t.Fatal("login did not exit after the interrupt")
	}
	select {
	case req := <-deletes:
		if got := req.URL.Query().Get("attempt_id"); got != "attempt-1" {
			t.Errorf("DELETE attempt_id = %q, want %q", got, "attempt-1")
		}
		if req.URL.RawQuery != "attempt_id=attempt-1" {
			t.Errorf("DELETE query = %q, want only attempt_id=attempt-1", req.URL.RawQuery)
		}
	case <-time.After(fakeportal.WaitLimit):
		t.Errorf("no scoped DELETE request reached the control socket after the interrupt")
	}
	if len(deletes) != 0 {
		t.Errorf("the interrupt sent more than one DELETE request")
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout is not empty, want nothing on standard output")
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr is not empty, want nothing on standard error")
	}
}

// TestLoginMissingSetupPointsToDashboard covers E19-T8: a missing saved login
// detail is refused with the broker's message pointing at the dashboard.
func TestLoginMissingSetupPointsToDashboard(t *testing.T) {
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, loginMobileServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			requireSelectorBody(t, r, "mobile-id", "govsso")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":"a confirmed phone number is required"}`)
		default:
			http.NotFound(w, r)
		}
	}))

	var stdout, stderr bytes.Buffer
	code := loginCommand(context.Background(),
		[]string{"-state-dir", dir, "-mobile-id", "health"},
		strings.NewReader(""), &stdout, &stderr, false)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout is not empty, want nothing on standard output")
	}
	if !strings.Contains(stderr.String(), "a confirmed phone number is required") {
		t.Errorf("stderr does not include the broker's fixed setup refusal")
	}
	if !strings.Contains(strings.ToLower(stderr.String()), "dashboard") {
		t.Errorf("stderr does not point missing login details to the dashboard")
	}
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
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, loginQRCodeServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			requireSelectorBody(t, r, "smartid-qr", "govsso")
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			requireAttemptQuery(t, r, "attempt-1")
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
	if got := strings.Count(out, "\x1b[H\x1b[2J"); got != 3 {
		t.Errorf("the screen is cleared %d times, want 3 (two links and a terminal clear)", got)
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
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, loginQRCodeServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			requireSelectorBody(t, r, "smartid-qr", "govsso")
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			requireAttemptQuery(t, r, "attempt-1")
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

// TestLoginNoTerminalRefuses: without a terminal and without -json or a
// comparison method the command refuses before sending anything to the daemon.
func TestLoginNoTerminalRefuses(t *testing.T) {
	requests := make(chan string, 4)
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case requests <- r.Method + " " + r.URL.Path:
		default:
		}
		http.NotFound(w, r)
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
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, loginQRCodeServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			requireSelectorBody(t, r, "smartid-qr", "govsso")
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			requireAttemptQuery(t, r, "attempt-1")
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
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, loginQRCodeServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			requireSelectorBody(t, r, "smartid-qr", "govsso")
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			requireAttemptQuery(t, r, "attempt-1")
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
				case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
					loginServicesAnswer(w, loginQRCodeServices)
				case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
					requireSelectorBody(t, r, "smartid-qr", "govsso")
					loginAnswer(t, w, "attempt-1")
				case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
					requireAttemptQuery(t, r, "attempt-1")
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
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, loginQRCodeServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			requireSelectorBody(t, r, "smartid-qr", "govsso")
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			requireAttemptQuery(t, r, "attempt-1")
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

// TestLoginMobileIDNoInput: -mobile-id is an alias for -method mobile-id; it
// prints the comparison code once and never asks for or sends raw contact
// values.
func TestLoginMobileIDNoInput(t *testing.T) {
	const control = "1234"
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, loginMobileServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			requireSelectorBody(t, r, "mobile-id", "govsso")
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			requireAttemptQuery(t, r, "attempt-1")
			loginEvents(w,
				`{"attempt_id":"attempt-1","method":"mobile-id","state":"pending","control_code":"`+control+`"}`,
				`{"attempt_id":"attempt-1","method":"mobile-id","state":"verifying","control_code":"`+control+`"}`,
				`{"attempt_id":"attempt-1","method":"mobile-id","state":"done"}`,
			)
		default:
			http.NotFound(w, r)
		}
	}))

	stdin := strings.NewReader("+3725000000\n60001019906\n")
	before := stdin.Len()
	var stdout, stderr bytes.Buffer
	code := loginCommand(context.Background(),
		[]string{"-state-dir", dir, "-mobile-id", "health"},
		stdin, &stdout, &stderr, true)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if stdin.Len() != before {
		t.Errorf("the command read from standard input")
	}
	const wantOut = "Check that your phone shows " + control + ", then enter PIN1.\n" +
		loginClearScreen + "Logged in to health.\n"
	if stdout.String() != wantOut {
		t.Errorf("stdout = %q, want %q", stdout.String(), wantOut)
	}
	if got := strings.Count(stdout.String(), loginClearScreen); got != 1 {
		t.Errorf("the screen is cleared %d times, want 1 (finish)", got)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr is not empty, want nothing on standard error")
	}
	if strings.Contains(stdout.String(), "60001019906") || strings.Contains(stdout.String(), "+3725000000") {
		t.Errorf("the command printed a contact value")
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

// TestLoginInterruptDuringPostAnswer: an interrupt while the POST answer is
// still arriving exits 130 without sending an unscoped DELETE, because no
// attempt id was returned.
func TestLoginInterruptDuringPostAnswer(t *testing.T) {
	postStarted := make(chan struct{})
	deletes := make(chan string, 1)
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, loginQRCodeServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			requireSelectorBody(t, r, "smartid-qr", "govsso")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"attempt_id":`)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(postStarted)
			<-r.Context().Done()
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/login/health":
			deletes <- r.URL.RawQuery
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
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case code := <-resultCh:
		if code != 130 {
			t.Fatalf("exit code = %d, want 130", code)
		}
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("login did not exit after the interrupt")
	}
	select {
	case query := <-deletes:
		t.Errorf("a DELETE request reached the control socket without a returned attempt id: %q", query)
	default:
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout is not empty, want nothing on standard output")
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr is not empty, want nothing on standard error")
	}
}

// TestLoginInterruptDuringPartialEvent: an interrupt that arrives with a
// partial event line sends a scoped DELETE for the returned attempt and exits
// 130 instead of reporting a bad event.
func TestLoginInterruptDuringPartialEvent(t *testing.T) {
	partialSent := make(chan struct{})
	deletes := make(chan *http.Request, 1)
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, loginQRCodeServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			requireSelectorBody(t, r, "smartid-qr", "govsso")
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			requireAttemptQuery(t, r, "attempt-1")
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"attempt_id":"attempt-1"`)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(partialSent)
			<-r.Context().Done()
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/login/health":
			deletes <- r.Clone(context.Background())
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
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case code := <-resultCh:
		if code != 130 {
			t.Fatalf("exit code = %d, want 130", code)
		}
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("login did not exit after the interrupt")
	}
	select {
	case req := <-deletes:
		if req.URL.RawQuery != "attempt_id=attempt-1" {
			t.Errorf("DELETE query = %q, want attempt_id=attempt-1", req.URL.RawQuery)
		}
	case <-time.After(fakeportal.WaitLimit):
		t.Errorf("no scoped DELETE request reached the control socket after the interrupt")
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout is not empty, want nothing on standard output")
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr is not empty, want nothing on standard error")
	}
}

// TestLoginInterruptCancels: an interrupt while the events stream is open
// sends DELETE for the returned attempt id and exits 130.
func TestLoginInterruptCancels(t *testing.T) {
	streamOpen := make(chan struct{})
	deletes := make(chan *http.Request, 1)
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, loginQRCodeServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			requireSelectorBody(t, r, "smartid-qr", "govsso")
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			requireAttemptQuery(t, r, "attempt-1")
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"attempt_id":"attempt-1","method":"smartid-qr","state":"pending"}`+"\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(streamOpen)
			<-r.Context().Done()
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/login/health":
			deletes <- r.Clone(context.Background())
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
	case <-time.After(fakeportal.WaitLimit):
		cancel()
		t.Fatal("login did not exit after the interrupt")
	}

	select {
	case req := <-deletes:
		if req.URL.RawQuery != "attempt_id=attempt-1" {
			t.Errorf("DELETE query = %q, want attempt_id=attempt-1", req.URL.RawQuery)
		}
	case <-time.After(fakeportal.WaitLimit):
		t.Errorf("no scoped DELETE request reached the control socket after the interrupt")
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout is not empty, want nothing on standard output")
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr is not empty, want nothing on standard error")
	}
}

// TestInterruptClearsTerminalPrompt covers the rework finding: SIGINT clears
// the active terminal picture and scanning instruction before exiting.
func TestInterruptClearsTerminalPrompt(t *testing.T) {
	const link = "smart-id://test-interrupt-clear"
	streamOpen := make(chan struct{})
	deletes := make(chan *http.Request, 1)
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, loginQRCodeServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			requireSelectorBody(t, r, "smartid-qr", "govsso")
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			requireAttemptQuery(t, r, "attempt-1")
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"attempt_id":"attempt-1","method":"smartid-qr","state":"pending","device_link":"`+link+`"}`+"\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(streamOpen)
			<-r.Context().Done()
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/login/health":
			deletes <- r.Clone(context.Background())
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))

	out := newLoginObservedWriter(loginSmartIDHint)
	var stderr bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resultCh := make(chan int, 1)
	go func() {
		resultCh <- loginCommand(ctx,
			[]string{"-state-dir", dir, "health"},
			strings.NewReader(""), out, &stderr, true)
	}()
	select {
	case <-out.seen:
	case <-time.After(fakeportal.WaitLimit):
		cancel()
		t.Fatal("the QR prompt was never drawn before the interrupt")
	}
	cancel()
	select {
	case code := <-resultCh:
		if code != 130 {
			t.Fatalf("exit code = %d, want 130", code)
		}
	case <-time.After(fakeportal.WaitLimit):
		cancel()
		t.Fatal("login did not exit after the interrupt")
	}
	select {
	case req := <-deletes:
		if req.URL.RawQuery != "attempt_id=attempt-1" {
			t.Errorf("DELETE query = %q, want attempt_id=attempt-1", req.URL.RawQuery)
		}
	case <-time.After(fakeportal.WaitLimit):
		t.Errorf("no scoped DELETE request reached the control socket after the interrupt")
	}
	got := out.String()
	if !strings.Contains(got, loginSmartIDHint) {
		t.Errorf("the terminal output did not contain the active QR prompt")
	}
	if !strings.HasSuffix(got, loginClearScreen) {
		t.Errorf("interrupt left the active terminal picture and instruction visible")
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr is not empty, want nothing on standard error")
	}
}

// TestCLIWidgetHandoff covers E22-T3: a browser-required login prints one
// owner URL even when repeated snapshots carry the same message, never draws a
// fake QR code or widget comparison code, and leaves the URL for an explicit
// user action instead of opening a browser on the daemon host.
func TestCLIWidgetHandoff(t *testing.T) {
	const (
		browserURL     = "http://127.0.0.1:8788/live/ticket-SYNTHETIC-WIDGET-TICKET"
		widgetServices = `[{"service":"health","title":"Terviseportaal","state":"not_connected","offers":[{"binding":"dokobit","provider":"dokobit","method":"smartid-code","input":"widget","surface":"widget"}]}]`
	)
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, widgetServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			requireSelectorBody(t, r, "smartid-code", "dokobit")
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			requireAttemptQuery(t, r, "attempt-1")
			loginEvents(w,
				`{"attempt_id":"attempt-1","method":"smartid-code","surface":"widget","state":"pending","revision":1,"browser_required":true,"browser_url":"`+browserURL+`","control_code":"9999"}`,
				`{"attempt_id":"attempt-1","method":"smartid-code","surface":"widget","state":"verifying","revision":2,"browser_required":true,"browser_url":"`+browserURL+`"}`,
				`{"attempt_id":"attempt-1","method":"smartid-code","surface":"widget","state":"pending","revision":3,"browser_required":true,"browser_url":"`+browserURL+`","control_code":"8888"}`,
				`{"attempt_id":"attempt-1","method":"smartid-code","surface":"widget","state":"done","revision":4}`,
			)
		default:
			http.NotFound(w, r)
		}
	}))

	var stdout, stderr bytes.Buffer
	code := loginCommand(context.Background(),
		[]string{"-state-dir", dir, "-method", "smartid-code", "-binding", "dokobit", "health"},
		strings.NewReader(""), &stdout, &stderr, true)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr is not empty, want nothing on standard error")
	}
	out := stdout.String()
	if got := strings.Count(out, browserURL); got != 1 {
		t.Errorf("the CLI printed the browser URL %d times, want 1 despite repeated snapshots", got)
	}
	if !strings.Contains(out, "Open this URL in a browser") {
		t.Errorf("the terminal output does not tell the owner to open the URL in a browser")
	}
	if !strings.Contains(out, "Logged in to health.\n") {
		t.Errorf("the terminal output is missing the logged-in line")
	}
	for _, notWant := range []string{"▀", "Scan with the Smart-ID app", "Check that your phone shows", "9999", "8888"} {
		if strings.Contains(out, notWant) {
			t.Errorf("the widget output contains a fake QR or comparison prompt %q", notWant)
		}
	}
}

// TestCLIWidgetCardHandoff covers E22-T3 rework: an explicit id-card
// selection is allowed when the advertised offer is the browser widget card
// with no input, while a local card signing offer stays refused.
func TestCLIWidgetCardHandoff(t *testing.T) {
	const (
		browserURL   = "http://127.0.0.1:8788/live/ticket-SYNTHETIC-CARD-TICKET"
		cardServices = `[{"service":"health","title":"Terviseportaal","state":"not_connected","offers":[{"binding":"dokobit","provider":"dokobit","method":"id-card","input":"none","surface":"widget"}]}]`
	)
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, cardServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			requireSelectorBody(t, r, "id-card", "dokobit")
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			requireAttemptQuery(t, r, "attempt-1")
			loginEvents(w,
				`{"attempt_id":"attempt-1","method":"id-card","surface":"widget","state":"pending","revision":1,"browser_required":true,"browser_url":"`+browserURL+`"}`,
				`{"attempt_id":"attempt-1","method":"id-card","surface":"widget","state":"done","revision":2}`,
			)
		default:
			http.NotFound(w, r)
		}
	}))

	var stdout, stderr bytes.Buffer
	code := loginCommand(context.Background(),
		[]string{"-state-dir", dir, "-method", "id-card", "-binding", "dokobit", "health"},
		strings.NewReader(""), &stdout, &stderr, true)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if got := strings.Count(stdout.String(), browserURL); got != 1 {
		t.Errorf("the CLI printed the card browser URL %d times, want 1", got)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr is not empty, want nothing on standard error")
	}

	// A local signing offer (surface none) stays refused before any POST.
	posts := make(chan struct{}, 1)
	localDir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, `[{"service":"health","title":"Terviseportaal","state":"not_connected","offers":[{"binding":"local","provider":"direct","method":"id-card","input":"none","surface":"none"}]}]`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			select {
			case posts <- struct{}{}:
			default:
			}
			http.Error(w, "unexpected login POST", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	stdout.Reset()
	stderr.Reset()
	code = loginCommand(context.Background(),
		[]string{"-state-dir", localDir, "-method", "id-card", "-binding", "local", "health"},
		strings.NewReader(""), &stdout, &stderr, true)
	if code != 1 {
		t.Fatalf("local card signing exit code = %d, want 1", code)
	}
	if stdout.Len() != 0 {
		t.Errorf("local card signing printed on stdout, want nothing")
	}
	const wantErr = "tara-brokerd: login method is not supported\n"
	if stderr.String() != wantErr {
		t.Errorf("local card signing stderr = %q, want %q", stderr.String(), wantErr)
	}
	select {
	case <-posts:
		t.Error("a login POST was sent for a local card signing offer")
	default:
	}
}

// TestTruncatedStreamClearsTerminalPrompt covers the rework finding: an EOF
// without a terminal event clears the active terminal prompt before failing.
func TestTruncatedStreamClearsTerminalPrompt(t *testing.T) {
	const link = "smart-id://test-truncated-clear"
	dir := startLoginFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/services":
			loginServicesAnswer(w, loginQRCodeServices)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/login/health":
			requireSelectorBody(t, r, "smartid-qr", "govsso")
			loginAnswer(t, w, "attempt-1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/login/health/events":
			requireAttemptQuery(t, r, "attempt-1")
			loginEvents(w,
				`{"attempt_id":"attempt-1","method":"smartid-qr","state":"pending","device_link":"`+link+`"}`,
			)
		default:
			http.NotFound(w, r)
		}
	}))

	var combined bytes.Buffer
	code := loginCommand(context.Background(),
		[]string{"-state-dir", dir, "health"},
		strings.NewReader(""), &combined, &combined, true)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	got := combined.String()
	const wantErr = "tara-brokerd: the login did not finish\n"
	if !strings.Contains(got, loginSmartIDHint) {
		t.Errorf("the terminal output did not contain the active QR prompt")
	}
	clearAt := strings.LastIndex(got, loginClearScreen)
	promptAt := strings.LastIndex(got, loginSmartIDHint)
	errAt := strings.Index(got, wantErr)
	if clearAt < 0 {
		t.Errorf("a truncated stream left the active terminal picture and instruction visible")
	} else if promptAt < 0 || clearAt < promptAt {
		t.Errorf("the truncated stream did not clear after drawing the active prompt")
	} else if errAt < clearAt {
		t.Errorf("the unfinished-login error was written before the final clear instead of remaining visible")
	}
	if !strings.HasSuffix(got, wantErr) {
		t.Errorf("the terminal output does not end with the unfinished-login error after the final clear")
	}
}

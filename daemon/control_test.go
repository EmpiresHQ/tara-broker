package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// ctlFixedTime is the instant the control tests' fake clock reads.
var ctlFixedTime = time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

// The synthetic personal codes seeded into the registry by the control tests.
// They are never printed in a failure message.
const (
	ctlRegistryCodeOne = "60001019906"
	ctlRegistryCodeTwo = "51203011234"
)

// ctlSeedRegistry puts two synthetic known people in the store's registry,
// with no audit rows, so a test can check that no control answer carries them.
func ctlSeedRegistry(t *testing.T, st *store.Store) {
	t.Helper()
	for i, person := range []struct{ code, name string }{
		{ctlRegistryCodeOne, "Mari Tamm"},
		{ctlRegistryCodeTwo, "Jaan Tamm"},
	} {
		sess := store.Session{
			Service:     "health",
			UserAgent:   "control-test",
			ExpiresAt:   ctlFixedTime.Unix() + 3600,
			RefreshedAt: ctlFixedTime.Unix(),
			CreatedAt:   ctlFixedTime.Unix(),
			LoginPerson: true,
		}
		if err := st.SaveLogin(store.Principal{ID: person.code, Name: person.name}, sess); err != nil {
			t.Fatalf("seeding synthetic registry person %d: %v", i, err)
		}
	}
}

// ctlOpenStore opens a store on a fresh state directory for a handler test.
func ctlOpenStore(t *testing.T) *store.Store {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("creating the state directory: %v", err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open on the state directory: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("closing the store: %v", err)
		}
	})
	return st
}

// ctlHandler builds the control handler, failing when it is missing.
func ctlHandler(t *testing.T, b tara.Broker, st *store.Store, clock tara.Clock, logger *slog.Logger) http.Handler {
	t.Helper()
	h := newControl(b, st, clock, logger)
	if h == nil {
		t.Fatalf("newControl returned a nil handler")
	}
	return h
}

// ctlServe sends one request through h and returns the recorded answer.
func ctlServe(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// ctlUnixClient returns an HTTP client that reaches the server on sock.
func ctlUnixClient(sock string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}}
}

// ctlShortDir creates a temporary directory with a short path, so that unix
// socket paths built from it stay well below the platform's limit.
func ctlShortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ctl-")
	if err != nil {
		t.Fatalf("creating a short temporary directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// ctlStartUnixServer serves h on a unix socket in a temporary directory.
func ctlStartUnixServer(t *testing.T, h http.Handler) (string, *http.Client) {
	t.Helper()
	sock := filepath.Join(ctlShortDir(t), "control-test.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listening on a unix socket: %v", err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = os.Remove(sock)
	})
	return sock, ctlUnixClient(sock)
}

// ctlDo makes one request over the unix-socket client and reads the whole body.
func ctlDo(t *testing.T, client *http.Client, method, path, body string) (*http.Response, []byte) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, "http://control"+path, rd)
	if err != nil {
		t.Fatalf("building %s %s: %v", method, path, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s over the control socket: %v", method, path, err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading the body of %s %s: %v", method, path, err)
	}
	return resp, answer
}

// ctlNextLine waits for one line of the events stream, advancing clock when it
// is not nil so that the handler's poll fires.
func ctlNextLine(t *testing.T, clock *fakeportal.FakeClock, lines <-chan string, errc <-chan error) string {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		select {
		case line := <-lines:
			return line
		case err := <-errc:
			t.Fatalf("the events stream ended before the expected line: %v", err)
		case <-time.After(5 * time.Millisecond):
			if clock != nil {
				clock.Advance(250 * time.Millisecond)
			}
			if time.Now().After(deadline) {
				t.Fatal("no events line arrived within one second")
			}
		}
	}
}

// ctlLogCapture collects the daemon's log output for a test.
type ctlLogCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *ctlLogCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *ctlLogCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

// TestControlSocketMode: the control socket is created with mode 0600 and is
// removed when the daemon stops.
func TestControlSocketMode(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(ctlShortDir(t), "state")
	h := startRun(t, testConfig(dir), testDeps(p))
	h.waitReady(t)

	sock := filepath.Join(dir, "control.sock")
	fi, err := os.Lstat(sock)
	if err != nil {
		t.Fatalf("the control socket was not created: %v", err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		t.Errorf("the control socket path is not a socket")
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Errorf("the control socket mode is %04o, want 0600", got)
	}

	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
	if _, err := os.Lstat(sock); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the control socket still exists after shutdown")
	}
}

// TestControlStaleSocketReplaced: a socket file no process listens on is
// removed and replaced by a working socket.
func TestControlStaleSocketReplaced(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(ctlShortDir(t), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("creating the state directory: %v", err)
	}
	sock := filepath.Join(dir, "control.sock")

	addr, err := net.ResolveUnixAddr("unix", sock)
	if err != nil {
		t.Fatalf("resolving the socket address: %v", err)
	}
	stale, err := net.ListenUnix("unix", addr)
	if err != nil {
		t.Fatalf("creating the stale socket: %v", err)
	}
	stale.SetUnlinkOnClose(false)
	if err := stale.Close(); err != nil {
		t.Fatalf("closing the stale socket: %v", err)
	}
	if _, err := os.Lstat(sock); err != nil {
		t.Fatalf("the stale socket was not left behind: %v", err)
	}

	h := startRun(t, testConfig(dir), testDeps(p))
	h.waitReady(t)

	resp, body := ctlDo(t, ctlUnixClient(sock), http.MethodGet, "/v1/services", "")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /v1/services over the replaced socket = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	var svcs []map[string]any
	if err := json.Unmarshal(body, &svcs); err != nil {
		t.Fatalf("GET /v1/services did not answer a JSON array: %v", err)
	}

	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
	if _, err := os.Lstat(sock); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the control socket still exists after shutdown")
	}
}

// TestControlServices: GET /v1/services answers every service with its title,
// state, RFC 3339 expiry and last error, empty when the expiry is zero.
func TestControlServices(t *testing.T) {
	clock := fakeportal.NewFakeClock(ctlFixedTime)
	st := ctlOpenStore(t)
	b := taratest.NewFakeBroker(
		taratest.FakeService{Name: "health", Title: "Terviseportaal", State: tara.StateConnected},
		taratest.FakeService{Name: "fines", Title: "Trahvid", State: tara.StateNotConnected},
	)
	exp := time.Date(2026, 3, 4, 6, 6, 7, 0, time.UTC)
	b.SetStatus(tara.Status{
		Service: "health", Title: "Terviseportaal", State: tara.StateConnected,
		ExpiresAt: exp, LastError: tara.CodeUpstream,
	})
	b.SetStatus(tara.Status{
		Service: "fines", Title: "Trahvid", State: tara.StateNotConnected,
	})
	h := ctlHandler(t, b, st, clock, nil)

	rec := ctlServe(t, h, http.MethodGet, "/v1/services", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/services = %d, want %d", rec.Code, http.StatusOK)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want %q", ct, "application/json")
	}

	var got []struct {
		Service   string `json:"service"`
		Title     string `json:"title"`
		State     string `json:"state"`
		ExpiresAt string `json:"expires_at"`
		LastError string `json:"last_error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("GET /v1/services did not answer a JSON array: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("GET /v1/services returned %d services, want 2", len(got))
	}
	want := []struct {
		service, title, state, expires, lastError string
	}{
		{"health", "Terviseportaal", string(tara.StateConnected), "2026-03-04T06:06:07Z", "upstream_failure"},
		{"fines", "Trahvid", string(tara.StateNotConnected), "", ""},
	}
	for i, w := range want {
		g := got[i]
		if g.Service != w.service {
			t.Errorf("service %d is %q, want %q", i, g.Service, w.service)
		}
		if g.Title != w.title {
			t.Errorf("service %d title is %q, want %q", i, g.Title, w.title)
		}
		if g.State != w.state {
			t.Errorf("service %d state is %q, want %q", i, g.State, w.state)
		}
		if g.ExpiresAt != w.expires {
			t.Errorf("service %d expires_at is %q, want %q", i, g.ExpiresAt, w.expires)
		}
		if g.LastError != w.lastError {
			t.Errorf("service %d last_error is %q, want %q", i, g.LastError, w.lastError)
		}
	}
}

// TestControlNoRegistryFields: control answers in JSON and NDJSON carry no
// registry metadata even when the store knows people and the broker status
// names one of them.
func TestControlNoRegistryFields(t *testing.T) {
	clock := fakeportal.NewFakeClock(ctlFixedTime)
	st := ctlOpenStore(t)
	ctlSeedRegistry(t, st)
	b := taratest.NewFakeBroker(taratest.FakeService{
		Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected,
	})
	b.SetStatus(tara.Status{
		Service: "health", Title: "Terviseportaal", State: tara.StateNotConnected,
		Principal: &tara.Actor{ID: ctlRegistryCodeOne, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
	})
	h := ctlHandler(t, b, st, clock, nil)

	forbidden := []string{ctlRegistryCodeOne, ctlRegistryCodeTwo, "Mari Tamm", "Jaan Tamm", "person:"}
	checkClean := func(name, body string) {
		t.Helper()
		for _, raw := range forbidden {
			if strings.Contains(body, raw) {
				t.Errorf("%s carries registry metadata", name)
			}
		}
	}

	// JSON: the service list.
	rec := ctlServe(t, h, http.MethodGet, "/v1/services", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/services = %d, want %d", rec.Code, http.StatusOK)
	}
	var services []map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &services); err != nil {
		t.Fatalf("GET /v1/services did not answer JSON: %v", err)
	}
	if len(services) != 1 {
		t.Fatalf("GET /v1/services returned %d services, want 1", len(services))
	}
	allowedService := map[string]bool{
		"service": true, "title": true, "state": true, "expires_at": true, "last_error": true,
	}
	for key := range services[0] {
		if !allowedService[key] {
			t.Errorf("GET /v1/services includes an unexpected field %q", key)
		}
	}
	checkClean("GET /v1/services", rec.Body.String())

	// JSON: beginning a login.
	rec = ctlServe(t, h, http.MethodPost, "/v1/login/health", `{"method":"smartid-qr"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /v1/login/health = %d, want %d", rec.Code, http.StatusAccepted)
	}
	var begin map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &begin); err != nil {
		t.Fatalf("POST /v1/login/health did not answer JSON: %v", err)
	}
	if len(begin) != 1 {
		t.Errorf("POST /v1/login/health returned %d fields, want only attempt_id", len(begin))
	}
	if _, ok := begin["attempt_id"]; !ok {
		t.Error("POST /v1/login/health does not answer attempt_id")
	}
	checkClean("POST /v1/login/health", rec.Body.String())

	// NDJSON: the events stream.
	b.SetLogin("health", tara.LoginView{
		AttemptID: "attempt-1", Method: tara.LoginSmartIDQR, State: "done",
	})
	rec = ctlServe(t, h, http.MethodGet, "/v1/login/health/events", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/login/health/events = %d, want %d", rec.Code, http.StatusOK)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/x-ndjson" {
		t.Errorf("Content-Type = %q, want %q", ct, "application/x-ndjson")
	}
	rawEvents := rec.Body.String()
	if !strings.HasSuffix(rawEvents, "\n") || strings.Count(rawEvents, "\n") != 1 {
		t.Fatal("the events stream is not one NDJSON line")
	}
	var event map[string]json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimSuffix(rawEvents, "\n")), &event); err != nil {
		t.Fatalf("the events line is not JSON: %v", err)
	}
	allowedEvent := map[string]bool{
		"attempt_id": true, "method": true, "state": true,
		"device_link": true, "control_code": true, "error": true,
	}
	for key := range event {
		if !allowedEvent[key] {
			t.Errorf("the events line includes an unexpected field %q", key)
		}
	}
	if _, ok := event["state"]; !ok {
		t.Error("the events line has no state field")
	}
	checkClean("GET /v1/login/health/events", rawEvents)

	// The control login-begin audit row also names no identity.
	rows, err := st.AuditList(0, 10)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	foundBegin := false
	for _, row := range rows {
		if row.Kind == "admin" && row.Tool == "login-begin" {
			foundBegin = true
			if row.RequestedActor != "" || row.VerifiedActor != "" {
				t.Error("the control login-begin audit row names an actor")
			}
		}
	}
	if !foundBegin {
		t.Fatal("the control login-begin audit row is missing")
	}
}

// TestControlLoginBeginAudited: starting a Mobile-ID login answers 202 with the
// attempt id and writes exactly one audit row, holding nothing the owner typed.
func TestControlLoginBeginAudited(t *testing.T) {
	const phone = "+3725550000"
	const idCode = "PX9999"
	clock := fakeportal.NewFakeClock(ctlFixedTime)
	st := ctlOpenStore(t)
	b := taratest.NewFakeBroker(taratest.FakeService{
		Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected,
	})
	h := ctlHandler(t, b, st, clock, nil)

	body := `{"method":"mobile-id","phone":"` + phone + `","id_code":"` + idCode + `"}`
	rec := ctlServe(t, h, http.MethodPost, "/v1/login/health", body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /v1/login/health = %d, want %d", rec.Code, http.StatusAccepted)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want %q", ct, "application/json")
	}
	var answer struct {
		AttemptID string `json:"attempt_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatalf("POST /v1/login/health did not answer JSON: %v", err)
	}
	if answer.AttemptID != "attempt-1" {
		t.Errorf("attempt_id = %q, want %q", answer.AttemptID, "attempt-1")
	}

	begins := 0
	for _, c := range b.Calls() {
		if c.Method != "BeginLogin" || c.Service != "health" {
			continue
		}
		begins++
		if c.Login.Method != tara.LoginMobileID {
			t.Errorf("BeginLogin method differs from the one posted")
		}
		if c.Login.Phone != phone {
			t.Errorf("BeginLogin phone differs from the one posted")
		}
		if c.Login.IDCode != idCode {
			t.Errorf("BeginLogin identity code differs from the one posted")
		}
	}
	if begins != 1 {
		t.Errorf("BeginLogin was called %d times, want 1", begins)
	}

	rows, err := st.AuditList(0, 10)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("the audit holds %d rows after one login begin, want 1", len(rows))
	}
	row := rows[0]
	if row.At != ctlFixedTime.Unix() {
		t.Errorf("the audit row's time is %d, want %d", row.At, ctlFixedTime.Unix())
	}
	if row.Kind != "admin" {
		t.Errorf("the audit row's kind is %q, want %q", row.Kind, "admin")
	}
	if row.Agent != "admin" {
		t.Errorf("the audit row's agent is %q, want %q", row.Agent, "admin")
	}
	if row.Service != "health" {
		t.Errorf("the audit row's service is %q, want %q", row.Service, "health")
	}
	if row.Tool != "login-begin" {
		t.Errorf("the audit row's tool is %q, want %q", row.Tool, "login-begin")
	}
	if row.Outcome != "ok" {
		t.Errorf("the audit row's outcome is %q, want %q", row.Outcome, "ok")
	}
	if row.RequestedActor != "" || row.VerifiedActor != "" {
		t.Errorf("the audit row names an actor, want none")
	}
	fields := []struct {
		name, value string
	}{
		{"kind", row.Kind}, {"agent", row.Agent}, {"service", row.Service}, {"tool", row.Tool},
		{"requested_actor", row.RequestedActor}, {"verified_actor", row.VerifiedActor}, {"outcome", row.Outcome},
	}
	for _, f := range fields {
		if strings.Contains(f.value, phone) || strings.Contains(f.value, idCode) {
			t.Errorf("the audit row's %s column holds something the owner typed", f.name)
		}
	}
	if strings.Contains(rec.Body.String(), phone) || strings.Contains(rec.Body.String(), idCode) {
		t.Errorf("the login answer holds something the owner typed")
	}
}

// TestControlLoginUnknownService: an unknown or disabled service is a 404 and
// begins no login.
func TestControlLoginUnknownService(t *testing.T) {
	clock := fakeportal.NewFakeClock(ctlFixedTime)
	st := ctlOpenStore(t)
	b := taratest.NewFakeBroker(
		taratest.FakeService{Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected},
		taratest.FakeService{Name: "fines", Title: "Trahvid"},
	)
	h := ctlHandler(t, b, st, clock, nil)

	rec := ctlServe(t, h, http.MethodPost, "/v1/login/nosuch", `{"method":"smartid-qr"}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("POST /v1/login/nosuch = %d, want %d", rec.Code, http.StatusNotFound)
	}
	rec = ctlServe(t, h, http.MethodPost, "/v1/login/fines", `{"method":"smartid-qr"}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("POST /v1/login/fines for a disabled service = %d, want %d", rec.Code, http.StatusNotFound)
	}

	begins := 0
	for _, c := range b.Calls() {
		if c.Method == "BeginLogin" && c.Service == "nosuch" {
			begins++
		}
	}
	if begins != 0 {
		t.Errorf("BeginLogin was called %d times for an unknown service, want 0", begins)
	}
	if status, err := b.Status("fines"); err != nil {
		t.Fatalf("Status: %v", err)
	} else if status.State != tara.StateDisabled {
		t.Errorf("the disabled service's state is %q, want %q", status.State, tara.StateDisabled)
	}
}

// TestControlEventsStream: the first line is sent at once, one line is sent per
// change of the broker's login view, and the stream ends after done.
func TestControlEventsStream(t *testing.T) {
	clock := fakeportal.NewFakeClock(ctlFixedTime)
	st := ctlOpenStore(t)
	b := taratest.NewFakeBroker(taratest.FakeService{
		Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected,
	})
	b.SetLogin("health", tara.LoginView{
		AttemptID: "attempt-1", Method: tara.LoginSmartIDQR, State: "pending", DeviceLink: "A",
	})
	h := ctlHandler(t, b, st, clock, nil)
	_, client := ctlStartUnixServer(t, h)

	req, err := http.NewRequest(http.MethodGet, "http://control/v1/login/health/events", nil)
	if err != nil {
		t.Fatalf("building the events request: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /v1/login/health/events over the control socket: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/login/health/events = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/x-ndjson" {
		t.Errorf("Content-Type = %q, want %q", ct, "application/x-ndjson")
	}

	lines := make(chan string)
	errc := make(chan error, 1)
	go func() {
		reader := bufio.NewReader(resp.Body)
		for {
			line, err := reader.ReadString('\n')
			if line != "" {
				lines <- strings.TrimSuffix(line, "\n")
			}
			if err != nil {
				errc <- err
				return
			}
		}
	}()

	type event struct {
		AttemptID   string `json:"attempt_id"`
		Method      string `json:"method"`
		State       string `json:"state"`
		DeviceLink  string `json:"device_link"`
		ControlCode string `json:"control_code"`
		Error       string `json:"error"`
	}
	decode := func(line string) (event, map[string]json.RawMessage) {
		t.Helper()
		var ev event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("an events line is not JSON: %v", err)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			t.Fatalf("an events line is not a JSON object: %v", err)
		}
		return ev, raw
	}
	hasKey := func(raw map[string]json.RawMessage, key string) bool {
		_, ok := raw[key]
		return ok
	}

	// The first line arrives at once, before the clock moves at all.
	firstLine := ctlNextLine(t, nil, lines, errc)
	first, raw := decode(firstLine)
	if first.State != "pending" {
		t.Errorf("the first line's state is %q, want %q", first.State, "pending")
	}
	if first.AttemptID != "attempt-1" {
		t.Errorf("the first line's attempt_id is %q, want %q", first.AttemptID, "attempt-1")
	}
	if first.Method != string(tara.LoginSmartIDQR) {
		t.Errorf("the first line's method is %q, want %q", first.Method, string(tara.LoginSmartIDQR))
	}
	if first.DeviceLink != "A" {
		t.Errorf("the first line's device_link differs from the broker's first link")
	}
	if !hasKey(raw, "attempt_id") || !hasKey(raw, "method") || !hasKey(raw, "state") || !hasKey(raw, "device_link") {
		t.Errorf("the first line omits a field it has a value for")
	}
	if hasKey(raw, "control_code") || hasKey(raw, "error") {
		t.Errorf("the first line includes an empty field, want it omitted")
	}

	b.SetLogin("health", tara.LoginView{
		AttemptID: "attempt-1", Method: tara.LoginSmartIDQR, State: "pending", DeviceLink: "B",
	})
	second, raw := decode(ctlNextLine(t, clock, lines, errc))
	if second.State != "pending" {
		t.Errorf("the second line's state is %q, want %q", second.State, "pending")
	}
	if second.DeviceLink != "B" {
		t.Errorf("the second line's device_link differs from the broker's second link")
	}
	if hasKey(raw, "control_code") || hasKey(raw, "error") {
		t.Errorf("the second line includes an empty field, want it omitted")
	}

	b.SetLogin("health", tara.LoginView{
		AttemptID: "attempt-1", Method: tara.LoginSmartIDQR, State: "done",
		DeviceLink: "C", ControlCode: "4321",
	})
	third, raw := decode(ctlNextLine(t, clock, lines, errc))
	if third.State != "done" {
		t.Errorf("the third line's state is %q, want %q", third.State, "done")
	}
	if third.AttemptID != "attempt-1" {
		t.Errorf("the third line's attempt_id is %q, want %q", third.AttemptID, "attempt-1")
	}
	if third.DeviceLink != "" {
		t.Errorf("the third line carries a device_link, want none after done")
	}
	if third.ControlCode != "" {
		t.Errorf("the third line carries a control_code, want none after done")
	}
	if hasKey(raw, "device_link") || hasKey(raw, "control_code") || hasKey(raw, "error") {
		t.Errorf("the third line includes an empty field, want it omitted")
	}

	select {
	case err := <-errc:
		if !errors.Is(err, io.EOF) {
			t.Errorf("the events stream ended with %v, want EOF", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the events stream did not end after the done line")
	}
	select {
	case extra := <-lines:
		var ev event
		if err := json.Unmarshal([]byte(extra), &ev); err == nil {
			t.Errorf("the events stream sent an extra line with state %q after done", ev.State)
		} else {
			t.Errorf("the events stream sent an extra line after done")
		}
	default:
	}
}

// TestControlEventsNoAttempt: with no attempt the stream sends {"state":""} at
// once and ends.
func TestControlEventsNoAttempt(t *testing.T) {
	clock := fakeportal.NewFakeClock(ctlFixedTime)
	st := ctlOpenStore(t)
	b := taratest.NewFakeBroker(taratest.FakeService{
		Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected,
	})
	h := ctlHandler(t, b, st, clock, nil)

	rec := ctlServe(t, h, http.MethodGet, "/v1/login/health/events", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/login/health/events = %d, want %d", rec.Code, http.StatusOK)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/x-ndjson" {
		t.Errorf("Content-Type = %q, want %q", ct, "application/x-ndjson")
	}
	if got := rec.Body.String(); got != "{\"state\":\"\"}\n" {
		t.Errorf("GET /v1/login/health/events with no attempt = %q, want %q", got, "{\"state\":\"\"}\n")
	}
}

// TestControlCancel: DELETE cancels the attempt and answers 204 with no body.
func TestControlCancel(t *testing.T) {
	clock := fakeportal.NewFakeClock(ctlFixedTime)
	st := ctlOpenStore(t)
	b := taratest.NewFakeBroker(taratest.FakeService{
		Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected,
	})
	if _, err := b.BeginLogin("health", tara.LoginOptions{Method: tara.LoginSmartIDQR}); err != nil {
		t.Fatalf("BeginLogin on the fake broker: %v", err)
	}
	b.ResetCalls()
	h := ctlHandler(t, b, st, clock, nil)

	rec := ctlServe(t, h, http.MethodDelete, "/v1/login/health", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /v1/login/health = %d, want %d", rec.Code, http.StatusNoContent)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("DELETE /v1/login/health answered %d bytes, want none", rec.Body.Len())
	}
	view := b.Login("health")
	if view.State != "" || view.AttemptID != "" {
		t.Errorf("DELETE /v1/login/health left an attempt behind")
	}
	cancels := 0
	for _, c := range b.Calls() {
		if c.Method == "CancelLogin" && c.Service == "health" {
			cancels++
		}
	}
	if cancels != 1 {
		t.Errorf("CancelLogin was called %d times, want 1", cancels)
	}
}

// TestControlBodyTooLarge: a body over 4 KiB is refused as a bad request and
// begins no login.
func TestControlBodyTooLarge(t *testing.T) {
	clock := fakeportal.NewFakeClock(ctlFixedTime)
	st := ctlOpenStore(t)
	b := taratest.NewFakeBroker(taratest.FakeService{
		Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected,
	})
	h := ctlHandler(t, b, st, clock, nil)

	body := `{"method":"smartid-qr"` + strings.Repeat(" ", 5*1024) + `}`
	rec := ctlServe(t, h, http.MethodPost, "/v1/login/health", body)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("POST /v1/login/health with a body over 4 KiB = %d, want %d", rec.Code, http.StatusBadRequest)
	}
	for _, c := range b.Calls() {
		if c.Method == "BeginLogin" {
			t.Errorf("BeginLogin was called for a body over 4 KiB, want it refused")
		}
	}
	if rows, err := st.AuditList(0, 10); err != nil {
		t.Fatalf("AuditList: %v", err)
	} else if len(rows) != 0 {
		t.Errorf("the audit holds %d rows after a bad body, want 0", len(rows))
	}
}

// TestControlLongPathRunsWithout: when the socket path exceeds the platform's
// limit, the daemon logs a warning and runs without the control socket.
func TestControlLongPathRunsWithout(t *testing.T) {
	p := fakeportal.New(t)
	dir := t.TempDir()
	for len(filepath.Join(dir, "control.sock")) <= 112 {
		dir = filepath.Join(dir, strings.Repeat("x", 40))
	}
	sock := filepath.Join(dir, "control.sock")
	if len(sock) <= 108 {
		t.Fatalf("the test's socket path is %d bytes, want more than 108", len(sock))
	}

	logs := &ctlLogCapture{}
	d := testDeps(p)
	d.logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	h := startRun(t, testConfig(dir), d)
	h.waitReady(t)

	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Errorf("a control socket exists at a path too long for one")
	}
	out := logs.String()
	if !strings.Contains(out, "level=WARN") {
		t.Errorf("the daemon logged no WARN for the too long control socket path")
	}
	if !strings.Contains(out, "control socket") {
		t.Errorf("the daemon's warning does not mention the control socket")
	}

	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

// TestControlPathAtLimitRunsWithout: a socket path of exactly the platform's
// limit does not fit with the terminating NUL, so the daemon logs a warning
// and runs without the control socket.
func TestControlPathAtLimitRunsWithout(t *testing.T) {
	limit := controlSocketPathLimit()
	base := ctlShortDir(t)
	needDir := limit - len("/control.sock")
	fill := needDir - len(base) - 1
	if fill <= 0 || fill > 200 {
		t.Fatalf("the short temporary directory cannot be padded to the limit")
	}
	dir := filepath.Join(base, strings.Repeat("x", fill))
	if got := len(filepath.Join(dir, "control.sock")); got != limit {
		t.Fatalf("the test's socket path is %d bytes, want %d", got, limit)
	}

	p := fakeportal.New(t)
	logs := &ctlLogCapture{}
	d := testDeps(p)
	d.logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	h := startRun(t, testConfig(dir), d)
	h.waitReady(t)

	if _, err := os.Lstat(filepath.Join(dir, "control.sock")); !os.IsNotExist(err) {
		t.Errorf("a control socket exists at a path of exactly the platform limit")
	}
	out := logs.String()
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "control socket") {
		t.Errorf("the daemon logged no WARN about the control socket path")
	}
	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

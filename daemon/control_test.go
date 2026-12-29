package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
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

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/internal/liveqr"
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

// The synthetic owner contact the socket tests save. Neither value is ever
// printed in a failure message.
const (
	ctlContactCode  = "39001020000"
	ctlContactPhone = "+37250000011"
)

// ctlSeedAdmin creates the admin row an owner contact write requires.
func ctlSeedAdmin(t *testing.T, st *store.Store, at time.Time) {
	t.Helper()
	if err := st.SetAdminHash("test-admin-hash", at.Unix(), nil); err != nil {
		t.Fatalf("seeding the admin hash: %v", err)
	}
}

// ctlSaveContact stores one synthetic owner contact and fails the test without
// printing either value.
func ctlSaveContact(t *testing.T, st *store.Store, at time.Time, code, phone string) {
	t.Helper()
	c, err := st.OwnerContact()
	if err != nil {
		t.Fatalf("reading the owner contact: %v", err)
	}
	c.Mode = "selected"
	c.PersonID = 0
	c.IDCode = code
	c.Phone = phone
	if err := st.SaveOwnerContact(c, at.Unix()); err != nil {
		t.Fatalf("saving the synthetic owner contact: %v", err)
	}
}

// ctlOfferJSON is the wire shape of one effective offer in GET /v1/services.
type ctlOfferJSON struct {
	Binding    string `json:"binding"`
	Provider   string `json:"provider"`
	Method     string `json:"method"`
	Input      string `json:"input"`
	Surface    string `json:"surface"`
	StoredPush bool   `json:"stored_push"`
}

// ctlSelectorBroker is a fake broker whose BeginLogin accepts the selector the
// control socket sends, records the options it received and publishes a view.
type ctlSelectorBroker struct {
	*taratest.FakeBroker
	mu     sync.Mutex
	logins []tara.LoginOptions
}

func newCtlSelectorBroker(t *testing.T, service string) *ctlSelectorBroker {
	t.Helper()
	return &ctlSelectorBroker{FakeBroker: taratest.NewFakeBroker(taratest.FakeService{
		Name: service, Title: "Terviseportaal", State: tara.StateNotConnected,
	})}
}

func (b *ctlSelectorBroker) BeginLogin(service string, opt tara.LoginOptions) (string, error) {
	b.mu.Lock()
	b.logins = append(b.logins, opt)
	b.mu.Unlock()
	const id = "attempt-1"
	b.SetLogin(service, tara.LoginView{
		AttemptID: id,
		Binding:   opt.Binding,
		Provider:  "ctl",
		Method:    opt.Method,
		State:     "pending",
		Surface:   authn.SurfaceCompare,
		Revision:  1,
	})
	return id, nil
}

func (b *ctlSelectorBroker) loginCalls() []tara.LoginOptions {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]tara.LoginOptions(nil), b.logins...)
}

// ctlClassicService is a bare service for the real core the socket classic
// test drives; it makes no portal request.
type ctlClassicService struct{}

func (ctlClassicService) Name() string               { return "classic" }
func (ctlClassicService) Title() string              { return "Classic portal" }
func (ctlClassicService) Origin() string             { return "https://classic.test" }
func (ctlClassicService) Endpoints() []tara.Endpoint { return nil }
func (ctlClassicService) CompleteLogin(context.Context, tara.Client) (tara.Actor, time.Time, error) {
	return tara.Actor{}, time.Time{}, errors.New("the classic test never completes a login")
}
func (ctlClassicService) Liveness(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, tara.ErrExpired
}
func (ctlClassicService) Refresh(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, tara.ErrExpired
}

// ctlClassicProvider offers stored classic and Mobile-ID pushes and reports the
// inputs the core resolved from the store.
type ctlClassicProvider struct {
	inputs chan authn.Input
}

func (*ctlClassicProvider) ID() string { return "ctl-provider" }
func (*ctlClassicProvider) Offers() []authn.Offer {
	return []authn.Offer{
		{
			Binding: "native", Provider: "ctl-provider", Method: authn.MethodSmartIDCode,
			Input: authn.InputPersonalCode, Surface: authn.SurfaceCompare, StoredPush: true,
		},
		{
			Binding: "native", Provider: "ctl-provider", Method: authn.MethodMobileID,
			Input: authn.InputPhoneAndCode, Surface: authn.SurfaceCompare, StoredPush: true,
		},
	}
}
func (p *ctlClassicProvider) Run(ctx context.Context, rt authn.Runtime, _ authn.Offer, _ authn.Start) (authn.Proof, error) {
	if in, err := rt.Inputs(ctx); err == nil {
		select {
		case p.inputs <- in:
		default:
		}
	}
	<-ctx.Done()
	return authn.Proof{}, ctx.Err()
}

// ctlClassicCore builds a started core over the classic test service with the
// saved owner push offers.
func ctlClassicCore(t *testing.T, st *store.Store, clock tara.Clock, logger *slog.Logger) (*tara.Core, *ctlClassicProvider) {
	t.Helper()
	prov := &ctlClassicProvider{inputs: make(chan authn.Input, 2)}
	binding := authn.Binding{
		Key:      "native",
		Provider: prov,
		Allowed:  []authn.Method{authn.MethodSmartIDCode, authn.MethodMobileID},
		Prepare: func(context.Context, authn.PortalIO, authn.Offer) (authn.Start, error) {
			return authn.Start{}, nil
		},
		Finalize: func(context.Context, authn.PortalIO, authn.Proof) error { return nil },
	}
	policy := tara.Policy{
		Login:   tara.LoginPlan{Bindings: []authn.Binding{binding}},
		Session: tara.SessionPolicy{Mode: tara.Passive},
	}
	c, err := tara.New(tara.Options{
		Policies: map[string]tara.Policy{"classic": policy},
		Store:    st,
		Services: []tara.Service{ctlClassicService{}},
		Clock:    clock,
		Logger:   logger,
	})
	if err != nil {
		t.Fatalf("tara.New for the classic socket test: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start for the classic socket test: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Enable("classic", "admin"); err != nil {
		t.Fatalf("enabling the classic test service: %v", err)
	}
	return c, prov
}

// ctlSeedRegistry puts two synthetic known people in the store's registry,
// with no audit rows, so a test can check that no control answer carries them.
func ctlSeedRegistry(t *testing.T, st *store.Store) {
	t.Helper()
	unlockDaemonStore(t, st)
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
	h := newControl(b, st, clock, nil, logger)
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

// ctlOpenEvents opens an NDJSON events stream over the unix-socket client and
// starts reading its lines.
func ctlOpenEvents(t *testing.T, client *http.Client, path string) (<-chan string, <-chan error) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://control"+path, nil)
	if err != nil {
		t.Fatalf("building the events request: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s over the control socket: %v", path, err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d, want %d", path, resp.StatusCode, http.StatusOK)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/x-ndjson" {
		t.Errorf("Content-Type = %q, want %q", ct, "application/x-ndjson")
	}
	// The line channel is unbuffered so the reader cannot publish its final
	// error before the caller has received every line written before it. A
	// buffered channel lets ctlNextLine race the queued final line against the
	// stream's EOF and fail intermittently.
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
	return lines, errc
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
		Offers: []authn.Offer{
			{
				Binding: "govsso", Provider: "govsso", Method: authn.MethodSmartIDQR,
				Input: authn.InputNone, Surface: authn.SurfaceQRLink,
			},
			{
				Binding: "govsso", Provider: "govsso", Method: authn.MethodMobileID,
				Input: authn.InputPhoneAndCode, Surface: authn.SurfaceCompare, StoredPush: true,
			},
		},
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
		Service   string         `json:"service"`
		Title     string         `json:"title"`
		State     string         `json:"state"`
		ExpiresAt string         `json:"expires_at"`
		LastError string         `json:"last_error"`
		Offers    []ctlOfferJSON `json:"offers"`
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
	wantOffers := []ctlOfferJSON{
		{
			Binding: "govsso", Provider: "govsso", Method: string(authn.MethodSmartIDQR),
			Input: string(authn.InputNone), Surface: string(authn.SurfaceQRLink),
		},
		{
			Binding: "govsso", Provider: "govsso", Method: string(authn.MethodMobileID),
			Input: string(authn.InputPhoneAndCode), Surface: string(authn.SurfaceCompare), StoredPush: true,
		},
	}
	if len(got[0].Offers) != len(wantOffers) {
		t.Fatalf("health carries %d offers, want %d", len(got[0].Offers), len(wantOffers))
	}
	for i, w := range wantOffers {
		if got[0].Offers[i] != w {
			t.Errorf("health offer %d differs from the effective offer", i)
		}
	}
	if len(got[1].Offers) != 0 {
		t.Errorf("fines carries %d offers, want none", len(got[1].Offers))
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
		Service: "health", Title: "Terviseportaal", State: tara.StateNotConnected, Reason: "expired",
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
		"service": true, "title": true, "state": true, "reason": true, "expires_at": true,
		"last_error": true, "offers": true,
	}
	if _, ok := services[0]["offers"]; !ok {
		t.Error("GET /v1/services does not include the effective offers")
	}
	if raw, ok := services[0]["reason"]; !ok {
		t.Error("GET /v1/services does not include the login reason")
	} else {
		var reason string
		if err := json.Unmarshal(raw, &reason); err != nil {
			t.Errorf("GET /v1/services reason is not a string: %v", err)
		} else if reason != "expired" {
			t.Errorf("GET /v1/services reason = %q, want %q", reason, "expired")
		}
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
		"attempt_id": true, "binding": true, "provider": true, "method": true,
		"state": true, "surface": true, "revision": true, "deadline": true,
		"frame_until": true, "device_link": true, "qr_png": true,
		"control_code": true, "code": true, "error": true,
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

// TestControlLoginBeginAudited: starting a stored push by selector answers 202
// with the attempt id and writes exactly one audit row, carrying no contact
// value.
func TestControlLoginBeginAudited(t *testing.T) {
	clock := fakeportal.NewFakeClock(ctlFixedTime)
	st := ctlOpenStore(t)
	b := newCtlSelectorBroker(t, "health")
	h := ctlHandler(t, b, st, clock, nil)

	rec := ctlServe(t, h, http.MethodPost, "/v1/login/health", `{"method":"mobile-id","binding":"govsso"}`)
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
	var rawAnswer map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &rawAnswer); err != nil {
		t.Fatalf("POST /v1/login/health did not answer JSON: %v", err)
	}
	if len(rawAnswer) != 1 {
		t.Errorf("POST /v1/login/health returned %d fields, want only attempt_id", len(rawAnswer))
	}

	calls := b.loginCalls()
	if len(calls) != 1 {
		t.Fatalf("BeginLogin was called %d times, want 1", len(calls))
	}
	opt := calls[0]
	if opt.Method != tara.LoginMobileID {
		t.Errorf("BeginLogin method = %q, want %q", opt.Method, tara.LoginMobileID)
	}
	if opt.Binding != "govsso" {
		t.Errorf("BeginLogin binding = %q, want %q", opt.Binding, "govsso")
	}
	if opt.Phone != "" || opt.IDCode != "" {
		t.Error("BeginLogin received contact values over the selector-only wire")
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

// TestControlCancel: DELETE with the attempt id cancels that attempt and
// answers 204 with no body.
func TestControlCancel(t *testing.T) {
	clock := fakeportal.NewFakeClock(ctlFixedTime)
	st := ctlOpenStore(t)
	b := taratest.NewFakeBroker(taratest.FakeService{
		Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected,
	})
	id, err := b.BeginLogin("health", tara.LoginOptions{Method: tara.LoginSmartIDQR})
	if err != nil {
		t.Fatalf("BeginLogin on the fake broker: %v", err)
	}
	b.ResetCalls()
	h := ctlHandler(t, b, st, clock, nil)

	rec := ctlServe(t, h, http.MethodDelete, "/v1/login/health?attempt_id="+id, "")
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
	cancels, legacy := 0, 0
	for _, c := range b.Calls() {
		if c.Method == "CancelAttempt" && c.Service == "health" {
			cancels++
			if c.AttemptID != id {
				t.Errorf("CancelAttempt got a different attempt id")
			}
		}
		if c.Method == "CancelLogin" && c.Service == "health" {
			legacy++
		}
	}
	if cancels != 1 {
		t.Errorf("CancelAttempt was called %d times, want 1", cancels)
	}
	if legacy != 0 {
		t.Error("DELETE called the legacy CancelLogin, want CancelAttempt only")
	}
}

// TestOldQRClient covers E19-T7: a legacy client reading the events without an
// attempt id still receives every old QR field, and its stream stays bound to
// the attempt it started with.
func TestOldQRClient(t *testing.T) {
	type oldEvent struct {
		AttemptID   string `json:"attempt_id"`
		Method      string `json:"method"`
		State       string `json:"state"`
		DeviceLink  string `json:"device_link"`
		ControlCode string `json:"control_code"`
		Error       string `json:"error"`
	}
	decodeOld := func(t *testing.T, line string) oldEvent {
		t.Helper()
		var ev oldEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("a legacy events line is not JSON")
		}
		return ev
	}

	t.Run("old fields", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(ctlFixedTime)
		st := ctlOpenStore(t)
		b := taratest.NewFakeBroker(taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected, Clock: clock,
		})
		b.SetLogin("health", tara.LoginView{
			AttemptID: "attempt-1", Method: tara.LoginSmartIDQR, State: "pending", DeviceLink: "LINK-A",
		})
		h := ctlHandler(t, b, st, clock, nil)
		_, client := ctlStartUnixServer(t, h)
		lines, errc := ctlOpenEvents(t, client, "/v1/login/health/events")

		first := decodeOld(t, ctlNextLine(t, nil, lines, errc))
		wantFirst := oldEvent{AttemptID: "attempt-1", Method: string(tara.LoginSmartIDQR), State: "pending", DeviceLink: "LINK-A"}
		if first != wantFirst {
			t.Fatal("the first legacy line did not carry the old QR fields exactly")
		}

		b.SetLogin("health", tara.LoginView{
			AttemptID: "attempt-1", Method: tara.LoginSmartIDQR, State: "pending", DeviceLink: "LINK-B",
		})
		second := decodeOld(t, ctlNextLine(t, clock, lines, errc))
		if second.AttemptID != "attempt-1" || second.DeviceLink != "LINK-B" || second.State != "pending" {
			t.Fatal("a new device link did not follow in the old QR fields")
		}

		b.SetLogin("health", tara.LoginView{
			AttemptID: "attempt-1", Method: tara.LoginSmartIDQR, State: "done",
			DeviceLink: "LINK-C", ControlCode: "4321",
		})
		third := decodeOld(t, ctlNextLine(t, clock, lines, errc))
		wantThird := oldEvent{AttemptID: "attempt-1", Method: string(tara.LoginSmartIDQR), State: "done"}
		if third != wantThird {
			t.Fatal("the done line carried old QR credentials or missed an old field")
		}
		select {
		case err := <-errc:
			if !errors.Is(err, io.EOF) {
				t.Errorf("the legacy events stream ended with %v, want EOF", err)
			}
		case <-time.After(time.Second):
			t.Error("the legacy events stream did not end after done")
		}
	})

	t.Run("bound to the first attempt", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(ctlFixedTime)
		st := ctlOpenStore(t)
		b := taratest.NewFakeBroker(taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected, Clock: clock,
		})
		b.SetLogin("health", tara.LoginView{
			AttemptID: "attempt-1", Method: tara.LoginSmartIDQR, State: "pending", DeviceLink: "LINK-A",
		})
		h := ctlHandler(t, b, st, clock, nil)
		_, client := ctlStartUnixServer(t, h)
		lines, errc := ctlOpenEvents(t, client, "/v1/login/health/events")

		first := decodeOld(t, ctlNextLine(t, nil, lines, errc))
		if first.AttemptID != "attempt-1" || first.DeviceLink != "LINK-A" {
			t.Fatal("the legacy stream did not start with the initial attempt")
		}

		b.SetLogin("health", tara.LoginView{
			AttemptID: "attempt-2", Method: tara.LoginSmartIDQR, State: "pending", DeviceLink: "LINK-REPLACEMENT",
		})
		nextRaw := ctlNextLine(t, clock, lines, errc)
		next := decodeOld(t, nextRaw)
		if next.State != "" || next.AttemptID != "" || next.DeviceLink != "" {
			t.Fatal("a legacy events stream carried a replacement attempt")
		}
		if strings.Contains(nextRaw, "attempt-2") || strings.Contains(nextRaw, "LINK-REPLACEMENT") {
			t.Fatal("a legacy events stream leaked the replacement attempt's credentials")
		}
		select {
		case err := <-errc:
			if !errors.Is(err, io.EOF) {
				t.Errorf("the bound legacy stream ended with %v, want EOF", err)
			}
		case <-time.After(time.Second):
			t.Error("the legacy stream did not end when its attempt was replaced")
		}
	})
}

// TestSocketClassic covers E19-T7: the socket sends only the method and binding
// selector, the core resolves the saved contact, incomplete setup is a fixed
// error, and no saved value appears on the wire, in the audit or in the logs.
func TestSocketClassic(t *testing.T) {
	clock := fakeportal.NewFakeClock(ctlFixedTime)
	st := ctlOpenStore(t)
	logs := &ctlLogCapture{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c, prov := ctlClassicCore(t, st, clock, logger)
	h := ctlHandler(t, c, st, clock, logger)

	errOf := func(t *testing.T, body []byte) string {
		t.Helper()
		var refused struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(body, &refused); err != nil {
			t.Fatalf("a refusal is not JSON: %v", err)
		}
		return refused.Error
	}

	rec := ctlServe(t, h, http.MethodPost, "/v1/login/classic", `{"method":"mobile-id","binding":"native"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("POST /v1/login/classic without saved details = %d, want %d", rec.Code, http.StatusConflict)
	}
	if got := errOf(t, rec.Body.Bytes()); got != "phone number and personal code are required" {
		t.Fatalf("the setup refusal = %q, want the fixed setup error", got)
	}
	refusalBody := rec.Body.String()
	if view := c.Login("classic"); view.AttemptID != "" || view.State != "" {
		t.Fatal("an incomplete setup started a login attempt")
	}

	ctlSeedAdmin(t, st, clock.Now())
	ctlSaveContact(t, st, clock.Now(), ctlContactCode, ctlContactPhone)

	rec = ctlServe(t, h, http.MethodPost, "/v1/login/classic", `{"binding":"native"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("POST /v1/login/classic with an ambiguous selector = %d, want %d", rec.Code, http.StatusConflict)
	}
	if got := errOf(t, rec.Body.Bytes()); got != "login selection is ambiguous" {
		t.Fatalf("the ambiguous selector refusal = %q, want the fixed selection error", got)
	}
	if view := c.Login("classic"); view.AttemptID != "" || view.State != "" {
		t.Fatal("an ambiguous selector started a login attempt")
	}

	rec = ctlServe(t, h, http.MethodPost, "/v1/login/classic", `{"method":"smartid-code","binding":"native"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /v1/login/classic with a classic selector = %d, want %d", rec.Code, http.StatusAccepted)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want %q", ct, "application/json")
	}
	loginBody := rec.Body.String()
	var answer struct {
		AttemptID string `json:"attempt_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatalf("the login answer is not JSON: %v", err)
	}
	if answer.AttemptID == "" {
		t.Fatal("POST /v1/login/classic returned an empty attempt id")
	}
	var rawAnswer map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &rawAnswer); err != nil {
		t.Fatalf("the login answer is not a JSON object: %v", err)
	}
	if len(rawAnswer) != 1 {
		t.Errorf("the login answer has %d fields, want only attempt_id", len(rawAnswer))
	}

	select {
	case in := <-prov.inputs:
		if in.IDCode != ctlContactCode {
			t.Fatal("the classic push did not receive the saved personal code")
		}
		if in.Phone != "" {
			t.Fatal("the classic push received a phone number")
		}
	case <-time.After(time.Second):
		t.Fatal("the classic attempt never asked for its stored inputs")
	}

	rec = ctlServe(t, h, http.MethodGet, "/v1/services", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/services = %d, want %d", rec.Code, http.StatusOK)
	}
	servicesBody := rec.Body.String()
	var services []struct {
		Service string         `json:"service"`
		Offers  []ctlOfferJSON `json:"offers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &services); err != nil {
		t.Fatalf("GET /v1/services did not answer JSON: %v", err)
	}
	if len(services) != 1 || services[0].Service != "classic" {
		t.Fatal("GET /v1/services did not answer the classic service alone")
	}
	wantOffers := []ctlOfferJSON{
		{
			Binding: "native", Provider: "ctl-provider", Method: string(authn.MethodSmartIDCode),
			Input: string(authn.InputPersonalCode), Surface: string(authn.SurfaceCompare), StoredPush: true,
		},
		{
			Binding: "native", Provider: "ctl-provider", Method: string(authn.MethodMobileID),
			Input: string(authn.InputPhoneAndCode), Surface: string(authn.SurfaceCompare), StoredPush: true,
		},
	}
	if len(services[0].Offers) != len(wantOffers) {
		t.Fatalf("GET /v1/services carries %d offers, want %d", len(services[0].Offers), len(wantOffers))
	}
	for i, want := range wantOffers {
		if services[0].Offers[i] != want {
			t.Errorf("offer %d differs from the effective offer", i)
		}
	}

	_, client := ctlStartUnixServer(t, h)
	lines, errc := ctlOpenEvents(t, client, "/v1/login/classic/events?attempt_id="+answer.AttemptID)
	line := ctlNextLine(t, clock, lines, errc)
	var event map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &event); err != nil {
		t.Fatalf("the events line is not JSON: %v", err)
	}
	allowed := map[string]bool{
		"attempt_id": true, "binding": true, "provider": true, "method": true,
		"state": true, "surface": true, "revision": true, "deadline": true,
		"frame_until": true, "device_link": true, "qr_png": true,
		"control_code": true, "code": true, "error": true,
	}
	for key := range event {
		if !allowed[key] {
			t.Errorf("the events line includes an unexpected field %q", key)
		}
	}
	stringField := func(t *testing.T, key string) string {
		t.Helper()
		val, ok := event[key]
		if !ok {
			t.Fatalf("the events line has no %s field", key)
		}
		var s string
		if err := json.Unmarshal(val, &s); err != nil {
			t.Fatalf("the events line's %s is not a string", key)
		}
		return s
	}
	wantFields := map[string]string{
		"attempt_id": answer.AttemptID,
		"binding":    "native",
		"provider":   "ctl-provider",
		"method":     string(tara.LoginSmartIDCode),
		"state":      "pending",
		"surface":    string(authn.SurfaceCompare),
	}
	for key, want := range wantFields {
		if got := stringField(t, key); got != want {
			t.Errorf("the events line's %s = %q, want %q", key, got, want)
		}
	}
	var revision uint64
	if raw, ok := event["revision"]; !ok {
		t.Error("the events line has no revision field")
	} else if err := json.Unmarshal(raw, &revision); err != nil {
		t.Fatalf("the events line's revision is not a number: %v", err)
	} else if revision != 1 {
		t.Errorf("the events line's revision = %d, want 1", revision)
	}
	if deadline := stringField(t, "deadline"); deadline == "" {
		t.Error("the events line carries no deadline")
	}
	for _, absent := range []string{"device_link", "qr_png", "control_code", "code", "error"} {
		if _, ok := event[absent]; ok {
			t.Errorf("the events line includes an empty %s field", absent)
		}
	}

	checkContact := func(label, text string) {
		t.Helper()
		if strings.Contains(text, ctlContactCode) || strings.Contains(text, ctlContactPhone) {
			t.Errorf("%s carries a saved contact value", label)
		}
	}
	checkContact("the setup refusal", refusalBody)
	checkContact("the login answer", loginBody)
	checkContact("GET /v1/services", servicesBody)
	checkContact("the events line", line)
	checkContact("the logs", logs.String())
	rows, err := st.AuditList(0, 50)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	beginOK := false
	for _, row := range rows {
		values := []string{row.Kind, row.Agent, row.Service, row.Tool, row.RequestedActor, row.VerifiedActor, row.Outcome}
		for _, value := range values {
			if strings.Contains(value, ctlContactCode) || strings.Contains(value, ctlContactPhone) {
				t.Error("an audit row carries a saved contact value")
			}
		}
		if row.Kind == "admin" && row.Agent == "admin" && row.Service == "classic" &&
			row.Tool == "login-begin" && row.Outcome == "ok" {
			beginOK = true
		}
	}
	if !beginOK {
		t.Error("the successful socket login wrote no login-begin audit row")
	}
}

// TestSocketMobileID covers the T6–T9 stored push rule in E19-T7: a saved
// personal code with no confirmed phone is a fixed phone-only setup refusal,
// and once the phone is confirmed the selector-only request supplies both.
func TestSocketMobileID(t *testing.T) {
	clock := fakeportal.NewFakeClock(ctlFixedTime)
	st := ctlOpenStore(t)
	logs := &ctlLogCapture{}
	logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c, prov := ctlClassicCore(t, st, clock, logger)
	h := ctlHandler(t, c, st, clock, logger)

	errOf := func(t *testing.T, body []byte) string {
		t.Helper()
		var refused struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(body, &refused); err != nil {
			t.Fatalf("a refusal is not JSON: %v", err)
		}
		return refused.Error
	}

	ctlSeedAdmin(t, st, clock.Now())
	ctlSaveContact(t, st, clock.Now(), ctlContactCode, "")
	rec := ctlServe(t, h, http.MethodPost, "/v1/login/classic", `{"method":"mobile-id","binding":"native"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("POST /v1/login/classic with a code but no phone = %d, want %d", rec.Code, http.StatusConflict)
	}
	if got := errOf(t, rec.Body.Bytes()); got != "a confirmed phone number is required" {
		t.Fatalf("the missing-phone refusal = %q, want the fixed phone-only setup error", got)
	}
	missingBody := rec.Body.String()
	if strings.Contains(missingBody, ctlContactCode) || strings.Contains(missingBody, ctlContactPhone) {
		t.Error("the missing-phone refusal carries a saved contact value")
	}
	if view := c.Login("classic"); view.AttemptID != "" || view.State != "" {
		t.Fatal("a missing confirmed phone started a login attempt")
	}
	select {
	case <-prov.inputs:
		t.Fatal("a missing confirmed phone sent stored inputs to the provider")
	default:
	}

	ctlSaveContact(t, st, clock.Now(), ctlContactCode, ctlContactPhone)
	rec = ctlServe(t, h, http.MethodPost, "/v1/login/classic", `{"method":"mobile-id","binding":"native"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /v1/login/classic with a confirmed phone = %d, want %d", rec.Code, http.StatusAccepted)
	}
	loginBody := rec.Body.String()
	if strings.Contains(loginBody, ctlContactCode) || strings.Contains(loginBody, ctlContactPhone) {
		t.Error("the Mobile-ID login answer carries a saved contact value")
	}
	var answer struct {
		AttemptID string `json:"attempt_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatalf("the Mobile-ID answer is not JSON: %v", err)
	}
	if answer.AttemptID == "" {
		t.Fatal("POST /v1/login/classic returned an empty attempt id")
	}
	select {
	case in := <-prov.inputs:
		if in.IDCode != ctlContactCode {
			t.Fatal("the Mobile-ID push did not receive the saved personal code")
		}
		if in.Phone != ctlContactPhone {
			t.Fatal("the Mobile-ID push did not receive the confirmed phone")
		}
	case <-time.After(time.Second):
		t.Fatal("the stored Mobile-ID attempt never asked for its inputs")
	}

	_, client := ctlStartUnixServer(t, h)
	lines, errc := ctlOpenEvents(t, client, "/v1/login/classic/events?attempt_id="+answer.AttemptID)
	line := ctlNextLine(t, clock, lines, errc)
	if strings.Contains(line, ctlContactCode) || strings.Contains(line, ctlContactPhone) {
		t.Error("the Mobile-ID events line carries a saved contact value")
	}
	if strings.Contains(logs.String(), ctlContactCode) || strings.Contains(logs.String(), ctlContactPhone) {
		t.Error("the logs carry a saved contact value")
	}
	var event map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &event); err != nil {
		t.Fatalf("the Mobile-ID events line is not JSON: %v", err)
	}
	if raw, ok := event["method"]; !ok {
		t.Error("the Mobile-ID event has no method field")
	} else {
		var method string
		if err := json.Unmarshal(raw, &method); err != nil || method != string(tara.LoginMobileID) {
			t.Errorf("the Mobile-ID event's method = %q, want %q", method, tara.LoginMobileID)
		}
	}
	if raw, ok := event["surface"]; !ok {
		t.Error("the Mobile-ID event has no surface field")
	} else {
		var surface string
		if err := json.Unmarshal(raw, &surface); err != nil || surface != string(authn.SurfaceCompare) {
			t.Errorf("the Mobile-ID event's surface = %q, want %q", surface, authn.SurfaceCompare)
		}
	}
	if _, ok := event["qr_png"]; ok {
		t.Error("the compare event carries a qr_png")
	}
}

// TestSocketRefusesRawInputs covers E19-T7: the removed phone and id_code
// fields are refused even when empty, before any login starts or is audited.
func TestSocketRefusesRawInputs(t *testing.T) {
	clock := fakeportal.NewFakeClock(ctlFixedTime)
	st := ctlOpenStore(t)
	b := taratest.NewFakeBroker(taratest.FakeService{
		Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected,
	})
	h := ctlHandler(t, b, st, clock, nil)

	bodies := []string{
		`{"method":"mobile-id","phone":"+37250000001","id_code":"60001019906"}`,
		`{"method":"mobile-id","phone":"","id_code":""}`,
		`{"method":"mobile-id","phone":"+37250000001"}`,
		`{"method":"mobile-id","id_code":"60001019906"}`,
		`{"method":"smartid-qr","phone":""}`,
		`{"method":"smartid-qr","id_code":""}`,
	}
	for i, body := range bodies {
		rec := ctlServe(t, h, http.MethodPost, "/v1/login/health", body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("raw input case %d = %d, want %d", i, rec.Code, http.StatusBadRequest)
		}
		var refused struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &refused); err != nil {
			t.Errorf("raw input case %d did not answer JSON", i)
		} else if refused.Error == "" {
			t.Errorf("raw input case %d answered no fixed error", i)
		}
		if strings.Contains(rec.Body.String(), "+37250000001") || strings.Contains(rec.Body.String(), "60001019906") {
			t.Errorf("raw input case %d echoed a contact value", i)
		}
	}
	for _, c := range b.Calls() {
		if c.Method == "BeginLogin" {
			t.Fatal("a raw input request reached BeginLogin")
		}
	}
	rows, err := st.AuditList(0, 10)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("the audit holds %d rows after raw input refusals, want 0", len(rows))
	}
}

// TestImageEvent covers E19-T7: the events stream carries a PNG frame with the
// new additive fields, and every line stays within the 256 KiB bound.
func TestImageEvent(t *testing.T) {
	const maxLine = 256 << 10
	decodeEvent := func(t *testing.T, line string) map[string]json.RawMessage {
		t.Helper()
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			t.Fatalf("an events line is not a JSON object: %v", err)
		}
		return raw
	}
	stringField := func(t *testing.T, raw map[string]json.RawMessage, key string) string {
		t.Helper()
		val, ok := raw[key]
		if !ok {
			t.Fatalf("the events line has no %s field", key)
		}
		var s string
		if err := json.Unmarshal(val, &s); err != nil {
			t.Fatalf("the events line's %s is not a string", key)
		}
		return s
	}

	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatalf("encoding the synthetic PNG: %v", err)
	}
	pngBase64 := base64.StdEncoding.EncodeToString(pngBuf.Bytes())

	t.Run("png frame", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(ctlFixedTime)
		st := ctlOpenStore(t)
		b := taratest.NewFakeBroker(taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected, Clock: clock,
		})
		deadline := ctlFixedTime.Add(5 * time.Minute)
		frameUntil := ctlFixedTime.Add(90 * time.Second)
		b.SetLogin("health", tara.LoginView{
			AttemptID:  "attempt-img",
			Binding:    "native",
			Provider:   "direct",
			Method:     tara.LoginSmartIDQR,
			State:      "pending",
			Surface:    authn.SurfaceQRPNG,
			Revision:   2,
			Deadline:   deadline,
			FrameUntil: frameUntil,
			QRPNG:      pngBase64,
		})
		h := ctlHandler(t, b, st, clock, nil)
		_, client := ctlStartUnixServer(t, h)
		lines, errc := ctlOpenEvents(t, client, "/v1/login/health/events?attempt_id=attempt-img")
		line := ctlNextLine(t, clock, lines, errc)
		if len(line)+1 > maxLine {
			t.Errorf("the image event line is %d bytes, want at most %d", len(line)+1, maxLine)
		}
		raw := decodeEvent(t, line)
		checks := map[string]string{
			"attempt_id":  "attempt-img",
			"binding":     "native",
			"provider":    "direct",
			"method":      string(tara.LoginSmartIDQR),
			"state":       "pending",
			"surface":     string(authn.SurfaceQRPNG),
			"deadline":    deadline.UTC().Format(time.RFC3339),
			"frame_until": frameUntil.UTC().Format(time.RFC3339),
		}
		for key, want := range checks {
			if got := stringField(t, raw, key); got != want {
				t.Errorf("the image event's %s = %q, want %q", key, got, want)
			}
		}
		gotPNG := stringField(t, raw, "qr_png")
		if gotPNG != pngBase64 {
			t.Error("the image event's qr_png is not the standard Base64 PNG fixture")
		}
		decoded, err := base64.StdEncoding.DecodeString(gotPNG)
		if err != nil {
			t.Error("the image event's qr_png is not standard Base64")
		} else if !bytes.HasPrefix(decoded, []byte("\x89PNG\r\n\x1a\n")) {
			t.Error("the image event's qr_png is not a PNG")
		}
		var rev uint64
		if rawRev, ok := raw["revision"]; !ok {
			t.Error("the image event has no revision field")
		} else if err := json.Unmarshal(rawRev, &rev); err != nil {
			t.Fatalf("the image event's revision is not a number: %v", err)
		} else if rev != 2 {
			t.Errorf("the image event's revision = %d, want 2", rev)
		}
		for _, absent := range []string{"device_link", "control_code", "code", "error"} {
			if _, ok := raw[absent]; ok {
				t.Errorf("the image event includes an empty %s field", absent)
			}
		}
	})

	t.Run("oversized frame stays bounded", func(t *testing.T) {
		clock := fakeportal.NewFakeClock(ctlFixedTime)
		st := ctlOpenStore(t)
		b := taratest.NewFakeBroker(taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected, Clock: clock,
		})
		b.SetLogin("health", tara.LoginView{
			AttemptID: "attempt-big",
			Binding:   "native",
			Method:    tara.LoginSmartIDQR,
			State:     "pending",
			Surface:   authn.SurfaceQRPNG,
			Revision:  1,
			QRPNG:     strings.Repeat("A", maxLine),
		})
		h := ctlHandler(t, b, st, clock, nil)
		_, client := ctlStartUnixServer(t, h)
		lines, errc := ctlOpenEvents(t, client, "/v1/login/health/events?attempt_id=attempt-big")
		line := ctlNextLine(t, clock, lines, errc)
		if len(line)+1 > maxLine {
			t.Errorf("an oversized prompt produced a %d byte line, want at most %d", len(line)+1, maxLine)
		}
		raw := decodeEvent(t, line)
		if _, ok := raw["qr_png"]; ok {
			t.Error("an oversized prompt payload was streamed instead of bounded")
		}
		if got := stringField(t, raw, "state"); got != "pending" {
			t.Errorf("the bounded event's state = %q, want %q", got, "pending")
		}
		if got := stringField(t, raw, "attempt_id"); got != "attempt-big" {
			t.Errorf("the bounded event's attempt_id = %q, want %q", got, "attempt-big")
		}
		if got := stringField(t, raw, "surface"); got != string(authn.SurfaceQRPNG) {
			t.Errorf("the bounded event's surface = %q, want %q", got, string(authn.SurfaceQRPNG))
		}
		if got := stringField(t, raw, "binding"); got != "native" {
			t.Errorf("the bounded event's binding = %q, want %q", got, "native")
		}
	})
}

// TestStaleDelete covers E19-T7: DELETE requires an attempt id and a stale id
// leaves a replacement attempt intact.
func TestStaleDelete(t *testing.T) {
	clock := fakeportal.NewFakeClock(ctlFixedTime)
	st := ctlOpenStore(t)
	b := taratest.NewFakeBroker(taratest.FakeService{
		Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected, Clock: clock,
	})
	h := ctlHandler(t, b, st, clock, nil)

	first, err := b.BeginLogin("health", tara.LoginOptions{Method: tara.LoginSmartIDQR})
	if err != nil {
		t.Fatalf("the first BeginLogin failed: %v", err)
	}
	second, err := b.BeginLogin("health", tara.LoginOptions{Method: tara.LoginSmartIDQR})
	if err != nil {
		t.Fatalf("the second BeginLogin failed: %v", err)
	}
	if first == second {
		t.Fatal("the fake broker returned the same id for two attempts")
	}
	b.ResetCalls()

	rec := ctlServe(t, h, http.MethodDelete, "/v1/login/health", "")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("DELETE without attempt_id = %d, want %d", rec.Code, http.StatusBadRequest)
	}
	var refused struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &refused); err != nil {
		t.Errorf("the refused DELETE did not answer JSON: %v", err)
	} else if refused.Error != "attempt_id is required" {
		t.Errorf("the refused DELETE's error = %q, want %q", refused.Error, "attempt_id is required")
	}
	rec = ctlServe(t, h, http.MethodDelete, "/v1/login/health?attempt_id=", "")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("DELETE with an empty attempt_id = %d, want %d", rec.Code, http.StatusBadRequest)
	}
	if view := b.Login("health"); view.AttemptID != second || view.State != "pending" {
		t.Fatal("a DELETE without attempt_id changed the current attempt")
	}

	rec = ctlServe(t, h, http.MethodDelete, "/v1/login/health?attempt_id="+first, "")
	if rec.Code != http.StatusNoContent {
		t.Errorf("DELETE with a stale attempt_id = %d, want %d", rec.Code, http.StatusNoContent)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("DELETE with a stale attempt_id answered %d bytes, want none", rec.Body.Len())
	}
	if view := b.Login("health"); view.AttemptID != second || view.State != "pending" {
		t.Fatal("a stale DELETE cancelled or changed the new attempt")
	}
	cancels, legacy := 0, 0
	for _, c := range b.Calls() {
		if c.Method == "CancelLogin" {
			legacy++
		}
		if c.Method == "CancelAttempt" {
			cancels++
			if c.Service != "health" {
				t.Errorf("CancelAttempt got the wrong service")
			}
			if c.AttemptID != first {
				t.Errorf("CancelAttempt got the wrong attempt id")
			}
		}
	}
	if cancels != 1 {
		t.Errorf("CancelAttempt was called %d times, want 1", cancels)
	}
	if legacy != 0 {
		t.Error("DELETE called the legacy CancelLogin, want CancelAttempt only")
	}

	rec = ctlServe(t, h, http.MethodDelete, "/v1/login/health?attempt_id="+second, "")
	if rec.Code != http.StatusNoContent {
		t.Errorf("DELETE with the current attempt_id = %d, want %d", rec.Code, http.StatusNoContent)
	}
	if view := b.Login("health"); view.AttemptID != "" || view.State != "" {
		t.Fatal("DELETE with the current attempt_id left the attempt behind")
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

// ctlBrowserBroker serves a browser-required owner attempt with raw offers so
// the control socket's handoff can be tested without the core's temporary
// browser-offer filter.
type ctlBrowserBroker struct {
	*taratest.FakeBroker
	mu     sync.Mutex
	status tara.Status
	view   tara.LoginView
}

func (b *ctlBrowserBroker) Status(service string) (tara.Status, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if service != b.status.Service {
		return tara.Status{}, tara.Errf(tara.CodeBadRequest, "unknown service")
	}
	return b.status, nil
}

func (b *ctlBrowserBroker) Login(service string) tara.LoginView {
	b.mu.Lock()
	defer b.mu.Unlock()
	if service != b.status.Service {
		return tara.LoginView{}
	}
	return b.view
}

func (b *ctlBrowserBroker) SetView(view tara.LoginView) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.view = view
}

// TestNoLaunchTokenOnSocket: a browser-required owner attempt carries
// browser_required and one browser_url on the owner socket, never raw launch
// tokens, widget codes or saved contact values, and repeated snapshots reuse
// the same URL.
func TestNoLaunchTokenOnSocket(t *testing.T) {
	const (
		sessionSecret  = "SYNTHETIC-SESSION-TOKEN-7a1b"
		callbackSecret = "SYNTHETIC-CALLBACK-TOKEN-7c2d"
		stateSecret    = "SYNTHETIC-BROWSER-STATE-9e3f"
	)
	clock := fakeportal.NewFakeClock(ctlFixedTime)
	st := ctlOpenStore(t)
	ctlSeedAdmin(t, st, ctlFixedTime)
	ctlSaveContact(t, st, ctlFixedTime, ctlContactCode, ctlContactPhone)
	offer := authn.Offer{
		Binding: "dokobit", Provider: "dokobit", Method: authn.MethodSmartIDCode,
		Input: authn.InputWidget, Surface: authn.SurfaceWidget,
	}
	deadline := ctlFixedTime.Add(tara.LoginTimeout)
	view := tara.LoginView{
		AttemptID:   "attempt-1",
		Binding:     "dokobit",
		Provider:    "dokobit",
		Method:      tara.LoginSmartIDCode,
		State:       "pending",
		Surface:     authn.SurfaceWidget,
		Need:        authn.InputWidget,
		Revision:    1,
		Deadline:    deadline,
		Source:      tara.Owner,
		DeviceLink:  "https://id.dokobit.com/auth/" + sessionSecret,
		QRPNG:       callbackSecret,
		ControlCode: stateSecret,
	}
	b := &ctlBrowserBroker{
		FakeBroker: taratest.NewFakeBroker(taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateLoggingIn,
			Clock: clock, Offers: []authn.Offer{offer},
		}),
		status: tara.Status{
			Service: "health", Title: "Terviseportaal", State: tara.StateLoggingIn,
			Offers: []authn.Offer{offer},
		},
		view: view,
	}
	mgr, err := liveqr.New(clock, b, st, "http://control.test:8788")
	if err != nil {
		t.Fatalf("liveqr.New: %v", err)
	}
	t.Cleanup(mgr.Close)
	h := newControl(b, st, clock, mgr, slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, client := ctlStartUnixServer(t, h)

	lines, errc := ctlOpenEvents(t, client, "/v1/login/health/events?attempt_id=attempt-1")
	type widgetEvent struct {
		State           string `json:"state"`
		Surface         string `json:"surface"`
		BrowserRequired bool   `json:"browser_required"`
		BrowserURL      string `json:"browser_url"`
	}
	decode := func(line string) (widgetEvent, map[string]json.RawMessage) {
		t.Helper()
		var ev widgetEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("an events line is not JSON: %v", err)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			t.Fatalf("an events line is not a JSON object: %v", err)
		}
		for _, forbidden := range []string{"device_link", "qr_png", "control_code", "session_token", "return_token"} {
			if _, ok := raw[forbidden]; ok {
				t.Errorf("the browser event carries the forbidden field %q", forbidden)
			}
		}
		for _, secret := range []string{sessionSecret, callbackSecret, stateSecret, ctlContactCode, ctlContactPhone} {
			if strings.Contains(line, secret) {
				t.Error("the socket event carried a synthetic launch or contact secret")
			}
		}
		return ev, raw
	}

	first, raw := decode(ctlNextLine(t, nil, lines, errc))
	if first.State != "pending" || first.Surface != string(authn.SurfaceWidget) {
		t.Errorf("first event state/surface = {%q, %q}, want {pending, widget}", first.State, first.Surface)
	}
	if !first.BrowserRequired {
		t.Error("the browser-required owner event does not carry browser_required")
	}
	if first.BrowserURL == "" {
		t.Fatal("the browser-required owner event carries no browser_url")
	}
	if !strings.HasPrefix(first.BrowserURL, "http://control.test:8788/live/") {
		t.Error("browser_url is not a live ticket URL on the configured base")
	}
	if _, ok := raw["browser_url"]; !ok {
		t.Error("the browser event omits browser_url")
	}
	for _, secret := range []string{sessionSecret, callbackSecret, stateSecret} {
		if strings.Contains(first.BrowserURL, secret) {
			t.Error("browser_url carries a launch secret")
		}
	}

	// An unchanged snapshot emits no extra line even though the handoff fields
	// appear only once.
	clock.WaitWaiters(t, 1)
	clock.Advance(controlPollInterval)
	select {
	case <-lines:
		t.Fatal("an unchanged snapshot emitted an extra event line")
	case <-time.After(25 * time.Millisecond):
	}
	clock.WaitWaiters(t, 1)

	view.State = "verifying"
	view.Revision = 2
	view.DeviceLink = "https://id.dokobit.com/auth/" + sessionSecret + "-second"
	view.ControlCode = "2468"
	b.SetView(view)
	second, secondRaw := decode(ctlNextLine(t, clock, lines, errc))
	if second.State != "verifying" {
		t.Errorf("second event state = %q, want verifying", second.State)
	}
	if second.BrowserRequired || second.BrowserURL != "" {
		t.Error("a later revision repeated browser_required or browser_url")
	}
	for _, once := range []string{"browser_required", "browser_url"} {
		if _, ok := secondRaw[once]; ok {
			t.Errorf("a later revision carries the one-time field %q", once)
		}
	}

	view.State = "done"
	view.Revision = 3
	b.SetView(view)
	third, thirdRaw := decode(ctlNextLine(t, clock, lines, errc))
	if third.State != "done" {
		t.Errorf("third event state = %q, want done", third.State)
	}
	for _, once := range []string{"browser_required", "browser_url"} {
		if _, ok := thirdRaw[once]; ok {
			t.Errorf("the terminal revision carries the one-time field %q", once)
		}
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

// ctlAboutJSON is the wire shape of GET /v1/about.
type ctlAboutJSON struct {
	Version      string `json:"version"`
	Latest       string `json:"latest"`
	Newer        bool   `json:"newer"`
	DashboardURL string `json:"dashboard_url"`
}

// ctlAbout reads GET /v1/about over client and decodes the answer.
func ctlAbout(t *testing.T, client *http.Client, path string) ctlAboutJSON {
	t.Helper()
	resp, body := ctlDo(t, client, http.MethodGet, path, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d, want %d", path, resp.StatusCode, http.StatusOK)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("GET %s Content-Type = %q, want %q", path, ct, "application/json")
	}
	var about ctlAboutJSON
	if err := json.Unmarshal(body, &about); err != nil {
		t.Fatalf("GET %s did not answer JSON: %v", path, err)
	}
	return about
}

// TestControlServiceReason: GET /v1/services always carries the broker's
// reason unchanged, including unsettled, or the empty string.
func TestControlServiceReason(t *testing.T) {
	clock := fakeportal.NewFakeClock(ctlFixedTime)
	st := ctlOpenStore(t)
	cases := []struct {
		name   string
		reason string
		want   string
	}{
		{name: "never", reason: "never", want: "never"},
		{name: "expired", reason: "expired", want: "expired"},
		{name: "unsettled", reason: "unsettled", want: "unsettled"},
		{name: "unreadable", reason: "unreadable", want: "unreadable"},
		{name: "empty", reason: "", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := taratest.NewFakeBroker(taratest.FakeService{
				Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected,
			})
			b.SetStatus(tara.Status{
				Service: "health", Title: "Terviseportaal", State: tara.StateNotConnected,
				Reason: tc.reason,
			})
			h := ctlHandler(t, b, st, clock, nil)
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
			raw, ok := services[0]["reason"]
			if !ok {
				t.Fatal("GET /v1/services does not include reason")
			}
			var reason string
			if err := json.Unmarshal(raw, &reason); err != nil {
				t.Fatalf("GET /v1/services reason is not a string: %v", err)
			}
			if reason != tc.want {
				t.Errorf("GET /v1/services reason = %q, want %q", reason, tc.want)
			}
		})
	}
}

// TestControlAbout: GET /v1/about formats the update status like the dashboard
// and converts an unspecified dashboard listener host to loopback.
func TestControlAbout(t *testing.T) {
	clock := fakeportal.NewFakeClock(ctlFixedTime)
	st := ctlOpenStore(t)
	cases := []struct {
		name   string
		status UpdateStatus
		want   ctlAboutJSON
	}{
		{
			name:   "before first check",
			status: UpdateStatus{Current: "v1.2.3"},
			want: ctlAboutJSON{
				Version: "v1.2.3", Latest: "", Newer: false,
				DashboardURL: "http://127.0.0.1:8788/",
			},
		},
		{
			name:   "known newer release",
			status: UpdateStatus{Current: "v1.2.3", Latest: "v1.2.4"},
			want: ctlAboutJSON{
				Version: "v1.2.3", Latest: "v1.2.4", Newer: true,
				DashboardURL: "http://127.0.0.1:8788/",
			},
		},
		{
			name:   "development build is never newer",
			status: UpdateStatus{Current: "dev-abc123", Latest: "v1.2.4"},
			want: ctlAboutJSON{
				Version: "dev-abc123", Latest: "v1.2.4", Newer: false,
				DashboardURL: "http://127.0.0.1:8788/",
			},
		},
		{
			name:   "release without leading v",
			status: UpdateStatus{Current: "1.2.3", Latest: "v1.2.4"},
			want: ctlAboutJSON{
				Version: "v1.2.3", Latest: "v1.2.4", Newer: true,
				DashboardURL: "http://127.0.0.1:8788/",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := taratest.NewFakeBroker(taratest.FakeService{
				Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected,
			})
			status := tc.status
			h := newControlWith(b, st, clock, nil, nil, controlSettings{
				update:        func() UpdateStatus { return status },
				dashboardAddr: "127.0.0.1:8788",
			})
			rec := ctlServe(t, h, http.MethodGet, "/v1/about", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /v1/about = %d, want %d", rec.Code, http.StatusOK)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type = %q, want %q", ct, "application/json")
			}
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
				t.Fatalf("GET /v1/about did not answer JSON: %v", err)
			}
			if len(raw) != 4 {
				t.Errorf("GET /v1/about returned %d fields, want 4", len(raw))
			}
			for _, key := range []string{"version", "latest", "newer", "dashboard_url"} {
				if _, ok := raw[key]; !ok {
					t.Errorf("GET /v1/about is missing %q", key)
				}
			}
			var got ctlAboutJSON
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("GET /v1/about did not answer JSON: %v", err)
			}
			if got != tc.want {
				t.Errorf("GET /v1/about = %+v, want %+v", got, tc.want)
			}
		})
	}

	t.Run("query refused", func(t *testing.T) {
		b := taratest.NewFakeBroker(taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateNotConnected,
		})
		calls := 0
		h := newControlWith(b, st, clock, nil, nil, controlSettings{
			update: func() UpdateStatus {
				calls++
				return UpdateStatus{Current: "v1.2.3"}
			},
			dashboardAddr: "127.0.0.1:8788",
		})
		rec := ctlServe(t, h, http.MethodGet, "/v1/about?x=1", "")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET /v1/about?x=1 = %d, want %d", rec.Code, http.StatusBadRequest)
		}
		var refused struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &refused); err != nil {
			t.Fatalf("the refusal is not JSON: %v", err)
		}
		if refused.Error != controlErrBadQuery {
			t.Errorf("the refusal = %q, want %q", refused.Error, controlErrBadQuery)
		}
		if calls != 0 {
			t.Errorf("a refused query read the update status %d times, want 0", calls)
		}
		rec = ctlServe(t, h, http.MethodPost, "/v1/about", "")
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST /v1/about = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
		}
	})
}

// TestControlDashboardURL: the dashboard URL formatter turns an unspecified
// listener host into loopback on the same port.
func TestControlDashboardURL(t *testing.T) {
	cases := []struct {
		addr string
		want string
	}{
		{"127.0.0.1:8788", "http://127.0.0.1:8788/"},
		{"[::1]:8788", "http://[::1]:8788/"},
		{"100.64.1.2:8788", "http://100.64.1.2:8788/"},
		{"[fd7a:115c:a1e0::1]:8788", "http://[fd7a:115c:a1e0::1]:8788/"},
		{"0.0.0.0:8788", "http://127.0.0.1:8788/"},
		{"0.0.0.0:1", "http://127.0.0.1:1/"},
		{"[::]:8788", "http://[::1]:8788/"},
		{"[::]:65535", "http://[::1]:65535/"},
	}
	for _, tc := range cases {
		if got := dashboardURL(tc.addr); got != tc.want {
			t.Errorf("dashboardURL(%q) = %q, want %q", tc.addr, got, tc.want)
		}
	}
}

// TestControlAboutRealDashboardURL: GET /v1/about answers the dashboard
// listener's real dynamic port, with empty latest before the first check, and
// after the check carries the newer release. Reading it starts no check.
func TestControlAboutRealDashboardURL(t *testing.T) {
	t.Run("no checker", func(t *testing.T) {
		p := fakeportal.New(t)
		dir := filepath.Join(ctlShortDir(t), "state")
		cfg := testConfig(dir)
		cfg.Version = "v1.2.3"
		h := startRun(t, cfg, testDeps(p))
		info := h.waitReady(t)
		if !strings.HasPrefix(info.DashboardURL, "http://127.0.0.1:") ||
			!strings.HasSuffix(info.DashboardURL, "/") ||
			strings.HasSuffix(info.DashboardURL, ":0/") {
			t.Fatalf("DashboardURL = %q, want http://127.0.0.1:<port>/", info.DashboardURL)
		}
		about := ctlAbout(t, ctlUnixClient(filepath.Join(dir, "control.sock")), "/v1/about")
		if about.Version != "v1.2.3" {
			t.Errorf("version = %q, want %q", about.Version, "v1.2.3")
		}
		if about.Latest != "" {
			t.Errorf("latest = %q without a checker, want empty", about.Latest)
		}
		if about.Newer {
			t.Error("newer = true without a checker, want false")
		}
		if about.DashboardURL != info.DashboardURL {
			t.Errorf("dashboard_url = %q, want the real listener URL %q", about.DashboardURL, info.DashboardURL)
		}
		if err := h.stop(t); err != nil {
			t.Errorf("run returned %v after its context ended, want nil", err)
		}
	})

	t.Run("newer release after first check", func(t *testing.T) {
		p := fakeportal.New(t)
		dir := filepath.Join(ctlShortDir(t), "state")
		checker := &fakeChecker{latestTag: "v1.2.4"}
		d := testDeps(p)
		d.updates = updateDeps{checker: checker, logger: discardLogger(), goos: "linux"}
		var up *updater
		d.onUpdate = func(u *updater) { up = u }
		cfg := testConfig(dir)
		cfg.Version = "v1.2.3"
		h := startRun(t, cfg, d)
		info := h.waitReady(t)
		if up == nil {
			t.Fatal("the daemon did not start the update loop")
		}
		waitUpdateParked(t, up)
		client := ctlUnixClient(filepath.Join(dir, "control.sock"))
		before := ctlAbout(t, client, "/v1/about")
		if before.Version != "v1.2.3" || before.Latest != "" || before.Newer {
			t.Errorf("GET /v1/about before the first check = %+v, want v1.2.3 with no latest and newer false", before)
		}
		if before.DashboardURL != info.DashboardURL {
			t.Errorf("dashboard_url = %q, want the real listener URL %q", before.DashboardURL, info.DashboardURL)
		}
		if got := checker.latestCount(); got != 0 {
			t.Errorf("GET /v1/about started %d release checks, want 0", got)
		}

		p.Clock.Advance(2 * time.Minute)
		var after ctlAboutJSON
		fakeportal.Eventually(t, func() bool {
			after = ctlAbout(t, client, "/v1/about")
			return after.Latest == "v1.2.4" && after.Newer
		})
		if after.Version != "v1.2.3" || after.Latest != "v1.2.4" || !after.Newer {
			t.Errorf("GET /v1/about after the first check = %+v, want v1.2.3, v1.2.4, newer true", after)
		}
		if after.DashboardURL != info.DashboardURL {
			t.Errorf("dashboard_url after the check = %q, want %q", after.DashboardURL, info.DashboardURL)
		}
		if err := h.stop(t); err != nil {
			t.Errorf("run returned %v after its context ended, want nil", err)
		}
	})
}

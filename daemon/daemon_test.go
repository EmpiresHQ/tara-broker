package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/catalog"
	"github.com/EmpiresHQ/tara-broker/dashboard"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/services/health"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The identities and the token label the daemon tests use. The ids are fake,
// and no failure message prints an id, a cookie or a token: they are secrets.
const (
	testService     = "health"
	testPrincipalID = "P"
	testPrincipal   = "Mari Maasikas"
	testTokenLabel  = "laptop"
)

// initializeBody is one MCP initialize request. It is the smallest body the MCP
// handler answers, so a request that reaches the router is answered by it.
const initializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"daemon-test","version":"1"}}}`

// testDeps is the deps of every daemon test: the health plugin over the fake
// portal, and the core pointed at the fake's clock, transport and TARA hosts.
// AllowInsecureHTTP is what a test is allowed to ask for.
func testDeps(p *fakeportal.Portal) deps {
	return testDepsWith(p, nil)
}

// testDepsWith is testDeps with a hook that also receives the store the daemon
// opened, for a test that has to read the store while the daemon still runs.
func testDepsWith(p *fakeportal.Portal, storeSeen func(*store.Store)) deps {
	return deps{
		services: func() []service.Provider {
			return []service.Provider{health.New(health.Options{Origin: p.URL})}
		},
		policies: service.Compile,
		core: func(o *tara.Options) {
			o.Clock = p.Clock
			o.Transport = p.Transport()
			o.TARABase = p.TARAURL
			o.GovSSOHost = "govsso.test"
			o.AllowInsecureHTTP = true
			if storeSeen != nil {
				storeSeen(o.Store)
			}
		},
		clock:          p.Clock,
		unlockPassword: e2eAdminPassword,
		keyIterations:  1000,
	}
}

// testConfig is a Config whose state directory is dir and whose two listeners
// are on kernel-assigned loopback addresses.
func testConfig(dir string) Config {
	return Config{StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0"}
}

// freeAddrs returns n loopback addresses the kernel has handed out and that
// nothing holds any more, for the tests that need a fixed address. All the
// probes are open at the same time, so no two of them can be the same address.
func freeAddrs(t *testing.T, n int) []string {
	t.Helper()
	listeners := make([]net.Listener, 0, n)
	addrs := make([]string, 0, n)
	for i := 0; i < n; i++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listening on a kernel-assigned address: %v", err)
		}
		listeners = append(listeners, ln)
		addrs = append(addrs, ln.Addr().String())
	}
	for _, ln := range listeners {
		if err := ln.Close(); err != nil {
			t.Fatalf("closing a probe listener: %v", err)
		}
	}
	return addrs
}

// seedDir creates a state directory whose store holds what seed writes, so that
// a daemon started on it finds the state of an earlier run. The seed function
// runs while the store is open; the store is closed before run opens it again.
func seedDir(t *testing.T, seed func(st *store.Store)) string {
	t.Helper()
	return seedDirAt(t, filepath.Join(t.TempDir(), "state"), seed)
}

func seedDirAt(t *testing.T, dir string, seed func(st *store.Store)) string {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open on the state directory: %v", err)
	}
	if _, err := st.AdminHash(); errors.Is(err, store.ErrNotFound) {
		if err := st.SetAdminHash(e2eAdminHash, time.Now().Unix(), nil); err != nil {
			t.Fatalf("seeding the test admin password: %v", err)
		}
	}
	keys := store.NewKeyring(st, time.Now, 1000, dashboard.CheckPassword)
	if res := keys.Unlock(e2eAdminPassword); res.Status != store.UnlockUnlocked {
		t.Fatalf("unlocking the seeded store = %q", res.Status)
	}
	if err := st.TakeoverSessions(); err != nil {
		t.Fatalf("session takeover while seeding: %v", err)
	}
	seed(st)
	if err := st.Close(); err != nil {
		t.Fatalf("closing the seeded store: %v", err)
	}
	return dir
}

func unlockDaemonStore(t *testing.T, st *store.Store) *store.Keyring {
	t.Helper()
	if _, err := st.AdminHash(); errors.Is(err, store.ErrNotFound) {
		if err := st.SetAdminHash(e2eAdminHash, time.Now().Unix(), nil); err != nil {
			t.Fatalf("seeding the test admin password: %v", err)
		}
	} else if err != nil {
		t.Fatalf("reading the test admin password: %v", err)
	}
	keys := store.NewKeyring(st, time.Now, 1000, func(_, password string) bool {
		return password == e2eAdminPassword
	})
	if res := keys.Unlock(e2eAdminPassword); res.Status != store.UnlockUnlocked {
		t.Fatalf("unlocking the test store = %q", res.Status)
	}
	if err := st.TakeoverSessions(); err != nil {
		t.Fatalf("session takeover on the test store: %v", err)
	}
	return keys
}

// seedLogin stores the enabled flag, the principal and a session the fake
// portal accepts: what an earlier run of the daemon leaves behind.
func seedLogin(t *testing.T, p *fakeportal.Portal, st *store.Store) {
	t.Helper()
	p.AddPerson(testPrincipalID, testPrincipal)
	value := p.NewSession(testPrincipalID)
	now := p.Clock.Now()
	if err := st.SetServiceEnabled(testService, true, nil); err != nil {
		t.Fatalf("storing the enabled flag: %v", err)
	}
	err := st.SaveLogin(store.Principal{ID: testPrincipalID, Name: testPrincipal}, store.Session{
		Service:   testService,
		UserAgent: tara.DefaultUserAgent,
		Cookies: []store.Cookie{{
			Name:     "__Host-SESSION",
			Value:    value,
			Domain:   "portal.test",
			HostOnly: true,
			Path:     "/",
			Secure:   true,
			HTTPOnly: true,
			Expires:  now.Add(time.Hour).Unix(),
		}},
		ExpiresAt:   now.Add(15 * time.Minute).Unix(),
		RefreshedAt: now.Unix(),
		CreatedAt:   now.Unix(),
	})
	if err != nil {
		t.Fatalf("storing the session: %v", err)
	}
}

// seedToken stores an agent token for the principal and returns its string,
// which only the client that uses it sees.
func seedToken(t *testing.T, p *fakeportal.Portal, st *store.Store) string {
	t.Helper()
	token, hash, err := tara.NewAgentToken()
	if err != nil {
		t.Fatalf("NewAgentToken: %v", err)
	}
	grants := []store.Grant{{Service: testService, PrincipalID: testPrincipalID, ActorID: testPrincipalID}}
	if _, err := st.CreateToken(testTokenLabel, hash, grants, p.Clock.Now().Unix(), nil); err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	return token
}

// seedLoginFor is what an earlier run left behind for one named service: the
// enabled flag, the principal and a session the fake portal accepts. The same
// portal can hold the session of a second plugin under its own name.
func seedLoginFor(t *testing.T, p *fakeportal.Portal, st *store.Store, service string) {
	t.Helper()
	p.AddPerson(testPrincipalID, testPrincipal)
	value := p.NewSession(testPrincipalID)
	now := p.Clock.Now()
	if err := st.SetServiceEnabled(service, true, nil); err != nil {
		t.Fatalf("storing the enabled flag: %v", err)
	}
	err := st.SaveLogin(store.Principal{ID: testPrincipalID, Name: testPrincipal}, store.Session{
		Service:   service,
		UserAgent: tara.DefaultUserAgent,
		Cookies: []store.Cookie{{
			Name:     "__Host-SESSION",
			Value:    value,
			Domain:   "portal.test",
			HostOnly: true,
			Path:     "/",
			Secure:   true,
			HTTPOnly: true,
			Expires:  now.Add(time.Hour).Unix(),
		}},
		ExpiresAt:   now.Add(15 * time.Minute).Unix(),
		RefreshedAt: now.Unix(),
		CreatedAt:   now.Unix(),
		Binding:     "govsso",
	})
	if err != nil {
		t.Fatalf("storing the session: %v", err)
	}
}

// seedTokenFor stores an agent token with every tool of one service granted to
// the principal, and returns its string. The token is a secret: it is returned
// and never printed.
func seedTokenFor(t *testing.T, p *fakeportal.Portal, st *store.Store, service, label string) string {
	t.Helper()
	token, hash, err := tara.NewAgentToken()
	if err != nil {
		t.Fatalf("NewAgentToken: %v", err)
	}
	grants := []store.Grant{{Service: service, PrincipalID: testPrincipalID, ActorID: testPrincipalID}}
	if _, err := st.CreateToken(label, hash, grants, p.Clock.Now().Unix(), nil); err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	return token
}

// runHandle is one run in a goroutine: its readiness, its error, and the way to
// stop it. Every field below err is touched by the test's goroutine only, so a
// test needs no lock; the run goroutine talks to it through the channels.
type runHandle struct {
	ready    chan Info
	done     chan error
	cancel   context.CancelFunc
	finished bool
}

// startRun starts run under a context the handle can cancel, and makes sure the
// daemon is stopped when the test ends, whatever the test did.
func startRun(t *testing.T, cfg Config, d deps) *runHandle {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h := &runHandle{ready: make(chan Info, 1), done: make(chan error, 1), cancel: cancel}
	go func() {
		h.done <- run(ctx, cfg, func(info Info) { h.ready <- info }, d)
	}()
	t.Cleanup(func() {
		cancel()
		if h.finished {
			return
		}
		select {
		case <-h.done:
		case <-time.After(fakeportal.WaitLimit):
			t.Errorf("run did not return after its context ended")
		}
	})
	return h
}

// waitReady waits for ready and returns what it was given. A run that returns
// before ready never started: that is the failure the test wants to see.
func (h *runHandle) waitReady(t *testing.T) Info {
	t.Helper()
	select {
	case info := <-h.ready:
		return info
	case err := <-h.done:
		h.finished = true
		t.Fatalf("run returned %v before calling ready", err)
		return Info{}
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("ready was not called within the real-time wait limit")
		return Info{}
	}
}

// wait waits for run to return and returns its error.
func (h *runHandle) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-h.done:
		h.finished = true
		return err
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("run did not return within the real-time wait limit")
		return nil
	}
}

// stop ends the daemon's context and returns what run returned.
func (h *runHandle) stop(t *testing.T) error {
	t.Helper()
	h.cancel()
	return h.wait(t)
}

// requireNeverReady checks that ready was not called. It is only correct after
// run has returned, and then it needs no waiting: ready is called before the
// daemon starts serving, so a run that failed to start never gets there.
func (h *runHandle) requireNeverReady(t *testing.T) {
	t.Helper()
	select {
	case <-h.ready:
		t.Errorf("ready was called, want it never called when the start fails")
	default:
	}
}

// serviceState reads the state list_services reports for the test service.
func serviceState(t *testing.T, sess *mcp.ClientSession) string {
	t.Helper()
	var answer struct {
		Services []struct {
			Name  string `json:"name"`
			State string `json:"state"`
		} `json:"services"`
	}
	if err := json.Unmarshal([]byte(toolText(t, callTool(t, sess, "list_services", nil))), &answer); err != nil {
		t.Fatalf("list_services answered something that is not a JSON object: %v", err)
	}
	for _, svc := range answer.Services {
		if svc.Name == testService {
			return svc.State
		}
	}
	t.Fatalf("list_services does not name the %q service", testService)
	return ""
}

// eventuallyConnected waits until the service reports itself connected. A
// stored session is verified after the daemon serves, so no test may assume
// recovery is over when ready is called.
func eventuallyConnected(t *testing.T, sess *mcp.ClientSession) {
	t.Helper()
	deadline := time.Now().Add(fakeportal.WaitLimit)
	for {
		state := serviceState(t, sess)
		if state == string(tara.StateConnected) {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("the service reports %q within the real-time wait limit after ready, want %q", state, tara.StateConnected)
		}
		time.Sleep(time.Millisecond)
	}
}

// hostOf returns the host:port of a URL the daemon reported.
func hostOf(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		t.Fatalf("the daemon reported a URL that cannot be parsed: %q", raw)
	}
	return u.Host
}

// waitNotAccepting waits until the listener at host stops accepting
// connections, which is the first thing a graceful shutdown does. It is how a
// test knows the shutdown is under way without sleeping for it.
func waitNotAccepting(t *testing.T, host string) {
	t.Helper()
	deadline := time.Now().Add(fakeportal.WaitLimit)
	for {
		conn, err := net.DialTimeout("tcp", host, 50*time.Millisecond)
		if err != nil {
			return
		}
		conn.Close()
		if !time.Now().Before(deadline) {
			t.Fatalf("the daemon still accepts connections within the real-time wait limit after it was told to stop")
		}
		time.Sleep(time.Millisecond)
	}
}

// getURL fetches url without a token and returns the status and the body.
func getURL(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading the body of GET %s: %v", url, err)
	}
	return resp.StatusCode, string(body)
}

// postMCP sends one MCP initialize request to url and returns the response.
func postMCP(t *testing.T, url string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(initializeBody))
	if err != nil {
		t.Fatalf("building an MCP request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	return resp
}

// bearerTransport adds the token to every request of an MCP client. The token
// itself never appears in a failure message.
type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (t bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+t.token)
	return t.base.RoundTrip(clone)
}

// connectMCP connects the SDK's own client to the daemon with the given token.
func connectMCP(t *testing.T, url, token string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "daemon-test", Version: "1"}, nil)
	sess, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   url,
		HTTPClient: &http.Client{Transport: bearerTransport{token: token, base: http.DefaultTransport}},
	}, nil)
	if err != nil {
		t.Fatalf("connecting an MCP client to the daemon: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

// callTool calls one tool through the MCP client.
func callTool(t *testing.T, sess *mcp.ClientSession, name string, args any) *mcp.CallToolResult {
	t.Helper()
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool(%s): %v", name, err)
	}
	if res == nil {
		t.Fatalf("CallTool(%s) returned no result", name)
	}
	return res
}

// toolText is the one text item of a tool's answer.
func toolText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res.IsError {
		t.Fatalf("the tool answered an error, want a result")
	}
	if len(res.Content) != 1 {
		t.Fatalf("the answer has %d content items, want exactly 1", len(res.Content))
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("the answer's content is %T, want *mcp.TextContent", res.Content[0])
	}
	return text.Text
}

// TestHandlerGateRejectsLateHandlers: closing the gate stops admission and
// waits for the handler that is already running; a handler that enters after
// admission is closed is refused and its own handler never runs, so nothing can
// reach a store the shutdown has closed.
func TestHandlerGateRejectsLateHandlers(t *testing.T) {
	var gate handlerGate
	entered := make(chan struct{})
	release := make(chan struct{})
	running := gate.wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(entered)
		<-release
	}))

	served := make(chan struct{})
	go func() {
		defer close(served)
		running.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	<-entered

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		gate.close()
	}()

	// Admission closes inside close(); a probe is what shows it has happened.
	// Every probe sent before that runs, so the count is compared, not the flag.
	calls := 0
	late := gate.wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	deadline := time.Now().Add(fakeportal.WaitLimit)
	for {
		rec := httptest.NewRecorder()
		late.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code == http.StatusServiceUnavailable {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("the gate still admits handlers within the real-time wait limit after admission was closed")
		}
		time.Sleep(time.Millisecond)
	}

	// From here on no handler may run, whatever it is.
	before := calls
	rec := httptest.NewRecorder()
	late.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if calls != before {
		t.Errorf("a handler that entered after admission closed ran, want it refused")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a late handler's answer is %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
	select {
	case <-closed:
		t.Fatalf("closing the gate returned while a handler was still running")
	default:
	}

	close(release)
	<-served
	select {
	case <-closed:
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("closing the gate did not return after the last handler was done")
	}
}

// TestRunStartsAndStops: a daemon on two kernel-assigned addresses reports two
// URLs that answer, and a cancelled context stops it without an error.
func TestRunStartsAndStops(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	h := startRun(t, testConfig(dir), testDeps(p))
	info := h.waitReady(t)

	if !strings.HasPrefix(info.MCPURL, "http://127.0.0.1:") || !strings.HasSuffix(info.MCPURL, "/mcp") {
		t.Errorf("MCPURL = %q, want http://127.0.0.1:<port>/mcp", info.MCPURL)
	}
	if !strings.HasPrefix(info.DashboardURL, "http://127.0.0.1:") || !strings.HasSuffix(info.DashboardURL, "/") {
		t.Errorf("DashboardURL = %q, want http://127.0.0.1:<port>/", info.DashboardURL)
	}

	// A dashboard with no admin password sends the browser to the setup page,
	// which the client reaches after following the redirect.
	status, body := getURL(t, info.DashboardURL)
	if status != http.StatusOK {
		t.Errorf("GET %s = %d, want %d", info.DashboardURL, status, http.StatusOK)
	}
	for _, want := range []string{"Set the admin password", `action="/setup"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the dashboard's body does not contain %q", want)
		}
	}

	// The MCP endpoint refuses a request without a token before MCP sees it.
	resp := postMCP(t, info.MCPURL)
	refusal, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("reading the refusal of the MCP endpoint: %v", err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("POST %s = %d, want %d", info.MCPURL, resp.StatusCode, http.StatusUnauthorized)
	}
	if got := resp.Header.Get("WWW-Authenticate"); got != "Bearer" {
		t.Errorf("WWW-Authenticate = %q, want %q", got, "Bearer")
	}
	if len(refusal) != 0 {
		t.Errorf("the MCP refusal has a body of %d bytes, want none", len(refusal))
	}

	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

// TestStartupFailureCleansUp: an empty extra host is refused by the dashboard,
// and the failed start releases everything it opened: both ports and the store
// lock. The empty entry is the third of the hosts the dashboard is given.
func TestStartupFailureCleansUp(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	addrs := freeAddrs(t, 2)
	cfg := Config{
		StateDir:      dir,
		MCPAddr:       addrs[0],
		DashboardAddr: addrs[1],
		ExtraHosts:    []string{""},
	}
	h := startRun(t, cfg, testDeps(p))

	err := h.wait(t)
	if err == nil {
		t.Fatalf("run returned nil, want the dashboard's refusal of an empty host")
	}
	if !strings.Contains(err.Error(), "Hosts[2] is empty") {
		t.Errorf("run returned %v, want the dashboard's refusal of an empty host", err)
	}
	h.requireNeverReady(t)

	for _, addr := range []string{cfg.MCPAddr, cfg.DashboardAddr} {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Errorf("port %s is still taken after the failed start: %v", addr, err)
			continue
		}
		if err := ln.Close(); err != nil {
			t.Errorf("closing the listener on %s: %v", addr, err)
		}
	}

	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open on the state directory after the failed start: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Errorf("closing the reopened store: %v", err)
	}
}

// TestSecondInstanceFails: one state directory holds one daemon. The second
// one is refused by the store and never reports ready.
func TestSecondInstanceFails(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	first := startRun(t, testConfig(dir), testDeps(p))
	first.waitReady(t)

	second := startRun(t, testConfig(dir), testDeps(p))
	err := second.wait(t)
	if !errors.Is(err, store.ErrLocked) {
		t.Errorf("the second run returned %v, want store.ErrLocked", err)
	}
	second.requireNeverReady(t)

	if err := first.stop(t); err != nil {
		t.Errorf("the first run returned %v after its context ended, want nil", err)
	}
}

// TestReadyBeforeRecoveryFinishes: ready does not wait for the stored session
// to be verified, and the service reports itself as recovering meanwhile.
func TestReadyBeforeRecoveryFinishes(t *testing.T) {
	p := fakeportal.New(t)
	var token string
	dir := seedDir(t, func(st *store.Store) {
		seedLogin(t, p, st)
		token = seedToken(t, p, st)
	})

	release := p.Hold("GET", "/sso/token-info")
	h := startRun(t, testConfig(dir), testDeps(p))
	info := h.waitReady(t)
	p.WaitRequest(t, "GET", "/sso/token-info")

	sess := connectMCP(t, info.MCPURL, token)
	if got := serviceState(t, sess); got != string(tara.StateRecovering) {
		t.Errorf("list_services reports state %q while token-info is held, want %q", got, tara.StateRecovering)
	}

	release()
	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

// TestPortInUse: a listener already on the MCP address fails the start, and the
// store lock is released all the same.
func TestPortInUse(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(t.TempDir(), "state")
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("taking the MCP port: %v", err)
	}
	defer taken.Close()

	cfg := Config{StateDir: dir, MCPAddr: taken.Addr().String(), DashboardAddr: freeAddrs(t, 1)[0]}
	h := startRun(t, cfg, testDeps(p))
	if err := h.wait(t); err == nil {
		t.Fatalf("run with the MCP port taken returned nil, want an error")
	}
	h.requireNeverReady(t)

	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open on the state directory after the failed start: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Errorf("closing the reopened store: %v", err)
	}
}

// TestPendingAuditInterruptedOnStart: the rows an earlier run left open are
// closed as interrupted while the daemon starts, before anything else runs, and
// not when it stops.
func TestPendingAuditInterruptedOnStart(t *testing.T) {
	p := fakeportal.New(t)
	dir := seedDir(t, func(st *store.Store) {
		_, err := st.AuditBegin(store.AuditRow{
			At:      p.Clock.Now().Unix(),
			Agent:   testTokenLabel,
			Service: testService,
			Tool:    "whoami",
		})
		if err != nil {
			t.Fatalf("storing a pending audit row: %v", err)
		}
	})

	stores := make(chan *store.Store, 1)
	h := startRun(t, testConfig(dir), testDepsWith(p, func(st *store.Store) { stores <- st }))
	h.waitReady(t)

	// The row is read through the store the daemon opened, with the daemon still
	// running: a daemon that interrupts the row only when it stops fails here.
	st := <-stores
	rows, err := st.AuditList(0, 10)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("the audit holds %d rows while the daemon runs, want 1", len(rows))
	}
	if rows[0].Outcome != "interrupted" {
		t.Errorf("the pending row's outcome is %q while the daemon runs, want %q", rows[0].Outcome, "interrupted")
	}
	if want := p.Clock.Now().Unix(); rows[0].FinishedAt != want {
		t.Errorf("the interrupted row's finish time is %d, want %d", rows[0].FinishedAt, want)
	}

	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

// TestStoreIsClosedLast: an operation that is still running when the shutdown
// begins finishes, and the audit row it writes then is in the store. The
// operation is released only after the shutdown has closed the listeners, so a
// daemon that closed its store early would lose the row.
func TestStoreIsClosedLast(t *testing.T) {
	p := fakeportal.New(t)
	var token string
	dir := seedDir(t, func(st *store.Store) {
		seedLogin(t, p, st)
		token = seedToken(t, p, st)
	})

	h := startRun(t, testConfig(dir), testDeps(p))
	info := h.waitReady(t)
	sess := connectMCP(t, info.MCPURL, token)
	eventuallyConnected(t, sess)

	// The operation reaches the portal and is held there, so that it is still
	// running when the daemon is told to stop. The appointments tool is held
	// and not the identity check: only this tool asks for that path, so the
	// held request is proof that the operation itself is running, after its
	// audit row was opened.
	release := p.Hold("GET", "/api/appointments")
	type answer struct {
		res *mcp.CallToolResult
		err error
	}
	answers := make(chan answer, 1)
	go func() {
		res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      "call",
			Arguments: map[string]any{"service": testService, "tool": "appointments"},
		})
		answers <- answer{res: res, err: err}
	}()
	p.WaitRequest(t, "GET", "/api/appointments")

	// The shutdown has closed the listeners before it waits for the handlers,
	// and only then is the operation let go: it finishes in the middle of the
	// shutdown, when the store still has to be open for its audit row.
	h.cancel()
	waitNotAccepting(t, hostOf(t, info.MCPURL))
	release()

	var got answer
	select {
	case got = <-answers:
	case <-time.After(fakeportal.WaitLimit):
		t.Fatalf("the call did not return within the real-time wait limit")
	}
	if got.err != nil {
		t.Errorf("the call failed while the daemon was shutting down: %v", got.err)
	} else if got.res == nil || got.res.IsError {
		t.Errorf("the call answered an error while the daemon was shutting down")
	}
	if err := h.wait(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}

	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open after the daemon stopped: %v", err)
	}
	defer st.Close()
	rows, err := st.AuditList(0, 10)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	var call *store.AuditRow
	for i, row := range rows {
		if row.Kind == "call" && row.Tool == "appointments" {
			call = &rows[i]
			break
		}
	}
	if call == nil {
		t.Fatalf("the audit holds no call row for the operation")
	}
	if call.Outcome != "ok" {
		t.Errorf("the call's audit outcome is %q, want %q: the store was closed before the operation wrote its row",
			call.Outcome, "ok")
	}
	if call.Agent != testTokenLabel {
		t.Errorf("the call's audit agent is %q, want %q", call.Agent, testTokenLabel)
	}
}

// providerByName returns the provider of one name from a list, and its index.
func providerByName(providers []service.Provider, name string) (service.Provider, int) {
	for i, p := range providers {
		if p.Name() == name {
			return p, i
		}
	}
	return nil, -1
}

// TestDaemonUsesCatalog checks that the production daemon is built from the
// generated catalog: the full discovered set of catalog.Providers, in its
// order, is exactly what the daemon registers — no fixed total and no
// hand-written list — and the production dependencies compile that same list
// into one policy per service before the core is built.
func TestDaemonUsesCatalog(t *testing.T) {
	d := productionDeps()
	got := d.services()
	want := catalog.Providers()

	if len(got) != len(want) {
		t.Fatalf("the daemon registers %d service provider(s), the catalog discovers %d",
			len(got), len(want))
	}
	if len(want) == 0 {
		t.Fatalf("the catalog discovers no portal at all")
	}
	for i := range want {
		if got[i].Name() != want[i].Name() {
			t.Errorf("service provider %d is %q, the catalog has it at %q",
				i, got[i].Name(), want[i].Name())
		}
		if got[i].Title() != want[i].Title() {
			t.Errorf("provider %q has title %q, the catalog has %q",
				want[i].Name(), got[i].Title(), want[i].Title())
		}
		if got[i].Origin() != want[i].Origin() {
			t.Errorf("provider %q has origin %q, the catalog has %q",
				want[i].Name(), got[i].Origin(), want[i].Origin())
		}
		gotTools, wantTools := toolNames(got[i]), toolNames(want[i])
		if strings.Join(gotTools, ",") != strings.Join(wantTools, ",") {
			t.Errorf("provider %q offers tools %v, the catalog has %v",
				want[i].Name(), gotTools, wantTools)
		}
	}
	// The catalog is the baseline, so its members carry their manifest: the
	// daemon never registers a bare provider.
	for _, p := range got {
		if _, ok := p.(service.Plugin); !ok {
			t.Errorf("provider %q is not a service.Plugin, the catalog registers only plugins", p.Name())
		}
	}

	// The same list is compiled for the core, exactly as the run does it.
	if d.policies == nil {
		t.Fatalf("the production daemon has no policy compiler for its providers")
	}
	policies, err := d.policies(got)
	if err != nil {
		t.Fatalf("the production policy compiler failed: %v", err)
	}
	if len(policies) != len(want) {
		t.Fatalf("the compiled map holds %d policies, want one per discovered portal (%d)",
			len(policies), len(want))
	}
	for _, p := range want {
		policy, ok := policies[p.Name()]
		if !ok {
			t.Errorf("the compiled map has no policy for %q", p.Name())
			continue
		}
		if err := tara.ValidatePolicy(policy, p.Origin()); err != nil {
			t.Errorf("the compiled policy of %q does not validate: %v", p.Name(), err)
			continue
		}
		if wantMode := p.(service.Plugin).Manifest().Policy.Session.Mode; policy.Session.Mode != wantMode {
			t.Errorf("the compiled policy of %q has mode %d, the manifest declares %d",
				p.Name(), policy.Session.Mode, wantMode)
		}
	}
}

// toolNames is the ordered tool list of one provider.
func toolNames(p service.Provider) []string {
	tools := p.Tools()
	names := make([]string, 0, len(tools))
	for _, tl := range tools {
		names = append(names, tl.Name)
	}
	return names
}

// TestDaemonRegistersFines checks that the production daemon registers the
// fines provider after health, as the catalog orders them.
func TestDaemonRegistersFines(t *testing.T) {
	providers := productionDeps().services()
	health, hi := providerByName(providers, "health")
	fines, fi := providerByName(providers, "fines")
	if health == nil || fines == nil {
		t.Fatalf("the daemon registers neither the health nor the fines provider of the catalog")
	}
	if !(hi < fi) {
		t.Errorf("fines is provider %d, health is %d: the catalog order is health before fines", fi, hi)
	}
	if got := fines.Origin(); got != "https://hoiatustrahv.politsei.ee" {
		t.Errorf("fines Origin() = %q, want %q", got, "https://hoiatustrahv.politsei.ee")
	}
	if got := len(fines.Endpoints()); got != 5 {
		t.Errorf("fines declares %d endpoint(s), want 5", got)
	}
	if got := len(fines.Tools()); got != 3 {
		t.Errorf("fines offers %d tool(s), want 3", got)
	}
}

// TestDaemonRegistersEesti checks that the production daemon registers the
// eesti provider after fines, with its tools.
func TestDaemonRegistersEesti(t *testing.T) {
	providers := productionDeps().services()
	eesti, ei := providerByName(providers, "eesti")
	fines, fi := providerByName(providers, "fines")
	if eesti == nil || fines == nil {
		t.Fatalf("the daemon registers neither the eesti nor the fines provider of the catalog")
	}
	if !(fi < ei) {
		t.Errorf("eesti is provider %d, fines is %d: the catalog order is fines before eesti", ei, fi)
	}
	if got := eesti.Name(); got != "eesti" {
		t.Errorf("the eesti provider answers the name %q", got)
	}
	if got := eesti.Origin(); got != "https://www.eesti.ee" {
		t.Errorf("eesti Origin() = %q, want %q", got, "https://www.eesti.ee")
	}
	if got := len(eesti.Endpoints()); got != 19 {
		t.Errorf("eesti declares %d endpoint(s), want 19", got)
	}
	tools := eesti.Tools()
	if len(tools) != 11 {
		t.Fatalf("eesti offers %d tool(s), want 11", len(tools))
	}
	wantTools := []string{
		"whoami", "registers", "data_use", "person", "documents", "vehicles",
		"real_estate", "health_insurance", "notary", "sick_leave", "tax_debt",
	}
	for i, name := range wantTools {
		if got := tools[i].Name; got != name {
			t.Errorf("eesti tool %d is %q, want %q", i, got, name)
		}
	}
}

// TestInvalidCatalogNoStart checks that a policy map which does not cover the
// provider list is refused before a worker ever runs: the daemon returns the
// error, reports no ready, and the stored session is left untouched — the
// portal sees not even the recovery request a started core would send.
func TestInvalidCatalogNoStart(t *testing.T) {
	p := fakeportal.New(t)
	dir := seedDir(t, func(st *store.Store) {
		seedLogin(t, p, st)
	})

	d := testDeps(p)
	// The stand-in for a catalog whose policies were compiled from another
	// provider list: the map covers none of the services this daemon runs.
	d.policies = func([]service.Provider) (map[string]tara.Policy, error) {
		return map[string]tara.Policy{}, nil
	}

	h := startRun(t, testConfig(dir), d)
	err := h.wait(t)
	h.requireNeverReady(t)
	if err == nil {
		t.Fatalf("run returned nil, want the refusal of a policy map that covers no service")
	}
	if code := tara.CodeOf(err); code != tara.CodeBadRequest {
		t.Errorf("run error code = %q, want %q", code, tara.CodeBadRequest)
	}
	if want := `bad_request: service "health" has no policy`; err.Error() != want {
		t.Errorf("run error = %v, want %q", err, want)
	}
	if got := p.Requests(); len(got) != 0 {
		t.Errorf("the portal recorded %d request(s) after the refused start, want none: a worker ran", len(got))
	}

	// The refused start leaves the state directory free again.
	st, oerr := store.Open(dir)
	if oerr != nil {
		t.Fatalf("opening the store after the refused start: %v", oerr)
	}
	st.Close()
}

// TestDaemonRejectsAnExtraPolicy checks the other direction of the exact
// cover: a policy for a service the provider list does not have refuses the
// start as well, and the invalid entry of the known service never reaches a
// worker either.
func TestDaemonRejectsAnExtraPolicy(t *testing.T) {
	p := fakeportal.New(t)
	dir := seedDir(t, func(st *store.Store) {
		seedLogin(t, p, st)
	})

	d := testDeps(p)
	d.policies = func([]service.Provider) (map[string]tara.Policy, error) {
		return map[string]tara.Policy{
			testService: {},
			"ghost":     {},
		}, nil
	}

	h := startRun(t, testConfig(dir), d)
	err := h.wait(t)
	h.requireNeverReady(t)
	if err == nil || err.Error() != `bad_request: policy for unknown service "ghost"` {
		t.Fatalf("run returned %v, want the refusal of the policy of an unknown service", err)
	}
	if got := p.Requests(); len(got) != 0 {
		t.Errorf("the portal recorded %d request(s) after the refused start, want none", len(got))
	}
}

// TestDaemonPassesProvidersToDashboard: the daemon hands the dashboard the same
// service providers it hands the router, so the grant form can offer their
// tools. Without them every grant would stay "All tools" and no tool row would
// ever appear.
func TestDaemonPassesProvidersToDashboard(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, testPrincipal)
	dir := seedDir(t, func(st *store.Store) {
		if err := st.SetAdminHash(e2eAdminHash, p.Clock.Now().Unix(), nil); err != nil {
			t.Fatalf("store.SetAdminHash: %v", err)
		}
		seedLogin(t, p, st)
	})

	h := startRun(t, testConfig(dir), testDeps(p))
	info := h.waitReady(t)
	d := newE2EDashboard(t, info.DashboardURL)
	d.login()

	grant := "health|" + store.GrantSelf
	tool := grant + "|whoami"
	deadline := time.Now().Add(fakeportal.WaitLimit)
	for {
		page := d.page("/tokens")
		if strings.Contains(page, `name="alltools" value="`+grant+`"`) {
			if !strings.Contains(page, `name="tool" value="`+tool+`"`) {
				t.Fatalf("the grant form has the All tools box but no Use row for the health tool %q", "whoami")
			}
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatal("the grant form offers no tools within the real-time wait limit after the daemon is ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

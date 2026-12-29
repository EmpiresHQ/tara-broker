package daemon

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

func countRequests(p *fakeportal.Portal, method, path string) int {
	count := 0
	for _, rec := range p.Requests() {
		if rec.Method == method && rec.Path == path {
			count++
		}
	}
	return count
}

// TestDaemonLockedStartKeepsStoredSessionAndUnlockRestores checks a locked
// daemon start uses no session, refuses logins with the fixed message, keeps
// the stored row, and restores it with one check after the dashboard unlocks.
func TestDaemonLockedStartKeepsStoredSessionAndUnlockRestores(t *testing.T) {
	p := fakeportal.New(t)
	p.SetTTL(3 * time.Hour)
	p.AddPerson(testPrincipalID, testPrincipal)
	var token string
	dir := seedDirAt(t, filepath.Join(ctlShortDir(t), "state"), func(st *store.Store) {
		token = seedToken(t, p, st)
		if err := st.SetServiceEnabled(testService, true, nil); err != nil {
			t.Fatalf("SetServiceEnabled: %v", err)
		}
		now := p.Clock.Now()
		value := p.NewSession(testPrincipalID)
		if err := st.SaveLogin(store.Principal{ID: testPrincipalID, Name: testPrincipal}, store.Session{
			Service: testService, UserAgent: tara.DefaultUserAgent,
			Cookies: []store.Cookie{{
				Name: "__Host-SESSION", Value: value, Domain: "portal.test",
				HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
				Expires: now.Add(3 * time.Hour).Unix(),
			}},
			ExpiresAt: now.Add(time.Hour).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
			Binding: "govsso",
		}); err != nil {
			t.Fatalf("SaveLogin: %v", err)
		}
	})
	var liveStore *store.Store
	d := testDepsWith(p, func(st *store.Store) { liveStore = st })
	d.unlockPassword = ""
	h := startRun(t, testConfig(dir), d)
	info := h.waitReady(t)
	p.ResetRequests()

	// Past the session's refresh point while still before its recorded expiry:
	// the locked worker must keep no session alive and send nothing.
	p.Clock.Advance(56 * time.Minute)
	if got := len(p.Requests()); got != 0 {
		t.Fatalf("locked daemon sent %d portal request(s), want none", got)
	}
	sock := filepath.Join(dir, "control.sock")
	resp, body := ctlDo(t, ctlUnixClient(sock), http.MethodGet, "/v1/services", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/services = %d, want 200", resp.StatusCode)
	}
	var services []struct {
		State         string `json:"state"`
		Locked        bool   `json:"locked"`
		LockedMessage string `json:"locked_message"`
	}
	if err := json.Unmarshal(body, &services); err != nil || len(services) != 1 {
		t.Fatalf("GET /v1/services did not parse: %v", err)
	}
	if !services[0].Locked || services[0].LockedMessage != store.LockedMessage {
		t.Fatalf("GET /v1/services locked=%v message=%q", services[0].Locked, services[0].LockedMessage)
	}
	if services[0].State == string(tara.StateConnected) {
		t.Fatal("locked daemon reports the service connected")
	}
	resp, body = ctlDo(t, ctlUnixClient(sock), http.MethodPost, "/v1/login/health", `{"method":"smartid-qr"}`)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(body), store.LockedMessage) {
		t.Fatalf("POST /v1/login/health while locked = %d %q, want 409 locked message", resp.StatusCode, string(body))
	}

	sess := connectMCP(t, info.MCPURL, token)
	res := callTool(t, sess, "call", map[string]any{"service": testService, "tool": "whoami"})
	if !res.IsError || !strings.Contains(mcpErrorText(t, res), store.LockedMessage) {
		t.Fatalf("MCP call while locked = %v, want locked message", res)
	}

	// The dashboard password opens the key, runs the takeover (already done)
	// and restores the stored session once.
	dash := newE2EDashboard(t, info.DashboardURL)
	dash.login()
	fakeportal.Eventually(t, func() bool {
		resp, body := ctlDo(t, ctlUnixClient(sock), http.MethodGet, "/v1/services", "")
		if resp.StatusCode != http.StatusOK {
			return false
		}
		var list []struct {
			State  string `json:"state"`
			Locked bool   `json:"locked"`
		}
		if json.Unmarshal(body, &list) != nil || len(list) != 1 {
			return false
		}
		return !list[0].Locked && list[0].State == string(tara.StateConnected)
	})
	if got := countRequests(p, http.MethodGet, "/sso/token-info"); got != 1 {
		t.Fatalf("unlock restored the session with %d portal check(s), want 1", got)
	}
	if liveStore == nil {
		t.Fatal("the test did not receive the live store")
	}
	row, err := liveStore.LoadSession(testService)
	if err != nil || len(row.Cookies) == 0 {
		t.Fatalf("LoadSession after unlock: %v", err)
	}
	res = callTool(t, sess, "call", map[string]any{"service": testService, "tool": "whoami"})
	if res.IsError {
		t.Fatalf("MCP call after unlock failed: %s", mcpErrorText(t, res))
	}
	if err := h.stop(t); err != nil {
		t.Fatalf("stop: %v", err)
	}
}

// TestCardLoopIdleWhenKeyLocked checks the automatic card loop makes no
// attempt while the data key is closed and resumes after it opens.
func TestCardLoopIdleWhenKeyLocked(t *testing.T) {
	clock := fakeportal.NewFakeClock(cardLoopStart)
	card := &fakeLoopCard{}
	broker := newFakeCardBroker(clock, "one")
	l, _ := newTestCardLoop(t, clock, broker, card, "one")
	var locked atomic.Bool
	locked.Store(true)
	l.keyLocked = locked.Load
	l.start()
	waitParkedDeadline(t, clock, 1)
	for i := 0; i < 3; i++ {
		clock.Advance(time.Minute)
		waitParkedDeadline(t, clock, 1)
	}
	if calls := broker.callsSnapshot(); len(calls) != 0 {
		t.Fatalf("a key-locked card loop made %d attempt(s), want none", len(calls))
	}
	locked.Store(false)
	clock.Advance(time.Minute)
	waitParkedDeadline(t, clock, 1)
	calls := broker.callsSnapshot()
	if len(calls) != 1 || calls[0].service != "one" {
		t.Fatalf("after unlock the loop made %d attempt(s), want one", len(calls))
	}
}

// TestSecondPasswordLoginWithConcurrentSessionSave checks a second password
// login while a session is active and a session save runs concurrently: no
// hang, no second portal check, and the live session is not replaced.
func TestSecondPasswordLoginWithConcurrentSessionSave(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(testPrincipalID, testPrincipal)
	var token string
	dir := seedDir(t, func(st *store.Store) {
		seedLogin(t, p, st)
		token = seedToken(t, p, st)
	})
	var liveStore *store.Store
	d := testDepsWith(p, func(st *store.Store) { liveStore = st })
	h := startRun(t, testConfig(dir), d)
	info := h.waitReady(t)
	sess := connectMCP(t, info.MCPURL, token)
	eventuallyConnected(t, sess)
	if got := countRequests(p, http.MethodGet, "/sso/token-info"); got != 1 {
		t.Fatalf("initial recovery checked the portal %d time(s), want 1", got)
	}
	if liveStore == nil {
		t.Fatal("the test did not receive the live store")
	}
	row, err := liveStore.LoadSession(testService)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	row.Cookies = []store.Cookie{{
		Name: "SESSION", Value: "synthetic-concurrent-save", Domain: "portal.test",
		HostOnly: true, Path: "/", Secure: true, HTTPOnly: true,
	}}
	row.ExpiresAt = p.Clock.Now().Add(time.Hour).Unix()
	row.RefreshedAt = p.Clock.Now().Unix()

	started := make(chan struct{})
	stop := make(chan struct{})
	saveErr := make(chan error, 1)
	go func() {
		close(started)
		for {
			select {
			case <-stop:
				saveErr <- nil
				return
			default:
			}
			if err := liveStore.UpdateSessionState(row); err != nil {
				saveErr <- err
				return
			}
		}
	}()
	<-started
	dash := newE2EDashboard(t, info.DashboardURL)
	dash.login()
	close(stop)
	select {
	case err := <-saveErr:
		if err != nil {
			t.Fatalf("concurrent session save: %v", err)
		}
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("concurrent session save hung during the second password login")
	}
	if got := countRequests(p, http.MethodGet, "/sso/token-info"); got != 1 {
		t.Fatalf("second password login checked the active session again: %d checks", got)
	}
	res := callTool(t, sess, "call", map[string]any{"service": testService, "tool": "whoami"})
	if res.IsError {
		t.Fatalf("the active session was replaced or lost after the second login: %s", mcpErrorText(t, res))
	}
	if err := h.stop(t); err != nil {
		t.Fatalf("stop: %v", err)
	}
}

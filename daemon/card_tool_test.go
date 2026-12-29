package daemon

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

func seedCardToolDaemon(t *testing.T, p *fakeportal.Portal, certDER []byte, pin string, damage bool, extraTokens int, adminHash string) (string, []string) {
	t.Helper()
	tokens := make([]string, 0, 1+extraTokens)
	dir := seedDir(t, func(st *store.Store) {
		p.AddPerson(cardLoopPersonCode, cardLoopPersonName)
		p.SetCard(cardLoopPersonCode, certDER)
		if adminHash != "" {
			if _, err := st.InitAdminHashWithKey(adminHash, e2eAdminPassword, 1000, p.Clock.Now().Unix(), nil); err != nil {
				t.Fatalf("InitAdminHashWithKey: %v", err)
			}
		}
		if err := st.SetServiceEnabled("health", true, nil); err != nil {
			t.Fatalf("SetServiceEnabled: %v", err)
		}
		now := p.Clock.Now().Unix()
		err := st.SaveLogin(store.Principal{ID: cardLoopPersonCode, Name: cardLoopPersonName}, store.Session{
			Service: "health", UserAgent: tara.DefaultUserAgent, Cookies: []store.Cookie{},
			ExpiresAt: now + 3600, RefreshedAt: now, CreatedAt: now,
			LoginPerson: true, EnrollCard: true,
		})
		if err != nil {
			t.Fatalf("SaveLogin: %v", err)
		}
		if err := st.DeleteSession("health"); err != nil {
			t.Fatalf("DeleteSession: %v", err)
		}
		if err := st.SetCardEnabled("health", true, nil); err != nil {
			t.Fatalf("SetCardEnabled: %v", err)
		}
		if pin != "" {
			seedStoredCardPIN(t, st, pin)
		}
		if damage {
			if err := st.SetCardPIN("tbenc:v1:AAAA", now); err != nil {
				t.Fatalf("SetCardPIN damaged: %v", err)
			}
		}
		for i := 0; i < 1+extraTokens; i++ {
			token, hash, err := tara.NewAgentToken()
			if err != nil {
				t.Fatalf("NewAgentToken: %v", err)
			}
			if _, err := st.CreateTokenWithAccess("card-assistant-"+string(rune('a'+i)), hash, store.Access{
				Grants: []store.Grant{{
					Service: "health", PrincipalID: cardLoopPersonCode, ActorID: cardLoopPersonCode,
				}},
				MayLogin: false,
			}, now, nil); err != nil {
				t.Fatalf("CreateTokenWithAccess: %v", err)
			}
			tokens = append(tokens, token)
		}
	})
	return dir, tokens
}

func cardMCPText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res == nil || len(res.Content) != 1 {
		t.Fatal("the tool result has no single text content")
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("the answer's content is %T, want *mcp.TextContent", res.Content[0])
	}
	return text.Text
}

type cardToolReply struct {
	res *mcp.CallToolResult
	err error
}

// finishedCardLogins counts the assistant card logins that have already closed
// their completion audit row.
func finishedCardLogins(t *testing.T, st *store.Store) int {
	t.Helper()
	if st == nil {
		return 0
	}
	rows, err := st.AuditList(0, 200)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	n := 0
	for _, row := range rows {
		if row.Tool == "login-with-card-complete" && row.Outcome != "pending" {
			n++
		}
	}
	return n
}

// advanceWhenWaiting moves the fake clock by one poll when a timer is waiting
// within that poll from now.
func advanceWhenWaiting(clock *fakeportal.FakeClock) {
	now := clock.Now()
	limit := now.Add(tara.LoginPoll)
	for _, due := range clock.PendingDeadlines() {
		if due.After(now) && !due.After(limit) {
			clock.Advance(tara.LoginPoll)
			return
		}
	}
}

// awaitCardToolReply waits for one login_with_card reply without moving the
// fake clock while a real card login is still running. Once the login has
// finished, it advances the clock by one poll when the router is waiting on it.
func awaitCardToolReply(t *testing.T, clock *fakeportal.FakeClock, st *store.Store, before int, ch <-chan cardToolReply) cardToolReply {
	t.Helper()
	deadline := time.Now().Add(fakeportal.WaitLimit)
	for {
		select {
		case r := <-ch:
			return r
		default:
		}
		if st != nil && finishedCardLogins(t, st) > before {
			advanceWhenWaiting(clock)
		}
		if !time.Now().Before(deadline) {
			t.Fatal("login_with_card did not answer within the real-time wait limit")
		}
		time.Sleep(time.Millisecond)
	}
}

func callCardToolAdvancing(t *testing.T, sess *mcp.ClientSession, p *fakeportal.Portal, st *store.Store) *mcp.CallToolResult {
	t.Helper()
	before := finishedCardLogins(t, st)
	ch := make(chan cardToolReply, 1)
	go func() {
		res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "login_with_card", Arguments: map[string]any{"service": "health"},
		})
		ch <- cardToolReply{res, err}
	}()
	r := awaitCardToolReply(t, p.Clock, st, before, ch)
	if r.err != nil {
		t.Fatalf("login_with_card call failed: %v", r.err)
	}
	if r.res == nil {
		t.Fatal("login_with_card returned no result")
	}
	return r.res
}

// callCardToolInProgress ends the tool's wait window while the login is held
// and returns the in-progress answer.
func callCardToolInProgress(t *testing.T, sess *mcp.ClientSession, p *fakeportal.Portal) *mcp.CallToolResult {
	t.Helper()
	ch := make(chan cardToolReply, 1)
	go func() {
		res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "login_with_card", Arguments: map[string]any{"service": "health"},
		})
		ch <- cardToolReply{res, err}
	}()
	deadline := time.Now().Add(fakeportal.WaitLimit)
	for {
		select {
		case r := <-ch:
			if r.err != nil {
				t.Fatalf("login_with_card call failed: %v", r.err)
			}
			if r.res == nil {
				t.Fatal("login_with_card returned no result")
			}
			return r.res
		default:
		}
		advanceWhenWaiting(p.Clock)
		if !time.Now().Before(deadline) {
			t.Fatal("login_with_card did not answer within the real-time wait limit")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestLoginWithCardDaemonSuccessAndNoSecrets(t *testing.T) {
	_, certDER, keyDER := newCardLoopTestKey(t)
	p := fakeportal.New(t)
	p.TARAURL = "https://tara.ria.ee"
	dir, tokens := seedCardToolDaemon(t, p, certDER, cardLoopPIN, false, 0, e2eAdminHash)
	callsPath := writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
	helper := fakeCardHelperPath(t)
	var liveStore *store.Store
	var logs syncLogBuffer
	h := startRun(t, Config{
		StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
		CardHelper: helper,
	}, cardDaemonDeps(p, &logs, func(st *store.Store) { liveStore = st }))
	info := h.waitReady(t)
	sess := connectMCP(t, info.MCPURL, tokens[0])
	res := callCardToolAdvancing(t, sess, p, liveStore)
	if res.IsError {
		t.Fatalf("login_with_card failed: %s", cardMCPText(t, res))
	}
	if got := cardMCPText(t, res); !strings.Contains(got, `"connected"`) {
		t.Fatalf("login_with_card answer = %q, want connected", got)
	}
	if fakeCardHelperCallCount(callsPath) != 1 {
		t.Fatalf("helper calls = %d, want 1", fakeCardHelperCallCount(callsPath))
	}
	cs, err := liveStore.CardState("health")
	if err != nil || cs.State != "enrolled" || cs.Stop != "" {
		t.Fatalf("card state after success = %+v, %v", cs, err)
	}
	if _, err := liveStore.LoadSession("health"); err != nil {
		t.Fatalf("success stored no session: %v", err)
	}
	rows, err := liveStore.AuditList(0, 200)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	callRows := 0
	for _, row := range rows {
		if row.Tool == "login_with_card" {
			callRows++
			if row.Service != "health" || row.Outcome != "connected" {
				t.Errorf("call audit row = %q/%q/%q", row.Agent, row.Service, row.Outcome)
			}
		}
		for _, field := range []string{row.Agent, row.Service, row.Tool, row.RequestedActor, row.VerifiedActor, row.Outcome} {
			if strings.Contains(field, cardLoopPIN) || strings.Contains(field, cardLoopPersonCode) {
				t.Fatal("an audit row contains the PIN or personal code")
			}
		}
	}
	if callRows != 1 {
		t.Fatalf("login_with_card audit rows = %d, want 1", callRows)
	}
	if strings.Contains(logs.String(), cardLoopPIN) || strings.Contains(logs.String(), cardLoopPersonCode) {
		t.Fatal("the daemon log contains the PIN or personal code")
	}
	if err := h.stop(t); err != nil {
		t.Fatalf("daemon stop: %v", err)
	}
}

func TestLoginWithCardDaemonMissingOrUnreadablePIN(t *testing.T) {
	for _, tc := range []struct {
		name   string
		pin    string
		damage bool
		want   string
	}{
		{"missing", "", false, "no usable ID card PIN1 is stored"},
		{"deleted", "", false, "no usable ID card PIN1 is stored"},
		{"key failure", "", true, "the stored ID card PIN1 cannot be used"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, certDER, keyDER := newCardLoopTestKey(t)
			p := fakeportal.New(t)
			p.TARAURL = "https://tara.ria.ee"
			pin := tc.pin
			if tc.name == "deleted" {
				pin = cardLoopPIN
			}
			dir, tokens := seedCardToolDaemon(t, p, certDER, pin, tc.damage, 0, e2eAdminHash)
			if tc.name == "deleted" {
				st, err := store.Open(dir)
				if err != nil {
					t.Fatalf("Open: %v", err)
				}
				if err := st.DeleteCardPIN(); err != nil {
					t.Fatalf("DeleteCardPIN: %v", err)
				}
				_ = st.Close()
			}
			callsPath := writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
			helper := fakeCardHelperPath(t)
			var logs syncLogBuffer
			h := startRun(t, Config{
				StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
				CardHelper: helper,
			}, cardDaemonDeps(p, &logs, nil))
			info := h.waitReady(t)
			sess := connectMCP(t, info.MCPURL, tokens[0])
			res := callCardToolAdvancing(t, sess, p, nil)
			if !res.IsError || !strings.Contains(cardMCPText(t, res), tc.want) {
				t.Fatalf("answer = %q, want an error containing %q", cardMCPText(t, res), tc.want)
			}
			if fakeCardHelperCallCount(callsPath) != 0 {
				t.Fatalf("helper calls = %d, want 0", fakeCardHelperCallCount(callsPath))
			}
			if err := h.stop(t); err != nil {
				t.Fatalf("daemon stop: %v", err)
			}
		})
	}

	t.Run("mismatched data key", func(t *testing.T) {
		_, certDER, keyDER := newCardLoopTestKey(t)
		p := fakeportal.New(t)
		p.TARAURL = "https://tara.ria.ee"
		dir, tokens := seedCardToolDaemon(t, p, certDER, cardLoopPIN, false, 0, e2eAdminHash)
		st, err := store.Open(dir)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		keys := store.NewKeyring(st, p.Clock.Now, 1000, func(_, pw string) bool { return pw == e2eAdminPassword })
		if res := keys.Unlock(e2eAdminPassword); res.Status != store.UnlockUnlocked {
			t.Fatalf("unlocking the seeded keyring = %q", res.Status)
		}
		if err := keys.CreateNewKey(e2eAdminPassword); err != nil {
			t.Fatalf("CreateNewKey: %v", err)
		}
		if err := st.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		callsPath := writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
		helper := fakeCardHelperPath(t)
		var logs syncLogBuffer
		h := startRun(t, Config{
			StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
			CardHelper: helper,
		}, cardDaemonDeps(p, &logs, nil))
		info := h.waitReady(t)
		sess := connectMCP(t, info.MCPURL, tokens[0])
		res := callCardToolAdvancing(t, sess, p, nil)
		if !res.IsError || !strings.Contains(cardMCPText(t, res), "the stored ID card PIN1 cannot be used") {
			t.Fatalf("mismatched key answer = %q", cardMCPText(t, res))
		}
		if fakeCardHelperCallCount(callsPath) != 0 {
			t.Fatalf("helper calls with a mismatched key = %d, want 0", fakeCardHelperCallCount(callsPath))
		}
		if err := h.stop(t); err != nil {
			t.Fatalf("daemon stop: %v", err)
		}
	})
}

func TestLoginWithCardDaemonLockedAndBusy(t *testing.T) {
	t.Run("broker locked", func(t *testing.T) {
		_, certDER, keyDER := newCardLoopTestKey(t)
		p := fakeportal.New(t)
		p.TARAURL = "https://tara.ria.ee"
		dir, tokens := seedCardToolDaemon(t, p, certDER, cardLoopPIN, false, 0, e2eAdminHash)
		callsPath := writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
		helper := fakeCardHelperPath(t)
		d := cardDaemonDeps(p, &syncLogBuffer{}, nil)
		d.unlockPassword = ""
		h := startRun(t, Config{
			StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
			CardHelper: helper,
		}, d)
		info := h.waitReady(t)
		sess := connectMCP(t, info.MCPURL, tokens[0])
		res := callCardToolAdvancing(t, sess, p, nil)
		if !res.IsError || !strings.Contains(cardMCPText(t, res), store.LockedMessage) {
			t.Fatalf("locked answer = %q, want locked message", cardMCPText(t, res))
		}
		if fakeCardHelperCallCount(callsPath) != 0 {
			t.Fatal("a locked broker ran the card helper")
		}
		if err := h.stop(t); err != nil {
			t.Fatalf("daemon stop: %v", err)
		}
	})

	t.Run("card lock file", func(t *testing.T) {
		_, certDER, keyDER := newCardLoopTestKey(t)
		p := fakeportal.New(t)
		p.TARAURL = "https://tara.ria.ee"
		dir, tokens := seedCardToolDaemon(t, p, certDER, cardLoopPIN, false, 0, e2eAdminHash)
		if err := os.WriteFile(filepath.Join(dir, cardLockName), []byte("tara-brokerd\n"), 0o600); err != nil {
			t.Fatalf("writing card lock: %v", err)
		}
		callsPath := writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
		helper := fakeCardHelperPath(t)
		var logs syncLogBuffer
		h := startRun(t, Config{
			StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
			CardHelper: helper,
		}, cardDaemonDeps(p, &logs, nil))
		info := h.waitReady(t)
		sess := connectMCP(t, info.MCPURL, tokens[0])
		res := callCardToolAdvancing(t, sess, p, nil)
		if !res.IsError || !strings.Contains(cardMCPText(t, res), "the ID card is locked") {
			t.Fatalf("locked card answer = %q", cardMCPText(t, res))
		}
		if fakeCardHelperCallCount(callsPath) != 0 {
			t.Fatal("a locked card ran the helper")
		}
		if err := h.stop(t); err != nil {
			t.Fatalf("daemon stop: %v", err)
		}
	})

	t.Run("busy guard", func(t *testing.T) {
		_, certDER, keyDER := newCardLoopTestKey(t)
		p := fakeportal.New(t)
		p.TARAURL = "https://tara.ria.ee"
		dir, tokens := seedCardToolDaemon(t, p, certDER, cardLoopPIN, false, 0, e2eAdminHash)
		release, err := acquireCardGuard(filepath.Join(dir, cardGuardName))
		if err != nil {
			t.Fatalf("acquireCardGuard: %v", err)
		}
		defer release()
		callsPath := writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
		helper := fakeCardHelperPath(t)
		var logs syncLogBuffer
		h := startRun(t, Config{
			StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
			CardHelper: helper,
		}, cardDaemonDeps(p, &logs, nil))
		info := h.waitReady(t)
		sess := connectMCP(t, info.MCPURL, tokens[0])
		res := callCardToolAdvancing(t, sess, p, nil)
		if !res.IsError || !strings.Contains(cardMCPText(t, res), "the card is busy") {
			t.Fatalf("busy answer = %q", cardMCPText(t, res))
		}
		if fakeCardHelperCallCount(callsPath) != 0 {
			t.Fatal("a busy card ran the helper")
		}
		if err := h.stop(t); err != nil {
			t.Fatalf("daemon stop: %v", err)
		}
	})
}

func TestLoginWithCardDaemonWrongPINStopsAllLaterAttempts(t *testing.T) {
	_, certDER, keyDER := newCardLoopTestKey(t)
	p := fakeportal.New(t)
	p.TARAURL = "https://tara.ria.ee"
	dir, tokens := seedCardToolDaemon(t, p, certDER, cardLoopPIN, false, 1, e2eAdminHash)
	callsPath := writeFakeCardHelperConfig(t, dir, "wrong_pin", certDER, keyDER)
	helper := fakeCardHelperPath(t)
	var liveStore *store.Store
	var logs syncLogBuffer
	d := cardDaemonDeps(p, &logs, func(st *store.Store) { liveStore = st })
	h := startRun(t, Config{
		StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
		CardHelper: helper,
	}, d)
	info := h.waitReady(t)
	sess := connectMCP(t, info.MCPURL, tokens[0])
	first := callCardToolAdvancing(t, sess, p, liveStore)
	if !first.IsError || !strings.Contains(cardMCPText(t, first), "PIN1 was wrong") {
		t.Fatalf("wrong PIN answer = %q", cardMCPText(t, first))
	}
	if fakeCardHelperCallCount(callsPath) != 1 {
		t.Fatalf("helper calls after wrong PIN = %d, want 1", fakeCardHelperCallCount(callsPath))
	}
	cs, err := liveStore.CardState("health")
	if err != nil || cs.State != "suspended" || cs.Stop != "wrong_pin" {
		t.Fatalf("card state after wrong PIN = %+v, %v", cs, err)
	}
	sess2 := connectMCP(t, info.MCPURL, tokens[1])
	second := callCardToolAdvancing(t, sess2, p, liveStore)
	if !second.IsError || !strings.Contains(cardMCPText(t, second), "suspended") {
		t.Fatalf("later attempt answer = %q, want suspended reason", cardMCPText(t, second))
	}
	if fakeCardHelperCallCount(callsPath) != 1 {
		t.Fatalf("later attempt ran helper: calls = %d", fakeCardHelperCallCount(callsPath))
	}
	if err := h.stop(t); err != nil {
		t.Fatalf("daemon stop: %v", err)
	}

	// Restart: the durable stop still refuses every token.
	h2 := startRun(t, Config{
		StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
		CardHelper: helper,
	}, cardDaemonDeps(p, &syncLogBuffer{}, nil))
	info2 := h2.waitReady(t)
	sess3 := connectMCP(t, info2.MCPURL, tokens[0])
	third := callCardToolAdvancing(t, sess3, p, nil)
	if !third.IsError || !strings.Contains(cardMCPText(t, third), "suspended") {
		t.Fatalf("after restart answer = %q, want suspended reason", cardMCPText(t, third))
	}
	if fakeCardHelperCallCount(callsPath) != 1 {
		t.Fatalf("restart ran helper: calls = %d", fakeCardHelperCallCount(callsPath))
	}
	if err := h2.stop(t); err != nil {
		t.Fatalf("restart stop: %v", err)
	}
}

func TestLoginWithCardDaemonRecoveringDeadStoredSession(t *testing.T) {
	_, certDER, keyDER := newCardLoopTestKey(t)
	p := fakeportal.New(t)
	p.TARAURL = "https://tara.ria.ee"
	var token string
	dir := seedDir(t, func(st *store.Store) {
		p.AddPerson(cardLoopPersonCode, cardLoopPersonName)
		p.SetCard(cardLoopPersonCode, certDER)
		if _, err := st.InitAdminHashWithKey(e2eAdminHash, e2eAdminPassword, 1000, p.Clock.Now().Unix(), nil); err != nil {
			t.Fatalf("InitAdminHashWithKey: %v", err)
		}
		if err := st.SetServiceEnabled("health", true, nil); err != nil {
			t.Fatalf("SetServiceEnabled: %v", err)
		}
		now := p.Clock.Now()
		value := p.NewSession(cardLoopPersonCode)
		p.Expire(value)
		err := st.SaveLogin(store.Principal{ID: cardLoopPersonCode, Name: cardLoopPersonName}, store.Session{
			Service: "health", UserAgent: tara.DefaultUserAgent,
			Cookies: []store.Cookie{{
				Name: "__Host-SESSION", Value: value, Domain: "portal.test",
				HostOnly: true, Path: "/", Secure: true, HTTPOnly: true, Expires: now.Add(time.Hour).Unix(),
			}},
			ExpiresAt: now.Add(time.Hour).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
			LoginPerson: true, EnrollCard: true,
		})
		if err != nil {
			t.Fatalf("SaveLogin: %v", err)
		}
		if err := st.SetCardEnabled("health", true, nil); err != nil {
			t.Fatalf("SetCardEnabled: %v", err)
		}
		seedStoredCardPIN(t, st, cardLoopPIN)
		var hash []byte
		token, hash, err = tara.NewAgentToken()
		if err != nil {
			t.Fatalf("NewAgentToken: %v", err)
		}
		if _, err := st.CreateTokenWithAccess("recover-card", hash, store.Access{
			Grants: []store.Grant{{
				Service: "health", PrincipalID: cardLoopPersonCode, ActorID: cardLoopPersonCode,
			}},
			MayLogin: false,
		}, now.Unix(), nil); err != nil {
			t.Fatalf("CreateTokenWithAccess: %v", err)
		}
	})
	callsPath := writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
	release := p.Hold(http.MethodGet, "/sso/token-info")
	t.Cleanup(release)
	helper := fakeCardHelperPath(t)
	var liveStore *store.Store
	h := startRun(t, Config{
		StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
		CardHelper: helper,
	}, cardDaemonDeps(p, &syncLogBuffer{}, func(st *store.Store) { liveStore = st }))
	info := h.waitReady(t)
	sess := connectMCP(t, info.MCPURL, token)
	p.WaitRequest(t, http.MethodGet, "/sso/token-info")

	before := finishedCardLogins(t, liveStore)
	ch := make(chan cardToolReply, 1)
	go func() {
		res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "login_with_card", Arguments: map[string]any{"service": "health"},
		})
		ch <- cardToolReply{res, err}
	}()
	fakeportal.Eventually(t, func() bool {
		if liveStore == nil {
			return false
		}
		rows, err := liveStore.AuditList(0, 50)
		if err != nil {
			return false
		}
		for _, row := range rows {
			if row.Tool == "login_with_card" {
				return true
			}
		}
		return false
	})
	release()
	waitCardCondition(t, func() bool {
		if fakeCardHelperCallCount(callsPath) != 1 {
			return false
		}
		_, err := liveStore.LoadSession("health")
		return err == nil
	})
	got := awaitCardToolReply(t, p.Clock, liveStore, before, ch)
	if got.err != nil {
		t.Fatalf("login_with_card call failed: %v", got.err)
	}
	if got.res == nil || got.res.IsError {
		t.Fatalf("login_with_card answer = %q", cardMCPText(t, got.res))
	}
	if !strings.Contains(cardMCPText(t, got.res), `"connected"`) {
		t.Fatalf("login_with_card answer = %q, want connected", cardMCPText(t, got.res))
	}
	if fakeCardHelperCallCount(callsPath) != 1 {
		t.Fatalf("helper calls = %d, want 1", fakeCardHelperCallCount(callsPath))
	}
	if err := h.stop(t); err != nil {
		t.Fatalf("daemon stop: %v", err)
	}
}

func TestLoginWithCardDaemonTerminalFailureAfterInProgress(t *testing.T) {
	_, certDER, keyDER := newCardLoopTestKey(t)
	p := fakeportal.New(t)
	p.TARAURL = "https://tara.ria.ee"
	dir, tokens := seedCardToolDaemon(t, p, certDER, cardLoopPIN, false, 1, e2eAdminHash)
	callsPath := writeFakeCardHelperConfig(t, dir, "wrong_pin", certDER, keyDER)
	release := p.Hold(http.MethodPost, "/auth/id/init")
	t.Cleanup(release)
	helper := fakeCardHelperPath(t)
	var liveStore *store.Store
	h := startRun(t, Config{
		StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
		CardHelper: helper,
	}, cardDaemonDeps(p, &syncLogBuffer{}, func(st *store.Store) { liveStore = st }))
	info := h.waitReady(t)
	sess := connectMCP(t, info.MCPURL, tokens[0])
	res := callCardToolInProgress(t, sess, p)
	if res.IsError || !strings.Contains(cardMCPText(t, res), `"in_progress"`) {
		t.Fatalf("held attempt answer = %q, want in_progress", cardMCPText(t, res))
	}
	release()
	waitCardCondition(t, func() bool {
		if liveStore == nil {
			return false
		}
		cs, err := liveStore.CardState("health")
		return err == nil && cs.State == "suspended" && cs.Stop == "wrong_pin" &&
			fakeCardHelperCallCount(callsPath) == 1
	})
	if _, err := liveStore.LoadSession("health"); err == nil {
		t.Fatal("a terminal failure after in_progress published a session")
	}
	if err := h.stop(t); err != nil {
		t.Fatalf("daemon stop: %v", err)
	}

	// The durable stop remains after a restart and still refuses a later token.
	h2 := startRun(t, Config{
		StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
		CardHelper: helper,
	}, cardDaemonDeps(p, &syncLogBuffer{}, nil))
	info2 := h2.waitReady(t)
	sess2 := connectMCP(t, info2.MCPURL, tokens[1])
	later := callCardToolAdvancing(t, sess2, p, nil)
	if !later.IsError || !strings.Contains(cardMCPText(t, later), "suspended") {
		t.Fatalf("after restart answer = %q, want suspended reason", cardMCPText(t, later))
	}
	if fakeCardHelperCallCount(callsPath) != 1 {
		t.Fatalf("after restart helper calls = %d, want 1", fakeCardHelperCallCount(callsPath))
	}
	if err := h2.stop(t); err != nil {
		t.Fatalf("restart stop: %v", err)
	}
}

func TestLoginWithCardAbsentWithoutCompatibleHelper(t *testing.T) {
	_, certDER, _ := newCardLoopTestKey(t)
	p := fakeportal.New(t)
	p.TARAURL = "https://tara.ria.ee"
	dir, tokens := seedCardToolDaemon(t, p, certDER, cardLoopPIN, false, 0, e2eAdminHash)
	helper := writeFakeCardHelper(t, "1\\n", "")
	var logs syncLogBuffer
	h := startRun(t, Config{
		StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
		CardHelper: helper,
	}, cardDaemonDeps(p, &logs, nil))
	info := h.waitReady(t)
	sess := connectMCP(t, info.MCPURL, tokens[0])
	res, err := sess.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range res.Tools {
		if tool.Name == "login_with_card" {
			t.Fatal("login_with_card was offered without a compatible helper")
		}
	}
	if err := h.stop(t); err != nil {
		t.Fatalf("daemon stop: %v", err)
	}
}

func seedDaemonConnectedCardSession(t *testing.T, p *fakeportal.Portal, certDER []byte, pin string) (string, string, string) {
	t.Helper()
	var token, sessionValue string
	dir := seedDir(t, func(st *store.Store) {
		p.AddPerson(cardLoopPersonCode, cardLoopPersonName)
		p.SetCard(cardLoopPersonCode, certDER)
		if _, err := st.InitAdminHashWithKey(e2eAdminHash, e2eAdminPassword, 1000, p.Clock.Now().Unix(), nil); err != nil {
			t.Fatalf("InitAdminHashWithKey: %v", err)
		}
		if err := st.SetServiceEnabled("health", true, nil); err != nil {
			t.Fatalf("SetServiceEnabled: %v", err)
		}
		now := p.Clock.Now()
		sessionValue = p.NewSession(cardLoopPersonCode)
		err := st.SaveLogin(store.Principal{ID: cardLoopPersonCode, Name: cardLoopPersonName}, store.Session{
			Service: "health", UserAgent: tara.DefaultUserAgent,
			Cookies: []store.Cookie{{
				Name: "__Host-SESSION", Value: sessionValue, Domain: "portal.test",
				HostOnly: true, Path: "/", Secure: true, HTTPOnly: true, Expires: now.Add(time.Hour).Unix(),
			}},
			ExpiresAt: now.Add(time.Hour).Unix(), RefreshedAt: now.Unix(), CreatedAt: now.Unix(),
			LoginPerson: true, EnrollCard: true,
		})
		if err != nil {
			t.Fatalf("SaveLogin: %v", err)
		}
		if err := st.SetCardEnabled("health", true, nil); err != nil {
			t.Fatalf("SetCardEnabled: %v", err)
		}
		if pin != "" {
			seedStoredCardPIN(t, st, pin)
		}
		var hash []byte
		token, hash, err = tara.NewAgentToken()
		if err != nil {
			t.Fatalf("NewAgentToken: %v", err)
		}
		if _, err := st.CreateTokenWithAccess("connected-card", hash, store.Access{
			Grants: []store.Grant{{
				Service: "health", PrincipalID: cardLoopPersonCode, ActorID: cardLoopPersonCode,
			}},
			MayLogin: false,
		}, now.Unix(), nil); err != nil {
			t.Fatalf("CreateTokenWithAccess: %v", err)
		}
	})
	return dir, token, sessionValue
}

func TestLoginWithCardDaemonConnectedSessionVerification(t *testing.T) {
	t.Run("live session without stored PIN answers connected after portal check", func(t *testing.T) {
		_, certDER, keyDER := newCardLoopTestKey(t)
		p := fakeportal.New(t)
		p.TARAURL = "https://tara.ria.ee"
		dir, token, _ := seedDaemonConnectedCardSession(t, p, certDER, "")
		callsPath := writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
		helper := fakeCardHelperPath(t)
		var liveStore *store.Store
		h := startRun(t, Config{
			StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
			CardHelper: helper,
		}, cardDaemonDeps(p, &syncLogBuffer{}, func(st *store.Store) { liveStore = st }))
		info := h.waitReady(t)
		sess := connectMCP(t, info.MCPURL, token)
		eventuallyConnected(t, sess)
		p.ResetRequests()
		res := callCardToolAdvancing(t, sess, p, liveStore)
		if res.IsError || !strings.Contains(cardMCPText(t, res), `"connected"`) {
			t.Fatalf("live connected answer = %q", cardMCPText(t, res))
		}
		if cardLoopRequestCount(p, http.MethodGet, "/sso/token-info") == 0 {
			t.Fatal("the connected answer skipped the portal session check")
		}
		if fakeCardHelperCallCount(callsPath) != 0 {
			t.Fatal("a live session ran the card helper")
		}
		if err := h.stop(t); err != nil {
			t.Fatalf("daemon stop: %v", err)
		}
	})

	t.Run("expired portal reply does not short-circuit connected", func(t *testing.T) {
		_, certDER, keyDER := newCardLoopTestKey(t)
		p := fakeportal.New(t)
		p.TARAURL = "https://tara.ria.ee"
		dir, token, sessionValue := seedDaemonConnectedCardSession(t, p, certDER, cardLoopPIN)
		callsPath := writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
		helper := fakeCardHelperPath(t)
		var liveStore *store.Store
		h := startRun(t, Config{
			StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
			CardHelper: helper,
		}, cardDaemonDeps(p, &syncLogBuffer{}, func(st *store.Store) { liveStore = st }))
		info := h.waitReady(t)
		sess := connectMCP(t, info.MCPURL, token)
		eventuallyConnected(t, sess)
		p.ResetRequests()
		p.Expire(sessionValue)
		res := callCardToolAdvancing(t, sess, p, liveStore)
		if res.IsError || !strings.Contains(cardMCPText(t, res), `"connected"`) {
			t.Fatalf("expired-then-card answer = %q", cardMCPText(t, res))
		}
		if cardLoopRequestCount(p, http.MethodGet, "/sso/token-info") == 0 {
			t.Fatal("an expired connected session was not checked with the portal")
		}
		if fakeCardHelperCallCount(callsPath) != 1 {
			t.Fatalf("card helper calls after expired reply = %d, want 1", fakeCardHelperCallCount(callsPath))
		}
		if err := h.stop(t); err != nil {
			t.Fatalf("daemon stop: %v", err)
		}
	})

	t.Run("transient portal reply returns fixed reason without signing", func(t *testing.T) {
		_, certDER, keyDER := newCardLoopTestKey(t)
		p := fakeportal.New(t)
		p.TARAURL = "https://tara.ria.ee"
		dir, token, _ := seedDaemonConnectedCardSession(t, p, certDER, cardLoopPIN)
		callsPath := writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
		helper := fakeCardHelperPath(t)
		var liveStore *store.Store
		h := startRun(t, Config{
			StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
			CardHelper: helper,
		}, cardDaemonDeps(p, &syncLogBuffer{}, func(st *store.Store) { liveStore = st }))
		info := h.waitReady(t)
		sess := connectMCP(t, info.MCPURL, token)
		eventuallyConnected(t, sess)
		p.ResetRequests()
		p.FailNext(http.MethodGet, "/sso/token-info", http.StatusInternalServerError, "")
		res := callCardToolAdvancing(t, sess, p, liveStore)
		if !res.IsError || !strings.Contains(cardMCPText(t, res), "could not be checked") {
			t.Fatalf("transient connected answer = %q", cardMCPText(t, res))
		}
		if cardLoopRequestCount(p, http.MethodGet, "/sso/token-info") == 0 {
			t.Fatal("a transient connected reply was not checked with the portal")
		}
		if fakeCardHelperCallCount(callsPath) != 0 {
			t.Fatal("a transient session check ran the card helper")
		}
		if err := h.stop(t); err != nil {
			t.Fatalf("daemon stop: %v", err)
		}
	})
}

func TestLoginWithCardDaemonInternalHelperReplySuspends(t *testing.T) {
	_, certDER, _ := newCardLoopTestKey(t)
	p := fakeportal.New(t)
	p.TARAURL = "https://tara.ria.ee"
	dir, tokens := seedCardToolDaemon(t, p, certDER, cardLoopPIN, false, 0, e2eAdminHash)
	callsPath := filepath.Join(dir, "helper.calls")
	helper := writeFakeCardHelper(t, "2\\n",
		"printf 'call\\n' >> "+shq(callsPath)+"\n"+
			"printf '%s\\n' '{\"error\":\"internal\"}'\n"+
			"exit 1\n")
	var liveStore *store.Store
	h := startRun(t, Config{
		StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
		CardHelper: helper,
	}, cardDaemonDeps(p, &syncLogBuffer{}, func(st *store.Store) { liveStore = st }))
	info := h.waitReady(t)
	sess := connectMCP(t, info.MCPURL, tokens[0])
	res := callCardToolAdvancing(t, sess, p, liveStore)
	if !res.IsError {
		t.Fatalf("internal helper reply answered success: %q", cardMCPText(t, res))
	}
	cs, err := liveStore.CardState("health")
	if err != nil || cs.State != "suspended" || cs.Stop != "ambiguous_proof" || cs.LastResult != "internal" {
		t.Fatalf("card state after internal helper reply = %+v, %v", cs, err)
	}
	if _, err := liveStore.LoadSession("health"); err == nil {
		t.Fatal("an internal helper reply stored a session")
	}
	if data, rerr := os.ReadFile(callsPath); rerr != nil || strings.Count(string(data), "call\n") != 1 {
		t.Fatalf("helper calls after internal reply: data=%q err=%v", string(data), rerr)
	}
	if err := h.stop(t); err != nil {
		t.Fatalf("daemon stop: %v", err)
	}

	h2 := startRun(t, Config{
		StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
		CardHelper: helper,
	}, cardDaemonDeps(p, &syncLogBuffer{}, nil))
	info2 := h2.waitReady(t)
	sess2 := connectMCP(t, info2.MCPURL, tokens[0])
	later := callCardToolAdvancing(t, sess2, p, nil)
	if !later.IsError || !strings.Contains(cardMCPText(t, later), "suspended") {
		t.Fatalf("after restart internal-reply answer = %q", cardMCPText(t, later))
	}
	if data, rerr := os.ReadFile(callsPath); rerr != nil || strings.Count(string(data), "call\n") != 1 {
		t.Fatalf("restart reran helper after internal reply: data=%q err=%v", string(data), rerr)
	}
	if err := h2.stop(t); err != nil {
		t.Fatalf("restart stop: %v", err)
	}
}

func TestCardHelperTimeoutSharesAmbiguousStop(t *testing.T) {
	helper := writeFakeCardHelper(t, "2\\n", "sleep 1\n")
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	signer := newTestCardSigner(t, helper, dir, cardTestPIN)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, _, err := signer.Sign(ctx, "https://tara.ria.ee", strings.Repeat("n", 44))
	if err == nil {
		t.Fatal("a timed-out helper succeeded")
	}
	var coder interface {
		CardResultCode() string
		CardStopCode() string
	}
	if !errors.As(err, &coder) {
		t.Fatalf("timeout error lacks the fixed codes: %v", err)
	}
	if coder.CardResultCode() != "timeout" || coder.CardStopCode() != "ambiguous_proof" {
		t.Fatalf("timeout codes = result %q stop %q, want timeout/ambiguous_proof",
			coder.CardResultCode(), coder.CardStopCode())
	}
}

func TestLoginWithCardDaemonThreeInconclusiveChecksNeverSign(t *testing.T) {
	_, certDER, keyDER := newCardLoopTestKey(t)
	p := fakeportal.New(t)
	p.TARAURL = "https://tara.ria.ee"
	dir, token, _ := seedDaemonConnectedCardSession(t, p, certDER, cardLoopPIN)
	callsPath := writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
	helper := fakeCardHelperPath(t)
	var liveStore *store.Store
	h := startRun(t, Config{
		StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
		CardHelper: helper,
	}, cardDaemonDeps(p, &syncLogBuffer{}, func(st *store.Store) { liveStore = st }))
	info := h.waitReady(t)
	sess := connectMCP(t, info.MCPURL, token)
	eventuallyConnected(t, sess)
	p.FailAlways(http.MethodGet, "/sso/token-info", http.StatusInternalServerError, "")
	p.ResetRequests()
	for i := 1; i <= 3; i++ {
		res := callCardToolAdvancing(t, sess, p, liveStore)
		if !res.IsError || !strings.Contains(cardMCPText(t, res), "could not be checked") {
			t.Fatalf("inconclusive check %d answer = %q", i, cardMCPText(t, res))
		}
		if fakeCardHelperCallCount(callsPath) != 0 {
			t.Fatalf("inconclusive check %d ran the card helper", i)
		}
	}
	if got := cardLoopRequestCount(p, http.MethodGet, "/sso/token-info"); got != 3 {
		t.Fatalf("session checks = %d, want 3", got)
	}
	cs, err := liveStore.CardState("health")
	if err != nil || cs.State != "enrolled" || cs.Stop != "" {
		t.Fatalf("card state after inconclusive checks = %+v, %v", cs, err)
	}
	if _, err := liveStore.LoadSession("health"); err == nil {
		t.Fatal("the third inconclusive check did not end the session as unsettled")
	}
	if got := serviceState(t, sess); got != string(tara.StateNotConnected) {
		t.Fatalf("service state after third inconclusive check = %q, want not_connected", got)
	}
	if err := h.stop(t); err != nil {
		t.Fatalf("daemon stop: %v", err)
	}
}

func TestLoginWithCardDaemonLiveRecoveringWithoutPIN(t *testing.T) {
	_, certDER, keyDER := newCardLoopTestKey(t)
	p := fakeportal.New(t)
	p.TARAURL = "https://tara.ria.ee"
	dir, token, _ := seedDaemonConnectedCardSession(t, p, certDER, "")
	callsPath := writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
	release := p.Hold(http.MethodGet, "/sso/token-info")
	t.Cleanup(release)
	helper := fakeCardHelperPath(t)
	var liveStore *store.Store
	h := startRun(t, Config{
		StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
		CardHelper: helper,
	}, cardDaemonDeps(p, &syncLogBuffer{}, func(st *store.Store) { liveStore = st }))
	info := h.waitReady(t)
	sess := connectMCP(t, info.MCPURL, token)
	p.WaitRequest(t, http.MethodGet, "/sso/token-info")
	type reply struct {
		res *mcp.CallToolResult
		err error
	}
	ch := make(chan reply, 1)
	go func() {
		res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "login_with_card", Arguments: map[string]any{"service": "health"},
		})
		ch <- reply{res, err}
	}()
	fakeportal.Eventually(t, func() bool {
		if liveStore == nil {
			return false
		}
		rows, err := liveStore.AuditList(0, 50)
		if err != nil {
			return false
		}
		for _, row := range rows {
			if row.Tool == "login_with_card" {
				return true
			}
		}
		return false
	})
	release()
	var got reply
	select {
	case got = <-ch:
	case <-time.After(fakeportal.WaitLimit):
		t.Fatal("login_with_card did not answer for a live recovering session")
	}
	if got.err != nil {
		t.Fatalf("login_with_card call failed: %v", got.err)
	}
	if got.res == nil || got.res.IsError || !strings.Contains(cardMCPText(t, got.res), `"connected"`) {
		t.Fatalf("live recovering answer = %q", cardMCPText(t, got.res))
	}
	if fakeCardHelperCallCount(callsPath) != 0 {
		t.Fatal("a live recovering session ran the card helper")
	}
	if err := h.stop(t); err != nil {
		t.Fatalf("daemon stop: %v", err)
	}
}

func TestLoginWithCardDaemonSimultaneousRequests(t *testing.T) {
	_, certDER, keyDER := newCardLoopTestKey(t)
	p := fakeportal.New(t)
	p.TARAURL = "https://tara.ria.ee"
	dir, token, _ := seedDaemonConnectedCardSession(t, p, certDER, cardLoopPIN)
	callsPath := writeFakeCardHelperConfig(t, dir, "success", certDER, keyDER)
	helper := fakeCardHelperPath(t)
	h := startRun(t, Config{
		StateDir: dir, MCPAddr: "127.0.0.1:0", DashboardAddr: "127.0.0.1:0",
		CardHelper: helper,
	}, cardDaemonDeps(p, &syncLogBuffer{}, nil))
	info := h.waitReady(t)
	sess1 := connectMCP(t, info.MCPURL, token)
	sess2 := connectMCP(t, info.MCPURL, token)
	eventuallyConnected(t, sess1)
	p.ResetRequests()
	type reply struct {
		res *mcp.CallToolResult
		err error
	}
	ch := make(chan reply, 2)
	for _, sess := range []*mcp.ClientSession{sess1, sess2} {
		go func(sess *mcp.ClientSession) {
			res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
				Name: "login_with_card", Arguments: map[string]any{"service": "health"},
			})
			ch <- reply{res, err}
		}(sess)
	}
	for i := 0; i < 2; i++ {
		var got reply
		select {
		case got = <-ch:
		case <-time.After(fakeportal.WaitLimit):
			t.Fatal("simultaneous card tool request did not finish")
		}
		if got.err != nil {
			t.Fatalf("simultaneous card tool call failed: %v", got.err)
		}
		if got.res == nil || got.res.IsError || !strings.Contains(cardMCPText(t, got.res), `"connected"`) {
			t.Fatalf("simultaneous card tool answer = %q", cardMCPText(t, got.res))
		}
	}
	if fakeCardHelperCallCount(callsPath) != 0 {
		t.Fatal("simultaneous connected checks ran the card helper")
	}
	if got := cardLoopRequestCount(p, http.MethodGet, "/sso/token-info"); got < 2 {
		t.Fatalf("simultaneous checks made %d portal session checks, want at least 2", got)
	}
	if err := h.stop(t); err != nil {
		t.Fatalf("daemon stop: %v", err)
	}
}

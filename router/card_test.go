package router

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

type fakeCardControl struct {
	mu     sync.Mutex
	ready  bool
	reason string
	locked bool
	busy   bool
}

func (c *fakeCardControl) Ready() (bool, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ready, c.reason
}

func (c *fakeCardControl) Locked() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.locked
}

func (c *fakeCardControl) Busy() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.busy
}

func (c *fakeCardControl) set(fn func(*fakeCardControl)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fn(c)
}

var cardToolOffer = authn.Offer{
	Binding: "native", Provider: "direct", Method: authn.MethodIDCard,
	Input: authn.InputNone, Surface: authn.SurfaceNone, LocalCard: true,
}

type cardToolEnv struct {
	t      *testing.T
	s      *store.Store
	broker *taratest.FakeBroker
	r      *Router
	clock  *fakeportal.FakeClock
	card   *fakeCardControl
	live   *fakeLoginIssuer
	token  string
	tok    store.Token
}

func newCardToolEnv(t *testing.T, tune func(*cardToolEnv, *Options)) *cardToolEnv {
	t.Helper()
	s := openTestStore(t)
	seedRuleLogin(t, s)
	if err := s.DeleteSession(testProviderName); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if err := s.SetCardState(testProviderName, store.CardState{Owner: ruleOwnerCode, State: "enrolled"}); err != nil {
		t.Fatalf("SetCardState: %v", err)
	}
	owner := standardOwnerActor()
	broker := taratest.NewFakeBroker(
		taratest.FakeService{
			Name:      testProviderName,
			Title:     "Terviseportaal",
			State:     tara.StateNotConnected,
			Principal: owner,
			Offers:    []authn.Offer{cardToolOffer},
		},
		taratest.FakeService{
			Name:  "other",
			Title: "Other portal",
			State: tara.StateNotConnected,
		},
	)
	broker.SetStatus(tara.Status{
		Service: testProviderName, Title: "Terviseportaal",
		State: tara.StateNotConnected, Principal: owner,
		Offers:        []authn.Offer{cardToolOffer},
		CardAvailable: true, CardOn: true,
	})
	clock := fakeportal.NewFakeClock(tokenTestNow)
	card := &fakeCardControl{ready: true}
	live := &fakeLoginIssuer{}
	env := &cardToolEnv{t: t, s: s, broker: broker, clock: clock, card: card, live: live}
	opt := Options{
		Broker: broker, Store: s, Services: []service.Provider{testProvider{}},
		Clock: clock, Hosts: []string{"127.0.0.1:8787"}, Card: card, Live: live,
	}
	if tune != nil {
		tune(env, &opt)
	}
	r, err := New(opt)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	env.r = r
	env.token, env.tok = loginTokenWithGrants(t, s, "card-token", false, []store.Grant{ownerGrant(testProviderName)})
	return env
}

func callCardTool(t *testing.T, r *Router, a agent, args string) *mcp.CallToolResult {
	t.Helper()
	ctx := context.WithValue(context.Background(), agentKey{}, a)
	res, err := r.handleLoginWithCard(ctx, callRequest(toolLoginWithCard, args))
	if err != nil {
		t.Fatal("the card tool handler returned a protocol error")
	}
	if res == nil {
		t.Fatal("the card tool handler returned no result")
	}
	return res
}

type cardAnswerJSON struct {
	State string `json:"state"`
}

func decodeCardAnswer(t *testing.T, res *mcp.CallToolResult) cardAnswerJSON {
	t.Helper()
	if res.IsError {
		t.Fatalf("the card tool answered a tool error: %s", resultText(t, res))
	}
	var out cardAnswerJSON
	if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
		t.Fatal("the card tool answer is not JSON of the contract shape")
	}
	return out
}

func TestLoginWithCardToolPresence(t *testing.T) {
	s := openTestStore(t)
	seedRuleLogin(t, s)
	owner := standardOwnerActor()
	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name: testProviderName, Title: "Terviseportaal", State: tara.StateNotConnected,
		Principal: owner, Offers: []authn.Offer{cardToolOffer},
	})
	live := &fakeLoginIssuer{}
	opt := Options{
		Broker: broker, Store: s, Services: []service.Provider{testProvider{}},
		Clock: fakeportal.NewFakeClock(tokenTestNow), Hosts: []string{"127.0.0.1:8787"},
		Live: live, Card: &fakeCardControl{ready: true},
	}
	r, err := New(opt)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv := httptest.NewUnstartedServer(nil)
	host := srv.Listener.Addr().String()
	opt.Hosts = []string{host}
	r, err = New(opt)
	if err != nil {
		t.Fatalf("New with host: %v", err)
	}
	srv.Config.Handler = r.Handler()
	srv.Start()
	t.Cleanup(srv.Close)

	tokenPlain, _ := loginTokenWithGrants(t, s, "plain-card", false, []store.Grant{ownerGrant(testProviderName)})
	tokenLogin, _ := loginTokenWithGrants(t, s, "login-card", true, []store.Grant{ownerGrant(testProviderName)})
	plain := connectMCP(t, srv, tokenPlain)
	login := connectMCP(t, srv, tokenLogin)
	wantPlain := []string{"call", "describe_service", "list_services", "login_with_card"}
	wantLogin := []string{"call", "describe_service", "list_services", "login", "login_status", "login_with_card"}
	if got := listedToolNames(t, plain); strings.Join(got, ",") != strings.Join(wantPlain, ",") {
		t.Errorf("base server tools = %v, want %v", got, wantPlain)
	}
	if got := listedToolNames(t, login); strings.Join(got, ",") != strings.Join(wantLogin, ",") {
		t.Errorf("login server tools = %v, want %v", got, wantLogin)
	}

	// Without a compatible helper the tool is absent.
	srv2 := httptest.NewUnstartedServer(nil)
	host2 := srv2.Listener.Addr().String()
	noCard, err := New(Options{
		Broker: broker, Store: s, Services: []service.Provider{testProvider{}},
		Clock: fakeportal.NewFakeClock(tokenTestNow), Hosts: []string{host2}, Live: live,
	})
	if err != nil {
		t.Fatalf("New without card: %v", err)
	}
	srv2.Config.Handler = noCard.Handler()
	srv2.Start()
	t.Cleanup(srv2.Close)
	plainNoCard := connectMCP(t, srv2, tokenPlain)
	if got := listedToolNames(t, plainNoCard); strings.Join(got, ",") != "call,describe_service,list_services" {
		t.Errorf("tools without a compatible helper = %v, want only the base tools", got)
	}
}

func TestLoginWithCardClosedSchema(t *testing.T) {
	env := newCardToolEnv(t, nil)
	a := loginAgent(t, env.r, env.token)
	requireLoginErrorText(t, callCardTool(t, env.r, a, `{}`), "bad_request: service is required")
	requireLoginErrorText(t, callCardTool(t, env.r, a, `{"service":"health","method":"id-card"}`),
		"bad_request: invalid arguments")
	requireLoginErrorText(t, callCardTool(t, env.r, a, `{"service":"health","service":"health"}`),
		"bad_request: invalid arguments")
	if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
		t.Fatalf("invalid arguments started %d login attempt(s)", got)
	}
}

func TestLoginWithCardRefusals(t *testing.T) {
	t.Run("no grant", func(t *testing.T) {
		env := newCardToolEnv(t, nil)
		token, _ := loginTokenWithGrants(t, env.s, "no-grant", false, nil)
		a := loginAgent(t, env.r, token)
		requireLoginErrorText(t, callCardTool(t, env.r, a, `{"service":"health"}`),
			"denied: login is not allowed for this token")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
	})

	t.Run("switch off", func(t *testing.T) {
		env := newCardToolEnv(t, nil)
		st, _ := env.broker.Status(testProviderName)
		st.CardOn = false
		env.broker.SetStatus(st)
		a := loginAgent(t, env.r, env.token)
		requireLoginErrorText(t, callCardTool(t, env.r, a, `{"service":"health"}`),
			"denied: ID card login is switched off for this service; the owner must turn it on")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
	})

	t.Run("not enrolled", func(t *testing.T) {
		env := newCardToolEnv(t, nil)
		if err := env.s.SetCardState(testProviderName, store.CardState{State: "off"}); err != nil {
			t.Fatalf("SetCardState: %v", err)
		}
		a := loginAgent(t, env.r, env.token)
		requireLoginErrorText(t, callCardTool(t, env.r, a, `{"service":"health"}`),
			"denied: no ID card owner is enrolled for this service; the owner must log in with the card on the dashboard")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
	})

	t.Run("suspended", func(t *testing.T) {
		env := newCardToolEnv(t, nil)
		if err := env.s.SetCardState(testProviderName, store.CardState{Owner: ruleOwnerCode, State: "suspended", Stop: "wrong_pin"}); err != nil {
			t.Fatalf("SetCardState: %v", err)
		}
		a := loginAgent(t, env.r, env.token)
		requireLoginErrorText(t, callCardTool(t, env.r, a, `{"service":"health"}`),
			"denied: ID card login is suspended for this service; the owner must act on the dashboard")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
	})

	t.Run("card locked", func(t *testing.T) {
		env := newCardToolEnv(t, nil)
		env.card.set(func(c *fakeCardControl) { c.locked = true })
		a := loginAgent(t, env.r, env.token)
		requireLoginErrorText(t, callCardTool(t, env.r, a, `{"service":"health"}`),
			"denied: the ID card is locked; the owner must unlock it")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
	})

	t.Run("broker locked", func(t *testing.T) {
		env := newCardToolEnv(t, func(_ *cardToolEnv, o *Options) {
			o.Locked = func() bool { return true }
		})
		env.card.set(func(c *fakeCardControl) { c.ready = false; c.reason = "pin_missing" })
		a := loginAgent(t, env.r, env.token)
		requireLoginErrorText(t, callCardTool(t, env.r, a, `{"service":"health"}`),
			"not_connected: "+store.LockedMessage)
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
	})

	t.Run("no stored PIN", func(t *testing.T) {
		env := newCardToolEnv(t, nil)
		env.card.set(func(c *fakeCardControl) { c.ready = false; c.reason = "pin_missing" })
		a := loginAgent(t, env.r, env.token)
		requireLoginErrorText(t, callCardTool(t, env.r, a, `{"service":"health"}`),
			"denied: no usable ID card PIN1 is stored; the owner must enter it on the dashboard")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
	})

	t.Run("unreadable stored PIN", func(t *testing.T) {
		env := newCardToolEnv(t, nil)
		env.card.set(func(c *fakeCardControl) { c.ready = false; c.reason = "pin_unreadable" })
		a := loginAgent(t, env.r, env.token)
		requireLoginErrorText(t, callCardTool(t, env.r, a, `{"service":"health"}`),
			"denied: the stored ID card PIN1 cannot be used; the owner must enter it on the dashboard")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
	})

	t.Run("busy", func(t *testing.T) {
		env := newCardToolEnv(t, nil)
		env.card.set(func(c *fakeCardControl) { c.busy = true })
		a := loginAgent(t, env.r, env.token)
		requireLoginErrorText(t, callCardTool(t, env.r, a, `{"service":"health"}`),
			"denied: the card is busy, wait and try again")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
	})

	t.Run("another login in progress is busy", func(t *testing.T) {
		env := newCardToolEnv(t, nil)
		if _, err := env.broker.BeginLogin("other", tara.LoginOptions{Source: tara.Owner}); err != nil {
			t.Fatalf("starting the other login: %v", err)
		}
		a := loginAgent(t, env.r, env.token)
		requireLoginErrorText(t, callCardTool(t, env.r, a, `{"service":"health"}`),
			"denied: the card is busy, wait and try again")
		for _, c := range brokerCallsWith(env.broker, "BeginLogin") {
			if c.Service == testProviderName {
				t.Fatal("a busy card tool call still started a health login")
			}
		}
	})

	t.Run("connected without a PIN answers connected", func(t *testing.T) {
		env := newCardToolEnv(t, nil)
		st, _ := env.broker.Status(testProviderName)
		st.State = tara.StateConnected
		st.Principal = standardOwnerActor()
		env.broker.SetStatus(st)
		env.card.set(func(c *fakeCardControl) { c.ready = false; c.reason = "pin_missing" })
		a := loginAgent(t, env.r, env.token)
		ans := decodeCardAnswer(t, callCardTool(t, env.r, a, `{"service":"health"}`))
		if ans.State != "connected" {
			t.Fatalf("connected answer state = %q, want connected", ans.State)
		}
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("a connected answer started %d login attempt(s)", got)
		}
	})
}

func TestLoginWithCardAttemptWaitJoinAndAudit(t *testing.T) {
	env := newCardToolEnv(t, nil)
	a := loginAgent(t, env.r, env.token)
	done := make(chan *mcp.CallToolResult, 1)
	go func() {
		done <- callCardTool(t, env.r, a, `{"service":"health"}`)
	}()
	fakeportal.Eventually(t, func() bool {
		return len(brokerCallsWith(env.broker, "BeginLogin")) == 1
	})
	env.clock.WaitWaiters(t, 1)
	env.clock.Advance(loginStatusWait)
	var res *mcp.CallToolResult
	select {
	case res = <-done:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("the in-progress answer did not arrive")
	}
	if ans := decodeCardAnswer(t, res); ans.State != "in_progress" {
		t.Fatalf("wait-ended answer state = %q, want in_progress", ans.State)
	}
	if got := len(env.live.calls()); got != 0 {
		t.Fatalf("the card tool issued %d viewer link(s)", got)
	}

	// A later call joins the still-running attempt.
	token2, _ := loginTokenWithGrants(t, env.s, "second-card", false, []store.Grant{ownerGrant(testProviderName)})
	a2 := loginAgent(t, env.r, token2)
	done2 := make(chan *mcp.CallToolResult, 1)
	go func() {
		done2 <- callCardTool(t, env.r, a2, `{"service":"health"}`)
	}()
	fakeportal.Eventually(t, func() bool {
		return len(brokerCallsWith(env.broker, "BeginLogin")) == 2
	})
	env.clock.WaitWaiters(t, 1)
	env.broker.FinishLogin(testProviderName, *standardOwnerActor())
	env.clock.Advance(tara.LoginPoll)
	var res2 *mcp.CallToolResult
	select {
	case res2 = <-done2:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("the joined answer did not arrive")
	}
	if ans := decodeCardAnswer(t, res2); ans.State != "connected" {
		t.Fatalf("joined answer state = %q, want connected", ans.State)
	}
	if view := env.broker.Login(testProviderName); view.AttemptID == "" {
		t.Fatal("the fake attempt is missing")
	}
	if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 2 {
		t.Fatalf("BeginLogin calls = %d, want 2 (start and join)", got)
	}

	rows := loginAuditRows(t, env.s)
	byAgent := map[string]string{}
	cardRows := 0
	for _, row := range rows {
		if row.Tool == toolLoginWithCard {
			cardRows++
			if row.Service != testProviderName || row.Agent != "card-token" && row.Agent != "second-card" {
				t.Errorf("card tool audit row fields = %q/%q/%q", row.Agent, row.Service, row.Tool)
			}
			byAgent[row.Agent] = row.Outcome
		}
	}
	if cardRows != 2 {
		t.Fatalf("card tool audit rows = %d, want 2", cardRows)
	}
	if byAgent["card-token"] != cardInProgressState || byAgent["second-card"] != cardConnectedState {
		t.Fatalf("card tool audit outcomes by caller = %v, want starter in_progress and joiner connected", byAgent)
	}
}

func TestLoginWithCardFailureWindowAcrossTokens(t *testing.T) {
	t.Run("same router across tokens", func(t *testing.T) {
		env := newCardToolEnv(t, nil)
		a := loginAgent(t, env.r, env.token)
		done := make(chan *mcp.CallToolResult, 1)
		go func() {
			done <- callCardTool(t, env.r, a, `{"service":"health"}`)
		}()
		fakeportal.Eventually(t, func() bool {
			return len(brokerCallsWith(env.broker, "BeginLogin")) == 1
		})
		env.clock.WaitWaiters(t, 1)
		env.broker.FailLogin(testProviderName, "the login could not be completed")
		env.clock.Advance(tara.LoginPoll)
		var first *mcp.CallToolResult
		select {
		case first = <-done:
		case <-time.After(1500 * time.Millisecond):
			t.Fatal("the failed answer did not arrive")
		}
		if !first.IsError {
			t.Fatal("a failed attempt answered success")
		}

		token2, _ := loginTokenWithGrants(t, env.s, "other-card", false, []store.Grant{ownerGrant(testProviderName)})
		a2 := loginAgent(t, env.r, token2)
		requireLoginErrorText(t, callCardTool(t, env.r, a2, `{"service":"health"}`),
			"denied: too many card login attempts, wait")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 1 {
			t.Fatalf("a second token started a new attempt within ten minutes: %d BeginLogin calls", got)
		}
		env.clock.Advance(10*time.Minute + time.Second)
		done2 := make(chan *mcp.CallToolResult, 1)
		go func() {
			done2 <- callCardTool(t, env.r, a2, `{"service":"health"}`)
		}()
		fakeportal.Eventually(t, func() bool {
			return len(brokerCallsWith(env.broker, "BeginLogin")) == 2
		})
		env.clock.WaitWaiters(t, 1)
		env.broker.FinishLogin(testProviderName, *standardOwnerActor())
		env.clock.Advance(tara.LoginPoll)
		select {
		case res := <-done2:
			if ans := decodeCardAnswer(t, res); ans.State != "connected" {
				t.Fatalf("answer after the wait = %q, want connected", ans.State)
			}
		case <-time.After(1500 * time.Millisecond):
			t.Fatal("the answer after the wait did not arrive")
		}
	})

	t.Run("durable result survives a new router", func(t *testing.T) {
		env := newCardToolEnv(t, nil)
		if err := env.s.RecordCardResult(testProviderName, "no_card", env.clock.Now().Unix()); err != nil {
			t.Fatalf("RecordCardResult: %v", err)
		}
		if err := env.s.SetCardState(testProviderName, store.CardState{Owner: ruleOwnerCode, State: "enrolled"}); err != nil {
			t.Fatalf("SetCardState: %v", err)
		}
		r2, err := New(Options{
			Broker: env.broker, Store: env.s, Services: []service.Provider{testProvider{}},
			Clock: env.clock, Hosts: []string{"127.0.0.1:8787"}, Card: env.card, Live: env.live,
		})
		if err != nil {
			t.Fatalf("New second router: %v", err)
		}
		a := loginAgent(t, r2, env.token)
		requireLoginErrorText(t, callCardTool(t, r2, a, `{"service":"health"}`),
			"denied: too many card login attempts, wait")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Fatalf("a durable failure did not block the attempt: %d BeginLogin calls", got)
		}
	})
}

func TestLoginWithCardNotShownByLoginStatus(t *testing.T) {
	env := newCardToolEnv(t, nil)
	loginToken, _ := loginTokenWithGrants(t, env.s, "login-viewer", true, []store.Grant{ownerGrant(testProviderName)})
	if _, err := env.broker.BeginLogin(testProviderName, tara.LoginOptions{
		Method: tara.LoginIDCard, Source: tara.AgentCard,
		TokenID: env.tok.ID, ExpectedPrincipal: ruleOwnerCode,
	}); err != nil {
		t.Fatalf("BeginLogin: %v", err)
	}
	viewer := loginAgent(t, env.r, loginToken)
	res := callLoginStatus(t, env.r, viewer, `{"service":"health"}`)
	var ans loginStatusAnswer
	if err := json.Unmarshal([]byte(resultText(t, res)), &ans); err != nil {
		t.Fatalf("login_status answer: %v", err)
	}
	if ans.State != "" {
		t.Fatalf("login_status exposed an assistant card attempt with state %q", ans.State)
	}
	if got := len(env.live.calls()); got != 0 {
		t.Fatalf("a viewer link was issued for an assistant card attempt: %d", got)
	}
}

func TestCallNotConnectedHintOnlyWhenTokenCanUseCardTool(t *testing.T) {
	env := newCardToolEnv(t, nil)
	a := loginAgent(t, env.r, env.token)
	ctx := context.WithValue(context.Background(), agentKey{}, a)
	res, err := env.r.handleCall(ctx, callRequest(toolCall, `{"service":"health","tool":"echo"}`))
	if err != nil {
		t.Fatal("handleCall returned a protocol error")
	}
	if !res.IsError || !strings.Contains(resultText(t, res), toolLoginWithCard) {
		t.Fatalf("not-connected answer = %q, want mention of %s", resultText(t, res), toolLoginWithCard)
	}

	for _, tc := range []struct {
		name string
	}{
		{"no PIN"},
		{"switch off"},
		{"card locked"},
		{"suspended"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newCardToolEnv(t, nil)
			// Break one condition of the fresh environment.
			switch tc.name {
			case "no PIN":
				e.card.set(func(c *fakeCardControl) { c.ready = false; c.reason = "pin_missing" })
			case "switch off":
				st, _ := e.broker.Status(testProviderName)
				st.CardOn = false
				e.broker.SetStatus(st)
			case "card locked":
				e.card.set(func(c *fakeCardControl) { c.locked = true })
			case "suspended":
				if err := e.s.SetCardState(testProviderName, store.CardState{Owner: ruleOwnerCode, State: "suspended", Stop: "wrong_pin"}); err != nil {
					t.Fatal("SetCardState")
				}
			}
			agent := loginAgent(t, e.r, e.token)
			c := context.WithValue(context.Background(), agentKey{}, agent)
			out, err := e.r.handleCall(c, callRequest(toolCall, `{"service":"health","tool":"echo"}`))
			if err != nil {
				t.Fatal("handleCall returned a protocol error")
			}
			if strings.Contains(resultText(t, out), toolLoginWithCard) {
				t.Fatalf("the not-connected answer mentioned the card tool when %s", tc.name)
			}
		})
	}

	t.Run("another login in progress", func(t *testing.T) {
		e := newCardToolEnv(t, nil)
		if _, err := e.broker.BeginLogin("other", tara.LoginOptions{Source: tara.Owner}); err != nil {
			t.Fatalf("starting the other login: %v", err)
		}
		agent := loginAgent(t, e.r, e.token)
		c := context.WithValue(context.Background(), agentKey{}, agent)
		out, err := e.r.handleCall(c, callRequest(toolCall, `{"service":"health","tool":"echo"}`))
		if err != nil {
			t.Fatal("handleCall returned a protocol error")
		}
		if strings.Contains(resultText(t, out), toolLoginWithCard) {
			t.Fatal("the not-connected answer mentioned the card tool while another login was in progress")
		}
	})

	t.Run("recovering service state", func(t *testing.T) {
		e := newCardToolEnv(t, nil)
		st, _ := e.broker.Status(testProviderName)
		st.State = tara.StateRecovering
		e.broker.SetStatus(st)
		agent := loginAgent(t, e.r, e.token)
		c := context.WithValue(context.Background(), agentKey{}, agent)
		out, err := e.r.handleCall(c, callRequest(toolCall, `{"service":"health","tool":"echo"}`))
		if err != nil {
			t.Fatal("handleCall returned a protocol error")
		}
		if !strings.Contains(resultText(t, out), toolLoginWithCard) {
			t.Fatalf("the not-connected answer omitted the card tool in the recovering state: %q", resultText(t, out))
		}
	})

	t.Run("token without grant", func(t *testing.T) {
		e := newCardToolEnv(t, nil)
		token, _ := loginTokenWithGrants(t, e.s, "no-grant", false, nil)
		agent := loginAgent(t, e.r, token)
		c := context.WithValue(context.Background(), agentKey{}, agent)
		out, err := e.r.handleCall(c, callRequest(toolCall, `{"service":"health","tool":"echo"}`))
		if err != nil {
			t.Fatal("handleCall returned a protocol error")
		}
		if strings.Contains(resultText(t, out), toolLoginWithCard) {
			t.Fatal("the not-connected answer mentioned the card tool for a token without a grant")
		}
	})
}

type blockingCheckBroker struct {
	*taratest.FakeBroker
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingCheckBroker) CheckStoredSession(ctx context.Context, service string) (bool, error) {
	b.once.Do(func() { close(b.started) })
	<-b.release
	return false, nil
}

func newCustomCardEnv(t *testing.T, broker tara.Broker, s *store.Store, card *fakeCardControl,
	clock *fakeportal.FakeClock, token string) *Router {
	t.Helper()
	r, err := New(Options{
		Broker: broker, Store: s, Services: []service.Provider{testProvider{}},
		Clock: clock, Hosts: []string{"127.0.0.1:8787"}, Card: card,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return r
}

func TestLoginWithCardSingleDeadlineAcrossSlowSessionCheck(t *testing.T) {
	s := openTestStore(t)
	seedRuleLogin(t, s)
	if err := s.DeleteSession(testProviderName); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if err := s.SetCardState(testProviderName, store.CardState{Owner: ruleOwnerCode, State: "enrolled"}); err != nil {
		t.Fatalf("SetCardState: %v", err)
	}
	owner := standardOwnerActor()
	base := taratest.NewFakeBroker(taratest.FakeService{
		Name: testProviderName, Title: "Terviseportaal", State: tara.StateNotConnected,
		Principal: owner, Offers: []authn.Offer{cardToolOffer},
	})
	base.SetStatus(tara.Status{
		Service: testProviderName, Title: "Terviseportaal",
		State: tara.StateNotConnected, Principal: owner,
		Offers: []authn.Offer{cardToolOffer}, CardAvailable: true, CardOn: true,
	})
	blocking := &blockingCheckBroker{FakeBroker: base, started: make(chan struct{}), release: make(chan struct{})}
	clock := fakeportal.NewFakeClock(tokenTestNow)
	card := &fakeCardControl{ready: true}
	token, _ := loginTokenWithGrants(t, s, "slow-card", false, []store.Grant{ownerGrant(testProviderName)})
	r := newCustomCardEnv(t, blocking, s, card, clock, token)
	a := loginAgent(t, r, token)
	type reply struct {
		res *mcp.CallToolResult
		err error
	}
	ch := make(chan reply, 1)
	go func() {
		ctx := context.WithValue(context.Background(), agentKey{}, a)
		res, err := r.handleLoginWithCard(ctx, callRequest(toolLoginWithCard, `{"service":"health"}`))
		ch <- reply{res, err}
	}()
	<-blocking.started
	clock.Advance(30 * time.Second)
	close(blocking.release)
	fakeportal.Eventually(t, func() bool {
		return len(brokerCallsWith(base, "BeginLogin")) == 1
	})
	clock.WaitWaiters(t, 1)
	clock.Advance(20 * time.Second)
	select {
	case got := <-ch:
		if got.err != nil {
			t.Fatalf("handler error: %v", got.err)
		}
		if ans := decodeCardAnswer(t, got.res); ans.State != "in_progress" {
			t.Fatalf("answer after one admission deadline = %q, want in_progress", ans.State)
		}
	case <-time.After(1000 * time.Millisecond):
		t.Fatal("the handler did not stop at the admission deadline after the slow session check")
	}
}

func TestLoginWithCardAuditOpenFailureBeforePortalCheck(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	seedRuleLogin(t, s)
	if err := s.DeleteSession(testProviderName); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if err := s.SetCardState(testProviderName, store.CardState{Owner: ruleOwnerCode, State: "enrolled"}); err != nil {
		t.Fatalf("SetCardState: %v", err)
	}
	token, _ := loginTokenWithGrants(t, s, "audit-card", false, []store.Grant{ownerGrant(testProviderName)})
	if err := s.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := db.Exec(`CREATE TRIGGER block_card_audit BEFORE INSERT ON audit BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
		db.Close()
		t.Fatalf("installing the failing audit trigger: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("closing trigger db: %v", err)
	}
	s2, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	t.Cleanup(func() { _ = s2.Close() })
	owner := standardOwnerActor()
	base := taratest.NewFakeBroker(taratest.FakeService{
		Name: testProviderName, Title: "Terviseportaal", State: tara.StateNotConnected,
		Principal: owner, Offers: []authn.Offer{cardToolOffer},
	})
	base.SetStatus(tara.Status{
		Service: testProviderName, Title: "Terviseportaal",
		State: tara.StateNotConnected, Principal: owner,
		Offers: []authn.Offer{cardToolOffer}, CardAvailable: true, CardOn: true,
	})
	clock := fakeportal.NewFakeClock(tokenTestNow)
	card := &fakeCardControl{ready: true}
	r := newCustomCardEnv(t, base, s2, card, clock, token)
	a := loginAgent(t, r, token)
	res := callCardTool(t, r, a, `{"service":"health"}`)
	requireLoginErrorText(t, res, "storage_failed: audit unavailable")
	if got := len(brokerCallsWith(base, "CheckStoredSession")); got != 0 {
		t.Fatalf("an audit-open failure still checked the stored session: %d call(s)", got)
	}
	if got := len(brokerCallsWith(base, "BeginLogin")); got != 0 {
		t.Fatalf("an audit-open failure still started a login: %d call(s)", got)
	}
}

type failingOnJoinBroker struct {
	*taratest.FakeBroker
	once   sync.Once
	onJoin func()
}

func (b *failingOnJoinBroker) BeginLogin(service string, opt tara.LoginOptions) (string, error) {
	if opt.Source == tara.AgentCard && opt.JoinAttempt != "" {
		b.once.Do(func() {
			if b.onJoin != nil {
				b.onJoin()
			}
		})
	}
	return b.FakeBroker.BeginLogin(service, opt)
}

func TestLoginWithCardPausedJoinDoesNotStartFreshAttempt(t *testing.T) {
	env := newCardToolEnv(t, nil)
	wrapper := &failingOnJoinBroker{
		FakeBroker: env.broker,
		onJoin: func() {
			env.broker.FailLogin(testProviderName, "the login could not be completed")
		},
	}
	env.r.opt.Broker = wrapper
	a := loginAgent(t, env.r, env.token)
	done1 := make(chan *mcp.CallToolResult, 1)
	go func() {
		done1 <- callCardTool(t, env.r, a, `{"service":"health"}`)
	}()
	fakeportal.Eventually(t, func() bool {
		return len(brokerCallsWith(env.broker, "BeginLogin")) == 1
	})
	env.clock.WaitWaiters(t, 1)
	firstID := env.broker.Login(testProviderName).AttemptID
	if firstID == "" {
		t.Fatal("the first attempt has no id")
	}
	token2, _ := loginTokenWithGrants(t, env.s, "join-card", false, []store.Grant{ownerGrant(testProviderName)})
	a2 := loginAgent(t, env.r, token2)
	res2 := callCardTool(t, env.r, a2, `{"service":"health"}`)
	if !res2.IsError {
		t.Fatalf("paused join answered success: %s", resultText(t, res2))
	}
	view := env.broker.Login(testProviderName)
	if view.AttemptID != firstID || view.State != loginFailedState {
		t.Fatalf("paused join started a fresh attempt: id %q state %q", view.AttemptID, view.State)
	}
	env.clock.WaitWaiters(t, 1)
	env.clock.Advance(tara.LoginPoll)
	select {
	case <-done1:
	case <-time.After(1000 * time.Millisecond):
		t.Fatal("the first caller did not observe the failed attempt")
	}
}

type deadlineCheckBroker struct {
	*taratest.FakeBroker
	started  chan struct{}
	canceled chan struct{}
	release  chan struct{}
	once     sync.Once
	onceCan  sync.Once
}

func (b *deadlineCheckBroker) CheckStoredSession(ctx context.Context, service string) (bool, error) {
	b.once.Do(func() { close(b.started) })
	select {
	case <-ctx.Done():
		b.onceCan.Do(func() { close(b.canceled) })
		return false, tara.Errf(tara.CodeUpstream, "could not check the session")
	case <-b.release:
		return false, nil
	}
}

func TestLoginWithCardDeadlineCancelsHeldSessionCheck(t *testing.T) {
	env := newCardToolEnv(t, nil)
	wrapper := &deadlineCheckBroker{
		FakeBroker: env.broker,
		started:    make(chan struct{}),
		canceled:   make(chan struct{}),
		release:    make(chan struct{}),
	}
	env.r.opt.Broker = wrapper
	a := loginAgent(t, env.r, env.token)
	type reply struct {
		res *mcp.CallToolResult
		err error
	}
	ch := make(chan reply, 1)
	go func() {
		ctx := context.WithValue(context.Background(), agentKey{}, a)
		res, err := env.r.handleLoginWithCard(ctx, callRequest(toolLoginWithCard, `{"service":"health"}`))
		ch <- reply{res, err}
	}()
	<-wrapper.started
	env.clock.Advance(loginStatusWait)
	var got reply
	select {
	case got = <-ch:
	case <-time.After(1000 * time.Millisecond):
		t.Fatal("the card tool did not stop at the admission deadline")
	}
	if got.err != nil {
		t.Fatalf("handler error: %v", got.err)
	}
	requireLoginErrorText(t, got.res, "upstream_failure: the portal session could not be checked, try again later")
	select {
	case <-wrapper.canceled:
	case <-time.After(1000 * time.Millisecond):
		t.Fatal("the held session check context was not cancelled")
	}
	if g := len(brokerCallsWith(env.broker, "BeginLogin")); g != 0 {
		t.Fatalf("a check past the deadline started %d login attempt(s)", g)
	}
	close(wrapper.release)
	fakeportal.Never(t, func() bool {
		return len(brokerCallsWith(env.broker, "BeginLogin")) != 0
	})
	rows := loginAuditRows(t, env.s)
	found := 0
	for _, row := range rows {
		if row.Tool == toolLoginWithCard {
			found++
			if row.Outcome != "upstream_failure" {
				t.Errorf("deadline audit outcome = %q, want upstream_failure", row.Outcome)
			}
		}
	}
	if found != 1 {
		t.Fatalf("deadline audit rows = %d, want 1", found)
	}
}

type resultCheckBroker struct {
	*taratest.FakeBroker
	started chan struct{}
	release chan struct{}
	once    sync.Once
	live    bool
}

func (b *resultCheckBroker) CheckStoredSession(ctx context.Context, service string) (bool, error) {
	b.once.Do(func() { close(b.started) })
	<-b.release
	return b.live, nil
}

func newConnectedCardEnv(t *testing.T) *cardToolEnv {
	t.Helper()
	env := newCardToolEnv(t, nil)
	st, _ := env.broker.Status(testProviderName)
	st.State = tara.StateConnected
	st.Principal = standardOwnerActor()
	env.broker.SetStatus(st)
	return env
}

func TestLoginWithCardConnectedAnswerReauthorizes(t *testing.T) {
	t.Run("grant removed during session check", func(t *testing.T) {
		env := newConnectedCardEnv(t)
		wrapper := &resultCheckBroker{FakeBroker: env.broker, started: make(chan struct{}), release: make(chan struct{}), live: true}
		env.r.opt.Broker = wrapper
		a := loginAgent(t, env.r, env.token)
		type reply struct {
			res *mcp.CallToolResult
			err error
		}
		ch := make(chan reply, 1)
		go func() {
			ctx := context.WithValue(context.Background(), agentKey{}, a)
			res, err := env.r.handleLoginWithCard(ctx, callRequest(toolLoginWithCard, `{"service":"health"}`))
			ch <- reply{res, err}
		}()
		<-wrapper.started
		if err := env.s.ReplaceAccess(env.tok.ID, store.Access{Grants: nil, MayLogin: false}, env.clock.Now().Unix(), nil); err != nil {
			t.Fatalf("ReplaceAccess: %v", err)
		}
		close(wrapper.release)
		var got reply
		select {
		case got = <-ch:
		case <-time.After(1000 * time.Millisecond):
			t.Fatal("card tool did not finish after reauthorization")
		}
		if got.err != nil {
			t.Fatalf("handler error: %v", got.err)
		}
		requireLoginErrorText(t, got.res, "denied: login is not allowed for this token")
	})

	t.Run("portal reconnected as another person", func(t *testing.T) {
		env := newConnectedCardEnv(t)
		wrapper := &resultCheckBroker{FakeBroker: env.broker, started: make(chan struct{}), release: make(chan struct{}), live: true}
		env.r.opt.Broker = wrapper
		a := loginAgent(t, env.r, env.token)
		type reply struct {
			res *mcp.CallToolResult
			err error
		}
		ch := make(chan reply, 1)
		go func() {
			ctx := context.WithValue(context.Background(), agentKey{}, a)
			res, err := env.r.handleLoginWithCard(ctx, callRequest(toolLoginWithCard, `{"service":"health"}`))
			ch <- reply{res, err}
		}()
		<-wrapper.started
		st, _ := env.broker.Status(testProviderName)
		st.State = tara.StateConnected
		st.Principal = &tara.Actor{ID: ruleChildCode, Name: "Jaan", Kind: "person", Relation: "CHILD1"}
		env.broker.SetStatus(st)
		close(wrapper.release)
		var got reply
		select {
		case got = <-ch:
		case <-time.After(1000 * time.Millisecond):
			t.Fatal("card tool did not finish after principal replacement")
		}
		if got.err != nil {
			t.Fatalf("handler error: %v", got.err)
		}
		requireLoginErrorText(t, got.res, "denied: login is not allowed for this token")
	})
}

func TestLoginWithCardJoinLosesGrantDuringWait(t *testing.T) {
	env := newCardToolEnv(t, nil)
	a := loginAgent(t, env.r, env.token)
	doneA := make(chan *mcp.CallToolResult, 1)
	go func() {
		doneA <- callCardTool(t, env.r, a, `{"service":"health"}`)
	}()
	fakeportal.Eventually(t, func() bool {
		return len(brokerCallsWith(env.broker, "BeginLogin")) == 1
	})
	env.clock.WaitWaiters(t, 1)
	token2, tok2 := loginTokenWithGrants(t, env.s, "join-loses", false, []store.Grant{ownerGrant(testProviderName)})
	a2 := loginAgent(t, env.r, token2)
	doneB := make(chan *mcp.CallToolResult, 1)
	go func() {
		doneB <- callCardTool(t, env.r, a2, `{"service":"health"}`)
	}()
	fakeportal.Eventually(t, func() bool {
		return len(brokerCallsWith(env.broker, "BeginLogin")) == 2
	})
	env.clock.WaitWaiters(t, 2)
	if err := env.s.ReplaceAccess(tok2.ID, store.Access{Grants: nil, MayLogin: false}, env.clock.Now().Unix(), nil); err != nil {
		t.Fatalf("ReplaceAccess: %v", err)
	}
	env.broker.FinishLogin(testProviderName, *standardOwnerActor())
	env.clock.Advance(tara.LoginPoll)
	var resA, resB *mcp.CallToolResult
	select {
	case resA = <-doneA:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("starter answer did not arrive")
	}
	select {
	case resB = <-doneB:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("joiner answer did not arrive")
	}
	if ans := decodeCardAnswer(t, resA); ans.State != "connected" {
		t.Fatalf("starter answer state = %q, want connected", ans.State)
	}
	if !resB.IsError || !strings.Contains(resultText(t, resB), "denied: login is not allowed for this token") {
		t.Fatalf("joiner answer = %q, want denied after losing its grant", resultText(t, resB))
	}
	rows := loginAuditRows(t, env.s)
	byAgent := map[string]string{}
	for _, row := range rows {
		if row.Tool == toolLoginWithCard {
			byAgent[row.Agent] = row.Outcome
		}
	}
	if byAgent["card-token"] != cardConnectedState || byAgent["join-loses"] != "denied" {
		t.Fatalf("audit outcomes by caller = %v, want starter connected and joiner denied", byAgent)
	}
}

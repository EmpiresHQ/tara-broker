package router

import (
	"context"
	"encoding/json"
	"strconv"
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

// issuedViewer is one viewer URL the fake issuer handed out. The URL and the
// attempt id are never printed in a failure message.
type issuedViewer struct {
	service   string
	attemptID string
	tokenID   int64
	url       string
}

// fakeLoginIssuer stands in for internal/liveqr's manager behind the router's
// injected Live interface. It is safe for concurrent use.
type fakeLoginIssuer struct {
	mu          sync.Mutex
	issued      []issuedViewer
	invalidated []string
	urlFor      func(n int) string
	onIssue     func()
}

func (f *fakeLoginIssuer) IssueAgent(service, attemptID string, tokenID int64) (string, error) {
	f.mu.Lock()
	n := len(f.issued) + 1
	url := "http://127.0.0.1:8788/live/ticket-" + strconv.Itoa(n)
	if f.urlFor != nil {
		url = f.urlFor(n)
	}
	f.issued = append(f.issued, issuedViewer{
		service: service, attemptID: attemptID, tokenID: tokenID, url: url,
	})
	hook := f.onIssue
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return url, nil
}

func (f *fakeLoginIssuer) Invalidate(issuedURL string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.invalidated = append(f.invalidated, issuedURL)
}

func (f *fakeLoginIssuer) calls() []issuedViewer {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]issuedViewer(nil), f.issued...)
}

func (f *fakeLoginIssuer) invalidationList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.invalidated...)
}

// loginEnv is one authorized agent-login fixture: a store with the verified
// principal, one fake broker over the health service, one MayLogin token and
// the injected issuer and clock.
type loginEnv struct {
	t        *testing.T
	s        *store.Store
	broker   *taratest.FakeBroker
	r        *Router
	live     *fakeLoginIssuer
	clock    *fakeportal.FakeClock
	token    string
	tok      store.Token
	personID int64
}

func healthLoginBrokerWith(state tara.State, offers []authn.Offer, principal *tara.Actor) *taratest.FakeBroker {
	return taratest.NewFakeBroker(taratest.FakeService{
		Name:      testProviderName,
		Title:     "Terviseportaal",
		State:     state,
		Principal: principal,
		Actors: []tara.KnownActor{
			{Actor: tara.Actor{ID: ruleOwnerCode, Name: "Mari", Kind: "person", Relation: "SELF"}, Switchable: tara.SwitchYes},
			{Actor: tara.Actor{ID: ruleChildCode, Name: "Jaan", Kind: "person", Relation: "CHILD1"}, Switchable: tara.SwitchYes},
		},
		Offers: offers,
	})
}

func standardOwnerActor() *tara.Actor {
	return &tara.Actor{ID: ruleOwnerCode, Name: "Mari", Kind: "person", Relation: "SELF"}
}

func loginTokenWithGrants(t *testing.T, s *store.Store, label string, mayLogin bool, grants []store.Grant) (string, store.Token) {
	t.Helper()
	token, hash := validToken(t)
	tok, err := s.CreateTokenWithAccess(label, hash,
		store.Access{Grants: grants, MayLogin: mayLogin}, tokenTestNow.Unix(), nil)
	if err != nil {
		t.Fatalf("CreateTokenWithAccess: %v", err)
	}
	return token, tok
}

func ownerGrant(serviceName string) store.Grant {
	return store.Grant{Service: serviceName, PrincipalID: ruleOwnerCode, ActorID: ruleOwnerCode}
}

func newLoginEnvFrom(t *testing.T, s *store.Store, broker tara.Broker,
	live *fakeLoginIssuer, clock *fakeportal.FakeClock,
	providers []service.Provider, personID int64) *loginEnv {
	t.Helper()
	r, err := New(Options{
		Broker:   broker,
		Store:    s,
		Services: providers,
		Clock:    clock,
		Hosts:    []string{"127.0.0.1:8787"},
		Live:     live,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return &loginEnv{t: t, s: s, r: r, live: live, clock: clock, personID: personID}
}

func newLoginEnvWith(t *testing.T, state tara.State, offers []authn.Offer,
	wrap func(*taratest.FakeBroker) tara.Broker) *loginEnv {
	t.Helper()
	s := openTestStore(t)
	personID := seedRuleLogin(t, s)
	if offers == nil {
		offers = []authn.Offer{qrToolOffer}
	}
	broker := healthLoginBrokerWith(state, offers, standardOwnerActor())
	var b tara.Broker = broker
	if wrap != nil {
		b = wrap(broker)
	}
	live := &fakeLoginIssuer{}
	clock := fakeportal.NewFakeClock(tokenTestNow)
	env := newLoginEnvFrom(t, s, b, live, clock, []service.Provider{testProvider{}}, personID)
	env.broker = broker
	env.token, env.tok = loginTokenWithGrants(t, s, "laptop", true, []store.Grant{ownerGrant(testProviderName)})
	return env
}

func newLoginStore(t *testing.T) (*store.Store, int64) {
	t.Helper()
	s := openTestStore(t)
	return s, seedRuleLogin(t, s)
}

func loginAgent(t *testing.T, r *Router, token string) agent {
	t.Helper()
	a, ok, err := r.resolve(token)
	if err != nil {
		t.Fatal("resolving the test token failed")
	}
	if !ok {
		t.Fatal("the test token did not resolve")
	}
	return a
}

func callLogin(t *testing.T, r *Router, a agent, args string) *mcp.CallToolResult {
	t.Helper()
	ctx := context.WithValue(context.Background(), agentKey{}, a)
	res, err := r.handleLogin(ctx, callRequest(toolLogin, args))
	if err != nil {
		t.Fatal("the login handler returned a protocol error")
	}
	if res == nil {
		t.Fatal("the login handler returned no result")
	}
	return res
}

type loginAnswerJSON struct {
	State       string `json:"state"`
	Surface     string `json:"surface"`
	URL         string `json:"url"`
	QRText      string `json:"qr_text"`
	ControlCode string `json:"control_code"`
	Note        string `json:"note"`
	Next        string `json:"next"`
}

func decodeLoginAnswer(t *testing.T, res *mcp.CallToolResult) loginAnswerJSON {
	t.Helper()
	if res.IsError {
		t.Fatal("the login call answered a tool error")
	}
	var out loginAnswerJSON
	if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
		t.Fatal("the login answer is not JSON of the contract shape")
	}
	return out
}

func requireLoginErrorText(t *testing.T, res *mcp.CallToolResult, want string) {
	t.Helper()
	if !res.IsError {
		t.Fatal("the login call succeeded, want a tool error")
	}
	if got := resultText(t, res); got != want {
		t.Errorf("the login tool error = %q, want %q", got, want)
	}
}

func brokerCallsWith(b *taratest.FakeBroker, method string) []taratest.Call {
	var out []taratest.Call
	for _, c := range b.Calls() {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func loginAuditRows(t *testing.T, s *store.Store) []store.AuditRow {
	t.Helper()
	rows, err := s.AuditList(0, 100)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	return rows
}

func auditContains(rows []store.AuditRow, needle string) bool {
	if needle == "" {
		return false
	}
	for _, row := range rows {
		for _, value := range []string{row.Kind, row.Agent, row.Service, row.Tool,
			row.RequestedActor, row.VerifiedActor, row.Outcome} {
			if strings.Contains(value, needle) {
				return true
			}
		}
	}
	return false
}

// promptBroker is the fake broker whose BeginLogin injects a device link or
// comparison code into the started attempt, so that the router can be shown to
// return a fresh bounded QR text or code. It can also run a hook at the moment
// portal activity has happened.
type promptBroker struct {
	*taratest.FakeBroker
	deviceLink  string
	controlCode string
	onBegin     func()
}

func (b *promptBroker) BeginLogin(serviceName string, opt tara.LoginOptions) (string, error) {
	id, err := b.FakeBroker.BeginLogin(serviceName, opt)
	if err == nil {
		if b.onBegin != nil {
			b.onBegin()
		}
		view := b.FakeBroker.Login(serviceName)
		if view.AttemptID == id {
			view.DeviceLink = b.deviceLink
			view.ControlCode = b.controlCode
			b.FakeBroker.SetLogin(serviceName, view)
		}
	}
	return id, err
}

var (
	qrToolOffer = authn.Offer{
		Binding: "govsso", Provider: "govsso", Method: authn.MethodSmartIDQR,
		Input: authn.InputNone, Surface: authn.SurfaceQRLink,
	}
	pushToolOffer = authn.Offer{
		Binding: "smit", Provider: "direct", Method: authn.MethodSmartIDCode,
		Input: authn.InputPersonalCode, Surface: authn.SurfaceCompare, StoredPush: true,
	}
)

// namedProvider is the test provider under another service name, for the rate
// limit's per-service isolation.
type namedProvider struct {
	testProvider
	name string
}

func (p namedProvider) Name() string { return p.name }

// TestLoginToolNoGrant: without a live MayLogin authorization, a matching
// grant and an enabled service with a known principal, the login tool refuses
// before starting anything.
func TestLoginToolNoGrant(t *testing.T) {
	t.Run("no may-login flag", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, nil, nil)
		token, _ := loginTokenWithGrants(t, env.s, "no-flag", false, []store.Grant{ownerGrant(testProviderName)})
		a := loginAgent(t, env.r, token)
		res := callLogin(t, env.r, a, `{"service":"health"}`)
		requireLoginErrorText(t, res, "denied: login is not allowed for this token")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
		if got := len(env.live.calls()); got != 0 {
			t.Errorf("issued viewer URLs = %d, want 0", got)
		}
	})

	t.Run("no grant", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, nil, nil)
		grants := []store.Grant{{Service: testProviderName, PrincipalID: ruleChildCode, ActorID: ruleChildCode}}
		token, _ := loginTokenWithGrants(t, env.s, "other-grant", true, grants)
		a := loginAgent(t, env.r, token)
		res := callLogin(t, env.r, a, `{"service":"health"}`)
		requireLoginErrorText(t, res, "denied: login is not allowed for this token")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
		if got := len(env.live.calls()); got != 0 {
			t.Errorf("issued viewer URLs = %d, want 0", got)
		}
	})

	t.Run("stale grant removed after resolve", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, nil, nil)
		a := loginAgent(t, env.r, env.token)
		if err := deleteGrant(env.s, testProviderName, ruleOwnerCode, ruleOwnerCode); err != nil {
			t.Fatal("removing the grant fixture failed")
		}
		res := callLogin(t, env.r, a, `{"service":"health"}`)
		requireLoginErrorText(t, res, "denied: login is not allowed for this token")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
		if got := len(env.live.calls()); got != 0 {
			t.Errorf("issued viewer URLs = %d, want 0", got)
		}
	})

	t.Run("stale may-login removed after resolve", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, nil, nil)
		a := loginAgent(t, env.r, env.token)
		if err := env.s.ReplaceAccess(env.tok.ID, store.Access{
			Grants: []store.Grant{ownerGrant(testProviderName)}, MayLogin: false,
		}, tokenTestNow.Unix(), nil); err != nil {
			t.Fatalf("ReplaceAccess: %v", err)
		}
		res := callLogin(t, env.r, a, `{"service":"health"}`)
		requireLoginErrorText(t, res, "denied: login is not allowed for this token")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
		if got := len(env.live.calls()); got != 0 {
			t.Errorf("issued viewer URLs = %d, want 0", got)
		}
	})

	t.Run("disabled in store", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, nil, nil)
		if err := env.s.SetServiceEnabled(testProviderName, false, nil); err != nil {
			t.Fatalf("SetServiceEnabled: %v", err)
		}
		a := loginAgent(t, env.r, env.token)
		res := callLogin(t, env.r, a, `{"service":"health"}`)
		requireLoginErrorText(t, res, "denied: login is not allowed for this token")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
		if got := len(env.live.calls()); got != 0 {
			t.Errorf("issued viewer URLs = %d, want 0", got)
		}
	})

	t.Run("disabled service", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, nil, nil)
		if err := env.broker.Disable(testProviderName, "admin"); err != nil {
			t.Fatalf("Disable: %v", err)
		}
		a := loginAgent(t, env.r, env.token)
		res := callLogin(t, env.r, a, `{"service":"health"}`)
		requireLoginErrorText(t, res, "denied: the service is disabled")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
		if got := len(env.live.calls()); got != 0 {
			t.Errorf("issued viewer URLs = %d, want 0", got)
		}
	})

	t.Run("missing principal", func(t *testing.T) {
		s, personID := newLoginStore(t)
		broker := healthLoginBrokerWith(tara.StateNotConnected, nil, nil)
		live := &fakeLoginIssuer{}
		clock := fakeportal.NewFakeClock(tokenTestNow)
		env := newLoginEnvFrom(t, s, broker, live, clock, []service.Provider{testProvider{}}, personID)
		env.broker = broker
		env.token, env.tok = loginTokenWithGrants(t, s, "laptop", true, []store.Grant{ownerGrant(testProviderName)})
		a := loginAgent(t, env.r, env.token)
		res := callLogin(t, env.r, a, `{"service":"health"}`)
		requireLoginErrorText(t, res, "denied: login is not allowed for this token")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
		if got := len(env.live.calls()); got != 0 {
			t.Errorf("issued viewer URLs = %d, want 0", got)
		}
	})
}

// beginCountingBroker counts how many agent attempts actually started: an
// active compatible join returns the same attempt id and must not count as a
// second push.
type beginCountingBroker struct {
	*taratest.FakeBroker
	pushes int
}

func (b *beginCountingBroker) BeginLogin(serviceName string, opt tara.LoginOptions) (string, error) {
	before := b.FakeBroker.Login(serviceName).AttemptID
	id, err := b.FakeBroker.BeginLogin(serviceName, opt)
	if err == nil && id != "" && id != before {
		b.pushes++
	}
	return id, err
}

// TestLoginToolReusesAttempt: two authorized stored-push requests for
// smartid-code join the same attempt, start exactly one push and receive two
// distinct single-use viewer URLs.
func TestLoginToolReusesAttempt(t *testing.T) {
	var cb *beginCountingBroker
	env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{pushToolOffer},
		func(b *taratest.FakeBroker) tara.Broker {
			cb = &beginCountingBroker{FakeBroker: b}
			return cb
		})
	a := loginAgent(t, env.r, env.token)

	first := decodeLoginAnswer(t, callLogin(t, env.r, a, `{"service":"health","method":"smartid-code"}`))
	second := decodeLoginAnswer(t, callLogin(t, env.r, a, `{"service":"health","method":"smartid-code"}`))

	if first.URL == "" || second.URL == "" {
		t.Fatal("a joined login call returned no viewer URL")
	}
	if first.URL == second.URL {
		t.Error("the join returned the same viewer URL instead of a distinct single-use one")
	}
	if first.State != "pending" || second.State != "pending" {
		t.Errorf("login states = {%q, %q}, want pending for both", first.State, second.State)
	}

	issued := env.live.calls()
	if len(issued) != 2 {
		t.Fatalf("issued viewer URLs = %d, want 2", len(issued))
	}
	if issued[0].attemptID == "" || issued[0].attemptID != issued[1].attemptID {
		t.Error("the two issued URLs do not belong to the same attempt")
	}
	if issued[0].tokenID != env.tok.ID || issued[1].tokenID != env.tok.ID {
		t.Error("an issued viewer URL was not bound to the calling token")
	}
	if cb.pushes != 1 {
		t.Errorf("started pushes = %d, want exactly 1", cb.pushes)
	}
	if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 2 {
		t.Errorf("BeginLogin calls = %d, want 2 (the second call still joins through it)", got)
	}
	view := env.broker.Login(testProviderName)
	if view.Revision != 1 {
		t.Errorf("login revision after the join = %d, want 1 (one attempt, one push)", view.Revision)
	}
	if view.AttemptID != issued[0].attemptID {
		t.Error("the broker's active attempt changed on the join")
	}
}

// TestLoginToolAlreadyConnected: a connected service returns already connected
// without a ticket or any portal action, and still counts against the limit.
func TestLoginToolAlreadyConnected(t *testing.T) {
	env := newLoginEnvWith(t, tara.StateConnected, nil, nil)
	a := loginAgent(t, env.r, env.token)

	requireLoginErrorText(t, callLogin(t, env.r, a, `{"service":"health","method":"mobile-id"}`),
		"bad_request: login method is not offered")
	requireLoginErrorText(t, callLogin(t, env.r, a, `{"service":"health","binding":"nosuch"}`),
		"bad_request: login binding is not available")

	for i := 0; i < 3; i++ {
		args := `{"service":"health"}`
		if i == 0 {
			args = `{"service":"health","binding":"govsso","method":"smartid-qr"}`
		}
		ans := decodeLoginAnswer(t, callLogin(t, env.r, a, args))
		if ans.State != "connected" {
			t.Errorf("connected login state = %q, want %q", ans.State, "connected")
		}
		if ans.URL != "" || ans.QRText != "" || ans.ControlCode != "" {
			t.Error("an already connected reply carried a viewer URL, QR text or comparison code")
		}
		if ans.Note != "already connected" {
			t.Errorf("connected note = %q, want %q", ans.Note, "already connected")
		}
		if ans.Next != "" {
			t.Errorf("connected next = %q, want empty", ans.Next)
		}
	}
	if got := len(env.live.calls()); got != 0 {
		t.Errorf("issued viewer URLs for connected replies = %d, want 0", got)
	}
	if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
		t.Errorf("BeginLogin calls for connected replies = %d, want 0", got)
	}

	fourth := callLogin(t, env.r, a, `{"service":"health"}`)
	requireLoginErrorText(t, fourth, "denied: too many login attempts, wait")
	if got := len(env.live.calls()); got != 0 {
		t.Errorf("issued viewer URLs after the limit = %d, want 0", got)
	}
	rows := loginAuditRows(t, env.s)
	var okRows, deniedRows int
	for _, row := range rows {
		if row.Tool != toolLogin {
			continue
		}
		switch row.Kind {
		case "call":
			if row.Outcome == "ok" {
				okRows++
			}
		case "denied":
			deniedRows++
		}
	}
	if okRows != 3 || deniedRows != 3 {
		t.Errorf("audit rows = %d call ok and %d denied, want 3 and 3", okRows, deniedRows)
	}
}

// TestLoginRateLimit: at most three authorized login calls fit in any rolling
// ten minutes per service, across tokens, joins and connected replies, with
// another service unaffected.
func TestLoginRateLimit(t *testing.T) {
	t.Run("two tokens share the limit", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, nil, nil)
		tokenB, _ := loginTokenWithGrants(t, env.s, "phone", true, []store.Grant{ownerGrant(testProviderName)})
		agentA := loginAgent(t, env.r, env.token)
		agentB := loginAgent(t, env.r, tokenB)

		first := decodeLoginAnswer(t, callLogin(t, env.r, agentA, `{"service":"health"}`))
		second := decodeLoginAnswer(t, callLogin(t, env.r, agentB, `{"service":"health"}`))
		third := decodeLoginAnswer(t, callLogin(t, env.r, agentA, `{"service":"health"}`))
		if first.URL == "" || second.URL == "" || third.URL == "" {
			t.Fatal("one of the first three authorized login calls returned no viewer URL")
		}
		if first.URL == second.URL || first.URL == third.URL || second.URL == third.URL {
			t.Error("the three authorized calls did not receive distinct viewer URLs")
		}

		fourth := callLogin(t, env.r, agentB, `{"service":"health"}`)
		requireLoginErrorText(t, fourth, "denied: too many login attempts, wait")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 3 {
			t.Errorf("BeginLogin calls = %d, want 3", got)
		}
		if got := len(env.live.calls()); got != 3 {
			t.Errorf("issued viewer URLs = %d, want 3", got)
		}
	})

	t.Run("races admit exactly three", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, nil, nil)
		tokenB, _ := loginTokenWithGrants(t, env.s, "phone", true, []store.Grant{ownerGrant(testProviderName)})
		agents := []agent{loginAgent(t, env.r, env.token), loginAgent(t, env.r, tokenB)}

		const workers = 8
		results := make([]*mcp.CallToolResult, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			a := agents[i%len(agents)]
			wg.Add(1)
			go func(i int, a agent) {
				defer wg.Done()
				ctx := context.WithValue(context.Background(), agentKey{}, a)
				res, err := env.r.handleLogin(ctx, callRequest(toolLogin, `{"service":"health"}`))
				if err != nil || res == nil {
					results[i] = nil
					return
				}
				results[i] = res
			}(i, a)
		}
		wg.Wait()

		allowed, denied := 0, 0
		for _, res := range results {
			if res == nil {
				t.Fatal("a racing login call returned no result")
			}
			if !res.IsError {
				allowed++
				continue
			}
			denied++
			if got := resultText(t, res); got != "denied: too many login attempts, wait" {
				t.Errorf("a refused racing call returned %q, want the fixed limit error", got)
			}
		}
		if allowed != 3 || denied != workers-3 {
			t.Errorf("racing calls allowed=%d denied=%d, want 3 and %d", allowed, denied, workers-3)
		}
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 3 {
			t.Errorf("BeginLogin calls = %d, want 3", got)
		}
		if got := len(env.live.calls()); got != 3 {
			t.Errorf("issued viewer URLs = %d, want 3", got)
		}
	})

	t.Run("rolling boundary", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, nil, nil)
		a := loginAgent(t, env.r, env.token)
		for i := 0; i < 3; i++ {
			_ = decodeLoginAnswer(t, callLogin(t, env.r, a, `{"service":"health"}`))
		}
		env.clock.Advance(10*time.Minute - time.Second)
		requireLoginErrorText(t, callLogin(t, env.r, a, `{"service":"health"}`),
			"denied: too many login attempts, wait")

		env.clock.Advance(time.Second)
		for i := 0; i < 3; i++ {
			_ = decodeLoginAnswer(t, callLogin(t, env.r, a, `{"service":"health"}`))
		}
		requireLoginErrorText(t, callLogin(t, env.r, a, `{"service":"health"}`),
			"denied: too many login attempts, wait")
		if got := len(env.live.calls()); got != 6 {
			t.Errorf("issued viewer URLs = %d, want 3 before and 3 after the boundary", got)
		}
	})

	t.Run("another service", func(t *testing.T) {
		s, personID := newLoginStore(t)
		const otherService = "emta"
		if err := s.SetServiceEnabled(otherService, true, nil); err != nil {
			t.Fatalf("SetServiceEnabled: %v", err)
		}
		at := tokenTestNow.Unix()
		err := s.SaveLogin(store.Principal{ID: ruleOwnerCode, Name: "Mari"}, store.Session{
			Service: otherService, UserAgent: "router-test",
			ExpiresAt: at + 3600, RefreshedAt: at, CreatedAt: at, LoginPerson: true,
		})
		if err != nil {
			t.Fatalf("SaveLogin: %v", err)
		}
		broker := taratest.NewFakeBroker(
			taratest.FakeService{
				Name: testProviderName, Title: "Terviseportaal", State: tara.StateNotConnected,
				Principal: standardOwnerActor(), Offers: []authn.Offer{qrToolOffer},
			},
			taratest.FakeService{
				Name: otherService, Title: "Maksu- ja Tolliamet", State: tara.StateNotConnected,
				Principal: standardOwnerActor(), Offers: []authn.Offer{qrToolOffer},
			},
		)
		live := &fakeLoginIssuer{}
		clock := fakeportal.NewFakeClock(tokenTestNow)
		providers := []service.Provider{testProvider{}, namedProvider{name: otherService}}
		env := newLoginEnvFrom(t, s, broker, live, clock, providers, personID)
		env.broker = broker
		env.token, env.tok = loginTokenWithGrants(t, s, "laptop", true,
			[]store.Grant{ownerGrant(testProviderName), ownerGrant(otherService)})
		a := loginAgent(t, env.r, env.token)

		for i := 0; i < 3; i++ {
			_ = decodeLoginAnswer(t, callLogin(t, env.r, a, `{"service":"health"}`))
		}
		requireLoginErrorText(t, callLogin(t, env.r, a, `{"service":"health"}`),
			"denied: too many login attempts, wait")

		ans := decodeLoginAnswer(t, callLogin(t, env.r, a, `{"service":"emta"}`))
		if ans.URL == "" || ans.State != "pending" {
			t.Fatal("the other service's authorized login did not start after health reached its limit")
		}
		issued := env.live.calls()
		if len(issued) != 4 || issued[3].service != otherService {
			t.Errorf("issued viewer URLs = %d, want 3 for health and 1 for the other service", len(issued))
		}
	})
}

// TestNoAgentIdentifiers: extra and duplicate argument keys, including any
// personal identifiers or actor selectors, are refused before the broker is
// touched.
func TestNoAgentIdentifiers(t *testing.T) {
	env := newLoginEnvWith(t, tara.StateNotConnected, nil, nil)
	a := loginAgent(t, env.r, env.token)
	env.broker.ResetCalls()

	const phoneMarker = "+37255550123"
	cases := []struct{ name, args string }{
		{"phone", `{"service":"health","phone":"` + phoneMarker + `"}`},
		{"id code", `{"service":"health","id_code":"` + ruleChildCode + `"}`},
		{"personal code", `{"service":"health","personal_code":"` + ruleOwnerCode + `"}`},
		{"as", `{"service":"health","as":"` + ruleChildCode + `"}`},
		{"actor", `{"service":"health","actor":"` + ruleChildCode + `"}`},
		{"card", `{"service":"health","card":true}`},
		{"duplicate service", `{"service":"health","service":"health"}`},
		{"duplicate method", `{"service":"health","method":"smartid-qr","method":"mobile-id"}`},
		{"duplicate binding", `{"service":"health","binding":"a","binding":"b"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := callLogin(t, env.r, a, tc.args)
			requireLoginErrorText(t, res, "bad_request: invalid arguments")
		})
	}
	if got := len(env.broker.Calls()); got != 0 {
		t.Errorf("broker calls after invalid argument sets = %d, want 0", got)
	}
	if got := len(env.live.calls()); got != 0 {
		t.Errorf("issued viewer URLs after invalid argument sets = %d, want 0", got)
	}
	rows := loginAuditRows(t, env.s)
	for _, marker := range []string{ruleOwnerCode, ruleChildCode, phoneMarker} {
		if auditContains(rows, marker) {
			t.Error("a refused login argument leaked into the audit table")
		}
	}
}

// TestLoginToolStartsAttempt: an authorized call starts one agent attempt,
// writes its audit row before the portal is touched, returns the fresh bounded
// picture or comparison code, and withholds the answer when it cannot be
// audited or delivered under the result limit.
func TestLoginToolStartsAttempt(t *testing.T) {
	t.Run("starts a QR attempt with audit and bounded result", func(t *testing.T) {
		const deviceLink = "https://smart-id.example/device?token=SYNTHETIC-MARKER"
		var pb *promptBroker
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{qrToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				pb = &promptBroker{FakeBroker: b, deviceLink: deviceLink}
				return pb
			})
		a := loginAgent(t, env.r, env.token)
		res := callLogin(t, env.r, a, `{"service":"health"}`)
		body := resultText(t, res)
		ans := decodeLoginAnswer(t, res)
		if ans.State != "pending" || ans.Surface != "qr-link" {
			t.Errorf("login answer state/surface = {%q, %q}, want {pending, qr-link}", ans.State, ans.Surface)
		}
		if len(body) > tara.ResultLimit {
			t.Errorf("login answer is %d bytes, want at most %d", len(body), tara.ResultLimit)
		}
		issued := env.live.calls()
		if len(issued) != 1 || issued[0].url == "" {
			t.Fatalf("issued viewer URLs = %d, want 1", len(issued))
		}
		if ans.URL != issued[0].url {
			t.Error("the answer did not carry the issued viewer URL")
		}
		if ans.QRText == "" {
			t.Error("a pending QR attempt returned no qr_text")
		}
		if strings.Contains(ans.QRText, "SYNTHETIC-MARKER") || strings.Contains(body, "SYNTHETIC-MARKER") {
			t.Error("the raw device link appeared in the login answer")
		}
		if ans.ControlCode != "" {
			t.Error("a QR-only attempt returned a comparison code")
		}
		if ans.Note == "" || ans.Next == "" {
			t.Error("the login answer omitted its note or next guidance")
		}

		begins := brokerCallsWith(env.broker, "BeginLogin")
		if len(begins) != 1 {
			t.Fatalf("BeginLogin calls = %d, want 1", len(begins))
		}
		opt := begins[0].Login
		if opt.Source != tara.Agent || opt.TokenID != env.tok.ID ||
			opt.ExpectedPrincipal != ruleOwnerCode || opt.Phone != "" || opt.IDCode != "" {
			t.Error("BeginLogin was not called with the agent source, token, expected principal and no inputs")
		}
		if opt.Binding != "govsso" || opt.Method != tara.LoginSmartIDQR {
			t.Errorf("default selection = {%q, %q}, want the available QR offer", opt.Binding, opt.Method)
		}
		attemptID := env.broker.Login(testProviderName).AttemptID
		if issued[0].service != testProviderName || issued[0].attemptID != attemptID ||
			issued[0].tokenID != env.tok.ID {
			t.Error("the viewer URL was not issued for the started attempt and calling token")
		}

		rows := loginAuditRows(t, env.s)
		if len(rows) != 1 {
			t.Fatalf("audit rows = %d, want 1", len(rows))
		}
		row := rows[0]
		if row.Kind != "call" || row.Agent != "laptop" || row.Service != testProviderName ||
			row.Tool != toolLogin || row.Outcome != "ok" || row.FinishedAt == 0 {
			t.Error("the login call audit row is not the finished call row of this tool")
		}
		if row.At != tokenTestNow.Unix() || row.FinishedAt != tokenTestNow.Unix() {
			t.Error("the login call audit times are not the injected clock's time")
		}
		if want := "person:" + strconv.FormatInt(env.personID, 10); row.VerifiedActor != want {
			t.Error("the login call audit row did not record the opaque verified principal reference")
		}
		if auditContains(rows, ruleOwnerCode) {
			t.Error("a raw personal code appeared in the audit table")
		}
	})

	t.Run("stored push includes comparison code", func(t *testing.T) {
		const controlCode = "0042"
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{pushToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				return &promptBroker{FakeBroker: b, controlCode: controlCode}
			})
		a := loginAgent(t, env.r, env.token)
		res := callLogin(t, env.r, a, `{"service":"health","method":"smartid-code"}`)
		body := resultText(t, res)
		ans := decodeLoginAnswer(t, res)
		if ans.State != "pending" || ans.Surface != "compare" {
			t.Errorf("login answer state/surface = {%q, %q}, want {pending, compare}", ans.State, ans.Surface)
		}
		if ans.ControlCode != controlCode {
			t.Errorf("comparison code = %q, want the four digits with leading zero", ans.ControlCode)
		}
		if ans.URL == "" {
			t.Error("a stored-push login returned no viewer URL")
		}
		if strings.Contains(body, ruleOwnerCode) {
			t.Error("a personal code appeared in the login answer")
		}
		if len(body) > tara.ResultLimit {
			t.Errorf("login answer is %d bytes, want at most %d", len(body), tara.ResultLimit)
		}
		begins := brokerCallsWith(env.broker, "BeginLogin")
		if len(begins) != 1 {
			t.Fatalf("BeginLogin calls = %d, want 1", len(begins))
		}
		if begins[0].Login.Method != tara.LoginSmartIDCode || begins[0].Login.Binding != "smit" ||
			begins[0].Login.Phone != "" || begins[0].Login.IDCode != "" {
			t.Error("the stored push was not started as a selector-only stored-push attempt")
		}
	})

	t.Run("default is available QR only", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{pushToolOffer}, nil)
		a := loginAgent(t, env.r, env.token)
		res := callLogin(t, env.r, a, `{"service":"health"}`)
		requireLoginErrorText(t, res, "bad_request: login method is not offered")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
		if got := len(env.live.calls()); got != 0 {
			t.Errorf("issued viewer URLs = %d, want 0", got)
		}
	})

	t.Run("card method refused", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{qrToolOffer}, nil)
		a := loginAgent(t, env.r, env.token)
		res := callLogin(t, env.r, a, `{"service":"health","method":"id-card"}`)
		requireLoginErrorText(t, res, "bad_request: an agent may not use local signing")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
		if got := len(env.live.calls()); got != 0 {
			t.Errorf("issued viewer URLs = %d, want 0", got)
		}
	})

	t.Run("unsupported selection", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{qrToolOffer}, nil)
		a := loginAgent(t, env.r, env.token)
		requireLoginErrorText(t, callLogin(t, env.r, a, `{"service":"health","method":"mobile-id"}`),
			"bad_request: login method is not offered")
		requireLoginErrorText(t, callLogin(t, env.r, a, `{"service":"health","binding":"nosuch"}`),
			"bad_request: login binding is not available")
		if got := len(brokerCallsWith(env.broker, "BeginLogin")); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0", got)
		}
		if got := len(env.live.calls()); got != 0 {
			t.Errorf("issued viewer URLs = %d, want 0", got)
		}
	})

	t.Run("snapshot too large omits qr text", func(t *testing.T) {
		const deviceLink = "https://smart-id.example/device?token=SYNTHETIC-SMALL"
		var live *fakeLoginIssuer
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{qrToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				return &promptBroker{FakeBroker: b, deviceLink: deviceLink}
			})
		live = env.live
		live.urlFor = func(int) string {
			return "http://127.0.0.1:8788/live/" + strings.Repeat("a", 64400)
		}
		a := loginAgent(t, env.r, env.token)
		res := callLogin(t, env.r, a, `{"service":"health"}`)
		body := resultText(t, res)
		ans := decodeLoginAnswer(t, res)
		if len(body) > tara.ResultLimit {
			t.Errorf("login answer is %d bytes, want at most %d", len(body), tara.ResultLimit)
		}
		if ans.URL == "" {
			t.Error("the page URL was omitted together with the oversized picture")
		}
		if ans.QRText != "" {
			t.Error("qr_text was returned even though the snapshot could not fit under the result limit")
		}
		if !strings.Contains(ans.Note, "stale") && !strings.Contains(ans.Note, "fresh") {
			t.Errorf("note = %q, want the stale-picture warning", ans.Note)
		}
	})

	t.Run("oversized result withholds and invalidates ticket", func(t *testing.T) {
		var live *fakeLoginIssuer
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{qrToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				return &promptBroker{FakeBroker: b, deviceLink: "https://smart-id.example/device?token=SYNTHETIC-OVERSIZE"}
			})
		live = env.live
		live.urlFor = func(int) string {
			return "http://127.0.0.1:8788/live/" + strings.Repeat("a", tara.ResultLimit+100)
		}
		a := loginAgent(t, env.r, env.token)
		res := callLogin(t, env.r, a, `{"service":"health"}`)
		requireLoginErrorText(t, res, "upstream_failure: result too large")
		issued := live.calls()
		if len(issued) != 1 {
			t.Fatalf("issued viewer URLs = %d, want 1", len(issued))
		}
		inv := live.invalidationList()
		if len(inv) != 1 || inv[0] != issued[0].url {
			t.Error("the undelivered viewer ticket was not invalidated")
		}
		rows := loginAuditRows(t, env.s)
		if len(rows) != 1 || rows[0].Outcome != "upstream_failure" || rows[0].FinishedAt == 0 {
			t.Error("the oversized login call was not audited as a finished upstream failure")
		}
	})

	t.Run("obsolete comparison code is reloaded after issuance", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{pushToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				return &promptBroker{FakeBroker: b, controlCode: "0042"}
			})
		env.live.onIssue = func() {
			view := env.broker.Login(testProviderName)
			view.ControlCode = "1111"
			view.Revision = 2
			env.broker.SetLogin(testProviderName, view)
		}
		a := loginAgent(t, env.r, env.token)
		ans := decodeLoginAnswer(t, callLogin(t, env.r, a, `{"service":"health","method":"smartid-code"}`))
		if ans.ControlCode != "1111" {
			t.Errorf("comparison code = %q, want the fresh code from after issuance", ans.ControlCode)
		}
		if got := len(env.live.invalidationList()); got != 0 {
			t.Errorf("invalidated tickets = %d, want 0 when the attempt advanced", got)
		}
	})

	t.Run("attempt ending during issuance invalidates ticket", func(t *testing.T) {
		var env *loginEnv
		env = newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{qrToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				return &promptBroker{FakeBroker: b, deviceLink: "https://smart-id.example/device?token=SYNTHETIC-END"}
			})
		env.live.onIssue = func() {
			view := env.broker.Login(testProviderName)
			view.State = "failed"
			env.broker.SetLogin(testProviderName, view)
		}
		a := loginAgent(t, env.r, env.token)
		res := callLogin(t, env.r, a, `{"service":"health"}`)
		requireLoginErrorText(t, res, "upstream_failure: the login attempt could not be confirmed")
		issued := env.live.calls()
		if len(issued) != 1 {
			t.Fatalf("issued viewer URLs = %d, want 1", len(issued))
		}
		inv := env.live.invalidationList()
		if len(inv) != 1 || inv[0] != issued[0].url {
			t.Error("the ticket was not invalidated when the attempt ended during issuance")
		}
	})

	t.Run("cancellation during issuance invalidates ticket", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{qrToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				return &promptBroker{FakeBroker: b, deviceLink: "https://smart-id.example/device?token=SYNTHETIC-CANCEL"}
			})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		env.live.onIssue = func() { cancel() }
		a := loginAgent(t, env.r, env.token)
		callCtx := context.WithValue(ctx, agentKey{}, a)
		res, err := env.r.handleLogin(callCtx, callRequest(toolLogin, `{"service":"health"}`))
		if err != nil {
			t.Fatal("the login handler returned a protocol error")
		}
		if res == nil {
			t.Fatal("the login handler returned no result")
		}
		requireLoginErrorText(t, res, "upstream_failure: login request was cancelled")
		issued := env.live.calls()
		if len(issued) != 1 {
			t.Fatalf("issued viewer URLs = %d, want 1", len(issued))
		}
		inv := env.live.invalidationList()
		if len(inv) != 1 || inv[0] != issued[0].url {
			t.Error("the ticket was not invalidated on cancellation during issuance")
		}
		view := env.broker.Login(testProviderName)
		if view.AttemptID != issued[0].attemptID || view.State != "pending" {
			t.Error("cancellation stopped or replaced the login attempt instead of only withholding the ticket")
		}
	})

	t.Run("cancellation during audit finish invalidates ticket", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{qrToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				return &promptBroker{FakeBroker: b, deviceLink: "https://smart-id.example/device?token=SYNTHETIC-LATE"}
			})
		base := context.WithValue(context.Background(), agentKey{}, loginAgent(t, env.r, env.token))
		ctx := &auditDoneCancelContext{
			Context: base,
			auditDone: func() bool {
				rows, err := env.s.AuditList(0, 10)
				return err == nil && len(rows) == 1 && rows[0].Outcome == "ok"
			},
		}
		res, err := env.r.handleLogin(ctx, callRequest(toolLogin, `{"service":"health"}`))
		if err != nil {
			t.Fatal("the login handler returned a protocol error")
		}
		if res == nil {
			t.Fatal("the login handler returned no result")
		}
		requireLoginErrorText(t, res, "upstream_failure: login request was cancelled")
		issued := env.live.calls()
		if len(issued) != 1 {
			t.Fatalf("issued viewer URLs = %d, want 1", len(issued))
		}
		inv := env.live.invalidationList()
		if len(inv) != 1 || inv[0] != issued[0].url {
			t.Error("the ticket was not invalidated when cancellation arrived during audit completion")
		}
		view := env.broker.Login(testProviderName)
		if view.AttemptID != issued[0].attemptID || view.State != "pending" {
			t.Error("late cancellation stopped or replaced the login attempt")
		}
	})

	t.Run("audit failure invalidates ticket", func(t *testing.T) {
		var closedOnce sync.Once
		var env *loginEnv
		env = newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{qrToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				return &promptBroker{FakeBroker: b, onBegin: func() {
					closedOnce.Do(func() { _ = env.s.Close() })
				}}
			})
		a := loginAgent(t, env.r, env.token)
		res := callLogin(t, env.r, a, `{"service":"health"}`)
		requireLoginErrorText(t, res, "storage_failed: audit unavailable")
		issued := env.live.calls()
		if len(issued) != 1 {
			t.Fatalf("issued viewer URLs = %d, want 1", len(issued))
		}
		inv := env.live.invalidationList()
		if len(inv) != 1 || inv[0] != issued[0].url {
			t.Error("the ticket was not invalidated when the completion audit failed")
		}
	})
}

// TestLoginAuditServiceName: an unvalidated service selector never reaches an
// audit row, including the early refusal and unknown-service paths.
func TestLoginAuditServiceName(t *testing.T) {
	env := newLoginEnvWith(t, tara.StateNotConnected, nil, nil)
	a := loginAgent(t, env.r, env.token)
	const marker = "+37255550123"
	cases := []struct{ name, args, want string }{
		{"bad method with unconfigured service", `{"service":"` + marker + `","method":"bogus"}`,
			"bad_request: unknown login method"},
		{"unknown service with default selection", `{"service":"` + marker + `"}`,
			"denied: no access to this service"},
		{"unknown service with binding", `{"service":"` + marker + `","binding":"q"}`,
			"denied: no access to this service"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := callLogin(t, env.r, a, tc.args)
			requireLoginErrorText(t, res, tc.want)
		})
	}
	rows := loginAuditRows(t, env.s)
	if len(rows) != len(cases) {
		t.Fatalf("audit rows = %d, want %d", len(rows), len(cases))
	}
	for _, row := range rows {
		if row.Service != "" {
			t.Errorf("audit service = %q, want empty for an unconfigured service", row.Service)
		}
	}
	if auditContains(rows, marker) {
		t.Error("an unvalidated service selector leaked into the audit table")
	}
}

// auditDoneCancelContext reports context.Canceled once the login audit row
// has been completed, modelling a request canceled during AuditFinish.
type auditDoneCancelContext struct {
	context.Context
	auditDone func() bool
}

func (c *auditDoneCancelContext) Err() error {
	if c.auditDone != nil && c.auditDone() {
		return context.Canceled
	}
	return nil
}

// mutexProbeClock reports whether Now ran while the router's rate limit mutex
// was held.
type mutexProbeClock struct {
	now     time.Time
	probe   func() bool // true means the mutex was held during Now
	outside bool
}

func (c *mutexProbeClock) Now() time.Time {
	if c.probe != nil && !c.probe() {
		c.outside = true
	}
	return c.now
}

func (c *mutexProbeClock) After(time.Duration) <-chan time.Time {
	return make(chan time.Time)
}

// TestLoginRateLimitClockInsideMutex: the clock is sampled inside the critical
// section, so concurrent admissions cannot use a stale sampled time.
func TestLoginRateLimitClockInsideMutex(t *testing.T) {
	s := openTestStore(t)
	clock := &mutexProbeClock{now: tokenTestNow}
	r, err := New(Options{
		Broker: taratest.NewFakeBroker(),
		Store:  s,
		Clock:  clock,
		Hosts:  []string{"127.0.0.1:8787"},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	clock.probe = func() bool {
		if r.loginLimitMu.TryLock() {
			r.loginLimitMu.Unlock()
			return false
		}
		return true
	}
	if !r.reserveLoginAttempt(testProviderName) {
		t.Fatal("the first login admission was refused")
	}
	if clock.outside {
		t.Error("the rate clock was sampled outside the rate mutex")
	}
}

// loginProbeBroker records every Login read after arm is called, so that a
// status test can arm the probe after login setup, synchronize each injected
// clock advance with an actual poll, and freeze the clock once the wake
// condition has been observed.
type loginProbeBroker struct {
	*taratest.FakeBroker
	mu      sync.Mutex
	armed   bool
	reads   int
	changed chan struct{}
	onRead  func(n int, v *tara.LoginView)
}

func newLoginProbeBroker(b *taratest.FakeBroker) *loginProbeBroker {
	return &loginProbeBroker{FakeBroker: b}
}

// arm starts recording Login reads after the login setup is finished.
func (b *loginProbeBroker) arm() {
	b.mu.Lock()
	b.armed = true
	b.reads = 0
	b.changed = make(chan struct{})
	b.mu.Unlock()
}

func (b *loginProbeBroker) setOnRead(fn func(n int, v *tara.LoginView)) {
	b.mu.Lock()
	b.onRead = fn
	b.mu.Unlock()
}

func (b *loginProbeBroker) Login(service string) tara.LoginView {
	v := b.FakeBroker.Login(service)
	b.mu.Lock()
	if !b.armed {
		b.mu.Unlock()
		return v
	}
	b.reads++
	n := b.reads
	if b.changed != nil {
		close(b.changed)
		b.changed = make(chan struct{})
	}
	hook := b.onRead
	b.mu.Unlock()
	if hook != nil {
		hook(n, &v)
	}
	return v
}

// awaitRead waits, without moving the clock, for the n-th status Login read.
func (b *loginProbeBroker) awaitRead(t *testing.T, c *loginStatusCall, n int) {
	t.Helper()
	deadline := time.Now().Add(1500 * time.Millisecond)
	for {
		b.mu.Lock()
		armed := b.armed
		reads := b.reads
		changed := b.changed
		b.mu.Unlock()
		if !armed {
			t.Fatal("the login probe was not armed")
		}
		if reads >= n {
			return
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("the login_status handler made %d poll(s), want at least %d", reads, n)
		}
		timer := time.NewTimer(remaining)
		select {
		case <-changed:
			timer.Stop()
		case <-c.done:
			timer.Stop()
			c.result(t)
			t.Fatalf("the login_status handler returned after %d poll(s), want %d", reads, n)
		case <-timer.C:
			t.Fatalf("the login_status handler made %d poll(s), want at least %d", reads, n)
		}
	}
}

type loginStatusOutcome struct {
	res *mcp.CallToolResult
	err error
}

// loginStatusCall is one in-flight login_status handler call.
type loginStatusCall struct {
	out  loginStatusOutcome
	done chan struct{}
}

func launchLoginStatus(r *Router, ctx context.Context, a agent, args string) *loginStatusCall {
	c := &loginStatusCall{done: make(chan struct{})}
	go func() {
		res, err := r.handleLoginStatus(ctx, callRequest(toolLoginStatus, args))
		c.out = loginStatusOutcome{res: res, err: err}
		close(c.done)
	}()
	return c
}

func (c *loginStatusCall) result(t *testing.T) *mcp.CallToolResult {
	t.Helper()
	if c.out.err != nil {
		t.Fatal("the login_status handler returned a protocol error")
	}
	if c.out.res == nil {
		t.Fatal("the login_status handler returned no result")
	}
	return c.out.res
}

func callLoginStatus(t *testing.T, r *Router, a agent, args string) *mcp.CallToolResult {
	t.Helper()
	ctx := context.WithValue(context.Background(), agentKey{}, a)
	res, err := r.handleLoginStatus(ctx, callRequest(toolLoginStatus, args))
	if err != nil {
		t.Fatal("the login_status handler returned a protocol error")
	}
	if res == nil {
		t.Fatal("the login_status handler returned no result")
	}
	return res
}

// waitStatusDone waits without moving the clock for the handler to finish.
func waitStatusDone(t *testing.T, c *loginStatusCall, limit time.Duration) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		select {
		case <-c.done:
			return
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the login_status handler did not return in time")
		}
		time.Sleep(time.Millisecond)
	}
}

// advanceOneStatusPoll waits until the handler is blocked on its clock timer,
// advances exactly one poll interval, and waits for the resulting status poll.
// The clock is never advanced again until the caller asks for the next poll.
func advanceOneStatusPoll(t *testing.T, clock *fakeportal.FakeClock,
	probe *loginProbeBroker, c *loginStatusCall, wantRead int) {
	t.Helper()
	select {
	case <-c.done:
		c.result(t)
		t.Fatal("the login_status handler returned before the next poll")
	default:
	}
	clock.WaitWaiters(t, 1)
	clock.Advance(tara.LoginPoll)
	probe.awaitRead(t, c, wantRead)
}

// startAgentLogin starts one authorized agent attempt through the login tool
// and returns its attempt id.
func startAgentLogin(t *testing.T, env *loginEnv, a agent, args string) string {
	t.Helper()
	res := callLogin(t, env.r, a, args)
	if res.IsError {
		t.Fatal("the fixture login call was refused")
	}
	view := env.broker.Login(testProviderName)
	if view.AttemptID == "" {
		t.Fatal("the fixture login call started no attempt")
	}
	return view.AttemptID
}

// TestLoginStatusWaitsThenDone covers the injected-clock wait of the status
// tool: the full timeout, cancellation, an early comparison code, an already
// available code, a terminal state and no charge against the login limit.
func TestLoginStatusWaitsThenDone(t *testing.T) {
	t.Run("timeout returns the pending state after fifty seconds", func(t *testing.T) {
		var probe *loginProbeBroker
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{qrToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				probe = newLoginProbeBroker(b)
				return probe
			})
		a := loginAgent(t, env.r, env.token)
		_ = startAgentLogin(t, env, a, `{"service":"health"}`)
		view := env.broker.Login(testProviderName)
		view.DeviceLink = "https://smart-id.example/device?token=SYNTHETIC-QR-MARKER"
		view.Revision++
		env.broker.SetLogin(testProviderName, view)
		start := env.clock.Now()
		probe.arm()
		c := launchLoginStatus(env.r, context.WithValue(context.Background(), agentKey{}, a), a, `{"service":"health"}`)
		probe.awaitRead(t, c, 1)
		env.clock.WaitWaiters(t, 1)
		env.clock.Advance(49 * time.Second)
		probe.awaitRead(t, c, 2)
		if got := env.clock.Now().Sub(start); got != 49*time.Second {
			t.Errorf("the status wait is at %v of injected time, want 49s", got)
		}
		select {
		case <-c.done:
			t.Fatal("the status wait finished before fifty injected seconds")
		default:
		}
		env.clock.WaitWaiters(t, 1)
		select {
		case <-c.done:
			t.Fatal("the status wait finished immediately before fifty injected seconds")
		default:
		}
		env.clock.Advance(time.Second)
		waitStatusDone(t, c, 1500*time.Millisecond)
		status := c.result(t)
		if elapsed := env.clock.Now().Sub(start); elapsed != 50*time.Second {
			t.Errorf("the status wait advanced %v of injected time, want exactly 50s", elapsed)
		}
		if status.IsError {
			t.Fatal("the timed-out status returned a tool error")
		}
		ans := decodeLoginStatusAnswer(t, status)
		if ans.State != "pending" {
			t.Errorf("status state = %q, want pending", ans.State)
		}
		if ans.QRText == "" {
			t.Error("the timed-out pending status returned no fresh qr_text")
		}
		if ans.ControlCode != "" || ans.Error != "" {
			t.Error("the timed-out status returned a comparison code or error")
		}
		if strings.Contains(resultText(t, status), "SYNTHETIC-QR-MARKER") {
			t.Error("the raw device link appeared in the status answer")
		}
	})

	t.Run("early comparison code stops the wait", func(t *testing.T) {
		var probe *loginProbeBroker
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{pushToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				probe = newLoginProbeBroker(b)
				return probe
			})
		a := loginAgent(t, env.r, env.token)
		attemptID := startAgentLogin(t, env, a, `{"service":"health","method":"smartid-code"}`)
		probe.arm()
		start := env.clock.Now()
		c := launchLoginStatus(env.r, context.WithValue(context.Background(), agentKey{}, a), a, `{"service":"health"}`)
		probe.awaitRead(t, c, 1)
		advanceOneStatusPoll(t, env.clock, probe, c, 2)
		view := env.broker.Login(testProviderName)
		if view.AttemptID != attemptID {
			t.Fatal("the fixture attempt changed before the comparison code")
		}
		view.ControlCode = "0042"
		view.Revision++
		env.broker.SetLogin(testProviderName, view)
		advanceOneStatusPoll(t, env.clock, probe, c, 3)
		elapsed := env.clock.Now().Sub(start)
		waitStatusDone(t, c, 1500*time.Millisecond)
		status := c.result(t)
		if elapsed != 2*tara.LoginPoll {
			t.Errorf("the status wait advanced %v of injected time, want two poll steps", elapsed)
		}
		if status.IsError {
			t.Fatal("the early-code status returned a tool error")
		}
		if got, want := resultText(t, status), `{"state":"pending","control_code":"0042"}`; got != want {
			t.Errorf("status answer = %s, want %s", got, want)
		}
		if strings.Contains(resultText(t, status), attemptID) {
			t.Error("the raw attempt id appeared in the status answer")
		}
	})

	t.Run("already available comparison code returns without waiting", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{pushToolOffer}, nil)
		a := loginAgent(t, env.r, env.token)
		attemptID := startAgentLogin(t, env, a, `{"service":"health","method":"smartid-code"}`)
		view := env.broker.Login(testProviderName)
		view.ControlCode = "0042"
		view.Revision++
		env.broker.SetLogin(testProviderName, view)
		start := env.clock.Now()
		status := callLoginStatus(t, env.r, a, `{"service":"health"}`)
		if !env.clock.Now().Equal(start) {
			t.Error("a status call with an available comparison code advanced the clock")
		}
		if got, want := resultText(t, status), `{"state":"pending","control_code":"0042"}`; got != want {
			t.Errorf("status answer = %s, want %s", got, want)
		}
		if strings.Contains(resultText(t, status), attemptID) {
			t.Error("the raw attempt id appeared in the status answer")
		}
	})

	t.Run("cancellation stops the wait", func(t *testing.T) {
		var probe *loginProbeBroker
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{qrToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				probe = newLoginProbeBroker(b)
				return probe
			})
		a := loginAgent(t, env.r, env.token)
		_ = startAgentLogin(t, env, a, `{"service":"health"}`)
		probe.arm()
		ctx, cancel := context.WithCancel(context.WithValue(context.Background(), agentKey{}, a))
		c := launchLoginStatus(env.r, ctx, a, `{"service":"health"}`)
		probe.awaitRead(t, c, 1)
		advanceOneStatusPoll(t, env.clock, probe, c, 2)
		cancel()
		waitStatusDone(t, c, time.Second)
		status := c.result(t)
		requireLoginErrorText(t, status, "upstream_failure: login request was cancelled")
		if strings.Contains(resultText(t, status), "SYNTHETIC-QR-MARKER") {
			t.Error("a prompt value appeared in the cancelled status answer")
		}
	})

	t.Run("terminal state stops the wait with only state", func(t *testing.T) {
		var probe *loginProbeBroker
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{pushToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				probe = newLoginProbeBroker(b)
				return probe
			})
		a := loginAgent(t, env.r, env.token)
		_ = startAgentLogin(t, env, a, `{"service":"health","method":"smartid-code"}`)
		probe.arm()
		start := env.clock.Now()
		c := launchLoginStatus(env.r, context.WithValue(context.Background(), agentKey{}, a), a, `{"service":"health"}`)
		probe.awaitRead(t, c, 1)
		advanceOneStatusPoll(t, env.clock, probe, c, 2)
		view := env.broker.Login(testProviderName)
		view.State = "done"
		view.Revision++
		env.broker.SetLogin(testProviderName, view)
		advanceOneStatusPoll(t, env.clock, probe, c, 3)
		elapsed := env.clock.Now().Sub(start)
		waitStatusDone(t, c, 1500*time.Millisecond)
		status := c.result(t)
		if elapsed != 2*tara.LoginPoll {
			t.Errorf("the status wait advanced %v of injected time, want two poll steps", elapsed)
		}
		if got, want := resultText(t, status), `{"state":"done"}`; got != want {
			t.Errorf("status answer = %s, want %s", got, want)
		}
	})

	t.Run("verifying state stops the wait", func(t *testing.T) {
		var probe *loginProbeBroker
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{pushToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				probe = newLoginProbeBroker(b)
				return probe
			})
		a := loginAgent(t, env.r, env.token)
		_ = startAgentLogin(t, env, a, `{"service":"health","method":"smartid-code"}`)
		probe.arm()
		c := launchLoginStatus(env.r, context.WithValue(context.Background(), agentKey{}, a), a, `{"service":"health"}`)
		probe.awaitRead(t, c, 1)
		advanceOneStatusPoll(t, env.clock, probe, c, 2)
		view := env.broker.Login(testProviderName)
		view.State = "verifying"
		view.Revision++
		env.broker.SetLogin(testProviderName, view)
		advanceOneStatusPoll(t, env.clock, probe, c, 3)
		waitStatusDone(t, c, 1500*time.Millisecond)
		status := c.result(t)
		if got, want := resultText(t, status), `{"state":"verifying"}`; got != want {
			t.Errorf("status answer = %s, want %s", got, want)
		}
	})

	t.Run("replacement stops the wait without disclosing another attempt", func(t *testing.T) {
		var probe *loginProbeBroker
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{pushToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				probe = newLoginProbeBroker(b)
				return probe
			})
		a := loginAgent(t, env.r, env.token)
		_ = startAgentLogin(t, env, a, `{"service":"health","method":"smartid-code"}`)
		probe.arm()
		c := launchLoginStatus(env.r, context.WithValue(context.Background(), agentKey{}, a), a, `{"service":"health"}`)
		probe.awaitRead(t, c, 1)
		advanceOneStatusPoll(t, env.clock, probe, c, 2)
		env.broker.SetLogin(testProviderName, tara.LoginView{
			AttemptID: "owner-replacement", State: "pending", Source: tara.Owner,
			ControlCode: "0042", DeviceLink: "https://smart-id.example/device?token=SYNTHETIC-OTHER",
			Revision: 1,
		})
		advanceOneStatusPoll(t, env.clock, probe, c, 3)
		waitStatusDone(t, c, 1500*time.Millisecond)
		status := c.result(t)
		if got, want := resultText(t, status), `{"state":""}`; got != want {
			t.Errorf("status answer = %s, want %s", got, want)
		}
		body := resultText(t, status)
		if strings.Contains(body, "0042") || strings.Contains(body, "SYNTHETIC-OTHER") {
			t.Error("a replacement attempt's prompt appeared in the status answer")
		}
	})

	t.Run("status does not charge the login limit", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{pushToolOffer}, nil)
		a := loginAgent(t, env.r, env.token)
		_ = startAgentLogin(t, env, a, `{"service":"health","method":"smartid-code"}`)
		view := env.broker.Login(testProviderName)
		view.ControlCode = "0042"
		view.Revision++
		env.broker.SetLogin(testProviderName, view)
		for i := 0; i < 5; i++ {
			status := callLoginStatus(t, env.r, a, `{"service":"health"}`)
			if status.IsError {
				t.Fatal("a status call was refused")
			}
		}
		for i := 0; i < 2; i++ {
			res := callLogin(t, env.r, a, `{"service":"health","method":"smartid-code"}`)
			if res.IsError {
				t.Fatal("a later login call was refused after status calls")
			}
		}
		requireLoginErrorText(t, callLogin(t, env.r, a, `{"service":"health","method":"smartid-code"}`),
			"denied: too many login attempts, wait")
	})
}

// TestLoginStatusFailureIsFixed: a failed attempt reports only an allowlisted
// fixed message, never arbitrary text that could carry a personal code.
func TestLoginStatusFailureIsFixed(t *testing.T) {
	env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{pushToolOffer}, nil)
	a := loginAgent(t, env.r, env.token)
	_ = startAgentLogin(t, env, a, `{"service":"health","method":"smartid-code"}`)
	const unknownFailure = "SENSITIVE-48151623"

	setFailure := func(msg string) {
		view := env.broker.Login(testProviderName)
		view.State = "failed"
		view.Error = msg
		view.Revision++
		env.broker.SetLogin(testProviderName, view)
	}
	setFailure(unknownFailure)
	status := callLoginStatus(t, env.r, a, `{"service":"health"}`)
	if got, want := resultText(t, status), `{"state":"failed","error":"the login could not be completed"}`; got != want {
		t.Error("an unknown failure text was not replaced by the fixed failure message")
		if strings.Contains(got, unknownFailure) {
			t.Error("the unknown failure text appeared in the status answer")
		}
	}

	setFailure("the login was rejected")
	status = callLoginStatus(t, env.r, a, `{"service":"health"}`)
	if got, want := resultText(t, status), `{"state":"failed","error":"the login was rejected"}`; got != want {
		t.Errorf("status answer = %s, want the allowlisted fixed message", got)
	}
}

type loginStatusAnswerJSON struct {
	State       string `json:"state"`
	QRText      string `json:"qr_text"`
	ControlCode string `json:"control_code"`
	Error       string `json:"error"`
}

func decodeLoginStatusAnswer(t *testing.T, res *mcp.CallToolResult) loginStatusAnswerJSON {
	t.Helper()
	if res.IsError {
		t.Fatal("the login_status call answered a tool error")
	}
	var out loginStatusAnswerJSON
	if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
		t.Fatal("the login_status answer is not JSON of the contract shape")
	}
	return out
}

// TestRevokedDuringWait denies a late prompt when the caller or the attempt's
// starter lost authorization while login_status was waiting.
func TestRevokedDuringWait(t *testing.T) {
	const lateCode = "0042"
	startWaiting := func(t *testing.T, env *loginEnv, probe *loginProbeBroker,
		a agent, args string) *loginStatusCall {
		t.Helper()
		probe.arm()
		c := launchLoginStatus(env.r, context.WithValue(context.Background(), agentKey{}, a), a, args)
		probe.awaitRead(t, c, 1)
		// Wait for an actual status poll before the caller changes anything.
		advanceOneStatusPoll(t, env.clock, probe, c, 2)
		return c
	}
	setLateCode := func(env *loginEnv) {
		view := env.broker.Login(testProviderName)
		view.ControlCode = lateCode
		view.Revision++
		env.broker.SetLogin(testProviderName, view)
	}
	requireDeniedAfterPoll := func(t *testing.T, env *loginEnv, probe *loginProbeBroker,
		c *loginStatusCall, start time.Time) {
		t.Helper()
		advanceOneStatusPoll(t, env.clock, probe, c, 3)
		waitStatusDone(t, c, 1500*time.Millisecond)
		status := c.result(t)
		if elapsed := env.clock.Now().Sub(start); elapsed >= 50*time.Second {
			t.Errorf("the status wait did not stop on the late comparison code (advanced %v)", elapsed)
		}
		requireLoginErrorText(t, status, "denied: login is not allowed for this token")
		if strings.Contains(resultText(t, status), lateCode) {
			t.Error("the late comparison code appeared in the denied status answer")
		}
		rows := loginAuditRows(t, env.s)
		found := false
		for _, row := range rows {
			if row.Tool == toolLoginStatus {
				found = true
				if row.Outcome != "denied" {
					t.Errorf("status audit outcome = %q, want denied", row.Outcome)
				}
			}
			for _, value := range []string{row.Kind, row.Agent, row.Service, row.Tool,
				row.RequestedActor, row.VerifiedActor, row.Outcome} {
				if strings.Contains(value, lateCode) {
					t.Error("a login prompt value appeared in the audit table")
				}
			}
		}
		if !found {
			t.Error("the denied status call left no audit row")
		}
	}

	t.Run("caller token revoked", func(t *testing.T) {
		var probe *loginProbeBroker
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{pushToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				probe = newLoginProbeBroker(b)
				return probe
			})
		a := loginAgent(t, env.r, env.token)
		_ = startAgentLogin(t, env, a, `{"service":"health","method":"smartid-code"}`)
		c := startWaiting(t, env, probe, a, `{"service":"health"}`)
		start := env.clock.Now()
		if err := env.s.RevokeToken(env.tok.ID, env.clock.Now().Unix(), nil); err != nil {
			t.Fatalf("RevokeToken: %v", err)
		}
		setLateCode(env)
		requireDeniedAfterPoll(t, env, probe, c, start)
	})

	t.Run("caller may-login flag removed", func(t *testing.T) {
		var probe *loginProbeBroker
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{pushToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				probe = newLoginProbeBroker(b)
				return probe
			})
		a := loginAgent(t, env.r, env.token)
		_ = startAgentLogin(t, env, a, `{"service":"health","method":"smartid-code"}`)
		c := startWaiting(t, env, probe, a, `{"service":"health"}`)
		start := env.clock.Now()
		if err := env.s.ReplaceAccess(env.tok.ID, store.Access{
			Grants: []store.Grant{ownerGrant(testProviderName)}, MayLogin: false,
		}, env.clock.Now().Unix(), nil); err != nil {
			t.Fatalf("ReplaceAccess: %v", err)
		}
		setLateCode(env)
		requireDeniedAfterPoll(t, env, probe, c, start)
	})

	t.Run("caller grant removed", func(t *testing.T) {
		var probe *loginProbeBroker
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{pushToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				probe = newLoginProbeBroker(b)
				return probe
			})
		a := loginAgent(t, env.r, env.token)
		_ = startAgentLogin(t, env, a, `{"service":"health","method":"smartid-code"}`)
		c := startWaiting(t, env, probe, a, `{"service":"health"}`)
		start := env.clock.Now()
		if err := deleteGrant(env.s, testProviderName, ruleOwnerCode, ruleOwnerCode); err != nil {
			t.Fatalf("deleteGrant: %v", err)
		}
		setLateCode(env)
		requireDeniedAfterPoll(t, env, probe, c, start)
	})

	t.Run("starter token revoked for a joiner", func(t *testing.T) {
		var probe *loginProbeBroker
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{pushToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				probe = newLoginProbeBroker(b)
				return probe
			})
		starter := loginAgent(t, env.r, env.token)
		joinerToken, _ := loginTokenWithGrants(t, env.s, "phone", true,
			[]store.Grant{ownerGrant(testProviderName)})
		joiner := loginAgent(t, env.r, joinerToken)
		_ = startAgentLogin(t, env, starter, `{"service":"health","method":"smartid-code"}`)
		c := startWaiting(t, env, probe, joiner, `{"service":"health"}`)
		start := env.clock.Now()
		if err := env.s.RevokeToken(env.tok.ID, env.clock.Now().Unix(), nil); err != nil {
			t.Fatalf("RevokeToken: %v", err)
		}
		setLateCode(env)
		requireDeniedAfterPoll(t, env, probe, c, start)
	})

	t.Run("caller revoked during final snapshot read", func(t *testing.T) {
		var probe *loginProbeBroker
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{pushToolOffer},
			func(b *taratest.FakeBroker) tara.Broker {
				probe = newLoginProbeBroker(b)
				return probe
			})
		a := loginAgent(t, env.r, env.token)
		_ = startAgentLogin(t, env, a, `{"service":"health","method":"smartid-code"}`)
		c := startWaiting(t, env, probe, a, `{"service":"health"}`)
		setLateCode(env)
		hookErr := make(chan error, 1)
		probe.setOnRead(func(n int, v *tara.LoginView) {
			if n != 4 {
				return
			}
			err := env.s.RevokeToken(env.tok.ID, env.clock.Now().Unix(), nil)
			view := env.broker.Login(testProviderName)
			view.ControlCode = "9999"
			view.Revision++
			env.broker.SetLogin(testProviderName, view)
			v.ControlCode = "9999"
			v.Revision = view.Revision
			hookErr <- err
		})
		advanceOneStatusPoll(t, env.clock, probe, c, 3)
		waitStatusDone(t, c, 1500*time.Millisecond)
		if err := <-hookErr; err != nil {
			t.Fatalf("RevokeToken in the final snapshot read: %v", err)
		}
		status := c.result(t)
		requireLoginErrorText(t, status, "denied: login is not allowed for this token")
		body := resultText(t, status)
		if strings.Contains(body, "9999") || strings.Contains(body, lateCode) {
			t.Error("a comparison code published during the final read appeared in the status answer")
		}
	})
}

// TestChildGrantNoOwnerDisclosure: a token granted only a child identity gets
// only a state field from login_status and never the owner's prompt, identity
// or any other attempt's data.
func TestChildGrantNoOwnerDisclosure(t *testing.T) {
	t.Run("owner-started attempt is hidden behind state only", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, nil, nil)
		const ownerLink = "https://smart-id.example/device?token=SYNTHETIC-OWNER-LINK"
		env.broker.SetLogin(testProviderName, tara.LoginView{
			AttemptID:   "owner-attempt",
			State:       "pending",
			ControlCode: "0042",
			DeviceLink:  ownerLink,
			Source:      tara.Owner,
			Surface:     authn.SurfaceCompare,
			Revision:    1,
		})
		childToken, _ := loginTokenWithGrants(t, env.s, "child-laptop", true,
			[]store.Grant{{Service: testProviderName, PrincipalID: ruleOwnerCode, ActorID: ruleChildCode}})
		a := loginAgent(t, env.r, childToken)
		status := callLoginStatus(t, env.r, a, `{"service":"health"}`)
		if status.IsError {
			t.Fatal("login_status was refused for a child-grant token")
		}
		if got, want := resultText(t, status), `{"state":""}`; got != want {
			t.Errorf("status answer = %s, want %s", got, want)
		}
		body := resultText(t, status)
		if strings.Contains(body, "0042") || strings.Contains(body, "SYNTHETIC-OWNER-LINK") {
			t.Error("the owner-started prompt appeared in the child-grant status answer")
		}
		if strings.Contains(body, "owner-attempt") {
			t.Error("the owner attempt id appeared in the status answer")
		}
	})

	t.Run("done returns only state", func(t *testing.T) {
		env := newLoginEnvWith(t, tara.StateNotConnected, nil, nil)
		childToken, _ := loginTokenWithGrants(t, env.s, "child-laptop", true,
			[]store.Grant{{Service: testProviderName, PrincipalID: ruleOwnerCode, ActorID: ruleChildCode}})
		a := loginAgent(t, env.r, childToken)
		_ = startAgentLogin(t, env, a, `{"service":"health"}`)
		env.broker.FinishLogin(testProviderName, tara.Actor{
			ID: ruleOwnerCode, Name: "Mari", Kind: "person", Relation: "SELF",
		})
		status := callLoginStatus(t, env.r, a, `{"service":"health"}`)
		if status.IsError {
			t.Fatal("login_status was refused after the attempt succeeded")
		}
		if got, want := resultText(t, status), `{"state":"done"}`; got != want {
			t.Errorf("status answer = %s, want %s", got, want)
		}
		body := resultText(t, status)
		if strings.Contains(body, "Mari") || strings.Contains(body, ruleOwnerCode) {
			t.Error("the owner identity appeared in the successful status answer")
		}
	})
}

// rawOfferBroker exposes the configured offers without the fake's visible
// offer filter and counts any BeginLogin attempt.
type rawOfferBroker struct {
	*taratest.FakeBroker
	mu     sync.Mutex
	status tara.Status
	begins int
}

func (b *rawOfferBroker) Status(service string) (tara.Status, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if service != b.status.Service {
		return tara.Status{}, tara.Errf(tara.CodeBadRequest, "unknown service")
	}
	return b.status, nil
}

func (b *rawOfferBroker) BeginLogin(service string, opt tara.LoginOptions) (string, error) {
	b.mu.Lock()
	b.begins++
	b.mu.Unlock()
	return b.FakeBroker.BeginLogin(service, opt)
}

func (b *rawOfferBroker) beginCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.begins
}

// widgetViewBroker makes a normally supported QR agent attempt publish a
// widget-shaped view carrying synthetic prompt data, so the surface gating of
// the agent answer can be checked.
type widgetViewBroker struct {
	*taratest.FakeBroker
	deviceLink  string
	controlCode string
}

func (b *widgetViewBroker) BeginLogin(service string, opt tara.LoginOptions) (string, error) {
	id, err := b.FakeBroker.BeginLogin(service, opt)
	if err != nil {
		return id, err
	}
	view := b.FakeBroker.Login(service)
	if view.AttemptID == id {
		view.Surface = authn.SurfaceWidget
		view.Method = tara.LoginSmartIDCode
		view.DeviceLink = b.deviceLink
		view.ControlCode = b.controlCode
		b.FakeBroker.SetLogin(service, view)
	}
	return id, nil
}

// TestAgentChooserNeedsOwner covers E22-T3: an agent may not select a manual
// push-capable browser chooser; the method stays with the owner and no ticket
// or broker attempt is created.
func TestAgentChooserNeedsOwner(t *testing.T) {
	chooser := authn.Offer{
		Binding: "dokobit", Provider: "dokobit",
		Method: authn.MethodSmartIDCode, Input: authn.InputWidget,
		Surface: authn.SurfaceWidget,
		Choices: []authn.Method{authn.MethodSmartIDCode, authn.MethodMobileID},
	}
	var raw *rawOfferBroker
	env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{chooser},
		func(base *taratest.FakeBroker) tara.Broker {
			raw = &rawOfferBroker{
				FakeBroker: base,
				status: tara.Status{
					Service: testProviderName, Title: "Terviseportaal",
					State: tara.StateNotConnected, Principal: standardOwnerActor(),
					Offers: []authn.Offer{chooser},
				},
			}
			return raw
		})
	a := loginAgent(t, env.r, env.token)
	res := callLogin(t, env.r, a, `{"service":"health","binding":"dokobit","method":"smartid-code"}`)
	requireLoginErrorText(t, res, "bad_request: a manual browser login requires the owner")
	if got := raw.beginCount(); got != 0 {
		t.Errorf("BeginLogin calls = %d, want 0 for an agent manual chooser", got)
	}
	if got := len(env.live.calls()); got != 0 {
		t.Errorf("issued viewer URLs = %d, want 0 for an agent manual chooser", got)
	}
}

// TestWidgetHasNoTextQR covers E22-T3: a widget-only offer is not selectable by
// an agent, and a widget surface never turns widget-owned data into a broker
// comparison code or a fake QR text in the agent response or status answer.
func TestWidgetHasNoTextQR(t *testing.T) {
	t.Run("widget-only offer refused", func(t *testing.T) {
		widget := authn.Offer{
			Binding: "dokobit", Provider: "dokobit",
			Method: authn.MethodSmartIDCode, Input: authn.InputWidget,
			Surface: authn.SurfaceWidget,
		}
		var raw *rawOfferBroker
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{widget},
			func(base *taratest.FakeBroker) tara.Broker {
				raw = &rawOfferBroker{
					FakeBroker: base,
					status: tara.Status{
						Service: testProviderName, Title: "Terviseportaal",
						State: tara.StateNotConnected, Principal: standardOwnerActor(),
						Offers: []authn.Offer{widget},
					},
				}
				return raw
			})
		a := loginAgent(t, env.r, env.token)
		res := callLogin(t, env.r, a, `{"service":"health","method":"smartid-code","binding":"dokobit"}`)
		requireLoginErrorText(t, res, "bad_request: a manual browser login requires the owner")
		if got := raw.beginCount(); got != 0 {
			t.Errorf("BeginLogin calls = %d, want 0 for a widget-only offer", got)
		}
		if got := len(env.live.calls()); got != 0 {
			t.Errorf("issued viewer URLs = %d, want 0 for a widget-only offer", got)
		}
	})

	t.Run("widget view omits text qr and broker code", func(t *testing.T) {
		const (
			deviceLink  = "https://smart-id.example/device?token=SYNTHETIC-WIDGET-LINK"
			controlCode = "7391"
		)
		env := newLoginEnvWith(t, tara.StateNotConnected, []authn.Offer{qrToolOffer},
			func(base *taratest.FakeBroker) tara.Broker {
				return &widgetViewBroker{FakeBroker: base, deviceLink: deviceLink, controlCode: controlCode}
			})
		a := loginAgent(t, env.r, env.token)
		res := callLogin(t, env.r, a, `{"service":"health"}`)
		ans := decodeLoginAnswer(t, res)
		if ans.State != "pending" || ans.Surface != string(authn.SurfaceWidget) {
			t.Errorf("login answer state/surface = {%q, %q}, want {pending, widget}", ans.State, ans.Surface)
		}
		if ans.URL == "" {
			t.Error("the widget login answer carries no viewer URL")
		}
		if ans.QRText != "" {
			t.Error("a widget login answer carried a fake text QR code")
		}
		if ans.ControlCode != "" {
			t.Error("a widget login answer carried a widget comparison code as a broker code")
		}
		body := resultText(t, res)
		if strings.Contains(body, deviceLink) || strings.Contains(body, controlCode) {
			t.Error("a widget login answer leaked widget link or comparison data")
		}

		status := callLoginStatus(t, env.r, a, `{"service":"health"}`)
		statusAns := decodeLoginStatusAnswer(t, status)
		if statusAns.QRText != "" || statusAns.ControlCode != "" {
			t.Error("a widget status answer carried a fake text QR code or broker comparison code")
		}
		statusBody := resultText(t, status)
		if strings.Contains(statusBody, deviceLink) || strings.Contains(statusBody, controlCode) {
			t.Error("a widget status answer leaked widget link or comparison data")
		}
	})
}

// TestStatusArgumentValidation rejects every argument outside the closed
// service-only object before the broker is touched.
func TestStatusArgumentValidation(t *testing.T) {
	env := newLoginEnvWith(t, tara.StateNotConnected, nil, nil)
	a := loginAgent(t, env.r, env.token)
	cases := []struct{ name, args, want string }{
		{"missing service", `{}`, "bad_request: service is required"},
		{"null service", `{"service":null}`, "bad_request: invalid arguments"},
		{"unknown member", `{"service":"health","attempt_id":"x"}`, "bad_request: invalid arguments"},
		{"duplicate service", `{"service":"health","service":"health"}`, "bad_request: invalid arguments"},
		{"method member", `{"service":"health","method":"smartid-qr"}`, "bad_request: invalid arguments"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := callLoginStatus(t, env.r, a, tc.args)
			requireLoginErrorText(t, res, tc.want)
		})
	}
	if got := len(env.broker.Calls()); got != 0 {
		t.Errorf("broker calls after invalid status arguments = %d, want 0", got)
	}
	if got := len(env.live.calls()); got != 0 {
		t.Errorf("issued viewer URLs after invalid status arguments = %d, want 0", got)
	}
}

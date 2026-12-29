package router

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

const (
	confirmTool          = "confirm_send"
	confirmPrivateMarker = "PRIVATE-STATE-MARKER-9a7c"
	confirmPublicMarker  = "PUBLIC-PREVIEW-MARKER-2b4d"
	confirmAccountA      = "EE001234567890124444"
	confirmAccountB      = "EE998765432109874444"
)

type confirmGate struct {
	started chan struct{}
	release chan struct{}
}

type confirmArgs struct {
	Target string `json:"target"`
	Amount int    `json:"amount"`
	Pad    string `json:"pad"`
}

type confirmProvider struct {
	testProvider
	accountMu   sync.Mutex
	account     string
	gateMu      sync.Mutex
	gate        *confirmGate
	earlyWrite  atomic.Bool
	doubleWrite atomic.Bool
}

func (p *confirmProvider) setAccount(v string) {
	p.accountMu.Lock()
	p.account = v
	p.accountMu.Unlock()
}

func (p *confirmProvider) getAccount() string {
	p.accountMu.Lock()
	defer p.accountMu.Unlock()
	return p.account
}

func (p *confirmProvider) setGate(g *confirmGate) {
	p.gateMu.Lock()
	p.gate = g
	p.gateMu.Unlock()
}

func (p *confirmProvider) getGate() *confirmGate {
	p.gateMu.Lock()
	defer p.gateMu.Unlock()
	return p.gate
}

func (p *confirmProvider) Endpoints() []tara.Endpoint {
	return []tara.Endpoint{
		{Name: "state", Method: "GET", Path: "/api/state", AgentReadable: true},
		{Name: "send", Method: "POST", Path: "/api/send", StateChanging: true, AgentWriteTool: confirmTool},
		{Name: "send2", Method: "POST", Path: "/api/send2", StateChanging: true, AgentWriteTool: confirmTool},
	}
}

func (p *confirmProvider) Tools() []service.Tool {
	return []service.Tool{{
		Name:        confirmTool,
		Description: "previews and confirms one transfer",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"target":{"type":"string","description":"the target account"},` +
			`"amount":{"type":"integer","description":"the amount"},` +
			`"pad":{"type":"string","description":"public preview padding"}},` +
			`"additionalProperties":false}`),
		Write:     true,
		Confirmed: true,
		Handler:   p.preview,
		Dispatch:  p.dispatch,
	}}
}

func (p *confirmProvider) preview(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in confirmArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if in.Target == "" {
		return service.Choices{Choices: []map[string]any{
			{"id": "target-a", "name": "Target A"},
			{"id": "target-b", "name": "Target B"},
		}}, nil
	}
	if g := p.getGate(); g != nil {
		g.started <- struct{}{}
		<-g.release
	}
	if p.earlyWrite.Load() {
		_, err := op.Client.Do(ctx, tara.Request{
			Endpoint: "send",
			Header:   http.Header{"Content-Type": []string{"application/json"}},
			Body:     []byte(`{}`),
		})
		return nil, err
	}
	resp, err := op.Client.Do(ctx, tara.Request{Endpoint: "state"})
	if err != nil {
		return nil, err
	}
	if resp.Status != http.StatusOK {
		return nil, tara.Errf(tara.CodeUpstream, "unreadable answer")
	}
	var body struct {
		Account string `json:"account"`
	}
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "unreadable answer")
	}
	last4 := body.Account
	if len(last4) > 4 {
		last4 = last4[len(last4)-4:]
	}
	preview := map[string]any{
		"target":        in.Target,
		"amount":        in.Amount,
		"account_last4": last4,
		"public":        confirmPublicMarker,
	}
	if in.Pad != "" {
		preview["pad"] = in.Pad
	}
	state := []byte(body.Account + "\x00" + in.Target + "\x00" +
		strconv.Itoa(in.Amount) + "\x00" + confirmPrivateMarker)
	return service.Preview{Preview: preview, State: state}, nil
}

func (p *confirmProvider) dispatch(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in confirmArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	data, err := json.Marshal(map[string]any{"target": in.Target, "amount": in.Amount})
	if err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "send failed")
	}
	resp, err := op.Client.Do(ctx, tara.Request{
		Endpoint: "send",
		Header:   http.Header{"Content-Type": []string{"application/json"}},
		Body:     data,
	})
	if err != nil {
		return nil, err
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, tara.Errf(tara.CodeUpstream, "send failed")
	}
	if p.doubleWrite.Load() {
		_, _ = op.Client.Do(ctx, tara.Request{
			Endpoint: "send2",
			Header:   http.Header{"Content-Type": []string{"application/json"}},
			Body:     data,
		})
	}
	return map[string]any{"status": "sent", "target": in.Target}, nil
}

type confirmFixture struct {
	t        *testing.T
	provider *confirmProvider
	fc       *taratest.FakeClient
	broker   *taratest.FakeBroker
	store    *store.Store
	router   *Router
	clock    *fakeportal.FakeClock
	srv      *httptest.Server
	sess     *mcp.ClientSession
	token    string
	logs     *lockedLogBuffer
}

func newConfirmFixture(t *testing.T) *confirmFixture {
	t.Helper()
	provider := &confirmProvider{account: confirmAccountA}
	fc := taratest.NewFakeClient(provider, true)
	fc.OnFunc("state", func(tara.Request) (*tara.Response, error) {
		body, err := json.Marshal(map[string]string{"account": provider.getAccount()})
		if err != nil {
			return nil, tara.Errf(tara.CodeUpstream, "unreadable answer")
		}
		return &tara.Response{Status: http.StatusOK, Body: body}, nil
	}).On("send", 200, `{"status":"sent"}`).On("send2", 200, `{"status":"sent"}`)

	principal := tara.Actor{ID: metaPrincipal, Name: "Mari", Kind: "person", Relation: "SELF"}
	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name:      testProviderName,
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &principal,
		Actors:    metaActors,
		Client:    fc,
	})
	st, err := broker.Status(testProviderName)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	st.SessionGen = 1
	broker.SetStatus(st)

	s := openTestStore(t)
	clock := fakeportal.NewFakeClock(tokenTestNow)
	logs := &lockedLogBuffer{}
	srv := httptest.NewUnstartedServer(nil)
	host := srv.Listener.Addr().String()
	r, err := New(Options{
		Broker:   broker,
		Store:    s,
		Services: []service.Provider{provider},
		Clock:    clock,
		Hosts:    []string{host},
		Logger:   slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv.Config.Handler = r.Handler()
	srv.Start()
	t.Cleanup(srv.Close)

	token, _ := storeToken(t, s, "laptop", metaWriteGrants(metaPrincipal))
	sess := connectMCP(t, srv, token)
	return &confirmFixture{
		t: t, provider: provider, fc: fc, broker: broker, store: s,
		router: r, clock: clock, srv: srv, sess: sess, token: token, logs: logs,
	}
}

func (f *confirmFixture) callArgs(args map[string]any) *mcp.CallToolResult {
	f.t.Helper()
	payload := callPayload(testProviderName, confirmTool, args, "")
	res, err := f.sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: toolCall, Arguments: payload,
	})
	if err != nil {
		f.t.Fatalf("CallTool: %v", err)
	}
	if res == nil {
		f.t.Fatalf("CallTool returned no result")
	}
	return res
}

func (f *confirmFixture) preview(args map[string]any) (id string, res *mcp.CallToolResult) {
	f.t.Helper()
	res = f.callArgs(args)
	if res.IsError {
		f.t.Fatalf("preview answered an error: %s", resultText(f.t, res))
	}
	var out struct {
		Data struct {
			Preview        map[string]any `json:"preview"`
			ConfirmationID string         `json:"confirmation_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(resultText(f.t, res)), &out); err != nil {
		f.t.Fatalf("preview answer is not JSON: %v", err)
	}
	if out.Data.ConfirmationID == "" {
		f.t.Fatal("preview answer has no confirmation_id")
	}
	return out.Data.ConfirmationID, res
}

func (f *confirmFixture) confirm(id string, args map[string]any) *mcp.CallToolResult {
	f.t.Helper()
	full := make(map[string]any, len(args)+2)
	for k, v := range args {
		full[k] = v
	}
	full["confirm"] = true
	full["confirmation_id"] = id
	return f.callArgs(full)
}

func (f *confirmFixture) auditRows() []store.AuditRow {
	f.t.Helper()
	rows, err := f.store.AuditList(0, 50)
	if err != nil {
		f.t.Fatalf("AuditList: %v", err)
	}
	return rows
}

func (f *confirmFixture) countPending() int {
	f.router.confirmMu.Lock()
	defer f.router.confirmMu.Unlock()
	return len(f.router.confirmations)
}

func endpointsOf(reqs []tara.Request) []string {
	out := make([]string, len(reqs))
	for i, r := range reqs {
		out[i] = r.Endpoint
	}
	return out
}

func countEndpoint(reqs []tara.Request, endpoint string) int {
	n := 0
	for _, r := range reqs {
		if r.Endpoint == endpoint {
			n++
		}
	}
	return n
}

func baseArgs() map[string]any {
	return map[string]any{"target": "target-a", "amount": 10}
}

func TestConfirmPreviewPrivateStateAndExplicitYes(t *testing.T) {
	cases := []struct {
		name          string
		confirmValue  any
		id            string
		wantWrite     bool
		wantErrSubstr string
	}{
		{name: "id alone is not a yes", confirmValue: nil, id: "PLACEHOLDER", wantErrSubstr: "confirmation requires confirm true"},
		{name: "confirm false with id", confirmValue: false, id: "PLACEHOLDER", wantErrSubstr: "confirmation requires confirm true"},
		{name: "confirm true without id", confirmValue: true, id: "", wantErrSubstr: "confirmation id is required"},
		{name: "valid pair", confirmValue: true, id: "PLACEHOLDER", wantWrite: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newConfirmFixture(t)
			id, res := f.preview(baseArgs())
			text := resultText(t, res)
			if strings.Contains(text, confirmPrivateMarker) || strings.Contains(text, confirmAccountA) {
				t.Fatal("preview answer leaked private state or the full account")
			}
			if !strings.Contains(text, confirmPublicMarker) || !strings.Contains(text, "4444") {
				t.Fatal("preview answer omitted the public preview")
			}
			if strings.Contains(text, `"state"`) {
				t.Fatal("preview answer carried the private state")
			}
			// The private marker and id never enter logs or audit rows.
			for _, row := range f.auditRows() {
				all := row.Kind + row.Agent + row.Service + row.Tool + row.RequestedActor + row.Outcome + row.VerifiedActor
				if strings.Contains(all, id) || strings.Contains(all, confirmPrivateMarker) {
					t.Fatal("audit row contains the confirmation id or private state")
				}
			}

			args := baseArgs()
			if tc.confirmValue != nil {
				args["confirm"] = tc.confirmValue
			}
			if tc.id != "" {
				useID := tc.id
				if useID == "PLACEHOLDER" {
					useID = id
				}
				args["confirmation_id"] = useID
			}
			got := f.callArgs(args)
			uses := f.fc.Requests()
			if tc.wantWrite {
				if got.IsError {
					t.Fatalf("valid confirmation failed: %s", resultText(t, got))
				}
				if countEndpoint(uses, "send") != 1 {
					t.Fatalf("valid confirmation made %d send request(s), want 1", countEndpoint(uses, "send"))
				}
			} else {
				if !got.IsError || !strings.Contains(resultText(t, got), tc.wantErrSubstr) {
					t.Fatalf("answer = %q, want an error containing %q",
						resultText(t, got), tc.wantErrSubstr)
				}
				if countEndpoint(uses, "send") != 0 {
					t.Fatal("a refused confirmation wrote to the portal")
				}
			}
			if strings.Contains(f.logs.String(), confirmPrivateMarker) || strings.Contains(f.logs.String(), id) {
				t.Fatal("logs contain the private state or confirmation id")
			}
		})
	}
}

func TestConfirmMissingID(t *testing.T) {
	f := newConfirmFixture(t)
	res := f.callArgs(map[string]any{"target": "target-a", "amount": 10, "confirm": true})
	if !res.IsError || !strings.Contains(resultText(t, res), "confirmation id is required") {
		t.Fatalf("answer = %q, want missing id refusal", resultText(t, res))
	}
	if len(f.fc.Requests()) != 0 {
		t.Fatal("a call without an id reached the portal")
	}
}

func TestConfirmExpiredIDWithFakeClock(t *testing.T) {
	f := newConfirmFixture(t)
	id, _ := f.preview(baseArgs())
	f.clock.Advance(10*time.Minute + time.Second)
	res := f.confirm(id, baseArgs())
	if !res.IsError || !strings.Contains(resultText(t, res), "confirmation has expired") {
		t.Fatalf("answer = %q, want expired refusal", resultText(t, res))
	}
	if countEndpoint(f.fc.Requests(), "send") != 0 {
		t.Fatal("an expired id dispatched a write")
	}
}

func TestConfirmReplayAnotherTokenArgumentsAndGrant(t *testing.T) {
	t.Run("replay", func(t *testing.T) {
		f := newConfirmFixture(t)
		id, _ := f.preview(baseArgs())
		if res := f.confirm(id, baseArgs()); res.IsError {
			t.Fatalf("first confirmation failed: %s", resultText(t, res))
		}
		second := f.confirm(id, baseArgs())
		if !second.IsError || !strings.Contains(resultText(t, second), "confirmation is not valid") {
			t.Fatalf("replay answer = %q, want refusal", resultText(t, second))
		}
		if countEndpoint(f.fc.Requests(), "send") != 1 {
			t.Fatal("replay dispatched a second write")
		}
	})

	t.Run("another token", func(t *testing.T) {
		f := newConfirmFixture(t)
		id, _ := f.preview(baseArgs())
		otherToken, _ := storeToken(t, f.store, "tablet", metaWriteGrants(metaPrincipal))
		other := connectMCP(t, f.srv, otherToken)
		args := baseArgs()
		args["confirm"] = true
		args["confirmation_id"] = id
		res, err := other.CallTool(context.Background(), &mcp.CallToolParams{
			Name: toolCall, Arguments: callPayload(testProviderName, confirmTool, args, ""),
		})
		if err != nil {
			t.Fatalf("CallTool on the other token: %v", err)
		}
		if res == nil || !res.IsError {
			t.Fatal("another token confirmed the id")
		}
		if countEndpoint(f.fc.Requests(), "send") != 0 {
			t.Fatal("another token dispatched a write")
		}
	})

	t.Run("changed arguments", func(t *testing.T) {
		f := newConfirmFixture(t)
		original := map[string]any{"target": "target-a", "amount": 10, "pad": "one"}
		id, _ := f.preview(original)
		changed := map[string]any{"target": "target-a", "amount": 10, "pad": "two"}
		res := f.confirm(id, changed)
		if !res.IsError || !strings.Contains(resultText(t, res), "confirmation is not valid") {
			t.Fatalf("answer = %q, want changed-argument refusal", resultText(t, res))
		}
		if countEndpoint(f.fc.Requests(), "send") != 0 {
			t.Fatal("changed arguments dispatched a write")
		}
	})

	t.Run("grant denied", func(t *testing.T) {
		f := newConfirmFixture(t)
		id, _ := f.preview(baseArgs())
		if err := clearGrantWrite(f.store, testProviderName, metaPrincipal, metaPrincipal); err != nil {
			t.Fatalf("clearGrantWrite: %v", err)
		}
		res := f.confirm(id, baseArgs())
		if !res.IsError || !strings.Contains(resultText(t, res), "denied") {
			t.Fatalf("answer = %q, want grant denial", resultText(t, res))
		}
		if countEndpoint(f.fc.Requests(), "send") != 0 {
			t.Fatal("a denied grant dispatched a write")
		}
	})
}

func TestConfirmAnotherSessionSamePerson(t *testing.T) {
	f := newConfirmFixture(t)
	id, _ := f.preview(baseArgs())
	before, err := f.broker.Status(testProviderName)
	if err != nil {
		t.Fatalf("Status before login: %v", err)
	}
	f.broker.FinishLogin(testProviderName, tara.Actor{
		ID: metaPrincipal, Name: "Mari", Kind: "person", Relation: "SELF",
	})
	after, err := f.broker.Status(testProviderName)
	if err != nil {
		t.Fatalf("Status after login: %v", err)
	}
	if after.SessionGen <= before.SessionGen {
		t.Fatalf("a new login of the same person kept generation %d, want it to advance", after.SessionGen)
	}
	res := f.confirm(id, baseArgs())
	if !res.IsError || !strings.Contains(resultText(t, res), "confirmation is not valid") {
		t.Fatalf("answer = %q, want session refusal", resultText(t, res))
	}
	if countEndpoint(f.fc.Requests(), "send") != 0 {
		t.Fatal("another session of the same person dispatched a write")
	}
}

func TestConfirmChangedAccountSameLastFour(t *testing.T) {
	f := newConfirmFixture(t)
	id, res := f.preview(baseArgs())
	if strings.Contains(resultText(t, res), confirmAccountA) {
		t.Fatal("preview leaked the full account")
	}
	f.provider.setAccount(confirmAccountB)
	got := f.confirm(id, baseArgs())
	if !got.IsError || !strings.Contains(resultText(t, got), "confirmation is not valid") {
		t.Fatalf("answer = %q, want changed-state refusal", resultText(t, got))
	}
	if countEndpoint(f.fc.Requests(), "send") != 0 {
		t.Fatal("changed account dispatched a write")
	}
	if strings.Contains(resultText(t, got), confirmPrivateMarker) ||
		strings.Contains(resultText(t, got), confirmAccountA) ||
		strings.Contains(resultText(t, got), confirmAccountB) {
		t.Fatal("refusal leaked private state or account data")
	}
}

func TestConfirmConsumedOnUnknownDelivery(t *testing.T) {
	f := newConfirmFixture(t)
	id, _ := f.preview(baseArgs())
	f.fc.FailTransport("send")
	first := f.confirm(id, baseArgs())
	if !first.IsError || !strings.Contains(resultText(t, first), "delivery_unknown") {
		t.Fatalf("unknown delivery answer = %q, want delivery_unknown", resultText(t, first))
	}
	second := f.confirm(id, baseArgs())
	if !second.IsError || !strings.Contains(resultText(t, second), "confirmation is not valid") {
		t.Fatalf("second use after unknown delivery = %q, want refusal", resultText(t, second))
	}
	if countEndpoint(f.fc.Requests(), "send") != 1 {
		t.Fatal("a consumed id dispatched another write")
	}
}

func TestConfirmChoicesCannotBeConfirmed(t *testing.T) {
	f := newConfirmFixture(t)
	res := f.callArgs(map[string]any{"amount": 5})
	if res.IsError {
		t.Fatalf("choices call failed: %s", resultText(t, res))
	}
	text := resultText(t, res)
	if strings.Contains(text, `"confirmation_id"`) || strings.Contains(text, confirmPrivateMarker) {
		t.Fatal("choices answer carries an id or private state")
	}
	var out struct {
		Data struct {
			Choices []map[string]any `json:"choices"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil || len(out.Data.Choices) == 0 {
		t.Fatalf("choices answer is not the public list: %s", text)
	}
	if f.countPending() != 0 {
		t.Fatal("a choices answer stored a confirmation")
	}
	got := f.confirm("any-id", map[string]any{"amount": 5})
	if !got.IsError {
		t.Fatal("a choices call was confirmed")
	}
	if len(f.fc.Requests()) != 0 {
		t.Fatal("choices reached the portal")
	}
	// Naming the target gives the ordinary preview and id.
	id, _ := f.preview(baseArgs())
	if id == "" {
		t.Fatal("a preview with a named target issued no id")
	}
}

func TestConfirmMutationBeforeCheckAndOneDispatch(t *testing.T) {
	t.Run("mutation before the check is refused", func(t *testing.T) {
		f := newConfirmFixture(t)
		f.provider.earlyWrite.Store(true)
		res := f.callArgs(baseArgs())
		if !res.IsError {
			t.Fatalf("read step mutated the portal: %s", resultText(t, res))
		}
		if countEndpoint(f.fc.Requests(), "send") != 0 {
			t.Fatal("the read step sent the mutation")
		}
	})

	t.Run("only one dispatch per confirmation", func(t *testing.T) {
		f := newConfirmFixture(t)
		f.provider.doubleWrite.Store(true)
		id, _ := f.preview(baseArgs())
		res := f.confirm(id, baseArgs())
		if res.IsError {
			t.Fatalf("confirmed dispatch failed: %s", resultText(t, res))
		}
		if countEndpoint(f.fc.Requests(), "send") != 1 || countEndpoint(f.fc.Requests(), "send2") != 0 {
			t.Fatalf("dispatch attempts = %v, want only one send and no send2", endpointsOf(f.fc.Requests()))
		}
	})
}

func TestConfirmConcurrentReuseAndSlowStateExpiry(t *testing.T) {
	t.Run("concurrent reuse sends once", func(t *testing.T) {
		f := newConfirmFixture(t)
		id, _ := f.preview(baseArgs())
		gate := &confirmGate{started: make(chan struct{}, 2), release: make(chan struct{})}
		f.provider.setGate(gate)
		done := make(chan outcome, 2)
		for i := 0; i < 2; i++ {
			go func() {
				res, err := f.sess.CallTool(context.Background(), &mcp.CallToolParams{
					Name: toolCall, Arguments: callPayload(testProviderName, confirmTool, map[string]any{
						"target": "target-a", "amount": 10, "confirm": true, "confirmation_id": id,
					}, ""),
				})
				done <- outcome{res: res, err: err}
			}()
		}
		waitFor(t, "both slow state reads", func() bool { return len(gate.started) == 2 })
		close(gate.release)
		okCount, errCount := 0, 0
		for i := 0; i < 2; i++ {
			got := <-done
			if got.err != nil {
				t.Fatalf("CallTool: %v", got.err)
			}
			if got.res.IsError {
				errCount++
			} else {
				okCount++
			}
		}
		if okCount != 1 || errCount != 1 {
			t.Fatalf("concurrent confirm outcomes = %d ok, %d errors, want one each", okCount, errCount)
		}
		if countEndpoint(f.fc.Requests(), "send") != 1 {
			t.Fatal("concurrent reuse dispatched more than one write")
		}
	})

	t.Run("expiry during a slow state read", func(t *testing.T) {
		f := newConfirmFixture(t)
		id, _ := f.preview(baseArgs())
		gate := &confirmGate{started: make(chan struct{}, 1), release: make(chan struct{})}
		f.provider.setGate(gate)
		done := make(chan outcome, 1)
		go func() {
			res, err := f.sess.CallTool(context.Background(), &mcp.CallToolParams{
				Name: toolCall, Arguments: callPayload(testProviderName, confirmTool, map[string]any{
					"target": "target-a", "amount": 10, "confirm": true, "confirmation_id": id,
				}, ""),
			})
			done <- outcome{res: res, err: err}
		}()
		<-gate.started
		f.clock.Advance(10*time.Minute + time.Second)
		close(gate.release)
		got := <-done
		if got.err != nil {
			t.Fatalf("CallTool: %v", got.err)
		}
		if !got.res.IsError || !strings.Contains(resultText(t, got.res), "confirmation has expired") {
			t.Fatalf("answer = %q, want expired refusal", resultText(t, got.res))
		}
		if countEndpoint(f.fc.Requests(), "send") != 0 {
			t.Fatal("an id that expired during the state read dispatched a write")
		}
	})
}

func TestConfirmPreviewSizeBoundary(t *testing.T) {
	f := newConfirmFixture(t)
	// Measure the fixed parts of the preview answer with a small preview.
	_, res := f.preview(map[string]any{"target": "target-a", "amount": 10, "pad": "x"})
	baseLen := len(resultText(t, res))

	// The answer grows by exactly the padding bytes. Find the pad length that
	// makes the whole preview answer exactly ResultLimit bytes.
	padding := tara.ResultLimit - baseLen + 1
	if padding < 1 {
		t.Fatalf("base preview answer is too large: %d bytes", baseLen)
	}
	if got := f.countPending(); got != 1 {
		t.Fatalf("pending confirmations = %d, want 1", got)
	}
	// Start from a clean fixture so only this boundary test's ids exist.
	f = newConfirmFixture(t)
	exactArgs := map[string]any{
		"target": "target-a", "amount": 10, "pad": strings.Repeat("x", padding),
	}
	exact, res := f.preview(exactArgs)
	if len(resultText(t, res)) != tara.ResultLimit {
		t.Fatalf("exact preview answer = %d bytes, want %d", len(resultText(t, res)), tara.ResultLimit)
	}
	if res.IsError {
		t.Fatalf("the exact-limit preview was refused: %s", resultText(t, res))
	}
	tooBig := f.callArgs(map[string]any{
		"target": "target-a", "amount": 10, "pad": strings.Repeat("x", padding+1),
	})
	if !tooBig.IsError || !strings.Contains(resultText(t, tooBig), "result too large") {
		t.Fatalf("oversized preview answer = %q, want result too large", resultText(t, tooBig))
	}
	if f.countPending() != 1 {
		t.Fatalf("pending confirmations after oversized preview = %d, want only the exact one", f.countPending())
	}
	// The exact-limit id still works; the oversized call left no usable id.
	if got := f.confirm(exact, exactArgs); got.IsError {
		t.Fatalf("confirming the exact-limit preview failed: %s", resultText(t, got))
	}
}

func TestConfirmSchemaAddsSharedFields(t *testing.T) {
	f := newConfirmFixture(t)
	res, err := f.sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: toolDescribeService, Arguments: map[string]any{"service": testProviderName},
	})
	if err != nil || res == nil || res.IsError {
		t.Fatalf("describe_service failed: %v", err)
	}
	var out struct {
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"input_schema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
		t.Fatalf("describe answer is not JSON: %v", err)
	}
	if len(out.Tools) != 1 {
		t.Fatalf("described %d tools, want 1", len(out.Tools))
	}
	props, ok := out.Tools[0].InputSchema["properties"].(map[string]any)
	if !ok {
		t.Fatal("input schema has no properties")
	}
	for _, name := range []string{"confirm", "confirmation_id"} {
		if _, ok := props[name]; !ok {
			t.Errorf("input schema omits shared field %q", name)
		}
	}
	if additional, ok := out.Tools[0].InputSchema["additionalProperties"].(bool); !ok || additional {
		t.Error("input schema is not closed")
	}
}

func TestConfirmationArgumentsAreNormalized(t *testing.T) {
	a, err := splitConfirmationArgs(json.RawMessage(`{"target":"target-a","amount":10,"confirm":false,"confirmation_id":"id-1"}`))
	if err != nil {
		t.Fatalf("split: %v", err)
	}
	b, err := splitConfirmationArgs(json.RawMessage(`{ "amount": 10, "target": "target-a" }`))
	if err != nil {
		t.Fatalf("split without confirmation fields: %v", err)
	}
	if string(a.normalized) != string(b.normalized) {
		t.Fatalf("normalized arguments differ: %s vs %s", a.normalized, b.normalized)
	}
	if strings.Contains(string(a.clean), "confirm") || strings.Contains(string(a.clean), "confirmation_id") {
		t.Fatalf("clean arguments still carry confirmation fields: %s", a.clean)
	}
	for _, bad := range []string{
		`{"confirm":"yes"}`,
		`{"confirm":null}`,
		`{"confirmation_id":1}`,
		`{"confirmation_id":""}`,
		`{"confirm":true,"confirm":false}`,
	} {
		if _, err := splitConfirmationArgs(json.RawMessage(bad)); err == nil {
			t.Errorf("splitConfirmationArgs accepted %s", bad)
		}
	}
}

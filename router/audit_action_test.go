package router

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

const (
	actionTool   = "act"
	actionMarker = "ACTION-ARG-MARKER-7f31"
)

type actionArgs struct {
	Target string `json:"target"`
	Text   string `json:"text"`
}

// actionProvider is a confirmed write tool whose handler chooses an audit
// action word and whose dispatch sends one named write. The test controls its
// declaration, chosen word, checks and blocking.
type actionProvider struct {
	testProvider
	actions []string
	action  string
	noSet   bool

	failCheck        bool
	selectBeforeFail bool
	closeStore       *store.Store
	gate             *actionGate
}

type actionGate struct {
	started chan struct{}
	release chan struct{}
}

func (p *actionProvider) selectedAction() string {
	if p.noSet {
		return ""
	}
	if p.action != "" {
		return p.action
	}
	return "ban"
}

func (p *actionProvider) Endpoints() []tara.Endpoint {
	return []tara.Endpoint{
		{Name: "state", Method: "GET", Path: "/api/state", AgentReadable: true},
		{Name: "send", Method: "POST", Path: "/api/send", StateChanging: true, AgentWriteTool: actionTool},
	}
}

func (p *actionProvider) Tools() []service.Tool {
	return []service.Tool{{
		Name:        actionTool,
		Description: "previews and performs one declared action",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"target":{"type":"string"},"text":{"type":"string"}},"additionalProperties":false}`),
		Write:       true,
		Confirmed:   true,
		Actions:     append([]string(nil), p.actions...),
		Handler:     p.preview,
		Dispatch:    p.dispatch,
	}}
}

func (p *actionProvider) preview(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in actionArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if p.failCheck {
		if p.selectBeforeFail {
			op.Action = p.selectedAction()
		}
		return nil, tara.Errf(tara.CodeResourceDenied, "resource denied")
	}
	if in.Target == "" {
		return service.Choices{Choices: []map[string]any{{"id": "one"}, {"id": "two"}}}, nil
	}
	resp, err := op.Client.Do(ctx, tara.Request{Endpoint: "state"})
	if err != nil {
		return nil, err
	}
	if resp.Status != http.StatusOK {
		return nil, tara.Errf(tara.CodeUpstream, "unreadable answer")
	}
	if p.closeStore != nil {
		if err := p.closeStore.Close(); err != nil {
			return nil, err
		}
	}
	op.Action = p.selectedAction()
	return service.Preview{
		Preview: map[string]any{"target": in.Target, "text": in.Text},
		State:   []byte(in.Target + "\x00" + in.Text),
	}, nil
}

func (p *actionProvider) dispatch(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in actionArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if p.gate != nil {
		p.gate.started <- struct{}{}
		<-p.gate.release
	}
	body, err := json.Marshal(map[string]string{"text": in.Text})
	if err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "send failed")
	}
	resp, err := op.Client.Do(ctx, tara.Request{
		Endpoint: "send",
		Header:   http.Header{"Content-Type": []string{"application/json"}},
		Body:     body,
	})
	if err != nil {
		return nil, err
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, tara.Errf(tara.CodeUpstream, "send failed")
	}
	return map[string]any{"status": "sent", "target": in.Target}, nil
}

func newActionFixture(t *testing.T, p *actionProvider, script func(*taratest.FakeClient), grants []store.Grant) (*callFixture, *taratest.FakeClient) {
	t.Helper()
	fc := taratest.NewFakeClient(p, true)
	fc.On("state", 200, `{}`).On("send", 200, `{"status":"sent"}`)
	if script != nil {
		script(fc)
	}
	principal := tara.Actor{ID: metaPrincipal, Name: "Mari", Kind: "person", Relation: "SELF"}
	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name:      testProviderName,
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &principal,
		Actors:    metaActors,
		Client:    fc,
	})
	f := newCallFixtureWith(t, broker, []service.Provider{p}, grants)
	return f, fc
}

func getActionPreview(t *testing.T, f *callFixture, args map[string]any) (string, *mcp.CallToolResult) {
	t.Helper()
	res := f.call(toolCall, callPayload(testProviderName, actionTool, args, ""))
	if res.IsError {
		t.Fatalf("preview answered an error: %s", resultText(t, res))
	}
	var out struct {
		Data struct {
			ConfirmationID string `json:"confirmation_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
		t.Fatalf("preview answer is not JSON: %v", err)
	}
	if out.Data.ConfirmationID == "" {
		t.Fatal("preview answer has no confirmation_id")
	}
	return out.Data.ConfirmationID, res
}

func actionConfirm(t *testing.T, f *callFixture, id string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	full := make(map[string]any, len(args)+2)
	for k, v := range args {
		full[k] = v
	}
	full["confirm"] = true
	full["confirmation_id"] = id
	return f.call(toolCall, callPayload(testProviderName, actionTool, full, ""))
}

func actionArgsForArgs() map[string]any {
	return map[string]any{"target": "target-a", "text": actionMarker}
}

func auditRowFields(row store.AuditRow) []string {
	return []string{row.Kind, row.Agent, row.Service, row.Tool,
		row.RequestedActor, row.VerifiedActor, row.Outcome, row.Action}
}

func requireNoAuditText(t *testing.T, row store.AuditRow, values ...string) {
	t.Helper()
	for _, field := range auditRowFields(row) {
		for _, value := range values {
			if value != "" && strings.Contains(field, value) {
				t.Error("an audit column contains a value that must not be recorded")
			}
		}
	}
}

func TestAuditActionDeniedGrantAndNoText(t *testing.T) {
	p := &actionProvider{actions: []string{"preview", "ban"}}
	f, fc := newActionFixture(t, p, nil, metaGrants(metaPrincipal))

	res := f.call(toolCall, callPayload(testProviderName, actionTool, actionArgsForArgs(), ""))
	if !res.IsError {
		t.Fatal("a read-only grant ran a confirmed write tool")
	}
	if got, want := resultText(t, res), "denied: this token may only read here"; got != want {
		t.Errorf("the answer = %q, want %q", got, want)
	}
	if got := len(fc.Requests()); got != 0 {
		t.Fatalf("a denied grant made %d request(s), want 0", got)
	}
	row := requireOneAuditRow(t, f.auditRows())
	if row.Kind != "denied" || row.Outcome != "denied" || row.Action != "" {
		t.Errorf("denied row = kind %q outcome %q action %q, want denied/denied/empty",
			row.Kind, row.Outcome, row.Action)
	}
	requireNoAuditText(t, row, actionMarker)
}

func TestAuditActionPreviewAndChoices(t *testing.T) {
	p := &actionProvider{actions: []string{"preview", "ban"}}
	f, fc := newActionFixture(t, p, nil, metaWriteGrants(metaPrincipal))

	id, _ := getActionPreview(t, f, actionArgsForArgs())
	requireNoAuditText(t, requireOneAuditRow(t, f.auditRows()), actionMarker, id)
	row := requireOneAuditRow(t, f.auditRows())
	if row.Kind != "call" || row.Outcome != "ok" || row.Action != "preview" {
		t.Errorf("preview row = kind %q outcome %q action %q, want call/ok/preview",
			row.Kind, row.Outcome, row.Action)
	}

	choices := f.call(toolCall, callPayload(testProviderName, actionTool,
		map[string]any{"target": "", "text": actionMarker}, ""))
	if choices.IsError {
		t.Fatalf("choices call answered an error: %s", resultText(t, choices))
	}
	rows := f.auditRows()
	if len(rows) != 2 {
		t.Fatalf("the audit holds %d rows, want 2", len(rows))
	}
	if rows[0].Outcome != "ok" || rows[0].Action != "preview" || rows[1].Action != "preview" {
		t.Error("a successful choices call was not audited as preview")
	}
	requireNoAuditText(t, rows[0], actionMarker, id)
	requireNoAuditText(t, rows[1], actionMarker, id)
	if countEndpoint(fc.Requests(), "send") != 0 {
		t.Errorf("preview and choices sent a write")
	}
}

func TestAuditActionConfirmedAndUnknownDelivery(t *testing.T) {
	t.Run("confirmed action", func(t *testing.T) {
		p := &actionProvider{actions: []string{"preview", "ban"}}
		f, fc := newActionFixture(t, p, nil, metaWriteGrants(metaPrincipal))
		id, _ := getActionPreview(t, f, actionArgsForArgs())
		res := actionConfirm(t, f, id, actionArgsForArgs())
		if res.IsError {
			t.Fatalf("confirmation failed: %s", resultText(t, res))
		}
		if countEndpoint(fc.Requests(), "send") != 1 {
			t.Fatalf("confirmation sent %d write(s), want 1", countEndpoint(fc.Requests(), "send"))
		}
		rows := f.auditRows()
		if len(rows) != 2 {
			t.Fatalf("the audit holds %d rows, want 2", len(rows))
		}
		if rows[0].Kind != "call" || rows[0].Outcome != "ok" || rows[0].Action != "ban" {
			t.Errorf("confirmed row = kind %q outcome %q action %q, want call/ok/ban",
				rows[0].Kind, rows[0].Outcome, rows[0].Action)
		}
		requireNoAuditText(t, rows[0], actionMarker, id)
	})

	t.Run("unknown delivery keeps the word", func(t *testing.T) {
		p := &actionProvider{actions: []string{"preview", "ban"}}
		f, fc := newActionFixture(t, p, func(fc *taratest.FakeClient) {
			fc.FailTransport("send")
		}, metaWriteGrants(metaPrincipal))
		id, _ := getActionPreview(t, f, actionArgsForArgs())
		res := actionConfirm(t, f, id, actionArgsForArgs())
		if !res.IsError || !strings.Contains(resultText(t, res), "delivery_unknown") {
			t.Fatalf("lost response = %q, want delivery_unknown", resultText(t, res))
		}
		if countEndpoint(fc.Requests(), "send") != 1 {
			t.Fatalf("lost response sent %d write(s), want 1", countEndpoint(fc.Requests(), "send"))
		}
		rows := f.auditRows()
		if len(rows) != 2 {
			t.Fatalf("the audit holds %d rows, want 2", len(rows))
		}
		row := rows[0]
		if row.Kind != "call" || row.Outcome != "delivery_unknown" || row.Action != "ban" {
			t.Errorf("unknown delivery row = kind %q outcome %q action %q, want call/delivery_unknown/ban",
				row.Kind, row.Outcome, row.Action)
		}
		requireNoAuditText(t, row, actionMarker, id)
	})
}

func TestAuditActionRejectedConfirmationAndFailingCheck(t *testing.T) {
	t.Run("rejected confirmation claims no action", func(t *testing.T) {
		p := &actionProvider{actions: []string{"preview", "ban"}}
		f, fc := newActionFixture(t, p, nil, metaWriteGrants(metaPrincipal))
		id, _ := getActionPreview(t, f, actionArgsForArgs())
		changed := map[string]any{"target": "target-a", "text": actionMarker + "-changed"}
		res := actionConfirm(t, f, id, changed)
		if !res.IsError || !strings.Contains(resultText(t, res), "confirmation is not valid") {
			t.Fatalf("changed confirmation = %q, want refusal", resultText(t, res))
		}
		wrong := actionConfirm(t, f, "not-the-id", actionArgsForArgs())
		if !wrong.IsError {
			t.Fatal("a wrong confirmation id dispatched")
		}
		if countEndpoint(fc.Requests(), "send") != 0 {
			t.Fatal("a refused confirmation sent a write")
		}
		rows := f.auditRows()
		if len(rows) != 3 {
			t.Fatalf("the audit holds %d rows, want 3", len(rows))
		}
		for i := 0; i < 2; i++ {
			if rows[i].Action != "" || rows[i].Outcome != "bad_request" {
				t.Errorf("refused confirmation row %d = outcome %q action %q, want bad_request/empty",
					i, rows[i].Outcome, rows[i].Action)
			}
		}
		if rows[2].Action != "preview" {
			t.Error("the earlier preview row lost its preview action")
		}
	})

	t.Run("failing handler check claims no action", func(t *testing.T) {
		p := &actionProvider{actions: []string{"preview", "ban"}, failCheck: true, selectBeforeFail: true}
		f, fc := newActionFixture(t, p, nil, metaWriteGrants(metaPrincipal))
		res := f.call(toolCall, callPayload(testProviderName, actionTool, actionArgsForArgs(), ""))
		if !res.IsError {
			t.Fatal("a failing handler check answered a result")
		}
		if countEndpoint(fc.Requests(), "send") != 0 {
			t.Fatal("a failing handler check sent a write")
		}
		row := requireOneAuditRow(t, f.auditRows())
		if row.Outcome != "resource_denied" || row.Action != "" {
			t.Errorf("failed check row = outcome %q action %q, want resource_denied/empty",
				row.Outcome, row.Action)
		}
	})
}

func TestAuditActionStoreFailureAndInvalidWord(t *testing.T) {
	t.Run("failing to store the word sends nothing", func(t *testing.T) {
		p := &actionProvider{actions: []string{"preview", "ban"}}
		f, fc := newActionFixture(t, p, nil, metaWriteGrants(metaPrincipal))
		id, _ := getActionPreview(t, f, actionArgsForArgs())
		p.closeStore = f.s
		res := actionConfirm(t, f, id, actionArgsForArgs())
		if !res.IsError || !strings.Contains(resultText(t, res), "storage_failed") {
			t.Fatalf("confirmation after store failure = %q, want storage_failed", resultText(t, res))
		}
		if countEndpoint(fc.Requests(), "send") != 0 {
			t.Fatal("a write whose word could not be stored was sent")
		}
	})

	t.Run("word outside the declared set prevents the write", func(t *testing.T) {
		p := &actionProvider{actions: []string{"ban"}, action: "lift"}
		f, fc := newActionFixture(t, p, nil, metaWriteGrants(metaPrincipal))
		id, _ := getActionPreview(t, f, actionArgsForArgs())
		res := actionConfirm(t, f, id, actionArgsForArgs())
		if !res.IsError || !strings.Contains(resultText(t, res), "invalid action") {
			t.Fatalf("undeclared action = %q, want invalid action", resultText(t, res))
		}
		if countEndpoint(fc.Requests(), "send") != 0 {
			t.Fatal("an undeclared action word sent a write")
		}
		rows := f.auditRows()
		if len(rows) != 2 {
			t.Fatalf("the audit holds %d rows, want the preview row and the refused dispatch row", len(rows))
		}
		row := rows[0]
		if row.Action != "" || row.Outcome != "upstream_failure" {
			t.Errorf("undeclared action row = outcome %q action %q, want upstream_failure/empty",
				row.Outcome, row.Action)
		}
	})

	t.Run("missing word prevents the write", func(t *testing.T) {
		p := &actionProvider{actions: []string{"ban"}, noSet: true}
		f, fc := newActionFixture(t, p, nil, metaWriteGrants(metaPrincipal))
		id, _ := getActionPreview(t, f, actionArgsForArgs())
		res := actionConfirm(t, f, id, actionArgsForArgs())
		if !res.IsError || !strings.Contains(resultText(t, res), "invalid action") {
			t.Fatalf("missing action = %q, want invalid action", resultText(t, res))
		}
		if countEndpoint(fc.Requests(), "send") != 0 {
			t.Fatal("a write without an action word was sent")
		}
		rows := f.auditRows()
		if len(rows) != 2 {
			t.Fatalf("the audit holds %d rows, want the preview row and the refused dispatch row", len(rows))
		}
		row := rows[0]
		if row.Action != "" || row.Outcome != "upstream_failure" {
			t.Errorf("missing action row = outcome %q action %q, want upstream_failure/empty",
				row.Outcome, row.Action)
		}
	})

	t.Run("supplied word without declared actions prevents the write", func(t *testing.T) {
		p := &actionProvider{action: "lift"}
		f, fc := newActionFixture(t, p, nil, metaWriteGrants(metaPrincipal))
		id, _ := getActionPreview(t, f, actionArgsForArgs())
		res := actionConfirm(t, f, id, actionArgsForArgs())
		if !res.IsError || !strings.Contains(resultText(t, res), "invalid action") {
			t.Fatalf("undeclared supplied word = %q, want invalid action", resultText(t, res))
		}
		if countEndpoint(fc.Requests(), "send") != 0 {
			t.Fatal("a supplied word without declared actions sent a write")
		}
		rows := f.auditRows()
		if len(rows) != 2 {
			t.Fatalf("the audit holds %d rows, want the preview row and the refused dispatch row", len(rows))
		}
		row := rows[0]
		if row.Action != "" || row.Outcome != "upstream_failure" {
			t.Errorf("undeclared supplied word row = outcome %q action %q, want upstream_failure/empty",
				row.Outcome, row.Action)
		}
	})

	t.Run("malformed declared word is rejected by the store", func(t *testing.T) {
		p := &actionProvider{actions: []string{"bad word"}, action: "bad word"}
		f, fc := newActionFixture(t, p, nil, metaWriteGrants(metaPrincipal))
		id, _ := getActionPreview(t, f, actionArgsForArgs())
		res := actionConfirm(t, f, id, actionArgsForArgs())
		if !res.IsError || !strings.Contains(resultText(t, res), "storage_failed") {
			t.Fatalf("malformed action = %q, want storage_failed", resultText(t, res))
		}
		if countEndpoint(fc.Requests(), "send") != 0 {
			t.Fatal("a malformed action word sent a write")
		}
		rows := f.auditRows()
		if len(rows) != 2 {
			t.Fatalf("the audit holds %d rows, want the preview row and the refused dispatch row", len(rows))
		}
		row := rows[0]
		if row.Action != "" || row.Outcome != "storage_failed" {
			t.Errorf("malformed action row = outcome %q action %q, want storage_failed/empty",
				row.Outcome, row.Action)
		}
	})
}

func TestAuditActionUnfinishedDispatchShowsWord(t *testing.T) {
	p := &actionProvider{actions: []string{"preview", "ban"}}
	f, fc := newActionFixture(t, p, nil, metaWriteGrants(metaPrincipal))
	id, _ := getActionPreview(t, f, actionArgsForArgs())
	gate := &actionGate{started: make(chan struct{}, 1), release: make(chan struct{})}
	p.gate = gate

	done := f.callInBackground(context.Background(),
		callPayload(testProviderName, actionTool, map[string]any{
			"target": "target-a", "text": actionMarker, "confirm": true, "confirmation_id": id,
		}, ""))
	<-gate.started

	rows := f.auditRows()
	if len(rows) != 2 {
		t.Fatalf("the audit holds %d rows while dispatch waits, want 2", len(rows))
	}
	if rows[0].Outcome != "pending" || rows[0].Action != "ban" {
		t.Errorf("pending dispatch row = outcome %q action %q, want pending/ban",
			rows[0].Outcome, rows[0].Action)
	}
	requireNoAuditText(t, rows[0], actionMarker, id)

	close(gate.release)
	got := <-done
	if got.err != nil {
		t.Fatalf("confirmation failed in the protocol: %v", got.err)
	}
	if got.res == nil || got.res.IsError {
		t.Fatalf("confirmation answered an error: %s", resultText(t, got.res))
	}
	if countEndpoint(fc.Requests(), "send") != 1 {
		t.Fatalf("the dispatch sent %d write(s), want 1", countEndpoint(fc.Requests(), "send"))
	}
	final := f.auditRows()[0]
	if final.Outcome != "ok" || final.Action != "ban" {
		t.Errorf("finished dispatch row = outcome %q action %q, want ok/ban",
			final.Outcome, final.Action)
	}
	requireNoAuditText(t, final, actionMarker, id)
}

// Synthetic values for the Rahvastikuregister child-read audit test.
const (
	rrAuditPrincipal = "60001019906"
	rrAuditChildOne  = "51001010002"
	rrAuditChildTwo  = "52001010003"
	rrAuditRefused   = "54001010006"
	rrAuditName      = "MARI MAASIKAS"
	rrAuditChildName = "JUKU MAASIKAS"
)

// rrPersonProvider mirrors the person tool's child access: only a valid child
// read sets the declared marker, and a refused lookup leaves it empty.
type rrPersonProvider struct{ testProvider }

func (rrPersonProvider) Name() string   { return "rahvastikuregister" }
func (rrPersonProvider) Title() string  { return "Rahvastikuregister" }
func (rrPersonProvider) Origin() string { return "https://rr.example" }

func (rrPersonProvider) Tools() []service.Tool {
	return []service.Tool{{
		Name:        "person",
		Description: "reads a person record",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"personal_code":{"type":"string"}},"additionalProperties":false}`),
		Actions:     []string{"child"},
		Handler: func(_ context.Context, op *tara.Op, args json.RawMessage) (any, error) {
			var in struct {
				PersonalCode *string `json:"personal_code"`
			}
			if err := service.DecodeArgs(args, &in); err != nil {
				return nil, err
			}
			if in.PersonalCode == nil {
				return map[string]any{"main_data": map[string]any{"code": rrAuditPrincipal}}, nil
			}
			code := *in.PersonalCode
			if code != rrAuditChildOne && code != rrAuditChildTwo {
				return nil, tara.Errf(tara.CodeResourceDenied, "resource denied")
			}
			op.Action = "child"
			return map[string]any{"main_data": map[string]any{"code": code}}, nil
		},
	}}
}

func newRRAuditFixture(t *testing.T) *callFixture {
	t.Helper()
	principal := tara.Actor{ID: rrAuditPrincipal, Name: rrAuditName, Kind: "person", Relation: "SELF"}
	actors := []tara.KnownActor{
		{Actor: principal, Switchable: tara.SwitchYes},
		{Actor: tara.Actor{ID: rrAuditChildOne, Name: rrAuditChildName, Kind: "person", Relation: "CHILD1"}, Switchable: tara.SwitchYes},
		{Actor: tara.Actor{ID: rrAuditChildTwo, Name: rrAuditChildName, Kind: "person", Relation: "CHILD2"}, Switchable: tara.SwitchYes},
	}
	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name:      "rahvastikuregister",
		Title:     "Rahvastikuregister",
		State:     tara.StateConnected,
		Principal: &principal,
		Actors:    actors,
	})
	setup := func(s *store.Store) []store.Grant {
		at := tokenTestNow.Unix()
		if err := s.SaveLogin(store.Principal{ID: rrAuditPrincipal, Name: rrAuditName}, store.Session{
			Service:     "rahvastikuregister",
			UserAgent:   "router-audit-action-test",
			ExpiresAt:   at + 3600,
			RefreshedAt: at,
			CreatedAt:   at,
			LoginPerson: true,
		}); err != nil {
			t.Fatalf("SaveLogin: %v", err)
		}
		rows := []store.ActorRow{{
			ID: rrAuditPrincipal, Name: rrAuditName, Kind: "person", Relation: "SELF",
			Switchable: "yes", CheckedAt: at,
		}}
		for i, code := range []string{rrAuditChildOne, rrAuditChildTwo} {
			rows = append(rows, store.ActorRow{
				ID: code, Name: rrAuditChildName, Kind: "person", Relation: "CHILD" + string(rune('1'+i)),
				Switchable: "yes", CheckedAt: at,
			})
		}
		if err := s.ReplaceActors("rahvastikuregister", rrAuditPrincipal, rows); err != nil {
			t.Fatalf("ReplaceActors: %v", err)
		}
		return []store.Grant{{
			Service: "rahvastikuregister", PrincipalID: rrAuditPrincipal, ActorID: rrAuditPrincipal,
		}}
	}
	return &callFixture{
		metaFixture: newMetaFixtureWithSetup(t, broker, []service.Provider{rrPersonProvider{}}, setup),
		broker:      broker,
	}
}

func rrPersonCall(f *callFixture, code string) *mcp.CallToolResult {
	args := map[string]any{}
	if code != "" {
		args["personal_code"] = code
	}
	return f.call(toolCall, callPayload("rahvastikuregister", "person", args, ""))
}

func TestAuditActionRahvastikuregisterChildMarker(t *testing.T) {
	f := newRRAuditFixture(t)

	for _, code := range []string{rrAuditChildOne, rrAuditChildTwo} {
		res := rrPersonCall(f, code)
		if res.IsError {
			t.Fatalf("eligible child read answered an error: %s", resultText(t, res))
		}
		row := f.auditRows()[0]
		if row.Kind != "call" || row.Outcome != "ok" || row.Action != "child" {
			t.Errorf("child read row = kind %q outcome %q action %q, want call/ok/child",
				row.Kind, row.Outcome, row.Action)
		}
		requireNoAuditText(t, row, rrAuditChildOne, rrAuditChildTwo, rrAuditPrincipal)
	}

	// A refused child lookup claims no read and carries no code.
	res := rrPersonCall(f, rrAuditRefused)
	if !res.IsError {
		t.Fatal("a refused child lookup answered a result")
	}
	refused := f.auditRows()[0]
	if refused.Kind != "call" || refused.Outcome != "resource_denied" || refused.Action != "" {
		t.Errorf("refused child row = kind %q outcome %q action %q, want call/resource_denied/empty",
			refused.Kind, refused.Outcome, refused.Action)
	}
	for _, code := range []string{rrAuditChildOne, rrAuditChildTwo, rrAuditRefused, rrAuditPrincipal} {
		requireNoAuditText(t, refused, code)
	}

	// Reading the owner's own record carries no marker.
	res = rrPersonCall(f, "")
	if res.IsError {
		t.Fatalf("owner read answered an error: %s", resultText(t, res))
	}
	own := f.auditRows()[0]
	if own.Kind != "call" || own.Outcome != "ok" || own.Action != "" {
		t.Errorf("owner read row = kind %q outcome %q action %q, want call/ok/empty",
			own.Kind, own.Outcome, own.Action)
	}
	for _, code := range []string{rrAuditChildOne, rrAuditChildTwo, rrAuditRefused, rrAuditPrincipal} {
		requireNoAuditText(t, own, code)
	}
}

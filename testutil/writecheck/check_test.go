package writecheck

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

const (
	writeServiceName = "writecheck"
	writeOrigin      = "https://writecheck.test"
	writePrincipal   = "00000000001"
	writeMarker      = "WC-BODY-MARKER-2c7a91"
)

// writePlugin is a synthetic self-only portal with one named write tool and
// one unrelated write tool. The handler sends one mutation, or two when
// partial is set. Nothing it records is a real identifier or secret.
type recordedWrite struct {
	Path    string
	Payload any
}

type writePlugin struct {
	clock     tara.Clock
	mutations atomic.Int64
	firstSeen atomic.Int64 // mutation count observed when the write handler first ran
	partial   bool
	broken    bool

	mu       sync.Mutex
	recorded []recordedWrite
	invalid  atomic.Int64
}

func (p *writePlugin) record(path string, payload any) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	index := len(p.recorded)
	p.recorded = append(p.recorded, recordedWrite{Path: path, Payload: payload})
	return index
}

func (p *writePlugin) recordedWrites() []recordedWrite {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]recordedWrite(nil), p.recorded...)
}

func (p *writePlugin) Name() string  { return writeServiceName }
func (p *writePlugin) Title() string { return "Writecheck portal" }
func (p *writePlugin) Origin() string {
	return writeOrigin
}

func (p *writePlugin) Endpoints() []tara.Endpoint {
	return []tara.Endpoint{
		{Name: "send_one", Method: "POST", Path: "/api/send", StateChanging: true, AgentWriteTool: "send"},
		{Name: "send_two", Method: "POST", Path: "/api/send-two", StateChanging: true, AgentWriteTool: "send"},
	}
}

func (p *writePlugin) CompleteLogin(context.Context, tara.Client) (tara.Actor, time.Time, error) {
	return tara.Actor{}, time.Time{}, nil
}

func (p *writePlugin) Liveness(context.Context, tara.Client) (time.Time, error) {
	return p.clock.Now().Add(time.Hour), nil
}

func (p *writePlugin) Refresh(context.Context, tara.Client) (time.Time, error) {
	return p.clock.Now().Add(time.Hour), nil
}

func (p *writePlugin) Manifest() service.Manifest {
	return service.Manifest{Category: "state", Icon: "writecheck", Order: 1}
}

func (p *writePlugin) Tools() []service.Tool {
	return []service.Tool{
		{
			Name:        "send",
			Description: "Sends one synthetic write request.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"note":{"type":"string"}},"required":["note"],"additionalProperties":false}`),
			Write:       true,
			Handler: func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
				var in struct {
					Note string `json:"note"`
				}
				if err := service.DecodeArgs(args, &in); err != nil {
					return nil, err
				}
				p.firstSeen.CompareAndSwap(-1, p.mutations.Load())
				header := http.Header{"Content-Type": []string{"application/json"}}
				if p.broken {
					for i := 0; i < 2; i++ {
						if _, err := op.Client.Do(ctx, tara.Request{Endpoint: "send_one", Header: header, Body: []byte(`{}`)}); err != nil {
							return nil, err
						}
					}
					if p.invalid.Load() != 0 {
						return nil, tara.Errf(tara.CodeUpstream, "synthetic rejected mutation")
					}
					return service.Delivery{Status: "partial", MessageID: "WC-MSG-PARTIAL", Completion: "unknown"}, nil
				}
				resp, err := op.Client.Do(ctx, tara.Request{Endpoint: "send_one", Header: header, Body: args})
				if err != nil {
					return nil, err
				}
				if resp.Status != http.StatusOK {
					return nil, tara.Errf(tara.CodeUpstream, "write was not accepted")
				}
				if p.partial {
					if _, err := op.Client.Do(ctx, tara.Request{Endpoint: "send_two", Header: header, Body: args}); err != nil {
						if tara.CodeOf(err) != tara.CodeDeliveryUnknown {
							return nil, err
						}
					}
					if p.invalid.Load() != 0 {
						return nil, tara.Errf(tara.CodeUpstream, "synthetic rejected mutation")
					}
					return service.Delivery{Status: "partial", MessageID: "WC-MSG-PARTIAL", Completion: "unknown"}, nil
				}
				return service.Delivery{Status: "sent", MessageID: "WC-MSG-SENT"}, nil
			},
		},
		{
			Name:        "other",
			Description: "Sends another synthetic write request.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"note":{"type":"string"}},"additionalProperties":false}`),
			Write:       true,
			Handler: func(context.Context, *tara.Op, json.RawMessage) (any, error) {
				return service.Delivery{Status: "sent", MessageID: "WC-MSG-OTHER"}, nil
			},
		},
	}
}

// upstream serves the exact portal origin and counts mutation attempts.
func (p *writePlugin) upstream() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || !json.Valid(body) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var payload any
		if err := json.Unmarshal(body, &payload); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/api/send", "/api/send-two":
			p.mutations.Add(1)
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		index := p.record(r.URL.Path, payload)
		wantPaths := []string{"/api/send"}
		if p.partial {
			wantPaths = append(wantPaths, "/api/send-two")
		}
		wantPayload := map[string]any{"note": writeMarker}
		if index >= len(wantPaths) || r.URL.Path != wantPaths[index] ||
			!reflect.DeepEqual(payload, wantPayload) {
			p.invalid.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Path == "/api/send-two" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":"synthetic failure"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
}

type writeEnv struct {
	t      *testing.T
	plugin *writePlugin
	store  *store.Store
	core   *tara.Core
	clock  *fakeportal.FakeClock
}

func newWriteEnv(t *testing.T, partial bool) *writeEnv {
	t.Helper()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	clock := fakeportal.NewFakeClock(now)
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("making the temporary state directory failed")
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("opening the temporary store failed")
	}
	plugin := &writePlugin{clock: clock, partial: partial}
	plugin.firstSeen.Store(-1)
	core, err := tara.New(tara.Options{
		Store:     st,
		Services:  []tara.Service{plugin},
		Clock:     clock,
		Transport: fakeportal.Transport(map[string]http.Handler{writeOrigin: plugin.upstream()}),
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("building the local test core failed")
	}
	if err := st.SetServiceEnabled(writeServiceName, true, nil); err != nil {
		_ = st.Close()
		t.Fatalf("enabling the synthetic service failed")
	}
	at := clock.Now().Unix()
	if err := st.SaveLogin(store.Principal{ID: writePrincipal, Name: "Synthetic Person"}, store.Session{
		Service:     writeServiceName,
		UserAgent:   "writecheck-test",
		ExpiresAt:   at + 3600,
		RefreshedAt: at,
		CreatedAt:   at,
		AuthAt:      at,
		LoginPerson: true,
	}); err != nil {
		_ = st.Close()
		t.Fatalf("saving the synthetic connected session failed")
	}
	if err := core.Start(); err != nil {
		_ = st.Close()
		t.Fatalf("starting the local test core failed")
	}
	t.Cleanup(func() {
		core.Close()
		clock.ClearWaiters()
		_ = st.Close()
	})
	deadline := time.Now().Add(2 * time.Second)
	for {
		status, err := core.Status(writeServiceName)
		if err == nil && status.State == tara.StateConnected {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("the local test core did not become connected")
		}
		time.Sleep(time.Millisecond)
	}
	return &writeEnv{t: t, plugin: plugin, store: st, core: core, clock: clock}
}

func (e *writeEnv) auditRows() []store.AuditRow {
	e.t.Helper()
	rows, err := e.store.AuditList(0, 20)
	if err != nil {
		e.t.Fatalf("reading the audit rows failed")
	}
	return rows
}

func (e *writeEnv) writeCase(outcome string, wantMutations int) Case {
	args := `{"note":"` + writeMarker + `"}`
	return Case{
		Plugin:        e.plugin,
		Broker:        e.core,
		Store:         e.store,
		Clock:         e.clock,
		PrincipalID:   writePrincipal,
		Tool:          "send",
		OtherTool:     "other",
		Args:          args,
		Outcome:       outcome,
		Marker:        writeMarker,
		Mutations:     func() int { return int(e.plugin.mutations.Load()) },
		WantMutations: wantMutations,
	}
}

// TestWriteCheckDeniesBeforeDispatch observes zero mutation calls before the
// authorized case: the denied cases leave the counter untouched and only the
// matching named write reaches the handler.
func TestWriteCheckDeniesBeforeDispatch(t *testing.T) {
	e := newWriteEnv(t, false)
	c := e.writeCase("ok", 1)
	c.OtherTool = ""
	if failures := check(c); len(failures) != 0 {
		t.Errorf("writecheck reported %d failure(s) for a valid case", len(failures))
	}
	if got := e.plugin.firstSeen.Load(); got != 0 {
		t.Errorf("the write handler first ran with mutation count %d, want 0", got)
	}
	if got := int(e.plugin.mutations.Load()); got != 1 {
		t.Errorf("mutation attempts = %d, want 1", got)
	}
	rows := e.auditRows()
	if len(rows) != 3 {
		t.Fatalf("audit rows = %d, want 2 denied before 1 authorized", len(rows))
	}
	if rows[0].Kind != "call" || rows[0].Outcome != "ok" {
		t.Errorf("newest audit row is kind %q outcome %q, want the authorized call", rows[0].Kind, rows[0].Outcome)
	}
	if rows[1].Kind != "denied" || rows[1].Outcome != "denied" ||
		rows[2].Kind != "denied" || rows[2].Outcome != "denied" {
		t.Errorf("audit rows are not two denied rows before the authorized call")
	}
	if rows[1].ID == rows[2].ID || rows[1].Agent == rows[2].Agent {
		t.Error("the two denied calls do not have distinct audit rows and tokens")
	}
	if !(rows[0].ID > rows[1].ID && rows[1].ID > rows[2].ID) {
		t.Error("the authorized call was not audited after both denied calls")
	}
}

type singleToolPlugin struct {
	*writePlugin
}

func (p *singleToolPlugin) Tools() []service.Tool {
	var out []service.Tool
	for _, tool := range p.writePlugin.Tools() {
		if tool.Name == "send" {
			out = append(out, tool)
		}
	}
	return out
}

// TestWriteCheckSingleToolStillRunsReadDenialAndWrite requires a single-tool
// plugin to skip the restricted grant while still exercising the read denial
// and the matching named write.
func TestWriteCheckSingleToolStillRunsReadDenialAndWrite(t *testing.T) {
	e := newWriteEnv(t, false)
	c := e.writeCase("ok", 1)
	c.Plugin = &singleToolPlugin{writePlugin: e.plugin}
	c.OtherTool = ""
	if failures := check(c); len(failures) != 0 {
		t.Errorf("writecheck reported %d failure(s) for a single-tool plugin", len(failures))
	}
	if got := int(e.plugin.mutations.Load()); got != 1 {
		t.Errorf("mutation attempts = %d, want 1", got)
	}
	rows := e.auditRows()
	if len(rows) != 2 {
		t.Fatalf("audit rows = %d, want 1 denied before 1 authorized", len(rows))
	}
	if rows[0].Kind != "call" || rows[0].Outcome != "ok" {
		t.Errorf("newest audit row is kind %q outcome %q, want the authorized call", rows[0].Kind, rows[0].Outcome)
	}
	if rows[1].Kind != "denied" || rows[1].Outcome != "denied" {
		t.Errorf("older audit row is kind %q outcome %q, want the read denial", rows[1].Kind, rows[1].Outcome)
	}
	if !(rows[0].ID > rows[1].ID) {
		t.Error("the authorized call was not audited after the read denial")
	}
}

// TestWriteCheckRequiresMarkerInArgs refuses a case whose synthetic marker is
// not present in the decoded arguments.
func TestWriteCheckRequiresMarkerInArgs(t *testing.T) {
	e := newWriteEnv(t, false)
	c := e.writeCase("ok", 1)
	c.Args = `{"note":"not-the-marker"}`
	if failures := check(c); len(failures) == 0 {
		t.Error("writecheck accepted arguments without the synthetic marker")
	}
	if got := int(e.plugin.mutations.Load()); got != 0 {
		t.Errorf("mutation attempts = %d, want 0 for an unmarked payload", got)
	}
}

// TestCheckAuthorizedAnswerRejectsArbitraryText checks the complete fixed
// error message, not only its code prefix.
func TestCheckAuthorizedAnswerRejectsArbitraryText(t *testing.T) {
	c := Case{Outcome: string(tara.CodeUpstream), PrincipalID: writePrincipal}
	if msg := checkAuthorizedAnswer(c, callResult{
		text:    "upstream_failure: arbitrary portal text",
		isError: true,
	}); msg == "" {
		t.Error("checkAuthorizedAnswer accepted arbitrary text after a valid error prefix")
	}
	if msg := checkAuthorizedAnswer(c, callResult{
		text:    "upstream_failure: upstream failure",
		isError: true,
	}); msg != "" {
		t.Error("checkAuthorizedAnswer rejected the fixed message for upstream_failure")
	}
}

// TestCheckAuthorizedAnswerAcceptsPortalUnknownMessage checks that the portal
// write advice registered in package tara is a permitted fixed error.
func TestCheckAuthorizedAnswerAcceptsPortalUnknownMessage(t *testing.T) {
	c := Case{Outcome: string(tara.CodeDeliveryUnknown)}
	text := string(tara.CodeDeliveryUnknown) + ": " + tara.PortalUnknownMessage
	if msg := checkAuthorizedAnswer(c, callResult{text: text, isError: true}); msg != "" {
		t.Errorf("checkAuthorizedAnswer rejected the portal write advice: %s", msg)
	}
}

// TestCheckAuthorizedAnswerRequiresExplicitAcceptedStatus checks that sent is
// the default ok receipt, accepted must be named explicitly, and each
// expectation rejects the other status.
func TestCheckAuthorizedAnswerRequiresExplicitAcceptedStatus(t *testing.T) {
	answer := func(status string, withState bool) callResult {
		data := map[string]any{"status": status}
		if withState {
			data["state"] = map[string]any{"draft": true}
		}
		body, err := json.Marshal(map[string]any{
			"subject": map[string]any{"id": writePrincipal, "name": "Synthetic Person"},
			"data":    data,
		})
		if err != nil {
			t.Fatal("cannot build synthetic answer")
		}
		return callResult{text: string(body)}
	}
	defaultCase := Case{Outcome: "ok", PrincipalID: writePrincipal}
	if msg := checkAuthorizedAnswer(defaultCase, answer("sent", false)); msg != "" {
		t.Errorf("default ok case rejected sent: %s", msg)
	}
	if msg := checkAuthorizedAnswer(defaultCase, answer("accepted", false)); msg == "" {
		t.Error("default ok case accepted an accepted receipt without naming it")
	}

	acceptedCase := Case{Outcome: "ok", PrincipalID: writePrincipal, Status: "accepted"}
	if msg := checkAuthorizedAnswer(acceptedCase, answer("accepted", false)); msg != "" {
		t.Errorf("explicit accepted case rejected accepted without state: %s", msg)
	}
	if msg := checkAuthorizedAnswer(acceptedCase, answer("sent", false)); msg == "" {
		t.Error("explicit accepted case accepted a sent receipt")
	}
	if msg := checkAuthorizedAnswer(acceptedCase, answer("accepted", true)); msg == "" {
		t.Error("explicit accepted case accepted a receipt carrying state")
	}
}

// TestWriteCheckFindsLeak finds a synthetic audit marker without printing it.
func TestWriteCheckFindsLeak(t *testing.T) {
	e := newWriteEnv(t, false)
	c := e.writeCase("ok", 1)
	if err := e.store.AuditEvent(store.AuditRow{
		At:      e.clock.Now().Unix(),
		Kind:    "call",
		Agent:   "seed",
		Service: writeServiceName,
		Tool:    writeMarker,
		Outcome: "ok",
	}); err != nil {
		t.Fatalf("seeding the synthetic audit row failed")
	}
	failures := check(c)
	if len(failures) == 0 {
		t.Fatal("writecheck did not find the synthetic audit marker")
	}
	joined := strings.Join(failures, "\n")
	if strings.Contains(joined, writeMarker) {
		t.Error("writecheck printed the synthetic marker in its diagnostics")
	}
	if !strings.Contains(joined, "marker") {
		t.Error("writecheck did not report the marker leak")
	}
}

// TestWriteCheckCountsPartial checks that a partial delivery with two
// mutations is accepted and that a wrong mutation count is refused.
func TestWriteCheckCountsPartial(t *testing.T) {
	e := newWriteEnv(t, true)
	c := e.writeCase("partial", 2)
	if failures := check(c); len(failures) != 0 {
		t.Errorf("writecheck reported %d failure(s) for a partial delivery", len(failures))
	}
	if got := int(e.plugin.mutations.Load()); got != 2 {
		t.Errorf("mutation attempts after a partial delivery = %d, want 2", got)
	}
	wantPaths := []string{"/api/send", "/api/send-two"}
	wantPayload := map[string]any{"note": writeMarker}
	recorded := e.plugin.recordedWrites()
	if len(recorded) != len(wantPaths) {
		t.Fatalf("recorded writes = %d, want %d", len(recorded), len(wantPaths))
	}
	for i := range wantPaths {
		if recorded[i].Path != wantPaths[i] {
			t.Errorf("write %d path = %q, want %q", i, recorded[i].Path, wantPaths[i])
		}
		if !reflect.DeepEqual(recorded[i].Payload, wantPayload) {
			t.Errorf("write %d payload does not match the expected JSON object", i)
		}
	}
	if got := e.plugin.invalid.Load(); got != 0 {
		t.Errorf("the fake rejected %d request(s)", got)
	}
	wrong := newWriteEnv(t, true)
	wrongFailures := check(wrong.writeCase("partial", 1))
	if len(wrongFailures) != 1 {
		t.Fatalf("wrong mutation count reported %d failure(s), want 1", len(wrongFailures))
	}
	if !strings.Contains(wrongFailures[0], "different number of mutations") {
		t.Error("wrong mutation count did not report the mutation-count failure")
	}

	broken := newWriteEnv(t, true)
	broken.plugin.broken = true
	if failures := check(broken.writeCase("partial", 2)); len(failures) == 0 {
		t.Error("writecheck accepted a malformed mutation sequence and payload")
	}
}

// confirmedWritePlugin exposes the write tool as a confirmed preview/dispatch
// pair so the harness exercises its confirmed path.
type confirmedWritePlugin struct {
	*writePlugin
}

func (p *confirmedWritePlugin) Tools() []service.Tool {
	tools := p.writePlugin.Tools()
	send, other := tools[0], tools[1]
	orig := send.Handler
	send.Confirmed = true
	send.Actions = []string{"preview", "send"}
	send.Handler = func(_ context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		op.Action = "send"
		return service.Preview{
			Preview: map[string]any{"note": json.RawMessage(args)},
			State:   append([]byte(nil), args...),
		}, nil
	}
	send.Dispatch = orig
	return []service.Tool{send, other}
}

func TestWriteCheckConfirmedTool(t *testing.T) {
	e := newWriteEnv(t, false)
	c := e.writeCase("ok", 1)
	c.Plugin = &confirmedWritePlugin{writePlugin: e.plugin}
	c.Action = "send"
	if failures := check(c); len(failures) != 0 {
		t.Errorf("writecheck reported %d failure(s) for a valid confirmed case", len(failures))
	}
	if got := int(e.plugin.mutations.Load()); got != 1 {
		t.Errorf("mutation attempts = %d, want 1 after confirmation", got)
	}
	rows := e.auditRows()
	if len(rows) != 4 {
		t.Fatalf("audit rows = %d, want 2 denied and preview plus confirmed call", len(rows))
	}
	if rows[0].Outcome != "ok" || rows[0].Action != "send" {
		t.Errorf("newest audit row = outcome %q action %q, want ok/send", rows[0].Outcome, rows[0].Action)
	}
	if rows[1].Outcome != "ok" || rows[1].Action != "preview" {
		t.Errorf("preview audit row = outcome %q action %q, want ok/preview", rows[1].Outcome, rows[1].Action)
	}
}

// TestWriteCheckConfirmArgsChangeRefused checks that a confirmed call with
// changed arguments is refused without a mutation.
func TestWriteCheckConfirmArgsChangeRefused(t *testing.T) {
	e := newWriteEnv(t, false)
	c := e.writeCase(string(tara.CodeBadRequest), 0)
	c.Plugin = &confirmedWritePlugin{writePlugin: e.plugin}
	c.ConfirmArgs = `{"note":"changed synthetic note"}`
	if failures := check(c); len(failures) != 0 {
		t.Errorf("writecheck reported %d failure(s) for a changed-argument confirmation", len(failures))
	}
	if got := int(e.plugin.mutations.Load()); got != 0 {
		t.Errorf("mutation attempts = %d, want 0 for a changed-argument confirmation", got)
	}
	rows := e.auditRows()
	if len(rows) != 4 {
		t.Fatalf("audit rows = %d, want 2 denied, preview and refused confirmation", len(rows))
	}
	if rows[0].Outcome != string(tara.CodeBadRequest) || rows[0].Action != "" {
		t.Errorf("newest audit row = outcome %q action %q, want bad_request with no action", rows[0].Outcome, rows[0].Action)
	}
	if rows[1].Outcome != "ok" || rows[1].Action != "preview" {
		t.Errorf("preview audit row = outcome %q action %q, want ok/preview", rows[1].Outcome, rows[1].Action)
	}
}

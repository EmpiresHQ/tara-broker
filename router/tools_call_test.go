package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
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

// callFixture is the standard fixture of the call tests: a router over one
// connected service, an MCP client with a token, and the fake broker itself,
// which a test needs to block, fail or read the recorded calls of.
type callFixture struct {
	*metaFixture
	broker *taratest.FakeBroker
}

// newCallFixture builds the standard call fixture: one connected service named
// health whose provider is testProvider, logged in as the principal P, with a
// token that carries the given grants.
func newCallFixture(t *testing.T, grants []store.Grant) *callFixture {
	t.Helper()
	return newCallFixtureWith(t, newMetaBroker(), []service.Provider{testProvider{}}, grants)
}

// newCallFixtureWith builds a call fixture over the given fake broker and
// providers, for the tests that need another shape of either.
func newCallFixtureWith(t *testing.T, broker *taratest.FakeBroker, providers []service.Provider, grants []store.Grant) *callFixture {
	t.Helper()
	f := newCallFixtureOver(t, broker, providers, grants)
	f.broker = broker
	return f
}

// newCallFixtureOver builds a call fixture over any broker. Its broker field is
// nil: a test that needs the fake's own controls builds the fixture with
// newCallFixtureWith instead.
func newCallFixtureOver(t *testing.T, broker tara.Broker, providers []service.Provider, grants []store.Grant) *callFixture {
	t.Helper()
	return &callFixture{metaFixture: newMetaFixtureWith(t, broker, providers, grants)}
}

// newCallFixtureWithSetup builds a call fixture whose store is prepared before
// its token is created, for tests with selector rules.
func newCallFixtureWithSetup(t *testing.T, broker *taratest.FakeBroker, providers []service.Provider, setup func(*store.Store) []store.Grant) *callFixture {
	t.Helper()
	return &callFixture{
		metaFixture: newMetaFixtureWithSetup(t, broker, providers, setup),
		broker:      broker,
	}
}

// callPayload is the argument object of call: service and tool always, args and
// as only when the test sets them.
func callPayload(serviceName, toolName string, args any, as string) map[string]any {
	out := map[string]any{"service": serviceName, "tool": toolName}
	if args != nil {
		out["args"] = args
	}
	if as != "" {
		out["as"] = as
	}
	return out
}

// runCalls reports how many operations the broker was asked to run.
func runCalls(b *taratest.FakeBroker) int {
	n := 0
	for _, c := range b.Calls() {
		if c.Method == "Run" {
			n++
		}
	}
	return n
}

// textOf is the one text content of a tool result, without failing the test:
// a goroutine of a test may not call t.Fatalf.
func textOf(res *mcp.CallToolResult) (string, bool) {
	if res == nil || len(res.Content) != 1 {
		return "", false
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		return "", false
	}
	return text.Text, true
}

// callAnswerJSON is the answer of a successful call, from contracts section 11.
type callAnswerJSON struct {
	Subject struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"subject"`
	Data struct {
		Text string `json:"text"`
		As   string `json:"as"`
	} `json:"data"`
}

// decodeCallAnswer reads the answer of a successful call.
func decodeCallAnswer(t *testing.T, res *mcp.CallToolResult) callAnswerJSON {
	t.Helper()
	var out callAnswerJSON
	if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
		t.Fatalf("the answer is not the shape of contracts section 11: %v", err)
	}
	return out
}

// requireOneAuditRow checks that the audit table holds exactly one row and
// returns it.
func requireOneAuditRow(t *testing.T, rows []store.AuditRow) store.AuditRow {
	t.Helper()
	if len(rows) != 1 {
		t.Fatalf("the audit table has %d rows, want 1", len(rows))
	}
	return rows[0]
}

// tokenRow is the stored row of the fixture's own token. The token string is
// never printed: it is a secret.
func (f *callFixture) tokenRow() store.Token {
	f.t.Helper()
	tok, err := f.s.FindToken(tara.HashAgentToken(f.token))
	if err != nil {
		f.t.Fatalf("FindToken of the fixture's token: %v", err)
	}
	return tok
}

// outcome is the answer of one call made on another goroutine.
type outcome struct {
	res *mcp.CallToolResult
	err error
}

// callInBackground starts one call and returns the channel its answer arrives
// on. The fixture's own session is safe for concurrent use.
func (f *callFixture) callInBackground(ctx context.Context, args any) <-chan outcome {
	done := make(chan outcome, 1)
	go func() {
		res, err := f.sess.CallTool(ctx, &mcp.CallToolParams{Name: toolCall, Arguments: args})
		done <- outcome{res: res, err: err}
	}()
	return done
}

// waitFor polls cond until it holds or two seconds pass. It is the one wait of
// these tests that is not on the fake clock: it waits for another goroutine of
// the test, not for time to pass in the code under test.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// recordProvider is testProvider whose echo counts the times its handler ran,
// so that a refused operation can be shown to have reached no tool at all.
type recordProvider struct {
	testProvider
	ran atomic.Int64
}

func (p *recordProvider) Tools() []service.Tool {
	var base testProvider
	tools := base.Tools()
	inner := tools[0].Handler
	tools[0].Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		p.ran.Add(1)
		return inner(ctx, op, args)
	}
	return tools
}

// failingProvider is testProvider whose only tool fails with a code of our own,
// so that a tool error can be told from a refusal of this package.
type failingProvider struct{ testProvider }

func (failingProvider) Tools() []service.Tool {
	return []service.Tool{{
		Name:        "fail",
		Description: "always fails with resource_denied",
		InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		Handler: func(context.Context, *tara.Op, json.RawMessage) (any, error) {
			return nil, tara.Errf(tara.CodeResourceDenied, "x")
		},
	}}
}

// closingOutput is what closingProvider's tool returns. It must never reach the
// agent, because the audit row of that very call cannot be finished.
const closingOutput = "CLOSING-PROVIDER-OUTPUT"

// closingProvider is testProvider whose echo closes the store before it
// answers, which is the one way the audit row of a call cannot be finished.
type closingProvider struct {
	testProvider
	s *store.Store
}

func (p *closingProvider) Tools() []service.Tool {
	var base testProvider
	tools := base.Tools()
	tools[0].Handler = func(context.Context, *tara.Op, json.RawMessage) (any, error) {
		if err := p.s.Close(); err != nil {
			return nil, err
		}
		return map[string]any{"text": closingOutput}, nil
	}
	return tools
}

// notConnectedStatus is a service whose session is gone but whose principal is
// still known: the state a call reaches the broker in.
func notConnectedStatus() tara.Status {
	return tara.Status{
		Service:   testProviderName,
		Title:     "Terviseportaal",
		State:     tara.StateNotConnected,
		Reason:    "expired",
		Principal: &tara.Actor{ID: metaPrincipal, Name: "Mari", Kind: "person", Relation: "SELF"},
	}
}

// TestCallAsPrincipal: a call without as runs as the principal, and the answer
// names the identity the session was verified to resolve to.
func TestCallAsPrincipal(t *testing.T) {
	f := newCallFixture(t, metaGrants(metaPrincipal))

	res := f.call(toolCall, callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, ""))
	if res.IsError {
		t.Fatalf("call answered a tool error: %s", resultText(t, res))
	}
	out := decodeCallAnswer(t, res)
	if out.Subject.ID != metaPrincipal {
		t.Errorf("subject id = %q, want the principal %q", out.Subject.ID, metaPrincipal)
	}
	if out.Subject.Name != "Mari" {
		t.Errorf("subject name = %q, want %q", out.Subject.Name, "Mari")
	}
	if out.Data.Text != "hi" {
		t.Errorf("data.text = %q, want %q", out.Data.Text, "hi")
	}
	if out.Data.As != metaPrincipal {
		t.Errorf("data.as = %q, want the subject %q", out.Data.As, metaPrincipal)
	}
}

// TestCallAsChild: as names one of the granted identities, the session runs as
// it, and the answer says so.
func TestCallAsChild(t *testing.T) {
	f := newCallFixture(t, metaGrants(metaChildA))

	res := f.call(toolCall, callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, metaChildA))
	if res.IsError {
		t.Fatalf("call answered a tool error: %s", resultText(t, res))
	}
	out := decodeCallAnswer(t, res)
	if out.Subject.ID != metaChildA {
		t.Errorf("subject id = %q, want the child %q", out.Subject.ID, metaChildA)
	}
	if out.Subject.Name != "Jaan" {
		t.Errorf("subject name = %q, want %q", out.Subject.Name, "Jaan")
	}
	if out.Data.As != metaChildA {
		t.Errorf("data.as = %q, want the child %q", out.Data.As, metaChildA)
	}
}

// TestCallUngrantedActorDenied: an identity the token has no grant for is
// refused before the broker is asked to do anything, and the refusal is
// audited.
func TestCallUngrantedActorDenied(t *testing.T) {
	f := newCallFixture(t, metaGrants(metaChildA))

	res := f.call(toolCall, callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, metaChildB))
	if !res.IsError {
		t.Fatalf("call as an ungranted identity succeeded: %s", resultText(t, res))
	}
	if got, want := resultText(t, res), "denied: not allowed to act as this identity"; got != want {
		t.Errorf("the answer = %q, want %q", got, want)
	}
	if n := runCalls(f.broker); n != 0 {
		t.Errorf("the broker ran %d operations, want none: the identity is not granted", n)
	}

	row := requireOneAuditRow(t, f.auditRows())
	if row.Kind != "denied" {
		t.Errorf("kind = %q, want %q", row.Kind, "denied")
	}
	if row.Outcome != "denied" {
		t.Errorf("outcome = %q, want %q", row.Outcome, "denied")
	}
	if row.Service != testProviderName || row.Tool != "echo" {
		t.Errorf("service and tool = {%q, %q}, want {%q, %q}", row.Service, row.Tool, testProviderName, "echo")
	}
	if row.RequestedActor != unresolvedAuditActor {
		t.Errorf("requested_actor = %q, want %q", row.RequestedActor, unresolvedAuditActor)
	}
}

// TestCallUnknownTool: a tool the service does not declare is a bad_request,
// and it is audited as a denial.
func TestCallUnknownTool(t *testing.T) {
	f := newCallFixture(t, metaGrants(metaPrincipal))

	res := f.call(toolCall, callPayload(testProviderName, "nosuch", nil, ""))
	if !res.IsError {
		t.Fatalf("call of an unknown tool succeeded: %s", resultText(t, res))
	}
	if got, want := resultText(t, res), "bad_request: unknown tool"; got != want {
		t.Errorf("the answer = %q, want %q", got, want)
	}
	if n := runCalls(f.broker); n != 0 {
		t.Errorf("the broker ran %d operations, want none: the tool does not exist", n)
	}

	row := requireOneAuditRow(t, f.auditRows())
	if row.Kind != "denied" || row.Outcome != "bad_request" {
		t.Errorf("audit row = kind %q outcome %q, want kind %q outcome %q",
			row.Kind, row.Outcome, "denied", "bad_request")
	}
	if row.Tool != "nosuch" {
		t.Errorf("tool = %q, want the requested %q", row.Tool, "nosuch")
	}
}

// TestCallUnknownServiceEqualsDenied: a service that does not exist and one the
// token may not use are answered with the same words, so that the answer does
// not disclose which service names exist.
func TestCallUnknownServiceEqualsDenied(t *testing.T) {
	granted := newCallFixture(t, metaGrants(metaPrincipal))
	unknown := granted.call(toolCall, callPayload("nosuchservice", "echo", nil, ""))
	if !unknown.IsError {
		t.Fatalf("call of an unknown service succeeded: %s", resultText(t, unknown))
	}

	ungranted := newCallFixture(t, []store.Grant{
		{Service: testProviderName, PrincipalID: "another-principal", ActorID: metaChildA},
	})
	denied := ungranted.call(toolCall, callPayload(testProviderName, "echo", nil, ""))
	if !denied.IsError {
		t.Fatalf("call of an ungranted service succeeded: %s", resultText(t, denied))
	}

	want := "denied: no access to this service"
	if got := resultText(t, unknown); got != want {
		t.Errorf("the answer for an unknown service = %q, want %q", got, want)
	}
	if got := resultText(t, denied); got != want {
		t.Errorf("the answer for an ungranted service = %q, want %q", got, want)
	}
	for _, f := range []*callFixture{granted, ungranted} {
		row := requireOneAuditRow(t, f.auditRows())
		if row.Kind != "denied" || row.Outcome != "denied" {
			t.Errorf("audit row = kind %q outcome %q, want kind %q outcome %q",
				row.Kind, row.Outcome, "denied", "denied")
		}
	}
	if n := runCalls(granted.broker) + runCalls(ungranted.broker); n != 0 {
		t.Errorf("the broker ran %d operations, want none", n)
	}
}

// TestCallArgsMustBeObject: the args of a call are an object. Anything else is
// a bad_request, refused before the broker is asked to run anything.
func TestCallArgsMustBeObject(t *testing.T) {
	const objectArgs = `"service":"` + testProviderName + `","tool":"echo"`
	cases := []struct {
		name     string
		body     string
		wantText string
		wantTool string
	}{
		{"an array", `{` + objectArgs + `,"args":[1]}`, "bad_request: args must be an object", "echo"},
		{"a string", `{` + objectArgs + `,"args":"text"}`, "bad_request: args must be an object", "echo"},
		{"a number", `{` + objectArgs + `,"args":1}`, "bad_request: args must be an object", "echo"},
		{"true", `{` + objectArgs + `,"args":true}`, "bad_request: args must be an object", "echo"},
		// An argument object this package cannot decode says nothing about the
		// service tool, so the row names the MCP tool itself.
		{"an unknown member", `{` + objectArgs + `,"zz":1}`, "bad_request: invalid arguments", toolCall},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newCallFixture(t, metaGrants(metaPrincipal))

			res := f.call(toolCall, json.RawMessage(c.body))
			if !res.IsError {
				t.Fatalf("call accepted the arguments %s", c.body)
			}
			if got := resultText(t, res); got != c.wantText {
				t.Errorf("the answer = %q, want %q", got, c.wantText)
			}
			if n := runCalls(f.broker); n != 0 {
				t.Errorf("the broker ran %d operations, want none: the arguments were refused", n)
			}

			row := requireOneAuditRow(t, f.auditRows())
			if row.Kind != "denied" || row.Outcome != "bad_request" {
				t.Errorf("audit row = kind %q outcome %q, want kind %q outcome %q",
					row.Kind, row.Outcome, "denied", "bad_request")
			}
			if row.Tool != c.wantTool {
				t.Errorf("tool = %q, want %q", row.Tool, c.wantTool)
			}
		})
	}
}

// TestCallWritesAuditBeginAndFinish: a call that reaches the portal leaves one
// row, opened before the tool ran and finished after it, naming the requested
// identity and the one the session was verified to resolve to.
func TestCallWritesAuditBeginAndFinish(t *testing.T) {
	f := newCallFixture(t, metaGrants(metaChildA))

	res := f.call(toolCall, callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, metaChildA))
	if res.IsError {
		t.Fatalf("call answered a tool error: %s", resultText(t, res))
	}

	row := requireOneAuditRow(t, f.auditRows())
	if row.ID == 0 {
		t.Error("the row has no id: no row was inserted")
	}
	if row.Kind != "call" {
		t.Errorf("kind = %q, want %q", row.Kind, "call")
	}
	if row.Agent != "laptop" {
		t.Errorf("agent = %q, want the token's label %q", row.Agent, "laptop")
	}
	if row.Service != testProviderName {
		t.Errorf("service = %q, want %q", row.Service, testProviderName)
	}
	if row.Tool != "echo" {
		t.Errorf("tool = %q, want the tool that ran %q", row.Tool, "echo")
	}
	if row.RequestedActor != unresolvedAuditActor {
		t.Errorf("requested_actor = %q, want %q", row.RequestedActor, unresolvedAuditActor)
	}
	if row.VerifiedActor != unresolvedAuditActor {
		t.Errorf("verified_actor = %q, want %q", row.VerifiedActor, unresolvedAuditActor)
	}
	if row.Outcome != "ok" {
		t.Errorf("outcome = %q, want %q", row.Outcome, "ok")
	}
	if row.At != tokenTestNow.Unix() {
		t.Errorf("at = %d, want the clock's %d", row.At, tokenTestNow.Unix())
	}
	if row.FinishedAt != tokenTestNow.Unix() {
		t.Errorf("finished_at = %d, want the clock's %d: the row is still open", row.FinishedAt, tokenTestNow.Unix())
	}
}

// TestCallAuditOutcomeOnToolError: a tool that fails is audited with its code,
// not as ok, and the agent gets that code in the answer.
func TestCallAuditOutcomeOnToolError(t *testing.T) {
	f := newCallFixtureWith(t, newMetaBroker(), []service.Provider{failingProvider{}}, metaGrants(metaPrincipal))

	res := f.call(toolCall, callPayload(testProviderName, "fail", nil, ""))
	if !res.IsError {
		t.Fatalf("a failing tool answered no tool error: %s", resultText(t, res))
	}
	if got, want := resultText(t, res), "resource_denied: x"; got != want {
		t.Errorf("the answer = %q, want %q", got, want)
	}

	row := requireOneAuditRow(t, f.auditRows())
	if row.Kind != "call" {
		t.Errorf("kind = %q, want %q", row.Kind, "call")
	}
	if row.Outcome != "resource_denied" {
		t.Errorf("outcome = %q, want the tool's code %q", row.Outcome, "resource_denied")
	}
	if row.Tool != "fail" {
		t.Errorf("tool = %q, want %q", row.Tool, "fail")
	}
}

// TestRevokedWhileQueued: a token revoked while its call waits for the session
// is refused when the operation is about to start, and the tool never runs. One
// denial is audited, not a call.
func TestRevokedWhileQueued(t *testing.T) {
	p := &recordProvider{}
	f := newCallFixtureWith(t, newMetaBroker(), []service.Provider{p}, metaGrants(metaChildA))

	release := f.broker.BlockRun()
	done := f.callInBackground(context.Background(),
		callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, metaChildA))
	waitFor(t, "the queued operation", func() bool { return runCalls(f.broker) == 1 })

	tok := f.tokenRow()
	if err := f.s.RevokeToken(tok.ID, tokenTestNow.Unix(), nil); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	release()

	got := <-done
	if got.err != nil {
		t.Fatalf("the call failed in the protocol: %v", got.err)
	}
	if got.res == nil || !got.res.IsError {
		t.Fatalf("the call of a revoked token succeeded")
	}
	if text, want := resultText(t, got.res), "denied: not allowed to act as this identity"; text != want {
		t.Errorf("the answer = %q, want %q", text, want)
	}
	if n := p.ran.Load(); n != 0 {
		t.Errorf("the tool handler ran %d times, want 0: the token was revoked", n)
	}

	row := requireOneAuditRow(t, f.auditRows())
	if row.Kind != "denied" || row.Outcome != "denied" {
		t.Errorf("audit row = kind %q outcome %q, want kind %q outcome %q",
			row.Kind, row.Outcome, "denied", "denied")
	}
	if row.Tool != "echo" {
		t.Errorf("tool = %q, want %q", row.Tool, "echo")
	}
}

// TestGrantRemovedWhileQueued: the same, with the grant taken away instead of
// the token: the authorisation is checked again when the operation starts, so
// the call is refused and the tool never runs.
func TestGrantRemovedWhileQueued(t *testing.T) {
	p := &recordProvider{}
	f := newCallFixtureWith(t, newMetaBroker(), []service.Provider{p}, metaGrants(metaChildA))

	release := f.broker.BlockRun()
	done := f.callInBackground(context.Background(),
		callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, metaChildA))
	waitFor(t, "the queued operation", func() bool { return runCalls(f.broker) == 1 })

	if err := deleteGrant(f.s, testProviderName, metaPrincipal, metaChildA); err != nil {
		t.Fatalf("deleting the grant: %v", err)
	}
	release()

	got := <-done
	if got.err != nil {
		t.Fatalf("the call failed in the protocol: %v", got.err)
	}
	if got.res == nil || !got.res.IsError {
		t.Fatalf("the call of an ungranted identity succeeded")
	}
	if text, want := resultText(t, got.res), "denied: not allowed to act as this identity"; text != want {
		t.Errorf("the answer = %q, want %q", text, want)
	}
	if n := p.ran.Load(); n != 0 {
		t.Errorf("the tool handler ran %d times, want 0: the grant was taken away", n)
	}

	row := requireOneAuditRow(t, f.auditRows())
	if row.Kind != "denied" || row.Outcome != "denied" {
		t.Errorf("audit row = kind %q outcome %q, want kind %q outcome %q",
			row.Kind, row.Outcome, "denied", "denied")
	}
}

// TestExactlyOneAuditRowPerCall: whatever becomes of a call - it succeeds, its
// tool fails, the service is not connected, the queue is full, the caller gives
// up while it waits, or the identity is not granted - the audit table gains
// exactly one row.
func TestExactlyOneAuditRowPerCall(t *testing.T) {
	cases := []struct {
		name  string
		build func(t *testing.T) *callFixture
		call  func(t *testing.T, f *callFixture)
	}{
		{
			name:  "success",
			build: func(t *testing.T) *callFixture { return newCallFixture(t, metaGrants(metaPrincipal)) },
			call: func(t *testing.T, f *callFixture) {
				if res := f.call(toolCall, callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, "")); res.IsError {
					t.Errorf("the call was refused: %s", resultText(t, res))
				}
			},
		},
		{
			name: "tool error",
			build: func(t *testing.T) *callFixture {
				return newCallFixtureWith(t, newMetaBroker(), []service.Provider{failingProvider{}}, metaGrants(metaPrincipal))
			},
			call: func(t *testing.T, f *callFixture) {
				if res := f.call(toolCall, callPayload(testProviderName, "fail", nil, "")); !res.IsError {
					t.Error("the failing tool answered no tool error")
				}
			},
		},
		{
			name: "not connected",
			build: func(t *testing.T) *callFixture {
				f := newCallFixture(t, metaGrants(metaPrincipal))
				f.broker.SetStatus(notConnectedStatus())
				return f
			},
			call: func(t *testing.T, f *callFixture) {
				if res := f.call(toolCall, callPayload(testProviderName, "echo", nil, "")); !res.IsError {
					t.Error("a call of a service that is not connected succeeded")
				}
			},
		},
		{
			name: "queue full",
			build: func(t *testing.T) *callFixture {
				f := newCallFixture(t, metaGrants(metaPrincipal))
				f.broker.FailNext("Run", tara.Errf(tara.CodeQueueFull, "the queue is full"))
				return f
			},
			call: func(t *testing.T, f *callFixture) {
				if res := f.call(toolCall, callPayload(testProviderName, "echo", nil, "")); !res.IsError {
					t.Error("a call into a full queue succeeded")
				}
			},
		},
		{
			name:  "caller gives up while queued",
			build: func(t *testing.T) *callFixture { return newCallFixture(t, metaGrants(metaPrincipal)) },
			call: func(t *testing.T, f *callFixture) {
				a, ok, err := f.r.resolve(f.token)
				if err != nil || !ok {
					t.Fatalf("resolve of the fixture's own token: ok = %v, err = %v", ok, err)
				}
				// The handler is called directly, with a context of its own: the
				// MCP client's own cancellation does not reach the server's
				// request context in this transport, and what this case is about
				// is the row the router leaves when the broker reports a caller
				// that gave up while the operation was queued.
				release := f.broker.BlockRun()
				ctx, cancel := context.WithCancel(context.WithValue(context.Background(), agentKey{}, a))
				done := make(chan struct{})
				go func() {
					defer close(done)
					_, _ = toolHandler(t, f.r, toolCall)(ctx, callRequest(toolCall,
						`{"service":"health","tool":"echo"}`))
				}()
				waitFor(t, "the queued operation", func() bool { return runCalls(f.broker) == 1 })
				cancel()
				release()
				<-done

				waitFor(t, "the audit row of the abandoned call", func() bool { return len(f.auditRows()) >= 1 })
				rows := f.auditRows()
				if len(rows) != 1 {
					t.Fatalf("the audit table has %d rows, want 1", len(rows))
				}
				if rows[0].Kind != "denied" || rows[0].Outcome != "timeout" {
					t.Errorf("audit row = kind %q outcome %q, want kind %q outcome %q",
						rows[0].Kind, rows[0].Outcome, "denied", "timeout")
				}
			},
		},
		{
			// The grant exists, the broker's actor list does not know the
			// identity: the operation reaches Run and the broker refuses to act
			// as it.
			name: "unknown identity",
			build: func(t *testing.T) *callFixture {
				return newCallFixture(t, metaGrants(metaChildA, unknownActor))
			},
			call: func(t *testing.T, f *callFixture) {
				res := f.call(toolCall, callPayload(testProviderName, "echo", nil, unknownActor))
				if !res.IsError {
					t.Fatal("a call as an identity the session does not know succeeded")
				}
				if text := resultText(t, res); !strings.HasPrefix(text, "actor_refused: ") {
					t.Errorf("the answer = %q, want it to start with %q", text, "actor_refused: ")
				}
				if n := runCalls(f.broker); n != 1 {
					t.Fatalf("the broker ran %d operations, want 1: the identity is granted", n)
				}
				rows := f.auditRows()
				if len(rows) != 1 {
					t.Fatalf("the audit table has %d rows, want 1", len(rows))
				}
				if rows[0].Kind != "call" || rows[0].Outcome != "actor_refused" {
					t.Errorf("audit row = kind %q outcome %q, want kind %q outcome %q",
						rows[0].Kind, rows[0].Outcome, "call", "actor_refused")
				}
				if rows[0].FinishedAt == 0 {
					t.Error("the row is still open: an operation the broker refused was not finished")
				}
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := c.build(t)
			c.call(t, f)
			if rows := f.auditRows(); len(rows) != 1 {
				t.Fatalf("the audit table has %d rows, want exactly 1", len(rows))
			}
		})
	}
}

// unknownActor is an identity the token can be granted while the fake service
// does not know it: a grant is the owner's word, the actor list is the portal's.
const unknownActor = "Z"

// unresolvedAuditActor is the opaque value new audit rows carry for an actor
// id that is not a proven registry person.
const unresolvedAuditActor = "unresolved"

// closingRunBroker is the fake broker whose Run closes the store before it
// answers: the one way a refused operation cannot be audited.
type closingRunBroker struct {
	*taratest.FakeBroker
	s *store.Store
}

// Run closes the store first, so that the refusal this broker reports has no
// audit row it could be written to.
func (b *closingRunBroker) Run(ctx context.Context, service, actorID string, hooks tara.RunHooks,
	fn func(ctx context.Context, op *tara.Op) (any, error),
) (any, tara.Actor, error) {
	_ = b.s.Close()
	return b.FakeBroker.Run(ctx, service, actorID, hooks, fn)
}

// TestCallRejectionAuditFailureIsStorageFailure: a refusal whose audit row
// cannot be written is answered as a storage failure, not with the broker's own
// reason: the agent must not learn why the call did not run from an operation
// the audit never recorded.
func TestCallRejectionAuditFailureIsStorageFailure(t *testing.T) {
	broker := &closingRunBroker{FakeBroker: newMetaBroker()}
	f := newCallFixtureOver(t, broker, []service.Provider{testProvider{}}, metaGrants(metaPrincipal))
	broker.s = f.s
	broker.SetStatus(notConnectedStatus())

	res := f.call(toolCall, callPayload(testProviderName, "echo", nil, ""))
	if !res.IsError {
		t.Fatalf("the call succeeded although its refusal could not be audited: %s", resultText(t, res))
	}
	if got, want := resultText(t, res), "storage_failed: audit unavailable"; got != want {
		t.Errorf("the answer = %q, want %q", got, want)
	}
}

// TestCallNotConnected: a service whose session is gone costs the call the
// not_connected code, and the refusal is audited as one.
func TestCallNotConnected(t *testing.T) {
	f := newCallFixture(t, metaGrants(metaPrincipal))
	f.broker.SetStatus(notConnectedStatus())

	res := f.call(toolCall, callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, ""))
	if !res.IsError {
		t.Fatalf("a call of a service that is not connected succeeded: %s", resultText(t, res))
	}
	if text := resultText(t, res); !strings.HasPrefix(text, "not_connected: ") {
		t.Errorf("the answer = %q, want it to start with %q", text, "not_connected: ")
	}

	row := requireOneAuditRow(t, f.auditRows())
	if row.Kind != "denied" {
		t.Errorf("kind = %q, want %q", row.Kind, "denied")
	}
	if row.Outcome != "not_connected" {
		t.Errorf("outcome = %q, want %q", row.Outcome, "not_connected")
	}
	if row.Service != testProviderName || row.Tool != "echo" {
		t.Errorf("service and tool = {%q, %q}, want {%q, %q}", row.Service, row.Tool, testProviderName, "echo")
	}
	if row.RequestedActor != "" {
		t.Errorf("requested_actor = %q, want the empty principal request", row.RequestedActor)
	}
}

// TestCallResultTooLarge: a result above the limit is not handed out, and the
// audit says the answer failed instead of calling it ok.
func TestCallResultTooLarge(t *testing.T) {
	f := newCallFixture(t, metaGrants(metaPrincipal))

	res := f.call(toolCall, callPayload(testProviderName, "big", map[string]any{"n": tara.ResultLimit}, ""))
	if !res.IsError {
		// The answer is not quoted: it is the oversized result itself.
		t.Fatal("a call above the result limit succeeded")
	}
	if got, want := resultText(t, res), "upstream_failure: result too large"; got != want {
		t.Errorf("the answer = %q, want %q", got, want)
	}

	row := requireOneAuditRow(t, f.auditRows())
	if row.Kind != "call" {
		t.Errorf("kind = %q, want %q", row.Kind, "call")
	}
	if row.Outcome != "upstream_failure" {
		t.Errorf("outcome = %q, want %q: the result never reached the agent", row.Outcome, "upstream_failure")
	}
	if row.FinishedAt != tokenTestNow.Unix() {
		t.Errorf("finished_at = %d, want the clock's %d", row.FinishedAt, tokenTestNow.Unix())
	}
}

// TestArgsNotInAudit: the arguments of a call are the agent's own data and are
// never written to the audit table.
func TestArgsNotInAudit(t *testing.T) {
	const marker = "ZZZTOP"
	f := newCallFixture(t, metaGrants(metaPrincipal))

	res := f.call(toolCall, callPayload(testProviderName, "echo", map[string]any{"text": marker}, ""))
	if res.IsError {
		t.Fatalf("call answered a tool error: %s", resultText(t, res))
	}
	if text := resultText(t, res); !strings.Contains(text, marker) {
		t.Fatalf("the answer does not carry the tool's result, so the tool did not run")
	}

	row := requireOneAuditRow(t, f.auditRows())
	for _, column := range []string{row.Kind, row.Agent, row.Service, row.Tool,
		row.RequestedActor, row.VerifiedActor, row.Outcome} {
		if strings.Contains(column, marker) {
			t.Errorf("an audit column holds the tool's arguments; it must not be stored")
		}
	}
}

// TestAuditFinishFailureWithholdsData: when the row of a call cannot be
// finished, the agent gets a storage failure and not the data the audit never
// recorded as delivered.
func TestAuditFinishFailureWithholdsData(t *testing.T) {
	p := &closingProvider{}
	f := newCallFixtureWith(t, newMetaBroker(), []service.Provider{p}, metaGrants(metaPrincipal))
	p.s = f.s

	res := f.call(toolCall, callPayload(testProviderName, "echo", nil, ""))
	if !res.IsError {
		t.Fatalf("the call succeeded although its audit row cannot be finished")
	}
	text := resultText(t, res)
	if !strings.HasPrefix(text, "storage_failed: ") {
		t.Errorf("the answer = %q, want it to start with %q", text, "storage_failed: ")
	}
	if strings.Contains(text, closingOutput) {
		t.Error("the answer carries the tool's output although the audit could not record it")
	}
}

// TestConcurrentCallsNoRace: twenty calls at once all reach their tool, and the
// audit holds one finished row for each of them. Run it with -race.
func TestConcurrentCallsNoRace(t *testing.T) {
	const calls = 20
	f := newCallFixture(t, metaGrants(metaPrincipal))

	var wg sync.WaitGroup
	problems := make(chan string, calls)
	for i := 0; i < calls; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res, err := f.sess.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      toolCall,
				Arguments: callPayload(testProviderName, "echo", map[string]any{"text": fmt.Sprintf("t%d", i)}, ""),
			})
			if err != nil {
				problems <- fmt.Sprintf("call %d failed in the protocol: %v", i, err)
				return
			}
			text, ok := textOf(res)
			if !ok {
				problems <- fmt.Sprintf("call %d answered no single text content", i)
				return
			}
			if res.IsError {
				problems <- fmt.Sprintf("call %d was refused: %s", i, text)
				return
			}
			var out callAnswerJSON
			if err := json.Unmarshal([]byte(text), &out); err != nil {
				problems <- fmt.Sprintf("call %d answered a shape that is not the contract's", i)
				return
			}
			if out.Subject.ID != metaPrincipal {
				problems <- fmt.Sprintf("call %d ran as %q, want the principal", i, out.Subject.ID)
			}
		}(i)
	}
	wg.Wait()
	close(problems)
	for problem := range problems {
		t.Error(problem)
	}

	if rows := f.auditRows(); len(rows) != calls {
		t.Fatalf("the audit table has %d rows, want %d: one per call", len(rows), calls)
	}
}

// TestWriteToolDeniedWithoutWriteGrant: a write tool is refused for a read-only
// grant with the exact message, before the broker runs anything, and the
// refusal is audited as a denial.
func TestWriteToolDeniedWithoutWriteGrant(t *testing.T) {
	p := &writeProvider{}
	f := newCallFixtureWith(t, newMetaBroker(), []service.Provider{p}, metaGrants(metaPrincipal))

	res := f.call(toolCall, callPayload(testProviderName, "write", nil, ""))
	if !res.IsError {
		t.Fatalf("a write tool ran with a read-only grant: %s", resultText(t, res))
	}
	if got, want := resultText(t, res), "denied: this token may only read here"; got != want {
		t.Errorf("the answer = %q, want %q", got, want)
	}
	if n := p.writes.Load(); n != 0 {
		t.Errorf("the write handler ran %d times, want 0", n)
	}
	if n := p.reads.Load(); n != 0 {
		t.Errorf("the read handler ran %d times, want 0", n)
	}
	if n := runCalls(f.broker); n != 0 {
		t.Errorf("the broker ran %d operations, want none: the token may only read", n)
	}

	row := requireOneAuditRow(t, f.auditRows())
	if row.Kind != "denied" || row.Outcome != "denied" {
		t.Errorf("audit row = kind %q outcome %q, want kind %q outcome %q",
			row.Kind, row.Outcome, "denied", "denied")
	}
	if row.Service != testProviderName || row.Tool != "write" {
		t.Errorf("service and tool = {%q, %q}, want {%q, %q}",
			row.Service, row.Tool, testProviderName, "write")
	}
}

// TestWriteToolAllowedWithWriteGrant: the same tool runs when the grant has
// write access, and the call is audited as a normal call.
func TestWriteToolAllowedWithWriteGrant(t *testing.T) {
	p := &writeProvider{}
	f := newCallFixtureWith(t, newMetaBroker(), []service.Provider{p}, metaWriteGrants(metaPrincipal))

	res := f.call(toolCall, callPayload(testProviderName, "write", nil, ""))
	if res.IsError {
		t.Fatalf("a write tool was refused with a write grant: %s", resultText(t, res))
	}
	var out struct {
		Subject struct {
			ID string `json:"id"`
		} `json:"subject"`
		Data struct {
			Kind string `json:"kind"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
		t.Fatalf("the answer is not the call shape: %v", err)
	}
	if out.Subject.ID != metaPrincipal {
		t.Errorf("subject id = %q, want the principal %q", out.Subject.ID, metaPrincipal)
	}
	if out.Data.Kind != "write" {
		t.Errorf("data.kind = %q, want %q", out.Data.Kind, "write")
	}
	if n := p.writes.Load(); n != 1 {
		t.Errorf("the write handler ran %d times, want 1", n)
	}

	row := requireOneAuditRow(t, f.auditRows())
	if row.Kind != "call" || row.Outcome != "ok" {
		t.Errorf("audit row = kind %q outcome %q, want kind %q outcome %q",
			row.Kind, row.Outcome, "call", "ok")
	}
}

// TestWriteGrantIsPerActor: write access belongs to one grant. A token may
// write as the principal and only read as the child.
func TestWriteGrantIsPerActor(t *testing.T) {
	p := &writeProvider{}
	grants := []store.Grant{
		{Service: testProviderName, PrincipalID: metaPrincipal, ActorID: metaPrincipal, Write: true},
		{Service: testProviderName, PrincipalID: metaPrincipal, ActorID: metaChildA, Write: false},
	}
	f := newCallFixtureWith(t, newMetaBroker(), []service.Provider{p}, grants)

	child := f.call(toolCall, callPayload(testProviderName, "write", nil, metaChildA))
	if !child.IsError {
		t.Fatalf("the write tool ran as the child with a read-only grant: %s", resultText(t, child))
	}
	if got, want := resultText(t, child), "denied: this token may only read here"; got != want {
		t.Errorf("the answer for the child = %q, want %q", got, want)
	}
	if n := p.writes.Load(); n != 0 {
		t.Errorf("the write handler ran %d times for the child, want 0", n)
	}
	first := requireOneAuditRow(t, f.auditRows())
	if first.Kind != "denied" || first.Outcome != "denied" || first.RequestedActor != unresolvedAuditActor {
		t.Errorf("audit row = kind %q outcome %q requested_actor %q, want denied/denied/%q",
			first.Kind, first.Outcome, first.RequestedActor, unresolvedAuditActor)
	}

	principal := f.call(toolCall, callPayload(testProviderName, "write", nil, ""))
	if principal.IsError {
		t.Fatalf("the write tool was refused for the principal with a write grant: %s", resultText(t, principal))
	}
	if n := p.writes.Load(); n != 1 {
		t.Errorf("the write handler ran %d times after the principal's call, want 1", n)
	}
	rows := f.auditRows()
	if len(rows) != 2 {
		t.Fatalf("the audit table has %d rows, want 2", len(rows))
	}
}

// TestWriteCheckedAgainAtExecution: the write grant is checked again when the
// operation is about to start, so a token that lost write access while its
// call was queued is refused and the tool never runs.
func TestWriteCheckedAgainAtExecution(t *testing.T) {
	p := &writeProvider{}
	f := newCallFixtureWith(t, newMetaBroker(), []service.Provider{p}, metaWriteGrants(metaPrincipal))

	release := f.broker.BlockRun()
	done := f.callInBackground(context.Background(),
		callPayload(testProviderName, "write", nil, ""))
	waitFor(t, "the queued operation", func() bool { return runCalls(f.broker) == 1 })

	if err := clearGrantWrite(f.s, testProviderName, metaPrincipal, metaPrincipal); err != nil {
		t.Fatalf("clearing the write flag: %v", err)
	}
	release()

	got := <-done
	if got.err != nil {
		t.Fatalf("the call failed in the protocol: %v", got.err)
	}
	if got.res == nil || !got.res.IsError {
		t.Fatalf("the call succeeded after the grant lost write access")
	}
	if text, want := resultText(t, got.res), "denied: this token may only read here"; text != want {
		t.Errorf("the answer = %q, want %q", text, want)
	}
	if n := p.writes.Load(); n != 0 {
		t.Errorf("the write handler ran %d times, want 0: the grant lost write access", n)
	}

	row := requireOneAuditRow(t, f.auditRows())
	if row.Kind != "denied" || row.Outcome != "denied" {
		t.Errorf("audit row = kind %q outcome %q, want kind %q outcome %q",
			row.Kind, row.Outcome, "denied", "denied")
	}
	if row.Tool != "write" {
		t.Errorf("tool = %q, want %q", row.Tool, "write")
	}
}

// TestReadToolIgnoresWriteFlag: a read tool runs for a grant whether or not
// the grant carries write access.
func TestReadToolIgnoresWriteFlag(t *testing.T) {
	for _, write := range []bool{false, true} {
		name := "read-only grant"
		if write {
			name = "write grant"
		}
		t.Run(name, func(t *testing.T) {
			p := &writeProvider{}
			grant := store.Grant{Service: testProviderName, PrincipalID: metaPrincipal, ActorID: metaPrincipal, Write: write}
			f := newCallFixtureWith(t, newMetaBroker(), []service.Provider{p}, []store.Grant{grant})

			res := f.call(toolCall, callPayload(testProviderName, "read", nil, ""))
			if res.IsError {
				t.Fatalf("a read tool was refused with a grant of write=%v: %s", write, resultText(t, res))
			}
			if n := p.reads.Load(); n != 1 {
				t.Errorf("the read handler ran %d times, want 1", n)
			}
			if n := p.writes.Load(); n != 0 {
				t.Errorf("the write handler ran %d times, want 0", n)
			}
			var out struct {
				Data struct {
					Kind string `json:"kind"`
				} `json:"data"`
			}
			if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
				t.Fatalf("the answer is not the call shape: %v", err)
			}
			if out.Data.Kind != "read" {
				t.Errorf("data.kind = %q, want %q", out.Data.Kind, "read")
			}
			row := requireOneAuditRow(t, f.auditRows())
			if row.Kind != "call" || row.Outcome != "ok" {
				t.Errorf("audit row = kind %q outcome %q, want kind %q outcome %q",
					row.Kind, row.Outcome, "call", "ok")
			}
		})
	}
}

// TestToolNotInListDenied: a tool missing from a limited grant is refused with
// the exact message, the handler never runs and the refusal is audited as one
// denied row.
func TestToolNotInListDenied(t *testing.T) {
	p := &recordProvider{}
	grants := []store.Grant{{
		Service:     testProviderName,
		PrincipalID: metaPrincipal,
		ActorID:     metaPrincipal,
		Tools:       []store.ToolAccess{{Name: "big"}},
	}}
	f := newCallFixtureWith(t, newMetaBroker(), []service.Provider{p}, grants)

	res := f.call(toolCall, callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, ""))
	if !res.IsError {
		t.Fatalf("a tool missing from the list was called: %s", resultText(t, res))
	}
	if got, want := resultText(t, res), "denied: this token may not use this tool"; got != want {
		t.Errorf("the answer = %q, want %q", got, want)
	}
	if n := p.ran.Load(); n != 0 {
		t.Errorf("the tool handler ran %d times, want 0: the tool is not in the list", n)
	}
	if n := runCalls(f.broker); n != 0 {
		t.Errorf("the broker ran %d operations, want none: the tool is not in the list", n)
	}
	row := requireOneAuditRow(t, f.auditRows())
	if row.Kind != "denied" || row.Outcome != "denied" {
		t.Errorf("audit row = kind %q outcome %q, want kind %q outcome %q",
			row.Kind, row.Outcome, "denied", "denied")
	}
	if row.Service != testProviderName || row.Tool != "echo" {
		t.Errorf("service and tool = {%q, %q}, want {%q, %q}",
			row.Service, row.Tool, testProviderName, "echo")
	}
	if row.RequestedActor != "" {
		t.Errorf("requested_actor = %q, want the empty principal request", row.RequestedActor)
	}
}

// TestToolInListRuns: a read tool named in the list runs with a read-only
// entry, and a write tool runs only with an entry that carries Write.
func TestToolInListRuns(t *testing.T) {
	t.Run("read tool", func(t *testing.T) {
		p := &writeProvider{}
		grants := []store.Grant{{
			Service:     testProviderName,
			PrincipalID: metaPrincipal,
			ActorID:     metaPrincipal,
			Tools:       []store.ToolAccess{{Name: "read"}},
		}}
		a := agentWithGrants(grants...)
		if !a.mayCall(testProviderName, metaPrincipal, "", service.Tool{Name: "read"}) {
			t.Fatal("mayCall refused a read tool named in the list")
		}
		if a.mayCall(testProviderName, metaPrincipal, "", service.Tool{Name: "write", Write: true}) {
			t.Fatal("mayCall allowed a write tool missing from the list")
		}
		f := newCallFixtureWith(t, newMetaBroker(), []service.Provider{p}, grants)

		res := f.call(toolCall, callPayload(testProviderName, "read", nil, ""))
		if res.IsError {
			t.Fatalf("a read tool named in the list was refused: %s", resultText(t, res))
		}
		var out struct {
			Subject struct {
				ID string `json:"id"`
			} `json:"subject"`
			Data struct {
				Kind string `json:"kind"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
			t.Fatalf("the answer is not the call shape: %v", err)
		}
		if out.Subject.ID != metaPrincipal || out.Data.Kind != "read" {
			t.Errorf("answer = subject %q data.kind %q, want %q and %q",
				out.Subject.ID, out.Data.Kind, metaPrincipal, "read")
		}
		if n := p.reads.Load(); n != 1 {
			t.Errorf("the read handler ran %d times, want 1", n)
		}
		if n := p.writes.Load(); n != 0 {
			t.Errorf("the write handler ran %d times, want 0", n)
		}
		row := requireOneAuditRow(t, f.auditRows())
		if row.Kind != "call" || row.Outcome != "ok" || row.Tool != "read" {
			t.Errorf("audit row = kind %q outcome %q tool %q, want %q %q %q",
				row.Kind, row.Outcome, row.Tool, "call", "ok", "read")
		}
	})

	t.Run("write tool with a write entry", func(t *testing.T) {
		p := &writeProvider{}
		grants := []store.Grant{{
			Service:     testProviderName,
			PrincipalID: metaPrincipal,
			ActorID:     metaPrincipal,
			Tools:       []store.ToolAccess{{Name: "write", Write: true}},
		}}
		a := agentWithGrants(grants...)
		if !a.mayCall(testProviderName, metaPrincipal, "", service.Tool{Name: "write", Write: true}) {
			t.Fatal("mayCall refused a write tool whose entry has Write")
		}
		f := newCallFixtureWith(t, newMetaBroker(), []service.Provider{p}, grants)

		res := f.call(toolCall, callPayload(testProviderName, "write", nil, ""))
		if res.IsError {
			t.Fatalf("a write tool with a write entry was refused: %s", resultText(t, res))
		}
		var out struct {
			Data struct {
				Kind string `json:"kind"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
			t.Fatalf("the answer is not the call shape: %v", err)
		}
		if out.Data.Kind != "write" {
			t.Errorf("data.kind = %q, want %q", out.Data.Kind, "write")
		}
		if n := p.writes.Load(); n != 1 {
			t.Errorf("the write handler ran %d times, want 1", n)
		}
		if n := p.reads.Load(); n != 0 {
			t.Errorf("the read handler ran %d times, want 0", n)
		}
		row := requireOneAuditRow(t, f.auditRows())
		if row.Kind != "call" || row.Outcome != "ok" || row.Tool != "write" {
			t.Errorf("audit row = kind %q outcome %q tool %q, want %q %q %q",
				row.Kind, row.Outcome, row.Tool, "call", "ok", "write")
		}
	})
}

// TestWriteToolNeedsWriteEntry: a write tool whose list entry lacks Write is
// refused with the read-only message, even when another entry makes the
// grant's own Write flag true.
func TestWriteToolNeedsWriteEntry(t *testing.T) {
	p := &writeProvider{}
	grants := []store.Grant{{
		Service:     testProviderName,
		PrincipalID: metaPrincipal,
		ActorID:     metaPrincipal,
		Tools: []store.ToolAccess{
			{Name: "read", Write: true},
			{Name: "write", Write: false},
		},
	}}
	a := agentWithGrants(grants...)
	if !a.mayCall(testProviderName, metaPrincipal, "", service.Tool{Name: "read"}) {
		t.Fatal("mayCall refused a read tool whose entry exists")
	}
	if a.mayCall(testProviderName, metaPrincipal, "", service.Tool{Name: "write", Write: true}) {
		t.Fatal("mayCall allowed a write tool whose entry has no Write")
	}
	f := newCallFixtureWith(t, newMetaBroker(), []service.Provider{p}, grants)

	res := f.call(toolCall, callPayload(testProviderName, "write", nil, ""))
	if !res.IsError {
		t.Fatalf("a write tool whose entry lacks Write ran: %s", resultText(t, res))
	}
	if got, want := resultText(t, res), "denied: this token may only read here"; got != want {
		t.Errorf("the answer = %q, want %q", got, want)
	}
	if n := p.writes.Load(); n != 0 {
		t.Errorf("the write handler ran %d times, want 0", n)
	}
	if n := p.reads.Load(); n != 0 {
		t.Errorf("the read handler ran %d times, want 0", n)
	}
	if n := runCalls(f.broker); n != 0 {
		t.Errorf("the broker ran %d operations, want none", n)
	}
	row := requireOneAuditRow(t, f.auditRows())
	if row.Kind != "denied" || row.Outcome != "denied" || row.Tool != "write" {
		t.Errorf("audit row = kind %q outcome %q tool %q, want %q %q %q",
			row.Kind, row.Outcome, row.Tool, "denied", "denied", "write")
	}
}

// TestToolListIsPerActor: the tool list belongs to one grant. The principal may
// call the tool named in its list, the child may not call it from its own list.
func TestToolListIsPerActor(t *testing.T) {
	p := &recordProvider{}
	grants := []store.Grant{
		{
			Service: testProviderName, PrincipalID: metaPrincipal, ActorID: metaPrincipal,
			Tools: []store.ToolAccess{{Name: "echo"}},
		},
		{
			Service: testProviderName, PrincipalID: metaPrincipal, ActorID: metaChildA,
			Tools: []store.ToolAccess{{Name: "big"}},
		},
	}
	a := agentWithGrants(grants...)
	if !a.mayCall(testProviderName, metaPrincipal, "", service.Tool{Name: "echo"}) {
		t.Fatal("mayCall refused echo for the principal whose list names it")
	}
	if a.mayCall(testProviderName, metaPrincipal, metaChildA, service.Tool{Name: "echo"}) {
		t.Fatal("mayCall allowed echo for the child whose list does not name it")
	}
	if !a.mayCall(testProviderName, metaPrincipal, metaChildA, service.Tool{Name: "big"}) {
		t.Fatal("mayCall refused big for the child whose list names it")
	}
	if a.mayCall(testProviderName, metaPrincipal, "", service.Tool{Name: "big"}) {
		t.Fatal("mayCall allowed big for the principal whose list does not name it")
	}
	f := newCallFixtureWith(t, newMetaBroker(), []service.Provider{p}, grants)

	res := f.call(toolCall, callPayload(testProviderName, "echo", map[string]any{"text": "hello"}, ""))
	if res.IsError {
		t.Fatalf("the principal was refused echo: %s", resultText(t, res))
	}
	if out := decodeCallAnswer(t, res); out.Data.Text != "hello" || out.Subject.ID != metaPrincipal {
		t.Errorf("answer = text %q subject %q, want %q and %q",
			out.Data.Text, out.Subject.ID, "hello", metaPrincipal)
	}
	if n := p.ran.Load(); n != 1 {
		t.Errorf("the echo handler ran %d times, want 1", n)
	}

	child := f.call(toolCall, callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, metaChildA))
	if !child.IsError {
		t.Fatalf("the child called echo from the principal's list: %s", resultText(t, child))
	}
	if got, want := resultText(t, child), "denied: this token may not use this tool"; got != want {
		t.Errorf("the answer for the child = %q, want %q", got, want)
	}
	if n := p.ran.Load(); n != 1 {
		t.Errorf("the echo handler ran %d times after the child's refusal, want 1", n)
	}
	if n := runCalls(f.broker); n != 1 {
		t.Errorf("the broker ran %d operations, want 1: the child's call was refused before it", n)
	}

	bigRes := f.call(toolCall, callPayload(testProviderName, "big", map[string]any{"n": 3}, metaChildA))
	if bigRes.IsError {
		t.Fatalf("the child was refused big from its own list: %s", resultText(t, bigRes))
	}
	var bigOut struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal([]byte(resultText(t, bigRes)), &bigOut); err != nil {
		t.Fatalf("the big answer is not JSON: %v", err)
	}
	if bigOut.Data != "xxx" {
		t.Errorf("big data = %q, want %q", bigOut.Data, "xxx")
	}

	rows := f.auditRows()
	if len(rows) != 3 {
		t.Fatalf("the audit table has %d rows, want 3", len(rows))
	}
	denied := rows[1]
	if denied.Kind != "denied" || denied.Outcome != "denied" ||
		denied.Tool != "echo" || denied.RequestedActor != unresolvedAuditActor {
		t.Errorf("denied row = kind %q outcome %q tool %q requested_actor %q, want denied/denied/echo/%q",
			denied.Kind, denied.Outcome, denied.Tool, denied.RequestedActor, unresolvedAuditActor)
	}
}

// TestToolListCheckedAgainAtExecution: the tool list is checked again when the
// operation is about to start, so a tool removed from the list while its call
// was queued is refused and the handler never runs.
func TestToolListCheckedAgainAtExecution(t *testing.T) {
	p := &recordProvider{}
	grants := []store.Grant{{
		Service:     testProviderName,
		PrincipalID: metaPrincipal,
		ActorID:     metaPrincipal,
		Tools:       []store.ToolAccess{{Name: "echo"}, {Name: "big"}},
	}}
	f := newCallFixtureWith(t, newMetaBroker(), []service.Provider{p}, grants)

	release := f.broker.BlockRun()
	done := f.callInBackground(context.Background(),
		callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, ""))
	waitFor(t, "the queued operation", func() bool { return runCalls(f.broker) == 1 })

	if err := deleteGrantTool(f.s, testProviderName, metaPrincipal, metaPrincipal, "echo"); err != nil {
		t.Fatalf("deleting the tool row: %v", err)
	}
	release()

	got := <-done
	if got.err != nil {
		t.Fatalf("the call failed in the protocol: %v", got.err)
	}
	if got.res == nil || !got.res.IsError {
		t.Fatalf("the call succeeded after the tool left the list")
	}
	if text, want := resultText(t, got.res), "denied: this token may not use this tool"; text != want {
		t.Errorf("the answer = %q, want %q", text, want)
	}
	if n := p.ran.Load(); n != 0 {
		t.Errorf("the tool handler ran %d times, want 0: the tool left the list", n)
	}

	row := requireOneAuditRow(t, f.auditRows())
	if row.Kind != "denied" || row.Outcome != "denied" {
		t.Errorf("audit row = kind %q outcome %q, want kind %q outcome %q",
			row.Kind, row.Outcome, "denied", "denied")
	}
	if row.Tool != "echo" {
		t.Errorf("tool = %q, want %q", row.Tool, "echo")
	}
}

// TestRemovedActorWhileQueued: a named-person grant resolves only while the
// child is on the accepted roster. When the actor is removed while the call is
// queued, the execution-time reload sees no matching grant and denies the call
// before the handler runs, leaving one opaque denied audit row.
func TestRemovedActorWhileQueued(t *testing.T) {
	p := &recordProvider{}
	var childID int64
	setup := func(s *store.Store) []store.Grant {
		seedRuleLogin(t, s)
		seedRuleRoster(t, s, ruleActorRows())
		childID = rulePersonID(t, s, ruleChildCode)
		return []store.Grant{{
			Service: testProviderName, Selector: store.GrantPerson, PersonID: childID,
		}}
	}
	f := newCallFixtureWithSetup(t, ruleBroker(), []service.Provider{p}, setup)

	a, ok, err := f.r.resolve(f.token)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if !ok {
		t.Fatal("resolve returned no agent for a live token")
	}
	if len(a.grants) != 1 {
		t.Fatalf("resolved agent has %d grants, want 1 named-person grant for the child", len(a.grants))
	}
	if a.grants[0].PrincipalID != ruleOwnerCode || a.grants[0].ActorID != ruleChildCode || a.grants[0].Selector != "" {
		t.Fatal("resolved grant is not the expanded exact child triple")
	}
	expectResolvedGrant(t, "child grant", a.grants[0], ruleChildCode, false, nil)

	release := f.broker.BlockRun()
	done := f.callInBackground(context.Background(),
		callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, ruleChildCode))
	waitFor(t, "the queued operation", func() bool { return runCalls(f.broker) == 1 })

	// Remove the child from the accepted roster while the operation waits.
	seedRuleRoster(t, f.s, []store.ActorRow{ruleOwnerRow()})
	release()

	got := <-done
	if got.err != nil {
		t.Fatalf("the call failed in the protocol: %v", got.err)
	}
	if got.res == nil || !got.res.IsError {
		t.Fatal("the call succeeded after its actor left the roster")
	}
	if text, want := resultText(t, got.res), "denied: not allowed to act as this identity"; text != want {
		t.Errorf("the answer = %q, want %q", text, want)
	}
	if n := p.ran.Load(); n != 0 {
		t.Errorf("the tool handler ran %d times, want 0: the actor left the roster", n)
	}
	if n := runCalls(f.broker); n != 1 {
		t.Errorf("the broker ran %d operations, want 1: the operation was queued once", n)
	}

	row := requireOneAuditRow(t, f.auditRows())
	if row.Kind != "denied" || row.Outcome != "denied" {
		t.Errorf("audit row = kind %q outcome %q, want kind %q outcome %q",
			row.Kind, row.Outcome, "denied", "denied")
	}
	if row.Service != testProviderName || row.Tool != "echo" {
		t.Errorf("service and tool = {%q, %q}, want {%q, %q}",
			row.Service, row.Tool, testProviderName, "echo")
	}
	if wantRef := fmt.Sprintf("person:%d", childID); row.RequestedActor != wantRef {
		t.Error("requested_actor is not the opaque person reference of the known child")
	}
	if row.VerifiedActor != "" {
		t.Error("verified_actor is set on a call denied before execution")
	}
}

// authorityProvider is a provider with a named write tool, an unrestricted
// read tool and an OnlyTool-restricted read endpoint. Its handlers use the
// operation client so that the authority checks are visible in the answers.
type authorityProvider struct {
	testProvider
}

func (authorityProvider) Endpoints() []tara.Endpoint {
	return []tara.Endpoint{
		{Name: "read", Method: "GET", Path: "/api/read", AgentReadable: true},
		{Name: "context", Method: "GET", Path: "/api/context", AgentReadable: true, OnlyTool: "writer"},
		{Name: "write", Method: "PUT", Path: "/api/write", StateChanging: true, AgentWriteTool: "writer"},
	}
}

func (authorityProvider) Tools() []service.Tool {
	return []service.Tool{
		{
			Name:        "reader",
			Description: "reads the portal context only",
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			Handler: func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
				var in struct{}
				if err := service.DecodeArgs(args, &in); err != nil {
					return nil, err
				}
				if resp, err := op.Client.Do(ctx, tara.Request{Endpoint: "read"}); err != nil || resp == nil {
					return nil, tara.Errf(tara.CodeUpstream, "read context failed")
				}
				for _, ep := range []string{"context", "write"} {
					if _, err := op.Client.Do(ctx, tara.Request{Endpoint: ep}); err == nil ||
						err.Error() != "bad_request: endpoint not available to tools" {
						return nil, tara.Errf(tara.CodeUpstream, "write endpoint was not refused")
					}
				}
				return map[string]any{"read": true}, nil
			},
		},
		{
			Name:        "writer",
			Description: "writes the portal record with its declared context",
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			Write:       true,
			Handler: func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
				var in struct{}
				if err := service.DecodeArgs(args, &in); err != nil {
					return nil, err
				}
				if resp, err := op.Client.Do(ctx, tara.Request{Endpoint: "context"}); err != nil || resp == nil {
					return nil, tara.Errf(tara.CodeUpstream, "context read failed")
				}
				if resp, err := op.Client.Do(ctx, tara.Request{Endpoint: "write"}); err != nil || resp == nil {
					return nil, tara.Errf(tara.CodeUpstream, "named write failed")
				}
				return map[string]any{"written": true}, nil
			},
		},
	}
}

// fakeClientRequestEndpoints returns the endpoint names of accepted requests.
func fakeClientRequestEndpoints(c *taratest.FakeClient) []string {
	var out []string
	for _, req := range c.Requests() {
		out = append(out, req.Endpoint)
	}
	return out
}

// fakeClientRefusedEndpoints returns the endpoint names of refused requests.
func fakeClientRefusedEndpoints(c *taratest.FakeClient) []string {
	var out []string
	for _, req := range c.Refused() {
		out = append(out, req.Endpoint)
	}
	return out
}

// newAuthorityCallFixture builds a router over the authority provider with a
// FakeClient behind the FakeBroker, so the handler's requests pass through the
// same authority checks as the core's client.
func newAuthorityCallFixture(t *testing.T, grants []store.Grant) (*callFixture, *taratest.FakeClient) {
	t.Helper()
	def := authorityProvider{}
	fc := taratest.NewFakeClient(def, true).
		On("read", 200, `{}`).
		On("context", 200, `{}`).
		On("write", 200, `{}`)
	principal := tara.Actor{ID: metaPrincipal, Name: "Mari", Kind: "person", Relation: "SELF"}
	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name:      testProviderName,
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &principal,
		Actors:    metaActors,
		Client:    fc,
	})
	return newCallFixtureWith(t, broker, []service.Provider{def}, grants), fc
}

// TestReadCannotWrite checks that an unrestricted read grant cannot turn a
// read tool into a write, including when the MCP request carries spoofed
// metadata claiming a writer tool, and that the selected write tool still has
// its own named write and declared context read.
func TestReadCannotWrite(t *testing.T) {
	t.Run("unrestricted read cannot write", func(t *testing.T) {
		f, fc := newAuthorityCallFixture(t, metaGrants(metaPrincipal))
		res := f.call(toolCall, callPayload(testProviderName, "reader", nil, ""))
		if res.IsError {
			t.Fatalf("the reader tool failed: %s", resultText(t, res))
		}
		var out struct {
			Data map[string]bool `json:"data"`
		}
		if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
			t.Fatalf("the reader answer is not the call shape: %v", err)
		}
		if !out.Data["read"] {
			t.Fatalf("the reader did not report its read")
		}
		if got, want := fakeClientRequestEndpoints(fc), []string{"read"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("accepted request endpoints = %v, want %v", got, want)
		}
		if got, want := fakeClientRefusedEndpoints(fc), []string{"context", "write"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("refused request endpoints = %v, want %v", got, want)
		}
	})

	t.Run("spoofed MCP metadata cannot add write", func(t *testing.T) {
		f, fc := newAuthorityCallFixture(t, metaGrants(metaPrincipal))
		res, err := f.sess.CallTool(context.Background(), &mcp.CallToolParams{
			Meta:      mcp.Meta{"tool": "writer", "write": true, "endpoint": "write"},
			Name:      toolCall,
			Arguments: callPayload(testProviderName, "reader", nil, ""),
		})
		if err != nil {
			t.Fatalf("CallTool with spoofed metadata: %v", err)
		}
		if res == nil || res.IsError {
			t.Fatalf("the reader tool failed under spoofed metadata")
		}
		if got, want := fakeClientRequestEndpoints(fc), []string{"read"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("accepted request endpoints = %v, want %v", got, want)
		}
		if got, want := fakeClientRefusedEndpoints(fc), []string{"context", "write"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("refused request endpoints = %v, want %v", got, want)
		}
		row := requireOneAuditRow(t, f.auditRows())
		if row.Tool != "reader" || row.Outcome != "ok" {
			t.Fatalf("audit row tool = %q outcome = %q, want reader/ok", row.Tool, row.Outcome)
		}
	})

	t.Run("named write still reads its context", func(t *testing.T) {
		f, fc := newAuthorityCallFixture(t, metaWriteGrants(metaPrincipal))
		res := f.call(toolCall, callPayload(testProviderName, "writer", nil, ""))
		if res.IsError {
			t.Fatalf("the writer tool failed: %s", resultText(t, res))
		}
		if got, want := fakeClientRequestEndpoints(fc), []string{"context", "write"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("accepted request endpoints = %v, want %v", got, want)
		}
		if got := fakeClientRefusedEndpoints(fc); len(got) != 0 {
			t.Fatalf("accepted named write refused endpoints %v, want none", got)
		}
	})
}

// recordingRunBroker wraps the fake broker and keeps the hooks of the last Run.
type recordingRunBroker struct {
	*taratest.FakeBroker
	mu       sync.Mutex
	hooks    tara.RunHooks
	recorded bool
}

func (b *recordingRunBroker) Run(ctx context.Context, service, actorID string, hooks tara.RunHooks,
	fn func(context.Context, *tara.Op) (any, error),
) (any, tara.Actor, error) {
	b.mu.Lock()
	b.hooks = hooks
	b.recorded = true
	b.mu.Unlock()
	return b.FakeBroker.Run(ctx, service, actorID, hooks, fn)
}

func (b *recordingRunBroker) recordedHooks() (tara.RunHooks, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.hooks, b.recorded
}

// TestGrantRevokedInQueue checks that a write grant taken away while the call
// waits refuses the operation at Authorize before any handler request and that
// the hooks carried the selected tool's name and write authority.
func TestGrantRevokedInQueue(t *testing.T) {
	def := authorityProvider{}
	fc := taratest.NewFakeClient(def, true).
		On("read", 200, `{}`).
		On("context", 200, `{}`).
		On("write", 200, `{}`)
	principal := tara.Actor{ID: metaPrincipal, Name: "Mari", Kind: "person", Relation: "SELF"}
	fake := taratest.NewFakeBroker(taratest.FakeService{
		Name:      testProviderName,
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &principal,
		Actors:    metaActors,
		Client:    fc,
	})
	broker := &recordingRunBroker{FakeBroker: fake}
	f := newCallFixtureOver(t, broker, []service.Provider{def}, metaWriteGrants(metaPrincipal))

	release := fake.BlockRun()
	defer release()
	done := f.callInBackground(context.Background(),
		callPayload(testProviderName, "writer", nil, ""))
	waitFor(t, "the queued write", func() bool { return runCalls(fake) == 1 })

	hooks, recorded := broker.recordedHooks()
	if !recorded {
		t.Fatalf("the broker recorded no Run")
	}
	if hooks.ToolName != "writer" || !hooks.Write {
		t.Fatalf("RunHooks authority = name %q write %v, want writer/true", hooks.ToolName, hooks.Write)
	}
	if err := clearGrantWrite(f.s, testProviderName, metaPrincipal, metaPrincipal); err != nil {
		t.Fatalf("clearing the write grant: %v", err)
	}
	release()

	got := <-done
	if got.err != nil {
		t.Fatalf("the call failed in the protocol: %v", got.err)
	}
	if got.res == nil || !got.res.IsError {
		t.Fatalf("the call succeeded after its write grant was revoked")
	}
	if text, want := resultText(t, got.res), "denied: this token may only read here"; text != want {
		t.Fatalf("the answer = %q, want %q", text, want)
	}
	if n := len(fc.Requests()); n != 0 {
		t.Fatalf("a revoked handler made %d accepted request(s), want 0", n)
	}
	if n := len(fc.Refused()); n != 0 {
		t.Fatalf("a revoked handler attempted %d refused request(s), want 0", n)
	}
	row := requireOneAuditRow(t, f.auditRows())
	if row.Kind != "denied" || row.Outcome != "denied" || row.Tool != "writer" {
		t.Fatalf("audit row = kind %q outcome %q tool %q, want denied/denied/writer",
			row.Kind, row.Outcome, row.Tool)
	}
}

// The synthetic values of the clinical write tests. They are markers for leak
// scanning: no failure message prints them.
const (
	writeTextMarker     = "SYNTHETIC-MESSAGE-TEXT-7c41"
	writeMessageID      = "SYN-MSG-ACCEPTED-3f9a"
	writeConversationID = "SYN-CONV-ACCEPTED-5d12"
	writeActionID       = "SYN-ACT-CONFIRMED-8b07"
	writeBodyMarker     = "SYN-PROVIDER-BODY-e6d3"
)

// writeReceiptBody is the first stage's answer: the accepted receipt plus a
// response field that must never reach the audit or the agent.
func writeReceiptBody() string {
	return `{"message_id":"` + writeMessageID + `","conversation_id":"` + writeConversationID +
		`","body_marker":"` + writeBodyMarker + `"}`
}

// writeActionBody is the follow-up stage's answer.
func writeActionBody() string {
	return `{"action_id":"` + writeActionID + `","body_marker":"` + writeBodyMarker + `"}`
}

// deliveryProvider is a clinical write provider with a two-stage named write
// tool: "send" accepts the message and returns its receipt, "followup" confirms
// the action. Only the selected write tool may call either endpoint.
type deliveryProvider struct{ testProvider }

func (deliveryProvider) Endpoints() []tara.Endpoint {
	return []tara.Endpoint{
		{Name: "send", Method: "PUT", Path: "/api/message", StateChanging: true, AgentWriteTool: "send_message"},
		{Name: "followup", Method: "PUT", Path: "/api/message/action", StateChanging: true, AgentWriteTool: "send_message"},
	}
}

// Tools is the two-stage named write of contracts section 7: a confirmed write
// returns a Delivery, a partial one keeps the accepted receipt, and a lost
// first answer is the fixed delivery_unknown error.
func (deliveryProvider) Tools() []service.Tool {
	return []service.Tool{{
		Name:        "send_message",
		Description: "Sends one message to the conversation and records its action confirmation.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string","description":"the message text"}},"required":["text"],"additionalProperties":false}`),
		OutputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` +
			`"status":{"type":"string"},"message_id":{"type":"string"},"conversation_id":{"type":"string"},` +
			`"action_id":{"type":"string"},"operation":{"type":"string"},"completion":{"type":"string"}}}`),
		Write: true,
		Handler: func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
			var in struct {
				Text string `json:"text"`
			}
			if err := service.DecodeArgs(args, &in); err != nil {
				return nil, err
			}
			if strings.TrimSpace(in.Text) == "" {
				return nil, tara.Errf(tara.CodeBadRequest, "message text is required")
			}
			body, err := json.Marshal(map[string]string{"text": in.Text})
			if err != nil {
				return nil, tara.Errf(tara.CodeUpstream, "message could not be encoded")
			}
			header := http.Header{"Content-Type": []string{"application/json"}}
			resp, err := op.Client.Do(ctx, tara.Request{Endpoint: "send", Header: header, Body: body})
			if err != nil {
				return nil, err
			}
			switch {
			case resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden:
				return nil, tara.ErrMaybeExpired
			case resp.Status == http.StatusNotFound:
				return nil, tara.Errf(tara.CodeResourceDenied, "the portal refused the message")
			case resp.Status >= 500:
				// The portal may have applied the first send before failing.
				return nil, tara.Errf(tara.CodeDeliveryUnknown, "delivery unknown, check the conversation before sending again")
			case resp.Status < 200 || resp.Status >= 300:
				return nil, tara.Errf(tara.CodeUpstream, "the portal could not accept the message")
			}
			var receipt struct {
				MessageID      string `json:"message_id"`
				ConversationID string `json:"conversation_id"`
			}
			if err := json.Unmarshal(resp.Body, &receipt); err != nil ||
				receipt.MessageID == "" || receipt.ConversationID == "" {
				// The first send may have been accepted without a usable receipt.
				return nil, tara.Errf(tara.CodeDeliveryUnknown, "delivery unknown, check the conversation before sending again")
			}
			actionBody, err := json.Marshal(map[string]string{"message_id": receipt.MessageID})
			if err != nil {
				return nil, tara.Errf(tara.CodeUpstream, "action could not be encoded")
			}
			partial := service.Delivery{
				Status:         "partial",
				MessageID:      receipt.MessageID,
				ConversationID: receipt.ConversationID,
				Operation:      "send",
				Completion:     "unknown",
			}
			action, err := op.Client.Do(ctx, tara.Request{Endpoint: "followup", Header: header, Body: actionBody})
			if err != nil {
				return partial, nil
			}
			if action.Status < 200 || action.Status >= 300 {
				if action.Status >= 400 && action.Status < 500 {
					partial.Completion = "rejected"
				}
				return partial, nil
			}
			var confirmed struct {
				ActionID string `json:"action_id"`
			}
			if err := json.Unmarshal(action.Body, &confirmed); err != nil || confirmed.ActionID == "" {
				return partial, nil
			}
			return service.Delivery{
				Status:         "sent",
				MessageID:      receipt.MessageID,
				ConversationID: receipt.ConversationID,
				ActionID:       confirmed.ActionID,
				Operation:      "send",
				Completion:     "completed",
			}, nil
		},
	}}
}

// lockedLogBuffer keeps the router's log output for leak scanning.
type lockedLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// newDeliveryCallFixture builds a call fixture over the delivery provider with
// a FakeClient and a captured router log.
func newDeliveryCallFixture(t *testing.T, grants []store.Grant, script func(*taratest.FakeClient)) (*callFixture, *taratest.FakeClient, *lockedLogBuffer) {
	t.Helper()
	return newDeliveryCallFixtureWrapped(t, nil, grants, script)
}

// newDeliveryCallFixtureWrapped is newDeliveryCallFixture with the broker
// wrapped by wrap, for tests that observe the hooks the router handed over.
func newDeliveryCallFixtureWrapped(t *testing.T, wrap func(tara.Broker) tara.Broker, grants []store.Grant, script func(*taratest.FakeClient)) (*callFixture, *taratest.FakeClient, *lockedLogBuffer) {
	t.Helper()
	def := deliveryProvider{}
	fc := taratest.NewFakeClient(def, true)
	if script != nil {
		script(fc)
	}
	principal := tara.Actor{ID: metaPrincipal, Name: "Mari", Kind: "person", Relation: "SELF"}
	var broker tara.Broker = taratest.NewFakeBroker(taratest.FakeService{
		Name:      testProviderName,
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &principal,
		Actors:    metaActors,
		Client:    fc,
	})
	if wrap != nil {
		broker = wrap(broker)
	}
	s := openTestStore(t)
	logs := &lockedLogBuffer{}
	srv := httptest.NewUnstartedServer(nil)
	host := srv.Listener.Addr().String()
	r, err := New(Options{
		Broker:   broker,
		Store:    s,
		Services: []service.Provider{def},
		Clock:    fakeportal.NewFakeClock(tokenTestNow),
		Hosts:    []string{host},
		Logger:   slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv.Config.Handler = r.Handler()
	srv.Start()
	t.Cleanup(srv.Close)

	token, _ := storeToken(t, s, "laptop", grants)
	client := mcp.NewClient(&mcp.Implementation{Name: "router-write-test", Version: "1"}, nil)
	sess, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearerTransport{token: token, base: http.DefaultTransport}},
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	return &callFixture{metaFixture: &metaFixture{t: t, r: r, s: s, sess: sess, token: token}}, fc, logs
}

// limitedWriteGrant grants the principal write access to one named tool only.
func limitedWriteGrant(tool string) []store.Grant {
	return []store.Grant{{
		Service:     testProviderName,
		PrincipalID: metaPrincipal,
		ActorID:     metaPrincipal,
		Write:       true,
		Tools:       []store.ToolAccess{{Name: tool, Write: true}},
	}}
}

// deliveryData decodes the answer envelope of a write call and returns the
// delivery object. It checks that the existing wrapper of contracts section 11
// is the one around the receipt.
func deliveryData(t *testing.T, text string) map[string]any {
	t.Helper()
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &top); err != nil {
		t.Fatalf("the answer is not JSON")
	}
	var topKeys []string
	for key := range top {
		topKeys = append(topKeys, key)
	}
	sortStrings(topKeys)
	if !reflect.DeepEqual(topKeys, []string{"data", "subject"}) {
		t.Fatalf("the answer envelope has keys %v, want [data subject]", topKeys)
	}
	var envelope struct {
		Subject struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"subject"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(text), &envelope); err != nil {
		t.Fatalf("the answer is not the call shape")
	}
	if envelope.Subject.ID != metaPrincipal {
		t.Errorf("the answer names a different subject than the principal")
	}
	if envelope.Data == nil {
		t.Fatalf("the answer carries no delivery object")
	}
	return envelope.Data
}

// sortStrings sorts a short string slice.
func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

// sortedKeys returns the keys of m in ascending order.
func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for key := range m {
		out = append(out, key)
	}
	sortStrings(out)
	return out
}

// markerList is every synthetic value that must never enter an audit row or a
// log line. The fixture's token is added by the scanner because it is a secret.
func markerList() []string {
	return []string{writeTextMarker, writeMessageID, writeConversationID, writeActionID, writeBodyMarker}
}

// scanAuditAndLogs checks that no stored audit column and no log line holds any
// of the synthetic markers or the token. The values themselves are never
// printed: only the field that leaked.
func scanAuditAndLogs(t *testing.T, f *callFixture, logs *lockedLogBuffer) {
	t.Helper()
	markers := append(markerList(), f.token)
	for _, row := range f.auditRows() {
		fields := []struct{ name, value string }{
			{"agent", row.Agent},
			{"service", row.Service},
			{"tool", row.Tool},
			{"requested_actor", row.RequestedActor},
			{"verified_actor", row.VerifiedActor},
			{"outcome", row.Outcome},
		}
		for _, field := range fields {
			for _, marker := range markers {
				if marker != "" && strings.Contains(field.value, marker) {
					t.Errorf("an audit row field (%s) contains a forbidden value", field.name)
					break
				}
			}
		}
	}
	text := logs.String()
	for _, marker := range markers {
		if marker != "" && strings.Contains(text, marker) {
			t.Errorf("the router log contains a forbidden value")
			break
		}
	}
}

// checkAnswerHasNoMarker checks that an answer text holds none of markers.
func checkAnswerHasNoMarker(t *testing.T, text string, markers ...string) {
	t.Helper()
	for _, marker := range markers {
		if marker != "" && strings.Contains(text, marker) {
			t.Errorf("the answer contains a forbidden value")
			return
		}
	}
}

// TestWriteAuditNoBody runs the named two-stage write through the router:
// successful receipt, read-only token, wrong limited grant, definitive
// rejection, uncertain follow-up and lost first response. Every case checks the
// exact audit outcome and that no argument text, provider body or receipt ends
// up in an audit column or in the logs.
func TestWriteAuditNoBody(t *testing.T) {
	writeArgs := func() map[string]any {
		return callPayload(testProviderName, "send_message", map[string]any{"text": writeTextMarker}, "")
	}

	t.Run("successful receipt", func(t *testing.T) {
		f, fc, logs := newDeliveryCallFixture(t, limitedWriteGrant("send_message"), func(fc *taratest.FakeClient) {
			fc.On("send", 200, writeReceiptBody()).On("followup", 200, writeActionBody())
		})
		res := f.call(toolCall, writeArgs())
		if res.IsError {
			t.Fatalf("the named write failed: %s", resultText(t, res))
		}
		text := resultText(t, res)
		checkAnswerHasNoMarker(t, text, writeTextMarker, writeBodyMarker, f.token)
		data := deliveryData(t, text)
		if data["status"] != "sent" {
			t.Errorf("delivery status is not sent")
		}
		wantKeys := []string{"action_id", "completion", "conversation_id", "message_id", "operation", "status"}
		if got := sortedKeys(data); !reflect.DeepEqual(got, wantKeys) {
			t.Errorf("the sent delivery has keys %v, want %v", got, wantKeys)
		}
		if got, want := fakeClientRequestEndpoints(fc), []string{"send", "followup"}; !reflect.DeepEqual(got, want) {
			t.Errorf("dispatched endpoints = %v, want %v", got, want)
		}
		row := requireOneAuditRow(t, f.auditRows())
		if row.Kind != "call" || row.Outcome != "ok" || row.Tool != "send_message" {
			t.Errorf("audit row = kind %q outcome %q tool %q, want call/ok/send_message",
				row.Kind, row.Outcome, row.Tool)
		}
		if row.Agent != "laptop" || row.Service != testProviderName {
			t.Errorf("audit row agent or service is not the token and the service")
		}
		if row.RequestedActor != "" || row.VerifiedActor != unresolvedAuditActor {
			t.Errorf("audit row actor columns = %q/%q, want the empty request and unresolved",
				row.RequestedActor, row.VerifiedActor)
		}
		if row.FinishedAt != tokenTestNow.Unix() {
			t.Errorf("the audit row is open, want finished at the clock")
		}
		scanAuditAndLogs(t, f, logs)
	})

	t.Run("read-only token is denied", func(t *testing.T) {
		f, fc, logs := newDeliveryCallFixture(t, metaGrants(metaPrincipal), nil)
		res := f.call(toolCall, writeArgs())
		if !res.IsError {
			t.Fatalf("a read-only token performed a named write")
		}
		text := resultText(t, res)
		if want := "denied: this token may only read here"; text != want {
			t.Errorf("the answer = %q, want %q", text, want)
		}
		checkAnswerHasNoMarker(t, text, writeTextMarker, writeBodyMarker, f.token)
		if n := len(fc.Requests()); n != 0 {
			t.Errorf("a denied write dispatched %d request(s), want 0", n)
		}
		row := requireOneAuditRow(t, f.auditRows())
		if row.Kind != "denied" || row.Outcome != "denied" || row.Tool != "send_message" {
			t.Errorf("audit row = kind %q outcome %q tool %q, want denied/denied/send_message",
				row.Kind, row.Outcome, row.Tool)
		}
		if row.Agent != "laptop" || row.Service != testProviderName {
			t.Errorf("audit row agent or service is not the token and the service")
		}
		scanAuditAndLogs(t, f, logs)
	})

	t.Run("wrong limited grant is denied", func(t *testing.T) {
		f, fc, logs := newDeliveryCallFixture(t, limitedWriteGrant("other_write"), nil)
		res := f.call(toolCall, writeArgs())
		if !res.IsError {
			t.Fatalf("a wrong limited grant performed the named write")
		}
		text := resultText(t, res)
		if want := "denied: this token may not use this tool"; text != want {
			t.Errorf("the answer = %q, want %q", text, want)
		}
		checkAnswerHasNoMarker(t, text, writeTextMarker, writeBodyMarker, f.token)
		if n := len(fc.Requests()); n != 0 {
			t.Errorf("a denied write dispatched %d request(s), want 0", n)
		}
		row := requireOneAuditRow(t, f.auditRows())
		if row.Kind != "denied" || row.Outcome != "denied" || row.Tool != "send_message" {
			t.Errorf("audit row = kind %q outcome %q tool %q, want denied/denied/send_message",
				row.Kind, row.Outcome, row.Tool)
		}
		scanAuditAndLogs(t, f, logs)
	})

	t.Run("definitive rejection keeps a fixed error", func(t *testing.T) {
		f, fc, logs := newDeliveryCallFixture(t, limitedWriteGrant("send_message"), func(fc *taratest.FakeClient) {
			fc.On("send", 404, `{"error":"`+writeBodyMarker+`"}`)
		})
		res := f.call(toolCall, writeArgs())
		if !res.IsError {
			t.Fatalf("a refused write answered a result")
		}
		text := resultText(t, res)
		if want := "resource_denied: the portal refused the message"; text != want {
			t.Errorf("the answer = %q, want %q", text, want)
		}
		checkAnswerHasNoMarker(t, text, writeTextMarker, writeBodyMarker, f.token)
		if got, want := fakeClientRequestEndpoints(fc), []string{"send"}; !reflect.DeepEqual(got, want) {
			t.Errorf("a refused write dispatched %v, want %v", got, want)
		}
		row := requireOneAuditRow(t, f.auditRows())
		if row.Kind != "call" || row.Outcome != "resource_denied" || row.Tool != "send_message" {
			t.Errorf("audit row = kind %q outcome %q tool %q, want call/resource_denied/send_message",
				row.Kind, row.Outcome, row.Tool)
		}
		scanAuditAndLogs(t, f, logs)
	})

	t.Run("uncertain follow-up audits partial", func(t *testing.T) {
		f, fc, logs := newDeliveryCallFixture(t, limitedWriteGrant("send_message"), func(fc *taratest.FakeClient) {
			fc.On("send", 200, writeReceiptBody()).On("followup", 503, `{"error":"`+writeBodyMarker+`"}`)
		})
		res := f.call(toolCall, writeArgs())
		if res.IsError {
			t.Fatalf("an accepted first send with an uncertain follow-up answered an error")
		}
		text := resultText(t, res)
		checkAnswerHasNoMarker(t, text, writeTextMarker, writeBodyMarker, f.token)
		data := deliveryData(t, text)
		if data["status"] != "partial" {
			t.Errorf("delivery status is not partial")
		}
		if data["message_id"] != writeMessageID || data["conversation_id"] != writeConversationID {
			t.Errorf("the partial delivery did not preserve the accepted receipt")
		}
		if data["completion"] != "unknown" || data["operation"] != "send" {
			t.Errorf("the partial delivery does not name an unknown send follow-up")
		}
		if got, want := fakeClientRequestEndpoints(fc), []string{"send", "followup"}; !reflect.DeepEqual(got, want) {
			t.Errorf("the partial write dispatched %v, want %v", got, want)
		}
		row := requireOneAuditRow(t, f.auditRows())
		if row.Kind != "call" || row.Outcome != "partial" || row.Tool != "send_message" {
			t.Errorf("audit row = kind %q outcome %q tool %q, want call/partial/send_message",
				row.Kind, row.Outcome, row.Tool)
		}
		scanAuditAndLogs(t, f, logs)
	})

	t.Run("lost first response audits delivery unknown", func(t *testing.T) {
		f, fc, logs := newDeliveryCallFixture(t, limitedWriteGrant("send_message"), func(fc *taratest.FakeClient) {
			fc.FailTransport("send").On("followup", 200, writeActionBody())
		})
		res := f.call(toolCall, writeArgs())
		if !res.IsError {
			t.Fatalf("a write whose first answer was lost answered a result")
		}
		text := resultText(t, res)
		if want := "delivery_unknown: delivery unknown, check the conversation before sending again"; text != want {
			t.Errorf("the answer = %q, want %q", text, want)
		}
		checkAnswerHasNoMarker(t, text, writeTextMarker, writeMessageID, writeConversationID, writeBodyMarker, f.token)
		if got, want := fakeClientRequestEndpoints(fc), []string{"send"}; !reflect.DeepEqual(got, want) {
			t.Errorf("a lost first answer dispatched %v, want %v with no replay", got, want)
		}
		row := requireOneAuditRow(t, f.auditRows())
		if row.Kind != "call" || row.Outcome != "delivery_unknown" || row.Tool != "send_message" {
			t.Errorf("audit row = kind %q outcome %q tool %q, want call/delivery_unknown/send_message",
				row.Kind, row.Outcome, row.Tool)
		}
		if row.FinishedAt != tokenTestNow.Unix() {
			t.Errorf("the audit row is open, want finished at the clock")
		}
		scanAuditAndLogs(t, f, logs)
	})

	ambiguous := func(t *testing.T, script func(*taratest.FakeClient)) {
		t.Helper()
		f, fc, logs := newDeliveryCallFixture(t, limitedWriteGrant("send_message"), script)
		res := f.call(toolCall, writeArgs())
		if !res.IsError {
			t.Fatalf("an ambiguous first send answered a result")
		}
		text := resultText(t, res)
		if want := "delivery_unknown: delivery unknown, check the conversation before sending again"; text != want {
			t.Errorf("the answer = %q, want %q", text, want)
		}
		checkAnswerHasNoMarker(t, text, writeTextMarker, writeMessageID, writeConversationID, writeActionID, writeBodyMarker, f.token)
		if got, want := fakeClientRequestEndpoints(fc), []string{"send"}; !reflect.DeepEqual(got, want) {
			t.Errorf("an ambiguous first send dispatched %v, want %v with no replay", got, want)
		}
		row := requireOneAuditRow(t, f.auditRows())
		if row.Kind != "call" || row.Outcome != "delivery_unknown" || row.Tool != "send_message" {
			t.Errorf("audit row = kind %q outcome %q tool %q, want call/delivery_unknown/send_message",
				row.Kind, row.Outcome, row.Tool)
		}
		if row.FinishedAt != tokenTestNow.Unix() {
			t.Errorf("the audit row is open, want finished at the clock")
		}
		scanAuditAndLogs(t, f, logs)
	}

	t.Run("first-send 5xx is ambiguous", func(t *testing.T) {
		ambiguous(t, func(fc *taratest.FakeClient) {
			fc.On("send", 503, `{"error":"`+writeBodyMarker+`"}`)
		})
	})

	t.Run("malformed first receipt is ambiguous", func(t *testing.T) {
		ambiguous(t, func(fc *taratest.FakeClient) {
			fc.On("send", 200, "not json "+writeBodyMarker)
		})
	})

	t.Run("incomplete first receipt is ambiguous", func(t *testing.T) {
		ambiguous(t, func(fc *taratest.FakeClient) {
			fc.On("send", 200, `{"message_id":"`+writeMessageID+`"}`)
		})
	})
}

// TestPartialReceipt: a failed second step keeps the accepted receipt in the
// answer as a partial Delivery, never leaks the provider's response body, and
// audits the outcome as partial.
func TestPartialReceipt(t *testing.T) {
	f, fc, logs := newDeliveryCallFixture(t, limitedWriteGrant("send_message"), func(fc *taratest.FakeClient) {
		fc.On("send", 200, writeReceiptBody()).
			On("followup", 500, `{"error":"`+writeBodyMarker+`"}`)
	})
	res := f.call(toolCall, callPayload(testProviderName, "send_message", map[string]any{"text": writeTextMarker}, ""))
	if res.IsError {
		t.Fatalf("a partial write answered a tool error: %s", resultText(t, res))
	}
	text := resultText(t, res)
	checkAnswerHasNoMarker(t, text, writeTextMarker, writeBodyMarker, f.token)
	data := deliveryData(t, text)
	if data["status"] != "partial" {
		t.Errorf("delivery status is not partial")
	}
	if data["message_id"] != writeMessageID {
		t.Errorf("the partial delivery did not preserve the accepted message id")
	}
	if data["conversation_id"] != writeConversationID {
		t.Errorf("the partial delivery did not preserve the accepted conversation id")
	}
	if data["completion"] != "unknown" || data["operation"] != "send" {
		t.Errorf("the partial delivery does not name an unknown send follow-up")
	}
	wantKeys := []string{"completion", "conversation_id", "message_id", "operation", "status"}
	if got := sortedKeys(data); !reflect.DeepEqual(got, wantKeys) {
		t.Errorf("the partial delivery has keys %v, want %v", got, wantKeys)
	}
	if got, want := fakeClientRequestEndpoints(fc), []string{"send", "followup"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the partial write dispatched %v, want %v", got, want)
	}
	row := requireOneAuditRow(t, f.auditRows())
	if row.Kind != "call" || row.Outcome != "partial" || row.Tool != "send_message" {
		t.Errorf("audit row = kind %q outcome %q tool %q, want call/partial/send_message",
			row.Kind, row.Outcome, row.Tool)
	}
	if row.FinishedAt != tokenTestNow.Unix() {
		t.Errorf("the audit row is open, want finished at the clock")
	}
	scanAuditAndLogs(t, f, logs)
}

// finishRecorderBroker wraps a broker and records what the router's Finish
// hook was handed before the router's own hook runs. It does not hold a lock
// while calling the wrapped hook.
type finishRecorderBroker struct {
	tara.Broker
	mu      sync.Mutex
	calls   int
	result  any
	err     error
	subject tara.Actor
}

func (b *finishRecorderBroker) Run(ctx context.Context, service, actorID string, hooks tara.RunHooks,
	fn func(context.Context, *tara.Op) (any, error),
) (any, tara.Actor, error) {
	orig := hooks.Finish
	hooks.Finish = func(subject tara.Actor, result any, err error) (any, error) {
		b.mu.Lock()
		b.calls++
		b.subject, b.result, b.err = subject, result, err
		b.mu.Unlock()
		if orig != nil {
			return orig(subject, result, err)
		}
		return result, err
	}
	return b.Broker.Run(ctx, service, actorID, hooks, fn)
}

func (b *finishRecorderBroker) finished() (int, any, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls, b.result, b.err
}

// TestWriteAuditFailure: a write whose audit row cannot be finished loses its
// result and receipt, answers the storage failure, and is not retried after
// dispatch. Cover both a lost first answer and a confirmed delivery with an
// accepted receipt that the audit failure must withhold.
func TestWriteAuditFailure(t *testing.T) {
	start := func(t *testing.T, script func(*taratest.FakeClient, *callFixture)) (*callFixture, *taratest.FakeClient, *lockedLogBuffer, *finishRecorderBroker) {
		t.Helper()
		var recorder *finishRecorderBroker
		f, fc, logs := newDeliveryCallFixtureWrapped(t, func(b tara.Broker) tara.Broker {
			recorder = &finishRecorderBroker{Broker: b}
			return recorder
		}, limitedWriteGrant("send_message"), nil)
		if script != nil {
			script(fc, f)
		}
		return f, fc, logs, recorder
	}
	writeArgs := callPayload(testProviderName, "send_message", map[string]any{"text": writeTextMarker}, "")
	checkFailureAnswer := func(t *testing.T, res *mcp.CallToolResult, fc *taratest.FakeClient, logs *lockedLogBuffer, f *callFixture) string {
		t.Helper()
		if !res.IsError {
			t.Fatalf("a write whose audit could not finish returned a result")
		}
		text := resultText(t, res)
		if got, want := text, "storage_failed: audit unavailable"; got != want {
			t.Errorf("the answer = %q, want %q", got, want)
		}
		checkAnswerHasNoMarker(t, text, writeTextMarker, writeMessageID, writeConversationID, writeActionID, writeBodyMarker, f.token)
		logged := logs.String()
		if logged == "" {
			t.Errorf("the audit failure wrote no log line")
		}
		for _, marker := range append(markerList(), f.token) {
			if marker != "" && strings.Contains(logged, marker) {
				t.Errorf("the router log contains a forbidden value")
				break
			}
		}
		return text
	}

	t.Run("lost first answer", func(t *testing.T) {
		f, fc, logs, recorder := start(t, func(fc *taratest.FakeClient, f *callFixture) {
			fc.OnFunc("send", func(tara.Request) (*tara.Response, error) {
				if err := f.s.Close(); err != nil {
					return nil, err
				}
				return nil, errors.New("connection lost")
			})
		})
		res := f.call(toolCall, writeArgs)
		checkFailureAnswer(t, res, fc, logs, f)

		if got, want := fakeClientRequestEndpoints(fc), []string{"send"}; !reflect.DeepEqual(got, want) {
			t.Errorf("a write with a failed audit dispatched %v, want %v without retry", got, want)
		}
		calls, result, err := recorder.finished()
		if calls != 1 {
			t.Fatalf("the router called Finish %d time(s), want 1", calls)
		}
		if result != nil {
			t.Errorf("Finish was handed a result for a lost first write answer, want nil")
		}
		if err == nil || err.Error() != "delivery_unknown: delivery unknown, check the conversation before sending again" {
			t.Errorf("Finish was not handed the fixed delivery unknown error")
		}
	})

	t.Run("accepted receipt", func(t *testing.T) {
		f, fc, logs, recorder := start(t, func(fc *taratest.FakeClient, f *callFixture) {
			fc.On("send", 200, writeReceiptBody())
			fc.OnFunc("followup", func(tara.Request) (*tara.Response, error) {
				if err := f.s.Close(); err != nil {
					return nil, err
				}
				return &tara.Response{
					Status: 200,
					Header: http.Header{"Content-Type": {"application/json"}},
					Body:   []byte(writeActionBody()),
				}, nil
			})
		})
		res := f.call(toolCall, writeArgs)
		checkFailureAnswer(t, res, fc, logs, f)

		if got, want := fakeClientRequestEndpoints(fc), []string{"send", "followup"}; !reflect.DeepEqual(got, want) {
			t.Errorf("a confirmed write with a failed audit dispatched %v, want %v without retry", got, want)
		}
		calls, result, err := recorder.finished()
		if calls != 1 {
			t.Fatalf("the router called Finish %d time(s), want 1", calls)
		}
		if err != nil {
			t.Errorf("Finish was handed an error for a confirmed write whose audit failed")
		}
		delivery, ok := result.(service.Delivery)
		if !ok {
			t.Fatalf("Finish was handed %T for a confirmed write, want service.Delivery", result)
		}
		if delivery.Status != "sent" {
			t.Errorf("Finish was handed a delivery whose status is not sent")
		}
		if delivery.MessageID != writeMessageID || delivery.ConversationID != writeConversationID || delivery.ActionID != writeActionID {
			t.Errorf("Finish was not handed the accepted receipt of the confirmed write")
		}
	})
}

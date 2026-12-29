package router

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

const navReadTool = "navigation"

type navConfirmProvider struct {
	*confirmProvider
}

func (p *navConfirmProvider) Endpoints() []tara.Endpoint {
	return append(p.confirmProvider.Endpoints(), tara.Endpoint{
		Name:          "navigate",
		Method:        "POST",
		Path:          "/pages/main.jsf",
		AgentReadable: true,
	})
}

func (p *navConfirmProvider) Tools() []service.Tool {
	return append(p.confirmProvider.Tools(), service.Tool{
		Name:         navReadTool,
		Description:  "reads through a navigation POST",
		InputSchema:  json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		OutputSchema: json.RawMessage(`{"type":"object"}`),
		Handler:      p.navigation,
	})
}

func (p *navConfirmProvider) navigation(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	if _, err := op.Client.Do(ctx, tara.Request{
		Endpoint: "send",
		Header:   http.Header{"Content-Type": []string{"application/json"}},
		Body:     []byte(`{}`),
	}); err == nil {
		return nil, tara.Errf(tara.CodeUpstream, "a navigation read obtained write authority")
	} else if err.Error() != "bad_request: endpoint not available to tools" {
		return nil, err
	}
	resp, err := op.Client.Do(ctx, tara.Request{
		Endpoint: "navigate",
		Header: http.Header{
			"Content-Type":     []string{"application/x-www-form-urlencoded"},
			"X-Requested-With": []string{"XMLHttpRequest"},
		},
		Body: []byte("a=b"),
	})
	if err != nil {
		return nil, err
	}
	if resp == nil || resp.Status != http.StatusOK {
		return nil, tara.Errf(tara.CodeUpstream, "navigation read failed")
	}
	return map[string]any{"kind": "navigation_read"}, nil
}

// TestNavigationReadCannotSpendConfirmation proves the navigation POST stays
// a read under the confirmed-write rules: it grants no write authority and
// leaves an issued confirmation usable exactly once.
func TestNavigationReadCannotSpendConfirmation(t *testing.T) {
	provider := &navConfirmProvider{confirmProvider: &confirmProvider{account: confirmAccountA}}
	var sendHits atomic.Int64
	fc := taratest.NewFakeClient(provider, true)
	fc.OnFunc("state", func(tara.Request) (*tara.Response, error) {
		body, err := json.Marshal(map[string]string{"account": provider.getAccount()})
		if err != nil {
			return nil, tara.Errf(tara.CodeUpstream, "unreadable answer")
		}
		return &tara.Response{Status: http.StatusOK, Body: body}, nil
	}).OnFunc("send", func(tara.Request) (*tara.Response, error) {
		sendHits.Add(1)
		return &tara.Response{Status: http.StatusOK, Body: []byte(`{"status":"sent"}`)}, nil
	}).OnFunc("send2", func(tara.Request) (*tara.Response, error) {
		sendHits.Add(1)
		return &tara.Response{Status: http.StatusOK, Body: []byte(`{"status":"sent"}`)}, nil
	}).On("navigate", http.StatusOK, `<partial-response><redirect url="/pages/main.jsf"/></partial-response>`)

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
	srv := httptest.NewUnstartedServer(nil)
	host := srv.Listener.Addr().String()
	r, err := New(Options{
		Broker:   broker,
		Store:    s,
		Services: []service.Provider{provider},
		Clock:    clock,
		Hosts:    []string{host},
		Logger:   slog.New(slog.NewTextHandler(&lockedLogBuffer{}, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv.Config.Handler = r.Handler()
	srv.Start()
	t.Cleanup(srv.Close)

	token, _ := storeToken(t, s, "laptop", metaWriteGrants(metaPrincipal))
	sess := connectMCP(t, srv, token)
	call := func(tool string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      toolCall,
			Arguments: callPayload(testProviderName, tool, args, ""),
		})
		if err != nil {
			t.Fatalf("CallTool %s: %v", tool, err)
		}
		if res == nil {
			t.Fatalf("CallTool %s returned no result", tool)
		}
		return res
	}

	preview := call(confirmTool, map[string]any{"target": "target-a", "amount": 10})
	if preview.IsError {
		t.Fatalf("preview answered an error: %s", resultText(t, preview))
	}
	var answer struct {
		Data struct {
			ConfirmationID string `json:"confirmation_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(resultText(t, preview)), &answer); err != nil {
		t.Fatalf("preview answer is not JSON: %v", err)
	}
	id := answer.Data.ConfirmationID
	if id == "" {
		t.Fatal("preview issued no confirmation id")
	}

	nav := call(navReadTool, map[string]any{})
	if nav.IsError {
		t.Fatalf("navigation read answered an error: %s", resultText(t, nav))
	}
	if got := sendHits.Load(); got != 0 {
		t.Fatalf("navigation read dispatched %d mutation(s), want 0", got)
	}
	r.confirmMu.Lock()
	pending := len(r.confirmations)
	r.confirmMu.Unlock()
	if pending != 1 {
		t.Fatalf("pending confirmations after navigation read = %d, want 1", pending)
	}

	confirmed := call(confirmTool, map[string]any{
		"target": "target-a", "amount": 10, "confirm": true, "confirmation_id": id,
	})
	if confirmed.IsError {
		t.Fatalf("original confirmation failed after the navigation read: %s", resultText(t, confirmed))
	}
	if got := sendHits.Load(); got != 1 {
		t.Fatalf("confirmation dispatched %d mutation(s), want exactly 1", got)
	}

	replay := call(confirmTool, map[string]any{
		"target": "target-a", "amount": 10, "confirm": true, "confirmation_id": id,
	})
	if !replay.IsError {
		t.Fatal("replayed confirmation succeeded")
	}
	if got := sendHits.Load(); got != 1 {
		t.Fatalf("replayed confirmation dispatched a mutation (total %d)", got)
	}
}

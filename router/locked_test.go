package router

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/services/health"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// TestMCPLockedAnswer: while the data key is closed, MCP answers that would
// need a secret say the broker is locked, while list_services keeps working.
// There is no unlock tool.
func TestMCPLockedAnswer(t *testing.T) {
	s := openTestStore(t)
	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name:      testProviderName,
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &tara.Actor{ID: metaPrincipal, Name: "Mari", Kind: "person", Relation: "SELF"},
		Actors:    metaActors,
	})
	locked := true
	srv := httptest.NewUnstartedServer(nil)
	host := srv.Listener.Addr().String()
	r, err := New(Options{
		Broker:   broker,
		Store:    s,
		Services: []service.Provider{testProvider{}},
		Clock:    fakeportal.NewFakeClock(tokenTestNow),
		Hosts:    []string{host},
		Locked:   func() bool { return locked },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv.Config.Handler = r.Handler()
	srv.Start()
	t.Cleanup(srv.Close)

	token, _ := storeToken(t, s, "laptop", metaGrants(metaPrincipal))
	sess := connectMCP(t, srv, token)

	for _, tool := range listedToolNames(t, sess) {
		if tool == "unlock" {
			t.Fatal("the MCP surface has an unlock tool")
		}
	}

	list, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: toolListServices})
	if err != nil || list.IsError {
		t.Fatalf("list_services while locked failed: %v", err)
	}

	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: toolCall,
		Arguments: map[string]any{
			"service": testProviderName,
			"tool":    "echo",
			"args":    map[string]any{"text": "hello"},
		},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Fatal("call while locked succeeded, want a locked error")
	}
	if text := resultText(t, res); !strings.Contains(text, store.LockedMessage) {
		t.Fatalf("locked call answer = %q, want the fixed locked message", text)
	}
	if text := resultText(t, res); !strings.HasPrefix(text, string(tara.CodeNotConnected)+":") {
		t.Fatalf("locked call answer = %q, want the not_connected code", text)
	}

	// Once the lock opens, the same call runs.
	locked = false
	res, err = sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: toolCall,
		Arguments: map[string]any{
			"service": testProviderName,
			"tool":    "echo",
			"args":    map[string]any{"text": "hello"},
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("call after unlock failed: %v", err)
	}
}

// TestLockedStoredCareStillWorks: the stored care_team read uses only local
// evidence and still works while the key is locked, while a portal tool call
// remains refused with the locked answer.
func TestLockedStoredCareStillWorks(t *testing.T) {
	s := openTestStore(t)
	at := tokenTestNow.Unix() - 3600
	seedCareService(t, s, "health", careParentCode, careChildCode)
	recordCareForTest(t, s, careParentCode, "GP-P", "GP Parent", "List", "00000001", "Clinic",
		"PC", "Platform", "clinic.example", at)
	broker := newCareTeamBroker(tara.StateConnected)
	locked := true
	srv := httptest.NewUnstartedServer(nil)
	host := srv.Listener.Addr().String()
	r, err := New(Options{
		Broker:   broker,
		Store:    s,
		Services: []service.Provider{health.New(health.Options{})},
		Clock:    fakeportal.NewFakeClock(tokenTestNow),
		Hosts:    []string{host},
		Locked:   func() bool { return locked },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv.Config.Handler = r.Handler()
	srv.Start()
	t.Cleanup(srv.Close)

	token, _ := storeToken(t, s, "care-reader", []store.Grant{{
		Service: "health", PrincipalID: careParentCode, ActorID: careParentCode,
	}})
	sess := connectMCP(t, srv, token)

	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: toolCall,
		Arguments: map[string]any{
			"service": "health",
			"tool":    "care_team",
		},
	})
	if err != nil {
		t.Fatalf("stored care_team call: %v", err)
	}
	if res.IsError {
		t.Fatalf("stored care_team while locked failed: %s", resultText(t, res))
	}
	subjectID, _, data := decodeCareAnswer(t, res)
	if subjectID != careParentCode {
		t.Fatalf("stored care_team subject is not the principal")
	}
	if data.Current == nil || data.Current.GP.Code != "GP-P" {
		t.Fatal("stored care_team did not return the recorded care record")
	}

	res, err = sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: toolCall,
		Arguments: map[string]any{
			"service": "health",
			"tool":    "profile",
		},
	})
	if err != nil {
		t.Fatalf("portal tool call: %v", err)
	}
	if !res.IsError {
		t.Fatal("portal tool call while locked succeeded, want locked error")
	}
	if text := resultText(t, res); !strings.Contains(text, store.LockedMessage) {
		t.Fatalf("portal tool call while locked = %q, want locked message", text)
	}
	locked = false
	res, err = sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: toolCall,
		Arguments: map[string]any{
			"service": "health",
			"tool":    "care_team",
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("stored care_team after unlock failed: %v", err)
	}
}

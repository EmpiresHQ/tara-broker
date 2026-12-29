package tara

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// confirmCoreService adds one named write endpoint to the test plugin.
type confirmCoreService struct{ *testService }

func (s *confirmCoreService) Endpoints() []Endpoint {
	eps := s.testService.Endpoints()
	return append(eps, Endpoint{
		Name: "write", Method: "POST", Path: "/api/write",
		StateChanging: true, AgentWriteTool: "confirm_tool",
	})
}

func newConfirmCore(t *testing.T) (*Core, *fakeportal.Portal) {
	t.Helper()
	p := fakeportal.New(t)
	c := newTestCore(t, testStore(t), p, &confirmCoreService{newTestService(p)})
	connectSession(t, c, p)
	return c, p
}

func confirmWriteRequests(p *fakeportal.Portal) int {
	n := 0
	for _, rec := range p.Requests() {
		if rec.Method == http.MethodPost && rec.Path == "/api/write" {
			n++
		}
	}
	return n
}

func TestSessionGenExposed(t *testing.T) {
	c, p, _ := newFinishTest(t)
	checkGen := func(what string) uint64 {
		t.Helper()
		st, err := c.Status(runService)
		if err != nil {
			t.Fatalf("%s Status: %v", what, err)
		}
		var opGen uint64
		_, _, err = c.Run(context.Background(), runService, "", RunHooks{},
			func(_ context.Context, op *Op) (any, error) {
				opGen = op.SessionGen
				return "ok", nil
			})
		if err != nil {
			t.Fatalf("%s Run: %v", what, err)
		}
		if opGen == 0 || st.SessionGen != opGen {
			t.Fatalf("%s Op.SessionGen = %d, Status.SessionGen = %d, want the active nonzero generation",
				what, opGen, st.SessionGen)
		}
		return st.SessionGen
	}

	completeLogin(t, c, p, testPrincipalID)
	first := checkGen("first login")
	if err := c.Disable(runService, "admin"); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	if err := c.Enable(runService, "admin"); err != nil {
		t.Fatalf("Enable: %v", err)
	}
	beforeRelogin, err := c.Status(runService)
	if err != nil {
		t.Fatalf("Status before second login: %v", err)
	}
	completeLogin(t, c, p, testPrincipalID)
	second := checkGen("second login")
	if second <= beforeRelogin.SessionGen || second <= first {
		t.Fatalf("a second login of the same person moved generation %d -> %d -> %d, want it to advance at login",
			first, beforeRelogin.SessionGen, second)
	}
}

func TestConfirmedRunEnforcesReadPhaseAndOneDispatch(t *testing.T) {
	t.Run("confirmed requires write authority", func(t *testing.T) {
		c, p := newConfirmCore(t)
		fnCalled, confirmCalled, dispatchCalled := false, false, false
		_, _, err := c.Run(context.Background(), runService, "", RunHooks{
			ToolName: "confirm_tool", Write: false, Confirmed: true,
			Confirm: func(Actor, Actor, any) (bool, error) {
				confirmCalled = true
				return true, nil
			},
			Dispatch: func(context.Context, *Op) (any, error) {
				dispatchCalled = true
				return "sent", nil
			},
		}, func(context.Context, *Op) (any, error) {
			fnCalled = true
			return "preview", nil
		})
		if err == nil || CodeOf(err) != CodeBadRequest ||
			err.Error() != "bad_request: confirmed operation requires write authority" {
			t.Fatalf("error = %v, want write-authority refusal", err)
		}
		if fnCalled || confirmCalled || dispatchCalled {
			t.Fatal("an unauthorized confirmed operation ran a step")
		}
		if confirmWriteRequests(p) != 0 {
			t.Fatal("a confirmed operation without write authority sent a write")
		}
	})

	t.Run("read phase has no write authority", func(t *testing.T) {
		c, p := newConfirmCore(t)
		confirmCalled := 0
		_, _, err := c.Run(context.Background(), runService, "", RunHooks{
			ToolName: "confirm_tool", Write: true, Confirmed: true,
			Confirm: func(Actor, Actor, any) (bool, error) {
				confirmCalled++
				return true, nil
			},
			Dispatch: func(context.Context, *Op) (any, error) {
				t.Fatal("dispatch ran after a failed read phase")
				return nil, nil
			},
		}, func(ctx context.Context, op *Op) (any, error) {
			_, err := op.Client.Do(ctx, Request{
				Endpoint: "write",
				Header:   http.Header{"Content-Type": []string{"application/json"}},
				Body:     []byte(`{}`),
			})
			return nil, err
		})
		if err == nil || CodeOf(err) != CodeBadRequest {
			t.Fatalf("read-phase write error = %v, want bad_request", err)
		}
		if confirmCalled != 0 {
			t.Fatal("Confirm ran after the read phase failed")
		}
		if confirmWriteRequests(p) != 0 {
			t.Fatal("the read phase sent a write")
		}
	})

	t.Run("confirm then exactly one dispatch", func(t *testing.T) {
		c, p := newConfirmCore(t)
		var mu sync.Mutex
		var order []string
		var gotResult any
		var gotPrincipal Actor
		var secondErr error
		seenOpGen := make(chan uint64, 1)
		st, _ := c.Status(runService)

		result, _, err := c.Run(context.Background(), runService, "", RunHooks{
			ToolName: "confirm_tool", Write: true, Confirmed: true,
			Finish: func(_ Actor, result any, err error) (any, error) {
				mu.Lock()
				order = append(order, "finish")
				mu.Unlock()
				return result, err
			},
			Confirm: func(subject, principal Actor, result any) (bool, error) {
				mu.Lock()
				order = append(order, "confirm")
				mu.Unlock()
				gotResult = result
				gotPrincipal = principal
				return true, nil
			},
			Dispatch: func(ctx context.Context, op *Op) (any, error) {
				mu.Lock()
				order = append(order, "dispatch")
				mu.Unlock()
				_, err := op.Client.Do(ctx, Request{
					Endpoint: "write",
					Header:   http.Header{"Content-Type": []string{"application/json"}},
					Body:     []byte(`{}`),
				})
				if err != nil {
					return nil, err
				}
				_, secondErr = op.Client.Do(ctx, Request{
					Endpoint: "write",
					Header:   http.Header{"Content-Type": []string{"application/json"}},
					Body:     []byte(`{}`),
				})
				return "sent", nil
			},
		}, func(_ context.Context, op *Op) (any, error) {
			mu.Lock()
			order = append(order, "read")
			mu.Unlock()
			gotGen := op.SessionGen
			seenOpGen <- gotGen
			return "preview", nil
		})
		if err != nil {
			t.Fatalf("confirmed Run: %v", err)
		}
		if result != "sent" {
			t.Fatalf("result = %v, want sent", result)
		}
		if gotResult != "preview" {
			t.Fatalf("Confirm got result %v, want preview", gotResult)
		}
		gotGen := <-seenOpGen
		if gotPrincipal.ID != wantPrincipal.ID || gotGen == 0 || gotGen != st.SessionGen {
			t.Fatalf("operation got principal %q gen %d, want active principal and gen %d",
				gotPrincipal.ID, gotGen, st.SessionGen)
		}
		if confirmWriteRequests(p) != 1 {
			t.Fatalf("dispatch sent %d writes, want exactly one", confirmWriteRequests(p))
		}
		if secondErr == nil || CodeOf(secondErr) != CodeBadRequest {
			t.Fatalf("second dispatch error = %v, want bad_request", secondErr)
		}
		wantOrder := []string{"read", "confirm", "dispatch", "finish"}
		if len(order) != len(wantOrder) {
			t.Fatalf("hook order = %v, want %v", order, wantOrder)
		}
		for i := range wantOrder {
			if order[i] != wantOrder[i] {
				t.Fatalf("hook order = %v, want %v", order, wantOrder)
			}
		}
	})

	t.Run("choices skip dispatch", func(t *testing.T) {
		c, p := newConfirmCore(t)
		dispatched := false
		result, _, err := c.Run(context.Background(), runService, "", RunHooks{
			ToolName: "confirm_tool", Write: true, Confirmed: true,
			Confirm: func(Actor, Actor, any) (bool, error) { return false, nil },
			Dispatch: func(context.Context, *Op) (any, error) {
				dispatched = true
				return nil, nil
			},
		}, func(context.Context, *Op) (any, error) { return "choices", nil })
		if err != nil || result != "choices" {
			t.Fatalf("choices Run = %v, %v; want choices, nil", result, err)
		}
		if dispatched {
			t.Fatal("choices dispatched a write")
		}
		if confirmWriteRequests(p) != 0 {
			t.Fatal("choices sent a write")
		}
	})

	t.Run("confirm refusal sends nothing", func(t *testing.T) {
		c, p := newConfirmCore(t)
		dispatched := false
		_, _, err := c.Run(context.Background(), runService, "", RunHooks{
			ToolName: "confirm_tool", Write: true, Confirmed: true,
			Confirm: func(Actor, Actor, any) (bool, error) {
				return false, Errf(CodeBadRequest, "confirmation is not valid")
			},
			Dispatch: func(context.Context, *Op) (any, error) {
				dispatched = true
				return nil, nil
			},
		}, func(context.Context, *Op) (any, error) { return "preview", nil })
		if err == nil || CodeOf(err) != CodeBadRequest {
			t.Fatalf("refusal error = %v, want bad_request", err)
		}
		if dispatched || confirmWriteRequests(p) != 0 {
			t.Fatal("a refused confirmation dispatched a write")
		}
	})
}

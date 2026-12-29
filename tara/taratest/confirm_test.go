package taratest

import (
	"context"
	"sync"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
)

func TestFakeConfirmedRequiresWriteAuthority(t *testing.T) {
	b := NewFakeBroker(connectedHealth())
	fnCalled, confirmCalled, dispatchCalled := false, false, false
	_, _, err := b.Run(context.Background(), "health", "", tara.RunHooks{
		ToolName: "confirm_tool", Write: false, Confirmed: true,
		Confirm: func(tara.Actor, tara.Actor, any) (bool, error) {
			confirmCalled = true
			return true, nil
		},
		Dispatch: func(context.Context, *tara.Op) (any, error) {
			dispatchCalled = true
			return "sent", nil
		},
	}, func(context.Context, *tara.Op) (any, error) {
		fnCalled = true
		return "preview", nil
	})
	if err == nil || tara.CodeOf(err) != tara.CodeBadRequest ||
		err.Error() != "bad_request: confirmed operation requires write authority" {
		t.Fatalf("error = %v, want write-authority refusal", err)
	}
	if fnCalled || confirmCalled || dispatchCalled {
		t.Fatal("an unauthorized confirmed operation ran a step")
	}
}

type plannedWriteClient struct {
	tara.Client
	arg string
}

func TestFakeConfirmedKeepsClientWrapper(t *testing.T) {
	def := stubDef()
	def.endpoints = append(append([]tara.Endpoint(nil), def.endpoints...), tara.Endpoint{
		Name: "save", Method: "POST", Path: "/api/save",
		StateChanging: true, AgentWriteTool: "confirm_tool",
	})
	client := NewFakeClient(def, true).On("data", 200, testBody).On("save", 200, `{"saved":true}`)
	svc := connectedHealth()
	svc.Client = client
	b := NewFakeBroker(svc)

	count := func(endpoint string) int {
		n := 0
		for _, req := range client.Requests() {
			if req.Endpoint == endpoint {
				n++
			}
		}
		return n
	}
	postsAtConfirm := -1
	result, _, err := b.Run(context.Background(), "health", "", tara.RunHooks{
		ToolName: "confirm_tool", Write: true, Confirmed: true,
		Confirm: func(tara.Actor, tara.Actor, any) (bool, error) {
			postsAtConfirm = count("save")
			return true, nil
		},
		Dispatch: func(ctx context.Context, op *tara.Op) (any, error) {
			planned, ok := op.Client.(*plannedWriteClient)
			if !ok || planned == nil || planned.arg != "SYN-1" {
				return nil, tara.Errf(tara.CodeUpstream, "invalid preview")
			}
			if _, err := op.Client.Do(ctx, tara.Request{Endpoint: "save", Body: []byte(`{}`)}); err != nil {
				return nil, err
			}
			return "sent", nil
		},
	}, func(ctx context.Context, op *tara.Op) (any, error) {
		if _, err := op.Client.Do(ctx, tara.Request{Endpoint: "data"}); err != nil {
			return nil, err
		}
		op.Client = &plannedWriteClient{Client: op.Client, arg: "SYN-1"}
		return "preview", nil
	})
	if err != nil {
		t.Fatalf("confirmed write returned error %v", err)
	}
	if result != "sent" {
		t.Fatalf("confirmed write result = %#v, want sent", result)
	}
	if postsAtConfirm != 0 {
		t.Fatalf("preview sent %d POST(s), want 0", postsAtConfirm)
	}
	if got := count("save"); got != 1 {
		t.Fatalf("confirmed call sent %d POST(s), want exactly 1", got)
	}
	if got := len(client.Refused()); got != 0 {
		t.Fatalf("confirmed call made %d refused request(s), want 0", got)
	}
}

func TestFakeConfirmedPreviewErrorKeepsResultForFinish(t *testing.T) {
	b := NewFakeBroker(connectedHealth())
	handlerErr := tara.Errf(tara.CodeResourceDenied, "portal said no")
	confirmCalled, dispatchCalled := false, false
	var finishResult any
	var finishErr error
	result, _, err := b.Run(context.Background(), "health", "", tara.RunHooks{
		ToolName: "confirm_tool", Write: true, Confirmed: true,
		Confirm: func(tara.Actor, tara.Actor, any) (bool, error) {
			confirmCalled = true
			return true, nil
		},
		Dispatch: func(context.Context, *tara.Op) (any, error) {
			dispatchCalled = true
			return "sent", nil
		},
		Finish: func(_ tara.Actor, r any, e error) (any, error) {
			finishResult, finishErr = r, e
			return r, e
		},
	}, func(context.Context, *tara.Op) (any, error) {
		return "preview-value", handlerErr
	})
	if result != "preview-value" {
		t.Fatalf("Run result = %#v, want the handler's result", result)
	}
	if err != handlerErr {
		t.Fatalf("Run error = %v, want the handler's error", err)
	}
	if finishResult != "preview-value" || finishErr != handlerErr {
		t.Fatalf("Finish got result %#v and error %v, want both handler values", finishResult, finishErr)
	}
	if confirmCalled || dispatchCalled {
		t.Fatal("a failed preview still ran confirmation or dispatch")
	}
}

type pausedErrContext struct {
	context.Context
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (c *pausedErrContext) Err() error {
	c.once.Do(func() { close(c.started) })
	<-c.release
	return c.Context.Err()
}

func TestFakeConfirmedPreviewRequestKeepsReadAuthority(t *testing.T) {
	def := stubDef()
	def.endpoints = append(append([]tara.Endpoint(nil), def.endpoints...), tara.Endpoint{
		Name: "save", Method: "POST", Path: "/api/save",
		StateChanging: true, AgentWriteTool: "confirm_tool",
	})
	client := NewFakeClient(def, true).On("save", 200, `{"saved":true}`)
	svc := connectedHealth()
	svc.Client = client
	b := NewFakeBroker(svc)

	paused := &pausedErrContext{
		Context: context.Background(),
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	previewDone := make(chan error, 1)
	var previewErr error
	postsAtConfirm := -1
	result, _, err := b.Run(context.Background(), "health", "", tara.RunHooks{
		ToolName: "confirm_tool", Write: true, Confirmed: true,
		Confirm: func(tara.Actor, tara.Actor, any) (bool, error) {
			n := 0
			for _, req := range client.Requests() {
				if req.Endpoint == "save" {
					n++
				}
			}
			postsAtConfirm = n
			return true, nil
		},
		Dispatch: func(ctx context.Context, op *tara.Op) (any, error) {
			close(paused.release)
			previewErr = <-previewDone
			if _, err := op.Client.Do(ctx, tara.Request{Endpoint: "save", Body: []byte(`{"dispatch":true}`)}); err != nil {
				return nil, err
			}
			return "sent", nil
		},
	}, func(ctx context.Context, op *tara.Op) (any, error) {
		go func() {
			_, err := op.Client.Do(paused, tara.Request{Endpoint: "save", Body: []byte(`{"preview":true}`)})
			previewDone <- err
		}()
		select {
		case <-paused.started:
		case <-ctx.Done():
			t.Fatal("the preview request did not reach its context check")
		}
		return "preview", nil
	})
	if err != nil {
		t.Fatalf("confirmed write returned error %v", err)
	}
	if result != "sent" {
		t.Fatalf("confirmed write result = %#v, want sent", result)
	}
	if postsAtConfirm != 0 {
		t.Fatalf("preview sent %d POST(s), want 0", postsAtConfirm)
	}
	if previewErr == nil {
		t.Fatal("a preview request succeeded after the client gained write authority")
	}
	var saves []tara.Request
	for _, req := range client.Requests() {
		if req.Endpoint == "save" {
			saves = append(saves, req)
		}
	}
	if len(saves) != 1 || string(saves[0].Body) != `{"dispatch":true}` {
		t.Fatalf("save requests = %#v, want exactly the dispatch POST", saves)
	}
	refused := client.Refused()
	if len(refused) != 1 || refused[0].Endpoint != "save" || string(refused[0].Body) != `{"preview":true}` {
		t.Fatalf("refused requests = %#v, want only the preview POST", refused)
	}
}

package router

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// testProvider is the service provider the router tests use: two tiny tools
// that need no portal. It has one dummy endpoint and its handlers never use the
// client, so no test needs the core or the fake portal.
type testProvider struct{}

// testProviderName is the name of testProvider's service.
const testProviderName = "health"

func (testProvider) Name() string  { return testProviderName }
func (testProvider) Title() string { return "Terviseportaal" }
func (testProvider) Origin() string {
	return "https://minu.terviseportaal.ee"
}

func (testProvider) Endpoints() []tara.Endpoint {
	return []tara.Endpoint{{
		Name:          "dummy",
		Method:        "GET",
		Path:          "/dummy",
		AgentReadable: true,
	}}
}

func (testProvider) LoginStart() string   { return "https://minu.terviseportaal.ee/login" }
func (testProvider) LoginHosts() []string { return nil }

func (testProvider) CompleteLogin(context.Context, tara.Client) (tara.Actor, time.Time, error) {
	return tara.Actor{}, time.Time{}, nil
}

func (testProvider) Refresh(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, nil
}

func (testProvider) Liveness(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, nil
}

// Tools returns echo and big. echo reports the text it was given and the
// identity the session was verified to resolve to; big returns a string of n
// bytes, for the size limit.
func (testProvider) Tools() []service.Tool {
	return []service.Tool{
		{
			Name:        "echo",
			Description: "returns the given text and the identity of the subject",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string","description":"text to echo"}},"required":["text"],"additionalProperties":false}`),
			Handler: func(_ context.Context, op *tara.Op, args json.RawMessage) (any, error) {
				var in struct {
					Text string `json:"text"`
				}
				if err := service.DecodeArgs(args, &in); err != nil {
					return nil, err
				}
				return map[string]any{"text": in.Text, "as": op.Subject.ID}, nil
			},
		},
		{
			Name:        "big",
			Description: "returns a string of n bytes",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer","description":"how many bytes to return"}},"required":["n"],"additionalProperties":false}`),
			Handler: func(_ context.Context, _ *tara.Op, args json.RawMessage) (any, error) {
				var in struct {
					N int `json:"n"`
				}
				if err := service.DecodeArgs(args, &in); err != nil {
					return nil, err
				}
				if in.N < 0 {
					return nil, tara.Errf(tara.CodeBadRequest, "n must not be negative")
				}
				return strings.Repeat("x", in.N), nil
			},
		},
	}
}

// writeProvider is a fake provider with one read tool and one write tool. It
// counts how many times each handler ran, so a refusal can be shown to have
// reached no handler at all.
type writeProvider struct {
	testProvider
	reads  atomic.Int64
	writes atomic.Int64
}

func (p *writeProvider) Tools() []service.Tool {
	return []service.Tool{
		{
			Name:        "read",
			Description: "reads nothing",
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			Handler: func(context.Context, *tara.Op, json.RawMessage) (any, error) {
				p.reads.Add(1)
				return map[string]any{"kind": "read"}, nil
			},
		},
		{
			Name:        "write",
			Description: "writes nothing",
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			Write:       true,
			Handler: func(context.Context, *tara.Op, json.RawMessage) (any, error) {
				p.writes.Add(1)
				return map[string]any{"kind": "write"}, nil
			},
		},
	}
}

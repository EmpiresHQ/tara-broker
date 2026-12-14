package router

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The three tools of the MCP surface, from contracts section 11. Their names
// are fixed; the services' own tools are reached through call.
const (
	toolListServices    = "list_services"
	toolDescribeService = "describe_service"
	toolCall            = "call"
)

// describeArgs is the argument object of describe_service.
type describeArgs struct {
	Service string `json:"service"`
}

// callArgs is the argument object of call.
type callArgs struct {
	Service string          `json:"service"`
	Tool    string          `json:"tool"`
	Args    json.RawMessage `json:"args"`
	As      string          `json:"as"`
}

// okResult marshals v into the one text content of a result and checks it
// against the limit an agent may receive from one call. Its own two failures
// are answered in the result as upstream failures, so it returns a nil Go
// error like errResult: a handler never returns one.
func okResult(v any) (*mcp.CallToolResult, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return errResult(tara.Errf(tara.CodeUpstream, "result could not be encoded"))
	}
	if len(body) > tara.ResultLimit {
		return errResult(tara.Errf(tara.CodeUpstream, "result too large"))
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(body)}},
	}, nil
}

// auditOutcome is what an answer is audited as: "ok" when the agent receives
// the data, and the code of the failure when it receives a tool error instead.
// The only error okResult answers is an upstream failure.
func auditOutcome(res *mcp.CallToolResult) string {
	if res.IsError {
		return string(tara.CodeUpstream)
	}
	return "ok"
}

// errResult answers a failed tool call with the machine-readable code and a
// message we wrote. The text of another package's error is never quoted: it may
// hold portal text, a cookie or a personal code.
func errResult(err error) (*mcp.CallToolResult, error) {
	msg := "internal error"
	var codeErr *tara.Error
	if errors.As(err, &codeErr) {
		msg = codeErr.Msg
	}
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{
			&mcp.TextContent{Text: string(tara.CodeOf(err)) + ": " + msg},
		},
	}, nil
}

// storageRefusal answers a tool when the store cannot be used at all: tokens,
// grants and the audit live there, so no tool can do its work.
func storageRefusal() (*mcp.CallToolResult, error) {
	return errResult(tara.Errf(tara.CodeStorage, "storage unavailable"))
}

// auditRefusal answers a tool whose audit row could not be written: the data is
// withheld rather than handed out as an operation the audit never saw.
func auditRefusal() (*mcp.CallToolResult, error) {
	return errResult(tara.Errf(tara.CodeStorage, "audit unavailable"))
}

// argsOf is the raw argument object of a call, and nil when the request carries
// none.
func argsOf(req *mcp.CallToolRequest) json.RawMessage {
	if req == nil || req.Params == nil {
		return nil
	}
	return req.Params.Arguments
}

// auditEvent writes one finished row of something that is not a portal
// operation. The error is the store's: the caller decides whether it can answer
// without the row.
func (r *Router) auditEvent(a agent, kind, service, tool, requestedActor, outcome string) error {
	return r.opt.Store.AuditEvent(store.AuditRow{
		At:             r.opt.Clock.Now().Unix(),
		Kind:           kind,
		Agent:          a.label,
		Service:        service,
		Tool:           tool,
		RequestedActor: requestedActor,
		Outcome:        outcome,
	})
}

// failAudited writes the row of a failed meta-tool call and answers with err.
// A row the store will not take costs the agent the answer: the code is the
// same storage failure every handler uses.
func (r *Router) failAudited(a agent, kind, service, tool, requestedActor string, err error) (*mcp.CallToolResult, error) {
	if aerr := r.auditEvent(a, kind, service, tool, requestedActor, string(tara.CodeOf(err))); aerr != nil {
		return auditRefusal()
	}
	return errResult(err)
}

// handleCall runs one tool of one service for the agent. Until the task that
// builds it, the tool exists and refuses its work: an agent finds the three
// tools of contracts section 11 from the first day.
func (r *Router) handleCall(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if !r.opt.Store.Healthy() {
		return storageRefusal()
	}
	if _, err := r.agentFrom(ctx, req); err != nil {
		return errResult(err)
	}
	return errResult(tara.Errf(tara.CodeBadRequest, "not implemented"))
}

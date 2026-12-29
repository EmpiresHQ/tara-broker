// The call tool: one service tool, run for an agent on the broker's session,
// with the authorisation checked again at execution time and one audit row
// around it.
package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// callAnswer is the result of a successful call, from contracts section 11: the
// identity the session was verified to resolve to, and the tool's own result.
type callAnswer struct {
	Subject callSubject `json:"subject"`
	Data    any         `json:"data"`
}

// callSubject is the subject of a call: the two fields of contracts section 11
// and no others.
type callSubject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// handleCall runs one tool of one service for the agent. The checks that need
// no session come first, so that a call this package can refuse costs the
// broker nothing; the checks that depend on the session are made again when the
// operation is about to start, because a grant or the token itself can be taken
// away while a call waits for the session.
func (r *Router) handleCall(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if !r.opt.Store.Healthy() {
		return storageRefusal()
	}
	a, err := r.agentFrom(ctx, req)
	if err != nil {
		return errResult(err)
	}
	var in callArgs
	if err := service.DecodeArgs(argsOf(req), &in); err != nil {
		return r.failAudited(a, "denied", "", auditedTool(in), in.As, err)
	}
	args, err := checkedCallArgs(in)
	if err != nil {
		return r.failAudited(a, "denied", in.Service, auditedTool(in), in.As, err)
	}

	p, principalID, found, err := r.serviceAccess(in.Service)
	if err != nil {
		r.logError("router: cannot read the status of a service", err)
		return r.failAudited(a, "call", in.Service, in.Tool, in.As, err)
	}
	if !found || !a.mayUse(in.Service, principalID) {
		return r.failAudited(a, "denied", in.Service, in.Tool, in.As,
			tara.Errf(tara.CodeDenied, "no access to this service"))
	}
	tool, ok := service.FindTool(p.Tools(), in.Tool)
	if !ok {
		return r.failAudited(a, "denied", in.Service, in.Tool, in.As,
			tara.Errf(tara.CodeBadRequest, "unknown tool"))
	}
	if !a.mayActAs(in.Service, principalID, in.As) {
		return r.failAudited(a, "denied", in.Service, in.Tool, in.As,
			tara.Errf(tara.CodeDenied, "not allowed to act as this identity"))
	}
	if !a.mayCall(in.Service, principalID, in.As, tool) {
		return r.failAudited(a, "denied", in.Service, in.Tool, in.As,
			tara.Errf(tara.CodeDenied, "%s", toolDenial(a, in.Service, principalID, in.As, tool)))
	}
	confirmed := tool.Confirmed
	confirmMode := false
	var cf confirmationFields
	if confirmed {
		cf, err = confirmationFieldsFromArgs(args)
		if err != nil {
			return r.failAudited(a, "denied", in.Service, in.Tool, in.As, err)
		}
		args = cf.clean
		confirmMode = cf.hasConfirm && cf.confirm && cf.hasID
	}
	if tool.StoredRead != "" {
		if !isStoredCareTool(p, tool) {
			return r.failAudited(a, "denied", in.Service, in.Tool, in.As,
				tara.Errf(tara.CodeBadRequest, "unknown tool"))
		}
		return r.handleStoredCare(ctx, a, in, args, p, tool, principalID)
	}
	if r.locked() {
		return r.failAudited(a, "denied", in.Service, in.Tool, in.As, lockedRefusal())
	}

	// auditID is written by Authorize and read by Finish. Both run on the
	// broker's worker, one after the other, and this is the only pair of places
	// that touches it: reading it after Run returns would race with a Finish
	// that has not run yet, which is what happens when the agent gave up while
	// the operation was running.
	var auditID int64
	// rejectAuditFailed records that the refusal could not be audited. Reject
	// may run on the caller's goroutine or on the worker's, so the answer is
	// decided from this flag after Run and never from a value the hook wrote
	// into a shared error.
	var rejectAuditFailed atomic.Bool
	// previewBodyOut and opSessionGen are written by the read step and the
	// Confirm hook and read by Finish, all on the broker's worker one after the
	// other. actionWord comes from the read step, and dispatched marks that the
	// dispatch hook ran for a confirmed write.
	var previewBodyOut json.RawMessage
	var opSessionGen uint64
	var actionWord string
	var dispatched bool
	var confirmHook func(subject, principal tara.Actor, result any) (bool, error)
	var dispatchHook func(ctx context.Context, op *tara.Op) (any, error)
	if confirmed {
		confirmHook = func(subject, principal tara.Actor, result any) (bool, error) {
			switch v := result.(type) {
			case service.Preview:
				dispatch, body, cerr := r.confirmPreview(a.tokenID, subject, principal, opSessionGen,
					in.Service, tool.Name, cf.normalized, in.As, cf.id, confirmMode, v.Preview, v.State)
				previewBodyOut = body
				return dispatch, cerr
			case *service.Preview:
				if v == nil {
					return false, tara.Errf(tara.CodeUpstream, "invalid preview")
				}
				dispatch, body, cerr := r.confirmPreview(a.tokenID, subject, principal, opSessionGen,
					in.Service, tool.Name, cf.normalized, in.As, cf.id, confirmMode, v.Preview, v.State)
				previewBodyOut = body
				return dispatch, cerr
			case service.Choices, *service.Choices:
				if confirmMode {
					return false, tara.Errf(tara.CodeBadRequest, "nothing to confirm")
				}
				return false, nil
			default:
				return false, tara.Errf(tara.CodeUpstream, "invalid preview")
			}
		}
		dispatchHook = func(ctx context.Context, op *tara.Op) (any, error) {
			if len(tool.Actions) > 0 || actionWord != "" {
				if actionWord == "" || actionWord == actionPreview || !actionDeclared(tool, actionWord) {
					return nil, tara.Errf(tara.CodeUpstream, "invalid action")
				}
				if aerr := r.opt.Store.AuditAction(auditID, actionWord); aerr != nil {
					r.logError("router: cannot record the audit action of a call", aerr)
					return nil, tara.Errf(tara.CodeStorage, "audit unavailable")
				}
			}
			dispatched = true
			return tool.Dispatch(ctx, op, args)
		}
	}
	result, _, err := r.opt.Broker.Run(ctx, in.Service, in.As, tara.RunHooks{
		// The selected tool's authority is handed to the core after the E13
		// checks above; nothing from the request metadata can change it.
		ToolName:  tool.Name,
		Write:     tool.Write,
		Confirmed: confirmed,
		Confirm:   confirmHook,
		Dispatch:  dispatchHook,
		// The operation never reached Authorize - the service is not connected,
		// the queue is full, the caller gave up, the session went away - so this
		// is the only place its refusal is audited.
		Reject: func(err error) {
			if aerr := r.auditEvent(a, "denied", in.Service, in.Tool, in.As, string(tara.CodeOf(err))); aerr != nil {
				r.logError("router: cannot write the audit row of a refused call", aerr)
				rejectAuditFailed.Store(true)
			}
		},
		Authorize: func(principal tara.Actor) error {
			fresh, ok, err := r.reload(a)
			if err != nil {
				r.logError("router: cannot check the token", err)
				return tara.Errf(tara.CodeStorage, "could not check the token")
			}
			// A denial at execution time is audited before it is answered; a
			// row that cannot be written is a storage failure.
			deny := func(msg string) error {
				if aerr := r.auditEvent(a, "denied", in.Service, in.Tool, in.As, "denied"); aerr != nil {
					r.logError("router: cannot write the audit row of a refused call", aerr)
					return tara.Errf(tara.CodeStorage, "audit unavailable")
				}
				return tara.Errf(tara.CodeDenied, "%s", msg)
			}
			// A token revoked, or a grant taken away, while the operation waited
			// ends it here: the agent was judged against a session and a token
			// that were true a moment ago.
			if !ok || !fresh.mayActAs(in.Service, principal.ID, in.As) {
				return deny("not allowed to act as this identity")
			}
			if !fresh.mayCall(in.Service, principal.ID, in.As, tool) {
				return deny(toolDenial(fresh, in.Service, principal.ID, in.As, tool))
			}
			// The row is opened before the tool runs, so that an operation the
			// daemon never finishes is visible as one that was started.
			id, err := r.opt.Store.AuditBegin(store.AuditRow{
				At:             r.opt.Clock.Now().Unix(),
				Agent:          a.label,
				Service:        in.Service,
				Tool:           in.Tool,
				RequestedActor: in.As,
			})
			if err != nil {
				r.logError("router: cannot open the audit row of a call", err)
				return tara.Errf(tara.CodeStorage, "audit unavailable")
			}
			auditID = id
			return nil
		},
		Finish: func(subject tara.Actor, result any, err error) (any, error) {
			// A partial delivery is a write whose first send was accepted but
			// whose follow-up failed or is unknown; it is never audited as a
			// clean success, and the receipt still reaches the agent.
			partial := partialDelivery(result)
			if err == nil {
				// The encoded answer is assigned only on success: callBody's nil
				// RawMessage would otherwise arrive here as a result that is not
				// nil, and a failed operation carries no result at all. A preview
				// answer was already built and size-checked with its id.
				var body json.RawMessage
				var encodeErr error
				if len(previewBodyOut) > 0 {
					body = previewBodyOut
				} else {
					body, encodeErr = callBody(subject, result)
				}
				if encodeErr != nil {
					result, err = nil, encodeErr
				} else {
					result = body
				}
			}
			if err == nil && !dispatched {
				action := actionWord
				if confirmed {
					action = actionPreview
				}
				if action != "" {
					allowed := actionDeclared(tool, action)
					if confirmed && action == actionPreview {
						allowed = true
					}
					if !allowed {
						result, err = nil, tara.Errf(tara.CodeUpstream, "invalid action")
					} else if aerr := r.opt.Store.AuditAction(auditID, action); aerr != nil {
						r.logError("router: cannot record the audit action of a call", aerr)
						result, err = nil, tara.Errf(tara.CodeStorage, "audit unavailable")
					}
				}
			}
			outcome := "ok"
			if err != nil {
				outcome = string(tara.CodeOf(err))
			} else if partial {
				outcome = "partial"
			}
			// An operation whose row cannot be closed is answered as a storage
			// failure: the data would otherwise reach the agent as a call the
			// audit never saw delivered.
			if aerr := r.opt.Store.AuditFinish(auditID, outcome, subject.ID, r.opt.Clock.Now().Unix()); aerr != nil {
				r.logError("router: cannot finish the audit row of a call", aerr)
				return nil, tara.Errf(tara.CodeStorage, "audit unavailable")
			}
			return result, err
		},
	}, func(ctx context.Context, op *tara.Op) (any, error) {
		if confirmed {
			opSessionGen = op.SessionGen
		}
		result, herr := tool.Handler(ctx, op, args)
		if herr == nil && op.Action != "" {
			actionWord = op.Action
		}
		return result, herr
	})
	if rejectAuditFailed.Load() {
		// The refusal exists but the audit does not: the agent is told that the
		// daemon could not record the operation, not why it did not run.
		return auditRefusal()
	}
	if err != nil {
		// No row is written here: by the contract of RunHooks exactly one of
		// Reject, a failing Authorize, or Finish has dealt with this operation.
		if tara.CodeOf(err) == tara.CodeNotConnected && r.cardToolHint(a, in.Service) {
			msg := "log in through the dashboard"
			var codeErr *tara.Error
			if errors.As(err, &codeErr) && codeErr != nil && codeErr.Msg != "" {
				msg = codeErr.Msg
			}
			return errResult(tara.Errf(tara.CodeNotConnected, "%s; use %s for this service",
				msg, toolLoginWithCard))
		}
		return errResult(err)
	}
	body, ok := result.(json.RawMessage)
	if !ok {
		// Finish answers the envelope as raw JSON; anything else is a fault of
		// this package, answered with a code rather than a panic.
		return errResult(tara.Errf(tara.CodeUpstream, "result could not be encoded"))
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(body)}},
	}, nil
}

// partialDelivery reports whether a handler result is a partial delivery of
// contracts section 7: the accepted first send with an uncertain follow-up.
func partialDelivery(result any) bool {
	switch d := result.(type) {
	case service.Delivery:
		return d.Status == "partial"
	case *service.Delivery:
		return d != nil && d.Status == "partial"
	}
	return false
}

// checkedCallArgs checks what call itself requires of its arguments and returns
// the argument object the service tool receives. Absent args are an empty
// object; anything that is not a JSON object is refused here, because a tool
// would otherwise decode it as a set of its own arguments.
func checkedCallArgs(in callArgs) (json.RawMessage, error) {
	if in.Service == "" {
		return nil, tara.Errf(tara.CodeBadRequest, "service is required")
	}
	if in.Tool == "" {
		return nil, tara.Errf(tara.CodeBadRequest, "tool is required")
	}
	args := bytes.TrimSpace(in.Args)
	if len(args) == 0 {
		return json.RawMessage("{}"), nil
	}
	if args[0] != '{' {
		return nil, tara.Errf(tara.CodeBadRequest, "args must be an object")
	}
	return json.RawMessage(args), nil
}

// callBody wraps a tool's result in the answer of contracts section 11 and
// checks it against the limit an agent may receive from one call. Either
// failure is an upstream failure and no result: an answer that cannot be handed
// out as it is must not be handed out at all.
func callBody(subject tara.Actor, result any) (json.RawMessage, error) {
	body, err := json.Marshal(callAnswer{
		Subject: callSubject{ID: subject.ID, Name: subject.Name},
		Data:    result,
	})
	if err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "result could not be encoded")
	}
	if len(body) > tara.ResultLimit {
		return nil, tara.Errf(tara.CodeUpstream, "result too large")
	}
	return json.RawMessage(body), nil
}

// actionPreview is the fixed action word a successful confirmed preview or
// choices call records.
const actionPreview = "preview"

// actionDeclared reports whether word is one of the tool's declared action
// words. The declaration is compared exactly; a word outside it is refused.
func actionDeclared(tool service.Tool, word string) bool {
	for _, declared := range tool.Actions {
		if declared == word {
			return true
		}
	}
	return false
}

// auditedTool is the tool name an audit row of a refused call carries: the
// service tool the agent asked for, and the MCP tool itself when the arguments
// were refused before a service tool could be read out of them. The row must
// name something: an empty column would hide that the agent called call at all.
func auditedTool(in callArgs) string {
	if in.Tool != "" {
		return in.Tool
	}
	return toolCall
}

// serviceAccess finds the provider of a service and the id of the principal the
// session currently belongs to. A service this daemon does not have is found
// false and no error: the caller answers it exactly like a service the agent
// may not use, so that the answer discloses no names.
func (r *Router) serviceAccess(name string) (p service.Provider, principalID string, found bool, err error) {
	for _, candidate := range r.opt.Services {
		if candidate.Name() != name {
			continue
		}
		st, err := r.opt.Broker.Status(name)
		if err != nil {
			return nil, "", false, err
		}
		return candidate, st.PrincipalID(), true, nil
	}
	return nil, "", false, nil
}

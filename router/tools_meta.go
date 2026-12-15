package router

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// registerTools adds the three tools of contracts section 11 to the server.
// They are added with the low-level API, so that this package validates its own
// arguments and writes its own error text: the generic mcp.AddTool validates
// the arguments itself and answers in words an agent could not tell from ours.
const listServicesOutputSchema = `{"type":"object","properties":{"services":{"type":"array","items":{` +
	`"type":"object","properties":{` +
	`"name":{"type":"string"},` +
	`"title":{"type":"string"},` +
	`"state":{"type":"string"},` +
	`"actors":{"type":"array","items":{"type":"object","properties":{` +
	`"id":{"type":"string"},` +
	`"name":{"type":"string"},` +
	`"relation":{"type":"string"},` +
	`"write":{"type":"boolean","description":"whether this token may write as this identity"}},` +
	`"required":["id","name","relation","write"],"additionalProperties":false}}},` +
	`"required":["name","title","state","actors"],"additionalProperties":false}}},` +
	`"required":["services"],"additionalProperties":false}`

const describeServiceOutputSchema = `{"type":"object","properties":{` +
	`"name":{"type":"string"},` +
	`"title":{"type":"string"},` +
	`"tools":{"type":"array","items":{"type":"object","properties":{` +
	`"name":{"type":"string"},` +
	`"description":{"type":"string"},` +
	`"input_schema":{"type":"object"},` +
	`"output_schema":{"type":"object"},` +
	`"access":{"type":"string","enum":["read","write"],` +
	`"description":"whether the tool reads or changes something on the portal"}},` +
	`"required":["name","description","input_schema","access"],"additionalProperties":false}}},` +
	`"required":["name","title","tools"],"additionalProperties":false}`

func (r *Router) registerTools() {
	r.server.AddTool(&mcp.Tool{
		Name: toolListServices,
		Description: "Lists the services this token may use and, for each, the identities " +
			"it may act as. Each name here is the service argument of the other tools.",
		InputSchema:  json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		OutputSchema: json.RawMessage(listServicesOutputSchema),
	}, r.handleListServices)

	r.server.AddTool(&mcp.Tool{
		Name: toolDescribeService,
		Description: "Describes one service: its tools, what each is for, and the arguments " +
			"it takes. Call a tool with the call tool.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"service":{"type":"string",` +
			`"description":"the service name from list_services"}},"required":["service"],` +
			`"additionalProperties":false}`),
		OutputSchema: json.RawMessage(describeServiceOutputSchema),
	}, r.handleDescribe)

	r.server.AddTool(&mcp.Tool{
		Name: toolCall,
		Description: "Calls one tool of one service, as one of the identities this token is " +
			"granted. The tool and its arguments are those describe_service reports.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"service":{"type":"string","description":"the service name from list_services"},` +
			`"tool":{"type":"string","description":"the tool name from describe_service"},` +
			`"args":{"type":"object","description":"the tool's arguments as describe_service names them"},` +
			`"as":{"type":"string","description":"the identity to act as; the logged-in principal by default"}},` +
			`"required":["service","tool"],"additionalProperties":false}`),
	}, r.handleCall)
}

// listAnswer is the result of list_services.
type listAnswer struct {
	Services []listService `json:"services"`
}

// listService is one service in that result.
type listService struct {
	Name   string      `json:"name"`
	Title  string      `json:"title"`
	State  tara.State  `json:"state"`
	Actors []listActor `json:"actors"`
}

// listActor is one identity of a service: the fields of contracts section 11
// and no others.
type listActor struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Relation string `json:"relation"`
	Write    bool   `json:"write"`
}

// handleListServices lists the services the agent may use, in the order the
// daemon knows them, and of each the identities it is granted.
func (r *Router) handleListServices(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if !r.opt.Store.Healthy() {
		return storageRefusal()
	}
	a, err := r.agentFrom(ctx, req)
	if err != nil {
		return errResult(err)
	}
	// list_services takes no arguments: an argument object with any member in it
	// is refused here rather than silently accepted.
	var args struct{}
	if err := service.DecodeArgs(argsOf(req), &args); err != nil {
		return r.failAudited(a, "denied", "", toolListServices, "", err)
	}

	services := make([]listService, 0, len(r.opt.Services))
	for _, p := range r.opt.Services {
		name := p.Name()
		st, err := r.opt.Broker.Status(name)
		if err != nil {
			// A list that quietly left a service out would lie about what the
			// token may use, so the whole answer is withheld instead.
			r.logError("router: cannot read the status of a service", err)
			return r.failAudited(a, "call", name, toolListServices, "", err)
		}
		principal := principalIDOf(st)
		if !a.mayUse(name, principal) {
			continue
		}
		all, err := r.opt.Broker.Actors(name)
		if err != nil {
			r.logError("router: cannot read the identities of a service", err)
			return r.failAudited(a, "call", name, toolListServices, "", err)
		}
		// The status and the identities are two reads, and the session can be
		// replaced between them: the identities of the principal the session
		// resolves to now must not be handed out under the grant that matched
		// the principal of a moment ago.
		after, err := r.opt.Broker.Status(name)
		if err != nil {
			r.logError("router: cannot read the status of a service", err)
			return r.failAudited(a, "call", name, toolListServices, "", err)
		}
		if principalIDOf(after) != principal {
			continue
		}
		visible := a.visibleActors(name, principal, all)
		actors := make([]listActor, 0, len(visible))
		for _, actor := range visible {
			actors = append(actors, listActor{
				ID:       actor.ID,
				Name:     actor.Name,
				Relation: actor.Relation,
				Write:    a.mayWriteAs(name, principal, actor.ID),
			})
		}
		services = append(services, listService{
			Name:   name,
			Title:  p.Title(),
			State:  st.State,
			Actors: actors,
		})
	}

	// okResult answers its own failures in the result, so the audit records
	// the code of a refused answer instead of "ok".
	answer := listAnswer{Services: services}
	res, _ := okResult(answer)
	if !res.IsError {
		res.StructuredContent = answer
	}
	if err := r.auditEvent(a, "call", "", toolListServices, "", auditOutcome(res)); err != nil {
		return auditRefusal()
	}
	return res, nil
}

// describeAnswer is the result of describe_service.
type describeAnswer struct {
	Name  string         `json:"name"`
	Title string         `json:"title"`
	Tools []describeTool `json:"tools"`
}

// describeTool is one tool in that result. The schemas are embedded as JSON and
// not as strings, so that the agent's client reads a schema.
type describeTool struct {
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"input_schema"`
	OutputSchema json.RawMessage `json:"output_schema,omitempty"`
	Access       string          `json:"access"`
}

// usable finds the provider of a service and reports whether the agent may use
// it. A service that does not exist and one the agent has no grant for are both
// "not usable", and the caller answers them with the same words: the answer
// never discloses which names exist.
func (r *Router) usable(a agent, name string) (service.Provider, string, bool, error) {
	for _, p := range r.opt.Services {
		if p.Name() != name {
			continue
		}
		st, err := r.opt.Broker.Status(name)
		if err != nil {
			return nil, "", false, err
		}
		principalID := principalIDOf(st)
		return p, principalID, a.mayUse(name, principalID), nil
	}
	return nil, "", false, nil
}

// principalIDOf is the id of the principal a status names, and "" when it names
// none.
func principalIDOf(st tara.Status) string {
	if st.Principal == nil {
		return ""
	}
	return st.Principal.ID
}

// handleDescribe describes one service the agent may use: its tools with their
// arguments and results.
func (r *Router) handleDescribe(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if !r.opt.Store.Healthy() {
		return storageRefusal()
	}
	a, err := r.agentFrom(ctx, req)
	if err != nil {
		return errResult(err)
	}
	var in describeArgs
	if err := service.DecodeArgs(argsOf(req), &in); err != nil {
		return r.failAudited(a, "denied", "", toolDescribeService, "", err)
	}
	// The service is a required argument: without one there is nothing to look
	// up, and answering a denial would blame a service the agent never named.
	if in.Service == "" {
		return r.failAudited(a, "denied", "", toolDescribeService, "",
			tara.Errf(tara.CodeBadRequest, "service is required"))
	}

	p, principalID, ok, err := r.usable(a, in.Service)
	if err != nil {
		r.logError("router: cannot read the status of a service", err)
		return r.failAudited(a, "call", in.Service, toolDescribeService, "", err)
	}
	if !ok {
		return r.failAudited(a, "denied", in.Service, toolDescribeService, "",
			tara.Errf(tara.CodeDenied, "no access to this service"))
	}

	tools := make([]describeTool, 0, len(p.Tools()))
	for _, tool := range p.Tools() {
		if !anyGrantMayCall(a, in.Service, principalID, tool) {
			continue
		}
		access := "read"
		if tool.Write {
			access = "write"
		}
		tools = append(tools, describeTool{
			Name:         tool.Name,
			Description:  tool.Description,
			InputSchema:  tool.InputSchema,
			OutputSchema: tool.OutputSchema,
			Access:       access,
		})
	}

	// okResult answers its own failures in the result, so the audit records
	// the code of a refused answer instead of "ok".
	answer := describeAnswer{Name: p.Name(), Title: p.Title(), Tools: tools}
	res, _ := okResult(answer)
	if !res.IsError {
		res.StructuredContent = answer
	}
	if err := r.auditEvent(a, "call", in.Service, toolDescribeService, "", auditOutcome(res)); err != nil {
		return auditRefusal()
	}
	return res, nil
}

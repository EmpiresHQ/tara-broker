package router

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/authn"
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
	`"required":["id","name","relation","write"],"additionalProperties":false}},` +
	`"offers":{"type":"array","items":{"type":"object","properties":{` +
	`"binding":{"type":"string"},` +
	`"provider":{"type":"string"},` +
	`"method":{"type":"string"},` +
	`"input":{"type":"string"},` +
	`"surface":{"type":"string"},` +
	`"stored_push":{"type":"boolean"}},` +
	`"required":["binding","provider","method","input","surface","stored_push"],` +
	`"additionalProperties":false}}},` +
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
	`"description":"whether the tool reads or changes something on the portal"},` +
	`"effect":{"type":"string",` +
	`"description":"the labelled side effect of a read tool, when it has one"}},` +
	`"required":["name","description","input_schema","access"],"additionalProperties":false}}},` +
	`"required":["name","title","tools"],"additionalProperties":false}`

func (r *Router) registerToolsOn(server *mcp.Server) {
	server.AddTool(&mcp.Tool{
		Name: toolListServices,
		Description: "Lists the services this token may use and, for each, the identities " +
			"it may act as. Each name here is the service argument of the other tools.",
		InputSchema:  json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		OutputSchema: json.RawMessage(listServicesOutputSchema),
	}, r.handleListServices)

	server.AddTool(&mcp.Tool{
		Name: toolDescribeService,
		Description: "Describes one service: its tools, what each is for, and the arguments " +
			"it takes. Call a tool with the call tool.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"service":{"type":"string",` +
			`"description":"the service name from list_services"}},"required":["service"],` +
			`"additionalProperties":false}`),
		OutputSchema: json.RawMessage(describeServiceOutputSchema),
	}, r.handleDescribe)

	server.AddTool(&mcp.Tool{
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
	Offers []listOffer `json:"offers,omitempty"`
}

// listOffer is one login offer an eligible agent token may select. It carries
// only the public selection and display capability, never a contact or code.
type listOffer struct {
	Binding    string           `json:"binding"`
	Provider   string           `json:"provider"`
	Method     tara.LoginMethod `json:"method"`
	Input      authn.InputKind  `json:"input"`
	Surface    authn.Surface    `json:"surface"`
	StoredPush bool             `json:"stored_push"`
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
	// A cached request can carry a token whose MayLogin flag or grants were
	// changed after authentication. Recheck the token before advertising
	// login offers or the identities of the token's current grants.
	fresh, ok, rerr := r.reload(a)
	if rerr != nil {
		r.logError("router: cannot check the token", rerr)
		return r.failAudited(a, "call", "", toolListServices, "",
			tara.Errf(tara.CodeStorage, "could not check the token"))
	}
	if !ok {
		return r.failAudited(a, "denied", "", toolListServices, "",
			tara.Errf(tara.CodeDenied, "unauthenticated"))
	}
	a = fresh
	offersEligible := a.mayLogin && r.opt.Live != nil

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
		principal := st.PrincipalID()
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
		if after.PrincipalID() != principal {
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
		var offers []listOffer
		if offersEligible && st.State != tara.StateDisabled {
			allowed, cerr := r.opt.Store.CanLogin(a.tokenID, name, principal)
			if cerr != nil {
				r.logError("router: cannot check the login authorization", cerr)
				return r.failAudited(a, "call", name, toolListServices, "",
					tara.Errf(tara.CodeStorage, "could not check the login authorization"))
			}
			if allowed {
				offers = eligibleToolOffers(st.Offers)
			}
		}
		services = append(services, listService{
			Name:   name,
			Title:  p.Title(),
			State:  st.State,
			Actors: actors,
			Offers: offers,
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

// eligibleToolOffers lists the offers an agent may actually select, in the
// portal's order: no local card, widget or redirect, and no method that needs
// caller-supplied contact inputs unless it is a supported stored push.
func eligibleToolOffers(offers []authn.Offer) []listOffer {
	var out []listOffer
	for _, o := range offers {
		if !agentToolLoginOffer(o) {
			continue
		}
		out = append(out, listOffer{
			Binding:    o.Binding,
			Provider:   o.Provider,
			Method:     o.Method,
			Input:      o.Input,
			Surface:    o.Surface,
			StoredPush: o.StoredPush,
		})
	}
	return out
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
	Effect       string          `json:"effect,omitempty"`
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

	p, principalID, found, err := r.serviceAccess(in.Service)
	if err != nil {
		r.logError("router: cannot read the status of a service", err)
		return r.failAudited(a, "call", in.Service, toolDescribeService, "", err)
	}
	if !found || !a.mayUse(in.Service, principalID) {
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
			InputSchema:  publishedInputSchema(tool),
			OutputSchema: tool.OutputSchema,
			Access:       access,
			Effect:       tool.Effect,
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

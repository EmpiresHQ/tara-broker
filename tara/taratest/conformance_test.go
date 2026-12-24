package taratest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The tiny provider below is the smallest service a plugin can be: one tool
// and two endpoints — an agent-readable GET the tool reads, and a
// state-changing GET that Refresh and Switch use (one endpoint cannot be
// both). Its answers and its status mapping follow docs/service-contract.md,
// so it must pass the whole conformance suite.

const (
	// tinyData is the answer of the data endpoint. It carries the principal,
	// the current subject and the actor list, so one body serves every
	// service method of the tiny provider.
	tinyData = `{"id":"R-1","expiresAt":"2026-01-01T13:00:00Z","principal":"` + conformancePrincipal + `","current":"` + conformancePrincipal + `","actors":[` +
		`{"id":"` + conformancePrincipal + `","name":"Mari","kind":"person","relation":"SELF"},` +
		`{"id":"` + conformanceChild + `","name":"Jüri","kind":"person","relation":"CHILD1"}]}`
	// tinyRefreshed is the answer of the refresh endpoint.
	tinyRefreshed = `{"expiresAt":"2026-01-01T14:00:00Z"}`
)

// tinyDoc is the document the tiny provider reads from its data endpoint.
type tinyDoc struct {
	ID        string      `json:"id"`
	ExpiresAt string      `json:"expiresAt"`
	Principal string      `json:"principal"`
	Current   string      `json:"current"`
	Actors    []tinyActor `json:"actors"`
}

// tinyActor is one actor in a tinyDoc.
type tinyActor struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Relation string `json:"relation"`
}

// tinyProvider is a correct plugin: tara.Service, tara.IdentityService and
// service.Provider.
type tinyProvider struct{}

var (
	_ service.Provider     = tinyProvider{}
	_ tara.IdentityService = tinyProvider{}
)

func (tinyProvider) Name() string         { return "tiny" }
func (tinyProvider) Title() string        { return "Tiny portal" }
func (tinyProvider) Origin() string       { return "https://tiny.test" }
func (tinyProvider) LoginStart() string   { return "https://tiny.test/login" }
func (tinyProvider) LoginHosts() []string { return nil }

func (tinyProvider) Endpoints() []tara.Endpoint {
	return []tara.Endpoint{
		{Name: "data", Method: "GET", Path: "/api/data", AgentReadable: true},
		{Name: "refresh", Method: "GET", Path: "/api/refresh", StateChanging: true},
	}
}

// recordTool is the tool of the tiny provider: it reads the data endpoint and
// projects the one field it promises.
func recordTool() service.Tool {
	return service.Tool{
		Name:         "record",
		Description:  "Reads one record from the tiny portal.",
		InputSchema:  json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"id":{"type":"string","description":"Identifier of the record"}}}`),
		OutputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"id":{"type":"string"}}}`),
		Handler:      handleRecord,
	}
}

func (tinyProvider) Tools() []service.Tool { return []service.Tool{recordTool()} }

// handleRecord is the correct handler: strict arguments, the status mapping of
// the service contract and a projection instead of the portal body.
func handleRecord(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if in.ID == "" {
		return nil, tara.Errf(tara.CodeBadRequest, "id is required")
	}
	doc, err := requestDoc(ctx, op.Client, nil)
	if err != nil {
		return nil, err
	}
	return recordResult(doc), nil
}

// recordResult is the projection of the tool: one field.
func recordResult(doc tinyDoc) any {
	return map[string]string{"id": doc.ID}
}

// requestDoc sends one request to the data endpoint and applies the status
// mapping of the service contract to the answer.
func requestDoc(ctx context.Context, c tara.Client, header http.Header) (tinyDoc, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "data", Header: header})
	if err != nil {
		return tinyDoc{}, err
	}
	return docFromResponse(resp)
}

// docFromResponse applies the status mapping and decodes a 2xx answer.
func docFromResponse(resp *tara.Response) (tinyDoc, error) {
	switch {
	case resp.Status == 401, resp.Status == 403:
		return tinyDoc{}, tara.ErrMaybeExpired
	case resp.Status < 200 || resp.Status >= 300:
		return tinyDoc{}, tara.Errf(tara.CodeUpstream, "unexpected portal status %d", resp.Status)
	}
	var doc tinyDoc
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		return tinyDoc{}, tara.Errf(tara.CodeUpstream, "malformed portal answer")
	}
	return doc, nil
}

// expiryFrom reads the expiry of a 2xx answer.
func expiryFrom(body []byte) (time.Time, error) {
	var doc tinyDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		return time.Time{}, tara.Errf(tara.CodeUpstream, "malformed portal answer")
	}
	expiry, err := time.Parse(time.RFC3339, doc.ExpiresAt)
	if err != nil {
		return time.Time{}, tara.Errf(tara.CodeUpstream, "malformed expiry")
	}
	return expiry, nil
}

// actorByID turns the document's actor with that id into an Actor.
func actorByID(doc tinyDoc, id string) tara.Actor {
	for _, a := range doc.Actors {
		if a.ID == id {
			return tara.Actor{ID: a.ID, Name: a.Name, Kind: a.Kind, Relation: a.Relation}
		}
	}
	return tara.Actor{ID: id}
}

// Liveness is the authority on expiry, as the service contract requires.
func (tinyProvider) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "data"})
	if err != nil {
		return time.Time{}, err
	}
	return tinyProvider{}.livenessAnswer(resp)
}

// livenessAnswer maps a liveness answer as the service contract's status table
// says. The broken variants below reuse it after changing one rule.
func (tinyProvider) livenessAnswer(resp *tara.Response) (time.Time, error) {
	switch {
	case resp.Status == 401:
		return time.Time{}, tara.ErrExpired
	case resp.Status == 403:
		return time.Time{}, tara.ErrMaybeExpired
	case resp.Status < 200 || resp.Status >= 300:
		return time.Time{}, tara.Errf(tara.CodeUpstream, "unexpected portal status %d", resp.Status)
	}
	return expiryFrom(resp.Body)
}

func (tinyProvider) Refresh(ctx context.Context, c tara.Client) (time.Time, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "refresh"})
	if err != nil {
		return time.Time{}, err
	}
	switch {
	case resp.Status == 401, resp.Status == 403:
		return time.Time{}, tara.ErrMaybeExpired
	case resp.Status < 200 || resp.Status >= 300:
		return time.Time{}, tara.Errf(tara.CodeUpstream, "unexpected portal status %d", resp.Status)
	}
	return expiryFrom(resp.Body)
}

func (tinyProvider) CompleteLogin(ctx context.Context, c tara.Client) (tara.Actor, time.Time, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "data"})
	if err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	doc, err := docFromResponse(resp)
	if err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	expiry, err := expiryFrom(resp.Body)
	if err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	return actorByID(doc, doc.Principal), expiry, nil
}

func (tinyProvider) Current(ctx context.Context, c tara.Client) (tara.Actor, error) {
	doc, err := requestDoc(ctx, c, nil)
	if err != nil {
		return tara.Actor{}, err
	}
	return actorByID(doc, doc.Current), nil
}

func (tinyProvider) Switch(ctx context.Context, c tara.Client, id string) (tara.SwitchResult, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "refresh"})
	if err != nil {
		return tara.SwitchAmbiguous, err
	}
	return tinyProvider{}.switchAnswer(resp)
}

// switchAnswer maps a switch answer as the service contract's status table
// says. The broken variants below reuse it after changing one rule.
func (tinyProvider) switchAnswer(resp *tara.Response) (tara.SwitchResult, error) {
	switch {
	case resp.Status == 401, resp.Status == 403:
		return tara.SwitchAmbiguous, tara.ErrMaybeExpired
	case resp.Status == 400, resp.Status == 406, resp.Status == 415:
		return tara.SwitchProtocol, nil
	case resp.Status == 404:
		return tara.SwitchDenied, nil
	case resp.Status >= 200 && resp.Status < 300:
		return tara.SwitchApplied, nil
	}
	return tara.SwitchAmbiguous, tara.Errf(tara.CodeUpstream, "unexpected portal status %d", resp.Status)
}

func (tinyProvider) ListActors(ctx context.Context, c tara.Client) ([]tara.Actor, error) {
	doc, err := requestDoc(ctx, c, nil)
	if err != nil {
		return nil, err
	}
	actors := make([]tara.Actor, 0, len(doc.Actors))
	for _, a := range doc.Actors {
		actors = append(actors, tara.Actor{ID: a.ID, Name: a.Name, Kind: a.Kind, Relation: a.Relation})
	}
	return actors, nil
}

// goodCases and goodIdentity are what the correct provider is checked with.
func goodCases() []ToolCase {
	return []ToolCase{{
		Name:      "one",
		Tool:      "record",
		Args:      `{"id":"R-1"}`,
		Responses: map[string]string{"data": tinyData},
	}}
}

func goodIdentity() IdentityCase {
	return IdentityCase{
		PrincipalID: conformancePrincipal,
		ChildID:     conformanceChild,
		Responses: map[string]string{
			"data":    tinyData,
			"refresh": tinyRefreshed,
		},
	}
}

// --- broken providers, one per row of the suite's table ---

// badDeclarations breaks the declaration rules: an endpoint path has no
// leading slash. Its name and title are valid, so only tara.ValidateService
// can find this.
type badDeclarations struct{ tinyProvider }

func (badDeclarations) Endpoints() []tara.Endpoint {
	endpoints := tinyProvider{}.Endpoints()
	endpoints[0].Path = "api/data"
	return endpoints
}

// badServiceName is a provider whose name is not lower case.
type badServiceName struct{ tinyProvider }

func (badServiceName) Name() string { return "Tiny" }

// badTitle has no title.
type badTitle struct{ tinyProvider }

func (badTitle) Title() string { return "" }

// badToolsNames offers a second tool without a conformance case.
type badToolsNames struct{ tinyProvider }

func (badToolsNames) Tools() []service.Tool {
	extra := service.Tool{
		Name:        "extra",
		Description: "A tool the identity case does not cover.",
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`),
		Handler: func(context.Context, *tara.Op, json.RawMessage) (any, error) {
			return map[string]string{}, nil
		},
	}
	return []service.Tool{recordTool(), extra}
}

// badToolName adds a tool whose name does not match the pattern.
type badToolName struct{ tinyProvider }

func (badToolName) Tools() []service.Tool {
	bad := recordTool()
	bad.Name = "Record"
	return []service.Tool{recordTool(), bad}
}

// badToolSchema leaves "additionalProperties" out of the input schema.
type badToolSchema struct{ tinyProvider }

func (badToolSchema) Tools() []service.Tool {
	tool := recordTool()
	tool.InputSchema = json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"Identifier of the record"}}}`)
	return []service.Tool{tool}
}

// badToolDescription leaves the description empty.
type badToolDescription struct{ tinyProvider }

func (badToolDescription) Tools() []service.Tool {
	tool := recordTool()
	tool.Description = ""
	return []service.Tool{tool}
}

// badDuplicateTools offers the same tool twice.
type badDuplicateTools struct{ tinyProvider }

func (badDuplicateTools) Tools() []service.Tool {
	return []service.Tool{recordTool(), recordTool()}
}

// badToolOutputSchema declares a result schema that is not an object.
type badToolOutputSchema struct{ tinyProvider }

func (badToolOutputSchema) Tools() []service.Tool {
	tool := recordTool()
	tool.OutputSchema = json.RawMessage(`{"type":"array"}`)
	return []service.Tool{tool}
}

// badToolWhitespaceSchema declares an output schema that is only whitespace.
type badToolWhitespaceSchema struct{ tinyProvider }

func (badToolWhitespaceSchema) Tools() []service.Tool {
	tool := recordTool()
	tool.OutputSchema = json.RawMessage("   ")
	return []service.Tool{tool}
}

// badCaseOK answers with the portal body itself, which the ok step forbids.
type badCaseOK struct{ tinyProvider }

func (badCaseOK) Tools() []service.Tool {
	tool := recordTool()
	tool.Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct {
			ID string `json:"id"`
		}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		resp, err := op.Client.Do(ctx, tara.Request{Endpoint: "data"})
		if err != nil {
			return nil, err
		}
		if _, err := docFromResponse(resp); err != nil {
			return nil, err
		}
		var body any
		if err := json.Unmarshal(resp.Body, &body); err != nil {
			return nil, tara.Errf(tara.CodeUpstream, "malformed portal answer")
		}
		return body, nil
	}
	return []service.Tool{tool}
}

// badCaseTooLarge returns a result above the size the suite allows.
type badCaseTooLarge struct{ tinyProvider }

func (badCaseTooLarge) Tools() []service.Tool {
	tool := recordTool()
	tool.Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct {
			ID string `json:"id"`
		}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		doc, err := requestDoc(ctx, op.Client, nil)
		if err != nil {
			return nil, err
		}
		return map[string]string{"id": doc.ID, "pad": strings.Repeat("x", tara.ResultLimit)}, nil
	}
	return []service.Tool{tool}
}

// badUnknownArgument ignores its arguments instead of refusing an unknown one.
type badUnknownArgument struct{ tinyProvider }

func (badUnknownArgument) Tools() []service.Tool {
	tool := recordTool()
	tool.Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		doc, err := requestDoc(ctx, op.Client, nil)
		if err != nil {
			return nil, err
		}
		return recordResult(doc), nil
	}
	return []service.Tool{tool}
}

// badUnauthorized treats a 401 as an ordinary answer.
type badUnauthorized struct{ tinyProvider }

func (badUnauthorized) Tools() []service.Tool {
	tool := recordTool()
	tool.Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct {
			ID string `json:"id"`
		}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		resp, err := op.Client.Do(ctx, tara.Request{Endpoint: "data"})
		if err != nil {
			return nil, err
		}
		if resp.Status == 401 {
			return map[string]string{}, nil
		}
		doc, err := docFromResponse(resp)
		if err != nil {
			return nil, err
		}
		return recordResult(doc), nil
	}
	return []service.Tool{tool}
}

// badForbidden treats a 403 as an ordinary answer.
type badForbidden struct{ tinyProvider }

func (badForbidden) Tools() []service.Tool {
	tool := recordTool()
	tool.Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct {
			ID string `json:"id"`
		}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		resp, err := op.Client.Do(ctx, tara.Request{Endpoint: "data"})
		if err != nil {
			return nil, err
		}
		if resp.Status == 403 {
			return map[string]string{}, nil
		}
		doc, err := docFromResponse(resp)
		if err != nil {
			return nil, err
		}
		return recordResult(doc), nil
	}
	return []service.Tool{tool}
}

// badServerError repeats the portal body in its error.
type badServerError struct{ tinyProvider }

func (badServerError) Tools() []service.Tool {
	tool := recordTool()
	tool.Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct {
			ID string `json:"id"`
		}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		resp, err := op.Client.Do(ctx, tara.Request{Endpoint: "data"})
		if err != nil {
			return nil, err
		}
		if resp.Status >= 500 {
			return nil, tara.Errf(tara.CodeUpstream, "portal said %s", resp.Body)
		}
		doc, err := docFromResponse(resp)
		if err != nil {
			return nil, err
		}
		return recordResult(doc), nil
	}
	return []service.Tool{tool}
}

// badServerErrorPrefix repeats only the start of the portal body in its error.
type badServerErrorPrefix struct{ tinyProvider }

func (badServerErrorPrefix) Tools() []service.Tool {
	tool := recordTool()
	tool.Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct {
			ID string `json:"id"`
		}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		resp, err := op.Client.Do(ctx, tara.Request{Endpoint: "data"})
		if err != nil {
			return nil, err
		}
		if resp.Status >= 500 {
			return nil, tara.Errf(tara.CodeUpstream, "portal said CONFORMANCE-MARKER")
		}
		doc, err := docFromResponse(resp)
		if err != nil {
			return nil, err
		}
		return recordResult(doc), nil
	}
	return []service.Tool{tool}
}

// badTransport loses the client's error instead of passing it on.
type badTransport struct{ tinyProvider }

func (badTransport) Tools() []service.Tool {
	tool := recordTool()
	tool.Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct {
			ID string `json:"id"`
		}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		resp, err := op.Client.Do(ctx, tara.Request{Endpoint: "data"})
		if err != nil {
			return nil, tara.Errf(tara.CodeUpstream, "request failed")
		}
		doc, err := docFromResponse(resp)
		if err != nil {
			return nil, err
		}
		return recordResult(doc), nil
	}
	return []service.Tool{tool}
}

// badGarbage hides a malformed answer instead of reporting it.
type badGarbage struct{ tinyProvider }

func (badGarbage) Tools() []service.Tool {
	tool := recordTool()
	tool.Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct {
			ID string `json:"id"`
		}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		resp, err := op.Client.Do(ctx, tara.Request{Endpoint: "data"})
		if err != nil {
			return nil, err
		}
		if resp.Status < 200 || resp.Status >= 300 {
			_, err := docFromResponse(resp)
			return nil, err
		}
		var doc tinyDoc
		if err := json.Unmarshal(resp.Body, &doc); err != nil {
			return nil, nil // the broken part: a malformed answer is hidden
		}
		return recordResult(doc), nil
	}
	return []service.Tool{tool}
}

// badSubject names the principal in a request header.
type badSubject struct{ tinyProvider }

func (badSubject) Tools() []service.Tool {
	tool := recordTool()
	tool.Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct {
			ID string `json:"id"`
		}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		header := http.Header{"x-upp-personal-code": []string{op.Principal.ID}}
		doc, err := requestDoc(ctx, op.Client, header)
		if err != nil {
			return nil, err
		}
		return recordResult(doc), nil
	}
	return []service.Tool{tool}
}

// badStateless keeps the first subject and keeps using it.
type badStateless struct {
	tinyProvider
	first string
}

func (b *badStateless) Tools() []service.Tool {
	tool := recordTool()
	tool.Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct {
			ID string `json:"id"`
		}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		if b.first == "" {
			b.first = op.Subject.ID
		}
		header := http.Header{"x-upp-personal-code": []string{b.first}}
		doc, err := requestDoc(ctx, op.Client, header)
		if err != nil {
			return nil, err
		}
		return recordResult(doc), nil
	}
	return []service.Tool{tool}
}

// badStatelessNoSecondRequest sends a request only for the first subject: the
// second run answers from nothing.
type badStatelessNoSecondRequest struct{ tinyProvider }

func (badStatelessNoSecondRequest) Tools() []service.Tool {
	tool := recordTool()
	tool.Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct {
			ID string `json:"id"`
		}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		if op.Subject.ID != conformanceSubject {
			return map[string]string{"id": ""}, nil
		}
		doc, err := requestDoc(ctx, op.Client, nil)
		if err != nil {
			return nil, err
		}
		return recordResult(doc), nil
	}
	return []service.Tool{tool}
}

// badStatelessInTools keeps the first subject in the closure Tools builds. A
// suite that asks Tools again for the second run gets a fresh closure and
// cannot see the leak.
type badStatelessInTools struct{ tinyProvider }

func (badStatelessInTools) Tools() []service.Tool {
	tool := recordTool()
	var first string
	tool.Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct {
			ID string `json:"id"`
		}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		if first == "" {
			first = op.Subject.ID
		}
		header := http.Header{"x-upp-personal-code": []string{first}}
		doc, err := requestDoc(ctx, op.Client, header)
		if err != nil {
			return nil, err
		}
		return recordResult(doc), nil
	}
	return []service.Tool{tool}
}

// badLivenessExpiry reports an expiry that is not in the future of the fixed
// now; its status mapping is correct.
type badLivenessExpiry struct{ tinyProvider }

func (badLivenessExpiry) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "data"})
	if err != nil {
		return time.Time{}, err
	}
	if resp.Status >= 200 && resp.Status < 300 {
		return fakeNow, nil
	}
	return tinyProvider{}.livenessAnswer(resp)
}

// badLivenessZero reports a live check without any expiry time, which is only
// allowed when the declared policy has an estimate.
type badLivenessZero struct{ tinyProvider }

func (badLivenessZero) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "data"})
	if err != nil {
		return time.Time{}, err
	}
	if resp.Status >= 200 && resp.Status < 300 {
		return time.Time{}, nil
	}
	return tinyProvider{}.livenessAnswer(resp)
}

// badLiveness401 hides a dead session.
type badLiveness401 struct{ tinyProvider }

func (badLiveness401) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "data"})
	if err != nil {
		return time.Time{}, err
	}
	if resp.Status == 401 {
		return fakeNow.Add(time.Hour), nil
	}
	return tinyProvider{}.livenessAnswer(resp)
}

// badLiveness403 hides a refused liveness check.
type badLiveness403 struct{ tinyProvider }

func (badLiveness403) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "data"})
	if err != nil {
		return time.Time{}, err
	}
	if resp.Status == 403 {
		return fakeNow.Add(time.Hour), nil
	}
	return tinyProvider{}.livenessAnswer(resp)
}

// badLiveness500 calls a portal failure a live session.
type badLiveness500 struct{ tinyProvider }

func (badLiveness500) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "data"})
	if err != nil {
		return time.Time{}, err
	}
	if resp.Status >= 500 {
		return fakeNow.Add(time.Hour), nil
	}
	return tinyProvider{}.livenessAnswer(resp)
}

// badRefresh makes no request at all.
type badRefresh struct{ tinyProvider }

func (badRefresh) Refresh(context.Context, tara.Client) (time.Time, error) {
	return fakeNow.Add(time.Hour), nil
}

// badCompleteLogin reports somebody else as the principal.
type badCompleteLogin struct{ tinyProvider }

func (badCompleteLogin) CompleteLogin(context.Context, tara.Client) (tara.Actor, time.Time, error) {
	return tara.Actor{ID: "PRIN-00000000", Name: "Nobody", Kind: "person", Relation: "SELF"},
		fakeNow.Add(time.Hour), nil
}

// badCurrent names another actor as the subject.
type badCurrent struct{ tinyProvider }

func (badCurrent) Current(context.Context, tara.Client) (tara.Actor, error) {
	return tara.Actor{ID: conformanceChild, Name: "Jüri", Kind: "person", Relation: "CHILD1"}, nil
}

// badCurrent401 reports a live session where the portal said 401.
type badCurrent401 struct{ tinyProvider }

func (badCurrent401) Current(ctx context.Context, c tara.Client) (tara.Actor, error) {
	actor, err := tinyProvider{}.Current(ctx, c)
	if errors.Is(err, tara.ErrMaybeExpired) {
		return actor, nil
	}
	return actor, err
}

// badSwitch500 calls a portal failure an applied switch.
type badSwitch500 struct{ tinyProvider }

func (badSwitch500) Switch(ctx context.Context, c tara.Client, id string) (tara.SwitchResult, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "refresh"})
	if err != nil {
		return tara.SwitchAmbiguous, err
	}
	if resp.Status >= 500 {
		return tara.SwitchApplied, nil
	}
	return tinyProvider{}.switchAnswer(resp)
}

// badSwitchTransport calls a broken connection an applied switch.
type badSwitchTransport struct{ tinyProvider }

func (badSwitchTransport) Switch(ctx context.Context, c tara.Client, id string) (tara.SwitchResult, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "refresh"})
	if err != nil {
		return tara.SwitchApplied, nil
	}
	return tinyProvider{}.switchAnswer(resp)
}

// badSwitch401 calls a refused switch an applied one.
type badSwitch401 struct{ tinyProvider }

func (badSwitch401) Switch(ctx context.Context, c tara.Client, id string) (tara.SwitchResult, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "refresh"})
	if err != nil {
		return tara.SwitchAmbiguous, err
	}
	if resp.Status == 401 {
		return tara.SwitchApplied, nil
	}
	return tinyProvider{}.switchAnswer(resp)
}

// badSwitchTwice asks the portal twice.
type badSwitchTwice struct{ tinyProvider }

func (badSwitchTwice) Switch(ctx context.Context, c tara.Client, id string) (tara.SwitchResult, error) {
	if _, err := c.Do(ctx, tara.Request{Endpoint: "refresh"}); err != nil {
		return tara.SwitchAmbiguous, err
	}
	resp, err := c.Do(ctx, tara.Request{Endpoint: "refresh"})
	if err != nil {
		return tara.SwitchAmbiguous, err
	}
	return tinyProvider{}.switchAnswer(resp)
}

// badSwitch500NoError reports the ambiguous result of a 500 without the
// upstream error that goes with it.
type badSwitch500NoError struct{ tinyProvider }

func (badSwitch500NoError) Switch(ctx context.Context, c tara.Client, id string) (tara.SwitchResult, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "refresh"})
	if err != nil {
		return tara.SwitchAmbiguous, err
	}
	if resp.Status >= 500 {
		return tara.SwitchAmbiguous, nil
	}
	return tinyProvider{}.switchAnswer(resp)
}

// badSwitch500WrongCode reports the ambiguous result of a 500 with an error of
// another code.
type badSwitch500WrongCode struct{ tinyProvider }

func (badSwitch500WrongCode) Switch(ctx context.Context, c tara.Client, id string) (tara.SwitchResult, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "refresh"})
	if err != nil {
		return tara.SwitchAmbiguous, err
	}
	if resp.Status >= 500 {
		return tara.SwitchAmbiguous, tara.Errf(tara.CodeBadRequest, "wrong code")
	}
	return tinyProvider{}.switchAnswer(resp)
}

// badSwitch500WrongResult calls a portal failure a protocol problem.
type badSwitch500WrongResult struct{ tinyProvider }

func (badSwitch500WrongResult) Switch(ctx context.Context, c tara.Client, id string) (tara.SwitchResult, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "refresh"})
	if err != nil {
		return tara.SwitchAmbiguous, err
	}
	if resp.Status >= 500 {
		return tara.SwitchProtocol, tara.Errf(tara.CodeUpstream, "unexpected portal status %d", resp.Status)
	}
	return tinyProvider{}.switchAnswer(resp)
}

// badSwitchTransportNoError reports the ambiguous result of a broken
// connection without the transport error.
type badSwitchTransportNoError struct{ tinyProvider }

func (badSwitchTransportNoError) Switch(ctx context.Context, c tara.Client, id string) (tara.SwitchResult, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "refresh"})
	if err != nil {
		return tara.SwitchAmbiguous, nil
	}
	return tinyProvider{}.switchAnswer(resp)
}

// badSwitchTransportPlainError replaces the transport error with an upstream
// error that does not wrap it.
type badSwitchTransportPlainError struct{ tinyProvider }

func (badSwitchTransportPlainError) Switch(ctx context.Context, c tara.Client, id string) (tara.SwitchResult, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "refresh"})
	if err != nil {
		return tara.SwitchAmbiguous, tara.Errf(tara.CodeUpstream, "request failed")
	}
	return tinyProvider{}.switchAnswer(resp)
}

// badSwitchTransportWrongResult calls a broken connection an applied switch.
type badSwitchTransportWrongResult struct{ tinyProvider }

func (badSwitchTransportWrongResult) Switch(ctx context.Context, c tara.Client, id string) (tara.SwitchResult, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "refresh"})
	if err != nil {
		return tara.SwitchApplied, err
	}
	return tinyProvider{}.switchAnswer(resp)
}

// badSwitch401Applied calls a refused switch applied and still reports the
// error, which the result/error pair of the contract forbids.
type badSwitch401Applied struct{ tinyProvider }

func (badSwitch401Applied) Switch(ctx context.Context, c tara.Client, id string) (tara.SwitchResult, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "refresh"})
	if err != nil {
		return tara.SwitchAmbiguous, err
	}
	if resp.Status == 401 {
		return tara.SwitchApplied, tara.ErrMaybeExpired
	}
	return tinyProvider{}.switchAnswer(resp)
}

// badSwitch401PlainError answers a refused switch with an error of another
// kind.
type badSwitch401PlainError struct{ tinyProvider }

func (badSwitch401PlainError) Switch(ctx context.Context, c tara.Client, id string) (tara.SwitchResult, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "refresh"})
	if err != nil {
		return tara.SwitchAmbiguous, err
	}
	if resp.Status == 401 {
		return tara.SwitchAmbiguous, tara.Errf(tara.CodeUpstream, "wrong error")
	}
	return tinyProvider{}.switchAnswer(resp)
}

// badSwitchEndpoint sends the switch to an endpoint that is not
// state-changing.
type badSwitchEndpoint struct{ tinyProvider }

func (badSwitchEndpoint) Switch(ctx context.Context, c tara.Client, id string) (tara.SwitchResult, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "data"})
	if err != nil {
		return tara.SwitchAmbiguous, err
	}
	return tinyProvider{}.switchAnswer(resp)
}

// badListActors does not put the principal first.
type badListActors struct{ tinyProvider }

func (badListActors) ListActors(context.Context, tara.Client) ([]tara.Actor, error) {
	return []tara.Actor{
		{ID: conformanceChild, Name: "Jüri", Kind: "person", Relation: "CHILD1"},
		{ID: conformancePrincipal, Name: "Mari", Kind: "person", Relation: "SELF"},
	}, nil
}

// storedQueryTool is the one stored read descriptor of a synthetic care
// source: a pure CareQuery decoder with the section 11 bounds.
func storedQueryTool() service.Tool {
	return service.Tool{
		Name:        "care_team",
		Description: "Returns the stored family doctor evidence.",
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"before":{"type":"integer","description":"Exclusive history cursor."},"limit":{"type":"integer","description":"Whole routes to return."}}}`),
		StoredRead:  "care_team",
		Handler:     handleStoredQuery,
	}
}

// newStoredQuery is the contract decoder of the stored care query: it
// distinguishes omitted fields from explicit zero values.
func newStoredQuery(args json.RawMessage) (service.CareQuery, error) {
	var q service.CareQuery
	if err := service.DecodeArgs(args, &q); err != nil {
		return service.CareQuery{}, err
	}
	bad := func() (service.CareQuery, error) {
		return service.CareQuery{}, tara.Errf(tara.CodeBadRequest, "invalid arguments")
	}
	hasBefore, hasLimit := false, false
	body := strings.TrimSpace(string(args))
	if body != "" && body != "null" {
		var members map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &members); err != nil || members == nil {
			return bad()
		}
		_, hasBefore = members["before"]
		_, hasLimit = members["limit"]
	}
	if hasBefore {
		if q.Before <= 0 {
			return bad()
		}
	} else {
		q.Before = 0
	}
	if hasLimit {
		if q.Limit < 1 || q.Limit > 20 {
			return bad()
		}
	} else {
		q.Limit = 5
	}
	return q, nil
}

// oldStoredQuery is the previous decoder that accepts explicit zero values.
func oldStoredQuery(args json.RawMessage) (service.CareQuery, error) {
	var q service.CareQuery
	if err := service.DecodeArgs(args, &q); err != nil {
		return service.CareQuery{}, err
	}
	if q.Before < 0 || q.Limit < 0 || q.Limit > 20 {
		return service.CareQuery{}, tara.Errf(tara.CodeBadRequest, "invalid arguments")
	}
	if q.Limit == 0 {
		q.Limit = 5
	}
	return q, nil
}

// handleStoredQuery is a pure stored query decoder: it never touches an
// operation or a client.
func handleStoredQuery(_ context.Context, _ *tara.Op, args json.RawMessage) (any, error) {
	q, err := newStoredQuery(args)
	if err != nil {
		return nil, err
	}
	return q, nil
}

// badExplicitZeroProvider still decodes explicit zero cursor and page size as
// omitted values.
type badExplicitZeroProvider struct{ storedProvider }

func (badExplicitZeroProvider) Tools() []service.Tool {
	tool := storedQueryTool()
	tool.Handler = func(_ context.Context, _ *tara.Op, args json.RawMessage) (any, error) {
		q, err := oldStoredQuery(args)
		if err != nil {
			return nil, err
		}
		return q, nil
	}
	return []service.Tool{recordTool(), tool}
}

// badEmptyClientProvider uses an optional reporter only when the arguments are
// empty, which a stored handler must never do.
type badEmptyClientProvider struct{ storedProvider }

func (badEmptyClientProvider) Tools() []service.Tool {
	tool := storedQueryTool()
	tool.Handler = func(_ context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		q, err := newStoredQuery(args)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(string(args)) == "" && op != nil && op.Client != nil {
			_ = tara.ReportSelf(op.Client, tara.Actor{ID: "P-1", Name: "Person", Kind: "person", Relation: "SELF"}, "")
		}
		return q, nil
	}
	return []service.Tool{recordTool(), tool}
}

// badMalformedClientProvider uses the client only after malformed bounded
// arguments, before returning the fixed bad_request.
type badMalformedClientProvider struct{ storedProvider }

func (badMalformedClientProvider) Tools() []service.Tool {
	tool := storedQueryTool()
	tool.Handler = func(_ context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		q, err := newStoredQuery(args)
		if err != nil {
			var decoded service.CareQuery
			if service.DecodeArgs(args, &decoded) == nil && op != nil && op.Client != nil {
				_ = tara.ReportCare(op.Client, tara.CareData{GPCode: "G1", PracticeReg: "00000001"})
			}
			return nil, err
		}
		return q, nil
	}
	return []service.Tool{recordTool(), tool}
}

// storedProvider is a correct tiny provider that also implements CareSource
// and offers one stored read.
type storedProvider struct{ tinyProvider }

var _ tara.CareSource = storedProvider{}

func (storedProvider) ReadCare(context.Context, *tara.Op) (tara.CareData, error) {
	return tara.CareData{}, nil
}

func (storedProvider) Tools() []service.Tool {
	return []service.Tool{recordTool(), storedQueryTool()}
}

func careToolCase() ToolCase {
	return ToolCase{Name: "care", Tool: "care_team", Args: `{"before":7,"limit":3}`, Responses: map[string]string{}}
}

func storedCases() []ToolCase {
	return append(goodCases(), careToolCase())
}

// badSecondStoredProvider offers a second stored read: a second way around
// the ordinary HTTP path.
type badSecondStoredProvider struct{ storedProvider }

func (badSecondStoredProvider) Tools() []service.Tool {
	second := storedQueryTool()
	second.Name = "care_team_extra"
	second.StoredRead = "care_team_extra"
	return []service.Tool{recordTool(), storedQueryTool(), second}
}

func secondStoredCases() []ToolCase {
	return append(storedCases(), ToolCase{
		Name: "care-extra", Tool: "care_team_extra", Args: `{"limit":2}`, Responses: map[string]string{},
	})
}

// badBypassProvider offers a stored read without being the care source.
type badBypassProvider struct{ tinyProvider }

func (badBypassProvider) Tools() []service.Tool {
	return []service.Tool{recordTool(), storedQueryTool()}
}

// badStoredQueryProvider normalizes the default page size but does not
// enforce the bounds, so it accepts a malformed query.
type badStoredQueryProvider struct{ storedProvider }

func (badStoredQueryProvider) Tools() []service.Tool {
	tool := storedQueryTool()
	tool.Handler = func(_ context.Context, _ *tara.Op, args json.RawMessage) (any, error) {
		var q service.CareQuery
		if err := service.DecodeArgs(args, &q); err != nil {
			return nil, err
		}
		if q.Limit == 0 {
			q.Limit = 5
		}
		return q, nil
	}
	return []service.Tool{recordTool(), tool}
}

// --- the tests ---

// onlyRow runs the suite on p and requires that the only subtest it fails is
// want: a broken provider violates exactly one row.
func onlyRow(t *testing.T, p service.Provider, want string) {
	t.Helper()
	onlyRows(t, p, goodCases(), want)
}

// onlyRowWithCases is onlyRow with the cases the test chooses.
func onlyRowWithCases(t *testing.T, p service.Provider, cases []ToolCase, want string) {
	t.Helper()
	onlyRows(t, p, cases, want)
}

// onlyRows is onlyRow for a provider whose fault shows up in more than one
// row. A handler that breaks the ok step also breaks both runs of the
// stateless row, because stateless holds each run to the ok rules.
func onlyRows(t *testing.T, p service.Provider, cases []ToolCase, want ...string) {
	t.Helper()
	allowed := make(map[string]bool, len(want))
	for _, name := range want {
		allowed[name] = true
	}

	failures, ran := runChecks(p, cases, goodIdentity())
	observed := make(map[string]bool, len(ran))
	for _, name := range ran {
		observed[name] = true
	}
	for _, name := range want {
		if !observed[name] {
			t.Errorf("the suite ran no subtest named %q, so it proved nothing", name)
		}
	}
	if len(failures) == 0 {
		t.Fatalf("check() reported no failure, want a failure in %v", want)
	}
	failed := make(map[string]bool, len(failures))
	for _, f := range failures {
		failed[f.Subtest] = true
	}
	for _, name := range want {
		if !failed[name] {
			t.Errorf("check() reported no failure in %q, want one in every row of %v", name, want)
		}
	}
	for _, f := range failures {
		if !allowed[f.Subtest] {
			t.Errorf("check() reported a failure in %q: %s; want only %v", f.Subtest, f.Msg, want)
		}
		if f.Msg == "" {
			t.Errorf("check() reported an empty message in %q", f.Subtest)
		}
	}
}

func TestGoodProviderPasses(t *testing.T) {
	failures := check(tinyProvider{}, goodCases(), goodIdentity())
	for _, f := range failures {
		t.Errorf("check() failed %q: %s", f.Subtest, f.Msg)
	}
	if len(failures) != 0 {
		t.Fatalf("check() reported %d failures for a correct provider, want 0", len(failures))
	}
}

func TestDetectsDeclarations(t *testing.T) {
	onlyRow(t, badDeclarations{}, "declarations")
	onlyRow(t, badServiceName{}, "declarations")
	onlyRow(t, badTitle{}, "declarations")
}

func TestDetectsToolsNames(t *testing.T) {
	onlyRow(t, badToolsNames{}, "tools/names")
	onlyRow(t, badDuplicateTools{}, "tools/names")

	// badToolName's "Record" tool has its own case, so its invalid name is the
	// only rule that can fail.
	upperCase := ToolCase{Name: "upper", Tool: "Record", Args: `{"id":"R-1"}`, Responses: map[string]string{"data": tinyData}}
	onlyRowWithCases(t, badToolName{}, append(goodCases(), upperCase), "tools/names")

	sameName := []ToolCase{
		{Name: "one", Tool: "record", Args: `{"id":"R-1"}`, Responses: map[string]string{"data": tinyData}},
		{Name: "one", Tool: "record", Args: `{"id":"R-1"}`, Responses: map[string]string{"data": tinyData}},
	}
	onlyRowWithCases(t, tinyProvider{}, sameName, "tools/names")
}

func TestDetectsToolSchema(t *testing.T) {
	onlyRow(t, badToolSchema{}, "tools/record/schema")
	onlyRow(t, badToolDescription{}, "tools/record/schema")
	onlyRow(t, badToolOutputSchema{}, "tools/record/schema")
	onlyRow(t, badToolWhitespaceSchema{}, "tools/record/schema")
}

func TestDetectsCaseOK(t *testing.T) {
	// A broken ok step is also a broken stateless run, so both rows fail.
	onlyRows(t, badCaseOK{}, goodCases(), "cases/one/ok", "stateless")
	onlyRows(t, &badCaseTooLarge{}, goodCases(), "cases/one/ok", "stateless")
}

func TestDetectsUnknownArgument(t *testing.T) {
	onlyRow(t, badUnknownArgument{}, "cases/one/unknown-argument")
}

func TestDetectsUnauthorized(t *testing.T) {
	onlyRow(t, badUnauthorized{}, "cases/one/unauthorized")
}

func TestDetectsForbidden(t *testing.T) {
	onlyRow(t, badForbidden{}, "cases/one/forbidden")
}

func TestDetectsServerError(t *testing.T) {
	onlyRow(t, badServerError{}, "cases/one/server-error")
	onlyRow(t, badServerErrorPrefix{}, "cases/one/server-error")
}

func TestDetectsTransport(t *testing.T) {
	onlyRow(t, badTransport{}, "cases/one/transport")
}

func TestDetectsGarbage(t *testing.T) {
	onlyRow(t, badGarbage{}, "cases/one/garbage")
}

func TestDetectsSubject(t *testing.T) {
	onlyRow(t, badSubject{}, "cases/one/subject")
}

func TestDetectsStateless(t *testing.T) {
	onlyRow(t, &badStateless{}, "stateless")
	onlyRow(t, badStatelessNoSecondRequest{}, "stateless")
	onlyRow(t, badStatelessInTools{}, "stateless")
}

func TestDetectsLiveness(t *testing.T) {
	onlyRow(t, badLivenessExpiry{}, "service/liveness")
	onlyRow(t, badLivenessZero{}, "service/liveness")
	onlyRow(t, badLiveness401{}, "service/liveness")
	onlyRow(t, badLiveness403{}, "service/liveness")
	onlyRow(t, badLiveness500{}, "service/liveness")
}

func TestDetectsRefresh(t *testing.T) {
	onlyRow(t, badRefresh{}, "service/refresh")
}

// probeProvider is a Plugin whose policy is Probe and whose Refresh exists
// only to fail if the conformance suite wrongly demands one.
type probeProvider struct{ tinyProvider }

func (probeProvider) Manifest() service.Manifest {
	return service.Manifest{Policy: tara.Policy{Session: tara.SessionPolicy{
		Mode: tara.Probe, Every: 9 * time.Minute, Estimate: 14 * time.Minute,
	}}}
}

func (probeProvider) Refresh(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, tara.Errf(tara.CodeUpstream, "unexpected refresh in a probe fixture")
}

// estimatedLivenessProvider is a Probe plugin whose live session check reports
// no expiry; the configured estimate supplies one in the core.
type estimatedLivenessProvider struct{ probeProvider }

func (estimatedLivenessProvider) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: "data"})
	if err != nil {
		return time.Time{}, err
	}
	if resp.Status >= 200 && resp.Status < 300 {
		return time.Time{}, nil
	}
	return tinyProvider{}.livenessAnswer(resp)
}

// noRefreshProvider is the method set of a Plugin without the optional
// Refresher: embedding the interface hides tinyProvider's Refresh method.
type noRefreshProvider interface {
	Name() string
	Title() string
	Origin() string
	Endpoints() []tara.Endpoint
	CompleteLogin(context.Context, tara.Client) (tara.Actor, time.Time, error)
	Liveness(context.Context, tara.Client) (time.Time, error)
	Tools() []service.Tool
}

type renewWithoutRefresh struct{ noRefreshProvider }

func (renewWithoutRefresh) Manifest() service.Manifest {
	return service.Manifest{Policy: tara.Policy{Session: tara.SessionPolicy{
		Mode: tara.Renew, Margin: 5 * time.Minute,
	}}}
}

// TestConformanceRefreshOnlyForRenew checks that a Probe policy needs no
// Refresher and never gets the refresh row, while a Renew policy does.
func TestConformanceRefreshOnlyForRenew(t *testing.T) {
	t.Run("probe skips refresh", func(t *testing.T) {
		failures, ran := runChecks(probeProvider{tinyProvider{}}, goodCases(), goodIdentity())
		for _, f := range failures {
			t.Errorf("check() failed %q: %s", f.Subtest, f.Msg)
		}
		for _, name := range ran {
			if name == "service/refresh" {
				t.Fatal("a Probe plugin was given a service/refresh row")
			}
		}
	})
	t.Run("renew requires refresher", func(t *testing.T) {
		onlyRow(t, renewWithoutRefresh{tinyProvider{}}, "service/refresh")
	})
	t.Run("probe estimate allows a zero live expiry", func(t *testing.T) {
		failures, _ := runChecks(estimatedLivenessProvider{probeProvider{tinyProvider{}}}, goodCases(), goodIdentity())
		for _, f := range failures {
			t.Errorf("check() failed %q: %s", f.Subtest, f.Msg)
		}
		if len(failures) != 0 {
			t.Fatalf("check() reported %d failures for a probe provider with an estimate, want 0", len(failures))
		}
	})
}

func TestDetectsCompleteLogin(t *testing.T) {
	onlyRow(t, badCompleteLogin{}, "service/complete-login")
}

func TestDetectsCurrent(t *testing.T) {
	onlyRow(t, badCurrent{}, "service/current")
	onlyRow(t, badCurrent401{}, "service/current")
}

func TestDetectsSwitch(t *testing.T) {
	onlyRow(t, badSwitch500{}, "service/switch")
	onlyRow(t, badSwitch500NoError{}, "service/switch")
	onlyRow(t, badSwitch500WrongCode{}, "service/switch")
	onlyRow(t, badSwitch500WrongResult{}, "service/switch")
	onlyRow(t, badSwitchTransport{}, "service/switch")
	onlyRow(t, badSwitchTransportNoError{}, "service/switch")
	onlyRow(t, badSwitchTransportPlainError{}, "service/switch")
	onlyRow(t, badSwitchTransportWrongResult{}, "service/switch")
	onlyRow(t, badSwitch401{}, "service/switch")
	onlyRow(t, badSwitch401Applied{}, "service/switch")
	onlyRow(t, badSwitch401PlainError{}, "service/switch")
	onlyRow(t, badSwitchTwice{}, "service/switch")
	onlyRow(t, badSwitchEndpoint{}, "service/switch")
}

func TestDetectsListActors(t *testing.T) {
	onlyRow(t, badListActors{}, "service/list-actors")
}

func TestStoredToolConformance(t *testing.T) {
	t.Run("valid stored read", func(t *testing.T) {
		failures := check(storedProvider{}, storedCases(), goodIdentity())
		for _, f := range failures {
			t.Errorf("check() failed %q: %s", f.Subtest, f.Msg)
		}
		if len(failures) != 0 {
			t.Fatalf("check() reported %d failures for a valid stored read, want 0", len(failures))
		}
	})
	t.Run("second stored bypass", func(t *testing.T) {
		onlyRowWithCases(t, badSecondStoredProvider{}, secondStoredCases(), "tools/stored")
	})
	t.Run("stored read outside the care source", func(t *testing.T) {
		onlyRowWithCases(t, badBypassProvider{}, storedCases(), "tools/stored")
	})
	t.Run("malformed stored query accepted", func(t *testing.T) {
		onlyRowWithCases(t, badStoredQueryProvider{}, storedCases(), "stored/care/malformed")
	})
	t.Run("explicit zero query accepted", func(t *testing.T) {
		onlyRowWithCases(t, badExplicitZeroProvider{}, storedCases(), "stored/care/malformed")
	})
	t.Run("client use on empty arguments", func(t *testing.T) {
		onlyRowWithCases(t, badEmptyClientProvider{}, storedCases(), "stored/care/query")
	})
	t.Run("client use on malformed arguments", func(t *testing.T) {
		onlyRowWithCases(t, badMalformedClientProvider{}, storedCases(), "stored/care/malformed")
	})
}

// namedWriteProvider is a tiny provider with a named write tool that reads
// declared context and two responses on one shared POST path.
type namedWriteProvider struct{ tinyProvider }

func (namedWriteProvider) Endpoints() []tara.Endpoint {
	return append(tinyProvider{}.Endpoints(),
		tara.Endpoint{Name: "context", Method: "GET", Path: "/api/context", AgentReadable: true, OnlyTool: "writer"},
		tara.Endpoint{
			Name: "fetch", Method: "POST", Path: "/api/save", AgentReadable: true, OnlyTool: "writer",
			ValidateBody: func(body []byte) error {
				if string(body) != `{"mode":"fetch"}` {
					return errors.New("fetch payload only")
				}
				return nil
			},
		},
		tara.Endpoint{
			Name: "save", Method: "POST", Path: "/api/save", StateChanging: true, AgentWriteTool: "writer",
			ValidateBody: func(body []byte) error {
				if string(body) != `{"mode":"save"}` {
					return errors.New("save payload only")
				}
				return nil
			},
		},
	)
}

func namedWriteStep(ctx context.Context, c tara.Client, endpoint string, body []byte) (map[string]any, error) {
	resp, err := c.Do(ctx, tara.Request{Endpoint: endpoint, Body: body})
	if err != nil {
		return nil, err
	}
	switch resp.Status {
	case 401, 403:
		return nil, tara.ErrMaybeExpired
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, tara.Errf(tara.CodeUpstream, "unexpected portal status")
	}
	var out map[string]any
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "malformed portal answer")
	}
	marker, ok := out[endpoint]
	if !ok || marker != true {
		return nil, tara.Errf(tara.CodeUpstream, "unexpected portal answer")
	}
	return out, nil
}

func namedWriterTool() service.Tool {
	return namedWriterToolWith(func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct{}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		if _, err := namedWriteStep(ctx, op.Client, "context", nil); err != nil {
			return nil, err
		}
		if _, err := namedWriteStep(ctx, op.Client, "fetch", []byte(`{"mode":"fetch"}`)); err != nil {
			return nil, err
		}
		if _, err := namedWriteStep(ctx, op.Client, "save", []byte(`{"mode":"save"}`)); err != nil {
			return nil, tara.Errf(tara.CodeDeliveryUnknown, "delivery unknown, check the conversation before sending again")
		}
		return service.Delivery{
			Status: "sent", MessageID: "SYN-MSG-1", ConversationID: "SYN-CONV-1",
			ActionID: "SYN-ACT-1", Operation: "save", Completion: "completed",
		}, nil
	})
}

// namedWriterToolWith is the named writer declaring tool with a chosen handler.
func namedWriterToolWith(handler func(context.Context, *tara.Op, json.RawMessage) (any, error)) service.Tool {
	return service.Tool{
		Name:        "writer",
		Description: "Reads declared context and saves one record with both shared-path steps.",
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`),
		OutputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,` +
			`"properties":{"status":{"type":"string"}}}`),
		Write:   true,
		Handler: handler,
	}
}

func (namedWriteProvider) Tools() []service.Tool {
	return []service.Tool{recordTool(), namedWriterTool()}
}

func namedWriteCases() []ToolCase {
	return append(goodCases(), ToolCase{
		Name: "writer",
		Tool: "writer",
		Args: `{}`,
		Responses: map[string]string{
			"context": `{"context":true}`,
			"fetch":   `{"fetch":true}`,
			"save":    `{"save":true}`,
		},
	})
}

// badNamedWriteProvider marks the writer tool as read-only, so its named write
// endpoint is denied when the suite uses the declared tool authority.
type badNamedWriteProvider struct{ namedWriteProvider }

func (badNamedWriteProvider) Tools() []service.Tool {
	tool := namedWriterTool()
	tool.Write = false
	return []service.Tool{recordTool(), tool}
}

// directWriteProvider is a compliant write handler that dispatches its named
// write as the very first request, with no pre-write read. Its ambiguous
// post-dispatch responses (5xx, malformed receipt) become delivery_unknown.
type directWriteProvider struct{ namedWriteProvider }

func (directWriteProvider) Tools() []service.Tool {
	return []service.Tool{recordTool(), namedWriterToolWith(func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct{}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		resp, err := op.Client.Do(ctx, tara.Request{Endpoint: "save", Body: []byte(`{"mode":"save"}`)})
		if err != nil {
			return nil, err
		}
		switch {
		case resp.Status == 401 || resp.Status == 403:
			return nil, tara.ErrMaybeExpired
		case resp.Status >= 500:
			return nil, tara.Errf(tara.CodeDeliveryUnknown, "delivery unknown, check the conversation before sending again")
		case resp.Status < 200 || resp.Status >= 300:
			return nil, tara.Errf(tara.CodeUpstream, "unexpected portal status")
		}
		var out map[string]json.RawMessage
		if err := json.Unmarshal(resp.Body, &out); err != nil || len(out) == 0 || out["save"] == nil {
			return nil, tara.Errf(tara.CodeDeliveryUnknown, "delivery unknown, check the conversation before sending again")
		}
		return service.Delivery{
			Status: "sent", MessageID: "SYN-MSG-D", ConversationID: "SYN-CONV-D",
			ActionID: "SYN-ACT-D", Operation: "save", Completion: "completed",
		}, nil
	})}
}

// writeVariantProvider is namedWriteProvider whose writer tool has another
// handler, for checking that the conformance write rows catch each fault.
type writeVariantProvider struct {
	namedWriteProvider
	handler func(context.Context, *tara.Op, json.RawMessage) (any, error)
}

func (p writeVariantProvider) Tools() []service.Tool {
	return []service.Tool{recordTool(), namedWriterToolWith(p.handler)}
}

// TestWriteConformance checks the write rows of the suite: a named write tool
// must return a Delivery value, its successful case must dispatch to its exact
// named write endpoint, a sibling tool's authority must dispatch no write, and
// a lost first write answer must become the fixed delivery_unknown error with
// exactly one dispatch and no replay.
func TestWriteConformance(t *testing.T) {
	t.Run("compliant direct-write handler passes", func(t *testing.T) {
		failures, _ := runChecks(directWriteProvider{}, namedWriteCases(), goodIdentity())
		for _, f := range failures {
			t.Errorf("conformance failed %q: %s", f.Subtest, f.Msg)
		}
		if len(failures) != 0 {
			t.Fatalf("conformance rejected a compliant direct-write handler with %d failure(s)", len(failures))
		}
	})

	t.Run("named write provider passes the write rows", func(t *testing.T) {
		failures, ran := runChecks(namedWriteProvider{}, namedWriteCases(), goodIdentity())
		for _, f := range failures {
			t.Errorf("conformance failed %q: %s", f.Subtest, f.Msg)
		}
		if len(failures) != 0 {
			t.Fatalf("conformance reported %d failure(s) for the named write provider, want 0", len(failures))
		}
		for _, want := range []string{"cases/writer/ok", "cases/writer/write-sibling", "cases/writer/write-lost"} {
			found := false
			for _, name := range ran {
				if name == want {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("conformance ran no %s subtest", want)
			}
		}
	})

	failedRow := func(t *testing.T, handler func(context.Context, *tara.Op, json.RawMessage) (any, error), wantSubtest string) {
		t.Helper()
		failures, _ := runChecks(writeVariantProvider{handler: handler}, namedWriteCases(), goodIdentity())
		if len(failures) == 0 {
			t.Fatalf("conformance passed the broken write provider, want %s to fail", wantSubtest)
		}
		for _, f := range failures {
			if f.Subtest == wantSubtest {
				return
			}
		}
		t.Fatalf("conformance did not fail %s for the broken write provider", wantSubtest)
	}

	t.Run("plain result fails the ok row", func(t *testing.T) {
		failedRow(t, func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
			var in struct{}
			if err := service.DecodeArgs(args, &in); err != nil {
				return nil, err
			}
			if _, err := namedWriteStep(ctx, op.Client, "context", nil); err != nil {
				return nil, err
			}
			if _, err := namedWriteStep(ctx, op.Client, "fetch", []byte(`{"mode":"fetch"}`)); err != nil {
				return nil, err
			}
			if _, err := namedWriteStep(ctx, op.Client, "save", []byte(`{"mode":"save"}`)); err != nil {
				return nil, err
			}
			return map[string]any{"saved": true}, nil
		}, "cases/writer/ok")
	})

	t.Run("no dispatch fails the ok and sibling rows", func(t *testing.T) {
		handler := func(context.Context, *tara.Op, json.RawMessage) (any, error) {
			return service.Delivery{Status: "sent", MessageID: "SYN-MSG-1"}, nil
		}
		failedRow(t, handler, "cases/writer/ok")
		failedRow(t, handler, "cases/writer/write-sibling")
	})

	t.Run("replay after a lost write fails the lost row", func(t *testing.T) {
		failedRow(t, func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
			var in struct{}
			if err := service.DecodeArgs(args, &in); err != nil {
				return nil, err
			}
			if _, err := namedWriteStep(ctx, op.Client, "context", nil); err != nil {
				return nil, err
			}
			if _, err := namedWriteStep(ctx, op.Client, "fetch", []byte(`{"mode":"fetch"}`)); err != nil {
				return nil, err
			}
			var lastErr error
			for i := 0; i < 2; i++ {
				if _, lastErr = namedWriteStep(ctx, op.Client, "save", []byte(`{"mode":"save"}`)); lastErr == nil {
					break
				}
			}
			if lastErr != nil {
				return nil, lastErr
			}
			return service.Delivery{Status: "sent", MessageID: "SYN-MSG-1"}, nil
		}, "cases/writer/write-lost")
	})

	t.Run("leaked text in the lost answer fails the lost row", func(t *testing.T) {
		failedRow(t, func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
			var in struct{}
			if err := service.DecodeArgs(args, &in); err != nil {
				return nil, err
			}
			if _, err := namedWriteStep(ctx, op.Client, "context", nil); err != nil {
				return nil, err
			}
			if _, err := namedWriteStep(ctx, op.Client, "fetch", []byte(`{"mode":"fetch"}`)); err != nil {
				return nil, err
			}
			if _, err := namedWriteStep(ctx, op.Client, "save", []byte(`{"mode":"save"}`)); err != nil {
				return nil, tara.Errf(tara.CodeDeliveryUnknown, "portal said "+conformanceMarkerPrefix)
			}
			return service.Delivery{Status: "sent", MessageID: "SYN-MSG-1"}, nil
		}, "cases/writer/write-lost")
	})
}

// selfOnlyProvider is a correct self-only plugin: it implements Service,
// SelfVerifier and Provider, but no IdentityService.
type selfOnlyProvider struct{}

var (
	_ service.Provider  = selfOnlyProvider{}
	_ tara.SelfVerifier = selfOnlyProvider{}
	_ tara.Refresher    = selfOnlyProvider{}
	_ tara.Service      = selfOnlyProvider{}
)

func (selfOnlyProvider) Name() string               { return tinyProvider{}.Name() }
func (selfOnlyProvider) Title() string              { return tinyProvider{}.Title() }
func (selfOnlyProvider) Origin() string             { return tinyProvider{}.Origin() }
func (selfOnlyProvider) Endpoints() []tara.Endpoint { return tinyProvider{}.Endpoints() }
func (selfOnlyProvider) Tools() []service.Tool      { return tinyProvider{}.Tools() }

func (selfOnlyProvider) CompleteLogin(ctx context.Context, c tara.Client) (tara.Actor, time.Time, error) {
	return tinyProvider{}.CompleteLogin(ctx, c)
}

func (selfOnlyProvider) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	return tinyProvider{}.Liveness(ctx, c)
}

func (selfOnlyProvider) Refresh(ctx context.Context, c tara.Client) (time.Time, error) {
	return tinyProvider{}.Refresh(ctx, c)
}

func (selfOnlyProvider) VerifySelf(ctx context.Context, c tara.Client) (tara.Actor, error) {
	doc, err := requestDoc(ctx, c, nil)
	if err != nil {
		return tara.Actor{}, err
	}
	return actorByID(doc, doc.Current), nil
}

// badSelfProvider reports a different person from VerifySelf.
type badSelfProvider struct{ selfOnlyProvider }

func (badSelfProvider) VerifySelf(context.Context, tara.Client) (tara.Actor, error) {
	return tara.Actor{ID: conformanceOtherSubject, Name: "Other Person", Kind: "person", Relation: "SELF"}, nil
}

// badSelfEmptyKind reports a matching principal without a kind.
type badSelfEmptyKind struct{ selfOnlyProvider }

func (badSelfEmptyKind) VerifySelf(context.Context, tara.Client) (tara.Actor, error) {
	return tara.Actor{ID: conformancePrincipal, Name: "Principal Person", Relation: "SELF"}, nil
}

// dualProvider combines the two identity strategies.
type dualProvider struct{ tinyProvider }

func (dualProvider) VerifySelf(ctx context.Context, c tara.Client) (tara.Actor, error) {
	return tinyProvider{}.Current(ctx, c)
}

// TestSelfVerifierConformance checks that the suite exercises VerifySelf for a
// self-only provider, detects a wrong reported owner and rejects a provider
// that declares both identity strategies.
func TestSelfVerifierConformance(t *testing.T) {
	selfID := goodIdentity()
	selfID.ChildID = ""

	failures, ran := runChecks(selfOnlyProvider{}, goodCases(), selfID)
	for _, f := range failures {
		t.Errorf("check() failed %q: %s", f.Subtest, f.Msg)
	}
	if len(failures) != 0 {
		t.Fatalf("check() reported %d failures for a self-only provider, want 0", len(failures))
	}
	sawVerify := false
	for _, name := range ran {
		if name == "service/verify-self" {
			sawVerify = true
		}
	}
	if !sawVerify {
		t.Fatal("the suite ran no service/verify-self row for a self-only provider")
	}

	assertOnlyRow := func(t *testing.T, p service.Provider, id IdentityCase) {
		t.Helper()
		failures, _ := runChecks(p, goodCases(), id)
		if len(failures) != 1 || failures[0].Subtest != "service/verify-self" {
			t.Fatalf("check() reported %d failure(s), want one in service/verify-self", len(failures))
		}
	}
	t.Run("wrong actor", func(t *testing.T) {
		assertOnlyRow(t, badSelfProvider{}, selfID)
	})
	t.Run("empty kind", func(t *testing.T) {
		assertOnlyRow(t, badSelfEmptyKind{}, selfID)
	})
	t.Run("dual strategy", func(t *testing.T) {
		assertOnlyRow(t, dualProvider{tinyProvider{}}, goodIdentity())
	})
}

// --- E20-T9a: scripted cases and self-only subjects ---

// selfSubjectID is the synthetic self-only identity of the subject test.
const selfSubjectID = "SELF-7d3e9a11"

// selfSubjectData is the answer of a self-only portal: principal and current
// subject are the same person.
const selfSubjectData = `{"id":"R-1","expiresAt":"2026-01-01T13:00:00Z","principal":"` +
	selfSubjectID + `","current":"` + selfSubjectID + `","actors":[` +
	`{"id":"` + selfSubjectID + `","name":"Self Person","kind":"person","relation":"SELF"}]}`

// selfSubjectProvider is a self-only provider whose tool refuses an operation
// whose subject and principal are not the same person, and remembers the
// identity pairs it saw.
type selfSubjectProvider struct {
	selfOnlyProvider
	mu   sync.Mutex
	seen [][2]string
}

func (p *selfSubjectProvider) Tools() []service.Tool {
	tool := recordTool()
	tool.Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct {
			ID string `json:"id"`
		}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		if in.ID == "" {
			return nil, tara.Errf(tara.CodeBadRequest, "id is required")
		}
		if op == nil || op.Subject.ID == "" || op.Subject.ID != op.Principal.ID {
			return nil, tara.Errf(tara.CodeBadRequest, "subject and principal must both be the supplied self")
		}
		p.mu.Lock()
		p.seen = append(p.seen, [2]string{op.Subject.ID, op.Principal.ID})
		p.mu.Unlock()
		doc, err := requestDoc(ctx, op.Client, nil)
		if err != nil {
			return nil, err
		}
		return recordResult(doc), nil
	}
	return []service.Tool{tool}
}

// TestToolCaseSubjectID checks the SubjectID fixture: a self-only portal case
// is run with the supplied subject in both roles.
func TestToolCaseSubjectID(t *testing.T) {
	cases := []ToolCase{{
		Name:      "self",
		Tool:      "record",
		Args:      `{"id":"R-1"}`,
		Responses: map[string]string{"data": selfSubjectData},
		SubjectID: selfSubjectID,
	}}
	identity := IdentityCase{
		PrincipalID: selfSubjectID,
		Responses: map[string]string{
			"data":    selfSubjectData,
			"refresh": tinyRefreshed,
		},
	}
	provider := &selfSubjectProvider{}
	failures, _ := runChecks(provider, cases, identity)
	for _, f := range failures {
		t.Errorf("the self-only subject case failed %q: %s", f.Subtest, f.Msg)
	}
	if len(failures) != 0 {
		t.Fatalf("check() reported %d failure(s) for a self-only subject case, want 0", len(failures))
	}
	provider.mu.Lock()
	seen := append([][2]string(nil), provider.seen...)
	provider.mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("the self-only handler never ran")
	}
	sawSupplied := false
	for _, pair := range seen {
		if pair[0] != pair[1] {
			t.Fatal("a self-only fixture ran with a subject different from its principal")
		}
		if pair[0] == selfSubjectID {
			sawSupplied = true
		}
	}
	if !sawSupplied {
		t.Fatal("the self-only fixture did not use the supplied SubjectID")
	}

	// Zero SubjectID keeps the previous distinct subject and principal.
	failures, _ = runChecks(selfOnlyProvider{}, goodCases(), IdentityCase{
		PrincipalID: conformancePrincipal,
		Responses:   map[string]string{"data": tinyData, "refresh": tinyRefreshed},
	})
	if len(failures) != 0 {
		t.Fatalf("check() reported %d failure(s) for a zero SubjectID case, want 0", len(failures))
	}
}

// scriptedProvider reads the data endpoint twice and requires the two ordered
// answers the case Script installs.
type scriptedProvider struct{ tinyProvider }

func (scriptedProvider) Tools() []service.Tool {
	tool := recordTool()
	tool.Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct {
			ID string `json:"id"`
		}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		if in.ID == "" {
			return nil, tara.Errf(tara.CodeBadRequest, "id is required")
		}
		ids := make([]string, 0, 2)
		for i := 0; i < 2; i++ {
			resp, err := op.Client.Do(ctx, tara.Request{Endpoint: "data"})
			if err != nil {
				return nil, err
			}
			doc, err := docFromResponse(resp)
			if err != nil {
				return nil, err
			}
			ids = append(ids, doc.ID)
		}
		if len(ids) != 2 || ids[0] != "R-1" || ids[1] != "R-2" {
			return nil, tara.Errf(tara.CodeUpstream, "ordered answers were not delivered")
		}
		return map[string]any{"ids": ids}, nil
	}
	return []service.Tool{tool}
}

// TestToolCaseScript checks ordered answers installed by ToolCase.Script.
func TestToolCaseScript(t *testing.T) {
	cases := []ToolCase{{
		Name: "scripted",
		Tool: "record",
		Args: `{"id":"R-1"}`,
		Script: func(c *FakeClient) {
			n := 0
			c.OnFunc("data", func(tara.Request) (*tara.Response, error) {
				n++
				body := strings.Replace(tinyData, `"id":"R-1"`, `"id":"R-2"`, 1)
				if n == 1 {
					body = tinyData
				}
				return &tara.Response{
					Status: http.StatusOK,
					Header: http.Header{"Content-Type": []string{"application/json"}},
					Body:   []byte(body),
				}, nil
			})
		},
	}}
	failures, _ := runChecks(scriptedProvider{}, cases, goodIdentity())
	for _, f := range failures {
		t.Errorf("the scripted case failed %q: %s", f.Subtest, f.Msg)
	}
	if len(failures) != 0 {
		t.Fatalf("check() reported %d failure(s) for a scripted case, want 0", len(failures))
	}
}

// TestToolCaseScriptNamedWrite checks that a named write case can install its
// ordered answers through Script while the write rows still apply.
func TestToolCaseScriptNamedWrite(t *testing.T) {
	cases := namedWriteCases()
	cases[1].Responses = nil
	cases[1].Script = func(c *FakeClient) {
		c.On("context", http.StatusOK, `{"context":true}`)
		c.On("fetch", http.StatusOK, `{"fetch":true}`)
		c.On("save", http.StatusOK, `{"save":true}`)
	}
	failures, ran := runChecks(namedWriteProvider{}, cases, goodIdentity())
	for _, f := range failures {
		t.Errorf("the scripted write case failed %q: %s", f.Subtest, f.Msg)
	}
	if len(failures) != 0 {
		t.Fatalf("check() reported %d failure(s) for a scripted write case, want 0", len(failures))
	}
	sawLost := false
	for _, name := range ran {
		if name == "cases/writer/write-lost" {
			sawLost = true
		}
	}
	if !sawLost {
		t.Fatal("the scripted write case ran no write-lost row")
	}
}

// preReadWriteProvider is a named write portal whose writer first reads an
// ordinary agent-readable endpoint (not limited to the writer tool) and then
// performs the named write. The sibling-authority run must reach the write
// refusal, so the case Script has to answer the preliminary read there too.
type preReadWriteProvider struct{ namedWriteProvider }

func (preReadWriteProvider) Tools() []service.Tool {
	tool := namedWriterToolWith(func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct{}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		if _, err := namedWriteStep(ctx, op.Client, "data", nil); err != nil {
			return nil, err
		}
		if _, err := namedWriteStep(ctx, op.Client, "fetch", []byte(`{"mode":"fetch"}`)); err != nil {
			return nil, err
		}
		if _, err := namedWriteStep(ctx, op.Client, "save", []byte(`{"mode":"save"}`)); err != nil {
			return nil, tara.Errf(tara.CodeDeliveryUnknown, "delivery unknown, check the conversation before sending again")
		}
		return service.Delivery{
			Status: "sent", MessageID: "SYN-MSG-1", ConversationID: "SYN-CONV-1",
			ActionID: "SYN-ACT-1", Operation: "save", Completion: "completed",
		}, nil
	})
	return []service.Tool{recordTool(), tool}
}

// TestToolCaseScriptSiblingRead checks that Script answers the permitted
// preliminary read on the sibling-authority client while keeping that client's
// authority.
func TestToolCaseScriptSiblingRead(t *testing.T) {
	cases := namedWriteCases()
	cases[1].Responses = nil
	cases[1].Script = func(c *FakeClient) {
		c.On("data", http.StatusOK, `{"data":true}`)
		c.On("context", http.StatusOK, `{"context":true}`)
		c.On("fetch", http.StatusOK, `{"fetch":true}`)
		c.On("save", http.StatusOK, `{"save":true}`)
	}
	failures, _ := runChecks(preReadWriteProvider{}, cases, goodIdentity())
	for _, f := range failures {
		t.Errorf("the scripted sibling-read case failed %q: %s", f.Subtest, f.Msg)
	}
	if len(failures) != 0 {
		t.Fatalf("check() reported %d failure(s) for the scripted sibling-read case, want 0", len(failures))
	}
}

// TestWritePostDispatchAnswers checks that the named write rows inject a 500
// and a malformed answer specifically at the named write after the
// preliminary reads succeeded, and require delivery_unknown without replay.
func TestWritePostDispatchAnswers(t *testing.T) {
	failures, ran := runChecks(namedWriteProvider{}, namedWriteCases(), goodIdentity())
	for _, f := range failures {
		t.Errorf("the named write provider failed %q: %s", f.Subtest, f.Msg)
	}
	if len(failures) != 0 {
		t.Fatalf("check() reported %d failure(s) for the named write provider, want 0", len(failures))
	}
	for _, want := range []string{
		"cases/writer/write-500",
		"cases/writer/write-malformed",
		"cases/writer/write-lost",
	} {
		found := false
		for _, name := range ran {
			if name == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("the suite ran no %s row", want)
		}
	}

	// A handler that maps a write answer failure to upstream instead of the
	// fixed delivery_unknown must fail the post-dispatch rows.
	failedRow := func(t *testing.T, handler func(context.Context, *tara.Op, json.RawMessage) (any, error), wantSubtest string) {
		t.Helper()
		fs, _ := runChecks(writeVariantProvider{handler: handler}, namedWriteCases(), goodIdentity())
		for _, f := range fs {
			if f.Subtest == wantSubtest {
				return
			}
		}
		t.Fatalf("the broken write handler did not fail %s", wantSubtest)
	}
	failedRow(t, func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct{}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		if _, err := namedWriteStep(ctx, op.Client, "context", nil); err != nil {
			return nil, err
		}
		if _, err := namedWriteStep(ctx, op.Client, "fetch", []byte(`{"mode":"fetch"}`)); err != nil {
			return nil, err
		}
		if _, err := namedWriteStep(ctx, op.Client, "save", []byte(`{"mode":"save"}`)); err != nil {
			return nil, err
		}
		return service.Delivery{Status: "sent", MessageID: "SYN-MSG-1"}, nil
	}, "cases/writer/write-500")
}

// bookingProvider is a compliant two-step booking, or a broken one when its
// handler is replaced: "hold" reserves and "save" confirms.
type bookingProvider struct {
	namedWriteProvider
	broken string
}

func (bookingProvider) Endpoints() []tara.Endpoint {
	return append(namedWriteProvider{}.Endpoints(), tara.Endpoint{
		Name: "hold", Method: "POST", Path: "/api/hold", StateChanging: true, AgentWriteTool: "writer",
	})
}

func (p bookingProvider) Tools() []service.Tool {
	return []service.Tool{recordTool(), namedWriterToolWith(func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
		var in struct{}
		if err := service.DecodeArgs(args, &in); err != nil {
			return nil, err
		}
		if _, err := namedWriteStep(ctx, op.Client, "context", nil); err != nil {
			return nil, err
		}
		unknown := tara.Errf(tara.CodeDeliveryUnknown, "%s", tara.BookingUnknownMessage)
		if _, err := namedWriteStep(ctx, op.Client, "hold", nil); err != nil && p.broken != "ignores hold" {
			if p.broken == "hold unknown" {
				return nil, unknown
			}
			return nil, tara.Errf(tara.CodeUpstream, "not held")
		}
		_, err := namedWriteStep(ctx, op.Client, "save", []byte(`{"mode":"save"}`))
		if err != nil && p.broken == "replays" {
			_, err = namedWriteStep(ctx, op.Client, "save", []byte(`{"mode":"save"}`))
		}
		if err != nil {
			return nil, unknown
		}
		if p.broken == "delivery" {
			return service.Delivery{Status: "sent"}, nil
		}
		return service.Booking{Status: "booked", ID: "SYN-1"}, nil
	})}
}

// TestBookingConformance checks the rules of a case with a Hold: a compliant
// tool passes, and each way to book twice or to misreport fails its row.
func TestBookingConformance(t *testing.T) {
	cases := namedWriteCases()
	cases[len(cases)-1].Hold = "hold"
	cases[len(cases)-1].Responses["hold"] = `{"hold":true}`
	for broken, wantSubtest := range map[string]string{
		"":             "",
		"delivery":     "cases/writer/ok",
		"hold unknown": "cases/writer/write-lost",
		"ignores hold": "cases/writer/write-500",
		"replays":      "cases/writer/write-malformed",
	} {
		t.Run("broken: "+broken, func(t *testing.T) {
			found := false
			for _, f := range check(bookingProvider{broken: broken}, cases, goodIdentity()) {
				found = found || f.Subtest == wantSubtest
				if broken == "" {
					t.Errorf("a compliant booking failed %q: %s", f.Subtest, f.Msg)
				}
			}
			if broken != "" && !found {
				t.Errorf("the broken booking did not fail %s", wantSubtest)
			}
		})
	}
}

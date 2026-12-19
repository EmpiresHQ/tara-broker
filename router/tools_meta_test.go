package router

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/services/fines"
	"github.com/EmpiresHQ/tara-broker/services/health"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The identities the tools tests use: the principal P the fake service is
// logged in as, and its children A and B. The tests name them "P", "A" and
// "B", as the plan does.
const (
	metaPrincipal = "P"
	metaChildA    = "A"
	metaChildB    = "B"
)

// metaActors are the identities the fake service knows, in the portal's order,
// which is the order list_services must keep.
var metaActors = []tara.KnownActor{
	{Actor: tara.Actor{ID: metaPrincipal, Name: "Mari", Kind: "person", Relation: "SELF"}, Switchable: tara.SwitchYes},
	{Actor: tara.Actor{ID: metaChildA, Name: "Jaan", Kind: "person", Relation: "CHILD1"}, Switchable: tara.SwitchYes},
	{Actor: tara.Actor{ID: metaChildB, Name: "Kadi", Kind: "person", Relation: "CHILD2"}, Switchable: tara.SwitchYes},
}

// metaFixture is a router over a store and a fake broker with one connected
// service, plus an MCP client connected to the router's own handler. The token
// string never appears in a failure message: it is a secret.
type metaFixture struct {
	t     *testing.T
	r     *Router
	s     *store.Store
	sess  *mcp.ClientSession
	token string
}

// newMetaFixture builds the standard fixture: one connected service called
// health, whose provider is testProvider. The token's label is "laptop" and it
// carries the given grants.
func newMetaFixture(t *testing.T, grants []store.Grant) *metaFixture {
	t.Helper()
	return newMetaFixtureWith(t, newMetaBroker(), []service.Provider{testProvider{}}, grants)
}

// newMetaBroker is the fake broker of the standard fixture: one connected
// service, logged in as the principal P, knowing the principal and its two
// children.
func newMetaBroker() *taratest.FakeBroker {
	return taratest.NewFakeBroker(taratest.FakeService{
		Name:      testProviderName,
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &tara.Actor{ID: metaPrincipal, Name: "Mari", Kind: "person", Relation: "SELF"},
		Actors:    metaActors,
	})
}

// newMetaFixtureWith builds a fixture over the given broker and providers, for
// the tests that need another shape of either.
func newMetaFixtureWith(t *testing.T, broker tara.Broker, providers []service.Provider, grants []store.Grant) *metaFixture {
	t.Helper()
	return newMetaFixtureWithSetup(t, broker, providers, func(*store.Store) []store.Grant {
		return grants
	})
}

// newMetaFixtureWithSetup builds a fixture like newMetaFixtureWith, but lets
// the test prepare the store before the token is created, so that selector
// rules can carry the references the setup knows.
func newMetaFixtureWithSetup(t *testing.T, broker tara.Broker, providers []service.Provider, setup func(*store.Store) []store.Grant) *metaFixture {
	t.Helper()
	s := openTestStore(t)
	var grants []store.Grant
	if setup != nil {
		grants = setup(s)
	}

	srv := httptest.NewUnstartedServer(nil)
	host := srv.Listener.Addr().String()
	r, err := New(Options{
		Broker:   broker,
		Store:    s,
		Services: providers,
		Clock:    fakeportal.NewFakeClock(tokenTestNow),
		Hosts:    []string{host},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	srv.Config.Handler = r.Handler()
	srv.Start()
	t.Cleanup(srv.Close)

	token, _ := storeToken(t, s, "laptop", grants)

	client := mcp.NewClient(&mcp.Implementation{Name: "router-tools-test", Version: "1"}, nil)
	sess, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearerTransport{token: token, base: http.DefaultTransport}},
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	return &metaFixture{t: t, r: r, s: s, sess: sess, token: token}
}

// metaGrants are grants for the given identities, all under the principal P.
func metaGrants(actors ...string) []store.Grant {
	grants := make([]store.Grant, 0, len(actors))
	for _, id := range actors {
		grants = append(grants, store.Grant{Service: testProviderName, PrincipalID: metaPrincipal, ActorID: id})
	}
	return grants
}

// metaWriteGrants are grants with write access for the given identities, all
// under the principal P.
func metaWriteGrants(actors ...string) []store.Grant {
	grants := metaGrants(actors...)
	for i := range grants {
		grants[i].Write = true
	}
	return grants
}

// call calls one tool through the MCP client. A call the protocol itself
// refuses fails the test: these tests are about the answers of this package.
func (f *metaFixture) call(name string, args any) *mcp.CallToolResult {
	f.t.Helper()
	res, err := f.sess.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		f.t.Fatalf("CallTool(%s): %v", name, err)
	}
	if res == nil {
		f.t.Fatalf("CallTool(%s) returned no result", name)
	}
	return res
}

// auditRows returns every audit row, newest first.
func (f *metaFixture) auditRows() []store.AuditRow {
	f.t.Helper()
	rows, err := f.s.AuditList(0, 50)
	if err != nil {
		f.t.Fatalf("AuditList: %v", err)
	}
	return rows
}

// resultText is the one text content of a tool result: every answer of this
// package carries exactly one.
func resultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) != 1 {
		t.Fatalf("the answer has %d content items, want exactly 1", len(res.Content))
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("the answer's content is %T, want *mcp.TextContent", res.Content[0])
	}
	return text.Text
}

// callRequest builds the request the MCP server hands a tool handler.
func callRequest(name, args string) *mcp.CallToolRequest {
	return &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{Name: name, Arguments: json.RawMessage(args)},
	}
}

// toolHandler is the handler this package registered for a tool. A test that
// has to reach a handler without a transport - which is how a store can fail
// between authentication and the call - uses it.
func toolHandler(t *testing.T, r *Router, name string) mcp.ToolHandler {
	t.Helper()
	switch name {
	case toolListServices:
		return r.handleListServices
	case toolDescribeService:
		return r.handleDescribe
	case toolCall:
		return r.handleCall
	case toolLoginStatus:
		return r.handleLoginStatus
	}
	t.Fatalf("no handler for tool %q", name)
	return nil
}

// TestListServicesFiltersByGrant: a token granted one child sees the service
// and that child alone, with the fields of contracts section 11 and no others.
func TestListServicesFiltersByGrant(t *testing.T) {
	f := newMetaFixture(t, metaGrants(metaChildA))

	res := f.call(toolListServices, nil)
	if res.IsError {
		t.Fatalf("list_services answered an error: %s", resultText(t, res))
	}
	want := `{"services":[{"name":"health","title":"Terviseportaal","state":"connected",` +
		`"actors":[{"id":"A","name":"Jaan","relation":"CHILD1","write":false}]}]}`
	if got := resultText(t, res); got != want {
		t.Errorf("list_services = %s, want %s", got, want)
	}
}

// TestListServicesHidesUngranted: a grant made under another principal is no
// grant at all here: the token sees no service.
func TestListServicesHidesUngranted(t *testing.T) {
	f := newMetaFixture(t, []store.Grant{
		{Service: testProviderName, PrincipalID: "another-principal", ActorID: metaChildA},
	})

	res := f.call(toolListServices, nil)
	if res.IsError {
		t.Fatalf("list_services answered an error: %s", resultText(t, res))
	}
	if got, want := resultText(t, res), `{"services":[]}`; got != want {
		t.Errorf("list_services = %s, want %s", got, want)
	}
}

// TestListServicesWritesAudit: the call leaves one finished row of kind call
// with the token's label, the tool's name and outcome ok - and nothing else.
func TestListServicesWritesAudit(t *testing.T) {
	f := newMetaFixture(t, metaGrants(metaPrincipal))

	f.call(toolListServices, nil)

	rows := f.auditRows()
	if len(rows) != 1 {
		t.Fatalf("the audit table has %d rows, want 1", len(rows))
	}
	row := rows[0]
	if row.Kind != "call" {
		t.Errorf("kind = %q, want %q", row.Kind, "call")
	}
	if row.Agent != "laptop" {
		t.Errorf("agent = %q, want the token's label %q", row.Agent, "laptop")
	}
	if row.Service != "" {
		t.Errorf("service = %q, want the empty service of a meta-tool", row.Service)
	}
	if row.Tool != toolListServices {
		t.Errorf("tool = %q, want %q", row.Tool, toolListServices)
	}
	if row.RequestedActor != "" || row.VerifiedActor != "" {
		t.Errorf("actors = {%q, %q}, want both empty: no identity was asked for",
			row.RequestedActor, row.VerifiedActor)
	}
	if row.Outcome != "ok" {
		t.Errorf("outcome = %q, want %q", row.Outcome, "ok")
	}
	if row.At != tokenTestNow.Unix() {
		t.Errorf("at = %d, want the clock's %d", row.At, tokenTestNow.Unix())
	}
	if row.FinishedAt != tokenTestNow.Unix() {
		t.Errorf("finished_at = %d, want the clock's %d", row.FinishedAt, tokenTestNow.Unix())
	}
}

// TestDormantInvisibleToMCP: a selector rule that has never been activated
// grants no discovery and no call. The resolved agent carries no unexpanded
// selector configuration. After the first verified owner login and accepted
// roster the rule expands to the exact local self triple: discovery then shows
// only the owner, and a call as the child is still refused.
func TestDormantInvisibleToMCP(t *testing.T) {
	p := &recordProvider{}
	broker := ruleBroker()
	f := newMetaFixtureWithSetup(t, broker, []service.Provider{p},
		func(*store.Store) []store.Grant {
			return []store.Grant{{Service: testProviderName, Selector: store.GrantSelf}}
		})

	a, ok, err := f.r.resolve(f.token)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if !ok {
		t.Fatal("resolve returned no agent for a live token")
	}
	if len(a.grants) != 0 {
		t.Fatalf("a dormant rule reached the agent as %d grants, want none", len(a.grants))
	}

	res := f.call(toolListServices, nil)
	if res.IsError {
		t.Fatal("list_services answered an error before enrollment")
	}
	if got, want := resultText(t, res), `{"services":[]}`; got != want {
		t.Errorf("list_services = %s, want %s", got, want)
	}
	desc := f.call(toolDescribeService, map[string]any{"service": testProviderName})
	if !desc.IsError {
		t.Fatal("describe_service succeeded for a dormant service")
	}
	if got, want := resultText(t, desc), "denied: no access to this service"; got != want {
		t.Errorf("describe_service answer = %q, want %q", got, want)
	}
	callRes := f.call(toolCall, callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, ""))
	if !callRes.IsError {
		t.Fatal("call succeeded for a dormant service")
	}
	if got, want := resultText(t, callRes), "denied: no access to this service"; got != want {
		t.Errorf("call answer = %q, want %q", got, want)
	}
	if n := runCalls(broker); n != 0 {
		t.Errorf("the broker ran %d operations, want none: the rule is dormant", n)
	}
	if n := p.ran.Load(); n != 0 {
		t.Errorf("the tool handler ran %d times, want none: the rule is dormant", n)
	}

	// The first verified owner enrollment pins and activates the selector.
	seedRuleLogin(t, f.s)
	seedRuleRoster(t, f.s, ruleActorRows())

	a, ok, err = f.r.resolve(f.token)
	if err != nil {
		t.Fatalf("resolve after enrollment: %v", err)
	}
	if !ok {
		t.Fatal("resolve after enrollment returned no agent")
	}
	if len(a.grants) != 1 {
		t.Fatalf("resolved agent has %d grants after enrollment, want 1", len(a.grants))
	}
	expectResolvedGrant(t, "resolved self grant", a.grants[0], ruleOwnerCode, false, nil)

	res = f.call(toolListServices, nil)
	if res.IsError {
		t.Fatal("list_services answered an error after enrollment")
	}
	var listed struct {
		Services []struct {
			Name   string `json:"name"`
			Title  string `json:"title"`
			State  string `json:"state"`
			Actors []struct {
				ID       string `json:"id"`
				Name     string `json:"name"`
				Relation string `json:"relation"`
				Write    bool   `json:"write"`
			} `json:"actors"`
		} `json:"services"`
	}
	if err := json.Unmarshal([]byte(resultText(t, res)), &listed); err != nil {
		t.Fatalf("list_services answer is not JSON: %v", err)
	}
	if len(listed.Services) != 1 || listed.Services[0].Name != testProviderName {
		t.Fatalf("list_services returned %d services, want only %s", len(listed.Services), testProviderName)
	}
	if listed.Services[0].Title != "Terviseportaal" || listed.Services[0].State != string(tara.StateConnected) {
		t.Error("listed service title or state does not match")
	}
	if len(listed.Services[0].Actors) != 1 {
		t.Fatalf("list_services returned %d actors, want only the owner", len(listed.Services[0].Actors))
	}
	actor := listed.Services[0].Actors[0]
	expectIdentityMatch(t, "listed actor", actor.ID, ruleOwnerCode)
	if actor.Name != "Mari" || actor.Relation != "SELF" || actor.Write {
		t.Errorf("listed actor fields = {%q, %q, %v}, want {Mari, SELF, false}", actor.Name, actor.Relation, actor.Write)
	}

	desc = f.call(toolDescribeService, map[string]any{"service": testProviderName})
	if desc.IsError {
		t.Fatal("describe_service was refused after enrollment")
	}
	var described struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(resultText(t, desc)), &described); err != nil {
		t.Fatalf("describe_service answer is not JSON: %v", err)
	}
	toolNames := make([]string, 0, len(described.Tools))
	for _, tool := range described.Tools {
		toolNames = append(toolNames, tool.Name)
	}
	if want := []string{"echo", "big"}; !reflect.DeepEqual(toolNames, want) {
		t.Errorf("describe_service tools = %v, want %v", toolNames, want)
	}

	callRes = f.call(toolCall, callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, ""))
	if callRes.IsError {
		t.Fatal("the owner's call was refused after enrollment")
	}
	out := decodeCallAnswer(t, callRes)
	expectIdentityMatch(t, "call subject", out.Subject.ID, ruleOwnerCode)
	expectIdentityMatch(t, "call data.as", out.Data.As, ruleOwnerCode)
	if out.Data.Text != "hi" {
		t.Errorf("call data.text = %q, want %q", out.Data.Text, "hi")
	}

	childRes := f.call(toolCall, callPayload(testProviderName, "echo", map[string]any{"text": "hi"}, ruleChildCode))
	if !childRes.IsError {
		t.Fatal("the child's call succeeded although only the owner is granted")
	}
	if got, want := resultText(t, childRes), "denied: not allowed to act as this identity"; got != want {
		t.Errorf("child call answer = %q, want %q", got, want)
	}
	if n := p.ran.Load(); n != 1 {
		t.Errorf("the tool handler ran %d times, want 1: only the owner ran", n)
	}
}

// TestDescribeService: the service is described by its provider, and each
// tool's input schema is a JSON object in the answer, not a string.
func TestDescribeService(t *testing.T) {
	f := newMetaFixture(t, metaGrants(metaPrincipal))

	res := f.call(toolDescribeService, map[string]any{"service": testProviderName})
	if res.IsError {
		t.Fatalf("describe_service answered an error: %s", resultText(t, res))
	}
	text := resultText(t, res)
	if strings.Contains(text, `"input_schema":"`) {
		t.Errorf("input_schema is embedded as a string in %s, want a JSON object", text)
	}

	var out struct {
		Name  string `json:"name"`
		Title string `json:"title"`
		Tools []struct {
			Name         string          `json:"name"`
			Description  string          `json:"description"`
			InputSchema  map[string]any  `json:"input_schema"`
			OutputSchema json.RawMessage `json:"output_schema"`
			Access       string          `json:"access"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("the answer is not the described shape: %v", err)
	}
	if out.Name != testProviderName {
		t.Errorf("name = %q, want %q", out.Name, testProviderName)
	}
	if out.Title != "Terviseportaal" {
		t.Errorf("title = %q, want %q", out.Title, "Terviseportaal")
	}
	if len(out.Tools) != 2 {
		t.Fatalf("the answer has %d tools, want the provider's 2", len(out.Tools))
	}

	echo := out.Tools[0]
	if echo.Name != "echo" {
		t.Errorf("first tool = %q, want %q", echo.Name, "echo")
	}
	if echo.Description != "returns the given text and the identity of the subject" {
		t.Errorf("description = %q, want the provider's own text", echo.Description)
	}
	if got := echo.InputSchema["type"]; got != "object" {
		t.Errorf("input_schema type = %v, want %q", got, "object")
	}
	props, ok := echo.InputSchema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("input_schema properties = %v, want an object", echo.InputSchema["properties"])
	}
	if _, ok := props["text"]; !ok {
		t.Errorf("input_schema properties = %v, want them to name the argument %q", props, "text")
	}
	if echo.OutputSchema != nil {
		t.Errorf("output_schema = %s, want it omitted for a tool without one", echo.OutputSchema)
	}
	if strings.Contains(text, "output_schema") {
		t.Errorf("the answer mentions output_schema although no tool has one: %s", text)
	}
	if echo.Access != "read" {
		t.Errorf("echo access = %q, want %q", echo.Access, "read")
	}

	if big := out.Tools[1]; big.Name != "big" {
		t.Errorf("second tool = %q, want %q", big.Name, "big")
	}
	if big := out.Tools[1]; big.Access != "read" {
		t.Errorf("big access = %q, want %q", big.Access, "read")
	}
}

// TestDescribeServiceShowsAccess: every tool in the answer says whether it
// reads or writes, and the describe_service output schema names that field.
func TestDescribeServiceShowsAccess(t *testing.T) {
	f := newMetaFixtureWith(t, newMetaBroker(), []service.Provider{&writeProvider{}}, metaWriteGrants(metaPrincipal))

	res := f.call(toolDescribeService, map[string]any{"service": testProviderName})
	if res.IsError {
		t.Fatalf("describe_service answered an error: %s", resultText(t, res))
	}
	var out struct {
		Tools []struct {
			Name   string `json:"name"`
			Access string `json:"access"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
		t.Fatalf("describe_service answered something that is not JSON: %v", err)
	}
	if len(out.Tools) != 2 {
		t.Fatalf("describe_service answered %d tools, want 2", len(out.Tools))
	}
	if out.Tools[0].Name != "read" || out.Tools[0].Access != "read" {
		t.Errorf("first tool = {%q, %q}, want {%q, %q}",
			out.Tools[0].Name, out.Tools[0].Access, "read", "read")
	}
	if out.Tools[1].Name != "write" || out.Tools[1].Access != "write" {
		t.Errorf("second tool = {%q, %q}, want {%q, %q}",
			out.Tools[1].Name, out.Tools[1].Access, "write", "write")
	}
	requireMetaOutputSchemaHas(t, f, toolDescribeService, "access")
	requireStructuredMatchesText(t, res)
}

// TestListServicesShowsWrite: every actor in the answer carries the write
// permission of this token for that identity, and the list_services output
// schema names that field.
func TestListServicesShowsWrite(t *testing.T) {
	f := newMetaFixture(t, []store.Grant{
		{Service: testProviderName, PrincipalID: metaPrincipal, ActorID: metaPrincipal, Write: true},
		{Service: testProviderName, PrincipalID: metaPrincipal, ActorID: metaChildA, Write: false},
		{Service: testProviderName, PrincipalID: metaPrincipal, ActorID: metaChildB, Write: true},
	})

	res := f.call(toolListServices, nil)
	if res.IsError {
		t.Fatalf("list_services answered an error: %s", resultText(t, res))
	}
	want := `{"services":[{"name":"health","title":"Terviseportaal","state":"connected",` +
		`"actors":[` +
		`{"id":"P","name":"Mari","relation":"SELF","write":true},` +
		`{"id":"A","name":"Jaan","relation":"CHILD1","write":false},` +
		`{"id":"B","name":"Kadi","relation":"CHILD2","write":true}]}]}`
	if got := resultText(t, res); got != want {
		t.Errorf("list_services = %s, want %s", got, want)
	}
	requireMetaOutputSchemaHas(t, f, toolListServices, "write")
	requireStructuredMatchesText(t, res)
}

// requireStructuredMatchesText checks that a result carries both its text
// content and the same answer as structured content.
func requireStructuredMatchesText(t *testing.T, res *mcp.CallToolResult) {
	t.Helper()
	if res.StructuredContent == nil {
		t.Fatal("the result has no structured content, want it to match the text result")
	}
	structured, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	var fromText, fromStructured any
	if err := json.Unmarshal([]byte(resultText(t, res)), &fromText); err != nil {
		t.Fatalf("the text result is not JSON: %v", err)
	}
	if err := json.Unmarshal(structured, &fromStructured); err != nil {
		t.Fatalf("structured content is not JSON: %v", err)
	}
	if !reflect.DeepEqual(fromText, fromStructured) {
		t.Errorf("structured content = %s, want the same answer as the text result", structured)
	}
}

// requireMetaOutputSchemaHas checks that the MCP tool carries an output schema
// that mentions the given field.
func requireMetaOutputSchemaHas(t *testing.T, f *metaFixture, tool, field string) {
	t.Helper()
	res, err := f.sess.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, mt := range res.Tools {
		if mt.Name != tool {
			continue
		}
		if mt.OutputSchema == nil {
			t.Fatalf("%s has no output schema, want one naming %q", tool, field)
		}
		raw, err := json.Marshal(mt.OutputSchema)
		if err != nil {
			t.Fatalf("marshal the output schema of %s: %v", tool, err)
		}
		if !strings.Contains(string(raw), `"`+field+`"`) {
			t.Errorf("the output schema of %s does not name %q", tool, field)
		}
		return
	}
	t.Fatalf("ListTools did not include %s", tool)
}

// TestDescribeUnknownEqualsDenied: a service that does not exist and one the
// token may not use are answered with the same words, so that the answer does
// not disclose which names exist.
func TestDescribeUnknownEqualsDenied(t *testing.T) {
	granted := newMetaFixture(t, metaGrants(metaPrincipal))
	unknown := granted.call(toolDescribeService, map[string]any{"service": "nosuchservice"})
	if !unknown.IsError {
		t.Fatalf("describe_service of an unknown service succeeded: %s", resultText(t, unknown))
	}

	ungranted := newMetaFixture(t, []store.Grant{
		{Service: testProviderName, PrincipalID: "another-principal", ActorID: metaChildA},
	})
	denied := ungranted.call(toolDescribeService, map[string]any{"service": testProviderName})
	if !denied.IsError {
		t.Fatalf("describe_service of an ungranted service succeeded: %s", resultText(t, denied))
	}

	want := "denied: no access to this service"
	if got := resultText(t, unknown); got != want {
		t.Errorf("the answer for an unknown service = %q, want %q", got, want)
	}
	if got := resultText(t, denied); got != want {
		t.Errorf("the answer for an ungranted service = %q, want %q", got, want)
	}
}

// TestDescribeBadArguments: arguments our own code does not accept are a
// bad_request, and every one of them leaves one denied row saying so.
func TestDescribeBadArguments(t *testing.T) {
	cases := []struct {
		name string
		args json.RawMessage
	}{
		{"a number for the service", json.RawMessage(`{"service":1}`)},
		{"an unknown member", json.RawMessage(`{"zz":1}`)},
		{"a member in the wrong case", json.RawMessage(`{"Service":"health"}`)},
		{"a null member", json.RawMessage(`{"service":null}`)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newMetaFixture(t, metaGrants(metaPrincipal))

			res := f.call(toolDescribeService, c.args)
			if !res.IsError {
				t.Fatalf("describe_service accepted the arguments %s", c.args)
			}
			text := resultText(t, res)
			if !strings.HasPrefix(text, "bad_request: ") {
				t.Errorf("the answer = %q, want it to start with %q", text, "bad_request: ")
			}

			rows := f.auditRows()
			if len(rows) != 1 {
				t.Fatalf("the audit table has %d rows, want 1", len(rows))
			}
			if rows[0].Kind != "denied" {
				t.Errorf("kind = %q, want %q", rows[0].Kind, "denied")
			}
			if rows[0].Outcome != "bad_request" {
				t.Errorf("outcome = %q, want %q", rows[0].Outcome, "bad_request")
			}
			if rows[0].Tool != toolDescribeService {
				t.Errorf("tool = %q, want %q", rows[0].Tool, toolDescribeService)
			}
		})
	}
}

// TestStorageFailureRefusesAllTools: a store that cannot be used costs every
// tool its work. No handler reaches the broker or the providers, and each
// answers the storage failure.
func TestStorageFailureRefusesAllTools(t *testing.T) {
	f := newMetaFixture(t, metaGrants(metaPrincipal))
	a, ok, err := f.r.resolve(f.token)
	if err != nil || !ok {
		t.Fatalf("resolve of the fixture's own token: ok = %v, err = %v", ok, err)
	}
	if err := f.s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	ctx := context.WithValue(context.Background(), agentKey{}, a)

	cases := []struct{ tool, args string }{
		{toolListServices, `{}`},
		{toolDescribeService, `{"service":"health"}`},
		{toolCall, `{"service":"health","tool":"echo","args":{"text":"hi"}}`},
	}
	for _, c := range cases {
		t.Run(c.tool, func(t *testing.T) {
			res, err := toolHandler(t, f.r, c.tool)(ctx, callRequest(c.tool, c.args))
			if err != nil {
				t.Fatalf("the handler returned the Go error %v, want a tool error", err)
			}
			if res == nil || !res.IsError {
				t.Fatalf("the answer over a closed store is not a tool error")
			}
			if got, want := resultText(t, res), "storage_failed: storage unavailable"; got != want {
				t.Errorf("the answer = %q, want %q", got, want)
			}
		})
	}
}

// TestHandlerNeverReturnsGoError: a handler answers its failures in the result,
// never as a Go error, which the SDK would turn into a protocol error the
// agent cannot read as one of our codes.
func TestHandlerNeverReturnsGoError(t *testing.T) {
	f := newMetaFixture(t, metaGrants(metaPrincipal))
	a, ok, err := f.r.resolve(f.token)
	if err != nil || !ok {
		t.Fatalf("resolve of the fixture's own token: ok = %v, err = %v", ok, err)
	}
	noAgent := context.Background()
	withAgent := context.WithValue(context.Background(), agentKey{}, a)

	cases := []struct {
		name string
		tool string
		ctx  context.Context
		req  *mcp.CallToolRequest
	}{
		{"list_services without an agent", toolListServices, noAgent, callRequest(toolListServices, `{}`)},
		{"list_services with a nil request", toolListServices, noAgent, nil},
		{"describe_service with bad arguments", toolDescribeService, withAgent, callRequest(toolDescribeService, `{"zz":1}`)},
		{"describe_service of an unknown service", toolDescribeService, withAgent, callRequest(toolDescribeService, `{"service":"nosuchservice"}`)},
		{"call without an agent", toolCall, noAgent, callRequest(toolCall, `{"service":"health","tool":"echo"}`)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := toolHandler(t, f.r, c.tool)(c.ctx, c.req)
			if err != nil {
				t.Fatalf("the handler returned the Go error %v, want a tool error", err)
			}
			if res == nil || !res.IsError {
				t.Fatalf("the answer is not a tool error")
			}
		})
	}

	t.Run("every tool over a closed store", func(t *testing.T) {
		if err := f.s.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		for _, tool := range []string{toolListServices, toolDescribeService, toolCall} {
			res, err := toolHandler(t, f.r, tool)(withAgent, callRequest(tool, `{}`))
			if err != nil {
				t.Errorf("%s returned the Go error %v, want a tool error", tool, err)
			}
			if res == nil || !res.IsError {
				t.Errorf("%s over a closed store is not a tool error", tool)
			}
		}
	})
}

// switchingBroker is the fake broker with one trick: the first read of a
// service's identities replaces its session first, which is what a login in
// another window looks like between the two status reads of one list_services
// call.
type switchingBroker struct {
	*taratest.FakeBroker
	service string
	next    tara.Status
	actors  []tara.KnownActor
	once    sync.Once
}

func (b *switchingBroker) Actors(service string) ([]tara.KnownActor, error) {
	b.once.Do(func() {
		b.FakeBroker.SetStatus(b.next)
		b.FakeBroker.SetActors(b.service, b.actors)
	})
	return b.FakeBroker.Actors(service)
}

// TestListServicesDropsServiceWhenPrincipalChanges: the status and the
// identities are two reads, and the session can be replaced between them. The
// identities of the new principal - whose actor id overlaps the one the old
// grant names - must not be reported under the grant of the principal that is
// gone.
func TestListServicesDropsServiceWhenPrincipalChanges(t *testing.T) {
	broker := &switchingBroker{
		FakeBroker: newMetaBroker(),
		service:    testProviderName,
		next: tara.Status{
			Service:   testProviderName,
			Title:     "Terviseportaal",
			State:     tara.StateConnected,
			Principal: &tara.Actor{ID: "another-principal", Name: "Someone else", Kind: "person", Relation: "SELF"},
		},
		actors: []tara.KnownActor{
			{
				Actor:      tara.Actor{ID: "another-principal", Name: "Someone else", Kind: "person", Relation: "SELF"},
				Switchable: tara.SwitchYes,
			},
			{
				// The very actor id the old grant names, with the child of the
				// new principal behind it.
				Actor:      tara.Actor{ID: metaChildA, Name: "Impostor", Kind: "person", Relation: "CHILD1"},
				Switchable: tara.SwitchYes,
			},
		},
	}
	f := newMetaFixtureWith(t, broker, []service.Provider{testProvider{}}, metaGrants(metaChildA))

	res := f.call(toolListServices, nil)
	if res.IsError {
		t.Fatalf("list_services answered an error: %s", resultText(t, res))
	}
	if got, want := resultText(t, res), `{"services":[]}`; got != want {
		t.Errorf("list_services = %s, want %s: the service's principal changed between its two reads", got, want)
	}
}

// TestListServicesBadArguments: list_services takes no arguments, so any member
// of its argument object - and any argument that is not an object - is refused
// and audited as a denial.
func TestListServicesBadArguments(t *testing.T) {
	cases := []struct {
		name string
		args json.RawMessage
	}{
		{"an unknown member", json.RawMessage(`{"zz":1}`)},
		{"not an object", json.RawMessage(`[1]`)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newMetaFixture(t, metaGrants(metaPrincipal))

			res := f.call(toolListServices, c.args)
			if !res.IsError {
				t.Fatalf("list_services accepted the arguments %s", c.args)
			}
			text := resultText(t, res)
			if !strings.HasPrefix(text, "bad_request: ") {
				t.Errorf("the answer = %q, want it to start with %q", text, "bad_request: ")
			}

			rows := f.auditRows()
			if len(rows) != 1 {
				t.Fatalf("the audit table has %d rows, want 1", len(rows))
			}
			if rows[0].Kind != "denied" || rows[0].Outcome != "bad_request" {
				t.Errorf("audit row = kind %q outcome %q, want kind %q outcome %q",
					rows[0].Kind, rows[0].Outcome, "denied", "bad_request")
			}
			if rows[0].Tool != toolListServices {
				t.Errorf("tool = %q, want %q", rows[0].Tool, toolListServices)
			}
		})
	}
}

// TestDescribeServiceRequiresService: the service argument is required by the
// schema and by us. A call without it is a bad_request, not the denial of a
// service the agent never named.
func TestDescribeServiceRequiresService(t *testing.T) {
	f := newMetaFixture(t, metaGrants(metaPrincipal))

	res := f.call(toolDescribeService, map[string]any{})
	if !res.IsError {
		t.Fatalf("describe_service without a service succeeded: %s", resultText(t, res))
	}
	if got, want := resultText(t, res), "bad_request: service is required"; got != want {
		t.Errorf("the answer = %q, want %q", got, want)
	}

	rows := f.auditRows()
	if len(rows) != 1 {
		t.Fatalf("the audit table has %d rows, want 1", len(rows))
	}
	if rows[0].Kind != "denied" || rows[0].Outcome != "bad_request" {
		t.Errorf("audit row = kind %q outcome %q, want kind %q outcome %q",
			rows[0].Kind, rows[0].Outcome, "denied", "bad_request")
	}
	if rows[0].Tool != toolDescribeService {
		t.Errorf("tool = %q, want %q", rows[0].Tool, toolDescribeService)
	}
}

// bigProvider is testProvider whose only tool has a description longer than the
// result limit: describing it cannot be answered in one call.
type bigProvider struct{ testProvider }

func (bigProvider) Tools() []service.Tool {
	return []service.Tool{{
		Name:        "big",
		Description: strings.Repeat("d", tara.ResultLimit),
		InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
	}}
}

// brokenProvider is testProvider whose only tool carries a schema that is not
// JSON: the one way a provider can make describe_service fail to encode its
// answer.
type brokenProvider struct{ testProvider }

func (brokenProvider) Tools() []service.Tool {
	return []service.Tool{{
		Name:        "broken",
		Description: "a tool whose schema is not JSON",
		InputSchema: json.RawMessage(`{`),
	}}
}

// requireUpstreamFailure checks that a handler answered an upstream failure
// and recorded it as one, never as a successful call.
func requireUpstreamFailure(t *testing.T, res *mcp.CallToolResult, rows []store.AuditRow, tool, want string) {
	t.Helper()
	if !res.IsError {
		// The answer is not quoted: it may be the oversized result itself.
		t.Fatal("the call succeeded, want an upstream failure")
	}
	if got := resultText(t, res); got != want {
		t.Errorf("the answer = %q, want %q", got, want)
	}
	if len(rows) != 1 {
		t.Fatalf("the audit table has %d rows, want 1", len(rows))
	}
	if rows[0].Kind != "call" {
		t.Errorf("kind = %q, want %q", rows[0].Kind, "call")
	}
	if rows[0].Tool != tool {
		t.Errorf("tool = %q, want %q", rows[0].Tool, tool)
	}
	if rows[0].Outcome != "upstream_failure" {
		t.Errorf("outcome = %q, want %q: a result that could not be handed out is not ok",
			rows[0].Outcome, "upstream_failure")
	}
}

// TestListServicesResultTooLarge: an answer above the result limit is not sent
// and not recorded as ok.
func TestListServicesResultTooLarge(t *testing.T) {
	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name:      testProviderName,
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &tara.Actor{ID: metaPrincipal, Name: "Mari", Kind: "person", Relation: "SELF"},
		Actors: []tara.KnownActor{{
			Actor:      tara.Actor{ID: metaChildA, Name: strings.Repeat("n", tara.ResultLimit), Kind: "person", Relation: "CHILD1"},
			Switchable: tara.SwitchYes,
		}},
	})
	f := newMetaFixtureWith(t, broker, []service.Provider{testProvider{}}, metaGrants(metaChildA))

	requireUpstreamFailure(t, f.call(toolListServices, nil), f.auditRows(),
		toolListServices, "upstream_failure: result too large")
}

// TestDescribeServiceResultTooLarge: the same limit holds for the description
// of a service.
func TestDescribeServiceResultTooLarge(t *testing.T) {
	f := newMetaFixtureWith(t, newMetaBroker(), []service.Provider{bigProvider{}}, metaGrants(metaPrincipal))

	requireUpstreamFailure(t, f.call(toolDescribeService, map[string]any{"service": testProviderName}),
		f.auditRows(), toolDescribeService, "upstream_failure: result too large")
}

// TestDescribeServiceUnencodableResult: an answer that cannot be marshalled is
// an upstream failure, and the audit says so instead of ok.
func TestDescribeServiceUnencodableResult(t *testing.T) {
	f := newMetaFixtureWith(t, newMetaBroker(), []service.Provider{brokenProvider{}}, metaGrants(metaPrincipal))

	requireUpstreamFailure(t, f.call(toolDescribeService, map[string]any{"service": testProviderName}),
		f.auditRows(), toolDescribeService, "upstream_failure: result could not be encoded")
}

// TestOkResultNeverReturnsGoError: okResult hands its own failures back inside
// the result as upstream failures, and never as a Go error that a handler would
// return to the SDK as a protocol error.
func TestOkResultNeverReturnsGoError(t *testing.T) {
	cases := []struct {
		name string
		v    any
		want string
	}{
		{
			name: "a value that cannot be marshalled",
			v: struct {
				S json.RawMessage `json:"s"`
			}{S: json.RawMessage(`{`)},
			want: "upstream_failure: result could not be encoded",
		},
		{
			name: "a value above the result limit",
			v:    strings.Repeat("x", tara.ResultLimit),
			want: "upstream_failure: result too large",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := okResult(c.v)
			if err != nil {
				t.Fatalf("okResult returned the Go error %v, want a nil error and a tool error", err)
			}
			if res == nil || !res.IsError {
				t.Fatal("okResult answered no tool error")
			}
			if got := resultText(t, res); got != c.want {
				t.Errorf("the answer = %q, want %q", got, c.want)
			}
		})
	}

	t.Run("a value that fits", func(t *testing.T) {
		res, err := okResult(map[string]string{"text": "hi"})
		if err != nil {
			t.Fatalf("okResult returned the Go error %v, want a nil error", err)
		}
		if res == nil || res.IsError {
			t.Fatal("okResult refused a value that fits")
		}
		if got, want := resultText(t, res), `{"text":"hi"}`; got != want {
			t.Errorf("the answer = %q, want %q", got, want)
		}
	})
}

// describeToolNames returns the "name:access" strings of a describe_service
// answer, so that a failure names the tools without printing whole structs.
func describeToolNames(t *testing.T, res *mcp.CallToolResult) []string {
	t.Helper()
	var out struct {
		Tools []struct {
			Name   string `json:"name"`
			Access string `json:"access"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
		t.Fatalf("describe_service answered something that is not JSON: %v", err)
	}
	names := make([]string, len(out.Tools))
	for i, tool := range out.Tools {
		names[i] = tool.Name + ":" + tool.Access
	}
	return names
}

// TestDescribeHidesForbiddenTools: describe_service leaves out every tool that
// the token's grants refuse for all identities under the current principal,
// and keeps a tool when at least one granted identity may call it.
func TestDescribeHidesForbiddenTools(t *testing.T) {
	cases := []struct {
		name   string
		grants []store.Grant
		want   []string
	}{
		{
			name: "limited to one tool",
			grants: []store.Grant{{
				Service: testProviderName, PrincipalID: metaPrincipal, ActorID: metaPrincipal,
				Tools: []store.ToolAccess{{Name: "read"}},
			}},
			want: []string{"read:read"},
		},
		{
			name: "write entry without Write hides the write tool",
			grants: []store.Grant{{
				Service: testProviderName, PrincipalID: metaPrincipal, ActorID: metaPrincipal,
				Tools: []store.ToolAccess{{Name: "read"}, {Name: "write", Write: false}},
			}},
			want: []string{"read:read"},
		},
		{
			name: "a tool shown when another granted identity may call it",
			grants: []store.Grant{
				{
					Service: testProviderName, PrincipalID: metaPrincipal, ActorID: metaPrincipal,
					Tools: []store.ToolAccess{{Name: "read"}},
				},
				{
					Service: testProviderName, PrincipalID: metaPrincipal, ActorID: metaChildA,
					Tools: []store.ToolAccess{{Name: "write", Write: true}},
				},
			},
			want: []string{"read:read", "write:write"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newMetaFixtureWith(t, newMetaBroker(), []service.Provider{&writeProvider{}}, c.grants)
			res := f.call(toolDescribeService, map[string]any{"service": testProviderName})
			if res.IsError {
				t.Fatalf("describe_service answered an error: %s", resultText(t, res))
			}
			got := describeToolNames(t, res)
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("describe_service tools = %v, want %v", got, c.want)
			}
		})
	}
}

// TestMetaToolsNotLimited: a limited grant still lists and describes its
// service; only the service's own tools are limited by the list.
func TestMetaToolsNotLimited(t *testing.T) {
	grants := []store.Grant{{
		Service: testProviderName, PrincipalID: metaPrincipal, ActorID: metaPrincipal,
		Tools: []store.ToolAccess{{Name: "echo"}},
	}}
	f := newMetaFixture(t, grants)

	listRes := f.call(toolListServices, nil)
	if listRes.IsError {
		t.Fatalf("list_services was refused for a limited token: %s", resultText(t, listRes))
	}
	wantList := `{"services":[{"name":"health","title":"Terviseportaal","state":"connected",` +
		`"actors":[{"id":"P","name":"Mari","relation":"SELF","write":false}]}]}`
	if got := resultText(t, listRes); got != wantList {
		t.Errorf("list_services = %s, want %s", got, wantList)
	}

	describeRes := f.call(toolDescribeService, map[string]any{"service": testProviderName})
	if describeRes.IsError {
		t.Fatalf("describe_service was refused for a limited token: %s", resultText(t, describeRes))
	}
	if got, want := describeToolNames(t, describeRes), []string{"echo:read"}; !reflect.DeepEqual(got, want) {
		t.Errorf("describe_service tools = %v, want %v", got, want)
	}

	bigRes := f.call(toolCall, callPayload(testProviderName, "big", map[string]any{"n": 1}, ""))
	if !bigRes.IsError {
		t.Fatalf("big ran although the list names only echo: %s", resultText(t, bigRes))
	}
	if got, want := resultText(t, bigRes), "denied: this token may not use this tool"; got != want {
		t.Errorf("the answer for big = %q, want %q", got, want)
	}

	if res := f.call(toolListServices, nil); res.IsError {
		t.Errorf("list_services was refused after a limited call: %s", resultText(t, res))
	}
	if res := f.call(toolDescribeService, map[string]any{"service": testProviderName}); res.IsError {
		t.Errorf("describe_service was refused after a limited call: %s", resultText(t, res))
	}
}

// TestCareStoredDiscovery: care_team is an independently grantable read of the
// service tool list. A limited profile grant neither describes it nor calls it,
// a limited care_team grant describes and serves it even while disconnected,
// an all-tools read includes it, and no new MCP meta-tool appears.
func TestCareStoredDiscovery(t *testing.T) {
	providers := []service.Provider{health.New(health.Options{})}
	atOld := tokenTestNow.Unix() - 400*24*3600

	t.Run("profile grant hides and refuses care_team", func(t *testing.T) {
		broker := newCareTeamBroker(tara.StateConnected)
		f := newMetaFixtureWithSetup(t, broker, providers, func(s *store.Store) []store.Grant {
			seedCareService(t, s, "health", careParentCode, careChildCode)
			recordCareForTest(t, s, careParentCode, "GP-D1", "Doctor One", "List", "00000001", "Clinic", "PC", "Platform", "clinic.example", atOld)
			return []store.Grant{{
				Service: "health", PrincipalID: careParentCode, ActorID: careParentCode,
				Tools: []store.ToolAccess{{Name: "profile"}},
			}}
		})
		res := f.call(toolDescribeService, map[string]any{"service": "health"})
		if res.IsError {
			t.Fatalf("describe_service was refused: %s", resultText(t, res))
		}
		got := describeToolNames(t, res)
		want := []string{"profile:read"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("describe_service tools = %v, want %v", got, want)
		}
		callRes := f.call(toolCall, callPayload("health", "care_team", nil, ""))
		requireCareCallError(t, callRes, tara.CodeDenied, "this token may not use this tool")
		requireNoBrokerRuns(t, broker)
	})

	t.Run("care_team grant is discovered and served while disconnected", func(t *testing.T) {
		broker := newCareTeamBroker(tara.StateNotConnected)
		f := newMetaFixtureWithSetup(t, broker, providers, func(s *store.Store) []store.Grant {
			seedCareService(t, s, "health", careParentCode, careChildCode)
			recordCareForTest(t, s, careParentCode, "GP-D2", "Doctor Two", "List Two", "00000002", "Clinic Two", "PC2", "Platform Two", "clinic2.example", atOld)
			return []store.Grant{{
				Service: "health", PrincipalID: careParentCode, ActorID: careParentCode,
				Tools: []store.ToolAccess{{Name: "care_team"}},
			}}
		})
		res := f.call(toolDescribeService, map[string]any{"service": "health"})
		if res.IsError {
			t.Fatalf("describe_service was refused: %s", resultText(t, res))
		}
		got := describeToolNames(t, res)
		want := []string{"care_team:read"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("describe_service tools = %v, want %v", got, want)
		}
		callRes := f.call(toolCall, callPayload("health", "care_team", nil, ""))
		_, _, data := decodeCareAnswer(t, callRes)
		if data.Current == nil {
			t.Fatal("current is null, want the stored route while disconnected")
		}
		if data.Current.GP.Code != "GP-D2" {
			t.Errorf("current gp.code = %q, want %q", data.Current.GP.Code, "GP-D2")
		}
		if !sameInt64PtrValue(data.LastCheckedAt, careInt64Ptr(atOld)) {
			t.Errorf("last_checked_at is not the stored check time")
		}
		requireNoBrokerRuns(t, broker)
	})

	t.Run("empty history is unknown", func(t *testing.T) {
		broker := newCareTeamBroker(tara.StateConnected)
		f := newMetaFixtureWithSetup(t, broker, providers, func(s *store.Store) []store.Grant {
			seedCareService(t, s, "health", careParentCode, careChildCode)
			return []store.Grant{{
				Service: "health", PrincipalID: careParentCode, ActorID: careParentCode,
				Tools: []store.ToolAccess{{Name: "care_team"}},
			}}
		})
		res := f.call(toolCall, callPayload("health", "care_team", nil, ""))
		text := resultText(t, res)
		if res.IsError {
			t.Fatalf("care_team refused an empty history: %s", text)
		}
		for _, want := range []string{`"current":null`, `"last_checked_at":null`, `"changed_at":null`, `"previous":[]`, `"complete":true`} {
			if !strings.Contains(text, want) {
				t.Errorf("the unknown care answer does not contain %s", want)
			}
		}
		if strings.Contains(text, `"next_before"`) {
			t.Error("the unknown care answer carries next_before, want it omitted")
		}
		_, _, data := decodeCareAnswer(t, res)
		if data.Current != nil || data.LastCheckedAt != nil || data.ChangedAt != nil || data.StaleHint || len(data.Previous) != 0 || !data.Complete {
			t.Error("the decoded unknown care answer is not the all-null empty shape")
		}
		requireNoBrokerRuns(t, broker)
	})

	t.Run("all-tools read includes care_team", func(t *testing.T) {
		broker := newCareTeamBroker(tara.StateConnected)
		f := newMetaFixtureWithSetup(t, broker, providers, func(s *store.Store) []store.Grant {
			seedCareService(t, s, "health", careParentCode, careChildCode)
			return []store.Grant{{
				Service: "health", PrincipalID: careParentCode, ActorID: careParentCode,
			}}
		})
		res := f.call(toolDescribeService, map[string]any{"service": "health"})
		if res.IsError {
			t.Fatalf("describe_service was refused: %s", resultText(t, res))
		}
		got := describeToolNames(t, res)
		hasCare, hasProfile := false, false
		for _, name := range got {
			switch name {
			case "care_team:read":
				hasCare = true
			case "profile:read":
				hasProfile = true
			}
		}
		if !hasCare {
			t.Error("describe_service of an all-tools read token omits care_team:read")
		}
		if !hasProfile {
			t.Error("describe_service of an all-tools read token omits profile:read")
		}

		listRes, err := f.sess.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatalf("ListTools: %v", err)
		}
		want := map[string]bool{"call": true, "describe_service": true, "list_services": true}
		if len(listRes.Tools) != len(want) {
			t.Fatalf("ListTools returned %d meta-tools, want %d", len(listRes.Tools), len(want))
		}
		for _, tool := range listRes.Tools {
			if !want[tool.Name] {
				t.Errorf("ListTools returned an unexpected meta-tool %q", tool.Name)
			}
			delete(want, tool.Name)
		}
		if len(want) != 0 {
			t.Errorf("ListTools omitted %d of the three meta-tools", len(want))
		}
	})
}

// TestEffectVisible: describe_service carries the fixed effect label of the one
// tool that has it, omits the field on ordinary read tools, and the output
// schema names the field. The real fines plugin supplies the declarations.
func TestEffectVisible(t *testing.T) {
	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name:      "fines",
		Title:     "Hoiatustrahvid",
		State:     tara.StateConnected,
		Principal: &tara.Actor{ID: metaPrincipal, Name: "Mari", Kind: "person", Relation: "SELF"},
	})
	f := newMetaFixtureWith(t, broker, []service.Provider{fines.Plugin()}, []store.Grant{
		{Service: "fines", PrincipalID: metaPrincipal, ActorID: metaPrincipal},
	})

	res := f.call(toolDescribeService, map[string]any{"service": "fines"})
	if res.IsError {
		t.Fatalf("describe_service answered an error: %s", resultText(t, res))
	}
	var out struct {
		Tools []struct {
			Name        string  `json:"name"`
			Description string  `json:"description"`
			Access      string  `json:"access"`
			Effect      *string `json:"effect"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
		t.Fatalf("describe_service answered something that is not JSON: %v", err)
	}
	if len(out.Tools) != 3 {
		t.Fatalf("describe_service answered %d tools, want 3", len(out.Tools))
	}
	seen := make(map[string]bool, len(out.Tools))
	for _, tool := range out.Tools {
		if seen[tool.Name] {
			t.Errorf("describe_service returned tool %q twice", tool.Name)
		}
		seen[tool.Name] = true
		if tool.Access != "read" {
			t.Errorf("tool %q access = %q, want %q", tool.Name, tool.Access, "read")
		}
		if tool.Name == "fine" {
			if tool.Effect == nil {
				t.Fatal("describe_service omits the effect of the fine tool")
			}
			if *tool.Effect != "acknowledges receipt" {
				t.Errorf("fine effect = %q, want %q", *tool.Effect, "acknowledges receipt")
			}
			if !strings.Contains(tool.Description, "confirms to the police") {
				t.Error("fine description no longer explains the confirmation")
			}
			continue
		}
		if tool.Effect != nil {
			t.Errorf("tool %q carries an effect, want none", tool.Name)
		}
	}
	for _, name := range []string{"whoami", "fines", "fine"} {
		if !seen[name] {
			t.Errorf("describe_service omitted tool %q", name)
		}
	}
	requireMetaOutputSchemaHas(t, f, toolDescribeService, "effect")
	requireStructuredMatchesText(t, res)
}

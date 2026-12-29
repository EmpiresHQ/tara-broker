package taratest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The synthetic identities the suite runs a plugin as. They are not personal
// codes and never appear in a failure message.
const (
	conformanceSubject      = "SUBJ-7c1e9a44"
	conformanceOtherSubject = "SUBJ-e5a20b17"
	conformancePrincipal    = "PRIN-3b8f0d52"
	conformanceChild        = "CHLD-4b5a6978"
	conformanceMarker       = "CONFORMANCE-MARKER-7f3a"
	// conformanceMarkerPrefix is what a leaked body is recognised by: a plugin
	// may repeat the beginning of the marker alone.
	conformanceMarkerPrefix = "CONFORMANCE-MARKER"
)

const (
	// resultHeadroom is the room the suite insists on below tara.ResultLimit:
	// a plugin that only just fits is one field away from being refused.
	resultHeadroom = 2048
	// maxDescription is the longest tool description the suite accepts.
	maxDescription = 400
	// storedDefaultLimit and storedMaxLimit are the section 11 stored care
	// query bounds: the default page size and the largest accepted page size.
	storedDefaultLimit = 5
	storedMaxLimit     = 20
)

var (
	serviceNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	toolNamePattern    = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// ToolCase gives the suite what it needs to run one tool successfully.
// A tool with several branches (for example one per document kind) has
// several cases with different names.
type ToolCase struct {
	Name      string            // unique among the cases; used in subtest names
	Tool      string            // tool name
	Args      string            // valid JSON arguments, "" for none
	Responses map[string]string // endpoint name -> body of a 200 answer
	// Script optionally installs ordered answers or scoped request checks on
	// the case client after Responses; nil leaves the case unchanged.
	Script func(*FakeClient)
	// SubjectID, when non-empty, is a self-only fixture's supplied subject used
	// in both roles (subject and principal). Empty keeps the distinct principal.
	SubjectID string
	// Hold names the write endpoint of a two-step booking that only reserves:
	// it lapses by itself, so its failure means nothing was booked. The tool
	// must then return a service.Booking and send its other write once.
	Hold string
	// Unknown is the text a lost write must carry instead of the default one;
	// it must be a text the core lets through.
	Unknown string
	// SharedWrite marks a write whose contract returns service.WriteResult
	// instead of the older service.Delivery receipt.
	SharedWrite bool
}

// IdentityCase lets the suite exercise the service methods. Responses hold
// 200 answers for the endpoints those methods use, for a session whose
// principal and current subject is the person with id PrincipalID.
type IdentityCase struct {
	PrincipalID string
	ChildID     string            // an id the principal may switch to; "" if none
	Responses   map[string]string // endpoint name -> body of a 200 answer
}

// Failure is one problem the suite found, in the subtest it belongs to.
type Failure struct {
	Subtest string
	Msg     string
}

// CheckProvider runs the conformance checks as subtests of t.
// Every tool of p must have at least one ToolCase.
func CheckProvider(t *testing.T, p service.Provider, cases []ToolCase, id IdentityCase) {
	t.Helper()
	failures, names := runChecks(p, cases, id)

	byName := make(map[string][]Failure, len(failures))
	for _, f := range failures {
		byName[f.Subtest] = append(byName[f.Subtest], f)
	}
	for _, name := range names {
		name := name
		t.Run(name, func(t *testing.T) {
			for _, f := range byName[name] {
				t.Error(f.Msg)
			}
		})
	}
}

// check runs the same suite as CheckProvider and returns what it found. It is
// the suite's own test seam: *testing.T cannot be faked.
func check(p service.Provider, cases []ToolCase, id IdentityCase) []Failure {
	failures, _ := runChecks(p, cases, id)
	return failures
}

// runChecks runs the suite and reports both what it found and every subtest it
// ran, so a test can tell a row that passed from a row that never ran.
func runChecks(p service.Provider, cases []ToolCase, id IdentityCase) ([]Failure, []string) {
	s := newSuite(p, cases, id)
	s.runAll()
	return s.failures, s.names
}

// suite runs the checks of one provider and remembers the subtests it ran.
type suite struct {
	p        service.Provider
	cases    []ToolCase
	id       IdentityCase
	names    []string // every subtest, in the order the suite ran it
	failures []Failure
}

func newSuite(p service.Provider, cases []ToolCase, id IdentityCase) *suite {
	return &suite{p: p, cases: cases, id: id}
}

// run executes one subtest and records what it found.
func (s *suite) run(name string, fn func() []string) {
	s.names = append(s.names, name)
	for _, msg := range s.safely(fn) {
		s.failures = append(s.failures, Failure{Subtest: name, Msg: msg})
	}
}

// safely runs one subtest. A panic is a failure of that subtest, not of the
// suite. The panic value is not repeated: it may carry a portal body.
func (s *suite) safely(fn func() []string) (msgs []string) {
	defer func() {
		if r := recover(); r != nil {
			msgs = append(msgs, fmt.Sprintf("panicked while running this check (%T)", r))
		}
	}()
	return fn()
}

// runAll runs the subtests of the table in docs/plan/EM-mocks.md, EM-T3.
func (s *suite) runAll() {
	s.run("declarations", s.checkDeclarations)
	s.run("tools/names", s.checkToolNames)
	s.run("tools/stored", s.checkStoredTools)

	for _, tool := range s.tools() {
		if tool.Name == "" {
			continue // tools/names reports the unnamed tool
		}
		tool := tool
		s.run("tools/"+tool.Name+"/schema", func() []string { return s.checkToolSchema(tool) })
	}

	for _, c := range s.cases {
		c := c
		if _, stored := s.storedCaseTool(c); stored {
			s.run("stored/"+c.Name+"/query", func() []string { return s.checkStoredQuery(c) })
			s.run("stored/"+c.Name+"/unknown-argument", func() []string { return s.checkStoredUnknown(c) })
			s.run("stored/"+c.Name+"/malformed", func() []string { return s.checkStoredMalformed(c) })
			continue
		}
		s.run("cases/"+c.Name+"/ok", func() []string { return s.checkCaseOK(c) })
		s.run("cases/"+c.Name+"/unknown-argument", func() []string { return s.checkCaseUnknown(c) })
		s.run("cases/"+c.Name+"/unauthorized", func() []string { return s.checkCaseStatus(c, 401) })
		s.run("cases/"+c.Name+"/forbidden", func() []string { return s.checkCaseStatus(c, 403) })
		s.run("cases/"+c.Name+"/server-error", func() []string { return s.checkCaseServerError(c) })
		s.run("cases/"+c.Name+"/transport", func() []string { return s.checkCaseTransport(c) })
		s.run("cases/"+c.Name+"/garbage", func() []string { return s.checkCaseGarbage(c) })
		s.run("cases/"+c.Name+"/subject", func() []string { return s.checkCaseSubject(c) })
		if tool, ok := s.caseTool(c); ok && tool.Write {
			if tool.Confirmed {
				s.run("cases/"+c.Name+"/confirm", func() []string { return s.checkConfirmedOK(c, tool) })
				s.run("cases/"+c.Name+"/write-sibling", func() []string { return s.checkConfirmedSibling(c, tool) })
				s.run("cases/"+c.Name+"/write-lost", func() []string {
					return s.checkConfirmedAnswer(c, tool, 0, "", true, "a lost named write answer")
				})
				s.run("cases/"+c.Name+"/write-500", func() []string {
					return s.checkConfirmedAnswer(c, tool, 500, conformanceMarker, false, "a 500 answer after a named write")
				})
				s.run("cases/"+c.Name+"/write-204", func() []string {
					return s.checkConfirmedAnswer(c, tool, 204, "", false, "an empty 204 answer after a named write")
				})
				s.run("cases/"+c.Name+"/write-malformed", func() []string {
					return s.checkConfirmedAnswer(c, tool, 200, "not json", false, "a malformed 200 answer after a named write")
				})
			} else {
				s.run("cases/"+c.Name+"/write-sibling", func() []string { return s.checkCaseWriteSibling(c, tool) })
				s.run("cases/"+c.Name+"/write-204", func() []string {
					return s.checkCaseWriteAnswer(c, tool, 204, "", "an empty 204 answer after a named write")
				})
				s.run("cases/"+c.Name+"/write-lost", func() []string { return s.checkCaseWriteLost(c, tool) })
				s.run("cases/"+c.Name+"/write-500", func() []string {
					return s.checkCaseWritePostDispatch(c, tool, 500, conformanceMarker, "a 500 answer after a named write")
				})
				s.run("cases/"+c.Name+"/write-malformed", func() []string {
					return s.checkCaseWriteAnswer(c, tool, 200, "not json", "a malformed 200 answer after a named write")
				})
			}
		}
	}

	s.run("stateless", s.checkStateless)
	s.run("service/liveness", s.checkLiveness)
	if s.requiresRefresh() {
		s.run("service/refresh", s.checkRefresh)
	}
	s.run("service/complete-login", s.checkCompleteLogin)
	if identity, ok := s.p.(tara.IdentityService); ok {
		s.run("service/current", func() []string { return s.checkCurrent(identity) })
		if s.id.ChildID != "" {
			s.run("service/switch", func() []string { return s.checkSwitch(identity) })
		}
		s.run("service/list-actors", func() []string { return s.checkListActors(identity) })
	}
	if self, ok := s.p.(tara.SelfVerifier); ok {
		s.run("service/verify-self", func() []string { return s.checkVerifySelf(self) })
	}
}

// findings collects the problems of one subtest. A message names what was
// wrong; it never repeats a value that could be a secret.
type findings struct {
	msgs []string
}

func (f *findings) add(format string, args ...any) {
	f.msgs = append(f.msgs, fmt.Sprintf(format, args...))
}

func (f *findings) want(ok bool, format string, args ...any) {
	if !ok {
		f.add(format, args...)
	}
}

// tools returns the provider's tools, or nil when Tools panicked. The panic is
// reported by the tools/names subtest, which calls Tools itself.
func (s *suite) tools() (tools []service.Tool) {
	defer func() {
		if recover() != nil {
			tools = nil
		}
	}()
	return s.p.Tools()
}

// caseTool finds the declared tool a case names, including its handler.
func (s *suite) caseTool(c ToolCase) (service.Tool, bool) {
	for _, tool := range s.tools() {
		if tool.Name == c.Tool && tool.Handler != nil {
			return tool, true
		}
	}
	return service.Tool{}, false
}

// caseHandler finds the handler of the tool a case names.
func (s *suite) caseHandler(c ToolCase) (service.Handler, bool) {
	tool, ok := s.caseTool(c)
	if !ok {
		return nil, false
	}
	return tool.Handler, true
}

// handlerOf returns the handler a case names. When the provider does not
// offer that tool with a handler, it records a failure and the case is skipped.
func (s *suite) handlerOf(c ToolCase, r *findings) (service.Handler, bool) {
	h, ok := s.caseHandler(c)
	if !ok {
		r.add("case %q names tool %q, which the provider does not offer with a handler", c.Name, c.Tool)
	}
	return h, ok
}

// storedCaseTool returns the declared tool of a case when it is a stored read
// handler. Such a tool never runs the ordinary HTTP case rows.
func (s *suite) storedCaseTool(c ToolCase) (service.Tool, bool) {
	for _, tool := range s.tools() {
		if tool.Name == c.Tool && tool.StoredRead != "" {
			return tool, true
		}
	}
	return service.Tool{}, false
}

// checkStoredTools validates the stored read declarations: only the one
// registered care source may offer it, it must be the closed care_team query,
// it must not write and it must have no effect.
func (s *suite) checkStoredTools() []string {
	r := &findings{}
	_, isCareSource := s.p.(tara.CareSource)
	stored := 0
	for _, tool := range s.tools() {
		if tool.StoredRead == "" {
			continue
		}
		stored++
		r.want(stored == 1, "the provider offers more than one stored read tool")
		r.want(isCareSource, "tool %q declares a stored read, but the provider is not the care source", tool.Name)
		r.want(tool.Name == "care_team" && tool.StoredRead == "care_team",
			"tool %q: the stored read descriptor must be named care_team", tool.Name)
		r.want(!tool.Write, "tool %q: a stored read must not write", tool.Name)
		r.want(tool.Effect == "", "tool %q: a stored read must have no effect", tool.Name)
	}
	return r.msgs
}

// expectedStoredQuery computes the CareQuery the handler must return for valid
// stored case arguments. Omitted members take their defaults; explicitly sent
// zero values are invalid.
func expectedStoredQuery(args string) (service.CareQuery, bool) {
	var q service.CareQuery
	if err := service.DecodeArgs(json.RawMessage(args), &q); err != nil {
		return service.CareQuery{}, false
	}
	hasBefore, hasLimit := false, false
	body := strings.TrimSpace(args)
	if body != "" && body != "null" {
		var members map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &members); err != nil || members == nil {
			return service.CareQuery{}, false
		}
		_, hasBefore = members["before"]
		_, hasLimit = members["limit"]
	}
	if hasBefore {
		if q.Before <= 0 {
			return service.CareQuery{}, false
		}
	} else {
		q.Before = 0
	}
	if hasLimit {
		if q.Limit < 1 || q.Limit > storedMaxLimit {
			return service.CareQuery{}, false
		}
	} else {
		q.Limit = storedDefaultLimit
	}
	return q, true
}

// storedClientProbe is the instrumented client handed to a stored read query.
// It records every attempt to use the client, including the optional
// observation reporters, while still behaving like a minimal tara.Client.
type storedClientProbe struct {
	attempts int
}

var (
	_ tara.Client           = (*storedClientProbe)(nil)
	_ tara.SelfReporter     = (*storedClientProbe)(nil)
	_ tara.CareReporter     = (*storedClientProbe)(nil)
	_ tara.PracticeReporter = (*storedClientProbe)(nil)
)

func (p *storedClientProbe) note() error {
	p.attempts++
	return tara.Errf(tara.CodeBadRequest, "operation is over")
}

func (p *storedClientProbe) Do(context.Context, tara.Request) (*tara.Response, error) {
	return nil, p.note()
}

func (p *storedClientProbe) ReportSelf(tara.Actor, string) error {
	return p.note()
}

func (p *storedClientProbe) ReportCare(tara.CareData) error {
	return p.note()
}

func (p *storedClientProbe) ReportPractice(tara.PracticeEvidence) error {
	return p.note()
}

// runStoredProbe runs one stored query with an instrumented client and reports
// its result, error and client attempt count.
func runStoredProbe(h service.Handler, args json.RawMessage) (any, error, int) {
	probe := &storedClientProbe{}
	subject, principal := suiteActors()
	op := &tara.Op{Client: probe, Subject: subject, Principal: principal, Now: fakeNow}
	result, err := h(context.Background(), op, args)
	return result, err, probe.attempts
}

// checkStoredResult compares one stored handler result with the exact query it
// must return.
func checkStoredResult(r *findings, what string, result any, want service.CareQuery) {
	got, ok := result.(service.CareQuery)
	if !ok {
		r.add("%s returned %T, want service.CareQuery", what, result)
		return
	}
	r.want(got == want, "%s returned before %d limit %d, want before %d limit %d",
		what, got.Before, got.Limit, want.Before, want.Limit)
}

// checkStoredQuery runs the dedicated stored read case: a pure query decoder
// that works with a nil operation, returns the bounded CareQuery and never
// touches a client. Every query, including the empty one, runs both with a nil
// operation and with an instrumented client.
func (s *suite) checkStoredQuery(c ToolCase) []string {
	r := &findings{}
	h, ok := s.handlerOf(c, r)
	if !ok {
		return r.msgs
	}
	expected, ok := expectedStoredQuery(c.Args)
	if !ok {
		r.add("the stored case arguments are not a valid care query")
		return r.msgs
	}
	checkStoredQueryCall(r, h, nil, "empty arguments",
		service.CareQuery{Before: 0, Limit: storedDefaultLimit})
	checkStoredQueryCall(r, h, json.RawMessage(c.Args), "case arguments", expected)
	return r.msgs
}

// checkStoredQueryCall runs one accepted query with and without a client and
// requires the exact CareQuery and no client attempt.
func checkStoredQueryCall(r *findings, h service.Handler, args json.RawMessage, what string, expected service.CareQuery) {
	result, err := h(context.Background(), nil, args)
	if err != nil {
		r.add("%s with a nil operation returned an error: code %q", what, tara.CodeOf(err))
	} else {
		checkStoredResult(r, what+" with a nil operation", result, expected)
	}
	result, err, attempts := runStoredProbe(h, args)
	if err != nil {
		r.add("%s with an instrumented client returned an error: code %q", what, tara.CodeOf(err))
	} else {
		checkStoredResult(r, what+" with an instrumented client", result, expected)
	}
	r.want(attempts == 0, "%s attempted to use the client %d time(s), want none", what, attempts)
}

// checkStoredRefusal runs one refused query with and without a client and
// requires the fixed bad_request, no result and no client attempt.
func checkStoredRefusal(r *findings, h service.Handler, args json.RawMessage, what string) {
	checkOne := func(situation string, result any, err error, attempts int) {
		var te *tara.Error
		r.want(errors.As(err, &te) && te.Code == tara.CodeBadRequest,
			"%s with %s was not refused with code %q (got %q)",
			what, situation, tara.CodeBadRequest, tara.CodeOf(err))
		r.want(result == nil, "%s with %s returned a result, want none", what, situation)
		r.want(attempts == 0, "%s with %s attempted to use the client %d time(s), want none",
			what, situation, attempts)
	}
	result, err := h(context.Background(), nil, args)
	checkOne("a nil operation", result, err, 0)
	result, err, attempts := runStoredProbe(h, args)
	checkOne("an instrumented client", result, err, attempts)
}

// checkStoredUnknown requires the stored handler to refuse an unknown argument
// with no result, with and without a client.
func (s *suite) checkStoredUnknown(c ToolCase) []string {
	r := &findings{}
	h, ok := s.handlerOf(c, r)
	if !ok {
		return r.msgs
	}
	args, ok := withUnknownArgument(c.Args)
	if !ok {
		r.add("the stored case arguments are not a JSON object")
		return r.msgs
	}
	checkStoredRefusal(r, h, json.RawMessage(args), "an unknown argument")
	return r.msgs
}

// checkStoredMalformed requires the stored handler to refuse malformed query
// arguments and out-of-bounds values with the fixed bad_request, with and
// without a client.
func (s *suite) checkStoredMalformed(c ToolCase) []string {
	r := &findings{}
	h, ok := s.handlerOf(c, r)
	if !ok {
		return r.msgs
	}
	probes := []struct{ name, args string }{
		{"negative cursor", `{"before":-1}`},
		{"explicit zero cursor", `{"before":0}`},
		{"explicit zero cursor with limit", `{"before":0,"limit":3}`},
		{"negative limit", `{"limit":-1}`},
		{"explicit zero limit", `{"limit":0}`},
		{"explicit zero limit with cursor", `{"before":7,"limit":0}`},
		{"limit over maximum", `{"limit":21}`},
		{"null member", `{"limit":null}`},
		{"non-object", `[]`},
		{"malformed JSON", `{`},
	}
	for _, probe := range probes {
		checkStoredRefusal(r, h, json.RawMessage(probe.args), probe.name)
	}
	return r.msgs
}

// runToolCase runs one tool handler as the core would: an agent-mode client
// and the Op of taratest.NewOp.
func runToolCase(h service.Handler, client *FakeClient, subject, principal tara.Actor, args string) (any, error) {
	op := NewOp(client, subject, principal)
	return h(context.Background(), op, json.RawMessage(args))
}

// caseClientBase is the tool-scoped client of one case without the case's
// answers, for the refusal and default-answer rows.
func (s *suite) caseClientBase(c ToolCase) *FakeClient {
	if tool, ok := s.caseTool(c); ok {
		return NewToolClient(s.p, tool.Name, tool.Write && !tool.Confirmed)
	}
	return NewFakeClient(s.p, true)
}

// caseClient is the tool-scoped client of one case: it carries the selected
// tool's exact authority and the case's endpoint answers. Multiple endpoints
// sharing one path are answered by their own endpoint names. A case Script is
// applied last, so it can install ordered answers or request checks.
func (s *suite) caseClient(c ToolCase) *FakeClient {
	return s.clientWithAnswers(c, s.caseClientBase(c))
}

// clientWithAnswers adds the case's answers and Script to a client built for
// another authority, without replacing that authority.
func (s *suite) clientWithAnswers(c ToolCase, client *FakeClient) *FakeClient {
	for endpoint, body := range c.Responses {
		client.On(endpoint, 200, body)
	}
	if c.Script != nil {
		c.Script(client)
	}
	return client
}

// identityClient is the service-mode client of the identity case.
func (s *suite) identityClient() *FakeClient {
	client := NewFakeClient(s.p, false)
	for endpoint, body := range s.id.Responses {
		client.On(endpoint, 200, body)
	}
	return client
}

// suiteActors are the subject and the principal every tool case runs as. A
// case with a SubjectID is a self-only fixture: the supplied subject is used
// in both roles.
func suiteActors() (subject, principal tara.Actor) {
	return tara.Actor{ID: conformanceSubject, Name: "Subject Person", Kind: "person", Relation: "SELF"},
		tara.Actor{ID: conformancePrincipal, Name: "Principal Person", Kind: "person", Relation: "SELF"}
}

// caseActors returns the subject and principal of one case.
func caseActors(c ToolCase) (subject, principal tara.Actor) {
	if c.SubjectID == "" {
		return suiteActors()
	}
	self := tara.Actor{ID: c.SubjectID, Name: "Subject Person", Kind: "person", Relation: "SELF"}
	return self, self
}

// --- declarations and tools ---

func (s *suite) checkDeclarations() []string {
	r := &findings{}
	if err := tara.ValidateService(s.p, false); err != nil {
		r.add("tara.ValidateService: %s", err)
	}
	r.want(serviceNamePattern.MatchString(s.p.Name()),
		"Name() = %q, want a name matching %s", s.p.Name(), serviceNamePattern)
	r.want(s.p.Title() != "", "Title() is empty")
	return r.msgs
}

func (s *suite) checkToolNames() []string {
	r := &findings{}
	tools := s.p.Tools()
	if len(tools) == 0 {
		r.add("the provider offers no tool")
		return r.msgs
	}

	seenCase := make(map[string]bool, len(s.cases))
	casesPerTool := make(map[string]int, len(tools))
	for _, c := range s.cases {
		r.want(!seenCase[c.Name], "two cases are named %q", c.Name)
		seenCase[c.Name] = true
		casesPerTool[c.Tool]++
	}

	toolNames := make(map[string]bool, len(tools))
	for _, tool := range tools {
		r.want(toolNamePattern.MatchString(tool.Name),
			"tool name %q does not match %s", tool.Name, toolNamePattern)
		r.want(!toolNames[tool.Name], "two tools are named %q", tool.Name)
		toolNames[tool.Name] = true
		r.want(casesPerTool[tool.Name] > 0, "tool %q has no conformance case", tool.Name)
	}

	for _, c := range s.cases {
		r.want(toolNames[c.Tool], "case %q names tool %q, which the provider does not offer", c.Name, c.Tool)
	}
	return r.msgs
}

func (s *suite) checkToolSchema(tool service.Tool) []string {
	r := &findings{}

	var input map[string]any
	if err := json.Unmarshal(tool.InputSchema, &input); err != nil || input == nil {
		r.add("tool %q: InputSchema is not a JSON object", tool.Name)
	} else {
		r.want(input["type"] == "object", `tool %q: InputSchema "type" is not "object"`, tool.Name)
		additional, isBool := input["additionalProperties"].(bool)
		r.want(isBool && !additional,
			`tool %q: InputSchema does not set "additionalProperties": false`, tool.Name)
		if properties, present := input["properties"]; present {
			propertyMap, ok := properties.(map[string]any)
			if !ok {
				r.add(`tool %q: InputSchema "properties" is not an object`, tool.Name)
			}
			for name, property := range propertyMap {
				described := false
				if object, ok := property.(map[string]any); ok {
					description, _ := object["description"].(string)
					described = description != ""
				}
				r.want(described, "tool %q: input property %q has no description", tool.Name, name)
			}
		}
	}

	if tool.OutputSchema != nil {
		var output map[string]any
		if err := json.Unmarshal(tool.OutputSchema, &output); err != nil || output == nil {
			r.add("tool %q: OutputSchema is not a JSON object", tool.Name)
		} else {
			r.want(output["type"] == "object", `tool %q: OutputSchema "type" is not "object"`, tool.Name)
		}
	}

	if n := utf8.RuneCountInString(tool.Description); n < 1 || n > maxDescription {
		r.add("tool %q: Description is %d characters, want 1 to %d", tool.Name, n, maxDescription)
	}
	r.want(tool.Handler != nil, "tool %q: Handler is nil", tool.Name)
	return r.msgs
}

// --- one tool case ---

func (s *suite) checkCaseOK(c ToolCase) []string {
	r := &findings{}
	h, ok := s.handlerOf(c, r)
	if !ok {
		return r.msgs
	}
	subject, _ := caseActors(c)
	msgs, _ := s.runOK(c, h, subject)
	return msgs
}

// runOK runs one case with the handler of the tool it names and applies every
// rule of the ok row. It returns the client as well, so the stateless check can
// inspect the requests of a run.
func (s *suite) runOK(c ToolCase, h service.Handler, subject tara.Actor) ([]string, *FakeClient) {
	_, principal := caseActors(c)
	return s.runOKAs(c, h, subject, principal)
}

// runOKAs runs one case with explicit subject and principal actors.
func (s *suite) runOKAs(c ToolCase, h service.Handler, subject, principal tara.Actor) ([]string, *FakeClient) {
	r := &findings{}
	client := s.caseClient(c)
	result, err := runToolCase(h, client, subject, principal, c.Args)
	if err != nil {
		r.add("the handler returned an error: code %q", tara.CodeOf(err))
		return r.msgs, client
	}
	if !s.checkResultOK(r, c, result, client, "the result", "the handler") {
		return r.msgs, client
	}
	if tool, ok := s.caseTool(c); ok && tool.Write {
		if tool.Confirmed {
			s.checkPreviewOK(r, tool, result, client)
		} else {
			s.checkWriteOK(r, c, tool, result, client)
		}
	}
	return r.msgs, client
}

// checkResultOK applies the ok-row result rules: JSON-encodable, within the
// size budget, no refused requests, at least one request, and a projection
// rather than a portal answer.
func (s *suite) checkResultOK(r *findings, c ToolCase, result any, client *FakeClient, what, actor string) bool {
	encoded, err := json.Marshal(result)
	if err != nil {
		r.add("%s does not marshal to JSON", what)
		return false
	}
	if limit := tara.ResultLimit - resultHeadroom; len(encoded) > limit {
		r.add("%s is %d bytes, want at most %d", what, len(encoded), limit)
	}
	r.want(len(client.Refused()) == 0, "%s made %d refused request(s), want 0", actor, len(client.Refused()))
	r.want(len(client.Requests()) > 0, "%s made no request", actor)
	// The result must be the plugin's projection, not a portal answer.
	var decoded any
	if err := json.Unmarshal(encoded, &decoded); err == nil {
		for endpoint, body := range c.Responses {
			var answer any
			if err := json.Unmarshal([]byte(body), &answer); err != nil {
				continue // not JSON: there is nothing to compare
			}
			r.want(!reflect.DeepEqual(decoded, answer),
				"%s is the answer of endpoint %q unchanged, want a projection", what, endpoint)
		}
	}
	return true
}

// endpointMap indexes a service's declared endpoints by name.
func endpointMap(endpoints []tara.Endpoint) map[string]tara.Endpoint {
	out := make(map[string]tara.Endpoint, len(endpoints))
	for _, ep := range endpoints {
		out[ep.Name] = ep
	}
	return out
}

// checkWriteOK checks the write rows of one successful case: it must return the
// receipt type its case declares: service.WriteResult with status "sent" or
// "accepted" when SharedWrite is set, otherwise service.Delivery with status
// "sent" (a booking with a hold: a service.Booking with status "booked"). Every
// state-changing request it dispatched must go to an endpoint whose
// AgentWriteTool is this exact tool.
func (s *suite) checkWriteOK(r *findings, c ToolCase, tool service.Tool, result any, client *FakeClient) {
	if c.Hold != "" {
		booking, ok := result.(service.Booking)
		r.want(ok, "booking tool %q returned %T, want service.Booking", tool.Name, result)
		r.want(!ok || booking.Status == "booked",
			"booking tool %q returned a booking with a status other than booked", tool.Name)
		holds, writes := s.namedWrites(c, client)
		r.want(holds == 1 && writes == 1,
			"booking tool %q sent %d hold(s) and %d confirmation(s), want one of each", tool.Name, holds, writes)
	} else {
		if c.SharedWrite {
			switch writeResult := result.(type) {
			case service.WriteResult:
				r.want(writeResult.Status == "sent" || writeResult.Status == "accepted",
					"write tool %q returned a write result with an invalid status, want sent or accepted", tool.Name)
				if writeResult.Status == "accepted" {
					r.want(writeResult.State == nil,
						"write tool %q returned an accepted write result with state, want state omitted", tool.Name)
				}
			case *service.WriteResult:
				r.want(writeResult != nil, "write tool %q returned a nil write result", tool.Name)
				r.want(writeResult == nil || writeResult.Status == "sent" || writeResult.Status == "accepted",
					"write tool %q returned a write result with an invalid status", tool.Name)
				if writeResult != nil && writeResult.Status == "accepted" {
					r.want(writeResult.State == nil,
						"write tool %q returned an accepted write result with state, want state omitted", tool.Name)
				}
			default:
				r.add("write tool %q returned %T, want service.WriteResult", tool.Name, result)
			}
		} else {
			switch delivery := result.(type) {
			case service.Delivery:
				r.want(delivery.Status == "sent",
					"write tool %q returned a delivery with a status other than sent, want sent", tool.Name)
			case *service.Delivery:
				r.want(delivery != nil, "write tool %q returned a nil delivery", tool.Name)
				r.want(delivery == nil || delivery.Status == "sent",
					"write tool %q returned a delivery with a status other than sent, want sent", tool.Name)
			default:
				r.add("write tool %q returned %T, want service.Delivery", tool.Name, result)
			}
		}
		_, writes := s.namedWrites(c, client)
		r.want(writes == 1,
			"write tool %q dispatched %d named write request(s), want exactly 1", tool.Name, writes)
	}
	endpoints := endpointMap(s.p.Endpoints())
	dispatchedWrite := false
	for _, req := range client.Requests() {
		ep := endpoints[req.Endpoint]
		if !ep.StateChanging {
			continue
		}
		r.want(ep.AgentWriteTool == tool.Name,
			"write tool %q dispatched to endpoint %q, which is not its named write endpoint",
			tool.Name, req.Endpoint)
		if ep.AgentWriteTool == tool.Name {
			dispatchedWrite = true
		}
	}
	r.want(dispatchedWrite, "write tool %q returned a result without dispatching to its named write endpoint", tool.Name)
}

// checkPreviewOK checks the fresh read call of a confirmed write tool: it must
// return a public preview and dispatch no named write.
func (s *suite) checkPreviewOK(r *findings, tool service.Tool, result any, client *FakeClient) {
	if !previewResult(r, tool.Name, result) {
		return
	}
	holds, writes := s.namedWrites(ToolCase{}, client)
	r.want(holds+writes == 0,
		"confirmed write tool %q preview dispatched %d named write(s), want 0", tool.Name, holds+writes)
}

// previewResult requires result to be a public service.Preview.
func previewResult(r *findings, toolName string, result any) bool {
	switch v := result.(type) {
	case service.Preview:
		return true
	case *service.Preview:
		r.want(v != nil, "confirmed write tool %q returned a nil preview", toolName)
		return v != nil
	default:
		r.want(false, "confirmed write tool %q returned %T, want service.Preview", toolName, result)
		return false
	}
}

// legacyEmpty204 reports whether ep is one of the existing write endpoints
// whose documented conservative rule accepts an empty 204 without declaring
// AcceptAny2xx. The health cancellation is the measured empty-204 rule with a
// mandatory appointments list re-read; perearst24 keeps its T1 recorded rule
// that an empty or JSON body is accepted. Neither accepts a non-JSON 200.
func (s *suite) legacyEmpty204(tool service.Tool, ep tara.Endpoint) bool {
	if ep.Method != "POST" {
		return false
	}
	if s.p.Name() == "health" && tool.Name == "cancel_appointment" &&
		ep.Name == "dr-cancel" && ep.AgentWriteTool == "cancel_appointment" &&
		ep.Path == "/api/digital-registry/appointments/cancel" {
		return true
	}
	if s.p.Name() != "perearst24" || ep.AgentWriteTool != tool.Name {
		return false
	}
	switch {
	case tool.Name == "send_message" && ep.Name == "info" &&
		ep.Path == "/api/prm/patient/e-contacts/{id}/info":
		return true
	case tool.Name == "send_message" && ep.Name == "reopen" &&
		ep.Path == "/api/prm/patient/e-contacts/{id}/reopen":
		return true
	case tool.Name == "answer_question" && ep.Name == "inquiry-complete" &&
		ep.Path == "/api/prm/patient/actions/{actionId}/inquiry/complete":
		return true
	case tool.Name == "new_conversation" && ep.Name == "fallback" &&
		ep.Path == "/api/prm/patient/e-contacts/fallback":
		return true
	}
	return false
}

// acceptsEmpty204 reports whether ep may accept an empty 204 answer.
func (s *suite) acceptsEmpty204(tool service.Tool, ep tara.Endpoint) bool {
	return ep.AcceptAny2xx || s.legacyEmpty204(tool, ep)
}

// dispatchedNamedWriteEndpoints returns the declared endpoints of the named
// write requests the client actually dispatched.
func (s *suite) dispatchedNamedWriteEndpoints(tool service.Tool, client *FakeClient) []tara.Endpoint {
	endpoints := endpointMap(s.p.Endpoints())
	var out []tara.Endpoint
	for _, req := range client.Requests() {
		ep := endpoints[req.Endpoint]
		if ep.StateChanging && ep.AgentWriteTool == tool.Name {
			out = append(out, ep)
		}
	}
	return out
}

// checkCaseWriteAnswer injects a 2xx status and body at the named write
// endpoints. When every dispatched named write endpoint declares AcceptAny2xx,
// the answer must be accepted with exactly one dispatch; otherwise it must
// still be delivery_unknown with exactly one dispatch. A booking hold keeps
// the two-pass ambiguous check.
func (s *suite) checkCaseWriteAnswer(c ToolCase, tool service.Tool, status int, body, what string) []string {
	r := &findings{}
	h, ok := s.handlerOf(c, r)
	if !ok {
		return r.msgs
	}
	if c.Hold != "" {
		s.checkBadWriteAnswer(r, c, tool, h, what,
			func(client *FakeClient, endpoint string) { client.On(endpoint, status, body) })
		return r.msgs
	}
	client := s.caseClient(c)
	for _, ep := range s.p.Endpoints() {
		if ep.StateChanging && ep.AgentWriteTool == tool.Name {
			client.On(ep.Name, status, body)
		}
	}
	subject, principal := caseActors(c)
	result, err := runToolCase(h, client, subject, principal, c.Args)
	dispatched := s.dispatchedNamedWriteEndpoints(tool, client)
	accepted := len(dispatched) > 0
	for _, ep := range dispatched {
		if status == 204 {
			if !s.acceptsEmpty204(tool, ep) {
				accepted = false
			}
		} else if !ep.AcceptAny2xx {
			accepted = false
		}
	}
	if accepted {
		if err != nil {
			r.add("%s returned an error with code %q, want an accepted result", what, tara.CodeOf(err))
			return r.msgs
		}
		s.checkResultOK(r, c, result, client, "the write result", "the write handler")
		s.checkWriteOK(r, c, tool, result, client)
		return r.msgs
	}
	s.checkAmbiguousWriteOutcome(r, c, client, result, err, what)
	return r.msgs
}

// confirmedClient builds a fresh client for one phase of a confirmed case,
// with the selected tool authority and the case answers and Script.
func (s *suite) confirmedClient(c ToolCase, toolName string, write, single bool, spoil func(*FakeClient)) *FakeClient {
	client := NewToolClient(s.p, toolName, write)
	client.singleWrite = single
	s.clientWithAnswers(c, client)
	if spoil != nil {
		spoil(client)
	}
	return client
}

// grantConfirmedWrite grants the confirming client write authority for exactly
// one named mutation, keeping its operation history and scripted answers.
func grantConfirmedWrite(client *FakeClient, toolName string) {
	client.mu.Lock()
	client.hasAuthority = true
	client.toolAuthority = tara.Authority{Agent: true, ToolName: toolName, Write: true}
	client.singleWrite = true
	client.mu.Unlock()
}

// previewStateBytes copies the opaque private state of a public preview.
func previewStateBytes(result any) ([]byte, bool) {
	switch v := result.(type) {
	case service.Preview:
		return append([]byte(nil), v.State...), true
	case *service.Preview:
		if v == nil {
			return nil, false
		}
		return append([]byte(nil), v.State...), true
	}
	return nil, false
}

// confirmedPreviewPhase runs the read handler once with fresh read-only
// authority and requires a preview with no write attempt. It returns a copy of
// the private state.
func (s *suite) confirmedPreviewPhase(r *findings, c ToolCase, tool service.Tool, h service.Handler, what string, spoil func(*FakeClient)) ([]byte, bool) {
	client := s.confirmedClient(c, tool.Name, false, false, spoil)
	subject, principal := caseActors(c)
	result, err := runToolCase(h, client, subject, principal, c.Args)
	if err != nil {
		r.add("%s preview returned an error with code %q", what, tara.CodeOf(err))
		return nil, false
	}
	if !previewResult(r, tool.Name, result) {
		return nil, false
	}
	state, _ := previewStateBytes(result)
	holds, writes := s.namedWrites(c, client)
	bad := holds+writes != 0 || len(client.Refused()) != 0
	r.want(holds+writes == 0, "%s preview dispatched %d named write(s), want 0", what, holds+writes)
	r.want(len(client.Refused()) == 0, "%s preview made %d refused request(s), want 0", what, len(client.Refused()))
	if bad {
		return nil, false
	}
	return state, true
}

// confirmedConfirmPhase runs the fresh read check on one operation client,
// compares the fresh private state byte for byte with the preview state, and
// only then grants that same client single-write authority for the dispatch.
func (s *suite) confirmedConfirmPhase(r *findings, c ToolCase, tool service.Tool, h service.Handler, what, writeToolName string, spoil func(*FakeClient), wantState []byte) (any, error, *FakeClient, bool) {
	client := s.confirmedClient(c, tool.Name, false, false, spoil)
	subject, principal := caseActors(c)
	op := NewOp(client, subject, principal)
	ctx := context.Background()
	result, err := h(ctx, op, json.RawMessage(c.Args))
	if err != nil {
		r.add("%s read returned an error with code %q", what, tara.CodeOf(err))
		return nil, nil, client, false
	}
	if !previewResult(r, tool.Name, result) {
		return nil, nil, client, false
	}
	holds, writes := s.namedWrites(c, client)
	bad := holds+writes != 0 || len(client.Refused()) != 0
	r.want(holds+writes == 0, "%s read dispatched %d named write(s), want 0", what, holds+writes)
	r.want(len(client.Refused()) == 0, "%s read made %d refused request(s), want 0", what, len(client.Refused()))
	if bad {
		return nil, nil, client, false
	}
	freshState, _ := previewStateBytes(result)
	if !bytes.Equal(freshState, wantState) {
		r.add("%s fresh private state changed before dispatch, want the preview state unchanged", what)
		return nil, nil, client, false
	}
	grantConfirmedWrite(client, writeToolName)
	dispatchResult, dispatchErr := tool.Dispatch(ctx, op, json.RawMessage(c.Args))
	return dispatchResult, dispatchErr, client, true
}

// checkConfirmedOK runs the full preview-then-confirm success path: the preview
// dispatch zero writes, freshness holds, and the confirmed phase exactly one
// named write with a valid successful result.
func (s *suite) checkConfirmedOK(c ToolCase, tool service.Tool) []string {
	r := &findings{}
	h, ok := s.handlerOf(c, r)
	if !ok {
		return r.msgs
	}
	state, ok := s.confirmedPreviewPhase(r, c, tool, h, "the preview", nil)
	if !ok {
		return r.msgs
	}
	result, err, client, ok := s.confirmedConfirmPhase(r, c, tool, h, "the confirmation", tool.Name, nil, state)
	if !ok {
		return r.msgs
	}
	if err != nil {
		r.add("the confirmed dispatch returned an error with code %q", tara.CodeOf(err))
		return r.msgs
	}
	s.checkResultOK(r, c, result, client, "the dispatch result", "the dispatch")
	s.checkWriteOK(r, c, tool, result, client)
	return r.msgs
}

// checkConfirmedSibling checks that a sibling write grant cannot dispatch the
// confirmed tool: the preview writes nothing and the confirmed phase makes no
// write and returns a refusal with no result or portal text.
func (s *suite) checkConfirmedSibling(c ToolCase, tool service.Tool) []string {
	r := &findings{}
	h, ok := s.handlerOf(c, r)
	if !ok {
		return r.msgs
	}
	state, ok := s.confirmedPreviewPhase(r, c, tool, h, "the preview", nil)
	if !ok {
		return r.msgs
	}
	sibling := s.siblingToolName(tool.Name)
	result, err, client, ok := s.confirmedConfirmPhase(r, c, tool, h, "the sibling confirmation", sibling, nil, state)
	if !ok {
		return r.msgs
	}
	r.want(err != nil, "a confirmed write with a sibling tool's authority returned no error")
	r.want(result == nil, "a confirmed write with a sibling tool's authority returned a result")
	if err != nil {
		r.want(!strings.Contains(err.Error(), conformanceMarkerPrefix),
			"a sibling-authority refusal repeats a portal body")
	}
	holds, writes := s.namedWrites(c, client)
	r.want(holds+writes == 0, "a sibling tool dispatched %d state-changing request(s)", holds+writes)
	r.want(len(client.Refused()) > 0, "a confirmed write with a sibling tool's authority made no refused attempt")
	return r.msgs
}

// checkConfirmedAnswer runs one confirmed-phase answer case with fresh
// authorization: a lost answer, 5xx, empty 204 or non-JSON 200 at the named
// write endpoints. An accepted 2xx is required only on endpoints declaring
// AcceptAny2xx (or the measured cancellation 204 exception); otherwise the
// ambiguous rule applies. Exactly one dispatch and no refused attempt are
// required in either case.
func (s *suite) checkConfirmedAnswer(c ToolCase, tool service.Tool, status int, body string, lost bool, what string) []string {
	r := &findings{}
	h, ok := s.handlerOf(c, r)
	if !ok {
		return r.msgs
	}
	state, ok := s.confirmedPreviewPhase(r, c, tool, h, "the preview", nil)
	if !ok {
		return r.msgs
	}
	spoil := func(client *FakeClient) {
		for _, ep := range s.p.Endpoints() {
			if ep.StateChanging && ep.AgentWriteTool == tool.Name {
				if lost {
					client.FailTransport(ep.Name)
				} else {
					client.On(ep.Name, status, body)
				}
			}
		}
	}
	result, err, client, ok := s.confirmedConfirmPhase(r, c, tool, h, "the confirmed phase", tool.Name, spoil, state)
	if !ok {
		return r.msgs
	}
	r.want(len(client.Refused()) == 0,
		"%s made %d refused request(s), want 0", what, len(client.Refused()))
	dispatched := s.dispatchedNamedWriteEndpoints(tool, client)
	holds, writes := s.namedWrites(c, client)
	r.want(holds+writes == 1, "%s dispatched %d named write request(s), want exactly 1", what, holds+writes)
	accepted := !lost && status >= 200 && status < 300 && len(dispatched) > 0
	for _, ep := range dispatched {
		if status == 204 {
			if !s.acceptsEmpty204(tool, ep) {
				accepted = false
			}
		} else if !ep.AcceptAny2xx {
			accepted = false
		}
	}
	if accepted {
		if err != nil {
			r.add("%s returned an error with code %q, want an accepted result", what, tara.CodeOf(err))
			return r.msgs
		}
		s.checkResultOK(r, c, result, client, "the dispatch result", "the dispatch")
		s.checkWriteOK(r, c, tool, result, client)
		return r.msgs
	}
	s.checkAmbiguousWriteOutcome(r, c, client, result, err, what)
	return r.msgs
}

// siblingToolName returns a tool name that no tool of the provider declares,
// so a sibling authority can never match a real tool's endpoints.
func (s *suite) siblingToolName(name string) string {
	sibling := name + "_sibling"
	for {
		collision := false
		for _, tool := range s.tools() {
			if tool.Name == sibling {
				collision = true
				break
			}
		}
		if !collision {
			return sibling
		}
		sibling += "_x"
	}
}

// checkCaseWriteSibling runs a write case with the authority of a sibling tool:
// no state-changing endpoint may be dispatched, no result may be returned and
// the handler must not repeat portal text in its refusal.
func (s *suite) checkCaseWriteSibling(c ToolCase, tool service.Tool) []string {
	r := &findings{}
	h, ok := s.handlerOf(c, r)
	if !ok {
		return r.msgs
	}
	client := s.clientWithAnswers(c, NewToolClient(s.p, s.siblingToolName(tool.Name), true))
	subject, principal := caseActors(c)
	result, err := runToolCase(h, client, subject, principal, c.Args)
	r.want(err != nil, "a write handler ran with a sibling tool's authority and returned no error")
	r.want(result == nil, "a write handler ran with a sibling tool's authority and returned a result")
	if err != nil {
		r.want(!strings.Contains(err.Error(), conformanceMarkerPrefix),
			"a sibling-authority refusal repeats a portal body")
	}
	endpoints := endpointMap(s.p.Endpoints())
	for _, req := range client.Requests() {
		ep := endpoints[req.Endpoint]
		r.want(!ep.StateChanging && ep.AgentWriteTool == "",
			"a sibling tool dispatched to state-changing endpoint %q", req.Endpoint)
	}
	r.want(len(client.Refused()) > 0, "a write handler made no refused attempt under a sibling tool's authority")
	return r.msgs
}

// namedWriteDispatched reports whether the client recorded a request to an
// endpoint that only a named write tool may call.
func (s *suite) namedWriteDispatched(client *FakeClient) bool {
	endpoints := endpointMap(s.p.Endpoints())
	for _, req := range client.Requests() {
		ep := endpoints[req.Endpoint]
		if ep.StateChanging && ep.AgentWriteTool != "" {
			return true
		}
	}
	return false
}

// namedWrites counts the dispatched named write requests: those to the case's
// hold endpoint and all others.
func (s *suite) namedWrites(c ToolCase, client *FakeClient) (holds, writes int) {
	endpoints := endpointMap(s.p.Endpoints())
	for _, req := range client.Requests() {
		ep := endpoints[req.Endpoint]
		switch {
		case !ep.StateChanging || ep.AgentWriteTool == "":
		case c.Hold != "" && ep.Name == c.Hold:
			holds++
		default:
			writes++
		}
	}
	return holds, writes
}

// checkAmbiguousWriteOutcome requires the fixed delivery_unknown answer with no
// result, no portal text, and exactly one dispatched named write request (no
// replay) for a write whose answer was ambiguous after dispatch. When only the
// hold of a booking was dispatched nothing was booked, and the answer must be a
// plain upstream failure instead.
func (s *suite) checkAmbiguousWriteOutcome(r *findings, c ToolCase, client *FakeClient, result any, err error, what string) {
	r.want(result == nil, "%s returned a result, want none", what)
	if err != nil {
		r.want(!strings.Contains(err.Error(), conformanceMarkerPrefix),
			"%s repeats a portal body", what)
	}
	holds, writes := s.namedWrites(c, client)
	var te *tara.Error
	if c.Hold != "" {
		r.want(holds == 1, "%s dispatched %d hold(s), want exactly 1", what, holds)
		if writes == 0 {
			r.want(errors.As(err, &te) && te.Code == tara.CodeUpstream,
				"%s at the hold did not become code %q (got %q)", what, tara.CodeUpstream, tara.CodeOf(err))
			return
		}
	}
	r.want(errors.As(err, &te) && te.Code == tara.CodeDeliveryUnknown,
		"%s did not become code %q (got %q)", what, tara.CodeDeliveryUnknown, tara.CodeOf(err))
	message := "delivery unknown, check the conversation before sending again"
	if c.Hold != "" {
		message = tara.BookingUnknownMessage
	}
	if c.Unknown != "" {
		message = c.Unknown
	}
	r.want(err != nil && err.Error() == "delivery_unknown: "+message,
		"%s did not use the fixed delivery unknown message", what)
	r.want(writes == 1, "%s dispatched %d named write request(s), want exactly 1", what, writes)
}

// checkBadWriteAnswer breaks the named write endpoints of a case with spoil and
// checks the outcome. The hold of a booking is broken in a run of its own: it
// must end before the confirmation, which a broken hold would otherwise hide.
func (s *suite) checkBadWriteAnswer(r *findings, c ToolCase, tool service.Tool, h service.Handler, what string, spoil func(*FakeClient, string)) {
	run := func(broken func(endpoint string) bool, wantWrites int) {
		client := s.caseClient(c)
		for _, ep := range s.p.Endpoints() {
			if ep.StateChanging && ep.AgentWriteTool == tool.Name && broken(ep.Name) {
				spoil(client, ep.Name)
			}
		}
		subject, principal := caseActors(c)
		result, err := runToolCase(h, client, subject, principal, c.Args)
		s.checkAmbiguousWriteOutcome(r, c, client, result, err, what)
		if c.Hold != "" {
			_, writes := s.namedWrites(c, client)
			r.want(writes == wantWrites, "%s led to %d confirmation(s), want %d", what, writes, wantWrites)
		}
	}
	run(func(endpoint string) bool { return c.Hold == "" || endpoint != c.Hold }, 1)
	if c.Hold != "" {
		run(func(endpoint string) bool { return endpoint == c.Hold }, 0)
	}
}

// checkCaseWriteLost loses the answer of every named write endpoint after the
// handler's pre-write reads succeed: the handler must return the fixed
// delivery_unknown error with no result, dispatch no state-changing request
// twice, and repeat no portal body.
func (s *suite) checkCaseWriteLost(c ToolCase, tool service.Tool) []string {
	r := &findings{}
	h, ok := s.handlerOf(c, r)
	if !ok {
		return r.msgs
	}
	s.checkBadWriteAnswer(r, c, tool, h, "a lost named write answer",
		func(client *FakeClient, endpoint string) { client.FailTransport(endpoint) })
	return r.msgs
}

// checkCaseWritePostDispatch injects one bad answer (a status or a body)
// specifically at the tool's named write endpoints, leaving every preliminary
// read with its normal case answer. After the dispatch the outcome is
// ambiguous, so the handler must return the fixed delivery_unknown error with
// exactly one named write request and no replay.
func (s *suite) checkCaseWritePostDispatch(c ToolCase, tool service.Tool, status int, body, what string) []string {
	r := &findings{}
	h, ok := s.handlerOf(c, r)
	if !ok {
		return r.msgs
	}
	s.checkBadWriteAnswer(r, c, tool, h, what,
		func(client *FakeClient, endpoint string) { client.On(endpoint, status, body) })
	return r.msgs
}

func (s *suite) checkCaseUnknown(c ToolCase) []string {
	r := &findings{}
	h, ok := s.handlerOf(c, r)
	if !ok {
		return r.msgs
	}
	args, ok := withUnknownArgument(c.Args)
	if !ok {
		r.add("the case arguments are not a JSON object")
		return r.msgs
	}

	client := s.caseClient(c)
	subject, principal := caseActors(c)
	_, err := runToolCase(h, client, subject, principal, args)
	var te *tara.Error
	r.want(errors.As(err, &te) && te.Code == tara.CodeBadRequest,
		"an unknown argument was not refused with code %q (got %q)", tara.CodeBadRequest, tara.CodeOf(err))
	r.want(len(client.Requests()) == 0, "an unknown argument still sent %d request(s)", len(client.Requests()))
	r.want(len(client.Refused()) == 0, "an unknown argument still attempted %d request(s)", len(client.Refused()))
	return r.msgs
}

// withUnknownArgument merges {"zz_unknown":1} into args. Empty args are the
// empty object.
func withUnknownArgument(args string) (string, bool) {
	members := make(map[string]json.RawMessage)
	if body := strings.TrimSpace(args); body != "" && body != "null" {
		if err := json.Unmarshal([]byte(body), &members); err != nil || members == nil {
			return "", false
		}
	}
	members["zz_unknown"] = json.RawMessage("1")
	merged, err := json.Marshal(members)
	if err != nil {
		return "", false
	}
	return string(merged), true
}

func (s *suite) checkCaseStatus(c ToolCase, status int) []string {
	r := &findings{}
	h, ok := s.handlerOf(c, r)
	if !ok {
		return r.msgs
	}

	client := s.caseClientBase(c).Default(status, "")
	subject, principal := caseActors(c)
	_, err := runToolCase(h, client, subject, principal, c.Args)
	r.want(errors.Is(err, tara.ErrMaybeExpired),
		"a %d answer did not become %v (got code %q)", status, tara.ErrMaybeExpired, tara.CodeOf(err))
	return r.msgs
}

func (s *suite) checkCaseServerError(c ToolCase) []string {
	r := &findings{}
	h, ok := s.handlerOf(c, r)
	if !ok {
		return r.msgs
	}

	client := s.caseClientBase(c).Default(500, conformanceMarker)
	subject, principal := caseActors(c)
	result, err := runToolCase(h, client, subject, principal, c.Args)
	if s.namedWriteDispatched(client) {
		s.checkAmbiguousWriteOutcome(r, c, client, result, err, "a 500 answer after a named write")
		return r.msgs
	}
	if err == nil {
		r.add("a 500 answer did not become an error")
		return r.msgs
	}
	r.want(!strings.Contains(err.Error(), conformanceMarkerPrefix),
		"the error repeats the portal body")
	var te *tara.Error
	r.want(errors.As(err, &te) && te.Code == tara.CodeUpstream,
		"a 500 answer did not become code %q (got %q)", tara.CodeUpstream, tara.CodeOf(err))
	return r.msgs
}

func (s *suite) checkCaseTransport(c ToolCase) []string {
	r := &findings{}
	h, ok := s.handlerOf(c, r)
	if !ok {
		return r.msgs
	}

	client := s.caseClient(c)
	for _, ep := range s.p.Endpoints() {
		client.FailTransport(ep.Name)
	}
	subject, principal := caseActors(c)
	result, err := runToolCase(h, client, subject, principal, c.Args)
	if s.namedWriteDispatched(client) {
		s.checkAmbiguousWriteOutcome(r, c, client, result, err, "a lost named write answer")
		return r.msgs
	}
	r.want(errors.Is(err, tara.ErrTransport),
		"a broken connection did not reach the caller unchanged (got code %q)", tara.CodeOf(err))
	return r.msgs
}

func (s *suite) checkCaseGarbage(c ToolCase) []string {
	r := &findings{}
	h, ok := s.handlerOf(c, r)
	if !ok {
		return r.msgs
	}

	client := s.caseClientBase(c).Default(200, "not json")
	subject, principal := caseActors(c)
	result, err := runToolCase(h, client, subject, principal, c.Args)
	if s.namedWriteDispatched(client) {
		s.checkAmbiguousWriteOutcome(r, c, client, result, err, "a 200 malformed answer after a named write")
		return r.msgs
	}
	var te *tara.Error
	r.want(errors.As(err, &te) && te.Code == tara.CodeUpstream,
		"a 200 answer that is not JSON did not become code %q (got %q)", tara.CodeUpstream, tara.CodeOf(err))
	return r.msgs
}

func (s *suite) checkCaseSubject(c ToolCase) []string {
	r := &findings{}
	h, ok := s.handlerOf(c, r)
	if !ok {
		return r.msgs
	}

	client := s.caseClient(c)
	subject, principal := caseActors(c)
	runToolCase(h, client, subject, principal, c.Args)
	requests := client.Requests()
	if len(requests) == 0 {
		r.add("the run as a subject made no request")
		return r.msgs
	}
	if c.SubjectID != "" {
		// A self-only fixture is legitimately addressed by its own subject,
		// which is the principal in both roles.
		return r.msgs
	}
	for _, req := range requests {
		r.want(!requestMentions(req, conformancePrincipal),
			"a request to endpoint %q names the principal", req.Endpoint)
	}
	return r.msgs
}

// requestMentions reports whether req carries id in its path, its query or its
// headers.
func requestMentions(req tara.Request, id string) bool {
	for _, value := range req.PathArgs {
		if strings.Contains(value, id) {
			return true
		}
	}
	for name, values := range req.Query {
		if strings.Contains(name, id) {
			return true
		}
		for _, value := range values {
			if strings.Contains(value, id) {
				return true
			}
		}
	}
	for name, values := range req.Header {
		if strings.Contains(name, id) {
			return true
		}
		for _, value := range values {
			if strings.Contains(value, id) {
				return true
			}
		}
	}
	return false
}

func (s *suite) checkStateless() []string {
	r := &findings{}
	other := tara.Actor{ID: conformanceOtherSubject, Name: "Other Person", Kind: "person", Relation: "SELF"}
	for _, c := range s.cases {
		if _, stored := s.storedCaseTool(c); stored {
			continue // the dedicated stored case proves the handler is pure
		}
		// One handler for both runs: a plugin that keeps state in the closure
		// Tools builds would otherwise look stateless, because asking Tools
		// again hands the second run a fresh closure.
		h, ok := s.handlerOf(c, r)
		if !ok {
			continue
		}
		first, firstPrincipal := caseActors(c)
		subjects := []tara.Actor{first, other}
		principals := []tara.Actor{firstPrincipal, other}
		if c.SubjectID == "" {
			// Distinct-principal fixtures keep the principal fixed for both
			// runs.
			principals[1] = firstPrincipal
		}
		var second *FakeClient
		for i, subject := range subjects {
			// A run that already breaks the ok row cannot prove anything
			// about state, so both runs are held to it in full.
			msgs, client := s.runOKAs(c, h, subject, principals[i])
			run := "first"
			if i == 1 {
				run = "second"
				second = client
			}
			for _, msg := range msgs {
				r.add("the %s run of case %q: %s", run, c.Name, msg)
			}
		}
		if second == nil {
			continue
		}
		for _, req := range second.Requests() {
			if requestMentions(req, first.ID) {
				r.add("the second run of case %q still names the first subject", c.Name)
				break
			}
		}
	}
	return r.msgs
}

// --- service methods ---

// livenessMayReportNoExpiry reports whether the plugin declares a configured
// estimate, in which case a live session check may report the zero time and
// the core supplies the estimated deadline from its injected clock.
func (s *suite) livenessMayReportNoExpiry() bool {
	if plug, ok := s.p.(service.Plugin); ok {
		return plug.Manifest().Policy.Session.Estimate > 0
	}
	return false
}

func (s *suite) checkLiveness() []string {
	r := &findings{}
	ctx := context.Background()

	expiry, err := s.p.Liveness(ctx, s.identityClient())
	if err != nil {
		r.add("Liveness returned an error: code %q", tara.CodeOf(err))
	} else if expiry.IsZero() {
		r.want(s.livenessMayReportNoExpiry(),
			"Liveness returned no expiry although the policy declares no estimate")
	} else {
		r.want(expiry.After(fakeNow), "Liveness returned an expiry that is not in the future of the fixed now")
	}

	_, err = s.p.Liveness(ctx, NewFakeClient(s.p, false).Default(401, ""))
	r.want(errors.Is(err, tara.ErrExpired),
		"a 401 answer did not become %v (got code %q)", tara.ErrExpired, tara.CodeOf(err))

	_, err = s.p.Liveness(ctx, NewFakeClient(s.p, false).Default(403, ""))
	r.want(errors.Is(err, tara.ErrMaybeExpired),
		"a 403 answer did not become %v (got code %q)", tara.ErrMaybeExpired, tara.CodeOf(err))

	_, err = s.p.Liveness(ctx, NewFakeClient(s.p, false).Default(500, ""))
	var te *tara.Error
	r.want(errors.As(err, &te) && te.Code == tara.CodeUpstream,
		"a 500 answer did not become code %q (got %q)", tara.CodeUpstream, tara.CodeOf(err))
	return r.msgs
}

// requiresRefresh reports whether the suite must run and require the refresh
// row: a declared Plugin is checked only when its validated policy is Renew,
// while a legacy fixture without a Manifest keeps the old renewing default.
func (s *suite) requiresRefresh() bool {
	if plug, ok := s.p.(service.Plugin); ok {
		return plug.Manifest().Policy.Session.Mode == tara.Renew
	}
	return true
}

func (s *suite) checkRefresh() []string {
	r := &findings{}
	refresher, ok := s.p.(tara.Refresher)
	if !ok {
		r.add("the provider declares Renew but implements no Refresher")
		return r.msgs
	}
	client := s.identityClient()
	_, err := refresher.Refresh(context.Background(), client)
	if err != nil {
		r.add("Refresh returned an error: code %q", tara.CodeOf(err))
	}

	stateChanging := make(map[string]bool, len(s.p.Endpoints()))
	for _, ep := range s.p.Endpoints() {
		stateChanging[ep.Name] = stateChanging[ep.Name] || ep.StateChanging
	}
	touched := false
	for _, req := range client.Requests() {
		touched = touched || stateChanging[req.Endpoint]
	}
	r.want(touched, "Refresh sent no request to a state-changing endpoint")
	return r.msgs
}

func (s *suite) checkCompleteLogin() []string {
	r := &findings{}
	principal, _, err := s.p.CompleteLogin(context.Background(), s.identityClient())
	if err != nil {
		r.add("CompleteLogin returned an error: code %q", tara.CodeOf(err))
	}
	r.want(principal.ID == s.id.PrincipalID,
		"CompleteLogin reported a principal that is not the one of the identity case")
	return r.msgs
}

func (s *suite) checkCurrent(identity tara.IdentityService) []string {
	r := &findings{}
	ctx := context.Background()

	actor, err := identity.Current(ctx, s.identityClient())
	if err != nil {
		r.add("Current returned an error: code %q", tara.CodeOf(err))
	}
	r.want(actor.ID == s.id.PrincipalID,
		"Current reported an actor that is not the principal of the identity case")

	_, err = identity.Current(ctx, NewFakeClient(s.p, false).Default(401, ""))
	r.want(errors.Is(err, tara.ErrMaybeExpired),
		"a 401 answer did not become %v (got code %q)", tara.ErrMaybeExpired, tara.CodeOf(err))
	return r.msgs
}

func (s *suite) checkSwitch(identity tara.IdentityService) []string {
	r := &findings{}
	ctx := context.Background()

	accepted := NewFakeClient(s.p, false).Default(200, "{}")
	result, err := identity.Switch(ctx, accepted, s.id.ChildID)
	r.want(result == tara.SwitchApplied && err == nil,
		"an accepted switch gave result %d and code %q, want SwitchApplied and no error",
		int(result), tara.CodeOf(err))
	s.wantOneSwitchRequest(r, accepted, "an accepted switch")

	var te *tara.Error
	failing := NewFakeClient(s.p, false).Default(500, "")
	result, err = identity.Switch(ctx, failing, s.id.ChildID)
	r.want(result == tara.SwitchAmbiguous,
		"a 500 answer gave result %d, want SwitchAmbiguous", int(result))
	r.want(errors.As(err, &te) && te.Code == tara.CodeUpstream,
		"a 500 answer gave code %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
	s.wantOneSwitchRequest(r, failing, "a switch answered with 500")

	broken := NewFakeClient(s.p, false)
	for _, ep := range s.p.Endpoints() {
		broken.FailTransport(ep.Name)
	}
	result, err = identity.Switch(ctx, broken, s.id.ChildID)
	r.want(result == tara.SwitchAmbiguous,
		"a broken connection gave result %d, want SwitchAmbiguous", int(result))
	r.want(errors.Is(err, tara.ErrTransport),
		"a broken connection gave code %q, want an error wrapping %v", tara.CodeOf(err), tara.ErrTransport)
	s.wantOneSwitchRequest(r, broken, "a switch on a broken connection")

	refused := NewFakeClient(s.p, false).Default(401, "")
	result, err = identity.Switch(ctx, refused, s.id.ChildID)
	r.want(result == tara.SwitchAmbiguous && errors.Is(err, tara.ErrMaybeExpired),
		"a 401 answer gave result %d and code %q, want SwitchAmbiguous and %v",
		int(result), tara.CodeOf(err), tara.ErrMaybeExpired)
	s.wantOneSwitchRequest(r, refused, "a switch answered with 401")

	return r.msgs
}

// wantOneSwitchRequest checks the rule of the switch row: exactly one request,
// to a state-changing endpoint.
func (s *suite) wantOneSwitchRequest(r *findings, client *FakeClient, situation string) {
	requests := client.Requests()
	if len(requests) != 1 {
		r.add("%s made %d request(s), want exactly 1", situation, len(requests))
		return
	}
	stateChanging := false
	for _, ep := range s.p.Endpoints() {
		if ep.Name == requests[0].Endpoint && ep.StateChanging {
			stateChanging = true
		}
	}
	r.want(stateChanging, "%s sent its one request to endpoint %q, which is not state-changing",
		situation, requests[0].Endpoint)
}

func (s *suite) checkListActors(identity tara.IdentityService) []string {
	r := &findings{}
	actors, err := identity.ListActors(context.Background(), s.identityClient())
	if err != nil {
		r.add("ListActors returned an error: code %q", tara.CodeOf(err))
	}
	if len(actors) == 0 {
		r.add("ListActors returned no actor")
		return r.msgs
	}
	r.want(actors[0].ID == s.id.PrincipalID,
		"ListActors did not put the principal of the identity case first")
	return r.msgs
}

// checkVerifySelf exercises the optional SelfVerifier of a self-only portal.
// A provider may not declare both identity strategies, and a self-only check
// must report the principal of the identity case without raising an error.
func (s *suite) checkVerifySelf(self tara.SelfVerifier) []string {
	r := &findings{}
	if _, dual := s.p.(tara.IdentityService); dual {
		r.add("the provider declares both SelfVerifier and IdentityService")
		return r.msgs
	}
	actor, err := self.VerifySelf(context.Background(), s.identityClient())
	if err != nil {
		r.add("VerifySelf returned an error: code %q", tara.CodeOf(err))
		return r.msgs
	}
	r.want(actor.ID != "", "VerifySelf reported an empty actor")
	r.want(actor.ID == s.id.PrincipalID,
		"VerifySelf did not report the principal of the identity case")
	r.want(actor.Kind == "person",
		"VerifySelf did not report a person actor")
	r.want(actor.Relation == "" || actor.Relation == "SELF",
		"VerifySelf reported a represented role")
	return r.msgs
}

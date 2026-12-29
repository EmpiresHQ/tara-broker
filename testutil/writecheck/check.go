// Package writecheck exercises a portal's named write tool through the real
// router over real grants and audit rows. It is a test helper only.
package writecheck

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/EmpiresHQ/tara-broker/router"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// checkHost is the synthetic Host header the in-memory router answers to.
const checkHost = "127.0.0.1:8787"

// Case is one write-checking case against a connected local test instance.
type Case struct {
	Plugin        service.Plugin
	Broker        tara.Broker
	Store         *store.Store
	Clock         tara.Clock
	PrincipalID   string
	Tool          string
	OtherTool     string
	Args          string
	Outcome       string
	Marker        string
	Mutations     func() int
	WantMutations int
	// Action, when nonempty, is the fixed audit action word of the final
	// authorized write call. A confirmed write also has a preview row.
	Action string
	// Status is the expected receipt status for an ok or partial outcome.
	// Empty keeps the default of sent (or partial for a partial delivery).
	Status string
	// Between, when non-null for a confirmed write, runs after the preview
	// and before the confirmation call.
	Between func()
	// ConfirmArgs, when non-empty for a confirmed write, replaces Args as the
	// clean confirmation arguments. The shared confirm and confirmation_id
	// fields are added to it. It lets a test confirm with changed arguments.
	ConfirmArgs string
}

// Check validates one write case: an unrestricted read grant, a restricted
// nonmatching tool grant where another tool is declared, and finally a
// matching named write grant. It refuses to print arguments, identifiers,
// tokens or marker contents.
func Check(t *testing.T, c Case) {
	t.Helper()
	for _, msg := range check(c) {
		t.Error(msg)
	}
}

// lockedBuffer collects the router's log lines safely.
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// check runs one case and returns its redacted failures.
func check(c Case) []string {
	var failures []string
	add := func(msg string) { failures = append(failures, "writecheck: "+msg) }

	if c.Plugin == nil {
		add("no plugin")
	}
	if c.Broker == nil {
		add("no broker")
	}
	if c.Store == nil {
		add("no store")
	}
	if c.Clock == nil {
		add("no clock")
	}
	if c.PrincipalID == "" {
		add("no principal")
	}
	if c.Tool == "" {
		add("no tool")
	}
	if c.Outcome == "" || c.Outcome == "pending" {
		add("no finished outcome")
	}
	if c.Marker == "" {
		add("no marker")
	}
	if c.Mutations == nil {
		add("no mutation counter")
	}
	if c.WantMutations < 0 {
		add("negative mutation count")
	}
	if len(failures) != 0 {
		return failures
	}

	trimmed := bytes.TrimSpace([]byte(c.Args))
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		add("arguments are not a JSON object")
		return failures
	}
	var decodedArgs any
	if err := json.Unmarshal(trimmed, &decodedArgs); err != nil {
		add("arguments are not a JSON object")
		return failures
	}
	if !markedJSON(decodedArgs, c.Marker) {
		add("the marker is not present in the decoded arguments")
		return failures
	}

	tools := c.Plugin.Tools()
	tool, ok := service.FindTool(tools, c.Tool)
	if !ok {
		add("the tool is not declared")
		return failures
	}
	if !tool.Write {
		add("the tool is not a write tool")
	}
	if tool.Handler == nil {
		add("the tool has no handler")
	}
	otherTool := c.OtherTool
	if otherTool == "" {
		for _, candidate := range tools {
			if candidate.Name != "" && candidate.Name != c.Tool {
				otherTool = candidate.Name
				break
			}
		}
	} else {
		if otherTool == c.Tool {
			add("the other tool is the same as the tool")
		}
		if _, ok := service.FindTool(tools, otherTool); !ok {
			add("the other tool is not declared")
		}
	}
	if !c.Store.Healthy() {
		add("the store is not healthy")
	}
	if len(failures) != 0 {
		return failures
	}

	status, err := c.Broker.Status(c.Plugin.Name())
	if err != nil {
		add("the service status could not be read")
		return failures
	}
	if status.State != tara.StateConnected {
		add("the service is not connected")
		return failures
	}
	if status.PrincipalID() != c.PrincipalID {
		add("the connected principal does not match")
		return failures
	}

	expectedVerified, ok := expectedAuditActor(c)
	if !ok {
		add("the identity registry could not be read")
		return failures
	}

	logs := &lockedBuffer{}
	r, err := router.New(router.Options{
		Broker:   c.Broker,
		Store:    c.Store,
		Services: []service.Provider{c.Plugin},
		Clock:    c.Clock,
		Hosts:    []string{checkHost},
		Logger:   slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	if err != nil {
		add("the router could not be built")
		return failures
	}
	handler := r.Handler()

	readGrant := store.Grant{
		Service:     c.Plugin.Name(),
		PrincipalID: c.PrincipalID,
		ActorID:     c.PrincipalID,
	}
	failures = append(failures, checkDenied(c, handler, readGrant,
		"denied: this token may only read here")...)

	if otherTool != "" {
		otherGrant := store.Grant{
			Service:     c.Plugin.Name(),
			PrincipalID: c.PrincipalID,
			ActorID:     c.PrincipalID,
			Write:       true,
			Tools:       []store.ToolAccess{{Name: otherTool, Write: true}},
		}
		failures = append(failures, checkDenied(c, handler, otherGrant,
			"denied: this token may not use this tool")...)
	}

	writeGrant := store.Grant{
		Service:     c.Plugin.Name(),
		PrincipalID: c.PrincipalID,
		ActorID:     c.PrincipalID,
		Write:       true,
		Tools:       []store.ToolAccess{{Name: c.Tool, Write: true}},
	}
	failures = append(failures, checkAuthorized(c, handler, writeGrant, expectedVerified)...)

	if strings.Contains(logs.String(), c.Marker) {
		add("a diagnostic log contains the synthetic marker")
	}
	found, err := scanAllAuditMarker(c.Store, c.Marker)
	if err != nil {
		add("the audit log could not be read")
	} else if found {
		add("the audit log contains the synthetic marker")
	}
	return failures
}

// expectedAuditActor computes the opaque actor reference the store writes for
// a proven person, or unresolved for anything else. It mirrors the store's
// translation without exposing the reference in diagnostics.
func expectedAuditActor(c Case) (string, bool) {
	code := c.PrincipalID
	if c.Plugin.Name() == "eesti" && strings.HasPrefix(code, "EE") {
		code = code[len("EE"):]
	}
	if len(code) != 11 {
		return "unresolved", true
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return "unresolved", true
		}
	}
	id, err := c.Store.KnownIdentity(code)
	if errors.Is(err, store.ErrNotFound) {
		return "unresolved", true
	}
	if err != nil || id.PersonID <= 0 {
		return "", false
	}
	return "person:" + strconv.FormatInt(id.PersonID, 10), true
}

// createToken makes one synthetic agent token with exactly the given grants.
// The token and its label are never returned in a diagnostic.
func createToken(c Case, grants []store.Grant) (token, label string, ok bool) {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return "", "", false
	}
	label = "writecheck-" + hex.EncodeToString(raw)
	token, hash, err := tara.NewAgentToken()
	if err != nil {
		return "", "", false
	}
	if _, err := c.Store.CreateTokenWithAccess(label, hash,
		store.Access{Grants: grants}, c.Clock.Now().Unix(), nil); err != nil {
		return "", "", false
	}
	return token, label, true
}

// callResult is the safe part of one MCP tool answer.
type callResult struct {
	text    string
	isError bool
}

// callTool sends one tools/call request through the router's Handler in memory.
// A nonempty error message is a fixed local failure and never echoes a body.
func callTool(handler http.Handler, token, serviceName, toolName, args string) (callResult, string) {
	var request struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Method  string `json:"method"`
		Params  struct {
			Name      string `json:"name"`
			Arguments struct {
				Service string          `json:"service"`
				Tool    string          `json:"tool"`
				Args    json.RawMessage `json:"args"`
			} `json:"arguments"`
		} `json:"params"`
	}
	request.JSONRPC = "2.0"
	request.ID = 1
	request.Method = "tools/call"
	request.Params.Name = "call"
	request.Params.Arguments.Service = serviceName
	request.Params.Arguments.Tool = toolName
	request.Params.Arguments.Args = json.RawMessage(args)
	body, err := json.Marshal(request)
	if err != nil {
		return callResult{}, "the tool call request could not be built"
	}
	req := httptest.NewRequest(http.MethodPost, "http://"+checkHost+"/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return callResult{}, "the router did not answer the tool call"
	}
	var response struct {
		Result *struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil ||
		response.Error != nil || response.Result == nil ||
		len(response.Result.Content) != 1 || response.Result.Content[0].Type != "text" {
		return callResult{}, "the router answer was not one tool result"
	}
	return callResult{
		text:    response.Result.Content[0].Text,
		isError: response.Result.IsError,
	}, ""
}

// checkDenied drives one refused write case: the call must be denied before
// dispatch, leave the mutation counter unchanged, and write one denied audit
// row with no verified actor.
func checkDenied(c Case, handler http.Handler, grant store.Grant, wantText string) []string {
	var failures []string
	add := func(msg string) { failures = append(failures, "writecheck: "+msg) }

	token, label, ok := createToken(c, []store.Grant{grant})
	if !ok {
		add("could not create a synthetic token")
		return failures
	}
	beforeAudit, err := maxAuditID(c.Store)
	if err != nil {
		add("the audit log could not be read")
		return failures
	}
	beforeMutations := c.Mutations()
	res, callErr := callTool(handler, token, c.Plugin.Name(), c.Tool, c.Args)
	afterMutations := c.Mutations()
	if callErr != "" {
		add(callErr)
		return failures
	}
	if strings.Contains(res.text, c.Marker) {
		add("a denied response contains the synthetic marker")
	}
	if !res.isError {
		add("a denied write tool call was not refused")
	} else if res.text != wantText {
		add("a denied write tool call did not answer the fixed denial")
	}
	if afterMutations != beforeMutations {
		add("a denied write tool call dispatched a mutation")
	}
	rows, err := auditRowsAfter(c.Store, beforeAudit)
	if err != nil {
		add("the audit log could not be read")
	} else if len(rows) != 1 {
		add("a denied write tool call did not write exactly one audit row")
	} else {
		row := rows[0]
		if row.Kind != "denied" || row.Service != c.Plugin.Name() ||
			row.Tool != c.Tool || row.Outcome != "denied" {
			add("a denied write tool call has the wrong audit row")
		}
		if row.Agent != label {
			add("a denied write tool call is audited under the wrong agent")
		}
		if row.RequestedActor != "" || row.VerifiedActor != "" {
			add("a denied write tool call recorded an actor it did not verify")
		}
		if auditRowHasMarker(row, c.Marker) {
			add("an audit row contains the synthetic marker")
		}
	}
	return failures
}

// checkAuthorized drives the matching named write case: the grant permits
// exactly this tool, the returned receipt or fixed error matches the outcome,
// the mutation delta is exact, and the audit row carries the verified actor.
func checkAuthorized(c Case, handler http.Handler, grant store.Grant, expectedVerified string) []string {
	if tool, ok := service.FindTool(c.Plugin.Tools(), c.Tool); ok && tool.Confirmed {
		return checkConfirmedAuthorized(c, handler, grant, expectedVerified)
	}
	var failures []string
	add := func(msg string) { failures = append(failures, "writecheck: "+msg) }

	token, label, ok := createToken(c, []store.Grant{grant})
	if !ok {
		add("could not create a synthetic token")
		return failures
	}
	beforeAudit, err := maxAuditID(c.Store)
	if err != nil {
		add("the audit log could not be read")
		return failures
	}
	beforeMutations := c.Mutations()
	res, callErr := callTool(handler, token, c.Plugin.Name(), c.Tool, c.Args)
	afterMutations := c.Mutations()
	if callErr != "" {
		add(callErr)
		return failures
	}
	if strings.Contains(res.text, c.Marker) {
		add("a write response contains the synthetic marker")
	}
	if afterMutations-beforeMutations != c.WantMutations {
		add("the write dispatched a different number of mutations than declared")
	}
	if msg := checkAuthorizedAnswer(c, res); msg != "" {
		add(msg)
	}
	rows, err := auditRowsAfter(c.Store, beforeAudit)
	if err != nil {
		add("the audit log could not be read")
	} else if len(rows) != 1 {
		add("the write did not write exactly one audit row")
	} else {
		row := rows[0]
		if row.Kind != "call" || row.Service != c.Plugin.Name() ||
			row.Tool != c.Tool || row.Outcome != c.Outcome {
			add("the write has the wrong audit row")
		}
		if row.Agent != label {
			add("the write is audited under the wrong agent")
		}
		if row.RequestedActor != "" {
			add("the write audit row recorded a requested actor for a self call")
		}
		if row.VerifiedActor != expectedVerified {
			add("the write audit row did not record the verified actor")
		}
		if row.FinishedAt == 0 {
			add("the write audit row was not finished")
		}
		if auditRowHasMarker(row, c.Marker) {
			add("an audit row contains the synthetic marker")
		}
	}
	return failures
}

// confirmationIDFromAnswer reads the one-time id from a confirmed preview
// envelope. The id is never included in a diagnostic.
func confirmationIDFromAnswer(text string) (string, bool) {
	var envelope struct {
		Data struct {
			ConfirmationID string `json:"confirmation_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(text), &envelope); err != nil {
		return "", false
	}
	return envelope.Data.ConfirmationID, envelope.Data.ConfirmationID != ""
}

// withConfirmationArgs adds the shared confirm and confirmation_id fields to
// the case argument object.
func withConfirmationArgs(raw, id string) (string, bool) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &members); err != nil || members == nil {
		return "", false
	}
	members["confirm"] = json.RawMessage("true")
	encodedID, err := json.Marshal(id)
	if err != nil {
		return "", false
	}
	members["confirmation_id"] = encodedID
	out, err := json.Marshal(members)
	if err != nil {
		return "", false
	}
	return string(out), true
}

// checkConfirmedAuthorized drives the two calls of a confirmed write: the
// preview must not mutate and must issue a confirmation id, then the
// confirmation must match the declared outcome, mutation count and audit
// actions. A refused confirmation records no action.
func checkConfirmedAuthorized(c Case, handler http.Handler, grant store.Grant, expectedVerified string) []string {
	var failures []string
	add := func(msg string) { failures = append(failures, "writecheck: "+msg) }

	token, label, ok := createToken(c, []store.Grant{grant})
	if !ok {
		add("could not create a synthetic token")
		return failures
	}
	beforeAudit, err := maxAuditID(c.Store)
	if err != nil {
		add("the audit log could not be read")
		return failures
	}
	beforeMutations := c.Mutations()
	preview, callErr := callTool(handler, token, c.Plugin.Name(), c.Tool, c.Args)
	if callErr != "" {
		add(callErr)
		return failures
	}
	if preview.isError {
		add("an authorized confirmed preview answered an error")
		return failures
	}
	if afterPreview := c.Mutations(); afterPreview != beforeMutations {
		add("a confirmed preview dispatched a mutation")
		return failures
	}
	id, ok := confirmationIDFromAnswer(preview.text)
	if !ok {
		add("a confirmed preview answer carried no confirmation id")
		return failures
	}
	if c.Between != nil {
		c.Between()
	}
	baseArgs := c.Args
	if c.ConfirmArgs != "" {
		baseArgs = c.ConfirmArgs
	}
	confirmArgs, ok := withConfirmationArgs(baseArgs, id)
	if !ok {
		add("the confirmation arguments could not be built")
		return failures
	}
	res, callErr := callTool(handler, token, c.Plugin.Name(), c.Tool, confirmArgs)
	if callErr != "" {
		add(callErr)
		return failures
	}
	afterMutations := c.Mutations()
	if afterMutations-beforeMutations != c.WantMutations {
		add("the write dispatched a different number of mutations than declared")
	}
	if strings.Contains(res.text, c.Marker) {
		add("a confirmed write response contains the synthetic marker")
	}
	if msg := checkAuthorizedAnswer(c, res); msg != "" {
		add(msg)
	}
	rows, err := auditRowsAfter(c.Store, beforeAudit)
	if err != nil {
		add("the audit log could not be read")
		return failures
	}
	if len(rows) != 2 {
		add("a confirmed write did not write exactly the preview and confirmation audit rows")
		return failures
	}
	final, previewRow := rows[0], rows[1]
	if final.Kind != "call" || final.Service != c.Plugin.Name() ||
		final.Tool != c.Tool || final.Outcome != c.Outcome || final.Action != c.Action {
		add("the confirmed write has the wrong final audit row")
	}
	if previewRow.Kind != "call" || previewRow.Service != c.Plugin.Name() ||
		previewRow.Tool != c.Tool || previewRow.Outcome != "ok" || previewRow.Action != "preview" {
		add("the confirmed preview has the wrong audit row")
	}
	for _, row := range []store.AuditRow{final, previewRow} {
		if row.Agent != label {
			add("the confirmed write is audited under the wrong agent")
		}
		if row.RequestedActor != "" {
			add("the confirmed write audit row recorded a requested actor for a self call")
		}
		if row.VerifiedActor != expectedVerified {
			add("the confirmed write audit row did not record the verified actor")
		}
		if row.FinishedAt == 0 {
			add("the confirmed write audit row was not finished")
		}
		if auditRowHasMarker(row, c.Marker) {
			add("an audit row contains the synthetic marker")
		}
		for _, field := range []string{
			row.Kind, row.Agent, row.Service, row.Tool,
			row.RequestedActor, row.VerifiedActor, row.Outcome, row.Action,
		} {
			if strings.Contains(field, id) {
				add("an audit row contains the confirmation id")
			}
		}
	}
	return failures
}

// checkAuthorizedAnswer checks that the answer is the matching receipt or the
// fixed error named by the case outcome, without echoing either.
func checkAuthorizedAnswer(c Case, res callResult) string {
	switch c.Outcome {
	case "ok", "partial":
		if res.isError {
			return "an authorized write answered an error instead of a receipt"
		}
		var envelope struct {
			Subject struct {
				ID string `json:"id"`
			} `json:"subject"`
			Data map[string]json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal([]byte(res.text), &envelope); err != nil {
			return "the authorized write answer is not the call envelope"
		}
		if envelope.Subject.ID != c.PrincipalID {
			return "the authorized write answer names a different subject"
		}
		if envelope.Data == nil {
			return "the authorized write answer carries no receipt"
		}
		var status string
		if raw, ok := envelope.Data["status"]; ok {
			_ = json.Unmarshal(raw, &status)
		}
		want := c.Status
		if want == "" {
			want = "sent"
			if c.Outcome == "partial" {
				want = "partial"
			}
		}
		if status != want {
			return "the authorized write receipt has the wrong status"
		}
		if want == "accepted" {
			if raw, ok := envelope.Data["state"]; ok && string(bytes.TrimSpace(raw)) != "null" {
				return "an accepted write receipt carried state"
			}
		}
		return ""
	default:
		if !res.isError {
			return "an authorized write expected a fixed error but answered a receipt"
		}
		if !permittedFixedError(c.Outcome, res.text) {
			return "the authorized write answer is not a permitted fixed error for its outcome"
		}
		return ""
	}
}

// markedJSON reports whether the decoded JSON contains marker in a key or a
// string value.
func markedJSON(v any, marker string) bool {
	switch x := v.(type) {
	case string:
		return strings.Contains(x, marker)
	case []any:
		for _, item := range x {
			if markedJSON(item, marker) {
				return true
			}
		}
	case map[string]any:
		for key, item := range x {
			if strings.Contains(key, marker) || markedJSON(item, marker) {
				return true
			}
		}
	}
	return false
}

// permittedFixedError reports whether text is exactly one of the fixed
// messages allowed for the outcome code.
func permittedFixedError(outcome, text string) bool {
	code := tara.Code(outcome)
	prefix := outcome + ": "
	if !strings.HasPrefix(text, prefix) {
		return false
	}
	msg := text[len(prefix):]
	if fixedErrorMessages[code][msg] {
		return true
	}
	for fixedPrefix, want := range safeStatusPrefixes {
		if want != code || !strings.HasPrefix(msg, fixedPrefix) {
			continue
		}
		rest := msg[len(fixedPrefix):]
		if len(rest) == 3 &&
			rest[0] >= '0' && rest[0] <= '9' &&
			rest[1] >= '0' && rest[1] <= '9' &&
			rest[2] >= '0' && rest[2] <= '9' {
			return true
		}
	}
	return false
}

// fixedErrorMessages are the complete messages the core and reviewed
// plugins may put after a stable code, from contracts section 3 and
// the safe-message table of package tara. Arbitrary trailing text is
// never a fixed error.
var fixedErrorMessages = map[tara.Code]map[string]bool{
	tara.CodeActorRefused: {
		"the actor is not a person":                         true,
		"the portal does not allow acting as this identity": true,
		"this service has no other identities":              true,
		"unknown actor":                                     true,
	},
	tara.CodeBadRequest: {
		"a service has no name":                            true,
		"agent is required":                                true,
		"ambiguous request body":                           true,
		"args must be an object":                           true,
		"at least one service is required":                 true,
		"care report has an invalid platform host":         true,
		"care report has an invalid practice registration": true,
		"care report has no GP code":                       true,
		"care report is not a person":                      true,
		"care report is not authenticated":                 true,
		"care reporting is not enabled":                    true,
		"client is nil":                                    true,
		"client is not usable":                             true,
		"conflicting care report":                          true,
		"conflicting self report":                          true,
		"context is nil":                                   true,
		"cookie rule has no usable name":                   true,
		"could not build the confirmation body":            true,
		"confirmation has expired":                         true,
		"confirmation id is required":                      true,
		"confirmation is not valid":                        true,
		"confirmation requires confirm true":               true,
		"confirmed operation requires write authority":     true,
		"invalid preview":                                  true,
		"nothing to confirm":                               true,
		"only one write is allowed":                        true,
		"could not build the request":                      true,
		"could not build the switch body":                  true,
		"could not start a login":                          true,
		"counties must be up to 20 codes of 1 to 4 digits": true,
		"DELETE endpoint requires a write tool":            true,
		"DELETE endpoint takes no body":                    true,
		"duplicate binding key":                            true,
		"duplicate header":                                 true,
		"duplicate platform code":                          true,
		"duplicate platform host":                          true,
		"duplicate practice registration":                  true,
		"eesti.ee is acting as a company in this session; switch back to yourself on the portal": true,
		"endpoint has no name":                                   true,
		"endpoint not available to tools":                        true,
		"from is after to":                                       true,
		"from must be a date in YYYY-MM-DD form":                 true,
		"from must not be before today":                          true,
		"header not allowed":                                     true,
		"id is required":                                         true,
		"id must not be blank":                                   true,
		"identity is required":                                   true,
		"invalid arguments":                                      true,
		"invalid browser login arguments":                        true,
		"invalid date date":                                      true,
		"invalid fine number":                                    true,
		"invalid from date":                                      true,
		"invalid register code":                                  true,
		"invalid request body":                                   true,
		"invalid request":                                        true,
		"invalid to date":                                        true,
		"kind must be examination, ambulance or epicrisis":       true,
		"limit must be between 1 and 1000":                       true,
		"login binding has no provider":                          true,
		"login binding is not available":                         true,
		"login details are not accepted for this method":         true,
		"login details are not accepted for this source":         true,
		"login method is not offered":                            true,
		"login plan has no binding":                              true,
		"login selection is ambiguous":                           true,
		"months_ahead must be between 0 and 24":                  true,
		"months_back must be between 0 and 60":                   true,
		"multiplexed POST requires a body validator":             true,
		"no browser interaction is waiting":                      true,
		"no operation":                                           true,
		"no providers to compile":                                true,
		"no such login attempt":                                  true,
		"not the browser controller of this login":               true,
		"offset out of range":                                    true,
		"operation has no subject":                               true,
		"operation is nil":                                       true,
		"operation is over":                                      true,
		"origin does not parse":                                  true,
		"origin has a fragment":                                  true,
		"origin has a path":                                      true,
		"origin has a query":                                     true,
		"origin has no host":                                     true,
		"origin scheme must be https":                            true,
		"page must be at least 1":                                true,
		"passive has no schedule to declare":                     true,
		"path arguments do not match":                            true,
		"phone hint is not a phone number":                       true,
		"platform claims have no service name":                   true,
		"platform code is empty":                                 true,
		"platform host is not a normalized DNS host":             true,
		"portal origin does not parse":                           true,
		"practice registration is not eight ASCII digits":        true,
		"practice report has an invalid GP code":                 true,
		"practice report has an invalid local GP":                true,
		"practice report has an invalid local practice":          true,
		"practice report has an invalid membership":              true,
		"practice report has an invalid practice registration":   true,
		"practice report has no local practice":                  true,
		"practice report is not a person":                        true,
		"practice report is not authenticated":                   true,
		"practice reporting is not enabled":                      true,
		"principal is required":                                  true,
		"probe estimate must be longer than its interval":        true,
		"probe needs a positive interval":                        true,
		"providers must be up to 20 codes of 8 digits":           true,
		"query must be 3 to 64 characters":                       true,
		"query parameter not declared":                           true,
		"query parameter repeated":                               true,
		"renew margin must be shorter than its maximum age":      true,
		"renew needs a positive margin":                          true,
		"request body too large":                                 true,
		"request headers too large":                              true,
		"self report is not a person":                            true,
		"self report needs an actor id":                          true,
		"service has no identity interface":                      true,
		"service has no name":                                    true,
		"service is missing":                                     true,
		"service is nil":                                         true,
		"service is not waiting for a login":                     true,
		"service is required":                                    true,
		"service must be 3 to 12 capital letters or digits":      true,
		"session binding is not available":                       true,
		"session policy has a negative interval":                 true,
		"session policy has no maintenance mode":                 true,
		"since must be a date in YYYY-MM-DD form":                true,
		"store is required":                                      true,
		"the browser interaction is over":                        true,
		"the browser result does not match the launch":           true,
		"the browser result was already submitted":               true,
		"the login attempt already has a controller":             true,
		"the portal refused this fine":                           true,
		"the portal refused this fine: BAD_REQUEST":              true,
		"the portal refused this fine: CANNOT_SERVE":             true,
		"the portal refused this fine: FORBIDDEN":                true,
		"the portal refused this fine: INVALID_DATASET":          true,
		"the portal refused this fine: OK_NOT_ACCEPTED":          true,
		"the portal refused this fine: OK_NO_DATA":               true,
		"the portal refused this search":                         true,
		"the providers hold a nil provider":                      true,
		"the window must be at most 12 months":                   true,
		"this login may not use a browser":                       true,
		"time_of_day must be any, morning, afternoon or evening": true,
		"to must be a date in YYYY-MM-DD form":                   true,
		"to must not be before from":                             true,
		"too many registers":                                     true,
		"too many requests for this operation":                   true,
		"tool is required":                                       true,
		"undeclared endpoint":                                    true,
		"unknown fine number":                                    true,
		"unknown id: pass record_id of a history item unchanged": true,
		"unknown login method":                                   true,
		"unknown service":                                        true,
		"unknown tool":                                           true,
		"unsafe header value":                                    true,
		"weekdays must be up to 7 of MONDAY to SUNDAY":           true,
	},
	tara.CodeBlocked: {
		"the portal's firewall refused the request; retry later": true,
	},
	tara.CodeDeliveryUnknown: {
		"delivery unknown, check the conversation before sending again": true,
		tara.PortalUnknownMessage: true,
	},
	tara.CodeDenied: {
		"no access to this service":           true,
		"not allowed to act as this identity": true,
		"not allowed to use this token":       true,
		"not allowed to use this tool":        true,
		"the token may not do this":           true,
		"unauthenticated":                     true,
	},
	tara.CodeNotConnected: {
		"log in again through the dashboard": true,
		"log in through the dashboard":       true,
		"recovering":                         true,
		"service disabled":                   true,
		"session changed":                    true,
		"session expired":                    true,
		"session is missing":                 true,
		"shutting down":                      true,
	},
	tara.CodeQueueFull: {
		"too many operations are waiting": true,
	},
	tara.CodeResourceDenied: {
		"not found":                       true,
		"resource denied":                 true,
		"the portal refused this request": true,
	},
	tara.CodeStorage: {
		"audit unavailable":                       true,
		"could not audit the login":               true,
		"could not check the login authorization": true,
		"could not check the token":               true,
		"could not read care history":             true,
		"could not read state":                    true,
		"could not read the actor list":           true,
		"could not read the owner login details":  true,
		"could not save state":                    true,
		"could not save the actor list":           true,
		"could not save the session":              true,
		"could not save":                          true,
		"storage unavailable":                     true,
		"store is not available":                  true,
	},
	tara.CodeTimeout: {
		"caller gave up":                     true,
		"discovery stopped":                  true,
		"not enough time to switch identity": true,
		"request timed out":                  true,
		"self report was canceled":           true,
		"session about to expire":            true,
		"shutting down":                      true,
		"the browser login timed out":        true,
	},
	tara.CodeUpstream: {
		"ambiguous answer":                                 true,
		"cannot generate correlation id":                   true,
		"could not build the search body":                  true,
		"could not check the session":                      true,
		"could not read the current user":                  true,
		"could not read the representatives":               true,
		"could not refresh the session":                    true,
		"could not start a login":                          true,
		"current user has no code":                         true,
		"document too large":                               true,
		"identity changed during the call":                 true,
		"identity check failed":                            true,
		"identity could not be verified":                   true,
		"identity is not settled":                          true,
		"identity switch did not complete":                 true,
		"identity switch rejected":                         true,
		"internal error":                                   true,
		"invalid stored query":                             true,
		"item is not JSON":                                 true,
		"item too large":                                   true,
		"no response":                                      true,
		"portal request failed":                            true,
		"portal session check failed":                      true,
		"rate limited":                                     true,
		"reported identity does not match the principal":   true,
		"response headers too large":                       true,
		"response too large":                               true,
		"result could not be encoded":                      true,
		"result does not marshal":                          true,
		"result too large":                                 true,
		"service declares two identity strategies":         true,
		"session has no expiry":                            true,
		"the data route answered an unexpected status":     true,
		"the extend route answered an unexpected status":   true,
		"the portal does not name the logged-in person":    true,
		"the refresh did not extend the session":           true,
		"the rotation route answered an unexpected status": true,
		"time zone unavailable":                            true,
		"token info has no expiry":                         true,
		"unexpected redirect":                              true,
		"unreadable answer":                                true,
		"unreadable benefit":                               true,
		"unreadable current user":                          true,
		"unreadable documents":                             true,
		"unreadable driving licences":                      true,
		"unreadable health certificates":                   true,
		"unreadable insurance":                             true,
		"unreadable notary transactions":                   true,
		"unreadable payout account":                        true,
		"unreadable person":                                true,
		"unreadable properties":                            true,
		"unreadable registers":                             true,
		"unreadable representatives":                       true,
		"unreadable response":                              true,
		"unreadable sick leave":                            true,
		"unreadable tax debt":                              true,
		"unreadable token info":                            true,
		"unreadable usages":                                true,
		"unreadable userinfo":                              true,
		"unreadable vehicles":                              true,
		"unreadable work ability":                          true,
		"unsupported content encoding":                     true,
		"upstream failure":                                 true,
		"userinfo has no expiry":                           true,
	},
}

// safeStatusPrefixes are the fixed phrases whose message is the phrase
// and exactly three digits of HTTP status.
var safeStatusPrefixes = map[string]tara.Code{
	"unexpected status ":        tara.CodeUpstream,
	"refresh answered ":         tara.CodeUpstream,
	"current user answered ":    tara.CodeUpstream,
	"representatives answered ": tara.CodeUpstream,
	"session check answered ":   tara.CodeUpstream,
	"switch answered ":          tara.CodeUpstream,
	"the data route answered ":  tara.CodeUpstream,
}

// maxAuditID returns the newest audit row id, or zero for an empty table.
func maxAuditID(s *store.Store) (int64, error) {
	rows, err := s.AuditList(0, 1)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	return rows[0].ID, nil
}

// auditRowsAfter returns the rows newer than afterID, newest first.
func auditRowsAfter(s *store.Store, afterID int64) ([]store.AuditRow, error) {
	var out []store.AuditRow
	before := int64(0)
	for {
		rows, err := s.AuditList(before, 200)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return out, nil
		}
		for _, row := range rows {
			if row.ID <= afterID {
				return out, nil
			}
			out = append(out, row)
		}
		if len(rows) < 200 {
			return out, nil
		}
		before = rows[len(rows)-1].ID
	}
}

// auditRowHasMarker reports whether any stored audit field contains marker.
func auditRowHasMarker(row store.AuditRow, marker string) bool {
	for _, value := range []string{
		row.Kind, row.Agent, row.Service, row.Tool,
		row.RequestedActor, row.VerifiedActor, row.Outcome,
	} {
		if strings.Contains(value, marker) {
			return true
		}
	}
	return false
}

// scanAllAuditMarker scans the whole audit table for marker.
func scanAllAuditMarker(s *store.Store, marker string) (bool, error) {
	before := int64(0)
	for {
		rows, err := s.AuditList(before, 200)
		if err != nil {
			return false, err
		}
		if len(rows) == 0 {
			return false, nil
		}
		for _, row := range rows {
			if auditRowHasMarker(row, marker) {
				return true, nil
			}
		}
		if len(rows) < 200 {
			return false, nil
		}
		before = rows[len(rows)-1].ID
	}
}

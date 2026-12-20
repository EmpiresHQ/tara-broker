package perearst24

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

func findServiceTool(t *testing.T, svc *Service, name string) service.Tool {
	t.Helper()
	for _, tool := range svc.Tools() {
		if tool.Name == name {
			if tool.Handler == nil {
				t.Fatal("tool handler is nil")
			}
			return tool
		}
	}
	t.Fatalf("tool %q is missing", name)
	return service.Tool{}
}

func callConversations(t *testing.T, svc *Service, c tara.Client, subject tara.Actor, args string) (any, error) {
	t.Helper()
	tool := findServiceTool(t, svc, "conversations")
	return tool.Handler(context.Background(), toolOp(c, subject), json.RawMessage(args))
}

type conversationItemView struct {
	ID              string  `json:"id"`
	ClinicID        string  `json:"clinicId"`
	ClinicName      string  `json:"clinicName"`
	Status          string  `json:"status"`
	Type            string  `json:"type"`
	Flow            string  `json:"flow"`
	CreatedAt       string  `json:"createdAt"`
	WaitingFor      *string `json:"waitingFor"`
	WaitsForPatient bool    `json:"waits_for_patient"`
}

type conversationsView struct {
	Items    []conversationItemView `json:"items"`
	Total    int                    `json:"total"`
	Page     int                    `json:"page"`
	Size     int                    `json:"size"`
	Complete bool                   `json:"complete"`
	NextPage *int                   `json:"next_page"`
}

// slicedContactsClient answers contacts reads like the local fake portal:
// the fixture entries are sliced by the requested size and page.
func slicedContactsClient(t *testing.T, fixtureBody string) *contactClient {
	t.Helper()
	var top struct {
		EContacts []json.RawMessage `json:"eContacts"`
	}
	if err := json.Unmarshal([]byte(fixtureBody), &top); err != nil {
		t.Fatal("contacts fixture is not a JSON page")
	}
	return &contactClient{next: func(req tara.Request) (*tara.Response, error) {
		if req.Endpoint == configRoute {
			return parsedOK(fixtureConfig(t, "self")), nil
		}
		if req.Endpoint != "e-contacts" {
			return nil, errors.New("unexpected endpoint")
		}
		size, err := strconv.Atoi(req.Query.Get("size"))
		if err != nil || size < 1 {
			return &tara.Response{Status: http.StatusBadRequest}, nil
		}
		page, err := strconv.Atoi(req.Query.Get("page"))
		if err != nil || page < 0 {
			return &tara.Response{Status: http.StatusBadRequest}, nil
		}
		entries := []json.RawMessage{}
		if page <= len(top.EContacts)/size {
			start := page * size
			if start < len(top.EContacts) {
				end := start + size
				if end > len(top.EContacts) {
					end = len(top.EContacts)
				}
				entries = append(entries, top.EContacts[start:end]...)
			}
		}
		raw, err := json.Marshal(map[string]any{"eContacts": entries})
		if err != nil {
			return nil, errors.New("could not marshal synthetic page")
		}
		return parsedOK(string(raw)), nil
	}}
}

// TestNewestFirst checks local newest-first ordering, the exact projected
// fields, PATIENT versus null, paging defaults and continuation on a possibly
// full page.
func TestNewestFirst(t *testing.T) {
	svc := newService(fakePortalOrigin)
	owner := ownerToolSubject()

	t.Run("defaults sort newest first and project whole records", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
		)
		got, err := callConversations(t, svc, c, owner, `{}`)
		if err != nil {
			t.Fatalf("conversations returned error code %q, want nil", tara.CodeOf(err))
		}
		var out conversationsView
		raw := decodeJSONResult(t, got, &out)
		if len(out.Items) != 3 {
			t.Fatalf("conversations returned %d item(s), want 3", len(out.Items))
		}
		wantIDs := []string{"5003", "5002", "5001"}
		for i, want := range wantIDs {
			if out.Items[i].ID != want {
				t.Errorf("item %d id mismatch, want newest-first order", i)
			}
		}
		if out.Items[0].ClinicID != "7001" || out.Items[0].ClinicName != "Synthetic Family Clinic" {
			t.Error("item did not project clinicId and clinicName as strings")
		}
		if out.Items[0].Status != "SUBMITTED" || out.Items[0].Type != "OTHER_PROBLEM" ||
			out.Items[0].Flow != "PATIENT_TO_CLINIC" ||
			out.Items[0].CreatedAt != "2026-12-12T14:45:00Z" {
			t.Error("item did not preserve its exact projected fields")
		}
		if out.Items[0].WaitingFor != nil || out.Items[0].WaitsForPatient {
			t.Error("null waitingFor was not projected as null with waits_for_patient false")
		}
		if out.Items[1].ID != "5002" || out.Items[1].WaitingFor == nil ||
			*out.Items[1].WaitingFor != "PATIENT" || !out.Items[1].WaitsForPatient {
			t.Error("PATIENT waitingFor was not projected as PATIENT with waits_for_patient true")
		}
		if out.Items[2].ID != "5001" || out.Items[2].Status != "COMPLETED" ||
			out.Items[2].Type != "REQUEST_LABS" || out.Items[2].WaitingFor != nil ||
			out.Items[2].WaitsForPatient {
			t.Error("completed item did not keep COMPLETED, its type and null waitingFor")
		}
		if out.Total != 3 || out.Page != 0 || out.Size != 20 || !out.Complete || out.NextPage != nil {
			t.Error("short default page was not complete with total 3, page 0 and size 20")
		}
		if strings.Contains(raw, "actions") || strings.Contains(raw, "SYNTHETIC-QUESTION-MARKER") {
			t.Error("the list result exposed the private actions array")
		}
		if strings.Contains(raw, "patientName") || strings.Contains(raw, "Testi Omanik") {
			t.Error("the list result exposed patientName or matched on it")
		}

		if len(c.requests) != 2 {
			t.Fatalf("conversations sent %d request(s), want config and one contacts page", len(c.requests))
		}
		if c.requests[0].Endpoint != configRoute {
			t.Error("conversations did not verify config before listing")
		}
		req := c.requests[1]
		if req.Endpoint != "e-contacts" {
			t.Errorf("contacts endpoint = %q, want e-contacts", req.Endpoint)
		}
		if got := req.Query.Get("size"); got != "20" {
			t.Errorf("default size query = %q, want 20", got)
		}
		if got := req.Query.Get("page"); got != "0" {
			t.Errorf("default page query = %q, want measured paging base 0", got)
		}
		if len(req.Query) != 2 {
			t.Errorf("contacts query has %d keys, want exactly size and page", len(req.Query))
		}
		if got := req.Header.Get("Accept"); got != "application/json" {
			t.Errorf("contacts Accept = %q, want application/json", got)
		}
		if got := req.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("contacts Content-Type = %q, want application/json", got)
		}
		if got := req.Header.Get("Origin"); got != "" {
			t.Errorf("plugin set Origin itself, want the core to derive it")
		}
		if len(req.PathArgs) != 0 || len(req.Body) != 0 {
			t.Error("contacts list request carried path arguments or a body")
		}
	})

	t.Run("a full page with more records reports explicit continuation", func(t *testing.T) {
		c := slicedContactsClient(t, fixtureContacts(t, "self_page"))
		got, err := callConversations(t, svc, c, owner, `{"page":0,"size":2}`)
		if err != nil {
			t.Fatalf("full page returned error code %q, want nil", tara.CodeOf(err))
		}
		var out conversationsView
		decodeJSONResult(t, got, &out)
		if out.Total != 3 || len(out.Items) != 2 {
			t.Fatalf("full page returned %d item(s) with total %d, want 2 of 3", len(out.Items), out.Total)
		}
		if out.Items[0].ID != "5003" || out.Items[1].ID != "5002" {
			t.Error("full page was not sorted newest-first")
		}
		if out.Complete {
			t.Error("page with records remaining was marked complete")
		}
		if out.NextPage == nil || *out.NextPage != 1 {
			t.Error("page with records remaining did not name next_page 1")
		}
		if len(c.requests) != 3 {
			t.Fatalf("full page sent %d request(s), want config and two scan pages", len(c.requests))
		}
		for i, wantPage := range []string{"0", "1"} {
			req := c.requests[i+1]
			if got := req.Query.Get("size"); got != "2" {
				t.Errorf("scan %d size query = %q, want 2", i, got)
			}
			if got := req.Query.Get("page"); got != wantPage {
				t.Errorf("scan %d page query = %q, want %s", i, got, wantPage)
			}
		}

		nextClient := slicedContactsClient(t, fixtureContacts(t, "self_page"))
		got, err = callConversations(t, svc, nextClient, owner, `{"page":1,"size":2}`)
		if err != nil {
			t.Fatalf("next page returned error code %q, want nil", tara.CodeOf(err))
		}
		var next conversationsView
		decodeJSONResult(t, got, &next)
		if next.Total != 3 || len(next.Items) != 1 || next.Items[0].ID != "5001" ||
			!next.Complete || next.NextPage != nil {
			t.Error("next_page did not return the remaining whole record")
		}
	})

	t.Run("multi-page ordering is established before pagination", func(t *testing.T) {
		c := slicedContactsClient(t, fixtureContacts(t, "self_page"))
		got, err := callConversations(t, svc, c, owner, `{"page":0,"size":1}`)
		if err != nil {
			t.Fatalf("multi-page list returned error code %q, want nil", tara.CodeOf(err))
		}
		var out conversationsView
		decodeJSONResult(t, got, &out)
		if out.Total != 3 || len(out.Items) != 1 || out.Items[0].ID != "5003" {
			t.Fatal("page 0 size 1 did not return the globally newest conversation")
		}
		if out.Complete || out.NextPage == nil || *out.NextPage != 1 {
			t.Error("multi-page page 0 did not report the usable next page")
		}
		wantPages := []string{"0", "1", "2", "3"}
		if len(c.requests) != 1+len(wantPages) {
			t.Fatalf("multi-page scan sent %d request(s), want config and %d pages", len(c.requests), len(wantPages))
		}
		for i, want := range wantPages {
			if got := c.requests[i+1].Query.Get("page"); got != want {
				t.Errorf("scan request %d page = %q, want %s", i, got, want)
			}
		}
	})

	t.Run("an empty page is complete and keeps an empty array", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "empty_page")),
		)
		got, err := callConversations(t, svc, c, owner, `{"page":1,"size":20}`)
		if err != nil {
			t.Fatalf("empty page returned error code %q, want nil", tara.CodeOf(err))
		}
		var out conversationsView
		raw := decodeJSONResult(t, got, &out)
		if out.Total != 0 || len(out.Items) != 0 || !out.Complete || out.NextPage != nil {
			t.Error("empty page was not complete with no continuation")
		}
		if !strings.Contains(raw, `"items":[]`) {
			t.Error("empty item list was not encoded as an empty JSON array")
		}
		if len(c.requests) != 2 {
			t.Fatalf("empty page sent %d request(s), want 2", len(c.requests))
		}
		if got := c.requests[1].Query.Get("page"); got != "0" {
			t.Errorf("empty scan query = %q, want the paging base 0", got)
		}
	})

	t.Run("bounds are refused before any request", func(t *testing.T) {
		for _, args := range []string{
			`{"page":-1}`,
			`{"size":0}`,
			`{"size":101}`,
			`{"size":-1}`,
			`{"page":"0"}`,
			`{"size":"20"}`,
			`{"page":1.5}`,
			`{"size":20.0}`,
		} {
			c := scriptedResponses(t)
			got, err := callConversations(t, svc, c, owner, args)
			if err == nil {
				t.Fatal("conversations accepted an out-of-bounds argument")
			}
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Errorf("bounds error code = %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
			}
			if got != nil {
				t.Error("out-of-bounds arguments still returned a result")
			}
			if len(c.requests) != 0 {
				t.Errorf("out-of-bounds arguments sent %d request(s), want none", len(c.requests))
			}
		}
	})

	t.Run("maximum page overflow is refused with a fixed limit error", func(t *testing.T) {
		maxInt := int(^uint(0) >> 1)
		for _, size := range []int{1, 2, 20, maxContactPageSize} {
			args := `{"page":` + strconv.Itoa(maxInt) + `,"size":` + strconv.Itoa(size) + `}`
			c := scriptedResponses(t)
			got, err := callConversations(t, svc, c, owner, args)
			if err == nil {
				t.Fatal("conversations accepted a page whose continuation cannot be represented")
			}
			if tara.CodeOf(err) != tara.CodeBadRequest || err.Error() != "bad_request: offset out of range" {
				t.Errorf("maximum page error code = %q, want the fixed offset-out-of-range refusal", tara.CodeOf(err))
			}
			if got != nil || len(c.requests) != 0 {
				t.Error("maximum page still reached the portal or returned data")
			}
		}
	})
}

// TestNoGenericResource checks the tool is closed and the endpoint table has
// no generic or arbitrary-path resource.
func TestNoGenericResource(t *testing.T) {
	svc := newService("")
	tool := findServiceTool(t, svc, "conversations")

	var schema struct {
		Type                 string                     `json:"type"`
		Properties           map[string]json.RawMessage `json:"properties"`
		AdditionalProperties *bool                      `json:"additionalProperties"`
	}
	if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
		t.Fatal("conversations input schema is not JSON")
	}
	if schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
		t.Fatal("conversations input schema is not a closed object")
	}
	if len(schema.Properties) != 2 {
		t.Fatalf("conversations schema has %d properties, want only page and size", len(schema.Properties))
	}
	for _, key := range []string{"page", "size"} {
		if _, ok := schema.Properties[key]; !ok {
			t.Errorf("conversations schema is missing %q", key)
		}
	}

	for _, args := range []string{
		`{"path":"/api/persons"}`,
		`{"page":0,"resource":"/api/prm/clinic/patients"}`,
		`{"Size":20}`,
		`{"page":null}`,
		`{"size":20,"size":10}`,
	} {
		c := scriptedResponses(t)
		got, err := callConversations(t, svc, c, ownerToolSubject(), args)
		if err == nil {
			t.Fatal("conversations accepted an unknown or malformed key")
		}
		if tara.CodeOf(err) != tara.CodeBadRequest {
			t.Errorf("unknown key code = %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
		}
		if got != nil || len(c.requests) != 0 {
			t.Error("unknown key still reached the portal or returned data")
		}
	}

	conversation := findServiceTool(t, svc, "conversation")
	var conversationSchema struct {
		Type                 string                     `json:"type"`
		Properties           map[string]json.RawMessage `json:"properties"`
		Required             []string                   `json:"required"`
		AdditionalProperties *bool                      `json:"additionalProperties"`
	}
	if err := json.Unmarshal(conversation.InputSchema, &conversationSchema); err != nil {
		t.Fatal("conversation input schema is not JSON")
	}
	if conversationSchema.Type != "object" || conversationSchema.AdditionalProperties == nil ||
		*conversationSchema.AdditionalProperties {
		t.Fatal("conversation input schema is not a closed object")
	}
	if len(conversationSchema.Properties) != 3 {
		t.Fatalf("conversation schema has %d properties, want only conversation_id, limit and offset",
			len(conversationSchema.Properties))
	}
	for _, key := range []string{"conversation_id", "limit", "offset"} {
		if _, ok := conversationSchema.Properties[key]; !ok {
			t.Errorf("conversation schema is missing %q", key)
		}
	}
	if len(conversationSchema.Required) != 1 || conversationSchema.Required[0] != "conversation_id" {
		t.Error("conversation schema does not require exactly conversation_id")
	}
	if len(conversation.OutputSchema) == 0 {
		t.Error("conversation tool has no output schema")
	}
	if strings.Contains(conversation.Description, "oldest first") ||
		!strings.Contains(conversation.Description, "portal order") {
		t.Error("conversation description does not describe portal order without a chronological guarantee")
	}

	clinics := findServiceTool(t, svc, "clinics")
	var clinicsSchema struct {
		Type                 string                     `json:"type"`
		Properties           map[string]json.RawMessage `json:"properties"`
		Required             []string                   `json:"required"`
		AdditionalProperties *bool                      `json:"additionalProperties"`
	}
	if err := json.Unmarshal(clinics.InputSchema, &clinicsSchema); err != nil {
		t.Fatal("clinics input schema is not JSON")
	}
	if clinicsSchema.Type != "object" || clinicsSchema.AdditionalProperties == nil ||
		*clinicsSchema.AdditionalProperties {
		t.Fatal("clinics input schema is not a closed object")
	}
	if len(clinicsSchema.Properties) != 1 {
		t.Fatalf("clinics schema has %d properties, want only offset", len(clinicsSchema.Properties))
	}
	if len(clinicsSchema.Required) != 0 {
		t.Error("clinics schema must leave offset optional")
	}
	offsetRaw, ok := clinicsSchema.Properties["offset"]
	if !ok {
		t.Fatal("clinics schema is missing offset")
	}
	var offsetSchema struct {
		Type        string `json:"type"`
		Minimum     *int   `json:"minimum"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(offsetRaw, &offsetSchema); err != nil {
		t.Fatal("clinics offset schema is not JSON")
	}
	if offsetSchema.Type != "integer" || offsetSchema.Minimum == nil ||
		*offsetSchema.Minimum != 0 || offsetSchema.Description == "" {
		t.Error("clinics offset schema is not an optional described nonnegative integer")
	}
	if len(clinics.OutputSchema) == 0 {
		t.Error("clinics tool has no output schema")
	}
	for _, args := range []string{
		`{"clinic_id":"7001"}`,
		`{"path":"/api/persons"}`,
		`{"clinic_id":null}`,
		`{"clinic_id":"7001","clinic_id":"7001"}`,
		`{"offset":-1}`,
		`{"offset":null}`,
		`{"offset":"0"}`,
	} {
		c := scriptedResponses(t)
		got, err := callClinics(t, svc, c, ownerToolSubject(), args)
		if err == nil {
			t.Fatal("clinics accepted an argument despite taking none")
		}
		if tara.CodeOf(err) != tara.CodeBadRequest {
			t.Errorf("clinics argument error code = %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
		}
		if got != nil || len(c.requests) != 0 {
			t.Error("clinics argument error still reached the portal or returned data")
		}
	}

	sendTool := findServiceTool(t, svc, "send_message")
	if !sendTool.Write {
		t.Error("send_message is not declared as a write tool")
	}
	if sendTool.Effect != "" {
		t.Error("send_message declares an effect")
	}
	if !strings.Contains(sendTool.Description, "answer_question") {
		t.Error("send_message description does not direct an awaiting inquiry to answer_question")
	}
	var sendSchema struct {
		Type                 string                     `json:"type"`
		Properties           map[string]json.RawMessage `json:"properties"`
		Required             []string                   `json:"required"`
		AdditionalProperties *bool                      `json:"additionalProperties"`
	}
	if err := json.Unmarshal(sendTool.InputSchema, &sendSchema); err != nil {
		t.Fatal("send_message input schema is not JSON")
	}
	if sendSchema.Type != "object" || sendSchema.AdditionalProperties == nil ||
		*sendSchema.AdditionalProperties {
		t.Fatal("send_message input schema is not a closed object")
	}
	if len(sendSchema.Properties) != 2 {
		t.Fatalf("send_message schema has %d properties, want only conversation_id and text", len(sendSchema.Properties))
	}
	for _, key := range []string{"conversation_id", "text"} {
		if _, ok := sendSchema.Properties[key]; !ok {
			t.Errorf("send_message schema is missing %q", key)
		}
	}
	if len(sendSchema.Required) != 2 {
		t.Error("send_message schema does not require both conversation_id and text")
	}
	if len(sendTool.OutputSchema) == 0 {
		t.Error("send_message tool has no output schema")
	}

	answerTool := findServiceTool(t, svc, "answer_question")
	if !answerTool.Write {
		t.Error("answer_question is not declared as a write tool")
	}
	if answerTool.Effect != "" {
		t.Error("answer_question declares an effect")
	}
	var answerSchema struct {
		Type                 string                     `json:"type"`
		Properties           map[string]json.RawMessage `json:"properties"`
		Required             []string                   `json:"required"`
		AdditionalProperties *bool                      `json:"additionalProperties"`
	}
	if err := json.Unmarshal(answerTool.InputSchema, &answerSchema); err != nil {
		t.Fatal("answer_question input schema is not JSON")
	}
	if answerSchema.Type != "object" || answerSchema.AdditionalProperties == nil ||
		*answerSchema.AdditionalProperties {
		t.Fatal("answer_question input schema is not a closed object")
	}
	if len(answerSchema.Properties) != 3 {
		t.Fatalf("answer_question schema has %d properties, want only conversation_id, action_id and text",
			len(answerSchema.Properties))
	}
	for _, key := range []string{"conversation_id", "action_id", "text"} {
		if _, ok := answerSchema.Properties[key]; !ok {
			t.Errorf("answer_question schema is missing %q", key)
		}
	}
	if len(answerSchema.Required) != 3 {
		t.Error("answer_question schema does not require conversation_id, action_id and text")
	}
	if len(answerTool.OutputSchema) == 0 {
		t.Error("answer_question tool has no output schema")
	}

	newTool := findServiceTool(t, svc, "new_conversation")
	if !newTool.Write {
		t.Error("new_conversation is not declared as a write tool")
	}
	if newTool.Effect != "" {
		t.Error("new_conversation declares an effect")
	}
	var newSchema struct {
		Type                 string                     `json:"type"`
		Properties           map[string]json.RawMessage `json:"properties"`
		Required             []string                   `json:"required"`
		AdditionalProperties *bool                      `json:"additionalProperties"`
	}
	if err := json.Unmarshal(newTool.InputSchema, &newSchema); err != nil {
		t.Fatal("new_conversation input schema is not JSON")
	}
	if newSchema.Type != "object" || newSchema.AdditionalProperties == nil ||
		*newSchema.AdditionalProperties {
		t.Fatal("new_conversation input schema is not a closed object")
	}
	if len(newSchema.Properties) != 3 {
		t.Fatalf("new_conversation schema has %d properties, want only clinic_id, e_contact_type and text", len(newSchema.Properties))
	}
	for _, key := range []string{"clinic_id", "e_contact_type", "text"} {
		if _, ok := newSchema.Properties[key]; !ok {
			t.Errorf("new_conversation schema is missing %q", key)
		}
	}
	if len(newSchema.Required) != 3 {
		t.Error("new_conversation schema does not require clinic_id, e_contact_type and text")
	}
	if len(newTool.OutputSchema) == 0 {
		t.Error("new_conversation tool has no output schema")
	}

	eps := svc.Endpoints()
	if len(eps) != 9 {
		t.Fatalf("service declares %d endpoint(s), want the five reads plus the info, reopen, inquiry completion and fallback writes", len(eps))
	}
	for _, ep := range eps {
		switch ep.Name {
		case "timeline":
			if ep.Path != "/api/prm/patient/e-contacts/{id}/timeline" {
				t.Errorf("timeline endpoint path = %q, want the exact templated path", ep.Path)
			}
		case "info":
			if ep.Path != "/api/prm/patient/e-contacts/{id}/info" || !ep.StateChanging ||
				ep.AgentWriteTool != "send_message" || ep.AgentReadable {
				t.Error("info endpoint is not the exact send_message write route")
			}
		case "reopen":
			if ep.Path != "/api/prm/patient/e-contacts/{id}/reopen" || !ep.StateChanging ||
				ep.AgentWriteTool != "send_message" || ep.AgentReadable {
				t.Error("reopen endpoint is not the exact send_message write route")
			}
		case "inquiry-complete":
			if ep.Path != "/api/prm/patient/actions/{actionId}/inquiry/complete" || !ep.StateChanging ||
				ep.AgentWriteTool != "answer_question" || ep.AgentReadable {
				t.Error("inquiry-complete endpoint is not the exact answer_question write route")
			}
		case "fallback":
			if ep.Path != "/api/prm/patient/e-contacts/fallback" || !ep.StateChanging ||
				ep.AgentWriteTool != "new_conversation" || ep.AgentReadable {
				t.Error("fallback endpoint is not the exact new_conversation write route")
			}
		case "clinics":
			if ep.Path != "/api/prm/patient/clinics" {
				t.Errorf("clinics endpoint path = %q, want the exact member clinics path", ep.Path)
			}
		case "e-contact-types":
			if ep.Path != "/api/prm/patient/e-contact-types" {
				t.Errorf("e-contact-types endpoint path = %q, want the exact types path", ep.Path)
			}
		case "config", "e-contacts":
			if strings.Contains(ep.Path, "{") {
				t.Errorf("endpoint %q exposes a path argument", ep.Name)
			}
		default:
			t.Errorf("unexpected endpoint %q", ep.Name)
		}
		for _, forbidden := range []string{
			"/api/persons", "/api/prm/clinic", "/api/prm/misp",
			"/api/prm/patient/questionnaire", "/api/prm/patient/unknown",
		} {
			if strings.Contains(ep.Path, forbidden) {
				t.Errorf("endpoint %q exposes a forbidden or generic path", ep.Name)
			}
		}
		if strings.HasPrefix(ep.Path, "/api/prm/patient/actions") && ep.Name != "inquiry-complete" {
			t.Errorf("endpoint %q exposes a generic actions path", ep.Name)
		}
	}

	_, _, err := tara.CheckRequest(eps, true, tara.Request{
		Endpoint: "e-contacts",
		PathArgs: map[string]string{"path": "/api/persons"},
	})
	if err == nil || err.Error() != "bad_request: path arguments do not match" {
		t.Errorf("arbitrary path argument was not refused with the fixed message (code %q)", tara.CodeOf(err))
	}
	_, _, err = tara.CheckRequest(eps, true, tara.Request{
		Endpoint: "e-contacts",
		Query:    url.Values{"path": []string{"/api/persons"}},
	})
	if err == nil || err.Error() != "bad_request: query parameter not declared" {
		t.Errorf("undeclared path query was not refused with the fixed message (code %q)", tara.CodeOf(err))
	}
	_, _, err = tara.CheckRequest(eps, true, tara.Request{Endpoint: "resource"})
	if err == nil || err.Error() != "bad_request: undeclared endpoint" {
		t.Errorf("generic endpoint was not refused as undeclared (code %q)", tara.CodeOf(err))
	}
	_, _, err = tara.CheckRequest(eps, true, tara.Request{Endpoint: "e-contacts"})
	if err != nil {
		t.Errorf("declared e-contacts GET without query was refused: code %q", tara.CodeOf(err))
	}
	if ep, path, err := tara.CheckRequest(eps, true, tara.Request{Endpoint: "e-contacts"}); err == nil {
		if ep.Method != http.MethodGet || path != "/api/prm/patient/e-contacts" {
			t.Error("e-contacts did not resolve to the exact measured patient list path")
		}
	}
	if _, _, err := tara.CheckRequest(eps, true, tara.Request{Endpoint: "timeline"}); err == nil ||
		err.Error() != "bad_request: path arguments do not match" {
		t.Error("timeline without its verified id was not refused with the fixed path-argument message")
	}
	if _, _, err := tara.CheckRequest(eps, true, tara.Request{
		Endpoint: "timeline", PathArgs: map[string]string{"id": "../persons"},
	}); err == nil || err.Error() != "bad_request: path arguments do not match" {
		t.Error("timeline accepted a traversal path argument")
	}
	if _, _, err := tara.CheckRequest(eps, true, tara.Request{
		Endpoint: "timeline", PathArgs: map[string]string{"id": "5002"}, Query: url.Values{"url": []string{"x"}},
	}); err == nil || err.Error() != "bad_request: query parameter not declared" {
		t.Error("timeline accepted an undeclared query parameter")
	}
	if ep, path, err := tara.CheckRequest(eps, true, tara.Request{
		Endpoint: "timeline", PathArgs: map[string]string{"id": "5002"},
	}); err != nil {
		t.Errorf("declared timeline GET was refused: code %q", tara.CodeOf(err))
	} else if ep.Method != http.MethodGet || path != "/api/prm/patient/e-contacts/5002/timeline" {
		t.Error("timeline did not resolve to the exact measured timeline path")
	}
	if _, _, err := tara.CheckRequest(eps, true, tara.Request{
		Endpoint: "clinics", Query: url.Values{"personId": []string{"800002"}, "locale": []string{"et"}},
	}); err != nil {
		t.Errorf("declared clinics GET with its bound query was refused: code %q", tara.CodeOf(err))
	}
	if ep, path, err := tara.CheckRequest(eps, true, tara.Request{
		Endpoint: "clinics", Query: url.Values{"personId": []string{"800002"}, "locale": []string{"et"}},
	}); err != nil {
		t.Errorf("clinics GET was refused: code %q", tara.CodeOf(err))
	} else if ep.Method != http.MethodGet || path != "/api/prm/patient/clinics" {
		t.Error("clinics did not resolve to the exact member clinics path")
	}
	if _, _, err := tara.CheckRequest(eps, true, tara.Request{
		Endpoint: "clinics", Query: url.Values{"id": []string{"900001"}},
	}); err == nil || err.Error() != "bad_request: query parameter not declared" {
		t.Error("clinics accepted an undeclared query parameter")
	}
	if ep, path, err := tara.CheckRequest(eps, true, tara.Request{
		Endpoint: "e-contact-types", Query: url.Values{"locale": []string{"et"}},
	}); err != nil {
		t.Errorf("declared e-contact-types GET was refused: code %q", tara.CodeOf(err))
	} else if ep.Method != http.MethodGet || path != "/api/prm/patient/e-contact-types" {
		t.Error("e-contact-types did not resolve to the exact types path")
	}
	if _, _, err := tara.CheckRequest(eps, true, tara.Request{
		Endpoint: "e-contact-types", Query: url.Values{"personId": []string{"800002"}},
	}); err == nil || err.Error() != "bad_request: query parameter not declared" {
		t.Error("e-contact-types accepted an undeclared query parameter")
	}
	if _, _, err := tara.CheckRequest(eps, true, tara.Request{
		Endpoint: "info", PathArgs: map[string]string{"id": "5003"},
		Body: []byte(`{"infoText":"Synthetic text","infoFileIds":[]}`),
	}); err == nil || err.Error() != "bad_request: endpoint not available to tools" {
		t.Errorf("a read-mode client was allowed to call the info write (code %q)", tara.CodeOf(err))
	}
	if _, _, err := tara.CheckRequest(eps, true, tara.Request{
		Endpoint: "reopen", PathArgs: map[string]string{"id": "5001"},
		Body: []byte(`{"infoText":"Synthetic text","infoFileIds":[]}`),
	}); err == nil || err.Error() != "bad_request: endpoint not available to tools" {
		t.Errorf("a read-mode client was allowed to call the reopen write (code %q)", tara.CodeOf(err))
	}
	writeAuthority := tara.Authority{Agent: true, ToolName: "send_message", Write: true}
	if ep, path, err := tara.CheckAuthorized(eps, writeAuthority, tara.Request{
		Endpoint: "info", PathArgs: map[string]string{"id": "5003"},
		Body: []byte(`{"infoText":"Synthetic text","infoFileIds":[]}`),
	}); err != nil {
		t.Errorf("the named send_message authority was refused the info write (code %q)", tara.CodeOf(err))
	} else if ep.Method != http.MethodPost || path != "/api/prm/patient/e-contacts/5003/info" {
		t.Error("info write did not resolve to the exact measured route")
	}
	if _, _, err := tara.CheckAuthorized(eps, writeAuthority, tara.Request{
		Endpoint: "info", PathArgs: map[string]string{"id": "5003"},
		Body: []byte(`{"infoText":"Synthetic text","infoFileIds":[1]}`),
	}); err == nil || err.Error() != "bad_request: invalid request body" {
		t.Errorf("info path accepted an invalid body without the fixed refusal (code %q)", tara.CodeOf(err))
	}
	if _, _, err := tara.CheckAuthorized(eps, writeAuthority, tara.Request{
		Endpoint: "reopen", PathArgs: map[string]string{"id": "../persons"},
		Body: []byte(`{"infoText":"Synthetic text","infoFileIds":[]}`),
	}); err == nil || err.Error() != "bad_request: path arguments do not match" {
		t.Errorf("reopen accepted a traversal path argument (code %q)", tara.CodeOf(err))
	}
	answerAuthority := tara.Authority{Agent: true, ToolName: "answer_question", Write: true}
	if ep, path, err := tara.CheckAuthorized(eps, answerAuthority, tara.Request{
		Endpoint: "inquiry-complete", PathArgs: map[string]string{"actionId": "6004"},
		Body: []byte(`{"answer":"Synthetic text","answerFileIds":[]}`),
	}); err != nil {
		t.Errorf("the named answer_question authority was refused the completion write (code %q)", tara.CodeOf(err))
	} else if ep.Method != http.MethodPost || path != "/api/prm/patient/actions/6004/inquiry/complete" {
		t.Error("completion write did not resolve to the exact measured route")
	}
	if _, _, err := tara.CheckAuthorized(eps, answerAuthority, tara.Request{
		Endpoint: "inquiry-complete", PathArgs: map[string]string{"actionId": "6004"},
		Body: []byte(`{"answer":"Synthetic text","answerFileIds":[1]}`),
	}); err == nil || err.Error() != "bad_request: invalid request body" {
		t.Errorf("completion path accepted an invalid body without the fixed refusal (code %q)", tara.CodeOf(err))
	}
	if _, _, err := tara.CheckAuthorized(eps, answerAuthority, tara.Request{
		Endpoint: "inquiry-complete", PathArgs: map[string]string{"actionId": "../6004"},
		Body: []byte(`{"answer":"Synthetic text","answerFileIds":[]}`),
	}); err == nil || err.Error() != "bad_request: path arguments do not match" {
		t.Errorf("completion write accepted a traversal action id (code %q)", tara.CodeOf(err))
	}
	if _, _, err := tara.CheckAuthorized(eps, answerAuthority, tara.Request{
		Endpoint: "inquiry-complete", PathArgs: map[string]string{"actionId": "6004"},
		Body: []byte(`{"infoText":"Synthetic text","infoFileIds":[]}`),
	}); err == nil || err.Error() != "bad_request: invalid request body" {
		t.Errorf("completion path accepted an info body (code %q)", tara.CodeOf(err))
	}
	if _, _, err := tara.CheckAuthorized(eps, writeAuthority, tara.Request{
		Endpoint: "inquiry-complete", PathArgs: map[string]string{"actionId": "6004"},
		Body: []byte(`{"answer":"Synthetic text","answerFileIds":[]}`),
	}); err == nil || err.Error() != "bad_request: endpoint not available to tools" {
		t.Errorf("a send_message authority was allowed to call the completion write (code %q)", tara.CodeOf(err))
	}
	if _, _, err := tara.CheckAuthorized(eps, answerAuthority, tara.Request{
		Endpoint: "info", PathArgs: map[string]string{"id": "5003"},
		Body: []byte(`{"infoText":"Synthetic text","infoFileIds":[]}`),
	}); err == nil || err.Error() != "bad_request: endpoint not available to tools" {
		t.Errorf("an answer_question authority was allowed to call the info write (code %q)", tara.CodeOf(err))
	}
	fallbackBody := []byte(`{"eContactType":"OTHER_PROBLEM","patientPersonId":800002,"clinicId":7001,"text":"Synthetic text","fileIds":[],"aiQuestionnaireId":null,"sickLeaveType":null}`)
	newAuthority := tara.Authority{Agent: true, ToolName: "new_conversation", Write: true}
	if ep, path, err := tara.CheckAuthorized(eps, newAuthority, tara.Request{
		Endpoint: "fallback", Body: fallbackBody,
	}); err != nil {
		t.Errorf("the named new_conversation authority was refused the fallback write (code %q)", tara.CodeOf(err))
	} else if ep.Method != http.MethodPost || path != "/api/prm/patient/e-contacts/fallback" {
		t.Error("fallback write did not resolve to the exact measured route")
	}
	if _, _, err := tara.CheckAuthorized(eps, newAuthority, tara.Request{
		Endpoint: "fallback", Query: url.Values{"patientPersonId": []string{"800102"}}, Body: fallbackBody,
	}); err == nil || err.Error() != "bad_request: query parameter not declared" {
		t.Errorf("fallback write accepted an undeclared patient override query (code %q)", tara.CodeOf(err))
	}
	if _, _, err := tara.CheckAuthorized(eps, writeAuthority, tara.Request{
		Endpoint: "fallback", Body: fallbackBody,
	}); err == nil || err.Error() != "bad_request: endpoint not available to tools" {
		t.Errorf("a send_message authority was allowed to call the fallback write (code %q)", tara.CodeOf(err))
	}
	if _, _, err := tara.CheckAuthorized(eps, answerAuthority, tara.Request{
		Endpoint: "fallback", Body: fallbackBody,
	}); err == nil || err.Error() != "bad_request: endpoint not available to tools" {
		t.Errorf("an answer_question authority was allowed to call the fallback write (code %q)", tara.CodeOf(err))
	}
	if _, _, err := tara.CheckAuthorized(eps, newAuthority, tara.Request{
		Endpoint: "info", PathArgs: map[string]string{"id": "5003"},
		Body: []byte(`{"infoText":"Synthetic text","infoFileIds":[]}`),
	}); err == nil || err.Error() != "bad_request: endpoint not available to tools" {
		t.Errorf("a new_conversation authority was allowed to call the info write (code %q)", tara.CodeOf(err))
	}
}

// TestContactPageLimit checks that whole records are returned unchanged and
// an oversized page is refused as a whole instead of cutting a record.
func TestContactPageLimit(t *testing.T) {
	svc := newService(fakePortalOrigin)
	owner := ownerToolSubject()

	t.Run("whole records under the limit are kept intact", func(t *testing.T) {
		longName := strings.Repeat("Synthetic clinic name ", 80)
		body := contactsBody(t,
			syntheticContact(5001, 7001, longName, "2026-12-10T08:00:00Z", "PATIENT"),
			syntheticContact(5002, 7001, "Second Synthetic Clinic", "2026-12-11T09:00:00Z", nil),
		)
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(body),
		)
		got, err := callConversations(t, svc, c, owner, `{}`)
		if err != nil {
			t.Fatalf("normal page returned error code %q, want nil", tara.CodeOf(err))
		}
		var out conversationsView
		decodeJSONResult(t, got, &out)
		if len(out.Items) != 2 {
			t.Fatalf("normal page returned %d item(s), want 2", len(out.Items))
		}
		if out.Items[0].ID != "5002" || out.Items[1].ID != "5001" {
			t.Error("normal page order does not match newest-first")
		}
		if out.Items[1].ClinicName != longName {
			t.Error("a whole record's clinicName was cut or altered")
		}
		if out.Items[1].WaitingFor == nil || *out.Items[1].WaitingFor != "PATIENT" ||
			!out.Items[1].WaitsForPatient {
			t.Error("a whole record lost its waitingFor projection")
		}
		if out.Total != 2 {
			t.Error("normal page did not report total 2")
		}
	})

	t.Run("a page over the result limit is refused whole", func(t *testing.T) {
		huge := strings.Repeat("X", tara.ResultLimit)
		body := contactsBody(t, syntheticContact(5001, 7001, huge, "2026-12-10T08:00:00Z", nil))
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(body),
		)
		got, err := callConversations(t, svc, c, owner, `{}`)
		if err == nil {
			t.Fatal("conversations returned an oversized page instead of refusing it")
		}
		if tara.CodeOf(err) != tara.CodeUpstream || err.Error() != "upstream_failure: item too large" {
			t.Errorf("oversized item error code = %q, want the fixed item-too-large refusal", tara.CodeOf(err))
		}
		if got != nil {
			t.Error("oversized page returned a partial result next to the error")
		}
	})

	t.Run("combined page splits whole records with usable continuation", func(t *testing.T) {
		first := strings.Repeat("A", tara.ResultLimit/2)
		second := strings.Repeat("B", tara.ResultLimit/2)
		body := contactsBody(t,
			syntheticContact(5001, 7001, second, "2026-12-10T08:00:00Z", nil),
			syntheticContact(5002, 7001, first, "2026-12-11T09:00:00Z", nil),
		)
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(body),
		)
		got, err := callConversations(t, svc, c, owner, `{}`)
		if err != nil {
			t.Fatalf("combined page returned error code %q, want a fitting whole record", tara.CodeOf(err))
		}
		var out conversationsView
		decodeJSONResult(t, got, &out)
		if out.Total != 2 || len(out.Items) != 1 || out.Items[0].ID != "5002" {
			t.Fatal("combined page did not keep the newest whole record that fits")
		}
		if out.Items[0].ClinicName != first {
			t.Error("combined page cut the fitting whole record")
		}
		if out.Complete || out.NextPage == nil || *out.NextPage != 1 {
			t.Fatal("combined page did not name the usable next page 1")
		}

		nextClient := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(body),
		)
		got, err = callConversations(t, svc, nextClient, owner, `{"page":1,"size":20}`)
		if err != nil {
			t.Fatalf("continuation page returned error code %q, want nil", tara.CodeOf(err))
		}
		var next conversationsView
		decodeJSONResult(t, got, &next)
		if next.Total != 2 || len(next.Items) != 1 || next.Items[0].ID != "5001" {
			t.Fatal("next_page did not return the remaining whole record")
		}
		if next.Items[0].ClinicName != second {
			t.Error("continuation page cut the remaining whole record")
		}
		if !next.Complete || next.NextPage != nil {
			t.Error("continuation page was not marked complete")
		}
	})

	t.Run("a server page larger than requested size is malformed", func(t *testing.T) {
		body := contactsBody(t,
			syntheticContact(5001, 7001, "Synthetic Clinic One", "2026-12-10T08:00:00Z", nil),
			syntheticContact(5002, 7001, "Synthetic Clinic Two", "2026-12-11T08:00:00Z", nil),
		)
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(body),
		)
		got, err := callConversations(t, svc, c, owner, `{"size":1,"page":0}`)
		if err == nil {
			t.Fatal("conversations accepted more records than the requested page size")
		}
		if tara.CodeOf(err) != tara.CodeUpstream {
			t.Errorf("oversized server page code = %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
		}
		if got != nil {
			t.Error("oversized server page returned a partial result")
		}
	})
}

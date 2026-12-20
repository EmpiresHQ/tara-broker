package perearst24

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
)

type timelineFileView struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	MimeType   string  `json:"mimeType"`
	Pending    bool    `json:"pending"`
	ScanResult *string `json:"scanResult"`
}

type timelinePointView struct {
	Type      string             `json:"type"`
	Text      string             `json:"text"`
	Sender    string             `json:"sender"`
	CreatedAt string             `json:"createdAt"`
	Files     []timelineFileView `json:"files"`
}

type conversationView struct {
	ID                 string              `json:"id"`
	ClinicID           string              `json:"clinicId"`
	ClinicName         string              `json:"clinicName"`
	Status             string              `json:"status"`
	Type               string              `json:"type"`
	Flow               string              `json:"flow"`
	CreatedAt          string              `json:"createdAt"`
	WaitingFor         *string             `json:"waitingFor"`
	WaitsForPatient    bool                `json:"waits_for_patient"`
	ActionableActionID *string             `json:"actionable_action_id"`
	Items              []timelinePointView `json:"items"`
	Total              int                 `json:"total"`
	Offset             int                 `json:"offset"`
	Complete           bool                `json:"complete"`
	NextOffset         *int                `json:"next_offset"`
}

func callConversation(t *testing.T, svc *Service, c tara.Client, subject tara.Actor, args string) (any, error) {
	t.Helper()
	tool := findServiceTool(t, svc, "conversation")
	return tool.Handler(context.Background(), toolOp(c, subject), json.RawMessage(args))
}

// editedTimelineFixture decodes one named timeline fixture body, lets edit
// change it as a generic JSON object and encodes it back.
func editedTimelineFixture(t *testing.T, name string, edit func(map[string]any)) string {
	t.Helper()
	fixture := fakeTimelineFixture(t, name)
	dec := json.NewDecoder(strings.NewReader(fixture))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil || doc == nil {
		t.Fatal("timeline fixture is not a JSON object")
	}
	edit(doc)
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal("could not rebuild the synthetic timeline fixture")
	}
	return string(raw)
}

func timelineContactDoc(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	contact, ok := doc["eContact"].(map[string]any)
	if !ok {
		t.Fatal("timeline fixture has no eContact object")
	}
	return contact
}

func timelinePointsDoc(t *testing.T, doc map[string]any) []any {
	t.Helper()
	points, ok := doc["timelinePoints"].([]any)
	if !ok {
		t.Fatal("timeline fixture has no timelinePoints array")
	}
	return points
}

func requireTimelineRequests(t *testing.T, c *contactClient, conversationID string) {
	t.Helper()
	if len(c.requests) != 3 {
		t.Fatalf("conversation sent %d request(s), want config, membership list and timeline", len(c.requests))
	}
	if c.requests[0].Endpoint != configRoute {
		t.Error("conversation did not verify config first")
	}
	if c.requests[1].Endpoint != "e-contacts" {
		t.Error("conversation did not verify list membership before reading the timeline")
	}
	req := c.requests[2]
	if req.Endpoint != "timeline" {
		t.Errorf("timeline endpoint = %q, want timeline", req.Endpoint)
	}
	if len(req.PathArgs) != 1 || req.PathArgs["id"] != conversationID {
		t.Error("timeline path arguments are not exactly the verified conversation id")
	}
	if len(req.Query) != 0 || len(req.Body) != 0 {
		t.Error("timeline request carried a query or a body")
	}
	if got := req.Header.Get("Accept"); got != "application/json" {
		t.Errorf("timeline Accept = %q, want application/json", got)
	}
	if got := req.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("timeline Content-Type = %q, want application/json", got)
	}
	if got := req.Header.Get("Origin"); got != "" {
		t.Errorf("plugin set Origin itself, want the core to derive it")
	}
}

// TestTimelineOrder checks that the conversation tool keeps the point order,
// resolves the sender from actorName or creator, preserves the validated
// contact fields and returns whole-message pages with explicit continuation.
func TestTimelineOrder(t *testing.T) {
	svc := newService(fakePortalOrigin)
	owner := ownerToolSubject()

	t.Run("keeps order and projects whole messages", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(fakeTimelineFixture(t, "waiting_inquiry")),
		)
		got, err := callConversation(t, svc, c, owner, `{"conversation_id":"5002"}`)
		if err != nil {
			t.Fatalf("conversation returned error code %q, want nil", tara.CodeOf(err))
		}
		var out conversationView
		raw := decodeJSONResult(t, got, &out)
		if out.ID != "5002" || out.ClinicID != "7001" ||
			out.ClinicName != "Synthetic Family Clinic" || out.Status != "SUBMITTED" ||
			out.Type != "OTHER_PROBLEM" || out.Flow != "PATIENT_TO_CLINIC" ||
			out.CreatedAt != "2026-12-10T08:00:00Z" {
			t.Error("conversation did not preserve the validated contact fields")
		}
		if out.WaitingFor == nil || *out.WaitingFor != "PATIENT" || !out.WaitsForPatient {
			t.Error("conversation did not preserve waitingFor PATIENT and waits_for_patient")
		}
		if len(out.Items) != 2 {
			t.Fatalf("conversation returned %d message(s), want 2", len(out.Items))
		}
		first := out.Items[0]
		if first.Type != "PATIENT" || first.Text != "SYNTHETIC-PATIENT-TEXT-1" ||
			first.Sender != "Testi Omanik" || first.CreatedAt != "2026-12-10T08:00:00Z" {
			t.Error("first message is not the exact patient point in portal order")
		}
		if len(first.Files) != 1 {
			t.Fatalf("first message has %d file(s), want 1", len(first.Files))
		}
		file := first.Files[0]
		if file.ID != "8001" || file.Name != "synthetic-photo.jpg" ||
			file.MimeType != "image/jpeg" || file.Pending {
			t.Error("first file metadata was not projected exactly")
		}
		if file.ScanResult == nil || *file.ScanResult != "SYNTHETIC_SCAN" {
			t.Error("first file scanResult was not projected")
		}
		second := out.Items[1]
		if second.Type != "CLINIC" || second.Text != "SYNTHETIC-CLINIC-TEXT-1" ||
			second.Sender != "Doctor Synthetic" || second.CreatedAt != "2026-12-11T12:30:00Z" {
			t.Error("second message is not the exact clinic point in portal order")
		}
		if second.Files == nil || len(second.Files) != 0 {
			t.Error("second message files are not an empty array")
		}
		if !strings.Contains(raw, `"files":[]`) {
			t.Error("empty files list was not encoded as an empty JSON array")
		}
		if out.Total != 2 || out.Offset != 0 || !out.Complete || out.NextOffset != nil {
			t.Error("short timeline was not complete with total 2, offset 0 and no next_offset")
		}
		if out.ActionableActionID == nil || *out.ActionableActionID != "6004" {
			t.Error("verified awaiting inquiry action 6004 was not exposed as actionable")
		}
		requireTimelineRequests(t, c, "5002")
	})

	t.Run("keeps nonchronological portal order and actorName across page boundaries", func(t *testing.T) {
		body := editedTimelineFixture(t, "waiting_inquiry", func(doc map[string]any) {
			doc["timelinePoints"] = []any{
				map[string]any{
					"type":      "PATIENT",
					"text":      "SYNTHETIC-PORTAL-ORDER-1",
					"actorName": "Portal Sender One",
					"createdAt": "2026-12-11T12:30:00Z",
					"creator":   map[string]any{"firstName": "Creator", "surname": "One"},
					"files":     []any{},
				},
				map[string]any{
					"type":      "CLINIC",
					"text":      "SYNTHETIC-PORTAL-ORDER-2",
					"actorName": "Portal Sender Two",
					"createdAt": "2026-12-09T07:00:00Z",
					"creator":   map[string]any{"firstName": "Creator", "surname": "Two"},
					"files":     []any{},
				},
				map[string]any{
					"type":      "PATIENT",
					"text":      "SYNTHETIC-PORTAL-ORDER-3",
					"actorName": "Portal Sender Three",
					"createdAt": "2026-12-12T18:00:00Z",
					"creator":   map[string]any{"firstName": "Creator", "surname": "Three"},
					"files":     []any{},
				},
			}
		})
		firstClient := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(body),
		)
		got, err := callConversation(t, svc, firstClient, owner, `{"conversation_id":"5002","limit":2,"offset":0}`)
		if err != nil {
			t.Fatalf("first page returned error code %q, want nil", tara.CodeOf(err))
		}
		var first conversationView
		decodeJSONResult(t, got, &first)
		if first.Total != 3 || len(first.Items) != 2 || first.Complete ||
			first.NextOffset == nil || *first.NextOffset != 2 {
			t.Fatal("first page did not return two whole messages with next_offset 2")
		}
		if first.Items[0].Text != "SYNTHETIC-PORTAL-ORDER-1" || first.Items[0].Sender != "Portal Sender One" ||
			first.Items[1].Text != "SYNTHETIC-PORTAL-ORDER-2" || first.Items[1].Sender != "Portal Sender Two" {
			t.Error("first page reordered messages or ignored actorName for sender")
		}

		secondClient := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(body),
		)
		got, err = callConversation(t, svc, secondClient, owner, `{"conversation_id":"5002","limit":2,"offset":2}`)
		if err != nil {
			t.Fatalf("second page returned error code %q, want nil", tara.CodeOf(err))
		}
		var second conversationView
		decodeJSONResult(t, got, &second)
		if second.Total != 3 || len(second.Items) != 1 || !second.Complete || second.NextOffset != nil {
			t.Fatal("second page did not return the remaining whole message as complete")
		}
		if second.Items[0].Text != "SYNTHETIC-PORTAL-ORDER-3" ||
			second.Items[0].Sender != "Portal Sender Three" {
			t.Error("second page reordered the last message or ignored actorName for sender")
		}
	})

	t.Run("sender falls back to creator when actorName is absent or blank", func(t *testing.T) {
		body := editedTimelineFixture(t, "waiting_inquiry", func(doc map[string]any) {
			points := timelinePointsDoc(t, doc)
			first := points[0].(map[string]any)
			delete(first, "actorName")
			second := points[1].(map[string]any)
			second["actorName"] = "   "
		})
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(body),
		)
		got, err := callConversation(t, svc, c, owner, `{"conversation_id":"5002"}`)
		if err != nil {
			t.Fatalf("conversation returned error code %q, want nil", tara.CodeOf(err))
		}
		var out conversationView
		decodeJSONResult(t, got, &out)
		if len(out.Items) != 2 {
			t.Fatalf("conversation returned %d message(s), want 2", len(out.Items))
		}
		if out.Items[0].Sender != "Testi Omanik" {
			t.Error("missing actorName did not fall back to the creator name")
		}
		if out.Items[1].Sender != "Doctor Synthetic" {
			t.Error("blank actorName did not fall back to the creator name")
		}
	})

	t.Run("whole-message pages continue at next_offset", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(fakeTimelineFixture(t, "waiting_inquiry")),
		)
		got, err := callConversation(t, svc, c, owner, `{"conversation_id":"5002","limit":1,"offset":0}`)
		if err != nil {
			t.Fatalf("first page returned error code %q, want nil", tara.CodeOf(err))
		}
		var first conversationView
		decodeJSONResult(t, got, &first)
		if first.Total != 2 || len(first.Items) != 1 ||
			first.Items[0].Type != "PATIENT" || first.Items[0].Text != "SYNTHETIC-PATIENT-TEXT-1" {
			t.Fatal("first page did not return the first whole message")
		}
		if first.Offset != 0 || first.Complete || first.NextOffset == nil || *first.NextOffset != 1 {
			t.Error("first page did not name next_offset 1")
		}
		if first.ActionableActionID == nil || *first.ActionableActionID != "6004" {
			t.Error("first page lost the conversation actionable id")
		}

		nextClient := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(fakeTimelineFixture(t, "waiting_inquiry")),
		)
		got, err = callConversation(t, svc, nextClient, owner, `{"conversation_id":"5002","limit":1,"offset":1}`)
		if err != nil {
			t.Fatalf("second page returned error code %q, want nil", tara.CodeOf(err))
		}
		var second conversationView
		decodeJSONResult(t, got, &second)
		if second.Total != 2 || len(second.Items) != 1 ||
			second.Items[0].Type != "CLINIC" || second.Items[0].Text != "SYNTHETIC-CLINIC-TEXT-1" {
			t.Fatal("second page did not return the remaining whole message")
		}
		if second.Offset != 1 || !second.Complete || second.NextOffset != nil {
			t.Error("second page was not complete with no continuation")
		}
	})

	t.Run("offset at total is an empty complete page", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(fakeTimelineFixture(t, "waiting_inquiry")),
		)
		got, err := callConversation(t, svc, c, owner, `{"conversation_id":"5002","offset":2,"limit":10}`)
		if err != nil {
			t.Fatalf("empty tail returned error code %q, want nil", tara.CodeOf(err))
		}
		var out conversationView
		raw := decodeJSONResult(t, got, &out)
		if out.Total != 2 || out.Offset != 2 || len(out.Items) != 0 ||
			!out.Complete || out.NextOffset != nil {
			t.Error("offset at total was not an empty complete page")
		}
		if !strings.Contains(raw, `"items":[]`) {
			t.Error("empty message list was not encoded as an empty JSON array")
		}
	})

	t.Run("offset past total is refused", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(fakeTimelineFixture(t, "waiting_inquiry")),
		)
		got, err := callConversation(t, svc, c, owner, `{"conversation_id":"5002","offset":3,"limit":10}`)
		if err == nil {
			t.Fatal("conversation accepted an offset past the returned messages")
		}
		if tara.CodeOf(err) != tara.CodeBadRequest || err.Error() != "bad_request: offset out of range" {
			t.Errorf("offset past total = %q, want the fixed offset-out-of-range refusal", err.Error())
		}
		if got != nil {
			t.Error("offset past total returned a result")
		}
	})

	t.Run("an oversized whole message is refused safely", func(t *testing.T) {
		body := editedTimelineFixture(t, "waiting_inquiry", func(doc map[string]any) {
			points := timelinePointsDoc(t, doc)
			points[0].(map[string]any)["text"] = strings.Repeat("X", tara.ResultLimit)
		})
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(body),
		)
		got, err := callConversation(t, svc, c, owner, `{"conversation_id":"5002"}`)
		if err == nil {
			t.Fatal("conversation returned an oversized message instead of refusing it")
		}
		if tara.CodeOf(err) != tara.CodeUpstream || err.Error() != "upstream_failure: item too large" {
			t.Errorf("oversized message error = %q, want the fixed item-too-large refusal", err.Error())
		}
		if got != nil {
			t.Error("oversized message returned a partial result")
		}
	})
}

// TestFileURLAbsent checks that attachment URLs are never projected into the
// result and never requested.
func TestFileURLAbsent(t *testing.T) {
	svc := newService(fakePortalOrigin)
	owner := ownerToolSubject()
	c := scriptedResponses(t,
		parsedOK(fixtureConfig(t, "self")),
		parsedOK(fixtureContacts(t, "self_page")),
		parsedOK(fakeTimelineFixture(t, "waiting_inquiry")),
	)
	got, err := callConversation(t, svc, c, owner, `{"conversation_id":"5002"}`)
	if err != nil {
		t.Fatalf("conversation returned error code %q, want nil", tara.CodeOf(err))
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal("conversation result is not JSON")
	}
	if bytes.Contains(raw, []byte("synthetic-file-url-must-not-appear")) {
		t.Error("the result exposed the synthetic attachment URL")
	}
	if bytes.Contains(raw, []byte(`"url"`)) {
		t.Error("the result contains a url member")
	}

	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal("conversation result has the wrong shape")
	}
	items, ok := generic["items"].([]any)
	if !ok || len(items) != 2 {
		t.Fatal("conversation result has no two projected messages")
	}
	first, ok := items[0].(map[string]any)
	if !ok {
		t.Fatal("first projected message is not an object")
	}
	files, ok := first["files"].([]any)
	if !ok || len(files) != 1 {
		t.Fatal("first projected message has no single file object")
	}
	file, ok := files[0].(map[string]any)
	if !ok {
		t.Fatal("projected file is not an object")
	}
	keys := make([]string, 0, len(file))
	for key := range file {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	want := []string{"id", "mimeType", "name", "pending", "scanResult"}
	if strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Errorf("projected file keys differ from the exact five safe fields (got %d keys)", len(keys))
	}
	if file["id"] != "8001" {
		t.Error("projected file id is not the synthetic string id")
	}

	requireTimelineRequests(t, c, "5002")
	timelineReq := c.requests[2]
	for _, value := range timelineReq.PathArgs {
		if strings.Contains(value, "synthetic-file") || strings.Contains(value, "8001") {
			t.Error("the timeline request followed the attachment url or file id")
		}
	}
	for name, values := range timelineReq.Query {
		if strings.Contains(name, "file") || strings.Contains(name, "url") {
			t.Error("the timeline request carried an attachment query parameter")
		}
		for _, value := range values {
			if strings.Contains(value, "synthetic-file") {
				t.Error("the timeline request followed the attachment url")
			}
		}
	}
}

// TestActionBelongsToContact checks that the actionable id is projected only
// when the timeline's latestAction matches an awaiting clinic inquiry action
// of the same verified contact, and that an inconsistent eContact is refused.
func TestActionBelongsToContact(t *testing.T) {
	svc := newService(fakePortalOrigin)
	owner := ownerToolSubject()

	t.Run("same-contact awaiting inquiry is exposed", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(fakeTimelineFixture(t, "waiting_inquiry")),
		)
		got, err := callConversation(t, svc, c, owner, `{"conversation_id":"5002"}`)
		if err != nil {
			t.Fatalf("conversation returned error code %q, want nil", tara.CodeOf(err))
		}
		var out conversationView
		decodeJSONResult(t, got, &out)
		if out.ActionableActionID == nil || *out.ActionableActionID != "6004" {
			t.Error("verified awaiting inquiry 6004 was not exposed")
		}
	})

	t.Run("cross-thread latest action is not exposed", func(t *testing.T) {
		body := fakeTimelineFixture(t, "cross_contact_action")
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(body),
		)
		got, err := callConversation(t, svc, c, owner, `{"conversation_id":"5002"}`)
		if err != nil {
			t.Fatalf("conversation returned error code %q, want a readable timeline without the action", tara.CodeOf(err))
		}
		var out conversationView
		raw := decodeJSONResult(t, got, &out)
		if out.ActionableActionID != nil {
			t.Error("cross-thread action 6001 was exposed as actionable for contact 5002")
		}
		if strings.Contains(raw, "actionable_action_id") || strings.Contains(raw, `"6001"`) {
			t.Error("the result carries the cross-thread action id")
		}
		if out.Status != "SUBMITTED" || out.Type != "OTHER_PROBLEM" ||
			out.ClinicID != "7001" || out.ClinicName != "Synthetic Family Clinic" ||
			out.WaitingFor == nil || *out.WaitingFor != "PATIENT" {
			t.Error("cross-thread action lost the preserved contact fields")
		}
	})

	t.Run("stale latest action is not exposed", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(fakeTimelineFixture(t, "stale_action")),
		)
		got, err := callConversation(t, svc, c, owner, `{"conversation_id":"5002"}`)
		if err != nil {
			t.Fatalf("conversation returned error code %q, want nil", tara.CodeOf(err))
		}
		var out conversationView
		raw := decodeJSONResult(t, got, &out)
		if out.ActionableActionID != nil {
			t.Error("stale latest action 6006 was exposed as actionable")
		}
		if strings.Contains(raw, `"6006"`) {
			t.Error("the result carries the stale action id")
		}
	})

	t.Run("non-actionable latest action is not exposed", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(fakeTimelineFixture(t, "not_waiting")),
		)
		got, err := callConversation(t, svc, c, owner, `{"conversation_id":"5003"}`)
		if err != nil {
			t.Fatalf("conversation returned error code %q, want nil", tara.CodeOf(err))
		}
		var out conversationView
		raw := decodeJSONResult(t, got, &out)
		if out.ActionableActionID != nil {
			t.Error("an INFO action with no waiting patient was exposed as actionable")
		}
		if out.WaitingFor != nil || out.WaitsForPatient || out.Status != "SUBMITTED" ||
			out.Type != "OTHER_PROBLEM" || out.ClinicID != "7001" ||
			out.ClinicName != "Synthetic Family Clinic" || len(out.Items) != 1 {
			t.Error("not-waiting conversation did not preserve its contact fields or message")
		}
		if strings.Contains(raw, `"6005"`) {
			t.Error("the result carries the non-actionable action id")
		}
	})

	t.Run("inconsistent eContact against membership is refused", func(t *testing.T) {
		edits := map[string]func(map[string]any){
			"status":     func(c map[string]any) { c["status"] = "COMPLETED" },
			"type":       func(c map[string]any) { c["type"] = "REQUEST_LABS" },
			"clinicName": func(c map[string]any) { c["clinicName"] = "Other Synthetic Clinic" },
			"waitingFor": func(c map[string]any) { c["waitingFor"] = nil },
			"flow":       func(c map[string]any) { c["flow"] = "CLINIC_TO_PATIENT" },
			"createdAt":  func(c map[string]any) { c["createdAt"] = "2026-12-13T00:00:00Z" },
		}
		names := make([]string, 0, len(edits))
		for name := range edits {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			edit := edits[name]
			body := editedTimelineFixture(t, "waiting_inquiry", func(doc map[string]any) {
				edit(timelineContactDoc(t, doc))
			})
			c := scriptedResponses(t,
				parsedOK(fixtureConfig(t, "self")),
				parsedOK(fixtureContacts(t, "self_page")),
				parsedOK(body),
			)
			got, err := callConversation(t, svc, c, owner, `{"conversation_id":"5002"}`)
			if err == nil {
				t.Errorf("conversation accepted a timeline whose eContact %s disagrees with membership", name)
				continue
			}
			if tara.CodeOf(err) != tara.CodeUpstream || err.Error() != "upstream_failure: inconsistent answer" {
				t.Errorf("inconsistent eContact %s error = %q, want the fixed inconsistent-answer refusal", name, err.Error())
			}
			if got != nil {
				t.Errorf("inconsistent eContact %s returned a result", name)
			}
		}
	})
}

// TestForeignContactNoTimeline checks that unproved membership sends no
// timeline request, and that malformed conversation arguments are refused
// before any request.
func TestForeignContactNoTimeline(t *testing.T) {
	svc := newService(fakePortalOrigin)
	owner := ownerToolSubject()

	t.Run("id absent from the verified list sends no timeline request", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
		)
		got, err := callConversation(t, svc, c, owner, `{"conversation_id":"5999"}`)
		if err == nil {
			t.Fatal("conversation accepted a conversation id absent from the verified list")
		}
		if tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Errorf("foreign conversation error code = %q, want %q", tara.CodeOf(err), tara.CodeResourceDenied)
		}
		if got != nil {
			t.Error("foreign conversation returned a result")
		}
		if len(c.requests) != 2 {
			t.Fatalf("foreign conversation sent %d request(s), want config and membership list only", len(c.requests))
		}
		for _, req := range c.requests {
			if req.Endpoint == "timeline" {
				t.Error("foreign conversation issued a timeline request")
			}
		}
	})

	t.Run("a different config person sends no timeline request", func(t *testing.T) {
		c := scriptedResponses(t, parsedOK(fixtureConfig(t, "other_person")))
		got, err := callConversation(t, svc, c, owner, `{"conversation_id":"5002"}`)
		if err == nil {
			t.Fatal("conversation accepted a session whose config names another person")
		}
		if tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Errorf("other-person conversation error code = %q, want %q", tara.CodeOf(err), tara.CodeResourceDenied)
		}
		if got != nil {
			t.Error("other-person conversation returned a result")
		}
		if len(c.requests) != 1 || c.requests[0].Endpoint != configRoute {
			t.Fatal("other-person conversation did not stop after the config identity check")
		}
	})

	t.Run("blank, malformed or out-of-bounds arguments send no request", func(t *testing.T) {
		for _, args := range []string{
			`{}`,
			`{"conversation_id":""}`,
			`{"conversation_id":"   "}`,
			`{"conversation_id":"05002"}`,
			`{"conversation_id":"5002x"}`,
			`{"conversation_id":"0"}`,
			`{"conversation_id":"-1"}`,
			`{"conversation_id":5002}`,
			`{"conversation_id":null}`,
			`{"conversation_id":"5002","limit":0}`,
			`{"conversation_id":"5002","limit":26}`,
			`{"conversation_id":"5002","limit":-1}`,
			`{"conversation_id":"5002","offset":-1}`,
			`{"conversation_id":"5002","limit":"10"}`,
			`{"conversation_id":"5002","offset":"0"}`,
			`{"conversation_id":"5002","zz_unknown":1}`,
			`{"Conversation_Id":"5002"}`,
			`{"conversation_id":"5002","conversation_id":"5003"}`,
			`not json`,
		} {
			c := scriptedResponses(t)
			got, err := callConversation(t, svc, c, owner, args)
			if err == nil {
				t.Error("conversation accepted an invalid argument set")
				continue
			}
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Errorf("invalid argument error code = %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
			}
			if got != nil {
				t.Error("invalid arguments returned a result")
			}
			if len(c.requests) != 0 {
				t.Errorf("invalid arguments sent %d request(s), want none", len(c.requests))
			}
		}
	})
}

// TestConversationValidation checks malformed timeline answers are refused
// with fixed errors and never repeat portal content.
func TestConversationValidation(t *testing.T) {
	svc := newService(fakePortalOrigin)
	owner := ownerToolSubject()

	malformed := map[string]string{
		"not json": "not json",
		"empty":    `{}`,
		"missing eContact": editedTimelineFixture(t, "waiting_inquiry", func(doc map[string]any) {
			delete(doc, "eContact")
		}),
		"missing timelinePoints": editedTimelineFixture(t, "waiting_inquiry", func(doc map[string]any) {
			delete(doc, "timelinePoints")
		}),
		"null timelinePoints": editedTimelineFixture(t, "waiting_inquiry", func(doc map[string]any) {
			doc["timelinePoints"] = nil
		}),
		"missing latestAction": editedTimelineFixture(t, "waiting_inquiry", func(doc map[string]any) {
			delete(doc, "latestAction")
		}),
		"null latestAction": editedTimelineFixture(t, "waiting_inquiry", func(doc map[string]any) {
			doc["latestAction"] = nil
		}),
		"unknown point type": editedTimelineFixture(t, "waiting_inquiry", func(doc map[string]any) {
			timelinePointsDoc(t, doc)[0].(map[string]any)["type"] = "STAFF"
		}),
		"string file id": editedTimelineFixture(t, "waiting_inquiry", func(doc map[string]any) {
			point := timelinePointsDoc(t, doc)[0].(map[string]any)
			file := point["files"].([]any)[0].(map[string]any)
			file["id"] = "8001"
		}),
		"file url wrong type": editedTimelineFixture(t, "waiting_inquiry", func(doc map[string]any) {
			point := timelinePointsDoc(t, doc)[0].(map[string]any)
			file := point["files"].([]any)[0].(map[string]any)
			file["url"] = 17
		}),
		"missing canClose": editedTimelineFixture(t, "waiting_inquiry", func(doc map[string]any) {
			delete(timelineContactDoc(t, doc), "canClose")
		}),
		"bad waitingFor": editedTimelineFixture(t, "waiting_inquiry", func(doc map[string]any) {
			timelineContactDoc(t, doc)["waitingFor"] = "CLINIC"
		}),
		"duplicate top key": `{"eContact":null,"eContact":null,"timelinePoints":[],"latestAction":{"id":1}}`,
	}
	names := make([]string, 0, len(malformed))
	for name := range malformed {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		body := malformed[name]
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(body),
		)
		got, err := callConversation(t, svc, c, owner, `{"conversation_id":"5002"}`)
		if err == nil {
			t.Errorf("conversation accepted malformed timeline answer %q", name)
			continue
		}
		if tara.CodeOf(err) != tara.CodeUpstream {
			t.Errorf("malformed answer %q code = %q, want %q", name, tara.CodeOf(err), tara.CodeUpstream)
		}
		if got != nil {
			t.Errorf("malformed answer %q returned a result", name)
		}
		if strings.Contains(err.Error(), "SYNTHETIC") {
			t.Errorf("malformed answer %q repeats portal content", name)
		}
	}

	t.Run("timeline status failures follow the client status table", func(t *testing.T) {
		for _, status := range []int{401, 403} {
			c := scriptedResponses(t,
				parsedOK(fixtureConfig(t, "self")),
				parsedOK(fixtureContacts(t, "self_page")),
				&tara.Response{Status: status},
			)
			got, err := callConversation(t, svc, c, owner, `{"conversation_id":"5002"}`)
			if err == nil || !errors.Is(err, tara.ErrMaybeExpired) {
				t.Errorf("timeline %d did not become %v (code %q)", status, tara.ErrMaybeExpired, tara.CodeOf(err))
			}
			if got != nil {
				t.Errorf("timeline %d returned a result", status)
			}
		}
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			&tara.Response{Status: 500, Body: []byte("SYNTHETIC-PORTAL-TEXT-MARKER")},
		)
		got, err := callConversation(t, svc, c, owner, `{"conversation_id":"5002"}`)
		if err == nil || tara.CodeOf(err) != tara.CodeUpstream {
			t.Errorf("timeline 500 code = %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
		}
		if got != nil {
			t.Error("timeline 500 returned a result")
		}
		if err != nil && strings.Contains(err.Error(), "SYNTHETIC-PORTAL-TEXT-MARKER") {
			t.Error("timeline 500 error repeated the portal body")
		}
	})
}

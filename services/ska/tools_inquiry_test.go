package ska

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

func inquiryClient(t *testing.T, write bool) *taratest.FakeClient {
	t.Helper()
	svc := newTestService()
	requireDeclared(t, svc)
	return taratest.NewToolClient(svc, inquiryToolName, write)
}

func TestSendInquiryChoices(t *testing.T) {
	fc := inquiryClient(t, false)
	fc.On("message_subjects", 200, fakeSKAMessageSubjectsJSON)
	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, inquiryToolName, `{}`)
	if err != nil {
		t.Fatalf("choices returned an error with code %q", tara.CodeOf(err))
	}
	choices, ok := got.(service.Choices)
	if !ok {
		t.Fatalf("choices returned %T, want service.Choices", got)
	}
	result, ok := choices.Choices.(inquiryChoices)
	if !ok {
		t.Fatalf("choices payload is %T, want inquiryChoices", choices.Choices)
	}
	if len(result.Subjects) != 3 {
		t.Fatalf("choices has %d subject(s), want 3", len(result.Subjects))
	}
	if len(result.Domains) != 2 || result.Domains[0] != "FAMILY" || result.Domains[1] != "PENSION" {
		t.Errorf("choices domains = %v, want [FAMILY PENSION]", result.Domains)
	}
	if result.Subjects[0].ID != "SUBJ-1" || result.Subjects[0].Domain != "FAMILY" ||
		result.Subjects[0].Name.ET != "Peretoetus" || result.Subjects[0].Name.EN != "Family benefit" ||
		result.Subjects[0].Name.RU != "Семейное пособие" {
		t.Errorf("first subject choice does not match the fixture")
	}
	if result.Subjects[2].ID != "SUBJ-3" || result.Subjects[2].Domain != "FAMILY" {
		t.Errorf("third subject choice does not match the fixture")
	}
	text := taratest.JSONText(t, choices)
	requireNoText(t, "choices", text, "Dropped", "TOPSECRET", "https://example.invalid")
	if op.Action != "" {
		t.Errorf("choices set action %q, want empty", op.Action)
	}
	reqs := fc.Requests()
	if len(reqs) != 1 || reqs[0].Endpoint != "message_subjects" {
		t.Fatalf("choices made %d request(s), want one message_subjects GET", len(reqs))
	}
	requireSKARequest(t, "choices", reqs[0])
	taratest.RequireNoQuery(t, "choices", reqs[0])
}

func TestSendInquiryChoicesAllowMissingDescription(t *testing.T) {
	fc := inquiryClient(t, false)
	fc.On("message_subjects", 200, fakeSKAMessageSubjectsMixedJSON)
	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, inquiryToolName, `{}`)
	if err != nil {
		t.Fatalf("mixed choices returned an error with code %q", tara.CodeOf(err))
	}
	choices, ok := got.(service.Choices)
	if !ok {
		t.Fatalf("mixed choices returned %T, want service.Choices", got)
	}
	result, ok := choices.Choices.(inquiryChoices)
	if !ok {
		t.Fatalf("mixed choices payload is %T, want inquiryChoices", choices.Choices)
	}
	if len(result.Subjects) != 3 {
		t.Fatalf("mixed choices has %d subject(s), want 3", len(result.Subjects))
	}
	if result.Subjects[0].Description == nil || result.Subjects[0].Description.ET != "Küsimus peretoetuse kohta" ||
		result.Subjects[0].Description.EN != "Question about a family benefit" ||
		result.Subjects[0].Description.RU != "Вопрос о семейном пособии" {
		t.Error("subject with a description lost it")
	}
	if result.Subjects[1].Description != nil || result.Subjects[2].Description != nil {
		t.Error("subject without a description got one")
	}
	text := taratest.JSONText(t, result)
	var decoded struct {
		Subjects []map[string]any `json:"subjects"`
		Domains  []string         `json:"domains"`
	}
	if err := json.Unmarshal([]byte(text), &decoded); err != nil {
		t.Fatalf("mixed choices result is not valid JSON")
	}
	if _, ok := decoded.Subjects[0]["description"]; !ok {
		t.Error("subject with a description lost the description member")
	}
	for i := 1; i < len(decoded.Subjects); i++ {
		if _, ok := decoded.Subjects[i]["description"]; ok {
			t.Errorf("subject %d without a description has a description member", i)
		}
	}
	if len(decoded.Domains) != 2 || decoded.Domains[0] != "FAMILY" || decoded.Domains[1] != "PENSION" {
		t.Errorf("mixed choices domains = %v, want [FAMILY PENSION]", decoded.Domains)
	}
	requireNoText(t, "mixed choices", text, "Dropped", "TOPSECRET", "https://example.invalid")

	tool := taratest.ToolNamed(t, newTestService(), inquiryToolName)
	var schema map[string]any
	if err := json.Unmarshal(tool.OutputSchema, &schema); err != nil {
		t.Fatalf("send_inquiry output schema is not a JSON object")
	}
	var generic any
	if err := json.Unmarshal([]byte(text), &generic); err != nil {
		t.Fatalf("mixed choices result is not valid JSON")
	}
	requireValueFitsSchema(t, "send_inquiry", schema, generic)
}

func TestParseMessageSubjectsRejectsMalformedDescription(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{name: "description string", body: `[{"id":"S-1","domain":"D","name":{"et":"N","en":"N","ru":"N"},"description":"N"}]`},
		{name: "description null", body: `[{"id":"S-1","domain":"D","name":{"et":"N","en":"N","ru":"N"},"description":null}]`},
		{name: "description array", body: `[{"id":"S-1","domain":"D","name":{"et":"N","en":"N","ru":"N"},"description":[]}]`},
		{name: "description missing et", body: `[{"id":"S-1","domain":"D","name":{"et":"N","en":"N","ru":"N"},"description":{"en":"N","ru":"N"}}]`},
		{name: "description missing en", body: `[{"id":"S-1","domain":"D","name":{"et":"N","en":"N","ru":"N"},"description":{"et":"N","ru":"N"}}]`},
		{name: "description missing ru", body: `[{"id":"S-1","domain":"D","name":{"et":"N","en":"N","ru":"N"},"description":{"et":"N","en":"N"}}]`},
		{name: "description non-string", body: `[{"id":"S-1","domain":"D","name":{"et":"N","en":"N","ru":"N"},"description":{"et":1,"en":"N","ru":"N"}}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseMessageSubjects([]byte(tc.body))
			if got != nil || err == nil || err.Error() != "upstream_failure: unreadable answer" {
				t.Fatalf("malformed description returned result %v error %v, want unreadable answer", got, err)
			}
		})
	}
}

func TestSendInquiryPreviewSubjectWithoutDescription(t *testing.T) {
	fc := inquiryClient(t, false)
	fc.On("message_subjects", 200, fakeSKAMessageSubjectsMixedJSON)
	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, inquiryToolName,
		`{"text":"Synthetic inquiry text","subject_id":"SUBJ-5"}`)
	if err != nil {
		t.Fatalf("preview for a subject without a description returned an error with code %q", tara.CodeOf(err))
	}
	preview, ok := got.(service.Preview)
	if !ok {
		t.Fatalf("preview returned %T, want service.Preview", got)
	}
	pv, ok := preview.Preview.(sendInquiryPreview)
	if !ok {
		t.Fatalf("preview payload is %T, want sendInquiryPreview", preview.Preview)
	}
	if pv.Action != "new_inquiry" || pv.Domain != "PENSION" || pv.SubjectID != "SUBJ-5" ||
		pv.SubjectName != "Tulevane pension" || pv.Text != "Synthetic inquiry text" {
		t.Errorf("preview = %+v, want the subject fields and full text", pv)
	}
	if op.Action != actionInquiry {
		t.Errorf("preview action = %q, want %q", op.Action, actionInquiry)
	}
	if op.Prepared != "PENSION" {
		t.Errorf("preview prepared domain = %v, want PENSION", op.Prepared)
	}
	var state map[string]any
	if err := json.Unmarshal(preview.State, &state); err != nil {
		t.Fatalf("preview private state is not valid JSON")
	}
	chosen, ok := state["chosen"].(map[string]any)
	if !ok {
		t.Fatalf("preview private state names chosen %T, want an object", state["chosen"])
	}
	if _, has := chosen["description"]; has {
		t.Error("preview private state invented a description for the subject")
	}
	if chosen["id"] != "SUBJ-5" || chosen["domain"] != "PENSION" {
		t.Errorf("preview private state chosen = %v, want SUBJ-5 in PENSION", chosen)
	}
}

func TestSendInquiryPreviewNewForms(t *testing.T) {
	t.Run("selected subject with explicit domain", func(t *testing.T) {
		fc := inquiryClient(t, false)
		fc.On("message_subjects", 200, fakeSKAMessageSubjectsJSON)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, inquiryToolName,
			`{"text":"Synthetic inquiry text","subject_id":"SUBJ-1","domain":"FAMILY"}`)
		if err != nil {
			t.Fatalf("preview returned an error with code %q", tara.CodeOf(err))
		}
		p, ok := got.(service.Preview)
		if !ok {
			t.Fatalf("preview returned %T, want service.Preview", got)
		}
		pv, ok := p.Preview.(sendInquiryPreview)
		if !ok {
			t.Fatalf("preview payload is %T, want sendInquiryPreview", p.Preview)
		}
		if pv.Action != "new_inquiry" || pv.Domain != "FAMILY" ||
			pv.SubjectID != "SUBJ-1" || pv.SubjectName != "Peretoetus" ||
			pv.Subject != "" || pv.Text != "Synthetic inquiry text" {
			t.Errorf("preview = %+v, want the selected subject fields and full text", pv)
		}
		if len(p.State) == 0 {
			t.Fatal("preview has no private state")
		}
		if op.Action != actionInquiry {
			t.Errorf("preview action = %q, want %q", op.Action, actionInquiry)
		}
		reqs := fc.Requests()
		if len(reqs) != 1 || reqs[0].Endpoint != "message_subjects" {
			t.Fatalf("preview made %d request(s), want one message_subjects GET", len(reqs))
		}
		requireSKARequest(t, "new selected preview", reqs[0])
	})

	t.Run("selected subject derives its domain", func(t *testing.T) {
		fc := inquiryClient(t, false)
		fc.On("message_subjects", 200, fakeSKAMessageSubjectsJSON)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, inquiryToolName,
			`{"text":"Synthetic inquiry text","subject_id":"SUBJ-2"}`)
		if err != nil {
			t.Fatalf("preview without domain returned an error with code %q", tara.CodeOf(err))
		}
		pv := got.(service.Preview).Preview.(sendInquiryPreview)
		if pv.Domain != "PENSION" || pv.SubjectID != "SUBJ-2" || pv.SubjectName != "Pension" {
			t.Errorf("preview = %+v, want the subject's own PENSION domain", pv)
		}
	})

	t.Run("free subject", func(t *testing.T) {
		fc := inquiryClient(t, false)
		fc.On("message_subjects", 200, fakeSKAMessageSubjectsJSON)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, inquiryToolName,
			`{"text":"Synthetic inquiry text","subject":"Synthetic free subject","domain":"FAMILY"}`)
		if err != nil {
			t.Fatalf("free preview returned an error with code %q", tara.CodeOf(err))
		}
		pv := got.(service.Preview).Preview.(sendInquiryPreview)
		if pv.Action != "new_inquiry" || pv.Domain != "FAMILY" || pv.SubjectID != "" ||
			pv.Subject != "Synthetic free subject" || pv.Text != "Synthetic inquiry text" {
			t.Errorf("preview = %+v, want the free subject fields", pv)
		}
		if op.Action != actionInquiry {
			t.Errorf("preview action = %q, want %q", op.Action, actionInquiry)
		}
	})

	t.Run("wrong subject and domain pair refused", func(t *testing.T) {
		fc := inquiryClient(t, false)
		fc.On("message_subjects", 200, fakeSKAMessageSubjectsJSON)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, inquiryToolName,
			`{"text":"Synthetic inquiry text","subject_id":"SUBJ-1","domain":"PENSION"}`)
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("wrong pair returned result %v error %v, want bad_request", got, err)
		}
		if op.Action != "" {
			t.Errorf("refused preview set action %q, want empty", op.Action)
		}
		if len(fc.Requests()) != 1 || fc.Requests()[0].Endpoint != "message_subjects" {
			t.Errorf("wrong pair should only read message_subjects")
		}
	})
}

func TestSendInquiryPreviewFreeSubjectBoundaries(t *testing.T) {
	t.Run("100 characters accepted", func(t *testing.T) {
		fc := inquiryClient(t, false)
		fc.On("message_subjects", 200, fakeSKAMessageSubjectsJSON)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		subject := strings.Repeat("ä", maxFreeSubject)
		args, _ := json.Marshal(map[string]string{
			"text": "Synthetic inquiry text", "subject": subject, "domain": "FAMILY",
		})
		got, err := callTool(t, op, inquiryToolName, string(args))
		if err != nil {
			t.Fatalf("100-character subject returned an error with code %q", tara.CodeOf(err))
		}
		pv := got.(service.Preview).Preview.(sendInquiryPreview)
		if pv.Subject != subject {
			t.Errorf("preview shortened or changed the subject")
		}
	})
	t.Run("101 characters refused", func(t *testing.T) {
		fc := inquiryClient(t, false)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		subject := strings.Repeat("a", maxFreeSubject+1)
		args, _ := json.Marshal(map[string]string{
			"text": "Synthetic inquiry text", "subject": subject, "domain": "FAMILY",
		})
		got, err := callTool(t, op, inquiryToolName, string(args))
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("101-character subject was not refused with bad_request")
		}
		if len(fc.Requests()) != 0 {
			t.Errorf("overlong subject sent %d request(s), want 0", len(fc.Requests()))
		}
	})
	t.Run("unknown domain refused after choices read", func(t *testing.T) {
		fc := inquiryClient(t, false)
		fc.On("message_subjects", 200, fakeSKAMessageSubjectsJSON)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, inquiryToolName,
			`{"text":"Synthetic inquiry text","subject":"Synthetic free subject","domain":"OTHER"}`)
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("unknown domain was not refused with bad_request")
		}
		if len(fc.Requests()) != 1 || fc.Requests()[0].Endpoint != "message_subjects" {
			t.Errorf("unknown domain should only read message_subjects")
		}
	})
}

func TestSendInquiryPreviewReply(t *testing.T) {
	t.Run("first page", func(t *testing.T) {
		fc := inquiryClient(t, false)
		fc.On("inquiry_inbox", 200, fakeSKAInboxPageJSON(0, inboxPageSize))
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, inquiryToolName,
			`{"text":"Synthetic reply text","reply_to_id":"INQ-1"}`)
		if err != nil {
			t.Fatalf("reply preview returned an error with code %q", tara.CodeOf(err))
		}
		pv := got.(service.Preview).Preview.(sendInquiryPreview)
		if pv.Action != "reply" || pv.InquiryID != "INQ-1" ||
			pv.InquirySubject != "Synthetic inquiry one [link] Metadata: received" ||
			pv.ReceivedAt != "2026-02-01T10:00:00" || pv.Text != "Synthetic reply text" {
			t.Errorf("preview = %+v, want the reply fields with filtered subject", pv)
		}
		if op.Action != actionReply {
			t.Errorf("preview action = %q, want %q", op.Action, actionReply)
		}
		reqs := fc.Requests()
		if len(reqs) != 1 || reqs[0].Endpoint != "inquiry_inbox" {
			t.Fatalf("reply preview made %d request(s), want one inquiry_inbox GET", len(reqs))
		}
		if reqs[0].Query.Get("page") != "0" || reqs[0].Query.Get("size") != "25" {
			t.Errorf("reply preview query = %v, want page 0 size 25", reqs[0].Query)
		}
		requireSKARequest(t, "reply preview", reqs[0])
		text := taratest.JSONText(t, pv)
		requireNoText(t, "reply preview", text, "SYNTHETICINQUIRYBODY", "TOPSECRET", "https://example.invalid")
	})

	t.Run("later page", func(t *testing.T) {
		fc := inquiryClient(t, false)
		later := `{"unreadCount":1,"items":[` +
			`{"id":"INQ-LATER","subject":"Synthetic later subject","receivedAt":"2026-03-01T09:00:00",` +
			`"read":true,"body":"SYNTHETICINQUIRYBODY"}]}`
		fc.On("inquiry_inbox", 200, later)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		args := `{"text":"Synthetic reply text","reply_to_id":"INQ-LATER","page":1}`
		got, err := callTool(t, op, inquiryToolName, args)
		if err != nil {
			t.Fatalf("later-page reply preview returned an error with code %q", tara.CodeOf(err))
		}
		pv := got.(service.Preview).Preview.(sendInquiryPreview)
		if pv.InquiryID != "INQ-LATER" || pv.InquirySubject != "Synthetic later subject" ||
			pv.ReceivedAt != "2026-03-01T09:00:00" {
			t.Errorf("later-page preview = %+v", pv)
		}
		reqs := fc.Requests()
		if len(reqs) != 1 || reqs[0].Query.Get("page") != "1" || reqs[0].Query.Get("size") != "25" {
			t.Errorf("later-page preview did not request page 1 size 25")
		}
		text := taratest.JSONText(t, pv)
		requireNoText(t, "later reply preview", text, "SYNTHETICINQUIRYBODY")
	})

	t.Run("foreign id refused", func(t *testing.T) {
		fc := inquiryClient(t, false)
		fc.On("inquiry_inbox", 200, fakeSKAInboxPageJSON(0, inboxPageSize))
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, inquiryToolName,
			`{"text":"Synthetic reply text","reply_to_id":"INQ-FOREIGN"}`)
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("foreign id was not refused with bad_request")
		}
		if op.Action != "" {
			t.Errorf("refused reply preview set action %q", op.Action)
		}
	})
}

func TestSendInquiryRejectsMixedAndBadArguments(t *testing.T) {
	cases := []struct {
		name       string
		args       string
		wantLookup bool
	}{
		{name: "unknown argument", args: `{"zz_unknown":1}`},
		{name: "subject and reply", args: `{"text":"x","subject_id":"SUBJ-1","reply_to_id":"INQ-1"}`},
		{name: "selected and free subject", args: `{"text":"x","subject_id":"SUBJ-1","subject":"free","domain":"FAMILY"}`},
		{name: "reply with domain", args: `{"text":"x","reply_to_id":"INQ-1","domain":"FAMILY"}`},
		{name: "new with page", args: `{"text":"x","subject_id":"SUBJ-1","page":0}`},
		{name: "missing text", args: `{"subject_id":"SUBJ-1","domain":"FAMILY"}`},
		{name: "blank text", args: `{"text":" \t\n","subject_id":"SUBJ-1","domain":"FAMILY"}`},
		{name: "blank reply text", args: `{"text":"  ","reply_to_id":"INQ-1"}`},
		{name: "negative page", args: `{"text":"x","reply_to_id":"INQ-1","page":-1}`},
		{name: "empty subject id", args: `{"text":"x","subject_id":""}`},
		{name: "empty free subject", args: `{"text":"x","subject":"  ","domain":"FAMILY"}`},
		{name: "empty domain", args: `{"text":"x","subject":"free","domain":""}`},
		{name: "free subject without domain", args: `{"text":"x","subject":"free"}`},
		{name: "empty reply id", args: `{"text":"x","reply_to_id":""}`},
		{name: "wrong pair", args: `{"text":"x","subject_id":"SUBJ-1","domain":"PENSION"}`, wantLookup: true},
		{name: "unknown subject id", args: `{"text":"x","subject_id":"SUBJ-X","domain":"FAMILY"}`, wantLookup: true},
		{name: "unknown domain free", args: `{"text":"x","subject":"free","domain":"OTHER"}`, wantLookup: true},
		{name: "foreign reply id", args: `{"text":"x","reply_to_id":"INQ-999"}`, wantLookup: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := inquiryClient(t, false)
			fc.On("message_subjects", 200, fakeSKAMessageSubjectsJSON)
			fc.On("inquiry_inbox", 200, fakeSKAInboxPageJSON(0, inboxPageSize))
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, inquiryToolName, tc.args)
			if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("result %v error %v, want nil and bad_request", got, err)
			}
			if err.Error() != "bad_request: invalid arguments" {
				t.Errorf("error = %q, want fixed invalid arguments", err.Error())
			}
			if op.Action != "" {
				t.Errorf("refused arguments set action %q", op.Action)
			}
			reqs := fc.Requests()
			if tc.wantLookup {
				if len(reqs) != 1 {
					t.Fatalf("lookup refusal made %d request(s), want one GET", len(reqs))
				}
				if reqs[0].Endpoint != "message_subjects" && reqs[0].Endpoint != "inquiry_inbox" {
					t.Errorf("lookup refusal read endpoint %q", reqs[0].Endpoint)
				}
			} else if len(reqs) != 0 {
				t.Errorf("argument refusal made %d request(s), want 0", len(reqs))
			}
			for _, rec := range reqs {
				if rec.Endpoint == "inquiry_new" || rec.Endpoint == "inquiry_reply" {
					t.Errorf("argument refusal sent a write")
				}
			}
		})
	}
}

func TestSendInquiryDispatchBodiesAndWriteResults(t *testing.T) {
	t.Run("new selected with domain", func(t *testing.T) {
		fc := inquiryClient(t, true)
		fc.On("inquiry_new", 202, "")
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		tool := taratest.ToolNamed(t, newTestService(), inquiryToolName)
		got, err := tool.Dispatch(context.Background(), op,
			json.RawMessage(`{"text":"Synthetic inquiry text","subject_id":"SUBJ-1","domain":"FAMILY"}`))
		if err != nil {
			t.Fatalf("dispatch returned an error with code %q", tara.CodeOf(err))
		}
		result, ok := got.(service.WriteResult)
		if !ok || result.Status != "accepted" || result.State != nil {
			t.Fatalf("dispatch result = %#v, want accepted without state", got)
		}
		if op.Action != actionInquiry {
			t.Errorf("dispatch action = %q, want %q", op.Action, actionInquiry)
		}
		reqs := fc.Requests()
		if len(reqs) != 1 || reqs[0].Endpoint != "inquiry_new" {
			t.Fatalf("dispatch made %d request(s), want one inquiry_new POST", len(reqs))
		}
		want := `{"content":"Synthetic inquiry text","domain":"FAMILY","subjectId":"SUBJ-1","subject":null}`
		if string(reqs[0].Body) != want {
			t.Errorf("new selected body = %s, want %s", reqs[0].Body, want)
		}
		if reqs[0].Header.Get("Accept") != acceptJSON {
			t.Errorf("write Accept = %q, want application/json", reqs[0].Header.Get("Accept"))
		}
		if reqs[0].Header.Get("Content-Type") != "" {
			t.Errorf("plugin supplied Content-Type, want core-generated only")
		}
	})

	t.Run("new selected carries derived domain from check read", func(t *testing.T) {
		fc := inquiryClient(t, true)
		fc.On("message_subjects", 200, fakeSKAMessageSubjectsJSON)
		fc.On("inquiry_new", 202, "")
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		tool := taratest.ToolNamed(t, newTestService(), inquiryToolName)
		args := json.RawMessage(`{"text":"Synthetic inquiry text","subject_id":"SUBJ-2"}`)
		preview, err := tool.Handler(context.Background(), op, args)
		if err != nil {
			t.Fatalf("preview without domain returned an error with code %q", tara.CodeOf(err))
		}
		if got := op.Prepared; got != "PENSION" {
			t.Fatalf("preview prepared domain = %v, want PENSION", got)
		}
		if _, ok := preview.(service.Preview); !ok {
			t.Fatalf("preview returned %T, want service.Preview", preview)
		}
		got, err := tool.Dispatch(context.Background(), op, args)
		if err != nil {
			t.Fatalf("dispatch without domain returned an error with code %q", tara.CodeOf(err))
		}
		if result := got.(service.WriteResult); result.Status != "accepted" {
			t.Errorf("dispatch result status = %q, want accepted", result.Status)
		}
		reqs := fc.Requests()
		if len(reqs) != 2 || reqs[0].Endpoint != "message_subjects" || reqs[1].Endpoint != "inquiry_new" {
			t.Fatalf("preview and dispatch made %d request(s), want one read then one write", len(reqs))
		}
		want := `{"content":"Synthetic inquiry text","domain":"PENSION","subjectId":"SUBJ-2","subject":null}`
		if string(reqs[1].Body) != want {
			t.Errorf("new derived-domain body = %s, want %s", reqs[1].Body, want)
		}
	})

	t.Run("new selected without domain or prepared value refused", func(t *testing.T) {
		fc := inquiryClient(t, true)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		tool := taratest.ToolNamed(t, newTestService(), inquiryToolName)
		got, err := tool.Dispatch(context.Background(), op,
			json.RawMessage(`{"text":"Synthetic inquiry text","subject_id":"SUBJ-2"}`))
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("dispatch without prepared domain gave result %v error %v, want bad_request", got, err)
		}
		if len(fc.Requests()) != 0 {
			t.Errorf("dispatch without prepared domain sent %d request(s), want 0", len(fc.Requests()))
		}
	})

	t.Run("new free subject", func(t *testing.T) {
		fc := inquiryClient(t, true)
		fc.On("inquiry_new", 202, "")
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		tool := taratest.ToolNamed(t, newTestService(), inquiryToolName)
		got, err := tool.Dispatch(context.Background(), op,
			json.RawMessage(`{"text":"Synthetic inquiry text","subject":"Synthetic free subject","domain":"FAMILY"}`))
		if err != nil {
			t.Fatalf("dispatch returned an error with code %q", tara.CodeOf(err))
		}
		if result := got.(service.WriteResult); result.Status != "accepted" {
			t.Errorf("dispatch result status = %q, want accepted", result.Status)
		}
		reqs := fc.Requests()
		if len(reqs) != 1 || reqs[0].Endpoint != "inquiry_new" {
			t.Fatalf("dispatch made %d request(s), want one inquiry_new POST", len(reqs))
		}
		want := `{"content":"Synthetic inquiry text","domain":"FAMILY","subjectId":null,"subject":"Synthetic free subject"}`
		if string(reqs[0].Body) != want {
			t.Errorf("new free body = %s, want %s", reqs[0].Body, want)
		}
	})

	t.Run("reply", func(t *testing.T) {
		fc := inquiryClient(t, true)
		fc.On("inquiry_reply", 202, "")
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		tool := taratest.ToolNamed(t, newTestService(), inquiryToolName)
		got, err := tool.Dispatch(context.Background(), op,
			json.RawMessage(`{"text":"Synthetic reply text","reply_to_id":"INQ-1"}`))
		if err != nil {
			t.Fatalf("dispatch returned an error with code %q", tara.CodeOf(err))
		}
		if result := got.(service.WriteResult); result.Status != "accepted" {
			t.Errorf("dispatch result status = %q, want accepted", result.Status)
		}
		if op.Action != actionReply {
			t.Errorf("dispatch action = %q, want %q", op.Action, actionReply)
		}
		reqs := fc.Requests()
		if len(reqs) != 1 || reqs[0].Endpoint != "inquiry_reply" ||
			reqs[0].PathArgs["id"] != "INQ-1" || string(reqs[0].Body) != `{"content":"Synthetic reply text"}` {
			t.Fatalf("reply dispatch request is not the exact reply body and path")
		}
	})

	statusCases := []struct {
		name       string
		status     int
		body       string
		wantStatus string
		wantCode   tara.Code
		wantMaybe  bool
		wantErr    string
	}{
		{name: "204 empty", status: 204, wantStatus: "accepted"},
		{name: "200 non json", status: 200, body: "not json", wantStatus: "accepted"},
		{name: "201 invented fields", status: 201, body: `{"invented":"TOPSECRET"}`, wantStatus: "accepted"},
		{name: "401", status: 401, body: "TOPSECRET", wantMaybe: true},
		{name: "403", status: 403, body: "TOPSECRET", wantMaybe: true},
		{name: "400 refusal", status: 400, body: "TOPSECRET",
			wantCode: tara.CodeResourceDenied, wantErr: "resource_denied: the portal refused this request"},
		{name: "500 unclear", status: 500, body: "TOPSECRET",
			wantCode: tara.CodeDeliveryUnknown,
			wantErr:  "delivery_unknown: " + tara.PortalUnknownMessage},
	}
	for _, tc := range statusCases {
		t.Run(tc.name, func(t *testing.T) {
			fc := inquiryClient(t, true)
			fc.On("inquiry_new", tc.status, tc.body)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			tool := taratest.ToolNamed(t, newTestService(), inquiryToolName)
			got, err := tool.Dispatch(context.Background(), op,
				json.RawMessage(`{"text":"Synthetic inquiry text","subject_id":"SUBJ-1","domain":"FAMILY"}`))
			if tc.wantStatus != "" {
				if err != nil {
					t.Fatalf("dispatch returned an error with code %q", tara.CodeOf(err))
				}
				result := got.(service.WriteResult)
				if result.Status != tc.wantStatus || result.State != nil {
					t.Errorf("result = %#v, want status %q without state", result, tc.wantStatus)
				}
			} else {
				if got != nil || err == nil {
					t.Fatalf("dispatch returned result %v error %v, want error", got, err)
				}
				if tc.wantMaybe {
					if !errors.Is(err, tara.ErrMaybeExpired) {
						t.Errorf("error = %v, want tara.ErrMaybeExpired", err)
					}
				} else {
					if tara.CodeOf(err) != tc.wantCode {
						t.Errorf("error code = %q, want %q", tara.CodeOf(err), tc.wantCode)
					}
					if tc.wantErr != "" && err.Error() != tc.wantErr {
						t.Errorf("error = %q, want %q", err.Error(), tc.wantErr)
					}
				}
				if strings.Contains(err.Error(), testMarker) {
					t.Errorf("error repeats the portal marker")
				}
			}
			if len(fc.Requests()) != 1 {
				t.Errorf("dispatch made %d request(s), want exactly 1 without retry", len(fc.Requests()))
			}
		})
	}

	t.Run("transport lost maps to portal unknown without retry", func(t *testing.T) {
		fc := inquiryClient(t, true)
		fc.FailTransport("inquiry_new")
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		tool := taratest.ToolNamed(t, newTestService(), inquiryToolName)
		got, err := tool.Dispatch(context.Background(), op,
			json.RawMessage(`{"text":"Synthetic inquiry text","subject_id":"SUBJ-1","domain":"FAMILY"}`))
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeDeliveryUnknown ||
			err.Error() != "delivery_unknown: "+tara.PortalUnknownMessage {
			t.Fatalf("lost transport gave result %v error %v, want fixed portal delivery_unknown", got, err)
		}
		if len(fc.Requests()) != 1 {
			t.Errorf("lost transport made %d request(s), want exactly 1", len(fc.Requests()))
		}
	})
}

func inquiryTextForEncodedBody(t *testing.T, target int, escaping bool) string {
	t.Helper()
	subjectID := "SUBJ-1"
	base, err := json.Marshal(newInquiryBody{Domain: "FAMILY", SubjectID: &subjectID})
	if err != nil {
		t.Fatal("bad base body")
	}
	extra := target - len(base)
	if extra < 0 {
		t.Fatalf("target %d is smaller than the base body %d", target, len(base))
	}
	var text string
	if escaping {
		quotes := extra / 2
		text = strings.Repeat(`"`, quotes)
		if extra%2 == 1 {
			text += "a"
		}
	} else {
		text = strings.Repeat("a", extra)
	}
	body, err := json.Marshal(newInquiryBody{
		Content: text, Domain: "FAMILY", SubjectID: &subjectID, Subject: nil,
	})
	if err != nil {
		t.Fatal("bad test body")
	}
	if len(body) != target {
		t.Fatalf("constructed encoded body is %d bytes, want %d", len(body), target)
	}
	return text
}

func TestSendInquiryEncodedBodySizeAndFullText(t *testing.T) {
	t.Run("preview keeps the full text and description names both limits", func(t *testing.T) {
		fc := inquiryClient(t, false)
		fc.On("message_subjects", 200, fakeSKAMessageSubjectsJSON)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		text := strings.Repeat("x", 60000)
		args, _ := json.Marshal(map[string]string{
			"text": text, "subject_id": "SUBJ-1", "domain": "FAMILY",
		})
		got, err := callTool(t, op, inquiryToolName, string(args))
		if err != nil {
			t.Fatalf("large preview returned an error with code %q", tara.CodeOf(err))
		}
		pv := got.(service.Preview).Preview.(sendInquiryPreview)
		if pv.Text != text || len(pv.Text) != len(text) {
			t.Errorf("preview shortened the text: got %d bytes, want %d", len(pv.Text), len(text))
		}
		if !strings.Contains(sendInquiryDescription, "64 KiB") ||
			!strings.Contains(sendInquiryDescription, "broker") ||
			!strings.Contains(sendInquiryDescription, "never shortened") {
			t.Errorf("description does not name both broker limits and that text is never shortened")
		}
	})

	for _, tc := range []struct {
		name  string
		limit int
	}{
		{name: "exact 64 KiB accepted", limit: 64 << 10},
		{name: "64 KiB plus one byte refused", limit: (64 << 10) + 1},
	} {
		for _, escaping := range []bool{false, true} {
			t.Run(tc.name+"/escaping="+strconvBool(escaping), func(t *testing.T) {
				text := inquiryTextForEncodedBody(t, tc.limit, escaping)
				args, _ := json.Marshal(map[string]string{
					"text": text, "subject_id": "SUBJ-1", "domain": "FAMILY",
				})
				fc := inquiryClient(t, true)
				fc.On("inquiry_new", 202, "")
				op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
				tool := taratest.ToolNamed(t, newTestService(), inquiryToolName)
				got, err := tool.Dispatch(context.Background(), op, args)
				if tc.limit == 64<<10 {
					if err != nil {
						t.Fatalf("exact-limit body returned error code %q", tara.CodeOf(err))
					}
					result, ok := got.(service.WriteResult)
					if !ok || result.Status != "accepted" {
						t.Fatalf("exact-limit dispatch result = %#v, want accepted", got)
					}
					if len(fc.Requests()) != 1 {
						t.Fatalf("exact-limit dispatch made %d request(s), want 1", len(fc.Requests()))
					}
					if len(fc.Requests()[0].Body) != 64<<10 {
						t.Errorf("exact-limit body length = %d, want %d", len(fc.Requests()[0].Body), 64<<10)
					}
				} else {
					if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest ||
						err.Error() != "bad_request: request body too large" {
						t.Fatalf("oversized body gave result %v error %v, want fixed request body too large", got, err)
					}
					if len(fc.Requests()) != 0 || len(fc.Refused()) != 1 {
						t.Errorf("oversized body requests=%d refused=%d, want 0 and 1",
							len(fc.Requests()), len(fc.Refused()))
					}
				}
			})
		}
	}
}

func strconvBool(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

func TestInquiryBodyValidators(t *testing.T) {
	validNewSelected := `{"content":"Synthetic inquiry","domain":"FAMILY","subjectId":"SUBJ-1","subject":null}`
	validNewFree := `{"content":"Synthetic inquiry","domain":"FAMILY","subjectId":null,"subject":"Synthetic free subject"}`
	validReply := `{"content":"Synthetic reply"}`
	if err := validateNewInquiryBody([]byte(validNewSelected)); err != nil {
		t.Errorf("valid selected new body refused")
	}
	if err := validateNewInquiryBody([]byte(validNewFree)); err != nil {
		t.Errorf("valid free new body refused")
	}
	if err := validateReplyInquiryBody([]byte(validReply)); err != nil {
		t.Errorf("valid reply body refused")
	}
	newBad := []string{
		`{}`,
		`{"content":"x","domain":"FAMILY","subjectId":"SUBJ-1"}`,
		`{"content":"x","domain":"FAMILY","subjectId":"SUBJ-1","subject":null,"extra":"x"}`,
		`{"content":"x","content":"y","domain":"FAMILY","subjectId":"SUBJ-1","subject":null}`,
		`{"content":"x","domain":"FAMILY","subjectId":"SUBJ-1","subject":"free"}`,
		`{"content":"x","domain":"FAMILY","subjectId":null,"subject":null}`,
		`{"content":"   ","domain":"FAMILY","subjectId":"SUBJ-1","subject":null}`,
		`{"content":"x","domain":"","subjectId":"SUBJ-1","subject":null}`,
		`{"content":"x","domain":"FAMILY","subjectId":"","subject":null}`,
		`{"content":"x","domain":"FAMILY","subjectId":null,"subject":"` + strings.Repeat("a", 101) + `"}`,
		`not json`,
		validNewSelected + ` {}`,
		`{"content":null,"domain":"FAMILY","subjectId":"SUBJ-1","subject":null}`,
	}
	for _, body := range newBad {
		if err := validateNewInquiryBody([]byte(body)); err == nil {
			t.Errorf("validateNewInquiryBody accepted invalid body")
		}
	}
	replyBad := []string{
		`{}`,
		`{"content":""}`,
		`{"content":"   "}`,
		`{"content":null}`,
		`{"content":"x","extra":"y"}`,
		`{"content":"x","content":"y"}`,
		`not json`,
		validReply + ` []`,
	}
	for _, body := range replyBad {
		if err := validateReplyInquiryBody([]byte(body)); err == nil {
			t.Errorf("validateReplyInquiryBody accepted invalid body")
		}
	}
}

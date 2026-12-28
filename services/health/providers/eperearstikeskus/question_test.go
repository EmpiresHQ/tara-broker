package eperearstikeskus

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

type questionTestClient struct {
	t           testing.TB
	contextBody []byte
	classBody   []byte
	saveStatus  int
	saveBody    []byte
	saveErr     error
	requests    []tara.Request
}

func (c *questionTestClient) Do(ctx context.Context, req tara.Request) (*tara.Response, error) {
	c.requests = append(c.requests, req)
	switch req.Endpoint {
	case contextEndpoint:
		body := c.contextBody
		if body == nil {
			body = contextFixture(c.t, "self")
		}
		return &tara.Response{Status: http.StatusOK, Body: append([]byte(nil), body...)}, nil
	case classificatorsEndpoint:
		body := c.classBody
		if body == nil {
			body = fixtureBody(c.t, "fetch.json", "classificators_session_a")
		}
		return &tara.Response{Status: http.StatusOK, Body: append([]byte(nil), body...)}, nil
	case questionEndpoint:
		if c.saveErr != nil {
			return nil, c.saveErr
		}
		status := c.saveStatus
		if status == 0 {
			status = http.StatusOK
		}
		body := c.saveBody
		if body == nil {
			body = acceptedQuestionAnswer(c.t, 880001)
		}
		return &tara.Response{Status: status, Body: append([]byte(nil), body...)}, nil
	default:
		return nil, tara.Errf(tara.CodeUpstream, "unexpected endpoint")
	}
}

func acceptedQuestionAnswer(t testing.TB, id int64) []byte {
	t.Helper()
	return marshalJSON(t, map[string]any{
		"acknowledgment": map[string]any{
			"responseCode":             "ACC",
			"acknowledgmentDetailList": nil,
		},
		"items": []any{map[string]any{"id": id}},
	})
}

func callSendQuestion(t testing.TB, client tara.Client, args string) (any, error) {
	t.Helper()
	svc := newService("")
	tool, ok := service.FindTool(svc.Tools(), questionToolName)
	if !ok {
		t.Fatal("send_question tool is not registered")
	}
	owner := ownerActor()
	op := &tara.Op{Client: client, Subject: owner, Principal: owner}
	return tool.Handler(context.Background(), op, json.RawMessage(args))
}

func questionRequestsOf(requests []tara.Request, endpoint string) []tara.Request {
	var out []tara.Request
	for _, req := range requests {
		if req.Endpoint == endpoint {
			out = append(out, req)
		}
	}
	return out
}

func validQuestionArgs(gpID, registerID, subject, text string) string {
	return `{"gp_id":"` + gpID + `","register_id":"` + registerID +
		`","subject":` + mustJSONString(subject) + `,"text":` + mustJSONString(text) + `}`
}

func mustJSONString(value string) string {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func TestSendQuestionExact(t *testing.T) {
	t.Run("one exact SAVE with a fresh code id and a separate code table POST", func(t *testing.T) {
		client := &questionTestClient{t: t}
		args := validQuestionArgs("600001", "700001", "Synthetic subject", "Synthetic question text.")
		got, err := callSendQuestion(t, client, args)
		if err != nil {
			t.Fatalf("send_question returned an error: %v", err)
		}
		if delivery, ok := got.(service.Delivery); !ok ||
			delivery != (service.Delivery{Status: "sent", MessageID: "880001"}) {
			t.Fatalf("send_question result = %#v, want the accepted message id", got)
		}
		if len(client.requests) != 3 {
			t.Fatalf("send_question made %d request(s), want context, code table and one SAVE", len(client.requests))
		}
		if client.requests[0].Endpoint != contextEndpoint ||
			client.requests[1].Endpoint != classificatorsEndpoint ||
			client.requests[2].Endpoint != questionEndpoint {
			t.Fatal("request order is not context, code table, SAVE")
		}
		if got := questionRequestsOf(client.requests, classificatorsEndpoint); len(got) != 1 {
			t.Fatalf("code table POST count = %d, want 1", len(got))
		} else if string(got[0].Body) != `["MESSAGE_TYPE","MESSAGE_DIRECTION","MESSAGE_STATUS"]` {
			t.Fatalf("code table body = %s, want the three requested systems", got[0].Body)
		}
		saves := questionRequestsOf(client.requests, questionEndpoint)
		if len(saves) != 1 {
			t.Fatalf("SAVE POST count = %d, want exactly 1 separate from the code table POST", len(saves))
		}
		want := map[string]any{
			"mode": "SAVE",
			"items": []any{map[string]any{
				"type": "message", "typeCodeId": float64(101),
				"subject": "Synthetic subject", "content": "Synthetic question text.",
				"attachmentList": []any{},
			}},
		}
		if got := requestJSONMap(t, saves[0].Body); !reflect.DeepEqual(got, want) {
			t.Fatalf("SAVE body = %v, want exact new-question shape %v", got, want)
		}
		text := string(saves[0].Body)
		for _, forbidden := range []string{
			"masterMessageId", "sentToPersonId", "registerId", "personWardId",
			"crossCommunicationStatus", "orderedServiceId", "sentByPersonId",
		} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("SAVE body carried forbidden routing field %q", forbidden)
			}
		}
		if err := validateQuestionBody(saves[0].Body); err != nil {
			t.Fatalf("built SAVE body was refused by its validator: %v", err)
		}

		client.classBody = fixtureBody(t, "fetch.json", "classificators_session_b")
		got, err = callSendQuestion(t, client, args)
		if err != nil {
			t.Fatalf("second send_question returned an error: %v", err)
		}
		if delivery, ok := got.(service.Delivery); !ok || delivery.MessageID != "880001" {
			t.Fatalf("second send_question result = %#v, want the accepted message id", got)
		}
		saves = questionRequestsOf(client.requests, questionEndpoint)
		if len(saves) != 2 {
			t.Fatalf("total SAVE POST count = %d, want one per call", len(saves))
		}
		var second map[string]any
		if err := json.Unmarshal(saves[1].Body, &second); err != nil {
			t.Fatal("second SAVE body is not JSON")
		}
		item := second["items"].([]any)[0].(map[string]any)
		if item["typeCodeId"] != float64(301) {
			t.Fatalf("second SAVE typeCodeId = %v, want the fresh session id 301", item["typeCodeId"])
		}
	})

	t.Run("guard failures dispatch zero SAVE requests", func(t *testing.T) {
		cases := []struct {
			name   string
			args   string
			client *questionTestClient
			want   error
		}{
			{
				name:   "stale GP id",
				args:   validQuestionArgs("600002", "700001", "Synthetic subject", "Synthetic question."),
				client: &questionTestClient{t: t},
				want:   errDoctorChanged,
			},
			{
				name:   "stale register id",
				args:   validQuestionArgs("600001", "700002", "Synthetic subject", "Synthetic question."),
				client: &questionTestClient{t: t},
				want:   errDoctorChanged,
			},
			{
				name:   "missing GP id",
				args:   `{"register_id":"700001","subject":"Synthetic subject","text":"Synthetic question."}`,
				client: &questionTestClient{t: t},
			},
			{
				name:   "noncanonical GP id",
				args:   validQuestionArgs("0600001", "700001", "Synthetic subject", "Synthetic question."),
				client: &questionTestClient{t: t},
			},
			{
				name:   "blank subject",
				args:   validQuestionArgs("600001", "700001", "  \t", "Synthetic question."),
				client: &questionTestClient{t: t},
			},
			{
				name:   "subject over 256 bytes",
				args:   validQuestionArgs("600001", "700001", strings.Repeat("a", 257), "Synthetic question."),
				client: &questionTestClient{t: t},
			},
			{
				name:   "blank text",
				args:   validQuestionArgs("600001", "700001", "Synthetic subject", "   \n"),
				client: &questionTestClient{t: t},
			},
			{
				name:   "unknown routing argument",
				args:   `{"gp_id":"600001","register_id":"700001","subject":"Synthetic subject","text":"Synthetic question.","sentToPersonId":"500101"}`,
				client: &questionTestClient{t: t},
			},
			{
				name:   "lone high surrogate in subject",
				args:   `{"gp_id":"600001","register_id":"700001","subject":"\ud800","text":"Synthetic question."}`,
				client: &questionTestClient{t: t},
			},
			{
				name:   "lone low surrogate in subject",
				args:   `{"gp_id":"600001","register_id":"700001","subject":"\udc00","text":"Synthetic question."}`,
				client: &questionTestClient{t: t},
			},
			{
				name:   "reversed surrogates in subject",
				args:   `{"gp_id":"600001","register_id":"700001","subject":"\udc00\ud800","text":"Synthetic question."}`,
				client: &questionTestClient{t: t},
			},
			{
				name:   "lone high surrogate in text",
				args:   `{"gp_id":"600001","register_id":"700001","subject":"Synthetic subject","text":"\ud800"}`,
				client: &questionTestClient{t: t},
			},
			{
				name:   "lone low surrogate in text",
				args:   `{"gp_id":"600001","register_id":"700001","subject":"Synthetic subject","text":"\udc00"}`,
				client: &questionTestClient{t: t},
			},
			{
				name:   "reversed surrogates in text",
				args:   `{"gp_id":"600001","register_id":"700001","subject":"Synthetic subject","text":"\udc00\ud800"}`,
				client: &questionTestClient{t: t},
			},
			{
				name:   "terms not accepted",
				args:   validQuestionArgs("600001", "700001", "Synthetic subject", "Synthetic question."),
				client: &questionTestClient{t: t, contextBody: contextFixture(t, "terms_missing")},
			},
			{
				name: "missing doctor in fresh context",
				args: validQuestionArgs("600001", "700001", "Synthetic subject", "Synthetic question."),
				client: &questionTestClient{t: t, contextBody: contextBodyWith(t, func(top map[string]json.RawMessage) {
					top["gp"] = json.RawMessage("null")
				})},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, err := callSendQuestion(t, tc.client, tc.args)
				if err == nil {
					t.Fatalf("%s: send_question accepted the call", tc.name)
				}
				if got != nil {
					t.Fatalf("%s: send_question returned a result", tc.name)
				}
				if tc.want != nil && !errors.Is(err, tc.want) {
					t.Fatalf("%s: error = %v, want %v", tc.name, err, tc.want)
				}
				if strings.Contains(tc.name, "surrogate") {
					if tara.CodeOf(err) != tara.CodeBadRequest {
						t.Fatalf("%s: error code = %q, want bad_request", tc.name, tara.CodeOf(err))
					}
					if len(tc.client.requests) != 0 {
						t.Fatalf("%s: made %d portal request(s), want zero", tc.name, len(tc.client.requests))
					}
				}
				if saves := questionRequestsOf(tc.client.requests, questionEndpoint); len(saves) != 0 {
					t.Fatalf("%s: dispatched %d SAVE request(s), want zero", tc.name, len(saves))
				}
			})
		}
	})

	t.Run("a lost or malformed acknowledgment dispatches exactly one SAVE", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			client *questionTestClient
		}{
			{
				name:   "lost response",
				client: &questionTestClient{t: t, saveErr: tara.Errf(tara.CodeTimeout, "request timed out")},
			},
			{
				name:   "malformed answer",
				client: &questionTestClient{t: t, saveBody: []byte(`{"` + malformedMarker + `":`)},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				args := validQuestionArgs("600001", "700001", "Synthetic subject", "Synthetic question.")
				got, err := callSendQuestion(t, tc.client, args)
				if err == nil {
					t.Fatalf("%s: send_question treated an unknown result as sent", tc.name)
				}
				if got != nil {
					t.Fatalf("%s: send_question returned a result", tc.name)
				}
				if tara.CodeOf(err) != tara.CodeDeliveryUnknown ||
					err.Error() != "delivery_unknown: delivery unknown, check the conversation before sending again" {
					t.Fatalf("%s: error = %v, want the fixed delivery_unknown answer", tc.name, err)
				}
				if strings.Contains(err.Error(), malformedMarker) {
					t.Fatalf("%s: error repeated portal text", tc.name)
				}
				if saves := questionRequestsOf(tc.client.requests, questionEndpoint); len(saves) != 1 {
					t.Fatalf("%s: SAVE POST count = %d, want exactly 1 without replay", tc.name, len(saves))
				}
			})
		}
	})

	t.Run("validator refuses overrides and extra keys", func(t *testing.T) {
		body, err := buildQuestionBody(101, "Synthetic subject", "Synthetic question.")
		if err != nil {
			t.Fatalf("building the valid body returned an error: %v", err)
		}
		var doc map[string]any
		if err := json.Unmarshal(body, &doc); err != nil {
			t.Fatal("valid SAVE body is not JSON")
		}
		item := doc["items"].([]any)[0].(map[string]any)
		for _, key := range []string{"masterMessageId", "sentToPersonId", "registerId", "personWardId", "extra"} {
			mutatedItem := cloneJSONMap(t, item)
			mutatedItem[key] = "Synthetic override"
			mutated := map[string]any{"mode": "SAVE", "items": []any{mutatedItem}}
			if err := validateQuestionBody(marshalJSON(t, mutated)); !errors.Is(err, errInvalidQuestionBody) {
				t.Errorf("extra key %s was accepted: %v", key, err)
			}
		}
		for _, key := range []string{"type", "typeCodeId", "subject", "content", "attachmentList"} {
			mutatedItem := cloneJSONMap(t, item)
			delete(mutatedItem, key)
			mutated := map[string]any{"mode": "SAVE", "items": []any{mutatedItem}}
			if err := validateQuestionBody(marshalJSON(t, mutated)); !errors.Is(err, errInvalidQuestionBody) {
				t.Errorf("missing key %s was accepted: %v", key, err)
			}
		}
		for _, body := range []string{
			`{"mode":"SAVE","items":[{"type":"message","typeCodeId":101,"subject":"\ud800","content":"Synthetic question.","attachmentList":[]}]}`,
			`{"mode":"SAVE","items":[{"type":"message","typeCodeId":101,"subject":"Synthetic subject","content":"\udc00","attachmentList":[]}]}`,
		} {
			if err := validateQuestionBody([]byte(body)); !errors.Is(err, errInvalidQuestionBody) {
				t.Errorf("surrogate escape body was accepted: %v", err)
			}
		}
	})
}

func TestChangedDoctorNoSend(t *testing.T) {
	mutateRegister := func(t *testing.T, id string) []byte {
		t.Helper()
		return contextBodyWith(t, func(top map[string]json.RawMessage) {
			var register map[string]json.RawMessage
			if err := json.Unmarshal(top["register"], &register); err != nil {
				t.Fatal("register fixture is malformed")
			}
			register["id"] = json.RawMessage(id)
			top["register"] = marshalJSON(t, register)
		})
	}
	mutateGP := func(t *testing.T, id string) []byte {
		t.Helper()
		return contextBodyWith(t, func(top map[string]json.RawMessage) {
			var gp map[string]json.RawMessage
			if err := json.Unmarshal(top["gp"], &gp); err != nil {
				t.Fatal("gp fixture is malformed")
			}
			gp["id"] = json.RawMessage(id)
			top["gp"] = marshalJSON(t, gp)
		})
	}
	for _, tc := range []struct {
		name   string
		client *questionTestClient
	}{
		{"changed GP id", &questionTestClient{t: t, contextBody: mutateGP(t, "600002")}},
		{"changed register id", &questionTestClient{t: t, contextBody: mutateRegister(t, "700002")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := validQuestionArgs("600001", "700001", "Synthetic subject", "Synthetic question.")
			got, err := callSendQuestion(t, tc.client, args)
			if !errors.Is(err, errDoctorChanged) {
				t.Fatalf("error = %v, want the fixed changed-doctor refusal", err)
			}
			if got != nil {
				t.Fatal("stale doctor arguments returned a result")
			}
			if saves := questionRequestsOf(tc.client.requests, questionEndpoint); len(saves) != 0 {
				t.Fatalf("dispatched %d SAVE request(s), want zero", len(saves))
			}
			if len(tc.client.requests) != 1 || tc.client.requests[0].Endpoint != contextEndpoint {
				t.Fatal("stale doctor guard did not stop after the fresh context read")
			}
		})
	}
}

func TestQuestionAck(t *testing.T) {
	const subjectMarker = "SYNTHETIC-SUBJECT-MARKER-7f3a"
	const textMarker = "SYNTHETIC-TEXT-MARKER-7f3a"
	args := validQuestionArgs("600001", "700001", subjectMarker, textMarker)

	cases := []struct {
		name     string
		status   int
		body     []byte
		err      error
		wantCode tara.Code
		wantErr  error
		wantID   string
	}{
		{
			name:   "accepted with id",
			body:   acceptedQuestionAnswer(t, 880001),
			wantID: "880001",
		},
		{
			name:     "ACC missing id",
			body:     []byte(`{"acknowledgment":{"responseCode":"ACC","acknowledgmentDetailList":null},"items":[{}]}`),
			wantCode: tara.CodeDeliveryUnknown,
		},
		{
			name:     "ACC empty items",
			body:     []byte(`{"acknowledgment":{"responseCode":"ACC","acknowledgmentDetailList":null},"items":[]}`),
			wantCode: tara.CodeDeliveryUnknown,
		},
		{
			name:     "ACC two ids",
			body:     []byte(`{"acknowledgment":{"responseCode":"ACC","acknowledgmentDetailList":null},"items":[{"id":880001},{"id":880002}]}`),
			wantCode: tara.CodeDeliveryUnknown,
		},
		{
			name:     "ACC string id",
			body:     []byte(`{"acknowledgment":{"responseCode":"ACC","acknowledgmentDetailList":null},"items":[{"id":"880001"}]}`),
			wantCode: tara.CodeDeliveryUnknown,
		},
		{
			name:     "ACC zero id",
			body:     []byte(`{"acknowledgment":{"responseCode":"ACC","acknowledgmentDetailList":null},"items":[{"id":0}]}`),
			wantCode: tara.CodeDeliveryUnknown,
		},
		{
			name:     "ACC missing acknowledgment",
			body:     []byte(`{"items":[{"id":880001}]}`),
			wantCode: tara.CodeDeliveryUnknown,
		},
		{
			name:     "REJ is a fixed refusal",
			body:     []byte(`{"acknowledgment":{"responseCode":"REJ","acknowledgmentDetailList":[{"message":"` + textMarker + `","messageCode":"REJ_CODE","personalCode":null,"responseCode":"REJ"}]},"items":[]}`),
			wantCode: tara.CodeResourceDenied,
			wantErr:  errPortalRefused,
		},
		{
			name:     "ERR is a fixed upstream error",
			body:     []byte(`{"acknowledgment":{"responseCode":"ERR","acknowledgmentDetailList":[{"message":"` + subjectMarker + `","messageCode":"ERR_CODE","personalCode":null,"responseCode":"ERR"}]},"items":[]}`),
			wantCode: tara.CodeUpstream,
			wantErr:  errPortalError,
		},
		{
			name:     "malformed JSON is unknown",
			body:     []byte(`{"` + textMarker + `":`),
			wantCode: tara.CodeDeliveryUnknown,
		},
		{
			name:     "server error after dispatch is unknown",
			status:   http.StatusInternalServerError,
			body:     []byte(`{"message":"` + textMarker + `"}`),
			wantCode: tara.CodeDeliveryUnknown,
		},
		{
			name:     "lost response is unknown",
			err:      tara.Errf(tara.CodeTimeout, "request timed out"),
			wantCode: tara.CodeDeliveryUnknown,
		},
		{
			name:     "forbidden response is unauthenticated",
			status:   http.StatusForbidden,
			body:     []byte(`<html>` + textMarker + `</html>`),
			wantErr:  tara.ErrMaybeExpired,
			wantCode: tara.CodeUpstream,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := &questionTestClient{
				t:          t,
				saveStatus: tc.status,
				saveBody:   tc.body,
				saveErr:    tc.err,
			}
			got, err := callSendQuestion(t, client, args)
			if saves := questionRequestsOf(client.requests, questionEndpoint); len(saves) != 1 {
				t.Fatalf("SAVE POST count = %d, want exactly 1 without replay", len(saves))
			}
			if tc.wantID != "" {
				if err != nil {
					t.Fatalf("accepted answer returned error: %v", err)
				}
				delivery, ok := got.(service.Delivery)
				if !ok || delivery.Status != "sent" || delivery.MessageID != tc.wantID {
					t.Fatalf("result = %#v, want sent delivery with id %s", got, tc.wantID)
				}
				raw, _ := json.Marshal(got)
				if strings.Contains(string(raw), subjectMarker) || strings.Contains(string(raw), textMarker) {
					t.Fatal("send_question result repeated the subject or text")
				}
				return
			}
			if err == nil {
				t.Fatalf("%s: send_question accepted an invalid answer", tc.name)
			}
			if got != nil {
				t.Fatalf("%s: send_question returned a result on error", tc.name)
			}
			if tara.CodeOf(err) != tc.wantCode {
				t.Fatalf("%s: error code = %q, want %q", tc.name, tara.CodeOf(err), tc.wantCode)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("%s: error = %v, want %v", tc.name, err, tc.wantErr)
			}
			if tc.wantCode == tara.CodeDeliveryUnknown &&
				err.Error() != "delivery_unknown: delivery unknown, check the conversation before sending again" {
				t.Fatalf("%s: error = %v, want the fixed delivery_unknown answer", tc.name, err)
			}
			text := err.Error()
			for _, marker := range []string{subjectMarker, textMarker, malformedMarker} {
				if strings.Contains(text, marker) {
					t.Fatalf("%s: error repeated a marker", tc.name)
				}
			}
		})
	}
}

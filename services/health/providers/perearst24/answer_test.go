package perearst24

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// answerClient answers the three preliminary reads of answer_question and
// delegates the single inquiry completion request to write. It never sends a
// network request.
func answerClient(t *testing.T, contactsJSON, timelineJSON string, write func(tara.Request) (*tara.Response, error)) *contactClient {
	t.Helper()
	return &contactClient{next: func(req tara.Request) (*tara.Response, error) {
		switch req.Endpoint {
		case configRoute:
			return parsedOK(fixtureConfig(t, "self")), nil
		case "e-contacts":
			return parsedOK(contactsJSON), nil
		case "timeline":
			return parsedOK(timelineJSON), nil
		case answerEndpoint:
			return write(req)
		default:
			return nil, errors.New("unexpected request")
		}
	}}
}

func callAnswerQuestion(t *testing.T, svc *Service, c tara.Client, args string) (any, error) {
	t.Helper()
	return svc.handleAnswerQuestion(context.Background(), toolOp(c, ownerToolSubject()), json.RawMessage(args))
}

func requireAnswerDelivery(t *testing.T, what string, got any, err error, wantConversation, wantAction string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s returned error code %q, want nil", what, tara.CodeOf(err))
	}
	delivery, ok := got.(service.Delivery)
	if !ok {
		t.Fatalf("%s returned %T, want service.Delivery", what, got)
	}
	if delivery.Status != "sent" {
		t.Errorf("%s status = %q, want sent", what, delivery.Status)
	}
	if delivery.ConversationID != wantConversation {
		t.Errorf("%s conversation_id = %q, want %q", what, delivery.ConversationID, wantConversation)
	}
	if delivery.ActionID != wantAction {
		t.Errorf("%s action_id = %q, want %q", what, delivery.ActionID, wantAction)
	}
	if delivery.Operation != answerEndpoint {
		t.Errorf("%s operation = %q, want %q", what, delivery.Operation, answerEndpoint)
	}
	if delivery.MessageID != "" || delivery.Completion != "" {
		t.Errorf("%s filled a receipt field that this operation does not return", what)
	}
}

// editedContactsFixture decodes the self contacts fixture, lets edit change
// the eContacts array as generic JSON values and encodes it back.
func editedContactsFixture(t *testing.T, edit func(entries []any)) string {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(fixtureContacts(t, "self_page")))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil || doc == nil {
		t.Fatal("contacts fixture is not a JSON object")
	}
	entries, ok := doc["eContacts"].([]any)
	if !ok {
		t.Fatal("contacts fixture has no eContacts array")
	}
	edit(entries)
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal("could not rebuild the synthetic contacts fixture")
	}
	return string(raw)
}

// contactsEntryByID returns one synthetic eContact object of a contacts page.
func contactsEntryByID(t *testing.T, entries []any, id string) map[string]any {
	t.Helper()
	for _, entry := range entries {
		doc, ok := entry.(map[string]any)
		if !ok {
			t.Fatal("synthetic eContact is not an object")
		}
		if fmt.Sprint(doc["id"]) == id {
			return doc
		}
	}
	t.Fatalf("contacts page has no contact %s", id)
	return nil
}

// contactActionByID returns one synthetic action object of a contact entry.
func contactActionByID(t *testing.T, contact map[string]any, id string) map[string]any {
	t.Helper()
	actions, ok := contact["actions"].([]any)
	if !ok {
		t.Fatal("synthetic eContact has no actions array")
	}
	for _, action := range actions {
		doc, ok := action.(map[string]any)
		if !ok {
			t.Fatal("synthetic action is not an object")
		}
		if fmt.Sprint(doc["id"]) == id {
			return doc
		}
	}
	t.Fatalf("contact has no action %s", id)
	return nil
}

func countAnswerWrites(c *contactClient) int {
	n := 0
	for _, req := range c.requests {
		switch req.Endpoint {
		case answerEndpoint, "info", "reopen":
			n++
		}
	}
	return n
}

// TestAnswerLatest checks that answer_question verifies the member contact,
// the awaiting state and the current clinic inquiry, then posts exactly once
// to the inquiry completion route with the exact body and returns only the
// safe outcome and ids. Invalid arguments are refused before any request.
func TestAnswerLatest(t *testing.T) {
	svc := newService(fakePortalOrigin)

	t.Run("answers the current awaiting inquiry once with the exact body", func(t *testing.T) {
		text := "  Synthetic answer marker-4b7d  "
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(fakeTimelineFixture(t, "waiting_inquiry")),
			&tara.Response{Status: http.StatusOK, Body: []byte(`{}`)},
		)
		got, err := callAnswerQuestion(t, svc, c,
			`{"conversation_id":"5002","action_id":"6004","text":"`+text+`"}`)
		requireAnswerDelivery(t, "answer_question", got, err, "5002", "6004")

		if len(c.requests) != 4 {
			t.Fatalf("answer_question sent %d request(s), want config, list, timeline and one completion write", len(c.requests))
		}
		wantEndpoints := []string{configRoute, "e-contacts", "timeline", answerEndpoint}
		for i, want := range wantEndpoints {
			if c.requests[i].Endpoint != want {
				t.Errorf("request %d endpoint = %q, want %q", i, c.requests[i].Endpoint, want)
			}
		}
		timelineReq := c.requests[2]
		if len(timelineReq.PathArgs) != 1 || timelineReq.PathArgs["id"] != "5002" {
			t.Error("timeline request did not carry the verified conversation id")
		}
		write := c.requests[3]
		if len(write.PathArgs) != 1 || write.PathArgs["actionId"] != "6004" {
			t.Error("completion write did not carry the verified action id as its path argument")
		}
		if len(write.Query) != 0 {
			t.Error("completion write carried a query")
		}
		wantBody := `{"answer":"  Synthetic answer marker-4b7d  ","answerFileIds":[]}`
		if string(write.Body) != wantBody {
			t.Errorf("completion write body = %q, want the exact answer and empty answerFileIds body", string(write.Body))
		}
		if got := write.Header.Get("Accept"); got != acceptJSON {
			t.Errorf("completion write Accept = %q, want %q", got, acceptJSON)
		}
		if got := write.Header.Get("Content-Type"); got != contentTypeJSON {
			t.Errorf("completion write Content-Type = %q, want %q", got, contentTypeJSON)
		}
		if got := write.Header.Get("Origin"); got != "" {
			t.Errorf("plugin set Origin itself, want the core to derive it")
		}
		if countEndpoint(c.requests, "info") != 0 || countEndpoint(c.requests, "reopen") != 0 {
			t.Error("answer_question fell through to a send_message write route")
		}
	})

	t.Run("invalid arguments are refused before any request", func(t *testing.T) {
		oversize := strings.Repeat("x", maxExplicitTextBytes+1)
		cases := []struct {
			name string
			args json.RawMessage
		}{
			{"missing text", json.RawMessage(`{"conversation_id":"5002","action_id":"6004"}`)},
			{"missing action id", json.RawMessage(`{"conversation_id":"5002","text":"Synthetic text"}`)},
			{"missing conversation id", json.RawMessage(`{"action_id":"6004","text":"Synthetic text"}`)},
			{"blank text", json.RawMessage(`{"conversation_id":"5002","action_id":"6004","text":""}`)},
			{"whitespace-only text", json.RawMessage(`{"conversation_id":"5002","action_id":"6004","text":" \n\t "}`)},
			{"over 8 KiB text", json.RawMessage(`{"conversation_id":"5002","action_id":"6004","text":"` + oversize + `"}`)},
			{"invalid UTF-8 text", json.RawMessage("{\"conversation_id\":\"5002\",\"action_id\":\"6004\",\"text\":\"bad\xff\"}")},
			{"null text", json.RawMessage(`{"conversation_id":"5002","action_id":"6004","text":null}`)},
			{"null action id", json.RawMessage(`{"conversation_id":"5002","action_id":null,"text":"Synthetic text"}`)},
			{"numeric action id", json.RawMessage(`{"conversation_id":"5002","action_id":6004,"text":"Synthetic text"}`)},
			{"blank action id", json.RawMessage(`{"conversation_id":"5002","action_id":"","text":"Synthetic text"}`)},
			{"leading zero action id", json.RawMessage(`{"conversation_id":"5002","action_id":"06004","text":"Synthetic text"}`)},
			{"non-numeric action id", json.RawMessage(`{"conversation_id":"5002","action_id":"6004x","text":"Synthetic text"}`)},
			{"traversal action id", json.RawMessage(`{"conversation_id":"5002","action_id":"../6004","text":"Synthetic text"}`)},
			{"duplicate action id", json.RawMessage(`{"conversation_id":"5002","action_id":"6004","action_id":"6004","text":"Synthetic text"}`)},
			{"malformed conversation id", json.RawMessage(`{"conversation_id":"5002x","action_id":"6004","text":"Synthetic text"}`)},
			{"unknown key", json.RawMessage(`{"conversation_id":"5002","action_id":"6004","text":"Synthetic text","extra":1}`)},
			{"patient override key", json.RawMessage(`{"conversation_id":"5002","action_id":"6004","text":"Synthetic text","patientPersonId":"800102"}`)},
		}
		for _, tc := range cases {
			c := scriptedResponses(t)
			got, err := callAnswerQuestion(t, svc, c, string(tc.args))
			if err == nil {
				t.Errorf("%s: answer_question accepted the argument", tc.name)
				continue
			}
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Errorf("%s: error code = %q, want %q", tc.name, tara.CodeOf(err), tara.CodeBadRequest)
			}
			if got != nil {
				t.Errorf("%s: refusal returned a result", tc.name)
			}
			if len(c.requests) != 0 {
				t.Errorf("%s: refusal sent %d request(s), want none", tc.name, len(c.requests))
			}
		}
	})
}

// TestStaleActionNoSend checks that answer_question refuses every stale,
// foreign, non-inquiry or non-awaiting correlation before any completion POST.
func TestStaleActionNoSend(t *testing.T) {
	svc := newService(fakePortalOrigin)

	requireNoWrite := func(t *testing.T, c *contactClient, wantRequests int) {
		t.Helper()
		if len(c.requests) != wantRequests {
			t.Fatalf("sent %d request(s), want %d with no completion write", len(c.requests), wantRequests)
		}
		if countAnswerWrites(c) != 0 {
			t.Error("a refused answer dispatched a write request")
		}
	}

	cases := []struct {
		name           string
		contacts       func(t *testing.T) string
		timeline       func(t *testing.T) string
		args           string
		wantCode       tara.Code
		wantMsg        string
		wantCount      int
		wantNoTimeline bool
	}{
		{
			name:      "newer action",
			contacts:  func(t *testing.T) string { return fixtureContacts(t, "self_page") },
			timeline:  func(t *testing.T) string { return fakeTimelineFixture(t, "stale_action") },
			args:      `{"conversation_id":"5002","action_id":"6004","text":"Synthetic text"}`,
			wantCode:  tara.CodeBadRequest,
			wantMsg:   "bad_request: the question is no longer current",
			wantCount: 3,
		},
		{
			name:      "action of a different contact",
			contacts:  func(t *testing.T) string { return fixtureContacts(t, "self_page") },
			timeline:  func(t *testing.T) string { return fakeTimelineFixture(t, "cross_contact_action") },
			args:      `{"conversation_id":"5002","action_id":"6001","text":"Synthetic text"}`,
			wantCode:  tara.CodeUpstream,
			wantMsg:   "upstream_failure: inconsistent answer",
			wantCount: 3,
		},
		{
			name: "latest action is not an inquiry",
			contacts: func(t *testing.T) string {
				return editedContactsFixture(t, func(entries []any) {
					contact := contactsEntryByID(t, entries, "5002")
					action := contactActionByID(t, contact, "6004")
					action["type"] = "INFO"
				})
			},
			timeline:  func(t *testing.T) string { return fakeTimelineFixture(t, "waiting_inquiry") },
			args:      `{"conversation_id":"5002","action_id":"6004","text":"Synthetic text"}`,
			wantCode:  tara.CodeUpstream,
			wantMsg:   "upstream_failure: inconsistent answer",
			wantCount: 3,
		},
		{
			name: "inquiry written by the patient not the clinic",
			contacts: func(t *testing.T) string {
				return editedContactsFixture(t, func(entries []any) {
					contact := contactsEntryByID(t, entries, "5002")
					action := contactActionByID(t, contact, "6004")
					action["party"] = "PATIENT"
				})
			},
			timeline:  func(t *testing.T) string { return fakeTimelineFixture(t, "waiting_inquiry") },
			args:      `{"conversation_id":"5002","action_id":"6004","text":"Synthetic text"}`,
			wantCode:  tara.CodeUpstream,
			wantMsg:   "upstream_failure: inconsistent answer",
			wantCount: 3,
		},
		{
			name: "completed contact still reporting a waiting patient",
			contacts: func(t *testing.T) string {
				return editedContactsFixture(t, func(entries []any) {
					contact := contactsEntryByID(t, entries, "5002")
					contact["status"] = "COMPLETED"
				})
			},
			timeline:       func(t *testing.T) string { return fakeTimelineFixture(t, "waiting_inquiry") },
			args:           `{"conversation_id":"5002","action_id":"6004","text":"Synthetic text"}`,
			wantCode:       tara.CodeUpstream,
			wantMsg:        "upstream_failure: inconsistent answer",
			wantCount:      2,
			wantNoTimeline: true,
		},
		{
			name: "action id shared with another member contact",
			contacts: func(t *testing.T) string {
				return editedContactsFixture(t, func(entries []any) {
					other := contactsEntryByID(t, entries, "5003")
					action := contactActionByID(t, other, "6005")
					action["id"] = 6004
				})
			},
			timeline:  func(t *testing.T) string { return fakeTimelineFixture(t, "waiting_inquiry") },
			args:      `{"conversation_id":"5002","action_id":"6004","text":"Synthetic text"}`,
			wantCode:  tara.CodeUpstream,
			wantMsg:   "upstream_failure: inconsistent answer",
			wantCount: 3,
		},
		{
			name: "contact is not waiting for the patient",
			contacts: func(t *testing.T) string {
				return editedContactsFixture(t, func(entries []any) {
					contact := contactsEntryByID(t, entries, "5002")
					contact["waitingFor"] = nil
				})
			},
			timeline:       func(t *testing.T) string { return fakeTimelineFixture(t, "waiting_inquiry") },
			args:           `{"conversation_id":"5002","action_id":"6004","text":"Synthetic text"}`,
			wantCode:       tara.CodeBadRequest,
			wantMsg:        "bad_request: no question awaits the patient",
			wantCount:      2,
			wantNoTimeline: true,
		},
		{
			name:           "conversation is not a verified member contact",
			contacts:       func(t *testing.T) string { return fixtureContacts(t, "self_page") },
			timeline:       func(t *testing.T) string { return fakeTimelineFixture(t, "waiting_inquiry") },
			args:           `{"conversation_id":"5999","action_id":"6004","text":"Synthetic text"}`,
			wantCode:       tara.CodeResourceDenied,
			wantMsg:        "resource_denied: not found",
			wantCount:      2,
			wantNoTimeline: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := answerClient(t, tc.contacts(t), tc.timeline(t), func(tara.Request) (*tara.Response, error) {
				t.Error("a refused answer dispatched the completion request")
				return nil, errors.New("unexpected write")
			})
			got, err := callAnswerQuestion(t, svc, c, tc.args)
			if err == nil {
				t.Fatal("answer_question accepted a stale or foreign action")
			}
			if tara.CodeOf(err) != tc.wantCode {
				t.Errorf("error code = %q, want %q", tara.CodeOf(err), tc.wantCode)
			}
			if err.Error() != tc.wantMsg {
				t.Errorf("error message = %q, want the fixed %q", err.Error(), tc.wantMsg)
			}
			if got != nil {
				t.Error("refusal returned a result")
			}
			requireNoWrite(t, c, tc.wantCount)
			if tc.wantNoTimeline && countEndpoint(c.requests, "timeline") != 0 {
				t.Error("refusal read the timeline before refusing the contact")
			}
		})
	}
}

// TestUnknownAnswerNoRetry checks the conservative T1 receipt mapping for the
// inquiry completion write: a 4xx is a fixed refusal, and a lost, unknown or
// unreadable answer after dispatch is the fixed delivery_unknown error with
// exactly one POST and no retry or fallback to another route.
func TestUnknownAnswerNoRetry(t *testing.T) {
	svc := newService(fakePortalOrigin)
	const marker = "SYNTHETIC-PORTAL-TEXT-MARKER"
	const unknownWant = "delivery_unknown: delivery unknown, check the conversation before sending again"

	requireOneAnswerWrite := func(t *testing.T, c *contactClient) {
		t.Helper()
		if len(c.requests) != 4 {
			t.Fatalf("sent %d request(s), want config, list, timeline and one completion write", len(c.requests))
		}
		write := c.requests[3]
		if write.Endpoint != answerEndpoint {
			t.Errorf("write endpoint = %q, want only %q", write.Endpoint, answerEndpoint)
		}
		if len(write.PathArgs) != 1 || write.PathArgs["actionId"] != "6004" {
			t.Error("completion write did not carry the verified action id")
		}
		if countEndpoint(c.requests, answerEndpoint) != 1 ||
			countEndpoint(c.requests, "info") != 0 || countEndpoint(c.requests, "reopen") != 0 {
			t.Error("an error repeated, fell back to another write route or retried")
		}
	}

	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict} {
		status := status
		t.Run(fmt.Sprintf("%d refusal is fixed and never retried", status), func(t *testing.T) {
			c := answerClient(t, fixtureContacts(t, "self_page"), fakeTimelineFixture(t, "waiting_inquiry"),
				func(tara.Request) (*tara.Response, error) {
					return &tara.Response{Status: status,
						Body: []byte(`{"message":"` + marker + `"}`)}, nil
				})
			got, err := callAnswerQuestion(t, svc, c, `{"conversation_id":"5002","action_id":"6004","text":"Synthetic text"}`)
			if err == nil {
				t.Fatalf("answer_question accepted a %d refusal", status)
			}
			if tara.CodeOf(err) != tara.CodeResourceDenied {
				t.Errorf("refusal code = %q, want %q", tara.CodeOf(err), tara.CodeResourceDenied)
			}
			if err.Error() != "resource_denied: the portal refused this request" {
				t.Error("refusal message is not the fixed safe refusal")
			}
			if strings.Contains(err.Error(), marker) {
				t.Error("refusal error repeated portal response text")
			}
			if got != nil {
				t.Error("refusal returned a result")
			}
			requireOneAnswerWrite(t, c)
		})
	}

	t.Run("timeout after dispatch is delivery_unknown", func(t *testing.T) {
		c := answerClient(t, fixtureContacts(t, "self_page"), fakeTimelineFixture(t, "waiting_inquiry"),
			func(tara.Request) (*tara.Response, error) {
				return nil, tara.Errf(tara.CodeTimeout, "request timed out")
			})
		got, err := callAnswerQuestion(t, svc, c, `{"conversation_id":"5002","action_id":"6004","text":"Synthetic text"}`)
		if err == nil {
			t.Fatal("answer_question treated a write timeout as a confirmed answer")
		}
		if tara.CodeOf(err) != tara.CodeDeliveryUnknown || err.Error() != unknownWant {
			t.Errorf("timeout did not become the fixed delivery unknown error (code %q)", tara.CodeOf(err))
		}
		if got != nil {
			t.Error("timeout returned a result")
		}
		requireOneAnswerWrite(t, c)
	})

	t.Run("transport failure after dispatch is delivery_unknown", func(t *testing.T) {
		c := answerClient(t, fixtureContacts(t, "self_page"), fakeTimelineFixture(t, "waiting_inquiry"),
			func(tara.Request) (*tara.Response, error) {
				return nil, fmt.Errorf("%w: %w", tara.Errf(tara.CodeUpstream, "portal request failed"), tara.ErrTransport)
			})
		got, err := callAnswerQuestion(t, svc, c, `{"conversation_id":"5002","action_id":"6004","text":"Synthetic text"}`)
		if err == nil {
			t.Fatal("answer_question treated a lost reply as a confirmed answer")
		}
		if tara.CodeOf(err) != tara.CodeDeliveryUnknown || err.Error() != unknownWant {
			t.Errorf("transport error did not become the fixed delivery unknown error (code %q)", tara.CodeOf(err))
		}
		if got != nil {
			t.Error("transport failure returned a result")
		}
		requireOneAnswerWrite(t, c)
	})

	t.Run("unreadable 2xx body is delivery_unknown", func(t *testing.T) {
		c := answerClient(t, fixtureContacts(t, "self_page"), fakeTimelineFixture(t, "waiting_inquiry"),
			func(tara.Request) (*tara.Response, error) {
				return &tara.Response{Status: http.StatusOK, Body: []byte("not json")}, nil
			})
		got, err := callAnswerQuestion(t, svc, c, `{"conversation_id":"5002","action_id":"6004","text":"Synthetic text"}`)
		if err == nil {
			t.Fatal("answer_question treated an unreadable 200 body as a confirmed answer")
		}
		if tara.CodeOf(err) != tara.CodeDeliveryUnknown || err.Error() != unknownWant {
			t.Errorf("unreadable body did not become the fixed delivery unknown error (code %q)", tara.CodeOf(err))
		}
		if got != nil {
			t.Error("unreadable body returned a result")
		}
		requireOneAnswerWrite(t, c)
	})

	t.Run("unknown status is delivery_unknown without retry", func(t *testing.T) {
		for _, status := range []int{http.StatusFound, http.StatusInternalServerError,
			http.StatusServiceUnavailable, 599} {
			c := answerClient(t, fixtureContacts(t, "self_page"), fakeTimelineFixture(t, "waiting_inquiry"),
				func(tara.Request) (*tara.Response, error) {
					return &tara.Response{Status: status,
						Body: []byte(`{"message":"` + marker + `"}`)}, nil
				})
			got, err := callAnswerQuestion(t, svc, c, `{"conversation_id":"5002","action_id":"6004","text":"Synthetic text"}`)
			if err == nil {
				t.Errorf("status %d was accepted as a confirmed answer", status)
				continue
			}
			if tara.CodeOf(err) != tara.CodeDeliveryUnknown || err.Error() != unknownWant {
				t.Errorf("status %d did not become the fixed delivery unknown error (code %q)", status, tara.CodeOf(err))
			}
			if strings.Contains(err.Error(), marker) {
				t.Errorf("status %d error repeated portal response text", status)
			}
			if got != nil {
				t.Errorf("status %d returned a result", status)
			}
			requireOneAnswerWrite(t, c)
		}
	})

	t.Run("client refusal before dispatch propagates unchanged", func(t *testing.T) {
		c := answerClient(t, fixtureContacts(t, "self_page"), fakeTimelineFixture(t, "waiting_inquiry"),
			func(tara.Request) (*tara.Response, error) {
				return nil, tara.Errf(tara.CodeBadRequest, "endpoint not available to tools")
			})
		got, err := callAnswerQuestion(t, svc, c, `{"conversation_id":"5002","action_id":"6004","text":"Synthetic text"}`)
		if err == nil {
			t.Fatal("answer_question turned a client refusal into success")
		}
		if tara.CodeOf(err) != tara.CodeBadRequest ||
			err.Error() != "bad_request: endpoint not available to tools" {
			t.Errorf("client refusal was not propagated unchanged (code %q)", tara.CodeOf(err))
		}
		if got != nil {
			t.Error("client refusal returned a result")
		}
		requireOneAnswerWrite(t, c)
	})
}

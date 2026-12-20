package perearst24

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// sendWriteClient answers the three preliminary reads of send_message and
// delegates every write request to write. It never sends a network request.
func sendWriteClient(t *testing.T, timelineFixture string, write func(tara.Request) (*tara.Response, error)) *contactClient {
	t.Helper()
	return &contactClient{next: func(req tara.Request) (*tara.Response, error) {
		switch req.Endpoint {
		case configRoute:
			return parsedOK(fixtureConfig(t, "self")), nil
		case "e-contacts":
			return parsedOK(fixtureContacts(t, "self_page")), nil
		case "timeline":
			return parsedOK(fakeTimelineFixture(t, timelineFixture)), nil
		case "info", "reopen":
			return write(req)
		default:
			return nil, errors.New("unexpected request")
		}
	}}
}

// timelineWithLatestAction returns a synthetic timeline fixture with its
// latestAction id replaced, so a stale or cross-conversation action can be
// probed while the eContact still matches the verified membership record.
func timelineWithLatestAction(t *testing.T, fixture string, actionID int64) string {
	t.Helper()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(fakeTimelineFixture(t, fixture)), &doc); err != nil {
		t.Fatal("timeline fixture is not a JSON object")
	}
	doc["latestAction"] = json.RawMessage(`{"id":` + strconv.FormatInt(actionID, 10) + `}`)
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal("could not build the synthetic timeline body")
	}
	return string(out)
}

func sendMessage(t *testing.T, svc *Service, c tara.Client, args string) (any, error) {
	t.Helper()
	return svc.handleSendMessage(context.Background(), toolOp(c, ownerToolSubject()), json.RawMessage(args))
}

func countEndpoint(requests []tara.Request, endpoint string) int {
	n := 0
	for _, req := range requests {
		if req.Endpoint == endpoint {
			n++
		}
	}
	return n
}

func requireDelivery(t *testing.T, what string, got any, err error, wantStatus, wantConversation, wantOperation string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s returned error code %q, want nil", what, tara.CodeOf(err))
	}
	delivery, ok := got.(service.Delivery)
	if !ok {
		t.Fatalf("%s returned %T, want service.Delivery", what, got)
	}
	if delivery.Status != wantStatus {
		t.Errorf("%s status = %q, want %q", what, delivery.Status, wantStatus)
	}
	if delivery.ConversationID != wantConversation {
		t.Errorf("%s conversation_id = %q, want %q", what, delivery.ConversationID, wantConversation)
	}
	if delivery.Operation != wantOperation {
		t.Errorf("%s operation = %q, want %q", what, delivery.Operation, wantOperation)
	}
	if delivery.MessageID != "" || delivery.ActionID != "" || delivery.Completion != "" {
		t.Errorf("%s filled a receipt field that this operation does not return", what)
	}
}

// TestSendOpen checks that send_message reads the verified membership and
// timeline and then posts exactly once to the open conversation's info route
// with the exact body, and that an inquiry awaiting the patient is refused
// with a direction to answer_question before any write request.
func TestSendOpen(t *testing.T) {
	svc := newService(fakePortalOrigin)

	t.Run("open submitted posts info once with the exact body", func(t *testing.T) {
		text := "  Synthetic body marker-7f3a  "
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(fakeTimelineFixture(t, "not_waiting")),
			&tara.Response{Status: http.StatusOK, Body: []byte(`{}`)},
		)
		got, err := sendMessage(t, svc, c,
			`{"conversation_id":"5003","text":"`+text+`"}`)
		requireDelivery(t, "send_message", got, err, "sent", "5003", "info")

		if len(c.requests) != 4 {
			t.Fatalf("send_message sent %d request(s), want config, list, timeline and one info write", len(c.requests))
		}
		wantEndpoints := []string{configRoute, "e-contacts", "timeline", "info"}
		for i, want := range wantEndpoints {
			if c.requests[i].Endpoint != want {
				t.Errorf("request %d endpoint = %q, want %q", i, c.requests[i].Endpoint, want)
			}
		}
		timelineReq := c.requests[2]
		if len(timelineReq.PathArgs) != 1 || timelineReq.PathArgs["id"] != "5003" {
			t.Error("timeline request did not carry the verified conversation id")
		}
		write := c.requests[3]
		if len(write.PathArgs) != 1 || write.PathArgs["id"] != "5003" {
			t.Error("info write did not carry the verified conversation id as its path argument")
		}
		if len(write.Query) != 0 {
			t.Error("info write carried a query")
		}
		wantBody := `{"infoText":"  Synthetic body marker-7f3a  ","infoFileIds":[]}`
		if string(write.Body) != wantBody {
			t.Errorf("info write body = %q, want the exact infoText and empty infoFileIds body", string(write.Body))
		}
		if got := write.Header.Get("Accept"); got != acceptJSON {
			t.Errorf("info write Accept = %q, want %q", got, acceptJSON)
		}
		if got := write.Header.Get("Content-Type"); got != contentTypeJSON {
			t.Errorf("info write Content-Type = %q, want %q", got, contentTypeJSON)
		}
		if got := write.Header.Get("Origin"); got != "" {
			t.Errorf("plugin set Origin itself, want the core to derive it")
		}
		if countEndpoint(c.requests, "reopen") != 0 {
			t.Error("open conversation fell through to reopen")
		}
	})

	t.Run("an inquiry awaiting the patient is refused before any send", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(fakeTimelineFixture(t, "waiting_inquiry")),
		)
		got, err := sendMessage(t, svc, c, `{"conversation_id":"5002","text":"Synthetic text"}`)
		if err == nil {
			t.Fatal("send_message accepted a conversation awaiting the patient's answer")
		}
		if tara.CodeOf(err) != tara.CodeBadRequest {
			t.Errorf("awaiting-inquiry error code = %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
		}
		if !strings.Contains(err.Error(), "answer_question") {
			t.Error("awaiting-inquiry refusal does not direct the caller to answer_question")
		}
		if got != nil {
			t.Error("awaiting-inquiry refusal returned a result")
		}
		if len(c.requests) != 3 {
			t.Fatalf("awaiting-inquiry refusal sent %d request(s), want config, list and timeline only", len(c.requests))
		}
		if countEndpoint(c.requests, "info") != 0 || countEndpoint(c.requests, "reopen") != 0 {
			t.Error("awaiting-inquiry refusal dispatched a write request")
		}
	})

	t.Run("a stale latest action id is refused before any send", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(timelineWithLatestAction(t, "not_waiting", 6006)),
		)
		got, err := sendMessage(t, svc, c, `{"conversation_id":"5003","text":"Synthetic text"}`)
		if err == nil {
			t.Fatal("send_message accepted a timeline whose latest action is not an action of the contact")
		}
		if tara.CodeOf(err) != tara.CodeUpstream {
			t.Errorf("stale latest action error code = %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
		}
		if got != nil {
			t.Error("stale latest action refusal returned a result")
		}
		if len(c.requests) != 3 {
			t.Fatalf("stale latest action refusal sent %d request(s), want config, list and timeline only", len(c.requests))
		}
		if countEndpoint(c.requests, "info") != 0 || countEndpoint(c.requests, "reopen") != 0 {
			t.Error("stale latest action refusal dispatched a write request")
		}
	})

	t.Run("a cross-conversation latest action id is refused before any send", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
			parsedOK(timelineWithLatestAction(t, "completed", 6003)),
		)
		got, err := sendMessage(t, svc, c, `{"conversation_id":"5001","text":"Synthetic text"}`)
		if err == nil {
			t.Fatal("send_message accepted a latest action id that belongs to another conversation")
		}
		if tara.CodeOf(err) != tara.CodeUpstream {
			t.Errorf("cross-conversation latest action error code = %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
		}
		if got != nil {
			t.Error("cross-conversation latest action refusal returned a result")
		}
		if len(c.requests) != 3 {
			t.Fatalf("cross-conversation latest action refusal sent %d request(s), want config, list and timeline only", len(c.requests))
		}
		if countEndpoint(c.requests, "info") != 0 || countEndpoint(c.requests, "reopen") != 0 {
			t.Error("cross-conversation latest action refusal dispatched a write request")
		}
	})

	t.Run("invalid arguments are refused before any request", func(t *testing.T) {
		oversize := strings.Repeat("x", maxExplicitTextBytes+1)
		cases := []struct {
			name string
			args json.RawMessage
		}{
			{"missing text", json.RawMessage(`{"conversation_id":"5003"}`)},
			{"missing conversation id", json.RawMessage(`{"text":"Synthetic text"}`)},
			{"blank text", json.RawMessage(`{"conversation_id":"5003","text":""}`)},
			{"whitespace-only text", json.RawMessage(`{"conversation_id":"5003","text":"  \n\t "}`)},
			{"over 8 KiB text", json.RawMessage(`{"conversation_id":"5003","text":"` + oversize + `"}`)},
			{"invalid UTF-8 text", json.RawMessage("{\"conversation_id\":\"5003\",\"text\":\"bad\xff\"}")},
			{"null text", json.RawMessage(`{"conversation_id":"5003","text":null}`)},
			{"unknown key", json.RawMessage(`{"conversation_id":"5003","text":"Synthetic text","extra":1}`)},
			{"malformed conversation id", json.RawMessage(`{"conversation_id":"5003x","text":"Synthetic text"}`)},
			{"leading zero conversation id", json.RawMessage(`{"conversation_id":"05003","text":"Synthetic text"}`)},
		}
		for _, tc := range cases {
			c := scriptedResponses(t)
			got, err := sendMessage(t, svc, c, string(tc.args))
			if err == nil {
				t.Errorf("%s: send_message accepted the argument", tc.name)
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

// TestSendCompleted checks that a completed conversation posts exactly once
// to the reopen route with the exact body and returns that chosen operation.
func TestSendCompleted(t *testing.T) {
	svc := newService(fakePortalOrigin)
	const text = "Synthetic reopen body"
	c := scriptedResponses(t,
		parsedOK(fixtureConfig(t, "self")),
		parsedOK(fixtureContacts(t, "self_page")),
		parsedOK(fakeTimelineFixture(t, "completed")),
		&tara.Response{Status: http.StatusOK, Body: []byte(`{}`)},
	)
	got, err := sendMessage(t, svc, c, `{"conversation_id":"5001","text":"`+text+`"}`)
	requireDelivery(t, "send_message on a completed conversation", got, err, "sent", "5001", "reopen")

	if len(c.requests) != 4 {
		t.Fatalf("send_message sent %d request(s), want config, list, timeline and one reopen write", len(c.requests))
	}
	wantEndpoints := []string{configRoute, "e-contacts", "timeline", "reopen"}
	for i, want := range wantEndpoints {
		if c.requests[i].Endpoint != want {
			t.Errorf("request %d endpoint = %q, want %q", i, c.requests[i].Endpoint, want)
		}
	}
	write := c.requests[3]
	if len(write.PathArgs) != 1 || write.PathArgs["id"] != "5001" {
		t.Error("reopen write did not carry the verified conversation id as its path argument")
	}
	if len(write.Query) != 0 {
		t.Error("reopen write carried a query")
	}
	wantBody := `{"infoText":"Synthetic reopen body","infoFileIds":[]}`
	if string(write.Body) != wantBody {
		t.Errorf("reopen write body = %q, want the exact infoText and empty infoFileIds body", string(write.Body))
	}
	if got := write.Header.Get("Accept"); got != acceptJSON {
		t.Errorf("reopen write Accept = %q, want %q", got, acceptJSON)
	}
	if got := write.Header.Get("Content-Type"); got != contentTypeJSON {
		t.Errorf("reopen write Content-Type = %q, want %q", got, contentTypeJSON)
	}
	if countEndpoint(c.requests, "info") != 0 {
		t.Error("completed conversation fell through to info")
	}
}

// TestNoFallbackAfterError checks the conservative T1 receipt mapping and that
// no refusal, timeout, transport failure, unreadable body or unknown status
// ever triggers the alternate write route.
func TestNoFallbackAfterError(t *testing.T) {
	svc := newService(fakePortalOrigin)
	const marker = "SYNTHETIC-PORTAL-TEXT-MARKER"
	const unknownWant = "delivery_unknown: delivery unknown, check the conversation before sending again"

	requireOneWrite := func(t *testing.T, c *contactClient, endpoint string, id string) {
		t.Helper()
		if len(c.requests) != 4 {
			t.Fatalf("sent %d request(s), want config, list, timeline and one write", len(c.requests))
		}
		write := c.requests[3]
		if write.Endpoint != endpoint {
			t.Errorf("write endpoint = %q, want only %q", write.Endpoint, endpoint)
		}
		if len(write.PathArgs) != 1 || write.PathArgs["id"] != id {
			t.Error("write request did not carry the verified conversation id")
		}
		other := "reopen"
		if endpoint == "reopen" {
			other = "info"
		}
		if countEndpoint(c.requests, endpoint) != 1 || countEndpoint(c.requests, other) != 0 {
			t.Error("an error fell back to the alternate write endpoint or repeated the write")
		}
	}

	t.Run("info refusal is fixed and never calls reopen", func(t *testing.T) {
		c := sendWriteClient(t, "not_waiting", func(tara.Request) (*tara.Response, error) {
			return &tara.Response{Status: http.StatusBadRequest,
				Body: []byte(`{"message":"` + marker + `"}`)}, nil
		})
		got, err := sendMessage(t, svc, c, `{"conversation_id":"5003","text":"Synthetic text"}`)
		if err == nil {
			t.Fatal("send_message accepted a 400 refusal")
		}
		if tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Errorf("refusal code = %q, want %q", tara.CodeOf(err), tara.CodeResourceDenied)
		}
		if err.Error() != "resource_denied: the portal refused this request" {
			t.Errorf("refusal message is not the fixed safe refusal")
		}
		if strings.Contains(err.Error(), marker) {
			t.Error("refusal error repeated portal response text")
		}
		if got != nil {
			t.Error("refusal returned a result")
		}
		requireOneWrite(t, c, "info", "5003")
	})

	t.Run("reopen refusal never calls info", func(t *testing.T) {
		c := sendWriteClient(t, "completed", func(tara.Request) (*tara.Response, error) {
			return &tara.Response{Status: http.StatusForbidden,
				Body: []byte(`{"message":"` + marker + `"}`)}, nil
		})
		got, err := sendMessage(t, svc, c, `{"conversation_id":"5001","text":"Synthetic text"}`)
		if err == nil {
			t.Fatal("send_message accepted a 403 refusal")
		}
		if tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Errorf("refusal code = %q, want %q", tara.CodeOf(err), tara.CodeResourceDenied)
		}
		if strings.Contains(err.Error(), marker) {
			t.Error("refusal error repeated portal response text")
		}
		if got != nil {
			t.Error("refusal returned a result")
		}
		requireOneWrite(t, c, "reopen", "5001")
	})

	t.Run("timeout after dispatch is delivery_unknown", func(t *testing.T) {
		c := sendWriteClient(t, "not_waiting", func(tara.Request) (*tara.Response, error) {
			return nil, tara.Errf(tara.CodeTimeout, "request timed out")
		})
		got, err := sendMessage(t, svc, c, `{"conversation_id":"5003","text":"Synthetic text"}`)
		if err == nil {
			t.Fatal("send_message treated a write timeout as a confirmed send")
		}
		if tara.CodeOf(err) != tara.CodeDeliveryUnknown {
			t.Errorf("timeout code = %q, want %q", tara.CodeOf(err), tara.CodeDeliveryUnknown)
		}
		if err.Error() != unknownWant {
			t.Error("timeout did not use the fixed delivery unknown message")
		}
		if got != nil {
			t.Error("timeout returned a result")
		}
		requireOneWrite(t, c, "info", "5003")
	})

	t.Run("transport failure after dispatch is delivery_unknown", func(t *testing.T) {
		c := sendWriteClient(t, "completed", func(tara.Request) (*tara.Response, error) {
			return nil, fmt.Errorf("%w: %w", tara.Errf(tara.CodeUpstream, "portal request failed"), tara.ErrTransport)
		})
		got, err := sendMessage(t, svc, c, `{"conversation_id":"5001","text":"Synthetic text"}`)
		if err == nil {
			t.Fatal("send_message treated a lost reopen reply as a confirmed send")
		}
		if tara.CodeOf(err) != tara.CodeDeliveryUnknown || err.Error() != unknownWant {
			t.Errorf("transport error did not become the fixed delivery unknown error (code %q)", tara.CodeOf(err))
		}
		if got != nil {
			t.Error("transport failure returned a result")
		}
		requireOneWrite(t, c, "reopen", "5001")
	})

	t.Run("unreadable 2xx body is delivery_unknown", func(t *testing.T) {
		c := sendWriteClient(t, "not_waiting", func(tara.Request) (*tara.Response, error) {
			return &tara.Response{Status: http.StatusOK, Body: []byte("not json")}, nil
		})
		got, err := sendMessage(t, svc, c, `{"conversation_id":"5003","text":"Synthetic text"}`)
		if err == nil {
			t.Fatal("send_message treated an unreadable 200 body as a confirmed send")
		}
		if tara.CodeOf(err) != tara.CodeDeliveryUnknown || err.Error() != unknownWant {
			t.Errorf("unreadable body did not become the fixed delivery unknown error (code %q)", tara.CodeOf(err))
		}
		if got != nil {
			t.Error("unreadable body returned a result")
		}
		requireOneWrite(t, c, "info", "5003")
	})

	t.Run("unknown status is delivery_unknown without fallback", func(t *testing.T) {
		for _, status := range []int{http.StatusFound, http.StatusInternalServerError,
			http.StatusServiceUnavailable, 599} {
			c := sendWriteClient(t, "not_waiting", func(tara.Request) (*tara.Response, error) {
				return &tara.Response{Status: status, Body: []byte(`{"message":"` + marker + `"}`)}, nil
			})
			got, err := sendMessage(t, svc, c, `{"conversation_id":"5003","text":"Synthetic text"}`)
			if err == nil {
				t.Errorf("status %d was accepted as a confirmed send", status)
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
			requireOneWrite(t, c, "info", "5003")
		}
	})
}

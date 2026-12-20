package perearst24

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// newConversationClient answers the preliminary config, clinics and
// e-contact-types reads of new_conversation and delegates the single fallback
// write to write. It never sends a network request.
func newConversationClient(t *testing.T, configName, clinicsJSON, typesJSON string,
	write func(tara.Request) (*tara.Response, error)) *contactClient {
	t.Helper()
	return &contactClient{next: func(req tara.Request) (*tara.Response, error) {
		switch req.Endpoint {
		case configRoute:
			return parsedOK(fixtureConfig(t, configName)), nil
		case "clinics":
			return parsedOK(clinicsJSON), nil
		case "e-contact-types":
			return parsedOK(typesJSON), nil
		case fallbackEndpoint:
			if write == nil {
				return nil, errors.New("unexpected fallback write")
			}
			return write(req)
		default:
			return nil, errors.New("unexpected request")
		}
	}}
}

func callNewConversation(t *testing.T, svc *Service, c tara.Client, args string) (any, error) {
	t.Helper()
	return svc.handleNewConversation(context.Background(), toolOp(c, ownerToolSubject()), json.RawMessage(args))
}

func countNewConversationWrites(c *contactClient) int {
	n := 0
	for _, req := range c.requests {
		switch req.Endpoint {
		case fallbackEndpoint, "info", "reopen", answerEndpoint:
			n++
		}
	}
	return n
}

func requireFallbackDelivery(t *testing.T, what string, got any, err error) {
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
	if delivery.Operation != fallbackEndpoint {
		t.Errorf("%s operation = %q, want %q", what, delivery.Operation, fallbackEndpoint)
	}
	if delivery.ConversationID != "" {
		t.Errorf("%s invented a conversation id from an unproven response", what)
	}
	if delivery.MessageID != "" || delivery.ActionID != "" || delivery.Completion != "" {
		t.Errorf("%s filled a receipt field that this operation does not return", what)
	}
}

// TestFallbackExact checks that new_conversation verifies the fresh config
// personId and verified principal, checks the explicit member clinic and its
// allowed type, then posts exactly once to /e-contacts/fallback with the exact
// body carrying patientPersonId and both explicit nulls. Invalid arguments
// including patient overrides are refused before any request.
func TestFallbackExact(t *testing.T) {
	svc := newService(fakePortalOrigin)
	const marker = "SYNTHETIC-BODY-MARKER-NEW-7f3a"

	t.Run("posts once with fresh personId, exact nulls and preserved text", func(t *testing.T) {
		text := "  " + marker + "  "
		c := newConversationClient(t, "self",
			fakeClinicsFixture(t, "clinics"), fakeClinicsFixture(t, "types"),
			func(tara.Request) (*tara.Response, error) {
				return &tara.Response{Status: http.StatusOK, Body: []byte(`{}`)}, nil
			})
		got, err := callNewConversation(t, svc, c,
			`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":"`+text+`"}`)
		requireFallbackDelivery(t, "new_conversation", got, err)

		if len(c.requests) != 4 {
			t.Fatalf("new_conversation sent %d request(s), want config, clinics, types and one fallback write", len(c.requests))
		}
		wantEndpoints := []string{configRoute, "clinics", "e-contact-types", fallbackEndpoint}
		for i, want := range wantEndpoints {
			if c.requests[i].Endpoint != want {
				t.Errorf("request %d endpoint = %q, want %q", i, c.requests[i].Endpoint, want)
			}
		}

		clinicsReq := c.requests[1]
		if len(clinicsReq.PathArgs) != 0 {
			t.Error("clinics request carried path arguments")
		}
		wantQuery := url.Values{
			"personId": []string{"800002"},
			"locale":   []string{"et"},
		}
		if fmt.Sprint(clinicsReq.Query) != fmt.Sprint(wantQuery) {
			t.Error("clinics request did not use the fresh loggedInUser.personId and locale=et")
		}
		if strings.Contains(clinicsReq.Query.Encode(), "900001") {
			t.Error("clinics request used loggedInUser.id instead of personId")
		}

		typesReq := c.requests[2]
		if len(typesReq.PathArgs) != 0 || len(typesReq.Query) != 1 ||
			typesReq.Query.Get("locale") != "et" {
			t.Error("e-contact-types request did not carry exactly locale=et")
		}

		write := c.requests[3]
		if len(write.PathArgs) != 0 {
			t.Error("fallback write carried path arguments")
		}
		if len(write.Query) != 0 {
			t.Error("fallback write carried a query")
		}
		wantBody := `{"eContactType":"OTHER_PROBLEM","patientPersonId":800002,"clinicId":7001,"text":"  ` + marker + `  ","fileIds":[],"aiQuestionnaireId":null,"sickLeaveType":null}`
		if string(write.Body) != wantBody {
			t.Error("fallback write body is not the exact shape with fresh personId, empty fileIds and both nulls")
		}
		if strings.Contains(string(write.Body), "900001") {
			t.Error("fallback body used loggedInUser.id instead of personId")
		}
		if got := write.Header.Get("Accept"); got != acceptJSON {
			t.Errorf("fallback write Accept = %q, want %q", got, acceptJSON)
		}
		if got := write.Header.Get("Content-Type"); got != contentTypeJSON {
			t.Errorf("fallback write Content-Type = %q, want %q", got, contentTypeJSON)
		}
		if got := write.Header.Get("Origin"); got != "" {
			t.Errorf("plugin set Origin itself, want the core to derive it")
		}
		if countNewConversationWrites(c) != 1 {
			t.Error("new_conversation did not issue exactly one write request")
		}
		for _, req := range c.requests {
			if req.Endpoint == "info" || req.Endpoint == "reopen" || req.Endpoint == answerEndpoint {
				t.Error("new_conversation called another write route")
			}
		}
	})

	t.Run("a returned body never invents a conversation id", func(t *testing.T) {
		c := newConversationClient(t, "self",
			fakeClinicsFixture(t, "clinics"), fakeClinicsFixture(t, "types"),
			func(tara.Request) (*tara.Response, error) {
				return &tara.Response{Status: http.StatusOK,
					Body: []byte(`{"id":5999,"conversationId":"5999","eContactId":5999}`)}, nil
			})
		got, err := callNewConversation(t, svc, c,
			`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":"Synthetic text"}`)
		requireFallbackDelivery(t, "new_conversation with an unmeasured response body", got, err)
		if countNewConversationWrites(c) != 1 {
			t.Error("new_conversation did not issue exactly one write request")
		}
	})

	t.Run("invalid arguments including patient overrides are refused before any request", func(t *testing.T) {
		oversize := strings.Repeat("x", maxExplicitTextBytes+1)
		cases := []struct {
			name string
			args json.RawMessage
		}{
			{"missing text", json.RawMessage(`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM"}`)},
			{"missing type", json.RawMessage(`{"clinic_id":"7001","text":"Synthetic text"}`)},
			{"missing clinic", json.RawMessage(`{"e_contact_type":"OTHER_PROBLEM","text":"Synthetic text"}`)},
			{"blank text", json.RawMessage(`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":""}`)},
			{"whitespace-only text", json.RawMessage(`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":" \n\t "}`)},
			{"over 8 KiB text", json.RawMessage(`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":"` + oversize + `"}`)},
			{"invalid UTF-8 text", json.RawMessage("{\"clinic_id\":\"7001\",\"e_contact_type\":\"OTHER_PROBLEM\",\"text\":\"bad\xff\"}")},
			{"null text", json.RawMessage(`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":null}`)},
			{"numeric text", json.RawMessage(`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":7}`)},
			{"blank type", json.RawMessage(`{"clinic_id":"7001","e_contact_type":"","text":"Synthetic text"}`)},
			{"whitespace type", json.RawMessage(`{"clinic_id":"7001","e_contact_type":" OTHER_PROBLEM ","text":"Synthetic text"}`)},
			{"null type", json.RawMessage(`{"clinic_id":"7001","e_contact_type":null,"text":"Synthetic text"}`)},
			{"numeric type", json.RawMessage(`{"clinic_id":"7001","e_contact_type":7,"text":"Synthetic text"}`)},
			{"blank clinic id", json.RawMessage(`{"clinic_id":"","e_contact_type":"OTHER_PROBLEM","text":"Synthetic text"}`)},
			{"malformed clinic id", json.RawMessage(`{"clinic_id":"7001x","e_contact_type":"OTHER_PROBLEM","text":"Synthetic text"}`)},
			{"leading zero clinic id", json.RawMessage(`{"clinic_id":"07001","e_contact_type":"OTHER_PROBLEM","text":"Synthetic text"}`)},
			{"numeric clinic id", json.RawMessage(`{"clinic_id":7001,"e_contact_type":"OTHER_PROBLEM","text":"Synthetic text"}`)},
			{"null clinic id", json.RawMessage(`{"clinic_id":null,"e_contact_type":"OTHER_PROBLEM","text":"Synthetic text"}`)},
			{"patient override camel", json.RawMessage(`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":"Synthetic text","patientPersonId":"800102"}`)},
			{"patient override snake", json.RawMessage(`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":"Synthetic text","patient_person_id":"800102"}`)},
			{"clinic numeric override", json.RawMessage(`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":"Synthetic text","clinicId":7002}`)},
			{"file id override", json.RawMessage(`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":"Synthetic text","fileIds":[1]}`)},
			{"AI flow override", json.RawMessage(`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":"Synthetic text","aiQuestionnaireId":12}`)},
			{"unknown key", json.RawMessage(`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":"Synthetic text","extra":1}`)},
			{"duplicate key", json.RawMessage(`{"clinic_id":"7001","clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":"Synthetic text"}`)},
		}
		for _, tc := range cases {
			c := scriptedResponses(t)
			got, err := callNewConversation(t, svc, c, string(tc.args))
			if err == nil {
				t.Errorf("%s: new_conversation accepted the argument", tc.name)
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

	t.Run("unpaired surrogate escapes are refused before any request", func(t *testing.T) {
		cases := []struct {
			name string
			args json.RawMessage
		}{
			{"lone high surrogate in text", json.RawMessage(`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":"bad\ud800"}`)},
			{"lone low surrogate in text", json.RawMessage(`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":"bad\udc00"}`)},
			{"reversed surrogate pair in text", json.RawMessage(`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":"bad\udc00\ud800"}`)},
			{"lone high surrogate in type", json.RawMessage(`{"clinic_id":"7001","e_contact_type":"OTHER\ud800","text":"Synthetic text"}`)},
			{"lone high surrogate in clinic id", json.RawMessage(`{"clinic_id":"7001\ud800","e_contact_type":"OTHER_PROBLEM","text":"Synthetic text"}`)},
		}
		for _, tc := range cases {
			c := scriptedResponses(t)
			got, err := callNewConversation(t, svc, c, string(tc.args))
			if err == nil {
				t.Errorf("%s: new_conversation accepted the malformed surrogate escape", tc.name)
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

// TestNonmemberOrTypeDenied checks that new_conversation refuses a non-member
// clinic, an unknown clinic, a type not allowed by the member clinic, a wrong
// verified principal and malformed clinic/type answers without issuing any
// fallback POST.
func TestNonmemberOrTypeDenied(t *testing.T) {
	svc := newService(fakePortalOrigin)
	const text = "Synthetic new conversation text"

	requireNoPost := func(t *testing.T, c *contactClient, what string) {
		t.Helper()
		if countNewConversationWrites(c) != 0 {
			t.Errorf("%s dispatched a write request", what)
		}
		for _, req := range c.requests {
			if req.Endpoint == fallbackEndpoint || req.Endpoint == "info" ||
				req.Endpoint == "reopen" || req.Endpoint == answerEndpoint {
				t.Errorf("%s reached write endpoint %q", what, req.Endpoint)
			}
		}
	}

	t.Run("non-member clinic", func(t *testing.T) {
		c := newConversationClient(t, "self",
			fakeClinicsFixture(t, "clinics"), fakeClinicsFixture(t, "types"), nil)
		got, err := callNewConversation(t, svc, c,
			`{"clinic_id":"7002","e_contact_type":"OTHER_PROBLEM","text":"`+text+`"}`)
		if err == nil {
			t.Fatal("new_conversation accepted a non-member clinic")
		}
		if tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Errorf("non-member clinic error code = %q, want %q", tara.CodeOf(err), tara.CodeResourceDenied)
		}
		if got != nil {
			t.Error("non-member clinic refusal returned a result")
		}
		requireNoPost(t, c, "non-member clinic")
	})

	t.Run("unknown clinic", func(t *testing.T) {
		c := newConversationClient(t, "self",
			fakeClinicsFixture(t, "clinics"), fakeClinicsFixture(t, "types"), nil)
		got, err := callNewConversation(t, svc, c,
			`{"clinic_id":"7999","e_contact_type":"OTHER_PROBLEM","text":"`+text+`"}`)
		if err == nil {
			t.Fatal("new_conversation accepted an unknown clinic")
		}
		if tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Errorf("unknown clinic error code = %q, want %q", tara.CodeOf(err), tara.CodeResourceDenied)
		}
		if got != nil {
			t.Error("unknown clinic refusal returned a result")
		}
		requireNoPost(t, c, "unknown clinic")
	})

	t.Run("type not allowed by the member clinic", func(t *testing.T) {
		c := newConversationClient(t, "self",
			fakeClinicsFixture(t, "clinics"), fakeClinicsFixture(t, "types"), nil)
		got, err := callNewConversation(t, svc, c,
			`{"clinic_id":"7001","e_contact_type":"SYNTHETIC_OTHER_TYPE","text":"`+text+`"}`)
		if err == nil {
			t.Fatal("new_conversation accepted a type not allowed by the clinic")
		}
		if tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Errorf("disallowed type error code = %q, want %q", tara.CodeOf(err), tara.CodeResourceDenied)
		}
		if got != nil {
			t.Error("disallowed type refusal returned a result")
		}
		requireNoPost(t, c, "disallowed type")
	})

	t.Run("unknown type identifier", func(t *testing.T) {
		c := newConversationClient(t, "self",
			fakeClinicsFixture(t, "clinics"), fakeClinicsFixture(t, "types"), nil)
		got, err := callNewConversation(t, svc, c,
			`{"clinic_id":"7001","e_contact_type":"NO_SUCH_TYPE","text":"`+text+`"}`)
		if err == nil {
			t.Fatal("new_conversation accepted an unknown type")
		}
		if tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Errorf("unknown type error code = %q, want %q", tara.CodeOf(err), tara.CodeResourceDenied)
		}
		if got != nil {
			t.Error("unknown type refusal returned a result")
		}
		requireNoPost(t, c, "unknown type")
	})

	t.Run("wrong verified principal", func(t *testing.T) {
		c := newConversationClient(t, "other_person",
			fakeClinicsFixture(t, "clinics"), fakeClinicsFixture(t, "types"), nil)
		got, err := callNewConversation(t, svc, c,
			`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":"`+text+`"}`)
		if err == nil {
			t.Fatal("new_conversation accepted a session resolving to another person")
		}
		if tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Errorf("wrong principal error code = %q, want %q", tara.CodeOf(err), tara.CodeResourceDenied)
		}
		if got != nil {
			t.Error("wrong principal refusal returned a result")
		}
		requireNoPost(t, c, "wrong principal")
		if countEndpoint(c.requests, "clinics") != 0 {
			t.Error("wrong principal refusal read the clinic list before refusing")
		}
	})

	t.Run("member clinic allowed type missing from improved labels", func(t *testing.T) {
		typesWithout := `{"eContactTypesImproved":[{"id":"REQUEST_LABS","label":"Synthetic label: lab request"}]}`
		c := newConversationClient(t, "self",
			fakeClinicsFixture(t, "clinics_multiple_members"), typesWithout, nil)
		got, err := callNewConversation(t, svc, c,
			`{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":"`+text+`"}`)
		if err == nil {
			t.Fatal("new_conversation accepted a clinic type missing from the labels")
		}
		if tara.CodeOf(err) != tara.CodeUpstream {
			t.Errorf("missing label error code = %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
		}
		if got != nil {
			t.Error("missing label refusal returned a result")
		}
		requireNoPost(t, c, "missing label")
	})
}

// TestClosedClinicRefusal checks that an open:false clinic's refusal is the
// fixed safe resource refusal with no portal text, no retry and no alternate
// or AI questionnaire flow. Lost, unknown or unreadable replies become the
// fixed delivery_unknown error without retrying.
func TestClosedClinicRefusal(t *testing.T) {
	svc := newService(fakePortalOrigin)
	const marker = "SYNTHETIC-PORTAL-TEXT-MARKER"
	const unknownWant = "delivery_unknown: delivery unknown, check the conversation before sending again"
	const args = `{"clinic_id":"7001","e_contact_type":"OTHER_PROBLEM","text":"Synthetic closed-clinic text"}`

	requireOneFallback := func(t *testing.T, c *contactClient, what string) {
		t.Helper()
		if len(c.requests) != 4 {
			t.Fatalf("%s sent %d request(s), want config, clinics, types and one fallback write", what, len(c.requests))
		}
		if c.requests[3].Endpoint != fallbackEndpoint {
			t.Errorf("%s write endpoint = %q, want only %q", what, c.requests[3].Endpoint, fallbackEndpoint)
		}
		if countNewConversationWrites(c) != 1 || countEndpoint(c.requests, fallbackEndpoint) != 1 {
			t.Errorf("%s retried or fell back to another write route", what)
		}
		for _, req := range c.requests {
			if req.Endpoint == "info" || req.Endpoint == "reopen" || req.Endpoint == answerEndpoint {
				t.Errorf("%s called another write route %q", what, req.Endpoint)
			}
		}
	}

	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict} {
		status := status
		t.Run(fmt.Sprintf("%d open refusal is fixed and never retried", status), func(t *testing.T) {
			c := newConversationClient(t, "self",
				fakeClinicsFixture(t, "clinics"), fakeClinicsFixture(t, "types"),
				func(tara.Request) (*tara.Response, error) {
					return &tara.Response{Status: status,
						Body: []byte(`{"message":"` + marker + `"}`)}, nil
				})
			got, err := callNewConversation(t, svc, c, args)
			if err == nil {
				t.Fatalf("new_conversation accepted a %d refusal", status)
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
			requireOneFallback(t, c, "a refusal")
			if !strings.Contains(string(c.requests[3].Body), `"aiQuestionnaireId":null,"sickLeaveType":null`) {
				t.Error("refusal path did not keep both nulls in the one fallback body")
			}
		})
	}

	t.Run("timeout after dispatch is delivery_unknown without retry", func(t *testing.T) {
		c := newConversationClient(t, "self",
			fakeClinicsFixture(t, "clinics"), fakeClinicsFixture(t, "types"),
			func(tara.Request) (*tara.Response, error) {
				return nil, tara.Errf(tara.CodeTimeout, "request timed out")
			})
		got, err := callNewConversation(t, svc, c, args)
		if err == nil {
			t.Fatal("new_conversation treated a write timeout as a confirmed send")
		}
		if tara.CodeOf(err) != tara.CodeDeliveryUnknown || err.Error() != unknownWant {
			t.Errorf("timeout did not become the fixed delivery unknown error (code %q)", tara.CodeOf(err))
		}
		if got != nil {
			t.Error("timeout returned a result")
		}
		requireOneFallback(t, c, "a timeout")
	})

	t.Run("transport failure after dispatch is delivery_unknown without retry", func(t *testing.T) {
		c := newConversationClient(t, "self",
			fakeClinicsFixture(t, "clinics"), fakeClinicsFixture(t, "types"),
			func(tara.Request) (*tara.Response, error) {
				return nil, fmt.Errorf("%w: %w", tara.Errf(tara.CodeUpstream, "portal request failed"), tara.ErrTransport)
			})
		got, err := callNewConversation(t, svc, c, args)
		if err == nil {
			t.Fatal("new_conversation treated a lost reply as a confirmed send")
		}
		if tara.CodeOf(err) != tara.CodeDeliveryUnknown || err.Error() != unknownWant {
			t.Errorf("transport error did not become the fixed delivery unknown error (code %q)", tara.CodeOf(err))
		}
		if got != nil {
			t.Error("transport failure returned a result")
		}
		requireOneFallback(t, c, "a transport failure")
	})

	t.Run("unreadable 2xx body is delivery_unknown without retry", func(t *testing.T) {
		c := newConversationClient(t, "self",
			fakeClinicsFixture(t, "clinics"), fakeClinicsFixture(t, "types"),
			func(tara.Request) (*tara.Response, error) {
				return &tara.Response{Status: http.StatusOK, Body: []byte("not json")}, nil
			})
		got, err := callNewConversation(t, svc, c, args)
		if err == nil {
			t.Fatal("new_conversation treated an unreadable 200 body as a confirmed send")
		}
		if tara.CodeOf(err) != tara.CodeDeliveryUnknown || err.Error() != unknownWant {
			t.Errorf("unreadable body did not become the fixed delivery unknown error (code %q)", tara.CodeOf(err))
		}
		if got != nil {
			t.Error("unreadable body returned a result")
		}
		requireOneFallback(t, c, "an unreadable body")
	})

	t.Run("unknown status is delivery_unknown without retry", func(t *testing.T) {
		for _, status := range []int{http.StatusFound, http.StatusInternalServerError,
			http.StatusServiceUnavailable, 599} {
			c := newConversationClient(t, "self",
				fakeClinicsFixture(t, "clinics"), fakeClinicsFixture(t, "types"),
				func(tara.Request) (*tara.Response, error) {
					return &tara.Response{Status: status,
						Body: []byte(`{"message":"` + marker + `"}`)}, nil
				})
			got, err := callNewConversation(t, svc, c, args)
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
			requireOneFallback(t, c, fmt.Sprintf("status %d", status))
		}
	})

	t.Run("client refusal before dispatch propagates unchanged", func(t *testing.T) {
		c := newConversationClient(t, "self",
			fakeClinicsFixture(t, "clinics"), fakeClinicsFixture(t, "types"),
			func(tara.Request) (*tara.Response, error) {
				return nil, tara.Errf(tara.CodeBadRequest, "endpoint not available to tools")
			})
		got, err := callNewConversation(t, svc, c, args)
		if err == nil {
			t.Fatal("new_conversation turned a client refusal into success")
		}
		if tara.CodeOf(err) != tara.CodeBadRequest ||
			err.Error() != "bad_request: endpoint not available to tools" {
			t.Errorf("client refusal was not propagated unchanged (code %q)", tara.CodeOf(err))
		}
		if got != nil {
			t.Error("client refusal returned a result")
		}
		requireOneFallback(t, c, "a client refusal")
	})
}

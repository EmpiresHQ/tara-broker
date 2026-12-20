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

	"github.com/EmpiresHQ/tara-broker/tara"
)

// contactClient is a scripted tara.Client. Each scripted answer is consumed in
// order and every request is recorded for assertions.
type contactClient struct {
	requests []tara.Request
	next     func(tara.Request) (*tara.Response, error)
}

func (c *contactClient) Do(ctx context.Context, req tara.Request) (*tara.Response, error) {
	if ctx == nil {
		return nil, errors.New("nil context")
	}
	req.Header = req.Header.Clone()
	if req.Query != nil {
		q := make(url.Values, len(req.Query))
		for k, values := range req.Query {
			q[k] = append([]string(nil), values...)
		}
		req.Query = q
	}
	req.Body = append([]byte(nil), req.Body...)
	c.requests = append(c.requests, req)
	if c.next == nil {
		return nil, errors.New("unexpected request")
	}
	return c.next(req)
}

func parsedOK(body string) *tara.Response {
	return &tara.Response{Status: http.StatusOK, Body: []byte(body)}
}

// scriptedResponses answers every request with the next scripted response.
func scriptedResponses(t *testing.T, responses ...*tara.Response) *contactClient {
	t.Helper()
	i := 0
	return &contactClient{next: func(tara.Request) (*tara.Response, error) {
		if i >= len(responses) {
			return nil, errors.New("unexpected extra request")
		}
		resp := responses[i]
		i++
		if resp == nil {
			return nil, errors.New("scripted request failed")
		}
		return resp, nil
	}}
}

func fixtureConfig(t *testing.T, name string) string {
	t.Helper()
	status, body := configFixture(t, name)
	if status != http.StatusOK {
		t.Fatalf("config fixture %s status = %d, want 200", name, status)
	}
	return body
}

func fixtureContacts(t *testing.T, name string) string {
	t.Helper()
	var all map[string]json.RawMessage
	fakeLoadJSON(t, "contacts.json", &all)
	raw, ok := all[name]
	if !ok {
		t.Fatalf("contacts.json has no %s fixture", name)
	}
	var entry struct {
		Response struct {
			Status int             `json:"status"`
			Body   json.RawMessage `json:"body"`
		} `json:"response"`
	}
	if err := json.Unmarshal(raw, &entry); err != nil || len(entry.Response.Body) == 0 {
		t.Fatalf("contacts.json %s fixture is malformed", name)
	}
	return string(entry.Response.Body)
}

func ownerToolSubject() tara.Actor {
	return tara.Actor{ID: fakeOwnerCode, Name: "Testi Omanik", Kind: "person", Relation: "SELF"}
}

func otherToolSubject() tara.Actor {
	return tara.Actor{ID: fakeOtherCode, Name: "Vooras Patsient", Kind: "person", Relation: "SELF"}
}

func toolOp(c tara.Client, subject tara.Actor) *tara.Op {
	return &tara.Op{Client: c, Subject: subject, Principal: subject}
}

func syntheticContact(id, clinicID int64, clinicName, createdAt string, waitingFor any) map[string]any {
	return map[string]any{
		"id":             id,
		"clinicId":       clinicID,
		"clinicName":     clinicName,
		"patientName":    "Testi Omanik",
		"status":         "SUBMITTED",
		"type":           "OTHER_PROBLEM",
		"waitingFor":     waitingFor,
		"flow":           "PATIENT_TO_CLINIC",
		"feedbackNeeded": false,
		"createdAt":      createdAt,
		"creator":        map[string]any{"firstName": "Testi", "surname": "Omanik"},
		"actions": []any{
			map[string]any{
				"id":        6001,
				"type":      "INFO",
				"party":     "PATIENT",
				"question":  nil,
				"createdAt": createdAt,
				"creator":   map[string]any{"firstName": "Testi", "surname": "Omanik"},
			},
		},
	}
}

func contactsBody(t *testing.T, entries ...any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"eContacts": entries})
	if err != nil {
		t.Fatal("could not build synthetic contacts fixture")
	}
	return string(raw)
}

func decodeJSONResult(t *testing.T, got any, dst any) string {
	t.Helper()
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal("conversations result is not JSON")
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		t.Fatal("conversations result has the wrong shape")
	}
	return string(raw)
}

// TestPatientMismatch checks that membership comes only from the verified
// owner's list: another principal or another person never authorizes a
// conversation, a missing or ambiguous list is refused, display names never
// match, and the bounded scan refuses to run forever.
func TestPatientMismatch(t *testing.T) {
	svc := newService(fakePortalOrigin)
	owner := ownerToolSubject()
	other := otherToolSubject()

	t.Run("a different config person is refused before listing", func(t *testing.T) {
		c := scriptedResponses(t, parsedOK(fixtureConfig(t, "other_person")))
		got, err := svc.handleConversations(context.Background(), toolOp(c, owner), json.RawMessage(`{}`))
		if err == nil {
			t.Fatal("conversations accepted a session whose config names another person")
		}
		if tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Errorf("conversations error code = %q, want %q", tara.CodeOf(err), tara.CodeResourceDenied)
		}
		if got != nil {
			t.Error("conversations returned a result on an unverified principal")
		}
		if len(c.requests) != 1 {
			t.Fatalf("conversations sent %d request(s), want only the config check", len(c.requests))
		}
		if c.requests[0].Endpoint != configRoute {
			t.Error("conversations did not start with the config identity check")
		}
	})

	t.Run("a subject other than the config person is refused", func(t *testing.T) {
		c := scriptedResponses(t, parsedOK(fixtureConfig(t, "self")))
		ct, err := svc.memberContact(context.Background(), toolOp(c, other), "5002")
		if err == nil {
			t.Fatal("member lookup accepted a subject that is not the config owner")
		}
		if tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Errorf("member lookup error code = %q, want %q", tara.CodeOf(err), tara.CodeResourceDenied)
		}
		if ct.ID != 0 {
			t.Error("member lookup returned a conversation for an unverified subject")
		}
		if len(c.requests) != 1 || c.requests[0].Endpoint != configRoute {
			t.Fatal("member lookup did not stop after the failed config identity check")
		}
	})

	t.Run("a listed id returns the verified member and keeps actions", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
		)
		ct, err := svc.memberContact(context.Background(), toolOp(c, owner), "5002")
		if err != nil {
			t.Fatalf("member lookup returned error code %q, want nil", tara.CodeOf(err))
		}
		if ct.ID != 5002 || ct.ClinicID != 7001 || ct.Status != "SUBMITTED" {
			t.Error("member lookup did not return the listed conversation fields")
		}
		if ct.WaitingFor == nil || *ct.WaitingFor != "PATIENT" {
			t.Error("member lookup did not preserve waitingFor PATIENT")
		}
		if len(ct.Actions) != 2 {
			t.Fatalf("member lookup kept %d action(s), want the whole private action array", len(ct.Actions))
		}
		foundInquiry := false
		for _, action := range ct.Actions {
			if action.ID == 6004 && action.Type == "INQUIRY" && action.Party == "CLINIC" {
				foundInquiry = true
			}
		}
		if !foundInquiry {
			t.Error("member lookup dropped the clinic inquiry action needed for correlation")
		}
		if len(c.requests) != 2 {
			t.Fatalf("member lookup sent %d request(s), want config then list", len(c.requests))
		}
		if c.requests[1].Endpoint != "e-contacts" {
			t.Error("member lookup did not read the e-contacts list")
		}
		if got := c.requests[1].Query.Get("page"); got != "0" {
			t.Errorf("membership scan page = %q, want paging base 0", got)
		}
		if got := c.requests[1].Query.Get("size"); got != strconv.Itoa(maxContactPageSize) {
			t.Errorf("membership scan size = %q, want the bounded maximum %d", got, maxContactPageSize)
		}
	})

	t.Run("an id absent from the verified list is refused", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(fixtureContacts(t, "self_page")),
		)
		ct, err := svc.memberContact(context.Background(), toolOp(c, owner), "5999")
		if err == nil {
			t.Fatal("member lookup accepted a conversation id absent from the verified list")
		}
		if tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Errorf("missing member error code = %q, want %q", tara.CodeOf(err), tara.CodeResourceDenied)
		}
		if ct.ID != 0 {
			t.Error("missing member returned a conversation")
		}
		if len(c.requests) != 2 {
			t.Fatalf("missing member sent %d request(s), want config and list only", len(c.requests))
		}
	})

	t.Run("a matching display name never proves membership", func(t *testing.T) {
		body := contactsBody(t, syntheticContact(5010, 7001, "Same Name Clinic", "2026-12-12T10:00:00Z", nil))
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(body),
		)
		if _, err := svc.memberContact(context.Background(), toolOp(c, owner), "5999"); err == nil {
			t.Fatal("member lookup matched a conversation by display name")
		} else if tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Errorf("display-name lookup error code = %q, want %q", tara.CodeOf(err), tara.CodeResourceDenied)
		}
	})

	t.Run("blank and malformed ids are refused before any request", func(t *testing.T) {
		for _, id := range []string{"", "   ", "05002", "5002x", "-1", "0", "9223372036854775808"} {
			c := scriptedResponses(t)
			ct, err := svc.memberContact(context.Background(), toolOp(c, owner), id)
			if err == nil {
				t.Errorf("member lookup accepted malformed id of length %d", len(id))
				continue
			}
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Errorf("malformed id code = %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
			}
			if ct.ID != 0 {
				t.Error("malformed id returned a conversation")
			}
			if len(c.requests) != 0 {
				t.Errorf("malformed id sent %d request(s), want none", len(c.requests))
			}
		}
	})

	t.Run("missing config proof and malformed list are rejected", func(t *testing.T) {
		missingConfig := scriptedResponses(t, parsedOK(fixtureConfig(t, "missing_logged_in_user")))
		if _, err := svc.memberContact(context.Background(), toolOp(missingConfig, owner), "5002"); err == nil {
			t.Fatal("member lookup accepted a config without loggedInUser")
		} else if tara.CodeOf(err) != tara.CodeUpstream {
			t.Errorf("missing config error code = %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
		}
		if len(missingConfig.requests) != 1 {
			t.Error("member lookup listed contacts after an incomplete config")
		}

		for _, body := range []string{`{}`, `{"eContacts":null}`, `{"eContacts":[`} {
			c := scriptedResponses(t,
				parsedOK(fixtureConfig(t, "self")),
				parsedOK(body),
			)
			if _, err := svc.memberContact(context.Background(), toolOp(c, owner), "5002"); err == nil {
				t.Fatal("member lookup accepted a malformed contacts list")
			} else if tara.CodeOf(err) != tara.CodeUpstream {
				t.Errorf("malformed list error code = %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
			}
		}
	})

	t.Run("duplicate conversation ids are ambiguous", func(t *testing.T) {
		body := contactsBody(t,
			syntheticContact(5002, 7001, "Synthetic Family Clinic", "2026-12-10T08:00:00Z", "PATIENT"),
			syntheticContact(5002, 7001, "Synthetic Family Clinic", "2026-12-10T08:00:00Z", "PATIENT"),
		)
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(body),
		)
		if _, err := svc.memberContact(context.Background(), toolOp(c, owner), "5002"); err == nil {
			t.Fatal("member lookup accepted duplicate conversation evidence")
		} else if tara.CodeOf(err) != tara.CodeUpstream || err.Error() != "upstream_failure: ambiguous answer" {
			t.Errorf("duplicate membership error = %q, want the fixed ambiguous answer", tara.CodeOf(err))
		}
	})

	t.Run("duplicate JSON keys are ambiguous before map decoding", func(t *testing.T) {
		entryRaw, err := json.Marshal(syntheticContact(5002, 7001, "Synthetic Family Clinic", "2026-12-10T08:00:00Z", "PATIENT"))
		if err != nil {
			t.Fatal("could not build synthetic contact")
		}
		entry := string(entryRaw)
		duplicateTop := `{"eContacts":[],"eContacts":[` + entry + `]}`
		duplicatedID := strings.Replace(entry, `"id":5002`, `"id":5002,"id":5002`, 1)
		if duplicatedID == entry {
			t.Fatal("could not build a duplicate-id contact fixture")
		}
		duplicateContact := contactsBody(t, json.RawMessage(duplicatedID))
		for _, body := range []string{duplicateTop, duplicateContact} {
			c := scriptedResponses(t,
				parsedOK(fixtureConfig(t, "self")),
				parsedOK(body),
			)
			if _, err := svc.memberContact(context.Background(), toolOp(c, owner), "5002"); err == nil {
				t.Fatal("member lookup accepted duplicate JSON keys as membership evidence")
			} else if tara.CodeOf(err) != tara.CodeUpstream || err.Error() != "upstream_failure: ambiguous answer" {
				t.Errorf("duplicate JSON key error code = %q, want the fixed ambiguous answer", tara.CodeOf(err))
			}
		}
	})

	t.Run("a scan that never reaches a short page reports the fixed scan limit", func(t *testing.T) {
		var requests int
		c := &contactClient{next: func(req tara.Request) (*tara.Response, error) {
			requests++
			if req.Endpoint == configRoute {
				return parsedOK(fixtureConfig(t, "self")), nil
			}
			if req.Endpoint != "e-contacts" {
				return nil, errors.New("unexpected endpoint")
			}
			page, _ := strconv.Atoi(req.Query.Get("page"))
			entries := make([]any, maxContactPageSize)
			for i := range entries {
				id := int64(page*maxContactPageSize + i + 1)
				entries[i] = syntheticContact(id, 7001, "Synthetic Family Clinic", "2026-12-10T08:00:00Z", nil)
			}
			return parsedOK(contactsBody(t, entries...)), nil
		}}
		if _, err := svc.memberContact(context.Background(), toolOp(c, owner), "999999"); err == nil {
			t.Fatal("member lookup accepted an unbounded incomplete scan")
		} else if tara.CodeOf(err) != tara.CodeUpstream || err.Error() != "upstream_failure: result too large" {
			t.Errorf("incomplete scan error code = %q, want the fixed scan-limit error", tara.CodeOf(err))
		}
		wantRequests := 1 + maxContactScanPages
		if requests != wantRequests {
			t.Errorf("incomplete scan sent %d request(s), want bounded %d", requests, wantRequests)
		}
	})
}

// TestLiveOmittedFields checks the live shapes measured 2026-12-20: closed
// conversations omit waitingFor, INFO actions omit question, and timeline
// points may omit text and files. Each absent key reads as null or empty.
func TestLiveOmittedFields(t *testing.T) {
	body := editedContactsFixture(t, func(entries []any) {
		for _, e := range entries {
			ct := e.(map[string]any)
			if ct["status"] == "COMPLETED" {
				delete(ct, "waitingFor")
			}
			for _, a := range ct["actions"].([]any) {
				if a.(map[string]any)["type"] == "INFO" {
					delete(a.(map[string]any), "question")
				}
			}
		}
	})
	cts, err := parseContactsPage([]byte(body), 20)
	if err != nil || len(cts) == 0 {
		t.Fatalf("contacts without waitingFor/question: err=%v", err)
	}
	for _, ct := range cts {
		if ct.WaitingFor != nil && *ct.WaitingFor != "PATIENT" {
			t.Error("an omitted waitingFor did not read as null")
		}
	}
	if _, err := parseContactsPage([]byte(strings.Replace(body, `"feedbackNeeded"`, `"feedbackNeededX"`, 1)), 20); err == nil {
		t.Error("a missing required field is still refused")
	}
	// An open conversation and a non-INFO action keep the strict rule.
	strict := editedContactsFixture(t, func(entries []any) {
		for _, e := range entries {
			if ct := e.(map[string]any); ct["status"] == "SUBMITTED" {
				delete(ct, "waitingFor")
			}
		}
	})
	if _, err := parseContactsPage([]byte(strict), 20); err == nil {
		t.Error("a SUBMITTED conversation without waitingFor was accepted")
	}
	inquiry := editedContactsFixture(t, func(entries []any) {
		for _, e := range entries {
			for _, a := range e.(map[string]any)["actions"].([]any) {
				if a.(map[string]any)["type"] != "INFO" {
					delete(a.(map[string]any), "question")
				}
			}
		}
	})
	if inquiry != editedContactsFixture(t, func([]any) {}) {
		if _, err := parseContactsPage([]byte(inquiry), 20); err == nil {
			t.Error("a non-INFO action without question was accepted")
		}
	}

	tl := editedTimelineFixture(t, "waiting_inquiry", func(doc map[string]any) {
		for _, p := range doc["timelinePoints"].([]any) {
			delete(p.(map[string]any), "files")
		}
		delete(doc["timelinePoints"].([]any)[0].(map[string]any), "text")
	})
	var member contact
	for _, ct := range cts {
		if ct.ID == 5002 {
			member = ct
		}
	}
	if _, err := parseTimelineAnswer([]byte(tl), member); err != nil {
		t.Fatalf("timeline without text/files: err=%v", err)
	}
}

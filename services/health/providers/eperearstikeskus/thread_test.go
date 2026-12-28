package eperearstikeskus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

type threadMessageView struct {
	ID               string `json:"id"`
	Sender           string `json:"sender"`
	InsertTime       string `json:"insertTime"`
	SendTime         string `json:"sendTime"`
	Subject          string `json:"subject"`
	Text             string `json:"text"`
	AttachmentsExist bool   `json:"attachmentsExist"`
	Status           string `json:"status"`
}

type conversationResultView struct {
	ThreadID       string              `json:"threadId"`
	LatestID       string              `json:"latestId"`
	Items          []threadMessageView `json:"items"`
	Total          int                 `json:"total"`
	Offset         int                 `json:"offset"`
	Complete       bool                `json:"complete"`
	ThreadComplete bool                `json:"threadComplete"`
	NextOffset     *int                `json:"next_offset"`
	PlatformOnly   bool                `json:"platformOnly"`
}

func callConversation(t testing.TB, client tara.Client, args string) (any, error) {
	t.Helper()
	owner := ownerActor()
	return callConversationAs(t, client, owner, owner, args)
}

func callConversationAs(t testing.TB, client tara.Client, subject, principal tara.Actor, args string) (any, error) {
	t.Helper()
	svc := newService("")
	tool, ok := service.FindTool(svc.Tools(), "conversation")
	if !ok {
		t.Fatal("conversation tool is not registered")
	}
	op := &tara.Op{Client: client, Subject: subject, Principal: principal}
	return tool.Handler(context.Background(), op, json.RawMessage(args))
}

func decodeConversationResult(t testing.TB, got any) (conversationResultView, string) {
	t.Helper()
	if got == nil {
		t.Fatal("conversation returned no result")
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal("conversation result does not marshal")
	}
	var out conversationResultView
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal("conversation result has the wrong shape")
	}
	return out, string(raw)
}

func fetchDetailRequestID(t testing.TB, body []byte) string {
	t.Helper()
	var doc struct {
		Filter struct {
			Element []json.RawMessage `json:"element"`
		} `json:"filter"`
		Pagination struct {
			Limit  int `json:"limit"`
			Offset int `json:"offset"`
		} `json:"pagination"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal("detail fetch body is not JSON")
	}
	if len(doc.Filter.Element) != 2 {
		t.Fatal("detail fetch body does not have the detail filter")
	}
	name, value, ok := parseFetchFieldElement(doc.Filter.Element[0])
	if !ok || name != "Message.id" || !positiveDecimal(value) {
		t.Fatal("detail fetch body does not filter by a positive Message.id")
	}
	if doc.Pagination.Limit != 1 || doc.Pagination.Offset != 0 {
		t.Fatal("detail fetch body does not use limit 1 offset 0")
	}
	return value
}

func detailRequestIDs(c *listTestClient) []string {
	var out []string
	for _, req := range fetchRequestsOf(c) {
		kind, _, _ := parseFetchForTest(c.t, req.Body)
		if kind == fetchDetail {
			out = append(out, fetchDetailRequestID(c.t, req.Body))
		}
	}
	return out
}

func threadChainRows(t testing.TB) (inbound, outbound []map[string]any, byID map[string]map[string]any) {
	t.Helper()
	rootID := int64(910001)
	root := makeRow(t, codesA, rowSpec{
		id: 910001, at: "2026-03-01T09:00:00.000+0000",
		subject: "Synthetic subject A", content: "Synthetic question text one.",
		outbound: true, status: codesA.statusDone,
	})
	reply2 := makeRow(t, codesA, rowSpec{
		id: 910002, at: "2026-03-02T09:00:00.000+0000",
		subject: "Synthetic subject A", content: "Synthetic answer text two.",
		status: codesA.statusDone, master: &rootID,
	})
	reply2["messageSendTime"] = "2026-03-02T10:30:00.000+0000"
	reply3 := makeRow(t, codesA, rowSpec{
		id: 910003, at: "2026-03-03T09:00:00.000+0000",
		subject: "Synthetic subject A", content: "Synthetic follow-up text three.",
		outbound: true, status: codesA.statusNew, master: &rootID,
	})
	reply4 := makeRow(t, codesA, rowSpec{
		id: 910004, at: "2026-03-05T09:00:00.000+0000",
		subject: "Synthetic subject A", content: "Synthetic answer text four.",
		status: codesA.statusIn, master: &rootID, threadTop: true,
	})
	other := makeRow(t, codesA, rowSpec{
		id: 910010, at: "2026-03-04T09:00:00.000+0000",
		subject: "Synthetic subject B", content: "Synthetic doctor notice text.",
		status: codesA.statusIn, threadTop: true,
	})
	inbound = []map[string]any{reply4, other, reply2}
	outbound = []map[string]any{reply3, root}
	byID = map[string]map[string]any{
		"910001": root, "910002": reply2, "910003": reply3, "910004": reply4, "910010": other,
	}
	return inbound, outbound, byID
}

func serveThread(t testing.TB, inbound, outbound []map[string]any, byID map[string]map[string]any, detail func(id string, row map[string]any) (int, []byte)) *listTestClient {
	t.Helper()
	return newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
		switch kind {
		case fetchInbound:
			return http.StatusOK, pageRows(t, inbound, limit, offset)
		case fetchOutbound:
			return http.StatusOK, pageRows(t, outbound, limit, offset)
		case fetchDetail:
			id := fetchDetailRequestID(t, body)
			row, ok := byID[id]
			if !ok {
				t.Fatalf("detail request was sent for an unproved id %s", id)
			}
			if detail != nil {
				return detail(id, row)
			}
			return http.StatusOK, acceptedItemsBody(t, limit, offset, []map[string]any{row})
		default:
			t.Fatalf("unexpected fetch kind %d", kind)
			return 0, nil
		}
	})
}

func TestThreadChain(t *testing.T) {
	inbound, outbound, byID := threadChainRows(t)
	client := serveThread(t, inbound, outbound, byID, nil)
	got, err := callConversation(t, client, `{"thread_id":"910001"}`)
	if err != nil {
		t.Fatalf("conversation returned an error: %v", err)
	}
	out, raw := decodeConversationResult(t, got)
	if out.ThreadID != "910001" || out.LatestID != "910004" || out.Total != 4 ||
		out.Offset != 0 || !out.Complete || out.ThreadComplete || out.NextOffset != nil || !out.PlatformOnly {
		t.Fatalf("conversation envelope = %+v", out)
	}
	want := []threadMessageView{
		{ID: "910001", Sender: "patient", InsertTime: "2026-03-01T09:00:00.000+0000",
			SendTime: "2026-03-01T09:00:00.000+0000", Subject: "Synthetic subject A",
			Text: "Synthetic question text one.", Status: "COMPLETED"},
		{ID: "910002", Sender: "hcp", InsertTime: "2026-03-02T09:00:00.000+0000",
			SendTime: "2026-03-02T10:30:00.000+0000", Subject: "Synthetic subject A",
			Text: "Synthetic answer text two.", Status: "COMPLETED"},
		{ID: "910003", Sender: "patient", InsertTime: "2026-03-03T09:00:00.000+0000",
			SendTime: "2026-03-03T09:00:00.000+0000", Subject: "Synthetic subject A",
			Text: "Synthetic follow-up text three.", Status: "NEW"},
		{ID: "910004", Sender: "hcp", InsertTime: "2026-03-05T09:00:00.000+0000",
			SendTime: "2026-03-05T09:00:00.000+0000", Subject: "Synthetic subject A",
			Text: "Synthetic answer text four.", Status: "IN_PROGRESS"},
	}
	if !reflect.DeepEqual(out.Items, want) {
		t.Fatalf("conversation items = %+v, want %+v", out.Items, want)
	}
	for _, marker := range []string{
		testOwnerCode, "39001010000", `"sentByPerson"`, `"sentToPerson"`, `"masterMessage"`,
		`"typeCode"`, `"attachmentList"`, `"insertedBy"`, "personalCode",
		"Test Doctor", "Test Patient",
	} {
		if strings.Contains(raw, marker) {
			t.Fatalf("conversation output carried forbidden value or key %q", marker)
		}
	}
	if len(client.requests) != 5 {
		t.Fatalf("made %d request(s), want context, classificators, inbound, outbound and detail", len(client.requests))
	}
	if client.requests[0].Endpoint != contextEndpoint ||
		client.requests[1].Endpoint != classificatorsEndpoint ||
		client.requests[2].Endpoint != fetchEndpoint ||
		client.requests[3].Endpoint != fetchEndpoint ||
		client.requests[4].Endpoint != fetchEndpoint {
		t.Fatal("request order is not context, classificators, inbound, outbound, detail")
	}
	ids := detailRequestIDs(client)
	if len(ids) != 1 || ids[0] != "910004" {
		t.Fatalf("detail requests = %v, want only the proved latest id 910004", ids)
	}

	t.Run("pagination keeps the whole-thread latest id and remains incomplete", func(t *testing.T) {
		client := serveThread(t, inbound, outbound, byID, nil)
		got, err := callConversation(t, client, `{"thread_id":"910001","limit":2,"offset":1}`)
		if err != nil {
			t.Fatalf("paged conversation returned an error: %v", err)
		}
		out, _ := decodeConversationResult(t, got)
		if out.Total != 4 || out.Offset != 1 || len(out.Items) != 2 || out.Complete ||
			out.NextOffset == nil || *out.NextOffset != 3 || out.ThreadComplete ||
			out.LatestID != "910004" || out.Items[0].ID != "910002" || out.Items[1].ID != "910003" {
			t.Fatalf("paged conversation = %+v", out)
		}
	})

	t.Run("last page is complete but the thread is still reported incomplete", func(t *testing.T) {
		client := serveThread(t, inbound, outbound, byID, nil)
		got, err := callConversation(t, client, `{"thread_id":"910001","limit":2,"offset":2}`)
		if err != nil {
			t.Fatalf("last-page conversation returned an error: %v", err)
		}
		out, _ := decodeConversationResult(t, got)
		if out.Total != 4 || out.Offset != 2 || len(out.Items) != 2 || !out.Complete ||
			out.NextOffset != nil || out.ThreadComplete || out.LatestID != "910004" {
			t.Fatalf("last-page conversation = %+v", out)
		}
	})

	t.Run("detail totalCount one is accepted", func(t *testing.T) {
		client := serveThread(t, inbound, outbound, byID, func(id string, row map[string]any) (int, []byte) {
			return http.StatusOK, acceptedItemsBodyTotals(t, 1, 0, nil, 1, []map[string]any{row})
		})
		got, err := callConversation(t, client, `{"thread_id":"910001"}`)
		if err != nil {
			t.Fatalf("detail totalCount one returned an error: %v", err)
		}
		out, _ := decodeConversationResult(t, got)
		if out.LatestID != "910004" || len(out.Items) != 4 {
			t.Fatalf("detail totalCount one conversation = %+v", out)
		}
	})

	t.Run("attachments are reported only as existing", func(t *testing.T) {
		row := makeRow(t, codesA, rowSpec{
			id: 931001, at: "2026-03-01T09:00:00.000+0000",
			outbound: true, status: codesA.statusDone, threadTop: true,
		})
		row["attachmentsExist"] = true
		row["attachmentList"] = []any{
			map[string]any{"type": "attachment", "id": 1, "name": "SENSITIVE-ATTACHMENT-NAME",
				"url": "https://synthetic.invalid/file"},
		}
		rows := map[string]map[string]any{"931001": row}
		client := serveThread(t, []map[string]any{}, []map[string]any{row}, rows, nil)
		got, err := callConversation(t, client, `{"thread_id":"931001"}`)
		if err != nil {
			t.Fatalf("attachment conversation returned an error: %v", err)
		}
		out, raw := decodeConversationResult(t, got)
		if len(out.Items) != 1 || !out.Items[0].AttachmentsExist || out.LatestID != "931001" {
			t.Fatalf("attachment conversation = %+v", out)
		}
		for _, marker := range []string{"SENSITIVE-ATTACHMENT-NAME", "attachmentList", "synthetic.invalid"} {
			if strings.Contains(raw, marker) {
				t.Fatalf("attachment output carried %q", marker)
			}
		}
	})
}

func TestThreadIncomplete(t *testing.T) {
	t.Run("short final page still does not claim thread completeness", func(t *testing.T) {
		root := makeRow(t, codesA, rowSpec{
			id: 941001, at: "2026-03-01T09:00:00.000+0000",
			status: codesA.statusIn, threadTop: true,
		})
		rows := map[string]map[string]any{"941001": root}
		client := serveThread(t, []map[string]any{root}, []map[string]any{}, rows, nil)
		got, err := callConversation(t, client, `{"thread_id":"941001"}`)
		if err != nil {
			t.Fatalf("short-page conversation returned an error: %v", err)
		}
		out, _ := decodeConversationResult(t, got)
		if out.Total != 1 || len(out.Items) != 1 || !out.Complete || out.ThreadComplete ||
			out.LatestID != "941001" {
			t.Fatalf("short-page conversation = %+v", out)
		}
		inboundPages := 0
		for _, req := range fetchRequestsOf(client) {
			kind, _, _ := parseFetchForTest(t, req.Body)
			if kind == fetchInbound {
				inboundPages++
			}
		}
		if inboundPages != 1 {
			t.Fatalf("short-page scan made %d inbound request(s), want 1", inboundPages)
		}
	})

	t.Run("empty final page still does not claim thread completeness", func(t *testing.T) {
		rootID := int64(942001)
		root := makeRow(t, codesA, rowSpec{
			id: 942001, at: "2026-03-01T09:00:00.000+0000",
			outbound: true, status: codesA.statusDone,
		})
		var inbound []map[string]any
		byID := map[string]map[string]any{"942001": root}
		for i := 0; i < listFetchPageSize; i++ {
			id := int64(942101 + i)
			at := fmt.Sprintf("2026-03-%02dT09:00:00.000+0000", i+2)
			row := makeRow(t, codesA, rowSpec{
				id: id, at: at, status: codesA.statusIn, master: &rootID,
				threadTop: i == listFetchPageSize-1,
			})
			inbound = append([]map[string]any{row}, inbound...)
			byID[strconv.FormatInt(id, 10)] = row
		}
		client := serveThread(t, inbound, []map[string]any{root}, byID, nil)
		got, err := callConversation(t, client, `{"thread_id":"942001","limit":25}`)
		if err != nil {
			t.Fatalf("empty-final-page conversation returned an error: %v", err)
		}
		out, _ := decodeConversationResult(t, got)
		if out.Total != listFetchPageSize+1 || len(out.Items) != listFetchPageSize+1 ||
			!out.Complete || out.ThreadComplete || out.LatestID != "942110" {
			t.Fatalf("empty-final-page conversation = %+v", out)
		}
		var inboundOffsets []int
		for _, req := range fetchRequestsOf(client) {
			kind, _, offset := parseFetchForTest(t, req.Body)
			if kind == fetchInbound {
				inboundOffsets = append(inboundOffsets, offset)
			}
		}
		if !reflect.DeepEqual(inboundOffsets, []int{0, listFetchPageSize}) {
			t.Fatalf("inbound offsets = %v, want [0 %d]", inboundOffsets, listFetchPageSize)
		}
	})

	t.Run("malformed detail row gives an error and no partial thread", func(t *testing.T) {
		inbound, outbound, byID := threadChainRows(t)
		client := serveThread(t, inbound, outbound, byID, func(id string, row map[string]any) (int, []byte) {
			bad := cloneJSONMap(t, row)
			bad["subject"] = map[string]any{"unexpected": "SENSITIVE-SUBJECT-MARKER"}
			bad["content"] = "SENSITIVE-CONTENT-MARKER"
			return http.StatusOK, acceptedItemsBody(t, 1, 0, []map[string]any{bad})
		})
		got, err := callConversation(t, client, `{"thread_id":"910001"}`)
		if got != nil {
			t.Fatal("malformed detail returned a partial thread")
		}
		if !errors.Is(err, errUnreadableAnswer) || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("malformed detail error = %v, want fixed unreadable answer", err)
		}
		for _, marker := range []string{"SENSITIVE-SUBJECT-MARKER", "SENSITIVE-CONTENT-MARKER", "Synthetic"} {
			if strings.Contains(err.Error(), marker) {
				t.Fatalf("malformed detail error carried %q", marker)
			}
		}
		ids := detailRequestIDs(client)
		if len(ids) != 1 || ids[0] != "910004" {
			t.Fatalf("malformed detail requests = %v, want one proved id", ids)
		}
	})

	t.Run("contradictory detail rows give an error and no partial thread", func(t *testing.T) {
		cases := []struct {
			name   string
			detail func(t *testing.T, row map[string]any, byID map[string]map[string]any) (int, []byte)
		}{
			{"wrong id", func(t *testing.T, row map[string]any, byID map[string]map[string]any) (int, []byte) {
				return http.StatusOK, acceptedItemsBody(t, 1, 0, []map[string]any{byID["910002"]})
			}},
			{"changed text", func(t *testing.T, row map[string]any, byID map[string]map[string]any) (int, []byte) {
				bad := cloneJSONMap(t, row)
				bad["content"] = "CONTRADICTORY-DETAIL-TEXT"
				return http.StatusOK, acceptedItemsBody(t, 1, 0, []map[string]any{bad})
			}},
			{"foreign recipient", func(t *testing.T, row map[string]any, byID map[string]map[string]any) (int, []byte) {
				bad := cloneJSONMap(t, row)
				bad["sentToPersonId"] = int64(500999)
				bad["sentToPerson"] = map[string]any{
					"type": "person", "id": int64(500999), "firstName": "Other", "lastName": "Person",
				}
				return http.StatusOK, acceptedItemsBody(t, 1, 0, []map[string]any{bad})
			}},
			{"changed master link", func(t *testing.T, row map[string]any, byID map[string]map[string]any) (int, []byte) {
				bad := cloneJSONMap(t, row)
				bad["masterMessageId"] = nil
				bad["masterMessage"] = nil
				return http.StatusOK, acceptedItemsBody(t, 1, 0, []map[string]any{bad})
			}},
			{"changed type code", func(t *testing.T, row map[string]any, byID map[string]map[string]any) (int, []byte) {
				bad := cloneJSONMap(t, row)
				bad["typeCodeId"] = int64(103)
				bad["typeCode"] = map[string]any{"type": "classificatorCode", "id": int64(103), "code": "PRESCRIPTION"}
				return http.StatusOK, acceptedItemsBody(t, 1, 0, []map[string]any{bad})
			}},
			{"changed register id", func(t *testing.T, row map[string]any, byID map[string]map[string]any) (int, []byte) {
				bad := cloneJSONMap(t, row)
				bad["registerId"] = int64(700002)
				return http.StatusOK, acceptedItemsBody(t, 1, 0, []map[string]any{bad})
			}},
			{"changed cross communication flag", func(t *testing.T, row map[string]any, byID map[string]map[string]any) (int, []byte) {
				bad := cloneJSONMap(t, row)
				bad["crossCommunicationStatus"] = true
				return http.StatusOK, acceptedItemsBody(t, 1, 0, []map[string]any{bad})
			}},
			{"changed ordered service", func(t *testing.T, row map[string]any, byID map[string]map[string]any) (int, []byte) {
				bad := cloneJSONMap(t, row)
				bad["orderedServiceId"] = int64(760001)
				return http.StatusOK, acceptedItemsBody(t, 1, 0, []map[string]any{bad})
			}},
			{"changed prescription status", func(t *testing.T, row map[string]any, byID map[string]map[string]any) (int, []byte) {
				bad := cloneJSONMap(t, row)
				bad["prescriptionStatusId"] = int64(760002)
				return http.StatusOK, acceptedItemsBody(t, 1, 0, []map[string]any{bad})
			}},
			{"changed required test", func(t *testing.T, row map[string]any, byID map[string]map[string]any) (int, []byte) {
				bad := cloneJSONMap(t, row)
				bad["requiredTestId"] = int64(770001)
				return http.StatusOK, acceptedItemsBody(t, 1, 0, []map[string]any{bad})
			}},
			{"changed inserted by", func(t *testing.T, row map[string]any, byID map[string]map[string]any) (int, []byte) {
				bad := cloneJSONMap(t, row)
				bad["insertedBy"] = map[string]any{"type": "person", "id": int64(99)}
				return http.StatusOK, acceptedItemsBody(t, 1, 0, []map[string]any{bad})
			}},
			{"changed attachment list", func(t *testing.T, row map[string]any, byID map[string]map[string]any) (int, []byte) {
				bad := cloneJSONMap(t, row)
				bad["attachmentsExist"] = true
				bad["attachmentList"] = []any{map[string]any{"type": "attachment", "id": int64(1)}}
				return http.StatusOK, acceptedItemsBody(t, 1, 0, []map[string]any{bad})
			}},
			{"changed master subject", func(t *testing.T, row map[string]any, byID map[string]map[string]any) (int, []byte) {
				bad := cloneJSONMap(t, row)
				master := bad["masterMessage"].(map[string]any)
				master["subject"] = "CONTRADICTORY-MASTER-SUBJECT"
				return http.StatusOK, acceptedItemsBody(t, 1, 0, []map[string]any{bad})
			}},
			{"malformed master subject", func(t *testing.T, row map[string]any, byID map[string]map[string]any) (int, []byte) {
				bad := cloneJSONMap(t, row)
				master := bad["masterMessage"].(map[string]any)
				master["subject"] = map[string]any{"unexpected": "SENSITIVE-SUBJECT-MARKER"}
				return http.StatusOK, acceptedItemsBody(t, 1, 0, []map[string]any{bad})
			}},
			{"multiple detail matches total", func(t *testing.T, row map[string]any, byID map[string]map[string]any) (int, []byte) {
				return http.StatusOK, acceptedItemsBodyTotals(t, 1, 0, nil, 2, []map[string]any{row})
			}},
			{"missing detail row", func(t *testing.T, row map[string]any, byID map[string]map[string]any) (int, []byte) {
				return http.StatusOK, acceptedItemsBody(t, 1, 0, []map[string]any{})
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				inbound, outbound, byID := threadChainRows(t)
				client := serveThread(t, inbound, outbound, byID, func(id string, row map[string]any) (int, []byte) {
					return tc.detail(t, row, byID)
				})
				got, err := callConversation(t, client, `{"thread_id":"910001"}`)
				if got != nil {
					t.Fatal("contradictory detail returned a partial thread")
				}
				if !errors.Is(err, errUnreadableAnswer) || tara.CodeOf(err) != tara.CodeUpstream {
					t.Fatalf("contradictory detail error = %v, want fixed unreadable answer", err)
				}
				for _, marker := range []string{"CONTRADICTORY-DETAIL-TEXT", "Synthetic", "500999",
					"CONTRADICTORY-MASTER-SUBJECT", "SENSITIVE-SUBJECT-MARKER"} {
					if strings.Contains(err.Error(), marker) {
						t.Fatalf("contradictory detail error carried %q", marker)
					}
				}
				if ids := detailRequestIDs(client); len(ids) != 1 || ids[0] != "910004" {
					t.Fatalf("detail requests = %v, want only the proved id", ids)
				}
			})
		}
	})

	t.Run("changed attachment id with both flags true is refused", func(t *testing.T) {
		row := makeRow(t, codesA, rowSpec{
			id: 946001, at: "2026-03-01T09:00:00.000+0000",
			status: codesA.statusIn, threadTop: true,
		})
		row["attachmentsExist"] = true
		row["attachmentList"] = []any{map[string]any{"type": "attachment", "id": int64(1)}}
		rows := map[string]map[string]any{"946001": row}
		client := serveThread(t, []map[string]any{row}, []map[string]any{}, rows,
			func(id string, row map[string]any) (int, []byte) {
				bad := cloneJSONMap(t, row)
				bad["attachmentList"] = []any{map[string]any{"type": "attachment", "id": int64(2)}}
				return http.StatusOK, acceptedItemsBody(t, 1, 0, []map[string]any{bad})
			})
		got, err := callConversation(t, client, `{"thread_id":"946001"}`)
		if got != nil {
			t.Fatal("changed attachment id returned a partial thread")
		}
		if !errors.Is(err, errUnreadableAnswer) || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("changed attachment id error = %v, want fixed unreadable answer", err)
		}
		if ids := detailRequestIDs(client); len(ids) != 1 || ids[0] != "946001" {
			t.Fatalf("changed attachment id detail requests = %v", ids)
		}
	})

	t.Run("embedded root subject contradicting visible root is refused", func(t *testing.T) {
		rootID := int64(947001)
		root := makeRow(t, codesA, rowSpec{
			id: 947001, at: "2026-03-01T09:00:00.000+0000",
			subject: "Synthetic root subject", outbound: true, status: codesA.statusDone,
		})
		reply := makeRow(t, codesA, rowSpec{
			id: 947002, at: "2026-03-02T09:00:00.000+0000",
			subject: "Synthetic root subject", status: codesA.statusIn,
			master: &rootID, threadTop: true,
		})
		reply["masterMessage"].(map[string]any)["subject"] = "Synthetic other subject"
		client := serveThread(t, []map[string]any{reply}, []map[string]any{root},
			map[string]map[string]any{}, nil)
		got, err := callConversation(t, client, `{"thread_id":"947001"}`)
		if got != nil || !errors.Is(err, errUnreadableAnswer) || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("contradictory root subject result = %v, err = %v, want fixed unreadable answer", got, err)
		}
		if strings.Contains(err.Error(), "Synthetic other subject") || strings.Contains(err.Error(), "Synthetic root subject") {
			t.Fatal("contradictory root subject error carried portal text")
		}
		if ids := detailRequestIDs(client); len(ids) != 0 {
			t.Fatalf("contradictory root subject sent detail request(s) %v", ids)
		}
	})

	t.Run("nested reply graph is refused before any detail request", func(t *testing.T) {
		rootID := int64(948001)
		middleID := int64(948002)
		root := makeRow(t, codesA, rowSpec{
			id: 948001, at: "2026-03-01T09:00:00.000+0000",
			outbound: true, status: codesA.statusDone,
		})
		middle := makeRow(t, codesA, rowSpec{
			id: 948002, at: "2026-03-02T09:00:00.000+0000",
			status: codesA.statusIn, master: &rootID, threadTop: true,
		})
		nested := makeRow(t, codesA, rowSpec{
			id: 948003, at: "2026-03-03T09:00:00.000+0000",
			status: codesA.statusIn, master: &middleID,
		})
		client := serveThread(t, []map[string]any{nested, middle}, []map[string]any{root},
			map[string]map[string]any{}, func(id string, row map[string]any) (int, []byte) {
				t.Fatal("nested reply graph sent a detail request")
				return 0, nil
			})
		got, err := callConversation(t, client, `{"thread_id":"948001"}`)
		if got != nil || !errors.Is(err, errUnreadableAnswer) || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("nested reply graph result = %v, err = %v, want fixed unreadable answer", got, err)
		}
		if ids := detailRequestIDs(client); len(ids) != 0 {
			t.Fatalf("nested reply graph sent detail request(s) %v", ids)
		}
	})

	t.Run("missing root row is refused without a detail request", func(t *testing.T) {
		rootID := int64(943001)
		reply := makeRow(t, codesA, rowSpec{
			id: 943002, at: "2026-03-02T09:00:00.000+0000",
			status: codesA.statusIn, master: &rootID, threadTop: true,
		})
		client := serveThread(t, []map[string]any{reply}, []map[string]any{}, map[string]map[string]any{}, nil)
		got, err := callConversation(t, client, `{"thread_id":"943001"}`)
		if got != nil || !errors.Is(err, errUnreadableAnswer) || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("missing root result = %v, err = %v, want fixed unreadable answer", got, err)
		}
		if ids := detailRequestIDs(client); len(ids) != 0 {
			t.Fatalf("missing root sent detail request(s) %v", ids)
		}
	})

	t.Run("contradictory thread top is refused without a detail request", func(t *testing.T) {
		rootID := int64(944001)
		root := makeRow(t, codesA, rowSpec{
			id: 944001, at: "2026-03-01T09:00:00.000+0000",
			outbound: true, status: codesA.statusDone,
		})
		reply := makeRow(t, codesA, rowSpec{
			id: 944002, at: "2026-03-02T09:00:00.000+0000",
			status: codesA.statusIn, master: &rootID,
		})
		client := serveThread(t, []map[string]any{reply}, []map[string]any{root},
			map[string]map[string]any{}, nil)
		got, err := callConversation(t, client, `{"thread_id":"944001"}`)
		if got != nil || !errors.Is(err, errUnreadableAnswer) || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("contradictory top result = %v, err = %v, want fixed unreadable answer", got, err)
		}
		if ids := detailRequestIDs(client); len(ids) != 0 {
			t.Fatalf("contradictory top sent detail request(s) %v", ids)
		}
	})
}

func TestConversationStreamTotals(t *testing.T) {
	rows := make([]map[string]any, 0, listFetchPageSize)
	for i := 0; i < listFetchPageSize; i++ {
		rows = append(rows, makeRow(t, codesA, rowSpec{
			id: int64(991000 + i), at: "2026-03-05T09:00:00.000+0000",
			status: codesA.statusIn, threadTop: true,
		}))
	}
	client := newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
		switch kind {
		case fetchInbound:
			if offset == 0 {
				return http.StatusOK, acceptedItemsBodyTotals(t, limit, offset, nil, 12, rows)
			}
			return http.StatusOK, acceptedItemsBodyTotals(t, limit, offset, nil, 10, []map[string]any{})
		case fetchOutbound:
			return http.StatusOK, acceptedItemsBody(t, limit, offset, []map[string]any{})
		case fetchDetail:
			if id := fetchDetailRequestID(t, body); id != "991000" {
				t.Fatalf("unexpected detail request for %s", id)
			}
			return http.StatusOK, acceptedItemsBody(t, limit, offset, []map[string]any{rows[0]})
		default:
			t.Fatalf("unexpected fetch kind %d", kind)
			return 0, nil
		}
	})
	got, err := callConversation(t, client, `{"thread_id":"991000"}`)
	if got != nil || !errors.Is(err, errUnreadableAnswer) || tara.CodeOf(err) != tara.CodeUpstream {
		t.Fatalf("conversation changed total result = %v, err = %v, want fixed safe error and no result", got, err)
	}
	var inbound, outbound int
	for _, req := range fetchRequestsOf(client) {
		kind, _, _ := parseFetchForTest(t, req.Body)
		switch kind {
		case fetchInbound:
			inbound++
		case fetchOutbound:
			outbound++
		case fetchDetail:
			t.Fatal("conversation changed total sent a detail request")
		}
	}
	if inbound != 2 || outbound != 0 {
		t.Fatalf("conversation changed total made inbound %d outbound %d fetch request(s), want 2 and 0", inbound, outbound)
	}
}

func TestThreadOrderingAndBudget(t *testing.T) {
	t.Run("tied insert times break by ascending id", func(t *testing.T) {
		rootID := int64(952001)
		root := makeRow(t, codesA, rowSpec{
			id: 952001, at: "2026-03-01T09:00:00.000+0000",
			outbound: true, status: codesA.statusDone,
		})
		replyLow := makeRow(t, codesA, rowSpec{
			id: 952002, at: "2026-03-02T09:00:00.000+0000",
			status: codesA.statusIn, master: &rootID,
		})
		replyHigh := makeRow(t, codesA, rowSpec{
			id: 952003, at: "2026-03-02T09:00:00.000+0000",
			status: codesA.statusIn, master: &rootID, threadTop: true,
		})
		rows := map[string]map[string]any{"952001": root, "952002": replyLow, "952003": replyHigh}
		client := serveThread(t, []map[string]any{replyHigh, replyLow}, []map[string]any{root}, rows, nil)
		got, err := callConversation(t, client, `{"thread_id":"952001"}`)
		if err != nil {
			t.Fatalf("tied conversation returned an error: %v", err)
		}
		out, _ := decodeConversationResult(t, got)
		if out.LatestID != "952003" || out.Total != 3 || len(out.Items) != 3 ||
			out.Items[0].ID != "952001" || out.Items[1].ID != "952002" || out.Items[2].ID != "952003" {
			t.Fatalf("tied conversation = %+v", out)
		}
		if ids := detailRequestIDs(client); len(ids) != 1 || ids[0] != "952003" {
			t.Fatalf("tied conversation detail requests = %v", ids)
		}
	})

	t.Run("page shrinks to fit the result budget with a usable next offset", func(t *testing.T) {
		rootID := int64(953001)
		big := strings.Repeat("x", 40000)
		root := makeRow(t, codesA, rowSpec{
			id: 953001, at: "2026-03-01T09:00:00.000+0000",
			content: big, outbound: true, status: codesA.statusDone,
		})
		reply := makeRow(t, codesA, rowSpec{
			id: 953002, at: "2026-03-02T09:00:00.000+0000",
			content: big, status: codesA.statusIn, master: &rootID, threadTop: true,
		})
		rows := map[string]map[string]any{"953001": root, "953002": reply}
		inbound := []map[string]any{reply}
		outbound := []map[string]any{root}

		client := serveThread(t, inbound, outbound, rows, nil)
		got, err := callConversation(t, client, `{"thread_id":"953001","limit":2}`)
		if err != nil {
			t.Fatalf("large page returned an error: %v", err)
		}
		out, _ := decodeConversationResult(t, got)
		if out.Total != 2 || out.Offset != 0 || len(out.Items) != 1 || out.Complete ||
			out.NextOffset == nil || *out.NextOffset != 1 || out.ThreadComplete || out.LatestID != "953002" {
			t.Fatalf("large page = %+v", out)
		}

		client2 := serveThread(t, inbound, outbound, rows, nil)
		got, err = callConversation(t, client2, `{"thread_id":"953001","limit":2,"offset":1}`)
		if err != nil {
			t.Fatalf("next large page returned an error: %v", err)
		}
		next, _ := decodeConversationResult(t, got)
		if next.Total != 2 || next.Offset != 1 || len(next.Items) != 1 || !next.Complete ||
			next.NextOffset != nil || next.Items[0].ID != "953002" {
			t.Fatalf("next large page = %+v", next)
		}
	})

	t.Run("oversized single message returns a safe error without text", func(t *testing.T) {
		row := makeRow(t, codesA, rowSpec{
			id: 954001, at: "2026-03-01T09:00:00.000+0000",
			content: strings.Repeat("y", tara.ResultLimit), status: codesA.statusIn, threadTop: true,
		})
		rows := map[string]map[string]any{"954001": row}
		client := serveThread(t, []map[string]any{row}, []map[string]any{}, rows, nil)
		got, err := callConversation(t, client, `{"thread_id":"954001"}`)
		if got != nil {
			t.Fatal("oversized message returned a result")
		}
		if !errors.Is(err, errConversationItemTooLarge) || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("oversized message error = %v, want fixed item-too-large error", err)
		}
		if strings.Contains(err.Error(), "yyyyy") || strings.Contains(err.Error(), "Synthetic") {
			t.Fatal("oversized message error carried portal text")
		}
	})
}

func TestMessageRowValidation(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"malformed send time", func(row map[string]any) {
			row["messageSendTime"] = "not-a-time"
		}},
		{"attachment flag true with empty list", func(row map[string]any) {
			row["attachmentsExist"] = true
			row["attachmentList"] = []any{}
		}},
		{"attachment flag false with non-empty list", func(row map[string]any) {
			row["attachmentsExist"] = false
			row["attachmentList"] = []any{map[string]any{
				"type": "attachment", "id": int64(1), "name": "SENSITIVE-ATTACHMENT-NAME",
			}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := makeRow(t, codesA, rowSpec{
				id: 945001, at: "2026-03-01T09:00:00.000+0000",
				status: codesA.statusIn, threadTop: true,
			})
			tc.mutate(row)
			client := serveThread(t, []map[string]any{row}, []map[string]any{}, map[string]map[string]any{}, nil)
			got, err := callConversation(t, client, `{"thread_id":"945001"}`)
			if got != nil {
				t.Fatal("invalid message row returned a result")
			}
			if !errors.Is(err, errUnreadableAnswer) || tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("invalid message row error = %v, want fixed unreadable answer", err)
			}
			for _, marker := range []string{"SENSITIVE-ATTACHMENT-NAME", "not-a-time", "Synthetic"} {
				if strings.Contains(err.Error(), marker) {
					t.Fatalf("invalid message row error carried %q", marker)
				}
			}
			if ids := detailRequestIDs(client); len(ids) != 0 {
				t.Fatalf("invalid message row sent detail request(s) %v", ids)
			}
		})
	}
}

func TestForeignThreadDenied(t *testing.T) {
	inbound, outbound, byID := threadChainRows(t)
	for _, threadID := range []string{"910099", "910002"} {
		t.Run("thread "+threadID, func(t *testing.T) {
			client := serveThread(t, inbound, outbound, byID, func(id string, row map[string]any) (int, []byte) {
				t.Fatal("foreign thread sent a guessed detail request")
				return 0, nil
			})
			got, err := callConversation(t, client, `{"thread_id":"`+threadID+`"}`)
			if got != nil {
				t.Fatal("foreign thread returned a result")
			}
			if !errors.Is(err, errConversationNotFound) || tara.CodeOf(err) != tara.CodeResourceDenied {
				t.Fatalf("foreign thread error = %v, want resource denied not found", err)
			}
			for _, marker := range []string{"910001", "910004", "Synthetic", testOwnerCode} {
				if strings.Contains(err.Error(), marker) {
					t.Fatalf("foreign thread error carried %q", marker)
				}
			}
			if ids := detailRequestIDs(client); len(ids) != 0 {
				t.Fatalf("foreign thread sent detail request(s) %v", ids)
			}
		})
	}
}

func TestConversationStrictInput(t *testing.T) {
	badArgs := []string{
		`{}`,
		`{"thread_id":""}`,
		`{"thread_id":" "}`,
		`{"thread_id":" 910001"}`,
		`{"thread_id":"910001 "}`,
		`{"thread_id":"0"}`,
		`{"thread_id":"-1"}`,
		`{"thread_id":"01"}`,
		`{"thread_id":"1.5"}`,
		`{"thread_id":"abc"}`,
		`{"thread_id":"999999999999999999999999"}`,
		`{"thread_id":910001}`,
		`{"thread_id":null}`,
		`{"thread_id":"910001","extra":true}`,
		`{"thread_id":"910001","limit":0}`,
		`{"thread_id":"910001","limit":26}`,
		`{"thread_id":"910001","limit":-1}`,
		`{"thread_id":"910001","limit":null}`,
		`{"thread_id":"910001","limit":"10"}`,
		`{"thread_id":"910001","offset":-1}`,
		`{"thread_id":"910001","offset":null}`,
		`{"thread_id":"910001","offset":"0"}`,
		`{"thread_id":"910001","limit":1,"limit":2}`,
		`{"thread_id":"910001","thread_id":"910002"}`,
		`[]`,
		`not json`,
	}
	for _, args := range badArgs {
		client := newListClient(t, codesA, func(fetchKind, int, int, []byte) (int, []byte) {
			t.Fatal("invalid arguments reached the portal")
			return 0, nil
		})
		got, err := callConversation(t, client, args)
		if err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
			t.Errorf("args %s error = %v, want bad_request", args, err)
		}
		if got != nil {
			t.Errorf("args %s returned a result", args)
		}
		if len(client.requests) != 0 {
			t.Errorf("args %s sent %d request(s)", args, len(client.requests))
		}
	}

	t.Run("foreign subject is refused before classification or fetch", func(t *testing.T) {
		client := newListClient(t, codesA, func(fetchKind, int, int, []byte) (int, []byte) {
			t.Fatal("foreign subject reached data reads")
			return 0, nil
		})
		other := tara.Actor{ID: "00000000002", Kind: "person", Relation: "SELF"}
		got, err := callConversationAs(t, client, other, other, `{"thread_id":"910001"}`)
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Fatalf("foreign subject result = %v, err = %v", got, err)
		}
		if len(client.requests) != 1 || client.requests[0].Endpoint != contextEndpoint {
			t.Fatalf("foreign subject made %d request(s), want only the context check", len(client.requests))
		}
	})

	t.Run("mismatched principal is refused before any request", func(t *testing.T) {
		client := newListClient(t, codesA, func(fetchKind, int, int, []byte) (int, []byte) {
			t.Fatal("mismatched principal reached data reads")
			return 0, nil
		})
		owner := ownerActor()
		other := tara.Actor{ID: "00000000002", Kind: "person", Relation: "SELF"}
		got, err := callConversationAs(t, client, owner, other, `{"thread_id":"910001"}`)
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Fatalf("mismatched principal result = %v, err = %v", got, err)
		}
		if len(client.requests) != 0 {
			t.Fatalf("mismatched principal sent %d request(s), want none", len(client.requests))
		}
	})
}

func TestNoImplicitRead(t *testing.T) {
	inbound, outbound, byID := threadChainRows(t)
	client := serveThread(t, inbound, outbound, byID, nil)
	if _, err := callConversation(t, client, `{"thread_id":"910001"}`); err != nil {
		t.Fatalf("conversation returned an error: %v", err)
	}
	detailCount := 0
	sawContext := false
	sawClassificators := false
	for _, req := range client.requests {
		switch req.Endpoint {
		case contextEndpoint:
			if sawContext || sawClassificators {
				t.Fatal("conversation repeated or reordered the context read")
			}
			if len(req.Body) != 0 {
				t.Fatal("context read sent a body")
			}
			sawContext = true
		case classificatorsEndpoint:
			if !sawContext || sawClassificators {
				t.Fatal("classificators were read before the context or twice")
			}
			sawClassificators = true
		case fetchEndpoint:
			if !sawClassificators {
				t.Fatal("fetch ran before the classifiers read")
			}
			var doc map[string]json.RawMessage
			if err := json.Unmarshal(req.Body, &doc); err != nil {
				t.Fatal("fetch request body is not JSON")
			}
			mode, ok := decodeJSONString(doc["mode"])
			if !ok || mode != "FETCH" {
				t.Fatalf("conversation sent fetch mode %q, want FETCH only", mode)
			}
			for _, banned := range []string{`"SAVE"`, `"SAVE_PARTIAL"`, `"DELETE"`, "accept-terms"} {
				if strings.Contains(string(req.Body), banned) {
					t.Fatalf("conversation request carried forbidden mutation %q", banned)
				}
			}
			kind, _, _ := parseFetchForTest(t, req.Body)
			if kind == fetchDetail {
				detailCount++
			}
		default:
			t.Fatalf("conversation sent an unexpected endpoint %q", req.Endpoint)
		}
	}
	if !sawContext || !sawClassificators || detailCount != 1 {
		t.Fatalf("conversation read sequence context=%v classificators=%v details=%d", sawContext, sawClassificators, detailCount)
	}
	if len(client.requests) != 5 {
		t.Fatalf("conversation made %d request(s), want 5 read-only requests", len(client.requests))
	}
}

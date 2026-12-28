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

type testCodes struct {
	inDir      int64
	outDir     int64
	statusNew  int64
	statusIn   int64
	statusDone int64
	typeQuest  int64
	typeMsg    int64
}

var (
	codesA = testCodes{inDir: 111, outDir: 110, statusNew: 116, statusIn: 117, statusDone: 118, typeQuest: 101, typeMsg: 104}
	codesB = testCodes{inDir: 311, outDir: 310, statusNew: 316, statusIn: 317, statusDone: 318, typeQuest: 301, typeMsg: 304}
)

type rowSpec struct {
	id        int64
	at        string
	subject   string
	content   string
	outbound  bool
	status    int64
	sentBy    int64
	sentTo    int64
	master    *int64
	threadTop bool
	closed    bool
	archived  bool
	malformed bool
}

func cloneJSONMap(t testing.TB, in map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal("cannot clone synthetic row")
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal("cannot clone synthetic row")
	}
	return out
}

func baseMessageMap(t testing.TB) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(readTestdata(t, "thread.json"), &doc); err != nil {
		t.Fatal("thread.json is not JSON")
	}
	inboundPages := doc["inbound_pages"].([]any)
	firstPage := inboundPages[0].(map[string]any)
	body := firstPage["body"].(map[string]any)
	items := body["items"].([]any)
	return cloneJSONMap(t, items[0].(map[string]any))
}

func int64Ptr(v int64) *int64 { return &v }

func makeRow(t testing.TB, cs testCodes, spec rowSpec) map[string]any {
	t.Helper()
	row := baseMessageMap(t)
	if spec.subject == "" {
		spec.subject = "Synthetic subject"
	}
	if spec.content == "" {
		spec.content = "Synthetic content."
	}
	if spec.sentBy == 0 {
		if spec.outbound {
			spec.sentBy = testOwnerPersonID
			spec.sentTo = 500101
		} else {
			spec.sentBy = 500101
			spec.sentTo = testOwnerPersonID
		}
	}
	row["id"] = spec.id
	row["subject"] = spec.subject
	row["content"] = spec.content
	row["insertTime"] = spec.at
	row["messageSendTime"] = spec.at
	dir := cs.inDir
	if spec.outbound {
		dir = cs.outDir
	}
	row["directionCodeId"] = dir
	row["statusCodeId"] = spec.status
	row["typeCodeId"] = cs.typeQuest
	row["typeCode"] = map[string]any{"type": "classificatorCode", "id": cs.typeQuest, "code": "QUESTION"}
	row["sentByPersonId"] = spec.sentBy
	row["sentToPersonId"] = spec.sentTo
	row["sentByPerson"] = map[string]any{"type": "person", "id": spec.sentBy, "firstName": "Test", "lastName": "Sender"}
	row["sentToPerson"] = map[string]any{"type": "person", "id": spec.sentTo, "firstName": "Test", "lastName": "Receiver"}
	if spec.master == nil {
		row["masterMessageId"] = nil
		row["masterMessage"] = nil
	} else {
		row["masterMessageId"] = *spec.master
		row["masterMessage"] = map[string]any{"type": "message", "id": *spec.master, "subject": spec.subject}
	}
	row["threadTop"] = spec.threadTop
	row["threadClosed"] = spec.closed
	row["archived"] = spec.archived
	row["registerId"] = int64(700001)
	row["crossCommunicationStatus"] = false
	row["orderedServiceId"] = nil
	row["attachmentsExist"] = false
	row["attachmentList"] = []any{}
	row["prescriptionStatusId"] = nil
	row["requiredTestId"] = nil
	row["insertedBy"] = nil
	if spec.malformed {
		row["subject"] = map[string]any{"unexpected": "SENSITIVE-SUBJECT-MARKER"}
		row["content"] = "SENSITIVE-CONTENT-MARKER"
	}
	return row
}

type listTestClient struct {
	t           testing.TB
	contextBody []byte
	classBody   []byte
	fetch       func(kind fetchKind, limit, offset int, body []byte) (int, []byte)
	requests    []tara.Request
}

func (c *listTestClient) Do(ctx context.Context, req tara.Request) (*tara.Response, error) {
	c.requests = append(c.requests, req)
	switch req.Endpoint {
	case contextEndpoint:
		body := c.contextBody
		if body == nil {
			body = contextFixture(c.t, "self")
		}
		return &tara.Response{Status: http.StatusOK, Body: append([]byte(nil), body...)}, nil
	case classificatorsEndpoint:
		return &tara.Response{Status: http.StatusOK, Body: append([]byte(nil), c.classBody...)}, nil
	case fetchEndpoint:
		kind, limit, offset := parseFetchForTest(c.t, req.Body)
		status, body := c.fetch(kind, limit, offset, req.Body)
		return &tara.Response{Status: status, Body: append([]byte(nil), body...)}, nil
	default:
		return nil, tara.Errf(tara.CodeUpstream, "unexpected endpoint")
	}
}

func parseFetchForTest(t testing.TB, body []byte) (fetchKind, int, int) {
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
		t.Fatal("test fetch body is not JSON")
	}
	if len(doc.Filter.Element) == 2 {
		return fetchDetail, doc.Pagination.Limit, doc.Pagination.Offset
	}
	if len(doc.Filter.Element) != 3 {
		t.Fatal("test fetch body has an unexpected filter")
	}
	var group struct {
		Element []json.RawMessage `json:"element"`
	}
	if err := json.Unmarshal(doc.Filter.Element[1], &group); err != nil {
		t.Fatal("test fetch body has a bad and group")
	}
	if len(group.Element) == 1 {
		name, _, ok := parseFetchFieldElement(group.Element[0])
		if !ok {
			t.Fatal("test fetch body has a bad person field")
		}
		if name == "Message.sentByPersonId" {
			return fetchOutbound, doc.Pagination.Limit, doc.Pagination.Offset
		}
		return fetchInbound, doc.Pagination.Limit, doc.Pagination.Offset
	}
	return fetchInbox, doc.Pagination.Limit, doc.Pagination.Offset
}

func newListClient(t testing.TB, cs testCodes, fetcher func(kind fetchKind, limit, offset int, body []byte) (int, []byte)) *listTestClient {
	t.Helper()
	class := "classificators_session_a"
	if cs == codesB {
		class = "classificators_session_b"
	}
	return &listTestClient{
		t:         t,
		classBody: fixtureBody(t, "fetch.json", class),
		fetch:     fetcher,
	}
}

func acceptedItemsBody(t testing.TB, limit, offset int, items []map[string]any) []byte {
	t.Helper()
	return acceptedItemsBodyTotals(t, limit, offset, nil, nil, items)
}

func acceptedItemsBodyTotals(t testing.TB, limit, offset int, count, totalCount any, items []map[string]any) []byte {
	t.Helper()
	if items == nil {
		items = []map[string]any{}
	}
	return marshalJSON(t, map[string]any{
		"acknowledgment": map[string]any{"responseCode": "ACC", "acknowledgmentDetailList": nil},
		"items":          items,
		"mode":           "OK",
		"pagination": map[string]any{
			"count": count, "limit": limit, "offset": offset, "totalCount": totalCount, "useCount": false,
		},
	})
}

func pageRows(t testing.TB, rows []map[string]any, limit, offset int) []byte {
	t.Helper()
	if offset > len(rows) {
		return acceptedItemsBody(t, limit, offset, []map[string]any{})
	}
	end := offset + limit
	if end > len(rows) {
		end = len(rows)
	}
	page := append([]map[string]any(nil), rows[offset:end]...)
	if page == nil {
		page = []map[string]any{}
	}
	return acceptedItemsBody(t, limit, offset, page)
}

type conversationView struct {
	ThreadID   string `json:"threadId"`
	LatestID   string `json:"latestId"`
	Subject    string `json:"subject"`
	LatestTime string `json:"latestTime"`
	Status     string `json:"status"`
	Unread     bool   `json:"unread"`
	Archived   bool   `json:"archived"`
	Closed     bool   `json:"closed"`
}

type listResultView struct {
	Items        []conversationView `json:"items"`
	Total        int                `json:"total"`
	Offset       int                `json:"offset"`
	Complete     bool               `json:"complete"`
	NextOffset   *int               `json:"next_offset"`
	PlatformOnly bool               `json:"platformOnly"`
}

func ownerActor() tara.Actor {
	return tara.Actor{ID: testOwnerCode, Name: testOwnerName, Kind: "person", Relation: "SELF"}
}

func callConversations(t testing.TB, client tara.Client, args string) (any, error) {
	t.Helper()
	owner := ownerActor()
	return callConversationsAs(t, client, owner, owner, args)
}

func callConversationsAs(t testing.TB, client tara.Client, subject, principal tara.Actor, args string) (any, error) {
	t.Helper()
	svc := newService("")
	tool, ok := service.FindTool(svc.Tools(), "conversations")
	if !ok {
		t.Fatal("conversations tool is not registered")
	}
	op := &tara.Op{Client: client, Subject: subject, Principal: principal}
	return tool.Handler(context.Background(), op, json.RawMessage(args))
}

func decodeListResult(t testing.TB, got any) (listResultView, string) {
	t.Helper()
	if got == nil {
		t.Fatal("conversations returned no result")
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal("conversations result does not marshal")
	}
	var out listResultView
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal("conversations result has the wrong shape")
	}
	return out, string(raw)
}

func fetchRequestsOf(c *listTestClient) []tara.Request {
	var out []tara.Request
	for _, req := range c.requests {
		if req.Endpoint == fetchEndpoint {
			out = append(out, req)
		}
	}
	return out
}

func requestJSONMap(t testing.TB, body []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal("request body is not JSON")
	}
	return doc
}

func fixtureJSONMap(t testing.TB, name string) map[string]any {
	t.Helper()
	return requestJSONMap(t, fetchRequestFixture(t, name))
}

func setDirectionID(doc map[string]any, id string) {
	elements := doc["filter"].(map[string]any)["element"].([]any)
	elements[0].(map[string]any)["value"] = []any{id}
}

func TestBothDirections(t *testing.T) {
	inbound := []map[string]any{
		makeRow(t, codesB, rowSpec{id: 910004, at: "2026-03-05T09:00:00.000+0000", subject: "Synthetic subject A",
			status: codesB.statusIn, master: int64Ptr(910001), threadTop: true}),
		makeRow(t, codesB, rowSpec{id: 910010, at: "2026-03-04T09:00:00.000+0000", subject: "Synthetic subject B",
			status: codesB.statusIn, threadTop: true}),
		makeRow(t, codesB, rowSpec{id: 910050, at: "2026-03-01T12:00:00.000+0000", subject: "Synthetic subject D",
			status: codesB.statusDone, threadTop: true, archived: true}),
	}
	outbound := []map[string]any{
		makeRow(t, codesB, rowSpec{id: 910003, at: "2026-03-03T09:00:00.000+0000", subject: "Synthetic subject A",
			outbound: true, status: codesB.statusNew, master: int64Ptr(910001)}),
		makeRow(t, codesB, rowSpec{id: 910030, at: "2026-03-02T12:00:00.000+0000", subject: "Synthetic subject C",
			outbound: true, status: codesB.statusNew, threadTop: true, archived: true, closed: true}),
		makeRow(t, codesB, rowSpec{id: 910001, at: "2026-03-01T09:00:00.000+0000", subject: "Synthetic subject A",
			outbound: true, status: codesB.statusDone}),
	}
	client := newListClient(t, codesB, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
		switch kind {
		case fetchInbound:
			return http.StatusOK, pageRows(t, inbound, limit, offset)
		case fetchOutbound:
			return http.StatusOK, pageRows(t, outbound, limit, offset)
		default:
			t.Fatalf("unexpected fetch kind %d", kind)
			return 0, nil
		}
	})
	got, err := callConversations(t, client, `{}`)
	if err != nil {
		t.Fatalf("conversations returned an error: %v", err)
	}
	out, raw := decodeListResult(t, got)
	if len(out.Items) != 4 || out.Total != 4 || out.Offset != 0 || !out.Complete || out.NextOffset != nil || !out.PlatformOnly {
		t.Fatalf("conversations envelope = %+v", out)
	}
	want := []conversationView{
		{ThreadID: "910001", LatestID: "910004", Subject: "Synthetic subject A",
			LatestTime: "2026-03-05T09:00:00.000+0000", Status: "IN_PROGRESS", Unread: true},
		{ThreadID: "910010", LatestID: "910010", Subject: "Synthetic subject B",
			LatestTime: "2026-03-04T09:00:00.000+0000", Status: "IN_PROGRESS", Unread: true},
		{ThreadID: "910030", LatestID: "910030", Subject: "Synthetic subject C",
			LatestTime: "2026-03-02T12:00:00.000+0000", Status: "NEW", Unread: false, Archived: true, Closed: true},
		{ThreadID: "910050", LatestID: "910050", Subject: "Synthetic subject D",
			LatestTime: "2026-03-01T12:00:00.000+0000", Status: "COMPLETED", Unread: false, Archived: true},
	}
	if !reflect.DeepEqual(out.Items, want) {
		t.Fatalf("conversations items = %+v, want %+v", out.Items, want)
	}
	for _, marker := range []string{
		testOwnerCode, "39001010000", `"sentByPerson"`, `"sentToPerson"`, `"masterMessage"`,
		`"content"`, "Synthetic answer text", "personalCode",
	} {
		if strings.Contains(raw, marker) {
			t.Fatalf("conversations output carried forbidden value or key %q", marker)
		}
	}

	if len(client.requests) != 4 {
		t.Fatalf("made %d request(s), want context, classificators, inbound and outbound", len(client.requests))
	}
	if client.requests[0].Endpoint != contextEndpoint ||
		client.requests[1].Endpoint != classificatorsEndpoint ||
		client.requests[2].Endpoint != fetchEndpoint ||
		client.requests[3].Endpoint != fetchEndpoint {
		t.Fatal("request order is not context, classificators, inbound, outbound")
	}
	wantInbound := fixtureJSONMap(t, "request_inbound")
	setDirectionID(wantInbound, "311")
	wantOutbound := fixtureJSONMap(t, "request_outbound")
	setDirectionID(wantOutbound, "310")
	if gotMap := requestJSONMap(t, client.requests[2].Body); !reflect.DeepEqual(gotMap, wantInbound) {
		t.Fatalf("inbound request = %v, want %v", gotMap, wantInbound)
	}
	if gotMap := requestJSONMap(t, client.requests[3].Body); !reflect.DeepEqual(gotMap, wantOutbound) {
		t.Fatalf("outbound request = %v, want %v", gotMap, wantOutbound)
	}
}

func TestInboxFilters(t *testing.T) {
	inboxRow := makeRow(t, codesA, rowSpec{id: 910004, at: "2026-03-05T09:00:00.000+0000", subject: "Synthetic subject A",
		status: codesA.statusIn, master: int64Ptr(910001), threadTop: true})
	assertInboxRequests := func(t *testing.T, client *listTestClient) {
		t.Helper()
		if len(client.requests) != 3 {
			t.Fatalf("inbox made %d request(s), want context, classificators and one inbox fetch", len(client.requests))
		}
		if client.requests[0].Endpoint != contextEndpoint ||
			client.requests[1].Endpoint != classificatorsEndpoint ||
			client.requests[2].Endpoint != fetchEndpoint {
			t.Fatal("inbox request order is not context, classificators, fetch")
		}
		gotMap := requestJSONMap(t, client.requests[2].Body)
		wantMap := fixtureJSONMap(t, "request_inbox")
		if !reflect.DeepEqual(gotMap, wantMap) {
			t.Fatalf("inbox request = %v, want %v", gotMap, wantMap)
		}
		if strings.Contains(string(client.requests[2].Body), "sentByPersonId") {
			t.Fatal("inbox request carried an outbound person filter")
		}
	}

	t.Run("exact inbox request set", func(t *testing.T) {
		client := newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
			if kind != fetchInbox {
				t.Fatalf("inbox requested fetch kind %d, want only inbox", kind)
			}
			return http.StatusOK, pageRows(t, []map[string]any{inboxRow}, limit, offset)
		})
		got, err := callConversations(t, client, `{"inbox":true}`)
		if err != nil {
			t.Fatalf("inbox conversations returned an error: %v", err)
		}
		out, _ := decodeListResult(t, got)
		if len(out.Items) != 1 || out.Items[0].ThreadID != "910001" || out.Items[0].LatestID != "910004" {
			t.Fatalf("inbox conversations = %+v", out)
		}
		assertInboxRequests(t, client)
	})

	t.Run("mixed outbound row is refused safely", func(t *testing.T) {
		outbound := makeRow(t, codesA, rowSpec{id: 910030, at: "2026-03-06T09:00:00.000+0000",
			subject: "Synthetic outbound row", outbound: true, status: codesA.statusIn, threadTop: true})
		client := newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
			if kind != fetchInbox {
				t.Fatalf("inbox requested fetch kind %d, want only inbox", kind)
			}
			return http.StatusOK, pageRows(t, []map[string]any{
				inboxRow, outbound,
			}, limit, offset)
		})
		got, err := callConversations(t, client, `{"inbox":true}`)
		if got != nil || !errors.Is(err, errMessageOutsideScope) || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("mixed inbox result = %v, err = %v, want safe scope error and no result", got, err)
		}
		if strings.Contains(err.Error(), "Synthetic outbound row") || strings.Contains(err.Error(), "Synthetic subject A") {
			t.Fatal("mixed inbox error carried portal text")
		}
		assertInboxRequests(t, client)
	})
}

func TestWholeItemPage(t *testing.T) {
	t.Run("interleaves streams, groups roots and continues after merge", func(t *testing.T) {
		inbound := []map[string]any{
			makeRow(t, codesA, rowSpec{id: 920004, at: "2026-03-05T09:00:00.000+0000", status: codesA.statusIn, master: int64Ptr(920001), threadTop: true}),
			makeRow(t, codesA, rowSpec{id: 920003, at: "2026-03-04T09:00:00.000+0000", status: codesA.statusIn, master: int64Ptr(920001)}),
			makeRow(t, codesA, rowSpec{id: 920010, at: "2026-03-03T09:00:00.000+0000", status: codesA.statusIn, threadTop: true}),
			makeRow(t, codesA, rowSpec{id: 920020, at: "2026-03-02T09:00:00.000+0000", status: codesA.statusIn, threadTop: true}),
		}
		outbound := []map[string]any{
			makeRow(t, codesA, rowSpec{id: 920002, at: "2026-03-01T12:00:00.000+0000", outbound: true, status: codesA.statusNew, master: int64Ptr(920001)}),
			makeRow(t, codesA, rowSpec{id: 920001, at: "2026-03-01T09:00:00.000+0000", outbound: true, status: codesA.statusDone}),
		}
		serve := func(c *listTestClient) {
			c.fetch = func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
				switch kind {
				case fetchInbound:
					return http.StatusOK, pageRows(t, inbound, limit, offset)
				case fetchOutbound:
					return http.StatusOK, pageRows(t, outbound, limit, offset)
				default:
					t.Fatalf("unexpected fetch kind %d", kind)
					return 0, nil
				}
			}
		}
		client := newListClient(t, codesA, nil)
		serve(client)
		got, err := callConversations(t, client, `{"limit":2,"offset":0}`)
		if err != nil {
			t.Fatalf("first page returned an error: %v", err)
		}
		first, _ := decodeListResult(t, got)
		if first.Total != 3 || first.Offset != 0 || len(first.Items) != 2 || first.Complete ||
			first.NextOffset == nil || *first.NextOffset != 2 {
			t.Fatalf("first page = %+v", first)
		}
		if first.Items[0].ThreadID != "920001" || first.Items[0].LatestID != "920004" ||
			first.Items[1].LatestID != "920010" {
			t.Fatalf("first page order = %+v", first.Items)
		}

		client2 := newListClient(t, codesA, nil)
		serve(client2)
		got, err = callConversations(t, client2, `{"limit":2,"offset":2}`)
		if err != nil {
			t.Fatalf("second page returned an error: %v", err)
		}
		second, _ := decodeListResult(t, got)
		if second.Total != 3 || second.Offset != 2 || len(second.Items) != 1 || !second.Complete ||
			second.NextOffset != nil || second.Items[0].LatestID != "920020" {
			t.Fatalf("second page = %+v", second)
		}
		for _, req := range fetchRequestsOf(client) {
			_, _, offset := parseFetchForTest(t, req.Body)
			if offset != 0 {
				t.Fatalf("user offset was sent to the portal as offset %d", offset)
			}
		}
	})

	t.Run("ties break by descending id", func(t *testing.T) {
		inbound := []map[string]any{
			makeRow(t, codesA, rowSpec{id: 930001, at: "2026-03-05T09:00:00.000+0000", status: codesA.statusIn, threadTop: true}),
		}
		outbound := []map[string]any{
			makeRow(t, codesA, rowSpec{id: 930002, at: "2026-03-05T09:00:00.000+0000", outbound: true, status: codesA.statusNew, threadTop: true}),
		}
		client := newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
			if kind == fetchInbound {
				return 200, pageRows(t, inbound, limit, offset)
			}
			return 200, pageRows(t, outbound, limit, offset)
		})
		got, err := callConversations(t, client, `{}`)
		if err != nil {
			t.Fatalf("tie call returned an error: %v", err)
		}
		out, _ := decodeListResult(t, got)
		if len(out.Items) != 2 || out.Items[0].LatestID != "930002" || out.Items[1].LatestID != "930001" {
			t.Fatalf("tie order = %+v", out.Items)
		}
	})

	t.Run("marked top follows deterministic tie break", func(t *testing.T) {
		root := makeRow(t, codesA, rowSpec{id: 930011, at: "2026-03-01T09:00:00.000+0000",
			outbound: true, status: codesA.statusDone})
		inbound := []map[string]any{
			makeRow(t, codesA, rowSpec{id: 930012, at: "2026-03-05T09:00:00.000+0000",
				status: codesA.statusIn, master: int64Ptr(930011)}),
			makeRow(t, codesA, rowSpec{id: 930013, at: "2026-03-05T09:00:00.000+0000",
				status: codesA.statusIn, master: int64Ptr(930011), threadTop: true}),
		}
		client := newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
			if kind == fetchInbound {
				return 200, pageRows(t, inbound, limit, offset)
			}
			return 200, pageRows(t, []map[string]any{root}, limit, offset)
		})
		got, err := callConversations(t, client, `{}`)
		if err != nil {
			t.Fatalf("tied top call returned an error: %v", err)
		}
		out, _ := decodeListResult(t, got)
		if len(out.Items) != 1 || out.Items[0].LatestID != "930013" || out.Items[0].ThreadID != "930011" {
			t.Fatalf("tied top result = %+v", out.Items)
		}
	})

	t.Run("stream pages scan to a short page before local pagination", func(t *testing.T) {
		var inbound []map[string]any
		for i := 0; i < listFetchPageSize+2; i++ {
			id := int64(940000 + i)
			at := "2026-03-05T09:00:00.000+0000"
			if i > 0 {
				at = "2026-03-04T09:00:00.000+0000"
			}
			inbound = append(inbound, makeRow(t, codesA, rowSpec{
				id: id, at: at, status: codesA.statusIn, threadTop: true, subject: "Synthetic subject",
			}))
		}
		client := newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
			if kind == fetchInbound {
				return 200, pageRows(t, inbound, limit, offset)
			}
			return 200, pageRows(t, []map[string]any{}, limit, offset)
		})
		got, err := callConversations(t, client, `{"limit":5,"offset":1}`)
		if err != nil {
			t.Fatalf("multi-page call returned an error: %v", err)
		}
		out, _ := decodeListResult(t, got)
		if out.Total != listFetchPageSize+2 || out.Offset != 1 || len(out.Items) != 5 || out.Complete ||
			out.NextOffset == nil || *out.NextOffset != 6 {
			t.Fatalf("multi-page envelope = %+v", out)
		}
		reqs := fetchRequestsOf(client)
		if len(reqs) != 3 {
			t.Fatalf("made %d fetch request(s), want inbound page 0, inbound page 1 and empty outbound", len(reqs))
		}
		wantOffsets := []int{0, listFetchPageSize, 0}
		for i, req := range reqs {
			kind, _, offset := parseFetchForTest(t, req.Body)
			if offset != wantOffsets[i] {
				t.Fatalf("fetch request %d offset = %d, want %d", i, offset, wantOffsets[i])
			}
			if i < 2 && kind != fetchInbound {
				t.Fatalf("fetch request %d kind = %d, want inbound", i, kind)
			}
			if i == 2 && kind != fetchOutbound {
				t.Fatalf("fetch request %d kind = %d, want outbound", i, kind)
			}
		}
	})

	t.Run("whole items shrink to the result budget", func(t *testing.T) {
		big := strings.Repeat("x", 40000)
		inbound := []map[string]any{
			makeRow(t, codesA, rowSpec{id: 950001, at: "2026-03-05T09:00:00.000+0000", subject: big, status: codesA.statusIn, threadTop: true}),
			makeRow(t, codesA, rowSpec{id: 950002, at: "2026-03-04T09:00:00.000+0000", subject: big, status: codesA.statusIn, threadTop: true}),
		}
		client := newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
			if kind == fetchInbound {
				return 200, pageRows(t, inbound, limit, offset)
			}
			return 200, pageRows(t, []map[string]any{}, limit, offset)
		})
		got, err := callConversations(t, client, `{}`)
		if err != nil {
			t.Fatalf("large-item call returned an error: %v", err)
		}
		out, _ := decodeListResult(t, got)
		if out.Total != 2 || len(out.Items) != 1 || out.Complete ||
			out.NextOffset == nil || *out.NextOffset != 1 {
			t.Fatalf("large-item envelope = total %d items %d complete %v next %v",
				out.Total, len(out.Items), out.Complete, out.NextOffset)
		}

		tooBig := strings.Repeat("y", tara.ResultLimit)
		client = newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
			if kind == fetchInbound {
				return 200, pageRows(t, []map[string]any{
					makeRow(t, codesA, rowSpec{id: 950003, at: "2026-03-05T09:00:00.000+0000", subject: tooBig, status: codesA.statusIn, threadTop: true}),
				}, limit, offset)
			}
			return 200, pageRows(t, []map[string]any{}, limit, offset)
		})
		got, err = callConversations(t, client, `{}`)
		if got != nil || !errors.Is(err, errConversationItemTooLarge) {
			t.Fatalf("oversize single item result = %v, err = %v, want fixed item-too-large error", got, err)
		}
	})

	t.Run("scan budget returns a fixed incomplete error without partial data", func(t *testing.T) {
		client := newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
			var rows []map[string]any
			for i := 0; i < limit; i++ {
				id := int64(960000 + offset + i)
				rows = append(rows, makeRow(t, codesA, rowSpec{
					id: id, at: "2026-03-05T09:00:00.000+0000", status: codesA.statusIn, threadTop: true,
				}))
			}
			return 200, acceptedItemsBody(t, limit, offset, rows)
		})
		got, err := callConversations(t, client, `{}`)
		if got != nil {
			t.Fatal("incomplete scan returned a partial result")
		}
		if !errors.Is(err, errConversationScanLimit) || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("incomplete scan error = %v, want fixed scan-limit error", err)
		}
		if reqs := fetchRequestsOf(client); len(reqs) != maxListScanPages {
			t.Fatalf("incomplete scan made %d fetch request(s), want bounded %d", len(reqs), maxListScanPages)
		}
	})

	t.Run("mismatched pagination fails safely", func(t *testing.T) {
		rows := []map[string]any{
			makeRow(t, codesA, rowSpec{id: 961001, at: "2026-03-05T09:00:00.000+0000", status: codesA.statusIn, threadTop: true}),
			makeRow(t, codesA, rowSpec{id: 961002, at: "2026-03-04T09:00:00.000+0000", status: codesA.statusIn, threadTop: true}),
		}
		cases := []struct {
			name string
			body func(t *testing.T, limit, offset int) []byte
		}{
			{"server-capped smaller limit", func(t *testing.T, limit, offset int) []byte {
				return acceptedItemsBodyTotals(t, 2, offset, nil, 3, rows)
			}},
			{"shifted offset", func(t *testing.T, limit, offset int) []byte {
				return acceptedItemsBodyTotals(t, limit, 1, nil, nil, rows)
			}},
			{"count contradicts items", func(t *testing.T, limit, offset int) []byte {
				return acceptedItemsBodyTotals(t, limit, offset, 3, nil, rows)
			}},
			{"total below returned rows", func(t *testing.T, limit, offset int) []byte {
				return acceptedItemsBodyTotals(t, limit, offset, nil, 1, rows)
			}},
			{"short page claims more rows", func(t *testing.T, limit, offset int) []byte {
				return acceptedItemsBodyTotals(t, limit, offset, nil, 3, rows)
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				client := newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
					if kind != fetchInbound {
						t.Fatalf("pagination mismatch fetched kind %d, want inbound only", kind)
					}
					return http.StatusOK, tc.body(t, limit, offset)
				})
				got, err := callConversations(t, client, `{}`)
				if got != nil || !errors.Is(err, errUnreadableAnswer) || tara.CodeOf(err) != tara.CodeUpstream {
					t.Fatalf("pagination mismatch result = %v, err = %v, want fixed safe error and no result", got, err)
				}
				if reqs := fetchRequestsOf(client); len(reqs) != 1 {
					t.Fatalf("pagination mismatch made %d fetch request(s), want only the failed inbound page", len(reqs))
				}
			})
		}
	})
}

func TestListStreamTotals(t *testing.T) {
	makeRows := func(t *testing.T, n int) []map[string]any {
		t.Helper()
		rows := make([]map[string]any, 0, n)
		for i := 0; i < n; i++ {
			rows = append(rows, makeRow(t, codesA, rowSpec{
				id: int64(990000 + i), at: "2026-03-05T09:00:00.000+0000",
				status: codesA.statusIn, threadTop: true,
			}))
		}
		return rows
	}
	serveStream := func(t *testing.T, rows []map[string]any, totals []any) *listTestClient {
		t.Helper()
		return newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
			switch kind {
			case fetchInbound:
				page := offset / limit
				items := []map[string]any{}
				if offset < len(rows) {
					end := offset + limit
					if end > len(rows) {
						end = len(rows)
					}
					items = rows[offset:end]
				}
				var total any
				if page < len(totals) {
					total = totals[page]
				}
				return http.StatusOK, acceptedItemsBodyTotals(t, limit, offset, nil, total, items)
			case fetchOutbound:
				return http.StatusOK, acceptedItemsBodyTotals(t, limit, offset, nil, nil, []map[string]any{})
			default:
				t.Fatalf("unexpected fetch kind %d", kind)
				return 0, nil
			}
		})
	}
	assertFailed := func(t *testing.T, client *listTestClient, got any, err error) {
		t.Helper()
		if got != nil || !errors.Is(err, errUnreadableAnswer) || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("conflicting total result = %v, err = %v, want fixed safe error and no result", got, err)
		}
		if reqs := fetchRequestsOf(client); len(reqs) != 2 {
			t.Fatalf("conflicting total made %d fetch request(s), want 2", len(reqs))
		}
	}

	t.Run("changed total fails safely", func(t *testing.T) {
		client := serveStream(t, makeRows(t, 10), []any{12, 10})
		got, err := callConversations(t, client, `{}`)
		assertFailed(t, client, got, err)
	})

	t.Run("later null total keeps the remembered total", func(t *testing.T) {
		client := serveStream(t, makeRows(t, 12), []any{12, nil})
		got, err := callConversations(t, client, `{"limit":25}`)
		if err != nil {
			t.Fatalf("later null total returned an error: %v", err)
		}
		out, _ := decodeListResult(t, got)
		if out.Total != 12 || len(out.Items) != 12 || !out.Complete || out.NextOffset != nil {
			t.Fatalf("later null total envelope = %+v", out)
		}

		client = serveStream(t, makeRows(t, 12), []any{10, nil})
		got, err = callConversations(t, client, `{}`)
		assertFailed(t, client, got, err)
	})

	t.Run("stream ending short of the total fails safely", func(t *testing.T) {
		client := serveStream(t, makeRows(t, 11), []any{12, nil})
		got, err := callConversations(t, client, `{}`)
		assertFailed(t, client, got, err)
	})
}

func TestStrictInput(t *testing.T) {
	badArgs := []string{
		`{"personId":"500001"}`,
		`{"directionCodeId":"111"}`,
		`{"statusCodeId":"117"}`,
		`{"classificator":"MESSAGE_STATUS"}`,
		`{"inbox":true,"outbound":true}`,
		`{"limit":0}`,
		`{"limit":26}`,
		`{"limit":-1}`,
		`{"limit":null}`,
		`{"limit":"10"}`,
		`{"offset":-1}`,
		`{"offset":null}`,
		`{"offset":"0"}`,
		`{"inbox":"true"}`,
		`{"inbox":null}`,
		`{"limit":1,"limit":2}`,
		`[]`,
		`not json`,
	}
	for _, args := range badArgs {
		client := newListClient(t, codesA, func(fetchKind, int, int, []byte) (int, []byte) {
			t.Fatal("invalid arguments reached the portal")
			return 0, nil
		})
		got, err := callConversations(t, client, args)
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
		got, err := callConversationsAs(t, client, other, other, `{}`)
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
		got, err := callConversationsAs(t, client, owner, other, `{}`)
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Fatalf("mismatched principal result = %v, err = %v", got, err)
		}
		if len(client.requests) != 0 {
			t.Fatalf("mismatched principal sent %d request(s), want none", len(client.requests))
		}
	})
}

func TestListBadRows(t *testing.T) {
	t.Run("bad row on a later page fails without partial data", func(t *testing.T) {
		var inbound []map[string]any
		for i := 0; i < listFetchPageSize; i++ {
			inbound = append(inbound, makeRow(t, codesA, rowSpec{
				id: int64(970000 + i), at: "2026-03-05T09:00:00.000+0000",
				status: codesA.statusIn, threadTop: true,
			}))
		}
		inbound = append(inbound,
			makeRow(t, codesA, rowSpec{
				id: 970101, at: "2026-03-04T09:00:00.000+0000",
				status: codesA.statusIn, threadTop: true,
			}),
			makeRow(t, codesA, rowSpec{
				id: 970102, at: "2026-03-04T08:00:00.000+0000",
				status: codesA.statusIn, threadTop: true, malformed: true,
			}),
		)
		client := newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
			if kind != fetchInbound {
				t.Fatal("later-page failure fetched the outbound stream")
			}
			return 200, pageRows(t, inbound, limit, offset)
		})
		got, err := callConversations(t, client, `{}`)
		if got != nil {
			t.Fatal("malformed later page returned a partial result")
		}
		if !errors.Is(err, errUnreadableAnswer) || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("malformed later page error = %v, want unreadable answer", err)
		}
		for _, marker := range []string{"SENSITIVE-SUBJECT-MARKER", "SENSITIVE-CONTENT-MARKER", "Synthetic subject"} {
			if strings.Contains(err.Error(), marker) {
				t.Fatalf("malformed row error carried portal text %q", marker)
			}
		}
		if reqs := fetchRequestsOf(client); len(reqs) != 2 {
			t.Fatalf("made %d fetch request(s), want the two inbound pages before the failure", len(reqs))
		}
	})

	t.Run("bad row beside a valid row gives no partial result", func(t *testing.T) {
		inbound := []map[string]any{
			makeRow(t, codesA, rowSpec{id: 971001, at: "2026-03-05T09:00:00.000+0000", status: codesA.statusIn, threadTop: true}),
			makeRow(t, codesA, rowSpec{id: 971002, at: "2026-03-04T09:00:00.000+0000", status: codesA.statusIn, threadTop: true, malformed: true}),
		}
		client := newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
			if kind == fetchInbound {
				return 200, pageRows(t, inbound, limit, offset)
			}
			return 200, pageRows(t, []map[string]any{}, limit, offset)
		})
		got, err := callConversations(t, client, `{}`)
		if got != nil || !errors.Is(err, errUnreadableAnswer) {
			t.Fatalf("mixed page result = %v, err = %v, want no result and fixed malformed error", got, err)
		}
	})

	t.Run("row outside the patient scope is refused", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			row  map[string]any
			kind fetchKind
		}{
			{"inbound recipient is another person", makeRow(t, codesA, rowSpec{
				id: 972001, at: "2026-03-05T09:00:00.000+0000", status: codesA.statusIn,
				sentBy: 500101, sentTo: 500999, threadTop: true,
			}), fetchInbound},
			{"inbound direction is outbound", makeRow(t, codesA, rowSpec{
				id: 972002, at: "2026-03-05T09:00:00.000+0000", status: codesA.statusIn,
				outbound: true, sentBy: testOwnerPersonID, sentTo: 500101, threadTop: true,
			}), fetchInbound},
			{"outbound sender is another person", makeRow(t, codesA, rowSpec{
				id: 972003, at: "2026-03-05T09:00:00.000+0000", status: codesA.statusNew,
				outbound: true, sentBy: 500999, sentTo: 500101, threadTop: true,
			}), fetchOutbound},
			{"inbox row is completed", makeRow(t, codesA, rowSpec{
				id: 972004, at: "2026-03-05T09:00:00.000+0000", status: codesA.statusDone,
				sentBy: 500101, sentTo: testOwnerPersonID, threadTop: true,
			}), fetchInbox},
		} {
			t.Run(tc.name, func(t *testing.T) {
				client := newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
					if kind == tc.kind {
						return 200, pageRows(t, []map[string]any{tc.row}, limit, offset)
					}
					return 200, pageRows(t, []map[string]any{}, limit, offset)
				})
				args := `{}`
				if tc.kind == fetchInbox {
					args = `{"inbox":true}`
				}
				got, err := callConversations(t, client, args)
				if got != nil || !errors.Is(err, errMessageOutsideScope) || tara.CodeOf(err) != tara.CodeUpstream {
					t.Fatalf("out-of-scope row result = %v, err = %v", got, err)
				}
				for _, marker := range []string{"Synthetic subject", "Synthetic content.", testOwnerCode, "500999"} {
					if strings.Contains(err.Error(), marker) {
						t.Fatalf("out-of-scope error carried %q", marker)
					}
				}
			})
		}
	})

	t.Run("unknown status id is refused", func(t *testing.T) {
		row := makeRow(t, codesA, rowSpec{
			id: 973001, at: "2026-03-05T09:00:00.000+0000", status: 999999, threadTop: true,
		})
		client := newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
			if kind == fetchInbound {
				return 200, pageRows(t, []map[string]any{row}, limit, offset)
			}
			return 200, pageRows(t, []map[string]any{}, limit, offset)
		})
		got, err := callConversations(t, client, `{}`)
		if got != nil || !errors.Is(err, errUnknownStatus) || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("unknown status result = %v, err = %v", got, err)
		}
		if strings.Contains(err.Error(), "999999") || strings.Contains(err.Error(), "Synthetic") {
			t.Fatal("unknown status error carried a portal value")
		}
	})

	t.Run("referenced root that is itself a reply is refused", func(t *testing.T) {
		root := makeRow(t, codesA, rowSpec{id: 980001, at: "2026-03-01T09:00:00.000+0000",
			outbound: true, status: codesA.statusDone})
		reply := makeRow(t, codesA, rowSpec{id: 980002, at: "2026-03-02T09:00:00.000+0000",
			status: codesA.statusIn, master: int64Ptr(980001)})
		nested := makeRow(t, codesA, rowSpec{id: 980003, at: "2026-03-03T09:00:00.000+0000",
			outbound: true, status: codesA.statusNew, master: int64Ptr(980002), threadTop: true})
		client := newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
			switch kind {
			case fetchInbound:
				return 200, pageRows(t, []map[string]any{reply}, limit, offset)
			case fetchOutbound:
				return 200, pageRows(t, []map[string]any{root, nested}, limit, offset)
			default:
				return 200, pageRows(t, []map[string]any{}, limit, offset)
			}
		})
		got, err := callConversations(t, client, `{}`)
		if got != nil || !errors.Is(err, errUnreadableAnswer) || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("nested root result = %v, err = %v, want safe error and no result", got, err)
		}
	})

	t.Run("master link cycle is refused", func(t *testing.T) {
		first := makeRow(t, codesA, rowSpec{id: 981001, at: "2026-03-01T09:00:00.000+0000",
			status: codesA.statusIn, master: int64Ptr(981002), threadTop: true})
		second := makeRow(t, codesA, rowSpec{id: 981002, at: "2026-03-02T09:00:00.000+0000",
			status: codesA.statusIn, master: int64Ptr(981001)})
		client := newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
			if kind == fetchInbound {
				return 200, pageRows(t, []map[string]any{first, second}, limit, offset)
			}
			return 200, pageRows(t, []map[string]any{}, limit, offset)
		})
		got, err := callConversations(t, client, `{}`)
		if got != nil || !errors.Is(err, errUnreadableAnswer) || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("master cycle result = %v, err = %v, want safe error and no result", got, err)
		}
	})

	t.Run("older marked top with newer unmarked reply is refused", func(t *testing.T) {
		root := makeRow(t, codesA, rowSpec{id: 982001, at: "2026-03-01T09:00:00.000+0000",
			outbound: true, status: codesA.statusDone})
		markedOld := makeRow(t, codesA, rowSpec{id: 982002, at: "2026-03-02T09:00:00.000+0000",
			status: codesA.statusIn, master: int64Ptr(982001), threadTop: true})
		newerUnmarked := makeRow(t, codesA, rowSpec{id: 982003, at: "2026-03-03T09:00:00.000+0000",
			outbound: true, status: codesA.statusNew, master: int64Ptr(982001)})
		client := newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
			switch kind {
			case fetchInbound:
				return 200, pageRows(t, []map[string]any{markedOld}, limit, offset)
			case fetchOutbound:
				return 200, pageRows(t, []map[string]any{root, newerUnmarked}, limit, offset)
			default:
				return 200, pageRows(t, []map[string]any{}, limit, offset)
			}
		})
		got, err := callConversations(t, client, `{}`)
		if got != nil || !errors.Is(err, errUnreadableAnswer) || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("contradictory top result = %v, err = %v, want safe error and no result", got, err)
		}
	})
}

func TestAcceptedEmptyPlatformOnly(t *testing.T) {
	empty := fixtureBody(t, "fetch.json", "accepted_empty")
	client := newListClient(t, codesA, func(kind fetchKind, limit, offset int, body []byte) (int, []byte) {
		return http.StatusOK, empty
	})
	got, err := callConversations(t, client, `{}`)
	if err != nil {
		t.Fatalf("accepted empty returned an error: %v", err)
	}
	out, raw := decodeListResult(t, got)
	if len(out.Items) != 0 || out.Total != 0 || out.Offset != 0 || !out.Complete ||
		out.NextOffset != nil || !out.PlatformOnly {
		t.Fatalf("accepted empty envelope = %+v", out)
	}
	if !strings.Contains(raw, `"items":[]`) || !strings.Contains(raw, `"platformOnly":true`) {
		t.Fatalf("accepted empty JSON = %s", raw)
	}
	tool, ok := service.FindTool(newService("").Tools(), "conversations")
	if !ok {
		t.Fatal("conversations tool is not registered")
	}
	if !strings.Contains(tool.Description, "active patient platform") ||
		!strings.Contains(tool.Description, "empty") {
		t.Fatal("conversations description does not state platform-only empty coverage")
	}
}

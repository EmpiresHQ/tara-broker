package eperearstikeskus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
)

func canonicalTables(t *testing.T) codeTables {
	t.Helper()
	tables, err := parseCodeTables(fixtureBody(t, "fetch.json", "classificators_session_a"))
	if err != nil {
		t.Fatalf("fixture classificators did not parse: %v", err)
	}
	return tables
}

func compactJSON(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		t.Fatal("fixture JSON is malformed")
	}
	return buf.Bytes()
}

func TestFetchCanonicalBuilder(t *testing.T) {
	tables := canonicalTables(t)
	cases := []struct {
		name    string
		spec    fetchRequestSpec
		fixture string
	}{
		{"inbound", fetchRequestSpec{Kind: fetchInbound, PersonID: 500001, Limit: 10}, "request_inbound"},
		{"outbound", fetchRequestSpec{Kind: fetchOutbound, PersonID: 500001, Limit: 10}, "request_outbound"},
		{"inbox", fetchRequestSpec{Kind: fetchInbox, PersonID: 500001, Limit: 10}, "request_inbox"},
		{"detail", fetchRequestSpec{Kind: fetchDetail, DetailID: 910001, Limit: 1}, "request_detail"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := buildFetchBody(tables, tc.spec)
			if err != nil {
				t.Fatalf("buildFetchBody returned an error: %v", err)
			}
			want := compactJSON(t, fetchRequestFixture(t, tc.fixture))
			if !bytes.Equal(got, want) {
				t.Fatalf("built body = %s, want %s", got, want)
			}
			if err := validateFetchBody(got); err != nil {
				t.Fatalf("built body was refused by its validator: %v", err)
			}
		})
	}

	t.Run("missing code or scope is refused", func(t *testing.T) {
		if _, err := buildFetchBody(tables, fetchRequestSpec{Kind: fetchInbound, PersonID: 0, Limit: 10}); err == nil {
			t.Fatal("inbound without a person id was built")
		}
		if _, err := buildFetchBody(tables, fetchRequestSpec{Kind: fetchDetail, DetailID: 0, Limit: 1}); err == nil {
			t.Fatal("detail without a message id was built")
		}
		if _, err := buildFetchBody(tables, fetchRequestSpec{Kind: fetchInbound, PersonID: 500001, Limit: 0}); err == nil {
			t.Fatal("zero limit was built")
		}
		if _, err := buildFetchBody(tables, fetchRequestSpec{Kind: fetchInbound, PersonID: 500001, Limit: 10, Offset: -1}); err == nil {
			t.Fatal("negative offset was built")
		}
		if _, err := buildFetchBody(tables, fetchRequestSpec{Kind: fetchKind(99), PersonID: 500001, Limit: 10}); err == nil {
			t.Fatal("unknown fetch kind was built")
		}
	})
}

func TestWriteModeRejected(t *testing.T) {
	base := fetchRequestFixture(t, "request_inbound")
	for _, mode := range []string{"SAVE", "SAVE_PARTIAL", "DELETE"} {
		t.Run(mode, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal(base, &doc); err != nil {
				t.Fatal("fetch request fixture is not JSON")
			}
			doc["mode"] = mode
			body := marshalJSON(t, doc)
			err := validateFetchBody(body)
			if err == nil || !errors.Is(err, errInvalidFetchBody) {
				t.Fatalf("mode %s error = %v, want fixed invalid fetch error", mode, err)
			}
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("mode %s code = %q, want bad_request", mode, tara.CodeOf(err))
			}
			c := &scriptedClient{status: http.StatusOK, body: fixtureBody(t, "fetch.json", "accepted_empty")}
			got, err := doFetch(context.Background(), c, body)
			if err == nil || !errors.Is(err, errInvalidFetchBody) {
				t.Fatalf("mode %s reached doFetch: err=%v", mode, err)
			}
			if len(got.Items) != 0 || len(c.requests) != 0 {
				t.Fatalf("mode %s was sent to the portal", mode)
			}
		})
	}
}

func TestFetchValidatorRejectsWrongShapes(t *testing.T) {
	base := fetchRequestFixture(t, "request_inbound")
	inbox := fetchRequestFixture(t, "request_inbox")

	mutate := func(t *testing.T, raw []byte, fn func(map[string]any)) []byte {
		t.Helper()
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal("fetch request fixture is not JSON")
		}
		fn(doc)
		return marshalJSON(t, doc)
	}
	getFilter := func(doc map[string]any) map[string]any {
		return doc["filter"].(map[string]any)
	}
	getElements := func(doc map[string]any) []any {
		return getFilter(doc)["element"].([]any)
	}
	getAnd := func(doc map[string]any) map[string]any {
		return getElements(doc)[1].(map[string]any)
	}

	cases := []struct {
		name string
		body func() []byte
	}{
		{"wrong application", func() []byte {
			return mutate(t, base, func(doc map[string]any) { doc["application"] = "OTHER" })
		}},
		{"extra top key", func() []byte {
			return mutate(t, base, func(doc map[string]any) { doc["extra"] = true })
		}},
		{"wrong filter type", func() []byte {
			return mutate(t, base, func(doc map[string]any) { getFilter(doc)["type"] = "and" })
		}},
		{"missing relation", func() []byte {
			return mutate(t, base, func(doc map[string]any) {
				f := getFilter(doc)
				f["includeRelation"] = f["includeRelation"].([]any)[:len(f["includeRelation"].([]any))-1]
			})
		}},
		{"extra relation", func() []byte {
			return mutate(t, base, func(doc map[string]any) {
				f := getFilter(doc)
				f["includeRelation"] = append(f["includeRelation"].([]any), "person")
			})
		}},
		{"reordered relation", func() []byte {
			return mutate(t, base, func(doc map[string]any) {
				f := getFilter(doc)
				rel := f["includeRelation"].([]any)
				rel[0], rel[1] = rel[1], rel[0]
			})
		}},
		{"unscoped fixture", func() []byte {
			return fetchRequestFixture(t, "request_rejected_unscoped")
		}},
		{"missing person field", func() []byte {
			return mutate(t, base, func(doc map[string]any) {
				and := getAnd(doc)
				and["element"] = []any{}
			})
		}},
		{"wrong person field", func() []byte {
			return mutate(t, base, func(doc map[string]any) {
				and := getAnd(doc)
				and["element"].([]any)[0].(map[string]any)["name"] = "Message.id"
			})
		}},
		{"partial not null", func() []byte {
			return mutate(t, base, func(doc map[string]any) {
				getElements(doc)[0].(map[string]any)["partial"] = true
			})
		}},
		{"inbox missing status", func() []byte {
			return mutate(t, inbox, func(doc map[string]any) {
				and := getAnd(doc)
				els := and["element"].([]any)
				and["element"] = append(els[:1], els[2:]...)
			})
		}},
		{"inbound with threadTop only", func() []byte {
			return mutate(t, base, func(doc map[string]any) {
				and := getAnd(doc)
				els := and["element"].([]any)
				els = append(els, map[string]any{
					"type": "field", "name": "Message.threadTop", "value": []any{"true"}, "partial": nil,
				})
				and["element"] = els
			})
		}},
		{"zero limit", func() []byte {
			return mutate(t, base, func(doc map[string]any) { doc["pagination"].(map[string]any)["limit"] = 0 })
		}},
		{"too large limit", func() []byte {
			return mutate(t, base, func(doc map[string]any) { doc["pagination"].(map[string]any)["limit"] = maxFetchLimit + 1 })
		}},
		{"negative offset", func() []byte {
			return mutate(t, base, func(doc map[string]any) { doc["pagination"].(map[string]any)["offset"] = -1 })
		}},
		{"too large offset", func() []byte {
			return mutate(t, base, func(doc map[string]any) { doc["pagination"].(map[string]any)["offset"] = maxFetchOffset + 1 })
		}},
		{"pagination wrong type", func() []byte {
			return mutate(t, base, func(doc map[string]any) { doc["pagination"].(map[string]any)["offset"] = "0" })
		}},
		{"bad sort", func() []byte {
			return mutate(t, base, func(doc map[string]any) {
				getElements(doc)[2].(map[string]any)["order"] = "asc"
			})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateFetchBody(tc.body())
			if err == nil || !errors.Is(err, errInvalidFetchBody) {
				t.Fatalf("validation error = %v, want fixed invalid fetch body", err)
			}
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("validation code = %q, want bad_request", tara.CodeOf(err))
			}
		})
	}
}

func TestFetchInboxRequiresPatientRecipient(t *testing.T) {
	var doc map[string]any
	if err := json.Unmarshal(fetchRequestFixture(t, "request_inbox"), &doc); err != nil {
		t.Fatal("inbox fixture is not JSON")
	}
	filter := doc["filter"].(map[string]any)
	elements := filter["element"].([]any)
	and := elements[1].(map[string]any)
	group := and["element"].([]any)
	person := group[0].(map[string]any)
	if person["name"] != "Message.sentToPersonId" {
		t.Fatal("inbox fixture does not start with the recipient field")
	}
	person["name"] = "Message.sentByPersonId"
	body := marshalJSON(t, doc)
	if err := validateFetchBody(body); !errors.Is(err, errInvalidFetchBody) {
		t.Fatalf("contradictory inbox filter error = %v, want fixed invalid fetch body", err)
	}
	c := &scriptedClient{status: http.StatusOK, body: fixtureBody(t, "fetch.json", "accepted_empty")}
	if _, err := doFetch(context.Background(), c, body); !errors.Is(err, errInvalidFetchBody) {
		t.Fatalf("contradictory inbox filter reached doFetch: %v", err)
	}
	if len(c.requests) != 0 {
		t.Fatal("contradictory inbox filter was dispatched")
	}
}

func TestRejectOnHTTP200(t *testing.T) {
	t.Run("accepted empty", func(t *testing.T) {
		answer, err := parseFetchAnswer(http.StatusOK, fixtureBody(t, "fetch.json", "accepted_empty"))
		if err != nil {
			t.Fatalf("accepted empty returned an error: %v", err)
		}
		if len(answer.Items) != 0 {
			t.Fatalf("accepted empty returned %d item(s)", len(answer.Items))
		}
		if answer.Pagination.Count != nil || answer.Pagination.TotalCount != nil ||
			answer.Pagination.Limit != 10 || answer.Pagination.Offset != 0 || answer.Pagination.UseCount {
			t.Fatalf("accepted empty pagination = %+v", answer.Pagination)
		}
	})

	t.Run("REJ is a fixed refusal", func(t *testing.T) {
		_, err := parseFetchAnswer(http.StatusOK, fixtureBody(t, "fetch.json", "rejected_unscoped"))
		if !errors.Is(err, errPortalRefused) || errors.Is(err, errPortalError) || errors.Is(err, errUnreadableAnswer) {
			t.Fatalf("REJ error = %v, want the fixed refusal only", err)
		}
		if tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Fatalf("REJ code = %q, want resource_denied", tara.CodeOf(err))
		}
		for _, marker := range []string{"Synthetic rejection text.", "TEST_REJ_CODE"} {
			if strings.Contains(err.Error(), marker) {
				t.Fatal("REJ error carried portal text or code")
			}
		}
	})

	t.Run("ERR is a fixed upstream error", func(t *testing.T) {
		body := []byte(`{"acknowledgment":{"acknowledgmentDetailList":[{"message":"Synthetic error text.","messageCode":"TEST_ERR_CODE","personalCode":null,"responseCode":"ERR"}],"responseCode":"ERR"},"items":[],"mode":"FETCH","pagination":{"count":null,"limit":10,"offset":0,"totalCount":null,"useCount":false}}`)
		_, err := parseFetchAnswer(http.StatusOK, body)
		if !errors.Is(err, errPortalError) || errors.Is(err, errPortalRefused) || errors.Is(err, errUnreadableAnswer) {
			t.Fatalf("ERR error = %v, want the fixed error only", err)
		}
		if tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("ERR code = %q, want upstream_failure", tara.CodeOf(err))
		}
		for _, marker := range []string{"Synthetic error text.", "TEST_ERR_CODE"} {
			if strings.Contains(err.Error(), marker) {
				t.Fatal("ERR error carried portal text or code")
			}
		}
	})

	malformed := []struct {
		name string
		body string
	}{
		{"malformed json", `{"` + malformedMarker + `":`},
		{"missing acknowledgment", `{"items":[],"pagination":{"count":null,"limit":10,"offset":0,"totalCount":null,"useCount":false}}`},
		{"null acknowledgment", `{"acknowledgment":null,"items":[],"pagination":{"count":null,"limit":10,"offset":0,"totalCount":null,"useCount":false}}`},
		{"unknown response code", `{"acknowledgment":{"responseCode":"WARN"},"items":[],"pagination":{"count":null,"limit":10,"offset":0,"totalCount":null,"useCount":false}}`},
		{"missing items", `{"acknowledgment":{"responseCode":"ACC"},"pagination":{"count":null,"limit":10,"offset":0,"totalCount":null,"useCount":false}}`},
		{"null items", `{"acknowledgment":{"responseCode":"ACC"},"items":null,"pagination":{"count":null,"limit":10,"offset":0,"totalCount":null,"useCount":false}}`},
		{"wrong items type", `{"acknowledgment":{"responseCode":"ACC"},"items":{},"pagination":{"count":null,"limit":10,"offset":0,"totalCount":null,"useCount":false}}`},
		{"non-object item", `{"acknowledgment":{"responseCode":"ACC"},"items":[1],"pagination":{"count":null,"limit":10,"offset":0,"totalCount":null,"useCount":false}}`},
		{"missing pagination", `{"acknowledgment":{"responseCode":"ACC"},"items":[]}`},
		{"missing useCount", `{"acknowledgment":{"responseCode":"ACC"},"items":[],"pagination":{"count":null,"limit":10,"offset":0,"totalCount":null}}`},
		{"wrong count type", `{"acknowledgment":{"responseCode":"ACC"},"items":[],"pagination":{"count":"0","limit":10,"offset":0,"totalCount":null,"useCount":false}}`},
		{"wrong useCount type", `{"acknowledgment":{"responseCode":"ACC"},"items":[],"pagination":{"count":null,"limit":10,"offset":0,"totalCount":null,"useCount":"false"}}`},
	}
	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseFetchAnswer(http.StatusOK, []byte(tc.body))
			if !errors.Is(err, errUnreadableAnswer) || errors.Is(err, errPortalRefused) || errors.Is(err, errPortalError) {
				t.Fatalf("malformed error = %v, want unreadable answer only", err)
			}
			if strings.Contains(err.Error(), malformedMarker) {
				t.Fatal("malformed error carried portal text")
			}
		})
	}

	t.Run("status mapping", func(t *testing.T) {
		for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
			_, err := parseFetchAnswer(status, []byte("Synthetic forbidden page"))
			if !errors.Is(err, tara.ErrMaybeExpired) {
				t.Fatalf("status %d error = %v, want ErrMaybeExpired", status, err)
			}
		}
		_, err := parseFetchAnswer(http.StatusInternalServerError, []byte("Synthetic error page"))
		if tara.CodeOf(err) != tara.CodeUpstream || errors.Is(err, errUnreadableAnswer) {
			t.Fatalf("500 error = %v, want fixed upstream failure", err)
		}
	})
}

func TestDoFetchRequest(t *testing.T) {
	body := fetchRequestFixture(t, "request_inbound")
	c := &scriptedClient{status: http.StatusOK, body: fixtureBody(t, "fetch.json", "accepted_empty")}
	if _, err := doFetch(context.Background(), c, body); err != nil {
		t.Fatalf("doFetch returned an error: %v", err)
	}
	if len(c.requests) != 1 {
		t.Fatalf("doFetch made %d request(s), want 1", len(c.requests))
	}
	req := c.requests[0]
	if req.Endpoint != fetchEndpoint {
		t.Fatalf("doFetch endpoint = %q, want %q", req.Endpoint, fetchEndpoint)
	}
	if !bytes.Equal(req.Body, body) {
		t.Fatal("doFetch changed the canonical body")
	}
	if req.Header.Get("Accept") != acceptJSON || req.Header.Get("Content-Type") != contentTypeJSON {
		t.Fatal("doFetch request lacks JSON headers")
	}
	if req.Header.Get("Origin") != "" || len(req.PathArgs) != 0 || len(req.Query) != 0 {
		t.Fatal("doFetch request carried extra data")
	}
}

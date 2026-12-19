package health

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// historyNow is the fixed now of the history tests, so that the window the
// tool builds is the same on every run.
var historyNow = time.Date(2026, time.March, 15, 12, 0, 0, 0, time.UTC)

// historyBody is a portal answer with fields the history tool keeps and fields
// it does not: organizationCode, source and permedServiceType are the portal's
// own and never reach an agent.
const historyBody = `{"result":[{"theme":"RECEPTION",` +
	`"id":{"root":"1.3.6.1.4.1.28284.8.8934.6.6.1","extension":"22402806.G7240.3"},` +
	`"code":{"code":"6","displayName":"Visit"},"organizationName":"Clinic",` +
	`"organizationCode":"92402380","effectiveTime":"2019-08-02T10:30:00","source":"AV",` +
	`"diseases":[],"repeatedImmunization":null,"analyses":[],` +
	`"diagnosticReportResults":[],"operations":[],"diagnoses":[],"permedServiceType":null}]}`

// TestHistory checks the happy path of the history tool: the envelope, the
// subject it acts for, the media type it asks for and the window it sends.
func TestHistory(t *testing.T) {
	fc := newToolClient(t)
	fc.On("health-history", 200, historyBody)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	op.Now = historyNow
	got, err := callTool(t, op, "history", "")
	if err != nil {
		t.Fatalf("history returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "history", got, `{"items":[{"theme":"RECEPTION",`+
		`"record_id":"MS4zLjYuMS40LjEuMjgyODQuOC44OTM0LjYuNi4xXzIyNDAyODA2Lkc3MjQwLjM=",`+
		`"record_kind":"epicrisis",`+
		`"code":{"code":"6","displayName":"Visit"},"organizationName":"Clinic",`+
		`"effectiveTime":"2019-08-02T10:30:00","diseases":[],"repeatedImmunization":null,`+
		`"analyses":[],"diagnosticReportResults":[],"operations":[],"diagnoses":[]}],`+
		`"total":1,"offset":0,"complete":true}`)

	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("history made %d request(s), want 1", len(reqs))
	}
	req := reqs[0]
	if req.Endpoint != "health-history" {
		t.Errorf("history asked for %q, want %q", req.Endpoint, "health-history")
	}
	taratest.RequireAccept(t, "history", req, acceptAny)
	requirePersonalCode(t, "history", req, testSubject)
	if got, want := req.Query.Get("startFrom"), "2021-03-15"; got != want {
		t.Errorf("history startFrom = %q, want %q", got, want)
	}
	if got, want := req.Query.Get("dateTo"), "2026-03-15"; got != want {
		t.Errorf("history dateTo = %q, want %q", got, want)
	}
	// The window is exactly two parameters: the prescriptions names startDate
	// and endDate and do not belong here.
	if got := len(req.Query); got != 2 {
		t.Errorf("history sent %d query parameters, want 2", got)
	}
}

// historyItems returns the items of a history envelope, failing the test when
// the result is not an envelope.
func historyItems(t *testing.T, got any) []any {
	t.Helper()
	envelope, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("history did not return an envelope")
	}
	items, ok := envelope["items"].([]any)
	if !ok {
		t.Fatalf("history envelope holds no items list")
	}
	return items
}

// TestHistoryRecordArguments checks that every fixture item carries the exact
// record_id encoded from its id and the record_kind of its theme, that the id
// object itself is not returned, and that the description names the two
// arguments of record.
func TestHistoryRecordArguments(t *testing.T) {
	fc := newToolClient(t)
	fc.On("health-history", 200, taratest.Testdata(t, "health-history.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	op.Now = historyNow
	got, err := callTool(t, op, "history", "")
	if err != nil {
		t.Fatalf("history returned an error (code %q)", tara.CodeOf(err))
	}
	items := historyItems(t, got)
	wantIDs := []string{
		"MS4zLjYuMS40LjEuMjgyODQuOC44LjYuNi42XzUwODIzMzM3",
		"MS4zLjYuMS40LjEuMjgyODQuOC44OTM0LjYuNi4xXzIyNDAyODA2Lkc3MjQwLjM=",
		"MS4zLjYuMS40LjEuMjgyODQuNi4yLjQuNTZfOTk4MjMzMzdEWUROTjkyMzMyMTU3MjkyMzM4MDAw",
	}
	wantKinds := []string{"examination", "epicrisis", "ambulance"}
	if len(items) != len(wantIDs) {
		t.Fatalf("history returned %d items, want %d", len(items), len(wantIDs))
	}
	for i, wantID := range wantIDs {
		item, ok := items[i].(map[string]any)
		if !ok {
			t.Fatalf("item %d is not an object", i)
		}
		if _, present := item["id"]; present {
			t.Errorf("item %d still has an id key", i)
		}
		gotID, ok := item["record_id"].(string)
		if !ok {
			t.Errorf("item %d has no string record_id", i)
		} else if gotID != wantID {
			t.Errorf("item %d record_id is not the expected encoding of its id", i)
		}
		gotKind, ok := item["record_kind"].(string)
		if !ok {
			t.Errorf("item %d has no string record_kind", i)
		} else if gotKind != wantKinds[i] {
			t.Errorf("item %d record_kind = %q, want %q", i, gotKind, wantKinds[i])
		}
	}
	description := taratest.ToolNamed(t, newTestService(), "history").Description
	for _, name := range []string{"record_id", "record_kind", "record"} {
		if !strings.Contains(description, name) {
			t.Errorf("the description of history does not mention %q", name)
		}
	}
}

// TestHistoryUnknownTheme checks that a theme the code has never seen is read
// as an epicrisis and that its id is still encoded into record_id.
func TestHistoryUnknownTheme(t *testing.T) {
	fc := newToolClient(t)
	fc.On("health-history", 200, `{"result":[{"theme":"ANALYSIS",`+
		`"id":{"root":"1.2.3","extension":"4"}}]}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	op.Now = historyNow
	got, err := callTool(t, op, "history", "")
	if err != nil {
		t.Fatalf("history returned an error (code %q)", tara.CodeOf(err))
	}
	items := historyItems(t, got)
	if len(items) != 1 {
		t.Fatalf("history returned %d items, want 1", len(items))
	}
	item, ok := items[0].(map[string]any)
	if !ok {
		t.Fatalf("the item is not an object")
	}
	if _, present := item["id"]; present {
		t.Errorf("the item still has an id key")
	}
	if gotKind, _ := item["record_kind"].(string); gotKind != "epicrisis" {
		t.Errorf("record_kind = %q, want %q", gotKind, "epicrisis")
	}
	if gotID, _ := item["record_id"].(string); gotID != "MS4yLjNfNA==" {
		t.Errorf("record_id is not the expected encoding of the id")
	}
	if theme, _ := item["theme"].(string); theme != "ANALYSIS" {
		t.Errorf("theme = %q, want %q", theme, "ANALYSIS")
	}
}

// TestHistoryItemWithoutID checks that an item whose id is missing or
// unusable is still listed and gets neither record_id nor record_kind.
func TestHistoryItemWithoutID(t *testing.T) {
	cases := []struct {
		name  string
		theme string
		item  string
	}{
		{
			name:  "missing id",
			theme: "RECEPTION",
			item:  `{"theme":"RECEPTION","code":{"code":"6","displayName":"Visit"}}`,
		},
		{
			name:  "empty root",
			theme: "RECEPTION",
			item:  `{"theme":"RECEPTION","id":{"root":"","extension":"4"}}`,
		},
		{
			name:  "numeric extension",
			theme: "AMBULANCE",
			item:  `{"theme":"AMBULANCE","id":{"root":"1.2.3","extension":4}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("health-history", 200, `{"result":[`+tc.item+`]}`)

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			op.Now = historyNow
			got, err := callTool(t, op, "history", "")
			if err != nil {
				t.Fatalf("history returned an error (code %q)", tara.CodeOf(err))
			}
			envelope, ok := got.(map[string]any)
			if !ok {
				t.Fatalf("history did not return an envelope")
			}
			if total, ok := envelope["total"].(int); !ok || total != 1 {
				t.Errorf("history total = %v, want 1", envelope["total"])
			}
			items := historyItems(t, got)
			if len(items) != 1 {
				t.Fatalf("history returned %d items, want 1", len(items))
			}
			item, ok := items[0].(map[string]any)
			if !ok {
				t.Fatalf("the item is not an object")
			}
			if theme, _ := item["theme"].(string); theme != tc.theme {
				t.Errorf("theme = %q, want %q", theme, tc.theme)
			}
			for _, field := range []string{"id", "record_id", "record_kind"} {
				if _, present := item[field]; present {
					t.Errorf("an item with a %s id still has %q", tc.name, field)
				}
			}
		})
	}
}

// TestHistoryOffset checks that the offset the agent gives is the offset of
// the envelope and that the items before it are left out.
func TestHistoryOffset(t *testing.T) {
	fc := newToolClient(t)
	fc.On("health-history", 200, `{"result":[{"theme":"AMBULANCE","id":{"extension":"1"}},`+
		`{"theme":"RECEPTION","id":{"extension":"2"}},{"theme":"DIAGNOSTIC_REPORTS",`+
		`"id":{"extension":"3"}}]}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	op.Now = historyNow
	got, err := callTool(t, op, "history", `{"offset":2}`)
	if err != nil {
		t.Fatalf("history returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "history", got, `{"items":[{"theme":"DIAGNOSTIC_REPORTS"}],`+
		`"total":3,"offset":2,"complete":true}`)
}

// TestHistoryWindow checks the window the tool builds from op.Now and the
// months argument, including the clamp and the default of sixty months.
func TestHistoryWindow(t *testing.T) {
	cases := []struct {
		name string
		args string
		now  time.Time // zero means historyNow
		from string
		to   string
	}{
		{name: "default is sixty months", args: "", from: "2021-03-15", to: "2026-03-15"},
		{name: "six months", args: `{"months":6}`, from: "2025-09-15", to: "2026-03-15"},
		{name: "zero is clamped to one", args: `{"months":0}`, from: "2026-02-15", to: "2026-03-15"},
		{name: "negative is clamped to one", args: `{"months":-6}`, from: "2026-02-15", to: "2026-03-15"},
		{name: "too many is clamped to 120", args: `{"months":500}`, from: "2016-03-15", to: "2026-03-15"},
		{
			name: "the end of a month keeps the last day of the target month",
			args: `{"months":1}`,
			now:  time.Date(2026, time.March, 31, 9, 0, 0, 0, time.UTC),
			from: "2026-02-28", to: "2026-03-31",
		},
		{
			name: "the end of a month in a leap year",
			args: `{"months":12}`,
			now:  time.Date(2024, time.February, 29, 9, 0, 0, 0, time.UTC),
			from: "2023-02-28", to: "2024-02-29",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("health-history", 200, `{"result":[]}`)

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			op.Now = historyNow
			if !tc.now.IsZero() {
				op.Now = tc.now
			}
			got, err := callTool(t, op, "history", tc.args)
			if err != nil {
				t.Fatalf("history returned an error (code %q)", tara.CodeOf(err))
			}
			taratest.RequireJSON(t, "history", got, `{"items":[],"total":0,"offset":0,"complete":true}`)

			reqs := fc.Requests()
			if len(reqs) != 1 {
				t.Fatalf("history made %d request(s), want 1", len(reqs))
			}
			req := reqs[0]
			if got := req.Query.Get("startFrom"); got != tc.from {
				t.Errorf("startFrom = %q, want %q", got, tc.from)
			}
			if got := req.Query.Get("dateTo"); got != tc.to {
				t.Errorf("dateTo = %q, want %q", got, tc.to)
			}
			if got := len(req.Query); got != 2 {
				t.Errorf("history sent %d query parameters, want 2", got)
			}
		})
	}
}

// TestHistoryBadOffset checks that an offset which cannot be honoured is
// refused: a negative one before the portal is asked at all, one past the end
// of the answer the portal sent after it.
func TestHistoryBadOffset(t *testing.T) {
	cases := []struct {
		name     string
		args     string
		requests int
	}{
		{name: "negative", args: `{"offset":-1}`, requests: 0},
		{name: "beyond the end", args: `{"offset":2}`, requests: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("health-history", 200, `{"result":[{"theme":"RECEPTION"}]}`)

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			op.Now = historyNow
			got, err := callTool(t, op, "history", tc.args)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("history returned code %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
			}
			if want := "bad_request: offset out of range"; err.Error() != want {
				t.Errorf("history error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("history returned a result together with an error")
			}

			if got := len(fc.Requests()); got != tc.requests {
				t.Errorf("history made %d request(s), want %d", got, tc.requests)
			}
			if got := len(fc.Refused()); got != 0 {
				t.Errorf("history attempted %d refused request(s), want 0", got)
			}
		})
	}
}

// TestHistoryUnknownArgument checks that an argument the tool does not declare
// is refused, with no request at all.
func TestHistoryUnknownArgument(t *testing.T) {
	fc := newToolClient(t)
	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())

	_, err := callTool(t, op, "history", `{"zz_unknown":1}`)
	if tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("history returned code %q for an unknown argument, want %q",
			tara.CodeOf(err), tara.CodeBadRequest)
	}
	if got, want := err.Error(), "bad_request: invalid arguments"; got != want {
		t.Errorf("history error text = %q, want %q", got, want)
	}
	if got := len(fc.Requests()); got != 0 {
		t.Errorf("history sent %d request(s) for an unknown argument, want 0", got)
	}
}

// requireHistoryExpected runs the history tool on its fixture and compares the
// envelope with the expected file of E4-S1. Neither side is printed on a
// mismatch: the fixture is a portal answer and never belongs in test output.
func requireHistoryExpected(t *testing.T, args string) {
	t.Helper()
	expected := taratest.Testdata(t, "expected/history.json")

	fc := newToolClient(t)
	fc.On("health-history", 200, taratest.Testdata(t, "health-history.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	op.Now = historyNow
	got, err := callTool(t, op, "history", args)
	if err != nil {
		t.Fatalf("history returned an error (code %q)", tara.CodeOf(err))
	}
	if got == nil {
		t.Fatalf("history returned no result")
	}
	if !reflect.DeepEqual(taratest.DecodeJSON(t, taratest.JSONText(t, got)), taratest.DecodeJSON(t, expected)) {
		t.Error("history does not match testdata/expected/history.json")
	}

	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("history made %d request(s), want 1", len(reqs))
	}
	req := reqs[0]
	if req.Endpoint != "health-history" {
		t.Errorf("history asked for %q, want %q", req.Endpoint, "health-history")
	}
	taratest.RequireAccept(t, "history", req, acceptAny)
	requirePersonalCode(t, "history", req, testSubject)
}

// TestHistoryMatchesExpected checks the projection of E4-S1 against the
// fixture, and that the tool declares the list output schema.
func TestHistoryMatchesExpected(t *testing.T) {
	requireHistoryExpected(t, `{"months":60,"offset":0}`)
	taratest.RequireJSON(t, "the output schema of history", taratest.ToolNamed(t, newTestService(), "history").OutputSchema, wantListSchema)
}

// TestHistoryNotTheAnswer checks that the result is the projection and not the
// portal's answer: the fields E4-S1 leaves out are gone, and the projected
// list still has one item per answer item.
func TestHistoryNotTheAnswer(t *testing.T) {
	fc := newToolClient(t)
	fc.On("health-history", 200, taratest.Testdata(t, "health-history.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	op.Now = historyNow
	got, err := callTool(t, op, "history", "")
	if err != nil {
		t.Fatalf("history returned an error (code %q)", tara.CodeOf(err))
	}
	envelope, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("history did not return an envelope")
	}
	if total, want := envelope["total"], 3; total != want {
		t.Errorf("history total = %v, want %d", total, want)
	}
	items, ok := envelope["items"].([]any)
	if !ok || len(items) != 3 {
		t.Fatalf("history returned %d items, want 3", len(items))
	}
	for i, item := range items {
		object, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("item %d is not an object", i)
		}
		for _, dropped := range []string{"id", "organizationCode", "source", "permedServiceType"} {
			if _, present := object[dropped]; present {
				t.Errorf("item %d keeps %q, which E4-S1 leaves out", i, dropped)
			}
		}
	}
}

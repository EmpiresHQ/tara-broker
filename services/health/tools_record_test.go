package health

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// recordID is the id of the document the record tests read. The id of a
// health-history document is base64 of its root and extension; this one is
// synthetic and names no person.
const recordID = "VEVTVC1SRUNPUkQ="

// recordCases is the media type, the fixture and the expected file of every
// kind of record, exactly as docs/plan/E4-health.md and E4-projections.md list
// them.
var recordCases = []struct {
	kind     string
	accept   string
	fixture  string
	expected string
}{
	{
		kind:     "examination",
		accept:   "application/vnd.health-portal.health-history.details.examination-report+json; version=1.0;charset=utf-8",
		fixture:  "health-history-item.examination.json",
		expected: "record.examination.json",
	},
	{
		kind:     "ambulance",
		accept:   "application/vnd.health-portal.health-history.details.ambulance-card+json;version=1.0;charset=utf-8",
		fixture:  "health-history-item.ambulance.json",
		expected: "record.ambulance.json",
	},
	{
		kind:     "epicrisis",
		accept:   "application/vnd.health-portal.health-history.details.epicrisis+json;version=1.0;charset=utf-8",
		fixture:  "health-history-item.epicrisis.json",
		expected: "record.epicrisis.json",
	},
}

// recordArguments is the argument object that reads the document of one kind.
func recordArguments(kind string) string {
	return `{"id":"` + recordID + `","kind":"` + kind + `"}`
}

// recordBodies are small answers of each kind. Each holds a field the
// projection keeps and fields it drops.
var recordBodies = map[string]string{
	"examination": `{"result":{"comments":["Kept"],"examinationReports":[{"name":"Kept"}],` +
		`"referrer":{"name":"Dropped"},"accessionNumber":"Dropped"}}`,
	"ambulance": `{"result":{"hasBeenRevived":false,"mainCause":{"code":"J30.9"},` +
		`"eventPlace":{"displayName":"Dropped"}}}`,
	"epicrisis": `{"result":{"visitStatus":"plaaniline","summary":{"content":"Kept","items":[]},` +
		`"referrer":{"name":"Dropped"}}}`,
}

// recordWants is exactly what the record tool must return for recordBodies.
var recordWants = map[string]string{
	"examination": `{"comments":["Kept"],"examinationReports":[{"name":"Kept"}]}`,
	"ambulance":   `{"hasBeenRevived":false,"mainCause":{"code":"J30.9"}}`,
	"epicrisis":   `{"visitStatus":"plaaniline","summary":{"content":"Kept","items":[]}}`,
}

// TestRecord checks the happy path of the record tool for every kind: one
// document, the fields the projection keeps, the media type of that kind, the
// id as the path argument and the subject's personal code.
func TestRecord(t *testing.T) {
	for _, tc := range recordCases {
		t.Run(tc.kind, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("health-history-item", 200, recordBodies[tc.kind])

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "record", recordArguments(tc.kind))
			if err != nil {
				t.Fatalf("record returned an error (code %q)", tara.CodeOf(err))
			}
			requireJSON(t, "record", got, recordWants[tc.kind])

			reqs := fc.Requests()
			if len(reqs) != 1 {
				t.Fatalf("record made %d request(s), want 1", len(reqs))
			}
			req := reqs[0]
			if req.Endpoint != "health-history-item" {
				t.Errorf("record asked for %q, want %q", req.Endpoint, "health-history-item")
			}
			if len(req.PathArgs) != 1 {
				t.Errorf("record sent %d path argument(s), want 1", len(req.PathArgs))
			}
			if id, ok := req.PathArgs["id"]; !ok || id != recordID {
				t.Errorf("record did not send the id argument unchanged as the id path argument")
			}
			requireAccept(t, "record "+tc.kind, req, tc.accept)
			requirePersonalCode(t, "record", req, testSubject)
			requireNoQuery(t, "record", req)
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("record made %d refused request(s), want 0", n)
			}
		})
	}
}

// TestRecordIdPassedUnchanged checks that the id reaches the client exactly as
// the agent wrote it: escaping is the client's work, not the tool's.
func TestRecordIdPassedUnchanged(t *testing.T) {
	const id = "VEVTVC+/UkVDT1JE="

	fc := newToolClient(t)
	fc.On("health-history-item", 200, `{"result":{"comments":[]}}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "record", `{"id":"`+id+`","kind":"examination"}`)
	if err != nil {
		t.Fatalf("record returned an error (code %q)", tara.CodeOf(err))
	}
	requireJSON(t, "record", got, `{"comments":[]}`)

	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("record made %d request(s), want 1", len(reqs))
	}
	if got := reqs[0].PathArgs["id"]; got != id {
		t.Errorf("record did not send the id argument unchanged as the id path argument")
	}
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("record made %d refused request(s), want 0", n)
	}
}

// TestRecordArguments checks that every argument the tool cannot honour is
// refused before the portal is asked: the id is required and not blank, the
// kind is one of the three, and neither may be null, of another type or
// accompanied by a key the tool does not declare.
func TestRecordArguments(t *testing.T) {
	const kinds = "kind must be examination, ambulance or epicrisis"
	cases := []struct {
		name string
		args string
		want string
	}{
		{name: "no arguments", args: "", want: "bad_request: id is required"},
		{name: "no id", args: `{"kind":"examination"}`, want: "bad_request: id is required"},
		{name: "empty id", args: `{"id":"","kind":"examination"}`, want: "bad_request: id is required"},
		{name: "blank id", args: `{"id":"   ","kind":"examination"}`, want: "bad_request: id is required"},
		{name: "no kind", args: `{"id":"` + recordID + `"}`, want: "bad_request: " + kinds},
		{
			name: "unknown kind",
			args: `{"id":"` + recordID + `","kind":"dental"}`,
			want: "bad_request: " + kinds,
		},
		{
			name: "kind of another type",
			args: `{"id":"` + recordID + `","kind":3}`,
			want: "bad_request: invalid arguments",
		},
		{
			name: "id of another type",
			args: `{"id":3,"kind":"examination"}`,
			want: "bad_request: invalid arguments",
		},
		{
			name: "null id",
			args: `{"id":null,"kind":"examination"}`,
			want: "bad_request: invalid arguments",
		},
		{
			name: "unknown argument",
			args: `{"id":"` + recordID + `","kind":"examination","zz_unknown":1}`,
			want: "bad_request: invalid arguments",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())

			got, err := callTool(t, op, "record", tc.args)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("record returned code %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
			}
			if err.Error() != tc.want {
				t.Errorf("record error text = %q, want %q", err.Error(), tc.want)
			}
			if got != nil {
				t.Errorf("record returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 0 {
				t.Errorf("record sent %d request(s), want 0", n)
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("record attempted %d refused request(s), want 0", n)
			}
		})
	}
}

// TestRecordTooLarge checks that a document which does not fit is refused
// whole: it is never cut, and no partial document reaches the agent.
func TestRecordTooLarge(t *testing.T) {
	fc := newToolClient(t)
	fc.On("health-history-item", 200,
		`{"result":{"comments":["`+strings.Repeat("x", listLimit)+`"]}}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "record", recordArguments("examination"))
	if tara.CodeOf(err) != tara.CodeUpstream {
		t.Fatalf("record returned code %q for an oversized document, want %q",
			tara.CodeOf(err), tara.CodeUpstream)
	}
	if want := "upstream_failure: document too large"; err.Error() != want {
		t.Errorf("record error text = %q, want %q", err.Error(), want)
	}
	if got != nil {
		t.Errorf("record returned a result together with an error")
	}
	if n := len(fc.Requests()); n != 1 {
		t.Errorf("record made %d request(s), want 1", n)
	}
}

// TestRecordMatchesExpected checks the projection of E4-S1 for every kind
// against its fixture, and the output schema of the tool. Neither side is
// printed on a mismatch: the fixture is a portal answer and never belongs in
// test output.
func TestRecordMatchesExpected(t *testing.T) {
	for _, tc := range recordCases {
		t.Run(tc.kind, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("health-history-item", 200, testdata(t, tc.fixture))

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "record", recordArguments(tc.kind))
			if err != nil {
				t.Fatalf("record returned an error (code %q)", tara.CodeOf(err))
			}
			if got == nil {
				t.Fatalf("record returned no result")
			}
			if !reflect.DeepEqual(decodeJSON(t, jsonText(t, got)),
				decodeJSON(t, testdata(t, "expected/"+tc.expected))) {
				t.Errorf("record %s does not match testdata/expected/%s", tc.kind, tc.expected)
			}
			requireJSON(t, "the output schema of record", toolNamed(t, "record").OutputSchema,
				`{"type": "object"}`)
		})
	}
}

// TestRecordSchema checks the descriptions an agent reads: the id is the Base64
// the history tool listed, and the theme of an entry says which kind reads it.
func TestRecordSchema(t *testing.T) {
	const (
		idDescription = `The id of the entry as the history tool listed it: ` +
			`standard padded Base64 of id.root and id.extension, joined by an underscore.`
		kindDescription = `Which document to read. The theme of a history entry names ` +
			`the kind: DIAGNOSTIC_REPORTS is examination, AMBULANCE is ambulance and ` +
			`RECEPTION is epicrisis.`
	)
	var schema struct {
		Properties map[string]struct {
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(toolNamed(t, "record").InputSchema, &schema); err != nil {
		t.Fatalf("the input schema of record is not a JSON object")
	}
	if got := schema.Properties["id"].Description; got != idDescription {
		t.Errorf("the description of id = %q, want %q", got, idDescription)
	}
	if got := schema.Properties["kind"].Description; got != kindDescription {
		t.Errorf("the description of kind = %q, want %q", got, kindDescription)
	}
}

// TestRecordUnreadableAnswer checks that an answer which does not hold one
// document object is refused before the projection: an array, a scalar, a null
// and a missing result all name no document, and projecting any of them would
// hand the agent an empty record as if it were a real one.
func TestRecordUnreadableAnswer(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{name: "array result", body: `{"result":[{"comments":["Kept"]}]}`},
		{name: "scalar result", body: `{"result":5}`},
		{name: "null result", body: `{"result":null}`},
		{name: "missing result", body: `{}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("health-history-item", 200, tc.body)

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "record", recordArguments("examination"))
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("record returned code %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unreadable answer"; err.Error() != want {
				t.Errorf("record error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("record returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 1 {
				t.Errorf("record made %d request(s), want 1", n)
			}
		})
	}
}

package health

import (
	"reflect"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// The media types the dental endpoints are read with, written out here so that
// the plugin's own copy is checked against them.
const (
	acceptDental      = "*/*"
	acceptDentalVisit = "*/*"
)

// dentalToothBody is a portal answer with the fields the dental tool keeps and
// a field it does not: Dropped is the portal's own and never reaches an agent.
const dentalToothBody = `{"result":[{"code":"73","statuses":[{"status":{"code":"L",` +
	`"displayName":"Lorem ips","surfaces":["9"]},"materialType":{"code":"1729285",` +
	`"displayName":"Lore"},"materialUsedInDentistry":null}],"toothType":"MOLAR",` +
	`"toothPlacement":"LOWER_LEFT","Dropped":"x"}]}`

// dentalToothWant is exactly what the tool must make of dentalToothBody.
const dentalToothWant = `{"code":"73","statuses":[{"status":{"code":"L",` +
	`"displayName":"Lorem ips","surfaces":["9"]},"materialType":{"code":"1729285",` +
	`"displayName":"Lore"},"materialUsedInDentistry":null}],"toothType":"MOLAR",` +
	`"toothPlacement":"LOWER_LEFT"}`

// dentalVisitBody is a portal answer of the dental visits. visitRefId,
// specialityCode and Dropped are the portal's own and never reach an agent.
const dentalVisitBody = `{"result":[{"effectiveTime":"2024-05-28T10:30:00",` +
	`"visitRefId":{"root":"1.3.6.1.4.1.28284.4.3.6.6.25","extension":"gsfg.gdwakjdvl"},` +
	`"doctor":"Peeter Pärn","specialityCode":"R566",` +
	`"organizationName":"Lorem ipsum dolor sit amet conse","Dropped":true}]}`

// dentalVisitWant is exactly what the tool must make of dentalVisitBody.
const dentalVisitWant = `{"effectiveTime":"2024-05-28T10:30:00","doctor":"Peeter Pärn",` +
	`"organizationName":"Lorem ipsum dolor sit amet conse"}`

// dentalWant is the whole result of the tool for the two bodies above.
const dentalWant = `{"dental":[` + dentalToothWant + `],"dental-visits":[` +
	dentalVisitWant + `]}`

// TestDental checks the happy path of the dental tool: one key per portal call,
// the fields the projection keeps, the two endpoints in the declared order, the
// media type of each, the subject's personal code and no query at all.
func TestDental(t *testing.T) {
	fc := newToolClient(t)
	fc.On("dental", 200, dentalToothBody)
	fc.On("dental-visits", 200, dentalVisitBody)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "dental", "")
	if err != nil {
		t.Fatalf("dental returned an error (code %q)", tara.CodeOf(err))
	}
	requireJSON(t, "dental", got, dentalWant)

	want := []struct {
		endpoint string
		accept   string
	}{
		{endpoint: "dental", accept: acceptDental},
		{endpoint: "dental-visits", accept: acceptDentalVisit},
	}
	reqs := fc.Requests()
	if len(reqs) != len(want) {
		t.Fatalf("dental made %d request(s), want %d", len(reqs), len(want))
	}
	for i, call := range want {
		if reqs[i].Endpoint != call.endpoint {
			t.Errorf("dental request %d asked for %q, want %q", i, reqs[i].Endpoint, call.endpoint)
		}
		requireAccept(t, "dental "+call.endpoint, reqs[i], call.accept)
		requirePersonalCode(t, "dental "+call.endpoint, reqs[i], testSubject)
		requireNoQuery(t, "dental "+call.endpoint, reqs[i])
	}
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("dental attempted %d refused request(s), want 0", n)
	}
}

// TestDentalMatchesExpected checks the projection of E4-S1 against the fixtures
// and the schemas the tool declares.
func TestDentalMatchesExpected(t *testing.T) {
	fc := newToolClient(t)
	fc.On("dental", 200, testdata(t, "dental.json"))
	fc.On("dental-visits", 200, testdata(t, "dental-visits.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "dental", "")
	if err != nil {
		t.Fatalf("dental returned an error (code %q)", tara.CodeOf(err))
	}
	if got == nil {
		t.Fatalf("dental returned no result")
	}
	// Neither side is printed on a mismatch: the fixture is a portal answer
	// and never belongs in test output.
	if !reflect.DeepEqual(decodeJSON(t, jsonText(t, got)),
		decodeJSON(t, testdata(t, "expected/dental.json"))) {
		t.Errorf("dental does not match testdata/expected/dental.json")
	}

	tool := toolNamed(t, "dental")
	requireJSON(t, "the input schema of dental", tool.InputSchema,
		`{"type":"object","properties":{},"additionalProperties":false}`)
	requireJSON(t, "the output schema of dental", tool.OutputSchema,
		`{"type":"object","properties":{"dental":{},"dental-visits":{}},`+
			`"required":["dental","dental-visits"]}`)
	if tool.Description == "" {
		t.Errorf("dental has no description")
	}
}

// TestDentalNotTheAnswer checks that the result is the projection and not the
// portal's answer: the fields E4-S1 leaves out are gone, and the keys are the
// endpoints the tool called.
func TestDentalNotTheAnswer(t *testing.T) {
	fc := newToolClient(t)
	fc.On("dental", 200, dentalToothBody)
	fc.On("dental-visits", 200, dentalVisitBody)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "dental", "")
	if err != nil {
		t.Fatalf("dental returned an error (code %q)", tara.CodeOf(err))
	}
	result, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("dental did not return an object")
	}
	for _, key := range []string{"dental", "dental-visits"} {
		items, ok := result[key].([]any)
		if !ok {
			t.Fatalf("dental %q is not a list", key)
		}
		if len(items) != 1 {
			t.Fatalf("dental %q has %d item(s), want 1", key, len(items))
		}
	}
	tooth, ok := result["dental"].([]any)[0].(map[string]any)
	if !ok {
		t.Fatalf("dental item is not an object")
	}
	if _, present := tooth["Dropped"]; present {
		t.Errorf("dental keeps %q, which E4-S1 leaves out", "Dropped")
	}
	visit, ok := result["dental-visits"].([]any)[0].(map[string]any)
	if !ok {
		t.Fatalf("dental-visits item is not an object")
	}
	for _, dropped := range []string{"visitRefId", "specialityCode", "Dropped"} {
		if _, present := visit[dropped]; present {
			t.Errorf("dental-visits keeps %q, which E4-S1 leaves out", dropped)
		}
	}
}

// TestDentalResourceDenied checks the rule for a 404: the key of that call says
// the portal refused the resource and the other call is still returned.
func TestDentalResourceDenied(t *testing.T) {
	for _, endpoint := range []string{"dental", "dental-visits"} {
		t.Run(endpoint, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("dental", 200, dentalToothBody)
			fc.On("dental-visits", 200, dentalVisitBody)
			fc.On(endpoint, 404, "TOPSECRET")

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "dental", "")
			if err != nil {
				t.Fatalf("dental returned an error (code %q) for a 404", tara.CodeOf(err))
			}
			denied := `{"error":"resource_denied"}`
			if endpoint == "dental" {
				requireJSON(t, "dental", got,
					`{"dental":`+denied+`,"dental-visits":[`+dentalVisitWant+`]}`)
			} else {
				requireJSON(t, "dental", got,
					`{"dental":[`+dentalToothWant+`],"dental-visits":`+denied+`}`)
			}
			if strings.Contains(jsonText(t, got), "TOPSECRET") {
				t.Errorf("dental result repeats the portal body")
			}
			if n := len(fc.Requests()); n != 2 {
				t.Errorf("dental made %d request(s), want 2", n)
			}
		})
	}
}

// TestDentalOtherErrorFailsTool checks that any error but a refused resource
// fails the whole tool with that error, and that no partial result reaches the
// agent — whichever of the two calls fails.
func TestDentalOtherErrorFailsTool(t *testing.T) {
	cases := []struct {
		name     string
		failing  string
		requests int
	}{
		{name: "the first call", failing: "dental", requests: 1},
		{name: "the second call", failing: "dental-visits", requests: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("dental", 200, dentalToothBody)
			fc.On("dental-visits", 200, dentalVisitBody)
			// A body the error must never repeat.
			fc.On(tc.failing, 500, "TOPSECRET")

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "dental", "")
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("dental returned code %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unexpected status 500"; err.Error() != want {
				t.Errorf("dental error text = %q, want %q", err.Error(), want)
			}
			if strings.Contains(err.Error(), "TOPSECRET") {
				t.Errorf("dental error repeats the portal body")
			}
			if got != nil {
				t.Errorf("dental returned a result together with an error")
			}
			if n := len(fc.Requests()); n != tc.requests {
				t.Errorf("dental made %d request(s), want %d", n, tc.requests)
			}
		})
	}
}

// TestDentalUnreadableAnswer checks that both answers are lists: a null, an
// object, a scalar and a missing result name no list at all, and a projected
// empty list would reach the agent as if the portal had said so.
func TestDentalUnreadableAnswer(t *testing.T) {
	bodies := []struct {
		name string
		body string
	}{
		{name: "null result", body: `{"result":null}`},
		{name: "object result", body: `{"result":{"code":"73"}}`},
		{name: "scalar result", body: `{"result":5}`},
		{name: "missing result", body: `{}`},
	}
	for _, endpoint := range []string{"dental", "dental-visits"} {
		requests := 1
		if endpoint == "dental-visits" {
			requests = 2
		}
		for _, b := range bodies {
			t.Run(endpoint+"/"+b.name, func(t *testing.T) {
				fc := newToolClient(t)
				fc.On("dental", 200, dentalToothBody)
				fc.On("dental-visits", 200, dentalVisitBody)
				fc.On(endpoint, 200, b.body)

				op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
				got, err := callTool(t, op, "dental", "")
				if tara.CodeOf(err) != tara.CodeUpstream {
					t.Fatalf("dental returned code %q, want %q",
						tara.CodeOf(err), tara.CodeUpstream)
				}
				if want := "upstream_failure: unreadable answer"; err.Error() != want {
					t.Errorf("dental error text = %q, want %q", err.Error(), want)
				}
				if got != nil {
					t.Errorf("dental returned a result together with an error")
				}
				if n := len(fc.Requests()); n != requests {
					t.Errorf("dental made %d request(s), want %d", n, requests)
				}
			})
		}
	}
}

// TestDentalResultTooLarge checks that a tool which is not paged refuses a
// result that does not fit whole, rather than cutting it.
func TestDentalResultTooLarge(t *testing.T) {
	fc := newToolClient(t)
	fc.On("dental", 200,
		`{"result":[{"toothType":"`+strings.Repeat("x", listLimit)+`"}]}`)
	fc.On("dental-visits", 200, `{"result":[]}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "dental", "")
	if tara.CodeOf(err) != tara.CodeUpstream {
		t.Fatalf("dental returned code %q for an oversized result, want %q",
			tara.CodeOf(err), tara.CodeUpstream)
	}
	if want := "upstream_failure: result too large"; err.Error() != want {
		t.Errorf("dental error text = %q, want %q", err.Error(), want)
	}
	if got != nil {
		t.Errorf("dental returned a result together with an error")
	}
	if n := len(fc.Requests()); n != 2 {
		t.Errorf("dental made %d request(s), want 2", n)
	}
}

// TestDentalUnknownArgument checks that an argument the tool does not declare
// is refused before the portal is asked at all.
func TestDentalUnknownArgument(t *testing.T) {
	for _, args := range []string{`{"zz_unknown":1}`, `{"offset":0}`, `{"since":"2020-01-01"}`} {
		t.Run(args, func(t *testing.T) {
			fc := newToolClient(t)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())

			got, err := callTool(t, op, "dental", args)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("dental returned code %q for an unknown argument, want %q",
					tara.CodeOf(err), tara.CodeBadRequest)
			}
			if want := "bad_request: invalid arguments"; err.Error() != want {
				t.Errorf("dental error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("dental returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 0 {
				t.Errorf("dental sent %d request(s), want 0", n)
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("dental attempted %d refused request(s), want 0", n)
			}
		})
	}
}

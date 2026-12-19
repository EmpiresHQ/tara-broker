package health

import (
	"reflect"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// immunizationBody is a portal answer with fields the immunizations tool keeps
// and fields it does not: lotNumber, organizationCode, sourceDocuments and
// calculatedNextImmunizationFrom are the portal's own and never reach an agent.
const immunizationBody = `{"result":[{"diseases":[{"code":"408",` +
	`"codeSystem":"1.3.6.1.4.1.28284.6.2.1.278.4","displayName":"XAJVJ-90"}],` +
	`"immunizationDate":"2021-07-15","preparation":"LOREMIPSU","lotNumber":"Dropped",` +
	`"doseQuantity":"lorem","sequenceNumber":1,"nextImmunizationFrom":"2023-11-27",` +
	`"performerName":"Juhan Tamm","doctorName":"Juhan Tamm","organizationName":"Clinic",` +
	`"organizationCode":"Dropped","sourceDocuments":[{"id":{"extension":"Dropped"}}],` +
	`"repeatedImmunization":{"type":"NEXT_IMMUNIZATION_SET","date":"2023-11-27"},` +
	`"calculatedNextImmunizationFrom":null}]}`

// immunizationWant is exactly what the tool must make of immunizationBody.
const immunizationWant = `{"diseases":[{"code":"408","displayName":"XAJVJ-90"}],` +
	`"immunizationDate":"2021-07-15","preparation":"LOREMIPSU","doseQuantity":"lorem",` +
	`"sequenceNumber":1,"nextImmunizationFrom":"2023-11-27",` +
	`"performerName":"Juhan Tamm","doctorName":"Juhan Tamm","organizationName":"Clinic",` +
	`"repeatedImmunization":{"type":"NEXT_IMMUNIZATION_SET","date":"2023-11-27"}}`

// recommendationBody is a portal answer of the recommendation endpoint. Its
// codeSystem is dropped; the nested diagnoses are kept whole.
const recommendationBody = `{"result":[{"diseases":[{"code":"740",` +
	`"codeSystem":"1.3.6.1.4.1.28284.6.2.1.278.4","displayName":"lorem ips"}],` +
	`"nextImmunizationDate":null,"reasonCode":"TETANUS_DIPHTHERIA_10_YEAR_REMINDER",` +
	`"diagnoses":[{"code":"D45","name":"lorem"}]}]}`

// recommendationWant is exactly what the tool must make of recommendationBody.
const recommendationWant = `{"diseases":[{"code":"740","displayName":"lorem ips"}],` +
	`"nextImmunizationDate":null,"reasonCode":"TETANUS_DIPHTHERIA_10_YEAR_REMINDER",` +
	`"diagnoses":[{"code":"D45","name":"lorem"}]}`

// immunizationsWant is the whole result of the tool for the two bodies above.
const immunizationsWant = `{"immunizations":[` + immunizationWant + `],` +
	`"immunization-recommendations":[` + recommendationWant + `]}`

// TestImmunizations checks the happy path of the immunizations tool: one key
// per portal call, the fields the projection keeps, the two endpoints in the
// declared order, the media type of each, the subject's personal code and no
// query at all.
func TestImmunizations(t *testing.T) {
	fc := newToolClient(t)
	fc.On("immunizations", 200, immunizationBody)
	fc.On("immunization-recommendations", 200, recommendationBody)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "immunizations", "")
	if err != nil {
		t.Fatalf("immunizations returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "immunizations", got, immunizationsWant)
	requireImmunizationRequests(t, fc)
}

// requireImmunizationRequests checks the two requests the tool must make, in
// the declared order and made for the operation's subject.
func requireImmunizationRequests(t *testing.T, fc *taratest.FakeClient) {
	t.Helper()
	want := []string{"immunizations", "immunization-recommendations"}
	reqs := fc.Requests()
	if len(reqs) != len(want) {
		t.Fatalf("immunizations made %d request(s), want %d", len(reqs), len(want))
	}
	for i, endpoint := range want {
		if reqs[i].Endpoint != endpoint {
			t.Errorf("immunizations request %d asked for %q, want %q", i, reqs[i].Endpoint, endpoint)
		}
		taratest.RequireAccept(t, "immunizations "+endpoint, reqs[i], acceptAny)
		requirePersonalCode(t, "immunizations "+endpoint, reqs[i], testSubject)
		taratest.RequireNoQuery(t, "immunizations "+endpoint, reqs[i])
	}
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("immunizations attempted %d refused request(s), want 0", n)
	}
}

// TestImmunizationsMatchesExpected checks the projection of E4-S1 against the
// fixture, and the schemas the tool declares.
func TestImmunizationsMatchesExpected(t *testing.T) {
	fc := newToolClient(t)
	fc.On("immunizations", 200, taratest.Testdata(t, "immunizations.json"))
	fc.On("immunization-recommendations", 200, taratest.Testdata(t, "immunization-recommendations.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "immunizations", "")
	if err != nil {
		t.Fatalf("immunizations returned an error (code %q)", tara.CodeOf(err))
	}
	if got == nil {
		t.Fatalf("immunizations returned no result")
	}
	// Neither side is printed on a mismatch: the fixture is a portal answer
	// and never belongs in test output.
	if !reflect.DeepEqual(taratest.DecodeJSON(t, taratest.JSONText(t, got)),
		taratest.DecodeJSON(t, taratest.Testdata(t, "expected/immunizations.json"))) {
		t.Errorf("immunizations does not match testdata/expected/immunizations.json")
	}

	tool := taratest.ToolNamed(t, newTestService(), "immunizations")
	taratest.RequireJSON(t, "the input schema of immunizations", tool.InputSchema,
		`{"type":"object","properties":{},"additionalProperties":false}`)
	taratest.RequireJSON(t, "the output schema of immunizations", tool.OutputSchema,
		`{"type":"object","properties":{"immunizations":{},`+
			`"immunization-recommendations":{}},`+
			`"required":["immunizations","immunization-recommendations"]}`)
	if tool.Description == "" {
		t.Errorf("immunizations has no description")
	}
}

// TestImmunizationsNotTheAnswer checks that the result is the projection and
// not the portal's answer: the fields E4-S1 leaves out are gone from both
// lists, and every item of the answer is still there.
func TestImmunizationsNotTheAnswer(t *testing.T) {
	fc := newToolClient(t)
	fc.On("immunizations", 200, taratest.Testdata(t, "immunizations.json"))
	fc.On("immunization-recommendations", 200, taratest.Testdata(t, "immunization-recommendations.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "immunizations", "")
	if err != nil {
		t.Fatalf("immunizations returned an error (code %q)", tara.CodeOf(err))
	}
	result, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("immunizations did not return an object")
	}
	for _, key := range []string{"immunizations", "immunization-recommendations"} {
		items, ok := result[key].([]any)
		if !ok {
			t.Fatalf("immunizations %q is not a list", key)
		}
		if len(items) == 0 {
			t.Fatalf("immunizations %q is empty", key)
		}
		for i, item := range items {
			object, ok := item.(map[string]any)
			if !ok {
				t.Fatalf("immunizations %q item %d is not an object", key, i)
			}
			for _, dropped := range []string{
				"lotNumber", "organizationCode", "sourceDocuments",
				"calculatedNextImmunizationFrom", "documentCreated",
			} {
				if _, present := object[dropped]; present {
					t.Errorf("immunizations %q item %d keeps %q, which E4-S1 leaves out", key, i, dropped)
				}
			}
		}
	}
}

// TestImmunizationsResourceDenied checks the rule for a 404: the key of that
// call says the portal refused the resource and the other call is still
// returned, so that one missing list does not hide the other.
func TestImmunizationsResourceDenied(t *testing.T) {
	for _, endpoint := range []string{"immunizations", "immunization-recommendations"} {
		t.Run(endpoint, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("immunizations", 200, immunizationBody)
			fc.On("immunization-recommendations", 200, recommendationBody)
			fc.On(endpoint, 404, "TOPSECRET")

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "immunizations", "")
			if err != nil {
				t.Fatalf("immunizations returned an error (code %q) for a 404", tara.CodeOf(err))
			}
			denied := `{"error":"resource_denied"}`
			if endpoint == "immunizations" {
				taratest.RequireJSON(t, "immunizations", got,
					`{"immunizations":`+denied+`,"immunization-recommendations":[`+
						recommendationWant+`]}`)
			} else {
				taratest.RequireJSON(t, "immunizations", got,
					`{"immunizations":[`+immunizationWant+`],"immunization-recommendations":`+
						denied+`}`)
			}
			if strings.Contains(taratest.JSONText(t, got), "TOPSECRET") {
				t.Errorf("immunizations result repeats the portal body")
			}
			if n := len(fc.Requests()); n != 2 {
				t.Errorf("immunizations made %d request(s), want 2", n)
			}
		})
	}
}

// TestImmunizationsUnreadableAnswer checks that the two answers are lists: a
// null, an object, a scalar and a missing result name no list at all, and a
// projected empty object would reach the agent as if the portal had said so.
func TestImmunizationsUnreadableAnswer(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{name: "null result", body: `{"result":null}`},
		{name: "object result", body: `{"result":{"immunizationDate":"2021-07-15"}}`},
		{name: "scalar result", body: `{"result":5}`},
		{name: "missing result", body: `{}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("immunizations", 200, tc.body)
			fc.On("immunization-recommendations", 200, recommendationBody)

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "immunizations", "")
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("immunizations returned code %q, want %q",
					tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unreadable answer"; err.Error() != want {
				t.Errorf("immunizations error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("immunizations returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 1 {
				t.Errorf("immunizations made %d request(s), want 1", n)
			}
		})
	}
}

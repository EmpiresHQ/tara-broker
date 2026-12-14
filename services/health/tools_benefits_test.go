package health

import (
	"reflect"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// acceptProsthesis is the media type the dental prosthesis benefit is read
// with, written out here so that the plugin's own copy is checked against it.
const acceptProsthesis = "application/vnd.health-portal.benefits.dental-prosthesis-benefit+json;version=1.0"

// benefitBody is a portal answer with fields the benefits tool keeps and a
// field it does not.
const benefitBody = `{"result":{"insurance":true,"benefitLevel":"NORMAL","balance":18.4,` +
	`"validFrom":"2024-04-03","validUntil":"2024-05-04","Dropped":"x"}}`

// benefitWant is exactly what the tool must make of benefitBody.
const benefitWant = `{"insurance":true,"benefitLevel":"NORMAL","balance":18.4,` +
	`"validFrom":"2024-04-03","validUntil":"2024-05-04"}`

// prosthesisBody is a portal answer of the prosthesis benefit. E4-S1 keeps
// that answer as it is: which fields it holds changes with the decision.
const prosthesisBody = `{"result":{"granted":false,"validFrom":"2024-04-03"}}`

// bloodTypeBody is a portal answer with fields the tool keeps and a field it
// does not.
const bloodTypeBody = `{"result":{"bloodType":"A","rhd":"positive","Dropped":true}}`

// bloodTypeWant is exactly what the tool must make of bloodTypeBody.
const bloodTypeWant = `{"bloodType":"A","rhd":"positive"}`

// benefitsWant is the whole result of the tool for the three bodies above.
const benefitsWant = `{"dental-benefit":` + benefitWant + `,` +
	`"dental-prosthesis-benefit":{"granted":false,"validFrom":"2024-04-03"},` +
	`"blood-type":` + bloodTypeWant + `}`

// TestBenefits checks the happy path of the benefits tool: one key per portal
// call, the fields the projection keeps, the three endpoints in the declared
// order, the media type of each, the subject's personal code and no query.
func TestBenefits(t *testing.T) {
	fc := newToolClient(t)
	fc.On("dental-benefit", 200, benefitBody)
	fc.On("dental-prosthesis-benefit", 200, prosthesisBody)
	fc.On("blood-type", 200, bloodTypeBody)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "benefits", "")
	if err != nil {
		t.Fatalf("benefits returned an error (code %q)", tara.CodeOf(err))
	}
	requireJSON(t, "benefits", got, benefitsWant)

	want := []struct {
		endpoint string
		accept   string
	}{
		{endpoint: "dental-benefit", accept: acceptAny},
		{endpoint: "dental-prosthesis-benefit", accept: acceptProsthesis},
		{endpoint: "blood-type", accept: acceptAny},
	}
	reqs := fc.Requests()
	if len(reqs) != len(want) {
		t.Fatalf("benefits made %d request(s), want %d", len(reqs), len(want))
	}
	for i, call := range want {
		if reqs[i].Endpoint != call.endpoint {
			t.Errorf("benefits request %d asked for %q, want %q", i, reqs[i].Endpoint, call.endpoint)
		}
		requireAccept(t, "benefits "+call.endpoint, reqs[i], call.accept)
		requirePersonalCode(t, "benefits "+call.endpoint, reqs[i], testSubject)
		requireNoQuery(t, "benefits "+call.endpoint, reqs[i])
	}
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("benefits attempted %d refused request(s), want 0", n)
	}
}

// TestBenefitsMatchesExpected checks the projection of E4-S1 against the
// fixtures, and the schemas the tool declares. The prosthesis benefit holds no
// data in the fixture, so its null is kept as the portal sent it.
func TestBenefitsMatchesExpected(t *testing.T) {
	fc := newToolClient(t)
	fc.On("dental-benefit", 200, testdata(t, "dental-benefit.json"))
	fc.On("dental-prosthesis-benefit", 200, testdata(t, "dental-prosthesis-benefit.json"))
	fc.On("blood-type", 200, testdata(t, "blood-type.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "benefits", "")
	if err != nil {
		t.Fatalf("benefits returned an error (code %q)", tara.CodeOf(err))
	}
	if got == nil {
		t.Fatalf("benefits returned no result")
	}
	// Neither side is printed on a mismatch: the fixture is a portal answer
	// and never belongs in test output.
	if !reflect.DeepEqual(decodeJSON(t, jsonText(t, got)),
		decodeJSON(t, testdata(t, "expected/benefits.json"))) {
		t.Errorf("benefits does not match testdata/expected/benefits.json")
	}

	tool := toolNamed(t, "benefits")
	requireJSON(t, "the input schema of benefits", tool.InputSchema,
		`{"type":"object","properties":{},"additionalProperties":false}`)
	requireJSON(t, "the output schema of benefits", tool.OutputSchema,
		`{"type":"object","properties":{"dental-benefit":{},`+
			`"dental-prosthesis-benefit":{},"blood-type":{}},`+
			`"required":["dental-benefit","dental-prosthesis-benefit","blood-type"]}`)
	if tool.Description == "" {
		t.Errorf("benefits has no description")
	}
}

// TestBenefitsNotTheAnswer checks that the result is the projection and not
// the portal's answer: the fields E4-S1 leaves out are gone, and the keys are
// the endpoints the tool called.
func TestBenefitsNotTheAnswer(t *testing.T) {
	fc := newToolClient(t)
	fc.On("dental-benefit", 200, benefitBody)
	fc.On("dental-prosthesis-benefit", 200, prosthesisBody)
	fc.On("blood-type", 200, bloodTypeBody)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "benefits", "")
	if err != nil {
		t.Fatalf("benefits returned an error (code %q)", tara.CodeOf(err))
	}
	result, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("benefits did not return an object")
	}
	for _, key := range []string{"dental-benefit", "dental-prosthesis-benefit", "blood-type"} {
		if _, present := result[key]; !present {
			t.Errorf("benefits has no key %q, which is the answer of one of its calls", key)
		}
	}
	for _, key := range []string{"dental-benefit", "blood-type"} {
		object, ok := result[key].(map[string]any)
		if !ok {
			t.Fatalf("benefits %q is not an object", key)
		}
		if _, present := object["Dropped"]; present {
			t.Errorf("benefits %q keeps %q, which E4-S1 leaves out", key, "Dropped")
		}
	}
}

// TestBenefitsResourceDenied checks the rule for a 404: the key of that call
// says the portal refused the resource and the other two are still returned.
func TestBenefitsResourceDenied(t *testing.T) {
	fc := newToolClient(t)
	fc.On("dental-benefit", 200, benefitBody)
	fc.On("dental-prosthesis-benefit", 404, "TOPSECRET")
	fc.On("blood-type", 200, bloodTypeBody)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "benefits", "")
	if err != nil {
		t.Fatalf("benefits returned an error (code %q) for a 404", tara.CodeOf(err))
	}
	requireJSON(t, "benefits", got,
		`{"dental-benefit":`+benefitWant+`,"dental-prosthesis-benefit":`+
			`{"error":"resource_denied"},"blood-type":`+bloodTypeWant+`}`)
	if strings.Contains(jsonText(t, got), "TOPSECRET") {
		t.Errorf("benefits result repeats the portal body")
	}
	if n := len(fc.Requests()); n != 3 {
		t.Errorf("benefits made %d request(s), want 3", n)
	}
}

// TestBenefitsOtherErrorFailsTool checks that any error but a refused resource
// fails the whole tool with that error, and that no partial result reaches the
// agent — whichever of the three calls fails.
func TestBenefitsOtherErrorFailsTool(t *testing.T) {
	cases := []struct {
		name     string
		failing  string
		requests int
	}{
		{name: "the first call", failing: "dental-benefit", requests: 1},
		{name: "the second call", failing: "dental-prosthesis-benefit", requests: 2},
		{name: "the third call", failing: "blood-type", requests: 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("dental-benefit", 200, benefitBody)
			fc.On("dental-prosthesis-benefit", 200, prosthesisBody)
			fc.On("blood-type", 200, bloodTypeBody)
			// A body the error must never repeat.
			fc.On(tc.failing, 500, "TOPSECRET")

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "benefits", "")
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("benefits returned code %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unexpected status 500"; err.Error() != want {
				t.Errorf("benefits error text = %q, want %q", err.Error(), want)
			}
			if strings.Contains(err.Error(), "TOPSECRET") {
				t.Errorf("benefits error repeats the portal body")
			}
			if got != nil {
				t.Errorf("benefits returned a result together with an error")
			}
			if n := len(fc.Requests()); n != tc.requests {
				t.Errorf("benefits made %d request(s), want %d", n, tc.requests)
			}
		})
	}
}

// TestBenefitsUnreadableAnswer checks that an answer which does not hold what
// its call needs is refused before the projection. A missing result names
// nothing on any of the three calls; the two projected answers must really be
// objects, because a null, an array or a scalar would otherwise reach the agent
// as an empty object the portal never sent. The prosthesis benefit is the one
// answer whose null E4-S1 keeps as the portal sent it, so its null is not a
// failure.
func TestBenefitsUnreadableAnswer(t *testing.T) {
	cases := []struct {
		name     string
		endpoint string
		body     string
		requests int
	}{
		{name: "no result for the dental benefit", endpoint: "dental-benefit", body: `{}`, requests: 1},
		{
			name:     "no result for the prosthesis benefit",
			endpoint: "dental-prosthesis-benefit", body: `{}`, requests: 2,
		},
		{name: "no result for the blood type", endpoint: "blood-type", body: `{}`, requests: 3},
		{name: "null dental benefit", endpoint: "dental-benefit", body: `{"result":null}`, requests: 1},
		{name: "array dental benefit", endpoint: "dental-benefit", body: `{"result":[]}`, requests: 1},
		{name: "scalar dental benefit", endpoint: "dental-benefit", body: `{"result":5}`, requests: 1},
		{name: "null blood type", endpoint: "blood-type", body: `{"result":null}`, requests: 3},
		{
			name:     "array blood type",
			endpoint: "blood-type", body: `{"result":[{"bloodType":"A"}]}`, requests: 3,
		},
		{name: "scalar blood type", endpoint: "blood-type", body: `{"result":"A"}`, requests: 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("dental-benefit", 200, benefitBody)
			fc.On("dental-prosthesis-benefit", 200, prosthesisBody)
			fc.On("blood-type", 200, bloodTypeBody)
			fc.On(tc.endpoint, 200, tc.body)

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "benefits", "")
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("benefits returned code %q, want %q",
					tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unreadable answer"; err.Error() != want {
				t.Errorf("benefits error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("benefits returned a result together with an error")
			}
			if n := len(fc.Requests()); n != tc.requests {
				t.Errorf("benefits made %d request(s), want %d", n, tc.requests)
			}
		})
	}
}

// TestBenefitsResultTooLarge checks that a tool which is not paged refuses a
// result that does not fit whole, rather than cutting it.
func TestBenefitsResultTooLarge(t *testing.T) {
	fc := newToolClient(t)
	fc.On("dental-benefit", 200,
		`{"result":{"benefitLevel":"`+strings.Repeat("x", listLimit)+`"}}`)
	fc.On("dental-prosthesis-benefit", 200, `{"result":null}`)
	fc.On("blood-type", 200, `{"result":{"bloodType":"A"}}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "benefits", "")
	if tara.CodeOf(err) != tara.CodeUpstream {
		t.Fatalf("benefits returned code %q for an oversized result, want %q",
			tara.CodeOf(err), tara.CodeUpstream)
	}
	if want := "upstream_failure: result too large"; err.Error() != want {
		t.Errorf("benefits error text = %q, want %q", err.Error(), want)
	}
	if got != nil {
		t.Errorf("benefits returned a result together with an error")
	}
	if n := len(fc.Requests()); n != 3 {
		t.Errorf("benefits made %d request(s), want 3", n)
	}
}

// TestBenefitsUnknownArgument checks that an argument the tool does not
// declare is refused before the portal is asked at all.
func TestBenefitsUnknownArgument(t *testing.T) {
	for _, args := range []string{`{"zz_unknown":1}`, `{"offset":0}`} {
		t.Run(args, func(t *testing.T) {
			fc := newToolClient(t)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())

			got, err := callTool(t, op, "benefits", args)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("benefits returned code %q for an unknown argument, want %q",
					tara.CodeOf(err), tara.CodeBadRequest)
			}
			if want := "bad_request: invalid arguments"; err.Error() != want {
				t.Errorf("benefits error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("benefits returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 0 {
				t.Errorf("benefits sent %d request(s), want 0", n)
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("benefits attempted %d refused request(s), want 0", n)
			}
		})
	}
}

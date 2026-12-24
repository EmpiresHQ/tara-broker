package health

import (
	"errors"
	"fmt"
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
	taratest.RequireJSON(t, "benefits", got, benefitsWant)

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
		taratest.RequireAccept(t, "benefits "+call.endpoint, reqs[i], call.accept)
		requirePersonalCode(t, "benefits "+call.endpoint, reqs[i], testSubject)
		taratest.RequireNoQuery(t, "benefits "+call.endpoint, reqs[i])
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
	fc.On("dental-benefit", 200, taratest.Testdata(t, "dental-benefit.json"))
	fc.On("dental-prosthesis-benefit", 200, taratest.Testdata(t, "dental-prosthesis-benefit.json"))
	fc.On("blood-type", 200, taratest.Testdata(t, "blood-type.json"))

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
	if !reflect.DeepEqual(taratest.DecodeJSON(t, taratest.JSONText(t, got)),
		taratest.DecodeJSON(t, taratest.Testdata(t, "expected/benefits.json"))) {
		t.Errorf("benefits does not match testdata/expected/benefits.json")
	}

	tool := taratest.ToolNamed(t, newTestService(), "benefits")
	taratest.RequireJSON(t, "the input schema of benefits", tool.InputSchema,
		`{"type":"object","properties":{},"additionalProperties":false}`)
	taratest.RequireJSON(t, "the output schema of benefits", tool.OutputSchema,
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
	taratest.RequireJSON(t, "benefits", got,
		`{"dental-benefit":`+benefitWant+`,"dental-prosthesis-benefit":`+
			`{"error":"resource_denied"},"blood-type":`+bloodTypeWant+`}`)
	if strings.Contains(taratest.JSONText(t, got), "TOPSECRET") {
		t.Errorf("benefits result repeats the portal body")
	}
	if n := len(fc.Requests()); n != 3 {
		t.Errorf("benefits made %d request(s), want 3", n)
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

// collectToolRow is one row of TestCollectToolsPortalErrors: a tool whose
// answer is gathered by collectResults, a valid argument string, the portal
// calls it makes in the declared order with a good 200 answer and an answer
// that projects above listLimit for each, and the arguments it must refuse.
type collectToolRow struct {
	name      string
	tool      string
	args      string
	endpoints []collectEndpoint
	badArgs   []string
}

// collectEndpoint is one portal call of a collectToolRow.
type collectEndpoint struct {
	name     string
	body     string
	tooLarge string
}

// TestCollectToolsPortalErrors checks the shared error rules of the tools whose
// answer collectResults gathers: an answer other than a refused resource fails
// the whole tool with that error, a 401 or 403 is tara.ErrMaybeExpired without
// the portal body, a result that does not fit whole is refused, and an unknown
// argument is refused before the portal is asked at all. The failure cases loop
// over every call of the row, in the declared order.
func TestCollectToolsPortalErrors(t *testing.T) {
	big := strings.Repeat("x", listLimit)
	rows := []collectToolRow{
		{
			name: "benefits",
			tool: "benefits",
			endpoints: []collectEndpoint{
				{
					name:     "dental-benefit",
					body:     benefitBody,
					tooLarge: `{"result":{"benefitLevel":"` + big + `"}}`,
				},
				{
					name:     "dental-prosthesis-benefit",
					body:     prosthesisBody,
					tooLarge: `{"result":{"padding":"` + big + `"}}`,
				},
				{
					name:     "blood-type",
					body:     bloodTypeBody,
					tooLarge: `{"result":{"bloodType":"` + big + `"}}`,
				},
			},
			badArgs: []string{`{"zz_unknown":1}`, `{"offset":0}`},
		},
		{
			name: "dental",
			tool: "dental",
			endpoints: []collectEndpoint{
				{
					name:     "dental",
					body:     dentalToothBody,
					tooLarge: `{"result":[{"toothType":"` + big + `"}]}`,
				},
				{
					name:     "dental-visits",
					body:     dentalVisitBody,
					tooLarge: `{"result":[{"doctor":"` + big + `"}]}`,
				},
			},
			badArgs: []string{`{"zz_unknown":1}`, `{"offset":0}`, `{"since":"2020-01-01"}`},
		},
		{
			name: "immunizations",
			tool: "immunizations",
			endpoints: []collectEndpoint{
				{
					name:     "immunizations",
					body:     immunizationBody,
					tooLarge: `{"result":[{"preparation":"` + big + `"}]}`,
				},
				{
					name:     "immunization-recommendations",
					body:     recommendationBody,
					tooLarge: `{"result":[{"reasonCode":"` + big + `"}]}`,
				},
			},
			badArgs: []string{`{"zz_unknown":1}`, `{"months":6}`},
		},
		{
			name: "profile",
			tool: "profile",
			endpoints: []collectEndpoint{
				{
					name:     "practitioner",
					body:     practitionerBody,
					tooLarge: `{"result":{"organizationName":"` + big + `"}}`,
				},
				{
					name:     "contact-details",
					body:     contactDetailsBody,
					tooLarge: `{"result":[{"redirectEmailAddress":"` + big + `"}]}`,
				},
				{
					name:     "ehic",
					body:     ehicBody,
					tooLarge: `{"result":{"insuranceValidUntil":"` + big + `"}}`,
				},
			},
			badArgs: []string{`{"zz_unknown":1}`, `{"offset":0}`, `{"id":"x"}`},
		},
		{
			name: "work",
			tool: "work",
			endpoints: []collectEndpoint{
				{
					name:     "work-incapacity",
					body:     workIncapacityBody,
					tooLarge: `{"result":{"workIncapacities":[{"doctorName":"` + big + `"}]}}`,
				},
				{
					name:     "work-ability",
					body:     workAbilityBody,
					tooLarge: `{"result":[{"note":"` + big + `"}]}`,
				},
			},
			badArgs: []string{`{"zz_unknown":1}`, `{"months":6}`, `{"offset":0}`},
		},
		{
			name: "overview",
			tool: "overview",
			endpoints: []collectEndpoint{
				{
					name:     "current-user",
					body:     overviewCurrentUserBody,
					tooLarge: `{"permissions":["` + big + `"]}`,
				},
				{
					name:     "practitioner",
					body:     overviewPractitionerBody,
					tooLarge: `{"result":{"organizationName":"` + big + `"}}`,
				},
				{
					name:     "dental-benefit",
					body:     overviewDentalBenefitBody,
					tooLarge: `{"result":{"benefitLevel":"` + big + `"}}`,
				},
				{
					name:     "appointments",
					body:     overviewAppointmentsBody,
					tooLarge: `{"result":[{"locationName":"` + big + `"}]}`,
				},
				{
					name:     "referrals",
					body:     overviewReferralsBody,
					tooLarge: `{"result":[{"displayName":"` + big + `"}]}`,
				},
				{
					name:     "prescriptions",
					body:     overviewPrescriptionsBody,
					tooLarge: `{"result":[{"prescriptionMeta":{"status":"` + big + `"}}]}`,
				},
			},
			badArgs: []string{`{"zz_unknown":1}`, `{"offset":0}`, `{"months":12}`, `{"id":"x"}`},
		},
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Run("other error", func(t *testing.T) {
				for i, failing := range row.endpoints {
					t.Run(failing.name, func(t *testing.T) {
						fc := collectToolClient(t, row)
						// A body the error must never repeat.
						fc.On(failing.name, 500, "TOPSECRET")

						op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
						got, err := callTool(t, op, row.tool, row.args)
						if tara.CodeOf(err) != tara.CodeUpstream {
							t.Fatalf("%s returned code %q, want %q", row.tool, tara.CodeOf(err), tara.CodeUpstream)
						}
						if want := "upstream_failure: unexpected status 500"; err.Error() != want {
							t.Errorf("%s error text = %q, want %q", row.tool, err.Error(), want)
						}
						if strings.Contains(err.Error(), "TOPSECRET") {
							t.Errorf("%s error repeats the portal body", row.tool)
						}
						if got != nil {
							t.Errorf("%s returned a result together with an error", row.tool)
						}
						if n := len(fc.Requests()); n != i+1 {
							t.Errorf("%s made %d request(s), want %d", row.tool, n, i+1)
						}
					})
				}
			})

			t.Run("maybe expired", func(t *testing.T) {
				for i, failing := range row.endpoints {
					for _, status := range []int{401, 403} {
						t.Run(fmt.Sprintf("%s/%d", failing.name, status), func(t *testing.T) {
							fc := collectToolClient(t, row)
							fc.On(failing.name, status, "TOPSECRET")

							op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
							got, err := callTool(t, op, row.tool, row.args)
							if !errors.Is(err, tara.ErrMaybeExpired) {
								t.Fatalf("%s error for status %d is not tara.ErrMaybeExpired", row.tool, status)
							}
							if strings.Contains(err.Error(), "TOPSECRET") {
								t.Errorf("%s error repeats the portal body", row.tool)
							}
							if got != nil {
								t.Errorf("%s returned a result together with an error", row.tool)
							}
							if n := len(fc.Requests()); n != i+1 {
								t.Errorf("%s made %d request(s), want %d", row.tool, n, i+1)
							}
						})
					}
				}
			})

			t.Run("result too large", func(t *testing.T) {
				for _, oversized := range row.endpoints {
					t.Run(oversized.name, func(t *testing.T) {
						fc := collectToolClient(t, row)
						fc.On(oversized.name, 200, oversized.tooLarge)

						op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
						got, err := callTool(t, op, row.tool, row.args)
						if tara.CodeOf(err) != tara.CodeUpstream {
							t.Fatalf("%s returned code %q for an oversized result, want %q",
								row.tool, tara.CodeOf(err), tara.CodeUpstream)
						}
						if want := "upstream_failure: result too large"; err.Error() != want {
							t.Errorf("%s error text = %q, want %q", row.tool, err.Error(), want)
						}
						if got != nil {
							t.Errorf("%s returned a result together with an error", row.tool)
						}
						if n := len(fc.Requests()); n != len(row.endpoints) {
							t.Errorf("%s made %d request(s), want %d", row.tool, n, len(row.endpoints))
						}
					})
				}
			})

			t.Run("unknown argument", func(t *testing.T) {
				for _, args := range row.badArgs {
					t.Run(args, func(t *testing.T) {
						fc := newToolClient(t)
						op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())

						got, err := callTool(t, op, row.tool, args)
						if tara.CodeOf(err) != tara.CodeBadRequest {
							t.Fatalf("%s returned code %q for an unknown argument, want %q",
								row.tool, tara.CodeOf(err), tara.CodeBadRequest)
						}
						if want := "bad_request: invalid arguments"; err.Error() != want {
							t.Errorf("%s error text = %q, want %q", row.tool, err.Error(), want)
						}
						if got != nil {
							t.Errorf("%s returned a result together with an error", row.tool)
						}
						if n := len(fc.Requests()); n != 0 {
							t.Errorf("%s sent %d request(s), want 0", row.tool, n)
						}
						if n := len(fc.Refused()); n != 0 {
							t.Errorf("%s attempted %d refused request(s), want 0", row.tool, n)
						}
					})
				}
			})
		})
	}
}

// collectToolClient registers the good 200 answer of every call of row on a
// fresh agent-mode fake client.
func collectToolClient(t *testing.T, row collectToolRow) *taratest.FakeClient {
	t.Helper()
	fc := newToolClient(t)
	for _, ep := range row.endpoints {
		fc.On(ep.name, 200, ep.body)
	}
	return fc
}

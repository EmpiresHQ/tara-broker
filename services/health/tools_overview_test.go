package health

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The media types the overview endpoints are read with, written out here so
// that the plugin's own copy is checked against them.
const (
	acceptOverviewPractitioner  = "application/vnd.health-portal.practitioner.details+json; version=2.0;charset=utf-8"
	acceptOverviewPrescriptions = "application/vnd.health-portal.prescription.list+json; version=4.0; charset=utf-8"
	acceptOverviewAny           = "*/*"
)

// The overview endpoints, in the order the tool calls them.
var overviewEndpoints = []string{
	"current-user",
	"practitioner",
	"dental-benefit",
	"appointments",
	"referrals",
	"prescriptions",
}

// overviewCurrentUserBody is a current-user answer: this endpoint answers the
// object itself, with no result wrapper. idCode, firstName, lastName and
// gender are the portal's own and never reach an agent through overview.
const overviewCurrentUserBody = `{"idCode":"` + testSubject + `",` +
	`"name":"MARI MAASIKAS","firstName":"MARI","lastName":"MAASIKAS",` +
	`"gender":"FEMALE","permissions":["FULL_ACCESS"],` +
	`"representationTypes":["SELF"],"roles":["PATIENT"]}`

// overviewCurrentUserWant is exactly what overview must make of
// overviewCurrentUserBody.
const overviewCurrentUserWant = `{"name":"MARI MAASIKAS",` +
	`"permissions":["FULL_ACCESS"],"representationTypes":["SELF"],` +
	`"roles":["PATIENT"]}`

// overviewPractitionerBody is a practitioner answer with the fields overview
// keeps and fields it leaves out.
const overviewPractitionerBody = `{"result":{"insured":true,` +
	`"insuredUntil":"2027-01-01","practitionerCode":"P66607",` +
	`"practitionerName":"MARI MAASIKAS","practitionerListName":"Q8244",` +
	`"organizationName":"Clinic","organizationRegCode":"92402380",` +
	`"Dropped":"x","contactQueryFailed":false,` +
	`"platform":{"code":"WA139","name":"Platform",` +
	`"url":"clinic.example"},"contacts":[{"phone":"123"}]}}`

// overviewPractitionerWant is exactly what overview must make of
// overviewPractitionerBody.
const overviewPractitionerWant = `{"insured":true,"insuredUntil":"2027-01-01",` +
	`"practitionerCode":"P66607","practitionerName":"MARI MAASIKAS",` +
	`"practitionerListName":"Q8244","organizationName":"Clinic",` +
	`"organizationRegCode":"92402380",` +
	`"platform":{"code":"WA139","name":"Platform","url":"clinic.example"}}`

// overviewDentalBenefitBody is a dental-benefit answer with a field overview
// leaves out.
const overviewDentalBenefitBody = `{"result":{"insurance":true,` +
	`"benefitLevel":"NORMAL","balance":18.4,"validFrom":"2026-01-01",` +
	`"validUntil":"2026-12-31","Dropped":1}}`

// overviewDentalBenefitWant is exactly what overview must make of
// overviewDentalBenefitBody.
const overviewDentalBenefitWant = `{"insurance":true,"benefitLevel":"NORMAL",` +
	`"balance":18.4,"validFrom":"2026-01-01","validUntil":"2026-12-31"}`

// overviewAppointmentsBody holds one appointment. Appointments are kept as the
// portal sent them, so even a field E4-S1 has not named yet is kept.
const overviewAppointmentsBody = `{"result":[{"id":"appointment-1",` +
	`"time":"2026-04-01T09:00:00","clinic":"Clinic","Dropped":"x"}]}`

// overviewAppointmentsWant is exactly what overview must make of
// overviewAppointmentsBody.
const overviewAppointmentsWant = `[{"id":"appointment-1",` +
	`"time":"2026-04-01T09:00:00","clinic":"Clinic","Dropped":"x"}]`

// overviewReferralsBody is a referrals answer with a field overview leaves out.
const overviewReferralsBody = `{"result":[{"idRoot":"1.2.3",` +
	`"idExtension":"4","documentCode":"55.8","dateCreated":"2026-01-02",` +
	`"serviceCode":"IGM186","displayName":"Cardiology","validFrom":"2026-01-02",` +
	`"validUntil":"2026-06-01","status":"ACTIVE","performer":{"name":"Dr"},` +
	`"isBookableReferral":true,"isExpired":false,"Dropped":"x"}]}`

// overviewReferralsWant is exactly what overview must make of
// overviewReferralsBody.
const overviewReferralsWant = `[{"idRoot":"1.2.3","idExtension":"4",` +
	`"documentCode":"55.8","dateCreated":"2026-01-02","serviceCode":"IGM186",` +
	`"displayName":"Cardiology","validFrom":"2026-01-02",` +
	`"validUntil":"2026-06-01","status":"ACTIVE","performer":{"name":"Dr"},` +
	`"isBookableReferral":true,"isExpired":false}]`

// overviewPrescriptionsBody is a prescriptions answer with the fields overview
// keeps and the fields the longer prescriptions tool keeps but overview drops.
const overviewPrescriptionsBody = `{"result":[{"prescriptionMeta":{` +
	`"id":"Dropped","status":"SOLD","type":"Dropped","created":"2026-01-02",` +
	`"validFrom":"Dropped","validUntil":"2026-02-02","frequency":"Dropped"},` +
	`"treatment":{"activeIngredients":[{"ingredientName":"Amoxicillin",` +
	`"amount":"Dropped"}],"diagnosis":"Dropped"},` +
	`"issued":{"issuedMedicationExtended":[{"medicationName":"Amoxicillin 500 mg",` +
	`"medicationAmount":{"medicationCount":10}}],"issuedDate":"Dropped"},` +
	`"creator":{"name":"Dropped"},"Dropped":"x"}]}`

// overviewPrescriptionsWant is exactly what overview must make of
// overviewPrescriptionsBody.
const overviewPrescriptionsWant = `[{"prescriptionMeta":{"status":"SOLD",` +
	`"created":"2026-01-02","validUntil":"2026-02-02"},` +
	`"treatment":{"activeIngredients":[{"ingredientName":"Amoxicillin"}]},` +
	`"issued":{"issuedMedicationExtended":[{"medicationName":"Amoxicillin 500 mg"}]}}]`

// overviewWant is the whole result of the tool for the bodies above.
const overviewWant = `{"current-user":` + overviewCurrentUserWant + `,` +
	`"practitioner":` + overviewPractitionerWant + `,` +
	`"dental-benefit":` + overviewDentalBenefitWant + `,` +
	`"appointments":` + overviewAppointmentsWant + `,` +
	`"referrals":` + overviewReferralsWant + `,` +
	`"prescriptions":` + overviewPrescriptionsWant + `}`

// overviewProjectedValue is the projected value of one endpoint for the bodies
// above, when that call answers 200.
func overviewProjectedValue(endpoint string) string {
	switch endpoint {
	case "current-user":
		return overviewCurrentUserWant
	case "practitioner":
		return overviewPractitionerWant
	case "dental-benefit":
		return overviewDentalBenefitWant
	case "appointments":
		return overviewAppointmentsWant
	case "referrals":
		return overviewReferralsWant
	default:
		return overviewPrescriptionsWant
	}
}

// overviewOKBodies registers the 200 answers of every overview call on fc.
func overviewOKBodies(fc *taratest.FakeClient) {
	fc.On("current-user", 200, overviewCurrentUserBody)
	fc.On("practitioner", 200, overviewPractitionerBody)
	fc.On("dental-benefit", 200, overviewDentalBenefitBody)
	fc.On("appointments", 200, overviewAppointmentsBody)
	fc.On("referrals", 200, overviewReferralsBody)
	fc.On("prescriptions", 200, overviewPrescriptionsBody)
}

// overviewAccept is the Accept header each overview call must send.
func overviewAccept(endpoint string) string {
	switch endpoint {
	case "practitioner":
		return acceptOverviewPractitioner
	case "prescriptions":
		return acceptOverviewPrescriptions
	default:
		return acceptOverviewAny
	}
}

// TestOverview checks the happy path of the overview tool: one key per portal
// call, the exact projection of each, the endpoints in the declared order, the
// media type of each, the subject's personal code, the twelve-month window of
// prescriptions and no other query.
func TestOverview(t *testing.T) {
	fc := newToolClient(t)
	overviewOKBodies(fc)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	op.Now = time.Date(2026, time.March, 15, 12, 0, 0, 0, time.UTC)
	got, err := callTool(t, op, "overview", "")
	if err != nil {
		t.Fatalf("overview returned an error (code %q)", tara.CodeOf(err))
	}
	if got == nil {
		t.Fatalf("overview returned no result")
	}
	if !reflect.DeepEqual(decodeJSON(t, jsonText(t, got)), decodeJSON(t, overviewWant)) {
		t.Errorf("overview result does not match the expected projection")
	}

	reqs := fc.Requests()
	if len(reqs) != len(overviewEndpoints) {
		t.Fatalf("overview made %d request(s), want %d", len(reqs), len(overviewEndpoints))
	}
	for i, endpoint := range overviewEndpoints {
		req := reqs[i]
		if req.Endpoint != endpoint {
			t.Errorf("overview request %d asked for %q, want %q", i, req.Endpoint, endpoint)
		}
		requireAccept(t, "overview "+endpoint, req, overviewAccept(endpoint))
		requirePersonalCode(t, "overview "+endpoint, req, testSubject)
		if endpoint != "prescriptions" {
			requireNoQuery(t, "overview "+endpoint, req)
			continue
		}
		if got, want := req.Query.Get("startDate"), "2025-03-15"; got != want {
			t.Errorf("overview prescriptions startDate = %q, want %q", got, want)
		}
		if got, want := req.Query.Get("endDate"), "2026-03-15"; got != want {
			t.Errorf("overview prescriptions endDate = %q, want %q", got, want)
		}
		if got, want := req.Query.Get("requestTypes"), "SOLD,WRITTEN"; got != want {
			t.Errorf("overview prescriptions requestTypes = %q, want %q", got, want)
		}
		if n := len(req.Query); n != 3 {
			t.Errorf("overview prescriptions sent %d query parameter(s), want 3", n)
		}
	}
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("overview attempted %d refused request(s), want 0", n)
	}
}

// TestOverviewMatchesExpected checks the projection of E4-S1 against the
// fixtures and the schemas the tool declares.
func TestOverviewMatchesExpected(t *testing.T) {
	fc := newToolClient(t)
	fc.On("current-user", 200, testdata(t, "current-user.json"))
	fc.On("practitioner", 200, testdata(t, "practitioner.json"))
	fc.On("dental-benefit", 200, testdata(t, "dental-benefit.json"))
	fc.On("appointments", 200, testdata(t, "appointments.json"))
	fc.On("referrals", 200, testdata(t, "referrals.json"))
	fc.On("prescriptions", 200, testdata(t, "prescriptions.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "overview", "")
	if err != nil {
		t.Fatalf("overview returned an error (code %q)", tara.CodeOf(err))
	}
	if got == nil {
		t.Fatalf("overview returned no result")
	}
	// Neither side is printed on a mismatch: the fixture is a portal answer
	// and never belongs in test output.
	if !reflect.DeepEqual(decodeJSON(t, jsonText(t, got)),
		decodeJSON(t, testdata(t, "expected/overview.json"))) {
		t.Errorf("overview does not match testdata/expected/overview.json")
	}

	tool := toolNamed(t, "overview")
	requireJSON(t, "the input schema of overview", tool.InputSchema,
		`{"type":"object","properties":{},"additionalProperties":false}`)
	requireJSON(t, "the output schema of overview", tool.OutputSchema, `{
  "type": "object",
  "properties": {
    "current-user": {},
    "practitioner": {
      "type": "object",
      "properties": {
        "insured": {"type": "boolean"},
        "insuredUntil": {"type": "string"},
        "practitionerName": {"type": "string"},
        "practitionerCode": {"type": "string"},
        "practitionerListName": {"type": "string"},
        "organizationName": {"type": "string"},
        "organizationRegCode": {"type": "string"},
        "platform": {
          "type": "object",
          "properties": {
            "name": {"type": "string"},
            "code": {"type": "string"},
            "url": {"type": "string"}
          }
        },
        "error": {"type": "string"}
      }
    },
    "dental-benefit": {},
    "appointments": {},
    "referrals": {},
    "prescriptions": {}
  },
  "required": ["current-user", "practitioner", "dental-benefit", "appointments", "referrals", "prescriptions"]
}`)
	if tool.Description == "" {
		t.Errorf("overview has no description")
	}
}

// TestOverviewNotTheAnswer checks that the result is the projection and not the
// portal's answer: the fields E4-S1 leaves out are gone, and the keys are the
// endpoints the tool called.
func TestOverviewNotTheAnswer(t *testing.T) {
	fc := newToolClient(t)
	overviewOKBodies(fc)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "overview", "")
	if err != nil {
		t.Fatalf("overview returned an error (code %q)", tara.CodeOf(err))
	}
	result, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("overview did not return an object")
	}
	for _, endpoint := range overviewEndpoints {
		if _, present := result[endpoint]; !present {
			t.Errorf("overview has no key %q, which is the answer of one of its calls", endpoint)
		}
	}
	if n := len(result); n != len(overviewEndpoints) {
		t.Errorf("overview has %d key(s), want %d", n, len(overviewEndpoints))
	}

	current, ok := result["current-user"].(map[string]any)
	if !ok {
		t.Fatalf("overview current-user is not an object")
	}
	for _, dropped := range []string{"idCode", "firstName", "lastName", "gender"} {
		if _, present := current[dropped]; present {
			t.Errorf("overview current-user keeps %q, which E4-S1 leaves out", dropped)
		}
	}

	practitioner, ok := result["practitioner"].(map[string]any)
	if !ok {
		t.Fatalf("overview practitioner is not an object")
	}
	for _, dropped := range []string{"contacts", "Dropped", "contactQueryFailed"} {
		if _, present := practitioner[dropped]; present {
			t.Errorf("overview practitioner keeps %q, which E4-S1 leaves out", dropped)
		}
	}
	for _, kept := range []string{"organizationRegCode", "practitionerCode", "practitionerListName", "platform"} {
		if _, present := practitioner[kept]; !present {
			t.Errorf("overview practitioner does not keep %q", kept)
		}
	}

	benefit, ok := result["dental-benefit"].(map[string]any)
	if !ok {
		t.Fatalf("overview dental-benefit is not an object")
	}
	if _, present := benefit["Dropped"]; present {
		t.Errorf("overview dental-benefit keeps %q, which is not in the projection", "Dropped")
	}

	prescriptions, ok := result["prescriptions"].([]any)
	if !ok || len(prescriptions) != 1 {
		t.Fatalf("overview prescriptions is not a list of one item")
	}
	prescription, ok := prescriptions[0].(map[string]any)
	if !ok {
		t.Fatalf("overview prescriptions item is not an object")
	}
	meta, ok := prescription["prescriptionMeta"].(map[string]any)
	if !ok {
		t.Fatalf("overview prescriptions item has no prescriptionMeta object")
	}
	for _, dropped := range []string{"id", "type", "validFrom", "frequency"} {
		if _, present := meta[dropped]; present {
			t.Errorf("overview prescriptions keeps prescriptionMeta.%s, which E4-S1 leaves out", dropped)
		}
	}
	for _, dropped := range []string{"treatment", "issued"} {
		part, ok := prescription[dropped].(map[string]any)
		if !ok {
			t.Fatalf("overview prescriptions item has no %s object", dropped)
		}
		if dropped == "treatment" {
			if _, present := part["diagnosis"]; present {
				t.Errorf("overview prescriptions keeps treatment.diagnosis, which E4-S1 leaves out")
			}
		} else if _, present := part["issuedDate"]; present {
			t.Errorf("overview prescriptions keeps issued.issuedDate, which E4-S1 leaves out")
		}
	}
	if _, present := prescription["creator"]; present {
		t.Errorf("overview prescriptions keeps %q, which E4-S1 leaves out", "creator")
	}
}

// TestOverviewResourceDenied checks the rule for a 404: the key of that call
// says the portal refused the resource and the other five are still returned.
func TestOverviewResourceDenied(t *testing.T) {
	for _, failing := range overviewEndpoints {
		t.Run(failing, func(t *testing.T) {
			fc := newToolClient(t)
			overviewOKBodies(fc)
			fc.On(failing, 404, "TOPSECRET")

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "overview", "")
			if err != nil {
				t.Fatalf("overview returned an error (code %q) for a 404", tara.CodeOf(err))
			}
			if got == nil {
				t.Fatalf("overview returned no result for a 404")
			}
			result, ok := got.(map[string]any)
			if !ok {
				t.Fatalf("overview did not return an object")
			}
			for _, endpoint := range overviewEndpoints {
				if endpoint == failing {
					want := decodeJSON(t, `{"error":"resource_denied"}`)
					if !reflect.DeepEqual(result[endpoint], want) {
						t.Errorf("overview %s is not the resource_denied placeholder for a 404", endpoint)
					}
					continue
				}
				want := decodeJSON(t, overviewProjectedValue(endpoint))
				if !reflect.DeepEqual(result[endpoint], want) {
					t.Errorf("overview %s does not hold its projection when %s answered 404",
						endpoint, failing)
				}
			}
			if strings.Contains(jsonText(t, got), "TOPSECRET") {
				t.Errorf("overview result repeats the portal body")
			}
			if n := len(fc.Requests()); n != len(overviewEndpoints) {
				t.Errorf("overview made %d request(s), want %d", n, len(overviewEndpoints))
			}
		})
	}
}

// TestOverviewOtherErrorFailsTool checks that any error but a refused resource
// fails the whole tool with that error, and that no partial result reaches the
// agent — whichever of the calls fails.
func TestOverviewOtherErrorFailsTool(t *testing.T) {
	for i, failing := range overviewEndpoints {
		t.Run(failing, func(t *testing.T) {
			fc := newToolClient(t)
			overviewOKBodies(fc)
			// A body the error must never repeat.
			fc.On(failing, 500, "TOPSECRET")

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "overview", "")
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("overview returned code %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unexpected status 500"; err.Error() != want {
				t.Errorf("overview error text = %q, want %q", err.Error(), want)
			}
			if strings.Contains(err.Error(), "TOPSECRET") {
				t.Errorf("overview error repeats the portal body")
			}
			if got != nil {
				t.Errorf("overview returned a result together with an error")
			}
			if n, want := len(fc.Requests()), i+1; n != want {
				t.Errorf("overview made %d request(s), want %d", n, want)
			}
		})
	}
}

// TestOverviewMaybeExpiredFailsTool checks that a 401 or 403 on any call fails
// the whole tool with tara.ErrMaybeExpired.
func TestOverviewMaybeExpiredFailsTool(t *testing.T) {
	for i, failing := range overviewEndpoints {
		for _, status := range []int{401, 403} {
			t.Run(fmt.Sprintf("%s/%d", failing, status), func(t *testing.T) {
				fc := newToolClient(t)
				overviewOKBodies(fc)
				fc.On(failing, status, "TOPSECRET")

				op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
				got, err := callTool(t, op, "overview", "")
				if !errors.Is(err, tara.ErrMaybeExpired) {
					t.Fatalf("overview error for status %d is not tara.ErrMaybeExpired", status)
				}
				if strings.Contains(err.Error(), "TOPSECRET") {
					t.Errorf("overview error repeats the portal body")
				}
				if got != nil {
					t.Errorf("overview returned a result together with an error")
				}
				if n, want := len(fc.Requests()), i+1; n != want {
					t.Errorf("overview made %d request(s), want %d", n, want)
				}
			})
		}
	}
}

// TestOverviewUnreadableAnswer checks that each answer has the shape its call
// needs: current-user, practitioner and dental-benefit are objects, and
// appointments, referrals and prescriptions are lists. A missing result names
// nothing; a null, an array or a scalar on an object call and a null, an object
// or a scalar on a list call would otherwise reach the agent as an empty value
// the portal never sent.
func TestOverviewUnreadableAnswer(t *testing.T) {
	cases := []struct {
		name     string
		endpoint string
		body     string
		requests int
	}{
		{name: "null current-user", endpoint: "current-user", body: `null`, requests: 1},
		{name: "array current-user", endpoint: "current-user", body: `[]`, requests: 1},
		{name: "scalar current-user", endpoint: "current-user", body: `"x"`, requests: 1},
		{name: "not JSON current-user", endpoint: "current-user", body: `not json`, requests: 1},
		{name: "missing result for practitioner", endpoint: "practitioner", body: `{}`, requests: 2},
		{name: "null practitioner", endpoint: "practitioner", body: `{"result":null}`, requests: 2},
		{name: "array practitioner", endpoint: "practitioner", body: `{"result":[]}`, requests: 2},
		{name: "scalar practitioner", endpoint: "practitioner", body: `{"result":5}`, requests: 2},
		{name: "missing result for dental-benefit", endpoint: "dental-benefit", body: `{}`, requests: 3},
		{name: "null dental-benefit", endpoint: "dental-benefit", body: `{"result":null}`, requests: 3},
		{name: "array dental-benefit", endpoint: "dental-benefit", body: `{"result":[]}`, requests: 3},
		{name: "scalar dental-benefit", endpoint: "dental-benefit", body: `{"result":"x"}`, requests: 3},
		{name: "missing result for appointments", endpoint: "appointments", body: `{}`, requests: 4},
		{name: "null appointments", endpoint: "appointments", body: `{"result":null}`, requests: 4},
		{name: "object appointments", endpoint: "appointments", body: `{"result":{}}`, requests: 4},
		{name: "scalar appointments", endpoint: "appointments", body: `{"result":5}`, requests: 4},
		{name: "missing result for referrals", endpoint: "referrals", body: `{}`, requests: 5},
		{name: "null referrals", endpoint: "referrals", body: `{"result":null}`, requests: 5},
		{name: "object referrals", endpoint: "referrals", body: `{"result":{}}`, requests: 5},
		{name: "scalar referrals", endpoint: "referrals", body: `{"result":5}`, requests: 5},
		{name: "missing result for prescriptions", endpoint: "prescriptions", body: `{}`, requests: 6},
		{name: "null prescriptions", endpoint: "prescriptions", body: `{"result":null}`, requests: 6},
		{name: "object prescriptions", endpoint: "prescriptions", body: `{"result":{}}`, requests: 6},
		{name: "scalar prescriptions", endpoint: "prescriptions", body: `{"result":5}`, requests: 6},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			overviewOKBodies(fc)
			fc.On(tc.endpoint, 200, tc.body)

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "overview", "")
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("overview returned code %q, want %q",
					tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unreadable answer"; err.Error() != want {
				t.Errorf("overview error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("overview returned a result together with an error")
			}
			if n := len(fc.Requests()); n != tc.requests {
				t.Errorf("overview made %d request(s), want %d", n, tc.requests)
			}
		})
	}
}

// TestOverviewResultTooLarge checks that a tool which is not paged refuses a
// result that does not fit whole, rather than cutting it.
func TestOverviewResultTooLarge(t *testing.T) {
	fc := newToolClient(t)
	fc.On("current-user", 200, `{"name":"MARI MAASIKAS"}`)
	fc.On("practitioner", 200,
		`{"result":{"organizationName":"`+strings.Repeat("x", listLimit)+`"}}`)
	fc.On("dental-benefit", 200, `{"result":{}}`)
	fc.On("appointments", 200, `{"result":[]}`)
	fc.On("referrals", 200, `{"result":[]}`)
	fc.On("prescriptions", 200, `{"result":[]}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "overview", "")
	if tara.CodeOf(err) != tara.CodeUpstream {
		t.Fatalf("overview returned code %q for an oversized result, want %q",
			tara.CodeOf(err), tara.CodeUpstream)
	}
	if want := "upstream_failure: result too large"; err.Error() != want {
		t.Errorf("overview error text = %q, want %q", err.Error(), want)
	}
	if got != nil {
		t.Errorf("overview returned a result together with an error")
	}
	if n := len(fc.Requests()); n != len(overviewEndpoints) {
		t.Errorf("overview made %d request(s), want %d", n, len(overviewEndpoints))
	}
}

// TestOverviewUnknownArgument checks that an argument the tool does not declare
// is refused before the portal is asked at all.
func TestOverviewUnknownArgument(t *testing.T) {
	for _, args := range []string{`{"zz_unknown":1}`, `{"offset":0}`, `{"months":12}`, `{"id":"x"}`} {
		t.Run(args, func(t *testing.T) {
			fc := newToolClient(t)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())

			got, err := callTool(t, op, "overview", args)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("overview returned code %q for an unknown argument, want %q",
					tara.CodeOf(err), tara.CodeBadRequest)
			}
			if want := "bad_request: invalid arguments"; err.Error() != want {
				t.Errorf("overview error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("overview returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 0 {
				t.Errorf("overview sent %d request(s), want 0", n)
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("overview attempted %d refused request(s), want 0", n)
			}
		})
	}
}

// TestOverviewHasPlatform checks that overview as a represented child keeps the
// practitioner platform and the practice codes through the real core.
func TestOverviewHasPlatform(t *testing.T) {
	c, p, svc := newIntegrationCore(t)
	completeIntegrationLogin(t, c, p)
	fakeportal.Eventually(t, func() bool {
		actors, err := c.Actors(integrationService)
		return err == nil && len(actors) == 2
	})
	p.SetData("/api/settings/practitioner", integrationChildID, testdata(t, "practitioner.json"))
	p.SetData("/api/benefits/dental-benefit", integrationChildID, testdata(t, "dental-benefit.json"))
	p.SetData("/api/appointments", integrationChildID, testdata(t, "appointments.json"))
	p.SetData("/api/referrals", integrationChildID, testdata(t, "referrals.json"))
	p.SetData("/api/prescriptions", integrationChildID, testdata(t, "prescriptions.json"))

	overview := integrationTool(t, svc, "overview")
	result, subject, err := c.Run(context.Background(), integrationService, integrationChildID,
		tara.RunHooks{},
		func(ctx context.Context, op *tara.Op) (any, error) {
			return overview.Handler(ctx, op, json.RawMessage(`{}`))
		})
	if err != nil {
		t.Fatalf("overview returned an error (code %q)", tara.CodeOf(err))
	}
	if subject.ID != integrationChildID {
		t.Fatalf("overview reported a subject that is not the child")
	}
	if result == nil {
		t.Fatalf("overview returned no result")
	}
	output, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("overview did not return an object")
	}
	practitioner, ok := output["practitioner"].(map[string]any)
	if !ok {
		t.Fatalf("overview practitioner is not an object")
	}
	wantPractice := `{"insured":true,"insuredUntil":"2019-08-17",` +
		`"practitionerCode":"P66607","practitionerName":"MARI MAASIKAS",` +
		`"practitionerListName":"Q8244","organizationName":"Lorem ipsum dolor",` +
		`"organizationRegCode":"92402380",` +
		`"platform":{"code":"WA139","name":"Lorem ipsum",` +
		`"url":"min.qbbvnqms76.jp"}}`
	if !reflect.DeepEqual(practitioner, decodeJSON(t, wantPractice)) {
		t.Errorf("overview practitioner does not match the practice projection")
	}
}

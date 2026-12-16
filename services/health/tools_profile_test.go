package health

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// The media types the profile endpoints are read with, written out here so
// that the plugin's own copy is checked against them.
const (
	acceptProfilePractitioner = "application/vnd.health-portal.practitioner.details+json; version=2.0;charset=utf-8"
	acceptProfileContact      = "*/*"
	acceptProfileEHIC         = "*/*"
)

// practitionerBody is a portal answer with the fields the profile tool keeps
// and fields it does not: Dropped and contactQueryFailed are the portal's own
// and never reach an agent.
const practitionerBody = `{"result":{"insured":true,"insuredUntil":"2019-08-17",` +
	`"practitionerCode":"P66607","practitionerName":"MARI MAASIKAS",` +
	`"practitionerListName":"Q8244",` +
	`"organizationName":"Lorem ipsum dolor","organizationRegCode":"92402380",` +
	`"Dropped":"x","contactQueryFailed":false,` +
	`"platform":{"code":"WA139","name":"Lorem ipsum",` +
	`"url":"min.qbbvnqms76.jp"},"contacts":[{"phone":"3771812",` +
	`"address":"Lorem ipsum dolor sit amet"}]}}`

// practitionerWant is exactly what the tool must make of practitionerBody.
const practitionerWant = `{"insured":true,"insuredUntil":"2019-08-17",` +
	`"practitionerCode":"P66607","practitionerName":"MARI MAASIKAS",` +
	`"practitionerListName":"Q8244","organizationName":"Lorem ipsum dolor",` +
	`"organizationRegCode":"92402380",` +
	`"platform":{"code":"WA139","name":"Lorem ipsum","url":"min.qbbvnqms76.jp"},` +
	`"contacts":[{"phone":"3771812","address":"Lorem ipsum dolor sit amet"}]}`

// contactDetailsBody is a portal answer of the contact-details endpoint. Its
// id is the portal's own and never reaches an agent.
const contactDetailsBody = `{"result":[{"id":"Dropped",` +
	`"redirectEmailAddress":"mari.maasikas@example.com",` +
	`"status":"CONFIRMATION_REQUIRED"}]}`

// contactDetailsWant is exactly what the tool must make of contactDetailsBody.
const contactDetailsWant = `[{"redirectEmailAddress":"mari.maasikas@example.com",` +
	`"status":"CONFIRMATION_REQUIRED"}]`

// ehicBody is a portal answer of the ehic endpoint. addressString,
// canModifyCard and orderedToAddress are the portal's own and never reach an
// agent.
const ehicBody = `{"result":{"insuranceValidUntil":"2019-08-17","cards":[` +
	`{"number":"14555969009308175373","validFrom":"2021-05-17",` +
	`"validUntil":"2024-02-16","status":"INVALID","addressString":"Dropped",` +
	`"orderedToAddress":{"country":"EE","street":"Dropped"}}],` +
	`"canModifyCard":true,"euInsurance":false}}`

// ehicWant is exactly what the tool must make of ehicBody.
const ehicWant = `{"insuranceValidUntil":"2019-08-17","cards":[` +
	`{"number":"14555969009308175373","validFrom":"2021-05-17",` +
	`"validUntil":"2024-02-16","status":"INVALID"}],"euInsurance":false}`

// profileWant is the whole result of the tool for the three bodies above.
const profileWant = `{"practitioner":` + practitionerWant + `,` +
	`"contact-details":` + contactDetailsWant + `,"ehic":` + ehicWant + `}`

// TestProfile checks the happy path of the profile tool: one key per portal
// call, the fields the projection keeps, the three endpoints in the declared
// order, the media type of each, the subject's personal code and no query.
func TestProfile(t *testing.T) {
	fc := newToolClient(t)
	fc.On("practitioner", 200, practitionerBody)
	fc.On("contact-details", 200, contactDetailsBody)
	fc.On("ehic", 200, ehicBody)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "profile", "")
	if err != nil {
		t.Fatalf("profile returned an error (code %q)", tara.CodeOf(err))
	}
	requireJSON(t, "profile", got, profileWant)

	want := []struct {
		endpoint string
		accept   string
	}{
		{endpoint: "practitioner", accept: acceptProfilePractitioner},
		{endpoint: "contact-details", accept: acceptProfileContact},
		{endpoint: "ehic", accept: acceptProfileEHIC},
	}
	reqs := fc.Requests()
	if len(reqs) != len(want) {
		t.Fatalf("profile made %d request(s), want %d", len(reqs), len(want))
	}
	for i, call := range want {
		if reqs[i].Endpoint != call.endpoint {
			t.Errorf("profile request %d asked for %q, want %q", i, reqs[i].Endpoint, call.endpoint)
		}
		requireAccept(t, "profile "+call.endpoint, reqs[i], call.accept)
		requirePersonalCode(t, "profile "+call.endpoint, reqs[i], testSubject)
		requireNoQuery(t, "profile "+call.endpoint, reqs[i])
	}
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("profile attempted %d refused request(s), want 0", n)
	}
}

// TestProfileMatchesExpected checks the projection of E4-S1 against the
// fixtures and the schemas the tool declares.
func TestProfileMatchesExpected(t *testing.T) {
	fc := newToolClient(t)
	fc.On("practitioner", 200, testdata(t, "practitioner.json"))
	fc.On("contact-details", 200, testdata(t, "contact-details.json"))
	fc.On("ehic", 200, testdata(t, "ehic.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "profile", "")
	if err != nil {
		t.Fatalf("profile returned an error (code %q)", tara.CodeOf(err))
	}
	if got == nil {
		t.Fatalf("profile returned no result")
	}
	// Neither side is printed on a mismatch: the fixture is a portal answer
	// and never belongs in test output.
	if !reflect.DeepEqual(decodeJSON(t, jsonText(t, got)),
		decodeJSON(t, testdata(t, "expected/profile.json"))) {
		t.Errorf("profile does not match testdata/expected/profile.json")
	}

	tool := toolNamed(t, "profile")
	requireJSON(t, "the input schema of profile", tool.InputSchema,
		`{"type":"object","properties":{},"additionalProperties":false}`)
	requireJSON(t, "the output schema of profile", tool.OutputSchema, `{
  "type": "object",
  "properties": {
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
        "contacts": {"type": "array", "items": {"type": "object"}},
        "error": {"type": "string"}
      }
    },
    "contact-details": {},
    "ehic": {}
  },
  "required": ["practitioner", "contact-details", "ehic"]
}`)
	if tool.Description == "" {
		t.Errorf("profile has no description")
	}
}

// TestProfileNotTheAnswer checks that the result is the projection and not the
// portal's answer: the fields E4-S1 leaves out are gone, and the keys are the
// endpoints the tool called.
func TestProfileNotTheAnswer(t *testing.T) {
	fc := newToolClient(t)
	fc.On("practitioner", 200, practitionerBody)
	fc.On("contact-details", 200, contactDetailsBody)
	fc.On("ehic", 200, ehicBody)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "profile", "")
	if err != nil {
		t.Fatalf("profile returned an error (code %q)", tara.CodeOf(err))
	}
	result, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("profile did not return an object")
	}
	for _, key := range []string{"practitioner", "contact-details", "ehic"} {
		if _, present := result[key]; !present {
			t.Errorf("profile has no key %q, which is the answer of one of its calls", key)
		}
	}

	practitioner, ok := result["practitioner"].(map[string]any)
	if !ok {
		t.Fatalf("profile practitioner is not an object")
	}
	for _, dropped := range []string{"Dropped", "contactQueryFailed"} {
		if _, present := practitioner[dropped]; present {
			t.Errorf("profile practitioner keeps %q, which E4-S1 leaves out", dropped)
		}
	}
	for _, kept := range []string{"organizationRegCode", "practitionerCode", "practitionerListName"} {
		if _, present := practitioner[kept]; !present {
			t.Errorf("profile practitioner does not keep %q", kept)
		}
	}
	platform, ok := practitioner["platform"].(map[string]any)
	if !ok {
		t.Fatalf("profile practitioner platform is not an object")
	}
	if _, present := platform["code"]; !present {
		t.Errorf("profile practitioner platform does not keep %q", "code")
	}

	contacts, ok := result["contact-details"].([]any)
	if !ok || len(contacts) != 1 {
		t.Fatalf("profile contact-details is not a list of one item")
	}
	contact, ok := contacts[0].(map[string]any)
	if !ok {
		t.Fatalf("profile contact-details item is not an object")
	}
	if _, present := contact["id"]; present {
		t.Errorf("profile contact-details keeps %q, which E4-S1 leaves out", "id")
	}

	ehic, ok := result["ehic"].(map[string]any)
	if !ok {
		t.Fatalf("profile ehic is not an object")
	}
	if _, present := ehic["canModifyCard"]; present {
		t.Errorf("profile ehic keeps %q, which E4-S1 leaves out", "canModifyCard")
	}
	cards, ok := ehic["cards"].([]any)
	if !ok || len(cards) != 1 {
		t.Fatalf("profile ehic cards is not a list of one item")
	}
	card, ok := cards[0].(map[string]any)
	if !ok {
		t.Fatalf("profile ehic card is not an object")
	}
	for _, dropped := range []string{"addressString", "orderedToAddress"} {
		if _, present := card[dropped]; present {
			t.Errorf("profile ehic card keeps %q, which E4-S1 leaves out", dropped)
		}
	}
}

// TestProfileResourceDenied checks the rule for a 404: the key of that call
// says the portal refused the resource and the other two are still returned.
func TestProfileResourceDenied(t *testing.T) {
	cases := []struct {
		endpoint string
		want     string
	}{
		{
			endpoint: "practitioner",
			want: `{"practitioner":{"error":"resource_denied"},"contact-details":` +
				contactDetailsWant + `,"ehic":` + ehicWant + `}`,
		},
		{
			endpoint: "contact-details",
			want: `{"practitioner":` + practitionerWant +
				`,"contact-details":{"error":"resource_denied"},"ehic":` + ehicWant + `}`,
		},
		{
			endpoint: "ehic",
			want: `{"practitioner":` + practitionerWant + `,"contact-details":` +
				contactDetailsWant + `,"ehic":{"error":"resource_denied"}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.endpoint, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("practitioner", 200, practitionerBody)
			fc.On("contact-details", 200, contactDetailsBody)
			fc.On("ehic", 200, ehicBody)
			fc.On(tc.endpoint, 404, "TOPSECRET")

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "profile", "")
			if err != nil {
				t.Fatalf("profile returned an error (code %q) for a 404", tara.CodeOf(err))
			}
			requireJSON(t, "profile", got, tc.want)
			if strings.Contains(jsonText(t, got), "TOPSECRET") {
				t.Errorf("profile result repeats the portal body")
			}
			if n := len(fc.Requests()); n != 3 {
				t.Errorf("profile made %d request(s), want 3", n)
			}
		})
	}
}

// TestProfileOtherErrorFailsTool checks that any error but a refused resource
// fails the whole tool with that error, and that no partial result reaches the
// agent — whichever of the three calls fails.
func TestProfileOtherErrorFailsTool(t *testing.T) {
	cases := []struct {
		name     string
		failing  string
		requests int
	}{
		{name: "the first call", failing: "practitioner", requests: 1},
		{name: "the second call", failing: "contact-details", requests: 2},
		{name: "the third call", failing: "ehic", requests: 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("practitioner", 200, practitionerBody)
			fc.On("contact-details", 200, contactDetailsBody)
			fc.On("ehic", 200, ehicBody)
			// A body the error must never repeat.
			fc.On(tc.failing, 500, "TOPSECRET")

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "profile", "")
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("profile returned code %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unexpected status 500"; err.Error() != want {
				t.Errorf("profile error text = %q, want %q", err.Error(), want)
			}
			if strings.Contains(err.Error(), "TOPSECRET") {
				t.Errorf("profile error repeats the portal body")
			}
			if got != nil {
				t.Errorf("profile returned a result together with an error")
			}
			if n := len(fc.Requests()); n != tc.requests {
				t.Errorf("profile made %d request(s), want %d", n, tc.requests)
			}
		})
	}
}

// TestProfileMaybeExpiredFailsTool checks that a 401 or 403 on any call fails
// the whole tool with tara.ErrMaybeExpired, including the contact-details 403
// a represented child gets.
func TestProfileMaybeExpiredFailsTool(t *testing.T) {
	endpoints := []struct {
		name     string
		requests int
	}{
		{name: "practitioner", requests: 1},
		{name: "contact-details", requests: 2},
		{name: "ehic", requests: 3},
	}
	statuses := []int{401, 403}
	for _, ep := range endpoints {
		for _, status := range statuses {
			t.Run(fmt.Sprintf("%s/%d", ep.name, status), func(t *testing.T) {
				fc := newToolClient(t)
				fc.On("practitioner", 200, practitionerBody)
				fc.On("contact-details", 200, contactDetailsBody)
				fc.On("ehic", 200, ehicBody)
				fc.On(ep.name, status, "TOPSECRET")

				op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
				got, err := callTool(t, op, "profile", "")
				if !errors.Is(err, tara.ErrMaybeExpired) {
					t.Fatalf("profile error for status %d is not tara.ErrMaybeExpired", status)
				}
				if strings.Contains(err.Error(), "TOPSECRET") {
					t.Errorf("profile error repeats the portal body")
				}
				if got != nil {
					t.Errorf("profile returned a result together with an error")
				}
				if n := len(fc.Requests()); n != ep.requests {
					t.Errorf("profile made %d request(s), want %d", n, ep.requests)
				}
			})
		}
	}
}

// TestProfileUnreadableAnswer checks that each answer has the shape its call
// needs: practitioner and ehic are objects and contact-details is a list. A
// missing result names nothing; a null, an array or a scalar on an object call
// and a null, an object or a scalar on the list call would otherwise reach the
// agent as an empty value the portal never sent.
func TestProfileUnreadableAnswer(t *testing.T) {
	cases := []struct {
		name     string
		endpoint string
		body     string
		requests int
	}{
		{name: "missing result for practitioner", endpoint: "practitioner", body: `{}`, requests: 1},
		{
			name: "null practitioner", endpoint: "practitioner",
			body: `{"result":null}`, requests: 1,
		},
		{
			name: "array practitioner", endpoint: "practitioner",
			body: `{"result":[]}`, requests: 1,
		},
		{
			name: "scalar practitioner", endpoint: "practitioner",
			body: `{"result":5}`, requests: 1,
		},
		{
			name: "missing result for contact-details", endpoint: "contact-details",
			body: `{}`, requests: 2,
		},
		{
			name: "null contact-details", endpoint: "contact-details",
			body: `{"result":null}`, requests: 2,
		},
		{
			name: "object contact-details", endpoint: "contact-details",
			body: `{"result":{"status":"CONFIRMED"}}`, requests: 2,
		},
		{
			name: "scalar contact-details", endpoint: "contact-details",
			body: `{"result":"CONFIRMED"}`, requests: 2,
		},
		{name: "missing result for ehic", endpoint: "ehic", body: `{}`, requests: 3},
		{
			name: "null ehic", endpoint: "ehic",
			body: `{"result":null}`, requests: 3,
		},
		{
			name: "array ehic", endpoint: "ehic",
			body: `{"result":[{"euInsurance":false}]}`, requests: 3,
		},
		{
			name: "scalar ehic", endpoint: "ehic",
			body: `{"result":"EE"}`, requests: 3,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("practitioner", 200, practitionerBody)
			fc.On("contact-details", 200, contactDetailsBody)
			fc.On("ehic", 200, ehicBody)
			fc.On(tc.endpoint, 200, tc.body)

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "profile", "")
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("profile returned code %q, want %q",
					tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unreadable answer"; err.Error() != want {
				t.Errorf("profile error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("profile returned a result together with an error")
			}
			if n := len(fc.Requests()); n != tc.requests {
				t.Errorf("profile made %d request(s), want %d", n, tc.requests)
			}
		})
	}
}

// TestProfileResultTooLarge checks that a tool which is not paged refuses a
// result that does not fit whole, rather than cutting it.
func TestProfileResultTooLarge(t *testing.T) {
	fc := newToolClient(t)
	fc.On("practitioner", 200,
		`{"result":{"organizationName":"`+strings.Repeat("x", listLimit)+`"}}`)
	fc.On("contact-details", 200, `{"result":[]}`)
	fc.On("ehic", 200, `{"result":{}}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "profile", "")
	if tara.CodeOf(err) != tara.CodeUpstream {
		t.Fatalf("profile returned code %q for an oversized result, want %q",
			tara.CodeOf(err), tara.CodeUpstream)
	}
	if want := "upstream_failure: result too large"; err.Error() != want {
		t.Errorf("profile error text = %q, want %q", err.Error(), want)
	}
	if got != nil {
		t.Errorf("profile returned a result together with an error")
	}
	if n := len(fc.Requests()); n != 3 {
		t.Errorf("profile made %d request(s), want 3", n)
	}
}

// TestProfileUnknownArgument checks that an argument the tool does not declare
// is refused before the portal is asked at all.
func TestProfileUnknownArgument(t *testing.T) {
	for _, args := range []string{`{"zz_unknown":1}`, `{"offset":0}`, `{"id":"x"}`} {
		t.Run(args, func(t *testing.T) {
			fc := newToolClient(t)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())

			got, err := callTool(t, op, "profile", args)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("profile returned code %q for an unknown argument, want %q",
					tara.CodeOf(err), tara.CodeBadRequest)
			}
			if want := "bad_request: invalid arguments"; err.Error() != want {
				t.Errorf("profile error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("profile returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 0 {
				t.Errorf("profile sent %d request(s), want 0", n)
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("profile attempted %d refused request(s), want 0", n)
			}
		})
	}
}

// TestProfileHasPracticeCodes checks the practice identifiers and the platform
// code of the practitioner projection through the real core and fake portal.
func TestProfileHasPracticeCodes(t *testing.T) {
	c, p, svc := newIntegrationCore(t)
	completeIntegrationLogin(t, c, p)
	p.SetData("/api/settings/practitioner", integrationPrincipalID, testdata(t, "practitioner.json"))
	p.SetData("/api/settings/contact-details", integrationPrincipalID, testdata(t, "contact-details.json"))
	p.SetData("/api/settings/european-health-insurance-card", integrationPrincipalID, testdata(t, "ehic.json"))

	profile := integrationTool(t, svc, "profile")
	result, _, err := c.Run(context.Background(), integrationService, "", tara.RunHooks{},
		func(ctx context.Context, op *tara.Op) (any, error) {
			return profile.Handler(ctx, op, json.RawMessage(`{}`))
		})
	if err != nil {
		t.Fatalf("profile returned an error (code %q)", tara.CodeOf(err))
	}
	if result == nil {
		t.Fatalf("profile returned no result")
	}
	if !reflect.DeepEqual(decodeJSON(t, jsonText(t, result)),
		decodeJSON(t, testdata(t, "expected/profile.json"))) {
		t.Errorf("profile does not match testdata/expected/profile.json")
	}

	output, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("profile did not return an object")
	}
	practitioner, ok := output["practitioner"].(map[string]any)
	if !ok {
		t.Fatalf("profile practitioner is not an object")
	}
	for key, want := range map[string]string{
		"organizationRegCode":  "92402380",
		"practitionerCode":     "P66607",
		"practitionerListName": "Q8244",
	} {
		if got := practitioner[key]; got != want {
			t.Errorf("profile practitioner %s = %v, want %v", key, got, want)
		}
	}
	platform, ok := practitioner["platform"].(map[string]any)
	if !ok {
		t.Fatalf("profile practitioner platform is not an object")
	}
	if got, want := platform["code"], "WA139"; got != want {
		t.Errorf("profile practitioner platform code = %v, want %v", got, want)
	}
}

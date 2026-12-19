package health

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// certificateID is the id of the document the certificates tests read: the
// certificate's id root and its extension joined by an underscore, exactly as
// the cards list it. It is synthetic and names no person.
const certificateID = "1.3.6.1.4.1.28284.6.2.4.79_37718174731939759"

// quicklinksBody is a portal answer of the quicklinks endpoint: two cards, one
// of them holding a health certificate, and a sourceType the projection leaves
// out.
const quicklinksBody = `{"result":[` +
	`{"type":"WORK_INCAPACITIES","healthCertificate":null,"workAbility":null,` +
	`"workIncapacity":null,"healthHistory":null,` +
	`"europeanHealthInsuranceCard":null,"voluntaryInsurance":null,` +
	`"advancedHealthcareDirective":null,"internalCode":"Dropped"},` +
	`{"type":"ACTIVE_DRIVER_HEALTH_CERTIFICATE","healthCertificate":` +
	`{"id":{"root":"1.3.6.1.4.1.28284.6.2.4.79","extension":"37718174731939759"},` +
	`"type":"DRIVER"},"workAbility":null,"workIncapacity":null,` +
	`"healthHistory":null,"europeanHealthInsuranceCard":null,` +
	`"voluntaryInsurance":null,"advancedHealthcareDirective":null}],` +
	`"sourceType":"GROWNUP_FOR_SELF"}`

// quicklinksWant is exactly what the certificates tool must make of
// quicklinksBody: the cards under one key, and none of the answer around them.
const quicklinksWant = `{"cards":[` +
	`{"type":"WORK_INCAPACITIES","healthCertificate":null,"workAbility":null,` +
	`"workIncapacity":null,"healthHistory":null,` +
	`"europeanHealthInsuranceCard":null,"voluntaryInsurance":null,` +
	`"advancedHealthcareDirective":null},` +
	`{"type":"ACTIVE_DRIVER_HEALTH_CERTIFICATE","healthCertificate":` +
	`{"id":{"root":"1.3.6.1.4.1.28284.6.2.4.79","extension":"37718174731939759"},` +
	`"type":"DRIVER"},"workAbility":null,"workIncapacity":null,` +
	`"healthHistory":null,"europeanHealthInsuranceCard":null,` +
	`"voluntaryInsurance":null,"advancedHealthcareDirective":null}]}`

// certificateBody is a portal answer of the health-certificate endpoint. It
// holds fields the projection keeps and fields it leaves out: the person's
// personalCode, the source documents of a diagnosis and the top-level dropped
// key never reach an agent.
const certificateBody = `{"result":{"certificate":{` +
	`"id":{"root":"1.3.6.1.4.1.28284.6.2.4.79","extension":"37718174731939759"},` +
	`"status":"COMPLETED","validFrom":"2020-03-17T10:30:00",` +
	`"validUntil":"2021-03-17","creationTime":"2020-03-17T10:30:00",` +
	`"person":{"personalCode":"Dropped","name":"MARI MAASIKAS",` +
	`"organization":null},"declarationStatus":"COMPLETED",` +
	`"declarationId":{"root":"1.3.6.1.4.1.28284.6.2.4.78",` +
	`"extension":"69876069057292812"},"declarationFilledCode":"LO",` +
	`"diagnoses":[{"date":"2022-12-09","code":"T98","name":"Diagnosis",` +
	`"contraindications":[],"sourceDocuments":[{"id":{"root":"Dropped",` +
	`"extension":"Dropped"}}]}],"prescriptions":[],"operations":[],` +
	`"analyses":{"findings":[],"indicators":[]},"objectiveFindings":[],` +
	`"functions":[]},"decisions":[],"declaration":{` +
	`"id":{"root":"1.3.6.1.4.1.28284.6.2.4.78","extension":"69876069057292812"},` +
	`"status":"COMPLETED"}},"dropped":"Dropped"}`

// certificateWant is exactly what the certificates tool must make of
// certificateBody.
const certificateWant = `{"certificate":{` +
	`"id":{"root":"1.3.6.1.4.1.28284.6.2.4.79","extension":"37718174731939759"},` +
	`"status":"COMPLETED","validFrom":"2020-03-17T10:30:00",` +
	`"validUntil":"2021-03-17","creationTime":"2020-03-17T10:30:00",` +
	`"person":{"name":"MARI MAASIKAS","organization":null},` +
	`"declarationStatus":"COMPLETED",` +
	`"declarationId":{"root":"1.3.6.1.4.1.28284.6.2.4.78",` +
	`"extension":"69876069057292812"},"declarationFilledCode":"LO",` +
	`"diagnoses":[{"date":"2022-12-09","code":"T98","name":"Diagnosis",` +
	`"contraindications":[]}],"prescriptions":[],"operations":[],` +
	`"analyses":{"findings":[],"indicators":[]},"objectiveFindings":[],"functions":[]},` +
	`"decisions":[],"declaration":{` +
	`"id":{"root":"1.3.6.1.4.1.28284.6.2.4.78","extension":"69876069057292812"},` +
	`"status":"COMPLETED"}}`

// TestCertificatesCards checks the mode without an id: the cards of the
// quicklinks endpoint under one key, read as the subject, with the media type
// of the endpoint and no query.
func TestCertificatesCards(t *testing.T) {
	fc := newToolClient(t)
	fc.On("quicklinks", 200, quicklinksBody)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "certificates", "")
	if err != nil {
		t.Fatalf("certificates returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "certificates", got, quicklinksWant)

	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("certificates made %d request(s), want 1", len(reqs))
	}
	if reqs[0].Endpoint != "quicklinks" {
		t.Errorf("certificates asked for %q, want %q", reqs[0].Endpoint, "quicklinks")
	}
	if n := len(reqs[0].PathArgs); n != 0 {
		t.Errorf("certificates sent %d path argument(s), want 0", n)
	}
	taratest.RequireAccept(t, "certificates", reqs[0], "*/*")
	requirePersonalCode(t, "certificates", reqs[0], testSubject)
	taratest.RequireNoQuery(t, "certificates", reqs[0])
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("certificates made %d refused request(s), want 0", n)
	}
}

// TestCertificateDocument checks the mode with an id: one certificate document,
// read through the path argument the agent gave, with the endpoint's own media
// type and the subject's personal code.
func TestCertificateDocument(t *testing.T) {
	fc := newToolClient(t)
	fc.On("health-certificate", 200, certificateBody)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "certificates", `{"id":"`+certificateID+`"}`)
	if err != nil {
		t.Fatalf("certificates returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "certificates", got, certificateWant)

	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("certificates made %d request(s), want 1", len(reqs))
	}
	if reqs[0].Endpoint != "health-certificate" {
		t.Errorf("certificates asked for %q, want %q", reqs[0].Endpoint, "health-certificate")
	}
	if len(reqs[0].PathArgs) != 1 {
		t.Errorf("certificates sent %d path argument(s), want 1", len(reqs[0].PathArgs))
	}
	if id, ok := reqs[0].PathArgs["id"]; !ok || id != certificateID {
		t.Errorf("certificates did not send the id argument unchanged as the id path argument")
	}
	taratest.RequireAccept(t, "certificates", reqs[0],
		"application/vnd.health-portal.health-certificate.details+json;version=1.0;charset=utf-8")
	requirePersonalCode(t, "certificates", reqs[0], testSubject)
	taratest.RequireNoQuery(t, "certificates", reqs[0])
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("certificates made %d refused request(s), want 0", n)
	}
}

// TestCertificatesNotTheAnswer checks that both modes return the projection
// and not the portal's answer: what E4-S1 leaves out is gone.
func TestCertificatesNotTheAnswer(t *testing.T) {
	t.Run("cards", func(t *testing.T) {
		fc := newToolClient(t)
		fc.On("quicklinks", 200, quicklinksBody)

		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, "certificates", "")
		if err != nil {
			t.Fatalf("certificates returned an error (code %q)", tara.CodeOf(err))
		}
		result, ok := got.(map[string]any)
		if !ok {
			t.Fatalf("certificates did not return an object")
		}
		if _, present := result["sourceType"]; present {
			t.Errorf("certificates keeps %q, which E4-S1 leaves out", "sourceType")
		}
		cards, ok := result["cards"].([]any)
		if !ok || len(cards) != 2 {
			t.Fatalf("certificates cards is not a list of two cards")
		}
		first, ok := cards[0].(map[string]any)
		if !ok {
			t.Fatalf("certificates card is not an object")
		}
		if _, present := first["internalCode"]; present {
			t.Errorf("certificates keeps %q, which E4-S1 leaves out", "internalCode")
		}
		card, ok := cards[1].(map[string]any)
		if !ok {
			t.Fatalf("certificates card is not an object")
		}
		certificate, ok := card["healthCertificate"].(map[string]any)
		if !ok {
			t.Fatalf("certificates card healthCertificate is not an object")
		}
		if _, present := certificate["id"]; !present {
			t.Errorf("certificates drops healthCertificate.id, which names the document")
		}
	})

	t.Run("document", func(t *testing.T) {
		fc := newToolClient(t)
		fc.On("health-certificate", 200, certificateBody)

		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, "certificates", `{"id":"`+certificateID+`"}`)
		if err != nil {
			t.Fatalf("certificates returned an error (code %q)", tara.CodeOf(err))
		}
		result, ok := got.(map[string]any)
		if !ok {
			t.Fatalf("certificates did not return an object")
		}
		if _, present := result["dropped"]; present {
			t.Errorf("certificates keeps %q, which E4-S1 leaves out", "dropped")
		}
		certificate, ok := result["certificate"].(map[string]any)
		if !ok {
			t.Fatalf("certificates certificate is not an object")
		}
		person, ok := certificate["person"].(map[string]any)
		if !ok {
			t.Fatalf("certificates certificate person is not an object")
		}
		if _, present := person["personalCode"]; present {
			t.Errorf("certificates keeps the person's %q, which E4-S1 leaves out", "personalCode")
		}
		diagnoses, ok := certificate["diagnoses"].([]any)
		if !ok || len(diagnoses) != 1 {
			t.Fatalf("certificates certificate diagnoses is not a list of one diagnosis")
		}
		diagnosis, ok := diagnoses[0].(map[string]any)
		if !ok {
			t.Fatalf("certificates certificate diagnosis is not an object")
		}
		if _, present := diagnosis["sourceDocuments"]; present {
			t.Errorf("certificates keeps %q, which E4-S1 leaves out", "sourceDocuments")
		}
	})
}

// TestCertificateIdPassedUnchanged checks that the id reaches the client
// exactly as the agent wrote it: escaping is the client's work, not the tool's.
func TestCertificateIdPassedUnchanged(t *testing.T) {
	const id = "VEVTVC+/Q0VSVElGSUNBVEU=_x y"

	fc := newToolClient(t)
	fc.On("health-certificate", 200, `{"result":{"certificate":{"status":"COMPLETED"}}}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "certificates", `{"id":"`+id+`"}`)
	if err != nil {
		t.Fatalf("certificates returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "certificates", got, `{"certificate":{"status":"COMPLETED"}}`)

	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("certificates made %d request(s), want 1", len(reqs))
	}
	if got := reqs[0].PathArgs["id"]; got != id {
		t.Errorf("certificates did not send the id argument unchanged as the id path argument")
	}
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("certificates made %d refused request(s), want 0", n)
	}
}

// TestCertificatesMatchesExpected checks the projection of E4-S1 for the cards
// against the fixture, and the schemas the tool declares.
func TestCertificatesMatchesExpected(t *testing.T) {
	fc := newToolClient(t)
	fc.On("quicklinks", 200, taratest.Testdata(t, "quicklinks.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "certificates", "")
	if err != nil {
		t.Fatalf("certificates returned an error (code %q)", tara.CodeOf(err))
	}
	if got == nil {
		t.Fatalf("certificates returned no result")
	}
	// Neither side is printed on a mismatch: the fixture is a portal answer
	// and never belongs in test output.
	if !reflect.DeepEqual(taratest.DecodeJSON(t, taratest.JSONText(t, got)),
		taratest.DecodeJSON(t, taratest.Testdata(t, "expected/certificates.json"))) {
		t.Errorf("certificates does not match testdata/expected/certificates.json")
	}

	tool := taratest.ToolNamed(t, newTestService(), "certificates")
	taratest.RequireJSON(t, "the output schema of certificates", tool.OutputSchema, `{"type":"object"}`)
	if tool.Description == "" {
		t.Errorf("certificates has no description")
	}

	var schema struct {
		Type                 string `json:"type"`
		AdditionalProperties *bool  `json:"additionalProperties"`
		Properties           map[string]struct {
			Type        string `json:"type"`
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
		t.Fatalf("the input schema of certificates is not a JSON object")
	}
	if schema.Type != "object" {
		t.Errorf("the input schema of certificates has type %q, want %q", schema.Type, "object")
	}
	if schema.AdditionalProperties == nil || *schema.AdditionalProperties {
		t.Errorf("the input schema of certificates does not set additionalProperties false")
	}
	if len(schema.Properties) != 1 {
		t.Fatalf("the input schema of certificates declares %d properties, want 1",
			len(schema.Properties))
	}
	id, present := schema.Properties["id"]
	if !present {
		t.Fatalf("the input schema of certificates does not declare the id property")
	}
	if id.Type != "string" {
		t.Errorf("the id property of certificates has type %q, want %q", id.Type, "string")
	}
	if id.Description == "" {
		t.Errorf("the id property of certificates has no description")
	}
}

// TestCertificateMatchesExpected checks the projection of E4-S1 for one
// document against the fixture and the expected file it wrote.
func TestCertificateMatchesExpected(t *testing.T) {
	fc := newToolClient(t)
	fc.On("health-certificate", 200, taratest.Testdata(t, "health-certificate.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "certificates", `{"id":"`+certificateID+`"}`)
	if err != nil {
		t.Fatalf("certificates returned an error (code %q)", tara.CodeOf(err))
	}
	if got == nil {
		t.Fatalf("certificates returned no result")
	}
	if !reflect.DeepEqual(taratest.DecodeJSON(t, taratest.JSONText(t, got)),
		taratest.DecodeJSON(t, taratest.Testdata(t, "expected/certificates.id.json"))) {
		t.Errorf("certificates does not match testdata/expected/certificates.id.json")
	}
	taratest.RequireJSON(t, "the output schema of certificates",
		taratest.ToolNamed(t, newTestService(), "certificates").OutputSchema, `{"type":"object"}`)
}

// TestCertificatesArguments checks that every argument the tool cannot honour
// is refused before the portal is asked: an id must be a non-blank string when
// it is there, and no key the tool does not declare is accepted.
func TestCertificatesArguments(t *testing.T) {
	cases := []struct {
		name string
		args string
		want string
	}{
		{
			name: "unknown argument",
			args: `{"id":"` + certificateID + `","zz_unknown":1}`,
			want: "bad_request: invalid arguments",
		},
		{
			name: "offset is not an argument",
			args: `{"offset":0}`,
			want: "bad_request: invalid arguments",
		},
		{
			name: "id of another type",
			args: `{"id":3}`,
			want: "bad_request: invalid arguments",
		},
		{
			name: "null id",
			args: `{"id":null}`,
			want: "bad_request: invalid arguments",
		},
		{
			name: "empty id",
			args: `{"id":""}`,
			want: "bad_request: id must not be blank",
		},
		{
			name: "blank id",
			args: `{"id":"   "}`,
			want: "bad_request: id must not be blank",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())

			got, err := callTool(t, op, "certificates", tc.args)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("certificates returned code %q, want %q",
					tara.CodeOf(err), tara.CodeBadRequest)
			}
			if err.Error() != tc.want {
				t.Errorf("certificates error text = %q, want %q", err.Error(), tc.want)
			}
			if got != nil {
				t.Errorf("certificates returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 0 {
				t.Errorf("certificates sent %d request(s), want 0", n)
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("certificates attempted %d refused request(s), want 0", n)
			}
		})
	}
}

// TestCertificatesUnreadableAnswer checks that an answer of the wrong shape is
// refused before the projection: an array, a scalar, a null and a missing
// result all name nothing usable, and projecting any of them would hand the
// agent an empty value the portal never sent.
func TestCertificatesUnreadableAnswer(t *testing.T) {
	cases := []struct {
		name string
		args string
		body string
	}{
		{name: "cards of an object", args: "", body: `{"result":{"type":"WORK_INCAPACITIES"}}`},
		{name: "null cards", args: "", body: `{"result":null}`},
		{name: "scalar cards", args: "", body: `{"result":5}`},
		{name: "missing cards", args: "", body: `{}`},
		{
			name: "document of an array", args: `{"id":"` + certificateID + `"}`,
			body: `{"result":[{"certificate":{"status":"COMPLETED"}}]}`,
		},
		{
			name: "null document", args: `{"id":"` + certificateID + `"}`,
			body: `{"result":null}`,
		},
		{
			name: "scalar document", args: `{"id":"` + certificateID + `"}`,
			body: `{"result":"COMPLETED"}`,
		},
		{name: "missing document", args: `{"id":"` + certificateID + `"}`, body: `{}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.Default(200, tc.body)

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "certificates", tc.args)
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("certificates returned code %q, want %q",
					tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unreadable answer"; err.Error() != want {
				t.Errorf("certificates error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("certificates returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 1 {
				t.Errorf("certificates made %d request(s), want 1", n)
			}
		})
	}
}

// TestCertificatesDocumentTooLarge checks that a document which does not fit is
// refused whole: it is never cut, and no partial document reaches the agent.
func TestCertificatesDocumentTooLarge(t *testing.T) {
	fc := newToolClient(t)
	fc.On("health-certificate", 200,
		`{"result":{"certificate":{"status":"`+strings.Repeat("x", listLimit)+`"}}}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "certificates", `{"id":"`+certificateID+`"}`)
	if tara.CodeOf(err) != tara.CodeUpstream {
		t.Fatalf("certificates returned code %q for an oversized document, want %q",
			tara.CodeOf(err), tara.CodeUpstream)
	}
	if want := "upstream_failure: document too large"; err.Error() != want {
		t.Errorf("certificates error text = %q, want %q", err.Error(), want)
	}
	if got != nil {
		t.Errorf("certificates returned a result together with an error")
	}
	if n := len(fc.Requests()); n != 1 {
		t.Errorf("certificates made %d request(s), want 1", n)
	}
}

// TestCertificatesCardsTooLarge checks that the cards are refused whole when
// they do not fit: the cards are not paged, so an oversized answer is an error
// and not a result cut short.
func TestCertificatesCardsTooLarge(t *testing.T) {
	fc := newToolClient(t)
	fc.On("quicklinks", 200,
		`{"result":[{"type":"`+strings.Repeat("x", listLimit)+`"}]}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "certificates", "")
	if tara.CodeOf(err) != tara.CodeUpstream {
		t.Fatalf("certificates returned code %q for oversized cards, want %q",
			tara.CodeOf(err), tara.CodeUpstream)
	}
	if want := "upstream_failure: result too large"; err.Error() != want {
		t.Errorf("certificates error text = %q, want %q", err.Error(), want)
	}
	if got != nil {
		t.Errorf("certificates returned a result together with an error")
	}
	if n := len(fc.Requests()); n != 1 {
		t.Errorf("certificates made %d request(s), want 1", n)
	}
}

// TestCertificatesNotFound checks that a document the portal does not have
// stays a refused resource, in both modes, and that the error repeats no body.
func TestCertificatesNotFound(t *testing.T) {
	cases := []struct {
		name     string
		args     string
		endpoint string
	}{
		{name: "cards", args: "", endpoint: "quicklinks"},
		{name: "document", args: `{"id":"` + certificateID + `"}`,
			endpoint: "health-certificate"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On(tc.endpoint, 404, "TOPSECRET")

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "certificates", tc.args)
			if tara.CodeOf(err) != tara.CodeResourceDenied {
				t.Fatalf("certificates returned code %q, want %q",
					tara.CodeOf(err), tara.CodeResourceDenied)
			}
			if want := "resource_denied: not found"; err.Error() != want {
				t.Errorf("certificates error text = %q, want %q", err.Error(), want)
			}
			if strings.Contains(err.Error(), "TOPSECRET") {
				t.Errorf("certificates error repeats the portal body")
			}
			if got != nil {
				t.Errorf("certificates returned a result together with an error")
			}
		})
	}
}

// TestCertificatesMaybeExpired checks that a 401 or 403 on either mode becomes
// tara.ErrMaybeExpired, which is what the core asks the liveness check about.
func TestCertificatesMaybeExpired(t *testing.T) {
	cases := []struct {
		name     string
		args     string
		endpoint string
		status   int
	}{
		{name: "cards 401", args: "", endpoint: "quicklinks", status: 401},
		{name: "cards 403", args: "", endpoint: "quicklinks", status: 403},
		{
			name: "document 401", args: `{"id":"` + certificateID + `"}`,
			endpoint: "health-certificate", status: 401,
		},
		{
			name: "document 403", args: `{"id":"` + certificateID + `"}`,
			endpoint: "health-certificate", status: 403,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On(tc.endpoint, tc.status, "TOPSECRET")

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "certificates", tc.args)
			if !errors.Is(err, tara.ErrMaybeExpired) {
				t.Fatalf("certificates error for status %d is not tara.ErrMaybeExpired", tc.status)
			}
			if strings.Contains(err.Error(), "TOPSECRET") {
				t.Errorf("certificates error repeats the portal body")
			}
			if got != nil {
				t.Errorf("certificates returned a result together with an error")
			}
		})
	}
}

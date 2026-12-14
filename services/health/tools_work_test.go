package health

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// The media types the two work endpoints are read with, written out here so
// that the plugin's own copy is checked against them.
const (
	acceptWorkIncapacityHeader = "application/vnd.health-portal.work.incapacity.list+json; version=2.0; charset=utf-8"
	acceptWorkAbilityHeader    = "application/vnd.health-portal.work.ability.list+json; version=2.0; charset=utf-8"
)

// workDefaultSince is the first day the work tool reads from when the agent names
// no since date.
const workDefaultSince = "2020-01-01"

// workIncapacityBody is a portal answer with the fields the work tool keeps and
// fields it does not: paymentAccount, primaryDocumentId, documentOrderNumber
// and Dropped are the portal's own and never reach an agent.
const workIncapacityBody = `{"result":{"metadata":{"activeWorkIncapacityType":null,` +
	`"activeWorkIncapacityNrOfDays":null,"activeWorkIncapacityCountOfDocuments":null},` +
	`"workIncapacities":[{"id":"1566070110","periodStart":"2021-08-03",` +
	`"periodEnd":"2024-04-21","periodInDays":4,"closedAt":"2021-08-03","type":"SICKNESS",` +
	`"reason":"SICKNESS","status":"INELIGIBLE_FOR_PAYMENT","benefit":{"compensatedDays":null,` +
	`"compensatedPayDifferenceDays":null,"compensationRate":null,"dailyBenefit":null,` +
	`"dailyIncomeWithCompensation":null,"monthlyIncome":null,"paymentAccount":"Dropped",` +
	`"paymentAmount":null,"paymentDate":null,"totalAmountWithIncomeTax":null,` +
	`"incomeTaxAmount":null,"withheldCorrectionAmount":null},"easierWork":null,` +
	`"primaryDocumentId":"Dropped","healthCareProviderName":"Clinic","doctorName":"JUHAN TAMM",` +
	`"documentOrderNumber":"8","countOfDocuments":1,"Dropped":"x"}]}}`

// workIncapacityWant is exactly what the tool must make of
// workIncapacityBody.
const workIncapacityWant = `{"metadata":{"activeWorkIncapacityType":null,` +
	`"activeWorkIncapacityNrOfDays":null,"activeWorkIncapacityCountOfDocuments":null},` +
	`"workIncapacities":[{"id":"1566070110","periodStart":"2021-08-03",` +
	`"periodEnd":"2024-04-21","periodInDays":4,"closedAt":"2021-08-03","type":"SICKNESS",` +
	`"reason":"SICKNESS","status":"INELIGIBLE_FOR_PAYMENT","benefit":{"compensatedDays":null,` +
	`"compensatedPayDifferenceDays":null,"compensationRate":null,"dailyBenefit":null,` +
	`"dailyIncomeWithCompensation":null,"monthlyIncome":null,"paymentAmount":null,` +
	`"paymentDate":null,"totalAmountWithIncomeTax":null,"incomeTaxAmount":null,` +
	`"withheldCorrectionAmount":null},"easierWork":null,"healthCareProviderName":"Clinic",` +
	`"doctorName":"JUHAN TAMM","countOfDocuments":1}]}`

// workAbilityBody is a portal answer of the work ability endpoint. E4-S1 keeps
// that answer as the portal sent it, every field included.
const workAbilityBody = `{"result":[{"id":"1","startDate":"2020-01-01","Dropped":"x"}]}`

// workAbilityWant is exactly what the tool must make of workAbilityBody.
const workAbilityWant = `[{"id":"1","startDate":"2020-01-01","Dropped":"x"}]`

// workWant is the whole result of the tool for the two bodies above.
const workWant = `{"work-incapacity":` + workIncapacityWant + `,"work-ability":` +
	workAbilityWant + `}`

// TestWork checks the happy path of the work tool: one key per portal call, the
// fields the projection keeps, the two endpoints in the declared order, the
// media type of each, the subject's personal code, the default since date on
// the one endpoint that takes it and no query on the other.
func TestWork(t *testing.T) {
	fc := newToolClient(t)
	fc.On("work-incapacity", 200, workIncapacityBody)
	fc.On("work-ability", 200, workAbilityBody)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "work", "")
	if err != nil {
		t.Fatalf("work returned an error (code %q)", tara.CodeOf(err))
	}
	requireJSON(t, "work", got, workWant)
	requireWorkRequests(t, fc, workDefaultSince)
}

// requireWorkRequests checks the two requests the tool must make, in the
// declared order and made for the operation's subject: since is the startDate
// of work-ability, which is the one endpoint whose table row declares that
// parameter; work-incapacity takes no query at all.
func requireWorkRequests(t *testing.T, fc *taratest.FakeClient, since string) {
	t.Helper()
	reqs := fc.Requests()
	if len(reqs) != 2 {
		t.Fatalf("work made %d request(s), want 2", len(reqs))
	}
	if reqs[0].Endpoint != "work-incapacity" {
		t.Errorf("work request 0 asked for %q, want %q", reqs[0].Endpoint, "work-incapacity")
	}
	requireAccept(t, "work work-incapacity", reqs[0], acceptWorkIncapacityHeader)
	requirePersonalCode(t, "work work-incapacity", reqs[0], testSubject)
	requireNoQuery(t, "work work-incapacity", reqs[0])

	if reqs[1].Endpoint != "work-ability" {
		t.Errorf("work request 1 asked for %q, want %q", reqs[1].Endpoint, "work-ability")
	}
	requireAccept(t, "work work-ability", reqs[1], acceptWorkAbilityHeader)
	requirePersonalCode(t, "work work-ability", reqs[1], testSubject)
	if got := len(reqs[1].Query); got != 1 {
		t.Errorf("work work-ability sent %d query parameter(s), want 1", got)
	}
	if got := reqs[1].Query.Get("startDate"); got != since {
		t.Errorf("work work-ability startDate = %q, want %q", got, since)
	}
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("work attempted %d refused request(s), want 0", n)
	}
}

// TestWorkSince checks that the since argument is sent as the startDate of
// work-ability, and that no since means the default of 2020-01-01.
func TestWorkSince(t *testing.T) {
	cases := []struct {
		name  string
		args  string
		since string
	}{
		{name: "no argument uses the default", args: "", since: workDefaultSince},
		{name: "empty object uses the default", args: `{}`, since: workDefaultSince},
		{name: "the default named explicitly", args: `{"since":"2020-01-01"}`, since: workDefaultSince},
		{name: "a later date", args: `{"since":"2021-06-15"}`, since: "2021-06-15"},
		{name: "the end of a month", args: `{"since":"2024-02-29"}`, since: "2024-02-29"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("work-incapacity", 200, workIncapacityBody)
			fc.On("work-ability", 200, workAbilityBody)

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "work", tc.args)
			if err != nil {
				t.Fatalf("work returned an error (code %q)", tara.CodeOf(err))
			}
			if got == nil {
				t.Fatalf("work returned no result")
			}
			requireWorkRequests(t, fc, tc.since)
		})
	}
}

// TestWorkInvalidSince checks that every since the tool cannot send as a date
// in YYYY-MM-DD form is refused before the portal is asked at all: an explicit
// check of the argument, so that a malformed date never reaches the portal.
func TestWorkInvalidSince(t *testing.T) {
	cases := []struct {
		name string
		args string
		want string
	}{
		{
			name: "one-digit month",
			args: `{"since":"2021-6-15"}`,
			want: "bad_request: since must be a date in YYYY-MM-DD form",
		},
		{
			name: "one-digit day",
			args: `{"since":"2021-06-5"}`,
			want: "bad_request: since must be a date in YYYY-MM-DD form",
		},
		{
			name: "dots as separators",
			args: `{"since":"15.06.2021"}`,
			want: "bad_request: since must be a date in YYYY-MM-DD form",
		},
		{
			name: "a day that does not exist",
			args: `{"since":"2021-02-30"}`,
			want: "bad_request: since must be a date in YYYY-MM-DD form",
		},
		{
			name: "a month that does not exist",
			args: `{"since":"2021-13-01"}`,
			want: "bad_request: since must be a date in YYYY-MM-DD form",
		},
		{
			name: "a date and a time",
			args: `{"since":"2021-06-15T00:00:00Z"}`,
			want: "bad_request: since must be a date in YYYY-MM-DD form",
		},
		{
			name: "empty string",
			args: `{"since":""}`,
			want: "bad_request: since must be a date in YYYY-MM-DD form",
		},
		{
			name: "words",
			args: `{"since":"tomorrow"}`,
			want: "bad_request: since must be a date in YYYY-MM-DD form",
		},
		{
			name: "leading space",
			args: `{"since":" 2021-06-15"}`,
			want: "bad_request: since must be a date in YYYY-MM-DD form",
		},
		{
			name: "a number",
			args: `{"since":20210615}`,
			want: "bad_request: invalid arguments",
		},
		{
			name: "null",
			args: `{"since":null}`,
			want: "bad_request: invalid arguments",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())

			got, err := callTool(t, op, "work", tc.args)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("work returned code %q for a bad since, want %q",
					tara.CodeOf(err), tara.CodeBadRequest)
			}
			if err.Error() != tc.want {
				t.Errorf("work error text = %q, want %q", err.Error(), tc.want)
			}
			if got != nil {
				t.Errorf("work returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 0 {
				t.Errorf("work sent %d request(s), want 0", n)
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("work attempted %d refused request(s), want 0", n)
			}
		})
	}
}

// TestWorkMatchesExpected checks the projection of E4-S1 against the fixtures
// and the schemas the tool declares.
func TestWorkMatchesExpected(t *testing.T) {
	fc := newToolClient(t)
	fc.On("work-incapacity", 200, testdata(t, "work-incapacity.json"))
	fc.On("work-ability", 200, testdata(t, "work-ability.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "work", "")
	if err != nil {
		t.Fatalf("work returned an error (code %q)", tara.CodeOf(err))
	}
	if got == nil {
		t.Fatalf("work returned no result")
	}
	// Neither side is printed on a mismatch: the fixture is a portal answer
	// and never belongs in test output.
	if !reflect.DeepEqual(decodeJSON(t, jsonText(t, got)),
		decodeJSON(t, testdata(t, "expected/work.json"))) {
		t.Errorf("work does not match testdata/expected/work.json")
	}

	tool := toolNamed(t, "work")
	if tool.Description == "" {
		t.Errorf("work has no description")
	}
	requireJSON(t, "the output schema of work", tool.OutputSchema,
		`{"type":"object","properties":{"work-incapacity":{},"work-ability":{}},`+
			`"required":["work-incapacity","work-ability"]}`)
	var schema struct {
		Type                 string `json:"type"`
		AdditionalProperties *bool  `json:"additionalProperties"`
		Properties           map[string]struct {
			Type        string `json:"type"`
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
		t.Fatalf("the input schema of work is not a JSON object")
	}
	if schema.Type != "object" {
		t.Errorf("the input schema of work has type %q, want %q", schema.Type, "object")
	}
	if schema.AdditionalProperties == nil || *schema.AdditionalProperties {
		t.Errorf("the input schema of work does not refuse additional properties")
	}
	if len(schema.Properties) != 1 {
		t.Errorf("the input schema of work has %d properties, want 1", len(schema.Properties))
	}
	since, ok := schema.Properties["since"]
	if !ok {
		t.Fatalf("the input schema of work has no since property")
	}
	if since.Type != "string" {
		t.Errorf("the since property has type %q, want %q", since.Type, "string")
	}
	if since.Description == "" {
		t.Errorf("the since property has no description")
	}
}

// TestWorkNotTheAnswer checks that the result is the projection and not the
// portal's answer: the fields E4-S1 leaves out of work-incapacity are gone, and
// the keys are the endpoints the tool called.
func TestWorkNotTheAnswer(t *testing.T) {
	fc := newToolClient(t)
	fc.On("work-incapacity", 200, workIncapacityBody)
	fc.On("work-ability", 200, workAbilityBody)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "work", "")
	if err != nil {
		t.Fatalf("work returned an error (code %q)", tara.CodeOf(err))
	}
	result, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("work did not return an object")
	}
	incapacity, ok := result["work-incapacity"].(map[string]any)
	if !ok {
		t.Fatalf("work-incapacity is not an object")
	}
	items, ok := incapacity["workIncapacities"].([]any)
	if !ok {
		t.Fatalf("work-incapacity workIncapacities is not a list")
	}
	if len(items) != 1 {
		t.Fatalf("work-incapacity workIncapacities has %d item(s), want 1", len(items))
	}
	item, ok := items[0].(map[string]any)
	if !ok {
		t.Fatalf("work-incapacity item is not an object")
	}
	for _, dropped := range []string{"primaryDocumentId", "documentOrderNumber", "Dropped"} {
		if _, present := item[dropped]; present {
			t.Errorf("work-incapacity keeps %q, which E4-S1 leaves out", dropped)
		}
	}
	benefit, ok := item["benefit"].(map[string]any)
	if !ok {
		t.Fatalf("work-incapacity benefit is not an object")
	}
	if _, present := benefit["paymentAccount"]; present {
		t.Errorf("work-incapacity benefit keeps %q, which E4-S1 leaves out", "paymentAccount")
	}
	if _, present := result["work-ability"]; !present {
		t.Errorf("work has no key %q, which is the answer of one of its calls", "work-ability")
	}
}

// TestWorkResourceDenied checks the rule for a 404: the key of that call says
// the portal refused the resource and the other call is still returned.
func TestWorkResourceDenied(t *testing.T) {
	for _, endpoint := range []string{"work-incapacity", "work-ability"} {
		t.Run(endpoint, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("work-incapacity", 200, workIncapacityBody)
			fc.On("work-ability", 200, workAbilityBody)
			fc.On(endpoint, 404, "TOPSECRET")

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "work", "")
			if err != nil {
				t.Fatalf("work returned an error (code %q) for a 404", tara.CodeOf(err))
			}
			denied := `{"error":"resource_denied"}`
			if endpoint == "work-incapacity" {
				requireJSON(t, "work", got,
					`{"work-incapacity":`+denied+`,"work-ability":`+workAbilityWant+`}`)
			} else {
				requireJSON(t, "work", got,
					`{"work-incapacity":`+workIncapacityWant+`,"work-ability":`+denied+`}`)
			}
			if strings.Contains(jsonText(t, got), "TOPSECRET") {
				t.Errorf("work result repeats the portal body")
			}
			if n := len(fc.Requests()); n != 2 {
				t.Errorf("work made %d request(s), want 2", n)
			}
		})
	}
}

// TestWorkOtherErrorFailsTool checks that any error but a refused resource
// fails the whole tool with that error, and that no partial result reaches the
// agent — whichever of the two calls fails.
func TestWorkOtherErrorFailsTool(t *testing.T) {
	cases := []struct {
		name     string
		failing  string
		requests int
	}{
		{name: "the first call", failing: "work-incapacity", requests: 1},
		{name: "the second call", failing: "work-ability", requests: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("work-incapacity", 200, workIncapacityBody)
			fc.On("work-ability", 200, workAbilityBody)
			// A body the error must never repeat.
			fc.On(tc.failing, 500, "TOPSECRET")

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "work", "")
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("work returned code %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unexpected status 500"; err.Error() != want {
				t.Errorf("work error text = %q, want %q", err.Error(), want)
			}
			if strings.Contains(err.Error(), "TOPSECRET") {
				t.Errorf("work error repeats the portal body")
			}
			if got != nil {
				t.Errorf("work returned a result together with an error")
			}
			if n := len(fc.Requests()); n != tc.requests {
				t.Errorf("work made %d request(s), want %d", n, tc.requests)
			}
		})
	}
}

// TestWorkUnreadableAnswer checks that each answer has the shape its call
// needs: work-incapacity is one object and work-ability is a list. A missing
// result names nothing; a null, an array or a scalar on the object call and a
// null, an object or a scalar on the list call would otherwise reach the agent
// as an empty value the portal never sent.
func TestWorkUnreadableAnswer(t *testing.T) {
	cases := []struct {
		name     string
		endpoint string
		body     string
		requests int
	}{
		{name: "missing result for work-incapacity", endpoint: "work-incapacity", body: `{}`, requests: 1},
		{
			name: "null work-incapacity", endpoint: "work-incapacity",
			body: `{"result":null}`, requests: 1,
		},
		{
			name: "array work-incapacity", endpoint: "work-incapacity",
			body: `{"result":[{"id":"1566070110"}]}`, requests: 1,
		},
		{
			name: "scalar work-incapacity", endpoint: "work-incapacity",
			body: `{"result":5}`, requests: 1,
		},
		{name: "missing result for work-ability", endpoint: "work-ability", body: `{}`, requests: 2},
		{
			name: "null work-ability", endpoint: "work-ability",
			body: `{"result":null}`, requests: 2,
		},
		{
			name: "object work-ability", endpoint: "work-ability",
			body: `{"result":{"id":"1"}}`, requests: 2,
		},
		{
			name: "scalar work-ability", endpoint: "work-ability",
			body: `{"result":"1"}`, requests: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("work-incapacity", 200, workIncapacityBody)
			fc.On("work-ability", 200, workAbilityBody)
			fc.On(tc.endpoint, 200, tc.body)

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "work", "")
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("work returned code %q, want %q",
					tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unreadable answer"; err.Error() != want {
				t.Errorf("work error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("work returned a result together with an error")
			}
			if n := len(fc.Requests()); n != tc.requests {
				t.Errorf("work made %d request(s), want %d", n, tc.requests)
			}
		})
	}
}

// TestWorkResultTooLarge checks that a tool which is not paged refuses a result
// that does not fit whole, rather than cutting it.
func TestWorkResultTooLarge(t *testing.T) {
	fc := newToolClient(t)
	fc.On("work-incapacity", 200,
		`{"result":{"workIncapacities":[{"doctorName":"`+strings.Repeat("x", listLimit)+
			`"}]}}`)
	fc.On("work-ability", 200, `{"result":[]}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "work", "")
	if tara.CodeOf(err) != tara.CodeUpstream {
		t.Fatalf("work returned code %q for an oversized result, want %q",
			tara.CodeOf(err), tara.CodeUpstream)
	}
	if want := "upstream_failure: result too large"; err.Error() != want {
		t.Errorf("work error text = %q, want %q", err.Error(), want)
	}
	if got != nil {
		t.Errorf("work returned a result together with an error")
	}
	if n := len(fc.Requests()); n != 2 {
		t.Errorf("work made %d request(s), want 2", n)
	}
}

// TestWorkUnknownArgument checks that an argument the tool does not declare is
// refused before the portal is asked at all.
func TestWorkUnknownArgument(t *testing.T) {
	for _, args := range []string{`{"zz_unknown":1}`, `{"months":6}`, `{"offset":0}`} {
		t.Run(args, func(t *testing.T) {
			fc := newToolClient(t)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())

			got, err := callTool(t, op, "work", args)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("work returned code %q for an unknown argument, want %q",
					tara.CodeOf(err), tara.CodeBadRequest)
			}
			if want := "bad_request: invalid arguments"; err.Error() != want {
				t.Errorf("work error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("work returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 0 {
				t.Errorf("work sent %d request(s), want 0", n)
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("work attempted %d refused request(s), want 0", n)
			}
		})
	}
}

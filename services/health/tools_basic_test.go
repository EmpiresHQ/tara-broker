package health

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// The synthetic identity the tool tests run as. It is not a personal code and
// no failure message prints the personal-code header.
const (
	testSubject     = "TEST-SUBJECT"
	testSubjectName = "Subject Person"
	// testOtherSubject is the identity the portal's answer names when a test
	// checks that a tool reports the subject and not that answer.
	testOtherSubject = "TEST-OTHER-SUBJECT"
)

// testSubjectActor is the verified subject of a tool call.
func testSubjectActor() tara.Actor {
	return tara.Actor{ID: testSubject, Name: testSubjectName, Kind: "person", Relation: "SELF"}
}

// testPrincipalActor is the identity the session logged in as. A tool never
// acts for it unless it is also the subject.
func testPrincipalActor() tara.Actor {
	return tara.Actor{ID: testPrincipal, Name: "Principal Person", Kind: "person", Relation: "SELF"}
}

// newToolClient is the agent-mode fake the core hands a tool handler.
func newToolClient(t *testing.T) *taratest.FakeClient {
	t.Helper()
	return taratest.NewFakeClient(newTestService(), true)
}

// callTool runs the named tool of op. A missing tool fails the test instead of
// panicking on a nil handler.
func callTool(t *testing.T, op *tara.Op, name, args string) (any, error) {
	t.Helper()
	return taratest.ToolNamed(t, newTestService(), name).Handler(context.Background(), op, json.RawMessage(args))
}

// requirePersonalCode fails unless req carries exactly the code of the person
// it is made for. The header is never printed: in a real run it is a personal
// code, and in these tests it is still the value the plugin chose.
func requirePersonalCode(t *testing.T, what string, req tara.Request, want string) {
	t.Helper()
	if got := req.Header.Get(personalCodeHeader); got != want {
		t.Errorf("%s did not carry the code of the person the call is made for", what)
	}
}

func TestToolsInFixedOrder(t *testing.T) {
	// This test checks the order of every tool the plugin offers.
	want := []string{
		"whoami", "appointments", "referrals", "prescriptions",
		"history", "record", "immunizations", "benefits", "dental", "work",
		"profile", "certificates", "overview", "services", "providers", "slots",
		"book", "cancel_appointment", "care_team",
	}
	tools := newTestService().Tools()
	if len(tools) < len(want) {
		t.Fatalf("Tools() has %d tools, want at least %d", len(tools), len(want))
	}
	for i, name := range want {
		if tools[i].Name != name {
			t.Errorf("Tools()[%d] is %q, want %q", i, tools[i].Name, name)
			continue
		}
		if tools[i].Handler == nil {
			t.Errorf("tool %q has no handler", name)
		}
		if tools[i].Description == "" {
			t.Errorf("tool %q has no description", name)
		}
		if name == "care_team" {
			if tools[i].StoredRead != "care_team" {
				t.Errorf("tool %q StoredRead = %q, want %q", name, tools[i].StoredRead, "care_team")
			}
			if tools[i].Write {
				t.Errorf("tool %q declares Write = true, want false", name)
			}
			if tools[i].Effect != "" {
				t.Errorf("tool %q Effect = %q, want empty", name, tools[i].Effect)
			}
		}
	}
}

func TestWhoami(t *testing.T) {
	t.Run("with permissions and roles", func(t *testing.T) {
		fc := newToolClient(t)
		fc.On("current-user", 200, `{"idCode":"`+testSubject+`","name":"`+testSubjectName+
			`","representationTypes":["SELF"],"permissions":["READ_HEALTH_DATA"],"roles":["PATIENT"]}`)

		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, "whoami", "")
		if err != nil {
			t.Fatalf("whoami returned an error (code %q)", tara.CodeOf(err))
		}
		taratest.RequireJSON(t, "whoami", got, `{"id":"`+testSubject+`","name":"`+testSubjectName+
			`","relation":"SELF","permissions":["READ_HEALTH_DATA"],"roles":["PATIENT"]}`)

		reqs := fc.Requests()
		if len(reqs) != 1 {
			t.Fatalf("whoami made %d request(s), want 1", len(reqs))
		}
		if reqs[0].Endpoint != "current-user" {
			t.Errorf("whoami asked for %q, want %q", reqs[0].Endpoint, "current-user")
		}
		taratest.RequireAccept(t, "whoami", reqs[0], "*/*")
		requirePersonalCode(t, "whoami", reqs[0], testSubject)
		taratest.RequireNoQuery(t, "whoami", reqs[0])
	})

	t.Run("without permissions and roles", func(t *testing.T) {
		fc := newToolClient(t)
		fc.On("current-user", 200, `{"idCode":"`+testSubject+`","name":"`+testSubjectName+
			`","representationTypes":["SELF"]}`)

		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, "whoami", "")
		if err != nil {
			t.Fatalf("whoami returned an error (code %q)", tara.CodeOf(err))
		}
		// A field the answer does not hold is left out, not set to null.
		taratest.RequireJSON(t, "whoami", got, `{"id":"`+testSubject+`","name":"`+testSubjectName+
			`","relation":"SELF"}`)
	})

	t.Run("keeps null permissions and roles", func(t *testing.T) {
		fc := newToolClient(t)
		fc.On("current-user", 200, `{"idCode":"`+testSubject+`","name":"`+testSubjectName+
			`","representationTypes":["SELF"],"permissions":null,"roles":null}`)

		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, "whoami", "")
		if err != nil {
			t.Fatalf("whoami returned an error (code %q)", tara.CodeOf(err))
		}
		// A field the answer does hold is copied as it is, null included.
		taratest.RequireJSON(t, "whoami", got, `{"id":"`+testSubject+`","name":"`+testSubjectName+
			`","relation":"SELF","permissions":null,"roles":null}`)
	})

	t.Run("refuses a result that is too large", func(t *testing.T) {
		fc := newToolClient(t)
		fc.On("current-user", 200, `{"idCode":"`+testSubject+`","name":"`+testSubjectName+
			`","representationTypes":["SELF"],"permissions":["`+strings.Repeat("x", listLimit)+`"]}`)

		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, "whoami", "")
		if tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("whoami returned code %q for an oversized result, want %q",
				tara.CodeOf(err), tara.CodeUpstream)
		}
		if want := "upstream_failure: result too large"; err.Error() != want {
			t.Errorf("whoami error text = %q, want %q", err.Error(), want)
		}
		if got != nil {
			t.Errorf("whoami returned a result together with an error")
		}
	})
}

func TestAppointments(t *testing.T) {
	fc := newToolClient(t)
	// The portal's item holds the personal code; the exact comparison below
	// proves that it is dropped.
	fc.On("appointments", 200, `{"result":[{"idRoot":"1.2.5","idExtension":"booking-1","patientId":"SECRET-CODE","effectiveTime":"2026-04-01T09:00:00","performerNameGiven":"MARI","performerNameFamily":"MAASIKAS","locationName":"Clinic","address":{"streetAddressLine":"Street 1","city":null},"serviceDefinition":"Visit","payorCode":"ORG","amount":null,"status":"new","isUpdatable":true}]}`)
	on(t, fc, "digital-registry-appointments", 200,
		`{"result":[{"idRoot":"Dropped","idExtension":"Dropped",`+
			`"patientId":{"root":"r","extension":"c"},`+
			`"effectiveTime":"2026-04-01T09:00:00","performerNameGiven":"MARI",`+
			`"performerNameFamily":"MAASIKAS","locationName":"Clinic",`+
			`"address":{"streetAddressLine":"Näidise tn 1","city":"Tallinn"},`+
			`"serviceDefinition":"silmaarsti vastuvõtt","priorityCode":"R",`+
			`"status":"new"}]}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "appointments", "")
	if err != nil {
		t.Fatalf("appointments returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "appointments", got,
		`{"appointments":[{"id":"1.2.5_booking-1","time":"2026-04-01T09:00:00","practitioner":"MARI MAASIKAS","place":"Clinic","address":"Street 1","service":"Visit","payor":"ORG","amount":null,"status":"new"}],`+
			`"digital-registry-appointments":[{"time":"2026-04-01T09:00:00",`+
			`"practitioner":"MARI MAASIKAS","place":"Clinic",`+
			`"address":"Näidise tn 1, Tallinn","service":"silmaarsti vastuvõtt",`+
			`"status":"new"}]}`)

	reqs := fc.Requests()
	if len(reqs) != 2 {
		t.Fatalf("appointments made %d request(s), want 2", len(reqs))
	}
	if reqs[0].Endpoint != "appointments" {
		t.Errorf("appointments asked for %q, want %q", reqs[0].Endpoint, "appointments")
	}
	taratest.RequireAccept(t, "appointments", reqs[0], "*/*")
	requirePersonalCode(t, "appointments", reqs[0], testSubject)
	taratest.RequireNoQuery(t, "appointments", reqs[0])
	if reqs[1].Endpoint != "digital-registry-appointments" {
		t.Errorf("appointments asked for %q, want %q", reqs[1].Endpoint,
			"digital-registry-appointments")
	}
	taratest.RequireAccept(t, "appointments digital-registry", reqs[1], registryAcceptAppointments)
	requirePersonalCode(t, "appointments digital-registry", reqs[1], testSubject)
}

// TestLargeNumbersPreserved checks that an identifier a float64 cannot hold
// comes back digit for digit: a rounded id names a different document.
func TestLargeNumbersPreserved(t *testing.T) {
	// 2^53 + 1, the first integer a float64 rounds.
	const id = "9007199254740993"

	fc := newToolClient(t)
	fc.On("appointments", 200, `{"result":[{"amount":`+id+`}]}`)
	on(t, fc, "digital-registry-appointments", 200, `{"result":[]}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "appointments", "")
	if err != nil {
		t.Fatalf("appointments returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "appointments", got,
		`{"appointments":[{"id":"","time":"","practitioner":"","place":"","address":"","service":"","payor":"",`+
			`"status":"","amount":`+id+`}],"digital-registry-appointments":[]}`)
}

func TestReferrals(t *testing.T) {
	fc := newToolClient(t)
	// openForDoctor is the portal's own flag and is not kept, so the answer
	// below has one field more than the result.
	fc.On("referrals", 200, `{"result":[{"idRoot":"1.2.3","idExtension":"777",`+
		`"displayName":"Cardiology","validFrom":"2026-01-05","validUntil":"2026-07-05",`+
		`"openForDoctor":true}]}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "referrals", "")
	if err != nil {
		t.Fatalf("referrals returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "referrals", got, `{"items":[{"id":"1.2.3_777","idRoot":"1.2.3",`+
		`"idExtension":"777","displayName":"Cardiology","validFrom":"2026-01-05",`+
		`"validUntil":"2026-07-05"}],`+
		`"total":1,"offset":0,"complete":true}`)

	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("referrals made %d request(s), want 1", len(reqs))
	}
	if reqs[0].Endpoint != "referrals" {
		t.Errorf("referrals asked for %q, want %q", reqs[0].Endpoint, "referrals")
	}
	taratest.RequireAccept(t, "referrals", reqs[0], "*/*")
	requirePersonalCode(t, "referrals", reqs[0], testSubject)
	taratest.RequireNoQuery(t, "referrals", reqs[0])
}

func TestPrescriptions(t *testing.T) {
	fc := newToolClient(t)
	// The answer holds fields the tool does not keep, so the result below is
	// the projection and not the answer.
	fc.On("prescriptions", 200, `{"result":[{"prescriptionMeta":{"id":"7197170168",`+
		`"status":"SOLD","cancellationDate":null},"treatment":{"diagnosis":"R45.2",`+
		`"usageInfo":{"type":"L"}},"medicine":{"price":2.29,"currency":"EUR"}}]}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	op.Now = time.Date(2026, time.March, 15, 12, 0, 0, 0, time.UTC)
	got, err := callTool(t, op, "prescriptions", `{"months":12,"offset":0}`)
	if err != nil {
		t.Fatalf("prescriptions returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "prescriptions", got, `{"items":[{"prescriptionMeta":{"id":"7197170168",`+
		`"status":"SOLD"},"treatment":{"diagnosis":"R45.2","usageInfo":{"type":"L"}},`+
		`"medicine":{"price":2.29,"currency":"EUR"}}],"total":1,"offset":0,"complete":true}`)

	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("prescriptions made %d request(s), want 1", len(reqs))
	}
	req := reqs[0]
	if req.Endpoint != "prescriptions" {
		t.Errorf("prescriptions asked for %q, want %q", req.Endpoint, "prescriptions")
	}
	taratest.RequireAccept(t, "prescriptions", req, acceptPrescriptions)
	requirePersonalCode(t, "prescriptions", req, testSubject)
	if got, want := req.Query.Get("startDate"), "2025-03-15"; got != want {
		t.Errorf("prescriptions startDate = %q, want %q", got, want)
	}
	if got, want := req.Query.Get("endDate"), "2026-03-15"; got != want {
		t.Errorf("prescriptions endDate = %q, want %q", got, want)
	}
	if got, want := req.Query.Get("requestTypes"), "SOLD,WRITTEN"; got != want {
		t.Errorf("prescriptions requestTypes = %q, want %q", got, want)
	}
	if len(req.Query) != 3 {
		t.Errorf("prescriptions sent %d query parameters, want 3", len(req.Query))
	}
}

// TestPrescriptionsWindow checks the three query parameters the tool builds
// from op.Now and the months argument, including the clamp of the window and
// the end of a month.
func TestPrescriptionsWindow(t *testing.T) {
	fixed := time.Date(2026, time.March, 15, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		args string
		now  time.Time // zero means fixed
		from string
		to   string
	}{
		{name: "default is twelve months", args: "", from: "2025-03-15", to: "2026-03-15"},
		{name: "three months", args: `{"months":3}`, from: "2025-12-15", to: "2026-03-15"},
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
			fc.On("prescriptions", 200, `{"result":[]}`)

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			op.Now = fixed
			if !tc.now.IsZero() {
				op.Now = tc.now
			}
			if _, err := callTool(t, op, "prescriptions", tc.args); err != nil {
				t.Fatalf("prescriptions returned an error (code %q)", tara.CodeOf(err))
			}

			reqs := fc.Requests()
			if len(reqs) != 1 {
				t.Fatalf("prescriptions made %d request(s), want 1", len(reqs))
			}
			req := reqs[0]
			if got := req.Query.Get("startDate"); got != tc.from {
				t.Errorf("startDate = %q, want %q", got, tc.from)
			}
			if got := req.Query.Get("endDate"); got != tc.to {
				t.Errorf("endDate = %q, want %q", got, tc.to)
			}
			if got, want := req.Query.Get("requestTypes"), "SOLD,WRITTEN"; got != want {
				t.Errorf("requestTypes = %q, want %q", got, want)
			}
			if len(req.Query) != 3 {
				t.Errorf("prescriptions sent %d query parameters, want 3", len(req.Query))
			}
		})
	}
}

func TestUnknownArgumentRejected(t *testing.T) {
	for _, name := range []string{"whoami", "appointments", "referrals", "prescriptions",
		"services", "providers", "slots"} {
		t.Run(name, func(t *testing.T) {
			fc := newToolClient(t)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())

			_, err := callTool(t, op, name, `{"zz_unknown":1}`)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("%s returned code %q for an unknown argument, want %q",
					name, tara.CodeOf(err), tara.CodeBadRequest)
			}
			if got, want := err.Error(), "bad_request: invalid arguments"; got != want {
				t.Errorf("%s error text = %q, want %q", name, got, want)
			}
			if got := len(fc.Requests()); got != 0 {
				t.Errorf("%s sent %d request(s) for an unknown argument, want 0", name, got)
			}
			if got := len(fc.Refused()); got != 0 {
				t.Errorf("%s attempted %d refused request(s), want 0", name, got)
			}
		})
	}
}

// TestToolUsesSubjectNotPrincipal checks that every tool acts for the verified
// subject, whatever the portal answers and whoever logged in.
func TestToolUsesSubjectNotPrincipal(t *testing.T) {
	cases := []struct {
		tool     string
		endpoint string
		body     string
	}{
		{
			tool:     "whoami",
			endpoint: "current-user",
			body:     `{"idCode":"` + testOtherSubject + `","name":"Other Person","representationTypes":["SELF"]}`,
		},
		{tool: "appointments", endpoint: "appointments", body: `{"result":[]}`},
		{tool: "referrals", endpoint: "referrals", body: `{"result":[]}`},
		{tool: "prescriptions", endpoint: "prescriptions", body: `{"result":[]}`},
	}
	for _, tc := range cases {
		t.Run(tc.tool, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On(tc.endpoint, 200, tc.body)
			if tc.tool == "appointments" {
				on(t, fc, "digital-registry-appointments", 200, `{"result":[]}`)
			}

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, tc.tool, "")
			if err != nil {
				t.Fatalf("%s returned an error (code %q)", tc.tool, tara.CodeOf(err))
			}
			if tc.tool == "whoami" {
				// The answer names another person; the tool reports the
				// subject the core verified.
				taratest.RequireJSON(t, "whoami", got, `{"id":"`+testSubject+`","name":"`+testSubjectName+
					`","relation":"SELF"}`)
			}

			reqs := fc.Requests()
			if len(reqs) == 0 {
				t.Fatalf("%s made no request", tc.tool)
			}
			// The subject's code and the principal's are different strings, so
			// the exact header check also catches a tool acting for the
			// principal.
			for _, req := range reqs {
				requirePersonalCode(t, tc.tool, req, testSubject)
			}
		})
	}
}

func TestListResultPaging(t *testing.T) {
	items := []any{
		map[string]any{"id": "item-1", "name": strings.Repeat("a", 40)},
		map[string]any{"id": "item-2", "name": strings.Repeat("b", 40)},
		map[string]any{"id": "item-3", "name": strings.Repeat("c", 40)},
		map[string]any{"id": "item-4", "name": strings.Repeat("d", 40)},
		map[string]any{"id": "item-5", "name": strings.Repeat("e", 40)},
	}
	// max is the exact size of a window of two items, so a third cannot fit.
	firstWant := taratest.JSONText(t, map[string]any{
		"items":       []any{items[0], items[1]},
		"total":       5,
		"offset":      0,
		"complete":    false,
		"next_offset": 2,
	})
	max := len(firstWant)

	first, err := listResult(items, 0, max)
	if err != nil {
		t.Fatalf("listResult(items, 0) returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "the first window", first, firstWant)
	if size := len(taratest.JSONText(t, first)); size > max {
		t.Errorf("the first window is %d bytes, want at most %d", size, max)
	}

	// The offset the envelope names returns the rest, two items at a time.
	secondWant := taratest.JSONText(t, map[string]any{
		"items":       []any{items[2], items[3]},
		"total":       5,
		"offset":      2,
		"complete":    false,
		"next_offset": 4,
	})
	second, err := listResult(items, 2, max)
	if err != nil {
		t.Fatalf("listResult(items, 2) returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "the second window", second, secondWant)

	thirdWant := taratest.JSONText(t, map[string]any{
		"items":    []any{items[4]},
		"total":    5,
		"offset":   4,
		"complete": true,
	})
	third, err := listResult(items, 4, max)
	if err != nil {
		t.Fatalf("listResult(items, 4) returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "the last window", third, thirdWant)
}

func TestListResultBadOffset(t *testing.T) {
	items := []any{
		map[string]any{"id": "item-1"},
		map[string]any{"id": "item-2"},
		map[string]any{"id": "item-3"},
	}
	cases := []struct {
		name   string
		offset int
	}{
		{name: "negative", offset: -1},
		{name: "beyond the end", offset: 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := listResult(items, tc.offset, 4096)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("listResult(items, %d) returned code %q, want %q",
					tc.offset, tara.CodeOf(err), tara.CodeBadRequest)
			}
			if want := "bad_request: offset out of range"; err.Error() != want {
				t.Errorf("listResult error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("listResult returned an envelope together with an error")
			}
		})
	}

	// The end itself is allowed: there is nothing left and the list is whole.
	got, err := listResult(items, len(items), 4096)
	if err != nil {
		t.Fatalf("listResult(items, %d) returned an error (code %q)", len(items), tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "the empty tail", got, `{"items":[],"total":3,"offset":3,"complete":true}`)
}

func TestListResultSingleItemTooLarge(t *testing.T) {
	items := []any{map[string]any{"id": strings.Repeat("x", 200)}}

	got, err := listResult(items, 0, 20)
	if tara.CodeOf(err) != tara.CodeUpstream {
		t.Fatalf("listResult returned code %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
	}
	if want := "upstream_failure: item too large"; err.Error() != want {
		t.Errorf("listResult error text = %q, want %q", err.Error(), want)
	}
	// An envelope whose next_offset equals its offset would never move on.
	if got != nil {
		t.Errorf("listResult returned an envelope together with an error")
	}
}

// wantListSchema is the OutputSchema docs/plan/E4-projections.md prescribes for
// every list tool. It is written out in full here, so that a change in the
// plugin's own copy cannot pass unnoticed.
const wantListSchema = `{"type": "object", "properties": {"items": {"type": "array", "items": {"type": "object"}}, "total": {"type": "integer"}, "offset": {"type": "integer"}, "complete": {"type": "boolean"}, "next_offset": {"type": "integer"}}, "required": ["items", "total", "offset", "complete"]}`

// requireMatchesExpected runs the named list tool on its fixture and compares
// the envelope with the expected file of E4-S1. Neither side is printed on a
// mismatch: the fixture is a portal answer and never belongs in test output.
func requireMatchesExpected(t *testing.T, tool, fixture, args string) {
	t.Helper()
	expected := taratest.Testdata(t, "expected/"+tool+".json")

	fc := newToolClient(t)
	fc.On(tool, 200, taratest.Testdata(t, fixture))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	// A fixed now keeps the prescriptions window out of the comparison.
	op.Now = time.Date(2026, time.March, 15, 12, 0, 0, 0, time.UTC)
	got, err := callTool(t, op, tool, args)
	if err != nil {
		t.Fatalf("%s returned an error (code %q)", tool, tara.CodeOf(err))
	}
	if got == nil {
		t.Fatalf("%s returned no result", tool)
	}
	if !reflect.DeepEqual(taratest.DecodeJSON(t, taratest.JSONText(t, got)), taratest.DecodeJSON(t, expected)) {
		t.Errorf("%s does not match testdata/expected/%s.json", tool, tool)
	}
	taratest.RequireJSON(t, "the output schema of "+tool, taratest.ToolNamed(t, newTestService(), tool).OutputSchema, wantListSchema)
}

func TestAppointmentsMatchesExpected(t *testing.T) {
	fc := newToolClient(t)
	fc.On("appointments", 200, taratest.Testdata(t, "appointments.json"))
	on(t, fc, "digital-registry-appointments", 200, taratest.Testdata(t, "digital-registry-appointments.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	op.Now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	got, err := callTool(t, op, "appointments", "")
	if err != nil {
		t.Fatalf("appointments returned an error (code %q)", tara.CodeOf(err))
	}
	requireMatchesExpectedFile(t, "appointments", got, "expected/appointments.json")
	taratest.RequireJSON(t, "the output schema of appointments", taratest.ToolNamed(t, newTestService(), "appointments").OutputSchema,
		`{"type":"object","properties":{"appointments":{},"digital-registry-appointments":{}},`+
			`"required":["appointments","digital-registry-appointments"]}`)
}

// TestAppointmentsBoth checks that the appointments tool reads both the
// classical appointments endpoint and the national registry appointments, and
// that the window of the registry call follows the months_back and months_ahead
// arguments around op.Now.
func TestAppointmentsBoth(t *testing.T) {
	fixed := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		args string
		from string
		to   string
	}{
		{name: "defaults", args: "", from: "2025-12-14", to: "2027-12-14"},
		{
			name: "explicit window",
			args: `{"months_back":6,"months_ahead":3}`,
			from: "2026-06-14", to: "2027-03-14",
		},
		{
			name: "no window around today",
			args: `{"months_back":0,"months_ahead":0}`,
			from: "2026-12-14", to: "2026-12-14",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("appointments", 200, taratest.Testdata(t, "appointments.json"))
			on(t, fc, "digital-registry-appointments", 200,
				taratest.Testdata(t, "digital-registry-appointments.json"))

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			op.Now = fixed
			got, err := callTool(t, op, "appointments", tc.args)
			if err != nil {
				t.Fatalf("appointments returned an error (code %q)", tara.CodeOf(err))
			}
			requireMatchesExpectedFile(t, "appointments", got, "expected/appointments.json")

			reqs := fc.Requests()
			if len(reqs) != 2 {
				t.Fatalf("appointments made %d request(s), want 2", len(reqs))
			}
			if reqs[0].Endpoint != "appointments" {
				t.Errorf("appointments request 0 asked for %q, want %q", reqs[0].Endpoint,
					"appointments")
			}
			taratest.RequireAccept(t, "appointments", reqs[0], "*/*")
			requirePersonalCode(t, "appointments", reqs[0], testSubject)
			taratest.RequireNoQuery(t, "appointments", reqs[0])

			if reqs[1].Endpoint != "digital-registry-appointments" {
				t.Errorf("appointments request 1 asked for %q, want %q", reqs[1].Endpoint,
					"digital-registry-appointments")
			}
			taratest.RequireAccept(t, "appointments digital-registry", reqs[1], registryAcceptAppointments)
			requirePersonalCode(t, "appointments digital-registry", reqs[1], testSubject)
			if len(reqs[1].Query) != 2 {
				t.Errorf("digital-registry-appointments sent %d query parameter(s), want 2",
					len(reqs[1].Query))
			}
			if got := reqs[1].Query.Get("dateFrom"); got != tc.from {
				t.Errorf("digital-registry-appointments dateFrom = %q, want %q", got, tc.from)
			}
			if got := reqs[1].Query.Get("dateTo"); got != tc.to {
				t.Errorf("digital-registry-appointments dateTo = %q, want %q", got, tc.to)
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("appointments attempted %d refused request(s), want 0", n)
			}
		})
	}
}

// TestAppointmentsRejects checks that the months_back and months_ahead
// arguments are bounded and that no other argument is accepted.
func TestAppointmentsRejects(t *testing.T) {
	cases := []struct {
		name string
		args string
		want string
	}{
		{
			name: "months_back below zero",
			args: `{"months_back":-1}`,
			want: "bad_request: months_back must be between 0 and 60",
		},
		{
			name: "months_back too large",
			args: `{"months_back":61}`,
			want: "bad_request: months_back must be between 0 and 60",
		},
		{
			name: "months_ahead below zero",
			args: `{"months_ahead":-1}`,
			want: "bad_request: months_ahead must be between 0 and 24",
		},
		{
			name: "months_ahead too large",
			args: `{"months_ahead":25}`,
			want: "bad_request: months_ahead must be between 0 and 24",
		},
		{
			name: "wrong type",
			args: `{"months_back":"12"}`,
			want: "bad_request: invalid arguments",
		},
		{
			name: "old offset argument is gone",
			args: `{"offset":0}`,
			want: "bad_request: invalid arguments",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "appointments", tc.args)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("appointments returned code %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
			}
			if err.Error() != tc.want {
				t.Errorf("appointments error text = %q, want %q", err.Error(), tc.want)
			}
			if got != nil {
				t.Errorf("appointments returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 0 {
				t.Errorf("appointments sent %d request(s), want 0", n)
			}
		})
	}
}

func TestReferralsMatchesExpected(t *testing.T) {
	requireMatchesExpected(t, "referrals", "referrals.json", "")
}

// TestReferralsProjectID checks that every referral carries id, the
// "<idRoot>_<idExtension>" value slots and book accept unchanged, and that the
// referrals description tells an agent to pass it on.
func TestReferralsProjectID(t *testing.T) {
	fc := newToolClient(t)
	fc.On("referrals", 200, `{"result":[{"idRoot":"1.2.3","idExtension":"777",`+
		`"displayName":"Cardiology"},{"idRoot":"1.3.6.1.4.1.28284.8.8934.6.6.9",`+
		`"idExtension":"88765485.R09876","displayName":"Radiology"}]}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "referrals", "")
	if err != nil {
		t.Fatalf("referrals returned an error (code %q)", tara.CodeOf(err))
	}
	result, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("referrals returned a result that is not an object")
	}
	items, ok := result["items"].([]any)
	if !ok || len(items) != 2 {
		t.Fatalf("referrals returned %d item(s), want 2", len(items))
	}
	wantIDs := []string{
		"1.2.3_777",
		"1.3.6.1.4.1.28284.8.8934.6.6.9_88765485.R09876",
	}
	for i, wantID := range wantIDs {
		item, ok := items[i].(map[string]any)
		if !ok {
			t.Fatalf("referral %d is not an object", i)
		}
		if got, _ := item["id"].(string); got != wantID {
			t.Errorf("referral %d id does not match idRoot_idExtension", i)
		}
	}
	if got, _ := items[0].(map[string]any)["idRoot"].(string); got != "1.2.3" {
		t.Errorf("referral 0 idRoot = %q, want %q", got, "1.2.3")
	}
	desc := taratest.ToolNamed(t, newTestService(), "referrals").Description
	if !strings.Contains(desc, "id") || !strings.Contains(desc, "slots") || !strings.Contains(desc, "book") {
		t.Errorf("the referrals description does not tell an agent to pass id to slots and book")
	}
}

// TestReferralsMalformedID checks that a referral whose idRoot or idExtension
// is missing, null, not a string or empty, or whose combined id is not a valid
// referral id, is an unreadable answer instead of an id like "root_" or "_ext".
func TestReferralsMalformedID(t *testing.T) {
	cases := []struct {
		name string
		item string
	}{
		{name: "missing root", item: `{"idExtension":"777","displayName":"Cardiology"}`},
		{name: "missing extension", item: `{"idRoot":"1.2.3","displayName":"Cardiology"}`},
		{name: "null root", item: `{"idRoot":null,"idExtension":"777"}`},
		{name: "null extension", item: `{"idRoot":"1.2.3","idExtension":null}`},
		{name: "number root", item: `{"idRoot":1,"idExtension":"777"}`},
		{name: "bool extension", item: `{"idRoot":"1.2.3","idExtension":true}`},
		{name: "empty root", item: `{"idRoot":"","idExtension":"777"}`},
		{name: "empty extension", item: `{"idRoot":"1.2.3","idExtension":""}`},
		{name: "item not object", item: `"1.2.3_777"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("referrals", 200, `{"result":[`+tc.item+`]}`)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "referrals", "")
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("referrals returned code %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unreadable answer"; err.Error() != want {
				t.Errorf("referrals error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("referrals returned a result together with an error")
			}
		})
	}
}

func TestPrescriptionsMatchesExpected(t *testing.T) {
	requireMatchesExpected(t, "prescriptions", "prescriptions.json", `{"months":12,"offset":0}`)
}

// TestAppointmentsKeepsOtherPart checks through the real core that a 403 on
// either appointment endpoint marks only that part resource_denied and still
// returns the other list exactly.
func TestAppointmentsKeepsOtherPart(t *testing.T) {
	cases := []struct {
		name        string
		refusedPath string
		refusedKey  string
	}{
		{
			name:        "appointments refused",
			refusedPath: "/api/appointments",
			refusedKey:  "appointments",
		},
		{
			name:        "digital registry appointments refused",
			refusedPath: "/api/digital-registry/appointments",
			refusedKey:  "digital-registry-appointments",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, p, svc := newIntegrationCore(t)
			completeIntegrationLogin(t, c, p)
			p.SetData("/api/appointments", integrationPrincipalID,
				taratest.Testdata(t, "appointments.json"))
			p.SetData("/api/digital-registry/appointments", integrationPrincipalID,
				taratest.Testdata(t, "digital-registry-appointments.json"))
			p.FailAlways(http.MethodGet, tc.refusedPath, http.StatusForbidden, "TOPSECRET")
			p.ResetRequests()

			appointments := integrationTool(t, svc, "appointments")
			result, subject, err := c.Run(context.Background(), integrationService, "",
				tara.RunHooks{},
				func(ctx context.Context, op *tara.Op) (any, error) {
					return appointments.Handler(ctx, op, json.RawMessage(`{}`))
				})
			if err != nil {
				t.Fatalf("appointments with one refused part returned code %q", tara.CodeOf(err))
			}
			if subject.ID != integrationPrincipalID {
				t.Fatalf("appointments reported a subject other than the principal")
			}
			if result == nil {
				t.Fatalf("appointments with one refused part returned no result")
			}
			want, ok := taratest.DecodeJSON(t, taratest.Testdata(t, "expected/appointments.json")).(map[string]any)
			if !ok {
				t.Fatalf("the expected appointments fixture is not an object")
			}
			want[tc.refusedKey] = taratest.DecodeJSON(t, `{"error":"resource_denied"}`)
			if !reflect.DeepEqual(taratest.DecodeJSON(t, taratest.JSONText(t, result)), want) {
				t.Errorf("appointments with %s refused did not keep the other part exactly",
					tc.refusedKey)
			}
			if strings.Contains(taratest.JSONText(t, result), "TOPSECRET") {
				t.Errorf("appointments result repeats the refused portal body")
			}
			for _, path := range []string{"/api/appointments", "/api/digital-registry/appointments"} {
				if got := requestCount(p, http.MethodGet, path); got != 1 {
					t.Errorf("appointments requested %s %d time(s), want once", path, got)
				}
			}
			if got := requestCount(p, http.MethodGet, "/sso/token-info"); got != 1 {
				t.Errorf("appointments checked the session %d time(s), want once", got)
			}
		})
	}
}

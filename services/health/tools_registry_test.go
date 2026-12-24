package health

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// The media types and the content type of the digital-registry requests,
// written out here so that the plugin's own copies are checked against them.
const (
	registryAcceptServices     = "application/vnd.health-portal.digital-registry.service.list+json; version=2.0; charset=utf-8"
	registryAcceptSlots        = "application/vnd.health-portal.slots.search.response+json; version=5.0; charset=utf-8"
	registryAcceptAppointments = "application/vnd.health-portal.digital-registry.appointments-history+json; version=1.0; charset=utf-8"
)

// requireMatchesExpectedFile fails unless got marshals to the JSON of
// testdata/<name>. Neither side is printed on a mismatch: the fixture is a
// portal answer and never belongs in test output.
func requireMatchesExpectedFile(t *testing.T, what string, got any, name string) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s returned no result", what)
	}
	if !reflect.DeepEqual(taratest.DecodeJSON(t, taratest.JSONText(t, got)), taratest.DecodeJSON(t, taratest.Testdata(t, name))) {
		t.Errorf("%s does not match testdata/%s", what, name)
	}
}

// on sets the answer of an endpoint and fails the test when the service does
// not declare it: a missing declaration is an assertion failure, not a panic
// inside the fake client.
func on(t *testing.T, fc *taratest.FakeClient, endpoint string, status int, body string) {
	t.Helper()
	for _, ep := range newTestService().Endpoints() {
		if ep.Name == endpoint {
			fc.On(endpoint, status, body)
			return
		}
	}
	t.Fatalf("the service does not declare endpoint %q", endpoint)
}

// containsKey reports whether any object nested anywhere in v holds key.
func containsKey(v any, key string) bool {
	switch node := v.(type) {
	case map[string]any:
		if _, present := node[key]; present {
			return true
		}
		for _, child := range node {
			if containsKey(child, key) {
				return true
			}
		}
	case []any:
		for _, child := range node {
			if containsKey(child, key) {
				return true
			}
		}
	}
	return false
}

// TestServicesAll checks the services tool with no query: every service of the
// fixture is listed, projected to its code and name, and the request asks for
// all services without a search term.
func TestServicesAll(t *testing.T) {
	fc := newToolClient(t)
	on(t, fc, "digital-registry-services", 200, taratest.Testdata(t, "digital-registry-services.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "services", "")
	if err != nil {
		t.Fatalf("services returned an error (code %q)", tara.CodeOf(err))
	}
	requireMatchesExpectedFile(t, "services", got, "expected/services.json")

	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("services made %d request(s), want 1", len(reqs))
	}
	req := reqs[0]
	if req.Endpoint != "digital-registry-services" {
		t.Errorf("services asked for %q, want %q", req.Endpoint, "digital-registry-services")
	}
	taratest.RequireAccept(t, "services", req, registryAcceptServices)
	requirePersonalCode(t, "services", req, testSubject)
	if len(req.Query) != 2 {
		t.Errorf("services sent %d query parameter(s), want 2", len(req.Query))
	}
	if got := req.Query.Get("requestType"); got != "ALL" {
		t.Errorf("services requestType = %q, want %q", got, "ALL")
	}
	if got := req.Query.Get("excludePaid"); got != "false" {
		t.Errorf("services excludePaid = %q, want %q", got, "false")
	}
	if _, present := req.Query["searchTerm"]; present {
		t.Errorf("services sent searchTerm without a query, want none")
	}
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("services attempted %d refused request(s), want 0", n)
	}
	taratest.RequireJSON(t, "the output schema of services", taratest.ToolNamed(t, newTestService(), "services").OutputSchema, wantListSchema)
}

// TestServicesQuery checks the search term of the services request: the portal
// double-encodes it, so the client is given the already percent-encoded term.
func TestServicesQuery(t *testing.T) {
	cases := []struct {
		name       string
		args       string
		searchTerm string
	}{
		{
			name:       "a phrase becomes encoded",
			args:       `{"query":"silma arst"}`,
			searchTerm: "silma%20arst",
		},
		{
			name:       "surrounding spaces are trimmed",
			args:       `{"query":"  silma arst  "}`,
			searchTerm: "silma%20arst",
		},
		{
			name:       "the shortest allowed query",
			args:       `{"query":"sii"}`,
			searchTerm: "sii",
		},
		{
			name:       "the longest allowed query",
			args:       `{"query":"` + strings.Repeat("a", 64) + `"}`,
			searchTerm: strings.Repeat("a", 64),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			on(t, fc, "digital-registry-services", 200, taratest.Testdata(t, "digital-registry-services.json"))

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			if _, err := callTool(t, op, "services", tc.args); err != nil {
				t.Fatalf("services returned an error (code %q)", tara.CodeOf(err))
			}
			reqs := fc.Requests()
			if len(reqs) != 1 {
				t.Fatalf("services made %d request(s), want 1", len(reqs))
			}
			req := reqs[0]
			taratest.RequireAccept(t, "services", req, registryAcceptServices)
			requirePersonalCode(t, "services", req, testSubject)
			if len(req.Query) != 3 {
				t.Errorf("services sent %d query parameter(s), want 3", len(req.Query))
			}
			if got := req.Query.Get("searchTerm"); got != tc.searchTerm {
				t.Errorf("services searchTerm = %q, want %q", got, tc.searchTerm)
			}
			if got := req.Query.Get("requestType"); got != "ALL" {
				t.Errorf("services requestType = %q, want %q", got, "ALL")
			}
			if got := req.Query.Get("excludePaid"); got != "false" {
				t.Errorf("services excludePaid = %q, want %q", got, "false")
			}
		})
	}
}

// TestServicesQueryTooShort checks that a query outside 3 to 64 characters
// after trimming is refused before the portal is called.
func TestServicesQueryTooShort(t *testing.T) {
	cases := []struct {
		name string
		args string
	}{
		{name: "two characters", args: `{"query":"ab"}`},
		{name: "two characters after trimming", args: `{"query":"  ab  "}`},
		{name: "empty", args: `{"query":""}`},
		{name: "blank", args: `{"query":"   "}`},
		{name: "too long", args: `{"query":"` + strings.Repeat("a", 65) + `"}`},
		{name: "wrong type", args: `{"query":5}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "services", tc.args)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("services returned code %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
			}
			if tc.name != "wrong type" {
				if want := "bad_request: query must be 3 to 64 characters"; err.Error() != want {
					t.Errorf("services error text = %q, want %q", err.Error(), want)
				}
			}
			if got != nil {
				t.Errorf("services returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 0 {
				t.Errorf("services sent %d request(s), want 0", n)
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("services attempted %d refused request(s), want 0", n)
			}
		})
	}
}

// TestProviders checks the exact projection of the providers fixture and the
// request that reads it.
func TestProviders(t *testing.T) {
	fc := newToolClient(t)
	on(t, fc, "digital-registry-providers", 200, taratest.Testdata(t, "digital-registry-providers.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "providers", `{"service":"AOF001"}`)
	if err != nil {
		t.Fatalf("providers returned an error (code %q)", tara.CodeOf(err))
	}
	requireMatchesExpectedFile(t, "providers", got, "expected/providers.json")

	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("providers made %d request(s), want 1", len(reqs))
	}
	req := reqs[0]
	if req.Endpoint != "digital-registry-providers" {
		t.Errorf("providers asked for %q, want %q", req.Endpoint, "digital-registry-providers")
	}
	taratest.RequireAccept(t, "providers", req, "*/*")
	requirePersonalCode(t, "providers", req, testSubject)
	if len(req.Query) != 1 {
		t.Errorf("providers sent %d query parameter(s), want 1", len(req.Query))
	}
	if got := req.Query.Get("serviceCodeContains"); got != "AOF001" {
		t.Errorf("providers serviceCodeContains = %q, want %q", got, "AOF001")
	}
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("providers attempted %d refused request(s), want 0", n)
	}
	taratest.RequireJSON(t, "the output schema of providers", taratest.ToolNamed(t, newTestService(), "providers").OutputSchema, wantListSchema)
}

// TestProvidersBadCode checks that a service code outside the allowed form is
// refused before the portal is called.
func TestProvidersBadCode(t *testing.T) {
	for _, args := range []string{
		`{"service":"aof001"}`,
		`{"service":"AO"}`,
		`{"service":"AOF0012345678"}`,
		`{"service":""}`,
		`{"service":"AOF-01"}`,
		`{}`,
		`{"service":5}`,
	} {
		t.Run(args, func(t *testing.T) {
			fc := newToolClient(t)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "providers", args)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("providers returned code %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
			}
			if args == `{"service":5}` {
				if want := "bad_request: invalid arguments"; err.Error() != want {
					t.Errorf("providers error text = %q, want %q", err.Error(), want)
				}
			} else if want := "bad_request: service must be 3 to 12 capital letters or digits"; err.Error() != want {
				t.Errorf("providers error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("providers returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 0 {
				t.Errorf("providers sent %d request(s), want 0", n)
			}
		})
	}
}

// TestSlotsDefaults checks the slot search with no optional arguments: the body
// is exactly the ten-key filter the portal requires, the request is a POST
// without a personal-code header, and the Accept and Content-Type headers are
// the ones the portal expects.
func TestSlotsDefaults(t *testing.T) {
	fc := newToolClient(t)
	on(t, fc, "digital-registry-slots", 200,
		`{"result":[],"appointments":[],"pageable":{"hasNext":false,"pageNumber":1,`+
			`"pageSize":100,"totalSize":0},"resultType":"ORIGINAL_QUERY"}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	op.Now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	got, err := callTool(t, op, "slots", `{"service":"AOF001"}`)
	if err != nil {
		t.Fatalf("slots returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "slots", got,
		`{"items":[],"total":0,"page":1,"has_next":false,"result_type":"ORIGINAL_QUERY"}`)

	declared := false
	for _, ep := range newTestService().Endpoints() {
		if ep.Name != "digital-registry-slots" {
			continue
		}
		declared = true
		if ep.Method != "POST" {
			t.Errorf("digital-registry-slots method = %q, want %q", ep.Method, "POST")
		}
		if !ep.AgentReadable {
			t.Errorf("digital-registry-slots is not agent-readable")
		}
		if ep.StateChanging {
			t.Errorf("digital-registry-slots is state-changing")
		}
	}
	if !declared {
		t.Fatalf("the service does not declare digital-registry-slots")
	}

	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("slots made %d request(s), want 1", len(reqs))
	}
	req := reqs[0]
	if req.Endpoint != "digital-registry-slots" {
		t.Errorf("slots asked for %q, want %q", req.Endpoint, "digital-registry-slots")
	}
	if got := req.Header.Get(personalCodeHeader); got != "" {
		t.Errorf("slots sent a personal-code header, want none")
	}
	taratest.RequireAccept(t, "slots", req, registryAcceptSlots)
	if got := req.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("slots Content-Type = %q, want %q", got, "application/json")
	}
	if len(req.PathArgs) != 0 {
		t.Errorf("slots sent %d path argument(s), want 0", len(req.PathArgs))
	}
	if len(req.Query) != 0 {
		t.Errorf("slots sent %d query parameter(s), want 0", len(req.Query))
	}
	wantBody := `{"personalCode":"` + testSubject + `","filter":{"providerRegCodes":[],` +
		`"practitionerNames":[],"countyCodes":[],"serviceCode":"AOF001",` +
		`"dateFrom":"2026-12-14","dateTo":"2027-04-14","payorCode":"ORG",` +
		`"timeRange":"RANGE_ALL","onlyBookableSlots":false,"weekdays":[]},` +
		`"pageable":{"pageNumber":1,"pageSize":100}}`
	if got := string(req.Body); got != wantBody {
		t.Errorf("the slot search body does not match the expected JSON")
	}
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("slots attempted %d refused request(s), want 0", n)
	}
	taratest.RequireJSON(t, "the output schema of slots", taratest.ToolNamed(t, newTestService(), "slots").OutputSchema,
		`{"type":"object","properties":{"items":{"type":"array","items":{"type":"object"}},`+
			`"total":{"type":"integer"},"page":{"type":"integer"},`+
			`"has_next":{"type":"boolean"},"result_type":{"type":"string"}},`+
			`"required":["items","total","page","has_next","result_type"]}`)
}

// TestSlotsAllArguments checks that every optional argument reaches the search
// body, including all four time-of-day ranges.
func TestSlotsAllArguments(t *testing.T) {
	cases := []struct {
		timeOfDay string
		timeRange string
	}{
		{timeOfDay: "any", timeRange: "RANGE_ALL"},
		{timeOfDay: "morning", timeRange: "RANGE_7_12"},
		{timeOfDay: "afternoon", timeRange: "RANGE_12_17"},
		{timeOfDay: "evening", timeRange: "RANGE_17_22"},
	}
	for _, tc := range cases {
		t.Run(tc.timeOfDay, func(t *testing.T) {
			fc := newToolClient(t)
			on(t, fc, "digital-registry-slots", 200, `{"result":[],"pageable":{"hasNext":false,`+
				`"pageNumber":3,"pageSize":100,"totalSize":0},"resultType":"ORIGINAL_QUERY"}`)

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			op.Now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
			args := `{"service":"AOF001","from":"2026-12-20","to":"2027-01-20",` +
				`"counties":["37","79"],"providers":["90000001","10000002"],` +
				`"include_paid":true,"time_of_day":"` + tc.timeOfDay + `",` +
				`"only_bookable":true,"weekdays":["MONDAY","FRIDAY"],"page":3}`
			if _, err := callTool(t, op, "slots", args); err != nil {
				t.Fatalf("slots returned an error (code %q)", tara.CodeOf(err))
			}
			reqs := fc.Requests()
			if len(reqs) != 1 {
				t.Fatalf("slots made %d request(s), want 1", len(reqs))
			}
			wantBody := `{"personalCode":"` + testSubject + `","filter":{` +
				`"providerRegCodes":["90000001","10000002"],"practitionerNames":[],` +
				`"countyCodes":["37","79"],"serviceCode":"AOF001",` +
				`"dateFrom":"2026-12-20","dateTo":"2027-01-20","payorCode":"ALL",` +
				`"timeRange":"` + tc.timeRange + `","onlyBookableSlots":true,` +
				`"weekdays":["MONDAY","FRIDAY"]},` +
				`"pageable":{"pageNumber":3,"pageSize":100}}`
			if got := string(reqs[0].Body); got != wantBody {
				t.Errorf("the slot search body does not match the expected JSON")
			}
			if got := reqs[0].Header.Get(personalCodeHeader); got != "" {
				t.Errorf("slots sent a personal-code header, want none")
			}
			taratest.RequireAccept(t, "slots", reqs[0], registryAcceptSlots)
		})
	}
}

// TestSlotsProjection checks the exact result for the slots fixture.
func TestSlotsProjection(t *testing.T) {
	fc := newToolClient(t)
	on(t, fc, "digital-registry-slots", 200, taratest.Testdata(t, "digital-registry-slots.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	op.Now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	got, err := callTool(t, op, "slots", `{"service":"AOF001"}`)
	if err != nil {
		t.Fatalf("slots returned an error (code %q)", tara.CodeOf(err))
	}
	requireMatchesExpectedFile(t, "slots", got, "expected/slots.json")
}

// TestSlotsReferralBody checks that the slot search sends referral_id as the
// top-level referralId exactly when it is given, and that the slots description
// says times that need a referral are bookable only when it is given.
func TestSlotsReferralBody(t *testing.T) {
	longExtension := strings.Repeat("x", 128-len("1.2.3_"))
	cases := []struct {
		name         string
		args         string
		wantGiven    bool
		wantReferral string
	}{
		{
			name: "absent",
			args: `{"service":"AOF001"}`,
		},
		{
			name:         "given",
			args:         `{"service":"AOF001","referral_id":"1.3.6.1.4.1.28284.8.8934.6.6.9_88765485.R09876"}`,
			wantGiven:    true,
			wantReferral: "1.3.6.1.4.1.28284.8.8934.6.6.9_88765485.R09876",
		},
		{
			name:         "128 bytes",
			args:         `{"service":"AOF001","referral_id":"1.2.3_` + longExtension + `"}`,
			wantGiven:    true,
			wantReferral: "1.2.3_" + longExtension,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			on(t, fc, "digital-registry-slots", 200, `{"result":[],"pageable":{"hasNext":false,`+
				`"pageNumber":1,"pageSize":100,"totalSize":0},"resultType":"ORIGINAL_QUERY"}`)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			op.Now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
			if _, err := callTool(t, op, "slots", tc.args); err != nil {
				t.Fatalf("slots returned an error (code %q)", tara.CodeOf(err))
			}
			reqs := fc.Requests()
			if len(reqs) != 1 {
				t.Fatalf("slots made %d request(s), want 1", len(reqs))
			}
			var body map[string]any
			if err := json.Unmarshal(reqs[0].Body, &body); err != nil {
				t.Fatalf("the slot search body is not a JSON object")
			}
			value, present := body["referralId"]
			if tc.wantGiven {
				if !present {
					t.Errorf("the slot search body has no referralId")
				} else if got, _ := value.(string); got != tc.wantReferral {
					t.Errorf("the slot search referralId does not match the referral_id argument")
				}
			} else if present {
				t.Errorf("the slot search body sent referralId without a referral_id argument")
			}
		})
	}
	desc := taratest.ToolNamed(t, newTestService(), "slots").Description
	if !strings.Contains(desc, "referral_id") {
		t.Errorf("the slots description does not mention referral_id")
	}
	if !strings.Contains(desc, "referral") || !strings.Contains(desc, "bookable") {
		t.Errorf("the slots description does not say that times needing a referral are bookable only with referral_id")
	}
}

// TestSlotsReferralInvalid checks every rule of the referral_id argument: a
// refused value is answered bad_request with our message and nothing is sent.
func TestSlotsReferralInvalid(t *testing.T) {
	tooLong := "1.2.3_" + strings.Repeat("x", 129-len("1.2.3_"))
	cases := []struct {
		name  string
		value string
	}{
		{name: "empty", value: ""},
		{name: "no underscore", value: "1.2.3"},
		{name: "empty root", value: "_777"},
		{name: "empty extension", value: "1.2.3_"},
		{name: "129 bytes", value: tooLong},
		{name: "newline", value: "1.2.3_77\n7"},
		{name: "tab", value: "1.2.3_77\t7"},
		{name: "nul", value: "1.2.3_77\x007"},
		{name: "del", value: "1.2.3_77\x7f7"},
	}
	const want = "bad_request: referral_id must be <root>_<extension>, at most 128 bytes and without control characters"
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			encoded, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatalf("could not encode the referral_id argument")
			}
			fc := newToolClient(t)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			op.Now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
			got, err := callTool(t, op, "slots",
				`{"service":"AOF001","referral_id":`+string(encoded)+`}`)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("slots returned code %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
			}
			if err.Error() != want {
				t.Errorf("slots error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("slots returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 0 {
				t.Errorf("slots sent %d request(s), want 0", n)
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("slots attempted %d refused request(s), want 0", n)
			}
		})
	}
}

// TestSlotsProjectsID checks that each projected slot carries id and service,
// and that a missing or non-string id part is an unreadable answer.
func TestSlotsProjectsID(t *testing.T) {
	t.Run("projected", func(t *testing.T) {
		fc := newToolClient(t)
		on(t, fc, "digital-registry-slots", 200, taratest.Testdata(t, "digital-registry-slots.json"))
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		op.Now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
		got, err := callTool(t, op, "slots", `{"service":"AOF001"}`)
		if err != nil {
			t.Fatalf("slots returned an error (code %q)", tara.CodeOf(err))
		}
		requireMatchesExpectedFile(t, "slots", got, "expected/slots.json")
		result, ok := got.(map[string]any)
		if !ok {
			t.Fatalf("slots returned a result that is not an object")
		}
		items, ok := result["items"].([]any)
		if !ok || len(items) != 3 {
			t.Fatalf("slots returned %d item(s), want 3", len(items))
		}
		wantIDs := []string{
			"1.3.6.1.4.1.28284.1.956.2.19_AB100001",
			"1.3.6.1.4.1.28284.1.956.2.19_AB100002",
			"1.3.6.1.4.1.28284.1.956.2.19_AB100003",
		}
		for i, wantID := range wantIDs {
			item, ok := items[i].(map[string]any)
			if !ok {
				t.Fatalf("slot %d is not an object", i)
			}
			if got, _ := item["id"].(string); got != wantID {
				t.Errorf("slot %d id does not match the portal id", i)
			}
			if got, _ := item["service"].(string); got != "AOF001" {
				t.Errorf("slot %d service = %q, want %q", i, got, "AOF001")
			}
		}
	})

	const metadata = `,"pageable":{"hasNext":false,"pageNumber":1,"pageSize":100,` +
		`"totalSize":1},"resultType":"ORIGINAL_QUERY"`
	cases := []struct {
		name string
		id   string
	}{
		{name: "missing id", id: ""},
		{name: "id not object", id: `"1.2.3"`},
		{name: "missing root", id: `{"extension":"AB1"}`},
		{name: "missing extension", id: `{"root":"1.2.3"}`},
		{name: "null root", id: `{"root":null,"extension":"AB1"}`},
		{name: "null extension", id: `{"root":"1.2.3","extension":null}`},
		{name: "number root", id: `{"root":1,"extension":"AB1"}`},
		{name: "bool extension", id: `{"root":"1.2.3","extension":true}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			body := slotsAnswerWith(`[`+slotItemBodyWithID(tc.id, `,"isBookable":true`)+`]`, metadata)
			on(t, fc, "digital-registry-slots", 200, body)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			op.Now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
			got, err := callTool(t, op, "slots", `{"service":"AOF001"}`)
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("slots returned code %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unreadable answer"; err.Error() != want {
				t.Errorf("slots error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("slots returned a result together with an error")
			}
		})
	}
}

// TestSlotsEmpty checks the empty slot search fixture.
func TestSlotsEmpty(t *testing.T) {
	fc := newToolClient(t)
	on(t, fc, "digital-registry-slots", 200, taratest.Testdata(t, "digital-registry-slots.empty.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	op.Now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	got, err := callTool(t, op, "slots", `{"service":"AOF001"}`)
	if err != nil {
		t.Fatalf("slots returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "slots", got,
		`{"items":[],"total":0,"page":1,"has_next":false,"result_type":"WITH_PAID"}`)
}

// TestSlotsRejects checks every argument rule of the slots tool: a refused
// argument is answered bad_request with our message and nothing is sent.
func TestSlotsRejects(t *testing.T) {
	manyCounties := make([]string, 21)
	for i := range manyCounties {
		manyCounties[i] = `"1"`
	}
	manyWeekdays := make([]string, 8)
	for i := range manyWeekdays {
		manyWeekdays[i] = `"MONDAY"`
	}
	cases := []struct {
		name string
		args string
		want string
	}{
		{
			name: "service must be a code",
			args: `{"service":"aof001"}`,
			want: "bad_request: service must be 3 to 12 capital letters or digits",
		},
		{
			name: "from in the past",
			args: `{"service":"AOF001","from":"2026-12-13"}`,
			want: "bad_request: from must not be before today",
		},
		{
			name: "from is not a date",
			args: `{"service":"AOF001","from":"14.12.2026"}`,
			want: "bad_request: from must be a date in YYYY-MM-DD form",
		},
		{
			name: "to before from",
			args: `{"service":"AOF001","from":"2026-12-20","to":"2026-12-19"}`,
			want: "bad_request: to must not be before from",
		},
		{
			name: "window over twelve months",
			args: `{"service":"AOF001","from":"2026-12-14","to":"2027-12-15"}`,
			want: "bad_request: the window must be at most 12 months",
		},
		{
			name: "bad county",
			args: `{"service":"AOF001","counties":["abc"]}`,
			want: "bad_request: counties must be up to 20 codes of 1 to 4 digits",
		},
		{
			name: "twenty-one counties",
			args: `{"service":"AOF001","counties":[` + strings.Join(manyCounties, ",") + `]}`,
			want: "bad_request: counties must be up to 20 codes of 1 to 4 digits",
		},
		{
			name: "bad provider",
			args: `{"service":"AOF001","providers":["1234567"]}`,
			want: "bad_request: providers must be up to 20 codes of 8 digits",
		},
		{
			name: "unknown time of day",
			args: `{"service":"AOF001","time_of_day":"night"}`,
			want: "bad_request: time_of_day must be any, morning, afternoon or evening",
		},
		{
			name: "bad weekday",
			args: `{"service":"AOF001","weekdays":["FUNDAY"]}`,
			want: "bad_request: weekdays must be up to 7 of MONDAY to SUNDAY",
		},
		{
			name: "eight weekdays",
			args: `{"service":"AOF001","weekdays":[` + strings.Join(manyWeekdays, ",") + `]}`,
			want: "bad_request: weekdays must be up to 7 of MONDAY to SUNDAY",
		},
		{
			name: "page zero",
			args: `{"service":"AOF001","page":0}`,
			want: "bad_request: page must be at least 1",
		},
		{
			name: "unknown key",
			args: `{"service":"AOF001","zz_unknown":1}`,
			want: "bad_request: invalid arguments",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			op.Now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
			got, err := callTool(t, op, "slots", tc.args)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("slots returned code %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
			}
			if err.Error() != tc.want {
				t.Errorf("slots error text = %q, want %q", err.Error(), tc.want)
			}
			if got != nil {
				t.Errorf("slots returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 0 {
				t.Errorf("slots sent %d request(s), want 0", n)
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("slots attempted %d refused request(s), want 0", n)
			}
		})
	}
}

// TestSlotsPortal400 checks that a 400 of the slot search is the agent's
// mistake: bad_request with our text, without the portal body.
func TestSlotsPortal400(t *testing.T) {
	fc := newToolClient(t)
	on(t, fc, "digital-registry-slots", 400, testMarker)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	op.Now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	got, err := callTool(t, op, "slots", `{"service":"AOF001"}`)
	if tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("slots returned code %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
	}
	if want := "bad_request: the portal refused this search"; err.Error() != want {
		t.Errorf("slots error text = %q, want %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), testMarker) {
		t.Errorf("the slots error repeats the portal body")
	}
	if got != nil {
		t.Errorf("slots returned a result together with an error")
	}
}

// TestSlotsPortal500 checks that a 500 of the slot search is upstream_failure
// and repeats no body.
func TestSlotsPortal500(t *testing.T) {
	fc := newToolClient(t)
	on(t, fc, "digital-registry-slots", 500, testMarker)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	op.Now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	got, err := callTool(t, op, "slots", `{"service":"AOF001"}`)
	if tara.CodeOf(err) != tara.CodeUpstream {
		t.Fatalf("slots returned code %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
	}
	if want := "upstream_failure: unexpected status 500"; err.Error() != want {
		t.Errorf("slots error text = %q, want %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), testMarker) {
		t.Errorf("the slots error repeats the portal body")
	}
	if got != nil {
		t.Errorf("slots returned a result together with an error")
	}
}

// TestBookingEndpoints checks that the slot search and the two booking requests
// and the cancellation are the only POST endpoints, that each belongs to its own
// tool alone and that nothing can change an appointment.
func TestBookingEndpoints(t *testing.T) {
	var posts []string
	for _, ep := range newTestService().Endpoints() {
		if strings.Contains(ep.Path, "change") {
			t.Errorf("endpoint %q changes an appointment", ep.Name)
		}
		if strings.Contains(ep.Path, "cancel") &&
			(ep.AgentWriteTool != "cancel_appointment" || !ep.StateChanging || ep.AgentReadable) {
			t.Errorf("endpoint %q cancels and does not belong to its tool alone", ep.Name)
		}
		if strings.Contains(ep.Path, "create") && (ep.AgentWriteTool != "book" || !ep.StateChanging || ep.AgentReadable) {
			t.Errorf("endpoint %q books and does not belong to the book tool alone", ep.Name)
		}
		if ep.Method == "POST" {
			posts = append(posts, ep.Name)
		}
	}
	if got := strings.Join(posts, " "); got != "digital-registry-slots dr-create-held dr-create dr-cancel" {
		t.Errorf("POST endpoints = %s", got)
	}

	want := map[string]bool{
		"digital-registry-services":     true,
		"digital-registry-providers":    true,
		"digital-registry-slots":        true,
		"digital-registry-appointments": true,
	}
	for _, ep := range newTestService().Endpoints() {
		if !want[ep.Name] {
			continue
		}
		delete(want, ep.Name)
		if !ep.AgentReadable {
			t.Errorf("endpoint %q is not agent-readable", ep.Name)
		}
		if ep.StateChanging {
			t.Errorf("endpoint %q is state-changing", ep.Name)
		}
	}
	if len(want) != 0 {
		t.Errorf("%d digital-registry endpoint(s) are not declared", len(want))
	}
}

// servicesSchemaHasOffset fails the test when the input schema of a tool does
// not declare the optional offset argument of contracts section 7.
func schemaHasProperty(t *testing.T, tool, property string) {
	t.Helper()
	var schema map[string]any
	if err := json.Unmarshal(taratest.ToolNamed(t, newTestService(), tool).InputSchema, &schema); err != nil {
		t.Fatalf("the input schema of %s is not JSON", tool)
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("the input schema of %s has no properties object", tool)
	}
	if _, present := properties[property]; !present {
		t.Errorf("the input schema of %s has no %q property", tool, property)
	}
}

// TestServicesPaging checks that the services tool accepts the offset of
// contracts section 7 and that the next_offset it returns reads the next page.
func TestServicesPaging(t *testing.T) {
	schemaHasProperty(t, "services", "offset")

	long := strings.Repeat("x", 40000)
	first := `{"code":"AAA001","name":"` + long + `"}`
	second := `{"code":"BBB002","name":"` + long + `"}`
	body := `{"result":{"services":[` + first + `,` + second + `]}}`

	fc := newToolClient(t)
	on(t, fc, "digital-registry-services", 200, body)
	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())

	got, err := callTool(t, op, "services", "")
	if err != nil {
		t.Fatalf("services returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "the first page of services", got,
		`{"items":[{"code":"AAA001","name":"`+long+`"}],"total":2,"offset":0,`+
			`"complete":false,"next_offset":1}`)

	rest, err := callTool(t, op, "services", `{"offset":1}`)
	if err != nil {
		t.Fatalf("services returned an error (code %q) for offset 1", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "the second page of services", rest,
		`{"items":[{"code":"BBB002","name":"`+long+`"}],"total":2,"offset":1,"complete":true}`)

	got, err = callTool(t, op, "services", `{"offset":-1}`)
	if tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("services returned code %q for offset -1, want %q",
			tara.CodeOf(err), tara.CodeBadRequest)
	}
	if want := "bad_request: offset out of range"; err.Error() != want {
		t.Errorf("services error text = %q, want %q", err.Error(), want)
	}
	if got != nil {
		t.Errorf("services returned a result together with an error")
	}
}

// TestProvidersPaging checks that the providers tool accepts the offset of
// contracts section 7 and that the next_offset it returns reads the next page.
func TestProvidersPaging(t *testing.T) {
	schemaHasProperty(t, "providers", "offset")

	long := strings.Repeat("y", 40000)
	rawFirst := `{"provider":{"regCode":"90000001","names":{"et":"` + long + `"}},` +
		`"county":{"ehak":"37","names":{"et":"Harju maakond"}},` +
		`"service":{"code":"AOF001","referralRequired":false}}`
	rawSecond := `{"provider":{"regCode":"10000002","names":{"et":"` + long + `"}},` +
		`"county":{"ehak":"79","names":{"et":"Tartu maakond"}},` +
		`"service":{"code":"AOF001","referralRequired":false}}`
	first := `{"provider":{"reg_code":"90000001","name":"` + long + `"},` +
		`"county":{"code":"37","name":"Harju maakond"},"referral_required":false}`
	second := `{"provider":{"reg_code":"10000002","name":"` + long + `"},` +
		`"county":{"code":"79","name":"Tartu maakond"},"referral_required":false}`
	body := `{"result":[` + rawFirst + `,` + rawSecond + `]}`

	fc := newToolClient(t)
	on(t, fc, "digital-registry-providers", 200, body)
	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())

	got, err := callTool(t, op, "providers", `{"service":"AOF001"}`)
	if err != nil {
		t.Fatalf("providers returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "the first page of providers", got,
		`{"items":[`+first+`],"total":2,"offset":0,"complete":false,"next_offset":1}`)

	rest, err := callTool(t, op, "providers", `{"service":"AOF001","offset":1}`)
	if err != nil {
		t.Fatalf("providers returned an error (code %q) for offset 1", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "the second page of providers", rest,
		`{"items":[`+second+`],"total":2,"offset":1,"complete":true}`)
}

// TestProvidersRequiresReferralFlag checks that a missing or malformed
// referralRequired is an unreadable answer and not "no referral required".
func TestProvidersRequiresReferralFlag(t *testing.T) {
	base := `{"provider":{"regCode":"90000001","names":{"et":"Clinic"}},` +
		`"county":{"ehak":"37","names":{"et":"Harju"}},"service":{"code":"AOF001"%s}}`
	cases := []struct {
		name string
		flag string
	}{
		{name: "missing", flag: ""},
		{name: "null", flag: `,"referralRequired":null`},
		{name: "string", flag: `,"referralRequired":"false"`},
		{name: "number", flag: `,"referralRequired":0`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			body := `{"result":[` + strings.Replace(base, "%s", tc.flag, 1) + `]}`
			on(t, fc, "digital-registry-providers", 200, body)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "providers", `{"service":"AOF001"}`)
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("providers returned code %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unreadable answer"; err.Error() != want {
				t.Errorf("providers error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("providers returned a result together with an error")
			}
		})
	}
}

// TestServicesNegativeOffset checks that a negative offset of the services
// tool is refused before the portal is called, whatever the portal would have
// answered.
func TestServicesNegativeOffset(t *testing.T) {
	fc := newToolClient(t)
	on(t, fc, "digital-registry-services", 500, testMarker)
	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())

	got, err := callTool(t, op, "services", `{"offset":-1}`)
	if tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("services returned code %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
	}
	if want := "bad_request: offset out of range"; err.Error() != want {
		t.Errorf("services error text = %q, want %q", err.Error(), want)
	}
	if got != nil {
		t.Errorf("services returned a result together with an error")
	}
	if n := len(fc.Requests()); n != 0 {
		t.Errorf("services sent %d request(s), want 0", n)
	}
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("services attempted %d refused request(s), want 0", n)
	}
}

// TestProvidersNegativeOffset checks that a negative offset of the providers
// tool is refused before the portal is called, whatever the portal would have
// answered.
func TestProvidersNegativeOffset(t *testing.T) {
	fc := newToolClient(t)
	on(t, fc, "digital-registry-providers", 500, testMarker)
	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())

	got, err := callTool(t, op, "providers", `{"service":"AOF001","offset":-1}`)
	if tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("providers returned code %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
	}
	if want := "bad_request: offset out of range"; err.Error() != want {
		t.Errorf("providers error text = %q, want %q", err.Error(), want)
	}
	if got != nil {
		t.Errorf("providers returned a result together with an error")
	}
	if n := len(fc.Requests()); n != 0 {
		t.Errorf("providers sent %d request(s), want 0", n)
	}
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("providers attempted %d refused request(s), want 0", n)
	}
}

// slotItemBody builds one slot result whose isBookable flag is flag, which is
// the empty string when the flag is missing.
func slotItemBody(flag string) string {
	return slotItemBodyWithID(`{"root":"1.2.3","extension":"AB1"}`, flag)
}

// slotItemBodyWithID builds one slot result around the given JSON id value;
// an empty id leaves the id key out.
func slotItemBodyWithID(id string, flag string) string {
	idPart := ""
	if id != "" {
		idPart = `"id":` + id + `,`
	}
	return `{` + idPart + `"service":{"code":"AOF001","displayName":"silmaarsti vastuvõtt"},` +
		`"effectiveTime":"2026-12-15T08:30:00",` +
		`"practitioner":{"givenName":"MARI","familyName":"MAASIKAS"},` +
		`"organization":{"regCode":"90000001","name":"Näidishaigla SA"},` +
		`"payor":{"code":"ORG","cost":null},` +
		`"location":{"displayName":"Tallinn"}` + flag + `}`
}

// slotsAnswerWith builds a slot answer around the given result and metadata.
func slotsAnswerWith(result string, extra string) string {
	return `{"result":` + result + extra + `}`
}

// TestSlotsRequiresBookableFlag checks that a missing or malformed isBookable
// is an unreadable answer.
func TestSlotsRequiresBookableFlag(t *testing.T) {
	const metadata = `,"pageable":{"hasNext":false,"pageNumber":1,"pageSize":100,` +
		`"totalSize":1},"resultType":"ORIGINAL_QUERY"`
	cases := []struct {
		name string
		flag string
	}{
		{name: "missing", flag: ""},
		{name: "null", flag: `,"isBookable":null`},
		{name: "string", flag: `,"isBookable":"true"`},
		{name: "number", flag: `,"isBookable":1`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			body := slotsAnswerWith(`[`+slotItemBody(tc.flag)+`]`, metadata)
			on(t, fc, "digital-registry-slots", 200, body)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			op.Now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
			got, err := callTool(t, op, "slots", `{"service":"AOF001"}`)
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("slots returned code %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unreadable answer"; err.Error() != want {
				t.Errorf("slots error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("slots returned a result together with an error")
			}
		})
	}
}

// TestSlotsRequiresPagination checks that a slot answer without valid
// pageable metadata or resultType is an unreadable answer, even when it holds
// populated items.
func TestSlotsRequiresPagination(t *testing.T) {
	item := slotItemBody(`,"isBookable":true`)
	full := `{"hasNext":false,"pageNumber":1,"pageSize":100,"totalSize":1}`
	cases := []struct {
		name  string
		extra string
	}{
		{name: "missing pageable", extra: `,"resultType":"ORIGINAL_QUERY"`},
		{name: "null pageable", extra: `,"pageable":null,"resultType":"ORIGINAL_QUERY"`},
		{
			name: "missing hasNext",
			extra: `,"pageable":{"pageNumber":1,"pageSize":100,"totalSize":1},` +
				`"resultType":"ORIGINAL_QUERY"`,
		},
		{
			name: "null hasNext",
			extra: `,"pageable":{"hasNext":null,"pageNumber":1,"pageSize":100,` +
				`"totalSize":1},"resultType":"ORIGINAL_QUERY"`,
		},
		{
			name: "missing pageNumber",
			extra: `,"pageable":{"hasNext":false,"pageSize":100,"totalSize":1},` +
				`"resultType":"ORIGINAL_QUERY"`,
		},
		{
			name: "null pageNumber",
			extra: `,"pageable":{"hasNext":false,"pageNumber":null,"pageSize":100,` +
				`"totalSize":1},"resultType":"ORIGINAL_QUERY"`,
		},
		{
			name: "missing totalSize",
			extra: `,"pageable":{"hasNext":false,"pageNumber":1,"pageSize":100},` +
				`"resultType":"ORIGINAL_QUERY"`,
		},
		{
			name: "null totalSize",
			extra: `,"pageable":{"hasNext":false,"pageNumber":1,"pageSize":100,` +
				`"totalSize":null},"resultType":"ORIGINAL_QUERY"`,
		},
		{name: "missing resultType", extra: `,"pageable":` + full},
		{name: "null resultType", extra: `,"pageable":` + full + `,"resultType":null`},
		{name: "empty resultType", extra: `,"pageable":` + full + `,"resultType":""`},
		{
			name: "page zero",
			extra: `,"pageable":{"hasNext":false,"pageNumber":0,"pageSize":100,` +
				`"totalSize":1},"resultType":"ORIGINAL_QUERY"`,
		},
		{
			name: "negative page",
			extra: `,"pageable":{"hasNext":false,"pageNumber":-1,"pageSize":100,` +
				`"totalSize":1},"resultType":"ORIGINAL_QUERY"`,
		},
		{
			name: "negative total",
			extra: `,"pageable":{"hasNext":false,"pageNumber":1,"pageSize":100,` +
				`"totalSize":-1},"resultType":"ORIGINAL_QUERY"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			on(t, fc, "digital-registry-slots", 200, slotsAnswerWith(`[`+item+`]`, tc.extra))
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			op.Now = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
			got, err := callTool(t, op, "slots", `{"service":"AOF001"}`)
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("slots returned code %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unreadable answer"; err.Error() != want {
				t.Errorf("slots error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("slots returned a result together with an error")
			}
		})
	}
}

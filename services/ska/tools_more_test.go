package ska

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

func toolJSONMap(t *testing.T, what string, got any) map[string]any {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want JSON", what)
	}
	value, ok := taratest.DecodeJSON(t, taratest.JSONText(t, got)).(map[string]any)
	if !ok {
		t.Fatalf("%s is not a JSON object", what)
	}
	return value
}

func toolStringList(t *testing.T, what string, value any) []string {
	t.Helper()
	list, ok := value.([]any)
	if !ok {
		t.Fatalf("%s is not an array", what)
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		text, ok := item.(string)
		if !ok {
			t.Fatalf("%s contains a non-string", what)
		}
		out = append(out, text)
	}
	return out
}

func requireNoText(t *testing.T, what, text string, forbidden ...string) {
	t.Helper()
	for _, marker := range forbidden {
		if strings.Contains(text, marker) {
			t.Errorf("%s carries forbidden text", what)
		}
	}
}

func TestLeaveDaysAgainstFakePortal(t *testing.T) {
	f, c, _, svc := newDataToolSession(t)

	got, subject, err, ran := skaRunTool(t, c, svc, "leave_days", `{}`)
	if err != nil {
		t.Fatalf("leave_days returned an error with code %q", tara.CodeOf(err))
	}
	if !ran || subject.ID != testSubjectCode {
		t.Fatal("leave_days did not run for the verified subject")
	}
	taratest.RequireJSON(t, "leave_days", got, `{
		"allowance_planning": {
			"customer_planning_allowed": true,
			"allowance_plans": [{
				"type": "CHILD_LEAVE",
				"child": {"id": "50001010002", "name": "JURI MAASIKAS"},
				"unused_days": 120,
				"last_plannable_date": "2026-12-31",
				"monthly_amount": 1000.5,
				"monthly_rate": 1.5,
				"period": {"start_on": "2026-01-01", "end_on": "2026-12-31"}
			}]
		},
		"paternity_leave": {
			"births": [{
				"id": 9001,
				"allowance_type": "PATERNITY_LEAVE",
				"date_of_birth": "2026-02-01",
				"planned_days": 10,
				"unplanned_days": 20,
				"planning_allowed": true
			}]
		},
		"failed_sections": []
	}`)
	text := taratest.JSONText(t, got)
	requireNoAccountOrMarker(t, "leave_days", text)
	requireNoText(t, "leave_days", text,
		"Dropped", "SUBJECTSECRET", "iBAN", "hRef", "123456789",
		"/relative/document", "TOPSECRET")
	requireDataRequest(t, f, fakeSKAAllowancePlanningPath, nil)
	requireDataRequest(t, f, fakeSKAPaternityLeavePath, nil)
}

func TestLeaveDaysFailedSection(t *testing.T) {
	cases := []struct {
		name    string
		path    string
		failed  string
		present string
		absent  string
	}{
		{
			name: "allowance planning fails", path: fakeSKAAllowancePlanningPath,
			failed: "allowance_planning", present: "paternity_leave", absent: "allowance_planning",
		},
		{
			name: "paternity leave fails", path: fakeSKAPaternityLeavePath,
			failed: "paternity_leave", present: "allowance_planning", absent: "paternity_leave",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, c, _, svc := newDataToolSession(t)
			f.SetPathResponse(t, tc.path, http.StatusBadGateway, testMarker)
			got, _, err, ran := skaRunTool(t, c, svc, "leave_days", `{}`)
			if err != nil {
				t.Fatalf("leave_days hid the working section with code %q", tara.CodeOf(err))
			}
			if !ran {
				t.Fatal("leave_days never ran its handler")
			}
			result := toolJSONMap(t, "leave_days", got)
			failed := toolStringList(t, "failed_sections", result["failed_sections"])
			if !reflect.DeepEqual(failed, []string{tc.failed}) {
				t.Errorf("failed_sections = %v, want [%s]", failed, tc.failed)
			}
			if _, ok := result[tc.present]; !ok {
				t.Errorf("leave_days dropped the working section %s", tc.present)
			}
			if _, ok := result[tc.absent]; ok {
				t.Errorf("leave_days kept the failed section %s", tc.absent)
			}
			requireNoAccountOrMarker(t, "leave_days partial", taratest.JSONText(t, got))
		})
	}
}

func TestPensionAgainstFakePortal(t *testing.T) {
	f, c, _, svc := newDataToolSession(t)

	got, subject, err, ran := skaRunTool(t, c, svc, "pension", `{}`)
	if err != nil {
		t.Fatalf("pension returned an error with code %q", tara.CodeOf(err))
	}
	if !ran || subject.ID != testSubjectCode {
		t.Fatal("pension did not run for the verified subject")
	}
	result := toolJSONMap(t, "pension", got)
	taratest.RequireJSON(t, "pension seniority", result["seniority"],
		`{"years":20,"months":3,"days":12}`)
	taratest.RequireJSON(t, "pension data", result["pension_data"],
		`{"pension_date":"2027-01-01","pension_granted":false}`)
	taratest.RequireJSON(t, "pension funded", result["funded_pension"],
		`{"visible":true,"payments_total":2}`)
	text := taratest.JSONText(t, got)
	requireNoAccountOrMarker(t, "pension", text)
	requireNoText(t, "pension", text,
		"FP-1", "FP-2", "safe_note", "SAFE HOLDER", "nested", "iban",
		"EE009999999999999999", "SYNTHETICFILEBODY", "SYNTHETICDATA",
		"https://example.invalid", "QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVphYmNkZWZnaGlqa2xtbm9wcXJzdHV2d3h5ejAxMjM0NTY3ODk=",
		"IBANEE001234567890123456", "gb00 test 1234 5678 9012 34",
		"EE00 1234 5678 9012 3456 100 EUR", "iBAN", "hRef", "funded key leak")
	if _, present := result["funded_pension"].(map[string]any)["payments"]; present {
		t.Error("pension returned a funded payments array instead of a total")
	}
	requireDataRequest(t, f, fakeSKASeniorityPath, nil)
	requireDataRequest(t, f, fakeSKAPensionDataPath, nil)
	requireDataRequest(t, f, fakeSKAFundedVisibilityPath, nil)
	requireDataRequest(t, f, fakeSKAFundedPensionPath, nil)
}

func TestApplicationsAgainstFakePortal(t *testing.T) {
	f, c, _, svc := newDataToolSession(t)

	got, subject, err, ran := skaRunTool(t, c, svc, "applications", `{}`)
	if err != nil {
		t.Fatalf("applications returned an error with code %q", tara.CodeOf(err))
	}
	if !ran || subject.ID != testSubjectCode {
		t.Fatal("applications did not run for the verified subject")
	}
	result := toolJSONMap(t, "applications", got)
	failed := toolStringList(t, "failed_sections", result["failed_sections"])
	if len(failed) != 0 {
		t.Errorf("failed_sections = %v, want none", failed)
	}

	disability, ok := result["disability"].(map[string]any)
	if !ok {
		t.Fatal("disability section is not an object")
	}
	if disability["applications_total"] != jsonNumber("1") {
		t.Errorf("disability.applications_total = %v, want 1", disability["applications_total"])
	}
	if _, present := disability["applications"]; present {
		t.Error("disability returned an applications array instead of a total")
	}
	qualifications, ok := disability["qualifications"].(map[string]any)
	if !ok {
		t.Fatal("disability.qualifications is not an object")
	}
	if qualifications["messages_total"] != jsonNumber("3") {
		t.Errorf("qualifications.messages_total = %v, want 3", qualifications["messages_total"])
	}
	if _, present := qualifications["messages"]; present {
		t.Error("qualifications returned a messages array instead of a total")
	}
	if _, present := qualifications["Dropped"]; present {
		t.Error("qualifications kept an unlisted field")
	}
	qualList, ok := qualifications["qualifications"].([]any)
	if !ok || len(qualList) != 1 {
		t.Fatalf("qualifications.qualifications has %d item(s), want 1", len(qualList))
	}
	qual, ok := qualList[0].(map[string]any)
	if !ok {
		t.Fatal("qualification is not an object")
	}
	expectedQual := map[string]any{
		"application_code":          "DIS-1",
		"application_system_source": "SKA",
		"valid_until":               "2027-01-01",
		"messages_total":            jsonNumber("1"),
	}
	if !reflect.DeepEqual(qual, expectedQual) {
		t.Errorf("qualification does not match the expected allowlisted fields")
	}

	pension, ok := result["pension"].(map[string]any)
	if !ok {
		t.Fatal("pension section is not an object")
	}
	if pension["applications_total"] != jsonNumber("1") {
		t.Errorf("pension.applications_total = %v, want 1", pension["applications_total"])
	}
	if _, present := pension["applications"]; present {
		t.Error("pension returned an applications array instead of a total")
	}

	maintenance, ok := result["maintenance_allowance"].(map[string]any)
	if !ok {
		t.Fatal("maintenance allowance section is not an object")
	}
	if maintenance["eligible"] != true {
		t.Errorf("maintenance allowance eligible = %v, want true", maintenance["eligible"])
	}
	if maintenance["alimony_reports_total"] != jsonNumber("1") {
		t.Errorf("alimony_reports_total = %v, want 1", maintenance["alimony_reports_total"])
	}
	if _, present := maintenance["alimony_reports"]; present {
		t.Error("maintenance returned an alimony_reports array instead of a total")
	}

	text := taratest.JSONText(t, got)
	requireNoAccountOrMarker(t, "applications", text)
	requireNoText(t, "applications", text,
		"EE009999999999999999", "DA-1", "PA-1", "AR-1", "safe_note", "profile", "userProfile",
		"metadata", "BANKACCOUNT", "PDFFile", "PDFData", "PDFLink",
		"SYNTHETICMESSAGEBODY", "SYNTHETICFILE", "SYNTHETICFILEBODY",
		"SYNTHETICDATA", "https://example.invalid", "TOPSECRET",
		"PDFSHORTFILE", "PDFSHORTDATA", "relative-link-path", "123456789",
		"account key value", "link key value", "grouped account key value",
		"deep account key value", "data:image", "data:text",
		"IBANEE001234567890123456", "gb00 test 1234 5678 9012 34",
		"EE00 1234 5678 9012 3456 100 EUR", "iBAN", "hRef",
		"message key leak", "field key value", "/relative/key-link")
	requireDataRequest(t, f, fakeSKADisabilityAppsPath, nil)
	requireDataRequest(t, f, fakeSKADisabilityQualsPath, nil)
	requireDataRequest(t, f, fakeSKAPensionAppsPath, nil)
	requireDataRequest(t, f, fakeSKAAlimonyReportsPath, nil)
	requireDataRequest(t, f, fakeSKAEligibilityPath, nil)
}

func TestApplicationsPartialSections(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		path    string
		body    string
		failed  string
		present []string
		absent  string
	}{
		{
			name: "disability fails", status: http.StatusInternalServerError,
			path: fakeSKADisabilityAppsPath, body: testMarker,
			failed: "disability", present: []string{"pension", "maintenance_allowance"}, absent: "disability",
		},
		{
			name: "maintenance eligibility fails", status: http.StatusBadGateway,
			path: fakeSKAEligibilityPath, body: testMarker,
			failed: "maintenance_allowance", present: []string{"disability", "pension"}, absent: "maintenance_allowance",
		},
		{
			name: "malformed pension array", status: http.StatusOK,
			path: fakeSKAPensionAppsPath, body: `{"not":"an array"}`,
			failed: "pension", present: []string{"disability", "maintenance_allowance"}, absent: "pension",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, c, _, svc := newDataToolSession(t)
			f.SetPathResponse(t, tc.path, tc.status, tc.body)
			got, _, err, ran := skaRunTool(t, c, svc, "applications", `{}`)
			if err != nil {
				t.Fatalf("applications hid the working sections with code %q", tara.CodeOf(err))
			}
			if !ran {
				t.Fatal("applications never ran its handler")
			}
			result := toolJSONMap(t, "applications", got)
			failed := toolStringList(t, "failed_sections", result["failed_sections"])
			if !reflect.DeepEqual(failed, []string{tc.failed}) {
				t.Errorf("failed_sections = %v, want [%s]", failed, tc.failed)
			}
			for _, key := range tc.present {
				if _, ok := result[key]; !ok {
					t.Errorf("applications dropped the working section %s", key)
				}
			}
			if _, ok := result[tc.absent]; ok {
				t.Errorf("applications kept the failed section %s", tc.absent)
			}
			requireNoAccountOrMarker(t, "applications partial", taratest.JSONText(t, got))
		})
	}
}

func TestApplicationsUnmeasuredItemOmitted(t *testing.T) {
	f, c, _, svc := newDataToolSession(t)
	body := `[{"id":"PA-2","account":{"nested":"` + fakeSKAAccount +
		`"},"IBANEE001234567890123456":"key leak 1",` +
		`"gb00 test 1234 5678 9012 34":"key leak 2",` +
		`"EE00 1234 5678 9012 3456 100 EUR":"key leak 3",` +
		`"iBAN":123456789,"hRef":"/relative/item"}]`
	f.SetPathResponse(t, fakeSKAPensionAppsPath, http.StatusOK, body)
	got, _, err, ran := skaRunTool(t, c, svc, "applications", `{}`)
	if err != nil {
		t.Fatalf("applications returned an error with code %q", tara.CodeOf(err))
	}
	if !ran {
		t.Fatal("applications never ran its handler")
	}
	result := toolJSONMap(t, "applications", got)
	pension, ok := result["pension"].(map[string]any)
	if !ok || pension["applications_total"] != jsonNumber("1") {
		t.Errorf("pension.applications_total did not report the one-element array")
	}
	if failed := toolStringList(t, "failed_sections", result["failed_sections"]); len(failed) != 0 {
		t.Errorf("failed_sections = %v, want none", failed)
	}
	text := taratest.JSONText(t, got)
	requireNoAccountOrMarker(t, "applications one-element array", text)
	requireNoText(t, "applications one-element array", text,
		"PA-2", "key leak", "IBANEE001234567890123456",
		"gb00 test 1234 5678 9012 34", "EE00 1234 5678 9012 3456 100 EUR",
		"iBAN", "hRef", "/relative/item", "123456789")
}

func TestInboxAgainstFakePortal(t *testing.T) {
	f, c, _, svc := newDataToolSession(t)

	got, subject, err, ran := skaRunTool(t, c, svc, "inbox", `{}`)
	if err != nil {
		t.Fatalf("inbox returned an error with code %q", tara.CodeOf(err))
	}
	if !ran || subject.ID != testSubjectCode {
		t.Fatal("inbox did not run for the verified subject")
	}
	result := toolJSONMap(t, "inbox", got)
	items, ok := result["items"].([]any)
	if !ok || len(items) != 3 {
		t.Fatalf("inbox items has %d item(s), want 3", len(items))
	}
	first, ok := items[0].(map[string]any)
	if !ok {
		t.Fatal("first inquiry is not an object")
	}
	expectedFirst := map[string]any{
		"id":          "INQ-1",
		"subject":     "Synthetic inquiry one IBAN****3456 Metadata: received",
		"received_at": "2026-02-01T10:00:00",
		"read":        false,
	}
	if !reflect.DeepEqual(first, expectedFirst) {
		t.Errorf("first inquiry does not match the expected projection")
	}
	second, ok := items[1].(map[string]any)
	if !ok || second["subject"] != "Synthetic inquiry two about ****1234" {
		t.Errorf("inbox subject did not mask the grouped alphanumeric IBAN")
	}
	third, ok := items[2].(map[string]any)
	if !ok || third["subject"] != "Synthetic inquiry three ****3456 100 EUR" {
		t.Errorf("inbox subject did not mask the account while keeping the payment amount")
	}
	if result["total"] != jsonNumber("3") || result["offset"] != jsonNumber("0") ||
		result["complete"] != true || result["unread_count"] != jsonNumber("2") {
		t.Errorf("inbox envelope fields do not match the expected totals")
	}
	if _, present := result["next_offset"]; present {
		t.Error("complete inbox carried next_offset")
	}
	documents, ok := result["documents"].(map[string]any)
	if !ok {
		t.Fatal("inbox documents is not an object")
	}
	if documents["incoming_total"] != jsonNumber("4") || documents["other_total"] != jsonNumber("1") {
		t.Errorf("document totals do not match the expected counts")
	}
	text := taratest.JSONText(t, got)
	requireNoText(t, "inbox", text,
		fakeSKADocLink, fakeSKADocBody, fakeSKADocTitle,
		"SYNTHETICINQUIRYBODY", "https://example.invalid", "EE00 1234", fakeSKAAccount,
		"IBANEE001234567890123456", "gb00 test 1234 5678 9012 34",
		"EE00 1234 5678 9012 3456 100 EUR", "iBAN", "hRef",
		"/secret/path", "data:text", "/relative/inquiry", "123456789")
	requireDataRequest(t, f, fakeSKAInboxPath, url.Values{
		"page": {"0"}, "size": {"25"},
	})
	requireDataRequest(t, f, fakeSKADocumentsIncomingPath, url.Values{
		"page": {"0"}, "size": {"1"},
	})
	requireDataRequest(t, f, fakeSKADocumentsOtherPath, url.Values{
		"page": {"0"}, "size": {"1"},
	})

	got, _, err, _ = skaRunTool(t, c, svc, "inbox", `{"limit":1,"offset":1}`)
	if err != nil {
		t.Fatalf("inbox page returned an error with code %q", tara.CodeOf(err))
	}
	result = toolJSONMap(t, "inbox page", got)
	items, _ = result["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("inbox page has %d item(s), want 1", len(items))
	}
	if result["total"] != jsonNumber("3") || result["offset"] != jsonNumber("1") ||
		result["complete"] != false || result["next_offset"] != jsonNumber("2") {
		t.Errorf("inbox page envelope does not match the expected page")
	}
}

func jsonNumber(s string) any {
	return json.Number(s)
}

func TestInboxBadArgsBeforeRequest(t *testing.T) {
	f, c, _, svc := newDataToolSession(t)
	mark := len(f.Requests())
	cases := []struct {
		name string
		args string
		want string
	}{
		{name: "zero limit", args: `{"limit":0}`, want: "bad_request: invalid arguments"},
		{name: "big limit", args: `{"limit":26}`, want: "bad_request: invalid arguments"},
		{name: "negative offset", args: `{"offset":-1}`, want: "bad_request: offset out of range"},
		{name: "unknown argument", args: `{"zz_unknown":1}`, want: "bad_request: invalid arguments"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err, _ := skaRunTool(t, c, svc, "inbox", tc.args)
			if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest ||
				err.Error() != tc.want {
				t.Errorf("inbox %s did not return %s", tc.name, tc.want)
			}
		})
	}
	if n := len(f.Requests()); n != mark {
		t.Errorf("invalid inbox arguments sent %d request(s), want 0", n-mark)
	}
}

func TestPartialToolsIsolatedTransportFailure(t *testing.T) {
	t.Run("leave_days", func(t *testing.T) {
		fc := namedToolClient(t, "leave_days")
		fc.On("allowance_planning", 200, fakeSKAAllowancePlanningJSON)
		fc.FailTransport("paternity_leave")
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, "leave_days", `{}`)
		if err != nil {
			t.Fatalf("leave_days discarded the working section after a transport failure (code %q)", tara.CodeOf(err))
		}
		result := toolJSONMap(t, "leave_days", got)
		failed := toolStringList(t, "failed_sections", result["failed_sections"])
		if !reflect.DeepEqual(failed, []string{"paternity_leave"}) {
			t.Errorf("failed_sections = %v, want [paternity_leave]", failed)
		}
		if _, ok := result["allowance_planning"]; !ok {
			t.Error("leave_days dropped the working allowance_planning section")
		}
		if _, ok := result["paternity_leave"]; ok {
			t.Error("leave_days kept the failed paternity_leave section")
		}
	})

	t.Run("applications", func(t *testing.T) {
		fc := namedToolClient(t, "applications")
		fc.On("disability_applications", 200, fakeSKADisabilityAppsJSON)
		fc.On("disability_qualifications", 200, fakeSKADisabilityQualsJSON)
		fc.FailTransport("pension_applications")
		fc.On("alimony_reports", 200, fakeSKAAlimonyReportsJSON)
		fc.On("maintenance_eligibility", 200, fakeSKAEligibilityJSON)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, "applications", `{}`)
		if err != nil {
			t.Fatalf("applications discarded the working sections after a transport failure (code %q)", tara.CodeOf(err))
		}
		result := toolJSONMap(t, "applications", got)
		failed := toolStringList(t, "failed_sections", result["failed_sections"])
		if !reflect.DeepEqual(failed, []string{"pension"}) {
			t.Errorf("failed_sections = %v, want [pension]", failed)
		}
		if _, ok := result["disability"]; !ok {
			t.Error("applications dropped the working disability section")
		}
		if _, ok := result["maintenance_allowance"]; !ok {
			t.Error("applications dropped the working maintenance_allowance section")
		}
		if _, ok := result["pension"]; ok {
			t.Error("applications kept the failed pension section")
		}
	})

	t.Run("all sections fail", func(t *testing.T) {
		fc := namedToolClient(t, "leave_days")
		fc.FailTransport("allowance_planning")
		fc.FailTransport("paternity_leave")
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, "leave_days", `{}`)
		if got != nil || err == nil || !errors.Is(err, tara.ErrTransport) {
			t.Errorf("all failed sections did not keep the transport error")
		}
	})
}

func TestMoreToolsHTML200AndNoLeaks(t *testing.T) {
	f, c, _, svc := newDataToolSession(t)
	f.SetDataMode(t, "html")
	cases := []struct {
		name string
		args string
	}{
		{name: "leave_days", args: `{}`},
		{name: "pension", args: `{}`},
		{name: "applications", args: `{}`},
		{name: "inbox", args: `{}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err, ran := skaRunTool(t, c, svc, tc.name, tc.args)
			if err == nil {
				t.Fatalf("%s accepted a 200 HTML answer", tc.name)
			}
			if !ran {
				t.Fatalf("%s never ran its handler", tc.name)
			}
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Errorf("%s error code = %q, want %q", tc.name, tara.CodeOf(err), tara.CodeUpstream)
			}
			if err.Error() != "upstream_failure: unreadable answer" {
				t.Errorf("%s did not give the fixed unreadable answer message", tc.name)
			}
			requireNoAccountOrMarker(t, tc.name+" error", err.Error())
			if got != nil {
				t.Errorf("%s returned a result together with an error", tc.name)
			}
		})
	}
}

func TestNewToolsNeverRequestBodyOrFileEndpoints(t *testing.T) {
	f, c, _, svc := newDataToolSession(t)
	for _, tool := range []string{"leave_days", "pension", "applications", "inbox"} {
		if _, _, err, ran := skaRunTool(t, c, svc, tool, `{}`); err != nil || !ran {
			t.Fatalf("%s did not succeed against the fake (code %q)", tool, tara.CodeOf(err))
		}
	}
	forbidden := []string{
		"/documents/incoming/", "/documents/other/", "/document/file",
		"/files", "/attachment", "/zippedfiles", "/combined-offering",
		"/pakkumus", "/alimony-reports/debtors", "/inbox/",
	}
	for _, rec := range f.Requests() {
		if rec.Origin != f.origin {
			continue
		}
		if rec.Method != http.MethodGet {
			t.Errorf("a portal request used %s, want GET only", rec.Method)
		}
		for _, part := range forbidden {
			if strings.Contains(rec.Path, part) {
				t.Errorf("a tool requested a forbidden body or file route")
			}
		}
	}
	for _, ep := range svc.Endpoints() {
		if ep.Method != http.MethodGet {
			t.Errorf("endpoint %s declares method %s, want GET", ep.Name, ep.Method)
		}
		for _, part := range forbidden {
			if strings.Contains(ep.Path, part) {
				t.Errorf("endpoint %s declares a forbidden body or file route", ep.Name)
			}
		}
	}
}

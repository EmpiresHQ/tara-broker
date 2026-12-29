package rahvastikuregister

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// The invented fixture bodies for the four additional tools. They contain no
// real personal data and no live traffic.
const completeApplicationJSON = `{"applicationId":1,"applicationNr":"APP-1","applicationType":"A01","applicationStatus":"6","applicationInfo":"","applicant":{"code":"48001010001","firstName":"MARI","lastName":"MAASIKAS","valid":true},"submitDate":"2026-01-02","lastUpdate":"2026-01-03","comments":[],"currentUserApplication":true,"deletable":false}`

const syntheticApplicationsBody = `{
	"applications": [
		{
			"applicationId": 101,
			"applicationNr": "APP-000101",
			"applicationType": "A01",
			"applicationStatus": "6",
			"applicationSubtype": "RESIDENCE_SUB",
			"applicationInfo": "Synthetic application info",
			"applicant": {"code":"48001010001","firstName":"MARI","lastName":"MAASIKAS","valid":true},
			"applicantContact": {"email":"mari.maasikas@example.invalid","phone":"+37250000000"},
			"submitDate": "2026-01-02",
			"lastUpdate": "2026-01-03",
			"issueDate": null,
			"applicationClosedDate": "2026-01-04",
			"authority": "Synthetic Authority",
			"comments": ["First synthetic comment", "Second synthetic comment"],
			"currentUserApplication": true,
			"deletable": false,
			"standardFormType": "FORM-1",
			"unlisted": "DROP-APPLICATION"
		},
		{
			"applicationId": 102,
			"applicationNr": "APP-000102",
			"applicationType": "A99",
			"applicationStatus": "9",
			"applicationInfo": "",
			"applicant": {"code":"51001010002","firstName":"JUKU","lastName":"MAASIKAS","valid":false},
			"submitDate": "2026-02-02",
			"lastUpdate": "2026-02-03",
			"comments": [],
			"currentUserApplication": false,
			"deletable": true
		}
	],
	"applicationsWaitingForApproval": [
		{
			"applicationId": 201,
			"applicationType": "A01",
			"safe": "WAITING-SAFE",
			"nested": {
				"keep": "WAITING-NESTED-SAFE",
				"accountNumber": "EE001234567890123456",
				"file": "WAITING-FILE-MARKER",
				"link": "https://example.invalid/WAITING-LINK-MARKER",
				"EE001234567890123457": "WAITING-KEY-IBAN-MARKER",
				"https://example.invalid/WAITING-KEY": "WAITING-KEY-LINK-MARKER",
				"data:text/plain;base64,WAITING-KEY": "WAITING-KEY-DATA-MARKER",
				"QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVo=": "WAITING-KEY-BASE64-MARKER"
			},
			"keyed": {
				"KEEP-KEY": "WAITING-KEY-SAFE",
				"http://example.invalid/WAITING-KEY2": "WAITING-KEY-LINK2-MARKER"
			}
		}
	],
	"documentApplications": [
		{
			"id": 301,
			"safe": "DOCUMENT-SAFE",
			"content": "DOCUMENT-CONTENT-MARKER",
			"iban": "EE111234567890123456",
			"url": "https://example.invalid/DOCUMENT-LINK-MARKER",
			"nested": {
				"keep": "DOCUMENT-NESTED-SAFE",
				"safeNote": "DOCUMENT-NOTE-SAFE",
				"account": "EE222234567890123456",
				"content": "DOCUMENT-NESTED-CONTENT-MARKER",
				"link": "https://example.invalid/DOCUMENT-NESTED-LINK-MARKER",
				"EE333334567890123456": "DOCUMENT-KEY-IBAN-MARKER",
				"http://example.invalid/DOCUMENT-KEY": "DOCUMENT-KEY-LINK-MARKER"
			},
			"keyed": {
				"KEEP-DOC-KEY": "DOCUMENT-KEY-SAFE",
				"data:text/plain;base64,DOCUMENT-KEY": "DOCUMENT-KEY-DATA-MARKER"
			}
		}
	],
	"unlistedTop": "DROP-TOP"
}`
const syntheticNoticesBody = `{
	"total": 5,
	"teavitamised": [
		{
			"id": 701,
			"kuupaev": "2026-03-01",
			"nagemiseKuupaev": null,
			"pealkiri": "Synthetic notice one",
			"sisu": "NOTICE-TEXT-ONE",
			"teavitusId": 8001
		},
		{
			"id": "702",
			"kuupaev": "2026-03-02",
			"nagemiseKuupaev": "2026-03-03",
			"pealkiri": "Synthetic notice two",
			"sisu": "NOTICE-TEXT-TWO",
			"teavitusId": "8002"
		}
	]
}`

const syntheticDataTrackerBody = `{
	"usageList": [
		{"logTime":"2026-01-02T12:00:00","receiver":"SYNTHETIC RECEIVER B","action":"View"},
		{"logTime":"2026-01-04T08:00:00","receiver":"SYNTHETIC RECEIVER C","action":"Inspect"},
		{"logTime":"2026-01-01T09:00:00","receiver":null,"action":"Query"},
		{"logTime":"2026-01-03T15:30:00","receiver":"SYNTHETIC RECEIVER A","action":"Check"}
	]
}`

const syntheticRestrictionsBody = `{
	"advertPersonRestrictions": {
		"type": "ADVERT",
		"language": "et",
		"restrictionsWithChanges": true,
		"restrictions": [
			{"code":"48001010001","firstName":"MARI","lastName":"MAASIKAS","startDate":null,"endDate":"2030-01-15T12:00:00.000Z","unlimited":false,"valid":true},
			{"code":"51001010002","firstName":"JUKU","lastName":"MAASIKAS","startDate":"2026-01-01T00:00:00.000Z","endDate":null,"unlimited":true,"valid":true}
		],
		"extra": "DROP-ADVERT"
	},
	"researchPersonRestrictions": {
		"type": "RESEARCH",
		"language": null,
		"restrictionsWithChanges": false,
		"restrictions": [
			{"code":"52001010003","firstName":"KADI","lastName":"MAASIKAS","startDate":1234,"endDate":true,"unlimited":false,"valid":false}
		]
	},
	"currentDate": "2026-03-04T10:20:30.123Z",
	"extraTop": "DROP-CURRENT"
}`

func decodeResultMap(t *testing.T, what string, got any) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("%s result does not marshal", what)
	}
	var out map[string]any
	if err := json.Unmarshal(encoded, &out); err != nil {
		t.Fatalf("%s result is not a JSON object", what)
	}
	return out
}

func requireDataToolError(t *testing.T, what string, got any, err error, wantMessage string, forbidden ...string) {
	t.Helper()
	if got != nil {
		t.Fatalf("%s returned a result together with an error", what)
	}
	if err == nil {
		t.Fatalf("%s returned no error", what)
	}
	if tara.CodeOf(err) != tara.CodeUpstream || err.Error() != wantMessage {
		t.Fatalf("%s err = %q (code %q), want %q", what, err.Error(), tara.CodeOf(err), wantMessage)
	}
	for _, marker := range forbidden {
		if marker != "" && strings.Contains(err.Error(), marker) {
			t.Fatalf("%s error repeated portal body text", what)
		}
	}
}

func TestApplicationsProjectionAndSingleRequest(t *testing.T) {
	svc, fc := newDataTool(t, "applications")
	fc.On("account", 200, taratest.Testdata(t, "account.json"))
	fc.On("applications", 200, syntheticApplicationsBody)

	got, err := callDataTool(t, svc, fc, "applications", `{}`)
	if err != nil {
		t.Fatalf("applications returned error code %q", tara.CodeOf(err))
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("applications result does not marshal")
	}
	text := string(encoded)
	for _, forbidden := range []string{
		"applicantContact", "applicant_contact", "mari.maasikas@example.invalid", "+37250000000",
		"DROP-APPLICATION", "DROP-TOP", "WAITING-FILE-MARKER", "WAITING-LINK-MARKER",
		"DOCUMENT-CONTENT-MARKER", "DOCUMENT-LINK-MARKER", "EE001234567890123456", "EE111234567890123456",
		"EE001234567890123457", "EE222234567890123456", "EE333334567890123456",
		"WAITING-KEY-IBAN-MARKER", "WAITING-KEY-LINK-MARKER", "WAITING-KEY-DATA-MARKER",
		"WAITING-KEY-BASE64-MARKER", "WAITING-KEY-LINK2-MARKER",
		"DOCUMENT-NESTED-CONTENT-MARKER", "DOCUMENT-NESTED-LINK-MARKER",
		"DOCUMENT-KEY-IBAN-MARKER", "DOCUMENT-KEY-LINK-MARKER", "DOCUMENT-KEY-DATA-MARKER",
	} {
		if strings.Contains(text, forbidden) {
			t.Errorf("applications result kept dropped or sensitive marker %q", forbidden)
		}
	}
	out := decodeResultMap(t, "applications", got)
	apps, _ := out["applications"].([]any)
	if len(apps) != 2 {
		t.Fatalf("applications result has %d application(s), want 2", len(apps))
	}
	first, _ := apps[0].(map[string]any)
	if first == nil {
		t.Fatal("first application is not an object")
	}
	if first["application_id"] != float64(101) || first["application_nr"] != "APP-000101" ||
		first["application_type"] != "A01" || first["application_status"] != "in review" ||
		first["application_subtype"] != "RESIDENCE_SUB" || first["application_info"] != "Synthetic application info" ||
		first["submit_date"] != "2026-01-02" || first["last_update"] != "2026-01-03" ||
		first["application_closed_date"] != "2026-01-04" || first["authority"] != "Synthetic Authority" ||
		first["current_user_application"] != true || first["deletable"] != false ||
		first["standard_form_type"] != "FORM-1" {
		t.Fatal("first application lost listed fields or changed values")
	}
	if _, present := first["issue_date"]; present {
		t.Fatal("first application kept a null issue_date")
	}
	comments, _ := first["comments"].([]any)
	if len(comments) != 2 || comments[0] != "First synthetic comment" || comments[1] != "Second synthetic comment" {
		t.Fatal("first application lost its comments")
	}
	applicant, _ := first["applicant"].(map[string]any)
	if applicant == nil || applicant["code"] != testSubjectCode || applicant["first_name"] != "MARI" ||
		applicant["last_name"] != "MAASIKAS" || applicant["valid"] != true {
		t.Fatal("first application lost its applicant projection")
	}
	second, _ := apps[1].(map[string]any)
	if second == nil || second["application_type"] != "A99" || second["application_status"] != "9" ||
		second["application_info"] != "" || second["deletable"] != true {
		t.Fatal("second application did not pass unknown values unchanged")
	}
	secondApplicant, _ := second["applicant"].(map[string]any)
	if secondApplicant == nil || secondApplicant["valid"] != false {
		t.Fatal("second application lost a false applicant valid flag")
	}

	waiting, _ := out["applications_waiting_for_approval"].(map[string]any)
	if waiting == nil || waiting["not_described"] != true {
		t.Fatal("waiting applications are not marked as not described")
	}
	waitingItems, _ := waiting["items"].([]any)
	if len(waitingItems) != 1 {
		t.Fatalf("waiting section has %d item(s), want 1", len(waitingItems))
	}
	waitingItem, _ := waitingItems[0].(map[string]any)
	if waitingItem == nil || waitingItem["safe"] != "WAITING-SAFE" || waitingItem["applicationId"] != float64(201) {
		t.Fatal("waiting section lost the safe item")
	}
	waitingNested, _ := waitingItem["nested"].(map[string]any)
	if waitingNested == nil || waitingNested["keep"] != "WAITING-NESTED-SAFE" ||
		waitingNested["accountNumber"] != maskedAccount {
		t.Fatal("waiting section did not clean its nested item correctly")
	}
	waitingKeyed, _ := waitingItem["keyed"].(map[string]any)
	if waitingKeyed == nil || waitingKeyed["KEEP-KEY"] != "WAITING-KEY-SAFE" {
		t.Fatal("waiting section lost a safe keyed sibling")
	}
	if _, present := waitingNested["file"]; present {
		t.Fatal("waiting section kept a file field")
	}
	if _, present := waitingNested["link"]; present {
		t.Fatal("waiting section kept a link field")
	}

	documents, _ := out["document_applications"].(map[string]any)
	if documents == nil || documents["not_described"] != true {
		t.Fatal("document applications are not marked as not described")
	}
	documentItems, _ := documents["items"].([]any)
	if len(documentItems) != 1 {
		t.Fatalf("document section has %d item(s), want 1", len(documentItems))
	}
	documentItem, _ := documentItems[0].(map[string]any)
	if documentItem == nil || documentItem["safe"] != "DOCUMENT-SAFE" || documentItem["iban"] != maskedAccount {
		t.Fatal("document section did not keep and clean its item")
	}
	if _, present := documentItem["content"]; present {
		t.Fatal("document section kept content")
	}
	if _, present := documentItem["url"]; present {
		t.Fatal("document section kept a url")
	}
	documentNested, _ := documentItem["nested"].(map[string]any)
	if documentNested == nil || documentNested["keep"] != "DOCUMENT-NESTED-SAFE" ||
		documentNested["safeNote"] != "DOCUMENT-NOTE-SAFE" || documentNested["account"] != maskedAccount {
		t.Fatal("document section did not keep and clean its nested item")
	}
	if _, present := documentNested["content"]; present {
		t.Fatal("document section kept nested content")
	}
	if _, present := documentNested["link"]; present {
		t.Fatal("document section kept a nested link")
	}
	documentKeyed, _ := documentItem["keyed"].(map[string]any)
	if documentKeyed == nil || documentKeyed["KEEP-DOC-KEY"] != "DOCUMENT-KEY-SAFE" {
		t.Fatal("document section lost a safe keyed sibling")
	}

	requireEndpoints(t, "applications", fc, "account", "applications")
	if len(fc.Refused()) != 0 {
		t.Fatal("applications made a refused request")
	}
	req := fc.Requests()[1]
	if len(req.Query) != 0 || req.Body != nil || req.Header.Get("Accept") != acceptJSON {
		t.Fatal("applications request carried a query, body or wrong Accept")
	}
}

func TestApplicationsStatusWords(t *testing.T) {
	cases := []struct {
		code string
		want string
	}{
		{"1", "on hold"},
		{"2", "incomplete"},
		{"3", "signing"},
		{"5", "cancelled"},
		{"6", "in review"},
		{"7", "finished"},
		{"8", "returned"},
		{"9", "9"},
	}
	for _, tc := range cases {
		t.Run("status "+tc.code, func(t *testing.T) {
			svc, fc := newDataTool(t, "applications")
			fc.On("account", 200, taratest.Testdata(t, "account.json"))
			row := strings.Replace(completeApplicationJSON,
				`"applicationStatus":"6"`, fmt.Sprintf(`"applicationStatus":%q`, tc.code), 1)
			body := `{"applications":[` + row + `],"applicationsWaitingForApproval":[],"documentApplications":[]}`
			fc.On("applications", 200, body)
			got, err := callDataTool(t, svc, fc, "applications", `{}`)
			if err != nil {
				t.Fatalf("applications returned error code %q", tara.CodeOf(err))
			}
			out := decodeResultMap(t, "applications", got)
			apps, _ := out["applications"].([]any)
			if len(apps) != 1 {
				t.Fatalf("applications result has %d item(s), want 1", len(apps))
			}
			item, _ := apps[0].(map[string]any)
			if item == nil || item["application_status"] != tc.want {
				t.Fatalf("application_status = %v, want %q", item["application_status"], tc.want)
			}
		})
	}
}

func TestApplicationsMalformedShapesFailClearly(t *testing.T) {
	deep := strings.Repeat(`{"a":`, maxCleanDepth+6) + `null` + strings.Repeat(`}`, maxCleanDepth+6)
	withRow := func(row string) string {
		return `{"applications":[` + row + `],"applicationsWaitingForApproval":[],"documentApplications":[]}`
	}
	withSections := func(apps, waiting, docs string) string {
		return `{"applications":` + apps + `,"applicationsWaitingForApproval":` + waiting + `,"documentApplications":` + docs + `}`
	}
	replace := func(old, new string) string {
		if !strings.Contains(completeApplicationJSON, old) {
			t.Fatalf("complete application fixture does not contain %q", old)
		}
		return withRow(strings.Replace(completeApplicationJSON, old, new, 1))
	}
	applicantJSON := `"applicant":{"code":"48001010001","firstName":"MARI","lastName":"MAASIKAS","valid":true},`
	cases := []struct {
		name string
		body string
	}{
		{"top array", `[]`},
		{"unrelated object", `{"foo":"MARKER"}`},
		{"missing applications array", `{"applicationsWaitingForApproval":[],"documentApplications":[]}`},
		{"missing waiting array", `{"applications":[],"documentApplications":[]}`},
		{"missing document array", `{"applications":[],"applicationsWaitingForApproval":[]}`},
		{"null applications array", withSections("null", "[]", "[]")},
		{"null waiting array", withSections("[]", "null", "[]")},
		{"null document array", withSections("[]", "[]", "null")},
		{"applications string", withSections(`"MARKER"`, "[]", "[]")},
		{"application element string", withRow(`"MARKER"`)},
		{"empty application object", withRow(`{}`)},
		{"missing applicationId", replace(`"applicationId":1,`, "")},
		{"applicationId string", replace(`"applicationId":1`, `"applicationId":"MARKER"`)},
		{"missing applicationNr", replace(`"applicationNr":"APP-1",`, "")},
		{"missing applicationType", replace(`"applicationType":"A01",`, "")},
		{"empty applicationType", replace(`"applicationType":"A01"`, `"applicationType":""`)},
		{"missing applicationStatus", replace(`"applicationStatus":"6",`, "")},
		{"empty applicationStatus", replace(`"applicationStatus":"6"`, `"applicationStatus":""`)},
		{"status number", replace(`"applicationStatus":"6"`, `"applicationStatus":6`)},
		{"status object", replace(`"applicationStatus":"6"`, `"applicationStatus":{"marker":"MARKER"}`)},
		{"missing applicationInfo", replace(`"applicationInfo":"",`, "")},
		{"missing applicant", replace(applicantJSON, "")},
		{"applicant string", replace(applicantJSON, `"applicant":"MARKER",`)},
		{"applicant firstName object", replace(`"firstName":"MARI"`, `"firstName":{"marker":"MARKER"}`)},
		{"missing applicant valid", replace(`"valid":true}`, `}`)},
		{"missing submitDate", replace(`"submitDate":"2026-01-02",`, "")},
		{"missing lastUpdate", replace(`"lastUpdate":"2026-01-03",`, "")},
		{"missing comments", replace(`"comments":[],`, "")},
		{"comments string", replace(`"comments":[]`, `"comments":"MARKER"`)},
		{"null comment element", replace(`"comments":[]`, `"comments":[null]`)},
		{"comments element object", replace(`"comments":[]`, `"comments":[{"marker":"MARKER"}]`)},
		{"missing currentUserApplication", replace(`"currentUserApplication":true,`, "")},
		{"currentUserApplication string", replace(`"currentUserApplication":true`, `"currentUserApplication":"yes"`)},
		{"missing deletable", replace(`,"deletable":false`, ``)},
		{"waiting string", withSections("[]", `"MARKER"`, "[]")},
		{"waiting too deep", withSections("[]", `[`+deep+`]`, "[]")},
		{"document string", withSections("[]", "[]", `"MARKER"`)},
		{"document too deep", withSections("[]", "[]", `[`+deep+`]`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, fc := newDataTool(t, "applications")
			fc.On("account", 200, taratest.Testdata(t, "account.json"))
			fc.On("applications", 200, tc.body)
			got, err := callDataTool(t, svc, fc, "applications", `{}`)
			requireDataToolError(t, "applications", got, err,
				"upstream_failure: unreadable applications", "MARKER")
			requireEndpoints(t, "applications malformed", fc, "account", "applications")
		})
	}
}

func TestApplicationsExplicitEmptyListsAreKept(t *testing.T) {
	svc, fc := newDataTool(t, "applications")
	fc.On("account", 200, taratest.Testdata(t, "account.json"))
	fc.On("applications", 200, `{"applications":[],"applicationsWaitingForApproval":[],"documentApplications":[]}`)
	got, err := callDataTool(t, svc, fc, "applications", `{}`)
	if err != nil {
		t.Fatalf("empty applications lists returned error code %q", tara.CodeOf(err))
	}
	out := decodeResultMap(t, "applications", got)
	apps, ok := out["applications"].([]any)
	if !ok || len(apps) != 0 {
		t.Fatal("applications is not an explicit empty array")
	}
	for _, key := range []string{"applications_waiting_for_approval", "document_applications"} {
		section, _ := out[key].(map[string]any)
		items, ok := section["items"].([]any)
		if section == nil || section["not_described"] != true || !ok || len(items) != 0 {
			t.Fatalf("%s is not an explicit empty not_described section", key)
		}
	}
}

func TestNoticesPagingAndUnreadFilter(t *testing.T) {
	svc, fc := newDataTool(t, "notices")
	fc.On("account", 200, taratest.Testdata(t, "account.json"))
	fc.On("notices", 200, syntheticNoticesBody)

	got, err := callDataTool(t, svc, fc, "notices", `{"page":2,"page_size":2,"only_unread":true}`)
	if err != nil {
		t.Fatalf("notices returned error code %q", tara.CodeOf(err))
	}
	out := decodeResultMap(t, "notices", got)
	if out["total"] != float64(5) || out["page"] != float64(2) || out["page_size"] != float64(2) ||
		out["has_next"] != true {
		t.Fatal("notices result lost paging metadata")
	}
	items, _ := out["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("notices result has %d item(s), want 2", len(items))
	}
	first, _ := items[0].(map[string]any)
	if first == nil || first["id"] != float64(701) || first["date"] != "2026-03-01" ||
		first["title"] != "Synthetic notice one" || first["text"] != "NOTICE-TEXT-ONE" ||
		first["notice_id"] != float64(8001) {
		t.Fatal("first notice lost measured fields")
	}
	if _, present := first["read_date"]; present {
		t.Fatal("first notice kept a null read_date")
	}
	second, _ := items[1].(map[string]any)
	if second == nil || second["id"] != "702" || second["date"] != "2026-03-02" ||
		second["read_date"] != "2026-03-03" || second["title"] != "Synthetic notice two" ||
		second["text"] != "NOTICE-TEXT-TWO" || second["notice_id"] != "8002" {
		t.Fatal("second notice lost measured fields")
	}
	for _, forbidden := range []string{"kuupaev", "nagemiseKuupaev", "pealkiri", "sisu", "teavitusId", "teavitamised"} {
		if strings.Contains(fmt.Sprint(got), forbidden) {
			t.Errorf("notices result kept a portal field name %q", forbidden)
		}
	}

	requireEndpoints(t, "notices", fc, "account", "notices")
	if len(fc.Refused()) != 0 {
		t.Fatal("notices made a refused request")
	}
	req := fc.Requests()[1]
	if len(req.Query) != 3 {
		t.Fatalf("notices sent %d query parameter(s), want page, pageSize and filter", len(req.Query))
	}
	if req.Query.Get("page") != "2" || req.Query.Get("pageSize") != "2" ||
		req.Query.Get("filter") != "OnNagemata()" {
		t.Fatalf("notices query = %v, want page=2 pageSize=2 filter=OnNagemata()", req.Query)
	}
	if req.Body != nil || req.Header.Get("Accept") != acceptJSON {
		t.Fatal("notices request carried a body or wrong Accept")
	}
}

func TestNoticesDefaultsAndNoMarkRequest(t *testing.T) {
	svc, fc := newDataTool(t, "notices")
	fc.On("account", 200, taratest.Testdata(t, "account.json"))
	fc.On("notices", 200, syntheticNoticesBody)

	got, err := callDataTool(t, svc, fc, "notices", `{}`)
	if err != nil {
		t.Fatalf("notices returned error code %q", tara.CodeOf(err))
	}
	out := decodeResultMap(t, "notices", got)
	if out["page"] != float64(1) || out["page_size"] != float64(20) || out["has_next"] != false {
		t.Fatal("notices defaults are not page 1, size 20, no next page")
	}
	requireEndpoints(t, "notices default", fc, "account", "notices")
	req := fc.Requests()[1]
	if req.Query.Get("page") != "1" || req.Query.Get("pageSize") != "20" {
		t.Fatalf("notices default query = %v, want page=1 pageSize=20", req.Query)
	}
	values, present := req.Query["filter"]
	if !present || len(values) != 1 || values[0] != "" {
		t.Fatalf("notices default filter = %v (present %v), want one empty value", values, present)
	}
	if len(fc.Requests()) != 2 || len(fc.Refused()) != 0 {
		t.Fatal("reading notices made a request other than account and notices")
	}
}

func TestNoticesBadArgumentsMakeNoRequest(t *testing.T) {
	cases := []struct {
		name string
		args string
	}{
		{"page zero", `{"page":0}`},
		{"page negative", `{"page":-1}`},
		{"page fractional", `{"page":1.5}`},
		{"page string", `{"page":"1"}`},
		{"page_size zero", `{"page_size":0}`},
		{"page_size too large", `{"page_size":101}`},
		{"only_unread string", `{"only_unread":"yes"}`},
		{"unknown argument", `{"zz_unknown":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, fc := newDataTool(t, "notices")
			got, err := callDataTool(t, svc, fc, "notices", tc.args)
			if got != nil {
				t.Fatal("bad arguments returned a result")
			}
			if err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("bad arguments err = %v (code %q), want bad_request", err, tara.CodeOf(err))
			}
			if len(fc.Requests()) != 0 || len(fc.Refused()) != 0 {
				t.Fatal("bad arguments sent or attempted a request")
			}
		})
	}
}

func TestNoticesMalformedShapesFailClearly(t *testing.T) {
	validRow := `{"id":1,"kuupaev":"2026-03-01","nagemiseKuupaev":null,"pealkiri":"Synthetic","sisu":"NOTICE-MARKER","teavitusId":9}`
	row := func(element string) string {
		return `{"total":1,"teavitamised":[` + element + `]}`
	}
	cases := []struct {
		name string
		body string
	}{
		{"top array", `[]`},
		{"total string", `{"total":"NOTICE-MARKER","teavitamised":[]}`},
		{"total negative", `{"total":-1,"teavitamised":[]}`},
		{"missing total", `{"teavitamised":[]}`},
		{"teavitamised string", `{"total":1,"teavitamised":"NOTICE-MARKER"}`},
		{"teavitamised null", `{"total":1,"teavitamised":null}`},
		{"missing teavitamised", `{"total":1}`},
		{"element string", row(`"NOTICE-MARKER"`)},
		{"empty notice object", row(`{}`)},
		{"missing id", row(`{"kuupaev":"2026-03-01","nagemiseKuupaev":null,"pealkiri":"T","sisu":"NOTICE-MARKER","teavitusId":1}`)},
		{"missing kuupaev", row(`{"id":1,"nagemiseKuupaev":null,"pealkiri":"T","sisu":"NOTICE-MARKER","teavitusId":1}`)},
		{"missing pealkiri", row(`{"id":1,"kuupaev":"2026-03-01","nagemiseKuupaev":null,"sisu":"NOTICE-MARKER","teavitusId":1}`)},
		{"missing sisu", row(`{"id":1,"kuupaev":"2026-03-01","nagemiseKuupaev":null,"pealkiri":"T","teavitusId":1}`)},
		{"missing teavitusId", row(`{"id":1,"kuupaev":"2026-03-01","nagemiseKuupaev":null,"pealkiri":"T","sisu":"NOTICE-MARKER"}`)},
		{"null title", row(`{"id":1,"kuupaev":"2026-03-01","nagemiseKuupaev":null,"pealkiri":null,"sisu":"NOTICE-MARKER","teavitusId":1}`)},
		{"null text", row(`{"id":1,"kuupaev":"2026-03-01","nagemiseKuupaev":null,"pealkiri":"T","sisu":null,"teavitusId":1}`)},
		{"title object", row(`{"id":1,"kuupaev":"2026-03-01","pealkiri":{"marker":"NOTICE-MARKER"},"sisu":"T","teavitusId":1}`)},
		{"text array", row(`{"id":1,"kuupaev":"2026-03-01","pealkiri":"T","sisu":["NOTICE-MARKER"],"teavitusId":1}`)},
		{"id object", row(`{"id":{"marker":"NOTICE-MARKER"},"kuupaev":"2026-03-01","pealkiri":"T","sisu":"T","teavitusId":1}`)},
		{"malformed row after valid row", `{"total":2,"teavitamised":[` + validRow + `,{"id":2,"kuupaev":"2026-03-02","pealkiri":"T","teavitusId":2}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, fc := newDataTool(t, "notices")
			fc.On("account", 200, taratest.Testdata(t, "account.json"))
			fc.On("notices", 200, tc.body)
			got, err := callDataTool(t, svc, fc, "notices", `{}`)
			requireDataToolError(t, "notices", got, err,
				"upstream_failure: unreadable notices", "NOTICE-MARKER")
			requireEndpoints(t, "notices malformed", fc, "account", "notices")
		})
	}
}

func TestDataUseNewestFirstAndLimit(t *testing.T) {
	t.Run("limit keeps newest and total counts all", func(t *testing.T) {
		svc, fc := newDataTool(t, "data_use")
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On("data_use", 200, syntheticDataTrackerBody)

		got, err := callDataTool(t, svc, fc, "data_use", `{"limit":2}`)
		if err != nil {
			t.Fatalf("data_use returned error code %q", tara.CodeOf(err))
		}
		out := decodeResultMap(t, "data_use", got)
		if out["total"] != float64(4) {
			t.Fatalf("data_use total = %v, want 4", out["total"])
		}
		items, _ := out["items"].([]any)
		if len(items) != 2 {
			t.Fatalf("data_use returned %d item(s), want 2", len(items))
		}
		first, _ := items[0].(map[string]any)
		second, _ := items[1].(map[string]any)
		if first == nil || first["time"] != "2026-01-04T08:00:00" ||
			first["receiver"] != "SYNTHETIC RECEIVER C" || first["action"] != "Inspect" {
			t.Fatal("data_use first item is not the newest")
		}
		if second == nil || second["time"] != "2026-01-03T15:30:00" ||
			second["receiver"] != "SYNTHETIC RECEIVER A" || second["action"] != "Check" {
			t.Fatal("data_use second item is not the next newest")
		}
		requireEndpoints(t, "data_use", fc, "account", "data_use")
		if len(fc.Refused()) != 0 {
			t.Fatal("data_use made a refused request")
		}
		req := fc.Requests()[1]
		if len(req.Query) != 0 || req.Body != nil || req.Header.Get("Accept") != acceptJSON {
			t.Fatal("data_use request carried a query, body or wrong Accept")
		}
	})

	t.Run("receivers may be null and default limit", func(t *testing.T) {
		svc, fc := newDataTool(t, "data_use")
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On("data_use", 200, syntheticDataTrackerBody)

		got, err := callDataTool(t, svc, fc, "data_use", `{}`)
		if err != nil {
			t.Fatalf("data_use returned error code %q", tara.CodeOf(err))
		}
		out := decodeResultMap(t, "data_use", got)
		items, _ := out["items"].([]any)
		if len(items) != 4 {
			t.Fatalf("default data_use returned %d item(s), want 4", len(items))
		}
		last, _ := items[3].(map[string]any)
		if last == nil || last["time"] != "2026-01-01T09:00:00" || last["receiver"] != "" ||
			last["action"] != "Query" {
			t.Fatal("data_use did not keep a null receiver as an empty string")
		}
	})

	t.Run("fractional and zoned times sort chronologically", func(t *testing.T) {
		svc, fc := newDataTool(t, "data_use")
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On("data_use", 200,
			`{"usageList":[`+
				`{"logTime":"2026-01-01T12:00:00Z","receiver":"OLDER","action":"View"},`+
				`{"logTime":"2026-01-01T12:00:00.500Z","receiver":"NEWER","action":"View"},`+
				`{"logTime":"2026-01-01T12:00:00.250","receiver":"MIDDLE","action":"View"}]}`)
		got, err := callDataTool(t, svc, fc, "data_use", `{"limit":1}`)
		if err != nil {
			t.Fatalf("data_use returned error code %q", tara.CodeOf(err))
		}
		out := decodeResultMap(t, "data_use", got)
		items, _ := out["items"].([]any)
		if len(items) != 1 || out["total"] != float64(3) {
			t.Fatalf("data_use returned %d item(s) with total %v, want 1 and 3", len(items), out["total"])
		}
		first, _ := items[0].(map[string]any)
		if first == nil || first["receiver"] != "NEWER" || first["time"] != "2026-01-01T12:00:00.500Z" {
			t.Fatal("data_use did not pick the chronologically newest row and keep its original time string")
		}
	})

	t.Run("default limit is 200", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(`{"usageList":[`)
		for i := 0; i < 205; i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `{"logTime":"2026-01-01T%02d:%02d:00","receiver":"R","action":"A"}`, i/60, i%60)
		}
		b.WriteString(`]}`)
		svc, fc := newDataTool(t, "data_use")
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On("data_use", 200, b.String())
		got, err := callDataTool(t, svc, fc, "data_use", `{}`)
		if err != nil {
			t.Fatalf("data_use returned error code %q", tara.CodeOf(err))
		}
		out := decodeResultMap(t, "data_use", got)
		items, _ := out["items"].([]any)
		if len(items) != 200 || out["total"] != float64(205) {
			t.Fatalf("data_use default returned %d item(s) with total %v, want 200 and 205",
				len(items), out["total"])
		}
	})
}

func TestDataUseBadArgumentsMakeNoRequest(t *testing.T) {
	cases := []struct {
		name string
		args string
	}{
		{"limit zero", `{"limit":0}`},
		{"limit negative", `{"limit":-1}`},
		{"limit too large", `{"limit":1001}`},
		{"limit string", `{"limit":"5"}`},
		{"limit fractional", `{"limit":1.5}`},
		{"unknown argument", `{"zz_unknown":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, fc := newDataTool(t, "data_use")
			got, err := callDataTool(t, svc, fc, "data_use", tc.args)
			if got != nil {
				t.Fatal("bad arguments returned a result")
			}
			if err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("bad arguments err = %v (code %q), want bad_request", err, tara.CodeOf(err))
			}
			if len(fc.Requests()) != 0 || len(fc.Refused()) != 0 {
				t.Fatal("bad arguments sent or attempted a request")
			}
		})
	}
}

func TestDataUseMalformedShapesFailClearly(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"top array", `[]`},
		{"usageList string", `{"usageList":"USE-MARKER"}`},
		{"usageList null", `{"usageList":null}`},
		{"element string", `{"usageList":["USE-MARKER"]}`},
		{"logTime number", `{"usageList":[{"logTime":123,"receiver":"R","action":"A"}]}`},
		{"logTime missing", `{"usageList":[{"receiver":"R","action":"A"}]}`},
		{"logTime invalid text", `{"usageList":[{"logTime":"not-a-time","receiver":"R","action":"A"}]}`},
		{"logTime impossible date", `{"usageList":[{"logTime":"2026-02-30T12:00:00","receiver":"R","action":"A"}]}`},
		{"logTime bad offset", `{"usageList":[{"logTime":"2026-01-01T12:00:00+99:00","receiver":"R","action":"A"}]}`},
		{"action object", `{"usageList":[{"logTime":"2026-01-01T00:00:00","receiver":"R","action":{"marker":"USE-MARKER"}}]}`},
		{"receiver object", `{"usageList":[{"logTime":"2026-01-01T00:00:00","receiver":{"marker":"USE-MARKER"},"action":"A"}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, fc := newDataTool(t, "data_use")
			fc.On("account", 200, taratest.Testdata(t, "account.json"))
			fc.On("data_use", 200, tc.body)
			got, err := callDataTool(t, svc, fc, "data_use", `{}`)
			requireDataToolError(t, "data_use", got, err,
				"upstream_failure: unreadable data use", "USE-MARKER")
			requireEndpoints(t, "data_use malformed", fc, "account", "data_use")
		})
	}
}

func TestDataUseEmptyListIsAnArray(t *testing.T) {
	svc, fc := newDataTool(t, "data_use")
	fc.On("account", 200, taratest.Testdata(t, "account.json"))
	fc.On("data_use", 200, `{"usageList":[]}`)
	got, err := callDataTool(t, svc, fc, "data_use", `{}`)
	if err != nil {
		t.Fatalf("data_use returned error code %q", tara.CodeOf(err))
	}
	encoded, _ := json.Marshal(got)
	if !strings.Contains(string(encoded), `"items":[]`) || !strings.Contains(string(encoded), `"total":0`) {
		t.Fatalf("empty data_use result = %s, want empty items array and total 0", encoded)
	}
}

func TestRestrictionsBranches(t *testing.T) {
	svc, fc := newDataTool(t, "restrictions")
	fc.On("account", 200, taratest.Testdata(t, "account.json"))
	fc.On("restrictions", 200, syntheticRestrictionsBody)

	got, err := callDataTool(t, svc, fc, "restrictions", `{}`)
	if err != nil {
		t.Fatalf("restrictions returned error code %q", tara.CodeOf(err))
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal("restrictions result does not marshal")
	}
	text := string(encoded)
	for _, forbidden := range []string{
		"currentDate", "current_date", "restrictionsWithChanges", "restrictions_with_changes",
		"language", "DROP-ADVERT", "DROP-CURRENT",
	} {
		if strings.Contains(text, forbidden) {
			t.Errorf("restrictions result kept forbidden marker %q", forbidden)
		}
	}
	out := decodeResultMap(t, "restrictions", got)
	if len(out) != 2 {
		t.Fatalf("restrictions result has %d top-level key(s), want both branches only", len(out))
	}
	advert, _ := out["advert_person_restrictions"].(map[string]any)
	research, _ := out["research_person_restrictions"].(map[string]any)
	if advert == nil || research == nil {
		t.Fatal("restrictions result lost one of the branches")
	}
	if advert["type"] != "ADVERT" || research["type"] != "RESEARCH" {
		t.Fatal("restriction branch types are wrong or swapped")
	}
	if len(advert) != 2 || len(research) != 2 {
		t.Fatal("a restriction branch kept fields beyond type and restrictions")
	}
	advertList, _ := advert["restrictions"].([]any)
	if len(advertList) != 2 {
		t.Fatalf("advert branch has %d restriction(s), want 2", len(advertList))
	}
	first, _ := advertList[0].(map[string]any)
	if first == nil || first["code"] != testSubjectCode || first["first_name"] != "MARI" ||
		first["last_name"] != "MAASIKAS" || first["end_date"] != "2030-01-15T12:00:00.000Z" ||
		first["unlimited"] != false || first["valid"] != true {
		t.Fatal("advert branch lost first restriction fields")
	}
	if _, present := first["start_date"]; present {
		t.Fatal("advert branch kept a null start_date")
	}
	second, _ := advertList[1].(map[string]any)
	if second == nil || second["code"] != childOneCode || second["first_name"] != "JUKU" ||
		second["start_date"] != "2026-01-01T00:00:00.000Z" || second["unlimited"] != true {
		t.Fatal("advert branch lost the child restriction")
	}
	if _, present := second["end_date"]; present {
		t.Fatal("advert branch kept a null end_date")
	}
	researchList, _ := research["restrictions"].([]any)
	if len(researchList) != 1 {
		t.Fatalf("research branch has %d restriction(s), want 1", len(researchList))
	}
	only, _ := researchList[0].(map[string]any)
	if only == nil || only["code"] != childTwoCode || only["first_name"] != "KADI" ||
		only["last_name"] != "MAASIKAS" || only["start_date"] != float64(1234) ||
		only["end_date"] != true || only["unlimited"] != false || only["valid"] != false {
		t.Fatal("research branch lost distinct values or changed an unknown date format")
	}

	requireEndpoints(t, "restrictions", fc, "account", "restrictions")
	if len(fc.Refused()) != 0 {
		t.Fatal("restrictions made a refused request")
	}
	req := fc.Requests()[1]
	if len(req.Query) != 0 || req.Body != nil || req.Header.Get("Accept") != acceptJSON {
		t.Fatal("restrictions request carried a query, body or wrong Accept")
	}
}

func TestRestrictionsMalformedShapesFailClearly(t *testing.T) {
	branch := `{"type":"ADVERT","restrictions":[]}`
	research := `{"type":"RESEARCH","restrictions":[]}`
	cases := []struct {
		name string
		body string
	}{
		{"top array", `[]`},
		{"missing advert", `{"researchPersonRestrictions":` + research + `}`},
		{"missing research", `{"advertPersonRestrictions":` + branch + `}`},
		{"advert string", `{"advertPersonRestrictions":"RESTRICT-MARKER","researchPersonRestrictions":` + research + `}`},
		{"advert null", `{"advertPersonRestrictions":null,"researchPersonRestrictions":` + research + `}`},
		{"advert type missing", `{"advertPersonRestrictions":{"restrictions":[]},"researchPersonRestrictions":` + research + `}`},
		{"advert type wrong", `{"advertPersonRestrictions":{"type":"RESEARCH","restrictions":[]},"researchPersonRestrictions":` + research + `}`},
		{"advert restrictions string", `{"advertPersonRestrictions":{"type":"ADVERT","restrictions":"RESTRICT-MARKER"},"researchPersonRestrictions":` + research + `}`},
		{"advert restrictions null", `{"advertPersonRestrictions":{"type":"ADVERT","restrictions":null},"researchPersonRestrictions":` + research + `}`},
		{"element string", `{"advertPersonRestrictions":{"type":"ADVERT","restrictions":["RESTRICT-MARKER"]},"researchPersonRestrictions":` + research + `}`},
		{"empty restriction row", `{"advertPersonRestrictions":{"type":"ADVERT","restrictions":[{}]},"researchPersonRestrictions":` + research + `}`},
		{"null restriction row", `{"advertPersonRestrictions":{"type":"ADVERT","restrictions":[null]},"researchPersonRestrictions":` + research + `}`},
		{"nested firstName object", `{"advertPersonRestrictions":{"type":"ADVERT","restrictions":[{"code":"48001010001","firstName":{"marker":"RESTRICT-MARKER"},"lastName":"MAASIKAS","startDate":null,"endDate":null,"unlimited":false,"valid":true}]},"researchPersonRestrictions":` + research + `}`},
		{"nested unlimited string", `{"advertPersonRestrictions":{"type":"ADVERT","restrictions":[{"code":"48001010001","firstName":"MARI","lastName":"MAASIKAS","startDate":null,"endDate":null,"unlimited":"yes","valid":true}]},"researchPersonRestrictions":` + research + `}`},
		{"research type wrong", `{"advertPersonRestrictions":` + branch + `,"researchPersonRestrictions":{"type":"ADVERT","restrictions":[]}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, fc := newDataTool(t, "restrictions")
			fc.On("account", 200, taratest.Testdata(t, "account.json"))
			fc.On("restrictions", 200, tc.body)
			got, err := callDataTool(t, svc, fc, "restrictions", `{}`)
			requireDataToolError(t, "restrictions", got, err,
				"upstream_failure: unreadable restrictions", "RESTRICT-MARKER")
			requireEndpoints(t, "restrictions malformed", fc, "account", "restrictions")
		})
	}
}

func TestRestrictionsRequiredRowFieldsFailInBothBranches(t *testing.T) {
	validRow := `{"code":"48001010001","firstName":"MARI","lastName":"MAASIKAS","startDate":null,"endDate":null,"unlimited":false,"valid":true}`
	fields := []struct {
		name        string
		missingFrom string
		missingTo   string
		nullFrom    string
		nullTo      string
	}{
		{"code", `"code":"48001010001",`, "", `"code":"48001010001"`, `"code":null`},
		{"firstName", `"firstName":"MARI",`, "", `"firstName":"MARI"`, `"firstName":null`},
		{"lastName", `"lastName":"MAASIKAS",`, "", `"lastName":"MAASIKAS"`, `"lastName":null`},
		{"unlimited", `"unlimited":false,`, "", `"unlimited":false`, `"unlimited":null`},
		{"valid", `,"valid":true`, "", `"valid":true`, `"valid":null`},
	}
	branches := []struct {
		name      string
		typ       string
		other     string
		otherType string
	}{
		{"advert", "ADVERT", "researchPersonRestrictions", "RESEARCH"},
		{"research", "RESEARCH", "advertPersonRestrictions", "ADVERT"},
	}
	for _, branch := range branches {
		for _, field := range fields {
			if !strings.Contains(validRow, field.missingFrom) || !strings.Contains(validRow, field.nullFrom) {
				t.Fatalf("valid row does not contain %q or %q", field.missingFrom, field.nullFrom)
			}
			variants := []struct {
				name string
				row  string
			}{
				{"missing", strings.Replace(validRow, field.missingFrom, field.missingTo, 1)},
				{"null", strings.Replace(validRow, field.nullFrom, field.nullTo, 1)},
			}
			for _, variant := range variants {
				t.Run(branch.name+" "+field.name+" "+variant.name, func(t *testing.T) {
					bad := `{"type":"` + branch.typ + `","restrictions":[` + variant.row + `]}`
					good := `{"type":"` + branch.otherType + `","restrictions":[]}`
					var body string
					if branch.name == "advert" {
						body = `{"advertPersonRestrictions":` + bad + `,"researchPersonRestrictions":` + good + `}`
					} else {
						body = `{"advertPersonRestrictions":` + good + `,"researchPersonRestrictions":` + bad + `}`
					}
					svc, fc := newDataTool(t, "restrictions")
					fc.On("account", 200, taratest.Testdata(t, "account.json"))
					fc.On("restrictions", 200, body)
					got, err := callDataTool(t, svc, fc, "restrictions", `{}`)
					requireDataToolError(t, "restrictions", got, err,
						"upstream_failure: unreadable restrictions")
					requireEndpoints(t, "restrictions missing field", fc, "account", "restrictions")
				})
			}
		}
	}
}

func TestRestrictionsStructuredDatesPassThroughUnchanged(t *testing.T) {
	body := `{
		"advertPersonRestrictions": {
			"type": "ADVERT",
			"restrictions": [
				{"code":"48001010001","firstName":"MARI","lastName":"MAASIKAS",
				 "startDate":{"year":2030,"month":1},"endDate":["2030","01"],
				 "unlimited":false,"valid":true}
			]
		},
		"researchPersonRestrictions": {
			"type": "RESEARCH",
			"restrictions": [
				{"code":"51001010002","firstName":"JUKU","lastName":"MAASIKAS",
				 "startDate":true,"endDate":{"kind":"synthetic","nested":{"a":1}},
				 "unlimited":true,"valid":false}
			]
		}
	}`
	svc, fc := newDataTool(t, "restrictions")
	fc.On("account", 200, taratest.Testdata(t, "account.json"))
	fc.On("restrictions", 200, body)
	got, err := callDataTool(t, svc, fc, "restrictions", `{}`)
	if err != nil {
		t.Fatalf("restrictions returned error code %q", tara.CodeOf(err))
	}
	out := decodeResultMap(t, "restrictions", got)
	advert, _ := out["advert_person_restrictions"].(map[string]any)
	advertRows, _ := advert["restrictions"].([]any)
	if len(advertRows) != 1 {
		t.Fatal("advert branch did not keep its structured-date row")
	}
	advertRow, _ := advertRows[0].(map[string]any)
	if !reflect.DeepEqual(advertRow["start_date"], map[string]any{"year": float64(2030), "month": float64(1)}) ||
		!reflect.DeepEqual(advertRow["end_date"], []any{"2030", "01"}) {
		t.Fatal("advert structured dates were dropped or changed")
	}
	research, _ := out["research_person_restrictions"].(map[string]any)
	researchRows, _ := research["restrictions"].([]any)
	if len(researchRows) != 1 {
		t.Fatal("research branch did not keep its structured-date row")
	}
	researchRow, _ := researchRows[0].(map[string]any)
	if researchRow["start_date"] != true ||
		!reflect.DeepEqual(researchRow["end_date"], map[string]any{
			"kind":   "synthetic",
			"nested": map[string]any{"a": float64(1)},
		}) {
		t.Fatal("research structured dates were dropped or changed")
	}
}

func TestDataCheckRoleAnswersAddedTools(t *testing.T) {
	for _, tool := range []string{"applications", "notices", "data_use", "restrictions"} {
		t.Run(tool, func(t *testing.T) {
			svc, fc := newDataTool(t, tool)
			fc.On("account", 200, taratest.Testdata(t, "account.restricted.json"))
			got, err := callDataTool(t, svc, fc, tool, `{}`)
			if got != nil {
				t.Fatal("a data-check role returned a result")
			}
			if !errors.Is(err, errDataCheckRequired) ||
				tara.CodeOf(err) != tara.CodeBadRequest ||
				err.Error() != errDataCheckRequired.Error() {
				t.Fatalf("%s with data-check role gave %v, want the fixed message", tool, err)
			}
			requireEndpoints(t, tool, fc, "account")
		})
	}
}

func TestToolDescriptionsMapCodes(t *testing.T) {
	svc := newTestService()
	desc := taratest.ToolNamed(t, svc, "applications").Description
	for _, want := range []string{
		"A01 residence registration", "A02 residence termination", "A04 certificate",
		"A05 birth", "A06 name", "A10 marriage", "A11 extract", "A12 divorce",
		"A14 name change", "1 on hold", "2 incomplete", "3 signing", "5 cancelled",
		"6 in review", "7 finished", "8 returned",
	} {
		if !strings.Contains(desc, want) {
			t.Errorf("applications description does not contain %q", want)
		}
	}
}

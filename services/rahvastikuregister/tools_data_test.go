package rahvastikuregister

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// Synthetic codes and names used only by these tests. None is a real person.
const (
	childOneCode   = "51001010002"
	childTwoCode   = "52001010003"
	wardCode       = "53001010004"
	parentCode     = "47001010005"
	invalidChildID = "54001010006"
	contactMarker  = "CONTACT-MARKER"
	classifierMark = "CLASSIFIER-MARKER"
)

const syntheticPersonTemplate = `{
	"mainData": {
		"code": "__CODE__",
		"firstName": "MARI",
		"lastName": "MAASIKAS",
		"birthdate": "1980-01-01",
		"birthplace": "Tallinn",
		"gender": "N",
		"citizenship": "EST",
		"otherCitizenships": ["LVA", "FIN"],
		"maritalStatus": "V",
		"maritalStatusStartDate": "2005-06-01",
		"status": "ACTIVE",
		"activeCapacity": null,
		"valid": true,
		"extraDrop": "DROP-MAIN"
	},
	"address": {
		"address": "Synteetiline tn 1, Tallinn",
		"startDate": "2020-01-01",
		"endDate": null,
		"extra": "DROP-ADDRESS"
	},
	"formerResidences": [
		{
			"contactText": "Vana tänav 2, Tartu",
			"contactType": "ADDRESS",
			"contactStart": "01.01.2010",
			"contactEnd": "01.01.2020",
			"errorCode": 0,
			"contactCode": null,
			"contactId": null,
			"contactOffice": null,
			"contactState": null,
			"registryKey": null,
			"extra": "DROP-FORMER"
		}
	],
	"documents": [
		{
			"number": "DOC-0000001",
			"type": {"code": "PASSPORT", "elementCode": "DOC_TYPE"},
			"startDate": "2021-01-01",
			"endDate": "2031-01-01",
			"issuingAuthority": "Synthetic Authority",
			"extra": "DROP-DOC"
		},
		{
			"number": "DOC-0000002",
			"type": {"code": "ID_CARD", "elementCode": "DOC_TYPE"},
			"startDate": "2015-01-01",
			"endDate": null,
			"issuingAuthority": "Synthetic Authority"
		}
	],
	"children": [
		{
			"code": "51001010002",
			"firstName": "JUKU",
			"lastName": "MAASIKAS",
			"birthdate": "2010-02-02",
			"deathdate": null,
			"gender": "M",
			"relationStartDate": "2010-02-02",
			"relationEndDate": null,
			"valid": true,
			"rightOfCustody": [
				{
					"type": {"code": "JOINT", "elementCode": "CUSTODY_TYPE"},
					"startDate": "2015-01-01",
					"endDate": null
				}
			]
		}
	],
	"parents": [
		{
			"code": "47001010005",
			"firstName": "ANA",
			"lastName": "MAASIKAS",
			"birthdate": "1950-03-03",
			"deathdate": null,
			"gender": "F",
			"relationStartDate": null,
			"relationEndDate": null,
			"valid": true,
			"role": {"code": "R1", "elementCode": "ROLE"},
			"rightOfCustody": []
		}
	],
	"spouses": [
		{
			"code": "46001010007",
			"firstName": "JAAN",
			"lastName": "MAASIKAS",
			"birthdate": "1979-04-04",
			"deathdate": null,
			"gender": "M",
			"relationStartDate": "2005-06-01",
			"relationEndDate": null,
			"valid": true
		}
	],
	"formerSpouses": [],
	"otherNames": [
		{
			"firstName": "MARIA",
			"lastName": "MAASIKAS",
			"startDate": "1990-01-01",
			"document": {"code": "NAME_CHANGE", "elementCode": "DOC_TYPE"}
		}
	],
	"custodies": {"kind": "CUSTODY_NOTE", "active": true},
	"placeOfStay": null,
	"registeredPartners": null,
	"formerRegisteredPartners": null,
	"deceasedChildren": null,
	"warning": {"message": "Synthetic warning", "level": "INFO"},
	"eresident": false,
	"internationalMinor": false,
	"classifiers": [__CLASSIFIERS__],
	"contactStatDTO": {
		"email": "mari.maasikas@example.invalid",
		"phone": "+37250000000",
		"education": "SYNTHETIC",
		"marker": "CONTACT-MARKER"
	},
	"extraTop": "DROP-TOP"
}`

func syntheticPersonBody(code string, classifiers int) string {
	var list string
	if classifiers > 0 {
		item := `{"code":"CL000001","elementCode":"` + classifierMark + `"}`
		lines := make([]string, classifiers)
		for i := range lines {
			lines[i] = item
		}
		list = strings.Join(lines, ",")
	}
	body := strings.ReplaceAll(syntheticPersonTemplate, "__CODE__", code)
	return strings.Replace(body, "__CLASSIFIERS__", list, 1)
}

func syntheticChildBody(code, first, last string) string {
	return fmt.Sprintf(`{
		"mainData": {
			"code": %q,
			"firstName": %q,
			"lastName": %q,
			"birthdate": "2011-05-05",
			"birthplace": "Tallinn",
			"gender": "M",
			"citizenship": "EST",
			"otherCitizenships": null,
			"maritalStatus": null,
			"maritalStatusStartDate": null,
			"status": "ACTIVE",
			"activeCapacity": null,
			"valid": true
		},
		"address": {
			"address": "Synteetiline tn 1, Tallinn",
			"startDate": "2020-01-01",
			"endDate": null
		},
		"documents": [],
		"children": [],
		"parents": [],
		"spouses": [],
		"formerSpouses": [],
		"otherNames": [],
		"classifiers": [],
		"contactStatDTO": null
	}`, code, first, last)
}

func applicantRowJSON(code, first, last, full, role string, valid bool) string {
	return fmt.Sprintf(`{"code":%q,"firstName":%q,"lastName":%q,"fullName":%q,"role":%q,"valid":%t}`,
		code, first, last, full, role, valid)
}

func applicantsBody(rows ...string) string {
	return "[" + strings.Join(rows, ",") + "]"
}

func newDataTool(t *testing.T, tool string) (*Service, *taratest.FakeClient) {
	t.Helper()
	svc := newTestService()
	requireDeclared(t, svc)
	return svc, taratest.NewToolClient(svc, tool, false)
}

func dataToolOp(fc *taratest.FakeClient) *tara.Op {
	actor := tara.Actor{ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF"}
	return &tara.Op{Client: fc, Subject: actor, Principal: actor}
}

func callDataTool(t *testing.T, svc *Service, fc *taratest.FakeClient, tool, args string) (any, error) {
	t.Helper()
	chosen := taratest.ToolNamed(t, svc, tool)
	return chosen.Handler(context.Background(), dataToolOp(fc), json.RawMessage(args))
}

func requestEndpointNames(reqs []tara.Request) []string {
	out := make([]string, len(reqs))
	for i, req := range reqs {
		out[i] = req.Endpoint
	}
	return out
}

func requireEndpoints(t *testing.T, what string, fc *taratest.FakeClient, want ...string) {
	t.Helper()
	got := requestEndpointNames(fc.Requests())
	if len(got) != len(want) {
		t.Fatalf("%s made endpoints %v, want %v", what, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s made endpoints %v, want %v", what, got, want)
		}
	}
}

func requireNoCodeIn(t *testing.T, what, text string, codes ...string) {
	t.Helper()
	for _, code := range codes {
		if code != "" && strings.Contains(text, code) {
			t.Fatalf("%s contains a personal code", what)
		}
	}
}

func TestPersonSelfLargeClassifierProjection(t *testing.T) {
	svc, fc := newDataTool(t, "person")
	fc.On("account", 200, taratest.Testdata(t, "account.json"))
	body := syntheticPersonBody(testSubjectCode, 9000)
	if len(body) < 350*1024 {
		t.Fatalf("the classifier-heavy fixture is only %d bytes", len(body))
	}
	fc.On("person_data", 200, body)

	got, err := callDataTool(t, svc, fc, "person", `{}`)
	if err != nil {
		t.Fatalf("person returned error code %q", tara.CodeOf(err))
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("person result does not marshal")
	}
	if len(encoded) > maxResultBytes {
		t.Fatalf("person result is %d bytes, want at most %d", len(encoded), maxResultBytes)
	}
	text := string(encoded)
	for _, dropped := range []string{
		"classifiers", classifierMark, "contactStatDTO", contactMarker, "extraDrop", "extraTop", "DROP-MAIN",
	} {
		if strings.Contains(text, dropped) {
			t.Errorf("person result kept dropped marker %q", dropped)
		}
	}
	var out map[string]any
	if err := json.Unmarshal(encoded, &out); err != nil {
		t.Fatalf("person result is not a JSON object")
	}
	main, _ := out["main_data"].(map[string]any)
	if main == nil || main["code"] != testSubjectCode || main["first_name"] != "MARI" ||
		main["marital_status"] != "V" || main["valid"] != true {
		t.Fatal("person result lost main data")
	}
	addr, _ := out["address"].(map[string]any)
	if addr == nil || addr["address"] != "Synteetiline tn 1, Tallinn" || addr["start_date"] != "2020-01-01" {
		t.Fatal("person result lost the current address")
	}
	former, _ := out["former_residences"].([]any)
	if len(former) != 1 {
		t.Fatalf("person result has %d former residence(s), want 1", len(former))
	}
	firstFormer, _ := former[0].(map[string]any)
	if firstFormer["address"] != "Vana tänav 2, Tartu" || firstFormer["contact_start"] != "01.01.2010" ||
		firstFormer["error_code"] != float64(0) {
		t.Fatal("person result lost address history")
	}
	docs, _ := out["documents"].([]any)
	if len(docs) != 2 {
		t.Fatalf("person result has %d document(s), want 2", len(docs))
	}
	firstDoc, _ := docs[0].(map[string]any)
	if firstDoc["end_date"] != "2031-01-01" || firstDoc["issuing_authority"] != "Synthetic Authority" {
		t.Fatal("person result lost document end date")
	}
	children, _ := out["children"].([]any)
	if len(children) != 1 {
		t.Fatalf("person result has %d child(ren), want 1", len(children))
	}
	child, _ := children[0].(map[string]any)
	if child["code"] != childOneCode || child["first_name"] != "JUKU" {
		t.Fatal("person result lost the child")
	}
	custody, _ := child["right_of_custody"].([]any)
	if len(custody) != 1 {
		t.Fatal("person result lost the child's custody")
	}
	parents, _ := out["parents"].([]any)
	if len(parents) != 1 {
		t.Fatalf("person result has %d parent(s), want 1", len(parents))
	}
	if _, present := out["left_out"]; present {
		t.Fatal("a large classifier-heavy answer claimed to be cut")
	}

	requireEndpoints(t, "person", fc, "account", "person_data")
	reqs := fc.Requests()
	if reqs[1].PathArgs["code"] != testSubjectCode {
		t.Fatal("person read a different person's data")
	}
	if len(reqs[1].Query) != 0 || reqs[1].Body != nil {
		t.Fatal("person data request carried a query or body")
	}
	if got := reqs[1].Header.Get("Accept"); got != acceptJSON {
		t.Fatalf("person data Accept = %q, want %q", got, acceptJSON)
	}
}

func TestPersonRequiredShapeFailsClearly(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"top-level array", `[]`},
		{"mainData string", `{"mainData":"MARKER"}`},
		{"address array", `{"address":[]}`},
		{"children string", `{"children":"MARKER"}`},
		{"child element string", `{"children":["MARKER"]}`},
		{"custody string", `{"children":[{"code":"` + childOneCode + `","rightOfCustody":"MARKER"}]}`},
		{"documents object", `{"documents":{}}`},
		{"document type string", `{"documents":[{"type":"MARKER"}]}`},
		{"former residences string", `{"formerResidences":"MARKER"}`},
		{"former residence error code string", `{"formerResidences":[{"errorCode":"MARKER"}]}`},
		{"other citizenships string", `{"mainData":{"otherCitizenships":"EST"}}`},
		{"nested active capacity marker", `{"mainData":{"activeCapacity":{"marker":"MARKER"}}}`},
		{"nested address end date marker", `{"address":{"endDate":["MARKER"]}}`},
		{"nested custody end date marker", `{"children":[{"rightOfCustody":[{"endDate":{"year":"MARKER"}}]}]}`},
		{"nested contact code marker", `{"formerResidences":[{"contactCode":{"marker":"MARKER"}}]}`},
		{"nested deathdate marker", `{"parents":[{"deathdate":{"marker":"MARKER"}}]}`},
		{"eresident string", `{"eresident":"yes"}`},
		{"emptiness marker", `{"warning":"MARKER","mainData":{"firstName":42}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, fc := newDataTool(t, "person")
			fc.On("account", 200, taratest.Testdata(t, "account.json"))
			fc.On("person_data", 200, tc.body)
			got, err := callDataTool(t, svc, fc, "person", `{}`)
			if got != nil {
				t.Fatal("an unrecognized shape returned a partial result")
			}
			if err == nil || tara.CodeOf(err) != tara.CodeUpstream ||
				err.Error() != "upstream_failure: unreadable person" {
				t.Fatalf("unrecognized shape gave %v (code %q), want fixed unreadable person",
					err, tara.CodeOf(err))
			}
			if strings.Contains(err.Error(), "MARKER") {
				t.Fatal("the error repeated portal body text")
			}
			requireEndpoints(t, "person", fc, "account", "person_data")
		})
	}
}

func TestUnknownTypeMeasuredFieldsPassThrough(t *testing.T) {
	body := `{` +
		`"address":{"address":"Synteetiline tn 1, Tallinn","startDate":"2020-01-01","endDate":1234},` +
		`"children":[{"code":"` + childOneCode + `","firstName":"JUKU","lastName":"MAASIKAS",` +
		`"rightOfCustody":[{"type":{"code":"JOINT","elementCode":"CUSTODY_TYPE"},` +
		`"startDate":"2015-01-01","endDate":true}]}]` +
		`}`
	svc, fc := newDataTool(t, "person")
	fc.On("account", 200, taratest.Testdata(t, "account.json"))
	fc.On("person_data", 200, body)
	got, err := callDataTool(t, svc, fc, "person", `{}`)
	if err != nil {
		t.Fatalf("person with an unknown-type endDate returned error code %q", tara.CodeOf(err))
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal("person result does not marshal")
	}
	var out map[string]any
	if err := json.Unmarshal(encoded, &out); err != nil {
		t.Fatal("person result is not JSON")
	}
	addr, _ := out["address"].(map[string]any)
	if addr == nil || addr["end_date"] != float64(1234) {
		t.Fatal("address endDate did not pass through unknown type")
	}
	children, _ := out["children"].([]any)
	if len(children) != 1 {
		t.Fatal("person result lost the child")
	}
	child, _ := children[0].(map[string]any)
	custody, _ := child["right_of_custody"].([]any)
	if len(custody) != 1 {
		t.Fatal("person result lost the custody")
	}
	first, _ := custody[0].(map[string]any)
	if first["end_date"] != true {
		t.Fatal("custody endDate scalar did not pass through unknown type")
	}
}

func TestPersonRejectsSwappedRecord(t *testing.T) {
	owner := applicantRowJSON(testSubjectCode, "MARI", "MAASIKAS", "MARI MAASIKAS", "R0", true)
	childOne := applicantRowJSON(childOneCode, "JUKU", "MAASIKAS", "JUKU MAASIKAS", "R4", true)
	svc, fc := newDataTool(t, "person")
	fc.On("account", 200, taratest.Testdata(t, "account.json"))
	fc.On("applicant_people", 200, applicantsBody(owner, childOne))
	fc.On("person_data", 200, syntheticChildBody(childTwoCode, "KADI", "MAASIKAS"))
	got, err := callDataTool(t, svc, fc, "person", `{"personal_code":"`+childOneCode+`"}`)
	if got != nil {
		t.Fatal("a swapped record returned a result")
	}
	if err == nil || tara.CodeOf(err) != tara.CodeUpstream ||
		err.Error() != "upstream_failure: unreadable person" {
		t.Fatalf("swapped record gave %v (code %q), want fixed unreadable person", err, tara.CodeOf(err))
	}
	requireNoCodeIn(t, "swapped record error", err.Error(), testSubjectCode, childOneCode, childTwoCode)
	requireEndpoints(t, "swapped record", fc, "account", "applicant_people", "person_data")
}

func TestCleanPassThrough(t *testing.T) {
	longBase64 := strings.Repeat("QUJD", 20) + "BASE64MARKER"
	unsafe := `{` +
		`"safe":"KEEP-SAFE",` +
		`"accountNumber":"EE001234567890123456 ACCOUNT-MARKER",` +
		`"iban":"EE991234567890123456 IBAN-MARKER",` +
		`"content":"FILE-CONTENT-MARKER",` +
		`"file":"FILE-FIELD-MARKER",` +
		`"data":"DATA-NAME-MARKER",` +
		`"link":"https://example.invalid/LINK-MARKER",` +
		`"message":"see http://example.invalid/HTTP-MARKER now",` +
		`"note":"data:text/plain;base64,FILE-DATAURI-MARKER",` +
		`"note2":"` + longBase64 + `",` +
		`"note3":"IBAN EE001234567890123456 IBAN-INLINE-MARKER",` +
		`"note5":"EE123456789012345678 ` + strings.Repeat("Please check your registered address ", 3) + `INLINE-IBAN-PROSE-MARKER.",` +
		`"note4":"` + strings.Repeat("QUJD", 20) + `\n` + strings.Repeat("REVG", 10) + `BASE64WRAPPEDMARKER",` +
		`"URLs":"https://example.invalid/URLS-FIELD-MARKER",` +
		`"IBANs":"EE771234567890123456 IBANS-FIELD-MARKER",` +
		`"nested":{"safe2":"KEEP-NESTED","list":["safe3","https://example.invalid/LIST-LINK-MARKER","safe4"],` +
		`"account":{"x":"ACCOUNT-OBJ-MARKER"}}` +
		`}`
	body := syntheticPersonBody(testSubjectCode, 10)
	old := `"custodies": {"kind": "CUSTODY_NOTE", "active": true}`
	if !strings.Contains(body, old) {
		t.Fatal("the person fixture has no custodies placeholder")
	}
	body = strings.Replace(body, old, `"custodies": `+unsafe, 1)
	warningText := "Please check your registered address before continuing"
	oldWarning := `"warning": {"message": "Synthetic warning", "level": "INFO"}`
	if !strings.Contains(body, oldWarning) {
		t.Fatal("the person fixture has no warning placeholder")
	}
	body = strings.Replace(body, oldWarning, `"warning":"`+warningText+`"`, 1)

	svc, fc := newDataTool(t, "person")
	fc.On("account", 200, taratest.Testdata(t, "account.json"))
	fc.On("person_data", 200, body)
	got, err := callDataTool(t, svc, fc, "person", `{}`)
	if err != nil {
		t.Fatalf("person returned error code %q", tara.CodeOf(err))
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal("person result does not marshal")
	}
	text := string(encoded)
	for _, marker := range []string{
		"ACCOUNT-MARKER", "IBAN-MARKER", "FILE-CONTENT-MARKER", "FILE-FIELD-MARKER",
		"DATA-NAME-MARKER", "LINK-MARKER", "HTTP-MARKER", "FILE-DATAURI-MARKER",
		"BASE64MARKER", "IBAN-INLINE-MARKER", "LIST-LINK-MARKER", "ACCOUNT-OBJ-MARKER",
		"BASE64WRAPPEDMARKER", "URLS-FIELD-MARKER", "IBANS-FIELD-MARKER",
		"EE123456789012345678", "INLINE-IBAN-PROSE-MARKER",
	} {
		if strings.Contains(text, marker) {
			t.Errorf("cleaned result kept planted marker %q", marker)
		}
	}
	for _, safe := range []string{"KEEP-SAFE", "KEEP-NESTED", "safe3", "safe4", "Please check your registered address before continuing"} {
		if !strings.Contains(text, safe) {
			t.Errorf("cleaned result dropped safe field %q", safe)
		}
	}
	var out map[string]any
	if err := json.Unmarshal(encoded, &out); err != nil {
		t.Fatal("person result is not a JSON object")
	}
	custodies, ok := out["custodies"].(map[string]any)
	if !ok {
		t.Fatal("cleaned result lost the safe pass-through object")
	}
	if custodies["safe"] != "KEEP-SAFE" {
		t.Fatal("cleaned result changed a safe field")
	}
	if custodies["accountNumber"] != maskedAccount || custodies["iban"] != maskedAccount ||
		custodies["IBANs"] != maskedAccount {
		t.Fatal("account fields were not masked")
	}
	if _, present := custodies["URLs"]; present {
		t.Fatal("a link field survived cleaning")
	}
}

func TestCleanPassThroughRefusesTooDeep(t *testing.T) {
	inner := strings.Repeat(`{"a":`, maxCleanDepth+6) + `null` + strings.Repeat(`}`, maxCleanDepth+6)
	svc, fc := newDataTool(t, "person")
	fc.On("account", 200, taratest.Testdata(t, "account.json"))
	fc.On("person_data", 200, `{"warning":`+inner+`}`)
	got, err := callDataTool(t, svc, fc, "person", `{}`)
	if got != nil {
		t.Fatal("an uncleanable value returned a partial result")
	}
	if err == nil || tara.CodeOf(err) != tara.CodeUpstream ||
		err.Error() != "upstream_failure: unreadable person" {
		t.Fatalf("uncleanable value gave %v (code %q), want fixed unreadable person", err, tara.CodeOf(err))
	}
}

func TestPersonChildAccessRequestOrder(t *testing.T) {
	owner := applicantRowJSON(testSubjectCode, "MARI", "MAASIKAS", "MARI MAASIKAS", "R0", true)
	childOne := applicantRowJSON(childOneCode, "JUKU", "MAASIKAS", "JUKU MAASIKAS", "R4", true)
	childTwo := applicantRowJSON(childTwoCode, "KADI", "MAASIKAS", "KADI MAASIKAS", "R4", true)
	normalAccount := taratest.Testdata(t, "account.json")
	restrictedAccount := taratest.Testdata(t, "account.restricted.json")

	cases := []struct {
		name        string
		args        string
		accountBody string
		applicants  string
		wantErr     string
		wantCode    tara.Code
		wantEnds    []string
		dataCode    string
	}{
		{
			name: "malformed local code", args: `{"personal_code":"123"}`,
			accountBody: normalAccount, wantCode: tara.CodeBadRequest, wantEnds: nil,
		},
		{
			name: "malformed letters", args: `{"personal_code":"5100101000A"}`,
			accountBody: normalAccount, wantCode: tara.CodeBadRequest, wantEnds: nil,
		},
		{
			name: "restricted", args: `{"personal_code":"` + childOneCode + `"}`,
			accountBody: restrictedAccount, wantCode: tara.CodeBadRequest,
			wantErr: errDataCheckRequired.Error(), wantEnds: []string{"account"},
		},
		{
			name: "unknown code", args: `{"personal_code":"` + childOneCode + `"}`,
			accountBody: normalAccount, applicants: applicantsBody(owner, childTwo),
			wantCode: tara.CodeResourceDenied, wantEnds: []string{"account", "applicant_people"},
		},
		{
			name: "duplicate rows", args: `{"personal_code":"` + childOneCode + `"}`,
			accountBody: normalAccount, applicants: applicantsBody(owner, childOne, childOne),
			wantCode: tara.CodeResourceDenied, wantEnds: []string{"account", "applicant_people"},
		},
		{
			name: "ward", args: `{"personal_code":"` + childOneCode + `"}`,
			accountBody: normalAccount,
			applicants:  applicantsBody(owner, applicantRowJSON(childOneCode, "JUKU", "MAASIKAS", "JUKU MAASIKAS", "R5", true)),
			wantCode:    tara.CodeResourceDenied, wantEnds: []string{"account", "applicant_people"},
		},
		{
			name: "parent", args: `{"personal_code":"` + childOneCode + `"}`,
			accountBody: normalAccount,
			applicants:  applicantsBody(owner, applicantRowJSON(childOneCode, "JUKU", "MAASIKAS", "JUKU MAASIKAS", "R1", true)),
			wantCode:    tara.CodeResourceDenied, wantEnds: []string{"account", "applicant_people"},
		},
		{
			name: "invalid row", args: `{"personal_code":"` + childOneCode + `"}`,
			accountBody: normalAccount,
			applicants:  applicantsBody(owner, applicantRowJSON(childOneCode, "JUKU", "MAASIKAS", "JUKU MAASIKAS", "R4", false)),
			wantCode:    tara.CodeResourceDenied, wantEnds: []string{"account", "applicant_people"},
		},
		{
			name: "eligible child", args: `{"personal_code":"` + childOneCode + `"}`,
			accountBody: normalAccount, applicants: applicantsBody(owner, childOne, childTwo),
			wantEnds: []string{"account", "applicant_people", "person_data"}, dataCode: childOneCode,
		},
		{
			name: "explicit self code", args: `{"personal_code":"` + testSubjectCode + `"}`,
			accountBody: normalAccount, applicants: applicantsBody(owner),
			wantCode: tara.CodeResourceDenied, wantEnds: []string{"account", "applicant_people"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, fc := newDataTool(t, "person")
			fc.On("account", 200, tc.accountBody)
			if tc.applicants != "" {
				fc.On("applicant_people", 200, tc.applicants)
			}
			dataBody := syntheticChildBody(testSubjectCode, "MARI", "MAASIKAS")
			if tc.dataCode == childOneCode {
				dataBody = syntheticChildBody(childOneCode, "JUKU", "MAASIKAS")
			}
			fc.On("person_data", 200, dataBody)

			got, err := callDataTool(t, svc, fc, "person", tc.args)
			requireEndpoints(t, tc.name, fc, tc.wantEnds...)
			if tc.wantCode != "" {
				if got != nil {
					t.Fatal("a refused person call returned a result")
				}
				if err == nil || tara.CodeOf(err) != tc.wantCode {
					t.Fatalf("refusal err = %v (code %q), want %q", err, tara.CodeOf(err), tc.wantCode)
				}
				if tc.wantErr != "" && err.Error() != tc.wantErr {
					t.Fatalf("refusal err = %q, want %q", err.Error(), tc.wantErr)
				}
				requireNoCodeIn(t, "refusal error", err.Error(), testSubjectCode, childOneCode, childTwoCode, wardCode, parentCode, invalidChildID)
				return
			}
			if err != nil {
				t.Fatalf("eligible person call returned error code %q", tara.CodeOf(err))
			}
			encoded, err := json.Marshal(got)
			if err != nil {
				t.Fatal("person result does not marshal")
			}
			var out map[string]any
			if err := json.Unmarshal(encoded, &out); err != nil {
				t.Fatal("person result is not JSON")
			}
			main, _ := out["main_data"].(map[string]any)
			if main == nil || main["code"] != tc.dataCode {
				t.Fatal("person returned data for a different code")
			}
			reqs := fc.Requests()
			last := reqs[len(reqs)-1]
			if last.Endpoint != "person_data" || last.PathArgs["code"] != tc.dataCode {
				t.Fatal("person data request used a different code")
			}
			if tc.dataCode == childOneCode && strings.Contains(string(encoded), childTwoCode) {
				t.Fatal("child result contained the other child's code")
			}
		})
	}
}

func TestDataCheckRoleAnswersBothTools(t *testing.T) {
	for _, tool := range []string{"person", "properties"} {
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

const syntheticPropertiesBody = `{
	"properties": [
		{
			"address": "Synteetiline tn 1, Tallinn",
			"adsOid": "ADS-1",
			"code": "PROP-1",
			"number": "1",
			"registryCode": "12345678",
			"validity": "VALID",
			"residents": {
				"residents": [
					{
						"firstName": "MARI",
						"lastName": "MAASIKAS",
						"code": "48001010001",
						"residenceStartDate": "2020-01-01",
						"personStatus": "REGISTERED",
						"entryStatus": "ENTERED"
					}
				]
			},
			"residentsListPdf": {
				"name": "residents.pdf",
				"content": "PDF-MARKER-QUJDREVG"
			},
			"extra": "DROP-PROPERTY"
		},
		{
			"address": "Synteetiline tn 2, Tartu",
			"adsOid": null,
			"code": "PROP-2",
			"number": 2,
			"registryCode": "87654321",
			"validity": null,
			"residents": null
		}
	]
}`

func TestPropertiesProjectionDropsPdf(t *testing.T) {
	svc, fc := newDataTool(t, "properties")
	fc.On("account", 200, taratest.Testdata(t, "account.json"))
	fc.On("properties", 200, syntheticPropertiesBody)

	got, err := callDataTool(t, svc, fc, "properties", `{}`)
	if err != nil {
		t.Fatalf("properties returned error code %q", tara.CodeOf(err))
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("properties result does not marshal")
	}
	text := string(encoded)
	for _, dropped := range []string{"residentsListPdf", "PDF-MARKER", "DROP-PROPERTY", "adsOid", "registryCode"} {
		if strings.Contains(text, dropped) {
			t.Errorf("properties result kept dropped key or marker %q", dropped)
		}
	}
	var out map[string]any
	if err := json.Unmarshal(encoded, &out); err != nil {
		t.Fatal("properties result is not JSON")
	}
	props, _ := out["properties"].([]any)
	if len(props) != 2 {
		t.Fatalf("properties result has %d properties, want 2", len(props))
	}
	first, _ := props[0].(map[string]any)
	if first["address"] != "Synteetiline tn 1, Tallinn" || first["ads_oid"] != "ADS-1" ||
		first["registry_code"] != "12345678" {
		t.Fatal("properties result lost property fields")
	}
	residents, _ := first["residents"].(map[string]any)
	list, _ := residents["residents"].([]any)
	if len(list) != 1 {
		t.Fatalf("properties result has %d resident(s), want 1", len(list))
	}
	resident, _ := list[0].(map[string]any)
	if resident["first_name"] != "MARI" || resident["code"] != testSubjectCode ||
		resident["residence_start_date"] != "2020-01-01" ||
		resident["person_status"] != "REGISTERED" || resident["entry_status"] != "ENTERED" {
		t.Fatal("properties result lost resident fields")
	}
	requireEndpoints(t, "properties", fc, "account", "properties")
	req := fc.Requests()[1]
	if len(req.Query) != 0 || req.Body != nil || req.Header.Get("Accept") != acceptJSON {
		t.Fatal("properties request carried a query, body or wrong Accept")
	}
}

func TestPropertiesRequiredShapeFailsClearly(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"top-level array", `[]`},
		{"properties string", `{"properties":"MARKER"}`},
		{"property element string", `{"properties":["MARKER"]}`},
		{"residents string", `{"properties":[{"residents":"MARKER"}]}`},
		{"residents list string", `{"properties":[{"residents":{"residents":"MARKER"}}]}`},
		{"resident element string", `{"properties":[{"residents":{"residents":["MARKER"]}}]}`},
		{"nested property address marker", `{"properties":[{"address":{"marker":"MARKER"}}]}`},
		{"nested property validity marker", `{"properties":[{"validity":["MARKER"]}]}`},
		{"nested resident name marker", `{"properties":[{"residents":{"residents":[{"firstName":{"marker":"MARKER"}}]}}]}`},
		{"nested resident code marker", `{"properties":[{"residents":{"residents":[{"code":{"marker":"MARKER"}}]}}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, fc := newDataTool(t, "properties")
			fc.On("account", 200, taratest.Testdata(t, "account.json"))
			fc.On("properties", 200, tc.body)
			got, err := callDataTool(t, svc, fc, "properties", `{}`)
			if got != nil {
				t.Fatal("an unrecognized shape returned a partial result")
			}
			if err == nil || tara.CodeOf(err) != tara.CodeUpstream ||
				err.Error() != "upstream_failure: unreadable properties" {
				t.Fatalf("unrecognized shape gave %v (code %q), want fixed unreadable properties",
					err, tara.CodeOf(err))
			}
			if strings.Contains(err.Error(), "MARKER") {
				t.Fatal("the error repeated portal body text")
			}
			requireEndpoints(t, "properties", fc, "account", "properties")
		})
	}
}

func TestLargeResultsAreNotSilentlyCut(t *testing.T) {
	t.Run("person warning left out by name", func(t *testing.T) {
		big := strings.Repeat("safe text ", 12000)
		body := strings.ReplaceAll(syntheticPersonBody(testSubjectCode, 0), "__CLASSIFIERS__", "")
		old := `"warning": {"message": "Synthetic warning", "level": "INFO"}`
		if !strings.Contains(body, old) {
			t.Fatal("the person fixture has no warning placeholder")
		}
		body = strings.Replace(body, old, `"warning": {"note": "`+big+`"}`, 1)
		svc, fc := newDataTool(t, "person")
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On("person_data", 200, body)
		got, err := callDataTool(t, svc, fc, "person", `{}`)
		if err != nil {
			t.Fatalf("person returned error code %q", tara.CodeOf(err))
		}
		encoded, err := json.Marshal(got)
		if err != nil {
			t.Fatal("person result does not marshal")
		}
		if len(encoded) > maxResultBytes {
			t.Fatalf("person result is %d bytes, want at most %d", len(encoded), maxResultBytes)
		}
		var out map[string]any
		if err := json.Unmarshal(encoded, &out); err != nil {
			t.Fatal("person result is not JSON")
		}
		left, _ := out["left_out"].([]any)
		if len(left) != 1 || left[0] != "warning" {
			t.Fatalf("left_out = %v, want warning", left)
		}
		if _, present := out["warning"]; present {
			t.Fatal("left-out warning is still present")
		}
		main, _ := out["main_data"].(map[string]any)
		if main == nil || main["code"] != testSubjectCode {
			t.Fatal("cutting warning lost main data")
		}
	})

	t.Run("person documents trimmed with count", func(t *testing.T) {
		const total = 1500
		issuer := strings.Repeat("A", 120)
		var b strings.Builder
		b.WriteString(`{"documents":[`)
		for i := 0; i < total; i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `{"number":"DOC-%04d","type":{"code":"PASSPORT","elementCode":"DOC_TYPE"},`+
				`"startDate":"2021-01-01","endDate":"2031-01-01","issuingAuthority":"%s"}`, i, issuer)
		}
		b.WriteString(`]}`)
		svc, fc := newDataTool(t, "person")
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On("person_data", 200, b.String())
		got, err := callDataTool(t, svc, fc, "person", `{}`)
		if err != nil {
			t.Fatalf("person returned error code %q", tara.CodeOf(err))
		}
		encoded, err := json.Marshal(got)
		if err != nil {
			t.Fatal("person result does not marshal")
		}
		if len(encoded) > maxResultBytes {
			t.Fatalf("person result is %d bytes, want at most %d", len(encoded), maxResultBytes)
		}
		var out map[string]any
		if err := json.Unmarshal(encoded, &out); err != nil {
			t.Fatal("person result is not JSON")
		}
		docs, _ := out["documents"].([]any)
		if len(docs) == 0 || len(docs) >= total {
			t.Fatalf("documents kept %d of %d items, want a reported partial list", len(docs), total)
		}
		first, _ := docs[0].(map[string]any)
		if first["end_date"] != "2031-01-01" {
			t.Fatal("trimmed documents list lost its end dates")
		}
		left, _ := out["left_out"].([]any)
		found := false
		for _, entry := range left {
			text, _ := entry.(string)
			if strings.Contains(text, "documents") && strings.Contains(text, "left out") {
				found = true
			}
		}
		if !found {
			t.Fatalf("left_out = %v, want the dropped documents count", left)
		}
	})

	t.Run("properties trimmed with count", func(t *testing.T) {
		const total = 700
		var b strings.Builder
		b.WriteString(`{"properties":[`)
		for i := 0; i < total; i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `{"address":"Synteetiline tn %d, Tallinn","code":"PROP-%04d",`+
				`"residents":{"residents":[{"firstName":"MARI","lastName":"MAASIKAS",`+
				`"code":"48001010001","residenceStartDate":"2020-01-01",`+
				`"personStatus":"REGISTERED","entryStatus":"ENTERED"}]}}`, i, i)
		}
		b.WriteString(`]}`)
		svc, fc := newDataTool(t, "properties")
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On("properties", 200, b.String())
		got, err := callDataTool(t, svc, fc, "properties", `{}`)
		if err != nil {
			t.Fatalf("properties returned error code %q", tara.CodeOf(err))
		}
		encoded, err := json.Marshal(got)
		if err != nil {
			t.Fatal("properties result does not marshal")
		}
		if len(encoded) > maxResultBytes {
			t.Fatalf("properties result is %d bytes, want at most %d", len(encoded), maxResultBytes)
		}
		var out map[string]any
		if err := json.Unmarshal(encoded, &out); err != nil {
			t.Fatal("properties result is not JSON")
		}
		props, _ := out["properties"].([]any)
		if len(props) == 0 || len(props) >= total {
			t.Fatalf("properties kept %d of %d items, want a reported partial list", len(props), total)
		}
		left, _ := out["left_out"].([]any)
		found := false
		for _, entry := range left {
			text, _ := entry.(string)
			if strings.Contains(text, "properties") && strings.Contains(text, "left out") {
				found = true
			}
		}
		if !found {
			t.Fatalf("left_out = %v, want the dropped properties count", left)
		}
	})
}

func TestPersonAuditActionMarker(t *testing.T) {
	svc, _ := newDataTool(t, "person")
	chosen := taratest.ToolNamed(t, svc, "person")
	if len(chosen.Actions) != 1 || chosen.Actions[0] != personChildAction {
		t.Fatal("the person tool does not declare the fixed child marker")
	}

	owner := applicantRowJSON(testSubjectCode, "MARI", "MAASIKAS", "MARI MAASIKAS", "R0", true)
	child := applicantRowJSON(childOneCode, "JUKU", "MAASIKAS", "JUKU MAASIKAS", "R4", true)
	run := func(t *testing.T, account, applicants, data, args string) (*tara.Op, error) {
		t.Helper()
		_, fc := newDataTool(t, "person")
		fc.On("account", 200, account)
		if applicants != "" {
			fc.On("applicant_people", 200, applicants)
		}
		fc.On("person_data", 200, data)
		op := dataToolOp(fc)
		_, err := chosen.Handler(context.Background(), op, json.RawMessage(args))
		return op, err
	}

	op, err := run(t, taratest.Testdata(t, "account.json"),
		applicantsBody(owner, child), syntheticChildBody(childOneCode, "JUKU", "MAASIKAS"),
		`{"personal_code":"`+childOneCode+`"}`)
	if err != nil {
		t.Fatalf("eligible child returned %v", err)
	}
	if op.Action != personChildAction {
		t.Fatal("an eligible child read did not set the fixed child marker")
	}

	op, err = run(t, taratest.Testdata(t, "account.json"),
		applicantsBody(owner, child), syntheticChildBody(testSubjectCode, "MARI", "MAASIKAS"), `{}`)
	if err != nil {
		t.Fatalf("owner read returned %v", err)
	}
	if op.Action != "" {
		t.Fatal("the owner's own record set a child marker")
	}

	op, err = run(t, taratest.Testdata(t, "account.json"),
		applicantsBody(owner, child), syntheticChildBody(childTwoCode, "KADI", "MAASIKAS"),
		`{"personal_code":"`+childTwoCode+`"}`)
	if err == nil || tara.CodeOf(err) != tara.CodeResourceDenied {
		t.Fatalf("a refused child lookup returned %v, want resource_denied", err)
	}
	if op.Action != "" {
		t.Fatal("a refused child lookup set a read marker")
	}
}

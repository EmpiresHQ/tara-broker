package ska

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

const wantBenefitsListJSON = `{
  "items": [
    {
      "uuid": "11111111-2222-4333-8444-555555555555",
      "type": "FAMILY_BENEFIT",
      "type_group": "FAMILY",
      "domain": "PARENTAL",
      "status": "MAARATUD",
      "status_from": "2026-01-01",
      "start_on": "2026-01-01",
      "end_on": "2026-12-31",
      "amount": "120.50",
      "amount_type": "GROSS",
      "currency": "EUR",
      "period_type": "IGAKUINE",
      "subject_persons": [{"id": "48001010001", "full_name": "MARI MAASIKAS"}],
      "combined_offerings": [],
      "migrated": false
    },
    {
      "uuid": "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
      "type": "CHILD_BENEFIT",
      "type_group": "FAMILY",
      "domain": "PARENTAL",
      "status": "LOPETATUD",
      "start_on": "2025-01-01",
      "end_on": "2025-12-31",
      "amount": "80.00",
      "amount_type": "NET",
      "currency": "EUR",
      "period_type": "YHEKORDNE",
      "subject_persons": [{"id": "50001010002", "full_name": "JURI MAASIKAS"}],
      "combined_offerings": [],
      "migrated": true
    }
  ],
  "total": 2,
  "offset": 0,
  "complete": true
}`

const wantBenefitDetailJSON = `{
  "uuid": "11111111-2222-4333-8444-555555555555",
  "type": "FAMILY_BENEFIT",
  "type_group": "FAMILY",
  "domain": "PARENTAL",
  "status": "PEATATUD",
  "status_from": "2026-01-01",
  "start_on": "2026-01-01",
  "end_on": "2026-12-31",
  "amount": "120.50",
  "amount_type": "GROSS",
  "currency": "EUR",
  "period_type": "IGAKUINE",
  "subject_persons": [{"id": "48001010001", "full_name": "MARI MAASIKAS"}],
  "combined_offerings": [
    {"id": "offering-1", "offering_type": "PARENTAL", "status_changed": "2026-01-02"}
  ],
  "migrated": false,
  "decisions": [
    {
      "decision_id": "decision-1",
      "decision_code": "GRANT",
      "document_number": "DOC-1",
      "benefit_code": "FB",
      "start_at": "2026-01-01T00:00:00",
      "files": [{"id": "file-1", "file_name": "decision.pdf"}],
      "sub_decisions": [
        {
          "decision_id": "decision-2",
          "decision_code": "CHANGE",
          "document_number": "DOC-2",
          "benefit_code": "FB",
          "start_at": "2026-02-01T00:00:00",
          "files": [],
          "sub_decisions": []
        }
      ]
    }
  ],
  "payout_info": {"bank": "TEST BANK", "owner": "MARI MAASIKAS", "value": "****3456"}
}`

const wantPaymentItem1001 = `{
  "id": "22222222-3333-4444-8555-666666666661",
  "payout_date": "2026-02-15",
  "payout_amount": 120.5,
  "confirmation_date": "2026-02-10",
  "canceled": false,
  "closing_info": {"closed": false, "closing_time": null},
  "receiver_id": 123456
}`

const wantPaymentItem1002 = `{
  "id": "22222222-3333-4444-8555-666666666662",
  "payout_date": "2026-02-01",
  "payout_amount": 85,
  "confirmation_date": "2026-01-25",
  "canceled": false,
  "closing_info": {"closed": false, "closing_time": null},
  "receiver_id": 123456
}`

const wantPaymentItem1003 = `{
  "id": "22222222-3333-4444-8555-666666666663",
  "payout_date": "2026-01-15",
  "payout_amount": 40.25,
  "confirmation_date": "2026-01-10",
  "canceled": true,
  "closing_info": {"closed": true, "closing_time": "2026-01-20T12:00:00"},
  "receiver_id": 123456
}`

const wantPaymentDetailJSON = `{
  "id": "22222222-3333-4444-8555-666666666661",
  "payout_date": "2026-02-15",
  "total_payable_amount": 120.5,
  "canceled": false,
  "closing_info": {"closed": false, "closing_time": null},
  "confirmed_date": "2026-02-10",
  "person_name": "MARI MAASIKAS",
  "receiver_id": 123456,
  "payout_notice_details": {
    "income_tax": {
      "applied_tax_free_amount": 500,
      "benefit_total_before_income_tax": 120.5,
      "declared_tax_free_amount": 0,
      "income_tax_rate": 0,
      "withheld_income_tax": 0
    },
    "payout_channel": {
      "bank_bic": "TESTEEXX",
      "bank_name": "TEST BANK",
      "owner_name": "MARI MAASIKAS",
      "payout_channel_reference_value": "****3456",
      "payout_channel_type": "ELECTRONIC_PAYMENT"
    },
    "payout_monthly_totals": [
      {
        "benefit_per_day": 10.5,
        "benefit_type": "PARENTAL_BENEFIT",
        "calculation_info": {
          "days_in_month": 28,
          "eligible_days": 20,
          "limited_reduction": false,
          "proportionate": true,
          "reduction_applied": false,
          "reference_amount": 500,
          "year": 2026
        },
        "is_daily_rate_benefit": true,
        "payable_amount_after_reduction": 105.0,
        "periods": [{"start_on": "2026-02-01", "end_on": "2026-02-20"}],
        "reported_income": 0,
        "subject_names": ["MARI MAASIKAS"],
        "supports_income_reduction": false,
        "total_benefit": 210.0,
        "total_days": 20,
        "withheld_reduction": 0
      }
    ]
  }
}`

func newDataToolSession(t *testing.T) (*skaFake, *tara.Core, *store.Store, *Service) {
	t.Helper()
	f := newSkaFake(t)
	svc := New(Options{Origin: f.origin})
	c, st := openSkaCoreAt(t, f, svc, filepath.Join(t.TempDir(), "state"))
	t.Cleanup(func() {
		c.Close()
		_ = st.Close()
	})
	skaLogin(t, f, c, skaOffer(t, c, tara.LoginSmartIDQR))
	return f, c, st, svc
}

func requireNoAccountOrMarker(t *testing.T, what, text string) {
	t.Helper()
	if strings.Contains(text, fakeSKAAccount) {
		t.Errorf("%s repeats the full account number", what)
	}
	if strings.Contains(text, testMarker) {
		t.Errorf("%s repeats an unlisted marker", what)
	}
}

func requireDataRequest(t *testing.T, f *skaFake, path string, wantQuery url.Values) skaRecordedRequest {
	t.Helper()
	recs := f.requestsTo(f.origin, http.MethodGet, path)
	if len(recs) == 0 {
		t.Fatalf("no GET %s request arrived", path)
	}
	rec := recs[len(recs)-1]
	if rec.Query != "" && wantQuery == nil {
		t.Errorf("GET %s carried an unexpected query", path)
	}
	if wantQuery != nil {
		got, err := url.ParseQuery(rec.Query)
		if err != nil {
			t.Fatalf("GET %s query is not valid", path)
		}
		for key, values := range wantQuery {
			if len(values) != 1 || len(got[key]) != 1 || got[key][0] != values[0] {
				t.Errorf("GET %s query %s = %v, want %v", path, key, got[key], values)
			}
		}
	}
	if rec.Header.Get("Accept") != acceptJSON {
		t.Errorf("GET %s did not send Accept application/json", path)
	}
	if rec.Header.Get("Represented-Id") != "" || rec.Header.Get("X-XSRF-TOKEN") != "" {
		t.Errorf("GET %s carried a forbidden header", path)
	}
	requireSKASessionCookies(t, "the "+path+" request", rec, f.latestSessionValue(), f.latestCSRFValue())
	return rec
}

func TestBenefitsAgainstFakePortal(t *testing.T) {
	f, c, _, svc := newDataToolSession(t)

	got, subject, err, ran := skaRunTool(t, c, svc, "benefits", `{}`)
	if err != nil {
		t.Fatalf("benefits list returned an error with code %q", tara.CodeOf(err))
	}
	if !ran || subject.ID != testSubjectCode {
		t.Fatal("benefits list did not run for the verified subject")
	}
	taratest.RequireJSON(t, "benefits list", got, wantBenefitsListJSON)
	text := taratest.JSONText(t, got)
	requireNoAccountOrMarker(t, "benefits list", text)
	requireDataRequest(t, f, fakeSKABenefitsPath, nil)

	detailPath := fakeSKABenefitPathBase + fakeSKABenefitID
	got, subject, err, ran = skaRunTool(t, c, svc, "benefits", `{"id":"`+fakeSKABenefitID+`"}`)
	if err != nil {
		t.Fatalf("benefits detail returned an error with code %q", tara.CodeOf(err))
	}
	if !ran || subject.ID != testSubjectCode {
		t.Fatal("benefits detail did not run for the verified subject")
	}
	taratest.RequireJSON(t, "benefits detail", got, wantBenefitDetailJSON)
	text = taratest.JSONText(t, got)
	requireNoAccountOrMarker(t, "benefits detail", text)
	if !strings.Contains(text, fakeSKAMaskedValue) {
		t.Errorf("benefits detail did not mask the payout account")
	}
	requireDataRequest(t, f, detailPath, nil)

	unknown := "99999999-9999-4999-8999-999999999999"
	got, _, err, _ = skaRunTool(t, c, svc, "benefits", `{"id":"`+unknown+`"}`)
	if got != nil || err == nil || tara.CodeOf(err) != tara.CodeResourceDenied ||
		err.Error() != "resource_denied: not found" {
		t.Errorf("unknown benefit did not return the fixed resource denial")
	}
}

func TestPaymentsPagingAndDetailAgainstFakePortal(t *testing.T) {
	f, c, _, svc := newDataToolSession(t)

	got, subject, err, ran := skaRunTool(t, c, svc, "payments", `{"limit":2}`)
	if err != nil {
		t.Fatalf("payments first page returned an error with code %q", tara.CodeOf(err))
	}
	if !ran || subject.ID != testSubjectCode {
		t.Fatal("payments first page did not run for the verified subject")
	}
	taratest.RequireJSON(t, "payments first page", got,
		`{"items":[`+wantPaymentItem1001+`,`+wantPaymentItem1002+`],"total":3,"offset":0,`+
			`"complete":false,"next_offset":2}`)
	text := taratest.JSONText(t, got)
	requireNoAccountOrMarker(t, "payments first page", text)
	requireDataRequest(t, f, fakeSKAPaymentsPath, url.Values{
		"page": {"0"}, "size": {"2"}, "sort": {paymentSort},
	})

	got, _, err, _ = skaRunTool(t, c, svc, "payments", `{"limit":2,"offset":2}`)
	if err != nil {
		t.Fatalf("payments second page returned an error with code %q", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "payments second page", got,
		`{"items":[`+wantPaymentItem1003+`],"total":3,"offset":2,"complete":true}`)
	requireDataRequest(t, f, fakeSKAPaymentsPath, url.Values{
		"page": {"1"}, "size": {"2"}, "sort": {paymentSort},
	})

	before := len(f.requestsTo(f.origin, http.MethodGet, fakeSKAPaymentsPath))
	got, _, err, _ = skaRunTool(t, c, svc, "payments", `{"limit":2,"offset":1}`)
	if err != nil {
		t.Fatalf("payments unaligned page returned an error with code %q", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "payments unaligned page", got,
		`{"items":[`+wantPaymentItem1002+`,`+wantPaymentItem1003+`],"total":3,`+
			`"offset":1,"complete":true}`)
	recs := f.requestsTo(f.origin, http.MethodGet, fakeSKAPaymentsPath)
	if len(recs) != before+2 {
		t.Fatalf("unaligned page made %d requests, want 2", len(recs)-before)
	}
	for i, wantPage := range []string{"0", "1"} {
		q, parseErr := url.ParseQuery(recs[before+i].Query)
		if parseErr != nil || q.Get("page") != wantPage || q.Get("size") != "2" ||
			q.Get("sort") != paymentSort {
			t.Errorf("unaligned page request %d did not carry the expected page query", i)
		}
	}

	detailPath := fakeSKAPaymentPathBase + fakeSKAPaymentID
	got, _, err, _ = skaRunTool(t, c, svc, "payments", `{"id":"`+fakeSKAPaymentID+`"}`)
	if err != nil {
		t.Fatalf("payments detail returned an error with code %q", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "payments detail", got, wantPaymentDetailJSON)
	text = taratest.JSONText(t, got)
	requireNoAccountOrMarker(t, "payments detail", text)
	if !strings.Contains(text, fakeSKAMaskedValue) {
		t.Errorf("payments detail did not mask the payout account")
	}
	requireDataRequest(t, f, detailPath, nil)

	got, _, err, _ = skaRunTool(t, c, svc, "payments", `{"offset":5,"limit":2}`)
	if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest ||
		err.Error() != "bad_request: offset out of range" {
		t.Errorf("offset past the end did not return the fixed out-of-range refusal")
	}

	unknown := "99999999-9999-4999-8999-999999999999"
	got, _, err, _ = skaRunTool(t, c, svc, "payments", `{"id":"`+unknown+`"}`)
	if got != nil || err == nil || tara.CodeOf(err) != tara.CodeResourceDenied ||
		err.Error() != "resource_denied: not found" {
		t.Errorf("unknown payment did not return the fixed resource denial")
	}
}

func TestDataToolsHTML200AndAccountHidden(t *testing.T) {
	f, c, _, svc := newDataToolSession(t)
	f.SetDataMode(t, "html")

	cases := []struct {
		name string
		tool string
		args string
	}{
		{name: "benefits list", tool: "benefits", args: `{}`},
		{name: "benefit detail", tool: "benefits", args: `{"id":"` + fakeSKABenefitID + `"}`},
		{name: "payments list", tool: "payments", args: `{}`},
		{name: "payment detail", tool: "payments", args: `{"id":"` + fakeSKAPaymentID + `"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err, ran := skaRunTool(t, c, svc, tc.tool, tc.args)
			if err == nil {
				t.Fatalf("%s accepted a 200 HTML answer", tc.tool)
			}
			if !ran {
				t.Fatalf("%s never ran its handler", tc.tool)
			}
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Errorf("%s error code = %q, want %q", tc.tool, tara.CodeOf(err), tara.CodeUpstream)
			}
			if err.Error() != "upstream_failure: unreadable answer" {
				t.Errorf("%s did not give the fixed unreadable answer message", tc.tool)
			}
			requireNoAccountOrMarker(t, tc.tool+" error", err.Error())
			if got != nil {
				t.Errorf("%s returned a result together with an error", tc.tool)
			}
		})
	}
}

func TestDataToolsValidateIDsAndPagingBeforeRequest(t *testing.T) {
	f, c, _, svc := newDataToolSession(t)
	mark := len(f.Requests())

	cases := []struct {
		name string
		tool string
		args string
		want string
	}{
		{name: "benefit traversal id", tool: "benefits", args: `{"id":"../x"}`, want: "bad_request: invalid arguments"},
		{name: "benefit empty id", tool: "benefits", args: `{"id":""}`, want: "bad_request: invalid arguments"},
		{name: "benefit negative offset", tool: "benefits", args: `{"offset":-1}`, want: "bad_request: offset out of range"},
		{name: "benefit id with offset", tool: "benefits", args: `{"id":"` + fakeSKABenefitID + `","offset":1}`, want: "bad_request: invalid arguments"},
		{name: "payment traversal id", tool: "payments", args: `{"id":"../` + fakeSKAPaymentID + `"}`, want: "bad_request: invalid arguments"},
		{name: "payment numeric id", tool: "payments", args: `{"id":"1001"}`, want: "bad_request: invalid arguments"},
		{name: "payment zero id", tool: "payments", args: `{"id":"0"}`, want: "bad_request: invalid arguments"},
		{name: "payment malformed uuid", tool: "payments", args: `{"id":"22222222333344448555666666666661"}`, want: "bad_request: invalid arguments"},
		{name: "payment nonnumeric suffix uuid", tool: "payments", args: `{"id":"22222222-3333-4444-8555-66666666666z"}`, want: "bad_request: invalid arguments"},
		{name: "payment empty id", tool: "payments", args: `{"id":""}`, want: "bad_request: invalid arguments"},
		{name: "payment zero limit", tool: "payments", args: `{"limit":0}`, want: "bad_request: invalid arguments"},
		{name: "payment big limit", tool: "payments", args: `{"limit":26}`, want: "bad_request: invalid arguments"},
		{name: "payment negative offset", tool: "payments", args: `{"offset":-1}`, want: "bad_request: offset out of range"},
		{name: "payment id with offset", tool: "payments", args: `{"id":"` + fakeSKAPaymentID + `","offset":1}`, want: "bad_request: invalid arguments"},
		{name: "payment id with limit", tool: "payments", args: `{"id":"` + fakeSKAPaymentID + `","limit":1}`, want: "bad_request: invalid arguments"},
		{name: "unknown argument", tool: "payments", args: `{"zz_unknown":1}`, want: "bad_request: invalid arguments"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err, _ := skaRunTool(t, c, svc, tc.tool, tc.args)
			if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("%s did not return bad_request", tc.name)
			}
			if err.Error() != tc.want {
				t.Errorf("%s error text = %q, want the approved fixed message", tc.name, err.Error())
			}
			if strings.Contains(err.Error(), fakeSKAAccount) {
				t.Errorf("%s error repeats the account number", tc.name)
			}
		})
	}
	if n := len(f.Requests()); n != mark {
		t.Errorf("invalid arguments sent %d request(s), want 0", n-mark)
	}
}

func namedToolClient(t *testing.T, name string) *taratest.FakeClient {
	t.Helper()
	svc := newTestService()
	requireDeclared(t, svc)
	return taratest.NewToolClient(svc, name, false)
}

func replaceOnce(t *testing.T, body, old, new string) string {
	t.Helper()
	if strings.Count(body, old) != 1 {
		t.Fatal("test fixture does not contain the expected unique text")
	}
	return strings.Replace(body, old, new, 1)
}

func callFakeTool(t *testing.T, tool, args string, answers map[string]string) (any, error) {
	t.Helper()
	fc := namedToolClient(t, tool)
	for endpoint, body := range answers {
		fc.On(endpoint, http.StatusOK, body)
	}
	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	return callTool(t, op, tool, args)
}

func requireUnreadableError(t *testing.T, what string, got any, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s accepted an unrecognized answer", what)
	}
	if tara.CodeOf(err) != tara.CodeUpstream {
		t.Errorf("%s error code = %q, want %q", what, tara.CodeOf(err), tara.CodeUpstream)
	}
	if err.Error() != "upstream_failure: unreadable answer" {
		t.Errorf("%s did not give the fixed unreadable answer message", what)
	}
	if got != nil {
		t.Errorf("%s returned a partial result with its error", what)
	}
	requireNoAccountOrMarker(t, what+" error", err.Error())
}

func TestDataToolsRejectNestedAccountInListedFields(t *testing.T) {
	benefitArgs := `{"id":"` + fakeSKABenefitID + `"}`
	paymentArgs := `{"id":"` + fakeSKAPaymentID + `"}`
	paymentPage := fakeSKAPaymentsPageJSON(0, 2)
	cases := []struct {
		name     string
		tool     string
		args     string
		endpoint string
		body     string
	}{
		{
			name:     "benefit payout bank",
			tool:     "benefits",
			args:     benefitArgs,
			endpoint: "benefit",
			body: replaceOnce(t, fakeSKABenefitDetailJSON,
				`"bank": "TEST BANK"`,
				`"bank": {"accountNumber":"`+fakeSKAAccount+`"}`),
		},
		{
			name:     "benefit decision file name",
			tool:     "benefits",
			args:     benefitArgs,
			endpoint: "benefit",
			body: replaceOnce(t, fakeSKABenefitDetailJSON,
				`"fileName": "decision.pdf"`,
				`"fileName": {"accountNumber":"`+fakeSKAAccount+`"}`),
		},
		{
			name:     "benefit amount container",
			tool:     "benefits",
			args:     `{}`,
			endpoint: "benefits",
			body: replaceOnce(t, fakeSKABenefitsListJSON,
				`"amount": "120.50"`,
				`"amount": {"accountNumber":"`+fakeSKAAccount+`"}`),
		},
		{
			name:     "payment subject names container",
			tool:     "payments",
			args:     paymentArgs,
			endpoint: "payment",
			body: replaceOnce(t, fakeSKAPaymentDetailJSON,
				`"subjectNames": ["MARI MAASIKAS"]`,
				`"subjectNames": [{"accountNumber":"`+fakeSKAAccount+`"}]`),
		},
		{
			name:     "payment subject names null element",
			tool:     "payments",
			args:     paymentArgs,
			endpoint: "payment",
			body: replaceOnce(t, fakeSKAPaymentDetailJSON,
				`"subjectNames": ["MARI MAASIKAS"]`,
				`"subjectNames": [null]`),
		},
		{
			name:     "payment payout amount container",
			tool:     "payments",
			args:     `{"limit":2}`,
			endpoint: "payments",
			body: replaceOnce(t, paymentPage,
				`"payoutAmount":120.5`,
				`"payoutAmount":{"accountNumber":"`+fakeSKAAccount+`"}`),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := callFakeTool(t, tc.tool, tc.args, map[string]string{tc.endpoint: tc.body})
			requireUnreadableError(t, tc.name, got, err)
		})
	}
}

func TestDataToolsRejectUnrecognizedShapes(t *testing.T) {
	benefitArgs := `{"id":"` + fakeSKABenefitID + `"}`
	paymentArgs := `{"id":"` + fakeSKAPaymentID + `"}`
	invalidPaymentIDPage := `{"content":[` +
		strings.Replace(fakeSKAPaymentItems[0],
			`"id":"22222222-3333-4444-8555-666666666661"`, `"id":"../x"`, 1) +
		`],"totalElements":1,"totalPages":1}`
	missingPaymentDetails := `{"id":"22222222-3333-4444-8555-666666666661","payoutDate":"2026-02-15","totalPayableAmount":1,` +
		`"canceled":false,"closingInfo":{"closed":false,"closingTime":null},` +
		`"confirmedDate":null,"personName":"MARI MAASIKAS","receiverId":123456}`
	cases := []struct {
		name     string
		tool     string
		args     string
		endpoint string
		body     string
	}{
		{
			name: "benefit detail JSON error", tool: "benefits", args: benefitArgs,
			endpoint: "benefit", body: `{"detail":"TOPSECRET"}`,
		},
		{
			name: "payment detail JSON error", tool: "payments", args: paymentArgs,
			endpoint: "payment", body: `{"detail":"TOPSECRET"}`,
		},
		{
			name: "benefits list unrelated object", tool: "benefits", args: `{}`,
			endpoint: "benefits", body: `[{"detail":"TOPSECRET"}]`,
		},
		{
			name: "payments list unrelated object", tool: "payments", args: `{}`,
			endpoint: "payments", body: `{"content":[{"foo":"bar"}],"totalElements":1,"totalPages":1}`,
		},
		{
			name: "benefit detail only uuid", tool: "benefits", args: benefitArgs,
			endpoint: "benefit", body: `{"uuid":"` + fakeSKABenefitID + `"}`,
		},
		{
			name: "payment detail only id", tool: "payments", args: paymentArgs,
			endpoint: "payment", body: `{"id":"22222222-3333-4444-8555-666666666661"}`,
		},
		{
			name: "payment detail missing calculation", tool: "payments", args: paymentArgs,
			endpoint: "payment", body: missingPaymentDetails,
		},
		{
			name: "benefits list invalid uuid", tool: "benefits", args: `{}`,
			endpoint: "benefits", body: replaceOnce(t, fakeSKABenefitsListJSON,
				`"uuid": "11111111-2222-4333-8444-555555555555"`,
				`"uuid": "../x"`),
		},
		{
			name: "payments list invalid id", tool: "payments", args: `{"limit":1}`,
			endpoint: "payments", body: invalidPaymentIDPage,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := callFakeTool(t, tc.tool, tc.args, map[string]string{tc.endpoint: tc.body})
			requireUnreadableError(t, tc.name, got, err)
		})
	}
}

func TestDataToolsPreserveNullableFields(t *testing.T) {
	body := fakeSKABenefitDetailJSON
	body = replaceOnce(t, body, `"endOn": "2026-12-31"`, `"endOn": null`)
	body = replaceOnce(t, body, `"documentNumber": "DOC-1"`, `"documentNumber": null`)
	got, err := callFakeTool(t, "benefits", `{"id":"`+fakeSKABenefitID+`"}`,
		map[string]string{"benefit": body})
	if err != nil {
		t.Fatalf("benefits rejected legitimately nullable fields with code %q", tara.CodeOf(err))
	}
	text := taratest.JSONText(t, got)
	if !strings.Contains(text, `"end_on":null`) {
		t.Errorf("benefits detail did not preserve null end_on")
	}
	if !strings.Contains(text, `"document_number":null`) {
		t.Errorf("benefits detail did not preserve null document_number")
	}
}

// schemaAcceptsType reports whether a decoded JSON value kind is allowed by
// the schema's type. An absent type accepts every kind.
func schemaAcceptsType(schema map[string]any, kind string) bool {
	raw, ok := schema["type"]
	if !ok {
		return true
	}
	matches := func(want string) bool {
		return want == kind || want == "number" && kind == "integer"
	}
	switch typ := raw.(type) {
	case string:
		return matches(typ)
	case []any:
		for _, entry := range typ {
			if value, ok := entry.(string); ok && matches(value) {
				return true
			}
		}
	}
	return false
}

func decodedJSONKind(value any) string {
	switch value := value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case float64:
		if value == math.Trunc(value) {
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return "unknown"
	}
}

func requireValueFitsSchema(t *testing.T, path string, schema map[string]any, value any) {
	t.Helper()
	kind := decodedJSONKind(value)
	if !schemaAcceptsType(schema, kind) {
		t.Errorf("%s: value kind %q is not allowed by the output schema", path, kind)
		return
	}
	switch value := value.(type) {
	case map[string]any:
		props, _ := schema["properties"].(map[string]any)
		for name, child := range value {
			childSchema, ok := props[name].(map[string]any)
			if !ok {
				continue
			}
			requireValueFitsSchema(t, path+"."+name, childSchema, child)
		}
	case []any:
		items, ok := schema["items"].(map[string]any)
		if !ok {
			return
		}
		for i, element := range value {
			requireValueFitsSchema(t, fmt.Sprintf("%s[%d]", path, i), items, element)
		}
	}
}

func TestOutputSchemasAcceptNullableFields(t *testing.T) {
	benefitsBody := fakeSKABenefitDetailJSON
	benefitsBody = replaceOnce(t, benefitsBody, `"statusFrom": "2026-01-01"`, `"statusFrom": null`)
	benefitsBody = replaceOnce(t, benefitsBody, `"startOn": "2026-01-01"`, `"startOn": null`)
	benefitsBody = replaceOnce(t, benefitsBody, `"endOn": "2026-12-31"`, `"endOn": null`)
	benefitsBody = replaceOnce(t, benefitsBody,
		`"payoutInfo": {
    "bank": "TEST BANK",
    "owner": "MARI MAASIKAS",
    "value": "EE001234567890123456",
    "unlistedAccount": "EE001234567890123456"
  }`,
		`"payoutInfo": null`)
	paymentsBody := fakeSKAPaymentDetailJSON
	paymentsBody = replaceOnce(t, paymentsBody, `"confirmedDate": "2026-02-10"`, `"confirmedDate": null`)
	paymentsBody = replaceOnce(t, paymentsBody, `"personName": "MARI MAASIKAS"`, `"personName": null`)

	cases := []struct {
		name     string
		tool     string
		args     string
		endpoint string
		body     string
		want     []string
	}{
		{
			name: "benefits detail", tool: "benefits",
			args: `{"id":"` + fakeSKABenefitID + `"}`, endpoint: "benefit", body: benefitsBody,
			want: []string{`"status_from":null`, `"start_on":null`, `"end_on":null`, `"payout_info":null`},
		},
		{
			name: "payments detail", tool: "payments",
			args: `{"id":"` + fakeSKAPaymentID + `"}`, endpoint: "payment", body: paymentsBody,
			want: []string{`"confirmed_date":null`, `"person_name":null`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := callFakeTool(t, tc.tool, tc.args, map[string]string{tc.endpoint: tc.body})
			if err != nil {
				t.Fatalf("%s rejected legitimately nullable fields with code %q", tc.name, tara.CodeOf(err))
			}
			text := taratest.JSONText(t, got)
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("%s did not preserve %s", tc.name, want)
				}
			}
			tool := taratest.ToolNamed(t, newTestService(), tc.tool)
			var schema map[string]any
			if err := json.Unmarshal(tool.OutputSchema, &schema); err != nil {
				t.Fatalf("%s output schema is not a JSON object", tc.name)
			}
			var decoded any
			if err := json.Unmarshal([]byte(text), &decoded); err != nil {
				t.Fatalf("%s result is not valid JSON", tc.name)
			}
			requireValueFitsSchema(t, tc.tool, schema, decoded)
		})
	}
}

func TestPaymentsRejectInconsistentPages(t *testing.T) {
	first := fakeSKAPaymentItems[0]
	second := fakeSKAPaymentItems[1]
	cases := []struct {
		name string
		body string
	}{
		{
			name: "excess rows",
			body: `{"content":[` + first + `,` + second + `],"totalElements":1,"totalPages":1}`,
		},
		{
			name: "short nonfinal page",
			body: `{"content":[` + first + `],"totalElements":3,"totalPages":2}`,
		},
		{
			name: "inconsistent page count too high",
			body: `{"content":[` + first + `,` + second + `],"totalElements":3,"totalPages":5}`,
		},
		{
			name: "inconsistent page count zero",
			body: `{"content":[` + first + `,` + second + `],"totalElements":3,"totalPages":0}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, c, _, svc := newDataToolSession(t)
			f.SetPaymentsPageBody(t, tc.body)
			got, _, err, ran := skaRunTool(t, c, svc, "payments", `{"limit":2}`)
			if !ran {
				t.Fatal("payments never ran its handler")
			}
			requireUnreadableError(t, tc.name, got, err)
		})
	}
}

func TestPaymentsValidEndOffset(t *testing.T) {
	f, c, _, svc := newDataToolSession(t)
	got, _, err, ran := skaRunTool(t, c, svc, "payments", `{"limit":2,"offset":3}`)
	if err != nil {
		t.Fatalf("payments end offset returned an error with code %q", tara.CodeOf(err))
	}
	if !ran {
		t.Fatal("payments end offset never ran its handler")
	}
	taratest.RequireJSON(t, "payments end offset", got,
		`{"items":[],"total":3,"offset":3,"complete":true}`)
	requireDataRequest(t, f, fakeSKAPaymentsPath, url.Values{
		"page": {"1"}, "size": {"2"}, "sort": {paymentSort},
	})
}

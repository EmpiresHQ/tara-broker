package rahvastikuregister

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

const (
	residenceTestID        int64 = 201
	residenceOtherID       int64 = 202
	residenceFileMarker          = "RESIDENCE-FILE-MARKER"
	residenceApplicantCode       = "50001010002"
	residencePersonTwoCode       = "51001010003"
	residenceSyntheticAddr       = "Synthetic Street 1, Tallinn"
)

func residenceWaitingEntry(id int64, typ string) string {
	return fmt.Sprintf(`{"applicationId":%d,"applicationType":%q,"safe":"WAITING-SAFE"}`, id, typ)
}

func residenceWaitingBody(entries ...string) string {
	return `{"applications":[],"applicationsWaitingForApproval":[` +
		strings.Join(entries, ",") + `],"documentApplications":[]}`
}

func residenceDetailBody(id int64) string {
	return fmt.Sprintf(`{
		"applicationId": %d,
		"applicationStatus": "6",
		"address": %q,
		"applicant": {"code":%q,"firstName":"JUKU","lastName":"MAASIKAS","valid":true},
		"authority": "Synthetic Authority",
		"cancelDate": null,
		"deletable": false,
		"hasSigned": false,
		"peopleRequiringApproval": [
			{"code":%q,"firstName":"JUKU","lastName":"MAASIKAS","valid":true,"files":[{"name":"file.pdf","content":%q}]},
			{"code":%q,"firstName":"KADI","lastName":"MAASIKAS","valid":true,"files":[]}
		]
	}`, id, residenceSyntheticAddr, residenceApplicantCode, residenceApplicantCode, residenceFileMarker, residencePersonTwoCode)
}

func newAnswerResidenceConsentTool(t *testing.T, write bool) (*Service, *taratest.FakeClient) {
	t.Helper()
	svc := newTestService()
	requireDeclared(t, svc)
	return svc, taratest.NewToolClient(svc, answerResidenceConsentTool, write)
}

func residenceToolOp(fc *taratest.FakeClient) *tara.Op {
	actor := tara.Actor{ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF"}
	return &tara.Op{Client: fc, Subject: actor, Principal: actor}
}

func residenceArgs(id int64, action string) string {
	encoded, _ := json.Marshal(map[string]any{"application_id": id, "action": action})
	return string(encoded)
}

func callResidencePreview(t *testing.T, svc *Service, fc *taratest.FakeClient, args string) (any, *tara.Op, error) {
	t.Helper()
	chosen := taratest.ToolNamed(t, svc, answerResidenceConsentTool)
	op := residenceToolOp(fc)
	got, err := chosen.Handler(context.Background(), op, json.RawMessage(args))
	return got, op, err
}

func callResidenceDispatch(t *testing.T, svc *Service, fc *taratest.FakeClient, args string) (any, error) {
	t.Helper()
	chosen := taratest.ToolNamed(t, svc, answerResidenceConsentTool)
	op := residenceToolOp(fc)
	if _, err := chosen.Handler(context.Background(), op, json.RawMessage(args)); err != nil {
		return nil, err
	}
	return chosen.Dispatch(context.Background(), op, json.RawMessage(args))
}

func residenceWriteRequests(fc *taratest.FakeClient) []tara.Request {
	var out []tara.Request
	for _, req := range fc.Requests() {
		if req.Endpoint == residenceConfirmEndpoint || req.Endpoint == residenceCancelEndpoint {
			out = append(out, req)
		}
	}
	return out
}

func TestAnswerResidenceConsentAgreeAndRefuse(t *testing.T) {
	for _, tc := range []struct {
		name       string
		action     string
		endpoint   string
		method     string
		pathPrefix string
		body       string
	}{
		{"agree", residenceActionAgree, residenceConfirmEndpoint, "PUT", "/api/application/residence/confirm/", residenceConfirmBody},
		{"refuse", residenceActionRefuse, residenceCancelEndpoint, "DELETE", "/api/application/residence/cancel/", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := residenceArgs(residenceTestID, tc.action)
			svc, fc := newAnswerResidenceConsentTool(t, false)
			fc.On("account", 200, taratest.Testdata(t, "account.json"))
			fc.On(residenceApplicationsEndpoint, 200, residenceWaitingBody(residenceWaitingEntry(residenceTestID, "A01")))
			fc.On(residenceDetailEndpoint, 200, residenceDetailBody(residenceTestID))

			got, op, err := callResidencePreview(t, svc, fc, args)
			if err != nil {
				t.Fatalf("preview returned error code %q", tara.CodeOf(err))
			}
			if op.Action != tc.action {
				t.Fatalf("preview action = %q, want %q", op.Action, tc.action)
			}
			pv, ok := got.(service.Preview)
			if !ok {
				t.Fatalf("preview returned %T, want service.Preview", got)
			}
			p, ok := pv.Preview.(residenceConsentPreview)
			if !ok {
				t.Fatalf("preview value is %T, want residenceConsentPreview", pv.Preview)
			}
			if p.Action != tc.action || p.ApplicationID != residenceTestID || p.ApplicationType != "A01" ||
				p.Address != residenceSyntheticAddr || p.ApplicationStatus != "in review" {
				t.Fatal("preview does not name the chosen application action, address and status")
			}
			if !strings.Contains(strings.ToLower(p.LegalNotice), "legal act") {
				t.Fatal("preview does not say the answer is a legal act")
			}
			if p.Applicant.Code != residenceApplicantCode || p.Applicant.FirstName != "JUKU" ||
				p.Applicant.LastName != "MAASIKAS" || !p.Applicant.Valid {
				t.Fatal("preview does not name the applicant")
			}
			if len(p.People) != 2 || p.People[0].Code != residenceApplicantCode ||
				p.People[1].Code != residencePersonTwoCode || p.People[1].FirstName != "KADI" {
				t.Fatal("preview does not name the people requiring approval")
			}
			if p.Request.Method != tc.method || p.Request.Path != tc.pathPrefix+fmt.Sprint(residenceTestID) {
				t.Fatal("preview does not show exactly which request would be sent")
			}
			if string(p.Request.Body) != tc.body {
				t.Fatalf("preview request body = %q, want %q", p.Request.Body, tc.body)
			}
			encoded, _ := json.Marshal(pv.Preview)
			state := string(pv.State)
			for _, text := range []string{string(encoded), state} {
				if len(text) == 0 {
					t.Fatal("preview or private state is empty")
				}
				if strings.Contains(text, residenceFileMarker) || strings.Contains(text, `"files"`) {
					t.Fatal("preview or private state exposed files")
				}
			}
			if len(pv.State) == 0 {
				t.Fatal("preview has no private state")
			}
			if len(residenceWriteRequests(fc)) != 0 {
				t.Fatal("preview sent a write")
			}
			if len(fc.Refused()) != 0 {
				t.Fatal("preview made a refused request")
			}
			requireEndpoints(t, "preview", fc, "account", residenceApplicationsEndpoint, residenceDetailEndpoint)

			dsvc, dfc := newAnswerResidenceConsentTool(t, true)
			dfc.On("account", 200, taratest.Testdata(t, "account.json"))
			dfc.On(residenceApplicationsEndpoint, 200, residenceWaitingBody(residenceWaitingEntry(residenceTestID, "A01")))
			dfc.On(residenceDetailEndpoint, 200, residenceDetailBody(residenceTestID))
			dfc.On(tc.endpoint, 200, `{"invented":"PORTAL-MARKER"}`)
			result, err := callResidenceDispatch(t, dsvc, dfc, args)
			if err != nil {
				t.Fatalf("dispatch returned error code %q", tara.CodeOf(err))
			}
			wr, ok := result.(service.WriteResult)
			if !ok || wr.Status != "accepted" || wr.State != nil {
				t.Fatalf("dispatch result = %#v, want accepted with no state", result)
			}
			writes := residenceWriteRequests(dfc)
			if len(writes) != 1 {
				t.Fatalf("dispatch sent %d write(s), want 1", len(writes))
			}
			req := writes[0]
			if req.Endpoint != tc.endpoint || req.PathArgs["id"] != fmt.Sprint(residenceTestID) {
				t.Fatal("write request did not target the chosen application id")
			}
			if req.Header.Get("Accept") != acceptJSON {
				t.Fatal("write request did not carry Accept: application/json")
			}
			if tc.action == residenceActionAgree {
				if req.Header.Get("Content-Type") != acceptJSON || string(req.Body) != residenceConfirmBody {
					t.Fatal("agree request did not send exactly the page's JSON body")
				}
			} else {
				if req.Header.Get("Content-Type") != "" || len(req.Body) != 0 {
					t.Fatal("refuse request did not send a bodyless DELETE")
				}
			}
			if len(dfc.Refused()) != 0 {
				t.Fatal("dispatch made a refused request")
			}
			requireEndpoints(t, "dispatch", dfc,
				"account", residenceApplicationsEndpoint, residenceDetailEndpoint, tc.endpoint)
		})
	}
}

func TestAnswerResidenceConsentRefusalsMakeNoWrites(t *testing.T) {
	args := residenceArgs(residenceTestID, residenceActionAgree)
	cases := []struct {
		name         string
		waiting      string
		detail       string
		wantErr      error
		wantCode     tara.Code
		wantReqs     []string
		detailCalled bool
	}{
		{
			name:     "non-A01 type",
			waiting:  residenceWaitingBody(residenceWaitingEntry(residenceTestID, "A02")),
			wantErr:  errResidenceType,
			wantCode: tara.CodeBadRequest,
			wantReqs: []string{"account", residenceApplicationsEndpoint},
		},
		{
			name:     "id not in list",
			waiting:  residenceWaitingBody(residenceWaitingEntry(residenceOtherID, "A01")),
			wantErr:  errResidenceTarget,
			wantCode: tara.CodeBadRequest,
			wantReqs: []string{"account", residenceApplicationsEndpoint},
		},
		{
			name: "duplicate rows",
			waiting: residenceWaitingBody(
				residenceWaitingEntry(residenceTestID, "A01"),
				residenceWaitingEntry(residenceTestID, "A01")),
			wantErr:  errResidenceTarget,
			wantCode: tara.CodeBadRequest,
			wantReqs: []string{"account", residenceApplicationsEndpoint},
		},
		{
			name:         "mismatched detail id",
			waiting:      residenceWaitingBody(residenceWaitingEntry(residenceTestID, "A01")),
			detail:       residenceDetailBody(residenceOtherID),
			wantErr:      errResidenceDetailMismatch,
			wantCode:     tara.CodeBadRequest,
			wantReqs:     []string{"account", residenceApplicationsEndpoint, residenceDetailEndpoint},
			detailCalled: true,
		},
		{
			name:     "waiting entry missing id",
			waiting:  `{"applicationsWaitingForApproval":[{"applicationType":"A01"}]}`,
			wantErr:  errResidenceUnreadable,
			wantCode: tara.CodeUpstream,
			wantReqs: []string{"account", residenceApplicationsEndpoint},
		},
		{
			name:     "waiting entry missing type",
			waiting:  `{"applicationsWaitingForApproval":[{"applicationId":201}]}`,
			wantErr:  errResidenceUnreadable,
			wantCode: tara.CodeUpstream,
			wantReqs: []string{"account", residenceApplicationsEndpoint},
		},
		{
			name:     "waiting entry string id",
			waiting:  `{"applicationsWaitingForApproval":[{"applicationId":"201","applicationType":"A01"}]}`,
			wantErr:  errResidenceUnreadable,
			wantCode: tara.CodeUpstream,
			wantReqs: []string{"account", residenceApplicationsEndpoint},
		},
		{
			name:     "waiting array missing",
			waiting:  `{"applications":[],"documentApplications":[]}`,
			wantErr:  errResidenceUnreadable,
			wantCode: tara.CodeUpstream,
			wantReqs: []string{"account", residenceApplicationsEndpoint},
		},
		{
			name:     "waiting array null",
			waiting:  `{"applicationsWaitingForApproval":null}`,
			wantErr:  errResidenceUnreadable,
			wantCode: tara.CodeUpstream,
			wantReqs: []string{"account", residenceApplicationsEndpoint},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, fc := newAnswerResidenceConsentTool(t, false)
			fc.On("account", 200, taratest.Testdata(t, "account.json"))
			fc.On(residenceApplicationsEndpoint, 200, tc.waiting)
			if tc.detailCalled {
				fc.On(residenceDetailEndpoint, 200, tc.detail)
			}
			got, _, err := callResidencePreview(t, svc, fc, args)
			if got != nil || err == nil || err.Error() != tc.wantErr.Error() || tara.CodeOf(err) != tc.wantCode {
				t.Fatalf("%s gave %v (code %q), want %q", tc.name, err, tara.CodeOf(err), tc.wantErr.Error())
			}
			if len(residenceWriteRequests(fc)) != 0 {
				t.Fatal("a refused call sent a write")
			}
			requireEndpoints(t, tc.name, fc, tc.wantReqs...)
		})
	}
}

func TestAnswerResidenceConsentMalformedDetailFailsClearly(t *testing.T) {
	base := residenceDetailBody(residenceTestID)
	blankApplicant := `"applicant": {"code":"` + residenceApplicantCode +
		`","firstName":"","lastName":"","valid":true}`
	spaceApplicant := `"applicant": {"code":"` + residenceApplicantCode +
		`","firstName":"   ","lastName":"   ","valid":true}`
	originalApplicant := `"applicant": {"code":"` + residenceApplicantCode +
		`","firstName":"JUKU","lastName":"MAASIKAS","valid":true}`
	blankPerson := `{"code":"` + residencePersonTwoCode +
		`","firstName":"","lastName":"","valid":true,"files":[]}`
	spacePerson := `{"code":"` + residencePersonTwoCode +
		`","firstName":"   ","lastName":"   ","valid":true,"files":[]}`
	originalPerson := `{"code":"` + residencePersonTwoCode +
		`","firstName":"KADI","lastName":"MAASIKAS","valid":true,"files":[]}`
	cases := map[string]string{
		"top array":              `[]`,
		"missing applicationId":  strings.Replace(base, `"applicationId": 201,`, ``, 1),
		"string applicationId":   strings.Replace(base, `"applicationId": 201`, `"applicationId": "201"`, 1),
		"missing status":         strings.Replace(base, `"applicationStatus": "6",`, ``, 1),
		"empty status":           strings.Replace(base, `"applicationStatus": "6"`, `"applicationStatus": ""`, 1),
		"status number":          strings.Replace(base, `"applicationStatus": "6"`, `"applicationStatus": 6`, 1),
		"missing address":        strings.Replace(base, `"address": "`+residenceSyntheticAddr+`",`, ``, 1),
		"empty address":          strings.Replace(base, `"address": "`+residenceSyntheticAddr+`"`, `"address": ""`, 1),
		"whitespace address":     strings.Replace(base, `"address": "`+residenceSyntheticAddr+`"`, `"address": "   "`, 1),
		"address number":         strings.Replace(base, `"address": "`+residenceSyntheticAddr+`"`, `"address": 1`, 1),
		"missing applicant":      strings.Replace(base, originalApplicant+`,`, ``, 1),
		"blank applicant names":  strings.Replace(base, originalApplicant, blankApplicant, 1),
		"space applicant names":  strings.Replace(base, originalApplicant, spaceApplicant, 1),
		"applicant missing code": strings.Replace(base, `"code":"`+residenceApplicantCode+`",`, ``, 1),
		"applicant invalid bool": strings.Replace(base, `"valid":true`, `"valid":"yes"`, 1),
		"missing authority":      strings.Replace(base, `"authority": "Synthetic Authority",`, ``, 1),
		"missing cancelDate":     strings.Replace(base, `"cancelDate": null,`, ``, 1),
		"bad cancelDate":         strings.Replace(base, `"cancelDate": null`, `"cancelDate": {}`, 1),
		"missing deletable":      strings.Replace(base, `"deletable": false,`, ``, 1),
		"missing hasSigned":      strings.Replace(base, `"hasSigned": false,`, ``, 1),
		"missing people":         strings.Replace(base, `"peopleRequiringApproval": [`, `"peopleRequiringApprovalX": [`, 1),
		"people string":          strings.Replace(base, `"peopleRequiringApproval": [`, `"peopleRequiringApproval": "x", "x": [`, 1),
		"person missing code":    strings.Replace(base, `"code":"`+residencePersonTwoCode+`",`, ``, 1),
		"person missing files":   strings.Replace(base, `,"files":[]`, ``, 1),
		"person files not array": strings.Replace(base, `"files":[]`, `"files":null`, 1),
		"blank person names":     strings.Replace(base, originalPerson, blankPerson, 1),
		"space person names":     strings.Replace(base, originalPerson, spacePerson, 1),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			svc, fc := newAnswerResidenceConsentTool(t, false)
			fc.On("account", 200, taratest.Testdata(t, "account.json"))
			fc.On(residenceApplicationsEndpoint, 200, residenceWaitingBody(residenceWaitingEntry(residenceTestID, "A01")))
			fc.On(residenceDetailEndpoint, 200, body)
			got, _, err := callResidencePreview(t, svc, fc,
				residenceArgs(residenceTestID, residenceActionAgree))
			if got != nil || err == nil || err.Error() != errResidenceUnreadable.Error() ||
				tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("%s gave %v (code %q), want unreadable", name, err, tara.CodeOf(err))
			}
			if strings.Contains(err.Error(), testMarker) || strings.Contains(err.Error(), residenceFileMarker) {
				t.Fatal("error repeated the portal body")
			}
			if len(residenceWriteRequests(fc)) != 0 {
				t.Fatal("malformed detail sent a write")
			}
			requireEndpoints(t, name, fc, "account", residenceApplicationsEndpoint, residenceDetailEndpoint)
		})
	}
}

func TestAnswerResidenceConsentChecksAndSwitch(t *testing.T) {
	t.Run("data-check role checked first", func(t *testing.T) {
		svc, fc := newAnswerResidenceConsentTool(t, false)
		fc.On("account", 200, taratest.Testdata(t, "account.restricted.json"))
		got, _, err := callResidencePreview(t, svc, fc,
			residenceArgs(residenceTestID, residenceActionAgree))
		if got != nil || err == nil || err.Error() != errDataCheckRequired.Error() {
			t.Fatalf("data-check role gave %v, want the fixed refusal", err)
		}
		requireEndpoints(t, "data-check role", fc, "account")
	})

	t.Run("invalid arguments make no request", func(t *testing.T) {
		for _, args := range []string{
			`{}`,
			`{"application_id":201}`,
			`{"action":"agree"}`,
			`{"application_id":0,"action":"agree"}`,
			`{"application_id":-1,"action":"agree"}`,
			`{"application_id":"201","action":"agree"}`,
			`{"application_id":201,"action":"maybe"}`,
			`{"application_id":201,"action":"agree","extra":1}`,
			`{"application_id":201,"action":null}`,
		} {
			svc, fc := newAnswerResidenceConsentTool(t, false)
			got, _, err := callResidencePreview(t, svc, fc, args)
			if got != nil || err == nil || err.Error() != errResidenceArgs.Error() ||
				tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("invalid args gave %v (code %q), want bad_request", err, tara.CodeOf(err))
			}
			requireEndpoints(t, "invalid args", fc)
		}
	})

	t.Run("switching agree to refuse after preview refuses without write", func(t *testing.T) {
		svc, fc := newAnswerResidenceConsentTool(t, true)
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On(residenceApplicationsEndpoint, 200, residenceWaitingBody(residenceWaitingEntry(residenceTestID, "A01")))
		fc.On(residenceDetailEndpoint, 200, residenceDetailBody(residenceTestID))
		fc.On(residenceConfirmEndpoint, 200, `{}`)
		fc.On(residenceCancelEndpoint, 200, `{}`)
		chosen := taratest.ToolNamed(t, svc, answerResidenceConsentTool)
		op := residenceToolOp(fc)
		previewArgs := residenceArgs(residenceTestID, residenceActionAgree)
		if _, err := chosen.Handler(context.Background(), op, json.RawMessage(previewArgs)); err != nil {
			t.Fatalf("preview returned error code %q", tara.CodeOf(err))
		}
		result, err := chosen.Dispatch(context.Background(), op,
			json.RawMessage(residenceArgs(residenceTestID, residenceActionRefuse)))
		if result != nil || err == nil || err.Error() != errResidencePlan.Error() {
			t.Fatalf("switched dispatch gave %v (code %q), want a refusal", result, tara.CodeOf(err))
		}
		if len(residenceWriteRequests(fc)) != 0 {
			t.Fatal("switching the action after preview sent a write")
		}
	})
}

func TestAnswerResidenceConsentStateTracksWaitingAndDetail(t *testing.T) {
	waiting := residenceWaitingBody(residenceWaitingEntry(residenceTestID, "A01"))
	detail := residenceDetailBody(residenceTestID)
	stateFor := func(t *testing.T, waitingBody, detailBody string) []byte {
		t.Helper()
		svc, fc := newAnswerResidenceConsentTool(t, false)
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On(residenceApplicationsEndpoint, 200, waitingBody)
		fc.On(residenceDetailEndpoint, 200, detailBody)
		got, _, err := callResidencePreview(t, svc, fc,
			residenceArgs(residenceTestID, residenceActionAgree))
		if err != nil {
			t.Fatalf("preview returned error %v (code %q)", err, tara.CodeOf(err))
		}
		return append([]byte(nil), got.(service.Preview).State...)
	}
	base := stateFor(t, waiting, detail)
	changedEntry := strings.TrimSuffix(residenceWaitingEntry(residenceTestID, "A01"), "}") + `,"extra":"changed"}`
	for name, changed := range map[string][2]string{
		"waiting entry":  {residenceWaitingBody(changedEntry), detail},
		"applicant name": {waiting, strings.Replace(detail, `"firstName":"JUKU"`, `"firstName":"JUKU2"`, 1)},
		"applicant code": {waiting, strings.Replace(detail, `"code":"`+residenceApplicantCode+`"`, `"code":"50001010009"`, 1)},
		"address":        {waiting, strings.Replace(detail, residenceSyntheticAddr, "Synthetic Street 2, Tallinn", 1)},
		"status":         {waiting, strings.Replace(detail, `"applicationStatus": "6"`, `"applicationStatus": "7"`, 1)},
		"person name":    {waiting, strings.Replace(detail, `"firstName":"KADI"`, `"firstName":"KADI2"`, 1)},
	} {
		t.Run(name, func(t *testing.T) {
			changedWaiting, changedDetail := changed[0], changed[1]
			if string(stateFor(t, changedWaiting, changedDetail)) == string(base) {
				t.Fatalf("private state did not change when %s changed", name)
			}
		})
	}
	t.Run("files do not enter state", func(t *testing.T) {
		other := strings.Replace(detail, residenceFileMarker, "OTHER-FILE-MARKER", 1)
		if string(stateFor(t, waiting, other)) != string(base) {
			t.Fatal("private state changed when only an ignored file changed")
		}
	})
}

func TestAnswerResidenceConsentDispatchResultsAndUnclearDelivery(t *testing.T) {
	waiting := residenceWaitingBody(residenceWaitingEntry(residenceTestID, "A01"))
	detail := residenceDetailBody(residenceTestID)
	newDispatch := func(t *testing.T, action string) (*Service, *taratest.FakeClient) {
		t.Helper()
		svc, fc := newAnswerResidenceConsentTool(t, true)
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On(residenceApplicationsEndpoint, 200, waiting)
		fc.On(residenceDetailEndpoint, 200, detail)
		return svc, fc
	}
	writeEndpoint := func(action string) string {
		if action == residenceActionAgree {
			return residenceConfirmEndpoint
		}
		return residenceCancelEndpoint
	}

	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"json 200", 200, `{"invented":"PORTAL-MARKER"}`},
		{"empty 204", 204, ""},
		{"non-json 200", 200, `PORTAL-MARKER`},
	} {
		t.Run("accepted "+tc.name, func(t *testing.T) {
			svc, fc := newDispatch(t, residenceActionAgree)
			fc.On(residenceConfirmEndpoint, tc.status, tc.body)
			result, err := callResidenceDispatch(t, svc, fc,
				residenceArgs(residenceTestID, residenceActionAgree))
			if err != nil {
				t.Fatalf("%s returned error code %q, want accepted", tc.name, tara.CodeOf(err))
			}
			wr, ok := result.(service.WriteResult)
			if !ok || wr.Status != "accepted" || wr.State != nil {
				t.Fatalf("%s result = %#v, want accepted with no state", tc.name, result)
			}
			if len(residenceWriteRequests(fc)) != 1 {
				t.Fatal("accepted write did not send exactly one write")
			}
		})
	}

	t.Run("403 is maybe expired with one write", func(t *testing.T) {
		svc, fc := newDispatch(t, residenceActionRefuse)
		fc.On(residenceCancelEndpoint, 403, `PORTAL-MARKER`)
		result, err := callResidenceDispatch(t, svc, fc,
			residenceArgs(residenceTestID, residenceActionRefuse))
		if result != nil || !errors.Is(err, tara.ErrMaybeExpired) {
			t.Fatalf("403 gave %v (code %q), want maybe expired", err, tara.CodeOf(err))
		}
		if len(residenceWriteRequests(fc)) != 1 {
			t.Fatal("403 did not follow exactly one write")
		}
	})

	t.Run("4xx refusal is fixed and has no portal text", func(t *testing.T) {
		svc, fc := newDispatch(t, residenceActionAgree)
		fc.On(residenceConfirmEndpoint, 400, `{"customCode":4711,"message":"PORTAL-MARKER"}`)
		result, err := callResidenceDispatch(t, svc, fc,
			residenceArgs(residenceTestID, residenceActionAgree))
		if result != nil || err == nil || err.Error() != errResidenceRefused.Error() ||
			tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Fatalf("4xx gave %v (code %q), want fixed refusal", err, tara.CodeOf(err))
		}
		if strings.Contains(err.Error(), "PORTAL-MARKER") || strings.Contains(err.Error(), "4711") {
			t.Fatal("refusal repeated portal error text or number")
		}
		if len(residenceWriteRequests(fc)) != 1 {
			t.Fatal("4xx did not follow exactly one write")
		}
	})

	for _, tc := range []struct {
		name  string
		spoil func(*taratest.FakeClient)
	}{
		{"lost transport", func(fc *taratest.FakeClient) { fc.FailTransport(residenceConfirmEndpoint) }},
		{"500", func(fc *taratest.FakeClient) { fc.On(residenceConfirmEndpoint, 500, "PORTAL-MARKER") }},
	} {
		t.Run("unclear delivery "+tc.name, func(t *testing.T) {
			svc, fc := newDispatch(t, residenceActionAgree)
			fc.On(residenceConfirmEndpoint, 200, `{}`)
			tc.spoil(fc)
			result, err := callResidenceDispatch(t, svc, fc,
				residenceArgs(residenceTestID, residenceActionAgree))
			if result != nil || err == nil || err.Error() != errResidenceUnknown.Error() ||
				tara.CodeOf(err) != tara.CodeDeliveryUnknown {
				t.Fatalf("%s gave %v (code %q), want fixed delivery_unknown", tc.name, err, tara.CodeOf(err))
			}
			if strings.Contains(err.Error(), "PORTAL-MARKER") {
				t.Fatal("unclear delivery repeated portal text")
			}
			if len(residenceWriteRequests(fc)) != 1 {
				t.Fatal("unclear delivery repeated or lost the single write")
			}
			requireEndpoints(t, tc.name, fc,
				"account", residenceApplicationsEndpoint, residenceDetailEndpoint, writeEndpoint(residenceActionAgree))
		})
	}
}

func TestAnswerResidenceConsentToolDeclaration(t *testing.T) {
	svc := newTestService()
	tool := taratest.ToolNamed(t, svc, answerResidenceConsentTool)
	if !tool.Write || !tool.Confirmed || tool.Handler == nil || tool.Dispatch == nil {
		t.Fatal("answer_residence_consent is not a confirmed write tool with Handler and Dispatch")
	}
	want := []string{"preview", residenceActionAgree, residenceActionRefuse}
	if len(tool.Actions) != len(want) {
		t.Fatalf("answer_residence_consent actions = %v, want %v", tool.Actions, want)
	}
	for i := range want {
		if tool.Actions[i] != want[i] {
			t.Fatalf("answer_residence_consent actions = %v, want %v", tool.Actions, want)
		}
	}
}

func TestValidateResidenceConfirmBody(t *testing.T) {
	if err := validateResidenceConfirmBody([]byte(residenceConfirmBody)); err != nil {
		t.Fatalf("exact page body was refused: %v", err)
	}
	for _, body := range []string{
		``,
		`{}`,
		`{"observe":"other"}`,
		`{"observe":"response","extra":true}`,
		`{"observe":"response","observe":"response"}`,
		`{"observe":"response"} `,
		`null`,
		`[]`,
	} {
		if err := validateResidenceConfirmBody([]byte(body)); err == nil {
			t.Fatalf("validator accepted %q", body)
		}
	}
}

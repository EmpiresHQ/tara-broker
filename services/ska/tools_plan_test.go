package ska

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

func planClient(t *testing.T, write bool) *taratest.FakeClient {
	t.Helper()
	svc := newTestService()
	requireDeclared(t, svc)
	return taratest.NewToolClient(svc, planToolName, write)
}

func planPreviewAnswers(fc *taratest.FakeClient) {
	fc.On("child_leave_planning", 200, fakeSKAAllowancePlanningJSON)
	fc.On("child_leave_meta", 200, fakeSKAChildLeaveMetaJSON)
	fc.On("child_leave_accounts", 200, fakeSKAChildLeaveAccountsJSON)
	fc.On("child_leave_employers", 200, fakeSKAChildLeaveEmployersJSON)
}

func TestPlanChildLeaveChoicesAndPreview(t *testing.T) {
	t.Run("choices show suffixes and employer list only", func(t *testing.T) {
		fc := planClient(t, false)
		planPreviewAnswers(fc)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName,
			`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05"}`)
		if err != nil {
			t.Fatalf("choices returned an error with code %q", tara.CodeOf(err))
		}
		choices, ok := got.(service.Choices)
		if !ok {
			t.Fatalf("choices returned %T, want service.Choices", got)
		}
		payload, ok := choices.Choices.(planChildLeaveChoices)
		if !ok {
			t.Fatalf("choices payload is %T, want planChildLeaveChoices", choices.Choices)
		}
		if len(payload.AccountSuffixes) != 2 || payload.AccountSuffixes[0] != "3456" ||
			payload.AccountSuffixes[1] != "7654" {
			t.Errorf("account suffixes = %v, want [3456 7654]", payload.AccountSuffixes)
		}
		if len(payload.Employers) != 3 || payload.Employers[0].RegistryCode != "12345678" ||
			payload.Employers[0].Name != "SYNTHETIC EMPLOYER ONE" {
			t.Errorf("employer choices = %+v", payload.Employers)
		}
		if !payload.EmployerListReadable {
			t.Error("employer list reported unreadable, want readable")
		}
		text := taratest.JSONText(t, choices)
		if strings.Contains(text, "EE001234567890123456") || strings.Contains(text, "EE009876543210987654") {
			t.Error("choices exposed a full account number")
		}
		if op.Action != "" {
			t.Errorf("choices set action %q, want empty", op.Action)
		}
		reqs := fc.Requests()
		if len(reqs) != 4 {
			t.Fatalf("choices made %d request(s), want four reads", len(reqs))
		}
		for _, req := range reqs {
			if req.Endpoint == "child_leave_plan" {
				t.Error("choices sent the plan POST")
			}
			if len(req.Query) > 0 && req.Endpoint != "child_leave_meta" {
				t.Errorf("choices sent query %v to %s", req.Query, req.Endpoint)
			}
			requireSKARequest(t, "choices read "+req.Endpoint, req)
		}
	})

	t.Run("named account and stated empty employers returns preview", func(t *testing.T) {
		fc := planClient(t, false)
		planPreviewAnswers(fc)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName,
			`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",`+
				`"account_suffix":"3456","employers":[]}`)
		if err != nil {
			t.Fatalf("preview returned an error with code %q", tara.CodeOf(err))
		}
		p, ok := got.(service.Preview)
		if !ok {
			t.Fatalf("preview returned %T, want service.Preview", got)
		}
		pv, ok := p.Preview.(planChildLeavePreview)
		if !ok {
			t.Fatalf("preview payload is %T", p.Preview)
		}
		if pv.Action != planToolName || pv.AllowanceType != "CHILD_LEAVE" ||
			pv.ChildID != "50001010002" || pv.ChildName != "JURI MAASIKAS" ||
			pv.StartOn != "2026-06-01" || pv.EndOn != "2026-06-05" || pv.Days != 5 ||
			pv.AccountLastFour != "3456" || len(pv.Employers) != 0 || !pv.EmployerListReadable {
			t.Errorf("preview = %+v", pv)
		}
		if !strings.Contains(pv.Note, "No employer") {
			t.Errorf("empty-employer preview note = %q, want no message notice", pv.Note)
		}
		if len(p.State) == 0 {
			t.Fatal("preview has no private state")
		}
		if !strings.Contains(string(p.State), `"account":"EE001234567890123456"`) {
			t.Error("private state does not bind the full chosen account")
		}
		publicText := taratest.JSONText(t, pv)
		if strings.Contains(publicText, "EE001234567890123456") {
			t.Error("public preview exposed the full account number")
		}
		if op.Action != actionPlan {
			t.Errorf("preview action = %q, want %q", op.Action, actionPlan)
		}
		if len(fc.Requests()) != 4 {
			t.Fatalf("preview made %d request(s), want four reads", len(fc.Requests()))
		}
	})

	t.Run("named employers preview full addresses and portal names", func(t *testing.T) {
		fc := planClient(t, false)
		planPreviewAnswers(fc)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName,
			`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",`+
				`"account_suffix":"3456","employers":[{`+
				`"registry_code":"12345678","email":"owner.one@example.invalid"},`+
				`{"registry_code":"11112222","email":"owner.three@example.invalid"}]}`)
		if err != nil {
			t.Fatalf("preview returned an error with code %q", tara.CodeOf(err))
		}
		pv := got.(service.Preview).Preview.(planChildLeavePreview)
		if len(pv.Employers) != 2 {
			t.Fatalf("preview has %d employer(s), want 2", len(pv.Employers))
		}
		if pv.Employers[0].RegistryCode != "12345678" ||
			pv.Employers[0].Name != "SYNTHETIC EMPLOYER ONE" ||
			pv.Employers[0].Email != "owner.one@example.invalid" ||
			pv.Employers[1].RegistryCode != "11112222" ||
			pv.Employers[1].Name != "SYNTHETIC EMPLOYER THREE" ||
			pv.Employers[1].Email != "owner.three@example.invalid" {
			t.Errorf("preview employers = %+v", pv.Employers)
		}
		if !strings.Contains(pv.Note, "board will send") {
			t.Errorf("named preview note = %q", pv.Note)
		}
	})

	t.Run("employers not stated needs choice even with one account", func(t *testing.T) {
		fc := planClient(t, false)
		planPreviewAnswers(fc)
		fc.On("child_leave_accounts", 200, `["EE001234567890123456"]`)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName,
			`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05"}`)
		if err != nil {
			t.Fatalf("choices returned error code %q", tara.CodeOf(err))
		}
		choices, ok := got.(service.Choices)
		if !ok {
			t.Fatalf("result = %T, want service.Choices", got)
		}
		payload := choices.Choices.(planChildLeaveChoices)
		if len(payload.AccountSuffixes) != 0 {
			t.Errorf("auto account still offered suffixes %v", payload.AccountSuffixes)
		}
		if len(payload.Employers) != 3 {
			t.Errorf("choices have %d employers, want 3", len(payload.Employers))
		}
	})

	t.Run("auto account when only one exists and employers named", func(t *testing.T) {
		fc := planClient(t, false)
		planPreviewAnswers(fc)
		fc.On("child_leave_accounts", 200, `["EE001234567890123456"]`)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName,
			`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",`+
				`"employers":[{"registry_code":"12345678","email":"owner.one@example.invalid"}]}`)
		if err != nil {
			t.Fatalf("auto-account preview returned error code %q", tara.CodeOf(err))
		}
		pv := got.(service.Preview).Preview.(planChildLeavePreview)
		if pv.AccountLastFour != "3456" {
			t.Errorf("auto account last four = %q, want 3456", pv.AccountLastFour)
		}
	})

	t.Run("unreadable employer list permits only no-message plan and says so", func(t *testing.T) {
		fc := planClient(t, false)
		planPreviewAnswers(fc)
		fc.On("child_leave_employers", 400, "<html>"+testMarker+"</html>")
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName,
			`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",`+
				`"account_suffix":"3456","employers":[]}`)
		if err != nil {
			t.Fatalf("unreadable-list empty plan returned error code %q", tara.CodeOf(err))
		}
		pv := got.(service.Preview).Preview.(planChildLeavePreview)
		if pv.EmployerListReadable || len(pv.Employers) != 0 {
			t.Errorf("preview = %+v, want unreadable list and no employers", pv)
		}
		if !strings.Contains(pv.Note, "could not be read") || !strings.Contains(pv.Note, "without a message") {
			t.Errorf("preview note = %q, want unreadable-list notice", pv.Note)
		}
		text := taratest.JSONText(t, pv)
		requireNoText(t, "unreadable list preview", text, testMarker)
	})

	t.Run("unreadable employer list refuses any named employer", func(t *testing.T) {
		fc := planClient(t, false)
		planPreviewAnswers(fc)
		fc.On("child_leave_employers", 400, "<html>"+testMarker+"</html>")
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName,
			`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",`+
				`"account_suffix":"3456","employers":[{"registry_code":"12345678","email":"owner@example.invalid"}]}`)
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("named employer with unreadable list gave result %v error %v, want upstream", got, err)
		}
		requireNoText(t, "unreadable list refusal", err.Error(), testMarker)
	})

	t.Run("unknown or duplicate employer refuses whole request", func(t *testing.T) {
		for _, tc := range []struct{ name, employers string }{
			{name: "unknown code with known code",
				employers: `[{"registry_code":"12345678","email":"owner@example.invalid"},` +
					`{"registry_code":"99999999","email":"other@example.invalid"}]`},
			{name: "duplicate code",
				employers: `[{"registry_code":"12345678","email":"owner@example.invalid"},` +
					`{"registry_code":"12345678","email":"other@example.invalid"}]`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fc := planClient(t, false)
				planPreviewAnswers(fc)
				op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
				args := `{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",` +
					`"account_suffix":"3456","employers":` + tc.employers + `}`
				got, err := callTool(t, op, planToolName, args)
				if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
					t.Fatalf("args gave result %v error %v, want bad_request", got, err)
				}
				if op.Action != "" {
					t.Errorf("refused preview set action %q", op.Action)
				}
			})
		}
	})

	t.Run("missing employer email parsed as blank refused before requests", func(t *testing.T) {
		fc := planClient(t, false)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName,
			`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",`+
				`"account_suffix":"3456","employers":[{"registry_code":"12345678"}]}`)
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("missing email gave result %v error %v, want bad_request", got, err)
		}
		if len(fc.Requests()) != 0 {
			t.Errorf("missing email sent %d request(s), want 0", len(fc.Requests()))
		}
	})
}

func TestPlanChildLeavePlanningAndChildValidation(t *testing.T) {
	t.Run("tool-scoped client reads planning", func(t *testing.T) {
		fc := planClient(t, false)
		planPreviewAnswers(fc)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		if _, err := callTool(t, op, planToolName,
			`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",`+
				`"account_suffix":"3456","employers":[]}`); err != nil {
			t.Fatalf("plan-scoped client failed with code %q", tara.CodeOf(err))
		}
		reqs := fc.Requests()
		if len(reqs) == 0 || reqs[0].Endpoint != "child_leave_planning" {
			t.Fatalf("first request is not child_leave_planning")
		}
		if len(fc.Refused()) != 0 {
			t.Fatalf("plan-scoped client made %d refused request(s)", len(fc.Refused()))
		}
	})

	t.Run("leave_days-scoped client cannot read planning", func(t *testing.T) {
		svc := newTestService()
		requireDeclared(t, svc)
		fc := taratest.NewToolClient(svc, "leave_days", false)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName,
			`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",`+
				`"account_suffix":"3456","employers":[]}`)
		if got != nil || err == nil {
			t.Fatalf("leave_days-scoped client read planning, want refusal")
		}
	})

	t.Run("foreign child refused before any child request", func(t *testing.T) {
		fc := planClient(t, false)
		fc.On("child_leave_planning", 200, fakeSKAAllowancePlanningJSON)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName,
			`{"child_id":"50999999999","start_on":"2026-06-01","end_on":"2026-06-05",`+
				`"account_suffix":"3456","employers":[]}`)
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("foreign child gave result %v error %v, want bad_request", got, err)
		}
		reqs := fc.Requests()
		if len(reqs) != 1 || reqs[0].Endpoint != "child_leave_planning" {
			t.Fatalf("foreign child made %d request(s), want only planning lookup", len(reqs))
		}
	})

	t.Run("customerPlanningAllowed false refused before child request", func(t *testing.T) {
		fc := planClient(t, false)
		body := strings.Replace(fakeSKAAllowancePlanningJSON,
			`"customerPlanningAllowed": true`, `"customerPlanningAllowed": false`, 1)
		fc.On("child_leave_planning", 200, body)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName,
			`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",`+
				`"account_suffix":"3456","employers":[]}`)
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Fatalf("false planning flag gave result %v error %v, want resource_denied", got, err)
		}
		if reqs := fc.Requests(); len(reqs) != 1 || reqs[0].Endpoint != "child_leave_planning" {
			t.Fatalf("false planning flag made %d request(s), want only planning lookup", len(reqs))
		}
	})

	t.Run("missing customerPlanningAllowed refused as unreadable", func(t *testing.T) {
		fc := planClient(t, false)
		body := strings.Replace(fakeSKAAllowancePlanningJSON,
			`  "customerPlanningAllowed": true,`+"\n", "", 1)
		fc.On("child_leave_planning", 200, body)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName,
			`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",`+
				`"account_suffix":"3456","employers":[]}`)
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("missing planning flag gave result %v error %v, want upstream", got, err)
		}
		if reqs := fc.Requests(); len(reqs) != 1 || reqs[0].Endpoint != "child_leave_planning" {
			t.Fatalf("missing planning flag made %d request(s), want only planning lookup", len(reqs))
		}
	})
}

func TestPlanChildLeaveDatesAndAccounts(t *testing.T) {
	cases := []struct {
		name string
		args string
	}{
		{name: "start before range", args: `"start_on":"2025-12-31","end_on":"2026-01-05"`},
		{name: "end after range", args: `"start_on":"2026-12-30","end_on":"2027-01-01"`},
		{name: "disabled date inside", args: `"start_on":"2026-06-10","end_on":"2026-06-20"`},
		{name: "single disabled date", args: `"start_on":"2026-07-01","end_on":"2026-07-01"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := planClient(t, false)
			planPreviewAnswers(fc)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			args := `{"child_id":"50001010002",` + tc.args +
				`,"account_suffix":"3456","employers":[]}`
			got, err := callTool(t, op, planToolName, args)
			if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("bad dates gave result %v error %v, want bad_request", got, err)
			}
			for _, req := range fc.Requests() {
				if req.Endpoint == "child_leave_plan" {
					t.Error("bad dates reached the write endpoint")
				}
			}
		})
	}

	t.Run("reversed dates refused before requests", func(t *testing.T) {
		fc := planClient(t, false)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName,
			`{"child_id":"50001010002","start_on":"2026-06-05","end_on":"2026-06-01",`+
				`"account_suffix":"3456","employers":[]}`)
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("reversed dates gave result %v error %v, want bad_request", got, err)
		}
		if len(fc.Requests()) != 0 {
			t.Errorf("reversed dates sent %d request(s), want 0", len(fc.Requests()))
		}
	})

	t.Run("ambiguous suffix refused", func(t *testing.T) {
		fc := planClient(t, false)
		planPreviewAnswers(fc)
		fc.On("child_leave_accounts", 200,
			`["EE001111111111001234","EE002222222222001234"]`)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName,
			`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",`+
				`"account_suffix":"1234","employers":[]}`)
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("ambiguous suffix gave result %v error %v, want bad_request", got, err)
		}
		for _, req := range fc.Requests() {
			if req.Endpoint == "child_leave_plan" {
				t.Error("ambiguous suffix reached the write endpoint")
			}
		}
	})

	t.Run("stale suffix with single different account refused", func(t *testing.T) {
		fc := planClient(t, false)
		planPreviewAnswers(fc)
		fc.On("child_leave_accounts", 200, `["EE009876543210987654"]`)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName,
			`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",`+
				`"account_suffix":"3456","employers":[]}`)
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("stale suffix gave result %v error %v, want bad_request", got, err)
		}
	})

	t.Run("no account refused", func(t *testing.T) {
		fc := planClient(t, false)
		planPreviewAnswers(fc)
		fc.On("child_leave_accounts", 200, `[]`)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName,
			`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",`+
				`"employers":[]}`)
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("no account gave result %v error %v, want bad_request", got, err)
		}
	})

	t.Run("suffix omitted with several accounts returns choices", func(t *testing.T) {
		fc := planClient(t, false)
		planPreviewAnswers(fc)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName,
			`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",`+
				`"employers":[]}`)
		if err != nil {
			t.Fatalf("choices returned error code %q", tara.CodeOf(err))
		}
		choices, ok := got.(service.Choices)
		if !ok {
			t.Fatalf("result = %T, want service.Choices", got)
		}
		payload := choices.Choices.(planChildLeaveChoices)
		if len(payload.AccountSuffixes) != 2 {
			t.Fatalf("choices account suffixes = %v", payload.AccountSuffixes)
		}
	})
}

func TestPlanChildLeaveDispatchBodyAndErrors(t *testing.T) {
	t.Run("dispatch sends exact body without receiverId", func(t *testing.T) {
		fc := planClient(t, true)
		planPreviewAnswers(fc)
		fc.On("child_leave_plan", 202, "")
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		args := `{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",` +
			`"account_suffix":"3456","employers":[{"registry_code":"12345678","email":"owner@example.invalid"}]}`
		if _, err := callTool(t, op, planToolName, args); err != nil {
			t.Fatalf("preview failed with code %q", tara.CodeOf(err))
		}
		tool := taratest.ToolNamed(t, newTestService(), planToolName)
		got, err := tool.Dispatch(t.Context(), op, json.RawMessage(args))
		if err != nil {
			t.Fatalf("dispatch returned error code %q", tara.CodeOf(err))
		}
		result, ok := got.(service.WriteResult)
		if !ok || result.Status != "accepted" || result.State != nil {
			t.Fatalf("dispatch result = %#v, want accepted without state", got)
		}
		if op.Action != actionPlan {
			t.Errorf("dispatch action = %q, want %q", op.Action, actionPlan)
		}
		reqs := fc.Requests()
		last := reqs[len(reqs)-1]
		if last.Endpoint != "child_leave_plan" {
			t.Fatalf("last request = %q, want child_leave_plan", last.Endpoint)
		}
		if last.Header.Get("Content-Type") != acceptJSON || last.Header.Get("Accept") != acceptJSON {
			t.Errorf("write headers = %v, want Accept and Content-Type application/json", last.Header)
		}
		want := `{"period":{"startOn":"2026-06-01","endOn":"2026-06-05"},` +
			`"allowanceType":"CHILD_LEAVE","receiverIban":"EE001234567890123456",` +
			`"subjectId":"50001010002","employers":[{"registryCode":"12345678",` +
			`"name":"SYNTHETIC EMPLOYER ONE","email":"owner@example.invalid"}]}`
		if string(last.Body) != want {
			t.Errorf("body = %s, want %s", last.Body, want)
		}
	})

	t.Run("dispatch without prepared preview refused", func(t *testing.T) {
		fc := planClient(t, true)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		tool := taratest.ToolNamed(t, newTestService(), planToolName)
		got, err := tool.Dispatch(t.Context(), op, json.RawMessage(
			`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",`+
				`"account_suffix":"3456","employers":[]}`))
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("dispatch without preview gave result %v error %v, want bad_request", got, err)
		}
		if len(fc.Requests()) != 0 {
			t.Errorf("dispatch without preview sent %d request(s), want 0", len(fc.Requests()))
		}
	})

	t.Run("lost write becomes portal delivery unknown without repeat", func(t *testing.T) {
		fc := planClient(t, true)
		planPreviewAnswers(fc)
		fc.FailTransport("child_leave_plan")
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		args := `{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",` +
			`"account_suffix":"3456","employers":[]}`
		if _, err := callTool(t, op, planToolName, args); err != nil {
			t.Fatalf("preview failed with code %q", tara.CodeOf(err))
		}
		tool := taratest.ToolNamed(t, newTestService(), planToolName)
		got, err := tool.Dispatch(t.Context(), op, json.RawMessage(args))
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeDeliveryUnknown ||
			err.Error() != "delivery_unknown: "+tara.PortalUnknownMessage {
			t.Fatalf("lost write gave result %v error %v, want fixed portal delivery_unknown", got, err)
		}
		writes := 0
		for _, req := range fc.Requests() {
			if req.Endpoint == "child_leave_plan" {
				writes++
			}
		}
		if writes != 1 {
			t.Errorf("lost write sent %d write request(s), want 1", writes)
		}
	})
}

func TestPlanChildLeaveStateCoversRelevantChanges(t *testing.T) {
	baseArgs := `{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",` +
		`"account_suffix":"3456","employers":[` +
		`{"registry_code":"12345678","email":"owner.one@example.invalid"}]}`
	previewState := func(t *testing.T, answers func(*taratest.FakeClient)) string {
		t.Helper()
		fc := planClient(t, false)
		planPreviewAnswers(fc)
		if answers != nil {
			fc.On("child_leave_planning", 200, fakeSKAAllowancePlanningJSON)
			fc.On("child_leave_meta", 200, fakeSKAChildLeaveMetaJSON)
			fc.On("child_leave_accounts", 200, fakeSKAChildLeaveAccountsJSON)
			fc.On("child_leave_employers", 200, fakeSKAChildLeaveEmployersJSON)
			answers(fc)
		}
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName, baseArgs)
		if err != nil {
			t.Fatalf("preview failed with code %q", tara.CodeOf(err))
		}
		return string(got.(service.Preview).State)
	}
	base := previewState(t, nil)
	changes := []struct {
		name    string
		answers func(*taratest.FakeClient)
	}{
		{name: "planning child entry", answers: func(fc *taratest.FakeClient) {
			fc.On("child_leave_planning", 200, strings.Replace(fakeSKAAllowancePlanningJSON,
				`"unusedDays": 120`, `"unusedDays": 119`, 1))
		}},
		{name: "planning limits", answers: func(fc *taratest.FakeClient) {
			fc.On("child_leave_meta", 200, strings.Replace(fakeSKAChildLeaveMetaJSON,
				`"plannedDays": 10`, `"plannedDays": 11`, 1))
		}},
		{name: "chosen account full value same suffix", answers: func(fc *taratest.FakeClient) {
			fc.On("child_leave_accounts", 200,
				`["EE001234567890003456","EE009876543210987654"]`)
		}},
		{name: "portal employer name", answers: func(fc *taratest.FakeClient) {
			fc.On("child_leave_employers", 200, strings.Replace(
				fakeSKAChildLeaveEmployersJSON, "SYNTHETIC EMPLOYER ONE", "SYNTHETIC EMPLOYER CHANGED", 1))
		}},
	}
	for _, tc := range changes {
		t.Run(tc.name+" changes private state", func(t *testing.T) {
			if got := previewState(t, tc.answers); got == base {
				t.Errorf("preview state did not change when %s changed", tc.name)
			}
		})
	}
	t.Run("employer address changes private state", func(t *testing.T) {
		fc := planClient(t, false)
		planPreviewAnswers(fc)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		changedArgs := strings.Replace(baseArgs, "owner.one@example.invalid", "owner.changed@example.invalid", 1)
		got, err := callTool(t, op, planToolName, changedArgs)
		if err != nil {
			t.Fatalf("preview failed with code %q", tara.CodeOf(err))
		}
		if string(got.(service.Preview).State) == base {
			t.Error("preview state did not include the employer address")
		}
	})
}

func TestPlanChildLeaveBodyValidator(t *testing.T) {
	valid := `{"period":{"startOn":"2026-06-01","endOn":"2026-06-05"},"allowanceType":"CHILD_LEAVE",` +
		`"receiverIban":"EE001234567890123456","subjectId":"50001010002",` +
		`"employers":[{"registryCode":"12345678","name":"SYNTHETIC EMPLOYER ONE",` +
		`"email":"owner@example.invalid"}]}`
	if err := validatePlanChildLeaveBody([]byte(valid)); err != nil {
		t.Error("valid body refused")
	}
	emptyEmployers := strings.Replace(valid,
		`[{"registryCode":"12345678","name":"SYNTHETIC EMPLOYER ONE","email":"owner@example.invalid"}]`,
		`[]`, 1)
	if err := validatePlanChildLeaveBody([]byte(emptyEmployers)); err != nil {
		t.Error("valid body with empty employers refused")
	}
	bad := []string{
		`{}`,
		`{"period":{"startOn":"2026-06-01","endOn":"2026-06-05"},"allowanceType":"CHILD_ALLOWANCE",` +
			`"receiverIban":"EE001234567890123456","subjectId":"50001010002","employers":[]}`,
		`{"period":{"startOn":"2026-06-05","endOn":"2026-06-01"},"allowanceType":"CHILD_LEAVE",` +
			`"receiverIban":"EE001234567890123456","subjectId":"50001010002","employers":[]}`,
		`{"period":{"startOn":"2026-06-01","endOn":"2026-06-05"},"allowanceType":"CHILD_LEAVE",` +
			`"receiverId":"123","receiverIban":"EE001234567890123456","subjectId":"50001010002","employers":[]}`,
		`{"period":{"startOn":"2026-06-01","endOn":"2026-06-05"},"allowanceType":"CHILD_LEAVE",` +
			`"receiverIban":"EE001234567890123456","subjectId":"50001010002","employers":null}`,
		`{"period":{"startOn":"2026-06-01","endOn":"2026-06-05"},"allowanceType":"CHILD_LEAVE",` +
			`"receiverIban":"EE001234567890123456","subjectId":"50001010002","employers":[` +
			`{"registryCode":"12345678","name":"A","email":"a@example.invalid"},` +
			`{"registryCode":"12345678","name":"B","email":"b@example.invalid"}]}`,
		`{"period":{"startOn":"2026-06-01","endOn":"2026-06-05"},"allowanceType":"CHILD_LEAVE",` +
			`"receiverIban":"EE001234567890123456","subjectId":"50001010002","employers":[` +
			`{"registryCode":"12345678","name":"A"}]}`,
		valid + ` {}`,
		`not json`,
	}
	for _, body := range bad {
		if err := validatePlanChildLeaveBody([]byte(body)); err == nil {
			t.Errorf("validator accepted invalid plan body")
		}
	}
}

func TestPlanChildLeaveArgumentRefusalsSendNothing(t *testing.T) {
	cases := []string{
		`{"zz_unknown":1}`,
		`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05"}` + `,` + `"account_suffix":"345"}`,
		`{"child_id":"50001010002","start_on":"2026-06-31","end_on":"2026-06-05","employers":[]}`,
		`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",` +
			`"employers":[{"registry_code":"12345678","email":" "}]}`,
		`{"child_id":"","start_on":"2026-06-01","end_on":"2026-06-05","employers":[]}`,
	}
	for _, args := range cases {
		fc := planClient(t, false)
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, planToolName, args)
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("args gave result %v error %v, want bad_request", got, err)
		}
		if len(fc.Requests()) != 0 || len(fc.Refused()) != 0 {
			t.Errorf("refused args made requests=%d refused=%d, want 0 and 0",
				len(fc.Requests()), len(fc.Refused()))
		}
		if errors.Is(err, tara.ErrMaybeExpired) {
			t.Error("argument refusal became expiry")
		}
	}
}

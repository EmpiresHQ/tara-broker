package ska

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/writecheck"
)

func newPlanSession(t *testing.T, configure func(*skaFake)) (*skaFake, *Service, *tara.Core, *store.Store) {
	t.Helper()
	return newInquirySession(t, configure)
}

func runPlanPreview(t *testing.T, c *tara.Core, svc *Service, args string) (any, error) {
	t.Helper()
	tool, ok := service.FindTool(svc.Tools(), planToolName)
	if !ok || tool.Handler == nil {
		t.Fatal("plan_child_leave is not declared")
	}
	result, _, err := c.Run(context.Background(), svc.Name(), "", tara.RunHooks{
		ToolName:  planToolName,
		Write:     true,
		Confirmed: true,
		Confirm:   func(tara.Actor, tara.Actor, any) (bool, error) { return false, nil },
		Dispatch:  func(context.Context, *tara.Op) (any, error) { return nil, errInvalidArguments },
	}, func(ctx context.Context, op *tara.Op) (any, error) {
		return tool.Handler(ctx, op, json.RawMessage(args))
	})
	return result, err
}

func planArgs(t *testing.T, fields map[string]any) string {
	t.Helper()
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal("cannot encode plan test arguments")
	}
	return string(encoded)
}

type planWritecheckCase struct {
	args          string
	outcome       string
	status        string
	wantMutations int
	action        string
	marker        string
	between       func()
}

type planWriteEnv struct {
	f    *skaFake
	svc  *Service
	core *tara.Core
	st   *store.Store
}

func newPlanWriteEnv(t *testing.T, configure func(*skaFake)) *planWriteEnv {
	t.Helper()
	f, svc, c, st := newPlanSession(t, configure)
	return &planWriteEnv{f: f, svc: svc, core: c, st: st}
}

func requirePlanWritecheck(t *testing.T, env *planWriteEnv, tc planWritecheckCase) {
	t.Helper()
	writecheck.Check(t, writecheck.Case{
		Plugin:        env.svc,
		Broker:        env.core,
		Store:         env.st,
		Clock:         env.f.clock,
		PrincipalID:   testSubjectCode,
		Tool:          planToolName,
		OtherTool:     "whoami",
		Args:          tc.args,
		Outcome:       tc.outcome,
		Status:        tc.status,
		Marker:        tc.marker,
		Mutations:     func() int { return len(env.f.PlanWrites()) },
		WantMutations: tc.wantMutations,
		Action:        tc.action,
		Between:       tc.between,
	})
}

func planningJSONWithChildID(id string) string {
	return strings.Replace(fakeSKAAllowancePlanningJSON, `"50001010002"`, `"`+id+`"`, 1)
}

func requirePlanPOSTHeaders(t *testing.T, f *skaFake) []skaRecordedRequest {
	t.Helper()
	recs := f.requestsTo(f.origin, http.MethodPost, fakeSKAChildLeavePlanPath)
	for _, rec := range recs {
		if rec.Header.Get("Accept") != acceptJSON || rec.Header.Get("Content-Type") != acceptJSON {
			t.Errorf("plan POST headers = %q / %q, want application/json for both",
				rec.Header.Get("Accept"), rec.Header.Get("Content-Type"))
		}
		if rec.Header.Get(csrfHeader) != fakeSKACSRFValue {
			t.Errorf("plan POST X-XSRF-TOKEN = %q, want the synthetic CSRF value", rec.Header.Get(csrfHeader))
		}
		if rec.Header.Get("Represented-Id") != "" {
			t.Error("plan POST carried Represented-Id")
		}
		found := false
		for _, ck := range skaCookies(rec) {
			if ck.Name == csrfCookie && ck.Value == fakeSKACSRFValue {
				found = true
			}
		}
		if !found {
			t.Error("plan POST did not carry the XSRF-TOKEN cookie")
		}
	}
	for _, rec := range f.Requests() {
		if rec.Method == http.MethodGet && rec.Origin == f.origin && rec.Header.Get(csrfHeader) != "" {
			t.Errorf("GET %s carried X-XSRF-TOKEN, want none", rec.Path)
		}
	}
	return recs
}

func TestPlanLocalFakePreviewChoicesAndSend(t *testing.T) {
	t.Run("choices then preview would send nothing", func(t *testing.T) {
		f, svc, c, _ := newPlanSession(t, nil)
		choicesResult, err := runPlanPreview(t, c, svc,
			`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05"}`)
		if err != nil {
			t.Fatalf("choices returned error code %q", tara.CodeOf(err))
		}
		choices, ok := choicesResult.(service.Choices)
		if !ok {
			t.Fatalf("choices returned %T, want service.Choices", choicesResult)
		}
		text := taratestText(choices)
		if !strings.Contains(text, `"account_suffixes":["3456","7654"]`) {
			t.Errorf("choices missing only account suffixes: %s", text)
		}
		if strings.Contains(text, "EE001234567890123456") || strings.Contains(text, "EE009876543210987654") {
			t.Error("choices exposed a full account number")
		}
		if !strings.Contains(text, `"registry_code":"12345678"`) ||
			!strings.Contains(text, `"name":"SYNTHETIC EMPLOYER ONE"`) {
			t.Error("choices missing employer names and registry codes")
		}
		if len(f.PlanWrites()) != 0 {
			t.Fatal("choices sent a plan write")
		}

		previewResult, err := runPlanPreview(t, c, svc, planArgs(t, map[string]any{
			"child_id":       "50001010002",
			"start_on":       "2026-06-01",
			"end_on":         "2026-06-05",
			"account_suffix": "3456",
			"employers": []map[string]any{
				{"registry_code": "12345678", "email": "owner.one@example.invalid"},
				{"registry_code": "11112222", "email": "owner.three@example.invalid"},
			},
		}))
		if err != nil {
			t.Fatalf("preview returned error code %q", tara.CodeOf(err))
		}
		pv := previewResult.(service.Preview).Preview.(planChildLeavePreview)
		if pv.ChildID != "50001010002" || pv.ChildName != "JURI MAASIKAS" ||
			pv.StartOn != "2026-06-01" || pv.EndOn != "2026-06-05" || pv.Days != 5 ||
			pv.AccountLastFour != "3456" || len(pv.Employers) != 2 ||
			pv.Employers[0].Name != "SYNTHETIC EMPLOYER ONE" ||
			pv.Employers[0].Email != "owner.one@example.invalid" ||
			pv.Employers[1].Name != "SYNTHETIC EMPLOYER THREE" ||
			pv.Employers[1].Email != "owner.three@example.invalid" {
			t.Errorf("preview = %+v", pv)
		}
		if strings.Contains(taratestText(pv), "EE001234567890123456") {
			t.Error("preview exposed the full account number")
		}
		if len(f.PlanWrites()) != 0 {
			t.Fatal("preview sent a plan write")
		}
		for _, rec := range f.Requests() {
			if rec.Origin == f.origin && rec.Method == http.MethodPost {
				t.Errorf("preview sent POST %s", rec.Path)
			}
			if rec.Origin == f.origin && rec.Path == fakeSKAChildLeaveEmployersPath &&
				rec.Query != "" {
				t.Errorf("self employer lookup sent query %q, want none", rec.Query)
			}
		}
		for _, rec := range f.requestsTo(f.origin, http.MethodGet, fakeSKAChildLeaveMetaPath) {
			if rec.Query != "subjectId=50001010002" {
				t.Errorf("meta query = %q, want subjectId=50001010002", rec.Query)
			}
		}
	})

	t.Run("send named employers through writecheck", func(t *testing.T) {
		env := newPlanWriteEnv(t, nil)
		const marker = "SYNTHETIC-PLAN-EMPLOYER-MARKER-7f3a"
		args := planArgs(t, map[string]any{
			"child_id":       "50001010002",
			"start_on":       "2026-06-01",
			"end_on":         "2026-06-05",
			"account_suffix": "3456",
			"employers": []map[string]any{
				{"registry_code": "12345678", "email": "owner." + marker + "@example.invalid"},
				{"registry_code": "11112222", "email": "owner2." + marker + "@example.invalid"},
			},
		})
		requirePlanWritecheck(t, env, planWritecheckCase{
			args: args, outcome: "ok", status: "accepted", wantMutations: 1,
			action: actionPlan, marker: marker,
		})
		writes := env.f.PlanWrites()
		if len(writes) != 1 {
			t.Fatalf("plan wrote %d time(s), want 1", len(writes))
		}
		want := `{"period":{"startOn":"2026-06-01","endOn":"2026-06-05"},` +
			`"allowanceType":"CHILD_LEAVE","receiverIban":"EE001234567890123456",` +
			`"subjectId":"50001010002","employers":[` +
			`{"registryCode":"12345678","name":"SYNTHETIC EMPLOYER ONE","email":"owner.` + marker + `@example.invalid"},` +
			`{"registryCode":"11112222","name":"SYNTHETIC EMPLOYER THREE","email":"owner2.` + marker + `@example.invalid"}]}`
		if writes[0].Body != want {
			t.Errorf("plan body = %s, want %s", writes[0].Body, want)
		}
		if recs := requirePlanPOSTHeaders(t, env.f); len(recs) != 1 {
			t.Errorf("plan sent %d POST(s), want 1", len(recs))
		}
	})

	t.Run("no employer named sends empty employers list", func(t *testing.T) {
		env := newPlanWriteEnv(t, nil)
		const marker = "SYNTHETIC-PLAN-NO-EMPLOYER-MARKER-4b6e"
		env.f.SetPathResponse(t, fakeSKAAllowancePlanningPath, http.StatusOK, planningJSONWithChildID(marker))
		args := planArgs(t, map[string]any{
			"child_id":       marker,
			"start_on":       "2026-06-01",
			"end_on":         "2026-06-05",
			"account_suffix": "3456",
			"employers":      []map[string]any{},
		})
		requirePlanWritecheck(t, env, planWritecheckCase{
			args: args, outcome: "ok", status: "accepted", wantMutations: 1,
			action: actionPlan, marker: marker,
		})
		writes := env.f.PlanWrites()
		if len(writes) != 1 || !strings.Contains(writes[0].Body, `"employers":[]`) {
			t.Fatalf("empty-employer plan wrote %+v, want employers []", writes)
		}
	})

	t.Run("unreadable employer list with empty employers sends no message", func(t *testing.T) {
		env := newPlanWriteEnv(t, func(f *skaFake) {
			f.SetPathResponse(t, fakeSKAChildLeaveEmployersPath, http.StatusBadRequest,
				"<html>SYNTHETIC-MARKER-LIST</html>")
		})
		const marker = "SYNTHETIC-PLAN-UNREADABLE-LIST-MARKER-5d7f"
		env.f.SetPathResponse(t, fakeSKAAllowancePlanningPath, http.StatusOK, planningJSONWithChildID(marker))
		args := planArgs(t, map[string]any{
			"child_id":       marker,
			"start_on":       "2026-06-01",
			"end_on":         "2026-06-05",
			"account_suffix": "3456",
			"employers":      []map[string]any{},
		})
		requirePlanWritecheck(t, env, planWritecheckCase{
			args: args, outcome: "ok", status: "accepted", wantMutations: 1,
			action: actionPlan, marker: marker,
		})
		writes := env.f.PlanWrites()
		if len(writes) != 1 || !strings.Contains(writes[0].Body, `"employers":[]`) {
			t.Fatalf("unreadable-list empty plan wrote %+v, want employers []", writes)
		}
		if strings.Contains(writes[0].Body, "SYNTHETIC-MARKER-LIST") {
			t.Error("plan body repeated the unreadable list body")
		}
	})
}

func TestPlanLocalFakeRangeAndDisabledDates(t *testing.T) {
	f, svc, c, _ := newPlanSession(t, nil)
	badPeriods := []map[string]any{
		{"start_on": "2025-12-31", "end_on": "2026-01-05"},
		{"start_on": "2026-12-30", "end_on": "2027-01-01"},
		{"start_on": "2026-06-10", "end_on": "2026-06-20"},
		{"start_on": "2026-07-01", "end_on": "2026-07-01"},
	}
	for _, period := range badPeriods {
		args := planArgs(t, map[string]any{
			"child_id":       "50001010002",
			"start_on":       period["start_on"],
			"end_on":         period["end_on"],
			"account_suffix": "3456",
			"employers":      []map[string]any{},
		})
		got, err := runPlanPreview(t, c, svc, args)
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("period %v gave result %v error %v, want bad_request", period, got, err)
		}
	}
	if len(f.PlanWrites()) != 0 {
		t.Fatal("bad periods sent a plan write")
	}
}

func TestPlanLocalFakeAccountSelectionAndChanges(t *testing.T) {
	t.Run("auto uses the only account", func(t *testing.T) {
		env := newPlanWriteEnv(t, func(f *skaFake) {
			f.SetPathResponse(t, fakeSKAChildLeaveAccountsPath, http.StatusOK,
				`["EE001234567890123456"]`)
		})
		const marker = "SYNTHETIC-PLAN-AUTO-ACCOUNT-MARKER-9c2d"
		env.f.SetPathResponse(t, fakeSKAAllowancePlanningPath, http.StatusOK, planningJSONWithChildID(marker))
		args := planArgs(t, map[string]any{
			"child_id":  marker,
			"start_on":  "2026-06-01",
			"end_on":    "2026-06-05",
			"employers": []map[string]any{},
		})
		requirePlanWritecheck(t, env, planWritecheckCase{
			args: args, outcome: "ok", status: "accepted", wantMutations: 1,
			action: actionPlan, marker: marker,
		})
		writes := env.f.PlanWrites()
		if len(writes) != 1 || !strings.Contains(writes[0].Body, `"receiverIban":"EE001234567890123456"`) {
			t.Fatalf("auto-account plan wrote %+v, want the only account", writes)
		}
	})

	t.Run("stale suffix with one different account left refused", func(t *testing.T) {
		env := newPlanWriteEnv(t, nil)
		const marker = "SYNTHETIC-PLAN-STALE-SUFFIX-MARKER-6a1f"
		env.f.SetPathResponse(t, fakeSKAAllowancePlanningPath, http.StatusOK, planningJSONWithChildID(marker))
		args := planArgs(t, map[string]any{
			"child_id":       marker,
			"start_on":       "2026-06-01",
			"end_on":         "2026-06-05",
			"account_suffix": "3456",
			"employers":      []map[string]any{},
		})
		requirePlanWritecheck(t, env, planWritecheckCase{
			args: args, outcome: string(tara.CodeBadRequest), wantMutations: 0,
			action: "", marker: marker,
			between: func() {
				env.f.SetPathResponse(t, fakeSKAChildLeaveAccountsPath, http.StatusOK,
					`["EE009876543210987654"]`)
			},
		})
		if len(env.f.PlanWrites()) != 0 {
			t.Fatal("stale suffix confirmed a write")
		}
	})

	t.Run("account replaced with same suffix after preview refused", func(t *testing.T) {
		env := newPlanWriteEnv(t, nil)
		const marker = "SYNTHETIC-PLAN-SAME-SUFFIX-MARKER-2b4d"
		args := planArgs(t, map[string]any{
			"child_id":       "50001010002",
			"start_on":       "2026-06-01",
			"end_on":         "2026-06-05",
			"account_suffix": "3456",
			"employers": []map[string]any{
				{"registry_code": "12345678", "email": "owner." + marker + "@example.invalid"},
			},
		})
		requirePlanWritecheck(t, env, planWritecheckCase{
			args: args, outcome: string(tara.CodeBadRequest), wantMutations: 0,
			action: "", marker: marker,
			between: func() {
				env.f.SetPathResponse(t, fakeSKAChildLeaveAccountsPath, http.StatusOK,
					`["EE001234567890003456","EE009876543210987654"]`)
			},
		})
		if len(env.f.PlanWrites()) != 0 {
			t.Fatal("same-suffix replacement confirmed a write")
		}
	})
}

func TestPlanLocalFakeRefusalsAndChangedState(t *testing.T) {
	t.Run("foreign child refused before child request", func(t *testing.T) {
		f, svc, c, _ := newPlanSession(t, nil)
		args := planArgs(t, map[string]any{
			"child_id":       "50999999999",
			"start_on":       "2026-06-01",
			"end_on":         "2026-06-05",
			"account_suffix": "3456",
			"employers":      []map[string]any{},
		})
		got, err := runPlanPreview(t, c, svc, args)
		if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatalf("foreign child gave result %v error %v, want bad_request", got, err)
		}
		if got := len(f.requestsTo(f.origin, http.MethodGet, fakeSKAChildLeaveMetaPath)); got != 0 {
			t.Errorf("foreign child made %d meta-info request(s), want 0", got)
		}
		if len(f.PlanWrites()) != 0 {
			t.Fatal("foreign child sent a write")
		}
	})

	t.Run("planning flag turned false after preview refused", func(t *testing.T) {
		env := newPlanWriteEnv(t, nil)
		const marker = "SYNTHETIC-PLAN-FLAG-FALSE-MARKER-1a2b"
		args := planArgs(t, map[string]any{
			"child_id":       "50001010002",
			"start_on":       "2026-06-01",
			"end_on":         "2026-06-05",
			"account_suffix": "3456",
			"employers": []map[string]any{
				{"registry_code": "12345678", "email": "owner." + marker + "@example.invalid"},
			},
		})
		falsePlanning := strings.Replace(fakeSKAAllowancePlanningJSON,
			`"customerPlanningAllowed": true`, `"customerPlanningAllowed": false`, 1)
		requirePlanWritecheck(t, env, planWritecheckCase{
			args: args, outcome: string(tara.CodeResourceDenied), wantMutations: 0,
			action: "", marker: marker,
			between: func() {
				env.f.SetPathResponse(t, fakeSKAAllowancePlanningPath, http.StatusOK, falsePlanning)
			},
		})
		if len(env.f.PlanWrites()) != 0 {
			t.Fatal("false planning flag confirmed a write")
		}
	})

	t.Run("changed child entry refused", func(t *testing.T) {
		env := newPlanWriteEnv(t, nil)
		const marker = "SYNTHETIC-PLAN-CHILD-ENTRY-MARKER-3d9a"
		env.f.SetPathResponse(t, fakeSKAAllowancePlanningPath, http.StatusOK, planningJSONWithChildID(marker))
		args := planArgs(t, map[string]any{
			"child_id":       marker,
			"start_on":       "2026-06-01",
			"end_on":         "2026-06-05",
			"account_suffix": "3456",
			"employers":      []map[string]any{},
		})
		changed := strings.Replace(planningJSONWithChildID(marker), `"unusedDays": 120`, `"unusedDays": 119`, 1)
		requirePlanWritecheck(t, env, planWritecheckCase{
			args: args, outcome: string(tara.CodeBadRequest), wantMutations: 0,
			action: "", marker: marker,
			between: func() {
				env.f.SetPathResponse(t, fakeSKAAllowancePlanningPath, http.StatusOK, changed)
			},
		})
		if len(env.f.PlanWrites()) != 0 {
			t.Fatal("changed child entry confirmed a write")
		}
	})

	t.Run("changed planning limits refused", func(t *testing.T) {
		env := newPlanWriteEnv(t, nil)
		const marker = "SYNTHETIC-PLAN-LIMITS-MARKER-8e1c"
		env.f.SetPathResponse(t, fakeSKAAllowancePlanningPath, http.StatusOK, planningJSONWithChildID(marker))
		args := planArgs(t, map[string]any{
			"child_id":       marker,
			"start_on":       "2026-06-01",
			"end_on":         "2026-06-05",
			"account_suffix": "3456",
			"employers":      []map[string]any{},
		})
		changed := strings.Replace(fakeSKAChildLeaveMetaJSON, `"plannedDays": 10`, `"plannedDays": 11`, 1)
		requirePlanWritecheck(t, env, planWritecheckCase{
			args: args, outcome: string(tara.CodeBadRequest), wantMutations: 0,
			action: "", marker: marker,
			between: func() {
				env.f.SetPathResponse(t, fakeSKAChildLeaveMetaPath, http.StatusOK, changed)
			},
		})
		if len(env.f.PlanWrites()) != 0 {
			t.Fatal("changed planning limits confirmed a write")
		}
	})

	t.Run("changed portal employer name refused", func(t *testing.T) {
		env := newPlanWriteEnv(t, nil)
		const marker = "SYNTHETIC-PLAN-EMPLOYER-CHANGE-MARKER-5b6c"
		args := planArgs(t, map[string]any{
			"child_id":       "50001010002",
			"start_on":       "2026-06-01",
			"end_on":         "2026-06-05",
			"account_suffix": "3456",
			"employers": []map[string]any{
				{"registry_code": "12345678", "email": "owner." + marker + "@example.invalid"},
			},
		})
		changed := strings.Replace(fakeSKAChildLeaveEmployersJSON,
			"SYNTHETIC EMPLOYER ONE", "SYNTHETIC EMPLOYER CHANGED", 1)
		requirePlanWritecheck(t, env, planWritecheckCase{
			args: args, outcome: string(tara.CodeBadRequest), wantMutations: 0,
			action: "", marker: marker,
			between: func() {
				env.f.SetPathResponse(t, fakeSKAChildLeaveEmployersPath, http.StatusOK, changed)
			},
		})
		if len(env.f.PlanWrites()) != 0 {
			t.Fatal("changed employer name confirmed a write")
		}
	})
}

func TestPlanLocalFakeDeliveryAndAcceptedBodies(t *testing.T) {
	t.Run("unclear delivery without repeat", func(t *testing.T) {
		env := newPlanWriteEnv(t, nil)
		const marker = "SYNTHETIC-PLAN-UNCLEAR-DELIVERY-MARKER-5d7f"
		env.f.SetPlanWriteResponse(t, http.StatusInternalServerError, "<html>"+marker+"</html>")
		args := planArgs(t, map[string]any{
			"child_id":       "50001010002",
			"start_on":       "2026-06-01",
			"end_on":         "2026-06-05",
			"account_suffix": "3456",
			"employers": []map[string]any{
				{"registry_code": "12345678", "email": "owner." + marker + "@example.invalid"},
			},
		})
		requirePlanWritecheck(t, env, planWritecheckCase{
			args: args, outcome: string(tara.CodeDeliveryUnknown), wantMutations: 1,
			action: actionPlan, marker: marker,
		})
		if len(env.f.PlanWrites()) != 1 {
			t.Fatalf("unclear delivery wrote %d time(s), want 1", len(env.f.PlanWrites()))
		}
		if n := len(env.f.requestsTo(env.f.origin, http.MethodPost, fakeSKAChildLeavePlanPath)); n != 1 {
			t.Errorf("unclear delivery sent %d POST(s), want 1", n)
		}
	})

	t.Run("accepted non-json 2xx without invented fields", func(t *testing.T) {
		env := newPlanWriteEnv(t, nil)
		const marker = "SYNTHETIC-PLAN-ACCEPTED-BODY-MARKER-8e1c"
		env.f.SetPlanWriteResponse(t, http.StatusOK, "<html>"+marker+"</html>")
		args := planArgs(t, map[string]any{
			"child_id":       "50001010002",
			"start_on":       "2026-06-01",
			"end_on":         "2026-06-05",
			"account_suffix": "3456",
			"employers": []map[string]any{
				{"registry_code": "12345678", "email": "owner." + marker + "@example.invalid"},
			},
		})
		requirePlanWritecheck(t, env, planWritecheckCase{
			args: args, outcome: "ok", status: "accepted", wantMutations: 1,
			action: actionPlan, marker: marker,
		})
		if len(env.f.PlanWrites()) != 1 {
			t.Fatalf("accepted 2xx wrote %d time(s), want 1", len(env.f.PlanWrites()))
		}
	})
}

func TestPlanLocalFakeChangedAddressAfterPreviewRefused(t *testing.T) {
	f, svc, c, _ := newPlanSession(t, nil)
	tool, ok := service.FindTool(svc.Tools(), planToolName)
	if !ok || tool.Handler == nil {
		t.Fatal("plan_child_leave is not declared")
	}
	previewArgs := planArgs(t, map[string]any{
		"child_id":       "50001010002",
		"start_on":       "2026-06-01",
		"end_on":         "2026-06-05",
		"account_suffix": "3456",
		"employers": []map[string]any{
			{"registry_code": "12345678", "email": "owner.one@example.invalid"},
		},
	})
	first, _, err := c.Run(context.Background(), svc.Name(), "", tara.RunHooks{
		ToolName:  planToolName,
		Write:     true,
		Confirmed: true,
		Confirm:   func(tara.Actor, tara.Actor, any) (bool, error) { return false, nil },
		Dispatch:  func(context.Context, *tara.Op) (any, error) { return nil, errInvalidArguments },
	}, func(ctx context.Context, op *tara.Op) (any, error) {
		return tool.Handler(ctx, op, json.RawMessage(previewArgs))
	})
	if err != nil {
		t.Fatalf("first preview failed with code %q", tara.CodeOf(err))
	}
	previewState := append([]byte(nil), first.(service.Preview).State...)
	changedArgs := planArgs(t, map[string]any{
		"child_id":       "50001010002",
		"start_on":       "2026-06-01",
		"end_on":         "2026-06-05",
		"account_suffix": "3456",
		"employers": []map[string]any{
			{"registry_code": "12345678", "email": "owner.changed@example.invalid"},
		},
	})
	dispatched := false
	result, _, err := c.Run(context.Background(), svc.Name(), "", tara.RunHooks{
		ToolName:  planToolName,
		Write:     true,
		Confirmed: true,
		Confirm: func(_ tara.Actor, _ tara.Actor, result any) (bool, error) {
			preview, ok := result.(service.Preview)
			if !ok {
				return false, errInvalidArguments
			}
			if !bytes.Equal(preview.State, previewState) {
				return false, tara.Errf(tara.CodeBadRequest, "confirmation is not valid")
			}
			return true, nil
		},
		Dispatch: func(ctx context.Context, op *tara.Op) (any, error) {
			dispatched = true
			return tool.Dispatch(ctx, op, json.RawMessage(changedArgs))
		},
	}, func(ctx context.Context, op *tara.Op) (any, error) {
		return tool.Handler(ctx, op, json.RawMessage(changedArgs))
	})
	if result != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("changed address gave result %v error %v, want bad_request", result, err)
	}
	if dispatched || len(f.PlanWrites()) != 0 {
		t.Fatal("changed address was dispatched")
	}
}

func TestPlanLocalFakeValidationErrorsDoNotLeakAddresses(t *testing.T) {
	env := newPlanWriteEnv(t, nil)
	const marker = "SYNTHETIC-PLAN-UNKNOWN-EMPLOYER-7c1e"
	args := planArgs(t, map[string]any{
		"child_id":       "50001010002",
		"start_on":       "2026-06-01",
		"end_on":         "2026-06-05",
		"account_suffix": "3456",
		"employers": []map[string]any{
			{"registry_code": "12345678", "email": "owner." + marker + "@example.invalid"},
			{"registry_code": "99999999", "email": "unknown." + marker + "@example.invalid"},
		},
	})
	result, err := runPlanPreview(t, env.core, env.svc, args)
	if result != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("unknown employer gave result %v error %v, want bad_request", result, err)
	}
	if strings.Contains(err.Error(), "@example.invalid") || strings.Contains(err.Error(), marker) {
		t.Error("error repeated an employer address")
	}
	if len(env.f.PlanWrites()) != 0 {
		t.Fatal("unknown employer sent a write")
	}
}

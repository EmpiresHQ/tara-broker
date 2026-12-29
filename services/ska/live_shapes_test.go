package ska

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

func TestBenefitsAcceptMissingMeasuredFields(t *testing.T) {
	const (
		benefitUUID = "11111111-2222-4333-8444-555555555555"
		baseDetail  = `{"uuid":"` + benefitUUID + `","type":"FAMILY_BENEFIT",` +
			`"typeGroup":"FAMILY","domain":"PARENTAL","status":"LOPETATUD",` +
			`"startOn":"2025-01-01","endOn":null,"amount":"80.00","amountType":"NET",` +
			`"currency":"EUR","periodType":"YHEKORDNE","subjectPersons":[],` +
			`"combinedOfferings":[],"migrated":true`
	)
	schema := func() map[string]any {
		tool := taratest.ToolNamed(t, newTestService(), "benefits")
		var out map[string]any
		if err := json.Unmarshal(tool.OutputSchema, &out); err != nil {
			t.Fatalf("benefits output schema is not a JSON object")
		}
		return out
	}

	cases := []struct {
		name    string
		body    string
		absent  []string
		present map[string]string
	}{
		{
			name:    "detail without statusFrom decisions payoutInfo",
			body:    baseDetail + `}`,
			absent:  []string{"status_from", "decisions", "payout_info"},
			present: map[string]string{"uuid": benefitUUID, "status": "LOPETATUD"},
		},
		{
			name:    "detail without decisions",
			body:    baseDetail + `,"payoutInfo":{"bank":"TEST BANK","owner":"MARI MAASIKAS","value":"EE001234567890123456"}}`,
			absent:  []string{"status_from", "decisions"},
			present: map[string]string{"uuid": benefitUUID},
		},
		{
			name:    "detail without payoutInfo",
			body:    baseDetail + `,"statusFrom":"2025-01-01","decisions":[]}`,
			absent:  []string{"payout_info"},
			present: map[string]string{"status_from": "2025-01-01"},
		},
		{
			name:    "payoutInfo without bank",
			body:    baseDetail + `,"decisions":[],"payoutInfo":{"owner":"MARI MAASIKAS","value":"EE001234567890123456"}}`,
			absent:  []string{"bank"},
			present: map[string]string{"owner": "MARI MAASIKAS", "value": "****3456"},
		},
		{
			name:    "payoutInfo without value",
			body:    baseDetail + `,"decisions":[],"payoutInfo":{"bank":"TEST BANK","owner":"MARI MAASIKAS"}}`,
			absent:  []string{"value"},
			present: map[string]string{"bank": "TEST BANK", "owner": "MARI MAASIKAS"},
		},
		{
			name:    "payoutInfo only owner",
			body:    baseDetail + `,"decisions":[],"payoutInfo":{"owner":"MARI MAASIKAS"}}`,
			absent:  []string{"bank", "value"},
			present: map[string]string{"owner": "MARI MAASIKAS"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := callFakeTool(t, "benefits", `{"id":"`+benefitUUID+`"}`,
				map[string]string{"benefit": tc.body})
			if err != nil {
				t.Fatalf("benefits rejected a measured missing field with code %q", tara.CodeOf(err))
			}
			text := taratest.JSONText(t, got)
			for _, key := range tc.absent {
				if strings.Contains(text, `"`+key+`":`) {
					t.Errorf("benefits invented missing field %q", key)
				}
			}
			for key, want := range tc.present {
				if !strings.Contains(text, `"`+key+`":"`+want+`"`) {
					t.Errorf("benefits did not keep %s = %q", key, want)
				}
			}
			var decoded any
			if err := json.Unmarshal([]byte(text), &decoded); err != nil {
				t.Fatalf("benefits result is not valid JSON")
			}
			requireValueFitsSchema(t, "benefits", schema(), decoded)
		})
	}

	t.Run("list without statusFrom", func(t *testing.T) {
		body := `[` + baseDetail + `}]`
		got, err := callFakeTool(t, "benefits", `{}`, map[string]string{"benefits": body})
		if err != nil {
			t.Fatalf("benefits list rejected a missing statusFrom with code %q", tara.CodeOf(err))
		}
		text := taratest.JSONText(t, got)
		if strings.Contains(text, `"status_from":`) {
			t.Error("benefits list invented status_from for an ended benefit")
		}
	})

	t.Run("wrong types stay unreadable", func(t *testing.T) {
		cases := []struct {
			name string
			body string
		}{
			{name: "statusFrom object", body: baseDetail + `,"statusFrom":{"x":1}}`},
			{name: "decisions object", body: baseDetail + `,"decisions":{}}`},
			{name: "payoutInfo string", body: baseDetail + `,"payoutInfo":"bank"}`},
			{name: "payoutInfo bank object", body: baseDetail + `,"payoutInfo":{"bank":{"x":1},"owner":"MARI MAASIKAS"}}`},
			{name: "payoutInfo value object", body: baseDetail + `,"payoutInfo":{"owner":"MARI MAASIKAS","value":{"x":1}}}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, err := callFakeTool(t, "benefits", `{"id":"`+benefitUUID+`"}`,
					map[string]string{"benefit": tc.body})
				requireUnreadableError(t, tc.name, got, err)
			})
		}
	})
}

func TestPaymentsRejectNumericIDsInAnswers(t *testing.T) {
	listPage := `{"content":[` +
		strings.Replace(fakeSKAPaymentItems[0],
			`"id":"`+fakeSKAPaymentID+`"`, `"id":1001`, 1) +
		`],"totalElements":1,"totalPages":1}`
	detail := strings.Replace(fakeSKAPaymentDetailJSON,
		`"id": "`+fakeSKAPaymentID+`"`, `"id": 1001`, 1)
	cases := []struct {
		name     string
		args     string
		endpoint string
		body     string
	}{
		{name: "numeric id in list", args: `{"limit":1}`, endpoint: "payments", body: listPage},
		{name: "numeric id in detail", args: `{"id":"` + fakeSKAPaymentID + `"}`, endpoint: "payment", body: detail},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := callFakeTool(t, "payments", tc.args,
				map[string]string{tc.endpoint: tc.body})
			requireUnreadableError(t, tc.name, got, err)
		})
	}
}

func TestLeaveDaysLivePlanShapes(t *testing.T) {
	planning := `{` +
		`"customerPlanningAllowed":true,` +
		`"allowancePlans":[` +
		`{"type":"CHILD_LEAVE","child":{"id":"50001010002","name":"JURI MAASIKAS"},` +
		`"unusedDays":120,"lastPlannableDate":"2026-12-31"},` +
		`{"type":"CHILD_ALLOWANCE","monthlyAmount":1000.5,"monthlyRate":1.5,` +
		`"period":{"startOn":"2026-01-01","endOn":"2026-12-31"}},` +
		`{"type":"ALLOWANCE_FOR_FAMILIES_WITH_MANY_CHILDREN",` +
		`"monthlyAmount":"300.00","monthlyRate":2,` +
		`"period":{"startOn":"2026-02-01","endOn":"2026-02-28"}},` +
		`{"type":"UNMEASURED_PLAN","unusedDays":7,"monthlyAmount":12.5,` +
		`"child":{"id":"50001010003","name":"JURI MAASIKAS"}}` +
		`]}`
	got, err := callFakeTool(t, "leave_days", `{}`, map[string]string{
		"allowance_planning": planning,
		"paternity_leave":    `{"births":[]}`,
	})
	if err != nil {
		t.Fatalf("leave_days rejected live plan shapes with code %q", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "leave_days live shapes", got, `{
		"allowance_planning": {
			"customer_planning_allowed": true,
			"allowance_plans": [
				{
					"type": "CHILD_LEAVE",
					"child": {"id": "50001010002", "name": "JURI MAASIKAS"},
					"unused_days": 120,
					"last_plannable_date": "2026-12-31"
				},
				{
					"type": "CHILD_ALLOWANCE",
					"monthly_amount": 1000.5,
					"monthly_rate": 1.5,
					"period": {"start_on": "2026-01-01", "end_on": "2026-12-31"}
				},
				{
					"type": "ALLOWANCE_FOR_FAMILIES_WITH_MANY_CHILDREN",
					"monthly_amount": "300.00",
					"monthly_rate": 2,
					"period": {"start_on": "2026-02-01", "end_on": "2026-02-28"}
				},
				{
					"type": "UNMEASURED_PLAN",
					"unused_days": 7,
					"monthly_amount": 12.5,
					"child": {"id": "50001010003", "name": "JURI MAASIKAS"}
				}
			]
		},
		"paternity_leave": {"births": []},
		"failed_sections": []
	}`)
}

func TestLeaveDaysPlanShapeStrictness(t *testing.T) {
	cases := []struct {
		name string
		plan string
	}{
		{name: "CHILD_LEAVE missing child", plan: `{"type":"CHILD_LEAVE","unusedDays":120,"lastPlannableDate":"2026-12-31"}`},
		{name: "CHILD_LEAVE missing days", plan: `{"type":"CHILD_LEAVE","child":{"id":"50001010002","name":"JURI MAASIKAS"},"lastPlannableDate":"2026-12-31"}`},
		{name: "CHILD_LEAVE missing last date", plan: `{"type":"CHILD_LEAVE","child":{"id":"50001010002","name":"JURI MAASIKAS"},"unusedDays":120}`},
		{name: "CHILD_LEAVE wrong child", plan: `{"type":"CHILD_LEAVE","child":"JURI","unusedDays":120,"lastPlannableDate":"2026-12-31"}`},
		{name: "CHILD_LEAVE wrong days", plan: `{"type":"CHILD_LEAVE","child":{"id":"50001010002","name":"JURI MAASIKAS"},"unusedDays":"120","lastPlannableDate":"2026-12-31"}`},
		{name: "CHILD_LEAVE wrong date", plan: `{"type":"CHILD_LEAVE","child":{"id":"50001010002","name":"JURI MAASIKAS"},"unusedDays":120,"lastPlannableDate":"31.12.2026"}`},
		{name: "CHILD_ALLOWANCE missing amount", plan: `{"type":"CHILD_ALLOWANCE","monthlyRate":1.5,"period":{"startOn":"2026-01-01","endOn":"2026-12-31"}}`},
		{name: "CHILD_ALLOWANCE missing rate", plan: `{"type":"CHILD_ALLOWANCE","monthlyAmount":1000.5,"period":{"startOn":"2026-01-01","endOn":"2026-12-31"}}`},
		{name: "CHILD_ALLOWANCE missing period", plan: `{"type":"CHILD_ALLOWANCE","monthlyAmount":1000.5,"monthlyRate":1.5}`},
		{name: "CHILD_ALLOWANCE wrong kind", plan: `{"type":"CHILD_ALLOWANCE","monthlyAmount":1000.5,"monthlyRate":1.5,"period":{"startOn":"2026-01-01","endOn":"not-a-date"}}`},
		{name: "FAMILIES missing amount", plan: `{"type":"ALLOWANCE_FOR_FAMILIES_WITH_MANY_CHILDREN","monthlyRate":1.5,"period":{"startOn":"2026-01-01","endOn":"2026-12-31"}}`},
		{name: "CHILD_LEAVE malformed monthly amount", plan: `{"type":"CHILD_LEAVE","child":{"id":"50001010002","name":"JURI MAASIKAS"},"unusedDays":120,"lastPlannableDate":"2026-12-31","monthlyAmount":"1e3"}`},
		{name: "CHILD_ALLOWANCE malformed child", plan: `{"type":"CHILD_ALLOWANCE","monthlyAmount":1000.5,"monthlyRate":1.5,"period":{"startOn":"2026-01-01","endOn":"2026-12-31"},"child":"JURI"}`},
		{name: "CHILD_ALLOWANCE malformed days", plan: `{"type":"CHILD_ALLOWANCE","monthlyAmount":1000.5,"monthlyRate":1.5,"period":{"startOn":"2026-01-01","endOn":"2026-12-31"},"unusedDays":"many"}`},
		{name: "unknown wrong present field", plan: `{"type":"UNMEASURED_PLAN","unusedDays":"many"}`},
		{name: "unknown wrong child", plan: `{"type":"UNMEASURED_PLAN","child":{"id":"","name":"JURI"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"customerPlanningAllowed":true,"allowancePlans":[` + tc.plan + `]}`
			got, err := callFakeTool(t, "leave_days", `{}`, map[string]string{
				"allowance_planning": body,
				"paternity_leave":    fakeSKAPaternityLeaveJSON,
			})
			if err != nil {
				t.Fatalf("leave_days hid a working paternity section (code %q)", tara.CodeOf(err))
			}
			result := toolJSONMap(t, "leave_days", got)
			failed := toolStringList(t, "failed_sections", result["failed_sections"])
			if len(failed) != 1 || failed[0] != "allowance_planning" {
				t.Errorf("failed_sections = %v, want [allowance_planning]", failed)
			}
		})
	}
}

func TestPaternityBirthDateIsDayFirstAndNormalized(t *testing.T) {
	body := strings.Replace(fakeSKAPaternityLeaveJSON, `"01.02.2026"`, `"29.12.2025"`, 1)
	got, err := callFakeTool(t, "leave_days", `{}`, map[string]string{
		"allowance_planning": fakeSKAAllowancePlanningJSON,
		"paternity_leave":    body,
	})
	if err != nil {
		t.Fatalf("leave_days rejected a day-first birth date with code %q", tara.CodeOf(err))
	}
	text := taratest.JSONText(t, got)
	if !strings.Contains(text, `"date_of_birth":"2025-12-29"`) {
		t.Error("day-first birth date was not returned in ISO form")
	}
	if strings.Contains(text, `"29.12.2025"`) {
		t.Error("leave_days kept the day-first date form")
	}

	for _, bad := range []string{`"2025-12-29"`, `"31.02.2026"`, `"29.12.2025T00:00:00"`} {
		t.Run(bad, func(t *testing.T) {
			body := strings.Replace(fakeSKAPaternityLeaveJSON, `"01.02.2026"`, bad, 1)
			got, err := callFakeTool(t, "leave_days", `{}`, map[string]string{
				"allowance_planning": fakeSKAAllowancePlanningJSON,
				"paternity_leave":    body,
			})
			if err != nil {
				t.Fatalf("leave_days hid allowance_planning (code %q)", tara.CodeOf(err))
			}
			result := toolJSONMap(t, "leave_days", got)
			failed := toolStringList(t, "failed_sections", result["failed_sections"])
			if len(failed) != 1 || failed[0] != "paternity_leave" {
				t.Errorf("failed_sections = %v, want [paternity_leave]", failed)
			}
		})
	}
}

func TestPlanChildLeavePreviewOnLiveShape(t *testing.T) {
	fc := planClient(t, false)
	livePlanning := `{` +
		`"customerPlanningAllowed":true,` +
		`"allowancePlans":[` +
		`{"type":"CHILD_ALLOWANCE","monthlyAmount":1000.5,"monthlyRate":1.5,` +
		`"period":{"startOn":"2026-01-01","endOn":"2026-12-31"}},` +
		`{"type":"CHILD_LEAVE","child":{"id":"50001010002","name":"JURI MAASIKAS"},` +
		`"unusedDays":120,"lastPlannableDate":"2026-12-31"}` +
		`]}`
	fc.On("child_leave_planning", 200, livePlanning)
	fc.On("child_leave_meta", 200, fakeSKAChildLeaveMetaJSON)
	fc.On("child_leave_accounts", 200, fakeSKAChildLeaveAccountsJSON)
	fc.On("child_leave_employers", 200, fakeSKAChildLeaveEmployersJSON)
	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, planToolName,
		`{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-05",`+
			`"account_suffix":"3456","employers":[]}`)
	if err != nil {
		t.Fatalf("preview on live CHILD_LEAVE shape failed with code %q", tara.CodeOf(err))
	}
	preview, ok := got.(service.Preview)
	if !ok {
		t.Fatalf("result is %T, want service.Preview", got)
	}
	pv := preview.Preview.(planChildLeavePreview)
	if pv.ChildID != "50001010002" || pv.ChildName != "JURI MAASIKAS" || pv.Days != 5 {
		t.Errorf("preview = %+v", pv)
	}
	state := string(preview.State)
	if !strings.Contains(state, `"child_entry":{`) ||
		!strings.Contains(state, `"child":{"id":"50001010002","name":"JURI MAASIKAS"}`) ||
		!strings.Contains(state, `"unused_days":120`) ||
		!strings.Contains(state, `"last_plannable_date":"2026-12-31"`) {
		t.Errorf("preview state does not carry the live child entry: %s", state)
	}
	if strings.Contains(state, "monthly_amount") || strings.Contains(state, "monthly_rate") {
		t.Errorf("child entry invented fields absent from CHILD_LEAVE: %s", state)
	}
}

// TestInboxAcceptsDayFirstTimes uses the time format the live inbox sends.
func TestInboxAcceptsDayFirstTimes(t *testing.T) {
	docs := `{"content":[],"totalElements":0,"totalPages":0}`
	call := func(receivedAt string) (any, error) {
		return callFakeTool(t, "inbox", `{}`, map[string]string{
			"inbox": `{"unreadCount":1,"items":[{"id":"11111111-2222-4333-8444-555555555555",` +
				`"subject":"Synthetic subject","receivedAt":"` + receivedAt + `","read":false}]}`,
			"documents_incoming": docs,
			"documents_other":    docs,
		})
	}

	got, err := call("03.02.2026 09:05")
	if err != nil {
		t.Fatalf("inbox refused a day-first time: %v", err)
	}
	items, ok := toolJSONMap(t, "inbox", got)["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("inbox returned %d item(s), want 1", len(items))
	}
	if at := items[0].(map[string]any)["received_at"]; at != "2026-02-03T09:05" {
		t.Errorf("received_at = %v, want 2026-02-03T09:05", at)
	}

	for _, bad := range []string{"32.01.2026 09:05", "03.02.2026 25:05", "03.02.2026", ""} {
		if got, err := call(bad); got != nil || err == nil || tara.CodeOf(err) != tara.CodeUpstream {
			t.Errorf("inbox accepted the time %q", bad)
		}
	}
}

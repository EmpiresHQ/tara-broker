package ska

import (
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

func TestRegressionFilteringExamples(t *testing.T) {
	const (
		exampleA = "IBANEE001234567890123456"
		exampleB = "gb00 test 1234 5678 9012 34"
		exampleC = "EE00 1234 5678 9012 3456 100 EUR"
	)

	t.Run("subject", func(t *testing.T) {
		inbox := `{"unreadCount":0,"items":[` +
			`{"id":"I-1","subject":"` + exampleA + `","receivedAt":"2026-02-01T10:00:00","read":false},` +
			`{"id":"I-2","subject":"` + exampleB + `","receivedAt":"2026-02-01T10:00:01","read":false},` +
			`{"id":"I-3","subject":"` + exampleC + `","receivedAt":"2026-02-01T10:00:02","read":false}]}`
		docs := `{"content":[],"totalElements":0,"totalPages":0}`
		got, err := callFakeTool(t, "inbox", `{}`, map[string]string{
			"inbox":              inbox,
			"documents_incoming": docs,
			"documents_other":    docs,
		})
		if err != nil {
			t.Fatalf("inbox returned an error with code %q", tara.CodeOf(err))
		}
		result := toolJSONMap(t, "inbox", got)
		items, ok := result["items"].([]any)
		if !ok || len(items) != 3 {
			t.Fatalf("inbox items has %d item(s), want 3", len(items))
		}
		want := []string{"IBAN****3456", "****1234", "****3456 100 EUR"}
		for i, subject := range want {
			item, ok := items[i].(map[string]any)
			if !ok || item["subject"] != subject {
				t.Errorf("subject %d was not filtered to %q", i, subject)
			}
		}
		text := taratestJSONText(t, got)
		requireNoText(t, "inbox regression subjects", text, exampleA, exampleB, exampleC)
	})

	t.Run("nested text and fields", func(t *testing.T) {
		planning := `{` +
			`"customerPlanningAllowed":true,` +
			`"allowancePlans":[{"type":"CHILD_LEAVE",` +
			`"child":{"id":"50001010002","name":"JURI ` + exampleA + ` ` + exampleB + ` ` + exampleC + `",` +
			`"iBAN":123456789,"hRef":"/relative/document","safe_field":"SAFE"},` +
			`"unusedDays":120,"lastPlannableDate":"2026-12-31",` +
			`"monthlyAmount":"1000.50","monthlyRate":1.5,` +
			`"period":{"startOn":"2026-01-01","endOn":"2026-12-31"},` +
			`"` + exampleA + `":"key leak A","` + exampleB + `":"key leak B",` +
			`"` + exampleC + `":"key leak C"}]}`
		births := `{"births":[]}`
		got, err := callFakeTool(t, "leave_days", `{}`, map[string]string{
			"allowance_planning": planning,
			"paternity_leave":    births,
		})
		if err != nil {
			t.Fatalf("leave_days returned an error with code %q", tara.CodeOf(err))
		}
		result := toolJSONMap(t, "leave_days", got)
		section, ok := result["allowance_planning"].(map[string]any)
		if !ok {
			t.Fatal("allowance_planning section is missing")
		}
		plans, ok := section["allowance_plans"].([]any)
		if !ok || len(plans) != 1 {
			t.Fatalf("allowance_plans has %d item(s), want 1", len(plans))
		}
		plan, ok := plans[0].(map[string]any)
		if !ok {
			t.Fatal("allowance plan is not an object")
		}
		child, ok := plan["child"].(map[string]any)
		if !ok {
			t.Fatal("child is not an object")
		}
		wantName := "JURI IBAN****3456 ****1234 ****3456 100 EUR"
		if child["id"] != "50001010002" || child["name"] != wantName {
			t.Errorf("nested child fields were not projected and filtered as expected")
		}
		for _, key := range []string{"iBAN", "hRef", "safe_field"} {
			if _, present := child[key]; present {
				t.Errorf("nested child kept unlisted field %q", key)
			}
		}
		if plan["monthly_amount"] != "1000.50" {
			t.Errorf("typed decimal amount was changed by the text filter")
		}
		text := taratestJSONText(t, got)
		requireNoText(t, "leave_days regression", text,
			exampleA, exampleB, exampleC, "key leak", "iBAN", "hRef",
			"123456789", "/relative/document")
	})

	t.Run("map keys", func(t *testing.T) {
		item := `[{"` + exampleA + `":"leak A","` + exampleB + `":"leak B",` +
			`"` + exampleC + `":"leak C","iBAN":123456789,"hRef":"/relative/leak",` +
			`"safe_note":"APP ITEM"}]`
		quals := `{` +
			`"messages":[{"` + exampleA + `":"msg leak A","` + exampleB + `":"msg leak B",` +
			`"` + exampleC + `":"msg leak C","iBAN":123456789,"hRef":"/relative/msg"}],` +
			`"qualifications":[{"applicationCode":"DIS-1","applicationSystemSource":"SKA",` +
			`"messages":[{"` + exampleA + `":"q leak A","` + exampleB + `":"q leak B",` +
			`"` + exampleC + `":"q leak C","iBAN":123456789,"hRef":"/relative/q"}],` +
			`"validUntil":"2027-01-01",` +
			`"` + exampleA + `":"qual key leak A","` + exampleB + `":"qual key leak B",` +
			`"` + exampleC + `":"qual key leak C","iBAN":123456789,"hRef":"/relative/qual"}]}`
		eligibility := `{"eligible":true}`
		reports := `[{"` + exampleA + `":"report leak A","` + exampleB + `":"report leak B",` +
			`"` + exampleC + `":"report leak C","iBAN":123456789,"hRef":"/relative/report"}]`
		got, err := callFakeTool(t, "applications", `{}`, map[string]string{
			"disability_applications":   item,
			"disability_qualifications": quals,
			"pension_applications":      item,
			"alimony_reports":           reports,
			"maintenance_eligibility":   eligibility,
		})
		if err != nil {
			t.Fatalf("applications returned an error with code %q", tara.CodeOf(err))
		}
		result := toolJSONMap(t, "applications", got)
		disability, ok := result["disability"].(map[string]any)
		if !ok || disability["applications_total"] != jsonNumber("1") {
			t.Fatal("disability applications total is missing")
		}
		qualifications, ok := disability["qualifications"].(map[string]any)
		if !ok || qualifications["messages_total"] != jsonNumber("1") {
			t.Fatal("qualification messages total is missing")
		}
		qualList, ok := qualifications["qualifications"].([]any)
		if !ok || len(qualList) != 1 {
			t.Fatal("qualification list is missing")
		}
		qual, ok := qualList[0].(map[string]any)
		if !ok || qual["application_code"] != "DIS-1" ||
			qual["application_system_source"] != "SKA" ||
			qual["valid_until"] != "2027-01-01" ||
			qual["messages_total"] != jsonNumber("1") {
			t.Error("safe listed qualification fields did not survive")
		}
		text := taratestJSONText(t, got)
		requireNoText(t, "applications regression keys", text,
			exampleA, exampleB, exampleC, "iBAN", "hRef",
			"leak A", "leak B", "leak C", "msg leak", "q leak",
			"qual key leak", "report leak", "APP ITEM", "safe_note",
			"123456789", "/relative/")
	})
}

func TestTypedFieldsRejectBadShapes(t *testing.T) {
	validPlan := `{"customerPlanningAllowed":true,"allowancePlans":[{"type":"CHILD_LEAVE",` +
		`"child":{"id":"50001010002","name":"JURI MAASIKAS"},` +
		`"unusedDays":120,"lastPlannableDate":"2026-12-31",` +
		`"monthlyAmount":1000.5,"monthlyRate":1.5,` +
		`"period":{"startOn":"2026-01-01","endOn":"2026-12-31"}}]}`
	cases := []struct {
		name string
		body string
	}{
		{name: "bad date", body: replaceOnce(t, validPlan, `"lastPlannableDate":"2026-12-31"`, `"lastPlannableDate":"31.12.2026"`)},
		{name: "bad amount", body: replaceOnce(t, validPlan, `1000.5`, `"1e3"`)},
		{name: "null date", body: replaceOnce(t, validPlan, `"lastPlannableDate":"2026-12-31"`, `"lastPlannableDate":null`)},
		{name: "null amount", body: replaceOnce(t, validPlan, `1000.5`, `null`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := callFakeTool(t, "leave_days", `{}`, map[string]string{
				"allowance_planning": tc.body,
				"paternity_leave":    fakeSKAPaternityLeaveJSON,
			})
			if err != nil {
				t.Fatalf("leave_days failed the whole answer instead of one section (code %q)", tara.CodeOf(err))
			}
			result := toolJSONMap(t, "leave_days", got)
			failed := toolStringList(t, "failed_sections", result["failed_sections"])
			if len(failed) != 1 || failed[0] != "allowance_planning" {
				t.Errorf("failed_sections = %v, want [allowance_planning]", failed)
			}
			if _, ok := result["paternity_leave"]; !ok {
				t.Error("leave_days dropped the working paternity_leave section")
			}
		})
	}
	badInbox := `{"unreadCount":0,"items":[{"id":"I-1","subject":"hello","receivedAt":"not-a-date","read":false}]}`
	docs := `{"content":[],"totalElements":0,"totalPages":0}`
	got, err := callFakeTool(t, "inbox", `{}`, map[string]string{
		"inbox":              badInbox,
		"documents_incoming": docs,
		"documents_other":    docs,
	})
	if got != nil || err == nil || tara.CodeOf(err) != tara.CodeUpstream {
		t.Errorf("inbox accepted a bad received_at date")
	}
}

func taratestJSONText(t *testing.T, got any) string {
	t.Helper()
	return taratest.JSONText(t, got)
}

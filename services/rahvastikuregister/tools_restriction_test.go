package rahvastikuregister

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

const (
	restrictionTestCurrent  = "2030-01-15T14:05:33.123"
	restrictionTestCurrentZ = "2030-01-15T14:05:33.123Z"
	restrictionChildStart   = "2029-05-01T10:00:00.123Z"
	restrictionChildEnd     = "2031-02-01T12:00:00.000Z"
	restrictionChosenEnd    = "2030-02-14"
	restrictionChosenNoon   = "2030-02-14T12:00:00.000Z"
)

var restrictionTestNow = time.Date(2030, 1, 15, 10, 0, 0, 0, time.UTC)

func restrictionRowJSON(code, first, last, start, end string, unlimited, valid bool) string {
	date := func(s string) string {
		if s == "" {
			return "null"
		}
		return fmt.Sprintf("%q", s)
	}
	return fmt.Sprintf(
		`{"code":%q,"firstName":%q,"lastName":%q,"startDate":%s,"endDate":%s,"unlimited":%t,"valid":%t}`,
		code, first, last, date(start), date(end), unlimited, valid)
}

func restrictionFixture(current string, advertRows, researchRows []string) string {
	return fmt.Sprintf(
		`{"advertPersonRestrictions":{"type":"ADVERT","language":"et","restrictionsWithChanges":true,"restrictions":[%s]},`+
			`"researchPersonRestrictions":{"type":"RESEARCH","language":null,"restrictionsWithChanges":false,"restrictions":[%s]},`+
			`"currentDate":%q}`,
		strings.Join(advertRows, ","), strings.Join(researchRows, ","), current)
}

func restrictionBaseRows() (owner, childOne, childTwo string) {
	owner = restrictionRowJSON(testSubjectCode, "MARI", "MAASIKAS", "", "", false, true)
	childOne = restrictionRowJSON(childOneCode, "JUKU", "MAASIKAS", restrictionChildStart, restrictionChildEnd, false, true)
	childTwo = restrictionRowJSON(childTwoCode, "KADI", "MAASIKAS", "", "", true, true)
	return owner, childOne, childTwo
}

func restrictionApplicantsBody() string {
	return applicantsBody(
		applicantRowJSON(testSubjectCode, "MARI", "MAASIKAS", "MARI MAASIKAS", "R0", true),
		applicantRowJSON(childOneCode, "JUKU", "MAASIKAS", "JUKU MAASIKAS", "R4", true),
	)
}

func newSetRestrictionTool(t *testing.T, write bool) (*Service, *taratest.FakeClient) {
	t.Helper()
	svc := newTestService()
	requireDeclared(t, svc)
	return svc, taratest.NewToolClient(svc, setRestrictionTool, write)
}

func restrictionOp(fc *taratest.FakeClient, now time.Time) *tara.Op {
	actor := tara.Actor{ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF"}
	return &tara.Op{Client: fc, Subject: actor, Principal: actor, Now: now}
}

func callSetRestrictionPreview(t *testing.T, svc *Service, fc *taratest.FakeClient, args string, now time.Time) (any, error) {
	t.Helper()
	chosen := taratest.ToolNamed(t, svc, setRestrictionTool)
	return chosen.Handler(context.Background(), restrictionOp(fc, now), json.RawMessage(args))
}

func callSetRestrictionDispatch(t *testing.T, svc *Service, fc *taratest.FakeClient, args string, now time.Time) (any, error) {
	t.Helper()
	chosen := taratest.ToolNamed(t, svc, setRestrictionTool)
	op := restrictionOp(fc, now)
	if _, err := chosen.Handler(context.Background(), op, json.RawMessage(args)); err != nil {
		return nil, err
	}
	return chosen.Dispatch(context.Background(), op, json.RawMessage(args))
}

func restrictionArgs(kind, action, child, endDate string) string {
	values := map[string]string{"kind": kind, "action": action}
	if child != "" {
		values["personal_code"] = child
	}
	if endDate != "" {
		values["end_date"] = endDate
	}
	raw, _ := json.Marshal(values)
	return string(raw)
}

func restrictionPostRequest(t *testing.T, fc *taratest.FakeClient) tara.Request {
	t.Helper()
	var found []tara.Request
	for _, req := range fc.Requests() {
		if req.Endpoint == restrictionSetEndpoint {
			found = append(found, req)
		}
	}
	if len(found) != 1 {
		t.Fatalf("set_restriction sent %d write request(s), want 1", len(found))
	}
	req := found[0]
	if req.Header.Get("Accept") != acceptJSON || req.Header.Get("Content-Type") != acceptJSON {
		t.Fatal("the write request did not carry Accept and Content-Type JSON")
	}
	return req
}

func decodeRestrictionPost(t *testing.T, fc *taratest.FakeClient) (map[string]any, map[string]map[string]any) {
	t.Helper()
	req := restrictionPostRequest(t, fc)
	var out map[string]any
	if err := json.Unmarshal(req.Body, &out); err != nil {
		t.Fatalf("the write body is not JSON: %v", err)
	}
	rows, _ := out["restrictions"].([]any)
	if len(rows) == 0 {
		t.Fatal("the write body has no restriction rows")
	}
	byCode := make(map[string]map[string]any, len(rows))
	for _, item := range rows {
		row, ok := item.(map[string]any)
		if !ok || len(row) != 6 {
			t.Fatal("a written row does not have exactly the six portal fields")
		}
		for _, key := range []string{"code", "firstName", "lastName", "startDate", "endDate", "unlimited"} {
			if _, present := row[key]; !present {
				t.Fatalf("a written row is missing %q", key)
			}
		}
		if _, present := row["valid"]; present {
			t.Fatal("a written row kept valid")
		}
		code, _ := row["code"].(string)
		byCode[code] = row
	}
	return out, byCode
}

func requireWrittenRow(t *testing.T, rows map[string]map[string]any, code, start, end string, unlimited bool) {
	t.Helper()
	row := rows[code]
	if row == nil {
		t.Fatalf("the write body has no row for %s", code)
	}
	if start != "" && row["startDate"] != start {
		t.Fatalf("row startDate = %v, want %q", row["startDate"], start)
	}
	if end == "null" {
		if row["endDate"] != nil {
			t.Fatalf("row endDate = %v, want null", row["endDate"])
		}
	} else if row["endDate"] != end {
		t.Fatalf("row endDate = %v, want %q", row["endDate"], end)
	}
	if row["unlimited"] != unlimited {
		t.Fatalf("row unlimited = %v, want %t", row["unlimited"], unlimited)
	}
}

func TestSetRestrictionBanAndLiftBothKindsSelfAndChild(t *testing.T) {
	cases := []struct {
		name    string
		kind    string
		action  string
		child   bool
		endDate string
		wantEnd string
		wantUnl bool
		active  bool
	}{
		{"advert ban self with end", restrictionKindAdvert, restrictionActionBan, false, restrictionChosenEnd, restrictionChosenNoon, false, false},
		{"advert ban self no end", restrictionKindAdvert, restrictionActionBan, false, "", "null", true, false},
		{"advert lift self", restrictionKindAdvert, restrictionActionLift, false, "", restrictionTestCurrentZ, false, false},
		{"advert ban child with end", restrictionKindAdvert, restrictionActionBan, true, restrictionChosenEnd, restrictionChosenNoon, false, true},
		{"advert lift child", restrictionKindAdvert, restrictionActionLift, true, "", restrictionTestCurrentZ, false, true},
		{"research ban self with end", restrictionKindResearch, restrictionActionBan, false, restrictionChosenEnd, restrictionChosenNoon, false, false},
		{"research ban self no end", restrictionKindResearch, restrictionActionBan, false, "", "null", true, false},
		{"research lift self", restrictionKindResearch, restrictionActionLift, false, "", restrictionTestCurrentZ, false, false},
		{"research ban child with end", restrictionKindResearch, restrictionActionBan, true, restrictionChosenEnd, restrictionChosenNoon, false, true},
		{"research ban child no end", restrictionKindResearch, restrictionActionBan, true, "", "null", true, true},
		{"research lift child", restrictionKindResearch, restrictionActionLift, true, "", restrictionTestCurrentZ, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			owner, childOne, childTwo := restrictionBaseRows()
			rows := []string{owner, childOne, childTwo}
			var body string
			if tc.kind == restrictionKindAdvert {
				body = restrictionFixture(restrictionTestCurrent, rows, nil)
			} else {
				body = restrictionFixture(restrictionTestCurrent, nil, rows)
			}
			child := ""
			targetCode := testSubjectCode
			targetStart := restrictionTestCurrentZ
			if tc.child {
				child = childOneCode
				targetCode = childOneCode
				targetStart = restrictionChildStart
			}
			args := restrictionArgs(tc.kind, tc.action, child, tc.endDate)

			svc, fc := newSetRestrictionTool(t, false)
			fc.On("account", 200, taratest.Testdata(t, "account.json"))
			if tc.child {
				fc.On(restrictionApplicants, 200, restrictionApplicantsBody())
			}
			fc.On(restrictionList, 200, body)
			got, err := callSetRestrictionPreview(t, svc, fc, args, restrictionTestNow)
			if err != nil {
				t.Fatalf("preview returned error code %q", tara.CodeOf(err))
			}
			pv, ok := got.(service.Preview)
			if !ok {
				t.Fatalf("preview returned %T, want service.Preview", got)
			}
			preview, ok := pv.Preview.(restrictionPreview)
			if !ok {
				t.Fatalf("preview value is %T, want restrictionPreview", pv.Preview)
			}
			if preview.Action != tc.action || preview.Type != tc.kind || preview.Target.Code != targetCode ||
				preview.Child != tc.child || preview.ActiveBefore != tc.active ||
				preview.Unlimited != tc.wantUnl || preview.StartDate.String() == "" {
				t.Fatal("preview does not name the chosen action, kind and target")
			}
			if string(preview.StartDate) != fmt.Sprintf("%q", targetStart) {
				t.Fatalf("preview start_date = %s, want %q", preview.StartDate, targetStart)
			}
			if tc.wantEnd == "null" {
				if string(preview.EndDate) != "null" || preview.EndDay != nil {
					t.Fatalf("preview end = %s/%v, want null and no end day", preview.EndDate, preview.EndDay)
				}
			} else if tc.action == restrictionActionBan && tc.endDate != "" {
				if string(preview.EndDate) != fmt.Sprintf("%q", tc.wantEnd) || preview.EndDay == nil || *preview.EndDay != tc.endDate {
					t.Fatal("preview does not show the chosen end day and noon timestamp")
				}
			} else if string(preview.EndDate) != fmt.Sprintf("%q", tc.wantEnd) {
				t.Fatalf("preview end_date = %s, want %q", preview.EndDate, tc.wantEnd)
			}
			if len(preview.Restrictions) != 3 {
				t.Fatalf("preview has %d rows, want all 3 rows that would be sent", len(preview.Restrictions))
			}
			if preview.RestrictionsWithChanges != (tc.kind == restrictionKindAdvert) {
				t.Fatal("preview did not preserve restrictionsWithChanges")
			}
			if len(pv.State) == 0 || strings.Contains(string(pv.State), restrictionTestCurrent) ||
				strings.Contains(string(pv.State), "currentDate") {
				t.Fatal("private state includes currentDate or values filled from it")
			}
			if len(fc.Refused()) != 0 {
				t.Fatal("preview made a refused request")
			}
			if tc.child {
				requireEndpoints(t, "child preview", fc, "account", restrictionApplicants, restrictionList)
			} else {
				requireEndpoints(t, "self preview", fc, "account", restrictionList)
			}

			dsvc, dfc := newSetRestrictionTool(t, true)
			dfc.On("account", 200, taratest.Testdata(t, "account.json"))
			if tc.child {
				dfc.On(restrictionApplicants, 200, restrictionApplicantsBody())
			}
			dfc.On(restrictionList, 200, body)
			dfc.On(restrictionSetEndpoint, 200, "")
			result, err := callSetRestrictionDispatch(t, dsvc, dfc, args, restrictionTestNow)
			if err != nil {
				t.Fatalf("dispatch returned error code %q", tara.CodeOf(err))
			}
			wr, ok := result.(service.WriteResult)
			if !ok || wr.Status != "sent" || wr.State == nil {
				t.Fatalf("dispatch result = %#v, want sent with observed state", result)
			}
			post, byCode := decodeRestrictionPost(t, dfc)
			if post["type"] != tc.kind || post["restrictionsWithChanges"] != (tc.kind == restrictionKindAdvert) {
				t.Fatal("the write body changed the branch type or restrictionsWithChanges")
			}
			if tc.kind == restrictionKindAdvert {
				if post["language"] != "et" {
					t.Fatalf("write body language = %v, want et", post["language"])
				}
			} else if val, present := post["language"]; !present || val != nil {
				t.Fatal("research write body did not keep null language")
			}
			if len(post) != 4 {
				t.Fatal("the write body has fields beyond the one branch")
			}
			requireWrittenRow(t, byCode, targetCode, targetStart, tc.wantEnd, tc.wantUnl)
			if tc.child {
				requireWrittenRow(t, byCode, testSubjectCode, restrictionTestCurrentZ, ``, false)
				requireWrittenRow(t, byCode, childTwoCode, restrictionTestCurrentZ, ``, true)
			} else {
				requireWrittenRow(t, byCode, childOneCode, restrictionChildStart, restrictionChildEnd, false)
				requireWrittenRow(t, byCode, childTwoCode, restrictionTestCurrentZ, ``, true)
			}
			if len(dfc.Refused()) != 0 {
				t.Fatal("dispatch made a refused request")
			}
			if tc.child {
				requireEndpoints(t, "child dispatch", dfc, "account", restrictionApplicants, restrictionList, restrictionSetEndpoint, restrictionList)
			} else {
				requireEndpoints(t, "self dispatch", dfc, "account", restrictionList, restrictionSetEndpoint, restrictionList)
			}
		})
	}
}

func TestSetRestrictionUntouchedRowsKeepEveryValue(t *testing.T) {
	owner := restrictionRowJSON(testSubjectCode, "MARI", "MAASIKAS", "", "", false, true)
	rowA := restrictionRowJSON(childOneCode, "JUKU", "MAASIKAS", "", "2031-02-01T12:00:00.000Z", false, true)
	rowB := restrictionRowJSON(childTwoCode, "KADI", "MAASIKAS", restrictionChildStart, "", true, true)
	rowC := restrictionRowJSON(wardCode, "WAARDO", "MAASIKAS", "", "", false, false)
	body := restrictionFixture(restrictionTestCurrent, []string{owner, rowA, rowB, rowC}, nil)
	args := restrictionArgs(restrictionKindAdvert, restrictionActionBan, "", "")
	svc, fc := newSetRestrictionTool(t, true)
	fc.On("account", 200, taratest.Testdata(t, "account.json"))
	fc.On(restrictionList, 200, body)
	fc.On(restrictionSetEndpoint, 200, "")
	if _, err := callSetRestrictionDispatch(t, svc, fc, args, restrictionTestNow); err != nil {
		t.Fatalf("dispatch returned error code %q", tara.CodeOf(err))
	}
	_, rows := decodeRestrictionPost(t, fc)
	requireWrittenRow(t, rows, testSubjectCode, restrictionTestCurrentZ, "null", true)
	requireWrittenRow(t, rows, childOneCode, restrictionTestCurrentZ, "2031-02-01T12:00:00.000Z", false)
	requireWrittenRow(t, rows, childTwoCode, restrictionChildStart, ``, true)
	requireWrittenRow(t, rows, wardCode, restrictionTestCurrentZ, ``, false)
}

func TestSetRestrictionPreviewStateTracksChosenBranchOnly(t *testing.T) {
	owner, childOne, childTwo := restrictionBaseRows()
	researchRow := restrictionRowJSON(childOneCode, "JUKU", "MAASIKAS", "", "", false, true)
	bodyOne := restrictionFixture(restrictionTestCurrent, []string{owner, childOne, childTwo}, []string{researchRow})
	bodyTwo := restrictionFixture("2030-01-16T09:00:00.456", []string{owner, childOne, childTwo}, []string{researchRow})
	changedOtherRow := restrictionFixture(restrictionTestCurrent, []string{
		owner,
		childOne,
		restrictionRowJSON(childTwoCode, "KADI", "MAASIKAS", "", "", false, true),
	}, []string{researchRow})
	changedOtherBranch := restrictionFixture(restrictionTestCurrent, []string{owner, childOne, childTwo}, []string{
		restrictionRowJSON(childTwoCode, "KADI", "MAASIKAS", "", "", true, false),
	})
	changedLanguage := strings.Replace(bodyOne, `"language":"et"`, `"language":"en"`, 1)
	changedChanges := strings.Replace(bodyOne, `"restrictionsWithChanges":true`, `"restrictionsWithChanges":false`, 1)
	changedExtraBranch := strings.Replace(bodyOne, `"type":"ADVERT"`, `"type":"ADVERT","extraBranch":"A"`, 1)
	ownerExtra := strings.Replace(owner, `,"valid":true}`, `,"valid":true,"extraRow":"A"}`, 1)
	changedExtraRow := strings.Replace(bodyOne, owner, ownerExtra, 1)
	args := restrictionArgs(restrictionKindAdvert, restrictionActionBan, "", "")

	stateFor := func(body string) ([]byte, restrictionPreview) {
		svc, fc := newSetRestrictionTool(t, false)
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On(restrictionList, 200, body)
		got, err := callSetRestrictionPreview(t, svc, fc, args, restrictionTestNow)
		if err != nil {
			t.Fatalf("preview returned error code %q", tara.CodeOf(err))
		}
		if len(fc.Refused()) != 0 {
			t.Fatal("preview made a refused request")
		}
		requireEndpoints(t, "state preview", fc, "account", restrictionList)
		pv := got.(service.Preview)
		return pv.State, pv.Preview.(restrictionPreview)
	}
	stateOne, previewOne := stateFor(bodyOne)
	stateDate, previewDate := stateFor(bodyTwo)
	if string(stateOne) != string(stateDate) {
		t.Fatal("private state changed when only currentDate changed")
	}
	if string(previewOne.StartDate) == string(previewDate.StartDate) {
		t.Fatal("currentDate did not change the values filled from it in the preview")
	}
	stateOtherBranch, _ := stateFor(changedOtherBranch)
	if string(stateOtherBranch) != string(stateOne) {
		t.Fatal("private state changed when only the other branch changed")
	}
	for name, changed := range map[string]string{
		"another row":        changedOtherRow,
		"language":           changedLanguage,
		"changes flag":       changedChanges,
		"extra branch field": changedExtraBranch,
		"extra row field":    changedExtraRow,
	} {
		t.Run(name, func(t *testing.T) {
			state, _ := stateFor(changed)
			if string(state) == string(stateOne) {
				t.Fatalf("private state did not change when %s changed", name)
			}
		})
	}
}

func TestSetRestrictionChildAndArgumentChecks(t *testing.T) {
	owner, childOne, _ := restrictionBaseRows()
	childArgs := restrictionArgs(restrictionKindAdvert, restrictionActionBan, childOneCode, "")

	t.Run("malformed code makes no request", func(t *testing.T) {
		for _, code := range []string{"123", "5100101000A", ""} {
			svc, fc := newSetRestrictionTool(t, false)
			args := restrictionArgs(restrictionKindAdvert, restrictionActionBan, code, "")
			if code == "" {
				args = `{"kind":"ADVERT","action":"ban","personal_code":""}`
			}
			got, err := callSetRestrictionPreview(t, svc, fc, args, restrictionTestNow)
			if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("malformed code gave %v (code %q), want bad_request", got, tara.CodeOf(err))
			}
			requireEndpoints(t, "malformed code", fc)
		}
	})

	t.Run("invalid arguments make no request", func(t *testing.T) {
		for _, args := range []string{
			`{"kind":"OTHER","action":"ban"}`,
			`{"kind":"ADVERT","action":"allow"}`,
			`{"kind":"ADVERT","action":"lift","end_date":"2030-02-14"}`,
			`{"kind":"ADVERT","action":"ban","end_date":"2030-1-1"}`,
			`{"kind":"ADVERT","action":"ban","extra":1}`,
		} {
			svc, fc := newSetRestrictionTool(t, false)
			got, err := callSetRestrictionPreview(t, svc, fc, args, restrictionTestNow)
			if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("invalid args gave %v (code %q), want bad_request", got, tara.CodeOf(err))
			}
			requireEndpoints(t, "invalid args", fc)
		}
	})

	t.Run("data-check role checked before child and list", func(t *testing.T) {
		svc, fc := newSetRestrictionTool(t, false)
		fc.On("account", 200, taratest.Testdata(t, "account.restricted.json"))
		got, err := callSetRestrictionPreview(t, svc, fc, childArgs, restrictionTestNow)
		if got != nil || err == nil || err.Error() != errDataCheckRequired.Error() {
			t.Fatalf("data-check role gave %v, want the fixed refusal", err)
		}
		requireEndpoints(t, "data-check role", fc, "account")
	})

	applicantCases := []struct {
		name string
		body string
	}{
		{"unknown child", applicantsBody(applicantRowJSON(testSubjectCode, "MARI", "MAASIKAS", "MARI MAASIKAS", "R0", true))},
		{"ward role", applicantsBody(applicantRowJSON(testSubjectCode, "MARI", "MAASIKAS", "MARI MAASIKAS", "R0", true), applicantRowJSON(childOneCode, "JUKU", "MAASIKAS", "JUKU MAASIKAS", "R5", true))},
		{"invalid child", applicantsBody(applicantRowJSON(testSubjectCode, "MARI", "MAASIKAS", "MARI MAASIKAS", "R0", true), applicantRowJSON(childOneCode, "JUKU", "MAASIKAS", "JUKU MAASIKAS", "R4", false))},
		{"duplicate child", applicantsBody(applicantRowJSON(testSubjectCode, "MARI", "MAASIKAS", "MARI MAASIKAS", "R0", true), applicantRowJSON(childOneCode, "JUKU", "MAASIKAS", "JUKU MAASIKAS", "R4", true), applicantRowJSON(childOneCode, "JUKU", "MAASIKAS", "JUKU MAASIKAS", "R4", true))},
	}
	for _, tc := range applicantCases {
		t.Run(tc.name, func(t *testing.T) {
			svc, fc := newSetRestrictionTool(t, false)
			fc.On("account", 200, taratest.Testdata(t, "account.json"))
			fc.On(restrictionApplicants, 200, tc.body)
			got, err := callSetRestrictionPreview(t, svc, fc, childArgs, restrictionTestNow)
			if got != nil || err == nil || tara.CodeOf(err) != tara.CodeResourceDenied {
				t.Fatalf("%s gave %v (code %q), want resource_denied", tc.name, err, tara.CodeOf(err))
			}
			requireEndpoints(t, tc.name, fc, "account", restrictionApplicants)
		})
	}

	t.Run("target absent or duplicated in chosen branch", func(t *testing.T) {
		cases := []struct {
			name string
			args string
			body string
			app  bool
		}{
			{
				name: "self absent",
				args: restrictionArgs(restrictionKindAdvert, restrictionActionBan, "", ""),
				body: restrictionFixture(restrictionTestCurrent, []string{childOne}, nil),
			},
			{
				name: "self duplicated",
				args: restrictionArgs(restrictionKindAdvert, restrictionActionBan, "", ""),
				body: restrictionFixture(restrictionTestCurrent, []string{owner, owner}, nil),
			},
			{
				name: "child absent",
				args: childArgs,
				body: restrictionFixture(restrictionTestCurrent, []string{owner}, nil),
				app:  true,
			},
			{
				name: "child duplicated",
				args: childArgs,
				body: restrictionFixture(restrictionTestCurrent, []string{owner, childOne, childOne}, nil),
				app:  true,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				svc, fc := newSetRestrictionTool(t, false)
				fc.On("account", 200, taratest.Testdata(t, "account.json"))
				if tc.app {
					fc.On(restrictionApplicants, 200, restrictionApplicantsBody())
				}
				fc.On(restrictionList, 200, tc.body)
				got, err := callSetRestrictionPreview(t, svc, fc, tc.args, restrictionTestNow)
				if got != nil || err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
					t.Fatalf("%s gave %v (code %q), want bad_request", tc.name, err, tara.CodeOf(err))
				}
				if tc.app {
					requireEndpoints(t, tc.name, fc, "account", restrictionApplicants, restrictionList)
				} else {
					requireEndpoints(t, tc.name, fc, "account", restrictionList)
				}
			})
		}
	})

	t.Run("malformed list answer", func(t *testing.T) {
		cases := []string{
			`{"advertPersonRestrictions":{"type":"ADVERT","language":"et","restrictionsWithChanges":true,"restrictions":[{"code":"48001010001","firstName":"MARI","lastName":"MAASIKAS","startDate":null,"endDate":null,"unlimited":false,"valid":true}]},"researchPersonRestrictions":{"type":"RESEARCH","language":null,"restrictionsWithChanges":false,"restrictions":[]}}`,
			restrictionFixture("2030-01-15T14:05:33.123", []string{owner}, nil)[0:120],
			strings.Replace(restrictionFixture(restrictionTestCurrent, []string{owner}, nil), `"type":"ADVERT"`, `"type":"ADVERT","drop":`, 1),
			strings.Replace(restrictionFixture(restrictionTestCurrent, []string{owner}, nil), `"language":"et",`, ``, 1),
			strings.Replace(restrictionFixture(restrictionTestCurrent, []string{owner}, nil), `"restrictionsWithChanges":true`, `"restrictionsWithChanges":"yes"`, 1),
		}
		for i, body := range cases {
			svc, fc := newSetRestrictionTool(t, false)
			fc.On("account", 200, taratest.Testdata(t, "account.json"))
			fc.On(restrictionList, 200, body)
			got, err := callSetRestrictionPreview(t, svc, fc,
				restrictionArgs(restrictionKindAdvert, restrictionActionBan, "", ""), restrictionTestNow)
			if got != nil || err == nil || err.Error() != errUnreadableRestrictions.Error() {
				t.Fatalf("malformed case %d gave %v, want unreadable restrictions", i, err)
			}
			requireEndpoints(t, "malformed list", fc, "account", restrictionList)
		}
	})
}

func TestSetRestrictionMissingDateKeysRefused(t *testing.T) {
	owner := restrictionRowJSON(testSubjectCode, "MARI", "MAASIKAS", "", "", false, true)
	child := restrictionRowJSON(childOneCode, "JUKU", "MAASIKAS", "", "", false, true)
	childNoStart := strings.Replace(child, `"startDate":null,`, ``, 1)
	childNoEnd := strings.Replace(child, `"endDate":null,`, ``, 1)
	ownerNoStart := strings.Replace(owner, `"startDate":null,`, ``, 1)
	ownerNoEnd := strings.Replace(owner, `"endDate":null,`, ``, 1)
	for name, badRow := range map[string]string{
		"untouched row missing startDate": childNoStart,
		"untouched row missing endDate":   childNoEnd,
		"target row missing startDate":    ownerNoStart,
		"target row missing endDate":      ownerNoEnd,
	} {
		t.Run(name, func(t *testing.T) {
			body := restrictionFixture(restrictionTestCurrent, []string{owner, badRow}, nil)
			if name == "target row missing startDate" || name == "target row missing endDate" {
				body = restrictionFixture(restrictionTestCurrent, []string{badRow, child}, nil)
			}
			svc, fc := newSetRestrictionTool(t, false)
			fc.On("account", 200, taratest.Testdata(t, "account.json"))
			fc.On(restrictionList, 200, body)
			got, err := callSetRestrictionPreview(t, svc, fc,
				restrictionArgs(restrictionKindAdvert, restrictionActionBan, "", ""), restrictionTestNow)
			if got != nil || err == nil || err.Error() != errUnreadableRestrictions.Error() {
				t.Fatalf("%s gave %v, want unreadable restrictions", name, err)
			}
			for _, req := range fc.Requests() {
				if req.Endpoint == restrictionSetEndpoint {
					t.Fatal("a row with a missing date key produced a write request")
				}
			}
			requireEndpoints(t, name, fc, "account", restrictionList)
		})
	}
}

func TestSetRestrictionDispatchUsesApprovedPlanOnly(t *testing.T) {
	owner, childOne, childTwo := restrictionBaseRows()
	initial := restrictionFixture(restrictionTestCurrent, []string{owner, childOne, childTwo}, nil)
	changedOtherRow := restrictionFixture(restrictionTestCurrent, []string{
		owner,
		childOne,
		restrictionRowJSON(childTwoCode, "KADI", "MAASIKAS", "", "", false, true),
	}, nil)
	args := restrictionArgs(restrictionKindAdvert, restrictionActionBan, "", restrictionChosenEnd)
	svc, fc := newSetRestrictionTool(t, true)
	reads := 0
	readsAtPost := -1
	fc.On("account", 200, taratest.Testdata(t, "account.json"))
	fc.OnFunc(restrictionList, func(tara.Request) (*tara.Response, error) {
		reads++
		if reads == 1 {
			return &tara.Response{Status: 200, Body: []byte(initial)}, nil
		}
		return &tara.Response{Status: 200, Body: []byte(changedOtherRow)}, nil
	})
	fc.OnFunc(restrictionSetEndpoint, func(tara.Request) (*tara.Response, error) {
		readsAtPost = reads
		return &tara.Response{Status: 200, Body: []byte(`{}`)}, nil
	})
	op := restrictionOp(fc, restrictionTestNow)
	chosen := taratest.ToolNamed(t, svc, setRestrictionTool)
	if _, err := chosen.Handler(context.Background(), op, json.RawMessage(args)); err != nil {
		t.Fatalf("preview returned error code %q", tara.CodeOf(err))
	}
	result, err := chosen.Dispatch(context.Background(), op, json.RawMessage(args))
	if err != nil {
		t.Fatalf("dispatch returned error code %q", tara.CodeOf(err))
	}
	if wr, ok := result.(service.WriteResult); !ok || wr.Status != "sent" {
		t.Fatalf("dispatch result = %#v, want sent", result)
	}
	if readsAtPost != 1 {
		t.Fatalf("dispatch read the list again before the POST (%d reads at POST), want only the confirmed plan", readsAtPost)
	}
	_, rows := decodeRestrictionPost(t, fc)
	requireWrittenRow(t, rows, childTwoCode, restrictionTestCurrentZ, ``, true)
}

func TestSetRestrictionDayBoundaries(t *testing.T) {
	owner := restrictionRowJSON(testSubjectCode, "MARI", "MAASIKAS", "", "", false, true)
	body := restrictionFixture("2030-01-15T23:30:00.000", []string{owner}, nil)
	args := func(day string) string {
		return restrictionArgs(restrictionKindAdvert, restrictionActionBan, "", day)
	}

	t.Run("minimum today uses Tallinn calendar day", func(t *testing.T) {
		// 23:30 UTC on the 15th is 01:30 on the 16th in Tallinn.
		now := time.Date(2030, 1, 15, 23, 30, 0, 0, time.UTC)
		svc, fc := newSetRestrictionTool(t, false)
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On(restrictionList, 200, body)
		got, err := callSetRestrictionPreview(t, svc, fc, args("2030-01-16"), now)
		if err != nil {
			t.Fatalf("minimum today returned error code %q", tara.CodeOf(err))
		}
		p := got.(service.Preview).Preview.(restrictionPreview)
		if string(p.EndDate) != `"2030-01-16T12:00:00.000Z"` {
			t.Fatalf("endDate = %s, want noon of the chosen day", p.EndDate)
		}
		svc, fc = newSetRestrictionTool(t, false)
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On(restrictionList, 200, body)
		got, err = callSetRestrictionPreview(t, svc, fc, args("2030-01-15"), now)
		if got != nil || err == nil || err.Error() != errRestrictionEndDate.Error() {
			t.Fatalf("yesterday gave %v, want the fixed end_date refusal", err)
		}
		requireEndpoints(t, "yesterday", fc, "account", restrictionList)
	})

	t.Run("maximum year 2100", func(t *testing.T) {
		now := time.Date(2030, 1, 15, 10, 0, 0, 0, time.UTC)
		svc, fc := newSetRestrictionTool(t, false)
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On(restrictionList, 200, body)
		got, err := callSetRestrictionPreview(t, svc, fc, args("2100-12-31"), now)
		if err != nil {
			t.Fatalf("2100-12-31 returned error code %q", tara.CodeOf(err))
		}
		p := got.(service.Preview).Preview.(restrictionPreview)
		if string(p.EndDate) != `"2100-12-31T12:00:00.000Z"` {
			t.Fatalf("2100 endDate = %s, want noon", p.EndDate)
		}
		svc, fc = newSetRestrictionTool(t, false)
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On(restrictionList, 200, body)
		got, err = callSetRestrictionPreview(t, svc, fc, args("2101-01-01"), now)
		if got != nil || err == nil || err.Error() != errRestrictionEndDate.Error() {
			t.Fatalf("2101 gave %v, want the fixed end_date refusal", err)
		}
		requireEndpoints(t, "2101", fc)
	})

	t.Run("confirmation after midnight refuses a past end day", func(t *testing.T) {
		beforeMidnight := time.Date(2030, 1, 15, 21, 59, 0, 0, time.UTC) // 23:59 Tallinn
		afterMidnight := time.Date(2030, 1, 15, 22, 1, 0, 0, time.UTC)   // 00:01 Tallinn next day
		svc, fc := newSetRestrictionTool(t, false)
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On(restrictionList, 200, body)
		got, err := callSetRestrictionPreview(t, svc, fc, args("2030-01-15"), beforeMidnight)
		if err != nil {
			t.Fatalf("preview before midnight returned error code %q", tara.CodeOf(err))
		}
		state := got.(service.Preview).State
		svc, fc = newSetRestrictionTool(t, false)
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On(restrictionList, 200, body)
		got, err = callSetRestrictionPreview(t, svc, fc, args("2030-01-15"), afterMidnight)
		if got != nil || err == nil || err.Error() != errRestrictionEndDate.Error() {
			t.Fatalf("confirmation after midnight gave %v, want refusal", err)
		}
		if len(state) == 0 {
			t.Fatal("preview before midnight had no private state")
		}
		requireEndpoints(t, "after midnight", fc, "account", restrictionList)

		// The portal's own currentDate moving to the next day also refuses.
		nextDayBody := restrictionFixture("2030-01-16T00:01:00.000", []string{owner}, nil)
		svc, fc = newSetRestrictionTool(t, false)
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On(restrictionList, 200, nextDayBody)
		got, err = callSetRestrictionPreview(t, svc, fc, args("2030-01-15"), beforeMidnight)
		if got != nil || err == nil || err.Error() != errRestrictionEndDate.Error() {
			t.Fatalf("next-day currentDate gave %v, want refusal", err)
		}
	})

	t.Run("ban with end clears unlimited even when active forever", func(t *testing.T) {
		unlimitedOwner := restrictionRowJSON(testSubjectCode, "MARI", "MAASIKAS", "", "", true, true)
		body := restrictionFixture(restrictionTestCurrent, []string{unlimitedOwner}, nil)
		svc, fc := newSetRestrictionTool(t, false)
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On(restrictionList, 200, body)
		got, err := callSetRestrictionPreview(t, svc, fc, args(restrictionChosenEnd), restrictionTestNow)
		if err != nil {
			t.Fatalf("ban with end returned error code %q", tara.CodeOf(err))
		}
		p := got.(service.Preview).Preview.(restrictionPreview)
		if p.Unlimited || string(p.EndDate) != fmt.Sprintf("%q", restrictionChosenNoon) || !p.ActiveBefore {
			t.Fatal("ban with an end day did not set unlimited false and keep the active preview")
		}
	})
}

func TestSetRestrictionDispatchResultAndUnclearDelivery(t *testing.T) {
	owner := restrictionRowJSON(testSubjectCode, "MARI", "MAASIKAS", "", "", false, true)
	initial := restrictionFixture(restrictionTestCurrent, []string{owner}, nil)
	updatedOwner := restrictionRowJSON(testSubjectCode, "MARI", "MAASIKAS", restrictionTestCurrentZ, restrictionChosenNoon, false, true)
	updated := restrictionFixture(restrictionTestCurrent, []string{updatedOwner}, nil)
	args := restrictionArgs(restrictionKindAdvert, restrictionActionBan, "", restrictionChosenEnd)

	t.Run("returns state found after accepted write", func(t *testing.T) {
		svc, fc := newSetRestrictionTool(t, true)
		reads := 0
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.OnFunc(restrictionList, func(tara.Request) (*tara.Response, error) {
			reads++
			if reads == 1 {
				return &tara.Response{Status: 200, Body: []byte(initial)}, nil
			}
			return &tara.Response{Status: 200, Body: []byte(updated)}, nil
		})
		fc.On(restrictionSetEndpoint, 204, "")
		result, err := callSetRestrictionDispatch(t, svc, fc, args, restrictionTestNow)
		if err != nil {
			t.Fatalf("dispatch returned error code %q", tara.CodeOf(err))
		}
		wr := result.(service.WriteResult)
		if wr.Status != "sent" {
			t.Fatalf("write result status = %q, want sent", wr.Status)
		}
		state := decodeResultMap(t, "write state", wr.State)
		advert := state["advert_person_restrictions"].(map[string]any)
		rows := advert["restrictions"].([]any)
		row := rows[0].(map[string]any)
		if row["end_date"] != restrictionChosenNoon || row["unlimited"] != false || row["start_date"] != restrictionTestCurrentZ {
			t.Fatal("returned state is not the list read after the write")
		}
		restrictionPostRequest(t, fc)
		if reads != 2 {
			t.Fatalf("dispatch read the list %d time(s), want before and after the write", reads)
		}
	})

	t.Run("malformed read after accepted post is accepted without error", func(t *testing.T) {
		svc, fc := newSetRestrictionTool(t, true)
		reads := 0
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.OnFunc(restrictionList, func(tara.Request) (*tara.Response, error) {
			reads++
			if reads == 1 {
				return &tara.Response{Status: 200, Body: []byte(initial)}, nil
			}
			return &tara.Response{Status: 200, Body: []byte(`{"advertPersonRestrictions":`)}, nil
		})
		fc.On(restrictionSetEndpoint, 200, `{"restrictionsWithChanges":true}`)
		result, err := callSetRestrictionDispatch(t, svc, fc, args, restrictionTestNow)
		if err != nil {
			t.Fatalf("accepted write with failed read returned error code %q", tara.CodeOf(err))
		}
		wr := result.(service.WriteResult)
		if wr.Status != "accepted" || wr.State != nil {
			t.Fatalf("write result = %#v, want accepted with no state", wr)
		}
		restrictionPostRequest(t, fc)
		if reads != 2 {
			t.Fatalf("dispatch read the list %d time(s), want one post-read only", reads)
		}
	})

	t.Run("failed post-write read status is accepted with one post", func(t *testing.T) {
		svc, fc := newSetRestrictionTool(t, true)
		reads := 0
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.OnFunc(restrictionList, func(tara.Request) (*tara.Response, error) {
			reads++
			if reads == 1 {
				return &tara.Response{Status: 200, Body: []byte(initial)}, nil
			}
			return &tara.Response{Status: 500, Body: []byte("PORTAL-MARKER")}, nil
		})
		fc.On(restrictionSetEndpoint, 200, "")
		result, err := callSetRestrictionDispatch(t, svc, fc, args, restrictionTestNow)
		if err != nil {
			t.Fatalf("accepted write with failed read returned error code %q", tara.CodeOf(err))
		}
		wr := result.(service.WriteResult)
		if wr.Status != "accepted" || wr.State != nil {
			t.Fatalf("write result = %#v, want accepted with no state", wr)
		}
		restrictionPostRequest(t, fc)
	})

	t.Run("syntactically valid malformed post-read is accepted", func(t *testing.T) {
		badBodies := map[string]string{
			"other branch changes flag string": strings.Replace(initial, `"restrictionsWithChanges":false`, `"restrictionsWithChanges":"no"`, 1),
			"other branch missing language":    strings.Replace(initial, `"language":null,`, ``, 1),
			"chosen row missing startDate":     strings.Replace(initial, `"startDate":null,`, ``, 1),
			"chosen row missing endDate":       strings.Replace(initial, `"endDate":null,`, ``, 1),
		}
		for name, bad := range badBodies {
			t.Run(name, func(t *testing.T) {
				svc, fc := newSetRestrictionTool(t, true)
				reads := 0
				fc.On("account", 200, taratest.Testdata(t, "account.json"))
				fc.OnFunc(restrictionList, func(tara.Request) (*tara.Response, error) {
					reads++
					if reads == 1 {
						return &tara.Response{Status: 200, Body: []byte(initial)}, nil
					}
					return &tara.Response{Status: 200, Body: []byte(bad)}, nil
				})
				fc.On(restrictionSetEndpoint, 200, "")
				result, err := callSetRestrictionDispatch(t, svc, fc, args, restrictionTestNow)
				if err != nil {
					t.Fatalf("accepted write with malformed read returned error code %q", tara.CodeOf(err))
				}
				wr := result.(service.WriteResult)
				if wr.Status != "accepted" || wr.State != nil {
					t.Fatalf("write result = %#v, want accepted with no state", wr)
				}
				restrictionPostRequest(t, fc)
				if reads != 2 {
					t.Fatalf("dispatch read the list %d time(s), want one post-read", reads)
				}
			})
		}
	})

	t.Run("lost delivery and 5xx are unknown without repeat", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			spoil func(*taratest.FakeClient)
		}{
			{"lost", func(fc *taratest.FakeClient) { fc.FailTransport(restrictionSetEndpoint) }},
			{"500", func(fc *taratest.FakeClient) { fc.On(restrictionSetEndpoint, 500, "PORTAL-MARKER") }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				svc, fc := newSetRestrictionTool(t, true)
				fc.On("account", 200, taratest.Testdata(t, "account.json"))
				fc.On(restrictionList, 200, initial)
				fc.On(restrictionSetEndpoint, 200, "")
				tc.spoil(fc)
				result, err := callSetRestrictionDispatch(t, svc, fc, args, restrictionTestNow)
				if result != nil || err == nil || tara.CodeOf(err) != tara.CodeDeliveryUnknown ||
					err.Error() != errRestrictionUnknown.Error() {
					t.Fatalf("%s gave %v (code %q), want fixed delivery_unknown", tc.name, err, tara.CodeOf(err))
				}
				if strings.Contains(err.Error(), "PORTAL-MARKER") {
					t.Fatal("delivery error repeated portal text")
				}
				restrictionPostRequest(t, fc)
				requireEndpoints(t, tc.name, fc, "account", restrictionList, restrictionSetEndpoint)
			})
		}
	})

	t.Run("customCode refusal is fixed and has no portal text", func(t *testing.T) {
		svc, fc := newSetRestrictionTool(t, true)
		fc.On("account", 200, taratest.Testdata(t, "account.json"))
		fc.On(restrictionList, 200, initial)
		fc.On(restrictionSetEndpoint, 400, `{"customCode":4711,"message":"PORTAL-MARKER"}`)
		result, err := callSetRestrictionDispatch(t, svc, fc, args, restrictionTestNow)
		if result != nil || err == nil || tara.CodeOf(err) != tara.CodeResourceDenied ||
			err.Error() != errRestrictionRefused.Error() {
			t.Fatalf("customCode refusal gave %v (code %q), want the fixed refusal", err, tara.CodeOf(err))
		}
		if strings.Contains(err.Error(), "PORTAL-MARKER") || strings.Contains(err.Error(), "4711") {
			t.Fatal("refusal repeated portal error text or number")
		}
		restrictionPostRequest(t, fc)
		requireEndpoints(t, "customCode refusal", fc, "account", restrictionList, restrictionSetEndpoint)
	})
}

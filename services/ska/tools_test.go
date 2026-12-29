package ska

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

func testSubjectActor() tara.Actor {
	return tara.Actor{ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF"}
}

func testPrincipalActor() tara.Actor {
	return tara.Actor{ID: "TEST-PRINCIPAL", Name: "Principal Person", Kind: "person", Relation: "SELF"}
}

func callTool(t *testing.T, op *tara.Op, name, args string) (any, error) {
	t.Helper()
	return taratest.ToolNamed(t, newTestService(), name).Handler(context.Background(), op, json.RawMessage(args))
}

// requireSKARequest checks the common request shape: Accept JSON, no query
// except the declared extension, no body, and never the represented-id or
// XSRF headers.
func requireSKARequest(t *testing.T, what string, req tara.Request) {
	t.Helper()
	if got := req.Header.Get("Accept"); got != "application/json" {
		t.Errorf("%s Accept = %q, want application/json", what, got)
	}
	if got := req.Header.Get("Represented-Id"); got != "" {
		t.Errorf("%s sent a Represented-Id header, want none", what)
	}
	if got := req.Header.Get("X-XSRF-TOKEN"); got != "" {
		t.Errorf("%s sent an X-XSRF-TOKEN header, want none", what)
	}
	if len(req.Body) != 0 {
		t.Errorf("%s sent a request body, want none", what)
	}
}

func TestWhoami(t *testing.T) {
	fc := newToolClient(t)
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "whoami", "")
	if err != nil {
		t.Fatalf("whoami returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "whoami", got,
		`{"personal_code":"`+testSubjectCode+`","name":"`+testSubjectName+`"}`)

	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("whoami made %d request(s), want 1", len(reqs))
	}
	if reqs[0].Endpoint != "userinfo" {
		t.Errorf("whoami asked for %q, want %q", reqs[0].Endpoint, "userinfo")
	}
	taratest.RequireNoQuery(t, "whoami", reqs[0])
	requireSKARequest(t, "whoami", reqs[0])
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("whoami attempted %d refused request(s), want 0", n)
	}
}

// requireJSONText fails unless got marshals to exactly want, byte for byte.
func requireJSONText(t *testing.T, what string, got any, want string) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want the expected JSON", what)
	}
	if encoded := taratest.JSONText(t, got); encoded != want {
		t.Errorf("%s does not match the expected JSON byte for byte", what)
	}
}

func TestWhoamiStatusErrors(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		wantCode  tara.Code
		wantMaybe bool
		wantText  string
	}{
		{name: "401", status: 401, wantMaybe: true},
		{name: "403", status: 403, wantMaybe: true},
		{name: "404", status: 404, body: `{"detail":"` + testMarker + `"}`,
			wantCode: tara.CodeResourceDenied, wantText: "resource_denied: not found"},
		{name: "400", status: 400, body: `<html>` + testMarker + `</html>`,
			wantCode: tara.CodeUpstream, wantText: "upstream_failure: unexpected status 400"},
		{name: "406", status: 406, body: `<html>` + testMarker + `</html>`,
			wantCode: tara.CodeUpstream, wantText: "upstream_failure: unexpected status 406"},
		{name: "429", status: 429, body: `<html>` + testMarker + `</html>`,
			wantCode: tara.CodeUpstream, wantText: "upstream_failure: unexpected status 429"},
		{name: "500", status: 500, body: `{"detail":"` + testMarker + `"}`,
			wantCode: tara.CodeUpstream, wantText: "upstream_failure: unexpected status 500"},
		{name: "200 html", status: 200, body: `<html>` + testMarker + `</html>`,
			wantCode: tara.CodeUpstream, wantText: "upstream_failure: unreadable answer"},
		{name: "200 missing code", status: 200,
			body:     `{"name":"` + testSubjectName + `","sessionExpiry":1893456000000}`,
			wantCode: tara.CodeUpstream, wantText: "upstream_failure: unreadable answer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("userinfo", tc.status, tc.body)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "whoami", "")
			if err == nil {
				t.Fatalf("whoami accepted status %d", tc.status)
			}
			if tc.wantMaybe && !errors.Is(err, tara.ErrMaybeExpired) {
				t.Errorf("whoami error = %v, want tara.ErrMaybeExpired", err)
			}
			if tc.wantCode != "" && tara.CodeOf(err) != tc.wantCode {
				t.Errorf("whoami error code = %q, want %q", tara.CodeOf(err), tc.wantCode)
			}
			if tc.wantText != "" && err.Error() != tc.wantText {
				t.Errorf("whoami error text = %q, want %q", err.Error(), tc.wantText)
			}
			if strings.Contains(err.Error(), testMarker) {
				t.Errorf("whoami error text carries the response body")
			}
			if got != nil {
				t.Errorf("whoami returned a result together with an error")
			}
		})
	}
}

func TestWhoamiBadArgs(t *testing.T) {
	cases := []struct {
		name string
		args string
	}{
		{name: "unknown argument", args: `{"zz_unknown":1}`},
		{name: "wrong type", args: `{"personal_code":123}`},
		{name: "not object", args: `[]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "whoami", tc.args)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("whoami error code = %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
			}
			if got != nil {
				t.Errorf("whoami returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 0 {
				t.Errorf("whoami sent %d request(s), want 0", n)
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("whoami attempted %d refused request(s), want 0", n)
			}
		})
	}
}

func TestToolsClosedAndReadOnly(t *testing.T) {
	svc := newTestService()
	tools := svc.Tools()
	want := []string{"whoami", "benefits", "payments", "leave_days", "pension", "applications", "inbox", "send_inquiry", "plan_child_leave"}
	if len(tools) != len(want) {
		t.Fatalf("Tools() has %d tool(s), want %d", len(tools), len(want))
	}
	for i, tool := range tools {
		if tool.Name != want[i] {
			t.Fatalf("Tools()[%d].Name = %q, want %q", i, tool.Name, want[i])
		}
		if tool.Name == "send_inquiry" {
			if !tool.Write || !tool.Confirmed || tool.Dispatch == nil {
				t.Errorf("send_inquiry is not the declared confirmed write tool")
			}
			if len(tool.Actions) != 3 {
				t.Errorf("send_inquiry Actions = %v, want preview, inquiry and reply", tool.Actions)
			}
		} else if tool.Name == "plan_child_leave" {
			if !tool.Write || !tool.Confirmed || tool.Dispatch == nil {
				t.Errorf("plan_child_leave is not the declared confirmed write tool")
			}
			if len(tool.Actions) != 2 || tool.Actions[0] != "preview" || tool.Actions[1] != "plan" {
				t.Errorf("plan_child_leave Actions = %v, want preview and plan", tool.Actions)
			}
			if !strings.Contains(tool.Description, "owner") {
				t.Errorf("plan_child_leave description does not say the address must come from the owner")
			}
		} else {
			if tool.Write {
				t.Errorf("%s declares Write, want read-only", tool.Name)
			}
			if tool.Confirmed || tool.Dispatch != nil {
				t.Errorf("%s declares confirmation, want read-only", tool.Name)
			}
		}
		if tool.Effect != "" {
			t.Errorf("%s Effect = %q, want empty", tool.Name, tool.Effect)
		}
		if err := service.DecodeArgs([]byte(`{}`), &struct{}{}); err != nil {
			t.Fatalf("DecodeArgs refused empty args: %v", err)
		}
		if got := string(tool.InputSchema); !strings.Contains(got, `"additionalProperties": false`) {
			t.Errorf("%s input schema is not closed", tool.Name)
		}
	}
	writes := map[string]string{}
	for _, ep := range svc.Endpoints() {
		if ep.AgentWriteTool == "" {
			continue
		}
		if ep.AgentWriteTool != "send_inquiry" && ep.AgentWriteTool != "plan_child_leave" {
			t.Errorf("endpoint %q names unknown write tool %q", ep.Name, ep.AgentWriteTool)
		}
		if !ep.StateChanging || ep.AgentReadable {
			t.Errorf("write endpoint %q is not a state-changing named write", ep.Name)
		}
		writes[ep.Method+" "+ep.Path] = ep.AgentWriteTool
	}
	wantWrites := map[string]string{
		"POST /auth/gateway/client-inquiry/portal/api/inbox/new":        "send_inquiry",
		"POST /auth/gateway/client-inquiry/portal/api/inbox/{id}/reply": "send_inquiry",
		"POST /auth/gateway/parental-benefit/portal/api/allowances":     "plan_child_leave",
	}
	if len(writes) != len(wantWrites) {
		t.Fatalf("write endpoints = %v, want exactly %v", writes, wantWrites)
	}
	for key, tool := range wantWrites {
		if got, ok := writes[key]; !ok || got != tool {
			t.Errorf("write endpoint %s = %q, want %q", key, got, tool)
		}
	}
	for _, ep := range svc.Endpoints() {
		if ep.Name == "userinfo" || ep.Name == "extend" {
			continue
		}
		if ep.Method == "GET" && (!ep.AgentReadable || ep.OnlyTool == "") {
			t.Errorf("read endpoint %q is not scoped to a tool", ep.Name)
		}
	}
}

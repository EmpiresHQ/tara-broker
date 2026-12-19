package eesti

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// newToolClient is the agent-mode fake the core hands a tool handler.
func newToolClient(t *testing.T) *taratest.FakeClient {
	t.Helper()
	svc := newTestService()
	requireDeclared(t, svc)
	return taratest.NewFakeClient(svc, true)
}

// testSubjectActor is the verified subject of a tool call.
func testSubjectActor() tara.Actor {
	return tara.Actor{ID: testSubjectCode, Name: testSubjectName, Kind: "person", Relation: "SELF"}
}

// testPrincipalActor is the identity the session logged in as.
func testPrincipalActor() tara.Actor {
	return tara.Actor{ID: "TEST-PRINCIPAL", Name: "Principal Person", Kind: "person", Relation: "SELF"}
}

// callTool runs the named tool of op.
func callTool(t *testing.T, op *tara.Op, name, args string) (any, error) {
	t.Helper()
	return taratest.ToolNamed(t, newTestService(), name).Handler(context.Background(), op, json.RawMessage(args))
}

// mustJSON marshals a test argument value.
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	return taratest.JSONText(t, v)
}

// requireNoBody fails unless req carried no body.
func requireNoBody(t *testing.T, what string, req tara.Request) {
	t.Helper()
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
	taratest.RequireAccept(t, "whoami", reqs[0], "application/json")
	taratest.RequireNoQuery(t, "whoami", reqs[0])
	requireNoBody(t, "whoami", reqs[0])
	if n := len(fc.Refused()); n != 0 {
		t.Errorf("whoami attempted %d refused request(s), want 0", n)
	}
}

// TestToolsRefuseCompanySession checks that none of the tools of this task
// reads anything when the portal session represents a company.
func TestToolsRefuseCompanySession(t *testing.T) {
	const wantText = "bad_request: eesti.ee is acting as a company in this session; " +
		"switch back to yourself on the portal"
	cases := []struct {
		name string
		tool string
		args string
	}{
		{name: "whoami", tool: "whoami"},
		{name: "registers", tool: "registers"},
		{name: "data_use", tool: "data_use"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.company.json"))

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, tc.tool, tc.args)
			if err == nil {
				t.Fatalf("%s accepted a company session", tc.tool)
			}
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Errorf("%s error code = %q, want %q",
					tc.tool, tara.CodeOf(err), tara.CodeBadRequest)
			}
			if err.Error() != wantText {
				t.Errorf("%s error text does not match the refusal message", tc.tool)
			}
			if got != nil {
				t.Errorf("%s returned a result together with an error", tc.tool)
			}
			reqs := fc.Requests()
			if len(reqs) != 1 {
				t.Fatalf("%s made %d request(s), want 1", tc.tool, len(reqs))
			}
			if reqs[0].Endpoint != "userinfo" {
				t.Errorf("%s asked for %q, want %q", tc.tool, reqs[0].Endpoint, "userinfo")
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("%s attempted %d refused request(s), want 0", tc.tool, n)
			}
		})
	}
}

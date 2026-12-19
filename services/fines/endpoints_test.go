package fines

import (
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// confirmFixture is one fine confirmation flow: the GET fixture, the fine
// number, the PUT endpoint and the PUT answer body.
type confirmFixture struct {
	fixture  string
	number   string
	endpoint string
	answer   string
}

var confirmFixtures = []confirmFixture{
	{
		fixture:  "fine.unopened.json",
		number:   "3234567890",
		endpoint: "received",
		answer: `{"valid":true,"msg":null,"data":{"trahviteateNr":"3234567890",` +
			`"trahvStaatusEnum":"TASUMATA"}}`,
	},
	{
		fixture:  "fine.overdue.json",
		number:   "5234567890",
		endpoint: "noted",
		answer: `{"valid":true,"msg":null,"data":{"trahviteateNr":"5234567890",` +
			`"trahvStaatusEnum":"JOUSTUNUD_KINNITATUD"}}`,
	},
}

// TestOnlyFineMayConfirm: the E11 exception is narrowed to the fine tool.
// Only received and noted carry OnlyTool "fine"; only fine carries the fixed
// acknowledgement effect; a read grant of fine can confirm both received and
// noted fines, while the list tool and every other named tool are refused
// before any PUT is dispatched.
func TestOnlyFineMayConfirm(t *testing.T) {
	svc := newTestService()

	narrowed := 0
	for _, ep := range svc.Endpoints() {
		switch ep.Name {
		case "received", "noted":
			narrowed++
			if !ep.AgentReadable {
				t.Errorf("endpoint %q is not agent-readable, want the E11 acknowledgement", ep.Name)
			}
			if ep.Method != "PUT" {
				t.Errorf("endpoint %q method = %q, want %q", ep.Name, ep.Method, "PUT")
			}
			if ep.OnlyTool != "fine" {
				t.Errorf("endpoint %q OnlyTool = %q, want %q", ep.Name, ep.OnlyTool, "fine")
			}
			if ep.AgentWriteTool != "" {
				t.Errorf("endpoint %q declares AgentWriteTool, want the labelled read effect", ep.Name)
			}
		default:
			if ep.OnlyTool != "" {
				t.Errorf("endpoint %q OnlyTool = %q, want no restriction", ep.Name, ep.OnlyTool)
			}
		}
	}
	if narrowed != 2 {
		t.Errorf("found %d acknowledgement endpoints, want 2", narrowed)
	}

	withEffect := make([]string, 0, 1)
	for _, tool := range svc.Tools() {
		if tool.Write {
			t.Errorf("tool %q declares Write, want a read-only tool", tool.Name)
		}
		if tool.Effect == "" {
			continue
		}
		withEffect = append(withEffect, tool.Name)
		if tool.Name != "fine" || tool.Effect != "acknowledges receipt" {
			t.Errorf("tool %q Effect = %q, want the fixed %q only on fine",
				tool.Name, tool.Effect, "acknowledges receipt")
		}
	}
	if len(withEffect) != 1 || withEffect[0] != "fine" {
		t.Errorf("tools with an effect = %v, want only [fine]", withEffect)
	}

	for _, fx := range confirmFixtures {
		fx := fx
		t.Run("read grant of fine confirms "+fx.endpoint, func(t *testing.T) {
			fc := taratest.NewToolClient(svc, "fine", false)
			fc.On("fine", 200, taratest.Testdata(t, fx.fixture))
			fc.On(fx.endpoint, 200, fx.answer)

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "fine", `{"number":"`+fx.number+`"}`)
			if err != nil {
				t.Fatalf("fine returned an error (code %q), want the confirmation", tara.CodeOf(err))
			}
			reqs := fc.Requests()
			if len(reqs) != 2 {
				t.Fatalf("fine made %d request(s), want 2", len(reqs))
			}
			if reqs[0].Endpoint != "fine" || reqs[1].Endpoint != fx.endpoint {
				t.Errorf("fine asked for %q then %q, want %q then %q",
					reqs[0].Endpoint, reqs[1].Endpoint, "fine", fx.endpoint)
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("fine had %d refused request(s), want 0", n)
			}
			requireJSONObject(t, "fine", got, "confirmed", "fine")
		})
		for _, denied := range []string{"fines", "whoami"} {
			denied := denied
			t.Run(denied+" cannot confirm "+fx.endpoint, func(t *testing.T) {
				fc := taratest.NewToolClient(svc, denied, false)
				fc.On("fine", 200, taratest.Testdata(t, fx.fixture))
				fc.On(fx.endpoint, 200, fx.answer)

				op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
				got, err := callTool(t, op, "fine", `{"number":"`+fx.number+`"}`)
				if err == nil {
					t.Fatalf("fine confirmed through tool %q, want the endpoint refused", denied)
				}
				if code := tara.CodeOf(err); code != tara.CodeBadRequest {
					t.Errorf("fine through tool %q error code = %q, want %q", denied, code, tara.CodeBadRequest)
				}
				if want := "bad_request: endpoint not available to tools"; err.Error() != want {
					t.Errorf("fine through tool %q error = %q, want %q", denied, err.Error(), want)
				}
				if got != nil {
					t.Errorf("fine through tool %q returned a result together with the error", denied)
				}
				reqs := fc.Requests()
				if len(reqs) != 1 || reqs[0].Endpoint != "fine" {
					t.Errorf("fine through tool %q sent %d request(s), want only the GET to fine", denied, len(reqs))
				}
				refused := fc.Refused()
				if len(refused) != 1 {
					t.Fatalf("fine through tool %q had %d refused request(s), want 1", denied, len(refused))
				}
				if refused[0].Endpoint != fx.endpoint {
					t.Errorf("refused request asked for %q, want %q", refused[0].Endpoint, fx.endpoint)
				}
			})
		}
	}
}

// TestNoPayment: the plugin declares no payment route and no payment tool, all
// its tools are reads, and every payment-like undeclared endpoint is refused
// by the shared checker before anything is sent.
func TestNoPayment(t *testing.T) {
	svc := newTestService()
	wantEndpoints := map[string]string{
		"user":     "/api/user",
		"fines":    "/api/trahviteated",
		"fine":     "/api/trahviteade/{nr}",
		"received": "/api/trahvkattesaadud",
		"noted":    "/api/trahvjoustunud",
	}
	gotEndpoints := svc.Endpoints()
	if len(gotEndpoints) != len(wantEndpoints) {
		t.Fatalf("Endpoints() has %d endpoints, want %d", len(gotEndpoints), len(wantEndpoints))
	}
	for _, ep := range gotEndpoints {
		path, ok := wantEndpoints[ep.Name]
		if !ok {
			t.Errorf("the plugin declares unexpected endpoint %q", ep.Name)
			continue
		}
		if ep.Path != path {
			t.Errorf("endpoint %q path = %q, want %q", ep.Name, ep.Path, path)
		}
		lowerName := strings.ToLower(ep.Name)
		lowerPath := strings.ToLower(ep.Path)
		for _, forbidden := range []string{"pay", "bank", "download", "check", "remember"} {
			if strings.Contains(lowerName, forbidden) || strings.Contains(lowerPath, forbidden) {
				t.Errorf("endpoint %q mentions forbidden %q", ep.Name, forbidden)
			}
		}
	}

	wantTools := []string{"whoami", "fines", "fine"}
	tools := svc.Tools()
	if len(tools) != len(wantTools) {
		t.Fatalf("Tools() has %d tools, want %d", len(tools), len(wantTools))
	}
	for i, tool := range tools {
		if tool.Name != wantTools[i] {
			t.Errorf("Tools()[%d] = %q, want %q", i, tool.Name, wantTools[i])
		}
		if tool.Write {
			t.Errorf("tool %q declares Write, want read-only", tool.Name)
		}
		lowerName := strings.ToLower(tool.Name)
		for _, forbidden := range []string{"pay", "payment", "bank"} {
			if strings.Contains(lowerName, forbidden) {
				t.Errorf("tool %q mentions forbidden %q", tool.Name, forbidden)
			}
		}
	}

	for _, endpoint := range []string{"pay", "payment", "bank", "download"} {
		_, _, err := tara.CheckAuthorized(svc.Endpoints(),
			tara.Authority{Agent: true, ToolName: "fine"},
			tara.Request{Endpoint: endpoint})
		if tara.CodeOf(err) != tara.CodeBadRequest {
			t.Errorf("CheckAuthorized(%q) code = %q, want %q",
				endpoint, tara.CodeOf(err), tara.CodeBadRequest)
			continue
		}
		if want := "bad_request: undeclared endpoint"; err.Error() != want {
			t.Errorf("CheckAuthorized(%q) error = %q, want %q", endpoint, err.Error(), want)
		}
	}
}

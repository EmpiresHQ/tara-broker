package perearst24

import (
	"reflect"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
)

// TestOnlyDeclaredEndpoints checks the portal's declarations: the exact
// endpoint table including the send_message write routes, the production origin
// default, the exact body validators and that neither the unmeasured extend
// route nor a forbidden staff or persons path is declared.
func TestOnlyDeclaredEndpoints(t *testing.T) {
	svc := newService("")
	if got := svc.Name(); got != "perearst24" {
		t.Errorf("Name() = %q, want perearst24", got)
	}
	if got := svc.Title(); got != "Perearst24" {
		t.Errorf("Title() = %q, want Perearst24", got)
	}
	if got := svc.Origin(); got != "https://www.perearst24.ee" {
		t.Errorf("Origin() = %q, want the measured production origin", got)
	}
	if got := newService(fakePortalOrigin).Origin(); got != fakePortalOrigin {
		t.Errorf("Origin() did not keep the constructor host for fakes")
	}
	if err := tara.ValidateService(svc, false); err != nil {
		t.Errorf("ValidateService() error: %v", err)
	}

	want := []tara.Endpoint{
		{Name: "config", Method: "GET", Path: "/api/config", AgentReadable: true, SendOrigin: true},
		{
			Name: "e-contacts", Method: "GET", Path: "/api/prm/patient/e-contacts",
			Query: []string{"size", "page"}, AgentReadable: true, SendOrigin: true,
		},
		{
			Name: "timeline", Method: "GET", Path: "/api/prm/patient/e-contacts/{id}/timeline",
			AgentReadable: true, SendOrigin: true,
		},
		{
			Name: "clinics", Method: "GET", Path: "/api/prm/patient/clinics",
			Query: []string{"personId", "locale"}, AgentReadable: true, SendOrigin: true,
		},
		{
			Name: "e-contact-types", Method: "GET", Path: "/api/prm/patient/e-contact-types",
			Query: []string{"locale"}, AgentReadable: true, SendOrigin: true,
		},
		{
			Name: "info", Method: "POST", Path: "/api/prm/patient/e-contacts/{id}/info",
			StateChanging: true, AgentWriteTool: "send_message", SendOrigin: true,
		},
		{
			Name: "reopen", Method: "POST", Path: "/api/prm/patient/e-contacts/{id}/reopen",
			StateChanging: true, AgentWriteTool: "send_message", SendOrigin: true,
		},
	}
	got := svc.Endpoints()
	if len(got) != len(want) {
		t.Fatalf("Endpoints() has %d endpoint(s), want the exact read and send_message write table", len(got))
	}
	for i := range want {
		ep := got[i]
		if ep.Method == "POST" {
			if ep.ValidateBody == nil {
				t.Errorf("POST endpoint %q has no exact body validator", ep.Name)
			}
			ep.ValidateBody = nil
		}
		if !reflect.DeepEqual(ep, want[i]) {
			t.Errorf("endpoint %d (%q) does not match the exact declared table", i, want[i].Name)
		}
	}
	for _, ep := range got {
		if ep.Path == "/api/login/extend" || strings.Contains(ep.Path, "extend") {
			t.Errorf("endpoint %q calls the unmeasured extend route", ep.Name)
		}
		for _, forbidden := range []string{
			"/api/prm/clinic", "/api/prm/misp", "/api/persons", "/api/ws-prm",
			"/api/prm/public/clinic", "/api/login/dokobit/redirect",
			"/api/prm/patient/actions", "/api/prm/patient/e-contacts/fallback",
		} {
			if strings.Contains(ep.Path, forbidden) {
				t.Errorf("endpoint %q names a forbidden or out-of-scope route", ep.Name)
			}
		}
		if ep.AgentReadable && ep.StateChanging {
			t.Errorf("endpoint %q is both agent-readable and state-changing", ep.Name)
		}
		if ep.OnlyTool != "" {
			t.Errorf("endpoint %q declares an OnlyTool restriction", ep.Name)
		}
		if ep.StateChanging {
			if ep.AgentWriteTool != "send_message" {
				t.Errorf("state-changing endpoint %q is not bound to the exact send_message tool", ep.Name)
			}
		} else if ep.AgentWriteTool != "" {
			t.Errorf("read endpoint %q declares an agent write tool", ep.Name)
		}
		if ep.Method == "POST" && ep.ValidateBody != nil {
			if err := ep.ValidateBody([]byte(`{"infoText":"Synthetic text","infoFileIds":[]}`)); err != nil {
				t.Errorf("endpoint %q refused the exact info body", ep.Name)
			}
			for _, bad := range []string{
				`infoFileIds":[]}`,
				`{"infoText":"Synthetic text"}`,
				`{"infoText":"Synthetic text","infoFileIds":[1]}`,
				`{"infoText":"   ","infoFileIds":[]}`,
				`{"infoText":7,"infoFileIds":[]}`,
				`{"infoText":null,"infoFileIds":[]}`,
				`{"infoText":"Synthetic text","infoFileIds":null}`,
				`{"infoText":"Synthetic text","infoFileIds":[],"extra":1}`,
				`{"infoText":"Synthetic text","infoText":"Synthetic text","infoFileIds":[]}`,
				"{\"infoText\":\"bad\xff\",\"infoFileIds\":[]}",
				`{"infoText":"Synthetic text","infoFileIds":[],"answer":"x"}`,
				`not json`,
			} {
				if err := ep.ValidateBody([]byte(bad)); err == nil {
					t.Errorf("endpoint %q accepted a body that is not the exact info shape", ep.Name)
				}
			}
		}
	}

	// Endpoints returns a copy of the package table.
	if len(got) > 0 {
		got[0].Path = "/changed"
		again := svc.Endpoints()
		if len(again) == 0 || again[0].Path != "/api/config" {
			t.Error("Endpoints() returned the package slice instead of a copy")
		}
	}
}

package perearst24

import (
	"reflect"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
)

// TestOnlyDeclaredEndpoints checks the portal's declarations: the exact T7a
// endpoint table, the production origin default, and that neither the
// unmeasured extend route nor a forbidden staff or persons path is declared.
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
	}
	got := svc.Endpoints()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Endpoints() has %d endpoint(s), want the exact T7a/T7b/T7d table", len(got))
	}
	for _, ep := range got {
		if ep.Path == "/api/login/extend" || strings.Contains(ep.Path, "extend") {
			t.Errorf("endpoint %q calls the unmeasured extend route", ep.Name)
		}
		for _, forbidden := range []string{
			"/api/prm/clinic", "/api/prm/misp", "/api/persons", "/api/ws-prm",
			"/api/prm/public/clinic", "/api/login/dokobit/redirect",
		} {
			if strings.Contains(ep.Path, forbidden) {
				t.Errorf("endpoint %q names a forbidden route", ep.Name)
			}
		}
		if ep.AgentReadable && ep.StateChanging {
			t.Errorf("endpoint %q is both agent-readable and state-changing", ep.Name)
		}
		if ep.AgentWriteTool != "" || ep.OnlyTool != "" {
			t.Errorf("endpoint %q declares an agent tool restriction before any tool exists", ep.Name)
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

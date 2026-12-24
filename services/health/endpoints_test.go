package health

import (
	"net/http"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
)

// TestHealthEndpointsUseAllowedHeaders keeps the subject header and content
// negotiation cases of every health request inside the common §5 header and
// body checker.
func TestHealthEndpointsUseAllowedHeaders(t *testing.T) {
	svc := newTestService()
	endpoints := svc.Endpoints()
	if len(endpoints) == 0 {
		t.Fatal("health declares no endpoints")
	}
	subjectHeaderEndpoints := map[string]bool{
		"appointments": true, "referrals": true, "prescriptions": true,
		"health-history": true, "health-history-item": true, "immunizations": true,
		"immunization-recommendations": true, "dental-benefit": true,
		"dental-prosthesis-benefit": true, "blood-type": true, "quicklinks": true,
		"practitioner": true, "contact-details": true, "ehic": true,
		"work-incapacity": true, "work-ability": true, "dental": true,
		"dental-visits": true, "health-certificate": true,
		"digital-registry-services": true, "digital-registry-providers": true,
		"digital-registry-appointments": true, "patient-lookup": true,
	}
	contentTypeEndpoints := map[string]string{
		"switch":                 contentTypeSwitchCurrentUser,
		"digital-registry-slots": contentTypeJSON,
		"dr-create-held":         contentTypeJSON,
		"dr-create":              contentTypeJSON,
		"dr-cancel":              contentTypeJSON,
	}
	originEndpoints := map[string]bool{
		"switch": true, "digital-registry-slots": true, "dr-create-held": true, "dr-create": true,
		"dr-cancel": true,
	}
	for _, ep := range endpoints {
		req := tara.Request{
			Endpoint: ep.Name,
			Header:   http.Header{},
		}
		if accept := acceptHeaders[ep.Name]; accept != "" {
			req.Header.Set("Accept", accept)
		}
		if ct, ok := contentTypeEndpoints[ep.Name]; ok {
			req.Header.Set("Content-Type", ct)
		}
		if subjectHeaderEndpoints[ep.Name] {
			req.Header.Set(personalCodeHeader, "SYNTHETIC-SUBJECT")
		}
		if ep.Path == "/api/health-history/{id}" || ep.Path == "/api/health-certificates/{id}" {
			req.PathArgs = map[string]string{"id": "synthetic"}
		}
		if ep.Name == "switch" {
			req.Body = []byte(`{"id":{"root":"1.3.6.1.4.1.28284.6.2.2.1","extension":"00000000000"}}`)
		}
		if ep.AgentWriteTool != "" {
			req.Body = []byte(`{"personalCode":"00000000000"}`)
		}
		if ep.Name == "digital-registry-slots" {
			req.Body = []byte(`{"personalCode":"00000000000","filter":{},"pageable":{"pageNumber":1,"pageSize":100}}`)
		}
		if ep.AgentWriteTool == "" {
			if _, _, err := tara.CheckRequest(endpoints, false, req); err != nil {
				t.Errorf("endpoint %q is refused by CheckRequest: %v", ep.Name, err)
			}
		}
		if only := ep.OnlyTool + ep.AgentWriteTool; only != "" {
			own := tara.Authority{Agent: true, ToolName: only, Write: true}
			if _, _, err := tara.CheckAuthorized(endpoints, own, req); err != nil {
				t.Errorf("endpoint %q is refused for its own tool: %v", ep.Name, err)
			}
			other := tara.Authority{Agent: true, ToolName: "slots", Write: true}
			if _, _, err := tara.CheckAuthorized(endpoints, other, req); err == nil {
				t.Errorf("endpoint %q is allowed for another tool", ep.Name)
			}
		} else if ep.AgentReadable {
			if _, _, err := tara.CheckRequest(endpoints, true, req); err != nil {
				t.Errorf("agent-readable endpoint %q is refused by CheckRequest: %v", ep.Name, err)
			}
		}
		if ep.SendOrigin != originEndpoints[ep.Name] {
			t.Errorf("endpoint %q SendOrigin = %v, want %v", ep.Name, ep.SendOrigin, originEndpoints[ep.Name])
		}
		if ep.MaxBody != 0 {
			t.Errorf("endpoint %q declares MaxBody %d, want the 64 KiB default", ep.Name, ep.MaxBody)
		}
	}

	// The subject header is a declared health header, not a cookie or
	// credential: a cookie on the same request is still refused.
	bad := tara.Request{
		Endpoint: "appointments",
		Header: http.Header{
			"Accept":              {acceptHeaders["appointments"]},
			"x-upp-personal-code": {"SYNTHETIC-SUBJECT"},
			"Cookie":              {"a=b"},
		},
	}
	if _, _, err := tara.CheckRequest(endpoints, true, bad); err == nil ||
		err.Error() != "bad_request: header not allowed" {
		t.Fatalf("CheckRequest() with a cookie on an allowed health request gave %v, want header not allowed", err)
	}
}

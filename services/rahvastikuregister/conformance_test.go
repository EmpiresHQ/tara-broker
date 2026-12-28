package rahvastikuregister

import (
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// TestConformance runs the suite every service plugin must pass.
func TestConformance(t *testing.T) {
	taratest.CheckProvider(t, New(Options{}), conformanceCases(t), conformanceIdentity(t))
}

// conformanceCases has one case per tool.
func conformanceCases(t *testing.T) []taratest.ToolCase {
	return []taratest.ToolCase{
		{
			Name: "whoami",
			Tool: "whoami",
			Responses: map[string]string{
				"account": taratest.Testdata(t, "account.json"),
			},
		},
		{
			Name: "person",
			Tool: "person",
			Responses: map[string]string{
				"account":     taratest.Testdata(t, "account.json"),
				"person_data": syntheticPersonBody(testSubjectCode, 0),
			},
		},
		{
			Name: "properties",
			Tool: "properties",
			Responses: map[string]string{
				"account":    taratest.Testdata(t, "account.json"),
				"properties": syntheticPropertiesBody,
			},
		},
		{
			Name: "applications",
			Tool: "applications",
			Responses: map[string]string{
				"account":      taratest.Testdata(t, "account.json"),
				"applications": syntheticApplicationsBody,
			},
		},
		{
			Name: "notices",
			Tool: "notices",
			Responses: map[string]string{
				"account": taratest.Testdata(t, "account.json"),
				"notices": syntheticNoticesBody,
			},
		},
		{
			Name: "data_use",
			Tool: "data_use",
			Responses: map[string]string{
				"account":  taratest.Testdata(t, "account.json"),
				"data_use": syntheticDataTrackerBody,
			},
		},
		{
			Name: "restrictions",
			Tool: "restrictions",
			Responses: map[string]string{
				"account":      taratest.Testdata(t, "account.json"),
				"restrictions": syntheticRestrictionsBody,
			},
		},
	}
}

// conformanceIdentity is the session the suite runs the service methods on.
func conformanceIdentity(t *testing.T) taratest.IdentityCase {
	return taratest.IdentityCase{
		PrincipalID: testSubjectCode,
		Responses: map[string]string{
			"account": taratest.Testdata(t, "account.json"),
			"renew":   "true",
		},
	}
}

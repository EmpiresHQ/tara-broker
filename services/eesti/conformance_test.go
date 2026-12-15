package eesti

import (
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// TestConformance runs the suite every service plugin must pass.
func TestConformance(t *testing.T) {
	taratest.CheckProvider(t, New(Options{}), conformanceCases(t), conformanceIdentity(t))
}

// conformanceCases has one case per tool. Every task that adds a tool adds its
// cases here.
func conformanceCases(t *testing.T) []taratest.ToolCase {
	return []taratest.ToolCase{
		{
			Name: "whoami",
			Tool: "whoami",
			Responses: map[string]string{
				"userinfo": testdata(t, "userinfo.json"),
			},
		},
		{
			Name: "registers",
			Tool: "registers",
			Responses: map[string]string{
				"userinfo":     testdata(t, "userinfo.json"),
				"data_systems": testdata(t, "data_systems.json"),
			},
		},
		{
			Name: "data-use",
			Tool: "data_use",
			Responses: map[string]string{
				"userinfo":     testdata(t, "userinfo.json"),
				"data_systems": testdata(t, "data_systems.json"),
				"usages":       testdata(t, "usages.json"),
			},
		},
	}
}

// conformanceIdentity is the session the suite runs the service methods on.
func conformanceIdentity(t *testing.T) taratest.IdentityCase {
	return taratest.IdentityCase{
		PrincipalID: testSubjectCode,
		Responses: map[string]string{
			"userinfo": testdata(t, "userinfo.json"),
			"extend":   "",
		},
	}
}

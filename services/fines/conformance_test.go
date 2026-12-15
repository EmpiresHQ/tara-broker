package fines

import (
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// TestConformance runs the suite every service plugin must pass.
func TestConformance(t *testing.T) {
	taratest.CheckProvider(t, New(Options{}), conformanceCases(t), conformanceIdentity(t))
}

// conformanceCases has one case per tool and one for the confirmation path.
func conformanceCases(t *testing.T) []taratest.ToolCase {
	return []taratest.ToolCase{
		{
			Name: "whoami",
			Tool: "whoami",
			Responses: map[string]string{
				"fines": testdata(t, "fines.empty.json"),
			},
		},
		{
			Name: "fines",
			Tool: "fines",
			Responses: map[string]string{
				"fines": testdata(t, "fines.json"),
			},
		},
		{
			Name: "fine-opened",
			Tool: "fine",
			Args: `{"number":"1234567890"}`,
			Responses: map[string]string{
				"fine": testdata(t, "fine.json"),
			},
		},
		{
			Name: "fine-confirms-received",
			Tool: "fine",
			Args: `{"number":"3234567890"}`,
			Responses: map[string]string{
				"fine": testdata(t, "fine.unopened.json"),
				"received": `{"valid":true,"msg":null,"data":{` +
					`"trahviteateNr":"3234567890","trahvStaatusEnum":"TASUMATA"}}`,
			},
		},
	}
}

// conformanceIdentity is the session the suite runs the service methods on.
func conformanceIdentity(t *testing.T) taratest.IdentityCase {
	return taratest.IdentityCase{
		PrincipalID: testSubjectCode,
		Responses: map[string]string{
			"user": testdata(t, "user.json"),
		},
	}
}

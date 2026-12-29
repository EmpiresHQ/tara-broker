package maanteeamet

import (
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// TestConformance runs the suite every service plugin must pass.
func TestConformance(t *testing.T) {
	taratest.CheckProvider(t, New(Options{}), conformanceCases(t), conformanceIdentity(t))
}

func conformanceCases(t *testing.T) []taratest.ToolCase {
	return []taratest.ToolCase{{
		Name:      "whoami",
		Tool:      "whoami",
		Responses: map[string]string{"main": taratest.Testdata(t, "page.html")},
		SubjectID: testSubjectCode,
	}}
}

func conformanceIdentity(t *testing.T) taratest.IdentityCase {
	return taratest.IdentityCase{
		PrincipalID: testSubjectCode,
		Responses: map[string]string{
			"main": taratest.Testdata(t, "page.html"),
		},
	}
}

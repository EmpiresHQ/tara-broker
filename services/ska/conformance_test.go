package ska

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
				"userinfo": taratest.Testdata(t, "userinfo.json"),
			},
		},
		{
			Name: "benefits_list",
			Tool: "benefits",
			Responses: map[string]string{
				"benefits": fakeSKABenefitsListJSON,
			},
		},
		{
			Name: "benefits_detail",
			Tool: "benefits",
			Args: `{"id":"` + fakeSKABenefitID + `"}`,
			Responses: map[string]string{
				"benefit": fakeSKABenefitDetailJSON,
			},
		},
		{
			Name: "payments_list",
			Tool: "payments",
			Responses: map[string]string{
				"payments": fakeSKAPaymentsPageJSON(0, defaultPaymentLimit),
			},
		},
		{
			Name: "payments_detail",
			Tool: "payments",
			Args: `{"id":"` + fakeSKAPaymentID + `"}`,
			Responses: map[string]string{
				"payment": fakeSKAPaymentDetailJSON,
			},
		},
	}
}

// conformanceIdentity is the session the suite runs the service methods on.
func conformanceIdentity(t *testing.T) taratest.IdentityCase {
	return taratest.IdentityCase{
		PrincipalID: testSubjectCode,
		Responses: map[string]string{
			"userinfo": taratest.Testdata(t, "userinfo.json"),
			"extend":   taratest.Testdata(t, "userinfo.json"),
		},
	}
}

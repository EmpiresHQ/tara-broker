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
		{
			Name: "person",
			Tool: "person",
			Responses: map[string]string{
				"userinfo": testdata(t, "userinfo.json"),
				"person":   testdata(t, "person.json"),
			},
		},
		{
			Name: "documents",
			Tool: "documents",
			Responses: map[string]string{
				"userinfo":  testdata(t, "userinfo.json"),
				"documents": testdata(t, "documents.json"),
				"licences":  testdata(t, "licences.json"),
			},
		},
		{
			Name: "vehicles",
			Tool: "vehicles",
			Responses: map[string]string{
				"userinfo": testdata(t, "userinfo.json"),
				"vehicles": testdata(t, "vehicles.json"),
			},
		},
		{
			Name: "real-estate",
			Tool: "real_estate",
			Responses: map[string]string{
				"userinfo":   testdata(t, "userinfo.json"),
				"properties": testdata(t, "properties.json"),
			},
		},
		{
			Name: "health-insurance",
			Tool: "health_insurance",
			Responses: map[string]string{
				"userinfo":            testdata(t, "userinfo.json"),
				"insurance":           testdata(t, "insurance.json"),
				"ehic":                testdata(t, "ehic.json"),
				"dental":              testdata(t, "dental.json"),
				"prosthetics":         testdata(t, "prosthetics.json"),
				"payout_account":      testdata(t, "payout_account.json"),
				"health_certificates": testdata(t, "health_certificates.json"),
				"work_ability":        testdata(t, "work_ability.json"),
			},
		},
		{
			Name: "notary",
			Tool: "notary",
			Responses: map[string]string{
				"userinfo": testdata(t, "userinfo.json"),
				"notary":   testdata(t, "notary.json"),
			},
		},
		{
			Name: "sick-leave",
			Tool: "sick_leave",
			Responses: map[string]string{
				"userinfo":   testdata(t, "userinfo.json"),
				"sick_leave": testdata(t, "sick_leave.json"),
			},
		},
		{
			Name: "tax-debt",
			Tool: "tax_debt",
			Responses: map[string]string{
				"userinfo": testdata(t, "userinfo.json"),
				"tax_debt": testdata(t, "tax_debt.json"),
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

package rahvastikuregister

import (
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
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
		{
			Name: "set_restriction",
			Tool: "set_restriction",
			Args: `{"kind":"ADVERT","action":"ban","end_date":"2026-02-14"}`,
			Responses: map[string]string{
				"account":          taratest.Testdata(t, "account.json"),
				"restriction_list": conformanceRestrictionListBody,
				"restriction_set":  `{}`,
			},
			Unknown:     tara.PortalUnknownMessage,
			SharedWrite: true,
		},
		{
			Name: "answer_residence_consent",
			Tool: "answer_residence_consent",
			Args: `{"application_id":201,"action":"agree"}`,
			Responses: map[string]string{
				"account":                taratest.Testdata(t, "account.json"),
				"residence_applications": conformanceResidenceWaitingBody,
				"residence_detail":       conformanceResidenceDetailBody,
				"residence_confirm":      `{}`,
			},
			Unknown:     tara.PortalUnknownMessage,
			SharedWrite: true,
		},
	}
}

const conformanceRestrictionListBody = `{
	"advertPersonRestrictions": {
		"type": "ADVERT",
		"language": "et",
		"restrictionsWithChanges": true,
		"restrictions": [
			{"code":"48001010001","firstName":"MARI","lastName":"MAASIKAS","startDate":null,"endDate":null,"unlimited":false,"valid":true}
		]
	},
	"researchPersonRestrictions": {
		"type": "RESEARCH",
		"language": null,
		"restrictionsWithChanges": false,
		"restrictions": []
	},
	"currentDate": "2026-01-01T14:05:33.123Z"
}`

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

const conformanceResidenceWaitingBody = `{
	"applications": [],
	"applicationsWaitingForApproval": [
		{"applicationId": 201, "applicationType": "A01"}
	],
	"documentApplications": []
}`

const conformanceResidenceDetailBody = `{
	"applicationId": 201,
	"applicationStatus": "6",
	"address": "Synthetic Street 1, Tallinn",
	"applicant": {"code":"50001010002","firstName":"JUKU","lastName":"MAASIKAS","valid":true},
	"authority": "Synthetic Authority",
	"cancelDate": null,
	"deletable": false,
	"hasSigned": false,
	"peopleRequiringApproval": [
		{"code":"50001010002","firstName":"JUKU","lastName":"MAASIKAS","valid":true,"files":[]}
	]
}`

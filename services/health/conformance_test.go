package health

import (
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// TestConformance runs the suite every service plugin must pass.
func TestConformance(t *testing.T) {
	taratest.CheckProvider(t, New(Options{}), conformanceCases(), conformanceIdentity())
}

// conformanceCases has one case per tool. Every task that adds a tool adds its
// cases here.
func conformanceCases() []taratest.ToolCase {
	return []taratest.ToolCase{
		{
			Name: "whoami",
			Tool: "whoami",
			Responses: map[string]string{
				"current-user": `{"idCode":"` + testSubject + `","name":"` + testSubjectName +
					`","representationTypes":["SELF"],"roles":["PATIENT"]}`,
			},
		},
		{
			Name: "appointments",
			Tool: "appointments",
			Args: `{"offset":0}`,
			Responses: map[string]string{
				"appointments": `{"result":[{"id":"appointment-1","time":"2026-04-01T09:00:00"}]}`,
			},
		},
		{
			Name: "referrals",
			Tool: "referrals",
			Responses: map[string]string{
				"referrals": `{"result":[{"id":"referral-1","displayName":"Cardiology"}]}`,
			},
		},
		{
			Name: "prescriptions",
			Tool: "prescriptions",
			Args: `{"months":12,"offset":0}`,
			Responses: map[string]string{
				"prescriptions": `{"result":[{"id":"prescription-1","name":"Amoxicillin"}]}`,
			},
		},
		{
			Name: "history",
			Tool: "history",
			Args: `{"months":60,"offset":0}`,
			Responses: map[string]string{
				"health-history": `{"result":[{"theme":"RECEPTION","id":{"root":"1.2.3",` +
					`"extension":"4"},"code":{"code":"6","displayName":"Visit"},` +
					`"organizationName":"Clinic","organizationCode":"49344485",` +
					`"effectiveTime":"2026-01-02T10:00:00","source":"AV","diseases":[],` +
					`"analyses":[],"diagnosticReportResults":[],"operations":[],` +
					`"diagnoses":[],"permedServiceType":null}]}`,
			},
		},
		{
			Name: "record-examination",
			Tool: "record",
			Args: `{"id":"` + recordID + `","kind":"examination"}`,
			Responses: map[string]string{
				"health-history-item": `{"result":{"examinationReports":[{"name":"Report"}],` +
					`"referrer":{"name":"Dropped"},"comments":[],"accessionNumber":"Dropped",` +
					`"generalInfo":{"id":{"root":"1.2.3","extension":"4"},` +
					`"effectiveTime":"2026-01-02T10:00:00"}}}`,
			},
		},
		{
			Name: "record-ambulance",
			Tool: "record",
			Args: `{"id":"` + recordID + `","kind":"ambulance"}`,
			Responses: map[string]string{
				"health-history-item": `{"result":{"mainCause":{"code":"J30.9"},` +
					`"eventPlace":{"displayName":"Dropped"},"hasBeenRevived":false}}`,
			},
		},
		{
			Name: "record-epicrisis",
			Tool: "record",
			Args: `{"id":"` + recordID + `","kind":"epicrisis"}`,
			Responses: map[string]string{
				"health-history-item": `{"result":{"visitStatus":"plaaniline",` +
					`"referrer":{"name":"Dropped"},"summary":{"content":"Summary",` +
					`"items":[]}}}`,
			},
		},
	}
}

// conformanceIdentity is the session the suite runs the service methods on: a
// principal who may act for one child.
func conformanceIdentity() taratest.IdentityCase {
	return taratest.IdentityCase{
		PrincipalID: testPrincipal,
		ChildID:     testChild,
		Responses: map[string]string{
			"token-info": `{"expiresAt":1900000000,"amr":"smartid"}`,
			"refresh":    "",
			"current-user": `{"idCode":"` + testPrincipal + `","name":"Principal Person",` +
				`"representationTypes":["SELF"]}`,
			"representatives": `{"result":[{"id":{"root":"1.3.6.1.4.1.28284.6.2.2.1","extension":"` +
				testChild + `"},"givenName":"Child","familyName":"Person","types":["CHILD1"]}]}`,
		},
	}
}

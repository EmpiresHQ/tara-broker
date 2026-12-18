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
			Responses: map[string]string{
				"appointments": `{"result":[{"id":"appointment-1","time":"2026-04-01T09:00:00"}]}`,
				"digital-registry-appointments": `{"result":[{"idRoot":"Dropped",` +
					`"idExtension":"Dropped","patientId":null,` +
					`"effectiveTime":"2026-04-01T09:00:00",` +
					`"performerNameGiven":"Mari","performerNameFamily":"Maasikas",` +
					`"locationName":"Clinic","address":{"streetAddressLine":` +
					`"Street 1","city":"Tallinn"},"serviceDefinition":"Visit",` +
					`"priorityCode":"Dropped","status":"new"}]}`,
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
		{
			Name: "immunizations",
			Tool: "immunizations",
			Responses: map[string]string{
				"immunizations": `{"result":[{"immunizationDate":"2024-01-02",` +
					`"preparation":"Preparation","lotNumber":"Dropped",` +
					`"sequenceNumber":1,"repeatedImmunization":{"type":` +
					`"NEXT_IMMUNIZATION_SET","date":"2026-01-02"}}]}`,
				"immunization-recommendations": `{"result":[{"reasonCode":` +
					`"TETANUS_DIPHTHERIA_10_YEAR_REMINDER",` +
					`"nextImmunizationDate":null,"diagnoses":null}]}`,
			},
		},
		{
			Name: "benefits",
			Tool: "benefits",
			Responses: map[string]string{
				"dental-benefit": `{"result":{"insurance":true,` +
					`"benefitLevel":"NORMAL","balance":18.4,` +
					`"validFrom":"2024-04-03","validUntil":"2024-05-04",` +
					`"Dropped":1}}`,
				"dental-prosthesis-benefit": `{"result":null}`,
				"blood-type": `{"result":{"bloodType":"A","rhd":"positive",` +
					`"Dropped":true}}`,
			},
		},
		{
			Name: "dental",
			Tool: "dental",
			Responses: map[string]string{
				"dental": `{"result":[{"code":"73","statuses":[],` +
					`"toothType":"MOLAR","toothPlacement":"LOWER_LEFT",` +
					`"Dropped":"x"}]}`,
				"dental-visits": `{"result":[{"effectiveTime":` +
					`"2024-05-28T10:30:00","doctor":"Peeter Pärn",` +
					`"organizationName":"Clinic","visitRefId":{"root":"1.2.3",` +
					`"extension":"4"},"Dropped":true}]}`,
			},
		},
		{
			Name: "work",
			Tool: "work",
			Args: `{"since":"2021-06-15"}`,
			Responses: map[string]string{
				"work-incapacity": `{"result":{"metadata":null,` +
					`"workIncapacities":[{"id":"1566070110",` +
					`"periodStart":"2021-08-03","periodInDays":4,` +
					`"primaryDocumentId":"Dropped","benefit":{"paymentAccount":` +
					`"Dropped","compensatedDays":null}}]}}`,
				"work-ability": `{"result":[]}`,
			},
		},
		{
			Name: "certificates",
			Tool: "certificates",
			Responses: map[string]string{
				"quicklinks": `{"result":[{"type":"ACTIVE_DRIVER_HEALTH_CERTIFICATE",` +
					`"healthCertificate":{"id":{"root":"1.2.3","extension":"4"},` +
					`"type":"DRIVER"},"workAbility":null,"workIncapacity":null,` +
					`"healthHistory":null,"europeanHealthInsuranceCard":null,` +
					`"voluntaryInsurance":null,"advancedHealthcareDirective":null}],` +
					`"sourceType":"GROWNUP_FOR_SELF"}`,
			},
		},
		{
			Name: "certificate",
			Tool: "certificates",
			Args: `{"id":"` + certificateID + `"}`,
			Responses: map[string]string{
				"health-certificate": `{"result":{"certificate":{"id":` +
					`{"root":"1.2.3","extension":"4"},"status":"COMPLETED",` +
					`"person":{"personalCode":"Dropped","name":"Person"},` +
					`"summary":["Kept"]},"decisions":[]}}`,
			},
		},
		{
			Name: "overview",
			Tool: "overview",
			Responses: map[string]string{
				"current-user": `{"idCode":"` + testSubject + `",` +
					`"name":"Subject Person","gender":"FEMALE",` +
					`"permissions":["FULL_ACCESS"],` +
					`"representationTypes":["SELF"],"roles":["PATIENT"],` +
					`"Dropped":"x"}`,
				"practitioner": `{"result":{"insured":true,` +
					`"insuredUntil":"2027-01-01","practitionerName":"Mari Maasikas",` +
					`"organizationName":"Clinic","practitionerCode":"Dropped",` +
					`"platform":{"code":"Dropped","name":"Platform"},` +
					`"contacts":[{"phone":"123"}]}}`,
				"dental-benefit": `{"result":{"insurance":true,` +
					`"benefitLevel":"NORMAL","balance":18.4,` +
					`"validFrom":"2026-01-01","validUntil":"2026-12-31",` +
					`"Dropped":1}}`,
				"appointments": `{"result":[]}`,
				"referrals": `{"result":[{"idRoot":"1.2.3",` +
					`"idExtension":"4","displayName":"Cardiology",` +
					`"performer":{"name":"Dr"},"isExpired":false,` +
					`"Dropped":"x"}]}`,
				"prescriptions": `{"result":[{"prescriptionMeta":` +
					`{"status":"SOLD","created":"2026-01-02",` +
					`"validUntil":"2026-02-02","id":"Dropped"},` +
					`"treatment":{"activeIngredients":[{"ingredientName":` +
					`"Amoxicillin","amount":"Dropped"}]},` +
					`"issued":{"issuedMedicationExtended":[{"medicationName":` +
					`"Amoxicillin 500 mg"}]},"creator":{"name":"Dropped"}}]}`,
			},
		},
		{
			Name: "profile",
			Tool: "profile",
			Responses: map[string]string{
				"practitioner": `{"result":{"insured":true,"insuredUntil":` +
					`"2027-01-01","practitionerName":"Mari Maasikas",` +
					`"organizationName":"Clinic","practitionerCode":"Dropped",` +
					`"platform":{"code":"Dropped","name":"Platform",` +
					`"url":"clinic.example"},"contacts":[{"phone":"123",` +
					`"address":"Street"}]}}`,
				"contact-details": `{"result":[{"id":"Dropped",` +
					`"redirectEmailAddress":"person@example.test",` +
					`"status":"CONFIRMED"}]}`,
				"ehic": `{"result":{"insuranceValidUntil":"2027-01-01",` +
					`"cards":[{"number":"123","validFrom":"2024-01-01",` +
					`"validUntil":"2027-01-01","status":"VALID",` +
					`"addressString":"Dropped"}],"canModifyCard":true,` +
					`"euInsurance":true}}`,
			},
		},
		{
			Name: "services",
			Tool: "services",
			Args: `{"query":"silm"}`,
			Responses: map[string]string{
				"digital-registry-services": `{"result":{"error":null,` +
					`"services":[{"code":"AOF001",` +
					`"name":"silmaarsti vastuvõtt","referralId":null}],` +
					`"metadata":{"counts":{"ALL":1}}}}`,
			},
		},
		{
			Name: "providers",
			Tool: "providers",
			Args: `{"service":"AOF001"}`,
			Responses: map[string]string{
				"digital-registry-providers": `{"result":[{"service":` +
					`{"code":"AOF001","referralRequired":false},` +
					`"provider":{"regCode":"90000001",` +
					`"names":{"et":"Näidishaigla SA"}},` +
					`"county":{"ehak":"37",` +
					`"names":{"et":"Harju maakond"}}}]}`,
			},
		},
		{
			Name: "slots",
			Tool: "slots",
			Args: `{"service":"AOF001"}`,
			Responses: map[string]string{
				"digital-registry-slots": `{"result":[{"id":{"root":"Dropped",` +
					`"extension":"Dropped"},"effectiveTime":` +
					`"2026-01-05T09:00:00","practitioner":{"givenName":` +
					`"Mari","familyName":"Maasikas"},"organization":` +
					`{"regCode":"90000001","name":"Clinic"},"payor":` +
					`{"code":"ORG","cost":null},"location":` +
					`{"displayName":"Tallinn"},"isBookable":true}],` +
					`"pageable":{"hasNext":false,"pageNumber":1,` +
					`"pageSize":100,"totalSize":1},"resultType":` +
					`"ORIGINAL_QUERY"}`,
			},
		},
		{
			Name:      "care-team",
			Tool:      "care_team",
			Args:      `{"before":7,"limit":3}`,
			Responses: map[string]string{},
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

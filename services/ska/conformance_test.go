package ska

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
		{
			Name: "leave_days",
			Tool: "leave_days",
			Responses: map[string]string{
				"allowance_planning": fakeSKAAllowancePlanningJSON,
				"paternity_leave":    fakeSKAPaternityLeaveJSON,
			},
		},
		{
			Name: "pension",
			Tool: "pension",
			Responses: map[string]string{
				"seniority":         fakeSKASeniorityJSON,
				"pension_data":      fakeSKAPensionDataJSON,
				"funded_visibility": fakeSKAFundedVisibilityJSON,
				"funded_pension":    fakeSKAFundedPensionJSON,
			},
		},
		{
			Name: "applications",
			Tool: "applications",
			Responses: map[string]string{
				"disability_applications":   fakeSKADisabilityAppsJSON,
				"disability_qualifications": fakeSKADisabilityQualsJSON,
				"pension_applications":      fakeSKAPensionAppsJSON,
				"alimony_reports":           fakeSKAAlimonyReportsJSON,
				"maintenance_eligibility":   fakeSKAEligibilityJSON,
			},
		},
		{
			Name: "inbox",
			Tool: "inbox",
			Responses: map[string]string{
				"inbox":              fakeSKAInboxPageJSON(0, inboxPageSize),
				"documents_incoming": fakeSKADocumentsPageJSON("incoming", 0, 1),
				"documents_other":    fakeSKADocumentsPageJSON("other", 0, 1),
			},
		},
		{
			Name: "send_inquiry_new",
			Tool: "send_inquiry",
			Args: `{"text":"Synthetic inquiry text","subject_id":"SUBJ-1","domain":"FAMILY"}`,
			Responses: map[string]string{
				"message_subjects": fakeSKAMessageSubjectsJSON,
				"inquiry_new":      `{"accepted":true}`,
			},
			Unknown:     tara.PortalUnknownMessage,
			SharedWrite: true,
		},
		{
			Name: "send_inquiry_reply",
			Tool: "send_inquiry",
			Args: `{"text":"Synthetic reply text","reply_to_id":"INQ-1"}`,
			Responses: map[string]string{
				"inquiry_inbox": fakeSKAInboxPageJSON(0, inboxPageSize),
				"inquiry_reply": `{"accepted":true}`,
			},
			Unknown:     tara.PortalUnknownMessage,
			SharedWrite: true,
		},
		{
			Name: "plan_child_leave",
			Tool: "plan_child_leave",
			Args: `{"child_id":"50001010002","start_on":"2026-06-01","end_on":"2026-06-10","employers":[]}`,
			Responses: map[string]string{
				"child_leave_planning":  fakeSKAAllowancePlanningJSON,
				"child_leave_meta":      fakeSKAChildLeaveMetaJSON,
				"child_leave_accounts":  `["EE001234567890123456"]`,
				"child_leave_employers": fakeSKAChildLeaveEmployersJSON,
				"child_leave_plan":      `{"status":"SYNTHETIC"}`,
			},
			Unknown:     tara.PortalUnknownMessage,
			SharedWrite: true,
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

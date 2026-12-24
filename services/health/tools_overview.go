package health

import (
	"context"
	"encoding/json"
	"net/url"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// overviewOutputSchema is the result of the overview tool: one key per
	// portal call.
	overviewOutputSchema = `{
		"type": "object",
		"properties": {
			"current-user": {},
			"practitioner": {
				"type": "object",
				"properties": {
					"insured": {"type": ["boolean", "null"]},
					"insuredUntil": {"type": ["string", "null"]},
					"practitionerName": {"type": ["string", "null"]},
					"practitionerCode": {"type": ["string", "null"]},
					"practitionerListName": {"type": ["string", "null"]},
					"organizationName": {"type": ["string", "null"]},
					"organizationRegCode": {"type": ["string", "null"]},
					"platform": {
						"type": ["object", "null"],
						"properties": {
							"name": {"type": ["string", "null"]},
							"code": {"type": ["string", "null"]},
							"url": {"type": ["string", "null"]}
						}
					},
					"error": {"type": "string"}
				}
			},
			"dental-benefit": {},
			"appointments": {},
			"referrals": {},
			"prescriptions": {}
		},
		"required": ["current-user", "practitioner", "dental-benefit", "appointments", "referrals", "prescriptions"]
	}`
)

// overviewCurrentUserPaths and overviewPractitionerPaths are the fields the
// overview tool keeps of the current user and the practitioner, exactly as
// docs/plan/E4-projections.md lists them. The dental-benefit and referrals
// paths are the same as those of the benefits and referrals tools, so they are
// shared. Nothing else of the portal's answers reaches an agent.
var (
	overviewCurrentUserPaths = []string{
		"name",
		"permissions",
		"representationTypes",
		"roles",
	}
	overviewPractitionerPaths = []string{
		"insured",
		"insuredUntil",
		"practitionerName",
		"practitionerCode",
		"practitionerListName",
		"organizationName",
		"organizationRegCode",
		"platform.name",
		"platform.code",
		"platform.url",
	}
	// overviewPrescriptionPaths are fewer fields than the prescriptions tool
	// keeps, so that the whole overview result fits in one answer.
	overviewPrescriptionPaths = []string{
		"prescriptionMeta.status",
		"prescriptionMeta.created",
		"prescriptionMeta.validUntil",
		"treatment.activeIngredients[].ingredientName",
		"issued.issuedMedicationExtended[].medicationName",
	}
)

// overviewTool reports a summary of the health record of the person the call is
// made as: the current user, the family doctor, the dental benefit, the
// appointments, the referrals and the prescriptions of the last 12 months.
func overviewTool() service.Tool {
	return service.Tool{
		Name: "overview",
		Description: "Summarises the health record of the person the call is made as: the current user, " +
			"the family doctor, the dental benefit, the appointments, the referrals and the " +
			"prescriptions of the last 12 months.",
		InputSchema:  json.RawMessage(service.NoArguments),
		OutputSchema: json.RawMessage(overviewOutputSchema),
		Handler:      handleOverview,
	}
}

// handleOverview reads the six overview endpoints of the operation's subject.
// The prescriptions are read for the last 12 months through the same window
// and request types as the prescriptions tool.
func handleOverview(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	// overview takes no arguments, so any key at all is refused here.
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}

	from, to := window(op.Now, defaultMonths)
	prescriptionQuery := url.Values{
		"startDate":    []string{from},
		"endDate":      []string{to},
		"requestTypes": []string{prescriptionRequestTypes},
	}
	return collectResults(ctx, op,
		portalCall{
			endpoint: "current-user",
			paths:    overviewCurrentUserPaths,
			shape:    shapeObject,
			whole:    true,
		},
		portalCall{
			endpoint: "practitioner",
			paths:    overviewPractitionerPaths,
			shape:    shapeObject,
			observe:  observePractitioner,
		},
		portalCall{
			endpoint: "dental-benefit",
			paths:    dentalBenefitPaths,
			shape:    shapeObject,
		},
		portalCall{
			endpoint: "appointments",
			shape:    shapeList,
			perItem:  projectAppointment,
		},
		portalCall{
			endpoint: "referrals",
			paths:    referralPaths,
			shape:    shapeList,
		},
		portalCall{
			endpoint: "prescriptions",
			query:    prescriptionQuery,
			paths:    overviewPrescriptionPaths,
			shape:    shapeList,
		},
	)
}

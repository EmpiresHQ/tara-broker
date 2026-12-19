package health

import (
	"context"
	"encoding/json"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// profileOutputSchema is the result of the profile tool: one key per
	// portal call.
	profileOutputSchema = `{
		"type": "object",
		"properties": {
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
					"contacts": {"type": ["array", "null"], "items": {"type": "object"}},
					"error": {"type": "string"}
				}
			},
			"contact-details": {},
			"ehic": {}
		},
		"required": ["practitioner", "contact-details", "ehic"]
	}`
)

// practitionerPaths, contactDetailPaths and ehicPaths are the fields the
// profile tool keeps, exactly as docs/plan/E4-projections.md lists them.
// Nothing else of the portal's answer reaches an agent.
var (
	practitionerPaths = []string{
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
		"contacts",
	}
	contactDetailPaths = []string{
		"redirectEmailAddress",
		"status",
	}
	ehicPaths = []string{
		"insuranceValidUntil",
		"cards[].number",
		"cards[].validFrom",
		"cards[].validUntil",
		"cards[].status",
		"euInsurance",
	}
)

// profileTool reports the profile of the person the call is made as: the
// family doctor, the contact details and the European health insurance card.
func profileTool() service.Tool {
	return service.Tool{
		Name: "profile",
		Description: "Reports the profile of the person the call is made as: the family doctor and " +
			"the practice, the contact details, and the European health insurance card.",
		InputSchema:  json.RawMessage(service.NoArguments),
		OutputSchema: json.RawMessage(profileOutputSchema),
		Handler:      handleProfile,
	}
}

// handleProfile reads the practitioner, the contact details and the European
// health insurance card of the operation's subject.
func handleProfile(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	// profile takes no arguments, so any key at all is refused here.
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	return collectResults(ctx, op,
		portalCall{
			endpoint: "practitioner",
			paths:    practitionerPaths,
			shape:    shapeObject,
			observe:  observePractitioner,
		},
		portalCall{
			endpoint: "contact-details",
			paths:    contactDetailPaths,
			shape:    shapeList,
		},
		portalCall{
			endpoint: "ehic",
			paths:    ehicPaths,
			shape:    shapeObject,
		},
	)
}

package health

import (
	"context"
	"encoding/json"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// benefitsOutputSchema is the result of the benefits tool: one key per
	// portal call.
	benefitsOutputSchema = `{
		"type": "object",
		"properties": {
			"dental-benefit": {},
			"dental-prosthesis-benefit": {},
			"blood-type": {}
		},
		"required": ["dental-benefit", "dental-prosthesis-benefit", "blood-type"]
	}`
)

// dentalBenefitPaths and bloodTypePaths are the fields the benefits tool keeps,
// exactly as docs/plan/E4-projections.md lists them. The prosthesis benefit
// holds no fixed shape in the fixture, so E4-S1 keeps that whole answer as the
// portal sent it.
var (
	dentalBenefitPaths = []string{
		"insurance",
		"benefitLevel",
		"balance",
		"validFrom",
		"validUntil",
	}
	bloodTypePaths = []string{
		"bloodType",
		"rhd",
	}
)

// benefitsTool reports the dental benefits and the blood type of the person
// the call is made as.
func benefitsTool() service.Tool {
	return service.Tool{
		Name: "benefits",
		Description: "Reports the dental benefits and the blood type of the person the call " +
			"is made as: whether dental care is insured, how much of the benefit is left, " +
			"the prosthesis benefit if there is one, and the blood type.",
		InputSchema:  json.RawMessage(service.NoArguments),
		OutputSchema: json.RawMessage(benefitsOutputSchema),
		Handler:      handleBenefits,
	}
}

// handleBenefits reads the dental benefit, the prosthesis benefit and the blood
// type of the operation's subject.
func handleBenefits(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	// benefits takes no arguments, so any key at all is refused here.
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	return collectResults(ctx, op,
		portalCall{
			endpoint: "dental-benefit",
			paths:    dentalBenefitPaths,
			shape:    shapeObject,
		},
		// E4-S1 keeps this answer as the portal sent it, null included.
		portalCall{endpoint: "dental-prosthesis-benefit", shape: shapeAny},
		portalCall{endpoint: "blood-type", paths: bloodTypePaths, shape: shapeObject},
	)
}

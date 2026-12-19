package health

import (
	"context"
	"encoding/json"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// immunizationsOutputSchema is the result of the immunizations tool: one
	// key per portal call.
	immunizationsOutputSchema = `{
		"type": "object",
		"properties": {
			"immunizations": {},
			"immunization-recommendations": {}
		},
		"required": ["immunizations", "immunization-recommendations"]
	}`
)

// immunizationPaths are the fields of one vaccination and
// immunizationRecommendationPaths those of one recommendation, exactly as
// docs/plan/E4-projections.md lists them. Nothing else of the portal's answer
// reaches an agent.
var (
	immunizationPaths = []string{
		"diseases[].code",
		"diseases[].displayName",
		"immunizationDate",
		"preparation",
		"doseQuantity",
		"sequenceNumber",
		"nextImmunizationFrom",
		"performerName",
		"doctorName",
		"organizationName",
		"repeatedImmunization",
	}
	immunizationRecommendationPaths = []string{
		"diseases[].code",
		"diseases[].displayName",
		"nextImmunizationDate",
		"reasonCode",
		"diagnoses",
	}
)

// immunizationsTool lists the vaccinations of the person the call is made as,
// with what the portal recommends next.
func immunizationsTool() service.Tool {
	return service.Tool{
		Name: "immunizations",
		Description: "Lists the vaccinations given to the person the call is made as, " +
			"with the preparation, the date and the next dose, and the vaccinations the " +
			"portal recommends for that person.",
		InputSchema:  json.RawMessage(service.NoArguments),
		OutputSchema: json.RawMessage(immunizationsOutputSchema),
		Handler:      handleImmunizations,
	}
}

// handleImmunizations reads the vaccinations of the operation's subject and
// the recommendations the portal derives from them.
func handleImmunizations(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	// immunizations takes no arguments, so any key at all is refused here.
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	return collectResults(ctx, op,
		portalCall{
			endpoint: "immunizations",
			paths:    immunizationPaths,
			shape:    shapeList,
		},
		portalCall{
			endpoint: "immunization-recommendations",
			paths:    immunizationRecommendationPaths,
			shape:    shapeList,
		},
	)
}

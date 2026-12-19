package health

import (
	"context"
	"encoding/json"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// dentalOutputSchema is the result of the dental tool: one key per portal
	// call.
	dentalOutputSchema = `{
		"type": "object",
		"properties": {
			"dental": {},
			"dental-visits": {}
		},
		"required": ["dental", "dental-visits"]
	}`
)

// dentalPaths are the fields of one tooth and dentalVisitPaths those of one
// dental visit, exactly as docs/plan/E4-projections.md lists them. Nothing else
// of the portal's answer reaches an agent.
var (
	dentalPaths = []string{
		"code",
		"statuses",
		"toothType",
		"toothPlacement",
	}
	dentalVisitPaths = []string{
		"effectiveTime",
		"doctor",
		"organizationName",
	}
)

// dentalTool reports the dental health of the person the call is made as.
func dentalTool() service.Tool {
	return service.Tool{
		Name: "dental",
		Description: "Lists the teeth and the dental visits of the person the call is made as: " +
			"what was found or done on each tooth, with the material, and when and by whom " +
			"the person was seen.",
		InputSchema:  json.RawMessage(service.NoArguments),
		OutputSchema: json.RawMessage(dentalOutputSchema),
		Handler:      handleDental,
	}
}

// handleDental reads the teeth and the dental visits of the operation's
// subject.
func handleDental(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	// dental takes no arguments, so any key at all is refused here.
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	return collectResults(ctx, op,
		portalCall{
			endpoint: "dental",
			paths:    dentalPaths,
			shape:    shapeList,
		},
		portalCall{
			endpoint: "dental-visits",
			paths:    dentalVisitPaths,
			shape:    shapeList,
		},
	)
}

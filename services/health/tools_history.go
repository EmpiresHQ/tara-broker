package health

import (
	"context"
	"encoding/json"
	"net/url"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// historySchema is the hand-written input schema of the history tool. Every
	// property is described and no other key is accepted.
	historySchema = `{
		"type": "object",
		"properties": {
			"months": {
				"type": "integer",
				"description": "How many months back to read, 1 to 120; the default is 60."
			},
			"offset": {
				"type": "integer",
				"description": "How many entries to skip; 0 starts at the most recent."
			}
		},
		"additionalProperties": false
	}`
	// defaultHistoryMonths is how far back the history tool reads when the
	// agent names no window.
	defaultHistoryMonths = 60
)

// historyPaths are the fields of one health-history entry, exactly as
// docs/plan/E4-projections.md lists them. Nothing else of the portal's answer
// reaches an agent.
var historyPaths = []string{
	"theme",
	"id",
	"code",
	"organizationName",
	"effectiveTime",
	"diseases",
	"repeatedImmunization",
	"analyses",
	"diagnosticReportResults",
	"operations",
	"diagnoses",
}

// historyTool lists the entries of the health history.
func historyTool() service.Tool {
	return service.Tool{
		Name: "history",
		Description: "Lists the entries of the health history of the person the call is made as " +
			"(visits, ambulance calls, diagnostic reports), with the place, the time and the diagnoses.",
		InputSchema:  json.RawMessage(historySchema),
		OutputSchema: json.RawMessage(listOutputSchema),
		Handler:      handleHistory,
	}
}

// historyArgs are the arguments of the history tool. A missing months or offset
// is the default; a pointer tells "not given" from "given as 0".
type historyArgs struct {
	Months *int `json:"months"`
	Offset *int `json:"offset"`
}

// handleHistory lists the health-history entries of the operation's subject
// over the last months.
func handleHistory(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in historyArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}

	months := defaultHistoryMonths
	if in.Months != nil {
		months = *in.Months
	}
	from, to := window(op.Now, months)
	q := url.Values{
		"startFrom": []string{from},
		"dateTo":    []string{to},
	}

	offset := 0
	if in.Offset != nil {
		offset = *in.Offset
	}
	envelope, err := fetchList(ctx, op, "health-history", q, offset, historyPaths)
	if err != nil {
		// A refused offset still carries the envelope's nil map, which would
		// reach the caller as a result next to the error.
		return nil, err
	}
	return envelope, nil
}

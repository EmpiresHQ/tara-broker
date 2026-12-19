package health

import (
	"context"
	"encoding/base64"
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
// docs/plan/E4-projections.md lists them. The id object is read only to build
// record_id and record_kind and is removed from the item afterwards. Nothing
// else of the portal's answer reaches an agent.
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
			"(visits, ambulance calls, diagnostic reports), with the place, the time and the diagnoses. " +
			"The record_id and record_kind of an item are the arguments of the record tool.",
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
	if err := service.CheckOp(op); err != nil {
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
	if offset < 0 {
		return nil, errOffsetOutOfRange()
	}
	var answer struct {
		Result []any `json:"result"`
	}
	if err := fetch(ctx, op, "health-history", nil, q, &answer); err != nil {
		return nil, err
	}
	items := make([]any, len(answer.Result))
	for i, item := range answer.Result {
		items[i] = historyItem(item)
	}
	envelope, err := listResult(items, offset, listLimit)
	if err != nil {
		// A refused offset still carries the envelope's nil map, which would
		// reach the caller as a result next to the error.
		return nil, err
	}
	return envelope, nil
}

// historyItem projects one health-history entry and replaces its id object with
// the two strings the record tool takes: record_id, the standard padded Base64
// of root + "_" + extension, and record_kind, the kind its theme names. An
// item whose id is missing or whose root or extension is not a non-empty
// string gets neither field and is still listed.
func historyItem(item any) any {
	projected, ok := pick(item, historyPaths...).(map[string]any)
	if !ok {
		return map[string]any{}
	}
	idValue, present := projected["id"]
	delete(projected, "id")
	if !present {
		return projected
	}
	id, ok := idValue.(map[string]any)
	if !ok {
		return projected
	}
	root, rootOK := id["root"].(string)
	extension, extensionOK := id["extension"].(string)
	if !rootOK || !extensionOK || root == "" || extension == "" {
		return projected
	}
	projected["record_id"] = base64.StdEncoding.EncodeToString([]byte(root + "_" + extension))
	projected["record_kind"] = historyKind(projected["theme"])
	return projected
}

// historyKind is the record kind an agent reads a history item with.
// DIAGNOSTIC_REPORTS is an examination, AMBULANCE an ambulance card and every
// other theme, including one this code has never seen, an epicrisis.
func historyKind(theme any) string {
	switch theme {
	case "DIAGNOSTIC_REPORTS":
		return "examination"
	case "AMBULANCE":
		return "ambulance"
	default:
		return "epicrisis"
	}
}

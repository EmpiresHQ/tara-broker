package health

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// careTeamName is the tool name and the stored read descriptor of the one
	// independently grantable stored care query.
	careTeamName = "care_team"
	// careQueryDefaultLimit is the page size when the query names none.
	careQueryDefaultLimit = 5
	// careQueryMaxLimit is the largest accepted page size.
	careQueryMaxLimit = 20
	// careTeamInputSchema is the closed query schema of the stored read: only
	// the exclusive history cursor and the page size are accepted.
	careTeamInputSchema = `{
		"type": "object",
		"properties": {
			"before": {
				"type": "integer",
				"description": "Exclusive history cursor: only routes with a smaller id. Omit for the first page."
			},
			"limit": {
				"type": "integer",
				"description": "Number of whole history routes to return, 1 to 20. Default 5."
			}
		},
		"additionalProperties": false
	}`
	careTeamDescription = "Returns the stored family doctor care history of this person, " +
		"including the current GP, practice, platform, route matches and previous routes. " +
		"It reads only stored local evidence and never contacts a portal."
)

// careTeamTool is the stored read descriptor for the family doctor care
// history. It is declared here and registered in Tools only once the router
// has the authorized stored read path. The router supplies the final
// projection from stored evidence.
func careTeamTool() service.Tool {
	return service.Tool{
		Name:        careTeamName,
		Description: careTeamDescription,
		InputSchema: json.RawMessage(careTeamInputSchema),
		StoredRead:  careTeamName,
		Handler:     handleCareQuery,
	}
}

// handleCareQuery decodes and bounds the closed query of the stored care_team
// read. It never uses an operation or a client, so a nil operation works. An
// omitted field takes its default; an explicitly supplied cursor must be
// positive and an explicitly supplied page size must be within 1..20.
func handleCareQuery(_ context.Context, _ *tara.Op, args json.RawMessage) (any, error) {
	var query service.CareQuery
	if err := service.DecodeArgs(args, &query); err != nil {
		return nil, err
	}
	hasBefore, hasLimit, ok := careQueryPresence(args)
	if !ok {
		return nil, errBadCareQuery()
	}
	if hasBefore {
		if query.Before <= 0 {
			return nil, errBadCareQuery()
		}
	} else {
		query.Before = 0
	}
	if hasLimit {
		if query.Limit < 1 || query.Limit > careQueryMaxLimit {
			return nil, errBadCareQuery()
		}
	} else {
		query.Limit = careQueryDefaultLimit
	}
	return query, nil
}

// careQueryPresence reports which optional query members were explicitly sent.
// DecodeArgs has already accepted the object shape, so a failure here is only a
// defensive refusal.
func careQueryPresence(args json.RawMessage) (hasBefore, hasLimit, ok bool) {
	body := bytes.TrimSpace(args)
	if len(body) == 0 || string(body) == "null" {
		return false, false, true
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil || members == nil {
		return false, false, false
	}
	_, hasBefore = members["before"]
	_, hasLimit = members["limit"]
	return hasBefore, hasLimit, true
}

// errBadCareQuery is the fixed refusal of an out-of-bounds stored query.
func errBadCareQuery() error {
	return tara.Errf(tara.CodeBadRequest, "invalid arguments")
}

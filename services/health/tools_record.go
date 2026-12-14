package health

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// The record endpoint serves three media types and the portal answers 406
	// to any other, so the Accept header is chosen by the kind the agent named.
	acceptRecordExamination = "application/vnd.health-portal.health-history.details.examination-report+json; version=1.0;charset=utf-8"
	acceptRecordAmbulance   = "application/vnd.health-portal.health-history.details.ambulance-card+json;version=1.0;charset=utf-8"
	acceptRecordEpicrisis   = "application/vnd.health-portal.health-history.details.epicrisis+json;version=1.0;charset=utf-8"

	// recordSchema is the hand-written input schema of the record tool. Both
	// arguments are required and no other key is accepted.
	recordSchema = `{
		"type": "object",
		"properties": {
			"id": {
				"type": "string",
				"description": "The id of the entry as the history tool listed it: standard padded Base64 of id.root and id.extension, joined by an underscore."
			},
			"kind": {
				"type": "string",
				"enum": ["examination", "ambulance", "epicrisis"],
				"description": "Which document to read. The theme of a history entry names the kind: DIAGNOSTIC_REPORTS is examination, AMBULANCE is ambulance and RECEPTION is epicrisis."
			}
		},
		"required": ["id", "kind"],
		"additionalProperties": false
	}`
	// recordOutputSchema is the result of the record tool: one document whose
	// fields depend on its kind.
	recordOutputSchema = `{"type": "object"}`
)

// recordAccepts is the media type each kind of document is read with.
var recordAccepts = map[string]string{
	"examination": acceptRecordExamination,
	"ambulance":   acceptRecordAmbulance,
	"epicrisis":   acceptRecordEpicrisis,
}

// recordPaths are the fields of one record, per kind, exactly as
// docs/plan/E4-projections.md lists them. Nothing else of the portal's answer
// reaches an agent.
var recordPaths = map[string][]string{
	"examination": {
		"examinationReports",
		"decision",
		"comments",
		"author.name",
		"author.speciality",
		"author.organization.name",
		"generalInfo.effectiveTime",
		"generalInfo.id",
	},
	"ambulance": {
		"emergencyMessageTime",
		"emergencyArrivalTime",
		"mainCause",
		"outerCauses",
		"visitResult",
		"rejection",
		"anamneses",
		"injury",
		"timeCritical",
		"patientObjectiveStates",
		"ambulanceDrugs",
		"hasBeenRevived",
		"performedProcedures",
		"poison",
		"author.name",
		"author.speciality",
		"author.organization.name",
		"generalInfo.effectiveTime",
		"generalInfo.id",
	},
	"epicrisis": {
		"illnessType",
		"hospitalPeriod",
		"visitStatus",
		"mainDiagnoses",
		"outerCauses",
		"hospitalDepartment",
		"summary",
		"anamneses",
		"treatmentRecommendations",
		"dischargeCondition",
		"objectiveFinds",
		"metrics",
		"healthBehaviors",
		"healthOverviews",
		"tools",
		"fallInjuries",
		"safetyMeasures",
		"allergies",
		"surgeries",
		"procedures",
		"analyses",
		"immunizations",
		"drugs",
		"drugSchemas",
		"sickLeaves",
		"author.name",
		"author.speciality",
		"author.organization.name",
		"generalInfo.effectiveTime",
		"generalInfo.id",
	},
}

// recordTool reads one entry of the health history in full.
func recordTool() service.Tool {
	return service.Tool{
		Name: "record",
		Description: "Reads one entry of the health history of the person the call is made as " +
			"in full: an examination report, an ambulance card or a hospital epicrisis.",
		InputSchema:  json.RawMessage(recordSchema),
		OutputSchema: json.RawMessage(recordOutputSchema),
		Handler:      handleRecord,
	}
}

// recordArgs are the arguments of the record tool.
type recordArgs struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

// handleRecord reads one document of the operation's subject. The document is
// never cut: a record that does not fit is refused whole.
func handleRecord(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in recordArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.ID) == "" {
		return nil, tara.Errf(tara.CodeBadRequest, "id is required")
	}
	paths, known := recordPaths[in.Kind]
	if !known {
		return nil, tara.Errf(tara.CodeBadRequest, "kind must be examination, ambulance or epicrisis")
	}

	var answer struct {
		Result map[string]any `json:"result"`
	}
	if err := fetchWithAccept(ctx, op, "health-history-item",
		map[string]string{"id": in.ID}, recordAccepts[in.Kind], &answer); err != nil {
		return nil, err
	}
	if answer.Result == nil {
		// A null or missing result names no document. Projecting it would
		// hand the agent an empty record as if the portal had confirmed one.
		return nil, tara.Errf(tara.CodeUpstream, "unreadable answer")
	}
	document := pick(answer.Result, paths...)
	size, err := jsonSize(document)
	if err != nil {
		return nil, err
	}
	if size > listLimit {
		return nil, tara.Errf(tara.CodeUpstream, "document too large")
	}
	return document, nil
}

// fetchWithAccept is fetch with an Accept header chosen by the caller instead
// of the endpoint table, because the record endpoint serves one media type per
// kind of document. Like fetch it keeps every number as the portal wrote it.
func fetchWithAccept(ctx context.Context, op *tara.Op, endpoint string, pathArgs map[string]string, accept string, v any) error {
	if err := checkOp(op); err != nil {
		return err
	}
	body, err := getWithAccept(ctx, op.Client, endpoint, pathArgs, nil, op.Subject.ID, accept)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return tara.Errf(tara.CodeUpstream, "unreadable answer")
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return tara.Errf(tara.CodeUpstream, "unreadable answer")
	}
	return nil
}

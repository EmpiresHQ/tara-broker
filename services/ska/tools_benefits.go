package ska

import (
	"context"
	"encoding/json"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	benefitsInputSchema = `{
		"type": "object",
		"properties": {
			"id": {
				"type": "string",
				"description": "Benefit uuid from the list; leave it out to list all benefits."
			},
			"offset": {
				"type": "integer",
				"minimum": 0,
				"description": "How many benefits to skip; 0 starts at the first."
			}
		},
		"additionalProperties": false
	}`
	benefitsOutputSchema = `{
		"type": "object",
		"properties": {
			"items": {"type": "array", "items": {"type": "object"}},
			"total": {"type": "integer"},
			"offset": {"type": "integer"},
			"complete": {"type": "boolean"},
			"next_offset": {"type": "integer"},
			"uuid": {"type": "string"},
			"type": {"type": "string"},
			"type_group": {"type": "string"},
			"domain": {"type": "string"},
			"status": {"type": "string"},
			"status_from": {"type": ["string", "null"]},
			"start_on": {"type": ["string", "null"]},
			"end_on": {"type": ["string", "null"]},
			"amount": {"type": "string"},
			"amount_type": {"type": "string"},
			"currency": {"type": "string"},
			"period_type": {"type": "string"},
			"subject_persons": {"type": "array", "items": {"type": "object"}},
			"combined_offerings": {"type": "array", "items": {"type": "object"}},
			"migrated": {"type": "boolean"},
			"decisions": {"type": "array", "items": {"type": "object"}},
			"payout_info": {
				"type": ["object", "null"],
				"properties": {
					"bank": {"type": ["string", "null"]},
					"owner": {"type": ["string", "null"]},
					"value": {"type": ["string", "null"]}
				}
			}
		}
	}`
	benefitsDescription = "Lists the Sotsiaalkindlustusamet benefits of the person logged in, " +
		"including benefits for children under subject_persons; with an id, reads one benefit " +
		"with its decisions. Status words stay unchanged: MAARATUD granted, PEATATUD suspended, " +
		"LOPETATUD ended."
)

// benefitArgs are the closed arguments of the benefits tool. A pointer tells a
// missing value from an explicitly supplied zero value.
type benefitArgs struct {
	ID     *string `json:"id"`
	Offset *int    `json:"offset"`
}

func (s *Service) handleBenefits(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in benefitArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	offset := 0
	if in.Offset != nil {
		offset = *in.Offset
	}
	if offset < 0 {
		return nil, errOffsetOutOfRange
	}
	if in.ID != nil {
		if in.Offset != nil {
			return nil, errInvalidArguments
		}
		id := *in.ID
		if !validBenefitID(id) {
			return nil, errInvalidArguments
		}
		var raw map[string]json.RawMessage
		if err := fetchJSON(ctx, op.Client, "benefit", map[string]string{"id": id}, nil, &raw); err != nil {
			return nil, err
		}
		if raw == nil {
			return nil, errUnreadableAnswer
		}
		res, err := projectBenefit(raw, true)
		if err != nil {
			return nil, err
		}
		if err := service.CheckSize(res); err != nil {
			return nil, err
		}
		return res, nil
	}

	var list []json.RawMessage
	if err := fetchJSON(ctx, op.Client, "benefits", nil, nil, &list); err != nil {
		return nil, err
	}
	if list == nil {
		return nil, errUnreadableAnswer
	}
	items := make([]any, 0, len(list))
	for _, element := range list {
		raw, err := decodeJSONObject(element)
		if err != nil {
			return nil, err
		}
		item, err := projectBenefit(raw, false)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return fitListEnvelope(items, offset, len(items), listLimit)
}

// projectBenefit keeps only the measured benefit fields. The detail form adds
// decisions, payout info and the detail shape of combined offerings; every
// unlisted field at every depth is dropped.
func projectBenefit(src map[string]json.RawMessage, detail bool) (map[string]any, error) {
	out := make(map[string]any)
	if err := copyLeafFields(out, src,
		leafField{from: "uuid", to: "uuid", kind: leafUUID},
		leafField{from: "type", to: "type", kind: leafNonEmptyString},
		leafField{from: "typeGroup", to: "type_group", kind: leafString},
		leafField{from: "domain", to: "domain", kind: leafString},
		leafField{from: "status", to: "status", kind: leafNonEmptyString},
		leafField{from: "statusFrom", to: "status_from", kind: leafString, nullable: true, optional: true},
		leafField{from: "startOn", to: "start_on", kind: leafString, nullable: true},
		leafField{from: "endOn", to: "end_on", kind: leafString, nullable: true},
		leafField{from: "amount", to: "amount", kind: leafString},
		leafField{from: "amountType", to: "amount_type", kind: leafString},
		leafField{from: "currency", to: "currency", kind: leafString},
		leafField{from: "periodType", to: "period_type", kind: leafString},
		leafField{from: "migrated", to: "migrated", kind: leafBool},
	); err != nil {
		return nil, err
	}
	if err := projectObjectArrayField(out, src, "subjectPersons", "subject_persons", false,
		func(obj map[string]json.RawMessage) (map[string]any, error) {
			item := make(map[string]any)
			err := copyLeafFields(item, obj,
				leafField{from: "id", to: "id", kind: leafID},
				leafField{from: "fullName", to: "full_name", kind: leafNonEmptyString},
			)
			return item, err
		}); err != nil {
		return nil, err
	}
	if err := projectObjectArrayField(out, src, "combinedOfferings", "combined_offerings", false,
		projectCombinedOffering); err != nil {
		return nil, err
	}
	if !detail {
		return out, nil
	}
	if err := projectOptionalObjectArrayField(out, src, "decisions", "decisions", false,
		projectBenefitDecision); err != nil {
		return nil, err
	}
	if err := projectOptionalObjectField(out, src, "payoutInfo", "payout_info", true,
		projectPayoutInfo); err != nil {
		return nil, err
	}
	return out, nil
}

// projectCombinedOffering keeps only id, offering type and status change.
func projectCombinedOffering(obj map[string]json.RawMessage) (map[string]any, error) {
	out := make(map[string]any)
	err := copyLeafFields(out, obj,
		leafField{from: "id", to: "id", kind: leafID},
		leafField{from: "offeringType", to: "offering_type", kind: leafNonEmptyString},
		leafField{from: "statusChanged", to: "status_changed", kind: leafScalar, nullable: true},
	)
	return out, err
}

// projectBenefitDecision projects one decision and its nested sub-decisions
// with the same closed field list.
func projectBenefitDecision(obj map[string]json.RawMessage) (map[string]any, error) {
	out := make(map[string]any)
	if err := copyLeafFields(out, obj,
		leafField{from: "decisionId", to: "decision_id", kind: leafID},
		leafField{from: "decisionCode", to: "decision_code", kind: leafNonEmptyString},
		leafField{from: "documentNumber", to: "document_number", kind: leafString, nullable: true},
		leafField{from: "benefitCode", to: "benefit_code", kind: leafString, nullable: true},
		leafField{from: "startAt", to: "start_at", kind: leafString, nullable: true},
	); err != nil {
		return nil, err
	}
	if err := projectObjectArrayField(out, obj, "files", "files", false,
		func(file map[string]json.RawMessage) (map[string]any, error) {
			item := make(map[string]any)
			err := copyLeafFields(item, file,
				leafField{from: "id", to: "id", kind: leafID},
				leafField{from: "fileName", to: "file_name", kind: leafNonEmptyString},
			)
			return item, err
		}); err != nil {
		return nil, err
	}
	if err := projectObjectArrayField(out, obj, "subDecisions", "sub_decisions", false,
		projectBenefitDecision); err != nil {
		return nil, err
	}
	return out, nil
}

// projectPayoutInfo keeps the bank and owner and masks the account number.
func projectPayoutInfo(obj map[string]json.RawMessage) (map[string]any, error) {
	out := make(map[string]any)
	if err := copyLeafFields(out, obj,
		leafField{from: "bank", to: "bank", kind: leafString, nullable: true, optional: true},
		leafField{from: "owner", to: "owner", kind: leafString, nullable: true},
	); err != nil {
		return nil, err
	}
	if _, ok := obj["value"]; ok {
		if err := maskAccountField(out, obj, "value", "value", true); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// benefitsTool is the tool declaration of benefits({id?, offset?}).
func (s *Service) benefitsTool() service.Tool {
	return service.Tool{
		Name:         "benefits",
		Description:  benefitsDescription,
		InputSchema:  json.RawMessage(benefitsInputSchema),
		OutputSchema: json.RawMessage(benefitsOutputSchema),
		Handler:      s.handleBenefits,
	}
}

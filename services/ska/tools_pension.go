package ska

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	pensionOutputSchema = `{
		"type": "object",
		"properties": {
			"seniority": {
				"type": "object",
				"properties": {
					"years": {"type": "integer"},
					"months": {"type": "integer"},
					"days": {"type": "integer"}
				}
			},
			"pension_data": {
				"type": "object",
				"properties": {
					"pension_date": {"type": ["string", "null"]},
					"pension_granted": {"type": "boolean"}
				}
			},
			"funded_pension": {
				"type": "object",
				"properties": {
					"visible": {"type": "boolean"},
					"payments_total": {"type": "integer"}
				}
			}
		},
		"required": ["seniority", "pension_data", "funded_pension"]
	}`
	pensionDescription = "Reads Sotsiaalkindlustusamet pension data: the seniority total in years, " +
		"months and days, the applicant's pension date and whether a pension is granted, and whether " +
		"funded pension payments are visible with their total count. Funded payment entries are not " +
		"shown because none has been seen."
)

type pensionResult struct {
	Seniority     map[string]any `json:"seniority"`
	PensionData   map[string]any `json:"pension_data"`
	FundedPension map[string]any `json:"funded_pension"`
}

func (s *Service) handlePension(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}

	seniority, err := fetchSeniority(ctx, op.Client)
	if err != nil {
		return nil, err
	}
	pensionData, err := fetchPensionData(ctx, op.Client)
	if err != nil {
		return nil, err
	}
	visible, err := fetchFundedVisibility(ctx, op.Client)
	if err != nil {
		return nil, err
	}
	rawPayments, err := fetchRawJSON(ctx, op.Client, "funded_pension")
	if err != nil {
		return nil, err
	}
	paymentsTotal, err := countJSONArray(rawPayments)
	if err != nil {
		return nil, err
	}
	res := pensionResult{
		Seniority:   seniority,
		PensionData: pensionData,
		FundedPension: map[string]any{
			"visible":        visible,
			"payments_total": paymentsTotal,
		},
	}
	if err := service.CheckSize(res); err != nil {
		return nil, err
	}
	return res, nil
}

func fetchSeniority(ctx context.Context, c tara.Client) (map[string]any, error) {
	var src map[string]json.RawMessage
	if err := fetchJSON(ctx, c, "seniority", nil, nil, &src); err != nil {
		return nil, err
	}
	if src == nil {
		return nil, errUnreadableAnswer
	}
	out := make(map[string]any)
	err := copyLeafFields(out, src,
		leafField{from: "years", to: "years", kind: leafNonNegativeInt},
		leafField{from: "months", to: "months", kind: leafNonNegativeInt},
		leafField{from: "days", to: "days", kind: leafNonNegativeInt},
	)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func fetchPensionData(ctx context.Context, c tara.Client) (map[string]any, error) {
	var src map[string]json.RawMessage
	if err := fetchJSON(ctx, c, "pension_data", nil, nil, &src); err != nil {
		return nil, err
	}
	if src == nil {
		return nil, errUnreadableAnswer
	}
	out := make(map[string]any)
	err := copyLeafFields(out, src,
		leafField{from: "pensionDate", to: "pension_date", kind: leafDate},
		leafField{from: "pensionGranted", to: "pension_granted", kind: leafBool},
	)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func fetchFundedVisibility(ctx context.Context, c tara.Client) (bool, error) {
	raw, err := fetchRawJSON(ctx, c, "funded_visibility")
	if err != nil {
		return false, err
	}
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("true")) {
		return true, nil
	}
	if bytes.Equal(trimmed, []byte("false")) {
		return false, nil
	}
	return false, errUnreadableAnswer
}

func fetchRawJSON(ctx context.Context, c tara.Client, endpoint string) ([]byte, error) {
	var raw json.RawMessage
	if err := fetchJSON(ctx, c, endpoint, nil, nil, &raw); err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errUnreadableAnswer
	}
	return raw, nil
}

func (s *Service) pensionTool() service.Tool {
	return service.Tool{
		Name:         "pension",
		Description:  pensionDescription,
		InputSchema:  json.RawMessage(service.NoArguments),
		OutputSchema: json.RawMessage(pensionOutputSchema),
		Handler:      s.handlePension,
	}
}

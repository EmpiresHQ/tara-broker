package rahvastikuregister

import (
	"context"
	"encoding/json"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	whoamiSchema = `{
		"type": "object",
		"properties": {
			"personal_code": {"type": "string"},
			"name": {"type": "string"}
		},
		"required": ["personal_code", "name"]
	}`
	whoamiDescription = "Reports the personal code and name of the person logged in to Rahvastikuregister."
)

// Tools returns the tools this plugin offers an agent, in a fixed order.
func (s *Service) Tools() []service.Tool {
	return []service.Tool{{
		Name:         "whoami",
		Description:  whoamiDescription,
		InputSchema:  json.RawMessage(service.NoArguments),
		OutputSchema: json.RawMessage(whoamiSchema),
		Handler:      s.handleWhoami,
	}}
}

// whoamiResult is the answer of the whoami tool.
type whoamiResult struct {
	PersonalCode string `json:"personal_code"`
	Name         string `json:"name"`
}

// handleWhoami reports the person the session is logged in as. It still works
// when the register requires a data check.
func (s *Service) handleWhoami(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	acc, err := s.accountForTool(ctx, op.Client)
	if err != nil {
		return nil, err
	}
	res := whoamiResult{PersonalCode: acc.Code, Name: acc.name()}
	if err := service.CheckSize(res); err != nil {
		return nil, err
	}
	return res, nil
}

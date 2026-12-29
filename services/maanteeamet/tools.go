package maanteeamet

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
	whoamiDescription    = "Reports the personal code and name of the person logged in to Maanteeamet (Transpordiamet)."
	documentsDescription = "Lists the driving licence documents, categories and whole-licence notes of the logged-in person at Maanteeamet (Transpordiamet)."
	vehiclesDescription  = "Lists the vehicles registered for the logged-in person at Maanteeamet (Transpordiamet), with details."
	stateFeesDescription = "Returns the state fee prepayment balance and payments of the logged-in person at Maanteeamet (Transpordiamet)."

	documentsSchema = `{
		"type": "object",
		"properties": {
			"documents": {"type": "array", "items": {"type": "object"}}
		},
		"required": ["documents"]
	}`
	vehiclesSchema = `{
		"type": "object",
		"properties": {
			"vehicles": {"type": "array", "items": {"type": "object"}}
		},
		"required": ["vehicles"]
	}`
	stateFeesSchema = `{
		"type": "object",
		"properties": {
			"balance": {"type": "string"},
			"fees": {"type": "array", "items": {"type": "object"}},
			"complete": {"type": "boolean"}
		},
		"required": ["balance", "fees", "complete"]
	}`
)

// Tools returns the tools this plugin offers an agent, in a fixed order.
func (s *Service) Tools() []service.Tool {
	return []service.Tool{
		{
			Name:         "whoami",
			Description:  whoamiDescription,
			InputSchema:  json.RawMessage(service.NoArguments),
			OutputSchema: json.RawMessage(whoamiSchema),
			Handler:      s.handleWhoami,
		},
		{
			Name:         "documents",
			Description:  documentsDescription,
			InputSchema:  json.RawMessage(service.NoArguments),
			OutputSchema: json.RawMessage(documentsSchema),
			Handler:      s.handleDocuments,
		},
		{
			Name:         "vehicles",
			Description:  vehiclesDescription,
			InputSchema:  json.RawMessage(service.NoArguments),
			OutputSchema: json.RawMessage(vehiclesSchema),
			Handler:      s.handleVehicles,
		},
		{
			Name:         "state_fees",
			Description:  stateFeesDescription,
			InputSchema:  json.RawMessage(service.NoArguments),
			OutputSchema: json.RawMessage(stateFeesSchema),
			Handler:      s.handleStateFees,
		},
	}
}

// whoamiResult is the answer of the whoami tool.
type whoamiResult struct {
	PersonalCode string `json:"personal_code"`
	Name         string `json:"name"`
}

func (s *Service) handleWhoami(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	page, err := s.readPage(ctx, op.Client, readTool)
	if err != nil {
		return nil, err
	}
	if err := tara.ReportSelf(op.Client, page.actor, ""); err != nil {
		return nil, err
	}
	res := whoamiResult{PersonalCode: page.actor.ID, Name: page.actor.Name}
	if err := service.CheckSize(res); err != nil {
		return nil, err
	}
	return res, nil
}

func (s *Service) handleDocuments(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	body, err := s.readThroughMenu(ctx, op, menuForEndpoint("documents"))
	if err != nil {
		return nil, err
	}
	res, err := parseDocuments(body)
	if err != nil {
		return nil, err
	}
	if err := service.CheckSize(res); err != nil {
		return nil, err
	}
	return res, nil
}

func (s *Service) handleVehicles(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	body, err := s.readThroughMenu(ctx, op, menuForEndpoint("vehicles"))
	if err != nil {
		return nil, err
	}
	res, err := parseVehicles(body)
	if err != nil {
		return nil, err
	}
	if err := service.CheckSize(res); err != nil {
		return nil, err
	}
	return res, nil
}

func (s *Service) handleStateFees(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	body, err := s.readThroughMenu(ctx, op, menuForEndpoint("state_fees"))
	if err != nil {
		return nil, err
	}
	res, err := parseStateFees(body)
	if err != nil {
		return nil, err
	}
	if err := service.CheckSize(res); err != nil {
		return nil, err
	}
	return res, nil
}

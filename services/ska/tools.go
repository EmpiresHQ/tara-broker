package ska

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
	whoamiDescription = "Reports the personal code and name of the person logged in to Sotsiaalkindlustusamet."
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
		s.benefitsTool(),
		s.paymentsTool(),
		s.leaveDaysTool(),
		s.pensionTool(),
		s.applicationsTool(),
		s.inboxTool(),
		s.sendInquiryTool(),
		s.planChildLeaveTool(),
	}
}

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
	info, err := s.fetchUserinfo(ctx, op.Client, true)
	if err != nil {
		return nil, err
	}
	if err := reportSelf(op.Client, info); err != nil {
		return nil, err
	}
	res := whoamiResult{PersonalCode: info.PersonalCode, Name: info.Name}
	if err := service.CheckSize(res); err != nil {
		return nil, err
	}
	return res, nil
}

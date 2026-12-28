package eperearstikeskus

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const doctorOutputSchema = `{
	"type": "object",
	"properties": {
		"gpId": {"type": "string"},
		"name": {"type": "string"},
		"profession": {"type": "string"},
		"speciality": {"type": "string"},
		"registerId": {"type": "string"},
		"registerCode": {"type": "string"}
	},
	"required": ["gpId", "name", "profession", "speciality", "registerId", "registerCode"]
}`

var (
	errNoDoctor         = tara.Errf(tara.CodeUpstream, "no family doctor is reported")
	errMembershipDenied = tara.Errf(tara.CodeResourceDenied, "resource denied")
)

type doctorResult struct {
	GPID         string `json:"gpId"`
	Name         string `json:"name"`
	Profession   string `json:"profession"`
	Speciality   string `json:"speciality"`
	RegisterID   string `json:"registerId"`
	RegisterCode string `json:"registerCode"`
}

// Tools returns the tools this plugin offers an agent, in a fixed order.
func (s *Service) Tools() []service.Tool {
	return []service.Tool{s.doctorTool(), s.conversationsTool(), s.conversationTool(), s.sendQuestionTool()}
}

func (s *Service) doctorTool() service.Tool {
	return service.Tool{
		Name: "doctor",
		Description: "Reports the logged-in patient's current family doctor and practice " +
			"registration for target confirmation.",
		InputSchema:  json.RawMessage(service.NoArguments),
		OutputSchema: json.RawMessage(doctorOutputSchema),
		Handler:      s.handleDoctor,
	}
}

func (s *Service) handleDoctor(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	sc, err := s.verifiedToolContext(ctx, op)
	if err != nil {
		return nil, err
	}
	if sc.doctor == nil {
		return nil, errNoDoctor
	}
	d := *sc.doctor
	result := doctorResult{
		GPID:         strconv.FormatInt(d.gpID, 10),
		Name:         d.name,
		Profession:   d.profession,
		Speciality:   d.speciality,
		RegisterID:   strconv.FormatInt(d.registerID, 10),
		RegisterCode: d.registerCode,
	}
	if err := service.CheckSize(result); err != nil {
		return nil, err
	}
	return result, nil
}

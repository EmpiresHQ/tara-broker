package eesti

import (
	"context"
	"encoding/json"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// noArgumentsSchema is the input schema of a tool that takes no arguments.
	noArgumentsSchema = `{
		"type": "object",
		"properties": {},
		"additionalProperties": false
	}`
	whoamiSchema = `{
		"type": "object",
		"properties": {
			"personal_code": {"type": "string"},
			"name": {"type": "string"}
		},
		"required": ["personal_code", "name"]
	}`
	// resultLimit keeps room below tara.ResultLimit for the router's envelope.
	resultLimit = tara.ResultLimit - 2048
)

// The tool descriptions. Every tool of this plugin only reads.
const (
	whoamiDescription    = "Reports the personal code and name of the person logged in to eesti.ee."
	registersDescription = "Lists the state registers Andmejalgija (Andmejälgija) knows about " +
		"and whether each one answers."
	dataUseDescription = "Who asked for your data in the state registers (Andmejälgija), newest first." +
		" Not every register reports; `failed_registers` names the ones that did not answer this time."
)

// Errors the plugin writes itself. Their messages are fixed and never repeat a
// portal response body.
var (
	// errUnreadableRegisters is returned when the data-systems answer is not
	// the expected JSON.
	errUnreadableRegisters = tara.Errf(tara.CodeUpstream, "unreadable registers")
	// errUnreadableUsages is returned when the usages answer is not the
	// expected JSON.
	errUnreadableUsages = tara.Errf(tara.CodeUpstream, "unreadable usages")
	// errResultTooLarge is returned when a projected answer exceeds the limit.
	errResultTooLarge = tara.Errf(tara.CodeUpstream, "result too large")
	// errTimeZone is returned when the Europe/Tallinn zone cannot be loaded.
	errTimeZone = tara.Errf(tara.CodeUpstream, "time zone unavailable")
	// errCorrelationID is returned when no random correlation id can be made.
	errCorrelationID = tara.Errf(tara.CodeUpstream, "cannot generate correlation id")
)

// Tools returns the tools this plugin offers an agent, in a fixed order.
func (s *Service) Tools() []service.Tool {
	return append([]service.Tool{
		{
			Name:         "whoami",
			Description:  whoamiDescription,
			InputSchema:  json.RawMessage(noArgumentsSchema),
			OutputSchema: json.RawMessage(whoamiSchema),
			Handler:      s.handleWhoami,
		},
		{
			Name:         "registers",
			Description:  registersDescription,
			InputSchema:  json.RawMessage(noArgumentsSchema),
			OutputSchema: json.RawMessage(registersSchema),
			Handler:      s.handleRegisters,
		},
		{
			Name:         "data_use",
			Description:  dataUseDescription,
			InputSchema:  json.RawMessage(dataUseInputSchema),
			OutputSchema: json.RawMessage(dataUseOutputSchema),
			Handler:      s.handleDataUse,
		},
	}, s.personTools()...)
}

// checkOp rejects an operation that cannot be carried out.
func checkOp(op *tara.Op) error {
	if op == nil || op.Client == nil {
		return tara.Errf(tara.CodeBadRequest, "no operation")
	}
	return nil
}

// checkSize refuses a result that would not fit under the agent limit.
func checkSize(v any) error {
	encoded, err := json.Marshal(v)
	if err != nil {
		return tara.Errf(tara.CodeUpstream, "result does not marshal")
	}
	if len(encoded) > resultLimit {
		return errResultTooLarge
	}
	return nil
}

// whoamiResult is the answer of the whoami tool.
type whoamiResult struct {
	PersonalCode string `json:"personal_code"`
	Name         string `json:"name"`
}

// handleWhoami reports the person the session is logged in as.
func (s *Service) handleWhoami(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}
	info, err := s.personUserinfo(ctx, op.Client)
	if err != nil {
		return nil, err
	}
	res := whoamiResult{
		PersonalCode: info.PersonalCode[len("EE"):],
		Name:         info.FullName,
	}
	if err := checkSize(res); err != nil {
		return nil, err
	}
	return res, nil
}

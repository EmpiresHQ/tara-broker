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

	personSchema = `{
		"type": "object",
		"properties": {
			"personal_code": {
				"type": "string",
				"description": "Personal code of a child returned for this account by the register; omit for the logged-in person."
			}
		},
		"additionalProperties": false
	}`
	personDescription = "Reads one person's Rahvastikuregister record: main data, address and history, " +
		"documents with end dates, and family. Defaults to the logged-in person; personal_code selects a " +
		"child returned for the account. A grant to the owner includes the owner's children. Roles are " +
		"returned unchanged: R0 self, R1 mother, R2 father, R4 child, R5 ward, R6 guardian. Classifiers " +
		"and contact data are left out."
	personOutputSchema = `{
		"type": "object",
		"properties": {
			"main_data": {"type": "object"},
			"address": {"type": "object"},
			"former_residences": {"type": "array", "items": {"type": "object"}},
			"documents": {"type": "array", "items": {"type": "object"}},
			"children": {"type": "array", "items": {"type": "object"}},
			"parents": {"type": "array", "items": {"type": "object"}},
			"spouses": {"type": "array", "items": {"type": "object"}},
			"former_spouses": {"type": "array", "items": {"type": "object"}},
			"other_names": {"type": "array", "items": {"type": "object"}},
			"custodies": {},
			"place_of_stay": {},
			"registered_partners": {},
			"former_registered_partners": {},
			"deceased_children": {},
			"warning": {},
			"e_resident": {"type": "boolean"},
			"international_minor": {"type": "boolean"},
			"left_out": {"type": "array", "items": {"type": "string"}}
		}
	}`

	propertiesDescription = "Reads the properties registered to the logged-in person in Rahvastikuregister " +
		"and the people registered at each address. The residents list PDF is left out."
	propertiesOutputSchema = `{
		"type": "object",
		"properties": {
			"properties": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"address": {},
						"ads_oid": {},
						"code": {},
						"number": {},
						"registry_code": {},
						"validity": {},
						"residents": {
							"type": "object",
							"properties": {
								"residents": {"type": "array", "items": {"type": "object"}}
							}
						}
					}
				}
			},
			"left_out": {"type": "array", "items": {"type": "string"}}
		}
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
			Name:         "person",
			Description:  personDescription,
			InputSchema:  json.RawMessage(personSchema),
			OutputSchema: json.RawMessage(personOutputSchema),
			Handler:      s.handlePerson,
		},
		{
			Name:         "properties",
			Description:  propertiesDescription,
			InputSchema:  json.RawMessage(service.NoArguments),
			OutputSchema: json.RawMessage(propertiesOutputSchema),
			Handler:      s.handleProperties,
		},
	}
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

// personArgs is the input of the person tool.
type personArgs struct {
	PersonalCode *string `json:"personal_code"`
}

// handlePerson reads the logged-in person's record, or one eligible child's
// record after checking applicant-people in the same call.
func (s *Service) handlePerson(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in personArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if in.PersonalCode != nil && !validPersonalCode(*in.PersonalCode) {
		return nil, errInvalidCodeArg
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	acc, err := s.usableAccount(ctx, op.Client)
	if err != nil {
		return nil, err
	}
	code := acc.Code
	if in.PersonalCode != nil {
		code = *in.PersonalCode
		if err := s.requireChild(ctx, op.Client, code); err != nil {
			return nil, err
		}
	}
	body, err := s.readPersonData(ctx, op.Client, code)
	if err != nil {
		return nil, err
	}
	out, err := projectPersonData(body)
	if err != nil {
		return nil, err
	}
	if err := checkRecordCode(out, code); err != nil {
		return nil, err
	}
	return fitPerson(out)
}

// checkRecordCode refuses a record whose mainData.code names a different
// person than the requested code. A missing or null code is not compared.
func checkRecordCode(out map[string]any, code string) error {
	main, ok := out["main_data"].(map[string]any)
	if !ok {
		return nil
	}
	actual, ok := main["code"].(string)
	if !ok {
		return nil
	}
	if actual != code {
		return errUnreadablePerson
	}
	return nil
}

// handleProperties reads the owner's properties and their residents.
func (s *Service) handleProperties(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	if _, err := s.usableAccount(ctx, op.Client); err != nil {
		return nil, err
	}
	resp, err := doJSON(ctx, op.Client, "properties", nil, nil)
	if err != nil {
		return nil, err
	}
	if err := readStatus(resp.Status); err != nil {
		return nil, err
	}
	out, err := projectProperties(resp.Body)
	if err != nil {
		return nil, err
	}
	return fitProperties(out)
}

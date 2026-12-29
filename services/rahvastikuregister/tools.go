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

	applicationsDescription = "Rahvastikuregister applications with status words and those waiting for consent; " +
		"one request per call. Types unchanged: A01 residence registration, A02 residence termination, " +
		"A04 certificate, A05 birth, A06 name, A10 marriage, A11 extract, A12 divorce, A14 name change. " +
		"Status: 1 on hold, 2 incomplete, 3 signing, 5 cancelled, 6 in review, 7 finished, 8 returned."
	applicationsOutputSchema = `{
		"type": "object",
		"properties": {
			"applications": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"application_id": {"type": "integer"},
						"application_nr": {},
						"application_type": {"type": "string"},
						"application_status": {"type": "string"},
						"application_subtype": {},
						"application_info": {},
						"applicant": {
							"type": "object",
							"properties": {
								"code": {"type": "string"},
								"first_name": {"type": "string"},
								"last_name": {"type": "string"},
								"valid": {"type": "boolean"}
							}
						},
						"submit_date": {"type": "string"},
						"last_update": {"type": "string"},
						"issue_date": {},
						"application_closed_date": {},
						"authority": {},
						"comments": {"type": "array", "items": {"type": "string"}},
						"current_user_application": {"type": "boolean"},
						"deletable": {"type": "boolean"},
						"standard_form_type": {}
					}
				}
			},
			"applications_waiting_for_approval": {
				"type": "object",
				"properties": {
					"not_described": {"type": "boolean"},
					"items": {"type": "array", "items": {}}
				}
			},
			"document_applications": {
				"type": "object",
				"properties": {
					"not_described": {"type": "boolean"},
					"items": {"type": "array", "items": {}}
				}
			}
		}
	}`

	noticesInputSchema = `{
		"type": "object",
		"properties": {
			"page": {
				"type": "integer",
				"minimum": 1,
				"description": "Page number, from 1; the default is 1."
			},
			"page_size": {
				"type": "integer",
				"minimum": 1,
				"maximum": 100,
				"description": "Notices per page, 1 to 100; the default is 20."
			},
			"only_unread": {
				"type": "boolean",
				"description": "Return only unread notices; the default is false."
			}
		},
		"additionalProperties": false
	}`
	noticesDescription = "Lists Rahvastikuregister notices in pages, each with title, text, dates and ids. " +
		"Set only_unread to get only unread notices; reading here never marks a notice as read."
	noticesOutputSchema = `{
		"type": "object",
		"properties": {
			"items": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"id": {},
						"date": {},
						"read_date": {},
						"title": {"type": "string"},
						"text": {"type": "string"},
						"notice_id": {}
					}
				}
			},
			"total": {"type": "integer"},
			"page": {"type": "integer"},
			"page_size": {"type": "integer"},
			"has_next": {"type": "boolean"}
		}
	}`

	dataUseInputSchema = `{
		"type": "object",
		"properties": {
			"limit": {
				"type": "integer",
				"minimum": 1,
				"maximum": 1000,
				"description": "Maximum number of rows to return, 1 to 1000; the default is 200."
			}
		},
		"additionalProperties": false
	}`
	dataUseDescription = "Lists who looked at the logged-in person's data in Rahvastikuregister, newest " +
		"first, with time, receiver and action. limit is 1 to 1000; the default is 200."
	dataUseOutputSchema = `{
		"type": "object",
		"properties": {
			"items": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"time": {"type": "string"},
						"receiver": {"type": "string"},
						"action": {"type": "string"}
					}
				}
			},
			"total": {"type": "integer"}
		}
	}`

	restrictionsDescription = "Reads Rahvastikuregister bans on using the person's and children's data for " +
		"advertising (ADVERT) and research (RESEARCH). Returns type and restrictions for both branches; " +
		"dates pass through unchanged."
	restrictionsOutputSchema = `{
		"type": "object",
		"properties": {
			"advert_person_restrictions": {
				"type": "object",
				"properties": {
					"type": {"type": "string"},
					"restrictions": {
						"type": "array",
						"items": {
							"type": "object",
							"properties": {
								"code": {"type": "string"},
								"first_name": {"type": "string"},
								"last_name": {"type": "string"},
								"start_date": {},
								"end_date": {},
								"unlimited": {"type": "boolean"},
								"valid": {"type": "boolean"}
							}
						}
					}
				}
			},
			"research_person_restrictions": {
				"type": "object",
				"properties": {
					"type": {"type": "string"},
					"restrictions": {
						"type": "array",
						"items": {
							"type": "object",
							"properties": {
								"code": {"type": "string"},
								"first_name": {"type": "string"},
								"last_name": {"type": "string"},
								"start_date": {},
								"end_date": {},
								"unlimited": {"type": "boolean"},
								"valid": {"type": "boolean"}
							}
						}
					}
				}
			}
		}
	}`

	setRestrictionInputSchema = `{
		"type": "object",
		"properties": {
			"kind": {
				"type": "string",
				"enum": ["ADVERT", "RESEARCH"],
				"description": "Which use of data: ADVERT advertising or RESEARCH research."
			},
			"personal_code": {
				"type": "string",
				"description": "Personal code of a child returned for this account; omit for the logged-in person."
			},
			"action": {
				"type": "string",
				"enum": ["ban", "lift"],
				"description": "ban adds or replaces a ban; lift ends the ban."
			},
			"end_date": {
				"type": "string",
				"description": "Optional last day of a ban in YYYY-MM-DD form, today or later; omit for a ban without an end."
			}
		},
		"required": ["kind", "action"],
		"additionalProperties": false
	}`
	setRestrictionDescription = "Previews then bans or lifts use of the logged-in person's or a child's data for " +
		"advertising (ADVERT) or research (RESEARCH). personal_code selects a child returned for the account. " +
		"action is ban or lift; end_date is an optional last day for a ban. Nothing changes without confirm true " +
		"and the confirmation_id from the preview."
	setRestrictionOutputSchema = `{
		"type": "object",
		"properties": {
			"status": {"type": "string"},
			"state": {"type": "object"},
			"action": {"type": "string"},
			"type": {"type": "string"},
			"target": {"type": "object"},
			"end_day": {},
			"restrictions": {"type": "array", "items": {"type": "object"}}
		}
	}`

	answerResidenceConsentInputSchema = `{
		"type": "object",
		"properties": {
			"application_id": {
				"type": "integer",
				"minimum": 1,
				"description": "Application id from applicationsWaitingForApproval."
			},
			"action": {
				"type": "string",
				"enum": ["agree", "refuse"],
				"description": "agree to or refuse the residence registration."
			}
		},
		"required": ["application_id", "action"],
		"additionalProperties": false
	}`
	answerResidenceConsentDescription = "Previews then agrees to or refuses another person's application to " +
		"register a residence at the logged-in person's address. Only waiting residence applications (A01) are " +
		"supported. This is a legal act. The preview names the applicant, address and people requiring approval; " +
		"files are never returned or opened. Nothing changes without confirm true and the confirmation_id from " +
		"the preview."
	answerResidenceConsentOutputSchema = `{
		"type": "object",
		"properties": {
			"status": {"type": "string"},
			"state": {"type": "object"},
			"action": {"type": "string"},
			"legal_notice": {"type": "string"},
			"application_id": {"type": "integer"},
			"application_type": {"type": "string"},
			"application_status": {"type": "string"},
			"address": {"type": "string"},
			"applicant": {"type": "object"},
			"people": {"type": "array", "items": {"type": "object"}},
			"request": {"type": "object"}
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
			Actions:      []string{personChildAction},
			Handler:      s.handlePerson,
		},
		{
			Name:         "properties",
			Description:  propertiesDescription,
			InputSchema:  json.RawMessage(service.NoArguments),
			OutputSchema: json.RawMessage(propertiesOutputSchema),
			Handler:      s.handleProperties,
		},
		{
			Name:         "applications",
			Description:  applicationsDescription,
			InputSchema:  json.RawMessage(service.NoArguments),
			OutputSchema: json.RawMessage(applicationsOutputSchema),
			Handler:      s.handleApplications,
		},
		{
			Name:         "notices",
			Description:  noticesDescription,
			InputSchema:  json.RawMessage(noticesInputSchema),
			OutputSchema: json.RawMessage(noticesOutputSchema),
			Handler:      s.handleNotices,
		},
		{
			Name:         "data_use",
			Description:  dataUseDescription,
			InputSchema:  json.RawMessage(dataUseInputSchema),
			OutputSchema: json.RawMessage(dataUseOutputSchema),
			Handler:      s.handleDataUse,
		},
		{
			Name:         "restrictions",
			Description:  restrictionsDescription,
			InputSchema:  json.RawMessage(service.NoArguments),
			OutputSchema: json.RawMessage(restrictionsOutputSchema),
			Handler:      s.handleRestrictions,
		},
		{
			Name:         setRestrictionTool,
			Description:  setRestrictionDescription,
			InputSchema:  json.RawMessage(setRestrictionInputSchema),
			OutputSchema: json.RawMessage(setRestrictionOutputSchema),
			Write:        true,
			Confirmed:    true,
			Actions:      []string{"preview", restrictionActionBan, restrictionActionLift},
			Handler:      s.handleSetRestriction,
			Dispatch:     s.dispatchSetRestriction,
		},
		{
			Name:         answerResidenceConsentTool,
			Description:  answerResidenceConsentDescription,
			InputSchema:  json.RawMessage(answerResidenceConsentInputSchema),
			OutputSchema: json.RawMessage(answerResidenceConsentOutputSchema),
			Write:        true,
			Confirmed:    true,
			Actions:      []string{"preview", residenceActionAgree, residenceActionRefuse},
			Handler:      s.handleAnswerResidenceConsent,
			Dispatch:     s.dispatchAnswerResidenceConsent,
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

// personChildAction is the fixed audit marker of a successful child read.
const personChildAction = "child"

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
	res, err := fitPerson(out)
	if err != nil {
		return nil, err
	}
	if in.PersonalCode != nil {
		op.Action = personChildAction
	}
	return res, nil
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

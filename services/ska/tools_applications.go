package ska

import (
	"context"
	"encoding/json"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	applicationsOutputSchema = `{
		"type": "object",
		"properties": {
			"disability": {
				"type": "object",
				"properties": {
					"applications_total": {"type": "integer"},
					"qualifications": {
						"type": "object",
						"properties": {
							"messages_total": {"type": "integer"},
							"qualifications": {"type": "array", "items": {"type": "object"}}
						}
					}
				}
			},
			"pension": {
				"type": "object",
				"properties": {
					"applications_total": {"type": "integer"}
				}
			},
			"maintenance_allowance": {
				"type": "object",
				"properties": {
					"alimony_reports_total": {"type": "integer"},
					"eligible": {"type": "boolean"}
				}
			},
			"failed_sections": {"type": "array", "items": {"type": "string"}}
		},
		"required": ["failed_sections"]
	}`
	applicationsDescription = "Reads Sotsiaalkindlustusamet disability qualifications, maintenance " +
		"eligibility, and counts of disability, pension and maintenance allowance applications. " +
		"Application, alimony report and message entries are not shown because none has been seen. " +
		"failed_sections names a section that did not answer; portal words stay unchanged."
)

type applicationsResult struct {
	Disability     map[string]any `json:"disability,omitempty"`
	Pension        map[string]any `json:"pension,omitempty"`
	Maintenance    map[string]any `json:"maintenance_allowance,omitempty"`
	FailedSections []string       `json:"failed_sections"`
}

func (s *Service) handleApplications(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}

	res := applicationsResult{FailedSections: make([]string, 0)}
	var firstErr error
	fail := func(section string, err error) error {
		if isFatalSectionError(err) {
			return err
		}
		if firstErr == nil {
			firstErr = err
		}
		res.FailedSections = append(res.FailedSections, section)
		return nil
	}

	disability, err := fetchDisabilitySection(ctx, op.Client)
	if err != nil {
		if fatal := fail("disability", err); fatal != nil {
			return nil, fatal
		}
	} else {
		res.Disability = disability
	}

	pension, err := fetchPensionApplicationsSection(ctx, op.Client)
	if err != nil {
		if fatal := fail("pension", err); fatal != nil {
			return nil, fatal
		}
	} else {
		res.Pension = pension
	}

	maintenance, err := fetchMaintenanceAllowanceSection(ctx, op.Client)
	if err != nil {
		if fatal := fail("maintenance_allowance", err); fatal != nil {
			return nil, fatal
		}
	} else {
		res.Maintenance = maintenance
	}

	if len(res.FailedSections) == 3 {
		return nil, firstErr
	}
	if err := service.CheckSize(res); err != nil {
		return nil, err
	}
	return res, nil
}

func fetchDisabilitySection(ctx context.Context, c tara.Client) (map[string]any, error) {
	rawApplications, err := fetchRawJSON(ctx, c, "disability_applications")
	if err != nil {
		return nil, err
	}
	applicationsTotal, err := countJSONArray(rawApplications)
	if err != nil {
		return nil, err
	}

	var src map[string]json.RawMessage
	if err := fetchJSON(ctx, c, "disability_qualifications", nil, nil, &src); err != nil {
		return nil, err
	}
	if src == nil {
		return nil, errUnreadableAnswer
	}
	qualifications, err := projectQualifications(src)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"applications_total": applicationsTotal,
		"qualifications":     qualifications,
	}, nil
}

func projectQualifications(src map[string]json.RawMessage) (map[string]any, error) {
	out := make(map[string]any)
	rawMessages, ok := src["messages"]
	if !ok {
		return nil, errUnreadableAnswer
	}
	messagesTotal, err := countJSONArray(rawMessages)
	if err != nil {
		return nil, err
	}
	out["messages_total"] = messagesTotal

	rawQualifications, ok := src["qualifications"]
	if !ok {
		return nil, errUnreadableAnswer
	}
	list, err := decodeJSONArray(rawQualifications)
	if err != nil {
		return nil, errUnreadableAnswer
	}
	items := make([]any, 0, len(list))
	for _, element := range list {
		obj, err := decodeJSONObject(element)
		if err != nil {
			return nil, err
		}
		item := make(map[string]any)
		if err := copyLeafFields(item, obj,
			leafField{from: "applicationCode", to: "application_code", kind: leafFilteredNonEmptyString},
			leafField{from: "applicationSystemSource", to: "application_system_source", kind: leafFilteredNonEmptyString},
			leafField{from: "validUntil", to: "valid_until", kind: leafDate},
		); err != nil {
			return nil, err
		}
		rawQualMessages, ok := obj["messages"]
		if !ok {
			return nil, errUnreadableAnswer
		}
		qualMessagesTotal, err := countJSONArray(rawQualMessages)
		if err != nil {
			return nil, err
		}
		item["messages_total"] = qualMessagesTotal
		items = append(items, item)
	}
	out["qualifications"] = items
	return out, nil
}

func fetchPensionApplicationsSection(ctx context.Context, c tara.Client) (map[string]any, error) {
	rawApplications, err := fetchRawJSON(ctx, c, "pension_applications")
	if err != nil {
		return nil, err
	}
	total, err := countJSONArray(rawApplications)
	if err != nil {
		return nil, err
	}
	return map[string]any{"applications_total": total}, nil
}

func fetchMaintenanceAllowanceSection(ctx context.Context, c tara.Client) (map[string]any, error) {
	rawReports, err := fetchRawJSON(ctx, c, "alimony_reports")
	if err != nil {
		return nil, err
	}
	reportsTotal, err := countJSONArray(rawReports)
	if err != nil {
		return nil, err
	}
	var src map[string]json.RawMessage
	if err := fetchJSON(ctx, c, "maintenance_eligibility", nil, nil, &src); err != nil {
		return nil, err
	}
	if src == nil {
		return nil, errUnreadableAnswer
	}
	out := make(map[string]any)
	if err := copyLeafFields(out, src,
		leafField{from: "eligible", to: "eligible", kind: leafBool},
	); err != nil {
		return nil, err
	}
	out["alimony_reports_total"] = reportsTotal
	return out, nil
}

func (s *Service) applicationsTool() service.Tool {
	return service.Tool{
		Name:         "applications",
		Description:  applicationsDescription,
		InputSchema:  json.RawMessage(service.NoArguments),
		OutputSchema: json.RawMessage(applicationsOutputSchema),
		Handler:      s.handleApplications,
	}
}

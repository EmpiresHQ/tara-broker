package ska

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	leaveDaysOutputSchema = `{
		"type": "object",
		"properties": {
			"allowance_planning": {
				"type": "object",
				"properties": {
					"customer_planning_allowed": {"type": "boolean"},
					"allowance_plans": {"type": "array", "items": {"type": "object"}}
				}
			},
			"paternity_leave": {
				"type": "object",
				"properties": {
					"births": {"type": "array", "items": {"type": "object"}}
				}
			},
			"failed_sections": {"type": "array", "items": {"type": "string"}}
		},
		"required": ["failed_sections"]
	}`
	leaveDaysDescription = "Combines Sotsiaalkindlustusamet allowance planning with paternity leave " +
		"(planned and unplanned days). Plan fields depend on type: CHILD_LEAVE has child, unused_days and " +
		"last_plannable_date; CHILD_ALLOWANCE and family allowance have monthly_amount, monthly_rate and " +
		"period. Type words stay unchanged; birth dates return as YYYY-MM-DD. failed_sections names a " +
		"part that did not answer."
)

type leaveDaysResult struct {
	AllowancePlanning map[string]any `json:"allowance_planning,omitempty"`
	PaternityLeave    map[string]any `json:"paternity_leave,omitempty"`
	FailedSections    []string       `json:"failed_sections"`
}

func (s *Service) handleLeaveDays(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}

	res := leaveDaysResult{FailedSections: make([]string, 0)}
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

	planning, err := fetchAllowancePlanning(ctx, op.Client)
	if err != nil {
		if fatal := fail("allowance_planning", err); fatal != nil {
			return nil, fatal
		}
	} else {
		res.AllowancePlanning = planning
	}

	paternity, err := fetchPaternityLeave(ctx, op.Client)
	if err != nil {
		if fatal := fail("paternity_leave", err); fatal != nil {
			return nil, fatal
		}
	} else {
		res.PaternityLeave = paternity
	}

	if len(res.FailedSections) == 2 {
		return nil, firstErr
	}
	if err := service.CheckSize(res); err != nil {
		return nil, err
	}
	return res, nil
}

func isFatalSectionError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, tara.ErrMaybeExpired) || errors.Is(err, tara.ErrExpired) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	switch tara.CodeOf(err) {
	case tara.CodeBlocked, tara.CodeTimeout, tara.CodeBadRequest:
		return true
	}
	return false
}

func fetchAllowancePlanning(ctx context.Context, c tara.Client) (map[string]any, error) {
	var src map[string]json.RawMessage
	if err := fetchJSON(ctx, c, "allowance_planning", nil, nil, &src); err != nil {
		return nil, err
	}
	if src == nil {
		return nil, errUnreadableAnswer
	}
	out := make(map[string]any)
	if err := copyLeafFields(out, src,
		leafField{from: "customerPlanningAllowed", to: "customer_planning_allowed", kind: leafBool},
	); err != nil {
		return nil, err
	}
	if err := projectObjectArrayField(out, src, "allowancePlans", "allowance_plans", false,
		projectAllowancePlan); err != nil {
		return nil, err
	}
	return out, nil
}

func projectAllowancePlan(obj map[string]json.RawMessage) (map[string]any, error) {
	out := make(map[string]any)
	if err := copyLeafFields(out, obj,
		leafField{from: "type", to: "type", kind: leafFilteredNonEmptyString},
	); err != nil {
		return nil, err
	}
	if err := copyLeafFields(out, obj,
		leafField{from: "unusedDays", to: "unused_days", kind: leafNumber, optional: true},
		leafField{from: "lastPlannableDate", to: "last_plannable_date", kind: leafDate, optional: true},
		leafField{from: "monthlyAmount", to: "monthly_amount", kind: leafAmount, optional: true},
		leafField{from: "monthlyRate", to: "monthly_rate", kind: leafAmount, optional: true},
	); err != nil {
		return nil, err
	}
	if err := projectOptionalObjectField(out, obj, "child", "child", false, projectAllowanceChild); err != nil {
		return nil, err
	}
	if err := projectOptionalObjectField(out, obj, "period", "period", false, projectAllowancePeriod); err != nil {
		return nil, err
	}
	planType, _ := out["type"].(string)
	switch planType {
	case "CHILD_LEAVE":
		if !hasPlanField(obj, "child") || !hasPlanField(obj, "unusedDays") || !hasPlanField(obj, "lastPlannableDate") {
			return nil, errUnreadableAnswer
		}
	case "CHILD_ALLOWANCE", "ALLOWANCE_FOR_FAMILIES_WITH_MANY_CHILDREN":
		if !hasPlanField(obj, "monthlyAmount") || !hasPlanField(obj, "monthlyRate") || !hasPlanField(obj, "period") {
			return nil, errUnreadableAnswer
		}
	}
	return out, nil
}

func hasPlanField(obj map[string]json.RawMessage, name string) bool {
	_, ok := obj[name]
	return ok
}

func projectAllowanceChild(child map[string]json.RawMessage) (map[string]any, error) {
	item := make(map[string]any)
	err := copyLeafFields(item, child,
		leafField{from: "id", to: "id", kind: leafFilteredID},
		leafField{from: "name", to: "name", kind: leafFilteredNonEmptyString},
	)
	return item, err
}

func projectAllowancePeriod(period map[string]json.RawMessage) (map[string]any, error) {
	item := make(map[string]any)
	err := copyLeafFields(item, period,
		leafField{from: "startOn", to: "start_on", kind: leafDate},
		leafField{from: "endOn", to: "end_on", kind: leafDate},
	)
	return item, err
}

func fetchPaternityLeave(ctx context.Context, c tara.Client) (map[string]any, error) {
	var src map[string]json.RawMessage
	if err := fetchJSON(ctx, c, "paternity_leave", nil, nil, &src); err != nil {
		return nil, err
	}
	if src == nil {
		return nil, errUnreadableAnswer
	}
	out := make(map[string]any)
	if err := projectObjectArrayField(out, src, "births", "births", false,
		func(obj map[string]json.RawMessage) (map[string]any, error) {
			item := make(map[string]any)
			if err := copyLeafFields(item, obj,
				leafField{from: "id", to: "id", kind: leafFilteredID},
				leafField{from: "allowanceType", to: "allowance_type", kind: leafFilteredNonEmptyString},
				leafField{from: "dateOfBirth", to: "date_of_birth", kind: leafDayFirstDate},
				leafField{from: "plannedDays", to: "planned_days", kind: leafNumber},
				leafField{from: "unplannedDays", to: "unplanned_days", kind: leafNumber},
				leafField{from: "planningAllowed", to: "planning_allowed", kind: leafBool},
			); err != nil {
				return nil, err
			}
			return item, nil
		}); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) leaveDaysTool() service.Tool {
	return service.Tool{
		Name:         "leave_days",
		Description:  leaveDaysDescription,
		InputSchema:  json.RawMessage(service.NoArguments),
		OutputSchema: json.RawMessage(leaveDaysOutputSchema),
		Handler:      s.handleLeaveDays,
	}
}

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
	leaveDaysDescription = "Combines Sotsiaalkindlustusamet allowance planning (days left and the last date " +
		"to plan) with paternity leave (planned and unplanned days). Type words stay unchanged: CHILD_LEAVE " +
		"is child leave, CHILD_ALLOWANCE is child allowance and PATERNITY_LEAVE is paternity leave. " +
		"Subjects are omitted because their shape has not been seen. failed_sections names a part that did not answer."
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
		leafField{from: "unusedDays", to: "unused_days", kind: leafNumber},
		leafField{from: "lastPlannableDate", to: "last_plannable_date", kind: leafDate},
		leafField{from: "monthlyAmount", to: "monthly_amount", kind: leafAmount},
		leafField{from: "monthlyRate", to: "monthly_rate", kind: leafAmount},
	); err != nil {
		return nil, err
	}
	if err := projectObjectField(out, obj, "child", "child", false,
		func(child map[string]json.RawMessage) (map[string]any, error) {
			item := make(map[string]any)
			err := copyLeafFields(item, child,
				leafField{from: "id", to: "id", kind: leafFilteredID},
				leafField{from: "name", to: "name", kind: leafFilteredNonEmptyString},
			)
			return item, err
		}); err != nil {
		return nil, err
	}
	if err := projectObjectField(out, obj, "period", "period", false,
		func(period map[string]json.RawMessage) (map[string]any, error) {
			item := make(map[string]any)
			err := copyLeafFields(item, period,
				leafField{from: "startOn", to: "start_on", kind: leafDate},
				leafField{from: "endOn", to: "end_on", kind: leafDate},
			)
			return item, err
		}); err != nil {
		return nil, err
	}
	return out, nil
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
				leafField{from: "dateOfBirth", to: "date_of_birth", kind: leafDate},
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

package ska

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	planToolName = "plan_child_leave"
	actionPlan   = "plan"

	planAllowanceType = "CHILD_LEAVE"
	planDateLayout    = "2006-01-02"
)

const planChildLeaveDescription = "Previews or plans one CHILD_LEAVE (child leave) period for the logged-in person. " +
	"Each employer address must come from the owner; the tool never guesses, replaces or adds an employer. " +
	"Without account_suffix with several accounts, or without employers, returns choices and no confirmation. " +
	"Empty employers means no message. Send needs confirm:true and confirmation_id; unclear result is never repeated."

const planChildLeaveInputSchema = `{
	"type": "object",
	"properties": {
		"child_id": {
			"type": "string",
			"description": "Child id from the child.id of a current CHILD_LEAVE entry in leave_days."
		},
		"start_on": {
			"type": "string",
			"description": "First day of the child leave period, YYYY-MM-DD."
		},
		"end_on": {
			"type": "string",
			"description": "Last day of the child leave period, YYYY-MM-DD."
		},
		"account_suffix": {
			"type": "string",
			"minLength": 4,
			"maxLength": 4,
			"description": "Last four characters of the payout account. Leave out when only one account exists; with several accounts the tool returns the account suffixes."
		},
		"employers": {
			"type": "array",
			"description": "Employers to notify, each with a registry_code from the portal employer list and an email address supplied by the owner. Leave out to get the employer choices; use an empty list to plan without a message. The tool never adds an employer, guesses an address or replaces the owner's address.",
			"items": {
				"type": "object",
				"properties": {
					"registry_code": {"type": "string"},
					"email": {"type": "string"}
				},
				"required": ["registry_code", "email"],
				"additionalProperties": false
			}
		}
	},
	"required": ["child_id", "start_on", "end_on"],
	"additionalProperties": false
}`

const planChildLeaveOutputSchema = `{
	"type": "object",
	"properties": {
		"status": {"type": "string"},
		"state": {"type": "object"},
		"account_suffixes": {"type": "array", "items": {"type": "string"}},
		"employers": {"type": "array", "items": {"type": "object"}},
		"employer_list_readable": {"type": "boolean"},
		"note": {"type": "string"},
		"action": {"type": "string"},
		"allowance_type": {"type": "string"},
		"child_id": {"type": "string"},
		"child_name": {"type": "string"},
		"start_on": {"type": "string"},
		"end_on": {"type": "string"},
		"days": {"type": "integer"},
		"account_last_four": {"type": "string"}
	}
}`

type planEmployerArg struct {
	RegistryCode string `json:"registry_code"`
	Email        string `json:"email"`
}

type planChildLeaveArgs struct {
	ChildID       string             `json:"child_id"`
	StartOn       string             `json:"start_on"`
	EndOn         string             `json:"end_on"`
	AccountSuffix *string            `json:"account_suffix"`
	Employers     *[]planEmployerArg `json:"employers"`
}

type planPortalEmployer struct {
	RegistryCode string
	Name         string
}

type planResolvedEmployer struct {
	RegistryCode string
	Name         string
	Email        string
}

type planEmployerChoice struct {
	RegistryCode string `json:"registry_code"`
	Name         string `json:"name"`
}

type planEmployerPreview struct {
	RegistryCode string `json:"registry_code"`
	Name         string `json:"name"`
	Email        string `json:"email"`
}

type planChildLeaveChoices struct {
	AccountSuffixes      []string             `json:"account_suffixes,omitempty"`
	Employers            []planEmployerChoice `json:"employers"`
	EmployerListReadable bool                 `json:"employer_list_readable"`
	Note                 string               `json:"note,omitempty"`
}

type planChildLeavePreview struct {
	Action               string                `json:"action"`
	AllowanceType        string                `json:"allowance_type"`
	ChildID              string                `json:"child_id"`
	ChildName            string                `json:"child_name"`
	StartOn              string                `json:"start_on"`
	EndOn                string                `json:"end_on"`
	Days                 int                   `json:"days"`
	AccountLastFour      string                `json:"account_last_four"`
	Employers            []planEmployerPreview `json:"employers"`
	EmployerListReadable bool                  `json:"employer_list_readable"`
	Note                 string                `json:"note"`
}

type planEmployerState struct {
	RegistryCode string `json:"registry_code"`
	Name         string `json:"name"`
	Email        string `json:"email"`
}

type planChildLeaveState struct {
	CustomerPlanningAllowed bool                `json:"customer_planning_allowed"`
	AllowedStartOn          string              `json:"allowed_start_on"`
	AllowedEndOn            string              `json:"allowed_end_on"`
	DisabledDates           []string            `json:"disabled_dates"`
	EligibilityEndDate      string              `json:"eligibility_end_date"`
	PlannedDays             int                 `json:"planned_days"`
	UnplannedDays           int                 `json:"unplanned_days"`
	SubjectFullName         string              `json:"subject_full_name"`
	StartOn                 string              `json:"start_on"`
	EndOn                   string              `json:"end_on"`
	ChildEntry              any                 `json:"child_entry"`
	Account                 string              `json:"account"`
	Employers               []planEmployerState `json:"employers"`
	EmployerListReadable    bool                `json:"employer_list_readable"`
}

type planPrepared struct {
	ChildID   string
	StartOn   string
	EndOn     string
	Account   string
	Employers []planResolvedEmployer
}

type planPeriodBody struct {
	StartOn string `json:"startOn"`
	EndOn   string `json:"endOn"`
}

type planRequestBodyEmployer struct {
	RegistryCode string `json:"registryCode"`
	Name         string `json:"name"`
	Email        string `json:"email"`
}

type planRequestBody struct {
	Period        planPeriodBody            `json:"period"`
	AllowanceType string                    `json:"allowanceType"`
	ReceiverIban  string                    `json:"receiverIban"`
	SubjectID     string                    `json:"subjectId"`
	Employers     []planRequestBodyEmployer `json:"employers"`
}

type planPlanning struct {
	ChildEntry map[string]any
	ChildID    string
	ChildName  string
}

type planMeta struct {
	AllowedStartOn     string
	AllowedEndOn       string
	AllowedStart       time.Time
	AllowedEnd         time.Time
	DisabledDates      []string
	EligibilityEndDate string
	PlannedDays        int
	UnplannedDays      int
	SubjectFullName    string
}

// errPlanNotAllowed is the fixed refusal when the portal says planning is not
// allowed for this person.
var errPlanNotAllowed = tara.Errf(tara.CodeResourceDenied, "the portal refused this request")

func (s *Service) planChildLeaveTool() service.Tool {
	return service.Tool{
		Name:         planToolName,
		Description:  planChildLeaveDescription,
		InputSchema:  json.RawMessage(planChildLeaveInputSchema),
		OutputSchema: json.RawMessage(planChildLeaveOutputSchema),
		Write:        true,
		Confirmed:    true,
		Actions:      []string{"preview", actionPlan},
		Handler:      s.handlePlanChildLeave,
		Dispatch:     s.dispatchPlanChildLeave,
	}
}

func parsePlanChildLeaveArgs(args json.RawMessage) (planChildLeaveArgs, error) {
	var in planChildLeaveArgs
	if !utf8.Valid(args) {
		return in, errInvalidArguments
	}
	if err := service.DecodeArgs(args, &in); err != nil {
		return in, err
	}
	if strings.TrimSpace(in.ChildID) == "" {
		return in, errInvalidArguments
	}
	start, ok := parsePlanDate(in.StartOn)
	if !ok {
		return in, errInvalidArguments
	}
	end, ok := parsePlanDate(in.EndOn)
	if !ok || start.After(end) {
		return in, errInvalidArguments
	}
	if in.AccountSuffix != nil {
		if !utf8.ValidString(*in.AccountSuffix) || utf8.RuneCountInString(*in.AccountSuffix) != 4 {
			return in, errInvalidArguments
		}
	}
	if in.Employers != nil {
		seen := make(map[string]bool, len(*in.Employers))
		for _, employer := range *in.Employers {
			if strings.TrimSpace(employer.RegistryCode) == "" ||
				!utf8.ValidString(employer.RegistryCode) ||
				strings.TrimSpace(employer.Email) == "" ||
				!utf8.ValidString(employer.Email) {
				return in, errInvalidArguments
			}
			if seen[employer.RegistryCode] {
				return in, errInvalidArguments
			}
			seen[employer.RegistryCode] = true
		}
	}
	return in, nil
}

func parsePlanDate(raw string) (time.Time, bool) {
	if len(raw) != len(planDateLayout) {
		return time.Time{}, false
	}
	t, err := time.Parse(planDateLayout, raw)
	if err != nil || t.Format(planDateLayout) != raw {
		return time.Time{}, false
	}
	return t, true
}

func (s *Service) handlePlanChildLeave(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	in, err := parsePlanChildLeaveArgs(args)
	if err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	op.Prepared = nil

	planning, err := fetchPlanPlanning(ctx, op.Client, in.ChildID)
	if err != nil {
		return nil, err
	}
	meta, err := fetchPlanMeta(ctx, op.Client, in.ChildID)
	if err != nil {
		return nil, err
	}
	days, err := validatePlanPeriod(in.StartOn, in.EndOn, meta)
	if err != nil {
		return nil, err
	}

	accounts, err := fetchPlanAccounts(ctx, op.Client)
	if err != nil {
		return nil, err
	}
	account, accountSuffixes, needAccount, err := selectPlanAccount(accounts, in.AccountSuffix)
	if err != nil {
		return nil, err
	}

	portalEmployers, listErr := fetchPlanEmployers(ctx, op.Client)
	employersReadable := listErr == nil
	if listErr != nil && !planEmployerListUnreadable(listErr) {
		return nil, listErr
	}

	var resolved []planResolvedEmployer
	if in.Employers != nil && len(*in.Employers) > 0 {
		if !employersReadable {
			return nil, errUnreadableAnswer
		}
		resolved, err = resolvePlanEmployers(*in.Employers, portalEmployers)
		if err != nil {
			return nil, err
		}
	} else {
		resolved = make([]planResolvedEmployer, 0)
	}

	if needAccount || in.Employers == nil {
		choices := planChildLeaveChoices{
			Employers:            make([]planEmployerChoice, 0),
			EmployerListReadable: employersReadable,
		}
		notes := make([]string, 0, 2)
		if needAccount {
			choices.AccountSuffixes = accountSuffixes
			notes = append(notes, "Several payout accounts exist; call again with account_suffix.")
		}
		if in.Employers == nil {
			if employersReadable {
				for _, employer := range portalEmployers {
					choices.Employers = append(choices.Employers, planEmployerChoice{
						RegistryCode: employer.RegistryCode,
						Name:         filterText(employer.Name),
					})
				}
				notes = append(notes, "Choose employers from this list, or state employers as [] for no message.")
			} else {
				notes = append(notes, "The employer list could not be read; only a plan without a message is possible. State employers as [] to continue.")
			}
		}
		choices.Note = strings.Join(notes, " ")
		return service.Choices{Choices: choices}, nil
	}

	previewEmployers := make([]planEmployerPreview, 0, len(resolved))
	stateEmployers := make([]planEmployerState, 0, len(resolved))
	for _, employer := range resolved {
		previewEmployers = append(previewEmployers, planEmployerPreview{
			RegistryCode: employer.RegistryCode,
			Name:         filterText(employer.Name),
			Email:        employer.Email,
		})
		stateEmployers = append(stateEmployers, planEmployerState{
			RegistryCode: employer.RegistryCode,
			Name:         employer.Name,
			Email:        employer.Email,
		})
	}
	note := "The board will send the message to every employer listed here."
	if len(previewEmployers) == 0 {
		if !employersReadable {
			note = "The employer list could not be read; only a plan without a message is possible."
		} else {
			note = "No employer will get a message."
		}
	}
	preview := planChildLeavePreview{
		Action:               planToolName,
		AllowanceType:        planAllowanceType,
		ChildID:              planning.ChildID,
		ChildName:            planning.ChildName,
		StartOn:              in.StartOn,
		EndOn:                in.EndOn,
		Days:                 days,
		AccountLastFour:      planAccountSuffix(account),
		Employers:            previewEmployers,
		EmployerListReadable: employersReadable,
		Note:                 note,
	}
	stateEmployersState := planChildLeaveState{
		CustomerPlanningAllowed: true,
		AllowedStartOn:          meta.AllowedStartOn,
		AllowedEndOn:            meta.AllowedEndOn,
		DisabledDates:           sortedPlanDates(meta.DisabledDates),
		EligibilityEndDate:      meta.EligibilityEndDate,
		PlannedDays:             meta.PlannedDays,
		UnplannedDays:           meta.UnplannedDays,
		SubjectFullName:         meta.SubjectFullName,
		StartOn:                 in.StartOn,
		EndOn:                   in.EndOn,
		ChildEntry:              planning.ChildEntry,
		Account:                 account,
		Employers:               stateEmployers,
		EmployerListReadable:    employersReadable,
	}
	state, err := json.Marshal(stateEmployersState)
	if err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "result does not marshal")
	}
	op.Prepared = &planPrepared{
		ChildID:   in.ChildID,
		StartOn:   in.StartOn,
		EndOn:     in.EndOn,
		Account:   account,
		Employers: resolved,
	}
	op.Action = actionPlan
	return service.Preview{Preview: preview, State: state}, nil
}

func (s *Service) dispatchPlanChildLeave(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	in, err := parsePlanChildLeaveArgs(args)
	if err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	prepared, ok := op.Prepared.(*planPrepared)
	if !ok || prepared == nil || prepared.ChildID != in.ChildID ||
		prepared.StartOn != in.StartOn || prepared.EndOn != in.EndOn || prepared.Account == "" ||
		in.Employers == nil || len(prepared.Employers) != len(*in.Employers) {
		return nil, errInvalidArguments
	}
	if in.AccountSuffix != nil && planAccountSuffix(prepared.Account) != *in.AccountSuffix {
		return nil, errInvalidArguments
	}
	for i, arg := range *in.Employers {
		if prepared.Employers[i].RegistryCode != arg.RegistryCode ||
			prepared.Employers[i].Email != arg.Email {
			return nil, errInvalidArguments
		}
	}
	employers := make([]planRequestBodyEmployer, 0, len(prepared.Employers))
	for _, employer := range prepared.Employers {
		employers = append(employers, planRequestBodyEmployer{
			RegistryCode: employer.RegistryCode,
			Name:         employer.Name,
			Email:        employer.Email,
		})
	}
	body, err := json.Marshal(planRequestBody{
		Period:        planPeriodBody{StartOn: prepared.StartOn, EndOn: prepared.EndOn},
		AllowanceType: planAllowanceType,
		ReceiverIban:  prepared.Account,
		SubjectID:     prepared.ChildID,
		Employers:     employers,
	})
	if err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "could not build the request")
	}
	op.Action = actionPlan
	resp, err := op.Client.Do(ctx, tara.Request{
		Endpoint: "child_leave_plan",
		Header: http.Header{
			"Accept":       []string{acceptJSON},
			"Content-Type": []string{acceptJSON},
		},
		Body: body,
	})
	if err != nil {
		switch tara.CodeOf(err) {
		case tara.CodeBadRequest, tara.CodeNotConnected, tara.CodeDenied, tara.CodeTimeout:
			return nil, err
		default:
			return nil, errPortalUnknown
		}
	}
	if resp == nil {
		return nil, errPortalUnknown
	}
	switch {
	case resp.Status >= 200 && resp.Status < 300:
		return service.WriteResult{Status: "accepted"}, nil
	case resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden:
		return nil, tara.ErrMaybeExpired
	case resp.Status >= 400 && resp.Status < 500:
		return nil, tara.Errf(tara.CodeResourceDenied, "the portal refused this request")
	default:
		return nil, errPortalUnknown
	}
}

func fetchPlanPlanning(ctx context.Context, c tara.Client, childID string) (planPlanning, error) {
	var doc map[string]json.RawMessage
	if err := fetchJSON(ctx, c, "child_leave_planning", nil, nil, &doc); err != nil {
		return planPlanning{}, err
	}
	if doc == nil {
		return planPlanning{}, errUnreadableAnswer
	}
	rawAllowed, ok := doc["customerPlanningAllowed"]
	if !ok {
		return planPlanning{}, errUnreadableAnswer
	}
	var allowed bool
	if rawAllowed == nil || !validLeaf(rawAllowed, leafBool) ||
		json.Unmarshal(rawAllowed, &allowed) != nil {
		return planPlanning{}, errUnreadableAnswer
	}
	if !allowed {
		return planPlanning{}, errPlanNotAllowed
	}
	rawPlans, ok := doc["allowancePlans"]
	if !ok {
		return planPlanning{}, errUnreadableAnswer
	}
	plans, err := decodeJSONArray(rawPlans)
	if err != nil {
		return planPlanning{}, errUnreadableAnswer
	}
	var match map[string]json.RawMessage
	for _, raw := range plans {
		obj, err := decodeJSONObject(raw)
		if err != nil {
			return planPlanning{}, errUnreadableAnswer
		}
		rawType, ok := obj["type"]
		if !ok {
			return planPlanning{}, errUnreadableAnswer
		}
		entryType, ok := jsonStringValue(rawType)
		if !ok || strings.TrimSpace(entryType) == "" {
			return planPlanning{}, errUnreadableAnswer
		}
		if entryType != planAllowanceType {
			continue
		}
		childRaw, ok := obj["child"]
		if !ok {
			return planPlanning{}, errUnreadableAnswer
		}
		childObj, err := decodeJSONObject(childRaw)
		if err != nil {
			return planPlanning{}, errUnreadableAnswer
		}
		idRaw, ok := childObj["id"]
		if !ok {
			return planPlanning{}, errUnreadableAnswer
		}
		id, ok := planRawID(idRaw)
		if !ok {
			return planPlanning{}, errUnreadableAnswer
		}
		if id == childID {
			if match != nil {
				return planPlanning{}, errUnreadableAnswer
			}
			match = obj
		}
	}
	if match == nil {
		return planPlanning{}, errInvalidArguments
	}
	projected, err := projectAllowancePlan(match)
	if err != nil {
		return planPlanning{}, err
	}
	childName := ""
	if child, ok := projected["child"].(map[string]any); ok {
		if name, ok := child["name"].(string); ok {
			childName = name
		}
	}
	return planPlanning{ChildEntry: projected, ChildID: childID, ChildName: childName}, nil
}

func planRawID(raw json.RawMessage) (string, bool) {
	if value, ok := jsonStringValue(raw); ok {
		if strings.TrimSpace(value) == "" {
			return "", false
		}
		return value, true
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err != nil {
		return "", false
	}
	value := number.String()
	return value, value != ""
}

func fetchPlanMeta(ctx context.Context, c tara.Client, childID string) (planMeta, error) {
	var doc map[string]json.RawMessage
	query := url.Values{"subjectId": []string{childID}}
	if err := fetchJSON(ctx, c, "child_leave_meta", nil, query, &doc); err != nil {
		return planMeta{}, err
	}
	if doc == nil {
		return planMeta{}, errUnreadableAnswer
	}
	rawRange, ok := doc["allowedPlanningRange"]
	if !ok {
		return planMeta{}, errUnreadableAnswer
	}
	rangeObj, err := decodeJSONObject(rawRange)
	if err != nil {
		return planMeta{}, errUnreadableAnswer
	}
	startOn, start, err := planDateMember(rangeObj, "startOn")
	if err != nil {
		return planMeta{}, err
	}
	endOn, end, err := planDateMember(rangeObj, "endOn")
	if err != nil {
		return planMeta{}, err
	}
	if start.After(end) {
		return planMeta{}, errUnreadableAnswer
	}
	rawDisabled, ok := doc["disabledDates"]
	if !ok {
		return planMeta{}, errUnreadableAnswer
	}
	list, err := decodeJSONArray(rawDisabled)
	if err != nil {
		return planMeta{}, errUnreadableAnswer
	}
	disabled := make([]string, 0, len(list))
	for _, raw := range list {
		date, ok := jsonStringValue(raw)
		if !ok {
			return planMeta{}, errUnreadableAnswer
		}
		if _, ok := parsePlanDate(date); !ok {
			return planMeta{}, errUnreadableAnswer
		}
		disabled = append(disabled, date)
	}
	eligibilityEnd, _, err := planDateMember(doc, "eligibilityEndDate")
	if err != nil {
		return planMeta{}, err
	}
	rawPlanned, ok := doc["plannedDays"]
	if !ok {
		return planMeta{}, errUnreadableAnswer
	}
	planned, err := decodeCount(rawPlanned)
	if err != nil {
		return planMeta{}, err
	}
	rawUnplanned, ok := doc["unplannedDays"]
	if !ok {
		return planMeta{}, errUnreadableAnswer
	}
	unplanned, err := decodeCount(rawUnplanned)
	if err != nil {
		return planMeta{}, err
	}
	rawName, ok := doc["subjectFullName"]
	if !ok {
		return planMeta{}, errUnreadableAnswer
	}
	name, ok := jsonStringValue(rawName)
	if !ok {
		return planMeta{}, errUnreadableAnswer
	}
	return planMeta{
		AllowedStartOn:     startOn,
		AllowedEndOn:       endOn,
		AllowedStart:       start,
		AllowedEnd:         end,
		DisabledDates:      disabled,
		EligibilityEndDate: eligibilityEnd,
		PlannedDays:        planned,
		UnplannedDays:      unplanned,
		SubjectFullName:    name,
	}, nil
}

func planDateMember(obj map[string]json.RawMessage, name string) (string, time.Time, error) {
	raw, ok := obj[name]
	if !ok {
		return "", time.Time{}, errUnreadableAnswer
	}
	value, ok := jsonStringValue(raw)
	if !ok {
		return "", time.Time{}, errUnreadableAnswer
	}
	parsed, ok := parsePlanDate(value)
	if !ok {
		return "", time.Time{}, errUnreadableAnswer
	}
	return value, parsed, nil
}

func validatePlanPeriod(startOn, endOn string, meta planMeta) (int, error) {
	start, ok := parsePlanDate(startOn)
	if !ok {
		return 0, errInvalidArguments
	}
	end, ok := parsePlanDate(endOn)
	if !ok || start.After(end) {
		return 0, errInvalidArguments
	}
	if start.Before(meta.AllowedStart) || end.After(meta.AllowedEnd) {
		return 0, errInvalidArguments
	}
	for _, raw := range meta.DisabledDates {
		date, err := time.Parse(planDateLayout, raw)
		if err != nil {
			return 0, errUnreadableAnswer
		}
		if !date.Before(start) && !date.After(end) {
			return 0, errInvalidArguments
		}
	}
	days := int(end.Sub(start)/(24*time.Hour)) + 1
	return days, nil
}

func fetchPlanAccounts(ctx context.Context, c tara.Client) ([]string, error) {
	var list []json.RawMessage
	if err := fetchJSON(ctx, c, "child_leave_accounts", nil, nil, &list); err != nil {
		return nil, err
	}
	if list == nil {
		return nil, errUnreadableAnswer
	}
	accounts := make([]string, 0, len(list))
	for _, raw := range list {
		value, ok := jsonStringValue(raw)
		if !ok {
			return nil, errUnreadableAnswer
		}
		value = strings.TrimSpace(value)
		if value == "" || utf8.RuneCountInString(value) <= 4 {
			return nil, errUnreadableAnswer
		}
		accounts = append(accounts, value)
	}
	return accounts, nil
}

func planAccountSuffix(account string) string {
	runes := []rune(account)
	if len(runes) <= 4 {
		return ""
	}
	return string(runes[len(runes)-4:])
}

func selectPlanAccount(accounts []string, suffix *string) (string, []string, bool, error) {
	if suffix != nil {
		chosen := ""
		matches := 0
		for _, account := range accounts {
			if planAccountSuffix(account) == *suffix {
				matches++
				chosen = account
			}
		}
		if matches != 1 {
			return "", nil, false, errInvalidArguments
		}
		return chosen, nil, false, nil
	}
	if len(accounts) == 0 {
		return "", nil, false, errInvalidArguments
	}
	if len(accounts) == 1 {
		return accounts[0], nil, false, nil
	}
	suffixes := make([]string, 0, len(accounts))
	for _, account := range accounts {
		suffixes = append(suffixes, planAccountSuffix(account))
	}
	return "", suffixes, true, nil
}

func fetchPlanEmployers(ctx context.Context, c tara.Client) ([]planPortalEmployer, error) {
	resp, err := doGet(ctx, c, "child_leave_employers", nil)
	if err != nil {
		return nil, err
	}
	switch resp.Status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, tara.ErrMaybeExpired
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, errUnreadableAnswer
	}
	list, err := decodeJSONArray(resp.Body)
	if err != nil {
		return nil, errUnreadableAnswer
	}
	employers := make([]planPortalEmployer, 0, len(list))
	seen := make(map[string]bool, len(list))
	for _, raw := range list {
		obj, err := decodeJSONObject(raw)
		if err != nil {
			return nil, errUnreadableAnswer
		}
		rawCode, ok := obj["registryCode"]
		if !ok {
			return nil, errUnreadableAnswer
		}
		code, ok := jsonStringValue(rawCode)
		if !ok || strings.TrimSpace(code) == "" {
			return nil, errUnreadableAnswer
		}
		rawName, ok := obj["name"]
		if !ok {
			return nil, errUnreadableAnswer
		}
		name, ok := jsonStringValue(rawName)
		if !ok || strings.TrimSpace(name) == "" {
			return nil, errUnreadableAnswer
		}
		if seen[code] {
			return nil, errUnreadableAnswer
		}
		seen[code] = true
		employers = append(employers, planPortalEmployer{RegistryCode: code, Name: name})
	}
	return employers, nil
}

func planEmployerListUnreadable(err error) bool {
	return errors.Is(err, errUnreadableAnswer)
}

func resolvePlanEmployers(args []planEmployerArg, portal []planPortalEmployer) ([]planResolvedEmployer, error) {
	byCode := make(map[string]planPortalEmployer, len(portal))
	for _, employer := range portal {
		byCode[employer.RegistryCode] = employer
	}
	seen := make(map[string]bool, len(args))
	out := make([]planResolvedEmployer, 0, len(args))
	for _, arg := range args {
		if seen[arg.RegistryCode] {
			return nil, errInvalidArguments
		}
		seen[arg.RegistryCode] = true
		employer, ok := byCode[arg.RegistryCode]
		if !ok {
			return nil, errInvalidArguments
		}
		out = append(out, planResolvedEmployer{
			RegistryCode: employer.RegistryCode,
			Name:         employer.Name,
			Email:        arg.Email,
		})
	}
	return out, nil
}

func sortedPlanDates(dates []string) []string {
	out := append([]string(nil), dates...)
	sort.Strings(out)
	if out == nil {
		out = []string{}
	}
	return out
}

func validatePlanChildLeaveBody(body []byte) error {
	fields, err := decodeExactInquiryFields(body, "period", "allowanceType", "receiverIban", "subjectId", "employers")
	if err != nil {
		return err
	}
	periodFields, err := decodeExactInquiryFields(fields["period"], "startOn", "endOn")
	if err != nil {
		return err
	}
	startOn, ok := jsonStringValue(periodFields["startOn"])
	if !ok {
		return errPlanInvalidBody
	}
	startDate, ok := parsePlanDate(startOn)
	if !ok {
		return errPlanInvalidBody
	}
	endOn, ok := jsonStringValue(periodFields["endOn"])
	if !ok {
		return errPlanInvalidBody
	}
	endDate, ok := parsePlanDate(endOn)
	if !ok || startDate.After(endDate) {
		return errPlanInvalidBody
	}
	allowanceType, ok := jsonStringValue(fields["allowanceType"])
	if !ok || allowanceType != planAllowanceType {
		return errPlanInvalidBody
	}
	iban, ok := jsonStringValue(fields["receiverIban"])
	if !ok || strings.TrimSpace(iban) == "" {
		return errPlanInvalidBody
	}
	subjectID, ok := jsonStringValue(fields["subjectId"])
	if !ok || strings.TrimSpace(subjectID) == "" {
		return errPlanInvalidBody
	}
	employersRaw, err := decodeJSONArray(fields["employers"])
	if err != nil {
		return errPlanInvalidBody
	}
	seen := make(map[string]bool, len(employersRaw))
	for _, raw := range employersRaw {
		employerFields, err := decodeExactInquiryFields(raw, "registryCode", "name", "email")
		if err != nil {
			return errPlanInvalidBody
		}
		for _, key := range []string{"registryCode", "name", "email"} {
			value, ok := jsonStringValue(employerFields[key])
			if !ok || strings.TrimSpace(value) == "" {
				return errPlanInvalidBody
			}
		}
		code, _ := jsonStringValue(employerFields["registryCode"])
		if seen[code] {
			return errPlanInvalidBody
		}
		seen[code] = true
	}
	return nil
}

var errPlanInvalidBody = errInvalidArguments

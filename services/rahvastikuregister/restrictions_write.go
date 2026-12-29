package rahvastikuregister

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	setRestrictionTool = "set_restriction"

	restrictionKindAdvert   = "ADVERT"
	restrictionKindResearch = "RESEARCH"
	restrictionActionBan    = "ban"
	restrictionActionLift   = "lift"

	restrictionZone        = "Europe/Tallinn"
	restrictionDayLayout   = "2006-01-02"
	restrictionWallLayout  = "2006-01-02T15:04:05"
	restrictionMaxEndYear  = 2100
	restrictionApplicants  = "restriction_applicants"
	restrictionList        = "restriction_list"
	restrictionSetEndpoint = "restriction_set"
)

var (
	errRestrictionArgs    = tara.Errf(tara.CodeBadRequest, "invalid arguments")
	errRestrictionTarget  = tara.Errf(tara.CodeBadRequest, "the restriction list has no single row for this person")
	errRestrictionEndDate = tara.Errf(tara.CodeBadRequest, "end_date must be today or later, at most year 2100")
	errRestrictionRefused = tara.Errf(tara.CodeResourceDenied, "the portal refused the restriction change")
	errRestrictionUnknown = tara.Errf(tara.CodeDeliveryUnknown, "%s", tara.PortalUnknownMessage)
)

type setRestrictionArgs struct {
	Kind         string  `json:"kind"`
	PersonalCode *string `json:"personal_code"`
	Action       string  `json:"action"`
	EndDate      *string `json:"end_date"`
}

type restrictionDate struct {
	Text string
	Day  time.Time
}

type restrictionWriteRow struct {
	Code      string
	FirstName string
	LastName  string
	StartRaw  json.RawMessage
	StartNull bool
	EndRaw    json.RawMessage
	EndNull   bool
	Unlimited bool
	Valid     bool
}

type restrictionWriteBranch struct {
	Type                    string
	Language                json.RawMessage
	RestrictionsWithChanges bool
	Rows                    []restrictionWriteRow
	State                   []byte
}

type restrictionSendRow struct {
	Code      string          `json:"code"`
	FirstName string          `json:"firstName"`
	LastName  string          `json:"lastName"`
	StartDate json.RawMessage `json:"startDate"`
	EndDate   json.RawMessage `json:"endDate"`
	Unlimited bool            `json:"unlimited"`
}

type restrictionPostBranch struct {
	Type                    string               `json:"type"`
	Language                json.RawMessage      `json:"language"`
	RestrictionsWithChanges bool                 `json:"restrictionsWithChanges"`
	Restrictions            []restrictionSendRow `json:"restrictions"`
}

type restrictionPreviewTarget struct {
	Code      string `json:"code"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
}

type restrictionPreviewRow struct {
	Code      string          `json:"code"`
	FirstName string          `json:"first_name"`
	LastName  string          `json:"last_name"`
	StartDate json.RawMessage `json:"start_date"`
	EndDate   json.RawMessage `json:"end_date"`
	Unlimited bool            `json:"unlimited"`
}

type restrictionPreview struct {
	Action                  string                   `json:"action"`
	Type                    string                   `json:"type"`
	Target                  restrictionPreviewTarget `json:"target"`
	Child                   bool                     `json:"child"`
	ActiveBefore            bool                     `json:"active_before"`
	EndDay                  *string                  `json:"end_day"`
	Language                json.RawMessage          `json:"language"`
	RestrictionsWithChanges bool                     `json:"restrictions_with_changes"`
	StartDate               json.RawMessage          `json:"start_date"`
	EndDate                 json.RawMessage          `json:"end_date"`
	Unlimited               bool                     `json:"unlimited"`
	Restrictions            []restrictionPreviewRow  `json:"restrictions"`
}

type restrictionPlan struct {
	Preview restrictionPreview
	Body    restrictionPostBranch
	State   []byte
}

// restrictionPlannedClient carries the plan built by the confirming Handler
// into Dispatch in the same operation. It changes nothing about the portal.
type restrictionPlannedClient struct {
	tara.Client
	args []byte
	plan *restrictionPlan
}

// handleSetRestriction previews one restriction change and returns the
// private branch state the broker compares before dispatch.
func (s *Service) handleSetRestriction(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	in, endDay, err := decodeSetRestrictionArgs(args)
	if err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	plan, err := s.restrictionPlan(ctx, op, in, endDay)
	if err != nil {
		return nil, err
	}
	op.Action = in.Action
	base := op.Client
	if planned, ok := base.(*restrictionPlannedClient); ok && planned != nil {
		base = planned.Client
	}
	op.Client = &restrictionPlannedClient{
		Client: base,
		args:   append([]byte(nil), args...),
		plan:   plan,
	}
	return service.Preview{Preview: plan.Preview, State: plan.State}, nil
}

// dispatchSetRestriction sends the one restriction change and reads the list
// again. An accepted write is never turned into an error by the later read.
func (s *Service) dispatchSetRestriction(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	planned, ok := op.Client.(*restrictionPlannedClient)
	if !ok || planned == nil || planned.plan == nil || !bytes.Equal(planned.args, args) {
		return nil, tara.Errf(tara.CodeUpstream, "invalid preview")
	}
	plan := planned.plan
	planned.plan = nil
	op.Client = planned.Client
	body, err := json.Marshal(plan.Body)
	if err != nil {
		return nil, tara.Errf(tara.CodeBadRequest, "could not build the request")
	}
	resp, err := doJSON(ctx, op.Client, restrictionSetEndpoint, nil, body)
	if err != nil {
		switch tara.CodeOf(err) {
		case tara.CodeBadRequest, tara.CodeDenied, tara.CodeNotConnected, tara.CodeActorRefused:
			return nil, err
		default:
			return nil, errRestrictionUnknown
		}
	}
	switch {
	case resp.Status >= http.StatusOK && resp.Status < http.StatusMultipleChoices:
	case resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden:
		return nil, tara.ErrMaybeExpired
	case resp.Status >= http.StatusBadRequest && resp.Status < http.StatusInternalServerError:
		return nil, errRestrictionRefused
	default:
		return nil, errRestrictionUnknown
	}
	readResp, err := doJSON(ctx, op.Client, restrictionList, nil, nil)
	if err != nil {
		return service.WriteResult{Status: "accepted"}, nil
	}
	if err := readStatus(readResp.Status); err != nil {
		return service.WriteResult{Status: "accepted"}, nil
	}
	state, err := projectRestrictionsAfterWrite(readResp.Body)
	if err != nil {
		return service.WriteResult{Status: "accepted"}, nil
	}
	result := service.WriteResult{Status: "sent", State: state}
	if err := service.CheckSize(result); err != nil {
		return service.WriteResult{Status: "accepted"}, nil
	}
	return result, nil
}

func decodeSetRestrictionArgs(args json.RawMessage) (setRestrictionArgs, *time.Time, error) {
	var in setRestrictionArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return in, nil, err
	}
	if in.Kind != restrictionKindAdvert && in.Kind != restrictionKindResearch {
		return in, nil, errRestrictionArgs
	}
	if in.Action != restrictionActionBan && in.Action != restrictionActionLift {
		return in, nil, errRestrictionArgs
	}
	if in.PersonalCode != nil && !validPersonalCode(*in.PersonalCode) {
		return in, nil, errInvalidCodeArg
	}
	if in.Action == restrictionActionLift && in.EndDate != nil {
		return in, nil, errRestrictionArgs
	}
	var endDay *time.Time
	if in.EndDate != nil {
		day, err := parseRestrictionDay(*in.EndDate)
		if err != nil {
			return in, nil, err
		}
		if day.Year() > restrictionMaxEndYear {
			return in, nil, errRestrictionEndDate
		}
		endDay = &day
	}
	return in, endDay, nil
}

func parseRestrictionDay(s string) (time.Time, error) {
	if len(s) != len(restrictionDayLayout) {
		return time.Time{}, errRestrictionArgs
	}
	day, err := time.Parse(restrictionDayLayout, s)
	if err != nil {
		return time.Time{}, errRestrictionArgs
	}
	return day, nil
}

func (s *Service) restrictionPlan(ctx context.Context, op *tara.Op, in setRestrictionArgs, endDay *time.Time) (*restrictionPlan, error) {
	acc, err := s.usableAccount(ctx, op.Client)
	if err != nil {
		return nil, err
	}
	code := acc.Code
	child := false
	if in.PersonalCode != nil {
		code = *in.PersonalCode
		child = true
		if err := s.requireChildAt(ctx, op.Client, restrictionApplicants, code); err != nil {
			return nil, err
		}
	}
	resp, err := doJSON(ctx, op.Client, restrictionList, nil, nil)
	if err != nil {
		return nil, err
	}
	if err := readStatus(resp.Status); err != nil {
		return nil, err
	}
	branch, current, err := parseRestrictionWriteAnswer(resp.Body, in.Kind)
	if err != nil {
		return nil, err
	}
	return buildRestrictionPlan(branch, current, in, endDay, code, child, op)
}

func parseRestrictionWriteAnswer(body []byte, kind string) (*restrictionWriteBranch, restrictionDate, error) {
	branches, current, err := parseRestrictionListAnswer(body)
	if err != nil {
		return nil, restrictionDate{}, err
	}
	key, _ := restrictionBranchKey(kind)
	return branches[key], current, nil
}

func parseRestrictionListAnswer(body []byte) (map[string]*restrictionWriteBranch, restrictionDate, error) {
	u := errUnreadableRestrictions
	src, err := parseRawObject(body, u)
	if err != nil {
		return nil, restrictionDate{}, u
	}
	curRaw, ok := src["currentDate"]
	if !ok || isJSONNullRaw(curRaw) {
		return nil, restrictionDate{}, u
	}
	var curText string
	if err := json.Unmarshal(curRaw, &curText); err != nil {
		return nil, restrictionDate{}, u
	}
	current, ok := parseRestrictionCurrentDate(curText)
	if !ok {
		return nil, restrictionDate{}, u
	}
	branches := make(map[string]*restrictionWriteBranch, 2)
	for _, def := range []struct {
		key      string
		expected string
	}{
		{"advertPersonRestrictions", restrictionKindAdvert},
		{"researchPersonRestrictions", restrictionKindResearch},
	} {
		raw, ok := src[def.key]
		if !ok || isJSONNullRaw(raw) {
			return nil, restrictionDate{}, u
		}
		branch, err := parseRestrictionWriteBranch(raw, def.expected, u)
		if err != nil {
			return nil, restrictionDate{}, u
		}
		branches[def.key] = branch
	}
	return branches, current, nil
}

func parseRestrictionWriteBranch(raw json.RawMessage, expected string, u error) (*restrictionWriteBranch, error) {
	branchSrc, err := parseRawObject(raw, u)
	if err != nil {
		return nil, u
	}
	typ, err := requiredString(branchSrc, "type", u)
	if err != nil || typ != expected {
		return nil, u
	}
	langRaw, ok := branchSrc["language"]
	if !ok {
		return nil, u
	}
	language, err := compactRaw(langRaw)
	if err != nil {
		return nil, u
	}
	rwc, err := requiredRestrictionBool(branchSrc, "restrictionsWithChanges", u)
	if err != nil {
		return nil, u
	}
	list, present, err := arrayMember(branchSrc, "restrictions", u)
	if err != nil || !present {
		return nil, u
	}
	state, err := canonicalJSONRaw(raw)
	if err != nil {
		return nil, u
	}
	branch := &restrictionWriteBranch{
		Type:                    typ,
		Language:                language,
		RestrictionsWithChanges: rwc,
		Rows:                    make([]restrictionWriteRow, 0, len(list)),
		State:                   state,
	}
	for _, element := range list {
		itemSrc, err := parseRawObject(element, u)
		if err != nil {
			return nil, u
		}
		code, err := requiredString(itemSrc, "code", u)
		if err != nil {
			return nil, u
		}
		first, err := requiredString(itemSrc, "firstName", u)
		if err != nil {
			return nil, u
		}
		last, err := requiredString(itemSrc, "lastName", u)
		if err != nil {
			return nil, u
		}
		row := restrictionWriteRow{Code: code, FirstName: first, LastName: last}
		startRaw, ok := itemSrc["startDate"]
		if !ok {
			return nil, u
		}
		if isJSONNullRaw(startRaw) {
			row.StartNull = true
		} else if row.StartRaw, err = compactRaw(startRaw); err != nil {
			return nil, u
		}
		endRaw, ok := itemSrc["endDate"]
		if !ok {
			return nil, u
		}
		if isJSONNullRaw(endRaw) {
			row.EndNull = true
		} else if row.EndRaw, err = compactRaw(endRaw); err != nil {
			return nil, u
		}
		if row.Unlimited, err = requiredRestrictionBool(itemSrc, "unlimited", u); err != nil {
			return nil, u
		}
		if row.Valid, err = requiredRestrictionBool(itemSrc, "valid", u); err != nil {
			return nil, u
		}
		branch.Rows = append(branch.Rows, row)
	}
	return branch, nil
}

func canonicalJSONRaw(raw json.RawMessage) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

func restrictionBranchKey(kind string) (string, string) {
	if kind == restrictionKindResearch {
		return "researchPersonRestrictions", restrictionKindResearch
	}
	return "advertPersonRestrictions", restrictionKindAdvert
}

func requiredRestrictionBool(src map[string]json.RawMessage, key string, unreadable error) (bool, error) {
	raw, ok := src[key]
	if !ok || isJSONNullRaw(raw) {
		return false, unreadable
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, unreadable
	}
	return value, nil
}

func compactRaw(raw json.RawMessage) (json.RawMessage, error) {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return nil, err
	}
	return json.RawMessage(append([]byte(nil), buf.Bytes()...)), nil
}

func parseRestrictionCurrentDate(raw string) (restrictionDate, bool) {
	if len(raw) < len(restrictionWallLayout) {
		return restrictionDate{}, false
	}
	base, err := time.Parse(restrictionWallLayout, raw[:len(restrictionWallLayout)])
	if err != nil {
		return restrictionDate{}, false
	}
	rest := raw[len(restrictionWallLayout):]
	ms := "000"
	if strings.HasPrefix(rest, ".") {
		i := 1
		for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
			i++
		}
		if i == 1 {
			return restrictionDate{}, false
		}
		digits := rest[1:i]
		if len(digits) > 3 {
			digits = digits[:3]
		}
		for len(digits) < 3 {
			digits += "0"
		}
		ms = digits
		rest = rest[i:]
	}
	if rest != "" && rest != "Z" {
		return restrictionDate{}, false
	}
	day := time.Date(base.Year(), base.Month(), base.Day(), 0, 0, 0, 0, time.UTC)
	return restrictionDate{Text: raw[:len(restrictionWallLayout)] + "." + ms + "Z", Day: day}, true
}

func buildRestrictionPlan(branch *restrictionWriteBranch, current restrictionDate, in setRestrictionArgs, endDay *time.Time, code string, child bool, op *tara.Op) (*restrictionPlan, error) {
	target := -1
	matches := 0
	for i := range branch.Rows {
		if branch.Rows[i].Code == code {
			target = i
			matches++
		}
	}
	if matches != 1 {
		return nil, errRestrictionTarget
	}
	today := current.Day
	if !op.Now.IsZero() {
		loc, err := time.LoadLocation(restrictionZone)
		if err != nil {
			return nil, tara.Errf(tara.CodeUpstream, "time zone unavailable")
		}
		local := op.Now.In(loc)
		clockDay := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
		if clockDay.After(today) {
			today = clockDay
		}
	}
	if endDay != nil && endDay.Before(today) {
		return nil, errRestrictionEndDate
	}
	currentRaw := mustJSONString(current.Text)
	sendRows := make([]restrictionSendRow, 0, len(branch.Rows))
	previewRows := make([]restrictionPreviewRow, 0, len(branch.Rows))
	var targetRow restrictionSendRow
	var targetSource restrictionWriteRow
	for i, row := range branch.Rows {
		start := row.StartRaw
		if row.StartNull {
			start = mustJSONString(current.Text)
		}
		end := row.EndRaw
		unlimited := row.Unlimited
		if i == target {
			targetSource = row
			switch in.Action {
			case restrictionActionBan:
				if endDay != nil {
					end = mustJSONString(endDay.Format(restrictionDayLayout) + "T12:00:00.000Z")
					unlimited = false
				} else {
					end = json.RawMessage("null")
					unlimited = true
				}
			case restrictionActionLift:
				end = currentRaw
				unlimited = false
			}
		} else if row.EndNull {
			end = json.RawMessage(`""`)
		}
		sent := restrictionSendRow{
			Code:      row.Code,
			FirstName: row.FirstName,
			LastName:  row.LastName,
			StartDate: cloneRaw(start),
			EndDate:   cloneRaw(end),
			Unlimited: unlimited,
		}
		sendRows = append(sendRows, sent)
		previewRows = append(previewRows, restrictionPreviewRow{
			Code:      sent.Code,
			FirstName: sent.FirstName,
			LastName:  sent.LastName,
			StartDate: cloneRaw(sent.StartDate),
			EndDate:   cloneRaw(sent.EndDate),
			Unlimited: sent.Unlimited,
		})
		if i == target {
			targetRow = sent
		}
	}
	var endDayText *string
	if endDay != nil {
		text := endDay.Format(restrictionDayLayout)
		endDayText = &text
	}
	preview := restrictionPreview{
		Action:                  in.Action,
		Type:                    branch.Type,
		Target:                  restrictionPreviewTarget{Code: targetSource.Code, FirstName: targetSource.FirstName, LastName: targetSource.LastName},
		Child:                   child,
		ActiveBefore:            targetSource.Unlimited || !targetSource.EndNull,
		EndDay:                  endDayText,
		Language:                cloneRaw(branch.Language),
		RestrictionsWithChanges: branch.RestrictionsWithChanges,
		StartDate:               cloneRaw(targetRow.StartDate),
		EndDate:                 cloneRaw(targetRow.EndDate),
		Unlimited:               targetRow.Unlimited,
		Restrictions:            previewRows,
	}
	if len(branch.State) == 0 {
		return nil, tara.Errf(tara.CodeUpstream, "result does not marshal")
	}
	return &restrictionPlan{
		Preview: preview,
		Body: restrictionPostBranch{
			Type:                    branch.Type,
			Language:                cloneRaw(branch.Language),
			RestrictionsWithChanges: branch.RestrictionsWithChanges,
			Restrictions:            sendRows,
		},
		State: append([]byte(nil), branch.State...),
	}, nil
}

func mustJSONString(s string) json.RawMessage {
	raw, err := json.Marshal(s)
	if err != nil {
		return json.RawMessage(`""`)
	}
	return raw
}

func cloneRaw(raw json.RawMessage) json.RawMessage {
	return json.RawMessage(append([]byte(nil), raw...))
}

func projectRestrictionsAfterWrite(body []byte) (map[string]any, error) {
	if _, _, err := parseRestrictionListAnswer(body); err != nil {
		return nil, err
	}
	return projectRestrictions(body)
}

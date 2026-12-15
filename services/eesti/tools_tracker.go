package eesti

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	registersSchema = `{
		"type": "object",
		"properties": {
			"registers": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"code": {"type": "string"},
						"name": {"type": "string"},
						"available": {"type": "boolean"}
					},
					"required": ["code", "name", "available"]
				}
			}
		},
		"required": ["registers"]
	}`
	dataUseInputSchema = `{
		"type": "object",
		"properties": {
			"registers": {
				"type": "array",
				"items": {"type": "string"},
				"description": "Register codes to query; default: every available register."
			},
			"from": {
				"type": "string",
				"description": "First date of the period, YYYY-MM-DD; default 90 days before today."
			},
			"to": {
				"type": "string",
				"description": "Last date of the period, YYYY-MM-DD; default today."
			},
			"exclude_receiver": {
				"type": "string",
				"description": "Drop rows whose receiver contains this text, ignoring case."
			},
			"limit": {
				"type": "integer",
				"description": "Maximum number of rows to return, 1 to 1000; default 200."
			}
		},
		"additionalProperties": false
	}`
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
						"register": {"type": "string"},
						"register_name": {"type": "string"},
						"action": {"type": "string"}
					},
					"required": ["time", "receiver", "register", "register_name", "action"]
				}
			},
			"total": {"type": "integer"},
			"failed_registers": {"type": "array", "items": {"type": "string"}},
			"partial_registers": {"type": "array", "items": {"type": "string"}}
		},
		"required": ["items", "total", "failed_registers", "partial_registers"]
	}`
)

// The limits and defaults of the data_use tool.
const (
	maxRegisters      = 40
	defaultLimit      = 200
	maxLimit          = 1000
	defaultPeriodDays = 90
	tallinnZone       = "Europe/Tallinn"
	dateLayout        = "2006-01-02"
	logTimeLayout     = "2006-01-02T15:04:05"
)

// newCorrelationID returns a fresh version 4 UUID from crypto/rand.
func newCorrelationID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", errCorrelationID
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// trackerGet performs one Andmejälgija request: it carries Accept and a fresh
// X-Correlation-Id, and returns the response whatever its status. A transport
// error is passed on unchanged.
func trackerGet(ctx context.Context, c tara.Client, endpoint string, query url.Values) (*tara.Response, error) {
	if c == nil {
		return nil, errNoClient
	}
	id, err := newCorrelationID()
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(ctx, tara.Request{
		Endpoint: endpoint,
		Query:    query,
		Header: http.Header{
			"Accept":           []string{acceptJSON},
			"X-Correlation-Id": []string{id},
		},
	})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errNoResponse
	}
	return resp, nil
}

// trackerStatus maps a data-request status: 401 and 403 are a possibly expired
// session, everything but 200 is an upstream failure (400 included).
func trackerStatus(status int) error {
	switch status {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return tara.ErrMaybeExpired
	default:
		return tara.Errf(tara.CodeUpstream, "unexpected status %d", status)
	}
}

// rawDataSystem is one register of GET /andmejalgija/api/v1/data-systems.
// Available is a pointer so that a missing field is refused while an explicit
// false is kept.
type rawDataSystem struct {
	Key       string `json:"key"`
	EnValue   string `json:"enValue"`
	Available *bool  `json:"available"`
}

// fetchDataSystems reads the register list.
func fetchDataSystems(ctx context.Context, c tara.Client) ([]rawDataSystem, error) {
	resp, err := trackerGet(ctx, c, "data_systems", nil)
	if err != nil {
		return nil, err
	}
	if err := trackerStatus(resp.Status); err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(resp.Body)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, errUnreadableRegisters
	}
	var systems []rawDataSystem
	if err := json.Unmarshal(trimmed, &systems); err != nil || systems == nil {
		return nil, errUnreadableRegisters
	}
	for _, ds := range systems {
		if ds.Key == "" || ds.Available == nil {
			return nil, errUnreadableRegisters
		}
	}
	return systems, nil
}

// registerItem is one register in the answer of the registers tool.
type registerItem struct {
	Code      string `json:"code"`
	Name      string `json:"name"`
	Available bool   `json:"available"`
}

// registersResult is the answer of the registers tool.
type registersResult struct {
	Registers []registerItem `json:"registers"`
}

// handleRegisters lists the registers Andmejälgija knows about.
func (s *Service) handleRegisters(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}
	if _, err := s.personUserinfo(ctx, op.Client); err != nil {
		return nil, err
	}
	systems, err := fetchDataSystems(ctx, op.Client)
	if err != nil {
		return nil, err
	}
	res := registersResult{Registers: make([]registerItem, 0, len(systems))}
	for _, ds := range systems {
		res.Registers = append(res.Registers, registerItem{
			Code:      ds.Key,
			Name:      ds.EnValue,
			Available: *ds.Available,
		})
	}
	if err := checkSize(res); err != nil {
		return nil, err
	}
	return res, nil
}

// dataUseArgs are the arguments of the data_use tool. From and To are
// pointers so that an explicitly supplied empty string is refused instead of
// falling back to the default.
type dataUseArgs struct {
	Registers       []string `json:"registers"`
	From            *string  `json:"from"`
	To              *string  `json:"to"`
	ExcludeReceiver string   `json:"exclude_receiver"`
	Limit           *int     `json:"limit"`
}

// dataUseItem is one usage row of the data_use answer.
type dataUseItem struct {
	Time         string `json:"time"`
	Receiver     string `json:"receiver"`
	Register     string `json:"register"`
	RegisterName string `json:"register_name"`
	Action       string `json:"action"`
}

// dataUseResult is the answer of the data_use tool.
type dataUseResult struct {
	Items            []dataUseItem `json:"items"`
	Total            int           `json:"total"`
	FailedRegisters  []string      `json:"failed_registers"`
	PartialRegisters []string      `json:"partial_registers"`
}

// validRegisterCode accepts 1 to 80 lower-case letters, digits and
// underscores.
func validRegisterCode(s string) bool {
	if len(s) < 1 || len(s) > 80 {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch >= 'a' && ch <= 'z', ch >= '0' && ch <= '9', ch == '_':
		default:
			return false
		}
	}
	return true
}

// dateOnly keeps the calendar date of t in UTC.
func dateOnly(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// parseDate parses the named argument as one YYYY-MM-DD date.
func parseDate(field, s string) (time.Time, error) {
	if len(s) != len(dateLayout) {
		return time.Time{}, tara.Errf(tara.CodeBadRequest, "invalid %s date", field)
	}
	t, err := time.Parse(dateLayout, s)
	if err != nil {
		return time.Time{}, tara.Errf(tara.CodeBadRequest, "invalid %s date", field)
	}
	return dateOnly(t), nil
}

// rawUsage is one row of findUsageResponses.
type rawUsage struct {
	LogTime        string `json:"logTime"`
	Receiver       string `json:"receiver"`
	InfoSystemCode string `json:"infoSystemCode"`
	Action         string `json:"action"`
}

// timedUsage is a validated row with its parsed log time.
type timedUsage struct {
	rawUsage
	when time.Time
	date time.Time
}

// usagesAnswer is the parsed answer of GET /andmejalgija/api/v1/usages.
type usagesAnswer struct {
	Rows    []timedUsage
	Failed  []string
	Partial []string
}

// parseUsages validates one usages answer.
func parseUsages(body []byte) (*usagesAnswer, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errUnreadableUsages
	}
	var envelope struct {
		FindUsageResponses        json.RawMessage `json:"findUsageResponses"`
		FailedResponseDataSystems json.RawMessage `json:"failedResponseDataSystems"`
		PartiallyLoadedSystems    json.RawMessage `json:"partiallyLoadedSystems"`
	}
	if err := json.Unmarshal(trimmed, &envelope); err != nil {
		return nil, errUnreadableUsages
	}
	rowsRaw := bytes.TrimSpace(envelope.FindUsageResponses)
	if len(rowsRaw) == 0 || rowsRaw[0] != '[' {
		return nil, errUnreadableUsages
	}
	var rows []rawUsage
	if err := json.Unmarshal(rowsRaw, &rows); err != nil || rows == nil {
		return nil, errUnreadableUsages
	}
	failed, err := parseStringArray(envelope.FailedResponseDataSystems)
	if err != nil {
		return nil, err
	}
	partial, err := parseStringArray(envelope.PartiallyLoadedSystems)
	if err != nil {
		return nil, err
	}
	answer := &usagesAnswer{
		Rows:    make([]timedUsage, 0, len(rows)),
		Failed:  failed,
		Partial: partial,
	}
	for _, row := range rows {
		if row.Receiver == "" || row.InfoSystemCode == "" || row.Action == "" {
			return nil, errUnreadableUsages
		}
		when, err := time.Parse(logTimeLayout, row.LogTime)
		if err != nil {
			return nil, errUnreadableUsages
		}
		answer.Rows = append(answer.Rows, timedUsage{
			rawUsage: row,
			when:     when,
			date:     dateOnly(when),
		})
	}
	return answer, nil
}

// parseStringArray validates one required array of strings. A missing or null
// field is refused; an explicit [] stays an empty, non-nil slice.
func parseStringArray(raw json.RawMessage) ([]string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, errUnreadableUsages
	}
	var list []string
	if err := json.Unmarshal(trimmed, &list); err != nil || list == nil {
		return nil, errUnreadableUsages
	}
	return list, nil
}

// handleDataUse reports who asked for the person's data in the state registers.
func (s *Service) handleDataUse(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in dataUseArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := checkOp(op); err != nil {
		return nil, err
	}
	if len(in.Registers) > maxRegisters {
		return nil, tara.Errf(tara.CodeBadRequest, "too many registers")
	}
	for _, code := range in.Registers {
		if !validRegisterCode(code) {
			return nil, tara.Errf(tara.CodeBadRequest, "invalid register code")
		}
	}
	limit := defaultLimit
	if in.Limit != nil {
		if *in.Limit < 1 || *in.Limit > maxLimit {
			return nil, tara.Errf(tara.CodeBadRequest, "limit must be between 1 and %d", maxLimit)
		}
		limit = *in.Limit
	}

	loc, err := time.LoadLocation(tallinnZone)
	if err != nil {
		return nil, errTimeZone
	}
	now := op.Now
	if now.IsZero() {
		now = tara.RealClock{}.Now()
	}
	today := dateOnly(now.In(loc))
	from := today.AddDate(0, 0, -defaultPeriodDays)
	to := today
	if in.From != nil {
		from, err = parseDate("from", *in.From)
		if err != nil {
			return nil, err
		}
	}
	if in.To != nil {
		to, err = parseDate("to", *in.To)
		if err != nil {
			return nil, err
		}
	}
	if from.After(to) {
		return nil, tara.Errf(tara.CodeBadRequest, "from is after to")
	}

	if _, err := s.personUserinfo(ctx, op.Client); err != nil {
		return nil, err
	}

	keys := in.Registers
	var names map[string]string
	if len(keys) == 0 {
		systems, err := fetchDataSystems(ctx, op.Client)
		if err != nil {
			return nil, err
		}
		names = make(map[string]string, len(systems))
		for _, ds := range systems {
			names[ds.Key] = ds.EnValue
			if *ds.Available {
				keys = append(keys, ds.Key)
			}
		}
	}

	query := url.Values{"dataSystemCodes": []string{strings.Join(keys, ",")}}
	resp, err := trackerGet(ctx, op.Client, "usages", query)
	if err != nil {
		return nil, err
	}
	if err := trackerStatus(resp.Status); err != nil {
		return nil, err
	}
	answer, err := parseUsages(resp.Body)
	if err != nil {
		return nil, err
	}

	exclude := strings.ToLower(in.ExcludeReceiver)
	kept := make([]timedUsage, 0, len(answer.Rows))
	for _, row := range answer.Rows {
		if row.date.Before(from) || row.date.After(to) {
			continue
		}
		if exclude != "" && strings.Contains(strings.ToLower(row.Receiver), exclude) {
			continue
		}
		kept = append(kept, row)
	}
	sort.SliceStable(kept, func(i, j int) bool {
		return kept[i].when.After(kept[j].when)
	})
	total := len(kept)
	if len(kept) > limit {
		kept = kept[:limit]
	}
	items := make([]dataUseItem, 0, len(kept))
	for _, row := range kept {
		name := ""
		if names != nil {
			name = names[row.InfoSystemCode]
		}
		items = append(items, dataUseItem{
			Time:         row.LogTime,
			Receiver:     row.Receiver,
			Register:     row.InfoSystemCode,
			RegisterName: name,
			Action:       row.Action,
		})
	}
	res := dataUseResult{
		Items:            items,
		Total:            total,
		FailedRegisters:  answer.Failed,
		PartialRegisters: answer.Partial,
	}
	if err := checkSize(res); err != nil {
		return nil, err
	}
	return res, nil
}

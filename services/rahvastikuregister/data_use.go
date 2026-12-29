package rahvastikuregister

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	defaultDataUseLimit = 200
	maxDataUseLimit     = 1000
	dataUseTimeLayout   = "2006-01-02T15:04:05"
	dataUseZonedLayout  = "2006-01-02T15:04:05Z07:00"
)

var errUnreadableDataUse = tara.Errf(tara.CodeUpstream, "unreadable data use")

type dataUseArgs struct {
	Limit *int `json:"limit"`
}

type dataUseItem struct {
	Time     string `json:"time"`
	Receiver string `json:"receiver"`
	Action   string `json:"action"`
	when     time.Time
}

type dataUseResult struct {
	Items []dataUseItem `json:"items"`
	Total int           `json:"total"`
}

// handleDataUse lists who looked at the person's data in the register,
// newest first and cut to the limit.
func (s *Service) handleDataUse(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in dataUseArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	limit := defaultDataUseLimit
	if in.Limit != nil {
		if *in.Limit < 1 || *in.Limit > maxDataUseLimit {
			return nil, tara.Errf(tara.CodeBadRequest, "limit must be between 1 and %d", maxDataUseLimit)
		}
		limit = *in.Limit
	}
	if _, err := s.usableAccount(ctx, op.Client); err != nil {
		return nil, err
	}
	resp, err := doJSON(ctx, op.Client, "data_use", nil, nil)
	if err != nil {
		return nil, err
	}
	if err := readStatus(resp.Status); err != nil {
		return nil, err
	}
	rows, err := parseDataUse(resp.Body)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return rows[i].when.After(rows[j].when)
	})
	total := len(rows)
	if len(rows) > limit {
		rows = rows[:limit]
	}
	res := dataUseResult{Items: rows, Total: total}
	if err := service.CheckSize(res); err != nil {
		return nil, err
	}
	return res, nil
}

func parseDataUse(body []byte) ([]dataUseItem, error) {
	u := errUnreadableDataUse
	src, err := parseRawObject(body, u)
	if err != nil {
		return nil, u
	}
	list, present, err := arrayMember(src, "usageList", u)
	if err != nil || !present {
		return nil, u
	}
	rows := make([]dataUseItem, 0, len(list))
	for _, element := range list {
		itemSrc, err := parseRawObject(element, u)
		if err != nil {
			return nil, u
		}
		whenText, err := requiredString(itemSrc, "logTime", u)
		if err != nil || whenText == "" {
			return nil, u
		}
		when, ok := parseDataUseTime(whenText)
		if !ok {
			return nil, u
		}
		action, err := requiredString(itemSrc, "action", u)
		if err != nil {
			return nil, u
		}
		receiver, err := optionalString(itemSrc, "receiver", u)
		if err != nil {
			return nil, u
		}
		rows = append(rows, dataUseItem{Time: whenText, Receiver: receiver, Action: action, when: when})
	}
	return rows, nil
}

func parseDataUseTime(value string) (time.Time, bool) {
	for _, layout := range []string{dataUseTimeLayout, dataUseZonedLayout} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

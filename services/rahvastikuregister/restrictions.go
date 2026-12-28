package rahvastikuregister

import (
	"context"
	"encoding/json"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

var errUnreadableRestrictions = tara.Errf(tara.CodeUpstream, "unreadable restrictions")

// handleRestrictions reads the advertising and research data-use bans for the
// person and the children in the list.
func (s *Service) handleRestrictions(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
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
	resp, err := doJSON(ctx, op.Client, "restrictions", nil, nil)
	if err != nil {
		return nil, err
	}
	if err := readStatus(resp.Status); err != nil {
		return nil, err
	}
	out, err := projectRestrictions(resp.Body)
	if err != nil {
		return nil, err
	}
	if err := service.CheckSize(out); err != nil {
		return nil, err
	}
	return out, nil
}

func projectRestrictions(body []byte) (map[string]any, error) {
	u := errUnreadableRestrictions
	src, err := parseRawObject(body, u)
	if err != nil {
		return nil, u
	}
	advert, err := projectRestrictionBranch(src, "advertPersonRestrictions", "ADVERT", u)
	if err != nil {
		return nil, err
	}
	research, err := projectRestrictionBranch(src, "researchPersonRestrictions", "RESEARCH", u)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"advert_person_restrictions":   advert,
		"research_person_restrictions": research,
	}, nil
}

func projectRestrictionBranch(src map[string]json.RawMessage, key, expectedType string, unreadable error) (map[string]any, error) {
	raw, ok := src[key]
	if !ok || isJSONNullRaw(raw) {
		return nil, unreadable
	}
	branchSrc, err := parseRawObject(raw, unreadable)
	if err != nil {
		return nil, unreadable
	}
	typ, err := requiredString(branchSrc, "type", unreadable)
	if err != nil || typ != expectedType {
		return nil, unreadable
	}
	list, present, err := arrayMember(branchSrc, "restrictions", unreadable)
	if err != nil || !present {
		return nil, unreadable
	}
	items := make([]any, 0, len(list))
	for _, element := range list {
		itemSrc, err := parseRawObject(element, unreadable)
		if err != nil {
			return nil, unreadable
		}
		item := make(map[string]any)
		if err := putRequiredString(item, itemSrc, "code", "code", unreadable); err != nil {
			return nil, err
		}
		if err := putRequiredString(item, itemSrc, "firstName", "first_name", unreadable); err != nil {
			return nil, err
		}
		if err := putRequiredString(item, itemSrc, "lastName", "last_name", unreadable); err != nil {
			return nil, err
		}
		copyUnknownValue(item, itemSrc, "startDate", "start_date")
		copyUnknownValue(item, itemSrc, "endDate", "end_date")
		if err := putRequiredBool(item, itemSrc, "unlimited", "unlimited", unreadable); err != nil {
			return nil, err
		}
		if err := putRequiredBool(item, itemSrc, "valid", "valid", unreadable); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return map[string]any{"type": typ, "restrictions": items}, nil
}

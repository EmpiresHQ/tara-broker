package rahvastikuregister

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	defaultNoticesPageSize = 20
	maxNoticesPageSize     = 100
	unreadNoticesFilter    = "OnNagemata()"
)

var errUnreadableNotices = tara.Errf(tara.CodeUpstream, "unreadable notices")

type noticesArgs struct {
	Page       *int  `json:"page"`
	PageSize   *int  `json:"page_size"`
	OnlyUnread *bool `json:"only_unread"`
}

// handleNotices lists paged notices. It only sends the one GET read and never
// marks a notice as read.
func (s *Service) handleNotices(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in noticesArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	page := 1
	if in.Page != nil {
		if *in.Page < 1 {
			return nil, tara.Errf(tara.CodeBadRequest, "page must be at least 1")
		}
		page = *in.Page
	}
	pageSize := defaultNoticesPageSize
	if in.PageSize != nil {
		if *in.PageSize < 1 || *in.PageSize > maxNoticesPageSize {
			return nil, tara.Errf(tara.CodeBadRequest, "page_size must be between 1 and %d", maxNoticesPageSize)
		}
		pageSize = *in.PageSize
	}
	onlyUnread := false
	if in.OnlyUnread != nil {
		onlyUnread = *in.OnlyUnread
	}
	if _, err := s.usableAccount(ctx, op.Client); err != nil {
		return nil, err
	}
	query := map[string][]string{
		"page":     {strconv.Itoa(page)},
		"pageSize": {strconv.Itoa(pageSize)},
	}
	// The portal answers 500 to an empty filter, so it is sent only when set.
	if onlyUnread {
		query["filter"] = []string{unreadNoticesFilter}
	}
	resp, err := doJSONQuery(ctx, op.Client, "notices", nil, query, nil)
	if err != nil {
		return nil, err
	}
	if err := readStatus(resp.Status); err != nil {
		return nil, err
	}
	out, err := projectNotices(resp.Body, page, pageSize)
	if err != nil {
		return nil, err
	}
	if err := service.CheckSize(out); err != nil {
		return nil, err
	}
	return out, nil
}

func projectNotices(body []byte, page, pageSize int) (map[string]any, error) {
	u := errUnreadableNotices
	src, err := parseRawObject(body, u)
	if err != nil {
		return nil, u
	}
	totalBox := make(map[string]any)
	if err := copyInt(totalBox, src, "total", "total", u); err != nil {
		return nil, u
	}
	totalValue, present := totalBox["total"]
	if !present {
		return nil, u
	}
	total := int(totalValue.(int64))
	if total < 0 {
		return nil, u
	}
	list, present, err := arrayMember(src, "teavitamised", u)
	if err != nil || !present {
		return nil, u
	}
	items := make([]any, 0, len(list))
	for _, element := range list {
		itemSrc, err := parseRawObject(element, u)
		if err != nil {
			return nil, u
		}
		item := make(map[string]any)
		if err := putRequiredScalar(item, itemSrc, "id", "id", u); err != nil {
			return nil, err
		}
		if err := putRequiredScalar(item, itemSrc, "kuupaev", "date", u); err != nil {
			return nil, err
		}
		if err := copyScalar(item, itemSrc, "nagemiseKuupaev", "read_date", u); err != nil {
			return nil, err
		}
		if err := putRequiredString(item, itemSrc, "pealkiri", "title", u); err != nil {
			return nil, err
		}
		if err := putRequiredString(item, itemSrc, "sisu", "text", u); err != nil {
			return nil, err
		}
		if err := putRequiredScalar(item, itemSrc, "teavitusId", "notice_id", u); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	hasNext := total > 0 && page <= (total-1)/pageSize
	return map[string]any{
		"items":     items,
		"total":     total,
		"page":      page,
		"page_size": pageSize,
		"has_next":  hasNext,
	}, nil
}

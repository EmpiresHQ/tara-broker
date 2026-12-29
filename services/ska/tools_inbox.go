package ska

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	defaultInboxLimit = 10
	maxInboxPages     = 24
	inboxPageSize     = 25
)

const (
	inboxInputSchema = `{
		"type": "object",
		"properties": {
			"limit": {
				"type": "integer",
				"minimum": 1,
				"maximum": 25,
				"description": "Inquiries per page, 1 to 25; the default is 10."
			},
			"offset": {
				"type": "integer",
				"minimum": 0,
				"description": "How many inquiries to skip; 0 starts at the first."
			}
		},
		"additionalProperties": false
	}`
	inboxOutputSchema = `{
		"type": "object",
		"properties": {
			"items": {"type": "array", "items": {"type": "object"}},
			"total": {"type": "integer"},
			"offset": {"type": "integer"},
			"complete": {"type": "boolean"},
			"next_offset": {"type": "integer"},
			"unread_count": {"type": "integer"},
			"documents": {
				"type": "object",
				"properties": {
					"incoming_total": {"type": "integer"},
					"other_total": {"type": "integer"}
				}
			}
		}
	}`
	inboxDescription = "Lists Sotsiaalkindlustusamet client inquiries with id, subject, received_at and " +
		"read, plus unread_count and only the total counts of incoming and other documents. Inquiry text " +
		"and document bodies are not opened because the portal may count reading them as received. " +
		"Document titles are not supported yet because no document has been seen."
)

type inboxArgs struct {
	Limit  *int `json:"limit"`
	Offset *int `json:"offset"`
}

func (s *Service) handleInbox(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in inboxArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	limit := defaultInboxLimit
	if in.Limit != nil {
		limit = *in.Limit
	}
	offset := 0
	if in.Offset != nil {
		offset = *in.Offset
	}
	if limit < 1 || limit > maxPaymentLimit {
		return nil, errInvalidArguments
	}
	if offset < 0 {
		return nil, errOffsetOutOfRange
	}

	items, unread, err := fetchInquiries(ctx, op.Client)
	if err != nil {
		return nil, err
	}
	incomingTotal, err := fetchDocumentTotal(ctx, op.Client, "documents_incoming")
	if err != nil {
		return nil, err
	}
	otherTotal, err := fetchDocumentTotal(ctx, op.Client, "documents_other")
	if err != nil {
		return nil, err
	}

	base := map[string]any{
		"unread_count": unread,
		"documents": map[string]any{
			"incoming_total": incomingTotal,
			"other_total":    otherTotal,
		},
	}
	baseJSON, err := json.Marshal(base)
	if err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "result does not marshal")
	}
	maxBytes := listLimit - len(baseJSON) - 16
	itemValues := make([]any, len(items))
	for i, item := range items {
		itemValues[i] = item
	}
	envelope, err := fitListEnvelope(itemValues, offset, limit, maxBytes)
	if err != nil {
		return nil, err
	}
	for key, value := range base {
		envelope[key] = value
	}
	if err := service.CheckSize(envelope); err != nil {
		return nil, err
	}
	return envelope, nil
}

func fetchInquiries(ctx context.Context, c tara.Client) ([]map[string]any, int, error) {
	items := make([]map[string]any, 0)
	unread := -1
	total := -1
	for page := 0; page < maxInboxPages; page++ {
		q := url.Values{
			"page": []string{strconv.Itoa(page)},
			"size": []string{strconv.Itoa(inboxPageSize)},
		}
		var doc map[string]json.RawMessage
		if err := fetchJSON(ctx, c, "inbox", nil, q, &doc); err != nil {
			return nil, 0, err
		}
		if doc == nil {
			return nil, 0, errUnreadableAnswer
		}
		rawUnread, ok := doc["unreadCount"]
		if !ok {
			return nil, 0, errUnreadableAnswer
		}
		count, err := decodeCount(rawUnread)
		if err != nil {
			return nil, 0, err
		}
		if unread < 0 {
			unread = count
		} else if unread != count {
			return nil, 0, errUnreadableAnswer
		}
		rawItems, ok := doc["items"]
		if !ok {
			return nil, 0, errUnreadableAnswer
		}
		list, err := decodeJSONArray(rawItems)
		if err != nil {
			return nil, 0, errUnreadableAnswer
		}
		for _, element := range list {
			item, err := projectInquiry(element)
			if err != nil {
				return nil, 0, err
			}
			items = append(items, item)
		}
		if rawTotal, ok := doc["totalElements"]; ok && !isJSONNull(rawTotal) {
			n, err := decodeCount(rawTotal)
			if err != nil {
				return nil, 0, err
			}
			if total >= 0 && total != n {
				return nil, 0, errUnreadableAnswer
			}
			total = n
		}
		if total >= 0 {
			if len(items) > total {
				return nil, 0, errUnreadableAnswer
			}
			if len(items) == total {
				break
			}
			if len(list) == 0 {
				return nil, 0, errUnreadableAnswer
			}
		} else if len(list) < inboxPageSize {
			total = len(items)
			break
		}
	}
	if total < 0 || len(items) != total {
		return nil, 0, errDataItemTooLarge
	}
	return items, unread, nil
}

func projectInquiry(raw json.RawMessage) (map[string]any, error) {
	obj, err := decodeJSONObject(raw)
	if err != nil {
		return nil, err
	}
	out := make(map[string]any)
	err = copyLeafFields(out, obj,
		leafField{from: "id", to: "id", kind: leafFilteredID},
		leafField{from: "subject", to: "subject", kind: leafFilteredString},
		leafField{from: "receivedAt", to: "received_at", kind: leafInboxTime},
		leafField{from: "read", to: "read", kind: leafBool},
	)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func fetchDocumentTotal(ctx context.Context, c tara.Client, endpoint string) (int, error) {
	q := url.Values{"page": []string{"0"}, "size": []string{"1"}}
	var doc map[string]json.RawMessage
	if err := fetchJSON(ctx, c, endpoint, nil, q, &doc); err != nil {
		return 0, err
	}
	if doc == nil {
		return 0, errUnreadableAnswer
	}
	rawContent, ok := doc["content"]
	if !ok {
		return 0, errUnreadableAnswer
	}
	if _, err := decodeJSONArray(rawContent); err != nil {
		return 0, errUnreadableAnswer
	}
	rawTotal, ok := doc["totalElements"]
	if !ok {
		return 0, errUnreadableAnswer
	}
	return decodeCount(rawTotal)
}

func (s *Service) inboxTool() service.Tool {
	return service.Tool{
		Name:         "inbox",
		Description:  inboxDescription,
		InputSchema:  json.RawMessage(inboxInputSchema),
		OutputSchema: json.RawMessage(inboxOutputSchema),
		Handler:      s.handleInbox,
	}
}

package perearst24

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	conversationsSchema = `{
		"type": "object",
		"properties": {
			"page": {
				"type": "integer",
				"minimum": 0,
				"description": "Page number to read, starting at 0; the default is 0."
			},
			"size": {
				"type": "integer",
				"minimum": 1,
				"maximum": 100,
				"description": "Conversations per page, 1 to 100; the default is 20."
			}
		},
		"additionalProperties": false
	}`
	conversationsOutputSchema = `{
		"type": "object",
		"properties": {
			"items": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"id": {"type": "string"},
						"clinicId": {"type": "string"},
						"clinicName": {"type": "string"},
						"status": {"type": "string"},
						"type": {"type": "string"},
						"flow": {"type": "string"},
						"createdAt": {"type": "string"},
						"waitingFor": {"type": ["string", "null"]},
						"waits_for_patient": {"type": "boolean"}
					},
					"required": [
						"id", "clinicId", "clinicName", "status", "type",
						"flow", "createdAt", "waitingFor", "waits_for_patient"
					]
				}
			},
			"total": {"type": "integer"},
			"page": {"type": "integer"},
			"size": {"type": "integer"},
			"complete": {"type": "boolean"},
			"next_page": {"type": "integer"}
		},
		"required": ["items", "total", "page", "size", "complete"]
	}`
	conversationsDescription = "Lists the logged-in patient's conversations with the family doctor " +
		"or nurse, newest first. A page with more records reports next_page; " +
		"null waitingFor means no answer is awaited from the patient."
	conversationSchema = `{
		"type": "object",
		"properties": {
			"conversation_id": {
				"type": "string",
				"description": "Conversation id from the conversations list."
			},
			"limit": {
				"type": "integer",
				"minimum": 1,
				"maximum": 25,
				"description": "Messages per page, 1 to 25; the default is 10."
			},
			"offset": {
				"type": "integer",
				"minimum": 0,
				"description": "How many messages to skip; 0 starts at the first."
			}
		},
		"required": ["conversation_id"],
		"additionalProperties": false
	}`
	conversationOutputSchema = `{
		"type": "object",
		"properties": {
			"id": {"type": "string"},
			"clinicId": {"type": "string"},
			"clinicName": {"type": "string"},
			"status": {"type": "string"},
			"type": {"type": "string"},
			"flow": {"type": "string"},
			"createdAt": {"type": "string"},
			"waitingFor": {"type": ["string", "null"]},
			"waits_for_patient": {"type": "boolean"},
			"actionable_action_id": {"type": "string"},
			"items": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"type": {"type": "string"},
						"text": {"type": "string"},
						"sender": {"type": "string"},
						"createdAt": {"type": "string"},
						"files": {
							"type": "array",
							"items": {
								"type": "object",
								"properties": {
									"id": {"type": "string"},
									"name": {"type": "string"},
									"mimeType": {"type": "string"},
									"pending": {"type": "boolean"},
									"scanResult": {"type": ["string", "null"]}
								},
								"required": ["id", "name", "mimeType", "pending", "scanResult"]
							}
						}
					},
					"required": ["type", "text", "sender", "createdAt", "files"]
				}
			},
			"total": {"type": "integer"},
			"offset": {"type": "integer"},
			"complete": {"type": "boolean"},
			"next_offset": {"type": "integer"}
		},
		"required": [
			"id", "clinicId", "clinicName", "status", "type", "flow",
			"createdAt", "waitingFor", "waits_for_patient", "items",
			"total", "offset", "complete"
		]
	}`
	conversationDescription = "Reads one conversation and its messages in portal order, with whole-message pages. " +
		"The actionable_action_id is present only when a verified clinic inquiry awaits the patient."
)

const conversationResultBudget = tara.ResultLimit - 2048

// conversationsArgs are the closed arguments of the conversations tool.
type conversationsArgs struct {
	Page *int `json:"page"`
	Size *int `json:"size"`
}

// conversationItem is the public projection of one listed e-contact. Actions
// and display names remain private.
type conversationItem struct {
	ID              string  `json:"id"`
	ClinicID        string  `json:"clinicId"`
	ClinicName      string  `json:"clinicName"`
	Status          string  `json:"status"`
	Type            string  `json:"type"`
	Flow            string  `json:"flow"`
	CreatedAt       string  `json:"createdAt"`
	WaitingFor      *string `json:"waitingFor"`
	WaitsForPatient bool    `json:"waits_for_patient"`
}

// conversationsResult is the page envelope. The portal returns no total, so
// total is omitted; complete and next_page express continuation instead.
type conversationsResult struct {
	Items    []conversationItem `json:"items"`
	Total    int                `json:"total"`
	Page     int                `json:"page"`
	Size     int                `json:"size"`
	Complete bool               `json:"complete"`
	NextPage *int               `json:"next_page,omitempty"`
}

// Tools returns the tools this plugin offers an agent, in a fixed order.
func (s *Service) Tools() []service.Tool {
	return []service.Tool{
		s.conversationsTool(), s.conversationTool(), s.clinicsTool(),
		s.sendMessageTool(), s.answerQuestionTool(), s.newConversationTool(),
	}
}

// answerQuestionTool completes one current clinic inquiry.
func (s *Service) answerQuestionTool() service.Tool {
	return service.Tool{
		Name:         "answer_question",
		Description:  answerQuestionDescription,
		InputSchema:  json.RawMessage(answerQuestionSchema),
		OutputSchema: json.RawMessage(answerQuestionOutputSchema),
		Write:        true,
		Handler:      s.handleAnswerQuestion,
	}
}

// conversationTool reads one verified conversation's whole messages.
func (s *Service) conversationTool() service.Tool {
	return service.Tool{
		Name:         "conversation",
		Description:  conversationDescription,
		InputSchema:  json.RawMessage(conversationSchema),
		OutputSchema: json.RawMessage(conversationOutputSchema),
		Handler:      s.handleConversation,
	}
}

// conversationsTool lists the owner's patient conversations.
func (s *Service) conversationsTool() service.Tool {
	return service.Tool{
		Name:         "conversations",
		Description:  conversationsDescription,
		InputSchema:  json.RawMessage(conversationsSchema),
		OutputSchema: json.RawMessage(conversationsOutputSchema),
		Handler:      s.handleConversations,
	}
}

// handleConversations lists one page of the owner's patient conversations.
// The whole list is scanned in bounded pages, sorted newest first, and only
// then paginated locally. Inputs are validated before any request.
func (s *Service) handleConversations(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in conversationsArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	page := 0
	if in.Page != nil {
		page = *in.Page
	}
	size := defaultContactPageSize
	if in.Size != nil {
		size = *in.Size
	}
	maxInt := int(^uint(0) >> 1)
	if page < 0 || size < 1 || size > maxContactPageSize {
		return nil, errInvalidToolArguments
	}
	if page == maxInt || page > maxInt/size {
		return nil, errOffsetOutOfRange
	}
	contacts, err := s.fetchAllContacts(ctx, op, size)
	if err != nil {
		return nil, err
	}
	items := make([]conversationItem, 0, len(contacts))
	for _, ct := range contacts {
		var waiting *string
		if ct.WaitingFor != nil {
			value := *ct.WaitingFor
			waiting = &value
		}
		items = append(items, conversationItem{
			ID:              strconv.FormatInt(ct.ID, 10),
			ClinicID:        strconv.FormatInt(ct.ClinicID, 10),
			ClinicName:      ct.ClinicName,
			Status:          ct.Status,
			Type:            ct.Type,
			Flow:            ct.Flow,
			CreatedAt:       ct.CreatedAt,
			WaitingFor:      waiting,
			WaitsForPatient: waiting != nil && *waiting == "PATIENT",
		})
	}
	result, err := buildConversationPage(items, page, size)
	if err != nil {
		return nil, err
	}
	if err := service.CheckSize(result); err != nil {
		return nil, err
	}
	return result, nil
}

// buildConversationPage selects the requested local page from the sorted
// whole list. Pages are partitioned greedily by max size and the result budget
// so a page that only partially fits still has a usable next_page built from
// the same deterministic boundaries.
func buildConversationPage(items []conversationItem, page, size int) (conversationsResult, error) {
	total := len(items)
	maxInt := int(^uint(0) >> 1)
	if page == maxInt || size < 1 || page > maxInt/size {
		return conversationsResult{}, errOffsetOutOfRange
	}
	start := 0
	current := 0
	for {
		if current == page {
			return fitConversationPage(items, start, total, page, size)
		}
		if start >= total {
			return conversationsResult{
				Items:    []conversationItem{},
				Total:    total,
				Page:     page,
				Size:     size,
				Complete: true,
			}, nil
		}
		fitted, err := fitConversationPage(items, start, total, current, size)
		if err != nil {
			return conversationsResult{}, err
		}
		if len(fitted.Items) == 0 {
			return conversationsResult{}, errConversationItemTooLarge
		}
		start += len(fitted.Items)
		current++
	}
}

// fitConversationPage returns the largest whole-record prefix from start that
// fits both size and the result budget. A page with remaining records after
// it carries next_page; continuation is therefore never unrepresentable.
func fitConversationPage(items []conversationItem, start, total, page, size int) (conversationsResult, error) {
	remaining := total - start
	if remaining <= 0 {
		return conversationsResult{
			Items:    []conversationItem{},
			Total:    total,
			Page:     page,
			Size:     size,
			Complete: true,
		}, nil
	}
	maxItems := size
	if remaining < maxItems {
		maxItems = remaining
	}
	maxInt := int(^uint(0) >> 1)
	for length := maxItems; length >= 1; length-- {
		hasNext := start+length < total
		if hasNext && page == maxInt {
			return conversationsResult{}, errOffsetOutOfRange
		}
		portion := append([]conversationItem(nil), items[start:start+length]...)
		candidate := conversationsResult{
			Items:    portion,
			Total:    total,
			Page:     page,
			Size:     size,
			Complete: !hasNext,
		}
		if hasNext {
			next := page + 1
			candidate.NextPage = &next
		}
		encoded, err := json.Marshal(candidate)
		if err != nil {
			return conversationsResult{}, tara.Errf(tara.CodeUpstream, "result does not marshal")
		}
		if len(encoded) <= conversationResultBudget {
			return candidate, nil
		}
	}
	return conversationsResult{}, errConversationItemTooLarge
}

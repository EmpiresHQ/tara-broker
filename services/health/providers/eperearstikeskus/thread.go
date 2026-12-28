package eperearstikeskus

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	defaultThreadLimit = 10
	maxThreadLimit     = 25

	conversationDescription = "Reads one visible conversation thread from the active patient platform only, " +
		"in chronological order. Reading never marks messages as read. threadComplete is false because the " +
		"portal gives no evidence that the visible messages are the whole thread; attachments are reported " +
		"only as existing."
)

const conversationSchema = `{
	"type": "object",
	"properties": {
		"thread_id": {
			"type": "string",
			"description": "The thread root id from the conversations list, a positive decimal string."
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
			"description": "How many chronological messages to skip; 0 starts at the oldest."
		}
	},
	"required": ["thread_id"],
	"additionalProperties": false
}`

const conversationOutputSchema = `{
	"type": "object",
	"properties": {
		"threadId": {"type": "string"},
		"latestId": {"type": "string"},
		"items": {
			"type": "array",
			"items": {
				"type": "object",
				"properties": {
					"id": {"type": "string"},
					"sender": {"type": "string"},
					"insertTime": {"type": "string"},
					"sendTime": {"type": "string"},
					"subject": {"type": "string"},
					"text": {"type": "string"},
					"attachmentsExist": {"type": "boolean"},
					"status": {"type": "string"}
				},
				"required": [
					"id", "sender", "insertTime", "sendTime",
					"subject", "text", "attachmentsExist", "status"
				]
			}
		},
		"total": {"type": "integer"},
		"offset": {"type": "integer"},
		"complete": {"type": "boolean"},
		"threadComplete": {"type": "boolean"},
		"next_offset": {"type": "integer"},
		"platformOnly": {"type": "boolean"}
	},
	"required": [
		"threadId", "latestId", "items", "total", "offset",
		"complete", "threadComplete", "platformOnly"
	]
}`

type conversationArgs struct {
	ThreadID string `json:"thread_id"`
	Limit    *int   `json:"limit"`
	Offset   *int   `json:"offset"`
}

type threadMessage struct {
	ID               string `json:"id"`
	Sender           string `json:"sender"`
	InsertTime       string `json:"insertTime"`
	SendTime         string `json:"sendTime"`
	Subject          string `json:"subject"`
	Text             string `json:"text"`
	AttachmentsExist bool   `json:"attachmentsExist"`
	Status           string `json:"status"`
}

type conversationThreadResult struct {
	ThreadID       string          `json:"threadId"`
	LatestID       string          `json:"latestId"`
	Items          []threadMessage `json:"items"`
	Total          int             `json:"total"`
	Offset         int             `json:"offset"`
	Complete       bool            `json:"complete"`
	ThreadComplete bool            `json:"threadComplete"`
	NextOffset     *int            `json:"next_offset,omitempty"`
	PlatformOnly   bool            `json:"platformOnly"`
}

var errConversationNotFound = tara.Errf(tara.CodeResourceDenied, "conversation not found")

func (s *Service) conversationTool() service.Tool {
	return service.Tool{
		Name:         "conversation",
		Description:  conversationDescription,
		InputSchema:  json.RawMessage(conversationSchema),
		OutputSchema: json.RawMessage(conversationOutputSchema),
		Handler:      s.handleConversation,
	}
}

func (s *Service) handleConversation(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in conversationArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if !positiveDecimal(in.ThreadID) {
		return nil, errInvalidConversationArgs
	}
	threadID, err := strconv.ParseInt(in.ThreadID, 10, 64)
	if err != nil || threadID <= 0 {
		return nil, errInvalidConversationArgs
	}
	limit := defaultThreadLimit
	if in.Limit != nil {
		limit = *in.Limit
	}
	offset := 0
	if in.Offset != nil {
		offset = *in.Offset
	}
	if limit < 1 || limit > maxThreadLimit || offset < 0 {
		return nil, errInvalidConversationArgs
	}
	sc, err := s.verifiedToolContext(ctx, op)
	if err != nil {
		return nil, err
	}
	tables, err := fetchCodeTables(ctx, op.Client)
	if err != nil {
		return nil, err
	}
	inbound, err := fetchListStream(ctx, op.Client, tables, fetchInbound, sc.personID, listFetchPageSize, maxListScanPages)
	if err != nil {
		return nil, err
	}
	outbound, err := fetchListStream(ctx, op.Client, tables, fetchOutbound, sc.personID, listFetchPageSize, maxListScanPages)
	if err != nil {
		return nil, err
	}
	messages, err := mergeListMessages(inbound, outbound)
	if err != nil {
		return nil, err
	}
	members, err := collectThreadMembers(messages, threadID)
	if err != nil {
		return nil, err
	}
	detail, err := readThreadDetail(ctx, op.Client, tables, members[len(members)-1])
	if err != nil {
		return nil, err
	}
	members[len(members)-1] = detail
	result, err := buildConversationThread(threadID, members, tables, offset, limit)
	if err != nil {
		return nil, err
	}
	if err := service.CheckSize(result); err != nil {
		return nil, err
	}
	return result, nil
}

// collectThreadMembers keeps only the visible messages of one root thread,
// requires the root row and a single threadTop on the newest visible message,
// and returns the members in chronological order with an id tie-break.
func collectThreadMembers(messages []portalMessage, threadID int64) ([]portalMessage, error) {
	if err := validateMasterLinks(messages); err != nil {
		return nil, err
	}
	var members []portalMessage
	for _, message := range messages {
		if message.rootID() == threadID {
			members = append(members, message)
		}
	}
	if len(members) == 0 {
		return nil, errConversationNotFound
	}
	rootFound := false
	for _, message := range members {
		if message.id == threadID {
			if message.hasMaster {
				return nil, errUnreadableAnswer
			}
			rootFound = true
			continue
		}
		if !message.hasMaster || message.masterID != threadID {
			return nil, errUnreadableAnswer
		}
	}
	if !rootFound {
		return nil, errUnreadableAnswer
	}
	sort.Slice(members, func(i, j int) bool {
		if !members[i].insertTime.Equal(members[j].insertTime) {
			return members[i].insertTime.Before(members[j].insertTime)
		}
		return members[i].id < members[j].id
	})
	latest := members[len(members)-1]
	topCount := 0
	var topID int64
	for _, message := range members {
		if message.threadTop {
			topCount++
			topID = message.id
		}
	}
	if topCount != 1 || topID != latest.id {
		return nil, errUnreadableAnswer
	}
	return members, nil
}

// readThreadDetail fetches one proved member by Message.id and requires the
// returned row to repeat the already visible and scoped record unchanged.
func readThreadDetail(ctx context.Context, c tara.Client, tables codeTables, expected portalMessage) (portalMessage, error) {
	body, err := buildFetchBody(tables, fetchRequestSpec{
		Kind:     fetchDetail,
		DetailID: expected.id,
		Limit:    1,
		Offset:   0,
	})
	if err != nil {
		return portalMessage{}, err
	}
	answer, err := doFetch(ctx, c, body)
	if err != nil {
		return portalMessage{}, err
	}
	if _, err := validateListPage(answer, 1, 0, nil); err != nil {
		return portalMessage{}, err
	}
	if answer.Pagination.TotalCount != nil && *answer.Pagination.TotalCount != 1 {
		return portalMessage{}, errUnreadableAnswer
	}
	if len(answer.Items) != 1 {
		return portalMessage{}, errUnreadableAnswer
	}
	detail, err := parseListMessage(answer.Items[0], tables)
	if err != nil {
		return portalMessage{}, err
	}
	if !samePortalMessage(detail, expected) {
		return portalMessage{}, errUnreadableAnswer
	}
	return detail, nil
}

func samePortalMessage(a, b portalMessage) bool {
	return a.id == b.id &&
		a.subject == b.subject &&
		a.content == b.content &&
		a.insertTime.Equal(b.insertTime) &&
		a.insertTimeRaw == b.insertTimeRaw &&
		a.sendTime.Equal(b.sendTime) &&
		a.sendTimeRaw == b.sendTimeRaw &&
		a.directionID == b.directionID &&
		a.statusID == b.statusID &&
		a.status == b.status &&
		a.sentByID == b.sentByID &&
		a.sentToID == b.sentToID &&
		a.hasMaster == b.hasMaster &&
		a.masterID == b.masterID &&
		a.masterSubject == b.masterSubject &&
		a.masterCanonical == b.masterCanonical &&
		a.threadTop == b.threadTop &&
		a.closed == b.closed &&
		a.archived == b.archived &&
		a.attachmentsExist == b.attachmentsExist &&
		a.typeCodeID == b.typeCodeID &&
		a.typeCodeWord == b.typeCodeWord &&
		a.registerID == b.registerID &&
		a.crossCommunication == b.crossCommunication &&
		a.hasOrderedService == b.hasOrderedService &&
		a.orderedServiceID == b.orderedServiceID &&
		a.hasPrescriptionStatus == b.hasPrescriptionStatus &&
		a.prescriptionStatusID == b.prescriptionStatusID &&
		a.hasRequiredTest == b.hasRequiredTest &&
		a.requiredTestID == b.requiredTestID &&
		a.sentByPersonCanonical == b.sentByPersonCanonical &&
		a.sentToPersonCanonical == b.sentToPersonCanonical &&
		a.insertedByCanonical == b.insertedByCanonical &&
		a.attachmentsCanonical == b.attachmentsCanonical
}

func buildConversationThread(threadID int64, members []portalMessage, tables codeTables, offset, limit int) (conversationThreadResult, error) {
	inboundDirection, err := tables.lookup("MESSAGE_DIRECTION", "HCP_PATIENT")
	if err != nil {
		return conversationThreadResult{}, err
	}
	outboundDirection, err := tables.lookup("MESSAGE_DIRECTION", "PATIENT_HCP")
	if err != nil {
		return conversationThreadResult{}, err
	}
	total := len(members)
	if offset < 0 || offset > total {
		return conversationThreadResult{}, errConversationOffset
	}
	messages := make([]threadMessage, total)
	for i, message := range members {
		sender := ""
		switch message.directionID {
		case inboundDirection:
			sender = "hcp"
		case outboundDirection:
			sender = "patient"
		default:
			return conversationThreadResult{}, errUnreadableAnswer
		}
		messages[i] = threadMessage{
			ID:               strconv.FormatInt(message.id, 10),
			Sender:           sender,
			InsertTime:       message.insertTimeRaw,
			SendTime:         message.sendTimeRaw,
			Subject:          message.subject,
			Text:             message.content,
			AttachmentsExist: message.attachmentsExist,
			Status:           message.status,
		}
	}
	threadValue := strconv.FormatInt(threadID, 10)
	latestID := strconv.FormatInt(members[total-1].id, 10)
	if offset == total {
		return conversationThreadResult{
			ThreadID:       threadValue,
			LatestID:       latestID,
			Items:          []threadMessage{},
			Total:          total,
			Offset:         offset,
			Complete:       true,
			ThreadComplete: false,
			PlatformOnly:   true,
		}, nil
	}
	maxItems := total - offset
	if limit < maxItems {
		maxItems = limit
	}
	for length := maxItems; length >= 1; length-- {
		next := offset + length
		complete := next == total
		var nextOffset *int
		if !complete {
			value := next
			nextOffset = &value
		}
		portion := append([]threadMessage(nil), messages[offset:offset+length]...)
		candidate := conversationThreadResult{
			ThreadID:       threadValue,
			LatestID:       latestID,
			Items:          portion,
			Total:          total,
			Offset:         offset,
			Complete:       complete,
			ThreadComplete: false,
			NextOffset:     nextOffset,
			PlatformOnly:   true,
		}
		encoded, err := json.Marshal(candidate)
		if err != nil {
			return conversationThreadResult{}, tara.Errf(tara.CodeUpstream, "result does not marshal")
		}
		if len(encoded) <= conversationsResultBudget {
			return candidate, nil
		}
	}
	return conversationThreadResult{}, errConversationItemTooLarge
}

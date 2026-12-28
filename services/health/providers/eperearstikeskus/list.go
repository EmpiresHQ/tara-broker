package eperearstikeskus

import (
	"bytes"
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	defaultConversationsLimit = 10
	maxConversationsLimit     = 25
	listFetchPageSize         = 10
	maxListScanPages          = 32

	conversationsResultBudget = tara.ResultLimit - 2048

	listTimeLayout = "2006-01-02T15:04:05.000-0700"
)

var (
	errInvalidConversationArgs  = tara.Errf(tara.CodeBadRequest, "invalid arguments")
	errConversationOffset       = tara.Errf(tara.CodeBadRequest, "offset out of range")
	errMessageOutsideScope      = errUnreadableAnswer
	errUnknownStatus            = errUnreadableAnswer
	errConversationScanLimit    = tara.Errf(tara.CodeUpstream, "result too large")
	errConversationItemTooLarge = tara.Errf(tara.CodeUpstream, "item too large")
)

const conversationsDescription = "Lists conversations with the family doctor or nurse on the active patient platform " +
	"only, newest first. An empty list means no visible conversations on this platform, not a global history. " +
	"Set inbox=true for only unread inbound conversations waiting with IN_PROGRESS."

const conversationsSchema = `{
	"type": "object",
	"properties": {
		"inbox": {
			"type": "boolean",
			"description": "When true, list only inbox conversations with an inbound, IN_PROGRESS thread top; the default is false."
		},
		"limit": {
			"type": "integer",
			"minimum": 1,
			"maximum": 25,
			"description": "Conversations per page, 1 to 25; the default is 10."
		},
		"offset": {
			"type": "integer",
			"minimum": 0,
			"description": "How many merged conversations to skip; 0 starts at the newest."
		}
	},
	"additionalProperties": false
}`

const conversationsOutputSchema = `{
	"type": "object",
	"properties": {
		"items": {
			"type": "array",
			"items": {
				"type": "object",
				"properties": {
					"threadId": {"type": "string"},
					"latestId": {"type": "string"},
					"subject": {"type": "string"},
					"latestTime": {"type": "string"},
					"status": {"type": "string"},
					"unread": {"type": "boolean"},
					"archived": {"type": "boolean"},
					"closed": {"type": "boolean"}
				},
				"required": [
					"threadId", "latestId", "subject", "latestTime",
					"status", "unread", "archived", "closed"
				]
			}
		},
		"total": {"type": "integer"},
		"offset": {"type": "integer"},
		"complete": {"type": "boolean"},
		"next_offset": {"type": "integer"},
		"platformOnly": {"type": "boolean"}
	},
	"required": ["items", "total", "offset", "complete", "platformOnly"]
}`

type conversationsArgs struct {
	Inbox  *bool `json:"inbox"`
	Limit  *int  `json:"limit"`
	Offset *int  `json:"offset"`
}

// conversationItem is the public projection of one grouped conversation. It
// never carries relation objects, personal codes, message bodies or status
// ids.
type conversationItem struct {
	ThreadID   string `json:"threadId"`
	LatestID   string `json:"latestId"`
	Subject    string `json:"subject"`
	LatestTime string `json:"latestTime"`
	Status     string `json:"status"`
	Unread     bool   `json:"unread"`
	Archived   bool   `json:"archived"`
	Closed     bool   `json:"closed"`
}

// conversationsResult is the contracts section 7 list envelope. PlatformOnly
// records that an empty answer covers the active patient platform only.
type conversationsResult struct {
	Items        []conversationItem `json:"items"`
	Total        int                `json:"total"`
	Offset       int                `json:"offset"`
	Complete     bool               `json:"complete"`
	NextOffset   *int               `json:"next_offset,omitempty"`
	PlatformOnly bool               `json:"platformOnly"`
}

// portalMessage is one strictly validated synthetic message row. Relation
// objects, message bodies and personal data stay out of the projection.
type portalMessage struct {
	id                    int64
	subject               string
	content               string
	insertTime            time.Time
	insertTimeRaw         string
	sendTime              time.Time
	sendTimeRaw           string
	directionID           int64
	statusID              int64
	status                string
	sentByID              int64
	sentToID              int64
	hasMaster             bool
	masterID              int64
	masterSubject         string
	masterCanonical       string
	threadTop             bool
	closed                bool
	archived              bool
	attachmentsExist      bool
	typeCodeID            int64
	typeCodeWord          string
	registerID            int64
	crossCommunication    bool
	hasOrderedService     bool
	orderedServiceID      int64
	hasPrescriptionStatus bool
	prescriptionStatusID  int64
	hasRequiredTest       bool
	requiredTestID        int64
	sentByPersonCanonical string
	sentToPersonCanonical string
	insertedByCanonical   string
	attachmentsCanonical  string
}

type conversationGroup struct {
	rootID      int64
	latest      portalMessage
	hasRoot     bool
	rootSubject string
	topCount    int
	topID       int64
}

func (s *Service) conversationsTool() service.Tool {
	return service.Tool{
		Name:         "conversations",
		Description:  conversationsDescription,
		InputSchema:  json.RawMessage(conversationsSchema),
		OutputSchema: json.RawMessage(conversationsOutputSchema),
		Handler:      s.handleConversations,
	}
}

// handleConversations lists a bounded window of the verified patient's
// conversations. The complete scoped streams are scanned in bounded pages and
// merged before the local offset and limit are applied.
func (s *Service) handleConversations(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in conversationsArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	inbox := false
	if in.Inbox != nil {
		inbox = *in.Inbox
	}
	limit := defaultConversationsLimit
	if in.Limit != nil {
		limit = *in.Limit
	}
	offset := 0
	if in.Offset != nil {
		offset = *in.Offset
	}
	if limit < 1 || limit > maxConversationsLimit || offset < 0 {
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
	var messages []portalMessage
	if inbox {
		messages, err = fetchListStream(ctx, op.Client, tables, fetchInbox, sc.personID, listFetchPageSize, maxListScanPages)
		if err != nil {
			return nil, err
		}
	} else {
		inbound, err := fetchListStream(ctx, op.Client, tables, fetchInbound, sc.personID, listFetchPageSize, maxListScanPages)
		if err != nil {
			return nil, err
		}
		outbound, err := fetchListStream(ctx, op.Client, tables, fetchOutbound, sc.personID, listFetchPageSize, maxListScanPages)
		if err != nil {
			return nil, err
		}
		messages, err = mergeListMessages(inbound, outbound)
		if err != nil {
			return nil, err
		}
	}
	items, err := buildConversationItems(messages, tables)
	if err != nil {
		return nil, err
	}
	result, err := buildConversationsPage(items, offset, limit)
	if err != nil {
		return nil, err
	}
	if err := service.CheckSize(result); err != nil {
		return nil, err
	}
	return result, nil
}

// fetchListStream scans one scoped canonical FETCH stream from offset 0 until
// a short or empty page proves its end. It refuses duplicate ids with
// conflicting rows, a total that conflicts with the first non-null total of
// the stream and an exhausted scan bound.
func fetchListStream(ctx context.Context, c tara.Client, tables codeTables, kind fetchKind, personID int64, pageLimit, maxPages int) ([]portalMessage, error) {
	if pageLimit < 1 || maxPages < 1 {
		return nil, errInvalidConversationArgs
	}
	seen := make(map[int64]portalMessage)
	var out []portalMessage
	var total *int64
	for page := 0; page < maxPages; page++ {
		spec := fetchRequestSpec{
			Kind:     kind,
			PersonID: personID,
			Limit:    pageLimit,
			Offset:   page * pageLimit,
		}
		body, err := buildFetchBody(tables, spec)
		if err != nil {
			return nil, err
		}
		answer, err := doFetch(ctx, c, body)
		if err != nil {
			return nil, err
		}
		if len(answer.Items) > pageLimit {
			return nil, errUnreadableAnswer
		}
		total, err = validateListPage(answer, pageLimit, page*pageLimit, total)
		if err != nil {
			return nil, err
		}
		for _, raw := range answer.Items {
			message, err := parseListMessage(raw, tables)
			if err != nil {
				return nil, err
			}
			if err := validateListMessageScope(message, kind, tables, personID); err != nil {
				return nil, err
			}
			if previous, ok := seen[message.id]; ok {
				if previous != message {
					return nil, errUnreadableAnswer
				}
				continue
			}
			seen[message.id] = message
			out = append(out, message)
		}
		if len(answer.Items) < pageLimit {
			return out, nil
		}
	}
	return nil, errConversationScanLimit
}

// parseListMessage validates every field of one message row recorded by the
// contract and maps its numeric status to the code word. All errors are fixed
// and never repeat portal text.
// validateListPage refuses a page whose echoed offset or effective limit does
// not match the request, any contradictory count or total, and any total that
// conflicts with the remembered one. It returns the first non-null total to
// remember for later pages of the stream. A smaller server-capped limit or
// shifted offset would otherwise hide rows.
func validateListPage(answer fetchAnswer, wantLimit, wantOffset int, remembered *int64) (*int64, error) {
	pagination := answer.Pagination
	if pagination.Limit != int64(wantLimit) || pagination.Offset != int64(wantOffset) {
		return nil, errUnreadableAnswer
	}
	if len(answer.Items) > wantLimit {
		return nil, errUnreadableAnswer
	}
	if pagination.Count != nil && *pagination.Count != int64(len(answer.Items)) {
		return nil, errUnreadableAnswer
	}
	if pagination.TotalCount != nil {
		total := *pagination.TotalCount
		if remembered != nil && total != *remembered {
			return nil, errUnreadableAnswer
		}
		if remembered == nil {
			remembered = &total
		}
	}
	if remembered != nil {
		total := *remembered
		seenEnd := int64(wantOffset + len(answer.Items))
		if total < seenEnd {
			return nil, errUnreadableAnswer
		}
		if len(answer.Items) < wantLimit && total > seenEnd {
			return nil, errUnreadableAnswer
		}
	}
	return remembered, nil
}

func parseListMessage(raw json.RawMessage, tables codeTables) (portalMessage, error) {
	if !isJSONObject(raw) {
		return portalMessage{}, errUnreadableAnswer
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return portalMessage{}, errUnreadableAnswer
	}
	id, err := requiredPositiveIntField(doc, "id")
	if err != nil {
		return portalMessage{}, err
	}
	subject, err := requiredStringField(doc, "subject")
	if err != nil {
		return portalMessage{}, err
	}
	content, err := requiredStringField(doc, "content")
	if err != nil {
		return portalMessage{}, err
	}
	insertRaw, err := requiredStringField(doc, "insertTime")
	if err != nil {
		return portalMessage{}, err
	}
	insertTime, err := time.Parse(listTimeLayout, insertRaw)
	if err != nil {
		return portalMessage{}, errUnreadableAnswer
	}
	sendRaw, err := requiredStringField(doc, "messageSendTime")
	if err != nil {
		return portalMessage{}, err
	}
	sendTime, err := time.Parse(listTimeLayout, sendRaw)
	if err != nil {
		return portalMessage{}, errUnreadableAnswer
	}
	directionID, err := requiredPositiveIntField(doc, "directionCodeId")
	if err != nil {
		return portalMessage{}, err
	}
	statusID, err := requiredPositiveIntField(doc, "statusCodeId")
	if err != nil {
		return portalMessage{}, err
	}
	statusCode, err := statusCodeByID(tables, statusID)
	if err != nil {
		return portalMessage{}, err
	}
	typeID, err := requiredPositiveIntField(doc, "typeCodeId")
	if err != nil {
		return portalMessage{}, err
	}
	typeRaw, ok := doc["typeCode"]
	if !ok || !isJSONObject(typeRaw) {
		return portalMessage{}, errUnreadableAnswer
	}
	var typeDoc map[string]json.RawMessage
	if err := json.Unmarshal(typeRaw, &typeDoc); err != nil || typeDoc == nil {
		return portalMessage{}, errUnreadableAnswer
	}
	typeRelationID, err := requiredPositiveIntField(typeDoc, "id")
	if err != nil || typeRelationID != typeID {
		return portalMessage{}, errUnreadableAnswer
	}
	typeCode, ok := optionalStringInMap(typeDoc, "code")
	if !ok || typeCode == "" {
		return portalMessage{}, errUnreadableAnswer
	}
	sentByID, err := requiredPositiveIntField(doc, "sentByPersonId")
	if err != nil {
		return portalMessage{}, err
	}
	sentToID, err := requiredPositiveIntField(doc, "sentToPersonId")
	if err != nil {
		return portalMessage{}, err
	}
	if err := validatePersonRelation(doc, "sentByPerson", sentByID); err != nil {
		return portalMessage{}, err
	}
	if err := validatePersonRelation(doc, "sentToPerson", sentToID); err != nil {
		return portalMessage{}, err
	}
	sentByCanonical, err := canonicalJSONString(doc["sentByPerson"])
	if err != nil {
		return portalMessage{}, err
	}
	sentToCanonical, err := canonicalJSONString(doc["sentToPerson"])
	if err != nil {
		return portalMessage{}, err
	}
	hasMaster, masterID, err := optionalPositiveIDField(doc, "masterMessageId")
	if err != nil {
		return portalMessage{}, err
	}
	if hasMaster && masterID == id {
		return portalMessage{}, errUnreadableAnswer
	}
	masterRaw, ok := doc["masterMessage"]
	if !ok {
		return portalMessage{}, errUnreadableAnswer
	}
	var masterSubject, masterCanonical string
	if hasMaster {
		if !isJSONObject(masterRaw) {
			return portalMessage{}, errUnreadableAnswer
		}
		var masterDoc map[string]json.RawMessage
		if err := json.Unmarshal(masterRaw, &masterDoc); err != nil || masterDoc == nil {
			return portalMessage{}, errUnreadableAnswer
		}
		relationID, err := requiredPositiveIntField(masterDoc, "id")
		if err != nil || relationID != masterID {
			return portalMessage{}, errUnreadableAnswer
		}
		masterSubject, err = requiredStringField(masterDoc, "subject")
		if err != nil {
			return portalMessage{}, err
		}
		masterCanonical, err = canonicalJSONString(masterRaw)
		if err != nil {
			return portalMessage{}, err
		}
	} else if !isJSONNull(masterRaw) {
		return portalMessage{}, errUnreadableAnswer
	} else {
		masterCanonical = "null"
	}
	threadTop, err := requiredBoolField(doc, "threadTop")
	if err != nil {
		return portalMessage{}, err
	}
	closed, err := requiredBoolField(doc, "threadClosed")
	if err != nil {
		return portalMessage{}, err
	}
	archived, err := requiredBoolField(doc, "archived")
	if err != nil {
		return portalMessage{}, err
	}
	registerID, err := requiredPositiveIntField(doc, "registerId")
	if err != nil {
		return portalMessage{}, err
	}
	crossCommunication, err := requiredBoolField(doc, "crossCommunicationStatus")
	if err != nil {
		return portalMessage{}, err
	}
	hasOrderedService, orderedServiceID, err := optionalPositiveIDField(doc, "orderedServiceId")
	if err != nil {
		return portalMessage{}, err
	}
	attachmentsExist, err := requiredBoolField(doc, "attachmentsExist")
	if err != nil {
		return portalMessage{}, err
	}
	attachmentsRaw, ok := doc["attachmentList"]
	if !ok || !isJSONArray(attachmentsRaw) {
		return portalMessage{}, errUnreadableAnswer
	}
	var attachments []json.RawMessage
	if err := json.Unmarshal(attachmentsRaw, &attachments); err != nil || attachments == nil {
		return portalMessage{}, errUnreadableAnswer
	}
	if (len(attachments) > 0) != attachmentsExist {
		return portalMessage{}, errUnreadableAnswer
	}
	attachmentsCanonical, err := canonicalJSONString(attachmentsRaw)
	if err != nil {
		return portalMessage{}, err
	}
	hasPrescriptionStatus, prescriptionStatusID, err := optionalPositiveIDField(doc, "prescriptionStatusId")
	if err != nil {
		return portalMessage{}, err
	}
	hasRequiredTest, requiredTestID, err := optionalPositiveIDField(doc, "requiredTestId")
	if err != nil {
		return portalMessage{}, err
	}
	insertedRaw, ok := doc["insertedBy"]
	if !ok || (!isJSONNull(insertedRaw) && !isJSONObject(insertedRaw)) {
		return portalMessage{}, errUnreadableAnswer
	}
	insertedByCanonical, err := canonicalJSONString(insertedRaw)
	if err != nil {
		return portalMessage{}, err
	}
	return portalMessage{
		id:                    id,
		subject:               subject,
		content:               content,
		insertTime:            insertTime.UTC(),
		insertTimeRaw:         insertRaw,
		sendTime:              sendTime.UTC(),
		sendTimeRaw:           sendRaw,
		directionID:           directionID,
		statusID:              statusID,
		status:                statusCode,
		sentByID:              sentByID,
		sentToID:              sentToID,
		hasMaster:             hasMaster,
		masterID:              masterID,
		masterSubject:         masterSubject,
		masterCanonical:       masterCanonical,
		threadTop:             threadTop,
		closed:                closed,
		archived:              archived,
		attachmentsExist:      attachmentsExist,
		typeCodeID:            typeID,
		typeCodeWord:          typeCode,
		registerID:            registerID,
		crossCommunication:    crossCommunication,
		hasOrderedService:     hasOrderedService,
		orderedServiceID:      orderedServiceID,
		hasPrescriptionStatus: hasPrescriptionStatus,
		prescriptionStatusID:  prescriptionStatusID,
		hasRequiredTest:       hasRequiredTest,
		requiredTestID:        requiredTestID,
		sentByPersonCanonical: sentByCanonical,
		sentToPersonCanonical: sentToCanonical,
		insertedByCanonical:   insertedByCanonical,
		attachmentsCanonical:  attachmentsCanonical,
	}, nil
}

func canonicalJSONString(raw json.RawMessage) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return "", errUnreadableAnswer
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", errUnreadableAnswer
	}
	return string(encoded), nil
}

func requiredField(doc map[string]json.RawMessage, key string) (json.RawMessage, error) {
	raw, ok := doc[key]
	if !ok {
		return nil, errUnreadableAnswer
	}
	return raw, nil
}

func requiredStringField(doc map[string]json.RawMessage, key string) (string, error) {
	raw, err := requiredField(doc, key)
	if err != nil {
		return "", err
	}
	value, ok := decodeJSONString(raw)
	if !ok {
		return "", errUnreadableAnswer
	}
	return value, nil
}

func requiredPositiveIntField(doc map[string]json.RawMessage, key string) (int64, error) {
	raw, err := requiredField(doc, key)
	if err != nil {
		return 0, err
	}
	value, ok := decodeJSONInteger(raw)
	if !ok || value <= 0 {
		return 0, errUnreadableAnswer
	}
	return value, nil
}

func requiredBoolField(doc map[string]json.RawMessage, key string) (bool, error) {
	raw, err := requiredField(doc, key)
	if err != nil {
		return false, err
	}
	value, ok := decodeJSONBool(raw)
	if !ok {
		return false, errUnreadableAnswer
	}
	return value, nil
}

func optionalPositiveIDField(doc map[string]json.RawMessage, key string) (bool, int64, error) {
	raw, err := requiredField(doc, key)
	if err != nil {
		return false, 0, err
	}
	if isJSONNull(raw) {
		return false, 0, nil
	}
	value, ok := decodeJSONInteger(raw)
	if !ok || value <= 0 {
		return false, 0, errUnreadableAnswer
	}
	return true, value, nil
}

func optionalStringInMap(doc map[string]json.RawMessage, key string) (string, bool) {
	raw, ok := doc[key]
	if !ok {
		return "", false
	}
	value, ok := decodeJSONString(raw)
	return value, ok
}

func validatePersonRelation(doc map[string]json.RawMessage, key string, expectedID int64) error {
	raw, ok := doc[key]
	if !ok || !isJSONObject(raw) {
		return errUnreadableAnswer
	}
	var relation map[string]json.RawMessage
	if err := json.Unmarshal(raw, &relation); err != nil || relation == nil {
		return errUnreadableAnswer
	}
	id, err := requiredPositiveIntField(relation, "id")
	if err != nil || id != expectedID {
		return errUnreadableAnswer
	}
	if _, ok := optionalJSONString(relation, "firstName"); !ok {
		return errUnreadableAnswer
	}
	if _, ok := optionalJSONString(relation, "lastName"); !ok {
		return errUnreadableAnswer
	}
	return nil
}

func statusCodeByID(tables codeTables, id int64) (string, error) {
	codes, ok := tables.systems["MESSAGE_STATUS"]
	if !ok {
		return "", errUnknownStatus
	}
	var found string
	for code, codeID := range codes {
		if codeID != id {
			continue
		}
		if found != "" && found != code {
			return "", errUnknownStatus
		}
		found = code
	}
	if found == "" {
		return "", errUnknownStatus
	}
	return found, nil
}

func validateListMessageScope(message portalMessage, kind fetchKind, tables codeTables, personID int64) error {
	switch kind {
	case fetchInbound:
		expected, err := tables.lookup("MESSAGE_DIRECTION", "HCP_PATIENT")
		if err != nil {
			return err
		}
		if message.directionID != expected || message.sentToID != personID {
			return errMessageOutsideScope
		}
	case fetchOutbound:
		expected, err := tables.lookup("MESSAGE_DIRECTION", "PATIENT_HCP")
		if err != nil {
			return err
		}
		if message.directionID != expected || message.sentByID != personID {
			return errMessageOutsideScope
		}
	case fetchInbox:
		expected, err := tables.lookup("MESSAGE_DIRECTION", "HCP_PATIENT")
		if err != nil {
			return err
		}
		expectedStatus, err := tables.lookup("MESSAGE_STATUS", "IN_PROGRESS")
		if err != nil {
			return err
		}
		if message.directionID != expected || message.sentToID != personID ||
			!message.threadTop || message.statusID != expectedStatus || message.status != "IN_PROGRESS" {
			return errMessageOutsideScope
		}
	default:
		return errUnreadableAnswer
	}
	return nil
}

// validateMasterLinks refuses duplicate ids, self links, nested replies and
// embedded root subjects that differ from the visible root row.
func validateMasterLinks(messages []portalMessage) error {
	byID := make(map[int64]portalMessage, len(messages))
	for _, message := range messages {
		if _, duplicate := byID[message.id]; duplicate {
			return errUnreadableAnswer
		}
		byID[message.id] = message
	}
	for _, message := range messages {
		if !message.hasMaster {
			continue
		}
		if message.masterID == message.id {
			return errUnreadableAnswer
		}
		rootRow, visible := byID[message.masterID]
		if !visible {
			continue
		}
		if rootRow.hasMaster {
			return errUnreadableAnswer
		}
		if message.masterSubject != rootRow.subject {
			return errUnreadableAnswer
		}
	}
	return nil
}

func mergeListMessages(streams ...[]portalMessage) ([]portalMessage, error) {
	seen := make(map[int64]portalMessage)
	var out []portalMessage
	for _, stream := range streams {
		for _, message := range stream {
			if previous, ok := seen[message.id]; ok {
				if previous != message {
					return nil, errUnreadableAnswer
				}
				continue
			}
			seen[message.id] = message
			out = append(out, message)
		}
	}
	return out, nil
}

func newerListMessage(a, b portalMessage) bool {
	if !a.insertTime.Equal(b.insertTime) {
		return a.insertTime.After(b.insertTime)
	}
	return a.id > b.id
}

func (m portalMessage) rootID() int64 {
	if m.hasMaster {
		return m.masterID
	}
	return m.id
}

func buildConversationItems(messages []portalMessage, tables codeTables) ([]conversationItem, error) {
	inboundDirection, err := tables.lookup("MESSAGE_DIRECTION", "HCP_PATIENT")
	if err != nil {
		return nil, err
	}
	if err := validateMasterLinks(messages); err != nil {
		return nil, err
	}
	groups := make(map[int64]*conversationGroup)
	for _, message := range messages {
		rootID := message.rootID()
		group, ok := groups[rootID]
		if !ok {
			group = &conversationGroup{rootID: rootID, latest: message}
			groups[rootID] = group
		} else if newerListMessage(message, group.latest) {
			group.latest = message
		}
		if message.threadTop {
			group.topCount++
			if group.topCount == 1 {
				group.topID = message.id
			}
		}
		if message.id == rootID {
			group.hasRoot = true
			group.rootSubject = message.subject
		}
	}
	ordered := make([]*conversationGroup, 0, len(groups))
	for _, group := range groups {
		if group.topCount != 1 || group.topID != group.latest.id {
			return nil, errUnreadableAnswer
		}
		ordered = append(ordered, group)
	}
	sort.Slice(ordered, func(i, j int) bool {
		return newerListMessage(ordered[i].latest, ordered[j].latest)
	})
	items := make([]conversationItem, 0, len(ordered))
	for _, group := range ordered {
		subject := group.latest.subject
		if group.hasRoot {
			subject = group.rootSubject
		}
		items = append(items, conversationItem{
			ThreadID:   strconv.FormatInt(group.rootID, 10),
			LatestID:   strconv.FormatInt(group.latest.id, 10),
			Subject:    subject,
			LatestTime: group.latest.insertTimeRaw,
			Status:     group.latest.status,
			Unread:     group.latest.directionID == inboundDirection && group.latest.status == "IN_PROGRESS",
			Archived:   group.latest.archived,
			Closed:     group.latest.closed,
		})
	}
	return items, nil
}

func buildConversationsPage(items []conversationItem, offset, limit int) (conversationsResult, error) {
	total := len(items)
	if offset < 0 || offset > total {
		return conversationsResult{}, errConversationOffset
	}
	if offset == total {
		return conversationsResult{
			Items:        []conversationItem{},
			Total:        total,
			Offset:       offset,
			Complete:     true,
			PlatformOnly: true,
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
		portion := append([]conversationItem(nil), items[offset:offset+length]...)
		candidate := conversationsResult{
			Items:        portion,
			Total:        total,
			Offset:       offset,
			Complete:     complete,
			NextOffset:   nextOffset,
			PlatformOnly: true,
		}
		encoded, err := json.Marshal(candidate)
		if err != nil {
			return conversationsResult{}, tara.Errf(tara.CodeUpstream, "result does not marshal")
		}
		if len(encoded) <= conversationsResultBudget {
			return candidate, nil
		}
	}
	return conversationsResult{}, errConversationItemTooLarge
}

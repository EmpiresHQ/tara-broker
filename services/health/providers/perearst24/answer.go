package perearst24

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// answerEndpoint names the single inquiry completion write route.
	answerEndpoint = "inquiry-complete"

	answerQuestionDescription = "Completes the current clinic inquiry awaiting the patient's answer in a verified " +
		"conversation. Requires the conversation id, the current action id and the answer text; a stale question " +
		"is refused and a lost or refused answer is never retried automatically."
	answerQuestionSchema = `{
		"type": "object",
		"properties": {
			"conversation_id": {
				"type": "string",
				"description": "Conversation id from the conversations list."
			},
			"action_id": {
				"type": "string",
				"description": "The current actionable action id reported by the conversation."
			},
			"text": {
				"type": "string",
				"description": "Answer text to send, up to 8192 bytes; whitespace-only text is refused."
			}
		},
		"required": ["conversation_id", "action_id", "text"],
		"additionalProperties": false
	}`
	answerQuestionOutputSchema = `{
		"type": "object",
		"properties": {
			"status": {"type": "string"},
			"conversation_id": {"type": "string"},
			"action_id": {"type": "string"},
			"operation": {"type": "string"}
		},
		"required": ["status", "conversation_id", "action_id", "operation"]
	}`
)

var (
	// errAnswerNotWaiting refuses a conversation that has no inquiry awaiting
	// the patient. Nothing is read beyond the membership list and nothing is
	// sent.
	errAnswerNotWaiting = tara.Errf(tara.CodeBadRequest, "no question awaits the patient")
	// errAnswerStaleAction refuses a caller's action id that is no longer the
	// timeline's latest action. The caller must read the conversation again.
	errAnswerStaleAction = tara.Errf(tara.CodeBadRequest, "the question is no longer current")
	// errAnswerBody is the validator error of the completion body. The core
	// replaces its text with the fixed bad_request message.
	errAnswerBody = errors.New("perearst24: not the exact answer body")
)

// answerQuestionArgs are the closed arguments of the answer_question tool.
type answerQuestionArgs struct {
	ConversationID string `json:"conversation_id"`
	ActionID       string `json:"action_id"`
	Text           string `json:"text"`
}

// answerWriteBody is the exact body the inquiry completion route accepts. File
// IDs are always an empty array.
type answerWriteBody struct {
	Answer        string  `json:"answer"`
	AnswerFileIDs []int64 `json:"answerFileIds"`
}

// handleAnswerQuestion verifies the member contact, the awaiting state, the
// timeline's latest action and its clinic inquiry on that contact, then posts
// the answer exactly once. A stale, foreign, non-inquiry or non-awaiting state
// is refused before any mutation.
func (s *Service) handleAnswerQuestion(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	if ctx == nil {
		return nil, errNoContext
	}
	// JSON decoding replaces invalid UTF-8 bytes instead of failing, so the
	// raw arguments are checked before the decode to preserve the rejection.
	if !utf8.Valid(args) {
		return nil, errInvalidToolArguments
	}
	var in answerQuestionArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	conversationID, err := parseContactID(in.ConversationID)
	if err != nil {
		return nil, err
	}
	actionID, err := parseActionID(in.ActionID)
	if err != nil {
		return nil, err
	}
	if !validMessageText(in.Text) {
		return nil, errInvalidToolArguments
	}
	contacts, err := s.fetchAllContacts(ctx, op, maxContactPageSize)
	if err != nil {
		return nil, err
	}
	ct, err := findMemberContact(contacts, conversationID)
	if err != nil {
		return nil, err
	}
	if ct.WaitingFor == nil || *ct.WaitingFor != "PATIENT" {
		return nil, errAnswerNotWaiting
	}
	// A completed conversation that still claims to wait for the patient is a
	// conflicting state: refuse before any timeline read or write.
	if ct.Status == "COMPLETED" {
		return nil, errTimelineInconsistent
	}
	// The timeline is refetched in this operation immediately before the
	// mutation. Its own eContact must match the verified membership record.
	answer, err := fetchTimeline(ctx, op.Client, ct)
	if err != nil {
		return nil, err
	}
	if answer.LatestActionID != actionID {
		return nil, errAnswerStaleAction
	}
	if !exclusiveClinicInquiryAction(contacts, ct, actionID) {
		return nil, errTimelineInconsistent
	}
	return postAnswerWrite(ctx, op.Client, conversationID, actionID, in.Text)
}

// parseActionID converts an MCP string identifier losslessly to the numeric
// wire identifier: a canonical positive decimal integer.
func parseActionID(raw string) (int64, error) {
	if raw == "" || raw != strings.TrimSpace(raw) {
		return 0, errInvalidToolArguments
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, errInvalidToolArguments
		}
	}
	if len(raw) > 1 && raw[0] == '0' {
		return 0, errInvalidToolArguments
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value <= 0 || strconv.FormatInt(value, 10) != raw {
		return 0, errInvalidToolArguments
	}
	return value, nil
}

// findMemberContact returns the verified member contact with the given id from
// the fetched self-only membership list.
func findMemberContact(contacts []contact, id int64) (contact, error) {
	for i := range contacts {
		if contacts[i].ID == id {
			return contacts[i], nil
		}
	}
	return contact{}, errContactNotFound
}

// exclusiveClinicInquiryAction reports whether id names exactly one action
// across the whole verified membership list, that action belongs to the
// selected contact and it is a clinic INQUIRY. Missing, duplicate within or
// across contacts, other-contact, non-inquiry and patient-authored actions
// are refused.
func exclusiveClinicInquiryAction(contacts []contact, ct contact, id int64) bool {
	if id <= 0 {
		return false
	}
	var found *contactAction
	owner := int64(0)
	for i := range contacts {
		for j := range contacts[i].Actions {
			action := &contacts[i].Actions[j]
			if action.ID != id {
				continue
			}
			if found != nil {
				return false
			}
			found = action
			owner = contacts[i].ID
		}
	}
	return found != nil && owner == ct.ID && found.Type == "INQUIRY" && found.Party == "CLINIC"
}

// postAnswerWrite dispatches the inquiry completion exactly once. The receipt
// mapping matches send_message: a 2xx with an empty or syntactically valid
// JSON body is a confirmed answer (the body is never decoded); a 4xx is a
// fixed refusal; every other status, unreadable body and any transport,
// timeout or unexpected client error after dispatch is delivery_unknown. No
// answer ever sends a second request or falls back to another route.
func postAnswerWrite(ctx context.Context, c tara.Client, conversationID, actionID int64, text string) (any, error) {
	if ctx == nil {
		return nil, errNoContext
	}
	if c == nil {
		return nil, errNoClient
	}
	if conversationID <= 0 || actionID <= 0 {
		return nil, errInvalidToolArguments
	}
	body, err := json.Marshal(answerWriteBody{Answer: text, AnswerFileIDs: []int64{}})
	if err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "could not build the request")
	}
	resp, err := c.Do(ctx, tara.Request{
		Endpoint: answerEndpoint,
		PathArgs: map[string]string{"actionId": strconv.FormatInt(actionID, 10)},
		Header:   portalJSONHeaders(),
		Body:     body,
	})
	if err != nil {
		code := tara.CodeOf(err)
		if code == tara.CodeBadRequest || code == tara.CodeBlocked {
			return nil, err
		}
		return nil, errSendDeliveryUnknown
	}
	if resp == nil {
		return nil, errSendDeliveryUnknown
	}
	switch {
	case resp.Status >= 200 && resp.Status < 300:
		if !validWriteAnswer(resp.Body) {
			return nil, errSendDeliveryUnknown
		}
		return service.Delivery{
			Status:         "sent",
			ConversationID: strconv.FormatInt(conversationID, 10),
			ActionID:       strconv.FormatInt(actionID, 10),
			Operation:      answerEndpoint,
		}, nil
	case resp.Status >= 400 && resp.Status < 500:
		return nil, errSendRefused
	default:
		return nil, errSendDeliveryUnknown
	}
}

// validateAnswerWriteBody enforces the exact body the completion route
// accepts: {"answer": <nonblank UTF-8 text up to 8 KiB>, "answerFileIds": []}
// with no other keys, duplicates or null values. Invalid UTF-8 bytes are
// rejected before JSON decoding because the decoder would replace them.
func validateAnswerWriteBody(body []byte) error {
	if !utf8.Valid(body) {
		return errAnswerBody
	}
	if hasDuplicateJSONKeys(body) {
		return errAnswerBody
	}
	doc, ok := decodeJSONObject(body)
	if !ok || len(doc) != 2 {
		return errAnswerBody
	}
	answerRaw, ok := doc["answer"]
	if !ok {
		return errAnswerBody
	}
	answer, ok := decodeJSONString(answerRaw)
	if !ok || !validMessageText(answer) {
		return errAnswerBody
	}
	filesRaw, ok := doc["answerFileIds"]
	if !ok {
		return errAnswerBody
	}
	entries, ok := decodeJSONArray(filesRaw)
	if !ok || len(entries) != 0 {
		return errAnswerBody
	}
	return nil
}

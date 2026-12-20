package perearst24

import (
	"bytes"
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
	sendMessageDescription = "Sends one message to a verified family doctor or nurse conversation: " +
		"appends to an open conversation or reopens a completed one. When an inquiry awaits the " +
		"patient, use answer_question instead. A lost or refused send is never retried automatically."
	sendMessageSchema = `{
		"type": "object",
		"properties": {
			"conversation_id": {
				"type": "string",
				"description": "Conversation id from the conversations list."
			},
			"text": {
				"type": "string",
				"description": "Message text to send, up to 8192 bytes; whitespace-only text is refused."
			}
		},
		"required": ["conversation_id", "text"],
		"additionalProperties": false
	}`
	sendMessageOutputSchema = `{
		"type": "object",
		"properties": {
			"status": {"type": "string"},
			"conversation_id": {"type": "string"},
			"operation": {"type": "string"}
		},
		"required": ["status", "conversation_id", "operation"]
	}`
)

var (
	// errSendRefused is the fixed safe refusal of a 4xx send answer. It never
	// repeats portal text.
	errSendRefused = tara.Errf(tara.CodeResourceDenied, "the portal refused this request")
	// errSendDeliveryUnknown is the fixed answer of a named send whose outcome
	// was lost after dispatch (contracts section 7). It never prescribes a
	// retry and never triggers the alternate route.
	errSendDeliveryUnknown = tara.Errf(tara.CodeDeliveryUnknown, "delivery unknown, check the conversation before sending again")
	// errSendAwaitingAnswer refuses an inquiry that awaits the patient: that
	// conversation is answered with answer_question, never with send_message.
	errSendAwaitingAnswer = tara.Errf(tara.CodeBadRequest, "an inquiry awaits the patient; use answer_question")
	// errInfoBody is the validator error of the write body. The core replaces
	// its text with the fixed bad_request message.
	errInfoBody = errors.New("perearst24: not the exact info body")
)

// sendMessageArgs are the closed arguments of the send_message tool.
type sendMessageArgs struct {
	ConversationID string `json:"conversation_id"`
	Text           string `json:"text"`
}

// infoWriteBody is the exact body both send routes accept. File IDs are always
// an empty array.
type infoWriteBody struct {
	InfoText    string  `json:"infoText"`
	InfoFileIDs []int64 `json:"infoFileIds"`
}

// sendMessageTool sends one message to a verified conversation.
func (s *Service) sendMessageTool() service.Tool {
	return service.Tool{
		Name:         "send_message",
		Description:  sendMessageDescription,
		InputSchema:  json.RawMessage(sendMessageSchema),
		OutputSchema: json.RawMessage(sendMessageOutputSchema),
		Write:        true,
		Handler:      s.handleSendMessage,
	}
}

// handleSendMessage reads the current verified membership and timeline, picks
// exactly one route from the confirmed state and dispatches it once. An
// inquiry awaiting the patient is refused with a direction to answer_question
// and every unknown or conflicting state is refused before any send.
func (s *Service) handleSendMessage(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	if ctx == nil {
		return nil, errNoContext
	}
	// JSON decoding replaces invalid UTF-8 bytes instead of failing, so the
	// raw arguments are checked before the decode to preserve the rejection.
	if !utf8.Valid(args) {
		return nil, errInvalidToolArguments
	}
	var in sendMessageArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if _, err := parseContactID(in.ConversationID); err != nil {
		return nil, err
	}
	if !validMessageText(in.Text) {
		return nil, errInvalidToolArguments
	}
	ct, err := s.memberContact(ctx, op, in.ConversationID)
	if err != nil {
		return nil, err
	}
	answer, err := fetchTimeline(ctx, op.Client, ct)
	if err != nil {
		return nil, err
	}
	// The timeline's latest action must be one unique action of this verified
	// contact before either route may be dispatched. A stale or other
	// conversation's action id is refused with no POST.
	if !uniqueContactAction(ct, answer.LatestActionID) {
		return nil, errTimelineInconsistent
	}
	if ct.WaitingFor != nil {
		if ct.Status == "COMPLETED" {
			return nil, errTimelineInconsistent
		}
		return nil, errSendAwaitingAnswer
	}
	var endpoint, operation string
	switch ct.Status {
	case "SUBMITTED":
		endpoint, operation = infoEndpoint, "info"
	case "COMPLETED":
		endpoint, operation = reopenEndpoint, "reopen"
	default:
		return nil, errInvalidToolArguments
	}
	return postMessageWrite(ctx, op.Client, endpoint, operation, ct.ID, in.Text)
}

// uniqueContactAction reports whether id names exactly one action of the
// verified contact. Missing, cross-conversation and duplicate ids are refused.
func uniqueContactAction(ct contact, id int64) bool {
	if id <= 0 {
		return false
	}
	found := false
	for i := range ct.Actions {
		if ct.Actions[i].ID != id {
			continue
		}
		if found {
			return false
		}
		found = true
	}
	return found
}

// validMessageText accepts nonblank valid UTF-8 text up to 8 KiB. The supplied
// text is preserved exactly and never trimmed.
func validMessageText(text string) bool {
	if !utf8.ValidString(text) || len(text) > maxExplicitTextBytes || strings.TrimSpace(text) == "" {
		return false
	}
	return true
}

// postMessageWrite dispatches exactly one named write. A 2xx with an empty or
// syntactically valid JSON body is a confirmed send (the body is never
// decoded); a 4xx is a fixed refusal; every other status, an unreadable body
// and any transport, timeout or unexpected client error after dispatch are
// delivery_unknown. No answer ever sends a second request.
func postMessageWrite(ctx context.Context, c tara.Client, endpoint, operation string, id int64, text string) (any, error) {
	if c == nil {
		return nil, errNoClient
	}
	if id <= 0 {
		return nil, errInvalidToolArguments
	}
	body, err := json.Marshal(infoWriteBody{InfoText: text, InfoFileIDs: []int64{}})
	if err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "could not build the request")
	}
	resp, err := c.Do(ctx, tara.Request{
		Endpoint: endpoint,
		PathArgs: map[string]string{"id": strconv.FormatInt(id, 10)},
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
			ConversationID: strconv.FormatInt(id, 10),
			Operation:      operation,
		}, nil
	case resp.Status >= 400 && resp.Status < 500:
		return nil, errSendRefused
	default:
		return nil, errSendDeliveryUnknown
	}
}

// validWriteAnswer accepts an empty body or one syntactically valid JSON
// answer. No field is read or projected.
func validWriteAnswer(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return true
	}
	return json.Valid(trimmed)
}

// validateInfoWriteBody enforces the exact body both send routes accept:
// {"infoText": <nonblank UTF-8 text up to 8 KiB>, "infoFileIds": []} with no
// other keys, duplicates or null values.
func validateInfoWriteBody(body []byte) error {
	// JSON decoding replaces invalid UTF-8 bytes instead of failing, so the
	// raw body is checked before any JSON decode.
	if !utf8.Valid(body) {
		return errInfoBody
	}
	if hasDuplicateJSONKeys(body) {
		return errInfoBody
	}
	doc, ok := decodeJSONObject(body)
	if !ok || len(doc) != 2 {
		return errInfoBody
	}
	textRaw, ok := doc["infoText"]
	if !ok {
		return errInfoBody
	}
	text, ok := decodeJSONString(textRaw)
	if !ok || !validMessageText(text) {
		return errInfoBody
	}
	filesRaw, ok := doc["infoFileIds"]
	if !ok {
		return errInfoBody
	}
	entries, ok := decodeJSONArray(filesRaw)
	if !ok || len(entries) != 0 {
		return errInfoBody
	}
	return nil
}

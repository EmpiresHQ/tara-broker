package eperearstikeskus

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	questionToolName = "send_question"

	maxQuestionSubjectBytes = 256
	maxQuestionTextBytes    = 8192
)

const questionDescription = "Sends one new question to the verified current family doctor on the active " +
	"patient platform. Pass gp_id and register_id from doctor as local guards; the server routes the " +
	"message. A refused or lost send is never retried: after delivery_unknown, check conversations first."

const questionSchema = `{
	"type": "object",
	"properties": {
		"gp_id": {
			"type": "string",
			"description": "Current family doctor id from the doctor tool; a local guard, not routing."
		},
		"register_id": {
			"type": "string",
			"description": "Current practice registration id from the doctor tool; a local guard, not routing."
		},
		"subject": {
			"type": "string",
			"description": "Question subject, nonblank valid UTF-8, at most 256 bytes."
		},
		"text": {
			"type": "string",
			"description": "Question text, nonblank valid UTF-8, at most 8192 bytes."
		}
	},
	"required": ["gp_id", "register_id", "subject", "text"],
	"additionalProperties": false
}`

const questionOutputSchema = `{
	"type": "object",
	"properties": {
		"status": {"type": "string"},
		"message_id": {"type": "string"}
	},
	"required": ["status", "message_id"]
}`

var (
	errInvalidQuestionArgs = tara.Errf(tara.CodeBadRequest, "invalid arguments")
	errInvalidQuestionBody = tara.Errf(tara.CodeBadRequest, "invalid question request body")
	errDoctorChanged       = tara.Errf(tara.CodeResourceDenied, "the family doctor changed; read doctor again")
	// errQuestionDeliveryUnknown is the fixed answer of a named write whose
	// outcome was lost or malformed after dispatch. It never prescribes a retry.
	errQuestionDeliveryUnknown = tara.Errf(tara.CodeDeliveryUnknown, "delivery unknown, check the conversation before sending again")
)

type questionArgs struct {
	GPID       string `json:"gp_id"`
	RegisterID string `json:"register_id"`
	Subject    string `json:"subject"`
	Text       string `json:"text"`
}

type questionSaveItem struct {
	Type           string   `json:"type"`
	TypeCodeID     int64    `json:"typeCodeId"`
	Subject        string   `json:"subject"`
	Content        string   `json:"content"`
	AttachmentList []string `json:"attachmentList"`
}

type questionSaveDocument struct {
	Mode  string             `json:"mode"`
	Items []questionSaveItem `json:"items"`
}

func (s *Service) sendQuestionTool() service.Tool {
	return service.Tool{
		Name:         questionToolName,
		Description:  questionDescription,
		InputSchema:  json.RawMessage(questionSchema),
		OutputSchema: json.RawMessage(questionOutputSchema),
		Write:        true,
		Handler:      s.handleSendQuestion,
	}
}

// handleSendQuestion validates the closed arguments, re-reads the verified
// context and code tables for this operation, checks both local doctor guards
// and dispatches exactly one SAVE. No failure ever sends a second request.
func (s *Service) handleSendQuestion(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	if ctx == nil {
		return nil, errNoContext
	}
	if !utf8.Valid(args) || hasUnpairedSurrogateEscape(args) {
		return nil, errInvalidQuestionArgs
	}
	var in questionArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if !positiveDecimal(in.GPID) || !positiveDecimal(in.RegisterID) {
		return nil, errInvalidQuestionArgs
	}
	gpID, err := strconv.ParseInt(in.GPID, 10, 64)
	if err != nil || gpID <= 0 {
		return nil, errInvalidQuestionArgs
	}
	registerID, err := strconv.ParseInt(in.RegisterID, 10, 64)
	if err != nil || registerID <= 0 {
		return nil, errInvalidQuestionArgs
	}
	if !validQuestionSubject(in.Subject) || !validQuestionText(in.Text) {
		return nil, errInvalidQuestionArgs
	}
	sc, err := s.verifiedToolContext(ctx, op)
	if err != nil {
		return nil, err
	}
	if sc.doctor == nil {
		return nil, errNoDoctor
	}
	if sc.doctor.gpID != gpID || sc.doctor.registerID != registerID {
		return nil, errDoctorChanged
	}
	tables, err := fetchCodeTables(ctx, op.Client)
	if err != nil {
		return nil, err
	}
	questionTypeID, err := tables.lookup("MESSAGE_TYPE", "QUESTION")
	if err != nil {
		return nil, err
	}
	body, err := buildQuestionBody(questionTypeID, in.Subject, in.Text)
	if err != nil {
		return nil, err
	}
	return postQuestion(ctx, op.Client, body)
}

// parseJSONHex4 decodes four hexadecimal digits at start as one UTF-16 code
// unit. A short or non-hex sequence is not a valid JSON unicode escape.
func parseJSONHex4(data []byte, start int) (uint16, bool) {
	if start < 0 || start+4 > len(data) {
		return 0, false
	}
	var value uint16
	for i := start; i < start+4; i++ {
		c := data[i]
		var digit uint16
		switch {
		case c >= '0' && c <= '9':
			digit = uint16(c - '0')
		case c >= 'a' && c <= 'f':
			digit = uint16(c-'a') + 10
		case c >= 'A' && c <= 'F':
			digit = uint16(c-'A') + 10
		default:
			return 0, false
		}
		value = value<<4 | digit
	}
	return value, true
}

// hasUnpairedSurrogateEscape reports whether data contains a JSON string
// escape with an unpaired UTF-16 surrogate: a high surrogate not immediately
// followed by an escaped low surrogate, or a lone low surrogate. Escaped
// backslashes are skipped so a literal "\\ud800" is not mistaken for an
// escape, and a malformed escape is left for the JSON decoder to reject.
func hasUnpairedSurrogateEscape(data []byte) bool {
	inString := false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if !inString {
			if c == '"' {
				inString = true
			}
			continue
		}
		if c == '"' {
			inString = false
			continue
		}
		if c != '\\' {
			continue
		}
		if i+1 >= len(data) {
			return false
		}
		if data[i+1] != 'u' {
			i++
			continue
		}
		unit, ok := parseJSONHex4(data, i+2)
		if !ok {
			return false
		}
		i += 5
		if unit >= 0xDC00 && unit <= 0xDFFF {
			return true
		}
		if unit < 0xD800 || unit > 0xDBFF {
			continue
		}
		if i+7 > len(data) || data[i+1] != '\\' || data[i+2] != 'u' {
			return true
		}
		low, ok := parseJSONHex4(data, i+3)
		if !ok || low < 0xDC00 || low > 0xDFFF {
			return true
		}
		i += 6
	}
	return false
}

func validQuestionSubject(subject string) bool {
	return utf8.ValidString(subject) && len(subject) <= maxQuestionSubjectBytes && strings.TrimSpace(subject) != ""
}

func validQuestionText(text string) bool {
	return utf8.ValidString(text) && len(text) <= maxQuestionTextBytes && strings.TrimSpace(text) != ""
}

// buildQuestionBody builds the one SAVE shape of a new question. Routing
// fields belong to the server and are never sent by the plugin.
func buildQuestionBody(typeCodeID int64, subject, text string) ([]byte, error) {
	if typeCodeID <= 0 || !validQuestionSubject(subject) || !validQuestionText(text) {
		return nil, errInvalidQuestionBody
	}
	body, err := json.Marshal(questionSaveDocument{
		Mode: "SAVE",
		Items: []questionSaveItem{{
			Type:           "message",
			TypeCodeID:     typeCodeID,
			Subject:        subject,
			Content:        text,
			AttachmentList: []string{},
		}},
	})
	if err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "request does not marshal")
	}
	if err := validateQuestionBody(body); err != nil {
		return nil, err
	}
	return body, nil
}

// validateQuestionBody enforces the exact SAVE shape of a new question: mode
// SAVE, exactly one message item with only type, typeCodeId, subject, content
// and an empty attachmentList. Routing overrides and extra keys are refused.
func validateQuestionBody(body []byte) error {
	if len(body) == 0 || !utf8.Valid(body) || jsonHasDuplicateKeys(body) ||
		hasUnpairedSurrogateEscape(body) {
		return errInvalidQuestionBody
	}
	var top map[string]json.RawMessage
	if err := service.DecodeOne(body, &top); err != nil || top == nil {
		return errInvalidQuestionBody
	}
	if !keysExactly(top, "mode", "items") {
		return errInvalidQuestionBody
	}
	mode, ok := decodeJSONString(top["mode"])
	if !ok || mode != "SAVE" {
		return errInvalidQuestionBody
	}
	if !isJSONArray(top["items"]) {
		return errInvalidQuestionBody
	}
	var items []json.RawMessage
	if err := json.Unmarshal(top["items"], &items); err != nil || len(items) != 1 {
		return errInvalidQuestionBody
	}
	itemRaw := items[0]
	if !isJSONObject(itemRaw) {
		return errInvalidQuestionBody
	}
	var item map[string]json.RawMessage
	if err := json.Unmarshal(itemRaw, &item); err != nil || item == nil {
		return errInvalidQuestionBody
	}
	if !keysExactly(item, "type", "typeCodeId", "subject", "content", "attachmentList") {
		return errInvalidQuestionBody
	}
	itemType, ok := decodeJSONString(item["type"])
	if !ok || itemType != "message" {
		return errInvalidQuestionBody
	}
	typeCodeID, ok := decodeJSONInteger(item["typeCodeId"])
	if !ok || typeCodeID <= 0 {
		return errInvalidQuestionBody
	}
	subject, ok := decodeJSONString(item["subject"])
	if !ok || !validQuestionSubject(subject) {
		return errInvalidQuestionBody
	}
	content, ok := decodeJSONString(item["content"])
	if !ok || !validQuestionText(content) {
		return errInvalidQuestionBody
	}
	if !isJSONArray(item["attachmentList"]) {
		return errInvalidQuestionBody
	}
	var attachments []json.RawMessage
	if err := json.Unmarshal(item["attachmentList"], &attachments); err != nil || len(attachments) != 0 {
		return errInvalidQuestionBody
	}
	return nil
}

// postQuestion dispatches the one SAVE request and maps its answer. A known
// refusal yields a fixed safe error; a lost, unreadable or malformed answer
// yields delivery_unknown and never a second request.
func postQuestion(ctx context.Context, c tara.Client, body []byte) (any, error) {
	if ctx == nil {
		return nil, errNoContext
	}
	if c == nil {
		return nil, errNoClient
	}
	if err := validateQuestionBody(body); err != nil {
		return nil, err
	}
	resp, err := c.Do(ctx, tara.Request{
		Endpoint: questionEndpoint,
		Header:   portalJSONHeaders(),
		Body:     body,
	})
	if err != nil {
		code := tara.CodeOf(err)
		if code == tara.CodeBadRequest || code == tara.CodeBlocked {
			return nil, err
		}
		return nil, errQuestionDeliveryUnknown
	}
	if resp == nil {
		return nil, errQuestionDeliveryUnknown
	}
	id, err := parseQuestionAnswer(resp.Status, resp.Body)
	if err != nil {
		return nil, err
	}
	return service.Delivery{
		Status:    "sent",
		MessageID: strconv.FormatInt(id, 10),
	}, nil
}

// parseQuestionAnswer applies the mutation answer rules. Only HTTP 2xx with
// acknowledgment ACC and exactly one positive integer item id is a receipt.
// REJ and ERR are fixed refusals; any malformed success is delivery_unknown.
func parseQuestionAnswer(status int, body []byte) (int64, error) {
	if status < 200 || status >= 300 {
		switch {
		case status == 401 || status == 403:
			return 0, tara.ErrMaybeExpired
		case status == 404:
			return 0, tara.Errf(tara.CodeResourceDenied, "not found")
		case status == 429:
			return 0, tara.Errf(tara.CodeUpstream, "rate limited")
		case status >= 400 && status < 500:
			return 0, errPortalRefused
		default:
			return 0, errQuestionDeliveryUnknown
		}
	}
	if len(body) == 0 || !utf8.Valid(body) || jsonHasDuplicateKeys(body) {
		return 0, errQuestionDeliveryUnknown
	}
	var top map[string]json.RawMessage
	if err := service.DecodeOne(body, &top); err != nil || top == nil {
		return 0, errQuestionDeliveryUnknown
	}
	ackRaw, ok := top["acknowledgment"]
	if !ok || !isJSONObject(ackRaw) {
		return 0, errQuestionDeliveryUnknown
	}
	var ack map[string]json.RawMessage
	if err := json.Unmarshal(ackRaw, &ack); err != nil || ack == nil {
		return 0, errQuestionDeliveryUnknown
	}
	codeRaw, ok := ack["responseCode"]
	if !ok {
		return 0, errQuestionDeliveryUnknown
	}
	code, ok := decodeJSONString(codeRaw)
	if !ok || code == "" {
		return 0, errQuestionDeliveryUnknown
	}
	switch code {
	case "ACC":
	case "REJ":
		return 0, errPortalRefused
	case "ERR":
		return 0, errPortalError
	default:
		return 0, errQuestionDeliveryUnknown
	}
	itemsRaw, ok := top["items"]
	if !ok || !isJSONArray(itemsRaw) {
		return 0, errQuestionDeliveryUnknown
	}
	var items []json.RawMessage
	if err := json.Unmarshal(itemsRaw, &items); err != nil || len(items) != 1 {
		return 0, errQuestionDeliveryUnknown
	}
	itemRaw := items[0]
	if !isJSONObject(itemRaw) {
		return 0, errQuestionDeliveryUnknown
	}
	var item map[string]json.RawMessage
	if err := json.Unmarshal(itemRaw, &item); err != nil || item == nil {
		return 0, errQuestionDeliveryUnknown
	}
	idRaw, ok := item["id"]
	if !ok {
		return 0, errQuestionDeliveryUnknown
	}
	id, ok := decodeJSONInteger(idRaw)
	if !ok || id <= 0 {
		return 0, errQuestionDeliveryUnknown
	}
	return id, nil
}

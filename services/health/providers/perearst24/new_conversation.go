package perearst24

import (
	"context"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// fallbackEndpoint names the single simple-new-conversation write route.
	fallbackEndpoint = "fallback"

	newConversationDescription = "Starts one new conversation with an explicit member clinic and one of its " +
		"allowed e-contact types, with the patient's first message. The caller must name both the clinic and " +
		"the type; no default is chosen, the patient identity is always the verified owner, and a refused or " +
		"lost send is never retried automatically."
	newConversationSchema = `{
		"type": "object",
		"properties": {
			"clinic_id": {
				"type": "string",
				"description": "Member clinic id from the clinics list."
			},
			"e_contact_type": {
				"type": "string",
				"description": "Allowed e-contact type id of the selected clinic."
			},
			"text": {
				"type": "string",
				"description": "First message text, up to 8192 bytes; whitespace-only text is refused."
			}
		},
		"required": ["clinic_id", "e_contact_type", "text"],
		"additionalProperties": false
	}`
	newConversationOutputSchema = `{
		"type": "object",
		"properties": {
			"status": {"type": "string"},
			"conversation_id": {"type": "string"},
			"operation": {"type": "string"}
		},
		"required": ["status", "operation"]
	}`
)

var (
	// errFallbackRefused is the fixed safe refusal of a 4xx fallback answer. It
	// never repeats portal text.
	errFallbackRefused = tara.Errf(tara.CodeResourceDenied, "the portal refused this request")
	// errFallbackDeliveryUnknown is the fixed answer of a fallback whose
	// outcome was lost after dispatch (contracts section 7). It never
	// prescribes a retry.
	errFallbackDeliveryUnknown = tara.Errf(tara.CodeDeliveryUnknown, "delivery unknown, check the conversation before sending again")
	// errFallbackBody is the validator error of the fallback write body. The
	// core replaces its text with the fixed bad_request message.
	errFallbackBody = errors.New("perearst24: not the exact fallback body")
)

// newConversationArgs are the closed arguments of the new_conversation tool.
type newConversationArgs struct {
	ClinicID     string `json:"clinic_id"`
	EContactType string `json:"e_contact_type"`
	Text         string `json:"text"`
}

// fallbackWriteBody is the exact body the fallback route accepts. Both
// AIQuestionnaireID and SickLeaveType stay explicit nulls.
type fallbackWriteBody struct {
	EContactType      string  `json:"eContactType"`
	PatientPersonID   int64   `json:"patientPersonId"`
	ClinicID          int64   `json:"clinicId"`
	Text              string  `json:"text"`
	FileIDs           []int64 `json:"fileIds"`
	AIQuestionnaireID *string `json:"aiQuestionnaireId"`
	SickLeaveType     *string `json:"sickLeaveType"`
}

// newConversationTool declares the new_conversation write tool.
func (s *Service) newConversationTool() service.Tool {
	return service.Tool{
		Name:         "new_conversation",
		Description:  newConversationDescription,
		InputSchema:  json.RawMessage(newConversationSchema),
		OutputSchema: json.RawMessage(newConversationOutputSchema),
		Write:        true,
		Handler:      s.handleNewConversation,
	}
}

// handleNewConversation rechecks the fresh verified owner config and personId,
// resolves one explicit member clinic and its allowed type, and dispatches the
// simple fallback write exactly once. Invalid arguments and patient overrides
// are refused before any request.
func (s *Service) handleNewConversation(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	if ctx == nil {
		return nil, errNoContext
	}
	// JSON decoding replaces invalid UTF-8 bytes and unpaired UTF-16
	// surrogate escapes with replacement characters instead of failing, so the
	// raw arguments are checked before the decode to preserve the rejection.
	if !utf8.Valid(args) || hasUnpairedSurrogateEscape(args) {
		return nil, errInvalidToolArguments
	}
	var in newConversationArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	clinicID, err := parseContactID(in.ClinicID)
	if err != nil {
		return nil, err
	}
	if !validTypeID(in.EContactType) {
		return nil, errInvalidToolArguments
	}
	if !validMessageText(in.Text) {
		return nil, errInvalidToolArguments
	}
	user, resolved, err := s.resolveNewConversation(ctx, op, clinicID, in.EContactType)
	if err != nil {
		return nil, err
	}
	return postNewConversation(ctx, op.Client, user.PersonID, resolved.Clinic.ID, resolved.Type.ID, in.Text)
}

// resolveNewConversation rechecks the fresh config identity and personId and
// resolves the explicit member clinic and one of its allowed, labelled types.
// It reports practice evidence from the fetched clinics answer and never
// issues a fallback write itself.
func (s *Service) resolveNewConversation(ctx context.Context, op *tara.Op, clinicID int64, typeID string) (portalUser, resolvedClinicType, error) {
	user, err := s.verifiedToolOwner(ctx, op)
	if err != nil {
		return portalUser{}, resolvedClinicType{}, err
	}
	clinics, err := fetchPortalClinics(ctx, op.Client, user.PersonID)
	if err != nil {
		return portalUser{}, resolvedClinicType{}, err
	}
	reportClinicPractice(op, clinics, measuredClinicPractices())
	labels, err := fetchPortalContactTypes(ctx, op.Client)
	if err != nil {
		return portalUser{}, resolvedClinicType{}, err
	}
	var found *portalClinic
	for i := range clinics {
		if clinics[i].ID == clinicID {
			found = &clinics[i]
			break
		}
	}
	if found == nil || !found.Member {
		return portalUser{}, resolvedClinicType{}, errMembershipDenied
	}
	types := make([]clinicType, 0, len(found.Types))
	var chosen clinicType
	allowed := false
	for _, id := range found.Types {
		typ, ok := labels[id]
		if !ok {
			return portalUser{}, resolvedClinicType{}, errClinicInconsistent
		}
		types = append(types, typ)
		if id == typeID {
			chosen = typ
			allowed = true
		}
	}
	if !allowed {
		return portalUser{}, resolvedClinicType{}, errMembershipDenied
	}
	return user, resolvedClinicType{
		Clinic: memberClinic{ID: found.ID, Name: found.Name, Open: found.Open, Types: types},
		Type:   chosen,
	}, nil
}

// postNewConversation dispatches the single fallback write with the verified
// personId and exact null fields. A 2xx with an empty or syntactically valid
// JSON body is a confirmed send (the body is never decoded and no conversation
// id is invented); a 4xx is the fixed safe refusal; every other status, an
// unreadable body and any timeout, transport or unexpected client error after
// dispatch become the fixed delivery_unknown error. No answer retries or calls
// any other route.
func postNewConversation(ctx context.Context, c tara.Client, personID, clinicID int64, typeID, text string) (any, error) {
	if ctx == nil {
		return nil, errNoContext
	}
	if c == nil {
		return nil, errNoClient
	}
	if personID <= 0 || clinicID <= 0 || !validTypeID(typeID) || !validMessageText(text) {
		return nil, errInvalidToolArguments
	}
	body, err := json.Marshal(fallbackWriteBody{
		EContactType:    typeID,
		PatientPersonID: personID,
		ClinicID:        clinicID,
		Text:            text,
		FileIDs:         []int64{},
	})
	if err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "could not build the request")
	}
	resp, err := c.Do(ctx, tara.Request{
		Endpoint: fallbackEndpoint,
		Header:   portalJSONHeaders(),
		Body:     body,
	})
	if err != nil {
		code := tara.CodeOf(err)
		if code == tara.CodeBadRequest || code == tara.CodeBlocked {
			return nil, err
		}
		return nil, errFallbackDeliveryUnknown
	}
	if resp == nil {
		return nil, errFallbackDeliveryUnknown
	}
	switch {
	case resp.Status >= 200 && resp.Status < 300:
		if !validWriteAnswer(resp.Body) {
			return nil, errFallbackDeliveryUnknown
		}
		return service.Delivery{
			Status:    "sent",
			Operation: fallbackEndpoint,
		}, nil
	case resp.Status >= 400 && resp.Status < 500:
		return nil, errFallbackRefused
	default:
		return nil, errFallbackDeliveryUnknown
	}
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
// backslashes are skipped so a literal "\ud800" is not mistaken for an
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

// validateFallbackWriteBody enforces the exact body the fallback route accepts:
// {"eContactType": <valid type id>, "patientPersonId": <positive integer>,
// "clinicId": <positive integer>, "text": <nonblank UTF-8 text up to 8 KiB>,
// "fileIds": [], "aiQuestionnaireId": null, "sickLeaveType": null} with no
// other keys, duplicates or coerced types.
func validateFallbackWriteBody(body []byte) error {
	if !utf8.Valid(body) {
		return errFallbackBody
	}
	if hasDuplicateJSONKeys(body) {
		return errFallbackBody
	}
	doc, ok := decodeJSONObject(body)
	if !ok || len(doc) != 7 {
		return errFallbackBody
	}
	contactType, ok := requiredJSONString(doc, "eContactType")
	if !ok || !validTypeID(contactType) {
		return errFallbackBody
	}
	personID, ok := requiredJSONInteger(doc, "patientPersonId")
	if !ok || personID <= 0 {
		return errFallbackBody
	}
	clinicID, ok := requiredJSONInteger(doc, "clinicId")
	if !ok || clinicID <= 0 {
		return errFallbackBody
	}
	text, ok := requiredJSONString(doc, "text")
	if !ok || !validMessageText(text) {
		return errFallbackBody
	}
	filesRaw, ok := doc["fileIds"]
	if !ok {
		return errFallbackBody
	}
	entries, ok := decodeJSONArray(filesRaw)
	if !ok || len(entries) != 0 {
		return errFallbackBody
	}
	for _, key := range []string{"aiQuestionnaireId", "sickLeaveType"} {
		raw, ok := doc[key]
		if !ok || !isJSONNull(raw) {
			return errFallbackBody
		}
	}
	return nil
}

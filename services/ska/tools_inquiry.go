package ska

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	inquiryToolName = "send_inquiry"

	actionInquiry  = "inquiry"
	actionReply    = "reply"
	maxFreeSubject = 100
)

const sendInquiryDescription = "Previews or sends a Sotsiaalkindlustusamet inquiry. " +
	"No subject or reply_to_id returns subject and domain choices. " +
	"New: text with subject_id, or free subject (max 100 chars) and domain. " +
	"Reply: text and reply_to_id (optional page). " +
	"The broker limits encoded body and preview answer to 64 KiB each; text is never shortened. " +
	"Send needs confirm:true and confirmation_id; unclear result is never repeated."

const sendInquiryInputSchema = `{
	"type": "object",
	"properties": {
		"text": {
			"type": "string",
			"description": "Message text to send; whitespace-only text is refused. The broker limits the encoded request body and the preview answer to 64 KiB each; text is never shortened."
		},
		"reply_to_id": {
			"type": "string",
			"description": "Inbox entry id from the inbox tool to reply to. Mutually exclusive with subject_id, subject and domain."
		},
		"subject_id": {
			"type": "string",
			"description": "Subject id from the choices list for a new inquiry. Mutually exclusive with subject and reply_to_id; a supplied domain must be its domain."
		},
		"subject": {
			"type": "string",
			"description": "Free-text subject for a new inquiry, up to 100 characters, with a domain from choices. Mutually exclusive with subject_id and reply_to_id."
		},
		"domain": {
			"type": "string",
			"description": "Domain from the choices list for a new inquiry. Required for a free subject; for subject_id it must match that subject."
		},
		"page": {
			"type": "integer",
			"minimum": 0,
			"description": "Zero-based inbox page to search for reply_to_id; the default is 0, the first page."
		}
	},
	"additionalProperties": false
}`

const sendInquiryOutputSchema = `{
	"type": "object",
	"properties": {
		"status": {"type": "string"},
		"state": {"type": "object"},
		"subjects": {
			"type": "array",
			"items": {
				"type": "object",
				"properties": {
					"id": {"type": "string"},
					"domain": {"type": "string"},
					"name": {
						"type": "object",
						"properties": {
							"et": {"type": "string"},
							"en": {"type": "string"},
							"ru": {"type": "string"}
						}
					},
					"description": {
						"type": "object",
						"properties": {
							"et": {"type": "string"},
							"en": {"type": "string"},
							"ru": {"type": "string"}
						}
					}
				}
			}
		},
		"domains": {"type": "array", "items": {"type": "string"}},
		"action": {"type": "string"},
		"domain": {"type": "string"},
		"subject_id": {"type": "string"},
		"subject_name": {"type": "string"},
		"subject": {"type": "string"},
		"inquiry_id": {"type": "string"},
		"inquiry_subject": {"type": "string"},
		"received_at": {"type": "string"},
		"text": {"type": "string"}
	}
}`

var (
	errPortalUnknown = tara.Errf(tara.CodeDeliveryUnknown, "%s", tara.PortalUnknownMessage)
)

type sendInquiryArgs struct {
	Text      *string `json:"text"`
	ReplyToID *string `json:"reply_to_id"`
	SubjectID *string `json:"subject_id"`
	Subject   *string `json:"subject"`
	Domain    *string `json:"domain"`
	Page      *int    `json:"page"`
}

type inquiryMode uint8

const (
	modeChoices inquiryMode = iota + 1
	modeNew
	modeReply
)

type localizedText struct {
	ET string `json:"et"`
	EN string `json:"en"`
	RU string `json:"ru"`
}

type messageSubject struct {
	ID          string         `json:"id"`
	Domain      string         `json:"domain"`
	Name        localizedText  `json:"name"`
	Description *localizedText `json:"description,omitempty"`
}

type inquiryChoices struct {
	Subjects []messageSubject `json:"subjects"`
	Domains  []string         `json:"domains"`
}

type sendInquiryPreview struct {
	Action         string `json:"action"`
	Domain         string `json:"domain,omitempty"`
	SubjectID      string `json:"subject_id,omitempty"`
	SubjectName    string `json:"subject_name,omitempty"`
	Subject        string `json:"subject,omitempty"`
	InquiryID      string `json:"inquiry_id,omitempty"`
	InquirySubject string `json:"inquiry_subject,omitempty"`
	ReceivedAt     string `json:"received_at,omitempty"`
	Text           string `json:"text"`
}

type inquiryState struct {
	Kind           string          `json:"kind"`
	Domain         string          `json:"domain,omitempty"`
	SubjectID      string          `json:"subject_id,omitempty"`
	Subject        string          `json:"subject,omitempty"`
	Chosen         *messageSubject `json:"chosen,omitempty"`
	InquiryID      string          `json:"inquiry_id,omitempty"`
	InquirySubject string          `json:"inquiry_subject,omitempty"`
	ReceivedAt     string          `json:"received_at,omitempty"`
	Read           bool            `json:"read,omitempty"`
}

type newInquiryBody struct {
	Content   string  `json:"content"`
	Domain    string  `json:"domain"`
	SubjectID *string `json:"subjectId"`
	Subject   *string `json:"subject"`
}

type replyInquiryBody struct {
	Content string `json:"content"`
}

type inquiryEntry struct {
	ID         string
	Subject    string
	ReceivedAt string
	Read       bool
}

func (s *Service) sendInquiryTool() service.Tool {
	return service.Tool{
		Name:         inquiryToolName,
		Description:  sendInquiryDescription,
		InputSchema:  json.RawMessage(sendInquiryInputSchema),
		OutputSchema: json.RawMessage(sendInquiryOutputSchema),
		Write:        true,
		Confirmed:    true,
		Actions:      []string{"preview", actionInquiry, actionReply},
		Handler:      s.handleSendInquiry,
		Dispatch:     s.dispatchSendInquiry,
	}
}

func parseSendInquiryArgs(args json.RawMessage) (sendInquiryArgs, inquiryMode, error) {
	var in sendInquiryArgs
	if !utf8.Valid(args) {
		return in, 0, errInvalidArguments
	}
	if err := service.DecodeArgs(args, &in); err != nil {
		return in, 0, err
	}
	hasSubject := in.SubjectID != nil || in.Subject != nil
	hasReply := in.ReplyToID != nil
	if hasSubject && hasReply {
		return in, 0, errInvalidArguments
	}
	if in.SubjectID != nil && in.Subject != nil {
		return in, 0, errInvalidArguments
	}
	if !hasSubject && !hasReply {
		return in, modeChoices, nil
	}
	if in.Text == nil || !utf8.ValidString(*in.Text) || strings.TrimSpace(*in.Text) == "" {
		return in, 0, errInvalidArguments
	}
	if hasReply {
		if *in.ReplyToID == "" || strings.TrimSpace(*in.ReplyToID) == "" {
			return in, 0, errInvalidArguments
		}
		if in.Domain != nil {
			return in, 0, errInvalidArguments
		}
		if in.Page != nil && *in.Page < 0 {
			return in, 0, errInvalidArguments
		}
		return in, modeReply, nil
	}
	if in.Page != nil {
		return in, 0, errInvalidArguments
	}
	if in.Domain != nil && *in.Domain == "" {
		return in, 0, errInvalidArguments
	}
	if in.SubjectID != nil {
		if *in.SubjectID == "" || strings.TrimSpace(*in.SubjectID) == "" {
			return in, 0, errInvalidArguments
		}
		return in, modeNew, nil
	}
	if !utf8.ValidString(*in.Subject) || strings.TrimSpace(*in.Subject) == "" ||
		utf8.RuneCountInString(*in.Subject) > maxFreeSubject {
		return in, 0, errInvalidArguments
	}
	if in.Domain == nil {
		return in, 0, errInvalidArguments
	}
	return in, modeNew, nil
}

func (s *Service) handleSendInquiry(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	in, mode, err := parseSendInquiryArgs(args)
	if err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	op.Prepared = nil
	switch mode {
	case modeChoices:
		subjects, err := fetchMessageSubjects(ctx, op.Client)
		if err != nil {
			return nil, err
		}
		return service.Choices{Choices: buildInquiryChoices(subjects)}, nil
	case modeNew:
		subjects, err := fetchMessageSubjects(ctx, op.Client)
		if err != nil {
			return nil, err
		}
		preview, state, err := previewNewInquiry(in, subjects)
		if err != nil {
			return nil, err
		}
		if in.SubjectID != nil && in.Domain == nil {
			op.Prepared = preview.Domain
		}
		op.Action = actionInquiry
		return service.Preview{Preview: preview, State: state}, nil
	case modeReply:
		page := 0
		if in.Page != nil {
			page = *in.Page
		}
		entries, err := fetchInquiryPage(ctx, op.Client, page)
		if err != nil {
			return nil, err
		}
		preview, state, err := previewInquiryReply(in, entries)
		if err != nil {
			return nil, err
		}
		op.Action = actionReply
		return service.Preview{Preview: preview, State: state}, nil
	default:
		return nil, errInvalidArguments
	}
}

func (s *Service) dispatchSendInquiry(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	in, mode, err := parseSendInquiryArgs(args)
	if err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	var (
		endpoint string
		pathArgs map[string]string
		body     []byte
		action   string
	)
	switch mode {
	case modeNew:
		domain := ""
		if in.Domain != nil {
			domain = *in.Domain
		}
		subjectID, subject := in.SubjectID, in.Subject
		if subjectID != nil && domain == "" {
			prepared, ok := op.Prepared.(string)
			if !ok || prepared == "" {
				return nil, errInvalidArguments
			}
			domain = prepared
		}
		if domain == "" || (subjectID == nil && subject == nil) {
			return nil, errInvalidArguments
		}
		var sid, sub *string
		if subjectID != nil {
			value := *subjectID
			sid = &value
		} else {
			value := *subject
			sub = &value
		}
		body, err = json.Marshal(newInquiryBody{
			Content:   *in.Text,
			Domain:    domain,
			SubjectID: sid,
			Subject:   sub,
		})
		endpoint = "inquiry_new"
		action = actionInquiry
	case modeReply:
		body, err = json.Marshal(replyInquiryBody{Content: *in.Text})
		endpoint = "inquiry_reply"
		pathArgs = map[string]string{"id": *in.ReplyToID}
		action = actionReply
	default:
		return nil, errInvalidArguments
	}
	if err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "could not build the request")
	}
	op.Action = action
	resp, err := op.Client.Do(ctx, tara.Request{
		Endpoint: endpoint,
		PathArgs: pathArgs,
		Header:   http.Header{"Accept": []string{acceptJSON}},
		Body:     body,
	})
	if err != nil {
		switch tara.CodeOf(err) {
		case tara.CodeBadRequest, tara.CodeNotConnected, tara.CodeDenied, tara.CodeTimeout:
			return nil, err
		default:
			return nil, errPortalUnknown
		}
	}
	if resp == nil {
		return nil, errPortalUnknown
	}
	switch {
	case resp.Status >= 200 && resp.Status < 300:
		return service.WriteResult{Status: "accepted"}, nil
	case resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden:
		return nil, tara.ErrMaybeExpired
	case resp.Status >= 400 && resp.Status < 500:
		return nil, tara.Errf(tara.CodeResourceDenied, "the portal refused this request")
	default:
		return nil, errPortalUnknown
	}
}

func previewNewInquiry(in sendInquiryArgs, subjects []messageSubject) (sendInquiryPreview, []byte, error) {
	domain := ""
	if in.Domain != nil {
		domain = *in.Domain
	}
	if in.SubjectID != nil {
		found, ok := findMessageSubject(subjects, *in.SubjectID)
		if !ok {
			return sendInquiryPreview{}, nil, errInvalidArguments
		}
		if domain != "" && domain != found.Domain {
			return sendInquiryPreview{}, nil, errInvalidArguments
		}
		preview := sendInquiryPreview{
			Action:      "new_inquiry",
			Domain:      found.Domain,
			SubjectID:   found.ID,
			SubjectName: filterText(displayName(found.Name)),
			Text:        *in.Text,
		}
		chosen := found
		state, err := json.Marshal(inquiryState{
			Kind:      "subject_id",
			Domain:    found.Domain,
			SubjectID: found.ID,
			Chosen:    &chosen,
		})
		if err != nil {
			return sendInquiryPreview{}, nil, tara.Errf(tara.CodeUpstream, "result does not marshal")
		}
		return preview, state, nil
	}
	if domain == "" || !hasInquiryDomain(subjects, domain) {
		return sendInquiryPreview{}, nil, errInvalidArguments
	}
	preview := sendInquiryPreview{
		Action:  "new_inquiry",
		Domain:  domain,
		Subject: *in.Subject,
		Text:    *in.Text,
	}
	state, err := json.Marshal(inquiryState{
		Kind:    "subject",
		Domain:  domain,
		Subject: *in.Subject,
	})
	if err != nil {
		return sendInquiryPreview{}, nil, tara.Errf(tara.CodeUpstream, "result does not marshal")
	}
	return preview, state, nil
}

func previewInquiryReply(in sendInquiryArgs, entries []inquiryEntry) (sendInquiryPreview, []byte, error) {
	var found *inquiryEntry
	for i := range entries {
		if entries[i].ID != *in.ReplyToID {
			continue
		}
		if found != nil {
			return sendInquiryPreview{}, nil, errInvalidArguments
		}
		found = &entries[i]
	}
	if found == nil {
		return sendInquiryPreview{}, nil, errInvalidArguments
	}
	preview := sendInquiryPreview{
		Action:         "reply",
		InquiryID:      found.ID,
		InquirySubject: filterText(found.Subject),
		ReceivedAt:     found.ReceivedAt,
		Text:           *in.Text,
	}
	state, err := json.Marshal(inquiryState{
		Kind:           "reply",
		InquiryID:      found.ID,
		InquirySubject: found.Subject,
		ReceivedAt:     found.ReceivedAt,
		Read:           found.Read,
	})
	if err != nil {
		return sendInquiryPreview{}, nil, tara.Errf(tara.CodeUpstream, "result does not marshal")
	}
	return preview, state, nil
}

func fetchMessageSubjects(ctx context.Context, c tara.Client) ([]messageSubject, error) {
	resp, err := doGet(ctx, c, "message_subjects", nil)
	if err != nil {
		return nil, err
	}
	switch resp.Status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, tara.ErrMaybeExpired
	case http.StatusNotFound:
		return nil, tara.Errf(tara.CodeResourceDenied, "not found")
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, tara.Errf(tara.CodeUpstream, "unexpected status %d", resp.Status)
	}
	return parseMessageSubjects(resp.Body)
}

func parseMessageSubjects(body []byte) ([]messageSubject, error) {
	rawList, err := decodeJSONArray(body)
	if err != nil {
		return nil, errUnreadableAnswer
	}
	out := make([]messageSubject, 0, len(rawList))
	seen := make(map[string]bool, len(rawList))
	for _, raw := range rawList {
		obj, err := decodeJSONObject(raw)
		if err != nil {
			return nil, errUnreadableAnswer
		}
		idRaw, okID := obj["id"]
		domainRaw, okDomain := obj["domain"]
		nameRaw, okName := obj["name"]
		descRaw, okDesc := obj["description"]
		if !okID || !okDomain || !okName {
			return nil, errUnreadableAnswer
		}
		id, ok := jsonStringValue(idRaw)
		if !ok || strings.TrimSpace(id) == "" {
			return nil, errUnreadableAnswer
		}
		domain, ok := jsonStringValue(domainRaw)
		if !ok || strings.TrimSpace(domain) == "" {
			return nil, errUnreadableAnswer
		}
		name, ok := parseLocalizedText(nameRaw)
		if !ok {
			return nil, errUnreadableAnswer
		}
		subject := messageSubject{ID: id, Domain: domain, Name: name}
		if okDesc {
			description, ok := parseLocalizedText(descRaw)
			if !ok {
				return nil, errUnreadableAnswer
			}
			subject.Description = &description
		}
		if seen[id] {
			return nil, errUnreadableAnswer
		}
		seen[id] = true
		out = append(out, subject)
	}
	return out, nil
}

func parseLocalizedText(raw json.RawMessage) (localizedText, bool) {
	obj, err := decodeJSONObject(raw)
	if err != nil {
		return localizedText{}, false
	}
	etRaw, okET := obj["et"]
	enRaw, okEN := obj["en"]
	ruRaw, okRU := obj["ru"]
	if !okET || !okEN || !okRU {
		return localizedText{}, false
	}
	et, okET := jsonStringValue(etRaw)
	en, okEN := jsonStringValue(enRaw)
	ru, okRU := jsonStringValue(ruRaw)
	if !okET || !okEN || !okRU {
		return localizedText{}, false
	}
	return localizedText{ET: et, EN: en, RU: ru}, true
}

func jsonStringValue(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var value string
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return "", false
	}
	return value, true
}

func buildInquiryChoices(subjects []messageSubject) inquiryChoices {
	out := inquiryChoices{
		Subjects: make([]messageSubject, 0, len(subjects)),
		Domains:  make([]string, 0),
	}
	seenDomain := make(map[string]bool)
	for _, subject := range subjects {
		choice := messageSubject{
			ID:     subject.ID,
			Domain: subject.Domain,
			Name: localizedText{
				ET: filterText(subject.Name.ET),
				EN: filterText(subject.Name.EN),
				RU: filterText(subject.Name.RU),
			},
		}
		if subject.Description != nil {
			choice.Description = &localizedText{
				ET: filterText(subject.Description.ET),
				EN: filterText(subject.Description.EN),
				RU: filterText(subject.Description.RU),
			}
		}
		out.Subjects = append(out.Subjects, choice)
		if !seenDomain[subject.Domain] {
			seenDomain[subject.Domain] = true
			out.Domains = append(out.Domains, subject.Domain)
		}
	}
	return out
}

func findMessageSubject(subjects []messageSubject, id string) (messageSubject, bool) {
	for _, subject := range subjects {
		if subject.ID == id {
			return subject, true
		}
	}
	return messageSubject{}, false
}

func hasInquiryDomain(subjects []messageSubject, domain string) bool {
	for _, subject := range subjects {
		if subject.Domain == domain {
			return true
		}
	}
	return false
}

func displayName(name localizedText) string {
	for _, value := range []string{name.ET, name.EN, name.RU} {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func fetchInquiryPage(ctx context.Context, c tara.Client, page int) ([]inquiryEntry, error) {
	q := url.Values{
		"page": []string{strconv.Itoa(page)},
		"size": []string{strconv.Itoa(inboxPageSize)},
	}
	var doc map[string]json.RawMessage
	if err := fetchJSON(ctx, c, "inquiry_inbox", nil, q, &doc); err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, errUnreadableAnswer
	}
	rawItems, ok := doc["items"]
	if !ok {
		return nil, errUnreadableAnswer
	}
	list, err := decodeJSONArray(rawItems)
	if err != nil {
		return nil, errUnreadableAnswer
	}
	entries := make([]inquiryEntry, 0, len(list))
	for _, raw := range list {
		entry, err := parseInquiryEntry(raw)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func parseInquiryEntry(raw json.RawMessage) (inquiryEntry, error) {
	if _, err := projectInquiry(raw); err != nil {
		return inquiryEntry{}, err
	}
	obj, err := decodeJSONObject(raw)
	if err != nil {
		return inquiryEntry{}, errUnreadableAnswer
	}
	id, ok := rawInquiryID(obj["id"])
	if !ok {
		return inquiryEntry{}, errUnreadableAnswer
	}
	subject, ok := jsonStringValue(obj["subject"])
	if !ok {
		return inquiryEntry{}, errUnreadableAnswer
	}
	receivedAt, ok := jsonStringValue(obj["receivedAt"])
	if !ok {
		return inquiryEntry{}, errUnreadableAnswer
	}
	var read bool
	if err := json.Unmarshal(obj["read"], &read); err != nil {
		return inquiryEntry{}, errUnreadableAnswer
	}
	return inquiryEntry{
		ID:         id,
		Subject:    subject,
		ReceivedAt: inboxTime(receivedAt),
		Read:       read,
	}, nil
}

func rawInquiryID(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", false
	}
	if trimmed[0] == '"' {
		return jsonStringValue(trimmed)
	}
	var number json.Number
	if err := json.Unmarshal(trimmed, &number); err != nil {
		return "", false
	}
	value := number.String()
	return value, value != ""
}

func decodeExactInquiryFields(body []byte, names ...string) (map[string]json.RawMessage, error) {
	if !utf8.Valid(body) {
		return nil, errors.New("invalid json")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("not an object")
	}
	allowed := make(map[string]bool, len(names))
	for _, name := range names {
		allowed[name] = true
	}
	fields := make(map[string]json.RawMessage, len(names))
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := tok.(string)
		if !ok || !allowed[key] {
			return nil, errors.New("unexpected key")
		}
		if _, dup := fields[key]; dup {
			return nil, errors.New("duplicate key")
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		fields[key] = raw
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(body[dec.InputOffset():])) != 0 {
		return nil, errors.New("trailing data")
	}
	if len(fields) != len(names) {
		return nil, errors.New("missing key")
	}
	return fields, nil
}

func validInquiryContent(raw json.RawMessage) (string, bool) {
	content, ok := jsonStringValue(raw)
	if !ok || !utf8.ValidString(content) || strings.TrimSpace(content) == "" {
		return "", false
	}
	return content, true
}

func validateNewInquiryBody(body []byte) error {
	fields, err := decodeExactInquiryFields(body, "content", "domain", "subjectId", "subject")
	if err != nil {
		return err
	}
	if _, ok := validInquiryContent(fields["content"]); !ok {
		return errors.New("bad content")
	}
	domain, ok := jsonStringValue(fields["domain"])
	if !ok || strings.TrimSpace(domain) == "" {
		return errors.New("bad domain")
	}
	subjectID, subjectIDNull, err := nullableInquiryString(fields["subjectId"])
	if err != nil {
		return err
	}
	subject, subjectNull, err := nullableInquiryString(fields["subject"])
	if err != nil {
		return err
	}
	if subjectIDNull == subjectNull {
		return errors.New("need exactly one subject form")
	}
	if !subjectIDNull {
		if strings.TrimSpace(subjectID) == "" {
			return errors.New("empty subject id")
		}
	}
	if !subjectNull {
		if strings.TrimSpace(subject) == "" || utf8.RuneCountInString(subject) > maxFreeSubject {
			return errors.New("bad subject")
		}
	}
	return nil
}

func nullableInquiryString(raw json.RawMessage) (value string, isNull bool, err error) {
	trimmed := bytes.TrimSpace(raw)
	if bytes.Equal(trimmed, []byte("null")) {
		return "", true, nil
	}
	value, ok := jsonStringValue(trimmed)
	if !ok {
		return "", false, errors.New("bad string")
	}
	return value, false, nil
}

func validateReplyInquiryBody(body []byte) error {
	fields, err := decodeExactInquiryFields(body, "content")
	if err != nil {
		return err
	}
	if _, ok := validInquiryContent(fields["content"]); !ok {
		return errors.New("bad content")
	}
	return nil
}

package perearst24

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	defaultTimelineLimit = 10
	maxTimelineLimit     = 25
)

var (
	errTimelineInconsistent = tara.Errf(tara.CodeUpstream, "inconsistent answer")
	errTimelineItemTooLarge = tara.Errf(tara.CodeUpstream, "item too large")
)

// conversationArgs are the closed arguments of the conversation tool.
type conversationArgs struct {
	ConversationID string `json:"conversation_id"`
	Limit          *int   `json:"limit"`
	Offset         *int   `json:"offset"`
}

// timelineFileItem is the safe projection of one attachment. The portal's url
// is parsed only to validate its JSON type and is never kept or requested.
type timelineFileItem struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	MimeType   string  `json:"mimeType"`
	Pending    bool    `json:"pending"`
	ScanResult *string `json:"scanResult"`
}

// timelinePointItem is one whole message in the portal's own order.
type timelinePointItem struct {
	Type      string             `json:"type"`
	Text      string             `json:"text"`
	Sender    string             `json:"sender"`
	CreatedAt string             `json:"createdAt"`
	Files     []timelineFileItem `json:"files"`
}

// conversationResult preserves the validated contact fields and returns the
// section 7 whole-message page envelope. ActionableActionID is omitted unless
// the latest action is a verified awaiting clinic inquiry of this contact.
type conversationResult struct {
	ID                 string              `json:"id"`
	ClinicID           string              `json:"clinicId"`
	ClinicName         string              `json:"clinicName"`
	Status             string              `json:"status"`
	Type               string              `json:"type"`
	Flow               string              `json:"flow"`
	CreatedAt          string              `json:"createdAt"`
	WaitingFor         *string             `json:"waitingFor"`
	WaitsForPatient    bool                `json:"waits_for_patient"`
	ActionableActionID string              `json:"actionable_action_id,omitempty"`
	Items              []timelinePointItem `json:"items"`
	Total              int                 `json:"total"`
	Offset             int                 `json:"offset"`
	Complete           bool                `json:"complete"`
	NextOffset         *int                `json:"next_offset,omitempty"`
}

// timelineContact is the eContact part of a timeline answer, validated
// against the verified membership record.
type timelineContact struct {
	Status     string
	Type       string
	ClinicName string
	WaitingFor *string
	Flow       string
	CreatedAt  string
}

// timelineAnswer is one parsed and membership-validated timeline.
type timelineAnswer struct {
	Points         []timelinePointItem
	LatestActionID int64
}

// handleConversation reads one verified conversation's timeline. Membership
// is proved from the owner's list before the timeline request is made.
func (s *Service) handleConversation(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in conversationArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	limit := defaultTimelineLimit
	if in.Limit != nil {
		limit = *in.Limit
	}
	offset := 0
	if in.Offset != nil {
		offset = *in.Offset
	}
	if limit < 1 || limit > maxTimelineLimit || offset < 0 {
		return nil, errInvalidToolArguments
	}
	if _, err := parseContactID(in.ConversationID); err != nil {
		return nil, err
	}
	ct, err := s.memberContact(ctx, op, in.ConversationID)
	if err != nil {
		return nil, err
	}
	answer, err := fetchTimeline(ctx, op.Client, ct)
	if err != nil {
		return nil, err
	}
	result, err := buildConversationResult(ct, answer.Points,
		actionableActionID(ct, answer.LatestActionID), offset, limit)
	if err != nil {
		return nil, err
	}
	if err := service.CheckSize(result); err != nil {
		return nil, err
	}
	return result, nil
}

// fetchTimeline reads GET /e-contacts/{id}/timeline for a verified member
// conversation. A 401 or 403 is a possibly expired session; every other
// non-2xx is a fixed upstream or membership failure.
func fetchTimeline(ctx context.Context, c tara.Client, ct contact) (timelineAnswer, error) {
	if ctx == nil {
		return timelineAnswer{}, errNoContext
	}
	if c == nil {
		return timelineAnswer{}, errNoClient
	}
	if ct.ID <= 0 {
		return timelineAnswer{}, errInvalidToolArguments
	}
	resp, err := c.Do(ctx, tara.Request{
		Endpoint: "timeline",
		PathArgs: map[string]string{"id": strconv.FormatInt(ct.ID, 10)},
		Header:   portalJSONHeaders(),
	})
	if err != nil {
		return timelineAnswer{}, err
	}
	if resp == nil {
		return timelineAnswer{}, errNoResponse
	}
	switch status := resp.Status; {
	case status >= 200 && status < 300:
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return timelineAnswer{}, tara.ErrMaybeExpired
	case status == http.StatusNotFound:
		return timelineAnswer{}, errContactNotFound
	case status == http.StatusTooManyRequests:
		return timelineAnswer{}, tara.Errf(tara.CodeUpstream, "rate limited")
	default:
		return timelineAnswer{}, tara.Errf(tara.CodeUpstream, "unexpected status %d", status)
	}
	return parseTimelineAnswer(resp.Body, ct)
}

// parseTimelineAnswer decodes the timeline strictly, keeps the point order and
// validates the answer's eContact against the verified membership record. No
// portal text, URL or personal value enters an error.
func parseTimelineAnswer(body []byte, membership contact) (timelineAnswer, error) {
	if hasDuplicateJSONKeys(body) {
		return timelineAnswer{}, errContactsAmbiguous
	}
	var top map[string]json.RawMessage
	if err := service.DecodeOne(body, &top); err != nil || top == nil {
		return timelineAnswer{}, errUnreadableAnswer
	}
	contactRaw, ok := top["eContact"]
	if !ok {
		return timelineAnswer{}, errUnreadableAnswer
	}
	answerContact, err := parseTimelineContact(contactRaw)
	if err != nil {
		return timelineAnswer{}, err
	}
	if !timelineContactMatches(membership, answerContact) {
		return timelineAnswer{}, errTimelineInconsistent
	}
	pointsRaw, ok := top["timelinePoints"]
	if !ok {
		return timelineAnswer{}, errUnreadableAnswer
	}
	entries, ok := decodeJSONArray(pointsRaw)
	if !ok {
		return timelineAnswer{}, errUnreadableAnswer
	}
	points := make([]timelinePointItem, 0, len(entries))
	for _, entry := range entries {
		point, err := parseTimelinePoint(entry)
		if err != nil {
			return timelineAnswer{}, err
		}
		points = append(points, point)
	}
	actionRaw, ok := top["latestAction"]
	if !ok {
		return timelineAnswer{}, errUnreadableAnswer
	}
	actionDoc, ok := decodeJSONObject(actionRaw)
	if !ok {
		return timelineAnswer{}, errUnreadableAnswer
	}
	actionID, ok := requiredJSONInteger(actionDoc, "id")
	if !ok || actionID <= 0 {
		return timelineAnswer{}, errUnreadableAnswer
	}
	return timelineAnswer{Points: points, LatestActionID: actionID}, nil
}

func parseTimelineContact(raw json.RawMessage) (timelineContact, error) {
	doc, ok := decodeJSONObject(raw)
	if !ok {
		return timelineContact{}, errUnreadableAnswer
	}
	var out timelineContact
	if out.Status, ok = requiredJSONString(doc, "status"); !ok {
		return timelineContact{}, errUnreadableAnswer
	}
	if out.Status != "SUBMITTED" && out.Status != "COMPLETED" {
		return timelineContact{}, errUnreadableAnswer
	}
	if out.Type, ok = requiredJSONString(doc, "type"); !ok || strings.TrimSpace(out.Type) == "" {
		return timelineContact{}, errUnreadableAnswer
	}
	if out.ClinicName, ok = requiredJSONString(doc, "clinicName"); !ok {
		return timelineContact{}, errUnreadableAnswer
	}
	if out.WaitingFor, ok = nullableStringOptionalIf(doc, "waitingFor", out.Status == "COMPLETED"); !ok {
		return timelineContact{}, errUnreadableAnswer
	}
	if out.WaitingFor != nil && *out.WaitingFor != "PATIENT" {
		return timelineContact{}, errUnreadableAnswer
	}
	if out.Flow, ok = requiredJSONString(doc, "flow"); !ok || strings.TrimSpace(out.Flow) == "" {
		return timelineContact{}, errUnreadableAnswer
	}
	closeRaw, ok := doc["canClose"]
	if !ok {
		return timelineContact{}, errUnreadableAnswer
	}
	if _, ok := decodeJSONBool(closeRaw); !ok {
		return timelineContact{}, errUnreadableAnswer
	}
	createdRaw, ok := requiredJSONString(doc, "createdAt")
	if !ok {
		return timelineContact{}, errUnreadableAnswer
	}
	if _, err := time.Parse(time.RFC3339Nano, createdRaw); err != nil {
		return timelineContact{}, errUnreadableAnswer
	}
	out.CreatedAt = createdRaw
	creatorRaw, ok := doc["creator"]
	if !ok || !validContactCreator(creatorRaw) {
		return timelineContact{}, errUnreadableAnswer
	}
	return out, nil
}

// timelineContactMatches verifies that the timeline's eContact describes the
// same verified conversation as the membership list entry.
func timelineContactMatches(membership contact, answer timelineContact) bool {
	if membership.Status != answer.Status ||
		membership.Type != answer.Type ||
		membership.ClinicName != answer.ClinicName ||
		membership.Flow != answer.Flow ||
		membership.CreatedAt != answer.CreatedAt {
		return false
	}
	if (membership.WaitingFor == nil) != (answer.WaitingFor == nil) {
		return false
	}
	if membership.WaitingFor != nil && *membership.WaitingFor != *answer.WaitingFor {
		return false
	}
	return true
}

func parseTimelinePoint(raw json.RawMessage) (timelinePointItem, error) {
	doc, ok := decodeJSONObject(raw)
	if !ok {
		return timelinePointItem{}, errUnreadableAnswer
	}
	var out timelinePointItem
	if out.Type, ok = requiredJSONString(doc, "type"); !ok {
		return timelinePointItem{}, errUnreadableAnswer
	}
	if out.Type != "PATIENT" && out.Type != "CLINIC" {
		return timelinePointItem{}, errUnreadableAnswer
	}
	// The live portal omits text on some points (measured 2026-12-20).
	if _, present := doc["text"]; present {
		if out.Text, ok = requiredJSONString(doc, "text"); !ok {
			return timelinePointItem{}, errUnreadableAnswer
		}
	}
	actorRaw, ok := doc["actorName"]
	actorName := ""
	if ok && !isJSONNull(actorRaw) {
		if actorName, ok = decodeJSONString(actorRaw); !ok {
			return timelinePointItem{}, errUnreadableAnswer
		}
	}
	creatorRaw, ok := doc["creator"]
	if !ok {
		return timelinePointItem{}, errUnreadableAnswer
	}
	creatorName, ok := creatorDisplayName(creatorRaw)
	if !ok {
		return timelinePointItem{}, errUnreadableAnswer
	}
	out.Sender = strings.TrimSpace(actorName)
	if out.Sender == "" {
		out.Sender = creatorName
	}
	if out.Sender == "" {
		return timelinePointItem{}, errUnreadableAnswer
	}
	createdRaw, ok := requiredJSONString(doc, "createdAt")
	if !ok {
		return timelinePointItem{}, errUnreadableAnswer
	}
	if _, err := time.Parse(time.RFC3339Nano, createdRaw); err != nil {
		return timelinePointItem{}, errUnreadableAnswer
	}
	out.CreatedAt = createdRaw
	filesRaw, ok := doc["files"]
	if !ok {
		// Most live points carry no files key at all (measured 2026-12-20).
		filesRaw = json.RawMessage("[]")
	}
	fileEntries, ok := decodeJSONArray(filesRaw)
	if !ok {
		return timelinePointItem{}, errUnreadableAnswer
	}
	out.Files = make([]timelineFileItem, 0, len(fileEntries))
	for _, fileRaw := range fileEntries {
		file, err := parseTimelineFile(fileRaw)
		if err != nil {
			return timelinePointItem{}, err
		}
		out.Files = append(out.Files, file)
	}
	return out, nil
}

// creatorDisplayName validates and joins the creator object's name parts.
func creatorDisplayName(raw json.RawMessage) (string, bool) {
	doc, ok := decodeJSONObject(raw)
	if !ok {
		return "", false
	}
	first, ok := requiredJSONString(doc, "firstName")
	if !ok {
		return "", false
	}
	surname, ok := requiredJSONString(doc, "surname")
	if !ok {
		return "", false
	}
	first = strings.TrimSpace(first)
	surname = strings.TrimSpace(surname)
	switch {
	case first == "":
		return surname, true
	case surname == "":
		return first, true
	default:
		return first + " " + surname, true
	}
}

func parseTimelineFile(raw json.RawMessage) (timelineFileItem, error) {
	doc, ok := decodeJSONObject(raw)
	if !ok {
		return timelineFileItem{}, errUnreadableAnswer
	}
	id, ok := requiredJSONInteger(doc, "id")
	if !ok || id <= 0 {
		return timelineFileItem{}, errUnreadableAnswer
	}
	name, ok := requiredJSONString(doc, "name")
	if !ok || strings.TrimSpace(name) == "" {
		return timelineFileItem{}, errUnreadableAnswer
	}
	mimeType, ok := requiredJSONString(doc, "mimeType")
	if !ok || strings.TrimSpace(mimeType) == "" {
		return timelineFileItem{}, errUnreadableAnswer
	}
	if urlRaw, present := doc["url"]; present && !isJSONNull(urlRaw) {
		// The URL is validated as a string and immediately discarded. It is
		// never projected, stored or followed.
		if _, ok := decodeJSONString(urlRaw); !ok {
			return timelineFileItem{}, errUnreadableAnswer
		}
	}
	pendingRaw, ok := doc["pending"]
	if !ok {
		return timelineFileItem{}, errUnreadableAnswer
	}
	pending, ok := decodeJSONBool(pendingRaw)
	if !ok {
		return timelineFileItem{}, errUnreadableAnswer
	}
	if _, ok := doc["scanResult"]; !ok {
		return timelineFileItem{}, errUnreadableAnswer
	}
	scan, ok := requiredNullableString(doc, "scanResult")
	if !ok {
		return timelineFileItem{}, errUnreadableAnswer
	}
	return timelineFileItem{
		ID:         strconv.FormatInt(id, 10),
		Name:       name,
		MimeType:   mimeType,
		Pending:    pending,
		ScanResult: scan,
	}, nil
}

// actionableActionID returns the latest action id only when it is one unique
// action of this verified contact, a clinic INQUIRY, and the contact waits for
// the patient. Everything else is omitted.
func actionableActionID(ct contact, latestActionID int64) *string {
	if ct.WaitingFor == nil || *ct.WaitingFor != "PATIENT" {
		return nil
	}
	var found *contactAction
	for i := range ct.Actions {
		if ct.Actions[i].ID != latestActionID {
			continue
		}
		if found != nil {
			return nil
		}
		found = &ct.Actions[i]
	}
	if found == nil || found.Type != "INQUIRY" || found.Party != "CLINIC" {
		return nil
	}
	id := strconv.FormatInt(latestActionID, 10)
	return &id
}

func conversationResultFor(ct contact, actionable *string, items []timelinePointItem,
	total, offset int, complete bool, nextOffset *int) conversationResult {
	var waiting *string
	if ct.WaitingFor != nil {
		value := *ct.WaitingFor
		waiting = &value
	}
	actionID := ""
	if actionable != nil {
		actionID = *actionable
	}
	if items == nil {
		items = []timelinePointItem{}
	}
	return conversationResult{
		ID:                 strconv.FormatInt(ct.ID, 10),
		ClinicID:           strconv.FormatInt(ct.ClinicID, 10),
		ClinicName:         ct.ClinicName,
		Status:             ct.Status,
		Type:               ct.Type,
		Flow:               ct.Flow,
		CreatedAt:          ct.CreatedAt,
		WaitingFor:         waiting,
		WaitsForPatient:    waiting != nil && *waiting == "PATIENT",
		ActionableActionID: actionID,
		Items:              items,
		Total:              total,
		Offset:             offset,
		Complete:           complete,
		NextOffset:         nextOffset,
	}
}

// buildConversationResult selects the largest whole-message prefix from offset
// that fits both limit and the result-size budget. A page with remaining
// messages carries next_offset, so continuation is always usable.
func buildConversationResult(ct contact, points []timelinePointItem, actionable *string,
	offset, limit int) (conversationResult, error) {
	if limit < 1 || limit > maxTimelineLimit {
		return conversationResult{}, errInvalidToolArguments
	}
	total := len(points)
	if offset < 0 || offset > total {
		return conversationResult{}, errOffsetOutOfRange
	}
	if offset == total {
		return conversationResultFor(ct, actionable, []timelinePointItem{}, total, offset, true, nil), nil
	}
	maxItems := total - offset
	if maxItems > limit {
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
		items := append([]timelinePointItem{}, points[offset:offset+length]...)
		candidate := conversationResultFor(ct, actionable, items, total, offset, complete, nextOffset)
		encoded, err := json.Marshal(candidate)
		if err != nil {
			return conversationResult{}, tara.Errf(tara.CodeUpstream, "result does not marshal")
		}
		if len(encoded) <= conversationResultBudget {
			return candidate, nil
		}
	}
	return conversationResult{}, errTimelineItemTooLarge
}

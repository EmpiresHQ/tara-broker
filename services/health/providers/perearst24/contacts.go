package perearst24

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// Contact paging bounds. Defaults and limits are fixed locally because the
// frozen T1 contract leaves the portal's own defaults unmeasured.
const (
	defaultContactPageSize = 20
	maxContactPageSize     = 100
	maxContactScanPages    = 32
)

// Fixed local failures of the membership and contact decoding. Their
// messages are ours and never repeat portal text, codes or names.
var (
	errMembershipDenied         = tara.Errf(tara.CodeResourceDenied, "resource denied")
	errContactNotFound          = tara.Errf(tara.CodeResourceDenied, "not found")
	errContactBlankID           = tara.Errf(tara.CodeBadRequest, "id must not be blank")
	errInvalidToolArguments     = tara.Errf(tara.CodeBadRequest, "invalid arguments")
	errOffsetOutOfRange         = tara.Errf(tara.CodeBadRequest, "offset out of range")
	errContactsAmbiguous        = tara.Errf(tara.CodeUpstream, "ambiguous answer")
	errContactScanLimit         = tara.Errf(tara.CodeUpstream, "result too large")
	errConversationItemTooLarge = tara.Errf(tara.CodeUpstream, "item too large")
)

// contactAction is one action of an e-contact. It is kept privately so a
// later thread or write check can correlate the latest action.
type contactAction struct {
	ID        int64
	Type      string
	Party     string
	Question  *string
	CreatedAt time.Time
}

// contact is one validated e-contact of the verified owner. Actions stay on
// the private value and are never projected into the list result.
type contact struct {
	ID          int64
	ClinicID    int64
	ClinicName  string
	PatientName string
	Status      string
	Type        string
	Flow        string
	CreatedAt   string
	CreatedTime time.Time
	WaitingFor  *string
	Actions     []contactAction
}

// memberContact looks up one conversation in the verified owner's bounded
// self-only membership set. It scans whole pages until a short page proves the
// end, refuses duplicates or an exhausted scan bound, and never matches a
// display name.
func (s *Service) memberContact(ctx context.Context, op *tara.Op, id string) (contact, error) {
	if err := service.CheckOp(op); err != nil {
		return contact{}, err
	}
	want, err := parseContactID(id)
	if err != nil {
		return contact{}, err
	}
	contacts, err := s.fetchAllContacts(ctx, op, maxContactPageSize)
	if err != nil {
		return contact{}, err
	}
	for _, ct := range contacts {
		if ct.ID == want {
			return ct, nil
		}
	}
	return contact{}, errContactNotFound
}

// parseContactID converts an MCP string identifier losslessly to the numeric
// wire identifier: a canonical positive decimal integer.
func parseContactID(raw string) (int64, error) {
	if strings.TrimSpace(raw) == "" {
		return 0, errContactBlankID
	}
	if raw != strings.TrimSpace(raw) {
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

// fetchAllContacts verifies the owner, scans every page from the measured
// base 0 in a bounded number of requests, rejects duplicate identifiers and
// returns the whole list sorted newest first before pagination.
func (s *Service) fetchAllContacts(ctx context.Context, op *tara.Op, size int) ([]contact, error) {
	if _, err := s.verifiedToolOwner(ctx, op); err != nil {
		return nil, err
	}
	seen := make(map[int64]bool)
	var all []contact
	for page := 0; page < maxContactScanPages; page++ {
		pageContacts, err := fetchContactPage(ctx, op.Client, page, size)
		if err != nil {
			return nil, err
		}
		for _, ct := range pageContacts {
			if seen[ct.ID] {
				return nil, errContactsAmbiguous
			}
			seen[ct.ID] = true
			all = append(all, ct)
		}
		if len(pageContacts) < size {
			sort.SliceStable(all, func(i, j int) bool {
				if !all[i].CreatedTime.Equal(all[j].CreatedTime) {
					return all[i].CreatedTime.After(all[j].CreatedTime)
				}
				return all[i].ID > all[j].ID
			})
			if all == nil {
				all = []contact{}
			}
			return all, nil
		}
	}
	return nil, errContactScanLimit
}

// portalJSONHeaders are the headers every portal request declares. Origin is
// added by the core for the endpoint's SendOrigin declaration.
func portalJSONHeaders() http.Header {
	return http.Header{
		"Accept":       []string{acceptJSON},
		"Content-Type": []string{contentTypeJSON},
	}
}

// fetchContactPage reads one GET /e-contacts page with the bound query and
// status table. A 401 or 403 is a possibly expired session; every other
// non-2xx is an upstream failure.
func fetchContactPage(ctx context.Context, c tara.Client, page, size int) ([]contact, error) {
	if ctx == nil {
		return nil, errNoContext
	}
	if c == nil {
		return nil, errNoClient
	}
	if page < 0 || size < 1 || size > maxContactPageSize {
		return nil, errInvalidToolArguments
	}
	q := url.Values{
		"size": []string{strconv.Itoa(size)},
		"page": []string{strconv.Itoa(page)},
	}
	resp, err := c.Do(ctx, tara.Request{
		Endpoint: "e-contacts",
		Query:    q,
		Header:   portalJSONHeaders(),
	})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errNoResponse
	}
	switch status := resp.Status; {
	case status >= 200 && status < 300:
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return nil, tara.ErrMaybeExpired
	case status == http.StatusNotFound:
		return nil, errContactNotFound
	case status == http.StatusTooManyRequests:
		return nil, tara.Errf(tara.CodeUpstream, "rate limited")
	default:
		return nil, tara.Errf(tara.CodeUpstream, "unexpected status %d", status)
	}
	return parseContactsPage(resp.Body, size)
}

// parseContactsPage decodes {eContacts:[...]} strictly. The key and array are
// required; the array may not be null or exceed the page size that was asked
// for.
func parseContactsPage(body []byte, size int) ([]contact, error) {
	if hasDuplicateJSONKeys(body) {
		return nil, errContactsAmbiguous
	}
	var top map[string]json.RawMessage
	if err := service.DecodeOne(body, &top); err != nil || top == nil {
		return nil, errUnreadableAnswer
	}
	raw, ok := top["eContacts"]
	if !ok || isJSONNull(raw) {
		return nil, errUnreadableAnswer
	}
	entries, ok := decodeJSONArray(raw)
	if !ok || len(entries) > size {
		return nil, errUnreadableAnswer
	}
	out := make([]contact, 0, len(entries))
	for _, entry := range entries {
		ct, err := parseContact(entry)
		if err != nil {
			return nil, err
		}
		out = append(out, ct)
	}
	return out, nil
}

// hasDuplicateJSONKeys reports whether body contains a JSON object with a
// repeated key anywhere in the document. Map decoding would silently keep only
// the last value, hiding ambiguous membership or identity evidence.
func hasDuplicateJSONKeys(body []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	type objectState struct {
		seen      map[string]struct{}
		expectKey bool
	}
	var stack []*objectState
	for {
		token, err := dec.Token()
		if err != nil {
			return false
		}
		if delim, ok := token.(json.Delim); ok {
			switch delim {
			case '{':
				stack = append(stack, &objectState{seen: map[string]struct{}{}, expectKey: true})
			case '[':
				stack = append(stack, nil)
			case '}', ']':
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
				if n := len(stack); n > 0 && stack[n-1] != nil {
					stack[n-1].expectKey = true
				}
			}
			continue
		}
		if n := len(stack); n > 0 && stack[n-1] != nil {
			top := stack[n-1]
			if top.expectKey {
				key, ok := token.(string)
				if !ok {
					top.expectKey = true
					continue
				}
				if _, duplicate := top.seen[key]; duplicate {
					return true
				}
				top.seen[key] = struct{}{}
				top.expectKey = false
				continue
			}
			top.expectKey = true
		}
	}
}

// parseContact validates one e-contact record. All wire IDs are JSON
// integers; the decoder refuses strings, nulls, fractions and other types.
func parseContact(raw json.RawMessage) (contact, error) {
	doc, ok := decodeJSONObject(raw)
	if !ok {
		return contact{}, errUnreadableAnswer
	}
	var ct contact
	id, ok := requiredJSONInteger(doc, "id")
	if !ok || id <= 0 {
		return contact{}, errUnreadableAnswer
	}
	ct.ID = id
	clinicID, ok := requiredJSONInteger(doc, "clinicId")
	if !ok || clinicID <= 0 {
		return contact{}, errUnreadableAnswer
	}
	ct.ClinicID = clinicID
	if ct.ClinicName, ok = requiredJSONString(doc, "clinicName"); !ok {
		return contact{}, errUnreadableAnswer
	}
	if ct.PatientName, ok = requiredJSONString(doc, "patientName"); !ok {
		return contact{}, errUnreadableAnswer
	}
	if ct.Status, ok = requiredJSONString(doc, "status"); !ok {
		return contact{}, errUnreadableAnswer
	}
	if ct.Status != "SUBMITTED" && ct.Status != "COMPLETED" {
		return contact{}, errUnreadableAnswer
	}
	if ct.Type, ok = requiredJSONString(doc, "type"); !ok || strings.TrimSpace(ct.Type) == "" {
		return contact{}, errUnreadableAnswer
	}
	if ct.Flow, ok = requiredJSONString(doc, "flow"); !ok || strings.TrimSpace(ct.Flow) == "" {
		return contact{}, errUnreadableAnswer
	}
	// Only a closed conversation may omit waitingFor (live 2026-12-20).
	waiting, ok := nullableStringOptionalIf(doc, "waitingFor", ct.Status == "COMPLETED")
	if !ok {
		return contact{}, errUnreadableAnswer
	}
	if waiting != nil && *waiting != "PATIENT" {
		return contact{}, errUnreadableAnswer
	}
	ct.WaitingFor = waiting
	feedbackRaw, ok := doc["feedbackNeeded"]
	if !ok {
		return contact{}, errUnreadableAnswer
	}
	if _, ok := decodeJSONBool(feedbackRaw); !ok {
		return contact{}, errUnreadableAnswer
	}
	createdRaw, ok := requiredJSONString(doc, "createdAt")
	if !ok {
		return contact{}, errUnreadableAnswer
	}
	created, err := time.Parse(time.RFC3339Nano, createdRaw)
	if err != nil {
		return contact{}, errUnreadableAnswer
	}
	ct.CreatedAt = createdRaw
	ct.CreatedTime = created
	creatorRaw, ok := doc["creator"]
	if !ok || !validContactCreator(creatorRaw) {
		return contact{}, errUnreadableAnswer
	}
	actionsRaw, ok := doc["actions"]
	if !ok {
		return contact{}, errUnreadableAnswer
	}
	actionEntries, ok := decodeJSONArray(actionsRaw)
	if !ok {
		return contact{}, errUnreadableAnswer
	}
	ct.Actions = make([]contactAction, 0, len(actionEntries))
	for _, actionRaw := range actionEntries {
		action, ok := parseContactAction(actionRaw)
		if !ok {
			return contact{}, errUnreadableAnswer
		}
		ct.Actions = append(ct.Actions, action)
	}
	return ct, nil
}

func parseContactAction(raw json.RawMessage) (contactAction, bool) {
	doc, ok := decodeJSONObject(raw)
	if !ok {
		return contactAction{}, false
	}
	id, ok := requiredJSONInteger(doc, "id")
	if !ok || id <= 0 {
		return contactAction{}, false
	}
	actionType, ok := requiredJSONString(doc, "type")
	if !ok || strings.TrimSpace(actionType) == "" {
		return contactAction{}, false
	}
	party, ok := requiredJSONString(doc, "party")
	if !ok || strings.TrimSpace(party) == "" {
		return contactAction{}, false
	}
	// Only an INFO action may omit question (live 2026-12-20).
	question, ok := nullableStringOptionalIf(doc, "question", actionType == "INFO")
	if !ok {
		return contactAction{}, false
	}
	createdRaw, ok := requiredJSONString(doc, "createdAt")
	if !ok {
		return contactAction{}, false
	}
	created, err := time.Parse(time.RFC3339Nano, createdRaw)
	if err != nil {
		return contactAction{}, false
	}
	creatorRaw, ok := doc["creator"]
	if !ok || !validContactCreator(creatorRaw) {
		return contactAction{}, false
	}
	return contactAction{
		ID:        id,
		Type:      actionType,
		Party:     party,
		Question:  question,
		CreatedAt: created,
	}, true
}

func validContactCreator(raw json.RawMessage) bool {
	doc, ok := decodeJSONObject(raw)
	if !ok {
		return false
	}
	if _, ok := requiredJSONString(doc, "firstName"); !ok {
		return false
	}
	if _, ok := requiredJSONString(doc, "surname"); !ok {
		return false
	}
	return true
}

func decodeJSONObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &doc); err != nil || doc == nil {
		return nil, false
	}
	return doc, true
}

func decodeJSONArray(raw json.RawMessage) ([]json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, false
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(trimmed, &arr); err != nil || arr == nil {
		return nil, false
	}
	return arr, true
}

func requiredJSONString(doc map[string]json.RawMessage, key string) (string, bool) {
	raw, ok := doc[key]
	if !ok {
		return "", false
	}
	return decodeJSONString(raw)
}

func requiredJSONInteger(doc map[string]json.RawMessage, key string) (int64, bool) {
	raw, ok := doc[key]
	if !ok {
		return 0, false
	}
	return decodeJSONInteger(raw)
}

// requiredNullableString distinguishes an absent key from an explicit null and
// keeps a present string value.
// nullableStringOptionalIf is requiredNullableString, except that the key may
// be absent (read as null) when omittable holds: the live portal omits
// waitingFor on closed conversations and question on INFO actions.
func nullableStringOptionalIf(doc map[string]json.RawMessage, key string, omittable bool) (*string, bool) {
	if _, ok := doc[key]; !ok && omittable {
		return nil, true
	}
	return requiredNullableString(doc, key)
}

func requiredNullableString(doc map[string]json.RawMessage, key string) (*string, bool) {
	raw, ok := doc[key]
	if !ok {
		return nil, false
	}
	if isJSONNull(raw) {
		return nil, true
	}
	value, ok := decodeJSONString(raw)
	if !ok {
		return nil, false
	}
	return &value, true
}

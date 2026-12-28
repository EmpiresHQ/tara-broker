package eperearstikeskus

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

type fetchKind int

const (
	fetchInbound fetchKind = iota + 1
	fetchOutbound
	fetchInbox
	fetchDetail
)

const (
	maxFetchLimit  = 1000
	maxFetchOffset = 2147483647
)

var fetchRelations = []string{
	"masterMessage",
	"attachmentList",
	"sentByPerson",
	"sentToPerson",
	"typeCode",
	"insertedBy",
}

var (
	errInvalidFetchBody = tara.Errf(tara.CodeBadRequest, "invalid fetch request body")
	errPortalRefused    = tara.Errf(tara.CodeResourceDenied, "the portal refused the request")
	errPortalError      = tara.Errf(tara.CodeUpstream, "the portal reported an error")
)

type fetchRequestSpec struct {
	Kind     fetchKind
	PersonID int64
	DetailID int64
	Limit    int
	Offset   int
}

type fetchFieldElement struct {
	Type    string   `json:"type"`
	Name    string   `json:"name"`
	Value   []string `json:"value"`
	Partial any      `json:"partial"`
}

type fetchAndElement struct {
	Type    string              `json:"type"`
	Element []fetchFieldElement `json:"element"`
}

type fetchSortElement struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Order string `json:"order"`
}

type fetchFilterDocument struct {
	Type            string   `json:"type"`
	Element         []any    `json:"element"`
	IncludeRelation []string `json:"includeRelation"`
}

type fetchPaginationDocument struct {
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

type fetchRequestDocument struct {
	Mode        string                  `json:"mode"`
	Application string                  `json:"application"`
	Filter      fetchFilterDocument     `json:"filter"`
	Pagination  fetchPaginationDocument `json:"pagination"`
}

type fetchPagination struct {
	Count      *int64
	Limit      int64
	Offset     int64
	TotalCount *int64
	UseCount   bool
}

type fetchAnswer struct {
	Items      []json.RawMessage
	Pagination fetchPagination
}

// portalJSONHeaders are the headers every portal data request declares.
// Origin is added by the core for the endpoint's SendOrigin declaration.
func portalJSONHeaders() http.Header {
	return http.Header{
		"Accept":       []string{acceptJSON},
		"Content-Type": []string{contentTypeJSON},
	}
}

func makeFetchField(name string, values ...string) fetchFieldElement {
	return fetchFieldElement{
		Type:    "field",
		Name:    name,
		Value:   append([]string(nil), values...),
		Partial: nil,
	}
}

func fetchSort() fetchSortElement {
	return fetchSortElement{
		Type:  "sort",
		Name:  "Message.insertTime",
		Order: "desc",
	}
}

// buildFetchBody builds the one canonical FETCH shape for a scoped stream or
// a detail read. Direction, status and person values come from the current
// operation's tables and verified person id.
func buildFetchBody(tables codeTables, spec fetchRequestSpec) ([]byte, error) {
	if spec.Limit < 1 || spec.Limit > maxFetchLimit || spec.Offset < 0 || spec.Offset > maxFetchOffset {
		return nil, errInvalidFetchBody
	}
	filter := fetchFilterDocument{
		Type:            "filter",
		IncludeRelation: append([]string(nil), fetchRelations...),
	}
	switch spec.Kind {
	case fetchInbound, fetchOutbound, fetchInbox:
		if spec.PersonID <= 0 {
			return nil, errInvalidFetchBody
		}
		directionCode := "PATIENT_HCP"
		personField := "Message.sentByPersonId"
		if spec.Kind == fetchInbound || spec.Kind == fetchInbox {
			directionCode = "HCP_PATIENT"
			personField = "Message.sentToPersonId"
		}
		directionID, err := tables.lookup("MESSAGE_DIRECTION", directionCode)
		if err != nil {
			return nil, err
		}
		personID := strconv.FormatInt(spec.PersonID, 10)
		andFields := []fetchFieldElement{makeFetchField(personField, personID)}
		if spec.Kind == fetchInbox {
			statusID, err := tables.lookup("MESSAGE_STATUS", "IN_PROGRESS")
			if err != nil {
				return nil, err
			}
			andFields = append(andFields,
				makeFetchField("Message.threadTop", "true"),
				makeFetchField("Message.statusCodeId", strconv.FormatInt(statusID, 10)),
			)
		}
		filter.Element = []any{
			makeFetchField("Message.directionCodeId", strconv.FormatInt(directionID, 10)),
			fetchAndElement{Type: "and", Element: andFields},
			fetchSort(),
		}
	case fetchDetail:
		if spec.DetailID <= 0 {
			return nil, errInvalidFetchBody
		}
		filter.Element = []any{
			makeFetchField("Message.id", strconv.FormatInt(spec.DetailID, 10)),
			fetchSort(),
		}
	default:
		return nil, errInvalidFetchBody
	}
	body, err := json.Marshal(fetchRequestDocument{
		Mode:        "FETCH",
		Application: "PATIENT",
		Filter:      filter,
		Pagination: fetchPaginationDocument{
			Limit:  spec.Limit,
			Offset: spec.Offset,
		},
	})
	if err != nil {
		return nil, tara.Errf(tara.CodeUpstream, "request does not marshal")
	}
	if err := validateFetchBody(body); err != nil {
		return nil, err
	}
	return body, nil
}

// validateFetchBody accepts only the canonical FETCH shape of contracts and
// README. SAVE, SAVE_PARTIAL, DELETE and any other mode or shape are refused.
func validateFetchBody(body []byte) error {
	if len(body) == 0 || jsonHasDuplicateKeys(body) {
		return errInvalidFetchBody
	}
	var top map[string]json.RawMessage
	if err := service.DecodeOne(body, &top); err != nil || top == nil {
		return errInvalidFetchBody
	}
	if !keysExactly(top, "mode", "application", "filter", "pagination") {
		return errInvalidFetchBody
	}
	mode, ok := decodeJSONString(top["mode"])
	if !ok || mode != "FETCH" {
		return errInvalidFetchBody
	}
	application, ok := decodeJSONString(top["application"])
	if !ok || application != "PATIENT" {
		return errInvalidFetchBody
	}
	if !validateFetchFilter(top["filter"]) {
		return errInvalidFetchBody
	}
	if !validateFetchPagination(top["pagination"]) {
		return errInvalidFetchBody
	}
	return nil
}

func validateFetchFilter(raw json.RawMessage) bool {
	if !isJSONObject(raw) {
		return false
	}
	var filter map[string]json.RawMessage
	if err := json.Unmarshal(raw, &filter); err != nil || filter == nil {
		return false
	}
	if !keysExactly(filter, "type", "element", "includeRelation") {
		return false
	}
	kind, ok := decodeJSONString(filter["type"])
	if !ok || kind != "filter" {
		return false
	}
	relations, ok := decodeJSONStringList(filter["includeRelation"])
	if !ok || len(relations) != len(fetchRelations) {
		return false
	}
	for i := range fetchRelations {
		if relations[i] != fetchRelations[i] {
			return false
		}
	}
	if !isJSONArray(filter["element"]) {
		return false
	}
	var elements []json.RawMessage
	if err := json.Unmarshal(filter["element"], &elements); err != nil {
		return false
	}
	switch len(elements) {
	case 2:
		name, value, ok := parseFetchFieldElement(elements[0])
		if !ok || name != "Message.id" || !positiveDecimal(value) {
			return false
		}
		return validateFetchSort(elements[1])
	case 3:
		name, value, ok := parseFetchFieldElement(elements[0])
		if !ok || name != "Message.directionCodeId" || !positiveDecimal(value) {
			return false
		}
		if !validateFetchAnd(elements[1]) {
			return false
		}
		return validateFetchSort(elements[2])
	default:
		return false
	}
}

func parseFetchFieldElement(raw json.RawMessage) (string, string, bool) {
	if !isJSONObject(raw) {
		return "", "", false
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return "", "", false
	}
	if !keysExactly(doc, "type", "name", "value", "partial") {
		return "", "", false
	}
	kind, ok := decodeJSONString(doc["type"])
	if !ok || kind != "field" {
		return "", "", false
	}
	name, ok := decodeJSONString(doc["name"])
	if !ok || name == "" {
		return "", "", false
	}
	values, ok := decodeJSONStringList(doc["value"])
	if !ok || len(values) != 1 || values[0] == "" {
		return "", "", false
	}
	if !isJSONNull(doc["partial"]) {
		return "", "", false
	}
	return name, values[0], true
}

func validateFetchAnd(raw json.RawMessage) bool {
	if !isJSONObject(raw) {
		return false
	}
	var group map[string]json.RawMessage
	if err := json.Unmarshal(raw, &group); err != nil || group == nil {
		return false
	}
	if !keysExactly(group, "type", "element") {
		return false
	}
	kind, ok := decodeJSONString(group["type"])
	if !ok || kind != "and" {
		return false
	}
	if !isJSONArray(group["element"]) {
		return false
	}
	var elements []json.RawMessage
	if err := json.Unmarshal(group["element"], &elements); err != nil {
		return false
	}
	toPersonFields := 0
	byPersonFields := 0
	threadTopFields := 0
	statusFields := 0
	seen := make(map[string]bool, len(elements))
	for _, rawElement := range elements {
		name, value, ok := parseFetchFieldElement(rawElement)
		if !ok || seen[name] {
			return false
		}
		seen[name] = true
		switch name {
		case "Message.sentToPersonId":
			if !positiveDecimal(value) {
				return false
			}
			toPersonFields++
		case "Message.sentByPersonId":
			if !positiveDecimal(value) {
				return false
			}
			byPersonFields++
		case "Message.threadTop":
			if value != "true" {
				return false
			}
			threadTopFields++
		case "Message.statusCodeId":
			if !positiveDecimal(value) {
				return false
			}
			statusFields++
		default:
			return false
		}
	}
	if toPersonFields+byPersonFields != 1 {
		return false
	}
	if len(elements) == 1 {
		return threadTopFields == 0 && statusFields == 0
	}
	return len(elements) == 3 && toPersonFields == 1 && byPersonFields == 0 &&
		threadTopFields == 1 && statusFields == 1
}

func validateFetchSort(raw json.RawMessage) bool {
	if !isJSONObject(raw) {
		return false
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return false
	}
	if !keysExactly(doc, "type", "name", "order") {
		return false
	}
	kind, ok := decodeJSONString(doc["type"])
	if !ok || kind != "sort" {
		return false
	}
	name, ok := decodeJSONString(doc["name"])
	if !ok || name != "Message.insertTime" {
		return false
	}
	order, ok := decodeJSONString(doc["order"])
	return ok && order == "desc"
}

func validateFetchPagination(raw json.RawMessage) bool {
	if !isJSONObject(raw) {
		return false
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return false
	}
	if !keysExactly(doc, "limit", "offset") {
		return false
	}
	limit, ok := decodeJSONInteger(doc["limit"])
	if !ok || limit < 1 || limit > maxFetchLimit {
		return false
	}
	offset, ok := decodeJSONInteger(doc["offset"])
	return ok && offset >= 0 && offset <= maxFetchOffset
}

// parseFetchAnswer applies the acknowledgment table: HTTP success and ACC
// are required. REJ and ERR are fixed refusals; any malformed success refuses.
// Portal messages and codes are never copied into errors.
func parseFetchAnswer(status int, body []byte) (fetchAnswer, error) {
	if err := statusFailure(status); err != nil {
		return fetchAnswer{}, err
	}
	if len(body) == 0 || jsonHasDuplicateKeys(body) {
		return fetchAnswer{}, errUnreadableAnswer
	}
	var top map[string]json.RawMessage
	if err := service.DecodeOne(body, &top); err != nil || top == nil {
		return fetchAnswer{}, errUnreadableAnswer
	}
	ackRaw, ok := top["acknowledgment"]
	if !ok || !isJSONObject(ackRaw) {
		return fetchAnswer{}, errUnreadableAnswer
	}
	var ack map[string]json.RawMessage
	if err := json.Unmarshal(ackRaw, &ack); err != nil || ack == nil {
		return fetchAnswer{}, errUnreadableAnswer
	}
	codeRaw, ok := ack["responseCode"]
	if !ok {
		return fetchAnswer{}, errUnreadableAnswer
	}
	code, ok := decodeJSONString(codeRaw)
	if !ok || code == "" {
		return fetchAnswer{}, errUnreadableAnswer
	}
	switch code {
	case "ACC":
	case "REJ":
		return fetchAnswer{}, errPortalRefused
	case "ERR":
		return fetchAnswer{}, errPortalError
	default:
		return fetchAnswer{}, errUnreadableAnswer
	}
	itemsRaw, ok := top["items"]
	if !ok || !isJSONArray(itemsRaw) {
		return fetchAnswer{}, errUnreadableAnswer
	}
	var items []json.RawMessage
	if err := json.Unmarshal(itemsRaw, &items); err != nil || items == nil {
		return fetchAnswer{}, errUnreadableAnswer
	}
	for _, item := range items {
		if !isJSONObject(item) {
			return fetchAnswer{}, errUnreadableAnswer
		}
	}
	paginationRaw, ok := top["pagination"]
	if !ok || !isJSONObject(paginationRaw) {
		return fetchAnswer{}, errUnreadableAnswer
	}
	pagination, err := parseFetchPagination(paginationRaw)
	if err != nil {
		return fetchAnswer{}, err
	}
	return fetchAnswer{Items: items, Pagination: pagination}, nil
}

func parseFetchPagination(raw json.RawMessage) (fetchPagination, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return fetchPagination{}, errUnreadableAnswer
	}
	if !keysExactly(doc, "count", "limit", "offset", "totalCount", "useCount") {
		return fetchPagination{}, errUnreadableAnswer
	}
	var out fetchPagination
	count, ok := optionalNonnegativeInteger(doc["count"])
	if !ok {
		return fetchPagination{}, errUnreadableAnswer
	}
	out.Count = count
	limit, ok := decodeJSONInteger(doc["limit"])
	if !ok || limit < 0 {
		return fetchPagination{}, errUnreadableAnswer
	}
	out.Limit = limit
	offset, ok := decodeJSONInteger(doc["offset"])
	if !ok || offset < 0 {
		return fetchPagination{}, errUnreadableAnswer
	}
	out.Offset = offset
	total, ok := optionalNonnegativeInteger(doc["totalCount"])
	if !ok {
		return fetchPagination{}, errUnreadableAnswer
	}
	out.TotalCount = total
	useCount, ok := decodeJSONBool(doc["useCount"])
	if !ok {
		return fetchPagination{}, errUnreadableAnswer
	}
	out.UseCount = useCount
	return out, nil
}

// doFetch validates the canonical body before dispatch and parses the answer.
func doFetch(ctx context.Context, c tara.Client, body []byte) (fetchAnswer, error) {
	if ctx == nil {
		return fetchAnswer{}, errNoContext
	}
	if c == nil {
		return fetchAnswer{}, errNoClient
	}
	if err := validateFetchBody(body); err != nil {
		return fetchAnswer{}, err
	}
	resp, err := c.Do(ctx, tara.Request{
		Endpoint: fetchEndpoint,
		Header:   portalJSONHeaders(),
		Body:     body,
	})
	if err != nil {
		return fetchAnswer{}, err
	}
	if resp == nil {
		return fetchAnswer{}, errNoResponse
	}
	return parseFetchAnswer(resp.Status, resp.Body)
}

func statusFailure(status int) error {
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return tara.ErrMaybeExpired
	case status == http.StatusNotFound:
		return tara.Errf(tara.CodeResourceDenied, "not found")
	case status == http.StatusTooManyRequests:
		return tara.Errf(tara.CodeUpstream, "rate limited")
	default:
		return tara.Errf(tara.CodeUpstream, "unexpected status %d", status)
	}
}

func decodeJSONStringList(raw json.RawMessage) ([]string, bool) {
	if !isJSONArray(raw) {
		return nil, false
	}
	var values []string
	if err := json.Unmarshal(raw, &values); err != nil || values == nil {
		return nil, false
	}
	return values, true
}

func keysExactly(doc map[string]json.RawMessage, keys ...string) bool {
	if len(doc) != len(keys) {
		return false
	}
	for _, key := range keys {
		if _, ok := doc[key]; !ok {
			return false
		}
	}
	return true
}

func positiveDecimal(value string) bool {
	if value == "" {
		return false
	}
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil || number <= 0 || strconv.FormatInt(number, 10) != value {
		return false
	}
	return true
}

func optionalNonnegativeInteger(raw json.RawMessage) (*int64, bool) {
	if isJSONNull(raw) {
		return nil, true
	}
	value, ok := decodeJSONInteger(raw)
	if !ok || value < 0 {
		return nil, false
	}
	return &value, true
}

// jsonHasDuplicateKeys reports whether body repeats a key in one JSON object.
// Map decoding would keep only the last value and hide ambiguity.
func jsonHasDuplicateKeys(body []byte) bool {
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
		if len(stack) == 0 || stack[len(stack)-1] == nil {
			continue
		}
		top := stack[len(stack)-1]
		if top.expectKey {
			key, ok := token.(string)
			if !ok {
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

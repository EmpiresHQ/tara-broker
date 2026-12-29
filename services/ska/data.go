package ska

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const listLimit = tara.ResultLimit - 2048

// Fixed failures of the data tools. Their messages are ours and never repeat a
// portal body or an account number.
var (
	errInvalidArguments = tara.Errf(tara.CodeBadRequest, "invalid arguments")
	errOffsetOutOfRange = tara.Errf(tara.CodeBadRequest, "offset out of range")
	errDataItemTooLarge = tara.Errf(tara.CodeUpstream, "item too large")
)

// fetchJSON performs one declared GET and decodes a 2xx JSON answer into out.
// A 401 or 403 is a possibly expired session, a 404 is a refused resource, and
// every other non-2xx status is an upstream failure. A non-JSON answer,
// including a 200 HTML page, is refused with a fixed message.
func fetchJSON(ctx context.Context, c tara.Client, endpoint string, pathArgs map[string]string, query url.Values, out any) error {
	resp, err := doGetPath(ctx, c, endpoint, pathArgs, query)
	if err != nil {
		return err
	}
	switch resp.Status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return tara.ErrMaybeExpired
	case http.StatusNotFound:
		return tara.Errf(tara.CodeResourceDenied, "not found")
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return tara.Errf(tara.CodeUpstream, "unexpected status %d", resp.Status)
	}
	if err := service.DecodeOne(resp.Body, out); err != nil {
		return errUnreadableAnswer
	}
	return nil
}

// decodeJSONObject decodes one JSON object without changing its values.
func decodeJSONObject(raw []byte) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errUnreadableAnswer
	}
	var obj map[string]json.RawMessage
	if err := service.DecodeOne(trimmed, &obj); err != nil || obj == nil {
		return nil, errUnreadableAnswer
	}
	return obj, nil
}

// decodeJSONArray decodes one JSON array whose elements stay raw.
func decodeJSONArray(raw []byte) ([]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, errUnreadableAnswer
	}
	var list []json.RawMessage
	if err := service.DecodeOne(trimmed, &list); err != nil || list == nil {
		return nil, errUnreadableAnswer
	}
	return list, nil
}

// countJSONArray validates that raw is a JSON array and returns its length
// without looking at its elements.
func countJSONArray(raw []byte) (int, error) {
	list, err := decodeJSONArray(raw)
	if err != nil {
		return 0, errUnreadableAnswer
	}
	return len(list), nil
}

// isJSONNull reports whether raw is the JSON literal null.
func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// leafKind is the measured JSON type of one projected leaf field.
type leafKind uint8

const (
	leafString leafKind = iota + 1
	leafNonEmptyString
	leafNumber
	leafNonNegativeInt
	leafBool
	leafUUID
	leafPaymentID
	leafID
	leafScalar
	leafStringList
	leafFilteredString
	leafFilteredNonEmptyString
	leafFilteredID
	leafDate
	leafDayFirstDate
	leafInboxTime
	leafAmount
)

// leafField is one listed leaf field and the type it must have.
type leafField struct {
	from, to string
	kind     leafKind
	nullable bool
	optional bool
}

// copyLeafFields validates every listed leaf field and copies it unchanged
// under its snake_case name. A missing optional field is left out; a missing
// required field, null when not nullable, or a container where a leaf belongs
// is an unreadable answer.
func copyLeafFields(out map[string]any, src map[string]json.RawMessage, fields ...leafField) error {
	for _, field := range fields {
		raw, ok := src[field.from]
		if !ok {
			if field.optional {
				continue
			}
			return errUnreadableAnswer
		}
		if isJSONNull(raw) {
			if !field.nullable {
				return errUnreadableAnswer
			}
			out[field.to] = json.RawMessage("null")
			continue
		}
		if !validLeaf(raw, field.kind) {
			return errUnreadableAnswer
		}
		switch field.kind {
		case leafFilteredString, leafFilteredNonEmptyString:
			var value string
			if err := json.Unmarshal(raw, &value); err != nil {
				return errUnreadableAnswer
			}
			out[field.to] = filterText(value)
		case leafFilteredID:
			if len(trimmedFirst(raw)) > 0 && trimmedFirst(raw)[0] == '"' {
				var value string
				if err := json.Unmarshal(raw, &value); err != nil {
					return errUnreadableAnswer
				}
				out[field.to] = filterText(value)
			} else {
				out[field.to] = raw
			}
		case leafDayFirstDate:
			var value string
			if err := json.Unmarshal(raw, &value); err != nil {
				return errUnreadableAnswer
			}
			parsed, err := time.Parse(dayFirstDateLayout, value)
			if err != nil {
				return errUnreadableAnswer
			}
			out[field.to] = parsed.Format(isoDateLayout)
		case leafInboxTime:
			var value string
			if err := json.Unmarshal(raw, &value); err != nil {
				return errUnreadableAnswer
			}
			out[field.to] = inboxTime(value)
		default:
			out[field.to] = raw
		}
	}
	return nil
}

const (
	dayFirstDateLayout = "02.01.2006"
	isoDateLayout      = "2006-01-02"

	// The inbox writes its times this way (seen live), without a zone.
	dayFirstTimeLayout = "02.01.2006 15:04"
	isoMinuteLayout    = "2006-01-02T15:04"
)

// inboxTime turns the portal's day-first time into ISO order, so that times
// sort and read the same as elsewhere. Any other text is returned unchanged.
func inboxTime(value string) string {
	parsed, err := time.Parse(dayFirstTimeLayout, value)
	if err != nil {
		return value
	}
	return parsed.Format(isoMinuteLayout)
}

func trimmedFirst(raw json.RawMessage) []byte {
	return bytes.TrimSpace(raw)
}

func validLeaf(raw json.RawMessage, kind leafKind) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	switch kind {
	case leafString:
		var value string
		return json.Unmarshal(trimmed, &value) == nil
	case leafNonEmptyString:
		var value string
		return json.Unmarshal(trimmed, &value) == nil && strings.TrimSpace(value) != ""
	case leafNumber:
		return isJSONNumber(trimmed)
	case leafNonNegativeInt:
		var value int64
		return json.Unmarshal(trimmed, &value) == nil && value >= 0
	case leafBool:
		var value bool
		return json.Unmarshal(trimmed, &value) == nil
	case leafUUID:
		var value string
		return json.Unmarshal(trimmed, &value) == nil && validBenefitID(value)
	case leafPaymentID:
		var value string
		return json.Unmarshal(trimmed, &value) == nil && validPaymentID(value)
	case leafID:
		if trimmed[0] == '"' {
			var value string
			return json.Unmarshal(trimmed, &value) == nil && strings.TrimSpace(value) != ""
		}
		var value int64
		return isJSONNumber(trimmed) && json.Unmarshal(trimmed, &value) == nil && value > 0
	case leafScalar:
		switch trimmed[0] {
		case '"':
			var value string
			return json.Unmarshal(trimmed, &value) == nil
		case 't', 'f':
			var value bool
			return json.Unmarshal(trimmed, &value) == nil
		default:
			return isJSONNumber(trimmed)
		}
	case leafStringList:
		list, err := decodeJSONArray(trimmed)
		if err != nil {
			return false
		}
		for _, element := range list {
			if isJSONNull(element) {
				return false
			}
			var value string
			if json.Unmarshal(element, &value) != nil {
				return false
			}
		}
		return true
	case leafFilteredString:
		var value string
		return json.Unmarshal(trimmed, &value) == nil
	case leafFilteredNonEmptyString:
		var value string
		return json.Unmarshal(trimmed, &value) == nil && strings.TrimSpace(value) != ""
	case leafFilteredID:
		if trimmed[0] == '"' {
			var value string
			return json.Unmarshal(trimmed, &value) == nil && strings.TrimSpace(value) != ""
		}
		var value int64
		return isJSONNumber(trimmed) && json.Unmarshal(trimmed, &value) == nil && value > 0
	case leafDate:
		var value string
		return json.Unmarshal(trimmed, &value) == nil && validDateShape(value)
	case leafDayFirstDate:
		var value string
		if json.Unmarshal(trimmed, &value) != nil {
			return false
		}
		parsed, err := time.Parse(dayFirstDateLayout, value)
		return err == nil && parsed.Format(dayFirstDateLayout) == value
	case leafInboxTime:
		var value string
		if json.Unmarshal(trimmed, &value) != nil {
			return false
		}
		return validDateShape(value) || validDateShape(inboxTime(value)+":00")
	case leafAmount:
		if trimmed[0] == '"' {
			var value string
			return json.Unmarshal(trimmed, &value) == nil && isPlainDecimalString(value)
		}
		return isJSONNumber(trimmed)
	default:
		return false
	}
}

func isJSONNumber(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	if raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
		return false
	}
	var number json.Number
	return json.Unmarshal(raw, &number) == nil
}

// projectObjectField projects one required listed object member. A null member
// is kept only where the portal legitimately allows one; another shape is
// refused.
func projectObjectField(out map[string]any, src map[string]json.RawMessage, from, to string, nullable bool,
	project func(map[string]json.RawMessage) (map[string]any, error)) error {
	raw, ok := src[from]
	if !ok {
		return errUnreadableAnswer
	}
	if isJSONNull(raw) {
		if !nullable {
			return errUnreadableAnswer
		}
		out[to] = json.RawMessage("null")
		return nil
	}
	obj, err := decodeJSONObject(raw)
	if err != nil {
		return err
	}
	projected, err := project(obj)
	if err != nil {
		return err
	}
	out[to] = projected
	return nil
}

// projectObjectArrayField projects one required listed array member whose
// elements are objects. Unlisted fields of every element are dropped.
func projectObjectArrayField(out map[string]any, src map[string]json.RawMessage, from, to string, nullable bool,
	project func(map[string]json.RawMessage) (map[string]any, error)) error {
	raw, ok := src[from]
	if !ok {
		return errUnreadableAnswer
	}
	if isJSONNull(raw) {
		if !nullable {
			return errUnreadableAnswer
		}
		out[to] = json.RawMessage("null")
		return nil
	}
	list, err := decodeJSONArray(raw)
	if err != nil {
		return err
	}
	projected := make([]any, 0, len(list))
	for _, element := range list {
		obj, err := decodeJSONObject(element)
		if err != nil {
			return err
		}
		value, err := project(obj)
		if err != nil {
			return err
		}
		projected = append(projected, value)
	}
	out[to] = projected
	return nil
}

// projectOptionalObjectField projects one listed object member only when it
// is present; a missing member is left out of the result.
func projectOptionalObjectField(out map[string]any, src map[string]json.RawMessage, from, to string, nullable bool,
	project func(map[string]json.RawMessage) (map[string]any, error)) error {
	if _, ok := src[from]; !ok {
		return nil
	}
	return projectObjectField(out, src, from, to, nullable, project)
}

// projectOptionalObjectArrayField projects one listed array member only when
// it is present; a missing member is left out of the result.
func projectOptionalObjectArrayField(out map[string]any, src map[string]json.RawMessage, from, to string, nullable bool,
	project func(map[string]json.RawMessage) (map[string]any, error)) error {
	if _, ok := src[from]; !ok {
		return nil
	}
	return projectObjectArrayField(out, src, from, to, nullable, project)
}

// maskAccountField masks one listed required account member: only its last
// four characters remain visible. The full account number never enters a
// result.
func maskAccountField(out map[string]any, src map[string]json.RawMessage, from, to string, nullable bool) error {
	raw, ok := src[from]
	if !ok {
		return errUnreadableAnswer
	}
	if isJSONNull(raw) {
		if !nullable {
			return errUnreadableAnswer
		}
		out[to] = json.RawMessage("null")
		return nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return errUnreadableAnswer
	}
	runes := []rune(strings.TrimSpace(value))
	if len(runes) <= 4 {
		out[to] = "****"
		return nil
	}
	out[to] = "****" + string(runes[len(runes)-4:])
	return nil
}

// fitListEnvelope builds the contracts section 7 list envelope from offset,
// with at most maxItems whole items and only as many as fit in maxBytes.
func fitListEnvelope(items []any, offset, maxItems, maxBytes int) (map[string]any, error) {
	total := len(items)
	if offset < 0 || offset > total {
		return nil, errOffsetOutOfRange
	}
	if offset == total {
		return listEnvelope(nil, total, offset), nil
	}
	available := total - offset
	if maxItems > available {
		maxItems = available
	}
	for length := maxItems; length >= 1; length-- {
		candidate := listEnvelope(items[offset:offset+length], total, offset)
		encoded, err := json.Marshal(candidate)
		if err != nil {
			return nil, tara.Errf(tara.CodeUpstream, "result does not marshal")
		}
		if len(encoded) <= maxBytes {
			return candidate, nil
		}
	}
	return nil, errDataItemTooLarge
}

// listEnvelope is the list result of contracts section 7.
func listEnvelope(items []any, total, offset int) map[string]any {
	if items == nil {
		items = []any{}
	}
	next := offset + len(items)
	envelope := map[string]any{
		"items":    items,
		"total":    total,
		"offset":   offset,
		"complete": next == total,
	}
	if next < total {
		envelope["next_offset"] = next
	}
	return envelope
}

// validBenefitID accepts the canonical hyphenated UUID form of a benefit id.
func validBenefitID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i := 0; i < len(id); i++ {
		switch i {
		case 8, 13, 18, 23:
			if id[i] != '-' {
				return false
			}
		default:
			c := id[i]
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
				return false
			}
		}
	}
	return true
}

// validPaymentID accepts the canonical hyphenated UUID form of a payout notice id.
func validPaymentID(id string) bool {
	return validBenefitID(id)
}

// decodeCount reads a nonnegative JSON integer. A missing, null, negative or
// fractional value is an unreadable answer.
func decodeCount(raw json.RawMessage) (int, error) {
	if len(bytes.TrimSpace(raw)) == 0 || isJSONNull(raw) {
		return 0, errUnreadableAnswer
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil || n < 0 || int64(int(n)) != n {
		return 0, errUnreadableAnswer
	}
	return int(n), nil
}

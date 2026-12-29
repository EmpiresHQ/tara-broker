package rahvastikuregister

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// maxResultBytes leaves the same 2048 bytes of envelope headroom as
// service.CheckSize.
const maxResultBytes = tara.ResultLimit - 2048

// Errors the tools write themselves. Their messages are fixed and never
// repeat a portal body, an argument or a personal code.
var (
	errUnreadablePerson     = tara.Errf(tara.CodeUpstream, "unreadable person")
	errUnreadableProperties = tara.Errf(tara.CodeUpstream, "unreadable properties")
	errInvalidCodeArg       = tara.Errf(tara.CodeBadRequest, "invalid arguments")
	errChildRefused         = tara.Errf(tara.CodeResourceDenied, "resource denied")
)

// applicantRow is one row of GET /api/personaldata/applicant-people.
type applicantRow struct {
	Code      string
	FirstName string
	LastName  string
	FullName  string
	Role      string
	Valid     bool
}

// parseApplicants decodes and validates the applicant-people answer.
func parseApplicants(body []byte) ([]applicantRow, error) {
	trimmed := bytes.TrimSpace(body)
	if bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	list, err := parseRawArray(trimmed, errUnreadableAnswer)
	if err != nil {
		return nil, errUnreadableAnswer
	}
	rows := make([]applicantRow, 0, len(list))
	for _, element := range list {
		src, err := parseRawObject(element, errUnreadableAnswer)
		if err != nil {
			return nil, errUnreadableAnswer
		}
		var row applicantRow
		for _, field := range []struct {
			from string
			to   *string
		}{
			{"code", &row.Code},
			{"firstName", &row.FirstName},
			{"lastName", &row.LastName},
			{"fullName", &row.FullName},
			{"role", &row.Role},
		} {
			value, err := optionalString(src, field.from, errUnreadableAnswer)
			if err != nil {
				return nil, err
			}
			*field.to = value
		}
		valid, err := optionalBool(src, "valid", errUnreadableAnswer)
		if err != nil {
			return nil, err
		}
		row.Valid = valid
		rows = append(rows, row)
	}
	return rows, nil
}

// requireChild verifies that code is exactly one valid R4 child row of the
// logged-in person before any person data request is made.
func (s *Service) requireChild(ctx context.Context, c tara.Client, code string) error {
	return s.requireChildAt(ctx, c, "applicant_people", code)
}

// requireChildAt is requireChild using the declared applicant-people endpoint
// of the tool that asks.
func (s *Service) requireChildAt(ctx context.Context, c tara.Client, endpoint, code string) error {
	resp, err := doJSON(ctx, c, endpoint, nil, nil)
	if err != nil {
		return err
	}
	if err := readStatus(resp.Status); err != nil {
		return err
	}
	rows, err := parseApplicants(resp.Body)
	if err != nil {
		return err
	}
	matches := 0
	var match applicantRow
	for _, row := range rows {
		if row.Code == code {
			matches++
			match = row
		}
	}
	if matches != 1 || match.Role != "R4" || !match.Valid {
		return errChildRefused
	}
	return nil
}

// readPersonData performs the measured person data GET for code.
func (s *Service) readPersonData(ctx context.Context, c tara.Client, code string) ([]byte, error) {
	resp, err := doJSON(ctx, c, "person_data", map[string]string{"code": code}, nil)
	if err != nil {
		return nil, err
	}
	if err := readStatus(resp.Status); err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// readStatus maps the ordinary read statuses. 401 and 403 are a possibly
// expired session, 404 is a refused resource and every other non-200 status is
// an upstream failure with no body in the message.
func readStatus(status int) error {
	switch status {
	case 200:
		return nil
	case 401, 403:
		return tara.ErrMaybeExpired
	case 404:
		return tara.Errf(tara.CodeResourceDenied, "not found")
	default:
		return tara.Errf(tara.CodeUpstream, "unexpected status %d", status)
	}
}

// parseRawObject decodes one JSON object, refusing any other shape.
func parseRawObject(raw []byte, unreadable error) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, unreadable
	}
	var obj map[string]json.RawMessage
	if err := service.DecodeOne(trimmed, &obj); err != nil || obj == nil {
		return nil, unreadable
	}
	return obj, nil
}

// parseRawArray decodes one JSON array, refusing any other shape.
func parseRawArray(raw []byte, unreadable error) ([]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, unreadable
	}
	var list []json.RawMessage
	if err := service.DecodeOne(trimmed, &list); err != nil || list == nil {
		return nil, unreadable
	}
	return list, nil
}

func isJSONNullRaw(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// objectMember returns an object member. A missing or null member is absent;
// any other shape is an error.
func objectMember(src map[string]json.RawMessage, key string, unreadable error) (map[string]json.RawMessage, bool, error) {
	raw, ok := src[key]
	if !ok || isJSONNullRaw(raw) {
		return nil, false, nil
	}
	obj, err := parseRawObject(raw, unreadable)
	if err != nil {
		return nil, false, unreadable
	}
	return obj, true, nil
}

// arrayMember returns an array member. A missing or null member is absent;
// any other shape is an error.
func arrayMember(src map[string]json.RawMessage, key string, unreadable error) ([]json.RawMessage, bool, error) {
	raw, ok := src[key]
	if !ok || isJSONNullRaw(raw) {
		return nil, false, nil
	}
	list, err := parseRawArray(raw, unreadable)
	if err != nil {
		return nil, false, unreadable
	}
	return list, true, nil
}

func optionalString(src map[string]json.RawMessage, key string, unreadable error) (string, error) {
	raw, ok := src[key]
	if !ok || isJSONNullRaw(raw) {
		return "", nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", unreadable
	}
	return value, nil
}

func optionalBool(src map[string]json.RawMessage, key string, unreadable error) (bool, error) {
	raw, ok := src[key]
	if !ok || isJSONNullRaw(raw) {
		return false, nil
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, unreadable
	}
	return value, nil
}

// copyString validates and copies one string field when present and not null.
func copyString(out map[string]any, src map[string]json.RawMessage, from, to string, unreadable error) error {
	raw, ok := src[from]
	if !ok || isJSONNullRaw(raw) {
		return nil
	}
	value, err := optionalString(src, from, unreadable)
	if err != nil {
		return err
	}
	out[to] = value
	return nil
}

// copyBool validates and copies one bool field when present and not null.
func copyBool(out map[string]any, src map[string]json.RawMessage, from, to string, unreadable error) error {
	raw, ok := src[from]
	if !ok || isJSONNullRaw(raw) {
		return nil
	}
	value, err := optionalBool(src, from, unreadable)
	if err != nil {
		return err
	}
	out[to] = value
	return nil
}

// copyInt validates and copies one integer field when present and not null.
func copyInt(out map[string]any, src map[string]json.RawMessage, from, to string, unreadable error) error {
	raw, ok := src[from]
	if !ok || isJSONNullRaw(raw) {
		return nil
	}
	trimmed := string(bytes.TrimSpace(raw))
	if trimmed == "" {
		return unreadable
	}
	n, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil {
		return unreadable
	}
	out[to] = n
	return nil
}

// copyScalar keeps one measured leaf whose exact type was not observed. Null
// is omitted; a string, number or bool passes unchanged; an object or array is
// an unrecognized shape and fails with the fixed error.
func copyScalar(out map[string]any, src map[string]json.RawMessage, from, to string, unreadable error) error {
	raw, ok := src[from]
	if !ok || isJSONNullRaw(raw) {
		return nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return unreadable
	}
	switch c := trimmed[0]; {
	case c == '"':
	case c == '-' || c >= '0' && c <= '9':
		var number json.Number
		if err := json.Unmarshal(trimmed, &number); err != nil {
			return unreadable
		}
	case c == 't' || c == 'f':
		var flag bool
		if err := json.Unmarshal(trimmed, &flag); err != nil {
			return unreadable
		}
	default:
		return unreadable
	}
	out[to] = json.RawMessage(append([]byte(nil), raw...))
	return nil
}

func projectClassifier(raw json.RawMessage, unreadable error) (map[string]any, error) {
	src, err := parseRawObject(raw, unreadable)
	if err != nil {
		return nil, unreadable
	}
	out := make(map[string]any)
	if err := copyString(out, src, "code", "code", unreadable); err != nil {
		return nil, err
	}
	if err := copyString(out, src, "elementCode", "element_code", unreadable); err != nil {
		return nil, err
	}
	return out, nil
}

func projectCustody(raw json.RawMessage, unreadable error) (map[string]any, error) {
	src, err := parseRawObject(raw, unreadable)
	if err != nil {
		return nil, unreadable
	}
	out := make(map[string]any)
	if rawType, ok := src["type"]; ok && !isJSONNullRaw(rawType) {
		typ, err := projectClassifier(rawType, unreadable)
		if err != nil {
			return nil, err
		}
		out["type"] = typ
	}
	if err := copyString(out, src, "startDate", "start_date", unreadable); err != nil {
		return nil, err
	}
	if err := copyScalar(out, src, "endDate", "end_date", unreadable); err != nil {
		return nil, err
	}
	return out, nil
}

func projectCustodyArray(src map[string]json.RawMessage, key, to string, unreadable error) (map[string]any, bool, error) {
	list, present, err := arrayMember(src, key, unreadable)
	if err != nil || !present {
		return nil, present, err
	}
	out := make([]any, 0, len(list))
	for _, element := range list {
		item, err := projectCustody(element, unreadable)
		if err != nil {
			return nil, false, err
		}
		out = append(out, item)
	}
	return map[string]any{to: out}, true, nil
}

// projectRelative projects the common RELATIVE fields.
func projectRelative(src map[string]json.RawMessage, unreadable error) (map[string]any, error) {
	out := make(map[string]any)
	if err := copyString(out, src, "code", "code", unreadable); err != nil {
		return nil, err
	}
	if err := copyString(out, src, "firstName", "first_name", unreadable); err != nil {
		return nil, err
	}
	if err := copyString(out, src, "lastName", "last_name", unreadable); err != nil {
		return nil, err
	}
	if err := copyString(out, src, "birthdate", "birth_date", unreadable); err != nil {
		return nil, err
	}
	if err := copyScalar(out, src, "deathdate", "death_date", unreadable); err != nil {
		return nil, err
	}
	if err := copyString(out, src, "gender", "gender", unreadable); err != nil {
		return nil, err
	}
	if err := copyString(out, src, "relationStartDate", "relation_start_date", unreadable); err != nil {
		return nil, err
	}
	if err := copyString(out, src, "relationEndDate", "relation_end_date", unreadable); err != nil {
		return nil, err
	}
	if err := copyBool(out, src, "valid", "valid", unreadable); err != nil {
		return nil, err
	}
	return out, nil
}

// projectPersonData projects GET /api/personaldata/data/{code} to the listed
// fields only.
func projectPersonData(body []byte) (map[string]any, error) {
	u := errUnreadablePerson
	src, err := parseRawObject(body, u)
	if err != nil {
		return nil, u
	}
	out := make(map[string]any)

	if raw, ok := src["mainData"]; ok && !isJSONNullRaw(raw) {
		mainSrc, err := parseRawObject(raw, u)
		if err != nil {
			return nil, u
		}
		mainOut := make(map[string]any)
		for _, field := range []struct{ from, to string }{
			{"code", "code"},
			{"firstName", "first_name"},
			{"lastName", "last_name"},
			{"birthdate", "birth_date"},
			{"birthplace", "birth_place"},
			{"gender", "gender"},
			{"citizenship", "citizenship"},
			{"maritalStatus", "marital_status"},
			{"maritalStatusStartDate", "marital_status_start_date"},
			{"status", "status"},
		} {
			if err := copyString(mainOut, mainSrc, field.from, field.to, u); err != nil {
				return nil, err
			}
		}
		if err := copyScalar(mainOut, mainSrc, "activeCapacity", "active_capacity", u); err != nil {
			return nil, err
		}
		if err := copyBool(mainOut, mainSrc, "valid", "valid", u); err != nil {
			return nil, err
		}
		citizenships, present, err := arrayMember(mainSrc, "otherCitizenships", u)
		if err != nil {
			return nil, err
		}
		if present {
			cleanedList := make([]any, 0, len(citizenships))
			for _, element := range citizenships {
				cleaned, keep, err := cleanPassThrough(element, u)
				if err != nil {
					return nil, err
				}
				if keep {
					cleanedList = append(cleanedList, cleaned)
				}
			}
			mainOut["other_citizenships"] = cleanedList
		}
		out["main_data"] = mainOut
	}

	if raw, ok := src["address"]; ok && !isJSONNullRaw(raw) {
		addrSrc, err := parseRawObject(raw, u)
		if err != nil {
			return nil, u
		}
		addrOut := make(map[string]any)
		if err := copyString(addrOut, addrSrc, "address", "address", u); err != nil {
			return nil, err
		}
		if err := copyString(addrOut, addrSrc, "startDate", "start_date", u); err != nil {
			return nil, err
		}
		if err := copyScalar(addrOut, addrSrc, "endDate", "end_date", u); err != nil {
			return nil, err
		}
		out["address"] = addrOut
	}

	if list, present, err := arrayMember(src, "formerResidences", u); err != nil {
		return nil, err
	} else if present {
		items := make([]any, 0, len(list))
		for _, element := range list {
			itemSrc, err := parseRawObject(element, u)
			if err != nil {
				return nil, u
			}
			item := make(map[string]any)
			if err := copyString(item, itemSrc, "contactText", "address", u); err != nil {
				return nil, err
			}
			if err := copyString(item, itemSrc, "contactType", "contact_type", u); err != nil {
				return nil, err
			}
			if err := copyString(item, itemSrc, "contactStart", "contact_start", u); err != nil {
				return nil, err
			}
			if err := copyString(item, itemSrc, "contactEnd", "contact_end", u); err != nil {
				return nil, err
			}
			if err := copyInt(item, itemSrc, "errorCode", "error_code", u); err != nil {
				return nil, err
			}
			for _, field := range []struct{ from, to string }{
				{"contactCode", "contact_code"},
				{"contactId", "contact_id"},
				{"contactOffice", "contact_office"},
				{"contactState", "contact_state"},
				{"registryKey", "registry_key"},
			} {
				if err := copyScalar(item, itemSrc, field.from, field.to, u); err != nil {
					return nil, err
				}
			}
			items = append(items, item)
		}
		out["former_residences"] = items
	}

	if list, present, err := arrayMember(src, "documents", u); err != nil {
		return nil, err
	} else if present {
		items := make([]any, 0, len(list))
		for _, element := range list {
			itemSrc, err := parseRawObject(element, u)
			if err != nil {
				return nil, u
			}
			item := make(map[string]any)
			if err := copyString(item, itemSrc, "number", "number", u); err != nil {
				return nil, err
			}
			if rawType, ok := itemSrc["type"]; ok && !isJSONNullRaw(rawType) {
				typ, err := projectClassifier(rawType, u)
				if err != nil {
					return nil, err
				}
				item["type"] = typ
			}
			if err := copyString(item, itemSrc, "startDate", "start_date", u); err != nil {
				return nil, err
			}
			if err := copyString(item, itemSrc, "endDate", "end_date", u); err != nil {
				return nil, err
			}
			if err := copyString(item, itemSrc, "issuingAuthority", "issuing_authority", u); err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		out["documents"] = items
	}

	if list, present, err := arrayMember(src, "children", u); err != nil {
		return nil, err
	} else if present {
		items := make([]any, 0, len(list))
		for _, element := range list {
			itemSrc, err := parseRawObject(element, u)
			if err != nil {
				return nil, u
			}
			item, err := projectRelative(itemSrc, u)
			if err != nil {
				return nil, err
			}
			if err := addCustody(item, itemSrc, u); err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		out["children"] = items
	}

	if list, present, err := arrayMember(src, "parents", u); err != nil {
		return nil, err
	} else if present {
		items := make([]any, 0, len(list))
		for _, element := range list {
			itemSrc, err := parseRawObject(element, u)
			if err != nil {
				return nil, u
			}
			item, err := projectRelative(itemSrc, u)
			if err != nil {
				return nil, err
			}
			if rawRole, ok := itemSrc["role"]; ok && !isJSONNullRaw(rawRole) {
				role, err := projectClassifier(rawRole, u)
				if err != nil {
					return nil, err
				}
				item["role"] = role
			}
			if err := addCustody(item, itemSrc, u); err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		out["parents"] = items
	}

	for _, pair := range []struct{ from, to string }{
		{"spouses", "spouses"},
		{"formerSpouses", "former_spouses"},
	} {
		list, present, err := arrayMember(src, pair.from, u)
		if err != nil {
			return nil, err
		}
		if !present {
			continue
		}
		items := make([]any, 0, len(list))
		for _, element := range list {
			itemSrc, err := parseRawObject(element, u)
			if err != nil {
				return nil, u
			}
			item, err := projectRelative(itemSrc, u)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		out[pair.to] = items
	}

	if list, present, err := arrayMember(src, "otherNames", u); err != nil {
		return nil, err
	} else if present {
		items := make([]any, 0, len(list))
		for _, element := range list {
			itemSrc, err := parseRawObject(element, u)
			if err != nil {
				return nil, u
			}
			item := make(map[string]any)
			if err := copyString(item, itemSrc, "firstName", "first_name", u); err != nil {
				return nil, err
			}
			if err := copyString(item, itemSrc, "lastName", "last_name", u); err != nil {
				return nil, err
			}
			if err := copyString(item, itemSrc, "startDate", "start_date", u); err != nil {
				return nil, err
			}
			if rawDocument, ok := itemSrc["document"]; ok && !isJSONNullRaw(rawDocument) {
				doc, err := projectClassifier(rawDocument, u)
				if err != nil {
					return nil, err
				}
				item["document"] = doc
			}
			items = append(items, item)
		}
		out["other_names"] = items
	}

	for _, pair := range []struct{ from, to string }{
		{"custodies", "custodies"},
		{"placeOfStay", "place_of_stay"},
		{"registeredPartners", "registered_partners"},
		{"formerRegisteredPartners", "former_registered_partners"},
		{"deceasedChildren", "deceased_children"},
		{"warning", "warning"},
	} {
		raw, ok := src[pair.from]
		if !ok || isJSONNullRaw(raw) {
			continue
		}
		cleaned, keep, err := cleanPassThrough(raw, u)
		if err != nil {
			return nil, err
		}
		if keep {
			out[pair.to] = cleaned
		}
	}

	if err := copyBool(out, src, "eresident", "e_resident", u); err != nil {
		return nil, err
	}
	if err := copyBool(out, src, "internationalMinor", "international_minor", u); err != nil {
		return nil, err
	}
	return out, nil
}

func addCustody(item map[string]any, itemSrc map[string]json.RawMessage, unreadable error) error {
	custody, present, err := projectCustodyArray(itemSrc, "rightOfCustody", "right_of_custody", unreadable)
	if err != nil {
		return err
	}
	if present {
		for k, v := range custody {
			item[k] = v
		}
	}
	return nil
}

// projectProperties projects GET /api/property/all without residentsListPdf.
func projectProperties(body []byte) (map[string]any, error) {
	u := errUnreadableProperties
	src, err := parseRawObject(body, u)
	if err != nil {
		return nil, u
	}
	out := make(map[string]any)
	list, present, err := arrayMember(src, "properties", u)
	if err != nil {
		return nil, err
	}
	if !present {
		return out, nil
	}
	properties := make([]any, 0, len(list))
	for _, element := range list {
		itemSrc, err := parseRawObject(element, u)
		if err != nil {
			return nil, u
		}
		item := make(map[string]any)
		for _, field := range []struct{ from, to string }{
			{"address", "address"},
			{"adsOid", "ads_oid"},
			{"code", "code"},
			{"number", "number"},
			{"registryCode", "registry_code"},
			{"validity", "validity"},
		} {
			if err := copyScalar(item, itemSrc, field.from, field.to, u); err != nil {
				return nil, err
			}
		}
		residentsSrc, ok, err := objectMember(itemSrc, "residents", u)
		if err != nil {
			return nil, err
		}
		if ok {
			residentsList, present, err := arrayMember(residentsSrc, "residents", u)
			if err != nil {
				return nil, err
			}
			if present {
				residents := make([]any, 0, len(residentsList))
				for _, residentElement := range residentsList {
					residentSrc, err := parseRawObject(residentElement, u)
					if err != nil {
						return nil, u
					}
					resident := make(map[string]any)
					for _, field := range []struct{ from, to string }{
						{"firstName", "first_name"},
						{"lastName", "last_name"},
						{"code", "code"},
						{"residenceStartDate", "residence_start_date"},
						{"personStatus", "person_status"},
						{"entryStatus", "entry_status"},
					} {
						if err := copyScalar(resident, residentSrc, field.from, field.to, u); err != nil {
							return nil, err
						}
					}
					residents = append(residents, resident)
				}
				item["residents"] = map[string]any{"residents": residents}
			}
		}
		properties = append(properties, item)
	}
	out["properties"] = properties
	return out, nil
}

// withinBudget reports whether v marshals within the result budget.
func withinBudget(v any) (bool, error) {
	encoded, err := json.Marshal(v)
	if err != nil {
		return false, tara.Errf(tara.CodeUpstream, "result does not marshal")
	}
	return len(encoded) <= maxResultBytes, nil
}

func setLeftOut(out map[string]any, left []string) {
	if len(left) == 0 {
		delete(out, "left_out")
		return
	}
	out["left_out"] = append([]string(nil), left...)
}

// fitPerson trims the projected answer under ResultLimit and records every
// omitted part in left_out. It never silently truncates.
func fitPerson(out map[string]any) (map[string]any, error) {
	ok, err := withinBudget(out)
	if err != nil {
		return nil, err
	}
	if ok {
		return out, nil
	}
	var left []string
	for _, key := range []string{
		"warning", "custodies", "place_of_stay", "registered_partners",
		"former_registered_partners", "deceased_children",
	} {
		if _, present := out[key]; !present {
			continue
		}
		delete(out, key)
		left = append(left, key)
		setLeftOut(out, left)
		if ok, err := withinBudget(out); err != nil {
			return nil, err
		} else if ok {
			return out, nil
		}
	}
	if mainData, ok := out["main_data"].(map[string]any); ok {
		if _, present := mainData["other_citizenships"]; present {
			delete(mainData, "other_citizenships")
			left = append(left, "other_citizenships")
			setLeftOut(out, left)
			if ok, err := withinBudget(out); err != nil {
				return nil, err
			} else if ok {
				return out, nil
			}
		}
	}
	for _, key := range []string{
		"former_residences", "documents", "other_names", "spouses",
		"former_spouses", "children", "parents",
	} {
		if ok, err := withinBudget(out); err != nil {
			return nil, err
		} else if ok {
			return out, nil
		}
		left, _, err = trimArray(out, key, "items", left)
		if err != nil {
			return nil, err
		}
	}
	if ok, err := withinBudget(out); err != nil {
		return nil, err
	} else if !ok {
		return nil, tara.Errf(tara.CodeUpstream, "result too large")
	}
	return out, nil
}

// fitProperties trims whole properties from the end under ResultLimit and
// records how many were left out.
func fitProperties(out map[string]any) (map[string]any, error) {
	ok, err := withinBudget(out)
	if err != nil {
		return nil, err
	}
	if ok {
		return out, nil
	}
	if _, _, err := trimArray(out, "properties", "properties", nil); err != nil {
		return nil, err
	}
	if ok, err := withinBudget(out); err != nil {
		return nil, err
	} else if !ok {
		return nil, tara.Errf(tara.CodeUpstream, "result too large")
	}
	return out, nil
}

// trimArray drops whole items from the end of out[key] until the answer fits
// or the array is empty, and records the dropped count in left_out.
func trimArray(out map[string]any, key, label string, left []string) ([]string, bool, error) {
	arr, ok := out[key].([]any)
	if !ok || len(arr) == 0 {
		return left, false, nil
	}
	original := len(arr)
	try := func(keep int) (bool, error) {
		out[key] = arr[:keep]
		candidate := make([]string, 0, len(left)+1)
		candidate = append(candidate, left...)
		if keep < original {
			description := fmt.Sprintf("%s: %d of %d %s left out", key, original-keep, original, label)
			candidate = append(candidate, description)
		}
		setLeftOut(out, candidate)
		return withinBudget(out)
	}
	zeroFits, err := try(0)
	if err != nil {
		return left, false, err
	}
	if !zeroFits {
		left = append(left, fmt.Sprintf("%s: %d of %d %s left out", key, original, original, label))
		setLeftOut(out, left)
		return left, true, nil
	}
	low, high := 0, original
	for low+1 < high {
		mid := (low + high) / 2
		fits, err := try(mid)
		if err != nil {
			return left, false, err
		}
		if fits {
			low = mid
		} else {
			high = mid
		}
	}
	if _, err := try(low); err != nil {
		return left, false, err
	}
	if low < original {
		left = append(left, fmt.Sprintf("%s: %d of %d %s left out", key, original-low, original, label))
		setLeftOut(out, left)
	}
	return left, low < original, nil
}

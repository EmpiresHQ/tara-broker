package rahvastikuregister

import (
	"context"
	"encoding/json"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

var errUnreadableApplications = tara.Errf(tara.CodeUpstream, "unreadable applications")

// handleApplications lists the person's applications and those waiting for
// consent. One request per call; the shared account and role check comes first.
func (s *Service) handleApplications(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	var in struct{}
	if err := service.DecodeArgs(args, &in); err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	if _, err := s.usableAccount(ctx, op.Client); err != nil {
		return nil, err
	}
	resp, err := doJSON(ctx, op.Client, "applications", nil, nil)
	if err != nil {
		return nil, err
	}
	if err := readStatus(resp.Status); err != nil {
		return nil, err
	}
	out, err := projectApplications(resp.Body)
	if err != nil {
		return nil, err
	}
	if err := service.CheckSize(out); err != nil {
		return nil, err
	}
	return out, nil
}

// projectApplications projects GET /api/application/all to the listed fields.
func projectApplications(body []byte) (map[string]any, error) {
	u := errUnreadableApplications
	src, err := parseRawObject(body, u)
	if err != nil {
		return nil, u
	}
	out := make(map[string]any)

	applications, err := projectApplicationList(src, "applications", u)
	if err != nil {
		return nil, err
	}
	out["applications"] = applications

	for _, section := range []struct {
		from string
		to   string
	}{
		{"applicationsWaitingForApproval", "applications_waiting_for_approval"},
		{"documentApplications", "document_applications"},
	} {
		items, err := projectNotDescribed(src, section.from, u)
		if err != nil {
			return nil, err
		}
		out[section.to] = map[string]any{
			"not_described": true,
			"items":         items,
		}
	}
	return out, nil
}

func projectApplicationList(src map[string]json.RawMessage, key string, unreadable error) ([]any, error) {
	raw, ok := src[key]
	if !ok || isJSONNullRaw(raw) {
		return nil, unreadable
	}
	list, err := parseRawArray(raw, unreadable)
	if err != nil {
		return nil, unreadable
	}
	out := make([]any, 0, len(list))
	for _, element := range list {
		item, err := projectApplication(element, unreadable)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func projectApplication(raw json.RawMessage, unreadable error) (map[string]any, error) {
	src, err := parseRawObject(raw, unreadable)
	if err != nil {
		return nil, unreadable
	}
	out := make(map[string]any)
	if err := putRequiredInt(out, src, "applicationId", "application_id", unreadable); err != nil {
		return nil, err
	}
	if err := putRequiredScalar(out, src, "applicationNr", "application_nr", unreadable); err != nil {
		return nil, err
	}
	if err := putRequiredNonEmptyString(out, src, "applicationType", "application_type", unreadable); err != nil {
		return nil, err
	}
	status, err := requiredNonEmptyStringValue(src, "applicationStatus", unreadable)
	if err != nil {
		return nil, err
	}
	out["application_status"] = applicationStatusWord(status)
	if err := putRequiredScalar(out, src, "applicationInfo", "application_info", unreadable); err != nil {
		return nil, err
	}
	for _, field := range []struct{ from, to string }{
		{"applicationSubtype", "application_subtype"},
		{"issueDate", "issue_date"},
		{"applicationClosedDate", "application_closed_date"},
		{"authority", "authority"},
		{"standardFormType", "standard_form_type"},
	} {
		if err := copyScalar(out, src, field.from, field.to, unreadable); err != nil {
			return nil, err
		}
	}
	for _, field := range []struct{ from, to string }{
		{"submitDate", "submit_date"},
		{"lastUpdate", "last_update"},
	} {
		if err := putRequiredNonEmptyString(out, src, field.from, field.to, unreadable); err != nil {
			return nil, err
		}
	}
	if err := putRequiredBool(out, src, "currentUserApplication", "current_user_application", unreadable); err != nil {
		return nil, err
	}
	if err := putRequiredBool(out, src, "deletable", "deletable", unreadable); err != nil {
		return nil, err
	}
	applicantRaw, ok := src["applicant"]
	if !ok || isJSONNullRaw(applicantRaw) {
		return nil, unreadable
	}
	applicantSrc, err := parseRawObject(applicantRaw, unreadable)
	if err != nil {
		return nil, unreadable
	}
	applicant := make(map[string]any)
	if err := putRequiredNonEmptyString(applicant, applicantSrc, "code", "code", unreadable); err != nil {
		return nil, err
	}
	if err := putRequiredString(applicant, applicantSrc, "firstName", "first_name", unreadable); err != nil {
		return nil, err
	}
	if err := putRequiredString(applicant, applicantSrc, "lastName", "last_name", unreadable); err != nil {
		return nil, err
	}
	if err := putRequiredBool(applicant, applicantSrc, "valid", "valid", unreadable); err != nil {
		return nil, err
	}
	out["applicant"] = applicant
	rawComments, ok := src["comments"]
	if !ok || isJSONNullRaw(rawComments) {
		return nil, unreadable
	}
	list, err := parseRawArray(rawComments, unreadable)
	if err != nil {
		return nil, unreadable
	}
	comments := make([]string, 0, len(list))
	for _, element := range list {
		if isJSONNullRaw(element) {
			return nil, unreadable
		}
		var comment string
		if err := json.Unmarshal(element, &comment); err != nil {
			return nil, unreadable
		}
		comments = append(comments, comment)
	}
	out["comments"] = comments
	return out, nil
}

func applicationStatusWord(code string) string {
	switch code {
	case "1":
		return "on hold"
	case "2":
		return "incomplete"
	case "3":
		return "signing"
	case "5":
		return "cancelled"
	case "6":
		return "in review"
	case "7":
		return "finished"
	case "8":
		return "returned"
	default:
		return code
	}
}

func projectNotDescribed(src map[string]json.RawMessage, key string, unreadable error) ([]any, error) {
	raw, ok := src[key]
	if !ok || isJSONNullRaw(raw) {
		return nil, unreadable
	}
	list, err := parseRawArray(raw, unreadable)
	if err != nil {
		return nil, unreadable
	}
	out := make([]any, 0, len(list))
	for _, element := range list {
		cleaned, keep, err := cleanPassThrough(element, unreadable)
		if err != nil {
			return nil, err
		}
		if keep {
			out = append(out, cleaned)
		}
	}
	return out, nil
}

// requiredString reads a required non-null string member.
func requiredString(src map[string]json.RawMessage, key string, unreadable error) (string, error) {
	raw, ok := src[key]
	if !ok || isJSONNullRaw(raw) {
		return "", unreadable
	}
	return optionalString(src, key, unreadable)
}

func requiredNonEmptyStringValue(src map[string]json.RawMessage, key string, unreadable error) (string, error) {
	value, err := requiredString(src, key, unreadable)
	if err != nil || value == "" {
		return "", unreadable
	}
	return value, nil
}

func putRequiredString(out map[string]any, src map[string]json.RawMessage, from, to string, unreadable error) error {
	if _, ok := src[from]; !ok || isJSONNullRaw(src[from]) {
		return unreadable
	}
	return copyString(out, src, from, to, unreadable)
}

func putRequiredNonEmptyString(out map[string]any, src map[string]json.RawMessage, from, to string, unreadable error) error {
	value, err := requiredNonEmptyStringValue(src, from, unreadable)
	if err != nil {
		return err
	}
	out[to] = value
	return nil
}

func putRequiredScalar(out map[string]any, src map[string]json.RawMessage, from, to string, unreadable error) error {
	if _, ok := src[from]; !ok || isJSONNullRaw(src[from]) {
		return unreadable
	}
	return copyScalar(out, src, from, to, unreadable)
}

func putRequiredInt(out map[string]any, src map[string]json.RawMessage, from, to string, unreadable error) error {
	if _, ok := src[from]; !ok || isJSONNullRaw(src[from]) {
		return unreadable
	}
	return copyInt(out, src, from, to, unreadable)
}

func putRequiredBool(out map[string]any, src map[string]json.RawMessage, from, to string, unreadable error) error {
	if _, ok := src[from]; !ok || isJSONNullRaw(src[from]) {
		return unreadable
	}
	return copyBool(out, src, from, to, unreadable)
}

// copyUnknownValue keeps any non-null JSON value unchanged; null is omitted.
func copyUnknownValue(out map[string]any, src map[string]json.RawMessage, from, to string) {
	raw, ok := src[from]
	if !ok || isJSONNullRaw(raw) {
		return
	}
	out[to] = json.RawMessage(append([]byte(nil), raw...))
}

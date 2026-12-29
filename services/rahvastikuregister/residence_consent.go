package rahvastikuregister

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	answerResidenceConsentTool = "answer_residence_consent"

	residenceActionAgree  = "agree"
	residenceActionRefuse = "refuse"

	residenceApplicationType      = "A01"
	residenceApplicationsEndpoint = "residence_applications"
	residenceDetailEndpoint       = "residence_detail"
	residenceConfirmEndpoint      = "residence_confirm"
	residenceCancelEndpoint       = "residence_cancel"

	residenceConfirmBody = `{"observe":"response"}`
	residenceConfirmPath = "/api/application/residence/confirm/"
	residenceCancelPath  = "/api/application/residence/cancel/"

	residenceLegalNotice = "This is a legal act: your answer agrees to or refuses another person's application to register a residence at your address."
)

var (
	errResidenceUnreadable     = tara.Errf(tara.CodeUpstream, "unreadable residence application")
	errResidenceArgs           = tara.Errf(tara.CodeBadRequest, "invalid arguments")
	errResidenceTarget         = tara.Errf(tara.CodeBadRequest, "the waiting list has no single entry for this application")
	errResidenceType           = tara.Errf(tara.CodeBadRequest, "only residence registration applications (A01) can be answered")
	errResidenceDetailMismatch = tara.Errf(tara.CodeBadRequest, "the residence application detail does not match the waiting entry")
	errResidenceRefused        = tara.Errf(tara.CodeResourceDenied, "the portal refused this application answer")
	errResidenceUnknown        = tara.Errf(tara.CodeDeliveryUnknown, "%s", tara.PortalUnknownMessage)
	errResidencePlan           = tara.Errf(tara.CodeUpstream, "invalid preview")
	errResidenceConfirmBody    = errors.New("invalid residence confirmation body")
)

type answerResidenceConsentArgs struct {
	ApplicationID *int64  `json:"application_id"`
	Action        *string `json:"action"`
}

type residencePerson struct {
	Code      string `json:"code"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Valid     bool   `json:"valid"`
}

type residenceConsentRequest struct {
	Method string          `json:"method"`
	Path   string          `json:"path"`
	Body   json.RawMessage `json:"body,omitempty"`
}

type residenceConsentPreview struct {
	Action            string                  `json:"action"`
	LegalNotice       string                  `json:"legal_notice"`
	ApplicationID     int64                   `json:"application_id"`
	ApplicationType   string                  `json:"application_type"`
	ApplicationStatus string                  `json:"application_status"`
	Address           string                  `json:"address"`
	Applicant         residencePerson         `json:"applicant"`
	People            []residencePerson       `json:"people"`
	Request           residenceConsentRequest `json:"request"`
}

type residenceConsentState struct {
	Waiting           json.RawMessage   `json:"waiting"`
	ApplicationID     int64             `json:"application_id"`
	ApplicationStatus string            `json:"application_status"`
	Address           string            `json:"address"`
	Applicant         residencePerson   `json:"applicant"`
	People            []residencePerson `json:"people"`
}

type residenceWaitingRow struct {
	ID   int64
	Type string
	Raw  json.RawMessage
}

type residenceDetail struct {
	ApplicationID int64
	Status        string
	Address       string
	Applicant     residencePerson
	People        []residencePerson
}

type residenceConsentPlan struct {
	Preview  residenceConsentPreview
	Endpoint string
	PathArgs map[string]string
	Body     []byte
	State    []byte
	Action   string
}

// residencePlannedClient carries the plan built by the confirming Handler
// into Dispatch in the same operation. It changes nothing about the portal.
type residencePlannedClient struct {
	tara.Client
	args []byte
	plan *residenceConsentPlan
}

func decodeAnswerResidenceConsentArgs(args json.RawMessage) (answerResidenceConsentArgs, error) {
	var in answerResidenceConsentArgs
	if err := service.DecodeArgs(args, &in); err != nil {
		return in, err
	}
	if in.ApplicationID == nil || *in.ApplicationID <= 0 {
		return in, errResidenceArgs
	}
	if in.Action == nil || (*in.Action != residenceActionAgree && *in.Action != residenceActionRefuse) {
		return in, errResidenceArgs
	}
	return in, nil
}

// handleAnswerResidenceConsent previews one residence consent answer and
// returns the private waiting-list and detail state the broker compares.
func (s *Service) handleAnswerResidenceConsent(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	in, err := decodeAnswerResidenceConsentArgs(args)
	if err != nil {
		return nil, err
	}
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	plan, err := s.residenceConsentPlan(ctx, op, in)
	if err != nil {
		return nil, err
	}
	op.Action = *in.Action
	base := op.Client
	if planned, ok := base.(*residencePlannedClient); ok && planned != nil {
		base = planned.Client
	}
	op.Client = &residencePlannedClient{
		Client: base,
		args:   append([]byte(nil), args...),
		plan:   plan,
	}
	return service.Preview{Preview: plan.Preview, State: plan.State}, nil
}

func (s *Service) residenceConsentPlan(ctx context.Context, op *tara.Op, in answerResidenceConsentArgs) (*residenceConsentPlan, error) {
	if _, err := s.usableAccount(ctx, op.Client); err != nil {
		return nil, err
	}
	resp, err := doJSON(ctx, op.Client, residenceApplicationsEndpoint, nil, nil)
	if err != nil {
		return nil, err
	}
	if err := readStatus(resp.Status); err != nil {
		return nil, err
	}
	waiting, err := parseResidenceWaiting(resp.Body)
	if err != nil {
		return nil, err
	}
	matches := 0
	var entry residenceWaitingRow
	for _, item := range waiting {
		if item.ID == *in.ApplicationID {
			matches++
			entry = item
		}
	}
	if matches != 1 {
		return nil, errResidenceTarget
	}
	if entry.Type != residenceApplicationType {
		return nil, errResidenceType
	}

	idText := strconv.FormatInt(*in.ApplicationID, 10)
	detailResp, err := doJSON(ctx, op.Client, residenceDetailEndpoint, map[string]string{"id": idText}, nil)
	if err != nil {
		return nil, err
	}
	if err := readStatus(detailResp.Status); err != nil {
		return nil, err
	}
	detail, err := parseResidenceDetail(detailResp.Body)
	if err != nil {
		return nil, err
	}
	if detail.ApplicationID != *in.ApplicationID {
		return nil, errResidenceDetailMismatch
	}

	state, err := json.Marshal(residenceConsentState{
		Waiting:           entry.Raw,
		ApplicationID:     detail.ApplicationID,
		ApplicationStatus: detail.Status,
		Address:           detail.Address,
		Applicant:         detail.Applicant,
		People:            detail.People,
	})
	if err != nil || len(state) == 0 {
		return nil, tara.Errf(tara.CodeUpstream, "result does not marshal")
	}

	var endpoint, method, pathPrefix string
	var body []byte
	action := *in.Action
	if action == residenceActionAgree {
		endpoint = residenceConfirmEndpoint
		method = http.MethodPut
		pathPrefix = residenceConfirmPath
		body = []byte(residenceConfirmBody)
	} else {
		endpoint = residenceCancelEndpoint
		method = http.MethodDelete
		pathPrefix = residenceCancelPath
	}
	request := residenceConsentRequest{Method: method, Path: pathPrefix + idText}
	if body != nil {
		request.Body = json.RawMessage(append([]byte(nil), body...))
	}
	preview := residenceConsentPreview{
		Action:            action,
		LegalNotice:       residenceLegalNotice,
		ApplicationID:     detail.ApplicationID,
		ApplicationType:   residenceApplicationType,
		ApplicationStatus: applicationStatusWord(detail.Status),
		Address:           detail.Address,
		Applicant:         detail.Applicant,
		People:            detail.People,
		Request:           request,
	}
	return &residenceConsentPlan{
		Preview:  preview,
		Endpoint: endpoint,
		PathArgs: map[string]string{"id": idText},
		Body:     body,
		State:    state,
		Action:   action,
	}, nil
}

func parseResidenceWaiting(body []byte) ([]residenceWaitingRow, error) {
	u := errResidenceUnreadable
	src, err := parseRawObject(body, u)
	if err != nil {
		return nil, u
	}
	raw, ok := src["applicationsWaitingForApproval"]
	if !ok || isJSONNullRaw(raw) {
		return nil, u
	}
	list, err := parseRawArray(raw, u)
	if err != nil {
		return nil, u
	}
	out := make([]residenceWaitingRow, 0, len(list))
	for _, element := range list {
		item, err := parseRawObject(element, u)
		if err != nil {
			return nil, u
		}
		id, err := requiredResidenceInt64(item, "applicationId", u)
		if err != nil {
			return nil, u
		}
		typ, err := requiredNonEmptyStringValue(item, "applicationType", u)
		if err != nil {
			return nil, u
		}
		canonical, err := canonicalJSONRaw(element)
		if err != nil {
			return nil, u
		}
		out = append(out, residenceWaitingRow{ID: id, Type: typ, Raw: canonical})
	}
	return out, nil
}

func parseResidenceDetail(body []byte) (residenceDetail, error) {
	u := errResidenceUnreadable
	src, err := parseRawObject(body, u)
	if err != nil {
		return residenceDetail{}, u
	}
	var detail residenceDetail
	if detail.ApplicationID, err = requiredResidenceInt64(src, "applicationId", u); err != nil {
		return residenceDetail{}, u
	}
	if detail.Status, err = requiredNonEmptyStringValue(src, "applicationStatus", u); err != nil {
		return residenceDetail{}, u
	}
	if detail.Address, err = requiredString(src, "address", u); err != nil {
		return residenceDetail{}, u
	}
	if strings.TrimSpace(detail.Address) == "" {
		return residenceDetail{}, u
	}
	applicantRaw, ok := src["applicant"]
	if !ok || isJSONNullRaw(applicantRaw) {
		return residenceDetail{}, u
	}
	if detail.Applicant, err = parseResidencePerson(applicantRaw, false); err != nil {
		return residenceDetail{}, err
	}
	if _, err := requiredString(src, "authority", u); err != nil {
		return residenceDetail{}, u
	}
	if err := validateResidenceCancelDate(src, u); err != nil {
		return residenceDetail{}, u
	}
	if _, err := requiredResidenceBool(src, "deletable", u); err != nil {
		return residenceDetail{}, u
	}
	if _, err := requiredResidenceBool(src, "hasSigned", u); err != nil {
		return residenceDetail{}, u
	}
	peopleRaw, ok := src["peopleRequiringApproval"]
	if !ok || isJSONNullRaw(peopleRaw) {
		return residenceDetail{}, u
	}
	list, err := parseRawArray(peopleRaw, u)
	if err != nil {
		return residenceDetail{}, u
	}
	detail.People = make([]residencePerson, 0, len(list))
	for _, element := range list {
		person, err := parseResidencePerson(element, true)
		if err != nil {
			return residenceDetail{}, err
		}
		detail.People = append(detail.People, person)
	}
	return detail, nil
}

func parseResidencePerson(raw json.RawMessage, withFiles bool) (residencePerson, error) {
	u := errResidenceUnreadable
	src, err := parseRawObject(raw, u)
	if err != nil {
		return residencePerson{}, u
	}
	var person residencePerson
	if person.Code, err = requiredNonEmptyStringValue(src, "code", u); err != nil {
		return residencePerson{}, u
	}
	if person.FirstName, err = requiredString(src, "firstName", u); err != nil {
		return residencePerson{}, u
	}
	if person.LastName, err = requiredString(src, "lastName", u); err != nil {
		return residencePerson{}, u
	}
	if strings.TrimSpace(person.FirstName) == "" && strings.TrimSpace(person.LastName) == "" {
		return residencePerson{}, u
	}
	if person.Valid, err = requiredResidenceBool(src, "valid", u); err != nil {
		return residencePerson{}, u
	}
	if withFiles {
		filesRaw, ok := src["files"]
		if !ok || isJSONNullRaw(filesRaw) {
			return residencePerson{}, u
		}
		if _, err := parseRawArray(filesRaw, u); err != nil {
			return residencePerson{}, u
		}
	}
	return person, nil
}

func requiredResidenceInt64(src map[string]json.RawMessage, key string, unreadable error) (int64, error) {
	raw, ok := src[key]
	if !ok || isJSONNullRaw(raw) {
		return 0, unreadable
	}
	trimmed := string(bytes.TrimSpace(raw))
	if trimmed == "" {
		return 0, unreadable
	}
	n, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil {
		return 0, unreadable
	}
	return n, nil
}

func requiredResidenceBool(src map[string]json.RawMessage, key string, unreadable error) (bool, error) {
	raw, ok := src[key]
	if !ok || isJSONNullRaw(raw) {
		return false, unreadable
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, unreadable
	}
	return value, nil
}

func validateResidenceCancelDate(src map[string]json.RawMessage, unreadable error) error {
	raw, ok := src["cancelDate"]
	if !ok {
		return unreadable
	}
	if isJSONNullRaw(raw) {
		return nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return unreadable
	}
	return nil
}

// dispatchAnswerResidenceConsent sends exactly one confirmed answer and never
// repeats it. Any 2xx is accepted without inventing response fields.
func (s *Service) dispatchAnswerResidenceConsent(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
	if err := service.CheckOp(op); err != nil {
		return nil, err
	}
	planned, ok := op.Client.(*residencePlannedClient)
	if !ok || planned == nil || planned.plan == nil || !bytes.Equal(planned.args, args) {
		return nil, errResidencePlan
	}
	plan := planned.plan
	planned.plan = nil
	op.Client = planned.Client
	op.Action = plan.Action
	resp, err := doJSON(ctx, op.Client, plan.Endpoint, plan.PathArgs, plan.Body)
	if err != nil {
		switch tara.CodeOf(err) {
		case tara.CodeBadRequest, tara.CodeDenied, tara.CodeNotConnected, tara.CodeActorRefused:
			return nil, err
		default:
			return nil, errResidenceUnknown
		}
	}
	switch {
	case resp.Status >= http.StatusOK && resp.Status < http.StatusMultipleChoices:
		return service.WriteResult{Status: "accepted"}, nil
	case resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden:
		return nil, tara.ErrMaybeExpired
	case resp.Status >= http.StatusBadRequest && resp.Status < http.StatusInternalServerError:
		return nil, errResidenceRefused
	default:
		return nil, errResidenceUnknown
	}
}

// validateResidenceConfirmBody accepts exactly the page's JSON body.
func validateResidenceConfirmBody(body []byte) error {
	if !bytes.Equal(body, []byte(residenceConfirmBody)) {
		return errResidenceConfirmBody
	}
	return nil
}

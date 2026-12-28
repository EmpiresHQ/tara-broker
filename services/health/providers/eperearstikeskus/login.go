package eperearstikeskus

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/providers/direct"
)

const (
	// bindingKey is the stable direct binding key of contracts section 6.
	bindingKey = "native"

	qrInitKey    = "qr-init"
	qrRefreshKey = "qr-refresh"
	qrStatusKey  = "qr-status"

	cardChallengeKey = "card-challenge"
	cardAuthKey      = "card-auth"

	expectedRefreshMS = 1000
	expectedPollMS    = 3000
)

// Fixed failures of an unreadable or refused login answer. The direct
// provider adds the fixed phase name; no portal value enters them.
var (
	errQRMalformed   = errors.New("eperearstikeskus: the QR login answer was not understood")
	errCardMalformed = errors.New("eperearstikeskus: the ID card login answer was not understood")
	errCardRefused   = errors.New("eperearstikeskus: the ID card login was refused")
)

// qrRoutes declares the three Smart-ID QR portal routes. Every QR response
// must be exactly HTTP 200 plus an ACC acknowledgment.
func qrRoutes() []authn.Route {
	return []authn.Route{
		{Key: qrInitKey, Method: "POST", Path: qrInitPath, Require200: true},
		{Key: qrRefreshKey, Method: "POST", Path: qrRefreshPath, Require200: true},
		{Key: qrStatusKey, Method: "POST", Path: qrStatusPath, Require200: true},
	}
}

// cardRoutes declares the two native ID-card portal routes. The challenge is
// a GET with no body; the submit requires exactly HTTP 200.
func cardRoutes() []authn.Route {
	return []authn.Route{
		{Key: cardChallengeKey, Method: "GET", Path: cardChallengePath},
		{Key: cardAuthKey, Method: "POST", Path: cardAuthPath, Require200: true},
	}
}

// loginBinding builds the portal's direct binding: Smart-ID QR and the local
// ID card, both over declared native portal routes. Mobile-ID stays absent.
func (s *Service) loginBinding() authn.Binding {
	return direct.Bind(bindingKey, direct.Config{
		Origin:    s.origin,
		Endpoints: append(qrRoutes(), cardRoutes()...),
		QR: func() direct.Exchange {
			return direct.Exchange{
				Init:    qrInitKey,
				Refresh: qrRefreshKey,
				Status:  qrStatusKey,
				Body: direct.FixedJSON(map[string]string{
					"application": "PATIENT",
					"uiModule":    "DESKTOP",
				}),
				Parse: parseQRStep,
			}
		},
		Card: &direct.CardFlow{
			Challenge:  cardChallengeKey,
			Submit:     cardAuthKey,
			Nonce:      parseCardNonce,
			SubmitBody: cardAuthBody,
			Completed:  parseCardAuthCompleted,
		},
	})
}

// parseCardNonce reads the challenge's nonce field. The direct provider
// validates its bounded shape before any signer call.
func parseCardNonce(body []byte) (string, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil || top == nil {
		return "", errCardMalformed
	}
	raw, ok := top["nonce"]
	if !ok {
		return "", errCardMalformed
	}
	nonce, ok := decodeJSONString(raw)
	if !ok || nonce == "" {
		return "", errCardMalformed
	}
	return nonce, nil
}

// cardAuthBody is the exact POST body of the portal's ID-card login. The Web
// eID token travels as a JSON string, not as a nested object.
type cardAuthBodyWire struct {
	Application string `json:"application"`
	UIModule    string `json:"uiModule"`
	AuthToken   string `json:"authToken"`
}

func cardAuthBody(tok authn.WebEIDToken) (any, error) {
	raw, err := json.Marshal(tok)
	if err != nil || len(raw) == 0 {
		return nil, errCardMalformed
	}
	return cardAuthBodyWire{
		Application: "PATIENT",
		UIModule:    "DESKTOP",
		AuthToken:   string(raw),
	}, nil
}

// parseCardAuthCompleted requires the portal's acknowledgment.responseCode to
// be ACC. The HTTP 200 rule itself belongs to the declared submit route.
func parseCardAuthCompleted(body []byte) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil || top == nil {
		return errCardMalformed
	}
	code, err := parseAcknowledgment(top["acknowledgment"])
	if err != nil {
		return errCardMalformed
	}
	if code != "ACC" {
		return errCardRefused
	}
	return nil
}

// parseQRStep maps one Smart-ID QR answer to the provider-neutral Step. It
// decodes only fixed fields, keeps the QR session id private and never copies
// portal text into an error or a Step.
func parseQRStep(phase direct.Phase, body []byte) (direct.Step, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil || top == nil {
		return direct.Step{}, errQRMalformed
	}
	respCode, err := parseAcknowledgment(top["acknowledgment"])
	if err != nil {
		return direct.Step{}, err
	}
	if respCode != "ACC" {
		codes, err := parseFailureCodes(top["acknowledgment"])
		if err != nil {
			return direct.Step{}, err
		}
		if phase == direct.PollStatus && onlyCode(codes, "SMART_006") {
			return direct.Step{Result: direct.ContextCheck}, nil
		}
		if hasCode(codes, "SESSION_TIMEOUT") || hasCode(codes, "TIMEOUT") {
			return direct.Step{Result: direct.Rejected, Failure: direct.LoginFailure("expired")}, nil
		}
		if hasCode(codes, "USER_REFUSED") || hasCode(codes, "USER_CANCELLED") {
			return direct.Step{Result: direct.Rejected, Failure: direct.LoginFailure("refused")}, nil
		}
		if hasCode(codes, "SMART_006") {
			return direct.Step{Result: direct.Rejected, Failure: direct.LoginFailure("expired")}, nil
		}
		return direct.Step{Result: direct.Rejected, Failure: direct.LoginFailure("refused")}, nil
	}
	dataRaw, ok := top["smartIdAuthenticateData"]
	if !ok || !isJSONObject(dataRaw) {
		return direct.Step{}, errQRMalformed
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(dataRaw, &data); err != nil || data == nil {
		return direct.Step{}, errQRMalformed
	}
	statusRaw, ok := data["status"]
	if !ok {
		return direct.Step{}, errQRMalformed
	}
	status, ok := decodeJSONString(statusRaw)
	if !ok || status == "" {
		return direct.Step{}, errQRMalformed
	}
	sessionRaw, ok := data["sessionId"]
	if !ok {
		return direct.Step{}, errQRMalformed
	}
	sessionID, ok := decodeJSONString(sessionRaw)
	if !ok || sessionID == "" {
		return direct.Step{}, errQRMalformed
	}
	refreshEvery, refreshPresent, err := parseInterval(data, "qrRefreshIntervalMs", expectedRefreshMS, phase == direct.Init)
	if err != nil {
		return direct.Step{}, err
	}
	pollEvery, pollPresent, err := parseInterval(data, "statusPollIntervalMs", expectedPollMS, phase == direct.Init)
	if err != nil {
		return direct.Step{}, err
	}
	switch status {
	case "OUTSTANDING_TRANSACTION":
		step := direct.Step{Result: direct.Pending}
		if phase == direct.Init || phase == direct.RefreshFrame {
			uriRaw, ok := data["qrCodeDataUri"]
			if !ok {
				return direct.Step{}, errQRMalformed
			}
			uri, ok := decodeJSONString(uriRaw)
			if !ok || uri == "" {
				return direct.Step{}, errQRMalformed
			}
			step.PNGDataURI = uri
		}
		if refreshPresent {
			step.RefreshEvery = refreshEvery
		}
		if pollPresent {
			step.PollEvery = pollEvery
		}
		return step, nil
	case "USER_AUTHENTICATED":
		if phase != direct.PollStatus {
			return direct.Step{}, errQRMalformed
		}
		return direct.Step{Result: direct.Authenticated}, nil
	case "USER_REFUSED", "USER_CANCELLED":
		return direct.Step{Result: direct.Rejected, Failure: direct.LoginFailure("refused")}, nil
	case "TIMEOUT", "SESSION_TIMEOUT":
		return direct.Step{Result: direct.Rejected, Failure: direct.LoginFailure("expired")}, nil
	default:
		return direct.Step{Result: direct.Rejected, Failure: direct.LoginFailure("invalid")}, nil
	}
}

// parseAcknowledgment requires an acknowledgment object with a non-empty
// responseCode and returns that code.
func parseAcknowledgment(raw json.RawMessage) (string, error) {
	if !isJSONObject(raw) {
		return "", errQRMalformed
	}
	var ack map[string]json.RawMessage
	if err := json.Unmarshal(raw, &ack); err != nil || ack == nil {
		return "", errQRMalformed
	}
	codeRaw, ok := ack["responseCode"]
	if !ok {
		return "", errQRMalformed
	}
	code, ok := decodeJSONString(codeRaw)
	if !ok || code == "" {
		return "", errQRMalformed
	}
	return code, nil
}

// parseFailureCodes reads the failure message codes from the acknowledgment
// detail list. Absent or null detail list yields no codes.
func parseFailureCodes(ackRaw json.RawMessage) ([]string, error) {
	var ack map[string]json.RawMessage
	if err := json.Unmarshal(ackRaw, &ack); err != nil || ack == nil {
		return nil, errQRMalformed
	}
	listRaw, ok := ack["acknowledgmentDetailList"]
	if !ok || isJSONNull(listRaw) {
		return nil, nil
	}
	if !isJSONArray(listRaw) {
		return nil, errQRMalformed
	}
	var list []json.RawMessage
	if err := json.Unmarshal(listRaw, &list); err != nil {
		return nil, errQRMalformed
	}
	codes := make([]string, 0, len(list))
	for _, item := range list {
		if !isJSONObject(item) {
			return nil, errQRMalformed
		}
		var detail map[string]json.RawMessage
		if err := json.Unmarshal(item, &detail); err != nil || detail == nil {
			return nil, errQRMalformed
		}
		codeRaw, ok := detail["messageCode"]
		if !ok || isJSONNull(codeRaw) {
			return nil, errQRMalformed
		}
		code, ok := decodeJSONString(codeRaw)
		if !ok || code == "" {
			return nil, errQRMalformed
		}
		codes = append(codes, code)
	}
	return codes, nil
}

func hasCode(codes []string, want string) bool {
	for _, code := range codes {
		if code == want {
			return true
		}
	}
	return false
}

func onlyCode(codes []string, want string) bool {
	seen := false
	for _, code := range codes {
		if code != want {
			return false
		}
		seen = true
	}
	return seen
}

// parseInterval reads one provider-supplied interval. The measured values are
// 1000 and 3000; any other value is malformed until seen. Only the init phase
// requires the key; later phases may omit it to keep the previous cadence.
func parseInterval(data map[string]json.RawMessage, key string, wantMS int64, required bool) (time.Duration, bool, error) {
	raw, ok := data[key]
	if !ok || isJSONNull(raw) {
		if required {
			return 0, false, errQRMalformed
		}
		return 0, false, nil
	}
	ms, ok := decodeJSONInteger(raw)
	if !ok || ms != wantMS {
		return 0, false, errQRMalformed
	}
	return time.Duration(ms) * time.Millisecond, true, nil
}

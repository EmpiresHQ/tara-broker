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

	expectedRefreshMS = 1000
	expectedPollMS    = 3000
)

// errQRMalformed is the fixed failure of an unreadable Smart-ID QR answer. The
// direct provider adds the fixed phase name; no portal value enters it.
var errQRMalformed = errors.New("eperearstikeskus: the QR login answer was not understood")

// qrRoutes declares the three Smart-ID QR portal routes. Every QR response
// must be exactly HTTP 200 plus an ACC acknowledgment.
func qrRoutes() []authn.Route {
	return []authn.Route{
		{Key: qrInitKey, Method: "POST", Path: qrInitPath, Require200: true},
		{Key: qrRefreshKey, Method: "POST", Path: qrRefreshPath, Require200: true},
		{Key: qrStatusKey, Method: "POST", Path: qrStatusPath, Require200: true},
	}
}

// loginBinding builds the portal's direct Smart-ID QR binding. It offers only
// the QR picture method; Mobile-ID and the card stay absent.
func (s *Service) loginBinding() authn.Binding {
	return direct.Bind(bindingKey, direct.Config{
		Endpoints: qrRoutes(),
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
	})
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

package eperearstikeskus

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// contextStepError marks a failed session-context read or check. The fixed
// step name is what the login view reports; the inner message stays ours.
type contextStepError struct {
	err error
}

func (e contextStepError) Error() string     { return e.err.Error() }
func (e contextStepError) Unwrap() error     { return e.err }
func (e contextStepError) LoginStep() string { return "context" }

func withContextStep(err error) error {
	if err == nil {
		return nil
	}
	return contextStepError{err: err}
}

// doctorInfo is the family doctor and practice target of the verified self
// context. Only the confirmation fields leave the plugin; personal codes,
// employee identifiers and the raw person object stay out.
type doctorInfo struct {
	gpID         int64
	name         string
	profession   string
	speciality   string
	registerID   int64
	registerCode string
}

// sessionContext is the verified self session of GET get-session-context. Its
// fields stay private to the plugin.
type sessionContext struct {
	actor         tara.Actor
	personID      int64
	termsAccepted bool
	doctor        *doctorInfo
}

// readSession performs the declared context read and applies the status table.
// The liveness caller is the only one that treats a 401 as a dead session.
func (s *Service) readSession(ctx context.Context, c tara.Client, liveness, requireTerms bool) (sessionContext, error) {
	if ctx == nil {
		return sessionContext{}, errNoContext
	}
	if c == nil {
		return sessionContext{}, errNoClient
	}
	if !validPortalOrigin(s.origin) {
		return sessionContext{}, errWrongPortalHost
	}
	header := http.Header{
		"Accept":       []string{acceptJSON},
		"Content-Type": []string{contentTypeJSON},
	}
	resp, err := c.Do(ctx, tara.Request{Endpoint: contextEndpoint, Header: header})
	if err != nil {
		return sessionContext{}, withContextStep(err)
	}
	if resp == nil {
		return sessionContext{}, withContextStep(errNoResponse)
	}
	switch resp.Status {
	case http.StatusOK:
	case http.StatusUnauthorized:
		if liveness {
			return sessionContext{}, withContextStep(tara.ErrExpired)
		}
		return sessionContext{}, withContextStep(tara.ErrMaybeExpired)
	case http.StatusForbidden:
		return sessionContext{}, withContextStep(tara.ErrMaybeExpired)
	case http.StatusNotFound:
		return sessionContext{}, withContextStep(tara.Errf(tara.CodeResourceDenied, "not found"))
	case http.StatusTooManyRequests:
		return sessionContext{}, withContextStep(tara.Errf(tara.CodeUpstream, "rate limited"))
	default:
		return sessionContext{}, withContextStep(tara.Errf(tara.CodeUpstream, "unexpected status %d", resp.Status))
	}
	sc, authenticated, err := parseContext(resp.Body)
	if err != nil {
		return sessionContext{}, withContextStep(err)
	}
	if !authenticated {
		return sessionContext{}, withContextStep(tara.ErrExpired)
	}
	if requireTerms && !sc.termsAccepted {
		return sessionContext{}, withContextStep(errTermsNotAccepted)
	}
	return sc, nil
}

// parseContext decodes GET get-session-context. Only isAuthorizedUser true is
// alive; null or false is not authenticated; a missing or wrong-typed key is
// malformed. A live session must prove self: personalCode equals
// principal.personalCode and representerPerson.personalCode, principal.id
// equals representerPerson.id, and representedInstitution is null.
func parseContext(body []byte) (sessionContext, bool, error) {
	var top map[string]json.RawMessage
	if err := service.DecodeOne(body, &top); err != nil || top == nil {
		return sessionContext{}, false, errUnreadableAnswer
	}
	flagRaw, ok := top["isAuthorizedUser"]
	if !ok {
		return sessionContext{}, false, errUnreadableAnswer
	}
	switch string(bytes.TrimSpace(flagRaw)) {
	case "null", "false":
		return sessionContext{}, false, nil
	case "true":
	default:
		return sessionContext{}, false, errUnreadableAnswer
	}
	codeRaw, ok := top["personalCode"]
	if !ok {
		return sessionContext{}, false, errUnreadableAnswer
	}
	code, ok := decodeJSONString(codeRaw)
	if !ok || !validPersonalCode(code) {
		return sessionContext{}, false, errUnreadableAnswer
	}
	principalRaw, ok := top["principal"]
	if !ok || !isJSONObject(principalRaw) {
		return sessionContext{}, false, errUnreadableAnswer
	}
	principalID, principalCode, firstName, lastName, err := parsePerson(principalRaw)
	if err != nil {
		return sessionContext{}, false, err
	}
	representerRaw, ok := top["representerPerson"]
	if !ok || !isJSONObject(representerRaw) {
		return sessionContext{}, false, errUnreadableAnswer
	}
	representerID, representerCode, _, _, err := parsePerson(representerRaw)
	if err != nil {
		return sessionContext{}, false, err
	}
	instRaw, ok := top["representedInstitution"]
	if !ok {
		return sessionContext{}, false, errUnreadableAnswer
	}
	if !isJSONNull(instRaw) {
		return sessionContext{}, false, errNotSelf
	}
	if code != principalCode || code != representerCode || principalID != representerID {
		return sessionContext{}, false, errNotSelf
	}
	termsAccepted := false
	if termsRaw, ok := top["termsOutput"]; ok && !isJSONNull(termsRaw) {
		if !isJSONObject(termsRaw) {
			return sessionContext{}, false, errUnreadableAnswer
		}
		var terms map[string]json.RawMessage
		if err := json.Unmarshal(termsRaw, &terms); err != nil || terms == nil {
			return sessionContext{}, false, errUnreadableAnswer
		}
		if accRaw, ok := terms["termsAccepted"]; ok && !isJSONNull(accRaw) {
			accepted, ok := decodeJSONBool(accRaw)
			if !ok {
				return sessionContext{}, false, errUnreadableAnswer
			}
			termsAccepted = accepted
		}
	}
	name := strings.TrimSpace(firstName)
	if last := strings.TrimSpace(lastName); last != "" {
		if name != "" {
			name += " "
		}
		name += last
	}
	doctor, err := parseDoctorContext(top)
	if err != nil {
		return sessionContext{}, false, err
	}
	return sessionContext{
		actor: tara.Actor{
			ID:       code,
			Name:     name,
			Kind:     "person",
			Relation: "SELF",
		},
		personID:      principalID,
		termsAccepted: termsAccepted,
		doctor:        doctor,
	}, true, nil
}

// parseDoctorContext reads the family doctor and practice registration of a
// self context. Null entries mean no doctor is reported; a present but
// malformed entry is refused. Personal codes and employee identifiers are
// never kept.
func parseDoctorContext(top map[string]json.RawMessage) (*doctorInfo, error) {
	gpRaw, ok := top["gp"]
	if !ok {
		return nil, errUnreadableAnswer
	}
	registerRaw, ok := top["register"]
	if !ok {
		return nil, errUnreadableAnswer
	}
	gpID, name, profession, speciality, hasGP, err := parseGPContext(gpRaw)
	if err != nil {
		return nil, err
	}
	registerID, registerCode, hasRegister, err := parseRegisterContext(registerRaw)
	if err != nil {
		return nil, err
	}
	if !hasGP || !hasRegister {
		return nil, nil
	}
	return &doctorInfo{
		gpID:         gpID,
		name:         name,
		profession:   profession,
		speciality:   speciality,
		registerID:   registerID,
		registerCode: registerCode,
	}, nil
}

func parseGPContext(raw json.RawMessage) (int64, string, string, string, bool, error) {
	if isJSONNull(raw) {
		return 0, "", "", "", false, nil
	}
	if !isJSONObject(raw) {
		return 0, "", "", "", false, errUnreadableAnswer
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return 0, "", "", "", false, errUnreadableAnswer
	}
	idRaw, ok := doc["id"]
	if !ok {
		return 0, "", "", "", false, errUnreadableAnswer
	}
	id, ok := decodeJSONInteger(idRaw)
	if !ok || id <= 0 {
		return 0, "", "", "", false, errUnreadableAnswer
	}
	professionRaw, ok := doc["profession"]
	if !ok {
		return 0, "", "", "", false, errUnreadableAnswer
	}
	profession, ok := decodeJSONString(professionRaw)
	if !ok {
		return 0, "", "", "", false, errUnreadableAnswer
	}
	specialityRaw, ok := doc["speciality"]
	if !ok {
		return 0, "", "", "", false, errUnreadableAnswer
	}
	speciality, ok := decodeJSONString(specialityRaw)
	if !ok {
		return 0, "", "", "", false, errUnreadableAnswer
	}
	personRaw, ok := doc["person"]
	if !ok || !isJSONObject(personRaw) {
		return 0, "", "", "", false, errUnreadableAnswer
	}
	var person map[string]json.RawMessage
	if err := json.Unmarshal(personRaw, &person); err != nil || person == nil {
		return 0, "", "", "", false, errUnreadableAnswer
	}
	firstName, ok := optionalJSONString(person, "firstName")
	if !ok {
		return 0, "", "", "", false, errUnreadableAnswer
	}
	lastName, ok := optionalJSONString(person, "lastName")
	if !ok {
		return 0, "", "", "", false, errUnreadableAnswer
	}
	name := strings.TrimSpace(firstName)
	if last := strings.TrimSpace(lastName); last != "" {
		if name != "" {
			name += " "
		}
		name += last
	}
	if name == "" {
		return 0, "", "", "", false, errUnreadableAnswer
	}
	return id, name, profession, speciality, true, nil
}

func parseRegisterContext(raw json.RawMessage) (int64, string, bool, error) {
	if isJSONNull(raw) {
		return 0, "", false, nil
	}
	if !isJSONObject(raw) {
		return 0, "", false, errUnreadableAnswer
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return 0, "", false, errUnreadableAnswer
	}
	idRaw, ok := doc["id"]
	if !ok {
		return 0, "", false, errUnreadableAnswer
	}
	id, ok := decodeJSONInteger(idRaw)
	if !ok || id <= 0 {
		return 0, "", false, errUnreadableAnswer
	}
	codeRaw, ok := doc["code"]
	if !ok {
		return 0, "", false, errUnreadableAnswer
	}
	code, ok := decodeJSONString(codeRaw)
	if !ok || code == "" {
		return 0, "", false, errUnreadableAnswer
	}
	return id, code, true, nil
}

// verifiedToolContext rechecks the fresh self context before an agent tool
// reads data. The verified subject must equal the context owner and the
// principal; a different person or a represented role is refused before any
// request. The error never carries portal text or a personal code.
func (s *Service) verifiedToolContext(ctx context.Context, op *tara.Op) (sessionContext, error) {
	if ctx == nil {
		return sessionContext{}, errNoContext
	}
	if err := service.CheckOp(op); err != nil {
		return sessionContext{}, err
	}
	if op.Subject.Kind != "person" {
		return sessionContext{}, tara.Errf(tara.CodeActorRefused, "the actor is not a person")
	}
	if op.Subject.Relation != "" && op.Subject.Relation != "SELF" {
		return sessionContext{}, errMembershipDenied
	}
	if op.Principal.ID != "" && op.Principal.ID != op.Subject.ID {
		return sessionContext{}, errMembershipDenied
	}
	sc, err := s.readSession(ctx, op.Client, false, true)
	if err != nil {
		return sessionContext{}, err
	}
	if sc.actor.ID != op.Subject.ID {
		return sessionContext{}, errMembershipDenied
	}
	return sc, nil
}

// parsePerson reads the verified id and personal code of one person object,
// plus optional display names.
func parsePerson(raw json.RawMessage) (int64, string, string, string, error) {
	if !isJSONObject(raw) {
		return 0, "", "", "", errUnreadableAnswer
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return 0, "", "", "", errUnreadableAnswer
	}
	idRaw, ok := doc["id"]
	if !ok {
		return 0, "", "", "", errUnreadableAnswer
	}
	id, ok := decodeJSONInteger(idRaw)
	if !ok || id <= 0 {
		return 0, "", "", "", errUnreadableAnswer
	}
	codeRaw, ok := doc["personalCode"]
	if !ok {
		return 0, "", "", "", errUnreadableAnswer
	}
	code, ok := decodeJSONString(codeRaw)
	if !ok || !validPersonalCode(code) {
		return 0, "", "", "", errUnreadableAnswer
	}
	first, ok := optionalJSONString(doc, "firstName")
	if !ok {
		return 0, "", "", "", errUnreadableAnswer
	}
	last, ok := optionalJSONString(doc, "lastName")
	if !ok {
		return 0, "", "", "", errUnreadableAnswer
	}
	return id, code, first, last, nil
}

func validPersonalCode(code string) bool {
	if len(code) != 11 {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

func isJSONNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

func isJSONObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '{'
}

func isJSONArray(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && trimmed[0] == '['
}

func decodeJSONString(raw json.RawMessage) (string, bool) {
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

func optionalJSONString(doc map[string]json.RawMessage, key string) (string, bool) {
	raw, ok := doc[key]
	if !ok || isJSONNull(raw) {
		return "", true
	}
	return decodeJSONString(raw)
}

func decodeJSONBool(raw json.RawMessage) (bool, bool) {
	switch string(bytes.TrimSpace(raw)) {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

func decodeJSONInteger(raw json.RawMessage) (int64, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return 0, false
	}
	num, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(num.String(), 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

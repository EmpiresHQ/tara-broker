package eperearstikeskus

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// defaultOrigin is the one production portal origin.
	defaultOrigin = "https://eperearstikeskus.ee"

	portalName  = "eperearstikeskus"
	portalTitle = "e-Perearstikeskus"

	acceptJSON      = "application/json"
	contentTypeJSON = "application/json"

	// sessionEstimate is the local four-minute Passive estimate of T3a. No
	// measured server lifetime is claimed and no keepalive is built on it.
	sessionEstimate = 4 * time.Minute

	// jsessionCookie is the measured session cookie of the portal.
	jsessionCookie = "JSESSIONID"
	cookiePath     = "/egp_core"
)

// Service is the e-Perearstikeskus plugin. It is stateless between calls: no
// cached identity, expiry or cookie.
type Service struct {
	origin string
}

var (
	_ tara.Service      = (*Service)(nil)
	_ tara.SelfVerifier = (*Service)(nil)
)

// newService builds the plugin for one origin. Production leaves origin empty
// and keeps the measured portal host; tests pass their local fake origin.
func newService(origin string) *Service {
	if origin == "" {
		origin = defaultOrigin
	}
	return &Service{origin: origin}
}

// Name is the service name agents use.
func (s *Service) Name() string { return portalName }

// Title is the name of the portal.
func (s *Service) Title() string { return portalTitle }

// Origin is the portal the plugin talks to.
func (s *Service) Origin() string { return s.origin }

// Endpoints returns the declared requests of the plugin.
func (s *Service) Endpoints() []tara.Endpoint {
	return service.CopyEndpoints(endpoints)
}

// sessionPolicy declares Passive maintenance with the local four-minute
// estimate. There is no Refresher and no keepalive route.
func sessionPolicy() tara.SessionPolicy {
	return tara.SessionPolicy{Mode: tara.Passive, Estimate: sessionEstimate}
}

// sessionCookies returns the measured session cookie rule on the /egp_core
// path.
func sessionCookies() []tara.CookieRule {
	return []tara.CookieRule{{Name: jsessionCookie, Path: cookiePath, Required: true}}
}

// Errors the plugin writes itself. Their messages are fixed and never repeat a
// portal response body, a personal code, a session id or a cookie.
var (
	errNoClient         = tara.Errf(tara.CodeBadRequest, "client is nil")
	errNoContext        = tara.Errf(tara.CodeBadRequest, "context is nil")
	errNoResponse       = tara.Errf(tara.CodeUpstream, "no response")
	errUnreadableAnswer = tara.Errf(tara.CodeUpstream, "unreadable answer")
	errNotSelf          = tara.Errf(tara.CodeUpstream, "the session does not prove this person")
	errTermsNotAccepted = tara.Errf(tara.CodeUpstream, "the portal terms are not accepted")
	errWrongPortalHost  = tara.Errf(tara.CodeBadRequest, "not the eperearstikeskus portal origin")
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

// validPortalOrigin accepts the one production portal origin and local fake
// origins used by tests.
func validPortalOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return false
	}
	if u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "eperearstikeskus.ee" {
		if !strings.EqualFold(u.Scheme, "https") {
			return false
		}
		return u.Port() == "" || u.Port() == "443"
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	return localFakeHost(host)
}

func localFakeHost(host string) bool {
	if host == "localhost" || isLoopbackIP(host) {
		return true
	}
	for _, suffix := range []string{".test", ".example", ".invalid"} {
		if strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
			return true
		}
	}
	return false
}

func isLoopbackIP(host string) bool {
	if host == "::1" {
		return true
	}
	if strings.Contains(host, ":") {
		groups := strings.Split(host, ":")
		if len(groups) != 8 {
			return false
		}
		for i, group := range groups {
			if group == "" || len(group) > 4 {
				return false
			}
			value, err := strconv.ParseUint(group, 16, 16)
			if err != nil {
				return false
			}
			want := uint64(0)
			if i == 7 {
				want = 1
			}
			if value != want {
				return false
			}
		}
		return true
	}
	parts := strings.Split(host, ".")
	if len(parts) != 4 {
		return false
	}
	numbers := make([]int, 4)
	for i, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return false
		}
		for j := 0; j < len(part); j++ {
			if part[j] < '0' || part[j] > '9' {
				return false
			}
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || n > 255 {
			return false
		}
		numbers[i] = n
	}
	return numbers[0] == 127
}

// sessionContext is the verified self session of GET get-session-context. Its
// fields stay private to the plugin.
type sessionContext struct {
	actor         tara.Actor
	personID      int64
	termsAccepted bool
}

// CompleteLogin proves the session is authenticated and is a verified self
// session, reports who logged in, and requires accepted terms. The portal
// reports no expiry, so the core applies the local estimate.
func (s *Service) CompleteLogin(ctx context.Context, c tara.Client) (tara.Actor, time.Time, error) {
	sc, err := s.readSession(ctx, c, false, true)
	if err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	if err := tara.ReportSelf(c, sc.actor, ""); err != nil {
		return tara.Actor{}, time.Time{}, withContextStep(err)
	}
	return sc.actor, time.Time{}, nil
}

// Liveness reports the current expiry by reading the session context.
func (s *Service) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	sc, err := s.readSession(ctx, c, true, false)
	if err != nil {
		return time.Time{}, err
	}
	if err := tara.ReportSelf(c, sc.actor, ""); err != nil {
		return time.Time{}, withContextStep(err)
	}
	return time.Time{}, nil
}

// SelfCheckStep tells the core to keep the fixed context step on core-side
// verification failures after VerifySelf.
func (s *Service) SelfCheckStep() string { return "context" }

// VerifySelf reads who the session resolves to right now and requires the
// current terms to be accepted. The core compares the returned owner with the
// pinned principal before data or recovery.
func (s *Service) VerifySelf(ctx context.Context, c tara.Client) (tara.Actor, error) {
	sc, err := s.readSession(ctx, c, false, true)
	if err != nil {
		return tara.Actor{}, err
	}
	if err := tara.ReportSelf(c, sc.actor, ""); err != nil {
		return tara.Actor{}, withContextStep(err)
	}
	return sc.actor, nil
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
	return sessionContext{
		actor: tara.Actor{
			ID:       code,
			Name:     name,
			Kind:     "person",
			Relation: "SELF",
		},
		personID:      principalID,
		termsAccepted: termsAccepted,
	}, true, nil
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

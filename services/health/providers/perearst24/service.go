package perearst24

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
	// defaultOrigin is the one production portal origin (E22-T1). The same SPA
	// serves four sibling brands; they are out of scope and get no cookies.
	defaultOrigin = "https://www.perearst24.ee"

	portalName  = "perearst24"
	portalTitle = "Perearst24"

	acceptJSON      = "application/json"
	contentTypeJSON = "application/json"

	// sessionEstimate is the conservative local budget of E22-T1: the measured
	// ten-hour hard cap minus a one-hour margin.
	sessionEstimate = 9 * time.Hour
)

// Service is the perearst24 plugin. It is stateless between calls: no cached
// identity, expiry or cookie.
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

// Endpoints returns the declared requests of the plugin. The caller gets its
// own copy of every endpoint.
func (s *Service) Endpoints() []tara.Endpoint {
	return service.CopyEndpoints(endpoints)
}

// sessionPolicy declares Passive maintenance with the T1 conservative
// estimate. MaxAge pins the same nine-hour budget from the authentication
// anchor so recovery cannot push expiry past it. POST /api/login/extend was
// never measured, so there is no Refresher and no extend endpoint.
func sessionPolicy() tara.SessionPolicy {
	return tara.SessionPolicy{Mode: tara.Passive, Estimate: sessionEstimate, MaxAge: sessionEstimate}
}

// Errors the plugin writes itself. Their messages are fixed and never repeat a
// portal response body, a personal code, a phone number or a token.
var (
	errNoClient         = tara.Errf(tara.CodeBadRequest, "client is nil")
	errNoContext        = tara.Errf(tara.CodeBadRequest, "context is nil")
	errNoResponse       = tara.Errf(tara.CodeUpstream, "no response")
	errUnreadableAnswer = tara.Errf(tara.CodeUpstream, "unreadable answer")
	errWrongPortalHost  = tara.Errf(tara.CodeBadRequest, "not the perearst24 portal origin")
)

// validPortalOrigin accepts the one production portal origin and local fake
// origins used by tests. Every sibling brand of the same SPA build and every
// other public host is refused before any request or mint.
func validPortalOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return false
	}
	if u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "www.perearst24.ee" {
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

// localFakeHost reports whether host is a loopback or reserved test host, the
// only non-production origins tests may point the plugin at.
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

// isLoopbackIP reports whether host is an actual loopback IPv4 or IPv6
// address. A hostname such as 127.emo24.ee only looks like one and is refused.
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

// portalUser is the verified logged-in person of GET /api/config. user id and
// patient id are kept apart: the personal code is the identity, the patient id
// is scoped to the patient API and never used as a code.
type portalUser struct {
	UserID       int64
	PersonID     int64
	PersonalCode string
	FirstName    string
	Surname      string
	PhoneHint    string
}

// actor builds the self actor from the verified personalCode and display name.
func (u portalUser) actor() tara.Actor {
	name := u.FirstName
	if u.Surname != "" {
		if name != "" {
			name += " "
		}
		name += u.Surname
	}
	return tara.Actor{ID: u.PersonalCode, Name: name, Kind: "person", Relation: "SELF"}
}

// portalConfig is the part of GET /api/config the plugin reads.
type portalConfig struct {
	dokobitAPIPathPresent bool
	dokobitAPIPath        string
	featurePresent        bool
	featureEnabled        bool
	anonymous             bool
	user                  *portalUser
}

// CompleteLogin proves the session is authenticated and reports who logged in.
// An explicit null loggedInUser on 200 is an expired session; a missing key,
// a wrong JSON type or an incomplete proof is malformed. The portal reports no
// expiry, so the core applies the policy estimate.
func (s *Service) CompleteLogin(ctx context.Context, c tara.Client) (tara.Actor, time.Time, error) {
	user, err := s.readIdentity(ctx, c, false)
	if err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	actor := user.actor()
	if err := tara.ReportSelf(c, actor, user.PhoneHint); err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	return actor, time.Time{}, nil
}

// Liveness reports the current expiry. GET /api/config is the portal's own
// session check: an explicit null loggedInUser on 200 and a 401 mean the
// session is dead; a missing key or an incomplete proof stays malformed.
func (s *Service) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	user, err := s.readIdentity(ctx, c, true)
	if err != nil {
		return time.Time{}, err
	}
	if err := tara.ReportSelf(c, user.actor(), user.PhoneHint); err != nil {
		return time.Time{}, err
	}
	return time.Time{}, nil
}

// VerifySelf reads who the session resolves to right now. The core compares
// the returned canonical owner with the pinned principal before any data
// request.
func (s *Service) VerifySelf(ctx context.Context, c tara.Client) (tara.Actor, error) {
	user, err := s.readIdentity(ctx, c, false)
	if err != nil {
		return tara.Actor{}, err
	}
	actor := user.actor()
	if err := tara.ReportSelf(c, actor, user.PhoneHint); err != nil {
		return tara.Actor{}, err
	}
	return actor, nil
}

// verifiedToolOwner rechecks GET /api/config before a tool reads patient data.
// The verified subject must be a plain person equal to the current config
// principal; a different person, represented role or incomplete proof is a
// denied resource. The portal's answer text never enters the error.
func (s *Service) verifiedToolOwner(ctx context.Context, op *tara.Op) (portalUser, error) {
	if ctx == nil {
		return portalUser{}, errNoContext
	}
	if err := service.CheckOp(op); err != nil {
		return portalUser{}, err
	}
	if op.Subject.Kind != "person" {
		return portalUser{}, tara.Errf(tara.CodeActorRefused, "the actor is not a person")
	}
	if op.Subject.Relation != "" && op.Subject.Relation != "SELF" {
		return portalUser{}, errMembershipDenied
	}
	if op.Principal.ID != "" && op.Principal.ID != op.Subject.ID {
		return portalUser{}, errMembershipDenied
	}
	user, err := s.readIdentity(ctx, op.Client, false)
	if err != nil {
		return portalUser{}, err
	}
	if user.PersonalCode != op.Subject.ID {
		return portalUser{}, errMembershipDenied
	}
	return user, nil
}

// readIdentity performs the declared config read and applies the status table.
// The liveness caller is the only one that treats a 401 as a dead session.
func (s *Service) readIdentity(ctx context.Context, c tara.Client, liveness bool) (portalUser, error) {
	if ctx == nil {
		return portalUser{}, errNoContext
	}
	if c == nil {
		return portalUser{}, errNoClient
	}
	if !validPortalOrigin(s.origin) {
		return portalUser{}, errWrongPortalHost
	}
	header := http.Header{
		"Accept":       []string{acceptJSON},
		"Content-Type": []string{contentTypeJSON},
	}
	resp, err := c.Do(ctx, tara.Request{Endpoint: "config", Header: header})
	if err != nil {
		return portalUser{}, err
	}
	if resp == nil {
		return portalUser{}, errNoResponse
	}
	switch resp.Status {
	case http.StatusOK:
	case http.StatusUnauthorized:
		if liveness {
			return portalUser{}, tara.ErrExpired
		}
		return portalUser{}, tara.ErrMaybeExpired
	case http.StatusForbidden:
		return portalUser{}, tara.ErrMaybeExpired
	case http.StatusNotFound:
		return portalUser{}, tara.Errf(tara.CodeResourceDenied, "not found")
	case http.StatusTooManyRequests:
		return portalUser{}, tara.Errf(tara.CodeUpstream, "rate limited")
	default:
		return portalUser{}, tara.Errf(tara.CodeUpstream, "unexpected status %d", resp.Status)
	}
	cfg, err := parseConfig(resp.Body)
	if err != nil {
		return portalUser{}, err
	}
	if cfg.anonymous || cfg.user == nil {
		return portalUser{}, tara.ErrExpired
	}
	return *cfg.user, nil
}

// parseConfig decodes GET /api/config: a null loggedInUser is anonymous, and
// so is an absent one in a recognizable portal config (the live anonymous
// answer omits the key but carries prmFeatures and dokobitApiPath, owner login
// 2026-12-20). Any other answer without it, or an incomplete loggedInUser, is
// malformed, so a transient error page never reads as an expired session.
// The error never carries the answer.
func parseConfig(body []byte) (portalConfig, error) {
	var top map[string]json.RawMessage
	if err := service.DecodeOne(body, &top); err != nil || top == nil {
		return portalConfig{}, errUnreadableAnswer
	}
	var cfg portalConfig
	if raw, ok := top["dokobitApiPath"]; ok {
		path, ok := decodeJSONString(raw)
		if !ok {
			return portalConfig{}, errUnreadableAnswer
		}
		cfg.dokobitAPIPath, cfg.dokobitAPIPathPresent = path, true
	}
	if raw, ok := top["prmFeatures"]; ok {
		if !isJSONObject(raw) {
			return portalConfig{}, errUnreadableAnswer
		}
		var features map[string]json.RawMessage
		if err := json.Unmarshal(raw, &features); err != nil || features == nil {
			return portalConfig{}, errUnreadableAnswer
		}
		if value, ok := features["DOKOBIT_LOGIN_ENABLED"]; ok {
			enabled, ok := decodeJSONBool(value)
			if !ok {
				return portalConfig{}, errUnreadableAnswer
			}
			cfg.featureEnabled, cfg.featurePresent = enabled, true
		}
	}
	raw, ok := top["loggedInUser"]
	if !ok && !(cfg.dokobitAPIPathPresent && cfg.featurePresent) {
		return portalConfig{}, errUnreadableAnswer
	}
	if !ok || isJSONNull(raw) {
		cfg.anonymous = true
		return cfg, nil
	}
	user, err := parsePortalUser(raw)
	if err != nil {
		return portalConfig{}, err
	}
	cfg.user = &user
	return cfg, nil
}

// parsePortalUser decodes one loggedInUser object. The personal code is the
// actor identity; user id and patient id stay distinct and never replace it.
func parsePortalUser(raw json.RawMessage) (portalUser, error) {
	if !isJSONObject(raw) {
		return portalUser{}, errUnreadableAnswer
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return portalUser{}, errUnreadableAnswer
	}
	var u portalUser
	idRaw, ok := doc["id"]
	if !ok {
		return portalUser{}, errUnreadableAnswer
	}
	userID, ok := decodeJSONInteger(idRaw)
	if !ok || userID <= 0 {
		return portalUser{}, errUnreadableAnswer
	}
	u.UserID = userID
	personRaw, ok := doc["personId"]
	if !ok {
		return portalUser{}, errUnreadableAnswer
	}
	personID, ok := decodeJSONInteger(personRaw)
	if !ok || personID <= 0 {
		return portalUser{}, errUnreadableAnswer
	}
	u.PersonID = personID
	codeRaw, ok := doc["personalCode"]
	if !ok {
		return portalUser{}, errUnreadableAnswer
	}
	code, ok := decodeJSONString(codeRaw)
	if !ok || !validPersonalCode(code) {
		return portalUser{}, errUnreadableAnswer
	}
	u.PersonalCode = code
	first, ok := optionalJSONString(doc, "firstName")
	if !ok {
		return portalUser{}, errUnreadableAnswer
	}
	surname, ok := optionalJSONString(doc, "surname")
	if !ok {
		return portalUser{}, errUnreadableAnswer
	}
	u.FirstName = strings.TrimSpace(first)
	u.Surname = strings.TrimSpace(surname)
	phone, ok := optionalJSONString(doc, "phoneNumber")
	if !ok {
		return portalUser{}, errUnreadableAnswer
	}
	phone = strings.TrimSpace(phone)
	if validSelfPhone(phone) {
		u.PhoneHint = phone
	}
	return u, nil
}

// validPersonalCode reports whether code is exactly eleven ASCII digits, the
// shared Estonian personal-code namespace of contracts section 4.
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

// validSelfPhone reports whether phone is E.164: a plus, then eight to fifteen
// digits with a nonzero first digit. Only such a phone may be an unconfirmed
// phone hint.
func validSelfPhone(phone string) bool {
	if len(phone) < 9 || len(phone) > 16 || phone[0] != '+' || phone[1] == '0' {
		return false
	}
	for i := 1; i < len(phone); i++ {
		if phone[i] < '0' || phone[i] > '9' {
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

// decodeJSONString accepts one JSON string and rejects null and every other
// JSON type.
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

// optionalJSONString reads one optional string field: absent and explicit
// null are the empty string, every other JSON type is refused.
func optionalJSONString(doc map[string]json.RawMessage, key string) (string, bool) {
	raw, ok := doc[key]
	if !ok || isJSONNull(raw) {
		return "", true
	}
	return decodeJSONString(raw)
}

// decodeJSONBool accepts one JSON boolean and rejects null and every other
// JSON type.
func decodeJSONBool(raw json.RawMessage) (bool, bool) {
	trimmed := bytes.TrimSpace(raw)
	switch string(trimmed) {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// decodeJSONInteger accepts one JSON integer number and rejects strings,
// null, fractions and every other JSON type. No coercion takes place.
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

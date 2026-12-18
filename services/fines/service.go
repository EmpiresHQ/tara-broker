// Package fines is the warning fines portal plugin and its MCP tools.
package fines

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// defaultOrigin is the production portal.
	defaultOrigin = "https://hoiatustrahv.politsei.ee"
	// sessionLifetime is the page's session timer: 14 minutes.
	sessionLifetime = 14 * time.Minute
	// loginExtraHost is the identity broker the login chain passes through.
	loginExtraHost = "autentimine.smit.ee"
)

// Options configure the plugin.
type Options struct {
	Origin string // "" means "https://hoiatustrahv.politsei.ee"
}

// Service is the warning fines plugin. It holds nothing that changes after
// New: no cached personal code and no cached expiry.
type Service struct {
	origin string
}

var _ tara.Service = (*Service)(nil)

// New builds the plugin.
func New(opt Options) *Service {
	origin := opt.Origin
	if origin == "" {
		origin = defaultOrigin
	}
	return &Service{origin: origin}
}

// Name is the service name agents use.
func (s *Service) Name() string { return "fines" }

// Title is the name of the portal.
func (s *Service) Title() string { return "Hoiatustrahvid" }

// Origin is the portal the plugin talks to.
func (s *Service) Origin() string { return s.origin }

// Endpoints returns the declared requests of the plugin. The caller gets its
// own copy, including the query-argument lists.
func (s *Service) Endpoints() []tara.Endpoint {
	out := make([]tara.Endpoint, len(endpoints))
	for i, ep := range endpoints {
		out[i] = ep
		out[i].Query = append([]string(nil), ep.Query...)
	}
	return out
}

// LoginStart is the URL whose redirect chain ends on TARA's login page.
func (s *Service) LoginStart() string { return s.origin + "/autentimisele" }

// LoginHosts are extra hosts the login chain may pass through, in addition to
// the service origin and the core's TARA and GovSSO hosts.
func (s *Service) LoginHosts() []string { return []string{loginExtraHost} }

// CompleteLogin proves the session is authenticated and reports who logged in
// and until when the session is valid.
func (s *Service) CompleteLogin(ctx context.Context, c tara.Client) (tara.Actor, time.Time, error) {
	resp, err := doJSON(ctx, c, "user", nil, nil)
	if err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	if resp.Status != http.StatusOK {
		return tara.Actor{}, time.Time{}, tara.Errf(tara.CodeUpstream,
			"unexpected status %d", resp.Status)
	}
	user, err := parseUser(resp.Body)
	if err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	code, present, err := personalCode(user)
	if err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	if !present {
		return tara.Actor{}, time.Time{}, errUnreadableAnswer
	}
	if code == "" {
		return tara.Actor{}, time.Time{}, tara.Errf(tara.CodeUpstream,
			"the portal does not name the logged-in person")
	}
	actor := tara.Actor{
		ID:       code,
		Name:     user.Name,
		Kind:     "person",
		Relation: "SELF",
	}
	if err := tara.ReportSelf(c, actor, ""); err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	// The portal reports no session expiry: the service's Probe policy carries
	// the measured estimate, which the core applies from its injected clock.
	return actor, time.Time{}, nil
}

// Refresh extends the session and returns the new, verified expiry. Here the
// session check itself keeps the session alive. Like Liveness it reports no
// expiry time; the core's configured estimate supplies one.
func (s *Service) Refresh(ctx context.Context, c tara.Client) (time.Time, error) {
	return s.Liveness(ctx, c)
}

// Liveness reports the current expiry. A live session reports the zero time:
// the portal's page timer is the policy's configured estimate, measured by the
// core from its injected clock. A missing personal code or a 401 is
// tara.ErrExpired: the portal's own session check says the session is dead.
func (s *Service) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	resp, err := doJSON(ctx, c, "user", nil, nil)
	if err != nil {
		return time.Time{}, err
	}
	switch resp.Status {
	case http.StatusUnauthorized:
		return time.Time{}, tara.ErrExpired
	case http.StatusForbidden:
		return time.Time{}, tara.ErrMaybeExpired
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return time.Time{}, tara.Errf(tara.CodeUpstream, "unexpected status %d", resp.Status)
	}
	user, err := parseUser(resp.Body)
	if err != nil {
		return time.Time{}, err
	}
	code, present, err := personalCode(user)
	if err != nil {
		return time.Time{}, err
	}
	if !present {
		return time.Time{}, errUnreadableAnswer
	}
	if code == "" {
		return time.Time{}, tara.ErrExpired
	}
	actor := tara.Actor{
		ID:       code,
		Name:     user.Name,
		Kind:     "person",
		Relation: "SELF",
	}
	if err := tara.ReportSelf(c, actor, ""); err != nil {
		return time.Time{}, err
	}
	return time.Time{}, nil
}

// optionalString remembers whether a JSON field was present and whether it was
// an explicit null, so that a missing personalCode can be told from null or an
// empty string.
type optionalString struct {
	Present bool
	Null    bool
	Value   string
}

// UnmarshalJSON records presence and null, and accepts only a JSON string.
func (o *optionalString) UnmarshalJSON(data []byte) error {
	o.Present = true
	trimmed := bytes.TrimSpace(data)
	if string(trimmed) == "null" {
		o.Null = true
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return errUnreadableAnswer
	}
	o.Value = s
	return nil
}

// userData is the part of GET /api/user the plugin reads.
type userData struct {
	PersonalCode optionalString `json:"personalCode"`
	Name         string         `json:"name"`
}

// parseUser decodes GET /api/user. An explicitly invalid envelope is refused
// before a login or session check can accept or report its evidence. The error
// never carries the body.
func parseUser(body []byte) (*userData, error) {
	var answer struct {
		Valid *bool     `json:"valid"`
		Data  *userData `json:"data"`
	}
	if err := decodeOne(body, &answer); err != nil || answer.Data == nil {
		return nil, errUnreadableAnswer
	}
	if answer.Valid != nil && !*answer.Valid {
		return nil, errUnreadableAnswer
	}
	return answer.Data, nil
}

// personalCode reports the personalCode of the user answer and whether the
// field was present at all. A present null is ("", true, nil); an absent field
// is ("", false, nil).
func personalCode(u *userData) (string, bool, error) {
	if !u.PersonalCode.Present {
		return "", false, nil
	}
	if u.PersonalCode.Null {
		return "", true, nil
	}
	return u.PersonalCode.Value, true, nil
}

// Errors the plugin writes itself. Their messages are fixed and never repeat a
// portal response body.
var (
	// errNoClient is returned when a method is handed no client at all.
	errNoClient = tara.Errf(tara.CodeBadRequest, "client is nil")
	// errNoResponse is returned when a client answers neither a response nor
	// an error.
	errNoResponse = tara.Errf(tara.CodeUpstream, "no response")
	// errUnreadableAnswer is returned when an answer is not the expected JSON.
	errUnreadableAnswer = tara.Errf(tara.CodeUpstream, "unreadable answer")
	// errResultTooLarge is returned when a projected answer exceeds the limit.
	errResultTooLarge = tara.Errf(tara.CodeUpstream, "result too large")
)

// errMaybeExpiredUpstream is the answer to the 500 the list endpoint sends for
// a session that is gone. The core must treat it as ErrMaybeExpired and ask
// Liveness; the error also carries CodeUpstream for the conformance rule that a
// 500 is an upstream failure.
func errMaybeExpiredUpstream() error {
	return fmt.Errorf("%w: %w", tara.ErrMaybeExpired,
		tara.Errf(tara.CodeUpstream, "portal session check failed"))
}

// doJSON sends one request with the portal's JSON headers and returns the
// response whatever its status. A transport error is passed on unchanged.
func doJSON(ctx context.Context, c tara.Client, endpoint string, pathArgs map[string]string, body []byte) (*tara.Response, error) {
	if c == nil {
		return nil, errNoClient
	}
	header := http.Header{"Accept": []string{acceptJSON}}
	if body != nil {
		header.Set("Content-Type", acceptJSON)
	}
	resp, err := c.Do(ctx, tara.Request{
		Endpoint: endpoint,
		PathArgs: pathArgs,
		Header:   header,
		Body:     body,
	})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errNoResponse
	}
	return resp, nil
}

// decodeOne decodes exactly one JSON value from body into v. Numbers keep the
// digits they were written with when v asks for json.RawMessage or json.Number.
func decodeOne(body []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return errUnreadableAnswer
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errUnreadableAnswer
	}
	return nil
}

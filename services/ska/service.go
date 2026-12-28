// Package ska is the Sotsiaalkindlustusamet self-service portal plugin and
// its MCP tools.
package ska

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// defaultOrigin is the production portal.
const defaultOrigin = "https://iseteenindus.sotsiaalkindlustusamet.ee"

// Options configure the plugin.
type Options struct {
	Origin string // "" means the production portal
}

// Service is the SKA portal plugin. It holds nothing that changes after New.
type Service struct {
	origin string
}

var (
	_ tara.Service   = (*Service)(nil)
	_ tara.Refresher = (*Service)(nil)
)

// New builds the plugin.
func New(opt Options) *Service {
	origin := opt.Origin
	if origin == "" {
		origin = defaultOrigin
	}
	return &Service{origin: origin}
}

// Name is the stable service name the catalog and grants use.
func (s *Service) Name() string { return "ska" }

// Title is the human name shown in the dashboard.
func (s *Service) Title() string { return "Sotsiaalkindlustusamet" }

// Origin is the exact origin every request of this portal is sent to.
func (s *Service) Origin() string { return s.origin }

// Endpoints returns the declared requests of the plugin.
func (s *Service) Endpoints() []tara.Endpoint {
	return service.CopyEndpoints(endpoints)
}

// LoginStart is the URL whose redirect chain ends on TARA's login page.
func (s *Service) LoginStart() string { return s.origin + "/auth/login" }

// LoginHosts are extra hosts the login chain may pass through. The chain stays
// on the service origin, TARA and GovSSO.
func (s *Service) LoginHosts() []string { return nil }

// CompleteLogin proves the session is authenticated and reports who logged in
// and until when the session is valid.
func (s *Service) CompleteLogin(ctx context.Context, c tara.Client) (tara.Actor, time.Time, error) {
	info, err := s.fetchUserinfo(ctx, c, false)
	if err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	actor := selfActor(info)
	if err := tara.ReportSelf(c, actor, ""); err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	return actor, info.Expiry, nil
}

// Liveness reports the current expiry from the portal's userinfo check. The
// plain userinfo answer does not extend the session.
func (s *Service) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	info, err := s.fetchUserinfo(ctx, c, false)
	if err != nil {
		return time.Time{}, err
	}
	if err := reportSelf(c, info); err != nil {
		return time.Time{}, err
	}
	return info.Expiry, nil
}

// Refresh extends the session with userActive=true and returns the new,
// verified expiry.
func (s *Service) Refresh(ctx context.Context, c tara.Client) (time.Time, error) {
	resp, err := doGet(ctx, c, "extend", url.Values{"userActive": {"true"}})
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
	info, err := parseUserinfo(resp.Body)
	if err != nil {
		return time.Time{}, err
	}
	if err := reportSelf(c, info); err != nil {
		return time.Time{}, err
	}
	return info.Expiry, nil
}

// userinfo is the part of GET /auth/session/userinfo the plugin reads.
type userinfo struct {
	PersonalCode  string    `json:"personalCode"`
	Name          string    `json:"name"`
	SessionExpiry int64     `json:"sessionExpiry"` // milliseconds
	Expiry        time.Time `json:"-"`
}

// Errors the plugin writes itself. Their messages are fixed and never repeat a
// portal response body.
var (
	errNoClient         = tara.Errf(tara.CodeBadRequest, "client is nil")
	errNoResponse       = tara.Errf(tara.CodeUpstream, "no response")
	errUnreadableAnswer = tara.Errf(tara.CodeUpstream, "unreadable answer")
)

// fetchUserinfo reads the declared userinfo endpoint. Session methods treat a
// 401 as expired; a tool treats 401 and 403 as maybe expired so the core can
// confirm with Liveness. Any non-JSON answer, including a 200 HTML page, is an
// unreadable upstream failure.
func (s *Service) fetchUserinfo(ctx context.Context, c tara.Client, forTool bool) (*userinfo, error) {
	resp, err := doGet(ctx, c, "userinfo", nil)
	if err != nil {
		return nil, err
	}
	switch resp.Status {
	case http.StatusUnauthorized:
		if forTool {
			return nil, tara.ErrMaybeExpired
		}
		return nil, tara.ErrExpired
	case http.StatusForbidden:
		return nil, tara.ErrMaybeExpired
	case http.StatusNotFound:
		if forTool {
			return nil, tara.Errf(tara.CodeResourceDenied, "not found")
		}
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, tara.Errf(tara.CodeUpstream, "unexpected status %d", resp.Status)
	}
	return parseUserinfo(resp.Body)
}

// parseUserinfo decodes one userinfo answer and refuses anything that is not
// the expected JSON naming the logged-in person with a session expiry. The
// error never carries the body.
func parseUserinfo(body []byte) (*userinfo, error) {
	var info userinfo
	if err := service.DecodeOne(body, &info); err != nil {
		return nil, errUnreadableAnswer
	}
	code, ok := normalizePersonalCode(info.PersonalCode)
	if !ok || info.Name == "" || info.SessionExpiry <= 0 {
		return nil, errUnreadableAnswer
	}
	info.PersonalCode = code
	info.Expiry = time.UnixMilli(info.SessionExpiry)
	return &info, nil
}

// normalizePersonalCode strips one documented EE prefix and requires eleven
// ASCII digits.
func normalizePersonalCode(raw string) (string, bool) {
	code := raw
	// The portal writes the country in lower case ("ee…") in personalCode.
	if len(raw) > 2 && strings.EqualFold(raw[:2], "EE") {
		code = raw[2:]
	}
	if len(code) != 11 {
		return "", false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return "", false
		}
	}
	return code, true
}

// selfActor converts validated userinfo to the logged-in person actor.
func selfActor(info *userinfo) tara.Actor {
	return tara.Actor{
		ID:       info.PersonalCode,
		Name:     info.Name,
		Kind:     "person",
		Relation: "SELF",
	}
}

func reportSelf(c tara.Client, info *userinfo) error {
	return tara.ReportSelf(c, selfActor(info), "")
}

// doGet performs a GET on a declared endpoint and returns the response
// whatever its status. A transport error is passed on unchanged.
func doGet(ctx context.Context, c tara.Client, endpoint string, query url.Values) (*tara.Response, error) {
	return doGetPath(ctx, c, endpoint, nil, query)
}

// doGetPath is doGet with path arguments for endpoints that name one record.
func doGetPath(ctx context.Context, c tara.Client, endpoint string, pathArgs map[string]string, query url.Values) (*tara.Response, error) {
	if c == nil {
		return nil, errNoClient
	}
	header := http.Header{"Accept": []string{acceptJSON}}
	resp, err := c.Do(ctx, tara.Request{
		Endpoint: endpoint,
		PathArgs: pathArgs,
		Query:    query,
		Header:   header,
	})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errNoResponse
	}
	return resp, nil
}

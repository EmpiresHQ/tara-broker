// Package health is the health portal client and its MCP tools, acting as an
// identity.
package health

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// defaultOrigin is the production portal.
	defaultOrigin = "https://minu.terviseportaal.ee"
	// personalCodeHeader names the person a request is made for. The portal
	// answers 400 to any /api call without it; /sso/* must not get it.
	personalCodeHeader = "x-upp-personal-code"
)

// Options configure the plugin.
type Options struct {
	Origin string // "" means "https://minu.terviseportaal.ee"
}

// Service is the Terviseportaal plugin. Everything it returns is derived from
// its arguments and the portal: it holds nothing that changes after New, no
// cached personal code and no cached expiry.
type Service struct {
	origin string
}

var (
	_ tara.Service         = (*Service)(nil)
	_ tara.IdentityService = (*Service)(nil)
)

// New builds the plugin.
func New(opt Options) *Service {
	origin := opt.Origin
	if origin == "" {
		origin = defaultOrigin
	}
	return &Service{origin: origin}
}

// Name is the service name agents use.
func (s *Service) Name() string { return "health" }

// Title is the name of the portal.
func (s *Service) Title() string { return "Terviseportaal" }

// Origin is the portal the plugin talks to.
func (s *Service) Origin() string { return s.origin }

// Endpoints returns the declared requests of the plugin. The caller gets its
// own copy of every endpoint, including the query-argument lists, so that it
// cannot change the declarations of every service instance.
func (s *Service) Endpoints() []tara.Endpoint {
	out := make([]tara.Endpoint, len(endpoints))
	for i, ep := range endpoints {
		out[i] = ep
		out[i].Query = append([]string(nil), ep.Query...)
	}
	return out
}

// LoginStart is the URL whose redirect chain ends on TARA's login page.
func (s *Service) LoginStart() string {
	redirect := s.origin + "/toolaud/et/"
	return s.origin + "/sso/login?redirect_uri=" + url.QueryEscape(redirect) + "&ui_locales=et"
}

// LoginHosts are extra hosts the login chain may pass through. The chain stays
// on the service origin, TARA and GovSSO, which the core already allows.
func (s *Service) LoginHosts() []string { return nil }

// Liveness reports the expiry the portal's own session check gives. Here a 401
// is not "maybe": token-info is the endpoint that decides whether the session
// is dead, so it means tara.ErrExpired.
func (s *Service) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	if c == nil {
		return time.Time{}, errNoClient
	}
	resp, err := c.Do(ctx, tara.Request{
		Endpoint: "token-info",
		Header:   http.Header{"Accept": []string{acceptHeaders["token-info"]}},
	})
	if err != nil {
		return time.Time{}, err
	}
	if resp == nil {
		return time.Time{}, errNoResponse
	}
	status := resp.Status
	switch {
	case status == http.StatusUnauthorized:
		return time.Time{}, tara.ErrExpired
	case status == http.StatusForbidden:
		return time.Time{}, tara.ErrMaybeExpired
	case status >= 200 && status < 300:
		// The session is alive; the body says until when.
	default:
		return time.Time{}, tara.Errf(tara.CodeUpstream, "unexpected status %d", status)
	}

	var info struct {
		ExpiresAt int64 `json:"expiresAt"`
	}
	if err := json.Unmarshal(resp.Body, &info); err != nil {
		return time.Time{}, tara.Errf(tara.CodeUpstream, "unreadable token info")
	}
	if info.ExpiresAt <= 0 {
		return time.Time{}, tara.Errf(tara.CodeUpstream, "token info has no expiry")
	}
	return time.Unix(info.ExpiresAt, 0), nil
}

// Refresh extends the session and returns the new, verified expiry.
func (s *Service) Refresh(ctx context.Context, c tara.Client) (time.Time, error) {
	if _, err := get(ctx, c, "refresh", nil, nil, ""); err != nil {
		return time.Time{}, err
	}
	return s.Liveness(ctx, c)
}

// CompleteLogin proves the session is authenticated and reports who logged in
// and until when the session is valid.
func (s *Service) CompleteLogin(ctx context.Context, c tara.Client) (tara.Actor, time.Time, error) {
	principal, err := s.Current(ctx, c)
	if err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	expiresAt, err := s.Liveness(ctx, c)
	if err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	return principal, expiresAt, nil
}

var (
	// errNoClient is returned when a method is handed no client at all.
	errNoClient = tara.Errf(tara.CodeBadRequest, "client is nil")
	// errNoResponse is returned when a client answers neither a response nor
	// an error.
	errNoResponse = tara.Errf(tara.CodeUpstream, "no response")
	// errNoBody is returned when a request body cannot be built. It cannot
	// happen with the fixed shape of the switch body.
	errNoBody = tara.Errf(tara.CodeBadRequest, "could not build the switch body")
)

// get performs a GET on a declared endpoint and returns the body of a 2xx
// answer. personalCode is sent as x-upp-personal-code unless it is "".
func get(ctx context.Context, c tara.Client, endpoint string, pathArgs map[string]string, q url.Values, personalCode string) ([]byte, error) {
	return getWithAccept(ctx, c, endpoint, pathArgs, q, personalCode, acceptHeaders[endpoint])
}

// getWithAccept is get with the Accept header given by the caller instead of
// the endpoint table. get calls it with the table's value.
func getWithAccept(ctx context.Context, c tara.Client, endpoint string, pathArgs map[string]string, q url.Values, personalCode, accept string) ([]byte, error) {
	header := make(http.Header, 2)
	if accept != "" {
		header.Set("Accept", accept)
	}
	if personalCode != "" {
		header.Set(personalCodeHeader, personalCode)
	}
	resp, err := send(ctx, c, tara.Request{
		Endpoint: endpoint,
		PathArgs: pathArgs,
		Query:    q,
		Header:   header,
	}, "")
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// send performs one request and maps the portal's answer to an error. A 2xx
// answer is returned; a 400 is bad_request with badRequestError when the
// caller names one, and otherwise falls through to the status table; a 401 or
// 403 is tara.ErrMaybeExpired; a 404 is resource_denied; and every other
// status is upstream_failure.
func send(ctx context.Context, client tara.Client, req tara.Request, badRequestError string) (*tara.Response, error) {
	if client == nil {
		return nil, errNoClient
	}
	resp, err := client.Do(ctx, req)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errNoResponse
	}
	switch status := resp.Status; {
	case status >= 200 && status < 300:
		return resp, nil
	case status == http.StatusBadRequest && badRequestError != "":
		return nil, tara.Errf(tara.CodeBadRequest, "%s", badRequestError)
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return nil, tara.ErrMaybeExpired
	case status == http.StatusNotFound:
		return nil, tara.Errf(tara.CodeResourceDenied, "not found")
	case status == http.StatusTooManyRequests:
		return nil, tara.Errf(tara.CodeUpstream, "rate limited")
	default:
		return nil, tara.Errf(tara.CodeUpstream, "unexpected status %d", status)
	}
}

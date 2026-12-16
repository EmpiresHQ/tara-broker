// Package eesti is the eesti.ee state portal plugin and its MCP tools.
package eesti

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/tara"
)

// defaultOrigin is the production portal.
const defaultOrigin = "https://www.eesti.ee"

// Options configure the plugin.
type Options struct {
	Origin string // "" means "https://www.eesti.ee"
}

// Service is the eesti.ee plugin. Everything it returns is derived from its
// arguments and the portal: it holds nothing that changes after New.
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
func (s *Service) Name() string { return "eesti" }

// Title is the name of the portal.
func (s *Service) Title() string { return "eesti.ee" }

// Origin is the portal the plugin talks to.
func (s *Service) Origin() string { return s.origin }

// Endpoints returns the declared requests of the plugin. The caller gets its
// own copy of every endpoint, including the query-argument lists.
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
	return s.origin + "/timur/oauth2/authorization/govsso"
}

// LoginHosts are extra hosts the login chain may pass through. The chain stays
// on the service origin, TARA and GovSSO, which the core already allows.
func (s *Service) LoginHosts() []string { return nil }

// CompleteLogin proves the session is authenticated and reports who logged in
// and until when the session is valid.
func (s *Service) CompleteLogin(ctx context.Context, c tara.Client) (tara.Actor, time.Time, error) {
	info, err := s.userinfo(ctx, c)
	if err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	return tara.Actor{
		ID:       strings.TrimPrefix(info.PersonalCode, "EE"),
		Name:     info.FullName,
		Kind:     "person",
		Relation: "SELF",
	}, info.Expiry, nil
}

// Liveness reports the current expiry. The portal's userinfo answer is the
// session check: 400 and 401 mean the session is dead, 403 is maybe expired.
func (s *Service) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	info, err := s.userinfo(ctx, c)
	if err != nil {
		return time.Time{}, err
	}
	return info.Expiry, nil
}

// Refresh extends the session and returns the new, verified expiry.
func (s *Service) Refresh(ctx context.Context, c tara.Client) (time.Time, error) {
	resp, err := doGet(ctx, c, "extend", nil, false)
	if err != nil {
		return time.Time{}, err
	}
	switch resp.Status {
	case http.StatusOK:
	case http.StatusBadRequest, http.StatusUnauthorized:
		return time.Time{}, tara.ErrExpired
	case http.StatusForbidden:
		return time.Time{}, tara.ErrMaybeExpired
	default:
		return time.Time{}, tara.Errf(tara.CodeUpstream, "unexpected status %d", resp.Status)
	}
	return s.Liveness(ctx, c)
}

// Errors the plugin writes itself. Their messages are fixed and never repeat a
// portal response body.
var (
	// errNoClient is returned when a method is handed no client at all.
	errNoClient = tara.Errf(tara.CodeBadRequest, "client is nil")
	// errNoResponse is returned when a client answers neither a response nor
	// an error.
	errNoResponse = tara.Errf(tara.CodeUpstream, "no response")
)

// doGet performs a GET on a declared endpoint and returns the response
// whatever its status. A transport error is passed on unchanged. A correlated
// request carries a fresh X-Correlation-Id.
func doGet(ctx context.Context, c tara.Client, endpoint string, query url.Values, correlate bool) (*tara.Response, error) {
	if c == nil {
		return nil, errNoClient
	}
	header := http.Header{"Accept": []string{acceptJSON}}
	if correlate {
		id, err := newCorrelationID()
		if err != nil {
			return nil, err
		}
		header.Set("X-Correlation-Id", id)
	}
	resp, err := c.Do(ctx, tara.Request{
		Endpoint: endpoint,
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

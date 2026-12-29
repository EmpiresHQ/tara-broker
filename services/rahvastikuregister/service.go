// Package rahvastikuregister is the population register portal plugin and its
// MCP tools.
package rahvastikuregister

import (
	"bytes"
	"context"
	"net/http"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// defaultOrigin is the production portal.
const defaultOrigin = "https://www.rahvastikuregister.ee"

// Options configure the plugin.
type Options struct {
	Origin string // "" means the production portal
}

// Service is the population register plugin. It holds nothing that changes
// after New.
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

// Name is the stable service name agents and grants use.
func (s *Service) Name() string { return "rahvastikuregister" }

// Title is the name of the portal.
func (s *Service) Title() string { return "Rahvastikuregister" }

// Origin is the portal the plugin talks to.
func (s *Service) Origin() string { return s.origin }

// Endpoints returns the declared requests of the plugin. The caller gets its
// own copy of every endpoint.
func (s *Service) Endpoints() []tara.Endpoint {
	return service.CopyEndpoints(endpoints)
}

// LoginStart is the URL whose redirect chain ends on TARA's login page.
func (s *Service) LoginStart() string {
	return s.origin + "/oauth2/authorization/oidc?ui_locales=et"
}

// LoginHosts are extra hosts the login chain may pass through. The chain stays
// on the service origin, TARA and GovSSO, which the core already allows.
func (s *Service) LoginHosts() []string { return nil }

// CompleteLogin proves the session through the account endpoint and reports
// who logged in. The portal gives no expiry: the policy's estimate is counted
// from the login time by the core.
func (s *Service) CompleteLogin(ctx context.Context, c tara.Client) (tara.Actor, time.Time, error) {
	acc, err := s.readAccount(ctx, c, false)
	if err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	actor := selfActor(acc)
	if err := tara.ReportSelf(c, actor, ""); err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	return actor, time.Time{}, nil
}

// Liveness proves the session through the account endpoint and reports who is
// logged in. It reports no expiry: the read is not a renewal and the core keeps
// the saved renewal baseline.
func (s *Service) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	acc, err := s.readAccount(ctx, c, false)
	if err != nil {
		return time.Time{}, err
	}
	actor := selfActor(acc)
	if err := tara.ReportSelf(c, actor, ""); err != nil {
		return time.Time{}, err
	}
	return time.Time{}, nil
}

// Refresh renews the session with an empty POST. Only the JSON body true is a
// success; false means the session is gone. It reports no expiry: the core
// counts the next deadline from the successful renewal time.
func (s *Service) Refresh(ctx context.Context, c tara.Client) (time.Time, error) {
	resp, err := doJSON(ctx, c, "renew", nil, nil)
	if err != nil {
		return time.Time{}, err
	}
	switch resp.Status {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return time.Time{}, tara.ErrExpired
	case http.StatusForbidden:
		return time.Time{}, tara.ErrMaybeExpired
	default:
		return time.Time{}, tara.Errf(tara.CodeUpstream, "unexpected status %d", resp.Status)
	}
	switch string(bytes.TrimSpace(resp.Body)) {
	case "true":
		return time.Time{}, nil
	case "false":
		return time.Time{}, tara.ErrExpired
	default:
		return time.Time{}, errUnreadableAnswer
	}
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
	// errDataCheckRequired is the fixed refusal of every tool except whoami
	// while the register requires the person to check and save their data.
	errDataCheckRequired = tara.Errf(tara.CodeBadRequest,
		"the register asks you to check and save your data on https://www.rahvastikuregister.ee, then log in again here")
)

// doJSON sends one request with the portal's JSON Accept header and returns
// the response whatever its status. A transport error is passed on unchanged.
func doJSON(ctx context.Context, c tara.Client, endpoint string, pathArgs map[string]string, body []byte) (*tara.Response, error) {
	return doJSONQuery(ctx, c, endpoint, pathArgs, nil, body)
}

// doJSONQuery is doJSON with declared query parameters.
func doJSONQuery(ctx context.Context, c tara.Client, endpoint string, pathArgs map[string]string, query map[string][]string, body []byte) (*tara.Response, error) {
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
		Query:    query,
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

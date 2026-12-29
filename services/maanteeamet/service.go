// Package maanteeamet is the Maanteeamet / Transpordiamet portal plugin and
// its MCP tools.
package maanteeamet

import (
	"context"
	"net/http"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// defaultOrigin is the production portal.
const defaultOrigin = "https://eteenindus.mnt.ee"

// Options configure the plugin.
type Options struct {
	Origin string // "" means the production portal
}

// Service is the Maanteeamet portal plugin. It holds nothing that changes
// after New.
type Service struct {
	origin string
}

var (
	_ tara.Service      = (*Service)(nil)
	_ tara.SelfVerifier = (*Service)(nil)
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
func (s *Service) Name() string { return "maanteeamet" }

// Title is the human name shown in the dashboard.
func (s *Service) Title() string { return "Transpordiamet" }

// Origin is the exact origin every request of this portal is sent to.
func (s *Service) Origin() string { return s.origin }

// Endpoints returns the declared requests of the plugin.
func (s *Service) Endpoints() []tara.Endpoint {
	return service.CopyEndpoints(endpoints)
}

// LoginStart is the URL whose redirect chain ends on TARA's login page.
func (s *Service) LoginStart() string {
	return s.origin + "/oauth2/authorization/govsso"
}

// LoginHosts are extra hosts the login chain may pass through. The chain stays
// on the service origin, TARA and GovSSO.
func (s *Service) LoginHosts() []string { return nil }

// readMode says which caller is reading the main page and how a 401 and 404
// map to the core's sentinels.
type readMode uint8

const (
	readLogin readMode = iota + 1
	readLiveness
	readVerify
	readTool
)

// CompleteLogin proves the session through the main page and reports who
// logged in. The portal reports no expiry, so the core applies the policy's
// fallback estimate, capped by the measured session limit.
func (s *Service) CompleteLogin(ctx context.Context, c tara.Client) (tara.Actor, time.Time, error) {
	page, err := s.readPage(ctx, c, readLogin)
	if err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	if err := tara.ReportSelf(c, page.actor, ""); err != nil {
		return tara.Actor{}, time.Time{}, err
	}
	return page.actor, time.Time{}, nil
}

// Liveness reports the current expiry by reading the main page. A live
// logged-in page reports zero time and the core keeps the bounded estimate; a
// clearly logged-out page ends the session. A 404 or unreadable page does not.
func (s *Service) Liveness(ctx context.Context, c tara.Client) (time.Time, error) {
	page, err := s.readPage(ctx, c, readLiveness)
	if err != nil {
		return time.Time{}, err
	}
	if err := tara.ReportSelf(c, page.actor, ""); err != nil {
		return time.Time{}, err
	}
	return time.Time{}, nil
}

// VerifySelf reads who the session resolves to right now. The core compares
// the returned canonical owner with the pinned principal before every
// operation and on recovery.
func (s *Service) VerifySelf(ctx context.Context, c tara.Client) (tara.Actor, error) {
	page, err := s.readPage(ctx, c, readVerify)
	if err != nil {
		return tara.Actor{}, err
	}
	if err := tara.ReportSelf(c, page.actor, ""); err != nil {
		return tara.Actor{}, err
	}
	return page.actor, nil
}

// Errors the plugin writes itself. Their messages are fixed and never repeat a
// portal response body, a personal code or a role name.
var (
	errNoClient         = tara.Errf(tara.CodeBadRequest, "client is nil")
	errNoContext        = tara.Errf(tara.CodeBadRequest, "context is nil")
	errNoResponse       = tara.Errf(tara.CodeUpstream, "no response")
	errUnreadableAnswer = tara.Errf(tara.CodeUpstream, "unreadable answer")
	errWrongRole        = tara.Errf(tara.CodeActorRefused, "the portal is acting as another role")
)

// readPage fetches GET /pages/main.jsf and applies the status mapping and the
// strict HTML parser. Any non-response body error is a fixed upstream failure;
// only a clearly logged-out 200 page becomes tara.ErrExpired.
func (s *Service) readPage(ctx context.Context, c tara.Client, mode readMode) (parsedPage, error) {
	_, page, err := s.readMain(ctx, c, mode)
	return page, err
}

func (s *Service) readMain(ctx context.Context, c tara.Client, mode readMode) ([]byte, parsedPage, error) {
	if ctx == nil {
		return nil, parsedPage{}, errNoContext
	}
	if c == nil {
		return nil, parsedPage{}, errNoClient
	}
	header := http.Header{"Accept": []string{acceptHTML}}
	resp, err := c.Do(ctx, tara.Request{Endpoint: "main", Header: header})
	if err != nil {
		return nil, parsedPage{}, err
	}
	if resp == nil {
		return nil, parsedPage{}, errNoResponse
	}
	switch resp.Status {
	case http.StatusOK:
	case http.StatusUnauthorized:
		if mode == readLogin || mode == readLiveness {
			return nil, parsedPage{}, tara.ErrExpired
		}
		return nil, parsedPage{}, tara.ErrMaybeExpired
	case http.StatusForbidden:
		return nil, parsedPage{}, tara.ErrMaybeExpired
	case http.StatusNotFound:
		if mode == readLiveness {
			return nil, parsedPage{}, tara.Errf(tara.CodeUpstream, "unexpected status %d", resp.Status)
		}
		return nil, parsedPage{}, tara.Errf(tara.CodeResourceDenied, "not found")
	case http.StatusTooManyRequests:
		return nil, parsedPage{}, tara.Errf(tara.CodeUpstream, "rate limited")
	default:
		return nil, parsedPage{}, tara.Errf(tara.CodeUpstream, "unexpected status %d", resp.Status)
	}
	page, err := parsePage(resp.Body)
	if err != nil {
		return nil, parsedPage{}, err
	}
	if page.kind == pageLoggedOut {
		return nil, parsedPage{}, tara.ErrExpired
	}
	return resp.Body, page, nil
}

// sameActor reports whether the page's own person is the operation's verified
// subject. Role and personal code are both compared.
func sameActor(a, b tara.Actor) bool {
	return a.Kind == "person" && b.Kind == "person" && a.ID == b.ID && a.Name == b.Name
}

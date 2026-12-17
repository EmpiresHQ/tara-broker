package eesti

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/tara"
)

// representedPartyCitizen is the representedParty.type of a session acting as
// the person who logged in.
const representedPartyCitizen = "CITIZEN"

// userinfo is the part of GET /timur/jwt/userinfo the plugin reads.
type userinfo struct {
	PersonalCode    string `json:"personalCode"`
	FirstName       string `json:"firstName"`
	FullName        string `json:"fullName"`
	LastName        string `json:"lastName"`
	LoginExpireDate int64  `json:"loginExpireDate"` // milliseconds
	GovSSO          struct {
		Expiration int64 `json:"expiration"` // seconds
	} `json:"govsso"`
	RepresentedParty struct {
		ID   int    `json:"id"`
		Type string `json:"type"`
		Code string `json:"code"`
	} `json:"representedParty"`

	// Expiry is the earlier of the two expiries the answer carries.
	Expiry time.Time `json:"-"`
}

// Errors the plugin writes itself. Their messages are fixed and never repeat a
// portal response body.
var (
	// errUnreadableUserinfo is returned when the userinfo answer is not the
	// expected JSON or does not name a person with an EE personal code.
	errUnreadableUserinfo = tara.Errf(tara.CodeUpstream, "unreadable userinfo")
	// errNoExpiry is returned when the userinfo answer carries no expiry.
	errNoExpiry = tara.Errf(tara.CodeUpstream, "userinfo has no expiry")
	// errActingAsCompany is returned by the tools when the portal session
	// represents a company instead of the person who logged in.
	errActingAsCompany = tara.Errf(tara.CodeBadRequest,
		"eesti.ee is acting as a company in this session; switch back to yourself on the portal")
)

// userinfo reads GET /timur/jwt/userinfo for the session methods. 400 and 401
// mean tara.ErrExpired (the portal's session check answers an empty 400 when
// the session is dead), 403 means tara.ErrMaybeExpired; anything else, or an
// answer that does not parse, is an upstream failure that never carries the
// body.
func (s *Service) userinfo(ctx context.Context, c tara.Client) (*userinfo, error) {
	return s.readUserinfo(ctx, c, false)
}

// toolUserinfo reads GET /timur/jwt/userinfo for a tool: 400, 401 and 403 all
// mean tara.ErrMaybeExpired, so the core can ask Liveness whether the session
// is really dead.
func (s *Service) toolUserinfo(ctx context.Context, c tara.Client) (*userinfo, error) {
	return s.readUserinfo(ctx, c, true)
}

// readUserinfo performs the userinfo request and applies the status mapping
// of the caller.
func (s *Service) readUserinfo(ctx context.Context, c tara.Client, forTool bool) (*userinfo, error) {
	resp, err := doGet(ctx, c, "userinfo", nil, false)
	if err != nil {
		return nil, err
	}
	switch resp.Status {
	case http.StatusOK:
	case http.StatusBadRequest, http.StatusUnauthorized:
		if forTool {
			return nil, tara.ErrMaybeExpired
		}
		return nil, tara.ErrExpired
	case http.StatusForbidden:
		return nil, tara.ErrMaybeExpired
	default:
		return nil, tara.Errf(tara.CodeUpstream, "unexpected status %d", resp.Status)
	}
	return parseUserinfo(resp.Body)
}

// parseUserinfo decodes one userinfo answer. The error never carries the body.
func parseUserinfo(body []byte) (*userinfo, error) {
	var info userinfo
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, errUnreadableUserinfo
	}
	if !validPersonalCode(info.PersonalCode) {
		return nil, errUnreadableUserinfo
	}
	if info.LoginExpireDate <= 0 || info.GovSSO.Expiration <= 0 {
		return nil, errNoExpiry
	}
	loginExpiry := time.UnixMilli(info.LoginExpireDate)
	govssoExpiry := time.Unix(info.GovSSO.Expiration, 0)
	if govssoExpiry.Before(loginExpiry) {
		info.Expiry = govssoExpiry
	} else {
		info.Expiry = loginExpiry
	}
	return &info, nil
}

// validPersonalCode reports whether code is "EE" followed by 11 digits.
func validPersonalCode(code string) bool {
	if len(code) != len("EE")+11 || code[0] != 'E' || code[1] != 'E' {
		return false
	}
	for i := 2; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

// selfActor converts validated authenticated userinfo to the logged-in person
// actor: the EE prefix is stripped once, keeping the declared eleven-digit
// namespace shared with the other portals.
func selfActor(info *userinfo) tara.Actor {
	return tara.Actor{
		ID:       strings.TrimPrefix(info.PersonalCode, "EE"),
		Name:     info.FullName,
		Kind:     "person",
		Relation: "SELF",
	}
}

// reportSelf stages verified self evidence only for a session that represents
// the citizen who logged in. A company session is ignored here so that status
// behaviour is unchanged and no company identity enters the registry.
func reportSelf(c tara.Client, info *userinfo) error {
	if info.RepresentedParty.Type != representedPartyCitizen {
		return nil
	}
	return tara.ReportSelf(c, selfActor(info), "")
}

// personUserinfo is the helper every tool uses: it reads userinfo and refuses
// a session that acts as a company. A verified person session stages its
// authenticated self evidence for the core.
func (s *Service) personUserinfo(ctx context.Context, c tara.Client) (*userinfo, error) {
	info, err := s.toolUserinfo(ctx, c)
	if err != nil {
		return nil, err
	}
	if info.RepresentedParty.Type != representedPartyCitizen {
		return nil, errActingAsCompany
	}
	if err := tara.ReportSelf(c, selfActor(info), ""); err != nil {
		return nil, err
	}
	return info, nil
}

package rahvastikuregister

import (
	"context"
	"net/http"
	"strings"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// dataCheckRole is the role the register gives a person who must check and
// save their data on the portal before its other reads answer.
const dataCheckRole = "ROLE_DATAUPDATEREQUIRED"

// account is the part of GET /api/account the plugin reads.
type account struct {
	Code        string   `json:"code"`
	ID          string   `json:"id"`
	Login       string   `json:"login"`
	FirstName   string   `json:"firstName"`
	LastName    string   `json:"lastName"`
	Authorities []string `json:"authorities"`
}

// name returns the person's full name from the first and last name fields.
func (a *account) name() string {
	return strings.TrimSpace(strings.TrimSpace(a.FirstName) + " " + strings.TrimSpace(a.LastName))
}

// restricted reports whether the register asks the person to check and save
// their data before other reads answer.
func (a *account) restricted() bool {
	for _, role := range a.Authorities {
		if role == dataCheckRole {
			return true
		}
	}
	return false
}

// selfActor converts a validated account to the logged-in person actor.
func selfActor(a *account) tara.Actor {
	return tara.Actor{
		ID:       a.Code,
		Name:     a.name(),
		Kind:     "person",
		Relation: "SELF",
	}
}

// readAccount reads GET /api/account and validates its shape. A 401 is expired
// for a session method and maybe-expired for a tool; 403 is maybe-expired;
// every other non-200 status or an unreadable body is an upstream failure that
// never carries the body.
func (s *Service) readAccount(ctx context.Context, c tara.Client, forTool bool) (*account, error) {
	resp, err := doJSON(ctx, c, "account", nil, nil)
	if err != nil {
		return nil, err
	}
	switch resp.Status {
	case http.StatusOK:
	case http.StatusUnauthorized:
		if forTool {
			return nil, tara.ErrMaybeExpired
		}
		return nil, tara.ErrExpired
	case http.StatusForbidden:
		return nil, tara.ErrMaybeExpired
	default:
		return nil, tara.Errf(tara.CodeUpstream, "unexpected status %d", resp.Status)
	}
	return parseAccount(resp.Body)
}

// parseAccount decodes the account answer and refuses anything that does not
// name the logged-in person with a valid personal code and authorities.
func parseAccount(body []byte) (*account, error) {
	var acc account
	if err := service.DecodeOne(body, &acc); err != nil {
		return nil, errUnreadableAnswer
	}
	if !validPersonalCode(acc.Code) || acc.name() == "" || len(acc.Authorities) == 0 {
		return nil, errUnreadableAnswer
	}
	for _, role := range acc.Authorities {
		if role == "" || strings.TrimSpace(role) != role {
			return nil, errUnreadableAnswer
		}
	}
	return &acc, nil
}

// validPersonalCode reports whether code is exactly eleven ASCII digits.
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

// accountForTool reads the account once for a tool and stages the verified
// self evidence. whoami uses it directly; every other tool uses usableAccount.
func (s *Service) accountForTool(ctx context.Context, c tara.Client) (*account, error) {
	acc, err := s.readAccount(ctx, c, true)
	if err != nil {
		return nil, err
	}
	if err := tara.ReportSelf(c, selfActor(acc), ""); err != nil {
		return nil, err
	}
	return acc, nil
}

// usableAccount is the shared first step of every tool except whoami: it reads
// /api/account once and stops before any protected read when the register
// requires the person to check and save their data.
func (s *Service) usableAccount(ctx context.Context, c tara.Client) (*account, error) {
	acc, err := s.accountForTool(ctx, c)
	if err != nil {
		return nil, err
	}
	if acc.restricted() {
		return nil, errDataCheckRequired
	}
	return acc, nil
}

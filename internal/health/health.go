// Package health talks to Terviseportaal (minu.terviseportaal.ee).
//
// The portal is a React SPA: every HTML URL answers the same shell, logged in
// or not, and the data lives under /api/* behind the __Host-SESSION cookie.
// Two endpoints make a stored session manageable:
//
//	GET /sso/token-info  {"expiresAt":<unix>,"amr":"smartid"}
//	GET /sso/refresh     200, empty body, sets expiresAt to now+15m
//
// Refresh is a plain cookie GET — no CSRF, no phone — so a 10-minute timer
// keeps a session alive indefinitely.
package health

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/internal/tara"
)

// Base is the portal origin.
const Base = "https://minu.terviseportaal.ee"

// Prober is the subset of tara.Session the client needs.
type Prober interface {
	ProbeH(ctx context.Context, url string, hdr map[string]string) (int, []byte, string, error)
}

// Client is a read-only Terviseportaal API client bound to one stored session.
type Client struct {
	Base string
	Do   Prober

	// personCode is the isikukood from /api/auth/current-user; every /api call
	// must carry it as x-upp-personal-code or the portal answers 400.
	personCode string
}

// PrescriptionAccept is the only endpoint that insists on a vendor media type
// (everything else is happy with */* once x-upp-personal-code is present).
const PrescriptionAccept = "application/vnd.health-portal.prescription.list+json; version=4.0; charset=utf-8"

// Open binds the client to the stored session of a service (default health).
func Open(service string) (*Client, error) {
	if service == "" {
		service = "health"
	}
	sess, err := tara.LoadSession(service)
	if err != nil {
		return nil, fmt.Errorf("no stored session for %q: %w", service, err)
	}
	return &Client{Base: Base, Do: sess}, nil
}

// APIError is a non-2xx answer from the portal.
type APIError struct {
	Status int
	Path   string
	Body   string
}

func (e *APIError) Error() string {
	hint := ""
	if e.Status == 401 || e.Status == 403 {
		hint = " — session expired (run `tara-broker refresh health` or log in again)"
	}
	body := strings.TrimSpace(e.Body)
	if len(body) > 160 {
		body = body[:160] + "…"
	}
	if body != "" {
		return fmt.Sprintf("terviseportaal %s: HTTP %d%s: %s", e.Path, e.Status, hint, body)
	}
	return fmt.Sprintf("terviseportaal %s: HTTP %d%s", e.Path, e.Status, hint)
}

// Get performs an authenticated GET and returns the raw JSON body.
func (c *Client) Get(ctx context.Context, path string) (json.RawMessage, error) {
	return c.GetAccept(ctx, path, "*/*")
}

// GetAccept is Get with an explicit Accept header.
func (c *Client) GetAccept(ctx context.Context, path, accept string) (json.RawMessage, error) {
	code, err := c.PersonCode(ctx)
	if err != nil {
		return nil, err
	}
	status, body, _, err := c.Do.ProbeH(ctx, c.Base+path, map[string]string{
		"Accept":              accept,
		"x-upp-personal-code": code,
		"Accept-Language":     "et,en;q=0.8",
	})
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", path, err)
	}
	if status < 200 || status >= 300 {
		return nil, &APIError{Status: status, Path: path, Body: string(body)}
	}
	if len(body) == 0 {
		return json.RawMessage("null"), nil
	}
	return json.RawMessage(body), nil
}

// PersonCode returns (and caches) the session's isikukood.
func (c *Client) PersonCode(ctx context.Context) (string, error) {
	if c.personCode != "" {
		return c.personCode, nil
	}
	status, body, _, err := c.Do.ProbeH(ctx, c.Base+"/api/auth/current-user", map[string]string{"Accept": "*/*"})
	if err != nil {
		return "", fmt.Errorf("current-user: %w", err)
	}
	if status < 200 || status >= 300 {
		return "", &APIError{Status: status, Path: "/api/auth/current-user", Body: string(body)}
	}
	var wire struct {
		IDCode string `json:"idCode"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return "", fmt.Errorf("current-user: %w", err)
	}
	if wire.IDCode == "" {
		return "", fmt.Errorf("current-user: no idCode in %s", body)
	}
	c.personCode = wire.IDCode
	return wire.IDCode, nil
}

// TokenInfo is /sso/token-info.
type TokenInfo struct {
	ExpiresAt time.Time `json:"-"`
	AMR       string    `json:"amr"`
}

// TokenInfo reads the current token expiry.
func (c *Client) TokenInfo(ctx context.Context) (TokenInfo, error) {
	body, err := c.ssoGet(ctx, "/sso/token-info")
	if err != nil {
		return TokenInfo{}, err
	}
	var wire struct {
		ExpiresAt int64  `json:"expiresAt"`
		AMR       string `json:"amr"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return TokenInfo{}, fmt.Errorf("token-info: %w", err)
	}
	return TokenInfo{ExpiresAt: time.Unix(wire.ExpiresAt, 0), AMR: wire.AMR}, nil
}

// Refresh slides the session: GET /sso/refresh then re-read the expiry.
func (c *Client) Refresh(ctx context.Context) (TokenInfo, error) {
	if _, err := c.ssoGet(ctx, "/sso/refresh"); err != nil {
		return TokenInfo{}, err
	}
	return c.TokenInfo(ctx)
}

// ssoGet hits /sso/* which needs only the cookie, no personal-code header.
func (c *Client) ssoGet(ctx context.Context, path string) ([]byte, error) {
	status, body, _, err := c.Do.ProbeH(ctx, c.Base+path, map[string]string{"Accept": "*/*"})
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", path, err)
	}
	if status < 200 || status >= 300 {
		return nil, &APIError{Status: status, Path: path, Body: string(body)}
	}
	return body, nil
}

// --- read-only portal endpoints ---

// CurrentUser is /api/auth/current-user: name, isikukood, permissions.
func (c *Client) CurrentUser(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/auth/current-user")
}

// Appointments is /api/appointments.
func (c *Client) Appointments(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/appointments")
}

// Referrals is /api/referrals (saatekirjad).
func (c *Client) Referrals(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/referrals")
}

// Prescriptions is /api/prescriptions for the SOLD and WRITTEN request types.
func (c *Client) Prescriptions(ctx context.Context, from, to time.Time) (json.RawMessage, error) {
	q := url.Values{
		"startDate":    {from.Format("2006-01-02")},
		"endDate":      {to.Format("2006-01-02")},
		"requestTypes": {"SOLD,WRITTEN"},
	}
	return c.GetAccept(ctx, "/api/prescriptions?"+q.Encode(), PrescriptionAccept)
}

// HealthHistory is /api/health-history: visits, analyses, procedures.
func (c *Client) HealthHistory(ctx context.Context, from, to time.Time) (json.RawMessage, error) {
	q := url.Values{
		"startFrom": {from.Format("2006-01-02")},
		"dateTo":    {to.Format("2006-01-02")},
	}
	return c.Get(ctx, "/api/health-history?"+q.Encode())
}

// DentalBenefit is /api/benefits/dental-benefit.
func (c *Client) DentalBenefit(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/benefits/dental-benefit")
}

// DentalProsthesisBenefit is /api/benefits/dental-prosthesis-benefit.
func (c *Client) DentalProsthesisBenefit(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/benefits/dental-prosthesis-benefit")
}

// BloodType is /api/dashboard/blood-type.
func (c *Client) BloodType(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/dashboard/blood-type")
}

// Immunizations is /api/immunizations/recommendations.
func (c *Client) Immunizations(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/immunizations/recommendations")
}

// Practitioner is /api/settings/practitioner (chosen family doctor).
func (c *Client) Practitioner(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/settings/practitioner")
}

// QuickLinks is /api/dashboard/quicklinks.
func (c *Client) QuickLinks(ctx context.Context) (json.RawMessage, error) {
	return c.Get(ctx, "/api/dashboard/quicklinks")
}

// Window returns the default [from, to] range for list endpoints.
func Window(months int) (time.Time, time.Time) {
	now := time.Now()
	return now.AddDate(0, -months, 0), now
}

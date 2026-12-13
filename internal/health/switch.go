package health

import (
	"context"
	"encoding/json"
	"net/http"
)

// RepresentativeRoot is the OID root of person identifiers in the portal.
const RepresentativeRoot = "1.3.6.1.4.1.28284.6.2.2.1"

// currentUserPut is the media type the portal demands for switching the
// represented person. A plain application/json is answered 415.
const currentUserPut = "application/vnd.health-portal.current-user.put-request+json;version=1.0;charset=utf-8"

// Switch changes the active person of the stored session (self ↔ child).
//
// The portal keeps the choice server-side: PUT /api/auth/current-user with the
// representative's id, then every /api call resolves to that person. The
// switch is persistent for the whole session — including other clients that
// share the cookie jar — until switched back.
func (c *Client) Switch(ctx context.Context, idCode string) error {
	if idCode == "" {
		return &APIError{Status: 0, Path: "/api/auth/current-user", Body: "empty personal code"}
	}
	payload, err := json.Marshal(map[string]any{
		"id": map[string]string{"root": RepresentativeRoot, "extension": idCode},
	})
	if err != nil {
		return err
	}
	status, body, _, err := c.Do.Do(ctx, http.MethodPut, c.Base+"/api/auth/current-user", map[string]string{
		"Content-Type": currentUserPut,
		"Accept":       "*/*",
	}, payload)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return &APIError{Status: status, Path: "/api/auth/current-user (PUT)", Body: string(body)}
	}
	c.personCode = "" // the subject changed; re-read on the next call
	return nil
}

// Self is a shortcut for switching back to the authenticated person.
func (c *Client) Self(ctx context.Context, idCode string) error {
	return c.Switch(ctx, idCode)
}

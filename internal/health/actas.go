package health

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
)

// switchMu serialises role switches: the active person is server-side session
// state, so two concurrent "act as" calls must not interleave their PUTs.
var switchMu sync.Mutex

// ActivePerson returns the isikukood the stored session currently resolves to.
func (c *Client) ActivePerson(ctx context.Context) (string, error) {
	user, err := c.CurrentUser(ctx)
	if err != nil {
		return "", err
	}
	var who struct {
		IDCode string `json:"idCode"`
	}
	if err := json.Unmarshal(user, &who); err != nil {
		return "", err
	}
	return who.IDCode, nil
}

// As runs fn with the session switched to idCode, then restores the person who
// was active before. Calls are serialised, so parallel tool calls that act as
// different people cannot see each other's subject.
//
// The restore is best effort but reported: if it fails the caller learns that
// the session is left on someone else.
func (c *Client) As(ctx context.Context, idCode string, fn func() error) error {
	switchMu.Lock()
	defer switchMu.Unlock()

	before, err := c.ActivePerson(ctx)
	if err != nil {
		return fmt.Errorf("cannot read the active person: %w", err)
	}
	if before == idCode {
		return fn()
	}
	if err := c.Switch(ctx, idCode); err != nil {
		return fmt.Errorf("switch to %s: %w", idCode, err)
	}
	err = fn()
	if rerr := c.Switch(ctx, before); rerr != nil {
		if err != nil {
			return fmt.Errorf("%w (and restoring %s failed: %v)", err, before, rerr)
		}
		return fmt.Errorf("restoring %s: %w", before, rerr)
	}
	return err
}

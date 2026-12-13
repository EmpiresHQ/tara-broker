// Package actors is the generic "who am I acting for" layer.
//
// The active actor is context the agent owns: it chooses a person or a company
// per service, the broker remembers the choice, and a dashboard can only show
// it. Portals differ in how a switch is expressed — Terviseportaal keeps the
// subject server-side and needs a PUT, EMTA takes a company registration code,
// Transpordiamet shows vehicles of a company — so every service plugs its own
// Source into the registry.
package actors

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/mvp/internal/tara"
)

// Kind distinguishes a natural person from an organisation.
const (
	KindPerson  = "person"
	KindCompany = "company"
)

// Actor is one identity a session may represent.
type Actor struct {
	ID         string `json:"id"`                 // isikukood or registry code
	Name       string `json:"name"`               // display name
	Kind       string `json:"kind"`               // person | company
	Relation   string `json:"relation,omitempty"` // SELF, CHILD1, BOARD_MEMBER, …
	Active     bool   `json:"active,omitempty"`
	Switchable bool   `json:"switchable"` // false: listed for context, the portal refuses a switch
}

// Source is what one service has to implement to participate.
type Source interface {
	// Actors lists every identity the stored session may act for, with the
	// currently active one marked.
	Actors(ctx context.Context) ([]Actor, error)
	// Activate switches the session to that identity.
	Activate(ctx context.Context, id string) error
	// Active returns the identity the session resolves to right now.
	Active(ctx context.Context) (Actor, error)
}

// registry maps a service name to its Source constructor.
var registry = map[string]func() (Source, error){}

// Register makes a service visible to the actors tools.
func Register(service string, newSource func() (Source, error)) {
	registry[strings.ToLower(service)] = newSource
}

// Open returns the Source of a service.
func Open(service string) (Source, error) {
	f, ok := registry[strings.ToLower(service)]
	if !ok {
		return nil, fmt.Errorf("%s does not expose actors (yet)", service)
	}
	return f()
}

// Choice is the actor the agent picked, persisted so that the choice survives
// process restarts and is visible to the dashboard.
type Choice struct {
	Service string    `json:"service"`
	ID      string    `json:"id"`
	Name    string    `json:"name,omitempty"`
	At      time.Time `json:"at"`
}

func choicePath(service string) string {
	return filepath.Join(tara.Home(), "actors", strings.ToLower(service)+".json")
}

// Remember stores the agent's choice for a service (0600).
func Remember(c Choice) error {
	path := choicePath(c.Service)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if c.At.IsZero() {
		c.At = time.Now()
	}
	body, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(body, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Remembered returns the stored choice, if any.
func Remembered(service string) (Choice, bool) {
	body, err := os.ReadFile(choicePath(service))
	if err != nil {
		return Choice{}, false
	}
	var c Choice
	if json.Unmarshal(body, &c) != nil {
		return Choice{}, false
	}
	return c, true
}

// Clear forgets the stored choice (the session itself is not touched).
func Clear(service string) error {
	err := os.Remove(choicePath(service))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

package health

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The synthetic people this file's integration tests use. The ids are
// stand-ins for personal codes, and no failure message prints one.
const (
	integrationService       = "health"
	integrationPrincipalID   = "P1"
	integrationPrincipalName = "Mari Maasikas"
	integrationChildID       = "C1"
	integrationChildName     = "Jaan Maasikas"
	integrationTTL           = 20 * time.Minute
	integrationDone          = "done"

	// IntegrationRegistry constants are canonical synthetic Estonian person
	// codes used only by the registry test. No failure message prints them.
	integrationRegistryPrincipalID   = "48001010001"
	integrationRegistryPrincipalName = "Mari Maasikas"
	integrationRegistryChildID       = "49001010002"
	integrationRegistryChildName     = "Jaan Maasikas"
)

// newIntegrationCore builds the real core around the real health plugin and
// the fake portal, with the service enabled and waiting for a login. The store
// lives in a temporary directory and the core is closed when the test ends.
func newIntegrationCore(t *testing.T) (*tara.Core, *fakeportal.Portal, *Service) {
	t.Helper()
	c, p, svc, _ := newIntegrationCoreFor(t,
		integrationPrincipalID, integrationPrincipalName,
		integrationChildID, integrationChildName)
	return c, p, svc
}

// newRegistryIntegrationCore builds the real core around the real health
// plugin and the fake portal with canonical synthetic person codes, so that
// the shared registry records its actors, and returns the store to read them.
func newRegistryIntegrationCore(t *testing.T) (*tara.Core, *fakeportal.Portal, *Service, *store.Store) {
	t.Helper()
	return newIntegrationCoreFor(t,
		integrationRegistryPrincipalID, integrationRegistryPrincipalName,
		integrationRegistryChildID, integrationRegistryChildName)
}

// newIntegrationCoreFor builds the integration core for the given identities.
func newIntegrationCoreFor(t *testing.T, principalID, principalName, childID, childName string) (*tara.Core, *fakeportal.Portal, *Service, *store.Store) {
	t.Helper()
	p := fakeportal.New(t)
	p.AddPerson(principalID, principalName)
	p.AddPerson(childID, childName)
	p.AddChild(principalID, childID)
	p.SetTTL(integrationTTL)

	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("store.Open returned an error: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	svc := New(Options{Origin: p.URL})
	c, err := tara.New(tara.Options{
		Store:      st,
		Services:   []tara.Service{svc},
		Clock:      p.Clock,
		Transport:  p.Transport(),
		TARABase:   p.TARAURL,
		GovSSOHost: "govsso.test",
		Policies:   map[string]tara.Policy{svc.Name(): svc.Manifest().Policy},
	})
	if err != nil {
		t.Fatalf("tara.New returned an error: %v", err)
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error: %v", err)
	}
	t.Cleanup(c.Close)
	if err := c.Enable(integrationService, "admin"); err != nil {
		t.Fatalf("Enable returned an error: %v", err)
	}
	return c, p, svc, st
}

// integrationRequestSeen reports whether the fake has received a request with
// this method and path.
func integrationRequestSeen(p *fakeportal.Portal, method, path string) bool {
	for _, rec := range p.Requests() {
		if rec.Method == method && rec.Path == path {
			return true
		}
	}
	return false
}

// integrationStatus returns the service status, failing the test when the core
// refuses it.
func integrationStatus(t *testing.T, c *tara.Core) tara.Status {
	t.Helper()
	status, err := c.Status(integrationService)
	if err != nil {
		t.Fatalf("Status returned an error: %v", err)
	}
	return status
}

// completeIntegrationLogin walks a QR login of the principal to its end and
// returns the connected status. The portal's callback is held until the test
// has seen it, so the fake's clock does not advance while the portal creates
// the session and the expiry is exact.
func completeIntegrationLogin(t *testing.T, c *tara.Core, p *fakeportal.Portal) tara.Status {
	t.Helper()
	return completeLoginAs(t, c, p, integrationPrincipalID)
}

// completeRegistryLogin walks a QR login of the canonical registry principal.
func completeRegistryLogin(t *testing.T, c *tara.Core, p *fakeportal.Portal) tara.Status {
	t.Helper()
	return completeLoginAs(t, c, p, integrationRegistryPrincipalID)
}

// completeLoginAs walks a QR login of person to its end and returns the
// connected status.
func completeLoginAs(t *testing.T, c *tara.Core, p *fakeportal.Portal, person string) tara.Status {
	t.Helper()
	p.LoginAs(person)
	p.ResetRequests()

	release := p.Hold(http.MethodGet, "/sso/callback")
	defer release()

	id, err := c.BeginLogin(integrationService, tara.LoginOptions{Method: tara.LoginSmartIDQR})
	if err != nil {
		t.Fatalf("BeginLogin returned an error: %v", err)
	}
	if id == "" {
		t.Fatalf("BeginLogin returned an empty attempt id")
	}
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Confirm()
	p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool {
		return integrationRequestSeen(p, http.MethodGet, "/sso/callback")
	})
	release()

	fakeportal.Eventually(t, func() bool {
		return c.Login(integrationService).State == integrationDone &&
			integrationStatus(t, c).State == tara.StateConnected
	})
	view := c.Login(integrationService)
	if view.State != integrationDone {
		t.Fatalf("the login ended in state %q with error %q, want %q",
			view.State, view.Error, integrationDone)
	}
	status := integrationStatus(t, c)
	if status.State != tara.StateConnected {
		t.Fatalf("after a completed login the service is in state %q, want %q",
			status.State, tara.StateConnected)
	}
	return status
}

// integrationTool returns the named tool of svc, failing when it is missing.
func integrationTool(t *testing.T, svc *Service, name string) service.Tool {
	t.Helper()
	for _, tool := range svc.Tools() {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("the plugin offers no tool named %q", name)
	return service.Tool{}
}

// integrationResult decodes a whoami result without rounding or losing fields,
// so that the assertions compare exact values.
func integrationWhoami(t *testing.T, value any) map[string]any {
	t.Helper()
	if value == nil {
		t.Fatalf("the whoami call returned no result")
	}
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("the whoami result does not marshal to JSON: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("the whoami result is not a JSON object: %v", err)
	}
	return out
}

// integrationLastRequest returns the last request the fake received for this
// method and path, failing when there was none.
func integrationLastRequest(t *testing.T, p *fakeportal.Portal, method, path string) fakeportal.Recorded {
	t.Helper()
	requests := p.Requests()
	for i := len(requests) - 1; i >= 0; i-- {
		if requests[i].Method == method && requests[i].Path == path {
			return requests[i]
		}
	}
	t.Fatalf("the fake received no %s %s", method, path)
	return fakeportal.Recorded{}
}

func TestLoginAndDiscovery(t *testing.T) {
	c, p, _ := newIntegrationCore(t)

	status := completeIntegrationLogin(t, c, p)

	if status.Principal == nil {
		t.Fatalf("a connected service reports no principal")
	}
	if status.Principal.ID != integrationPrincipalID {
		t.Fatalf("the principal is not the person who logged in")
	}
	if status.Principal.Name != integrationPrincipalName {
		t.Fatalf("the principal's name does not match the expected value")
	}
	if status.Principal.Relation != "SELF" {
		t.Fatalf("the principal's relation = %q, want %q", status.Principal.Relation, "SELF")
	}
	wantExpiry := p.Clock.Now().Add(integrationTTL)
	if !status.ExpiresAt.Equal(wantExpiry) {
		t.Fatalf("the expiry = %v, want %v", status.ExpiresAt, wantExpiry)
	}

	var actors []tara.KnownActor
	fakeportal.Eventually(t, func() bool {
		var err error
		actors, err = c.Actors(integrationService)
		return err == nil && len(actors) == 2
	})
	if actors[0].ID != integrationPrincipalID || actors[0].Name != integrationPrincipalName {
		t.Fatalf("the first discovered identity is not the principal who logged in")
	}
	if actors[0].Relation != "SELF" || actors[0].Switchable != tara.SwitchYes {
		t.Fatalf("the principal is discovered with relation %q and switchable %q, want %q and %q",
			actors[0].Relation, actors[0].Switchable, "SELF", tara.SwitchYes)
	}
	if actors[1].ID != integrationChildID || actors[1].Name != integrationChildName {
		t.Fatalf("the second discovered identity is not the child")
	}
	if actors[1].Relation != "CHILD1" || actors[1].Switchable != tara.SwitchUnknown {
		t.Fatalf("the child is discovered with relation %q and switchable %q, want %q and %q",
			actors[1].Relation, actors[1].Switchable, "CHILD1", tara.SwitchUnknown)
	}
}

func TestToolAsPrincipal(t *testing.T) {
	c, p, svc := newIntegrationCore(t)
	completeIntegrationLogin(t, c, p)
	fakeportal.Eventually(t, func() bool {
		actors, err := c.Actors(integrationService)
		return err == nil && len(actors) == 2
	})
	whoami := integrationTool(t, svc, "whoami")
	p.ResetRequests()

	result, subject, err := c.Run(context.Background(), integrationService, "",
		tara.RunHooks{},
		func(ctx context.Context, op *tara.Op) (any, error) {
			return whoami.Handler(ctx, op, json.RawMessage(`{}`))
		})
	if err != nil {
		t.Fatalf("Run returned an error (code %q)", tara.CodeOf(err))
	}
	if subject.ID != integrationPrincipalID || subject.Relation != "SELF" {
		t.Fatalf("Run reports a subject with relation %q, want the principal with %q",
			subject.Relation, "SELF")
	}
	got := integrationWhoami(t, result)
	if got["id"] != integrationPrincipalID {
		t.Fatalf("whoami did not report the principal's id")
	}
	if got["name"] != integrationPrincipalName {
		t.Fatalf("whoami reported a name that does not match the expected value")
	}
	if got["relation"] != "SELF" {
		t.Fatalf("whoami reported relation %q, want %q", got["relation"], "SELF")
	}

	if subject := p.Subject(p.LastSession()); subject != integrationPrincipalID {
		t.Fatalf("after the call the fake's session no longer resolves to the principal")
	}
	rec := integrationLastRequest(t, p, http.MethodGet, "/api/auth/current-user")
	if rec.Header.Get("x-upp-personal-code") != integrationPrincipalID {
		t.Fatalf("the whoami request did not carry the principal's code")
	}
}

func TestToolAsChild(t *testing.T) {
	c, p, svc := newIntegrationCore(t)
	completeIntegrationLogin(t, c, p)
	fakeportal.Eventually(t, func() bool {
		actors, err := c.Actors(integrationService)
		return err == nil && len(actors) == 2
	})
	whoami := integrationTool(t, svc, "whoami")

	result, subject, err := c.Run(context.Background(), integrationService, integrationChildID,
		tara.RunHooks{},
		func(ctx context.Context, op *tara.Op) (any, error) {
			return whoami.Handler(ctx, op, json.RawMessage(`{}`))
		})
	if err != nil {
		t.Fatalf("Run returned an error (code %q)", tara.CodeOf(err))
	}
	if subject.ID != integrationChildID || subject.Name != integrationChildName || subject.Relation != "CHILD1" {
		t.Fatalf("Run reports a subject with relation %q, want the child with %q",
			subject.Relation, "CHILD1")
	}
	got := integrationWhoami(t, result)
	if got["id"] != integrationChildID {
		t.Fatalf("whoami did not report the child's id")
	}
	if got["name"] != integrationChildName {
		t.Fatalf("whoami reported a name that does not match the expected value")
	}
	if got["relation"] != "CHILD1" {
		t.Fatalf("whoami reported relation %q, want %q", got["relation"], "CHILD1")
	}

	if current := p.Subject(p.LastSession()); current != integrationChildID {
		t.Fatalf("after the call the fake's session does not resolve to the child")
	}
	rec := integrationLastRequest(t, p, http.MethodGet, "/api/auth/current-user")
	if rec.Header.Get("x-upp-personal-code") != integrationChildID {
		t.Fatalf("the whoami request did not carry the child's code")
	}
}

func TestExpiredSession(t *testing.T) {
	c, p, svc := newIntegrationCore(t)
	completeIntegrationLogin(t, c, p)
	fakeportal.Eventually(t, func() bool {
		actors, err := c.Actors(integrationService)
		return err == nil && len(actors) == 2
	})
	whoami := integrationTool(t, svc, "whoami")
	p.ResetRequests()
	p.Expire(p.LastSession())

	ran := false
	result, subject, err := c.Run(context.Background(), integrationService, "",
		tara.RunHooks{},
		func(ctx context.Context, op *tara.Op) (any, error) {
			ran = true
			return whoami.Handler(ctx, op, json.RawMessage(`{}`))
		})
	if tara.CodeOf(err) != tara.CodeNotConnected {
		t.Fatalf("Run on an expired session gave code %q, want %q", tara.CodeOf(err), tara.CodeNotConnected)
	}
	if result != nil {
		t.Fatalf("Run on an expired session returned a result")
	}
	if subject != (tara.Actor{}) {
		t.Fatalf("Run on an expired session reported a subject")
	}
	if ran {
		t.Fatalf("the tool handler ran on an expired session")
	}
	if !integrationRequestSeen(p, http.MethodGet, "/api/auth/current-user") {
		t.Fatalf("the expired call made no current-user request")
	}
	if got := integrationStatus(t, c).State; got != tara.StateNotConnected {
		t.Fatalf("after the expired call the service is in state %q, want %q",
			got, tara.StateNotConnected)
	}
}

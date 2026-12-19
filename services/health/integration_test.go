package health

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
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
	integrationPhone         = "+37250000000"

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
	// Let the automatic connect care pass finish its practitioner reads before
	// returning, so setup traffic cannot mix with the test's own request
	// snapshots. The fake clock stays frozen while it runs.
	fakeportal.Eventually(t, func() bool {
		actors, err := c.Actors(integrationService)
		if err != nil || len(actors) == 0 {
			return false
		}
		want := 0
		for _, actor := range actors {
			if actor.Kind == "person" && actor.Switchable != tara.SwitchNo {
				want++
			}
		}
		return want > 0 && requestCount(p, http.MethodGet, "/api/settings/practitioner") >= want
	})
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
	// The automatic connect care pass verifies the child's unknown
	// switchability through the ordinary guarded switch and read-back, so the
	// cached row records the verified yes.
	if actors[1].Relation != "CHILD1" || actors[1].Switchable != tara.SwitchYes {
		t.Fatalf("the child is discovered with relation %q and switchable %q, want %q and %q",
			actors[1].Relation, actors[1].Switchable, "CHILD1", tara.SwitchYes)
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

// The synthetic practitioner answer and values of the care scheduler tests.
// None is a real doctor, clinic or platform, and no failure message prints a
// personal code.
const (
	dailyCareGPCode           = "G7"
	dailyCareGPName           = "Doctor Seven"
	dailyCareGPList           = "List Seven"
	dailyCarePracticeReg      = "00123457"
	dailyCarePracticeName     = "Clinic Seven"
	dailyCarePlatformCode     = "PC7"
	dailyCarePlatformName     = "Platform Seven"
	dailyCarePlatformHost     = "seven.example"
	dailyCareSyntheticTTL     = 72 * time.Hour
	dailyCarePractitionerBody = `{"result":{"practitionerCode":"G7","practitionerName":"Doctor Seven",` +
		`"practitionerListName":"List Seven","organizationName":"Clinic Seven",` +
		`"organizationRegCode":"00123457","platform":{"code":"PC7","name":"Platform Seven",` +
		`"url":"https://Seven.Example/info?x=1#frag"},"contacts":[{"phone":"123"}]}}`
)

// dailyCareWant is the observation the synthetic practitioner answer must
// yield through every path.
func dailyCareWant() tara.CareData {
	return tara.CareData{
		GPCode:       dailyCareGPCode,
		GPName:       dailyCareGPName,
		GPList:       dailyCareGPList,
		PracticeReg:  dailyCarePracticeReg,
		PracticeName: dailyCarePracticeName,
		PlatformCode: dailyCarePlatformCode,
		PlatformName: dailyCarePlatformName,
		PlatformHost: dailyCarePlatformHost,
	}
}

// requireDailyCareEvidence compares one stored record with the expected
// observation without printing an identity or the whole record.
func requireDailyCareEvidence(t *testing.T, what string, got store.CareRecord, want tara.CareData) {
	t.Helper()
	requireCareFields(t, what, tara.CareData{
		GPCode:       got.GPCode,
		GPName:       got.GPName,
		GPList:       got.GPList,
		PracticeReg:  got.PracticeReg,
		PracticeName: got.PracticeName,
		PlatformCode: got.PlatformCode,
		PlatformName: got.PlatformName,
		PlatformHost: got.PlatformHost,
	}, want)
}

// uncappedTestPolicy returns a copy of p whose login bindings declare no
// lifetime cap: the synthetic daily-care fixtures keep one session alive past
// the production GovSSO 12 h bound to exercise the 24 h care schedule.
func uncappedTestPolicy(p tara.Policy) tara.Policy {
	bindings := make([]authn.Binding, len(p.Login.Bindings))
	copy(bindings, p.Login.Bindings)
	for i := range bindings {
		bindings[i].MaxAge = 0
	}
	p.Login.Bindings = bindings
	return p
}

// newDailyCareIntegrationCore builds a health core with a long synthetic
// session, the registry-backed owner and child, and every fixture the
// overview and profile tools read.
func newDailyCareIntegrationCore(t *testing.T) (*tara.Core, *fakeportal.Portal, *Service, *store.Store) {
	t.Helper()
	p := fakeportal.New(t)
	p.AddPerson(integrationRegistryPrincipalID, integrationRegistryPrincipalName)
	p.AddPerson(integrationRegistryChildID, integrationRegistryChildName)
	p.AddChild(integrationRegistryPrincipalID, integrationRegistryChildID)
	p.SetTTL(dailyCareSyntheticTTL)
	p.SetData("/api/settings/practitioner", integrationRegistryPrincipalID, dailyCarePractitionerBody)
	p.SetData("/api/settings/practitioner", integrationRegistryChildID, dailyCarePractitionerBody)
	p.SetData("/api/benefits/dental-benefit", integrationRegistryPrincipalID, testdata(t, "dental-benefit.json"))
	p.SetData("/api/appointments", integrationRegistryPrincipalID, testdata(t, "appointments.json"))
	p.SetData("/api/referrals", integrationRegistryPrincipalID, testdata(t, "referrals.json"))
	p.SetData("/api/prescriptions", integrationRegistryPrincipalID, testdata(t, "prescriptions.json"))
	p.SetData("/api/settings/contact-details", integrationRegistryPrincipalID, testdata(t, "contact-details.json"))
	p.SetData("/api/settings/european-health-insurance-card", integrationRegistryPrincipalID, testdata(t, "ehic.json"))

	st, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("store.Open returned an error")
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
		Policies:   map[string]tara.Policy{svc.Name(): uncappedTestPolicy(svc.Manifest().Policy)},
	})
	if err != nil {
		t.Fatalf("tara.New returned an error")
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error")
	}
	t.Cleanup(c.Close)
	if err := c.Enable(integrationService, "admin"); err != nil {
		t.Fatalf("Enable returned an error")
	}
	return c, p, svc, st
}

// healthCareAuditCount returns the number of background care-check audit rows.
func healthCareAuditCount(st *store.Store) (int, error) {
	rows, err := st.AuditList(0, 200)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, row := range rows {
		if row.Tool == "care-check" {
			n++
		}
	}
	return n, nil
}

// waitHealthCareAudits waits until exactly want background care audit rows
// exist and their records are already stored.
func waitHealthCareAudits(t *testing.T, st *store.Store, want int) {
	t.Helper()
	fakeportal.Eventually(t, func() bool {
		n, err := healthCareAuditCount(st)
		return err == nil && n >= want
	})
	n, err := healthCareAuditCount(st)
	if err != nil {
		t.Fatalf("AuditList returned an error")
	}
	if n != want {
		t.Fatalf("the care passes wrote %d care audit rows, want %d", n, want)
	}
}

// healthRegistryPersonID resolves one known person reference.
func healthRegistryPersonID(t *testing.T, st *store.Store, code string) int64 {
	t.Helper()
	id, err := st.KnownIdentity(code)
	if err != nil {
		t.Fatalf("the registry holds no reference for an expected person")
	}
	return id.PersonID
}

// runHealthToolAsPrincipal runs one health tool as the logged-in principal.
func runHealthToolAsPrincipal(t *testing.T, c *tara.Core, svc *Service, name string) map[string]any {
	t.Helper()
	tool := integrationTool(t, svc, name)
	result, subject, err := c.Run(context.Background(), integrationService, "", tara.RunHooks{},
		func(ctx context.Context, op *tara.Op) (any, error) {
			return tool.Handler(ctx, op, json.RawMessage(`{}`))
		})
	if err != nil {
		t.Fatalf("%s returned an error (code %q)", name, tara.CodeOf(err))
	}
	if subject.ID != integrationRegistryPrincipalID {
		t.Fatalf("%s did not act as the logged-in principal", name)
	}
	output, ok := result.(map[string]any)
	if !ok {
		t.Fatalf("%s returned no object", name)
	}
	return output
}

// requireCarePractitionerProjection checks the projected practitioner of an
// overview or profile answer still carries the expected code fields.
func requireCarePractitionerProjection(t *testing.T, what string, output map[string]any, want tara.CareData) {
	t.Helper()
	part, ok := output["practitioner"].(map[string]any)
	if !ok {
		t.Fatalf("%s has no practitioner projection", what)
	}
	if part["practitionerCode"] != want.GPCode || part["organizationRegCode"] != want.PracticeReg {
		t.Fatalf("%s practitioner projection changed", what)
	}
}

// TestDailyCarePass checks the connect and daily background passes on the real
// health plugin: one practitioner GET per eligible actor per pass, identical
// evidence across the connect, overview, profile and daily paths, and no
// background traffic before the 24 h due time.
func TestDailyCarePass(t *testing.T) {
	c, p, svc, st := newDailyCareIntegrationCore(t)
	completeRegistryLogin(t, c, p)
	waitHealthCareAudits(t, st, 2)

	want := dailyCareWant()
	ownerPerson := healthRegistryPersonID(t, st, integrationRegistryPrincipalID)
	childPerson := healthRegistryPersonID(t, st, integrationRegistryChildID)
	connectAt := p.Clock.Now().Unix()

	if got := requestCount(p, http.MethodGet, "/api/settings/practitioner"); got != 2 {
		t.Fatalf("the connect pass made %d practitioner GET(s), want 2", got)
	}
	for _, item := range []struct {
		what   string
		person int64
	}{
		{"principal after connect", ownerPerson},
		{"child after connect", childPerson},
	} {
		rec := careHealthCurrent(t, item.what, healthCarePage(t, st, item.person))
		requireDailyCareEvidence(t, item.what, rec, want)
		if rec.CheckSeq != 1 {
			t.Fatalf("%s: check sequence = %d, want 1", item.what, rec.CheckSeq)
		}
		if rec.LastCheckedAt != connectAt {
			t.Fatalf("%s: check time is not the connect time", item.what)
		}
	}

	fakeportal.Never(t, func() bool {
		return requestCount(p, http.MethodGet, "/api/settings/practitioner") != 2
	})
	p.Clock.Advance(23*time.Hour + 59*time.Minute + 50*time.Second)
	fakeportal.Never(t, func() bool {
		return requestCount(p, http.MethodGet, "/api/settings/practitioner") != 2
	})

	overview := runHealthToolAsPrincipal(t, c, svc, "overview")
	requireCarePractitionerProjection(t, "overview", overview, want)
	if got := requestCount(p, http.MethodGet, "/api/settings/practitioner"); got != 3 {
		t.Fatalf("overview brought the practitioner GET count to %d, want 3", got)
	}
	rec := careHealthCurrent(t, "principal after overview", healthCarePage(t, st, ownerPerson))
	requireDailyCareEvidence(t, "principal after overview", rec, want)
	if rec.CheckSeq != 2 {
		t.Fatalf("overview left check sequence %d, want 2", rec.CheckSeq)
	}
	if rec.LastCheckedAt != p.Clock.Now().Unix() {
		t.Fatal("overview did not record its own check time")
	}

	profile := runHealthToolAsPrincipal(t, c, svc, "profile")
	requireCarePractitionerProjection(t, "profile", profile, want)
	if got := requestCount(p, http.MethodGet, "/api/settings/practitioner"); got != 4 {
		t.Fatalf("profile brought the practitioner GET count to %d, want 4", got)
	}
	rec = careHealthCurrent(t, "principal after profile", healthCarePage(t, st, ownerPerson))
	requireDailyCareEvidence(t, "principal after profile", rec, want)
	if rec.CheckSeq != 3 {
		t.Fatalf("profile left check sequence %d, want 3", rec.CheckSeq)
	}
	if n, err := healthCareAuditCount(st); err != nil || n != 2 {
		t.Fatalf("the foreground reads wrote background care audit rows, want exactly 2")
	}

	// AdvanceUntil reaches the 24 h due time and runs one background pass.
	due := time.Unix(connectAt, 0).Add(24 * time.Hour)
	p.Clock.AdvanceUntil(t, time.Second, func() bool {
		return requestCount(p, http.MethodGet, "/api/settings/practitioner") >= 6
	})
	waitHealthCareAudits(t, st, 4)
	fakeportal.Never(t, func() bool {
		n, err := healthCareAuditCount(st)
		return err != nil || requestCount(p, http.MethodGet, "/api/settings/practitioner") != 6 || n != 4
	})

	rec = careHealthCurrent(t, "principal after daily pass", healthCarePage(t, st, ownerPerson))
	requireDailyCareEvidence(t, "principal after daily pass", rec, want)
	if rec.CheckSeq != 4 {
		t.Fatalf("the daily pass left check sequence %d, want 4", rec.CheckSeq)
	}
	if rec.LastCheckedAt < due.Unix() || rec.LastCheckedAt > p.Clock.Now().Unix() {
		t.Fatal("the daily check time is not the 24 h due time")
	}
	childRec := careHealthCurrent(t, "child after daily pass", healthCarePage(t, st, childPerson))
	requireDailyCareEvidence(t, "child after daily pass", childRec, want)
	if childRec.CheckSeq != 2 {
		t.Fatalf("the daily pass left child check sequence %d, want 2", childRec.CheckSeq)
	}
}

// TestProfileBetweenPasses checks that overview and profile record verified
// observations without starting a second scheduler or moving the anchored
// daily pass.
func TestProfileBetweenPasses(t *testing.T) {
	c, p, svc, st := newDailyCareIntegrationCore(t)
	completeRegistryLogin(t, c, p)
	waitHealthCareAudits(t, st, 2)

	want := dailyCareWant()
	ownerPerson := healthRegistryPersonID(t, st, integrationRegistryPrincipalID)
	childPerson := healthRegistryPersonID(t, st, integrationRegistryChildID)
	connectAt := p.Clock.Now().Unix()
	if got := requestCount(p, http.MethodGet, "/api/settings/practitioner"); got != 2 {
		t.Fatalf("the connect pass made %d practitioner GET(s), want 2", got)
	}

	overview := runHealthToolAsPrincipal(t, c, svc, "overview")
	requireCarePractitionerProjection(t, "overview", overview, want)
	profile := runHealthToolAsPrincipal(t, c, svc, "profile")
	requireCarePractitionerProjection(t, "profile", profile, want)
	if got := requestCount(p, http.MethodGet, "/api/settings/practitioner"); got != 4 {
		t.Fatalf("the two foreground reads brought the practitioner GET count to %d, want 4", got)
	}
	rec := careHealthCurrent(t, "principal between passes", healthCarePage(t, st, ownerPerson))
	requireDailyCareEvidence(t, "principal between passes", rec, want)
	if rec.CheckSeq != 3 {
		t.Fatalf("the foreground reads left check sequence %d, want 3", rec.CheckSeq)
	}
	if n, err := healthCareAuditCount(st); err != nil || n != 2 {
		t.Fatal("the foreground reads started a background care pass")
	}

	fakeportal.Never(t, func() bool {
		return requestCount(p, http.MethodGet, "/api/settings/practitioner") != 4
	})
	p.Clock.Advance(23*time.Hour + 59*time.Minute + 50*time.Second)
	fakeportal.Never(t, func() bool {
		return requestCount(p, http.MethodGet, "/api/settings/practitioner") != 4
	})

	p.Clock.AdvanceUntil(t, time.Second, func() bool {
		return requestCount(p, http.MethodGet, "/api/settings/practitioner") >= 6
	})
	waitHealthCareAudits(t, st, 4)
	fakeportal.Never(t, func() bool {
		n, err := healthCareAuditCount(st)
		return err != nil || requestCount(p, http.MethodGet, "/api/settings/practitioner") != 6 || n != 4
	})

	rec = careHealthCurrent(t, "principal after the daily pass", healthCarePage(t, st, ownerPerson))
	requireDailyCareEvidence(t, "principal after the daily pass", rec, want)
	if rec.CheckSeq != 4 {
		t.Fatalf("the daily pass left check sequence %d, want 4", rec.CheckSeq)
	}
	if rec.LastCheckedAt < time.Unix(connectAt, 0).Add(24*time.Hour).Unix() {
		t.Fatal("the daily pass ran before its anchored due time")
	}
	childRec := careHealthCurrent(t, "child after the daily pass", healthCarePage(t, st, childPerson))
	requireDailyCareEvidence(t, "child after the daily pass", childRec, want)
	if childRec.CheckSeq != 2 {
		t.Fatalf("the daily pass left child check sequence %d, want 2", childRec.CheckSeq)
	}
}

// TestRecoveredChildNotAssumed restarts a session that was acting for the
// child. Recovery keeps the stored principal and rediscovery must verify and
// switch back to that principal before it reads the actor list.
func TestRecoveredChildNotAssumed(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(integrationPrincipalID, integrationPrincipalName)
	p.AddPerson(integrationChildID, integrationChildName)
	p.AddChild(integrationPrincipalID, integrationChildID)
	p.SetTTL(integrationTTL)

	dir := filepath.Join(t.TempDir(), "state")
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open returned an error: %v", err)
	}
	var current *tara.Core
	var currentStore *store.Store = st
	t.Cleanup(func() {
		if current != nil {
			current.Close()
		}
		if currentStore != nil {
			currentStore.Close()
		}
	})

	svc := New(Options{Origin: p.URL})
	openCore := func(st *store.Store) *tara.Core {
		t.Helper()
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
			c.Close()
			t.Fatalf("Start returned an error: %v", err)
		}
		return c
	}

	c := openCore(st)
	current = c
	if err := c.Enable(integrationService, "admin"); err != nil {
		t.Fatalf("Enable returned an error: %v", err)
	}
	completeIntegrationLogin(t, c, p)

	whoami := integrationTool(t, svc, "whoami")
	runWhoami := func(c *tara.Core, actorID string) (any, tara.Actor, error) {
		t.Helper()
		return c.Run(context.Background(), integrationService, actorID, tara.RunHooks{},
			func(ctx context.Context, op *tara.Op) (any, error) {
				return whoami.Handler(ctx, op, json.RawMessage(`{}`))
			})
	}

	result, subject, err := runWhoami(c, integrationChildID)
	if err != nil {
		t.Fatalf("the child call before restart returned an error with code %q", tara.CodeOf(err))
	}
	if subject.ID != integrationChildID || subject.Relation != "CHILD1" {
		t.Fatal("the call before restart did not act for the child")
	}
	if got := integrationWhoami(t, result); got["id"] != integrationChildID {
		t.Fatal("the child call before restart returned a result for the wrong person")
	}
	if got := p.Subject(p.LastSession()); got != integrationChildID {
		t.Fatal("the session before restart did not resolve to the child")
	}

	// Close the core and store as a daemon restart would.
	c.Close()
	current = nil
	if err := st.Close(); err != nil {
		t.Fatalf("closing the store returned an error: %v", err)
	}
	currentStore = nil

	st2, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopening the store returned an error: %v", err)
	}
	currentStore = st2
	release := p.Hold(http.MethodGet, "/api/auth/representatives")
	defer release()
	p.ResetRequests()

	c2 := openCore(st2)
	current = c2
	p.WaitRequest(t, http.MethodGet, "/api/auth/representatives")

	// The actor-list read is held before it is answered. At this moment the
	// session must already have been verified and switched back to the stored
	// principal.
	if got := p.Subject(p.LastSession()); got != integrationPrincipalID {
		t.Fatal("rediscovery ran before the recovered session was switched to the principal")
	}
	requests := p.Requests()
	representativesAt, switchedAt := -1, -1
	for i, rec := range requests {
		if rec.Method == http.MethodGet && rec.Path == "/api/auth/representatives" && representativesAt < 0 {
			representativesAt = i
		}
		if rec.Method == http.MethodPut && rec.Path == "/api/auth/current-user" {
			switchedAt = i
		}
	}
	if representativesAt < 0 {
		t.Fatal("the recovered session sent no actor-list request")
	}
	if switchedAt < 0 || switchedAt > representativesAt {
		t.Fatal("the recovered session read the actor list before switching to the principal")
	}
	// After the switch PUT, the core must confirm the principal with a
	// current-user read-back, and ListActors reads the current person again
	// before the representatives request. Bypassing the read-back leaves only
	// the ListActors read.
	confirmations := 0
	for i := switchedAt + 1; i < representativesAt; i++ {
		rec := requests[i]
		if rec.Method == http.MethodGet && rec.Path == "/api/auth/current-user" {
			confirmations++
		}
	}
	if confirmations < 2 {
		t.Fatal("the recovered session did not confirm the principal switch before reading the actor list")
	}
	status, err := c2.Status(integrationService)
	if err != nil {
		t.Fatalf("Status returned an error with code %q", tara.CodeOf(err))
	}
	if status.State != tara.StateConnected {
		t.Fatalf("the recovered service is in state %q, want connected", status.State)
	}
	if status.Principal == nil || status.Principal.ID != integrationPrincipalID {
		t.Fatal("the recovered service did not report the stored principal")
	}

	release()
	result, subject, err = runWhoami(c2, integrationChildID)
	if err != nil {
		t.Fatalf("the child call after restart returned an error with code %q", tara.CodeOf(err))
	}
	if subject.ID != integrationChildID || subject.Name != integrationChildName || subject.Relation != "CHILD1" {
		t.Fatal("the call after restart did not act for the rediscovered child")
	}
	if got := integrationWhoami(t, result); got["id"] != integrationChildID || got["name"] != integrationChildName {
		t.Fatal("the child call after restart returned a result for the wrong person")
	}
}

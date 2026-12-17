package dashboard

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The tokens page: the list of agent tokens with their grants, the form that
// creates one and the POST that revokes one. The token string itself exists in
// exactly one response and in no test failure message.

const (
	// tokenPrincipal is the id of the identity the health service is connected
	// as in these tests, and tokenChild one it may act as.
	tokenPrincipal = "actor-mari"
	tokenChild     = "actor-jaan"

	// tokenLabel is the label most tests give the one token they create.
	tokenLabel = "laptop"
)

// tokenPattern matches the agent token in a page: "tb_" and 32 random bytes in
// base64url. A failure message never prints what it found.
var tokenPattern = regexp.MustCompile(`tb_[A-Za-z0-9_-]{43}`)

// shownPattern matches the hidden "shown" field of the edit form: the digest
// of the identities the form offered.
var shownPattern = regexp.MustCompile(`name="shown" value="([^"]*)"`)

// newTokensFixture is a dashboard with a logged-in owner over a health service
// that is connected as tokenPrincipal and may also act as tokenChild.
func newTokensFixture(t *testing.T) *servicesFixture {
	t.Helper()
	return openTokensFixture(t, filepath.Join(t.TempDir(), "state"))
}

// openTokensFixture is newTokensFixture over a store in stateDir. A test that
// closes the store, changes the database by hand and opens it again needs to
// know where it lives.
func openTokensFixture(t *testing.T, stateDir string) *servicesFixture {
	t.Helper()
	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name:      "health",
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
	})
	broker.SetActors("health", tokensBrokerActors())
	return openTokensFixtureOver(t, stateDir, broker)
}

// openTokensFixtureOver builds the tokens fixture over the store in stateDir
// and the broker the test made, with the identities of the health principal
// cached the way the store caches them.
func openTokensFixtureOver(t *testing.T, stateDir string, broker *taratest.FakeBroker) *servicesFixture {
	t.Helper()
	s, err := store.Open(stateDir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.SetAdminHash(testAdminHash, testStart.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash: %v", err)
	}
	// The store caches the identities of each principal. A grant is shown with
	// the identities of the principal it was made for, so the cache is what the
	// page reads.
	if err := s.ReplaceActors("health", tokenPrincipal, tokensCachedActors()); err != nil {
		t.Fatalf("ReplaceActors: %v", err)
	}

	fx := &servicesFixture{clock: fakeportal.NewFakeClock(testStart), broker: broker}
	fx.attachDashboard(t, s)
	return fx
}

// hiddenGrantsFixture is a tokens fixture with a health service connected as
// tokenPrincipal and an emta service that is not connected.
func hiddenGrantsFixture(t *testing.T) *servicesFixture {
	t.Helper()
	broker := taratest.NewFakeBroker(
		taratest.FakeService{
			Name:      "health",
			Title:     "Terviseportaal",
			State:     tara.StateConnected,
			Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
		},
		taratest.FakeService{
			Name:  "emta",
			Title: "e-MTA",
			State: tara.StateNotConnected,
		},
	)
	broker.SetActors("health", tokensBrokerActors())
	return openTokensFixtureOver(t, filepath.Join(t.TempDir(), "state"), broker)
}

// tokensCachedActors are the identities the store has cached for tokenPrincipal
// in the health service.
func tokensCachedActors() []store.ActorRow {
	return []store.ActorRow{
		{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF",
			Switchable: "yes", CheckedAt: testStart.Unix()},
		{ID: tokenChild, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1",
			Switchable: "yes", CheckedAt: testStart.Unix()},
	}
}

// tokensBrokerActors are the identities the broker reports for the health
// service while it is connected as tokenPrincipal.
func tokensBrokerActors() []tara.KnownActor {
	return []tara.KnownActor{
		{Actor: tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
			Switchable: tara.SwitchYes},
		{Actor: tara.Actor{ID: tokenChild, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1"},
			Switchable: tara.SwitchYes},
	}
}

// attachDashboard builds a Dashboard over s and logs the owner in. Admin
// sessions live in the Dashboard, so a store opened a second time needs a
// Dashboard of its own.
func (fx *servicesFixture) attachDashboard(t *testing.T, s *store.Store) {
	t.Helper()
	fx.attachDashboardWithServices(t, s, nil)
}

// attachDashboardWithServices is attachDashboard with the service providers
// whose tools the grant forms show.
func (fx *servicesFixture) attachDashboardWithServices(t *testing.T, s *store.Store, providers []service.Provider) {
	t.Helper()
	d, err := New(Options{
		Broker:             fx.broker,
		Store:              s,
		Services:           providers,
		Clock:              fx.clock,
		Hosts:              []string{testHost},
		PasswordIterations: testPasswordIterations,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// These tests are about tokens, not about deriving a password key.
	d.SetPasswordCheck(func(hash, password string) bool { return password == testPassword })
	fx.d = d
	fx.store = s
	fx.cookie = fx.login(t)
}

// getTokens fetches the tokens page and returns its text.
func (fx *servicesFixture) getTokens(t *testing.T) string {
	t.Helper()
	rec := fx.send(t, http.MethodGet, "/tokens", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /tokens: status %d, want 200", rec.Code)
	}
	return body(t, rec)
}

// tokensForm is a creation form carrying the CSRF token of the current tokens
// page, the label and the grants.
func (fx *servicesFixture) tokensForm(t *testing.T, label string, grants ...string) url.Values {
	t.Helper()
	form := url.Values{
		"csrf":  {csrfOfPage(t, fx.getTokens(t))},
		"label": {label},
	}
	for _, g := range grants {
		form.Add("grant", g)
	}
	return form
}

// grantValue is the value of one checkbox of the creation form.
func grantValue(service, principalID, actorID string) string {
	return service + "|" + principalID + "|" + actorID
}

// tokenFromPage returns the one agent token a created page shows.
func tokenFromPage(t *testing.T, page string) string {
	t.Helper()
	at := tokenPattern.FindStringIndex(page)
	if at == nil {
		t.Fatal("the answer does not show an agent token")
	}
	return page[at[0]:at[1]]
}

// createToken posts one creation form and returns the response.
func (fx *servicesFixture) createToken(t *testing.T, label string, grants ...string) *httptest.ResponseRecorder {
	t.Helper()
	return fx.send(t, http.MethodPost, "/tokens", fx.tokensForm(t, label, grants...))
}

// tokenCount reports how many tokens the store holds, revoked ones included.
func tokenCount(t *testing.T, s *store.Store) int {
	t.Helper()
	tokens, err := s.ListTokens()
	if err != nil {
		t.Fatalf("ListTokens returned an error: %v", err)
	}
	return len(tokens)
}

// tokensTable is the part of the page that lists the tokens. The creation form
// below it names the same actors, so an assertion about a grant has to stay
// inside the table.
func tokensTable(t *testing.T, page string) string {
	t.Helper()
	at := strings.Index(page, `<table class="tokens">`)
	end := strings.Index(page, "</table>")
	if at < 0 || end < at {
		t.Fatal("the page has no table of tokens")
	}
	return page[at : end+len("</table>")]
}

// tokenRow returns the one row of the token table with this label.
func tokenRow(t *testing.T, page, label string) string {
	t.Helper()
	for _, row := range strings.Split(tokensTable(t, page), "<tr>")[1:] {
		if strings.Contains(row, ">"+label+"<") {
			return row
		}
	}
	t.Fatalf("the table of tokens has no row for the label %q", label)
	return ""
}

// swappingBroker changes a service's principal when its identities are read.
// That is how a session replaced in the middle of a request looks to the page.
type swappingBroker struct {
	*taratest.FakeBroker
	after tara.Status
	swaps int // how many more identity reads swap the status
}

func (b *swappingBroker) Actors(service string) ([]tara.KnownActor, error) {
	actors, err := b.FakeBroker.Actors(service)
	if b.swaps > 0 {
		b.swaps--
		b.FakeBroker.SetStatus(b.after)
	}
	return actors, err
}

// otherPrincipal is the status the swapping tests put in place: the same
// service, connected as somebody else.
func otherPrincipal() tara.Status {
	return tara.Status{
		Service: "health", Title: "Terviseportaal", State: tara.StateConnected,
		Principal: &tara.Actor{ID: "actor-kadri", Name: "Kadri Tamm", Kind: "person", Relation: "SELF"},
	}
}

// swappingTokensFixture is a tokens fixture whose broker swaps the principal of
// the health service when asked to.
func swappingTokensFixture(t *testing.T) (*servicesFixture, *swappingBroker) {
	t.Helper()
	fake := taratest.NewFakeBroker(taratest.FakeService{
		Name:      "health",
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
	})
	fake.SetActors("health", tokensBrokerActors())
	broker := &swappingBroker{FakeBroker: fake, after: otherPrincipal()}
	return newServicesFixtureOver(t, broker, fake), broker
}

func TestCreateTokenShowsItOnce(t *testing.T) {
	fx := newTokensFixture(t)

	rec := fx.createToken(t, tokenLabel, grantValue("health", tokenPrincipal, tokenChild))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /tokens: status %d, want 200", rec.Code)
	}
	page := body(t, rec)

	token := tokenFromPage(t, page)
	if len(token) != 46 {
		t.Errorf("the shown token has %d characters, want 46: tb_ and 32 bytes in base64url", len(token))
	}
	if !strings.Contains(page, "Copy it now. It is not stored and cannot be shown again.") {
		t.Error("the created page does not tell the owner to copy the token now")
	}
	if !strings.Contains(page, tokenLabel) {
		t.Errorf("the created page does not name the label %q", tokenLabel)
	}

	// The token string is shown once and never again: the list page has the
	// label and the grants, but not the token.
	list := fx.getTokens(t)
	if strings.Contains(list, token) {
		t.Error("the tokens page shows the token string; it must never be shown again")
	}

	// The grant of the row, and only the row: the creation form below the
	// table names the same actors and must not be able to satisfy this.
	row := tokenRow(t, list, tokenLabel)
	if !hasGrant(row, "Jaan Tamm", "child", "health", "any") {
		t.Error("the token's row does not show its grant as service, actor name and relation")
	}
	if !strings.Contains(row, testStart.Local().Format(timeLayout)) {
		t.Error("the token's row does not show when it was created")
	}
}

func TestCreatedTokenIsFindable(t *testing.T) {
	fx := newTokensFixture(t)

	rec := fx.createToken(t, tokenLabel, grantValue("health", tokenPrincipal, tokenPrincipal))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /tokens: status %d, want 200", rec.Code)
	}
	token := tokenFromPage(t, body(t, rec))

	got, err := fx.store.FindToken(tara.HashAgentToken(token))
	if err != nil {
		t.Fatalf("FindToken with the hash of the created token: %v", err)
	}
	if got.Label != tokenLabel {
		t.Errorf("the stored token's label is %q, want %q", got.Label, tokenLabel)
	}
	if want := testStart.Unix(); got.CreatedAt != want {
		t.Errorf("the stored token's created_at is %d, want the clock's time %d", got.CreatedAt, want)
	}
	if got.RevokedAt != 0 {
		t.Error("the newly created token is already revoked")
	}

	grants, err := fx.store.GrantsOf(got.ID)
	if err != nil {
		t.Fatalf("GrantsOf returned an error: %v", err)
	}
	if len(grants) != 1 {
		t.Fatalf("the token has %d grants, want 1", len(grants))
	}
	want := store.Grant{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal}
	g := grants[0]
	if g.Service != want.Service || g.PrincipalID != want.PrincipalID ||
		g.ActorID != want.ActorID || g.Write != want.Write ||
		(g.Tools == nil) != (want.Tools == nil) || len(g.Tools) != len(want.Tools) {
		t.Error("the token's grant is not the one that was checked")
	}
}

func TestCreateWritesAuditInSameTransaction(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	fx := openTokensFixture(t, stateDir)

	if rec := fx.createToken(t, tokenLabel, grantValue("health", tokenPrincipal, tokenChild)); rec.Code != http.StatusOK {
		t.Fatalf("POST /tokens: status %d, want 200", rec.Code)
	}

	// The login row of the fixture and the creation row, newest first.
	rows := auditRows(t, fx.store)
	if len(rows) != 2 {
		t.Fatalf("the audit holds %d rows after one creation, want 2", len(rows))
	}
	got := rows[0]
	if got.Kind != "admin" {
		t.Errorf("the creation audit row's kind is not %q", "admin")
	}
	if got.Agent != "admin" {
		t.Errorf("the creation audit row's agent is not %q", "admin")
	}
	if got.Tool != "token-create" {
		t.Errorf("the creation audit row's tool is not %q", "token-create")
	}
	if got.RequestedActor != tokenLabel {
		t.Errorf("the creation audit row does not carry the label as the requested actor")
	}
	if got.Outcome != "ok" {
		t.Errorf("the creation audit row's outcome is not %q", "ok")
	}
	if got.Service != "" {
		t.Error("the creation audit row names a service; a token may grant several")
	}
	if want := testStart.Unix(); got.At != want {
		t.Errorf("the creation audit row's at is %d, want the clock's time %d", got.At, want)
	}

	// A refused submission writes neither the token nor the row.
	rec := fx.send(t, http.MethodPost, "/tokens",
		fx.tokensForm(t, "second", grantValue("health", tokenPrincipal, "actor-ghost")))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens with an unknown identity: status %d, want 400", rec.Code)
	}
	if n := tokenCount(t, fx.store); n != 1 {
		t.Errorf("the store holds %d tokens after a refused creation, want 1", n)
	}
	if rows := auditRows(t, fx.store); len(rows) != 2 {
		t.Errorf("the audit holds %d rows after a refused creation, want 2", len(rows))
	}

	// The token insert and the audit insert are one transaction. Refuse the
	// audit insert in the database itself: if the two were separate writes, the
	// token would be left behind and the audit would not know about it.
	if err := fx.store.Close(); err != nil {
		t.Fatalf("closing the store before the trigger: %v", err)
	}
	rejectTokenCreateAudit(t, filepath.Join(stateDir, "broker.db"))
	reopened, err := store.Open(stateDir)
	if err != nil {
		t.Fatalf("opening the store with the trigger: %v", err)
	}
	t.Cleanup(func() { reopened.Close() })
	fx.attachDashboard(t, reopened)

	tokensBefore := tokenCount(t, fx.store)
	rowsBefore := len(auditRows(t, fx.store))

	rec = fx.send(t, http.MethodPost, "/tokens",
		fx.tokensForm(t, "third", grantValue("health", tokenPrincipal, tokenChild)))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("POST /tokens while the audit refuses the row: status %d, want 500", rec.Code)
	}
	if page := body(t, rec); !strings.Contains(page, tokenNotCreatedText) {
		t.Errorf("the failed creation does not say %q", tokenNotCreatedText)
	}
	if n := tokenCount(t, fx.store); n != tokensBefore {
		t.Errorf("the store holds %d tokens after a creation whose audit row was refused, want %d: the token outlived its transaction",
			n, tokensBefore)
	}
	if rows := auditRows(t, fx.store); len(rows) != rowsBefore {
		t.Errorf("the audit holds %d rows after a refused creation, want %d", len(rows), rowsBefore)
	}
}

// rejectTokenCreateAudit puts a trigger in the database that refuses the audit
// row of a token creation.
func rejectTokenCreateAudit(t *testing.T, dbPath string) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("opening the database by hand: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER reject_token_create_audit
		BEFORE INSERT ON audit
		WHEN NEW.tool = 'token-create'
		BEGIN
			SELECT RAISE(ABORT, 'the audit refuses token creations');
		END`); err != nil {
		t.Fatalf("creating the audit trigger: %v", err)
	}
}

func TestCreateNeedsGrant(t *testing.T) {
	fx := newTokensFixture(t)

	rec := fx.createToken(t, tokenLabel)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens without a grant: status %d, want 400", rec.Code)
	}
	if page := body(t, rec); !strings.Contains(page, grantRequiredText) {
		t.Errorf("the answer of a creation without a grant does not say %q", grantRequiredText)
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after a creation without a grant, want 0", n)
	}

	// A grant of the empty string is no grant either.
	rec = fx.send(t, http.MethodPost, "/tokens", fx.tokensForm(t, tokenLabel, ""))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens with an empty grant: status %d, want 400", rec.Code)
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after an empty grant, want 0", n)
	}
}

func TestCreateRejectsUnknownActor(t *testing.T) {
	fx := newTokensFixture(t)

	rec := fx.createToken(t, tokenLabel, grantValue("health", tokenPrincipal, "actor-ghost"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens with an identity the service does not list: status %d, want 400", rec.Code)
	}
	if page := body(t, rec); !strings.Contains(page, unknownIdentityText) {
		t.Errorf("the answer of an unknown identity does not say %q", unknownIdentityText)
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after an unknown identity, want 0", n)
	}

	// A grant that does not name three parts is refused as a whole, not read
	// as the parts that happen to be there.
	for _, value := range []string{
		"health|" + tokenPrincipal,
		grantValue("health", tokenPrincipal, tokenPrincipal) + "|extra",
		"||",
	} {
		rec := fx.createToken(t, tokenLabel, value)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST /tokens with the malformed grant of %d parts: status %d, want 400", strings.Count(value, "|")+1, rec.Code)
		}
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after malformed grants, want 0", n)
	}
}

func TestCreateRejectsStalePrincipal(t *testing.T) {
	fx := newTokensFixture(t)

	// The form was rendered while the service was connected as somebody else.
	rec := fx.createToken(t, tokenLabel, grantValue("health", "actor-other", tokenPrincipal))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens for a stale principal: status %d, want 400", rec.Code)
	}
	if page := body(t, rec); !strings.Contains(page, stalePrincipalText) {
		t.Errorf("the answer of a stale principal does not say %q", stalePrincipalText)
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after a stale principal, want 0", n)
	}

	// The whole submission is refused, not the one stale grant: a token with
	// half of what was asked for would act differently from the form.
	rec = fx.createToken(t, tokenLabel,
		grantValue("health", tokenPrincipal, tokenChild),
		grantValue("health", "actor-other", tokenPrincipal))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens mixing a live and a stale grant: status %d, want 400", rec.Code)
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after a mixed submission, want 0", n)
	}

	// A service the session no longer has a principal for is stale too.
	fx.broker.SetStatus(tara.Status{Service: "health", Title: "Terviseportaal", State: tara.StateNotConnected, Reason: "expired"})
	rec = fx.createToken(t, tokenLabel, grantValue("health", tokenPrincipal, tokenPrincipal))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens for a service without a principal: status %d, want 400", rec.Code)
	}
	if page := body(t, rec); !strings.Contains(page, stalePrincipalText) {
		t.Errorf("the answer of a service without a principal does not say %q", stalePrincipalText)
	}
}

// TestParseGrantsReadsIdentitiesOncePerService: a submission ticking several
// identities of one service reads that service's status and identities once,
// not once per identity.
func TestParseGrantsReadsIdentitiesOncePerService(t *testing.T) {
	broker := taratest.NewFakeBroker(
		taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
		},
		taratest.FakeService{
			Name: "emta", Title: "e-MTA", State: tara.StateConnected,
			Principal: &tara.Actor{ID: "actor-emta", Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
		},
	)
	broker.SetActors("health", tokensBrokerActors())
	broker.SetActors("emta", []tara.KnownActor{
		{Actor: tara.Actor{ID: "actor-emta", Name: "Mari Tamm", Kind: "person", Relation: "SELF"}, Switchable: tara.SwitchYes},
		{Actor: tara.Actor{ID: "actor-emta-child", Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1"}, Switchable: tara.SwitchYes},
	})
	fx := openTokensFixtureOver(t, filepath.Join(t.TempDir(), "state"), broker)
	broker.ResetCalls()

	values := []string{
		grantValue("health", tokenPrincipal, tokenPrincipal),
		grantValue("health", tokenPrincipal, tokenChild),
		grantValue("emta", "actor-emta", "actor-emta"),
		grantValue("emta", "actor-emta", "actor-emta-child"),
	}
	grants, problems := fx.d.parseGrants(values, nil, nil, nil, nil)
	if len(problems) != 0 {
		t.Fatalf("parseGrants on two valid identities of each service reported %d problems, want 0", len(problems))
	}
	if len(grants) != len(values) {
		t.Fatalf("parseGrants returned %d grants, want %d", len(grants), len(values))
	}
	for i, g := range grants {
		parts := strings.Split(values[i], grantSeparator)
		if g.Service != parts[0] || g.PrincipalID != parts[1] || g.ActorID != parts[2] {
			t.Errorf("grant %d does not name the service, principal and actor of its value", i)
		}
	}

	actors, statuses := map[string]int{}, map[string]int{}
	for _, c := range broker.Calls() {
		switch c.Method {
		case "Actors":
			actors[c.Service]++
		case "Status":
			statuses[c.Service]++
		}
	}
	for _, service := range []string{"health", "emta"} {
		if actors[service] != 1 {
			t.Errorf("parseGrants read the identities of %s %d times for two grants, want once", service, actors[service])
		}
		if statuses[service] != 2 {
			t.Errorf("parseGrants read the status of %s %d times for two grants, want twice (before and after the identities)", service, statuses[service])
		}
	}
}

// finalStatusFailBroker makes the second Status call of a service fail: the
// status read after the identity list.
type finalStatusFailBroker struct {
	*taratest.FakeBroker
	err  error
	seen int
}

func (b *finalStatusFailBroker) Status(service string) (tara.Status, error) {
	b.seen++
	if b.seen == 2 {
		return tara.Status{}, b.err
	}
	return b.FakeBroker.Status(service)
}

// assertServiceReads fails unless the broker recorded exactly the wanted number
// of identity and status reads of service.
func assertServiceReads(t *testing.T, broker *taratest.FakeBroker, service string, actors, statuses int) {
	t.Helper()
	gotActors, gotStatuses := 0, 0
	for _, c := range broker.Calls() {
		if c.Service != service {
			continue
		}
		switch c.Method {
		case "Actors":
			gotActors++
		case "Status":
			gotStatuses++
		}
	}
	if gotActors != actors {
		t.Errorf("the broker recorded %d identity reads of %s, want %d", gotActors, service, actors)
	}
	if gotStatuses != statuses {
		t.Errorf("the broker recorded %d status reads of %s, want %d", gotStatuses, service, statuses)
	}
}

// TestParseGrantsMixedPrincipalsReadServiceOnce: a submission that names two
// principals for one service is read once, against the broker's confirmed
// principal and identities; whichever order the values come in, the live one
// becomes a grant and the other is refused as stale.
func TestParseGrantsMixedPrincipalsReadServiceOnce(t *testing.T) {
	t.Run("live then stale", func(t *testing.T) {
		fx := newTokensFixture(t)
		fx.broker.ResetCalls()

		grants, problems := fx.d.parseGrants([]string{
			grantValue("health", tokenPrincipal, tokenPrincipal),
			grantValue("health", "actor-other", tokenChild),
		}, nil, nil, nil, nil)
		if len(problems) != 1 || problems[0] != stalePrincipalText {
			t.Fatalf("parseGrants with a stale principal reported %d problems, want the one stale-principal sentence", len(problems))
		}
		if len(grants) != 1 || grants[0].PrincipalID != tokenPrincipal || grants[0].ActorID != tokenPrincipal {
			t.Errorf("parseGrants returned %d grants, want the one live grant", len(grants))
		}
		assertServiceReads(t, fx.broker, "health", 1, 2)
	})

	t.Run("stale then live", func(t *testing.T) {
		fx := newTokensFixture(t)
		fx.broker.ResetCalls()

		grants, problems := fx.d.parseGrants([]string{
			grantValue("health", "actor-other", tokenChild),
			grantValue("health", tokenPrincipal, tokenChild),
		}, nil, nil, nil, nil)
		if len(problems) != 1 || problems[0] != stalePrincipalText {
			t.Fatalf("parseGrants with a stale principal first reported %d problems, want the one stale-principal sentence", len(problems))
		}
		if len(grants) != 1 || grants[0].PrincipalID != tokenPrincipal || grants[0].ActorID != tokenChild {
			t.Errorf("parseGrants returned %d grants, want the one live grant", len(grants))
		}
		assertServiceReads(t, fx.broker, "health", 1, 2)
	})
}

// TestParseGrantsRejectsDisconnectedServiceWithoutReadingIdentities: a service
// that is not connected keeps its principal and cached identities, but a grant
// for it is stale before any identity read, so a failing identity read cannot
// replace the stale-principal sentence.
func TestParseGrantsRejectsDisconnectedServiceWithoutReadingIdentities(t *testing.T) {
	fake := taratest.NewFakeBroker(taratest.FakeService{
		Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
		Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
	})
	fake.SetActors("health", tokensBrokerActors())
	fx := openTokensFixtureOver(t, filepath.Join(t.TempDir(), "state"), fake)

	fake.SetStatus(tara.Status{
		Service: "health", Title: "Terviseportaal", State: tara.StateNotConnected, Reason: "expired",
		Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
	})
	fake.ResetCalls()
	fake.FailNext("Actors", tara.Errf(tara.CodeStorage, "the disk made a noise"))

	grants, problems := fx.d.parseGrants([]string{
		grantValue("health", tokenPrincipal, tokenChild),
	}, nil, nil, nil, nil)
	if len(problems) != 1 || problems[0] != stalePrincipalText {
		t.Fatalf("parseGrants for a disconnected service reported %d problems, want the one stale-principal sentence", len(problems))
	}
	if len(grants) != 0 {
		t.Errorf("parseGrants returned %d grants for a disconnected service, want 0", len(grants))
	}
	assertServiceReads(t, fx.broker, "health", 0, 1)
}

// TestParseGrantsFailureStageMessage: only an unknown service (the first
// status read answering bad_request) is reported as an unknown service. A
// failed identity read or final status read is unreadable, whatever its code.
func TestParseGrantsFailureStageMessage(t *testing.T) {
	t.Run("unknown service", func(t *testing.T) {
		fx := newTokensFixture(t)
		fx.broker.ResetCalls()
		_, problems := fx.d.parseGrants([]string{grantValue("nosuch", tokenPrincipal, tokenChild)}, nil, nil, nil, nil)
		if len(problems) != 1 || problems[0] != unknownServiceText {
			t.Errorf("parseGrants for an unknown service reported %d problems, want the unknown-service sentence", len(problems))
		}
	})

	t.Run("identity read fails", func(t *testing.T) {
		fx := newTokensFixture(t)
		fx.broker.FailNext("Actors", tara.Errf(tara.CodeBadRequest, "the portal said no"))
		_, problems := fx.d.parseGrants([]string{grantValue("health", tokenPrincipal, tokenChild)}, nil, nil, nil, nil)
		if len(problems) != 1 || problems[0] != unreadableServiceText {
			t.Errorf("parseGrants after a failed identity read with bad_request reported %d problems, want the unreadable-service sentence", len(problems))
		}
	})

	t.Run("final status fails", func(t *testing.T) {
		fake := taratest.NewFakeBroker(taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
			Actors:    tokensBrokerActors(),
		})
		broker := &finalStatusFailBroker{FakeBroker: fake, err: tara.Errf(tara.CodeBadRequest, "the portal said no")}
		fx := newServicesFixtureOver(t, broker, fake)
		broker.seen = 0
		_, problems := fx.d.parseGrants([]string{grantValue("health", tokenPrincipal, tokenChild)}, nil, nil, nil, nil)
		if len(problems) != 1 || problems[0] != unreadableServiceText {
			t.Errorf("parseGrants after a failed final status read with bad_request reported %d problems, want the unreadable-service sentence", len(problems))
		}
	})
}

// TestIdentityReadFailureLogging: each caller logs a failed broker read with
// its own message, and currentActors stays silent when a status read fails.
func TestIdentityReadFailureLogging(t *testing.T) {
	t.Run("currentActors ignores status failures in the log", func(t *testing.T) {
		fx := newAPIFixture(t, apiTestMCPURL, apiHealthService())
		fx.broker.FailNext("Status", tara.Errf(tara.CodeStorage, "the disk made a noise"))
		fx.logs.Reset()
		if known := fx.d.currentActors("health", tokenPrincipal); known != nil {
			t.Errorf("currentActors after a failed status read returned %d identities, want none", len(known))
		}
		if logs := fx.logs.String(); logs != "" {
			t.Error("currentActors logged a failed status read; the read is skipped silently")
		}
	})

	t.Run("currentActors logs identity failures", func(t *testing.T) {
		fx := newAPIFixture(t, apiTestMCPURL, apiHealthService())
		fx.broker.FailNext("Actors", tara.Errf(tara.CodeUpstream, "the portal said no"))
		fx.logs.Reset()
		_ = fx.d.currentActors("health", tokenPrincipal)
		if logs := fx.logs.String(); !strings.Contains(logs, "cannot read the identities of a service") {
			t.Error("currentActors did not log a failed identity read with its own message")
		}
	})

	t.Run("parseGrants logs the stage that failed", func(t *testing.T) {
		fx := newAPIFixture(t, apiTestMCPURL, apiHealthService())
		fx.broker.FailNext("Actors", tara.Errf(tara.CodeUpstream, "the portal said no"))
		fx.logs.Reset()
		_, _ = fx.d.parseGrants([]string{grantValue("health", tokenPrincipal, tokenChild)}, nil, nil, nil, nil)
		logs := fx.logs.String()
		if !strings.Contains(logs, "cannot read the identities of a service") || strings.Contains(logs, "cannot read a service") {
			t.Error("parseGrants did not log a failed identity read with its own message")
		}

		fx.broker.FailNext("Status", tara.Errf(tara.CodeUpstream, "the portal said no"))
		fx.logs.Reset()
		_, _ = fx.d.parseGrants([]string{grantValue("health", tokenPrincipal, tokenChild)}, nil, nil, nil, nil)
		if logs := fx.logs.String(); !strings.Contains(logs, "cannot read a service") {
			t.Error("parseGrants did not log a failed status read with its own message")
		}
	})
}

// TestPostTokensStalePrincipalWinsOverFailedReads: a grant of a principal other
// than the one the service is connected as is refused as stale even when the
// identity read or the final status read fails; the failure does not turn it
// into an unreadable-service error.
func TestPostTokensStalePrincipalWinsOverFailedReads(t *testing.T) {
	t.Run("identity read fails", func(t *testing.T) {
		fx := newTokensFixture(t)
		form := fx.tokensForm(t, tokenLabel, grantValue("health", "actor-other", tokenChild))
		fx.broker.FailNext("Actors", tara.Errf(tara.CodeStorage, "the disk made a noise"))

		rec := fx.send(t, http.MethodPost, "/tokens", form)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST /tokens with a stale principal while the identity read fails: status %d, want 400", rec.Code)
		}
		page := body(t, rec)
		if !strings.Contains(page, stalePrincipalText) {
			t.Errorf("the answer does not say %q", stalePrincipalText)
		}
		if strings.Contains(page, unreadableServiceText) {
			t.Errorf("the answer says %q for a stale principal, want the stale-principal sentence", unreadableServiceText)
		}
		if n := tokenCount(t, fx.store); n != 0 {
			t.Errorf("the store holds %d tokens after a refused stale principal, want 0", n)
		}
	})

	t.Run("final status read fails", func(t *testing.T) {
		fake := taratest.NewFakeBroker(taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
			Actors:    tokensBrokerActors(),
		})
		broker := &finalStatusFailBroker{FakeBroker: fake, err: tara.Errf(tara.CodeStorage, "the disk made a noise")}
		fx := newServicesFixtureOver(t, broker, fake)
		form := fx.tokensForm(t, tokenLabel, grantValue("health", "actor-other", tokenChild))
		broker.seen = 0

		rec := fx.send(t, http.MethodPost, "/tokens", form)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST /tokens with a stale principal while the final status read fails: status %d, want 400", rec.Code)
		}
		page := body(t, rec)
		if !strings.Contains(page, stalePrincipalText) {
			t.Errorf("the answer does not say %q", stalePrincipalText)
		}
		if strings.Contains(page, unreadableServiceText) {
			t.Errorf("the answer says %q for a stale principal, want the stale-principal sentence", unreadableServiceText)
		}
		if n := tokenCount(t, fx.store); n != 0 {
			t.Errorf("the store holds %d tokens after a refused stale principal, want 0", n)
		}
	})
}

// TestCreateRejectsPrincipalChangeDuringValidation: the status and the
// identity list are two reads, and the session can be replaced between them. A
// grant must not be accepted from the identities of one principal under the id
// of another.
func TestCreateRejectsPrincipalChangeDuringValidation(t *testing.T) {
	fx, broker := swappingTokensFixture(t)

	// The form and its CSRF token are read before the session moves.
	form := fx.tokensForm(t, tokenLabel, grantValue("health", tokenPrincipal, tokenChild))
	broker.swaps = 1

	rec := fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens while the principal changed: status %d, want 400", rec.Code)
	}
	if page := body(t, rec); !strings.Contains(page, stalePrincipalText) {
		t.Errorf("the answer after a principal change does not say %q", stalePrincipalText)
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after a principal change, want 0", n)
	}
}

// TestTokensPageDropsCheckboxesOfAnotherPrincipal: the creation form names the
// principal a grant is for, so it may not mix the status of one principal with
// the identities of the next.
func TestTokensPageDropsCheckboxesOfAnotherPrincipal(t *testing.T) {
	fx, broker := swappingTokensFixture(t)

	broker.swaps = 1
	page := fx.getTokens(t)

	if strings.Contains(page, `value="health|`) {
		t.Error("the creation form offers grants combining two principals' identities")
	}
	if !strings.Contains(page, stalePrincipalText) {
		t.Errorf("the creation form does not ask the owner to reload after the principal changed")
	}

	// The next page, built from one principal only, offers the form again.
	page = fx.getTokens(t)
	if !strings.Contains(page, `value="`+grantValue("health", "actor-kadri", tokenPrincipal)+`"`) {
		t.Error("the creation form of the settled session offers no grant")
	}
}

// TestGrantDisplayUsesTheGrantPrincipal: a grant belongs to the principal it
// was made for. The identities of whoever is connected now may give the same
// actor id another name and another relation.
func TestGrantDisplayUsesTheGrantPrincipal(t *testing.T) {
	fx := newTokensFixture(t)

	// The old principal cached the identity as a child.
	if err := fx.store.ReplaceActors("health", tokenPrincipal, []store.ActorRow{
		{ID: tokenChild, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1",
			Switchable: "yes", CheckedAt: testStart.Unix()},
	}); err != nil {
		t.Fatalf("ReplaceActors for the old principal: %v", err)
	}
	_, hash, err := tara.NewAgentToken()
	if err != nil {
		t.Fatalf("NewAgentToken: %v", err)
	}
	if _, err := fx.store.CreateToken("old", hash, []store.Grant{
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild},
	}, testStart.Unix(), nil); err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	// The session now resolves to somebody else, who lists the same id as a
	// parent: that is not who the grant was made for.
	fx.broker.SetStatus(otherPrincipal())
	fx.broker.SetActors("health", []tara.KnownActor{
		{Actor: tara.Actor{ID: tokenChild, Name: "Jaan Tamm", Kind: "person", Relation: "PARENT"},
			Switchable: tara.SwitchYes},
	})

	row := tokenRow(t, fx.getTokens(t), "old")
	if !hasGrant(row, "Jaan Tamm", "child", "health", "any") {
		t.Error("the grant is not shown with the identity of the principal it was made for")
	}
	if strings.Contains(row, "PARENT") {
		t.Error("the grant is shown with the relation of the principal connected now")
	}
}

// TestGrantDisplayFallsBackToTheBrokerOnACacheMiss: a service plugin without
// IdentityService never fills the store's cache, so the grant of the principal
// that is connected now is still shown with the name and relation the broker
// knows.
func TestGrantDisplayFallsBackToTheBrokerOnACacheMiss(t *testing.T) {
	// This fixture writes no cache entry: the store's actor list is empty.
	fx := newServicesFixture(t, taratest.FakeService{
		Name:      "health",
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
	})
	fx.broker.SetActors("health", tokensBrokerActors())

	_, hash, err := tara.NewAgentToken()
	if err != nil {
		t.Fatalf("NewAgentToken: %v", err)
	}
	if _, err := fx.store.CreateToken("fresh", hash, []store.Grant{
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild},
	}, testStart.Unix(), nil); err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	row := tokenRow(t, fx.getTokens(t), "fresh")
	if !hasGrant(row, "Jaan Tamm", "child", "health", "any") {
		t.Error("the grant of a service with an empty identity cache is not shown with the identity the broker knows")
	}
}

// TestGrantDisplayKeepsTheIdentityOfTheGrantPrincipal: the broker's list is a
// fallback for the principal the grant names only. A grant of another principal
// is shown as the actor id it was made for, never with the names of the
// principal that is connected now.
func TestGrantDisplayKeepsTheIdentityOfTheGrantPrincipal(t *testing.T) {
	fx := newServicesFixture(t, taratest.FakeService{
		Name:      "health",
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
	})
	fx.broker.SetActors("health", tokensBrokerActors())

	_, hash, err := tara.NewAgentToken()
	if err != nil {
		t.Fatalf("NewAgentToken: %v", err)
	}
	if _, err := fx.store.CreateToken("other", hash, []store.Grant{
		{Service: "health", PrincipalID: "actor-kadri", ActorID: tokenChild},
	}, testStart.Unix(), nil); err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	row := tokenRow(t, fx.getTokens(t), "other")
	if strings.Contains(row, "Jaan Tamm") {
		t.Error("the grant of another principal is shown with the identities of the principal connected now")
	}
	if !hasGrant(row, tokenChild, "", "health", "any") {
		t.Error("the grant of another principal is not shown as the actor id it was made for")
	}
}

func TestLabelValidation(t *testing.T) {
	cases := []struct {
		label string
		ok    bool
	}{
		{"laptop", true},
		{"my token-1_2", true},
		{strings.Repeat("a", 64), true},
		{"", false},
		{strings.Repeat("a", 65), false},
		{"bad;label", false},
		{"sla/sh", false},
		{"tab\there", false},
		{"new\nline", false},
	}

	for _, tc := range cases {
		t.Run(strconv.Quote(tc.label), func(t *testing.T) {
			fx := newTokensFixture(t)

			rec := fx.createToken(t, tc.label, grantValue("health", tokenPrincipal, tokenPrincipal))
			if tc.ok {
				if rec.Code != http.StatusOK {
					t.Fatalf("POST /tokens with the label of %d characters: status %d, want 200",
						len(tc.label), rec.Code)
				}
				if n := tokenCount(t, fx.store); n != 1 {
					t.Errorf("the store holds %d tokens after an accepted label, want 1", n)
				}
				return
			}
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("POST /tokens with a label of %d characters: status %d, want 400",
					len(tc.label), rec.Code)
			}
			if page := body(t, rec); !strings.Contains(page, labelText) {
				t.Errorf("the answer of an invalid label does not say %q", labelText)
			}
			if n := tokenCount(t, fx.store); n != 0 {
				t.Errorf("the store holds %d tokens after a rejected label, want 0", n)
			}
		})
	}
}

func TestRevoke(t *testing.T) {
	fx := newTokensFixture(t)

	rec := fx.createToken(t, tokenLabel, grantValue("health", tokenPrincipal, tokenChild))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /tokens: status %d, want 200", rec.Code)
	}
	token := tokenFromPage(t, body(t, rec))
	created, err := fx.store.FindToken(tara.HashAgentToken(token))
	if err != nil {
		t.Fatalf("FindToken with the hash of the created token: %v", err)
	}

	// The revocation is a POST of the list page, with its CSRF token.
	form := url.Values{"csrf": {csrfOfPage(t, fx.getTokens(t))}}
	rec = fx.send(t, http.MethodPost, "/tokens/"+strconv.FormatInt(created.ID, 10)+"/revoke", form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/{id}/revoke: status %d, want 303", rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/tokens" {
		t.Errorf("POST /tokens/{id}/revoke: Location %q, want /tokens", loc)
	}

	// The token is dead: the hash no longer finds a valid token.
	if _, err := fx.store.FindToken(tara.HashAgentToken(token)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("FindToken after a revocation did not return store.ErrNotFound: %v", err)
	}

	// The audit row is the revocation, with the label as the requested actor.
	rows := auditRows(t, fx.store)
	if len(rows) != 3 {
		t.Fatalf("the audit holds %d rows after a revocation, want 3", len(rows))
	}
	got := rows[0]
	if got.Kind != "admin" {
		t.Errorf("the revocation audit row's kind is not %q", "admin")
	}
	if got.Agent != "admin" {
		t.Errorf("the revocation audit row's agent is not %q", "admin")
	}
	if got.Tool != "token-revoke" {
		t.Errorf("the revocation audit row's tool is not %q", "token-revoke")
	}
	if got.RequestedActor != tokenLabel {
		t.Errorf("the revocation audit row does not carry the label as the requested actor")
	}
	if got.Outcome != "ok" {
		t.Errorf("the revocation audit row's outcome is not %q", "ok")
	}
	if want := testStart.Unix(); got.At != want {
		t.Errorf("the revocation audit row's at is %d, want the clock's time %d", got.At, want)
	}

	// The page says so, and offers no second Revoke for a dead token.
	page := fx.getTokens(t)
	row := tokenRow(t, page, tokenLabel)
	if !strings.Contains(row, "Revoked at") {
		t.Error("the token's row does not say when the token was revoked")
	}
	if strings.Contains(row, `action="/tokens/`+strconv.FormatInt(created.ID, 10)+`/revoke"`) {
		t.Error("the token's row still offers to revoke a revoked token")
	}

	// An id that names no token is no page.
	rec = fx.send(t, http.MethodPost, "/tokens/9999/revoke", form)
	if rec.Code != http.StatusNotFound {
		t.Errorf("POST /tokens/9999/revoke: status %d, want 404", rec.Code)
	}
}

// TestRevokeAlreadyRevokedToken: a token that is revoked already can be revoked
// again without an error, and the route still writes its audit row. Its edit
// page stays a 404.
func TestRevokeAlreadyRevokedToken(t *testing.T) {
	fx := newTokensFixture(t)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild,
	})
	path := "/tokens/" + strconv.FormatInt(tok.ID, 10) + "/revoke"
	form := url.Values{"csrf": {csrfOfPage(t, fx.getTokens(t))}}
	if rec := fx.send(t, http.MethodPost, path, form); rec.Code != http.StatusSeeOther {
		t.Fatalf("first revoke: status %d, want 303", rec.Code)
	}
	if rec := fx.getEdit(t, tok.ID); rec.Code != http.StatusNotFound {
		t.Errorf("GET /tokens/%d/edit for a revoked token: status %d, want 404", tok.ID, rec.Code)
	}

	rowsBefore := len(auditRows(t, fx.store))
	rec := fx.send(t, http.MethodPost, path, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("second revoke of a revoked token: status %d, want 303", rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/tokens" {
		t.Errorf("second revoke: Location %q, want /tokens", loc)
	}
	rows := auditRows(t, fx.store)
	if len(rows) != rowsBefore+1 {
		t.Fatalf("the audit holds %d rows after the second revoke, want %d", len(rows), rowsBefore+1)
	}
	got := rows[0]
	if got.Tool != "token-revoke" {
		t.Errorf("second revoke audit row's tool is %q, want %q", got.Tool, "token-revoke")
	}
	if got.RequestedActor != tokenLabel {
		t.Errorf("second revoke audit row does not carry the label as the requested actor")
	}
	if got.Outcome != "ok" {
		t.Errorf("second revoke audit row's outcome is %q, want %q", got.Outcome, "ok")
	}
}

func TestTokenNotInAudit(t *testing.T) {
	fx := newTokensFixture(t)

	rec := fx.createToken(t, tokenLabel, grantValue("health", tokenPrincipal, tokenChild))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /tokens: status %d, want 200", rec.Code)
	}
	token := tokenFromPage(t, body(t, rec))

	// Every string column of every row is checked: a token that lands in the
	// audit is there for good.
	for _, row := range auditRows(t, fx.store) {
		for _, column := range []struct{ name, value string }{
			{"kind", row.Kind},
			{"agent", row.Agent},
			{"service", row.Service},
			{"tool", row.Tool},
			{"requested actor", row.RequestedActor},
			{"verified actor", row.VerifiedActor},
			{"outcome", row.Outcome},
		} {
			if strings.Contains(column.value, token) {
				t.Errorf("the audit's %s column contains the token string", column.name)
			}
		}
	}
}

// TestTokensPageForm: the creation form offers one checkbox per identity of
// every service that has a principal, and says so where a service does not.
func TestTokensPageForm(t *testing.T) {
	fx := newServicesFixture(t,
		taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Relation: "SELF"},
		},
		taratest.FakeService{
			Name: "emta", Title: "e-MTA", State: tara.StateNotConnected,
		},
	)
	fx.broker.SetStatus(tara.Status{Service: "emta", Title: "e-MTA", State: tara.StateNotConnected, Reason: "never"})
	fx.broker.SetActors("health", []tara.KnownActor{
		{Actor: tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Relation: "SELF"}, Switchable: tara.SwitchYes},
		{Actor: tara.Actor{ID: tokenChild, Name: "Jaan Tamm", Relation: "CHILD1"}, Switchable: tara.SwitchYes},
	})

	page := fx.getTokens(t)
	for _, want := range []string{
		`name="label"`,
		`name="grant" value="` + grantValue("health", tokenPrincipal, tokenPrincipal) + `"`,
		`name="grant" value="` + grantValue("health", tokenPrincipal, tokenChild) + `"`,
		`<span class="who">Mari Tamm</span><span class="rel">you</span>`,
		`<span class="who">Jaan Tamm</span><span class="rel">child</span>`,
		"e-MTA",
		"Connect this service first",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the creation form does not contain %q", want)
		}
	}
	if strings.Contains(page, `value="emta|`) {
		t.Error("the creation form offers a grant of a service without a principal")
	}
}

// checkboxIn reports whether the page has a checkbox input of the named field
// and value, and whether it is ticked. It reads the input tags of the page, so
// that text elsewhere cannot satisfy the question.
func checkboxIn(t *testing.T, page, field, value string) (found, checked bool) {
	t.Helper()
	for _, chunk := range strings.Split(page, "<input")[1:] {
		end := strings.Index(chunk, ">")
		if end < 0 {
			continue
		}
		tag := chunk[:end]
		if !strings.Contains(tag, `type="checkbox"`) {
			continue
		}
		if !strings.Contains(tag, `name="`+field+`"`) {
			continue
		}
		if !strings.Contains(tag, `value="`+value+`"`) {
			continue
		}
		return true, strings.Contains(tag, "checked")
	}
	return false, false
}

// seedToken stores one token with the given grants directly, without the
// creation form, and returns it with its hash. No failure message prints the
// hash.
func seedToken(t *testing.T, s *store.Store, label string, grants ...store.Grant) (store.Token, []byte) {
	t.Helper()
	_, hash, err := tara.NewAgentToken()
	if err != nil {
		t.Fatalf("NewAgentToken: %v", err)
	}
	tok, err := s.CreateToken(label, hash, grants, testStart.Unix(), nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	return tok, hash
}

// wantGrants fails unless the store holds exactly want, in the order GrantsOf
// returns them. The failure message names the fields, never the whole structs.
func wantGrants(t *testing.T, s *store.Store, id int64, want []store.Grant) {
	t.Helper()
	got, err := s.GrantsOf(id)
	if err != nil {
		t.Fatalf("GrantsOf returned an error: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("the token has %d grants, want %d", len(got), len(want))
	}
	for i := range want {
		g, w := got[i], want[i]
		same := g.Service == w.Service && g.PrincipalID == w.PrincipalID &&
			g.ActorID == w.ActorID && g.Write == w.Write &&
			(g.Tools == nil) == (w.Tools == nil) && len(g.Tools) == len(w.Tools)
		for j := 0; same && j < len(w.Tools); j++ {
			same = g.Tools[j] == w.Tools[j]
		}
		if !same {
			t.Errorf("grant %d differs in service, principal, actor, write or tools from the wanted grant", i)
		}
	}
}

// getEdit fetches the edit page of the token with this id.
func (fx *servicesFixture) getEdit(t *testing.T, id int64) *httptest.ResponseRecorder {
	t.Helper()
	return fx.send(t, http.MethodGet, "/tokens/"+strconv.FormatInt(id, 10)+"/edit", nil)
}

// postEdit sends one edit form for the token with this id.
func (fx *servicesFixture) postEdit(t *testing.T, id int64, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return fx.send(t, http.MethodPost, "/tokens/"+strconv.FormatInt(id, 10)+"/edit", form)
}

// editPage fetches the edit page of a valid token and returns its text.
func (fx *servicesFixture) editPage(t *testing.T, id int64) string {
	t.Helper()
	rec := fx.getEdit(t, id)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /tokens/%d/edit: status %d, want 200", id, rec.Code)
	}
	return body(t, rec)
}

// editCSRF returns the CSRF token of the owner's session, taken from the
// tokens page, for a POST that does not read the edit page first.
func (fx *servicesFixture) editCSRF(t *testing.T) string {
	t.Helper()
	return csrfOfPage(t, fx.getTokens(t))
}

// shownField returns the value of the hidden "shown" field of an edit page: the
// digest of the identities the form offered.
func shownField(t *testing.T, page string) string {
	t.Helper()
	m := shownPattern.FindStringSubmatch(page)
	if m == nil || m[1] == "" {
		t.Fatal("the edit page carries no shown identity set")
	}
	return m[1]
}

// editForm builds one submission of the edit page of a token: the page's CSRF
// token and shown identity set, plus the grant and write values the test
// ticked.
func (fx *servicesFixture) editForm(t *testing.T, id int64, grants, writes []string) url.Values {
	t.Helper()
	page := fx.editPage(t, id)
	form := url.Values{
		"csrf":  {csrfOfPage(t, page)},
		"shown": {shownField(t, page)},
	}
	for _, g := range grants {
		form.Add("grant", g)
	}
	for _, w := range writes {
		form.Add("write", w)
	}
	return form
}

// assertNoEditAudit fails when the audit gained a row since rowsBefore or holds
// any edit-token row.
func assertNoEditAudit(t *testing.T, s *store.Store, rowsBefore int) {
	t.Helper()
	rows := auditRows(t, s)
	if len(rows) != rowsBefore {
		t.Errorf("the audit holds %d rows after a refused edit, want %d", len(rows), rowsBefore)
	}
	for _, row := range rows {
		if row.Tool == "edit-token" {
			t.Error("a refused edit wrote an edit-token audit row")
		}
	}
}

func TestCreateTokenWithWrite(t *testing.T) {
	fx := newTokensFixture(t)

	readValue := grantValue("health", tokenPrincipal, tokenPrincipal)
	writeValue := grantValue("health", tokenPrincipal, tokenChild)

	// The creation form offers a write checkbox beside every identity
	// checkbox, with the same value as the grant checkbox beside it.
	page := fx.getTokens(t)
	for _, value := range []string{readValue, writeValue} {
		found, checked := checkboxIn(t, page, "write", value)
		if !found {
			t.Errorf("the creation form has no write checkbox for the identity of %q", value)
		}
		if checked {
			t.Error("a fresh creation form has a write checkbox ticked")
		}
	}

	form := fx.tokensForm(t, tokenLabel, readValue, writeValue)
	form.Add("write", writeValue)
	rec := fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /tokens with a write grant: status %d, want 200", rec.Code)
	}
	created := body(t, rec)
	if !hasGrant(created, "Mari Tamm", "you", "health", "read") {
		t.Error("the created page does not end the read grant with read")
	}
	if !hasGrant(created, "Jaan Tamm", "child", "health", "write") {
		t.Error("the created page does not end the write grant with read and write")
	}

	token := tokenFromPage(t, created)
	tok, err := fx.store.FindToken(tara.HashAgentToken(token))
	if err != nil {
		t.Fatalf("FindToken with the hash of the created token: %v", err)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild, Write: true},
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal, Write: false},
	})
}

func TestCreateTokenWriteWithoutGrant(t *testing.T) {
	fx := newTokensFixture(t)
	chosen := grantValue("health", tokenPrincipal, tokenPrincipal)
	unchosen := grantValue("health", tokenPrincipal, tokenChild)

	// A write checkbox for an identity whose grant checkbox is not ticked.
	form := fx.tokensForm(t, tokenLabel, chosen)
	form.Add("write", unchosen)
	rec := fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens with a write checkbox without its grant: status %d, want 400", rec.Code)
	}
	page := body(t, rec)
	if !strings.Contains(page, "Write access needs the identity to be chosen too.") {
		t.Error("the refused creation does not carry the sentence of a write without a grant")
	}
	if !strings.Contains(page, `action="/tokens"`) {
		t.Error("the refused creation does not show the creation form again")
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after a write without a grant, want 0", n)
	}
	if rows := auditRows(t, fx.store); len(rows) != 1 {
		t.Errorf("the audit holds %d rows after a refused creation, want only the login row", len(rows))
	}

	// A write checkbox with no grant checkbox at all.
	form = url.Values{
		"csrf":  {fx.editCSRF(t)},
		"label": {tokenLabel},
		"write": {chosen},
	}
	rec = fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens with only a write checkbox: status %d, want 400", rec.Code)
	}
	if page := body(t, rec); !strings.Contains(page, "Write access needs the identity to be chosen too.") {
		t.Error("the refused creation with only a write checkbox does not carry the sentence")
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after a creation with only a write, want 0", n)
	}
}

func TestTokensPageShowsAccess(t *testing.T) {
	fx := newTokensFixture(t)

	readTok, _ := seedToken(t, fx.store, "reader", store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal,
	})
	writeTok, _ := seedToken(t, fx.store, "writer", store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild, Write: true,
	})
	retiredTok, _ := seedToken(t, fx.store, "retired", store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild,
	})
	if err := fx.store.RevokeToken(retiredTok.ID, testStart.Unix(), nil); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}

	page := fx.getTokens(t)
	readRow := tokenRow(t, page, "reader")
	if !hasGrant(readRow, "Mari Tamm", "you", "health", "read") {
		t.Error("the row of a read-only grant does not end it with read")
	}
	if strings.Contains(readRow, `class="svc write"`) {
		t.Error("the row of a read-only grant shows read and write")
	}
	writeRow := tokenRow(t, page, "writer")
	if !hasGrant(writeRow, "Jaan Tamm", "child", "health", "write") {
		t.Error("the row of a write grant does not end it with read and write")
	}

	// Every valid token links to its edit page; a revoked one does not.
	if !strings.Contains(readRow, `href="/tokens/`+strconv.FormatInt(readTok.ID, 10)+`/edit"`) {
		t.Error("the row of a valid token does not link to its edit page")
	}
	if !strings.Contains(readRow, ">Edit<") {
		t.Error("the edit link of a valid token is not called Edit")
	}
	if !strings.Contains(writeRow, `href="/tokens/`+strconv.FormatInt(writeTok.ID, 10)+`/edit"`) {
		t.Error("the row of a second valid token does not link to its edit page")
	}
	if retiredRow := tokenRow(t, page, "retired"); strings.Contains(retiredRow, "/edit") {
		t.Error("the row of a revoked token still links to its edit page")
	}
}

func TestEditPageShowsCurrentGrants(t *testing.T) {
	fx := newTokensFixture(t)
	// A third identity no grant of the token names, so that the page shows an
	// unticked box beside the ticked ones.
	fx.broker.SetActors("health", append(tokensBrokerActors(), tara.KnownActor{
		Actor:      tara.Actor{ID: "actor-koit", Name: "Koit Tamm", Kind: "person", Relation: "CHILD2"},
		Switchable: tara.SwitchYes,
	}))

	tok, _ := seedToken(t, fx.store, tokenLabel,
		store.Grant{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal},
		store.Grant{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild, Write: true},
	)

	page := fx.editPage(t, tok.ID)
	if !strings.Contains(page, "Edit token") {
		t.Error("the edit page has no heading Edit token")
	}
	if !strings.Contains(page, tokenLabel) {
		t.Errorf("the edit page does not show the label %q as plain text", tokenLabel)
	}
	if strings.Contains(page, `name="label"`) {
		t.Error("the edit page offers to change the label; it cannot be changed")
	}
	if !strings.Contains(page, ">Save<") {
		t.Error("the edit page has no Save button")
	}
	if !strings.Contains(page, `href="/tokens"`) || !strings.Contains(page, ">Cancel<") {
		t.Error("the edit page has no Cancel link back to /tokens")
	}
	if strings.Contains(page, "Kept as they are:") {
		t.Error("the edit page lists kept grants although every grant of the token is shown")
	}

	cases := []struct {
		field   string
		value   string
		checked bool
	}{
		{"grant", grantValue("health", tokenPrincipal, tokenPrincipal), true},
		{"write", grantValue("health", tokenPrincipal, tokenPrincipal), false},
		{"grant", grantValue("health", tokenPrincipal, tokenChild), true},
		{"write", grantValue("health", tokenPrincipal, tokenChild), true},
		{"grant", grantValue("health", tokenPrincipal, "actor-koit"), false},
		{"write", grantValue("health", tokenPrincipal, "actor-koit"), false},
	}
	for _, tc := range cases {
		found, checked := checkboxIn(t, page, tc.field, tc.value)
		if !found {
			t.Errorf("the edit page has no %s checkbox for the identity of %q", tc.field, tc.value)
			continue
		}
		if checked != tc.checked {
			t.Errorf("the %s checkbox for the identity of %q is ticked %v, want %v",
				tc.field, tc.value, checked, tc.checked)
		}
	}
}

func TestEditPageNotFound(t *testing.T) {
	fx := newTokensFixture(t)
	valid, _ := seedToken(t, fx.store, "valid", store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal,
	})
	revoked, _ := seedToken(t, fx.store, "revoked", store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal,
	})
	if err := fx.store.RevokeToken(revoked.ID, testStart.Unix(), nil); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}

	// The route exists: a valid token has a page.
	if rec := fx.getEdit(t, valid.ID); rec.Code != http.StatusOK {
		t.Fatalf("GET /tokens/%d/edit for a valid token: status %d, want 200", valid.ID, rec.Code)
	}

	for _, target := range []string{
		"/tokens/9999/edit",
		"/tokens/" + strconv.FormatInt(revoked.ID, 10) + "/edit",
		"/tokens/abc/edit",
		"/tokens/0/edit",
		"/tokens/-1/edit",
	} {
		rec := fx.send(t, http.MethodGet, target, nil)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404", target, rec.Code)
		}
	}
}

func TestEditTokenAddsAndRemoves(t *testing.T) {
	fx := newTokensFixture(t)
	_, hash, err := tara.NewAgentToken()
	if err != nil {
		t.Fatalf("NewAgentToken: %v", err)
	}
	tok, err := fx.store.CreateToken(tokenLabel, hash, []store.Grant{
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal},
	}, testStart.Unix(), nil)
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	// The edit page never shows the token string; the CSRF token comes from it.
	page := fx.editPage(t, tok.ID)
	if tokenPattern.MatchString(page) {
		t.Error("the edit page shows an agent token string; an edit must never show one")
	}

	form := url.Values{
		"csrf":  {csrfOfPage(t, page)},
		"shown": {shownField(t, page)},
		"grant": {grantValue("health", tokenPrincipal, tokenChild)},
	}
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit: status %d, want 303", tok.ID, rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/tokens" {
		t.Errorf("POST /tokens/%d/edit: Location %q, want /tokens", tok.ID, loc)
	}

	// The store holds exactly the new set: the old grant is gone, the new one
	// is read-only.
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild},
	})

	// The audit row names the edit.
	rows := auditRows(t, fx.store)
	if len(rows) != 2 {
		t.Fatalf("the audit holds %d rows after one edit, want 2", len(rows))
	}
	got := rows[0]
	if got.Kind != "admin" || got.Agent != "admin" || got.Tool != "edit-token" || got.Outcome != "ok" {
		t.Errorf("the edit audit row is kind %q agent %q tool %q outcome %q, want admin, admin, edit-token, ok",
			got.Kind, got.Agent, got.Tool, got.Outcome)
	}
	if want := testStart.Unix(); got.At != want {
		t.Errorf("the edit audit row's at is %d, want the clock's time %d", got.At, want)
	}

	// The token itself did not change: its hash still finds it with the same id,
	// label and creation time.
	found, err := fx.store.FindToken(hash)
	if err != nil {
		t.Fatalf("FindToken with the old hash after an edit: %v", err)
	}
	if found.ID != tok.ID || found.Label != tok.Label || found.CreatedAt != tok.CreatedAt {
		t.Error("the token changed by an edit; an edit may change only its grants")
	}
}

func TestEditTokenTogglesWrite(t *testing.T) {
	fx := newTokensFixture(t)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild,
	})

	child := grantValue("health", tokenPrincipal, tokenChild)
	principal := grantValue("health", tokenPrincipal, tokenPrincipal)

	// A write checkbox without the grant of that identity is refused, with the
	// creation form's sentence, and changes nothing.
	form := fx.editForm(t, tok.ID, []string{child}, []string{principal})
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens/%d/edit with a write without its grant: status %d, want 400", tok.ID, rec.Code)
	}
	if page := body(t, rec); !strings.Contains(page, "Write access needs the identity to be chosen too.") {
		t.Error("the refused edit does not carry the sentence of a write without a grant")
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild},
	})

	// Ticking the write checkbox gives the grant write access.
	form = fx.editForm(t, tok.ID, []string{child}, []string{child})
	if rec := fx.postEdit(t, tok.ID, form); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit with write ticked: status %d, want 303", tok.ID, rec.Code)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild, Write: true},
	})

	// Unticking it takes write access away again.
	form = fx.editForm(t, tok.ID, []string{child}, nil)
	if rec := fx.postEdit(t, tok.ID, form); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit with write unticked: status %d, want 303", tok.ID, rec.Code)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild},
	})
}

func TestEditTokenKeepsHiddenGrants(t *testing.T) {
	fx := hiddenGrantsFixture(t)

	hiddenOther := store.Grant{Service: "health", PrincipalID: "actor-kadri", ActorID: tokenChild}
	hiddenOff := store.Grant{Service: "emta", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal}
	tok, _ := seedToken(t, fx.store, tokenLabel, hiddenOther, hiddenOff)

	// The edit page lists the grants it cannot show under "Kept as they are:".
	page := fx.editPage(t, tok.ID)
	if !strings.Contains(page, "Kept as they are:") {
		t.Error("the edit page does not list the grants it cannot show")
	}
	for _, want := range []struct{ actor, service string }{{"actor-mari", "emta"}, {"actor-jaan", "health"}} {
		if !hasGrant(page, want.actor, "", want.service, "read") {
			t.Errorf("the kept grants do not show %s in %s, read", want.actor, want.service)
		}
	}

	// An edit adds a visible grant and leaves both hidden ones unchanged.
	form := url.Values{
		"csrf":  {csrfOfPage(t, page)},
		"shown": {shownField(t, page)},
		"grant": {grantValue("health", tokenPrincipal, tokenChild)},
	}
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit: status %d, want 303", tok.ID, rec.Code)
	}

	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "emta", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal},
		{Service: "health", PrincipalID: "actor-kadri", ActorID: tokenChild},
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild},
	})
}

func TestEditTokenAllowsEmpty(t *testing.T) {
	fx := newTokensFixture(t)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal,
	})

	form := fx.editForm(t, tok.ID, nil, nil)
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit with no identity chosen: status %d, want 303", tok.ID, rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/tokens" {
		t.Errorf("POST /tokens/%d/edit with no identity chosen: Location %q, want /tokens", tok.ID, loc)
	}
	wantGrants(t, fx.store, tok.ID, nil)

	// The page of a token with no grants still renders, with no box ticked.
	page := fx.editPage(t, tok.ID)
	found, checked := checkboxIn(t, page, "grant", grantValue("health", tokenPrincipal, tokenPrincipal))
	if !found || checked {
		t.Error("the edit page of a token with no grants has the identity box ticked or missing")
	}
}

func TestEditTokenNeedsCSRF(t *testing.T) {
	fx := newTokensFixture(t)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal,
	})
	child := grantValue("health", tokenPrincipal, tokenChild)
	principal := grantValue("health", tokenPrincipal, tokenPrincipal)

	// A request with the session's CSRF token changes the grants, so the route
	// is reachable and the refusals below are the CSRF check's own.
	good := fx.editForm(t, tok.ID, []string{child}, nil)
	if rec := fx.postEdit(t, tok.ID, good); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit with a valid CSRF token: status %d, want 303", tok.ID, rec.Code)
	}
	rowsBefore := len(auditRows(t, fx.store))

	// Without the CSRF field.
	if rec := fx.postEdit(t, tok.ID, url.Values{"grant": {principal}}); rec.Code != http.StatusForbidden {
		t.Errorf("POST /tokens/%d/edit without a CSRF token: status %d, want 403", tok.ID, rec.Code)
	}
	// With a CSRF token that is not the session's.
	wrong := url.Values{"csrf": {"not-the-session-token"}, "grant": {principal}}
	if rec := fx.postEdit(t, tok.ID, wrong); rec.Code != http.StatusForbidden {
		t.Errorf("POST /tokens/%d/edit with a wrong CSRF token: status %d, want 403", tok.ID, rec.Code)
	}

	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild},
	})
	if rows := auditRows(t, fx.store); len(rows) != rowsBefore {
		t.Errorf("the audit holds %d rows after two refused edits, want %d", len(rows), rowsBefore)
	}
}

func TestEditTokenRevoked(t *testing.T) {
	fx := newTokensFixture(t)
	valid, _ := seedToken(t, fx.store, "valid", store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal,
	})
	revoked, _ := seedToken(t, fx.store, "revoked", store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal,
	})
	if err := fx.store.RevokeToken(revoked.ID, testStart.Unix(), nil); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}

	// The route works for a valid token; the revoked one is gone for it.
	if rec := fx.getEdit(t, valid.ID); rec.Code != http.StatusOK {
		t.Fatalf("GET /tokens/%d/edit for a valid token: status %d, want 200", valid.ID, rec.Code)
	}
	if rec := fx.getEdit(t, revoked.ID); rec.Code != http.StatusNotFound {
		t.Errorf("GET /tokens/%d/edit for a revoked token: status %d, want 404", revoked.ID, rec.Code)
	}

	rowsBefore := len(auditRows(t, fx.store))
	form := url.Values{
		"csrf":  {fx.editCSRF(t)},
		"grant": {grantValue("health", tokenPrincipal, tokenChild)},
	}
	if rec := fx.postEdit(t, revoked.ID, form); rec.Code != http.StatusNotFound {
		t.Errorf("POST /tokens/%d/edit for a revoked token: status %d, want 404", revoked.ID, rec.Code)
	}
	wantGrants(t, fx.store, revoked.ID, []store.Grant{
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal},
	})
	if rows := auditRows(t, fx.store); len(rows) != rowsBefore {
		t.Errorf("the audit holds %d rows after an edit of a revoked token, want %d", len(rows), rowsBefore)
	}
}

func TestEditEscapes(t *testing.T) {
	fx := newTokensFixture(t)
	// The label is seeded through the store: the creation form's label rule
	// would refuse it, and the pages render whatever the store holds.
	rawLabel := "<script>alert(1)</script>"
	rawName := "<b>Mari</b>"
	if err := fx.store.ReplaceActors("health", tokenPrincipal, []store.ActorRow{
		{ID: tokenPrincipal, Name: rawName, Kind: "person", Relation: "SELF",
			Switchable: "yes", CheckedAt: testStart.Unix()},
		{ID: tokenChild, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1",
			Switchable: "yes", CheckedAt: testStart.Unix()},
	}); err != nil {
		t.Fatalf("ReplaceActors: %v", err)
	}
	fx.broker.SetActors("health", []tara.KnownActor{
		{Actor: tara.Actor{ID: tokenPrincipal, Name: rawName, Kind: "person", Relation: "SELF"},
			Switchable: tara.SwitchYes},
		{Actor: tara.Actor{ID: tokenChild, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1"},
			Switchable: tara.SwitchYes},
	})
	tok, _ := seedToken(t, fx.store, rawLabel, store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal,
	})

	edit := fx.editPage(t, tok.ID)
	list := fx.getTokens(t)
	for _, page := range []struct{ name, text string }{
		{"edit page", edit},
		{"tokens page", list},
	} {
		if strings.Contains(page.text, rawLabel) {
			t.Errorf("the %s shows the label unescaped", page.name)
		}
		if strings.Contains(page.text, rawName) {
			t.Errorf("the %s shows the identity name unescaped", page.name)
		}
		if !strings.Contains(page.text, "&lt;script&gt;alert(1)&lt;/script&gt;") {
			t.Errorf("the %s does not carry the escaped label", page.name)
		}
	}
	if !strings.Contains(edit, "&lt;b&gt;Mari&lt;/b&gt;") {
		t.Error("the edit page does not carry the escaped identity name")
	}
}

// TestEditTokenKeepsGrantOfDisconnectedService: a service that is not connected
// can keep its principal and its cached actors. Its grants are grants the form
// cannot show: the form offers no identity for it, refuses a submitted grant
// for it, and an empty edit leaves its grant, write flag included, unchanged.
func TestEditTokenKeepsGrantOfDisconnectedService(t *testing.T) {
	fx := newTokensFixture(t)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild, Write: true,
	})

	// The session is gone, but the status still names the principal and the
	// broker still lists the cached identities.
	fx.broker.SetStatus(tara.Status{
		Service: "health", Title: "Terviseportaal", State: tara.StateNotConnected, Reason: "expired",
		Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
	})

	page := fx.editPage(t, tok.ID)
	if strings.Contains(page, `value="`+grantValue("health", tokenPrincipal, tokenChild)+`"`) {
		t.Error("the edit form offers an identity of a service that is not connected")
	}
	if !strings.Contains(page, "Kept as they are:") {
		t.Error("the edit page does not list the grant of the disconnected service as kept")
	}
	if !hasGrant(page, "Jaan Tamm", "child", "health", "write") {
		t.Error("the kept grant of the disconnected service is not shown with its write access")
	}

	// A grant value of the disconnected service is refused like a stale
	// principal, and nothing changes.
	form := url.Values{
		"csrf":  {csrfOfPage(t, page)},
		"shown": {shownField(t, page)},
		"grant": {grantValue("health", tokenPrincipal, tokenChild)},
	}
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens/%d/edit with a grant of a disconnected service: status %d, want 400", tok.ID, rec.Code)
	}
	if got := body(t, rec); !strings.Contains(got, stalePrincipalText) {
		t.Error("the refused grant of a disconnected service does not say the principal is stale")
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild, Write: true},
	})

	// An empty edit leaves the grant, write flag included, unchanged.
	rec = fx.postEdit(t, tok.ID, url.Values{
		"csrf":  {csrfOfPage(t, page)},
		"shown": {shownField(t, page)},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit with no identity chosen: status %d, want 303", tok.ID, rec.Code)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild, Write: true},
	})
}

// TestEditTokenStaleFormKeptGrant: the edit form carries the set of identities
// it was rendered with. When background discovery changes that set after the
// page was read, a submission that would now delete a grant the form listed as
// kept is refused: nothing changes and no success audit row is written.
func TestEditTokenStaleFormKeptGrant(t *testing.T) {
	fx := newTokensFixture(t)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild,
	})

	// The child is not listed yet, so the grant is one the form cannot show.
	fx.broker.SetActors("health", []tara.KnownActor{
		{Actor: tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
			Switchable: tara.SwitchYes},
	})
	page := fx.editPage(t, tok.ID)
	if !strings.Contains(page, "Kept as they are:") {
		t.Fatal("the edit page does not list the grant it cannot show")
	}
	rowsBefore := len(auditRows(t, fx.store))

	// Discovery finds the child while the owner has the old page open. The old
	// page, submitted empty, would delete the grant it showed as kept.
	fx.broker.SetActors("health", tokensBrokerActors())
	form := url.Values{
		"csrf":  {csrfOfPage(t, page)},
		"shown": {shownField(t, page)},
	}
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens/%d/edit from a stale identity set: status %d, want 400", tok.ID, rec.Code)
	}
	if got := body(t, rec); !strings.Contains(got, "The identities offered here changed meanwhile. Reload the page and choose again.") {
		t.Error("the refused stale edit does not carry the sentence of a changed identity set")
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild},
	})
	assertNoEditAudit(t, fx.store, rowsBefore)

	// A submission without the rendered set, or with it twice, is refused too.
	current := fx.editPage(t, tok.ID)
	shown := shownField(t, current)
	csrf := csrfOfPage(t, current)
	noShown := url.Values{
		"csrf":  {csrf},
		"grant": {grantValue("health", tokenPrincipal, tokenPrincipal)},
	}
	if rec := fx.postEdit(t, tok.ID, noShown); rec.Code != http.StatusBadRequest {
		t.Errorf("POST /tokens/%d/edit without the shown identity set: status %d, want 400", tok.ID, rec.Code)
	}
	twice := url.Values{
		"csrf":  {csrf},
		"shown": {shown, shown},
		"grant": {grantValue("health", tokenPrincipal, tokenPrincipal)},
	}
	if rec := fx.postEdit(t, tok.ID, twice); rec.Code != http.StatusBadRequest {
		t.Errorf("POST /tokens/%d/edit with two shown identity sets: status %d, want 400", tok.ID, rec.Code)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild},
	})
	assertNoEditAudit(t, fx.store, rowsBefore)
}

// TestEditTokenStaleFormUncheckedWrite: when the owner unticked the write
// grant and chose another identity, and discovery changed the identities
// offered before the POST arrived, the old write grant must not be kept as if
// the owner had never unticked it: the stale submission is refused, nothing
// changes and no success audit row is written.
func TestEditTokenStaleFormUncheckedWrite(t *testing.T) {
	fx := newTokensFixture(t)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild, Write: true,
	})

	page := fx.editPage(t, tok.ID)
	shown := shownField(t, page)
	csrf := csrfOfPage(t, page)
	rowsBefore := len(auditRows(t, fx.store))

	// Discovery no longer lists the child before the form the owner read is
	// posted, while the principal and its cached identities stay.
	fx.broker.SetActors("health", []tara.KnownActor{
		{Actor: tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
			Switchable: tara.SwitchYes},
	})

	// The owner unticked the child's grant and write boxes and chose the
	// principal instead. Treated as a fresh page, the form would keep the old
	// write grant unchanged because its identity is no longer offered.
	form := url.Values{
		"csrf":  {csrf},
		"shown": {shown},
		"grant": {grantValue("health", tokenPrincipal, tokenPrincipal)},
	}
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens/%d/edit from a stale identity set: status %d, want 400", tok.ID, rec.Code)
	}
	if got := body(t, rec); !strings.Contains(got, "The identities offered here changed meanwhile. Reload the page and choose again.") {
		t.Error("the refused stale edit does not carry the sentence of a changed identity set")
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild, Write: true},
	})
	assertNoEditAudit(t, fx.store, rowsBefore)
}

// hasGrant reports whether the page lists the person (shown name and relation
// word, "" for none) with a chip of the service: access "read", "write" or
// "any".
func hasGrant(page, name, relation, service, access string) bool {
	head := `<span class="who">` + name + `</span>`
	if relation != "" {
		head += `<span class="rel">` + relation + `</span>`
	}
	read := `<span class="svc">` + service + `</span>`
	write := `<span class="svc write">` + service + ` · write</span>`
	for _, item := range strings.Split(page, `<li class="person">`)[1:] {
		item, _, _ = strings.Cut(item, "</li>")
		if !strings.HasPrefix(item, head+`<span class="svcs">`) {
			continue
		}
		switch access {
		case "read":
			return strings.Contains(item, read)
		case "write":
			return strings.Contains(item, write)
		default:
			return strings.Contains(item, read) || strings.Contains(item, write)
		}
	}
	return false
}

// tokensToolProvider is the provider the tool-list tests hand the dashboard.
// Its service name is health, so it matches the broker of the tokens fixture.
type tokensToolProvider struct {
	name  string
	tools []service.Tool
}

func (p tokensToolProvider) Name() string  { return p.name }
func (p tokensToolProvider) Title() string { return "Terviseportaal" }
func (p tokensToolProvider) Origin() string {
	return "https://minu.terviseportaal.ee"
}

func (p tokensToolProvider) Endpoints() []tara.Endpoint { return nil }
func (p tokensToolProvider) LoginStart() string {
	return "https://minu.terviseportaal.ee/login"
}
func (p tokensToolProvider) LoginHosts() []string { return nil }

func (p tokensToolProvider) CompleteLogin(context.Context, tara.Client) (tara.Actor, time.Time, error) {
	return tara.Actor{}, time.Time{}, nil
}

func (p tokensToolProvider) Refresh(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, nil
}

func (p tokensToolProvider) Liveness(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, nil
}

func (p tokensToolProvider) Tools() []service.Tool { return p.tools }

// healthTools are the tools the dashboard tests read: two read tools and one
// write tool.
func healthTools() []service.Tool {
	return []service.Tool{
		{Name: "person", Description: "Reads the person's own data. It changes nothing."},
		{Name: "tax_debt", Description: "Reads the tax debt of the person. Nothing is paid."},
		{Name: "pay", Description: "Pays a bill. It changes the portal.", Write: true},
	}
}

// healthProvider is the health provider with healthTools.
func healthProvider() service.Provider {
	return tokensToolProvider{name: "health", tools: healthTools()}
}

// newToolTokensFixture is newTokensFixture with the service providers whose
// tools the grant forms show.
func newToolTokensFixture(t *testing.T, providers ...service.Provider) *servicesFixture {
	t.Helper()
	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name:      "health",
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
	})
	broker.SetActors("health", tokensBrokerActors())
	s, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.SetAdminHash(testAdminHash, testStart.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash: %v", err)
	}
	if err := s.ReplaceActors("health", tokenPrincipal, tokensCachedActors()); err != nil {
		t.Fatalf("ReplaceActors: %v", err)
	}
	fx := &servicesFixture{clock: fakeportal.NewFakeClock(testStart), broker: broker}
	fx.attachDashboardWithServices(t, s, providers)
	return fx
}

// toolCheckValue is the value of one "Use" checkbox: the grant value and the
// tool name.
func toolCheckValue(service, principalID, actorID, tool string) string {
	return grantValue(service, principalID, actorID) + "|" + tool
}

func TestCreateTokenAllToolsByDefault(t *testing.T) {
	fx := newToolTokensFixture(t, healthProvider())
	grant := grantValue("health", tokenPrincipal, tokenPrincipal)

	page := fx.getTokens(t)
	found, checked := checkboxIn(t, page, "alltools", grant)
	if !found || !checked {
		t.Fatal("the creation form's All tools checkbox is missing or not ticked by default")
	}
	for _, name := range []string{"person", "tax_debt", "pay"} {
		if found, checked := checkboxIn(t, page, "tool", toolCheckValue("health", tokenPrincipal, tokenPrincipal, name)); !found || checked {
			t.Errorf("the creation form's Use checkbox for %q is missing or ticked by default", name)
		}
	}

	form := fx.tokensForm(t, tokenLabel, grant)
	form.Add("alltools", grant)
	rec := fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /tokens with All tools: status %d, want 200", rec.Code)
	}
	tok, err := fx.store.FindToken(tara.HashAgentToken(tokenFromPage(t, body(t, rec))))
	if err != nil {
		t.Fatalf("FindToken with the hash of the created token: %v", err)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal,
	}})
}

func TestCreateTokenWithToolList(t *testing.T) {
	fx := newToolTokensFixture(t, healthProvider())
	grant := grantValue("health", tokenPrincipal, tokenChild)

	form := fx.tokensForm(t, tokenLabel, grant)
	form.Add("tool", toolCheckValue("health", tokenPrincipal, tokenChild, "person"))
	pay := toolCheckValue("health", tokenPrincipal, tokenChild, "pay")
	form.Add("tool", pay)
	form.Add("toolwrite", pay)
	rec := fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /tokens with a tool list: status %d, want 200", rec.Code)
	}
	tok, err := fx.store.FindToken(tara.HashAgentToken(tokenFromPage(t, body(t, rec))))
	if err != nil {
		t.Fatalf("FindToken with the hash of the created token: %v", err)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild, Write: true,
		Tools: []store.ToolAccess{{Name: "pay", Write: true}, {Name: "person"}},
	}})
}

func TestCreateTokenNoToolChosen(t *testing.T) {
	fx := newToolTokensFixture(t, healthProvider())
	grant := grantValue("health", tokenPrincipal, tokenPrincipal)

	form := fx.tokensForm(t, tokenLabel, grant)
	rec := fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens without All tools and without a tool: status %d, want 400", rec.Code)
	}
	if page := body(t, rec); !strings.Contains(page, `Choose at least one tool, or tick &#34;All tools&#34;.`) {
		t.Error("the refused creation does not carry the sentence of a missing tool choice")
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after a refused creation, want 0", n)
	}
}

func TestCreateTokenUnknownTool(t *testing.T) {
	fx := newToolTokensFixture(t, healthProvider())
	grant := grantValue("health", tokenPrincipal, tokenPrincipal)

	form := fx.tokensForm(t, tokenLabel, grant)
	form.Add("tool", toolCheckValue("health", tokenPrincipal, tokenPrincipal, "ghost"))
	rec := fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens with an unknown tool: status %d, want 400", rec.Code)
	}
	if page := body(t, rec); !strings.Contains(page, "A tool is unknown to this service. Reload the page.") {
		t.Error("the refused creation does not carry the sentence of an unknown tool")
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after a refused creation, want 0", n)
	}
}

func TestCreateTokenToolWriteOnReadTool(t *testing.T) {
	fx := newToolTokensFixture(t, healthProvider())
	grant := grantValue("health", tokenPrincipal, tokenPrincipal)

	form := fx.tokensForm(t, tokenLabel, grant)
	person := toolCheckValue("health", tokenPrincipal, tokenPrincipal, "person")
	form.Add("tool", person)
	form.Add("toolwrite", person)
	rec := fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens with write on a read tool: status %d, want 400", rec.Code)
	}
	if page := body(t, rec); !strings.Contains(page, "Write access needs the tool to be chosen and to be a writing tool.") {
		t.Error("the refused creation does not carry the sentence of a write on a read tool")
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after a refused creation, want 0", n)
	}
}

func TestEditShowsToolList(t *testing.T) {
	fx := newToolTokensFixture(t, healthProvider())
	grant := grantValue("health", tokenPrincipal, tokenPrincipal)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal,
		Tools: []store.ToolAccess{{Name: "pay", Write: true}, {Name: "person"}},
	})

	page := fx.editPage(t, tok.ID)
	if found, checked := checkboxIn(t, page, "alltools", grant); !found || checked {
		t.Error("the edit page's All tools checkbox is missing or ticked for a limited grant")
	}
	if !strings.Contains(page, "2 tools") {
		t.Error("the tools summary does not say 2 tools for the two stored tools")
	}
	for _, tc := range []struct {
		value   string
		checked bool
	}{
		{toolCheckValue("health", tokenPrincipal, tokenPrincipal, "person"), true},
		{toolCheckValue("health", tokenPrincipal, tokenPrincipal, "tax_debt"), false},
		{toolCheckValue("health", tokenPrincipal, tokenPrincipal, "pay"), true},
	} {
		found, checked := checkboxIn(t, page, "tool", tc.value)
		if !found {
			t.Errorf("the edit page has no Use checkbox for the tool of %q", tc.value)
			continue
		}
		if checked != tc.checked {
			t.Errorf("the Use checkbox of %q is ticked %v, want %v", tc.value, checked, tc.checked)
		}
	}
	pay := toolCheckValue("health", tokenPrincipal, tokenPrincipal, "pay")
	if found, checked := checkboxIn(t, page, "toolwrite", pay); !found || !checked {
		t.Error("the edit page's write checkbox for the stored writing tool is missing or not ticked")
	}
	person := toolCheckValue("health", tokenPrincipal, tokenPrincipal, "person")
	if found, _ := checkboxIn(t, page, "toolwrite", person); found {
		t.Error("the edit page offers a write checkbox for a read tool")
	}
}

func TestEditChangesToolList(t *testing.T) {
	fx := newToolTokensFixture(t, healthProvider())
	grant := grantValue("health", tokenPrincipal, tokenPrincipal)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal,
		Tools: []store.ToolAccess{{Name: "person"}},
	})

	form := fx.editForm(t, tok.ID, []string{grant}, nil)
	form.Add("tool", toolCheckValue("health", tokenPrincipal, tokenPrincipal, "tax_debt"))
	pay := toolCheckValue("health", tokenPrincipal, tokenPrincipal, "pay")
	form.Add("tool", pay)
	form.Add("toolwrite", pay)
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit with a new tool list: status %d, want 303", tok.ID, rec.Code)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal, Write: true,
		Tools: []store.ToolAccess{{Name: "pay", Write: true}, {Name: "tax_debt"}},
	}})
}

func TestEditKeepsUnknownStoredTool(t *testing.T) {
	fx := newToolTokensFixture(t, healthProvider())
	grant := grantValue("health", tokenPrincipal, tokenPrincipal)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal, Write: true,
		Tools: []store.ToolAccess{{Name: "gone", Write: true}, {Name: "person"}},
	})

	page := fx.editPage(t, tok.ID)
	if !strings.Contains(page, "Kept as they are:") {
		t.Fatal("the edit page does not list the stored tool the service no longer has")
	}
	if !strings.Contains(page, `<span class="svc write">health: gone · write</span>`) {
		t.Error("the kept stored tool is not shown with its service and write access")
	}

	form := fx.editForm(t, tok.ID, []string{grant}, nil)
	form.Add("tool", toolCheckValue("health", tokenPrincipal, tokenPrincipal, "person"))
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit keeping an unknown tool: status %d, want 303", tok.ID, rec.Code)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal, Write: true,
		Tools: []store.ToolAccess{{Name: "gone", Write: true}, {Name: "person"}},
	}})
}

func TestEditKeepsStoredToolsWhenProviderOffersNone(t *testing.T) {
	fx := newToolTokensFixture(t, tokensToolProvider{name: "health"})
	grant := grantValue("health", tokenPrincipal, tokenPrincipal)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal,
		Tools: []store.ToolAccess{{Name: "person"}},
	})

	page := fx.editPage(t, tok.ID)
	if !strings.Contains(page, "Kept as they are:") {
		t.Fatal("the edit page does not list the stored tool of a provider that now offers none")
	}

	form := fx.editForm(t, tok.ID, []string{grant}, nil)
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit with a provider that offers no tools: status %d, want 303", tok.ID, rec.Code)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal,
		Tools: []store.ToolAccess{{Name: "person"}},
	}})
}

func TestTokensPageShowsTools(t *testing.T) {
	fx := newToolTokensFixture(t, healthProvider())
	seedToken(t, fx.store, "limited", store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal,
		Tools: []store.ToolAccess{{Name: "person"}, {Name: "tax_debt"}},
	})
	seedToken(t, fx.store, "writing", store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild,
		Tools: []store.ToolAccess{{Name: "pay", Write: true}},
	})
	seedToken(t, fx.store, "unlimited", store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal, Write: true,
	})

	page := fx.getTokens(t)
	limitedRow := tokenRow(t, page, "limited")
	if !strings.Contains(limitedRow, `<span class="svc">health: person, tax_debt</span>`) {
		t.Error("the row of a limited grant does not list its tools after the service")
	}
	writingRow := tokenRow(t, page, "writing")
	if !strings.Contains(writingRow, `<span class="svc write">health: pay · write</span>`) {
		t.Error("the row of a limited writing grant does not mark the service write")
	}
	unlimitedRow := tokenRow(t, page, "unlimited")
	if !hasGrant(unlimitedRow, "Mari Tamm", "you", "health", "write") {
		t.Error("the row of an unlimited grant no longer shows the service with read and write")
	}
}

func TestToolFormEscapes(t *testing.T) {
	provider := tokensToolProvider{name: "health", tools: []service.Tool{{
		Name: "person", Description: "Reads <b>data</b>. More text follows.",
	}}}
	fx := newToolTokensFixture(t, provider)

	page := fx.getTokens(t)
	if strings.Contains(page, "<b>data</b>") {
		t.Error("the tools block shows a tool description unescaped")
	}
	if !strings.Contains(page, "Reads &lt;b&gt;data&lt;/b&gt;.") {
		t.Error("the tools block does not carry the escaped first sentence of the description")
	}
}

func TestNoServicesNoToolRows(t *testing.T) {
	fx := newTokensFixture(t)
	grant := grantValue("health", tokenPrincipal, tokenPrincipal)

	page := fx.getTokens(t)
	for _, want := range []string{`name="alltools"`, `<details class="pick-tools"`, `name="tool"`} {
		if strings.Contains(page, want) {
			t.Errorf("the E10 form without service providers contains %q", want)
		}
	}

	rec := fx.createToken(t, tokenLabel, grant)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /tokens without service providers: status %d, want 200", rec.Code)
	}
	tok, err := fx.store.FindToken(tara.HashAgentToken(tokenFromPage(t, body(t, rec))))
	if err != nil {
		t.Fatalf("FindToken with the hash of the created token: %v", err)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal,
	}})
}

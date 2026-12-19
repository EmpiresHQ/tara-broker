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
// page, the form's shown digest, the label and the chosen rule values.
func (fx *servicesFixture) tokensForm(t *testing.T, label string, grants ...string) url.Values {
	t.Helper()
	page := fx.getTokens(t)
	form := url.Values{
		"csrf":  {csrfOfPage(t, page)},
		"shown": {shownField(t, page)},
		"label": {label},
	}
	for _, g := range grants {
		form.Add("grant", g)
	}
	return form
}

// ruleValue is a symbolic selector rule form value of one service.
func ruleValue(service, selector string) string {
	return grantRuleValue(service, selector, 0)
}

// toolRuleValue is a tool checkbox value of one rule.
func toolRuleValue(rule, tool string) string {
	return rule + grantSeparator + tool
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

// createToken posts one creation form as a browser does: every chosen scope
// with its default ticked All tools box, and returns the response.
func (fx *servicesFixture) createToken(t *testing.T, label string, grants ...string) *httptest.ResponseRecorder {
	t.Helper()
	form := fx.tokensForm(t, label, grants...)
	for _, g := range grants {
		form.Add("alltools", g)
	}
	return fx.send(t, http.MethodPost, "/tokens", form)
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

	rec := fx.createToken(t, tokenLabel, ruleValue("health", store.GrantSelf))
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
	if !strings.Contains(page, ruleSelfLabel) || !strings.Contains(page, grantSelfScope) {
		t.Error("the created page does not show the saved self rule and its scope")
	}

	// The token string is shown once and never again: the list page has the
	// label and the rules, but not the token.
	list := fx.getTokens(t)
	if strings.Contains(list, token) {
		t.Error("the tokens page shows the token string; it must never be shown again")
	}

	// The rule of the row, and only the row: the creation form below the
	// table offers the same choice value, so an assertion on a value would not
	// prove the row is right.
	row := tokenRow(t, list, tokenLabel)
	if !strings.Contains(row, ruleSelfLabel) || !strings.Contains(row, grantSelfScope) {
		t.Error("the token's row does not show its saved rule label and scope")
	}
	if !strings.Contains(row, `class="rule-state `) {
		t.Error("the token's row does not label the rule active or dormant")
	}
	if !strings.Contains(row, testStart.Local().Format(timeLayout)) {
		t.Error("the token's row does not show when it was created")
	}
}

func TestCreatedTokenIsFindable(t *testing.T) {
	fx := newTokensFixture(t)

	rec := fx.createToken(t, tokenLabel, ruleValue("health", store.GrantSelf))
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
	g := grants[0]
	if g.Service != "health" || g.Selector != store.GrantSelf || g.PrincipalID != "" || g.ActorID != "" ||
		g.PersonID != 0 || g.OwnerID != 0 || g.Write || g.Tools != nil {
		t.Error("the token's grant is not the self rule that was chosen")
	}
}

func TestCreateWritesAuditInSameTransaction(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	fx := openTokensFixture(t, stateDir)

	if rec := fx.createToken(t, tokenLabel, ruleValue("health", store.GrantSelf)); rec.Code != http.StatusOK {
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
		fx.tokensForm(t, "second", grantRuleValue("health", store.GrantPerson, 999)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens with an unknown person reference: status %d, want 400", rec.Code)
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

	thirdForm := fx.tokensForm(t, "third", ruleValue("health", store.GrantSelf))
	thirdForm.Add("alltools", ruleValue("health", store.GrantSelf))
	rec = fx.send(t, http.MethodPost, "/tokens", thirdForm)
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

// TestCreateRejectsUnknownActor covers the forged and malformed rule values a
// submission can send to the creation form.
func TestCreateRejectsUnknownActor(t *testing.T) {
	fx := newTokensFixture(t)

	rec := fx.createToken(t, tokenLabel, grantRuleValue("health", store.GrantPerson, 999))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens with a forged person reference: status %d, want 400", rec.Code)
	}
	if page := body(t, rec); !strings.Contains(page, unknownPersonText) {
		t.Errorf("the answer of a forged person reference does not say %q", unknownPersonText)
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after a forged person reference, want 0", n)
	}

	// A rule value that is not a declared scope is refused as a whole, not read
	// as the parts that happen to be there.
	cases := []struct {
		name, value, want string
	}{
		{"old exact triple", grantValue("health", tokenPrincipal, tokenPrincipal), malformedRuleText},
		{"one part", "health", malformedRuleText},
		{"extra part", ruleValue("health", store.GrantSelf) + "|extra", malformedRuleText},
		{"empty parts", "||", malformedRuleText},
		{"unknown service", "bogus|" + store.GrantSelf, unknownServiceText},
		{"unknown selector", "health|owner", malformedRuleText},
		{"non-canonical person", "health|person|0" + strconv.FormatInt(1, 10), malformedRuleText},
	}
	for _, tc := range cases {
		rec := fx.createToken(t, tokenLabel, tc.value)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST /tokens with %s: status %d, want 400", tc.name, rec.Code)
			continue
		}
		if page := body(t, rec); !strings.Contains(page, tc.want) {
			t.Errorf("the answer for %s does not say %q", tc.name, tc.want)
		}
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after malformed rules, want 0", n)
	}
}

// TestCreateTokenAcrossStateChanges covers E19-T8e: the creation form saves a
// selector rule even when the service's connection state changes while the
// owner has the form open.
func TestCreateTokenAcrossStateChanges(t *testing.T) {
	fx := newTokensFixture(t)
	self := ruleValue("health", store.GrantSelf)
	page := fx.getTokens(t)
	form := url.Values{
		"csrf":     {csrfOfPage(t, page)},
		"shown":    {shownField(t, page)},
		"label":    {tokenLabel},
		"grant":    {self},
		"alltools": {self},
	}
	fx.broker.SetStatus(tara.Status{Service: "health", Title: "Terviseportaal", State: tara.StateNotConnected, Reason: "expired"})
	rec := fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /tokens after a state change: status %d, want 200", rec.Code)
	}
	if n := tokenCount(t, fx.store); n != 1 {
		t.Fatalf("the store holds %d tokens after a save across a state change, want 1", n)
	}
	tok, err := fx.store.FindToken(tara.HashAgentToken(tokenFromPage(t, body(t, rec))))
	if err != nil {
		t.Fatalf("FindToken: %v", err)
	}
	grants, err := fx.store.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	if len(grants) != 1 || grants[0].Service != "health" || grants[0].Selector != store.GrantSelf || grants[0].Tools != nil {
		t.Error("the saved rule is not the all-tools self rule that was chosen")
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

// TestPostTokensStalePrincipalWinsOverFailedReads covers E19-T8e: a creation
// submission built from an older page whose registry choices changed is refused
// as stale and writes no token.
func TestPostTokensStalePrincipalWinsOverFailedReads(t *testing.T) {
	fx := newTokensFixture(t)
	self := ruleValue("health", store.GrantSelf)
	page := fx.getTokens(t)
	form := url.Values{
		"csrf":     {csrfOfPage(t, page)},
		"shown":    {shownField(t, page)},
		"label":    {tokenLabel},
		"grant":    {self},
		"alltools": {self},
	}
	if err := fx.store.SaveLogin(store.Principal{ID: grantFormOwnerCode, Name: "MARI TAMM"}, store.Session{
		Service: "eesti-seed", UserAgent: "test-agent",
		ExpiresAt: testStart.Add(time.Hour).Unix(), RefreshedAt: testStart.Unix(), CreatedAt: testStart.Unix(),
		LoginPerson: true,
	}); err != nil {
		t.Fatalf("seeding a known identity: %v", err)
	}
	rec := fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens from a stale form: status %d, want 400", rec.Code)
	}
	if got := body(t, rec); !strings.Contains(got, staleRuleFormText) {
		t.Errorf("the answer of a stale creation does not say %q", staleRuleFormText)
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after a stale creation, want 0", n)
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

			rec := fx.createToken(t, tc.label, ruleValue("health", store.GrantSelf))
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

	rec := fx.createToken(t, tokenLabel, ruleValue("health", store.GrantSelf))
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

	rec := fx.createToken(t, tokenLabel, ruleValue("health", store.GrantSelf))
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

// TestTokensPageForm covers E19-T8e: the creation form offers both symbolic
// scopes and every known registry person on every catalog service, whatever the
// service's connection state, and never tells the owner to connect it first.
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
	ownerID := seedGrantOwner(t, fx.store, "eesti", grantFormOwnerCode, "MARI TAMM", testStart.Unix())
	childID := seedGrantChild(t, fx.store, "eesti", grantFormOwnerCode, grantFormChildCode, "Jaan Tamm", testStart.Unix())

	page := fx.getTokens(t)
	for _, want := range []string{
		`name="label"`,
		`name="grant" value="` + ruleValue("health", store.GrantSelf) + `"`,
		`name="grant" value="` + ruleValue("health", store.GrantAllRepresented) + `"`,
		`name="grant" value="` + ruleValue("emta", store.GrantSelf) + `"`,
		`name="grant" value="` + grantRuleValue("health", store.GrantPerson, childID) + `"`,
		`name="grant" value="` + grantRuleValue("emta", store.GrantPerson, ownerID) + `"`,
		"Jaan Tamm",
		"e-MTA",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the creation form does not contain %q", want)
		}
	}
	if strings.Contains(page, "Connect this service first") {
		t.Error("the creation form still tells the owner to connect a service first")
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
			g.Selector == w.Selector && g.PersonID == w.PersonID && g.OwnerID == w.OwnerID &&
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

	readValue := ruleValue("health", store.GrantSelf)
	writeValue := ruleValue("health", store.GrantAllRepresented)

	// The creation form offers a write checkbox beside every scope choice,
	// with the same value as its grant checkbox.
	page := fx.getTokens(t)
	for _, value := range []string{readValue, writeValue} {
		found, checked := checkboxIn(t, page, "write", value)
		if !found {
			t.Errorf("the creation form has no write checkbox for the scope %q", value)
		}
		if checked {
			t.Error("a fresh creation form has a write checkbox ticked")
		}
	}

	form := fx.tokensForm(t, tokenLabel, readValue, writeValue)
	form.Add("alltools", readValue)
	form.Add("alltools", writeValue)
	form.Add("write", writeValue)
	rec := fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /tokens with a write rule: status %d, want 200", rec.Code)
	}
	created := body(t, rec)
	if !strings.Contains(created, ruleSelfLabel) || !strings.Contains(created, grantSelfScope) {
		t.Error("the created page does not show the saved read rule and its scope")
	}
	if !strings.Contains(created, ruleAllRepresentedLabel) || !strings.Contains(created, `class="svc write">health · write</span>`) {
		t.Error("the created page does not show the saved write rule with its scope and write access")
	}

	token := tokenFromPage(t, created)
	tok, err := fx.store.FindToken(tara.HashAgentToken(token))
	if err != nil {
		t.Fatalf("FindToken with the hash of the created token: %v", err)
	}
	grants, err := fx.store.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	if len(grants) != 2 {
		t.Fatalf("the token has %d rules, want 2", len(grants))
	}
	for _, g := range grants {
		if g.Service != "health" || g.PrincipalID != "" || g.ActorID != "" || g.PersonID != 0 || g.OwnerID != 0 || g.Tools != nil {
			t.Error("a created rule does not carry the exact symbolic all-tools shape")
		}
		switch g.Selector {
		case store.GrantSelf:
			if g.Write {
				t.Error("the self rule carries a write flag that was not submitted")
			}
		case store.GrantAllRepresented:
			if !g.Write {
				t.Error("the all-represented rule lost the submitted write flag")
			}
		default:
			t.Error("the token carries a rule with an unexpected selector")
		}
	}
}

func TestCreateTokenWriteWithoutGrant(t *testing.T) {
	fx := newTokensFixture(t)
	chosen := ruleValue("health", store.GrantSelf)
	unchosen := ruleValue("health", store.GrantAllRepresented)

	// A write checkbox for a scope whose grant checkbox is not ticked.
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
	formPage := fx.getTokens(t)
	form = url.Values{
		"csrf":  {csrfOfPage(t, formPage)},
		"shown": {shownField(t, formPage)},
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
	ownerID := seedGrantOwner(t, fx.store, "eesti", grantFormOwnerCode, "MARI TAMM", testStart.Unix())
	childID := seedGrantChild(t, fx.store, "eesti", grantFormOwnerCode, grantFormChildCode, "Jaan Tamm", testStart.Unix())
	otherChildID := seedGrantChild(t, fx.store, "eesti", grantFormOwnerCode, grantFormOtherCode, "Koidu Tamm", testStart.Unix())

	selfVal := ruleValue("health", store.GrantSelf)
	allVal := ruleValue("health", store.GrantAllRepresented)
	childVal := grantRuleValue("health", store.GrantPerson, childID)
	otherVal := grantRuleValue("health", store.GrantPerson, otherChildID)
	tok, _ := seedToken(t, fx.store, tokenLabel,
		store.Grant{Service: "health", Selector: store.GrantSelf, OwnerID: ownerID},
		store.Grant{Service: "health", Selector: store.GrantPerson, PersonID: childID, OwnerID: ownerID, Write: true},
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
		t.Error("the edit page lists kept grants although the token has only selector rules")
	}

	cases := []struct {
		field   string
		value   string
		checked bool
	}{
		{"grant", selfVal, true},
		{"write", selfVal, false},
		{"grant", childVal, true},
		{"write", childVal, true},
		{"grant", allVal, false},
		{"write", allVal, false},
		{"grant", otherVal, false},
		{"write", otherVal, false},
	}
	for _, tc := range cases {
		found, checked := checkboxIn(t, page, tc.field, tc.value)
		if !found {
			t.Errorf("the edit page has no %s checkbox for the scope %q", tc.field, tc.value)
			continue
		}
		if checked != tc.checked {
			t.Errorf("the %s checkbox for the scope %q is ticked %v, want %v",
				tc.field, tc.value, checked, tc.checked)
		}
	}
	// The All tools box is ticked for an unlimited stored rule and the named
	// person's label carries the prettified name and code, never in the value.
	if found, checked := checkboxIn(t, page, "alltools", selfVal); !found || !checked {
		t.Error("the edit page's All tools box for an unlimited rule is missing or unticked")
	}
	if !strings.Contains(page, "Jaan Tamm") || !strings.Contains(page, grantFormChildCode) {
		t.Error("the edit page does not label the known person with name and code")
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
	selfVal := ruleValue("health", store.GrantSelf)
	allVal := ruleValue("health", store.GrantAllRepresented)
	tok, hash := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", Selector: store.GrantSelf,
	})

	// The edit page never shows the token string; the CSRF token comes from it.
	page := fx.editPage(t, tok.ID)
	if tokenPattern.MatchString(page) {
		t.Error("the edit page shows an agent token string; an edit must never show one")
	}

	form := url.Values{
		"csrf":     {csrfOfPage(t, page)},
		"shown":    {shownField(t, page)},
		"grant":    {allVal},
		"alltools": {allVal},
	}
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit: status %d, want 303", tok.ID, rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/tokens" {
		t.Errorf("POST /tokens/%d/edit: Location %q, want /tokens", tok.ID, loc)
	}

	// The store holds exactly the new rule: the old self rule is gone, the new
	// one is read-only and unlimited.
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", Selector: store.GrantAllRepresented},
	})
	if selfVal == allVal {
		t.Fatal("the two symbolic choices have the same form value")
	}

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
	selfVal := ruleValue("health", store.GrantSelf)
	allVal := ruleValue("health", store.GrantAllRepresented)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", Selector: store.GrantAllRepresented,
	})

	// A write checkbox without the grant of that scope is refused with the
	// creation form's sentence, and changes nothing.
	form := fx.editForm(t, tok.ID, []string{allVal}, []string{selfVal})
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens/%d/edit with a write without its grant: status %d, want 400", tok.ID, rec.Code)
	}
	if page := body(t, rec); !strings.Contains(page, "Write access needs the identity to be chosen too.") {
		t.Error("the refused edit does not carry the sentence of a write without a grant")
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", Selector: store.GrantAllRepresented},
	})

	// Ticking the write checkbox gives the unlimited rule write access.
	page := fx.editPage(t, tok.ID)
	form = url.Values{
		"csrf":     {csrfOfPage(t, page)},
		"shown":    {shownField(t, page)},
		"grant":    {allVal},
		"alltools": {allVal},
		"write":    {allVal},
	}
	if rec := fx.postEdit(t, tok.ID, form); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit with write ticked: status %d, want 303", tok.ID, rec.Code)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", Selector: store.GrantAllRepresented, Write: true},
	})

	// Unticking it takes write access away again.
	page = fx.editPage(t, tok.ID)
	form = url.Values{
		"csrf":     {csrfOfPage(t, page)},
		"shown":    {shownField(t, page)},
		"grant":    {allVal},
		"alltools": {allVal},
	}
	if rec := fx.postEdit(t, tok.ID, form); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit with write unticked: status %d, want 303", tok.ID, rec.Code)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", Selector: store.GrantAllRepresented},
	})
}

func TestEditTokenKeepsHiddenGrants(t *testing.T) {
	fx := hiddenGrantsFixture(t)

	hiddenOther := store.Grant{Service: "health", PrincipalID: "actor-kadri", ActorID: tokenChild}
	hiddenOff := store.Grant{Service: "emta", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal}
	tok, _ := seedToken(t, fx.store, tokenLabel, hiddenOther, hiddenOff)

	// The edit page lists the legacy exact grants it cannot show under
	// "Kept as they are:".
	page := fx.editPage(t, tok.ID)
	if !strings.Contains(page, "Kept as they are:") {
		t.Error("the edit page does not list the legacy grants it cannot show")
	}
	for _, want := range []struct{ actor, service string }{{"actor-mari", "emta"}, {"actor-jaan", "health"}} {
		if !hasGrant(page, want.actor, "", want.service, "read") {
			t.Errorf("the kept grants do not show %s in %s, read", want.actor, want.service)
		}
	}

	// An edit adds a selector rule and leaves both hidden legacy grants
	// unchanged.
	selfVal := ruleValue("health", store.GrantSelf)
	form := url.Values{
		"csrf":     {csrfOfPage(t, page)},
		"shown":    {shownField(t, page)},
		"grant":    {selfVal},
		"alltools": {selfVal},
	}
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit: status %d, want 303", tok.ID, rec.Code)
	}

	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "emta", PrincipalID: tokenPrincipal, ActorID: tokenPrincipal},
		{Service: "health", Selector: store.GrantSelf},
		{Service: "health", PrincipalID: "actor-kadri", ActorID: tokenChild},
	})
}

func TestEditTokenAllowsEmpty(t *testing.T) {
	fx := newTokensFixture(t)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", Selector: store.GrantSelf,
	})

	form := fx.editForm(t, tok.ID, nil, nil)
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit with no scope chosen: status %d, want 303", tok.ID, rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/tokens" {
		t.Errorf("POST /tokens/%d/edit with no scope chosen: Location %q, want /tokens", tok.ID, loc)
	}
	wantGrants(t, fx.store, tok.ID, nil)

	// The page of a token with no grants still renders, with no box ticked.
	page := fx.editPage(t, tok.ID)
	found, checked := checkboxIn(t, page, "grant", ruleValue("health", store.GrantSelf))
	if !found || checked {
		t.Error("the edit page of a token with no grants has the scope box ticked or missing")
	}
}

func TestEditTokenNeedsCSRF(t *testing.T) {
	fx := newTokensFixture(t)
	selfVal := ruleValue("health", store.GrantSelf)
	allVal := ruleValue("health", store.GrantAllRepresented)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", Selector: store.GrantSelf,
	})

	// A request with the session's CSRF token changes the rules, so the route
	// is reachable and the refusals below are the CSRF check's own.
	good := fx.editForm(t, tok.ID, []string{allVal}, nil)
	good.Add("alltools", allVal)
	if rec := fx.postEdit(t, tok.ID, good); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit with a valid CSRF token: status %d, want 303", tok.ID, rec.Code)
	}
	rowsBefore := len(auditRows(t, fx.store))

	// Without the CSRF field.
	if rec := fx.postEdit(t, tok.ID, url.Values{"grant": {selfVal}}); rec.Code != http.StatusForbidden {
		t.Errorf("POST /tokens/%d/edit without a CSRF token: status %d, want 403", tok.ID, rec.Code)
	}
	// With a CSRF token that is not the session's.
	wrong := url.Values{"csrf": {"not-the-session-token"}, "grant": {selfVal}}
	if rec := fx.postEdit(t, tok.ID, wrong); rec.Code != http.StatusForbidden {
		t.Errorf("POST /tokens/%d/edit with a wrong CSRF token: status %d, want 403", tok.ID, rec.Code)
	}

	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", Selector: store.GrantAllRepresented},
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

// TestEditTokenKeepsGrantOfDisconnectedService: a disconnected service keeps
// its cached identities, but the selector form does not show a legacy exact
// grant. The legacy grant is listed as kept, an old exact-form value is refused
// as malformed, and an empty edit leaves the legacy grant unchanged.
func TestEditTokenKeepsGrantOfDisconnectedService(t *testing.T) {
	fx := newTokensFixture(t)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild, Write: true,
	})

	fx.broker.SetStatus(tara.Status{
		Service: "health", Title: "Terviseportaal", State: tara.StateNotConnected, Reason: "expired",
		Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
	})

	page := fx.editPage(t, tok.ID)
	if strings.Contains(page, `value="`+grantValue("health", tokenPrincipal, tokenChild)+`"`) {
		t.Error("the edit form offers the obsolete exact-triple checkbox value")
	}
	if !strings.Contains(page, "Kept as they are:") {
		t.Error("the edit page does not list the legacy grant of the disconnected service as kept")
	}
	if !hasGrant(page, "Jaan Tamm", "child", "health", "write") {
		t.Error("the kept legacy grant is not shown with its write access")
	}

	// A legacy exact-form value is refused as malformed, and nothing changes.
	form := url.Values{
		"csrf":  {csrfOfPage(t, page)},
		"shown": {shownField(t, page)},
		"grant": {grantValue("health", tokenPrincipal, tokenChild)},
	}
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens/%d/edit with a legacy exact value: status %d, want 400", tok.ID, rec.Code)
	}
	if got := body(t, rec); !strings.Contains(got, malformedRuleText) {
		t.Errorf("the refused legacy exact value does not say %q", malformedRuleText)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild, Write: true},
	})

	// An empty edit leaves the legacy grant, write flag included, unchanged.
	rec = fx.postEdit(t, tok.ID, url.Values{
		"csrf":  {csrfOfPage(t, page)},
		"shown": {shownField(t, page)},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit with no scope chosen: status %d, want 303", tok.ID, rec.Code)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", PrincipalID: tokenPrincipal, ActorID: tokenChild, Write: true},
	})
}

// TestEditTokenStaleRuleForm covers E19-T8e: an edit submission built from an
// older page than the token's saved rules is refused, writes no audit row and
// changes nothing.
func TestEditTokenStaleRuleForm(t *testing.T) {
	fx := newTokensFixture(t)
	selfVal := ruleValue("health", store.GrantSelf)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", Selector: store.GrantSelf,
	})
	page := fx.editPage(t, tok.ID)
	shown := shownField(t, page)
	csrf := csrfOfPage(t, page)
	rowsBefore := len(auditRows(t, fx.store))

	// The token's saved rules change after the page was rendered.
	current, err := fx.store.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	updated := append(append([]store.Grant(nil), current...), store.Grant{
		Service: "health", Selector: store.GrantAllRepresented,
	})
	if err := fx.store.ReplaceGrants(tok.ID, updated, testStart.Unix(), nil); err != nil {
		t.Fatalf("ReplaceGrants: %v", err)
	}

	// The old page submits only the self rule, which would delete the newer
	// all-represented rule if it were applied.
	form := url.Values{
		"csrf":     {csrf},
		"shown":    {shown},
		"grant":    {selfVal},
		"alltools": {selfVal},
	}
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens/%d/edit from a stale rule page: status %d, want 400", tok.ID, rec.Code)
	}
	if got := body(t, rec); !strings.Contains(got, staleRuleFormText) {
		t.Errorf("the refused stale edit does not say %q", staleRuleFormText)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", Selector: store.GrantAllRepresented},
		{Service: "health", Selector: store.GrantSelf},
	})
	assertNoEditAudit(t, fx.store, rowsBefore)

	// A submission without the shown digest, or with it twice, is refused too.
	currentPage := fx.editPage(t, tok.ID)
	csrf = csrfOfPage(t, currentPage)
	shown = shownField(t, currentPage)
	noShown := url.Values{
		"csrf":     {csrf},
		"grant":    {selfVal},
		"alltools": {selfVal},
	}
	if rec := fx.postEdit(t, tok.ID, noShown); rec.Code != http.StatusBadRequest {
		t.Errorf("POST /tokens/%d/edit without the shown digest: status %d, want 400", tok.ID, rec.Code)
	}
	twice := url.Values{
		"csrf":     {csrf},
		"shown":    {shown, shown},
		"grant":    {selfVal},
		"alltools": {selfVal},
	}
	if rec := fx.postEdit(t, tok.ID, twice); rec.Code != http.StatusBadRequest {
		t.Errorf("POST /tokens/%d/edit with two shown digests: status %d, want 400", tok.ID, rec.Code)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", Selector: store.GrantAllRepresented},
		{Service: "health", Selector: store.GrantSelf},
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

func TestCreateTokenAllToolsByDefault(t *testing.T) {
	fx := newToolTokensFixture(t, healthProvider())
	grant := ruleValue("health", store.GrantSelf)

	page := fx.getTokens(t)
	found, checked := checkboxIn(t, page, "alltools", grant)
	if !found || !checked {
		t.Fatal("the creation form's All tools checkbox is missing or not ticked by default")
	}
	for _, name := range []string{"person", "tax_debt", "pay"} {
		if found, checked := checkboxIn(t, page, "tool", toolRuleValue(grant, name)); !found || checked {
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
		Service: "health", Selector: store.GrantSelf,
	}})
}

func TestCreateTokenWithToolList(t *testing.T) {
	fx := newToolTokensFixture(t, healthProvider())
	grant := ruleValue("health", store.GrantAllRepresented)

	form := fx.tokensForm(t, tokenLabel, grant)
	form.Add("tool", toolRuleValue(grant, "person"))
	pay := toolRuleValue(grant, "pay")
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
		Service: "health", Selector: store.GrantAllRepresented, Write: true,
		Tools: []store.ToolAccess{{Name: "pay", Write: true}, {Name: "person"}},
	}})
}

func TestCreateTokenNoToolChosen(t *testing.T) {
	fx := newToolTokensFixture(t, healthProvider())
	grant := ruleValue("health", store.GrantSelf)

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
	grant := ruleValue("health", store.GrantSelf)

	form := fx.tokensForm(t, tokenLabel, grant)
	form.Add("tool", toolRuleValue(grant, "ghost"))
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
	grant := ruleValue("health", store.GrantSelf)

	form := fx.tokensForm(t, tokenLabel, grant)
	person := toolRuleValue(grant, "person")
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
	grant := ruleValue("health", store.GrantSelf)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", Selector: store.GrantSelf,
		Tools: []store.ToolAccess{{Name: "pay", Write: true}, {Name: "person"}},
	})

	page := fx.editPage(t, tok.ID)
	if found, checked := checkboxIn(t, page, "alltools", grant); !found || checked {
		t.Error("the edit page's All tools checkbox is missing or ticked for a limited rule")
	}
	if !strings.Contains(page, "2 tools") {
		t.Error("the tools summary does not say 2 tools for the two stored tools")
	}
	for _, tc := range []struct {
		value   string
		checked bool
	}{
		{toolRuleValue(grant, "person"), true},
		{toolRuleValue(grant, "tax_debt"), false},
		{toolRuleValue(grant, "pay"), true},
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
	pay := toolRuleValue(grant, "pay")
	if found, checked := checkboxIn(t, page, "toolwrite", pay); !found || !checked {
		t.Error("the edit page's write checkbox for the stored writing tool is missing or not ticked")
	}
	person := toolRuleValue(grant, "person")
	if found, _ := checkboxIn(t, page, "toolwrite", person); found {
		t.Error("the edit page offers a write checkbox for a read tool")
	}
}

func TestEditChangesToolList(t *testing.T) {
	fx := newToolTokensFixture(t, healthProvider())
	grant := ruleValue("health", store.GrantSelf)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", Selector: store.GrantSelf,
		Tools: []store.ToolAccess{{Name: "person"}},
	})

	form := fx.editForm(t, tok.ID, []string{grant}, nil)
	form.Add("tool", toolRuleValue(grant, "tax_debt"))
	pay := toolRuleValue(grant, "pay")
	form.Add("tool", pay)
	form.Add("toolwrite", pay)
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit with a new tool list: status %d, want 303", tok.ID, rec.Code)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{{
		Service: "health", Selector: store.GrantSelf, Write: true,
		Tools: []store.ToolAccess{{Name: "pay", Write: true}, {Name: "tax_debt"}},
	}})
}

func TestEditKeepsUnknownStoredTool(t *testing.T) {
	fx := newToolTokensFixture(t, healthProvider())
	grant := ruleValue("health", store.GrantSelf)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", Selector: store.GrantSelf, Write: true,
		Tools: []store.ToolAccess{{Name: "gone", Write: true}, {Name: "person"}},
	})

	page := fx.editPage(t, tok.ID)
	gone := toolRuleValue(grant, "gone")
	if found, checked := checkboxIn(t, page, "tool", gone); !found || !checked {
		t.Error("the edit page does not show the stored tool the service no longer has as checked")
	}
	if found, checked := checkboxIn(t, page, "toolwrite", gone); !found || !checked {
		t.Error("the edit page does not show the write box of the stored unknown writing tool")
	}
	if !strings.Contains(page, "2 tools") {
		t.Error("the tools summary does not count the stored tool the service no longer declares")
	}

	form := fx.editForm(t, tok.ID, []string{grant}, nil)
	form.Add("tool", toolRuleValue(grant, "person"))
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit keeping an unknown tool: status %d, want 303", tok.ID, rec.Code)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{{
		Service: "health", Selector: store.GrantSelf, Write: true,
		Tools: []store.ToolAccess{{Name: "gone", Write: true}, {Name: "person"}},
	}})
}

func TestEditKeepsStoredToolsWhenProviderOffersNone(t *testing.T) {
	fx := newToolTokensFixture(t, tokensToolProvider{name: "health"})
	grant := ruleValue("health", store.GrantSelf)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", Selector: store.GrantSelf,
		Tools: []store.ToolAccess{{Name: "person"}},
	})

	page := fx.editPage(t, tok.ID)
	person := toolRuleValue(grant, "person")
	if found, checked := checkboxIn(t, page, "tool", person); !found || !checked {
		t.Fatal("the edit page does not show the stored limited tool of a provider that now offers none")
	}

	form := fx.editForm(t, tok.ID, []string{grant}, nil)
	rec := fx.postEdit(t, tok.ID, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit with a provider that offers no tools: status %d, want 303", tok.ID, rec.Code)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{{
		Service: "health", Selector: store.GrantSelf,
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
	grant := ruleValue("health", store.GrantSelf)

	page := fx.getTokens(t)
	for _, notWant := range []string{`<details class="pick-tools"`, `name="tool"`, `class="pick-tool"`} {
		if strings.Contains(page, notWant) {
			t.Errorf("the E10 form without service providers contains %q", notWant)
		}
	}
	if !strings.Contains(page, `name="alltools" value="`+grant+`"`) {
		t.Error("the form without service providers does not offer the All tools box for its E10 scope")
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
		Service: "health", Selector: store.GrantSelf,
	}})
}

// openTokensFixtureWithServices opens the store in stateDir over the broker and
// providers given, with the admin logged in. It is used to reopen a store with a
// different catalog, as the removed and re-added service options test does.
func openTokensFixtureWithServices(t *testing.T, stateDir string, broker *taratest.FakeBroker, providers []service.Provider) *servicesFixture {
	t.Helper()
	s, err := store.Open(stateDir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.SetAdminHash(testAdminHash, testStart.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash: %v", err)
	}
	fx := &servicesFixture{clock: fakeportal.NewFakeClock(testStart), broker: broker}
	fx.attachDashboardWithServices(t, s, providers)
	return fx
}

// TestNoConnectFirstText covers E19-T8e: the new token form and the edit form
// no longer tell the owner to connect a service first; every catalog service is
// selectable whatever its state.
func TestNoConnectFirstText(t *testing.T) {
	fx := hiddenGrantsFixture(t)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", Selector: store.GrantSelf,
	})
	for _, page := range []struct {
		name string
		text string
	}{
		{"tokens page", fx.getTokens(t)},
		{"edit page", fx.editPage(t, tok.ID)},
	} {
		if strings.Contains(page.text, "Connect this service first") {
			t.Errorf("the %s still tells the owner to connect a service first", page.name)
		}
		want := `name="grant" value="` + grantRuleValue("emta", store.GrantSelf, 0) + `"`
		if !strings.Contains(page.text, want) {
			t.Errorf("the %s does not offer the disconnected service's self scope", page.name)
		}
	}
}

// TestAllRepresentedGrantUI covers E19-T8e: both symbolic choices can be saved
// without any enrolled person, the future-represented scope is displayed and a
// saved rule with no owner yet is labelled dormant.
func TestAllRepresentedGrantUI(t *testing.T) {
	fx := newTokensFixture(t)
	if err := fx.store.SetServiceEnabled("health", true, nil); err != nil {
		t.Fatalf("SetServiceEnabled: %v", err)
	}

	page := fx.getTokens(t)
	for _, want := range []string{
		"including people added later",
		"Excludes the owner, organizations, and removed or refused actors",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the tokens page does not show the represented-people scope text %q", want)
		}
	}
	selfValue := grantRuleValue("health", store.GrantSelf, 0)
	allValue := grantRuleValue("health", store.GrantAllRepresented, 0)
	for _, value := range []string{selfValue, allValue} {
		if !strings.Contains(page, `name="grant" value="`+value+`"`) {
			t.Errorf("the creation form does not offer the scope %q", value)
		}
	}

	form := url.Values{
		"csrf":     {csrfOfPage(t, page)},
		"label":    {tokenLabel},
		"shown":    {shownField(t, page)},
		"grant":    {selfValue, allValue},
		"alltools": {selfValue, allValue},
		"write":    {allValue},
	}
	rec := fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /tokens with both symbolic choices: status %d, want 200", rec.Code)
	}
	created := body(t, rec)
	tok, err := fx.store.FindToken(tara.HashAgentToken(tokenFromPage(t, created)))
	if err != nil {
		t.Fatalf("FindToken: %v", err)
	}
	grants, err := fx.store.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	if len(grants) != 2 {
		t.Fatalf("the token has %d grants, want 2", len(grants))
	}
	for _, g := range grants {
		if g.Service != "health" || g.PrincipalID != "" || g.ActorID != "" || g.PersonID != 0 || g.OwnerID != 0 || g.Tools != nil {
			t.Errorf("a symbolic rule does not carry the exact symbolic shape for service %q", g.Service)
		}
	}
	bySelector := map[string]store.Grant{}
	for _, g := range grants {
		bySelector[g.Selector] = g
	}
	if bySelector[store.GrantSelf].Write {
		t.Error("the self rule carries a write flag that was not submitted")
	}
	all, ok := bySelector[store.GrantAllRepresented]
	if !ok || !all.Write {
		t.Error("the all-represented rule is missing or does not carry the submitted write flag")
	}

	list := fx.getTokens(t)
	row := tokenRow(t, list, tokenLabel)
	for _, want := range []string{
		"Dormant: " + dormantUnboundOwner,
		"including people added later",
	} {
		if !strings.Contains(row, want) {
			t.Errorf("the token row does not show %q", want)
		}
	}
}

// TestDormantEditPreservesLimits covers E19-T8e: a saved limited rule shows its
// exact tool limits and dormant label, and removing then re-adding a service
// option from the catalog never loses the saved configuration.
func TestDormantEditPreservesLimits(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	healthTools := []service.Tool{
		{Name: "person", Description: "Reads one person."},
		{Name: "pay", Description: "Pays a bill.", Write: true},
	}
	finesTools := []service.Tool{
		{Name: "fine", Description: "Reads one fine."},
		{Name: "confirm", Description: "Confirms one fine.", Write: true},
	}
	healthProv := tokensToolProvider{name: "health", tools: healthTools}
	finesProv := tokensToolProvider{name: "fines", tools: finesTools}

	brokerWith := func(withFines bool) *taratest.FakeBroker {
		services := []taratest.FakeService{{
			Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
		}}
		if withFines {
			services = append(services, taratest.FakeService{Name: "fines", Title: "Trahvid", State: tara.StateNotConnected})
		}
		return taratest.NewFakeBroker(services...)
	}
	providersWith := func(withFines bool) []service.Provider {
		out := []service.Provider{healthProv}
		if withFines {
			out = append(out, finesProv)
		}
		return out
	}

	// First open: seed the registry owner and a token with a limited rule on
	// each of the two services.
	fx := openTokensFixtureWithServices(t, stateDir, brokerWith(true), providersWith(true))
	ownerID := seedGrantOwner(t, fx.store, "eesti-seed", grantFormOwnerCode, "MARI TAMM", testStart.Unix())
	healthValue := grantRuleValue("health", store.GrantSelf, 0)
	finesValue := grantRuleValue("fines", store.GrantAllRepresented, 0)
	tok, _ := seedToken(t, fx.store, tokenLabel,
		store.Grant{Service: "health", Selector: store.GrantSelf, OwnerID: ownerID,
			Tools: []store.ToolAccess{{Name: "person"}, {Name: "pay", Write: true}}},
		store.Grant{Service: "fines", Selector: store.GrantAllRepresented, OwnerID: ownerID,
			Tools: []store.ToolAccess{{Name: "fine"}}},
	)
	page := fx.editPage(t, tok.ID)
	if !strings.Contains(page, "Dormant: ") {
		t.Error("the edit page does not label a dormant saved rule")
	}
	if !strings.Contains(page, "including people added later") {
		t.Error("the edit page does not show the all-represented scope text")
	}
	for _, want := range []struct {
		field, value string
		checked      bool
	}{
		{"grant", healthValue, true},
		{"alltools", healthValue, false},
		{"tool", healthValue + grantSeparator + "person", true},
		{"tool", healthValue + grantSeparator + "pay", true},
		{"toolwrite", healthValue + grantSeparator + "pay", true},
		{"grant", finesValue, true},
		{"alltools", finesValue, false},
		{"tool", finesValue + grantSeparator + "fine", true},
	} {
		found, checked := checkboxIn(t, page, want.field, want.value)
		if !found || checked != want.checked {
			t.Errorf("the edit page checkbox %s for %q is found=%v checked=%v, want found=true checked=%v",
				want.field, want.value, found, checked, want.checked)
		}
	}
	if found, _ := checkboxIn(t, page, "toolwrite", healthValue+grantSeparator+"person"); found {
		t.Error("the edit page offers a write box for a read-only tool")
	}
	if err := fx.store.Close(); err != nil {
		t.Fatalf("closing the store: %v", err)
	}

	// Second open: the fines service option is removed from the catalog. The
	// edit form still works for health and preserves the hidden fines rule.
	fx = openTokensFixtureWithServices(t, stateDir, brokerWith(false), providersWith(false))
	page = fx.editPage(t, tok.ID)
	if strings.Contains(page, `name="grant" value="`+finesValue+`"`) {
		t.Error("the edit form offers the removed service option")
	}
	if found, checked := checkboxIn(t, page, "grant", healthValue); !found || !checked {
		t.Error("the edit form lost the health rule while another service option was removed")
	}
	form := url.Values{
		"csrf":      {csrfOfPage(t, page)},
		"shown":     {shownField(t, page)},
		"grant":     {healthValue},
		"tool":      {healthValue + grantSeparator + "person", healthValue + grantSeparator + "pay"},
		"toolwrite": {healthValue + grantSeparator + "pay"},
	}
	if rec := fx.postEdit(t, tok.ID, form); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST edit with the service option removed: status %d, want 303", rec.Code)
	}
	got, err := fx.store.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf after the removed option edit: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("the token has %d rules after the removed option edit, want 2", len(got))
	}
	for _, g := range got {
		switch {
		case g.Service == "health" && g.Selector == store.GrantSelf:
			if g.OwnerID != ownerID || !sameTools(g.Tools, []store.ToolAccess{{Name: "pay", Write: true}, {Name: "person"}}) {
				t.Error("the health rule lost its owner pin or tool limits")
			}
		case g.Service == "fines" && g.Selector == store.GrantAllRepresented:
			if g.OwnerID != ownerID || !sameTools(g.Tools, []store.ToolAccess{{Name: "fine"}}) {
				t.Error("the hidden fines rule lost its owner pin or tool limits")
			}
		default:
			t.Error("the edit produced a rule that names the wrong service or selector")
		}
	}
	if err := fx.store.Close(); err != nil {
		t.Fatalf("closing the store: %v", err)
	}

	// Third open: fines is back. The saved rule and its limits are shown again
	// and a resubmission keeps both rules exactly.
	fx = openTokensFixtureWithServices(t, stateDir, brokerWith(true), providersWith(true))
	page = fx.editPage(t, tok.ID)
	for _, want := range []struct {
		field, value string
		checked      bool
	}{
		{"grant", finesValue, true},
		{"alltools", finesValue, false},
		{"tool", finesValue + grantSeparator + "fine", true},
		{"grant", healthValue, true},
		{"tool", healthValue + grantSeparator + "pay", true},
		{"toolwrite", healthValue + grantSeparator + "pay", true},
	} {
		found, checked := checkboxIn(t, page, want.field, want.value)
		if !found || checked != want.checked {
			t.Errorf("after re-adding the service option, checkbox %s for %q is found=%v checked=%v, want found=true checked=%v",
				want.field, want.value, found, checked, want.checked)
		}
	}
	form = url.Values{
		"csrf":  {csrfOfPage(t, page)},
		"shown": {shownField(t, page)},
		"grant": {healthValue, finesValue},
		"tool": {
			healthValue + grantSeparator + "person",
			healthValue + grantSeparator + "pay",
			finesValue + grantSeparator + "fine",
		},
		"toolwrite": {healthValue + grantSeparator + "pay"},
	}
	if rec := fx.postEdit(t, tok.ID, form); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST edit after re-adding the service option: status %d, want 303", rec.Code)
	}
	got, err = fx.store.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf after the re-added option edit: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("the token has %d rules after the re-added edit, want 2", len(got))
	}
	for _, g := range got {
		switch {
		case g.Service == "health" && g.Selector == store.GrantSelf:
			if g.OwnerID != ownerID || !sameTools(g.Tools, []store.ToolAccess{{Name: "pay", Write: true}, {Name: "person"}}) {
				t.Error("the health rule lost its owner pin or tool limits on resubmission")
			}
		case g.Service == "fines" && g.Selector == store.GrantAllRepresented:
			if g.OwnerID != ownerID || !sameTools(g.Tools, []store.ToolAccess{{Name: "fine"}}) {
				t.Error("the fines rule lost its owner pin or tool limits on resubmission")
			}
		default:
			t.Error("the resubmission produced a rule that names the wrong service or selector")
		}
	}
}

// renderedInput is one input tag of a rendered grant form, as a browser would
// consider it for submission. pick is the value of the enclosing scope's
// grant checkbox, or "" for inputs outside a scope.
type renderedInput struct {
	name, value       string
	kind              string
	checked, disabled bool
	pick              string
}

var (
	renderedInputTag = regexp.MustCompile(`(?s)<input\b[^>]*>`)
	renderedAttr     = regexp.MustCompile(`\s([a-zA-Z0-9_-]+)(?:="([^"]*)")?`)
	renderedPick     = regexp.MustCompile(`<div class="pick(?: saved)?"[^>]*>`)
)

// renderedInputs reads every input of a rendered page and whether it sits in
// one scope choice.
func renderedInputs(page string) []renderedInput {
	starts := renderedPick.FindAllStringIndex(page, -1)
	blocks := make([]string, len(starts))
	for i, at := range starts {
		end := len(page)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		blocks[i] = page[at[0]:end]
	}
	pickValues := make([]string, len(blocks))
	for i, block := range blocks {
		for _, tag := range renderedInputTag.FindAllString(block, -1) {
			attrs := parsedInputAttrs(tag)
			if attrs.name == "grant" && attrs.kind == "checkbox" {
				pickValues[i] = attrs.value
				break
			}
		}
	}

	var out []renderedInput
	for _, at := range renderedInputTag.FindAllStringIndex(page, -1) {
		in := parsedInputAttrs(page[at[0]:at[1]])
		if in.name == "" {
			continue
		}
		for i, start := range starts {
			if at[0] >= start[0] && (i+1 == len(starts) || at[0] < starts[i+1][0]) {
				in.pick = pickValues[i]
				break
			}
		}
		out = append(out, in)
	}
	return out
}

// parsedInputAttrs reads the attributes of one input tag.
func parsedInputAttrs(tag string) renderedInput {
	var in renderedInput
	for _, m := range renderedAttr.FindAllStringSubmatch(tag, -1) {
		switch m[1] {
		case "name":
			in.name = m[2]
		case "value":
			in.value = m[2]
		case "type":
			in.kind = m[2]
		case "checked":
			in.checked = true
		case "disabled":
			in.disabled = true
		}
	}
	return in
}

// renderedDefaults builds the form fields a browser submits for a rendered
// page with no user interaction: hidden fields, checked enabled boxes and
// radios.
func renderedDefaults(page string) url.Values {
	form := url.Values{}
	for _, in := range renderedInputs(page) {
		if in.disabled || in.kind == "submit" || in.kind == "button" {
			continue
		}
		if in.kind == "hidden" || ((in.kind == "checkbox" || in.kind == "radio") && in.checked) {
			form.Add(in.name, in.value)
		}
	}
	return form
}

// renderedDefaultsSelectedScope is the form a browser submits after the owner
// ticks one scope's grant checkbox: the script enables that scope's controls,
// so its checked boxes are submitted, while every other unselected scope stays
// out of the submission.
func renderedDefaultsSelectedScope(page, scope string) url.Values {
	form := url.Values{}
	for _, in := range renderedInputs(page) {
		if in.kind == "submit" || in.kind == "button" {
			continue
		}
		if in.pick == "" {
			if !in.disabled && in.kind == "hidden" {
				form.Add(in.name, in.value)
			}
			continue
		}
		if in.pick == scope {
			if in.name == "grant" {
				form.Add("grant", in.value)
				continue
			}
			if in.checked && in.kind == "checkbox" {
				form.Add(in.name, in.value)
			}
			continue
		}
		if !in.disabled && in.checked && in.kind == "checkbox" && in.name != "grant" {
			form.Add(in.name, in.value)
		}
	}
	return form
}

// TestGrantFormRenderedDefaults covers E19-T8e rework: submitting the actual
// rendered checkbox defaults of an untouched edit saves it, an untouched
// creation asks for a scope, and ticking one scope submits only that scope's
// default controls, never the unselected scopes' checked All tools boxes.
func TestGrantFormRenderedDefaults(t *testing.T) {
	fx := newToolTokensFixture(t, healthProvider())
	selfVal := ruleValue("health", store.GrantSelf)

	// Untouched creation default: no scope chosen.
	page := fx.getTokens(t)
	if !strings.Contains(page, `<script src="/static/grant.js" defer></script>`) {
		t.Fatal("the tokens page does not load the grant form script that disables unselected scopes")
	}
	script := fx.send(t, http.MethodGet, "/static/grant.js", nil)
	if script.Code != http.StatusOK {
		t.Fatalf("GET /static/grant.js: status %d, want 200", script.Code)
	}
	if body := body(t, script); !strings.Contains(body, "fields[i].disabled = !on") {
		t.Error("the served grant form script does not toggle the nested controls")
	}
	form := renderedDefaults(page)
	form.Set("label", tokenLabel)
	rec := fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /tokens with untouched rendered defaults: status %d, want 400", rec.Code)
	}
	if got := body(t, rec); !strings.Contains(got, grantRequiredText) {
		t.Errorf("the form with no scope chosen does not say %q", grantRequiredText)
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Fatalf("the store holds %d tokens after untouched defaults, want 0", n)
	}

	// Ticking the SELF scope and submitting the browser's rendered controls
	// creates a self-only token.
	page = fx.getTokens(t)
	form = renderedDefaultsSelectedScope(page, selfVal)
	form.Set("label", tokenLabel)
	rec = fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /tokens with the rendered defaults of the selected self scope: status %d, want 200", rec.Code)
	}
	tok, err := fx.store.FindToken(tara.HashAgentToken(tokenFromPage(t, body(t, rec))))
	if err != nil {
		t.Fatalf("FindToken: %v", err)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{{Service: "health", Selector: store.GrantSelf}})

	// Saving the untouched edit form of a saved scope keeps it unchanged.
	edit := fx.editPage(t, tok.ID)
	if !strings.Contains(edit, `<script src="/static/grant.js" defer></script>`) {
		t.Error("the edit page does not load the grant form script")
	}
	if got := renderedDefaults(edit); len(got["alltools"]) != 1 || got["alltools"][0] != selfVal {
		t.Errorf("the untouched edit defaults carry %d All tools values, want only the saved scope's", len(got["alltools"]))
	}
	rec = fx.postEdit(t, tok.ID, renderedDefaults(edit))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit with untouched rendered defaults: status %d, want 303", tok.ID, rec.Code)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{{Service: "health", Selector: store.GrantSelf}})
}

// TestCreatedTokenShownWhenReloadFails covers the E19-T8e rework: once the
// token creation commits, a failing summary reload must not lose the only copy
// of the plaintext token; the confirmation still shows it without the summary.
func TestCreatedTokenShownWhenReloadFails(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	fx := openTokensFixture(t, stateDir)
	selfVal := ruleValue("health", store.GrantSelf)
	page := fx.getTokens(t)
	form := url.Values{
		"csrf":     {csrfOfPage(t, page)},
		"shown":    {shownField(t, page)},
		"label":    {tokenLabel},
		"grant":    {selfVal},
		"alltools": {selfVal},
	}
	fx.d.SetAfterTokenCreate(func() {
		fx.d.SetAfterTokenCreate(nil)
		_ = fx.store.Close()
	})
	rec := fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /tokens when the post-commit summary reload fails: status %d, want 200", rec.Code)
	}
	answer := body(t, rec)
	token := tokenFromPage(t, answer)

	reopened, err := store.Open(stateDir)
	if err != nil {
		t.Fatalf("reopening the store after token creation: %v", err)
	}
	t.Cleanup(func() { reopened.Close() })
	if _, err := reopened.FindToken(tara.HashAgentToken(token)); err != nil {
		t.Errorf("the shown token is not the token the committed transaction stored: %v", err)
	}
	if strings.Contains(answer, ruleSelfLabel) {
		t.Error("the confirmation still renders a rule summary when its reload failed")
	}
}

// TestUnavailableRuleExplicitRemoval covers the E19-T8e rework: a saved
// selector whose catalog service is gone gets an explicit removal checkbox,
// forged removals are refused and an unchecked removal preserves the rule.
func TestUnavailableRuleExplicitRemoval(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
		Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
	})
	fx := openTokensFixtureWithServices(t, stateDir, broker, nil)
	ownerID := seedGrantOwner(t, fx.store, "eesti", grantFormOwnerCode, "MARI TAMM", testStart.Unix())
	healthVal := ruleValue("health", store.GrantSelf)
	finesVal := ruleValue("fines", store.GrantAllRepresented)
	tok, _ := seedToken(t, fx.store, tokenLabel,
		store.Grant{Service: "health", Selector: store.GrantSelf, OwnerID: ownerID},
		store.Grant{Service: "fines", Selector: store.GrantAllRepresented, OwnerID: ownerID},
	)
	both := []store.Grant{
		{Service: "fines", Selector: store.GrantAllRepresented, OwnerID: ownerID},
		{Service: "health", Selector: store.GrantSelf, OwnerID: ownerID},
	}

	page := fx.editPage(t, tok.ID)
	found, checked := checkboxIn(t, page, "remove", finesVal)
	if !found {
		t.Fatal("the edit page offers no explicit removal checkbox for the unavailable saved selector")
	}
	if checked {
		t.Error("a fresh removal checkbox for an unavailable selector is ticked")
	}
	if strings.Contains(page, `name="grant" value="`+finesVal+`"`) {
		t.Error("the edit form still offers the unavailable selector as a normal grant choice")
	}

	// A removal of a rule that is not an unavailable saved selector is refused.
	for _, forged := range []string{healthVal, "bogus|" + store.GrantSelf, ""} {
		form := url.Values{
			"csrf":     {csrfOfPage(t, page)},
			"shown":    {shownField(t, page)},
			"grant":    {healthVal},
			"alltools": {healthVal},
			"remove":   {forged},
		}
		rec := fx.postEdit(t, tok.ID, form)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST edit with a forged removal: status %d, want 400", rec.Code)
			continue
		}
		if got := body(t, rec); !strings.Contains(got, "A rule to remove is not one of the unavailable rules of the token. Reload the page.") {
			t.Error("the refused forged removal does not carry the fixed removal sentence")
		}
		wantGrants(t, fx.store, tok.ID, both)
	}

	// An unchecked removal preserves the unavailable rule.
	form := url.Values{
		"csrf":     {csrfOfPage(t, page)},
		"shown":    {shownField(t, page)},
		"grant":    {healthVal},
		"alltools": {healthVal},
	}
	if rec := fx.postEdit(t, tok.ID, form); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST edit with the unavailable removal left unchecked: status %d, want 303", rec.Code)
	}
	wantGrants(t, fx.store, tok.ID, both)

	// The explicit checkbox removes the unavailable rule.
	page = fx.editPage(t, tok.ID)
	form = url.Values{
		"csrf":     {csrfOfPage(t, page)},
		"shown":    {shownField(t, page)},
		"grant":    {healthVal},
		"alltools": {healthVal},
		"remove":   {finesVal},
	}
	if rec := fx.postEdit(t, tok.ID, form); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST edit with the unavailable rule checked for removal: status %d, want 303", rec.Code)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "health", Selector: store.GrantSelf, OwnerID: ownerID},
	})
}

// TestRuleListPerToolAccess covers the E19-T8e rework: a limited rule shows
// each limited tool's own read or write permission on the created page, the
// token list and the edit summary.
func TestRuleListPerToolAccess(t *testing.T) {
	fx := newToolTokensFixture(t, healthProvider())
	grant := ruleValue("health", store.GrantSelf)
	form := fx.tokensForm(t, tokenLabel, grant)
	form.Add("tool", toolRuleValue(grant, "person"))
	pay := toolRuleValue(grant, "pay")
	form.Add("tool", pay)
	form.Add("toolwrite", pay)
	rec := fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /tokens with a mixed limited tool list: status %d, want 200", rec.Code)
	}
	created := body(t, rec)
	const want = `health: pay (write), person (read)`
	if !strings.Contains(created, want) {
		t.Errorf("the creation confirmation does not show each limited tool's permission as %q", want)
	}
	if strings.Contains(created, `health: pay, person · write`) {
		t.Error("the creation confirmation still collapses the limited rule to one aggregate write marker")
	}

	tok, err := fx.store.FindToken(tara.HashAgentToken(tokenFromPage(t, created)))
	if err != nil {
		t.Fatalf("FindToken: %v", err)
	}
	row := tokenRow(t, fx.getTokens(t), tokenLabel)
	if !strings.Contains(row, want) {
		t.Errorf("the token list does not show each limited tool's permission as %q", want)
	}
	if edit := fx.editPage(t, tok.ID); !strings.Contains(edit, want) {
		t.Errorf("the edit summary does not show each limited tool's permission as %q", want)
	}
}

// TestRegistryChoicesAcrossCatalog covers E19-T9: the grant forms group every
// catalog service by category in the same stable order as the services page,
// keep disabled and disconnected portals grantable on create and edit, avoid
// duplicate controls and cross-portal tool collisions, and send no discovery
// traffic to disabled services.
func TestRegistryChoicesAcrossCatalog(t *testing.T) {
	broker := taratest.NewFakeBroker(
		taratest.FakeService{Name: "emta", Title: "e-MTA", State: tara.StateDisabled},
		taratest.FakeService{Name: "fines", Title: "Trahvid", State: tara.StateDisabled},
		taratest.FakeService{Name: "eesti", Title: "eesti.ee", State: tara.StateNotConnected},
		taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
		},
	)
	providers := []service.Provider{
		catalogProvider{
			tokensToolProvider: tokensToolProvider{name: "emta", tools: []service.Tool{
				{Name: "declaration", Description: "Reads a declaration."},
			}},
			title:    "e-MTA",
			manifest: service.Manifest{Category: "health/labs", Icon: "mystery", Order: 30},
		},
		catalogProvider{
			tokensToolProvider: tokensToolProvider{name: "health", tools: []service.Tool{
				{Name: "profile", Description: "Reads the profile."},
				{Name: "pay", Description: "Pays a bill.", Write: true},
			}},
			title:    "Terviseportaal",
			manifest: service.Manifest{Category: "state", Icon: "cross", Order: 20},
		},
		catalogProvider{
			tokensToolProvider: tokensToolProvider{name: "eesti", tools: []service.Tool{
				{Name: "overview", Description: "Reads the overview."},
				{Name: "profile", Description: "Reads the profile."},
			}},
			title:    "eesti.ee",
			manifest: service.Manifest{Category: "health/providers", Icon: "flag", Order: 5},
		},
		catalogProvider{
			tokensToolProvider: tokensToolProvider{name: "fines", tools: []service.Tool{
				{Name: "fine", Description: "Reads one fine."},
			}},
			title:    "Trahvid",
			manifest: service.Manifest{Category: "state", Icon: "car", Order: 10},
		},
	}
	fx := openTokensFixtureWithServices(t, filepath.Join(t.TempDir(), "state"), broker, providers)

	assertNoDisabledCalls := func(what string) {
		t.Helper()
		for _, call := range fx.broker.Calls() {
			if call.Service != "fines" && call.Service != "emta" {
				continue
			}
			switch call.Method {
			case "Status", "Actors", "Rediscover", "BeginLogin":
				t.Errorf("%s called %s on the disabled service %q", what, call.Method, call.Service)
			}
		}
	}

	fx.broker.ResetCalls()
	page := fx.getTokens(t)
	assertNoDisabledCalls("rendering the tokens page")

	at := func(what, needle string) int {
		t.Helper()
		i := strings.Index(page, needle)
		if i < 0 {
			t.Fatalf("%s: the page does not contain %q", what, needle)
		}
		return i
	}
	providersHeading := at("providers group", "<h3>Health / Providers</h3>")
	stateHeading := at("state group", "<h3>State</h3>")
	labsHeading := at("labs group", "<h3>Health / Labs</h3>")
	if !(providersHeading < stateHeading && stateHeading < labsHeading) {
		t.Error("the grant form groups are not in the same stable category order")
	}

	var last = providersHeading
	for _, svc := range []string{"eesti", "fines", "health", "emta"} {
		value := ruleValue(svc, store.GrantSelf)
		idx := at("service order", `name="grant" value="`+value+`"`)
		if idx <= last {
			t.Errorf("the service %q is not in stable catalog order in the grant form", svc)
		}
		last = idx
		for _, selector := range []string{store.GrantSelf, store.GrantAllRepresented} {
			value := ruleValue(svc, selector)
			if got := strings.Count(page, `name="grant" value="`+value+`"`); got != 1 {
				t.Errorf("the service %q has %d controls for %q, want 1", svc, got, selector)
			}
		}
	}
	if strings.Contains(page, "Connect this service first") {
		t.Error("the grouped grant form tells the owner to connect a service first")
	}
	for _, pair := range []struct{ service, tool string }{
		{"eesti", "profile"},
		{"health", "profile"},
	} {
		rule := ruleValue(pair.service, store.GrantSelf)
		value := toolRuleValue(rule, pair.tool)
		if got := strings.Count(page, `value="`+value+`"`); got != 1 {
			t.Errorf("the tool %q of %q has %d controls, want 1", pair.tool, pair.service, got)
		}
	}

	// A disabled, never-used portal can still be granted on creation.
	emtaRule := ruleValue("emta", store.GrantSelf)
	form := url.Values{
		"csrf":  {csrfOfPage(t, page)},
		"shown": {shownField(t, page)},
		"label": {"catalog-token"},
		"grant": {emtaRule},
		"tool":  {toolRuleValue(emtaRule, "declaration")},
	}
	fx.broker.ResetCalls()
	rec := fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /tokens for a disabled never-used portal: status %d, want 200", rec.Code)
	}
	assertNoDisabledCalls("creating a token for a disabled portal")
	tok, err := fx.store.FindToken(tara.HashAgentToken(tokenFromPage(t, body(t, rec))))
	if err != nil {
		t.Fatalf("FindToken: %v", err)
	}
	grants, err := fx.store.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	if len(grants) != 1 {
		t.Fatalf("the created token has %d rules, want 1", len(grants))
	}
	g := grants[0]
	if g.Service != "emta" || g.Selector != store.GrantSelf || g.PersonID != 0 || g.OwnerID != 0 ||
		g.PrincipalID != "" || g.ActorID != "" || g.Write ||
		!sameTools(g.Tools, []store.ToolAccess{{Name: "declaration"}}) {
		t.Error("the created rule does not carry the disabled portal's exact selector and tool limit")
	}

	// The edit form groups the same way and keeps the saved controls once.
	edit := fx.editPage(t, tok.ID)
	for _, heading := range []string{"<h3>Health / Providers</h3>", "<h3>State</h3>", "<h3>Health / Labs</h3>"} {
		if !strings.Contains(edit, heading) {
			t.Errorf("the edit form does not carry the group heading %q", heading)
		}
	}
	if found, checked := checkboxIn(t, edit, "grant", emtaRule); !found || !checked {
		t.Error("the edit form lost the saved rule of the disabled portal")
	}
	if found, checked := checkboxIn(t, edit, "tool", toolRuleValue(emtaRule, "declaration")); !found || !checked {
		t.Error("the edit form lost the saved tool limit of the disabled portal")
	}
	if got := strings.Count(edit, `name="grant" value="`+emtaRule+`"`); got != 1 {
		t.Errorf("the edit form offers %d controls for the saved rule, want 1", got)
	}
}

// TestGroupedDormantRules covers E19-T9: a saved selection inside a grouped
// grant form stays selected when the service's state changes, its dormant
// reason follows the new state, and rendering the form sends no discovery
// traffic to the disabled or disconnected service.
func TestGroupedDormantRules(t *testing.T) {
	broker := taratest.NewFakeBroker(
		taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
		},
		taratest.FakeService{Name: "fines", Title: "Trahvid", State: tara.StateDisabled},
	)
	providers := []service.Provider{
		catalogProvider{
			tokensToolProvider: tokensToolProvider{name: "health", tools: []service.Tool{
				{Name: "profile", Description: "Reads the profile."},
			}},
			title:    "Terviseportaal",
			manifest: service.Manifest{Category: "state", Icon: "cross", Order: 20},
		},
		catalogProvider{
			tokensToolProvider: tokensToolProvider{name: "fines", tools: []service.Tool{
				{Name: "fine", Description: "Reads one fine."},
				{Name: "confirm", Description: "Confirms one fine.", Write: true},
			}},
			title:    "Trahvid",
			manifest: service.Manifest{Category: "state", Icon: "car", Order: 10},
		},
	}
	fx := openTokensFixtureWithServices(t, filepath.Join(t.TempDir(), "state"), broker, providers)
	if err := fx.store.SetServiceEnabled("fines", true, nil); err != nil {
		t.Fatalf("SetServiceEnabled fines: %v", err)
	}
	ownerID := seedGrantOwner(t, fx.store, "health", grantFormOwnerCode, "MARI TAMM", testStart.Unix())
	finesValue := grantRuleValue("fines", store.GrantAllRepresented, 0)
	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "fines", Selector: store.GrantAllRepresented, OwnerID: ownerID,
		Tools: []store.ToolAccess{{Name: "fine"}},
	})

	checkPage := func(wantReason string) {
		t.Helper()
		fx.broker.ResetCalls()
		page := fx.editPage(t, tok.ID)
		if !strings.Contains(page, "<h3>State</h3>") {
			t.Error("the edit page does not group the state portals")
		}
		if !strings.Contains(page, "Dormant: "+wantReason) {
			t.Errorf("the edit page does not show the dormant reason %q", wantReason)
		}
		if got := strings.Count(page, `name="grant" value="`+finesValue+`"`); got != 1 {
			t.Errorf("the edit page has %d controls for the saved selection, want 1", got)
		}
		if found, checked := checkboxIn(t, page, "grant", finesValue); !found || !checked {
			t.Error("the service state change lost the saved selection")
		}
		if found, checked := checkboxIn(t, page, "tool", toolRuleValue(finesValue, "fine")); !found || !checked {
			t.Error("the service state change lost the saved tool limit")
		}
		for _, call := range fx.broker.Calls() {
			if call.Service != "fines" {
				continue
			}
			switch call.Method {
			case "Status", "Actors", "Rediscover", "BeginLogin":
				t.Errorf("rendering the edit page called %s on the dormant service", call.Method)
			}
		}
	}

	checkPage(dormantServiceDisabled)
	fx.broker.SetStatus(tara.Status{Service: "fines", Title: "Trahvid", State: tara.StateNotConnected, Reason: "never"})
	checkPage(dormantServiceNotConnected)
	fx.broker.SetStatus(tara.Status{Service: "fines", Title: "Trahvid", State: tara.StateDisabled})
	checkPage(dormantServiceDisabled)
}

// TestDormantGrantPreserved covers E19-T9: grouped edit forms keep every
// dormant selector choice and its exact per-tool read and write limits across
// service state changes and a resubmission.
func TestDormantGrantPreserved(t *testing.T) {
	broker := taratest.NewFakeBroker(
		taratest.FakeService{Name: "fines", Title: "Trahvid", State: tara.StateDisabled},
		taratest.FakeService{Name: "lab", Title: "Labor", State: tara.StateNotConnected},
	)
	providers := []service.Provider{
		catalogProvider{
			tokensToolProvider: tokensToolProvider{name: "fines", tools: []service.Tool{
				{Name: "fine", Description: "Reads one fine."},
				{Name: "confirm", Description: "Confirms one fine.", Write: true},
			}},
			title:    "Trahvid",
			manifest: service.Manifest{Category: "state", Icon: "car", Order: 10},
		},
		catalogProvider{
			tokensToolProvider: tokensToolProvider{name: "lab", tools: []service.Tool{
				{Name: "result", Description: "Reads one result."},
				{Name: "send", Description: "Sends a request.", Write: true},
			}},
			title:    "Labor",
			manifest: service.Manifest{Category: "health/labs", Icon: "mystery", Order: 5},
		},
	}
	fx := openTokensFixtureWithServices(t, filepath.Join(t.TempDir(), "state"), broker, providers)
	for _, name := range []string{"fines", "lab"} {
		if err := fx.store.SetServiceEnabled(name, true, nil); err != nil {
			t.Fatalf("SetServiceEnabled %q: %v", name, err)
		}
	}
	ownerID := seedGrantOwner(t, fx.store, "eesti-seed", grantFormOwnerCode, "MARI TAMM", testStart.Unix())
	finesValue := grantRuleValue("fines", store.GrantSelf, 0)
	labValue := grantRuleValue("lab", store.GrantAllRepresented, 0)
	tok, _ := seedToken(t, fx.store, tokenLabel,
		store.Grant{Service: "fines", Selector: store.GrantSelf, OwnerID: ownerID,
			Tools: []store.ToolAccess{{Name: "fine"}, {Name: "confirm", Write: true}}},
		store.Grant{Service: "lab", Selector: store.GrantAllRepresented, OwnerID: ownerID,
			Tools: []store.ToolAccess{{Name: "result"}}},
	)

	checkGrouped := func(page, finesReason, labReason string) {
		t.Helper()
		labs := strings.Index(page, "<h3>Health / Labs</h3>")
		state := strings.Index(page, "<h3>State</h3>")
		if labs < 0 || state < 0 || labs > state {
			t.Error("the grouped edit form does not keep the category order")
		}
		if got := strings.Count(page, `name="grant" value="`+finesValue+`"`); got != 1 {
			t.Errorf("the edit form has %d controls for the fines rule, want 1", got)
		}
		if got := strings.Count(page, `name="grant" value="`+labValue+`"`); got != 1 {
			t.Errorf("the edit form has %d controls for the lab rule, want 1", got)
		}
		for _, want := range []struct {
			field, value string
			checked      bool
		}{
			{"grant", finesValue, true},
			{"alltools", finesValue, false},
			{"tool", toolRuleValue(finesValue, "fine"), true},
			{"tool", toolRuleValue(finesValue, "confirm"), true},
			{"toolwrite", toolRuleValue(finesValue, "confirm"), true},
			{"grant", labValue, true},
			{"alltools", labValue, false},
			{"tool", toolRuleValue(labValue, "result"), true},
		} {
			found, checked := checkboxIn(t, page, want.field, want.value)
			if !found || checked != want.checked {
				t.Errorf("the grouped edit form checkbox %s for %q is found=%v checked=%v, want checked=%v",
					want.field, want.value, found, checked, want.checked)
			}
		}
		if found, _ := checkboxIn(t, page, "toolwrite", toolRuleValue(finesValue, "fine")); found {
			t.Error("the grouped edit form offers a write box for a read-only tool")
		}
		if _, checked := checkboxIn(t, page, "toolwrite", toolRuleValue(labValue, "send")); checked {
			t.Error("the grouped edit form ticks a write box for a tool that is not chosen")
		}
		if !strings.Contains(page, "Dormant: "+finesReason) {
			t.Errorf("the edit form does not show the fines dormant reason %q", finesReason)
		}
		if !strings.Contains(page, "Dormant: "+labReason) {
			t.Errorf("the edit form does not show the lab dormant reason %q", labReason)
		}
	}

	page := fx.editPage(t, tok.ID)
	checkGrouped(page, dormantServiceDisabled, dormantServiceNotConnected)

	// The states swap: the saved rules and their limits stay exactly as saved.
	fx.broker.SetStatus(tara.Status{Service: "fines", Title: "Trahvid", State: tara.StateNotConnected, Reason: "never"})
	fx.broker.SetStatus(tara.Status{Service: "lab", Title: "Labor", State: tara.StateDisabled})
	page = fx.editPage(t, tok.ID)
	checkGrouped(page, dormantServiceNotConnected, dormantServiceDisabled)

	form := url.Values{
		"csrf":  {csrfOfPage(t, page)},
		"shown": {shownField(t, page)},
		"grant": {finesValue, labValue},
		"tool": {
			toolRuleValue(finesValue, "fine"),
			toolRuleValue(finesValue, "confirm"),
			toolRuleValue(labValue, "result"),
		},
		"toolwrite": {toolRuleValue(finesValue, "confirm")},
	}
	if rec := fx.postEdit(t, tok.ID, form); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit of the grouped dormant rules: status %d, want 303", tok.ID, rec.Code)
	}
	got, err := fx.store.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("the token has %d rules after the grouped edit, want 2", len(got))
	}
	for _, g := range got {
		switch g.Service {
		case "fines":
			if g.Selector != store.GrantSelf || g.OwnerID != ownerID || !g.Write ||
				!sameTools(g.Tools, []store.ToolAccess{{Name: "confirm", Write: true}, {Name: "fine"}}) {
				t.Error("the grouped edit did not preserve the fines selector, owner pin and tool limits")
			}
		case "lab":
			if g.Selector != store.GrantAllRepresented || g.OwnerID != ownerID || g.Write ||
				!sameTools(g.Tools, []store.ToolAccess{{Name: "result"}}) {
				t.Error("the grouped edit did not preserve the lab selector, owner pin and tool limits")
			}
		default:
			t.Errorf("the grouped edit produced a rule for the unexpected service %q", g.Service)
		}
	}

	page = fx.editPage(t, tok.ID)
	checkGrouped(page, dormantServiceNotConnected, dormantServiceDisabled)
}

// openPersonTokensFixture opens a logged-in tokens fixture over broker with no
// service providers, for the grant displays that read only the store and the
// broker statuses.
func openPersonTokensFixture(t *testing.T, broker *taratest.FakeBroker) *servicesFixture {
	t.Helper()
	return openTokensFixtureWithServices(t, filepath.Join(t.TempDir(), "state"), broker, nil)
}

// seedCachedActors writes the cached actors of one service for the tests of
// the grouped token view.
func seedCachedActors(t *testing.T, s *store.Store, service, principalID string, rows []store.ActorRow) {
	t.Helper()
	if err := s.ReplaceActors(service, principalID, rows); err != nil {
		t.Fatalf("ReplaceActors for %s: %v", service, err)
	}
}

// TestNamesakesSeparate keeps two children with the same displayed name and
// relation in separate person groups when their verified person references
// differ.
func TestNamesakesSeparate(t *testing.T) {
	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
		Principal: &tara.Actor{ID: grantFormOwnerCode, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
	})
	fx := openPersonTokensFixture(t, broker)
	seedCachedActors(t, fx.store, "health", grantFormOwnerCode, []store.ActorRow{
		{ID: grantFormOwnerCode, Name: "Mari Tamm", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: testStart.Unix()},
		{ID: grantFormChildCode, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: testStart.Unix()},
		{ID: grantFormOtherCode, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: testStart.Unix()},
	})
	seedToken(t, fx.store, "namesakes",
		store.Grant{Service: "health", PrincipalID: grantFormOwnerCode, ActorID: grantFormChildCode},
		store.Grant{Service: "health", PrincipalID: grantFormOwnerCode, ActorID: grantFormOtherCode, Write: true},
	)

	row := tokenRow(t, fx.getTokens(t), "namesakes")
	if got := strings.Count(row, `<li class="person">`); got != 2 {
		t.Errorf("the two namesake children are shown in %d person groups, want 2", got)
	}
	if !strings.Contains(row, `<span class="svc">health</span>`) {
		t.Error("the read grant of one namesake is missing its service")
	}
	if !strings.Contains(row, `<span class="svc write">health · write</span>`) {
		t.Error("the write grant of the other namesake is missing its service")
	}
}

// TestChildAcrossPortals groups one verified child seen with different
// spellings and CHILD1/CHILD2 labels into one person while keeping both
// independent grants of the token.
func TestChildAcrossPortals(t *testing.T) {
	broker := taratest.NewFakeBroker(
		taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: grantFormOwnerCode, Name: "MARI TAMM", Kind: "person", Relation: "SELF"},
		},
		taratest.FakeService{
			Name: "eesti", Title: "eesti.ee", State: tara.StateConnected,
			Principal: &tara.Actor{ID: "EE" + grantFormOwnerCode, Name: "MARI TAMM", Kind: "person", Relation: "SELF"},
		},
	)
	fx := openPersonTokensFixture(t, broker)
	seedCachedActors(t, fx.store, "health", grantFormOwnerCode, []store.ActorRow{
		{ID: grantFormOwnerCode, Name: "MARI TAMM", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: testStart.Unix()},
		{ID: grantFormChildCode, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: testStart.Unix()},
	})
	seedCachedActors(t, fx.store, "eesti", "EE"+grantFormOwnerCode, []store.ActorRow{
		{ID: "EE" + grantFormOwnerCode, Name: "MARI TAMM", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: testStart.Unix()},
		{ID: "EE" + grantFormChildCode, Name: "JAAN TAMM", Kind: "person", Relation: "CHILD2", Switchable: "yes", CheckedAt: testStart.Unix()},
	})

	child, err := fx.store.KnownIdentity(grantFormChildCode)
	if err != nil {
		t.Fatalf("KnownIdentity for the child: %v", err)
	}
	if len(child.Sources) != 2 {
		t.Errorf("the shared child has %d registry sources, want 2", len(child.Sources))
	}

	tok, _ := seedToken(t, fx.store, "across",
		store.Grant{Service: "health", PrincipalID: grantFormOwnerCode, ActorID: grantFormChildCode},
		store.Grant{Service: "eesti", PrincipalID: "EE" + grantFormOwnerCode, ActorID: "EE" + grantFormChildCode, Write: true},
	)
	row := tokenRow(t, fx.getTokens(t), "across")
	if got := strings.Count(row, `<li class="person">`); got != 1 {
		t.Errorf("the child seen on two portals is shown in %d person groups, want 1", got)
	}
	if !strings.Contains(row, `<span class="svc">health`) || !strings.Contains(row, `<span class="svc write">eesti`) {
		t.Error("the grouped child does not show both per-service grants and permissions")
	}
	if got := strings.Count(row, `<span class="svc-rel">child</span>`); got != 2 {
		t.Errorf("the differing child relations are labelled %d times, want 2 beside their services", got)
	}
	wantGrants(t, fx.store, tok.ID, []store.Grant{
		{Service: "eesti", PrincipalID: "EE" + grantFormOwnerCode, ActorID: "EE" + grantFormChildCode, Write: true},
		{Service: "health", PrincipalID: grantFormOwnerCode, ActorID: grantFormChildCode},
	})
}

// TestLocalPatientIDsStaySeparate keeps equal opaque local patient IDs from
// two portals as separate people because neither is a verified registry
// person.
func TestLocalPatientIDsStaySeparate(t *testing.T) {
	broker := taratest.NewFakeBroker(
		taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: "actor-mari", Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
		},
		taratest.FakeService{
			Name: "eesti", Title: "eesti.ee", State: tara.StateConnected,
			Principal: &tara.Actor{ID: "actor-mari", Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
		},
	)
	fx := openPersonTokensFixture(t, broker)
	rows := []store.ActorRow{
		{ID: "actor-mari", Name: "Mari Tamm", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: testStart.Unix()},
		{ID: "patient-7", Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: testStart.Unix()},
	}
	seedCachedActors(t, fx.store, "health", "actor-mari", rows)
	seedCachedActors(t, fx.store, "eesti", "actor-mari", rows)
	seedToken(t, fx.store, "local-ids",
		store.Grant{Service: "health", PrincipalID: "actor-mari", ActorID: "patient-7"},
		store.Grant{Service: "eesti", PrincipalID: "actor-mari", ActorID: "patient-7"},
	)

	row := tokenRow(t, fx.getTokens(t), "local-ids")
	if got := strings.Count(row, `<li class="person">`); got != 2 {
		t.Errorf("equal local patient ids are shown in %d person groups, want 2", got)
	}
}

// TestDormantRegistryMatchNoRights groups a dormant named rule by its saved
// registry reference but invents no local actor, no exact grant and no portal
// traffic for the disabled service.
func TestDormantRegistryMatchNoRights(t *testing.T) {
	broker := taratest.NewFakeBroker(
		taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: "actor-parent", Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
		},
		taratest.FakeService{Name: "fines", Title: "Trahvid", State: tara.StateDisabled},
	)
	fx := openPersonTokensFixture(t, broker)
	seedCachedActors(t, fx.store, "health", "actor-parent", []store.ActorRow{
		{ID: "actor-parent", Name: "Mari Tamm", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: testStart.Unix()},
		{ID: grantFormChildCode, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: testStart.Unix()},
	})
	child, err := fx.store.KnownIdentity(grantFormChildCode)
	if err != nil {
		t.Fatalf("KnownIdentity for the child: %v", err)
	}
	tok, _ := seedToken(t, fx.store, "dormant", store.Grant{
		Service: "fines", Selector: store.GrantPerson, PersonID: child.PersonID,
	})

	fx.broker.ResetCalls()
	page := fx.getTokens(t)
	row := tokenRow(t, page, "dormant")
	wantGroup := `data-rule-group="person:` + strconv.FormatInt(child.PersonID, 10) + `"`
	if !strings.Contains(row, wantGroup) {
		t.Error("the dormant named rule is not grouped by its saved registry reference")
	}
	if got := strings.Count(row, `data-rule-group=`); got != 1 {
		t.Errorf("the dormant named rule is rendered in %d rule groups, want 1", got)
	}
	if !strings.Contains(row, "Dormant: ") {
		t.Error("the dormant named rule does not show its dormant state")
	}

	views, err := fx.d.tokenViews()
	if err != nil {
		t.Fatalf("tokenViews: %v", err)
	}
	if len(views) != 1 {
		t.Fatalf("tokenViews returned %d views, want 1", len(views))
	}
	if len(views[0].Grants) != 0 {
		t.Error("the dormant named rule invented a selectable exact actor grant")
	}
	if len(views[0].Rules) != 1 {
		t.Error("the dormant named rule was dropped from the saved rules")
	}
	if values, err := fx.store.GrantsOf(tok.ID); err != nil {
		t.Fatalf("GrantsOf: %v", err)
	} else if len(values) != 1 {
		t.Errorf("the store holds %d grants after rendering the page, want 1", len(values))
	}
	for _, call := range fx.broker.Calls() {
		if call.Service != "fines" {
			continue
		}
		switch call.Method {
		case "Status", "Actors", "Rediscover", "BeginLogin":
			t.Errorf("rendering the page called %s on the dormant service", call.Method)
		}
	}
	if strings.Contains(page, `value="`+grantValue("fines", "actor-parent", grantFormChildCode)+`"`) {
		t.Error("the page offers an exact actor checkbox value for the dormant named rule")
	}
}

// TestBlankGrantNameFromRegistry resolves a blank local actor name of a known
// person from the shared registry on the token page.
func TestBlankGrantNameFromRegistry(t *testing.T) {
	broker := taratest.NewFakeBroker(
		taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: "actor-parent", Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
		},
		taratest.FakeService{Name: "eesti", Title: "eesti.ee", State: tara.StateNotConnected},
	)
	fx := openPersonTokensFixture(t, broker)
	seedCachedActors(t, fx.store, "eesti", "actor-other", []store.ActorRow{
		{ID: "EE" + grantFormChildCode, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: testStart.Unix()},
	})
	seedCachedActors(t, fx.store, "health", "actor-parent", []store.ActorRow{
		{ID: grantFormChildCode, Name: "", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: testStart.Unix()},
	})
	seedToken(t, fx.store, "blank-name", store.Grant{
		Service: "health", PrincipalID: "actor-parent", ActorID: grantFormChildCode,
	})

	row := tokenRow(t, fx.getTokens(t), "blank-name")
	if !strings.Contains(row, `Jaan Tamm`) {
		t.Error("the token row does not resolve the blank actor name from the registry")
	}
}

// TestGroupedRelationsBesideServices shows each portal's own relation beside
// its service when one known person has different relations on two portals.
func TestGroupedRelationsBesideServices(t *testing.T) {
	broker := taratest.NewFakeBroker(
		taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: grantFormOwnerCode, Name: "MARI TAMM", Kind: "person", Relation: "SELF"},
		},
		taratest.FakeService{
			Name: "eesti", Title: "eesti.ee", State: tara.StateConnected,
			Principal: &tara.Actor{ID: "EE" + grantFormChildCode, Name: "Jaan Tamm", Kind: "person", Relation: "SELF"},
		},
	)
	fx := openPersonTokensFixture(t, broker)
	seedCachedActors(t, fx.store, "health", grantFormOwnerCode, []store.ActorRow{
		{ID: grantFormOwnerCode, Name: "MARI TAMM", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: testStart.Unix()},
		{ID: grantFormChildCode, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: testStart.Unix()},
	})
	seedCachedActors(t, fx.store, "eesti", "EE"+grantFormChildCode, []store.ActorRow{
		{ID: "EE" + grantFormChildCode, Name: "Jaan Tamm", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: testStart.Unix()},
	})
	seedToken(t, fx.store, "relations",
		store.Grant{Service: "health", PrincipalID: grantFormOwnerCode, ActorID: grantFormChildCode},
		store.Grant{Service: "eesti", PrincipalID: "EE" + grantFormChildCode, ActorID: "EE" + grantFormChildCode},
	)

	row := tokenRow(t, fx.getTokens(t), "relations")
	if got := strings.Count(row, `<li class="person">`); got != 1 {
		t.Errorf("the same known person with two relations is shown in %d person groups, want 1", got)
	}
	if !strings.Contains(row, `<span class="svc">health <span class="svc-rel">child</span></span>`) {
		t.Error("the child relation is not shown beside the health service")
	}
	if !strings.Contains(row, `<span class="svc">eesti <span class="svc-rel">you</span></span>`) {
		t.Error("the self relation is not shown beside the eesti service")
	}
}

// TestActiveNamedRuleRelations resolves each active named selector rule's own
// relation from its verified local principal and actor, while a dormant named
// rule with a matching local actor keeps no inferred relation.
func TestActiveNamedRuleRelations(t *testing.T) {
	broker := taratest.NewFakeBroker(
		taratest.FakeService{
			Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: grantFormOwnerCode, Name: "MARI TAMM", Kind: "person", Relation: "SELF"},
		},
		taratest.FakeService{
			Name: "eesti", Title: "eesti.ee", State: tara.StateConnected,
			Principal: &tara.Actor{ID: grantFormOwnerCode, Name: "MARI TAMM", Kind: "person", Relation: "SELF"},
		},
	)
	fx := openPersonTokensFixture(t, broker)
	ownerID := seedGrantOwner(t, fx.store, "health", grantFormOwnerCode, "MARI TAMM", testStart.Unix())
	seedGrantOwner(t, fx.store, "eesti", grantFormOwnerCode, "MARI TAMM", testStart.Unix())
	otherOwnerID := seedGrantOwner(t, fx.store, "emta", grantFormOtherCode, "Matti Mets", testStart.Unix())
	seedCachedActors(t, fx.store, "health", grantFormOwnerCode, []store.ActorRow{
		{ID: grantFormOwnerCode, Name: "MARI TAMM", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: testStart.Unix()},
		{ID: grantFormChildCode, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: testStart.Unix()},
	})
	seedCachedActors(t, fx.store, "eesti", grantFormOwnerCode, []store.ActorRow{
		{ID: grantFormOwnerCode, Name: "MARI TAMM", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: testStart.Unix()},
		{ID: grantFormChildCode, Name: "Jaan Tamm", Kind: "person", Relation: "WARD", Switchable: "yes", CheckedAt: testStart.Unix()},
	})
	child, err := fx.store.KnownIdentity(grantFormChildCode)
	if err != nil {
		t.Fatalf("KnownIdentity for the child: %v", err)
	}

	seedToken(t, fx.store, "active-relations",
		store.Grant{Service: "health", Selector: store.GrantPerson, PersonID: child.PersonID, OwnerID: ownerID},
		store.Grant{Service: "eesti", Selector: store.GrantPerson, PersonID: child.PersonID, OwnerID: ownerID},
	)
	row := tokenRow(t, fx.getTokens(t), "active-relations")
	if got := strings.Count(row, `class="rule-state active"`); got != 2 {
		t.Errorf("the two named rules show %d active states, want 2", got)
	}
	if !strings.Contains(row, `<span class="svc">health <span class="svc-rel">child</span></span>`) {
		t.Error("the active named health rule does not show its own child relation beside the service")
	}
	if !strings.Contains(row, `<span class="svc">eesti <span class="svc-rel">ward</span></span>`) {
		t.Error("the active named eesti rule does not show its own ward relation beside the service")
	}

	seedToken(t, fx.store, "dormant-relation", store.Grant{
		Service: "health", Selector: store.GrantPerson, PersonID: child.PersonID, OwnerID: otherOwnerID,
	})
	dormantRow := tokenRow(t, fx.getTokens(t), "dormant-relation")
	if strings.Contains(dormantRow, `svc-rel`) {
		t.Error("a dormant named rule shows an inferred relation despite having no accepted actor match")
	}
}

// TestActiveNamedOwnerRuleRelation shows the SELF relation of an active named
// rule that names the verified owner on a self-only service whose actor cache
// is empty.
func TestActiveNamedOwnerRuleRelation(t *testing.T) {
	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name: "fines", Title: "Trahvid", State: tara.StateConnected,
		Principal: &tara.Actor{ID: grantFormOwnerCode, Name: "MARI TAMM", Kind: "person", Relation: "SELF"},
	})
	fx := openPersonTokensFixture(t, broker)
	ownerID := seedGrantOwner(t, fx.store, "fines", grantFormOwnerCode, "MARI TAMM", testStart.Unix())
	rows, err := fx.store.ListActors("fines", grantFormOwnerCode)
	if err != nil {
		t.Fatalf("ListActors: %v", err)
	}
	if len(rows) != 0 {
		t.Fatal("the self-only service fixture was expected to have an empty actor cache")
	}
	seedToken(t, fx.store, "owner-relation", store.Grant{
		Service: "fines", Selector: store.GrantPerson, PersonID: ownerID, OwnerID: ownerID,
	})

	row := tokenRow(t, fx.getTokens(t), "owner-relation")
	if got := strings.Count(row, `class="rule-state active"`); got != 1 {
		t.Errorf("the active named-owner rule shows %d active states, want 1", got)
	}
	if !strings.Contains(row, `<span class="svc">fines <span class="svc-rel">you</span></span>`) {
		t.Error("the active named-owner rule on the self-only service does not show its SELF relation beside the service")
	}
}

// mayLoginField is the creation and edit form checkbox of the token-level
// login opt-in, and mayLoginYes is the value a browser sends when it is ticked.
const (
	mayLoginField = "may_login"
	mayLoginYes   = "yes"

	// mayLoginExplanation is the sentence both token forms show beside the
	// box so that the owner knows what the opt-in allows.
	mayLoginExplanation = "This includes sending approved-method pushes for granted services."

	// mayLoginBadText is the fixed sentence a forged login option value gets.
	mayLoginBadText = "The login option is invalid. Reload the page."
)

// seedTokenWithAccess stores one token with the given MayLogin flag directly,
// without the creation form. No failure message prints the hash.
func seedTokenWithAccess(t *testing.T, s *store.Store, label string, mayLogin bool, grants ...store.Grant) (store.Token, []byte) {
	t.Helper()
	_, hash, err := tara.NewAgentToken()
	if err != nil {
		t.Fatalf("NewAgentToken: %v", err)
	}
	tok, err := s.CreateTokenWithAccess(label, hash, store.Access{Grants: grants, MayLogin: mayLogin}, testStart.Unix(), nil)
	if err != nil {
		t.Fatalf("CreateTokenWithAccess: %v", err)
	}
	return tok, hash
}

// tokenWithLabel returns the stored token with this label.
func tokenWithLabel(t *testing.T, s *store.Store, label string) store.Token {
	t.Helper()
	tokens, err := s.ListTokens()
	if err != nil {
		t.Fatalf("ListTokens returned an error: %v", err)
	}
	for _, tok := range tokens {
		if tok.Label == label {
			return tok
		}
	}
	t.Fatalf("the store holds no token with the label %q", label)
	return store.Token{}
}

// TestMayLoginSaved: the login opt-in is a token property the owner sets and
// clears on the tokens forms, and the Access column shows a login badge.
func TestMayLoginSaved(t *testing.T) {
	fx := newTokensFixture(t)
	selfVal := ruleValue("health", store.GrantSelf)
	allVal := ruleValue("health", store.GrantAllRepresented)
	badge := `<span class="badge login">login</span>`

	// The creation form offers the box unticked and explains its reach.
	page := fx.getTokens(t)
	found, checked := checkboxIn(t, page, mayLoginField, mayLoginYes)
	if !found {
		t.Error("the creation form has no may_login checkbox")
	}
	if checked {
		t.Error("the creation form ticks may_login by default")
	}
	if !strings.Contains(page, mayLoginExplanation) {
		t.Error("the creation form does not explain that the opt-in includes sending approved-method pushes for granted services")
	}

	// Creation with the box ticked stores MayLogin true.
	form := fx.tokensForm(t, "login-token", selfVal)
	form.Add("alltools", selfVal)
	form.Set(mayLoginField, mayLoginYes)
	rec := fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /tokens with may_login ticked: status %d, want 200", rec.Code)
	}
	loginTok := tokenWithLabel(t, fx.store, "login-token")
	if !loginTok.MayLogin {
		t.Error("a token created with may_login ticked has MayLogin false")
	}

	// Creation without the box stores MayLogin false.
	rec = fx.createToken(t, "plain-token", selfVal)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /tokens without may_login: status %d, want 200", rec.Code)
	}
	plainTok := tokenWithLabel(t, fx.store, "plain-token")
	if plainTok.MayLogin {
		t.Error("a token created without may_login ticked has MayLogin true")
	}

	// The Access cell shows the login badge for the opted-in token only.
	list := fx.getTokens(t)
	if !strings.Contains(tokenRow(t, list, "login-token"), badge) {
		t.Error("the Access cell of an opted-in token does not show the login badge")
	}
	if strings.Contains(tokenRow(t, list, "plain-token"), badge) {
		t.Error("the Access cell of a token without MayLogin shows the login badge")
	}

	// The edit page redisplays the stored flag and explains the reach.
	editPage := fx.editPage(t, loginTok.ID)
	found, checked = checkboxIn(t, editPage, mayLoginField, mayLoginYes)
	if !found {
		t.Error("the edit page has no may_login checkbox")
	}
	if !checked {
		t.Error("the edit page does not redisplay MayLogin true as a ticked box")
	}
	if !strings.Contains(editPage, mayLoginExplanation) {
		t.Error("the edit page does not explain that the opt-in includes sending approved-method pushes for granted services")
	}

	// Saving the edit keeps the flag when the box stays ticked.
	editForm := fx.editForm(t, loginTok.ID, []string{selfVal, allVal}, nil)
	editForm.Add("alltools", selfVal)
	editForm.Add("alltools", allVal)
	editForm.Set(mayLoginField, mayLoginYes)
	if rec := fx.postEdit(t, loginTok.ID, editForm); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit with may_login ticked: status %d, want 303", loginTok.ID, rec.Code)
	}
	if !tokenWithLabel(t, fx.store, "login-token").MayLogin {
		t.Error("saving an edit with may_login ticked cleared MayLogin")
	}

	// Unchecking the box on edit clears the flag and the badge.
	uncheckForm := fx.editForm(t, loginTok.ID, []string{selfVal}, nil)
	uncheckForm.Add("alltools", selfVal)
	if rec := fx.postEdit(t, loginTok.ID, uncheckForm); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit with may_login unticked: status %d, want 303", loginTok.ID, rec.Code)
	}
	if tokenWithLabel(t, fx.store, "login-token").MayLogin {
		t.Error("saving an edit with may_login unticked left MayLogin true")
	}
	list = fx.getTokens(t)
	if strings.Contains(tokenRow(t, list, "login-token"), badge) {
		t.Error("the Access cell still shows the login badge after unchecking MayLogin")
	}
	editPage = fx.editPage(t, loginTok.ID)
	if found, checked := checkboxIn(t, editPage, mayLoginField, mayLoginYes); !found || checked {
		t.Errorf("after unchecking MayLogin the edit page checkbox is found=%v checked=%v, want found=true checked=false", found, checked)
	}

	// Editing a token that was created without the flag can turn it on.
	plainEdit := fx.editForm(t, plainTok.ID, []string{selfVal}, nil)
	plainEdit.Add("alltools", selfVal)
	plainEdit.Set(mayLoginField, mayLoginYes)
	if rec := fx.postEdit(t, plainTok.ID, plainEdit); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /tokens/%d/edit with may_login ticked: status %d, want 303", plainTok.ID, rec.Code)
	}
	if !tokenWithLabel(t, fx.store, "plain-token").MayLogin {
		t.Error("saving an edit with may_login ticked did not set MayLogin")
	}
	list = fx.getTokens(t)
	if !strings.Contains(tokenRow(t, list, "plain-token"), badge) {
		t.Error("the Access cell does not show the login badge after MayLogin was ticked on edit")
	}
}

// TestMayLoginValidation: a refused submission keeps the login selection in the
// redisplayed form without committing it or bypassing existing validation.
func TestMayLoginValidation(t *testing.T) {
	fx := newTokensFixture(t)
	selfVal := ruleValue("health", store.GrantSelf)

	// A creation with an invalid label keeps the ticked box and stores nothing.
	form := fx.tokensForm(t, "", selfVal)
	form.Add("alltools", selfVal)
	form.Set(mayLoginField, mayLoginYes)
	rec := fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("POST /tokens with an invalid label and may_login: status %d, want 400", rec.Code)
	}
	page := body(t, rec)
	if found, checked := checkboxIn(t, page, mayLoginField, mayLoginYes); !found || !checked {
		t.Errorf("after a refused creation the may_login checkbox is found=%v checked=%v, want found=true checked=true", found, checked)
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after a refused creation, want 0", n)
	}
	for _, row := range auditRows(t, fx.store) {
		if row.Tool == "token-create" {
			t.Error("a refused creation wrote a token-create audit row")
		}
	}

	// A creation that names a service this daemon does not have is refused by
	// the existing scope validation, keeping the box ticked.
	unknownVal := ruleValue("nosuch", store.GrantSelf)
	form = fx.tokensForm(t, "refused-service", unknownVal)
	form.Add("alltools", unknownVal)
	form.Set(mayLoginField, mayLoginYes)
	rec = fx.send(t, http.MethodPost, "/tokens", form)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("POST /tokens with an unknown service and may_login: status %d, want 400", rec.Code)
	}
	page = body(t, rec)
	if !strings.Contains(page, unknownServiceText) {
		t.Errorf("POST /tokens with an unknown service does not say %q", unknownServiceText)
	}
	if found, checked := checkboxIn(t, page, mayLoginField, mayLoginYes); !found || !checked {
		t.Errorf("after a refused unknown-service creation the may_login checkbox is found=%v checked=%v, want found=true checked=true", found, checked)
	}
	if n := tokenCount(t, fx.store); n != 0 {
		t.Errorf("the store holds %d tokens after the refused unknown-service creation, want 0", n)
	}

	// A forged login option value is refused with a fixed sentence and stored
	// nothing, on creation.
	for _, bad := range []struct {
		name   string
		values []string
	}{
		{"wrong value", []string{"1"}},
		{"empty value", []string{""}},
		{"repeated value", []string{mayLoginYes, mayLoginYes}},
	} {
		form = fx.tokensForm(t, "bad-option "+bad.name, selfVal)
		form.Add("alltools", selfVal)
		form[mayLoginField] = bad.values
		rec = fx.send(t, http.MethodPost, "/tokens", form)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST /tokens with %s: status %d, want 400", bad.name, rec.Code)
			continue
		}
		page = body(t, rec)
		if !strings.Contains(page, mayLoginBadText) {
			t.Errorf("POST /tokens with %s does not show the fixed login option sentence", bad.name)
		}
		if found, checked := checkboxIn(t, page, mayLoginField, mayLoginYes); !found || checked {
			t.Errorf("after an invalid login option on creation the checkbox is found=%v checked=%v, want found=true checked=false", found, checked)
		}
		if n := tokenCount(t, fx.store); n != 0 {
			t.Errorf("the store holds %d tokens after an invalid login option, want 0", n)
		}
	}

	// A refused edit keeps the ticked selection but stores neither the option
	// nor the grant change.
	locked, _ := seedTokenWithAccess(t, fx.store, "locked-token", false, store.Grant{
		Service: "health", Selector: store.GrantSelf,
	})
	editPage := fx.editPage(t, locked.ID)
	rowsBefore := len(auditRows(t, fx.store))
	editForm := url.Values{
		"csrf":      {csrfOfPage(t, editPage)},
		"grant":     {selfVal},
		"may_login": {mayLoginYes},
	}
	rec = fx.postEdit(t, locked.ID, editForm) // no shown digest: stale form
	if rec.Code != http.StatusBadRequest {
		t.Errorf("POST edit without the shown digest and may_login ticked: status %d, want 400", rec.Code)
	}
	page = body(t, rec)
	if !strings.Contains(page, staleRuleFormText) {
		t.Errorf("the refused edit does not say %q", staleRuleFormText)
	}
	if found, checked := checkboxIn(t, page, mayLoginField, mayLoginYes); !found || !checked {
		t.Errorf("after a refused edit the may_login checkbox is found=%v checked=%v, want found=true checked=true", found, checked)
	}
	if tokenWithLabel(t, fx.store, "locked-token").MayLogin {
		t.Error("a refused edit committed MayLogin true")
	}
	wantGrants(t, fx.store, locked.ID, []store.Grant{
		{Service: "health", Selector: store.GrantSelf},
	})
	assertNoEditAudit(t, fx.store, rowsBefore)

	// A refused edit of a token that has MayLogin set keeps the box unticked
	// in the redisplayed form and leaves the stored flag true.
	open, _ := seedTokenWithAccess(t, fx.store, "open-token", true, store.Grant{
		Service: "health", Selector: store.GrantSelf,
	})
	editPage = fx.editPage(t, open.ID)
	if found, checked := checkboxIn(t, editPage, mayLoginField, mayLoginYes); !found || !checked {
		t.Errorf("the edit page of a MayLogin token is found=%v checked=%v, want found=true checked=true", found, checked)
	}
	rowsBefore = len(auditRows(t, fx.store))
	rec = fx.postEdit(t, open.ID, url.Values{
		"csrf":  {csrfOfPage(t, editPage)},
		"grant": {selfVal},
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("POST edit without the shown digest and may_login unticked: status %d, want 400", rec.Code)
	}
	page = body(t, rec)
	if found, checked := checkboxIn(t, page, mayLoginField, mayLoginYes); !found || checked {
		t.Errorf("after a refused unchecked edit the may_login checkbox is found=%v checked=%v, want found=true checked=false", found, checked)
	}
	if !tokenWithLabel(t, fx.store, "open-token").MayLogin {
		t.Error("a refused edit cleared MayLogin")
	}
	assertNoEditAudit(t, fx.store, rowsBefore)

	// A forged login option value on edit is refused with the fixed sentence,
	// keeps the submitted unticked box and leaves the stored flag true.
	editPage = fx.editPage(t, open.ID)
	rowsBefore = len(auditRows(t, fx.store))
	rec = fx.postEdit(t, open.ID, url.Values{
		"csrf":      {csrfOfPage(t, editPage)},
		"shown":     {shownField(t, editPage)},
		"grant":     {selfVal},
		"alltools":  {selfVal},
		"may_login": {"no"},
	})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("POST edit with an invalid login option: status %d, want 400", rec.Code)
	}
	page = body(t, rec)
	if !strings.Contains(page, mayLoginBadText) {
		t.Error("POST edit with an invalid login option does not show the fixed login option sentence")
	}
	if found, checked := checkboxIn(t, page, mayLoginField, mayLoginYes); !found || checked {
		t.Errorf("after an invalid login option on edit the checkbox is found=%v checked=%v, want found=true checked=false", found, checked)
	}
	if !tokenWithLabel(t, fx.store, "open-token").MayLogin {
		t.Error("a refused edit with an invalid login option cleared MayLogin")
	}
	assertNoEditAudit(t, fx.store, rowsBefore)
}

// TestEffectVisible: the grant selection shows the declared effect label of a
// tool beside its name, on the creation form and the edit form, and shows no
// effect label for a tool without one.
func TestEffectVisible(t *testing.T) {
	provider := tokensToolProvider{name: "health", tools: []service.Tool{
		{Name: "fine", Description: "Reads one fine. Opening confirms receipt.", Effect: "acknowledges receipt"},
		{Name: "fines", Description: "Lists fines. It does not pay."},
	}}
	fx := newToolTokensFixture(t, provider)
	const label = `<code>fine</code><span class="effect">acknowledges receipt</span><span class="meta">Reads one fine.</span>`

	page := fx.getTokens(t)
	if !strings.Contains(page, label) {
		t.Error("the grant selection of the creation form does not show the effect label of fine")
	}
	if strings.Contains(page, `<code>fines</code><span class="effect">`) {
		t.Error("the creation form shows an effect label for a tool without one")
	}

	tok, _ := seedToken(t, fx.store, tokenLabel, store.Grant{
		Service: "health", Selector: store.GrantSelf,
		Tools: []store.ToolAccess{{Name: "fine"}},
	})
	edit := fx.editPage(t, tok.ID)
	if !strings.Contains(edit, label) {
		t.Error("the grant selection of the edit form does not show the effect label of fine")
	}
	if strings.Contains(edit, `<code>fines</code><span class="effect">`) {
		t.Error("the edit form shows an effect label for a tool without one")
	}
}

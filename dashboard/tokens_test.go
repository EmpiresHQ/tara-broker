package dashboard

import (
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

	broker := taratest.NewFakeBroker(taratest.FakeService{
		Name:      "health",
		Title:     "Terviseportaal",
		State:     tara.StateConnected,
		Principal: &tara.Actor{ID: tokenPrincipal, Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
	})
	broker.SetActors("health", tokensBrokerActors())

	fx := &servicesFixture{clock: fakeportal.NewFakeClock(testStart), broker: broker}
	fx.attachDashboard(t, s)
	return fx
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
	d, err := New(Options{
		Broker: fx.broker,
		Store:  s,
		Clock:  fx.clock,
		Hosts:  []string{testHost},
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
	if !strings.Contains(row, "health: Jaan Tamm (CHILD1)") {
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
	if grants[0] != want {
		t.Errorf("the token's grant is not the one that was checked: service %q, principal %q, actor %q",
			grants[0].Service, grants[0].PrincipalID, grants[0].ActorID)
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
	if !strings.Contains(row, "health: Jaan Tamm (CHILD1)") {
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
	if !strings.Contains(row, "health: Jaan Tamm (CHILD1)") {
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
	if !strings.Contains(row, "health: "+tokenChild) {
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
		"Mari Tamm (SELF)",
		"Jaan Tamm (CHILD1)",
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

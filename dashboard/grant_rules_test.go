package dashboard

import (
	"bytes"
	"html/template"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

const (
	grantFormOwnerCode    = "60001019906"
	grantFormOtherCode    = "49001010001"
	grantFormChildCode    = "51203011234"
	grantFormTokenLabel   = "grant-form-token"
	grantFormOtherDisplay = "EE" + grantFormOtherCode
)

// grantFormFixture is a dashboard over a store and a fake broker, without any
// HTTP request or admin login: these tests call the model and decoder directly.
type grantFormFixture struct {
	d      *Dashboard
	store  *store.Store
	broker *taratest.FakeBroker
}

func newGrantFormFixture(t *testing.T, broker *taratest.FakeBroker, providers []service.Provider) *grantFormFixture {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.SetAdminHash(testAdminHash, testStart.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash: %v", err)
	}
	d, err := New(Options{
		Broker:   broker,
		Store:    s,
		Services: providers,
		Clock:    fakeportal.NewFakeClock(testStart),
		Hosts:    []string{testHost},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	unlockTestStore(t, s)
	return &grantFormFixture{d: d, store: s, broker: broker}
}

// seedGrantOwner stores one verified owner login of a service and returns the
// internal registry reference.
func seedGrantOwner(t *testing.T, s *store.Store, service, code, name string, at int64) int64 {
	t.Helper()
	if err := s.SetServiceEnabled(service, true, nil); err != nil {
		t.Fatalf("SetServiceEnabled for %q: %v", service, err)
	}
	err := s.SaveLogin(store.Principal{ID: code, Name: name}, store.Session{
		Service:     service,
		UserAgent:   "test-agent",
		ExpiresAt:   at + 3600,
		RefreshedAt: at,
		CreatedAt:   at,
		LoginPerson: true,
	})
	if err != nil {
		t.Fatalf("seeding a verified login for %q: %v", service, err)
	}
	lookup := code
	if service == "eesti" && strings.HasPrefix(lookup, "EE") {
		lookup = strings.TrimPrefix(lookup, "EE")
	}
	id, err := s.KnownIdentity(lookup)
	if err != nil {
		t.Fatalf("KnownIdentity for %q: %v", service, err)
	}
	return id.PersonID
}

// seedGrantChild caches a represented child on service under the principal and
// returns the child's internal registry reference.
func seedGrantChild(t *testing.T, s *store.Store, service, principalCode, childCode, childName string, at int64) int64 {
	t.Helper()
	rows := []store.ActorRow{
		{ID: principalCode, Name: "Owner", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: at},
		{ID: childCode, Name: childName, Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: at},
	}
	if err := s.ReplaceActors(service, principalCode, rows); err != nil {
		t.Fatalf("ReplaceActors for %q: %v", service, err)
	}
	id, err := s.KnownIdentity(childCode)
	if err != nil {
		t.Fatalf("KnownIdentity for the child of %q: %v", service, err)
	}
	return id.PersonID
}

func findGrantService(t *testing.T, m grantFormModel, name string) grantServiceChoice {
	t.Helper()
	for _, sc := range m.Services {
		if sc.Name == name {
			return sc
		}
	}
	t.Fatalf("the form has no block for the service %q", name)
	return grantServiceChoice{}
}

func findGrantChoice(t *testing.T, sc grantServiceChoice, selector string, personID int64) grantChoiceView {
	t.Helper()
	for _, c := range sc.Choices {
		if c.Selector == selector && c.PersonID == personID {
			return c
		}
	}
	t.Fatalf("the form of %q has no choice for the wanted scope", sc.Name)
	return grantChoiceView{}
}

func findSavedRule(t *testing.T, m grantFormModel, service, selector string, personID int64) grantRuleView {
	t.Helper()
	for _, r := range m.Rules {
		if r.Service == service && r.Selector == selector && r.PersonID == personID {
			return r
		}
	}
	t.Fatalf("the model has no saved rule for the wanted scope of %q", service)
	return grantRuleView{}
}

func findDecodedRule(t *testing.T, grants []store.Grant, service, selector string, personID int64) store.Grant {
	t.Helper()
	for _, g := range grants {
		if g.Service == service && g.Selector == selector && g.PersonID == personID {
			return g
		}
	}
	t.Fatalf("the decoded grants have no rule for the wanted scope of %q", service)
	return store.Grant{}
}

func sameTools(got, want []store.ToolAccess) bool {
	if (got == nil) != (want == nil) || len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func expectSingleProblem(t *testing.T, what string, grants []store.Grant, problems []string, want string) {
	t.Helper()
	if len(problems) != 1 || problems[0] != want {
		t.Errorf("%s: the submission did not return exactly the fixed refusal", what)
	}
	if len(grants) != 0 {
		t.Errorf("%s: a refused submission returned %d grants, want 0", what, len(grants))
	}
}

// TestEveryCatalogServiceSelectable proves that a disconnected fines service
// and a disabled eesti service remain selectable with an empty registry, that
// both symbolic options are always offered and that the decoder accepts them.
func TestEveryCatalogServiceSelectable(t *testing.T) {
	providers := []service.Provider{
		tokensToolProvider{name: "fines", tools: []service.Tool{
			{Name: "fine", Description: "Reads one fine."},
			{Name: "confirm", Description: "Confirms one fine as received.", Write: true},
		}},
		tokensToolProvider{name: "eesti", tools: []service.Tool{
			{Name: "overview", Description: "Reads the overview."},
		}},
	}
	broker := taratest.NewFakeBroker(
		taratest.FakeService{Name: "fines", Title: "Trahvid", State: tara.StateNotConnected},
		taratest.FakeService{Name: "eesti", Title: "eesti.ee", State: tara.StateDisabled},
	)
	fx := newGrantFormFixture(t, broker, providers)

	model, err := fx.d.grantFormModel(0)
	if err != nil {
		t.Fatalf("grantFormModel: %v", err)
	}
	if len(model.Services) != 2 {
		t.Fatalf("the form offers %d services, want 2", len(model.Services))
	}
	if model.Digest == "" {
		t.Error("the model has no digest")
	}
	if len(model.Rules) != 0 {
		t.Errorf("the new form carries %d saved rules, want 0", len(model.Rules))
	}
	if len(model.OwnerChoices) != 0 {
		t.Errorf("the new form carries %d owner choices, want 0", len(model.OwnerChoices))
	}
	if model.Services[0].Name != "fines" || model.Services[1].Name != "eesti" {
		t.Error("the form does not keep the catalog order of the services")
	}
	if model.Services[0].Disabled {
		t.Error("the disconnected fines service is marked disabled")
	}
	if !model.Services[1].Disabled {
		t.Error("the disabled eesti service is not marked disabled")
	}
	for _, sc := range model.Services {
		if len(sc.Choices) != 2 {
			t.Fatalf("%q offers %d choices with an empty registry, want 2 symbolic choices", sc.Name, len(sc.Choices))
		}
		if sc.Choices[0].Selector != store.GrantSelf || sc.Choices[1].Selector != store.GrantAllRepresented {
			t.Errorf("%q does not offer self and all represented as the two symbolic options", sc.Name)
		}
		wantTools := 2
		if sc.Name == "eesti" {
			wantTools = 1
		}
		for _, c := range sc.Choices {
			if c.Saved || c.Active || c.DormantReason != "" {
				t.Errorf("%q: a fresh choice unexpectedly carries a saved or activation state", sc.Name)
			}
			if c.Label == "" || c.Scope == "" {
				t.Errorf("%q: a choice has no label or scope text", sc.Name)
			}
			if !c.AllTools {
				t.Errorf("%q: a fresh choice does not default to all tools", sc.Name)
			}
			if len(c.Tools) != wantTools {
				t.Errorf("%q: a choice lists %d tools, want %d", sc.Name, len(c.Tools), wantTools)
			}
			for _, tool := range c.Tools {
				if tool.Value != c.Value+grantSeparator+tool.Name {
					t.Errorf("%q: a tool value does not carry its scope and tool name", sc.Name)
				}
			}
		}
		if sc.Choices[0].Scope == sc.Choices[1].Scope {
			t.Errorf("%q: the two symbolic scopes do not differ in scope text", sc.Name)
		}
	}
	allRepScope := findGrantChoice(t, findGrantService(t, model, "eesti"), store.GrantAllRepresented, 0).Scope
	for _, want := range []string{
		"Every eligible represented person",
		"including people added later",
		"Excludes the owner, organizations, and removed or refused actors",
	} {
		if !strings.Contains(allRepScope, want) {
			t.Error("the all-represented scope does not state the displayed eligibility and exclusions")
		}
	}

	finesSelf := grantRuleValue("fines", store.GrantSelf, 0)
	finesAll := grantRuleValue("fines", store.GrantAllRepresented, 0)
	eestiSelf := grantRuleValue("eesti", store.GrantSelf, 0)
	eestiAll := grantRuleValue("eesti", store.GrantAllRepresented, 0)
	post := url.Values{
		"shown":    {model.Digest},
		"grant":    {finesSelf, finesAll, eestiSelf, eestiAll},
		"alltools": {finesSelf, finesAll, eestiSelf, eestiAll},
		"write":    {eestiAll},
	}
	grants, problems, err := fx.d.decodeGrantForm(0, post)
	if err != nil {
		t.Fatalf("decodeGrantForm: %v", err)
	}
	if len(problems) != 0 {
		t.Fatalf("decoding the symbolic choices returned %d problems, want 0", len(problems))
	}
	if len(grants) != 4 {
		t.Fatalf("decoded %d rules, want 4", len(grants))
	}
	for _, want := range []struct{ service, selector string }{
		{"fines", store.GrantSelf},
		{"fines", store.GrantAllRepresented},
		{"eesti", store.GrantSelf},
		{"eesti", store.GrantAllRepresented},
	} {
		g := findDecodedRule(t, grants, want.service, want.selector, 0)
		if g.OwnerID != 0 {
			t.Errorf("%s: a rule with no verified owner carries a nonzero pin", want.service)
		}
		if g.PrincipalID != "" || g.ActorID != "" {
			t.Errorf("%s: a selector rule carries a principal or actor id", want.service)
		}
		if g.Tools != nil {
			t.Errorf("%s: an all-tools rule carries a tool list", want.service)
		}
		wantWrite := want.service == "eesti" && want.selector == store.GrantAllRepresented
		if g.Write != wantWrite {
			t.Errorf("%s: the decoded write flag differs from the submission", want.service)
		}
	}
}

// TestGrantFormKnownElsewhere offers a person learned from health under every
// catalog service, labels the choice with the prettified name and personal
// code, keeps the code out of the form value and accepts that scope.
func TestGrantFormKnownElsewhere(t *testing.T) {
	broker := taratest.NewFakeBroker(
		taratest.FakeService{Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: grantFormOwnerCode, Name: "MARI TAMM", Kind: "person", Relation: "SELF"}},
		taratest.FakeService{Name: "fines", Title: "Trahvid", State: tara.StateNotConnected},
	)
	providers := []service.Provider{
		tokensToolProvider{name: "fines", tools: []service.Tool{{Name: "fine", Description: "Reads one fine."}}},
	}
	fx := newGrantFormFixture(t, broker, providers)
	ownerID := seedGrantOwner(t, fx.store, "health", grantFormOwnerCode, "MARI TAMM", testStart.Unix())
	childID := seedGrantChild(t, fx.store, "health", grantFormOwnerCode, grantFormChildCode, "Jaan <Tamm>", testStart.Unix())

	model, err := fx.d.grantFormModel(0)
	if err != nil {
		t.Fatalf("grantFormModel: %v", err)
	}
	fines := findGrantService(t, model, "fines")
	if len(fines.Choices) != 4 {
		t.Fatalf("fines offers %d choices over two known people, want 4", len(fines.Choices))
	}
	childChoice := findGrantChoice(t, fines, store.GrantPerson, childID)
	if childChoice.Value != grantRuleValue("fines", store.GrantPerson, childID) {
		t.Error("the named choice does not use the internal registry reference as its value")
	}
	if strings.Contains(childChoice.Value, grantFormChildCode) {
		t.Error("the form value carries the personal code")
	}
	if !strings.Contains(childChoice.Label, "Jaan <Tamm>") {
		t.Error("the person label does not carry the prettified name")
	}
	if !strings.Contains(childChoice.Label, grantFormChildCode) {
		t.Error("the person label does not carry the personal code")
	}
	if !strings.Contains(childChoice.Scope, "Jaan <Tamm>") {
		t.Error("the named scope text does not name the person")
	}
	ownerChoice := findGrantChoice(t, fines, store.GrantPerson, ownerID)
	if !strings.Contains(ownerChoice.Label, "Mari Tamm") {
		t.Error("the owner label does not prettify an all-capitals name")
	}
	if !strings.Contains(ownerChoice.Label, grantFormOwnerCode) {
		t.Error("the owner label does not carry the personal code")
	}
	if len(model.OwnerChoices) != 1 || model.OwnerChoices[0].PersonID != ownerID {
		t.Error("the sole verified owner is not offered as the one owner choice")
	}
	if !strings.Contains(model.OwnerChoices[0].Label, grantFormOwnerCode) {
		t.Error("the owner choice label does not carry the personal code")
	}

	// The label is plain text: rendering the model escapes the name so markup
	// in a portal name cannot become page markup.
	tmpl := template.Must(template.New("labels").Parse(`{{range .Services}}{{range .Choices}}{{.Label}}|{{end}}{{end}}`))
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, model); err != nil {
		t.Fatalf("rendering the labels: %v", err)
	}
	rendered := buf.String()
	if !strings.Contains(rendered, "Jaan &lt;Tamm&gt;") {
		t.Error("the rendered label does not escape the name")
	}
	if strings.Contains(rendered, "Jaan <Tamm>") {
		t.Error("the rendered label contains the unescaped name")
	}

	value := grantRuleValue("fines", store.GrantPerson, childID)
	post := url.Values{
		"shown": {model.Digest},
		"grant": {value},
		"tool":  {value + grantSeparator + "fine"},
	}
	grants, problems, err := fx.d.decodeGrantForm(0, post)
	if err != nil {
		t.Fatalf("decodeGrantForm: %v", err)
	}
	if len(problems) != 0 {
		t.Fatalf("decoding a person learned elsewhere returned %d problems, want 0", len(problems))
	}
	if len(grants) != 1 {
		t.Fatalf("decoded %d rules, want 1", len(grants))
	}
	g := grants[0]
	if g.Service != "fines" || g.Selector != store.GrantPerson || g.PersonID != childID {
		t.Error("the decoded rule does not carry the exact service, selector and registry reference")
	}
	if g.OwnerID != ownerID {
		t.Error("the sole verified owner was not pinned automatically")
	}
	if !sameTools(g.Tools, []store.ToolAccess{{Name: "fine"}}) {
		t.Error("the decoded rule does not carry exactly the chosen tool")
	}
	if g.Write || g.PrincipalID != "" || g.ActorID != "" {
		t.Error("the decoded person rule carries a stray write flag or local ids")
	}
}

// TestRuleFormRejectsForgery checks the strict selector, tool, write, owner pin
// and digest validation, and that only a genuine saved-settings change makes an
// otherwise valid edit stale.
func TestRuleFormRejectsForgery(t *testing.T) {
	broker := taratest.NewFakeBroker(
		taratest.FakeService{Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: grantFormOwnerCode, Name: "MARI TAMM", Kind: "person", Relation: "SELF"}},
		taratest.FakeService{Name: "eesti", Title: "eesti.ee", State: tara.StateConnected,
			Principal: &tara.Actor{ID: grantFormOtherDisplay, Name: "Matti Mets", Kind: "person", Relation: "SELF"}},
		taratest.FakeService{Name: "fines", Title: "Trahvid", State: tara.StateNotConnected},
	)
	providers := []service.Provider{
		tokensToolProvider{name: "health", tools: []service.Tool{
			{Name: "profile", Description: "Reads the profile."},
			{Name: "book", Description: "Books an appointment.", Write: true},
		}},
		tokensToolProvider{name: "eesti", tools: []service.Tool{
			{Name: "overview", Description: "Reads the overview."},
		}},
		tokensToolProvider{name: "fines", tools: []service.Tool{
			{Name: "fine", Description: "Reads one fine."},
			{Name: "confirm", Description: "Confirms one fine as received.", Write: true},
		}},
	}
	fx := newGrantFormFixture(t, broker, providers)
	ownerID := seedGrantOwner(t, fx.store, "health", grantFormOwnerCode, "MARI TAMM", testStart.Unix())
	otherID := seedGrantOwner(t, fx.store, "eesti", grantFormOtherDisplay, "Matti Mets", testStart.Unix())
	childID := seedGrantChild(t, fx.store, "health", grantFormOwnerCode, grantFormChildCode, "Jaan Tamm", testStart.Unix())

	tok, _ := seedToken(t, fx.store, grantFormTokenLabel,
		store.Grant{Service: "fines", Selector: store.GrantAllRepresented, OwnerID: ownerID},
		store.Grant{
			Service: "health", Selector: store.GrantSelf, OwnerID: ownerID,
			Tools: []store.ToolAccess{{Name: "profile"}},
		},
	)

	model, err := fx.d.grantFormModel(tok.ID)
	if err != nil {
		t.Fatalf("grantFormModel: %v", err)
	}
	if model.Digest == "" {
		t.Fatal("the edit model has no digest")
	}
	if len(model.OwnerChoices) != 2 {
		t.Fatalf("the model offers %d owner choices, want 2", len(model.OwnerChoices))
	}
	healthRule := findSavedRule(t, model, "health", store.GrantSelf, 0)
	if !healthRule.Active || healthRule.ActiveMatches != 1 || healthRule.DormantReason != "" {
		t.Error("the active health self rule is not shown as active for one identity")
	}
	if healthRule.OwnerID != ownerID || healthRule.AllTools || healthRule.Write {
		t.Error("the saved health rule does not carry its pin and limited read state")
	}
	if healthRule.Scope != grantSelfScope || healthRule.Label != ruleSelfLabel {
		t.Error("the saved health rule does not carry the self scope and label")
	}
	if !sameTools(healthRule.Tools, []store.ToolAccess{{Name: "profile"}}) {
		t.Error("the saved health rule does not carry exactly its stored tool list")
	}
	finesRule := findSavedRule(t, model, "fines", store.GrantAllRepresented, 0)
	if finesRule.Active || finesRule.ActiveMatches != 0 {
		t.Error("a rule of a disabled service is shown as active")
	}
	if finesRule.DormantReason != dormantServiceDisabled {
		t.Error("the rule of a disabled service does not name the disabled dormant reason")
	}
	if finesRule.Scope != grantAllRepresentedScope || finesRule.Label != ruleAllRepresentedLabel {
		t.Error("the saved fines rule does not carry the all-represented scope and label")
	}
	healthService := findGrantService(t, model, "health")
	healthChoice := findGrantChoice(t, healthService, store.GrantSelf, 0)
	if !healthChoice.Saved || healthChoice.AllTools || healthChoice.OwnerID != ownerID {
		t.Error("the saved health choice does not carry its saved state")
	}
	if healthChoice.DormantReason != "" || !healthChoice.Active || healthChoice.ActiveMatches != 1 {
		t.Error("the saved health choice does not carry its active state")
	}
	if len(healthChoice.Tools) != 2 {
		t.Fatalf("the health choice lists %d tools, want 2", len(healthChoice.Tools))
	}
	if !healthChoice.Tools[0].Checked || healthChoice.Tools[1].Checked {
		t.Error("the saved tool list does not tick exactly the stored tool")
	}

	healthSelf := grantRuleValue("health", store.GrantSelf, 0)
	finesAllSaved := grantRuleValue("fines", store.GrantAllRepresented, 0)
	basePost := func() url.Values {
		return url.Values{
			"shown":    {model.Digest},
			"grant":    {healthSelf, finesAllSaved},
			"tool":     {healthSelf + grantSeparator + "profile"},
			"alltools": {finesAllSaved},
		}
	}

	grants, problems, err := fx.d.decodeGrantForm(tok.ID, basePost())
	if err != nil {
		t.Fatalf("decodeGrantForm: %v", err)
	}
	if len(problems) != 0 {
		t.Fatalf("decoding the saved rules returned %d problems, want 0", len(problems))
	}
	if len(grants) != 2 {
		t.Fatalf("decoded %d rules, want 2", len(grants))
	}
	gotHealth := findDecodedRule(t, grants, "health", store.GrantSelf, 0)
	if gotHealth.OwnerID != ownerID || gotHealth.Write || !sameTools(gotHealth.Tools, []store.ToolAccess{{Name: "profile"}}) {
		t.Error("the decoded health rule does not keep its pin and limited tool list")
	}
	gotFines := findDecodedRule(t, grants, "fines", store.GrantAllRepresented, 0)
	if gotFines.OwnerID != ownerID || gotFines.Write || gotFines.Tools != nil {
		t.Error("the decoded fines rule does not keep its pin and all-tools state")
	}

	// A new rule with an explicit verified owner candidate is accepted.
	newRule := grantRuleValue("fines", store.GrantSelf, 0)
	post := url.Values{
		"shown":    {model.Digest},
		"grant":    {newRule},
		"alltools": {newRule},
		"owner":    {strconv.FormatInt(otherID, 10)},
	}
	grants, problems, err = fx.d.decodeGrantForm(tok.ID, post)
	if err != nil {
		t.Fatalf("decodeGrantForm with an owner choice: %v", err)
	}
	if len(problems) != 0 || len(grants) != 1 {
		t.Fatalf("a valid explicit owner choice returned %d problems and %d rules, want 0 and 1", len(problems), len(grants))
	}
	if grants[0].OwnerID != otherID {
		t.Error("the decoded rule does not carry the chosen verified owner pin")
	}

	forgedPerson := "fines" + grantSeparator + store.GrantPerson + grantSeparator + "999999"
	nonCanonical := "fines" + grantSeparator + store.GrantPerson + grantSeparator + "0" + strconv.FormatInt(childID, 10)
	nonNumeric := "fines" + grantSeparator + store.GrantPerson + grantSeparator + "actor-jaan"
	unknownService := "bogus" + grantSeparator + store.GrantSelf
	unknownSelector := "fines" + grantSeparator + "owner"
	finesAll := grantRuleValue("fines", store.GrantAllRepresented, 0)

	cases := []struct {
		name string
		post url.Values
		want string
	}{
		{
			name: "forged person reference",
			post: url.Values{"shown": {model.Digest}, "grant": {forgedPerson}, "alltools": {forgedPerson}},
			want: unknownPersonText,
		},
		{
			name: "non-canonical person reference",
			post: url.Values{"shown": {model.Digest}, "grant": {nonCanonical}, "alltools": {nonCanonical}},
			want: malformedRuleText,
		},
		{
			name: "non-numeric person reference",
			post: url.Values{"shown": {model.Digest}, "grant": {nonNumeric}, "alltools": {nonNumeric}},
			want: malformedRuleText,
		},
		{
			name: "unknown service",
			post: url.Values{"shown": {model.Digest}, "grant": {unknownService}, "alltools": {unknownService}},
			want: unknownServiceText,
		},
		{
			name: "unknown selector",
			post: url.Values{"shown": {model.Digest}, "grant": {unknownSelector}},
			want: malformedRuleText,
		},
		{
			name: "duplicate selector",
			post: url.Values{"shown": {model.Digest}, "grant": {newRule, newRule}, "alltools": {newRule}},
			want: malformedRuleText,
		},
		{
			name: "substituted service tool pair",
			post: url.Values{
				"shown": {model.Digest}, "grant": {newRule}, "alltools": {newRule},
				"tool": {newRule + grantSeparator + "profile"},
			},
			want: unknownToolText,
		},
		{
			name: "tool for an unchosen rule",
			post: url.Values{
				"shown": {model.Digest}, "grant": {newRule}, "alltools": {newRule},
				"tool": {healthSelf + grantSeparator + "profile"},
			},
			want: toolWithoutGrantText,
		},
		{
			name: "all tools for an unchosen rule",
			post: url.Values{
				"shown": {model.Digest}, "grant": {newRule}, "alltools": {newRule, finesAll},
			},
			want: toolWithoutGrantText,
		},
		{
			name: "tool write without its tool use",
			post: url.Values{
				"shown": {model.Digest}, "grant": {newRule},
				"tool":      {newRule + grantSeparator + "confirm"},
				"toolwrite": {newRule + grantSeparator + "fine"},
			},
			want: toolWriteText,
		},
		{
			name: "tool write on a read-only tool",
			post: url.Values{
				"shown": {model.Digest}, "grant": {newRule},
				"tool":      {newRule + grantSeparator + "fine"},
				"toolwrite": {newRule + grantSeparator + "fine"},
			},
			want: toolWriteText,
		},
		{
			name: "rule write on a limited rule",
			post: url.Values{
				"shown": {model.Digest}, "grant": {newRule},
				"tool":  {newRule + grantSeparator + "fine"},
				"write": {newRule},
				"owner": {strconv.FormatInt(otherID, 10)},
			},
			want: toolWriteText,
		},
		{
			name: "write for an unchosen rule",
			post: url.Values{
				"shown": {model.Digest}, "grant": {newRule}, "alltools": {newRule},
				"write": {finesAll},
			},
			want: writeWithoutGrantText,
		},
		{
			name: "limited rule without a tool",
			post: url.Values{
				"shown": {model.Digest}, "grant": {newRule},
				"owner": {strconv.FormatInt(otherID, 10)},
			},
			want: noToolChosenText,
		},
		{
			name: "owner is not a candidate",
			post: url.Values{
				"shown": {model.Digest}, "grant": {newRule}, "alltools": {newRule},
				"owner": {strconv.FormatInt(childID, 10)},
			},
			want: ownerUnknownText,
		},
		{
			name: "owner is not a number",
			post: url.Values{
				"shown": {model.Digest}, "grant": {newRule}, "alltools": {newRule},
				"owner": {"child"},
			},
			want: ownerUnknownText,
		},
		{
			name: "two owner values",
			post: url.Values{
				"shown": {model.Digest}, "grant": {newRule}, "alltools": {newRule},
				"owner": {strconv.FormatInt(ownerID, 10), strconv.FormatInt(otherID, 10)},
			},
			want: ownerChoiceText,
		},
		{
			name: "no owner chosen among two candidates",
			post: url.Values{"shown": {model.Digest}, "grant": {newRule}, "alltools": {newRule}},
			want: ownerChoiceText,
		},
		{
			name: "foreign digest",
			post: func() url.Values {
				p := url.Values{"shown": {"0000000000000000"}, "grant": {newRule}, "alltools": {newRule}}
				return p
			}(),
			want: staleRuleFormText,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			grants, problems, err := fx.d.decodeGrantForm(tok.ID, tc.post)
			if err != nil {
				t.Fatalf("decodeGrantForm: %v", err)
			}
			expectSingleProblem(t, tc.name, grants, problems, tc.want)
		})
	}

	// A genuine change of the saved grants changes the digest and makes the
	// earlier submission stale.
	current, err := fx.store.GrantsOf(tok.ID)
	if err != nil {
		t.Fatalf("GrantsOf: %v", err)
	}
	updated := append(append([]store.Grant(nil), current...), store.Grant{
		Service: "eesti", Selector: store.GrantSelf, OwnerID: otherID,
	})
	if err := fx.store.ReplaceGrants(tok.ID, updated, testStart.Unix(), nil); err != nil {
		t.Fatalf("ReplaceGrants: %v", err)
	}
	rebuilt, err := fx.d.grantFormModel(tok.ID)
	if err != nil {
		t.Fatalf("grantFormModel after edit: %v", err)
	}
	if rebuilt.Digest == model.Digest {
		t.Error("the digest did not change after the saved settings changed")
	}
	grants, problems, err = fx.d.decodeGrantForm(tok.ID, basePost())
	if err != nil {
		t.Fatalf("decodeGrantForm on a stale form: %v", err)
	}
	expectSingleProblem(t, "genuine stale edit", grants, problems, staleRuleFormText)
}

// TestStatusChangeDoesNotInvalidateForm proves that only connection state
// changes between rendering and submitting: the digest stays valid while the
// dormant reason follows the new state.
func TestStatusChangeDoesNotInvalidateForm(t *testing.T) {
	broker := taratest.NewFakeBroker(
		taratest.FakeService{Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: grantFormOwnerCode, Name: "MARI TAMM", Kind: "person", Relation: "SELF"}},
		taratest.FakeService{Name: "fines", Title: "Trahvid", State: tara.StateNotConnected},
	)
	providers := []service.Provider{
		tokensToolProvider{name: "health", tools: []service.Tool{{Name: "profile", Description: "Reads the profile."}}},
		tokensToolProvider{name: "fines", tools: []service.Tool{{Name: "fine", Description: "Reads one fine."}}},
	}
	fx := newGrantFormFixture(t, broker, providers)
	ownerID := seedGrantOwner(t, fx.store, "health", grantFormOwnerCode, "MARI TAMM", testStart.Unix())
	if err := fx.store.SetServiceEnabled("fines", true, nil); err != nil {
		t.Fatalf("SetServiceEnabled fines: %v", err)
	}
	tok, _ := seedToken(t, fx.store, grantFormTokenLabel,
		store.Grant{Service: "health", Selector: store.GrantSelf},
		store.Grant{Service: "fines", Selector: store.GrantAllRepresented},
	)

	before, err := fx.d.grantFormModel(tok.ID)
	if err != nil {
		t.Fatalf("grantFormModel before: %v", err)
	}
	if before.Digest == "" {
		t.Fatal("the model has no digest")
	}
	ruleHealth := findSavedRule(t, before, "health", store.GrantSelf, 0)
	if !ruleHealth.Active || ruleHealth.ActiveMatches != 1 || ruleHealth.DormantReason != "" {
		t.Error("the connected health self rule is not shown as active")
	}
	ruleFines := findSavedRule(t, before, "fines", store.GrantAllRepresented, 0)
	if ruleFines.Active {
		t.Error("the rule of a disconnected service is shown as active")
	}
	if ruleFines.DormantReason != dormantServiceNotConnected {
		t.Error("the disconnected rule does not name the not-connected dormant reason")
	}
	if ruleHealth.OwnerID != ownerID || ruleFines.OwnerID != ownerID {
		t.Error("the saved rules do not carry the sole verified owner pin")
	}

	healthSelf := grantRuleValue("health", store.GrantSelf, 0)
	finesAll := grantRuleValue("fines", store.GrantAllRepresented, 0)
	post := url.Values{
		"shown":    {before.Digest},
		"grant":    {healthSelf, finesAll},
		"alltools": {healthSelf, finesAll},
	}

	// Disconnect health and connect fines as the same identity between the
	// rendering and the submission.
	setGrantFormStatus(t, broker, "health", tara.StateNotConnected, "")
	setGrantFormStatus(t, broker, "fines", tara.StateConnected, grantFormOwnerCode)

	after, err := fx.d.grantFormModel(tok.ID)
	if err != nil {
		t.Fatalf("grantFormModel after: %v", err)
	}
	if after.Digest != before.Digest {
		t.Error("a pure connection state change invalidated the form digest")
	}
	afterHealth := findSavedRule(t, after, "health", store.GrantSelf, 0)
	if afterHealth.Active || afterHealth.DormantReason != dormantServiceNotConnected {
		t.Error("the disconnected health rule does not show the not-connected dormant reason")
	}
	afterFines := findSavedRule(t, after, "fines", store.GrantAllRepresented, 0)
	if afterFines.Active {
		t.Error("a rule without a stored principal is shown as active")
	}
	if afterFines.DormantReason != dormantPrincipalUnproven {
		t.Error("the connected rule without a stored principal does not name the unproven-principal dormant reason")
	}

	grants, problems, err := fx.d.decodeGrantForm(tok.ID, post)
	if err != nil {
		t.Fatalf("decodeGrantForm after the status change: %v", err)
	}
	if len(problems) != 0 {
		t.Fatalf("the earlier form returned %d problems after a status change, want 0", len(problems))
	}
	if len(grants) != 2 {
		t.Fatalf("decoded %d rules after the status change, want 2", len(grants))
	}
	for _, selector := range []string{store.GrantSelf, store.GrantAllRepresented} {
		service := "health"
		if selector == store.GrantAllRepresented {
			service = "fines"
		}
		g := findDecodedRule(t, grants, service, selector, 0)
		if g.OwnerID != ownerID || g.Tools != nil {
			t.Error("a decoded rule lost its owner pin or all-tools state")
		}
		if g.PrincipalID != "" || g.ActorID != "" {
			t.Error("a decoded selector rule carries local ids")
		}
	}
}

// TestRuleActivationCountsDistinctActors proves that overlapping rules over
// the same represented child each count the child once, not once per duplicate
// expansion produced by the other rule.
func TestRuleActivationCountsDistinctActors(t *testing.T) {
	broker := taratest.NewFakeBroker(
		taratest.FakeService{Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: grantFormOwnerCode, Name: "MARI TAMM", Kind: "person", Relation: "SELF"}},
	)
	providers := []service.Provider{
		tokensToolProvider{name: "health", tools: []service.Tool{{Name: "profile", Description: "Reads the profile."}}},
	}
	fx := newGrantFormFixture(t, broker, providers)
	ownerID := seedGrantOwner(t, fx.store, "health", grantFormOwnerCode, "MARI TAMM", testStart.Unix())
	childID := seedGrantChild(t, fx.store, "health", grantFormOwnerCode, grantFormChildCode, "Jaan Tamm", testStart.Unix())
	tok, _ := seedToken(t, fx.store, "activation-distinct",
		store.Grant{Service: "health", Selector: store.GrantPerson, PersonID: childID, OwnerID: ownerID},
		store.Grant{Service: "health", Selector: store.GrantAllRepresented, OwnerID: ownerID},
	)
	model, err := fx.d.grantFormModel(tok.ID)
	if err != nil {
		t.Fatalf("grantFormModel: %v", err)
	}
	personRule := findSavedRule(t, model, "health", store.GrantPerson, childID)
	if !personRule.Active || personRule.ActiveMatches != 1 {
		t.Errorf("the named-child rule reports %d active matches for one child, want 1", personRule.ActiveMatches)
	}
	allRule := findSavedRule(t, model, "health", store.GrantAllRepresented, 0)
	if !allRule.Active || allRule.ActiveMatches != 1 {
		t.Errorf("the all-represented rule reports %d active matches for one child, want 1", allRule.ActiveMatches)
	}
}

// TestRuleActivationChecksRuleOwner proves that a rule pinned to another owner
// is dormant even when another rule's expansion matches the same child.
func TestRuleActivationChecksRuleOwner(t *testing.T) {
	broker := taratest.NewFakeBroker(
		taratest.FakeService{Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: grantFormOwnerCode, Name: "MARI TAMM", Kind: "person", Relation: "SELF"}},
		taratest.FakeService{Name: "eesti", Title: "eesti.ee", State: tara.StateConnected,
			Principal: &tara.Actor{ID: grantFormOtherDisplay, Name: "Matti Mets", Kind: "person", Relation: "SELF"}},
	)
	providers := []service.Provider{
		tokensToolProvider{name: "health", tools: []service.Tool{{Name: "profile", Description: "Reads the profile."}}},
		tokensToolProvider{name: "eesti", tools: []service.Tool{{Name: "overview", Description: "Reads the overview."}}},
	}
	fx := newGrantFormFixture(t, broker, providers)
	ownerID := seedGrantOwner(t, fx.store, "health", grantFormOwnerCode, "MARI TAMM", testStart.Unix())
	otherID := seedGrantOwner(t, fx.store, "eesti", grantFormOtherDisplay, "Matti Mets", testStart.Unix())
	childID := seedGrantChild(t, fx.store, "health", grantFormOwnerCode, grantFormChildCode, "Jaan Tamm", testStart.Unix())
	tok, _ := seedToken(t, fx.store, "activation-owner",
		store.Grant{Service: "health", Selector: store.GrantAllRepresented, OwnerID: ownerID},
		store.Grant{Service: "health", Selector: store.GrantPerson, PersonID: childID, OwnerID: otherID},
	)
	model, err := fx.d.grantFormModel(tok.ID)
	if err != nil {
		t.Fatalf("grantFormModel: %v", err)
	}
	goodRule := findSavedRule(t, model, "health", store.GrantAllRepresented, 0)
	if !goodRule.Active || goodRule.ActiveMatches != 1 {
		t.Errorf("the correctly pinned rule reports %d active matches, want 1", goodRule.ActiveMatches)
	}
	wrongOwner := findSavedRule(t, model, "health", store.GrantPerson, childID)
	if wrongOwner.Active || wrongOwner.ActiveMatches != 0 {
		t.Errorf("the rule pinned to another owner reports %d active matches, want 0", wrongOwner.ActiveMatches)
	}
	if wrongOwner.DormantReason != dormantOwnerMismatch {
		t.Error("the rule pinned to another owner does not name the owner-mismatch dormant reason")
	}
}

// setGrantFormStatus changes only the connection state of one fake service.
func setGrantFormStatus(t *testing.T, b *taratest.FakeBroker, service string, state tara.State, principalID string) {
	t.Helper()
	st, err := b.Status(service)
	if err != nil {
		t.Fatalf("Status for %q: %v", service, err)
	}
	st.State = state
	st.Reason = ""
	st.Principal = nil
	if state == tara.StateNotConnected {
		st.Reason = "never"
	}
	if principalID != "" {
		st.Principal = &tara.Actor{ID: principalID, Name: "MARI TAMM", Kind: "person", Relation: "SELF"}
	}
	b.SetStatus(st)
	if _, err := b.Status(service); err != nil {
		t.Fatalf("Status after SetStatus for %q: %v", service, err)
	}
}

// TestOwnerChoiceAppliesOnlyToNewRules covers the E19-T8e rework: choosing a
// different verified owner for a new rule keeps the existing rules' owner pins
// and permissions unchanged.
func TestOwnerChoiceAppliesOnlyToNewRules(t *testing.T) {
	broker := taratest.NewFakeBroker(
		taratest.FakeService{Name: "health", Title: "Terviseportaal", State: tara.StateConnected,
			Principal: &tara.Actor{ID: grantFormOwnerCode, Name: "MARI TAMM", Kind: "person", Relation: "SELF"}},
		taratest.FakeService{Name: "eesti", Title: "eesti.ee", State: tara.StateConnected,
			Principal: &tara.Actor{ID: grantFormOtherDisplay, Name: "Matti Mets", Kind: "person", Relation: "SELF"}},
		taratest.FakeService{Name: "fines", Title: "Trahvid", State: tara.StateNotConnected},
	)
	fx := newGrantFormFixture(t, broker, nil)
	ownerID := seedGrantOwner(t, fx.store, "health", grantFormOwnerCode, "MARI TAMM", testStart.Unix())
	otherID := seedGrantOwner(t, fx.store, "eesti", grantFormOtherDisplay, "Matti Mets", testStart.Unix())
	healthSelf := ruleValue("health", store.GrantSelf)
	finesAll := ruleValue("fines", store.GrantAllRepresented)
	eestiSelf := ruleValue("eesti", store.GrantSelf)
	tok, _ := seedToken(t, fx.store, grantFormTokenLabel,
		store.Grant{Service: "health", Selector: store.GrantSelf, OwnerID: ownerID},
		store.Grant{Service: "fines", Selector: store.GrantAllRepresented, OwnerID: ownerID},
	)
	model, err := fx.d.grantFormModel(tok.ID)
	if err != nil {
		t.Fatalf("grantFormModel: %v", err)
	}
	post := url.Values{
		"shown":    {model.Digest},
		"grant":    {healthSelf, finesAll, eestiSelf},
		"alltools": {healthSelf, finesAll, eestiSelf},
		"owner":    {strconv.FormatInt(otherID, 10)},
	}
	grants, problems, err := fx.d.decodeGrantForm(tok.ID, post)
	if err != nil {
		t.Fatalf("decodeGrantForm: %v", err)
	}
	if len(problems) != 0 {
		t.Fatalf("adding a differently pinned rule reported %d problems, want 0", len(problems))
	}
	if len(grants) != 3 {
		t.Fatalf("decoded %d rules, want the two retained permissions and the new one", len(grants))
	}
	if got := findDecodedRule(t, grants, "health", store.GrantSelf, 0); got.OwnerID != ownerID {
		t.Error("the existing health rule did not keep its owner pin")
	}
	if got := findDecodedRule(t, grants, "fines", store.GrantAllRepresented, 0); got.OwnerID != ownerID {
		t.Error("the existing fines rule did not keep its owner pin")
	}
	if got := findDecodedRule(t, grants, "eesti", store.GrantSelf, 0); got.OwnerID != otherID {
		t.Error("the new rule did not take the chosen verified owner")
	}
}

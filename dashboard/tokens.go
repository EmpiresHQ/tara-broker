package dashboard

import (
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The tokens page: the agent tokens the store holds, the form that creates one,
// the form that edits the grants of one and the POST that revokes one. A token
// string is written to exactly one response and to nothing else: not to the
// audit, not to a log, not to a URL, and never to the edit page, which changes
// only the grants of the token it already has. The router is the only reader of
// the tokens table that ever sees a hash; this page sees the label, the grants
// and the times.

const (
	// tokenLabelMax is the longest label the creation form accepts.
	tokenLabelMax = 64
	// grantSeparator separates the three parts of the value of one grant
	// checkbox: service, principal and actor.
	grantSeparator = "|"
)

// Texts the tokens page writes itself. They never quote the store or a portal.
const (
	// labelText explains the shape a label must have.
	labelText = "The label must be 1 to 64 characters: letters, digits, space, - and _."
	// grantRequiredText is shown when a creation form names no identity.
	grantRequiredText = "Choose at least one identity to grant."
	// malformedGrantText is shown when a grant value does not name a service,
	// a principal and an actor.
	malformedGrantText = "A grant is incomplete. Reload the page and choose again."
	// unknownServiceText is shown when a grant names a service this daemon does
	// not have.
	unknownServiceText = "A grant names a service this daemon does not have. Reload the page."
	// unknownIdentityText is shown when a grant names an identity the service
	// does not list any more.
	unknownIdentityText = "The service does not list that identity. Reload the page."
	// unreadableServiceText is shown when the broker cannot say what a service
	// is: the submission is refused rather than stored with a guess.
	unreadableServiceText = "The service could not be read, so nothing was created. Try again."
	// stalePrincipalText is shown when a grant was rendered for a principal the
	// service is not connected as any more.
	stalePrincipalText = "The service was connected as someone else meanwhile. Reload the page."
	// tokenNotCreatedText is shown when the store refused the token.
	tokenNotCreatedText = "The token was not created."
	// writeWithoutGrantText is shown when a "write" checkbox is sent without
	// the "grant" checkbox of the same identity: write is a property of a
	// grant, never of a token on its own.
	writeWithoutGrantText = "Write access needs the identity to be chosen too."
	// staleFormText is shown when an edit form is submitted from an older page
	// than the identities the broker offers now: background discovery changed
	// the set of choices meanwhile, so the submission is refused rather than
	// applied to a set of grants the owner did not see.
	staleFormText = "The identities offered here changed meanwhile. Reload the page and choose again."
	// noToolChosenText is shown when an identity is granted with a tool list
	// that names no tool and without "All tools".
	noToolChosenText = `Choose at least one tool, or tick "All tools".`
	// unknownToolText is shown when a tool value names a tool the service does
	// not offer.
	unknownToolText = "A tool is unknown to this service. Reload the page."
	// toolWriteText is shown when a write is asked for a tool that was not
	// chosen, or for a tool that only reads.
	toolWriteText = "Write access needs the tool to be chosen and to be a writing tool."
	// loginOptionText is shown when the login opt-in checkbox carries any
	// value except the one value a ticked box sends.
	loginOptionText = "The login option is invalid. Reload the page."
)

// The token forms' login opt-in checkbox: the form field name and the one
// value a browser sends for a ticked box. Absent means unticked.
const (
	tokenMayLoginField = "may_login"
	tokenMayLoginValue = "yes"
)

// parseMayLoginChoice reads the login opt-in checkbox of a token form. Absent
// means unticked; the only ticked value is tokenMayLoginValue. Any other value, a
// repeated value included, is refused.
func parseMayLoginChoice(values []string) (bool, bool) {
	switch len(values) {
	case 0:
		return false, true
	case 1:
		if values[0] == tokenMayLoginValue {
			return true, true
		}
	}
	return false, false
}

// tokensPage is what tokens.html renders.
type tokensPage struct {
	Tokens []tokenView
	// Form is the shared grant form model of the new token form, grouped by
	// catalog category for display.
	Form grantFormView
	// PrincipalChanged is true when a connected service answered another
	// principal while the page read its identities.
	PrincipalChanged bool
	// Label is what the creation form came back with after a refused
	// submission, so that the owner does not retype it.
	Label string
	// Errors are the sentences of a refused submission. They are written by
	// us and never quote the store.
	Errors []string
	// MayLogin is the state of the login opt-in checkbox: false on a fresh
	// page and the submitted selection after a refused submission.
	MayLogin bool
}

// tokenView is one row of the token table: the label, the two times and the
// grants the token may use.
type tokenView struct {
	ID        int64
	Label     string
	CreatedAt string
	// RevokedAt is empty while the token is valid; a valid token is the one
	// with a Revoke form and an Edit link.
	RevokedAt string
	// Rules are the token's saved selector rules, with their scope and current
	// dormant or active state. Grants are its legacy exact triples.
	Rules  []ruleView
	Grants []grantView
	// MayLogin is true when the token's owner opted it into starting logins.
	MayLogin bool
}

// Count configured grants, including dormant rules. A symbolic rule may
// cover several people, so it is not a count of individual identities.
func (v tokenView) GrantCount() int { return len(v.Rules) + len(v.Grants) }

func (v tokenView) ServiceCount() int {
	services := make(map[string]bool)
	for _, g := range v.Grants {
		services[g.Service] = true
	}
	for _, r := range v.Rules {
		services[r.Service] = true
	}
	return len(services)
}

// grantView is one grant as the page shows it: "service: actor name
// (relation), read" or "..., read and write". A limited grant names its tools
// after the service. The actor is named when the broker knows it and shown by
// its id when it does not, which happens for a grant of a principal the session
// no longer resolves to.
type grantView struct {
	Service     string
	PrincipalID string
	ActorID     string
	Actor       string
	Relation    string
	PersonID    int64
	Write       bool
	Tools       []store.ToolAccess // nil: every tool
}

// Access is how the page ends the grant: "read" or "read and write".
func (v grantView) Access() string {
	if v.Write {
		return "read and write"
	}
	return "read"
}

// tokenEditPage is what token_edit.html renders: one token's label, the form
// of the scopes it may be granted, and the hidden legacy grants the form cannot
// show.
type tokenEditPage struct {
	ID    int64
	Label string
	Form  grantFormView
	// PrincipalChanged is true when a connected service answered another
	// principal while the page read its identities.
	PrincipalChanged bool
	// Kept are the legacy exact grants the selector form cannot show. An edit
	// preserves them unchanged.
	Kept []grantView
	// Errors are the sentences of a refused submission.
	Errors []string
	// MayLogin is the state of the login opt-in checkbox: the stored flag on
	// a normal edit page and the submitted selection after a refused edit.
	MayLogin bool
}

// grantFormView is the rendered view of one grant form: the shared model's
// digest, rules, unavailable rules and owner choices, with the catalog services
// grouped by category in stable catalog order.
type grantFormView struct {
	Digest       string
	OwnerChoices []grantPersonChoice
	Catalog      []grantServiceGroupView
	Rules        []ruleView
	Unavailable  []grantRuleView
}

// grantServiceGroupView is one category group of the grant form.
type grantServiceGroupView struct {
	Key      string
	Label    string
	Services []grantServiceChoiceView
}

// grantServiceChoiceView is one service block of the grant form with its local
// icon or text fallback and the tool rows carrying their declared effect label.
type grantServiceChoiceView struct {
	grantServiceChoice
	Icon     string
	IconText string
	Choices  []grantChoiceEffectView
}

// grantChoiceEffectView is one selectable scope with effect-labelled tool rows.
type grantChoiceEffectView struct {
	grantChoiceView
	Tools []grantToolEffectView
}

// grantToolEffectView is one declared tool row of the grant form with its
// declared effect label, when the tool has one.
type grantToolEffectView struct {
	grantToolChoiceView
	Effect string
}

// newGrantFormView groups the flat catalog model of the grant form by category
// using the same stable order and icons as the services page catalog. The
// digest and saved rules are unchanged: grouping is display only.
func (d *Dashboard) newGrantFormView(model grantFormModel) grantFormView {
	byName := make(map[string]grantServiceChoice, len(model.Services))
	entries := make([]catalogEntry, 0, len(model.Services))
	for i, sc := range model.Services {
		byName[sc.Name] = sc
		title := sc.Title
		if title == "" {
			title = sc.Name
		}
		meta := d.portalMeta(sc.Name)
		entries = append(entries, newCatalogEntry(i, sc.Name, title, meta))
	}
	view := grantFormView{
		Digest:       model.Digest,
		OwnerChoices: model.OwnerChoices,
		Rules:        d.ruleViews(model.Rules),
		Unavailable:  model.Unavailable,
	}
	for _, group := range groupCatalogEntries(entries) {
		gv := grantServiceGroupView{Key: group.Key, Label: group.Label}
		for _, entry := range group.Entries {
			choice := byName[entry.Name]
			effects := d.toolEffects(entry.Name)
			choices := make([]grantChoiceEffectView, 0, len(choice.Choices))
			for _, cv := range choice.Choices {
				atv := grantChoiceEffectView{grantChoiceView: cv}
				if cv.Tools != nil {
					atv.Tools = make([]grantToolEffectView, 0, len(cv.Tools))
					for _, tv := range cv.Tools {
						atv.Tools = append(atv.Tools, grantToolEffectView{
							grantToolChoiceView: tv,
							Effect:              effects[tv.Name],
						})
					}
				}
				choices = append(choices, atv)
			}
			gv.Services = append(gv.Services, grantServiceChoiceView{
				grantServiceChoice: choice,
				Icon:               entry.Icon,
				IconText:           entry.IconText,
				Choices:            choices,
			})
		}
		view.Catalog = append(view.Catalog, gv)
	}
	return view
}

// toolEffects returns each declared tool's fixed effect label by tool name, for
// display in the grant selection rows of one service.
func (d *Dashboard) toolEffects(service string) map[string]string {
	provider := d.services[service]
	if provider == nil {
		return nil
	}
	out := make(map[string]string)
	for _, tool := range provider.Tools() {
		if tool.Effect != "" {
			out[tool.Name] = tool.Effect
		}
	}
	return out
}

// createdTokenPage is what token_created.html renders: the token string, once.
type createdTokenPage struct {
	Token     string
	Label     string
	CreatedAt string
	Rules     []ruleView
	Grants    []grantView
}

// getTokens shows the tokens and the creation form. It changes nothing: no
// page of this dashboard starts a login, a refresh or anything else by itself.
func (d *Dashboard) getTokens(w http.ResponseWriter, r *http.Request) {
	page, err := d.tokensPage("", false)
	if err != nil {
		// The store's own message may quote a label or the database; the log
		// gets a fixed sentence and nothing the owner typed.
		d.logger.Error("dashboard: cannot read the tokens")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	d.render(w, r, http.StatusOK, "tokens", page)
}

// postTokens checks the creation form, stores the token with its audit row and
// shows the token string once. A refused submission changes nothing: no token
// and no audit row, so the audit cannot announce a token that does not exist.
func (d *Dashboard) postTokens(w http.ResponseWriter, r *http.Request) {
	label := r.PostFormValue("label")
	mayLogin, mayLoginValid := parseMayLoginChoice(r.PostForm[tokenMayLoginField])

	grants, problems, err := d.decodeGrantForm(0, r.PostForm)
	if err != nil {
		d.logger.Error("dashboard: cannot read the grant form")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	if len(problems) == 0 && len(grants) == 0 {
		problems = append(problems, grantRequiredText)
	}
	if !mayLoginValid {
		mayLogin = false
		problems = append(problems, loginOptionText)
	}
	if !validTokenLabel(label) {
		problems = append([]string{labelText}, problems...)
	}
	if len(problems) > 0 {
		d.renderTokenProblems(w, r, label, mayLogin, problems, http.StatusBadRequest)
		return
	}

	created, token, err := d.createTokenWithAccess(label, grants, mayLogin)
	if err != nil {
		if errors.Is(err, errTokenRandom) {
			writeText(w, http.StatusInternalServerError, "Internal Server Error")
			return
		}
		d.renderTokenProblems(w, r, label, mayLogin, []string{tokenNotCreatedText}, http.StatusInternalServerError)
		return
	}
	if d.afterTokenCreate != nil {
		d.afterTokenCreate()
	}

	var rules []ruleView
	if model, err := d.grantFormModel(created.ID); err != nil {
		// The token is already committed: the confirmation must still carry
		// the only copy of its plaintext, only without the optional summary.
		d.logger.Error("dashboard: cannot read the rule summary of a created token")
	} else {
		rules = d.ruleViews(model.Rules)
	}
	page := createdTokenPage{
		Token:     token,
		Label:     created.Label,
		CreatedAt: localTimeText(time.Unix(created.CreatedAt, 0)),
		Rules:     rules,
	}
	d.render(w, r, http.StatusOK, "token_created", page)
}

// postRevokeToken revokes one token and returns to the list. Revoking a token
// that is gone already is not an error; an id that never named one is a 404.
func (d *Dashboard) postRevokeToken(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeText(w, http.StatusNotFound, notFoundText)
		return
	}

	// The label is what the audit row names: a row that says only "a token was
	// revoked" cannot be read later. A revoked token is still found, so
	// revoking it again is not an error.
	tok, found, err := d.tokenByID(id)
	if err != nil {
		d.logger.Error("dashboard: cannot read the tokens")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	if !found {
		writeText(w, http.StatusNotFound, notFoundText)
		return
	}
	label := tok.Label

	now := d.clock.Now().Unix()
	err = d.store.RevokeToken(id, now, &store.AuditRow{
		At:             now,
		Kind:           "admin",
		Agent:          adminAgent,
		Tool:           "token-revoke",
		RequestedActor: label,
		Outcome:        "ok",
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeText(w, http.StatusNotFound, notFoundText)
		return
	case err != nil:
		d.logger.Error("dashboard: cannot revoke an agent token")
		writeText(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	redirect(w, "/tokens")
}

// tokensPage reads everything the page shows. mayLogin is the state of the
// creation form's login opt-in checkbox.
func (d *Dashboard) tokensPage(label string, mayLogin bool) (tokensPage, error) {
	tokens, err := d.tokenViews()
	if err != nil {
		return tokensPage{}, err
	}
	form, err := d.grantFormModel(0)
	if err != nil {
		return tokensPage{}, err
	}
	return tokensPage{
		Tokens:           tokens,
		Form:             d.newGrantFormView(form),
		PrincipalChanged: d.principalChanged(),
		Label:            label,
		MayLogin:         mayLogin,
	}, nil
}

// principalChanged reports whether a connected service answered another
// principal than the status list named while its identities were read. The
// grant form itself uses no connected principal; the notice keeps a session
// replaced mid-request visible to the owner.
func (d *Dashboard) principalChanged() bool {
	for _, st := range d.broker.Statuses() {
		if st.Service == "" || st.State != tara.StateConnected || st.Principal == nil {
			continue
		}
		res := d.confirmedActors(st.Service, true)
		switch res.Outcome {
		case identitiesFailed:
			d.logger.Error("dashboard: cannot read the identities of a service",
				"service", st.Service, "code", string(res.Code))
		case identitiesChanged:
			return true
		case identitiesOffline:
		default:
			if res.Principal != st.Principal.ID {
				return true
			}
		}
	}
	return false
}

// tokenViews turns every token of the store into a row of the table.
func (d *Dashboard) tokenViews() ([]tokenView, error) {
	tokens, err := d.store.ListTokens()
	if err != nil {
		return nil, err
	}

	// The identities of one principal of one service are read once for the
	// whole page.
	names := make(map[grantKey]map[string]actorName)
	people := d.registryPeople()
	views := make([]tokenView, 0, len(tokens))
	for _, tok := range tokens {
		if tok.RevokedAt != 0 {
			continue // owner: revoked tokens need not be listed; the audit keeps them
		}
		grants, err := d.store.GrantsOf(tok.ID)
		if err != nil {
			return nil, err
		}
		v := tokenView{
			ID:        tok.ID,
			Label:     tok.Label,
			CreatedAt: localTimeText(time.Unix(tok.CreatedAt, 0)),
			MayLogin:  tok.MayLogin,
		}
		if tok.RevokedAt != 0 {
			v.RevokedAt = localTimeText(time.Unix(tok.RevokedAt, 0))
		}
		model, err := d.grantFormModel(tok.ID)
		if err != nil {
			return nil, err
		}
		v.Rules = d.ruleViews(model.Rules)
		for _, g := range grants {
			if g.Selector != "" {
				continue
			}
			v.Grants = append(v.Grants, d.grantView(g, names, people))
		}
		views = append(views, v)
	}
	return views, nil
}

// ruleViews adds the relation of each active named selector rule, resolved
// from the verified connected principal and its accepted local actor. A rule
// that is dormant or symbolic keeps no inferred relation.
func (d *Dashboard) ruleViews(rules []grantRuleView) []ruleView {
	views := make([]ruleView, len(rules))
	needsRelation := false
	for i, r := range rules {
		views[i] = ruleView{grantRuleView: r}
		if r.Active && r.Selector == store.GrantPerson && r.PersonID > 0 {
			needsRelation = true
		}
	}
	if !needsRelation {
		return views
	}

	people := d.registryPeople()
	codeByPerson := make(map[int64]string, len(people))
	for _, id := range people {
		codeByPerson[id.PersonID] = id.IDCode
	}
	statuses := make(map[string]tara.Status)
	for _, st := range d.broker.Statuses() {
		if st.Service == "" {
			continue
		}
		if _, seen := statuses[st.Service]; !seen {
			statuses[st.Service] = st
		}
	}
	rowsByPrincipal := make(map[grantKey][]store.ActorRow)
	for i := range views {
		v := &views[i]
		if !v.Active || v.Selector != store.GrantPerson || v.PersonID <= 0 {
			continue
		}
		st, ok := statuses[v.Service]
		if !ok || st.State != tara.StateConnected || st.Principal == nil || st.Principal.ID == "" {
			continue
		}
		personID, err := d.store.LoginPerson(v.Service, st.Principal.ID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			continue
		case err != nil:
			d.logger.Error("dashboard: cannot read the login person of a service", "service", v.Service)
			continue
		case personID != v.OwnerID:
			continue
		}
		if v.PersonID == personID {
			v.Relation = st.Principal.Relation
			continue
		}
		code := codeByPerson[v.PersonID]
		if code == "" {
			continue
		}
		key := grantKey{service: v.Service, principalID: st.Principal.ID}
		rows, cached := rowsByPrincipal[key]
		if !cached {
			rows, err = d.store.ListActors(v.Service, st.Principal.ID)
			if err != nil {
				d.logger.Error("dashboard: cannot read the cached identities of a service", "service", v.Service)
				rows = nil
			}
			rowsByPrincipal[key] = rows
		}
		for _, row := range rows {
			if row.Kind != "person" {
				continue
			}
			if grantCanonicalPersonCode(v.Service, row.ID) != code {
				continue
			}
			v.Relation = row.Relation
			break
		}
	}
	return views
}

// grantKey names the principal a grant belongs to. The identities of a service
// are read per principal, never per service alone: the same actor id under
// another principal is another person.
type grantKey struct{ service, principalID string }

// actorName is how one identity of a grant is shown: its name, relation and
// kind.
type actorName struct{ Name, Relation, Kind string }

// grantView names the actor of a grant. A grant is shown with the identities of
// the principal it was made for, never with those of whoever is connected now:
// the current list can give the same actor id another name and another relation.
// names caches that read for the rest of the page. A verified known person also
// carries its internal registry reference; unknown, company and unverified
// actors carry zero and are grouped by their exact triple instead.
func (d *Dashboard) grantView(g store.Grant, names map[grantKey]map[string]actorName, people map[string]store.KnownIdentity) grantView {
	v := grantView{Service: g.Service, PrincipalID: g.PrincipalID, ActorID: g.ActorID, Actor: g.ActorID, Write: g.Write, Tools: g.Tools}
	key := grantKey{service: g.Service, principalID: g.PrincipalID}
	known, read := names[key]
	if !read {
		known = d.grantActors(g.Service, g.PrincipalID)
		names[key] = known
	}
	if a, ok := known[g.ActorID]; ok {
		v.Actor = a.Name
		v.Relation = a.Relation
		v.Actor, v.PersonID = resolveActorIdentity(g.Service, g.ActorID, a.Kind, a.Name, people)
		if v.Actor == "" {
			v.Actor = g.ActorID
		}
	}
	return v
}

// grantActors returns the identities a grant is shown with, keyed by actor id.
// The store's cache is the first answer: it belongs to the principal the grant
// was made for. A service plugin without IdentityService never fills that
// cache, so on a miss the broker's list is used — but only while it belongs to
// that same principal, which Status confirms before and after the read. An id
// whose identity neither source knows is shown as the id it was granted for,
// which is still true, instead of costing the owner the page.
func (d *Dashboard) grantActors(service, grantPrincipal string) map[string]actorName {
	rows, err := d.store.ListActors(service, grantPrincipal)
	if err != nil {
		d.logger.Error("dashboard: cannot read the cached identities of a service", "service", service)
	}
	if len(rows) > 0 {
		known := make(map[string]actorName, len(rows))
		for _, row := range rows {
			known[row.ID] = actorName{Name: row.Name, Relation: row.Relation, Kind: row.Kind}
		}
		return known
	}
	return d.currentActors(service, grantPrincipal)
}

// currentActors is the broker's identity list, used only for the principal the
// grant names and only while the session still resolves to that principal.
func (d *Dashboard) currentActors(service, grantPrincipal string) map[string]actorName {
	res := d.confirmedActors(service, true)
	switch res.Outcome {
	case identitiesFailed:
		if res.Stage == identitiesStageActors {
			d.logger.Error("dashboard: cannot read the identities of a service",
				"service", service, "code", string(res.Code))
		}
		return nil
	case identitiesChanged:
		return nil
	}
	if res.Principal != grantPrincipal || res.Actors == nil {
		return nil
	}
	known := make(map[string]actorName, len(res.Actors))
	for _, a := range res.Actors {
		known[a.ID] = actorName{Name: a.Name, Relation: a.Relation, Kind: a.Kind}
	}
	return known
}

// serviceToolNames is the set of tool names a service offers.
func (d *Dashboard) serviceToolNames(service string) map[string]bool {
	provider := d.services[service]
	if provider == nil {
		return nil
	}
	tools := provider.Tools()
	names := make(map[string]bool, len(tools))
	for _, tool := range tools {
		names[tool.Name] = true
	}
	return names
}

// unknownTools keeps the stored entries whose tool the service no longer
// offers, in their stored order.
func (d *Dashboard) unknownTools(service string, tools []store.ToolAccess) []store.ToolAccess {
	if tools == nil {
		return nil
	}
	known := d.serviceToolNames(service)
	if known == nil {
		return append([]store.ToolAccess(nil), tools...)
	}
	var unknown []store.ToolAccess
	for _, tool := range tools {
		if !known[tool.Name] {
			unknown = append(unknown, tool)
		}
	}
	return unknown
}

// tokenGrants is the creation path of the JSON installer: it knows no tool
// rows, so every grant it makes is "All tools".
func (d *Dashboard) tokenGrants(values []string) ([]store.Grant, []string) {
	return d.tokenGrantsWithTools(values, values, nil, nil, nil)
}

// tokenGrantsWithTools is parseGrants plus the creation form's rule that at
// least one identity be chosen.
func (d *Dashboard) tokenGrantsWithTools(values, allToolValues, toolValues, toolWriteValues []string, current []store.Grant) ([]store.Grant, []string) {
	grants, problems := d.parseGrants(values, allToolValues, toolValues, toolWriteValues, current)
	if len(grants) == 0 && len(problems) == 0 {
		problems = append(problems, grantRequiredText)
	}
	return grants, problems
}

// parseGrants checks the grant values of one submission against the broker as
// it is now. Every value is checked, so one stale grant refuses the whole
// submission: a token with the rest would act differently from the form the
// owner read. An empty list is allowed here; the creation form refuses it
// itself and an edit form accepts it.
//
// A chosen identity with "All tools" takes no tool list. A limited identity
// takes its tools from the tool values of the form; a tool value for an
// identity whose All tools box is ticked is ignored. Stored tools the service
// no longer offers are kept, so an edit cannot drop them by accident.
func (d *Dashboard) parseGrants(values, allToolValues, toolValues, toolWriteValues []string, current []store.Grant) ([]store.Grant, []string) {
	var grants []store.Grant
	var problems []string
	seen := make(map[grantTriple]bool, len(values))
	allTools := valueSet(allToolValues)
	currentByValue := make(map[string]store.Grant, len(current))
	for _, g := range current {
		currentByValue[grantValueOf(g)] = g
	}

	// selected and writing are the tool values that count, for checking the
	// write boxes. ignored holds the values of an identity whose tool list does
	// not come from the form, such as one with All tools ticked.
	selected := make(map[string]bool)
	writing := make(map[string]bool)
	ignored := make(map[string]bool)
	invalid := make(map[string]bool)
	// reads caches the one confirmed snapshot of each service for this
	// submission: the broker's principal and its identities.
	reads := make(map[string]identitiesResult)
	ignoreTools := func(value string) {
		prefix := value + grantSeparator
		for _, v := range toolValues {
			if strings.HasPrefix(v, prefix) {
				ignored[v] = true
			}
		}
		for _, v := range toolWriteValues {
			if strings.HasPrefix(v, prefix) {
				ignored[v] = true
			}
		}
	}

	for _, value := range values {
		parts := strings.Split(value, grantSeparator)
		if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
			problems = append(problems, malformedGrantText)
			continue
		}
		serviceName, principalID, actorID := parts[0], parts[1], parts[2]

		// One confirmed snapshot per service for the whole submission, however
		// many identities of that service are ticked.
		res, ok := reads[serviceName]
		if !ok {
			res = d.confirmedActors(serviceName, false)
			reads[serviceName] = res
		}
		if res.Outcome == identitiesFailed && res.Stage == identitiesStageStatusBefore {
			if res.Code == tara.CodeBadRequest {
				problems = append(problems, unknownServiceText)
			} else {
				d.logger.Error("dashboard: cannot read a service",
					"service", serviceName, "code", string(res.Code))
				problems = append(problems, unreadableServiceText)
			}
			continue
		}
		// A submitted principal that differs from the broker-confirmed
		// principal is stale, as is a snapshot of a service that is not
		// connected or whose principal changed during the read. This is
		// checked before a failed identity or final status read: a failed
		// read must not turn a stale principal into an unreadable service.
		if res.Outcome == identitiesOffline || res.Outcome == identitiesChanged || res.Principal != principalID {
			problems = append(problems, stalePrincipalText)
			continue
		}
		if res.Outcome == identitiesFailed {
			if res.Stage == identitiesStageActors {
				d.logger.Error("dashboard: cannot read the identities of a service",
					"service", serviceName, "code", string(res.Code))
			} else {
				d.logger.Error("dashboard: cannot read a service",
					"service", serviceName, "code", string(res.Code))
			}
			problems = append(problems, unreadableServiceText)
			continue
		}
		if !hasActor(res.Actors, actorID) {
			problems = append(problems, unknownIdentityText)
			continue
		}

		triple := grantTriple{serviceName, principalID, actorID}
		if seen[triple] {
			continue
		}
		seen[triple] = true

		g := store.Grant{Service: serviceName, PrincipalID: principalID, ActorID: actorID}
		provider := d.services[serviceName]
		switch {
		case provider == nil || len(provider.Tools()) == 0:
			// A daemon without a provider, or with a provider that now offers
			// no tools, cannot show a stored list. It must not widen that list
			// to every tool, which would grant more than the owner chose.
			if stored, ok := currentByValue[value]; ok && stored.Tools != nil {
				g.Tools = append([]store.ToolAccess(nil), stored.Tools...)
				g.Write = anyToolWrite(g.Tools)
			}
			ignoreTools(value)
		case allTools[value]:
			// Every tool, including one a later version adds.
			ignoreTools(value)
		default:
			tools := provider.Tools()
			chosen := make([]store.ToolAccess, 0, len(tools))
			chosenNames := make(map[string]bool, len(tools))
			prefix := value + grantSeparator
			for _, toolValue := range toolValues {
				if !strings.HasPrefix(toolValue, prefix) {
					continue
				}
				toolParts := strings.Split(toolValue, grantSeparator)
				if len(toolParts) != 4 || toolParts[3] == "" {
					invalid[toolValue] = true
					problems = append(problems, unknownToolText)
					continue
				}
				name := toolParts[3]
				tool, ok := service.FindTool(tools, name)
				if !ok {
					invalid[toolValue] = true
					problems = append(problems, unknownToolText)
					continue
				}
				if chosenNames[name] {
					continue
				}
				chosenNames[name] = true
				chosen = append(chosen, store.ToolAccess{Name: name, Write: slices.Contains(toolWriteValues, toolValue)})
				selected[toolValue] = true
				writing[toolValue] = tool.Write
			}
			unknown := d.unknownTools(serviceName, currentByValue[value].Tools)
			if len(chosen) == 0 {
				if len(unknown) == 0 {
					problems = append(problems, noToolChosenText)
					continue
				}
				chosen = unknown
			} else {
				chosen = append(chosen, unknown...)
			}
			g.Tools = sortToolAccess(chosen)
			g.Write = anyToolWrite(g.Tools)
		}
		grants = append(grants, g)
	}

	for _, value := range toolWriteValues {
		if ignored[value] || invalid[value] {
			continue
		}
		if !selected[value] || !writing[value] {
			problems = append(problems, toolWriteText)
			break
		}
	}
	return grants, problems
}

// valueSet is the set of the values in a form field.
func valueSet(values []string) map[string]bool {
	set := make(map[string]bool, len(values))
	for _, v := range values {
		set[v] = true
	}
	return set
}

// sortToolAccess returns the tools in the order the store reads them back.
func sortToolAccess(tools []store.ToolAccess) []store.ToolAccess {
	sorted := append([]store.ToolAccess(nil), tools...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	return sorted
}

// anyToolWrite reports whether any entry of a tool list may write.
func anyToolWrite(tools []store.ToolAccess) bool {
	for _, tool := range tools {
		if tool.Write {
			return true
		}
	}
	return false
}

// grantValueOf is the value of the two checkboxes of one grant: service,
// principal and actor, separated.
func grantValueOf(g store.Grant) string {
	return strings.Join([]string{g.Service, g.PrincipalID, g.ActorID}, grantSeparator)
}

// writeWithoutGrant reports a "write" value that has no "grant" value beside
// it. A write permission belongs to a grant, so ticking it without the identity
// is refused rather than stored or silently dropped.
func writeWithoutGrant(writeValues, grantValues []string) []string {
	if len(writeValues) == 0 {
		return nil
	}
	chosen := valueSet(grantValues)
	for _, v := range writeValues {
		if !chosen[v] {
			return []string{writeWithoutGrantText}
		}
	}
	return nil
}

// applyWrite marks the grants whose identity was also sent as a "write" value.
// A limited grant's write flag comes from its tool entries, not from the
// identity's box, so only an unlimited grant changes here.
func applyWrite(grants []store.Grant, writeValues []string) []store.Grant {
	if len(writeValues) == 0 {
		return grants
	}
	writes := valueSet(writeValues)
	for i := range grants {
		if grants[i].Tools == nil && writes[grantValueOf(grants[i])] {
			grants[i].Write = true
		}
	}
	return grants
}

// validToken resolves the id of the request to a token that exists and is not
// revoked. A malformed id and an id that names no valid token are both a 404:
// a revoked token is no more editable than one that never existed. It answers
// the request itself when there is no token to return.
func (d *Dashboard) validToken(w http.ResponseWriter, r *http.Request) (store.Token, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeText(w, http.StatusNotFound, notFoundText)
		return store.Token{}, false
	}
	tok, found, err := d.tokenByID(id)
	if err != nil {
		d.logger.Error("dashboard: cannot read the tokens")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return store.Token{}, false
	}
	if !found || tok.RevokedAt != 0 {
		writeText(w, http.StatusNotFound, notFoundText)
		return store.Token{}, false
	}
	return tok, true
}

// tokenEditPage reads everything token_edit.html shows for one token. Saved
// selector rules are ticked by the shared form model; legacy exact grants the
// selector form cannot show are listed as kept.
func (d *Dashboard) tokenEditPage(tok store.Token) (tokenEditPage, error) {
	current, err := d.store.GrantsOf(tok.ID)
	if err != nil {
		return tokenEditPage{}, err
	}
	form, err := d.grantFormModel(tok.ID)
	if err != nil {
		return tokenEditPage{}, err
	}
	names := make(map[grantKey]map[string]actorName)
	people := d.registryPeople()
	page := tokenEditPage{
		ID:               tok.ID,
		Label:            tok.Label,
		Form:             d.newGrantFormView(form),
		PrincipalChanged: d.principalChanged(),
		MayLogin:         tok.MayLogin,
	}
	for _, g := range current {
		if g.Selector != "" {
			continue
		}
		page.Kept = append(page.Kept, d.grantView(g, names, people))
	}
	return page, nil
}

// getTokenEdit shows the edit form of one valid token. An id that is not a
// number, names no token or names a revoked one is a 404.
func (d *Dashboard) getTokenEdit(w http.ResponseWriter, r *http.Request) {
	tok, ok := d.validToken(w, r)
	if !ok {
		return
	}
	page, err := d.tokenEditPage(tok)
	if err != nil {
		d.logger.Error("dashboard: cannot read the tokens")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	d.render(w, r, http.StatusOK, "token_edit", page)
}

// postTokenEdit saves the grants of one token. The label and the token string
// are not part of the form and never change: the store replaces the grants of
// the token it already has.
func (d *Dashboard) postTokenEdit(w http.ResponseWriter, r *http.Request) {
	tok, ok := d.validToken(w, r)
	if !ok {
		return
	}
	current, err := d.store.GrantsOf(tok.ID)
	if err != nil {
		d.logger.Error("dashboard: cannot read the grants of an agent token")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}

	mayLogin, mayLoginValid := parseMayLoginChoice(r.PostForm[tokenMayLoginField])
	selection, problems, err := d.decodeGrantFormSelection(tok.ID, r.PostForm)
	if err != nil {
		d.logger.Error("dashboard: cannot read the grant form")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	if !mayLoginValid {
		mayLogin = false
		problems = append(problems, loginOptionText)
	}
	if len(problems) > 0 {
		d.renderTokenEditProblems(w, r, tok, mayLogin, problems)
		return
	}

	next := make([]store.Grant, 0, len(current)+len(selection.Grants))
	for _, g := range current {
		if g.Selector == "" {
			// Legacy exact grants stay hidden and unchanged on an edit.
			next = append(next, g)
			continue
		}
		value := grantRuleValueOf(g)
		if selection.Offered[value] {
			// The form showed this selector as a normal choice: leaving its
			// grant box unticked removes it.
			continue
		}
		if selection.Removals[value] {
			// The owner ticked the explicit removal checkbox.
			continue
		}
		// An unchecked removal checkbox preserves the unavailable rule.
		next = append(next, g)
	}
	next = append(next, selection.Grants...)

	now := d.clock.Now()
	err = d.store.ReplaceAccess(tok.ID, store.Access{Grants: next, MayLogin: mayLogin}, now.Unix(), &store.AuditRow{
		At:             now.Unix(),
		Kind:           "admin",
		Agent:          adminAgent,
		Tool:           "edit-token",
		RequestedActor: tok.Label,
		Outcome:        "ok",
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeText(w, http.StatusNotFound, notFoundText)
		return
	case err != nil:
		// The store's message may quote a label or the database; neither the
		// owner nor the log gets it.
		d.logger.Error("dashboard: cannot store the grants of an agent token")
		writeText(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	redirect(w, "/tokens")
}

// grantTriple is the identity a grant names: two grants of the same triple are
// the same grant, whatever their write flag says.
type grantTriple struct{ service, principalID, actorID string }

// renderTokenEditProblems shows the edit form again with what was wrong with
// the submission. Nothing changed, so the scope boxes show the token's stored
// grants, while the login opt-in checkbox keeps the submitted selection.
func (d *Dashboard) renderTokenEditProblems(w http.ResponseWriter, r *http.Request, tok store.Token, mayLogin bool, problems []string) {
	page, err := d.tokenEditPage(tok)
	if err != nil {
		d.logger.Error("dashboard: cannot read the tokens")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	page.MayLogin = mayLogin
	page.Errors = problems
	d.render(w, r, http.StatusBadRequest, "token_edit", page)
}

// hasActor reports whether the service lists the identity.
func hasActor(actors []tara.KnownActor, id string) bool {
	for _, a := range actors {
		if a.ID == id {
			return true
		}
	}
	return false
}

// validTokenLabel reports whether the label has the shape the form promises:
// 1 to 64 letters, digits, spaces, "-" and "_".
func validTokenLabel(label string) bool {
	n := 0
	for _, r := range label {
		n++
		if n > tokenLabelMax {
			return false
		}
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), r == ' ', r == '-', r == '_':
		default:
			return false
		}
	}
	return n > 0
}

// errTokenRandom marks a token creation that could not generate the token
// string, before the store was touched.
var errTokenRandom = errors.New("cannot make an agent token")

// newAgentTokenDraft makes the token string and the creation audit row of one
// new agent token. It writes nothing.
func (d *Dashboard) newAgentTokenDraft(label string) (string, []byte, int64, *store.AuditRow, error) {
	token, hash, err := tara.NewAgentToken()
	if err != nil {
		d.logger.Error("dashboard: cannot make an agent token")
		return "", nil, 0, nil, errTokenRandom
	}
	at := d.clock.Now().Unix()
	return token, hash, at, &store.AuditRow{
		At:             at,
		Kind:           "admin",
		Agent:          adminAgent,
		Tool:           "token-create",
		RequestedActor: label,
		Outcome:        "ok",
	}, nil
}

// createToken is the installer's legacy creation: it stores one agent token
// with its grants, without the login opt-in, and writes the creation audit row
// in the same transaction. It returns the stored token and the token string
// the route shows once. Any other error means the store refused the token.
func (d *Dashboard) createToken(label string, grants []store.Grant) (store.Token, string, error) {
	token, hash, at, audit, err := d.newAgentTokenDraft(label)
	if err != nil {
		return store.Token{}, "", err
	}
	created, err := d.store.CreateToken(label, hash, grants, at, audit)
	if err != nil {
		// The store's message quotes the label and may quote the database, so
		// neither the owner nor the log gets it.
		d.logger.Error("dashboard: cannot store an agent token")
		return store.Token{}, "", err
	}
	return created, token, nil
}

// createTokenWithAccess is the token form's creation: it stores one agent token
// with its grants and the login opt-in in one transaction together with the
// creation audit row.
func (d *Dashboard) createTokenWithAccess(label string, grants []store.Grant, mayLogin bool) (store.Token, string, error) {
	token, hash, at, audit, err := d.newAgentTokenDraft(label)
	if err != nil {
		return store.Token{}, "", err
	}
	created, err := d.store.CreateTokenWithAccess(label, hash, store.Access{Grants: grants, MayLogin: mayLogin}, at, audit)
	if err != nil {
		// The store's message quotes the label and may quote the database, so
		// neither the owner nor the log gets it.
		d.logger.Error("dashboard: cannot store an agent token")
		return store.Token{}, "", err
	}
	return created, token, nil
}

// tokenByID finds the token with this id, revoked or not. The caller decides
// whether a revoked token is allowed: revoking it again is not an error, but
// editing it is refused.
func (d *Dashboard) tokenByID(id int64) (store.Token, bool, error) {
	tokens, err := d.store.ListTokens()
	if err != nil {
		return store.Token{}, false, err
	}
	for _, tok := range tokens {
		if tok.ID == id {
			return tok, true, nil
		}
	}
	return store.Token{}, false, nil
}

// renderTokenProblems shows the creation form again with what was wrong with
// the submission, the label it carried and the login opt-in selection.
func (d *Dashboard) renderTokenProblems(w http.ResponseWriter, r *http.Request,
	label string, mayLogin bool, problems []string, status int) {
	page, err := d.tokensPage(label, mayLogin)
	if err != nil {
		d.logger.Error("dashboard: cannot read the tokens")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	page.Errors = problems
	d.render(w, r, status, "tokens", page)
}

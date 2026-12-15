package dashboard

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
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
)

// tokensPage is what tokens.html renders.
type tokensPage struct {
	Tokens   []tokenView
	Services []grantServiceView
	// Label is what the creation form came back with after a refused
	// submission, so that the owner does not retype it.
	Label string
	// Errors are the sentences of a refused submission. They are written by
	// us and never quote the store.
	Errors []string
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
	Grants    []grantView
}

// grantView is one grant as the page shows it: "service: actor name
// (relation), read" or "..., read and write". A limited grant names its tools
// after the service. The actor is named when the broker knows it and shown by
// its id when it does not, which happens for a grant of a principal the session
// no longer resolves to.
type grantView struct {
	Service  string
	Actor    string
	Relation string
	Write    bool
	Tools    []store.ToolAccess // nil: every tool
}

// Access is how the page ends the grant: "read" or "read and write".
func (v grantView) Access() string {
	if v.Write {
		return "read and write"
	}
	return "read"
}

// grantServiceView is one block of the grant form (creation and edit): the
// identities one service offers a token.
type grantServiceView struct {
	Name   string
	Title  string
	Actors []grantActorView
	// NoPrincipal is true for a service that is not connected: it offers no
	// grant, because a grant names the identity that logged in.
	NoPrincipal bool
	// PrincipalChanged is true when the identities came back for another
	// principal than the one the status named. The block then offers no grant:
	// its checkboxes would combine two principals' identities.
	PrincipalChanged bool
	// ActorsError is the code of a failed identity read; the block then shows
	// the code instead of a list that may be stale.
	ActorsError tara.Code
}

// grantActorView is one checkbox of the creation form or the edit form.
type grantActorView struct {
	Value    string // service|principal|actor
	Label    string // "Mari Tamm (SELF)"
	Name     string // as the portal gives it
	Relation string // the portal's code, "" for none
	// Checked and Write are the state of the boxes on the edit form: whether
	// the token already holds the grant and whether it may write. The creation
	// form leaves both false.
	Checked bool
	Write   bool
	// AllTools is the state of the identity's "All tools" box. It is ticked
	// by default and unticked for a stored grant that has a tool list.
	AllTools bool
	// Tools are the service's tools, when the daemon has a provider for it. A
	// service without a provider has none, and its grant form is the E10 form.
	Tools []grantToolView
}

// grantToolView is one tool row of an identity's tools block.
type grantToolView struct {
	Value        string // service|principal|actor|tool
	Name         string
	Description  string // the first sentence of the tool's description
	Write        bool   // the tool changes something on the portal
	Checked      bool   // the "Use" box of a stored tool list
	WriteChecked bool   // the "write" box of a stored tool list
}

// ToolSummary is the text of the tools block's summary: "All tools" or how
// many tools the form has ticked.
func (a grantActorView) ToolSummary() string {
	if a.AllTools {
		return "All tools"
	}
	n := 0
	for _, tool := range a.Tools {
		if tool.Checked {
			n++
		}
	}
	return strconv.Itoa(n) + " tools"
}

// tokenEditPage is what token_edit.html renders: one token's label, the form
// of the identities it may be granted, and the grants the form cannot show.
type tokenEditPage struct {
	ID       int64
	Label    string
	Services []grantServiceView
	// Kept are the token's grants the form cannot show: a service without a
	// connected principal, or a grant of another principal than the connected
	// one. An edit leaves them unchanged.
	Kept []grantView
	// Shown is the digest of the identity checkboxes the form offered, carried
	// by the form in its "shown" field: a submission whose current set of
	// offered identities differs was rendered from an older page and is
	// refused.
	Shown string
	// Errors are the sentences of a refused submission.
	Errors []string
}

// createdTokenPage is what token_created.html renders: the token string, once.
type createdTokenPage struct {
	Token     string
	Label     string
	CreatedAt string
	Grants    []grantView
}

// getTokens shows the tokens and the creation form. It changes nothing: no
// page of this dashboard starts a login, a refresh or anything else by itself.
func (d *Dashboard) getTokens(w http.ResponseWriter, r *http.Request) {
	page, err := d.tokensPage("")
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
	grantValues := r.PostForm["grant"]
	writeValues := r.PostForm["write"]

	grants, problems := d.tokenGrantsWithTools(grantValues, r.PostForm["alltools"], r.PostForm["tool"], r.PostForm["toolwrite"], nil)
	problems = append(problems, writeWithoutGrant(writeValues, grantValues)...)
	grants = applyWrite(grants, writeValues)
	if !validTokenLabel(label) {
		problems = append([]string{labelText}, problems...)
	}
	if len(problems) > 0 {
		d.renderTokenProblems(w, r, label, problems, http.StatusBadRequest)
		return
	}

	token, hash, err := tara.NewAgentToken()
	if err != nil {
		d.logger.Error("dashboard: cannot make an agent token")
		writeText(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}

	now := d.clock.Now()
	created, err := d.store.CreateToken(label, hash, grants, now.Unix(), &store.AuditRow{
		At:             now.Unix(),
		Kind:           "admin",
		Agent:          adminAgent,
		Tool:           "token-create",
		RequestedActor: label,
		Outcome:        "ok",
	})
	if err != nil {
		// The store's message quotes the label and may quote the database, so
		// neither the owner nor the log gets it.
		d.logger.Error("dashboard: cannot store an agent token")
		d.renderTokenProblems(w, r, label, []string{tokenNotCreatedText}, http.StatusInternalServerError)
		return
	}

	names := make(map[grantKey]map[string]actorName)
	page := createdTokenPage{
		Token:     token,
		Label:     created.Label,
		CreatedAt: localTimeText(time.Unix(created.CreatedAt, 0)),
	}
	for _, g := range grants {
		page.Grants = append(page.Grants, d.grantView(g, names))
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
	// revoked" cannot be read later.
	label, found, err := d.tokenLabel(id)
	if err != nil {
		d.logger.Error("dashboard: cannot read the tokens")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	if !found {
		writeText(w, http.StatusNotFound, notFoundText)
		return
	}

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

// tokensPage reads everything the page shows.
func (d *Dashboard) tokensPage(label string) (tokensPage, error) {
	tokens, err := d.tokenViews()
	if err != nil {
		return tokensPage{}, err
	}
	return tokensPage{Tokens: tokens, Services: d.grantServices(), Label: label}, nil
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
	views := make([]tokenView, 0, len(tokens))
	for _, tok := range tokens {
		grants, err := d.store.GrantsOf(tok.ID)
		if err != nil {
			return nil, err
		}
		v := tokenView{
			ID:        tok.ID,
			Label:     tok.Label,
			CreatedAt: localTimeText(time.Unix(tok.CreatedAt, 0)),
		}
		if tok.RevokedAt != 0 {
			v.RevokedAt = localTimeText(time.Unix(tok.RevokedAt, 0))
		}
		for _, g := range grants {
			v.Grants = append(v.Grants, d.grantView(g, names))
		}
		views = append(views, v)
	}
	return views, nil
}

// grantKey names the principal a grant belongs to. The identities of a service
// are read per principal, never per service alone: the same actor id under
// another principal is another person.
type grantKey struct{ service, principalID string }

// actorName is how one identity of a grant is shown: its name and relation.
type actorName struct{ Name, Relation string }

// grantView names the actor of a grant. A grant is shown with the identities of
// the principal it was made for, never with those of whoever is connected now:
// the current list can give the same actor id another name and another relation.
// names caches that read for the rest of the page.
func (d *Dashboard) grantView(g store.Grant, names map[grantKey]map[string]actorName) grantView {
	v := grantView{Service: g.Service, Actor: g.ActorID, Write: g.Write, Tools: g.Tools}
	key := grantKey{service: g.Service, principalID: g.PrincipalID}
	known, read := names[key]
	if !read {
		known = d.grantActors(g.Service, g.PrincipalID)
		names[key] = known
	}
	if a, ok := known[g.ActorID]; ok {
		v.Actor = a.Name
		v.Relation = a.Relation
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
			known[row.ID] = actorName{Name: row.Name, Relation: row.Relation}
		}
		return known
	}
	return d.currentActors(service, grantPrincipal)
}

// currentActors is the broker's identity list, used only for the principal the
// grant names and only while the session still resolves to that principal.
func (d *Dashboard) currentActors(service, grantPrincipal string) map[string]actorName {
	before, err := d.broker.Status(service)
	if err != nil || principalID(before) != grantPrincipal {
		return nil
	}
	actors, err := d.broker.Actors(service)
	if err != nil {
		d.logger.Error("dashboard: cannot read the identities of a service",
			"service", service, "code", string(tara.CodeOf(err)))
		return nil
	}
	after, err := d.broker.Status(service)
	if err != nil || principalID(after) != grantPrincipal {
		return nil
	}
	known := make(map[string]actorName, len(actors))
	for _, a := range actors {
		known[a.ID] = actorName{Name: a.Name, Relation: a.Relation}
	}
	return known
}

// grantServices builds the creation form: one block per service, with one
// checkbox per identity, but only for a service that has a principal. A grant
// names the principal that logged in, so a service without one cannot be
// granted at all.
func (d *Dashboard) grantServices() []grantServiceView {
	statuses := d.broker.Statuses()
	views := make([]grantServiceView, 0, len(statuses))
	for _, st := range statuses {
		v := grantServiceView{Name: st.Service, Title: st.Title}
		// A service that is not connected may keep its principal and its
		// cached identities; it still offers no grant, because the session
		// behind them may be gone.
		if st.State != tara.StateConnected || st.Principal == nil {
			v.NoPrincipal = true
			views = append(views, v)
			continue
		}
		actors, err := d.broker.Actors(st.Service)
		if err != nil {
			d.logger.Error("dashboard: cannot read the identities of a service",
				"service", st.Service, "code", string(tara.CodeOf(err)))
			v.ActorsError = tara.CodeOf(err)
			views = append(views, v)
			continue
		}
		// The status list and the identities are two reads, and a session can
		// be replaced between them. Ask for the status again: a checkbox value
		// names the principal of the first read, so the identities of the next
		// one must not be offered under it.
		after, err := d.broker.Status(st.Service)
		if err != nil {
			d.logger.Error("dashboard: cannot read a service",
				"service", st.Service, "code", string(tara.CodeOf(err)))
			v.ActorsError = tara.CodeOf(err)
			views = append(views, v)
			continue
		}
		if after.State != tara.StateConnected || after.Principal == nil {
			v.NoPrincipal = true
			views = append(views, v)
			continue
		}
		if after.Principal.ID != st.Principal.ID {
			v.PrincipalChanged = true
			views = append(views, v)
			continue
		}
		for _, a := range actors {
			value := strings.Join([]string{st.Service, st.Principal.ID, a.ID}, grantSeparator)
			v.Actors = append(v.Actors, grantActorView{
				Value:    value,
				Label:    actorLabel(a),
				Name:     a.Name,
				Relation: a.Relation,
				AllTools: true,
				Tools:    d.toolViews(st.Service, value, nil),
			})
		}
		views = append(views, v)
	}
	return views
}

// actorLabel is one identity of the creation form: its name and relation.
func actorLabel(a tara.KnownActor) string {
	if a.Relation == "" {
		return a.Name
	}
	return a.Name + " (" + a.Relation + ")"
}

// toolViews is the tools block of one identity: one row per tool of the
// service, in the provider's order. granted marks the tools of a stored list
// and whether each may write; a nil list leaves every box unticked.
func (d *Dashboard) toolViews(service, value string, granted []store.ToolAccess) []grantToolView {
	provider := d.services[service]
	if provider == nil {
		return nil
	}
	stored := make(map[string]bool, len(granted))
	for _, entry := range granted {
		stored[entry.Name] = entry.Write
	}
	var views []grantToolView
	for _, tool := range provider.Tools() {
		write, checked := stored[tool.Name]
		views = append(views, grantToolView{
			Value:        strings.Join([]string{value, tool.Name}, grantSeparator),
			Name:         tool.Name,
			Description:  firstSentence(tool.Description),
			Write:        tool.Write,
			Checked:      checked,
			WriteChecked: checked && write,
		})
	}
	return views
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

		st, err := d.broker.Status(serviceName)
		if err != nil {
			if tara.CodeOf(err) == tara.CodeBadRequest {
				problems = append(problems, unknownServiceText)
			} else {
				d.logger.Error("dashboard: cannot read a service",
					"service", serviceName, "code", string(tara.CodeOf(err)))
				problems = append(problems, unreadableServiceText)
			}
			continue
		}
		if st.State != tara.StateConnected || st.Principal == nil || st.Principal.ID != principalID {
			problems = append(problems, stalePrincipalText)
			continue
		}

		actors, err := d.broker.Actors(serviceName)
		if err != nil {
			d.logger.Error("dashboard: cannot read the identities of a service",
				"service", serviceName, "code", string(tara.CodeOf(err)))
			problems = append(problems, unreadableServiceText)
			continue
		}
		// The status and the identities are two reads, and the session can be
		// replaced between them: an identity of the principal connected now
		// may not be granted under the id of the principal the form named.
		after, err := d.broker.Status(serviceName)
		if err != nil {
			d.logger.Error("dashboard: cannot read a service",
				"service", serviceName, "code", string(tara.CodeOf(err)))
			problems = append(problems, unreadableServiceText)
			continue
		}
		if after.State != tara.StateConnected || after.Principal == nil || after.Principal.ID != principalID {
			problems = append(problems, stalePrincipalText)
			continue
		}
		if !hasActor(actors, actorID) {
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
				tool, ok := findServiceTool(tools, name)
				if !ok {
					invalid[toolValue] = true
					problems = append(problems, unknownToolText)
					continue
				}
				if chosenNames[name] {
					continue
				}
				chosenNames[name] = true
				chosen = append(chosen, store.ToolAccess{Name: name, Write: hasValue(toolWriteValues, toolValue)})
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
				chosen = mergeToolAccess(chosen, unknown)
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

// hasValue reports whether values holds want.
func hasValue(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

// findServiceTool finds the tool of a provider with this name.
func findServiceTool(tools []service.Tool, name string) (service.Tool, bool) {
	for _, tool := range tools {
		if tool.Name == name {
			return tool, true
		}
	}
	return service.Tool{}, false
}

// mergeToolAccess adds kept entries to chosen, dropping a name that is already
// there.
func mergeToolAccess(chosen, kept []store.ToolAccess) []store.ToolAccess {
	seen := make(map[string]bool, len(chosen)+len(kept))
	out := make([]store.ToolAccess, 0, len(chosen)+len(kept))
	for _, list := range [][]store.ToolAccess{chosen, kept} {
		for _, tool := range list {
			if seen[tool.Name] {
				continue
			}
			seen[tool.Name] = true
			out = append(out, tool)
		}
	}
	return out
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
	chosen := make(map[string]bool, len(grantValues))
	for _, v := range grantValues {
		chosen[v] = true
	}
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
	writes := make(map[string]bool, len(writeValues))
	for _, v := range writeValues {
		writes[v] = true
	}
	for i := range grants {
		if grants[i].Tools == nil && writes[grantValueOf(grants[i])] {
			grants[i].Write = true
		}
	}
	return grants
}

// offeredGrantValues is the set of the checkbox values the grant form shows.
func offeredGrantValues(services []grantServiceView) map[string]bool {
	offered := make(map[string]bool)
	for _, s := range services {
		for _, a := range s.Actors {
			offered[a.Value] = true
		}
	}
	return offered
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
	tokens, err := d.store.ListTokens()
	if err != nil {
		d.logger.Error("dashboard: cannot read the tokens")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return store.Token{}, false
	}
	for _, tok := range tokens {
		if tok.ID == id && tok.RevokedAt == 0 {
			return tok, true
		}
	}
	writeText(w, http.StatusNotFound, notFoundText)
	return store.Token{}, false
}

// tokenEditPage reads everything token_edit.html shows for one token. A grant
// the form can show is ticked in the block of its identity; a grant the form
// cannot show is listed as kept.
func (d *Dashboard) tokenEditPage(tok store.Token) (tokenEditPage, error) {
	grants, err := d.store.GrantsOf(tok.ID)
	if err != nil {
		return tokenEditPage{}, err
	}
	services := d.grantServices()
	offered := offeredGrantValues(services)

	names := make(map[grantKey]map[string]actorName)
	page := tokenEditPage{
		ID:       tok.ID,
		Label:    tok.Label,
		Services: services,
		Shown:    identitySetDigest(services),
	}
	held := make(map[string]store.Grant, len(grants))
	for _, g := range grants {
		value := grantValueOf(g)
		held[value] = g
		if !offered[value] {
			page.Kept = append(page.Kept, d.grantView(g, names))
			continue
		}
		// A stored entry whose tool the service no longer offers cannot be
		// ticked in the form. It is kept as it is, so an edit cannot drop it.
		unknown := d.unknownTools(g.Service, g.Tools)
		if len(unknown) > 0 {
			kept := d.grantView(g, names)
			kept.Tools = unknown
			kept.Write = anyToolWrite(unknown)
			page.Kept = append(page.Kept, kept)
		}
	}
	for i := range page.Services {
		for j := range page.Services[i].Actors {
			a := &page.Services[i].Actors[j]
			g, ok := held[a.Value]
			if !ok {
				continue
			}
			a.Checked = true
			a.Write = g.Write
			a.AllTools = g.Tools == nil
			a.Tools = d.toolViews(page.Services[i].Name, a.Value, g.Tools)
		}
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

	services := d.grantServices()
	if !formMatchesShown(r.PostForm["shown"], services) {
		d.renderTokenEditProblems(w, r, tok, []string{staleFormText})
		return
	}

	grants, problems := d.editGrants(offeredGrantValues(services), current, r.PostForm["grant"], r.PostForm["write"],
		r.PostForm["alltools"], r.PostForm["tool"], r.PostForm["toolwrite"])
	if len(problems) > 0 {
		d.renderTokenEditProblems(w, r, tok, problems)
		return
	}

	now := d.clock.Now()
	err = d.store.ReplaceGrants(tok.ID, grants, now.Unix(), &store.AuditRow{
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

// identitySetDigest is a stable digest of the identity checkboxes a grant form
// offers. The edit form carries it in its "shown" field so that a submission
// built from an older page is refused when background discovery changed the
// offered identities meanwhile.
func identitySetDigest(services []grantServiceView) string {
	offered := offeredGrantValues(services)
	values := make([]string, 0, len(offered))
	for v := range offered {
		values = append(values, v)
	}
	sort.Strings(values)
	h := sha256.New()
	for _, v := range values {
		h.Write([]byte(strconv.Itoa(len(v)) + ":"))
		h.Write([]byte(v))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// formMatchesShown reports whether the submitted edit form was rendered from
// the identities the broker offers now: it must carry exactly one "shown"
// value and that value must be the digest of services.
func formMatchesShown(shownValues []string, services []grantServiceView) bool {
	if len(shownValues) != 1 || shownValues[0] == "" {
		return false
	}
	return shownValues[0] == identitySetDigest(services)
}

// editGrants validates the grants an edit form sends exactly like the creation
// form and returns the grants of the token afterwards: the ones the form could
// not show, unchanged, plus the ones it sent. offered is the set of identities
// the submitted form was rendered with, which the caller confirmed still
// matches the broker's choices now.
func (d *Dashboard) editGrants(offered map[string]bool, current []store.Grant, grantValues, writeValues, allToolValues, toolValues, toolWriteValues []string) ([]store.Grant, []string) {
	problems := writeWithoutGrant(writeValues, grantValues)
	sent, grantProblems := d.parseGrants(grantValues, allToolValues, toolValues, toolWriteValues, current)
	problems = append(problems, grantProblems...)
	if len(problems) > 0 {
		return nil, problems
	}
	sent = applyWrite(sent, writeValues)

	next := make([]store.Grant, 0, len(current)+len(sent))
	seen := make(map[grantTriple]bool, len(current)+len(sent))
	for _, g := range current {
		if offered[grantValueOf(g)] {
			// The form showed this grant: the submission decides whether it stays.
			continue
		}
		triple := grantTriple{g.Service, g.PrincipalID, g.ActorID}
		if seen[triple] {
			continue
		}
		seen[triple] = true
		next = append(next, g)
	}
	for _, g := range sent {
		triple := grantTriple{g.Service, g.PrincipalID, g.ActorID}
		if seen[triple] {
			continue
		}
		seen[triple] = true
		next = append(next, g)
	}
	return next, nil
}

// renderTokenEditProblems shows the edit form again with what was wrong with
// the submission. Nothing changed, so the boxes show the token's stored grants.
func (d *Dashboard) renderTokenEditProblems(w http.ResponseWriter, r *http.Request, tok store.Token, problems []string) {
	page, err := d.tokenEditPage(tok)
	if err != nil {
		d.logger.Error("dashboard: cannot read the tokens")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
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

// tokenLabel finds the label of the token with this id.
func (d *Dashboard) tokenLabel(id int64) (string, bool, error) {
	tokens, err := d.store.ListTokens()
	if err != nil {
		return "", false, err
	}
	for _, tok := range tokens {
		if tok.ID == id {
			return tok.Label, true, nil
		}
	}
	return "", false, nil
}

// renderTokenProblems shows the creation form again with what was wrong with
// the submission and the label it carried.
func (d *Dashboard) renderTokenProblems(w http.ResponseWriter, r *http.Request,
	label string, problems []string, status int) {
	page, err := d.tokensPage(label)
	if err != nil {
		d.logger.Error("dashboard: cannot read the tokens")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	page.Errors = problems
	d.render(w, r, status, "tokens", page)
}

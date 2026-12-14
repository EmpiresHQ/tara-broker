package dashboard

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The tokens page: the agent tokens the store holds, the form that creates one
// and the POST that revokes one. A token string is written to exactly one
// response and to nothing else: not to the audit, not to a log, not to a URL.
// The router is the only reader of the tokens table that ever sees a hash; this
// page sees the label, the grants and the times.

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
	// with a Revoke button.
	RevokedAt string
	Grants    []grantView
}

// grantView is one grant as the page shows it: "service: actor name
// (relation)". The actor is named when the broker knows it and shown by its id
// when it does not, which happens for a grant of a principal the session no
// longer resolves to.
type grantView struct {
	Service  string
	Actor    string
	Relation string
}

// grantServiceView is one block of the creation form: the identities one
// service offers a token.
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

// grantActorView is one checkbox of the creation form.
type grantActorView struct {
	Value string // service|principal|actor
	Label string // "Mari Tamm (SELF)"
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

	grants, problems := d.tokenGrants(r.PostForm["grant"])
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
	v := grantView{Service: g.Service, Actor: g.ActorID}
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
		if st.Principal == nil {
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
		if principalID(after) != st.Principal.ID {
			v.PrincipalChanged = true
			views = append(views, v)
			continue
		}
		for _, a := range actors {
			v.Actors = append(v.Actors, grantActorView{
				Value: strings.Join([]string{st.Service, st.Principal.ID, a.ID}, grantSeparator),
				Label: actorLabel(a),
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

// tokenGrants checks the grant values of one submission against the broker as
// it is now. Every value is checked, so one stale grant refuses the whole
// submission: a token with the rest would act differently from the form the
// owner read.
func (d *Dashboard) tokenGrants(values []string) ([]store.Grant, []string) {
	var grants []store.Grant
	var problems []string
	seen := make(map[store.Grant]bool, len(values))

	for _, value := range values {
		parts := strings.Split(value, grantSeparator)
		if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
			problems = append(problems, malformedGrantText)
			continue
		}
		service, principalID, actorID := parts[0], parts[1], parts[2]

		st, err := d.broker.Status(service)
		if err != nil {
			if tara.CodeOf(err) == tara.CodeBadRequest {
				problems = append(problems, unknownServiceText)
			} else {
				d.logger.Error("dashboard: cannot read a service",
					"service", service, "code", string(tara.CodeOf(err)))
				problems = append(problems, unreadableServiceText)
			}
			continue
		}
		if st.Principal == nil || st.Principal.ID != principalID {
			problems = append(problems, stalePrincipalText)
			continue
		}

		actors, err := d.broker.Actors(service)
		if err != nil {
			d.logger.Error("dashboard: cannot read the identities of a service",
				"service", service, "code", string(tara.CodeOf(err)))
			problems = append(problems, unreadableServiceText)
			continue
		}
		// The status and the identities are two reads, and the session can be
		// replaced between them: an identity of the principal connected now
		// may not be granted under the id of the principal the form named.
		after, err := d.broker.Status(service)
		if err != nil {
			d.logger.Error("dashboard: cannot read a service",
				"service", service, "code", string(tara.CodeOf(err)))
			problems = append(problems, unreadableServiceText)
			continue
		}
		if after.Principal == nil || after.Principal.ID != principalID {
			problems = append(problems, stalePrincipalText)
			continue
		}
		if !hasActor(actors, actorID) {
			problems = append(problems, unknownIdentityText)
			continue
		}

		grant := store.Grant{Service: service, PrincipalID: principalID, ActorID: actorID}
		if seen[grant] {
			continue
		}
		seen[grant] = true
		grants = append(grants, grant)
	}

	if len(grants) == 0 && len(problems) == 0 {
		problems = append(problems, grantRequiredText)
	}
	return grants, problems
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

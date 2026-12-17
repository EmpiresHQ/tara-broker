package dashboard

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The new/edit grant form model and its strict selector decoder: both are built
// from the full compiled portal catalog, the declared tools and the shared
// registry, never from target actors or a connected principal. The token's
// saved grants are the second input of the digest, so a connection change
// alone never makes a rendered form stale while an interleaved saved edit does.

const (
	// Fixed scope texts of the three selectable kinds of rule.
	grantSelfScope           = "Only the verified owner."
	grantAllRepresentedScope = "Every eligible represented person, including people added later. Excludes the owner, organizations, and removed or refused actors."
	grantPersonScopePrefix   = "Only the named person: "
	ruleSelfLabel            = "The owner (self)"
	ruleAllRepresentedLabel  = "All represented people"

	// Fixed dormant reasons of a saved rule that currently grants nothing.
	dormantUnboundOwner        = "Waiting for a verified owner to sign in."
	dormantServiceDisabled     = "The service is disabled."
	dormantServiceNotConnected = "The service is not connected."
	dormantPrincipalUnproven   = "The connected principal is not a verified person."
	dormantOwnerMismatch       = "The service is connected as a different owner."
	dormantNoRepresented       = "No represented person is confirmed for this service yet."
	dormantNotActive           = "The rule is not active yet."

	// Fixed sentences of a refused rule submission. None quotes a personal
	// code, a name, a tool or any other value of the submission.
	staleRuleFormText    = "The grant choices changed meanwhile. Reload the page and choose again."
	malformedRuleText    = "A rule is incomplete. Reload the page and choose again."
	unknownPersonText    = "A rule names a person who is not known. Reload the page."
	ownerChoiceText      = "Choose one verified owner for the new rules."
	ownerUnknownText     = "A rule names an owner who is not a verified owner."
	toolWithoutGrantText = "A tool choice needs its identity to be chosen too."
	removalRuleText      = "A rule to remove is not one of the unavailable rules of the token. Reload the page."
)

// grantFormModel is the shared new/edit model of the token grant form.
type grantFormModel struct {
	Digest       string
	OwnerChoices []grantPersonChoice
	Services     []grantServiceChoice
	Rules        []grantRuleView
	// Unavailable are saved selector rules whose catalog service or person is
	// no longer offered as a normal choice; the edit form carries an explicit
	// removal checkbox for each.
	Unavailable []grantRuleView
}

// grantPersonChoice is one registry person offered as a named choice or an
// owner pin. The form value uses the internal registry reference only.
type grantPersonChoice struct {
	PersonID int64
	Label    string
}

// grantServiceChoice is one catalog service block of the grant form.
type grantServiceChoice struct {
	Name     string
	Title    string
	Disabled bool
	Choices  []grantChoiceView
}

// grantChoiceView is one selectable scope of a service.
type grantChoiceView struct {
	Value         string
	Service       string
	Selector      string
	PersonID      int64
	Label         string
	Scope         string
	Saved         bool
	Write         bool
	AllTools      bool
	OwnerID       int64
	DormantReason string
	Active        bool
	ActiveMatches int
	Tools         []grantToolChoiceView
}

// grantToolChoiceView is one declared tool row of a scope choice.
type grantToolChoiceView struct {
	Value        string
	Name         string
	Description  string
	Write        bool
	Checked      bool
	WriteChecked bool
}

// ToolSummary is the text of one scope choice's tools block: "All tools" or
// how many declared tools the choice has ticked.
func (c grantChoiceView) ToolSummary() string {
	if c.AllTools {
		return "All tools"
	}
	n := 0
	for _, tool := range c.Tools {
		if tool.Checked {
			n++
		}
	}
	return strconv.Itoa(n) + " tools"
}

// grantRuleView is one saved selector rule with its selected scope, dormant
// reason and current activation.
type grantRuleView struct {
	Value         string
	Service       string
	Selector      string
	PersonID      int64
	OwnerID       int64
	Label         string
	Scope         string
	Write         bool
	AllTools      bool
	Tools         []store.ToolAccess
	DormantReason string
	Active        bool
	ActiveMatches int
}

// grantCatalogEntry is one service of the compiled catalog with its declared
// tools, independent of whether the service is enabled or connected.
type grantCatalogEntry struct {
	Name     string
	Title    string
	Disabled bool
	Tools    []service.Tool
}

// grantActivation is the current activation of one saved selector rule.
type grantActivation struct {
	active  bool
	matches int
	dormant string
}

// grantFormContext holds everything one model build or decoder call reads.
type grantFormContext struct {
	model             grantFormModel
	catalog           []grantCatalogEntry
	catalogByName     map[string]grantCatalogEntry
	declaredTools     map[string]map[string]service.Tool
	identities        []store.KnownIdentity
	identityByPerson  map[int64]store.KnownIdentity
	identityCodeByID  map[int64]string
	candidates        []store.KnownIdentity
	candidateByPerson map[int64]bool
	current           []store.Grant
	savedByValue      map[string]store.Grant
	unavailableValues map[string]bool
	statuses          map[string]tara.Status
}

// grantRuleDraft is one selected scope parsed from a form value.
type grantRuleDraft struct {
	value    string
	service  string
	selector string
	personID int64
}

// grantToolSelection is one chosen tool row of a rule with its write state.
type grantToolSelection struct {
	writeCapable bool
	write        bool
}

// grantFormModel builds the shared new/edit grant form model. tokenID zero is
// the creation form; a positive token id is the edit form of that token.
func (d *Dashboard) grantFormModel(tokenID int64) (grantFormModel, error) {
	ctx, err := d.loadGrantForm(tokenID)
	if err != nil {
		return grantFormModel{}, err
	}
	return ctx.model, nil
}

// loadGrantForm reads the catalog, registry, saved grants and statuses once and
// builds the public model plus the private lookup tables the decoder shares.
func (d *Dashboard) loadGrantForm(tokenID int64) (grantFormContext, error) {
	if tokenID < 0 {
		return grantFormContext{}, errors.New("grant form needs a nonnegative token id")
	}
	identities, err := d.store.KnownIdentities()
	if err != nil {
		return grantFormContext{}, err
	}
	contact, err := d.store.ContactForm()
	if err != nil {
		return grantFormContext{}, err
	}
	var current []store.Grant
	if tokenID > 0 {
		current, err = d.store.GrantsOf(tokenID)
		if err != nil {
			return grantFormContext{}, err
		}
	}
	ctx := grantFormContext{
		catalog:           d.grantCatalogEntries(),
		catalogByName:     make(map[string]grantCatalogEntry),
		declaredTools:     make(map[string]map[string]service.Tool),
		identities:        identities,
		identityByPerson:  make(map[int64]store.KnownIdentity, len(identities)),
		identityCodeByID:  make(map[int64]string, len(identities)),
		candidates:        contact.Candidates,
		candidateByPerson: make(map[int64]bool, len(contact.Candidates)),
		current:           current,
		savedByValue:      make(map[string]store.Grant),
		unavailableValues: make(map[string]bool),
		statuses:          make(map[string]tara.Status),
	}
	for _, entry := range ctx.catalog {
		ctx.catalogByName[entry.Name] = entry
		tools := make(map[string]service.Tool, len(entry.Tools))
		for _, tool := range entry.Tools {
			tools[tool.Name] = tool
		}
		ctx.declaredTools[entry.Name] = tools
	}
	for _, id := range identities {
		ctx.identityByPerson[id.PersonID] = id
		ctx.identityCodeByID[id.PersonID] = id.IDCode
	}
	for _, candidate := range contact.Candidates {
		ctx.candidateByPerson[candidate.PersonID] = true
	}
	for _, g := range current {
		if g.Selector != "" {
			ctx.savedByValue[grantRuleValueOf(g)] = g
		}
	}
	for _, st := range d.broker.Statuses() {
		if st.Service == "" {
			continue
		}
		if _, seen := ctx.statuses[st.Service]; !seen {
			ctx.statuses[st.Service] = st
		}
	}

	activations, err := d.grantRuleActivations(tokenID, current, identities, ctx.statuses)
	if err != nil {
		return grantFormContext{}, err
	}

	model := grantFormModel{
		OwnerChoices: make([]grantPersonChoice, 0, len(contact.Candidates)),
		Services:     make([]grantServiceChoice, 0, len(ctx.catalog)),
	}
	for _, candidate := range contact.Candidates {
		model.OwnerChoices = append(model.OwnerChoices, grantPersonChoice{
			PersonID: candidate.PersonID,
			Label:    personChoiceLabel(candidate),
		})
	}
	for _, g := range current {
		if g.Selector == "" {
			continue
		}
		value := grantRuleValueOf(g)
		label, scope := grantScopeOf(g, ctx.identityByPerson)
		act := activations[value]
		model.Rules = append(model.Rules, grantRuleView{
			Value:         value,
			Service:       g.Service,
			Selector:      g.Selector,
			PersonID:      g.PersonID,
			OwnerID:       g.OwnerID,
			Label:         label,
			Scope:         scope,
			Write:         g.Write,
			AllTools:      g.Tools == nil,
			Tools:         append([]store.ToolAccess(nil), g.Tools...),
			DormantReason: act.dormant,
			Active:        act.active,
			ActiveMatches: act.matches,
		})
	}
	for _, entry := range ctx.catalog {
		view := grantServiceChoice{
			Name:     entry.Name,
			Title:    entry.Title,
			Disabled: entry.Disabled,
			Choices:  make([]grantChoiceView, 0, 2+len(identities)),
		}
		view.Choices = append(view.Choices,
			ctx.choiceView(entry, store.GrantSelf, 0, ruleSelfLabel, grantSelfScope, activations),
			ctx.choiceView(entry, store.GrantAllRepresented, 0, ruleAllRepresentedLabel, grantAllRepresentedScope, activations))
		for _, id := range identities {
			label := personChoiceLabel(id)
			view.Choices = append(view.Choices,
				ctx.choiceView(entry, store.GrantPerson, id.PersonID, label, grantPersonScopePrefix+label, activations))
		}
		model.Services = append(model.Services, view)
	}
	offered := make(map[string]bool)
	for _, service := range model.Services {
		for _, choice := range service.Choices {
			offered[choice.Value] = true
		}
	}
	for _, rule := range model.Rules {
		if offered[rule.Value] {
			continue
		}
		model.Unavailable = append(model.Unavailable, rule)
		ctx.unavailableValues[rule.Value] = true
	}
	model.Digest = grantFormDigest(ctx.catalog, identities, contact.Candidates, current)
	ctx.model = model
	return ctx, nil
}

// choiceView builds one selectable scope of a service, including its saved
// state and declared tool rows.
func (ctx *grantFormContext) choiceView(entry grantCatalogEntry, selector string, personID int64,
	label, scope string, activations map[string]grantActivation) grantChoiceView {
	value := grantRuleValue(entry.Name, selector, personID)
	v := grantChoiceView{
		Value:    value,
		Service:  entry.Name,
		Selector: selector,
		PersonID: personID,
		Label:    label,
		Scope:    scope,
		AllTools: true,
	}
	saved, ok := ctx.savedByValue[value]
	savedTools := make(map[string]store.ToolAccess)
	if ok {
		v.Saved = true
		v.Write = saved.Write
		v.AllTools = saved.Tools == nil
		v.OwnerID = saved.OwnerID
		act := activations[value]
		v.DormantReason = act.dormant
		v.Active = act.active
		v.ActiveMatches = act.matches
		for _, tool := range saved.Tools {
			savedTools[tool.Name] = tool
		}
	}
	declared := make(map[string]bool, len(entry.Tools))
	for _, tool := range entry.Tools {
		declared[tool.Name] = true
		stored := savedTools[tool.Name]
		v.Tools = append(v.Tools, grantToolChoiceView{
			Value:        value + grantSeparator + tool.Name,
			Name:         tool.Name,
			Description:  firstSentence(tool.Description),
			Write:        tool.Write,
			Checked:      ok && v.AllTools == false && stored.Name != "",
			WriteChecked: ok && v.AllTools == false && stored.Name != "" && stored.Write,
		})
	}
	// A stored tool the catalog no longer declares stays visible and checked
	// so an edit can keep it without widening the list.
	if ok {
		for _, stored := range saved.Tools {
			if declared[stored.Name] {
				continue
			}
			v.Tools = append(v.Tools, grantToolChoiceView{
				Value:        value + grantSeparator + stored.Name,
				Name:         stored.Name,
				Checked:      true,
				Write:        stored.Write,
				WriteChecked: stored.Write,
			})
		}
	}
	return v
}

// grantCatalogEntries builds the complete catalog in the broker's service
// order, followed by any provider the broker does not list, sorted by name.
// Disabled and disconnected services are included; no target actor or connected
// principal is consulted.
func (d *Dashboard) grantCatalogEntries() []grantCatalogEntry {
	statuses := d.broker.Statuses()
	byName := make(map[string]tara.Status, len(statuses))
	order := make([]string, 0, len(statuses))
	for _, st := range statuses {
		if st.Service == "" {
			continue
		}
		if _, seen := byName[st.Service]; seen {
			continue
		}
		byName[st.Service] = st
		order = append(order, st.Service)
	}
	var extra []string
	for name := range d.services {
		if _, seen := byName[name]; !seen {
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	order = append(order, extra...)

	entries := make([]grantCatalogEntry, 0, len(order))
	for _, name := range order {
		st, hasStatus := byName[name]
		provider := d.services[name]
		entry := grantCatalogEntry{Name: name, Title: name}
		if hasStatus && st.Title != "" {
			entry.Title = st.Title
		}
		if provider != nil {
			if title := provider.Title(); title != "" {
				entry.Title = title
			}
			entry.Tools = append([]service.Tool(nil), provider.Tools()...)
		}
		if hasStatus && st.State == tara.StateDisabled {
			entry.Disabled = true
		}
		entries = append(entries, entry)
	}
	return entries
}

// grantRuleValue is the form value of one selector scope.
func grantRuleValue(service, selector string, personID int64) string {
	if selector == store.GrantPerson {
		return service + grantSeparator + selector + grantSeparator + strconv.FormatInt(personID, 10)
	}
	return service + grantSeparator + selector
}

// grantRuleValueOf is the form value of one saved selector rule.
func grantRuleValueOf(g store.Grant) string {
	return grantRuleValue(g.Service, g.Selector, g.PersonID)
}

// grantScopeOf returns the display label and scope text of one saved rule.
func grantScopeOf(g store.Grant, identities map[int64]store.KnownIdentity) (string, string) {
	switch g.Selector {
	case store.GrantSelf:
		return ruleSelfLabel, grantSelfScope
	case store.GrantAllRepresented:
		return ruleAllRepresentedLabel, grantAllRepresentedScope
	case store.GrantPerson:
		label := "Person " + strconv.FormatInt(g.PersonID, 10)
		if id, ok := identities[g.PersonID]; ok {
			label = personChoiceLabel(id)
		}
		return label, grantPersonScopePrefix + label
	default:
		return g.Selector, g.Selector
	}
}

// grantFormDigest hashes the editable choices (catalog, declared tools, known
// people and verified owner candidates) and the token's saved settings. It
// never includes broker connection state, so a connect or disconnect alone
// leaves a rendered form valid.
func grantFormDigest(catalog []grantCatalogEntry, identities []store.KnownIdentity,
	candidates []store.KnownIdentity, current []store.Grant) string {
	h := sha256.New()
	add := func(s string) {
		h.Write([]byte(strconv.Itoa(len(s))))
		h.Write([]byte{':'})
		h.Write([]byte(s))
	}
	add("grant-form-v1")
	add("catalog")
	h.Write([]byte(strconv.Itoa(len(catalog))))
	for _, entry := range catalog {
		add(entry.Name)
		h.Write([]byte(strconv.Itoa(len(entry.Tools))))
		for _, tool := range entry.Tools {
			add(tool.Name)
			add(strconv.FormatBool(tool.Write))
		}
	}
	add("people")
	h.Write([]byte(strconv.Itoa(len(identities))))
	for _, id := range identities {
		add(strconv.FormatInt(id.PersonID, 10))
		add(id.IDCode)
		add(id.Name)
	}
	add("owners")
	h.Write([]byte(strconv.Itoa(len(candidates))))
	for _, candidate := range candidates {
		add(strconv.FormatInt(candidate.PersonID, 10))
	}
	add("saved")
	h.Write([]byte(strconv.Itoa(len(current))))
	for _, g := range current {
		add(g.Service)
		add(g.PrincipalID)
		add(g.ActorID)
		add(g.Selector)
		add(strconv.FormatInt(g.PersonID, 10))
		add(strconv.FormatInt(g.OwnerID, 10))
		add(strconv.FormatBool(g.Write))
		if g.Tools == nil {
			add("all-tools")
			continue
		}
		add("limited")
		h.Write([]byte(strconv.Itoa(len(g.Tools))))
		for _, tool := range g.Tools {
			add(tool.Name)
			add(strconv.FormatBool(tool.Write))
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// grantRuleActivations reports the current activation and dormant reason of
// every saved selector rule of one token.
func (d *Dashboard) grantRuleActivations(tokenID int64, current []store.Grant,
	identities []store.KnownIdentity, statuses map[string]tara.Status) (map[string]grantActivation, error) {
	out := make(map[string]grantActivation)
	var rules, legacy []store.Grant
	for _, g := range current {
		if g.Selector == "" {
			legacy = append(legacy, g)
		} else {
			rules = append(rules, g)
		}
	}
	if len(rules) == 0 {
		return out, nil
	}
	var expansions []store.Grant
	if tokenID > 0 {
		effective, err := d.store.EffectiveGrants(tokenID)
		if err != nil {
			return nil, err
		}
		expansions = subtractStoredGrants(effective, legacy)
	}
	codeByPerson := make(map[int64]string, len(identities))
	for _, id := range identities {
		codeByPerson[id.PersonID] = id.IDCode
	}
	actorCodes := make(map[string]map[string]string)

	for _, rule := range rules {
		blocked, blockReason, err := d.grantServiceBlockReason(rule, statuses)
		if err != nil {
			return nil, err
		}
		if blocked {
			out[grantRuleValueOf(rule)] = grantActivation{dormant: blockReason}
			continue
		}
		if rule.OwnerID <= 0 {
			out[grantRuleValueOf(rule)] = grantActivation{dormant: dormantUnboundOwner}
			continue
		}
		st := statuses[rule.Service]
		scopePerson, err := d.store.LoginPerson(rule.Service, st.Principal.ID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			out[grantRuleValueOf(rule)] = grantActivation{dormant: dormantPrincipalUnproven}
			continue
		case err != nil:
			return nil, err
		case scopePerson != rule.OwnerID:
			out[grantRuleValueOf(rule)] = grantActivation{dormant: dormantOwnerMismatch}
			continue
		}
		matchedActors := make(map[string]bool)
		for _, exp := range expansions {
			if exp.Service != rule.Service || exp.Write != rule.Write || !sameStoredTools(exp.Tools, rule.Tools) {
				continue
			}
			switch {
			case rule.Selector == store.GrantSelf ||
				(rule.Selector == store.GrantPerson && rule.PersonID == rule.OwnerID):
				if exp.ActorID == exp.PrincipalID {
					matchedActors[exp.ActorID] = true
				}
			case rule.Selector == store.GrantPerson:
				target := codeByPerson[rule.PersonID]
				if target == "" {
					continue
				}
				key := exp.Service + "\x00" + exp.PrincipalID
				codes, cached := actorCodes[key]
				if !cached {
					rows, err := d.store.ListActors(exp.Service, exp.PrincipalID)
					if err != nil {
						return nil, err
					}
					codes = make(map[string]string, len(rows))
					for _, row := range rows {
						if code := grantCanonicalPersonCode(exp.Service, row.ID); code != "" {
							codes[row.ID] = code
						}
					}
					actorCodes[key] = codes
				}
				if codes[exp.ActorID] == target {
					matchedActors[exp.ActorID] = true
				}
			case rule.Selector == store.GrantAllRepresented:
				if exp.ActorID != exp.PrincipalID {
					matchedActors[exp.ActorID] = true
				}
			}
		}
		matches := len(matchedActors)
		act := grantActivation{matches: matches, active: matches > 0}
		if !act.active {
			reason, err := d.grantRuleDormantRest(rule, statuses)
			if err != nil {
				return nil, err
			}
			act.dormant = reason
		}
		out[grantRuleValueOf(rule)] = act
	}
	return out, nil
}

// grantServiceBlockReason reports whether the service state alone keeps a rule
// dormant right now: a disabled service or one that is not connected cannot
// activate any rule, whatever the store still holds from an earlier scope.
func (d *Dashboard) grantServiceBlockReason(rule store.Grant, statuses map[string]tara.Status) (bool, string, error) {
	enabled, err := d.store.ServiceEnabled(rule.Service)
	if err != nil {
		return false, "", err
	}
	st, hasStatus := statuses[rule.Service]
	if !enabled || (hasStatus && st.State == tara.StateDisabled) {
		return true, dormantServiceDisabled, nil
	}
	if !hasStatus || st.State != tara.StateConnected || st.Principal == nil || st.Principal.ID == "" {
		return true, dormantServiceNotConnected, nil
	}
	return false, "", nil
}

// grantRuleDormantRest chooses the fixed reason why a rule of an enabled,
// connected service currently grants nothing.
func (d *Dashboard) grantRuleDormantRest(rule store.Grant, statuses map[string]tara.Status) (string, error) {
	if rule.OwnerID <= 0 {
		return dormantUnboundOwner, nil
	}
	st := statuses[rule.Service]
	personID, err := d.store.LoginPerson(rule.Service, st.Principal.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return dormantPrincipalUnproven, nil
	case err != nil:
		return "", err
	case personID != rule.OwnerID:
		return dormantOwnerMismatch, nil
	}
	if (rule.Selector == store.GrantPerson && rule.PersonID != rule.OwnerID) ||
		rule.Selector == store.GrantAllRepresented {
		return dormantNoRepresented, nil
	}
	return dormantNotActive, nil
}

// grantCanonicalPersonCode extracts the canonical Estonian code from a cached
// actor key the same way the store matches registry people.
func grantCanonicalPersonCode(service, raw string) string {
	code := raw
	if service == "eesti" && strings.HasPrefix(code, "EE") {
		code = code[len("EE"):]
	}
	if len(code) != 11 {
		return ""
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return ""
		}
	}
	return code
}

// subtractStoredGrants removes one occurrence of every legacy exact grant from
// an effective grant list, leaving the selector expansions behind.
func subtractStoredGrants(all, remove []store.Grant) []store.Grant {
	used := make([]bool, len(remove))
	out := make([]store.Grant, 0, len(all))
	for _, g := range all {
		matched := false
		for i, r := range remove {
			if used[i] {
				continue
			}
			if g.Service == r.Service && g.PrincipalID == r.PrincipalID && g.ActorID == r.ActorID &&
				g.Write == r.Write && sameStoredTools(g.Tools, r.Tools) {
				used[i] = true
				matched = true
				break
			}
		}
		if !matched {
			out = append(out, g)
		}
	}
	return out
}

// sameStoredTools compares two tool lists, distinguishing a nil all-tools list
// from a non-nil limited list.
func sameStoredTools(a, b []store.ToolAccess) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// grantFormSelection is the decoded configuration of one grant form
// submission: the selector rules to store, which scopes the model offered and
// which unavailable saved rules the owner checked for explicit removal.
type grantFormSelection struct {
	Grants   []store.Grant
	Offered  map[string]bool
	Removals map[string]bool
}

// decodeGrantForm validates a selector-rule submission against the current
// model and returns the rules it describes.
func (d *Dashboard) decodeGrantForm(tokenID int64, post url.Values) ([]store.Grant, []string, error) {
	selection, problems, err := d.decodeGrantFormSelection(tokenID, post)
	return selection.Grants, problems, err
}

// decodeGrantFormSelection is decodeGrantForm with the offered scope values
// and the explicitly removed unavailable rules the edit path also needs.
func (d *Dashboard) decodeGrantFormSelection(tokenID int64, post url.Values) (grantFormSelection, []string, error) {
	ctx, err := d.loadGrantForm(tokenID)
	if err != nil {
		return grantFormSelection{}, nil, err
	}
	offered := make(map[string]bool)
	for _, service := range ctx.model.Services {
		for _, choice := range service.Choices {
			offered[choice.Value] = true
		}
	}
	shown := post["shown"]
	if len(shown) != 1 || shown[0] == "" || shown[0] != ctx.model.Digest {
		return grantFormSelection{}, []string{staleRuleFormText}, nil
	}

	// Explicit removal of an unavailable saved selector. The value must be a
	// rule the current model rendered as unavailable, never an offered scope
	// or a forged value; the shown digest already pinned the saved rules.
	removals := make(map[string]bool)
	for _, raw := range post["remove"] {
		if raw == "" || removals[raw] || !ctx.unavailableValues[raw] {
			return grantFormSelection{}, []string{removalRuleText}, nil
		}
		removals[raw] = true
	}

	// 1. The selected scopes.
	var drafts []grantRuleDraft
	chosen := make(map[string]grantRuleDraft)
	for _, raw := range post["grant"] {
		draft, problem := parseGrantRuleValue(&ctx, raw)
		if problem != "" {
			return grantFormSelection{}, []string{problem}, nil
		}
		if _, duplicate := chosen[draft.value]; duplicate {
			return grantFormSelection{}, []string{malformedRuleText}, nil
		}
		chosen[draft.value] = draft
		drafts = append(drafts, draft)
	}

	// 2. The "All tools" boxes.
	allTools := make(map[string]bool)
	for _, raw := range post["alltools"] {
		if _, problem := parseGrantRuleValue(&ctx, raw); problem != "" {
			return grantFormSelection{}, []string{problem}, nil
		}
		if _, ok := chosen[raw]; !ok {
			return grantFormSelection{}, []string{toolWithoutGrantText}, nil
		}
		if allTools[raw] {
			return grantFormSelection{}, []string{malformedRuleText}, nil
		}
		allTools[raw] = true
	}

	// 3. The chosen tool rows.
	toolsByRule := make(map[string]map[string]*grantToolSelection)
	for _, raw := range post["tool"] {
		ruleValue, toolName, ok := splitToolValue(raw)
		if !ok {
			return grantFormSelection{}, []string{unknownToolText}, nil
		}
		draft, ok := chosen[ruleValue]
		if !ok {
			return grantFormSelection{}, []string{toolWithoutGrantText}, nil
		}
		capable, found := ctx.toolWriteCapable(draft.service, ruleValue, toolName)
		if !found {
			return grantFormSelection{}, []string{unknownToolText}, nil
		}
		byRule := toolsByRule[ruleValue]
		if byRule == nil {
			byRule = make(map[string]*grantToolSelection)
			toolsByRule[ruleValue] = byRule
		}
		if _, duplicate := byRule[toolName]; duplicate {
			return grantFormSelection{}, []string{malformedRuleText}, nil
		}
		byRule[toolName] = &grantToolSelection{writeCapable: capable}
	}

	// 4. The write boxes of individual tools.
	for _, raw := range post["toolwrite"] {
		ruleValue, toolName, ok := splitToolValue(raw)
		if !ok {
			return grantFormSelection{}, []string{toolWriteText}, nil
		}
		sel := toolsByRule[ruleValue][toolName]
		if sel == nil || !sel.writeCapable {
			return grantFormSelection{}, []string{toolWriteText}, nil
		}
		sel.write = true
	}

	// 5. The write boxes of whole rules.
	writes := make(map[string]bool)
	for _, raw := range post["write"] {
		if _, problem := parseGrantRuleValue(&ctx, raw); problem != "" {
			return grantFormSelection{}, []string{problem}, nil
		}
		if _, ok := chosen[raw]; !ok {
			return grantFormSelection{}, []string{writeWithoutGrantText}, nil
		}
		if writes[raw] {
			return grantFormSelection{}, []string{malformedRuleText}, nil
		}
		writes[raw] = true
	}

	// 6. The owner pin of new or still-unbound rules.
	ownerID := int64(0)
	owners := post["owner"]
	if len(owners) > 1 {
		return grantFormSelection{}, []string{ownerChoiceText}, nil
	}
	if len(owners) == 1 {
		id, ok := parseCanonicalPositiveID(owners[0])
		if !ok || !ctx.candidateByPerson[id] {
			return grantFormSelection{}, []string{ownerUnknownText}, nil
		}
		ownerID = id
	}

	// 7. Build the rules and validate owner pins and write combinations.
	grants := make([]store.Grant, 0, len(drafts))
	var problems []string
	for _, draft := range drafts {
		g := store.Grant{Service: draft.service, Selector: draft.selector, PersonID: draft.personID}
		saved, hasSaved := ctx.savedByValue[draft.value]
		switch {
		case hasSaved && saved.OwnerID > 0:
			// A bound rule keeps its pin: the owner choice applies only to new
			// or still-unbound rules.
			g.OwnerID = saved.OwnerID
		case ownerID != 0:
			g.OwnerID = ownerID
		case len(ctx.candidates) == 1:
			g.OwnerID = ctx.candidates[0].PersonID
		case len(ctx.candidates) == 0:
			g.OwnerID = 0
		default:
			problems = append(problems, ownerChoiceText)
			continue
		}
		if allTools[draft.value] {
			g.Tools = nil
			g.Write = writes[draft.value]
			grants = append(grants, g)
			continue
		}
		if writes[draft.value] {
			problems = append(problems, toolWriteText)
			continue
		}
		selected := toolsByRule[draft.value]
		chosenTools := make([]store.ToolAccess, 0, len(selected))
		for name, sel := range selected {
			chosenTools = append(chosenTools, store.ToolAccess{Name: name, Write: sel.write})
		}
		// A stored tool the catalog no longer declares is kept as it was, so
		// an edit cannot drop it by accident.
		if hasSaved && saved.Tools != nil {
			for _, stored := range saved.Tools {
				if _, declared := ctx.declaredTools[draft.service][stored.Name]; declared {
					continue
				}
				if _, already := selected[stored.Name]; already {
					continue
				}
				chosenTools = append(chosenTools, store.ToolAccess{Name: stored.Name, Write: stored.Write})
			}
		}
		if len(chosenTools) == 0 {
			problems = append(problems, noToolChosenText)
			continue
		}
		sort.Slice(chosenTools, func(i, j int) bool { return chosenTools[i].Name < chosenTools[j].Name })
		g.Tools = chosenTools
		g.Write = anyToolWrite(chosenTools)
		grants = append(grants, g)
	}
	if len(problems) > 0 {
		return grantFormSelection{}, problems, nil
	}
	return grantFormSelection{Grants: grants, Offered: offered, Removals: removals}, nil, nil
}

// parseGrantRuleValue decodes and validates one selector rule form value.
func parseGrantRuleValue(ctx *grantFormContext, raw string) (grantRuleDraft, string) {
	parts := strings.Split(raw, grantSeparator)
	var service, selector string
	var personID int64
	switch {
	case len(parts) == 2 && (parts[1] == store.GrantSelf || parts[1] == store.GrantAllRepresented):
		service, selector = parts[0], parts[1]
	case len(parts) == 3 && parts[1] == store.GrantPerson:
		service, selector = parts[0], parts[1]
		id, ok := parseCanonicalPositiveID(parts[2])
		if !ok {
			return grantRuleDraft{}, malformedRuleText
		}
		personID = id
	default:
		return grantRuleDraft{}, malformedRuleText
	}
	if _, ok := ctx.catalogByName[service]; !ok {
		return grantRuleDraft{}, unknownServiceText
	}
	if selector == store.GrantPerson {
		if _, ok := ctx.identityByPerson[personID]; !ok {
			return grantRuleDraft{}, unknownPersonText
		}
	}
	return grantRuleDraft{value: raw, service: service, selector: selector, personID: personID}, ""
}

// parseCanonicalPositiveID accepts only the canonical decimal form of a
// positive integer: no sign, spaces, leading zeroes or other characters.
func parseCanonicalPositiveID(raw string) (int64, bool) {
	if raw == "" || (len(raw) > 1 && raw[0] == '0') {
		return 0, false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, false
		}
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
		return 0, false
	}
	return id, true
}

// splitToolValue splits a tool form value into its rule value and tool name.
func splitToolValue(raw string) (string, string, bool) {
	parts := strings.Split(raw, grantSeparator)
	switch {
	case len(parts) == 3 && (parts[1] == store.GrantSelf || parts[1] == store.GrantAllRepresented):
		if parts[2] == "" {
			return "", "", false
		}
		return parts[0] + grantSeparator + parts[1], parts[2], true
	case len(parts) == 4 && parts[1] == store.GrantPerson:
		if parts[3] == "" {
			return "", "", false
		}
		return parts[0] + grantSeparator + parts[1] + grantSeparator + parts[2], parts[3], true
	default:
		return "", "", false
	}
}

// toolWriteCapable reports whether a tool name is selectable for a rule and
// whether it may write: a declared tool of the service, or a stored tool of
// that exact saved rule which the catalog no longer declares.
func (ctx *grantFormContext) toolWriteCapable(service, ruleValue, toolName string) (bool, bool) {
	if tool, ok := ctx.declaredTools[service][toolName]; ok {
		return tool.Write, true
	}
	if saved, ok := ctx.savedByValue[ruleValue]; ok {
		for _, tool := range saved.Tools {
			if tool.Name == toolName {
				return tool.Write, true
			}
		}
	}
	return false, false
}

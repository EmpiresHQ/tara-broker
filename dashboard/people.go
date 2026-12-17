package dashboard

import (
	"html/template"
	"strconv"
	"strings"
	"unicode"

	"github.com/EmpiresHQ/tara-broker/store"
)

// pageFuncs are the helpers the templates use to show people: portals send
// names in capitals and relations as codes, which read badly on a page.
var pageFuncs = template.FuncMap{
	"person":     personName,
	"relation":   relationText,
	"people":     groupByPerson,
	"ruleGroups": groupRuleViews,
}

// personName shows a name written all in capitals ("MARI-LIIS TAMM") with
// capitalised words ("Mari-Liis Tamm"); any other name is shown as it is.
func personName(name string) string {
	if strings.IndexFunc(name, unicode.IsLower) >= 0 {
		return name
	}
	out := []rune(strings.ToLower(name))
	start := true
	for i, r := range out {
		if start {
			out[i] = unicode.ToUpper(r)
		}
		start = r == ' ' || r == '-'
	}
	return string(out)
}

// relationText is the short word for a portal's relation code: SELF is the
// owner, CHILD1 and the like are children, anything else is shown in lower
// case.
func relationText(rel string) string {
	switch {
	case rel == "SELF":
		return "you"
	case strings.HasPrefix(rel, "CHILD"):
		return "child"
	}
	return strings.ToLower(rel)
}

// personAccess is one person of a token's grants and what the token may use
// for them, service by service.
type personAccess struct {
	Name               string
	Relation           string
	PerServiceRelation bool
	Services           []serviceAccess
}

// serviceAccess is one service of a person's grants.
type serviceAccess struct {
	Name     string
	Relation string
	Write    bool
	Tools    []store.ToolAccess // nil: every tool
}

// ruleView is one saved selector rule as the page shows it: the shared rule
// data plus the relation of its active local actor, when one is resolved.
type ruleView struct {
	grantRuleView
	Relation string
}

// ruleGroup is a set of saved selector rules displayed together.
type ruleGroup struct {
	Key   string
	Label string
	Rules []ruleView
}

// groupRuleViews groups saved selector rules by their identity reference:
// named rules by their saved registry person reference, symbolic selections
// by their owner pin and selector. It never fabricates a local actor id.
func groupRuleViews(rules []ruleView) []ruleGroup {
	var groups []ruleGroup
	index := make(map[string]int)
	for _, r := range rules {
		key, label := ruleGroupKey(r)
		i, ok := index[key]
		if !ok {
			i = len(groups)
			index[key] = i
			groups = append(groups, ruleGroup{Key: key, Label: label})
		}
		if groups[i].Label == "" && label != "" {
			groups[i].Label = label
		}
		groups[i].Rules = append(groups[i].Rules, r)
	}
	return groups
}

// ruleGroupKey is the identity of one saved selector rule in the grouped view.
func ruleGroupKey(r ruleView) (key, label string) {
	switch r.Selector {
	case store.GrantPerson:
		return "person:" + strconv.FormatInt(r.PersonID, 10), r.Label
	case store.GrantSelf:
		return "self:" + strconv.FormatInt(r.OwnerID, 10), r.Label
	case store.GrantAllRepresented:
		return "all_represented:" + strconv.FormatInt(r.OwnerID, 10), r.Label
	default:
		return "other:" + r.Selector + ":" + strconv.FormatInt(r.OwnerID, 10) + ":" +
			strconv.FormatInt(r.PersonID, 10) + ":" + r.Service, r.Label
	}
}

// registryPeople returns the current registry keyed by canonical personal code.
// A failed read leaves the page usable without registry names or references.
func (d *Dashboard) registryPeople() map[string]store.KnownIdentity {
	identities, err := d.store.KnownIdentities()
	if err != nil {
		d.logger.Error("dashboard: cannot read the known identities")
		return nil
	}
	byCode := make(map[string]store.KnownIdentity, len(identities))
	for _, id := range identities {
		byCode[id.IDCode] = id
	}
	return byCode
}

// resolveActorIdentity resolves the display name and internal person reference
// of one locally found actor from the registry. Only a verified person with a
// canonical Estonian code that is already known in the registry gets a person
// reference; unknown, company and unverified actors get zero.
func resolveActorIdentity(service, actorID, kind, name string, people map[string]store.KnownIdentity) (string, int64) {
	if kind != "person" {
		return name, 0
	}
	code := grantCanonicalPersonCode(service, actorID)
	if code == "" {
		return name, 0
	}
	id, found := people[code]
	if !found {
		return name, 0
	}
	if strings.TrimSpace(name) == "" {
		name = id.Name
	}
	return name, id.PersonID
}

// personChoiceLabel names one known registry person on the owner's grant
// form: the prettified name and the personal code. The form value carries only
// the internal registry reference, never the code.
func personChoiceLabel(id store.KnownIdentity) string {
	name := strings.TrimSpace(personName(id.Name))
	if name == "" {
		return id.IDCode
	}
	return name + " (" + id.IDCode + ")"
}

// firstSentence is the first sentence of a tool description, for the one-line
// note beside the tool's name. A description without a full stop is returned
// whole.
func firstSentence(text string) string {
	text = strings.TrimSpace(text)
	for i, r := range text {
		if r != '.' {
			continue
		}
		if i+1 == len(text) || text[i+1] == ' ' || text[i+1] == '\n' || text[i+1] == '\t' {
			return strings.TrimSpace(text[:i+1])
		}
	}
	return text
}

// groupByPerson turns grants into one entry per known person, in the order
// the person first appears. A known person reference groups all of that
// person's grants; an unknown, company or unverified actor stays separate by
// its exact service, principal and actor triple. Each service keeps its own
// relation and permissions.
func groupByPerson(grants []grantView) []personAccess {
	var out []personAccess
	index := make(map[personGroupKey]int)
	for _, g := range grants {
		key := personGroupKeyOf(g)
		i, ok := index[key]
		if !ok {
			i = len(out)
			index[key] = i
			out = append(out, personAccess{Name: g.Actor})
		} else if out[i].Name == "" && g.Actor != "" {
			out[i].Name = g.Actor
		}
		out[i].Services = append(out[i].Services, serviceAccess{
			Name:     g.Service,
			Relation: g.Relation,
			Write:    g.Write,
			Tools:    g.Tools,
		})
	}
	for i := range out {
		setPersonRelation(&out[i])
	}
	return out
}

// personGroupKey is the identity of one person group: a known registry
// reference, or the exact triple for an actor without one.
type personGroupKey struct {
	kind      uint8
	personID  int64
	service   string
	principal string
	actor     string
}

// personGroupKeyOf builds the grouping key of one grant view.
func personGroupKeyOf(g grantView) personGroupKey {
	if g.PersonID > 0 {
		return personGroupKey{kind: 1, personID: g.PersonID}
	}
	actor := g.ActorID
	if actor == "" {
		actor = g.Actor
	}
	return personGroupKey{kind: 2, service: g.Service, principal: g.PrincipalID, actor: actor}
}

// setPersonRelation keeps a single relation at the person level when every
// service agrees and moves the differing relations beside their services
// otherwise.
func setPersonRelation(p *personAccess) {
	if len(p.Services) == 0 {
		return
	}
	first := p.Services[0].Relation
	same := true
	for _, s := range p.Services[1:] {
		if s.Relation != first {
			same = false
			break
		}
	}
	if same {
		p.Relation = first
		p.PerServiceRelation = false
		return
	}
	p.Relation = ""
	p.PerServiceRelation = true
}

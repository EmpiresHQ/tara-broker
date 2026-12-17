package dashboard

import (
	"html/template"
	"strings"
	"unicode"

	"github.com/EmpiresHQ/tara-broker/store"
)

// pageFuncs are the helpers the templates use to show people: portals send
// names in capitals and relations as codes, which read badly on a page.
var pageFuncs = template.FuncMap{
	"person":   personName,
	"relation": relationText,
	"people":   groupByPerson,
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
	Name, Relation string
	Services       []serviceAccess
}

// serviceAccess is one service of a person's grants.
type serviceAccess struct {
	Name  string
	Write bool
	Tools []store.ToolAccess // nil: every tool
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

// groupByPerson turns grants into one entry per person, in the order the
// person first appears. A person is the shown name and relation: the same
// person has a grant in every service they were chosen for.
func groupByPerson(grants []grantView) []personAccess {
	var out []personAccess
	index := make(map[[2]string]int)
	for _, g := range grants {
		key := [2]string{g.Actor, g.Relation}
		i, ok := index[key]
		if !ok {
			i = len(out)
			index[key] = i
			out = append(out, personAccess{Name: g.Actor, Relation: g.Relation})
		}
		out[i].Services = append(out[i].Services, serviceAccess{Name: g.Service, Write: g.Write, Tools: g.Tools})
	}
	return out
}

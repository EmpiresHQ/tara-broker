package dashboard

import (
	"reflect"
	"testing"

	"github.com/EmpiresHQ/tara-broker/store"
)

func TestPersonName(t *testing.T) {
	for in, want := range map[string]string{
		"ALEKSEI REVIN":  "Aleksei Revin",
		"MARI-LIIS TAMM": "Mari-Liis Tamm",
		"Mari Tamm":      "Mari Tamm",
		"actor-jaan":     "actor-jaan",
		"48001010001":    "48001010001",
		"":               "",
	} {
		if got := personName(in); got != want {
			t.Errorf("personName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRelationText(t *testing.T) {
	for in, want := range map[string]string{"SELF": "you", "CHILD1": "child", "CHILD": "child", "PARENT": "parent", "": ""} {
		if got := relationText(in); got != want {
			t.Errorf("relationText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGroupByPerson(t *testing.T) {
	got := groupByPerson([]grantView{
		{Service: "fines", PrincipalID: "p1", Actor: "MARI TAMM", Relation: "SELF", PersonID: 1},
		{Service: "health", PrincipalID: "p1", Actor: "MARI TAMM", Relation: "SELF", PersonID: 1, Write: true},
		{Service: "health", PrincipalID: "p1", Actor: "JAAN TAMM", Relation: "CHILD1", PersonID: 2},
		{Service: "eesti", PrincipalID: "p2", Actor: "JAAN TAMM", Relation: "CHILD1", PersonID: 3},
		{Service: "eesti", PrincipalID: "p1", Actor: "J. TAMM", Relation: "CHILD2", PersonID: 2},
	})
	want := []personAccess{
		{Name: "MARI TAMM", Relation: "SELF", Services: []serviceAccess{
			{Name: "fines", Relation: "SELF"},
			{Name: "health", Relation: "SELF", Write: true},
		}},
		{Name: "JAAN TAMM", Relation: "", PerServiceRelation: true, Services: []serviceAccess{
			{Name: "health", Relation: "CHILD1"},
			{Name: "eesti", Relation: "CHILD2"},
		}},
		{Name: "JAAN TAMM", Relation: "CHILD1", Services: []serviceAccess{
			{Name: "eesti", Relation: "CHILD1"},
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Error("groupByPerson did not group by person reference and exact triple with per-service relations")
	}
}

// TestGroupByPersonUnknownTriple keeps actors without a verified person
// reference separate by their exact service, principal and actor triple.
func TestGroupByPersonUnknownTriple(t *testing.T) {
	got := groupByPerson([]grantView{
		{Service: "health", PrincipalID: "p1", ActorID: "local-7", Actor: "Jaan Tamm", Relation: "CHILD1"},
		{Service: "eesti", PrincipalID: "p1", ActorID: "local-7", Actor: "Jaan Tamm", Relation: "CHILD1"},
		{Service: "health", PrincipalID: "p2", ActorID: "local-7", Actor: "Jaan Tamm", Relation: "CHILD1"},
		{Service: "health", PrincipalID: "p1", ActorID: "local-8", Actor: "Jaan Tamm", Relation: "CHILD1"},
	})
	if len(got) != 4 {
		t.Errorf("groupByPerson returned %d groups for unknown actors, want 4 exact triples", len(got))
		return
	}
	for i, group := range got {
		if len(group.Services) != 1 || group.Relation != "CHILD1" || group.PerServiceRelation {
			t.Errorf("unknown actor group %d did not keep its own service and relation", i)
		}
	}
}

// TestGroupRuleViews groups named rules by their saved registry reference and
// symbolic selections by owner pin and selector.
func TestGroupRuleViews(t *testing.T) {
	rules := []ruleView{
		{grantRuleView: grantRuleView{Value: "health|person|1", Service: "health", Selector: store.GrantPerson, PersonID: 1, OwnerID: 10, Label: "Child A"}, Relation: "CHILD1"},
		{grantRuleView: grantRuleView{Value: "eesti|person|1", Service: "eesti", Selector: store.GrantPerson, PersonID: 1, OwnerID: 10, Label: "Child B"}},
		{grantRuleView: grantRuleView{Value: "fines|person|2", Service: "fines", Selector: store.GrantPerson, PersonID: 2, OwnerID: 10, Label: "Child A"}},
		{grantRuleView: grantRuleView{Value: "health|self", Service: "health", Selector: store.GrantSelf, OwnerID: 10, Label: "The owner (self)"}},
		{grantRuleView: grantRuleView{Value: "eesti|self", Service: "eesti", Selector: store.GrantSelf, OwnerID: 10, Label: "The owner (self)"}},
		{grantRuleView: grantRuleView{Value: "health|all_represented", Service: "health", Selector: store.GrantAllRepresented, OwnerID: 10, Label: "All represented people"}},
		{grantRuleView: grantRuleView{Value: "eesti|self", Service: "eesti", Selector: store.GrantSelf, OwnerID: 11, Label: "The owner (self)"}},
	}
	groups := groupRuleViews(rules)
	if len(groups) != 5 {
		t.Fatalf("groupRuleViews returned %d groups, want 5", len(groups))
	}
	if len(groups[0].Rules) != 2 || len(groups[1].Rules) != 1 || len(groups[2].Rules) != 2 || len(groups[3].Rules) != 1 || len(groups[4].Rules) != 1 {
		t.Error("groupRuleViews did not group named rules by person reference and symbolic rules by owner pin and selector")
	}
	if groups[0].Rules[0].Value != "health|person|1" || groups[0].Rules[1].Value != "eesti|person|1" {
		t.Error("the named rule group does not keep its rules in input order")
	}
	if groups[0].Rules[0].Relation != "CHILD1" || groups[0].Rules[1].Relation != "" {
		t.Error("grouping did not preserve each rule's own relation")
	}
	if groups[2].Rules[0].Selector != store.GrantSelf || groups[2].Rules[1].Selector != store.GrantSelf {
		t.Error("the symbolic self group contains a rule of another selector")
	}
	if groups[0].Key == groups[1].Key || groups[2].Key == groups[3].Key || groups[2].Key == groups[4].Key {
		t.Error("different identity references or selection keys collapsed into one group")
	}
}

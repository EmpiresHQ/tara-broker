package dashboard

import (
	"reflect"
	"testing"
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
		{Service: "fines", Actor: "MARI TAMM", Relation: "SELF"},
		{Service: "health", Actor: "MARI TAMM", Relation: "SELF", Write: true},
		{Service: "health", Actor: "JAAN TAMM", Relation: "CHILD1"},
	})
	want := []personAccess{
		{Name: "MARI TAMM", Relation: "SELF", Services: []serviceAccess{{Name: "fines"}, {Name: "health", Write: true}}},
		{Name: "JAAN TAMM", Relation: "CHILD1", Services: []serviceAccess{{Name: "health"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("groupByPerson = %+v, want %+v", got, want)
	}
}

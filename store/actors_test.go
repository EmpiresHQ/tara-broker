package store

import (
	"errors"
	"testing"
)

const (
	actorTestService   = "health"
	actorTestPrincipal = "60001019906"
)

// actorByID returns the row with id from rows, and fails when it is absent.
func actorByID(t *testing.T, rows []ActorRow, id string) ActorRow {
	t.Helper()
	for _, row := range rows {
		if row.ID == id {
			return row
		}
	}
	t.Fatalf("an expected actor is missing from a list of %d rows", len(rows))
	return ActorRow{}
}

func TestReplaceKeepsKnownSwitchable(t *testing.T) {
	s := openTest(t)
	first := []ActorRow{
		{ID: "60001019906", Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "no", CheckedAt: 100},
		{ID: "51203011234", Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "no", CheckedAt: 100},
	}
	if err := s.ReplaceActors(actorTestService, actorTestPrincipal, first); err != nil {
		t.Fatalf("first ReplaceActors: %v", err)
	}

	// An incoming "unknown" keeps the old verdict and its check time; an
	// incoming "yes" overwrites an old "no".
	second := []ActorRow{
		{ID: "60001019906", Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "unknown", CheckedAt: 200},
		{ID: "51203011234", Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 200},
	}
	if err := s.ReplaceActors(actorTestService, actorTestPrincipal, second); err != nil {
		t.Fatalf("second ReplaceActors: %v", err)
	}

	rows, err := s.ListActors(actorTestService, actorTestPrincipal)
	if err != nil {
		t.Fatalf("ListActors: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("ListActors returned %d rows, want 2", len(rows))
	}

	self := actorByID(t, rows, "60001019906")
	if self.Switchable != "no" {
		t.Errorf("switchable of the old %q row is now %q after an incoming unknown, want %q", "no", self.Switchable, "no")
	}
	if self.CheckedAt != 100 {
		t.Errorf("checked_at of the old %q row is now %d after an incoming unknown, want %d", "no", self.CheckedAt, 100)
	}

	child := actorByID(t, rows, "51203011234")
	if child.Switchable != "yes" {
		t.Errorf("switchable after an incoming yes is %q, want %q", child.Switchable, "yes")
	}
	if child.CheckedAt != 200 {
		t.Errorf("checked_at after an incoming yes is %d, want 200", child.CheckedAt)
	}

	// An incoming "unknown" for an id that was not cached before is stored as
	// unknown, with its own check time.
	third := []ActorRow{
		{ID: "60001019906", Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "unknown", CheckedAt: 300},
		{ID: "51203011234", Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "unknown", CheckedAt: 300},
		{ID: "39001010000", Name: "Anu Maasikas", Kind: "person", Relation: "MOTHER1", Switchable: "unknown", CheckedAt: 300},
	}
	if err := s.ReplaceActors(actorTestService, actorTestPrincipal, third); err != nil {
		t.Fatalf("third ReplaceActors: %v", err)
	}
	rows, err = s.ListActors(actorTestService, actorTestPrincipal)
	if err != nil {
		t.Fatalf("ListActors after third replace: %v", err)
	}
	fresh := actorByID(t, rows, "39001010000")
	if fresh.Switchable != "unknown" {
		t.Errorf("switchable of a new unknown row is %q, want %q", fresh.Switchable, "unknown")
	}
	if fresh.CheckedAt != 300 {
		t.Errorf("checked_at of a new unknown row is %d, want 300", fresh.CheckedAt)
	}
}

func TestReplaceRemovesMissing(t *testing.T) {
	s := openTest(t)
	all := []ActorRow{
		{ID: "60001019906", Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 100},
		{ID: "51203011234", Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 100},
		{ID: "39001010000", Name: "Anu Maasikas", Kind: "person", Relation: "MOTHER1", Switchable: "no", CheckedAt: 100},
	}
	if err := s.ReplaceActors(actorTestService, actorTestPrincipal, all); err != nil {
		t.Fatalf("first ReplaceActors: %v", err)
	}

	kept := []ActorRow{all[1]}
	if err := s.ReplaceActors(actorTestService, actorTestPrincipal, kept); err != nil {
		t.Fatalf("second ReplaceActors: %v", err)
	}

	rows, err := s.ListActors(actorTestService, actorTestPrincipal)
	if err != nil {
		t.Fatalf("ListActors: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("ListActors returned %d rows after a replace with one row, want 1", len(rows))
	}
	if rows[0].ID != all[1].ID {
		t.Error("the remaining actor's ID differs from the row that was kept")
	}
	if n := rowCount(t, s, `SELECT count(*) FROM actors WHERE service = ? AND principal_id = ?`,
		actorTestService, actorTestPrincipal); n != 1 {
		t.Errorf("actors holds %d rows for the principal after a replace with one row, want 1", n)
	}
}

func TestActorsAreScopedByPrincipal(t *testing.T) {
	s := openTest(t)
	const otherPrincipal = "37001010000"
	aRows := []ActorRow{
		{ID: "60001019906", Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 100},
	}
	bRows := []ActorRow{
		{ID: "37001010000", Name: "Peeter Kuusk", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 100},
	}
	if err := s.ReplaceActors(actorTestService, actorTestPrincipal, aRows); err != nil {
		t.Fatalf("ReplaceActors for the first principal: %v", err)
	}
	if err := s.ReplaceActors(actorTestService, otherPrincipal, bRows); err != nil {
		t.Fatalf("ReplaceActors for the second principal: %v", err)
	}

	// Replacing one principal's list leaves the other principal's list alone.
	cRows := []ActorRow{
		{ID: "39001010000", Name: "Anu Maasikas", Kind: "person", Relation: "MOTHER1", Switchable: "unknown", CheckedAt: 200},
	}
	if err := s.ReplaceActors(actorTestService, actorTestPrincipal, cRows); err != nil {
		t.Fatalf("second ReplaceActors for the first principal: %v", err)
	}

	gotA, err := s.ListActors(actorTestService, actorTestPrincipal)
	if err != nil {
		t.Fatalf("ListActors for the first principal: %v", err)
	}
	if len(gotA) != 1 {
		t.Errorf("ListActors for the first principal returned %d rows, want 1", len(gotA))
	} else if gotA[0].ID != cRows[0].ID {
		t.Error("ListActors for the first principal returned an actor with a different ID")
	}

	gotB, err := s.ListActors(actorTestService, otherPrincipal)
	if err != nil {
		t.Fatalf("ListActors for the second principal: %v", err)
	}
	if len(gotB) != 1 {
		t.Errorf("ListActors for the second principal returned %d rows, want 1", len(gotB))
	} else if gotB[0].ID != bRows[0].ID {
		t.Error("ListActors for the second principal returned an actor with a different ID")
	}
}

func TestReplaceRejectsBadRows(t *testing.T) {
	seed := []ActorRow{
		{ID: "60001019906", Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 100},
	}
	cases := []struct {
		name string
		rows []ActorRow
	}{
		{"invalid switchable value", []ActorRow{
			{ID: "60001019906", Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "maybe", CheckedAt: 200},
		}},
		{"duplicate actor id", []ActorRow{
			{ID: "60001019906", Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 200},
			{ID: "60001019906", Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "no", CheckedAt: 200},
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := openTest(t)
			if err := s.ReplaceActors(actorTestService, actorTestPrincipal, seed); err != nil {
				t.Fatalf("seeding ReplaceActors: %v", err)
			}

			if err := s.ReplaceActors(actorTestService, actorTestPrincipal, c.rows); err == nil {
				t.Fatal("ReplaceActors returned nil for rows it must reject")
			}
			if !s.Healthy() {
				t.Error("Healthy() is false after rows the caller has to fix")
			}

			got, err := s.ListActors(actorTestService, actorTestPrincipal)
			if err != nil {
				t.Fatalf("ListActors after a rejected replace: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("ListActors returned %d rows after a rejected replace, want 1", len(got))
			}
			if got[0].Switchable != "yes" {
				t.Errorf("Switchable after a rejected replace is %q, want %q", got[0].Switchable, "yes")
			}
			if got[0].CheckedAt != 100 {
				t.Errorf("CheckedAt after a rejected replace is %d, want 100", got[0].CheckedAt)
			}
		})
	}
}

func TestSetSwitchableValidates(t *testing.T) {
	s := openTest(t)
	rows := []ActorRow{
		{ID: "60001019906", Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "unknown", CheckedAt: 100},
	}
	if err := s.ReplaceActors(actorTestService, actorTestPrincipal, rows); err != nil {
		t.Fatalf("ReplaceActors: %v", err)
	}

	for _, value := range []string{"", "maybe", "YES", "true"} {
		err := s.SetSwitchable(actorTestService, actorTestPrincipal, "60001019906", value, 200)
		if err == nil {
			t.Errorf("SetSwitchable with value %q returned nil, want an error", value)
			continue
		}
		if errors.Is(err, ErrNotFound) {
			t.Errorf("SetSwitchable with value %q returned ErrNotFound, want the invalid-value error", value)
		}
	}

	got, err := s.ListActors(actorTestService, actorTestPrincipal)
	if err != nil {
		t.Fatalf("ListActors after rejected values: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ListActors returned %d rows after rejected values, want 1", len(got))
	}
	if got[0].Switchable != "unknown" || got[0].CheckedAt != 100 {
		t.Errorf("a rejected value changed the row to %q at %d, want %q at 100", got[0].Switchable, got[0].CheckedAt, "unknown")
	}
	if !s.Healthy() {
		t.Error("Healthy() is false after rejected values")
	}

	if err := s.SetSwitchable(actorTestService, actorTestPrincipal, "missing", "yes", 300); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetSwitchable for a missing actor returned %v, want ErrNotFound", err)
	}

	if err := s.SetSwitchable(actorTestService, actorTestPrincipal, "60001019906", "yes", 400); err != nil {
		t.Errorf("SetSwitchable with a valid value: %v", err)
	}
	got, err = s.ListActors(actorTestService, actorTestPrincipal)
	if err != nil {
		t.Fatalf("ListActors after a valid change: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ListActors returned %d rows after a valid change, want 1", len(got))
	}
	if got[0].Switchable != "yes" || got[0].CheckedAt != 400 {
		t.Errorf("after a valid change the row is %q at %d, want %q at 400", got[0].Switchable, got[0].CheckedAt, "yes")
	}
}

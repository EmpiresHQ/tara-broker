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

// TestActorDiscoveryAtomic checks that a replaced actor list merges its valid
// person rows in the cache replacement transaction: the role comes from the
// pinned principal and the exact code (never a relation label), incoming check
// times count before prior switch metadata is restored, and a refused
// replacement writes no partial observation. Failure messages never print codes.
func TestActorDiscoveryAtomic(t *testing.T) {
	s := openTest(t)
	const service = "health"

	seed := []ActorRow{
		{ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 100},
		{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "SELF", Switchable: "unknown", CheckedAt: 120},
		{ID: "12345678", Name: "Example OÜ", Kind: "company", Relation: "OWNER", Switchable: "no", CheckedAt: 130},
		{ID: "LOCAL-42", Name: "Local Person", Kind: "person", Relation: "CHILD1", Switchable: "unknown", CheckedAt: 140},
	}
	if err := s.ReplaceActors(service, identityOwnerCode, seed); err != nil {
		t.Fatalf("first ReplaceActors: %v", err)
	}
	byCode := identitiesByCode(t, s)
	if len(byCode) != 2 {
		t.Fatalf("a discovery recorded %d identities, want the principal and one child", len(byCode))
	}
	owner, ok := byCode[identityOwnerCode]
	if !ok {
		t.Fatal("the discovery recorded no identity for the principal")
	}
	expectSource(t, owner, 0, service, "principal", "Mari Maasikas", 100, 100)
	child, ok := byCode[identityChildCode]
	if !ok {
		t.Fatal("the discovery recorded no identity for the child")
	}
	// The child's relation label says SELF, but its exact code is not the
	// pinned principal's: it stays a represented person.
	expectSource(t, child, 0, service, "represented", "Jaan Maasikas", 120, 120)

	// An incoming "unknown" keeps the prior cached verdict and check time, while
	// the registry observation uses the incoming check time before that restore.
	refused := []ActorRow{
		{ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "no", CheckedAt: 300},
		{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "no", CheckedAt: 300},
	}
	if err := s.ReplaceActors(service, identityOwnerCode, refused); err != nil {
		t.Fatalf("second ReplaceActors: %v", err)
	}
	incoming := []ActorRow{
		{ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "unknown", CheckedAt: 500},
		{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "unknown", CheckedAt: 500},
	}
	if err := s.ReplaceActors(service, identityOwnerCode, incoming); err != nil {
		t.Fatalf("third ReplaceActors: %v", err)
	}
	rows, err := s.ListActors(service, identityOwnerCode)
	if err != nil {
		t.Fatalf("ListActors after the third replace: %v", err)
	}
	cached := actorByID(t, rows, identityChildCode)
	if cached.Switchable != "no" || cached.CheckedAt != 300 {
		t.Errorf("the cache restored %q at %d, want %q at 300", cached.Switchable, cached.CheckedAt, "no")
	}
	byCode = identitiesByCode(t, s)
	owner, ok = byCode[identityOwnerCode]
	if !ok {
		t.Fatal("the principal identity disappeared after a later discovery")
	}
	if owner.LastSeen != 500 {
		t.Errorf("the principal identity last_seen = %d after an incoming check time of 500, want 500", owner.LastSeen)
	}
	child, ok = byCode[identityChildCode]
	if !ok {
		t.Fatal("the child identity disappeared after a later discovery")
	}
	if child.LastSeen != 500 {
		t.Errorf("the child identity last_seen = %d after an incoming check time of 500, want 500", child.LastSeen)
	}

	// A replacement the store must refuse leaves the cache and the registry
	// exactly as they were: no row of the rejected list may be observed.
	bad := []ActorRow{
		{ID: identityRelationCode, Name: "Kolmas Laps", Kind: "person", Relation: "CHILD1", Switchable: "unknown", CheckedAt: 600},
		{ID: identityRelationCode, Name: "Kolmas Laps", Kind: "person", Relation: "CHILD1", Switchable: "no", CheckedAt: 610},
	}
	if err := s.ReplaceActors(service, identityOwnerCode, bad); err == nil {
		t.Fatal("ReplaceActors accepted a list with duplicate actor ids")
	}
	if !s.Healthy() {
		t.Error("Healthy() is false after a rejected actor list")
	}
	afterRows, err := s.ListActors(service, identityOwnerCode)
	if err != nil {
		t.Fatalf("ListActors after a rejected replace: %v", err)
	}
	if len(afterRows) != len(incoming) {
		t.Errorf("a rejected replace left %d cached actors, want %d", len(afterRows), len(incoming))
	}
	after := identitiesByCode(t, s)
	if len(after) != 2 {
		t.Fatalf("a rejected replace left %d identities, want 2", len(after))
	}
	if _, ok := after[identityRelationCode]; ok {
		t.Error("a rejected replace observed a person from the refused list")
	}
	child, ok = after[identityChildCode]
	if !ok {
		t.Fatal("a rejected replace dropped a previously known identity")
	}
	if child.LastSeen != 500 {
		t.Errorf("a rejected replace changed the child last_seen to %d, want 500", child.LastSeen)
	}
}

// TestReplaceActorsResetsRefusalsAtomically checks that an explicit
// rediscovery resets previously refused actors only inside the successful cache
// replacement transaction: a refused replacement leaves every refusal in
// place, while a valid one clears the refusal and keeps other known verdicts.
func TestReplaceActorsResetsRefusalsAtomically(t *testing.T) {
	s := openTest(t)
	service := "health"
	principalID := identityOwnerCode
	initial := []ActorRow{
		{ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: 100},
		{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "no", CheckedAt: 100},
		{ID: identityOtherCode, Name: "Kadi Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: 100},
	}
	if err := s.ReplaceActors(service, principalID, initial); err != nil {
		t.Fatalf("first ReplaceActors: %v", err)
	}

	// A refused replacement leaves the refusal and every other row untouched.
	bad := []ActorRow{
		{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "unknown", CheckedAt: 200},
		{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "unknown", CheckedAt: 200},
	}
	if err := s.ReplaceActorsResettingRefusals(service, principalID, bad); err == nil {
		t.Fatal("ReplaceActorsResettingRefusals accepted a duplicate actor id")
	}
	rows, err := s.ListActors(service, principalID)
	if err != nil {
		t.Fatalf("ListActors after the refused replacement: %v", err)
	}
	if got := actorByID(t, rows, identityChildCode).Switchable; got != "no" {
		t.Errorf("a refused reset changed the refusal to %q, want %q", got, "no")
	}

	// A successful resetting replacement turns the old refusal to unknown with
	// the incoming check time, while a previously accepted actor keeps "yes".
	incoming := []ActorRow{
		{ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "unknown", CheckedAt: 300},
		{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "unknown", CheckedAt: 300},
		{ID: identityOtherCode, Name: "Kadi Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "unknown", CheckedAt: 300},
	}
	if err := s.ReplaceActorsResettingRefusals(service, principalID, incoming); err != nil {
		t.Fatalf("ReplaceActorsResettingRefusals: %v", err)
	}
	rows, err = s.ListActors(service, principalID)
	if err != nil {
		t.Fatalf("ListActors after the resetting replacement: %v", err)
	}
	child := actorByID(t, rows, identityChildCode)
	if child.Switchable != "unknown" || child.CheckedAt != 300 {
		t.Errorf("the reset refusal is %q at %d, want %q at 300", child.Switchable, child.CheckedAt, "unknown")
	}
	other := actorByID(t, rows, identityOtherCode)
	if other.Switchable != "yes" || other.CheckedAt != 100 {
		t.Errorf("the previously accepted actor is %q at %d, want %q at 100", other.Switchable, other.CheckedAt, "yes")
	}
	owner := actorByID(t, rows, identityOwnerCode)
	if owner.Switchable != "yes" || owner.CheckedAt != 100 {
		t.Errorf("the principal is %q at %d, want %q at 100", owner.Switchable, owner.CheckedAt, "yes")
	}
}

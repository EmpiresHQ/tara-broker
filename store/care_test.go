package store

import (
	"strconv"
	"testing"
)

const (
	careGPOne           = "G1"
	careGPTwo           = "G2"
	careGPThree         = "G3"
	carePracticeOne     = "12345678"
	carePracticeTwo     = "87654321"
	carePlatformCodeOne = "PC1"
	carePlatformCodeTwo = "PC2"
	carePlatformHostOne = "one.example"
	carePlatformHostTwo = "two.example"
	careBaseTime        = int64(1700000000)
	careMonth           = int64(30 * 24 * 60 * 60)
)

// careObs builds one care observation with only observation fields filled in.
func careObs(gp, practice, practiceName, platformCode, platformName, platformHost string) CareRecord {
	return CareRecord{
		GPCode:       gp,
		GPName:       "Doctor " + gp,
		GPList:       "List " + gp,
		PracticeReg:  practice,
		PracticeName: practiceName,
		PlatformCode: platformCode,
		PlatformName: platformName,
		PlatformHost: platformHost,
	}
}

// careDefaultObs is the standard GP/practice/platform fixture for one GP code.
func careDefaultObs(gp string) CareRecord {
	return careObs(gp, carePracticeOne, "Clinic One", carePlatformCodeOne, "Platform One", carePlatformHostOne)
}

// seedCareStore opens a fresh store with one verified health principal and
// returns the owner's registry person reference.
func seedCareStore(t *testing.T, at int64) (*Store, int64) {
	t.Helper()
	s := openTest(t)
	if err := s.SetServiceEnabled("health", true, nil); err != nil {
		t.Fatalf("enabling health: %v", err)
	}
	seedPrincipal(t, s, "health", identityOwnerCode, "Mari Maasikas", at, "")
	personID, err := s.LoginPerson("health", identityOwnerCode)
	if err != nil {
		t.Fatalf("LoginPerson for the health principal: %v", err)
	}
	if personID <= 0 {
		t.Fatal("the health principal has no registry person reference")
	}
	return s, personID
}

// seedCareChild caches the owner and one child for health and returns the
// child's registry person reference.
func seedCareChild(t *testing.T, s *Store, at int64) int64 {
	t.Helper()
	rows := []ActorRow{
		{ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF", Switchable: "no", CheckedAt: at},
		{ID: identityChildCode, Name: "Jaan Maasikas", Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: at},
	}
	if err := s.ReplaceActors("health", identityOwnerCode, rows); err != nil {
		t.Fatalf("ReplaceActors for health: %v", err)
	}
	child, err := s.KnownIdentity(identityChildCode)
	if err != nil {
		t.Fatalf("KnownIdentity for the represented child: %v", err)
	}
	if child.PersonID <= 0 {
		t.Fatal("the represented child has no registry person reference")
	}
	return child.PersonID
}

// mustRecordCare records one observation and fails the test on error without
// printing observation values.
func mustRecordCare(t *testing.T, s *Store, actorID string, data CareRecord, at int64) {
	t.Helper()
	if err := s.RecordCare("health", identityOwnerCode, actorID, data, at); err != nil {
		t.Fatalf("RecordCare: %v", err)
	}
}

// carePageAt reads one history page and fails on error.
func carePageAt(t *testing.T, s *Store, personID int64, before int64, limit int) CarePage {
	t.Helper()
	page, err := s.CareHistory(personID, "health", before, limit)
	if err != nil {
		t.Fatalf("CareHistory: %v", err)
	}
	return page
}

// sameInt64Ptr reports whether two optional timestamps hold the same value.
func sameInt64Ptr(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// int64PtrText renders an optional timestamp for a failure message.
func int64PtrText(p *int64) string {
	if p == nil {
		return "nil"
	}
	return strconv.FormatInt(*p, 10)
}

// expectCare compares every field of one care record. Failure messages never
// print a whole struct or an identity code.
func expectCare(t *testing.T, what string, got, want CareRecord) {
	t.Helper()
	if got.AssignmentID != want.AssignmentID {
		t.Errorf("%s: assignment id is %d, want %d", what, got.AssignmentID, want.AssignmentID)
	}
	if got.RouteID != want.RouteID {
		t.Errorf("%s: route id is %d, want %d", what, got.RouteID, want.RouteID)
	}
	if got.PersonID != want.PersonID {
		t.Errorf("%s: person id is %d, want %d", what, got.PersonID, want.PersonID)
	}
	if got.CheckSeq != want.CheckSeq {
		t.Errorf("%s: check seq is %d, want %d", what, got.CheckSeq, want.CheckSeq)
	}
	if got.Source != want.Source {
		t.Errorf("%s: source is %q, want %q", what, got.Source, want.Source)
	}
	if got.GPCode != want.GPCode {
		t.Errorf("%s: GP code is %q, want %q", what, got.GPCode, want.GPCode)
	}
	if got.GPName != want.GPName {
		t.Errorf("%s: GP name is %q, want %q", what, got.GPName, want.GPName)
	}
	if got.GPList != want.GPList {
		t.Errorf("%s: GP list is %q, want %q", what, got.GPList, want.GPList)
	}
	if got.PracticeReg != want.PracticeReg {
		t.Errorf("%s: practice reg is %q, want %q", what, got.PracticeReg, want.PracticeReg)
	}
	if got.PracticeName != want.PracticeName {
		t.Errorf("%s: practice name is %q, want %q", what, got.PracticeName, want.PracticeName)
	}
	if got.PlatformCode != want.PlatformCode {
		t.Errorf("%s: platform code is %q, want %q", what, got.PlatformCode, want.PlatformCode)
	}
	if got.PlatformName != want.PlatformName {
		t.Errorf("%s: platform name is %q, want %q", what, got.PlatformName, want.PlatformName)
	}
	if got.PlatformHost != want.PlatformHost {
		t.Errorf("%s: platform host is %q, want %q", what, got.PlatformHost, want.PlatformHost)
	}
	if got.ValidFrom != want.ValidFrom {
		t.Errorf("%s: valid from is %d, want %d", what, got.ValidFrom, want.ValidFrom)
	}
	if got.LastCheckedAt != want.LastCheckedAt {
		t.Errorf("%s: last checked at is %d, want %d", what, got.LastCheckedAt, want.LastCheckedAt)
	}
	if got.FirstSeen != want.FirstSeen {
		t.Errorf("%s: first seen is %d, want %d", what, got.FirstSeen, want.FirstSeen)
	}
	if got.LastSeen != want.LastSeen {
		t.Errorf("%s: last seen is %d, want %d", what, got.LastSeen, want.LastSeen)
	}
	if !sameInt64Ptr(got.ValidTo, want.ValidTo) {
		t.Errorf("%s: valid to is %s, want %s", what, int64PtrText(got.ValidTo), int64PtrText(want.ValidTo))
	}
	if !sameInt64Ptr(got.ChangedAt, want.ChangedAt) {
		t.Errorf("%s: changed at is %s, want %s", what, int64PtrText(got.ChangedAt), int64PtrText(want.ChangedAt))
	}
	if got.StaleHint != want.StaleHint {
		t.Errorf("%s: stale hint is %v, want %v", what, got.StaleHint, want.StaleHint)
	}
}

// expectCurrent returns the current record of a history page or fails.
func expectCurrent(t *testing.T, what string, page CarePage) CareRecord {
	t.Helper()
	if page.Current == nil {
		t.Fatalf("%s: history has no current assignment", what)
	}
	return *page.Current
}

// TestOpenEndedGP checks that an unchanged observation months later keeps the
// assignment open with NULL valid_to, advances last_checked_at/last_seen and
// preserves valid_from, first_seen and changed_at. An older observation is
// refused without touching the stored rows.
func TestOpenEndedGP(t *testing.T) {
	s, person := seedCareStore(t, careBaseTime)

	mustRecordCare(t, s, identityOwnerCode, careDefaultObs(careGPOne), careBaseTime)
	first := expectCurrent(t, "first observation", carePageAt(t, s, person, 0, 5))
	if first.AssignmentID <= 0 || first.RouteID <= 0 {
		t.Fatalf("first observation has non-positive ids: assignment %d route %d", first.AssignmentID, first.RouteID)
	}
	expectCare(t, "first observation", first, CareRecord{
		AssignmentID:  first.AssignmentID,
		RouteID:       first.RouteID,
		PersonID:      person,
		CheckSeq:      1,
		Source:        "health",
		GPCode:        careGPOne,
		GPName:        "Doctor " + careGPOne,
		GPList:        "List " + careGPOne,
		PracticeReg:   carePracticeOne,
		PracticeName:  "Clinic One",
		PlatformCode:  carePlatformCodeOne,
		PlatformName:  "Platform One",
		PlatformHost:  carePlatformHostOne,
		ValidFrom:     careBaseTime,
		LastCheckedAt: careBaseTime,
		FirstSeen:     careBaseTime,
		LastSeen:      careBaseTime,
	})

	later := careBaseTime + 3*careMonth
	mustRecordCare(t, s, identityOwnerCode, careDefaultObs(careGPOne), later)
	secondPage := carePageAt(t, s, person, 0, 5)
	second := expectCurrent(t, "three months later", secondPage)
	want := first
	want.CheckSeq = 2
	want.LastCheckedAt = later
	want.LastSeen = later
	expectCare(t, "three months later", second, want)
	if len(secondPage.Previous) != 0 {
		t.Errorf("three months later: history has %d previous routes, want 0", len(secondPage.Previous))
	}
	if secondPage.NextBefore != 0 {
		t.Errorf("three months later: next before is %d, want 0", secondPage.NextBefore)
	}

	muchLater := careBaseTime + 13*careMonth
	mustRecordCare(t, s, identityOwnerCode, careDefaultObs(careGPOne), muchLater)
	third := expectCurrent(t, "thirteen months later", carePageAt(t, s, person, 0, 5))
	want.CheckSeq = 3
	want.LastCheckedAt = muchLater
	want.LastSeen = muchLater
	expectCare(t, "thirteen months later", third, want)

	var isNull int64
	if err := queryOne(s, []any{&isNull},
		`SELECT valid_to IS NULL FROM care_assignments WHERE assignment_id = ?`, first.AssignmentID); err != nil {
		t.Fatalf("reading valid_to: %v", err)
	}
	if isNull != 1 {
		t.Error("the open assignment lost its NULL valid_to")
	}

	// Equal-second observations are serialized by the store transaction and
	// still count as a fresh check.
	mustRecordCare(t, s, identityOwnerCode, careDefaultObs(careGPOne), muchLater)
	sameSecond := expectCurrent(t, "equal second", carePageAt(t, s, person, 0, 5))
	want.CheckSeq = 4
	expectCare(t, "equal second", sameSecond, want)

	// An older observation is rejected and changes nothing.
	if err := s.RecordCare("health", identityOwnerCode, identityOwnerCode,
		careDefaultObs(careGPTwo), careBaseTime+careMonth); err == nil {
		t.Fatal("an observation older than the stored assignment was accepted")
	}
	afterRejected := expectCurrent(t, "after rejected older observation", carePageAt(t, s, person, 0, 5))
	expectCare(t, "after rejected older observation", afterRejected, sameSecond)
	if n := rowCount(t, s, `SELECT count(*) FROM care_assignments WHERE person_id = ? AND source = 'health'`, person); n != 1 {
		t.Errorf("after rejected older observation there are %d assignments, want 1", n)
	}
}

// TestCareTransition checks that a different GP closes the old interval at its
// previous last positive observation and opens a new one with changed_at equal
// to the detection time. Repeats preserve changed_at; an equal-second change
// is handled in serialized order.
func TestCareTransition(t *testing.T) {
	s, person := seedCareStore(t, careBaseTime)
	t1 := careBaseTime
	t2 := careBaseTime + 1000
	t3 := careBaseTime + 2000
	t4 := careBaseTime + 3000

	mustRecordCare(t, s, identityOwnerCode, careDefaultObs(careGPOne), t1)
	first := expectCurrent(t, "first period", carePageAt(t, s, person, 0, 5))
	mustRecordCare(t, s, identityOwnerCode, careDefaultObs(careGPOne), t2)
	beforeChange := expectCurrent(t, "before the change", carePageAt(t, s, person, 0, 5))
	if beforeChange.AssignmentID != first.AssignmentID {
		t.Error("an unchanged GP opened a new assignment")
	}
	if beforeChange.LastCheckedAt != t2 || beforeChange.CheckSeq != 2 {
		t.Error("the repeat check did not advance last_checked_at and check_seq")
	}

	mustRecordCare(t, s, identityOwnerCode, careDefaultObs(careGPTwo), t3)
	transitioned := carePageAt(t, s, person, 0, 5)
	current := expectCurrent(t, "after the GP change", transitioned)
	changedAt := t3
	expectCare(t, "after the GP change", current, CareRecord{
		AssignmentID:  current.AssignmentID,
		RouteID:       current.RouteID,
		PersonID:      person,
		CheckSeq:      1,
		Source:        "health",
		GPCode:        careGPTwo,
		GPName:        "Doctor " + careGPTwo,
		GPList:        "List " + careGPTwo,
		PracticeReg:   carePracticeOne,
		PracticeName:  "Clinic One",
		PlatformCode:  carePlatformCodeOne,
		PlatformName:  "Platform One",
		PlatformHost:  carePlatformHostOne,
		ValidFrom:     t3,
		LastCheckedAt: t3,
		FirstSeen:     t3,
		LastSeen:      t3,
		ChangedAt:     &changedAt,
	})
	if current.AssignmentID == first.AssignmentID {
		t.Error("the different GP reused the old assignment row")
	}
	if len(transitioned.Previous) != 1 {
		t.Fatalf("after the GP change there are %d previous routes, want 1", len(transitioned.Previous))
	}
	oldValidTo := t2
	expectCare(t, "closed previous period", transitioned.Previous[0], CareRecord{
		AssignmentID:  first.AssignmentID,
		RouteID:       first.RouteID,
		PersonID:      person,
		CheckSeq:      2,
		Source:        "health",
		GPCode:        careGPOne,
		GPName:        "Doctor " + careGPOne,
		GPList:        "List " + careGPOne,
		PracticeReg:   carePracticeOne,
		PracticeName:  "Clinic One",
		PlatformCode:  carePlatformCodeOne,
		PlatformName:  "Platform One",
		PlatformHost:  carePlatformHostOne,
		ValidFrom:     t1,
		LastCheckedAt: t2,
		FirstSeen:     t1,
		LastSeen:      t2,
		ValidTo:       &oldValidTo,
	})

	// A repeat check of the new GP preserves the detection time.
	mustRecordCare(t, s, identityOwnerCode, careDefaultObs(careGPTwo), t4)
	repeated := expectCurrent(t, "after repeating the new GP", carePageAt(t, s, person, 0, 5))
	if repeated.AssignmentID != current.AssignmentID {
		t.Error("a repeat check of the same GP opened another assignment")
	}
	if !sameInt64Ptr(repeated.ChangedAt, &changedAt) {
		t.Errorf("after a repeat check changed at is %s, want %d", int64PtrText(repeated.ChangedAt), changedAt)
	}
	if repeated.CheckSeq != 2 || repeated.LastCheckedAt != t4 {
		t.Error("the repeat check of the new GP did not advance the check sequence")
	}

	// An equal-second GP change is accepted in serialized order: the new GP
	// closes at the same second and starts at it.
	mustRecordCare(t, s, identityOwnerCode, careDefaultObs(careGPThree), t4)
	equalPage := carePageAt(t, s, person, 10, 5)
	equalCurrent := expectCurrent(t, "equal-second GP change", equalPage)
	equalChanged := t4
	if equalCurrent.GPCode != careGPThree {
		t.Errorf("equal-second GP change: current GP is %q, want %q", equalCurrent.GPCode, careGPThree)
	}
	if equalCurrent.ValidFrom != t4 || equalCurrent.LastCheckedAt != t4 || equalCurrent.CheckSeq != 1 {
		t.Error("equal-second GP change did not open a fresh interval at the check time")
	}
	if !sameInt64Ptr(equalCurrent.ChangedAt, &equalChanged) {
		t.Errorf("equal-second GP change: changed at is %s, want %d", int64PtrText(equalCurrent.ChangedAt), equalChanged)
	}
	if len(equalPage.Previous) != 2 {
		t.Fatalf("equal-second GP change: %d previous routes, want 2", len(equalPage.Previous))
	}
	closedAtEqual := t4
	if equalPage.Previous[0].GPCode != careGPTwo {
		t.Errorf("equal-second GP change: newest previous GP is %q, want %q", equalPage.Previous[0].GPCode, careGPTwo)
	}
	if !sameInt64Ptr(equalPage.Previous[0].ValidTo, &closedAtEqual) {
		t.Errorf("equal-second GP change: superseded valid_to is %s, want %d",
			int64PtrText(equalPage.Previous[0].ValidTo), closedAtEqual)
	}
	if equalPage.Previous[1].GPCode != careGPOne {
		t.Errorf("equal-second GP change: oldest previous GP is %q, want %q", equalPage.Previous[1].GPCode, careGPOne)
	}
}

// TestPracticeMoveSameDoctor checks that a changed practice registration or
// platform appends a route under the same open GP assignment and never changes
// the assignment itself.
func TestPracticeMoveSameDoctor(t *testing.T) {
	s, person := seedCareStore(t, careBaseTime)
	t1 := careBaseTime
	t2 := careBaseTime + 100
	t3 := careBaseTime + 200
	t4 := careBaseTime + 300

	mustRecordCare(t, s, identityOwnerCode, careObs(careGPOne, carePracticeOne, "Clinic One",
		carePlatformCodeOne, "Platform One", carePlatformHostOne), t1)
	first := expectCurrent(t, "first route", carePageAt(t, s, person, 0, 5))

	// Same doctor, different practice registration: route only.
	mustRecordCare(t, s, identityOwnerCode, careObs(careGPOne, carePracticeTwo, "Clinic Two",
		carePlatformCodeOne, "Platform One", carePlatformHostOne), t2)
	moved := carePageAt(t, s, person, 0, 5)
	current := expectCurrent(t, "practice move", moved)
	if current.AssignmentID != first.AssignmentID {
		t.Error("a practice move opened a new GP assignment")
	}
	if current.RouteID == first.RouteID {
		t.Error("a practice move reused the previous route")
	}
	if current.ChangedAt != nil {
		t.Errorf("practice move: changed at is %s, want nil", int64PtrText(current.ChangedAt))
	}
	expectCare(t, "practice move", current, CareRecord{
		AssignmentID:  first.AssignmentID,
		RouteID:       current.RouteID,
		PersonID:      person,
		CheckSeq:      2,
		Source:        "health",
		GPCode:        careGPOne,
		GPName:        "Doctor " + careGPOne,
		GPList:        "List " + careGPOne,
		PracticeReg:   carePracticeTwo,
		PracticeName:  "Clinic Two",
		PlatformCode:  carePlatformCodeOne,
		PlatformName:  "Platform One",
		PlatformHost:  carePlatformHostOne,
		ValidFrom:     t1,
		LastCheckedAt: t2,
		FirstSeen:     t2,
		LastSeen:      t2,
	})
	if len(moved.Previous) != 1 {
		t.Fatalf("practice move: %d previous routes, want 1", len(moved.Previous))
	}
	expectCare(t, "preserved first route", moved.Previous[0], CareRecord{
		AssignmentID:  first.AssignmentID,
		RouteID:       first.RouteID,
		PersonID:      person,
		CheckSeq:      2,
		Source:        "health",
		GPCode:        careGPOne,
		GPName:        "Doctor " + careGPOne,
		GPList:        "List " + careGPOne,
		PracticeReg:   carePracticeOne,
		PracticeName:  "Clinic One",
		PlatformCode:  carePlatformCodeOne,
		PlatformName:  "Platform One",
		PlatformHost:  carePlatformHostOne,
		ValidFrom:     t1,
		LastCheckedAt: t2,
		FirstSeen:     t1,
		LastSeen:      t1,
	})

	// Same doctor and practice, different platform host: another route.
	mustRecordCare(t, s, identityOwnerCode, careObs(careGPOne, carePracticeTwo, "Clinic Two",
		carePlatformCodeTwo, "Platform Two", carePlatformHostTwo), t3)
	platformMoved := carePageAt(t, s, person, 0, 5)
	current = expectCurrent(t, "platform move", platformMoved)
	if current.AssignmentID != first.AssignmentID {
		t.Error("a platform move opened a new GP assignment")
	}
	if current.PracticeReg != carePracticeTwo || current.PlatformCode != carePlatformCodeTwo ||
		current.PlatformHost != carePlatformHostTwo {
		t.Error("platform move did not store the new route")
	}
	if current.FirstSeen != t3 || current.LastSeen != t3 || current.LastCheckedAt != t3 || current.CheckSeq != 3 {
		t.Error("platform move did not record the new route timestamps")
	}
	if len(platformMoved.Previous) != 2 {
		t.Fatalf("platform move: %d previous routes, want 2", len(platformMoved.Previous))
	}
	if platformMoved.Previous[0].RouteID != moved.Current.RouteID {
		t.Error("platform move: newest previous route is not the practice-move route")
	}
	if platformMoved.Previous[0].PlatformHost != carePlatformHostOne || platformMoved.Previous[0].LastSeen != t2 {
		t.Error("platform move: previous route did not keep its own platform and last seen")
	}
	if platformMoved.Previous[1].RouteID != first.RouteID || platformMoved.Previous[1].LastSeen != t1 {
		t.Error("platform move: oldest route was discarded or rewritten")
	}
	if n := rowCount(t, s, `SELECT count(*) FROM care_assignments WHERE person_id = ? AND source = 'health'`, person); n != 1 {
		t.Errorf("route moves created %d assignments, want 1", n)
	}
	if n := rowCount(t, s, `SELECT count(*) FROM care_routes r JOIN care_assignments a ON r.assignment_id = a.assignment_id
		WHERE a.person_id = ? AND a.source = 'health'`, person); n != 3 {
		t.Errorf("route moves stored %d routes, want 3", n)
	}

	// A repeated route updates its spelling and last_seen, never first_seen.
	mustRecordCare(t, s, identityOwnerCode, careObs(careGPOne, carePracticeTwo, "Clinic Renamed",
		carePlatformCodeTwo, "Platform Renamed", carePlatformHostTwo), t4)
	renamed := expectCurrent(t, "renamed route", carePageAt(t, s, person, 0, 5))
	if renamed.RouteID != current.RouteID {
		t.Error("a repeated route inserted a new route row")
	}
	if renamed.PracticeName != "Clinic Renamed" || renamed.PlatformName != "Platform Renamed" {
		t.Error("a repeated route did not update its spelling")
	}
	if renamed.FirstSeen != t3 || renamed.LastSeen != t4 || renamed.LastCheckedAt != t4 || renamed.CheckSeq != 4 {
		t.Error("a repeated route did not preserve first_seen or advance last_seen")
	}
}

// TestCareABAReturn checks that returning to an earlier GP keeps three
// distinct assignment periods and that previous routes page by exclusive route
// cursor.
func TestCareABAReturn(t *testing.T) {
	s, person := seedCareStore(t, careBaseTime)
	t1 := careBaseTime
	t2 := careBaseTime + 1000
	t3 := careBaseTime + 2000

	mustRecordCare(t, s, identityOwnerCode, careDefaultObs(careGPOne), t1)
	first := expectCurrent(t, "first A", carePageAt(t, s, person, 0, 5))
	mustRecordCare(t, s, identityOwnerCode, careDefaultObs(careGPTwo), t2)
	second := expectCurrent(t, "B", carePageAt(t, s, person, 0, 5))
	mustRecordCare(t, s, identityOwnerCode, careDefaultObs(careGPOne), t3)
	all := carePageAt(t, s, person, 0, 10)
	current := expectCurrent(t, "returning A", all)
	if current.AssignmentID == first.AssignmentID || current.AssignmentID == second.AssignmentID ||
		first.AssignmentID == second.AssignmentID {
		t.Error("the three GP periods did not get three distinct assignments")
	}
	if n := rowCount(t, s, `SELECT count(*) FROM care_assignments WHERE person_id = ? AND source = 'health'`, person); n != 3 {
		t.Errorf("after A-B-A there are %d assignments, want 3", n)
	}
	if current.GPCode != careGPOne || current.ValidFrom != t3 || current.LastCheckedAt != t3 {
		t.Error("the returning A period does not start at its detection time")
	}
	changedA := t3
	if !sameInt64Ptr(current.ChangedAt, &changedA) {
		t.Errorf("returning A: changed at is %s, want %d", int64PtrText(current.ChangedAt), changedA)
	}
	if len(all.Previous) != 2 {
		t.Fatalf("after A-B-A there are %d previous routes, want 2", len(all.Previous))
	}
	if all.Previous[0].GPCode != careGPTwo || all.Previous[1].GPCode != careGPOne {
		t.Error("previous routes are not in descending route order")
	}
	bValidTo := t2
	if !sameInt64Ptr(all.Previous[0].ValidTo, &bValidTo) {
		t.Errorf("B valid_to is %s, want %d", int64PtrText(all.Previous[0].ValidTo), bValidTo)
	}
	aValidTo := t1
	if !sameInt64Ptr(all.Previous[1].ValidTo, &aValidTo) {
		t.Errorf("first A valid_to is %s, want %d", int64PtrText(all.Previous[1].ValidTo), aValidTo)
	}
	if all.Previous[1].AssignmentID != first.AssignmentID || all.Previous[1].ValidFrom != t1 {
		t.Error("the first A period was overwritten instead of preserved")
	}
	if all.NextBefore != 0 {
		t.Errorf("full history page has next before %d, want 0", all.NextBefore)
	}

	// Page one route at a time.
	page := carePageAt(t, s, person, 0, 1)
	if page.Current == nil || page.Current.GPCode != careGPOne {
		t.Fatal("a paged history page dropped the current assignment")
	}
	if len(page.Previous) != 1 || page.Previous[0].GPCode != careGPTwo {
		t.Fatalf("first page has %d previous routes, want 1 with GP B", len(page.Previous))
	}
	if page.NextBefore != page.Previous[0].RouteID || page.NextBefore <= 0 {
		t.Errorf("first page next before is %d, want the previous route id %d", page.NextBefore, page.Previous[0].RouteID)
	}
	older := carePageAt(t, s, person, page.NextBefore, 1)
	if len(older.Previous) != 1 || older.Previous[0].GPCode != careGPOne ||
		older.Previous[0].AssignmentID != first.AssignmentID {
		t.Fatalf("second page has %d previous routes, want the first A period", len(older.Previous))
	}
	if older.NextBefore != 0 {
		t.Errorf("second page next before is %d, want 0", older.NextBefore)
	}

	// Invalid paging arguments are rejected explicitly.
	for _, tc := range []struct {
		name     string
		personID int64
		source   string
		before   int64
		limit    int
	}{
		{"zero person", 0, "health", 0, 5},
		{"negative person", -1, "health", 0, 5},
		{"empty source", person, "", 0, 5},
		{"negative cursor", person, "health", -1, 5},
		{"zero limit", person, "health", 0, 0},
		{"over limit", person, "health", 0, 21},
	} {
		if _, err := s.CareHistory(tc.personID, tc.source, tc.before, tc.limit); err == nil {
			t.Errorf("CareHistory accepted %s", tc.name)
		}
	}
}

// TestCareWriteRollback checks that a failed route insert rolls back the
// assignment and route together in both a fresh observation and a GP change,
// and that invalid arguments leave the stored rows untouched.
func TestCareWriteRollback(t *testing.T) {
	t.Run("first observation", func(t *testing.T) {
		s, person := seedCareStore(t, careBaseTime)
		if err := execRaw(s, `CREATE TEMP TRIGGER care_route_fail BEFORE INSERT ON care_routes
			BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
			t.Fatalf("installing the failing route trigger: %v", err)
		}
		if err := s.RecordCare("health", identityOwnerCode, identityOwnerCode,
			careDefaultObs(careGPOne), careBaseTime); err == nil {
			t.Fatal("RecordCare returned nil while the route insert failed")
		}
		if n := rowCount(t, s, `SELECT count(*) FROM care_assignments WHERE person_id = ? AND source = 'health'`, person); n != 0 {
			t.Errorf("a failed route insert left %d assignment rows, want 0", n)
		}
		if n := rowCount(t, s, `SELECT count(*) FROM care_routes`); n != 0 {
			t.Errorf("a failed route insert left %d route rows, want 0", n)
		}
		if page := carePageAt(t, s, person, 0, 5); page.Current != nil || len(page.Previous) != 0 {
			t.Error("a failed route insert left readable care history")
		}
	})

	t.Run("GP change", func(t *testing.T) {
		s, person := seedCareStore(t, careBaseTime)
		t1 := careBaseTime
		t2 := careBaseTime + 500
		mustRecordCare(t, s, identityOwnerCode, careDefaultObs(careGPOne), t1)
		first := expectCurrent(t, "before failed change", carePageAt(t, s, person, 0, 5))
		if err := execRaw(s, `CREATE TEMP TRIGGER care_route_fail BEFORE INSERT ON care_routes
			BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
			t.Fatalf("installing the failing route trigger: %v", err)
		}
		if err := s.RecordCare("health", identityOwnerCode, identityOwnerCode,
			careDefaultObs(careGPTwo), t2); err == nil {
			t.Fatal("RecordCare returned nil while the change's route insert failed")
		}
		page := carePageAt(t, s, person, 0, 5)
		after := expectCurrent(t, "after failed change", page)
		expectCare(t, "after failed change", after, first)
		if n := rowCount(t, s, `SELECT count(*) FROM care_assignments WHERE person_id = ? AND source = 'health'`, person); n != 1 {
			t.Errorf("a failed GP change left %d assignment rows, want 1", n)
		}
		if n := rowCount(t, s, `SELECT count(*) FROM care_routes`); n != 1 {
			t.Errorf("a failed GP change left %d route rows, want 1", n)
		}
		var isNull int64
		if err := queryOne(s, []any{&isNull},
			`SELECT valid_to IS NULL FROM care_assignments WHERE assignment_id = ?`, first.AssignmentID); err != nil {
			t.Fatalf("reading valid_to after the failed change: %v", err)
		}
		if isNull != 1 {
			t.Error("a failed GP change closed the existing assignment")
		}
	})

	t.Run("invalid arguments", func(t *testing.T) {
		s, person := seedCareStore(t, careBaseTime)
		t1 := careBaseTime
		mustRecordCare(t, s, identityOwnerCode, careDefaultObs(careGPOne), t1)
		before := expectCurrent(t, "before invalid observations", carePageAt(t, s, person, 0, 5))

		bad := []struct {
			name      string
			service   string
			principal string
			actor     string
			data      CareRecord
			at        int64
		}{
			{"empty service", "", identityOwnerCode, identityOwnerCode, careDefaultObs(careGPTwo), t1 + 10},
			{"empty principal", "health", "", identityOwnerCode, careDefaultObs(careGPTwo), t1 + 10},
			{"empty actor", "health", identityOwnerCode, "", careDefaultObs(careGPTwo), t1 + 10},
			{"missing GP code", "health", identityOwnerCode, identityOwnerCode, careObs("", carePracticeOne, "C", "", "", ""), t1 + 10},
			{"blank GP code", "health", identityOwnerCode, identityOwnerCode, careObs("   ", carePracticeOne, "C", "", "", ""), t1 + 10},
			{"short practice", "health", identityOwnerCode, identityOwnerCode, careObs(careGPTwo, "1234567", "C", "", "", ""), t1 + 10},
			{"non-digit practice", "health", identityOwnerCode, identityOwnerCode, careObs(careGPTwo, "1234567a", "C", "", "", ""), t1 + 10},
			{"negative time", "health", identityOwnerCode, identityOwnerCode, careDefaultObs(careGPTwo), -1},
		}
		for _, tc := range bad {
			if err := s.RecordCare(tc.service, tc.principal, tc.actor, tc.data, tc.at); err == nil {
				t.Errorf("RecordCare accepted %s", tc.name)
			}
		}
		page := carePageAt(t, s, person, 0, 5)
		after := expectCurrent(t, "after invalid observations", page)
		expectCare(t, "after invalid observations", after, before)
		if len(page.Previous) != 0 {
			t.Errorf("invalid observations left %d previous routes, want 0", len(page.Previous))
		}
		if n := rowCount(t, s, `SELECT count(*) FROM care_assignments WHERE person_id = ? AND source = 'health'`, person); n != 1 {
			t.Errorf("invalid observations left %d assignments, want 1", n)
		}
	})
}

// TestCarePerPatient checks that a parent and a child have separate care
// assignments and that an actor outside the principal's current scope is
// refused without touching either history.
func TestCarePerPatient(t *testing.T) {
	s, ownerPerson := seedCareStore(t, careBaseTime)
	childPerson := seedCareChild(t, s, careBaseTime)
	if childPerson == ownerPerson {
		t.Fatal("the child resolved to the parent's registry person")
	}
	t1 := careBaseTime
	t2 := careBaseTime + 100
	t3 := careBaseTime + 200

	mustRecordCare(t, s, identityOwnerCode, careDefaultObs(careGPOne), t1)
	mustRecordCare(t, s, identityChildCode, careDefaultObs(careGPTwo), t2)

	ownerPage := carePageAt(t, s, ownerPerson, 0, 5)
	ownerCurrent := expectCurrent(t, "owner", ownerPage)
	if ownerCurrent.PersonID != ownerPerson || ownerCurrent.GPCode != careGPOne || ownerCurrent.LastCheckedAt != t1 {
		t.Error("the owner's care assignment does not belong to the owner")
	}
	if len(ownerPage.Previous) != 0 {
		t.Errorf("the owner has %d previous routes, want 0", len(ownerPage.Previous))
	}
	childPage := carePageAt(t, s, childPerson, 0, 5)
	childCurrent := expectCurrent(t, "child", childPage)
	if childCurrent.PersonID != childPerson || childCurrent.GPCode != careGPTwo || childCurrent.LastCheckedAt != t2 {
		t.Error("the child's care assignment does not belong to the child")
	}
	if childCurrent.AssignmentID == ownerCurrent.AssignmentID {
		t.Error("parent and child share one care assignment")
	}
	if len(childPage.Previous) != 0 {
		t.Errorf("the child has %d previous routes, want 0", len(childPage.Previous))
	}
	if page := carePageAt(t, s, ownerPerson, 0, 5); page.Current == nil || page.Current.GPCode != careGPOne {
		t.Error("the child's observation changed the owner's assignment")
	}

	// A later child transition leaves the owner untouched.
	mustRecordCare(t, s, identityChildCode, careDefaultObs(careGPOne), t3)
	ownerAfter := expectCurrent(t, "owner after child change", carePageAt(t, s, ownerPerson, 0, 5))
	expectCare(t, "owner after child change", ownerAfter, ownerCurrent)
	childAfter := expectCurrent(t, "child after change", carePageAt(t, s, childPerson, 0, 5))
	if childAfter.GPCode != careGPOne || childAfter.ValidFrom != t3 || childAfter.LastCheckedAt != t3 {
		t.Error("the child's transition was not stored under the child")
	}

	// Actors outside the current principal's roster, opaque local keys and a
	// mismatched principal are refused while the service scope is confirmed.
	refused := []struct {
		name      string
		principal string
		actor     string
	}{
		{"unlisted person", identityOwnerCode, identityOtherCode},
		{"opaque local actor", identityOwnerCode, "PATIENT-77"},
		{"unlisted principal", identityOtherCode, identityOtherCode},
		{"child as another principal", identityChildCode, identityChildCode},
	}
	for _, tc := range refused {
		if err := s.RecordCare("health", tc.principal, tc.actor, careDefaultObs(careGPThree), t3+100); err == nil {
			t.Errorf("RecordCare accepted %s", tc.name)
		}
	}
	ownerAfterRefusals := expectCurrent(t, "owner after scope refusals", carePageAt(t, s, ownerPerson, 0, 5))
	expectCare(t, "owner after scope refusals", ownerAfterRefusals, ownerCurrent)
	childAfterScopeRefusals := expectCurrent(t, "child after scope refusals", carePageAt(t, s, childPerson, 0, 5))
	expectCare(t, "child after scope refusals", childAfterScopeRefusals, childAfter)

	// A switch refusal blocks the represented actor without touching history.
	if err := s.SetSwitchable("health", identityOwnerCode, identityChildCode, "no", t3+10); err != nil {
		t.Fatalf("refusing the child switch: %v", err)
	}
	if err := s.RecordCare("health", identityOwnerCode, identityChildCode,
		careDefaultObs(careGPThree), t3+20); err == nil {
		t.Error("RecordCare accepted a represented actor whose switchable is no")
	}
	childAfterSwitchRefusal := expectCurrent(t, "child after switch refusal", carePageAt(t, s, childPerson, 0, 5))
	expectCare(t, "child after switch refusal", childAfterSwitchRefusal, childAfter)
	ownerAfterSwitchRefusal := expectCurrent(t, "owner after switch refusal", carePageAt(t, s, ownerPerson, 0, 5))
	expectCare(t, "owner after switch refusal", ownerAfterSwitchRefusal, ownerCurrent)

	// Unknown switchability is still permitted for a represented actor.
	if err := s.SetSwitchable("health", identityOwnerCode, identityChildCode, "unknown", t3+30); err != nil {
		t.Fatalf("marking the child switch unknown: %v", err)
	}
	mustRecordCare(t, s, identityChildCode, careDefaultObs(careGPThree), t3+40)
	childUnknown := expectCurrent(t, "child with unknown switchability", carePageAt(t, s, childPerson, 0, 5))
	if childUnknown.GPCode != careGPThree || childUnknown.LastCheckedAt != t3+40 {
		t.Error("a represented actor with unknown switchability was not recorded")
	}

	// A new login resets roster readiness: the cached child row is not enough
	// until a fresh principal-scoped discovery marks the roster ready again.
	if err := s.SaveLogin(Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}, Session{
		Service:     "health",
		UserAgent:   "test-agent",
		Cookies:     testCookies(),
		ExpiresAt:   t3 + 4000,
		RefreshedAt: t3 + 100,
		CreatedAt:   t3 + 100,
		LoginPerson: true,
	}); err != nil {
		t.Fatalf("seeding a new health login: %v", err)
	}
	if err := s.RecordCare("health", identityOwnerCode, identityChildCode,
		careDefaultObs(careGPTwo), t3+110); err == nil {
		t.Error("RecordCare accepted a cached represented actor before rediscovery after a new login")
	}
	childAfterNewLogin := expectCurrent(t, "child after new login", carePageAt(t, s, childPerson, 0, 5))
	expectCare(t, "child after new login", childAfterNewLogin, childUnknown)
	ownerAfterNewLogin := expectCurrent(t, "owner after new login", carePageAt(t, s, ownerPerson, 0, 5))
	expectCare(t, "owner after new login", ownerAfterNewLogin, ownerCurrent)

	// A successful rediscovery marks the roster ready again.
	seedCareChild(t, s, t3+120)
	mustRecordCare(t, s, identityChildCode, careDefaultObs(careGPTwo), t3+130)
	childRediscovered := expectCurrent(t, "child after rediscovery", carePageAt(t, s, childPerson, 0, 5))
	if childRediscovered.GPCode != careGPTwo || childRediscovered.LastCheckedAt != t3+130 {
		t.Error("rediscovery did not restore the represented actor's ability to record care")
	}
	ownerBeforeDisable := expectCurrent(t, "owner before disable", carePageAt(t, s, ownerPerson, 0, 5))
	if ownerBeforeDisable.GPCode != careGPOne || ownerBeforeDisable.LastCheckedAt != t1 {
		t.Error("the child's observations changed the owner's assignment")
	}

	// Disabling the service clears the confirmed scope: both the principal and
	// the represented actor are refused.
	if err := s.DisableService("health", nil); err != nil {
		t.Fatalf("disabling health: %v", err)
	}
	for _, tc := range []struct {
		name  string
		actor string
	}{
		{"self while disabled", identityOwnerCode},
		{"child while disabled", identityChildCode},
	} {
		if err := s.RecordCare("health", identityOwnerCode, tc.actor,
			careDefaultObs(careGPThree), t3+200); err == nil {
			t.Errorf("RecordCare accepted %s", tc.name)
		}
	}
	ownerAfterDisable := expectCurrent(t, "owner after disable", carePageAt(t, s, ownerPerson, 0, 5))
	expectCare(t, "owner after disable", ownerAfterDisable, ownerBeforeDisable)
	childAfterDisable := expectCurrent(t, "child after disable", carePageAt(t, s, childPerson, 0, 5))
	expectCare(t, "child after disable", childAfterDisable, childRediscovered)

	// Re-enabling alone does not restore the scope without a fresh confirmation.
	if err := s.SetServiceEnabled("health", true, nil); err != nil {
		t.Fatalf("re-enabling health: %v", err)
	}
	for _, tc := range []struct {
		name  string
		actor string
	}{
		{"self after re-enable without confirmation", identityOwnerCode},
		{"child after re-enable without confirmation", identityChildCode},
	} {
		if err := s.RecordCare("health", identityOwnerCode, tc.actor,
			careDefaultObs(careGPThree), t3+210); err == nil {
			t.Errorf("RecordCare accepted %s", tc.name)
		}
	}
	ownerAfterReenable := expectCurrent(t, "owner after re-enable", carePageAt(t, s, ownerPerson, 0, 5))
	expectCare(t, "owner after re-enable", ownerAfterReenable, ownerBeforeDisable)
	childAfterReenable := expectCurrent(t, "child after re-enable", carePageAt(t, s, childPerson, 0, 5))
	expectCare(t, "child after re-enable", childAfterReenable, childRediscovered)

	// Another source has no history for either person.
	for _, person := range []int64{ownerPerson, childPerson} {
		empty, err := s.CareHistory(person, "other", 0, 5)
		if err != nil {
			t.Fatalf("CareHistory for another source: %v", err)
		}
		if empty.Current != nil || len(empty.Previous) != 0 || empty.NextBefore != 0 {
			t.Error("care history leaked rows across sources")
		}
	}
}

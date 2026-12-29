package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// auditFull is one audit row with every column, as the tests read it.
type auditFull struct {
	ID             int64
	At             int64
	Kind           string
	Agent          string
	Service        string
	Tool           string
	RequestedActor string
	VerifiedActor  string
	Outcome        string
	FinishedAt     int64
	Action         string
}

// auditByID reads the whole audit row with this id and fails when there is
// none.
func auditByID(t *testing.T, s *Store, id int64) auditFull {
	t.Helper()
	var r auditFull
	var finished sql.NullInt64
	err := queryOne(s,
		[]any{&r.ID, &r.At, &r.Kind, &r.Agent, &r.Service, &r.Tool,
			&r.RequestedActor, &r.VerifiedActor, &r.Outcome, &finished, &r.Action},
		`SELECT id, at, kind, agent, service, tool, requested_actor, verified_actor, outcome, finished_at, action
		 FROM audit WHERE id = ?`, id)
	if err != nil {
		t.Fatalf("reading audit row: %v", err)
	}
	if finished.Valid {
		r.FinishedAt = finished.Int64
	}
	return r
}

// auditDiff names the fields where got differs from want. It never prints a
// value: the actor columns hold personal codes.
func auditDiff(got, want auditFull) []string {
	var diff []string
	add := func(name string, differs bool) {
		if differs {
			diff = append(diff, name)
		}
	}
	add("ID", got.ID != want.ID)
	add("At", got.At != want.At)
	add("Kind", got.Kind != want.Kind)
	add("Agent", got.Agent != want.Agent)
	add("Service", got.Service != want.Service)
	add("Tool", got.Tool != want.Tool)
	add("RequestedActor", got.RequestedActor != want.RequestedActor)
	add("VerifiedActor", got.VerifiedActor != want.VerifiedActor)
	add("Outcome", got.Outcome != want.Outcome)
	add("FinishedAt", got.FinishedAt != want.FinishedAt)
	add("Action", got.Action != want.Action)
	return diff
}

// wantAudit reports the audit row's fields that differ from want.
func wantAudit(t *testing.T, got, want auditFull) {
	t.Helper()
	if diff := auditDiff(got, want); len(diff) > 0 {
		t.Errorf("the audit row differs in %s", strings.Join(diff, ", "))
	}
}

// beginFinished inserts one finished row and returns its id.
func beginFinished(t *testing.T, s *Store, r AuditRow) int64 {
	t.Helper()
	id, err := s.AuditBegin(r)
	if err != nil {
		t.Fatalf("AuditBegin: %v", err)
	}
	if id <= 0 {
		t.Fatalf("AuditBegin returned %d, want a positive row id", id)
	}
	if err := s.AuditFinish(id, "ok", "", r.At+1); err != nil {
		t.Fatalf("AuditFinish: %v", err)
	}
	return id
}

// auditRows reports how many rows the audit table holds.
func auditRows(t *testing.T, s *Store) int64 {
	t.Helper()
	return rowCount(t, s, `SELECT count(*) FROM audit`)
}

// auditPersonRef is the opaque reference new audit rows store for one internal
// registry person.
func auditPersonRef(id int64) string {
	return "person:" + strconv.FormatInt(id, 10)
}

// seedAuditPerson records one verified synthetic person in the registry and
// returns its internal reference. Failure messages never print a personal code.
func seedAuditPerson(t *testing.T, s *Store, service, code, name string, at int64) int64 {
	t.Helper()
	err := s.write(func(tx *sql.Tx) error {
		_, err := mergePerson(tx, service, rolePrincipal, code, name, at)
		return err
	})
	if err != nil {
		t.Fatalf("seeding a synthetic person: %v", err)
	}
	var id int64
	if err := queryOne(s, []any{&id},
		`SELECT person_id FROM known_identities WHERE personal_code = ?`, code); err != nil {
		t.Fatalf("reading a seeded synthetic person: %v", err)
	}
	return id
}

// auditPersistedMarker reports whether any string column of any audit row
// other than excludeID carries marker. It never prints the marker.
func auditPersistedMarker(t *testing.T, s *Store, marker string, excludeID int64) bool {
	t.Helper()
	var n int64
	err := queryOne(s, []any{&n},
		`SELECT count(*) FROM audit WHERE id <> ? AND (
			instr(kind, ?) > 0 OR instr(agent, ?) > 0 OR instr(service, ?) > 0 OR
			instr(tool, ?) > 0 OR instr(requested_actor, ?) > 0 OR
			instr(verified_actor, ?) > 0 OR instr(outcome, ?) > 0 OR instr(action, ?) > 0)`,
		excludeID, marker, marker, marker, marker, marker, marker, marker, marker)
	if err != nil {
		t.Fatalf("scanning the audit columns: %v", err)
	}
	return n != 0
}

func TestAuditBeginFinish(t *testing.T) {
	s := openTest(t)
	personID := seedAuditPerson(t, s, "health", identityOwnerCode, "Mari Maasikas", 1)
	ref := auditPersonRef(personID)
	in := AuditRow{
		At:             1000,
		Kind:           "admin", // forced to "call"
		Agent:          "cli",
		Service:        "health",
		Tool:           "prescriptions",
		RequestedActor: identityOwnerCode,
		Outcome:        "ok", // forced to "pending"
		FinishedAt:     999,  // forced to NULL
	}
	id, err := s.AuditBegin(in)
	if err != nil {
		t.Fatalf("AuditBegin: %v", err)
	}
	if id <= 0 {
		t.Fatalf("AuditBegin returned %d, want a positive row id", id)
	}

	wantAudit(t, auditByID(t, s, id), auditFull{
		ID:             id,
		At:             1000,
		Kind:           "call",
		Agent:          "cli",
		Service:        "health",
		Tool:           "prescriptions",
		RequestedActor: ref,
		VerifiedActor:  "",
		Outcome:        "pending",
		FinishedAt:     0,
	})
	// A finish time of 0 would read as a finish at the epoch; the column has to
	// be NULL while the row is open.
	if n := rowCount(t, s, `SELECT count(*) FROM audit WHERE id = ? AND finished_at IS NULL`, id); n != 1 {
		t.Error("AuditBegin did not store finished_at as NULL")
	}

	if err := s.AuditFinish(id, "ok", identityOwnerCode, 1200); err != nil {
		t.Fatalf("AuditFinish: %v", err)
	}
	wantAudit(t, auditByID(t, s, id), auditFull{
		ID:             id,
		At:             1000,
		Kind:           "call",
		Agent:          "cli",
		Service:        "health",
		Tool:           "prescriptions",
		RequestedActor: ref,
		VerifiedActor:  ref,
		Outcome:        "ok",
		FinishedAt:     1200,
	})
	if !s.Healthy() {
		t.Error("Healthy() is false after a successful begin and finish")
	}
}

func TestAuditFinishTwice(t *testing.T) {
	s := openTest(t)
	id, err := s.AuditBegin(AuditRow{At: 1000, Agent: "cli", Service: "health", Tool: "prescriptions"})
	if err != nil {
		t.Fatalf("AuditBegin: %v", err)
	}
	if id <= 0 {
		t.Fatalf("AuditBegin returned %d, want a positive row id", id)
	}
	if err := s.AuditFinish(id, "ok", "", 1100); err != nil {
		t.Fatalf("first AuditFinish: %v", err)
	}

	if err := s.AuditFinish(id, "denied", "", 1200); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second AuditFinish returned %v, want ErrNotFound", err)
	}
	// The row keeps the outcome of its first finish.
	got := auditByID(t, s, id)
	if got.Outcome != "ok" {
		t.Error("Outcome changed on a second AuditFinish")
	}
	if got.FinishedAt != 1100 {
		t.Error("FinishedAt changed on a second AuditFinish")
	}
	if !s.Healthy() {
		t.Error("Healthy() is false after finishing a row twice: that is the caller's fault")
	}
}

func TestAuditFinishRejectsOpenOutcome(t *testing.T) {
	s := openTest(t)
	closed, err := s.AuditBegin(AuditRow{At: 1000, Agent: "cli", Service: "health", Tool: "closed"})
	if err != nil {
		t.Fatalf("AuditBegin: %v", err)
	}
	opened, err := s.AuditBegin(AuditRow{At: 1000, Agent: "cli", Service: "health", Tool: "open"})
	if err != nil {
		t.Fatalf("AuditBegin: %v", err)
	}
	if closed <= 0 || opened <= 0 {
		t.Fatalf("AuditBegin returned a row id that is not positive")
	}
	if err := s.AuditFinish(closed, "ok", "", 1100); err != nil {
		t.Fatalf("AuditFinish: %v", err)
	}

	// An outcome that is empty or still "pending" does not finish anything, so
	// it must not reach the row: with "pending" a second finish would overwrite
	// an outcome that is already there.
	for _, outcome := range []string{"", "pending"} {
		if err := s.AuditFinish(closed, outcome, "", 1200); err == nil {
			t.Fatalf("AuditFinish accepted the outcome %q for a finished row", outcome)
		}
		if err := s.AuditFinish(opened, outcome, "", 1200); err == nil {
			t.Fatalf("AuditFinish accepted the outcome %q for an open row", outcome)
		}
		if !s.Healthy() {
			t.Fatalf("Healthy() is false after AuditFinish rejected the outcome %q: that is the caller's fault", outcome)
		}
	}

	wantAudit(t, auditByID(t, s, closed), auditFull{
		ID: closed, At: 1000, Kind: "call", Agent: "cli", Service: "health", Tool: "closed",
		Outcome: "ok", FinishedAt: 1100,
	})
	wantAudit(t, auditByID(t, s, opened), auditFull{
		ID: opened, At: 1000, Kind: "call", Agent: "cli", Service: "health", Tool: "open",
		Outcome: "pending", FinishedAt: 0,
	})
}

func TestAuditInterruptPending(t *testing.T) {
	s := openTest(t)
	first, err := s.AuditBegin(AuditRow{At: 100, Agent: "cli", Service: "health", Tool: "first"})
	if err != nil {
		t.Fatalf("AuditBegin: %v", err)
	}
	second, err := s.AuditBegin(AuditRow{At: 200, Agent: "cli", Service: "health", Tool: "second"})
	if err != nil {
		t.Fatalf("AuditBegin: %v", err)
	}
	done, err := s.AuditBegin(AuditRow{At: 150, Agent: "cli", Service: "health", Tool: "done"})
	if err != nil {
		t.Fatalf("AuditBegin: %v", err)
	}
	if first <= 0 || second <= 0 || done <= 0 {
		t.Fatalf("AuditBegin returned a row id that is not positive")
	}
	if err := s.AuditFinish(done, "ok", "", 160); err != nil {
		t.Fatalf("AuditFinish: %v", err)
	}

	n, err := s.AuditInterruptPending(2000)
	if err != nil {
		t.Fatalf("AuditInterruptPending: %v", err)
	}
	if n != 2 {
		t.Fatalf("AuditInterruptPending changed %d rows, want 2", n)
	}
	for _, id := range []int64{first, second} {
		if got := auditByID(t, s, id); got.Outcome != "interrupted" {
			t.Errorf("a pending row was left as %q, want \"interrupted\"", got.Outcome)
		}
		if got := auditByID(t, s, id); got.FinishedAt != 2000 {
			t.Errorf("an interrupted row has FinishedAt %d, want 2000", got.FinishedAt)
		}
	}
	// The finished row is untouched.
	if got := auditByID(t, s, done); got.Outcome != "ok" {
		t.Errorf("a finished row became %q, want it left as \"ok\"", got.Outcome)
	}
	got := auditByID(t, s, done)
	if got.FinishedAt != 160 {
		t.Errorf("a finished row has FinishedAt %d, want 160", got.FinishedAt)
	}

	// Nothing is pending any more.
	again, err := s.AuditInterruptPending(3000)
	if err != nil {
		t.Fatalf("second AuditInterruptPending: %v", err)
	}
	if again != 0 {
		t.Errorf("second AuditInterruptPending changed %d rows, want 0", again)
	}
}

func TestAuditListPaging(t *testing.T) {
	s := openTest(t)
	var ids []int64
	for i := 1; i <= 5; i++ {
		id, err := s.AuditBegin(AuditRow{At: int64(i), Agent: "cli", Service: "health"})
		if err != nil {
			t.Fatalf("AuditBegin: %v", err)
		}
		if id <= 0 {
			t.Fatalf("AuditBegin returned %d, want a positive row id", id)
		}
		if err := s.AuditFinish(id, "ok", "", int64(i)); err != nil {
			t.Fatalf("AuditFinish: %v", err)
		}
		ids = append(ids, id)
	}

	checkPage := func(name string, rows []AuditRow, want ...int64) {
		t.Helper()
		if len(rows) != len(want) {
			t.Fatalf("%s has %d rows, want %d", name, len(rows), len(want))
		}
		for i := range want {
			if rows[i].ID != want[i] {
				t.Fatalf("%s row %d is not the row that was expected", name, i)
			}
		}
	}

	first, err := s.AuditList(0, 2)
	if err != nil {
		t.Fatalf("first AuditList: %v", err)
	}
	checkPage("the first page", first, ids[4], ids[3])

	second, err := s.AuditList(first[1].ID, 2)
	if err != nil {
		t.Fatalf("second AuditList: %v", err)
	}
	checkPage("the second page", second, ids[2], ids[1])

	third, err := s.AuditList(second[1].ID, 2)
	if err != nil {
		t.Fatalf("third AuditList: %v", err)
	}
	checkPage("the third page", third, ids[0])

	last, err := s.AuditList(third[0].ID, 2)
	if err != nil {
		t.Fatalf("AuditList past the oldest row: %v", err)
	}
	checkPage("the page after the oldest row", last)

	// A negative beforeID is not a synonym for 0: the rows it names are the
	// ones with a smaller id, and no id is negative.
	before, err := s.AuditList(-1, 10)
	if err != nil {
		t.Fatalf("AuditList with a negative beforeID: %v", err)
	}
	checkPage("the page with a negative beforeID", before)

	// Seed more rows than the cap, so that the upper bound is really tested.
	if err := execRaw(s, `WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM n WHERE x < 200)
		INSERT INTO audit(at, kind, agent, outcome, finished_at) SELECT 0, 'call', 'cli', 'ok', 0 FROM n`); err != nil {
		t.Fatalf("seeding rows for the paging cap: %v", err)
	}
	if total := auditRows(t, s); total != 205 {
		t.Fatalf("the audit table holds %d rows, want 205 before paging", total)
	}

	// The limit is capped to 1..200.
	all, err := s.AuditList(0, 1000)
	if err != nil {
		t.Fatalf("AuditList with a large limit: %v", err)
	}
	if len(all) != 200 {
		t.Fatalf("AuditList(0, 1000) over 205 rows returned %d rows, want the cap of 200", len(all))
	}
	none, err := s.AuditList(0, 0)
	if err != nil {
		t.Fatalf("AuditList with limit 0: %v", err)
	}
	if len(none) != 1 {
		t.Fatalf("AuditList with limit 0 returned %d rows, want 1", len(none))
	}
	negative, err := s.AuditList(0, -3)
	if err != nil {
		t.Fatalf("AuditList with a negative limit: %v", err)
	}
	if len(negative) != 1 {
		t.Fatalf("AuditList with a negative limit returned %d rows, want 1", len(negative))
	}
}

func TestAuditTrimByAge(t *testing.T) {
	s := openTest(t)
	for _, at := range []int64{100, 200, 300} {
		beginFinished(t, s, AuditRow{At: at, Agent: "cli", Service: "health"})
	}

	n, err := s.AuditTrim(250, 1000)
	if err != nil {
		t.Fatalf("AuditTrim: %v", err)
	}
	if n != 2 {
		t.Fatalf("AuditTrim deleted %d rows, want 2", n)
	}
	if left := auditRows(t, s); left != 1 {
		t.Fatalf("the audit table holds %d rows after the trim, want 1", left)
	}
	if got := lastAudit(t, s); got.At != 300 {
		t.Errorf("the surviving row is at %d, want the newest one at 300", got.At)
	}
}

func TestAuditTrimByCount(t *testing.T) {
	s := openTest(t)
	var ids []int64
	for i := 0; i < 10; i++ {
		ids = append(ids, beginFinished(t, s, AuditRow{At: 1000, Agent: "cli", Service: "health"}))
	}

	// Nothing is old enough, so only the row count decides.
	n, err := s.AuditTrim(0, 4)
	if err != nil {
		t.Fatalf("AuditTrim: %v", err)
	}
	if n != 6 {
		t.Fatalf("AuditTrim deleted %d rows, want 6", n)
	}
	if left := auditRows(t, s); left != 4 {
		t.Fatalf("the audit table holds %d rows after the trim, want 4", left)
	}
	kept, err := s.AuditList(0, 10)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	if len(kept) != 4 {
		t.Fatalf("AuditList returned %d rows, want the 4 that were kept", len(kept))
	}
	for i := range kept {
		if kept[i].ID != ids[len(ids)-1-i] {
			t.Fatalf("the row kept at position %d is not one of the newest four", i)
		}
	}
}

func TestAuditTrimBatch(t *testing.T) {
	s := openTest(t)
	if err := execRaw(s, `WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM n WHERE x < 600)
		INSERT INTO audit(at, kind, agent, outcome) SELECT 100, 'call', 'cli', 'ok' FROM n`); err != nil {
		t.Fatalf("inserting 600 old audit rows: %v", err)
	}

	// Everything is old enough to go, but one call deletes at most 500 rows.
	n, err := s.AuditTrim(1000, 1_000_000)
	if err != nil {
		t.Fatalf("AuditTrim: %v", err)
	}
	if n != 500 {
		t.Fatalf("one AuditTrim deleted %d rows, want exactly 500", n)
	}
	if left := auditRows(t, s); left != 100 {
		t.Fatalf("the audit table holds %d rows after the trim, want 100", left)
	}
}

func TestAuditTrimCountKeepsNewestRows(t *testing.T) {
	s := openTest(t)
	if err := execRaw(s, `WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM n WHERE x < 600)
		INSERT INTO audit(at, kind, agent, outcome) SELECT 500, 'call', 'cli', 'ok' FROM n`); err != nil {
		t.Fatalf("inserting 600 audit rows: %v", err)
	}

	// 590 rows are beyond maxRows; one call deletes the oldest 500 of them, so
	// the newest 100 rows survive.
	n, err := s.AuditTrim(0, 10)
	if err != nil {
		t.Fatalf("AuditTrim: %v", err)
	}
	if n != 500 {
		t.Fatalf("AuditTrim deleted %d rows, want exactly 500", n)
	}
	if left := auditRows(t, s); left != 100 {
		t.Fatalf("the audit table holds %d rows after the trim, want 100", left)
	}
	if kept := rowCount(t, s, `SELECT count(*) FROM audit WHERE id BETWEEN 501 AND 600`); kept != 100 {
		t.Fatalf("%d of the newest 100 rows survived, want all 100", kept)
	}
	if old := rowCount(t, s, `SELECT count(*) FROM audit WHERE id < 501`); old != 0 {
		t.Fatalf("%d rows older than the batch survived, want 0: the trim deleted the newest excess rows", old)
	}
}

func TestTrimKeepsPending(t *testing.T) {
	s := openTest(t)
	for i := 0; i < 5; i++ {
		beginFinished(t, s, AuditRow{At: 500, Agent: "cli", Service: "health"})
	}
	// The pending row is old enough for the age rule, so both deletion rules
	// would take it without their exclusion.
	pending, err := s.AuditBegin(AuditRow{At: 50, Agent: "cli", Service: "health", Tool: "running"})
	if err != nil {
		t.Fatalf("AuditBegin: %v", err)
	}
	if pending <= 0 {
		t.Fatalf("AuditBegin returned %d, want a positive row id", pending)
	}

	// No finished row is old enough, so the count rule deletes the three
	// oldest; the pending row is beyond maxRows by id and must still stay.
	n, err := s.AuditTrim(100, 2)
	if err != nil {
		t.Fatalf("AuditTrim: %v", err)
	}
	if n != 3 {
		t.Fatalf("AuditTrim deleted %d rows, want 3", n)
	}
	if left := auditRows(t, s); left != 3 {
		t.Fatalf("the audit table holds %d rows after the trim, want the 2 kept rows and the pending one", left)
	}
	if got := auditByID(t, s, pending); got.Outcome != "pending" {
		t.Error("the pending row was changed by AuditTrim")
	}
}

func TestAuditEventAcceptsCallKind(t *testing.T) {
	s := openTest(t)
	personID := seedAuditPerson(t, s, "health", identityOwnerCode, "Mari Maasikas", 1)
	ref := auditPersonRef(personID)
	in := AuditRow{
		At:             500,
		Kind:           "call",
		Agent:          "cli",
		Service:        "health",
		Tool:           "prescriptions",
		RequestedActor: identityOwnerCode,
		VerifiedActor:  identityOwnerCode,
		Outcome:        "ok",
	}
	if err := s.AuditEvent(in); err != nil {
		t.Fatalf("AuditEvent: %v", err)
	}
	got := lastAudit(t, s)
	if got.ID <= 0 {
		t.Fatalf("AuditEvent did not insert a row")
	}
	wantAudit(t, auditByID(t, s, got.ID), auditFull{
		ID:             got.ID,
		At:             500,
		Kind:           "call",
		Agent:          "cli",
		Service:        "health",
		Tool:           "prescriptions",
		RequestedActor: ref,
		VerifiedActor:  ref,
		Outcome:        "ok",
		FinishedAt:     500,
	})
	if !s.Healthy() {
		t.Error("Healthy() is false after a successful AuditEvent")
	}
}

func TestAuditEventRejectsPending(t *testing.T) {
	s := openTest(t)
	for _, outcome := range []string{"", "pending"} {
		r := AuditRow{At: 500, Kind: "call", Agent: "cli", Service: "health", Outcome: outcome}
		if err := s.AuditEvent(r); err == nil {
			t.Fatalf("AuditEvent accepted the outcome %q", outcome)
		}
		if !s.Healthy() {
			t.Fatalf("Healthy() is false after AuditEvent rejected the outcome %q: that is the caller's fault", outcome)
		}
	}
	if left := auditRows(t, s); left != 0 {
		t.Fatalf("a rejected AuditEvent inserted %d rows, want 0", left)
	}
}

func TestAuditEventRejectsBadKind(t *testing.T) {
	s := openTest(t)
	for _, kind := range []string{"", "admin2", "CALL"} {
		r := AuditRow{At: 500, Kind: kind, Agent: "cli", Service: "health", Outcome: "ok"}
		if err := s.AuditEvent(r); err == nil {
			t.Fatalf("AuditEvent accepted the kind %q", kind)
		}
		if !s.Healthy() {
			t.Fatalf("Healthy() is false after AuditEvent rejected the kind %q: that is the caller's fault", kind)
		}
	}
	if left := auditRows(t, s); left != 0 {
		t.Fatalf("a rejected AuditEvent inserted %d rows, want 0", left)
	}
}

func TestAuditTrimRejectsNegativeMaxRows(t *testing.T) {
	s := openTest(t)
	beginFinished(t, s, AuditRow{At: 100, Agent: "cli", Service: "health"})

	n, err := s.AuditTrim(0, -1)
	if err == nil {
		t.Fatal("AuditTrim accepted a negative maxRows")
	}
	if n != 0 {
		t.Fatalf("AuditTrim reported %d deleted rows for a rejected call, want 0", n)
	}
	if !s.Healthy() {
		t.Error("Healthy() is false after a rejected argument: that is the caller's fault")
	}
	if left := auditRows(t, s); left != 1 {
		t.Fatalf("the rejected AuditTrim deleted rows: %d left, want 1", left)
	}
}

func TestAuditPersonRefs(t *testing.T) {
	s := openTest(t)
	firstID := seedAuditPerson(t, s, "health", identityOwnerCode, "Mari Maasikas", 1)
	secondID := seedAuditPerson(t, s, "health", identityChildCode, "Jaan Maasikas", 1)
	if firstID == secondID {
		t.Fatal("two distinct synthetic people share one internal reference")
	}
	firstRef := auditPersonRef(firstID)
	secondRef := auditPersonRef(secondID)

	// The requested round trip has two distinct references, and an open row's
	// verified field stays empty.
	id, err := s.AuditBegin(AuditRow{
		At: 100, Agent: "laptop", Service: "health", Tool: "prescriptions",
		RequestedActor: identityOwnerCode,
	})
	if err != nil {
		t.Fatalf("AuditBegin: %v", err)
	}
	got := auditByID(t, s, id)
	if got.RequestedActor != firstRef {
		t.Error("requested_actor is not the first person's opaque reference")
	}
	if got.VerifiedActor != "" {
		t.Error("verified_actor is not the empty implicit field kept empty")
	}
	if err := s.AuditFinish(id, "ok", identityChildCode, 101); err != nil {
		t.Fatalf("AuditFinish: %v", err)
	}
	got = auditByID(t, s, id)
	if got.RequestedActor != firstRef {
		t.Error("requested_actor changed after AuditFinish, want the first person's opaque reference")
	}
	if got.VerifiedActor != secondRef {
		t.Error("verified_actor is not the second person's opaque reference")
	}
	if firstRef == secondRef {
		t.Fatal("two distinct people share one opaque reference")
	}

	// A second row for the same person uses the same stable reference.
	again, err := s.AuditBegin(AuditRow{
		At: 200, Agent: "laptop", Service: "health", Tool: "referrals",
		RequestedActor: identityOwnerCode,
	})
	if err != nil {
		t.Fatalf("second AuditBegin: %v", err)
	}
	if err := s.AuditFinish(again, "ok", identityChildCode, 201); err != nil {
		t.Fatalf("second AuditFinish: %v", err)
	}
	got = auditByID(t, s, again)
	if got.RequestedActor != firstRef || got.VerifiedActor != secondRef {
		t.Error("the same two people did not keep the same opaque references")
	}

	// An implicit self call with both fields empty keeps both columns empty.
	if err := s.AuditEvent(AuditRow{
		At: 300, Kind: "call", Agent: "laptop", Service: "health", Tool: "profile", Outcome: "ok",
	}); err != nil {
		t.Fatalf("AuditEvent with empty actors: %v", err)
	}
	var empty auditFull
	if err := queryOne(s, []any{&empty.ID, &empty.At, &empty.Kind, &empty.Agent,
		&empty.Service, &empty.Tool, &empty.RequestedActor, &empty.VerifiedActor,
		&empty.Outcome, &empty.FinishedAt, &empty.Action},
		`SELECT id, at, kind, agent, service, tool, requested_actor, verified_actor,
		        outcome, finished_at, action FROM audit WHERE tool = 'profile'`); err != nil {
		t.Fatalf("reading the implicit-self row: %v", err)
	}
	if empty.RequestedActor != "" || empty.VerifiedActor != "" {
		t.Error("implicit-self actor columns are not both empty")
	}

	// A denied row carries the requested reference and an empty verified one.
	if err := s.AuditEvent(AuditRow{
		At: 400, Kind: "denied", Agent: "laptop", Service: "health", Tool: "prescriptions",
		RequestedActor: identityChildCode, Outcome: "denied",
	}); err != nil {
		t.Fatalf("AuditEvent denied: %v", err)
	}
	var denied auditFull
	if err := queryOne(s, []any{&denied.RequestedActor, &denied.VerifiedActor},
		`SELECT requested_actor, verified_actor FROM audit WHERE tool = 'prescriptions' AND kind = 'denied'`); err != nil {
		t.Fatalf("reading the denied row: %v", err)
	}
	if denied.RequestedActor != secondRef || denied.VerifiedActor != "" {
		t.Error("denied actor columns are not the second reference and empty")
	}
}

func TestDeniedUnknownNoIdentity(t *testing.T) {
	s := openTest(t)

	// An unproven requested code is not copied into the audit and creates no
	// registry row.
	if err := s.AuditEvent(AuditRow{
		At: 100, Kind: "denied", Agent: "laptop", Service: "health", Tool: "prescriptions",
		RequestedActor: identityUnknownCode, Outcome: "denied",
	}); err != nil {
		t.Fatalf("AuditEvent denied: %v", err)
	}
	rows, err := s.AuditList(0, 10)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("the audit holds %d rows, want 1", len(rows))
	}
	if rows[0].RequestedActor != "unresolved" {
		t.Error("requested_actor is not the unresolved reference")
	}
	if rows[0].VerifiedActor != "" {
		t.Error("verified_actor is not empty")
	}
	if auditPersistedMarker(t, s, identityUnknownCode, 0) {
		t.Error("an unrecognized raw actor input was persisted in the audit")
	}
	ids, err := s.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities: %v", err)
	}
	if len(ids) != 0 {
		t.Fatalf("a denial created %d registry rows, want 0", len(ids))
	}

	// A client-supplied reference is untrusted: it is not accepted as a
	// reference and is stored as unresolved, not as the text it sent.
	forged := "person:1"
	if err := s.AuditEvent(AuditRow{
		At: 200, Kind: "denied", Agent: "laptop", Service: "health", Tool: "documents",
		RequestedActor: forged, Outcome: "denied",
	}); err != nil {
		t.Fatalf("AuditEvent with a forged reference: %v", err)
	}
	rows, err = s.AuditList(0, 1)
	if err != nil {
		t.Fatalf("AuditList after forged reference: %v", err)
	}
	if rows[0].RequestedActor != "unresolved" {
		t.Error("forged requested_actor is not the unresolved reference")
	}
	if auditPersistedMarker(t, s, forged, 0) {
		t.Error("a client-supplied reference string was persisted in the audit")
	}

	// AuditBegin and AuditFinish share the rule, and still create no identity.
	id, err := s.AuditBegin(AuditRow{
		At: 300, Agent: "laptop", Service: "health", Tool: "referrals",
		RequestedActor: identityUnknownCode,
	})
	if err != nil {
		t.Fatalf("AuditBegin: %v", err)
	}
	if got := auditByID(t, s, id); got.RequestedActor != "unresolved" {
		t.Error("AuditBegin requested_actor is not the unresolved reference")
	}
	if err := s.AuditFinish(id, "ok", identityUnknownCode, 301); err != nil {
		t.Fatalf("AuditFinish: %v", err)
	}
	if got := auditByID(t, s, id); got.VerifiedActor != "unresolved" {
		t.Error("AuditFinish verified_actor is not the unresolved reference")
	}
	if auditPersistedMarker(t, s, identityUnknownCode, 0) {
		t.Error("an unknown raw actor was persisted by begin or finish")
	}
	ids, err = s.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities after begin and finish: %v", err)
	}
	if len(ids) != 0 {
		t.Fatalf("unknown actor writes created %d registry rows, want 0", len(ids))
	}
}

func TestAuditAllWriters(t *testing.T) {
	s := openTest(t)
	firstID := seedAuditPerson(t, s, "health", identityOwnerCode, "Mari Maasikas", 1)
	secondID := seedAuditPerson(t, s, "health", identityChildCode, "Jaan Maasikas", 1)
	firstRef := auditPersonRef(firstID)
	secondRef := auditPersonRef(secondID)

	// One historical row written directly in SQL with plaintext actors. It must
	// stay readable and unmodified by every new writer.
	if err := execRaw(s, `INSERT INTO audit(at, kind, agent, service, tool, requested_actor, verified_actor, outcome, finished_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		1, "call", "laptop", "health", "historic", identityOwnerCode, identityOwnerCode, "ok", 1); err != nil {
		t.Fatalf("seeding a historical audit row: %v", err)
	}
	var historicID int64
	if err := queryOne(s, []any{&historicID}, `SELECT id FROM audit WHERE tool = 'historic'`); err != nil {
		t.Fatalf("reading the historical row id: %v", err)
	}

	// AuditBegin resolves both actor columns.
	id, err := s.AuditBegin(AuditRow{
		At: 10, Agent: "laptop", Service: "health", Tool: "begin",
		RequestedActor: identityOwnerCode, VerifiedActor: identityChildCode,
	})
	if err != nil {
		t.Fatalf("AuditBegin: %v", err)
	}
	got := auditByID(t, s, id)
	if got.RequestedActor != firstRef || got.VerifiedActor != secondRef {
		t.Error("AuditBegin actor columns are not the two opaque references")
	}

	// AuditFinish resolves the verification it writes.
	if err := s.AuditFinish(id, "ok", identityOwnerCode, 11); err != nil {
		t.Fatalf("AuditFinish: %v", err)
	}
	got = auditByID(t, s, id)
	if got.RequestedActor != firstRef || got.VerifiedActor != firstRef {
		t.Error("AuditFinish actor columns are not the first opaque reference in both")
	}

	// AuditEvent resolves call, denied and service-scoped admin rows.
	if err := s.AuditEvent(AuditRow{
		At: 20, Kind: "denied", Agent: "laptop", Service: "health", Tool: "event-denied",
		RequestedActor: identityChildCode, Outcome: "denied",
	}); err != nil {
		t.Fatalf("AuditEvent denied: %v", err)
	}
	rows, err := s.AuditList(0, 1)
	if err != nil {
		t.Fatalf("AuditList after denied event: %v", err)
	}
	if rows[0].RequestedActor != secondRef || rows[0].VerifiedActor != "" {
		t.Error("AuditEvent denied actor columns are not the second reference and empty")
	}
	if err := s.AuditEvent(AuditRow{
		At: 30, Kind: "admin", Agent: "admin", Service: "health", Tool: "event-admin",
		RequestedActor: identityOwnerCode, VerifiedActor: identityChildCode, Outcome: "ok",
	}); err != nil {
		t.Fatalf("AuditEvent admin: %v", err)
	}
	rows, err = s.AuditList(0, 1)
	if err != nil {
		t.Fatalf("AuditList after admin event: %v", err)
	}
	if rows[0].RequestedActor != firstRef || rows[0].VerifiedActor != secondRef {
		t.Error("AuditEvent admin actor columns are not the two opaque references")
	}

	// The transactional insertAudit path resolves service-scoped identities.
	if err := s.SetServiceEnabled("health", true, &AuditRow{
		At: 40, Kind: "admin", Agent: "admin", Service: "health", Tool: "enable",
		RequestedActor: identityChildCode, VerifiedActor: identityOwnerCode, Outcome: "ok",
	}); err != nil {
		t.Fatalf("SetServiceEnabled with audit row: %v", err)
	}
	rows, err = s.AuditList(0, 1)
	if err != nil {
		t.Fatalf("AuditList after insertAudit: %v", err)
	}
	if rows[0].RequestedActor != secondRef || rows[0].VerifiedActor != firstRef {
		t.Error("insertAudit actor columns are not the two opaque references")
	}

	// Token-management labels are not identities: they stay exactly as written.
	const tokenLabel = "laptop-token-label"
	if _, err := s.CreateToken(tokenLabel, testTokenHash(90), testGrants(), 50, &AuditRow{
		At: 50, Kind: "admin", Agent: "admin", Tool: "token-create",
		RequestedActor: tokenLabel, Outcome: "ok",
	}); err != nil {
		t.Fatalf("CreateToken with label audit row: %v", err)
	}
	rows, err = s.AuditList(0, 1)
	if err != nil {
		t.Fatalf("AuditList after CreateToken: %v", err)
	}
	if rows[0].RequestedActor != tokenLabel {
		t.Errorf("token label column = %q, want the label preserved as written", rows[0].RequestedActor)
	}
	if rows[0].Service != "" || rows[0].VerifiedActor != "" {
		t.Errorf("token audit row = service %q verified %q, want both empty",
			rows[0].Service, rows[0].VerifiedActor)
	}

	// No new row carries a raw personal code in any string column.
	for _, marker := range []string{identityOwnerCode, identityChildCode} {
		if auditPersistedMarker(t, s, marker, historicID) {
			t.Error("a new audit row carries a raw personal code in a persisted column")
		}
	}

	// The historical row still holds exactly what was seeded.
	var req, ver string
	if err := queryOne(s, []any{&req, &ver},
		`SELECT requested_actor, verified_actor FROM audit WHERE id = ?`, historicID); err != nil {
		t.Fatalf("reading the historical row back: %v", err)
	}
	if req != identityOwnerCode || ver != identityOwnerCode {
		t.Error("a historical audit row was rewritten by a new writer")
	}
}

func TestAuditAdminActorBoundary(t *testing.T) {
	s := openTest(t)
	firstID := seedAuditPerson(t, s, "health", identityOwnerCode, "Mari Maasikas", 1)
	secondID := seedAuditPerson(t, s, "health", identityChildCode, "Jaan Maasikas", 1)
	firstRef := auditPersonRef(firstID)
	secondRef := auditPersonRef(secondID)

	// A service-less admin event that is not token management translates both
	// actor columns.
	if err := s.AuditEvent(AuditRow{
		At: 100, Kind: "admin", Agent: "admin", Tool: "login-details-save",
		RequestedActor: identityOwnerCode, VerifiedActor: identityChildCode, Outcome: "ok",
	}); err != nil {
		t.Fatalf("AuditEvent admin without service: %v", err)
	}
	rows, err := s.AuditList(0, 1)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	if rows[0].RequestedActor != firstRef || rows[0].VerifiedActor != secondRef {
		t.Error("a service-less non-token admin event did not translate both actor columns")
	}

	// Only RequestedActor is exempt for the three token-management tools; the
	// verified column still translates.
	for i, tool := range []string{"token-create", "token-revoke", "edit-token"} {
		if err := s.AuditEvent(AuditRow{
			At: 110 + int64(i), Kind: "admin", Agent: "admin", Tool: tool,
			RequestedActor: "laptop-label", VerifiedActor: identityOwnerCode, Outcome: "ok",
		}); err != nil {
			t.Fatalf("AuditEvent %s: %v", tool, err)
		}
		rows, err = s.AuditList(0, 1)
		if err != nil {
			t.Fatalf("AuditList after %s: %v", tool, err)
		}
		if rows[0].RequestedActor != "laptop-label" {
			t.Errorf("%s did not preserve its requested actor label", tool)
		}
		if rows[0].VerifiedActor != firstRef {
			t.Errorf("%s did not translate its verified actor", tool)
		}
	}

	// Another admin tool with no service does not inherit the token exemption.
	if err := s.AuditEvent(AuditRow{
		At: 150, Kind: "admin", Agent: "admin", Tool: "token-list",
		RequestedActor: identityOwnerCode, VerifiedActor: identityChildCode, Outcome: "ok",
	}); err != nil {
		t.Fatalf("AuditEvent another admin tool: %v", err)
	}
	rows, err = s.AuditList(0, 1)
	if err != nil {
		t.Fatalf("AuditList after another admin tool: %v", err)
	}
	if rows[0].RequestedActor != firstRef || rows[0].VerifiedActor != secondRef {
		t.Error("a non-exempt admin tool did not translate both actor columns")
	}

	// The transactional insertAudit path shares the rule.
	if err := s.write(func(tx *sql.Tx) error {
		return insertAudit(tx, &AuditRow{
			At: 200, Kind: "admin", Agent: "admin", Tool: "login-details-save",
			RequestedActor: identityOwnerCode, VerifiedActor: identityChildCode, Outcome: "ok",
		})
	}); err != nil {
		t.Fatalf("insertAudit non-token admin: %v", err)
	}
	rows, err = s.AuditList(0, 1)
	if err != nil {
		t.Fatalf("AuditList after insertAudit: %v", err)
	}
	if rows[0].RequestedActor != firstRef || rows[0].VerifiedActor != secondRef {
		t.Error("insertAudit did not translate a service-less non-token admin event")
	}
	if err := s.write(func(tx *sql.Tx) error {
		return insertAudit(tx, &AuditRow{
			At: 210, Kind: "admin", Agent: "admin", Tool: "token-revoke",
			RequestedActor: "laptop-label", VerifiedActor: identityChildCode, Outcome: "ok",
		})
	}); err != nil {
		t.Fatalf("insertAudit token admin: %v", err)
	}
	rows, err = s.AuditList(0, 1)
	if err != nil {
		t.Fatalf("AuditList after token insertAudit: %v", err)
	}
	if rows[0].RequestedActor != "laptop-label" || rows[0].VerifiedActor != secondRef {
		t.Error("insertAudit did not exempt only the token label and translate the verified actor")
	}
	for _, marker := range []string{identityOwnerCode, identityChildCode} {
		if auditPersistedMarker(t, s, marker, 0) {
			t.Error("an admin writer persisted a raw personal code in the audit")
		}
	}
}

func TestAuditReferenceCutoff(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	s, err := Open(stateDir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	cutoff, recorded, err := s.AuditReferenceCutoff()
	if err != nil {
		t.Fatalf("AuditReferenceCutoff before any write: %v", err)
	}
	if recorded || cutoff != 0 {
		t.Fatalf("cutoff before any write = %d, recorded %v; want 0, false", cutoff, recorded)
	}

	// Two historical rows inserted directly in SQL, the way pre-reference rows
	// exist before the first new write.
	if err := execRaw(s, `INSERT INTO audit(at, kind, agent, service, tool, requested_actor, verified_actor, outcome, finished_at)
		VALUES(1, 'call', 'laptop', 'health', 'first', 'person:1', 'person:1', 'ok', 1),
		      (2, 'call', 'laptop', 'health', 'second', 'person:2', '', 'ok', 2)`); err != nil {
		t.Fatalf("seeding historical rows: %v", err)
	}
	if _, recorded, err = s.AuditReferenceCutoff(); err != nil || recorded {
		t.Fatalf("cutoff was recorded before the first reference write: recorded=%v err=%v", recorded, err)
	}

	// The first reference write records the highest historical id before the
	// new row is inserted.
	first := seedAuditPerson(t, s, "health", identityOwnerCode, "Mari Maasikas", 1)
	firstRef := auditPersonRef(first)
	if err := s.AuditEvent(AuditRow{
		At: 100, Kind: "call", Agent: "laptop", Service: "health", Tool: "new",
		RequestedActor: identityOwnerCode, Outcome: "ok",
	}); err != nil {
		t.Fatalf("first reference write: %v", err)
	}
	cutoff, recorded, err = s.AuditReferenceCutoff()
	if err != nil {
		t.Fatalf("AuditReferenceCutoff after first write: %v", err)
	}
	if !recorded || cutoff != 2 {
		t.Fatalf("cutoff after first write = %d, recorded %v; want 2, true", cutoff, recorded)
	}
	if v := metaValue(t, s, "audit_ref_cutoff"); v != "2" {
		t.Errorf("persisted cutoff value is %q, want %q", v, "2")
	}
	rows, err := s.AuditList(0, 1)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	if rows[0].ID <= cutoff {
		t.Fatalf("the first reference row has id %d, want it above cutoff %d", rows[0].ID, cutoff)
	}
	if rows[0].RequestedActor != firstRef {
		t.Error("the first reference row did not store its opaque reference")
	}

	// Later writes never move the cutoff.
	if err := s.AuditEvent(AuditRow{
		At: 200, Kind: "call", Agent: "laptop", Service: "health", Tool: "later",
		RequestedActor: identityOwnerCode, Outcome: "ok",
	}); err != nil {
		t.Fatalf("second write: %v", err)
	}
	if cutoff, recorded, err = s.AuditReferenceCutoff(); err != nil || !recorded || cutoff != 2 {
		t.Fatalf("cutoff after second write = %d, recorded %v, err %v; want 2, true, nil", cutoff, recorded, err)
	}

	// The cutoff survives a restart.
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	s2, err := Open(stateDir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { s2.Close() })
	if cutoff, recorded, err = s2.AuditReferenceCutoff(); err != nil || !recorded || cutoff != 2 {
		t.Fatalf("cutoff after restart = %d, recorded %v, err %v; want 2, true, nil", cutoff, recorded, err)
	}
}

func TestAuditAction(t *testing.T) {
	s := openTest(t)

	// A row written and finished without the optional step has no action and
	// reads as before. A finished event row has no action either.
	plain, err := s.AuditBegin(AuditRow{At: 1000, Agent: "cli", Service: "health", Tool: "prescriptions"})
	if err != nil {
		t.Fatalf("AuditBegin: %v", err)
	}
	if err := s.AuditFinish(plain, "ok", "", 1100); err != nil {
		t.Fatalf("AuditFinish: %v", err)
	}
	if got := auditByID(t, s, plain); got.Action != "" || got.Outcome != "ok" || got.Tool != "prescriptions" {
		t.Error("a row written without the action step did not read as before")
	}
	if err := s.AuditEvent(AuditRow{
		At: 1200, Kind: "admin", Agent: "admin", Tool: "enable", Outcome: "ok",
	}); err != nil {
		t.Fatalf("AuditEvent: %v", err)
	}
	if rows, err := s.AuditList(0, 1); err != nil || len(rows) != 1 || rows[0].Action != "" {
		t.Fatalf("an event row without an action did not read empty: %v", err)
	}

	// One pending row takes one fixed word; finishing keeps it and a finished
	// or unknown row refuses another word.
	id, err := s.AuditBegin(AuditRow{At: 2000, Agent: "cli", Service: "health", Tool: "restrictions"})
	if err != nil {
		t.Fatalf("AuditBegin: %v", err)
	}
	if err := s.AuditAction(id, "ban"); err != nil {
		t.Fatalf("AuditAction: %v", err)
	}
	got := auditByID(t, s, id)
	if got.Action != "ban" || got.Outcome != "pending" {
		t.Error("AuditAction did not store the word on the pending row")
	}
	if err := s.AuditFinish(id, "ok", "", 2100); err != nil {
		t.Fatalf("AuditFinish: %v", err)
	}
	if got := auditByID(t, s, id); got.Action != "ban" || got.Outcome != "ok" || got.FinishedAt != 2100 {
		t.Error("AuditFinish changed the stored action word or did not finish the row")
	}
	if err := s.AuditAction(id, "lift"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("AuditAction on a finished row returned %v, want ErrNotFound", err)
	}
	if got := auditByID(t, s, id); got.Action != "ban" {
		t.Error("a refused second action changed the finished row")
	}
	if err := s.AuditAction(id+999, "ban"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("AuditAction on an unknown row returned %v, want ErrNotFound", err)
	}

	// The fixed words are accepted, while text, digits and malformed words are
	// refused without touching the row or the healthy flag.
	pending, err := s.AuditBegin(AuditRow{At: 3000, Agent: "cli", Service: "health", Tool: "person"})
	if err != nil {
		t.Fatalf("AuditBegin: %v", err)
	}
	for _, bad := range []string{
		"", "Ban", "two words", "ban2", "ban!", "_ban", "ban_", "ban__lift",
		"11111111111", "person:1", strings.Repeat("a", 33),
	} {
		if err := s.AuditAction(pending, bad); err == nil {
			t.Errorf("AuditAction accepted a malformed word")
		}
		if !s.Healthy() {
			t.Fatal("a refused action word cleared the healthy flag")
		}
		if got := auditByID(t, s, pending); got.Action != "" {
			t.Error("a refused action word was stored")
		}
	}
	for _, word := range []string{"preview", "ban", "lift", "agree", "refuse", "inquiry", "reply", "plan", "withdraw", "child"} {
		if !validAuditAction(word) {
			t.Errorf("validAuditAction refused the fixed word %q", word)
		}
	}
	if err := s.AuditAction(pending, "child"); err != nil {
		t.Fatalf("AuditAction child: %v", err)
	}
	if got := auditByID(t, s, pending); got.Action != "child" {
		t.Error("AuditAction did not store child")
	}
}

// TestMigrateV14ToV15KeepsAudit opens a filled version-14 database: every row
// and opaque actor reference stays, the new action column starts empty, and a
// new word can be stored after the upgrade.
func TestMigrateV14ToV15KeepsAudit(t *testing.T) {
	dir := legacyDir(t, 14, func(db *sql.DB) {
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := db.Exec(query, args...); err != nil {
				t.Fatalf("seeding the version-14 database: %v", err)
			}
		}
		exec(`INSERT INTO services(name, enabled) VALUES('health', 1)`)
		exec(`INSERT INTO principals(service, id, name, updated_at) VALUES('health', ?, 'MARI MAASIKAS', 100)`, identityOwnerCode)
		exec(`INSERT INTO known_identities(person_id, personal_code, name, first_seen, last_seen) VALUES(7, ?, 'MARI MAASIKAS', 100, 100)`, identityOwnerCode)
		exec(`INSERT INTO tokens(label, hash, created_at) VALUES('migration-agent', ?, 1700000001)`, testTokenHash(230))
		exec(`INSERT INTO audit(at, kind, agent, service, tool, requested_actor, verified_actor, outcome, finished_at)
			VALUES(1700000323, 'call', 'migration-agent', 'health', 'person', 'person:7', 'person:8', 'ok', 1700000324)`)
	})

	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open of a version-14 database: %v", err)
	}
	defer s.Close()
	if v := metaValue(t, s, "schema_version"); v != "15" {
		t.Fatalf("schema_version is %q after the upgrade, want \"15\"", v)
	}
	rows, err := s.AuditList(0, 10)
	if err != nil {
		t.Fatalf("AuditList after the upgrade: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("the audit holds %d rows after the upgrade, want 1", len(rows))
	}
	if rows[0].Tool != "person" || rows[0].RequestedActor != "person:7" || rows[0].VerifiedActor != "person:8" || rows[0].Action != "" {
		t.Error("the version-14 audit row or its actor references were not preserved")
	}
	if rows[0].Outcome != "ok" || rows[0].FinishedAt != 1700000324 {
		t.Error("the version-14 audit outcome or finish time was not preserved")
	}
	if n := rowCount(t, s, `SELECT count(*) FROM known_identities WHERE person_id = 7`); n != 1 {
		t.Error("the version-14 identity row was lost")
	}
	pending, err := s.AuditBegin(AuditRow{At: 1700000400, Agent: "cli", Service: "health", Tool: "restrictions"})
	if err != nil {
		t.Fatalf("AuditBegin after the upgrade: %v", err)
	}
	if err := s.AuditAction(pending, "ban"); err != nil {
		t.Fatalf("AuditAction after the upgrade: %v", err)
	}
	if got := auditByID(t, s, pending); got.Action != "ban" {
		t.Error("the upgraded schema did not accept a fixed action word")
	}
}

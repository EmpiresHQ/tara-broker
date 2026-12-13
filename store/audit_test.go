package store

import (
	"database/sql"
	"errors"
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
}

// auditByID reads the whole audit row with this id and fails when there is
// none.
func auditByID(t *testing.T, s *Store, id int64) auditFull {
	t.Helper()
	var r auditFull
	var finished sql.NullInt64
	err := queryOne(s,
		[]any{&r.ID, &r.At, &r.Kind, &r.Agent, &r.Service, &r.Tool,
			&r.RequestedActor, &r.VerifiedActor, &r.Outcome, &finished},
		`SELECT id, at, kind, agent, service, tool, requested_actor, verified_actor, outcome, finished_at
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

func TestAuditBeginFinish(t *testing.T) {
	s := openTest(t)
	in := AuditRow{
		At:             1000,
		Kind:           "admin", // forced to "call"
		Agent:          "cli",
		Service:        "health",
		Tool:           "prescriptions",
		RequestedActor: "60001019906",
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
		RequestedActor: "60001019906",
		VerifiedActor:  "",
		Outcome:        "pending",
		FinishedAt:     0,
	})
	// A finish time of 0 would read as a finish at the epoch; the column has to
	// be NULL while the row is open.
	if n := rowCount(t, s, `SELECT count(*) FROM audit WHERE id = ? AND finished_at IS NULL`, id); n != 1 {
		t.Error("AuditBegin did not store finished_at as NULL")
	}

	if err := s.AuditFinish(id, "ok", "60001019906", 1200); err != nil {
		t.Fatalf("AuditFinish: %v", err)
	}
	wantAudit(t, auditByID(t, s, id), auditFull{
		ID:             id,
		At:             1000,
		Kind:           "call",
		Agent:          "cli",
		Service:        "health",
		Tool:           "prescriptions",
		RequestedActor: "60001019906",
		VerifiedActor:  "60001019906",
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
	in := AuditRow{
		At:             500,
		Kind:           "call",
		Agent:          "cli",
		Service:        "health",
		Tool:           "prescriptions",
		RequestedActor: "60001019906",
		VerifiedActor:  "60001019906",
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
		RequestedActor: "60001019906",
		VerifiedActor:  "60001019906",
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

package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// ownerCareEdit builds one valid owner care statement edit with a fixed
// injected time. Failure messages never print identity values.
func ownerCareEdit(gp, practice, host string, at int64) CareStatement {
	return CareStatement{
		GPName:       gp,
		PracticeName: practice,
		PlatformHost: host,
		RecordedAt:   at,
	}
}

// ownerCareRowCount reports how many historical owner_care rows exist for one
// owner and patient pair.
func ownerCareRowCount(t *testing.T, s *Store, ownerID, personID int64) int64 {
	t.Helper()
	return rowCount(t, s, `SELECT count(*) FROM owner_care WHERE owner_id = ? AND person_id = ?`,
		ownerID, personID)
}

// ownerCareAuditRow returns the newest audit row with the given fixed tool.
func ownerCareAuditRow(t *testing.T, s *Store, tool string) AuditRow {
	t.Helper()
	rows, err := s.AuditList(0, 100)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	for _, row := range rows {
		if row.Tool == tool {
			return row
		}
	}
	t.Fatalf("no audit row with the fixed tool %q", tool)
	return AuditRow{}
}

// TestOwnerCareGate checks that an owner statement is accepted and returned
// only for the current authorized Health owner and patient pair with a
// confirmed practitioner refusal and no open Health assignment, and that stale
// revisions are refused transactionally.
func TestOwnerCareGate(t *testing.T) {
	t.Run("refusal, validation and fixed audit", func(t *testing.T) {
		s, ownerID := seedCareStore(t, careBaseTime)

		latest, eligible, err := s.OwnerCare(ownerID, ownerID)
		if err != nil {
			t.Fatalf("OwnerCare before any statement: %v", err)
		}
		if eligible {
			t.Error("OwnerCare reported eligible before any confirmed practitioner refusal")
		}
		if latest.Revision != 0 || latest.RecordedAt != 0 || latest.GPName != "" ||
			latest.PracticeName != "" || latest.PlatformHost != "" || latest.Cleared {
			t.Error("OwnerCare returned a statement when no row exists, want the zero revision")
		}

		if _, _, err := s.OwnerCare(0, ownerID); err == nil {
			t.Error("OwnerCare accepted an empty owner reference")
		}
		if _, _, err := s.OwnerCare(ownerID, 0); err == nil {
			t.Error("OwnerCare accepted an empty patient reference")
		}
		if err := s.SaveOwnerCare(0, ownerID, 0, ownerCareEdit("Dr Valid", "", "", careBaseTime)); err == nil {
			t.Error("SaveOwnerCare accepted an empty owner reference")
		}
		if err := s.SaveOwnerCare(ownerID, 0, 0, ownerCareEdit("Dr Valid", "", "", careBaseTime)); err == nil {
			t.Error("SaveOwnerCare accepted an empty patient reference")
		}
		if err := s.SaveOwnerCare(ownerID, ownerID, -1, ownerCareEdit("Dr Valid", "", "", careBaseTime)); err == nil {
			t.Error("SaveOwnerCare accepted a negative expected revision")
		}
		if err := s.SaveOwnerCare(ownerID, ownerID, 0, ownerCareEdit("Dr Valid", "", "", careBaseTime)); err == nil {
			t.Error("SaveOwnerCare accepted a statement without a confirmed refusal")
		}
		if got := ownerCareRowCount(t, s, ownerID, ownerID); got != 0 {
			t.Fatalf("refused owner statements stored %d row(s), want 0", got)
		}

		if err := s.RecordPractitionerRefusal(identityOwnerCode, identityOwnerCode, careBaseTime); err != nil {
			t.Fatalf("RecordPractitionerRefusal: %v", err)
		}
		latest, eligible, err = s.OwnerCare(ownerID, ownerID)
		if err != nil {
			t.Fatalf("OwnerCare after refusal: %v", err)
		}
		if !eligible {
			t.Error("OwnerCare did not report eligible after a confirmed refusal with no open assignment")
		}
		if latest.Revision != 0 {
			t.Errorf("revision before any statement is %d, want 0", latest.Revision)
		}

		invalid := []struct {
			name string
			edit CareStatement
		}{
			{"empty GP name", ownerCareEdit("", "", "", careBaseTime)},
			{"blank GP name", ownerCareEdit("   ", "", "", careBaseTime)},
			{"untrimmed GP name", ownerCareEdit(" Dr Valid", "", "", careBaseTime)},
			{"control in GP name", ownerCareEdit("Dr\x00Valid", "", "", careBaseTime)},
			{"long GP name", ownerCareEdit(strings.Repeat("G", 201), "", "", careBaseTime)},
			{"untrimmed practice name", ownerCareEdit("Dr Valid", " Clinic ", "", careBaseTime)},
			{"control in practice name", ownerCareEdit("Dr Valid", "Clinic\x01", "", careBaseTime)},
			{"long practice name", ownerCareEdit("Dr Valid", strings.Repeat("P", 201), "", careBaseTime)},
			{"uppercase host", ownerCareEdit("Dr Valid", "", "Owner.Example", careBaseTime)},
			{"URL instead of bare host", ownerCareEdit("Dr Valid", "", "https://owner.example/x", careBaseTime)},
			{"host with port", ownerCareEdit("Dr Valid", "", "owner.example:443", careBaseTime)},
			{"host with trailing dot", ownerCareEdit("Dr Valid", "", "owner.example.", careBaseTime)},
			{"numeric host", ownerCareEdit("Dr Valid", "", "192.0.2.1", careBaseTime)},
			{"negative time", CareStatement{GPName: "Dr Valid", RecordedAt: -1}},
		}
		for _, tc := range invalid {
			if err := s.SaveOwnerCare(ownerID, ownerID, 0, tc.edit); err == nil {
				t.Errorf("SaveOwnerCare accepted %s", tc.name)
			}
		}
		if got := ownerCareRowCount(t, s, ownerID, ownerID); got != 0 {
			t.Fatalf("invalid owner statements stored %d row(s), want 0", got)
		}

		const markerGP = "Dr Owner Marker"
		const markerPractice = "Practice Owner Marker"
		const markerHost = "owner-marker.example"
		beforeIdentities := rowCount(t, s, `SELECT count(*) FROM known_identities`)
		beforeActors := rowCount(t, s, `SELECT count(*) FROM actors`)
		edit := ownerCareEdit(markerGP, markerPractice, markerHost, careBaseTime+100)
		edit.Revision = 77
		if err := s.SaveOwnerCare(ownerID, ownerID, 0, edit); err != nil {
			t.Fatalf("SaveOwnerCare valid statement: %v", err)
		}
		latest, eligible, err = s.OwnerCare(ownerID, ownerID)
		if err != nil {
			t.Fatalf("OwnerCare after save: %v", err)
		}
		if !eligible {
			t.Error("OwnerCare became ineligible after an accepted statement")
		}
		if latest.Revision != 1 {
			t.Errorf("statement revision is %d, want 1 (caller-supplied revision ignored)", latest.Revision)
		}
		if latest.RecordedAt != careBaseTime+100 {
			t.Errorf("recorded_at is %d, want %d", latest.RecordedAt, careBaseTime+100)
		}
		if latest.GPName != markerGP || latest.PracticeName != markerPractice ||
			latest.PlatformHost != markerHost || latest.Cleared {
			t.Error("stored statement fields do not match the accepted edit")
		}
		if got := ownerCareRowCount(t, s, ownerID, ownerID); got != 1 {
			t.Errorf("owner_care holds %d row(s), want 1", got)
		}
		if got := rowCount(t, s, `SELECT count(*) FROM known_identities`); got != beforeIdentities {
			t.Errorf("SaveOwnerCare created registry rows: count %d, want %d", got, beforeIdentities)
		}
		if got := rowCount(t, s, `SELECT count(*) FROM actors`); got != beforeActors {
			t.Errorf("SaveOwnerCare created actor rows: count %d, want %d", got, beforeActors)
		}
		row := ownerCareAuditRow(t, s, "owner-care-save")
		if row.Kind != "admin" || row.Agent != "admin" || row.Outcome != "ok" || row.At != careBaseTime+100 {
			t.Error("owner care audit row is not the fixed admin event at the injected time")
		}
		if row.RequestedActor != "" || row.VerifiedActor != "" {
			t.Error("owner care audit row carries an actor value, want opaque empty columns")
		}
		for _, marker := range []string{identityOwnerCode, markerGP, markerPractice, markerHost} {
			if auditPersistedMarker(t, s, marker, 0) {
				t.Error("owner care audit row persisted a personal code or care detail")
			}
		}
	})

	t.Run("scope is rechecked", func(t *testing.T) {
		s, ownerID := seedCareStore(t, careBaseTime)
		childID := seedCareChild(t, s, careBaseTime)
		if err := s.RecordPractitionerRefusal(identityOwnerCode, identityChildCode, careBaseTime); err != nil {
			t.Fatalf("child RecordPractitionerRefusal: %v", err)
		}
		_, eligible, err := s.OwnerCare(ownerID, childID)
		if err != nil {
			t.Fatalf("OwnerCare for a current child: %v", err)
		}
		if !eligible {
			t.Error("OwnerCare refused a current represented child with a confirmed refusal")
		}
		if err := s.ReplaceActors("health", identityOwnerCode, []ActorRow{{
			ID: identityOwnerCode, Name: "Mari Maasikas", Kind: "person", Relation: "SELF",
			Switchable: "no", CheckedAt: careBaseTime,
		}}); err != nil {
			t.Fatalf("ReplaceActors removing the child: %v", err)
		}
		if _, eligible, err = s.OwnerCare(ownerID, childID); err != nil {
			t.Fatalf("OwnerCare for a removed child: %v", err)
		}
		if eligible {
			t.Error("OwnerCare reported eligible for a child no longer in the current actor scope")
		}
		if err := s.SaveOwnerCare(ownerID, childID, 0,
			ownerCareEdit("Dr Child", "", "", careBaseTime)); err == nil {
			t.Error("SaveOwnerCare accepted a child outside the current actor scope")
		}
		if got := ownerCareRowCount(t, s, ownerID, childID); got != 0 {
			t.Errorf("out-of-scope child stored %d row(s), want 0", got)
		}

		seedPrincipal(t, s, "eesti", "EE"+identityOtherCode, "Other Person", careBaseTime, "")
		other, err := s.KnownIdentity(identityOtherCode)
		if err != nil {
			t.Fatalf("KnownIdentity for the other portal person: %v", err)
		}
		if _, eligible, err = s.OwnerCare(ownerID, other.PersonID); err != nil {
			t.Fatalf("OwnerCare for a person seen only on another portal: %v", err)
		}
		if eligible {
			t.Error("OwnerCare reported eligible for a person outside the current Health scope")
		}
		if err := s.SaveOwnerCare(ownerID, other.PersonID, 0,
			ownerCareEdit("Dr Other", "", "", careBaseTime)); err == nil {
			t.Error("SaveOwnerCare accepted a person seen only on another portal")
		}
		if _, _, err = s.OwnerCare(childID, childID); err != nil {
			t.Fatalf("OwnerCare with a non-owner as owner: %v", err)
		}
		if err := s.SaveOwnerCare(childID, childID, 0,
			ownerCareEdit("Dr Child", "", "", careBaseTime)); err == nil {
			t.Error("SaveOwnerCare accepted a represented child as the Health owner")
		}
	})

	t.Run("stale revision and open assignment gate", func(t *testing.T) {
		s, ownerID := seedCareStore(t, careBaseTime)
		if err := s.RecordPractitionerRefusal(identityOwnerCode, identityOwnerCode, careBaseTime); err != nil {
			t.Fatalf("RecordPractitionerRefusal: %v", err)
		}
		if err := s.SaveOwnerCare(ownerID, ownerID, 0,
			ownerCareEdit("Dr First", "Clinic One", "owner.example", careBaseTime+10)); err != nil {
			t.Fatalf("SaveOwnerCare first revision: %v", err)
		}
		if err := s.SaveOwnerCare(ownerID, ownerID, 0,
			ownerCareEdit("Dr Stale", "", "", careBaseTime+20)); err == nil {
			t.Error("SaveOwnerCare accepted a stale expected revision 0")
		}
		if err := s.SaveOwnerCare(ownerID, ownerID, 2,
			ownerCareEdit("Dr Future", "", "", careBaseTime+20)); err == nil {
			t.Error("SaveOwnerCare accepted a future expected revision 2")
		}
		if got := ownerCareRowCount(t, s, ownerID, ownerID); got != 1 {
			t.Fatalf("stale revisions stored %d row(s), want 1", got)
		}
		latest, _, err := s.OwnerCare(ownerID, ownerID)
		if err != nil {
			t.Fatalf("OwnerCare after stale edits: %v", err)
		}
		if latest.Revision != 1 || latest.GPName != "Dr First" {
			t.Error("a stale owner care edit changed the stored statement")
		}

		// A successful Health observation opens an assignment and clears the
		// refusal; record the refusal again so only the open assignment blocks.
		mustRecordCare(t, s, identityOwnerCode, careDefaultObs(careGPOne), careBaseTime+30)
		if err := s.RecordPractitionerRefusal(identityOwnerCode, identityOwnerCode, careBaseTime+40); err != nil {
			t.Fatalf("RecordPractitionerRefusal with an open assignment: %v", err)
		}
		if at, ok := refusalRow(t, s, ownerID, ownerID); !ok || at != careBaseTime+40 {
			t.Fatal("the refusal row is missing while an open Health assignment exists")
		}
		if _, eligible, err := s.OwnerCare(ownerID, ownerID); err != nil {
			t.Fatalf("OwnerCare with an open Health assignment: %v", err)
		} else if eligible {
			t.Error("OwnerCare reported eligible while Health has an open assignment")
		}
		if err := s.SaveOwnerCare(ownerID, ownerID, 1,
			ownerCareEdit("Dr Open", "", "", careBaseTime+50)); err == nil {
			t.Error("SaveOwnerCare accepted an edit while Health has an open assignment")
		}
		if got := ownerCareRowCount(t, s, ownerID, ownerID); got != 1 {
			t.Errorf("open-assignment refusal stored %d row(s), want 1", got)
		}
	})
}

// TestOwnerCareClearAndRestart checks clear tombstones, revision and audit
// persistence across restart, and that a later successful Health observation
// with fake time closes the owner fallback gate.
func TestOwnerCareClearAndRestart(t *testing.T) {
	start := time.Unix(careBaseTime, 0).UTC()
	clock := fakeportal.NewFakeClock(start)
	dir := filepath.Join(t.TempDir(), "state")
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	unlockTestStore(t, s)
	if err := s.SetServiceEnabled("health", true, nil); err != nil {
		s.Close()
		t.Fatalf("SetServiceEnabled: %v", err)
	}
	now := clock.Now().Unix()
	if err := s.SaveLogin(Principal{ID: identityOwnerCode, Name: "Mari Maasikas"}, Session{
		Service: "health", UserAgent: "owner-care-test", Cookies: testCookies(),
		ExpiresAt: now + 3600, RefreshedAt: now, CreatedAt: now, LoginPerson: true,
	}); err != nil {
		s.Close()
		t.Fatalf("SaveLogin: %v", err)
	}
	ownerID, err := s.LoginPerson("health", identityOwnerCode)
	if err != nil {
		s.Close()
		t.Fatalf("LoginPerson: %v", err)
	}
	if err := s.RecordPractitionerRefusal(identityOwnerCode, identityOwnerCode, now); err != nil {
		s.Close()
		t.Fatalf("RecordPractitionerRefusal: %v", err)
	}

	t1 := now
	if err := s.SaveOwnerCare(ownerID, ownerID, 0,
		ownerCareEdit("Dr One", "Clinic One", "one.example", t1)); err != nil {
		s.Close()
		t.Fatalf("SaveOwnerCare first statement: %v", err)
	}
	latest, eligible, err := s.OwnerCare(ownerID, ownerID)
	if err != nil || !eligible || latest.Revision != 1 || latest.RecordedAt != t1 ||
		latest.GPName != "Dr One" || latest.PracticeName != "Clinic One" ||
		latest.PlatformHost != "one.example" || latest.Cleared {
		s.Close()
		t.Fatal("the first owner statement is not stored with revision 1 and its injected time")
	}

	clock.Advance(time.Duration(careMonth) * time.Second)
	t2 := clock.Now().Unix()
	if err := s.SaveOwnerCare(ownerID, ownerID, 1,
		ownerCareEdit("Dr Two", "Clinic Two", "two.example", t2)); err != nil {
		s.Close()
		t.Fatalf("SaveOwnerCare second statement: %v", err)
	}
	latest, _, err = s.OwnerCare(ownerID, ownerID)
	if err != nil {
		s.Close()
		t.Fatalf("OwnerCare second statement: %v", err)
	}
	if latest.Revision != 2 || latest.RecordedAt != t2 || latest.GPName != "Dr Two" ||
		latest.PracticeName != "Clinic Two" || latest.PlatformHost != "two.example" ||
		latest.Cleared {
		s.Close()
		t.Fatal("the second owner statement is not appended with revision 2 and its injected time")
	}
	if got := ownerCareRowCount(t, s, ownerID, ownerID); got != 2 {
		s.Close()
		t.Fatalf("owner_care holds %d row(s), want 2 appended revisions", got)
	}

	clock.Advance(time.Hour)
	t3 := clock.Now().Unix()
	badClear := CareStatement{RecordedAt: t3, Cleared: true, GPName: "Should Not Persist"}
	if err := s.SaveOwnerCare(ownerID, ownerID, 2, badClear); err == nil {
		s.Close()
		t.Fatal("SaveOwnerCare accepted a clear tombstone carrying a GP name")
	}
	if err := s.SaveOwnerCare(ownerID, ownerID, 2,
		CareStatement{RecordedAt: t3, Cleared: true}); err != nil {
		s.Close()
		t.Fatalf("SaveOwnerCare clear tombstone: %v", err)
	}
	latest, eligible, err = s.OwnerCare(ownerID, ownerID)
	if err != nil {
		s.Close()
		t.Fatalf("OwnerCare after clear: %v", err)
	}
	if !eligible {
		s.Close()
		t.Error("OwnerCare became ineligible after a clear tombstone")
	}
	if latest.Revision != 3 || latest.RecordedAt != t3 || !latest.Cleared ||
		latest.GPName != "" || latest.PracticeName != "" || latest.PlatformHost != "" {
		s.Close()
		t.Fatal("the clear tombstone is not stored as an empty revision 3 at the injected time")
	}
	if got := ownerCareRowCount(t, s, ownerID, ownerID); got != 3 {
		s.Close()
		t.Fatalf("owner_care holds %d row(s), want 3 revisions after clear", got)
	}
	clearRow := ownerCareAuditRow(t, s, "owner-care-clear")
	if clearRow.Kind != "admin" || clearRow.Agent != "admin" || clearRow.Outcome != "ok" ||
		clearRow.At != t3 {
		s.Close()
		t.Error("clear did not write the fixed owner-care-clear admin event at the injected time")
	}
	for _, marker := range []string{identityOwnerCode, "Dr One", "Dr Two", "Clinic Two", "two.example"} {
		if auditPersistedMarker(t, s, marker, 0) {
			s.Close()
			t.Fatal("owner care audit persisted a personal code or care detail")
		}
	}
	if err := s.Close(); err != nil {
		t.Fatalf("closing the store after clear: %v", err)
	}

	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer reopened.Close()
	latest, eligible, err = reopened.OwnerCare(ownerID, ownerID)
	if err != nil {
		t.Fatalf("OwnerCare after restart: %v", err)
	}
	if !eligible || latest.Revision != 3 || latest.RecordedAt != t3 || !latest.Cleared ||
		latest.GPName != "" || latest.PracticeName != "" || latest.PlatformHost != "" {
		t.Error("the clear tombstone did not survive a restart with its revision and time")
	}
	if got := ownerCareRowCount(t, reopened, ownerID, ownerID); got != 3 {
		t.Errorf("owner_care holds %d row(s) after restart, want 3", got)
	}

	clock.Advance(time.Duration(careMonth) * time.Second)
	t4 := clock.Now().Unix()
	if err := reopened.RecordCare("health", identityOwnerCode, identityOwnerCode,
		careDefaultObs(careGPOne), t4); err != nil {
		t.Fatalf("RecordCare after clear: %v", err)
	}
	page := carePageAt(t, reopened, ownerID, 0, 5)
	current := expectCurrent(t, "after the later Health check", page)
	if current.ValidFrom != t4 || current.LastCheckedAt != t4 {
		t.Error("the later Health check did not open an assignment at the injected fake time")
	}
	if _, ok := refusalRow(t, reopened, ownerID, ownerID); ok {
		t.Error("the later successful Health check did not clear the confirmed refusal")
	}
	if _, eligible, err = reopened.OwnerCare(ownerID, ownerID); err != nil {
		t.Fatalf("OwnerCare after the later Health check: %v", err)
	} else if eligible {
		t.Error("OwnerCare stayed eligible after a successful Health observation")
	}
	if err := reopened.SaveOwnerCare(ownerID, ownerID, 3,
		ownerCareEdit("Dr Late", "", "", t4+10)); err == nil {
		t.Error("SaveOwnerCare accepted an edit after a successful Health observation")
	}
	if got := ownerCareRowCount(t, reopened, ownerID, ownerID); got != 3 {
		t.Errorf("owner_care holds %d row(s) after the refused edit, want 3", got)
	}
}

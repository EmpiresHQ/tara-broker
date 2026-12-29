package rahvastikuregister

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

func requireRecordCode(t *testing.T, got any, want string) {
	t.Helper()
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal("person result does not marshal")
	}
	var out map[string]any
	if err := json.Unmarshal(encoded, &out); err != nil {
		t.Fatal("person result is not JSON")
	}
	main, _ := out["main_data"].(map[string]any)
	if main == nil || main["code"] != want {
		t.Fatal("person result is for a different code")
	}
}

func TestPersonChildrenPropertiesAndSessionChange(t *testing.T) {
	f := newRRFake(t)
	svc := New(Options{Origin: f.origin})
	dir := filepath.Join(t.TempDir(), "state")
	var (
		c  *tara.Core
		st *store.Store
	)
	closeAll := func() {
		if c != nil {
			c.Close()
			c = nil
		}
		if st != nil {
			_ = st.Close()
			st = nil
		}
		f.clock.ClearWaiters()
	}
	t.Cleanup(closeAll)

	owner := applicantRowJSON(testSubjectCode, "MARI", "MAASIKAS", "MARI MAASIKAS", "R0", true)
	childOne := applicantRowJSON(childOneCode, "JUKU", "MAASIKAS", "JUKU MAASIKAS", "R4", true)
	childTwo := applicantRowJSON(childTwoCode, "KADI", "MAASIKAS", "KADI MAASIKAS", "R4", true)
	ward := applicantRowJSON(wardCode, "WAARDO", "MAASIKAS", "WAARDO MAASIKAS", "R5", true)
	parent := applicantRowJSON(parentCode, "ANA", "MAASIKAS", "ANA MAASIKAS", "R1", true)
	invalid := applicantRowJSON(invalidChildID, "VALE", "MAASIKAS", "VALE MAASIKAS", "R4", false)
	unknownCode := "55001010008"
	f.SetApplicants(t, applicantsBody(owner, childOne, childTwo, ward, parent, invalid))
	f.SetPersonData(t, testSubjectCode, syntheticPersonBody(testSubjectCode, 0))
	f.SetPersonData(t, childOneCode, syntheticChildBody(childOneCode, "JUKU", "MAASIKAS"))
	f.SetPersonData(t, childTwoCode, syntheticChildBody(childTwoCode, "KADI", "MAASIKAS"))
	f.SetProperties(t, syntheticPropertiesBody)

	c, st = openRRCoreAt(t, f, svc, dir)
	rrLogin(t, f, c, rrOffer(t, c, tara.LoginSmartIDQR))

	// Self, properties, and both eligible children come through the real core.
	mark := len(f.Requests())
	res, _, err, ran := rrRunTool(t, c, svc, "person", `{}`)
	if err != nil || !ran {
		t.Fatalf("self person returned error code %q, ran=%v", tara.CodeOf(err), ran)
	}
	requireRecordCode(t, res, testSubjectCode)
	post := f.Requests()[mark:]
	if len(post) != 2 || post[0].Path != fakeRRAccountPath || post[1].Path != fakeRRPersonDataPrefix+testSubjectCode {
		t.Fatal("self person did not make the account and own data requests")
	}

	mark = len(f.Requests())
	res, _, err, ran = rrRunTool(t, c, svc, "properties", `{}`)
	if err != nil || !ran {
		t.Fatalf("properties returned error code %q, ran=%v", tara.CodeOf(err), ran)
	}
	encoded, err := json.Marshal(res)
	if err != nil {
		t.Fatal("properties result does not marshal")
	}
	if strings.Contains(string(encoded), "residentsListPdf") || strings.Contains(string(encoded), "PDF-MARKER") {
		t.Fatal("properties result kept the residents PDF")
	}
	post = f.Requests()[mark:]
	if len(post) != 2 || post[0].Path != fakeRRAccountPath || post[1].Path != fakeRRPropertiesPath {
		t.Fatal("properties did not make the account and property requests")
	}

	for _, child := range []struct {
		code  string
		other string
	}{
		{childOneCode, childTwoCode},
		{childTwoCode, childOneCode},
	} {
		mark = len(f.Requests())
		res, _, err, ran = rrRunTool(t, c, svc, "person", `{"personal_code":"`+child.code+`"}`)
		if err != nil || !ran {
			t.Fatalf("eligible child returned error code %q, ran=%v", tara.CodeOf(err), ran)
		}
		requireRecordCode(t, res, child.code)
		encoded, err = json.Marshal(res)
		if err != nil {
			t.Fatal("child result does not marshal")
		}
		if strings.Contains(string(encoded), child.other) {
			t.Fatal("child result contained the other child's code")
		}
		post = f.Requests()[mark:]
		if len(post) != 3 ||
			post[0].Path != fakeRRAccountPath ||
			post[1].Path != fakeRRApplicantsPath ||
			post[2].Path != fakeRRPersonDataPrefix+child.code {
			t.Fatal("eligible child did not make account, applicant-people and data requests in order")
		}
	}

	// Ward, parent, invalid row and unknown code are all refused without a
	// person data request, and their codes never reach an error.
	for _, tc := range []struct {
		name string
		code string
	}{
		{"ward", wardCode},
		{"parent", parentCode},
		{"invalid", invalidChildID},
		{"unknown", unknownCode},
	} {
		mark = len(f.Requests())
		res, _, err, ran = rrRunTool(t, c, svc, "person", `{"personal_code":"`+tc.code+`"}`)
		if res != nil || !ran {
			t.Fatalf("%s refusal returned a result or did not run", tc.name)
		}
		if err == nil || tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Fatalf("%s refusal gave %v (code %q), want resource_denied", tc.name, err, tara.CodeOf(err))
		}
		requireNoCodeIn(t, tc.name+" refusal", err.Error(), tc.code, testSubjectCode)
		post = f.Requests()[mark:]
		if len(post) != 2 || post[0].Path != fakeRRAccountPath || post[1].Path != fakeRRApplicantsPath {
			t.Fatalf("%s refusal made requests other than account and applicant-people", tc.name)
		}
	}

	// Replace the session with a fresh login and a changed applicant list. The
	// old child's code is refused without a cached decision or data request.
	f.SetAccountMode(t, "unauthorized")
	if _, _, err, _ := rrRunTool(t, c, svc, "whoami", `{}`); err == nil {
		t.Fatal("whoami accepted an unauthorized account")
	}
	fakeportal.Eventually(t, func() bool {
		return rrStatusAt(t, c).State == tara.StateNotConnected
	})
	f.SetAccountMode(t, "ok")
	f.SetApplicants(t, applicantsBody(owner, childTwo))
	rrLogin(t, f, c, rrOffer(t, c, tara.LoginSmartIDQR))
	f.clock.ClearWaiters()

	mark = len(f.Requests())
	res, _, err, ran = rrRunTool(t, c, svc, "person", `{"personal_code":"`+childOneCode+`"}`)
	if res != nil || !ran {
		t.Fatal("an old child code returned a result after a session change")
	}
	if err == nil || tara.CodeOf(err) != tara.CodeResourceDenied {
		t.Fatalf("old child after session change gave %v (code %q), want resource_denied", err, tara.CodeOf(err))
	}
	requireNoCodeIn(t, "session-change refusal", err.Error(), childOneCode, testSubjectCode)
	post = f.Requests()[mark:]
	if len(post) != 2 || post[0].Path != fakeRRAccountPath || post[1].Path != fakeRRApplicantsPath {
		t.Fatal("session-change refusal made requests other than account and applicant-people")
	}

	mark = len(f.Requests())
	res, _, err, ran = rrRunTool(t, c, svc, "person", `{"personal_code":"`+childTwoCode+`"}`)
	if err != nil || !ran {
		t.Fatalf("child after session change returned error code %q, ran=%v", tara.CodeOf(err), ran)
	}
	requireRecordCode(t, res, childTwoCode)
	post = f.Requests()[mark:]
	if len(post) != 3 || post[2].Path != fakeRRPersonDataPrefix+childTwoCode {
		t.Fatal("child after session change did not make account, applicant-people and data requests")
	}
}

func TestDataCheckRoleRefusesBothToolsThroughCore(t *testing.T) {
	f := newRRFake(t)
	svc := New(Options{Origin: f.origin})
	dir := filepath.Join(t.TempDir(), "state")
	f.SetRole(t, fakeRRRoleCheck)
	c, st := openRRCoreAt(t, f, svc, dir)
	t.Cleanup(func() { c.Close(); _ = st.Close() })
	rrLogin(t, f, c, rrOffer(t, c, tara.LoginSmartIDQR))

	for _, tool := range []string{"person", "properties", "applications", "notices", "data_use", "restrictions"} {
		mark := len(f.Requests())
		res, _, err, ran := rrRunTool(t, c, svc, tool, `{}`)
		if res != nil || !ran {
			t.Fatalf("%s with data-check role returned a result or did not run", tool)
		}
		if err == nil || tara.CodeOf(err) != tara.CodeBadRequest ||
			err.Error() != errDataCheckRequired.Error() {
			t.Fatalf("%s with data-check role gave %v, want the fixed refusal", tool, err)
		}
		post := f.Requests()[mark:]
		if len(post) != 1 || post[0].Path != fakeRRAccountPath {
			t.Fatalf("%s with data-check role made requests other than the account check", tool)
		}
	}
}

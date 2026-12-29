package health

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
	"github.com/EmpiresHQ/tara-broker/testutil/storetest"
)

// Synthetic practitioner answers and identities for the care observation
// tests. None is a real person, doctor, clinic or platform.
const (
	careChildGPCode      = "G1"
	careChildGPName      = "Doctor One"
	careChildGPList      = "List One"
	careChildPracticeReg = "00123456"
	careChildClinicName  = "Clinic One"
	careChildPlatform    = "Platform One"
	careChildHost        = "clinic.example"
)

// careChildPractitionerBody is a valid practitioner answer for a represented
// child: a missing platform code and a bare platform host.
const careChildPractitionerBody = `{"result":{"insured":true,"insuredUntil":"2027-01-01",` +
	`"practitionerCode":"G1","practitionerName":"Doctor One",` +
	`"practitionerListName":"List One","organizationName":"Clinic One",` +
	`"organizationRegCode":"00123456",` +
	`"platform":{"name":"Platform One","url":"clinic.example"},` +
	`"contacts":[{"phone":"123"}]}}`

// careChildPractitionerProfileWant is the HF1 profile projection of
// careChildPractitionerBody.
const careChildPractitionerProfileWant = `{"insured":true,"insuredUntil":"2027-01-01",` +
	`"practitionerCode":"G1","practitionerName":"Doctor One",` +
	`"practitionerListName":"List One","organizationName":"Clinic One",` +
	`"organizationRegCode":"00123456",` +
	`"platform":{"name":"Platform One","url":"clinic.example"},` +
	`"contacts":[{"phone":"123"}]}`

// careChildPractitionerOverviewWant is the HF1 overview projection of
// careChildPractitionerBody: the contacts are not projected there.
const careChildPractitionerOverviewWant = `{"insured":true,"insuredUntil":"2027-01-01",` +
	`"practitionerCode":"G1","practitionerName":"Doctor One",` +
	`"practitionerListName":"List One","organizationName":"Clinic One",` +
	`"organizationRegCode":"00123456",` +
	`"platform":{"name":"Platform One","url":"clinic.example"}}`

// careChildExpected is the observation careChildPractitionerBody must yield.
func careChildExpected() tara.CareData {
	return tara.CareData{
		GPCode:       careChildGPCode,
		GPName:       careChildGPName,
		GPList:       careChildGPList,
		PracticeReg:  careChildPracticeReg,
		PracticeName: careChildClinicName,
		PlatformCode: "",
		PlatformName: careChildPlatform,
		PlatformHost: careChildHost,
	}
}

// careRecorder wraps a client and records the care observations a handler
// reports through tara.ReportCare. It never prints what it records.
type careRecorder struct {
	tara.Client
	reports  []tara.CareData
	refusals int
	err      error
}

func (r *careRecorder) ReportCare(data tara.CareData) error {
	r.reports = append(r.reports, data)
	return r.err
}

func (r *careRecorder) ReportPractitionerRefusal() error {
	r.refusals++
	return r.err
}

// requireCareFields compares every observation field of one CareData value
// without printing a whole struct.
func requireCareFields(t *testing.T, what string, got, want tara.CareData) {
	t.Helper()
	fields := []struct{ name, got, want string }{
		{"gp code", got.GPCode, want.GPCode},
		{"gp name", got.GPName, want.GPName},
		{"gp list", got.GPList, want.GPList},
		{"practice registration", got.PracticeReg, want.PracticeReg},
		{"practice name", got.PracticeName, want.PracticeName},
		{"platform code", got.PlatformCode, want.PlatformCode},
		{"platform name", got.PlatformName, want.PlatformName},
		{"platform host", got.PlatformHost, want.PlatformHost},
	}
	for _, f := range fields {
		if f.got != f.want {
			t.Errorf("%s: %s = %q, want %q", what, f.name, f.got, f.want)
		}
	}
}

// healthCarePage reads the first stored care history page of one person.
func healthCarePage(t *testing.T, st *store.Store, personID int64) store.CarePage {
	t.Helper()
	page, err := st.CareHistory(personID, integrationService, 0, 5)
	if err != nil {
		t.Fatalf("CareHistory returned an error")
	}
	return page
}

// careHealthCurrent returns the current stored care record, failing the test
// when the person has none.
func careHealthCurrent(t *testing.T, what string, page store.CarePage) store.CareRecord {
	t.Helper()
	if page.Current == nil {
		t.Fatalf("%s: no stored care record", what)
	}
	return *page.Current
}

// checkHealthCareRecord asserts one stored care record field by field without
// printing a whole struct or an identity code.
func checkHealthCareRecord(t *testing.T, what string, got store.CareRecord, personID, at, checkSeq int64, want tara.CareData) {
	t.Helper()
	if got.Source != integrationService {
		t.Errorf("%s: stored care source = %q, want %q", what, got.Source, integrationService)
	}
	if got.PersonID != personID {
		t.Errorf("%s: stored care record is not bound to the expected person", what)
	}
	requireCareFields(t, what, tara.CareData{
		GPCode:       got.GPCode,
		GPName:       got.GPName,
		GPList:       got.GPList,
		PracticeReg:  got.PracticeReg,
		PracticeName: got.PracticeName,
		PlatformCode: got.PlatformCode,
		PlatformName: got.PlatformName,
		PlatformHost: got.PlatformHost,
	}, want)
	if got.ValidFrom != at || got.LastCheckedAt != at || got.FirstSeen != at || got.LastSeen != at {
		t.Errorf("%s: stored care times = %d/%d/%d/%d, want all %d",
			what, got.ValidFrom, got.LastCheckedAt, got.FirstSeen, got.LastSeen, at)
	}
	if got.CheckSeq != checkSeq {
		t.Errorf("%s: stored check sequence = %d, want %d", what, got.CheckSeq, checkSeq)
	}
	if got.ValidTo != nil {
		t.Errorf("%s: stored care assignment is closed, want it open", what)
	}
	if got.ChangedAt != nil {
		t.Errorf("%s: stored care assignment has a change notice, want none", what)
	}
	if got.StaleHint {
		t.Errorf("%s: stored care route has a stale hint, want none", what)
	}
}

// requireSameCareRecord asserts that two stored care records are identical in
// every field.
func requireSameCareRecord(t *testing.T, what string, before, after store.CareRecord) {
	t.Helper()
	if after.AssignmentID != before.AssignmentID {
		t.Errorf("%s: stored assignment id changed", what)
	}
	if after.RouteID != before.RouteID {
		t.Errorf("%s: stored route id changed", what)
	}
	if after.PersonID != before.PersonID {
		t.Errorf("%s: stored person reference changed", what)
	}
	if after.CheckSeq != before.CheckSeq {
		t.Errorf("%s: stored check sequence changed, want unchanged", what)
	}
	if after.Source != before.Source {
		t.Errorf("%s: stored source changed", what)
	}
	if after.GPCode != before.GPCode || after.GPName != before.GPName || after.GPList != before.GPList {
		t.Errorf("%s: stored GP fields changed", what)
	}
	if after.PracticeReg != before.PracticeReg || after.PracticeName != before.PracticeName {
		t.Errorf("%s: stored practice fields changed", what)
	}
	if after.PlatformCode != before.PlatformCode || after.PlatformName != before.PlatformName ||
		after.PlatformHost != before.PlatformHost {
		t.Errorf("%s: stored platform fields changed", what)
	}
	if after.ValidFrom != before.ValidFrom || after.LastCheckedAt != before.LastCheckedAt ||
		after.FirstSeen != before.FirstSeen || after.LastSeen != before.LastSeen {
		t.Errorf("%s: stored care times changed, want unchanged", what)
	}
	if (after.ValidTo == nil) != (before.ValidTo == nil) ||
		(after.ValidTo != nil && *after.ValidTo != *before.ValidTo) {
		t.Errorf("%s: stored valid_to changed", what)
	}
	if (after.ChangedAt == nil) != (before.ChangedAt == nil) ||
		(after.ChangedAt != nil && *after.ChangedAt != *before.ChangedAt) {
		t.Errorf("%s: stored changed_at changed", what)
	}
	if after.StaleHint != before.StaleHint {
		t.Errorf("%s: stored stale hint changed", what)
	}
}

// childCareEnv is one connected registry-backed health core with the owner and
// one represented child.
type childCareEnv struct {
	c           *tara.Core
	p           *fakeportal.Portal
	svc         *Service
	st          *store.Store
	childPerson int64
	ownerPerson int64
	at          int64
}

func newChildCareEnv(t *testing.T) *childCareEnv {
	t.Helper()
	c, p, svc, st := newRegistryIntegrationCore(t)
	completeRegistryLogin(t, c, p)
	fakeportal.Eventually(t, func() bool {
		actors, err := c.Actors(integrationService)
		return err == nil && len(actors) == 2
	})
	child, err := st.KnownIdentity(integrationRegistryChildID)
	if err != nil {
		t.Fatalf("the registry holds no identity for the represented child")
	}
	owner, err := st.KnownIdentity(integrationRegistryPrincipalID)
	if err != nil {
		t.Fatalf("the registry holds no identity for the owner")
	}
	return &childCareEnv{
		c: c, p: p, svc: svc, st: st,
		childPerson: child.PersonID,
		ownerPerson: owner.PersonID,
		at:          p.Clock.Now().Unix(),
	}
}

// TestPractitionerObservation checks that the private practitioner decoder
// reads every HF1 field, normalizes the platform host and drops contacts.
func TestPractitionerObservation(t *testing.T) {
	t.Run("all HF1 fields and dropped contacts", func(t *testing.T) {
		answer, ok := taratest.DecodeJSON(t, taratest.Testdata(t, "practitioner.json")).(map[string]any)
		if !ok {
			t.Fatalf("the practitioner fixture is not an object")
		}
		result, ok := answer["result"]
		if !ok {
			t.Fatalf("the practitioner fixture has no result")
		}
		got, ok := decodePractitioner(result)
		if !ok {
			t.Fatalf("decodePractitioner refused the practitioner fixture")
		}
		want := tara.CareData{
			GPCode:       "P66607",
			GPName:       "MARI MAASIKAS",
			GPList:       "Q8244",
			PracticeReg:  "92402380",
			PracticeName: "Lorem ipsum dolor",
			PlatformCode: "WA139",
			PlatformName: "Lorem ipsum",
			PlatformHost: "min.qbbvnqms76.jp",
		}
		requireCareFields(t, "decoded practitioner", got, want)

		fc := newToolClient(t)
		fc.On("practitioner", 200, taratest.Testdata(t, "practitioner.json"))
		fc.On("contact-details", 200, taratest.Testdata(t, "contact-details.json"))
		fc.On("ehic", 200, taratest.Testdata(t, "ehic.json"))
		rec := &careRecorder{Client: fc}
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		op.Client = rec
		if _, err := callTool(t, op, "profile", ""); err != nil {
			t.Fatalf("profile returned an error (code %q)", tara.CodeOf(err))
		}
		if len(rec.reports) != 1 {
			t.Fatalf("profile reported %d care observation(s), want 1", len(rec.reports))
		}
		requireCareFields(t, "profile care report", rec.reports[0], want)
		encoded, err := json.Marshal(rec.reports[0])
		if err != nil {
			t.Fatalf("the reported care observation does not marshal to JSON")
		}
		for _, contactMarker := range []string{"3771812", "Lorem ipsum dolor sit amet"} {
			if strings.Contains(string(encoded), contactMarker) {
				t.Errorf("the care report carries contact data from the portal answer")
			}
		}
	})

	t.Run("missing optional platform is unknown", func(t *testing.T) {
		result := taratest.DecodeJSON(t, `{"practitionerCode":"G1","practitionerName":"Doctor One",`+
			`"practitionerListName":"List One","organizationName":"Clinic One",`+
			`"organizationRegCode":"00123456","contacts":[{"phone":"123"}]}`)
		got, ok := decodePractitioner(result)
		if !ok {
			t.Fatalf("decodePractitioner refused an answer without a platform")
		}
		requireCareFields(t, "practitioner without platform", got, tara.CareData{
			GPCode:       "G1",
			GPName:       "Doctor One",
			GPList:       "List One",
			PracticeReg:  "00123456",
			PracticeName: "Clinic One",
		})
	})

	t.Run("platform url is normalized to its host", func(t *testing.T) {
		result := taratest.DecodeJSON(t, `{"practitionerCode":"G1","practitionerName":"Doctor One",`+
			`"practitionerListName":"List One","organizationName":"Clinic One",`+
			`"organizationRegCode":"00123456","platform":{"code":"PC1","name":"Platform One",`+
			`"url":"https://Care.Example:443/info?x=1#frag"}}`)
		got, ok := decodePractitioner(result)
		if !ok {
			t.Fatalf("decodePractitioner refused an HTTPS platform URL")
		}
		requireCareFields(t, "practitioner with HTTPS platform url", got, tara.CareData{
			GPCode:       "G1",
			GPName:       "Doctor One",
			GPList:       "List One",
			PracticeReg:  "00123456",
			PracticeName: "Clinic One",
			PlatformCode: "PC1",
			PlatformName: "Platform One",
			PlatformHost: "care.example",
		})
	})
}

// TestChildPractitionerBothTools checks that profile and overview as a
// represented child store a valid practitioner observation under the child
// even when a sibling part is refused, with a missing platform code and a bare
// host.
func TestChildPractitionerBothTools(t *testing.T) {
	t.Run("profile child with denied ehic", func(t *testing.T) {
		env := newChildCareEnv(t)
		env.p.SetData("/api/settings/practitioner", integrationRegistryChildID, careChildPractitionerBody)
		env.p.SetData("/api/settings/contact-details", integrationRegistryChildID, taratest.Testdata(t, "contact-details.json"))
		env.p.FailAlways(http.MethodGet, "/api/settings/european-health-insurance-card", http.StatusForbidden, "TOPSECRET")
		env.p.ResetRequests()

		profile := integrationTool(t, env.svc, "profile")
		result, subject, err := env.c.Run(context.Background(), integrationService, integrationRegistryChildID,
			tara.RunHooks{},
			func(ctx context.Context, op *tara.Op) (any, error) {
				return profile.Handler(ctx, op, json.RawMessage(`{}`))
			})
		if err != nil {
			t.Fatalf("profile as the child returned an error (code %q)", tara.CodeOf(err))
		}
		if subject.ID != integrationRegistryChildID {
			t.Fatalf("profile did not act as the child")
		}
		want := `{"practitioner":` + careChildPractitionerProfileWant +
			`,"contact-details":` + contactDetailsWant + `,"ehic":{"error":"resource_denied"}}`
		taratest.RequireJSON(t, "profile as the child with ehic denied", result, want)
		if got := requestCount(env.p, http.MethodGet, "/api/settings/practitioner"); got != 1 {
			t.Errorf("profile as the child made %d practitioner GET(s), want 1", got)
		}

		record := careHealthCurrent(t, "profile child", healthCarePage(t, env.st, env.childPerson))
		checkHealthCareRecord(t, "profile child", record, env.childPerson, env.at, 1, careChildExpected())
		if page := healthCarePage(t, env.st, env.ownerPerson); page.Current != nil {
			t.Errorf("the child practitioner observation was stored under the owner")
		}
	})

	t.Run("profile child with denied contact-details", func(t *testing.T) {
		env := newChildCareEnv(t)
		env.p.SetData("/api/settings/practitioner", integrationRegistryChildID, careChildPractitionerBody)
		env.p.SetData("/api/settings/european-health-insurance-card", integrationRegistryChildID, ehicBody)
		env.p.FailAlways(http.MethodGet, "/api/settings/contact-details", http.StatusForbidden, "TOPSECRET")
		env.p.ResetRequests()

		profile := integrationTool(t, env.svc, "profile")
		result, subject, err := env.c.Run(context.Background(), integrationService, integrationRegistryChildID,
			tara.RunHooks{},
			func(ctx context.Context, op *tara.Op) (any, error) {
				return profile.Handler(ctx, op, json.RawMessage(`{}`))
			})
		if err != nil {
			t.Fatalf("profile as the child returned an error (code %q)", tara.CodeOf(err))
		}
		if subject.ID != integrationRegistryChildID {
			t.Fatalf("profile did not act as the child")
		}
		want := `{"practitioner":` + careChildPractitionerProfileWant +
			`,"contact-details":{"error":"resource_denied"},"ehic":` + ehicWant + `}`
		taratest.RequireJSON(t, "profile as the child with contact-details denied", result, want)
		if got := requestCount(env.p, http.MethodGet, "/api/settings/practitioner"); got != 1 {
			t.Errorf("profile as the child made %d practitioner GET(s), want 1", got)
		}

		record := careHealthCurrent(t, "profile child", healthCarePage(t, env.st, env.childPerson))
		checkHealthCareRecord(t, "profile child", record, env.childPerson, env.at, 1, careChildExpected())
		if page := healthCarePage(t, env.st, env.ownerPerson); page.Current != nil {
			t.Errorf("the child practitioner observation was stored under the owner")
		}
	})

	t.Run("overview child with denied sibling", func(t *testing.T) {
		env := newChildCareEnv(t)
		env.p.SetData("/api/settings/practitioner", integrationRegistryChildID, careChildPractitionerBody)
		env.p.SetData("/api/benefits/dental-benefit", integrationRegistryChildID, taratest.Testdata(t, "dental-benefit.json"))
		env.p.SetData("/api/appointments", integrationRegistryChildID, taratest.Testdata(t, "appointments.json"))
		env.p.SetData("/api/referrals", integrationRegistryChildID, taratest.Testdata(t, "referrals.json"))
		env.p.SetData("/api/prescriptions", integrationRegistryChildID, taratest.Testdata(t, "prescriptions.json"))
		env.p.FailAlways(http.MethodGet, "/api/benefits/dental-benefit", http.StatusForbidden, "TOPSECRET")
		env.p.ResetRequests()

		overview := integrationTool(t, env.svc, "overview")
		result, subject, err := env.c.Run(context.Background(), integrationService, integrationRegistryChildID,
			tara.RunHooks{},
			func(ctx context.Context, op *tara.Op) (any, error) {
				return overview.Handler(ctx, op, json.RawMessage(`{}`))
			})
		if err != nil {
			t.Fatalf("overview as the child returned an error (code %q)", tara.CodeOf(err))
		}
		if subject.ID != integrationRegistryChildID {
			t.Fatalf("overview did not act as the child")
		}
		output, ok := result.(map[string]any)
		if !ok {
			t.Fatalf("overview did not return an object")
		}
		if !reflect.DeepEqual(output["practitioner"], taratest.DecodeJSON(t, careChildPractitionerOverviewWant)) {
			t.Errorf("overview practitioner does not match the expected projection")
		}
		if !reflect.DeepEqual(output["dental-benefit"], taratest.DecodeJSON(t, `{"error":"resource_denied"}`)) {
			t.Errorf("overview dental-benefit is not the resource_denied placeholder")
		}
		if got := requestCount(env.p, http.MethodGet, "/api/settings/practitioner"); got != 1 {
			t.Errorf("overview as the child made %d practitioner GET(s), want 1", got)
		}

		record := careHealthCurrent(t, "overview child", healthCarePage(t, env.st, env.childPerson))
		checkHealthCareRecord(t, "overview child", record, env.childPerson, env.at, 1, careChildExpected())
		if page := healthCarePage(t, env.st, env.ownerPerson); page.Current != nil {
			t.Errorf("the child practitioner observation was stored under the owner")
		}
	})
}

// TestMalformedPractitionerNoChange checks that a null, wrong-typed,
// incomplete or denied practitioner answer reports nothing and leaves a stored
// assignment untouched.
func TestMalformedPractitionerNoChange(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		wantErr tara.Code
	}{
		{name: "null result", body: `{"result":null}`, wantErr: tara.CodeUpstream},
		{name: "missing result", body: `{}`, wantErr: tara.CodeUpstream},
		{name: "array result", body: `{"result":[]}`, wantErr: tara.CodeUpstream},
		{
			name: "null practitioner code",
			body: `{"result":{"practitionerCode":null,"organizationRegCode":"12345678"}}`,
		},
		{
			name: "missing practitioner code",
			body: `{"result":{"practitionerName":"Doctor One","organizationRegCode":"12345678"}}`,
		},
		{
			name: "blank practitioner code",
			body: `{"result":{"practitionerCode":"  ","organizationRegCode":"12345678"}}`,
		},
		{
			name: "numeric practitioner code",
			body: `{"result":{"practitionerCode":5,"organizationRegCode":"12345678"}}`,
		},
		{
			name: "missing organization registration",
			body: `{"result":{"practitionerCode":"G1"}}`,
		},
		{
			name: "short organization registration",
			body: `{"result":{"practitionerCode":"G1","organizationRegCode":"1234567"}}`,
		},
		{
			name: "long organization registration",
			body: `{"result":{"practitionerCode":"G1","organizationRegCode":"123456789"}}`,
		},
		{
			name: "non-digit organization registration",
			body: `{"result":{"practitionerCode":"G1","organizationRegCode":"1234567x"}}`,
		},
		{
			name: "null organization registration",
			body: `{"result":{"practitionerCode":"G1","organizationRegCode":null}}`,
		},
		{
			name: "numeric organization registration",
			body: `{"result":{"practitionerCode":"G1","organizationRegCode":12345678}}`,
		},
		{
			name: "wrong-type practitioner name",
			body: `{"result":{"practitionerCode":"G1","practitionerName":5,"organizationRegCode":"12345678"}}`,
		},
		{
			name: "wrong-type practitioner list name",
			body: `{"result":{"practitionerCode":"G1","practitionerListName":5,"organizationRegCode":"12345678"}}`,
		},
		{
			name: "wrong-type organization name",
			body: `{"result":{"practitionerCode":"G1","organizationName":5,"organizationRegCode":"12345678"}}`,
		},
		{
			name: "wrong-type platform",
			body: `{"result":{"practitionerCode":"G1","organizationRegCode":"12345678","platform":"x"}}`,
		},
		{
			name: "wrong-type platform code",
			body: `{"result":{"practitionerCode":"G1","organizationRegCode":"12345678",` +
				`"platform":{"code":5,"url":"clinic.example"}}}`,
		},
		{
			name: "wrong-type platform name",
			body: `{"result":{"practitionerCode":"G1","organizationRegCode":"12345678",` +
				`"platform":{"name":5,"url":"clinic.example"}}}`,
		},
		{
			name: "wrong-type platform url",
			body: `{"result":{"practitionerCode":"G1","organizationRegCode":"12345678",` +
				`"platform":{"url":5}}}`,
		},
		{
			name: "platform url with credentials",
			body: `{"result":{"practitionerCode":"G1","organizationRegCode":"12345678",` +
				`"platform":{"url":"https://user:pass@clinic.example"}}}`,
		},
		{
			name: "platform url with ip literal",
			body: `{"result":{"practitionerCode":"G1","organizationRegCode":"12345678",` +
				`"platform":{"url":"https://127.0.0.1"}}}`,
		},
		{
			name: "duplicate practitioner code",
			body: `{"result":{"practitionerCode":"G1","organizationRegCode":"12345678",` +
				`"practitionerCode":"G2"}}`,
		},
		{
			name: "duplicate practice registration",
			body: `{"result":{"practitionerCode":"G1","organizationRegCode":"12345678",` +
				`"organizationRegCode":"00123456"}}`,
		},
		{
			name: "duplicate platform object",
			body: `{"result":{"practitionerCode":"G1","organizationRegCode":"12345678",` +
				`"platform":{"name":"A","url":"a.example"},` +
				`"platform":{"name":"B","url":"b.example"}}}`,
		},
		{
			name: "duplicate result key",
			body: `{"result":{"practitionerCode":"G1","organizationRegCode":"12345678"},` +
				`"result":{"practitionerCode":"G2","organizationRegCode":"00123456"}}`,
		},
		{
			name: "duplicate practitioner code after a large number",
			body: `{"result":{"metadata":1e400,"practitionerCode":"G1",` +
				`"organizationRegCode":"12345678","practitionerCode":"G2"}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("practitioner", 200, tc.body)
			fc.On("contact-details", 200, contactDetailsBody)
			fc.On("ehic", 200, ehicBody)
			rec := &careRecorder{Client: fc}
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			op.Client = rec
			got, err := callTool(t, op, "profile", "")
			if tc.wantErr != "" {
				if tara.CodeOf(err) != tc.wantErr {
					t.Fatalf("profile with %s gave code %q, want %q",
						tc.name, tara.CodeOf(err), tc.wantErr)
				}
				if got != nil {
					t.Errorf("profile with %s returned a result together with an error", tc.name)
				}
			} else if err != nil {
				t.Fatalf("profile with %s returned an error (code %q)", tc.name, tara.CodeOf(err))
			} else if got == nil {
				t.Errorf("profile with %s returned no result", tc.name)
			}
			if len(rec.reports) != 0 {
				t.Errorf("profile with %s reported %d care observation(s), want 0",
					tc.name, len(rec.reports))
			}
		})
	}

	t.Run("duplicate keys keep projection but report nothing", func(t *testing.T) {
		const duplicateBody = `{"result":{"metadata":1e400,"practitionerCode":"G1",` +
			`"organizationRegCode":"12345678","practitionerCode":"G2",` +
			`"platform":{"name":"Platform","url":"clinic.example"}}}`

		t.Run("profile", func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("practitioner", 200, duplicateBody)
			fc.On("contact-details", 200, contactDetailsBody)
			fc.On("ehic", 200, ehicBody)
			rec := &careRecorder{Client: fc}
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			op.Client = rec
			got, err := callTool(t, op, "profile", "")
			if err != nil {
				t.Fatalf("profile with duplicate keys returned an error (code %q)", tara.CodeOf(err))
			}
			output, ok := got.(map[string]any)
			if !ok {
				t.Fatalf("profile with duplicate keys did not return an object")
			}
			practitioner, ok := output["practitioner"].(map[string]any)
			if !ok {
				t.Fatalf("profile practitioner is not an object")
			}
			if practitioner["practitionerCode"] != "G2" {
				t.Errorf("profile practitioner code = %v, want the projected last value G2",
					practitioner["practitionerCode"])
			}
			if len(rec.reports) != 0 {
				t.Errorf("profile with duplicate keys reported %d care observation(s), want 0",
					len(rec.reports))
			}
		})

		t.Run("overview", func(t *testing.T) {
			fc := newToolClient(t)
			overviewOKBodies(fc)
			fc.On("practitioner", 200, duplicateBody)
			rec := &careRecorder{Client: fc}
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			op.Now = time.Date(2026, time.March, 15, 12, 0, 0, 0, time.UTC)
			op.Client = rec
			got, err := callTool(t, op, "overview", "")
			if err != nil {
				t.Fatalf("overview with duplicate keys returned an error (code %q)", tara.CodeOf(err))
			}
			output, ok := got.(map[string]any)
			if !ok {
				t.Fatalf("overview with duplicate keys did not return an object")
			}
			practitioner, ok := output["practitioner"].(map[string]any)
			if !ok {
				t.Fatalf("overview practitioner is not an object")
			}
			if practitioner["practitionerCode"] != "G2" {
				t.Errorf("overview practitioner code = %v, want the projected last value G2",
					practitioner["practitionerCode"])
			}
			if len(rec.reports) != 0 {
				t.Errorf("overview with duplicate keys reported %d care observation(s), want 0",
					len(rec.reports))
			}
		})
	})

	t.Run("denial reports no observation", func(t *testing.T) {
		fc := newToolClient(t)
		fc.On("practitioner", 404, "TOPSECRET")
		fc.On("contact-details", 200, contactDetailsBody)
		fc.On("ehic", 200, ehicBody)
		rec := &careRecorder{Client: fc}
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		op.Client = rec
		got, err := callTool(t, op, "profile", "")
		if err != nil {
			t.Fatalf("profile with a denied practitioner returned an error (code %q)", tara.CodeOf(err))
		}
		output, ok := got.(map[string]any)
		if !ok {
			t.Fatalf("profile with a denied practitioner did not return an object")
		}
		if !reflect.DeepEqual(output["practitioner"], taratest.DecodeJSON(t, `{"error":"resource_denied"}`)) {
			t.Errorf("profile practitioner is not the resource_denied placeholder")
		}
		if len(rec.reports) != 0 {
			t.Errorf("a denied practitioner reported %d care observation(s), want 0", len(rec.reports))
		}
	})

	t.Run("stored assignment unchanged by malformed practitioner", func(t *testing.T) {
		env := newChildCareEnv(t)
		env.p.SetData("/api/settings/practitioner", integrationRegistryPrincipalID, careChildPractitionerBody)
		env.p.SetData("/api/settings/contact-details", integrationRegistryPrincipalID, taratest.Testdata(t, "contact-details.json"))
		env.p.SetData("/api/settings/european-health-insurance-card", integrationRegistryPrincipalID, taratest.Testdata(t, "ehic.json"))
		env.p.ResetRequests()

		profile := integrationTool(t, env.svc, "profile")
		runProfile := func() error {
			_, _, err := env.c.Run(context.Background(), integrationService, "", tara.RunHooks{},
				func(ctx context.Context, op *tara.Op) (any, error) {
					return profile.Handler(ctx, op, json.RawMessage(`{}`))
				})
			return err
		}
		if err := runProfile(); err != nil {
			t.Fatalf("profile returned an error (code %q)", tara.CodeOf(err))
		}
		before := careHealthCurrent(t, "valid observation", healthCarePage(t, env.st, env.ownerPerson))
		checkHealthCareRecord(t, "valid observation", before, env.ownerPerson, env.at, 1, careChildExpected())

		env.p.Clock.Advance(time.Minute)
		env.p.SetData("/api/settings/practitioner", integrationRegistryPrincipalID,
			`{"result":{"practitionerCode":null,"organizationRegCode":"12345678"}}`)
		if err := runProfile(); err != nil {
			t.Fatalf("profile with a malformed practitioner returned an error (code %q)", tara.CodeOf(err))
		}
		after := careHealthCurrent(t, "malformed observation", healthCarePage(t, env.st, env.ownerPerson))
		requireSameCareRecord(t, "malformed practitioner", before, after)
	})

	t.Run("stored assignment unchanged by denial", func(t *testing.T) {
		env := newChildCareEnv(t)
		env.p.SetData("/api/settings/practitioner", integrationRegistryPrincipalID, careChildPractitionerBody)
		env.p.SetData("/api/settings/contact-details", integrationRegistryPrincipalID, taratest.Testdata(t, "contact-details.json"))
		env.p.SetData("/api/settings/european-health-insurance-card", integrationRegistryPrincipalID, taratest.Testdata(t, "ehic.json"))
		env.p.ResetRequests()

		profile := integrationTool(t, env.svc, "profile")
		runProfile := func() error {
			_, _, err := env.c.Run(context.Background(), integrationService, "", tara.RunHooks{},
				func(ctx context.Context, op *tara.Op) (any, error) {
					return profile.Handler(ctx, op, json.RawMessage(`{}`))
				})
			return err
		}
		if err := runProfile(); err != nil {
			t.Fatalf("profile returned an error (code %q)", tara.CodeOf(err))
		}
		before := careHealthCurrent(t, "valid observation", healthCarePage(t, env.st, env.ownerPerson))
		checkHealthCareRecord(t, "valid observation", before, env.ownerPerson, env.at, 1, careChildExpected())

		env.p.Clock.Advance(time.Minute)
		env.p.FailAlways(http.MethodGet, "/api/settings/practitioner", http.StatusNotFound, "TOPSECRET")
		if err := runProfile(); err != nil {
			t.Fatalf("profile with a denied practitioner returned an error (code %q)", tara.CodeOf(err))
		}
		after := careHealthCurrent(t, "denied practitioner", healthCarePage(t, env.st, env.ownerPerson))
		requireSameCareRecord(t, "denied practitioner", before, after)
	})

	t.Run("stored assignment unchanged by ambiguous practitioner", func(t *testing.T) {
		env := newChildCareEnv(t)
		env.p.SetData("/api/settings/practitioner", integrationRegistryPrincipalID, careChildPractitionerBody)
		env.p.SetData("/api/settings/contact-details", integrationRegistryPrincipalID, taratest.Testdata(t, "contact-details.json"))
		env.p.SetData("/api/settings/european-health-insurance-card", integrationRegistryPrincipalID, ehicBody)
		env.p.ResetRequests()

		profile := integrationTool(t, env.svc, "profile")
		runProfile := func() error {
			_, _, err := env.c.Run(context.Background(), integrationService, "", tara.RunHooks{},
				func(ctx context.Context, op *tara.Op) (any, error) {
					return profile.Handler(ctx, op, json.RawMessage(`{}`))
				})
			return err
		}
		if err := runProfile(); err != nil {
			t.Fatalf("profile returned an error (code %q)", tara.CodeOf(err))
		}
		before := careHealthCurrent(t, "valid observation", healthCarePage(t, env.st, env.ownerPerson))
		checkHealthCareRecord(t, "valid observation", before, env.ownerPerson, env.at, 1, careChildExpected())

		env.p.Clock.Advance(time.Minute)
		env.p.SetData("/api/settings/practitioner", integrationRegistryPrincipalID,
			`{"result":{"practitionerCode":"G1","organizationName":"Clinic One",`+
				`"practitionerName":"Doctor One","practitionerListName":"List One",`+
				`"organizationRegCode":"00123456","practitionerCode":"G2"}}`)
		if err := runProfile(); err != nil {
			t.Fatalf("profile with an ambiguous practitioner returned an error (code %q)", tara.CodeOf(err))
		}
		after := careHealthCurrent(t, "ambiguous observation", healthCarePage(t, env.st, env.ownerPerson))
		requireSameCareRecord(t, "ambiguous practitioner", before, after)
	})

	t.Run("ReadCare refuses malformed answers", func(t *testing.T) {
		cases := []struct{ name, body string }{
			{"null result", `{"result":null}`},
			{"missing result", `{}`},
			{"incomplete", `{"result":{"practitionerCode":"G1"}}`},
			{"wrong type", `{"result":{"practitionerCode":5,"organizationRegCode":"12345678"}}`},
			{"duplicate keys", `{"result":{"practitionerCode":"G1","organizationRegCode":"12345678",` +
				`"practitionerCode":"G2"}}`},
			{"duplicate keys after a large number", `{"result":{"metadata":1e400,` +
				`"practitionerCode":"G1","organizationRegCode":"12345678",` +
				`"practitionerCode":"G2"}}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fc := newToolClient(t)
				fc.On("practitioner", 200, tc.body)
				op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
				data, err := newTestService().ReadCare(context.Background(), op)
				if tara.CodeOf(err) != tara.CodeUpstream {
					t.Fatalf("ReadCare on malformed data gave code %q, want %q",
						tara.CodeOf(err), tara.CodeUpstream)
				}
				if data != (tara.CareData{}) {
					t.Errorf("ReadCare returned data together with an error")
				}
			})
		}
	})
}

// TestCareReadOneGET checks that ReadCare fetches only the practitioner of the
// verified child with the endpoint path, media type and subject header.
func TestCareReadOneGET(t *testing.T) {
	c, p, svc, _ := newRegistryIntegrationCore(t)
	completeRegistryLogin(t, c, p)
	fakeportal.Eventually(t, func() bool {
		actors, err := c.Actors(integrationService)
		return err == nil && len(actors) == 2
	})
	p.SetData("/api/settings/practitioner", integrationRegistryChildID, careChildPractitionerBody)
	p.ResetRequests()

	var got tara.CareData
	var gotErr error
	var around []fakeportal.Recorded
	_, subject, err := c.Run(context.Background(), integrationService, integrationRegistryChildID,
		tara.RunHooks{},
		func(ctx context.Context, op *tara.Op) (any, error) {
			before := len(p.Requests())
			got, gotErr = svc.ReadCare(ctx, op)
			requests := p.Requests()
			around = append([]fakeportal.Recorded(nil), requests[before:]...)
			return got, gotErr
		})
	if err != nil {
		t.Fatalf("the ReadCare operation returned an error (code %q)", tara.CodeOf(err))
	}
	if gotErr != nil {
		t.Fatalf("ReadCare returned an error (code %q)", tara.CodeOf(gotErr))
	}
	if subject.ID != integrationRegistryChildID {
		t.Fatalf("the ReadCare operation did not act as the child")
	}
	requireCareFields(t, "ReadCare child observation", got, careChildExpected())

	if len(around) != 1 {
		t.Fatalf("ReadCare made %d request(s), want exactly 1", len(around))
	}
	rec := around[0]
	if rec.Path != "/api/settings/practitioner" {
		t.Errorf("ReadCare request path = %q, want %q", rec.Path, "/api/settings/practitioner")
	}
	if rec.Method != http.MethodGet {
		t.Errorf("ReadCare practitioner method = %q, want GET", rec.Method)
	}
	if rec.Header.Get("Accept") != acceptPractitioner {
		t.Errorf("ReadCare practitioner Accept = %q, want %q",
			rec.Header.Get("Accept"), acceptPractitioner)
	}
	if rec.Header.Get(personalCodeHeader) != integrationRegistryChildID {
		t.Errorf("ReadCare did not carry the code of the verified child")
	}
	if rec.RawQuery != "" {
		t.Errorf("ReadCare sent a query, want none")
	}
}

// refusalHealthEnv is one health core whose service is enabled, with the
// portal and store kept so the test can close them and read the refusal table
// directly from the store file.
type refusalHealthEnv struct {
	c           *tara.Core
	p           *fakeportal.Portal
	svc         *Service
	st          *store.Store
	dir         string
	logs        *logCapture
	ownerPerson int64
	childPerson int64
	at          int64
}

// newRefusalHealthEnv builds the registry-backed health core without logging
// in, so the test can script the portal before the connect care pass runs.
func newRefusalHealthEnv(t *testing.T, withChild bool, uncapped ...bool) *refusalHealthEnv {
	t.Helper()
	p := fakeportal.New(t)
	p.AddPerson(integrationRegistryPrincipalID, integrationRegistryPrincipalName)
	if withChild {
		p.AddPerson(integrationRegistryChildID, integrationRegistryChildName)
		p.AddChild(integrationRegistryPrincipalID, integrationRegistryChildID)
	}
	p.SetTTL(48 * time.Hour)

	dir := filepath.Join(t.TempDir(), "state")
	st := storetest.Open(t, dir)
	t.Cleanup(func() { st.Close() })

	svc := New(Options{Origin: p.URL})
	logs := &logCapture{}
	refusalPolicy := svc.Manifest().Policy
	if len(uncapped) > 0 && uncapped[0] {
		// The late-refusal fixture advances past the production 12 h GovSSO cap.
		refusalPolicy = uncappedTestPolicy(refusalPolicy)
	}
	c, err := tara.New(tara.Options{
		Store:      st,
		Services:   []tara.Service{svc},
		Clock:      p.Clock,
		Transport:  p.Transport(),
		TARABase:   p.TARAURL,
		GovSSOHost: "govsso.test",
		Policies:   map[string]tara.Policy{svc.Name(): refusalPolicy},
		Logger:     slog.New(logs),
	})
	if err != nil {
		t.Fatalf("tara.New returned an error")
	}
	if err := c.Start(); err != nil {
		t.Fatalf("Start returned an error")
	}
	t.Cleanup(c.Close)
	if err := c.Enable(integrationService, "admin"); err != nil {
		t.Fatalf("Enable returned an error")
	}
	return &refusalHealthEnv{c: c, p: p, svc: svc, st: st, dir: dir, logs: logs}
}

// login walks the owner's QR login to the end and resolves the registry
// references the refusal assertions use.
func (e *refusalHealthEnv) login(t *testing.T) {
	t.Helper()
	completeRegistryLogin(t, e.c, e.p)
	e.at = e.p.Clock.Now().Unix()
	owner, err := e.st.KnownIdentity(integrationRegistryPrincipalID)
	if err != nil {
		t.Fatalf("the registry holds no identity for the owner")
	}
	e.ownerPerson = owner.PersonID
	if child, err := e.st.KnownIdentity(integrationRegistryChildID); err == nil {
		e.childPerson = child.PersonID
	}
}

// healthRefusalRow is one stored practitioner refusal without identity text.
type healthRefusalRow struct {
	Owner, Person, At int64
}

// readHealthRefusalRows closes the core and store and reads the refusal table
// directly from the database file.
func readHealthRefusalRows(t *testing.T, env *refusalHealthEnv) []healthRefusalRow {
	t.Helper()
	env.c.Close()
	if err := env.st.Close(); err != nil {
		t.Fatalf("closing the store returned an error")
	}
	db, err := sql.Open("sqlite", filepath.Join(env.dir, "broker.db"))
	if err != nil {
		t.Fatalf("opening the store file returned an error")
	}
	defer db.Close()
	rows, err := db.Query(`SELECT owner_id, person_id, refused_at FROM practitioner_refusals
		ORDER BY owner_id, person_id`)
	if err != nil {
		t.Fatalf("reading practitioner refusals failed")
	}
	defer rows.Close()
	var out []healthRefusalRow
	for rows.Next() {
		var r healthRefusalRow
		if err := rows.Scan(&r.Owner, &r.Person, &r.At); err != nil {
			t.Fatalf("scanning a practitioner refusal failed")
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("reading practitioner refusals failed")
	}
	return out
}

// runHealthToolAs runs one health tool as actorID and returns the result.
func runHealthToolAs(t *testing.T, env *refusalHealthEnv, toolName, actorID string) (any, error) {
	t.Helper()
	tool := integrationTool(t, env.svc, toolName)
	var result any
	_, _, err := env.c.Run(context.Background(), integrationService, actorID, tara.RunHooks{},
		func(ctx context.Context, op *tara.Op) (any, error) {
			var herr error
			result, herr = tool.Handler(ctx, op, json.RawMessage(`{}`))
			return result, herr
		})
	return result, err
}

// TestOnlyPractitionerDenied checks that a confirmed refusal of the
// practitioner part alone records exactly one refusal row at the injected
// clock time in the profile, overview and background GET paths, with one
// session check per operation.
func TestOnlyPractitionerDenied(t *testing.T) {
	resourceDeniedWant := `{"error":"resource_denied"}`

	t.Run("profile", func(t *testing.T) {
		env := newRefusalHealthEnv(t, false)
		env.login(t)
		env.p.FailAlways(http.MethodGet, "/api/settings/practitioner", http.StatusForbidden, "TOPSECRET")
		env.p.SetData("/api/settings/contact-details", integrationRegistryPrincipalID, taratest.Testdata(t, "contact-details.json"))
		env.p.SetData("/api/settings/european-health-insurance-card", integrationRegistryPrincipalID, taratest.Testdata(t, "ehic.json"))
		env.p.ResetRequests()
		at := env.p.Clock.Now().Unix()

		result, err := runHealthToolAs(t, env, "profile", "")
		if err != nil {
			t.Fatalf("profile with a denied practitioner returned an error (code %q)", tara.CodeOf(err))
		}
		output, ok := result.(map[string]any)
		if !ok {
			t.Fatal("profile did not return an object")
		}
		if !reflect.DeepEqual(output["practitioner"], taratest.DecodeJSON(t, resourceDeniedWant)) {
			t.Error("profile practitioner is not the resource_denied placeholder")
		}
		if got := requestCount(env.p, http.MethodGet, "/api/settings/practitioner"); got != 1 {
			t.Errorf("profile made %d practitioner GET(s), want 1", got)
		}
		if got := requestCount(env.p, http.MethodGet, "/sso/token-info"); got != 1 {
			t.Errorf("the refusal decision made %d session check(s), want 1", got)
		}
		if page := healthCarePage(t, env.st, env.ownerPerson); page.Current != nil {
			t.Error("a denied practitioner stored a care assignment")
		}
		rows := readHealthRefusalRows(t, env)
		if len(rows) != 1 {
			t.Fatalf("profile stored %d refusal row(s), want 1", len(rows))
		}
		if rows[0].Owner != env.ownerPerson || rows[0].Person != env.ownerPerson || rows[0].At != at {
			t.Fatalf("profile refusal row is not the owner pair at the injected time")
		}
	})

	t.Run("overview", func(t *testing.T) {
		env := newRefusalHealthEnv(t, false)
		env.login(t)
		env.p.FailAlways(http.MethodGet, "/api/settings/practitioner", http.StatusForbidden, "TOPSECRET")
		env.p.SetData("/api/benefits/dental-benefit", integrationRegistryPrincipalID, taratest.Testdata(t, "dental-benefit.json"))
		env.p.SetData("/api/appointments", integrationRegistryPrincipalID, taratest.Testdata(t, "appointments.json"))
		env.p.SetData("/api/referrals", integrationRegistryPrincipalID, taratest.Testdata(t, "referrals.json"))
		env.p.SetData("/api/prescriptions", integrationRegistryPrincipalID, taratest.Testdata(t, "prescriptions.json"))
		env.p.ResetRequests()
		at := env.p.Clock.Now().Unix()

		result, err := runHealthToolAs(t, env, "overview", "")
		if err != nil {
			t.Fatalf("overview with a denied practitioner returned an error (code %q)", tara.CodeOf(err))
		}
		output, ok := result.(map[string]any)
		if !ok {
			t.Fatal("overview did not return an object")
		}
		if !reflect.DeepEqual(output["practitioner"], taratest.DecodeJSON(t, resourceDeniedWant)) {
			t.Error("overview practitioner is not the resource_denied placeholder")
		}
		if got := requestCount(env.p, http.MethodGet, "/api/settings/practitioner"); got != 1 {
			t.Errorf("overview made %d practitioner GET(s), want 1", got)
		}
		if got := requestCount(env.p, http.MethodGet, "/sso/token-info"); got != 1 {
			t.Errorf("the refusal decision made %d session check(s), want 1", got)
		}
		if page := healthCarePage(t, env.st, env.ownerPerson); page.Current != nil {
			t.Error("a denied practitioner stored a care assignment")
		}
		rows := readHealthRefusalRows(t, env)
		if len(rows) != 1 {
			t.Fatalf("overview stored %d refusal row(s), want 1", len(rows))
		}
		if rows[0].Owner != env.ownerPerson || rows[0].Person != env.ownerPerson || rows[0].At != at {
			t.Fatalf("overview refusal row is not the owner pair at the injected time")
		}
	})

	t.Run("background GET", func(t *testing.T) {
		env := newRefusalHealthEnv(t, false)
		env.p.FailAlways(http.MethodGet, "/api/settings/practitioner", http.StatusForbidden, "TOPSECRET")
		env.login(t)
		if got := requestCount(env.p, http.MethodGet, "/api/settings/practitioner"); got != 1 {
			t.Fatalf("the connect care pass made %d practitioner GET(s), want 1", got)
		}
		if page := healthCarePage(t, env.st, env.ownerPerson); page.Current != nil {
			t.Error("a denied background GET stored a care assignment")
		}
		// The refusal is written after the GET that login waits for; wait for the
		// care pass's audit row before closing the core and reading the store file.
		waitHealthCareAudits(t, env.st, 1)
		rows := readHealthRefusalRows(t, env)
		if len(rows) != 1 {
			t.Fatalf("the background GET stored %d refusal row(s), want 1", len(rows))
		}
		if rows[0].Owner != env.ownerPerson || rows[0].Person != env.ownerPerson || rows[0].At != env.at {
			t.Fatalf("background refusal row is not the owner pair at the injected time")
		}
	})
}

// TestSiblingDeniedStillReportsGP checks that a denied sibling part of profile
// or overview keeps the practitioner observation and never records a
// practitioner refusal.
func TestSiblingDeniedStillReportsGP(t *testing.T) {
	t.Run("control: a denied practitioner records one refusal", func(t *testing.T) {
		env := newRefusalHealthEnv(t, false)
		env.login(t)
		env.p.FailAlways(http.MethodGet, "/api/settings/practitioner", http.StatusForbidden, "TOPSECRET")
		env.p.SetData("/api/settings/contact-details", integrationRegistryPrincipalID, taratest.Testdata(t, "contact-details.json"))
		env.p.SetData("/api/settings/european-health-insurance-card", integrationRegistryPrincipalID, taratest.Testdata(t, "ehic.json"))
		env.p.ResetRequests()
		at := env.p.Clock.Now().Unix()
		if _, err := runHealthToolAs(t, env, "profile", ""); err != nil {
			t.Fatalf("control profile returned an error (code %q)", tara.CodeOf(err))
		}
		rows := readHealthRefusalRows(t, env)
		if len(rows) != 1 || rows[0].Owner != env.ownerPerson ||
			rows[0].Person != env.ownerPerson || rows[0].At != at {
			t.Fatalf("the control denial stored %d refusal row(s), want one owner row at the injected time", len(rows))
		}
	})

	t.Run("profile with denied ehic", func(t *testing.T) {
		env := newRefusalHealthEnv(t, false)
		env.login(t)
		env.p.SetData("/api/settings/practitioner", integrationRegistryPrincipalID, careChildPractitionerBody)
		env.p.SetData("/api/settings/contact-details", integrationRegistryPrincipalID, taratest.Testdata(t, "contact-details.json"))
		env.p.FailAlways(http.MethodGet, "/api/settings/european-health-insurance-card", http.StatusForbidden, "TOPSECRET")
		env.p.ResetRequests()
		at := env.p.Clock.Now().Unix()

		result, err := runHealthToolAs(t, env, "profile", "")
		if err != nil {
			t.Fatalf("profile with a denied sibling returned an error (code %q)", tara.CodeOf(err))
		}
		output, ok := result.(map[string]any)
		if !ok {
			t.Fatal("profile did not return an object")
		}
		if !reflect.DeepEqual(output["ehic"], taratest.DecodeJSON(t, `{"error":"resource_denied"}`)) {
			t.Error("profile ehic is not the resource_denied placeholder")
		}
		requireCarePractitionerProjection(t, "profile with a denied sibling", output, careChildExpected())
		record := careHealthCurrent(t, "sibling denied", healthCarePage(t, env.st, env.ownerPerson))
		checkHealthCareRecord(t, "sibling denied", record, env.ownerPerson, at, 1, careChildExpected())
		if rows := readHealthRefusalRows(t, env); len(rows) != 0 {
			t.Fatalf("a denied sibling stored %d refusal row(s), want 0", len(rows))
		}
	})

	t.Run("overview with denied sibling", func(t *testing.T) {
		env := newRefusalHealthEnv(t, false)
		env.login(t)
		env.p.SetData("/api/settings/practitioner", integrationRegistryPrincipalID, careChildPractitionerBody)
		env.p.SetData("/api/benefits/dental-benefit", integrationRegistryPrincipalID, taratest.Testdata(t, "dental-benefit.json"))
		env.p.SetData("/api/appointments", integrationRegistryPrincipalID, taratest.Testdata(t, "appointments.json"))
		env.p.SetData("/api/referrals", integrationRegistryPrincipalID, taratest.Testdata(t, "referrals.json"))
		env.p.SetData("/api/prescriptions", integrationRegistryPrincipalID, taratest.Testdata(t, "prescriptions.json"))
		env.p.FailAlways(http.MethodGet, "/api/benefits/dental-benefit", http.StatusForbidden, "TOPSECRET")
		env.p.ResetRequests()
		at := env.p.Clock.Now().Unix()

		result, err := runHealthToolAs(t, env, "overview", "")
		if err != nil {
			t.Fatalf("overview with a denied sibling returned an error (code %q)", tara.CodeOf(err))
		}
		output, ok := result.(map[string]any)
		if !ok {
			t.Fatal("overview did not return an object")
		}
		if !reflect.DeepEqual(output["dental-benefit"], taratest.DecodeJSON(t, `{"error":"resource_denied"}`)) {
			t.Error("overview dental-benefit is not the resource_denied placeholder")
		}
		requireCarePractitionerProjection(t, "overview with a denied sibling", output, careChildExpected())
		record := careHealthCurrent(t, "sibling denied", healthCarePage(t, env.st, env.ownerPerson))
		checkHealthCareRecord(t, "sibling denied", record, env.ownerPerson, at, 1, careChildExpected())
		if rows := readHealthRefusalRows(t, env); len(rows) != 0 {
			t.Fatalf("a denied sibling stored %d refusal row(s), want 0", len(rows))
		}
	})
}

// TestNoFallbackOnExpiry checks that no refusal is stored for a dead session,
// a failed session check, an ambiguous or malformed practitioner answer, or a
// failed child switch.
func TestNoFallbackOnExpiry(t *testing.T) {
	t.Run("control: live denial records one refusal", func(t *testing.T) {
		env := newRefusalHealthEnv(t, false)
		env.login(t)
		env.p.FailAlways(http.MethodGet, "/api/settings/practitioner", http.StatusForbidden, "TOPSECRET")
		env.p.SetData("/api/settings/contact-details", integrationRegistryPrincipalID, taratest.Testdata(t, "contact-details.json"))
		env.p.SetData("/api/settings/european-health-insurance-card", integrationRegistryPrincipalID, taratest.Testdata(t, "ehic.json"))
		env.p.ResetRequests()
		if _, err := runHealthToolAs(t, env, "profile", ""); err != nil {
			t.Fatalf("control profile returned an error (code %q)", tara.CodeOf(err))
		}
		if rows := readHealthRefusalRows(t, env); len(rows) != 1 {
			t.Fatalf("the control denial stored %d refusal row(s), want 1", len(rows))
		}
	})

	t.Run("raw 404 profile", func(t *testing.T) {
		env := newRefusalHealthEnv(t, false)
		env.login(t)
		env.p.FailAlways(http.MethodGet, "/api/settings/practitioner", http.StatusNotFound, "TOPSECRET")
		env.p.SetData("/api/settings/contact-details", integrationRegistryPrincipalID, taratest.Testdata(t, "contact-details.json"))
		env.p.SetData("/api/settings/european-health-insurance-card", integrationRegistryPrincipalID, taratest.Testdata(t, "ehic.json"))
		env.p.ResetRequests()
		result, err := runHealthToolAs(t, env, "profile", "")
		if err != nil {
			t.Fatalf("profile with a raw 404 practitioner returned an error (code %q)", tara.CodeOf(err))
		}
		output, ok := result.(map[string]any)
		if !ok {
			t.Fatal("profile did not return an object")
		}
		if !reflect.DeepEqual(output["practitioner"], taratest.DecodeJSON(t, `{"error":"resource_denied"}`)) {
			t.Error("profile practitioner is not the resource_denied placeholder")
		}
		if got := requestCount(env.p, http.MethodGet, "/sso/token-info"); got != 0 {
			t.Errorf("a raw 404 made %d session check(s), want 0", got)
		}
		if rows := readHealthRefusalRows(t, env); len(rows) != 0 {
			t.Fatalf("a raw 404 stored %d refusal row(s), want 0", len(rows))
		}
	})

	t.Run("raw 404 background", func(t *testing.T) {
		env := newRefusalHealthEnv(t, false)
		env.p.FailAlways(http.MethodGet, "/api/settings/practitioner", http.StatusNotFound, "TOPSECRET")
		env.login(t)
		if got := requestCount(env.p, http.MethodGet, "/api/settings/practitioner"); got != 1 {
			t.Fatalf("the connect care pass made %d practitioner GET(s), want 1", got)
		}
		if got := requestCount(env.p, http.MethodGet, "/sso/token-info"); got != 1 {
			t.Errorf("a raw 404 background refusal made %d session check(s), want the single login check", got)
		}
		if rows := readHealthRefusalRows(t, env); len(rows) != 0 {
			t.Fatalf("a raw 404 stored %d refusal row(s), want 0", len(rows))
		}
	})

	t.Run("late refusal after disable", func(t *testing.T) {
		env := newRefusalHealthEnv(t, false, true)
		env.login(t)
		waitHealthCareAudits(t, env.st, 1)
		env.logs.reset()
		env.p.FailAlways(http.MethodGet, "/api/settings/practitioner", http.StatusForbidden, "TOPSECRET")
		release := env.p.Hold(http.MethodGet, "/api/settings/practitioner")
		defer release()
		env.p.ResetRequests()
		env.p.Clock.Advance(24*time.Hour + time.Second)
		env.p.WaitRequest(t, http.MethodGet, "/api/settings/practitioner")
		if err := env.c.Disable(integrationService, "admin"); err != nil {
			release()
			t.Fatalf("Disable returned an error")
		}
		release()
		fakeportal.Eventually(t, func() bool {
			return len(env.logs.messages("care check failed")) >= 1
		})
		recs := env.logs.messages("care check failed")
		last := recs[len(recs)-1]
		code, ok := last.Attrs["code"]
		if !ok || code.String() != string(tara.CodeNotConnected) {
			t.Fatalf("the late refusal was logged with code %q, want %q", code.String(), tara.CodeNotConnected)
		}
		if got := requestCount(env.p, http.MethodGet, "/sso/token-info"); got != 0 {
			t.Errorf("a late refusal after disable made %d session check(s), want 0", got)
		}
		if rows := readHealthRefusalRows(t, env); len(rows) != 0 {
			t.Fatalf("a late refusal after disable stored %d refusal row(s), want 0", len(rows))
		}
	})

	t.Run("dead session", func(t *testing.T) {
		env := newRefusalHealthEnv(t, false)
		env.login(t)
		env.p.FailAlways(http.MethodGet, "/api/settings/practitioner", http.StatusUnauthorized, "TOPSECRET")
		env.p.FailAlways(http.MethodGet, "/sso/token-info", http.StatusUnauthorized, "")
		env.p.ResetRequests()
		_, err := runHealthToolAs(t, env, "profile", "")
		if err == nil || err.Error() != "not_connected: session expired" {
			t.Fatalf("profile on a dead session gave %v, want the expired-session error", err)
		}
		status, serr := env.c.Status(integrationService)
		if serr != nil {
			t.Fatalf("Status returned an error")
		}
		if status.State != tara.StateNotConnected {
			t.Errorf("after a dead refusal the service state is %q, want %q", status.State, tara.StateNotConnected)
		}
		if page := healthCarePage(t, env.st, env.ownerPerson); page.Current != nil {
			t.Error("a dead session stored a care assignment")
		}
		if rows := readHealthRefusalRows(t, env); len(rows) != 0 {
			t.Fatalf("a dead session stored %d refusal row(s), want 0", len(rows))
		}
	})

	t.Run("failed session check", func(t *testing.T) {
		env := newRefusalHealthEnv(t, false)
		env.login(t)
		env.p.FailAlways(http.MethodGet, "/api/settings/practitioner", http.StatusForbidden, "TOPSECRET")
		env.p.FailAlways(http.MethodGet, "/sso/token-info", http.StatusInternalServerError, "")
		env.p.ResetRequests()
		_, err := runHealthToolAs(t, env, "profile", "")
		if err == nil || err.Error() != "upstream_failure: could not check the session" {
			t.Fatalf("profile with a failed session check gave %v, want the failed-check error", err)
		}
		if rows := readHealthRefusalRows(t, env); len(rows) != 0 {
			t.Fatalf("a failed session check stored %d refusal row(s), want 0", len(rows))
		}
	})

	t.Run("ambiguous answer", func(t *testing.T) {
		env := newRefusalHealthEnv(t, false)
		env.login(t)
		env.p.SetData("/api/settings/practitioner", integrationRegistryPrincipalID,
			`{"result":{"practitionerCode":"G1","organizationName":"Clinic One",`+
				`"practitionerName":"Doctor One","practitionerListName":"List One",`+
				`"organizationRegCode":"00123456","practitionerCode":"G2"}}`)
		env.p.SetData("/api/settings/contact-details", integrationRegistryPrincipalID, taratest.Testdata(t, "contact-details.json"))
		env.p.SetData("/api/settings/european-health-insurance-card", integrationRegistryPrincipalID, taratest.Testdata(t, "ehic.json"))
		env.p.ResetRequests()
		if _, err := runHealthToolAs(t, env, "profile", ""); err != nil {
			t.Fatalf("profile with an ambiguous practitioner returned an error (code %q)", tara.CodeOf(err))
		}
		if page := healthCarePage(t, env.st, env.ownerPerson); page.Current != nil {
			t.Error("an ambiguous answer stored a care assignment")
		}
		if rows := readHealthRefusalRows(t, env); len(rows) != 0 {
			t.Fatalf("an ambiguous answer stored %d refusal row(s), want 0", len(rows))
		}
	})

	t.Run("malformed answer", func(t *testing.T) {
		env := newRefusalHealthEnv(t, false)
		env.login(t)
		env.p.SetData("/api/settings/practitioner", integrationRegistryPrincipalID,
			`{"result":{"practitionerCode":null,"organizationRegCode":"12345678"}}`)
		env.p.SetData("/api/settings/contact-details", integrationRegistryPrincipalID, taratest.Testdata(t, "contact-details.json"))
		env.p.SetData("/api/settings/european-health-insurance-card", integrationRegistryPrincipalID, taratest.Testdata(t, "ehic.json"))
		env.p.ResetRequests()
		if _, err := runHealthToolAs(t, env, "profile", ""); err != nil {
			t.Fatalf("profile with a malformed practitioner returned an error (code %q)", tara.CodeOf(err))
		}
		if page := healthCarePage(t, env.st, env.ownerPerson); page.Current != nil {
			t.Error("a malformed answer stored a care assignment")
		}
		if rows := readHealthRefusalRows(t, env); len(rows) != 0 {
			t.Fatalf("a malformed answer stored %d refusal row(s), want 0", len(rows))
		}
	})

	t.Run("switch failure", func(t *testing.T) {
		env := newRefusalHealthEnv(t, true)
		env.login(t)
		if _, _, err := env.c.Run(context.Background(), integrationService, "", tara.RunHooks{},
			func(context.Context, *tara.Op) (any, error) { return "ok", nil }); err != nil {
			t.Fatalf("resetting the session to the owner returned code %q", tara.CodeOf(err))
		}
		env.p.FailAlways(http.MethodPut, "/api/auth/current-user", http.StatusNotFound, "TOPSECRET")
		env.p.ResetRequests()
		_, err := runHealthToolAs(t, env, "profile", integrationRegistryChildID)
		if tara.CodeOf(err) != tara.CodeActorRefused {
			t.Fatalf("profile as child on a refused switch gave code %q, want %q", tara.CodeOf(err), tara.CodeActorRefused)
		}
		if got := requestCount(env.p, http.MethodGet, "/api/settings/practitioner"); got != 0 {
			t.Fatalf("a failed switch made %d practitioner GET(s), want 0", got)
		}
		if rows := readHealthRefusalRows(t, env); len(rows) != 0 {
			t.Fatalf("a failed switch stored %d refusal row(s), want 0", len(rows))
		}
	})
}

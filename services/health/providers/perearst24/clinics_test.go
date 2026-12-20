package perearst24

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
)

type clinicTypeView struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type clinicView struct {
	ID    string           `json:"id"`
	Name  string           `json:"name"`
	Open  bool             `json:"open"`
	Types []clinicTypeView `json:"types"`
}

type clinicsView struct {
	Items      []clinicView `json:"items"`
	Total      int          `json:"total"`
	Offset     int          `json:"offset"`
	Complete   bool         `json:"complete"`
	NextOffset *int         `json:"next_offset"`
}

func callClinics(t *testing.T, svc *Service, c tara.Client, subject tara.Actor, args string) (any, error) {
	t.Helper()
	tool := findServiceTool(t, svc, "clinics")
	return tool.Handler(context.Background(), toolOp(c, subject), json.RawMessage(args))
}

func decodeClinicsResult(t *testing.T, got any) (clinicsView, string) {
	t.Helper()
	rawJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatal("clinics result is not JSON")
	}
	var out clinicsView
	if err := json.Unmarshal(rawJSON, &out); err != nil {
		t.Fatal("clinics result has the wrong shape")
	}
	return out, string(rawJSON)
}

// TestClinicsUsePersonID checks that the clinics tool performs the fresh self
// check, queries clinics with loggedInUser.personId rather than loggedInUser.id
// and locale et, joins the type labels and projects only member clinics.
func TestClinicsUsePersonID(t *testing.T) {
	svc := newService(fakePortalOrigin)
	owner := ownerToolSubject()

	c := scriptedResponses(t,
		parsedOK(fixtureConfig(t, "self")),
		parsedOK(fakeClinicsFixture(t, "clinics")),
		parsedOK(fakeClinicsFixture(t, "types")),
	)
	got, err := callClinics(t, svc, c, owner, `{}`)
	if err != nil {
		t.Fatalf("clinics returned error code %q, want nil", tara.CodeOf(err))
	}
	out, raw := decodeClinicsResult(t, got)
	if len(out.Items) != 1 {
		t.Fatalf("clinics returned %d clinic(s), want only the member clinic", len(out.Items))
	}
	if out.Total != 1 || out.Offset != 0 || !out.Complete || out.NextOffset != nil {
		t.Error("short clinics page was not complete with total 1, offset 0 and no next_offset")
	}
	clinic := out.Items[0]
	if clinic.ID != "7001" || clinic.Name != "Synthetic Family Clinic" {
		t.Error("clinics did not project the member clinic id and name")
	}
	if len(clinic.Types) != 2 {
		t.Fatalf("member clinic returned %d type(s), want its two allowed types", len(clinic.Types))
	}
	if clinic.Types[0].ID != "OTHER_PROBLEM" ||
		clinic.Types[0].Label != "Synthetic label: other problem" {
		t.Error("first clinic type was not joined to its improved label")
	}
	if clinic.Types[1].ID != "REQUEST_LABS" ||
		clinic.Types[1].Label != "Synthetic label: lab request" {
		t.Error("second clinic type was not joined to its improved label")
	}
	for _, forbidden := range []string{
		"7002", "Invented Health Centre", "SYNTHETIC_OTHER_TYPE",
		"not allowed at member clinic", "slug", "websites", "member",
		"personalCode", "phoneNumber", "patientName", "900001", "800002",
		fakeOwnerCode,
	} {
		if strings.Contains(raw, forbidden) {
			t.Errorf("clinics result exposed a non-member clinic or unrelated profile field")
		}
	}

	if len(c.requests) != 3 {
		t.Fatalf("clinics sent %d request(s), want config, clinics and types", len(c.requests))
	}
	if c.requests[0].Endpoint != configRoute {
		t.Error("clinics did not start with the fresh config self check")
	}
	clinicReq := c.requests[1]
	if clinicReq.Endpoint != "clinics" {
		t.Errorf("second endpoint is not clinics")
	}
	if len(clinicReq.Query) != 2 {
		t.Errorf("clinics query has %d key(s), want exactly personId and locale", len(clinicReq.Query))
	}
	if got := clinicReq.Query.Get("personId"); got != strconv.Itoa(fakeOwnerPersonID) {
		t.Error("clinics query did not use loggedInUser.personId")
	}
	if got := clinicReq.Query.Get("personId"); got == strconv.Itoa(fakeOwnerID) {
		t.Error("clinics query used loggedInUser.id instead of loggedInUser.personId")
	}
	if got := clinicReq.Query.Get("locale"); got != "et" {
		t.Error("clinics query locale is not et")
	}
	if len(clinicReq.PathArgs) != 0 || len(clinicReq.Body) != 0 {
		t.Error("clinics query carried path arguments or a body")
	}
	if got := clinicReq.Header.Get("Accept"); got != "application/json" {
		t.Error("clinics Accept is not application/json")
	}
	if got := clinicReq.Header.Get("Content-Type"); got != "application/json" {
		t.Error("clinics Content-Type is not application/json")
	}
	if got := clinicReq.Header.Get("Origin"); got != "" {
		t.Error("plugin set Origin itself, want the core to derive it")
	}

	typesReq := c.requests[2]
	if typesReq.Endpoint != "e-contact-types" {
		t.Error("third endpoint is not e-contact-types")
	}
	if len(typesReq.Query) != 1 || typesReq.Query.Get("locale") != "et" {
		t.Error("types query is not exactly locale et")
	}
	if len(typesReq.PathArgs) != 0 || len(typesReq.Body) != 0 {
		t.Error("types query carried path arguments or a body")
	}
	if got := typesReq.Header.Get("Accept"); got != "application/json" {
		t.Error("types Accept is not application/json")
	}
	if got := typesReq.Header.Get("Content-Type"); got != "application/json" {
		t.Error("types Content-Type is not application/json")
	}
	if got := typesReq.Header.Get("Origin"); got != "" {
		t.Error("plugin set Origin itself, want the core to derive it")
	}
}

// TestClinicTypesAreLocal checks that each member clinic only carries the
// types listed in its own eContactTypes, not every type in the catalog or a
// type belonging to another member clinic, and that resolution rejects a type
// of a different clinic.
func TestClinicTypesAreLocal(t *testing.T) {
	svc := newService(fakePortalOrigin)
	owner := ownerToolSubject()
	clinicsBody := fakeClinicsFixture(t, "clinics_multiple_members")
	typesBody := fakeClinicsFixture(t, "types")

	c := scriptedResponses(t,
		parsedOK(fixtureConfig(t, "self")),
		parsedOK(clinicsBody),
		parsedOK(typesBody),
	)
	got, err := callClinics(t, svc, c, owner, `{}`)
	if err != nil {
		t.Fatalf("clinics returned error code %q, want nil", tara.CodeOf(err))
	}
	out, raw := decodeClinicsResult(t, got)
	if len(out.Items) != 2 {
		t.Fatalf("clinics returned %d clinic(s), want two member clinics", len(out.Items))
	}
	if out.Total != 2 || out.Offset != 0 || !out.Complete || out.NextOffset != nil {
		t.Error("short clinics page was not complete with total 2, offset 0 and no next_offset")
	}
	first, second := out.Items[0], out.Items[1]
	if first.ID != "7001" || len(first.Types) != 1 ||
		first.Types[0].ID != "OTHER_PROBLEM" ||
		first.Types[0].Label != "Synthetic label: other problem" {
		t.Error("first clinic did not keep only its own allowed type and label")
	}
	if second.ID != "7003" || len(second.Types) != 1 ||
		second.Types[0].ID != "REQUEST_LABS" ||
		second.Types[0].Label != "Synthetic label: lab request" {
		t.Error("second clinic did not keep only its own allowed type and label")
	}
	if strings.Contains(raw, "SYNTHETIC_OTHER_TYPE") ||
		strings.Contains(raw, "not allowed at member clinic") {
		t.Error("clinics result leaked a type that belongs to no member clinic")
	}

	cross := scriptedResponses(t,
		parsedOK(fixtureConfig(t, "self")),
		parsedOK(clinicsBody),
		parsedOK(typesBody),
	)
	choice, err := svc.resolveClinicType(context.Background(), toolOp(cross, owner), "7001", "REQUEST_LABS")
	if err == nil {
		t.Fatal("resolver accepted a contact type that belongs to another clinic")
	}
	if tara.CodeOf(err) != tara.CodeResourceDenied {
		t.Errorf("cross-clinic type refusal code = %q, want %q", tara.CodeOf(err), tara.CodeResourceDenied)
	}
	if choice.Clinic.ID != 0 || choice.Type.ID != "" {
		t.Error("cross-clinic type refusal still returned a resolved choice")
	}
}

// TestClosedFlag checks that an observed open:false flag is preserved as
// false, is not inferred into a policy refusal, and that a non-member clinic
// is still refused by the resolver.
func TestClosedFlag(t *testing.T) {
	svc := newService(fakePortalOrigin)
	owner := ownerToolSubject()
	clinicsBody := fakeClinicsFixture(t, "clinics")
	typesBody := fakeClinicsFixture(t, "types")

	c := scriptedResponses(t,
		parsedOK(fixtureConfig(t, "self")),
		parsedOK(clinicsBody),
		parsedOK(typesBody),
	)
	got, err := callClinics(t, svc, c, owner, `{}`)
	if err != nil {
		t.Fatalf("clinics returned error code %q, want nil", tara.CodeOf(err))
	}
	out, raw := decodeClinicsResult(t, got)
	if len(out.Items) != 1 {
		t.Fatalf("clinics returned %d clinic(s), want one member clinic", len(out.Items))
	}
	if out.Total != 1 || out.Offset != 0 || !out.Complete || out.NextOffset != nil {
		t.Error("closed clinic page was not complete with total 1, offset 0 and no next_offset")
	}
	if out.Items[0].Open {
		t.Error("open:false was not preserved as false")
	}
	if !strings.Contains(raw, `"open":false`) {
		t.Error("open flag was not encoded as false")
	}

	resolve := scriptedResponses(t,
		parsedOK(fixtureConfig(t, "self")),
		parsedOK(clinicsBody),
		parsedOK(typesBody),
	)
	choice, err := svc.resolveClinicType(context.Background(), toolOp(resolve, owner), "7001", "OTHER_PROBLEM")
	if err != nil {
		t.Fatalf("closed member clinic was refused with code %q, want it resolved", tara.CodeOf(err))
	}
	if choice.Clinic.ID != 7001 || choice.Clinic.Open ||
		choice.Type.ID != "OTHER_PROBLEM" ||
		choice.Type.Label != "Synthetic label: other problem" {
		t.Error("resolver did not preserve the closed clinic flag and its allowed type")
	}

	nonmember := scriptedResponses(t,
		parsedOK(fixtureConfig(t, "self")),
		parsedOK(clinicsBody),
		parsedOK(typesBody),
	)
	choice, err = svc.resolveClinicType(context.Background(), toolOp(nonmember, owner), "7002", "OTHER_PROBLEM")
	if err == nil {
		t.Fatal("resolver accepted a clinic whose member flag is false")
	}
	if tara.CodeOf(err) != tara.CodeResourceDenied {
		t.Errorf("non-member clinic refusal code = %q, want %q", tara.CodeOf(err), tara.CodeResourceDenied)
	}
	if choice.Clinic.ID != 0 || choice.Type.ID != "" {
		t.Error("non-member refusal still returned a resolved choice")
	}
	if len(nonmember.requests) != 3 {
		t.Errorf("non-member resolution sent %d request(s), want config, clinics and types", len(nonmember.requests))
	}
}

// TestMultipleMembers checks that a portal with several member clinics is
// listed in full and that the resolver requires an explicit clinic id, never
// defaulting to the first member, and keeps each clinic's own type.
func TestMultipleMembers(t *testing.T) {
	svc := newService(fakePortalOrigin)
	owner := ownerToolSubject()
	clinicsBody := fakeClinicsFixture(t, "clinics_multiple_members")
	typesBody := fakeClinicsFixture(t, "types")

	t.Run("lists every member clinic", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(clinicsBody),
			parsedOK(typesBody),
		)
		got, err := callClinics(t, svc, c, owner, `{}`)
		if err != nil {
			t.Fatalf("clinics returned error code %q, want nil", tara.CodeOf(err))
		}
		out, _ := decodeClinicsResult(t, got)
		if len(out.Items) != 2 {
			t.Fatalf("clinics returned %d clinic(s), want both member clinics", len(out.Items))
		}
		if out.Total != 2 || out.Offset != 0 || !out.Complete || out.NextOffset != nil {
			t.Error("multiple member page was not complete with total 2, offset 0 and no next_offset")
		}
		if out.Items[0].ID != "7001" || out.Items[1].ID != "7003" {
			t.Error("clinics did not preserve both member clinics in portal order")
		}
	})

	t.Run("rejects a missing or malformed clinic id before any request", func(t *testing.T) {
		badIDs := []string{
			"", " ", "0", "-1", "7001x", " 7001", "7001 ", "07001",
			"999999999999999999999999", strings.Repeat("7", 8193),
		}
		for _, bad := range badIDs {
			c := scriptedResponses(t)
			got, err := svc.resolveClinicType(context.Background(), toolOp(c, owner), bad, "OTHER_PROBLEM")
			if err == nil {
				t.Fatal("resolver accepted a missing or malformed clinic id")
			}
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Errorf("malformed clinic id refusal code = %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
			}
			if got.Clinic.ID != 0 || got.Type.ID != "" {
				t.Error("malformed clinic id still returned a resolved choice")
			}
			if len(c.requests) != 0 {
				t.Errorf("malformed clinic id sent %d request(s), want none", len(c.requests))
			}
		}
	})

	t.Run("rejects a missing or malformed type id before any request", func(t *testing.T) {
		badTypes := []string{
			"", " ", "\t", "OTHER_PROBLEM ", " OTHER_PROBLEM",
			strings.Repeat("A", 8193), string([]byte{0xff}),
		}
		for _, bad := range badTypes {
			c := scriptedResponses(t)
			got, err := svc.resolveClinicType(context.Background(), toolOp(c, owner), "7001", bad)
			if err == nil {
				t.Fatal("resolver accepted a missing or malformed contact type")
			}
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Errorf("malformed type refusal code = %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
			}
			if got.Clinic.ID != 0 || got.Type.ID != "" {
				t.Error("malformed type still returned a resolved choice")
			}
			if len(c.requests) != 0 {
				t.Errorf("malformed type sent %d request(s), want none", len(c.requests))
			}
		}
	})

	t.Run("resolves only the named member clinic and its own type", func(t *testing.T) {
		cases := []struct {
			clinicID       string
			typeID         string
			wantClinicID   int64
			wantClinicName string
			wantTypeLabel  string
		}{
			{"7001", "OTHER_PROBLEM", 7001, "Synthetic Family Clinic", "Synthetic label: other problem"},
			{"7003", "REQUEST_LABS", 7003, "Made-up Practice", "Synthetic label: lab request"},
		}
		for _, tc := range cases {
			c := scriptedResponses(t,
				parsedOK(fixtureConfig(t, "self")),
				parsedOK(clinicsBody),
				parsedOK(typesBody),
			)
			got, err := svc.resolveClinicType(context.Background(), toolOp(c, owner), tc.clinicID, tc.typeID)
			if err != nil {
				t.Fatalf("valid clinic and type returned error code %q, want nil", tara.CodeOf(err))
			}
			if got.Clinic.ID != tc.wantClinicID ||
				got.Clinic.Name != tc.wantClinicName ||
				got.Type.ID != tc.typeID ||
				got.Type.Label != tc.wantTypeLabel {
				t.Error("resolver did not return the explicitly named clinic and its own type")
			}
		}
	})
}

// TestClinicPagination checks the contracts section 7 list envelope across the
// result-size boundary: two member clinics that each fit alone together need a
// whole-clinic first page with next_offset and a usable continuation page.
func TestClinicPagination(t *testing.T) {
	svc := newService(fakePortalOrigin)
	owner := ownerToolSubject()
	firstID, secondID := int64(7011), int64(7012)
	firstClinic := map[string]any{
		"id": firstID, "name": strings.Repeat("A", 40000),
		"slug": "first-synthetic-clinic", "open": true, "member": true,
		"websites": []any{}, "eContactTypes": []any{"OTHER_PROBLEM"},
	}
	secondClinic := map[string]any{
		"id": secondID, "name": strings.Repeat("B", 40000),
		"slug": "second-synthetic-clinic", "open": false, "member": true,
		"websites": []any{}, "eContactTypes": []any{"OTHER_PROBLEM"},
	}
	rawClinics, err := json.Marshal(map[string]any{"clinics": []any{firstClinic, secondClinic}})
	if err != nil {
		t.Fatal("could not build synthetic clinics fixture")
	}
	rawTypes, err := json.Marshal(map[string]any{
		"eContactTypesImproved": []any{
			map[string]any{"id": "OTHER_PROBLEM", "label": "Synthetic label: other problem"},
		},
	})
	if err != nil {
		t.Fatal("could not build synthetic types fixture")
	}
	clinicsBody, typesBody := string(rawClinics), string(rawTypes)

	t.Run("splits whole clinics across pages at the size boundary", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(clinicsBody),
			parsedOK(typesBody),
		)
		got, err := callClinics(t, svc, c, owner, `{}`)
		if err != nil {
			t.Fatalf("first page returned error code %q, want nil", tara.CodeOf(err))
		}
		out, raw := decodeClinicsResult(t, got)
		if len(out.Items) != 1 {
			t.Fatalf("first page returned %d clinic(s), want one whole clinic", len(out.Items))
		}
		if out.Items[0].ID != strconv.FormatInt(firstID, 10) ||
			len(out.Items[0].Name) != 40000 {
			t.Error("first page did not keep the first whole clinic intact")
		}
		if out.Total != 2 || out.Offset != 0 || out.Complete ||
			out.NextOffset == nil || *out.NextOffset != 1 {
			t.Error("first page did not report total 2, offset 0, incomplete and next_offset 1")
		}
		if len(raw) > tara.ResultLimit-2048 {
			t.Error("first page exceeded the result size budget")
		}
		if !strings.Contains(raw, `"next_offset":1`) {
			t.Error("first page JSON omitted the usable next_offset")
		}

		next := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(clinicsBody),
			parsedOK(typesBody),
		)
		got, err = callClinics(t, svc, next, owner, `{"offset":1}`)
		if err != nil {
			t.Fatalf("continuation page returned error code %q, want nil", tara.CodeOf(err))
		}
		out, raw = decodeClinicsResult(t, got)
		if len(out.Items) != 1 || out.Items[0].ID != strconv.FormatInt(secondID, 10) ||
			len(out.Items[0].Name) != 40000 || out.Items[0].Open {
			t.Error("continuation page did not return the remaining whole clinic unchanged")
		}
		if out.Total != 2 || out.Offset != 1 || !out.Complete || out.NextOffset != nil {
			t.Error("continuation page was not complete with total 2, offset 1 and no next_offset")
		}
		if strings.Contains(raw, "next_offset") {
			t.Error("complete continuation page still encoded next_offset")
		}
	})

	t.Run("offset at total is an empty complete page", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(clinicsBody),
			parsedOK(typesBody),
		)
		got, err := callClinics(t, svc, c, owner, `{"offset":2}`)
		if err != nil {
			t.Fatalf("offset-at-total page returned error code %q, want nil", tara.CodeOf(err))
		}
		out, raw := decodeClinicsResult(t, got)
		if len(out.Items) != 0 || out.Total != 2 || out.Offset != 2 ||
			!out.Complete || out.NextOffset != nil {
			t.Error("offset at total was not an empty complete page with total 2 and offset 2")
		}
		if !strings.Contains(raw, `"items":[]`) {
			t.Error("empty clinics page did not encode items as an empty array")
		}
	})

	t.Run("offset past total is refused", func(t *testing.T) {
		c := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(clinicsBody),
			parsedOK(typesBody),
		)
		got, err := callClinics(t, svc, c, owner, `{"offset":3}`)
		if err == nil {
			t.Fatal("clinics accepted an offset past the total")
		}
		if tara.CodeOf(err) != tara.CodeBadRequest {
			t.Errorf("offset past total error code = %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
		}
		if got != nil {
			t.Error("offset past total still returned a result")
		}
	})

	t.Run("invalid offsets are refused before any request", func(t *testing.T) {
		for _, args := range []string{
			`{"offset":-1}`,
			`{"offset":"0"}`,
			`{"offset":null}`,
			`{"offset":1.5}`,
			`{"offset":0,"offset":1}`,
			`{"size":20}`,
		} {
			c := scriptedResponses(t)
			got, err := callClinics(t, svc, c, owner, args)
			if err == nil {
				t.Fatal("clinics accepted an invalid offset argument")
			}
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Errorf("invalid offset error code = %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
			}
			if got != nil || len(c.requests) != 0 {
				t.Error("invalid offset still reached the portal or returned data")
			}
		}
	})
}

// clinicRowSpec is one synthetic raw portal clinic row of a clinics answer.
type clinicRowSpec struct {
	ID     int64
	Name   string
	Open   bool
	Member bool
	Types  []string
}

// syntheticClinicsBody builds the synthetic GET /api/prm/patient/clinics answer
// of the given rows. Only the declared wire fields are emitted.
func syntheticClinicsBody(t *testing.T, rows ...clinicRowSpec) string {
	t.Helper()
	entries := make([]any, 0, len(rows))
	for _, row := range rows {
		types := row.Types
		if types == nil {
			types = []string{"OTHER_PROBLEM"}
		}
		entries = append(entries, map[string]any{
			"id":            row.ID,
			"name":          row.Name,
			"slug":          "synthetic-clinic-" + strconv.FormatInt(row.ID, 10),
			"open":          row.Open,
			"member":        row.Member,
			"websites":      []any{},
			"eContactTypes": types,
		})
	}
	raw, err := json.Marshal(map[string]any{"clinics": entries})
	if err != nil {
		t.Fatal("could not build a synthetic clinics answer")
	}
	return string(raw)
}

// practiceRecorderClient wraps a scripted client and records the practice
// evidence the plugin reports through tara.ReportPractice. Failure messages
// never print a whole evidence value or any identity.
type practiceRecorderClient struct {
	*contactClient
	reports []tara.PracticeEvidence
	err     error
}

func (c *practiceRecorderClient) ReportPractice(evidence tara.PracticeEvidence) error {
	c.reports = append(c.reports, evidence)
	return c.err
}

// TestClinicPracticeReporting checks that the fetched clinics answer is used
// before filtering the member list: every raw row becomes membership evidence,
// the verified crosswalk supplies a practice registration only when it is a
// valid eight-digit code on an unambiguous single membership, and the
// reporting adds no request.
func TestClinicPracticeReporting(t *testing.T) {
	svc := newService(fakePortalOrigin)
	owner := ownerToolSubject()
	clinics := syntheticClinicsBody(t,
		clinicRowSpec{ID: 7101, Name: "Synthetic Linked Clinic", Open: false, Member: true},
		clinicRowSpec{ID: 7102, Name: "Invented Unrelated Clinic", Open: true, Member: false},
		clinicRowSpec{ID: 7103, Name: "Synthetic Other Clinic", Open: true, Member: false, Types: []string{"REQUEST_LABS"}},
		clinicRowSpec{ID: 7104, Name: "Synthetic Unverified Clinic", Open: true, Member: false, Types: []string{"REQUEST_LABS"}},
	)
	crosswalk := clinicPracticeCrosswalk{
		7101: "00123456",
		7103: "87654321",
		7104: "1234",
	}
	base := scriptedResponses(t,
		parsedOK(fixtureConfig(t, "self")),
		parsedOK(clinics),
		parsedOK(fakeClinicsFixture(t, "types")),
	)
	rec := &practiceRecorderClient{contactClient: base}
	got, err := svc.handleClinicsWithCrosswalk(context.Background(), toolOp(rec, owner), json.RawMessage(`{}`), crosswalk)
	if err != nil {
		t.Fatalf("clinics returned error code %q, want nil", tara.CodeOf(err))
	}
	if got == nil {
		t.Fatal("clinics returned no result")
	}
	out, _ := decodeClinicsResult(t, got)
	if out.Total != 1 || len(out.Items) != 1 {
		t.Fatalf("clinics returned %d item(s) with total %d, want only the one member clinic", len(out.Items), out.Total)
	}
	if out.Items[0].ID != "7101" {
		t.Error("clinics did not keep only the member clinic")
	}
	if len(rec.reports) != 4 {
		t.Fatalf("clinics reported %d practice evidence value(s), want one per raw row before filtering", len(rec.reports))
	}
	want := []struct {
		local      string
		reg        string
		membership string
	}{
		{"7101", "00123456", "member"},
		{"7102", "", "former"},
		{"7103", "87654321", "former"},
		{"7104", "", "former"},
	}
	for i, w := range want {
		ev := rec.reports[i]
		if ev.LocalPractice != w.local {
			t.Errorf("report %d local practice = %q, want %q", i, ev.LocalPractice, w.local)
		}
		if ev.PracticeReg != w.reg {
			t.Errorf("report %d practice registration = %q, want %q", i, ev.PracticeReg, w.reg)
		}
		if ev.Membership != w.membership {
			t.Errorf("report %d membership = %q, want %q", i, ev.Membership, w.membership)
		}
		if ev.GPCode != "" || ev.LocalGP != "" {
			t.Errorf("report %d carried an unmeasured GP key", i)
		}
	}
	if len(base.requests) != 3 {
		t.Errorf("clinics sent %d request(s), want config, clinics and types without a report request", len(base.requests))
	}

	t.Run("multiple memberships are ambiguous with only one mapped", func(t *testing.T) {
		clinics := syntheticClinicsBody(t,
			clinicRowSpec{ID: 7101, Name: "Synthetic Linked Clinic", Open: true, Member: true},
			clinicRowSpec{ID: 7104, Name: "Synthetic Unmapped Clinic", Open: true, Member: true, Types: []string{"REQUEST_LABS"}},
		)
		base := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(clinics),
			parsedOK(fakeClinicsFixture(t, "types")),
		)
		rec := &practiceRecorderClient{contactClient: base}
		got, err := svc.handleClinicsWithCrosswalk(context.Background(), toolOp(rec, owner), json.RawMessage(`{}`), clinicPracticeCrosswalk{7101: "00123456"})
		if err != nil || got == nil {
			t.Fatalf("clinics failed with code %q on multiple memberships", tara.CodeOf(err))
		}
		if len(rec.reports) != 2 {
			t.Fatalf("clinics reported %d practice evidence value(s), want 2", len(rec.reports))
		}
		for i, ev := range rec.reports {
			if ev.Membership != "member" || ev.PracticeReg != "" {
				t.Errorf("report %d membership = %q with practice registration %q, want member with no mapped registration", i, ev.Membership, ev.PracticeReg)
			}
		}
	})

	t.Run("a report failure does not change the clinics answer", func(t *testing.T) {
		base := scriptedResponses(t,
			parsedOK(fixtureConfig(t, "self")),
			parsedOK(clinics),
			parsedOK(fakeClinicsFixture(t, "types")),
		)
		rec := &practiceRecorderClient{
			contactClient: base,
			err:           tara.Errf(tara.CodeStorage, "could not save state"),
		}
		got, err := svc.handleClinicsWithCrosswalk(context.Background(), toolOp(rec, owner), json.RawMessage(`{}`), crosswalk)
		if err != nil || got == nil {
			t.Fatalf("clinics failed with code %q when practice reporting failed", tara.CodeOf(err))
		}
	})
}

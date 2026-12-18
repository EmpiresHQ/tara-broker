package dashboard

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	careOwnerCode = "60001019906"
	careChildCode = "51203011234"

	wantCareInvalidText = "The family doctor details are invalid. Nothing was changed."
)

// newOwnerCareFixture builds the logged-in dashboard fixture with a care
// source and one verified owner and child, as the owner fallback requires.
func newOwnerCareFixture(t *testing.T) *servicesFixture {
	t.Helper()
	actors := []tara.KnownActor{
		{Actor: tara.Actor{ID: careOwnerCode, Name: "Mari Tamm", Kind: "person", Relation: "SELF"}, Switchable: tara.SwitchYes},
		{Actor: tara.Actor{ID: careChildCode, Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1"}, Switchable: tara.SwitchYes},
	}
	return newCareNoticeFixture(t, careOwnerCode, "Mari Tamm", actors)
}

// carePersonID returns the internal registry reference of a synthetic person
// without printing the code in a failure message.
func carePersonID(t *testing.T, fx *servicesFixture, code string) int64 {
	t.Helper()
	identity, err := fx.store.KnownIdentity(code)
	if err != nil || identity.PersonID <= 0 {
		t.Fatalf("KnownIdentity did not resolve the seeded synthetic person")
	}
	return identity.PersonID
}

// careSection returns the care fallback block of one registry person. The
// template closes every block with </section>.
func careSection(t *testing.T, page string, personID int64) string {
	t.Helper()
	marker := `data-care-person="` + itoa64(personID) + `"`
	idx := strings.Index(page, marker)
	if idx < 0 {
		t.Fatalf("the services page has no care section for person reference %d", personID)
	}
	rest := page[idx:]
	end := strings.Index(rest, "</section>")
	if end < 0 {
		t.Fatal("the care section is not closed")
	}
	return rest[:end]
}

// itoa64 formats a small positive reference without importing strconv in
// every test file.
func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

var careInputTag = regexp.MustCompile(`<input[^>]*>`)

// careInputValue returns the value attribute of the first input named name
// inside a care section. The save form comes before the clear form, whose
// hidden fields repeat the reference and revision.
func careInputValue(t *testing.T, section, name string) string {
	t.Helper()
	needle := `name="` + name + `"`
	for _, tag := range careInputTag.FindAllString(section, -1) {
		if !strings.Contains(tag, needle) {
			continue
		}
		m := regexp.MustCompile(`value="([^"]*)"`).FindStringSubmatch(tag)
		if m == nil {
			return ""
		}
		return m[1]
	}
	t.Fatalf("the care section has no input named %q", name)
	return ""
}

// careHasInput reports whether section carries an input with the given name.
func careHasInput(section, name string) bool {
	return strings.Contains(section, `name="`+name+`"`)
}

// TestOwnerCareDashboard: the services page shows the owner fallback form only
// for an owner and patient pair with a proven practitioner denial and no open
// Health assignment. It displays the patient and the source; a plain denial of
// a sibling or an existing verified assignment never creates a form.
func TestOwnerCareDashboard(t *testing.T) {
	fx := newOwnerCareFixture(t)
	ownerID := carePersonID(t, fx, careOwnerCode)
	childID := carePersonID(t, fx, careChildCode)
	at := fx.clock.Now().Unix()

	page := fx.getServicesPage(t)
	if strings.Contains(page, `action="/care"`) || strings.Contains(page, "data-care-person") {
		t.Fatal("the services page offered an owner care form before any proven practitioner denial")
	}

	// A confirmed refusal of the child alone opens only the child's form.
	if err := fx.store.RecordPractitionerRefusal(careOwnerCode, careChildCode, at); err != nil {
		t.Fatalf("RecordPractitionerRefusal: %v", err)
	}
	page = fx.getServicesPage(t)
	if !strings.Contains(page, `action="/care"`) {
		t.Fatal("the services page does not show the owner care form after a confirmed practitioner denial")
	}
	childSection := careSection(t, page, childID)
	if !strings.Contains(childSection, "Jaan Tamm") {
		t.Error("the care section does not display the patient name")
	}
	if !strings.Contains(childSection, "health") {
		t.Error("the care section does not display the source")
	}
	for _, want := range []string{
		"person_id", "revision", "action",
		"gp_name", "practice_name", "platform_host", "csrf",
	} {
		if !careHasInput(childSection, want) {
			t.Errorf("the care section has no %q input", want)
		}
	}
	if got := careInputValue(t, childSection, "person_id"); got != itoa64(childID) {
		t.Errorf("person_id is %q, want the opaque local reference", got)
	}
	if got := careInputValue(t, childSection, "revision"); got != "0" {
		t.Errorf("revision is %q, want 0 before any statement", got)
	}
	for _, name := range []string{"gp_name", "practice_name", "platform_host"} {
		if got := careInputValue(t, childSection, name); got != "" {
			t.Errorf("the unknown field %q is prefilled with %q, want empty", name, got)
		}
	}
	if strings.Contains(page, `data-care-person="`+itoa64(ownerID)+`"`) {
		t.Error("the care form appeared for the owner without a practitioner denial")
	}
	if strings.Contains(page, careOwnerCode) || strings.Contains(page, careChildCode) {
		t.Error("the services page carries a personal code")
	}

	// A confirmed refusal of the owner adds the owner's own form.
	if err := fx.store.RecordPractitionerRefusal(careOwnerCode, careOwnerCode, at+1); err != nil {
		t.Fatalf("RecordPractitionerRefusal: %v", err)
	}
	page = fx.getServicesPage(t)
	ownerSection := careSection(t, page, ownerID)
	if !strings.Contains(ownerSection, "Mari Tamm") || !strings.Contains(ownerSection, "health") {
		t.Error("the owner's care section does not display the patient and source")
	}

	// A verified Health assignment removes the child's form even though the
	// confirmed refusal remains stored.
	if err := fx.store.RecordCare("health", careOwnerCode, careChildCode, careNoticeRecord(
		"G1", "Doctor One", "List One", "00000001", "Clinic One", "PC1", "Platform One", "clinic.example"), at+2); err != nil {
		t.Fatalf("RecordCare: %v", err)
	}
	if _, eligible, err := fx.store.OwnerCare(ownerID, childID); err != nil || eligible {
		t.Fatal("the fixture still reports the child eligible after a verified Health assignment")
	}
	page = fx.getServicesPage(t)
	if strings.Contains(page, `data-care-person="`+itoa64(childID)+`"`) {
		t.Error("the child's care form remained after a verified Health assignment")
	}
	careSection(t, page, ownerID)
}

// TestOwnerCarePost: the one POST /care route requires CSRF, refuses forged
// references, stale revisions and oversized submissions, rechecks eligibility
// when Health updates concurrently, renders stored values escaped and supports
// edit and clear.
func TestOwnerCarePost(t *testing.T) {
	t.Run("csrf forged and invalid", func(t *testing.T) {
		fx := newOwnerCareFixture(t)
		ownerID := carePersonID(t, fx, careOwnerCode)
		childID := carePersonID(t, fx, careChildCode)
		if err := fx.store.RecordPractitionerRefusal(careOwnerCode, careChildCode, fx.clock.Now().Unix()); err != nil {
			t.Fatalf("RecordPractitionerRefusal: %v", err)
		}
		csrf := fx.csrfToken(t)

		// Missing CSRF is refused by the shared guard and changes nothing.
		rec := fx.send(t, http.MethodPost, "/care", url.Values{
			"person_id": {itoa64(childID)}, "revision": {"0"}, "action": {"save"}, "gp_name": {"Dr No CSRF"},
		})
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST /care without CSRF: status %d, want 403", rec.Code)
		}
		if got := body(t, rec); got != "Forbidden\n" {
			t.Errorf("POST /care without CSRF: body %q, want Forbidden", got)
		}

		// Forged actor: the owner is not eligible while only the child has a
		// confirmed practitioner refusal.
		const forged = "Dr Forgery Marker"
		rec = fx.send(t, http.MethodPost, "/care", url.Values{
			"csrf": {csrf}, "person_id": {itoa64(ownerID)}, "revision": {"0"},
			"action": {"save"}, "gp_name": {forged},
		})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST /care with a forged actor: status %d, want 400", rec.Code)
		}
		if loc := rec.Result().Header.Get("Location"); loc != "" {
			t.Error("a refused care submission sets a redirect")
		}
		text := body(t, rec)
		if !strings.Contains(text, wantCareInvalidText) {
			t.Error("the refused care response does not carry the fixed error sentence")
		}
		if strings.Contains(text, forged) {
			t.Error("the refused care response echoed the submitted GP name")
		}
		if stmt, _, err := fx.store.OwnerCare(ownerID, ownerID); err != nil || stmt.Revision != 0 {
			t.Error("the forged submission created an owner care statement")
		}

		// Invalid host, empty GP name, unknown key, duplicate key and missing
		// action are refused with the same fixed sentence and no echo.
		bad := []struct {
			name string
			form url.Values
		}{
			{"bad host", url.Values{
				"csrf": {csrf}, "person_id": {itoa64(childID)}, "revision": {"0"},
				"action": {"save"}, "gp_name": {"Dr Valid"}, "platform_host": {"bad host"},
			}},
			{"empty gp", url.Values{
				"csrf": {csrf}, "person_id": {itoa64(childID)}, "revision": {"0"},
				"action": {"save"}, "gp_name": {""},
			}},
			{"unknown field", url.Values{
				"csrf": {csrf}, "person_id": {itoa64(childID)}, "revision": {"0"},
				"action": {"save"}, "gp_name": {"Dr Valid"}, "extra": {"Marker"},
			}},
			{"duplicate field", url.Values{
				"csrf": {csrf}, "person_id": {itoa64(childID)}, "revision": {"0"},
				"action": {"save"}, "gp_name": {"Dr One", "Dr Two"},
			}},
			{"missing action", url.Values{
				"csrf": {csrf}, "person_id": {itoa64(childID)}, "revision": {"0"},
				"gp_name": {"Dr Valid"},
			}},
		}
		for _, tc := range bad {
			rec := fx.send(t, http.MethodPost, "/care", tc.form)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("POST /care with %s: status %d, want 400", tc.name, rec.Code)
				continue
			}
			if !strings.Contains(body(t, rec), wantCareInvalidText) {
				t.Errorf("POST /care with %s: the fixed error sentence is missing", tc.name)
			}
		}
		if stmt, _, err := fx.store.OwnerCare(ownerID, childID); err != nil || stmt.Revision != 0 {
			t.Error("an invalid care submission stored a statement")
		}

		// Oversized body: bounded and refused before the handler parses it.
		const oversizedMarker = "OversizedCareMarker"
		rec = fx.send(t, http.MethodPost, "/care", url.Values{
			"csrf": {csrf}, "person_id": {itoa64(childID)}, "revision": {"0"},
			"action": {"save"}, "gp_name": {strings.Repeat(oversizedMarker, 400)},
		})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST /care with an oversized form: status %d, want 400", rec.Code)
		}
		text = body(t, rec)
		if !strings.Contains(text, wantCareInvalidText) {
			t.Error("the oversized care response does not carry the fixed error sentence")
		}
		if strings.Contains(text, oversizedMarker) {
			t.Error("the oversized care response echoed the submitted value")
		}
		if stmt, _, err := fx.store.OwnerCare(ownerID, childID); err != nil || stmt.Revision != 0 {
			t.Error("the oversized care submission stored a statement")
		}
	})

	t.Run("escape edit and clear", func(t *testing.T) {
		fx := newOwnerCareFixture(t)
		childID := carePersonID(t, fx, careChildCode)
		ownerID := carePersonID(t, fx, careOwnerCode)
		if err := fx.store.RecordPractitionerRefusal(careOwnerCode, careChildCode, fx.clock.Now().Unix()); err != nil {
			t.Fatalf("RecordPractitionerRefusal: %v", err)
		}
		csrf := fx.csrfToken(t)

		const rawGP = "Dr <b>Marker</b>"
		const rawPractice = "Clinic & Co"
		rec := fx.send(t, http.MethodPost, "/care", url.Values{
			"csrf": {csrf}, "person_id": {itoa64(childID)}, "revision": {"0"},
			"action": {"save"}, "gp_name": {rawGP}, "practice_name": {rawPractice},
			"platform_host": {"Clinic.Example"},
		})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("POST /care valid save: status %d, want 303", rec.Code)
		}
		if loc := rec.Result().Header.Get("Location"); loc != "/" {
			t.Errorf("POST /care valid save: Location %q, want /", loc)
		}
		stmt, eligible, err := fx.store.OwnerCare(ownerID, childID)
		if err != nil {
			t.Fatalf("OwnerCare: %v", err)
		}
		if !eligible || stmt.Revision != 1 || stmt.Cleared {
			t.Fatalf("OwnerCare after save: revision %d eligible %v cleared %v, want 1 true false",
				stmt.Revision, eligible, stmt.Cleared)
		}
		if stmt.GPName != rawGP || stmt.PracticeName != rawPractice || stmt.PlatformHost != "clinic.example" {
			t.Error("the stored statement does not match the submitted trimmed, normalized values")
		}
		if stmt.RecordedAt != fx.clock.Now().Unix() {
			t.Error("the stored statement does not use the injected clock")
		}

		page := fx.getServicesPage(t)
		section := careSection(t, page, childID)
		if !strings.Contains(section, "Source: owner") {
			t.Error("a saved owner statement is not displayed with source owner")
		}
		if strings.Contains(section, "Source: health") {
			t.Error("a saved owner statement is wrongly attributed to Health")
		}
		if !strings.Contains(section, "Dr &lt;b&gt;Marker&lt;/b&gt;") {
			t.Error("the care form did not escape the stored GP name")
		}
		if strings.Contains(section, "Dr <b>Marker</b>") {
			t.Error("the care form rendered the stored GP name as raw markup")
		}
		if got := careInputValue(t, section, "revision"); got != "1" {
			t.Errorf("the edit form revision is %q, want 1", got)
		}
		if got := careInputValue(t, section, "platform_host"); got != "clinic.example" {
			t.Errorf("the edit form host is %q, want the normalized value", got)
		}
		if !strings.Contains(section, `name="action" value="clear"`) {
			t.Error("the edit form offers no clear action")
		}

		// Edit with the current revision.
		rec = fx.send(t, http.MethodPost, "/care", url.Values{
			"csrf": {csrf}, "person_id": {itoa64(childID)}, "revision": {"1"},
			"action": {"save"}, "gp_name": {"Dr Edited"}, "practice_name": {""}, "platform_host": {""},
		})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("POST /care edit: status %d, want 303", rec.Code)
		}
		stmt, _, err = fx.store.OwnerCare(ownerID, childID)
		if err != nil {
			t.Fatalf("OwnerCare after edit: %v", err)
		}
		if stmt.Revision != 2 || stmt.GPName != "Dr Edited" || stmt.PracticeName != "" || stmt.PlatformHost != "" {
			t.Error("the edit did not store the new statement at revision 2")
		}

		// A stale revision is refused and changes nothing.
		rec = fx.send(t, http.MethodPost, "/care", url.Values{
			"csrf": {csrf}, "person_id": {itoa64(childID)}, "revision": {"1"},
			"action": {"save"}, "gp_name": {"Dr Stale"},
		})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST /care with a stale revision: status %d, want 400", rec.Code)
		}
		if text := body(t, rec); !strings.Contains(text, wantCareInvalidText) || strings.Contains(text, "Dr Stale") {
			t.Error("the stale care response does not carry only the fixed error sentence")
		}
		stmt, _, err = fx.store.OwnerCare(ownerID, childID)
		if err != nil || stmt.Revision != 2 || stmt.GPName != "Dr Edited" {
			t.Error("the stale submission changed the stored statement")
		}

		// Clear with the current revision appends the empty tombstone.
		rec = fx.send(t, http.MethodPost, "/care", url.Values{
			"csrf": {csrf}, "person_id": {itoa64(childID)}, "revision": {"2"},
			"action": {"clear"},
		})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("POST /care clear: status %d, want 303", rec.Code)
		}
		if loc := rec.Result().Header.Get("Location"); loc != "/" {
			t.Errorf("POST /care clear: Location %q, want /", loc)
		}
		stmt, _, err = fx.store.OwnerCare(ownerID, childID)
		if err != nil {
			t.Fatalf("OwnerCare after clear: %v", err)
		}
		if stmt.Revision != 3 || !stmt.Cleared || stmt.GPName != "" || stmt.PracticeName != "" || stmt.PlatformHost != "" {
			t.Error("the clear did not append the empty tombstone at revision 3")
		}

		// After a clear the form is empty again and offers save only.
		page = fx.getServicesPage(t)
		section = careSection(t, page, childID)
		if got := careInputValue(t, section, "revision"); got != "3" {
			t.Errorf("the revision after clear is %q, want 3", got)
		}
		for _, name := range []string{"gp_name", "practice_name", "platform_host"} {
			if got := careInputValue(t, section, name); got != "" {
				t.Errorf("the field %q after clear is %q, want empty", name, got)
			}
		}
		if strings.Contains(section, `name="action" value="clear"`) {
			t.Error("the cleared care form still offers a clear action")
		}
	})

	t.Run("concurrent health update", func(t *testing.T) {
		fx := newOwnerCareFixture(t)
		ownerID := carePersonID(t, fx, careOwnerCode)
		childID := carePersonID(t, fx, careChildCode)
		at := fx.clock.Now().Unix()
		if err := fx.store.RecordPractitionerRefusal(careOwnerCode, careChildCode, at); err != nil {
			t.Fatalf("RecordPractitionerRefusal: %v", err)
		}
		csrf := fx.csrfToken(t)
		rec := fx.send(t, http.MethodPost, "/care", url.Values{
			"csrf": {csrf}, "person_id": {itoa64(childID)}, "revision": {"0"},
			"action": {"save"}, "gp_name": {"Dr First"},
		})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("initial care save: status %d, want 303", rec.Code)
		}

		// A verified Health observation opens an assignment, so a later edit
		// from a page rendered before it must be refused.
		if err := fx.store.RecordCare("health", careOwnerCode, careChildCode, careNoticeRecord(
			"G1", "Doctor One", "List One", "00000001", "Clinic One", "PC1", "Platform One", "clinic.example"), at+10); err != nil {
			t.Fatalf("RecordCare: %v", err)
		}
		rec = fx.send(t, http.MethodPost, "/care", url.Values{
			"csrf": {csrf}, "person_id": {itoa64(childID)}, "revision": {"1"},
			"action": {"save"}, "gp_name": {"Dr Edit After Health"},
		})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST /care after a concurrent Health update: status %d, want 400", rec.Code)
		}
		text := body(t, rec)
		if !strings.Contains(text, wantCareInvalidText) {
			t.Error("the refused edit does not carry the fixed error sentence")
		}
		if strings.Contains(text, "Dr Edit After Health") {
			t.Error("the refused edit echoed the submitted GP name")
		}
		stmt, eligible, err := fx.store.OwnerCare(ownerID, childID)
		if err != nil {
			t.Fatalf("OwnerCare: %v", err)
		}
		if eligible {
			t.Error("the pair is still eligible after a verified Health assignment")
		}
		if stmt.Revision != 1 || stmt.GPName != "Dr First" {
			t.Error("the concurrent Health update did not preserve the earlier statement unchanged")
		}
		page := fx.getServicesPage(t)
		if strings.Contains(page, `data-care-person="`+itoa64(childID)+`"`) {
			t.Error("the care form remained after a concurrent Health update")
		}
	})
}

// TestOwnerCarePrivacy: owner care values never enter diagnostics, redirects,
// flash codes, URLs or the audit table, and only the fixed admin audit event
// is recorded.
func TestOwnerCarePrivacy(t *testing.T) {
	fx := newOwnerCareFixture(t)
	childID := carePersonID(t, fx, careChildCode)
	if err := fx.store.RecordPractitionerRefusal(careOwnerCode, careChildCode, fx.clock.Now().Unix()); err != nil {
		t.Fatalf("RecordPractitionerRefusal: %v", err)
	}
	var logs bytes.Buffer
	fx.d.logger = slog.New(slog.NewTextHandler(&logs, nil))

	csrf := fx.csrfToken(t)
	const (
		gpMarker       = "Dr Privacy Marker"
		practiceMarker = "Practice Privacy Marker"
		hostMarker     = "privacy-marker.example"
	)
	markers := []string{gpMarker, practiceMarker, hostMarker, careOwnerCode, careChildCode}

	rec := fx.send(t, http.MethodPost, "/care", url.Values{
		"csrf": {csrf}, "person_id": {itoa64(childID)}, "revision": {"0"},
		"action": {"save"}, "gp_name": {gpMarker}, "practice_name": {practiceMarker},
		"platform_host": {hostMarker},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /care valid save: status %d, want 303", rec.Code)
	}
	checkClean := func(what string, text string) {
		t.Helper()
		for _, marker := range markers {
			if strings.Contains(text, marker) {
				t.Errorf("%s contains a care or identity marker", what)
			}
		}
	}
	loc := rec.Result().Header.Get("Location")
	if loc != "/" {
		t.Errorf("redirect Location %q, want /", loc)
	}
	if strings.Contains(loc, "?") || strings.Contains(loc, "/care") {
		t.Error("the redirect carries care data in its URL")
	}
	checkClean("the successful care redirect body", body(t, rec))
	checkClean("the care diagnostics log", logs.String())
	if len(fx.d.flash) != 0 {
		t.Error("the care action stored a flash code")
	}

	rows := auditRows(t, fx.store)
	foundSave := false
	for _, row := range rows {
		if row.Tool == "owner-care-save" {
			foundSave = true
			if row.Kind != "admin" || row.Agent != "admin" || row.Service != "health" ||
				row.Outcome != "ok" || row.RequestedActor != "" || row.VerifiedActor != "" {
				t.Error("the owner care audit row is not the fixed opaque admin event")
			}
		}
		for _, field := range []string{
			row.Kind, row.Agent, row.Service, row.Tool,
			row.RequestedActor, row.VerifiedActor, row.Outcome,
		} {
			checkClean("an audit column", field)
		}
	}
	if !foundSave {
		t.Error("the owner care save wrote no fixed admin audit event")
	}

	// A refused submission with a sensitive marker is not echoed, and nothing
	// is written to the diagnostics log either.
	const invalidMarker = "Dr Invalid Privacy Marker"
	rec = fx.send(t, http.MethodPost, "/care", url.Values{
		"csrf": {csrf}, "person_id": {itoa64(childID)}, "revision": {"0"},
		"action": {"save"}, "gp_name": {invalidMarker}, "platform_host": {"bad host"},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /care invalid: status %d, want 400", rec.Code)
	}
	if strings.Contains(body(t, rec), invalidMarker) {
		t.Error("the refused care response echoed a care value")
	}
	if strings.Contains(logs.String(), invalidMarker) {
		t.Error("the refused care submission wrote a care value to the log")
	}
	if len(fx.d.flash) != 0 {
		t.Error("the refused care action stored a flash code")
	}
}

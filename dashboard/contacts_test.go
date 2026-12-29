package dashboard

import (
	"bytes"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The synthetic contact values of these tests. They are never printed in a
// failure message.
const (
	contactOwnerCodeA = "60001019906"
	contactOwnerCodeB = "60001029905"
	contactOwnerName  = "Mari Tamm"
	contactOwnerNameB = "Jaan Tamm"
	contactPhoneOne   = "+37250000101"
	contactPhoneTwo   = "+37250000102"
	contactHintPhone  = "+37250000103"
	contactEmailOne   = "owner@example.test"

	// wantContactInvalidText is the fixed sentence of an invalid submission.
	wantContactInvalidText = "The login details are invalid. Nothing was changed."
)

// contactFixture is a dashboard with a logged-in admin, an in-memory broker
// and a log buffer, over a store whose owners the test seeded.
type contactFixture struct {
	d      *Dashboard
	store  *store.Store
	clock  *fakeportal.FakeClock
	broker *taratest.FakeBroker
	cookie string
	logs   *bytes.Buffer
}

// newContactFixture builds a dashboard over a fresh store with the admin
// password already set and the given synthetic owner logins seeded.
func newContactFixture(t *testing.T, seeds ...contactSeed) *contactFixture {
	t.Helper()
	s := openStore(t)
	if err := s.SetAdminHash(testAdminHash, testStart.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash failed")
	}
	unlockTestStore(t, s)
	for i, seed := range seeds {
		seedContactLogin(t, s, seed, testStart.Unix()+int64(i))
	}
	broker := taratest.NewFakeBroker()
	clock := fakeportal.NewFakeClock(testStart)
	var logs bytes.Buffer
	d, err := New(Options{
		Broker:             broker,
		Store:              s,
		Clock:              clock,
		Hosts:              []string{testHost},
		Logger:             slog.New(slog.NewTextHandler(&logs, nil)),
		PasswordIterations: testPasswordIterations,
	})
	if err != nil {
		t.Fatalf("New failed")
	}
	d.SetPasswordCheck(func(hash, password string) bool { return password == testPassword })

	fx := &contactFixture{d: d, store: s, clock: clock, broker: broker, logs: &logs}
	rec := fx.sendHeaders(t, http.MethodPost, "/login", url.Values{"password": {testPassword}}.Encode(), "",
		http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "Origin": {"http://" + testHost}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /login: status %d, want 303", rec.Code)
	}
	c, ok := cookieNamed(rec, adminCookieName)
	if !ok {
		t.Fatal("POST /login: the response carries no session cookie")
	}
	fx.cookie = c.Value
	return fx
}

// contactSeed is one synthetic verified owner login to seed in the store.
type contactSeed struct {
	Service, Code, Name, PhoneHint string
}

// seedContactLogin stores one synthetic verified principal login.
func seedContactLogin(t *testing.T, s *store.Store, seed contactSeed, at int64) {
	t.Helper()
	err := s.SaveLogin(store.Principal{ID: seed.Code, Name: seed.Name}, store.Session{
		Service:     seed.Service,
		UserAgent:   "contact-test",
		ExpiresAt:   at + 3600,
		RefreshedAt: at,
		CreatedAt:   at,
		LoginPerson: true,
		PhoneHint:   seed.PhoneHint,
	})
	if err != nil {
		t.Fatalf("seeding a synthetic owner login failed")
	}
}

// send puts one form request through the whole dashboard. cookie is the
// tb_admin cookie value; "default" in headers is not used. A non-nil form adds
// the dashboard's own Origin unless headers already carry one.
func (fx *contactFixture) send(t *testing.T, method, target string, form url.Values, cookie string) *httptest.ResponseRecorder {
	t.Helper()
	headers := http.Header{}
	body := ""
	if form != nil {
		body = form.Encode()
		headers.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if method == http.MethodPost {
		headers.Set("Origin", "http://"+testHost)
	}
	rec := fx.sendHeaders(t, method, target, body, cookie, headers)
	return rec
}

// sendHeaders puts one raw request through the whole dashboard with exactly
// the headers given.
func (fx *contactFixture) sendHeaders(t *testing.T, method, target, body, cookie string, headers http.Header) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	var req *http.Request
	if reader != nil {
		req = httptest.NewRequest(method, target, reader)
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	req.Host = testHost
	for name, values := range headers {
		for _, v := range values {
			req.Header.Add(name, v)
		}
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: adminCookieName, Value: cookie})
	}
	rec := httptest.NewRecorder()
	fx.d.Handler().ServeHTTP(rec, req)
	return rec
}

// getDetails fetches GET /login-details and returns its text.
func (fx *contactFixture) getDetails(t *testing.T) string {
	t.Helper()
	rec := fx.send(t, http.MethodGet, "/login-details", nil, fx.cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /login-details: status %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET /login-details: Cache-Control %q, want no-store", got)
	}
	return body(t, rec)
}

// owner returns the resolved store contact without printing it in a failure.
func (fx *contactFixture) owner(t *testing.T) store.OwnerContact {
	t.Helper()
	c, err := fx.store.OwnerContact()
	if err != nil {
		t.Fatalf("OwnerContact failed")
	}
	return c
}

// personID returns the internal registry reference of a synthetic person.
func (fx *contactFixture) personID(t *testing.T, code string) int64 {
	t.Helper()
	identity, err := fx.store.KnownIdentity(code)
	if err != nil {
		t.Fatalf("KnownIdentity failed for a seeded person")
	}
	return identity.PersonID
}

// assertOwner compares a resolved contact without printing any value.
func assertOwner(t *testing.T, what string, got, want store.OwnerContact) {
	t.Helper()
	if got.Mode != want.Mode {
		t.Errorf("%s: mode is %q, want %q", what, got.Mode, want.Mode)
	}
	if got.IDCode != want.IDCode {
		t.Errorf("%s: the resolved personal code does not match", what)
	}
	if got.Phone != want.Phone {
		t.Errorf("%s: the resolved phone does not match", what)
	}
	if got.Email != want.Email {
		t.Errorf("%s: the resolved e-mail does not match", what)
	}
	if got.PersonID != want.PersonID {
		t.Errorf("%s: person reference is %d, want %d", what, got.PersonID, want.PersonID)
	}
	if got.Revision != want.Revision {
		t.Errorf("%s: revision is %d, want %d", what, got.Revision, want.Revision)
	}
}

// assertNoMarkers fails without printing the marker or the text.
func assertNoMarkers(t *testing.T, what, text string, markers ...string) {
	t.Helper()
	unescaped := html.UnescapeString(text)
	for _, marker := range markers {
		if marker != "" && (strings.Contains(text, marker) || strings.Contains(unescaped, marker)) {
			t.Errorf("%s contains a contact marker", what)
		}
	}
}

var (
	contactInputTag  = regexp.MustCompile(`<input[^>]*>`)
	contactValueAttr = regexp.MustCompile(`value="([^"]*)"`)
)

// inputTagNamed returns the one input tag named name, or fails the test.
func inputTagNamed(t *testing.T, page, name string) string {
	t.Helper()
	needle := `name="` + name + `"`
	var found []string
	for _, tag := range contactInputTag.FindAllString(page, -1) {
		if strings.Contains(tag, needle) {
			found = append(found, tag)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the page has %d inputs named %q, want 1", len(found), name)
	}
	return found[0]
}

// findInputTag returns the one input tag named name, and whether the page has
// exactly one of them.
func findInputTag(page, name string) (string, bool) {
	needle := `name="` + name + `"`
	var found []string
	for _, tag := range contactInputTag.FindAllString(page, -1) {
		if strings.Contains(tag, needle) {
			found = append(found, tag)
		}
	}
	if len(found) != 1 {
		return "", false
	}
	return found[0], true
}

// inputValueOfTag extracts the value attribute of an input tag.
func inputValueOfTag(t *testing.T, tag string) string {
	t.Helper()
	m := contactValueAttr.FindStringSubmatch(tag)
	if m == nil {
		return ""
	}
	return html.UnescapeString(m[1])
}

// inputValue returns the value attribute of the one input named name.
func inputValue(t *testing.T, page, name string) string {
	t.Helper()
	return inputValueOfTag(t, inputTagNamed(t, page, name))
}

// inputChecked reports whether the input tag named name carries checked.
func inputChecked(t *testing.T, page, name string) bool {
	t.Helper()
	return strings.Contains(inputTagNamed(t, page, name), "checked")
}

// hiddenInputs returns every hidden input tag on the page.
func hiddenInputs(page string) []string {
	var out []string
	for _, tag := range contactInputTag.FindAllString(page, -1) {
		if strings.Contains(tag, `type="hidden"`) {
			out = append(out, tag)
		}
	}
	return out
}

// radioTags returns every radio input tag on the page.
func radioTags(page string) []string {
	var out []string
	for _, tag := range contactInputTag.FindAllString(page, -1) {
		if strings.Contains(tag, `type="radio"`) {
			out = append(out, tag)
		}
	}
	return out
}

// ownerRadioTags returns the candidate owner radios: those with a non-empty
// registry reference.
func ownerRadioTags(t *testing.T, page string) []string {
	t.Helper()
	var out []string
	for _, tag := range radioTags(page) {
		if inputValueOfTag(t, tag) != "" {
			out = append(out, tag)
		}
	}
	return out
}

// manualRadioTag returns the explicit manual-entry radio with an empty
// person_id value, or fails when the page does not offer exactly one.
func manualRadioTag(t *testing.T, page string) string {
	t.Helper()
	var found []string
	for _, tag := range radioTags(page) {
		if strings.Contains(tag, `name="person_id"`) && inputValueOfTag(t, tag) == "" {
			found = append(found, tag)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the page has %d manual-entry radios, want 1", len(found))
	}
	return found[0]
}

// withOwnerConfirmation adds the separate fresh phone confirmation of a changed
// owner to a save form.
func withOwnerConfirmation(form url.Values) url.Values {
	form.Set("confirm_owner_phone", "yes")
	return form
}

// assertNoHiddenValues checks that no hidden input carries any marker.
func assertNoHiddenValues(t *testing.T, page string, markers ...string) {
	t.Helper()
	for _, tag := range hiddenInputs(page) {
		assertNoMarkers(t, "a hidden input", tag, markers...)
	}
}

// assertFixedInvalid checks a refused response: status 400, the fixed sentence,
// no submitted marker echoed and no redirect.
func assertFixedInvalid(t *testing.T, what string, rec *httptest.ResponseRecorder, markers ...string) {
	t.Helper()
	if rec.Code != http.StatusBadRequest {
		t.Errorf("%s: status %d, want 400", what, rec.Code)
	}
	if rec.Header().Get("Location") != "" {
		t.Errorf("%s: refused response sets a redirect", what)
	}
	text := body(t, rec)
	if !strings.Contains(text, wantContactInvalidText) {
		t.Errorf("%s: the fixed error sentence is missing", what)
	}
	assertNoMarkers(t, what, text, markers...)
}

// savedContactForm builds the browser form of the save action.
func savedContactForm(csrf string, revision int64, personID int64, idCode, phone, confirm string) url.Values {
	form := url.Values{
		"csrf":      {csrf},
		"revision":  {fmt.Sprintf("%d", revision)},
		"action":    {"save"},
		"person_id": {""},
		"id_code":   {idCode},
		"phone":     {phone},
	}
	if personID > 0 {
		form.Set("person_id", fmt.Sprintf("%d", personID))
	}
	if confirm != "" {
		form.Set("confirm_phone", confirm)
	}
	return form
}

// saveOnDetails performs one save POST against /login-details.
func (fx *contactFixture) saveOnDetails(t *testing.T, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return fx.send(t, http.MethodPost, "/login-details", form, fx.cookie)
}

// TestAdminPrefillPhoneOnly checks that the owner page shows the resolved
// owner, prefills only the phone (never the manual personal-code input) and
// keeps a portal phone suggestion unconfirmed until an explicit confirmed save.
func TestAdminPrefillPhoneOnly(t *testing.T) {
	fx := newContactFixture(t, contactSeed{
		Service: "health", Code: contactOwnerCodeA, Name: contactOwnerName, PhoneHint: contactHintPhone,
	})
	ownerID := fx.personID(t, contactOwnerCodeA)

	// Before any owner save the suggestion is not a confirmed Mobile-ID phone.
	before := fx.owner(t)
	if before.Phone != "" {
		t.Fatal("a mere portal suggestion was confirmed without an owner save")
	}
	if before.Mode != "auto" {
		t.Fatalf("initial mode is %q, want auto", before.Mode)
	}

	page := fx.getDetails(t)
	if !strings.Contains(page, contactOwnerName) {
		t.Error("the page does not show the resolved owner name")
	}
	if !strings.Contains(page, contactOwnerCodeA) {
		t.Error("the page does not show the resolved personal code")
	}
	if !strings.Contains(page, ">health<") {
		t.Error("the page does not show the learned portal source")
	}
	if got := inputValue(t, page, "phone"); got != contactHintPhone {
		t.Error("the phone input is not prefilled with the suggestion")
	}
	if got := inputValue(t, page, "id_code"); got != "" {
		t.Error("the manual personal-code input is prefilled, want empty")
	}
	if inputChecked(t, page, "confirm_phone") {
		t.Error("the suggestion confirmation box is ticked by default")
	}
	assertNoHiddenValues(t, page, contactOwnerCodeA, contactHintPhone, contactOwnerName)
	if strings.Contains(page, "localStorage") || strings.Contains(page, "sessionStorage") || strings.Contains(page, "indexedDB") {
		t.Error("the page mentions browser storage")
	}

	csrf := csrfOfPage(t, page)
	rev := before.Revision

	// Submitting the suggested number without the affirmative confirmation is
	// refused and changes nothing.
	rec := fx.saveOnDetails(t, savedContactForm(csrf, rev, ownerID, "", contactHintPhone, ""))
	assertFixedInvalid(t, "save suggestion without confirmation", rec)
	assertOwner(t, "after an unconfirmed suggestion", fx.owner(t), before)

	// The suggestion is optional: a blank phone saves the owner without a phone
	// and does not silently confirm the suggestion.
	rec = fx.saveOnDetails(t, savedContactForm(csrf, rev, ownerID, "", "", ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save owner with a blank phone: status %d, want 303", rec.Code)
	}
	if rec.Result().Header.Get("Location") != "/login-details" {
		t.Error("save owner with a blank phone: Location is not the clean GET path")
	}
	noPhone := fx.owner(t)
	if noPhone.Phone != "" {
		t.Error("a blank phone save confirmed the suggestion")
	}
	if noPhone.Mode != "selected" || noPhone.PersonID != ownerID || noPhone.IDCode != contactOwnerCodeA {
		t.Error("the blank phone save did not select the resolved owner")
	}
	assertOwner(t, "after the blank phone save", noPhone, store.OwnerContact{
		Mode: "selected", IDCode: contactOwnerCodeA, PersonID: ownerID, Revision: rev + 1,
	})

	// An affirmative confirmation of the suggested number confirms it.
	page = fx.getDetails(t)
	csrf = csrfOfPage(t, page)
	rev = noPhone.Revision
	rec = fx.saveOnDetails(t, savedContactForm(csrf, rev, ownerID, "", "", "yes"))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("confirm suggested phone: status %d, want 303", rec.Code)
	}
	confirmed := fx.owner(t)
	assertOwner(t, "after confirming the suggestion", confirmed, store.OwnerContact{
		Mode: "selected", IDCode: contactOwnerCodeA, Phone: contactHintPhone, PersonID: ownerID, Revision: rev + 1,
	})

	// The confirmed phone is now shown prefilled, and still no code or phone is
	// copied into a hidden field.
	page = fx.getDetails(t)
	if got := inputValue(t, page, "phone"); got != contactHintPhone {
		t.Error("the confirmed phone is not prefilled")
	}
	if got := inputValue(t, page, "id_code"); got != "" {
		t.Error("the manual personal-code input is prefilled, want empty")
	}
	assertNoHiddenValues(t, page, contactOwnerCodeA, contactHintPhone)
}

// TestNamesakesRequireSelection checks that two plausible owners with the same
// name are offered as distinct choices by registry reference and name/code, and
// that no silent or forged selection is accepted.
func TestNamesakesRequireSelection(t *testing.T) {
	fx := newContactFixture(t,
		contactSeed{Service: "health", Code: contactOwnerCodeA, Name: contactOwnerName},
		contactSeed{Service: "fines", Code: contactOwnerCodeB, Name: contactOwnerName},
	)
	idA := fx.personID(t, contactOwnerCodeA)
	idB := fx.personID(t, contactOwnerCodeB)
	before := fx.owner(t)

	page := fx.getDetails(t)
	if !strings.Contains(page, contactOwnerCodeA) || !strings.Contains(page, contactOwnerCodeB) {
		t.Error("the page does not show both plausible owner codes")
	}
	radios := ownerRadioTags(t, page)
	if len(radios) != 2 {
		t.Fatalf("the page has %d owner choices, want 2", len(radios))
	}
	seen := map[string]bool{}
	for _, tag := range radios {
		value := inputValueOfTag(t, tag)
		if value == fmt.Sprintf("%d", idA) {
			seen["a"] = true
		} else if value == fmt.Sprintf("%d", idB) {
			seen["b"] = true
		}
		if strings.Contains(tag, "checked") {
			t.Error("an ambiguous owner choice is pre-selected")
		}
	}
	if manual := manualRadioTag(t, page); !strings.Contains(manual, "checked") {
		t.Error("manual entry is not the default when no owner is chosen")
	}
	if !seen["a"] || !seen["b"] {
		t.Error("the owner choices do not carry the two distinct registry references")
	}
	if got := inputValue(t, page, "id_code"); got != "" {
		t.Error("the manual personal-code input is not empty")
	}
	for _, tag := range hiddenInputs(page) {
		if strings.Contains(tag, `name="person_id"`) || strings.Contains(tag, `name="id_code"`) {
			t.Error("the ambiguous page copies a personal selector into a hidden field")
		}
	}

	csrf := csrfOfPage(t, page)
	rev := before.Revision

	// No choice and no manual code is refused.
	rec := fx.saveOnDetails(t, savedContactForm(csrf, rev, 0, "", "", ""))
	assertFixedInvalid(t, "save with no owner choice", rec)
	assertOwner(t, "after saving with no owner choice", fx.owner(t), before)

	// A forged registry reference is refused.
	rec = fx.saveOnDetails(t, savedContactForm(csrf, rev, idB+1000, "", "", ""))
	assertFixedInvalid(t, "save with a forged person reference", rec)
	assertOwner(t, "after a forged person reference", fx.owner(t), before)

	// Both selectors at once are refused.
	rec = fx.saveOnDetails(t, savedContactForm(csrf, rev, idA, contactOwnerCodeB, "", ""))
	assertFixedInvalid(t, "save with both selectors", rec)
	assertOwner(t, "after both selectors", fx.owner(t), before)

	// Choosing one namesake by registry reference saves exactly that person.
	rec = fx.saveOnDetails(t, savedContactForm(csrf, rev, idA, "", "", ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save the first namesake: status %d, want 303", rec.Code)
	}
	chosen := fx.owner(t)
	if chosen.Mode != "selected" || chosen.PersonID != idA || chosen.IDCode != contactOwnerCodeA {
		t.Error("the chosen namesake was not stored by its registry reference")
	}

	// The page still offers the way to change owner, with the current choice
	// ticked and the other namesake distinct.
	page = fx.getDetails(t)
	radios = ownerRadioTags(t, page)
	if len(radios) != 2 {
		t.Fatalf("the page after choosing an owner has %d choices, want 2", len(radios))
	}
	checkedA, checkedB := false, false
	for _, tag := range radios {
		if inputValueOfTag(t, tag) == fmt.Sprintf("%d", idA) && strings.Contains(tag, "checked") {
			checkedA = true
		}
		if inputValueOfTag(t, tag) == fmt.Sprintf("%d", idB) && strings.Contains(tag, "checked") {
			checkedB = true
		}
	}
	if !checkedA || checkedB {
		t.Error("the page does not tick only the current owner choice")
	}
	if manual := manualRadioTag(t, page); strings.Contains(manual, "checked") {
		t.Error("manual entry is ticked beside a chosen owner")
	}

	// Changing to the other namesake is accepted without re-entering its code.
	csrf = csrfOfPage(t, page)
	rec = fx.saveOnDetails(t, savedContactForm(csrf, chosen.Revision, idB, "", "", ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("change to the other namesake: status %d, want 303", rec.Code)
	}
	changed := fx.owner(t)
	if changed.PersonID != idB || changed.IDCode != contactOwnerCodeB {
		t.Error("the owner change stored the wrong namesake")
	}
	if changed.Revision != chosen.Revision+1 {
		t.Errorf("revision is %d after the owner change, want %d", changed.Revision, chosen.Revision+1)
	}
}

// TestChangedSelectionRejectsOldPhone checks that a confirmed phone is never
// carried to a changed owner by a stale confirmation, and that a fresh
// confirmation for the new owner is accepted.
func TestChangedSelectionRejectsOldPhone(t *testing.T) {
	fx := newContactFixture(t,
		contactSeed{Service: "health", Code: contactOwnerCodeA, Name: contactOwnerName},
		contactSeed{Service: "fines", Code: contactOwnerCodeB, Name: contactOwnerName},
	)
	idA := fx.personID(t, contactOwnerCodeA)
	idB := fx.personID(t, contactOwnerCodeB)

	page := fx.getDetails(t)
	csrf := csrfOfPage(t, page)
	rev := fx.owner(t).Revision
	rec := fx.saveOnDetails(t, savedContactForm(csrf, rev, idA, "", contactPhoneOne, ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("saving the first owner with a phone: status %d, want 303", rec.Code)
	}
	first := fx.owner(t)
	if first.PersonID != idA || first.Phone != contactPhoneOne {
		t.Error("the first owner's confirmed phone was not stored")
	}

	// The owner page prefills the confirmed phone only in the visible input.
	page = fx.getDetails(t)
	if got := inputValue(t, page, "phone"); got != contactPhoneOne {
		t.Error("the confirmed phone is not prefilled in the phone input")
	}
	assertNoHiddenValues(t, page, contactPhoneOne, contactOwnerCodeA, contactOwnerCodeB)
	csrf = csrfOfPage(t, page)

	// Submitting the same old phone for a changed selection without a fresh
	// confirmation is refused and changes nothing.
	rec = fx.saveOnDetails(t, savedContactForm(csrf, first.Revision, idB, "", contactPhoneOne, ""))
	assertFixedInvalid(t, "owner change carrying the old phone", rec)
	assertOwner(t, "after a refused owner change", fx.owner(t), first)

	// The current owner's suggestion confirmation is not a fresh confirmation
	// for the new owner and is rejected on an owner change.
	rec = fx.saveOnDetails(t, savedContactForm(csrf, first.Revision, idB, "", contactPhoneOne, "yes"))
	assertFixedInvalid(t, "owner change with the previous suggestion confirmation", rec)
	assertOwner(t, "after a rejected suggestion confirmation on owner change", fx.owner(t), first)

	if tag := inputTagNamed(t, page, "confirm_owner_phone"); strings.Contains(tag, "checked") {
		t.Error("the changed-owner confirmation box is ticked by default")
	}

	// Changing the owner with a blank phone is accepted and removes the phone.
	rec = fx.saveOnDetails(t, savedContactForm(csrf, first.Revision, idB, "", "", ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("owner change with a blank phone: status %d, want 303", rec.Code)
	}
	second := fx.owner(t)
	if second.PersonID != idB || second.IDCode != contactOwnerCodeB || second.Phone != "" {
		t.Error("the changed owner did not clear the old phone")
	}

	// A fresh confirmation for the new owner accepts the explicitly confirmed
	// phone.
	page = fx.getDetails(t)
	csrf = csrfOfPage(t, page)
	if _, ok := findInputTag(page, "confirm_owner_phone"); !ok {
		t.Fatal("the owner page offers no separate fresh confirmation for a changed owner")
	}
	rec = fx.saveOnDetails(t, withOwnerConfirmation(savedContactForm(csrf, second.Revision, idB, "", contactPhoneTwo, "")))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("fresh phone confirmation for the new owner: status %d, want 303", rec.Code)
	}
	third := fx.owner(t)
	if third.PersonID != idB || third.Phone != contactPhoneTwo {
		t.Error("the freshly confirmed phone for the new owner was not stored")
	}
	if third.Revision != second.Revision+1 {
		t.Errorf("revision is %d after the fresh confirmation, want %d", third.Revision, second.Revision+1)
	}
}

// TestEditAndClear checks replacing the pair, removing the phone with a blank
// value, clearing without echo, stale revisions, restoring from known
// identities and fixed errors for every invalid submission.
func TestEditAndClear(t *testing.T) {
	fx := newContactFixture(t, contactSeed{
		Service: "health", Code: contactOwnerCodeA, Name: contactOwnerName,
	})
	idA := fx.personID(t, contactOwnerCodeA)

	page := fx.getDetails(t)
	if !strings.Contains(page, ">health<") {
		t.Error("the initial page does not show the learned source")
	}
	if !strings.Contains(page, "Leave blank to remove the phone.") {
		t.Error("the page does not explain that a blank phone removes it")
	}
	if got := inputValue(t, page, "id_code"); got != "" {
		t.Error("the manual personal-code input is prefilled, want empty")
	}
	if got := inputValue(t, page, "phone"); got != "" {
		t.Error("the phone input is prefilled without a stored phone or suggestion")
	}
	assertNoHiddenValues(t, page, contactOwnerCodeA, contactOwnerName)

	csrf := csrfOfPage(t, page)
	rev := fx.owner(t).Revision

	// Save replaces the pair and redirects to the clean GET.
	rec := fx.saveOnDetails(t, savedContactForm(csrf, rev, idA, "", contactPhoneOne, ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("first save: status %d, want 303", rec.Code)
	}
	if rec.Result().Header.Get("Location") != "/login-details" {
		t.Error("first save: Location is not the clean GET path")
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("first save: Cache-Control %q, want no-store", got)
	}
	assertNoMarkers(t, "the save redirect body", body(t, rec), contactOwnerCodeA, contactPhoneOne, contactOwnerName)
	saved := fx.owner(t)
	assertOwner(t, "after the first save", saved, store.OwnerContact{
		Mode: "selected", IDCode: contactOwnerCodeA, Phone: contactPhoneOne, PersonID: idA, Revision: rev + 1,
	})
	rows := auditRows(t, fx.store)
	if len(rows) == 0 {
		t.Fatal("no audit row after a contact save")
	}
	last := rows[0]
	if last.Kind != "admin" || last.Agent != "admin" || last.Tool != "login-details-save" || last.Outcome != "ok" {
		t.Error("the contact save audit row is not the fixed login-details-save admin event")
	}
	for _, field := range []string{last.Kind, last.Agent, last.Service, last.Tool, last.RequestedActor, last.VerifiedActor, last.Outcome} {
		assertNoMarkers(t, "the contact save audit row", field, contactOwnerCodeA, contactPhoneOne, contactOwnerName)
	}

	// Saving again with a phone replacement works.
	page = fx.getDetails(t)
	if got := inputValue(t, page, "phone"); got != contactPhoneOne {
		t.Error("the saved phone is not prefilled in the phone input")
	}
	assertNoHiddenValues(t, page, contactOwnerCodeA, contactPhoneOne)
	csrf = csrfOfPage(t, page)
	rec = fx.saveOnDetails(t, savedContactForm(csrf, saved.Revision, idA, "", contactPhoneTwo, ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("replacement save: status %d, want 303", rec.Code)
	}
	replaced := fx.owner(t)
	assertOwner(t, "after the replacement", replaced, store.OwnerContact{
		Mode: "selected", IDCode: contactOwnerCodeA, Phone: contactPhoneTwo, PersonID: idA, Revision: saved.Revision + 1,
	})

	// A blank phone removes the phone.
	page = fx.getDetails(t)
	csrf = csrfOfPage(t, page)
	rec = fx.saveOnDetails(t, savedContactForm(csrf, replaced.Revision, idA, "", "", ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("phone removal: status %d, want 303", rec.Code)
	}
	removed := fx.owner(t)
	assertOwner(t, "after removing the phone", removed, store.OwnerContact{
		Mode: "selected", IDCode: contactOwnerCodeA, PersonID: idA, Revision: replaced.Revision + 1,
	})

	// Invalid submissions are refused with the one fixed error, never reflect
	// the submitted value and leave the contact alone.
	page = fx.getDetails(t)
	csrf = csrfOfPage(t, page)
	badPhone := "+372bad-phone-marker"
	badCode := "12345bad"
	badForms := []struct {
		name   string
		target string
		form   url.Values
	}{
		{"bad phone", "/login-details", savedContactForm(csrf, removed.Revision, idA, "", badPhone, "")},
		{"short manual code", "/login-details", savedContactForm(csrf, removed.Revision, 0, badCode, "", "")},
		{"both selectors", "/login-details", savedContactForm(csrf, removed.Revision, idA, contactOwnerCodeA, "", "")},
		{"unknown field", "/login-details", func() url.Values {
			f := savedContactForm(csrf, removed.Revision, idA, "", "", "")
			f.Set("extra", "extra-marker")
			return f
		}()},
		{"invalid revision", "/login-details", func() url.Values {
			f := savedContactForm(csrf, removed.Revision, idA, "", "", "")
			f.Set("revision", "not-a-number")
			return f
		}()},
		{"missing action", "/login-details", func() url.Values {
			f := savedContactForm(csrf, removed.Revision, idA, "", "", "")
			f.Del("action")
			return f
		}()},
		{"forged registry reference", "/login-details", savedContactForm(csrf, removed.Revision, idA+5000, "", "", "")},
		{"query parameters", "/login-details?id_code=query-marker", savedContactForm(csrf, removed.Revision, idA, "", "", "")},
	}
	for _, tc := range badForms {
		rec := fx.send(t, http.MethodPost, tc.target, tc.form, fx.cookie)
		assertFixedInvalid(t, tc.name, rec, badPhone, badCode, "extra-marker", "query-marker")
		assertOwner(t, "after refused "+tc.name, fx.owner(t), removed)
	}

	// Repeated values and an oversized form are refused too.
	dupPhone := savedContactForm(csrf, removed.Revision, idA, "", contactPhoneOne, "")
	dupPhone.Add("phone", contactPhoneTwo)
	assertFixedInvalid(t, "repeated phone parameter", fx.saveOnDetails(t, dupPhone), contactPhoneOne, contactPhoneTwo)
	dupAction := savedContactForm(csrf, removed.Revision, idA, "", "", "")
	dupAction.Add("action", "clear")
	assertFixedInvalid(t, "repeated action parameter", fx.saveOnDetails(t, dupAction))
	oversized := savedContactForm(csrf, removed.Revision, idA, "", "", "")
	oversized.Set("id_code", strings.Repeat("9", 5000))
	assertFixedInvalid(t, "oversized form", fx.saveOnDetails(t, oversized))
	assertOwner(t, "after repeated and oversized forms", fx.owner(t), removed)

	// A GET with query parameters is refused and never echoes them.
	rec = fx.send(t, http.MethodGet, "/login-details?phone=query-marker", nil, fx.cookie)
	assertFixedInvalid(t, "GET with query parameters", rec, "query-marker")

	// Clearing erases both values and needs no existing value in the form.
	page = fx.getDetails(t)
	csrf = csrfOfPage(t, page)
	clearForm := url.Values{
		"csrf":     {csrf},
		"revision": {fmt.Sprintf("%d", removed.Revision)},
		"action":   {"clear"},
	}
	rec = fx.send(t, http.MethodPost, "/login-details", clearForm, fx.cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("clear: status %d, want 303", rec.Code)
	}
	if rec.Result().Header.Get("Location") != "/login-details" {
		t.Error("clear: Location is not the clean GET path")
	}
	if got := body(t, rec); got != "" {
		t.Error("the clear redirect echoed a body")
	}
	cleared := fx.owner(t)
	assertOwner(t, "after the clear", cleared, store.OwnerContact{Mode: "cleared", Revision: removed.Revision + 1})
	last = auditRows(t, fx.store)[0]
	if last.Kind != "admin" || last.Agent != "admin" || last.Tool != "login-details-clear" || last.Outcome != "ok" {
		t.Error("the clear audit row is not the fixed login-details-clear admin event")
	}

	// The page after a clear offers an explicit restore from known identities,
	// shows no stored value and never hides a credential.
	page = fx.getDetails(t)
	if !strings.Contains(page, "No push details are stored.") {
		t.Error("the cleared page does not say that no push details are stored")
	}
	if !strings.Contains(page, contactOwnerCodeA) || !strings.Contains(page, contactOwnerName) {
		t.Error("the cleared page does not offer the known identity to restore")
	}
	if radios := ownerRadioTags(t, page); len(radios) != 1 || strings.Contains(radios[0], "checked") {
		t.Error("the cleared page does not offer an unchecked explicit restore choice")
	}
	if manual := manualRadioTag(t, page); !strings.Contains(manual, "checked") {
		t.Error("the cleared page does not default to manual entry")
	}
	if got := inputValue(t, page, "phone"); got != "" {
		t.Error("the cleared page prefilled a phone")
	}
	if got := inputValue(t, page, "id_code"); got != "" {
		t.Error("the cleared page prefilled a personal code")
	}
	assertNoHiddenValues(t, page, contactOwnerCodeA, contactOwnerName, contactPhoneOne, contactPhoneTwo)

	// A stale save or clear cannot resurrect the old selection.
	oldPage := page
	oldCSRF := csrfOfPage(t, oldPage)
	rec = fx.saveOnDetails(t, savedContactForm(oldCSRF, removed.Revision, idA, "", contactPhoneOne, ""))
	assertFixedInvalid(t, "stale save after clear", rec)
	rec = fx.send(t, http.MethodPost, "/login-details", url.Values{
		"csrf":     {oldCSRF},
		"revision": {fmt.Sprintf("%d", removed.Revision)},
		"action":   {"clear"},
	}, fx.cookie)
	assertFixedInvalid(t, "stale clear after clear", rec)
	assertOwner(t, "after stale writes", fx.owner(t), cleared)

	// The explicit restore from the known identity works with the current
	// revision and no re-entry of the personal code.
	csrf = csrfOfPage(t, page)
	rec = fx.saveOnDetails(t, savedContactForm(csrf, cleared.Revision, idA, "", "", ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("restore from known identities: status %d, want 303", rec.Code)
	}
	restored := fx.owner(t)
	assertOwner(t, "after the restore", restored, store.OwnerContact{
		Mode: "selected", IDCode: contactOwnerCodeA, PersonID: idA, Revision: cleared.Revision + 1,
	})

	// A manual known code is resolved server-side to its registry reference, and
	// a blank phone still removes the phone.
	page = fx.getDetails(t)
	csrf = csrfOfPage(t, page)
	rec = fx.saveOnDetails(t, savedContactForm(csrf, restored.Revision, 0, contactOwnerCodeA, contactPhoneTwo, ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save by a known manual code: status %d, want 303", rec.Code)
	}
	byCode := fx.owner(t)
	assertOwner(t, "after saving by a known code", byCode, store.OwnerContact{
		Mode: "selected", IDCode: contactOwnerCodeA, Phone: contactPhoneTwo, PersonID: idA, Revision: restored.Revision + 1,
	})
	page = fx.getDetails(t)
	csrf = csrfOfPage(t, page)
	rec = fx.saveOnDetails(t, savedContactForm(csrf, byCode.Revision, 0, contactOwnerCodeA, "", ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("remove phone by known code: status %d, want 303", rec.Code)
	}
	if got := fx.owner(t).Phone; got != "" {
		t.Error("a blank phone did not remove the phone")
	}
}

// TestContactAdminOnly checks that /login-details is reachable only with an
// admin session, the dashboard's own Origin and the session's CSRF token, and
// that every refused request changes nothing.
func TestContactAdminOnly(t *testing.T) {
	fx := newContactFixture(t, contactSeed{
		Service: "health", Code: contactOwnerCodeA, Name: contactOwnerName,
	})
	idA := fx.personID(t, contactOwnerCodeA)
	before := fx.owner(t)

	// Without a session the page redirects to the login page and the POST is
	// refused without touching the store.
	rec := fx.send(t, http.MethodGet, "/login-details", nil, "")
	if rec.Code != http.StatusSeeOther {
		t.Errorf("unauthenticated GET: status %d, want 303", rec.Code)
	}
	if rec.Result().Header.Get("Location") != "/login" {
		t.Error("unauthenticated GET: Location is not the login page")
	}
	assertNoMarkers(t, "the unauthenticated GET body", body(t, rec), contactOwnerCodeA, contactOwnerName, contactPhoneOne)

	req := url.Values{
		"csrf": {"not-a-token"}, "revision": {fmt.Sprintf("%d", before.Revision)},
		"action": {"save"}, "person_id": {fmt.Sprintf("%d", idA)}, "phone": {contactPhoneOne},
	}
	rec = fx.send(t, http.MethodPost, "/login-details", req, "")
	if rec.Code != http.StatusSeeOther {
		t.Errorf("unauthenticated POST: status %d, want 303", rec.Code)
	}
	if rec.Result().Header.Get("Location") != "/login" {
		t.Error("unauthenticated POST: Location is not the login page")
	}
	assertNoMarkers(t, "the unauthenticated POST body", body(t, rec), contactOwnerCodeA, contactOwnerName, contactPhoneOne)
	assertOwner(t, "after an unauthenticated POST", fx.owner(t), before)

	// With a session, the admin page works and links itself in the layout.
	page := fx.getDetails(t)
	if !strings.Contains(page, `href="/login-details"`) {
		t.Error("the admin navigation has no login-details link")
	}
	csrf := csrfOfPage(t, page)

	validForm := func() url.Values {
		return url.Values{
			"csrf":      {csrf},
			"revision":  {fmt.Sprintf("%d", before.Revision)},
			"action":    {"save"},
			"person_id": {fmt.Sprintf("%d", idA)},
			"phone":     {contactPhoneOne},
		}
	}

	// Cross-origin and Origin-less POSTs are refused by the outer guard.
	bodyText := validForm().Encode()
	base := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}
	withOrigin := func(origins ...string) http.Header {
		h := base.Clone()
		for _, o := range origins {
			h.Add("Origin", o)
		}
		return h
	}
	originCases := []struct {
		name    string
		headers http.Header
	}{
		{"foreign origin", withOrigin("http://evil.example")},
		{"missing origin", withOrigin()},
		{"null origin", withOrigin("null")},
		{"two origins", withOrigin("http://"+testHost, "http://evil.example")},
	}
	for _, tc := range originCases {
		rec := fx.sendHeaders(t, http.MethodPost, "/login-details", bodyText, fx.cookie, tc.headers)
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST with %s: status %d, want 403", tc.name, rec.Code)
			continue
		}
		if got := strings.TrimSpace(body(t, rec)); got != forbiddenText {
			t.Errorf("POST with %s: body is not the fixed forbidden text", tc.name)
		}
		assertOwner(t, "after POST with "+tc.name, fx.owner(t), before)
	}

	// A session without the CSRF token, or with the wrong one, is refused.
	csrfCases := []struct {
		name string
		form url.Values
	}{
		{"no csrf field", func() url.Values {
			f := validForm()
			f.Del("csrf")
			return f
		}()},
		{"empty csrf", func() url.Values {
			f := validForm()
			f.Set("csrf", "")
			return f
		}()},
		{"wrong csrf", func() url.Values {
			f := validForm()
			f.Set("csrf", "not-the-token")
			return f
		}()},
		{"repeated csrf", func() url.Values {
			f := validForm()
			f.Add("csrf", csrf)
			return f
		}()},
	}
	for _, tc := range csrfCases {
		rec := fx.send(t, http.MethodPost, "/login-details", tc.form, fx.cookie)
		if tc.name == "repeated csrf" {
			if rec.Code != http.StatusBadRequest {
				t.Errorf("POST with %s: status %d, want 400", tc.name, rec.Code)
			}
			assertFixedInvalid(t, "POST with "+tc.name, rec)
		} else {
			if rec.Code != http.StatusForbidden {
				t.Errorf("POST with %s: status %d, want 403", tc.name, rec.Code)
				continue
			}
			if got := strings.TrimSpace(body(t, rec)); got != forbiddenText {
				t.Errorf("POST with %s: body is not the fixed forbidden text", tc.name)
			}
		}
		assertOwner(t, "after POST with "+tc.name, fx.owner(t), before)
	}

	// None of the refused requests wrote a contact audit row.
	for _, row := range auditRows(t, fx.store) {
		if row.Tool == "login-details-save" || row.Tool == "login-details-clear" {
			t.Error("a refused request wrote a login-details audit row")
		}
	}

	// A same-origin admin request with the session's token succeeds.
	rec = fx.send(t, http.MethodPost, "/login-details", validForm(), fx.cookie)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("admin save: status %d, want 303", rec.Code)
	}
	if got := fx.owner(t); got.Phone != contactPhoneOne {
		t.Error("the admin save did not store the confirmed phone")
	}
}

// TestContactSuggestionOwnerChange checks that checking the current owner's
// suggestion cannot transfer that owner's phone to a newly chosen owner.
func TestContactSuggestionOwnerChange(t *testing.T) {
	fx := newContactFixture(t,
		contactSeed{Service: "health", Code: contactOwnerCodeA, Name: contactOwnerName, PhoneHint: contactHintPhone},
		contactSeed{Service: "fines", Code: contactOwnerCodeB, Name: contactOwnerNameB},
	)
	idA := fx.personID(t, contactOwnerCodeA)
	idB := fx.personID(t, contactOwnerCodeB)

	page := fx.getDetails(t)
	csrf := csrfOfPage(t, page)
	rev := fx.owner(t).Revision
	rec := fx.saveOnDetails(t, savedContactForm(csrf, rev, idA, "", contactPhoneOne, ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("saving the first owner with a phone: status %d, want 303", rec.Code)
	}
	first := fx.owner(t)
	if first.PersonID != idA || first.Phone != contactPhoneOne {
		t.Error("the first owner's confirmed phone was not stored")
	}

	// The page shows the suggestion for the current owner and prefills the
	// confirmed phone. Ticking the suggestion while choosing the other owner
	// must be refused, not treated as fresh confirmation nor as permission to
	// transfer the old phone.
	page = fx.getDetails(t)
	if _, ok := findInputTag(page, "confirm_phone"); !ok {
		t.Fatal("the page offers no suggestion confirmation for the current owner")
	}
	csrf = csrfOfPage(t, page)
	rec = fx.saveOnDetails(t, savedContactForm(csrf, first.Revision, idB, "", contactPhoneOne, "yes"))
	assertFixedInvalid(t, "owner change with the previous owner's suggestion confirmation", rec)
	assertOwner(t, "after checking the previous owner's suggestion on an owner change", fx.owner(t), first)
}

// TestContactSuggestionOverridesPrefill checks that an affirmative suggestion
// confirmation resolves exclusively from the current owner's stored hint, even
// when a different confirmed phone is prefilled in the phone input.
func TestContactSuggestionOverridesPrefill(t *testing.T) {
	fx := newContactFixture(t, contactSeed{
		Service: "health", Code: contactOwnerCodeA, Name: contactOwnerName, PhoneHint: contactHintPhone,
	})
	idA := fx.personID(t, contactOwnerCodeA)

	page := fx.getDetails(t)
	csrf := csrfOfPage(t, page)
	rev := fx.owner(t).Revision
	rec := fx.saveOnDetails(t, savedContactForm(csrf, rev, idA, "", contactPhoneOne, ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("saving a confirmed phone beside a suggestion: status %d, want 303", rec.Code)
	}
	saved := fx.owner(t)
	if saved.Phone != contactPhoneOne {
		t.Error("the confirmed phone was not stored")
	}

	// The visible phone input carries the confirmed phone, which differs from
	// the suggestion. Confirming the suggestion must store the hint, not the
	// prefilled confirmed phone.
	page = fx.getDetails(t)
	if got := inputValue(t, page, "phone"); got != contactPhoneOne {
		t.Error("the confirmed phone is not prefilled in the phone input")
	}
	if _, ok := findInputTag(page, "confirm_phone"); !ok {
		t.Fatal("the page offers no suggestion confirmation")
	}
	csrf = csrfOfPage(t, page)
	rec = fx.saveOnDetails(t, savedContactForm(csrf, saved.Revision, idA, "", contactPhoneOne, "yes"))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("confirming the suggestion beside a prefilled confirmed phone: status %d, want 303", rec.Code)
	}
	confirmed := fx.owner(t)
	if confirmed.Mode != "selected" || confirmed.PersonID != idA || confirmed.Phone != contactHintPhone {
		t.Error("confirming the suggestion did not store the current owner's stored hint")
	}
	if confirmed.Revision != saved.Revision+1 {
		t.Errorf("revision is %d after confirming the suggestion, want %d", confirmed.Revision, saved.Revision+1)
	}
}

// TestContactMalformedForm checks that a malformed urlencoded body is rejected
// with the fixed error before anything is written, not silently parsed.
func TestContactMalformedForm(t *testing.T) {
	fx := newContactFixture(t, contactSeed{
		Service: "health", Code: contactOwnerCodeA, Name: contactOwnerName,
	})
	idA := fx.personID(t, contactOwnerCodeA)
	before := fx.owner(t)
	page := fx.getDetails(t)
	csrf := csrfOfPage(t, page)
	body := "csrf=" + url.QueryEscape(csrf) +
		"&revision=" + fmt.Sprintf("%d", before.Revision) +
		"&action=save&person_id=" + fmt.Sprintf("%d", idA) + "&phone=%zz"
	headers := http.Header{
		"Content-Type": {"application/x-www-form-urlencoded"},
		"Origin":       {"http://" + testHost},
	}
	rec := fx.sendHeaders(t, http.MethodPost, "/login-details", body, fx.cookie, headers)
	assertFixedInvalid(t, "malformed percent escape in the form", rec, "%zz")
	assertOwner(t, "after a malformed form", fx.owner(t), before)
}

// TestManualEntrySelection checks that the rendered form offers an explicit
// manual-entry radio with an empty person_id, so a preselected owner can be
// deselected and a manual personal code submitted alone.
func TestManualEntrySelection(t *testing.T) {
	fx := newContactFixture(t, contactSeed{
		Service: "health", Code: contactOwnerCodeA, Name: contactOwnerName,
	})
	idA := fx.personID(t, contactOwnerCodeA)
	before := fx.owner(t)

	page := fx.getDetails(t)
	ownerRadios := ownerRadioTags(t, page)
	if len(ownerRadios) != 1 || !strings.Contains(ownerRadios[0], "checked") {
		t.Fatal("the single known owner is not the preselected candidate radio")
	}
	manual := manualRadioTag(t, page)
	if strings.Contains(manual, "checked") {
		t.Error("the manual-entry radio is ticked beside a preselected owner")
	}

	// Selecting the manual radio (person_id empty) and typing an unknown
	// personal code submits only the manual selector.
	csrf := csrfOfPage(t, page)
	form := savedContactForm(csrf, before.Revision, 0, contactOwnerCodeB, "", "")
	rec := fx.saveOnDetails(t, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("manual selection through the rendered form: status %d, want 303", rec.Code)
	}
	got := fx.owner(t)
	if got.Mode != "selected" || got.PersonID != 0 || got.IDCode != contactOwnerCodeB {
		t.Error("the manual selection was not stored alone")
	}
	if got.PersonID == idA {
		t.Error("the preselected owner was submitted alongside the manual code")
	}
}

// TestRetainedOwnerMetadata checks that a selected owner who ceases to be a
// current candidate keeps the learned display name and sources from the
// registry, and the page does not claim their code was never proved.
func TestRetainedOwnerMetadata(t *testing.T) {
	fx := newContactFixture(t, contactSeed{
		Service: "health", Code: contactOwnerCodeA, Name: contactOwnerName,
	})
	idA := fx.personID(t, contactOwnerCodeA)
	page := fx.getDetails(t)
	csrf := csrfOfPage(t, page)
	rec := fx.saveOnDetails(t, savedContactForm(csrf, fx.owner(t).Revision, idA, "", "", ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("selecting the owner: status %d, want 303", rec.Code)
	}
	if fx.owner(t).PersonID != idA {
		t.Fatal("the selected owner was not stored")
	}

	// A different principal replaces the service's current principal, so the
	// retained selected owner is no longer a current candidate.
	seedContactLogin(t, fx.store, contactSeed{
		Service: "health", Code: contactOwnerCodeB, Name: contactOwnerNameB,
	}, testStart.Unix()+20)
	form, err := fx.store.ContactForm()
	if err != nil {
		t.Fatal("ContactForm failed after replacing the principal")
	}
	for _, candidate := range form.Candidates {
		if candidate.PersonID == idA {
			t.Fatal("the fixture still lists the retained owner as a current candidate")
		}
	}
	if form.Contact.PersonID != idA {
		t.Fatal("the fixture lost the retained selected owner")
	}

	page = fx.getDetails(t)
	if !strings.Contains(page, contactOwnerName) {
		t.Error("the retained owner lost their learned display name")
	}
	if !strings.Contains(page, contactOwnerCodeA) {
		t.Error("the retained owner's personal code is missing")
	}
	if strings.Contains(page, "No portal has proved this personal code yet.") {
		t.Error("the page falsely says no portal proved the retained owner's code")
	}
}

// TestNoPublicContactEcho checks that contact values never reach public pages,
// other owner pages, installer responses, redirects, URLs, audit rows or logs,
// and that a failed POST reflects none of the submitted values.
func TestNoPublicContactEcho(t *testing.T) {
	fx := newContactFixture(t, contactSeed{
		Service: "health", Code: contactOwnerCodeA, Name: contactOwnerName, PhoneHint: contactHintPhone,
	})
	idA := fx.personID(t, contactOwnerCodeA)
	markers := []string{contactOwnerCodeA, contactOwnerName, contactHintPhone, contactPhoneOne, contactPhoneTwo}

	// Save a confirmed phone so the fixture has every value stored.
	page := fx.getDetails(t)
	csrf := csrfOfPage(t, page)
	rec := fx.saveOnDetails(t, savedContactForm(csrf, fx.owner(t).Revision, idA, "", contactPhoneOne, ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("seeding a saved phone through the page: status %d, want 303", rec.Code)
	}
	if got := body(t, rec); got != "" {
		t.Error("a successful save echoed a response body")
	}
	if rec.Result().Header.Get("Location") != "/login-details" {
		t.Error("a successful save: Location is not the clean GET path")
	}

	// The admin page itself may show the resolved values; this proves the
	// fixture has them.
	page = fx.getDetails(t)
	if !strings.Contains(page, contactOwnerCodeA) || !strings.Contains(page, contactOwnerName) {
		t.Error("the admin page does not show the resolved owner values")
	}
	// It stores nothing in the browser.
	for _, forbidden := range []string{"localStorage", "sessionStorage", "indexedDB", "document.cookie"} {
		if strings.Contains(page, forbidden) {
			t.Errorf("the admin page mentions %q", forbidden)
		}
	}

	// Public and unauthenticated surfaces carry no contact value.
	publicPaths := []string{"/login", "/setup"}
	for _, path := range publicPaths {
		rec := fx.send(t, http.MethodGet, path, nil, "")
		if rec.Code != http.StatusSeeOther && rec.Code != http.StatusOK {
			t.Errorf("GET %s without a session: status %d, want a public answer", path, rec.Code)
		}
		assertNoMarkers(t, "GET "+path, body(t, rec), markers...)
		assertNoMarkers(t, "the Location of GET "+path, rec.Result().Header.Get("Location"), markers...)
	}

	// Unauthenticated requests to the owner page redirect cleanly with no echo.
	for _, r := range []struct {
		label, method, target string
		form                  url.Values
	}{
		{"unauthenticated page GET", http.MethodGet, "/login-details", nil},
		{"unauthenticated GET with query", http.MethodGet, "/login-details?phone=" + contactPhoneOne, nil},
		{"unauthenticated page POST", http.MethodPost, "/login-details", url.Values{
			"csrf": {"x"}, "revision": {"1"}, "action": {"save"},
			"person_id": {fmt.Sprintf("%d", idA)}, "phone": {contactPhoneOne}, "id_code": {contactOwnerCodeA},
		}},
	} {
		rec := fx.send(t, r.method, r.target, r.form, "")
		if rec.Code != http.StatusSeeOther {
			t.Errorf("%s: status %d, want 303", r.label, rec.Code)
			continue
		}
		if rec.Result().Header.Get("Location") != "/login" {
			t.Errorf("%s: Location is not the login page", r.label)
		}
		assertNoMarkers(t, "the body of "+r.label, body(t, rec), markers...)
		assertNoMarkers(t, "the Location of "+r.label, rec.Result().Header.Get("Location"), markers...)
	}

	// Other authenticated owner pages and installer responses carry no contact
	// value.
	for _, path := range []string{"/", "/tokens", "/audit", "/password", "/api/grants"} {
		rec := fx.send(t, http.MethodGet, path, nil, fx.cookie)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s as the admin: status %d, want 200", path, rec.Code)
			continue
		}
		assertNoMarkers(t, "GET "+path, body(t, rec), markers...)
		assertNoMarkers(t, "the Location of GET "+path, rec.Result().Header.Get("Location"), markers...)
	}

	// A failed POST reflects none of the submitted values, not even an invalid
	// one, and writes nothing.
	before := fx.owner(t)
	page = fx.getDetails(t)
	csrf = csrfOfPage(t, page)
	badMarker := "+372bad-stale-echo"
	rec = fx.saveOnDetails(t, savedContactForm(csrf, before.Revision, idA, "", badMarker, ""))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid POST: status %d, want 400", rec.Code)
	}
	refused := body(t, rec)
	if !strings.Contains(refused, wantContactInvalidText) {
		t.Error("invalid POST: the fixed error sentence is missing")
	}
	assertNoMarkers(t, "the invalid POST response", refused, badMarker)
	if rec.Result().Header.Get("Location") != "" {
		t.Error("invalid POST sets a redirect, want no redirect")
	}
	assertOwner(t, "after the invalid POST", fx.owner(t), before)

	// A POST carrying contact values in the query string is refused without
	// reflecting them.
	rec = fx.send(t, http.MethodPost, "/login-details?phone=query-form-marker", savedContactForm(csrf, before.Revision, idA, "", "", ""), fx.cookie)
	assertFixedInvalid(t, "POST with query parameters", rec, "query-form-marker")
	assertOwner(t, "after the query POST", fx.owner(t), before)

	// Audit rows and logs carry no contact value.
	for _, row := range auditRows(t, fx.store) {
		line := fmt.Sprintf("%d|%s|%s|%s|%s|%s|%s|%s|%d|%d",
			row.ID, row.Kind, row.Agent, row.Service, row.Tool, row.RequestedActor, row.VerifiedActor, row.Outcome, row.At, row.FinishedAt)
		assertNoMarkers(t, "an audit row", line, markers...)
	}
	assertNoMarkers(t, "the dashboard access log", fx.logs.String(), markers...)
}

// TestContactsEmail checks the booking e-mail field of the Contacts page: a
// form round trip stores and shows it, and an invalid value shows the fixed
// error while keeping the old value.
func TestContactsEmail(t *testing.T) {
	fx := newContactFixture(t, contactSeed{
		Service: "health", Code: contactOwnerCodeA, Name: contactOwnerName,
	})
	idA := fx.personID(t, contactOwnerCodeA)
	before := fx.owner(t)

	page := fx.getDetails(t)
	if !strings.Contains(page, "used to confirm appointment bookings") {
		t.Error("the page does not say what the booking e-mail is used for")
	}
	if got := inputValue(t, page, "email"); got != "" {
		t.Error("the email input is prefilled without a stored e-mail")
	}
	csrf := csrfOfPage(t, page)

	form := savedContactForm(csrf, before.Revision, idA, "", contactPhoneOne, "")
	form.Set("email", contactEmailOne)
	rec := fx.saveOnDetails(t, form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("saving a booking e-mail: status %d, want 303", rec.Code)
	}
	saved := fx.owner(t)
	if saved.Email != contactEmailOne {
		t.Error("the booking e-mail was not stored")
	}
	if saved.Phone != contactPhoneOne {
		t.Error("saving the booking e-mail dropped the phone")
	}
	assertOwner(t, "after saving the booking e-mail", saved, store.OwnerContact{
		Mode: "selected", IDCode: contactOwnerCodeA, Phone: contactPhoneOne, Email: contactEmailOne,
		PersonID: idA, Revision: before.Revision + 1,
	})

	page = fx.getDetails(t)
	if got := inputValue(t, page, "email"); got != contactEmailOne {
		t.Error("the stored booking e-mail is not prefilled in the email input")
	}

	// An invalid e-mail shows the fixed error, reflects nothing and keeps the
	// old value.
	badEmail := "not-an-email-marker"
	csrf = csrfOfPage(t, page)
	badForm := savedContactForm(csrf, saved.Revision, idA, "", contactPhoneOne, "")
	badForm.Set("email", badEmail)
	rec = fx.saveOnDetails(t, badForm)
	assertFixedInvalid(t, "invalid booking e-mail", rec, badEmail)
	assertOwner(t, "after an invalid booking e-mail", fx.owner(t), saved)
	if got := inputValue(t, fx.getDetails(t), "email"); got != contactEmailOne {
		t.Error("the old booking e-mail is not kept after an invalid submission")
	}
}

package dashboard

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/EmpiresHQ/tara-broker/store"
)

// The owner login details page is the one place the owner edits the push
// contact details: the personal code and the optional Mobile-ID phone. It is
// reachable only with an admin session, answers only to the dashboard's own
// Origin and CSRF token, rejects query strings, reads one bounded form with
// single values, compares the revision and never echoes an invalid submission.
// The store writes the fixed admin audit event in the same transaction as the
// value; no contact value reaches a log line, a URL, a redirect or a hidden
// copy of a saved credential.

const (
	// contactPath is the page's only URL. It carries no query.
	contactPath = "/login-details"
	// contactFormLimit is the largest form this page reads: 4 KiB.
	contactFormLimit = 4 << 10
	// contactActionSave and contactActionClear are the two form actions.
	contactActionSave  = "save"
	contactActionClear = "clear"
	// contactConfirmValue is the one affirmative value of the suggestion box.
	contactConfirmValue = "yes"

	// contactInvalidText is the fixed error of every invalid or stale
	// submission. It never describes what was submitted.
	contactInvalidText = "The login details are invalid. Nothing was changed."
)

// maxPageFormBytes bounds the body of a page POST before the CSRF guard parses
// the form, so that a page route can never be made to read an unbounded body.
// The login details page applies its own stricter limit of four KiB.
const maxPageFormBytes = 64 << 10

// withPageFormLimit bounds every page POST body before the CSRF guard reads it.
func (d *Dashboard) withPageFormLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, maxPageFormBytes)
		}
		next.ServeHTTP(w, r)
	})
}

// withLoginDetailsFormGuard applies the login details page's own 4 KiB bound
// and parses the form before the CSRF guard does, so a malformed or oversized
// body is refused explicitly instead of being silently half-parsed.
func (d *Dashboard) withLoginDetailsFormGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == contactPath {
			r.Body = http.MaxBytesReader(w, r.Body, contactFormLimit)
			if err := r.ParseForm(); err != nil {
				d.contactInvalid(w, r)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// contactPage is what contacts.html renders.
type contactPage struct {
	Error string
	// Resolution is the saved or automatically resolved owner. Set is false
	// when no owner is known yet or the contact was cleared.
	Resolution contactResolution
	// Candidates are the proven owner choices, distinct by registry reference.
	Candidates []contactCandidateView
	// PhoneSuggestion is the portal's unconfirmed suggestion for the current
	// owner. It is empty when there is no suggestion or after a clear.
	PhoneSuggestion string
	// PhoneValue is what the visible phone input carries. It is prefilled from
	// the confirmed phone or else the suggestion, never copied into a hidden
	// field, and never a personal code.
	PhoneValue string
	// EmailValue is the stored booking e-mail, prefilled in the visible email
	// input and never copied into a hidden field.
	EmailValue string
	Revision   int64
	Cleared    bool
	// ManualChecked is true when no candidate owner radio is preselected, so
	// the explicit manual-entry radio is the one active choice.
	ManualChecked bool
	SaveButton    string
}

// contactResolution is the resolved owner code, name and learned sources.
type contactResolution struct {
	Set     bool
	Name    string
	Code    string
	Sources []contactSourceView
}

// contactCandidateView is one owner choice of the form.
type contactCandidateView struct {
	PersonID int64
	Name     string
	Code     string
	Checked  bool
	Sources  []contactSourceView
}

// contactSourceView is one learned portal source of a known person.
type contactSourceView struct {
	Service string
	Role    string
	Name    string
}

// contactSources converts registry sources to view values.
func contactSources(sources []store.IdentitySource) []contactSourceView {
	out := make([]contactSourceView, 0, len(sources))
	for _, s := range sources {
		out = append(out, contactSourceView{Service: s.Service, Role: s.Role, Name: s.Name})
	}
	return out
}

// newContactPage turns the store's internal contact form model into the page.
// identities is the whole registry snapshot, so the retained selection keeps
// its learned name and sources even when it is no longer a current candidate.
func newContactPage(form store.ContactForm, identities []store.KnownIdentity) contactPage {
	contact := form.Contact
	page := contactPage{
		PhoneSuggestion: form.PhoneHint,
		EmailValue:      contact.Email,
		Revision:        contact.Revision,
		Cleared:         contact.Mode == "cleared",
		SaveButton:      "Save login details",
	}
	anyCandidateChecked := false
	for _, candidate := range form.Candidates {
		view := contactCandidateView{
			PersonID: candidate.PersonID,
			Name:     candidate.Name,
			Code:     candidate.IDCode,
			Sources:  contactSources(candidate.Sources),
		}
		if contact.Mode != "cleared" {
			if contact.PersonID != 0 && contact.PersonID == candidate.PersonID {
				view.Checked = true
			} else if contact.PersonID == 0 && contact.IDCode != "" && contact.IDCode == candidate.IDCode {
				view.Checked = true
			}
		}
		if view.Checked {
			anyCandidateChecked = true
		}
		page.Candidates = append(page.Candidates, view)
	}
	page.ManualChecked = !anyCandidateChecked
	if contact.Mode != "cleared" && contact.IDCode != "" {
		page.Resolution.Set = true
		page.Resolution.Code = contact.IDCode
		if identity, ok := findContactIdentity(identities, contact.PersonID, contact.IDCode); ok {
			page.Resolution.Name = identity.Name
			page.Resolution.Sources = contactSources(identity.Sources)
		} else {
			for _, candidate := range form.Candidates {
				if candidate.IDCode == contact.IDCode || (contact.PersonID != 0 && candidate.PersonID == contact.PersonID) {
					page.Resolution.Name = candidate.Name
					page.Resolution.Sources = contactSources(candidate.Sources)
					break
				}
			}
		}
	}
	switch {
	case contact.Phone != "":
		page.PhoneValue = contact.Phone
	case contact.Mode != "cleared":
		page.PhoneValue = form.PhoneHint
	}
	if page.Cleared && len(page.Candidates) > 0 {
		page.SaveButton = "Restore from known identities"
	}
	return page
}

// findContactIdentity looks a retained selection up in the registry snapshot by
// its internal reference first and by personal code second.
func findContactIdentity(identities []store.KnownIdentity, personID int64, idCode string) (store.KnownIdentity, bool) {
	if personID > 0 {
		for _, identity := range identities {
			if identity.PersonID == personID {
				return identity, true
			}
		}
	}
	if idCode != "" {
		for _, identity := range identities {
			if identity.IDCode == idCode {
				return identity, true
			}
		}
	}
	return store.KnownIdentity{}, false
}

// renderContactPage loads the current contact and renders the page, with a
// fixed written error sentence when errText is not empty. It never puts an
// error from the store in the page or the log.
func (d *Dashboard) renderContactPage(w http.ResponseWriter, r *http.Request, status int, errText string) {
	form, err := d.store.ContactForm()
	if err != nil {
		d.logger.Error("dashboard: cannot read the login details")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	identities, err := d.store.KnownIdentities()
	if err != nil {
		d.logger.Error("dashboard: cannot read the login details")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	page := newContactPage(form, identities)
	page.Error = errText
	d.render(w, r, status, "contacts", page)
}

// contactInvalid answers a refused contact submission with the one fixed
// sentence and the current state of the page, never with what was submitted.
func (d *Dashboard) contactInvalid(w http.ResponseWriter, r *http.Request) {
	d.renderContactPage(w, r, http.StatusBadRequest, contactInvalidText)
}

// getLoginDetails shows the protected login details page. It is reachable only
// with an admin session: the session guard in front of the mux has already
// refused a request without one. No query parameter is accepted.
func (d *Dashboard) getLoginDetails(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeText(w, http.StatusBadRequest, contactInvalidText)
		return
	}
	d.renderContactPage(w, r, http.StatusOK, "")
}

// contactFormSize returns a conservative encoded size of a parsed form.
func contactFormSize(form url.Values) int {
	total := 0
	for k, vals := range form {
		total += len(k) + 2
		for _, v := range vals {
			total += len(v) + 2
		}
	}
	return total
}

// contactFormKeysAllowed reports whether form carries only allowed keys.
func contactFormKeysAllowed(form url.Values, allowed map[string]bool) bool {
	for k := range form {
		if !allowed[k] {
			return false
		}
	}
	return true
}

// contactFormSingle reports whether every key of form carries exactly one
// value. A repeated parameter, even with the same value, is refused.
func contactFormSingle(form url.Values) bool {
	for _, vals := range form {
		if len(vals) != 1 {
			return false
		}
	}
	return true
}

// parseContactPositive parses a canonical positive decimal integer: digits
// only, no sign, no leading zero and no whitespace.
func parseContactPositive(s string) (int64, bool) {
	if s == "" || s[0] == '0' {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// parseContactPersonID parses an optional positive registry reference.
func parseContactPersonID(s string) (int64, bool) {
	if s == "" {
		return 0, true
	}
	return parseContactPositive(s)
}

// validContactCode reports whether code is exactly eleven ASCII digits,
// including leading zeroes.
func validContactCode(code string) bool {
	if len(code) != 11 {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

// validContactPhone reports whether phone is an E.164 number: a plus, then
// eight to fifteen digits with a nonzero first digit.
func validContactPhone(phone string) bool {
	if len(phone) < 9 || len(phone) > 16 || phone[0] != '+' {
		return false
	}
	if phone[1] == '0' {
		return false
	}
	for i := 1; i < len(phone); i++ {
		if phone[i] < '0' || phone[i] > '9' {
			return false
		}
	}
	return true
}

// validContactEmail reports whether email is empty or an acceptable booking
// address: at most 254 bytes, exactly one @ with a non-empty local part and a
// domain that contains a dot, and no spaces or control characters.
func validContactEmail(email string) bool {
	if email == "" {
		return true
	}
	if len(email) > 254 {
		return false
	}
	for _, r := range email {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	if strings.Count(email, "@") != 1 {
		return false
	}
	at := strings.IndexByte(email, '@')
	local, domain := email[:at], email[at+1:]
	return local != "" && strings.Contains(domain, ".")
}

// postLoginDetails handles the save and clear actions of the login details
// page. The admin session, Origin and CSRF token are checked by the guards in
// front of the mux; this handler checks everything else, writes through the
// store's compare-and-swap API and redirects to the clean GET on success.
func (d *Dashboard) postLoginDetails(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeText(w, http.StatusBadRequest, contactInvalidText)
		return
	}
	if err := r.ParseForm(); err != nil {
		d.contactInvalid(w, r)
		return
	}
	form := r.PostForm
	if form == nil {
		form = url.Values{}
	}
	if r.ContentLength > contactFormLimit || contactFormSize(form) > contactFormLimit || !contactFormSingle(form) {
		d.contactInvalid(w, r)
		return
	}
	actionVals, ok := form["action"]
	if !ok {
		d.contactInvalid(w, r)
		return
	}
	revText, ok := form["revision"]
	if !ok {
		d.contactInvalid(w, r)
		return
	}
	rev, ok := parseContactPositive(revText[0])
	if !ok {
		d.contactInvalid(w, r)
		return
	}

	switch actionVals[0] {
	case contactActionClear:
		d.clearLoginDetails(w, r, form, rev)
	case contactActionSave:
		d.saveLoginDetails(w, r, form, rev)
	default:
		d.contactInvalid(w, r)
	}
}

// clearLoginDetails handles the clear action: it accepts no field besides the
// CSRF token, revision and action, so no stored value has to be echoed back.
func (d *Dashboard) clearLoginDetails(w http.ResponseWriter, r *http.Request, form url.Values, rev int64) {
	if !contactFormKeysAllowed(form, map[string]bool{"csrf": true, "revision": true, "action": true}) {
		d.contactInvalid(w, r)
		return
	}
	current, err := d.store.ContactForm()
	if err != nil {
		d.logger.Error("dashboard: cannot read the login details")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	if current.Contact.Revision != rev {
		d.contactInvalid(w, r)
		return
	}
	if err := d.store.ClearOwnerContact(rev, d.clock.Now().Unix()); err != nil {
		d.contactWriteFailed(w, r)
		return
	}
	redirect(w, contactPath)
}

// saveLoginDetails handles the save action: it validates the bounded form,
// resolves the selection server-side, enforces the revision, the suggestion
// confirmation and the fresh confirmation of a changed owner, then writes.
func (d *Dashboard) saveLoginDetails(w http.ResponseWriter, r *http.Request, form url.Values, rev int64) {
	if !contactFormKeysAllowed(form, map[string]bool{
		"csrf": true, "revision": true, "action": true,
		"person_id": true, "id_code": true, "phone": true, "email": true,
		"confirm_phone": true, "confirm_owner_phone": true,
	}) {
		d.contactInvalid(w, r)
		return
	}
	personID, ok := parseContactPersonID(form.Get("person_id"))
	if !ok {
		d.contactInvalid(w, r)
		return
	}
	idCode := form.Get("id_code")
	if idCode != "" && !validContactCode(idCode) {
		d.contactInvalid(w, r)
		return
	}
	if (personID > 0) == (idCode != "") {
		d.contactInvalid(w, r)
		return
	}
	phone := form.Get("phone")
	if phone != "" && !validContactPhone(phone) {
		d.contactInvalid(w, r)
		return
	}
	email := form.Get("email")
	if email != "" && !validContactEmail(email) {
		d.contactInvalid(w, r)
		return
	}
	confirmText := form.Get("confirm_phone")
	if confirmText != "" && confirmText != contactConfirmValue {
		d.contactInvalid(w, r)
		return
	}
	confirm := confirmText == contactConfirmValue
	confirmOwnerText := form.Get("confirm_owner_phone")
	if confirmOwnerText != "" && confirmOwnerText != contactConfirmValue {
		d.contactInvalid(w, r)
		return
	}
	confirmOwner := confirmOwnerText == contactConfirmValue

	current, err := d.store.ContactForm()
	if err != nil {
		d.logger.Error("dashboard: cannot read the login details")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	if current.Contact.Revision != rev {
		d.contactInvalid(w, r)
		return
	}

	target, targetPersonID, targetCode, ok := d.resolveContactTarget(w, r, current, personID, idCode)
	if !ok {
		return
	}

	cur := current.Contact
	hadOwner := cur.Mode != "cleared" && (cur.PersonID > 0 || cur.IDCode != "")
	ownerSame := false
	if hadOwner {
		switch {
		case cur.IDCode != "" && targetCode != "":
			ownerSame = cur.IDCode == targetCode
		case cur.PersonID > 0 && targetPersonID > 0:
			ownerSame = cur.PersonID == targetPersonID
		}
	}
	ownerChanged := hadOwner && !ownerSame
	suggestionApplies := ownerSame && current.PhoneHint != ""

	resolvedPhone := phone
	if confirm {
		// A checked suggestion resolves exclusively from the current owner's
		// stored hint and is never valid on an owner change. It replaces any
		// prefilled confirmed phone rather than being ignored beside it.
		if !suggestionApplies {
			d.contactInvalid(w, r)
			return
		}
		resolvedPhone = current.PhoneHint
	}
	// A changed owner needs its own fresh phone confirmation, never the
	// previous owner's suggestion box.
	if ownerChanged && resolvedPhone != "" && !confirmOwner {
		d.contactInvalid(w, r)
		return
	}
	// A suggested number is only confirmed by the affirmative confirmation,
	// never by merely submitting it.
	if !confirm && suggestionApplies && resolvedPhone == current.PhoneHint && cur.Phone != resolvedPhone {
		d.contactInvalid(w, r)
		return
	}

	target.Phone = resolvedPhone
	target.Email = email
	target.Revision = rev
	if err := d.store.SaveOwnerContact(target, d.clock.Now().Unix()); err != nil {
		d.contactWriteFailed(w, r)
		return
	}
	redirect(w, contactPath)
}

// resolveContactTarget resolves the submitted selection server-side: a
// registry reference must be one of the proven owner candidates, and a known
// personal code resolves to its registry reference. A known person that is not
// a proven owner candidate is refused; only an unknown code stays manual. The
// bool is false when the request has already been answered.
func (d *Dashboard) resolveContactTarget(w http.ResponseWriter, r *http.Request,
	current store.ContactForm, personID int64, idCode string) (store.OwnerContact, int64, string, bool) {
	if personID > 0 {
		for _, candidate := range current.Candidates {
			if candidate.PersonID == personID {
				return store.OwnerContact{PersonID: candidate.PersonID}, candidate.PersonID, candidate.IDCode, true
			}
		}
		d.contactInvalid(w, r)
		return store.OwnerContact{}, 0, "", false
	}
	for _, candidate := range current.Candidates {
		if candidate.IDCode == idCode {
			return store.OwnerContact{PersonID: candidate.PersonID}, candidate.PersonID, candidate.IDCode, true
		}
	}
	_, err := d.store.KnownIdentity(idCode)
	switch {
	case err == nil:
		// The code is a known person, but not a proven owner candidate.
		d.contactInvalid(w, r)
		return store.OwnerContact{}, 0, "", false
	case errors.Is(err, store.ErrNotFound):
		return store.OwnerContact{IDCode: idCode}, 0, idCode, true
	default:
		d.logger.Error("dashboard: cannot read the login details")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return store.OwnerContact{}, 0, "", false
	}
}

// contactWriteFailed answers a refused or failed contact write: a store that is
// no longer healthy gets the storage sentence, any other refusal the fixed
// invalid-data sentence. Neither the owner nor the log gets a contact value.
func (d *Dashboard) contactWriteFailed(w http.ResponseWriter, r *http.Request) {
	if !d.store.Healthy() {
		d.logger.Error("dashboard: cannot store the login details")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	d.contactInvalid(w, r)
}

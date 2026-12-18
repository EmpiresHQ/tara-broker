package dashboard

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The owner fallback form on the services page is the authenticated owner's
// one place to state, edit or clear a missing family doctor after a proven
// practitioner refusal. Every value stays on the server: no care detail goes
// into a URL, a flash code, a log line, the control socket or the audit.

const (
	// carePath is the one POST route of the fallback form.
	carePath = "/care"
	// careFormLimit bounds the whole fallback form body.
	careFormLimit = 4 << 10
	// careActionSave and careActionClear are the two form actions.
	careActionSave  = "save"
	careActionClear = "clear"
	// careSourceService is the single portal whose verified practitioner
	// evidence owns the fallback (contracts section 9).
	careSourceService = "health"
	// careInvalidText is the fixed sentence of every refused submission. It
	// never describes or echoes what was submitted.
	careInvalidText = "The family doctor details are invalid. Nothing was changed."
)

// ownerCareView is one eligible owner and patient pair on the services page.
// GPName, PracticeName and PlatformHost stay empty while no accepted statement
// exists; after a clear tombstone they are empty again.
type ownerCareView struct {
	PersonID     int64
	Revision     int64
	Patient      string
	Source       string
	GPName       string
	PracticeName string
	PlatformHost string
	HasStatement bool
}

// withCareFormGuard applies the fallback form's own 4 KiB bound and parses the
// form before the CSRF guard does, so an oversized or malformed body is
// refused explicitly with the fixed sentence.
func (d *Dashboard) withCareFormGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == carePath {
			r.Body = http.MaxBytesReader(w, r.Body, careFormLimit)
			if err := r.ParseForm(); err != nil {
				d.careInvalid(w, r)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// ownerCareViews lists the eligible owner and patient pairs of the care
// source. Only a pair the store confirms as eligible (current authorized
// Health owner scope, confirmed practitioner refusal and no open verified
// assignment) produces a form. The owner itself is always considered; a
// represented person must be a verified registry person of the actor cache.
func (d *Dashboard) ownerCareViews(st tara.Status, actors []tara.KnownActor, people map[string]store.KnownIdentity) []ownerCareView {
	if st.Service != careSourceService || d.careSourceName() != careSourceService {
		return nil
	}
	ownerID, ok := d.careOwnerID()
	if !ok {
		return nil
	}

	type candidate struct {
		id   int64
		name string
	}
	seen := make(map[int64]bool)
	var candidates []candidate
	add := func(id int64, name string) {
		if id <= 0 || seen[id] {
			return
		}
		seen[id] = true
		name = strings.TrimSpace(name)
		if name == "" {
			name = "a person"
		}
		candidates = append(candidates, candidate{id: id, name: name})
	}

	ownerName := careRegistryName(people, ownerID)
	if ownerName == "" && st.Principal != nil {
		ownerName = st.Principal.Name
	}
	add(ownerID, ownerName)
	for _, actor := range actors {
		if actor.Kind != "person" {
			continue
		}
		name, personID := resolveActorIdentity(careSourceService, actor.ID, actor.Kind, actor.Name, people)
		if personID <= 0 {
			continue
		}
		add(personID, name)
	}

	var views []ownerCareView
	for _, c := range candidates {
		stmt, eligible, err := d.store.OwnerCare(ownerID, c.id)
		if err != nil {
			d.logger.Error("dashboard: cannot read the owner care statement")
			continue
		}
		if !eligible {
			continue
		}
		view := ownerCareView{
			PersonID: c.id,
			Revision: stmt.Revision,
			Patient:  c.name,
			Source:   careSourceService,
		}
		if stmt.Revision > 0 && !stmt.Cleared {
			view.HasStatement = true
			view.Source = "owner"
			view.GPName = stmt.GPName
			view.PracticeName = stmt.PracticeName
			view.PlatformHost = stmt.PlatformHost
		}
		views = append(views, view)
	}
	return views
}

// careRegistryName finds the latest registry display name of one person
// reference in the page's registry snapshot.
func careRegistryName(people map[string]store.KnownIdentity, personID int64) string {
	for _, identity := range people {
		if identity.PersonID == personID {
			return identity.Name
		}
	}
	return ""
}

// careInvalid answers a refused submission with the fixed sentence and the
// current services page. It never echoes what was submitted.
func (d *Dashboard) careInvalid(w http.ResponseWriter, r *http.Request) {
	page := d.servicesPage()
	page.Error = careInvalidText
	d.render(w, r, http.StatusBadRequest, "services", page)
}

// careOwnerID resolves the current verified owner reference of the care source
// from the store's current principal, so it works for a disconnected service
// too. It never trusts a form field for the owner.
func (d *Dashboard) careOwnerID() (int64, bool) {
	principal, err := d.store.LoadPrincipal(careSourceService)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			d.logger.Error("dashboard: cannot read the owner care scope")
		}
		return 0, false
	}
	if principal.ID == "" {
		return 0, false
	}
	ownerID, err := d.store.LoginPerson(careSourceService, principal.ID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			d.logger.Error("dashboard: cannot read the owner care scope")
		}
		return 0, false
	}
	return ownerID, true
}

// parseCarePositive parses a canonical positive decimal reference: digits
// only, no sign, no leading zero and no whitespace.
func parseCarePositive(s string) (int64, bool) {
	if s == "" || s[0] == '0' {
		return 0, false
	}
	n, ok := parseCareDigits(s)
	if !ok || n <= 0 {
		return 0, false
	}
	return n, true
}

// parseCareRevision parses a canonical nonnegative decimal revision: "0" or a
// positive integer without leading zeroes.
func parseCareRevision(s string) (int64, bool) {
	if s == "0" {
		return 0, true
	}
	return parseCarePositive(s)
}

func parseCareDigits(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	var n int64
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		if n > (1<<63-1-int64(c-'0'))/10 {
			return 0, false
		}
		n = n*10 + int64(c-'0')
	}
	return n, true
}

// postCare handles the save and clear actions of the owner fallback form. The
// admin session, Origin and CSRF token are checked by the guards in front of
// the mux; this handler checks the bounded form, resolves the current owner
// server-side and rechecks eligibility and revision through the store.
func (d *Dashboard) postCare(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeText(w, http.StatusBadRequest, careInvalidText)
		return
	}
	if err := r.ParseForm(); err != nil {
		d.careInvalid(w, r)
		return
	}
	form := r.PostForm
	if form == nil {
		form = url.Values{}
	}
	if r.ContentLength > careFormLimit || contactFormSize(form) > careFormLimit || !contactFormSingle(form) {
		d.careInvalid(w, r)
		return
	}
	actionVals, ok := form["action"]
	if !ok {
		d.careInvalid(w, r)
		return
	}
	personVals, ok := form["person_id"]
	if !ok {
		d.careInvalid(w, r)
		return
	}
	revVals, ok := form["revision"]
	if !ok {
		d.careInvalid(w, r)
		return
	}
	personID, ok := parseCarePositive(personVals[0])
	if !ok {
		d.careInvalid(w, r)
		return
	}
	revision, ok := parseCareRevision(revVals[0])
	if !ok {
		d.careInvalid(w, r)
		return
	}

	action := actionVals[0]
	switch action {
	case careActionClear:
		if !contactFormKeysAllowed(form, map[string]bool{
			"csrf": true, "action": true, "person_id": true, "revision": true,
		}) {
			d.careInvalid(w, r)
			return
		}
	case careActionSave:
		if !contactFormKeysAllowed(form, map[string]bool{
			"csrf": true, "action": true, "person_id": true, "revision": true,
			"gp_name": true, "practice_name": true, "platform_host": true,
		}) {
			d.careInvalid(w, r)
			return
		}
	default:
		d.careInvalid(w, r)
		return
	}

	ownerID, ok := d.careOwnerID()
	if !ok {
		d.careInvalid(w, r)
		return
	}
	stmt, eligible, err := d.store.OwnerCare(ownerID, personID)
	if err != nil {
		d.careReadFailed(w, r)
		return
	}
	if !eligible || stmt.Revision != revision {
		d.careInvalid(w, r)
		return
	}

	edit := store.CareStatement{RecordedAt: d.clock.Now().Unix()}
	if action == careActionClear {
		edit.Cleared = true
	} else {
		edit.GPName = form.Get("gp_name")
		edit.PracticeName = form.Get("practice_name")
		if rawHost := form.Get("platform_host"); rawHost != "" {
			host, ok := tara.PlatformHost(rawHost)
			if !ok {
				d.careInvalid(w, r)
				return
			}
			edit.PlatformHost = host
		}
	}
	if err := d.store.SaveOwnerCare(ownerID, personID, revision, edit); err != nil {
		d.careWriteFailed(w, r)
		return
	}
	redirect(w, "/")
}

// careReadFailed answers a failed eligibility read. No care detail reaches the
// owner or the log.
func (d *Dashboard) careReadFailed(w http.ResponseWriter, r *http.Request) {
	if !d.store.Healthy() {
		d.logger.Error("dashboard: cannot read the owner care statement")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	d.careInvalid(w, r)
}

// careWriteFailed answers a refused or failed store write with the storage
// sentence when the store is no longer healthy and the fixed invalid sentence
// otherwise. No submitted care detail reaches the owner or the log.
func (d *Dashboard) careWriteFailed(w http.ResponseWriter, r *http.Request) {
	if !d.store.Healthy() {
		d.logger.Error("dashboard: cannot store the owner care statement")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	d.careInvalid(w, r)
}

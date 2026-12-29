package dashboard

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The services page: one block per service, and the POSTs that change a
// service's state. Every value on the page comes from tara.Broker and nothing
// here reaches a portal.

const (
	// adminAgent is the name every change of this file is audited with.
	adminAgent = "admin"
	// rediscoverTimeout bounds one rediscovery of a service's identities.
	rediscoverTimeout = 30 * time.Second
	// notFoundText is the body of a 404 of this package.
	notFoundText = "Not Found"
	// timeLayout is how the page shows a moment: local time, to the minute.
	timeLayout = "2006-01-02 15:04"

	// The reasons a service can be not_connected for, as the store and the
	// broker spell them.
	reasonNever      = "never"
	reasonExpired    = "expired"
	reasonUnreadable = "unreadable"

	// catalogOtherCategory is the fallback group of a portal whose provider
	// declares no usable manifest category.
	catalogOtherCategory = "other"
)

// servicesPage is what services.html renders.
type servicesPage struct {
	// Error is the fixed error sentence of a refused page action. It never
	// carries a submitted value.
	Error string
	// Update is the update box at the top of the page.
	Update updateBoxView
	// Locked is true while the data key is closed; the page then shows the
	// locked state and the owner's recovery choices.
	Locked        bool
	LockedText    string
	KeyStatus     string
	KeyStatusText string
	CanPrevious   bool
	// NextStep is true when at least one service is connected and the store
	// holds no token that is not revoked: the owner's next step is then to
	// connect an agent.
	NextStep bool
	// Groups hold enabled portals, favorites first.
	Groups       []catalogGroupView
	Alphabetical bool
	// Catalog holds the disabled portals under the searchable Add a portal
	// area, grouped by category.
	Catalog catalogView
	// Card PIN management shows only whether a PIN is stored and the owner's
	// replace and delete controls.
	HasCardPINPanel   bool
	CardPINStored     bool
	CardPINUnreadable bool
	CardPINLegacy     bool
	CardPINServices   []string
}

// catalogView is the Add a portal area of the services page.
type catalogView struct {
	Show   bool
	Groups []catalogGroupView
}

// catalogGroupView is one category group of disabled portals.
type catalogGroupView struct {
	Key      string
	Label    string
	Services []serviceView
}

// portalMeta is the catalog metadata a portal declares through service.Plugin.
type portalMeta struct {
	Category    string
	Icon        string
	Order       int
	HasManifest bool
}

// catalogEntry is one portal of a catalog listing: the services page catalog
// and the grant forms share the same ordering and grouping.
type catalogEntry struct {
	Name          string
	Title         string
	Category      string
	CategoryLabel string
	Icon          string
	IconText      string
	Order         int
	HasManifest   bool
	seq           int
}

// catalogGroup is one category group of catalog entries.
type catalogGroup struct {
	Key     string
	Label   string
	Entries []catalogEntry
}

// updateBoxView is the update box at the top of the services page.
type updateBoxView struct {
	Show        bool
	Summary     string
	Instruction string
	Command     string
	Error       string
}

// serviceView is one service block of the services page: its state in words,
// the details a connected service has, its identities and its buttons.
type serviceView struct {
	Name       string
	Title      string
	Icon       string
	IconText   string
	StateText  string
	ReasonText string
	Disabled   bool
	// NotConnected is the only state a login may start from, so it is the one
	// that offers the Connect link: a disabled service has to be enabled
	// first, a recovering one is already being restored, and a login in
	// progress is the same attempt again.
	NotConnected      bool
	Connected         bool
	QuickQR           *loginOfferView
	QuickCode         *loginOfferView // stored Smart-ID push with a comparison code
	Favorite          bool
	Granted           int
	GrantsUnavailable bool
	// Degraded is a connected service whose last refresh failed: it is still
	// connected, but the next failure may end the session.
	Degraded bool
	// Expired is a connected service whose expiry has already passed. The page
	// shows it as Expired and offers Connect, not as connected.
	Expired bool

	// CardMethod is true when the service offers an owner-only local ID card
	// login. CardEligible is true when automatic card reconnect is eligible.
	CardMethod   bool
	CardEligible bool
	// CardAvailable, CardOn and CardForced describe the per-portal switch.
	CardAvailable bool
	CardOn        bool
	CardForced    bool
	// CardStopText and CardStopHint describe a durable card suspension and the
	// owner's unlock or set-pin instruction. Both are empty when not stopped.
	CardStopText string
	CardStopHint string
	// CardGlobalText and CardGlobalHint give the shared host lock reason even
	// when the portal has no stop of its own.
	CardGlobalText string
	CardGlobalHint string
	// CardLastAt and CardLastText show the last fixed card login result.
	CardLastAt   string
	CardLastText string

	PrincipalName string
	ExpiresAt     string
	ExpiryBasis   string
	// ExpiryBasisText is the basis in words next to ExpiresAt; empty when the
	// status carries no recognized basis.
	ExpiryBasisText string
	// ExpiryBasisWarning marks an estimated or capped deadline: it uses the
	// existing degraded amber colour rather than the muted reported style.
	ExpiryBasisWarning bool
	RefreshedAt        string
	Unsettled          bool
	LastError          tara.Code

	// CareChanges are the stored actual family-doctor transitions of this
	// service's actors, shown as the owner's change notices.
	CareChanges []careChangeView
	// OwnerCare holds the eligible owner and patient pairs of the practitioner
	// refusal fallback form.
	OwnerCare []ownerCareView

	Actors []actorView
	// ActorsError is the code of a failed identity read; the block then shows
	// the code instead of a list that may belong to another principal.
	ActorsError tara.Code
}

// actorView is one row of a service's identity table.
type actorView struct {
	Name       string
	Relation   string
	Switchable string
}

// careChangeView is one stored actual GP transition shown as a notice. Person
// is the resolved actor name; ChangedAt is the transition time formatted the
// way the page shows times.
type careChangeView struct {
	Person    string
	ChangedAt string
}

// getServices renders the services page.
func (d *Dashboard) getServices(w http.ResponseWriter, r *http.Request) {
	d.render(w, r, http.StatusOK, "services", d.servicesPage())
}

func (d *Dashboard) postFavorite(w http.ResponseWriter, r *http.Request) {
	d.changeService(w, r, func(name string) error {
		if err := d.store.ToggleServiceFavorite(name, d.clock.Now().Unix()); err != nil {
			return tara.Errf(tara.CodeStorage, "cannot update favorites")
		}
		return nil
	})
}

func (d *Dashboard) postServiceSort(w http.ResponseWriter, r *http.Request) {
	order := r.PostFormValue("sort")
	if len(r.PostForm["sort"]) != 1 || (order != "name" && order != "recent") {
		writeText(w, http.StatusBadRequest, "Unknown service order.")
		return
	}
	if err := d.store.SetServiceSort(order == "name", d.clock.Now().Unix()); err != nil {
		d.flashCode(r, tara.CodeStorage)
	}
	redirect(w, "/")
}

func (d *Dashboard) postEnable(w http.ResponseWriter, r *http.Request) {
	d.changeService(w, r, func(name string) error { return d.broker.Enable(name, adminAgent) })
}

func (d *Dashboard) postDisable(w http.ResponseWriter, r *http.Request) {
	if d.lock != nil && d.lock.Locked() {
		writeText(w, http.StatusConflict, store.LockedMessage)
		return
	}
	d.changeService(w, r, func(name string) error { return d.broker.Disable(name, adminAgent) })
}

func (d *Dashboard) postRediscover(w http.ResponseWriter, r *http.Request) {
	d.changeService(w, r, func(name string) error { return d.rediscover(r.Context(), name) })
}

func (d *Dashboard) postCardSwitch(w http.ResponseWriter, r *http.Request) {
	values := r.PostForm["switch"]
	if len(values) != 1 || (values[0] != "on" && values[0] != "off") {
		writeText(w, http.StatusBadRequest, "Choose whether ID card login is on or off.")
		return
	}
	enabled := values[0] == "on"
	d.changeService(w, r, func(name string) error {
		return d.broker.SetCardEnabled(name, adminAgent, enabled)
	})
}

// changeService runs one state change of the page and answers the request. Only
// the lookup decides that a name is no service of this daemon: a 404 says the
// page does not exist. An action that fails on a known service is a code like
// any other, flashed to the next page; the owner sees the code and never the
// broker's own text.
func (d *Dashboard) changeService(w http.ResponseWriter, r *http.Request, change func(name string) error) {
	name := r.PathValue("name")
	_, err := d.broker.Status(name)
	if tara.CodeOf(err) == tara.CodeBadRequest {
		// The name is not a service of this daemon: no page, no change.
		writeText(w, http.StatusNotFound, notFoundText)
		return
	}
	if err == nil {
		err = change(name)
	}
	if err != nil {
		d.flashCode(r, tara.CodeOf(err))
	}
	redirect(w, "/")
}

// rediscover asks the broker for the identities of a service again and audits
// the attempt.
func (d *Dashboard) rediscover(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, rediscoverTimeout)
	defer cancel()

	err := d.broker.Rediscover(ctx, name)
	outcome := "ok"
	if err != nil {
		outcome = string(tara.CodeOf(err))
	}
	if aerr := d.store.AuditEvent(store.AuditRow{
		At:      d.clock.Now().Unix(),
		Kind:    "admin",
		Agent:   adminAgent,
		Service: name,
		Tool:    "rediscover",
		Outcome: outcome,
	}); aerr != nil {
		// The rediscovery already happened; throwing its answer away because
		// the row could not be written would not undo it.
		d.logger.Error("dashboard: cannot write the audit row", "tool", "rediscover", "error", aerr)
	}
	return err
}

// flashCode remembers a code for the next page the session renders. The page
// shows the code and nothing else of the failure.
func (d *Dashboard) flashCode(r *http.Request, code tara.Code) {
	if code == "" {
		return
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		return
	}
	d.auth.mu.Lock()
	defer d.auth.mu.Unlock()
	d.pruneFlashesLocked(d.clock.Now())
	d.flash[sess.id] = code
}

// takeFlash returns the code stored for a session and forgets it, so that a
// reload shows the failure once and not for ever.
func (d *Dashboard) takeFlash(sessionID string) tara.Code {
	if sessionID == "" {
		return ""
	}
	d.auth.mu.Lock()
	defer d.auth.mu.Unlock()
	d.pruneFlashesLocked(d.clock.Now())
	code := d.flash[sessionID]
	delete(d.flash, sessionID)
	return code
}

// pruneFlashesLocked drops the codes of sessions that are gone or idle. A code
// belongs to the session that made it: a session that will never read one has
// no claim on the memory, and no new error may take another session's code
// away. The caller holds d.auth.mu, the mutex the sessions live under, because
// whether a session is still there is what decides.
func (d *Dashboard) pruneFlashesLocked(now time.Time) {
	for id := range d.flash {
		s, live := d.auth.sessions[id]
		if !live || now.Sub(s.lastSeen) > sessionIdle {
			delete(d.flash, id)
		}
	}
}

// servicesPage reads every service's status and identities from the broker. A
// service whose identities cannot be read is shown without them and with the
// code that failed: one broken service must not cost the owner the page of the
// others. Disabled services stay in the separately searchable catalog.
func (d *Dashboard) servicesPage() servicesPage {
	statuses := d.broker.Statuses()
	now := d.clock.Now()
	list, err := d.store.ServiceList()
	if err != nil {
		d.logger.Error("dashboard: cannot read service preferences")
	}
	page := servicesPage{Update: d.updateBox(), Alphabetical: list.Alphabetical}
	pinInfo := d.cardPINInfo()
	cardServices := d.cardPINServices()
	page.CardPINStored = pinInfo.Present
	page.CardPINUnreadable = pinInfo.Unreadable
	page.CardPINLegacy = pinInfo.Legacy
	page.CardPINServices = cardServices
	page.HasCardPINPanel = len(cardServices) > 0 || pinInfo.Present || pinInfo.Legacy
	if d.lock != nil && d.lock.Locked() {
		page.Locked = true
		page.LockedText = store.LockedMessage
		status := d.lock.KeyStatus()
		page.KeyStatus = string(status)
		switch status {
		case store.KeyStatusMissing:
			page.KeyStatusText = recoveryMissingKeyText
		case store.KeyStatusDamaged:
			page.KeyStatusText = recoveryDamagedKeyText
		case store.KeyStatusUnopenable:
			page.KeyStatusText = "The data key cannot be opened with the current password."
			page.CanPrevious = true
		case store.KeyStatusStepFailed:
			page.KeyStatusText = "An unlock step failed; the broker stays locked."
		default:
			page.KeyStatusText = "The broker is locked until the password opens the key."
		}
	}
	grants, noTokens := d.serviceGrants()
	views := make(map[string]serviceView, len(statuses))
	people := d.registryPeople()
	var enabledEntries, disabledEntries []catalogEntry
	connected := false
	for i, st := range statuses {
		view := newServiceView(st, now)
		view.Favorite = list.Favorites[st.Service]
		if strings.TrimSpace(view.PrincipalName) == "" && st.Principal != nil {
			name, _ := resolveActorIdentity(st.Service, st.Principal.ID, st.Principal.Kind, st.Principal.Name, people)
			if name == "" {
				name = st.Principal.ID
			}
			view.PrincipalName = name
		}
		meta := d.portalMeta(st.Service)
		view.Icon = meta.Icon
		view.IconText = catalogIconText(view.Title, view.Name)
		// Disabled portals belong only to the catalog. Never query their actors.
		if !view.Disabled {
			view.GrantsUnavailable = grants == nil
			d.serviceActors(st, people, grants[grantKey{st.Service, st.PrincipalID()}], &view)
		}
		if st.State == tara.StateConnected {
			connected = true
		}
		views[st.Service] = view
		entry := newCatalogEntry(i, st.Service, view.Title, meta)
		if st.State == tara.StateDisabled {
			disabledEntries = append(disabledEntries, entry)
		} else {
			enabledEntries = append(enabledEntries, entry)
		}
	}
	page.Groups = serviceGroups(enabledEntries, views, list)
	page.Catalog.Groups = catalogGroups(disabledEntries, views)
	page.Catalog.Show = len(page.Catalog.Groups) > 0
	if connected {
		page.NextStep = noTokens
	}
	return page
}

// serviceGroups keeps catalog order for ties and services with no activity.
func serviceGroups(entries []catalogEntry, views map[string]serviceView, list store.ServiceList) []catalogGroupView {
	entries = sortCatalogEntries(entries)
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if list.Alphabetical {
			if x, y := strings.ToLower(a.Title), strings.ToLower(b.Title); x != y {
				return x < y
			}
			return a.Name < b.Name
		}
		return list.LastUsed[a.Name] > list.LastUsed[b.Name]
	})
	var groups []catalogGroupView
	for _, group := range []catalogGroupView{{Key: "favorites", Label: "Favorites"}, {Key: "other", Label: "Your services"}} {
		for _, entry := range entries {
			v := views[entry.Name]
			if v.Favorite == (group.Key == "favorites") {
				group.Services = append(group.Services, v)
			}
		}
		if len(group.Services) > 0 {
			groups = append(groups, group)
		}
	}
	return groups
}

// catalogGroups puts disabled favorites first, without enabling or duplicating them.
func catalogGroups(entries []catalogEntry, views map[string]serviceView) []catalogGroupView {
	groups := []catalogGroupView{{Key: "favorites", Label: "Favorites"}}
	for _, group := range groupCatalogEntries(entries) {
		view := catalogGroupView{Key: group.Key, Label: group.Label}
		for _, entry := range group.Entries {
			v := views[entry.Name]
			if v.Favorite {
				groups[0].Services = append(groups[0].Services, v)
			} else {
				view.Services = append(view.Services, v)
			}
		}
		if len(view.Services) > 0 {
			groups = append(groups, view)
		}
	}
	if len(groups[0].Services) == 0 {
		return groups[1:]
	}
	return groups
}

// portalMeta reads the catalog metadata of one service when its provider
// declares a manifest. A provider without a manifest, or with an unusable
// category or icon, falls back to the plain Other group and a text icon.
func (d *Dashboard) portalMeta(name string) portalMeta {
	meta := portalMeta{Category: catalogOtherCategory}
	provider := d.services[name]
	if provider == nil {
		return meta
	}
	plugin, ok := provider.(service.Plugin)
	if !ok {
		return meta
	}
	manifest := plugin.Manifest()
	if validCatalogCategory(manifest.Category) {
		meta.Category = manifest.Category
	}
	if validCatalogKey(manifest.Icon) {
		meta.Icon = manifest.Icon
	}
	if manifest.Order > 0 {
		meta.Order = manifest.Order
	}
	meta.HasManifest = true
	return meta
}

// validCatalogKey reports a plain lower-case catalog segment or icon key.
func validCatalogKey(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			continue
		}
		if i == 0 || c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// validCatalogCategory reports a non-empty '/'-separated path of plain keys.
func validCatalogCategory(category string) bool {
	if category == "" {
		return false
	}
	for _, segment := range strings.Split(category, "/") {
		if !validCatalogKey(segment) {
			return false
		}
	}
	return true
}

// catalogCategoryLabel turns a category path into the heading the owner sees.
func catalogCategoryLabel(category string) string {
	if category == "" || category == catalogOtherCategory {
		return "Other"
	}
	segments := strings.Split(category, "/")
	for i, segment := range segments {
		segments[i] = catalogSegmentLabel(segment)
	}
	return strings.Join(segments, " / ")
}

func catalogSegmentLabel(segment string) string {
	words := strings.FieldsFunc(segment, func(r rune) bool { return r == '-' || r == '_' })
	for i, word := range words {
		runes := []rune(word)
		runes[0] = unicode.ToUpper(runes[0])
		words[i] = string(runes)
	}
	return strings.Join(words, " ")
}

// catalogIconText is the text fallback of a portal without a known local
// icon: the first letter or digit of its title, or of its name.
func catalogIconText(title, name string) string {
	text := strings.TrimSpace(title)
	if text == "" {
		text = strings.TrimSpace(name)
	}
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return string(unicode.ToUpper(r))
		}
	}
	return "?"
}

func newCatalogEntry(seq int, name, title string, meta portalMeta) catalogEntry {
	return catalogEntry{
		Name:          name,
		Title:         title,
		Category:      meta.Category,
		CategoryLabel: catalogCategoryLabel(meta.Category),
		Icon:          meta.Icon,
		IconText:      catalogIconText(title, name),
		Order:         meta.Order,
		HasManifest:   meta.HasManifest,
		seq:           seq,
	}
}

// sortCatalogEntries returns a copy in stable catalog order: portals with a
// manifest come in positive manifest order first, ties by name, and portals
// without an order last; portals without a manifest keep their input order.
func sortCatalogEntries(entries []catalogEntry) []catalogEntry {
	out := append([]catalogEntry(nil), entries...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.HasManifest != b.HasManifest {
			return a.HasManifest
		}
		if a.HasManifest && b.HasManifest {
			aZero, bZero := a.Order == 0, b.Order == 0
			if aZero != bZero {
				return bZero
			}
			if a.Order != b.Order {
				return a.Order < b.Order
			}
			if a.Name != b.Name {
				return a.Name < b.Name
			}
		}
		return a.seq < b.seq
	})
	return out
}

// groupCatalogEntries sorts entries by stable catalog order and groups them by
// category; category groups appear in the order of their first entry.
func groupCatalogEntries(entries []catalogEntry) []catalogGroup {
	sorted := sortCatalogEntries(entries)
	index := make(map[string]int)
	var groups []catalogGroup
	for _, entry := range sorted {
		i, ok := index[entry.Category]
		if !ok {
			i = len(groups)
			index[entry.Category] = i
			groups = append(groups, catalogGroup{Key: entry.Category, Label: entry.CategoryLabel})
		}
		groups[i].Entries = append(groups[i].Entries, entry)
	}
	return groups
}

// serviceGrants indexes effective access once per live token. Multiple tools,
// rules or tokens granting the same local identity count only once.
func (d *Dashboard) serviceGrants() (map[grantKey]map[string]bool, bool) {
	tokens, err := d.store.ListTokens()
	if err != nil {
		d.logger.Error("dashboard: cannot read the tokens")
		return nil, false
	}
	grants := make(map[grantKey]map[string]bool)
	empty := true
	for _, tok := range tokens {
		if tok.RevokedAt != 0 {
			continue
		}
		empty = false
		effective, err := d.store.EffectiveGrants(tok.ID)
		if err != nil {
			d.logger.Error("dashboard: cannot read effective grants")
			return nil, false
		}
		for _, g := range effective {
			key := grantKey{g.Service, g.PrincipalID}
			if grants[key] == nil {
				grants[key] = make(map[string]bool)
			}
			grants[key][g.ActorID] = true
		}
	}
	return grants, empty
}

// identitiesOutcome is how a confirmed identity read ended.
type identitiesOutcome int

const (
	// identitiesOK: the status named the expected principal before and after
	// the identity read, and the service is connected.
	identitiesOK identitiesOutcome = iota
	// identitiesChanged: the status named another principal.
	identitiesChanged
	// identitiesOffline: the service is not connected, or has no principal.
	identitiesOffline
	// identitiesFailed: a broker read failed; Code is the error's code and
	// Stage names the read that failed.
	identitiesFailed
)

// identitiesStage names the broker read that failed.
type identitiesStage int

const (
	identitiesStageNone identitiesStage = iota
	identitiesStageStatusBefore
	identitiesStageActors
	identitiesStageStatusAfter
)

// identitiesResult is what confirmedActors returns: the identities of one
// service, the principal the broker confirmed them for, how the read ended,
// the failed read's code and the stage that failed.
type identitiesResult struct {
	Actors    []tara.KnownActor
	Principal string
	Outcome   identitiesOutcome
	Code      tara.Code
	Stage     identitiesStage
}

// confirmedActors reads the identities of one service together with the
// service's status before and after the read, and reports the principal the
// broker's status confirmed them for: a session can be replaced between any two
// reads, so one principal's identities are never reported under another
// principal's name.
//
// With offlineActors true, a service that is not connected before and after the
// read still reports the identities the broker lists, for the pages that show
// what a disconnected service retains. With offlineActors false, a service that
// is not connected before the read is reported offline without reading its
// identities: a grant must never be validated against a disconnected service's
// retained list.
func (d *Dashboard) confirmedActors(service string, offlineActors bool) identitiesResult {
	before, err := d.broker.Status(service)
	if err != nil {
		return identitiesResult{Outcome: identitiesFailed, Stage: identitiesStageStatusBefore, Code: tara.CodeOf(err)}
	}
	if !offlineActors && (before.State != tara.StateConnected || before.Principal == nil) {
		return identitiesResult{Principal: before.PrincipalID(), Outcome: identitiesOffline}
	}
	actors, err := d.broker.Actors(service)
	if err != nil {
		return identitiesResult{Principal: before.PrincipalID(), Outcome: identitiesFailed, Stage: identitiesStageActors, Code: tara.CodeOf(err)}
	}
	after, err := d.broker.Status(service)
	if err != nil {
		return identitiesResult{Principal: before.PrincipalID(), Outcome: identitiesFailed, Stage: identitiesStageStatusAfter, Code: tara.CodeOf(err)}
	}
	if after.PrincipalID() != before.PrincipalID() {
		if after.State != tara.StateConnected || after.Principal == nil {
			return identitiesResult{Principal: after.PrincipalID(), Outcome: identitiesOffline}
		}
		return identitiesResult{Principal: after.PrincipalID(), Outcome: identitiesChanged}
	}
	if before.State != tara.StateConnected || before.Principal == nil ||
		after.State != tara.StateConnected || after.Principal == nil {
		return identitiesResult{Actors: actors, Principal: before.PrincipalID(), Outcome: identitiesOffline}
	}
	return identitiesResult{Actors: actors, Principal: before.PrincipalID(), Outcome: identitiesOK}
}

// serviceActors reads the identities of one service for its block on the
// services page. A service that is not connected is still accepted: the page
// shows whatever identities its broker read returns for the principal the
// status list named.
func (d *Dashboard) serviceActors(st tara.Status, people map[string]store.KnownIdentity, grants map[string]bool, v *serviceView) {
	res := d.confirmedActors(st.Service, true)
	if res.Outcome == identitiesFailed {
		d.logger.Error("dashboard: cannot read the identities of a service",
			"service", st.Service, "code", string(res.Code))
		v.ActorsError = res.Code
		return
	}
	if res.Outcome == identitiesChanged || res.Principal != st.PrincipalID() {
		return
	}
	for _, actor := range res.Actors {
		if grants[actor.ID] {
			v.Granted++
		}
	}
	v.Actors = actorViews(st.Service, res.Actors, people)
	v.CareChanges = d.careChanges(st.Service, res.Actors, people)
	v.OwnerCare = d.ownerCareViews(st, res.Actors, people)
}

// careSourceName is the one enabled service that owns stored care evidence:
// the only provider implementing tara.CareSource. Two providers claiming it,
// or none, leave no source for the notice.
func (d *Dashboard) careSourceName() string {
	source := ""
	for name, provider := range d.services {
		if _, ok := provider.(tara.CareSource); !ok {
			continue
		}
		if source != "" {
			return ""
		}
		source = name
	}
	return source
}

// careChanges reads the latest stored route of every distinct verified person
// of the care source service and returns one notice for each whose current
// assignment records an actual GP transition. A first observation, a practice
// or platform move, a stale hint and a repeat check all have a nil ChangedAt
// (or keep the previous transition time) and never invent another notice. The
// returned names are escaped by the template; nothing is logged or put in a
// URL.
func (d *Dashboard) careChanges(service string, actors []tara.KnownActor, people map[string]store.KnownIdentity) []careChangeView {
	source := d.careSourceName()
	if source == "" || service != source {
		return nil
	}
	seen := make(map[int64]bool, len(actors))
	var out []careChangeView
	for _, actor := range actors {
		if actor.Kind != "person" {
			continue
		}
		name, personID := resolveActorIdentity(service, actor.ID, actor.Kind, actor.Name, people)
		if personID <= 0 || seen[personID] {
			continue
		}
		seen[personID] = true
		page, err := d.store.CareHistory(personID, source, 0, 1)
		if err != nil {
			d.logger.Error("dashboard: cannot read the care history", "service", service)
			continue
		}
		if page.Current == nil || page.Current.ChangedAt == nil {
			continue
		}
		if strings.TrimSpace(name) == "" {
			name = "a person"
		}
		out = append(out, careChangeView{
			Person:    name,
			ChangedAt: localTimeText(time.Unix(*page.Current.ChangedAt, 0)),
		})
	}
	return out
}

// newServiceView turns a status into what one block of the page shows. A
// connected service is green only when the last refresh worked and the session
// has not expired; a failed refresh is degraded and a past expiry is Expired.
func newServiceView(st tara.Status, now time.Time) serviceView {
	v := serviceView{
		Name:         st.Service,
		Title:        st.Title,
		IconText:     catalogIconText(st.Title, st.Service),
		StateText:    stateText(st.State),
		ReasonText:   reasonText(st.Reason),
		Disabled:     st.State == tara.StateDisabled,
		NotConnected: st.State == tara.StateNotConnected,
		Connected:    st.State == tara.StateConnected,
		Unsettled:    st.Unsettled,
		LastError:    st.LastError,
	}
	if st.Principal != nil {
		v.PrincipalName = st.Principal.Name
	}
	v.CardMethod = hasLocalCardOffer(st.Offers)
	v.CardEligible = st.CardEligible
	v.CardAvailable = st.CardAvailable
	v.CardOn = st.CardOn || (st.CardAvailable && st.CardForced)
	v.CardForced = st.CardAvailable && st.CardForced
	if st.CardStop != "" {
		v.CardStopText, v.CardStopHint = cardStopWarning(st.CardStop)
	}
	if st.CardLocked && st.CardAvailable {
		v.CardGlobalText, v.CardGlobalHint = cardGlobalLockWarning()
	}
	if st.CardLastResult != "" && !st.CardLastAt.IsZero() {
		v.CardLastAt = localTimeText(st.CardLastAt)
		v.CardLastText = cardLastResultText(st.CardLastResult)
	}
	if st.State == tara.StateConnected {
		switch {
		case !st.ExpiresAt.After(now):
			v.Connected = false
			v.Expired = true
			v.StateText = "Expired"
		case st.LastError != "":
			v.Degraded = true
			v.StateText = "Connected, refresh failing"
		}
	}
	if v.Connected {
		// The two moments mean nothing for a service that has no session.
		v.ExpiresAt = localTimeText(st.ExpiresAt)
		v.RefreshedAt = localTimeText(st.RefreshedAt)
		v.ExpiryBasis, v.ExpiryBasisText, v.ExpiryBasisWarning = expiryBasisView(st.ExpiryBasis)
	}
	if v.NotConnected || v.Expired {
		// The first usable QR offer is the service's default binding.
		for _, offer := range st.Offers {
			if isSmartIDQR(offer) {
				v.QuickQR = &loginOfferView{Binding: offer.Binding, Method: string(offer.Method)}
				break
			}
		}
		for _, offer := range st.Offers {
			if v.QuickQR == nil && isStoredSmartIDPush(offer) {
				v.QuickCode = &loginOfferView{Binding: offer.Binding, Method: string(offer.Method)}
				break
			}
		}
	}
	return v
}

// actorViews turns the identities of a service into the rows of its table.
// A blank local name of a verified person is resolved from the shared registry.
func actorViews(service string, actors []tara.KnownActor, people map[string]store.KnownIdentity) []actorView {
	if len(actors) == 0 {
		return nil
	}
	views := make([]actorView, 0, len(actors))
	for _, a := range actors {
		name, _ := resolveActorIdentity(service, a.ID, a.Kind, a.Name, people)
		views = append(views, actorView{
			Name:       name,
			Relation:   a.Relation,
			Switchable: string(a.Switchable),
		})
	}
	return views
}

// cardStopWarning maps a stored card suspension stop to the fixed reason and
// the owner's unlock or set-pin instruction. Unknown values become a generic
// sentence and are never echoed.
const cardPortalRecoveryHint = "log in by ID card as the owner, or turn the portal switch off and on, to clear the portal stop."

func cardStopWarning(stop string) (text, hint string) {
	switch stop {
	case "locked_by_us":
		return "the card is locked by an earlier attempt", "Run tara-brokerd card unlock to remove the shared lock, then " + cardPortalRecoveryHint
	case "ambiguous_proof":
		return "the card helper did not give a clear answer", "Check the card reader and card, run tara-brokerd card unlock, then " + cardPortalRecoveryHint
	case "pin_file", "pin_missing":
		return "the PIN1 is not stored", "Enter PIN1 with Log in by ID card on the dashboard, then " + cardPortalRecoveryHint
	case "pin_unreadable":
		return "the stored PIN1 cannot be read", "Run tara-brokerd card unlock if the shared card lock is present. Enter PIN1 again with Log in by ID card on the dashboard, then " + cardPortalRecoveryHint
	case "wrong_pin":
		return "the PIN1 was wrong", "Run tara-brokerd card unlock if the shared card lock is present. Enter PIN1 with Log in by ID card on the dashboard, then " + cardPortalRecoveryHint
	case "pin_tries_low":
		return "the PIN1 retry counter is not three", "Check the card's PIN1 retry counter, then " + cardPortalRecoveryHint
	case "unsupported_card":
		return "the card is not supported", "Use a supported ID card, then " + cardPortalRecoveryHint
	case "no_reader":
		return "no card reader was found", "Connect the card reader, then " + cardPortalRecoveryHint
	case "no_card":
		return "no card is in the reader", "Insert the supported ID card, then " + cardPortalRecoveryHint
	case "card_busy":
		return "the card is busy", "Wait for the other card operation, then " + cardPortalRecoveryHint
	case "card_removed":
		return "the card was removed", "Insert the ID card again, run tara-brokerd card unlock if the shared card lock is present, then " + cardPortalRecoveryHint
	case "bad_request":
		return "the card helper refused the request", "Check the card helper, then " + cardPortalRecoveryHint
	case "internal":
		return "the card helper failed", "Check the card helper, then " + cardPortalRecoveryHint
	case "cancelled":
		return "the login was cancelled", "Log in by ID card from this page to reconnect."
	case "owner_changed":
		return "the portal owner changed", "Log in by ID card as the owner to reconnect."
	case "unreadable":
		return "the stored session was unreadable", "Log in by ID card from this page to reconnect."
	default:
		return "the card login is unavailable", "Log in by ID card from this page to reconnect."
	}
}

// cardGlobalLockWarning is the fixed text for the shared host card lock,
// independent of any per-portal suspension.
func cardGlobalLockWarning() (text, hint string) {
	return "the shared card lock is in place", "Run tara-brokerd card unlock, then log in by ID card."
}

// cardLastResultText maps a stored fixed card login result to fixed words.
// An unknown value becomes a generic sentence and is never echoed.
func cardLastResultText(result string) string {
	switch result {
	case "ok":
		return "succeeded"
	case "failed":
		return "failed"
	case "timeout":
		return "timed out"
	case "cancelled":
		return "cancelled"
	case "locked_by_us":
		return "the card was locked"
	case "ambiguous_proof":
		return "the card helper did not give a clear answer"
	case "pin_file", "pin_missing":
		return "the PIN1 is not stored"
	case "pin_unreadable":
		return "the stored PIN1 cannot be read"
	case "wrong_pin":
		return "the PIN1 was wrong"
	case "pin_tries_low":
		return "the PIN1 retry counter is not three"
	case "unsupported_card":
		return "the card is not supported"
	case "no_reader":
		return "no card reader was found"
	case "no_card":
		return "no card is in the reader"
	case "card_busy":
		return "the card was busy"
	case "card_removed":
		return "the card was removed"
	case "bad_request":
		return "the card helper refused the request"
	case "internal":
		return "the card helper failed"
	case "owner_changed":
		return "the portal owner changed"
	case "unreadable":
		return "the stored session was unreadable"
	default:
		return "an unknown result"
	}
}

// stateText is the state in words, as the page shows it.
func stateText(state tara.State) string {
	switch state {
	case tara.StateDisabled:
		return "Disabled"
	case tara.StateNotConnected:
		return "Not connected"
	case tara.StateRecovering:
		return "Recovering"
	case tara.StateLoggingIn:
		return "Login in progress"
	case tara.StateConnected:
		return "Connected"
	default:
		// A state this page does not know is shown as the broker named it
		// rather than as nothing.
		return string(state)
	}
}

// reasonText is a not_connected reason in words.
func reasonText(reason string) string {
	switch reason {
	case reasonNever:
		return "never connected"
	case reasonExpired:
		return "session expired"
	case reasonUnreadable:
		return "stored session unreadable"
	default:
		// Empty for every other state, and for a reason this page does not
		// know: a sentence would be a guess.
		return ""
	}
}

// expiryBasisView maps the stored basis to the page's label and colour. An
// unrecognized or absent basis shows nothing, never the raw value.
func expiryBasisView(basis string) (value, text string, warning bool) {
	switch basis {
	case "reported":
		return basis, "reported", false
	case "estimated":
		return basis, "estimated", true
	case "capped":
		return basis, "capped", true
	default:
		return "", "", false
	}
}

// localTimeText is a moment as the page shows it: the owner's own clock, to the
// minute, which is as precisely as an expiry is worth reading.
func localTimeText(at time.Time) string {
	return at.Local().Format(timeLayout)
}

// updateBox turns the daemon's update status into the box the services page
// shows. The daemon has decided Newer and formatted the version texts; this
// page prints them and offers what the mode promises. A failed last check is
// shown even when no release is offered.
func (d *Dashboard) updateBox() updateBoxView {
	if d.update == nil {
		return updateBoxView{}
	}
	return newUpdateBox(d.update())
}

func newUpdateBox(st UpdateStatus) updateBoxView {
	var box updateBoxView
	if st.Newer {
		box.Show = true
		box.Summary = "Version " + st.Latest + " is available (you run " + st.Current + ")."
		switch {
		case st.Mode == "auto" && st.Pending != "":
			box.Instruction = "It installs itself tonight at 04:00."
		case st.Mode == "report" && st.GOOS == "darwin":
			box.Command = "brew upgrade tara-broker && brew services restart tara-broker"
		case st.Mode == "auto":
			// An automatic update with no tag downloaded yet has nothing for
			// the owner to run.
		default:
			box.Instruction = "tara-brokerd update"
		}
	}
	if st.Error != "" {
		box.Show = true
		box.Error = st.Error
	}
	return box
}

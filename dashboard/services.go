package dashboard

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The services page: one block per service, and the three POSTs that change a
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
)

// servicesPage is what services.html renders.
type servicesPage struct {
	// Update is the update box at the top of the page.
	Update updateBoxView
	// NextStep is true when at least one service is connected and the store
	// holds no token that is not revoked: the owner's next step is then to
	// connect an agent.
	NextStep bool
	Services []serviceView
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
	StateText  string
	ReasonText string
	Disabled   bool
	// NotConnected is the only state a login may start from, so it is the one
	// that offers the Connect link: a disabled service has to be enabled
	// first, a recovering one is already being restored, and a login in
	// progress is the same attempt again.
	NotConnected bool
	Connected    bool
	// Degraded is a connected service whose last refresh failed: it is still
	// connected, but the next failure may end the session.
	Degraded bool
	// Expired is a connected service whose expiry has already passed. The page
	// shows it as Expired and offers Connect, not as connected.
	Expired bool

	PrincipalName string
	ExpiresAt     string
	RefreshedAt   string
	Unsettled     bool
	LastError     tara.Code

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

// getServices renders the services page.
func (d *Dashboard) getServices(w http.ResponseWriter, r *http.Request) {
	d.render(w, r, http.StatusOK, "services", d.servicesPage())
}

// postEnable, postDisable and postRediscover are the three state changes of the
// page. Each answers with a redirect, so a reload repeats nothing.
func (d *Dashboard) postEnable(w http.ResponseWriter, r *http.Request) {
	d.changeService(w, r, func(name string) error { return d.broker.Enable(name, adminAgent) })
}

func (d *Dashboard) postDisable(w http.ResponseWriter, r *http.Request) {
	d.changeService(w, r, func(name string) error { return d.broker.Disable(name, adminAgent) })
}

func (d *Dashboard) postRediscover(w http.ResponseWriter, r *http.Request) {
	d.changeService(w, r, func(name string) error { return d.rediscover(r.Context(), name) })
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
// others.
func (d *Dashboard) servicesPage() servicesPage {
	statuses := d.broker.Statuses()
	page := servicesPage{
		Update:   d.updateBox(),
		Services: make([]serviceView, 0, len(statuses)),
	}
	connected := false
	for _, st := range statuses {
		if st.State == tara.StateConnected {
			connected = true
		}
		view := newServiceView(st, d.clock.Now())
		view.Actors, view.ActorsError = d.serviceActors(st)
		page.Services = append(page.Services, view)
	}
	if connected {
		page.NextStep = d.noLiveToken()
	}
	return page
}

// noLiveToken reports whether the store holds no token that is not revoked. A
// failed read is logged and the next step is left out: without the answer the
// page cannot claim the owner has no token.
func (d *Dashboard) noLiveToken() bool {
	tokens, err := d.store.ListTokens()
	if err != nil {
		d.logger.Error("dashboard: cannot read the tokens", "error", err)
		return false
	}
	for _, tok := range tokens {
		if tok.RevokedAt == 0 {
			return false
		}
	}
	return true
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
func (d *Dashboard) serviceActors(st tara.Status) ([]actorView, tara.Code) {
	res := d.confirmedActors(st.Service, true)
	switch res.Outcome {
	case identitiesFailed:
		d.logger.Error("dashboard: cannot read the identities of a service",
			"service", st.Service, "code", string(res.Code))
		return nil, res.Code
	case identitiesChanged:
		return nil, ""
	}
	if res.Principal != st.PrincipalID() {
		return nil, ""
	}
	return actorViews(res.Actors), ""
}

// newServiceView turns a status into what one block of the page shows. A
// connected service is green only when the last refresh worked and the session
// has not expired; a failed refresh is degraded and a past expiry is Expired.
func newServiceView(st tara.Status, now time.Time) serviceView {
	v := serviceView{
		Name:         st.Service,
		Title:        st.Title,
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
	}
	return v
}

// actorViews turns the identities of a service into the rows of its table.
func actorViews(actors []tara.KnownActor) []actorView {
	if len(actors) == 0 {
		return nil
	}
	views := make([]actorView, 0, len(actors))
	for _, a := range actors {
		views = append(views, actorView{
			Name:       a.Name,
			Relation:   a.Relation,
			Switchable: string(a.Switchable),
		})
	}
	return views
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

// localTimeText is a moment as the page shows it: the owner's own clock, to the
// minute, which is as precisely as an expiry is worth reading.
func localTimeText(at time.Time) string {
	return at.Local().Format(timeLayout)
}

// updateBox turns the daemon's update status into the box the services page
// shows. A release newer than the running version is offered according to the
// update mode; a failed last check is shown even when no release is known.
func (d *Dashboard) updateBox() updateBoxView {
	if d.update == nil {
		return updateBoxView{}
	}
	return newUpdateBox(d.update())
}

func newUpdateBox(st UpdateStatus) updateBoxView {
	var box updateBoxView
	if newerRelease(st.Current, st.Latest) {
		box.Show = true
		box.Summary = "Version " + formatVersion(st.Latest) + " is available (you run " + formatVersion(st.Current) + ")."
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

// formatVersion shows a version with its leading v when it is a release
// number that lacked one; a development build keeps its own name.
func formatVersion(v string) string {
	if v == "" || strings.HasPrefix(v, "v") {
		return v
	}
	if _, ok := parseReleaseVersion(v); ok {
		return "v" + v
	}
	return v
}

// newerRelease reports whether latest is a release newer than current. Both
// must be vMAJOR.MINOR.PATCH; current may lack the leading v.
func newerRelease(current, latest string) bool {
	cur, ok := parseReleaseVersion(strings.TrimPrefix(current, "v"))
	if !ok {
		return false
	}
	if !strings.HasPrefix(latest, "v") {
		return false
	}
	next, ok := parseReleaseVersion(latest[1:])
	if !ok {
		return false
	}
	for i := 0; i < 3; i++ {
		if next[i] != cur[i] {
			return next[i] > cur[i]
		}
	}
	return false
}

// parseReleaseVersion parses MAJOR.MINOR.PATCH as three numbers.
func parseReleaseVersion(s string) ([3]uint64, bool) {
	var out [3]uint64
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, part := range parts {
		if part == "" {
			return out, false
		}
		for j := 0; j < len(part); j++ {
			if part[j] < '0' || part[j] > '9' {
				return out, false
			}
		}
		n, err := strconv.ParseUint(part, 10, 64)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

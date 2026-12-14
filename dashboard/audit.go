package dashboard

import (
	"net/http"
	"strconv"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The audit page: the newest rows of the audit table, one page at a time, with
// the name of every identity the broker still knows next to its id. It shows
// what was done, by which agent, as which identity and with what outcome; it
// never shows the data that was read, because none of it is stored.

const (
	// auditPageSize is how many rows one page of the audit shows. A page that
	// comes back full is the only one that offers the next one.
	auditPageSize = 100
	// badRequestText is the body of a request whose argument this package
	// refuses: the page is not rendered from a guess.
	badRequestText = "Bad Request"
)

// auditPage is what audit.html renders.
type auditPage struct {
	Rows []auditRowView
	// OlderBefore is the id the "Older" link carries: the last row of a full
	// page, so the next page starts below it. It is 0 when this is the oldest
	// page.
	OlderBefore int64
}

// auditRowView is one row of the audit table: every column of the row, with the
// two actor columns shown as the page shows identities.
type auditRowView struct {
	ID             int64
	At             string
	Kind           string
	Agent          string
	Service        string
	Tool           string
	RequestedActor string
	VerifiedActor  string
	Outcome        string
}

// getAudit renders one page of the audit. The only argument is the id the page
// starts below; anything that is not a row id is refused rather than read as
// the newest page, which would be a silent lie about what the owner is seeing.
func (d *Dashboard) getAudit(w http.ResponseWriter, r *http.Request) {
	before, ok := auditBefore(r.URL.Query().Get("before"))
	if !ok {
		writeText(w, http.StatusBadRequest, badRequestText)
		return
	}

	rows, err := d.store.AuditList(before, auditPageSize)
	if err != nil {
		// The store's message may quote the query; the log and the owner get a
		// fixed sentence.
		d.logger.Error("dashboard: cannot read the audit")
		writeText(w, http.StatusServiceUnavailable, storageFailureText)
		return
	}
	d.render(w, r, http.StatusOK, "audit", auditPage{
		Rows:        d.auditRows(rows),
		OlderBefore: olderBefore(rows),
	})
}

// auditBefore reads the ?before= argument. An absent argument is the newest
// page; anything else must be a row id: digits only, and greater than zero. A
// sign, a space, a hexadecimal prefix or a number that overflows is refused.
func auditBefore(value string) (int64, bool) {
	if value == "" {
		return 0, true
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return 0, false
		}
	}
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// olderBefore is the id of the last row of a full page: the row the next page
// starts below. A short page is the oldest one and has no link.
func olderBefore(rows []store.AuditRow) int64 {
	if len(rows) < auditPageSize {
		return 0
	}
	return rows[len(rows)-1].ID
}

// auditRows turns the rows of one page into what the table shows. The
// identities of each service are read once for the whole page.
func (d *Dashboard) auditRows(rows []store.AuditRow) []auditRowView {
	names := make(map[string]map[string]string)
	views := make([]auditRowView, 0, len(rows))
	for _, row := range rows {
		view := auditRowView{
			ID:             row.ID,
			At:             localTimeText(time.Unix(row.At, 0)),
			Kind:           row.Kind,
			Agent:          row.Agent,
			Service:        row.Service,
			Tool:           row.Tool,
			RequestedActor: row.RequestedActor,
			VerifiedActor:  row.VerifiedActor,
			Outcome:        row.Outcome,
		}
		// An administrative row names a label, not an identity, and it names no
		// service either: there is nothing to look the value up under.
		if row.Service != "" {
			view.RequestedActor = d.actorName(row.Service, row.RequestedActor, names)
			view.VerifiedActor = d.actorName(row.Service, row.VerifiedActor, names)
		}
		views = append(views, view)
	}
	return views
}

// actorName is one cell of an actor column: the name the broker knows for the
// id together with the id itself, or the id alone when it knows none. The id is
// never dropped for a name: two people can share one, and an audit that cannot
// tell them apart is not an audit.
func (d *Dashboard) actorName(service, id string, names map[string]map[string]string) string {
	if id == "" {
		return ""
	}
	known, read := names[service]
	if !read {
		known = d.serviceActorNames(service)
		names[service] = known
	}
	if name := known[id]; name != "" {
		return name + " (" + id + ")"
	}
	return id
}

// serviceActorNames is the identities the broker knows for one service, keyed
// by id. A failed read leaves the columns of that service at their ids: one
// service whose identities cannot be read must not cost the owner the page.
func (d *Dashboard) serviceActorNames(service string) map[string]string {
	actors, err := d.broker.Actors(service)
	if err != nil {
		d.logger.Error("dashboard: cannot read the identities of a service",
			"service", service, "code", string(tara.CodeOf(err)))
		return nil
	}
	known := make(map[string]string, len(actors))
	for _, a := range actors {
		known[a.ID] = a.Name
	}
	return known
}

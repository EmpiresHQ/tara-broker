package dashboard

import (
	"database/sql"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// The audit page: the newest rows of the audit table, paged by row id, with the
// name of every identity the broker knows next to its id. Every assertion here
// reads one row cell by cell, in order: a column that is blank, or two columns
// that carry each other's value, must fail a test rather than pass a search of
// the whole page.

// The synthetic personal codes seeded into the registry by these tests. They
// are never printed in a failure message.
const (
	auditActorCode = "60001019906"
	auditChildCode = "51203011234"
)

// auditPersonSeed is one synthetic person to seed in the registry before a
// fixture is built.
type auditPersonSeed struct {
	Code, Name string
}

// auditHistoricRow is one audit row inserted directly in SQL, the way rows
// written before the opaque-reference boundary look.
type auditHistoricRow struct {
	At                                     int64
	Kind, Agent, Service, Tool             string
	RequestedActor, VerifiedActor, Outcome string
}

// newAuditFixture is a dashboard with a logged-in owner over a connected health
// service. The login itself writes one audit row, so every page of this file
// holds the "login" row of kind "admin" last.
func newAuditFixture(t *testing.T) *servicesFixture {
	t.Helper()
	fx, _ := newAuditSeededFixture(t, nil, nil)
	return fx
}

// newAuditSeededFixture builds the audit fixture over a store that has the
// given synthetic people in its registry and, when asked, historical plaintext
// audit rows inserted directly in SQL. It returns the internal person ids of
// the seeded people in the same order.
func newAuditSeededFixture(t *testing.T, people []auditPersonSeed, historic []auditHistoricRow) (*servicesFixture, []int64) {
	t.Helper()
	stateDir := filepath.Join(t.TempDir(), "state")
	s, err := store.Open(stateDir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := s.SetAdminHash(testAdminHash, testStart.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash: %v", err)
	}
	for _, person := range people {
		sess := store.Session{
			Service:     "health",
			UserAgent:   "audit-test",
			ExpiresAt:   testStart.Unix() + 3600,
			RefreshedAt: testStart.Unix(),
			CreatedAt:   testStart.Unix(),
			LoginPerson: true,
		}
		if err := s.SaveLogin(store.Principal{ID: person.Code, Name: person.Name}, sess); err != nil {
			t.Fatalf("seeding a synthetic registry person: %v", err)
		}
	}
	identities, err := s.KnownIdentities()
	if err != nil {
		t.Fatalf("KnownIdentities: %v", err)
	}
	personIDs := make([]int64, len(people))
	for i, person := range people {
		found := false
		for _, id := range identities {
			if id.IDCode == person.Code {
				personIDs[i] = id.PersonID
				found = true
				break
			}
		}
		if !found {
			t.Fatal("a seeded synthetic person is missing from the registry")
		}
	}
	if err := s.Close(); err != nil {
		t.Fatalf("closing the store before historic fixtures: %v", err)
	}
	if len(historic) > 0 {
		raw, err := sql.Open("sqlite", filepath.Join(stateDir, "broker.db"))
		if err != nil {
			t.Fatalf("opening the database for historic fixtures: %v", err)
		}
		for _, h := range historic {
			if _, err := raw.Exec(
				`INSERT INTO audit(at, kind, agent, service, tool, requested_actor, verified_actor, outcome, finished_at)
				 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				h.At, h.Kind, h.Agent, h.Service, h.Tool, h.RequestedActor, h.VerifiedActor, h.Outcome, h.At); err != nil {
				raw.Close()
				t.Fatalf("inserting a historical audit row directly: %v", err)
			}
		}
		if err := raw.Close(); err != nil {
			t.Fatalf("closing the raw database: %v", err)
		}
	}
	s, err = store.Open(stateDir)
	if err != nil {
		t.Fatalf("reopening the store after historic fixtures: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	fake := taratest.NewFakeBroker(healthService(tara.StateConnected))
	clock := fakeportal.NewFakeClock(testStart)
	d, err := New(Options{
		Broker: fake,
		Store:  s,
		Clock:  clock,
		Hosts:  []string{testHost},
	})
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	d.SetPasswordCheck(func(hash, password string) bool { return password == testPassword })
	fx := &servicesFixture{d: d, store: s, clock: clock, broker: fake}
	fx.cookie = fx.login(t)
	return fx, personIDs
}

// auditRow writes one finished row of the audit table.
func (fx *servicesFixture) auditRow(t *testing.T, row store.AuditRow) {
	t.Helper()
	if err := fx.store.AuditEvent(row); err != nil {
		t.Fatalf("AuditEvent: %v", err)
	}
}

// getAuditPage fetches a page of the audit and returns its text.
func (fx *servicesFixture) getAuditPage(t *testing.T, target string) string {
	t.Helper()
	rec := fx.send(t, http.MethodGet, target, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d, want 200", target, rec.Code)
	}
	return body(t, rec)
}

// auditTable is the part of the page that lists the rows.
func auditTable(t *testing.T, page string) string {
	t.Helper()
	at := strings.Index(page, `<table class="audit">`)
	if at < 0 {
		t.Fatal("the page has no table of audit rows")
	}
	end := strings.Index(page[at:], "</table>")
	if end < 0 {
		t.Fatal("the table of audit rows is not closed")
	}
	return page[at : at+end+len("</table>")]
}

// auditCell matches one cell of an audit row, contents and all.
var auditCell = regexp.MustCompile(`(?s)<td>(.*?)</td>`)

// auditPageRows reads the body of the audit table as rows of eight cell texts in
// the order the table shows them: time, kind, agent, service, tool, requested
// actor, verified actor, outcome.
func auditPageRows(t *testing.T, page string) [][]string {
	t.Helper()
	table := auditTable(t, page)
	body := strings.Index(table, "<tbody>")
	end := strings.Index(table, "</tbody>")
	if body < 0 || end < body {
		t.Fatal("the table of audit rows has no body")
	}

	var rows [][]string
	for _, chunk := range strings.Split(table[body+len("<tbody>"):end], "<tr>")[1:] {
		cells := auditCell.FindAllStringSubmatch(chunk, -1)
		row := make([]string, 0, len(cells))
		for _, cell := range cells {
			row = append(row, cell[1])
		}
		rows = append(rows, row)
	}
	return rows
}

// checkAuditRows fails unless the page shows exactly want, row for row and cell
// for cell, in this order.
func checkAuditPageRows(t *testing.T, page string, want [][]string) {
	t.Helper()
	got := auditPageRows(t, page)
	if len(got) != len(want) {
		t.Fatalf("the page shows %d rows, want %d", len(got), len(want))
	}
	for i := range want {
		checkAuditPageRow(t, got, i, want[i])
	}
}

// checkAuditRow fails unless row i of rows is want cell for cell.
func checkAuditPageRow(t *testing.T, rows [][]string, i int, want []string) {
	t.Helper()
	if i >= len(rows) {
		t.Fatalf("the page shows %d rows, so it has no row %d", len(rows), i)
	}
	got := rows[i]
	if len(got) != len(want) {
		t.Fatalf("row %d has %d cells, want %d", i, len(got), len(want))
	}
	for j := range want {
		if got[j] != want[j] {
			t.Errorf("row %d (%q) cell %d does not match the expected value (%d bytes, want %d)",
				i, got[4], j, len(got[j]), len(want[j]))
		}
	}
}

func TestAuditPageLists(t *testing.T) {
	fx, _ := newAuditSeededFixture(t, []auditPersonSeed{
		{Code: auditActorCode, Name: "Jaan Tamm"},
		{Code: auditChildCode, Name: "Mari Tamm"},
	}, nil)

	first := testStart.Add(-2 * time.Hour)
	second := first.Add(time.Minute)
	fx.auditRow(t, store.AuditRow{
		At: first.Unix(), Kind: "call", Agent: "laptop", Service: "health",
		Tool: "prescriptions", RequestedActor: auditActorCode, VerifiedActor: auditActorCode,
		Outcome: "ok",
	})
	fx.auditRow(t, store.AuditRow{
		At: second.Unix(), Kind: "denied", Agent: "phone", Service: "health",
		Tool: "referrals", RequestedActor: auditActorCode, Outcome: "denied",
	})

	page := fx.getAuditPage(t, "/audit")

	// One column per fact the row holds.
	for _, want := range []string{
		"<th>Time</th>",
		"<th>Kind</th>",
		"<th>Agent</th>",
		"<th>Service</th>",
		"<th>Tool</th>",
		"<th>Requested actor</th>",
		"<th>Verified actor</th>",
		"<th>Outcome</th>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page has no column header %q", want)
		}
	}

	// The two current rows resolve their opaque references to the seeded
	// synthetic person; the empty verified actor and the login row stay empty.
	actorCell := "Jaan Tamm (" + auditActorCode + ")"
	checkAuditPageRows(t, page, [][]string{
		{localTimeText(second), "denied", "phone", "health", "referrals", actorCell, "", "denied"},
		{localTimeText(first), "call", "laptop", "health", "prescriptions", actorCell, actorCell, "ok"},
		{localTimeText(testStart), "admin", "admin", "", "login", "", "", "ok"},
	})

	// A page that is not full has nothing older behind it.
	if strings.Contains(page, ">Older<") {
		t.Error("a page of two rows shows a link to an older page")
	}
}

func TestAuditShowsActorNames(t *testing.T) {
	fx, _ := newAuditSeededFixture(t,
		[]auditPersonSeed{{Code: auditActorCode, Name: "Mari Tamm"}},
		[]auditHistoricRow{
			{
				At: testStart.Add(-3 * time.Hour).Unix(), Kind: "call", Agent: "laptop", Service: "health",
				Tool: "referrals", RequestedActor: "actor-gone", VerifiedActor: "actor-gone", Outcome: "ok",
			},
			{
				At: testStart.Add(-2 * time.Hour).Unix(), Kind: "call", Agent: "laptop", Service: "health",
				Tool: "historic", RequestedActor: "actor-jaan", VerifiedActor: "actor-mari", Outcome: "ok",
			},
		})
	fx.broker.SetActors("health", []tara.KnownActor{
		{Actor: tara.Actor{ID: "actor-mari", Name: "Mari Tamm", Kind: "person", Relation: "SELF"},
			Switchable: tara.SwitchYes},
		{Actor: tara.Actor{ID: "actor-jaan", Name: "Jaan Tamm", Kind: "person", Relation: "CHILD1"},
			Switchable: tara.SwitchYes},
	})

	// A current row goes through the reference boundary and resolves from the
	// seeded registry.
	fx.auditRow(t, store.AuditRow{
		At: testStart.Add(time.Hour).Unix(), Kind: "call", Agent: "laptop", Service: "health",
		Tool: "prescriptions", RequestedActor: auditActorCode, VerifiedActor: auditActorCode,
		Outcome: "ok",
	})

	page := fx.getAuditPage(t, "/audit")

	// Legacy plaintext rows still use the service's actor lookup; current
	// opaque references resolve from the registry; an unknown historic id is
	// shown as it was written.
	currentCell := "Mari Tamm (" + auditActorCode + ")"
	checkAuditPageRows(t, page, [][]string{
		{localTimeText(testStart.Add(time.Hour)), "call", "laptop", "health", "prescriptions",
			currentCell, currentCell, "ok"},
		{localTimeText(testStart), "admin", "admin", "", "login", "", "", "ok"},
		{localTimeText(testStart.Add(-2 * time.Hour)), "call", "laptop", "health", "historic",
			"Jaan Tamm (actor-jaan)", "Mari Tamm (actor-mari)", "ok"},
		{localTimeText(testStart.Add(-3 * time.Hour)), "call", "laptop", "health", "referrals",
			"actor-gone", "actor-gone", "ok"},
	})
}

func TestAuditEscapes(t *testing.T) {
	fx, _ := newAuditSeededFixture(t,
		[]auditPersonSeed{{Code: auditActorCode, Name: `Mari <script>alert(1)</script> Tamm`}},
		[]auditHistoricRow{{
			At: testStart.Add(-1 * time.Hour).Unix(), Kind: "call", Agent: "phone", Service: "health",
			Tool: "old", RequestedActor: "actor-legacy", VerifiedActor: "actor-legacy", Outcome: "ok",
		}})
	fx.broker.SetActors("health", []tara.KnownActor{
		{Actor: tara.Actor{
			ID: "actor-legacy", Name: `Mari <b>Legacy</b>`,
			Kind: "person", Relation: "SELF",
		}, Switchable: tara.SwitchYes},
	})
	fx.auditRow(t, store.AuditRow{
		At: testStart.Add(time.Hour).Unix(), Kind: "call",
		Agent:          `<script>alert("agent")</script>`,
		Service:        "health",
		Tool:           `<img src=x onerror="alert(1)">`,
		RequestedActor: auditActorCode, VerifiedActor: auditActorCode,
		Outcome: "ok",
	})

	page := fx.getAuditPage(t, "/audit")

	for _, raw := range []string{"<script>", "<img src=x", "<b>"} {
		if strings.Contains(page, raw) {
			t.Errorf("the page carries %q unescaped", raw)
		}
	}

	const escapedName = `Mari &lt;script&gt;alert(1)&lt;/script&gt; Tamm (` + auditActorCode + `)`
	checkAuditPageRows(t, page, [][]string{
		{localTimeText(testStart.Add(time.Hour)), "call",
			`&lt;script&gt;alert(&#34;agent&#34;)&lt;/script&gt;`,
			"health",
			`&lt;img src=x onerror=&#34;alert(1)&#34;&gt;`,
			escapedName, escapedName, "ok"},
		{localTimeText(testStart), "admin", "admin", "", "login", "", "", "ok"},
		{localTimeText(testStart.Add(-1 * time.Hour)), "call", "phone", "health", "old",
			`Mari &lt;b&gt;Legacy&lt;/b&gt; (actor-legacy)`,
			`Mari &lt;b&gt;Legacy&lt;/b&gt; (actor-legacy)`, "ok"},
	})
}

func TestAuditPaging(t *testing.T) {
	fx := newAuditFixture(t)

	// 101 rows of our own on top of the login row: the first page is a full
	// hundred and there is more behind it.
	const rows = 101
	for i := 1; i <= rows; i++ {
		fx.auditRow(t, store.AuditRow{
			At:      testStart.Add(time.Duration(i) * time.Minute).Unix(),
			Kind:    "call",
			Agent:   "laptop",
			Service: "health",
			Tool:    fmt.Sprintf("tool-%03d", i),
			Outcome: "ok",
		})
	}

	page := fx.getAuditPage(t, "/audit")

	if n := strings.Count(auditTable(t, page), "<tr>") - 1; n != 100 {
		t.Fatalf("the first page holds %d rows, want 100", n)
	}

	// Every row of the page is complete: eight cells, no blank kind, agent or
	// outcome, and the tool of row i is the i-th newest row and no other. The
	// last check is what makes a page a run of rows: a row of the next page,
	// or one row repeated in place of another, is a row out of place.
	shown := auditPageRows(t, page)
	if len(shown) != 100 {
		t.Fatalf("the first page shows %d rows, want 100", len(shown))
	}
	for i, row := range shown {
		if len(row) != 8 {
			t.Fatalf("row %d has %d cells, want 8", i, len(row))
		}
		if want := fmt.Sprintf("tool-%03d", rows-i); row[4] != want {
			t.Errorf("row %d holds %q, want %q: the page is not one unbroken run of rows", i, row[4], want)
		}
		for _, column := range []int{0, 1, 2, 7} {
			if row[column] == "" {
				t.Errorf("row %d (%q) has an empty cell in column %d", i, row[4], column)
			}
		}
	}

	// The page runs from the newest row down, and the rows at its two ends are
	// whole rows, not just a tool name somewhere in the page.
	checkAuditPageRow(t, shown, 0, []string{
		localTimeText(testStart.Add(time.Duration(rows) * time.Minute)),
		"call", "laptop", "health", fmt.Sprintf("tool-%03d", rows), "", "", "ok",
	})
	checkAuditPageRow(t, shown, 99, []string{
		localTimeText(testStart.Add(2 * time.Minute)),
		"call", "laptop", "health", "tool-002", "", "", "ok",
	})

	all, err := fx.store.AuditList(0, 200)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	if len(all) != rows+1 {
		t.Fatalf("the audit holds %d rows, want %d", len(all), rows+1)
	}
	// The link names the last row of the page, so the next page starts below it.
	last := all[99]
	if link := `href="/audit?before=` + strconv.FormatInt(last.ID, 10) + `"`; !strings.Contains(page, link) {
		t.Errorf("the first page has no link to the older rows (%q)", link)
	}
	if !strings.Contains(page, ">Older<") {
		t.Error("a full page shows no link to an older page")
	}

	older := fx.getAuditPage(t, "/audit?before="+strconv.FormatInt(last.ID, 10))
	if strings.Contains(older, ">Older<") {
		t.Error("a page that is not full shows a link to an older page")
	}
	// The second page holds the row below the link and the login row, whole.
	checkAuditPageRows(t, older, [][]string{
		{localTimeText(testStart.Add(time.Minute)), "call", "laptop", "health", "tool-001", "", "", "ok"},
		{localTimeText(testStart), "admin", "admin", "", "login", "", "", "ok"},
	})

	// A before that is not a row id is refused, never read as the newest page.
	for _, target := range []string{"/audit?before=abc", "/audit?before=-1", "/audit?before=0x10", "/audit?before=%20"} {
		rec := fx.send(t, http.MethodGet, target, nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET %s: status %d, want 400", target, rec.Code)
		}
	}
}

func TestAuditAdminActorBoundary(t *testing.T) {
	fx, ids := newAuditSeededFixture(t, []auditPersonSeed{{Code: auditActorCode, Name: "Mari Tamm"}}, nil)
	ref := "person:" + strconv.FormatInt(ids[0], 10)

	// token-create exempts only its requested label column: a label that looks
	// like a reference stays literal, while its verified actor resolves.
	fx.auditRow(t, store.AuditRow{
		At: testStart.Add(time.Minute).Unix(), Kind: "admin", Agent: "admin",
		Tool: "token-create", RequestedActor: ref, VerifiedActor: auditActorCode, Outcome: "ok",
	})
	// A service-less non-token admin event resolves both actor columns.
	fx.auditRow(t, store.AuditRow{
		At: testStart.Add(2 * time.Minute).Unix(), Kind: "admin", Agent: "admin",
		Tool: "login-details-save", RequestedActor: auditActorCode, VerifiedActor: auditActorCode,
		Outcome: "ok",
	})

	page := fx.getAuditPage(t, "/audit")

	actorCell := "Mari Tamm (" + auditActorCode + ")"
	checkAuditPageRows(t, page, [][]string{
		{localTimeText(testStart.Add(2 * time.Minute)), "admin", "admin", "", "login-details-save",
			actorCell, actorCell, "ok"},
		{localTimeText(testStart.Add(time.Minute)), "admin", "admin", "", "token-create",
			ref, actorCell, "ok"},
		{localTimeText(testStart), "admin", "admin", "", "login", "", "", "ok"},
	})
}

func TestAuditHistoricalForgedRefLiteral(t *testing.T) {
	fx, ids := newAuditSeededFixture(t,
		[]auditPersonSeed{{Code: auditActorCode, Name: "Mari Tamm"}},
		[]auditHistoricRow{{
			At: testStart.Add(-1 * time.Hour).Unix(), Kind: "denied", Agent: "phone", Service: "health",
			Tool: "documents", RequestedActor: "person:1", VerifiedActor: "person:1", Outcome: "denied",
		}})
	if len(ids) != 1 || ids[0] != 1 {
		t.Fatal("the seeded synthetic person did not receive the first registry id")
	}

	page := fx.getAuditPage(t, "/audit")

	checkAuditPageRows(t, page, [][]string{
		{localTimeText(testStart), "admin", "admin", "", "login", "", "", "ok"},
		{localTimeText(testStart.Add(-1 * time.Hour)), "denied", "phone", "health", "documents",
			"person:1", "person:1", "denied"},
	})
}

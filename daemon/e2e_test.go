package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/EmpiresHQ/tara-broker/catalog"
	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/services/health"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
	"github.com/EmpiresHQ/tara-broker/update"
)

// The people and the labels this test uses. The codes are fake and short, and
// no failure message of this file prints one: a personal code is a secret even
// when the portal is a fake.
const (
	e2eService      = "health"
	e2ePrincipalID  = "P"
	e2ePrincipal    = "Mari Maasikas"
	e2eChildID      = "C1"
	e2eChild        = "Jaan Maasikas"
	e2eOtherChildID = "C2"
	e2eOtherChild   = "Kadi Maasikas"

	// The registry-backed people of the end-to-end test: eleven-digit codes so
	// the shared registry records them, and names no failure message prints.
	e2eOwnerCode      = "60001019906"
	e2eChildCode      = "51203011234"
	e2eOtherChildCode = "49001010001"

	e2eAdminPassword = "a password long enough"
	// e2eAdminHash is e2eAdminPassword hashed with 1000 PBKDF2 iterations, cheap
	// for tests. Production uses 600000. It is never printed.
	e2eAdminHash  = "pbkdf2-sha256$1000$dGVzdC1zYWx0LTEwMDBpdA$76UL0JzZmwUXKiWE55Oo/eLVPe+QZ83uq21Z9nPNiuQ"
	e2eTokenLabel = "owner-laptop"
	e2eChildLabel = "child-tablet"

	// e2eStateDone is the login state a published attempt reports.
	e2eStateDone = "done"
)

// The fields of the pages this test reads. The dashboard writes them itself, so
// their shape is the dashboard's contract with the browser this test plays.
var (
	e2eCSRFField     = regexp.MustCompile(`name="csrf" value="([^"]*)"`)
	e2eTokenCell     = regexp.MustCompile(`<p class="token"><code>([^<]+)</code></p>`)
	e2eTableCell     = regexp.MustCompile(`(?s)<td>(.*?)</td>`)
	e2eAttemptIDCell = regexp.MustCompile(`data-attempt-id="([^"]+)"`)
)

// e2eDashboard is one browser at the dashboard: a cookie jar, the Host it
// reaches the daemon on, and the CSRF token of its session. It follows no
// redirect, so that every POST is judged by its own answer.
type e2eDashboard struct {
	t         *testing.T
	base      string
	host      string
	csrf      string
	attemptID string
	http      *http.Client
}

// newE2EDashboard builds the browser for the URL the daemon reported.
func newE2EDashboard(t *testing.T, base string) *e2eDashboard {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		t.Fatalf("the daemon reported a dashboard URL that cannot be parsed")
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("creating a cookie jar: %v", err)
	}
	return &e2eDashboard{
		t:    t,
		base: strings.TrimSuffix(base, "/"),
		host: u.Host,
		http: &http.Client{
			Jar: jar,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// request sends one request and returns its status and body. A POST carries the
// one Origin header of the browser it plays: the dashboard refuses any other.
func (d *e2eDashboard) request(method, path string, form url.Values) (int, string) {
	d.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, d.base+path, body)
	if err != nil {
		d.t.Fatalf("building %s %s: %v", method, path, err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "http://"+d.host)
	}
	resp, err := d.http.Do(req)
	if err != nil {
		d.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		d.t.Fatalf("reading the body of %s %s: %v", method, path, err)
	}
	return resp.StatusCode, string(answer)
}

// page fetches one page and requires the 200 a rendered page has. The body is
// never in a failure message: it carries the session's CSRF token.
func (d *e2eDashboard) page(path string) string {
	d.t.Helper()
	status, body := d.request(http.MethodGet, path, nil)
	if status != http.StatusOK {
		d.t.Fatalf("GET %s = %d, want %d", path, status, http.StatusOK)
	}
	return body
}

// csrfFrom reads the hidden CSRF input of one page.
func (d *e2eDashboard) csrfFrom(path string) string {
	d.t.Helper()
	m := e2eCSRFField.FindStringSubmatch(d.page(path))
	if m == nil {
		d.t.Fatalf("the page %s has no csrf field", path)
	}
	return m[1]
}

// postForm posts one form with the CSRF token of the session. extra may be nil.
func (d *e2eDashboard) postForm(path string, extra url.Values) (int, string) {
	d.t.Helper()
	form := url.Values{"csrf": {d.csrf}}
	for name, values := range extra {
		form[name] = values
	}
	return d.request(http.MethodPost, path, form)
}

// login logs the owner in with the password of the store.
func (d *e2eDashboard) login() {
	d.t.Helper()
	// The login page carries the field; it is empty because there is no session
	// to take a token from yet.
	d.csrf = d.csrfFrom("/login")
	status, _ := d.postForm("/login", url.Values{"password": {e2eAdminPassword}})
	if status != http.StatusSeeOther {
		d.t.Fatalf("POST /login = %d, want %d", status, http.StatusSeeOther)
	}
	// From here on every form carries the token of the session the POST started.
	d.csrf = d.csrfFrom("/")
}

// e2eLoginStatus is what the connect page's progress area polls.
type e2eLoginStatus struct {
	State       string `json:"state"`
	QR          string `json:"qr"`
	ControlCode string `json:"control_code"`
	Error       string `json:"error"`
}

// loginStatus reads the progress of the health service's login attempt under
// the exact attempt id the connect page carries.
func (d *e2eDashboard) loginStatus() e2eLoginStatus {
	d.t.Helper()
	return d.loginStatusFor(e2eService)
}

// loginStatusFor reads the progress of one service's login attempt under the
// exact attempt id its connect page carries.
func (d *e2eDashboard) loginStatusFor(service string) e2eLoginStatus {
	d.t.Helper()
	if d.attemptID == "" {
		m := e2eAttemptIDCell.FindStringSubmatch(d.page("/services/" + service + "/login"))
		if m == nil {
			d.t.Fatal("the connect page carries no login attempt id")
		}
		d.attemptID = m[1]
	}
	target := "/services/" + service + "/login/status?attempt_id=" + url.QueryEscape(d.attemptID)
	var st e2eLoginStatus
	if err := json.Unmarshal([]byte(d.page(target)), &st); err != nil {
		d.t.Fatalf("the login status is not JSON: %v", err)
	}
	return st
}

// createToken creates one agent token through the tokens page and returns it.
// The token is a secret: it is returned and never printed.
func (d *e2eDashboard) createToken(label, grant string) string {
	d.t.Helper()
	formPage := d.page("/tokens")
	shown := grantShownField.FindStringSubmatch(formPage)
	if shown == nil || shown[1] == "" {
		d.t.Fatal("the tokens page carries no grant form digest")
	}
	status, page := d.postForm("/tokens", url.Values{
		"label":    {label},
		"shown":    {shown[1]},
		"grant":    {grant},
		"alltools": {grant},
	})
	if status != http.StatusOK {
		d.t.Fatalf("POST /tokens = %d, want %d", status, http.StatusOK)
	}
	m := e2eTokenCell.FindStringSubmatch(page)
	if m == nil {
		d.t.Fatalf("the created-token page carries no token string")
	}
	return m[1]
}

// e2eGrantFor returns the named-person grant value the creation form offers on
// one service for the person whose label carries name.
func e2eGrantFor(t *testing.T, page, service, name string) string {
	t.Helper()
	for _, m := range grantChoiceField.FindAllStringSubmatch(page, -1) {
		if strings.HasPrefix(m[1], service+"|person|") && strings.Contains(m[2], name) {
			return m[1]
		}
	}
	t.Fatalf("the tokens page offers no named-person grant for the service and person the test names")
	return ""
}

// e2eCallAnswer is the envelope of contracts section 11.
type e2eCallAnswer struct {
	Subject struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"subject"`
	Data struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Relation string `json:"relation"`
	} `json:"data"`
}

// e2eResultText is the one text item of an answer, whether it is a result or a
// tool error.
func e2eResultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res == nil {
		t.Fatalf("the tool answered no result")
	}
	if len(res.Content) != 1 {
		t.Fatalf("the answer has %d content items, want exactly 1", len(res.Content))
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("the answer's content is %T, want *mcp.TextContent", res.Content[0])
	}
	return text.Text
}

// e2eCallAs calls one tool of the health service through the call tool,
// optionally as an identity.
func e2eCallAs(t *testing.T, sess *mcp.ClientSession, tool, as string) *mcp.CallToolResult {
	t.Helper()
	return e2eCallServiceAs(t, sess, e2eService, tool, as)
}

// e2eCallServiceAs calls one tool of the named service through the call tool,
// optionally as an identity.
func e2eCallServiceAs(t *testing.T, sess *mcp.ClientSession, service, tool, as string) *mcp.CallToolResult {
	t.Helper()
	args := map[string]any{"service": service, "tool": tool}
	if as != "" {
		args["as"] = as
	}
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "call", Arguments: args})
	if err != nil {
		t.Fatalf("call %s/%s: %v", service, tool, err)
	}
	return res
}

// e2eAnswer decodes a successful call's answer.
func e2eAnswer(t *testing.T, res *mcp.CallToolResult) e2eCallAnswer {
	t.Helper()
	if res == nil || res.IsError {
		t.Fatalf("the call answered an error, want the tool's result")
	}
	var answer e2eCallAnswer
	if err := json.Unmarshal([]byte(e2eResultText(t, res)), &answer); err != nil {
		t.Fatalf("the call's answer is not the envelope of contracts section 11: %v", err)
	}
	return answer
}

// e2eRequireCode checks that a tool error carries the code of a refusal.
func e2eRequireCode(t *testing.T, res *mcp.CallToolResult, want tara.Code) {
	t.Helper()
	if res == nil || !res.IsError {
		t.Fatalf("the call answered a result, want the code %q", want)
	}
	text := e2eResultText(t, res)
	if !strings.HasPrefix(text, string(want)+": ") {
		t.Errorf("the refusal is %q, want the code %q", text, want)
	}
}

// e2eAuditRows reads the table of the audit page: every `<tr>` of the body has
// eight `<td>` cells, in the order of dashboard/templates/audit.html.
func e2eAuditRows(t *testing.T, page string) [][8]string {
	t.Helper()
	var rows [][8]string
	for _, chunk := range strings.Split(page, "<tr>") {
		cells := e2eTableCell.FindAllStringSubmatch(chunk, -1)
		if len(cells) != 8 {
			continue
		}
		var row [8]string
		for i := range row {
			row[i] = strings.TrimSpace(cells[i][1])
		}
		rows = append(rows, row)
	}
	return rows
}

// e2eHasRow reports whether the audit shows one row with these columns. An
// empty field matches anything.
func e2eHasRow(rows [][8]string, kind, agent, tool, outcome string) bool {
	for _, row := range rows {
		switch {
		case row[1] != kind:
			continue
		case agent != "" && row[2] != agent:
			continue
		case tool != "" && row[4] != tool:
			continue
		case outcome != "" && row[7] != outcome:
			continue
		}
		return true
	}
	return false
}

// e2eProviderTools is the tool list of one of the daemon's service providers.
func e2eProviderTools(t *testing.T, providers []service.Provider, name string) []string {
	t.Helper()
	for _, provider := range providers {
		if provider.Name() != name {
			continue
		}
		tools := provider.Tools()
		names := make([]string, 0, len(tools))
		for _, tool := range tools {
			names = append(names, tool.Name)
		}
		return names
	}
	t.Fatalf("the daemon's service providers offer no %q service", name)
	return nil
}

// TestEndToEnd joins the real core, the real router and the real dashboard
// against the fake portal: the owner logs in, connects the service with
// Smart-ID, issues two tokens, and the tokens' calls show up in the audit. It
// is the only test that runs these parts together.
func TestEndToEnd(t *testing.T) {
	p := fakeportal.New(t)
	p.AddPerson(e2eOwnerCode, e2ePrincipal)
	p.AddPerson(e2eChildCode, e2eChild)
	p.AddPerson(e2eOtherChildCode, e2eOtherChild)
	p.AddChild(e2eOwnerCode, e2eChildCode)
	p.AddChild(e2eOwnerCode, e2eOtherChildCode)

	// 1. The admin password is in the store before the daemon opens it: the
	// dashboard answers 503 until it is.
	dir := seedDir(t, func(st *store.Store) {
		if err := st.SetAdminHash(e2eAdminHash, p.Clock.Now().Unix(), nil); err != nil {
			t.Fatalf("store.SetAdminHash: %v", err)
		}
	})

	h := startRun(t, testConfig(dir), testDeps(p))
	info := h.waitReady(t)

	d := newE2EDashboard(t, info.DashboardURL)
	d.login()

	// 2. Enable the service and connect it with Smart-ID, from the pages the
	// owner would use.
	if status, _ := d.postForm("/services/"+e2eService+"/enable", nil); status != http.StatusSeeOther {
		t.Fatalf("POST the enable form = %d, want %d", status, http.StatusSeeOther)
	}
	if status, _ := d.postForm("/services/"+e2eService+"/login", url.Values{
		"method": {string(tara.LoginSmartIDQR)},
	}); status != http.StatusSeeOther {
		t.Fatalf("POST the login form = %d, want %d", status, http.StatusSeeOther)
	}

	// The QR code appears after the first polls of the attempt, which wait on
	// the injected clock. Wait until the login reached the QR init so the
	// attempt's deadline timer and poll wait are registered before moving time.
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool {
		return d.loginStatus().QR != ""
	})

	// The human scans the code and confirms on the phone.
	p.LoginAs(e2eOwnerCode)
	p.Confirm()
	p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool {
		return d.loginStatus().State == e2eStateDone
	})

	// 3. The identities arrive by themselves after the login: both children are
	// on the services page.
	fakeportal.Eventually(t, func() bool {
		page := d.page("/")
		return strings.Contains(page, e2eChild) && strings.Contains(page, e2eOtherChild)
	})

	// The creation form offers one grant per identity; the token is made from
	// the value the page itself renders.
	tokensPage := d.page("/tokens")
	principalGrant := e2eService + "|" + store.GrantSelf
	if !strings.Contains(tokensPage, `name="grant" value="`+principalGrant+`"`) {
		t.Fatalf("the tokens page does not offer the self scope for the connected service")
	}
	childGrant := e2eGrantFor(t, tokensPage, e2eService, e2eChild)
	principalToken := d.createToken(e2eTokenLabel, principalGrant)

	// 4. The principal's token sees the connected service, its tools and the
	// identity the call is made as.
	principalMCP := connectMCP(t, info.MCPURL, principalToken)

	var listing struct {
		Services []struct {
			Name   string `json:"name"`
			State  string `json:"state"`
			Actors []struct {
				ID       string `json:"id"`
				Name     string `json:"name"`
				Relation string `json:"relation"`
			} `json:"actors"`
		} `json:"services"`
	}
	if err := json.Unmarshal([]byte(toolText(t, callTool(t, principalMCP, "list_services", nil))), &listing); err != nil {
		t.Fatalf("list_services answered something that is not the JSON object of contracts section 11: %v", err)
	}
	if len(listing.Services) != 1 || listing.Services[0].Name != e2eService {
		t.Fatalf("list_services names %d services, want only %q", len(listing.Services), e2eService)
	}
	health := listing.Services[0]
	if health.State != string(tara.StateConnected) {
		t.Errorf("list_services reports state %q, want %q", health.State, tara.StateConnected)
	}
	// The token is granted the principal only, so the list holds exactly it.
	if len(health.Actors) != 1 {
		t.Fatalf("list_services reports %d identities, want the granted one", len(health.Actors))
	}
	if health.Actors[0].ID != e2eOwnerCode {
		t.Errorf("list_services reports an identity that is not the granted principal")
	}
	if health.Actors[0].Name != e2ePrincipal {
		t.Errorf("list_services reports the identity's name as %q, want %q", health.Actors[0].Name, e2ePrincipal)
	}
	if health.Actors[0].Relation != "SELF" {
		t.Errorf("list_services reports the principal's relation as %q, want %q", health.Actors[0].Relation, "SELF")
	}

	var described struct {
		Name  string `json:"name"`
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(toolText(t, callTool(t, principalMCP, "describe_service",
		map[string]any{"service": e2eService}))), &described); err != nil {
		t.Fatalf("describe_service answered something that is not JSON: %v", err)
	}
	// The expectation is the provider's own list and not a copy of today's
	// names: a tool the plugin gains later is expected here without this test
	// changing, while a tool the router leaves out is still caught.
	wantTools := e2eProviderTools(t, testDeps(p).services(), e2eService)
	if described.Name != e2eService {
		t.Errorf("describe_service names the service %q, want %q", described.Name, e2eService)
	}
	if len(described.Tools) != len(wantTools) {
		t.Fatalf("describe_service lists %d tools, want %d", len(described.Tools), len(wantTools))
	}
	for i, want := range wantTools {
		if described.Tools[i].Name != want {
			t.Errorf("describe_service lists tool %d as %q, want %q", i, described.Tools[i].Name, want)
		}
	}

	self := e2eAnswer(t, e2eCallAs(t, principalMCP, "whoami", ""))
	if self.Subject.ID != e2eOwnerCode {
		t.Errorf("whoami's subject is not the logged-in principal")
	}
	if self.Subject.Name != e2ePrincipal {
		t.Errorf("whoami's subject name is %q, want %q", self.Subject.Name, e2ePrincipal)
	}
	if self.Data.Name != e2ePrincipal {
		t.Errorf("whoami reports the identity as %q, want the fake person %q", self.Data.Name, e2ePrincipal)
	}
	if self.Data.Relation != "SELF" {
		t.Errorf("whoami reports the relation as %q, want %q", self.Data.Relation, "SELF")
	}

	// 5. A token granted one child: naming the principal is refused, naming the
	// child is a call as the child.
	childToken := d.createToken(e2eChildLabel, childGrant)
	childMCP := connectMCP(t, info.MCPURL, childToken)

	refused := e2eCallAs(t, childMCP, "whoami", "")
	e2eRequireCode(t, refused, tara.CodeDenied)

	asChild := e2eAnswer(t, e2eCallAs(t, childMCP, "whoami", e2eChildCode))
	if asChild.Subject.ID != e2eChildCode {
		t.Errorf("whoami's subject is not the child the call was made as")
	}
	if asChild.Subject.Name != e2eChild {
		t.Errorf("whoami's subject name is %q, want %q", asChild.Subject.Name, e2eChild)
	}
	if asChild.Data.Name != e2eChild {
		t.Errorf("whoami reports the identity as %q, want the fake child %q", asChild.Data.Name, e2eChild)
	}
	if got := p.Subject(p.LastSession()); got != e2eChildCode {
		t.Errorf("the portal's session does not resolve to the child after the call")
	}

	// 6. A disabled service serves no call, whoever asks: its confirmed scope is
	// cleared, so the selector rule becomes dormant and grants nothing.
	if status, _ := d.postForm("/services/"+e2eService+"/disable", nil); status != http.StatusSeeOther {
		t.Fatalf("POST the disable form = %d, want %d", status, http.StatusSeeOther)
	}
	offline := e2eCallAs(t, principalMCP, "whoami", "")
	e2eRequireCode(t, offline, tara.CodeDenied)

	// 7. The audit page shows what was done: both successful calls and both
	// refusals.
	rows := e2eAuditRows(t, d.page("/audit"))
	if !e2eHasRow(rows, "call", e2eTokenLabel, "whoami", "ok") {
		t.Errorf("the audit has no successful whoami call of the principal's token")
	}
	if !e2eHasRow(rows, "call", e2eChildLabel, "whoami", "ok") {
		t.Errorf("the audit has no successful whoami call of the child's token")
	}
	if !e2eHasRow(rows, "denied", e2eChildLabel, "whoami", string(tara.CodeDenied)) {
		t.Errorf("the audit has no refused call of the child's token")
	}
	if !e2eHasRow(rows, "denied", e2eTokenLabel, "whoami", string(tara.CodeDenied)) {
		t.Errorf("the audit has no call refused because the disabled service's selector rule is dormant")
	}

	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

// TestRestartKeepsSession: after the daemon stops through the update path and a
// new daemon starts on the same state directory, the portal session comes back
// without a new login, and the requests carry the cookie the refresh rotated in,
// not the one the login handed out.
func TestRestartKeepsSession(t *testing.T) {
	p := fakeportal.New(t)
	// Close to 04:00 local, so the refresh rotation and the quiet-hour install
	// both happen within a few minutes of clock time.
	p.Clock = fakeportal.NewFakeClock(time.Date(2026, 1, 1, 3, 50, 0, 0, time.Local))
	p.SetTTL(8 * time.Minute)
	p.AddPerson(e2ePrincipalID, e2ePrincipal)

	var token string
	dir := seedDir(t, func(st *store.Store) {
		if err := st.SetAdminHash(e2eAdminHash, p.Clock.Now().Unix(), nil); err != nil {
			t.Fatalf("store.SetAdminHash: %v", err)
		}
		token = seedToken(t, p, st)
	})

	exe := filepath.Join(t.TempDir(), "tara-brokerd")
	if err := os.WriteFile(exe, []byte("old binary"), 0o755); err != nil {
		t.Fatalf("writing the old binary: %v", err)
	}
	checker := &fakeChecker{now: p.Clock.Now, latestTag: "v1.2.4", fetchBinary: []byte("new binary")}
	var rec replaceRecord
	var up *updater
	var stSeen *store.Store

	d := testDepsWith(p, func(st *store.Store) { stSeen = st })
	d.updates = updateDeps{
		checker:    checker,
		logger:     discardLogger(),
		goos:       "linux",
		executable: func() (string, error) { return exe, nil },
		writable:   func(string) bool { return true },
		replace: func(path string, binary []byte) error {
			rec.record(p.Clock.Now(), path, binary)
			return update.Replace(path, binary)
		},
	}
	d.onUpdate = func(u *updater) { up = u }
	cfg := testConfig(dir)
	cfg.AutoUpdate = true
	cfg.Version = "v1.2.3"

	h := startRun(t, cfg, d)
	info := h.waitReady(t)
	if up == nil {
		t.Fatalf("the daemon did not start the update loop")
	}
	waitUpdateParked(t, up)

	// Log in through the dashboard the way the owner does.
	dh := newE2EDashboard(t, info.DashboardURL)
	dh.login()
	if status, _ := dh.postForm("/services/"+e2eService+"/enable", nil); status != http.StatusSeeOther {
		t.Fatalf("POST the enable form = %d, want %d", status, http.StatusSeeOther)
	}
	if status, _ := dh.postForm("/services/"+e2eService+"/login", url.Values{
		"method": {string(tara.LoginSmartIDQR)},
	}); status != http.StatusSeeOther {
		t.Fatalf("POST the login form = %d, want %d", status, http.StatusSeeOther)
	}
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool { return dh.loginStatus().QR != "" })
	p.LoginAs(e2ePrincipalID)
	p.Confirm()
	p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool { return dh.loginStatus().State == e2eStateDone })

	if stSeen == nil {
		t.Fatalf("the test did not receive the daemon's store")
	}
	sess, err := stSeen.LoadSession(e2eService)
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	firstCookie := ""
	for _, c := range sess.Cookies {
		if c.Name == "__Host-SESSION" {
			firstCookie = c.Value
		}
	}
	if firstCookie == "" {
		t.Fatalf("the stored session carries no session cookie")
	}

	// Move the clock to just before the session's refresh, so the daily update
	// check happens first and the refresh rotates the cookie right after it.
	refreshAt := time.Unix(sess.ExpiresAt, 0).Add(-tara.RefreshMargin)
	if !refreshAt.After(p.Clock.Now()) {
		t.Fatalf("the test's refresh is not in the future")
	}
	if wait := refreshAt.Add(-2 * time.Second).Sub(p.Clock.Now()); wait > 0 {
		p.Clock.Advance(wait)
	}
	fakeportal.Eventually(t, func() bool { return len(checker.fetchTags()) == 1 })
	waitUpdateParked(t, up)

	rotated := p.NewSession(e2ePrincipalID)
	p.SetCookieNext("GET", "/sso/refresh", &http.Cookie{
		Name:     "__Host-SESSION",
		Value:    rotated,
		Path:     "/",
		Secure:   true,
		HttpOnly: true,
	})
	p.Clock.Advance(3 * time.Second)
	p.WaitRequest(t, "GET", "/sso/refresh")
	fakeportal.Eventually(t, func() bool {
		got, err := stSeen.LoadSession(e2eService)
		if err != nil {
			return false
		}
		for _, c := range got.Cookies {
			if c.Name == "__Host-SESSION" && c.Value == rotated {
				return true
			}
		}
		return false
	})

	// The quiet hour installs the release and stops the daemon.
	target := time.Date(2026, 1, 1, 4, 0, 0, 0, time.Local)
	if !target.After(p.Clock.Now()) {
		t.Fatalf("the test's quiet hour has passed")
	}
	p.Clock.Advance(target.Sub(p.Clock.Now()))
	if err := h.wait(t); err != nil {
		t.Errorf("run returned %v after the update stopped the daemon, want nil", err)
	}
	called, _, replacedAt, _ := rec.snapshot()
	if !called {
		t.Fatalf("the update never replaced the binary")
	}
	if !replacedAt.Equal(target) {
		t.Errorf("the update was installed at %v, want %v (04:00 local)", replacedAt, target)
	}
	got, err := os.ReadFile(exe)
	if err != nil {
		t.Fatalf("reading the replaced binary: %v", err)
	}
	if string(got) != "new binary" {
		t.Errorf("the binary on disk is not the fetched release")
	}

	// A new daemon on the same state directory recovers the session without a
	// new login.
	p.ResetRequests()
	h2 := startRun(t, testConfig(dir), testDeps(p))
	info2 := h2.waitReady(t)
	sessMCP := connectMCP(t, info2.MCPURL, token)
	eventuallyConnected(t, sessMCP)
	for _, rec := range p.Requests() {
		if rec.Path == "/sso/login" {
			t.Errorf("the restart started a new login, want the stored session recovered")
			break
		}
	}

	// The call's request carries the rotated cookie, not the first one.
	p.ResetRequests()
	e2eAnswer(t, e2eCallAs(t, sessMCP, "whoami", ""))
	reqs := p.Requests()
	if len(reqs) == 0 {
		t.Fatalf("the call after the restart sent no request to the portal")
	}
	rotatedSeen := false
	for _, rec := range reqs {
		header := rec.Header.Get("Cookie")
		if strings.Contains(header, firstCookie) {
			t.Errorf("a request after the restart carried the session cookie from before the update")
		}
		if strings.Contains(header, rotated) {
			rotatedSeen = true
		}
	}
	if !rotatedSeen {
		t.Errorf("no request after the restart carried the rotated session cookie")
	}
	if err := h2.stop(t); err != nil {
		t.Errorf("the second run returned %v after its context ended, want nil", err)
	}
}

// secondPortal stands for a portal the production catalog does not know: the
// health plugin under its own name and title. Embedding keeps every method the
// fake portal speaks (endpoints, liveness, login, tools, manifest), so the
// daemon must take it in through the one provider list alone.
type secondPortal struct {
	*health.Service
	// ReadCare shadows the promoted method so this injected wrapper is not a
	// second tara.CareSource.
	ReadCare struct{}
}

func (s secondPortal) Name() string  { return "second" }
func (s secondPortal) Title() string { return "Second portal" }

// Tools leaves the stored-read descriptor out: this wrapper is not a
// tara.CareSource, and service.Compile refuses a stored read on any other
// provider.
func (s secondPortal) Tools() []service.Tool { return withoutStoredReadTools(s.Service.Tools()) }

func withoutStoredReadTools(tools []service.Tool) []service.Tool {
	out := make([]service.Tool, 0, len(tools))
	for _, tool := range tools {
		if tool.StoredRead != "" {
			continue
		}
		out = append(out, tool)
	}
	return out
}

// providerNameList is the ordered service name of a provider list.
func providerNameList(providers []service.Provider) []string {
	names := make([]string, 0, len(providers))
	for _, p := range providers {
		names = append(names, p.Name())
	}
	return names
}

// titlesOf is the ordered title of a provider list.
func titlesOf(providers []service.Provider) []string {
	titles := make([]string, 0, len(providers))
	for _, p := range providers {
		titles = append(titles, p.Title())
	}
	return titles
}

// missingToolRows returns the tool names the Tokens page does not offer as a
// checkbox of one granted identity.
func missingToolRows(page, grant string, tools []string) []string {
	var missing []string
	for _, name := range tools {
		if !strings.Contains(page, `name="tool" value="`+grant+"|"+name+`"`) {
			missing = append(missing, name)
		}
	}
	return missing
}

// TestFourthPortalNoWiring appends a plugin the production catalog does not
// know to the real discovered catalog and requires the whole resulting list in
// all three places the one provider slice drives: the service status the daemon
// reports (count and order of every catalog portal plus the injected one), the
// dashboard — including the tool checkboxes the Tokens page offers for the
// injected provider and its granted identity — and the tools an agent is
// granted over MCP. The compile hook stands for the production one, so the
// daemon must also compile that same complete list once, before the core.
func TestFourthPortalNoWiring(t *testing.T) {
	p := fakeportal.New(t)
	dir := filepath.Join(ctlShortDir(t), "state")

	// The full expected list: the catalog as the daemon registers it in
	// production, then the injected portal last.
	base := catalog.Providers()
	wantNames := make([]string, 0, len(base)+1)
	for _, prov := range base {
		wantNames = append(wantNames, prov.Name())
	}
	wantNames = append(wantNames, "second")

	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("opening the store to seed it: %v", err)
	}
	if err := st.SetAdminHash(e2eAdminHash, p.Clock.Now().Unix(), nil); err != nil {
		t.Fatalf("store.SetAdminHash: %v", err)
	}
	// Only the injected portal is connected: the catalog's own portals stay
	// disabled, so nothing in this test addresses a host outside the fake.
	seedLoginFor(t, p, st, "second")
	secondToken := seedTokenFor(t, p, st, "second", "second-agent")
	if err := st.Close(); err != nil {
		t.Fatalf("closing the seeded store: %v", err)
	}

	d := testDeps(p)
	d.services = func() []service.Provider {
		return append(catalog.Providers(),
			secondPortal{Service: health.New(health.Options{Origin: p.URL})})
	}
	var compiled int
	d.policies = func(providers []service.Provider) (map[string]tara.Policy, error) {
		compiled++
		if got := providerNameList(providers); strings.Join(got, ",") != strings.Join(wantNames, ",") {
			t.Errorf("the daemon compiled %v, want the whole catalog then the injected portal %v",
				got, wantNames)
		}
		return service.Compile(providers)
	}

	h := startRun(t, testConfig(dir), d)
	info := h.waitReady(t)
	if compiled != 1 {
		t.Fatalf("the daemon compiled the provider list %d times, want once before the core", compiled)
	}

	// 1. The service status the daemon reports over its control socket: every
	// catalog portal and the injected one, in the order of the one list.
	sock := filepath.Join(dir, "control.sock")
	resp, body := ctlDo(t, ctlUnixClient(sock), http.MethodGet, "/v1/services", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/services = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	type controlStatus struct {
		Service string `json:"service"`
		Title   string `json:"title"`
		State   string `json:"state"`
	}
	var statuses []controlStatus
	if err := json.Unmarshal(body, &statuses); err != nil {
		t.Fatalf("GET /v1/services did not answer a JSON array: %v", err)
	}
	if len(statuses) != len(wantNames) {
		t.Fatalf("the status list holds %d services, want %d (the catalog plus the injected portal)",
			len(statuses), len(wantNames))
	}
	for i, want := range wantNames {
		if statuses[i].Service != want {
			t.Errorf("status %d names %q, want %q", i, statuses[i].Service, want)
		}
	}
	if last := statuses[len(wantNames)-1]; last.Title != "Second portal" {
		t.Errorf("the injected portal reports the title %q, want %q", last.Title, "Second portal")
	}
	for i, prov := range base {
		if statuses[i].Title != prov.Title() {
			t.Errorf("status %d reports the title %q, the catalog has %q",
				i, statuses[i].Title, prov.Title())
		}
	}
	fakeportal.Eventually(t, func() bool {
		_, fresh := ctlDo(t, ctlUnixClient(sock), http.MethodGet, "/v1/services", "")
		var now []controlStatus
		if err := json.Unmarshal(fresh, &now); err != nil {
			return false
		}
		for _, s := range now {
			if s.Service == "second" {
				return s.State == string(tara.StateConnected)
			}
		}
		return false
	})

	// 2. The dashboard: every portal is a block of its own, and the Tokens page
	// offers the injected portal's tools to its granted identity. Those rows
	// come from the provider list the daemon handed the dashboard, so a portal
	// that reached the core but not the dashboard would be missing here.
	dash := newE2EDashboard(t, info.DashboardURL)
	dash.login()
	page := dash.page("/")
	for _, want := range append(append([]string{}, titlesOf(base)...), "Second portal") {
		if !strings.Contains(page, want) {
			t.Errorf("the dashboard services page does not show %q", want)
		}
	}
	wantTools := e2eProviderTools(t, d.services(), "second")
	grant := "second|" + store.GrantSelf
	deadline := time.Now().Add(time.Second)
	for {
		tokensPage := dash.page("/tokens")
		missing := missingToolRows(tokensPage, grant, wantTools)
		if len(missing) == 0 {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("the Tokens page offers no tool checkbox for the granted identity of the "+
				"injected portal, missing %v", missing)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 3. The granted tools: an agent token of the injected plugin sees its
	// service and its tool list through the router.
	sess := connectMCP(t, info.MCPURL, secondToken)
	var listing struct {
		Services []struct {
			Name string `json:"name"`
		} `json:"services"`
	}
	if err := json.Unmarshal([]byte(toolText(t, callTool(t, sess, "list_services", nil))), &listing); err != nil {
		t.Fatalf("list_services answered something that is not JSON: %v", err)
	}
	if len(listing.Services) != 1 || listing.Services[0].Name != "second" {
		names := make([]string, 0, len(listing.Services))
		for _, s := range listing.Services {
			names = append(names, s.Name)
		}
		t.Fatalf("list_services names %v, want only the injected plugin", names)
	}
	var described struct {
		Name  string `json:"name"`
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(toolText(t, callTool(t, sess, "describe_service",
		map[string]any{"service": "second"}))), &described); err != nil {
		t.Fatalf("describe_service answered something that is not JSON: %v", err)
	}
	if described.Name != "second" {
		t.Errorf("describe_service names the service %q, want %q", described.Name, "second")
	}
	if len(described.Tools) != len(wantTools) {
		t.Fatalf("describe_service lists %d tools, want %d", len(described.Tools), len(wantTools))
	}
	for i, want := range wantTools {
		if described.Tools[i].Name != want {
			t.Errorf("describe_service lists tool %d as %q, want %q", i, described.Tools[i].Name, want)
		}
	}

	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

// The synthetic people of the dormant-grant test: eleven-digit codes so the
// shared registry records them, and names no failure message prints.
const (
	grantOwnerCode     = "60001019906"
	grantOwnerName     = "Mari Grant"
	grantMatchedCode   = "51203011234"
	grantMatchedName   = "Jaan Grant"
	grantUnmatchedCode = "49001010001"
	grantUnmatchedName = "Kadi Grant"
)

// grantChoiceField matches a grant choice of the new selector form: the
// checkbox value and the person label of its enclosing label.
var grantChoiceField = regexp.MustCompile(`(?s)<label class="pick-who"><input[^>]*name="grant" value="([^"]*)"[^>]*><span class="who">([^<]*)</span>`)

// grantShownField matches the hidden digest of the grant form.
var grantShownField = regexp.MustCompile(`name="shown" value="([^"]*)"`)

// grantChoiceFor returns the form value of the named person's scope on one
// service. The value itself is never put in a failure message.
func grantChoiceFor(t *testing.T, page, service, who string) string {
	t.Helper()
	for _, m := range grantChoiceField.FindAllStringSubmatch(page, -1) {
		if strings.HasPrefix(m[1], service+"|person|") && strings.Contains(m[2], who) {
			return m[1]
		}
	}
	t.Fatalf("the tokens page offers no named-person choice for the person on %q", service)
	return ""
}

// seedGrantPortal stores what an earlier run leaves behind for one enabled
// service: a verified owner login with its principal source and the discovered
// person roster including the children.
func seedGrantPortal(t *testing.T, p *fakeportal.Portal, st *store.Store, service string,
	children []struct{ id, name string }) {
	t.Helper()
	p.AddPerson(grantOwnerCode, grantOwnerName)
	value := p.NewSession(grantOwnerCode)
	now := p.Clock.Now()
	if err := st.SetServiceEnabled(service, true, nil); err != nil {
		t.Fatalf("storing the enabled flag: %v", err)
	}
	if err := st.SaveLogin(store.Principal{ID: grantOwnerCode, Name: grantOwnerName}, store.Session{
		Service:     service,
		UserAgent:   tara.DefaultUserAgent,
		Cookies:     []store.Cookie{{Name: "__Host-SESSION", Value: value, Domain: "portal.test", HostOnly: true, Path: "/", Secure: true, HTTPOnly: true, Expires: now.Add(time.Hour).Unix()}},
		ExpiresAt:   now.Add(15 * time.Minute).Unix(),
		RefreshedAt: now.Unix(),
		CreatedAt:   now.Unix(),
		LoginPerson: true,
	}); err != nil {
		t.Fatalf("storing the verified login: %v", err)
	}
	rows := []store.ActorRow{{ID: grantOwnerCode, Name: grantOwnerName, Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: now.Unix()}}
	for _, child := range children {
		p.AddPerson(child.id, child.name)
		p.AddChild(grantOwnerCode, child.id)
		rows = append(rows, store.ActorRow{ID: child.id, Name: child.name, Kind: "person", Relation: "CHILD1", Switchable: "yes", CheckedAt: now.Unix()})
	}
	if err := st.ReplaceActors(service, grantOwnerCode, rows); err != nil {
		t.Fatalf("storing the person roster: %v", err)
	}
}

// TestGrantBeforeConnect covers E19-T8e: the owner creates a scoped token for a
// disabled, never-used service in the dashboard form; the rule grants nothing
// after saving or enabling alone, and after the service connects it authorizes
// only the named person without editing the token, denying an unmatched person.
func TestGrantBeforeConnect(t *testing.T) {
	p := fakeportal.New(t)
	children := []struct{ id, name string }{
		{grantMatchedCode, grantMatchedName},
		{grantUnmatchedCode, grantUnmatchedName},
	}
	// The state left by an earlier run: one verified portal with the person
	// roster, and the admin password. The target service is not enabled and
	// has never been used.
	dir := seedDir(t, func(st *store.Store) {
		if err := st.SetAdminHash(e2eAdminHash, p.Clock.Now().Unix(), nil); err != nil {
			t.Fatalf("store.SetAdminHash: %v", err)
		}
		seedGrantPortal(t, p, st, e2eService, children)
	})

	d := testDeps(p)
	d.services = func() []service.Provider {
		return []service.Provider{
			health.New(health.Options{Origin: p.URL}),
			secondPortal{Service: health.New(health.Options{Origin: p.URL})},
		}
	}

	h := startRun(t, testConfig(dir), d)
	info := h.waitReady(t)

	dash := newE2EDashboard(t, info.DashboardURL)
	dash.login()

	// 1. The creation form offers a named-person scope on the disabled,
	// never-used portal; the token is created from the value the page renders.
	tokensPage := dash.page("/tokens")
	choice := grantChoiceFor(t, tokensPage, "second", grantMatchedName)
	shown := grantShownField.FindStringSubmatch(tokensPage)
	if shown == nil || shown[1] == "" {
		t.Fatal("the tokens page carries no grant form digest")
	}
	status, created := dash.postForm("/tokens", url.Values{
		"label":    {e2eTokenLabel},
		"shown":    {shown[1]},
		"grant":    {choice},
		"alltools": {choice},
	})
	if status != http.StatusOK {
		t.Fatalf("POST /tokens for the disabled service = %d, want %d", status, http.StatusOK)
	}
	m := e2eTokenCell.FindStringSubmatch(created)
	if m == nil {
		t.Fatal("the created-token page carries no token string")
	}
	token := m[1]
	sess := connectMCP(t, info.MCPURL, token)

	listServices := func() []string {
		var listing struct {
			Services []struct {
				Name   string `json:"name"`
				Actors []struct {
					ID string `json:"id"`
				} `json:"actors"`
			} `json:"services"`
		}
		if err := json.Unmarshal([]byte(toolText(t, callTool(t, sess, "list_services", nil))), &listing); err != nil {
			t.Fatalf("list_services answered something that is not JSON: %v", err)
		}
		var names []string
		for _, s := range listing.Services {
			names = append(names, s.Name)
		}
		return names
	}

	// 2. After saving, the dormant rule grants nothing: the service is not
	// listed and the named person cannot be called.
	if names := listServices(); len(names) != 0 {
		t.Errorf("list_services lists %d services for a dormant rule, want none", len(names))
	}
	e2eRequireCode(t, e2eCallServiceAs(t, sess, "second", "whoami", grantMatchedCode), tara.CodeDenied)

	// 3. Enabling the service alone still grants nothing: there is no verified
	// principal, so the rule stays dormant.
	if status, _ := dash.postForm("/services/second/enable", nil); status != http.StatusSeeOther {
		t.Fatalf("POST the enable form = %d, want %d", status, http.StatusSeeOther)
	}
	if names := listServices(); len(names) != 0 {
		t.Errorf("list_services lists %d services after enable alone, want none", len(names))
	}
	e2eRequireCode(t, e2eCallServiceAs(t, sess, "second", "whoami", grantMatchedCode), tara.CodeDenied)

	// 4. Connect the service as the known owner. The rule binds without any
	// edit of the token.
	if status, _ := dash.postForm("/services/second/login", url.Values{
		"method": {string(tara.LoginSmartIDQR)},
	}); status != http.StatusSeeOther {
		t.Fatalf("POST the login form = %d, want %d", status, http.StatusSeeOther)
	}
	p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")
	p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool {
		return dash.loginStatusFor("second").QR != ""
	})
	p.LoginAs(grantOwnerCode)
	p.Confirm()
	p.Clock.AdvanceUntil(t, tara.LoginPoll, func() bool {
		return dash.loginStatusFor("second").State == e2eStateDone
	})

	fakeportal.Eventually(t, func() bool {
		var listing struct {
			Services []struct {
				Name   string `json:"name"`
				Actors []struct {
					ID string `json:"id"`
				} `json:"actors"`
			} `json:"services"`
		}
		text, ok := func() (string, bool) {
			res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_services", Arguments: nil})
			if err != nil || res == nil || res.IsError || len(res.Content) != 1 {
				return "", false
			}
			tc, ok := res.Content[0].(*mcp.TextContent)
			if !ok {
				return "", false
			}
			return tc.Text, true
		}()
		if !ok {
			return false
		}
		if err := json.Unmarshal([]byte(text), &listing); err != nil {
			return false
		}
		for _, s := range listing.Services {
			if s.Name == "second" && len(s.Actors) == 1 && s.Actors[0].ID == grantMatchedCode {
				return true
			}
		}
		return false
	})

	// 5. Only the matched person is usable and an unmatched person is denied.
	var listing struct {
		Services []struct {
			Name   string `json:"name"`
			Actors []struct {
				ID string `json:"id"`
			} `json:"actors"`
		} `json:"services"`
	}
	if err := json.Unmarshal([]byte(toolText(t, callTool(t, sess, "list_services", nil))), &listing); err != nil {
		t.Fatalf("list_services answered something that is not JSON: %v", err)
	}
	if len(listing.Services) != 1 || listing.Services[0].Name != "second" {
		t.Fatalf("list_services names %d services, want only the connected target portal", len(listing.Services))
	}
	if len(listing.Services[0].Actors) != 1 || listing.Services[0].Actors[0].ID != grantMatchedCode {
		t.Error("list_services does not report exactly the matched represented person for the token")
	}
	answer := e2eAnswer(t, e2eCallServiceAs(t, sess, "second", "whoami", grantMatchedCode))
	if answer.Subject.ID != grantMatchedCode {
		t.Error("whoami as the matched represented person does not name that person as subject")
	}
	e2eRequireCode(t, e2eCallServiceAs(t, sess, "second", "whoami", grantUnmatchedCode), tara.CodeDenied)
	e2eRequireCode(t, e2eCallServiceAs(t, sess, "second", "whoami", ""), tara.CodeDenied)

	if err := h.stop(t); err != nil {
		t.Errorf("run returned %v after its context ended, want nil", err)
	}
}

// careCountHealth wraps the real health plugin for the stored care test: its
// care_team handler records whether it was called with an operation (a real
// broker Run always passes one) and ReadCare counts background refreshes.
type careCountHealth struct {
	*health.Service
	mu        sync.Mutex
	careCalls int
	sawOp     bool
	readCalls int
}

var _ service.Provider = (*careCountHealth)(nil)

func (w *careCountHealth) Tools() []service.Tool {
	tools := w.Service.Tools()
	for i := range tools {
		if tools[i].Name != "care_team" {
			continue
		}
		inner := tools[i].Handler
		tools[i].Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
			w.mu.Lock()
			w.careCalls++
			if op != nil {
				w.sawOp = true
			}
			w.mu.Unlock()
			return inner(ctx, op, args)
		}
	}
	return tools
}

func (w *careCountHealth) ReadCare(ctx context.Context, op *tara.Op) (tara.CareData, error) {
	data, err := w.Service.ReadCare(ctx, op)
	w.mu.Lock()
	w.readCalls++
	w.mu.Unlock()
	return data, err
}

func (w *careCountHealth) snapshot() (careCalls int, sawOp bool, readCalls int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.careCalls, w.sawOp, w.readCalls
}

func (w *careCountHealth) resetCounts() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.careCalls, w.sawOp, w.readCalls = 0, false, 0
}

// seedStoredCareDaemon prepares one daemon state directory whose care evidence
// is months older than the fake clock's current time, with a fresh valid
// session or no session for the disconnected case. It returns the state dir,
// the agent token and the old care observation time. No failure message prints
// a token or personal code.
func seedStoredCareDaemon(t *testing.T, p *fakeportal.Portal, connected bool) (dir, token string, oldAt int64) {
	t.Helper()
	p.AddPerson(e2eOwnerCode, e2ePrincipal)
	sessionCookie := func(now time.Time, value string) store.Cookie {
		return store.Cookie{
			Name:     "__Host-SESSION",
			Value:    value,
			Domain:   "portal.test",
			HostOnly: true,
			Path:     "/",
			Secure:   true,
			HTTPOnly: true,
			Expires:  now.Add(15 * time.Minute).Unix(),
		}
	}
	dir = seedDir(t, func(st *store.Store) {
		oldAt = p.Clock.Now().Unix()
		if err := st.SetServiceEnabled("health", true, nil); err != nil {
			t.Fatalf("storing the enabled flag: %v", err)
		}
		firstNow := p.Clock.Now()
		if err := st.SaveLogin(
			store.Principal{ID: e2eOwnerCode, Name: e2ePrincipal},
			store.Session{
				Service:     "health",
				UserAgent:   tara.DefaultUserAgent,
				Cookies:     []store.Cookie{sessionCookie(firstNow, p.NewSession(e2eOwnerCode))},
				ExpiresAt:   firstNow.Add(15 * time.Minute).Unix(),
				RefreshedAt: firstNow.Unix(),
				CreatedAt:   firstNow.Unix(),
				LoginPerson: true,
			}); err != nil {
			t.Fatalf("storing the initial login: %v", err)
		}
		if err := st.ReplaceActors("health", e2eOwnerCode, []store.ActorRow{
			{ID: e2eOwnerCode, Name: e2ePrincipal, Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: oldAt},
		}); err != nil {
			t.Fatalf("storing the actor cache: %v", err)
		}
		if err := st.RecordCare("health", e2eOwnerCode, e2eOwnerCode, store.CareRecord{
			GPCode:       "G1",
			GPName:       "Doctor One",
			GPList:       "List One",
			PracticeReg:  "00000001",
			PracticeName: "Clinic One",
			PlatformCode: "PC1",
			PlatformName: "Platform One",
			PlatformHost: "clinic.example",
		}, oldAt); err != nil {
			t.Fatalf("storing the care observation: %v", err)
		}

		// Move the fake clock months ahead and store a fresh session at that
		// later time, so the stored care evidence is months old.
		p.Clock.Advance(180 * 24 * time.Hour)
		now := p.Clock.Now()
		value := p.NewSession(e2eOwnerCode)
		if err := st.SaveLogin(
			store.Principal{ID: e2eOwnerCode, Name: e2ePrincipal},
			store.Session{
				Service:     "health",
				UserAgent:   tara.DefaultUserAgent,
				Cookies:     []store.Cookie{sessionCookie(now, value)},
				ExpiresAt:   now.Add(15 * time.Minute).Unix(),
				RefreshedAt: now.Unix(),
				CreatedAt:   now.Unix(),
				LoginPerson: true,
			}); err != nil {
			t.Fatalf("storing the later login: %v", err)
		}
		if err := st.ReplaceActors("health", e2eOwnerCode, []store.ActorRow{
			{ID: e2eOwnerCode, Name: e2ePrincipal, Kind: "person", Relation: "SELF", Switchable: "yes", CheckedAt: now.Unix()},
		}); err != nil {
			t.Fatalf("storing the later actor cache: %v", err)
		}
		if !connected {
			if err := st.DeleteSession("health"); err != nil {
				t.Fatalf("removing the stored session: %v", err)
			}
		}
		tok, hash, err := tara.NewAgentToken()
		if err != nil {
			t.Fatalf("NewAgentToken: %v", err)
		}
		grants := []store.Grant{{Service: "health", PrincipalID: e2eOwnerCode, ActorID: e2eOwnerCode}}
		if _, err := st.CreateToken("stored-care-laptop", hash, grants, now.Unix(), nil); err != nil {
			t.Fatalf("CreateToken: %v", err)
		}
		token = tok
	})
	return dir, token, oldAt
}

// TestCareTeamNeverReadsRemote: the stored care_team read answers from months
// old cached evidence in both the connected and the disconnected state without
// running a broker operation, calling HTTP, switching identity or logging in.
func TestCareTeamNeverReadsRemote(t *testing.T) {
	type careEntry struct {
		Source string `json:"source"`
		GP     struct {
			Code string `json:"code"`
			Name string `json:"name"`
			List string `json:"list"`
		} `json:"gp"`
		Practice struct {
			RegCode string `json:"reg_code"`
			Name    string `json:"name"`
		} `json:"practice"`
		Platform struct {
			Code string `json:"code"`
			Name string `json:"name"`
			Host string `json:"host"`
		} `json:"platform"`
		Match        string            `json:"match"`
		Message      string            `json:"message"`
		GrantedTools []json.RawMessage `json:"granted_tools"`
	}
	type careAnswer struct {
		Subject struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"subject"`
		Data struct {
			Current       *careEntry        `json:"current"`
			LastCheckedAt *int64            `json:"last_checked_at"`
			ChangedAt     *int64            `json:"changed_at"`
			StaleHint     bool              `json:"stale_hint"`
			Previous      []json.RawMessage `json:"previous"`
			Complete      bool              `json:"complete"`
		} `json:"data"`
	}
	checkCareAnswer := func(t *testing.T, sess *mcp.ClientSession, oldAt int64) {
		t.Helper()
		res := callTool(t, sess, "call", map[string]any{
			"service": "health", "tool": "care_team", "args": map[string]any{"limit": 5},
		})
		text := toolText(t, res)
		var answer careAnswer
		if err := json.Unmarshal([]byte(text), &answer); err != nil {
			t.Fatalf("care_team answer is not the subject/data envelope: %v", err)
		}
		if answer.Subject.ID != e2eOwnerCode {
			t.Errorf("the subject is not the stored source principal")
		}
		if answer.Subject.Name != e2ePrincipal {
			t.Errorf("subject name = %q, want %q", answer.Subject.Name, e2ePrincipal)
		}
		if answer.Data.Current == nil {
			t.Fatal("current is null, want the stored care route")
		}
		cur := answer.Data.Current
		if cur.Source != "health" {
			t.Errorf("source = %q, want %q", cur.Source, "health")
		}
		if cur.GP.Code != "G1" || cur.GP.Name != "Doctor One" || cur.GP.List != "List One" {
			t.Errorf("gp = {%q, %q, %q}, want {%q, %q, %q}",
				cur.GP.Code, cur.GP.Name, cur.GP.List, "G1", "Doctor One", "List One")
		}
		if cur.Practice.RegCode != "00000001" || cur.Practice.Name != "Clinic One" {
			t.Errorf("practice = {%q, %q}, want {%q, %q}",
				cur.Practice.RegCode, cur.Practice.Name, "00000001", "Clinic One")
		}
		if cur.Platform.Code != "PC1" || cur.Platform.Name != "Platform One" || cur.Platform.Host != "clinic.example" {
			t.Errorf("platform = {%q, %q, %q}, want {%q, %q, %q}",
				cur.Platform.Code, cur.Platform.Name, cur.Platform.Host,
				"PC1", "Platform One", "clinic.example")
		}
		if cur.Match != "unknown" {
			t.Errorf("match = %q, want %q", cur.Match, "unknown")
		}
		if cur.Message != "platform unknown to the broker" {
			t.Errorf("message = %q, want the fixed unknown-platform message", cur.Message)
		}
		if len(cur.GrantedTools) != 0 {
			t.Errorf("granted_tools has %d entries, want none without a target grant", len(cur.GrantedTools))
		}
		if answer.Data.LastCheckedAt == nil || *answer.Data.LastCheckedAt != oldAt {
			t.Errorf("last_checked_at is not the months-old stored check time")
		}
		if answer.Data.ChangedAt != nil {
			t.Error("changed_at is not null for a first observation")
		}
		if answer.Data.StaleHint {
			t.Error("stale_hint = true, want false")
		}
		if len(answer.Data.Previous) != 0 || !answer.Data.Complete {
			t.Error("previous/complete do not describe the single stored route")
		}
	}

	t.Run("connected", func(t *testing.T) {
		p := fakeportal.New(t)
		dir, token, oldAt := seedStoredCareDaemon(t, p, true)
		wrapper := &careCountHealth{Service: health.New(health.Options{Origin: p.URL})}
		d := testDeps(p)
		d.services = func() []service.Provider { return []service.Provider{wrapper} }
		h := startRun(t, testConfig(dir), d)
		info := h.waitReady(t)
		sess := connectMCP(t, info.MCPURL, token)
		eventuallyConnected(t, sess)
		// The connect-time background care pass may read once; let it finish
		// and reset the counters before the stored read.
		fakeportal.Eventually(t, func() bool {
			_, _, reads := wrapper.snapshot()
			return reads >= 1
		})
		wrapper.resetCounts()
		p.ResetRequests()
		checkCareAnswer(t, sess, oldAt)
		calls, sawOp, reads := wrapper.snapshot()
		if sawOp {
			t.Error("the care_team handler received an operation, want the stored read with no client")
		}
		if calls != 1 {
			t.Errorf("the care_team handler ran %d time(s), want exactly 1", calls)
		}
		if reads != 0 {
			t.Errorf("the stored read called ReadCare %d time(s), want 0", reads)
		}
		if reqs := p.Requests(); len(reqs) != 0 {
			t.Errorf("the stored read sent %d portal request(s), want 0 (no HTTP, switch or login)", len(reqs))
		}
		requireNoCarePortalActions(t, p)
		if err := h.stop(t); err != nil {
			t.Errorf("run returned %v after its context ended, want nil", err)
		}
	})

	t.Run("disconnected", func(t *testing.T) {
		p := fakeportal.New(t)
		dir, token, oldAt := seedStoredCareDaemon(t, p, false)
		wrapper := &careCountHealth{Service: health.New(health.Options{Origin: p.URL})}
		d := testDeps(p)
		d.services = func() []service.Provider { return []service.Provider{wrapper} }
		h := startRun(t, testConfig(dir), d)
		info := h.waitReady(t)
		sess := connectMCP(t, info.MCPURL, token)
		fakeportal.Eventually(t, func() bool { return serviceState(t, sess) == string(tara.StateNotConnected) })
		wrapper.resetCounts()
		p.ResetRequests()
		checkCareAnswer(t, sess, oldAt)
		calls, sawOp, reads := wrapper.snapshot()
		if sawOp {
			t.Error("the care_team handler received an operation, want the stored read with no client")
		}
		if calls != 1 {
			t.Errorf("the care_team handler ran %d time(s), want exactly 1", calls)
		}
		if reads != 0 {
			t.Errorf("the disconnected stored read called ReadCare %d time(s), want 0", reads)
		}
		if reqs := p.Requests(); len(reqs) != 0 {
			t.Errorf("the disconnected stored read sent %d portal request(s), want 0", len(reqs))
		}
		requireNoCarePortalActions(t, p)
		if err := h.stop(t); err != nil {
			t.Errorf("run returned %v after its context ended, want nil", err)
		}
	})
}

// requireNoCarePortalActions checks the recorded request log for the paths
// that would mean the stored read had tried to switch, refresh or log in.
func requireNoCarePortalActions(t *testing.T, p *fakeportal.Portal) {
	t.Helper()
	for _, rec := range p.Requests() {
		switch rec.Path {
		case "/api/current-user", "/sso/login", "/sso/refresh", "/auth/sid/qr-code/init":
			t.Errorf("the stored read called the portal path %q, want none", rec.Path)
		}
	}
}

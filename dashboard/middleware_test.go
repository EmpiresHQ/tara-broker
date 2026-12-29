package dashboard

import (
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

const (
	// testHost is the Host header of every request here that is not testing
	// the host check itself.
	testHost = "dashboard.local:8788"
	// testAdminHash is a stored password hash of the right shape with the cheap
	// test iteration count. This task never checks a password, so it is neither
	// derived nor printed.
	testAdminHash = "pbkdf2-sha256$1000$c2FsdA$a2V5"
)

// header is one response header the tests expect, listed in a fixed order so
// that a failure message is the same on every run.
type header struct{ name, want string }

// wantSecurityHeaders are the headers every response must carry, whatever its
// status.
var wantSecurityHeaders = []header{
	{"Cache-Control", "no-store"},
	{"X-Content-Type-Options", "nosniff"},
	{"X-Frame-Options", "DENY"},
	{"Referrer-Policy", "same-origin"},
	{"Content-Security-Policy",
		"default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'"},
}

// sentinelHandler is what the guard tests put behind the guards: a request
// that passes every one of them reaches this, and nothing else does.
var sentinelHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "sentinel")
})

// guardsOfThisTask wraps next with the guards this task adds, in the order
// Handler puts them. The tests name the layers instead of going through
// Handler, because E6-T3 adds a session check in front of the mux and a page
// then needs a cookie this task cannot have; this file stays as it is.
func guardsOfThisTask(d *Dashboard, next http.Handler) http.Handler {
	return d.withSecurityHeaders(d.withHostCheck(d.withOriginCheck(d.withSetup(next))))
}

// openStore opens a store in a directory of its own.
func openStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// newDashboardWithStore builds a dashboard over s, with testHost allowed.
func newDashboardWithStore(t *testing.T, s *store.Store, hosts ...string) *Dashboard {
	t.Helper()
	if len(hosts) == 0 {
		hosts = []string{testHost}
	}
	d, err := New(Options{
		Broker:             taratest.NewFakeBroker(),
		Store:              s,
		Clock:              tara.RealClock{},
		Hosts:              hosts,
		PasswordIterations: testPasswordIterations,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return d
}

// newDashboard builds a dashboard over a fresh store that already has an
// admin password.
func newDashboard(t *testing.T, hosts ...string) *Dashboard {
	t.Helper()
	s := openStore(t)
	if err := s.SetAdminHash(testAdminHash, 1700000000, nil); err != nil {
		t.Fatalf("SetAdminHash: %v", err)
	}
	return newDashboardWithStore(t, s, hosts...)
}

// do sends one request through h and returns what it answered. extra holds
// headers the request needs; a header named twice is added twice.
func do(t *testing.T, h http.Handler, method, target, host string, extra http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	req.Host = host
	for name, values := range extra {
		for _, v := range values {
			req.Header.Add(name, v)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// body reads the body of a recorded response.
func body(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	b, err := io.ReadAll(rec.Result().Body)
	if err != nil {
		t.Fatalf("reading the response body: %v", err)
	}
	return string(b)
}

func TestNewValidates(t *testing.T) {
	s := openStore(t)
	valid := Options{
		Broker:             taratest.NewFakeBroker(),
		Store:              s,
		Clock:              tara.RealClock{},
		Hosts:              []string{testHost},
		PasswordIterations: testPasswordIterations,
	}
	if _, err := New(valid); err != nil {
		t.Fatalf("New with complete options returned an error: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*Options)
	}{
		{"no broker", func(o *Options) { o.Broker = nil }},
		{"no store", func(o *Options) { o.Store = nil }},
		{"no clock", func(o *Options) { o.Clock = nil }},
		{"no hosts", func(o *Options) { o.Hosts = nil }},
		{"empty hosts", func(o *Options) { o.Hosts = []string{} }},
		{"empty host name", func(o *Options) { o.Hosts = []string{testHost, ""} }},
	}
	for _, tc := range cases {
		opt := valid
		tc.mutate(&opt)
		if _, err := New(opt); err == nil {
			t.Errorf("%s: New accepted the options", tc.name)
		}
	}
}

func TestNoPasswordSetIs503(t *testing.T) {
	// A store without an admin row: the pages send the owner to the setup page,
	// the stylesheet and setup page reach the mux, and the JSON routes answer
	// with the sentence that says what to do.
	d := newDashboardWithStore(t, openStore(t))
	h := d.Handler()

	for _, path := range []string{"/", "/tokens", "/login"} {
		rec := do(t, h, "GET", path, testHost, nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("GET %s without an admin password: status %d, want 303", path, rec.Code)
		}
		if loc := rec.Result().Header.Get("Location"); loc != "/setup" {
			t.Fatalf("GET %s without an admin password: Location %q, want /setup", path, loc)
		}
	}
	if rec := do(t, h, "GET", "/static/style.css", testHost, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /static/style.css without an admin password: status %d, want 200", rec.Code)
	}
	if rec := do(t, h, "GET", "/setup", testHost, nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /setup without an admin password: status %d, want 200", rec.Code)
	}

	const wantText = "No admin password is set. Open the dashboard in a browser to set one."
	rec := do(t, h, "GET", "/api/grants", testHost, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/grants without an admin password: status %d, want 503", rec.Code)
	}
	if got := strings.TrimSpace(body(t, rec)); got != wantText {
		t.Fatalf("GET /api/grants without an admin password: body %q, want %q", got, wantText)
	}

	// With the password set the guards let a request through: a 503 that never
	// lifts would satisfy the checks above too.
	d = newDashboard(t)
	rec = do(t, guardsOfThisTask(d, sentinelHandler), "GET", "/", testHost, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / with an admin password: status %d, want 200", rec.Code)
	}
	if got := body(t, rec); got != "sentinel" {
		t.Errorf("GET / with an admin password: body %q, want the handler behind the guards", got)
	}
	// The static files need no session, so the real chain reaches them too.
	if rec := do(t, d.Handler(), "GET", "/static/style.css", testHost, nil); rec.Code != http.StatusOK {
		t.Errorf("GET /static/style.css with an admin password: status %d, want 200", rec.Code)
	}
}

func TestWrongHostIs403(t *testing.T) {
	const allowed = "dashboard.local:8788"
	d := newDashboard(t, allowed)
	h := d.Handler()

	wrong := []string{
		"evil.example:8788",
		"dashboard.local:9999",
		"dashboard.local",
		"127.0.0.1:8788",
		"",
	}
	for _, host := range wrong {
		rec := do(t, h, "GET", "/", host, nil)
		if rec.Code != http.StatusForbidden {
			t.Errorf("Host %q: status %d, want 403", host, rec.Code)
			continue
		}
		if got := strings.TrimSpace(body(t, rec)); got != "Forbidden" {
			t.Errorf("Host %q: body %q, want %q", host, got, "Forbidden")
		}
	}

	// The allowed host gets through the host check, and the comparison
	// ignores case.
	for _, host := range []string{allowed, "DASHBOARD.LOCAL:8788"} {
		rec := do(t, guardsOfThisTask(d, sentinelHandler), "GET", "/", host, nil)
		if rec.Code != http.StatusOK {
			t.Errorf("Host %q: status %d, want 200", host, rec.Code)
			continue
		}
		if got := body(t, rec); got != "sentinel" {
			t.Errorf("Host %q: body %q, want the handler behind the guards", host, got)
		}
	}
}

func TestPostWithForeignOriginIs403(t *testing.T) {
	d := newDashboard(t)
	h := d.Handler()
	foreign := []string{
		"https://evil.example",
		"http://evil.example",
		"http://" + testHost + "/",
		"https://" + testHost,
	}
	for _, origin := range foreign {
		rec := do(t, h, "POST", "/", testHost, http.Header{"Origin": {origin}})
		if rec.Code != http.StatusForbidden {
			t.Errorf("Origin %q: status %d, want 403", origin, rec.Code)
		}
	}

	// The dashboard's own origin passes the check and reaches the handler
	// behind the guards.
	rec := do(t, guardsOfThisTask(d, sentinelHandler), "POST", "/", testHost,
		http.Header{"Origin": {"http://" + testHost}})
	if rec.Code != http.StatusOK {
		t.Errorf("own Origin: status %d, want 200", rec.Code)
	} else if got := body(t, rec); got != "sentinel" {
		t.Errorf("own Origin: body %q, want the handler behind the guards", got)
	}

	// The origin check is about POSTs: a GET carries no Origin and is served.
	rec = do(t, guardsOfThisTask(d, sentinelHandler), "GET", "/", testHost, nil)
	if rec.Code != http.StatusOK {
		t.Errorf("GET without Origin: status %d, want 200", rec.Code)
	}
}

func TestPostWithoutOriginIs403(t *testing.T) {
	h := newDashboard(t).Handler()
	if rec := do(t, h, "POST", "/", testHost, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("POST without Origin: status %d, want 403", rec.Code)
	}
}

func TestPostWithNullOriginIs403(t *testing.T) {
	h := newDashboard(t).Handler()
	rec := do(t, h, "POST", "/", testHost, http.Header{"Origin": {"null"}})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST with Origin null: status %d, want 403", rec.Code)
	}
}

func TestPostWithTwoOriginsIs403(t *testing.T) {
	h := newDashboard(t).Handler()
	rec := do(t, h, "POST", "/", testHost,
		http.Header{"Origin": {"http://" + testHost, "http://" + testHost}})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST with two Origin headers: status %d, want 403", rec.Code)
	}
}

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	h := newDashboard(t).Handler()
	noPassword := newDashboardWithStore(t, openStore(t)).Handler()

	// The statuses are the ones these guards answer by themselves: from
	// E6-T3 on, a page needs a session, and a path of the mux is not reachable
	// without one.
	cases := []struct {
		name         string
		h            http.Handler
		method, path string
		host         string
		want         int
	}{
		{"static file", h, "GET", "/static/style.css", testHost, http.StatusOK},
		{"static file not found", h, "GET", "/static/no-such-file.css", testHost, http.StatusNotFound},
		{"wrong host", h, "GET", "/", "evil.example", http.StatusForbidden},
		{"foreign origin", h, "POST", "/", testHost, http.StatusForbidden},
		{"no admin password", noPassword, "GET", "/api/grants", testHost, http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		extra := http.Header{}
		if tc.method == "POST" {
			extra.Set("Origin", "https://evil.example")
		}
		rec := do(t, tc.h, tc.method, tc.path, tc.host, extra)
		// The snapshot taken at WriteHeader: a header set after the status
		// line is committed never reaches the client, and the recorder's own
		// map would still show it.
		res := rec.Result()
		if res.StatusCode != tc.want {
			t.Fatalf("%s: status %d, want %d", tc.name, res.StatusCode, tc.want)
		}
		for _, h := range wantSecurityHeaders {
			if got := res.Header.Get(h.name); got != h.want {
				t.Errorf("%s (status %d): header %s is %q, want %q", tc.name, res.StatusCode, h.name, got, h.want)
			}
		}
	}
}

// TestLayoutRenders checks the layout on its own. From E6-T3 on no page is
// reachable without a session, and E6-T4 removes the temporary index page, so
// the test parses the embedded layout with a content block of its own and
// renders that page. This file cannot be edited after this task.
func TestLayoutRenders(t *testing.T) {
	d := newDashboard(t)

	layout, err := fs.ReadFile(templateFS, "templates/"+layoutFile)
	if err != nil {
		t.Fatalf("reading %s: %v", layoutFile, err)
	}
	tmpl, err := template.New("layout").Funcs(pageFuncs).Parse(string(layout))
	if err != nil {
		t.Fatalf("parsing %s: %v", layoutFile, err)
	}
	if _, err := tmpl.Parse(`{{define "content"}}<p>page content</p>{{end}}`); err != nil {
		t.Fatalf("parsing the test page: %v", err)
	}
	d.pages["test"] = tmpl

	rec := httptest.NewRecorder()
	d.render(rec, httptest.NewRequest("GET", "/", nil), http.StatusOK, "test", nil)

	res := rec.Result()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("render: status %d, want 200", res.StatusCode)
	}
	if got := res.Header.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("render: Content-Type %q, want text/html; charset=utf-8", got)
	}
	page := body(t, rec)
	for _, want := range []string{
		"<title>tara-brokerd</title>",
		`href="/static/style.css"`,
		`href="/"`,
		`href="/tokens"`,
		`href="/audit"`,
		`href="/login-details"`,
		`method="post"`,
		`action="/logout"`,
		`<input type="hidden" name="csrf"`,
		"Log out",
		"<p>page content</p>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("render: the page does not contain %q", want)
		}
	}
	// The store is healthy, so the storage-failure line stays away.
	if strings.Contains(page, "Storage failure") {
		t.Error("render: the page shows the storage-failure line while the store is healthy")
	}
}

func TestStaticFile(t *testing.T) {
	h := newDashboard(t).Handler()

	res := do(t, h, "GET", "/static/style.css", testHost, nil).Result()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /static/style.css: status %d, want 200", res.StatusCode)
	}
	if got := res.Header.Get("Content-Type"); got != "text/css; charset=utf-8" {
		t.Fatalf("GET /static/style.css: Content-Type %q, want text/css; charset=utf-8", got)
	}
	sheet, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("reading the stylesheet: %v", err)
	}
	css := string(sheet)
	if !strings.Contains(css, "body {") {
		t.Fatal("GET /static/style.css: the stylesheet has no body rule")
	}
	// No external assets: the page may not reach for a font or an image.
	for _, forbidden := range []string{"url(", "@import", "http://", "https://"} {
		if strings.Contains(css, forbidden) {
			t.Errorf("GET /static/style.css: the stylesheet contains %q", forbidden)
		}
	}

	// The file server serves only what is embedded.
	if res := do(t, h, "GET", "/static/no-such-file.css", testHost, nil).Result(); res.StatusCode != http.StatusNotFound {
		t.Errorf("GET /static/no-such-file.css: status %d, want 404", res.StatusCode)
	}
}

// TestStaticErrorsAreNotCacheable checks the two answers of the file server
// that lose the header of the epic: net/http deletes Cache-Control from its
// own 404 and 416, and a browser that caches an error keeps it after the file
// is there.
func TestStaticErrorsAreNotCacheable(t *testing.T) {
	h := newDashboard(t).Handler()
	cases := []struct {
		name        string
		path        string
		rangeHeader string
		want        int
	}{
		{"not found", "/static/no-such-file.css", "", http.StatusNotFound},
		{"range not satisfiable", "/static/style.css", "bytes=999999-", http.StatusRequestedRangeNotSatisfiable},
	}
	for _, tc := range cases {
		extra := http.Header{}
		if tc.rangeHeader != "" {
			extra.Set("Range", tc.rangeHeader)
		}
		res := do(t, h, "GET", tc.path, testHost, extra).Result()
		if res.StatusCode != tc.want {
			t.Fatalf("%s: status %d, want %d", tc.name, res.StatusCode, tc.want)
		}
		if got := res.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s (status %d): Cache-Control is %q, want no-store", tc.name, res.StatusCode, got)
		}
	}
}

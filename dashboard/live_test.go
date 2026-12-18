package dashboard

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/internal/liveqr"
	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

const (
	testLiveCookieName = "tb_live"
	testLiveCSP        = "default-src 'none'; connect-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
)

// liveStatusJSON is the JSON the live viewer polls for. It is declared here
// and not taken from the package, so a rename fails the test.
type liveStatusJSON struct {
	State       string `json:"state"`
	QR          string `json:"qr"`
	ControlCode string `json:"control_code"`
}

// fakeLive is the viewer interface of the dashboard for tests that are about
// the page and routes rather than the real manager.
type fakeLive struct {
	mu          sync.Mutex
	tickets     map[string]liveqr.Viewer
	views       map[string]liveqr.View
	viewErr     error
	redeemCalls int
	redeemed    int
	viewCalls   int
}

func newFakeLive() *fakeLive {
	return &fakeLive{
		tickets: make(map[string]liveqr.Viewer),
		views:   make(map[string]liveqr.View),
	}
}

func (f *fakeLive) addTicket(ticket string, v liveqr.Viewer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tickets[ticket] = v
}

func (f *fakeLive) setView(id, secret string, v liveqr.View) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.views[id+"\x00"+secret] = v
}

func (f *fakeLive) dropView(id, secret string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.views, id+"\x00"+secret)
}

func (f *fakeLive) setViewErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.viewErr = err
}

func (f *fakeLive) counts() (redeem, view int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.redeemCalls, f.viewCalls
}

func (f *fakeLive) redeemedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.redeemed
}

func (f *fakeLive) Redeem(ticket string) (liveqr.Viewer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.redeemCalls++
	v, ok := f.tickets[ticket]
	if !ok {
		return liveqr.Viewer{}, errors.New("the ticket is invalid")
	}
	delete(f.tickets, ticket)
	f.redeemed++
	return v, nil
}

func (f *fakeLive) View(id, secret string) (liveqr.View, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.viewCalls++
	if f.viewErr != nil {
		return liveqr.View{}, f.viewErr
	}
	v, ok := f.views[id+"\x00"+secret]
	if !ok {
		return liveqr.View{}, errors.New("the viewer credentials are invalid")
	}
	return v, nil
}

// newLiveFakeDashboard builds a dashboard with an admin password, a fake clock
// and the fake viewer installed. It returns the store too, for leak checks.
func newLiveFakeDashboard(t *testing.T, viewer *fakeLive) (*Dashboard, *store.Store, *fakeportal.FakeClock) {
	t.Helper()
	s := openStore(t)
	if err := s.SetAdminHash(testAdminHash, testStart.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash returned an error: %v", err)
	}
	clock := fakeportal.NewFakeClock(testStart)
	d, err := New(Options{
		Broker:             taratest.NewFakeBroker(loginService()),
		Store:              s,
		Clock:              clock,
		Hosts:              []string{testHost},
		PasswordIterations: testPasswordIterations,
	})
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	d.live = viewer
	return d, s, clock
}

func liveDo(t *testing.T, h http.Handler, method, target, host string, cookies []*http.Cookie, origin string, tlsOn bool) *httptest.ResponseRecorder {
	t.Helper()
	if host == "" {
		host = testHost
	}
	req := httptest.NewRequest(method, target, nil)
	req.Host = host
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if tlsOn {
		req.TLS = &tls.ConnectionState{}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func liveCookieOf(rec *httptest.ResponseRecorder) (*http.Cookie, bool) {
	for _, c := range rec.Result().Cookies() {
		if c.Name == testLiveCookieName {
			return c, true
		}
	}
	return nil, false
}

func liveTicketFromIssuedURL(t *testing.T, issued string) string {
	t.Helper()
	u, err := url.Parse(issued)
	if err != nil {
		t.Fatal("the issued viewer URL did not parse")
	}
	const prefix = "/live/"
	if !strings.HasPrefix(u.Path, prefix) {
		t.Fatal("the issued viewer URL is not a live ticket path")
	}
	ticket := strings.TrimPrefix(u.Path, prefix)
	if ticket == "" || strings.Contains(ticket, "/") {
		t.Fatal("the issued viewer URL does not carry one ticket segment")
	}
	return ticket
}

func liveViewIDFromLocation(t *testing.T, loc string) string {
	t.Helper()
	const prefix = "/live/view/"
	if !strings.HasPrefix(loc, prefix) || !strings.HasSuffix(loc, "/") {
		t.Fatal("the redemption Location is not a clean live view path")
	}
	id := strings.TrimSuffix(strings.TrimPrefix(loc, prefix), "/")
	if id == "" || strings.Contains(id, "/") {
		t.Fatal("the redemption Location does not carry one view id segment")
	}
	return id
}

func TestLiveQRPageNeedsTicket(t *testing.T) {
	clock := fakeportal.NewFakeClock(testStart)
	svc := loginService()
	svc.Clock = clock
	broker := taratest.NewFakeBroker(svc)
	s := openStore(t)
	if err := s.SetAdminHash(testAdminHash, testStart.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash returned an error: %v", err)
	}
	mgr, err := liveqr.New(clock, broker, s, "http://"+testHost)
	if err != nil {
		t.Fatal("liveqr.New returned an error")
	}
	t.Cleanup(mgr.Close)
	d, err := New(Options{
		Broker:             broker,
		Store:              s,
		Clock:              clock,
		Hosts:              []string{testHost},
		Live:               mgr,
		PasswordIterations: testPasswordIterations,
	})
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	h := d.Handler()

	attemptID, err := broker.BeginLogin("health", tara.LoginOptions{Method: tara.LoginSmartIDQR})
	if err != nil || attemptID == "" {
		t.Fatal("the owner login did not start")
	}
	issued, err := mgr.IssueOwner("health", attemptID)
	if err != nil || issued == "" {
		t.Fatal("IssueOwner did not issue a ticket")
	}
	ticket := liveTicketFromIssuedURL(t, issued)

	// A wrong ticket is refused with the uniform 404 and sets no cookie.
	rec := liveDo(t, h, http.MethodGet, "/live/not-a-ticket", "", nil, "", false)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET a wrong ticket: status %d, want 404", rec.Code)
	}
	if _, ok := liveCookieOf(rec); ok {
		t.Error("GET a wrong ticket set a viewer cookie")
	}

	// A valid ticket is exchanged once for a scoped cookie and a clean
	// redirect; the secret is never in the Location.
	rec = liveDo(t, h, http.MethodGet, "/live/"+ticket, "", nil, "", false)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET a valid ticket: status %d, want 303", rec.Code)
	}
	loc := rec.Result().Header.Get("Location")
	_ = liveViewIDFromLocation(t, loc)
	if strings.Contains(loc, ticket) {
		t.Error("the redemption Location carries the ticket")
	}
	c, ok := liveCookieOf(rec)
	if !ok {
		t.Fatal("GET a valid ticket did not set the viewer cookie")
	}
	if strings.Contains(loc, c.Value) {
		t.Error("the redemption Location carries the viewer secret")
	}
	if c.Path != loc {
		t.Errorf("the viewer cookie Path is %q, want the clean view path %q", c.Path, loc)
	}
	if c.Domain != "" {
		t.Error("the viewer cookie is not host-only")
	}
	if !c.HttpOnly {
		t.Error("the viewer cookie is not HttpOnly")
	}
	if c.SameSite != http.SameSiteStrictMode {
		t.Errorf("the viewer cookie has SameSite %v, want Strict", c.SameSite)
	}
	if c.Secure {
		t.Error("the viewer cookie is Secure on plain HTTP")
	}
	if len(c.Value) != 43 {
		t.Errorf("the viewer cookie carries %d characters, want 43", len(c.Value))
	}
	cookie := []*http.Cookie{{Name: testLiveCookieName, Value: c.Value}}

	// The scoped cookie reaches the page and the status, and nothing reaches
	// them without it.
	if rec := liveDo(t, h, http.MethodGet, loc, "", cookie, "", false); rec.Code != http.StatusOK {
		t.Errorf("GET the live page with its cookie: status %d, want 200", rec.Code)
	}
	if rec := liveDo(t, h, http.MethodGet, loc+"status", "", cookie, "", false); rec.Code != http.StatusOK {
		t.Errorf("GET the live status with its cookie: status %d, want 200", rec.Code)
	}
	for _, target := range []string{loc, loc + "status"} {
		if rec := liveDo(t, h, http.MethodGet, target, "", nil, "", false); rec.Code != http.StatusNotFound {
			t.Errorf("GET the live path without a cookie: status %d, want 404", rec.Code)
		}
		wrong := []*http.Cookie{{Name: testLiveCookieName, Value: "wrong-viewer-secret-marker"}}
		if rec := liveDo(t, h, http.MethodGet, target, "", wrong, "", false); rec.Code != http.StatusNotFound {
			t.Errorf("GET the live path with a wrong cookie: status %d, want 404", rec.Code)
		}
	}

	// Replaying the ticket fails once it was consumed.
	rec = liveDo(t, h, http.MethodGet, "/live/"+ticket, "", nil, "", false)
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET a replayed ticket: status %d, want 404", rec.Code)
	}
	if _, ok := liveCookieOf(rec); ok {
		t.Error("GET a replayed ticket set a viewer cookie")
	}

	// An expired ticket fails as well.
	issued2, err := mgr.IssueOwner("health", attemptID)
	if err != nil || issued2 == "" {
		t.Fatal("IssueOwner did not issue a second ticket")
	}
	ticket2 := liveTicketFromIssuedURL(t, issued2)
	clock.Advance(tara.LoginTimeout + time.Second)
	rec = liveDo(t, h, http.MethodGet, "/live/"+ticket2, "", nil, "", false)
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET an expired ticket: status %d, want 404", rec.Code)
	}
	if _, ok := liveCookieOf(rec); ok {
		t.Error("GET an expired ticket set a viewer cookie")
	}

	// Over TLS the scoped cookie carries Secure.
	attemptID2, err := broker.BeginLogin("health", tara.LoginOptions{Method: tara.LoginSmartIDQR})
	if err != nil || attemptID2 == "" {
		t.Fatal("the second owner login did not start")
	}
	issued3, err := mgr.IssueOwner("health", attemptID2)
	if err != nil || issued3 == "" {
		t.Fatal("IssueOwner did not issue a third ticket")
	}
	ticket3 := liveTicketFromIssuedURL(t, issued3)
	rec = liveDo(t, h, http.MethodGet, "/live/"+ticket3, "", nil, "", true)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET a ticket over TLS: status %d, want 303", rec.Code)
	}
	c3, ok := liveCookieOf(rec)
	if !ok {
		t.Fatal("GET a ticket over TLS did not set the viewer cookie")
	}
	if !c3.Secure {
		t.Error("the viewer cookie is not Secure over TLS")
	}
}

func TestLiveHasNoAdminData(t *testing.T) {
	fake := newFakeLive()
	d, s, _ := newLiveFakeDashboard(t, fake)
	const (
		viewID      = "view0001"
		viewSecret  = "viewer-secret-marker-0001"
		deviceLink  = "https://portal.invalid/device?token=live-device-link-marker"
		viewNonce   = "live-nonce-marker"
		errMarker   = "error-detail-marker"
		pageState   = "pending"
		pageSurface = "qr-link"
	)
	current, err := s.OwnerContact()
	if err != nil {
		t.Fatal("the store did not return the owner contact")
	}
	if err := s.SaveOwnerContact(store.OwnerContact{
		IDCode:   testIDCode,
		Phone:    testPhone,
		Revision: current.Revision,
	}, testStart.Unix()); err != nil {
		t.Fatal("the store refused the saved owner contact")
	}
	fake.setView(viewID, viewSecret, liveqr.View{
		State:      pageState,
		Surface:    pageSurface,
		DeviceLink: deviceLink,
		Nonce:      viewNonce,
	})
	h := d.Handler()
	cookie := []*http.Cookie{{Name: testLiveCookieName, Value: viewSecret}}
	statusURL := "/live/view/" + viewID + "/status"

	rec := liveDo(t, h, http.MethodGet, "/live/view/"+viewID+"/", "", cookie, "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET the live page: status %d, want 200", rec.Code)
	}
	res := rec.Result()
	for _, want := range []header{
		{"Cache-Control", "no-store"},
		{"Referrer-Policy", "no-referrer"},
		{"X-Frame-Options", "DENY"},
		{"X-Content-Type-Options", "nosniff"},
		{"Content-Security-Policy", testLiveCSP},
	} {
		if got := res.Header.Get(want.name); got != want.want {
			t.Errorf("the live page header %s is %q, want %q", want.name, got, want.want)
		}
	}
	page := body(t, rec)
	for _, want := range []string{
		`<script src="/static/live.js" defer></script>`,
		`data-status-url="` + statusURL + `"`,
		"data:image/png;base64,",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the live page does not contain %q", want)
		}
	}
	for _, forbidden := range []struct {
		name  string
		value string
	}{
		{"layout brand", "tara-brokerd"},
		{"layout header", `<header class="bar">`},
		{"logout", "Log out"},
		{"tokens link", `href="/tokens"`},
		{"audit link", `href="/audit"`},
		{"login-details link", "/login-details"},
		{"form", "<form"},
		{"input", "<input"},
		{"device link", "live-device-link-marker"},
		{"view nonce", viewNonce},
		{"personal code", testIDCode},
		{"phone", testPhone},
		{"error detail", "error-detail-marker"},
	} {
		if strings.Contains(page, forbidden.value) {
			t.Errorf("the live page contains forbidden admin or secret data: %s", forbidden.name)
		}
	}

	rec = liveDo(t, h, http.MethodGet, statusURL, "", cookie, "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET the live status: status %d, want 200", rec.Code)
	}
	if got := rec.Result().Header.Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("GET the live status: Content-Type %q, want application/json; charset=utf-8", got)
	}
	raw := body(t, rec)
	var st liveStatusJSON
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatalf("GET the live status: the body is not one JSON object: %v", err)
	}
	if st.State != pageState {
		t.Errorf("the live status state is %q, want %q", st.State, pageState)
	}
	if !strings.HasPrefix(st.QR, "data:image/png;base64,") {
		t.Error("the live status does not carry the rendered QR data URI")
	}
	if st.ControlCode != "" {
		t.Error("the live status invents a comparison code for a QR view")
	}
	for _, forbidden := range []struct {
		name  string
		value string
	}{
		{"device link", "live-device-link-marker"},
		{"view nonce", viewNonce},
		{"personal code", testIDCode},
		{"phone", testPhone},
		{"nonce field", `"nonce"`},
		{"surface field", `"surface"`},
		{"attempt id", "attempt_id"},
		{"nonce marker", "live-nonce-marker"},
	} {
		if strings.Contains(raw, forbidden.value) {
			t.Errorf("the live status carries forbidden internal or secret data: %s", forbidden.name)
		}
	}

	// An internal viewer failure is the uniform 404 and never quotes its text.
	fake.setViewErr(errors.New(errMarker))
	rec = liveDo(t, h, http.MethodGet, "/live/view/"+viewID+"/", "", cookie, "", false)
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET the live page on an invalid view: status %d, want 404", rec.Code)
	}
	invalidPage := body(t, rec)
	if got := strings.TrimSpace(invalidPage); got != notFoundText {
		t.Error("the invalid live page body is not the uniform not-found text")
	}
	if strings.Contains(invalidPage, errMarker) {
		t.Error("the invalid live page quotes an internal error")
	}
	rec = liveDo(t, h, http.MethodGet, statusURL, "", cookie, "", false)
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET the live status on an invalid view: status %d, want 404", rec.Code)
	}
	if strings.Contains(body(t, rec), errMarker) {
		t.Error("the invalid live status quotes an internal error")
	}
	if _, ok := liveCookieOf(rec); ok {
		t.Error("an invalid live status set a viewer cookie")
	}
}

func TestLiveRouteMatrix(t *testing.T) {
	fx := newServicesFixture(t, loginService())
	fake := newFakeLive()
	fx.d.live = fake
	const (
		ticket     = "ticket-marker-0001"
		viewID     = "view0002"
		viewSecret = "viewer-secret-marker-0002"
	)
	fake.addTicket(ticket, liveqr.Viewer{ID: viewID, Secret: viewSecret, Until: testStart.Add(tara.LoginTimeout)})
	fake.setView(viewID, viewSecret, liveqr.View{State: "pending", Surface: "qr-link"})
	h := fx.d.Handler()
	liveCookie := []*http.Cookie{{Name: testLiveCookieName, Value: viewSecret}}
	ownOrigin := "http://" + testHost
	pagePath := "/live/view/" + viewID + "/"
	statusPath := pagePath + "status"
	ticketPath := "/live/" + ticket

	// HEAD is not GET: it is refused everywhere and never redeems or reads.
	for _, tc := range []struct {
		name   string
		target string
		cookie []*http.Cookie
	}{
		{"ticket", ticketPath, nil},
		{"page", pagePath, liveCookie},
		{"status", statusPath, liveCookie},
	} {
		rec := liveDo(t, h, http.MethodHead, tc.target, "", tc.cookie, "", false)
		if rec.Code != http.StatusNotFound {
			t.Errorf("HEAD %s: status %d, want 404", tc.name, rec.Code)
		}
	}
	if redeem, view := fake.counts(); redeem != 0 || view != 0 {
		t.Errorf("HEAD live requests called the viewer (%d redeems, %d views), want none", redeem, view)
	}

	// Encoded aliases, queries and nested routes are all refused uniformly.
	for _, tc := range []struct {
		name   string
		target string
		cookie []*http.Cookie
	}{
		{"encoded view segment", "/live/%76iew/" + viewID + "/", liveCookie},
		{"encoded status", pagePath + "%73tatus", liveCookie},
		{"encoded ticket", "/live/%74icket-marker-0001", nil},
		{"encoded dot", "/live/view/%2e%2e/", liveCookie},
		{"query on ticket", ticketPath + "?x=1", nil},
		{"query on page", pagePath + "?x=1", liveCookie},
		{"query on status", statusPath + "?x=1", liveCookie},
		{"empty query on page", pagePath + "?", liveCookie},
		{"nested under ticket", ticketPath + "/extra", nil},
		{"page without slash", "/live/view/" + viewID, liveCookie},
		{"nested under page", pagePath + "extra", liveCookie},
		{"status trailing slash", statusPath + "/", liveCookie},
		{"nested under status", statusPath + "/extra", liveCookie},
		{"dot path", pagePath + "../" + viewID + "/", liveCookie},
		{"double slash", "/live/view//", liveCookie},
		{"live slash only", "/live/", nil},
		{"live bare", "/live", nil},
		{"wrong cookie", pagePath, []*http.Cookie{{Name: testLiveCookieName, Value: "wrong-cookie-marker"}}},
		{"no cookie on page", pagePath, nil},
		{"no cookie on status", statusPath, nil},
	} {
		rec := liveDo(t, h, http.MethodGet, tc.target, "", tc.cookie, "", false)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404", tc.name, rec.Code)
			continue
		}
		if got := strings.TrimSpace(body(t, rec)); got != notFoundText {
			t.Errorf("GET %s: the body is not the uniform not-found text", tc.name)
		}
		res := rec.Result()
		if got := res.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("GET %s: Cache-Control %q, want no-store", tc.name, got)
		}
		if got := res.Header.Get("Referrer-Policy"); got != "no-referrer" {
			t.Errorf("GET %s: Referrer-Policy %q, want no-referrer", tc.name, got)
		}
	}

	// POST never reaches a live handler with the live origin; the outer
	// origin guard still refuses the wrong or missing Origin.
	for _, tc := range []struct {
		name   string
		target string
		origin string
		want   int
	}{
		{"post status", statusPath, ownOrigin, http.StatusNotFound},
		{"post ticket", ticketPath, ownOrigin, http.StatusNotFound},
		{"post status foreign origin", statusPath, "http://evil.example", http.StatusForbidden},
		{"post ticket no origin", ticketPath, "", http.StatusForbidden},
	} {
		rec := liveDo(t, h, http.MethodPost, tc.target, "", liveCookie, tc.origin, false)
		if rec.Code != tc.want {
			t.Errorf("POST %s: status %d, want %d", tc.name, rec.Code, tc.want)
		}
	}
	if redeem, _ := fake.counts(); redeem != 0 {
		t.Errorf("invalid live requests consumed %d ticket(s), want none", redeem)
	}

	// The outer Host guard still applies to live paths.
	if rec := liveDo(t, h, http.MethodGet, pagePath, "evil.example", liveCookie, "", false); rec.Code != http.StatusForbidden {
		t.Errorf("GET the live page with a foreign Host: status %d, want 403", rec.Code)
	}

	// The way is not exempt from admin authentication: a live cookie does not
	// open an admin page, and admin CSRF is untouched.
	if rec := liveDo(t, h, http.MethodGet, "/", "", liveCookie, "", false); rec.Code != http.StatusSeeOther {
		t.Errorf("GET / with only a live cookie: status %d, want 303", rec.Code)
	}
	if rec := fx.send(t, http.MethodPost, "/logout", url.Values{}); rec.Code != http.StatusForbidden {
		t.Errorf("POST /logout without a CSRF token: status %d, want 403", rec.Code)
	}

	// Without an admin password the setup guard still runs before the live
	// routes and no ticket is consumed.
	noPassword := openStore(t)
	fake2 := newFakeLive()
	fake2.addTicket(ticket, liveqr.Viewer{ID: viewID, Secret: viewSecret, Until: testStart.Add(tara.LoginTimeout)})
	d2, err := New(Options{
		Broker:             taratest.NewFakeBroker(loginService()),
		Store:              noPassword,
		Clock:              fakeportal.NewFakeClock(testStart),
		Hosts:              []string{testHost},
		PasswordIterations: testPasswordIterations,
	})
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	d2.live = fake2
	rec := liveDo(t, d2.Handler(), http.MethodGet, ticketPath, "", nil, "", false)
	if rec.Code != http.StatusSeeOther {
		t.Errorf("GET a live ticket before setup: status %d, want 303", rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/setup" {
		t.Errorf("GET a live ticket before setup: Location %q, want /setup", loc)
	}
	if redeem, _ := fake2.counts(); redeem != 0 {
		t.Error("GET a live ticket before setup consumed a ticket")
	}

	// Finally the valid ticket still works without any admin cookie and lands
	// on the standalone page.
	rec = liveDo(t, h, http.MethodGet, ticketPath, "", nil, "", false)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET the valid ticket: status %d, want 303", rec.Code)
	}
	c, ok := liveCookieOf(rec)
	if !ok {
		t.Fatal("GET the valid ticket did not set the viewer cookie")
	}
	loc := rec.Result().Header.Get("Location")
	if rec := liveDo(t, h, http.MethodGet, loc, "", []*http.Cookie{{Name: testLiveCookieName, Value: c.Value}}, "", false); rec.Code != http.StatusOK {
		t.Errorf("GET the redeemed live page: status %d, want 200", rec.Code)
	}
}

func TestLiveCrossSiteTicketLanding(t *testing.T) {
	fake := newFakeLive()
	d, _, _ := newLiveFakeDashboard(t, fake)
	const (
		ticket     = "ticket-marker-cross-site"
		viewID     = "view0004"
		viewSecret = "viewer-secret-marker-0004"
	)
	fake.addTicket(ticket, liveqr.Viewer{ID: viewID, Secret: viewSecret, Until: testStart.Add(tara.LoginTimeout)})
	fake.setView(viewID, viewSecret, liveqr.View{State: "pending", Surface: "compare", ControlCode: "0042"})
	h := d.Handler()
	ticketPath := "/live/" + ticket
	get := func(site string, cookies []*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, ticketPath, nil)
		req.Host = testHost
		if site != "" {
			req.Header.Set("Sec-Fetch-Site", site)
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// A cross-site navigation lands on a same-origin page first and does not
	// redeem the single-use ticket yet.
	for i := 0; i < 2; i++ {
		rec := get("cross-site", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET a cross-site ticket: status %d, want 200 landing", rec.Code)
		}
		if _, ok := liveCookieOf(rec); ok {
			t.Error("the cross-site landing set a viewer cookie")
		}
		if got := rec.Result().Header.Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
			t.Errorf("the cross-site landing Content-Type is %q, want text/html", got)
		}
		page := body(t, rec)
		if !strings.Contains(page, `href="`+ticketPath+`"`) {
			t.Error("the cross-site landing carries no same-origin link to the ticket")
		}
		if _, view := fake.counts(); view != 0 {
			t.Error("the cross-site landing read the viewer before redemption")
		}
	}
	if n := fake.redeemedCount(); n != 0 {
		t.Errorf("cross-site landings redeemed %d ticket(s), want none", n)
	}

	// The same-origin continuation redeems once, sets the Strict scoped cookie
	// and answers with the clean 303 redirect.
	rec := get("same-origin", nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET the ticket same-origin: status %d, want 303", rec.Code)
	}
	loc := rec.Result().Header.Get("Location")
	_ = liveViewIDFromLocation(t, loc)
	c, ok := liveCookieOf(rec)
	if !ok {
		t.Fatal("the same-origin redemption did not set the viewer cookie")
	}
	if c.Path != loc {
		t.Errorf("the cross-site flow cookie Path is %q, want the clean view path %q", c.Path, loc)
	}
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Domain != "" {
		t.Error("the cross-site flow cookie is not host-only HttpOnly SameSite=Strict")
	}
	if n := fake.redeemedCount(); n != 1 {
		t.Errorf("the same-origin redemption consumed %d ticket(s), want exactly 1", n)
	}

	// The clean URL works with that cookie, and replaying the ticket fails.
	if rec := liveDo(t, h, http.MethodGet, loc, "", []*http.Cookie{{Name: testLiveCookieName, Value: c.Value}}, "", false); rec.Code != http.StatusOK {
		t.Errorf("GET the clean live page after cross-site landing: status %d, want 200", rec.Code)
	}
	if rec := get("same-origin", nil); rec.Code != http.StatusNotFound {
		t.Errorf("GET the replayed ticket after cross-site landing: status %d, want 404", rec.Code)
	}
	if n := fake.redeemedCount(); n != 1 {
		t.Errorf("replaying the cross-site ticket consumed %d ticket(s) in total, want 1", n)
	}
}

func TestLiveCompare(t *testing.T) {
	fake := newFakeLive()
	d, _, _ := newLiveFakeDashboard(t, fake)
	const (
		viewID     = "view0003"
		viewSecret = "viewer-secret-marker-0003"
		code       = "0420"
	)
	fake.setView(viewID, viewSecret, liveqr.View{
		State:       "pending",
		Surface:     "compare",
		ControlCode: code,
	})
	h := d.Handler()
	cookie := []*http.Cookie{{Name: testLiveCookieName, Value: viewSecret}}
	pagePath := "/live/view/" + viewID + "/"
	statusPath := pagePath + "status"

	pageRec := liveDo(t, h, http.MethodGet, pagePath, "", cookie, "", false)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET the compare live page: status %d, want 200", pageRec.Code)
	}
	page := body(t, pageRec)
	if !strings.Contains(page, `<span class="code">`+code+`</span>`) {
		t.Error("the live page does not keep the comparison code's leading zero")
	}
	if !strings.Contains(page, `data-status-url="`+statusPath+`"`) {
		t.Error("the live page does not name its scoped status URL")
	}

	rec := liveDo(t, h, http.MethodGet, statusPath, "", cookie, "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET the compare live status: status %d, want 200", rec.Code)
	}
	raw := body(t, rec)
	var st liveStatusJSON
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatalf("GET the compare live status: the body is not one JSON object: %v", err)
	}
	if st.State != "pending" {
		t.Errorf("the compare status state is %q, want pending", st.State)
	}
	if st.ControlCode != code {
		t.Error("the compare status changed the comparison code")
	}
	if !strings.Contains(raw, `"control_code":"`+code+`"`) {
		t.Error("the compare status JSON does not keep the leading zero")
	}

	// Once the frame is gone the new page and status carry no code at all.
	fake.setView(viewID, viewSecret, liveqr.View{State: "verifying", Surface: "compare"})
	pageRec = liveDo(t, h, http.MethodGet, pagePath, "", cookie, "", false)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET the cleared compare live page: status %d, want 200", pageRec.Code)
	}
	if strings.Contains(body(t, pageRec), code) {
		t.Error("the cleared live page still shows the old comparison code")
	}
	rec = liveDo(t, h, http.MethodGet, statusPath, "", cookie, "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET the cleared compare live status: status %d, want 200", rec.Code)
	}
	raw = body(t, rec)
	if strings.Contains(raw, code) {
		t.Error("the cleared live status still carries the old comparison code")
	}
	st = liveStatusJSON{}
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatalf("GET the cleared compare live status: the body is not one JSON object: %v", err)
	}
	if st.ControlCode != "" {
		t.Error("the cleared compare status invents a comparison code")
	}
	if st.State != "verifying" {
		t.Errorf("the cleared compare status state is %q, want verifying", st.State)
	}

	// An ended attempt is a 404 and carries no prompt either.
	fake.dropView(viewID, viewSecret)
	for _, target := range []string{pagePath, statusPath} {
		rec = liveDo(t, h, http.MethodGet, target, "", cookie, "", false)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET the ended live path: status %d, want 404", rec.Code)
		}
		if strings.Contains(body(t, rec), code) {
			t.Error("the ended live response carries the old comparison code")
		}
	}

	// The page's local script polls the scoped status, erases the prompt when
	// the answer has none, stops on failure or 404, and never navigates,
	// stores or reads cookies.
	rec = liveDo(t, h, http.MethodGet, "/static/live.js", "", nil, "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /static/live.js: status %d, want 200", rec.Code)
	}
	if got := rec.Result().Header.Get("Content-Type"); !strings.Contains(got, "javascript") {
		t.Errorf("GET /static/live.js: Content-Type %q, want a javascript type", got)
	}
	script := body(t, rec)
	for _, want := range []string{
		"data-status-url",
		"1000",
		"control_code",
		"qr",
		"removeAttribute(\"src\")",
		"textContent = \"\"",
		"404",
		"\"failed\"",
		"\"done\"",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("the live script does not contain %q", want)
		}
	}
	for _, forbidden := range []string{
		"window.location",
		"localStorage",
		"sessionStorage",
		"document.cookie",
		"http://",
		"https://",
	} {
		if strings.Contains(script, forbidden) {
			t.Errorf("the live script contains forbidden %q", forbidden)
		}
	}
}

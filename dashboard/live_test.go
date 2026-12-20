package dashboard

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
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
	launch      authn.BrowserLaunch
	base        string
	frameOrigin string
	framePath   string
	claimErr    error
	submitErr   error
	lastResult  authn.BrowserResult
	redeemCalls int
	redeemed    int
	viewCalls   int
	claimCalls  int
	submitCalls int
}

func newFakeLive() *fakeLive {
	return &fakeLive{
		tickets:     make(map[string]liveqr.Viewer),
		views:       make(map[string]liveqr.View),
		base:        "http://" + testHost,
		frameOrigin: "https://id.dokobit.com",
	}
}

func (f *fakeLive) Base() string {
	return f.base
}

func (f *fakeLive) FrameOrigin() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.frameOrigin
}

func (f *fakeLive) FramePath() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.framePath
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

func (f *fakeLive) controllerCounts() (claim, submit int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.claimCalls, f.submitCalls
}

func (f *fakeLive) setLaunch(l authn.BrowserLaunch) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.launch = l
}

func (f *fakeLive) Claim(id, secret, nonce string) (authn.BrowserLaunch, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimCalls++
	if f.claimErr != nil {
		return authn.BrowserLaunch{}, f.claimErr
	}
	v, ok := f.views[id+"\x00"+secret]
	if !ok || nonce == "" || nonce != v.Nonce {
		return authn.BrowserLaunch{}, errors.New("the live viewer controller is invalid")
	}
	return f.launch, nil
}

func (f *fakeLive) Submit(id, secret, nonce string, result authn.BrowserResult) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.submitCalls++
	if f.submitErr != nil {
		return f.submitErr
	}
	v, ok := f.views[id+"\x00"+secret]
	if !ok || nonce == "" || nonce != v.Nonce {
		return errors.New("the live viewer controller is invalid")
	}
	f.lastResult = result
	return nil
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

// livePostJSON sends one strictly typed POST to a live route with the exact
// given Origin header values: empty means absent, two values mean repeated.
func livePostJSON(t *testing.T, h http.Handler, target string, cookies []*http.Cookie, origins []string, bodyText string) *httptest.ResponseRecorder {
	t.Helper()
	return livePostJSONHost(t, h, testHost, target, cookies, origins, []byte(bodyText))
}

func livePostJSONHost(t *testing.T, h http.Handler, host, target string, cookies []*http.Cookie, origins []string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	req.Host = host
	req.Header.Set("Content-Type", "application/json")
	for _, origin := range origins {
		req.Header.Add("Origin", origin)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestForeignOrigin proves that both new live POST routes refuse a missing,
// repeated or wrong Origin before any live viewer or controller work runs,
// and that the exact configured Origin reaches the route.
func TestForeignOrigin(t *testing.T) {
	fake := newFakeLive()
	fake.framePath = "/auth/synthetic"
	d, _, _ := newLiveFakeDashboard(t, fake)
	const (
		viewID     = "viewOrigin1"
		viewSecret = "viewer-secret-origin-marker"
		viewNonce  = "viewer-nonce-origin-marker"
	)
	fake.setView(viewID, viewSecret, liveqr.View{
		State: "pending", Surface: "compare", Nonce: viewNonce,
	})
	fake.setLaunch(authn.BrowserLaunch{
		Origin: "https://id.dokobit.com", Path: "/auth/synthetic",
		SessionToken: "synthetic-session-token", State: "synthetic-state",
		Challenge: "synthetic-challenge", Method: authn.MethodSmartIDCode,
		Until: testStart.Add(time.Minute),
	})
	h := d.Handler()
	viewerCookie := []*http.Cookie{{Name: testLiveCookieName, Value: viewSecret}}
	claimPath := "/live/view/" + viewID + "/claim"
	resultPath := "/live/view/" + viewID + "/result"
	claimBody := `{"nonce":"` + viewNonce + `"}`
	resultBody := `{"nonce":"` + viewNonce + `","challenge":"synthetic-challenge","return_token":"synthetic-return-token","state":"synthetic-state"}`
	ownOrigin := "http://" + testHost

	for _, tc := range []struct {
		name    string
		origins []string
	}{
		{"absent", nil},
		{"repeated", []string{ownOrigin, ownOrigin}},
		{"wrong host", []string{"https://evil.example"}},
		{"wrong scheme", []string{"http://evil.example"}},
		{"wrong path", []string{ownOrigin + "/"}},
	} {
		for _, route := range []struct {
			name, path, body string
		}{
			{"claim", claimPath, claimBody},
			{"result", resultPath, resultBody},
		} {
			rec := livePostJSON(t, h, route.path, viewerCookie, tc.origins, route.body)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s: status %d, want 403", tc.name, route.name, rec.Code)
			}
		}
	}
	if claim, submit := fake.controllerCounts(); claim != 0 || submit != 0 {
		t.Fatalf("foreign-origin requests reached the live controller: claim %d, submit %d, want none", claim, submit)
	}

	// The exact configured Origin reaches both routes.
	rec := livePostJSON(t, h, claimPath, viewerCookie, []string{ownOrigin}, claimBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST claim with the configured Origin: status %d, want 200", rec.Code)
	}
	var launch struct {
		Origin       string `json:"origin"`
		Path         string `json:"path"`
		SessionToken string `json:"session_token"`
		State        string `json:"state"`
		Challenge    string `json:"challenge"`
		Method       string `json:"method"`
		Until        int64  `json:"until"`
	}
	if err := json.Unmarshal([]byte(body(t, rec)), &launch); err != nil {
		t.Fatalf("POST claim answer is not one JSON object: %v", err)
	}
	if launch.Origin != "https://id.dokobit.com" || launch.Path != "/auth/synthetic" ||
		launch.SessionToken != "synthetic-session-token" || launch.State != "synthetic-state" ||
		launch.Challenge != "synthetic-challenge" || launch.Method != string(authn.MethodSmartIDCode) ||
		launch.Until != testStart.Add(time.Minute).Unix() {
		t.Fatal("POST claim did not return the exact bounded browser launch")
	}
	rec = livePostJSON(t, h, resultPath, viewerCookie, []string{ownOrigin}, resultBody)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST result with the configured Origin: status %d, want 204", rec.Code)
	}
	if claim, submit := fake.controllerCounts(); claim != 1 || submit != 1 {
		t.Fatalf("the configured-Origin requests reached the live controller %d claim/%d submit times, want 1 each", claim, submit)
	}
	fake.mu.Lock()
	got := fake.lastResult
	fake.mu.Unlock()
	want := authn.BrowserResult{
		Challenge:   "synthetic-challenge",
		ReturnToken: "synthetic-return-token",
		State:       "synthetic-state",
	}
	if got != want {
		t.Fatal("POST result did not pass the exact browser result to the controller")
	}
}

// TestLiveManualChooserNeedsAdmin proves that an owner manual browser chooser
// requires an admin session on both claim and result while an agent push
// comparison surface does not.
func TestLiveManualChooserNeedsAdmin(t *testing.T) {
	fake := newFakeLive()
	fake.framePath = "/auth/chooser"
	d, _, _ := newLiveFakeDashboard(t, fake)
	const (
		viewID     = "viewAdmin1"
		viewSecret = "viewer-secret-admin-marker"
		viewNonce  = "viewer-nonce-admin-marker"
	)
	fake.setView(viewID, viewSecret, liveqr.View{
		State: "pending", Surface: string(authn.SurfaceWidget), Nonce: viewNonce,
	})
	fake.setLaunch(authn.BrowserLaunch{
		Origin: "https://id.dokobit.com", Path: "/auth/chooser",
		SessionToken: "synthetic-session-token", State: "synthetic-state",
		Challenge: "synthetic-challenge", Method: authn.MethodSmartIDCode,
		Until: testStart.Add(time.Minute),
	})
	h := d.Handler()
	ownOrigin := "http://" + testHost
	viewerCookie := &http.Cookie{Name: testLiveCookieName, Value: viewSecret}
	claimPath := "/live/view/" + viewID + "/claim"
	resultPath := "/live/view/" + viewID + "/result"
	claimBody := `{"nonce":"` + viewNonce + `"}`
	resultBody := `{"nonce":"` + viewNonce + `","challenge":"synthetic-challenge","return_token":"synthetic-return-token","state":"synthetic-state"}`

	// No admin session: both routes are refused and nothing reaches the live
	// controller.
	rec := livePostJSON(t, h, claimPath, []*http.Cookie{viewerCookie}, []string{ownOrigin}, claimBody)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("POST claim without admin authorization: status %d, want 404", rec.Code)
	}
	rec = livePostJSON(t, h, resultPath, []*http.Cookie{viewerCookie}, []string{ownOrigin}, resultBody)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("POST result without admin authorization: status %d, want 404", rec.Code)
	}
	if claim, submit := fake.controllerCounts(); claim != 0 || submit != 0 {
		t.Fatalf("unadministered manual chooser requests reached the controller: claim %d, submit %d", claim, submit)
	}

	sess, _, err := d.auth.open()
	if err != nil || sess.id == "" {
		t.Fatal("the test could not open an admin session")
	}
	adminCookie := &http.Cookie{Name: adminCookieName, Value: sess.id}
	both := []*http.Cookie{viewerCookie, adminCookie}
	rec = livePostJSON(t, h, claimPath, both, []string{ownOrigin}, claimBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST claim with admin authorization: status %d, want 200", rec.Code)
	}
	rec = livePostJSON(t, h, resultPath, both, []string{ownOrigin}, resultBody)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST result with admin authorization: status %d, want 204", rec.Code)
	}
	if claim, submit := fake.controllerCounts(); claim != 1 || submit != 1 {
		t.Fatalf("the administered manual chooser requests reached the controller %d/%d times, want 1 each", claim, submit)
	}

	// A non-manual agent comparison surface does not require an admin session.
	fake2 := newFakeLive()
	fake2.framePath = "/auth/push"
	d2, _, _ := newLiveFakeDashboard(t, fake2)
	fake2.setView(viewID, viewSecret, liveqr.View{
		State: "pending", Surface: string(authn.SurfaceCompare), Nonce: viewNonce,
	})
	fake2.setLaunch(authn.BrowserLaunch{
		Origin: "https://id.dokobit.com", Path: "/auth/push",
		SessionToken: "synthetic-session-token", State: "synthetic-state",
		Challenge: "synthetic-challenge", Method: authn.MethodSmartIDCode,
		Until: testStart.Add(time.Minute),
	})
	rec = livePostJSON(t, d2.Handler(), claimPath, []*http.Cookie{viewerCookie}, []string{ownOrigin}, claimBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST claim for a comparison surface without an admin session: status %d, want 200", rec.Code)
	}
}

// TestLivePostBaseOrigin proves that both POST controller routes accept only
// the configured live base origin, not another allowed dashboard Host with
// its own matching Origin.
func TestLivePostBaseOrigin(t *testing.T) {
	const secondaryHost = "secondary.local:8788"
	fake := newFakeLive()
	fake.base = "http://" + testHost
	fake.framePath = "/auth/synthetic"
	s := openStore(t)
	if err := s.SetAdminHash(testAdminHash, testStart.Unix(), nil); err != nil {
		t.Fatal("SetAdminHash failed")
	}
	clock := fakeportal.NewFakeClock(testStart)
	d, err := New(Options{
		Broker:             taratest.NewFakeBroker(loginService()),
		Store:              s,
		Clock:              clock,
		Hosts:              []string{testHost, secondaryHost},
		PasswordIterations: testPasswordIterations,
	})
	if err != nil {
		t.Fatal("New returned an error")
	}
	d.live = fake
	const (
		viewID     = "viewBase1"
		viewSecret = "viewer-secret-base-marker"
		viewNonce  = "viewer-nonce-base-marker"
	)
	fake.setView(viewID, viewSecret, liveqr.View{
		State: "pending", Surface: "compare", Nonce: viewNonce,
	})
	fake.setLaunch(authn.BrowserLaunch{
		Origin: "https://id.dokobit.com", Path: "/auth/synthetic",
		SessionToken: "synthetic-session-token", State: "synthetic-state",
		Challenge: "synthetic-challenge", Method: authn.MethodSmartIDCode,
		Until: testStart.Add(time.Minute),
	})
	h := d.Handler()
	cookie := []*http.Cookie{{Name: testLiveCookieName, Value: viewSecret}}
	claimBody := []byte(`{"nonce":"` + viewNonce + `"}`)
	resultBody := []byte(`{"nonce":"` + viewNonce + `","challenge":"synthetic-challenge","return_token":"synthetic-return-token","state":"synthetic-state"}`)
	secondaryOrigin := "http://" + secondaryHost
	rec := livePostJSONHost(t, h, secondaryHost, "/live/view/"+viewID+"/claim", cookie, []string{secondaryOrigin}, claimBody)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST claim on a secondary allowed Host: status %d, want 403", rec.Code)
	}
	rec = livePostJSONHost(t, h, secondaryHost, "/live/view/"+viewID+"/result", cookie, []string{secondaryOrigin}, resultBody)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST result on a secondary allowed Host: status %d, want 403", rec.Code)
	}
	if claim, submit := fake.controllerCounts(); claim != 0 || submit != 0 {
		t.Fatalf("secondary-host requests reached the controller: claim %d, submit %d", claim, submit)
	}
	ownOrigin := "http://" + testHost
	rec = livePostJSON(t, h, "/live/view/"+viewID+"/claim", cookie, []string{ownOrigin}, string(claimBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST claim on the configured live base origin: status %d, want 200", rec.Code)
	}
}

// TestLiveStrictJSONBody proves that invalid UTF-8 and non-JSON whitespace are
// refused before decoding both controller requests.
func TestLiveStrictJSONBody(t *testing.T) {
	fake := newFakeLive()
	fake.framePath = "/auth/synthetic"
	d, _, _ := newLiveFakeDashboard(t, fake)
	const (
		viewID     = "viewJSON1"
		viewSecret = "viewer-secret-json-marker"
		viewNonce  = "viewer-nonce-json-marker"
	)
	fake.setView(viewID, viewSecret, liveqr.View{
		State: "pending", Surface: "compare", Nonce: viewNonce,
	})
	fake.setLaunch(authn.BrowserLaunch{
		Origin: "https://id.dokobit.com", Path: "/auth/synthetic",
		SessionToken: "synthetic-session-token", State: "synthetic-state",
		Challenge: "synthetic-challenge", Method: authn.MethodSmartIDCode,
		Until: testStart.Add(time.Minute),
	})
	h := d.Handler()
	cookie := []*http.Cookie{{Name: testLiveCookieName, Value: viewSecret}}
	ownOrigin := "http://" + testHost
	resultPath := "/live/view/" + viewID + "/result"
	valid := []byte(`{"nonce":"` + viewNonce + `","challenge":"synthetic-challenge","return_token":"synthetic-return-token","state":"synthetic-state"}`)
	invalidUTF8 := append([]byte(nil), valid...)
	idx := bytes.Index(invalidUTF8, []byte("synthetic-return-token"))
	if idx < 0 {
		t.Fatal("the synthetic result body lost its token marker")
	}
	invalidUTF8[idx] = 0xff
	nonJSONSpace := append([]byte{0x0b}, valid...)
	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"invalid utf-8", invalidUTF8},
		{"non-json whitespace", nonJSONSpace},
	} {
		rec := livePostJSONHost(t, h, testHost, resultPath, cookie, []string{ownOrigin}, tc.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", tc.name, rec.Code)
		}
	}
	if _, submit := fake.controllerCounts(); submit != 0 {
		t.Fatalf("invalid JSON bodies reached the controller %d times, want none", submit)
	}
	rec := livePostJSONHost(t, h, testHost, resultPath, cookie, []string{ownOrigin}, valid)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("valid result body: status %d, want 204", rec.Code)
	}
}

// TestNoAdminCookieForwarded proves that a widget viewer never receives admin
// credentials or launch proof in its HTML or URL, and that its frame starts
// without a credential-bearing src.
func TestNoAdminCookieForwarded(t *testing.T) {
	fake := newFakeLive()
	fake.frameOrigin = "https://approved.example"
	fake.framePath = "/bridge"
	d, s, _ := newLiveFakeDashboard(t, fake)
	const (
		viewID       = "viewNoLeak1"
		viewSecret   = "viewer-secret-no-leak"
		viewNonce    = "viewer-nonce-no-leak"
		launchToken  = "launch-session-token-marker"
		launchState  = "launch-state-marker"
		launchProof  = "launch-challenge-marker"
		returnToken  = "return-token-marker"
		personalCode = testIDCode
		phone        = testPhone
	)
	current, err := s.OwnerContact()
	if err != nil {
		t.Fatal("the store did not return the owner contact")
	}
	if err := s.SaveOwnerContact(store.OwnerContact{
		IDCode:   personalCode,
		Phone:    phone,
		Revision: current.Revision,
	}, testStart.Unix()); err != nil {
		t.Fatal("the store refused the saved owner contact")
	}
	sess, _, err := d.auth.open()
	if err != nil || sess.id == "" {
		t.Fatal("the test could not open an admin session")
	}
	adminCookie := &http.Cookie{Name: adminCookieName, Value: sess.id}
	viewerCookie := &http.Cookie{Name: testLiveCookieName, Value: viewSecret}
	fake.setView(viewID, viewSecret, liveqr.View{
		State:   "pending",
		Surface: string(authn.SurfaceWidget),
		Nonce:   viewNonce,
	})
	fake.setLaunch(authn.BrowserLaunch{
		Origin:       "https://approved.example",
		Path:         "/bridge",
		SessionToken: launchToken,
		State:        launchState,
		Challenge:    launchProof,
		Method:       authn.MethodSmartIDCode,
		Until:        testStart.Add(time.Minute),
	})
	h := d.Handler()
	pagePath := "/live/view/" + viewID + "/"
	rec := liveDo(t, h, http.MethodGet, pagePath, "", []*http.Cookie{viewerCookie, adminCookie}, "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET the widget live page: status %d, want 200", rec.Code)
	}
	res := rec.Result()
	if loc := res.Header.Get("Location"); loc != "" {
		t.Fatalf("GET the widget live page redirected to %q", loc)
	}
	if got := res.Header.Get("Content-Security-Policy"); got != testLiveCSP+"; frame-src https://approved.example" {
		t.Errorf("the widget page CSP is %q, want the viewer policy with only the approved frame", got)
	}
	page := body(t, rec)
	for _, want := range []string{
		`<iframe`,
		`class="widget-frame"`,
		`data-frame-origin="https://approved.example"`,
		`data-frame-path="/bridge"`,
		`data-claim-url="` + pagePath + `claim"`,
		`data-result-url="` + pagePath + `result"`,
		`data-nonce="` + viewNonce + `"`,
		`sandbox="allow-scripts allow-forms allow-same-origin"`,
		`referrerpolicy="no-referrer"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the widget live page does not contain %q", want)
		}
	}
	if start := strings.Index(page, "<iframe"); start >= 0 {
		end := strings.Index(page[start:], ">")
		if end < 0 {
			t.Fatal("the widget iframe tag is not closed")
		}
		tag := page[start : start+end+1]
		if strings.Contains(tag, "src=") {
			t.Errorf("the widget iframe starts with a src attribute: %s", tag)
		}
		if strings.Contains(tag, launchToken) || strings.Contains(tag, returnToken) {
			t.Error("the widget iframe tag carries launch or return proof")
		}
	}
	for _, forbidden := range []struct {
		name  string
		value string
	}{
		{"admin cookie", sess.id},
		{"admin csrf", sess.csrf},
		{"personal code", personalCode},
		{"phone", phone},
		{"launch session token", launchToken},
		{"launch state", launchState},
		{"launch challenge", launchProof},
		{"return token", returnToken},
		{"admin layout", "tara-brokerd"},
		{"logout", "Log out"},
	} {
		if strings.Contains(page, forbidden.value) {
			t.Errorf("the widget live page leaks %s", forbidden.name)
		}
	}
	if strings.Contains(pagePath, launchToken) || strings.Contains(pagePath, viewSecret) ||
		strings.Contains(pagePath, viewNonce) || strings.Contains(pagePath, personalCode) {
		t.Error("the viewer URL carries a credential or proof")
	}

	// The claim answer may carry the browser launch only, never the admin
	// cookie, admin CSRF, contact details or a return token.
	rec = livePostJSON(t, h, pagePath+"claim", []*http.Cookie{viewerCookie, adminCookie},
		[]string{"http://" + testHost}, `{"nonce":"`+viewNonce+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST claim from the widget viewer: status %d, want 200", rec.Code)
	}
	claimBody := body(t, rec)
	for _, forbidden := range []struct {
		name  string
		value string
	}{
		{"admin cookie", sess.id},
		{"admin csrf", sess.csrf},
		{"personal code", personalCode},
		{"phone", phone},
		{"return token", returnToken},
	} {
		if strings.Contains(claimBody, forbidden.value) {
			t.Errorf("the claim answer leaks %s", forbidden.name)
		}
	}

	// A launch path other than the approved wrapper path, especially one
	// carrying the session token, never reaches the browser or the frame.
	fake.setLaunch(authn.BrowserLaunch{
		Origin:       "https://approved.example",
		Path:         "/bridge/" + launchToken,
		SessionToken: launchToken,
		State:        launchState,
		Challenge:    launchProof,
		Method:       authn.MethodSmartIDCode,
		Until:        testStart.Add(time.Minute),
	})
	rec = livePostJSON(t, h, pagePath+"claim", []*http.Cookie{viewerCookie, adminCookie},
		[]string{"http://" + testHost}, `{"nonce":"`+viewNonce+`"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("POST claim with a credential-bearing path: status %d, want 404", rec.Code)
	}
	if strings.Contains(body(t, rec), launchToken) {
		t.Error("the refused claim answer carries the session token")
	}
}

// TestWidgetCSP proves that only the selected preapproved HTTPS frame origin
// reaches the viewer policy, invalid origins are refused and the admin policy
// stays unchanged.
func TestWidgetCSP(t *testing.T) {
	fake := newFakeLive()
	fake.frameOrigin = "https://approved.example"
	fake.framePath = "/bridge"
	d, _, _ := newLiveFakeDashboard(t, fake)
	const (
		viewID     = "viewCSP1"
		viewSecret = "viewer-secret-csp"
		viewNonce  = "viewer-nonce-csp"
	)
	h := d.Handler()
	cookie := []*http.Cookie{{Name: testLiveCookieName, Value: viewSecret}}
	pagePath := "/live/view/" + viewID + "/"
	fake.setView(viewID, viewSecret, liveqr.View{
		State: "pending", Surface: string(authn.SurfaceWidget), Nonce: viewNonce,
	})
	rec := liveDo(t, h, http.MethodGet, pagePath, "", cookie, "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET the widget live page: status %d, want 200", rec.Code)
	}
	res := rec.Result()
	wantCSP := testLiveCSP + "; frame-src https://approved.example"
	if got := res.Header.Get("Content-Security-Policy"); got != wantCSP {
		t.Errorf("the widget viewer CSP is %q, want %q", got, wantCSP)
	}
	if got := res.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("the widget viewer Cache-Control is %q, want no-store", got)
	}
	if got := res.Header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("the widget viewer Referrer-Policy is %q, want no-referrer", got)
	}
	if got := res.Header.Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("the widget viewer X-Frame-Options is %q, want DENY", got)
	}
	for _, forbidden := range []string{"frame-src *", "frame-src https: ", "frame-src http:", "unsafe-inline", "unsafe-eval"} {
		if strings.Contains(wantCSP, forbidden) {
			t.Errorf("the widget viewer CSP contains forbidden %q", forbidden)
		}
	}

	// A non-widget viewer never gains the widget frame origin.
	fake.setView("viewCSP2", viewSecret, liveqr.View{State: "pending", Surface: "qr-link"})
	rec = liveDo(t, h, http.MethodGet, "/live/view/viewCSP2/", "", cookie, "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET the QR live page: status %d, want 200", rec.Code)
	}
	if got := rec.Result().Header.Get("Content-Security-Policy"); got != testLiveCSP {
		t.Errorf("the QR viewer CSP is %q, want %q without a frame origin", got, testLiveCSP)
	}
	if strings.Contains(body(t, rec), "<iframe") {
		t.Error("the QR live page contains a widget frame")
	}

	// Invalid, non-HTTPS, wildcard or shared-host frame origins are refused.
	for _, tc := range []struct {
		name   string
		origin string
	}{
		{"empty", ""},
		{"http scheme", "http://approved.example"},
		{"path", "https://approved.example/path"},
		{"query", "https://approved.example?x=1"},
		{"fragment", "https://approved.example#frag"},
		{"userinfo", "https://user@approved.example"},
		{"wildcard", "https://*.example"},
		{"dashboard host", "https://" + testHost},
		{"same site sibling", "https://widget.dashboard.local"},
	} {
		fake.mu.Lock()
		fake.frameOrigin = tc.origin
		fake.mu.Unlock()
		fake.setView(viewID, viewSecret, liveqr.View{
			State: "pending", Surface: string(authn.SurfaceWidget), Nonce: viewNonce,
		})
		rec := liveDo(t, h, http.MethodGet, pagePath, "", cookie, "", false)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: GET the widget live page: status %d, want 200", tc.name, rec.Code)
			continue
		}
		if got := rec.Result().Header.Get("Content-Security-Policy"); got != testLiveCSP {
			t.Errorf("%s: CSP is %q, want the base viewer policy without any frame origin", tc.name, got)
		}
		page := body(t, rec)
		if strings.Contains(page, `<iframe`) {
			t.Errorf("%s: the widget page contains a frame despite the invalid origin", tc.name)
		}
		if tc.origin != "" && strings.Contains(page, tc.origin) {
			t.Errorf("%s: the widget page contains the rejected origin", tc.name)
		}
	}

	// A sibling under the same registrable site shares cookies with the
	// dashboard and is refused even when the host name differs.
	for _, tc := range []struct {
		name, frame, base string
	}{
		{"example.com siblings", "https://widget.example.com", "http://admin.example.com:8788"},
		{"co.uk siblings", "https://widget.example.co.uk", "http://admin.example.co.uk:8788"},
		{"co.ee siblings", "https://widget.co.ee", "http://admin.co.ee:8788"},
		{"net.ee siblings", "https://widget.net.ee", "http://admin.net.ee:8788"},
		{"subdomain", "https://widget.admin.example.com", "http://admin.example.com:8788"},
		{"canonical ipv6", "https://[::1]", "http://[0:0:0:0:0:0:0:1]:8788"},
		{"canonical mapped ipv4", "https://[::ffff:127.0.0.1]", "http://127.0.0.1:8788"},
	} {
		if got, ok := approvedLiveFrameOrigin(tc.frame, tc.base); ok || got != "" {
			t.Errorf("%s: approvedLiveFrameOrigin accepted same-site sibling %q as %q", tc.name, tc.frame, got)
		}
	}
	if got, ok := approvedLiveFrameOrigin("https://widget.other.example", "http://admin.example.com:8788"); !ok || got != "https://widget.other.example" {
		t.Errorf("approvedLiveFrameOrigin refused a cross-site origin: got %q, ok %v", got, ok)
	}
	if got, ok := approvedLiveFrameOrigin("https://[::2]", "http://[::1]:8788"); !ok || got != "https://[::2]" {
		t.Errorf("approvedLiveFrameOrigin refused a different canonical IP: got %q, ok %v", got, ok)
	}

	// The admin policy is exactly the existing one and never gains the frame.
	rec = liveDo(t, h, http.MethodGet, "/static/style.css", "", nil, "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET the admin static file: status %d, want 200", rec.Code)
	}
	adminCSP := rec.Result().Header.Get("Content-Security-Policy")
	if adminCSP != contentSecurityPolicy {
		t.Errorf("the admin CSP is %q, want the unchanged %q", adminCSP, contentSecurityPolicy)
	}
	if strings.Contains(adminCSP, "frame-src") || strings.Contains(adminCSP, "approved.example") {
		t.Errorf("the admin CSP gained a frame policy: %q", adminCSP)
	}
}

// TestLiveFrameConfiguration proves the real live manager has a configuration
// path for the approved wrapper and that missing approval refuses a claim
// before the controller is consumed.
func TestLiveFrameConfiguration(t *testing.T) {
	// Real *liveqr.Manager can be configured through the dashboard.
	clock := fakeportal.NewFakeClock(testStart)
	broker := taratest.NewFakeBroker(loginService())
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
	if got := d.liveFrameOrigin(); got != "" {
		t.Fatalf("an unconfigured real manager exposed frame origin %q", got)
	}
	if err := d.ConfigureLiveFrame("https://widget.example", "/wrapper"); err != nil {
		t.Fatalf("ConfigureLiveFrame rejected an approved cross-site origin: %v", err)
	}
	if got := d.liveFrameOrigin(); got != "https://widget.example" {
		t.Errorf("configured real manager frame origin is %q, want https://widget.example", got)
	}
	if got := d.liveFramePath(); got != "/wrapper" {
		t.Errorf("configured real manager frame path is %q, want /wrapper", got)
	}
	if err := d.ConfigureLiveFrame("https://widget.dashboard.local", "/wrapper"); err == nil {
		t.Error("ConfigureLiveFrame accepted a same-site sibling origin")
	}
	if err := d.ConfigureLiveFrame("https://widget.example", "/wrapper?token=x"); err == nil {
		t.Error("ConfigureLiveFrame accepted a credential-bearing wrapper path")
	}
	if got := d.liveFrameOrigin(); got != "https://widget.example" {
		t.Errorf("a refused configuration changed the frame origin to %q", got)
	}

	// Without approval no claim reaches the viewer at all: the controller is
	// not reserved and the broker is never asked for a launch.
	fake := newFakeLive()
	fake.frameOrigin = ""
	fake.framePath = ""
	d2, _, _ := newLiveFakeDashboard(t, fake)
	const (
		viewID     = "viewConfig1"
		viewSecret = "viewer-secret-config"
		viewNonce  = "viewer-nonce-config"
	)
	fake.setView(viewID, viewSecret, liveqr.View{
		State: "pending", Surface: string(authn.SurfaceCompare), Nonce: viewNonce,
	})
	fake.setLaunch(authn.BrowserLaunch{
		Origin: "https://approved.example", Path: "/bridge",
		SessionToken: "synthetic-session-token", State: "synthetic-state",
		Challenge: "synthetic-challenge", Method: authn.MethodSmartIDCode,
		Until: testStart.Add(time.Minute),
	})
	h := d2.Handler()
	cookie := []*http.Cookie{{Name: testLiveCookieName, Value: viewSecret}}
	rec := livePostJSON(t, h, "/live/view/"+viewID+"/claim", cookie,
		[]string{"http://" + testHost}, `{"nonce":"`+viewNonce+`"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("POST claim without approved frame approval: status %d, want 404", rec.Code)
	}
	if claim, submit := fake.controllerCounts(); claim != 0 || submit != 0 {
		t.Fatalf("an unapproved claim reached the controller: claim %d, submit %d, want none", claim, submit)
	}
	if err := d2.ConfigureLiveFrame("https://approved.example", "/bridge"); err != nil {
		t.Fatalf("ConfigureLiveFrame on the fake failed: %v", err)
	}
	rec = livePostJSON(t, h, "/live/view/"+viewID+"/claim", cookie,
		[]string{"http://" + testHost}, `{"nonce":"`+viewNonce+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST claim after approval: status %d, want 200", rec.Code)
	}
}

// TestBrowserHarness checks the local synthetic browser harness and viewer
// assets for the hostile frame, replay and expired view cases exercised in T9.
func TestBrowserHarness(t *testing.T) {
	harnessBytes, err := os.ReadFile("live_browser_test.html")
	if err != nil {
		t.Fatalf("the local browser harness is missing: %v", err)
	}
	harness := string(harnessBytes)
	for _, want := range []string{
		"hostile-frame",
		"replay",
		"expired-view",
		"static/live.js",
		"tara-widget-ready",
		"tara-widget-launch",
		"tara-widget-result",
		"challenge",
		"evil-return-token",
		"wrong-challenge-token",
		"result count",
		"expired frame is still attached",
		"expired result count",
		`<div data-status-url="/status">' +`,
		`'<p class="state"></p>'`,
		`window.name === "expired-view"`,
		`<iframe class="widget-frame" name="' + name + '" data-frame-origin="`,
		"PASS",
		"FAIL",
	} {
		if !strings.Contains(harness, want) {
			t.Errorf("the browser harness does not cover %q", want)
		}
	}
	for _, forbidden := range []string{
		"id.dokobit.com", "perearst24", "http://", "https://", `"*"`, `'*'`, "document.referrer",
		"widgetFrame.name = name",
	} {
		if strings.Contains(harness, forbidden) {
			t.Errorf("the browser harness contains forbidden remote or wildcard marker %q", forbidden)
		}
	}

	scriptBytes, err := os.ReadFile("static/live.js")
	if err != nil {
		t.Fatalf("the live viewer script is missing: %v", err)
	}
	script := string(scriptBytes)
	for _, want := range []string{
		"event.origin !== frameOrigin",
		"function expired()",
		"if (expired())",
		"armExpiry()",
		"expiryTimer = setTimeout",
		"launch.until * 1000 <= Date.now()",
		"data-frame-path",
		"value.path !== framePath",
		"event.source !== frame.contentWindow",
		`data.challenge !== launch.challenge`,
		`data.state !== launch.state`,
		`phase !== "loading"`,
		`phase !== "launch" || resultPosted`,
		"exactSchema",
		"data-claim-url",
		"data-result-url",
		"data-frame-origin",
		"tara-widget-ready",
		"tara-widget-launch",
		"tara-widget-result",
		"frame.contentWindow.postMessage",
		"resultPosted = true",
		"frame.parentNode.removeChild(frame)",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("the live viewer script does not check or use %q", want)
		}
	}
	for _, forbidden := range []string{
		`"*"`, `'*'`, "id.dokobit", "document.cookie",
		"localStorage", "sessionStorage", "window.location", "eval(",
	} {
		if strings.Contains(script, forbidden) {
			t.Errorf("the live viewer script contains forbidden %q", forbidden)
		}
	}

	tmplBytes, err := os.ReadFile("templates/login_live.html")
	if err != nil {
		t.Fatalf("the live viewer template is missing: %v", err)
	}
	tmpl := string(tmplBytes)
	for _, want := range []string{
		`sandbox="allow-scripts allow-forms allow-same-origin"`,
		`referrerpolicy="no-referrer"`,
		`{{if .FrameOrigin}}`,
		`class="widget-frame"`,
		`<script src="/static/live.js" defer></script>`,
	} {
		if !strings.Contains(tmpl, want) {
			t.Errorf("the live viewer template does not contain %q", want)
		}
	}
	if strings.Contains(tmpl, "https://") || strings.Contains(tmpl, "http://") {
		t.Error("the live viewer template embeds a remote URL")
	}
}

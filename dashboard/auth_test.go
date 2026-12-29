package dashboard

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// testStart is the time every auth test's clock starts at: a fixed value, so
// that an idle timeout is a subtraction and never a sleep.
var testStart = time.Date(2026, 2, 3, 9, 0, 0, 0, time.UTC)

// unlockTestStore opens the synthetic data key with testPassword so a test
// can seed encrypted sessions before the dashboard login runs.
func unlockTestStore(t *testing.T, s *store.Store) *store.Keyring {
	t.Helper()
	k := store.NewKeyring(s, func() time.Time { return testStart }, testPasswordIterations,
		func(_, password string) bool { return password == testPassword })
	if res := k.Unlock(testPassword); res.Status != store.UnlockUnlocked {
		t.Fatalf("unlocking the test store = %q, want unlocked", res.Status)
	}
	if err := s.TakeoverSessions(); err != nil {
		t.Fatalf("session takeover: %v", err)
	}
	return k
}

// authFixture is a dashboard over a store that already has an admin password,
// with a clock and a broker no test has to wait for.
type authFixture struct {
	d      *Dashboard
	store  *store.Store
	clock  *fakeportal.FakeClock
	broker *taratest.FakeBroker
}

// newAuthFixture builds a dashboard whose stored admin hash is testAdminHash:
// the right shape and nothing CheckPassword can match. A test that logs in must
// replace the password check (acceptOnlyTestPassword) or use
// newAuthFixtureCheckingPasswords.
func newAuthFixture(t *testing.T) *authFixture {
	t.Helper()
	return newAuthFixtureWithHash(t, testAdminHash)
}

// newAuthFixtureCheckingPasswords builds a dashboard whose admin password
// really is testPassword, for the tests that drive CheckPassword itself. The
// hash uses testPasswordIterations so the check stays cheap.
func newAuthFixtureCheckingPasswords(t *testing.T) *authFixture {
	t.Helper()
	hash, err := hashPassword(testPassword, testPasswordIterations)
	if err != nil {
		t.Fatalf("hashPassword returned an error: %v", err)
	}
	return newAuthFixtureWithHash(t, hash)
}

// newAuthFixtureWithHash builds a dashboard whose stored admin hash is hash.
func newAuthFixtureWithHash(t *testing.T, hash string) *authFixture {
	t.Helper()
	s := openStore(t)
	if err := s.SetAdminHash(hash, testStart.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash returned an error: %v", err)
	}
	broker := taratest.NewFakeBroker()
	clock := fakeportal.NewFakeClock(testStart)
	d, err := New(Options{
		Broker:             broker,
		Store:              s,
		Clock:              clock,
		Hosts:              []string{testHost},
		PasswordIterations: testPasswordIterations,
	})
	if err != nil {
		t.Fatalf("New returned an error: %v", err)
	}
	return &authFixture{d: d, store: s, clock: clock, broker: broker}
}

// authRequest is one request the auth tests send to the dashboard.
type authRequest struct {
	method string
	path   string
	form   url.Values // nil for no body
	cookie string     // the tb_admin cookie value; "" sends no cookie
}

// send puts one request through the whole dashboard and returns what it
// answered. Every POST carries the dashboard's own Origin header, which the
// origin guard of E6-T2 demands; these tests are not about that guard.
func (fx *authFixture) send(r authRequest) *httptest.ResponseRecorder {
	var payload io.Reader
	if r.form != nil {
		payload = strings.NewReader(r.form.Encode())
	}
	req := httptest.NewRequest(r.method, r.path, payload)
	req.Host = testHost
	if r.form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if r.method == http.MethodPost {
		req.Header.Set("Origin", "http://"+testHost)
	}
	if r.cookie != "" {
		req.AddCookie(&http.Cookie{Name: adminCookieName, Value: r.cookie})
	}
	rec := httptest.NewRecorder()
	fx.d.Handler().ServeHTTP(rec, req)
	return rec
}

// acceptOnlyTestPassword replaces the password check with an exact comparison,
// so that the tests about sessions and not about passwords do not spend
// seconds deriving PBKDF2 keys.
func (fx *authFixture) acceptOnlyTestPassword() {
	fx.d.SetPasswordCheck(func(hash, password string) bool {
		return password == testPassword
	})
}

// login logs in with testPassword and returns the value of the session cookie.
// The value is a session id: no failure message prints it.
func (fx *authFixture) login(t *testing.T) string {
	t.Helper()
	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/login",
		form:   url.Values{"password": {testPassword}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /login with the admin password: status %d, want 303", rec.Code)
	}
	c, ok := cookieNamed(rec, adminCookieName)
	if !ok {
		t.Fatal("POST /login with the admin password: the response carries no session cookie")
	}
	return c.Value
}

// cookieNamed finds one Set-Cookie of rec by name.
func cookieNamed(rec *httptest.ResponseRecorder, name string) (*http.Cookie, bool) {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c, true
		}
	}
	return nil, false
}

// csrfField is the hidden CSRF input every form renders.
var csrfField = regexp.MustCompile(`name="csrf" value="([^"]*)"`)

// csrfOf returns the CSRF token of the page in rec.
func csrfOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	m := csrfField.FindStringSubmatch(body(t, rec))
	if m == nil || m[1] == "" {
		t.Fatal("the page carries no CSRF token")
	}
	return m[1]
}

// auditRows returns every audit row, newest first.
func auditRows(t *testing.T, s *store.Store) []store.AuditRow {
	t.Helper()
	rows, err := s.AuditList(0, 200)
	if err != nil {
		t.Fatalf("AuditList returned an error: %v", err)
	}
	return rows
}

func TestRedirectsToLogin(t *testing.T) {
	fx := newAuthFixture(t)

	// Without a session cookie nothing is served and nothing runs: every path
	// leads to the login page instead.
	for _, r := range []authRequest{
		{method: http.MethodGet, path: "/"},
		{method: http.MethodGet, path: "/tokens"},
		{method: http.MethodGet, path: "/audit"},
		{method: http.MethodGet, path: "/no-such-page"},
		{method: http.MethodPost, path: "/logout"},
		{method: http.MethodGet, path: "/login-details"},
		{method: http.MethodPost, path: "/login-details"},
		{method: http.MethodPost, path: "/services/health/enable"},
		{method: http.MethodPost, path: "/care"},
	} {
		rec := fx.send(r)
		if rec.Code != http.StatusSeeOther {
			t.Errorf("%s %s without a session: status %d, want 303", r.method, r.path, rec.Code)
			continue
		}
		if loc := rec.Result().Header.Get("Location"); loc != "/login" {
			t.Errorf("%s %s without a session: Location %q, want /login", r.method, r.path, loc)
		}
		if _, ok := cookieNamed(rec, adminCookieName); ok {
			t.Errorf("%s %s without a session: the redirect sets a session cookie", r.method, r.path)
		}
	}

	// A cookie that names no session is no better than none.
	rec := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: "not-a-session"})
	if rec.Code != http.StatusSeeOther {
		t.Errorf("GET / with an unknown session cookie: status %d, want 303", rec.Code)
	}

	// The login page and the static files are the exceptions.
	for _, r := range []authRequest{
		{method: http.MethodGet, path: "/login"},
		{method: http.MethodGet, path: "/static/style.css"},
	} {
		if rec := fx.send(r); rec.Code != http.StatusOK {
			t.Errorf("%s %s without a session: status %d, want 200", r.method, r.path, rec.Code)
		}
	}

	// A session is what lets a page through.
	fx.acceptOnlyTestPassword()
	cookie := fx.login(t)
	if rec := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: cookie}); rec.Code != http.StatusOK {
		t.Fatalf("GET / with a session: status %d, want 200", rec.Code)
	}
}

func TestLoginSuccess(t *testing.T) {
	fx := newAuthFixtureCheckingPasswords(t)

	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/login",
		form:   url.Values{"password": {testPassword}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /login with the admin password: status %d, want 303", rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/" {
		t.Errorf("POST /login with the admin password: Location %q, want /", loc)
	}

	c, ok := cookieNamed(rec, adminCookieName)
	if !ok {
		t.Fatal("POST /login with the admin password: the response carries no session cookie")
	}
	if c.Path != "/" {
		t.Errorf("the session cookie has Path %q, want /", c.Path)
	}
	if !c.HttpOnly {
		t.Error("the session cookie is not HttpOnly")
	}
	if c.SameSite != http.SameSiteStrictMode {
		t.Errorf("the session cookie has SameSite %v, want Strict", c.SameSite)
	}
	if c.Secure {
		t.Error("the session cookie is Secure, but the dashboard has no TLS")
	}
	if c.MaxAge != 0 {
		t.Errorf("the session cookie has Max-Age %d, want none: it must die with the process", c.MaxAge)
	}
	if len(c.Value) != 43 {
		t.Fatalf("the session cookie carries %d characters, want 43 (32 random bytes, base64url)", len(c.Value))
	}

	// The new session works, and its CSRF token is a second random value.
	page := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: c.Value})
	if page.Code != http.StatusOK {
		t.Fatalf("GET / with the new session: status %d, want 200", page.Code)
	}
	csrf := csrfOf(t, page)
	if len(csrf) != 43 {
		t.Errorf("the CSRF token carries %d characters, want 43 (32 random bytes, base64url)", len(csrf))
	}
	if csrf == c.Value {
		t.Error("the CSRF token is the session id; the two must be different random values")
	}

	// One audit row, the login itself, written with the dashboard's own clock.
	rows := auditRows(t, fx.store)
	if len(rows) != 1 {
		t.Fatalf("the audit holds %d rows after one login, want 1", len(rows))
	}
	got := rows[0]
	// The messages name the column and the expected value only: an audit
	// column is where a password must never land, so a failure here must not
	// copy one into the test log.
	if got.Kind != "admin" {
		t.Errorf("the login audit row's kind is not %q", "admin")
	}
	if got.Agent != "admin" {
		t.Errorf("the login audit row's agent is not %q", "admin")
	}
	if got.Tool != "login" {
		t.Errorf("the login audit row's tool is not %q", "login")
	}
	if got.Outcome != "ok" {
		t.Errorf("the login audit row's outcome is not %q", "ok")
	}
	if got.Service != "" {
		t.Error("the login audit row names a service; a login belongs to none")
	}
	if want := testStart.Unix(); got.At != want {
		t.Errorf("the login audit row's at is not the clock's time %d", want)
	}
}

func TestLoginWrongPassword(t *testing.T) {
	fx := newAuthFixtureCheckingPasswords(t)

	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/login",
		form:   url.Values{"password": {testPassword + "x"}},
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("POST /login with a wrong password: status %d, want 401", rec.Code)
	}
	if _, ok := cookieNamed(rec, adminCookieName); ok {
		t.Error("POST /login with a wrong password: the response sets a session cookie")
	}
	if page := body(t, rec); !strings.Contains(page, "Wrong password") {
		t.Errorf("POST /login with a wrong password: the page does not say %q", "Wrong password")
	}

	// Nothing was logged in: the page still redirects.
	if rec := fx.send(authRequest{method: http.MethodGet, path: "/"}); rec.Code != http.StatusSeeOther {
		t.Errorf("GET / after a wrong password: status %d, want 303", rec.Code)
	}

	rows := auditRows(t, fx.store)
	if len(rows) != 1 {
		t.Fatalf("the audit holds %d rows after one wrong password, want 1", len(rows))
	}
	got := rows[0]
	// Expected values and column names only, as in TestLoginSuccess.
	if got.Kind != "admin" {
		t.Errorf("the refused login audit row's kind is not %q", "admin")
	}
	if got.Agent != "admin" {
		t.Errorf("the refused login audit row's agent is not %q", "admin")
	}
	if got.Tool != "login" {
		t.Errorf("the refused login audit row's tool is not %q", "login")
	}
	if got.Outcome != "denied" {
		t.Errorf("the refused login audit row's outcome is not %q", "denied")
	}
}

func TestLoginThrottle(t *testing.T) {
	fx := newAuthFixture(t)

	var mu sync.Mutex
	checks := 0
	fx.d.SetPasswordCheck(func(hash, password string) bool {
		mu.Lock()
		defer mu.Unlock()
		checks++
		return false
	})
	checked := func() int {
		mu.Lock()
		defer mu.Unlock()
		return checks
	}

	wrong := authRequest{
		method: http.MethodPost,
		path:   "/login",
		form:   url.Values{"password": {testPassword + "x"}},
	}

	for i := 1; i <= 5; i++ {
		if rec := fx.send(wrong); rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong attempt %d: status %d, want 401", i, rec.Code)
		}
	}
	if got := checked(); got != 5 {
		t.Fatalf("%d password checks happened for 5 wrong attempts, want 5", got)
	}

	rec := fx.send(wrong)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the sixth wrong attempt within a minute: status %d, want 429", rec.Code)
	}
	if got := checked(); got != 5 {
		t.Errorf("the throttled attempt checked the password: %d checks, want 5", got)
	}
	if page := body(t, rec); !strings.Contains(page, "Too many") {
		t.Errorf("the throttled page does not explain the wait")
	}

	// Past the window the throttle lets an attempt through again.
	fx.clock.Advance(61 * time.Second)
	if rec := fx.send(wrong); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a wrong attempt 61 s after the throttle: status %d, want 401", rec.Code)
	}
	if got := checked(); got != 6 {
		t.Errorf("%d password checks happened after the throttle expired, want 6", got)
	}
}

func TestLoginThrottleParallel(t *testing.T) {
	fx := newAuthFixture(t)

	var mu sync.Mutex
	checks := 0
	fx.d.SetPasswordCheck(func(hash, password string) bool {
		mu.Lock()
		defer mu.Unlock()
		checks++
		return false
	})

	const attempts = 20
	codes := make([]int, attempts)
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = fx.send(authRequest{
				method: http.MethodPost,
				path:   "/login",
				form:   url.Values{"password": {testPassword + "x"}},
			}).Code
		}(i)
	}
	wg.Wait()

	mu.Lock()
	got := checks
	mu.Unlock()
	if got > 5 {
		t.Fatalf("%d password checks happened for %d parallel wrong attempts, want at most 5", got, attempts)
	}
	if got != 5 {
		t.Errorf("only %d of %d parallel wrong attempts checked the password, want exactly 5", got, attempts)
	}

	counted := make(map[int]int, 2)
	for _, code := range codes {
		counted[code]++
	}
	if counted[http.StatusUnauthorized] != 5 {
		t.Errorf("%d parallel attempts answered 401, want 5", counted[http.StatusUnauthorized])
	}
	if counted[http.StatusTooManyRequests] != attempts-5 {
		t.Errorf("%d parallel attempts answered 429, want %d", counted[http.StatusTooManyRequests], attempts-5)
	}
}

func TestLoginAuditAtVerification(t *testing.T) {
	fx := newAuthFixture(t)

	// Every password check costs the dashboard 90 seconds of its clock. The
	// audit must stamp the moment the check decided, not the moment the form
	// arrived: a slow store or a slow body must not backdate the row.
	const spend = 90 * time.Second
	fx.d.SetPasswordCheck(func(hash, password string) bool {
		fx.clock.Advance(spend)
		return password == testPassword
	})

	if rec := fx.send(authRequest{
		method: http.MethodPost, path: "/login",
		form: url.Values{"password": {testPassword + "x"}},
	}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("POST /login with a wrong password: status %d, want 401", rec.Code)
	}
	if rec := fx.send(authRequest{
		method: http.MethodPost, path: "/login",
		form: url.Values{"password": {testPassword}},
	}); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /login with the admin password: status %d, want 303", rec.Code)
	}

	rows := auditRows(t, fx.store)
	if len(rows) != 2 {
		t.Fatalf("the audit holds %d rows, want 2", len(rows))
	}
	// Newest first: the accepted login, then the refused one.
	if rows[0].Outcome != "ok" {
		t.Errorf("the newest audit row's outcome is not %q", "ok")
	}
	if rows[1].Outcome != "denied" {
		t.Errorf("the older audit row's outcome is not %q", "denied")
	}
	if want := testStart.Add(2 * spend).Unix(); rows[0].At != want {
		t.Errorf("the accepted login audit row's at is not the clock's time %d", want)
	}
	if want := testStart.Add(spend).Unix(); rows[1].At != want {
		t.Errorf("the refused login audit row's at is not the clock's time %d", want)
	}
}

func TestSessionStartsAtVerification(t *testing.T) {
	fx := newAuthFixture(t)

	// The login itself takes ten minutes of the dashboard's clock. The session
	// starts when the password check decides, so its idle timer runs from then
	// and not from the arrival of the form.
	const spend = 10 * time.Minute
	fx.d.SetPasswordCheck(func(hash, password string) bool {
		fx.clock.Advance(spend)
		return password == testPassword
	})
	cookie := fx.login(t)

	fx.clock.Advance(29 * time.Minute)
	if rec := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: cookie}); rec.Code != http.StatusOK {
		t.Fatalf("GET / 29 minutes after the session started: status %d, want 200", rec.Code)
	}
}

func TestThrottleCountsDecisions(t *testing.T) {
	fx := newAuthFixture(t)

	// Each check takes 15 seconds of the dashboard's clock, so the five
	// failures span 75 seconds of wall time. What counts is when each failure
	// was decided; a failure stamped with the arrival time of its form would be
	// up to one check too old and would let a sixth check through.
	var mu sync.Mutex
	checks := 0
	fx.d.SetPasswordCheck(func(hash, password string) bool {
		fx.clock.Advance(15 * time.Second)
		mu.Lock()
		defer mu.Unlock()
		checks++
		return false
	})

	wrong := authRequest{
		method: http.MethodPost,
		path:   "/login",
		form:   url.Values{"password": {testPassword + "x"}},
	}
	for i := 1; i <= 5; i++ {
		if rec := fx.send(wrong); rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong attempt %d: status %d, want 401", i, rec.Code)
		}
	}

	rec := fx.send(wrong)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the sixth attempt 75 seconds after the first: status %d, want 429", rec.Code)
	}
	mu.Lock()
	got := checks
	mu.Unlock()
	if got != 5 {
		t.Errorf("%d password checks happened for the five failures and one refused attempt, want 5", got)
	}
}

func TestSessionExpiresAfterIdle(t *testing.T) {
	fx := newAuthFixture(t)
	fx.acceptOnlyTestPassword()
	cookie := fx.login(t)

	if rec := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: cookie}); rec.Code != http.StatusOK {
		t.Fatalf("GET / with a fresh session: status %d, want 200", rec.Code)
	}

	fx.clock.Advance(31 * time.Minute)
	rec := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: cookie})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET / after 31 idle minutes: status %d, want 303", rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/login" {
		t.Errorf("GET / after 31 idle minutes: Location %q, want /login", loc)
	}
	// The dead session stays dead.
	if rec := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: cookie}); rec.Code != http.StatusSeeOther {
		t.Errorf("GET / a second time with the expired session: status %d, want 303", rec.Code)
	}
}

func TestExpiredSessionsAreDropped(t *testing.T) {
	fx := newAuthFixture(t)
	fx.acceptOnlyTestPassword()

	// A session the owner abandons is never touched again, so nothing but the
	// next login can drop it. Four abandoned logins would otherwise stay in
	// memory for the life of the process.
	abandoned := fx.login(t)
	fx.clock.Advance(31 * time.Minute)
	active := fx.login(t)

	if n := fx.d.SessionCount(); n != 1 {
		t.Fatalf("the dashboard keeps %d sessions, want 1: the abandoned one must be dropped", n)
	}
	if rec := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: abandoned}); rec.Code != http.StatusSeeOther {
		t.Errorf("GET / with the abandoned session: status %d, want 303", rec.Code)
	}
	if rec := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: active}); rec.Code != http.StatusOK {
		t.Errorf("GET / with the new session: status %d, want 200", rec.Code)
	}
}

func TestSessionRenewedByUse(t *testing.T) {
	fx := newAuthFixture(t)
	fx.acceptOnlyTestPassword()
	cookie := fx.login(t)

	// Exactly the limit is not yet idle for too long, and the request renews
	// the session.
	fx.clock.Advance(30 * time.Minute)
	if rec := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: cookie}); rec.Code != http.StatusOK {
		t.Fatalf("GET / after exactly 30 idle minutes: status %d, want 200", rec.Code)
	}
	// Thirty minutes after that renewal: still alive, which it would not be
	// without the renewal, because the login is now an hour old.
	fx.clock.Advance(30 * time.Minute)
	if rec := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: cookie}); rec.Code != http.StatusOK {
		t.Fatalf("GET / 30 minutes after the session was used again: status %d, want 200", rec.Code)
	}
	fx.clock.Advance(31 * time.Minute)
	if rec := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: cookie}); rec.Code != http.StatusSeeOther {
		t.Fatalf("GET / 31 minutes after the last use: status %d, want 303", rec.Code)
	}
}

func TestLoginPageKeepsTheSession(t *testing.T) {
	fx := newAuthFixture(t)
	fx.acceptOnlyTestPassword()
	cookie := fx.login(t)

	// The login page is exempt from the session check, not from the session: a
	// logged-in owner who lands there gets a page whose logout form carries a
	// working CSRF token, and logging out works from it.
	page := fx.send(authRequest{method: http.MethodGet, path: "/login", cookie: cookie})
	if page.Code != http.StatusOK {
		t.Fatalf("GET /login with a session: status %d, want 200", page.Code)
	}
	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/logout",
		form:   url.Values{"csrf": {csrfOf(t, page)}},
		cookie: cookie,
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /logout with the token the login page rendered: status %d, want 303", rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/login" {
		t.Errorf("POST /logout from the login page: Location %q, want /login", loc)
	}
	if rec := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: cookie}); rec.Code != http.StatusSeeOther {
		t.Errorf("GET / after logging out from the login page: status %d, want 303", rec.Code)
	}
}

func TestExemptFileRequestRenewsTheSession(t *testing.T) {
	fx := newAuthFixture(t)
	fx.acceptOnlyTestPassword()
	cookie := fx.login(t)

	// A request that carries the session renews it, even when it needs no
	// session: the owner is using the dashboard while its stylesheet loads.
	fx.clock.Advance(20 * time.Minute)
	if rec := fx.send(authRequest{method: http.MethodGet, path: "/static/style.css", cookie: cookie}); rec.Code != http.StatusOK {
		t.Fatalf("GET /static/style.css with a session: status %d, want 200", rec.Code)
	}
	fx.clock.Advance(20 * time.Minute)
	if rec := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: cookie}); rec.Code != http.StatusOK {
		t.Fatalf("GET / 20 minutes after a static file request: status %d, want 200", rec.Code)
	}
}

func TestPostWithoutCSRFIs403(t *testing.T) {
	fx := newAuthFixture(t)
	fx.acceptOnlyTestPassword()
	cookie := fx.login(t)

	forms := []struct {
		name string
		form url.Values
	}{
		{"no form", nil},
		{"no csrf field", url.Values{}},
		{"empty csrf", url.Values{"csrf": {""}}},
		{"wrong csrf", url.Values{"csrf": {"not-the-token"}}},
	}
	for _, tc := range forms {
		rec := fx.send(authRequest{
			method: http.MethodPost,
			path:   "/logout",
			form:   tc.form,
			cookie: cookie,
		})
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST /logout with %s: status %d, want 403", tc.name, rec.Code)
			continue
		}
		if got := strings.TrimSpace(body(t, rec)); got != "Forbidden" {
			t.Errorf("POST /logout with %s: body %q, want %q", tc.name, got, "Forbidden")
		}
	}

	// A refused POST changes nothing: the session still works, and a GET needs
	// no CSRF field.
	page := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: cookie})
	if page.Code != http.StatusOK {
		t.Fatalf("GET / after the refused posts: status %d, want 200", page.Code)
	}

	// The session's own token is accepted.
	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/logout",
		form:   url.Values{"csrf": {csrfOf(t, page)}},
		cookie: cookie,
	})
	if rec.Code != http.StatusSeeOther {
		t.Errorf("POST /logout with the session's CSRF token: status %d, want 303", rec.Code)
	}
}

func TestLogout(t *testing.T) {
	fx := newAuthFixture(t)
	fx.acceptOnlyTestPassword()
	cookie := fx.login(t)

	page := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: cookie})
	if page.Code != http.StatusOK {
		t.Fatalf("GET / with a session: status %d, want 200", page.Code)
	}
	token := csrfOf(t, page)
	if token == cookie {
		t.Fatal("the CSRF token is the session id")
	}

	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/logout",
		form:   url.Values{"csrf": {token}},
		cookie: cookie,
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /logout: status %d, want 303", rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/login" {
		t.Errorf("POST /logout: Location %q, want /login", loc)
	}
	c, ok := cookieNamed(rec, adminCookieName)
	if !ok {
		t.Fatal("POST /logout: the response does not clear the session cookie")
	}
	if c.MaxAge >= 0 {
		t.Errorf("POST /logout: the session cookie has Max-Age %d, want a deletion", c.MaxAge)
	}
	if c.Value != "" {
		t.Error("POST /logout: the cleared session cookie still carries a value")
	}

	// The session is gone in memory too, not only in the browser.
	rec = fx.send(authRequest{method: http.MethodGet, path: "/", cookie: cookie})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET / with the session of a logged-out owner: status %d, want 303", rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/login" {
		t.Errorf("GET / after logging out: Location %q, want /login", loc)
	}
}

func TestPasswordNotInAudit(t *testing.T) {
	fx := newAuthFixtureCheckingPasswords(t)

	wrong := testPassword + "x"
	if rec := fx.send(authRequest{
		method: http.MethodPost, path: "/login",
		form: url.Values{"password": {wrong}},
	}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("POST /login with a wrong password: status %d, want 401", rec.Code)
	}
	if rec := fx.send(authRequest{
		method: http.MethodPost, path: "/login",
		form: url.Values{"password": {testPassword}},
	}); rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /login with the admin password: status %d, want 303", rec.Code)
	}

	rows := auditRows(t, fx.store)
	if len(rows) != 2 {
		t.Fatalf("the audit holds %d rows, want 2", len(rows))
	}
	// Every column of both rows is checked: a password that lands in the audit
	// is there for good.
	for _, row := range rows {
		for _, column := range []struct{ name, value string }{
			{"at", time.Unix(row.At, 0).UTC().String()},
			{"kind", row.Kind},
			{"agent", row.Agent},
			{"service", row.Service},
			{"tool", row.Tool},
			{"requested actor", row.RequestedActor},
			{"verified actor", row.VerifiedActor},
			{"outcome", row.Outcome},
		} {
			if strings.Contains(column.value, testPassword) {
				t.Errorf("the audit's %s column contains the password", column.name)
			}
		}
	}

	// The two rows are the refused login and the accepted one.
	outcomes := map[string]int{}
	for _, row := range rows {
		outcomes[row.Outcome]++
	}
	if outcomes["ok"] != 1 || outcomes["denied"] != 1 {
		t.Errorf("the audit holds %d ok and %d denied rows, want one of each", outcomes["ok"], outcomes["denied"])
	}
}

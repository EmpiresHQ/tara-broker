package dashboard

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

const (
	// newSetupPassword is a valid password (at least 12 characters) used by the
	// setup tests. No failure message prints a password value.
	newSetupPassword = "a long enough password"
	// newPasswordSecond is the replacement password of the change-password
	// tests.
	newPasswordSecond = "another long enough password"
)

// newSetupFixture builds a dashboard over a store with no admin password yet.
func newSetupFixture(t *testing.T) *authFixture {
	t.Helper()
	s := openStore(t)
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

// adminRowsWithTool returns the audit rows written with one tool, newest first.
func adminRowsWithTool(t *testing.T, s *store.Store, tool string) []store.AuditRow {
	t.Helper()
	var out []store.AuditRow
	for _, row := range auditRows(t, s) {
		if row.Tool == tool {
			out = append(out, row)
		}
	}
	return out
}

// passwordPageAndCSRF sends one GET of /password with the session cookie and
// returns the page body together with its CSRF token. The body is read once:
// a ResponseRecorder's Result body cannot be read twice.
func passwordPageAndCSRF(t *testing.T, fx *authFixture, cookie string) (string, string) {
	t.Helper()
	page := fx.send(authRequest{method: http.MethodGet, path: "/password", cookie: cookie})
	if page.Code != http.StatusOK {
		t.Fatalf("GET /password with a session: status %d, want 200", page.Code)
	}
	html := body(t, page)
	m := csrfField.FindStringSubmatch(html)
	if m == nil || m[1] == "" {
		t.Fatal("the page carries no CSRF token")
	}
	return html, m[1]
}

func TestSetupRedirectsWhenNoPassword(t *testing.T) {
	fx := newSetupFixture(t)

	for _, path := range []string{"/", "/tokens", "/login"} {
		rec := fx.send(authRequest{method: http.MethodGet, path: path})
		if rec.Code != http.StatusSeeOther {
			t.Errorf("GET %s without an admin password: status %d, want 303", path, rec.Code)
			continue
		}
		if loc := rec.Result().Header.Get("Location"); loc != "/setup" {
			t.Errorf("GET %s without an admin password: Location %q, want /setup", path, loc)
		}
	}

	// The stylesheet and the setup page itself reach the mux.
	if rec := fx.send(authRequest{method: http.MethodGet, path: "/static/style.css"}); rec.Code != http.StatusOK {
		t.Errorf("GET /static/style.css without an admin password: status %d, want 200", rec.Code)
	}
	if rec := fx.send(authRequest{method: http.MethodGet, path: "/setup"}); rec.Code != http.StatusOK {
		t.Errorf("GET /setup without an admin password: status %d, want 200", rec.Code)
	}

	// The JSON routes cannot be used before there is a password: they answer
	// with the one sentence that says what to do instead.
	const wantText = "No admin password is set. Open the dashboard in a browser to set one."
	rec := fx.send(authRequest{method: http.MethodGet, path: "/api/grants"})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/grants without an admin password: status %d, want 503", rec.Code)
	}
	if got := strings.TrimSpace(body(t, rec)); got != wantText {
		t.Errorf("GET /api/grants without an admin password: body %q, want %q", got, wantText)
	}
}

func TestSetupPageShown(t *testing.T) {
	fx := newSetupFixture(t)

	rec := fx.send(authRequest{method: http.MethodGet, path: "/setup"})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /setup without an admin password: status %d, want 200", rec.Code)
	}
	page := body(t, rec)
	for _, want := range []string{
		"<h1>Set the admin password</h1>",
		"This password opens this dashboard. It must be at least 12 characters.",
		`method="post"`,
		`action="/setup"`,
		`name="password"`,
		`name="repeat"`,
		`type="password"`,
		`autocomplete="new-password"`,
		"required",
		`minlength="12"`,
		"Set password",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("GET /setup: the page does not contain %q", want)
		}
	}
	// The page has the login look and carries no navigation or logout form.
	if !strings.Contains(page, `data-page="login"`) {
		t.Error(`GET /setup: the page does not use the login section`)
	}
	for _, forbidden := range []string{
		"<nav",
		`class="nav"`,
		`href="/tokens"`,
		`href="/audit"`,
		actionLogout,
		"Log out",
	} {
		if strings.Contains(page, forbidden) {
			t.Errorf("GET /setup: the page contains %q, want no navigation or logout markup", forbidden)
		}
	}
}

func TestSetupSetsPasswordAndLogsIn(t *testing.T) {
	fx := newSetupFixture(t)

	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/setup",
		form:   url.Values{"password": {newSetupPassword}, "repeat": {newSetupPassword}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /setup with matching passwords: status %d, want 303", rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/" {
		t.Errorf("POST /setup: Location %q, want /", loc)
	}
	c, ok := cookieNamed(rec, adminCookieName)
	if !ok {
		t.Fatal("POST /setup: the response carries no session cookie")
	}
	if len(c.Value) != 43 {
		t.Fatalf("POST /setup: the session cookie carries %d characters, want 43", len(c.Value))
	}

	// The cookie opens a page of the dashboard.
	if page := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: c.Value}); page.Code != http.StatusOK {
		t.Errorf("GET / with the session from setup: status %d, want 200", page.Code)
	}

	stored, err := fx.store.AdminHash()
	if err != nil {
		t.Fatalf("AdminHash after setup: %v", err)
	}
	if got := passwordHashPrefix(stored); got != "pbkdf2-sha256$1000$" {
		t.Errorf("setup stored prefix %q, want pbkdf2-sha256$1000$", got)
	}
	if !CheckPassword(stored, newSetupPassword) {
		t.Error("CheckPassword says the stored hash does not match the password that was set")
	}

	rows := auditRows(t, fx.store)
	if len(rows) != 1 {
		t.Fatalf("the audit holds %d rows after setup, want 1", len(rows))
	}
	row := rows[0]
	if row.Kind != "admin" {
		t.Errorf("the setup audit row's kind is not %q", "admin")
	}
	if row.Agent != "admin" {
		t.Errorf("the setup audit row's agent is not %q", "admin")
	}
	if row.Tool != "set-password" {
		t.Errorf("the setup audit row's tool is not %q", "set-password")
	}
	if row.Outcome != "ok" {
		t.Errorf("the setup audit row's outcome is not %q", "ok")
	}
	if want := testStart.Unix(); row.At != want {
		t.Errorf("the setup audit row's at is %d, want %d", row.At, want)
	}
}

func TestSetupMismatch(t *testing.T) {
	fx := newSetupFixture(t)

	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/setup",
		form: url.Values{
			"password": {"first long password"},
			"repeat":   {"second long password"},
		},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /setup with mismatched passwords: status %d, want 400", rec.Code)
	}
	if page := body(t, rec); !strings.Contains(page, "The passwords do not match") {
		t.Error("POST /setup with mismatched passwords: the page does not say the passwords do not match")
	}
	if _, err := fx.store.AdminHash(); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("AdminHash after a refused setup: error %v, want store.ErrNotFound", err)
	}
	if rows := auditRows(t, fx.store); len(rows) != 0 {
		t.Errorf("the audit holds %d rows after a refused setup, want none", len(rows))
	}
}

func TestSetupShortPassword(t *testing.T) {
	fx := newSetupFixture(t)

	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/setup",
		form:   url.Values{"password": {"short"}, "repeat": {"short"}},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /setup with a short password: status %d, want 400", rec.Code)
	}
	if page := body(t, rec); !strings.Contains(page, "The password must be at least 12 characters") {
		t.Error("POST /setup with a short password: the page does not give the length sentence")
	}
	if _, err := fx.store.AdminHash(); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("AdminHash after a refused setup: error %v, want store.ErrNotFound", err)
	}
	if rows := auditRows(t, fx.store); len(rows) != 0 {
		t.Errorf("the audit holds %d rows after a refused setup, want none", len(rows))
	}
}

func TestSetupClosedOncePasswordSet(t *testing.T) {
	fx := newAuthFixture(t)

	rec := fx.send(authRequest{method: http.MethodGet, path: "/setup"})
	if rec.Code != http.StatusSeeOther {
		t.Errorf("GET /setup with an admin password stored: status %d, want 303", rec.Code)
	} else if loc := rec.Result().Header.Get("Location"); loc != "/login" {
		t.Errorf("GET /setup with an admin password stored: Location %q, want /login", loc)
	}

	rec = fx.send(authRequest{
		method: http.MethodPost,
		path:   "/setup",
		form:   url.Values{"password": {newSetupPassword}, "repeat": {newSetupPassword}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Errorf("POST /setup with an admin password stored: status %d, want 303", rec.Code)
	} else if loc := rec.Result().Header.Get("Location"); loc != "/login" {
		t.Errorf("POST /setup with an admin password stored: Location %q, want /login", loc)
	}

	stored, err := fx.store.AdminHash()
	if err != nil {
		t.Fatalf("AdminHash: %v", err)
	}
	if stored != testAdminHash {
		t.Error("POST /setup with a password already stored changed the stored hash")
	}
	if rows := auditRows(t, fx.store); len(rows) != 0 {
		t.Errorf("the audit holds %d rows after closed setup attempts, want none", len(rows))
	}
}

func TestSetupRefusesForeignOrigin(t *testing.T) {
	fx := newSetupFixture(t)

	form := url.Values{"password": {newSetupPassword}, "repeat": {newSetupPassword}}
	req := httptest.NewRequest(http.MethodPost, "/setup", strings.NewReader(form.Encode()))
	req.Host = testHost
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")

	rec := httptest.NewRecorder()
	fx.d.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST /setup with a foreign Origin: status %d, want 403", rec.Code)
	}
	if _, err := fx.store.AdminHash(); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("AdminHash after a foreign-origin setup: error %v, want store.ErrNotFound", err)
	}
	if rows := auditRows(t, fx.store); len(rows) != 0 {
		t.Errorf("the audit holds %d rows after a foreign-origin setup, want none", len(rows))
	}
}

func TestPasswordPageNeedsSession(t *testing.T) {
	fx := newAuthFixture(t)

	if rec := fx.send(authRequest{method: http.MethodGet, path: "/password"}); rec.Code != http.StatusSeeOther {
		t.Fatalf("GET /password without a session: status %d, want 303", rec.Code)
	} else if loc := rec.Result().Header.Get("Location"); loc != "/login" {
		t.Errorf("GET /password without a session: Location %q, want /login", loc)
	}

	fx.acceptOnlyTestPassword()
	cookie := fx.login(t)
	html, _ := passwordPageAndCSRF(t, fx, cookie)
	for _, want := range []string{
		"<h1>Change the admin password</h1>",
		`method="post"`,
		`action="/password"`,
		`name="csrf"`,
		`name="current"`,
		`autocomplete="current-password"`,
		`name="password"`,
		`name="repeat"`,
		`autocomplete="new-password"`,
		"required",
		`minlength="12"`,
		"Change password",
		`<a href="/password">Password</a>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("GET /password: the page does not contain %q", want)
		}
	}
}

func TestPasswordPostNeedsCSRF(t *testing.T) {
	fx := newAuthFixture(t)
	fx.acceptOnlyTestPassword()
	cookie := fx.login(t)
	passwordPageAndCSRF(t, fx, cookie)

	forms := []struct {
		name string
		form url.Values
	}{
		{"no csrf field", url.Values{
			"current":  {testPassword},
			"password": {newPasswordSecond},
			"repeat":   {newPasswordSecond},
		}},
		{"wrong csrf", url.Values{
			"csrf":     {"not-the-token"},
			"current":  {testPassword},
			"password": {newPasswordSecond},
			"repeat":   {newPasswordSecond},
		}},
	}
	for _, tc := range forms {
		rec := fx.send(authRequest{
			method: http.MethodPost,
			path:   "/password",
			form:   tc.form,
			cookie: cookie,
		})
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST /password with %s: status %d, want 403", tc.name, rec.Code)
		}
	}

	stored, err := fx.store.AdminHash()
	if err != nil {
		t.Fatalf("AdminHash: %v", err)
	}
	if stored != testAdminHash {
		t.Error("a POST /password refused for missing CSRF changed the stored hash")
	}
}

func TestChangePassword(t *testing.T) {
	fx := newAuthFixture(t)
	fx.acceptOnlyTestPassword()
	cookie := fx.login(t)
	_, token := passwordPageAndCSRF(t, fx, cookie)

	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/password",
		form: url.Values{
			"csrf":     {token},
			"current":  {testPassword},
			"password": {newPasswordSecond},
			"repeat":   {newPasswordSecond},
		},
		cookie: cookie,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /password with the right current password: status %d, want 200", rec.Code)
	}
	html := body(t, rec)
	if !strings.Contains(html, "Password changed.") {
		t.Error("POST /password: the page does not show the notice")
	}
	if !strings.Contains(html, `<p class="notice" role="status">`) {
		t.Error("POST /password: the notice is not a status paragraph")
	}

	stored, err := fx.store.AdminHash()
	if err != nil {
		t.Fatalf("AdminHash after the change: %v", err)
	}
	if stored == testAdminHash {
		t.Fatal("POST /password left the stored hash unchanged")
	}
	if got := passwordHashPrefix(stored); got != "pbkdf2-sha256$1000$" {
		t.Errorf("change stored prefix %q, want pbkdf2-sha256$1000$", got)
	}
	if !CheckPassword(stored, newPasswordSecond) {
		t.Error("CheckPassword says the stored hash does not match the new password")
	}

	// Exactly one set-password audit row, the accepted change.
	rows := adminRowsWithTool(t, fx.store, "set-password")
	if len(rows) != 1 {
		t.Fatalf("the audit holds %d set-password rows after one change, want 1", len(rows))
	}
	row := rows[0]
	if row.Kind != "admin" {
		t.Errorf("the change audit row's kind is not %q", "admin")
	}
	if row.Agent != "admin" {
		t.Errorf("the change audit row's agent is not %q", "admin")
	}
	if row.Outcome != "ok" {
		t.Errorf("the change audit row's outcome is not %q", "ok")
	}

	// The owner stays logged in: the same session cookie still opens a page.
	if page := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: cookie}); page.Code != http.StatusOK {
		t.Errorf("GET / with the session after the change: status %d, want 200", page.Code)
	}

	// The old password no longer logs in and the new one does. The check is
	// stubbed to compare against the stored hash so the test does not derive
	// two more PBKDF2 keys.
	fx.d.SetPasswordCheck(func(hash, password string) bool {
		return hash == stored && password == newPasswordSecond
	})
	rec = fx.send(authRequest{
		method: http.MethodPost,
		path:   "/login",
		form:   url.Values{"password": {testPassword}},
	})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("POST /login with the old password after the change: status %d, want 401", rec.Code)
	}
	rec = fx.send(authRequest{
		method: http.MethodPost,
		path:   "/login",
		form:   url.Values{"password": {newPasswordSecond}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Errorf("POST /login with the new password after the change: status %d, want 303", rec.Code)
	}
}

func TestChangePasswordEndsOtherSessions(t *testing.T) {
	fx := newAuthFixture(t)
	fx.acceptOnlyTestPassword()
	first := fx.login(t)
	second := fx.login(t)
	if first == second {
		t.Fatal("two logins returned the same session id")
	}

	_, token := passwordPageAndCSRF(t, fx, first)
	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/password",
		form: url.Values{
			"csrf":     {token},
			"current":  {testPassword},
			"password": {newPasswordSecond},
			"repeat":   {newPasswordSecond},
		},
		cookie: first,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /password: status %d, want 200", rec.Code)
	}

	if n := fx.d.SessionCount(); n != 1 {
		t.Errorf("the dashboard keeps %d sessions after a password change, want 1", n)
	}
	if page := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: first}); page.Code != http.StatusOK {
		t.Errorf("GET / with the session that changed the password: status %d, want 200", page.Code)
	}
	rec = fx.send(authRequest{method: http.MethodGet, path: "/", cookie: second})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET / with another session after the password change: status %d, want 303", rec.Code)
	}
	if loc := rec.Result().Header.Get("Location"); loc != "/login" {
		t.Errorf("GET / with the ended session: Location %q, want /login", loc)
	}
}

func TestChangePasswordWrongCurrent(t *testing.T) {
	fx := newAuthFixture(t)
	fx.acceptOnlyTestPassword()
	cookie := fx.login(t)
	_, token := passwordPageAndCSRF(t, fx, cookie)

	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/password",
		form: url.Values{
			"csrf":     {token},
			"current":  {testPassword + "x"},
			"password": {newPasswordSecond},
			"repeat":   {newPasswordSecond},
		},
		cookie: cookie,
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("POST /password with a wrong current password: status %d, want 401", rec.Code)
	}
	if html := body(t, rec); !strings.Contains(html, "Wrong current password") {
		t.Error("POST /password with a wrong current password: the page does not say so")
	}

	stored, err := fx.store.AdminHash()
	if err != nil {
		t.Fatalf("AdminHash: %v", err)
	}
	if stored != testAdminHash {
		t.Error("POST /password with a wrong current password changed the stored hash")
	}

	rows := adminRowsWithTool(t, fx.store, "set-password")
	if len(rows) != 1 {
		t.Fatalf("the audit holds %d set-password rows after one wrong current password, want 1", len(rows))
	}
	row := rows[0]
	if row.Kind != "admin" {
		t.Errorf("the refused change audit row's kind is not %q", "admin")
	}
	if row.Agent != "admin" {
		t.Errorf("the refused change audit row's agent is not %q", "admin")
	}
	if row.Outcome != "denied" {
		t.Errorf("the refused change audit row's outcome is not %q", "denied")
	}
}

func TestChangePasswordThrottled(t *testing.T) {
	fx := newAuthFixture(t)
	fx.acceptOnlyTestPassword()
	cookie := fx.login(t)
	_, token := passwordPageAndCSRF(t, fx, cookie)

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
	form := url.Values{
		"csrf":     {token},
		"current":  {"not the current password"},
		"password": {newPasswordSecond},
		"repeat":   {newPasswordSecond},
	}
	for i := 1; i <= throttleLimit; i++ {
		rec := fx.send(authRequest{method: http.MethodPost, path: "/password", form: form, cookie: cookie})
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong current password attempt %d: status %d, want 401", i, rec.Code)
		}
	}
	if got := checked(); got != throttleLimit {
		t.Fatalf("%d password checks happened for %d wrong attempts, want %d", got, throttleLimit, throttleLimit)
	}

	rec := fx.send(authRequest{method: http.MethodPost, path: "/password", form: form, cookie: cookie})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the throttled change password attempt: status %d, want 429", rec.Code)
	}
	if html := body(t, rec); !strings.Contains(html, tooManyText) {
		t.Error("the throttled page does not carry the throttle sentence")
	}
	if got := checked(); got != throttleLimit {
		t.Errorf("the throttled attempt checked the password: %d checks, want %d", got, throttleLimit)
	}
	rows := adminRowsWithTool(t, fx.store, "set-password")
	if len(rows) != throttleLimit {
		t.Errorf("the audit holds %d set-password rows, want %d: a throttled attempt writes none", len(rows), throttleLimit)
	}
}

func TestChangePasswordMismatch(t *testing.T) {
	fx := newAuthFixture(t)
	fx.acceptOnlyTestPassword()
	cookie := fx.login(t)
	_, token := passwordPageAndCSRF(t, fx, cookie)

	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/password",
		form: url.Values{
			"csrf":     {token},
			"current":  {testPassword},
			"password": {newPasswordSecond},
			"repeat":   {newPasswordSecond + "x"},
		},
		cookie: cookie,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /password with mismatched new passwords: status %d, want 400", rec.Code)
	}
	if html := body(t, rec); !strings.Contains(html, "The passwords do not match") {
		t.Error("POST /password with mismatched new passwords: the page does not say so")
	}
	stored, err := fx.store.AdminHash()
	if err != nil {
		t.Fatalf("AdminHash: %v", err)
	}
	if stored != testAdminHash {
		t.Error("POST /password with mismatched new passwords changed the stored hash")
	}
}

func TestChangePasswordShort(t *testing.T) {
	fx := newAuthFixture(t)
	fx.acceptOnlyTestPassword()
	cookie := fx.login(t)
	_, token := passwordPageAndCSRF(t, fx, cookie)

	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/password",
		form: url.Values{
			"csrf":     {token},
			"current":  {testPassword},
			"password": {"short"},
			"repeat":   {"short"},
		},
		cookie: cookie,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /password with a short new password: status %d, want 400", rec.Code)
	}
	if html := body(t, rec); !strings.Contains(html, "The password must be at least 12 characters") {
		t.Error("POST /password with a short new password: the page does not give the length sentence")
	}
	stored, err := fx.store.AdminHash()
	if err != nil {
		t.Fatalf("AdminHash: %v", err)
	}
	if stored != testAdminHash {
		t.Error("POST /password with a short new password changed the stored hash")
	}
}

func TestPagesNeverEchoPasswords(t *testing.T) {
	// Two failing POSTs of the setup page.
	setupFx := newSetupFixture(t)
	setupCases := []struct {
		name string
		form url.Values
		want int
	}{
		{"setup mismatch", url.Values{
			"password": {"echo-mismatch-one-1"},
			"repeat":   {"echo-mismatch-two-2"},
		}, http.StatusBadRequest},
		{"setup short", url.Values{
			"password": {"echo-short"},
			"repeat":   {"echo-short"},
		}, http.StatusBadRequest},
	}
	for _, tc := range setupCases {
		rec := setupFx.send(authRequest{method: http.MethodPost, path: "/setup", form: tc.form})
		if rec.Code != tc.want {
			t.Errorf("%s: status %d, want %d", tc.name, rec.Code, tc.want)
		}
		page := body(t, rec)
		for _, field := range []string{"password", "repeat"} {
			if strings.Contains(page, tc.form.Get(field)) {
				t.Errorf("%s: the response body echoes the submitted password", tc.name)
			}
		}
	}

	// Three failing POSTs of the change-password page.
	fx := newAuthFixture(t)
	fx.acceptOnlyTestPassword()
	cookie := fx.login(t)
	_, token := passwordPageAndCSRF(t, fx, cookie)
	passwordCases := []struct {
		name string
		form url.Values
		want int
	}{
		{"change mismatch", url.Values{
			"csrf":     {token},
			"current":  {"echo-current-one-1"},
			"password": {"echo-new-one-1"},
			"repeat":   {"echo-new-two-2"},
		}, http.StatusBadRequest},
		{"change short", url.Values{
			"csrf":     {token},
			"current":  {"echo-current-two-2"},
			"password": {"echo-short2"},
			"repeat":   {"echo-short2"},
		}, http.StatusBadRequest},
		{"wrong current", url.Values{
			"csrf":     {token},
			"current":  {"echo-current-three-3"},
			"password": {"echo-new-three-3"},
			"repeat":   {"echo-new-three-3"},
		}, http.StatusUnauthorized},
	}
	for _, tc := range passwordCases {
		rec := fx.send(authRequest{
			method: http.MethodPost,
			path:   "/password",
			form:   tc.form,
			cookie: cookie,
		})
		if rec.Code != tc.want {
			t.Errorf("%s: status %d, want %d", tc.name, rec.Code, tc.want)
		}
		page := body(t, rec)
		for _, field := range []string{"current", "password", "repeat"} {
			if strings.Contains(page, tc.form.Get(field)) {
				t.Errorf("%s: the response body echoes a submitted password", tc.name)
			}
		}
	}
}

// actionLogout is the logout form action the layout normally renders.
const actionLogout = `action="/logout"`

// rawPost sends one POST through the whole dashboard with the dashboard's own
// Origin. It is used where a test needs a body shape authFixture.send does not
// build (JSON) or needs to choose the cookie itself.
func rawPost(d *Dashboard, path, contentType, body, cookie string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Host = testHost
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Origin", "http://"+testHost)
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: adminCookieName, Value: cookie})
	}
	rec := httptest.NewRecorder()
	d.Handler().ServeHTTP(rec, req)
	return rec
}

// TestConcurrentPasswordChanges: two sessions change the password at the same
// time. Exactly one change must win, the other session is ended and redirected
// to the login page, and the winner's session must stay alive. Without
// serialization both answered 200 and each removeOthers call deleted the
// other's session, leaving none.
func TestConcurrentPasswordChanges(t *testing.T) {
	fx := newAuthFixture(t)
	fx.acceptOnlyTestPassword()
	first := fx.login(t)
	second := fx.login(t)
	_, tokenFirst := passwordPageAndCSRF(t, fx, first)
	_, tokenSecond := passwordPageAndCSRF(t, fx, second)

	var mu sync.Mutex
	checks := 0
	both := make(chan struct{})
	fx.d.SetPasswordCheck(func(hash, password string) bool {
		mu.Lock()
		checks++
		n := checks
		mu.Unlock()
		if n == 1 {
			// Give the other change a chance to arrive; when the changes are
			// serialized it cannot, and the wait times out.
			select {
			case <-both:
			case <-time.After(300 * time.Millisecond):
			}
		} else if n == 2 {
			close(both)
		}
		return password == testPassword
	})

	form := func(token string) string {
		return url.Values{
			"csrf":     {token},
			"current":  {testPassword},
			"password": {newPasswordSecond},
			"repeat":   {newPasswordSecond},
		}.Encode()
	}
	type result struct {
		code int
		loc  string
	}
	results := make(chan result, 2)
	for _, c := range []struct{ cookie, token string }{
		{first, tokenFirst},
		{second, tokenSecond},
	} {
		go func(cookie, token string) {
			rec := rawPost(fx.d, "/password", "application/x-www-form-urlencoded", form(token), cookie)
			results <- result{code: rec.Code, loc: rec.Result().Header.Get("Location")}
		}(c.cookie, c.token)
	}
	got := []result{<-results, <-results}

	counts := map[int]int{}
	for _, r := range got {
		counts[r.code]++
		if r.code == http.StatusSeeOther && r.loc != "/login" {
			t.Errorf("the losing password change redirected to %q, want /login", r.loc)
		}
	}
	if counts[http.StatusOK] != 1 {
		t.Errorf("%d concurrent password changes returned 200, want exactly 1", counts[http.StatusOK])
	}
	if counts[http.StatusSeeOther] != 1 {
		t.Errorf("%d concurrent password changes redirected to /login, want exactly 1", counts[http.StatusSeeOther])
	}

	if n := fx.d.SessionCount(); n != 1 {
		t.Errorf("the dashboard keeps %d sessions after two concurrent password changes, want 1", n)
	}
	alive := 0
	for _, cookie := range []string{first, second} {
		if rec := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: cookie}); rec.Code == http.StatusOK {
			alive++
		}
	}
	if alive != 1 {
		t.Errorf("%d of the two sessions still open a page after the concurrent changes, want 1", alive)
	}
}

// TestLoginDuringPasswordChange: a login that read the old hash and is delayed
// before it starts its attempt must not create a session that outlives a
// successful password change. The credential mutex orders the hash read and
// session creation against the change; without it the delayed login created
// its session after removeOthers had already run.
func TestLoginDuringPasswordChange(t *testing.T) {
	loginCases := []struct {
		name     string
		wantCode int
		body     string
		ct       string
	}{
		{
			name:     "form login",
			wantCode: http.StatusSeeOther,
			body:     url.Values{"password": {testPassword}}.Encode(),
			ct:       "application/x-www-form-urlencoded",
		},
		{
			name:     "api login",
			wantCode: http.StatusOK,
			body:     `{"password":"` + testPassword + `"}`,
			ct:       "application/json",
		},
	}
	for _, tc := range loginCases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newAuthFixture(t)
			fx.acceptOnlyTestPassword()
			changer := fx.login(t)
			_, token := passwordPageAndCSRF(t, fx, changer)

			loginPaused := make(chan struct{})
			releaseLogin := make(chan struct{})
			var once sync.Once
			fx.d.SetAfterHashRead(func() {
				once.Do(func() { close(loginPaused) })
				<-releaseLogin
			})

			// The change's password check runs only if the change got past
			// the credential gate while the login is paused after the hash
			// read. It is the signal that the two paths interleaved.
			changeCheck := make(chan struct{})
			var checkMu sync.Mutex
			checks := 0
			fx.d.SetPasswordCheck(func(hash, password string) bool {
				checkMu.Lock()
				checks++
				n := checks
				checkMu.Unlock()
				if n == 1 {
					close(changeCheck)
				}
				return password == testPassword
			})

			loginPath := "/login"
			if tc.ct == "application/json" {
				loginPath = "/api/login"
			}
			loginDone := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				loginDone <- rawPost(fx.d, loginPath, tc.ct, tc.body, "")
			}()
			select {
			case <-loginPaused:
			case <-time.After(2 * time.Second):
				t.Fatal("the login did not finish reading the stored hash")
			}

			changeForm := url.Values{
				"csrf":     {token},
				"current":  {testPassword},
				"password": {newPasswordSecond},
				"repeat":   {newPasswordSecond},
			}.Encode()
			changeDone := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				changeDone <- rawPost(fx.d, "/password", "application/x-www-form-urlencoded", changeForm, changer)
			}()

			var changeRec *httptest.ResponseRecorder
			select {
			case <-changeCheck:
				// The change ran while the login was paused after reading the
				// old hash: let the change finish first, then the login, and
				// see whether the login's session survives.
				changeRec = <-changeDone
			case <-time.After(300 * time.Millisecond):
				// The change is waiting for the credential mutex; release the
				// login so both can finish in order.
			}
			close(releaseLogin)
			loginRec := <-loginDone
			if changeRec == nil {
				changeRec = <-changeDone
			}

			if loginRec.Code != tc.wantCode {
				t.Fatalf("the delayed login answered %d, want %d", loginRec.Code, tc.wantCode)
			}
			if changeRec.Code != http.StatusOK {
				t.Fatalf("the password change answered %d, want 200", changeRec.Code)
			}
			c, ok := cookieNamed(loginRec, adminCookieName)
			if !ok {
				t.Fatal("the delayed login set no session cookie")
			}
			rec := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: c.Value})
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("GET / with the delayed login's session after the change: status %d, want 303", rec.Code)
			}
			if loc := rec.Result().Header.Get("Location"); loc != "/login" {
				t.Errorf("GET / with the delayed login's ended session: Location %q, want /login", loc)
			}
			if rec := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: changer}); rec.Code != http.StatusOK {
				t.Errorf("GET / with the changing session: status %d, want 200", rec.Code)
			}
		})
	}
}

package dashboard

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/store"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
	"github.com/EmpiresHQ/tara-broker/testutil/fakeportal"
)

// TestSetupCreatesWrappedKey: setting the first password creates the wrapped
// data key and its marker in the same transaction and unlocks the broker.
func TestSetupCreatesWrappedKey(t *testing.T) {
	fx := newSetupFixture(t)
	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/setup",
		form:   url.Values{"password": {newSetupPassword}, "repeat": {newSetupPassword}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /setup: status %d, want 303", rec.Code)
	}
	initialized, err := fx.store.KeyInitialized()
	if err != nil || !initialized {
		t.Fatalf("KeyInitialized after setup = %v, %v; want true", initialized, err)
	}
	if fx.d.lock.Locked() {
		t.Fatal("setup left the broker locked")
	}
	if fx.d.lock.KeyStatus() != store.KeyStatusReady {
		t.Fatalf("key status after setup = %q, want ready", fx.d.lock.KeyStatus())
	}
}

// TestRecoveryPreviousPassword: after a reset the new password logs in, the
// broker stays locked, the page offers recovery, and the previous password
// re-wraps the same key without losing data.
func TestRecoveryPreviousPassword(t *testing.T) {
	fx := newAuthFixtureCheckingPasswords(t)
	fx.login(t)
	sealed, err := fx.d.localKeys.Encrypt([]byte("synthetic session"), "session:health")
	if err != nil {
		t.Fatalf("Encrypt before reset: %v", err)
	}
	newHash, err := hashPassword(newPasswordSecond, testPasswordIterations)
	if err != nil {
		t.Fatalf("hashPassword: %v", err)
	}
	// Simulate admin set-password without the old password: the hash changes
	// and the old wrapped key stays.
	if err := fx.store.SetAdminHash(newHash, fx.clock.Now().Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash reset: %v", err)
	}

	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/login",
		form:   url.Values{"password": {newPasswordSecond}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /login after reset: status %d, want 303", rec.Code)
	}
	recCookie, ok := cookieNamed(rec, adminCookieName)
	if !ok {
		t.Fatal("POST /login after reset set no session cookie")
	}
	if !fx.d.lock.Locked() {
		t.Fatal("login after reset unlocked the broker")
	}
	page := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: recCookie.Value})
	if page.Code != http.StatusOK {
		t.Fatalf("GET / after reset: status %d, want 200", page.Code)
	}
	html := body(t, page)
	for _, want := range []string{
		store.LockedMessage,
		`action="/recovery/previous"`,
		`action="/recovery/new-key"`,
		"Creating a new data key replaces the old wrapped key.",
		"Even if you later remember the previous password, the broker can no longer read what was encrypted with the old key.",
		"Try the previous password first",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("locked recovery page does not contain %q", want)
		}
	}
	if replacement, checkbox := strings.Index(html, "replaces the old wrapped key"), strings.Index(html, `name="confirm"`); replacement < 0 || checkbox < 0 || replacement > checkbox {
		t.Error("the replacement warning is not before the confirmation checkbox")
	}
	m := csrfField.FindStringSubmatch(html)
	if m == nil || m[1] == "" {
		t.Fatal("the locked page carries no CSRF token")
	}
	csrf := m[1]
	// The new-key form needs an explicit confirmation; the current password is
	// valid, so a 400 can only come from the missing confirmation.
	bad := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/recovery/new-key",
		form:   url.Values{"csrf": {csrf}, "current": {newPasswordSecond}},
		cookie: recCookie.Value,
	})
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("POST /recovery/new-key without confirmation: status %d, want 400", bad.Code)
	}
	if !fx.d.lock.Locked() {
		t.Fatal("a refused new-key recovery unlocked the broker")
	}

	rec = fx.send(authRequest{
		method: http.MethodPost,
		path:   "/recovery/previous",
		form:   url.Values{"csrf": {csrf}, "current": {newPasswordSecond}, "password": {testPassword}},
		cookie: recCookie.Value,
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /recovery/previous: status %d, want 303", rec.Code)
	}
	if fx.d.lock.Locked() {
		t.Fatal("recovery with the previous password left the broker locked")
	}
	plain, err := fx.d.localKeys.Decrypt(sealed, "session:health")
	if err != nil || string(plain) != "synthetic session" {
		t.Fatalf("Decrypt after rewrap = %q, %v", plain, err)
	}
	// The new password still logs in after the previous-password recovery.
	rec = fx.send(authRequest{
		method: http.MethodPost,
		path:   "/login",
		form:   url.Values{"password": {newPasswordSecond}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /login after rewrap: status %d, want 303", rec.Code)
	}
}

// TestRecoveryNewKeyWithoutConfirmationLeavesWrapper: a new-key recovery without
// the explicit confirmation is refused and leaves the stored wrapper unchanged.
func TestRecoveryNewKeyWithoutConfirmationLeavesWrapper(t *testing.T) {
	dir := newWrappedRecoveryStore(t)
	fx := openRecoveryFixtureAt(t, dir)
	newHash, err := hashPassword(newPasswordSecond, testPasswordIterations)
	if err != nil {
		t.Fatalf("hashPassword: %v", err)
	}
	if err := fx.store.SetAdminHash(newHash, fx.clock.Now().Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash reset: %v", err)
	}
	if err := fx.store.Close(); err != nil {
		t.Fatalf("Close before wrapper check: %v", err)
	}
	before := rawDashboardWrapper(t, dir)

	fx = openRecoveryFixtureAt(t, dir)
	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/login",
		form:   url.Values{"password": {newPasswordSecond}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /login after reset: status %d, want 303", rec.Code)
	}
	recCookie, ok := cookieNamed(rec, adminCookieName)
	if !ok {
		t.Fatal("POST /login after reset set no session cookie")
	}
	page := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: recCookie.Value})
	if page.Code != http.StatusOK {
		t.Fatalf("GET / after reset: status %d, want 200", page.Code)
	}
	csrf := csrfOf(t, page)
	bad := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/recovery/new-key",
		form:   url.Values{"csrf": {csrf}, "current": {newPasswordSecond}},
		cookie: recCookie.Value,
	})
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("POST /recovery/new-key without confirmation: status %d, want 400", bad.Code)
	}
	if !fx.d.lock.Locked() {
		t.Fatal("a refused new-key recovery unlocked the broker")
	}
	if err := fx.store.Close(); err != nil {
		t.Fatalf("Close after wrapper check: %v", err)
	}
	if after := rawDashboardWrapper(t, dir); !bytes.Equal(before, after) {
		t.Fatal("a refused new-key recovery changed the stored wrapper")
	}
}

// TestRecoveryNewKeyAfterReset: the owner can explicitly create a new key with
// session, CSRF and confirmation; it unlocks and deletes nothing.
func TestRecoveryNewKeyAfterReset(t *testing.T) {
	fx := newAuthFixtureCheckingPasswords(t)
	fx.login(t)
	oldSealed, err := fx.d.localKeys.Encrypt([]byte("synthetic old row"), "session:health")
	if err != nil {
		t.Fatalf("Encrypt before reset: %v", err)
	}
	newHash, err := hashPassword(newPasswordSecond, testPasswordIterations)
	if err != nil {
		t.Fatalf("hashPassword: %v", err)
	}
	if err := fx.store.SetAdminHash(newHash, fx.clock.Now().Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash reset: %v", err)
	}
	rec := fx.send(authRequest{
		method: http.MethodPost,
		path:   "/login",
		form:   url.Values{"password": {newPasswordSecond}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /login after reset: status %d, want 303", rec.Code)
	}
	c, _ := cookieNamed(rec, adminCookieName)
	page := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: c.Value})
	pageHTML := body(t, page)
	csrfMatch := csrfField.FindStringSubmatch(pageHTML)
	if csrfMatch == nil {
		t.Fatal("the locked page carries no CSRF token")
	}
	csrf := csrfMatch[1]

	rec = fx.send(authRequest{
		method: http.MethodPost,
		path:   "/recovery/new-key",
		form:   url.Values{"csrf": {csrf}, "current": {newPasswordSecond}, "confirm": {"yes"}},
		cookie: c.Value,
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /recovery/new-key: status %d, want 303", rec.Code)
	}
	if fx.d.lock.Locked() {
		t.Fatal("new key recovery left the broker locked")
	}
	if _, err := fx.d.localKeys.Decrypt(oldSealed, "session:health"); err == nil {
		t.Fatal("the new key decrypted a value from the old key")
	}
	// The store still has its other rows; creating a key deleted nothing.
	if _, err := fx.store.AdminHash(); err != nil {
		t.Fatalf("AdminHash after new key: %v", err)
	}
}

// TestRecoveryNeedsAdminSessionAndCSRF: recovery actions are owner-only and
// refuse a request without a session or with a missing or wrong CSRF token.
func TestRecoveryNeedsAdminSessionAndCSRF(t *testing.T) {
	fx := newAuthFixtureCheckingPasswords(t)
	fx.login(t)
	newHash, err := hashPassword(newPasswordSecond, testPasswordIterations)
	if err != nil {
		t.Fatalf("hashPassword: %v", err)
	}
	if err := fx.store.SetAdminHash(newHash, fx.clock.Now().Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash: %v", err)
	}
	rec := fx.send(authRequest{method: http.MethodPost, path: "/recovery/previous",
		form: url.Values{"password": {testPassword}}})
	if rec.Code != http.StatusSeeOther || rec.Result().Header.Get("Location") != "/login" {
		t.Fatalf("recovery without a session: status %d location %q, want login redirect",
			rec.Code, rec.Result().Header.Get("Location"))
	}

	rec = fx.send(authRequest{
		method: http.MethodPost, path: "/login",
		form: url.Values{"password": {newPasswordSecond}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /login after reset: status %d, want 303", rec.Code)
	}
	cookie, ok := cookieNamed(rec, adminCookieName)
	if !ok {
		t.Fatal("POST /login after reset set no session cookie")
	}
	if !fx.d.lock.Locked() {
		t.Fatal("login after reset unlocked the broker")
	}
	for _, route := range []struct {
		path string
		form url.Values
	}{
		{"/recovery/previous", url.Values{"current": {newPasswordSecond}, "password": {testPassword}}},
		{"/recovery/new-key", url.Values{"current": {newPasswordSecond}, "confirm": {"yes"}}},
	} {
		for _, token := range []struct{ name, value string }{{"missing", ""}, {"wrong", "synthetic-wrong-csrf"}} {
			form := url.Values{}
			for key, values := range route.form {
				form[key] = append([]string(nil), values...)
			}
			if token.value == "" {
				form.Del("csrf")
			} else {
				form.Set("csrf", token.value)
			}
			rec := fx.send(authRequest{
				method: http.MethodPost, path: route.path,
				form: form, cookie: cookie.Value,
			})
			if rec.Code != http.StatusForbidden {
				t.Errorf("POST %s with %s CSRF token: status %d, want 403",
					route.path, token.name, rec.Code)
			}
			if !fx.d.lock.Locked() {
				t.Fatalf("POST %s with %s CSRF token unlocked the broker", route.path, token.name)
			}
		}
	}
}

// TestNoPasswordOrKeyInLogsAudit: no login, setup or password change writes
// the password into the database file, the audit rows or the daemon log.
func TestNoPasswordOrKeyInLogsAudit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	broker := taratest.NewFakeBroker()
	clock := fakeportal.NewFakeClock(testStart)
	var logs bytes.Buffer
	d, err := New(Options{
		Broker:             broker,
		Store:              s,
		Clock:              clock,
		Hosts:              []string{testHost},
		Logger:             slog.New(slog.NewTextHandler(&logs, nil)),
		PasswordIterations: testPasswordIterations,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	fx := &authFixture{d: d, store: s, clock: clock, broker: broker}
	first := "synthetic first password"
	second := "synthetic second password"
	rec := fx.send(authRequest{
		method: http.MethodPost, path: "/setup",
		form: url.Values{"password": {first}, "repeat": {first}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /setup: status %d, want 303", rec.Code)
	}
	c, _ := cookieNamed(rec, adminCookieName)
	page := fx.send(authRequest{method: http.MethodGet, path: "/password", cookie: c.Value})
	csrf := csrfOf(t, page)
	rec = fx.send(authRequest{
		method: http.MethodPost, path: "/password", cookie: c.Value,
		form: url.Values{
			"csrf": {csrf}, "current": {first}, "password": {second}, "repeat": {second},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /password: status %d, want 200", rec.Code)
	}
	if s.Close() != nil {
		t.Fatal("closing store")
	}
	db, err := os.ReadFile(filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("reading broker.db: %v", err)
	}
	rows, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopening store: %v", err)
	}
	defer rows.Close()
	audit, err := rows.AuditList(0, 100)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	check := func(name string, data []byte) {
		t.Helper()
		for _, secret := range []string{first, second} {
			if bytes.Contains(data, []byte(secret)) {
				t.Errorf("%s contains a password", name)
			}
		}
	}
	check("broker.db", db)
	check("daemon logs", logs.Bytes())
	for i, row := range audit {
		check("audit row", []byte(row.Agent+row.Service+row.Tool+row.RequestedActor+row.VerifiedActor+row.Outcome))
		_ = i
	}
	if strings.Contains(logs.String(), second) || strings.Contains(logs.String(), first) {
		t.Fatal("the log contains a password")
	}
}

func rawDashboardSQL(t *testing.T, dir, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("opening raw database: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("raw statement: %v", err)
	}
}

func rawDashboardWrapper(t *testing.T, dir string) []byte {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "broker.db"))
	if err != nil {
		t.Fatalf("opening raw database: %v", err)
	}
	defer db.Close()
	var wrapped []byte
	if err := db.QueryRow(`SELECT wrapped FROM data_key WHERE id = 1`).Scan(&wrapped); err != nil {
		t.Fatalf("reading wrapped key: %v", err)
	}
	return append([]byte(nil), wrapped...)
}

func newWrappedRecoveryStore(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	s, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	hash, err := hashPassword(testPassword, testPasswordIterations)
	if err != nil {
		t.Fatalf("hashPassword: %v", err)
	}
	inserted, err := s.InitAdminHashWithKey(hash, testPassword, testPasswordIterations, testStart.Unix(), nil)
	if err != nil || !inserted {
		t.Fatalf("InitAdminHashWithKey = %v, %v", inserted, err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return dir
}

func openRecoveryFixtureAt(t *testing.T, dir string) *authFixture {
	t.Helper()
	s, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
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
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return &authFixture{d: d, store: s, clock: clock, broker: broker}
}

// newMissingWrapperFixture creates an initialized store whose wrapper row is
// gone (the marker stays), so login lands in the locked missing-key recovery.
func newMissingWrapperFixture(t *testing.T) (*authFixture, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	s, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	hash, err := hashPassword(testPassword, testPasswordIterations)
	if err != nil {
		t.Fatalf("hashPassword: %v", err)
	}
	inserted, err := s.InitAdminHashWithKey(hash, testPassword, testPasswordIterations, testStart.Unix(), nil)
	if err != nil || !inserted {
		t.Fatalf("InitAdminHashWithKey = %v, %v", inserted, err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	rawDashboardSQL(t, dir, `DELETE FROM data_key`)

	s2, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	broker := taratest.NewFakeBroker()
	clock := fakeportal.NewFakeClock(testStart)
	d, err := New(Options{
		Broker:             broker,
		Store:              s2,
		Clock:              clock,
		Hosts:              []string{testHost},
		PasswordIterations: testPasswordIterations,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = s2.Close() })
	return &authFixture{d: d, store: s2, clock: clock, broker: broker}, dir
}

// TestPasswordChangeWhileLockedRecoveryUsesNewPassword: changing the password
// on the locked missing-wrapper state updates the password the later new-key
// recovery wraps with, so a restart unlocks with the new password.
func TestPasswordChangeWhileLockedRecoveryUsesNewPassword(t *testing.T) {
	fx, dir := newMissingWrapperFixture(t)
	rec := fx.send(authRequest{
		method: http.MethodPost, path: "/login",
		form: url.Values{"password": {testPassword}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /login: status %d, want 303", rec.Code)
	}
	cookie, _ := cookieNamed(rec, adminCookieName)
	if !fx.d.lock.Locked() {
		t.Fatal("login to the missing-wrapper store was not locked")
	}
	page := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: cookie.Value})
	html := body(t, page)
	m := csrfField.FindStringSubmatch(html)
	if m == nil {
		t.Fatal("locked page carries no CSRF token")
	}
	csrf := m[1]
	rec = fx.send(authRequest{
		method: http.MethodPost, path: "/password", cookie: cookie.Value,
		form: url.Values{
			"csrf": {csrf}, "current": {testPassword},
			"password": {newPasswordSecond}, "repeat": {newPasswordSecond},
		},
	})
	if rec.Code != http.StatusOK || !strings.Contains(body(t, rec), "Password changed.") {
		t.Fatalf("POST /password while locked: status %d, want 200 with notice", rec.Code)
	}
	if !fx.d.lock.Locked() {
		t.Fatal("the missing-wrapper password change unlocked the broker")
	}
	page = fx.send(authRequest{method: http.MethodGet, path: "/", cookie: cookie.Value})
	html = body(t, page)
	m = csrfField.FindStringSubmatch(html)
	if m == nil {
		t.Fatal("locked page after password change carries no CSRF token")
	}
	rec = fx.send(authRequest{
		method: http.MethodPost, path: "/recovery/new-key", cookie: cookie.Value,
		form: url.Values{"csrf": {m[1]}, "current": {newPasswordSecond}, "confirm": {"yes"}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /recovery/new-key after password change: status %d, want 303", rec.Code)
	}
	if fx.d.lock.Locked() {
		t.Fatal("new key recovery after the password change left the broker locked")
	}

	// Restart: the new password opens the key created by the recovery.
	if err := fx.store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	s3, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen after recovery: %v", err)
	}
	defer s3.Close()
	clock3 := fakeportal.NewFakeClock(testStart)
	broker3 := taratest.NewFakeBroker()
	d3, err := New(Options{
		Broker:             broker3,
		Store:              s3,
		Clock:              clock3,
		Hosts:              []string{testHost},
		PasswordIterations: testPasswordIterations,
	})
	if err != nil {
		t.Fatalf("New after restart: %v", err)
	}
	fx3 := &authFixture{d: d3, store: s3, clock: clock3, broker: broker3}
	rec = fx3.send(authRequest{
		method: http.MethodPost, path: "/login",
		form: url.Values{"password": {newPasswordSecond}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /login after restart with the new password: status %d, want 303", rec.Code)
	}
	if fx3.d.lock.Locked() {
		t.Fatal("the new password did not unlock the broker after a restart")
	}
}

type unverifiedUnlocker struct{}

func (unverifiedUnlocker) Unlock(string) store.UnlockResult {
	return store.UnlockResult{Status: store.UnlockRecoveryNeeded, At: testStart}
}

func (unverifiedUnlocker) VerifyPassword(string) store.UnlockResult {
	return store.UnlockResult{Status: store.UnlockRecoveryNeeded, At: testStart}
}

func (unverifiedUnlocker) Locked() bool               { return true }
func (unverifiedUnlocker) KeyStatus() store.KeyStatus { return store.KeyStatusReady }
func (unverifiedUnlocker) RewrapWithPreviousPassword(string, string) error {
	return errors.New("not available")
}
func (unverifiedUnlocker) CreateNewKey(string) error { return errors.New("not available") }

// TestUnverifiedRecoveryDoesNotLogIn: a RecoveryNeeded result without a
// verified password is an internal failure, never an authenticated session.
func TestUnverifiedRecoveryDoesNotLogIn(t *testing.T) {
	s := openStore(t)
	if err := s.SetAdminHash(testAdminHash, testStart.Unix(), nil); err != nil {
		t.Fatalf("SetAdminHash: %v", err)
	}
	broker := taratest.NewFakeBroker()
	clock := fakeportal.NewFakeClock(testStart)
	d, err := New(Options{
		Broker:             broker,
		Store:              s,
		Clock:              clock,
		Hosts:              []string{testHost},
		PasswordIterations: testPasswordIterations,
		Lock:               unverifiedUnlocker{},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	fx := &authFixture{d: d, store: s, clock: clock, broker: broker}
	rec := fx.send(authRequest{
		method: http.MethodPost, path: "/login",
		form: url.Values{"password": {testPassword}},
	})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST /login with an unverified recovery = %d, want 503", rec.Code)
	}
	if _, ok := cookieNamed(rec, adminCookieName); ok {
		t.Fatal("an unverified recovery set a session cookie")
	}
	if n := d.SessionCount(); n != 0 {
		t.Fatalf("dashboard keeps %d sessions after an unverified recovery, want 0", n)
	}
	if rows := auditRows(t, s); len(rows) != 0 {
		t.Fatalf("an unverified recovery wrote %d audit rows, want 0", len(rows))
	}
	rec = rawPost(d, "/api/login", "application/json", `{"password":"`+testPassword+`"}`, "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST /api/login with an unverified recovery = %d, want 503", rec.Code)
	}
	if n := d.SessionCount(); n != 0 {
		t.Fatalf("dashboard keeps %d sessions after an unverified API recovery, want 0", n)
	}
}

// TestTwoLockedSessionsOneLogoutKeepsTheOtherRecovery: logging out one locked
// recovery session does not clear the other session's recovery password.
func TestTwoLockedSessionsOneLogoutKeepsTheOtherRecovery(t *testing.T) {
	fx, _ := newMissingWrapperFixture(t)
	login := func() string {
		t.Helper()
		rec := fx.send(authRequest{
			method: http.MethodPost, path: "/login",
			form: url.Values{"password": {testPassword}},
		})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("POST /login: status %d, want 303", rec.Code)
		}
		c, ok := cookieNamed(rec, adminCookieName)
		if !ok {
			t.Fatal("login set no session cookie")
		}
		return c.Value
	}
	first, second := login(), login()
	if first == second {
		t.Fatal("two logins returned the same session")
	}
	page := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: first})
	m := csrfField.FindStringSubmatch(body(t, page))
	if m == nil {
		t.Fatal("first locked page carries no CSRF token")
	}
	rec := fx.send(authRequest{
		method: http.MethodPost, path: "/logout", cookie: first,
		form: url.Values{"csrf": {m[1]}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /logout: status %d, want 303", rec.Code)
	}
	page = fx.send(authRequest{method: http.MethodGet, path: "/", cookie: second})
	html := body(t, page)
	m = csrfField.FindStringSubmatch(html)
	if m == nil {
		t.Fatal("second locked page carries no CSRF token")
	}
	rec = fx.send(authRequest{
		method: http.MethodPost, path: "/recovery/new-key", cookie: second,
		form: url.Values{"csrf": {m[1]}, "current": {testPassword}, "confirm": {"yes"}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /recovery/new-key from the other session: status %d, want 303", rec.Code)
	}
	if fx.d.lock.Locked() {
		t.Fatal("the other session could not recover after the first logged out")
	}
}

type setupFailUnlocker struct {
	*store.Keyring
	fail bool
}

func (u *setupFailUnlocker) Unlock(password string) store.UnlockResult {
	res := u.Keyring.Unlock(password)
	if res.Status == store.UnlockUnlocked && u.fail {
		u.Keyring.Lock()
		u.Keyring.SetKeyStatus(store.KeyStatusStepFailed)
		res.Status = store.UnlockRecoveryNeeded
		res.Err = errors.New("synthetic setup step failure")
	}
	return res
}

// TestSetupFailedStepRecoveryUsesCurrentPassword: setup opens a locked recovery
// session after a failed unlock step, and recovery works by confirming the
// current password on the form; no password is kept in the session.
func TestSetupFailedStepRecoveryUsesCurrentPassword(t *testing.T) {
	s := openStore(t)
	broker := taratest.NewFakeBroker()
	clock := fakeportal.NewFakeClock(testStart)
	keys := store.NewKeyring(s, clock.Now, testPasswordIterations, CheckPassword)
	lock := &setupFailUnlocker{Keyring: keys, fail: true}
	d, err := New(Options{
		Broker:             broker,
		Store:              s,
		Clock:              clock,
		Hosts:              []string{testHost},
		PasswordIterations: testPasswordIterations,
		Lock:               lock,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	fx := &authFixture{d: d, store: s, clock: clock, broker: broker}
	rec := fx.send(authRequest{
		method: http.MethodPost, path: "/setup",
		form: url.Values{"password": {newSetupPassword}, "repeat": {newSetupPassword}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /setup with a failing unlock step: status %d, want 303", rec.Code)
	}
	c, ok := cookieNamed(rec, adminCookieName)
	if !ok {
		t.Fatal("POST /setup set no session cookie")
	}
	if !d.lock.Locked() {
		t.Fatal("setup with a failed step left the broker unlocked")
	}
	page := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: c.Value})
	html := body(t, page)
	for _, want := range []string{store.LockedMessage, `name="current"`, `action="/recovery/new-key"`} {
		if !strings.Contains(html, want) {
			t.Errorf("setup recovery page does not contain %q", want)
		}
	}
	m := csrfField.FindStringSubmatch(html)
	if m == nil {
		t.Fatal("setup recovery page carries no CSRF token")
	}
	rec = fx.send(authRequest{
		method: http.MethodPost, path: "/recovery/new-key", cookie: c.Value,
		form: url.Values{"csrf": {m[1]}, "current": {newSetupPassword}, "confirm": {"yes"}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /recovery/new-key from the setup session: status %d, want 303", rec.Code)
	}
	if d.lock.Locked() {
		t.Fatal("setup recovery left the broker locked")
	}
}

// TestSecondSessionRecoveryAfterFirstCompletes: recovery has no per-session
// cached password; once one session unlocks, a second recovery request simply
// redirects to the now unlocked dashboard.
func TestSecondSessionRecoveryAfterFirstCompletes(t *testing.T) {
	fx, _ := newMissingWrapperFixture(t)
	login := func() string {
		t.Helper()
		rec := fx.send(authRequest{
			method: http.MethodPost, path: "/login",
			form: url.Values{"password": {testPassword}},
		})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("POST /login: status %d, want 303", rec.Code)
		}
		c, _ := cookieNamed(rec, adminCookieName)
		return c.Value
	}
	first, second := login(), login()
	page := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: first})
	m := csrfField.FindStringSubmatch(body(t, page))
	if m == nil {
		t.Fatal("first locked page carries no CSRF token")
	}
	rec := fx.send(authRequest{
		method: http.MethodPost, path: "/recovery/new-key", cookie: first,
		form: url.Values{"csrf": {m[1]}, "current": {testPassword}, "confirm": {"yes"}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("first recovery: status %d, want 303", rec.Code)
	}
	if fx.d.lock.Locked() {
		t.Fatal("first recovery left the broker locked")
	}
	page = fx.send(authRequest{method: http.MethodGet, path: "/", cookie: second})
	secondHTML := body(t, page)
	if strings.Contains(secondHTML, store.LockedMessage) {
		t.Fatal("the second session still shows the broker locked")
	}
	secondCSRF := csrfField.FindStringSubmatch(secondHTML)
	if secondCSRF == nil {
		t.Fatal("the second session page carries no CSRF token")
	}
	rec = fx.send(authRequest{
		method: http.MethodPost, path: "/recovery/new-key", cookie: second,
		form: url.Values{"csrf": {secondCSRF[1]}, "confirm": {"yes"}},
	})
	if rec.Code != http.StatusSeeOther || rec.Result().Header.Get("Location") != "/" {
		t.Fatalf("second recovery after unlock: status %d location %q, want redirect /",
			rec.Code, rec.Result().Header.Get("Location"))
	}
}

func secretKeyEncodings(key []byte) []string {
	return []string{
		string(key),
		hex.EncodeToString(key),
		base64.StdEncoding.EncodeToString(key),
		base64.RawStdEncoding.EncodeToString(key),
		base64.URLEncoding.EncodeToString(key),
		base64.RawURLEncoding.EncodeToString(key),
	}
}

type hookFailureSecretUnlocker struct {
	key      []byte
	password string
	leaked   string
}

func (u hookFailureSecretUnlocker) Unlock(password string) store.UnlockResult {
	if password != u.password {
		return store.UnlockResult{Status: store.UnlockWrongPassword, At: testStart}
	}
	return store.UnlockResult{
		Status: store.UnlockRecoveryNeeded, Verified: true, At: testStart,
		Err: errors.New(u.leaked),
	}
}

func (u hookFailureSecretUnlocker) VerifyPassword(password string) store.UnlockResult {
	if password != u.password {
		return store.UnlockResult{Status: store.UnlockWrongPassword, At: testStart}
	}
	return store.UnlockResult{Status: store.UnlockUnlocked, Verified: true, At: testStart}
}

func (u hookFailureSecretUnlocker) Locked() bool               { return true }
func (u hookFailureSecretUnlocker) KeyStatus() store.KeyStatus { return store.KeyStatusStepFailed }
func (u hookFailureSecretUnlocker) RewrapWithPreviousPassword(_, _ string) error {
	return errors.New(u.leaked)
}
func (u hookFailureSecretUnlocker) CreateNewKey(string) error {
	return errors.New(u.leaked)
}

// TestHookFailureLogsAndAuditHaveNoKey: a failed unlock step whose error text
// carries the key and its text encodings is never forwarded to the log or the
// audit; login and setup both log only a fixed safe description.
func TestHookFailureLogsAndAuditHaveNoKey(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	enc := secretKeyEncodings(key)
	leaked := "unlock step failed: " + strings.Join(enc, " ")

	t.Run("login", func(t *testing.T) {
		s := openStore(t)
		if err := s.SetAdminHash(testAdminHash, testStart.Unix(), nil); err != nil {
			t.Fatalf("SetAdminHash: %v", err)
		}
		broker := taratest.NewFakeBroker()
		clock := fakeportal.NewFakeClock(testStart)
		var logs bytes.Buffer
		d, err := New(Options{
			Broker:             broker,
			Store:              s,
			Clock:              clock,
			Hosts:              []string{testHost},
			Logger:             slog.New(slog.NewTextHandler(&logs, nil)),
			PasswordIterations: testPasswordIterations,
			Lock:               hookFailureSecretUnlocker{key: key, password: testPassword, leaked: leaked},
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		fx := &authFixture{d: d, store: s, clock: clock, broker: broker}
		rec := fx.send(authRequest{
			method: http.MethodPost, path: "/login",
			form: url.Values{"password": {testPassword}},
		})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("POST /login: status %d, want 303", rec.Code)
		}
		checkNoSecretInLogsAudit(t, logs.String(), s, append(enc, leaked, testPassword))
		if !strings.Contains(logs.String(), "dashboard: cannot unlock the broker") {
			t.Error("the log does not carry the fixed unlock failure description")
		}
	})

	t.Run("setup", func(t *testing.T) {
		s := openStore(t)
		broker := taratest.NewFakeBroker()
		clock := fakeportal.NewFakeClock(testStart)
		var logs bytes.Buffer
		d, err := New(Options{
			Broker:             broker,
			Store:              s,
			Clock:              clock,
			Hosts:              []string{testHost},
			Logger:             slog.New(slog.NewTextHandler(&logs, nil)),
			PasswordIterations: testPasswordIterations,
			Lock:               hookFailureSecretUnlocker{key: key, password: newSetupPassword, leaked: leaked},
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		fx := &authFixture{d: d, store: s, clock: clock, broker: broker}
		rec := fx.send(authRequest{
			method: http.MethodPost, path: "/setup",
			form: url.Values{"password": {newSetupPassword}, "repeat": {newSetupPassword}},
		})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("POST /setup: status %d, want 303", rec.Code)
		}
		checkNoSecretInLogsAudit(t, logs.String(), s, append(enc, leaked, newSetupPassword))
		if !strings.Contains(logs.String(), "dashboard: cannot unlock the new data key") {
			t.Error("the setup log does not carry the fixed unlock failure description")
		}
	})
}

func checkNoSecretInLogsAudit(t *testing.T, logs string, s *store.Store, secrets []string) {
	t.Helper()
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		if strings.Contains(logs, secret) {
			t.Fatal("the daemon log contains a secret")
		}
	}
	rows, err := s.AuditList(0, 100)
	if err != nil {
		t.Fatalf("AuditList: %v", err)
	}
	for _, row := range rows {
		text := row.Agent + row.Service + row.Tool + row.RequestedActor + row.VerifiedActor + row.Outcome
		for _, secret := range secrets {
			if secret != "" && strings.Contains(text, secret) {
				t.Fatal("an audit row contains a secret")
			}
		}
	}
}

// TestLockedDashboardRefusesServiceLogin: while the data key is missing, the
// dashboard admin session can recover but starting any new portal login is
// refused with the fixed locked message and never reaches the broker.
func TestLockedDashboardRefusesServiceLogin(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	hash, err := hashPassword(testPassword, testPasswordIterations)
	if err != nil {
		t.Fatalf("hashPassword: %v", err)
	}
	if inserted, err := s.InitAdminHashWithKey(hash, testPassword, testPasswordIterations, testStart.Unix(), nil); err != nil || !inserted {
		t.Fatalf("InitAdminHashWithKey = %v, %v", inserted, err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	rawDashboardSQL(t, dir, `DELETE FROM data_key`)
	s, err = store.Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	fake := taratest.NewFakeBroker(loginService())
	clock := fakeportal.NewFakeClock(testStart)
	d, err := New(Options{
		Broker:             fake,
		Store:              s,
		Clock:              clock,
		Hosts:              []string{testHost},
		PasswordIterations: testPasswordIterations,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	fx := &authFixture{d: d, store: s, clock: clock, broker: fake}
	rec := fx.send(authRequest{
		method: http.MethodPost, path: "/login",
		form: url.Values{"password": {testPassword}},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("POST /login on a missing wrapper: status %d, want 303", rec.Code)
	}
	cookie, ok := cookieNamed(rec, adminCookieName)
	if !ok {
		t.Fatal("POST /login set no session cookie")
	}
	page := fx.send(authRequest{method: http.MethodGet, path: "/", cookie: cookie.Value})
	html := body(t, page)
	m := csrfField.FindStringSubmatch(html)
	if m == nil {
		t.Fatal("locked page carries no CSRF token")
	}
	fake.ResetCalls()
	rec = fx.send(authRequest{
		method: http.MethodPost, path: "/services/health/login", cookie: cookie.Value,
		form: url.Values{
			"csrf": {m[1]}, "binding": {"govsso"}, "method": {string(tara.LoginSmartIDQR)},
		},
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("POST service login while locked: status %d, want 409", rec.Code)
	}
	if got := body(t, rec); strings.TrimSpace(got) != store.LockedMessage {
		t.Fatalf("locked service login answer = %q, want the fixed locked message", got)
	}
	rec = fx.send(authRequest{
		method: http.MethodPost, path: "/services/health/disable", cookie: cookie.Value,
		form: url.Values{"csrf": {m[1]}},
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("POST service disable while locked: status %d, want 409", rec.Code)
	}
	if got := body(t, rec); strings.TrimSpace(got) != store.LockedMessage {
		t.Fatalf("locked service disable answer = %q, want the fixed locked message", got)
	}
	for _, call := range fake.Calls() {
		if call.Method == "BeginLogin" || call.Method == "Disable" {
			t.Fatalf("a locked dashboard request reached the broker: %s", call.Method)
		}
	}
}

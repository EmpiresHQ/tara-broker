# E6. Dashboard

**Executor: CODER.** Package `dashboard`: the owner's web interface. Server-rendered HTML with `html/template`, one small script for the login page. No JavaScript framework, no build step, no external assets.

The dashboard reads and changes state only through `tara.Broker` and `store.Store`. It never talks to a portal. **All tests in this epic use `taratest.FakeBroker`** (EM-T1): the dashboard is developed and tested without a core and without a portal, real or fake.

Depends on: E2, EM-T1. It does not depend on E3 beyond E3-T1.

```go
package dashboard

type Options struct {
	Broker tara.Broker
	Store  *store.Store
	Clock  tara.Clock
	Hosts  []string // Host header values the dashboard answers to
	Logger *slog.Logger
}

type Dashboard struct{ /* unexported */ }

func New(opt Options) (*Dashboard, error)
func (d *Dashboard) Handler() http.Handler

// HashPassword and CheckPassword implement contracts section 10.
func HashPassword(password string) (string, error)
func CheckPassword(hash, password string) bool
```

Rules for every page and every task in this epic:

- Every response carries `Cache-Control: no-store`, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: same-origin` and `Content-Security-Policy: default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'`.
- Templates are embedded with `embed.FS` from `dashboard/templates/`. All dynamic values go through `html/template` (never `template.HTML`).
- State changes are `POST` only. `GET` never changes anything.
- Nothing starts by itself: no page load triggers a login, a refresh or a rediscovery.
- Routing uses `http.ServeMux` patterns with methods (`"POST /services/{name}/enable"`). All routes are registered in one function, `(*Dashboard).routes()` in `dashboard/dashboard.go`; each task adds its lines there.
- If `!store.Healthy()`, every page shows a line at the top: "Storage failure: the daemon cannot save its state. Agents are not being served."

---

## E6-T1. Passwords

**Files:** `dashboard/password.go`, `dashboard/password_test.go`. Delete `dashboard/doc.go` after moving its comment.

**Do:** `HashPassword` rejects passwords shorter than 12 characters. Format and parameters exactly as in contracts section 10. `CheckPassword` parses the stored string, recomputes with the stored salt and iteration count, compares in constant time; any parse failure returns false.

**Tests:** `TestHashAndCheck`, `TestWrongPassword`, `TestShortPasswordRejected`, `TestHashesDiffer` (same password, two hashes), `TestMalformedHash` (several broken strings → false, no panic).

**Accept:** `go test -race -count=1 ./dashboard/`

## E6-T2. Frame: middleware, layout, static files

**Goal:** the HTTP skeleton every page hangs on, with the request guards that need no login.

**Files:** `dashboard/dashboard.go`, `dashboard/middleware.go`, `dashboard/templates/layout.html`, `dashboard/static/style.css`, `dashboard/middleware_test.go`.

**Do**
1. `New` checks that `Broker`, `Store`, `Clock` are set and `Hosts` is not empty; parses the templates.
2. `Handler()` wraps the mux with, outermost first:
   1. **Security headers** (above), on every response including errors.
   2. **Host check:** `Host` must equal one of `Options.Hosts` (case-insensitive), else 403.
   3. **Origin check on POST:** there must be exactly one `Origin` header and it must be exactly `http://` + `Host`, else 403.
   4. **Setup check:** if `store.AdminHash()` returns `store.ErrNotFound`, answer every request with 503 and the plain text `No admin password is set. Run: tara-brokerd admin set-password`.
3. `GET /static/style.css` serves the embedded file. A few plain rules; no external fonts or images.
4. `layout.html`: title, the storage-failure line, a navigation line (Services, Tokens, Audit, and "Log out" as a POST form), and a block `content`.
5. A helper `func (d *Dashboard) render(w http.ResponseWriter, r *http.Request, status int, page string, data any)`.
6. A temporary `GET /{$}` that renders the layout with the text "ok" (replaced in E6-T4). The pattern is `/{$}`, not `/`: a bare `/` would match every unknown path and there would be no 404.
7. Templates: parse `layout.html` once; for each page, `Clone()` the layout and parse the page file into the clone, so that every page has its own `content` block. Keep the result in a `map[string]*template.Template`.

**Tests:** `TestNoPasswordSetIs503`, `TestWrongHostIs403`, `TestPostWithForeignOriginIs403`, `TestPostWithoutOriginIs403`, `TestPostWithNullOriginIs403` (`Origin: null`), `TestSecurityHeadersOnEveryResponse` (also on a 404 and a 403), `TestStaticFile`.

**Accept:** `go test -race -count=1 ./dashboard/`

## E6-T3. Admin login and sessions

**Goal:** nobody reaches a page without the admin password.

**Files:** `dashboard/auth.go`, `dashboard/templates/login.html`, `dashboard/auth_test.go`, `dashboard/dashboard.go` (routes, and two more middleware layers after the setup check).

**Do**
1. Admin sessions live in memory: `map[string]*adminSession` guarded by a mutex. A session has an id (32 random bytes, base64url), a CSRF token (same), and `lastSeen`. A session is invalid when `clock.Now() - lastSeen > 30 minutes`; each request renews `lastSeen`. Restarting the daemon logs the owner out; that is intended.
2. Cookie: name `tb_admin`, `Path=/`, `HttpOnly`, `SameSite=Strict`, no `Secure` (there is no TLS), no `Max-Age`.
3. Two more middleware layers, after the setup check:
   5. **Session check:** every path except `GET /login`, `POST /login` and `GET /static/...` needs a valid session cookie; otherwise 303 to `/login`.
   6. **CSRF check on POST** (except `POST /login`): form field `csrf` must equal the session's CSRF token, compared in constant time; else 403.
4. `GET /login` shows the form. `POST /login`: field `password`. Throttle: keep the times of failed attempts; if 5 or more lie within the last 60 seconds of `clock.Now()`, answer 429 without checking the password (global, not per address). One mutex guards the throttle and is held for the whole of "check the throttle, check the password, record the failure", so that parallel attempts are counted one after another (password checks are therefore serialised; that is intended). On success: create a session; `store.AuditEvent(kind "admin", agent "admin", tool "login", outcome "ok")`; 303 to `/`. On failure: the same event with outcome `denied`; re-render the form with "Wrong password" and status 401.
5. `POST /logout`: delete the session, clear the cookie, 303 to `/login`.
6. The CSRF token is available to templates through `render` so that every form can include `<input type="hidden" name="csrf" value="...">`.

**Tests:** `TestRedirectsToLogin`, `TestLoginSuccess`, `TestLoginWrongPassword`, `TestLoginThrottle` (5 failures → 429; advance the fake clock 61 s → allowed again), `TestLoginThrottleParallel` (20 parallel wrong attempts → at most 5 password checks happen; count them through a hook in `export_test.go`), `TestSessionExpiresAfterIdle` (advance 31 min), `TestSessionRenewedByUse`, `TestPostWithoutCSRFIs403`, `TestLogout`, `TestPasswordNotInAudit`.

**Accept:** `go test -race -count=1 ./dashboard/`

## E6-T4. Services page

**Goal:** see every service and enable, disable, connect.

**Files:** `dashboard/services.go`, `dashboard/templates/services.html`, `dashboard/services_test.go`, `dashboard/dashboard.go` (routes; remove the temporary `GET /`).

**Do**
1. `GET /` renders one block per service from `Broker.Statuses()`:
   - title and name; the state in words: `disabled` → "Disabled"; `not_connected` → "Not connected" plus the reason in words ("never connected", "session expired", "stored session unreadable"); `recovering` → "Recovering"; `logging_in` → "Login in progress"; `connected` → "Connected".
   - when connected: who (principal name), "valid until" and "last refresh" as local times, "Identity check pending" when `Unsettled` is true, and the `LastError` code when non-empty.
   - the actors from `Broker.Actors` with relation and `yes` / `no` / `unknown`.
   - buttons, each a POST form with the CSRF field: "Enable" (when disabled); "Disable" (otherwise); "Connect" (a link to `/services/{name}/login`, when not connected); "Rediscover identities" (when connected).
2. `POST /services/{name}/enable` → `Broker.Enable(name, "admin")`. `POST /services/{name}/disable` → `Broker.Disable(name, "admin")`. The broker writes the audit row itself, in the same transaction; the dashboard writes none for these two. `POST /services/{name}/rediscover` → `Broker.Rediscover` with a 30 s context, then `store.AuditEvent(kind "admin", tool "rediscover", service name)`. All three end with 303 to `/`. A broker error is shown on the page as its code (`CodeOf`), never as free text: store the code in the admin session (a field `flash string`), and let the next page that renders show it once and clear it.
3. Unknown service name → 404.
4. The page has no automatic reload.

**Tests** (drive the `FakeBroker` with `SetStatus` / `SetActors`): `TestServicesPageShowsEachState` (one subtest per state and reason), `TestConnectedShowsDetails`, `TestUnsettledShown`, `TestEnableCallsBroker` (`Calls()` has `Enable` with the service), `TestDisableCallsBroker`, `TestRediscoverWritesAudit`, `TestBrokerErrorShownAsCode` (`FailNext("Enable", tara.Errf(tara.CodeStorage, "x"))`), `TestUnknownServiceIs404`, `TestPageEscapesNames` (a principal name containing `<script>` is escaped), `TestStorageFailureBanner`.

**Accept:** `go test -race -count=1 ./dashboard/`

## E6-T5. Login page with the QR code

**Goal:** the owner connects a service by Smart-ID QR or Mobile-ID.

**Files:** `dashboard/login_flow.go`, `dashboard/templates/service_login.html`, `dashboard/static/login.js`, `dashboard/login_flow_test.go`, `dashboard/dashboard.go` (routes).

**Do**
1. `GET /services/{name}/login`: two forms. "Smart-ID (QR code)": one button. "Mobile-ID": fields `phone` and `id_code` and a button; neither has a stored or pre-filled value; both have `autocomplete="off"`. If `Broker.Login(name).State` is `pending` or `verifying`, show the progress area instead of the forms.
2. `POST /services/{name}/login`: field `method` is `smartid-qr` or `mobile-id`. Call `Broker.BeginLogin`. `store.AuditEvent(kind "admin", tool "login-begin", service name)`. 303 to the GET page. The phone number and the personal code are passed to the broker and are not logged, stored or audited.
3. `POST /services/{name}/login/cancel`: `Broker.CancelLogin`, 303 to `/`.
4. `GET /services/{name}/login/status` returns JSON:
   ```json
   {"state":"pending","qr":"data:image/png;base64,....","control_code":"","error":""}
   ```
   `qr` is the view's `DeviceLink` rendered with `qrcode.Encode(link, qrcode.Medium, 320)` from `github.com/skip2/go-qrcode`, base64-encoded with the `data:image/png;base64,` prefix; empty when there is no link yet. The device link itself is not in the JSON.
5. `static/login.js` (served from `/static/login.js`): every 1000 ms `fetch` the status URL (from a `data-status-url` attribute); set the `src` of the QR `<img>`; show the control code; on `state == "done"` go to `/`; on `"failed"` show the error text and stop. No other script, no inline script.
6. The progress area tells the owner what to do: for QR, "Scan with the Smart-ID app and confirm with PIN1"; for Mobile-ID, "Check that your phone shows the same code, then enter PIN1".

**Tests** (script the fake with `SetLogin`, `FinishLogin`, `FailLogin`): `TestBeginSmartID` (`Calls()` has `BeginLogin` with method `smartid-qr`), `TestBeginPushSelectorOnly` (the push uses its method and binding only; the saved contact stays in the store), `TestStatusPendingWithoutLink` (`qr` empty), `TestStatusHasQR` (set a view with a device link; `qr` decodes to a PNG), `TestStatusQRChangesWithLink`, `TestStatusDone`, `TestStatusFailedShowsOurText`, `TestMobileIDControlCode`, `TestCancel`, `TestStatusNeedsSession` (no cookie → 303), `TestLoginBeginAuditNoContact`, `TestGetDoesNotStartLogin` (ten GETs; `Calls()` has no `BeginLogin`), `TestDeviceLinkNotInJSON`.

**Accept:** `go test -race -count=1 ./dashboard/`

## E6-T6. Tokens page

**Files:** `dashboard/tokens.go`, `dashboard/templates/tokens.html`, `dashboard/templates/token_created.html`, `dashboard/tokens_test.go`, `dashboard/dashboard.go` (routes).

**Do**
1. `GET /tokens`: a table of tokens (label, created, "revoked at" or a Revoke button) and, per token, its grants as "service: actor name (relation)". Below it, the creation form: a `label` field and, for every service whose status has a principal, one checkbox per actor from `Broker.Actors` (name `grant`, value `<service>|<principal id>|<actor id>`). A service without a principal shows "Connect this service first".
2. `POST /tokens`: the label is required, 1–64 characters, letters, digits, `-`, `_`, space. At least one grant. Each grant value must name a known service, the service's **current** principal id (read `Broker.Status` now; if the form was rendered for another principal, reject the whole submission with "The service was connected as someone else meanwhile. Reload the page.") and an actor present in `Broker.Actors` for it. Create the token with `tara.NewAgentToken()` and store it with `store.CreateToken(label, hash, grants, now, &store.AuditRow{Kind: "admin", Agent: "admin", Tool: "token-create", RequestedActor: label, Outcome: "ok", At: now})` — the audit row is written in the same transaction.
3. The response to a successful `POST /tokens` is the page `token_created.html`, rendered directly (no redirect, so the token is never in a URL), showing the token once with the text "Copy it now. It is not stored and cannot be shown again."
4. `POST /tokens/{id}/revoke`: `store.RevokeToken(id, now, &store.AuditRow{... Tool: "token-revoke" ...})`, 303 to `/tokens`.

**Tests:** `TestCreateTokenShowsItOnce` (the string is in the response; a following `GET /tokens` does not contain it), `TestCreatedTokenIsFindable` (`store.FindToken(tara.HashAgentToken(token))`), `TestCreateWritesAuditInSameTransaction` (one admin row with the label), `TestCreateNeedsGrant`, `TestCreateRejectsUnknownActor`, `TestPostTokensStalePrincipalWinsOverFailedReads`, `TestLabelValidation`, `TestRevoke`, `TestTokenNotInAudit` (no audit column contains the token string).

**Accept:** `go test -race -count=1 ./dashboard/`

## E6-T7. Audit page

**Files:** `dashboard/audit.go`, `dashboard/templates/audit.html`, `dashboard/audit_test.go`, `dashboard/dashboard.go` (route).

**Do**
1. `GET /audit?before=<id>`: `store.AuditList(before, 100)`. Columns: time (local), kind, agent, service, tool, requested actor, verified actor, outcome. A link "Older" with `before=<id of the last row>` when 100 rows were returned.
2. Actor ids are shown with the actor's name when `Broker.Actors` knows it.
3. No filters, no export in this task.

**Tests:** `TestAuditPageLists`, `TestAuditPaging`, `TestAuditEscapes`, `TestAuditShowsActorNames`.

**Accept:** `go test -race -count=1 ./dashboard/`

## E6-T8. First-run setup page and the change-password page

**Why:** the owner must be able to set the admin password in the browser on the first start and change it later, without a terminal. `tara-brokerd admin set-password` stays as it is: it is the way back in when the password is forgotten.

**Files:** `store/tokens.go`, `store/tokens_test.go`, `dashboard/setup.go` (new), `dashboard/setup_test.go` (new), `dashboard/templates/setup.html` (new), `dashboard/templates/password.html` (new), `dashboard/templates/layout.html` (one nav link), `dashboard/auth.go`, `dashboard/middleware.go`, `dashboard/dashboard.go` (routes), and the existing tests of `withSetup` that this task changes.

**Do**

1. Store: `func (s *Store) InitAdminHash(hash string, at int64, audit *AuditRow) (bool, error)`. In one write transaction: `INSERT INTO admin(id, password_hash, updated_at) VALUES(1, ?, ?) ON CONFLICT(id) DO NOTHING`; if no row was inserted, return `false, nil` and write no audit row; otherwise insert the audit row and return `true, nil`. `SetAdminHash` is not changed.

2. `adminAuth` gets three methods, all under `a.mu`:
   - `open() (sessionInfo, time.Time, error)`: starts a session without checking a password (the same session creation `attempt` does; move that part into one unexported helper both use).
   - `verify(hash, password string) (loginResult, time.Time)`: the throttle and the password check exactly as in `attempt` (a throttled call does not check; a wrong password is added to `failures`), but it creates no session. It returns `loginAccepted`, `loginFailed` or `loginThrottled`.
   - `removeOthers(keep string)`: forgets every session except the one named `keep`.

3. `withSetup` when no admin password is stored (`store.ErrNotFound`):
   - `GET /static/...`, `GET /setup` and `POST /setup` go on to the next handler;
   - a path that starts with `/api/` gets 503 and the text `No admin password is set. Open the dashboard in a browser to set one.` (change `noPasswordText` to this);
   - every other request is redirected to `/setup` with the existing `redirect` helper.
   A store that cannot be read stays as it is now (503, `storageFailureText`).

4. `GET /setup` and `POST /setup` need no session and no CSRF token: add them to `sessionExempt` and to the exemption in `withCSRF`, next to `/login`. The origin and host checks still apply to them. When a password is already stored, both answer with a redirect to `/login` and change nothing.

5. `GET /setup` renders `setup.html`: heading `Set the admin password`, one sentence `This password opens this dashboard. It must be at least 12 characters.`, a form `method="post" action="/setup"` with two fields, `password` and `repeat` (both `type="password"`, `autocomplete="new-password"`, `required`, `minlength="12"`), and a button `Set password`. The page uses `{{define "section"}}login{{end}}` like `login.html`, so it gets the same look and no navigation.

6. `POST /setup`:
   - `password` and `repeat` differ → 400, the setup page with `The passwords do not match`;
   - `HashPassword` refuses it → 400, the setup page with `The password must be at least 12 characters`;
   - `InitAdminHash(hash, now, &store.AuditRow{At: now, Kind: "admin", Agent: "admin", Tool: "set-password", Outcome: "ok"})`; an error → log it without the password, 503 `storageFailureText`; `false` (somebody set it in between) → redirect to `/login`;
   - `true` → `auth.open()`, set the session cookie with `setSessionCookie`, redirect to `/`.

7. `GET /password` (needs a session, like `/tokens`) renders `password.html`: heading `Change the admin password`, a form `method="post" action="/password"` with the hidden `csrf` field as the other forms have it and three fields: `current` (`autocomplete="current-password"`), `password` and `repeat` (`autocomplete="new-password"`, `minlength="12"`), all `type="password"` and `required`; a button `Change password`. `layout.html` gets a fourth nav link after Audit: `<a href="/password">Password</a>`.

8. `POST /password` (session and CSRF as every other POST), in this order:
   - `password` and `repeat` differ → 400, the page with `The passwords do not match`;
   - the new password is shorter than 12 characters → 400, the page with `The password must be at least 12 characters`;
   - `auth.verify(storedHash, current)`: `loginThrottled` → 429, the page with `tooManyText`, no audit row; `loginFailed` → 401, the page with `Wrong current password`, and an audit row `{Kind: "admin", Agent: "admin", Tool: "set-password", Outcome: "denied"}`;
   - `HashPassword(new)`, then `SetAdminHash(hash, now, &store.AuditRow{... Tool: "set-password", Outcome: "ok"})`; an error → log it, 503 `storageFailureText`;
   - `auth.removeOthers(<this session's id>)`, then 200 and the page with the notice `Password changed.` (a `<p class="notice" role="status">`; the owner stays logged in).

9. No password, old or new, appears in a log line, an error text, a rendered page or a test failure message. The form fields are never filled in again after an error.

**Tests** (`dashboard/setup_test.go` unless said otherwise; use the helpers the other dashboard tests use)
- `store`: `TestInitAdminHashOnce` (first call true and one audit row; second call false, the hash unchanged, still one audit row).
- `dashboard/middleware_test.go`: `TestNoPasswordSetIs503` (`GET /`, `GET /tokens`, `GET /login` → redirect to `/setup`; `GET /static/style.css` → 200; `GET /api/grants` → 503 with the new text).
- `TestSetupPageShown` (200, has both fields, has no navigation links).
- `TestSetupSetsPasswordAndLogsIn` (redirect to `/`, a session cookie that opens `GET /`, `CheckPassword(storedHash, password)` is true, one audit row admin/admin/set-password/ok).
- `TestSetupMismatch`, `TestSetupShortPassword` (400, the exact sentence, nothing stored).
- `TestSetupClosedOncePasswordSet` (`GET /setup` and `POST /setup` → redirect to `/login`; the stored hash is unchanged).
- `TestSetupRefusesForeignOrigin` (POST with another `Origin` → 403, nothing stored).
- `TestPasswordPageNeedsSession` (redirect to `/login`), `TestPasswordPostNeedsCSRF` (403).
- `TestChangePassword` (200 with `Password changed.`; the old password no longer logs in and the new one does; the audit row; the same session cookie still opens `GET /`).
- `TestChangePasswordEndsOtherSessions` (a second session's cookie is redirected to `/login` afterwards).
- `TestChangePasswordWrongCurrent` (401, the sentence, the hash unchanged, an audit row with `denied`).
- `TestChangePasswordThrottled` (after `throttleLimit` wrong tries → 429, and the password check is not called: use `setPasswordCheck` to count).
- `TestChangePasswordMismatch`, `TestChangePasswordShort` (400, the hash unchanged).
- `TestPagesNeverEchoPasswords` (after each failing POST the response body contains none of the submitted values).
- Update the existing tests that expect 503 and the old text from `withSetup`.

The real password check is slow (600000 rounds). Tests that do not need it replace it with `setPasswordCheck`, as the login tests do; keep the number of real `HashPassword` calls small.

**Accept:** `go test -race -count=1 ./store/ ./dashboard/` and `sh scripts/check-imports.sh`

# E16. Terminal login, agent login and one-time live pages

**Executor: CODER**. T1 and T2 merged (`0c1f7c2`, `b14be3b`). The old T3 is withdrawn. Assign T3a–T3h in order after E19. Read `contracts.md` and the assigned row. Each CODER row is one branch and one commit under the plan README rules, including Red, Green, Refactor and all four repository checks in addition to **Accept**. Use only synthetic fixtures, the injected clock and local fakes. A listed test file may be created. No live traffic.

## Decisions (owner, 2026-12-16)

- Headless VPS support stays. Terminal QR and JSON still work over SSH. E19 replaces the historical raw Mobile-ID socket/CLI fields with selectors for saved dashboard details. No agent or socket field carries the owner's personal code or phone.
- A token needs MayLogin and a current grant tied to an already enrolled principal. An agent may start a supported stored classic Smart-ID or Mobile-ID push immediately. Show the comparison code on the live page and agent surface as soon as available. Approval remains on the phone. No agent card use through this login pair or the MayLogin flag, new enrollment, arbitrary recipient or second approval screen. The separate E17 `login_with_card` tool (owner, 2026-12-28) needs no MayLogin and never enrols.
- Charge even a join to the shared service limit. Only matching agent attempts may be joined. One-time links survive neither attempt end nor daemon restart. Browser SDK work follows in E22.

## Later addition (task 061): tray unlock

`POST /v1/unlock` on the control socket calls the daemon's one unlock function with the dashboard's shared password throttle. It takes only `{"password":"..."}` and answers one fixed result: `200 {"status":"unlocked"}`, `401 {"status":"wrong_password"}`, `429 {"status":"wait","wait_seconds":N}` with `Retry-After`, `409 {"status":"no_password"}` or `409 {"status":"recovery_needed"}`. `GET /v1/services` also carries `locked` and `locked_message` while the broker is locked, omitted when unlocked. Unlocking opens no dashboard session, sets no cookie and never logs, audits or echoes the password. The route exists only on the unix socket, not on the dashboard or MCP ports. An older daemon lacks the route and fields and the app behaves as before. The full protocol is in `docs/control-socket.md`.

## Merged record, historical behavior through T2

## E16-T1. The daemon's control socket

**Files:** `daemon/control.go` (new), `daemon/control_test.go` (new), `daemon/daemon.go` (start and stop it with the other listeners), `daemon/config.go` (only if a field is needed), `docs/control-socket.md` (new: the protocol below, for the tray app).

**Do**

1. After both TCP listeners are open, the daemon listens on `<StateDir>/control.sock`: remove a stale socket file left by a dead daemon first (the store's directory lock already refuses a second daemon), `chmod 0600` before serving. Closed and removed at shutdown. A path longer than the platform's limit (104 bytes on macOS, 108 on Linux) is logged at `Warn` and the daemon runs without the socket.
2. An `http.Server` on that listener with these routes, JSON in and out, `Content-Type: application/json`, bodies at most 4 KiB:
   - `GET /v1/services` → `[{"service","title","state","expires_at","last_error"}]` from `Broker.Status` (RFC 3339 times, empty when zero).
   - `POST /v1/login/{service}` with `{"method":"smartid-qr"}` or `{"method":"mobile-id","phone":"…","id_code":"…"}` → `BeginLogin`; 202 `{"attempt_id":"…"}`, 404 for an unknown or disabled service, 400 for a bad body, 409 with the broker's message when the service is already connected. Audited like the dashboard's begin (`store.AuditEvent`, the same tool name and outcome; nothing the owner typed).
   - `GET /v1/login/{service}/events` → `application/x-ndjson`, one line per change of `Broker.Login(service)` (checked every 250 ms): `{"attempt_id","method","state","device_link","control_code","error"}` (empty fields omitted). The first line is sent at once. The stream ends after a line whose state is `done` or `failed`, or when there is no attempt (`{"state":""}`), or when the client goes away. Flush after every line.
   - `DELETE /v1/login/{service}` → `CancelLogin`, 204.
3. `docs/control-socket.md`: the path, the permissions, the four routes with one example each, and that the tray app must redraw the QR on every new `device_link`.

**Tests:** `TestControlSocketMode` (0600; removed at shutdown), `TestControlStaleSocketReplaced`, `TestControlServices`, `TestControlLoginBeginAudited` (one audit row, no phone or code in it), `TestControlLoginUnknownService`, `TestControlEventsStream` (with `taratest.NewFakeBroker`: pending with link A, pending with link B, done → exactly three lines, then EOF), `TestControlEventsNoAttempt`, `TestControlCancel`, `TestControlBodyTooLarge`, `TestControlLongPathRunsWithout`.

**Accept:** `GOPROXY=off go test -race -count=1 ./daemon/` and `sh scripts/check-imports.sh`

## E16-T2. `tara-brokerd login`

**Files:** `cmd/tara-brokerd/login.go` (new), `cmd/tara-brokerd/login_test.go` (new), `cmd/tara-brokerd/main.go` (the subcommand and usage), `README.md` (a short section), `docs/plan/contracts.md` is NOT yours (`github.com/skip2/go-qrcode` is already a dependency; the senior allows it in `cmd/tara-brokerd`).

**Do**

1. `tara-brokerd login [-state-dir DIR] [-mobile-id] [-json] <service>`; the default state dir is the daemon's (`daemon.DefaultStateDir`). It connects to `control.sock`; when that fails: `the daemon is not running (no control socket in <dir>)`, exit 1.
2. Smart-ID (default): `POST` the login, then read the events. On a terminal, for every new `device_link` clear the screen (`\x1b[H\x1b[2J`) and print the QR of that link drawn with `qrcode.New(link, qrcode.Low)` and `ToSmallString(false)`, then `Scan with the Smart-ID app. Ctrl-C cancels.` Print only the QR and that line; never the link itself.
3. `-mobile-id`: ask `Phone (+372…): ` and `Personal code: ` on the terminal (read from stdin; never flags or environment), then print `Check that your phone shows <control code>, then enter PIN1.` once the code is known.
4. `-json`: no drawing and no questions beyond the Mobile-ID ones (those then come as one JSON object on stdin: `{"phone":"…","id_code":"…"}`); every event line is copied to stdout as it arrives. This is the stream a tray app can also read without the CLI.
5. `done` → `Logged in to <service>.` (not with `-json`), exit 0. `failed` → the event's error, exit 1. Ctrl-C (SIGINT) sends `DELETE` and exits 130.

**Tests:** against a fake control server on a unix socket in `t.TempDir()`: `TestLoginDrawsQRPerLink` (two links → two QR drawings, the link text never printed), `TestLoginDone`, `TestLoginFailed`, `TestLoginJSONPassesLines`, `TestLoginMobileIDAsksAndShowsCode`, `TestLoginNoDaemon`, `TestLoginInterruptCancels`.

**Accept:** `GOPROXY=off go test -race -count=1 ./cmd/... ./daemon/` and `sh scripts/check-imports.sh`

---

## E16-T3a. Persist MayLogin with grants

**Goal** — Change a token’s access atomically.

**Files:** `store/store.go`, `store/store_test.go`, `store/schema.go`, `store/schema_test.go`, `store/tokens.go`, `store/tokens_test.go`.

**Do**

1. Apply v5 after E19 v4. Add Token.MayLogin, Access and exact §9 methods. Include flag on every scan, list, find, insert and edit. CreateToken defaults off, ReplaceGrants preserves the flag transactionally.
2. Write token, grants, tool rows and supplied audit together. CanLogin requires live token, flag, enabled service, current nonempty stored principal and a matching grant including child-only grants.

**Tests:** `TestV5DefaultsOff` migrates existing grants and installer tokens unchanged. `TestReplaceAccessRollback` forces failed audit with no partial flag change. `TestRevokedMayLogin` covers revocation, flag removal, stale owner and disabled service. `TestGrantWrapperPreservesFlag` keeps E13 limits.

**Accept:** `GOPROXY=off go test -race -count=1 ./store && sh scripts/check-imports.sh`

**Do not** add an independent setter or infer permission from Write.

## E16-T3b. Let the owner grant login

**Goal** — Expose explicit token-level opt-in on both forms.

**Files:** `dashboard/tokens.go`, `dashboard/tokens_test.go`, `dashboard/templates/tokens.html`, `dashboard/templates/token_edit.html`, `dashboard/api_test.go`.

**Do**

1. Use CreateTokenWithAccess and ReplaceAccess. Add unchecked May start a login on creation, save and redisplay on edit and validation errors. Explain this includes sending approved-method pushes for granted services. Show login badge in Access.
2. Keep existing principal and tool validation. Verify the installer still uses legacy creation and rejects may_login JSON.

**Tests:** `TestMayLoginSaved` covers create, read, edit and uncheck. `TestMayLoginValidation` retains selections without committing errors. `TestInstallerCannotOptIn` checks unknown field and false default.

**Accept:** `GOPROXY=off go test -race -count=1 ./dashboard && sh scripts/check-imports.sh`

**Do not** add a service-level grant shortcut or installer control.

## E16-T3c. Guard admission and publication

**Goal** — Discard an unauthorized or different-person login before saving anything.

**Files:** `store/sessions.go`, `store/sessions_test.go`, `store/tokens.go`, `store/tokens_test.go`, `tara/broker.go`, `tara/broker_test.go`, `tara/svc.go`, `tara/svc_test.go`, `tara/login.go`, `tara/login_test.go`, `tara/login_runtime.go`, `tara/login_runtime_test.go`, `tara/login_finish.go`, `tara/login_finish_test.go`, `tara/taratest/broker.go`, `tara/taratest/broker_test.go`.

**Do**

1. Pin source, starter token, expected principal, offer and push revision at admission. Require CanLogin, matching stored personal code for pushes and no caller inputs. Reject owner/auto conflicts. Atomically join only the same active agent selection and principal, retaining starter. Recheck immediately before the single push.
2. Inside loginUpdate verify generation, deadline and principal again. SaveAgentLogin rechecks enabled service, starter authorization, expected owner and applicable revision inside the session write transaction. No authorization means no publication. Use fixed different-person failure. Do not disturb grants or actor cache. Create and close one separate login-completion audit per new agent attempt, including cancellations.

**Tests:** `TestLoginDifferentPersonDiscarded` checks old rows, cache, failure text and zero discovery. `TestRevokeBeforeSave` covers stale contact, grant removal and flag loss. `TestAgentCannotReplaceOwner` includes never enrolled. `TestConcurrentJoin` gets one ID, one push and one completion audit. `TestAgentHasNoCard` rejects local signing.

**Accept:** `GOPROXY=off go test -race -count=1 ./store ./tara/... && sh scripts/check-imports.sh`

**Do not** implement post-save rollback or permit actor switching as a login substitute.

## E16-T3d. Issue single-use viewer credentials

**Goal** — Bind a short-lived browser capability to one authorized attempt.

**Files:** `internal/liveqr/manager.go`, `internal/liveqr/manager_test.go`, `internal/liveqr/ticket.go`, `internal/liveqr/ticket_test.go`.

**Do**

1. Implement §11 Manager and IssueOwner, IssueAgent, Redeem, View and Invalidate. Store digests of independent 32-byte random ticket and viewer secrets. Bind to attempt, service, source, starter, issuer, principal, deadline and offer. Add a public random view ID and per-view nonce.
2. Consume atomically. Check current authorization and snapshot outside the manager mutex then revalidate entry. Enforce caps, purge expired entries, invalidate on cancellation, replacement, disable, revocation, shutdown and end. Use no background persistence.

**Tests:** `TestOneRedemptionRace` permits one winner. `TestTicketDiesWithAttempt` covers replacement, terminal, time and shutdown. `TestRevokedTicket` checks both starter and joiner. `TestViewerScope` rejects swapped credentials and owner tickets on agent attempts. `TestViewerBounds` rejects overflow without eviction of valid sessions.

**Accept:** `GOPROXY=off go test -race -count=1 ./internal/liveqr && sh scripts/check-imports.sh`

**Do not** hold a lock across broker or storage calls or retain a raw token URL.

## E16-T3e. Mount the standalone viewer

**Goal** — Allow only ticket redemption and scoped viewing outside admin authentication.

**Files:** `dashboard/dashboard.go`, `dashboard/dashboard_test.go`, `dashboard/live.go`, `dashboard/live_test.go`, `dashboard/login_flow.go`, `dashboard/login_flow_test.go`, `dashboard/auth_test.go`, `dashboard/middleware_test.go`, `dashboard/templates/login_live.html`, `dashboard/static/live.js`.

**Do**

1. Inject the viewer interface. Match only §11 exact GET paths inside header, Host, Origin and setup checks before admin routes. Require canonical paths and valid credentials, reject HEAD and aliases. On redemption set scoped cookie then 303 to clean URL. A same-origin landing may be needed for cross-site Strict cookies.
2. Use a standalone template with local script and shared image helper. No-store, no-referrer, frame denial, restrictive CSP, no request logs. Show only fresh QR or control code and generic state. Poll scoped status. Erase prompt and stop on expiry, failure or 404.

**Tests:** `TestLiveQRPageNeedsTicket` covers wrong, replayed and expired credentials. `TestLiveHasNoAdminData` excludes layout, IDs, contacts and error detail. `TestLiveRouteMatrix` covers HEAD, encoded paths, nested routes, POST and untouched admin CSRF. `TestLiveCompare` shows leading zero then erases.

**Accept:** `GOPROXY=off go test -race -count=1 ./dashboard && sh scripts/check-imports.sh`

**Do not** exempt a whole prefix from auth, add credential entry or start a push on GET.

## E16-T3f. Authorize, limit and start agent login

**Goal** — Start or join a compatible attempt through one audited router handler.

**Files:** `router/router.go`, `router/router_test.go`, `router/token.go`, `router/token_test.go`, `router/authz.go`, `router/authz_test.go`, `router/tools.go`, `router/tools_test.go`, `router/tools_meta.go`, `router/tools_meta_test.go`, `router/login.go`, `router/login_test.go`, `router/http_test.go`.

**Do**

1. Carry MayLogin through resolve and reload. Build immutable stateless server variants selected by authenticated request. Stage the login handler internally and leave discovery off until T3g. Strict service, optional method/binding, default available QR only. Check grant, principal and effective offer. No inputs or card.
2. Admit at most three authorized login calls in any rolling ten minutes per service across tokens including joins and connected replies. Reserve under a mutex with injected clock. Audit denial or begin before portal activity. Connected returns already connected. Otherwise call BeginLogin and check source and ID again.
3. Issue a fresh viewer URL through injected issuer, include fresh bounded QR text or comparison code when available. Withhold on audit failure, invalidate undelivered ticket. Keep starter’s completion independent of the call.

**Tests:** `TestLoginToolNoGrant` covers stale and disabled. `TestLoginToolReusesAttempt` checks distinct URLs with one push. `TestLoginToolAlreadyConnected` issues no ticket. `TestLoginRateLimit` covers two tokens, races, boundary and another service. `TestNoAgentIdentifiers` rejects extra and duplicate keys before broker. `TestLoginToolStartsAttempt` checks audit and response size.

**Accept:** `GOPROXY=off go test -race -count=1 ./router && sh scripts/check-imports.sh`

**Do not** mutate shared SDK registrations, log URLs or hold the rate mutex during I/O.

## E16-T3g. Wait and expose the authorized pair

**Goal** — Show both MCP login tools only to permitted callers.

**Files:** `router/login.go`, `router/login_test.go`, `router/tools_meta.go`, `router/tools_meta_test.go`, `router/tools.go`, `router/tools_test.go`, `router/router.go`, `router/router_test.go`, `router/http_test.go`.

**Do**

1. Implement login_status(service) with captured ID and cancelable injected-clock wait up to 50 seconds. Return immediately on a newly available code, verifying, terminal or replacement. Recheck both authorizations before returning. No ticket, raw ID or contact fields. No extra charge for status.
2. Enable both registrations only with Live configured and MayLogin on fresh resolution. Advertise eligible offers on granted services. Enforce handlers again on cached requests. Audit each call and refusal. Exercise a real SDK client on loopback httptest.

**Tests:** `TestToolsListTokenIsolation` alternates tokens against one handler, three versus five tools. `TestLoginStatusWaitsThenDone` covers timeout, cancel and early code. `TestRevokedDuringWait` denies late prompt. `TestChildGrantNoOwnerDisclosure` returns only state on success. `TestLoginToolHiddenWithoutPermission` also covers missing Live.

**Accept:** `GOPROXY=off go test -race -count=1 ./router && sh scripts/check-imports.sh`

**Do not** wait through an available comparison code or reveal an owner-started attempt.

## E16-T3h. Wire the daemon once

**Goal** — Prove agent-to-browser login with the real local stack.

**Files:** `daemon/daemon.go`, `daemon/daemon_test.go`, `daemon/listen.go`, `daemon/listen_test.go`, `daemon/control.go`, `daemon/control_test.go`, `daemon/e2e_test.go`, `router/router.go`, `router/router_test.go`, `dashboard/dashboard.go`, `dashboard/dashboard_test.go`, `docs/control-socket.md`.

**Do**

1. Construct one manager after binding dashboard. Derive validated base from first configured dashboard Host or actual listener, retaining port and IPv6 brackets. Reject paths, userinfo, fragments, unapproved hosts and forwarded-header inference. Wire identical instance to router, dashboard and control, close on shutdown.
2. Run a local stateless SDK client, actual dashboard handler and fake portal through approval, publication, restart, refusal and revocation. Include a stored push with no additional owner form and a headless link. Document loopback tunneling and ticket sensitivity.

**Tests:** `TestMCPToTicketToSession` covers QR, PNG and push comparison with a prior owner. `TestConfiguredBase` checks hostile Host, IPv6 and actual port. `TestTicketInvalidAfterRestart` refuses prior credentials. `TestAuditNoQR` scans audit and logs for secret markers including saved values.

**Accept:** `GOPROXY=off go test -race -count=1 ./... && sh scripts/check-imports.sh`

**Do not** enable browser SDK methods or use the running daemon for acceptance.


## Additions (senior, 2026-12-18): E16-T3a may update the contact migration test

- Add `store/contacts_test.go` to E16-T3a's files, only to move the two schema-version assertions in `TestContactMigration` from "4" to "5".

## Additions (senior, 2026-12-18): E16-T3d may expose the pinned push revision

- Add `tara/broker.go` and `tara/login.go` to E16-T3d's files, only to add `PushRevision int64` to `LoginView` (trusted internal reference, never serialized) and set it in `BeginLogin` from the attempt's pinned stored-push contact revision, so liveqr can compare tickets against the original revision.
- `contracts.md` declares the field in the `LoginView` contract.

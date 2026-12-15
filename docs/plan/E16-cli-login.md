# E16. Login from the terminal and a stream for a tray app

**Executor: CODER**, three tasks. Goes after the release v0.2.0.

## Decisions (SENIOR, owner 2026-12-15)

- The owner logs in without opening the dashboard: `tara-brokerd login health` draws the Smart-ID QR in the terminal and redraws it whenever the link changes (about once a second), until the login is done. A tray app later uses the same thing as a stream of JSON lines and draws the QR itself.
- **Agents and daemons usually run on headless servers (VPS)** (owner, 2026-12-15). Nothing here may need a screen or a browser on the daemon's host. The terminal QR works over `ssh`; the JSON stream works as `ssh host tara-brokerd login -json health` for a tray app on the owner's laptop; and, best, **the agent itself shows the login** (T3).
- The command talks to the running daemon through a **unix socket in the state directory**, `control.sock`, mode 0600, in the state directory (0700). The file permissions are the authentication: whoever can open it is the owner's own user. No password, no TCP port. Linux and macOS.
- The socket offers only login and status. Nothing on it creates tokens, grants or changes settings.
- A login started from the socket is the same attempt as one started from the dashboard (`Broker.BeginLogin`), and is audited the same way (`Kind "admin"`, the dashboard's login tool name, outcome).
- **Agents may start a login (T3)**, overriding the earlier rule that logins start only on the owner's action in the dashboard. Only tokens the owner marks `may log in` get the tool. Starting is harmless on its own: nothing connects until the owner confirms on their phone, and the session must be the same person the service was connected as before (a different person's confirmation is thrown away), so a stranger scanning the QR gains nothing.
- A Smart-ID QR changes every second and the Smart-ID server rejects stale ones, so a picture in a chat goes stale. The agent therefore gets a **one-time link to a live QR page** on the dashboard (open on the laptop, scan with the phone), plus a terminal-drawn snapshot for agents in a terminal next to the owner.
- The Smart-ID link and the Mobile-ID personal code are never logged, never written to disk, never put in a URL or a process argument.

---

## E16-T1. The daemon's control socket

**Files:** `daemon/control.go` (new), `daemon/control_test.go` (new), `daemon/daemon.go` (start and stop it with the other listeners), `daemon/config.go` (only if a field is needed), `docs/control-socket.md` (new: the protocol below, for the tray app).

**Do**

1. After both TCP listeners are open, the daemon listens on `<StateDir>/control.sock`: remove a stale socket file first (one that no process accepts on; a live one means another daemon: fail like a busy port), `chmod 0600` before serving. Closed and removed at shutdown. A path longer than the platform's limit (104 bytes on macOS, 108 on Linux) is logged at `Warn` and the daemon runs without the socket.
2. An `http.Server` on that listener with these routes, JSON in and out, `Content-Type: application/json`, bodies at most 4 KiB:
   - `GET /v1/services` → `[{"service","title","state","expires_at","last_error"}]` from `Broker.Status` (RFC 3339 times, empty when zero).
   - `POST /v1/login/{service}` with `{"method":"smartid-qr"}` or `{"method":"mobile-id","phone":"…","id_code":"…"}` → `BeginLogin`; 202 `{"attempt_id":"…"}`, 404 for an unknown or disabled service, 400 for a bad body, 409 with the broker's message when the service is already connected. Audited like the dashboard's begin (`store.AuditEvent`, the same tool name and outcome; nothing the owner typed).
   - `GET /v1/login/{service}/events` → `application/x-ndjson`, one line per change of `Broker.Login(service)` (checked every 250 ms): `{"attempt_id","method","state","device_link","control_code","error"}` (empty fields omitted). The first line is sent at once. The stream ends after a line whose state is `done` or `failed`, or when there is no attempt (`{"state":""}`), or when the client goes away. Flush after every line.
   - `DELETE /v1/login/{service}` → `CancelLogin`, 204.
3. `docs/control-socket.md`: the path, the permissions, the four routes with one example each, and that the tray app must redraw the QR on every new `device_link`.

**Tests:** `TestControlSocketMode` (0600; removed at shutdown), `TestControlStaleSocketReplaced`, `TestControlLiveSocketFails`, `TestControlServices`, `TestControlLoginBeginAudited` (one audit row, no phone or code in it), `TestControlLoginUnknownService`, `TestControlEventsStream` (with `taratest.NewFakeBroker`: pending with link A, pending with link B, done → exactly three lines, then EOF), `TestControlEventsNoAttempt`, `TestControlCancel`, `TestControlBodyTooLarge`, `TestControlLongPathRunsWithout`.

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

## E16-T3. Agents start the login: the `login` and `login_status` tools

**Files:** `router/tools_meta.go`, `router/login.go` (new), `router/login_test.go` (new), `router/authz.go` (the new permission), `store/tokens.go`, `store/schema.go` (or wherever the schema version and migrations live), `store/tokens_test.go`, `dashboard/tokens.go`, `dashboard/templates/layout.html` (the grant form partial), `dashboard/login_flow.go`, `dashboard/dashboard.go` (the route), `dashboard/templates/login_live.html` (new), their tests, `docs/plan/contracts.md` is NOT yours.

**Do**

1. **Permission.** A token gets `MayLogin bool` (store: a column on the tokens table, next schema version, default false; `CreateToken` and the token edit save it). The grant form gets one checkbox `May start a login (the agent shows you the QR)`; the tokens table shows `login` in the Access column when set.
2. **`login` tool** (listed only for tokens with `MayLogin`): arguments `{"service":"health"}`. The service must be one the token has a grant in. If it is connected: answer `already connected`. Otherwise `BeginLogin(service, smartid-qr)` (an attempt already in progress is reused, never replaced), mark the attempt as started by this token, and answer with:
   - `url`: `<dashboard base>/live/<ticket>`, where the ticket is 32 random bytes in base64url, valid for this attempt only and at most 5 minutes, usable without the dashboard password; the page shows only the live QR of that attempt (the same QR drawing and polling as the login page) and its state, nothing else, and stops working when the attempt ends. The dashboard base is the address the owner reaches the dashboard at: `Config.ExtraHosts`' first dashboard host if set, else the dashboard listen address.
   - `qr_text`: the current QR drawn with `ToSmallString(false)`, with the note `This picture changes every second; if your Smart-ID app refuses it, open the url.`
   - `next`: `Call login_status to wait for the owner.`
   Audited: `Kind "call"`, the token's agent, the service, tool `login`, outcome.
3. **`login_status` tool**: `{"service":"health"}`; waits up to 50 s for the attempt to leave `pending`, then answers `{"state","qr_text"}` (a fresh picture while pending), `done` with the person it is connected as, or `failed` with the error. Only for the token that started it or any `MayLogin` token with a grant in that service.
4. **Same person only.** When an agent-started attempt finishes as a different principal than the service's last known one (the store keeps it; a service never connected before accepts anyone), the new session is discarded, the attempt fails with `the login was confirmed by a different person`, and the old state stays. Logins started in the dashboard keep today's behaviour.
5. Rate limit: at most 3 `login` calls per service per 10 minutes across all tokens; more → `too many login attempts, wait`.

**Tests:** `TestLoginToolHiddenWithoutPermission`, `TestLoginToolStartsAttempt` (url with a ticket, qr_text, audit row), `TestLoginToolReusesAttempt`, `TestLoginToolAlreadyConnected`, `TestLoginToolNoGrant`, `TestLiveQRPageNeedsTicket` (a wrong or ended ticket is 404; the page needs no dashboard session), `TestLiveQRPageShowsOnlyQR`, `TestLoginStatusWaitsThenDone`, `TestLoginDifferentPersonDiscarded`, `TestLoginRateLimit`, `TestMayLoginSaved` (store and the form).

**Accept:** `GOPROXY=off go test -race -count=1 ./...` and `sh scripts/check-imports.sh`

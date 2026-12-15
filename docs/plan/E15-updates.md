# E15. Updates of the daemon

**Executor: CODER**, three tasks. Goes after E14, before the release v0.2.0.

## Decisions (SENIOR, owner 2026-12-15)

- **Linux updates itself.** A daemon on Linux whose binary it may write (the `service install` of E14: `~/.local/bin/tara-brokerd`) checks for a new release once a day and installs it by itself at a quiet hour. A flag `-auto-update=false` (and `TARA_BROKERD_AUTO_UPDATE=0` in the unit) turns that off; it then only reports.
- **macOS only reports.** The binary belongs to Homebrew. The daemon checks the same way, never replaces anything, and the dashboard shows `brew upgrade tara-broker && brew services restart tara-broker`.
- **Signed releases.** The release workflow signs `SHA256SUMS` with Ed25519 (`openssl pkeyutl -sign -rawin`, key in the secret `RELEASE_SIGNING_KEY`, a PEM private key) and publishes `SHA256SUMS.sig` (the raw 64-byte signature). The daemon verifies the signature with the public key built into it, then the archive's SHA-256 against that file. Anything that does not verify is never installed.
- **Never down, never sideways.** Only a tag `vMAJOR.MINOR.PATCH` greater than the running version is installed. A build whose version is `dev` or not of that form never updates (it may still report).
- **A restart is a normal shutdown.** After the new binary is in place, the daemon stops the way SIGTERM stops it (in-flight calls finish within the existing grace), and systemd starts the new one (`Restart=always`). Portal sessions are in the store and survive; the MCP address does not change.
- Release public key (base64 of the raw 32 bytes): `d2bMIOA+k+7ER+KpKUvVBWvtuuYQ6m8CUUHstAG1WDg=`.

---

## E15-T1. Package `update`: find, fetch, verify, replace

**Files:** `update/` (new: `update.go`, `update_test.go`, `testdata/`), `scripts/check-imports.sh` (a row `update` with `tara` only, and `update` added to the rows of `daemon` and `cmd/tara-brokerd`), `docs/plan/contracts.md` is NOT yours (the senior has added the row).

**Do**

1. `const PublicKey = "d2bMIOA+k+7ER+KpKUvVBWvtuuYQ6m8CUUHstAG1WDg="` (the release key above).
2. `type Checker struct { API, Download string; Client *http.Client; PublicKey ed25519.PublicKey; GOOS, GOARCH string }` with defaults `https://api.github.com/repos/EmpiresHQ/tara-broker` and `https://github.com/EmpiresHQ/tara-broker/releases/download`; a client with a 60 s timeout that follows redirects only to `https` URLs.
3. `func (c *Checker) Latest(ctx) (tag string, err error)`: `GET {API}/releases/latest` with `Accept: application/vnd.github+json`, body at most 1 MiB, the `tag_name`; a tag not of the form `vMAJOR.MINOR.PATCH` is an error.
4. `func Newer(current, tag string) bool`: true only when both parse as `vMAJOR.MINOR.PATCH` (current may lack the `v`) and tag is greater, compared as numbers.
5. `func (c *Checker) Fetch(ctx, tag string) (binary []byte, err error)`: download `SHA256SUMS` (≤ 64 KiB) and `SHA256SUMS.sig` (exactly 64 bytes) of that tag; `ed25519.Verify` or fail with `the release signature does not verify`; download `tara-broker-<GOOS>-<GOARCH>.tar.gz` (≤ 64 MiB); its SHA-256 must equal the line of that file name in `SHA256SUMS`; return the bytes of the one regular file named `tara-brokerd` inside (any directory), ≤ 64 MiB. Errors never contain a downloaded body.
6. `func Replace(path string, binary []byte) error`: write a temp file in the same directory (mode 0755), fsync, rename over `path`. `func Writable(path string) bool`: the directory of path can take a new file (create and remove a temp file).
7. Tests run against `httptest` servers only (no network): a key pair made in the test signs the sums. Plus `TestOpenSSLSignatureVerifies` with this vector, made by `openssl pkeyutl -sign -rawin` with a throwaway key: public key `sbkiPeqZ/IPU5XDxM2HyIAUNz+Wat3U84gq7alkInTA=`, message `abc123  tara-broker-linux-amd64.tar.gz\n` (with the newline), signature `9akwCQoCrevhr1bIWMeeQxbZk15PffdlmX+6SX+v1eGDFNaDixHPI4pZMjlg1Qv0Yp7lqhFeZvjfcjB8kGWBCw==`.

**Tests:** `TestLatest`, `TestLatestBadTag`, `TestNewer` (table: equal, lower, higher in each part, `dev`, missing `v`, garbage), `TestFetchHappy`, `TestFetchBadSignature`, `TestFetchWrongSum`, `TestFetchMissingSumLine`, `TestFetchTooLarge`, `TestFetchNoBinaryInArchive`, `TestFetchRefusesHTTPRedirect`, `TestReplaceAtomic` (old content until rename; mode 0755), `TestWritable`, `TestOpenSSLSignatureVerifies`, `TestPublicKeyParses` (32 bytes).

**Accept:** `GOPROXY=off go test -race -count=1 ./update/` and `sh scripts/check-imports.sh`

## E15-T2. The daemon checks and installs; `tara-brokerd update`; the release signs

**Files:** `daemon/config.go`, `daemon/daemon.go`, `daemon/updates.go` (new), `daemon/updates_test.go` (new), `daemon/e2e_test.go`, `cmd/tara-brokerd/main.go`, `cmd/tara-brokerd/main_test.go`, `cmd/tara-brokerd/service_test.go`, `cmd/tara-brokerd/tara-brokerd.service` (or wherever E14-T3 keeps the embedded unit; `Restart=always`), `.github/workflows/release.yml`, `README.md`.

**Do**

1. `Config` gets `AutoUpdate bool` (flag `-auto-update`, default true; env `TARA_BROKERD_AUTO_UPDATE=0` sets false) and `Version string` (the command passes its `version`).
2. The daemon keeps one update status, readable by the dashboard through `Info` or an accessor the dashboard gets in its options: `{Current, Latest string; Checked time.Time; Mode string /* "auto", "report", "off-dev" */; Pending string /* a downloaded tag waiting for the quiet hour */; Error string /* a sentence written by us */}`.
3. A loop on the daemon's clock: check 2 minutes after start, then every 24 hours. `Latest`; if `Newer`:
   - **auto** (Linux, `AutoUpdate`, `update.Writable(os.Executable())`): `Fetch`, then wait for the next 04:00 in local time at which no service has a login attempt in `pending` or `verifying` (`Broker.Login`); if one is, try again every 15 minutes. Then `update.Replace` and stop the daemon the way a cancelled context stops it. Log the old and new version.
   - **report** (macOS, or `AutoUpdate` off, or the binary not writable): only record `Latest`.
   - a failed check or fetch is recorded in `Error`, logged, and tried again at the next check; it never stops the daemon.
4. `tara-brokerd update`: one check now. Linux with a writable binary: fetch, verify, replace, and print `updated to vX; restart the service: systemctl --user restart tara-brokerd` (or `already up to date (vX)`). macOS: print the brew command when newer. A `dev` build: `a development build does not update`.
5. `release.yml`, after the sums: write `RELEASE_SIGNING_KEY` to a file in `$RUNNER_TEMP` (mode 0600), `openssl pkeyutl -sign -rawin -inkey key.pem -in dist/SHA256SUMS -out dist/SHA256SUMS.sig`, remove the key file, check that the signature is 64 bytes, and verify it with the public key of `update.PublicKey` (`openssl pkeyutl -verify` with a PEM made from those 32 bytes) before publishing.

**Tests:** with a fake checker and a fake clock: `TestUpdateCheckAfterStart`, `TestUpdateAutoInstallsAtFourWhenQuiet` (the replace happens at 04:00 and the daemon stops), `TestUpdateWaitsForLogin` (a pending login moves it by 15 minutes), `TestUpdateReportOnly` (macOS, flag off, not writable: nothing replaced), `TestUpdateDevNeverInstalls`, `TestUpdateErrorKeepsRunning`, `TestUpdateCommand` (each outcome's exact line). And one end-to-end test in `daemon/e2e_test.go` (add it to the files): `TestRestartKeepsSession` — log in to the fake portal, let a refresh rotate the session cookie, stop the daemon through the update path, start a new daemon on the same state directory: the service is `connected` again after recovery without a new login, and the request carries the rotated cookie, not the first one.

**Accept:** `GOPROXY=off go test -race -count=1 ./...` and `sh scripts/check-imports.sh`

## E15-T3. The dashboard shows the update status

**Files:** `dashboard/dashboard.go` (options), `dashboard/services.go` (or the file of the services page), `dashboard/templates/services.html`, `dashboard/static/style.css`, their tests, `daemon/daemon.go` (passes the accessor).

**Do**

1. When `Latest` is newer than `Current`, the services page shows a box at the top: `Version vX is available (you run vY).` and, by mode: auto with a pending tag → `It installs itself tonight at 04:00.`; report on macOS → the brew command in `<code>` with the existing copy button; report otherwise → `tara-brokerd update`. With an `Error` from the last check: `The last update check failed: <Error>` in the `.warning` style.
2. The footer of every page shows the running version (`tara-brokerd vY`).

**Tests:** `TestUpdateBoxAuto`, `TestUpdateBoxMacOS`, `TestUpdateBoxHiddenWhenCurrent`, `TestUpdateBoxError`, `TestFooterShowsVersion`.

**Accept:** `GOPROXY=off go test -race -count=1 ./dashboard/ ./daemon/` and `sh scripts/check-imports.sh`

## E15-T4. A connected session past its expiry ends by the clock; failed refreshes are logged

Found on the owner's daemon, 2026-12-15: the health session's refresh failed with `upstream_failure` from about 01:20 on, every retry failed the same way, and the service stayed `connected` for 17 hours with an expiry of 01:25 in the past. Every operation and `Rediscover` was refused with "session about to expire"; the log said nothing. **Cause, found the same day:** GovSSO ends a web session 12 hours after the TARA authentication, however often it is refreshed (e-gov/GovSSO-Session: `application.yml` `session-max-duration-hours: 12`, enforced in `HydraService.validateSessionMaxAgeNotReached` on every refresh; the hook answers 400, which Hydra turns into `server_error` 500). The portal relays it as a 500 from `/sso/refresh`. Seen twice on our sessions; the public specification does not state it. The daemon logged in at 13:11 and the refreshes failed from about 01:20; the old command-line tool logged in at about 14:20 the day before and its refresh got `HTTP 500` from `/sso/refresh` at 02:06. Terviseportaal answers a refresh past that limit with 500, not 401, so the plugin rightly calls it an upstream failure; the core then never asked the portal's own session check. At start-up, recovery already ends a stored session whose expiry has passed (`readStoredSession`, reason `expired`); the worker of a running daemon must do the same.

**Files:** `tara/worker.go`, `tara/refresh.go`, `tara/expiry.go`, `daemon/daemon.go`, `tara/refresh_test.go`, `tara/clockexpiry_test.go`, `tara/execute_test.go`, `tara/recovery_test.go`, `docs/health-portal.md` (one line under the session facts: GovSSO caps a session at 12 hours from the TARA login whatever the refreshes, per the GovSSO-Session source; past it `/sso/refresh` answers 500; observed twice on 2026-12-14/15).

**Do**

1. `next`: a `StateConnected` service whose `sess.expiresAt` is not after now gets a new action, before `actRefresh`: the worker calls `c.expire(s, gen, "expired")` for that session (through the snapshot's generation, like every other action). `waitUntil` also considers `sess.expiresAt`, so an idle worker wakes for it without any other event.
2. `refresh`: every failed attempt is logged at `Warn` with the service name, the error code and the delay until the next attempt (`refresh failed`, `service`, `code`, `retry_in`); never a body, a cookie or a personal code. A session ended by the clock is logged at `Warn` as `session expired by the clock` with the service name. A successful refresh after failures is logged at `Info` once.
3. A refresh that fails with any other error (the `default` branch, an upstream failure) also asks `confirmExpiry` once, before scheduling the retry: the portal's session check (`Liveness`) is the authority, so a session it declares dead is ended at once instead of being retried until the clock runs out. A check that cannot tell (an upstream failure of its own, such as a 500 or a timeout while the portal is being deployed) leaves the session to the retry and to step 1, as today: **only a positive "dead" from the session check ends a session early** (owner, 2026-12-15: portals deploy and hang now and then, 5xx is retried).
4. The log line of a failed refresh also carries `error` = the error's text: plugin errors are fixed sentences plus at most a status code (service contract, rule 7), so this is safe and says which status the portal gave.
5. Nothing else changes: a refused refresh still goes through `confirmExpiry`, and a failure before the expiry is still retried with backoff.

**Tests:** `TestConnectedSessionExpiresByClock` (fake clock and a plugin whose refresh always fails with an upstream error: before the expiry the session is retried and stays connected; at the expiry the state is `not_connected` with reason `expired`, the row is gone, a pending job is answered `not_connected`, a waiting `Rediscover` is answered), `TestExpiryWakesIdleWorker` (no refresh due before the expiry because of a long backoff: the worker still ends the session at the expiry), `TestUpstreamRefreshFailureAsksLiveness` (refresh fails with an upstream error, Liveness answers expired: the session ends at once with reason `expired`; Liveness answers alive: retried; Liveness answers 500 or times out: kept and retried with the usual backoff, and a later refresh that works brings it back to normal with `LastError` cleared), `TestRefreshFailureIsLogged` (the four attributes; a response body the fake portal sends must not appear in the log), `TestRefreshSuccessAfterFailureLogged`.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/...` and `sh scripts/check-imports.sh`

## E15-T5. The dashboard does not show green for a session that is failing

The owner saw a green "Connected" for 17 hours while every refresh failed (see E15-T4). `tara.Status` already carries what is needed: `State`, `ExpiresAt`, `RefreshedAt`, `LastError`.

**Files:** the file that builds the services page view (`dashboard/services.go` or `dashboard/dashboard.go`), `dashboard/templates/services.html`, `dashboard/static/style.css`, their tests.

**Do**

1. A connected service whose `LastError` is not empty is shown as **degraded**: `data-state="degraded"`, the dot and the label in the `.warning` colour (amber), the label `Connected, refresh failing`, and under the details one sentence: `The last refresh that worked was at <RefreshedAt>. The session ends at <ExpiresAt> unless a refresh works before then.` (local time, the page's format). The existing `Last error: <code>` line stays.
2. A connected service whose `ExpiresAt` is already past (a state E15-T4 makes short-lived, but the page must not lie in between) is shown as `Expired` in the danger colour with the `Connect` link, not as connected.
3. Green (`connected`) only when connected, `LastError` empty and `ExpiresAt` in the future. Everything else on the page is unchanged.

**Tests:** `TestServiceConnectedIsGreen`, `TestServiceDegradedWhenRefreshFails` (the label, the sentence with both times, `data-state="degraded"`), `TestServicePastExpiryNotGreen` (with the Connect link), each with a fixed clock.

**Accept:** `GOPROXY=off go test -race -count=1 ./dashboard/` and `sh scripts/check-imports.sh`

## Additions (SENIOR, 2026-12-15)

1. E15-T3 may also edit `dashboard/static/copy.js` (the copy button the brew command uses).

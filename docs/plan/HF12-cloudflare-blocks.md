# HF12. Tell a Cloudflare block from a portal answer

**Executor: CODER.** One task, one commit, under the plan README rules. No live traffic in tests. Owner decision 2026-12-17. Runs after HF9 (unsettled checks) and HF11 (Chrome transport).

Source: eesti.ee sits behind Cloudflare. A block or challenge from Cloudflare arrives as 403/429/503 with an HTML page. Today the plugin sees it as the portal's own status: on `userinfo` a 403 means "maybe expired", and after HF9 three such checks expire the session. A Cloudflare block must not end a session, and we must see in the log how often it happens.

## HF12-T1. Recognise Cloudflare blocks in the core's client and the login runtime

**Files:** `tara/client.go` (or the file where the session client reads responses), `tara/login_runtime.go`, `tara/errors.go` (or where codes live), `tara/expiry.go`, `tara/*_test.go`, `docs/plan/contracts.md` (one paragraph), `skills/tara-broker/SKILL.md` (one row in the error table).

**Do:**
1. A response is a Cloudflare block when its status is 403, 429 or 503 and either it carries the header `cf-mitigated`, or its `Content-Type` is `text/html` and the first 64 KiB of the body contain `cf-error-details` (not `challenge-platform`, which Cloudflare also injects into a site's own pages). Nothing else counts (a portal's own 403 behind Cloudflare stays the portal's).
2. In the core's portal client, a block never reaches the plugin: the call returns a new error code `blocked` ("the portal's firewall refused the request; retry later"), which is not `ErrExpired`/`ErrMaybeExpired`, does not start a session check, and does not count as an unsettled check (HF9).
3. In the login runtime, a block on any hop fails the attempt with the owner-facing message "the portal's firewall refused the login; try again in a minute". HF9-T2's single first-hop retry still applies before that.
4. Every block logs one WARN line: `portal firewall blocked a request service=<name> host=<host> path=<path as HF9-T2 logs it> status=<code> cf_ray=<value of the cf-ray header or empty>`. No body, cookie, query or token.
5. The router maps `blocked` to the agent like `queue_full`: "wait a little and retry once". Add the row to the skill's error table.

**Tests:** `TestCloudflareBlockByHeader`, `TestCloudflareBlockByPage`, `TestPortal403NotABlock` (a 403 JSON or a 403 HTML page without the markers stays the plugin's), `TestBlockDoesNotCountAsUnsettled` (three blocked checks leave the session connected), `TestLoginBlockedMessage`, `TestBlockLogLine` (has cf_ray, has no body or cookie).

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/... ./router/...` and `GOPROXY=off go test -race -count=1 ./...`

## Additions

- Senior scope amendment 2026-12-17 (HF12-T1): a block must be handled wherever a portal answer is classified, not only in the client. Add to the Files list: `tara/login.go`, `tara/svc.go`, `tara/login_finish.go`, `tara/recovery.go`, `tara/refresh.go`, `tara/identity.go` and their `_test.go` files. In each, a `blocked` error keeps the session as it is (no expiry, no unsettled count, no actor change) and is returned unchanged.
- Clarification to the line above: an identity switch whose outcome is unknown because the portal answer was blocked (`SwitchAmbiguous` with `blocked`) still marks the session's actor as unsettled, as the reviewer asked, and returns the original `blocked` error. "No unsettled count" means only the HF9 counter of unsettled session checks.

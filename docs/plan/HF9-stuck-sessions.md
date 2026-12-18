# HF9. Sessions that the check cannot settle, and login failures nobody can read

**Executor: CODER.** One commit per task, under the plan README rules. No live traffic in tests.

Source, live on the owner's MacBook (v0.3.2), 2026-12-17:
- From 14:30 eesti.ee answered `GET /timur/jwt/userinfo` with **403** for the stored session (log: `ERROR operation failed service=eesti code=upstream_failure endpoint=userinfo status=403`, five times in two minutes). Without cookies the same endpoint answers 400. The eesti plugin maps 403 to `tara.ErrMaybeExpired`, so the core's session check (`confirmExpiry` in `tara/expiry.go`) falls to its default branch: `upstream_failure: could not check the session`. The session stayed `connected`; the dashboard showed green while every agent call failed.
- A new eesti login then failed with "the login could not be completed". A local reproduction got **403 text/html** on the very first hop (`GET www.eesti.ee/timur/oauth2/authorization/govsso`); the next attempt got the normal 302. The daemon log has no line that says which step failed.

## HF9-T1. An unsettled session check stops being green

**Files:** `tara/expiry.go`, `tara/svc.go`, `tara/recovery.go`, `tara/*_test.go`, `docs/plan/contracts.md` (one paragraph)

**Do:**
1. Count, per session, consecutive session checks that end in the default branch of `confirmExpiry` (no verdict). Any settled check (alive, or `ErrExpired`) resets the count.
2. On the third unsettled check in a row within 10 minutes, expire the session exactly as `ErrExpired` does (`c.expire(s, gen, "unsettled")`), and log one WARN line `session check could not be settled three times; treating the session as expired service=<name>`.
3. The operation that triggered the third check returns `not_connected` (the agent's "ask the owner to log in"), not `upstream_failure`.
4. Document the rule in `contracts.md` next to the session-check contract.

**Tests:** `TestUnsettledChecksExpire` (three 403 verdicts → state `not_connected`, the third call answers `not_connected`), `TestSettledCheckResetsCount` (two unsettled, one alive, two unsettled → still connected), `TestUnsettledWindow` (three unsettled spread over more than 10 minutes → still connected).

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/... ./services/...`

## HF9-T2. Say where a login failed, and retry a first-hop 403 once

**Files:** `tara/login.go`, `tara/login_runtime.go`, `tara/client.go`, `tara/login_finish.go`, `tara/*_test.go`

**Do:**
1. When an attempt fails, log one WARN line: `login failed service=<name> method=<method> step=<host><path> status=<code> reason=<the owner-facing message>`. Never a query string, body, cookie, token, personal code or phone. If the failure had no HTTP answer, `status=0` and the error class.
2. In the runtime, if the **first** request of an attempt answers 403 with `text/html`, wait one second (the runtime's clock) and repeat it once with a fresh request. No other retries.

**Tests:** `TestLoginFailureLogLine` (the line names host and path, and none of the forbidden values appear), `TestFirstHop403RetriedOnce` (403 then 302 → the attempt goes on; 403 twice → fails with one retry, two requests total), `TestLaterHop403NotRetried`.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/...`

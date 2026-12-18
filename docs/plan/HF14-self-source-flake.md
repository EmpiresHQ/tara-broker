# HF14. A flaky self-identity timestamp test

**Executor: CODER.** One task, one commit, under the plan README rules. Same class as HF8 (tests must not race the fake clock).

Source: on 2026-12-17 the full gate on branch task/E19-T10b failed once:

```
--- FAIL: TestReportedSelfMatchesPrincipal/login
    observations_test.go:332: identity source first/last seen = 1767268802/1767268802, want 1767268803/1767268803
```

It passed 15/15 when rerun alone. The test reads `p.Clock.Now()` after `runPortalLogin` returns and expects the identity source to carry exactly that second; something (a login step, poll or timer driven by the fake clock) can still move the clock after the identity was written.

## HF14-T1. Make the self-source timestamp tests deterministic

**Files:** `tara/observations_test.go`, and only if the shared helper is the cause, `tara/login_test.go` or the file that defines `runPortalLogin` / `newSelfLoginTest`. No production file.

**Do:**
1. Find what moves the fake clock between the identity write and the assertion (read `runPortalLogin`, `newSelfLoginTest`, the login runner's clock use). Write the cause in the commit message.
2. Fix the test, not production: capture the expected time at the point the identity is written (for example the clock value when the `complete` hook runs), or wait for the known final step before reading the clock, as HF8 did. Do not loosen the check to a range unless the cause is a legitimate later tick, and say so if you do.
3. Apply the same fix to every other subtest or test in `tara/` that compares a stored timestamp to `p.Clock.Now()` read after `runPortalLogin` (grep `checkSelfSource` and `Clock.Now().Unix()` after login).

**Tests:** `GOPROXY=off go test -race -count=50 -run 'TestReportedSelf' ./tara/` passes; so does `-count=3` of the whole `./tara/` package.

**Accept:** the two commands above and `GOPROXY=off go test -race -count=1 ./...`.

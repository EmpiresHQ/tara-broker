# HF8. Login tests that race the fake clock

**Executor: CODER.** One task, one commit, under the plan README rules. No live traffic. No production code changes, unless a test proves a real bug (then stop and write QUESTIONS.md).

Source: the v0.3.1 release build failed once on `TestLoginTimeout` (`tara/login_test.go:395`: "a login past its deadline ended with \"the login could not be completed\", want \"the login timed out\""). It passes locally. Earlier, E19-T4 had the same kind of flake in `TestViewSnapshots` and `TestLoginSelectionReadsProviderOutsideLock`.

Cause: the test starts a login, whose runner works in its own goroutine, and moves the fake clock past `LoginTimeout` at once. If the runner has not yet registered its deadline timer (it is still inside a request to the fake portal), that request fails on the expired context with the generic message instead of the timeout message. `TestPollAfterDeadlineTimesOut` already does it right: it waits with `p.WaitRequest(t, http.MethodPost, "/auth/sid/qr-code/init")` before it moves the clock.

## HF8-T1. Wait for a known step before moving the clock

**Files:** `tara/*_test.go`, and other `*_test.go` files that drive a login with the fake clock (`dashboard/`, `daemon/`, `cmd/tara-brokerd/`). Test helpers in `tara/taratest/` or `testutil/fakeportal/` only if a wait helper is missing.

**Do:**
1. Find every test that starts a login (or another goroutine that registers timers) and then calls `Clock.Advance` / `AdvanceUntil` without first waiting for the goroutine to reach a known point (a request seen by the fake portal, a view state, a registered waiter). Make each one wait first, like `TestPollAfterDeadlineTimesOut`.
2. If the fake clock offers no way to wait until the runner has registered its timer, add the smallest helper (for example: wait until the clock has N pending waiters) and use it.
3. Do not loosen any assertion and do not add sleeps.
4. In the commit message, list the tests you changed and how each one failed before (run with `-count=30`).

**Accept:**
- `GOPROXY=off go test -race -count=30 -run 'Login|QR|Poll|Timeout|View|Selection|Deadline' ./tara/...` passes 30/30.
- The same with `./dashboard/... ./daemon/... ./cmd/...` and `-count=10`.
- `GOPROXY=off go test -race -count=1 ./...`

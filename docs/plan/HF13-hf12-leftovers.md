# HF13. Remove HF12 leftovers

**Executor: CODER.** One task, one commit, under the plan README rules. Source: Fable review of HF9–HF12 (`/root/.cache/tara-broker-plan/reviews/ponytail-hf9-12-3158699.md`, finding 4). Behaviour must not change.

## HF13-T1. Delete helpers that repeat Go or other code

**Files:** `tara/client.go`, `tara/client_test.go`, `tara/login_runtime.go`, `tara/login_runtime_test.go`, `tara/login_finish.go`, `tara/login_finish_test.go`, and any `tara/*_test.go` that calls `completePortal`.

**Do:**
1. Delete `headerCarries` and `headerValue` in `tara/client.go`; use `http.Header.Get` / `Values`, which already ignore case.
2. Delete `safePaths` in `tara/login_runtime.go`: every part of a safe path is in `safeSegments`, so the loop below gives the same path.
3. Delete `cloudflareBlockPrefix` in `tara/login_runtime.go`: `isCloudflareBlockPage` already cuts the body to 64 KiB.
4. Delete `completePortal` in `tara/login_finish.go` if only tests call it; move those tests to the production path they stand for, or delete them if another test already covers that path.
5. Keep `SetProxy(http.ProxyFromEnvironment)` in `daemon/daemon.go` (explicit on purpose).

**Tests:** no new tests; every existing test that checked these behaviours still passes unchanged (except the `completePortal` callers from Do 4).

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/...` and `GOPROXY=off go test -race -count=1 ./...`; `git diff --stat` shows more lines removed than added.

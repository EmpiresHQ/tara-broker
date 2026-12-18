# HF10. Password tests pay the production PBKDF2 cost

**Executor: CODER.** One task, one commit, under the plan README rules. No live traffic. No behaviour change in production.

Source (measured 2026-12-17): `go test -race ./dashboard/` takes 140–230 s, most of the suite's wall time. The top-level tests that hash or check a password take 140 s of it under `-race` (`TestShortPasswordRejected` 22.7 s, `TestWrongPassword` 16.4 s, `TestPasswordNotInAudit` 9.7 s, `TestHashesDiffer` 8.5 s, …). Cause: every hash and every check runs PBKDF2-SHA256 with the production 600 000 iterations (`dashboard/password.go`), including the fixtures' admin hash checked on every test login. `CheckPassword` already reads the iteration count from the stored hash, so a hash made with fewer iterations still verifies.

## HF10-T1. Cheap hashes in tests, production unchanged

**Files:** `dashboard/password.go`, `dashboard/setup.go`, `dashboard/dashboard.go` (Options), `dashboard/*_test.go`, `cmd/tara-brokerd/*_test.go` and `daemon/*_test.go` only where they seed or check admin hashes.

**Do:**
1. Split the hash into an unexported `hashPassword(password string, iterations int)`. `HashPassword(password)` keeps its signature and calls it with `passwordIterations` (600 000).
2. Add `Options.PasswordIterations int` to the dashboard: 0 means `passwordIterations`; a value from 1 to 999 is refused by `New` with an error. Tests pass 1 000. The dashboard's setup and password-change handlers hash with the configured count. The daemon never sets it.
3. Test fixtures build their admin hash with `hashPassword(testPassword, 1000)` (or an equivalent constant hash string with 1 000 iterations) instead of a 600 000-iteration hash; dashboard tests construct the dashboard with `PasswordIterations: 1000`.
4. Keep one test, `TestProductionIterations`, that hashes through `HashPassword` and through a dashboard built with zero `PasswordIterations`, and asserts the stored hash says `pbkdf2-sha256$600000$`. It is the only test that pays the full cost.
5. No mutable package-level state (README rule 9).

**Accept:**
- `GOPROXY=off go test -race -count=1 ./dashboard/` finishes in under 60 s on this machine (report the before and after times in the commit message).
- `GOPROXY=off go test -race -count=1 ./...`

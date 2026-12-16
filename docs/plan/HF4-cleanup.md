# HF4. Cleanup from the ponytail review and audit (owner, 2026-12-16)

**Executor: CODER.** Each numbered task is one branch and one commit, under the plan README rules. Sources:
- `R`: `/root/.cache/tara-broker-plan/reviews/ponytail-2026-12-16-568e176.md`
- `A`: `/root/.cache/tara-broker-plan/reviews/audit-2026-12-16-568e176.md`

Read the cited finding before each task: it names the lines, the fix and the tests.

**Common rules:**
- **Every task is behaviour-preserving.** Observable behaviour, error texts, audit rows and wire bodies stay identical. Existing tests pass unchanged, except tests a step says to delete, merge or move.
- **No contract change.** A new shared helper name, where a step allows one, is added to `docs/plan/contracts.md` section 7 in the same commit.
- **Do not touch** the files E18-T5..T8, E19 or E20 own for these items: `tara/core.go`, `tara/svc.go`, `daemon/daemon.go`, `internal/portalgen/`, `catalog/`, `services/*/portal.go`. Audit findings 2, 10, 11 and the `adoptSession` part of A7 belong to E20 and are not here.
- **Accept** for each task is `GOPROXY=off go test -race -count=1` on the packages it touches, plus the four gates.

## HF4-T1. Control socket and login command (R5, R11, R12)

**Files:**
- `daemon/control.go`, `daemon/control_test.go`
- `cmd/tara-brokerd/login.go`, `cmd/tara-brokerd/login_test.go`
- `docs/control-socket.md`, `docs/plan/E16-cli-login.md` (only the probe sentences)

**Do:**
1. Remove the live-socket dial probe, keep the "is a socket" check. `store.Open`'s directory lock already stops a second daemon. Delete `listenControlSocketWithDial`, `TestControlLiveSocketFails` and `TestControlDialErrorOtherThanRefusedKeepsSocket`. Add `TestSecondDaemonStopsAtStoreLock` if no existing test covers it.
2. Export `daemon.ControlSocketPath(stateDir)` and use it from `login`.
3. Drop the duplicated close-then-cancel blocks, the unused `loginEvent` fields and the one-field struct (R11).

## HF4-T2. Manifest and policy (R6, R10)

**Files:** `service/manifest.go`, `service/manifest_test.go`, `tara/policy.go`, `tara/policy_test.go`.

**Do:**
1. Delete both `isNilValue` functions and their typed-nil cases. Use plain `!= nil`.
2. Delete `snapshotProvider` and `copyOffers` and that part of `TestPolicyCopies`. Keep the copies of the policy's own slices.

## HF4-T3. health requests and test table (A5, A1)

**Files:** `services/health/service.go`, `tools.go`, `tools_record.go`, `tools_registry.go`, `tools_basic.go` and the `services/health/*_test.go` files named in A1.

**Do:**
1. Add one `send(ctx, client, req, badRequestError)` and one `decodeOne(body, v)`. Turn `collectAppointments` into a `collectResults` call with a per-item function.
2. Delete the six `Test*UnknownArgument` tests; conformance covers them. Merge the `OtherErrorFailsTool`, `ResultTooLarge` and `MaybeExpiredFailsTool` copies into one table test with one row per tool. Keep "which call fails" as a loop over the endpoints.
3. Keep every exact-output, ResourceDenied, UnreadableAnswer and NotTheAnswer test as it is.

## HF4-T4. eesti handlers (A3)

**Files:** `services/eesti/tools_person.go`, `tools_tracker.go`, `service.go`, `identity.go` and their tests.

**Do:**
1. Add `noArguments(handler)` and `personBody(...)`. Make the seven blocks in `tools_person.go` one table loop.
2. Share the from/to period parsing between `handleDataUse` and `handleSickLeave`. Merge the three GET functions.
3. Keep the `userinfo` company check at the start of every tool.

## HF4-T5. fines one call (A16)

**Files:** `services/fines/tools.go`, `services/fines/tools_test.go`. One `fineCall(...)` for reading and confirming.

## HF4-T6. Release version rule in one place (A4)

**Files:**
- `update/update.go`, `update/update_test.go`
- `daemon/updates.go`, `daemon/updates_test.go`
- `dashboard/services.go`, `dashboard/services_test.go`
- `cmd/tara-brokerd/main.go`, `cmd/tara-brokerd/main_test.go`

**Do:**
1. Export `update.IsRelease`. The daemon fills `dashboard.UpdateStatus.Newer` and the formatted version texts; the dashboard does not parse versions.
2. `main.go` uses `daemon.UpdateCommandOptions` directly.
3. Comparison cases that are tested through the dashboard move to the daemon tests.

## HF4-T7. Small dashboard and router helpers (A6)

**Files:** `dashboard/api.go`, `dashboard/tokens.go`, `dashboard/services.go`, `router/tools_call.go`, `router/tools_meta.go`, `service/` (one `FindTool`), `tara/types.go` (one `Status` method for the principal id), and their tests. Apply the six replacements A6 lists.

## HF4-T8. One "confirmed identities" read in the dashboard (A8)

**Files:** `dashboard/tokens.go`, `dashboard/services.go`, `dashboard/api.go` and their tests.

**Do:**
1. Add one method that returns the confirmed identities, or "changed", or "failed". The five callers keep their own messages.
2. `parseGrants` calls it once per service.
3. Keep `serviceActors` accepting not-connected services and `grantServices` telling "changed" from "not connected".
4. The router keeps its copy.

**Risk:** medium. The four tests named in A8 must pass unchanged.

## HF4-T9. Login and token creation once (A12)

**Files:** `dashboard/auth.go`, `dashboard/api.go`, `dashboard/tokens.go` and their tests.

**Do:**
1. Add `d.tryLogin(password)` and `d.createToken(label, grants)`; each route writes its own answer. Add one shared token-by-id lookup.
2. `tryLogin` holds `auth.cred` from the hash read until the attempt ends.
3. A revoked token stays revocable without an error and stays non-editable.

**Risk:** medium, this is the password path. The seven tests named in A12 must pass unchanged.

## HF4-T10. Store grants in one query (A9)

**Files:** `store/tokens.go`, `store/audit.go`, `store/actors.go` and their tests.

**Do:**
1. Read grants with one `LEFT JOIN grant_tools`, keeping `nil` (every tool) distinct from an empty list.
2. Use `s.write`/`s.read` where a method does nothing else under the lock.

## HF4-T11. Code only tests use (A7, without `adoptSession`)

**Files:** `daemon/listen.go`, `daemon/config_test.go`, `dashboard/deps.go`.

**Do:**
1. Delete `listen` and point `TestListenClosesFirstOnFailure` at `listenResolved`.
2. Delete `dashboard/deps.go`.

## Additions (senior, 2026-12-16)

**HF4-T6 runs later.** It runs after E18 has merged, on master, as the first task before E19, keeping its ID HF4-T6.
- Its Files list also includes `dashboard/dashboard.go` (the `UpdateStatus` declaration only, plus `pd.Version = d.update().Current` in `render`) and `daemon/daemon.go` (the daemon-to-dashboard `UpdateStatus` conversion only). The common "Do not touch" rule does not cover these two changes.
- HF4 runs T1-T5 and T7-T11 first.

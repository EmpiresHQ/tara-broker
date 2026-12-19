# E20. Per-portal lifetimes, scoped operations and conformance

**Executor: CODER** after E16-T3h, except the T4 evidence prerequisite. Read `contracts.md` and the assigned row. Each CODER row is one branch and one commit under the plan README rules, including Red, Green, Refactor and all four repository checks in addition to **Accept**. Use only synthetic fixtures, the injected clock and local fakes. A listed test file may be created. No live traffic.

## Open questions

- Before T4 the SENIOR must confirm the actual host, domain, Secure flag and path for legacy cookies, especially fines SESSION, from sanitized evidence. Is every required path covered? Record it in the affected portal test fixtures in T4 or put a correction in the contract first. Keep a portal out of the stricter cutover while evidence is missing.

## Decisions (owner, 2026-12-16)

- One session worker per portal. Reauthentication never follows merely from a failed refresh. Restart revalidates the last saved identity and the remaining budget.
- Review every built-in. In-process Go has host privileges. The import rules and scoped clients prevent mistakes and support review. Unreviewed code stays out of builds.
- E11 fine acknowledgement remains the one labelled read-grant effect. Clinical messages require E10/E13 write permission for the chosen tool. A write may have taken effect when its answer is lost. No layer automatically repeats it.

---

## E20-T1. Persist one coherent snapshot

**Goal** — Keep the original authentication time and binding across rotations and restarts.

**Files:** `store/store.go`, `store/store_test.go`, `store/schema.go`, `store/schema_test.go`, `store/sessions.go`, `store/sessions_test.go`, `tara/persist.go`, `tara/persist_test.go`, `tara/svc.go`, `tara/svc_test.go`, `tara/session.go`, `tara/session_test.go`, `tara/login_finish.go`, `tara/login_finish_test.go`, `tara/recovery.go`, `tara/recovery_test.go`, `tara/identity.go`, `tara/worker.go`, `tara/core.go`, `tara/core_test.go`, `daemon/care_test.go`, `daemon/daemon_test.go`.

**Do**

1. Apply v6. Extend all session scans and login paths, including guarded agent save. Choose attempt start as conservative anchor. Infer legacy binding only for a single historic route and use created_at minus LoginTimeout. Reject unknown, removed or ambiguous routes.
2. Introduce UpdateSessionState for one existing row under generation guard, preserving anchor and creation. Keep durable pre-switch unsettled write. Flush even on errors. Failed save retains dirty flags and blocks operations pending bounded retry.

**Tests:** `TestLegacySingleBinding` preserves conservative anchor. `TestWrongBindingDropped` covers removed and ambiguous. `TestRotatedCookieAtomic` reads new cookie with shorter bound after reopen. `TestDirtyRetry` blocks tools and cannot resurrect a deleted row.

**Accept:** `GOPROXY=off go test -race -count=1 ./store ./tara/... && sh scripts/check-imports.sh`

**Do not** hold a DB transaction over network calls or reset time during refresh.

## E20-T2a. Compute effective deadlines

**Goal** — Use the earliest valid estimate, provider cap and portal cap everywhere.

**Files:** `tara/types.go`, `tara/types_test.go`, `tara/policy.go`, `tara/policy_test.go`, `tara/worker.go`, `tara/worker_test.go`, `tara/refresh.go`, `tara/refresh_test.go`, `tara/expiry.go`, `tara/expiry_test.go`, `tara/recovery.go`, `tara/recovery_test.go`, `tara/login_finish.go`, `tara/login_finish_test.go`, `tara/session.go`, `tara/session_test.go`, `tara/svc.go`, `tara/svc_test.go`, `tara/broker.go`, `tara/broker_test.go`, `tara/core.go`, `tara/core_test.go`, `tara/taratest/conformance.go`, `tara/taratest/conformance_test.go`.

**Do**

1. Move Refresh to optional Refresher. Require it for Renew. Add the policy time calculation from §6 and the status basis. Apply on login, recovery, adoption, maintenance and liveness. Update CheckProvider to require refresh cases only for Renew and maintain legacy fixture behavior.
2. Clamp to anchor plus each applicable positive maximum. Refuse missing time without configured estimate, retain valid shorter bounds and stop serving at expiry. Keep expiry ahead of queue work.

**Tests:** `TestHardCapSurvivesRestart` covers 12 h and earlier portal deadline. `TestLivenessCannotRevivePastCap` covers clock jump. `TestMissingRefresher` rejects Renew without proof. `TestEstimateUsesClock` checks zero-time fallback.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/... ./services/... && sh scripts/check-imports.sh`

**Do not** assume every TARA route uses GovSSO or extend from an error.

## E20-T2b. Schedule only authorized maintenance

**Goal** — Remove zero-time busy loops and back off when expiry cannot advance.

**Files:** `tara/worker.go`, `tara/worker_test.go`, `tara/refresh.go`, `tara/refresh_test.go`, `tara/expiry.go`, `tara/expiry_test.go`, `tara/recovery.go`, `tara/recovery_test.go`, `tara/session.go`, `tara/session_test.go`, `tara/svc.go`, `tara/svc_test.go`.

**Do**

1. Implement explicit next-action presence. Renew at expiry less margin with RetryMin floor. Probe via Liveness on interval. Passive has no maintenance timer. Suppress work at a controlling absolute cap where renewal cannot help.
2. Back off no-progress and transport failures without advancing success time. Keep previous usable bound or shorter valid observation. Distinguish confirmed expiry, estimate exhaustion and recovery failure. Use ErrMaybeExpired confirmation on 401/403. No serving after estimated deadline.

**Tests:** `TestNoAdvanceBackoff` checks next time and stable success timestamp. `TestPassiveNoTimerLoop` observes no maintenance under frozen clock. `TestProbeNoRenewalClaim` checks liveness only. `TestTransientFailureNoExpiry` keeps eligible time until bound.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara && sh scripts/check-imports.sh`

**Do not** infer owner consent for probe traffic from an SPA timer.

## E20-T3. Apply the policy on operation paths

**Goal** — Handle short budgets and the legacy fines estimate explicitly.

**Files:** `tara/execute.go`, `tara/execute_test.go`, `tara/actors.go`, `tara/actors_test.go`, `tara/identity.go`, `tara/identity_test.go`, `tara/refresh.go`, `tara/refresh_test.go`, `tara/broker.go`, `tara/broker_test.go`, `services/fines/service.go`, `services/fines/service_test.go`, `services/fines/portal.go`, `services/fines/portal_test.go`, `tara/taratest/conformance.go`, `tara/taratest/conformance_test.go`, `dashboard/services.go`, `dashboard/services_test.go`, `dashboard/templates/services.html`.

**Do**

1. Use a common budget guard before calls and discovery. Never invoke Refresh from Passive or Probe. Preserve MinOpBudget, reserve, switch timeout and unsettled handling.
2. Return zero expiry on a live fines check and estimate from the injected clock. Keep null/empty personal code distinct from missing. Preserve existing concrete tests with updated clock assertions. Show estimated versus reported/capped time with existing degraded colors.

**Tests:** `TestFinesEstimatedExpiry` checks 14 min and 9 min probe. `TestPassiveShortBudget` rejects without refresh. `TestDiscoveryNoImplicitRenewal` covers all modes. `TestExpiryBasis` shows warning and basis together.

**Accept:** `GOPROXY=off go test -race -count=1 ./... && sh scripts/check-imports.sh`

**Do not** use RealClock in a plugin or hide short budgets from callers.

## E20-T4. Enforce receipt and promotion rules

**Goal** — Prevent one issuer or service from setting another’s session cookies.

**Files:** `tara/jar.go`, `tara/jar_test.go`, `tara/session.go`, `tara/session_test.go`, `tara/login_runtime.go`, `tara/login_runtime_test.go`, `tara/login_finish.go`, `tara/login_finish_test.go`, `tara/recovery.go`, `tara/recovery_test.go`, `tara/client.go`, `tara/client_test.go`, `services/health/portal.go`, `services/health/portal_test.go`, `services/eesti/portal.go`, `services/eesti/portal_test.go`, `services/fines/portal.go`, `services/fines/portal_test.go`, `store/cookie.go`, `store/cookie_test.go`.

**Do**

1. After evidence gate apply exact issuer, host/domain, path, prefix, Secure, expiry, count and size checks at receipt, promotion, rotation and reload. Persist trusted issuer alongside accepted cookies. For legacy rows accept only unambiguous exact-host compatible rules. Drop unusable sessions safely.
2. Keep intermediate cookies in the attempt only. Handle deletion, renewal and required-cookie loss. Use isolated jars across services and tests with two origins sharing a parent.

**Tests:** `TestSameNameDifferentIssuers` prevents overwrite. `TestParentCookieRejected` blocks sibling injection. `TestNoCrossPortalJar` separates same-host plugins. `TestTimurRotation` survives restart with both paths. `TestRequiredDeletion` refuses reuse.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/... ./services/... ./store && sh scripts/check-imports.sh`

**Do not** promote all host-compatible cookies or guess a path.

## E20-T5a. Constrain client transport

**Goal** — Make real and fake HTTP enforce the same limits and header rules.

**Files:** `tara/types.go`, `tara/types_test.go`, `tara/check.go`, `tara/check_test.go`, `tara/client.go`, `tara/client_test.go`, `tara/taratest/client.go`, `tara/taratest/client_test.go`, `tara/taratest/broker.go`, `tara/taratest/conformance_test.go` (fixture headers only), `tara/actors.go`, `tara/identity.go`, `tara/unsettled.go`, `services/health/endpoints.go`, `services/health/endpoints_test.go`, `services/health/service.go`, `services/health/service_test.go`, `docs/plan/contracts.md`, `docs/plan/E20-session-policy.md`.

**Do**

1. Apply the §5 allowlist and budget in the common checker. Reject forbidden and duplicate headers, traversal, redirects and undeclared arguments. Synthesize Origin only when declared. Strip sensitive response headers after jar processing.
2. Cap encoded input, decoded replies including errors and operation request count. Scope clients to callback and context, closing on panic too. Keep existing health subject-header and content-negotiation cases.

**Tests:** `TestHeaderSmugglingRejected` checks mixed-case duplicate and cookie. `TestNoSetCookieVisible` sees jar rotate only. `TestReplyLimit` checks compressed errors and request quota. `TestClosedClientCannotSend` includes panic.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/... ./services/health && sh scripts/check-imports.sh`

**Do not** expose a generic transport or follow data redirects.

## E20-T5b. Separate logical POST operations

**Goal** — Validate exact typed payloads before dispatch on shared paths.

**Files:** `tara/types.go`, `tara/types_test.go`, `tara/check.go`, `tara/check_test.go`, `tara/client.go`, `tara/client_test.go`, `tara/taratest/client.go`, `tara/taratest/client_test.go`, `service/service.go`, `service/service_test.go`, `service/manifest.go`, `service/manifest_test.go`.

**Do**

1. Add Endpoint.ValidateBody and require independent validators on multiplexed POST operations. Validate a frozen copy of the exact bytes going on wire. Reject duplicate argument members in service.DecodeArgs. Make validator errors fixed and safe.
2. Add synthetic FETCH versus SAVE and SAVE_PARTIAL fixtures using the same path. Preserve legitimate health search POST reads. Require body size and operation-specific mode, resource, patient fields and closed encoding.

**Tests:** `TestNoSAVEThroughRead` mutates mode, nested key, relation and duplicate key. `TestBodyCopy` checks later mutation cannot change the sent bytes. `TestRepeatedArgument` rejects duplicate keys. `TestSearchPostRemainsRead` keeps health behavior.

**Accept:** `GOPROXY=off go test -race -count=1 ./service ./tara/... ./services/... && sh scripts/check-imports.sh`

**Do not** authorize by verb alone or expose arbitrary JSON to MCP.

## E20-T6a. Bind a client to the selected tool

**Goal** — Give each handler only its own authorized effects.

**Files:** `service/service.go`, `service/service_test.go`, `service/manifest.go`, `service/manifest_test.go`, `tara/types.go`, `tara/types_test.go`, `tara/check.go`, `tara/check_test.go`, `tara/broker.go`, `tara/broker_test.go`, `tara/execute.go`, `tara/execute_test.go`, `tara/client.go`, `tara/client_test.go`, `tara/taratest/client.go`, `tara/taratest/client_test.go`, `tara/taratest/broker.go`, `tara/taratest/broker_test.go`, `tara/taratest/conformance.go`, `tara/taratest/conformance_test.go`, `router/tools_call.go`, `router/tools_call_test.go`.

**Do**

1. Add AgentWriteTool, OnlyTool, Effect, ToolName and Write per contract. Compile endpoint references against exact tools. Hand out restricted clients only after execution-time Authorize and subject verification. Service mode excludes tool writes. A named write may read declared context.
2. Populate hooks from the selected Tool after E13 checks. Preserve queue-time reload, handler expiry and FakeClient parity. Pass named authority through conformance tests including multiple responses on one path.

**Tests:** `TestReadCannotWrite` covers unrestricted read and spoofed MCP metadata. `TestNamedWriteOnly` denies another write and maintenance. `TestGrantRevokedInQueue` blocks any handler request. `TestFakeEnforcesSamePolicy` checks names and effects.

**Accept:** `GOPROXY=off go test -race -count=1 ./... && sh scripts/check-imports.sh`

**Do not** let a write grant call refresh, switch or another write endpoint.

## E20-T6b. Account for ambiguous writes

**Goal** — Preserve evidence of delivery without replaying or auditing message bodies.

**Files:** `service/service.go`, `service/service_test.go`, `tara/execute.go`, `tara/execute_test.go`, `tara/client.go`, `tara/client_test.go`, `tara/errors.go`, `tara/errors_test.go`, `router/tools_call.go`, `router/tools_call_test.go`, `tara/taratest/client.go`, `tara/taratest/client_test.go`, `tara/taratest/conformance.go`, `tara/taratest/conformance_test.go`.

**Do**

1. Add §7 delivery outcomes. Keep existing response wrapper. Preserve partial success with receipt, distinguish definitive rejection and delivery unknown, including timeout after dispatch. Audit fixed outcome via Finish even after caller departure. Audit failures withhold result. No automatic retry after dispatch.
2. Add synthetic named write with two stages. Test read-only token, wrong limited grant, accepted receipt, uncertain follow-up and lost first response through router. Never store args, text, provider response or receipt in audit.

**Tests:** `TestWriteAuditNoBody` scans successful, denied and failed rows plus logs. `TestTimeoutAfterSendOneRequest` counts exactly one dispatch. `TestPartialReceipt` preserves accepted ID with partial audit. `TestWriteAuditFailure` refuses delivery of result without retry.

**Accept:** `GOPROXY=off go test -race -count=1 ./router ./tara/... ./service && sh scripts/check-imports.sh`

**Do not** represent partial completion as clean success, retry writes on authentication failure or add a general retry queue.

## E20-T7. Constrain the E11 exception

**Goal** — Keep only fine able to acknowledge receipt under a read grant.

**Files:** `services/fines/endpoints.go`, `services/fines/endpoints_test.go`, `services/fines/tools.go`, `services/fines/tools_test.go`, `services/fines/conformance_test.go`, `dashboard/tokens.go`, `dashboard/tokens_test.go`, `dashboard/templates/tokens.html`, `dashboard/templates/token_edit.html`, `router/tools_meta.go`, `router/tools_meta_test.go`.

**Do**

1. Declare received and noted as OnlyTool fine. Add the fixed acknowledgment Effect on fine and validate the designated exception without extending it to ordinary reads.
2. Display effect in grant selection and tool description. Keep list read-only, preserve existing fine cases and deny undeclared operations.

**Tests:** `TestOnlyFineMayConfirm` denies list and other named tools. `TestEffectVisible` checks grant label and MCP output. `TestNoPayment` verifies no payment route or tool.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/fines ./dashboard ./router && sh scripts/check-imports.sh`

**Do not** change the owner’s read permission or create a general exception mechanism.

## E20-T8. Verify a self-only portal and contain unsafe diagnostics

**Goal** — Stop a patient mismatch before a handler sees data.

**Files:** `tara/identity.go`, `tara/identity_test.go`, `tara/types.go`, `tara/types_test.go`, `tara/recovery.go`, `tara/recovery_test.go`, `tara/execute.go`, `tara/execute_test.go`, `tara/refresh.go`, `tara/refresh_test.go`, `tara/login_finish.go`, `tara/login_finish_test.go`, `tara/errors.go`, `tara/errors_test.go`, `tara/taratest/conformance.go`, `tara/taratest/conformance_test.go`.

**Do**

1. Add SelfVerifier per §6. Reject dual identity strategies. Compare current canonical owner before every tool, at completion and recovery. No switch for self-only. On mismatch quarantine and stop, preserve pinned owner. Preserve representation flow on health.
2. Map arbitrary plugin errors, panics and refresh diagnostics to fixed local codes. Keep typed outcomes, resource denial versus confirmed expiry and E15 structured log fields. Protect existing safe messages with explicit mapping.

**Tests:** `TestChangedPatientNoHandler` observes zero tool requests. `TestAmbiguousOwnerRefused` rejects mixed roles. `TestErrorMarkerNeverLogged` scans errors and logs. `TestRepresentationStillSwitches` verifies health switch and recovery.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/... ./services/... && sh scripts/check-imports.sh`

**Do not** infer identity from a name, issue a switch for the new portals or expose upstream text.

## E20-T9a. Provide a reusable offline lifecycle kit

**Goal** — Exercise a real core and store with exact-origin local transports.

**Files:** `testutil/fakeportal/portal.go`, `testutil/fakeportal/portal_test.go`, `testutil/fakeportal/login.go`, `testutil/fakeportal/login_test.go`, `testutil/fakeportal/transport.go`, `testutil/fakeportal/transport_test.go`, `tara/taratest/portal.go`, `tara/taratest/portal_test.go`, `tara/taratest/conformance.go`, `tara/taratest/conformance_test.go`.

**Do**

1. Implement §6 transport and CheckPortal factory. Fail closed on unmatched origins with no default transport. Preserve existing health fixtures. Permit test-specific TARA callback and landing routes.
2. Drive enable, every advertised login modality, verified call, wrong subject, clock, maintenance or passive expiry, rotation, close/reopen, revoke and disable. Extend ToolCase scripts for scoped patient data and named writes. For self-only fixtures use the supplied subject in both roles. Retain the distinct principal tests for representation. Check post-dispatch ambiguity separately from pre-dispatch status mapping. Assert no secrets on failed cases.

**Tests:** `TestUnmatchedOriginDenied` makes no fallback. `TestKitFindsBrokenRenewal` catches a false expiry. `TestKitDetectsRoleSwap` detects wrong patient. `TestKitChecksEveryOffer` fails missing modality.

**Accept:** `GOPROXY=off go test -race -count=1 ./testutil/... ./tara/... ./services/... && sh scripts/check-imports.sh`

**Do not** introduce a provider dependency in taratest or real-time waits.

## E20-T9b. Exercise real grants and audit for a plugin write

**Goal** — Let a portal author prove a named effect through the actual router without touching daemon code.

**Files:** `testutil/writecheck/check.go`, `testutil/writecheck/check_test.go`, `scripts/check-imports.sh`.

**Do**

1. Implement §7 writecheck.Check against a connected local test core, fake upstream and temporary store. Use Router.Handler and in-memory HTTP requests with synthetic tokens. No production service imports. Add the test-only import row and forbid production imports of the helper.
2. Run an unrestricted read grant, a restricted nonmatching tool grant where available and a matching named write grant last. Record before/after dispatch counts, exact audit outcome, verified actor, redacted diagnostic output and no marker leakage. Seed a synthetic named write in the helper test.

**Tests:** `TestWriteCheckDeniesBeforeDispatch` sees zero mutation calls before the authorized case. `TestWriteCheckFindsLeak` detects a synthetic audit marker without printing it. `TestWriteCheckCountsPartial` checks two mutations and partial audit.

**Accept:** `GOPROXY=off go test -race -count=1 ./testutil/writecheck ./router && sh scripts/check-imports.sh`

**Do not** import the router from a portal or require a real listener.

## E20-T10a. Run the health lifecycle

**Goal** — Prove representation and recovery on the shared harness.

**Files:** `services/health/integration_test.go`, `services/health/conformance_test.go`.

**Do**

1. Adapt existing fake portal integration to the kit. Keep all existing tests.
2. Cover self, child, switch denial, ambiguous switch followed by recheck, rotated cookie and restart.

**Tests:** `TestPortalLifecycle` asserts correct actor before and after restart. `TestRecoveredChildNotAssumed` checks verified principal before rediscovery.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health && sh scripts/check-imports.sh`

**Do not** replace identity assertions with status-only checks.

## E20-T10b. Run the fines lifecycle

**Goal** — Prove SMIT and the acknowledgement exception offline.

**Files:** `services/fines/fake_test.go`, `services/fines/integration_test.go`, `services/fines/conformance_test.go`.

**Do**

1. Script SMIT, TARA and portal responses with exact origins. Include the HTTPS upgrade and SESSION rule.
2. Drive probe, acknowledgement, explicit null, malformed identity, restart and disable.

**Tests:** `TestPortalLifecycle` checks no GovSSO or payment. `TestFinesNullExpires` distinguishes absent field and explicit null.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/fines && sh scripts/check-imports.sh`

**Do not** ask a real portal to confirm a fine.

## E20-T11. Run the eesti lifecycle

**Goal** — Prove rotation and the citizen guard on restart.

**Files:** `services/eesti/fake_test.go`, `services/eesti/integration_test.go`, `services/eesti/conformance_test.go`.

**Do**

1. Implement local cookie and userinfo fixtures, including business and expired responses.
2. Drive both cookies, extension, partial failure, recovery and refusal with no company access.

**Tests:** `TestPortalLifecycle` checks earlier bound and identity. `TestRecoveryAfterJWTChange` restores rotated JWT and /timur cookie together.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/eesti && sh scripts/check-imports.sh`

**Do not** declare a company endpoint.

## E20-T12a. Scaffold one folder

**Goal** — Produce a safe pending plugin with the expected tests.

**Files:** `internal/portalgen/main.go`, `internal/portalgen/main_test.go`, `internal/portalgen/new.go`, `internal/portalgen/new_test.go`, `internal/portalgen/templates/portal.go.tmpl`, `internal/portalgen/templates/tools.go.tmpl`, `internal/portalgen/templates/fake_test.go.tmpl`, `internal/portalgen/templates/conformance_test.go.tmpl`, `internal/portalgen/templates/integration_test.go.tmpl`, `internal/portalgen/templates/README.md.tmpl`.

**Do**

1. Implement new -dir health/providers/example -id example -flow native using embedded templates and a portal.pending marker. Validate identifier, path, flow, symlinks and collisions. Create only the leaf in temporary fixture trees during tests.
2. Generate inert TODOs, one closed example tool, fake, CheckProvider and CheckPortal tests failing until filled in, evidence README and instructions to remove marker then generate.

**Tests:** `TestScaffoldFourthPortal` checks paths and zero registration while pending. `TestNoOverwrite` covers symlink, traversal and existing package.

**Accept:** `GOPROXY=off go test -race -count=1 ./internal/portalgen && sh scripts/check-imports.sh`

**Do not** run untrusted code or insert custom wiring.

## E20-T12b. Enforce contributor checks

**Goal** — Reject unsafe dependencies and missing lifecycle evidence before release.

**Files:** `internal/portalgen/main.go`, `internal/portalgen/main_test.go`, `internal/portalgen/lint.go`, `internal/portalgen/lint_test.go`, `scripts/check-imports.sh`, `.github/workflows/build.yml`, `.github/workflows/release.yml`.

**Do**

1. Run AST lint over every provider and plugin source including build-constrained files. Enforce §1 imports, selectors and forbidden constructs before tests. Keep test-only fixtures scoped by package. Require runnable TestConformance and TestPortalLifecycle for every active plugin.
2. Use go test -json output to detect missing or skipped kit results. Permit incomplete packages only during development. Include stale catalog and pending release checks. Demonstrate a synthetic fourth plugin and a second provider shared across two plugins.

**Tests:** `TestAliasedHTTPRejected` finds indirect selector and dot import. `TestNestedPackageCannotEscape` covers build tags. `TestSkippedKitFails` distinguishes pass from skipped or absent. `TestFourthPortalDiff` changes only its folder and generated file.

**Accept:** `GOPROXY=off go test -race -count=1 ./... && GOPROXY=off go run ./internal/portalgen generate -check -release && sh scripts/check-imports.sh`

**Do not** claim lint isolates hostile Go or weaken existing clock, MVP or dependency checks.

## Additions (owner, 2026-12-16): validation gaps found by the ponytail review

Do these in E20-T1's commit, before anything reads the schedule values. Source: review findings 4 and 9.
- `ValidatePolicy` (`tara/policy.go`) refuses:
  - a Probe with `Estimate > 0 && Every >= Estimate`;
  - a Renew with `MaxAge > 0 && Margin >= MaxAge`;
  - a `__Host-` cookie unless `Path == "/" && Domain == ""`.

  Add one `TestBadPolicy` row per case.
- The route path check in `authn/authn.go` runs `url.PathUnescape` on each segment once. It refuses an unescape error, `.`, `..`, or a result containing `/`. Drop the manual hex stepping it replaces. Add rows for `%2e%2e` and `%2f`.

## Additions (owner, 2026-12-16): refactors from the ponytail audit, timed to this epic

Source: `/root/.cache/tara-broker-plan/reviews/audit-2026-12-16-568e176.md`.

- **E20-T3:** the common budget guard replaces both copies (`tara/execute.go:39-90` and `tara/actors.go:303-351`, audit finding 10). `execute` calls the same function `discover` uses.
- **Before E20-T12a (the portal scaffold):** move the test helpers copied into all three portals into `tara/taratest` (finding 2). Move the portal helpers into `service/` (finding 11): `CopyEndpoints`, `CheckOp`, `CheckSize`, `DecodeOne`, `NoArguments`. Add the new names to contracts section 7. The scaffold then generates code that uses them, not copies.

## Additions (senior, 2026-12-18): E20-T1 schema-version test and the escaped-slash fixture

- Add `store/contacts_test.go` to E20-T1's files, only to move the two schema-version assertions in `TestContactMigration` from "5" to "6". From now on any task that applies a new schema version may update those two assertions the same way without asking.
- `authn/authn_test.go` belongs to E20-T1 through the owner Additions above. The positive `TestValidateBinding` case `/sso/re%2Fsume` contradicts the new rule: change it to `/sso/re%252Fsume`, which decodes once to `re%2Fsume` with no `/`, and add the refused `%2f` row.

## Additions (senior, 2026-12-18): E20-T2a adapts fixtures that outlive the GovSSO cap

The 12 h GovSSO cap is an owner decision (E18) and E20-T2a enforces it as written; it is not deferred.
- Add `services/health/integration_test.go`, `services/health/care_test.go` and `daemon/care_test.go` to E20-T2a's files, only to adapt fixtures that keep a GovSSO-bound session alive past 12 h (`dailyCareSyntheticTTL`, `TestDailyCarePass`, `TestProfileBetweenPasses`, `newRefusalHealthEnv`'s late-refusal case, `TestCareRouteEndToEnd`, `careSeedConnected`).
- Keep each test's intent (a daily care pass 24 h later, a late refusal after disable). Take the smallest honest change per fixture: log in again before the pass, or seed the session on a binding without a cap. No test may assert that a GovSSO-bound session serves past its 12 h cap.
- Name every adapted fixture and why in the commit message (rule 1).
- Also add `tara/care_test.go` to E20-T2a's files, only to give its synthetic care targets explicit bindings, so legacy-binding inference stays limited to the known historic routes (review finding on `tara/session.go`).

## Additions (senior, 2026-12-18): E20-T2b makes the shared test fixture renew

- Add `tara/testsvc_test.go` to E20-T2b's files, only to change `testLoginPolicy` to a renewing policy (`Mode: Renew` with a positive `Margin` and whatever Refresher the test service already provides). The fixture always behaved as Renew; it only declared Passive. Tests that need Passive declare it explicitly. Passive keeps no maintenance as contracts §6 says; option 3 (Passive with a Refresher still refreshing) is rejected.

## Additions (senior, 2026-12-19): E20-T7 scope

- Add `services/fines/service_test.go` to E20-T7's files, only to update the expected endpoints in `TestOnlyDeclaredEndpoints` (`received` and `noted` gain `OnlyTool: "fine"`); moving that test into `services/fines/endpoints_test.go` is also fine.
- No `Compile` rule in `service/manifest.go`: the plan forbids a general exception mechanism. Validate the designated exception in the fines declarations and tests: only `fine` carries `Effect: "acknowledges receipt"`, and `list` and every other fines tool are proven unable to reach `received`/`noted`.

## E20-T11b. Share the portal helpers before the scaffold

Senior row added 2026-12-19 (answers the E20-T12a question; option 1). It does the owner Addition "Before E20-T12a" (audit findings 2 and 11) as its own task, so E20-T12a's templates can use the shared names instead of copies.

**Goal** — One copy of the portal helpers and of the portal test helpers.

**Files:** `service/helpers.go`, `service/helpers_test.go`, `tara/taratest/portaltest.go`, `tara/taratest/portaltest_test.go`, `services/health/*.go`, `services/fines/*.go`, `services/eesti/*.go` (only to replace the copies with calls to the shared names), `docs/plan/contracts.md` (§7 only).

**Do**

1. Add to `service/`: `CopyEndpoints`, `CheckOp`, `CheckSize`, `DecodeOne`, `NoArguments`, with the behaviour of today's copies. Where the copies differ, keep the strictest behaviour and say so in the commit message.
2. Add to `tara/taratest` the portal test helpers copied in the three portals' tests (`requireJSON`, `decodeJSON`, `requireActor`, `toolNamed`, `jsonText`, `testdata`, `requireAccept`, `requireNoQuery` or their exported equivalents).
3. Replace every copy in `services/{health,fines,eesti}` with the shared names. No behaviour change in any portal.
4. Name the new `service` helpers in contracts §7.

**Tests:** `service/helpers_test.go` covers each helper's accept and refuse cases (oversized value, trailing JSON, undeclared op, unexpected arguments). The existing portal tests pass unchanged apart from calling the shared helpers.

**Accept:** `GOPROXY=off go test -race -count=1 ./service/... ./tara/... ./services/... && sh scripts/check-imports.sh`

**Do not** change any portal's requests, responses or tool output, or touch `internal/portalgen/`.

## Additions (senior, 2026-12-19): E20-T12b proves kit runs from test results, not lint

Three review rounds found new control-flow tricks (an early `return` before the kit call) that pass lint. Lint cannot prove a call runs, and the row says not to claim it isolates hostile Go, so the evidence comes from `go test -json`:
- Add `tara/taratest/portal.go` to E20-T12b's files, only so `CheckPortal` runs its lifecycle phases as fixed-named subtests (like `CheckProvider` already does), with no change to what each phase checks.
- `checkKitResults` requires, per active plugin, a `pass` for every fixed kit subtest of `TestConformance` and `TestPortalLifecycle` (from `CheckProvider` and `CheckPortal`), not only the top-level test. A top-level pass with a missing or skipped kit subtest fails. Add the early-return regression case to `TestSkippedKitFails`.
- Lint keeps requiring that both tests exist and call the kit; it does not need control-flow analysis.

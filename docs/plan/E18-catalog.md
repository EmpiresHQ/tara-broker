# E18. A generated portal catalog and reusable authentication providers

**Executor: CODER**, after merged E16-T2 and the SENIOR plan commit. Read `contracts.md` and the assigned row. Each CODER row is one branch and one commit under the plan README rules, including Red, Green, Refactor and all four repository checks in addition to **Accept**. Use only synthetic fixtures, the injected clock and local fakes. A listed test file may be created. No live traffic.

## Decisions (owner, 2026-12-16)

- One reviewed Go package per portal, one independent package per authentication provider. Reuse the concrete service as a `service.Plugin`. The only generated file is `catalog/providers_gen.go`.
- Keep production login on the old driver through E18. The first use of the new authentication protocol is E19. Policy declarations for maintenance and cookie paths take effect in E20. E23 settings are deferred.
- Tests may use in-memory transports and loopback `httptest`. Production requires HTTPS. No new dependencies.

---

## E18-T1. Authentication values and package boundaries

**Goal** — Separate method, input and presentation before moving any protocol.

**Files:** `authn/authn.go`, `authn/authn_test.go`, `authn/offer.go`, `authn/offer_test.go`, `scripts/check-imports.sh`.

**Do**

1. Add the §6 authn declarations, closed variants and pure validation. Check binding, provider, allowed subset and duplicates. An embedded chooser lists only proved choices.
2. Validate origin including effective port, paths, disjoint request keys and proof kind/payload combinations. Implement the new package rows and test exceptions. Keep current daemon imports through T7. Extend the fake-only guard narrowly to let tara/taratest use testutil/fakeportal and tests use authn/authntest. Preserve the ban on production test helpers.

**Tests:** `TestOffersByMethod` accepts link, PNG, classic code-only input, phone plus code, browser chooser and card, rejects mixed forms. `TestProofVariant` rejects empty or competing proof payloads. `TestUnknownOrigin` rejects userinfo, paths and undeclared ports.

**Accept:** `GOPROXY=off go test -race -count=1 ./authn && sh scripts/check-imports.sh`

**Do not** add network clients, a registry or mutable globals.

## E18-T2. Compile the portal manifest

**Goal** — Reject broken declarations before startup and freeze the validated policy.

**Files:** `tara/policy.go`, `tara/policy_test.go`, `tara/broker.go`, `tara/broker_test.go`, `service/manifest.go`, `service/manifest_test.go`.

**Do**

1. Add §6 policy, Plugin, Manifest and Options.Policies. Compile by existing service name. Reuse ValidateService. Validate category segments, icon key, order, identity of bindings, cookie paths and positive policy intervals.
2. Require unique nonempty tool names, descriptions, handlers and closed input object schemas. Copy nested slices and maps at the boundary. Preserve the concrete service type and declared tool Write. Add endpoint-to-tool checks only in E20.

**Tests:** `TestCompileRejectsDuplicates` rejects duplicate service, binding, route and tool. `TestBadPolicy` rejects impossible schedule, malformed cookie and unknown method. `TestPolicyCopies` mutates original nested slices without changing output. `TestBadTool` rejects open schemas and nil handlers.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara ./service && sh scripts/check-imports.sh`

**Do not** require every service to implement representation or settings.

## E18-T3. Script the TARA QR exchange

**Goal** — Reproduce the existing QR behavior behind the provider contract.

**Files:** `authn/authntest/runtime.go`, `authn/authntest/runtime_test.go`, `authn/authntest/conformance.go`, `authn/authntest/conformance_test.go`, `providers/govsso/bind.go`, `providers/govsso/bind_test.go`, `providers/govsso/qr.go`, `providers/govsso/qr_test.go`.

**Do**

1. Build a scripted Runtime with deterministic waits, expected request sequence, bounded prompt recorder, no external I/O and a shared authntest.CheckProvider test. Fail on extra operations without printing payloads.
2. Implement govsso.Bind, exact TARA init landing and CSRF parsing from the current login chain, QR init and GET polls. Rotate the sessionToken from each link. Expose a link only when present and fresh. Stage completion at the tested accept boundary until T4.

**Tests:** `TestQRFirstNull` waits for the first usable link. `TestSessionTokenRotation` sends the latest token on the next GET. `TestTARANoClassic` refuses smartid-code before I/O. `TestProviderCancelled` stops the script during a wait.

**Accept:** `GOPROXY=off go test -race -count=1 ./authn/... ./providers/govsso && sh scripts/check-imports.sh`

**Do not** change the live runner, assume every QR init has a link or accept an arbitrary return host.

## E18-T4. Finish TARA and support the SMIT route

**Goal** — Handle Mobile-ID and return to the correct portal exactly once.

**Files:** `providers/govsso/bind.go`, `providers/govsso/bind_test.go`, `providers/govsso/mobile.go`, `providers/govsso/mobile_test.go`, `providers/govsso/accept.go`, `providers/govsso/accept_test.go`.

**Do**

1. Port login_mid.go. Obtain phone and code from Runtime.Inputs once. Parse the name field, preserve a four-digit string, poll on the supplied clock and map refusal locally.
2. Port accept and CSRF rotation. Retry accept only once on the existing fresh-CSRF case. Require the actual final portal landing. GovSSO adds a 12 h upper bound. SMIT uses only its declared extra host and no GovSSO cap.

**Tests:** `TestMobileNameStatus` checks form, leading zero, refusal and success. `TestAcceptFreshCSRFOnce` bounds posts to two. `TestSMITLanding` checks the exact portal and excludes GovSSO. `TestWrongReturn` refuses landing at the issuer.

**Accept:** `GOPROXY=off go test -race -count=1 ./providers/govsso && sh scripts/check-imports.sh`

**Do not** retry a push, handle storage or add TARA classic.

## E18-T5. Generate deterministic constructors

**Goal** — Discover nested portals without hand-edited imports.

**Files:** `internal/portalgen/main.go`, `internal/portalgen/main_test.go`, `internal/portalgen/scan.go`, `internal/portalgen/scan_test.go`, `internal/portalgen/generate.go`, `internal/portalgen/generate_test.go`, `scripts/check-imports.sh`.

**Do**

1. Implement `go run ./internal/portalgen generate [-check] [-release]` with go/parser and go/format. Walk services recursively, ignoring testdata and test-only packages. Require an unconditional portal.go with one Plugin function per production package. Reject symlinks, nested modules, ambiguous packages and conditional registration.
2. Skip an explicit portal.pending in development. Fail release on any marker. Sort imports, assign p0… aliases and emit builtins per §6. Compare bytes without writing in check mode. Apply recursive import rows now. Run generator tests in temporary fixture trees until T7.

**Tests:** `TestNestedPortal` finds a leaf under another package. `TestMissingMarker` fails an undeclared package. `TestStableOutput` checks deterministic bytes and detects a stale file. `TestSymlinkRefused` blocks escapes. `TestPendingRelease` skips in development and fails release.

**Accept:** `GOPROXY=off go test -race -count=1 ./internal/portalgen && sh scripts/check-imports.sh`

**Do not** run plugin code, edit a real catalog yet or add init functions.

## E18-T6. Declare health and fines in place

**Goal** — Preserve the two different TARA routes and existing identities.

**Files:** `services/health/portal.go`, `services/health/portal_test.go`, `services/fines/portal.go`, `services/fines/portal_test.go`.

**Do**

1. Implement Plugin using New(Options{}) and Manifest on each concrete service. Use category state and orders 10 and 20. Health uses GovSSO, Renew with RefreshMargin and required __Host-SESSION at /.
2. Fines uses SMIT with LoginHosts, Probe every 9 min and 14 min estimate. Declare SESSION on the exact fines host. Require measured path evidence before E20 enforces it. Keep existing service methods and E11 behavior.

**Tests:** `TestHealthManifest` checks start, cookie and 12 h binding. `TestFinesManifest` checks extra host, estimate and no cap. `TestIdentityInterfaceRetained` checks health still implements IdentityService after construction.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health ./services/fines && sh scripts/check-imports.sh`

**Do not** move either package or introduce a wrapper that erases optional methods.

## E18-T7. Generate the initial catalog

**Goal** — Return the three plugins in their original display order.

**Files:** `services/eesti/portal.go`, `services/eesti/portal_test.go`, `catalog/catalog.go`, `catalog/catalog_test.go`, `catalog/providers_gen.go`.

**Do**

1. Declare eesti with state order 30, GovSSO, Renew with RefreshMargin, JWTTOKEN at / and SESSION at /timur. Use existing LoginStart.
2. Run generate. Implement catalog.Providers over fresh builtins, ordered by positive Order then name, zero last. Check service.Compile on all three. Keep generated bytes sorted by import path independently.

**Tests:** `TestEestiManifest` checks two cookie paths. `TestCatalogParity` compares constructors with provider IDs exactly once. `TestLegacyOrder` checks the baseline subsequence and ties including zero.

**Accept:** `GOPROXY=off go test -race -count=1 ./catalog ./services/... && GOPROXY=off go run ./internal/portalgen generate -check && sh scripts/check-imports.sh`

**Do not** hand-edit generated code or register an adapter from a dashboard package.

## E18-T8. Use the catalog in production

**Goal** — Make one provider slice drive the core, dashboard and router.

**Files:** `daemon/daemon.go`, `daemon/daemon_test.go`, `daemon/e2e_test.go`, `tara/core.go`, `tara/core_test.go`, `tara/svc.go`, `tara/svc_test.go`, `scripts/check-imports.sh`, `.github/workflows/build.yml`, `.github/workflows/release.yml`.

**Do**

1. Replace productionDeps service factory with catalog.Providers. Compile before core creation and serving. Pass the same ordered values everywhere. Retain the injected factory for tests. In tara.New validate complete non-nil policy maps again and copy each policy into svc. Retain explicit test-only nil-map behavior.
2. Remove concrete production imports and the fixed total in daemon tests, preserving baseline identities, origins, tools and order. Run import and generator checks in CI before builds, including -release on release.

**Tests:** `TestDaemonUsesCatalog` compares full discovered set. `TestFourthPortalNoWiring` injects a fourth plugin and sees it in service status, dashboard and granted tools. `TestInvalidCatalogNoStart` rejects inconsistent maps before any worker starts.

**Accept:** `GOPROXY=off go test -race -count=1 ./... && GOPROXY=off go run ./internal/portalgen generate -check -release && sh scripts/check-imports.sh`

**Do not** add special cases in daemon for individual portal IDs or switch login drivers here.

## Additions (senior, 2026-12-16)

E18-T4: the accept chain runs for Mobile-ID only. The QR path joins it in E19-T4 (see E19 Additions). This is the approved answer to the CODER's question, not a gap.
